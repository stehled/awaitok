# Back up and recover AwaitOK

From the directory containing the running service's awaitok.db, schedule
`awaitok backup --output /backups/awaitok.db` with a fresh filename each time.
Use a private directory on a filesystem supporting hard links. The command
takes a consistent SQLite snapshot during writes and publishes the completed
file with mode 0600. It refuses to overwrite an existing path. Check the exit
status and protect and encrypt retained copies like the live database.
Snapshots can contain sensitive payloads and [attachment bytes](attachments.md) even after live retention expires.

Separately back up deployment.json, pinned contracts and runtime settings.
Keep signing keys, destination credentials and other referenced secret files
in a separate protected secret backup. Preserve the receiver's durable
deduplication records as well.

## Recovery drill

1. Keep workers stopped and block outbound traffic. Copy the snapshot to
   awaitok.db in an empty private directory with mode 0600. Never reuse
   journal, WAL or SHM files from another database. Restore matching
   configuration and secrets and run `awaitok validate`.
2. Offline, run `sqlite3 -readonly awaitok.db 'PRAGMA integrity_check;'`
   and require `ok`. Compare outstanding and uncertain deliveries with
   receiver receipts and durable deduplication records by action ID.
   A receiver may have accepted a job after the snapshot. Resolve any
   discrepancy with its operator before allowing retries. Keep workers
   stopped if an effect remains uncertain.
3. For drills use isolated local receivers and synthetic credentials only.
   Starting `awaitok serve` enables workers. After reconciliation, fence
   the previous instance before resuming production and verify known
   decisions and delivery statuses in the recovered service.
