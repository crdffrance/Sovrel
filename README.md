<p align="center"><img src="packaging/assets/Sovrel.png" width="88" alt="CRDF Sovrel"></p>
<h1 align="center">CRDF Sovrel</h1>
<p align="center">Back up folders and databases. Restore a file from any saved version.<br>Manage one computer locally or connect your team’s devices to Sovrel Console.</p>

<p align="center">
<a href="https://github.com/crdffrance/Sovrel/releases/latest"><img alt="Latest stable release" src="https://img.shields.io/github/v/release/crdffrance/Sovrel?label=stable"></a>
<a href="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml"><img alt="CI status" src="https://github.com/crdffrance/Sovrel/actions/workflows/ci.yml/badge.svg?branch=main"></a>
<a href="LICENSE"><img alt="Apache 2.0 license" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<p align="center"><a href="#download">Download</a> · <a href="#first-backup-and-restore">First backup</a> · <a href="#sovrel-console">Console</a> · <a href="#command-line">CLI</a> · <a href="#recovery-and-integrity">Recovery</a> · <a href="docs/screenshots/README.md">Screenshots</a></p>

**CRDF Sovrel** runs on Windows, macOS and Linux. Each plan has its own folders, destination, schedule and recovery method. The agent reuses unchanged data, compresses new content and verifies uploads before publishing a restore point.

