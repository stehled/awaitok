# Python and TypeScript executor SDKs

The [Python module](../pkg/python/awaitok.py) and [Node.js TypeScript module](../pkg/typescript/awaitok.ts)
verify deliveries, sign callbacks and transfer files in process. Neither
requires the AwaitOK executable. Both support Ed25519, ML-DSA-44 and hybrid
signatures. The [Go package](writing-executors.md) also supports streaming.

## Install from source

Keep the shared `pkg/schema/contract-v1.json` alongside the SDK directories.
The SDK reads this local schema at startup. Supply the actual action contract
separately in the trust configuration.

For Python, create a virtual environment and install the dependencies from
the repository root. The SDK uses `cryptography` for signatures and
`jsonschema` for contract and payload validation.

```sh
python3 -m venv .venv
. .venv/bin/activate
python3 -m pip install -r pkg/python/requirements.txt
export PYTHONPATH="$PWD/pkg/python"
python3 -c 'from awaitok import ExecutorClient, verify'
```

For TypeScript, use Node.js 24.6 or newer with ML-DSA support. The module
uses Node crypto, Ajv with formats and a duplicate-key check. This example
compiles CommonJS next to the source so Node can resolve the dependencies
and the relative schema path.

```sh
npm ci --prefix pkg/typescript --ignore-scripts
npm run build --prefix pkg/typescript
node -e 'require("./pkg/typescript/awaitok.js")'
```

When packaging the SDK elsewhere, preserve `../schema/contract-v1.json`
relative to the module. Existing calls that pass a binary path to `verify`
remain compatible. The argument is ignored. Install the new dependencies before upgrading either module.

## Trust configuration

Construct trust from local settings only. Load the contract and raw public
keys as standard Base64. Use both key maps for hybrid mode. The URL passed
as the third argument must reflect the actual received host, request path
and query on a trusted listener. Preserve duplicate headers, the original
method and the original body bytes. Reject oversized requests before
buffering them. The signed body limit is 1 MiB.

```python
from base64 import b64encode
from pathlib import Path
from awaitok import verify, ExecutorClient

def encoded(path):
    return b64encode(Path(path).read_bytes()).decode("ascii")

trust = dict(
    target="https://notes.example.org/hooks/notes",
    profile="ml-dsa-44", connection="personal", account="acct-personal",
    mldsa={"primary": encoded("primary.pub")},
    contract=encoded("note.create.json"), results="bearer", files=False,
)
delivery = verify(trust, method, received_url, header_pairs, body_bytes)
# After durable receipt, acknowledgment and successful execution
client = ExecutorClient(delivery,
                        result_url="https://results.example.org/v1/results/personal")
client.report("succeeded")
```

```ts
import { readFileSync } from "node:fs";
import { verify, ExecutorClient } from "./awaitok.js";

const delivery = await verify({
  target: "https://notes.example.org/hooks/notes",
  profile: "ml-dsa-44", connection: "personal", account: "acct-personal",
  mldsa: { primary: readFileSync("primary.pub").toString("base64") },
  contract: readFileSync("note.create.json").toString("base64"),
  results: "bearer", files: false,
}, method, receivedURL, headerPairs, bodyBytes);
// After durable receipt, acknowledgment and successful execution
const client = new ExecutorClient(delivery, {
  result_url: "https://results.example.org/v1/results/personal",
});
await client.report("succeeded");
```

Pass a second argument to explain a failure to reviewers, for example
`client.report("hard_fail", "Card declined")`. See
[result messages](webhook.md#explain-a-result).

Set `account` to the empty string for a binding with no external ID. Both
SDKs require signature-only inbound authentication (`auth.mode=signature`).
The separate `results` setting accepts `none`, `bearer` or `signature`.
Enable `files` to accept a signed input manifest. The lower-level
`bearer_result` and `bearerResult` helpers still build unsigned bearer
requests for applications with their own HTTP clients.

## Report results and transfer files

Pin the HTTPS result URL, Files origin and key paths in executor configuration.
Use the exact origin without a trailing slash.
Never take these settings from the webhook. Omit `signer` for bearer mode.
For signed callbacks or signed downloads, pass a local `signer` object such as
`{"profile":"ed25519","ed25519_key_id":"worker","ed25519_key_file":"/run/keys/worker"}`.
For `ml-dsa-44` use `ml_dsa_44_key_id` and `ml_dsa_44_key_file`. Supply both
pairs for `hybrid`. Use the executor's own private keys. The ML-DSA-44 file
contains a raw 32-byte seed. The Ed25519 file contains the 32-byte seed
followed by its 32-byte public key. Use separate seeds and key IDs.

The [invoice contract](../examples/workflow/invoice.create.json) requires
`number` and allows an optional PDF. After acknowledging a verified invoice
delivery, load the issued invoice from its durable receipt. Report success
once, including the PDF ID only when requested. See the [Go example](writing-executors.md#returning-data-to-awaitok).

```python
client = ExecutorClient(delivery,
                        result_url="https://results.example.org/v1/results/personal",
                        files_origin="https://files.example.org")
output = {"number": invoice.number}
if client.output_requested("/pdf"):
    output["pdf"] = client.upload_output(
        "/pdf", "invoice.pdf", "application/pdf", render_pdf(invoice))
client.report_output(output)
```

```ts
const client = new ExecutorClient(delivery, {
  result_url: "https://results.example.org/v1/results/personal",
  files_origin: "https://files.example.org",
});
const output: { number: string, pdf?: string } = { number: invoice.number };
if (client.outputRequested("/pdf")) {
  output.pdf = await client.uploadOutput(
    "/pdf", "invoice.pdf", "application/pdf", await renderPDF(invoice));
}
await client.reportOutput(output);
```

The client reserves the file, checks the upload URL and sends the bytes
without following redirects. Keep the same metadata and bytes when retrying
an uncertain upload. A ready reservation returns its existing ID. Persist the
output before sending the callback. Retry an uncertain callback with the same
output and execution ID. Never repeat the business action. A callback HTTP
error exposes `ExecutorError.status`. Reconcile a 409 before proceeding.
Clients do not retry automatically.

On the receiving executor, choose a file ID from the verified envelope's
`files` list. Python returns `bytes` from `client.download(file_id)`.
TypeScript returns a `Buffer` from `await client.download(fileID)`.
Both check the size and SHA-256 before returning data. Both buffer the
file in memory and default to 64 MiB per download. Adjust the limit with
`max_bytes` in Python or the second argument in TypeScript. For streaming,
use the Go client with staging storage.

## Handling a verified job

The verifier checks the local profile, target, key IDs, signatures, digest,
account, action type, contract pin and payload schema. Fail closed on any
exception. Use the returned `key`, `digest` and `execution_id` for
[durable deduplication](writing-executors.md#deduplicate-when-reporting-execution-results).
The result includes sensitive grants. Never log the entire
delivery object. Preserve the original body for exact numbers and byte
comparisons. The TypeScript SDK rejects numeric magnitudes above
`Number.MAX_SAFE_INTEGER`. Use strings for exact decimal values.

Return HTTP 200 or 201 once receipt is durable. Only then report an
[execution result](webhook.md#execution-results) to a pinned local URL.
Check the callback response and reconcile any uncertain outcome.
