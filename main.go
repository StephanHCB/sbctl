// Command sbctl lists or drains-and-deletes Azure Service Bus queues whose
// name matches a glob pattern. It is meant to keep CI and developer namespaces
// below the Premium-tier queue limit by cleaning up prefixed throwaway queues.
//
// Examples:
//
//	sbctl --namespace my-namespace --glob-pattern "dev7-*" list-queues
//	sbctl --namespace my-namespace --glob-pattern "dev7-*" drain-and-delete-queues
//
// The subscription is read from --subscription or the AZURE_SUBSCRIPTION_ID
// environment variable. The resource group can be passed with --resource-group;
// if omitted it is looked up by listing namespaces. The tool never invokes the
// az CLI, so it runs in environments where az is not installed.
//
// Authentication uses DefaultAzureCredential, so it works both with the managed
// identities of CI workers and with developers who have an az login session.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/servicebus/armservicebus"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// config holds the parsed command-line options.
type config struct {
	namespace      string
	globPattern    string
	subscription   string
	resourceGroup  string
	endpointSuffix string
	dryRun         bool
	command        string
}

func run(args []string) error {
	cfg, err := parseArgs(args)
	if err != nil {
		return err
	}

	ctx := context.Background()

	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return fmt.Errorf("obtaining Azure credential: %w", err)
	}

	subscription := cfg.subscription
	if subscription == "" {
		subscription = os.Getenv("AZURE_SUBSCRIPTION_ID")
	}
	if subscription == "" {
		return errors.New("no subscription: pass --subscription or set AZURE_SUBSCRIPTION_ID")
	}

	// The management API needs the resource group. The user can supply it
	// directly with --resource-group; otherwise we look it up by listing the
	// namespaces in the subscription and matching on name.
	resourceGroup := cfg.resourceGroup
	if resourceGroup == "" {
		resourceGroup, err = findResourceGroup(ctx, cred, subscription, cfg.namespace)
		if err != nil {
			return err
		}
	}

	// The data plane connects to the namespace's fully qualified host name.
	fqdn := cfg.namespace + "." + cfg.endpointSuffix

	queuesClient, err := armservicebus.NewQueuesClient(subscription, cred, nil)
	if err != nil {
		return fmt.Errorf("creating queues client: %w", err)
	}

	matches, err := matchingQueues(ctx, queuesClient, resourceGroup, cfg.namespace, cfg.globPattern)
	if err != nil {
		return err
	}

	switch cfg.command {
	case "list-queues":
		for _, q := range matches {
			fmt.Println(q.name)
		}
		return nil

	case "drain-and-delete-queues":
		return drainAndDelete(ctx, cred, fqdn, queuesClient, resourceGroup, cfg.namespace, matches, cfg.dryRun)

	default:
		return fmt.Errorf("unknown command %q", cfg.command)
	}
}

// parseArgs parses flags and the trailing subcommand. We use the standard flag
// package's behaviour: flags must precede the positional subcommand, matching
// the documented usage (sbctl --namespace X --glob-pattern Y list-queues).
func parseArgs(args []string) (config, error) {
	var cfg config

	fs := newFlagSet(&cfg)
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}

	rest := fs.Args()
	if len(rest) != 1 {
		fs.Usage()
		return cfg, errors.New("expected exactly one command: list-queues or drain-and-delete-queues")
	}
	cfg.command = rest[0]

	if cfg.namespace == "" {
		return cfg, errors.New("--namespace is required")
	}
	if cfg.globPattern == "" {
		return cfg, errors.New("--glob-pattern is required")
	}
	if cfg.endpointSuffix == "" {
		return cfg, errors.New("--endpoint-suffix must not be empty")
	}
	// Fail fast on a malformed pattern instead of silently matching nothing.
	if _, err := path.Match(cfg.globPattern, ""); err != nil {
		return cfg, fmt.Errorf("invalid --glob-pattern %q: %w", cfg.globPattern, err)
	}
	return cfg, nil
}

// queue is a queue name together with its server-reported message counts.
type queue struct {
	name         string
	activeCount  int64
	deadLetter   int64
	totalMessage int64
}

// matchingQueues lists all queues in the namespace and returns those whose name
// matches the glob pattern, sorted in listing order.
func matchingQueues(ctx context.Context, client *armservicebus.QueuesClient, resourceGroup, namespace, pattern string) ([]queue, error) {
	var matches []queue

	pager := client.NewListByNamespacePager(resourceGroup, namespace, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing queues: %w", err)
		}
		for _, q := range page.Value {
			if q.Name == nil {
				continue
			}
			ok, err := path.Match(pattern, *q.Name)
			if err != nil {
				return nil, err // pattern already validated, but be safe
			}
			if !ok {
				continue
			}
			matches = append(matches, newQueue(q))
		}
	}
	return matches, nil
}

