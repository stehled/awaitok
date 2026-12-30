# Operator CLI

## Generate a deployment interactively

Run `awaitok configure ./new-instance` with a new directory name. Enter
the Access issuer and subject, separate MCP and UI hosts and audiences,
the private key path as seen by AwaitOK, an account label and the executor
URL. Enter one local contract path per prompt. A blank line finishes.
For a first test use `examples/config/note.create.json`.

The wizard creates a Cloudflare deployment with one Connection, one
operator, mandatory review, signature-only delivery and no editable fields.
It copies the exact contract bytes to `actions.d/`, pins SHA-256 and runs
the deployment validator before publishing the directory. It never writes
private keys or overwrites an installation. Configure identity keys and
review grants before starting. Use [setup](../QUICKSTART.md) to provision
an installation with keys, or the [file deployment](../examples/config/files.json)
for contracts requiring upload permissions.

## Run the executor playground

```sh
awaitok playground success
awaitok playground timeout
awaitok playground soft_fail
awaitok playground hard_fail
awaitok playground files
```

These isolated simulations sign and verify a synthetic delivery with a
public fixture key. They construct bearer callbacks locally. Only `files`
opens a temporary loopback HTTP server to verify a download. The timeout
case drops a simulated reply after committing the effect and deduplicates
the second delivery. A soft failure creates a second execution under the
same delivery key. A hard failure ends with zero effects. For a live test
against your own local receiver use [test-executor](writing-executors.md#check-compatibility-offline).

## Test a rule set

Run from the checkout root with the binary on PATH.

```sh
awaitok test-rules --config examples/config/accounts.json examples/rules
awaitok schema rule-test > rule-test.schema.json
```

The CLI reads regular `*.json` files directly in the directory in name order.
Each file contains [one test](../examples/rules/manual.json). Specify exactly
one of `role` or `identity`. For example, replace the role with
`"identity":{"issuer":"https://your-team.cloudflareaccess.com","subject":"demo"}`
to use the roles assigned to that principal. A simulated role does not
match an identity-specific rule. If the action has [presets](presets.md) and
several Connections, name one in `connection`. Leave preset fields out of `payload`.

The contract validator runs before the same policy evaluator used by MCP.
Expect `manual`, `approve`, `reject` or `blocked`. Omit `expected.rule_id`
to check only the decision. An empty string explicitly requires no winning rule.
A malformed case, empty suite or mismatch fails the command. Each output
line reports the file, pass flag, actual decision and rule ID. An empty
decision means the case could not be evaluated. Tests skip Connection
authorization, upload ownership and delivery. They never propose an action.

## Import a provider contract

Providers can serve the [example tree](../examples/publisher/.well-known/awaitok.json)
under their own HTTPS origin. Use `awaitok schema manifest` to export the
manifest schema. The CLI rejects duplicate type/version pairs, redirects,
cross-origin paths and noncanonical paths. Each GET has a ten-second timeout
and a 1 MiB limit. Only run network commands against trusted origins, including
the origin recorded in a lockfile.

```sh
origin=https://notes.example.org
awaitok contracts discover "$origin"
awaitok contracts install --type note.create --version 1 \
  --sha256 e157be539d8c1abb5c9efbb7445967813a151a705c2d4fd460a37c4d313f2f77 \
  --dir note-v1 "$origin"
awaitok contracts verify note-v1
awaitok contracts outdated note-v1
```

Replace the example origin with the provider serving the sample files.
The digest covers exact bytes including the final newline. Obtain the pin
independently. Install creates a fresh directory containing `contract.json`
and `awaitok.lock.json`. Verify runs offline. By default it checks internal
consistency. Supply a trusted `--sha256` or `--public-key` on verify to
detect replacement of both files. Outdated compares version numbers from
the remote manifest. It never updates local files or proves compatibility.

For signed publishing, use a dedicated key pair. Publish the command's
Base64 output in the manifest entry's optional `signature` property.

```sh
awaitok keygen --alg ed25519 publisher.key publisher.pub
awaitok contracts sign --key publisher.key examples/config/note.create.json
```

Ed25519 covers the UTF-8 prefix `awaitok-contract-v1`, one LF and the exact
contract bytes. A trusted public key supplied via `--public-key publisher.pub`
can replace the digest on install. If supplied together, both checks apply.
The signature authenticates the contract. Treat the available version list
as advisory. Review effects, schema and descriptions before enabling a type.

Copy the approved bundle into the configuration tree, point the local
action's `contract` at the relative file and set `sha256` to the approved digest.
Run `validate` and `test-rules` before restarting. Keep roles, URLs and secrets
under local control. The server never fetches a manifest.

## Signed audit exports

Use a dedicated Ed25519 key accessible only to the export job. Set
`AWAITOK_DATA_DIR` to the directory holding `awaitok.db`. Use fresh output
paths for each run. Keep checkpoints outside the service's writable volume.

```sh
awaitok keygen --alg ed25519 audit.key audit.pub
awaitok audit export --key audit.key --file events.jsonl --checkpoint head.json
awaitok audit verify --public-key audit.pub --file events.jsonl --checkpoint head.json
awaitok audit verify --public-key audit.pub --file events.jsonl --checkpoint head.json --live
```

Each export reads retained audit events in ID order in one SQLite query.
It includes actor IDs, the revision hash, configuration digest and original
policy rule ID. Protect these files as personal data. Payloads, file content,
delivery attempts and credentials are excluded.

Each line includes the previous line's SHA-256 (excluding LF), starting
with 32 zero bytes. The checkpoint signs the export time in milliseconds,
event count and final hash with an `awaitok-audit-v1` domain prefix.
Offline verification checks the exact chain, signature and length. It
does not establish the integrity of the database before the snapshot.
Secure the latest checkpoint independently against deletion or rollback.

With `--live` the signed rows must still match the beginning of the current
audit history. Later appends are allowed. Retention can legitimately remove
events and cause a mismatch. Export before expiry and keep older snapshots
for offline verification. Large snapshots hold a SQLite read transaction.
Schedule them outside peak write periods.
