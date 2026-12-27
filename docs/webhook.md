# AwaitOK executor protocol v1

An approval covers one immutable revision. AwaitOK sends its exact UTF-8 JSON bytes in an HTTPS POST with Content-Type `application/json`. Plain HTTP is for loopback testing only. Allow room for the ML-DSA signature in your header limits. Bound the body to 1 MiB and set read deadlines.

## Signed request

The base template covers a delivery without files or result reporting.
Check the expected features against the trusted Connection configuration.
Reject deliveries that require unsupported features.

The body is an object. Read [a complete example](../testdata/signatures/ed25519/vectors.json) by decoding the first case's `body` from standard base64. Preserve whitespace, escapes and member order until verification is complete.

| Field | Meaning |
| --- | --- |
| action_id, revision | Canonical lowercase hyphenated UUID and positive integer |
| type, contract_sha256 | Operation and lowercase hex SHA-256 of exact contract file bytes |
| payload | Object to validate against the trusted contract |
| connection_id, connection_label | Deployment-local Connection and display name |
| external_account_id | Optional nonblank account identifier. Compare exactly when present. |
| destination | Exact configured target URI, without query or fragment |
| signature_profile, auth_mode, auth_header | Selected profile and authentication settings. Header name applies to API keys. No credential values. |
| files | Optional [attachment manifest](attachments.md#signed-download-access) for this revision. |
| requested_outputs | Optional sorted list of [requested output paths](workflows.md#outputs-on-demand), for example `["/pdf"]`. Required fields always apply. |
| config_sha256 | Opaque fingerprint of the approved configuration |

Use the [RFC 9530](https://www.rfc-editor.org/rfc/rfc9530) field value `sha-256=:BASE64:` for Content-Digest. BASE64 encodes the 32-byte SHA-256 of the entire body. Idempotency-Key concatenates action_id, a literal dot and revision in decimal without leading zeroes. Recompute both before accepting.

Use [RFC 9421](https://www.rfc-editor.org/rfc/rfc9421.html) with the following exact signature base template. Substitute the uppercase placeholders. Encode with LF between lines and no final LF. DIGEST includes the algorithm and delimiters.

```text
"@method": POST
"@target-uri": URI
"content-type": application/json
"content-digest": DIGEST
"idempotency-key": KEY
"@signature-params": ("@method" "@target-uri" "content-type" "content-digest" "idempotency-key");created=C;expires=E;keyid="ID";alg="ALG"
```

For each enabled feature append these fields after `idempotency-key` in
the order shown. Use the same order in the covered component list for
each signature. Keep `@signature-params` last in the signature base.

| Condition | Additional components | Verified Go fields |
| --- | --- | --- |
| Nonempty file manifest | `awaitok-files-token`, `awaitok-files-expires` | `Envelope.Access` |
| Connection with `result_url` | `awaitok-execution-id` | `Envelope.ExecutionID` |
| Bearer result reporting | `awaitok-result-token`, `awaitok-result-expires` | `Envelope.ResultAccess` |

For example, a webhook with files and bearer results uses this component list.

```text
("@method" "@target-uri" "content-type" "content-digest" "idempotency-key" "awaitok-files-token" "awaitok-files-expires" "awaitok-execution-id" "awaitok-result-token" "awaitok-result-expires")
```

These values travel in headers. Redact both tokens from proxy and application logs.

C and E are integer Unix seconds. Require E = C + 60 and C ≤ current time < E independently for each signature. ID consists of 1–128 ASCII letters, digits, dots, underscores or hyphens. Pin ID, algorithm and raw public key out of band. Never fetch keys or negotiate from the message.

| Trusted profile | sig1 | sig2 |
| --- | --- | --- |
| ml-dsa-44 (default) | ml-dsa-44 | absent |
| ed25519 | ed25519 | absent |
| hybrid | ml-dsa-44 | ed25519 |

Sign the entire base separately per algorithm using its own parameters. ML-DSA-44 uses [httpsig-pq v1.0.1](https://c2sp.org/httpsig-pq@v1.0.1) with empty context, a 1312-byte public key and 2420-byte signature. Pure Ed25519 uses a 32-byte public key and 64-byte signature. AwaitOK private files contain a 32-byte ML-DSA seed or 64-byte Ed25519 seed plus public key. Receivers need only public keys.

Signature-Input starts with `sig1=` followed by the exact parenthesized component list and parameters above. Signature starts with `sig1=:BASE64:` using standard padded base64 of the raw signature. For hybrid append comma and one space then the corresponding sig2 member in each field. Require distinct key IDs and independent keys. Reject missing, extra, repeated, out-of-order or invalid members. Require exactly one instance of each signed header and each signature field.

Check the request method, host, path and query against trusted settings. Use the exact configured external URI for the signature base, even behind a TLS terminator. Ignore caller forwarding headers. Verify all signatures, body digest, destination and key agreement before authorizing the [account and effect](writing-executors.md).

## Delivery

Only 200 and 201 acknowledge responsibility. No response body is required. AwaitOK retries all other statuses and transport failures within its attempt and retention limits, without following redirects. Each retry signs the same bytes and key again under the approved profile. For example, if the receiver commits revision 2 and its 201 is lost, the retry carries the same UUID.2 and digest. Return 200 after finding the matching durable record. After an unacknowledged delivery, reconcile the effect before repeating it. A confirmed [soft failure](#execution-results) explicitly indicates that no effect occurred.

## Delivery limits

Connections with the same exact destination URL share one limit and must
use matching settings. The default is one in-flight request per destination.
Up to 32 requests run concurrently across the process. Set the following
object inside each relevant Connection to allow two requests and pause
after five consecutive failures.

```json
{
  "delivery": {
    "max_in_flight": 2,
    "failure_threshold": 5,
    "cooldown_seconds": 30
  }
}
```

Omit `failure_threshold` to disable the circuit breaker. While paused,
due jobs keep their attempts. After the cooldown and all previous requests
finish, one due request probes the target. HTTP 200 or 201 restores normal
delivery. Other results restart the pause. Breaker state is process-local.
Durable attempts, leases, delivery keys and retry deadlines survive restart.
Parallel delivery does not guarantee completion order.

## Rotate signing keys

Give each generation a new key ID. First install both public keys at the
executor. Use the verifier's optional `KeyWindows` to bound overlap. Once
enabled, the map must include every trusted ID, including both algorithms
for hybrid signatures. Times are Unix seconds. A zero bound is open.

```go
verifier.KeyWindows = map[string]webhook.KeyWindow{
    "old": {NotAfter: cutover.Add(10 * time.Minute).Unix()},
    "new": {NotBefore: cutover.Add(-time.Minute).Unix()},
}
```

At cutover, atomically replace the deployment JSON with the new key file
paths and IDs. Send `SIGHUP` to the running Go process. With Compose use
`docker compose kill -s HUP awaitok` after confirming the new files are
visible inside the container. A read-only directory mount lets the process
see file replacements. Check for `signers_reloaded` in the logs.

AwaitOK validates the deployment and loads all required outbound private
keys before swapping them together. A changed set of signature profiles,
a different key under a previously used ID for the same algorithm during
this process, or an invalid configuration keeps the previous set active
and logs `signer_reload_rejected`. Other configuration changes require a
restart. Keep both public keys trusted through in-flight deliveries and
the 60-second signature lifetime. The receiver
checks creation against the lower bound and receipt against the exclusive
upper bound. Remove retired keys after the overlap. Keep the approved
signature profile unchanged. Changing pinned executor credentials for
downloads or result reports changes the Connection binding.

## Execution results

The [executor SDKs](executor-sdks.md#report-results-and-transfer-files) handle callbacks, uploads and verified downloads.

A 200 or 201 acknowledges durable receipt. An executor may later report
one outcome per execution. Configure a separate top-level listener, for example
`"result_listen": "127.0.0.1:8084"`. Forward only the result path from a
dedicated HTTPS origin and preserve its Host header. Use a private container
network and a reachable bind address if the proxy is in another container.

Set `executor_auth.mode` explicitly on every Connection with a `result_url`.
It also controls file download authentication for that Connection. The
outbound action is always signed by AwaitOK. The executor chooses neither
the authentication mode nor the result endpoint at runtime.

| Connection mode | What the executor sends back |
| --- | --- |
| `bearer` | A short-lived token issued by AwaitOK and the execution ID |
| `signature` | A signed HTTP request using the locally pinned executor key |

Set top-level `"require_signed_results": true` to reject bearer result
configurations at startup. This policy allows Connections without result
reporting. It does not force signing of file-only downloads. A signature
route never falls back to bearer authentication. Changing mode or bearer
lifetime changes the approval binding.

### Missing results

Set `result_timeout_seconds` on a Connection with `result_url`. Omission
disables monitoring. Values range from 1 to 86400 seconds. In bearer mode
choose a timeout below `result_token_ttl_seconds` and allow for transit
time. Token validity starts at signing. The timer starts at HTTP 200 or
201. The [example](../examples/config/results.json) allows 15 minutes.

Each acknowledged execution keeps its deadline across restarts. On the
first sweep past the deadline, AwaitOK records `execution_overdue`, shows
`overdue` in History and counts the execution in `awaitok_executions_overdue`.
Subscribe to `execution.overdue` for an alert. The original delivery remains
acknowledged. No retry, token refresh or terminal outcome follows from time
alone. A valid late callback clears the alert. A subsequent acknowledged
round after `soft_fail` gets its own deadline. Payload purge removes pending
deadlines. Choose a timeout comfortably inside the retention window.

### Bearer execution results

See the [complete deployment example](../examples/config/results.json) or merge these settings into Connection `personal` for a keyless executor.

```json
{
  "result_url": "https://results.example.org/v1/results/personal",
  "executor_auth": {"mode": "bearer"},
  "result_token_ttl_seconds": 3600
}
```

Use HTTPS for both endpoints. Only a loopback IP may receive the original
webhook over HTTP during development. AwaitOK signs two additional headers
after `"awaitok-execution-id"` in order, `"awaitok-result-token"` and
`"awaitok-result-expires"`. The token starts with `akr_` and contains 32
random bytes encoded as unpadded Base64url. Expiry is in Unix seconds.
The TTL defaults to 3600 seconds and accepts 1 through 86400 seconds.

After verifying the webhook, keep `Envelope.ExecutionID` and
`Envelope.ResultAccess` in protected job storage. These fields are omitted
from JSON serialization. Never log the token. Send the callback only to
the trusted, locally configured URL and disable redirects.

```go
req, err := original.NewBearerResultRequest(ctx, resultURL, "succeeded", time.Now())
```

```http
POST /v1/results/personal HTTP/1.1
Host: results.example.org
Authorization: Bearer akr_<token>
AwaitOK-Execution-ID: ake_<execution>
Content-Type: application/json

{"outcome":"succeeded"}
```

A token authorizes one execution outcome, including a request for a soft
retry. Anyone possessing it and the matching execution ID can report that
outcome. Use signature mode when the executor must prove its identity.
AwaitOK stores only the token hash and resolves the action and revision
from the execution record. File tokens cannot authorize callbacks.
Each transport attempt issues a fresh token. Previous grants for the same
execution remain usable until expiry or payload purge. A soft retry gets
a new execution ID. An expired token returns 401. There is no refresh
endpoint or automatic redelivery on expiry. Allow for queue and retry time.

### Signed execution results

Merge the following settings into Connection `personal`. The executor holds
the private key. Use a separate key from AwaitOK's delivery signer. Mount
the public key relative to the deployment file.

```json
{
  "result_url": "https://results.example.org/v1/results/personal",
  "executor_auth": {
    "mode": "signature",
    "profile": "ml-dsa-44",
    "ml_dsa_44": {"key_id":"worker-1","public_key_file":"keys/worker.pub"}
  }
}
```

```mermaid
sequenceDiagram
    participant A as AwaitOK
    participant E as Executor
    A->>E: Signed action, stable delivery key
    E->>E: Persist job and deduplicate
    E-->>A: 201
    A->>A: Record delivered
    E->>E: Complete job and persist outcome
    E->>A: Signed POST /v1/results/personal
    A->>A: Record outcome and audit event atomically
    A-->>E: 201 or 200 on replay
```

After verifying the original request, retain its action ID, revision,
Connection ID, configuration digest and `Envelope.ExecutionID`. Pin the
callback URL locally.
Generate a fresh signed request for each retry and disable redirects.

```go
req, err := executorSigner.NewResultRequest(ctx, resultURL, original, "succeeded", time.Now())
```

The request uses the webhook signature format and the original delivery
key. The JSON envelope has type `awaitok.result.v1`, destination equal to
the callback URL, the original action ID, revision, Connection ID and
configuration digest, and a string outcome as payload, or an object when it includes a
[message](#explain-a-result), [structured output or upload request](workflows.md#report-outputs-from-an-executor). The body limit is 16384 bytes. No file token is sent.

### Explain a result

Add an optional message to tell reviewers what went wrong. It works with
every outcome and in both modes.

```json
{"outcome":"hard_fail","message":"Card declined by the bank"}
```

```go
req, err := original.NewBearerResultRequest(ctx, resultURL, "hard_fail", time.Now(), "Card declined by the bank")
req, err = executorSigner.NewResultRequest(ctx, resultURL, original, "hard_fail", time.Now(), "Card declined by the bank")
```

A signed callback carries the same object as its payload. For an outcome alone, the signed payload stays a plain string. Upgrade AwaitOK before executors start
sending messages, because older versions reject them.

History shows the message as plain text next to the result. AwaitOK removes
control characters and shortens it to 1000 characters. Never include
credentials or raw stack traces. Only users with the history grant can read
it. It does not appear in `get_action`, notifications, logs or audit exports.
It is deleted with the payload, or with its audit event if that expires first.

### Callback responses

For either mode, the first outcome for an execution ID returns 201. An identical outcome returns 200 and
keeps the first message. A
conflicting outcome, changed accepted output or a callback before delivery is recorded returns 409.
Retry an early report with bounded backoff, then reconcile persistent
conflicts. Invalid signatures return 401. Stale bindings, purged actions
and wrong revisions return 404. Report before payload retention expires.
A changed result URL or executor key requires reviewing the new binding.

Configure [workflow notifications](notifications.md#resume-an-agent-workflow) to alert a runner when the outcome arrives.
The action history and the owner's `get_action` expose the outcome.
`delivery_status` stays `delivered` even when `execution_status` is `failed`.
If the latter is absent, no terminal report has been recorded.

### Execution identity and retries

| Report | Behavior |
| --- | --- |
| `succeeded` | Record terminal success. |
| `hard_fail` or legacy `failed` | Record terminal `failed` and stop. |
| `soft_fail` | Confirm that no effect occurred and request another attempt. |

For Connections with `result_url`, AwaitOK sends a random 256-bit
`AwaitOK-Execution-ID` (`ake_` followed by unpadded Base64url). The webhook signature covers
`"awaitok-execution-id"` after any file headers. Both callback modes return
this ID. Signed callbacks include it in the signature. Update executor verification
before enabling callbacks. Store the ID separately when serializing an
envelope. It is a public correlation value carried only in the header.
Ordinary HTTP acknowledgments require no executor signing key.

Keep one durable record per delivery key. The approved bytes, digest and
delivery key stay fixed. A transport retry keeps the execution ID, including
after a restart. Deduplicate that attempt and replay its stored result.
A new ID permits another execution only if the previous attempt durably
ended in `soft_fail`. Remember previous IDs to reject delayed duplicates.
Never repeat an already committed effect. An upstream timeout or missing
acknowledgment is insufficient evidence to report `soft_fail`. Reconcile
uncertain operations first.

AwaitOK atomically records the soft failure and schedules redelivery with
the action's exponential backoff and remaining `max_attempts`. The first
soft failure starts the unresolved retention clock if necessary. A new
round gets a new ID. Exhaustion stops automatic retries. If the required
attachment records are gone, delivery becomes `unknown`. A missing callback
alone never schedules redelivery.

```mermaid
sequenceDiagram
    participant A as AwaitOK
    participant E as Executor
    A->>E: POST key K, execution A
    E-->>A: 201
    E->>A: Signed soft_fail for A
    A-->>E: 201
    Note over A: Wait for backoff
    A->>E: POST key K, execution B
    Note over A,E: HTTP response lost
    A->>E: Retry key K, execution B
    E-->>A: 200 from durable receipt
    E->>A: Signed succeeded for B
    A-->>E: 201
```
