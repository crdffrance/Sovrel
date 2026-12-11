<p align="center"><img src="packaging/assets/Sovrel.png" width="88" alt="Sovrel"></p>
<h1 align="center">Sovrel</h1>
<p align="center">Versioned backups to a local drive, S3, or SMB.<br>Choose what to protect, set a schedule, and restore the version you need.</p>

<p align="center">
<a href="https://github.com/crdffrance/Sovrel/releases/latest"><img alt="Latest stable release" src="https://img.shields.io/github/v/release/crdffrance/Sovrel?label=stable"></a>
<a href="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml"><img alt="CI status" src="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml/badge.svg?branch=main"></a>
<a href="LICENSE"><img alt="Apache 2.0 license" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<p align="center"><a href="#download">Download</a> · <a href="#first-backup-and-restore">Get started</a> · <a href="#desktop-controls">Desktop controls</a> · <a href="#command-line">CLI</a> · <a href="#recovery-and-integrity">Recovery and integrity</a></p>

Sovrel has a native desktop app for **Windows, macOS and Linux** and a CLI for those systems and **Synology DSM**. Each backup plan has its own sources, destination, schedule and recovery identity. A dedicated backup engine uses incremental, deduplicated storage and verifies new data before publishing a restore point.

![Sovrel Plans view showing independent backup plans, the next run and integrity controls](docs/screenshots/overview.png)

## Download

