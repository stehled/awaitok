# Write and test an executor

For a runnable example, [start the local receiver](publishing-webhooks.md#run-a-local-receiver).

Start with the [v1 protocol](webhook.md) and [local note receiver](../examples/local/executor/executor.go). Keep each trusted deployment's keys and account bindings together. Pin the profile and URI in receiver configuration. Add replacement public keys before switching signers and retain old keys until outstanding signatures expire.

## Verify and authorize

The public Go package consumes the bounded body. This example uses a previously loaded raw ML-DSA public key and a trusted external URL.

```go
import (
    "awaitok/pkg/webhook"
    "crypto/mldsa"
    "net/http"
)

func verify(r *http.Request, target string, raw []byte) (webhook.Envelope, string, error) {
    pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), raw)
    if err != nil {
        return webhook.Envelope{}, "", err
    }
    v := webhook.Verifier{
        TargetURI: target, Profile: webhook.MLDSA44,
        Keys: map[string]*mldsa.PublicKey{"primary": pk},
    }
    return v.Verify(r)
}
```

For Ed25519 supply Ed25519Keys keyed by ID and set Profile to webhook.Ed25519. Hybrid requires both maps and webhook.Hybrid. Leave Now unset for the system clock. Fail closed on any error.

1. Look up the verified deployment and Connection ID in a trusted mapping. Require one authorized account, a permitted type, a known contract hash and a valid payload. Compare any external account ID exactly. Never route by display label, proposer or payload.
2. Enforce the configured authentication mode in addition to signatures. If configured, validate the bearer or API key against the same account. Reject missing, wrong-account and ambiguous credentials. Keep secrets out of logs.
3. In one transaction insert the returned key scoped to the deployment, Envelope.ContentDigest, account and local effect or durable job. Enforce uniqueness under concurrency. Commit before returning 201. For a duplicate compare the stored digest and account, returning 200 for a match or 409 for conflicting content. Verify every attempt before looking up duplicates.
4. Keep records through all retries and potential manual recovery. For external effects propagate a downstream idempotency key or reconcile uncertain outcomes before repeating them. HTTP success alone cannot establish one effect.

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
