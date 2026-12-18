<p align="center"><img src="packaging/assets/Sovrel.png" width="88" alt="CRDF Sovrel"></p>
<h1 align="center">CRDF Sovrel</h1>
<p align="center">Versioned backups to a local drive, S3, or SMB.<br>Choose what to protect, set a schedule, and restore the version you need.</p>

<p align="center">
<a href="https://github.com/crdffrance/Sovrel/releases/latest"><img alt="Latest stable release" src="https://img.shields.io/github/v/release/crdffrance/Sovrel?label=stable"></a>
<a href="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml"><img alt="CI status" src="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml/badge.svg?branch=main"></a>
<a href="LICENSE"><img alt="Apache 2.0 license" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<p align="center"><a href="#download">Download</a> · <a href="#first-backup-and-restore">Get started</a> · <a href="#desktop-controls">Desktop controls</a> · <a href="#command-line">CLI</a> · <a href="#recovery-and-integrity">Recovery and integrity</a></p>

CRDF Sovrel has a native desktop app for **Windows, macOS and Linux** and a CLI for those systems and **Synology DSM**. Each backup plan has its own sources, destination, schedule and recovery identity. A dedicated backup engine uses incremental, deduplicated storage and verifies new data before publishing a restore point.

![CRDF Sovrel Plans view showing independent backup plans, the next run and integrity controls](docs/screenshots/overview.png)

## Can I restore my files?

