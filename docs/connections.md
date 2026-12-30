# Connections and account permissions

A Connection answers two questions: **where should AwaitOK send the approved
revision, and which account should execute it?** One URL can serve several
accounts. One account can support several action types.

![A proposer can select personal or team notes. The team manager can approve only team notes. Both accounts share one endpoint.](assets/accounts.svg)

## Choose who can act

AwaitOK checks both grants in each row. An omitted history or retry grant
denies access. A user can hold more than one role.

| User task | Action grant | Connection grant |
| --- | --- | --- |
| Propose a note | propose | use |
| Read an open proposal, edit or decide | approve | approve |
| Read completed work | history | history |
| Download a [review attachment](attachments.md) | read_files | read_files |
| Inspect delivery status or retry a failed delivery | retry | retry |

A download also requires approval access for a current pending or blocked
revision or history access for a retained revision. Upload grants are separate.

A manager can review shared notes without permission to submit them.
An operator with retry alone can recover a delivery from History without
reading the note. History then lists only approved actions with their delivery
state and attempts, without payloads, identities or the audit trail.

## Configure two accounts

This fragment belongs at the top level of the deployment. Define the roles
**alice**, **staff** and **manager** with verified issuer and subject pairs.
For a complete file with three authentication modes, follow the
[account example](publishing-webhooks.md#configure-three-accounts).

```json
{
  "connections": {
    "personal": {
      "label": "Alice's notes",
      "destination": "http://127.0.0.1:8090/notes",
      "external_account_id": "alice",
      "auth": {"mode": "bearer", "secret_file": "/run/secrets/alice"},
      "grants": {"use": ["alice"], "approve": ["alice"]}
    },
    "team": {
      "label": "Shared notes",
      "destination": "http://127.0.0.1:8090/notes",
      "external_account_id": "org",
      "auth": {"mode": "signature"},
      "grants": {"use": ["staff"], "approve": ["manager"], "history": ["manager"]}
    }
  }
}
```

Set `"connections": ["personal", "team"]` on the note.create action and
grant propose to alice and staff, approve to alice and manager, and history
to manager. For a second action restricted to shared notes, list only team.
Keep Connection IDs stable across credential rotations.

Every mode requires signatures. Bearer and API key credentials live in separate
absolute secret files outside Git. For an API key use
`{"mode":"api_key","header":"X-API-Key","secret_file":"/run/secrets/notes"}`.
Use X-API-Key or a dedicated X-…-API-Key header outside the X-Forwarded namespace.
Use an HTTP(S) URL without embedded credentials, query or fragment. Reserve
plain HTTP for loopback. If external_account_id is omitted, the executor needs
a trusted mapping from the signing identity and local ID to a single account.

Run `awaitok validate deployment.json` offline. This checks references and
configuration syntax without fetching secrets or testing the executor.
Each MCP proposal must include a Connection alongside its payload, even when
only one account is available. For example, call `propose_note_create` with
`{"connection":"team","payload":{"title":"Hi","content":"Hello"}}`.
Reusing a request ID with a different authorized Connection returns a conflict.

To add a signature or other fixed values to everything an account sends, set
[presets](presets.md) on its Connection.

## Verifying account selection at one executor URL

Import `awaitok/pkg/webhook` in your Go executor.
Pin one deployment's profile, public keys and external target URI in a
`webhook.Verifier`. Use separate trust settings and storage for different
deployments. All keys in one verifier represent the same trusted deployment.
Keep both signatures mandatory for hybrid. Never accept keys, a profile or
an account mapping from the caller.

Every signature covers the method, target URI, content type, content digest
and idempotency key. The digest covers the exact JSON bytes including
`action_id`, `revision`, `type`, `destination`, `contract_sha256`,
`config_sha256`, `connection_id`, optional `external_account_id` and
`payload`. The idempotency key remains the action UUID, a dot and the
revision. Credential headers are checked separately so rotation leaves
the approved bytes unchanged.

After `Verify` succeeds, look up the signed Connection ID in that deployment's
trusted bindings. Require exactly one account and permission for the operation.
When the external ID is present it must equal that account. When absent,
only the trusted binding identifies the account. Never derive it from a
payload field. Check credentials even for a replay and reject unexpected
or duplicate authentication headers. For example, open the loopback receiver
with independently configured bindings.

```go
receiver, err := executor.Open(path, verifier,
    executor.Binding{
        ConnectionID: "personal", AccountID: "alice",
        Operations: []string{"note.create"},
        Auth: webhook.Credential{Mode: "bearer", SecretFile: aliceTokenPath},
    },
    executor.Binding{
        ConnectionID: "team", AccountID: "org",
        Operations: []string{"note.create"},
        Auth: webhook.Credential{Mode: "signature"},
    },
)
```

For API keys use mode `api_key`, a dedicated `Header` and an absolute
`SecretFile`. Store one opaque token of 1–4096 visible ASCII characters
without spaces, with an optional LF or CRLF ending. Protect files from
other users. Never log headers or secret values. The sender's
`Credential.Apply` reads the file for each signed request. Disable redirects.
The example receiver pins credential checks at open. To rotate, pause
delivery, provision fresh credentials for the same account on both sides,
reopen the receiver, then resume. Never reuse IDs for another account.

The receiver commits the mapped account, note, key and digest together
before returning 201. A matching replay returns 200. Conflicting bytes
or a changed account under the same key return 409. Keep records for the
entire retry window. `Notes()` exposes all local accounts for test inspection
only.

## Authenticate an executor downloading files

Set [`executor_auth`](attachments.md#executor-signatures) on the Connection
to require a signed GET or HEAD alongside the download token. The same mode applies to
[execution results](webhook.md#execution-results) when a Connection
declares `result_url`. The existing `auth` and `signature_profile` fields
apply to the outbound webhook.