Open the **[latest stable release](https://github.com/crdffrance/Sovrel/releases/latest)** and choose the matching asset.

| Platform | Download | What you get |
| --- | --- | --- |
| Windows 11 | `sovrel-v*-setup-windows-amd64.exe` | One installer for the desktop app and CLI. On Windows ARM64, use this x64 installer through Windows emulation. |
| macOS 13+ | `sovrel-v*-setup-macos-universal.pkg` | One installer for Intel and Apple silicon. Open Sovrel from Applications. |
| Debian / Linux | `sovrel-v*-linux-amd64.tar.gz` or `sovrel-v*-linux-arm64.tar.gz` | CLI, native desktop app and systemd service. Use the [Debian installer](#quick-start-on-debian) for guided setup. |
| Synology DSM | `sovrel-v*-dsm-amd64.tar.gz` or `sovrel-v*-dsm-arm64.tar.gz` | CLI archive and task scripts. Follow the [DSM setup guide](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#install-on-synology-dsm). |

**Local folders and S3-compatible buckets** are supported on all four platforms. **Direct SMB** is available on Windows and macOS. File plans and MariaDB/MySQL jobs use the same repository engine. See the [database setup guide](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#mariadb-and-mysql-databases) for client and authentication requirements.

The release includes signed SHA-256 checksums and GitHub artifact attestations. The updater verifies the release signature and the downloaded archive. The Windows and macOS installers lack native OS code signatures, so installation can require explicit approval. See [manual download verification](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#verify-a-download).

### Quick start on Debian

Run this in an interactive terminal to download the latest stable version and open first-time setup. The script verifies the downloaded installer, which in turn checks the signed archive digest.

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh && sudo bash install-sovrel.sh
```

Run `sudo sovrel setup` to resume an unfinished setup. On a minimal Debian or Ubuntu desktop, run `sudo ./install.sh --desktop` from the extracted Linux archive to install the GUI libraries. Open Sovrel from the application menu or run `sovrel-gui` from a graphical session.

## First backup and restore

1. Open Sovrel and choose **Create a backup plan**. Give the plan a recognizable name and add the folders to protect.
2. Choose a destination and click **Test destination**. For S3, have an existing bucket, its region, and its access and secret keys ready. Add an HTTPS endpoint for an S3-compatible provider. For SMB, paste a UNC path such as `\\server\share\folder` or `smb://server/share/folder`. **Find connected shares** lists shares already connected on the computer.
3. Choose **AES-256-GCM**, **XChaCha20-Poly1305**, or **Off (no file encryption)**. For encrypted plans, enter a private phrase of at least 24 characters. With encryption off, Sovrel generates the local unlock secret automatically. Set a schedule or run on demand. Save the recovery kit, including `private.json` and `fingerprint.txt`, on a separate device or in a secure location you can reach if the original computer is lost.
4. Click **Back up now**. Open **Restore**, select the point by date, choose a file and restore it into a new folder. Open the restored copy before relying on the schedule.

Enable or change automatic backups in **Edit plan → Schedule**. Each plan can have its own backup, verification and retention intervals. The background agent continues scheduled work with the app window closed. To pause one plan, turn off **Back up this plan automatically** in its schedule. To stop the agent itself, use **Edit plan → Maintenance → Stop background agent…**.

## Desktop controls

| Where | What you can do |
| --- | --- |
| **Plans** | Run a backup, check the last and next runs, and inspect **Integrity**. Use **Quick verification** or **Full verification**, or select a running plan to see its scheduled backup's progress and rate. Right-click a plan and choose **Remove plan…** to stop its future runs and keep its repository and recovery kit. |
| **Edit plan** | Add or remove folders, configure SQL jobs, set intervals, test the saved destination, and choose retention and compression under **Maintenance**. |
| **Restore** | Filter dated restore points and search their file tree. Restore one item or a whole point into a fresh folder. **Omitted files…** explains what a partial backup left out. |
| **Activity** | See recent results and error details. A backup or restore shows its current phase, progress, processing or write rate and an estimated time remaining for the step when enough data is available. |
| **Settings → Desktop** | Start Sovrel at sign-in and open **About Sovrel** for the installed version and CRDF website. On macOS, **Show Sovrel in the Dock** adds a Dock icon alongside the menu-bar icon. |
| **Settings → Notifications** | Choose alerts for backup, restore or maintenance failures, successful backups and new versions. Use **Send test notification** to check delivery. |
| **Settings → Updates** | Check on startup or at a regular interval and choose Stable or Preview. A new version appears in the main window. Enable **Install signed updates automatically** to install when the app and its agent are idle. Sovrel downloads and verifies the update before it reopens. The OS may ask for administrator approval. **Restore previous version** rolls back when a previous copy is available. |

### Backup status in the system tray

| No backup running | Backup in progress |
| --- | --- |
| <img src="packaging/assets/Sovrel.png" width="48" alt="Sovrel tray icon while idle"> | <img src="docs/screenshots/tray-backup.png" width="48" alt="Sovrel tray icon with the rotating backup badge"> |

Hover over the Sovrel icon to see **Sovrel — Backup in progress** or **Sovrel — No backup running**. The tray menu also shows the current status. The badge rotates for backups launched from the desktop app or scheduled by the agent, even when another plan is selected. The normal icon returns when the last one finishes. The badge stays visible without rotating when animations are disabled.

The tray status covers the desktop app and its agent. Commands launched directly in a terminal report their status there.

### Screenshots

| Backup progress | Restore by date |
| --- | --- |
| ![Active backup with progress, throughput and estimated time](docs/screenshots/backup-progress.png) | ![Dated restore points and a searchable file tree](docs/screenshots/restore.png) |

The screenshots are rendered from the desktop interface using sample data. [See the setup, settings, schedule and dark-mode gallery](docs/screenshots/README.md).

## Command line

The installed CLI uses the platform's default configuration. Use `--config FILE` for a different configuration, or `--plan NAME` to select a named plan. The following example assumes an initialized repository and a source directory the backup account can read. Replace `/srv/photos` and the restore destination with paths appropriate for your machine.

```sh
sovrel backup files --path /srv/photos --name photos
sovrel list files
sovrel restore list
sovrel restore files --name photos --path /tmp/sovrel-restore --latest
```

`backup files --path DIR` saves the directory in the plan and backs up that directory immediately. Add `--configure` to save it for later, or `--dry-run` to preview without changing the plan. `backup files --all` runs all configured folders. `backup --all` includes database jobs. For servers, run commands as the configured backup account. See [scheduling, permissions and CLI examples](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#day-to-day-commands).

## Recovery and integrity

- **Restore on a new computer.** In **Restore**, choose **Open backup…**. Test the original destination, then open the recovery kit folder or select the private key and provide the saved fingerprint. Sovrel authenticates the repository before showing its restore points. The desktop recovery session uses read-only repository access. Use [CLI recovery](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#recover-from-another-machine) for a headless machine.
- **Check stored data.** Quick verification checks metadata and backup data due for its rolling check. On S3, unchanged metadata can be reused between quick checks. Full verification rereads and authenticates all stored backup data and metadata. The CLI equivalents are `sovrel verify` and `sovrel verify --full`. Verification and retention are separate from an ordinary backup.
- **Keep daily, weekly and monthly restore points.** Choose a retention policy in **Edit plan → Maintenance**. **Retention preview** shows the points that would be kept or expired. Use the CLI to pin an important snapshot. Existing plans keep their age-based policy until changed. [Retention and compression settings](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#retention-and-compression).
- **Review partial backups.** A locked or unreadable file can be omitted while the rest of the backup is saved. The snapshot is marked **Partial** and records omitted paths. Retention keeps the last complete point until a newer complete one exists. On Windows, **Edit plan → Sources → Files in use** controls whether a persistent source lock stops the run.
- **Keep the format readable.** A repository's cipher is chosen at creation. Use a new empty destination or S3 prefix to change ciphers. Existing encrypted and unencrypted repositories remain readable with their original recovery kit. The offline recovery envelope uses ML-KEM-1024. [Repository format, security and platform limits](https://github.com/crdffrance/Sovrel/blob/main/docs/repositories.md).

## Update or uninstall

On the desktop, use **Settings → Updates**. On a server, use `sovrel update --check` or `sovrel update` with the permissions needed to replace the installed binary. The updater verifies signed checksums and retains the previous installation for rollback. Existing plans and repositories stay in place during an update.

On Windows, uninstall from **Settings → Apps → Installed apps**. On macOS and installed Debian systems, run `sudo sovrel uninstall`. Standard uninstall removes local configuration, keys and the standard local repository. Copy the recovery kit off the computer before removing it if you still need to restore remote backups. The CLI's `--keep-data` option preserves local state for a later reinstall. See [installation and removal](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md#uninstall) for DSM and platform details.

## Further reading

- [CLI operations](https://github.com/crdffrance/Sovrel/blob/main/docs/cli.md) covers installation, YAML, databases, schedules, maintenance and offline recovery.
- [Repository reference](https://github.com/crdffrance/Sovrel/blob/main/docs/repositories.md) covers encryption, integrity, partial backups, platform limits, replicas and performance.
- [Reproduce the tests](https://github.com/crdffrance/Sovrel/blob/main/docs/testing.md) covers local, S3, SMB and SQL checks and the screenshot renderer.

Sovrel is licensed under [Apache-2.0](LICENSE). [CRDF](https://www.crdf.fr/)