| I want to… | Start here |
| --- | --- |
| Protect my computer | [Install the desktop app](#download) and [restore a first file](#first-backup-and-restore). |
| Monitor several computers | [Connect an agent to Sovrel Console](#sovrel-console) and check the last complete backup on each device. |
| Back up a server without a desktop | [Install on Debian](#quick-start-on-debian) and use the [CLI](#command-line). |
| Recover after losing a machine | [Open an existing backup](#recovery-and-integrity) with your recovery phrase or kit. |

## Sovrel Console

[Console installation and user guide (French)](docs/sovrel-console/README.md) · [PDF](docs/sovrel-console/Sovrel-Console.pdf) · [Download the offline HTML guide](https://raw.githubusercontent.com/crdffrance/Sovrel/main/docs/sovrel-console/Sovrel-Console.html)

See which devices are online, when each last completed a backup and what runs next. Open a server to review 30 days of activity by source, run selected jobs or prepare a local restore. [Optional catalog access](docs/agent-console.md#optional-private-metadata) lets administrators browse permitted folders, SQL names and archived paths. **Alerts** helps you find incomplete and overdue backups. **Servers → Updates** lets administrators roll out signed updates in waves. An active backup or restore takes priority.

![Sovrel Console showing the last complete point and next backup for three example Linux, macOS and Windows devices](docs/screenshots/console.png)

*Example devices shown. The console is an optional, separately deployed service. The downloads below include the agent. Local backups, schedules and restores work independently of the console.*

### Connect your first device

1. Create a local plan and [test a restore](#first-backup-and-restore). In your organization’s console, go to **Servers → Pair an agent** and copy the single-use invitation.
2. On that device, run **`sovrel agent pair`** as the plan owner. Paste the invitation at the hidden prompt to keep it out of shell history. Check the server and fingerprint with your administrator, select plans and compare the 12-character code before approval. [Commands for Windows, macOS and Linux](docs/agent-console.md#pair-an-installed-agent)
3. Run `sovrel agent connection --test` and `sovrel agent permissions`. Confirm the device appears online and check the plans it reports.

**Choose the access level before pairing.** For monitoring only, start with `sovrel agent pair --monitor`. Since v0.4.3, a new standard pairing permits schedule proposals, immediate backups, service discovery, temporary protection of new points and signed update requests. Upgrading preserves existing permissions. Adding new folders remotely requires explicit local delegation.

The agent sends status and selected metadata over an outbound authenticated connection. Files, repository credentials and recovery keys stay out of the console. [Review shared data, local controls and revocation](docs/agent-console.md)

## Download

Open the **[latest stable release](https://github.com/crdffrance/Sovrel/releases/latest)** and choose the matching asset.

| Platform | Download | What you get |
| --- | --- | --- |
| Windows 11 | `sovrel-v*-setup-windows-amd64.exe` | One installer for the desktop app and CLI. Open CRDF Sovrel from the Start menu. Windows ARM64 runs this x64 installer through emulation. |
| macOS 13+ | `sovrel-v*-setup-macos-universal.pkg` | One installer for Intel and Apple silicon. Open CRDF Sovrel from Applications. |
| Debian / Linux | `sovrel-v*-linux-amd64.tar.gz` or `sovrel-v*-linux-arm64.tar.gz` | CLI, native desktop app and systemd service. Use the [Debian installer](#quick-start-on-debian) for guided setup. |
| Synology DSM | `sovrel-v*-dsm-amd64.tar.gz` or `sovrel-v*-dsm-arm64.tar.gz` | CLI archive and task scripts. Follow the [DSM setup guide](docs/cli.md#install-on-synology-dsm). |

**Local folders and S3-compatible buckets** are supported on all four platforms. **Direct SMB** is available on Windows and macOS.

The release includes signed SHA-256 checksums and GitHub artifact attestations. The updater verifies the release signature and the downloaded archive. The Windows and macOS installers lack native OS code signatures, so installation can require explicit approval. See [manual download verification](docs/cli.md#verify-a-download).

### Quick start on Debian

Run this in an interactive terminal to download the latest stable version and open first-time setup. The script verifies the downloaded installer, which in turn checks the signed archive digest.

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh && sudo bash install-sovrel.sh
```

Resume setup with `sudo sovrel setup`. For a Linux desktop, use `sudo ./install.sh --desktop` from the extracted archive and follow the [desktop setup guide](docs/desktop.md#linux-desktop-agent). For [WSL](docs/testing.md#windows-subsystem-for-linux), use the matching Linux CLI inside your distribution.

## First backup and restore

![CRDF Sovrel showing backup plans, the next run and integrity controls](docs/screenshots/overview.png)

1. **Pick a folder.** Open **Plans → New plan**, give it a recognizable name and add a small folder with a file you can open.
2. **Choose where to store it.** Use a separate disk, an existing S3 bucket or a supported SMB share. Click **Test destination** before continuing. [Connection examples](docs/repositories.md)
3. **Choose protection.** For AES-256-GCM or XChaCha20-Poly1305, save a unique phrase of at least 24 characters somewhere safe. Keep a separate offline recovery kit as a second way in. With **Off**, files have no confidentiality protection. The app generates a key for integrity checks, so save the kit for recovery on another machine.
4. **Schedule and run.** Choose a frequency, create the plan and click **Back up now**. Wait for **Last complete point** and check **Next backup**. If the point is partial, review **Activity** for skipped items.
5. **Prove you can restore.** Open **Restore**, select the point by date, choose **Explore…**, select your file and click **Save a copy…**. Choose a separate folder and compare the restored file with the original.

### Desktop controls

| Where | What to check |
| --- | --- |
| **Edit plan → Schedule** | Backup, verification and cleanup intervals. Valid changes save automatically. |
| **Edit plan → Maintenance** | Destination access, compression and retention. Preview cleanup before changing what you keep. |
| **Plans → Integrity** | Run a quick or full check. Use [Test my restore](docs/desktop.md#test-a-restore) to exercise your recovery method. |
| **Restore** | Search across dates, inspect omissions or recover a whole point into a fresh folder. |
| **Activity** | Follow progress, transfer rate and estimated time. Review warnings before sharing exported logs. |

The background agent runs scheduled work when the app is closed. **On macOS, desktop plans belong to the signed-in user.** A separate system plan uses the protected CLI and its own recovery kit. Check [which account runs your plans](docs/cli.md#system-and-personal-plans) before pairing or granting folder access.

## Command line

After setup, run these as the backup account. Replace the source and restore paths with your own. The first command saves the folder and backs it up immediately.

```sh
sovrel backup files --path /srv/photos --name photos
sovrel agent status
sovrel restore list
sovrel restore browse latest --job photos
sovrel restore files --name photos --path /tmp/sovrel-restore --latest
```

[Browse and restore a specific folder on the server](docs/cli.md#browse-and-restore-a-folder) or [manage alerts and live SQL details](docs/agent-console.md#live-sql-table-names).

Use `sovrel backup --all --dry-run` to preview all jobs, `sovrel backup --all` to run them and `sovrel prune --dry-run` to preview retention. [CLI reference](docs/cli.md) · [Scheduling and agent status](docs/cli.md#schedule-and-monitor)

**Databases.** [Set up a database job](docs/cli.md#back-up-a-local-database) for MariaDB, MySQL or PostgreSQL and [test an import](docs/cli.md#test-a-sql-restore). For MySQL and MariaDB, new local socket jobs default to `best-effort`. Concurrent writes to MyISAM or MEMORY tables can produce a mixed-time export. Review [consistency settings](docs/cli.md#existing-jobs-and-upgrades) before relying on it.

To [measure performance locally](docs/cli.md#measure-backup-and-restore-performance), run `sovrel benchmark`. It creates a temporary repository, backs up generated data, verifies it and compares every restored file.

## Recovery and integrity

- **Lost computer.** Select **Restore → Open backup…**, test the original destination and use the phrase or kit. Older repositories need the kit until phrase recovery has been enabled on the original machine. [Headless recovery](docs/cli.md#recover-from-another-machine) · [Disconnected local copy](docs/cli.md#guided-local-recovery)
- **Partial point.** Check **Omitted files…** and look in an earlier complete point for missing data. Correct access problems and run a new backup.
- **Interrupted restore.** Select the same point, paths and destination to [resume verified work](docs/cli.md#interrupted-transfers-and-restore-tests).
- **Routine checks.** Run `sovrel verify --full --restore-drill` with enough temporary space. Schedule [restore drills](docs/cli.md#full-restore-drills) and keep an [independent copy](docs/repositories.md#append-only-replica).
- **Compatibility.** Choose the cipher when creating the repository. Use a new destination or prefix to change it. Upgrade every reader before writing large backups with paged manifests. [Format and platform limits](docs/repositories.md)

## Update or uninstall

Use **Settings → Updates**, `sovrel update --check` or [console updates](docs/agent-console.md#agent-updates). Let active work finish. Older Windows installations may need a [profile migration](docs/cli.md#system-and-personal-plans). After updating, restore a file from before the update and another from the next scheduled run.

> [!WARNING]
> Standard uninstall removes local configuration, keys and the standard local repository. Save your recovery kit and any needed local backups elsewhere first. To reinstall while retaining local state, use [uninstall with `--keep-data`](docs/cli.md#uninstall).

## What’s new in 1.1.1

**Test my restore** now shows the current step and source, then file and byte progress as the test restores data to temporary storage. Activity records each phase and explains when the supplied recovery credentials cannot unlock the backup. You can cancel during file metadata checks.

Choose **Local vault** to test on this computer. Use the original **Secret phrase** or **Recovery kit** to check recovery without the local vault. A successful local test does not validate your recovery phrase.

## What’s new in 1.1.0

- [Back up a live SQLite database](docs/cli.md#live-sqlite-databases) and validate a standalone copy.
- [Review missing restore points](docs/cli.md#review-missing-history) before acknowledging any permanent loss. Full checks now include a temporary restore sample.
- [Resume large files](docs/cli.md#resuming-large-files) from verified blocks when the source is unchanged. Check transfer progress by volume and see when the total is still unknown.
- [Understand the protection assessment](docs/agent-console.md#protection-in-console-23) for each plan in Console 2.3.

These changes use the existing repository format. Before rolling back an agent, keep a copy of the configuration and remove SQLite job definitions from the older agent's configuration. Existing snapshots remain readable.

## What’s new in 1.0.1

Agents retry transient download failures and verify each update before installation. Active backups take priority. New full installations check for updates at startup and roughly every four hours when automatic updates are enabled. Updating the binaries alone preserves existing system schedules.

[Console 2.2.1](docs/agent-console.md#removed-plans) can now distinguish a removed plan from an unreadable configuration. Agents also report more detail about ongoing transfers and update failures. Existing repositories remain readable.

See the [performance measurements](docs/benchmarks/performance-100.md) and [cache reconciliation tests](docs/benchmarks/cache-reconciliation.md) for the engine changes included since 0.9.0.

## Changes in 0.9.0

Sovrel now uses a smaller local cache for large file trees. Browse large restore points page by page, filter files before restoring and check the selection with a dry run. Existing repositories remain readable.

With Sovrel Console 2.1, an enrolled agent can check a known restore point and report whether it tested a sample or a complete restore. [Sharing skipped paths](docs/agent-console.md) requires separate local consent.

See [the benchmark protocol and limits](docs/benchmarks/engine-090.md) before comparing versions.

## Further reading

[Desktop guide](docs/desktop.md) · [Console guide](docs/agent-console.md) · [Automation and recovery](docs/automation-and-recovery.md) · [Repositories](docs/repositories.md) · [Reproduce the tests](docs/testing.md) · [Release history](https://github.com/crdffrance/Sovrel/releases)

CRDF Sovrel is licensed under [Apache-2.0](LICENSE). [CRDF](https://www.crdf.fr/)
