package main

import (
	"flag"
	"fmt"
	"os"
)

// newFlagSet wires up the command-line flags onto cfg and installs a usage
// message that documents the two subcommands.
func newFlagSet(cfg *config) *flag.FlagSet {
	fs := flag.NewFlagSet("sbctl", flag.ContinueOnError)

	fs.StringVar(&cfg.namespace, "namespace", "", "Service Bus namespace name (required)")
	fs.StringVar(&cfg.globPattern, "glob-pattern", "", "glob matched against queue names, e.g. \"dev7-*\" (required)")
	fs.StringVar(&cfg.subscription, "subscription", "", "Azure subscription ID (defaults to AZURE_SUBSCRIPTION_ID)")
	fs.StringVar(&cfg.resourceGroup, "resource-group", "", "resource group of the namespace (if omitted, it is looked up by listing namespaces)")
	fs.StringVar(&cfg.endpointSuffix, "endpoint-suffix", "servicebus.windows.net", "Service Bus host suffix (override for sovereign clouds)")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "print what drain-and-delete-queues would do without changing anything")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `sbctl - list or clean up Azure Service Bus queues by glob pattern

Usage:
  sbctl --namespace NAME --glob-pattern PATTERN [--subscription ID]
        [--resource-group RG] [--dry-run] COMMAND

Commands:
  list-queues               print matching queue names, one per line
  drain-and-delete-queues   empty matching queues (including dead-letter) and delete them

Flags:
`)
		fs.PrintDefaults()
	}
	return fs
}
