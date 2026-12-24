# Publish a webhook for AwaitOK

Choose the endpoint by what the receiver should do. **Only the executor
receives the approved payload.** Both calls originate in AwaitOK. Only deployments
using [files](attachments.md) or [execution results](webhook.md#execution-results)
need the corresponding [additional routes](production.md#optional-executor-routes).
A notification cannot approve an action or report its execution outcome.

| Goal | Configure | Receiver checks | Success |
| --- | --- | --- | --- |
| Write a note or create a ticket | Connection destination | Signature, account, operation and delivery key | 200 or 201 |
| Notify a workflow about a decision | Notification URL file | Event ID and sequence | Any 2xx |
| Update a Discord channel | Discord URL file | Discord processes the request | [Discord guide](notifications.md#discord) |

An unsigned notification must never trigger the approved operation.
For a vendor API that cannot verify AwaitOK signatures, expose a small
executor that verifies the request and calls the vendor using its own credentials.

## Run a local receiver

Use Go 1.27 or newer with dependencies available. Run both terminals from
the checkout root. The [example receiver](../examples/local/receiver/main.go)
uses a **public test key**, listens only on loopback and keeps notes in
memory. Never publish this receiver. Closing it clears the example data.

**Terminal 1** — start the disposable executor.

```sh
go run ./examples/local/receiver
```

**Terminal 2** — send a signed [sample note](../examples/local/note.json),
a replay and three deliberately invalid requests. This probes the executor
directly, without a running AwaitOK service or Cloudflare login.

```sh
go run ./cmd/awaitok test-executor \
  --url http://127.0.0.1:9000/webhook \
  --contract examples/config/note.create.json \
  --payload examples/local/note.json \
  --profile ml-dsa-44 --connection local --external-account-id test
curl --noproxy '*' -fsS http://127.0.0.1:9000/count
```

On a fresh receiver, expect the following output.

```text
PASS valid 201
PASS duplicate 200
PASS altered 401
PASS expired 401
PASS invalid signature 401
single effect: unverified
1
```

The CLI can check responses but cannot inspect an arbitrary executor's
database. The last line comes from the example's separate count endpoint.
It proves that the two accepted requests produced one note. Stop the
receiver with Ctrl+C. To exercise the additional review and restart steps,
run the [end-to-end tests](../README.md#build-and-test).

![The executor records a note, loses the reply and recognizes a retry by its unchanged delivery key.](assets/retry.svg)

## Configure three accounts

The [complete deployment](../examples/config/accounts.json) uses one contract
and three accounts at the same HTTPS endpoint. It contains placeholders
and no credentials. From the checkout root, with the CLI on PATH, run

```sh
awaitok validate examples/config/accounts.json
```

Expect `propose_note_create`. Offline validation does not establish that
a remote server trusts your key. The example's empty Access key map denies
login until you [configure the identity provider](operations.md#establish-the-trust-boundaries).

| Connection | Account | Authentication in addition to the signature | Approver |
| --- | --- | --- | --- |
| personal | acct-personal | None | operator |
| team | acct-team | Bearer token from /run/secrets/team | reviewer |
| archive | acct-archive | X-API-Key from /run/secrets/archive | reviewer |

To propose through the team account, pass these arguments to
`propose_note_create`. Never send the URL or token as a tool argument.

```json
{
  "connection": "team",
  "request_id": "note-042",
  "payload": {"title": "Handover", "content": "Review the release notes."}
}
```

If the response disappears, repeat the same arguments. Changing team to
personal under that request ID returns a conflict if both are authorized.
A human edit does not change the original request fingerprint.

## Publish an HTTPS endpoint

For the team example, agree on one external URI,
`https://notes.example.org/hooks/notes`. Substitute your own hostname in
**both** the Connection and the receiver. The URL must have no query,
fragment or embedded credentials.

1. **Receiver owner.** Implement [verification and durable deduplication](writing-executors.md).
   Map the trusted deployment and `team` to `acct-team` and permit only
   `note.create`. Require the team token as well as a valid signature.
2. **AwaitOK operator.** [Generate the signing key](operations.md#sign-and-start).
   Give the receiver only the public key and its ID. Mount the corresponding
   private key and team token separately. Configure all referenced secrets
   or remove unused Connections and their references before starting.
3. **Network operator.** If the receiver is private, use private routing.
   If a public endpoint is necessary, expose only the executor route over
   HTTPS. Keep its process on a private listener. The following Nginx
   location belongs inside an existing TLS server for the example hostname.
   It assumes a production receiver on the same host at port 9080.

```nginx
location = /hooks/notes {
    limit_except POST { deny all; }
    client_max_body_size 1m;
    proxy_pass http://127.0.0.1:9080;
    proxy_set_header Host notes.example.org;
    proxy_next_upstream off;
}
```

4. **Receiver owner.** Pin the configured external HTTPS URI for signature
   verification. Check the actual route and method. Preserve body bytes,
   credential and signature headers at every hop. Allow enough space for
   the chosen signature profile. Avoid redirects and login interstitials.
   Keep the test receiver and its count endpoint off this route.
5. **Both operators.** In an isolated environment, approve a synthetic
   note and check the account and stored count. Verify that changing the
   signed bytes or providing a valid token for another account leaves the
   count unchanged. Use the [portable vectors](writing-executors.md#check-compatibility-offline)
   for negative checks. The CLI intentionally refuses public targets.

## Diagnose the first delivery

| Symptom | First check |
| --- | --- |
| Tool absent | Check action propose and Connection use grants for the same person. |
| 401 or 403 | Compare the external URI, key ID, profile, clock and account credential on both sides. |
| 413 or 431 | Check body and header limits at the proxy and receiver respectively. |
| 204 followed by retries | Return 200 or 201 after durable acceptance. A 204 acknowledges notifications only. |
| 409 at the receiver | Compare the stored digest and account for that delivery key. Do not overwrite the record. |
| Suspended delivery | Compare the frozen account and destination. Restore the original binding or reconcile before a fresh proposal. |

See the [wire contract](webhook.md) for exact headers and the
[operations guide](operations.md) for signing keys, retries and logs.