// newQueue extracts the fields we care about from an SBQueue, tolerating the
// nil pointers that the SDK uses for optional/absent values.
func newQueue(q *armservicebus.SBQueue) queue {
	out := queue{name: *q.Name}
	if p := q.Properties; p != nil {
		if p.MessageCount != nil {
			out.totalMessage = *p.MessageCount
		}
		if d := p.CountDetails; d != nil {
			if d.ActiveMessageCount != nil {
				out.activeCount = *d.ActiveMessageCount
			}
			if d.DeadLetterMessageCount != nil {
				out.deadLetter = *d.DeadLetterMessageCount
			}
		}
	}
	return out
}

func drainAndDelete(ctx context.Context, cred *azidentity.DefaultAzureCredential, fqdn string, queuesClient *armservicebus.QueuesClient, resourceGroup, namespace string, matches []queue, dryRun bool) error {
	if len(matches) == 0 {
		fmt.Fprintln(os.Stderr, "no queues match the pattern; nothing to do")
		return nil
	}

	sbClient, err := azservicebus.NewClient(fqdn, cred, nil)
	if err != nil {
		return fmt.Errorf("creating Service Bus client: %w", err)
	}
	defer sbClient.Close(ctx)

	for _, q := range matches {
		if dryRun {
			fmt.Printf("[dry-run] would drain and delete %s (active=%d dead-letter=%d)\n", q.name, q.activeCount, q.deadLetter)
			continue
		}

		// Draining before deletion makes the cleanup explicit and lets the
		// broker release any in-flight locks cleanly. We only pay the cost of
		// connecting a receiver when the broker reports messages present.
		if q.activeCount > 0 || q.deadLetter > 0 || q.totalMessage > 0 {
			drained, err := drainQueue(ctx, sbClient, q.name)
			if err != nil {
				return fmt.Errorf("draining %s: %w", q.name, err)
			}
			fmt.Printf("drained %d message(s) from %s\n", drained, q.name)
		}

		if _, err := queuesClient.Delete(ctx, resourceGroup, namespace, q.name, nil); err != nil {
			return fmt.Errorf("deleting %s: %w", q.name, err)
		}
		fmt.Printf("deleted %s\n", q.name)
	}
	return nil
}

// drainQueue removes all messages from a queue's main entity and its dead-letter
// sub-queue, returning the number of messages removed.
func drainQueue(ctx context.Context, client *azservicebus.Client, name string) (int, error) {
	main, err := client.NewReceiverForQueue(name, &azservicebus.ReceiverOptions{
		ReceiveMode: azservicebus.ReceiveModeReceiveAndDelete,
	})
	if err != nil {
		return 0, err
	}
	defer main.Close(ctx)

	total, err := drainReceiver(ctx, main)
	if err != nil {
		return total, err
	}

	dlq, err := client.NewReceiverForQueue(name, &azservicebus.ReceiverOptions{
		ReceiveMode: azservicebus.ReceiveModeReceiveAndDelete,
		SubQueue:    azservicebus.SubQueueDeadLetter,
	})
	if err != nil {
		return total, err
	}
	defer dlq.Close(ctx)

	dead, err := drainReceiver(ctx, dlq)
	return total + dead, err
}

// drainReceiver receives and discards messages until a receive call comes back
// empty, which means the entity has been emptied. ReceiveModeReceiveAndDelete
// settles each message on receipt, so we never have to complete them by hand.
func drainReceiver(ctx context.Context, r *azservicebus.Receiver) (int, error) {
	const (
		batchSize = 100
		waitTime  = 5 * time.Second
	)

	total := 0
	for {
		// ReceiveMessages blocks until at least one message arrives or the
		// context is cancelled. A per-call deadline turns "queue is empty" into
		// a bounded wait that returns zero messages.
		recvCtx, cancel := context.WithTimeout(ctx, waitTime)
		msgs, err := r.ReceiveMessages(recvCtx, batchSize, nil)
		cancel()

		total += len(msgs)

		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return total, err
		}
		if len(msgs) == 0 {
			return total, nil
		}
	}
}

// findResourceGroup locates the namespace by name across the subscription and
// returns its resource group. Used only when --resource-group is not supplied;
// passing --resource-group skips this lookup (and the permission it requires).
func findResourceGroup(ctx context.Context, cred *azidentity.DefaultAzureCredential, subscription, name string) (string, error) {
	client, err := armservicebus.NewNamespacesClient(subscription, cred, nil)
	if err != nil {
		return "", fmt.Errorf("creating namespaces client: %w", err)
	}

	pager := client.NewListPager(nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return "", fmt.Errorf("listing namespaces: %w", err)
		}
		for _, ns := range page.Value {
			if ns.Name == nil || *ns.Name != name {
				continue
			}
			return resourceGroupFromID(deref(ns.ID))
		}
	}
	return "", fmt.Errorf("namespace %q not found in subscription %s; pass --resource-group to skip the lookup", name, subscription)
}

// resourceGroupFromID extracts the resource group segment from an ARM resource
// ID of the form /subscriptions/{sub}/resourceGroups/{rg}/providers/...
func resourceGroupFromID(id string) (string, error) {
	parts := strings.Split(id, "/")
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1], nil
		}
	}
	return "", fmt.Errorf("could not parse resource group from %q", id)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
