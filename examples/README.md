# AwaitOK examples

Start with the [complete note.create contract](config/note.create.json).
It defines the operation, its version and the JSON Schema for the payload.

| File | How it is used |
| --- | --- |
| [Invoice workflow](workflow/README.md) | Submit a plan, approve it and deliver a generated PDF through disposable executors. |
| [note.create.json](config/note.create.json) | The publisher defines the action and payload fields. |
| [files.json](config/files.json) and [note.files.json](config/note.files.json) | A [file-enabled deployment](../docs/attachments.md) and its pinned contract. |
| [accounts.json](config/accounts.json) | The operator pins the contract and configures accounts, roles and delivery. |
| [results.json](config/results.json) | A signed outgoing webhook with [bearer result callbacks](../docs/webhook.md#bearer-execution-results) and per-destination delivery limits. |
| [signature.json](config/signature.json) and [office.html](config/signatures/office.html) | An email account with an HTML signature added as a [preset](../docs/presets.md). |
| [executor-auth.json](config/executor-auth.json) | A Connection's `executor_auth` fragment for signature mode. Supply the executor public key. |
| [awaitok.json](publisher/.well-known/awaitok.json) | A [provider manifest](../docs/operator-cli.md#import-a-provider-contract) pointing to a versioned contract. |
| [manual.json](rules/manual.json) | An offline test for the default manual decision. |
| [note.json](local/note.json) | The agent supplies this example payload inside the MCP tool arguments. |
| [Local executor](local/executor/executor.go) | The receiver verifies the signed request and deduplicates delivery. |

Run these commands from the repository root with AwaitOK on PATH.

```sh
awaitok validate examples/config/accounts.json
awaitok validate examples/config/results.json
awaitok validate examples/config/files.json
awaitok validate examples/config/signature.json
awaitok test-rules --config examples/config/accounts.json examples/rules
awaitok evaluate --config examples/config/accounts.json --type note.create --role operator --payload examples/local/note.json
```

Expect the tool name `propose_note_create` and a manual decision. These
checks run offline. The contract path resolves relative to accounts.json.
After editing the contract, update the deployment's sha256 using the exact
file bytes. See the [webhook lab](../docs/publishing-webhooks.md) for a
local signed POST and the [Kubernetes example](kubernetes/README.md) for deployment.
