# CLI operations

Use `sovrel help` for the installed version's options. The CLI is available on Windows, macOS, Linux and Synology DSM. Replace the examples' paths, plan names and snapshot IDs with your own values.

[README](../README.md) · [Desktop guide](desktop.md) · [Repositories](repositories.md) · [Tests](testing.md)

For a dedicated MySQL or MariaDB server, see [binary log archiving and offline recovery](automation-and-recovery.md#recover-mysql-or-mariadb-to-an-event-cutoff) for `database add --pitr-base` and `database replay`.

## Install on Debian

Use the [signed installer and setup assistant](../README.md#quick-start-on-debian) for a new server. Setup creates the local vault and uses one protected `config.yaml` for the destination, S3 credentials, sources and schedules. The local unlock secret is stored separately. Choose `phrase` in setup to use a private phrase saved in `/etc/sovrel/secret`. Use at least 24 characters and at most 4,096 UTF-8 bytes, without line breaks. Leading and trailing spaces in a new phrase are significant. Older CLI setup versions trimmed surrounding spaces, so use the exact phrase stored by the original installation for recovery.

Use the matching Linux archive for manual installation. Save a private configuration next to the extracted installer, based on the archive's `config.example.yaml`. Check that it uses the standard paths and an empty bucket prefix before initializing a new repository.

```sh
sudo ./install.sh --config ./config.yaml --init
```

The installer creates the `sovrel` account, installs the CLI and desktop app in `/usr/local/bin`, and puts the public key in `/etc/sovrel`. A new recovery kit is normally created under `/root/sovrel-recovery-kit`. Keep the private key and the fingerprint printed by `init` off the server. Pass `--public-key FILE` to preserve an existing recovery identity. For `secret_mode: phrase`, use `--secret FILE` with a private passphrase file. File mode generates a 32-byte secret if it is missing. To add the desktop component to an older CLI-only install, rerun the Linux installer.

Use `sudo sovrel COMMAND` for system plans. A previous installation can still use the dedicated `sovrel` account. Check the effective account before changing ownership or running a manual backup.

## System and personal plans

| Platform | System agent | System configuration |
| --- | --- | --- |
| Debian and Ubuntu | `sovrel-daemon.service` as `root` | `/etc/sovrel/config.yaml` |
| macOS | `com.sovrel.system-agent` as `root` | `/private/var/root/Sovrel/config.yaml` |
| Windows | `SovrelAgent` as `LocalSystem` | `%ProgramData%\Sovrel\config.yaml` |
| Synology DSM | Boot task as `root` | `/volume1/sovrel-admin/config.yaml` |

For a new system plan, install the full package and use the protected CLI for privileged commands. Use a separate destination or empty prefix for each new plan. Skip setup if the system plan already exists. On Linux:

```sh
sudo sovrel setup
sudo sovrel agent status
```

On macOS:

```sh
sudo '/Library/Application Support/Sovrel-System/bin/sovrel' setup
sudo '/Library/Application Support/Sovrel-System/bin/sovrel' agent status
```

Before the first plan is created, a fresh desktop profile can report `daemon=unconfigured`. Open the app or run `sovrel setup`. If a local vault already exists and the configuration has disappeared, recover the original profile first. A retired default plan can report `daemon=no_default_plan`. Use `sovrel plan list` and `sovrel --plan NAME agent status` for named plans.

Look for `daemon=running` and `agent_account=root`. Check `last_success` after the first scheduled run and test a restore. On Windows, `sovrel agent status` reports `agent_account=LocalSystem`. The **Maintenance** tab shows the account running the selected desktop plan.

Only one backup can write to a local cache at a time. If another backup owns it, Sovrel stops the new request before indexing or contacting the destination. Check `sovrel agent status` and any manual backup still running. Wait for it to finish before retrying. Dry runs remain available. The operating system releases the local lock when the process exits. Leave the lock file in place. `sovrel unlock` only applies to abandoned repository locks.

**Upgrading a desktop-writable Windows profile.** Check access to `%ProgramData%\Sovrel` even if the application has already been updated. A profile inherited from a previous installation can still grant a desktop user write access. In this case the LocalSystem agent cannot use it safely.

**New plan** checks permissions before asking for folders or credentials. If Windows requests administrator approval, the installed app rechecks the profile. A legacy profile opens a separate review window. Cancelling leaves the profile unchanged. You can still restore from a readable legacy plan without granting it system privileges.

1. Store the recovery kit offline and wait for the backup to finish. Use an elevated terminal to run `sovrel agent disable` with the currently installed CLI. If an older CLI reports that the task cannot be found, confirm in Task Scheduler that `SovrelAgent` is absent before proceeding. Sovrel accepts repeated disable requests after confirming that the task is absent.
2. Install the new version. Select **Secure profile** in the administrator review window or run `sovrel agent secure` as administrator. Review **each** source, destination and configuration hash before enabling the agent. Restart Windows to close any handles left open under the old permissions.
3. Run `sovrel agent enable --user root` and `sovrel agent status`. Check for `daemon=running` and `agent_account=LocalSystem`. If a previous attempt failed, check `next_backup` for the retry time.
4. Restore a file from an earlier point into a new private folder. After a scheduled backup, check `last_success` and restore a file from that new point too.

If an uninstall names a directory containing `.pre-system-agent-`, it found a cache archived during an earlier migration. Use the updated CLI and repeat the migration steps above. It preserves those cache contents and protects the directories. It refuses to follow links. Complete the administrator review and re-enable the agent after restarting Windows to clear the migration marker. If your goal is removal, wait for any active job to finish, disable the agent and follow the [uninstall instructions](#uninstall).

**Local destinations on Windows.** Use an existing directory owned by Administrators or SYSTEM that ordinary accounts cannot change or replace. A protected folder directly under a standard NTFS volume is supported. Never change permissions on the whole drive. A public folder or a directory junction is unsuitable for a privileged repository. Use the SMB destination type for network storage.

A file copy can lose the original repository's private access rules. If Sovrel reports `private file DACL must be protected from inheritance`, keep the original intact and have an administrator check the copy's ownership and permissions. Preserve the private ACLs when transferring a repository. Verify the copy and restore a file before switching plans. `agent secure` does not change a repository outside the installed profile.

For recovery from a disconnected local copy, use `sovrel rescue` or pass `--read-only` together with offline credentials before `snapshots` or `restore`. This avoids creating a repository lock. Keep the copy offline and use a separate destination.

Personal desktop plans on Linux and macOS run under their owner's account. On macOS, **a plan created or edited in the desktop app is a personal plan**; the separate root system agent does not run it. Use `sovrel agent status` without sudo for these plans. Stopping the personal agent leaves the system agent running. Sovrel keeps the system vault, cache and keys separate so that editing a desktop plan cannot direct the root service to read arbitrary files. A system plan needs its own recovery kit and must be created with the protected CLI and `sudo`, as shown above. Save `/private/var/root/Sovrel-Recovery-Kit` offline. For protected macOS folders, grant Full Disk Access to the protected Sovrel CLI for the agent that reads them; root privileges alone do not bypass macOS privacy controls. The root agent and updater execute `/Library/Application Support/Sovrel-System/bin/sovrel` from an administrator-owned directory. `/usr/local/bin/sovrel` is a convenience link for personal CLI use; use the protected path for commands run with `sudo`.

On an existing Debian server, inspect `systemctl cat sovrel-daemon.service` before changing accounts. A local override can pin a different user or command. Review it with the administrator. `sudo sovrel agent enable --user root` configures the next start. The current supervisor finishes work before reloading a replaced service file. Older agents may require a restart after work finishes. Verify the account again with `sudo sovrel agent status`. Check repository permissions and local SQL socket authentication before switching. Keep the existing identity for vault and repository recovery.

### Migrate a Linux system agent to root

Version 0.2.1 adds an offline migration for the standard systemd installation. The command operates on **all system plans** under `/etc/sovrel` and their state under `/var/lib/sovrel`. Use a recent Linux kernel with `openat2` support. The command leaves the repository format, encryption and backup schedules unchanged.

1. Keep an offline recovery method and a protected backup of the two profile directories and the service definition. Review every source, destination and SQL credential file. A root service can read sensitive files. Only migrate a trusted profile. Check any local scripts or monitoring tasks that still run as `sovrel`.
2. Run `sudo systemctl cat sovrel-daemon.service` and `sudo sovrel agent migrate`. This preview is also available as `--dry-run`. It lists plans and ownership counts without printing secrets. The command preserves local systemd drop-ins. If overrides are present, review them and ensure they select the root user and group before applying. Preserve local security controls. After editing a unit, run `sudo systemctl daemon-reload`.
3. Wait for backups, restores, checks and maintenance to finish. Check `sudo -u sovrel sovrel agent status` for an existing legacy plan. Close other Sovrel processes and stop any external triggers for the maintenance window. **Only after the agent is idle**, run the following commands in order. Stop on any error.

```sh
sudo systemctl stop sovrel-daemon.service
sudo sovrel agent migrate --apply
sudo sovrel agent enable --user root
sudo sovrel agent status
```

4. Confirm `daemon=running`, `agent_account=root` and the next scheduled times. Check access to any external local destination separately. Verify a restore to a fresh folder before relying on the new setup.

The migration changes ownership and restricts permissions on legacy profile entries. It refuses unsafe links, unusual ownership, writable configuration and unsupported units. It checks each local vault with its corresponding secret. On a reported apply failure it attempts to restore changed permissions and the previous service definition. Review the error before restarting. A power loss can interrupt rollback. Keep your protected copy until validation is complete. The migration itself leaves the service stopped and never starts a backup.

Before moving an existing Linux installation to root, review ownership and write permissions of `/etc/sovrel`, `/var/lib/sovrel`, its plan files, cache, vault, keys and SQL credentials. The root agent refuses paths that a less privileged account can replace. The installer preserves an older `sovrel` account profile until you have migrated these paths and checked its repository and sources; it does not change ownership during an active backup. A new root installation creates protected root-owned state.

The privileged CLI also checks the system `config.yaml` and named system plan files before a manual backup, restore or verification. On Linux and macOS, it refuses a linked, non-root-owned or group/world-writable system configuration and writable ancestors. Finish active work, correct ownership and permissions as administrator, then retry. On Windows, it checks the installed profile ACL; use the `agent secure` migration above for an older desktop-writable profile. The installer and CLI do not silently elevate that profile.

Administrators can still select `sudo sovrel agent enable --user sovrel` for a restricted installation after preparing access to configuration, secrets, cache, repository and sources for that account. New system installations store private files under root ownership.

### Resume or recover setup

`sudo sovrel setup` resumes an unfinished setup. `sudo sovrel init --wizard` opens the assistant. With a complete configuration, `init` can initialize a new repository non-interactively as the backup account.

If the original vault exists but `/etc/sovrel/config.yaml` or `/etc/sovrel/secret` is missing, use `sudo sovrel setup --recover` with the original destination and recovery kit. The assistant checks the offline identity and repository before replacing local setup files. For an external kit, use `sudo sovrel setup --recover --kit DIR`. When reinstalling the extracted archive with an external kit, pass `--recover --recovery-kit DIR` to `install.sh`.

## Install on Synology DSM

Choose `sovrel-v*-dsm-amd64.tar.gz` or `sovrel-v*-dsm-arm64.tar.gz` from the [latest stable release](https://github.com/crdffrance/Sovrel/releases/latest). Run `sudo ./install.sh` or `sudo ./install.sh --config ./config.yaml --init`. Before upgrading a non-root installation, review existing ownership and task scripts. The installer refuses an unsafe administration tree.

The standard layout is `/volume1/sovrel-admin`, with the CLI in `bin/sovrel`, settings in `config.yaml`, and the offline identity in `recovery-kit`. Copy the kit and fingerprint away from the NAS. Run a backup and test a restore as the task account.

On a fresh installation with systemd, Sovrel enables `sovrel-dsm.service` and starts it immediately. Check `sudo systemctl is-enabled sovrel-dsm.service` and `sudo systemctl is-active sovrel-dsm.service`. The service waits for the volume and supervises all initialized plans. Do not create a second backup task. On an older installation, wait for current jobs to finish and remove the previous DSM backup and daemon tasks before running `sudo /volume1/sovrel-admin/bin/sovrel agent enable`.

If the installer reports that automatic registration is unavailable and there is no existing agent, use DSM Task Scheduler. Create one triggered user-defined script at boot as `root`. Use `/volume1/sovrel-admin/daemon-task.sh`. Run it once from the scheduler and check `sudo /volume1/sovrel-admin/bin/sovrel agent status`. Schedule `/volume1/sovrel-admin/update-task.sh` daily as `root` for verified updates. If you use the supplied daily `backup-task.sh` instead, disable the boot-up daemon task. [Synology Task Scheduler](https://kb.synology.com/en-global/DSM/help/DSM/AdminCenter/system_taskscheduler)

## Verify a download

Release assets include `SHA256SUMS` and `install-debian.sh`, each with a detached `.sig` SSH signature. Get the [release signing public key](../packaging/release-signing.pub) from a trusted copy of the repository. Its fingerprint is `SHA256:XaL127LPF6xLoUpMZNYUqD2ZbFw63WqZAlCH1JdoEXs`.

From the directory containing the public key, manifest, signature and chosen archive, the following verifies the manifest and a single Linux archive. Set `archive` to its exact filename.

```sh
archive=sovrel-v0.1.43-linux-amd64.tar.gz
sed 's/^/sovrel-release /' release-signing.pub > allowed_signers
ssh-keygen -Y verify -f allowed_signers -I sovrel-release -n file \
  -s SHA256SUMS.sig < SHA256SUMS &&
  awk -v file="$archive" '$2 == file { print }' SHA256SUMS | sha256sum --check
```

With the GitHub CLI you can also verify provenance using `gh attestation verify "$archive" --repo crdffrance/Sovrel`. On Linux and DSM, `x86_64` corresponds to `amd64`, and `aarch64` to `arm64`.

## Day-to-day commands

With a paired agent running, follow a local or SSH command in **Servers → Open → Live CLI**. Manual operations are labelled **CLI** in the [console and history](agent-console.md#follow-a-cli-operation). Use the same configuration and plan as the agent. No extra flag is needed. The terminal does not transmit arbitrary shell output.

| Task | Command |
| --- | --- |
| Preview a folder | `sovrel backup files --path /srv/photos --dry-run` |
| Save and back up a folder | `sovrel backup files --path /srv/photos --name photos` |
| Save a folder for a later run | `sovrel backup files --path /srv/photos --configure` |
| List local and active delegated folders | `sovrel list files` |
| Stop scheduling a folder | `sovrel delete files --name photos` or `sovrel delete files --path /srv/photos` |
| Back up all folders | `sovrel backup files --all` |
| Back up all folders and database jobs | `sovrel backup --all` |
| List committed restore points by date | `sovrel restore list` |
| Browse the newest point for a job | `sovrel restore browse latest --job photos` |
| Inspect an archived folder recursively | `sovrel restore browse FULL_ID --path photos/Album --recursive` |
| Restore the most recent point for a source | `sovrel restore files --name photos --path /tmp/sovrel-restore --latest` |
| Restore part of a specific point | `sovrel restore FULL_ID --to /tmp/sovrel-restore --path photos/Album` |
| Restore several paths in one resumable operation | `sovrel restore FULL_ID --to /tmp/sovrel-restore --paths-json '["photos/a.txt","photos/b.txt"]'` |
| Restore the latest point containing an original absolute file path | `sovrel restore --path /etc/hosts --to /tmp/sovrel-restore` |
| Run a rolling or full integrity check | `sovrel verify` or `sovrel verify --full` |
| Keep daily, weekly and monthly points | `sovrel retention set --daily 7 --weekly 4 --monthly 12` |
| Preview or apply retention | `sovrel prune --dry-run` or `sovrel prune --apply` |

### Browse and restore a folder

Run these commands on the server as the backup account. For another plan, insert `--plan NAME` immediately after `sovrel`. Replace `FULL_ID` with the complete identifier from the dated list. Browse the archive one directory at a time and use the exact archived path, including the root name.

```sh
sovrel list files
sovrel restore list
sovrel restore browse FULL_ID
sovrel restore browse FULL_ID --path photos
sovrel restore FULL_ID --path "photos/Family album" --to /tmp/photos-recovered
```

Browsing reads the snapshot metadata. It works even after the source has been removed. The output shows entry types, byte sizes and quoted paths. Check the warning on partial points. A missing file may exist in an earlier point. Use `sovrel search TEXT` to find versions. Use `--recursive` for all descendants. Without an ID, the newest matching point is chosen. An absolute path such as `--path /srv/photos` requires a current source mapping. Using the same explicit ID for browsing and restoring avoids selecting a newer version by accident.

Use a new restore destination. Sovrel preserves existing files at the destination. Before transferring file contents, Sovrel checks free space and tests hard links on the target volume. Publishing a verified file safely requires this capability even when the original file had no additional links. If a volume refuses the test, choose another destination. In a restore request, an original absolute file path is resolved from the configured source. A path within an explicit snapshot starts with its source alias. Removing a source stops future backups and leaves its existing restore points in the repository.

Adding a new directory locally preserves the [existing console permissions](agent-console.md#add-a-folder-on-a-paired-machine).

Use `--include` or `--exclude` with `backup files --path DIR` for comma-separated, source-relative paths or patterns. Quote shell glob patterns, for example `--exclude '**/*.tmp'`. A dry run previews source selection without editing YAML or contacting S3.

Create separate plans with `sovrel plan create photos`. Use `sovrel plan list` to see destinations and schedules. Put `--plan photos` before a command to use that plan. The default configuration continues to be the `default` plan. A named plan can be reconnected using `sovrel plan recover photos --kit DIR`. Use `--config FILE` or the `SOVREL_CONFIG` environment variable when an installation uses a custom configuration path.

### Preview and restore by pattern

Use the full archived name, including the root. Preview the selection first. Remove `--preview` to restore to a fresh directory.

```sh
sovrel restore FULL_ID --include-glob 'photos/**/*.jpg' --exclude-glob 'photos/private' --to /tmp/photos-recovered --preview
sovrel restore FULL_ID --include-glob 'photos/**/*.jpg' --exclude-glob 'photos/private' --to /tmp/photos-recovered
```

Preview validates the manifest and reports selected entries and regular-file bytes. It does not check the destination, read file bodies or count additional space for link targets. A partial snapshot still produces a warning. A pattern with no matches stops the operation.

Use one pattern per flag. The separator is `/` on every platform. An excluded directory excludes all descendants. To include a directory tree, use `folder/**`. Keep using `--path` or the literal `restore files --include` for names containing wildcard characters. Patterns cannot be combined with literal selections, brace expansions or `--save-as`. To resume, repeat the same snapshot, destination and patterns. A filtered restore has no desktop resume shortcut.

For timing diagnostics use `sovrel --debug restore FULL_ID --to DIR`. Elapsed times begin at the manifest walk. Download and authentication times overlap worker staging. Grouped sync and staging totals may exceed wall time. The repeat counter tracks the first 65,536 distinct pack IDs. Only aggregate values appear in these two diagnostic lines.

## Measure backup and restore performance

Run the development build locally with no configuration or network access required.

```sh
sovrel benchmark
sovrel benchmark --files 32000 --workers 4 --json
sovrel --config /etc/sovrel/config.yaml benchmark --repository
```

The default run generates 3,200 compressible 2 KiB files, creates a disposable AES-256-GCM repository on the temporary volume and measures an initial backup, a repeat with no changes, a 1% rewrite, full verification and a full restore. A successful exit requires every restored file to match the expected bytes. The command cleans up its own directory on return. Use a multiple of 100 between 100 and 100,000 files, with 1 to 16 workers. Leave sufficient free space and avoid running benchmarks alongside production work.

The optional `--repository` flag adds three read-only fetches of the configured recovery header. It requires the usual destination access. It does not write to the destination or inspect snapshots. The samples measure request latency including connection setup on the first fetch. They do not measure upload bandwidth, validate the recovery key or check the integrity of your existing backups.

Elapsed time is wall time. CPU time can exceed elapsed time across workers. Heap usage is a sample at the end of each phase. Disk samples include a 4 KiB write and file sync. The JSON report includes cache setup, scan pipeline, reads, index registration, checkpoints, pack encoding with compression, object sealing and opening, repository writes, readback and finalization. Timings overlap and some aggregate concurrent operations. The largest timed component is a starting point for investigation. Compare multiple runs on the same machine and volume with the same flags.

[Engine experiments, compatibility and limitations](benchmarks/engine-070.md)

## Schedule and monitor

After a successful restore test, set the intervals and enable the Debian service. These administrative commands target the default plan.

```sh
sudo sovrel agent schedule --backup 6h --verify 24h --prune off
sudo sovrel agent enable
sudo sovrel agent status
sudo journalctl -u sovrel-daemon.service -n 50
```

| To change the `photos` plan | Command |
| --- | --- |
| Back up every six hours | `sudo sovrel --plan photos agent schedule --backup 6h` |
| Back up daily at 02:15 local time | `sudo sovrel --plan photos agent schedule --backup daily --time 02:15` |
| Pause future backups and keep the maintenance schedule | `sudo sovrel --plan photos agent schedule --backup off` |
| Pause all scheduled tasks for the plan | `sudo sovrel --plan photos agent schedule --backup off --verify off --prune off` |
| See the current schedule and recent results | `sudo sovrel --plan photos agent status` |

Each schedule command updates only the options supplied. Intervals range from one minute to 365 days. In YAML, the equivalent keys are `backup_interval`, `backup_time`, `verify_interval` and `prune_interval`. Use `agent schedule --protection-max-age 7d` to warn when no complete restore point has been made for seven days; `auto` uses twice the backup interval and `off` disables this warning. An idle agent picks up changes to an existing plan in about a second. A running operation completes before the agent schedules its next task. The installed agent discovers new plans within a minute.

The agent runs a plan's first backup when it starts with backups enabled and catches up on missed runs. The first scheduled retry normally follows 15 minutes after failure. [Repeated connection failures](#interrupted-transfers-and-restore-tests) have longer delays. If another operation holds the repository lock, the agent defers the scheduled task for 15 minutes. A deferral leaves any earlier failure visible until a successful run. Manual commands still report that the repository is busy. `agent status` shows the next run as `next_backup` and marks a retry with `next_backup_is_retry=true`. Verification and cleanup start after their first interval. A plan with all three tasks off idles until its schedule changes. Run `sudo sovrel agent disable` to stop the service for all plans. `daemon` is an alias for `agent`.

To enable scheduled cleanup, review `sovrel prune --dry-run`, give the repository identity deletion rights, and set an interval such as `--prune 7d`. The agent serializes backup, verification and retention. Scheduled pruning verifies the repository before deleting.

In a compatible terminal, Sovrel highlights progress and information in cyan, successful operations in green, warnings and partial backups in yellow, errors in red and debug messages in magenta. To disable colors for one command, run `NO_COLOR=1 sovrel backup --all`. Set `TERM=dumb` to disable the live display as well. Redirected streams, JSON reports and `sovrel version` stay plain. For example, `sovrel backup --all > snapshots.jsonl` keeps progress visible on the terminal.

## Check a running agent

Use `sovrel status --local` for the agent state and schedule without opening
the repository. The output starts with `scope=local repository_checked=false`.
This command cannot confirm that a restore point exists.

Use `sovrel status` for the latest committed points and verification state.
On S3, Sovrel lists current commit and manifest versions on each check.
It can reuse a locally authenticated summary for up to 24 hours when both
versions match. Missing version information, a changed object or an unreadable
summary forces a new read. The first check can take longer. Restore, prune
and integrity verification never use this summary.

## Follow a backup

The CLI displays progress when run interactively and writes periodic status to redirected logs. A first file backup starts without counting the entire tree, even when the desktop, agent or console follows it. The bar is indeterminate until an estimate is available. Later runs use previous counts. Use `backup --all --estimate` to request a fresh pre-scan. Backup results include a JSON line on stdout for each saved snapshot. Commands that also configure a source can write a status line to stdout. Logs and progress are on stderr. Pass `--debug`, or set `SOVREL_DEBUG=1` or `SOVREL_LOG_LEVEL=debug`, for details about files, cache, pack verification and publication. Configured credentials are redacted.

When Sovrel synchronizes repository indexes, it prints the final count before scanning the source. During a file backup you might see this line.

```text
[<=>] Backing up  8.0 GiB  623300 files  reused 8.0 GiB (dedup 100%)  sent 0 B
```

Here, Sovrel has reused all 8 GiB processed so far. The job is still running. **Wait for `Snapshot saved`** to confirm the new restore point, and check for warnings about omitted files. The `dedup` percentage divides reused bytes by the sum of reused and new bytes before compression. It starts at `--` until there is data to measure. SQL backups show this figure in the transfer details. On narrow terminals the CLI prioritizes the phase and reuse counters over speeds and file names.

With an inventory, the CLI estimates progress and time remaining as the backup runs. For a single large tree of small files, the label `files` means the percentage uses file counts. The separate `dedup` figure measures reused data.

```text
[==========>       ] Overall ~56.25% files  ETA ~12s Backing up  72.0 MiB / ~128.0 MiB  9216/~16384 files  reused 72.0 MiB (dedup 100%)  sent 0 B
```

Other inventories use logical bytes when available. The ETA uses recent progress, including reuse, and allows for data awaiting upload and verification. It disappears when progress stalls or the source outgrows its estimate. For a batch of file jobs with known sizes, `Overall` includes the other jobs. With mixed job types or unknown sizes, the CLI reports the current job. Only a saved restore point earns a completed bar.

While reading a file of at least 32 MiB, the CLI also shows the current file percentage. If only the file count is known, an ETA after the singular `file` label applies **only to that file**. For example, `Overall ~99.97% files · file 43.0% ETA ~2m26s` means about 146 seconds remain on that file. The total time for the rest of the tree is unknown. A file estimate needs at least 30 seconds of recent observations. When the inventory includes a valid byte total, the job ETA appears before the file percentage and uses byte throughput. The agent never reports the file's remaining time as the job ETA.

**After an interruption**, rerun the same backup command. A completed file inventory is saved locally even if the transfer fails. If the first walk stopped before producing totals, the retry starts immediately and counts files in the background. The percentage appears once a complete estimate is available. These counts never authorize skipping files. See [how progress estimates work](backup-throughput.md#reading-progress).

For file backups, `files/s` counts recently processed files. The `processed` rate includes reused data. The `sent` rate counts uploaded content, which can stay at zero for unchanged data. Neither rate measures link capacity. See [large file trees and performance tests](backup-throughput.md).

On a changing source, `discarded` counts bytes processed during rejected
reads. A successful retry can still produce a complete restore point.
`held back before upload` counts raw bytes dropped from the pending pack,
before compression and encryption. Check the final result for omissions.
The rate per active write second excludes time outside content uploads.

If a lock remains after an abrupt stop, confirm the operation named by the lock is no longer running, then use `sovrel unlock --token TOKEN`. `sovrel status` reports verification state and the latest snapshot per source. After an integrity failure, correct the underlying problem and run a full verification before resuming pruning.

## Interrupted transfers and restore tests

Once connected, backup and restore retry transient S3 and SMB transfers up to six times with delays of 1, 2, 4, 8, 16 and 32 seconds. Connection and provider timeouts are additional. Workers share a reconnect and check the repository identity and any held lock. A lost acknowledgement on a conditional upload triggers authenticated readback. A changed owner stops the transfer. When a network failure prevents release, a local authenticated record allows the next operation to replace only that exact finished owner's lock.

On a direct S3 connection, some interrupted reads can continue at the first missing byte. The process retains a prefix in memory only for immutable packs, indexes, pages and snapshots between 64 KiB and 16 MiB with a strong ETag. Each retry first checks the repository and held lock. Sovrel checks the byte range, size, ETag, version and modification time, then authenticates the assembled object. Up to two suffix requests fit inside the normal retry budget. Servers without range support fall back to complete reads. Mirrors keep their existing repair policy.

The scheduler keeps separate failure histories for backup, verification and cleanup. After a network, DNS or timeout failure, or a missing destination or repository header, the same scheduled task waits 15, 30, 60 and then 120 minutes between failed runs. Restarting the agent preserves the delay. A changed reason starts a new series. Other failures and busy repositories keep their 15-minute interval. A partial backup stays visible in the history. It does not enter the network retry loop.

If a failed local destination or its header disappears and then returns, the agent can retry sooner. It looks for the existing header within the configured directory and prefix. Seeing a marker only wakes the scheduler. The usual identity, repository lock, pause, maintenance and retention policies still apply. The agent never initializes a missing repository during a retry. The optional reconnect trigger can independently request an extra backup even without an earlier failure.

For an unpaced ordinary file of at least 32 MiB, eligible multi-worker jobs can read and identify up to eight chunks ahead while the writer checks the previous group against the cache. Memory or I/O pressure limits read-ahead. For a slow first pack of a large file the agent saves the verified index early. This can save a repeat download. A checkpoint does not commit the file or a restore point.

Rerun a manual file backup to rescan current sources and reuse uploaded packs. An unfinished run has no guaranteed restore point. Keep the same cache and configuration for staged SQL exports.

To resume a restore, repeat the same command or choose the same snapshot, selection and destination in the desktop app. The `latest` selector stays pinned to the original snapshot when a matching restore is pending. Keep the destination private. It contains restored data, an authenticated `.sovrel-restore-v1` marker and potentially hidden partial plaintext files. A folder restore can also resume after an abrupt process exit. The original snapshot must still exist.

**Checking restore destination** reports how many entries have been inspected. Sovrel authenticates previous files and copies verified chunks into fresh private output. A write interrupted inside a chunk requires fetching that chunk again and checking its surviving bytes. Changed contents stop the restore. Choose another empty folder if you edited a file. Leave enough free space for a second copy of the largest partial file.

On Linux, resuming a large restore can still use grouped writes for folders that have no published or staged files. Sovrel checks previously started folders individually. It never replaces an existing destination to use this optimization. No new option is needed.

Sovrel removes its own temporary names after successful recovery. Files left by an older build with random temporary names are not automatically deleted. Keep those directories private. Single-file `--save-as` operations do not support resume. If an interrupted operation held a repository lock, confirm that its owner has stopped before releasing that specific lock.

Scheduled verification and scheduled cleanup test recovery before reporting success or deleting history. Desktop full verification does the same. Run `sovrel verify --restore-test` or `sovrel verify --full --restore-test` from the CLI. For the latest snapshot of each host and job, Sovrel rotates the sample daily, writes one nonempty file up to 16 MiB and 4,096 chunks into a private temporary directory, syncs and rereads it, checks the authenticated chunk IDs and removes the sample. When all files exceed either limit, it tests one chunk up to 2 MiB. The log distinguishes a file, a chunk and an empty snapshot. This exercises file recovery. Use a full drill to exercise all files in the latest point of each configured job.

### Resuming large files

Rerun the same backup with the same profile and cache. For ordinary local files of at least 256 MiB with a reliable identity and change time, Sovrel periodically saves a verified prefix at a chunk boundary. The 128 MiB checkpoint interval is a target. Pending uploads or readbacks can delay it. A checkpoint is local and is never published as a restore point. If the file changed or its blocks are unavailable, expect a fresh read. Cloud placeholders, cautious reads and database archive streams are excluded.

The overall estimate prefers bytes. A file count alone cannot predict how long the last large file will take. The CLI can show an unknown total and individual file progress until a volume estimate is available. Automatic compression also recognizes common archive headers and checks content before skipping compression. With adaptive workers enabled, S3 transfer size, latency and throughput guide concurrency. Repeated local errors can delay retries up to 12 hours. A manual retry remains available after correcting the cause.

### Live SQLite databases

Create a dedicated local job with an absolute path and a short job name.

```sh
sovrel database add --engine sqlite --database /srv/telemetry/live.db telemetry
sovrel backup telemetry
sovrel snapshots
sovrel restore SNAPSHOT_ID --to /tmp/telemetry-recovery
```

Choose the telemetry point and a fresh destination. The restored file is `telemetry.sqlite`. Test it away from the running application. A dedicated job does not change file exclusions. If the enclosing folder is backed up, review its exclusions for the database and companion files after testing the dedicated job.

Sovrel opens the database read-only and uses SQLite online backup. It includes committed WAL data, checks the standalone copy with `PRAGMA integrity_check` and closes the source before upload. The agent needs SQLite read access including companion files. Use a local filesystem with working SQLite locks. Protected files and symbolic links to the database are refused. Busy retries are bounded and the copy phase has a 30-minute limit.

Allow at least the database page volume plus 64 MiB free in the private cache, with extra room for growth. The temporary copy contains plaintext even when repository encryption is on. Sovrel removes it on return, including cancellation. After a crash check for leftover private `.sqlite-copy-*` directories before reusing the machine. A full restore drill checks the restored SQLite file directly, without Docker.

### Review missing history

If `sovrel verify --full` records missing unexpired points, first confirm the account, endpoint, bucket, prefix and repository identity. Investigate storage failures and try version recovery or a second copy first. Preserve the local cache and vault. With the original profile, run `sovrel verify --reconcile` to list missing points and obtain a confirmation token. The preview does not accept loss.

**Only after reviewing every missing ID and confirming that recovery is impossible**, run `sovrel verify --reconcile --accept-loss TOKEN` locally with that exact token. This acknowledges permanent loss and can allow retention to resume. It cannot recover deleted data. A changed inventory requires another preview. A missing repository header, an empty repository or an invalid surviving backup requires recovery separately. Never initialize over the affected prefix.

Confirmation requires the primary repository lock. Sovrel verifies the remaining packs, tests temporary restore samples and records an authenticated receipt before updating the local history. A receipt does not authorize future losses. Check the result with `sovrel verify --full --restore-drill` to exercise the latest point of every configured job. Allow for downloads and temporary disk usage. A sample alone cannot prove a complete restore.

### System backups

Use `sovrel capture list` to see configured system jobs. See [system recovery](system-recovery.md) for software inventories, Docker, offline disk images, Proxmox and read-only recovery.

### Recovery without this computer

These commands require v0.2.0 or later. Keep a protected copy of the plan configuration, destination credentials and a recovery method away from the original computer. Check the original host and job names. Use a private, trusted test machine with free temporary space for the largest job.

```sh
sovrel backup --all --estimate --dry-run
sovrel --phrase-file /private/phrase verify --disaster-drill
sovrel --identity /private/private.json --fingerprint FINGERPRINT verify --disaster-drill --second-copy
```

The first command estimates file sources. The other commands perform real, read-only recovery from the chosen store. Each job needs a complete latest point. The drill restores to a private temporary directory and removes it afterwards. Restored data can be readable on disk while the test runs. A SQL dump still requires an import test. The second-copy drill requires the configured replica and can work with an inaccessible primary. Without explicit recovery arguments, phrase-mode plans use the configured phrase file. Never paste the phrase into a command.

### Repair from a second copy

Check that the primary is reachable, keep the second copy protected and pause competing maintenance. Review the preview before applying repairs.

```sh
sovrel verify --repair-preview
sovrel verify --repair
```

Preview takes a repository lock and reports `repairable_objects` without replacing backup data. Both commands can read the entire backup. Apply scans again, authenticates the proposed data, conditionally replaces damaged objects on the primary, rereads replacements and runs full verification. The secondary stays read-only. This requires a matching repository, a usable local vault, conditional writes and enough surviving evidence of the primary history. It cannot reconstruct missing recovery credentials or restore intentionally expired history. An interruption can leave some repairs in place. Resolve the cause and preview again. Never delete the only remaining good copy.

Two optional top-level settings apply to scheduled verification. Both default to false.

```yaml
check_recovery_phrase: true
auto_repair: true
```

Enable the first only for a phrase-enabled repository. It checks the stored phrase against the repository and local vault. Test a separately stored copy of your phrase yourself. The second requires a replica. It attempts repair after a non-transient verification failure. Reads, writes and full verification can incur storage and transfer charges.

### Full restore drills

```sh
sovrel verify --restore-drill
sovrel verify --full --restore-drill-sql
sovrel agent schedule --verify 7d --restore-drill full
```

Under **Edit plan → Schedule → Integrity and retention schedules**, **Restore during verification** controls the same `restore_drill` setting. Use `sample` (default), `full` or `sql`. The plan needs an active verification schedule. Cleanup still tests a sample. A successful cleanup cannot substitute for a scheduled full drill.

Both the rotating sample and the full drill normally use a temporary directory in the private cache. On Windows, a standard user with a readable legacy profile and a cache in the installed system profile uses a private temporary directory under `%LOCALAPPDATA%` instead. Check free space on that volume. The directory receives a private access list before any restored content is written. Protected profiles still require administrator approval.

A full drill restores one job at a time and rereads the output against the authenticated snapshot. It checks contents, links, modification times and Unix permission bits. A missing or partial latest point for a configured job on this host fails the drill. The log shows elapsed time and snapshot ID for each successful job. Sovrel removes the temporary tree and reports cleanup failures. Allow space for the largest job in uncompressed form and account for download costs. The repository lock stays held during the drill. The separate `--full` flag verifies all stored packs, including older data.

The `sql` option additionally imports each configured SQL dump into a disposable local Docker container and runs the database table checker. Preload the matching image from `mariadb:11.8.9`, `mysql:8.4` or `postgres:17-alpine`. Allow extra space for the imported database. The agent needs access to a trusted local Docker engine. The container has no network or host directory mounts. The dump enters through standard input. A successful import cannot guarantee transactional consistency of a best-effort dump. Rehearse recovery on a replacement machine separately, including credentials, permissions and application checks.

### Reading protection status

`sovrel agent status` reports `last_complete`, `last_complete_age_seconds` and `last_partial` when available. `last_success` refers to the last complete backup. A manual `backup --all` covering the entire plan also contributes. The deadline for a first complete backup starts when the agent observes the enabled schedule. Monitor `protection_overdue` together with `daemon` and the configured intervals. Desktop alerts require an open desktop app with notifications enabled. An external monitor should check the host if it can be offline.

One supervisor shares a single execution slot across scheduled plans, rechecks pending changes before starting and keeps parallel workers within each operation. Manual commands and separate system and personal supervisors remain independent.

Backup, restore, verification and retention check for at least 1 MiB free in the local cache. Backup checks the same minimum on local destinations and on SMB servers reporting capacity. Large local repository writes and SQL staging blocks recheck space as they go. Restore estimates remaining file sizes rounded to 4 KiB, counting hard links once and allowing for a fresh copy of each partial file. These checks do not reserve space. Filesystem overhead, competing writes, compression, deduplication and remote quotas can affect the actual space needed. S3 has no portable free-space query.

## Configure S3 and sources

Use an existing bucket and a dedicated empty prefix for the first `init`. The endpoint must support AWS Signature v4, object pagination and conditional writes with `If-None-Match: *` and `If-Match`. For an S3-compatible service, set the HTTPS `endpoint` and enable `path_style` when the service requires it.

```yaml
repository:
  bucket: YOUR_BUCKET
  region: eu-west-1
  prefix: sovrel/YOUR_HOST
  access_key_id: YOUR_ACCESS_KEY_ID
  secret_access_key: YOUR_SECRET_ACCESS_KEY
  # session_token: YOUR_OPTIONAL_SESSION_TOKEN
```

Keep this file private. The Debian installer uses mode `0640` and ownership `root:sovrel`; the DSM configuration uses `0600`. Personal, non-elevated clients can use an AWS profile or environment credentials when the inline keys are absent. A root process, elevated Windows client or LocalSystem agent does not load AWS shared profile files or run their `credential_process`; use inline keys, static AWS environment credentials supplied by a trusted administrator, or an EC2 instance role. Set `region` and any S3-compatible `endpoint` in this YAML for a privileged plan. The privileged client ignores AWS endpoint and proxy environment settings and refuses process-level certificate overrides; install a private CA in the operating system trust store. Inline keys take precedence. After migrating keys into YAML, test `sovrel snapshots` before removing the old credential source. The backup identity needs list access to the prefix and permission to read and create objects. CLI restore also needs permission to write `control/lock-v1` to prevent concurrent pruning. Scheduled pruning requires delete permission. You can run pruning separately with a maintenance identity that has deletion rights.

See the complete [Debian](../examples/debian.yaml) and [DSM](../examples/dsm.yaml) examples. A folder entry needs only `path: /absolute/directory`. `name` overrides the generated job name; `alias` sets its top-level name in a restore. Retention groups restore points by `host` and job name, so keep those values stable. Use `retention_days` or `keep_forever` for per-folder history. Older grouped jobs still interpret `retention_days: 0` as unlimited history.

An empty `include` selects the whole source. Patterns are source-relative; `exclude` takes precedence. Examples are `"**/@eaDir"` and `"**/#recycle"`. `protected_paths` adds absolute exclusions to every job. Sovrel also excludes its configuration, secrets and cache. For a mounted source whose metadata can hide changes, use `cautious: true` and put the configured `marker` file inside the mount so an empty mount point is detected.

Rolling verification distributes the remaining data across the scheduled visits within `verify_days`, which defaults to 30. With weekly checks, the first cycle can use days 0, 7, 14, 21 and 28. A missed visit increases the share checked at the next run. The agent needs at least one successful visit within the interval to meet the deadline. After a rollback, older versions can recheck packs if the verification progress was too large for the original format. The history of committed snapshots is preserved. On S3, quick verification lists the current repository objects and reuses authenticated metadata only when the listing matches the cached ETag, size and modification time. The cache re-fetches metadata after at most seven days on the next quick check. Providers that omit revision metadata use direct reads. `verify --full` always downloads metadata and packs to check their contents.

## Additional agent controls

These options are opt-in. The agent reads changes between tasks. Keep a scheduled backup enabled for extra runs triggered by events.

```sh
sovrel agent schedule --pause 4h
sovrel agent schedule --pause 0
sovrel agent schedule --on-reconnect --watch-changes --adaptive --limit-mib 20
sovrel agent schedule --on-reconnect=false --watch-changes=false --adaptive=false --limit-mib 0
sovrel agent status
```

| YAML field | Behavior |
| --- | --- |
| `pause_until` | RFC 3339 timestamp. Defers scheduled backup, verification and cleanup. Manual actions remain available. |
| `backup_on_reconnect` | Watch for a missing local repository header to reappear. The agent checks about every ten seconds while idle. It authenticates the repository before backup. |
| `watch_changes` | Use filesystem notifications to trigger an extra scan of affected jobs when the scope is reliable. Changes are grouped for a minute and extra runs are spaced at least 15 minutes apart. The agent can watch up to 4,096 directories, subject to OS limits. |
| `adaptive_workers` | Reduce default concurrency when on battery or under load. Explicit worker counts take precedence. For S3 backups, adjust concurrency using substantial transfers and slow down after transient errors. See [SQL progress and transfer control](#monitor-and-coordinate-sql-exports). |
| `transfer_mib_per_second` | Average combined transfer target for backup and restore, from 1 to 10,000 MiB/s. Zero disables pacing. Individual object transfers can burst above the target. |

A change in a watched folder can trigger an extra backup of the corresponding file jobs when the last complete point is less than a day old. Each selected job includes all its roots and checks all its files. The extra run keeps the planned whole-plan deadline and does not advance the full-plan recovery timestamp. Pending work after a restart, unknown paths, an overflow, a failed or partial run, a reconnect, active delegated folders or a due scheduled backup call for a whole-plan scan. Whole-plan scans include database jobs. Keep SQL in a separate plan if it must run on a different schedule.

Change notifications are best effort and may require folder permissions. They never qualify a file for reuse. Every scheduled scan still checks sources. If monitoring is incomplete, a warning is recorded and scheduled scans continue. The agent remembers a pending scan after it observes a change. Individual file events are local and cannot be replayed after an agent restart.

## Unusual changes

For jobs above 262,144 files Sovrel stores the local change baseline in authenticated pages. With v0.5.0 a sparse edit can update one page with a bounded set of replacement rows. Each page has at most one patch. Dense changes and page resizes replace the affected pages. Sovrel authenticates every page and patch, then commits the baseline and its authenticated header in one local transaction after the restore point is published. Older single-record and paged baselines remain readable.

**Downgrades.** The repository format is unchanged. Earlier agents can restore backups created by v0.5.0. When a downgraded agent such as v0.4.16 backs up a job using the same updated local cache, it can report an unavailable change baseline and pause cleanup. A complete backup rebuilds the baseline in the older format. Check the warning and review the changes before resuming cleanup.

A complete file backup establishes a local baseline per host and job. With at least 100 files in the baseline, cleanup pauses if 30% disappear, 60% change content, or at least 10% disappear while a single extension grows by at least 10% of the previous count. The backup continues. The authenticated snapshot records the warning. A partial backup never replaces the complete baseline. Loss of the cache removes the comparison baseline. The next complete backup builds a new one.

```sh
sovrel prune --dry-run
sovrel retention pin KNOWN_GOOD_SNAPSHOT_ID
sovrel retention acknowledge REVIEWED_SNAPSHOT_ID
sovrel prune --dry-run
```

Review the original files and compare points before acknowledging. Each alert blocks cleanup for the affected host until reviewed. Acknowledgment records a decision in the plan configuration and deletes nothing. The next scheduled cleanup may resume after all alerts are reviewed. Keep an independent offline or immutable copy. This heuristic can miss gradual or small changes, and earlier clients do not enforce it.

## Retention and compression

```sh
sovrel --plan photos retention set --daily 7 --weekly 4 --monthly 12
sovrel --plan photos prune --dry-run
sovrel --plan photos retention pin FULL_ID
sovrel --plan photos prune --apply
```

The example keeps one restore point for each eligible UTC day, Monday-based week and calendar month with backups. The counts include the current period. The most recent complete snapshot wins each period when available, and one point can cover multiple periods. Sovrel also keeps the newest snapshot, the newest complete snapshot and pinned points. Snapshots dated in the future are kept separately so a clock correction cannot displace either of the two safety points. Sources with unlimited retention, historical jobs with age-based rules, and snapshots from other hosts retain their existing handling. Use `retention unpin FULL_ID` to return a pinned snapshot to the policy. Run `retention set --age-days 30` to return to age-based retention with a 30-day plan default. Explicit source age limits then apply again. The desktop controls are under **Edit plan → Maintenance**. Preview the policy before enabling scheduled cleanup.

Set compression for subsequent backups using `sovrel config compression auto|balanced|off` or the plan editor.

| Profile | Behavior |
| --- | --- |
| `auto` (Fast, default) | Use the fastest Zstandard preset and keep the smaller representation for each chunk. |
| `balanced` | Use the standard Zstandard preset and keep the smaller representation for each chunk. |
| `off` | Store new data chunks and snapshot manifests without compression. |

Switching profiles preserves deduplication and the ability to read existing snapshots. Test the encoding trade-off on deterministic sample data with `go test ./internal/engine -run '^$' -bench BenchmarkCompressionProfiles`.

## Guided local recovery

Run `sovrel rescue` from an interactive terminal on a trusted computer. You need a disconnected local copy and its original phrase or kit. The assistant opens the repository read-only and skips the lock. Stop all writers on this copy before proceeding. No installed plan, local vault, YAML file or administrator account is required if the account can read the repository and write to the destination.

```sh
sovrel rescue
# Or supply only the paths
sovrel rescue --from "/mnt/offline/My backups" --to "/mnt/output/recovered"
```

1. Choose the original local destination. The assistant recognizes the exact repository and standard folders under `sovrel`. If several are present, enter the folder number. For custom layouts, choose the folder containing `repo/recovery-v1`.
2. Enter the phrase at the hidden prompt or choose `kit` and provide a trusted folder containing `private.json` and `fingerprint.txt`. If phrase recovery was never enabled, the assistant asks for the kit. Use a protected local copy of the kit with restrictive permissions.
3. Review the computer, job and date in **UTC**. Enter the number on the current page. Use `n` and `p` for other pages or `q` to cancel. A partial point cannot recover omitted entries. Investigate change alerts before choosing a point.
4. Choose a **new folder** outside the repository. Its parent must already exist. Check the full point ID and output path, then answer `y`. Pressing Enter cancels. The assistant restores a whole point and verifies the objects it reads. Check the recovered files before using them.

The assistant leaves existing folders untouched. To resume an interrupted restore, use the same point ID, selection and destination with the regular restore command. See [offline read-only recovery](system-recovery.md#recover-from-a-disconnected-local-repository) for the corresponding flags. For S3, SMB, scripted operations or a partial selection, use the CLI options below.

## Recover from another machine

For a phrase-based repository, copy only the original destination settings to the recovery machine. The CLI accepts a minimal configuration containing the original `repository` block, an absolute `cache_dir`, and a separate `host`. Put the original phrase in a private file (`0600` or `0400`) and use `--phrase-file`; do not pass it on the command line. Without an explicit `encryption` field, offline recovery takes the cipher from the authenticated repository. An explicit cipher must match.

```sh
sovrel --config recovery.yaml --phrase-file /private/path/phrase snapshots
sovrel --config recovery.yaml --phrase-file /private/path/phrase restore FULL_ID --to /tmp/sovrel-restore
```

The recovery kit remains an alternative. For an older repository not yet enrolled for phrase recovery, copy its original private identity and fingerprint instead:

```sh
sovrel --config recovery.yaml --identity recovery-private.json --fingerprint FINGERPRINT snapshots
sovrel --config recovery.yaml --identity recovery-private.json --fingerprint FINGERPRINT restore FULL_ID --to /tmp/sovrel-restore
```

Compare restored files with known originals. Both recovery methods work without the original computer's local vault or cache. The repository location and access remain necessary. To enable phrase recovery for an existing phrase-based repository while its local vault still exists, run `sovrel recovery enable-phrase` once as the backup account. The next backup also attempts enrollment. Until it succeeds, the kit is required for offline recovery. Desktop **Open backup…** can also recover from read-only connections. See [restore compatibility](repositories.md#backup-and-restore-compatibility).

## Existing installations and local secrets

Test an existing repository as the usual backup account with `sovrel --config /path/to/config.yaml snapshots`. Preserve its keys, prefix, host name and mount markers. The repository format remains readable. `sovrel config simplify` converts grouped legacy `roots` to individual paths while preserving earlier snapshot IDs and their retention rules. The first `backup files --path DIR` or `backup files --all` can also migrate that configuration.

Run `sovrel secret convert` as an authorized backup administrator to convert a 32-byte local secret into a passphrase. Enter a unique phrase of at least 24 characters twice. The command keeps the repository key, fingerprint and snapshots, verifies the destination, then updates the vault, secret and `secret_mode`, and enrolls offline phrase recovery. If interrupted, rerun it with the same phrase. Leave the old secret file and its mode in place until the command succeeds.

### Initialize a repository without the assistant

Generate the offline identity in a private directory on a trusted device with `sovrel keygen --private recovery-private.json --public recovery-public.json`. Place only the public key at the configured `recovery_public_key` path. Set `local_vault`, `secret_file` and an absolute `cache_dir` outside the source trees. For file mode, create exactly 32 random bytes, for example `(umask 077; set -C; head -c 32 /dev/urandom > /path/to/secret)`. For phrase mode, use a private file containing the phrase and set `secret_mode: phrase`. Give only the backup account access to the secret using `0600` or `0400`. Run `sovrel init` as that account, then record the printed fingerprint with the offline private identity.

### Console pairing

Use `sovrel agent pair` for all five controls and plan scheduling, or `sovrel agent pair --monitor` for monitoring alone. These defaults apply only to new connections from v0.4.3 onward. Versions through v0.4.2 default to monitoring. Paste the complete invitation at the hidden prompt and confirm the matching code. Run `sovrel agent connection --test` to check authentication and `sovrel agent permissions` to review access. [Pairing, optional management and revocation](agent-console.md).

Use `sovrel agent control` on a paired device to see the current grants and local job numbers. Use `sovrel agent control all on` or `sovrel agent control all off` to change the five controls without changing the pairing mode. For example, `sovrel agent control immediate on` allows signed backup requests for paired plans. Use `sovrel agent control immediate off` to withdraw that grant. [Review all controls](agent-console.md#local-controls) before enabling access.

### Agent startup

On new installations the agent starts immediately and at machine boot. It waits for a configured plan. A scheduled plan runs when due, even with the desktop window closed. Starting the graphical interface at sign-in is a separate preference. An encrypted home directory or a network source must be available before the agent can read it.

| Installation | Boot registration | Account |
| --- | --- | --- |
| Windows | `SovrelAgent` task, triggered at boot, including on battery | LocalSystem |
| macOS | `com.sovrel.system-agent` and `com.sovrel.agent` in LaunchDaemons | root for system plans, desktop owner for personal plans |
| Linux with systemd | `sovrel-daemon.service` | root by default, or the existing service account |
| Linux desktop with the installed service template | `sovrel-personal@UID.service` | numeric UID of the plan owner |
| Synology DSM with systemd | `sovrel-dsm.service` | root |

Run `sovrel agent status` for the relevant profile. Check the next backup time after adding a plan. Use `agent schedule --backup off` to pause a plan. For an installed system agent, `agent disable` preserves the choice across reinstallations and `agent enable` resumes it. On Debian, `sudo sovrel agent enable --user sovrel` restricts access to the dedicated account. Windows legacy profiles still require administrator review, a restart and explicit activation after migration.

On Linux, approve service registration when enabling the first personal schedule. Check `systemctl status "sovrel-personal@$(id -u).service"`. Existing session services retain their previous behavior to avoid duplicate jobs. To switch, install the new package, wait for active jobs to finish, then stop and start the personal agent from the app. A standalone binary without the service template uses the session service. On DSM without systemd, follow the Task Scheduler instructions above.

### Windows agent stuck in the task queue

A `Queued` task is waiting for Windows Task Scheduler. The last run result refers to the previous execution. The native installer replaces a stalled Sovrel registration. On an older build, an elevated PowerShell session can re-register the task while keeping the backup plans and repositories.

```powershell
$task = Get-ScheduledTask -TaskName SovrelAgent -ErrorAction SilentlyContinue
if ($task.State -eq 'Queued') {
    Stop-ScheduledTask -TaskName SovrelAgent -ErrorAction SilentlyContinue
    Unregister-ScheduledTask -TaskName SovrelAgent -Confirm:$false
}
$sovrel = Join-Path $env:ProgramFiles 'Sovrel\sovrel.exe'
& $sovrel agent enable
& $sovrel agent status
```

With a configured plan, `daemon=running` confirms that the agent started.

## Updating from a Linux terminal

Run `sudo sovrel update --check` to check for a release, then `sudo sovrel update` to install it. The command waits for verification and installation and reports the result in the terminal. Use `--yes` to skip confirmation. Run `sudo sovrel update --rollback` to restore the previous version.

The Debian installer includes `sovrel-gui` even on servers without a graphical session. The terminal updater keeps both executables in sync without prompting you to close a window. An open window picks up the new version on its next launch. CLI-only installations and DSM continue updating just the CLI.

### Moving from a console pilot

The v0.4.1 updater and later recognize an installed build such as `0.4.0-console.92606d333243`. On the Stable channel, the next scheduled check can install v0.4.0 or a newer stable release. A lower version is never selected. The updater keeps your channel and respects disabled automatic updates. Console builds are never offered for download.

An older updater that reports `unsupported version` fails before contacting GitHub. It cannot update itself. Wait for active work to finish, then run the [official installer](https://github.com/crdffrance/Sovrel/releases/latest) in place once. Preserve the existing profile, vault and pairing. Do not uninstall or initialize another repository. Check `sovrel version`, `sovrel update --check` and, on paired devices, `sovrel agent connection --test`.

## Automatic updates

From v0.4.2, a paired system agent can optionally accept [updates from Sovrel Console](agent-console.md#agent-updates). Use `sovrel agent control updates on` to grant permission locally or `sovrel agent control updates off` to withdraw it.

The full native installers register an operating-system update task on Windows, macOS and systemd Linux when the installation paths meet the platform's privilege checks. The installer selects Stable the first time it creates a machine update policy, including when upgrading an existing installation. Once set, that policy is kept on in-place upgrades. Install the full package once when moving from a build that only updated the executables. Use the desktop settings or an elevated terminal to change the machine policy. On macOS, the root updater uses the protected CLI and bundle under `/Library/Application Support/Sovrel-System`; the app in `/Applications` is only a presentation link.

```text
sovrel update --automatic-policy=stable
sovrel update --automatic-policy=preview
sovrel update --automatic-policy=off
```

With the new full installers, the system updater checks at startup and roughly every four hours on Linux with systemd, Windows and macOS. Busy machines skip the check and try at the next trigger. Installing an executable alone keeps the existing system schedule. The full installer also registers the Linux `sovrel-update-request.path` unit for signed console requests.

The updater retries interrupted reads and temporary HTTP errors up to three times per resource. It restarts an incomplete archive from zero and verifies it against the signed digest. Long server cooldowns are left for a later check. A failed signature, checksum or certificate check stops the attempt. The updater never retries the executable swap automatically within the same request.

The scheduler runs the installed CLI and verifies the signed release. A desktop rollback requires the previous CLI and GUI to match a protected SHA-256 seal created during the preceding update; older unsealed rollback files are refused. The backup agent and an open desktop app can finish using the already-loaded binaries. An existing desktop window shows the new version on its next launch. Linux personal plans remain under the user's systemd session. macOS runs separate system and personal agents. Each needs access to its own sources.

## Uninstall

With the v0.2.0 uninstaller, `--keep-data` retains the automatic update policy beside the protected system binaries. On Windows the uninstaller temporarily names the preference `sovrel.saved-update-policy`. Reinstalling restores the policy, including an explicit opt-out. A full uninstall removes that preference. Older uninstallers can lose it, so check the setting after upgrading.

- **Windows.** Uninstall from Settings or run `sovrel uninstall` in an elevated PowerShell terminal. Use `--keep-data` to preserve local state. Purging an older desktop-writable profile requires `agent secure` and a Windows restart first; the uninstaller refuses linked directories and unsafe permissions rather than deleting outside Sovrel's folders.
- **macOS.** From the desktop account that owns CRDF Sovrel's files, run `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' uninstall`. The optional `--keep-data` flag preserves local state.
- **Debian.** Run `sudo sovrel uninstall`. This stops the daemon and timers and removes standard paths under `/etc/sovrel`, `/var/lib/sovrel` and `/root/sovrel-recovery-kit`. It also removes the invoking desktop account's managed personal data. Other users can run `sovrel-gui --remove-personal-data` from their own accounts before removing the application. Use `--keep-data` to retain local state and the automatic update policy, including an explicit opt-out, across reinstalls.
- **DSM.** Remove the boot-up, backup and update tasks you registered first. Run `/volume1/sovrel-admin/bin/sovrel uninstall`. This removes the administration directory and the standard local repository at `/volume1/sovrel-repository`. Use `--keep-data` to retain local state.

Store a copy of the offline kit elsewhere before uninstalling if you need to restore later. Remote S3 and SMB repositories remain available. When starting fresh, use an empty repository directory or S3 prefix.

## PostgreSQL and table selection

See [new database commands and recovery checks](automation-and-recovery.md#databases) for PostgreSQL, local discovery and backing up a single table. See [automation and recovery](automation-and-recovery.md) for portable schedules, emergency cleanup holds, notifications, file recovery without overwrites, cross-plan search and the local audit log.

## MariaDB and MySQL databases

### Back up a local database

Starting with **v0.1.52**, `sovrel database add` saves `best-effort` for a new job that uses a local Unix socket. It can export InnoDB, MyISAM and MEMORY together without requesting a global read lock. **Concurrent writes can leave MyISAM and MEMORY data from different instants.** Choose a different mode below if that trade-off is unacceptable.

Install `mariadb` and `mariadb-dump` or `mysql` and `mysqldump` in the backup account's `PATH`. Run these commands as the account that runs the agent. The database must accept that account through `unix_socket` (MariaDB) or `auth_socket` (MySQL). For MariaDB, check the identity first.

For a root agent on Linux or macOS, the SQL client and dump binary must resolve to an administrator-owned executable in a path that other accounts cannot modify. A user-writable Homebrew prefix is refused; install the clients in a protected path before configuring a root SQL plan.

```sh
mariadb --no-defaults --protocol=socket -e 'SELECT CURRENT_USER()'
sovrel database list
```

If the job is new, add it once. Here `application` is the database name and `application-db` is the Sovrel job name. For MySQL, replace `--engine mariadb` with `--engine mysql`.

```sh
sovrel database add --engine mariadb --database application application-db
sovrel backup application-db
sovrel snapshots
```

Look for `Snapshot saved` and the job name in the snapshot list. A completed export alone does not confirm that Sovrel stored the backup. The log shows each table, export duration and repository upload time. A warning about different instants is expected in `best-effort` mode.

The agent uses the saved settings for scheduled runs. `sovrel backup --all` includes SQL jobs, while `sovrel backup files --all` only backs up directories. See [the Debian YAML example](../examples/debian.yaml) and [agent scheduling](#schedule-and-monitor).

### Monitor and coordinate SQL exports

Since 0.2.2, a live database backup can show a line like this.

```text
[==>       ] SQL 21% 16.9 GiB 17.0 MiB/s ETA ~1h2m | S3 41.6 MiB (4.2 MiB/s) | "items" ~1.2 GiB 1m12s
```

* **SQL** measures bytes from the dump client over elapsed export time. The percentage and ETA use the previous successful dump size. They are estimates for this phase only. They are unavailable on a first run or when the size estimate is exhausted.
* **Processing** tracks the repository reader if it is still processing the encrypted stage after export. The final upload, verification and commit may take additional time. Wait for `Snapshot saved`.
* **S3** shows successful write bytes divided by time with one or more writes in flight. Parallel writes share one clock. Other destinations and replicated jobs use the label `upload`. A dash means no rate is available yet. Deduplication and compression can greatly reduce the volume sent.
* MySQL and MariaDB announce each table. The log shows elapsed time and approximate bytes between announcements. Client buffering can move some bytes across boundaries. Sovrel never counts rows or scans the source tables to predict this figure.

During a live SQL export, the terminal alternates the table and transfer view with a second view every four seconds. Logs record both together. The desktop reports these counters for manual and scheduled jobs.

* **Reused** counts source data already available through deduplication. A healthy backup may send no new content to S3.
* **Compression saved** counts bytes saved by compressing new content in confirmed packs.
* **Queued** counts exported bytes still awaiting processing plus unique source bytes in packs awaiting upload or confirmation. These are uncompressed sizes. An upload can finish while its verification is still pending.
* **Staged** in the terminal shows the actual size written to the encrypted temporary file, including its record headers.

For direct S3 transfers with at least four available workers and no configured bandwidth cap, Sovrel can stagger large pack uploads to overlap them with mandatory verification reads. Each additional upload can wait up to two seconds for a write slot before reverting to the normal concurrency limit. This scheduling leaves the VPN settings, encryption, retention checks and repository format unchanged. See the [link measurements](benchmarks/s3-duplex.md).

S3 backups that include SQL jobs or use `adaptive_workers` start with at most two concurrent requests. Stable uploads of at least 256 KiB and sustained demand for similarly sized index downloads permit growth up to the worker limit. Fixed S3 pools start at the configured ceiling and can also slow down and recover. Index latency is compared with earlier requests in the same size range. Three consecutive slow samples in one direction or a temporary network failure halve the window. Growth pauses for 15 seconds after a reduction. The configured transfer cap still applies. Use `--workers 1` to force serial transfers.

Manual and scheduled exports sharing a cache directory coordinate through `sql-export.lock`. The usual repository lock still applies first. To serialize **different plans or external tools** on one host, set the same top-level option in each config. On Linux, have the external exporter take an exclusive `flock` on this same local file for the duration of its export.

```yaml
sql_export_lock: /run/backup-queue/dump.lock
```

Provision this regular file before starting jobs, including at boot for volatile storage. Use a protected directory and a file readable by each exporter, for example root-owned mode 0640 with an appropriate group. Never replace the file while in use. Remove any wrapper that would acquire the same lock again inside the client. A missing or unsafe configured file stops the export. Install the new version on every reader of the config before adding this option.

Sovrel waits before the SQL engine check and reports the wait every minute. Ctrl+C cancels the wait. The queue is a local file lock. It does not change SQL consistency or issue SQL lock statements. Completed staged exports can resume without taking the queue again. A slow upload does not hold the queue after the encrypted capture is complete.

For a **dedicated** MySQL or MariaDB instance with a coordinated baseline, see [incremental binary log archives](automation-and-recovery.md#recover-mysql-or-mariadb-to-an-event-cutoff). Subsequent runs reuse unchanged baseline data and validated closed logs. Each snapshot can restore independently. A logical dump without matching coordinates cannot serve as that baseline. Binary logs can contain other databases, and the active log is excluded. On a shared instance, keep the per-database logical export unless you have an isolated recovery design. Sovrel does not enable binary logging or rotate the server logs.

### Existing jobs and upgrades

Upgrading does not change existing jobs. If a local socket job stops with `non-InnoDB tables (MYISAM, MEMORY)`, it is still using `transaction`. To allow mixed engines without a global read lock, change the existing job once. Replace `application-db` with its name from `sovrel database list`.

```sh
sovrel database set --consistency best-effort application-db
sovrel backup application-db
```

To restore the strict InnoDB check, run `sovrel database set --consistency transaction application-db`. Both commands update the selected configuration for subsequent runs. Do not start a second backup while the agent is already working. Check `sovrel agent status` for a scheduled retry.

### Choose a consistency mode

| Mode | When Sovrel uses it | What happens during export |
| --- | --- | --- |
| `best-effort` | New CLI jobs using the local Unix socket, or an explicit selection on a socket job | `--single-transaction --skip-lock-tables` gives InnoDB a transaction snapshot. MyISAM and MEMORY are read as the export proceeds. Sovrel records the mode in snapshot metadata. |
| `transaction` | Jobs added with `--defaults-file`, desktop jobs with credentials, and YAML jobs that omit `consistency` | Streams an InnoDB export and rejects non-InnoDB base tables before dumping. Export and upload can overlap. |
| `locked` | Explicit selection only | Blocks writes **across the entire database instance** during the export of InnoDB, MyISAM and MEMORY. Use a dedicated replica or a maintenance window. |

Pass `--consistency MODE` before the job name when adding or updating a job. In YAML, set `consistency` under the job's `database` mapping. Locked exports require permission to take the global read lock, typically the global `RELOAD` privilege. The five-minute timeout covers lock acquisition and export. Change it with `--lock-timeout 10m` or `lock_timeout: 10m` in YAML.

### Passwords and remote databases

For Windows, a remote server, a nonstandard socket or a password login, use a private client file. Supply its absolute path with `--defaults-file`. This also applies when that file points to localhost. `best-effort` requires local socket authentication without a client file.

```ini
[client]
host=127.0.0.1
user=sovrel_backup
password=REPLACE_ME
```

On Unix, the backup account should own the file with mode `0600` or `0400`. Grant access to the required tables, views, routines, triggers and events. Run backups outside schema migrations. SQL output uses the same deduplication and repository encryption settings as file backups.

### Staging and resuming SQL exports

Both `best-effort` and `locked` use a private, compressed and encrypted staging file under `cache_dir`. Allow enough space for the uncompressed dump and record overhead. With at least two workers, best-effort jobs on Linux and macOS can upload while the client is exporting. Windows, single-worker jobs and locked exports complete staging first.

Best-effort exports can compress up to four 1 MiB blocks in parallel within the configured worker limit. Sovrel samples CPU load, power and memory every 15 seconds and adjusts the next batch. It writes each authenticated record in order with a single write. Existing completed exports stay resumable. Compression of temporary blocks is independent of the repository compression profile.

A failed export leaves previous snapshots available. Other table engines require a consistent external dump.

If a locked or best-effort SQL backup reports that the export is staged after a repository error, run `sovrel backup application-db --resume-sql` with the same plan configuration and cache. This transfers the completed export without opening another SQL connection. The restore point keeps the original capture time, which the CLI displays when resuming. After successful publication, Sovrel takes the export out of the resume queue before deleting its encrypted temporary file. If retirement fails, the agent reports an error with the saved snapshot ID. If only deletion fails, the next export retries cleanup before capturing fresh data. The agent automatically retries a pending completed export on the next scheduled backup. A manual backup without the resume flag starts a fresh export. Resuming requires a complete, authenticated local export.

### Test a SQL restore

Choose the SQL job's snapshot ID from `sovrel snapshots`. Use a new private destination. Sovrel writes a plain SQL file named after the **job** and leaves the running database untouched.

```sh
sovrel verify --full
sovrel restore SQL_SNAPSHOT_ID --to /private/path/sql-restore-test
```

On a separate test instance, create an empty `application_test` database. Confirm the test client file points to that instance before importing. A dump can include triggers, routines and scheduled events, so keep the test instance isolated from production.

```sh
mariadb --defaults-file=/private/path/test-instance.cnf --database=application_test < /private/path/sql-restore-test/application-db.sql
```

Use `mysql` for a MySQL test instance. Check row counts, table engines, sample data and stored definitions against known reference values. Repository verification checks stored data. Only an import test exercises the database restore. Protect or remove the extracted SQL file when finished.
