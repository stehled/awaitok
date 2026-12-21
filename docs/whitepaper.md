# AwaitOK

## Human approval for AI agent actions

Technical whitepaper · December 2026

An agent drafts a note for a shared account. A reviewer corrects the text. The executor saves the corrected note, but the network drops its reply. Which text did the reviewer authorize? Which account received it? Can the service try again without creating a second note?

AwaitOK gives each proposal an identity, records each edit as a separate revision and binds the decision to the exact bytes that an executor will receive. An executor can recognize a repeat delivery even when the previous attempt appeared to fail.

```mermaid
flowchart LR
  A[Agent] -->|Propose| B[AwaitOK]
  C[Reviewer] -->|Decide| B
  B -->|Signed POST| D[Executor]
  D -->|Effect| E[Account]
```

### Scope and trust

One self-hosted Go process serves the Model Context Protocol (MCP) over HTTP, renders a review UI and runs delivery workers. SQLite stores proposals, decisions, attachment metadata and pending work. A filesystem store holds attachment content on the same persistent volume. An external gateway authenticates callers. A separate executor holds the authority to perform an operation against its target service.

The design assumes a trusted deployment operator, gateway, host and executor. It gives the agent a way to request a specific operation without handing it the executor's service credentials. This control only covers operations routed through AwaitOK. An agent holding a separate write token can use that path directly.

### How to read this paper

Sections 1 through 7 describe the implementation, including how one contract drives MCP validation and the review UI. Sections 8 and 9 explore how an internal deployment could discover a service's contracts through `/.well-known/awaitok.json`. AwaitOK currently reads local files only.

## 1. From contract to proposal

An agent calls a tool to propose a change. For example, it asks to create a note containing the word Tea in a team account. With manual review enabled, the note stays pending until a reviewer acts or the deadline passes.

A Connection binds a deployment-local account name to a destination, authentication settings and permissions. An integration defines an operation. The deployment decides where it runs, which accounts it may affect and who has permission to use them. One executor URL can serve several accounts.

### From a contract to an MCP tool

The executor publisher supplies a versioned action type, description and payload schema. The operator pins the SHA-256 digest of the exact contract file. A whitespace change requires a new pin. Startup checks the deployment and contract formats, hashes, grants, rule paths and supported schema features. An invalid configuration stops startup.

