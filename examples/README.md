# AwaitOK examples

Start with the [complete note.create contract](config/note.create.json).
It defines the operation, its version and the JSON Schema for the payload.

| File | How it is used |
| --- | --- |
| [note.create.json](config/note.create.json) | The publisher defines the action and payload fields. |
| [files.json](config/files.json) and [note.files.json](config/note.files.json) | A [file-enabled deployment](../docs/attachments.md) and its pinned contract. |
| [accounts.json](config/accounts.json) | The operator pins the contract and configures accounts, roles and delivery. |
| [note.json](local/note.json) | The agent supplies this example payload inside the MCP tool arguments. |
| [Local executor](local/executor/executor.go) | The receiver verifies the signed request and deduplicates delivery. |

Run these commands from the repository root with AwaitOK on PATH.

```sh
awaitok validate examples/config/accounts.json
awaitok evaluate --config examples/config/accounts.json --type note.create --role operator --payload examples/local/note.json
```

Expect the tool name `propose_note_create` and a manual decision. These
checks run offline. The contract path resolves relative to accounts.json.
After editing the contract, update the deployment's sha256 using the exact
file bytes. See the [webhook lab](../docs/publishing-webhooks.md) for a
local signed POST and the [Kubernetes example](kubernetes/README.md) for deployment.
