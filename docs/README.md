# CRDF Sovrel documentation

[Project home](../README.md) · [Download](../README.md#download) · [Screenshots](screenshots/README.md) · [Troubleshooting](troubleshooting.md)

**New installation?** Follow [your first backup and restore](getting-started.md). **Replacing a lost computer?** Start with [recovery on a new machine](cli.md#recover-from-another-machine).

A **plan** groups a destination, jobs and a schedule. A **job** protects a source such as a folder or database. A successful job saves a dated **restore point** in the repository. One plan run can create several points. The CLI also calls these snapshots.

## Choose a guide

| I want to… | Instructions |
| --- | --- |
| Install Sovrel | [Windows and macOS](../README.md#download) · [Debian](cli.md#install-on-debian) · [Linux desktop](desktop.md#linux-desktop-agent) · [DSM](cli.md#install-on-synology-dsm) · [WSL](testing.md#windows-subsystem-for-linux) |
| Use the desktop app | [Plan settings](desktop.md#plan-status-and-recovery) · [Scheduling](desktop.md#schedule-a-plan) · [Tray and menu bar](desktop.md#use-the-tray-or-menu-bar) |
| Run a server from a terminal | [Common commands](cli.md#day-to-day-commands) · [System and user accounts](cli.md#system-and-personal-plans) · [Background agent](cli.md#check-a-running-agent) |
| Pick storage | [Local disk, S3 and SMB](repositories.md#storage-and-access) · [S3 configuration](cli.md#configure-s3-and-sources) · [Second copy](repositories.md#append-only-replica) |
| Protect a database | [MariaDB and MySQL](cli.md#back-up-a-local-database) · [PostgreSQL](cli.md#postgresql-and-table-selection) · [Consistency](cli.md#choose-a-consistency-mode) · [Test an import](cli.md#test-a-sql-restore) |
| Back up a system | [Inventory, disk images, Docker and Proxmox](system-recovery.md) · [Offline rescue media](system-recovery.md#offline-rescue-media) |
| Manage storage use | [Retention and compression](cli.md#retention-and-compression) · [Protect earlier versions](automation-and-recovery.md#protect-earlier-versions) |
| Update or move an installation | [Automatic updates](cli.md#automatic-updates) · [Linux migration](cli.md#migrate-a-linux-system-agent-to-root) · [Uninstall options](cli.md#uninstall) |

## Find and recover data

| Situation | Where to start |
| --- | --- |
| A file was changed or deleted | [Find a version in the app](desktop.md#find-and-restore-files) · [Browse from a terminal](cli.md#browse-and-restore-a-folder) |
| Only some folders are needed | [Preview a filtered restore](cli.md#preview-and-restore-by-pattern) |
| A run stopped midway | [Resume a transfer](cli.md#interrupted-transfers-and-restore-tests) · [Check omitted items](troubleshooting.md#partial-backup) |
| The original computer is gone | [Open an existing repository](cli.md#recover-from-another-machine) · [Recover offline](cli.md#guided-local-recovery) |
| I need proof that recovery works | [Desktop restore test](desktop.md#test-a-restore) · [Full drill](cli.md#full-restore-drills) · [Recovery without the local vault](cli.md#recovery-without-this-computer) |

## Manage several machines

The [agent guide](agent-console.md) covers pairing, [permissions](agent-console.md#local-controls), [live activity](agent-console.md#follow-a-cli-operation), [alerts](agent-console.md#partial-backup-alerts) and [update waves](agent-console.md#agent-updates).

**Guide de la console en français** · [Installer le serveur](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md#installation) · [Associer une machine](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md#association) · [Restaurer](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md#restauration) · [Comprendre les alertes](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/README.md#alertes) · [PDF](https://github.com/crdffrance/Sovrel/blob/main/docs/sovrel-console/Sovrel-Console.pdf)

## Technical reference

- [Repository format and compatibility](repositories.md) covers encryption, integrity checks, permissions and platform differences.
- [Automation and recovery](automation-and-recovery.md) covers schedule templates, scripts, outbound alerts and database recovery.
- [Testing](testing.md) describes the checks in CI and the additional tests that require installed systems or isolated storage.
- [Local benchmarks](cli.md#measure-backup-and-restore-performance) and [v0.9 engine experiments](https://github.com/crdffrance/Sovrel/blob/main/docs/benchmarks/engine-090.md) explain the workloads and limits of each comparison.

Use `sovrel version` and `sovrel help` to check the installed build. For an older agent, select its release tag in the [source repository](https://github.com/crdffrance/Sovrel/tags) before following version-specific instructions.
