# Attachments

An agent reserves a file over MCP, uploads its bytes over HTTP and proposes an
action with the returned UUID. Reviewers see the file manifest. After approval,
the executor downloads the files from a separate origin. The 1 MiB JSON limit
continues to apply to MCP and the complete webhook body.

An executor can also [return a generated file](workflows.md#upload-a-generated-file).

The [executor SDKs](executor-sdks.md#report-results-and-transfer-files) handle callbacks, uploads and verified downloads.
For example, one invoice PDF can appear in the producer's History and serve
as input to two email Actions. Each Action requires its own access checks.
The shared file counts once against storage. Deleting a reference revokes
access through that Action. Only the final deletion removes the stored bytes.

## Try it locally

Run the [integration test](../cmd/awaitok/files_test.go) from the repository root with Go 1.27.

```sh
go test -count=1 -v -run '^TestAttachmentDelivery$' ./cmd/awaitok
```

It starts AwaitOK, a local HTTP receiver and a temporary data directory.
It uploads two synthetic files, removes one in review, rejects the stale
approval and delivers the second revision. The receiver returns 503 once,
then 201. The test verifies both grants after acknowledgement, byte ranges
from disk and denial of access to the removed file.

## Configuration

Files are disabled by default. Start with [files.json](../examples/config/files.json)
and its pinned [note.files.json](../examples/config/note.files.json). Validate them together.

```sh
go run ./cmd/awaitok validate examples/config/files.json
```

Replace the example hosts, identity settings, public keys, signing key path and
destination before serving. Keep one replica per SQLite volume. Forward
`https://files.example.org/v1/` to the optional listener at `127.0.0.1:8083`.
Preserve Host, Authorization, Content-Length, If-None-Match, Range, Signature and Signature-Input.
Use a dedicated HTTPS origin. A local test can use HTTP with a numeric loopback
host and port matching the listener. For containers, set a private network
listener and route through the proxy. Keep MCP and UI on their own gateways.

Do not forward browser cookies or inject the gateway's bearer token on this
route. The Files API accepts its own bearer tokens and rejects requests with
an Origin header or query parameters. Redact Authorization, MCP results and
the two file access headers in traces and proxy logs. Keep upload URLs and
tokens out of prompts and action payloads.

| Setting | Meaning |
| --- | --- |
| `files.grants.upload` | Roles that may reserve, inspect and delete their own files |
| `files.public_base_url`, `files.listen` | External origin without a trailing slash and the listener behind it. The host must differ from the MCP and UI hosts. |
| `files.allowed_content_types` | Exact MIME types after Go content sniffing, without parameters |
| `files.min_free_bytes` | Free space to leave on the attachment volume, default 268435456 (256 MiB) |
| `files.upload.max_file_bytes` | Maximum size of one file |
| `files.upload.max_user_bytes`, `files.max_storage_bytes` | Per-principal and global byte budgets, including reservations and retained files |
| `files.upload.token_ttl_seconds` | Upload deadline from reservation, default 900 |
| `files.upload.unattached_ttl_seconds` | Time to propose after successful upload, default 3600 |
| `files.download.token_ttl_seconds` | Default and ceiling for a download grant, default 3600 |
| `files.upload.max_concurrent_uploads` | Uploads in progress at once, default 8. Uploads never use download slots. |
| `files.upload.max_concurrent_uploads_per_user` | Share of the upload slots one user can hold, default half and at least 1. Output files count against their Connection. |
| `files.download.max_concurrent_downloads` | Downloads in progress at once, default 8 |
| `connections.<id>.files` | Explicit opt-in with `enabled`, `max_files`, `max_total_bytes` and optional shorter `download_token_ttl_seconds` |

The contract marks each file ID explicitly. A regular UUID stays ordinary data.
This example allows up to three distinct text files.

```json
{
  "type": "array",
  "maxItems": 3,
  "uniqueItems": true,
  "items": {
    "type": "string",
    "format": "uuid",
    "x-awaitok-file": {
      "contentTypes": ["text/plain"],
      "maxBytes": 1048576
    }
  }
}
```

## Upload and propose

```mermaid
sequenceDiagram
    participant A as Agent
    participant M as MCP
    participant F as Files API
    participant S as SQLite
    participant D as File storage
    A->>M: create_upload(filename, content_type, size, request_id)
    M->>S: Reserve quota and store token hash
    M-->>A: file_id, PUT URL, token, expiry
    A->>F: PUT raw bytes with upload token
    F->>D: Stream bytes, verify length, sync and publish
    F->>S: Commit SHA-256 and consume token
    F-->>A: 201 Created
    A->>M: propose_note_create(connection, payload with file_id)
    M->>S: Check owner and limits, bind manifest to revision 1
    M-->>A: Pending action ID and review URL
```

Call `create_upload` with these arguments for a file containing exactly
`hello` followed by a single LF.

```json
{"filename":"draft.txt","content_type":"text/plain","size":6,"request_id":"draft-1"}
```

The result contains `file_id`, `status: pending_upload` and an `upload` object
with `method`, `url`, `token` and `expires_at` in Unix seconds. An authorized
client supplies the token via a protected header. The following example reads
it from a private file containing one line, `Authorization: Bearer aku_…`.

```sh
printf 'hello\n' > draft.txt
curl --fail --request PUT --header @upload.headers \
  --header 'If-None-Match: *' --header 'Content-Type: text/plain' \
  --upload-file draft.txt "$UPLOAD_URL"
```

PUT writes the complete content at the reserved URL. Send the exact byte
length with no compression. An interrupted upload can restart from byte zero
before expiry. A successful write consumes the token. If the reply is lost,
call `get_file` with `{"file_id":"…"}` to check the status. Repeating the optional
reservation key with identical metadata rotates a pending token without
extending its lifetime. Different metadata yields a 409 tool conflict while
the reservation exists. `delete_file` takes the same ID and only deletes an
unattached file owned by the caller.

Use the actual UUID in the proposal. The proposal request ID is independent
of the upload request ID.

```json
{
  "connection": "local",
  "request_id": "note-1",
  "payload": {
    "title": "Draft",
    "content": "Please review the attached text.",
    "attachments": ["22729c24-3eaa-499f-88ec-5bbf8c06a39c"]
  }
}
```

Ownership uses the verified issuer and subject. Two agents acting for the
same principal share that identity. The caller needs the normal action
`propose` and Connection `use` grants. A file binds to one action. Replaying
the original proposal after a reviewer edits it returns the same action.
Another proposal must obtain its own files.

## Review

```mermaid
stateDiagram-v2
    [*] --> Reserved
    Reserved --> Ready: Complete upload
    Reserved --> Deleted: Expire or delete
    Ready --> Deleted: Expire or delete
    Ready --> Attached: Commit proposal
    Attached --> Attached: Edit creates a pending revision
    Attached --> Deleted: Rejection or expiry
    Attached --> Retained: Delivery acknowledged or unresolved
    Retained --> Deleted: File retention expires
    Deleted --> [*]
```

An approve rule falls back to manual review for any nonempty manifest.
Reject and blocked decisions still apply. The UI shows the escaped filename,
ID, MIME type, size and SHA-256. Downloading requires `read_files` on **both**
the action and Connection, plus approval access for a current pending or blocked
revision or history access for a retained revision. Retry alone grants no file
access. The same checks apply to previews.

In review and history, select the filename to open plain text, PNG, JPEG,
GIF, WebP or PDF in a new tab. Your browser may download PDFs if its viewer
is disabled. Use **Download** to save a copy. Other formats and executor
requests always use the download response. Treat file contents as untrusted.
Content sniffing cannot detect malware.

Grant an array path such as `/attachments` in `edit_paths` to permit removal
of direct file items. A single optional file property uses its own path.
The resulting payload must validate again. Reviewers cannot replace IDs or
add files. Removed files remain available to authorized history readers for
the original revision. The new revision requires a separate approval.

## Storage and retention

AwaitOK streams attachments through the internal `blob.Store` interface.
The bundled filesystem implementation stores each file beside the database
under `files/<first two ID characters>/<file_id>.blob`. Only server-generated
IDs determine paths. Keep this directory private and outside the web root.
SQLite tracks ownership, size, SHA-256, grants and hashes of random 256-bit
capability tokens. Attachment content stays on disk outside SQLite.

A PUT writes a private `.blob.part` file while computing SHA-256. After
checking the length and syncing the file, AwaitOK publishes it with a hard
link that cannot overwrite an existing file. Downloads support byte ranges.
Startup removes incomplete writes and verifies the size and SHA-256 of every
completed file before serving requests. Allow startup time proportional to
the total retained bytes. Missing or corrupt files stop startup.

Each owner can have at most 100 unbound reservations and ready files combined.
The retention worker checks for expired files every 250 ms in bounded batches.

| File state | Default deletion time | Setting |
| --- | --- | --- |
| Reserved or partly uploaded | 15 minutes after reservation | `files.upload.token_ttl_seconds` |
| Uploaded and unattached | 1 hour after upload completion | `files.upload.unattached_ttl_seconds` |
| Delivered input | 24 hours after HTTP 200 or 201 | `files.retention.delivered_seconds` |
| Generated output | 24 hours after AwaitOK accepts the successful result | `files.retention.delivered_seconds` |
| Rejected or expired action | On rejection or the expiry sweep | Immediate |
| Unresolved delivery | 7 days from the first suspension, retry exhaustion or `soft_fail` | `files.retention.unresolved_seconds` |

For a generated file, the producer's window starts when AwaitOK accepts the
result, even if execution took longer than the input file window. An identical
replay leaves the original deadline unchanged. Payload expiry caps both windows.
Each consumer acquires its own reference when AwaitOK resolves the inputs.
Allow enough time for other dependencies to complete before the producer's
reference expires.

For abandoned reservations and unused uploads, cleanup deletes the entire
`uploads` row. This frees quota and releases the reservation
request ID. Retrying a pending reservation does not extend its deadline.

Rejection revokes access in the decision transaction. Expiry does so during
the retention sweep. Both apply to every revision. Each deleted upload
queues its file ID in the same transaction. After commit AwaitOK removes
the file and any partial upload. Failed deletions stay queued for the next
sweep or restart, so disk usage may temporarily exceed the quota.

A retry does not reset the seven-day window. An in-flight attempt can finish.
When unresolved files expire, delivery of a revision requiring them becomes
`unknown` and cannot resume. Reconcile the outcome with the executor.
Revisions without attachments keep the regular delivery retry window.

The 24-hour clock starts when AwaitOK records the executor's acknowledgement.
It applies to all files of the action, including those removed during review.
An outstanding grant delays early cleanup until it expires. Payload retention
sets the upper bound. The manifest and SHA-256 remain in history until payload
purge. Retrying does not reset the unresolved deadline.

For example, the sample Connection issues a 15-minute grant. If a webhook
arrives at 10:00 and the executor acknowledges at 10:01, it can start a
download at 10:05. The token expires at 10:15 even though the bytes normally
remain until 10:01 the next day. Size the grant for queue latency and all
download requests, including retries.

When a byte budget is full, AwaitOK refuses new reservations. It does not
evict earlier files. Budget extra space for database pages, journals and
[backups](backup.md). Deleting rows frees pages for reuse and may leave the
database file at its previous size.

## Check file storage

Run the following command against the service data directory. Stop writes
first for a consistent result. A live PUT or purge can produce transient
findings between the database query and the directory scan.

```sh
AWAITOK_DATA_DIR=/srv/awaitok/data awaitok files reconcile
```

The command opens SQLite read-only and scans regular files in the managed
layout. It skips symbolic links and unrelated paths. It never migrates the
database, creates directories, deletes files or starts workers. A clean run
exits 0. Findings produce JSON on stdout and exit 1. Treat any execution
error or missing report as a failed check.

```json
{"checked":3,"pending_deletes":1,"orphaned":["ab1234"],"incomplete":[],"missing":[],"wrong_size":[]}
```

- `checked` counts managed files on disk. `pending_deletes` counts queued
  IDs, including files already removed. These jobs are excluded from findings.
- `orphaned` lists IDs without an upload or deletion record. A `.part`
  suffix identifies a staging file. Confirm the correct volume and database
  pair before moving anything to quarantine.
- `incomplete` lists unfinished writes with metadata. An unused reservation
  with no bytes is normal. Startup recovers interrupted reservations.
- `missing` and `wrong_size` indicate completed uploads requiring investigation.
  Restore the matching [backup](backup.md) if needed. This scan compares
  sizes only. Startup also verifies SHA-256.

On Linux and macOS, each new reservation checks the available bytes after
accounting for all pending reservations and the proposed upload. PUT checks
again, counting the full size of concurrent writers. If the check fails or
free space cannot be measured, new reservations fail and PUT returns HTTP
507 without consuming the token. Use a volume that supports free-space
reporting. Size the reserve for SQLite journals and other local writers.
These checks cannot prevent other processes from filling the volume.

The first deletion retry waits one second. Each failure doubles the delay
up to a maximum of five minutes. SQLite persists the schedule across restarts. Busy
uploads are deferred for one second. Each sweep selects up to 128 due jobs.

### Attachment metrics

Enable `management.metrics` on the private management listener. All samples
below use the `awaitok_files_` prefix without file, token or user labels.

| Suffix | Meaning |
| --- | --- |
| `stored`, `stored_bytes` | Completed uploads and their logical bytes |
| `reserved_bytes`, `quota_bytes` | Pending reservations and configured global budget |
| `available_bytes`, `min_free_bytes` | Filesystem space available to AwaitOK (−1 if unknown) and configured reserve |
| `pending_deletes`, `retrying_deletes` | All queued deletions and the subset with failures |
| `upload_bytes_total`, `download_bytes_total` | Committed upload bytes and response content bytes, including ranges |
| `write_errors_total`, `delete_errors_total` | Failed writes or finalizations and failed deletion attempts |
| `space_refusals_total` | Reservation and PUT space checks that failed |

Counters ending in `_total` reset on restart. The other values are gauges.
Stored bytes exclude orphaned and queued files. For alerts, compare free
space to the reserve and flag a persistent retry backlog. For example,
evaluate these PromQL expressions separately for five minutes.

```promql
awaitok_files_available_bytes <= awaitok_files_min_free_bytes
awaitok_files_retrying_deletes > 0
increase(awaitok_files_space_refusals_total[10m]) > 0
```

## Signed download access

```mermaid
sequenceDiagram
    participant H as Reviewer
    participant A as AwaitOK
    participant E as Executor
    participant F as Files API
    H->>A: Approve revision and hash
    A->>A: Commit decision and outbox together
    loop Each delivery attempt
        A->>E: Signed POST with frozen manifest and fresh grant
        E->>E: Verify signature, digest, account and idempotency key
        E-->>A: 200 or 201 once responsibility is durable
    end
    loop Each approved file
        E->>F: GET scoped path with download token
        F-->>E: File bytes or requested range
        E->>E: Check total size and SHA-256 before use
    end
```

The signed JSON includes a top-level `files` array. Each entry contains
`id`, `filename`, `content_type`, `size` and lowercase hex `sha256`. Payload
fields refer to entries by ID. The body and idempotency key remain identical
across retries. This example assumes no result reporting. Insert these
lines after the idempotency key in the [signature base](webhook.md#signed-request)
and extend each signature's covered components in exactly this order.

```text
"awaitok-files-token": akd_TOKEN
"awaitok-files-expires": UNIX_SECONDS
"@signature-params": ("@method" "@target-uri" "content-type" "content-digest" "idempotency-key" "awaitok-files-token" "awaitok-files-expires");created=C;expires=E;keyid="ID";alg="ALG"
```

When [result reporting](webhook.md#signed-request) is enabled, append the
execution ID and any bearer result fields after the file fields. Update
`@signature-params` to cover the full list in the same order.

The webhook signature authenticates AwaitOK to the executor. To require the
executor to authenticate downloads too, enable [executor signatures](#executor-signatures).

The webhook signature lasts 60 seconds. The download token has a separate
expiry and covers one action, revision and Connection. Each retry issues a
fresh token. Earlier grants can remain valid until their own deadlines.
A 200 or 201 does not revoke them. Fileless deliveries omit both headers
and the manifest.

Pin the Files API origin in executor configuration. Use
`GET /v1/actions/{action_id}/revisions/{revision}/files/{file_id}` with
`Authorization: Bearer akd_…`. HEAD and Range are supported. Verify the
complete file after reassembly. Never follow redirects with the credential.

With an [executor SDK](executor-sdks.md), verify the delivery with `Trust.Verify`
and check the durable receipt first. For each file, `DownloadFile` publishes
the target only after checking the size and SHA-256.

```go
if err := client.DownloadFile(ctx, envelope, file.ID, localPath); err != nil {
    return err
}
```

Choose local storage names independently of user filenames. Deduplicate by the signed
idempotency key and check the original digest. A retry may update the
download grant on an existing job without repeating its effect. For
asynchronous work, persist the job and protect the token before returning
success. There is no independent token refresh endpoint. If queue latency
could exceed the grant lifetime, finish staging before acknowledging.

## Executor signatures

The default `executor_auth` mode is `bearer`. Anyone with a valid download
token can read its approved files until expiry. For sensitive files choose
`signature` on the Connection. A token then authorizes one approved revision
and the executor must prove possession of its own private key for each read.
The approval UI and the agent's upload flow keep their existing credentials.

```mermaid
sequenceDiagram
    participant A as AwaitOK
    participant E as Executor
    participant S as SQLite
    participant D as File storage
    A->>S: Save token hash, executor key fingerprint and scope
    A->>E: POST signed by AwaitOK with temporary token
    E->>E: Verify webhook and persist job
    E-->>A: HTTP 200 or 201
    E->>A: GET with token and executor signature
    A->>A: Check grant, manifest and signature
    A->>S: Claim unique nonce for this key fingerprint
    S-->>A: First use
    A->>D: Open approved file by ID
    D-->>A: Requested bytes
    A-->>E: File bytes
    E->>E: Verify size and SHA-256
```

Generate a separate key pair on the executor host with the AwaitOK CLI.

```sh
awaitok keygen --alg ml-dsa-44 executor.key executor.pub
```

Keep `executor.key` on the executor. Transfer the raw public key through
a trusted channel to `keys/executor.pub` under the deployment directory.
Mount it read-only. Merge the [example object](../examples/config/executor-auth.json)
as `connections.local.executor_auth` into [files.json](../examples/config/files.json).

```json
{
  "mode": "signature",
  "profile": "ml-dsa-44",
  "ml_dsa_44": {
    "key_id": "executor-1",
    "public_key_file": "keys/executor.pub"
  }
}
```

For `ed25519`, use the `ed25519` object with the same fields and generate the
key with `--alg ed25519`. For `hybrid`, supply both objects with distinct IDs
and independent keys. Both signatures must verify. Run `awaitok validate` with
the deployment path. Missing key files and incompatible key lengths stop startup.
Keep the executor's private keys separate from AwaitOK's webhook signing keys.

The Connection fingerprint includes the executor profile, key IDs and public
key material. Changing the mode or rotating a key invalidates earlier grants
and changes the binding for outstanding actions on that Connection. Drain
pending reviews and deliveries before rotating, or submit new proposals.
A signing failure never triggers a fallback to bearer mode.

### Sign a download in Go

After verifying the webhook and authorizing the account, construct a
`webhook.Signer` with the executor's private key. This example uses Go's
`crypto/mldsa` and the raw seed produced by the CLI.

```go
key, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
if err != nil {
    return err
}
signer := webhook.Signer{
    Profile: webhook.MLDSA44,
    MLDSAKeyID: "executor-1",
    MLDSAKey: key,
}
return envelope.DownloadSigned(ctx, configuredOrigin, file.ID, staging, signer)
```

For a HEAD or Range request, set Authorization and Range first, then call
`signer.SignDownload(req, time.Now())`. Send it only to the pinned origin.
Disable redirects. Every retry needs a fresh signature and nonce.

### Wire format for other executors

Use [HTTP Message Signatures](https://www.rfc-editor.org/rfc/rfc9421.html)
with the [webhook algorithm and signature ordering](webhook.md#signed-request).
For a full download use this signature base with LF separators and no final LF.

```text
"@method": GET
"@target-uri": https://files.example.org/v1/actions/ACTION/revisions/REV/files/FILE
"authorization": Bearer akd_TOKEN
"@signature-params": ("@method" "@target-uri" "authorization");created=C;expires=E;keyid="executor-1";alg="ml-dsa-44";nonce="NONCE"
```

Use the actual method for HEAD. For a partial request add the `"range"`
line after `"authorization"` and append `"range"` to the component list.
Use Unix seconds with E = C + 60. Encode 24 fresh random bytes as 32
unpadded base64url characters for NONCE. Hybrid signatures share the same
timestamps and nonce. AwaitOK atomically records the nonce before returning
bytes and rejects repeat use even across restarts. The signature window
does not extend the token lifetime. Protect the entire request with HTTPS
and redact signed request headers from logs.
