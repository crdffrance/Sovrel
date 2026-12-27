# Automation and recovery

[Documentation](README.md) · [First backup](getting-started.md) · [Troubleshooting](troubleshooting.md)

[Single-file recovery](#recover-a-single-file) · [Independent copies](#add-an-independent-copy) · [Automation](#automation) · [Databases](#databases) · [Alerts](#optional-outbound-alerts)

Keep your original credentials and test at least one recovery on another machine. See [disaster drills](cli.md#recovery-without-this-computer) and [conditional repair](cli.md#repair-from-a-second-copy) before relying on a second copy.

## Remember a recovery phrase on this device

In **Restore from an existing backup**, test the location and choose a phrase. **Save the phrase in this account’s keyring** is off by default. After successfully opening a backup with restore points, Sovrel can store the original phrase in macOS Keychain, Windows Credential Manager or a Linux Secret Service (install the optional `libsecret-tools` package on Debian). Windows supports up to 2,560 UTF-8 bytes for this option. If saving fails, the backup remains open.

Choose **Use saved phrase** to request it again, or **Forget saved phrase** to remove that entry. The lookup is tied to the repository header, including when a second copy is opened from another location. A saved phrase is another way to open the backup for anyone with access to the unlocked system keyring. Keep an independent offline copy. This feature does not move scheduled agent credentials, alter an existing kit or change repository encryption. Remove unwanted keyring entries before uninstalling or in the OS credential manager.

## Lock the desktop window

Choose **Settings → Desktop → Set app password**. Use a unique password with at least 12 characters. **Lock now** hides open dialogs and disables tray backup controls. The window also locks at launch and when closed to the tray. Minimizing the window or switching apps does not lock it. If you opt into device authentication, press the button on the locked screen to request Touch ID or Windows Hello. The app password remains available. Removing it in Settings requires the current password.

This is a privacy screen for casual viewing. The app stores a salted Argon2id verifier in local user preferences. The OS account still controls those preferences and the CLI, files, notifications and scheduled agent are unaffected. Lock your OS session when leaving your computer.

## Search across plans

Choose **Restore → Find across dates → Search all plans** to search the primary repositories. Up to 250 recent matches are shown. Unavailable plans are reported and other results stay available. Select a match to switch to its plan, date and file. Offline and second-copy sessions stay within the repository you opened. In a terminal, use `sovrel search report.pdf --all-plans`. Search reads authenticated metadata and stops after the result limit. Run verification to check the entire backup.

## Browse a read-only volume

Choose **Restore → Explore → Mount read-only**. Select an existing parent directory outside your backup sources, protected folders and repositories. Alternatively run `sovrel mount SNAPSHOT_ID --to /private/mounts`. Add `--replica` before `mount` for a second copy. On macOS, the packaged app and CLI use the system WebDAV filesystem through NetFS, with no additional driver. Linux and Windows require a [mount-capable rclone build](https://rclone.org/commands/rclone_mount/) and a compatible driver (FUSE on Linux, WinFsp on Windows). Windows creates a new mount folder under the chosen directory. System accounts may restrict which directories are usable.

Leave Sovrel running while browsing. Use **Cancel** or Ctrl+C to detach. This is a read-only view. Files are decrypted on demand and visible to applications with access to the mount. The volume uses a temporary authenticated loopback connection. Rclone disk caching is disabled. Your operating system and other applications can cache file contents. Symbolic links are hidden. The volume does not hold a repository lock. Pin the point before mounting if cleanup may run. If a pack disappears or becomes inaccessible, a read can fail. Use normal restore to recover the full tree with metadata.

## Recover a single file

Open **Restore → Explore…**, select a file and use **Save a copy…** on a configured plan. Choose an existing folder and a file name. If the name is taken, Sovrel adds a number. The new file contains the verified data with private permissions. This mode leaves the existing file, its permissions and its timestamps alone. Use the normal restore into a fresh folder for directories, links, archived metadata or a resumable restore.

```sh
sovrel search invoice --all-plans
sovrel restore SNAPSHOT_ID --path 'docs/invoice.pdf' --save-as '/home/me/invoice.pdf' --keep-both
```

Search returns JSON lines with the plan, snapshot, job, archive path, date and size. It uses configured vaults and may read many manifests. The limit is 250 results per plan. Unreachable plans and truncated searches cause a nonzero exit even when other plans return results. Pass `--plan NAME` before `restore` when using a named plan.

The CLI refuses a collision unless you supply `--keep-both`. Use a trusted folder on a filesystem that supports hard links. The output path must be absolute. If atomic publication is unavailable, the operation fails. Use a new folder for the regular restore command.

**Preview** extracts plain text from small DOCX and ODT documents alongside existing image and text previews. Input is limited to 1 MiB, the document XML to 2 MiB and the text preview to about 16 KiB. No office application, external links or macros are used. Date comparison also checks stored ownership and extended attributes when present.

## Protect earlier versions

The overview shows volume, file counts, verification and average upload speed over the selected 7, 30 or 90 days. New metrics accrue with new backups. The local index can flag many changed files containing unusually unpredictable bytes. The sample comes from the first chunk when at least 64 KiB is available. The trigger requires a baseline of 20 files, at least 10 such changes and at least 15% of the baseline. New compression, migration and regular application changes can trigger it. An alert is a reason to investigate. Its absence cannot establish that files are safe.

```sh
sovrel retention pause
sovrel retention show
sovrel prune --dry-run
```

The emergency hold blocks future cleanup for this plan while backups and verification continue. A cleanup already running can finish. Other machines have their own settings. For an alert, inspect the changes and test the earlier point before acknowledging it. Acknowledgment pins the most recent earlier complete point from the same host and job without an alert, if available. Check the pin in `retention show`. Releasing the emergency hold keeps alerts and pins intact.

```sh
sovrel retention acknowledge FLAGGED_SNAPSHOT_ID
sovrel retention resume
sovrel prune --dry-run
```

### Add an independent copy

Use **Plans → Overview → Add a second copy**. Choose a separate disk, SMB share or S3 destination. Keep the repository prefix with the recovery instructions. The default prefix is `sovrel-replica`. A local folder uses a private child directory. The access test for a new local copy checks the parent. Completing setup checks the actual copy. The initial operation verifies the primary and transfers retained objects before enabling replication. An interrupted attempt can leave objects at the destination. Retry with the same destination and prefix.

Future backups require both destinations. Removing a primary snapshot preserves the second copy and can increase storage costs. Use **Verify second copy** or `sovrel replica verify --expect SNAPSHOT_ID` and periodically restore from that destination independently. On S3, set up Object Lock on the destination before choosing governance or compliance and a number of days. Retention can prevent deletion even by an administrator. Test permissions and cost in a disposable bucket first. See [replica setup and provider requirements](repositories.md#append-only-replica).

When the primary is unavailable, choose **Overview → Restore from second copy**. This opens a read-only session with the local vault. In the CLI, put `--replica` before the command. Neither command acquires a lock on the primary or modifies the secondary. Use the exact snapshot ID when the two histories differ.

```sh
sovrel --replica snapshots
sovrel --replica restore SNAPSHOT_ID --to /private/second-copy-restore
```

## Sources and schedule templates

**New plan → Suggested folders** offers common paths without scanning them. Choose a folder only if it exists. For a database job use **Edit plan → Sources → Databases** and select the database engine. A folder containing database files is not a substitute for a database export.

**Edit plan → Sources → Exclusions** lists rules for one folder. Type one relative pattern per line with forward slashes, or pick individual suggestions. Review them before saving. For example, `**/*.tmp` can match files throughout the tree. No suggestion is applied automatically. Remove the line to include matching files again in future backups. Earlier restore points stay unchanged.

Use **Overview → Schedule template → Copy schedule** on the first plan. On another plan choose **Preview from clipboard**, review both schedules and confirm the change. If the plan changed since preview, reopen the template before applying it.

## Automation

```sh
sovrel agent schedule --adaptive --pause-on-battery --limit-hours 08:00-18:00 --limit-mib 20
sovrel agent schedule --watch-changes --on-reconnect
sovrel template export > schedule.yaml
sovrel --plan laptop template import schedule.yaml
sovrel --plan laptop template import schedule.yaml --apply
```

**Automation** can postpone new scheduled tasks on battery. An active transfer can finish. The transfer limit applies during local hours, can span midnight and is shared by transfer workers. Leave the time window empty for all day. A rate of zero disables throttling. Adaptive mode takes available memory, CPU load and power into account. Transfers also reduce concurrency after transient errors or repeated slow data transfers, then raise it gradually on success. A fixed worker limit still caps concurrency. A pending rescan survives a restart. Source monitoring groups changes for a minute and limits retries to avoid continuous backups. A successful scheduled scan records its starting position so writes during that scan remain eligible for reconciliation.

- On macOS, the packaged agent replays [FSEvents](https://developer.apple.com/library/archive/documentation/Darwin/Conceptual/FSEvents_ProgGuide/UsingtheFSEventsFramework/UsingtheFSEventsFramework.html) and rescans when it detects a gap.
- On Windows, the agent checks the [volume change journal](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_query_usn_journal) after downtime and watches directory changes while running. An unrelated change on the same volume can trigger an extra scan. Sovrel never creates or resets a journal.
- On Linux, inotify watches directories while the agent runs. After downtime or if no journal is available, a catch-up scan covers changes that could have been missed.

An interrupted directory watcher retries with backoff. Filesystem events are hints. Ordinary scheduled backups still scan the sources. Reconnection uses the repository header, so an empty mount directory is insufficient.

**Automation → Watch selected files or folders** limits which changes trigger extra scans. Enter absolute paths inside configured sources. An empty list watches all sources. When coverage is recent and the event maps cleanly to a file job, Sovrel backs up that job with all its roots. Uncertain changes, missed events and overdue schedules can trigger a whole-plan scan, including database jobs. See [the watcher fallback rules](cli.md). Keep the normal schedule enabled. Events are grouped, so intermediate edits may be absent from the next point.

```sh
sovrel agent schedule --watch-changes --watch-path /srv/docs/budget.xlsx --watch-path /srv/docs/contracts
sovrel agent schedule --watch-path=
```

Enable **Quiet scheduled backups during limit hours** in **Automation**, or run `sovrel agent schedule --quiet --limit-hours 08:00-18:00`. Disable it with `sovrel agent schedule --quiet=false`. Scheduled backups starting inside `transfer_hours` use one worker and pace chunk processing at 16 MiB/s until completion. Blank hours cover the entire day. Manual backups, restores, database export processes and metadata scans are unaffected. Configure transfer limits separately. Allow longer for the first backup.

The template contains backup and verification intervals, daily time, adaptive mode, battery behavior and bandwidth settings. Preview is the default. Applying a template can enable or pause automated backups. Sources, credentials, destination, encryption, retention, pins and cleanup schedule stay with the receiving plan.

## Databases

Run discovery as the account that will perform the export. Install the matching vendor client and export tools first.

```sh
sovrel database discover postgresql
sovrel database discover mariadb
sovrel database add --engine postgresql --database billing billing-db
sovrel database add --engine postgresql --database billing --table invoices billing-invoices
sovrel database add --engine mariadb --database shop --table items shop-items
sovrel database list
sovrel backup billing-invoices
sovrel verify --restore-drill-sql
```

**Table** is optional in the desktop database form. A table job captures one literal table. Use a whole-database job for related tables and application-level consistency. Restoring a table job produces a SQL file. It cannot extract an arbitrary table from an older whole-database dump. Test imports in a new database before any production change.

PostgreSQL uses [pg_dump](https://www.postgresql.org/docs/current/app-pgdump.html) in plain SQL format without owner or access grants. Only simple table names in the public schema are supported for table jobs. Dependencies and roles may have to be prepared separately. Use local authentication or specify `--pg-user ROLE --pg-host HOST --defaults-file /absolute/private/pgpass`. The client uses port 5432 and requests certificate and host verification for remote hosts. See [PostgreSQL connection settings](https://www.postgresql.org/docs/current/libpq-envars.html). Preload `postgres:17-alpine` for the offline restore drill. It imports the dump with error stopping enabled and runs `pg_amcheck` in a temporary container without network access or host mounts.

MySQL and MariaDB table jobs keep triggers and omit database-wide routines and events. [MariaDB dump options](https://mariadb.com/docs/server/clients-and-utilities/backup-restore-and-import-clients/mariadb-dump) describe the underlying export. Best-effort dumps can capture nontransactional tables at different instants. This mode requests no global read lock. When at least two workers are enabled on Linux or macOS, transfer can overlap the encrypted staging of a best-effort dump. No restore point is committed until the export succeeds. Windows and explicitly locked exports finish staging first. A completed staged dump can be retried with `backup JOB --resume-sql`. Size and duration estimates use the previous successful run of that job. They are approximate, especially after changes in database size.

### Recover MySQL or MariaDB to an event cutoff

Use a **dedicated, single-database server**. Binary logs contain changes across the **entire server**, even if you select one database. Keep the destination encrypted and restrict access to the restored files. For shared servers, use a regular SQL backup instead.

Start with a trusted, complete SQL export taken offline or on an isolated copy with matching log coordinates. Include `--databases billing`, the completion comment, and a commented coordinate (`--source-data=2` on MySQL or `--master-data=2` on MariaDB). Preparing a coordinated export may require locks. Sovrel reads existing files and never asks the server to lock, flush, rotate or change settings. Use standard numbered, unencrypted, CRC32-protected, row-based v4 logs from that same server. Keep every log from the coordinate onwards. Start a new baseline before logs expire, the server identity changes or the chain exceeds 4096 closed logs.

In **Edit plan → Sources → Databases**, select MySQL or MariaDB, enable **Point-in-time recovery**, then choose the initial SQL file and binary log folder. No login is required. The CLI equivalent is

```sh
sovrel database add --engine mariadb --database billing --pitr-base /private/billing.sql --binlog-dir /srv/binlogs billing-history
sovrel database check-binlogs billing-history
sovrel backup --binlogs --dry-run
sovrel backup --binlogs
sovrel restore SNAPSHOT_ID --to /private/chain
sovrel database replay --from /private/chain --until 2026-01-31T12:30:00Z --to /private/recovery.sql
```

`database check-binlogs JOB` checks the local baseline coordinates and footer, log sequence, event boundaries, server IDs and CRC32 checksums. It reads all closed logs without contacting the database or the destination. It cannot prove the origin of the baseline or replace an import test.

`backup --binlogs --dry-run` lists only configured archive jobs. `backup --binlogs` saves those jobs without starting a dump or delaying the plan’s next full schedule. `backup billing-history` selects a single archive. Scheduled `backup --all` continues to include all configured jobs. For more frequent archive runs, create a separate archive-only plan with a shorter interval. A conventional SQL job continues to export the database until you explicitly change your setup.

Each point includes the baseline and all closed logs needed for recovery. New logs are validated while they are read for backup. A failed validation prevents publication. Keep the local baseline and the full sequence of logs available, including logs already uploaded. Ensure your log expiry policy leaves enough time to refresh the baseline. Unchanged content is reusable. The highest numbered log is treated as active. The first run needs at least one rotation. **The time of the last included rotation can be earlier than the backup time.** Check the time in the activity log. A gap or a damaged event fails the archive. Keep independent copies of the baseline and earlier backups.

After a complete restore, select **Prepare SQL**. Include all closed logs (`--latest-closed`), or choose a whole second with an explicit time zone (`--until`). Install the matching [MySQL decoder](https://dev.mysql.com/doc/refman/8.4/en/mysqlbinlog.html) or [MariaDB decoder](https://mariadb.com/docs/server/clients-and-utilities/logging-tools/mariadb-binlog/mariadb-binlog-options) on the recovery machine. The cutoff excludes events from that second onwards. Event time can differ from transaction commit time. Check long transactions and application consistency in a fresh, isolated instance before using the recovered state. Replay writes a new private SQL file only. It never imports into a running database. Keep enough free space for both the restored chain and the generated SQL, on a volume supporting hard links.

## Optional outbound alerts

Open **Overview → External alerts** for the selected plan. Expand HTTPS, Telegram or SMTP to add recipients. Set the low space threshold to zero to disable that check. Saving activates delivery by the agent without a separate test message. Select **Disable alerts** to remove all channels from that plan. Desktop notification preferences are independent.

No external channel is enabled by default. Choose only the channels you need. Keep configuration private and never commit real tokens. The following example uses a reserved placeholder host.

```yaml
alerts:
  webhook: https://alerts.example.org/sovrel
  summary: weekly
  min_free_mib: 10240
```

| Channel | Additional fields inside `alerts` |
| --- | --- |
| HTTPS JSON POST | `webhook` with a receiver accepting a JSON `text` field |
| Discord | `discord` with a private HTTPS webhook URL |
| Telegram | `telegram_token` and `telegram_chat` |
| Email | `smtp_host`, `from`, `to` and optionally both `smtp_user` and `smtp_password`. Use implicit TLS on port 465. |

The agent checks status while idle after tasks and periodically. It reports failures, incomplete or overdue backups, emergency holds, change warnings, low local disk space, unusually high upload volume and recovery. Delivery includes the configured host name, status and optional aggregate counts. Use a non-sensitive host label. Redirects are rejected. Only successful deliveries update local deduplication state. A delivery problem is logged separately. A stopped agent cannot notify you.

Use `daily` or `weekly` for the preceding one or seven complete local days, or omit `summary` for changes only. Free space checks cover the cache and a local primary destination when their capacity is available. Upload spikes require at least three active days within the preceding two weeks and at least 100 MiB uploaded today at over three times the previous daily average.

## Audit and verification

`sovrel audit` authenticates up to 1,024 recent backup, verification, applied cleanup and restore results in the local cache. Records cover operations after acquiring the repository lock with the local vault. They include start time, origin, operation, outcome and duration. Offline recovery and early failures are outside this history. A damaged history is reported and left intact. Deleting the entire log or rolling back to a previously valid version cannot be detected locally.

For maintainers, `bash tests/isolated-sql.sh` exercises fresh database imports with disposable MariaDB and PostgreSQL instances. Preload `mariadb:11.8.9` and `postgres:17-alpine` in the local Docker engine first. The script mounts only the test programs and scripts read-only and disables container networking.
