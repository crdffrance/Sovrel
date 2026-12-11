# Sovrel

<p align="center"><img src="packaging/assets/Sovrel.png" width="96" alt="Sovrel icon"></p>

<p align="center"><strong>Back up your files. Know you can restore them.</strong><br>
Incremental, deduplicated backups for Windows, macOS, Linux and Synology DSM.<br>
A native desktop app for Windows, macOS and Linux; the same CLI on every platform.</p>

<p align="center">
<a href="https://github.com/crdffrance/Sovrel/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/crdffrance/Sovrel?label=release"></a>
<a href="https://github.com/crdffrance/Sovrel/actions/workflows/build.yml"><img alt="Build status" src="https://github.com/crdffrance/Sovrel/actions/workflows/build.yml/badge.svg"></a>
<a href="LICENSE"><img alt="Apache 2.0 license" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<p align="center"><a href="#download">Download</a> · <a href="#native-desktop-app">Desktop app</a> · <a href="#screenshots">Screenshots</a> · <a href="#quick-start-on-debian">Linux quick start</a> · <a href="https://www.crdf.fr/">www.crdf.fr</a></p>

Sovrel stores folders and MariaDB/MySQL databases in an S3-compatible bucket or a local directory. Windows and macOS can also use SMB 3.1.1 shares. Create independent backup plans, each with its own destination, sources, schedule, repository identity and recovery kit. Choose a plan, watch its progress, and restore files from dated snapshots. The backup engine and repository format belong to this project. Licensed under Apache-2.0.

## Download

