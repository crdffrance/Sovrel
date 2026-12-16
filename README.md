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

## Download

Open the **[latest stable release](https://github.com/crdffrance/Sovrel/releases/latest)** and choose the matching asset.

| Platform | Download | What you get |
| --- | --- | --- |
| Windows 11 | `sovrel-v*-setup-windows-amd64.exe` | One installer for the desktop app and CLI. Open CRDF Sovrel from the Start menu. Windows ARM64 runs this x64 installer through emulation. |
| macOS 13+ | `sovrel-v*-setup-macos-universal.pkg` | One installer for Intel and Apple silicon. Open CRDF Sovrel from Applications; its binaries stay in an administrator-owned system directory. |
| Debian / Linux | `sovrel-v*-linux-amd64.tar.gz` or `sovrel-v*-linux-arm64.tar.gz` | CLI, native desktop app and systemd service. Use the [Debian installer](#quick-start-on-debian) for guided setup. |
| Synology DSM | `sovrel-v*-dsm-amd64.tar.gz` or `sovrel-v*-dsm-arm64.tar.gz` | CLI archive and task scripts. Follow the [DSM setup guide](docs/cli.md#install-on-synology-dsm). |

**Local folders and S3-compatible buckets** are supported on all four platforms. **Direct SMB** is available on Windows and macOS.

**New in v0.1.59.** [Automation and recovery options](docs/automation-and-recovery.md) include PostgreSQL, single-table jobs, MySQL and MariaDB log replay, [remote copies](docs/repositories.md#sftp-webdav-and-cloud-copies), direct recovery from a second copy, emergency cleanup holds, notifications and conflict-safe file recovery. You can also browse a restore point as a read-only volume, lock the desktop window and choose which folders to exclude.

**MariaDB and MySQL.** In v0.1.52, new CLI jobs using a local Unix socket default to `best-effort`. This allows mixed InnoDB, MyISAM and MEMORY backups without a global read lock. Concurrent writes can leave nontransactional tables from different instants. Existing jobs keep their settings. [Set up a job](docs/cli.md#back-up-a-local-database) · [Change an existing job](docs/cli.md#existing-jobs-and-upgrades) · [Test a SQL restore](docs/cli.md#test-a-sql-restore)

The release includes signed SHA-256 checksums and GitHub artifact attestations. The updater verifies the release signature and the downloaded archive. The Windows and macOS installers lack native OS code signatures, so installation can require explicit approval. See [manual download verification](docs/cli.md#verify-a-download).

### Quick start on Debian

Run this in an interactive terminal to download the latest stable version and open first-time setup. The script verifies the downloaded installer, which in turn checks the signed archive digest.

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh && sudo bash install-sovrel.sh
```

Run `sudo sovrel setup` to resume an unfinished setup. On a minimal Debian or Ubuntu desktop, run `sudo ./install.sh --desktop` from the extracted Linux archive to install the GUI libraries. Open CRDF Sovrel from the application menu or run `sovrel-gui` from a graphical session.

## First backup and restore

1. Open CRDF Sovrel and choose **Create a backup plan**. Give the plan a recognizable name and add the folders to protect.
2. Choose a destination and click **Test destination**. For S3, have an existing bucket, its region, and its access and secret keys ready. Add an HTTPS endpoint for an S3-compatible provider. For SMB, paste a UNC path such as `\\server\share\folder` or `smb://server/share/folder`. **Find connected shares** lists shares already connected on the computer.
3. Choose **AES-256-GCM**, **XChaCha20-Poly1305**, or **Off (no file encryption)**. For encrypted plans, enter a private phrase of at least 24 characters. That phrase can unlock the backup on another computer. After setup, the app asks whether you want to open and save a separate copy of the recovery kit as another method; the kit remains available locally if you choose **Not now**. With encryption off, the app generates a local key instead of asking for a phrase, so save its recovery kit. Set a schedule or run on demand.
4. Click **Back up now**. Open **Restore**, select the point by date, choose a file and restore it into a new folder. Review the destination and warnings before confirming; restored files are readable there, and a partial restore point cannot contain omitted files. Open the restored copy before relying on the schedule.

Choose **Edit plan → Schedule** to set backup, verification and cleanup intervals for a plan. Valid changes save automatically and **Next backup** refreshes when the schedule is saved. It labels retries after a failed backup. The background agent continues scheduled work with the app window closed. [Schedules, pauses and retries](docs/desktop.md#schedule-a-plan)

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

### Screenshots

| Backup progress | Restore by date |
| --- | --- |
| ![Active backup with progress, throughput and estimated time](docs/screenshots/backup-progress.png) | ![Dated restore points and a searchable file tree](docs/screenshots/restore.png) |

The screenshots are rendered from the desktop interface using sample data. [See the setup, settings, schedule and dark-mode gallery](docs/screenshots/README.md).


New plans default to daily backups. New Linux and macOS installations start a protected system agent as `root`. Windows uses `LocalSystem`. On Synology DSM, schedule the installed task as `root`. **On macOS, plans created in the desktop app run under the signed-in desktop account, not the root system agent.** Use `sudo sovrel setup` on Linux or `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' setup` on macOS to create a separate system plan. Personal plans keep their own credentials, permissions and recovery kits. macOS protected folders may require Full Disk Access for the protected Sovrel CLI used by the relevant agent; root alone does not bypass macOS privacy controls. [Check which account runs your backups](docs/cli.md#system-and-personal-plans).

When upgrading an older Windows profile, an administrator must review and secure its plans before the new LocalSystem agent can run them. Finish any backup already in progress before migrating, then restart Windows. [Windows migration steps](docs/cli.md#system-and-personal-plans).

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

- **Restore on a new computer.** In **Restore**, choose **Open backup…**. Test the original destination, then enter the phrase used when creating the backup. You can choose the recovery kit instead. The app authenticates the repository before showing its restore points and does not keep the entered phrase in the open restore session. Older phrase-based repositories need one enrollment with `sovrel recovery enable-phrase` on the original machine; until then, use their kit. The desktop recovery session uses read-only repository access. Use [CLI recovery](docs/cli.md#recover-from-another-machine) for a headless machine.
- **Resume an interrupted transfer.** Backup and restore retry temporary S3 and SMB failures. To resume an interrupted restore later, select the same restore point, paths and folder. Sovrel authenticates the recovery state and checks existing contents before continuing.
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

On the desktop, use **Settings → Updates**. On a server, use `sovrel update --check` or `sovrel update` with the permissions needed to replace the installed binary. The updater verifies signed checksums and retains the previous installation for rollback. Existing plans and repositories stay in place during an update.

On Windows, uninstall from **Settings → Apps → Installed apps**. On macOS, run `sudo '/Library/Application Support/Sovrel-System/bin/sovrel' uninstall`; on installed Debian systems, run `sudo sovrel uninstall`. Standard uninstall removes local configuration, keys and the standard local repository. Copy the recovery kit off the computer before removing it if you still need to restore remote backups. The CLI's `--keep-data` option preserves local state for a later reinstall. See [installation and removal](docs/cli.md#uninstall) for DSM and platform details.

## Further reading

- [Desktop guide](docs/desktop.md) covers schedules, retry status, log export and tray controls.
- [CLI operations](docs/cli.md) covers installation, YAML, databases, schedules, maintenance and offline recovery.
- [Repository reference](docs/repositories.md) covers encryption, integrity, partial backups, platform limits, replicas and performance.
- [Reproduce the tests](docs/testing.md) covers local, S3, SMB and SQL checks and the screenshot renderer.

CRDF Sovrel is licensed under [Apache-2.0](LICENSE). [CRDF](https://www.crdf.fr/)
