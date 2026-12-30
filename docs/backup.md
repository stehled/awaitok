# Back up and recover AwaitOK

Set `AWAITOK_DATA_DIR` to the service's data directory and schedule
`awaitok backup --output /backups/awaitok.db` with a fresh filename each time.
Use a private directory on a filesystem supporting hard links. The command
takes a consistent SQLite snapshot during writes and publishes the completed
file with mode 0600. It refuses to overwrite an existing path. Check the exit
status and protect and encrypt retained copies like the live database.
For schema 8 and later, a backup with completed [attachments](attachments.md) includes
a second path beside the snapshot. For the command above the layout is

```text
/backups/
  awaitok.db
  awaitok.db.files/
    ab/ab1234.blob
```

The command copies only completed files referenced by the frozen snapshot.
It checks each size and SHA-256 before publishing the database last. If a
concurrent purge removes a required file, retry with a fresh output name.
Investigate repeated failures. An attachment directory alone is incomplete.
Snapshots without completed files need no companion directory. Older schemas
keep their original backup format.

Encrypt, retain and expire both paths together. Backups can contain sensitive
payloads and attachments after live retention expires.

Separately back up deployment.json, pinned contracts, preset files and runtime settings.
Keep signing keys, destination credentials and other referenced secret files
in a separate protected secret backup. Preserve the receiver's durable
deduplication records as well.

## Recovery drill

1. Keep workers stopped and block outbound traffic. Copy the snapshot to
   `awaitok.db` (mode 0600) in an empty private data directory. Copy
   `<snapshot>.files/` when present to `files/` beside the restored database.
   Keep directories at 0700 and files at 0600, owned by the service user.
   Startup checks all completed files before workers run. Never reuse
   journal, WAL or SHM files from another database. Restore matching
   configuration and secrets and run `awaitok validate`.
2. Offline, run `sqlite3 -readonly awaitok.db 'PRAGMA integrity_check;'`
   and require `ok`. Compare outstanding and uncertain deliveries with
   receiver receipts and durable deduplication records by action ID and
   revision. For [result reporting](webhook.md#execution-results), also
   reconcile execution IDs and recorded outcomes, including soft failures.
   A receiver may have accepted a job after the snapshot. Resolve any
   discrepancy with its operator before allowing retries. Keep workers
   stopped if an effect remains uncertain.
3. For drills use isolated local receivers and synthetic credentials only.
   Starting `awaitok serve` enables workers. After reconciliation, fence
   the previous instance before resuming production and verify known
   decisions and delivery statuses in the recovered service.