AwaitOK uses a constrained [JSON Schema 2020-12](https://json-schema.org/draft/2020-12) profile with closed objects, typed fields, local references and asserted formats. The compiler cannot fetch external schemas. The binary embeds schemas for deployment files, action contracts and notification events. Integration files remain local to the deployment.

### Complete action contract

The publisher supplies [note.create.json](../examples/config/note.create.json). This is the complete file used by `awaitok init`. Its inputSchema validates only the payload. The [deployment](../examples/config/accounts.json) selects the execution accounts, permissions and destination separately.

```json
{
  "version": 1,
  "type": "note.create",
  "description": "Create a local note.",
  "inputSchema": {
    "$schema": "https://json-schema.org/draft/2020-12/schema",
    "type": "object",
    "properties": {
      "title": {
        "type": "string",
        "minLength": 1
      },
      "content": {
        "type": "string"
      }
    },
    "required": [
      "title",
      "content"
    ],
    "additionalProperties": false
  }
}
```

### MCP tool arguments

For the sample contract, `tools/list` exposes `propose_note_create`. Its input wraps the contract payload with a required Connection chosen from the caller's allowed accounts and an optional request ID. A call to `/mcp` supplies these tool arguments.

```json
{
  "connection": "team",
  "request_id": "notes-42",
  "payload": {"title": "List", "content": "Tea"}
}
```

### What the agent gets back

AwaitOK rechecks permissions on invocation. It rejects duplicate keys, unknown fields and incorrect types without conversion. For example, a numeric title fails string validation. The selected Connection determines the destination. The agent cannot substitute a webhook URL.

A successful proposal returns an action ID and status. Pending work includes a link for a reviewer. The proposer can use `get_action` to read their own status without a mandatory polling loop. The link still requires an authorized browser session. Section 4 describes the available authentication methods and account permissions.

See [configuration](https://github.com/stehled/awaitok/blob/main/docs/configuration.md), [the MCP handler](https://github.com/stehled/awaitok/blob/main/internal/proposal/http.go) and [the offline compiler](https://github.com/stehled/awaitok/blob/main/internal/catalog/schema.go).

## 2. How the review UI uses JSON Schema

A new action can appear in the review UI without a custom frontend. The pinned schema describes the fields, the stored revision supplies their values and local policy determines what the reviewer may change.

### One payload, two labels

Suppose a notes provider adds display titles to the properties in its next contract. The following fragment belongs inside the contract's inputSchema. The operator reviews the new file and pins its digest before enabling it.

```json
{
  "properties": {
    "title":   {"type": "string", "title": "Subject"},
    "content": {"type": "string", "title": "Note text"}
  }
}
```

With the proposal from section 1 and a local **edit_paths** list containing only `/content`, the reviewer sees both values but can change only the note text.

| Payload path | Display label | Stored value | Allowed edit |
| --- | --- | --- | --- |
| /title | Subject | List | Read only |
| /content | Note text | Tea | Text input |

### Rendering and editing

The server walks the stored JSON, follows local schema references and renders nested objects and arrays recursively. It uses a schema title when available and otherwise falls back to the property name or item number. Reviewers can expand the raw JSON to check the original keys and types. The account and destination appear separately, using the stored Connection binding.

The built-in HTML template supplies the layout and decision controls. Only configured scalar paths get editors. Existing booleans and single-line string enums use dropdowns. Numeric fields use text inputs with a keyboard hint to preserve exact JSON numbers. Other strings accept plain text. Missing properties and other non-string values use JSON syntax. The server validates the resulting payload against the pinned schema and rechecks prohibitions before saving a revision. Providers supply data definitions and labels. The built-in templates escape contract titles, hints, enum choices, payloads, validation errors and audit records as data. A failed edit returns HTTP 422 with the submitted values for authorized fields. The reviewer must save or discard the draft before approving.

The review UI works without JavaScript. An optional script embedded in the binary handles countdowns, copying and inbox refresh. The same SHA-256 digest pins its bytes in the Content Security Policy and the script integrity attribute. No contract or payload can supply a script URL. The browser checks the inbox with an authenticated HEAD request. Detail pages never reload automatically during review.

On save, the server rejects unlisted edits and validates the full result against the same payload schema used for MCP. The reviewer can compare changed paths with revision 1 before approving. A field title is presentation metadata, so operators should review label changes just as carefully as validation changes.

See the [field renderer](https://github.com/stehled/awaitok/blob/main/internal/webui/fields.go), [HTML template](https://github.com/stehled/awaitok/blob/main/internal/webui/templates/pages/action.html) and [edit validation](https://github.com/stehled/awaitok/blob/main/internal/proposal/revisions.go).

## 3. What a reviewer approves

The review page displays the stored payload and selected account. A description written by the agent cannot substitute for the data that the executor will receive.

### Policy evaluation

An action with no applicable rule requires review. Conditions compare typed values at JSON Pointer paths. The evaluator supports eq, neq, gt, gte, lt, lte, in and not_in. Role, identity and field tests within one rule all have to pass. Missing optional data can leave a rule indeterminate, including a negative comparison such as not_in.

| Precedence | Condition | Result |
| --- | --- | --- |
| 1 | A rejection rule matches | Reject |
| 2 | A rejection rule is indeterminate | Block approval |
| 3 | Manual rule matches or another rule is indeterminate | Require review |
| 4 | An explicit approval rule matches | Approve |
| Default | No applicable rule | Require review |

Configuration order breaks ties. Automatic approval requires a role or identity and applies only at proposal time. A valid payload can still contain a false claim. A field such as priority cannot establish authority. Keep unrestricted email manual through deployment policy. The generic engine has no built-in classification of email actions.

### A revision changes the decision

The reviewer replaces Tea with Green tea. AwaitOK allows only configured edit paths such as `/content`, validates the complete payload again and creates revision 2. The deadline stays fixed. Prohibitions are checked using the original proposer's current roles. The edited revision still requires an explicit human decision.

The browser sends a POST with the revision, hash and CSRF token. The server checks Origin, authorization and current state. An HMAC binds the form token to the UI assertion, action ID and revision hash. A stale revision cannot be approved. A gateway that refreshes the assertion between GET and POST requires the user to reload the form. Operators can require an extra confirmation step.

See [the rule reference](https://github.com/stehled/awaitok/blob/main/docs/rules.md) and [the review transaction](https://github.com/stehled/awaitok/blob/main/internal/proposal/review.go).

## 4. Authentication and authorization

AwaitOK separates agent and browser sessions by hostname, listener and token audience. The same person can use both through separate logins.

```mermaid
flowchart LR
  A[MCP client] --> B[OAuth gateway]
  B -->|awaitok-agent| C[MCP /mcp]
  D[Browser] --> E[Login and MFA]
  E -->|awaitok-review| F[Review UI]
```

### Two authentication options

**Cloudflare Access (default).** Configure two Access applications with different audiences. Use Managed OAuth for MCP and interactive login with MFA for review. A Tunnel can reach the private listeners. AwaitOK checks the JWT in `Cf-Access-Jwt-Assertion` and requires an app token with a nonblank email.

**Custom JWT gateway.** Set `access.provider` to `jwt`. A trusted proxy authenticates each route, strips client-supplied assertions and injects one compact JWT in `X-AwaitOK-Assertion`. It can forward a compatible token or issue a dedicated assertion. The proxy handles sessions and MFA. Reuse the same UI assertion for the form GET and POST to preserve the CSRF binding.

Both modes verify RS256 against locally pinned RSA keys, the exact issuer, a nonblank subject, exactly one audience and the token's time bounds. An MCP token fails at the UI even for an approver. The gateway must prevent agents from obtaining review tokens. Delegation identifies the user. It does not identify a specific agent.

### Authorization by action and account

Roles match the verified issuer and subject. Each operation requires both grants in its row.

| Operation | Action grant | Connection grant |
| --- | --- | --- |
| Submit a proposal | propose | use |
| Review, edit or decide | approve | approve |
| Read completed history | history | history |
| Inspect or resume delivery | retry | retry |

Self-approval requires a separate UI login. To require two people, keep proposer and reviewer memberships disjoint.

See [Cloudflare setup](https://github.com/stehled/awaitok/blob/main/docs/operations.md), [JWT gateway setup](https://github.com/stehled/awaitok/blob/main/docs/gateway.md), [Connection grants](https://github.com/stehled/awaitok/blob/main/docs/connections.md) and [RFC 8725](https://www.rfc-editor.org/rfc/rfc8725.html#section-3.9).

## 5. Cryptographic boundaries

AwaitOK uses different keys for identity and delivery. A gateway signs a claim about a caller. AwaitOK signs an HTTP request for an executor. The human reviewer makes an authenticated application decision without holding the webhook signing key.

| Mechanism | What the verifier can establish |
| --- | --- |
| Gateway JWT, RS256 | A trusted issuer made a time-limited claim for this listener. |
| Contract SHA-256 | The local file matches the bytes the operator pinned. |
| Configuration fingerprint | The selected action and public account binding match the stored revision. |
| Revision SHA-256 | The approved serialized envelope matches the bytes selected for delivery. |
| Signed Content-Digest | The request body is bound to the signed HTTP components. |

### File integrity and delegated access

For [attachments](attachments.md), MCP carries UUIDs. AwaitOK computes SHA-256 while receiving the raw upload. A revision binds the ordered file manifest, including byte lengths and hashes, to the payload and Connection. Reviewers can remove files only on granted paths. Removing a file creates a pending revision. Each webhook attempt signs a fresh download capability and its expiry alongside the stable body digest. The executor verifies each downloaded file against the approved manifest before committing the effect.

AwaitOK streams uploads to private files, computes SHA-256 and publishes each completed file before committing its digest in SQLite. Deletion revokes access and queues the file ID in one transaction. The worker retries failed removals after commit. [Backups](backup.md) include a verified copy of the files referenced by the database snapshot.

A Connection can require [executor signatures](attachments.md#executor-signatures) on downloads. AwaitOK binds the access grant to the fingerprint of the configured executor public keys. The executor proves possession of the corresponding private keys on each request. The signature covers the token, method, target URI and optional byte range. SQLite records a one-time nonce to prevent replay across restarts.

### Signing one attempt

The envelope carries the action ID, revision, type, contract and configuration fingerprints, payload, Connection details, destination and authentication profile. Secret values stay outside the envelope. A change to the selected destination must not redirect an existing approval. The configuration fingerprint excludes retention settings and credential values, so it cannot detect every operational change.

AwaitOK computes SHA-256 over the exact envelope bytes and emits a [Content-Digest field](https://www.rfc-editor.org/rfc/rfc9530.html). Its [HTTP Message Signatures](https://www.rfc-editor.org/rfc/rfc9421.html) profile covers the POST method, target URI, content type, digest and idempotency key. Signature parameters bind the key ID, algorithm, creation time and expiry. Each attempt has a 60-second signature window. Verifiers must use the original bytes. Reformatting the JSON before checking its digest can invalidate a legitimate message.

### Algorithm selection

The default is the post-quantum signature algorithm [ML-DSA-44](https://csrc.nist.gov/pubs/fips/204/final). An executor can instead pin [Ed25519](https://www.rfc-editor.org/rfc/rfc8032.html) or require both in hybrid mode. Hybrid verification rejects a missing signature. An incoming request cannot select a weaker verifier profile.

Only webhook signing uses ML-DSA here. TLS protects transport confidentiality. Operators must protect stored payloads, database backups and signing keys separately. Anyone controlling the signing key can forge a request. A valid signature alone cannot establish which person approved it or whether a rule did.

See the [exact wire format and vectors](https://github.com/stehled/awaitok/blob/main/docs/webhook.md) and [signature implementation](https://github.com/stehled/awaitok/blob/main/pkg/webhook/sign.go).

## 6. Delivery when a response is lost

A SQLite transaction writes the approved state, audit event, approval hash and outbox row together. After commit, a worker can deliver the stored envelope even if the original HTTP request has ended or the process restarts.

### Two independent retry keys

| Event | Key or check | Outcome |
| --- | --- | --- |
| Agent submits Tea | notes-42 | Action A, revision 1 |
| Reviewer saves Green tea | Revision 1 and its hash | Action A, revision 2 |
| Agent retries the original Tea | notes-42, same input | Return A, keep revision 2 |
| Agent sends Coffee | notes-42, new input | Tool conflict, status 409 |
| Reviewer approves Green tea | Revision 2 and its hash | Queue A.2 |
| Executor saves it, reply lost | A.2 | Outcome unknown to sender |
| Worker sends it again | A.2, identical body | Executor acknowledges existing receipt |

A abbreviates a UUID. The original request ID is scoped to issuer, subject and action type during its retention window. AwaitOK fingerprints the original normalized payload and Connection. The webhook key instead combines the action UUID, a dot and the approved revision. Each retry signs the same bytes with fresh timing parameters.

### The receiver's responsibility

Verify the expected method and URI, pinned key profile, time window, signatures, body digest and idempotency key before trusting the body. Validate the contract and enforce the local account and operation binding. Reject a known key with a different digest.

For a local database, commit the effect and receipt in one transaction. For a remote API, propagate the same key if supported and reconcile ambiguous outcomes. A crash between a remote write and recording a local receipt can otherwise duplicate an effect.

Only HTTP 200 and 201 acknowledge delivery. Other outcomes retry with bounded exponential backoff and jitter, subject to attempt and retention limits. Acknowledgment records acceptance of responsibility. The downstream operation may still be pending. Exhaustion leaves the effect uncertain.

See [executor requirements](https://github.com/stehled/awaitok/blob/main/docs/writing-executors.md) and [the local receiver implementation](https://github.com/stehled/awaitok/blob/main/examples/local/executor/executor.go).

## 7. Operating the trust boundary

Run a single process per SQLite database on storage with working file locks. Separate read-only configuration and signing material from the writable database. Use one replica with Recreate updates on Kubernetes. A second replica requires a separate coordination design.

### Production listener map

| Default loopback listener | Accessible through | Responsibility |
| --- | --- | --- |
| 8080 | MCP gateway | /mcp, with 308 from /mcp/ |
| 8081 | Review gateway | Browser sessions and decisions |
| 8082 | Private monitoring network | Health and optional metrics |
| 8083 | Optional separate HTTPS origin | Bearer-authorized uploads and downloads |

The server opens management after initialization. Liveness tests HTTP responsiveness. Readiness checks database access and fails during shutdown. Readiness does not test external delivery, key trust at an executor or the user's ability to log in. Keep unauthenticated probes and optional metrics off public routes.

### What can go wrong

| Failure | Operational response |
| --- | --- |
| Gateway can mint review tokens for agents | Stop issuance and review client and exchange policies. Audience checking depends on correct issuance. |
| Approved target or contract changes | Investigate blocked or suspended work. Create a fresh proposal for a different target. |
| Executor times out after writing | Reconcile the receipt using the original delivery key before manual recovery. |
| Database is restored from backup | Compare outstanding work with executor receipts before resuming the worker. |
| Host or signing key is compromised | Isolate the signer, revoke trust at receivers and investigate effects independently of the local audit log. |

Notifications and executor requests have different semantics. An unsigned notification informs a subscriber of a transition and accepts any 2xx reply. It grants no authority to execute an action. Protect notification destinations and minimize the data disclosed to third parties.

Audit rows support investigation within the configured retention period. A database administrator can modify them. Deployments requiring independent evidence need a separate, protected audit destination.

See [production deployment](https://github.com/stehled/awaitok/blob/main/docs/production.md), [notifications](https://github.com/stehled/awaitok/blob/main/docs/notifications.md) and [recovery](https://github.com/stehled/awaitok/blob/main/docs/backup.md).

## 8. Discovering a service's contracts

**Proposal.** An operator enters a service origin such as `https://notes.example.org`. An administrative tool requests one predictable URL to discover the actions the service offers. Each provider publishes its own manifest and contracts on its own domain.

```http
GET /.well-known/awaitok.json HTTP/1.1
Host: notes.example.org
Accept: application/json
```

### Example manifest

```json
{
  "manifest_version": 1,
  "contracts": [
    {
      "type": "note.create",
      "version": 1,
      "href": "/.well-known/awaitok/v1/note.create.json"
    },
    {
      "type": "note.update",
      "version": 2,
      "href": "/.well-known/awaitok/v2/note.update.json"
    }
  ]
}
```

The manifest and action versions are independent. Each type and version pair identifies one [action contract](https://github.com/stehled/awaitok/blob/main/pkg/schema/contract-v1.json).

### Discovery grants no permissions

| Published by the provider | Controlled by the internal deployment |
| --- | --- |
| Available actions and versions | Enabled actions, selected versions and pinned digests |
| Payload schemas, labels and descriptions | Editable fields, review deadlines, roles and rules |
| Documentation of supported effects | Executor URL, account binding, credentials and verification keys |

Adding note.update to the manifest grants no access. Approved requests go only to the executor in the local Connection.

The proposed names awaitok.json and awaitok are absent from the [IANA registry](https://www.iana.org/assignments/well-known-uris/). Publishing this convention as a standard would require registration under [RFC 8615](https://www.rfc-editor.org/rfc/rfc8615.html#section-3), including the contract path syntax.

## 9. From discovery to local approval

**Proposal.** Resolve the manifest when preparing a deployment. The operator selects an exact action version and approves a digest. AwaitOK continues to use local files if the publisher changes its manifest or goes offline.

### Example selection for an internal instance

The record below illustrates input to a future import tool. The origin determines the manifest URL. The type and version select a single entry. The digest corresponds to the repository's [example note contract](https://github.com/stehled/awaitok/blob/main/examples/config/note.create.json), including its final newline. The current deployment.json schema does not accept this record.

```json
{
  "origin": "https://notes.example.org",
  "type": "note.create",
  "version": 1,
  "sha256": "e157be539d8c1abb5c9efbb7445967813a151a705c2d4fd460a37c4d313f2f77"
}
```

### How an import would work

1. Fetch `/.well-known/awaitok.json` from the approved HTTPS origin. Apply size and time limits to both downloads. Send no executor credentials and follow no redirects.
2. Reject unknown manifest versions, duplicate type and version pairs or a missing selection. Resolve the selected href and require the same origin and the normalized path prefix `/.well-known/awaitok/`. Fetch only that contract.
3. Check that the file declares the selected type and version. Validate the schema offline. For first use, review the bytes or verify a signature against a separately trusted key. For repeat imports, require the locally approved SHA-256 digest.
4. Stage the verified file under `actions.d/note.create.json`. Validate the local configuration before activation. A failed import leaves the active deployment unchanged. MCP discovery, the review UI and delivery require no contact with the manifest host.

### Updates require a decision

Suppose version 2 adds an optional recipient field. Existing payloads still validate, but new proposals could disclose notes to another person. Review the labels, possible effects and local rules before changing the version and digest. Pending approvals must never follow a moving reference.

Today operators can obtain a contract manually, verify its hash and follow the [configuration guide](https://github.com/stehled/awaitok/blob/main/docs/configuration.md). Manifest discovery and automated import remain proposed features.
