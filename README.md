<p align="center"><img src="packaging/assets/Sovrel.png" width="84" alt=""></p>
<h1 align="center">CRDF Sovrel</h1>
<p align="center"><strong>Versioned backups for Windows, macOS and Linux</strong><br>
Back up folders and databases to disk, S3 or SMB. Recover a single file or a whole directory by date.</p>

<p align="center">
  <a href="https://github.com/crdffrance/Sovrel/releases/latest"><img alt="Latest stable version" src="https://img.shields.io/github/v/release/crdffrance/Sovrel?label=stable"></a>
  <a href="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml"><img alt="Build and test status" src="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="LICENSE"><img alt="Apache 2.0 license" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<p align="center"><a href="#download"><b>Download</b></a> · <a href="#first-backup-and-restore">First backup</a> · <a href="#command-line">CLI</a> · <a href="#sovrel-console">Console</a> · <a href="docs/screenshots/README.md">Screenshots</a> · <a href="docs/README.md"><b>Documentation</b></a></p>

![CRDF Sovrel desktop showing backup plans, the last complete point, the next run and integrity checks](docs/screenshots/overview.png)

**Sovrel runs on the computer you protect.** Set up a plan in the desktop app or CLI. The background agent runs the schedule, reuses unchanged data and verifies uploads before saving each restore point. Connect the optional [Sovrel Console](#sovrel-console) to follow several computers from one place.

> [!IMPORTANT]
> **Recovering an existing backup?** Go straight to **Restore → Open backup…** or [recover from another machine](docs/cli.md#recover-from-another-machine). Keep the original repository intact and restore into a separate folder.

## Download

Open the [latest stable release](https://github.com/crdffrance/Sovrel/releases/latest) for all builds and checksums. These direct downloads are for **v0.9.0**.

| Platform | Package | Start here |
| --- | --- | --- |
| Windows 11 | [Windows x64 installer](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-setup-windows-amd64.exe) | Open CRDF Sovrel from Start. Windows on ARM uses x64 emulation. |
| macOS 13+ | [Universal installer](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-setup-macos-universal.pkg) | Open Applications on Intel or Apple silicon. |
| Linux | [x64](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-linux-amd64.tar.gz) · [ARM64](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-linux-arm64.tar.gz) | [Debian CLI](#quick-start-on-debian) or [Linux desktop](docs/desktop.md#linux-desktop-agent) |
| Synology DSM | [x64](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-dsm-amd64.tar.gz) · [ARM64](https://github.com/crdffrance/Sovrel/releases/download/v0.9.0/sovrel-v0.9.0-dsm-arm64.tar.gz) | [Install the CLI and configure scheduling](docs/cli.md#install-on-synology-dsm) |

All platforms support local folders and S3-compatible storage. Windows and macOS also connect directly to SMB shares. [Destination requirements](docs/repositories.md#storage-and-access)

[Verify your download](docs/cli.md#verify-a-download) with the signed checksums or GitHub artifact attestations. The Windows and macOS installers lack native code signatures, so the OS may request approval.

### Quick start on Debian

Run the following in an interactive terminal. The bootstrap script verifies the installer, which checks the release archive and opens the setup assistant.

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh &&
  sudo bash install-sovrel.sh
```

Resume setup with `sudo sovrel setup`. For a graphical installation, run `sudo ./install.sh --desktop` from the extracted Linux archive. [System and personal profiles](docs/cli.md#system-and-personal-plans) · [WSL](docs/testing.md#windows-subsystem-for-linux)

## First backup and restore

1. **Create a plan.** In **Plans → New plan**, add a small folder. Choose a separate disk, an S3 bucket or a supported share and click **Test destination**.
2. **Choose protection.** Save your [recovery details](#recovery-and-integrity) away from the computer. Choose a schedule and create the plan.
3. **Run it.** Click **Back up now**. Check **Last complete point** and **Next backup**. A partial result means some items were skipped.
4. **Recover one file.** In **Restore**, select the point by date. Choose **Explore… → Save a copy…** for a file and compare the copy with the original.

| Follow an active backup | Browse a saved version |
| --- | --- |
| [![Transfer progress and estimated time](docs/screenshots/backup-progress.png)](docs/desktop.md#plan-status-and-recovery) | [![Restore points and the archived file tree](docs/screenshots/restore.png)](docs/desktop.md#find-and-restore-files) |

[Guided walkthrough](docs/getting-started.md) · [Schedule a plan](docs/desktop.md#schedule-a-plan) · [Diagnose a partial backup](docs/troubleshooting.md#partial-backup)

## Command line

After setup, run the commands as the plan owner. This example saves `/srv/photos` as a source, backs it up and restores the latest version to a fresh directory. Replace the paths with your own.

```sh
sovrel backup files --path /srv/photos --name photos
sovrel restore list
sovrel restore browse latest --job photos --recursive
sovrel restore files --name photos --path /tmp/sovrel-restore --latest
```

| Task | Command |
| --- | --- |
| Check the background agent | `sovrel agent status` |
| Preview all configured jobs | `sovrel backup --all --dry-run` |
| Run all jobs, including SQL | `sovrel backup --all` |
| Test a sample restore | `sovrel verify --restore-test` |
| Preview retention cleanup | `sovrel prune --dry-run` |

For [MariaDB and MySQL](docs/cli.md#back-up-a-local-database), new local socket jobs default to `best-effort`. Concurrent changes to MyISAM or MEMORY tables can produce a mixed-time export. [Choose a consistency mode](docs/cli.md#choose-a-consistency-mode) and [test a SQL restore](docs/cli.md#test-a-sql-restore). [PostgreSQL and table selection](docs/cli.md#postgresql-and-table-selection) · [CLI reference](docs/cli.md)

## Sovrel Console

Monitor the last complete backup on each device, inspect a missed run, follow live CLI progress or roll out signed updates in waves. The console runs separately. The agent sends backups directly to your storage and keeps its local schedule even when the console is offline.

![Sovrel Console showing the last complete point and next run for three example devices](docs/screenshots/console.png)

**Connect a device.** In **Servers → Pair an agent**, copy the single-use invitation. On the device, run `sovrel agent pair --monitor` for monitoring only. Paste the invitation at the hidden prompt. Verify the server fingerprint independently and compare the 12-character code before approval. Check `sovrel agent connection --test`.

Standard pairing with `sovrel agent pair` also allows actions such as immediate backups and update requests. Review [profile-specific commands and permissions](docs/agent-console.md) first. Folder delegation and [private metadata](docs/agent-console.md#optional-private-metadata) require separate choices.

**Console server guide in French** · [Installation et utilisation](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md) · [PDF](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/Sovrel-Console.pdf) · [HTML hors ligne](https://raw.githubusercontent.com/crdffrance/Sovrel/main/docs/sovrel-console/Sovrel-Console.html)

## Recovery and integrity

| Your situation | What to keep or do |
| --- | --- |
| New encrypted plan | Choose AES-256-GCM or XChaCha20-Poly1305. Store a unique phrase of at least 24 characters offline. A separate recovery kit gives you a second way in. |
| File encryption is off | Content is readable at the destination. Keep the recovery kit for the integrity keys needed on another machine. |
| Older repository | Keep the kit until you enable and test phrase recovery. [Recovery without this computer](docs/cli.md#recovery-without-this-computer) |
| Restore was interrupted | Repeat the same point, selection and destination to [resume verified work](docs/cli.md#interrupted-transfers-and-restore-tests). |
| Preparing for machine loss | Test a [full restore drill](docs/cli.md#full-restore-drills) with enough temporary space and keep an [independent copy](docs/repositories.md#append-only-replica). |

## Update or uninstall

Check **Settings → Updates** or run `sovrel update --check`. Let active jobs finish. Before writing large backups with paged manifests, [check reader compatibility](docs/repositories.md#backup-and-restore-compatibility). After updating, restore one file from an older point and one from a new point.

> [!WARNING]
> Standard uninstall removes local configuration, keys and the standard local repository. Save your recovery material and local backups elsewhere first. For a reinstall, see [how to keep local data with `--keep-data`](docs/cli.md#uninstall).

## What changed in v0.9.0

Browse large restore points page by page and [preview a filtered restore](docs/cli.md#preview-and-restore-by-pattern). The engine also uses a more compact cache for large file trees. The [ten-million-file benchmark](https://github.com/crdffrance/Sovrel/blob/main/docs/benchmarks/engine-090.md) includes the test setup, timings and limits of the comparison.

[Documentation index](docs/README.md) · [Troubleshooting](docs/troubleshooting.md) · [Test procedures](docs/testing.md) · [Release history](https://github.com/crdffrance/Sovrel/releases)

[CRDF](https://www.crdf.fr/) · [Apache License 2.0](LICENSE)
