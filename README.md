# sbctl

A small tool to list or clean up Azure Service Bus queues by glob pattern, so a
shared Premium namespace used for CI and local development stays under the
1000-queue limit. Queues created with a known prefix (e.g. `dev7-`) can be
listed and removed in one shot.

## Usage

```sh
# List matching queue names, one per line:
sbctl --namespace my-namespace --glob-pattern "dev7-*" list-queues

# Empty matching queues (active + dead-letter messages) and delete them:
sbctl --namespace my-namespace --glob-pattern "dev7-*" drain-and-delete-queues

# Preview destructive actions without changing anything:
sbctl --namespace my-namespace --glob-pattern "dev7-*" --dry-run drain-and-delete-queues
```

The pattern uses Go's [`path.Match`](https://pkg.go.dev/path#Match) glob syntax
(`*`, `?`, `[...]`).

## Authentication

`sbctl` uses `DefaultAzureCredential`, so it works unchanged with:

- a CI worker's **managed identity**, and
- a developer who has run **`az login`** locally.

The subscription is taken from `--subscription`, else the `AZURE_SUBSCRIPTION_ID`
environment variable. The tool never shells out to `az`.

The resource group can be passed with `--resource-group`. If omitted, it is
discovered by listing the namespaces in the subscription and matching on name —
convenient locally, but in CI it is usually cleaner (and needs fewer
permissions) to pass `--resource-group` explicitly:

```sh
sbctl --subscription "$AZURE_SUBSCRIPTION_ID" --resource-group my-rg \
      --namespace my-namespace --glob-pattern "dev7-*" drain-and-delete-queues
```

For sovereign clouds, override the host suffix with `--endpoint-suffix`
(default `servicebus.windows.net`).

## Required permissions

The identity needs, scoped to the namespace (or higher):

- **Azure Service Bus Data Receiver** — to drain messages (data plane).
- A role allowing list/delete of queues (management plane), e.g.
  **Contributor**, or a custom role with `Microsoft.ServiceBus/namespaces/queues/*`
  and `Microsoft.ServiceBus/namespaces/read`. Omitting `--resource-group` also
  requires permission to list namespaces in the subscription; passing it avoids
  that.

## Build

```sh
go build -o sbctl .
```