Download **v0.1.37** from [GitHub Releases](https://github.com/crdffrance/Sovrel/releases/tag/v0.1.37). Windows and macOS each have one installer that includes the desktop app and CLI. The Linux archive contains the desktop app, CLI and systemd service. DSM remains CLI-only.

| Platform | Intel / AMD 64-bit | ARM 64-bit | Install |
| --- | --- | --- | --- |
| Windows 11 | [One-file Windows installer](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-setup-windows-amd64.exe) | Run the x64 installer through Windows emulation | Double-click the installer |
| macOS 13+ | [Universal macOS installer](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-setup-macos-universal.pkg) | The same package runs on Apple silicon | Double-click the package |
| Debian / Linux | [Linux x64 archive](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-linux-amd64.tar.gz) | [Linux ARM64 archive](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-linux-arm64.tar.gz) | Run the [one-command installer](#quick-start-on-debian) or use `install.sh` |
| Synology DSM | [DSM x64 archive](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-dsm-amd64.tar.gz) | [DSM ARM64 archive](https://github.com/crdffrance/Sovrel/releases/download/v0.1.37/sovrel-v0.1.37-dsm-arm64.tar.gz) | Run `install.sh` from the extracted archive |

The [advanced ZIP and tar archives](https://github.com/crdffrance/Sovrel/releases/tag/v0.1.37) remain available for the updater and manual installations. All release files are covered by signed checksums and GitHub artifact attestations. The Debian quick installer and Sovrel updater verify the signed checksums. The Windows and macOS installers and applications are not signed with Authenticode or Apple Developer ID.

## Native desktop app

The graphical app uses [Fyne](https://fyne.io/), a Go desktop toolkit. It renders a local desktop window and contains no HTML frontend, WebView or web server. The interface follows the system's light or dark appearance. The CLI remains available as `sovrel` on all four platforms.

Choose **Create a backup plan**, add one or more folders, and choose a local destination, S3 bucket, or SMB share where supported. Sovrel checks access before creating the repository. Choose the encryption and schedule, then run your first backup. When encryption is off, Sovrel generates a local key for integrity checks automatically. Copy the recovery kit to a separate device or another secure location.

Use **Test destination** to check connectivity and read access before creating a plan. For an existing plan, **Edit plan → Maintenance → Test destination** also checks that the destination matches the plan’s repository identity.

For SMB, paste the UNC path from File Explorer or an `smb://server/share/folder` URL. A subfolder in the path becomes the location for the plan's repository. Enter the server account as `username` or `DOMAIN\username`. The setup test checks write access with a temporary file that is deleted on close. Recovery checks read access.

To remove a plan, right-click it and choose **Remove plan…**. This stops future runs and keeps the backup repository, recovery kit, and saved configuration.

- **Plans** shows each destination and its protection state. During a scheduled backup, select the plan to see its current phase, progress, processing speed, and estimated time remaining for the step. Under **Integrity**, **Quick verification** checks metadata and the backup data due for verification. **Full verification** reads and verifies all stored backup data. Open **Edit plan** to change folders, MariaDB or MySQL jobs, schedules, verification, and retention. Saving an enabled backup schedule starts the background agent if needed.
- **Restore** shows dated restore points and a searchable file and folder tree. Select a file or folder or restore the whole point into a fresh destination. On a new computer, choose **Open backup…** in Restore or **Restore from an existing backup** in Plans. Test the original backup location, then choose the folder containing `private.json` and `fingerprint.txt`. If you saved them separately, select the private key file and paste the original fingerprint. Sovrel checks that the key matches the repository before showing the restore points. The recovery session reads the repository and keeps connection details in memory until you close it.
- **Activity** retains recent operations and their results. While a backup, restore, or verification runs, Sovrel shows the current phase and progress for that plan. Backups and restores also show processing or write speed and an estimated time remaining for the current step when the data size is known.
- **Settings** contains launch at sign-in, system notifications, update frequency and channel, signed updates, rollback, and About with the installed version and [www.crdf.fr](https://www.crdf.fr/).

On Linux the desktop app creates a user-owned repository under `~/.local/share/sovrel`; the installed CLI automatically selects that configuration for the same user. Its automatic agent runs as a `systemd --user` service. The existing server CLI installation under `/etc/sovrel` and its system service remain available for headless machines. The graphical app needs a Linux desktop with OpenGL support; server-only installations can continue using the CLI. Run `sudo sovrel uninstall` from the desktop user's account to remove that user's local repository and recovery kit as well as the system installation. On a shared computer, each other desktop user can first run `sovrel-gui --remove-personal-data` to remove their own data.

On macOS, the background agent starts at boot and runs as the account that owns Sovrel's installation data. That account needs access to the selected source folders and destinations. If an earlier root-run agent left files that the desktop app cannot read, pause the agent and have an administrator return ownership of the affected Sovrel repository and cache files to the desktop account. Limit the repair to the exact repository directory (including its configured prefix) and the affected plan's cache. Then enable the agent, run a full verification, and restore a test file.

On Windows, backups attempt a VSS source snapshot for local drives. `source_snapshots: auto` warns and uses live reads if VSS is unavailable; `required` aborts; `off` always uses live reads. SMB sources and macOS sources use live reads. A changing file is detected, but macOS does not create an APFS point-in-time snapshot.

On Windows, Sovrel excludes Codex’s temporary `.codex/.sqlite-maintenance.lock` and logs the exclusion. Sovrel retries source files that are in use. If a file stays locked, Sovrel saves the remaining files and reports the omission. To require every locked file, turn off **Continue when a file stays locked** under **Edit plan → Sources → Files in use**.

Windows directory junctions and mounted volumes inside a source are excluded and logged. This includes compatibility aliases such as `My Music` inside Documents. Add the target directory as a separate source to back up its files.

Sovrel excludes runtime sockets, named pipes, and device nodes. If a selected entry disappears, changes while being read, or cannot be read, Sovrel preserves the remaining data. If one source folder is unavailable, the other folders in the backup still run. The resulting restore point is marked **Partial** and records omitted paths. The backup log includes every omission and its reason. Retention keeps the last complete point until a newer complete point exists. On Windows, files managed by the cloud sync filter are backed up when their data is present on disk. An online-only file is reported as an omission. If every source folder is unavailable or repository data cannot be saved and validated, the affected backup reports a failure.

Restore adapts names when the destination filesystem cannot represent them or treats two source names as equivalent. The backup keeps the original names. Changes to file and folder names are reported in the session log, and relative symbolic links to restored files follow the adjusted names. If the destination cannot create a symbolic link, the files are restored and the omission is reported as a partial restore. The CLI uses exit code `3` for a partial restore.

On local NTFS volumes, Windows backups can reuse unchanged content using the file ID and change time. During a live backup, files open for writing are read again. SMB sources and sources configured with `cautious: true` continue to read the file contents and deduplicate matching chunks.

Desktop and update preferences are saved per operating-system user. Regular update checks run while Sovrel is open or in the system tray; launch at sign-in keeps them active after login. Backup schedules remain in each plan's configuration and continue running when the window is closed if the background agent is enabled. The CLI accepts `sovrel update --check --channel preview` for a signed preview release; the default channel is stable.

Hover over the Sovrel tray icon for backup status or open its menu to see the same status. A rotating badge marks manual backups started in the app and scheduled backups across your plans. When animations are disabled, the badge stays visible without rotating.

On Windows, **Install update** downloads and verifies the signed release while Sovrel stays open. Windows may ask for administrator approval. When the verified files are ready, Sovrel restarts and shows the result in the app.

## Screenshots

These images come from Sovrel's Fyne interface with disposable documentation data. The [screenshot test](cmd/sovrel-gui/docscreenshot_test.go) reproduces them without a display server.

| Plans | Restore |
| --- | --- |
| ![Native Sovrel plan overview](docs/screenshots/overview.png) | ![Restore history and file selection](docs/screenshots/restore.png) |
| **Create a plan** | **Edit a schedule** |
| ![Native Sovrel setup wizard](docs/screenshots/setup.png) | ![Per-plan backup schedule](docs/screenshots/schedule.png) |
| **Edit sources** | **Settings** |
| ![Native folder and database configuration](docs/screenshots/sources.png) | ![Desktop preferences and updates](docs/screenshots/maintenance.png) |
| **Activity** | **Dark appearance** |
| ![Recent operations and selected result](docs/screenshots/activity.png) | ![Native Sovrel plan overview in dark appearance](docs/screenshots/overview-dark.png) |

![Backup progress in the Sovrel desktop app](docs/screenshots/backup-progress.png)

[About](docs/screenshots/about.png) displays the installed version, product name and website. See [screenshot reproduction instructions](docs/screenshots/README.md).

## Desktop installation

**Windows:** Download and run the `.exe` installer, approve the administrator prompt, then open Sovrel from the Start menu. It also installs the `sovrel` CLI and registers an uninstaller in Windows Settings. On Windows ARM64, run the x64 installer through Windows emulation; the native ARM64 GUI package is withheld because it did not open a window on the test VM. Reinstalling preserves the existing vault and recovery identity. The setup assistant can create a new repository or reconnect an existing one from its offline kit.

**macOS:** Download and open the universal `.pkg` installer, then launch Sovrel from Applications. It installs the CLI as `sovrel` and creates the recovery kit for the signed-in desktop account. To remove the app, configuration and keys, run `sudo sovrel uninstall`; `--keep-data` preserves local data. Because the package and application are unsigned, macOS may require explicit approval in Privacy & Security.

**Linux:** Use the [Debian quick installer](#quick-start-on-debian) or extract the matching Linux archive and run `sudo ./install.sh`. Open Sovrel from the application menu or run `sovrel-gui`. The CLI setup assistant remains the default during installation; the graphical app can also create a personal repository after installation.

On a minimal Debian or Ubuntu desktop, pass `--desktop` to the installer to add the OpenGL and Wayland libraries. The application still requires a graphical session.

If a Linux CLI installed before v0.1.26 updated itself, rerun the signed Debian installer once to add the desktop binary and application menu entry. Existing configuration and backups are preserved.

**DSM:** Extract the matching DSM archive and follow the [DSM installation steps](#automatic-installation-and-removal). DSM archives are CLI packages, not SPK files.

Keep the offline recovery kit away from the computer that runs backups. Restore a test file before depending on an automatic schedule.

## Documentation

- [Debian quick start](#quick-start-on-debian) · [binary installation](#install-the-binary) · [existing repositories](#existing-installations)
- [S3, secrets and sources](#configure-s3-and-sources) · [restoring a snapshot](#initialize-and-test-a-restore)
- [Schedules and monitoring](#schedule-and-monitor) · [database backups](#mariadb-and-mysql-databases)
- [Format and security guarantees](#version-1-format-and-guarantees) · [test suite](#reproduce-the-tests)

## Quick start on Debian

```sh
curl -fsSLo install-sovrel.sh https://raw.githubusercontent.com/crdffrance/Sovrel/main/install-sovrel.sh && sudo bash install-sovrel.sh
```

The [single Bash installer](install-sovrel.sh) downloads and verifies the signed release installer, installs Sovrel, then runs `sovrel setup` on the server. Use an interactive terminal. The assistant asks for the repository, S3 keys, source directory, retention, agent intervals, encryption choice, and local secret type. Choose `phrase` to enter a private, readable phrase; Sovrel saves it in `/etc/sovrel/secret` and sets `secret_mode: phrase` automatically. The configuration remains in one protected `config.yaml`. Existing initialized installations keep their configuration. Copy the recovery kit and its fingerprint off the server before relying on backups. Run `sudo sovrel setup` to resume an unfinished setup.

If the vault still exists but `config.yaml` or the secret file is missing, the installer enters recovery mode. It checks the original public key in `/root/sovrel-recovery-kit` against the vault, then starts `sudo sovrel setup --recover`. Enter the original repository settings and S3 credentials, choose a new phrase, and confirm the recovery. Sovrel checks the remote repository and the offline identity before changing the local vault. The repository key, fingerprint and older snapshots remain unchanged. Keep the recovery kit's private key and fingerprint available; a new identity cannot replace them for existing backups. For a kit stored elsewhere, run the signed archive installer with `--recover --recovery-kit DIR`, then `sudo sovrel setup --recover --kit DIR`.

After installation, `sudo sovrel init` also opens the assistant when the configuration is missing or still has the placeholder bucket. Run `sudo sovrel init --wizard` to start it explicitly before the repository has been initialized. With a complete configuration, `init` initializes the repository without asking questions, which keeps installation scripts working.

Back up a directory without editing YAML:

```sh
sudo sovrel backup files --path /etc/
sudo sovrel backup files --path /srv/photos --name photos --exclude '**/*.tmp'
sudo sovrel list files
sudo sovrel backup files --all
sudo sovrel restore list
sudo sovrel restore files --name photos --path /srv/sovrel-restore --latest
sudo sovrel agent enable
sudo sovrel agent status
sudo sovrel agent schedule --backup 6h --verify 24h --prune 7d
```

`backup files --path DIR` backs up **only that directory** and saves it in the configuration for future runs. The name is generated consistently from its absolute path; `--name NAME` chooses a readable name instead. `--include` and `--exclude` accept comma-separated relative paths or patterns. `--configure` saves the source and filters without running a backup. `--dry-run` previews a selection without changing YAML or contacting S3. `backup files --all` runs every configured directory; `backup --all` also runs database jobs. The agent schedules configured backups, repository checks and retention cleanup. `agent` and `daemon` are interchangeable CLI names.

Manual and scheduled backups on Windows skip files that stay locked by default. To require those files, use `sovrel --plan NAME config skip-locked-files off` for the plan or `sovrel backup --all --skip-locked-files=false` for one run. The CLI reports a saved partial backup with exit code `3`.

For separate destinations or schedules, create another plan in the desktop app or run `sovrel plan create photos` in an interactive terminal (`sudo sovrel plan create photos` on an installed Debian server). The assistant asks for its source, destination, credentials, secret and schedule. `sovrel plan list` shows each destination, source count and schedule. Prefix a command with `--plan photos` to work only with that plan, for example `sovrel --plan photos backup --all`, `sovrel --plan photos snapshots`, or `sovrel --plan photos restore latest --to /tmp/photos-restored`. Every plan has its own repository, vault, cache and offline recovery kit. Copy each kit off the computer; use `sovrel plan recover photos --kit DIR` if its local configuration must be recovered. Existing `config.yaml` installations remain the `default` plan; their snapshots and keys are unchanged. The installed agent runs one scheduler per plan and detects newly created plans within a minute. Enable the agent once using the default configuration.

Use `list files` to see names and paths, and `delete files --path DIR` or `delete files --name NAME` to stop scheduling a directory. Deletion changes future backups, not existing snapshots. `backup add DIR`, `backup remove DIR`, and `source` commands remain available. If the `sovrel` account cannot read a directory such as `/root`, the setup assistant offers root mode; for an existing installation, use `sudo sovrel agent enable --user root`. Root mode grants the backup process access to the entire host. `agent enable` checks that the selected account can read the configuration, local keys, vault and configured source paths before starting the service.

For a configuration created before v0.1.12, run `sudo sovrel config simplify` to turn grouped `roots` into separate `path` entries. The first `backup files --path DIR` or `backup files --all` also performs this migration automatically. The change preserves repository objects and old snapshots; the original snapshot IDs still work. Old job names appear only under `legacy_retention` so their history continues to follow the previous retention policy. YAML comments, ownership, and permissions are preserved.

Run the first backup with `sudo -u sovrel /usr/local/bin/sovrel backup --all`. Installed binaries use their installed configuration by default, so daily commands do not need a `--config` option. Backup, repository verification, and retention are separate commands: `backup --all`, `verify`, and `prune --apply`.

Sovrel uses four workers by default for backup, restore, verify, prune, status, and snapshot listing. Use `--workers N` on any of these commands, or set `SOVREL_WORKERS=N`, to choose 1–16 workers. Backups upload and verify packs while scanning sources. Restores fetch packs ahead for large files and restore independent files concurrently. Repository index, manifest, and pack checks also run concurrently. Manifest reads are capped at two because a single manifest can be large. `prune --apply` reuses verified metadata in a bounded 64 MiB cache. File order within a snapshot, hard links, directory metadata, and the stages of retention deletion are preserved.

Interactive backups display progress, including progress within large files. A first backup uses an indeterminate bar; later runs use the previous successful run as an approximate estimate, avoiding a second source scan. Use `backup --all --estimate` when a fresh pre-scan is worth the extra traversal. When output is redirected to a log, Sovrel prints periodic status lines instead. Snapshot details remain machine-readable JSON on stdout; database dumps show byte and file counts without a percentage.

Operational messages use `INFO[elapsed seconds]`, `WARN[elapsed seconds]`, and `ERRO[elapsed seconds]`. Enable detailed `DEBU[elapsed seconds]` messages with `sovrel backup --all --debug`, `sovrel --debug backup --all`, or `SOVREL_DEBUG=1` in a scheduled task. `SOVREL_LOG_LEVEL=debug` is also supported. Debug messages show source paths, cache synchronization, large files, pack verification, and snapshot publication. Credentials from the configuration are redacted. Logs and progress go to stderr; snapshot JSON stays on stdout.

```sh
sudo sovrel update             # Check for and install a signed newer release
sudo sovrel update --check     # Check without installing
sudo sovrel update --rollback  # Restore the previous executable
sudo sovrel uninstall          # Remove the application and its local keys
```

`sudo sovrel uninstall` removes the installed configuration, S3 credentials, secret, vault, cache, standard local repository, and recovery kit on that machine. Copy the recovery kit off the machine first if you need to restore old S3 backups: deleting the only copy of its private key can make them inaccessible. Use `--keep-data` to retain local state for a later reinstall. Remote S3 backups and recovery kits copied elsewhere are not deleted. A fresh setup suggests a unique, empty S3 prefix so an old repository cannot block initialization; keep that suggestion or enter another empty prefix. The quick install uses GitHub HTTPS for its initial script, verifies the downloaded release installer's signature, then verifies signed release checksums before installing the archive.

`sovrel update` follows stable releases. It verifies the pinned release signature and the archive digest, tests the downloaded executable, then replaces the installed binary atomically. On Windows and macOS, the CLI and GUI are staged, checked, and replaced as a pair; if either replacement or health check fails, both old executables are restored. Configuration, credentials, recovery material, and schedules stay in place. One previous version is kept for `sovrel update --rollback`. The Debian daemon finishes any current backup, then systemd restarts it with the replaced binary. Updates need working HTTPS trust certificates (`ca-certificates` on Debian).

## Existing installations

To continue using an existing repository, run `sovrel --config /path/to/current/config.yaml snapshots` as the usual backup account. Keep the existing configuration, keys, S3 prefix, host name, and mount markers. The version 1 repository format remains readable, so an initialized repository can be used directly. Set `SOVREL_CONFIG` in the task environment if the configuration path is supplied through an environment variable.

To replace an existing 32-byte binary local secret with a readable phrase, run `sudo sovrel secret convert` on Debian, or `sovrel secret convert` as the backup account on DSM. Enter a unique phrase of at least 24 characters twice at the terminal. The command keeps the repository key and fingerprint, verifies the remote identity, updates the local vault and secret file, then sets `secret_mode: phrase` in `config.yaml`. It preserves file ownership and permissions. Existing snapshots and the offline recovery kit remain readable. A repository lock prevents conversion during another backup or maintenance operation. If interrupted, run the same command with the same phrase to finish. Do not edit the existing secret file or switch `secret_mode` by hand before conversion.

For an existing DSM task, update the executable path. Under systemd, adapt the supplied service unit to the historical account, paths, and S3 credentials. `sovrel daemon enable` disables the previous `sovrel-backup.timer` after starting the daemon so only one schedule remains active.

## Install the binary

Download an archive and `SHA256SUMS` from [GitHub Releases](https://github.com/crdffrance/Sovrel/releases). Each push to `main` publishes a development prerelease named `main-COMMIT`; tags `vX.Y.Z`, `vX.Y.Z-alpha.N`, and `vX.Y.Z-beta.N` publish numbered releases. The Linux archives contain a static CLI and, for Linux desktop users, a native graphical executable:

| Archive | Contents |
| --- | --- |
| `sovrel-TAG-linux-amd64.tar.gz` / `sovrel-TAG-linux-arm64.tar.gz` | Static CLI, native desktop app, menu icon, Debian configuration example, install/uninstall scripts, systemd units, README, screenshots, and license |
| `sovrel-TAG-dsm-amd64.tar.gz` / `sovrel-TAG-dsm-arm64.tar.gz` | Static CLI, DSM configuration example, install/uninstall scripts, README, and license; these are not `.spk` packages |
| `sovrel-TAG-desktop-windows-amd64.zip` | CLI, GUI, PowerShell installers, icon, README, and license; also runs on Windows ARM64 through emulation |
| `sovrel-TAG-desktop-macos-amd64.tar.gz` / `sovrel-TAG-desktop-macos-arm64.tar.gz` | CLI, GUI, shell installers, app metadata and icon, README, and license |

Releases also include `install-debian.sh` and `SHA256SUMS`, each with a detached `.sig` SSH signature. The pinned release signing key has fingerprint `SHA256:XaL127LPF6xLoUpMZNYUqD2ZbFw63WqZAlCH1JdoEXs`.

Choose the archive that matches `uname -m` on the target machine: `x86_64` means `amd64`, and `aarch64` means `arm64`. Compare the downloaded archive with `SHA256SUMS` and verify its GitHub provenance with `gh attestation verify ARCHIVE --repo crdffrance/Sovrel`. Extract the archive and use its `sovrel` executable and `config.example.yaml` in the installation steps below.

### Automatic installation and removal

**Signed Debian install:** The [Bash installer](install-sovrel.sh) in the quick start downloads the latest stable installer and checks its SSH signature against the pinned [release signing key](packaging/release-signing.pub) before running it. The verified installer downloads the matching Linux archive and checks its digest against the separately signed `SHA256SUMS` file. The first Bash script is obtained over GitHub HTTPS; its verification protects the downloaded second stage. If you already have a configured installation, the script keeps its existing settings and skips first-time setup.

For a manual package install, edit `config.example.yaml` with your bucket, host, prefix, S3 keys, and sources, then save it as `config.yaml` next to `install.sh` with mode `0600`. The installers validate the configuration and require the standard local paths shown in the examples. They keep existing configuration, secret, and vault files on a repeat run. Supply `--public-key FILE` when continuing an existing repository, so its recovery identity is preserved. Running `install.sh` without a supplied configuration opens the assistant on an interactive terminal.

**Debian/Linux:** Run the installer as root from the extracted Linux archive. Put S3 keys in `config.yaml`. `--init` initializes the repository as the `sovrel` account. Without a supplied public key, the installer creates a recovery kit under `/root/sovrel-recovery-kit` and installs its public key. **Copy the private key and the fingerprint printed by `init` off the server before relying on backups.**

```sh
sudo ./install.sh --config ./config.yaml --init
```

The installer installs the CLI and native desktop app in `/usr/local/bin`, configures the `sovrel` account, and leaves automatic backups disabled unless setup explicitly enables them. After a successful backup and restore test, run `sudo sovrel daemon enable` or rerun the installer with `--enable-daemon`. To remove the application and all standard local data, run `sudo sovrel uninstall`. It stops the daemon and timer, removes `/etc/sovrel`, `/var/lib/sovrel`, and `/root/sovrel-recovery-kit`, and leaves remote S3 backups untouched. Use `--keep-data` if you intend to reconnect to the same repository later.

**Synology DSM:** Run the installer as the account that will execute the task. It creates `/volume1/sovrel-admin/bin/sovrel`, a secret and public key, and `/volume1/sovrel-admin/daemon-task.sh`. Without `--public-key`, it creates a recovery kit under `/volume1/sovrel-admin/recovery-kit`, which the example configuration excludes from backup; **copy that kit and the fingerprint off the NAS**. After testing a backup and restore, configure one DSM boot-up task to run the generated daemon script as the same account. The older `backup-task.sh` remains available for a daily scheduled task; do not activate both.

```sh
./install.sh --config ./config.yaml --init
```

Remove the scheduled task in DSM first, then run `/volume1/sovrel-admin/bin/sovrel uninstall`. It removes `/volume1/sovrel-admin` and the standard local repository at `/volume1/sovrel-repository`. Use `--keep-data` to retain local state. Remote S3 backups and recovery kits copied outside the administration directory remain available. Run `/volume1/sovrel-admin/bin/sovrel update` to check for a signed newer binary.

For `secret_mode: phrase`, supply `--secret FILE` with a private passphrase file. For `secret_mode: file`, the installer generates a 32-byte secret if none exists. The installer refuses a placeholder bucket when `--init` is requested. The examples below also show the individual steps for a manual installation.

### Manual installation

To build from source, use the Go version in [go.mod](go.mod) and run `make release`. The local raw binaries and their SHA-256 checksums are written to `dist/`. From that directory, run `sha256sum -c SHA256SUMS` when both binaries are present. The commands below use the local build paths; replace them with paths inside an extracted release archive when installing a downloaded build.

**Debian.** Install the binary and create a backup account. The account needs read and directory traversal access to the selected source trees.

```sh
sudo install -m 0755 dist/linux-amd64/sovrel /usr/local/bin/sovrel
getent passwd sovrel >/dev/null || sudo useradd --system --user-group --home-dir /var/lib/sovrel --shell /usr/sbin/nologin sovrel
sudo install -d -m 0750 -o root -g sovrel /etc/sovrel
sudo install -d -m 0700 -o sovrel -g sovrel /var/lib/sovrel
sudo install -m 0640 -o root -g sovrel examples/debian.yaml /etc/sovrel/config.yaml
```

**DSM.** Use a private administration directory on a persistent volume. This example uses `/volume1/sovrel-admin`. Grant access only to the account that runs the DSM task, then copy the binary and adapted configuration as that account. The commands below assume an x86-64 NAS and release files in the current directory.

```sh
umask 077
mkdir -p /volume1/sovrel-admin/bin
cp dist/linux-amd64/sovrel /volume1/sovrel-admin/bin/sovrel
chmod 0755 /volume1/sovrel-admin/bin/sovrel
cp examples/dsm.yaml /volume1/sovrel-admin/config.yaml
/volume1/sovrel-admin/bin/sovrel version
```

### Recovery key and local secret

1. **On a trusted machine outside the NAS**, generate the recovery identity in a private directory. Keep the private key and, after initialization, the repository fingerprint on media available if the server is lost. Copy only the public key to the `recovery_public_key` path configured on the source machine.

   ```sh
   umask 077
   sovrel keygen --private recovery-private.json --public recovery-public.json
   ```

2. **Choose the local secret.** With `secret_mode: file`, provide exactly 32 cryptographically random binary bytes. To create a new file on DSM as the task account, use the command below. It creates the file exclusively and fails if the file already exists. Keep the existing secret during a reinstall. On Debian, use `/etc/sovrel/secret`, create it with the required privileges, and assign it to the `sovrel` account.

   ```sh
   (umask 077; set -C; head -c 32 /dev/urandom > /volume1/sovrel-admin/secret)
   ```

   For a new secret on Debian:

   ```sh
   sudo sh -c 'umask 077; set -C; head -c 32 /dev/urandom > /etc/sovrel/secret' &&
     sudo chown sovrel:sovrel /etc/sovrel/secret
   ```

   With `secret_mode: phrase`, put a long passphrase in a private file using an editor. A trailing newline is tolerated. Argon2id unlocks the repository's random secret from the local vault. In either mode, the secret file must be a regular file with mode `0600` or `0400`, readable by the backup account. The scheduled task reads this file. Keep the secret and local vault outside the archived source trees.

### Configure S3 and sources

The bucket must already exist. Use an **empty, dedicated prefix** for the first `init`. The S3 service must support AWS Signature v4, object pagination, and conditional writes with `If-None-Match: *` and `If-Match`. For AWS, set the bucket's region. For a compatible provider, also set its HTTPS endpoint and adjust `path_style`. Loopback HTTP is allowed for isolated tests.

Put the S3 access key and secret key in the same YAML configuration as the repository settings:

```yaml
repository:
  bucket: YOUR_BUCKET
  region: eu-west-1
  prefix: sovrel/YOUR_HOST
  access_key_id: YOUR_ACCESS_KEY_ID
  secret_access_key: YOUR_SECRET_ACCESS_KEY
  # session_token: YOUR_OPTIONAL_SESSION_TOKEN
```

Keep this file out of Git and other backups. On Debian, the installer sets `/etc/sovrel/config.yaml` to mode `0640`, owned by `root:sovrel`; on DSM it sets `/volume1/sovrel-admin/config.yaml` to mode `0600`. The CLI rejects inline keys if the configuration is readable by others or writable by its group. Existing installations may continue using an AWS profile file or environment credentials when the two inline key fields are absent.

To move an existing installation to one configuration file, add the two key fields to its installed `repository:` block and keep the same bucket, prefix, host, vault, and secret paths. Test `sovrel snapshots` with that configuration before removing the old AWS profile file. Inline keys take precedence over the old profile.

The backup S3 account needs permission to list the prefix and read and create its objects. The agent uses the configured repository identity for every scheduled task, so enabling `prune_interval` also requires deletion rights on the primary repository. To keep an append-only backup identity, leave scheduled pruning off and run `prune --apply` separately with a maintenance identity that has deletion rights. The repository lock uses a conditional update of `control/lock-v1`. Restoration also needs write access to that object so a concurrent prune cannot run. Load the configuration, secrets, and source access rights as the account that runs each task.

Complete examples are available for [DSM](examples/dsm.yaml) and [Debian](examples/debian.yaml).

- Each `backups` file entry needs only `path: /absolute/directory`. An optional `name` overrides the generated name; `alias` controls the directory name inside restored snapshots. `retention_days` at the top level defaults to 30 days and can be overridden on a file entry. `keep_forever: true` disables pruning for one path. Keep `host` stable because retention groups snapshots by host and backup name.
- An empty `include` selects the entire path. Patterns are relative to that path. A selected directory includes its descendants. `exclude` takes priority and can skip a directory before reading it. For example, `"**/@eaDir"` and `"**/#recycle"` exclude those directories at any depth.
- For UNAS, `cautious: true` rereads content when remote mount metadata could hide a change. Deduplication still reuses known chunks. Place the regular file named by `marker` **inside the mounted share itself**. If it disappears, the backup cannot accept an empty mount point as a valid source.
- `protected_paths` lists absolute paths to exclude from every job, such as an administration directory or an additional secret file. The engine already protects Sovrel's configuration, secrets, and caches.
- `retention_days: 30` keeps recent snapshots and each backup's most recent successful snapshot when `prune --apply` runs. For older grouped jobs, `retention_days: 0` continues to mean unlimited history. `verify_days: 30` spreads repository rereads over a 30-day cycle when `verify` runs daily. `compression: auto` keeps the smaller representation of each chunk. `off` disables compression for new writes.
- `encryption: aes-256-gcm` is the default for new repositories. Choose `xchacha20-poly1305` or `off` in the setup assistant, or run `sovrel config encryption xchacha20-poly1305` **before** initializing a new, empty repository. Existing `encryption: on` configurations mean AES-256-GCM. Unencrypted repositories store backup data and metadata in clear form with a keyed integrity tag; the local secret and offline recovery identity remain necessary to authenticate objects. The cipher is fixed in the repository identity. An initialized repository cannot switch ciphers by editing YAML; use a different empty prefix for a new repository. Existing snapshots remain readable in their original repository.
- `backup_time: "02:15"` sets the legacy daily agent run in the server's local time zone. `backup_interval: 6h` replaces that daily clock with an elapsed interval. `backup_interval: off` disables scheduled backups. `verify_interval: 24h` schedules rolling repository verification; `prune_interval: 7d` schedules verification followed by retention cleanup. Use `off` to disable either maintenance task. Intervals accept `m`, `h` and whole `d` values from one minute to 365 days. New agents back up once when first started, then follow the schedule; maintenance begins after its first interval. Missed runs catch up and failures retry after 15 minutes. Configuration changes are reloaded within a minute. Existing configurations without the new interval fields keep daily backups and leave maintenance disabled until configured.

### Initialize and test a restore

On DSM, as the task account:

```sh
export PATH="/volume1/sovrel-admin/bin:$PATH"
export SOVREL_CONFIG=/volume1/sovrel-admin/config.yaml
sovrel backup files --path /volume1/photo --dry-run
sovrel init
sovrel backup files --all
sovrel snapshots
sovrel verify --full
```

On Debian, use `/etc/sovrel/config.yaml`. Run `init` as the backup account so it owns the vault and cache:

```sh
sudo -u sovrel /usr/local/bin/sovrel --config /etc/sovrel/config.yaml init
```

**Keep the fingerprint printed by `init` with the private key off-machine.** The source selection preview works without S3 access. After the first backup, rerun the job without changing its sources. `uploaded_content_bytes` should drop to zero. `uploaded_metadata_bytes` includes writes for the new snapshot. `read_bytes` and `downloaded_verification_bytes` report local reads and backup verification downloads, respectively.

To recover a directory, find its backup name with `list files` and choose a new destination. `restore files --name NAME --path DEST --latest` restores the latest snapshot for that directory. For one file, `restore --path /etc/hosts --to DEST` chooses the latest snapshot containing its original absolute path; it restores beneath the source alias (for example, `DEST/etc/hosts`). Existing files are never overwritten. Full snapshot IDs and archive-relative paths remain available for precise or offline recovery.

A selected restore uses the local backup cache to locate candidate packs, then authenticates their remote indexes and content before publishing a file. If the cache is absent or stale, it scans remote indexes instead. A fresh offline recovery machine does not need the cache.

```sh
sovrel restore list
sovrel list files
sovrel restore files --name NAME --path /srv/sovrel-restore --latest
sovrel restore --path /etc/hosts --to /srv/sovrel-restore
sovrel restore FULL_ID --to /volume1/restore-test --path photos/Album
```

To simulate losing the NAS, use another machine, a fresh cache, and a minimal configuration containing the same `repository` block (including its keys), a different `host`, and an absolute `cache_dir`. Provide the private identity and the saved fingerprint:

```sh
sovrel --config recovery.yaml --identity recovery-private.json --fingerprint FINGERPRINT snapshots
sovrel --config recovery.yaml --identity recovery-private.json --fingerprint FINGERPRINT restore FULL_ID --to /srv/sovrel-restore-test
```

During restoration, Sovrel caches the four most recently verified packs in memory. Files that share chunks can reuse a previously downloaded pack. Together, these four packs hold at most 40 MiB of decompressed version 1 payload. The index, manifest, and read buffers use additional memory.

Compare restored content, modes, timestamps, and links. An administrator can also restore numeric UID/GID values. DSM-specific ACLs, extended attributes, and application consistency of open files are outside the version 1 format. For `rsnapshot/hourly.0`, schedule the backup after rotation completes. For application data, use a stable source snapshot or a consistent dump.

## Schedule and monitor

**Synology DSM.** In Control Panel, open Task Scheduler and create a *Triggered Task* of type *User-defined script*, triggered at boot-up. Select the prepared account and use this command:

```sh
/volume1/sovrel-admin/daemon-task.sh
```

Run the task manually once and check `/volume1/sovrel-admin/bin/sovrel daemon status`. Disable an older daily `backup-task.sh` task to avoid duplicate schedules. The daemon writes progress to the task log; enable DSM email alerts for failed tasks. After a binary update, restart the boot-up task to load the new executable. If a long-running boot-up task is not suitable for your DSM setup, keep the supplied daily `backup-task.sh` task instead. [Synology Task Scheduler](https://kb.synology.com/en-global/DSM/help/DSM/AdminCenter/system_taskscheduler)

**Debian.** The agent uses the `sovrel` account, `/etc/sovrel/config.yaml`, and the `/var/lib/sovrel` state directory. After the first restore test:

```sh
sudo sovrel daemon enable
sudo sovrel agent schedule --backup 6h --verify 24h --prune 7d
sudo sovrel daemon status
sudo journalctl -u sovrel-daemon.service -n 50
```

`sudo sovrel daemon disable` stops automatic runs without removing backups or configuration. The older `sovrel-backup.timer` remains available for sites that prefer systemd timers. Each backup job reads back new objects before publishing a snapshot. The agent serializes backup, verification and pruning under the repository lock. Scheduled pruning needs delete permission on the primary repository; it verifies before deleting. `sovrel agent status` reports the next runs and the last result of each task. `sovrel status` shows the most recent full check and latest snapshot per source. `sovrel verify --full` rereads all repository data from S3 and consumes download bandwidth. `sovrel prune --dry-run` previews retention. After an integrity alert, fix the cause and run a full verification before resuming pruning.

### Append-only replica

Add a `replica` block beside `repository` in the same private YAML file, using a separate bucket or endpoint. The replica key needs `GetObject` and `PutObject` on its own prefix; do not grant it `DeleteObject` or `DeleteObjectVersion`. Sovrel sends `If-None-Match: *` with every replica write, checks the stored bytes, and never invokes replica deletion. On Amazon S3, enforce the conditional write with a [bucket policy](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes-enforce.html), so a stolen key cannot overwrite an existing object by omitting the header. Check equivalent controls on S3-compatible providers. Repository locks and retention deletions affect only the primary. The replica keeps all copied generations, so plan its storage growth and provider-side retention separately.

Run `sovrel replica sync` before the first backup with a replica configured, including after a new `init`. This command verifies the primary, copies existing objects, and publishes commit markers last. It can be repeated after an interruption. Sovrel requires this initial sync before accepting new backups with a replica configured. Test recovery with a configuration whose `repository` points to the replica and the same offline recovery identity and fingerprint. The primary server needs access to the replica's write credentials for live replication. The provider's access policy, not the YAML, enforces protection against malicious writes and deletes.

A shared repository lock serializes operations across machines. After an abrupt stop, the lock error identifies its owner's host and token. Once you have identified and stopped that process, `sovrel unlock --token TOKEN` releases its lock. Schedule jobs that share a repository at different times to avoid collisions.

## MariaDB and MySQL databases

The commented SQL section in the [Debian configuration](examples/debian.yaml) backs up the `application` database as a separate `application-db` job. Choose `engine: mariadb` or `engine: mysql` and install the matching client programs (`mariadb` and `mariadb-dump`, or `mysql` and `mysqldump`). The system account must be able to find them through its `PATH`.

With no `defaults_file`, Sovrel connects through the local Unix socket using the identity of the account running the backup. For the installed Debian service this is `sovrel`: create a matching database account authenticated through MariaDB `unix_socket` or MySQL `auth_socket`, and grant it access to the selected database and its definitions. Test the connection as the service account before backing up: `sudo -u sovrel mariadb --no-defaults --protocol=socket -e 'SELECT CURRENT_USER()'` (use `mysql --no-defaults --no-login-paths` for MySQL). This mode does not read client option files; use `defaults_file` when the server is remote, the socket path is nonstandard, or password authentication is required. A supplied `defaults_file` must be a regular file with mode `0600` or `0400`, owned by the account that runs the dump. Existing SQL jobs keep working without changes.

```ini
[client]
host=127.0.0.1
user=sovrel_backup
password=REPLACE_ME
```

The SQL account needs to read the relevant tables and definitions of views, routines, triggers, and events. The job requires InnoDB tables and runs in a consistent transaction outside DDL migrations. It includes SQL objects with `--routines --events --triggers`. For other storage engines, back up an external dump produced during a guaranteed consistency window. SQL output uses the same deduplication and encryption as files.

To validate recovery, restore the snapshot to a new directory, then import the file named after the job **into an isolated instance and a previously created, empty test database**. Example for MariaDB:

```sh
sovrel restore SQL_SNAPSHOT_ID --to /srv/sql-restore-test
mariadb --defaults-file=/private/path/test-instance.cnf --database=application_test < /srv/sql-restore-test/application-db.sql
```

For MySQL, use the `mysql` client version that matches the target. Compare tables, row counts, and routine and event definitions with known reference values.

## Version 1 format and guarantees

Content-defined chunks have repository-specific HMAC identifiers. After optional Zstandard compression, chunks are grouped into immutable objects under `packs/`. Authenticated indexes map chunks to objects. A manifest contains paths and Unix metadata. A marker under `commits/` publishes the snapshot after its data has been read back. The storage service can still observe object names and sizes, transfer times, and the volume of changes.

Encrypted repositories use either AES-256-GCM or XChaCha20-Poly1305 with 256-bit HKDF-derived keys separate from identification keys. XChaCha20-Poly1305 uses a 24-byte random nonce and an authenticated object header. Both choices use 256-bit symmetric keys and offer substantial resistance to known quantum key-search attacks; XChaCha20 is not uniquely post-quantum. Repositories initialized with `encryption: off` store clear content and metadata with a keyed integrity tag. `repo/recovery-v1` holds an HPKE envelope using **pure ML-KEM-1024**, HKDF-SHA-256, and AES-256-GCM. Checking the original fingerprint prevents accepting a different repository envelope. The format is versioned and has an independent read fixture. Remote transport uses HTTPS with certificate validation.

A verifier keeps a locally authenticated record of observed snapshots. Retention writes an authenticated expiration receipt to the repository. These records can flag the unexplained loss of a known generation and block pruning. On a new machine, verification covers the available repository. To detect the removal of entire past generations as well, keep verification history on separate media.

## Reproduce the tests

`go test ./...` runs format, recovery, filtering, locking, and retention tests. The following tests can be run separately:

- To measure an initial pass, an unchanged pass, and a 1% change across 100,000 files, run the [benchmark](tests/benchmark-files.py) with an empty temporary directory. It records duration, peak memory, and uploaded bytes in `results.json`.
- To check deduplication after an insertion into a 1 GiB file and recovery of both versions, run `SOVREL_LARGE_TEST=1 go test -timeout 10m -run TestOneGiBRecovery -v ./internal/engine`.
- To check 3,200 files across two generations, including modified, added, and deleted files, filters, links, full verification, and selective restore, run `SOVREL_STRESS_TEST=1 go test -timeout 15m -run TestThousandsOfFilesRoundTrip -v ./internal/app`.
- To test a real S3 service, use a test bucket and normal AWS credentials. Set `SOVREL_TEST_S3_BUCKET` and, for a compatible provider, `SOVREL_TEST_S3_ENDPOINT` and `AWS_REGION`. Run `go test -count=1 -run TestS3Recovery -v ./internal/app`. The test creates a random prefix, restores two generations with the recovery kit, deliberately corrupts an object in that prefix, confirms that pruning is blocked, repairs the object, and cleans up the prefix.
- The [SQL integration test](tests/sql-integration.sh) performs a dump and import into a fresh database. Run it in a disposable MariaDB or MySQL container with its server, client, and the Linux `sovrel` binary available. Its third argument selects `defaults` or `socket`; run the socket case as a Linux account with matching database socket authentication.
- To test the installed Windows interface on an isolated test configuration in Parallels, open Sovrel in the guest's signed-in session. Run test commands in that same session with `prlctl exec <vm> --current-user`. The [Windows test input helper](tests/gui-windows-input.ps1) sends mouse and text events only to the installed Sovrel window. Use `prlctl capture <vm> --file <image>` to check the layout before selecting coordinates relative to the window's client area. Test with disposable folders, compare restored bytes against the originals, and confirm the same snapshots are visible through the installed CLI.
