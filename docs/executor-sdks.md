# Executor SDKs

The [Python module](../pkg/python/awaitok.py) and [Node.js TypeScript module](../pkg/typescript/awaitok.ts)
do the same work as the [Go package](writing-executors.md) in process: verify
deliveries, sign callbacks and transfer files. None requires the AwaitOK
executable. All support Ed25519, ML-DSA-44 and hybrid signatures.

| Task | Go | TypeScript | Python |
| --- | --- | --- | --- |
| Verify and authorize a request | `Trust.Verify` | `verifyRequest` | `verify_request` (WSGI) |
| Same, from raw parts | | `verify` | `verify` |
| Signatures only | `Verifier.Verify` | `verifyEnvelope` | `verify_envelope` |
| Load public keys | `AddKeyFile` | `encodeFile` | `encode_file` |
| Load signing keys | `LoadSigner` | `signer` option | `signer` option |
| Pin a bearer or API key | `Credential.Pin` | `Credential.pin` | `Credential.pin` |
| Report an outcome | `Report` | `report` | `report` |
| Report outputs | `ReportOutput` | `reportOutput` | `report_output` |
| Check an optional output | `OutputRequested` | `outputRequested` | `output_requested` |
| Upload a file on disk | `UploadFile` | `uploadFile` | `upload_file` |
| Upload from memory | `UploadBytes` | `uploadOutput` | `upload_output` |
| Upload a stream | `UploadOutput` | `uploadOutput` | `upload_output` |
| Download to disk | `DownloadFile` | `downloadFile` | `download_file` |
| Download to memory | `DownloadBytes` | `download` | `download` |
| Download to a stream | `Download` | `downloadTo` | `download_to` |

The Go client takes the verified envelope with each call. The Python and
TypeScript clients bind one delivery when constructed.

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
uses Node crypto, Ajv and a duplicate-key check. This example
compiles CommonJS next to the source so Node can resolve the dependencies
and the relative schema path.

```sh
npm ci --prefix pkg/typescript --ignore-scripts
npm run build --prefix pkg/typescript
node -e 'require("./pkg/typescript/awaitok.js")'
```

When packaging the SDK elsewhere, preserve `../schema/contract-v1.json`
relative to the module.

## Trust configuration

Construct trust from local settings only. `encode_file` and `encodeFile` load
the contract and raw public keys as standard Base64. Use both key maps for
hybrid mode.

In Python, pass the WSGI environment to `verify_request`. Flask exposes it as
`request.environ` and Django as `request.META`.

```python
from awaitok import ExecutorClient, encode_file, verify_request

trust = dict(
    target="https://notes.example.org/hooks/notes",
    profile="ml-dsa-44", connection="personal", account="acct-personal",
    mldsa={"primary": encode_file("primary.pub")},
    contract=encode_file("note.create.json"), results="bearer", files=False,
)
delivery = verify_request(trust, request.environ)  # ValueError means 401
# After durable receipt, acknowledgment and successful execution
client = ExecutorClient(delivery,
                        result_url="https://results.example.org/v1/results/personal")
client.report("succeeded")
```

In TypeScript, pass the Node or Express request to `verifyRequest`.

```ts
import { encodeFile, ExecutorClient, verifyRequest } from "./awaitok.js";

const delivery = await verifyRequest({
  target: "https://notes.example.org/hooks/notes",
  profile: "ml-dsa-44", connection: "personal", account: "acct-personal",
  mldsa: { primary: encodeFile("primary.pub") },
  contract: encodeFile("note.create.json"),
  results: "bearer", files: false,
}, req); // a rejection means 401
// After durable receipt, acknowledgment and successful execution
const client = new ExecutorClient(delivery, {
  result_url: "https://results.example.org/v1/results/personal",
});
await client.report("succeeded");
```

Both read the body themselves, up to the signed limit of 1 MiB. Call them
before any body parser, since the signature covers the original bytes. The
received host, path and query must match `target`, so a proxy must preserve
them. Use one target URL for each trust configuration.

For other frameworks, call `verify(trust, method, url, headers, body)`. The URL
must reflect the actual received host, request path and query on a trusted
listener. Preserve duplicate headers, the original method and the original
body bytes. Reject oversized requests before buffering them.

Pass a second argument to explain a result to reviewers, for example
`client.report("hard_fail", "Card declined")`. The methods that report outputs
also accept a message as the last argument. See
[result messages](webhook.md#explain-a-result).

Set `account` to the empty string for a binding with no external ID. Inbound
authentication defaults to signature only. If the Connection also sends a
bearer token or API key, pin it at startup in the `credential` setting, for
example `Credential("api_key", header="X-Notes-Api-Key", secret_file="/run/secrets/notes").pin()`
in Python or `new Credential("api_key", { header: "X-Notes-Api-Key", secret_file: "/run/secrets/notes" }).pin()`
in TypeScript. The `results` setting accepts `none`, `bearer` or `signature`.
Enable `files` to accept a signed input manifest. The lower-level
`bearer_result` and `bearerResult` helpers still build unsigned bearer
requests for applications with their own HTTP clients.

## Report results and transfer files

Pin the HTTPS result URL, Files origin and key paths in executor configuration.
Use the exact origin without a trailing slash. The Files origin may also be
`http://127.0.0.1:PORT` or `http://[::1]:PORT` in a shared network namespace.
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

For large files use `upload_file` and `download_file`, or `uploadFile` and
`downloadFile`. They stream without buffering the file in memory. A stream
passed to `upload_output` or `uploadOutput` also needs its exact size. A
source with a different length fails before the upload completes.

On the receiving executor, choose a file ID from the verified envelope's
`files` list. Every download checks the size and SHA-256. `download_file` and
`downloadFile` replace the target path only after both match. `download`
returns the bytes and defaults to a 64 MiB limit, which `max_bytes` in Python
or the second argument in TypeScript changes. When writing to your own stream
with `download_to` or `downloadTo`, use staging storage and discard it on error.

## Handling a verified job

The verifier checks the local profile, target, key IDs, signatures, digest,
account, action type, contract pin and payload schema. Fail closed on any
exception. Use the returned `key`, `digest` and `execution_id` for
[durable deduplication](writing-executors.md#deduplicate-when-reporting-execution-results).
The result includes sensitive grants. Never log the entire
delivery object. Preserve the original body for exact numbers and byte
comparisons. The TypeScript SDK rejects numeric magnitudes above
`Number.MAX_SAFE_INTEGER`. Use strings for exact decimal values.

The verified envelope lists fields filled by the operator in `preset_fields`,
or `PresetFields` in Go. The list is absent without [presets](presets.md). Treat
every other payload value as untrusted text, and
[escape it before building HTML](presets.md#send-the-email-from-an-executor).

An SDK from before presets rejects a contract with `x-awaitok-media-type`.
Update the SDK before pinning such a contract.

Return HTTP 200 or 201 once receipt is durable. Only then report an
[execution result](webhook.md#execution-results) to a pinned local URL.
Check the callback response and reconcile any uncertain outcome.
