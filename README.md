# AwaitOK

**One versioned action contract, from MCP proposal to webhook execution.**

Define each action in a JSON Schema contract. AwaitOK exposes that schema to the agent over MCP and validates both the proposal and any edits made during review. Manual review is the default. A reviewer approves the exact payload and execution account unless a configured rule decides the proposal. AwaitOK then sends the approved revision and contract hash to your executor in a signed webhook. An agent can also propose a [workflow](docs/workflows.md) with dependencies and typed outputs, including generated files. A [checkpoint](docs/workflows.md#checkpoints) lets a reviewer inspect the resulting payload and attachments before a step runs. The agent can go offline as soon as it submits the proposal. Executors can [report the outcome](docs/webhook.md#execution-results) after accepting delivery.

[Example contract](examples/config/note.create.json) · [Workflows](docs/workflows.md) · [Attachments](docs/attachments.md) · [Executor protocol](docs/webhook.md) · [MIT license](LICENSE)

![An agent proposes a note, a person approves one revision, and the executor records the signed delivery.](docs/assets/flow.svg)

**[Documentation](docs/README.md)** · [Run a webhook locally](docs/publishing-webhooks.md) · [Configure accounts](docs/connections.md) · [Notify Discord](docs/notifications.md#discord)

[Technical whitepaper](docs/whitepaper.md) · [Example contract](examples/config/note.create.json) · [All examples](examples/README.md)

## Quick setup

[Install from GHCR](docs/docker.md#install-from-ghcr) · [Install a downloaded bundle](QUICKSTART.md) · [Try the isolated demo](docs/demo.md) · [Production deployment](docs/production.md) · [Kubernetes](examples/kubernetes/README.md) · [Build & Release](https://github.com/stehled/awaitok/actions/workflows/release.yml)

From a checkout, run the disposable demo without credentials.

```sh
docker compose --profile demo up demo
```

Open http://localhost:8081/ and approve a sample note. The demo MCP endpoint
is http://localhost:8080/mcp. Stop with Ctrl+C. All demo data is temporary.

## Run with Docker Compose

[Initialize keys and start AwaitOK](docs/docker.md) using the included
[compose.yaml](compose.yaml). It pulls the image that GitHub Actions
publishes to GHCR from `main`. A server needs no checkout. To inspect the
configuration schema without a server:

```sh
docker run --rm --network none ghcr.io/stehled/awaitok:dev schema deployment > deployment.schema.json
```

Choose [Cloudflare Access](docs/operations.md) or a [JWT gateway](docs/gateway.md).
See [rule operators and precedence](docs/rules.md) before enabling automation.

## Try a note offline

With a standalone executable on PATH, run the following outside your checkout
in a new private directory. No Access account, signing key or network is
needed for these commands.

```sh
umask 077
mkdir awaitok-demo && cd awaitok-demo
awaitok version
awaitok init
awaitok validate
printf '%s\n' '{"title":"Shopping","content":"Tea"}' > note.json
awaitok evaluate --type note.create --role operator --payload note.json
```

Expect `propose_note_create` and a `manual` decision. The simulation prints
its inputs. Use synthetic data. Init refuses existing files. The generated
deployment has placeholder hosts, an empty Access key map and a loopback
destination. It grants no working login and starts no receiver.

## Build and test

From a checkout with Go 1.27 or newer, Make and cached modules (populate
once with `go mod download`), run these commands on a Unix host.

```sh
make binary VERSION=dev
./awaitok version
sh scripts/smoke.sh
GOPROXY=off go test -count=1 ./...
go vet ./...
make image VERSION=dev
docker run --rm --network none awaitok:dev version
```

Copy just `awaitok` to a matching OS and architecture. The executable contains
the review UI, SQLite migrations, schemas and adapters. Supply configuration,
contracts, secrets and persistent storage at runtime. The image target builds
a static Linux binary for the host CPU and packages it with the license.
Use a release tag in place of dev for version and diagnostic metadata.

For the full local walkthrough run
`go test -count=1 ./cmd/awaitok -run 'TestDeliveryLostAcknowledgment|TestDrainAcceptedMCPRequest|TestExecutorConformance'`.
The tests provide local identities and a disposable executor, exercise HTTP
review and MCP, check restart and retry behavior, and count durable notes.

## Operator and integration guides

- [Set up Access, Tunnel, keys and storage](docs/operations.md)
- [Configure contracts, rules and reviews](docs/configuration.md)
- [Grant personal and shared Connections](docs/connections.md)
- [Test rules, import contracts and verify audit exports](docs/operator-cli.md)
- [Configure a deployment and run the playground](docs/operator-cli.md#generate-a-deployment-interactively)
- [Build native Python and TypeScript executors](docs/executor-sdks.md)
- [Implement an executor](docs/writing-executors.md) with the [Go verifier](pkg/webhook)
  or [signed webhook protocol](docs/webhook.md)
- [Configure optional notifications](docs/notifications.md)
- [Diagnose failures](docs/operations.md#diagnostics) and [restore a backup](docs/backup.md)
- [Domain terms](GLOSSARY.md) and [design decisions](docs/adr)
