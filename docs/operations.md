# Operate AwaitOK

Run one process and one replica per SQLite database. Use a private local
filesystem with locking, hard links and directory sync support. Protect the whole directory, including journals.
Set AWAITOK_DATA_DIR to the writable directory containing `awaitok.db` and `files/` for
both serve and backup. By default serve uses the configuration directory
and backup uses the working directory. Back up before upgrading.

Use [Compose](docker.md) for containers. For other identity providers
follow the [JWT gateway guide](gateway.md) instead of the Cloudflare steps.

## Upgrade the review database

Take a [verified backup](backup.md) before upgrading. Startup migrates the
database to schema 11, including on deployments with [workflows](workflows.md)
disabled. Schema 11 gives each Action its own reference to a shared generated
file. Existing transfers keep their original recipient. Unexpired, sealed
outputs awaiting transfer become references on their producing Action.
The producer retains manifest metadata until payload purge. The file window
starts at accepted success. Migrated references use the recorded success time
when available and the migration time otherwise.
The migration leaves stored file bytes in place.

Schema 10 added workflow plans, checkpoint decisions and execution outputs.

Schema 9 preserves existing deletion jobs and adds
retry counts and deadlines. See [storage checks](attachments.md#check-file-storage)
for the read-only CLI and monitoring.

Schema 8 moves attachment content to `files/`
and adds a durable deletion queue. On upgrades from schemas 6 and 7 the
service exports completed files and verifies their digests before dropping
the old content table. Reserve space for the exported files and SQLite
journal. SQLite may retain the freed pages. Keep the entire data directory
together if you restart an interrupted upgrade.

Version 7 adds the executor key fingerprint on
download grants and a persistent record of used signature nonces. Version 6
adds reservations and download grants. These migrations apply
even when uploads are disabled. When upgrading from before version 5,
startup also backfills the frozen Connection ID
and delivery state, builds list indexes and installs transactional triggers
for the inbox change counter and delivery state. Allow time and free disk
space for a write transaction over the existing data.

Binaries supporting only schema 10 or earlier cannot open schema 11.
For a rollback, stop writes and restore
the pre-upgrade backup into a separate directory. Reconcile any decisions
or deliveries made after that snapshot with executors before resuming.

Inbox paginates standalone actions separately from workflows and checkpoints,
with up to 25 entries per list. History groups a workflow into one entry when
the reviewer has history access to every step. Counts and entries use the
same read transaction. The Inbox HEAD check includes the visible workflow
page and the generation and next deadline for each authorized action type
and Connection pair.
Expiry can invalidate the view before the retention sweep runs.

## Establish the trust boundaries

1. Configure separate Cloudflare Access applications with different hostnames
   and audience tags. Enable Managed OAuth for MCP. Require interactive IdP
   login and MFA on the UI. Enforce MFA at the provider. Exclude bypass and
   service-token policies. Never give the agent browser credentials.
2. Run the Tunnel connector separately on the same host or in the same
   network namespace. Route only the MCP hostname to
   `http://127.0.0.1:8080` and the review hostname to
   `http://127.0.0.1:8081`. Deny unmatched routes. Preserve the public Host,
   HTTPS Origin and Access assertion. Do not cache personalized responses,
   publish origin ports or buffer MCP streams. Clients use HTTPS and
   the MCP path is `/mcp`. Forward `/assets/` on the review host with the
   UI assertion. Only static files with content hashes in their URLs use
   long-lived caching. See [review UI assets](../internal/webui/README.md).
3. Set access.issuer to the exact team issuer. Fill each channel's host
   (without scheme), listen (loopback IP and port) and audience. Obtain the
   team's RSA signing keys through a trusted channel. Map each kid in
   access.keys to standard base64 of the PKCS#1 DER RSA public key, at least
   2048 bits. For a trusted PEM public key use
   `openssl rsa -pubin -in access.pem -RSAPublicKey_out -outform DER | openssl base64 -A`.
   Refresh these pins manually with overlap during rotations. Empty keys
   deny all users.
4. Assign roles by exact issuer and subject. AwaitOK expects one
   Cf-Access-Jwt-Assertion with RS256, a known kid, matching issuer,
   exactly the listener's audience, type app, sub, email, iat and exp.
   Synchronize clocks. In authorized staging verify both real login flows,
   MFA, wrong-audience refusal, direct links and POST Origin handling before
   trusting the setup. The offline tests use synthetic assertions.
5. Provision an independent [executor](writing-executors.md). Replace the
   sample destination with its fixed HTTPS URL and verify the account
   mapping. Restrict outbound access to approved services. A loopback
   receiver in a container needs the same network namespace.

## Sign and start

Create keys once outside the repository in a protected directory. For example,
as the provisioning user in an empty directory run

```sh
umask 077
awaitok keygen awaitok-ml-dsa-44 notes.pub
awaitok export-public awaitok-ml-dsa-44 > exported.pub
cmp notes.pub exported.pub
```

Mount only the private file at signing_key_file, by default
`/run/secrets/awaitok-ml-dsa-44`. Pin notes.pub at the executor under
signing_key_id (default local). The Connection signature_profile defaults
to ml-dsa-44. For ed25519 or hybrid use `keygen --alg ed25519 PRIVATE PUBLIC`
and configure ed25519_key_file and ed25519_key_id. Hybrid requires both
algorithms and distinct IDs. Distribute new public keys first, switch files
and IDs, restart and retain old trust until outstanding signatures expire.
Never reuse the published test identities.

Run as an unprivileged user. For separate configuration and data directories,
use the same deployment file for validation and startup.

```sh
export AWAITOK_DATA_DIR=/install/data
awaitok validate /install/config/deployment.json
awaitok serve /install/config/deployment.json
```

The server immediately starts
delivery, retention and notification workers. Restart to apply configuration
changes except for [outbound signer rotation](webhook.md#rotate-signing-keys). Send SIGTERM or interrupt to stop. Allow time for worker cancellation,
a ten-second HTTP drain and database close before forcing termination.

## Diagnostics

Service logs are JSON lines with UTC time, level, component and event.
Collect info and debug on stdout and warnings and errors on stderr.
Set AWAITOK_LOG_LEVEL=debug temporarily for request activity. Keep logs
private and bound their lifetime. CLI results use stdout and diagnostics
use stderr. Check exit status. History is the durable decision record.

| Symptom | Check |
| --- | --- |
| service_failed | Validate pins, file paths, secret permissions, signing profile, DB directory and listener conflicts. Errors intentionally omit raw inputs. |
| Access denied or no tools | Compare hosts, issuer, key IDs, audience, clocks, roles and both grant lists. Refresh discovery per user. |
| Stale review | Reload the latest revision. Check the original deadline and configuration changes before a new proposal. |
| Suspended or exhausted delivery | Filter History by execution state and compare receiver records by action ID and revision. Check binding, URI, CA bundle, clocks, signature keys, credentials and response status. |
| Missing alert | Check subscriptions, URL file and notification diagnostics separately from executor delivery. |

Reporting is off by default. To opt in inject SENTRY_DSN as a protected
environment variable only for serve. Use an HTTPS DSN from your operator.
Malformed DSNs can prevent startup. Selected unexpected failures and
recovered panics send a fixed category, component, release, time and event
metadata. Raw exceptions, identities, request bodies, breadcrumbs and traces
are excluded. Ordinary policy rejections stay local. The queue is bounded
and reports can be dropped. Offline CLI commands never send telemetry.

## Retention and recovery

Set retention globally or per action. Defaults keep payloads for 30 days
after acknowledgment, rejection or expiry, audit for 365 days per event
and request deduplication for 365 days after completion. An expired request
ID can create new work. Unresolved deliveries lose bodies and retry rights
90 days from the first exhaustion, suspension or `soft_fail` by default. For revisions
requiring [attachments](attachments.md#storage-and-retention), file cleanup
ends retries earlier, after seven days by default. Rejection and expiry
revoke access immediately and queue removal of the files after commit.
Action history remains available. A manual retry does not extend this window. Reconcile unknown effects before proposing
again. Follow the [recovery drill](backup.md) before enabling restored
workers. Backups have independent retention and may resurrect queued work.

## Review inbox

To display names in the Inbox, History and Action and Workflow details, add an optional top-level
`aliases` object to `deployment.json` and restart AwaitOK. Use the exact
issuer and subject from the expanded “Proposed by” section.

```json
{
  "aliases": {
    "https://your-team.cloudflareaccess.com": {
      "3f1a0fca-36f7-4401-8c22-574847f8dd99": "Eva Nováková"
    }
  }
}
```

Aliases only affect display. Permissions and audit records still use the
original identity. Unmapped users appear under their subject.

The inbox shows up to two nonempty string fields from the current revision,
in priority order `to`, `subject`, `title`, `body`, `message`, `content`.
Only top-level properties declared in the matching contract are eligible.
Each preview collapses whitespace and shows up to 96 characters. Recipients
and message text may therefore be visible when sharing the inbox screen.
Open the detail to check full values before approving. Set `title` and
`description` on schema properties to supply labels and help text.
