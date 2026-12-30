# Write and test an executor

For a runnable example, [start the local receiver](publishing-webhooks.md#run-a-local-receiver).

Start with the [v1 protocol](webhook.md) and [local note receiver](../examples/local/executor/executor.go). Keep each trusted deployment's keys and account bindings together. Pin the profile and URI in receiver configuration. Add replacement public keys before switching signers and retain old keys until outstanding signatures expire.

The [Python and TypeScript SDKs](executor-sdks.md) offer the same operations.

## Returning data to AwaitOK

An executor handles one Action at a time. When its contract declares
`outputSchema`, persist the result alongside the execution receipt and
[report the declared outputs](workflows.md#report-outputs-from-an-executor)
on success, including for standalone Actions. Reserve generated files for
that execution before reporting their IDs. AwaitOK resolves references and
collects any further approvals. The executor needs no workflow credentials.

For [outputs on demand](workflows.md#outputs-on-demand), read the verified
envelope before generating an optional file. For example, the invoice executor
can upload the PDF and report its ID with the Go client.

```go
client := webhook.ExecutorClient{
    ResultURL: "https://results.example.org/v1/results/personal",
    FilesOrigin: "https://files.example.org",
}
output := map[string]string{"number": invoice.Number}
if envelope.OutputRequested("/pdf") {
    pdf, err := renderPDF(invoice)
    if err != nil {
        return err
    }
    id, err := client.UploadBytes(ctx, envelope, "/pdf", "invoice.pdf", "application/pdf", pdf)
    if err != nil {
        return err
    }
    output["pdf"] = id
}
return client.ReportOutput(ctx, envelope, output)
```

For a signed callback, set `Signer` to the result of `webhook.LoadSigner` with
the executor's own key files.
For a simple outcome, use `client.Report(ctx, envelope, "hard_fail", "Card declined")`.
For a file on disk, use `client.UploadFile` and `client.DownloadFile`. The
download replaces the target path only after its size and digest match. With
`client.Download` and your own writer, discard the staged bytes on any error. See [SDK examples and retries](executor-sdks.md#report-results-and-transfer-files).

If upload fails after the invoice was issued, resume from the stored receipt.
Never issue the invoice again to recover a missing PDF.

Treat every input as untrusted even after approval. Use parameterized queries
and pass arguments separately to a fixed executable. Avoid interpolating
payload fields into shell commands or evaluating them as templates.
Escape proposed text before placing it in HTML, even next to an
[operator's HTML preset](presets.md#send-the-email-from-an-executor).

## Verify and authorize

The public Go package consumes the bounded body. `Trust.Verify` checks the
signatures, account, contract and payload in one call. Load the trust settings
once at startup from local files.

```go
import (
    "awaitok/pkg/webhook"
    "os"
)

func loadTrust() (webhook.Trust, error) {
    contract, err := os.ReadFile("note.create.json")
    if err != nil {
        return webhook.Trust{}, err
    }
    trust := webhook.Trust{
        Verifier: webhook.Verifier{
            TargetURI: "https://notes.example.org/hooks/notes",
            Profile:   webhook.MLDSA44,
        },
        Connection: "personal", Account: "acct-personal",
        Results: "bearer", Contract: contract,
    }
    err = trust.AddKeyFile(webhook.MLDSA44, "primary", "primary.pub")
    return trust, err
}
```

In the handler, call `envelope, key, err := trust.Verify(r)` and answer 401 on
any error. Set `Files` to accept input files. If the Connection also sends a
bearer token or API key, set `Credential` to the result of `Credential.Pin`.

For Ed25519 set Profile to webhook.Ed25519 and add a webhook.Ed25519 key.
Hybrid requires both keys and webhook.Hybrid. Leave Now unset for the system
clock. Use one target URL for each Trust. An endpoint that serves several
accounts can use `webhook.Verifier` alone, which checks signatures only, and
must then perform steps 1 and 2 itself. `Trust.Verify` already covers both.

1. Look up the verified deployment and Connection ID in a trusted mapping. Require one authorized account, a permitted type, a known contract hash and a valid payload. Compare any external account ID exactly. Never route by display label, proposer or payload.
2. Enforce the configured authentication mode in addition to signatures. If configured, validate the bearer or API key against the same account. Reject missing, wrong-account and ambiguous credentials. Keep secrets out of logs.
3. In one transaction insert the returned key scoped to the deployment, Envelope.ContentDigest, account and local effect or durable job. Enforce uniqueness under concurrency. Commit before returning 201. For a duplicate without result reporting compare the stored digest and account, returning 200 for a match or 409 for conflicting content. Verify every attempt before looking up duplicates.
4. Keep records through all retries and potential manual recovery. For external effects propagate a downstream idempotency key or reconcile uncertain outcomes before repeating them. HTTP success alone cannot establish one effect.

## Deduplicate when reporting execution results

For a Connection with [execution results](webhook.md#execution-results),
require the verified execution ID and the configured callback credentials.
Pin the result URL locally. The note receiver above only demonstrates delivery.
Store execution IDs under the deployment and delivery key in step 3.
Check the digest and account before handling any duplicate.

| Incoming delivery | Executor transaction |
| --- | --- |
| Same key, different digest or account | Reject with 409. Keep the original record. |
| Same key and execution ID | Return 200 for a durable job. Save refreshed grants securely if still needed. Replay a stored outcome if its callback was lost. |
| Same key, unseen ID after a recorded `soft_fail` | Create one new job only if the previous execution provably had no effect. Retain all earlier IDs to recognize delayed requests. |
| Same key, unseen ID while work is pending, uncertain or terminal | Stop and reconcile. Never repeat a committed effect. |

For example, a lost HTTP 201 can cause the same job to arrive twice.
A timeout talking to a downstream service leaves its effect uncertain.
Reporting `soft_fail` in that case could cause a duplicate operation.

## Check compatibility offline

Choose [ML-DSA-44](../testdata/signatures/ml-dsa-44/vectors.json), [Ed25519](../testdata/signatures/ed25519/vectors.json) or [hybrid](../testdata/signatures/hybrid/vectors.json). Each JSON file supplies method, target, trusted profile and a keys object mapping IDs to standard base64 raw public keys. For each case set verification time to now (Unix seconds), install headers verbatim, base64-decode body once and compare verification success with accept. The expired case is exactly at expiry. No network is needed.

## Probe a disposable receiver

Use an isolated, empty test store and disable all downstream calls. Anyone can reproduce these test identities. Never trust their public keys in a live deployment. Configure your test endpoint with the chosen fixture's keys, signature-only authentication, Connection local mapped to account test, and the note.create contract from `awaitok init`. Run from the initialized directory with the receiver listening at the exact URL below.

```sh
printf '%s' '{"title":"probe","content":"test"}' > example.json
awaitok test-executor --url http://127.0.0.1:9000/webhook \
  --contract note.create.json --payload example.json \
  --profile ml-dsa-44 --connection local --external-account-id test
```

Substitute your contract, synthetic payload, profile and binding as needed. Omitting the external ID exercises server-side mapping. The CLI uses numeric HTTP loopback only, bypasses proxies and refuses redirects. It signs fresh samples with public test identities and a synthetic configuration fingerprint. No deployment file is read.

Expect 200 or 201 for the valid request and retry, then 400, 401 or 403 for altered bytes, expiry and invalid signatures. Hybrid corrupts each signature separately. Unexpected results and transport errors fail the command. Independently inspect durable state for exactly one new effect on the expected account. The CLI reports this as unverified. Run `go test ./cmd/awaitok -run TestExecutorConformance -count=1` from the repository root for a complete local example that checks the stored note count.

## Use the Go verifier from a separate module

The local module name is `awaitok`. With Go 1.27 or newer and a reviewed
checkout available during the build, run these commands from your executor
module, replacing the path with the checkout root.

```sh
go mod edit -require=awaitok@v0.0.0 -replace=awaitok=/absolute/path/to/awaitok
go mod tidy
```

Add the import shown above before running tidy. Pin the checkout revision
in your build process. Only the compiled executor needs to run alongside
its own trust configuration and durable storage.