| What you want to know | Where to look |
| --- | --- |
| Did every source finish? | In **Plans**, check **Last complete point** and open **Activity** for omissions. A partial point contains only the items Sovrel could read. |
| Will my recovery method work? | In **Plans**, select [Test my restore](docs/desktop.md#test-a-restore). Use your phrase or kit to simulate losing this computer. The local vault checks recovery on this computer. Check free space first. |
| I lost my computer. Where do I start? | Choose **Restore → Open backup…** on the replacement computer. For a disconnected local copy, Sovrel also offers [`sovrel rescue`](docs/cli.md#guided-local-recovery) without a configuration file. |
| Can I recover a single document? | Select a file under **Restore → Explore…**. Choose [Save a copy…](docs/screenshots/save-copy.png), check the date and choose a folder. Rename the copy if needed. Sovrel keeps existing files. Select **Open folder** in the confirmation to find your copy. |
| Can I keep older versions during an incident? | Pause cleanup and investigate any alerts before resuming retention. Keep a second copy with separate access controls. |

## What’s new in 0.4.2

**Update agents from Sovrel Console.** After a one-time local upgrade, administrators can [allow signed update requests](docs/agent-console.md#agent-updates) separately from backup controls. Select one machine, a project or a group of agents. Schedule a start window and wait for confirmation from the first machines before updating the rest.

### Console pilots in 0.4.1

**Console pilots can move to stable.** Starting with this updater, an installed console pilot can accept a signed stable release with the same version number or a later one. Older pilots that report `unsupported version` need a [one-time upgrade](docs/cli.md#moving-from-a-console-pilot).

### Live agent reports in 0.4.0

**Follow agent activity in Sovrel Console.** Paired plans report live progress, skipped files, cache space and restore test results. Administrators can grant separate permissions for signed schedules and immediate backups of selected jobs. Run `sovrel agent control` to review the permissions on this device. [See the controls and shared data](docs/agent-console.md#local-controls).

### Console pairing in 0.2.7

**Optional Sovrel Console pairing.** Run `sovrel agent pair` and paste the invitation into the hidden prompt. In this source tree, new pairings enable scheduling, backup requests, temporary protection, service discovery and signed updates for the selected profile. Use `sovrel agent pair --monitor` for read-only access. Existing pairings retain their permissions. To verify the connection, run `sovrel agent connection --test`. [Review what the agent shares and how to delegate management](docs/agent-console.md).

### Automatic startup in 0.2.6

**Automatic backups at boot.** The installed agent starts with the machine, even when the desktop window is closed. New Linux desktop plans can start before sign-in under their owner's account. New DSM installations register a boot service when systemd is available. [Check your setup, including older profiles and manual DSM tasks](docs/cli.md#agent-startup).

### Windows plan setup in 0.2.5

On Windows, **New plan** checks permissions before asking for folders and credentials. If an older profile needs protection, Sovrel offers a separate administrator review. [Check the migration steps](docs/cli.md) before restarting Windows and enabling automatic backups.

### SQL and S3 improvements in 0.2.4

Sovrel adjusts compression to available CPU and memory during local best-effort SQL exports. The terminal and desktop distinguish exported data, reused bytes, compression savings, pending work and uploads. [Read the progress counters](docs/cli.md#monitor-and-coordinate-sql-exports).

On a dedicated MySQL or MariaDB instance with a coordinated baseline, run `sovrel database check-binlogs JOB` to check the recovery chain locally. Use `sovrel backup --binlogs` to process only configured binary log archives. [Prepare and test recovery](docs/automation-and-recovery.md#recover-mysql-or-mariadb-to-an-event-cutoff).

### Retry changing files in 0.2.3

**Files that change during backup.** Sovrel finishes scanning the source folder and then retries files that changed or disappeared during the read. The log shows how many files were recovered. If a file is still changing, Sovrel saves the other files and marks the restore point **Partial**. [Read about retries and omissions](docs/repositories.md#files-that-change-during-backup).

### SQL backups in 0.2.2

**Large SQL backups.** Follow the current table, estimated export time remaining and actual upload throughput in the CLI. Manual and scheduled jobs can [share a queue with other exporters](docs/cli.md#monitor-and-coordinate-sql-exports). Large staged exports overlap decoding and deduplication with bounded memory. The repository and encrypted resume formats stay compatible.

### Linux migration in 0.2.1

**Linux system agents.** If an older installation reports `system agent requires root ownership`, preview the changes with `sudo sovrel agent migrate`. Review the [migration guide](docs/cli.md#migrate-a-linux-system-agent-to-root) before stopping the service. Existing installations keep their current account until an administrator applies the migration.

### Recovery in 0.2.0

**Restore** makes failed recovery checks easier to diagnose. If a drive disappears, the Restore view clears the old selection and explains how to reconnect. If the latest point is incomplete, **Test my restore** tells you to review the omissions. An older complete backup stays available for manual recovery. [See the two warnings](docs/screenshots/README.md#recovery-warnings) or [read the test results](docs/beta-validation.md#beta-6-working-build).

The desktop app offers ten languages in **Settings**. Recovery now distinguishes a missing destination from an unlock failure. You can also use `sovrel rescue` on a disconnected local copy without writing to the repository.

| Before you need a restore | When something goes wrong |
| --- | --- |
| Estimate the selection, review the backup calendar and [watch important files](docs/automation-and-recovery.md#automation). | [Find an older version or move to a new computer](docs/desktop.md#plan-status-and-recovery). |
| Run a recovery drill with the original computer offline. | [Preview repairs from a second copy](docs/cli.md#recovery-without-this-computer) and verify the result. |
| [Save a software inventory, schedule or offline disk image](docs/system-recovery.md). | Use `sovrel rescue` to choose a dated point or [test a recovery image in a VM](docs/system-recovery.md#offline-rescue-media). |

**Upgrading an older Windows installation?** You can test recovery with a readable legacy profile before migrating it. Open **Test my restore → Local vault**. This checks local recovery. To simulate losing the computer, choose your secret phrase or recovery kit instead. [Review the plan before enabling the system agent](docs/cli.md#system-and-personal-plans).

The [validation report](docs/beta-validation.md) distinguishes tested workflows from experimental integrations. **Keep an independent backup** until you have restored your own files and confirmed you can open them.

## Download

Open the **[latest stable release](https://github.com/crdffrance/Sovrel/releases/latest)** and choose the matching asset.

| Platform | Download | What you get |
| --- | --- | --- |
| Windows 11 | `sovrel-v*-setup-windows-amd64.exe` | One installer for the desktop app and CLI. Open CRDF Sovrel from the Start menu. Windows ARM64 runs this x64 installer through emulation. |
| macOS 13+ | `sovrel-v*-setup-macos-universal.pkg` | One installer for Intel and Apple silicon. Open CRDF Sovrel from Applications; its binaries stay in an administrator-owned system directory. |
| Debian / Linux | `sovrel-v*-linux-amd64.tar.gz` or `sovrel-v*-linux-arm64.tar.gz` | CLI, native desktop app and systemd service. Use the [Debian installer](#quick-start-on-debian) for guided setup. |
| Synology DSM | `sovrel-v*-dsm-amd64.tar.gz` or `sovrel-v*-dsm-arm64.tar.gz` | CLI archive and task scripts. Follow the [DSM setup guide](docs/cli.md#install-on-synology-dsm). |

**Local folders and S3-compatible buckets** are supported on all four platforms. **Direct SMB** is available on Windows and macOS.

**Available since v0.1.59.** [Automation and recovery options](docs/automation-and-recovery.md) include PostgreSQL, single-table jobs, MySQL and MariaDB log replay, [remote copies](docs/repositories.md#sftp-webdav-and-cloud-copies), direct recovery from a second copy, emergency cleanup holds, notifications and conflict-safe file recovery. You can also browse a restore point as a read-only volume, lock the desktop window and choose which folders to exclude.

**MariaDB and MySQL.** In v0.1.52, new CLI jobs using a local Unix socket default to `best-effort`. This allows mixed InnoDB, MyISAM and MEMORY backups without a global read lock. Concurrent writes can leave nontransactional tables from different instants. Existing jobs keep their settings. [Set up a job](docs/cli.md#back-up-a-local-database) · [Change an existing job](docs/cli.md#existing-jobs-and-upgrades) · [Test a SQL restore](docs/cli.md#test-a-sql-restore)

The release includes signed SHA-256 checksums and GitHub artifact attestations. The updater verifies the release signature and the downloaded archive. The Windows and macOS installers lack native OS code signatures, so installation can require explicit approval. See [manual download verification](docs/cli.md#verify-a-download).

### Quick start on Debian

Run this in an interactive terminal to download the latest stable version and open first-time setup. The script verifies the downloaded installer, which in turn checks the signed archive digest.

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh && sudo bash install-sovrel.sh
```

Run `sudo sovrel setup` to resume an unfinished setup. On a minimal Debian or Ubuntu desktop, run `sudo ./install.sh --desktop` from the extracted Linux archive. The desktop installer adds graphics libraries, D-Bus and user session support. Sign out and back in if these dependencies were missing. Open CRDF Sovrel from the application menu or run `sovrel-gui` in your desktop session. [Check the Linux desktop agent](docs/desktop.md#linux-desktop-agent).

## First backup and restore

1. Open CRDF Sovrel and choose **Create a backup plan**. Give the plan a recognizable name and add the folders to protect.
2. Choose a destination and click **Test destination**. For S3, have an existing bucket, its region, and its access and secret keys ready. Add an HTTPS endpoint for an S3-compatible provider. For SMB, paste a UNC path such as `\\server\share\folder` or `smb://server/share/folder`. **Find connected shares** lists shares already connected on the computer.
3. Choose **AES-256-GCM**, **XChaCha20-Poly1305**, or **Off (no file encryption)**. For encrypted plans, enter a private phrase of at least 24 characters. That phrase can unlock the backup on another computer. After setup, the app asks whether you want to open and save a separate copy of the recovery kit as another method; the kit remains available locally if you choose **Not now**. With encryption off, the app generates a local key instead of asking for a phrase, so save its recovery kit. Set a schedule or run on demand.
4. Click **Back up now**. Open **Restore**, select the point by date, choose a file and restore it into a new folder. Review the destination and warnings before confirming; restored files are readable there, and a partial restore point cannot contain omitted files. Open the restored copy before relying on the schedule.

Choose **Edit plan → Schedule** to set backup, verification and cleanup intervals for a plan. Valid changes save automatically and **Next backup** refreshes when the schedule is saved. It labels retries after a failed backup. The background agent continues scheduled work with the app window closed. [Schedules, pauses and retries](docs/desktop.md#schedule-a-plan)

### Recover one file

For a file still on disk, the desktop installers add **Restore with CRDF Sovrel…** to Windows Explorer and Finder Services. Windows asks for administrator approval to open protected system plans. See the [upgrade and restore checks](docs/testing.md#installed-windows-desktop). To recover a deleted file, open **Restore → Find across dates**. The search recognizes equivalent spellings of accented letters. Check the plan, date and file path before saving a copy.

For several files, use **Add to restore** on each. Review the paths in the confirmation window. A folder includes its entire contents, even if a filter hides some entries. [How selections and filters work](docs/desktop.md#file-selection-and-filters)

## Desktop controls

Open **Plans → Overview** to review local protection history, diagnose access and test recovery using just your phrase or kit. **Restore → Explore…** compares points, shows file versions and previews small files. [Desktop walkthrough](docs/desktop.md#protection-history)

Unusual changes can suspend cleanup while backups continue. [Review the affected point](docs/cli.md#unusual-changes) before allowing expiration again. Upgrade every client sharing a repository before creating [paged snapshots](docs/repositories.md).


| Where | What you can do |
| --- | --- |
| **Plans** | Run a backup, compare the latest restore point with the last complete point, check the next run and inspect **Integrity**. A partial point remains available but does not count as a complete backup. Set a freshness warning under **Edit plan → Schedule**. Use **Quick verification** or **Full verification**, or select a running plan to see its scheduled backup's progress and rate. Right-click a plan and choose **Remove plan…** to stop its future runs and keep its repository and recovery kit. |
| **Edit plan** | Add or remove folders, configure SQL jobs, set intervals, and test the saved destination. Under **Maintenance**, reconnect an S3 or SMB account after its credentials change; Sovrel checks access and repository identity before saving. Choose retention and compression there too. |
| **Restore** | Filter dated restore points, search one point or use **Find across dates** to locate versions of a file. Select one item, add several files or folders to the restore selection, or restore a whole point into a fresh folder. **Omitted files…** explains what a partial backup left out. |
| **Activity** | Review manual and scheduled operations. **Copy logs** copies the retained operation history and session log as plain text. A running backup or restore shows its phase, progress, rate and estimated time remaining when enough data is available. |
| **About** | Open **About** beside **Settings** for the installed version and the CRDF website. |
| **Settings → Desktop** | Start CRDF Sovrel at sign-in. On macOS, **Show CRDF Sovrel in the Dock** adds a Dock icon alongside the menu-bar icon. |
| **Settings → Notifications** | Choose alerts for backup, restore or maintenance failures, successful backups and new versions. Use **Send test notification** to check delivery. |
| **Settings → Updates** | New native installations enable signed Stable updates by default. Windows, macOS and systemd Linux check at startup and daily, including when the desktop app is closed. Choose a channel, disable automatic installation or restore the previous version here. Changes to the system update policy require administrator approval. |

### Backup status in the system tray

| No backup running | Backup in progress | Needs attention |
| --- | --- | --- |
| <img src="packaging/assets/Sovrel.png" width="48" alt="CRDF Sovrel tray icon while idle"> | <img src="docs/screenshots/tray-backup.png" width="48" alt="CRDF Sovrel tray icon with the rotating backup badge"> | <img src="docs/screenshots/tray-attention.png" width="48" alt="CRDF Sovrel tray icon with an attention badge"> |

Hover over the CRDF Sovrel icon or open its menu to see the current status. During a backup, the badge rotates and **Back up now** becomes **Cancel backup**. The attention badge points to a problem still visible in **Activity**. [Tray status and cancellation](docs/desktop.md#use-the-tray-or-menu-bar)

The tray status covers the desktop app and its agent. Commands launched directly in a terminal report their status there.

On Linux without a working tray icon, closing the window during a backup or restore brings it back so you can follow progress. Minimize it to keep working. [See a Linux restore in progress](docs/screenshots/restore-linux.png).

### Screenshots

| Backup progress | Restore by date |
| --- | --- |
| ![Active backup with progress, throughput and estimated time](docs/screenshots/backup-progress.png) | ![Dated restore points and a searchable file tree](docs/screenshots/restore.png) |

| Backup calendar | Detailed plan |
| --- | --- |
| ![Daily restore points, partial backups, failures and alerts](docs/screenshots/calendar.png) | ![Plan with encryption, compression and retention details](docs/screenshots/advanced.png) |

The screenshots are rendered from the desktop interface using sample data. [See the setup, settings, schedule and dark-mode gallery](docs/screenshots/README.md).


New plans default to daily backups. New Linux and macOS installations start a protected system agent as `root`. Windows uses `LocalSystem`. New Synology DSM installations use a root boot service when systemd is available. Otherwise, use DSM Task Scheduler. **On macOS, plans created in the desktop app run under the signed-in desktop account.** Use `sudo sovrel setup` on Linux or `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' setup` on macOS to create a separate system plan. Personal plans keep their own credentials, permissions and recovery kits. macOS protected folders may require Full Disk Access for the protected Sovrel CLI used by the relevant agent; root alone does not bypass macOS privacy controls. [Check which account runs your backups](docs/cli.md#system-and-personal-plans).

## Command line

The installed CLI uses the platform's default configuration. Use `--config FILE` for a different configuration, or `--plan NAME` to select a named plan. The following example assumes an initialized repository and a source directory the backup account can read. Replace `/srv/photos` and the restore destination with paths appropriate for your machine.

```sh
sovrel backup files --path /srv/photos --name photos
sovrel list files
sovrel restore list
sovrel restore files --name photos --path /tmp/sovrel-restore --latest
```

`backup files --path DIR` saves the directory in the plan and backs up that directory immediately. Add `--configure` to save it for later, or `--dry-run` to preview without changing the plan. `backup files --all` runs all configured folders. `backup --all` includes database jobs. For servers, run commands as the configured backup account. See [scheduling, permissions and CLI examples](docs/cli.md#day-to-day-commands).

## Recovery and integrity

- **Restore on a new computer.** In **Restore**, choose **Open backup…**. Select the original local destination and leave the prefix empty to find standard backup folders. If several appear, choose the one you need. Test the destination, then enter the phrase used when creating the backup. You can choose the recovery kit instead. The app authenticates the repository before showing its restore points and does not keep the entered phrase in the open restore session. Older phrase-based repositories need one enrollment with `sovrel recovery enable-phrase` on the original machine; until then, use their kit. The desktop recovery session uses read-only repository access. Use [CLI recovery](docs/cli.md#recover-from-another-machine) for a headless machine.
- **Resume an interrupted transfer.** Backup and restore retry temporary S3 and SMB failures. To resume an interrupted restore later, select the same restore point, paths and folder. You can also [resume after the app stops unexpectedly](docs/cli.md#interrupted-transfers-and-restore-tests). It checks the destination, reuses verified chunks and keeps the original point even if a newer backup exists.
- **Test recovery automatically.** Under **Edit plan → Schedule → Integrity and retention schedules**, keep the small daily rotating sample or opt into a full temporary restore during each scheduled verification. SQL import testing also needs a local Docker engine. [Space requirements and setup](docs/cli.md#full-restore-drills).
- **Monitor protection.** The agent tracks complete and partial backups separately. The desktop can warn about a missing first backup, an overdue complete backup or a stopped agent. Each supervisor runs one scheduled operation at a time across its plans.
- **Capture open Windows files.** Choose native VSS for local drives with live fallback or require VSS. Direct reads remain the default. See [platform limits and extended metadata](docs/repositories.md).
- **Protect a second copy.** An S3 replica can require confirmed Object Lock retention for new object versions. [Replica setup and limits](docs/repositories.md#append-only-replica).
- **Upgrade all readers first.** Large backups use paged manifests. The new reader opens earlier snapshots. Older releases cannot read paged snapshots.
- **Check stored data.** Quick verification checks metadata and backup data due for its rolling check. On S3, unchanged metadata can be reused between quick checks. Full verification rereads and authenticates all stored backup data and metadata. The CLI equivalents are `sovrel verify` and `sovrel verify --full`. Verification and retention are separate from an ordinary backup.
- **Keep daily, weekly and monthly restore points.** Choose a retention policy in **Edit plan → Maintenance**. **Retention preview** shows the points that would be kept or expired. Use the CLI to pin an important snapshot. Existing plans keep their age-based policy until changed. [Retention and compression settings](docs/cli.md#retention-and-compression).
- **Review partial backups.** A locked or unreadable file can be omitted while the rest of the backup is saved. The snapshot is marked **Partial** and records omitted paths. Retention keeps the last complete point until a newer complete one exists. On Windows, **Edit plan → Sources → Files in use** controls whether a persistent source lock stops the run.
- **Keep the format readable.** A repository's cipher is chosen at creation. Use a new empty destination or S3 prefix to change ciphers. Existing encrypted and unencrypted repositories remain readable with their original recovery kit. Phrase recovery adds a second envelope without changing saved snapshots. [Repository format, security and platform limits](docs/repositories.md).

## Update or uninstall

**Upgrading an older Windows installation.** Keep the recovery kit offline. Wait for any running backup to finish. If the installer reports a desktop-writable profile, follow the [Windows migration steps](docs/cli.md#system-and-personal-plans) and restart Windows before re-enabling the agent. Confirm that you can restore both a pre-upgrade file and a newly scheduled version.

On the desktop, use **Settings → Updates**. On a server, use `sovrel update --check` or `sovrel update` with the permissions needed to replace the installed binary. The updater verifies signed checksums and retains the previous installation for rollback. Existing plans and repositories stay in place during an update.

On Windows, uninstall from **Settings → Apps → Installed apps**. On macOS, run `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' uninstall`; on installed Debian systems, run `sudo sovrel uninstall`. Standard uninstall removes local configuration, keys and the standard local repository. Copy the recovery kit off the computer before removing it if you still need to restore remote backups. The CLI's `--keep-data` option preserves local state for a later reinstall. In 0.2.0, a reinstall with retained data also preserves the automatic update policy on Windows, macOS, Debian and DSM. See [installation and removal](docs/cli.md#uninstall) for DSM and platform details.

## Further reading

- [Desktop guide](docs/desktop.md) covers schedules, retry status, log export and tray controls.
- [CLI operations](docs/cli.md) covers installation, YAML, databases, schedules, maintenance and offline recovery.
- [Repository reference](docs/repositories.md) covers encryption, integrity, partial backups, platform limits, replicas and performance.
- [Reproduce the tests](docs/testing.md) covers local, S3, SMB and SQL checks and the screenshot renderer.

CRDF Sovrel is licensed under [Apache-2.0](LICENSE). [CRDF](https://www.crdf.fr/)
