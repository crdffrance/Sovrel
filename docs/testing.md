# Reproduce the tests

[Documentation](README.md) · [First backup](getting-started.md) · [Desktop](desktop.md) · [CLI operations](cli.md) · [Repositories](repositories.md)

| Scope | Procedure |
| --- | --- |
| Code change | [Pull request checks](#what-runs-on-a-pull-request) · [Reliability](#reliability-checks) · [Performance](#backup-and-recovery-performance) |
| Installed application | [Windows](#installed-windows-desktop) · [macOS](#native-macos-window-with-an-isolated-profile) · [Linux](#installed-linux-desktop) · [Agents](#installed-agents) |
| Integrations | [Console](#console-acceptance-check) · [Remote storage](#remote-destinations) · [SQL](#sql-integration) |
| Release | [Recovery checks](#recovery-release-checks) · [User interface](#installed-ui-and-screenshots) |

Use the Go version in [go.mod](../go.mod). For a Linux build with UI tests, install the OpenGL, X11, Wayland and xkbcommon development libraries used by the [build workflow](../.github/workflows/build.yml). `make release` builds Linux amd64 and arm64 CLI binaries under `dist/` and writes `SHA256SUMS` for those local builds. The [desktop workflow](../.github/workflows/desktop.yml) covers Windows and macOS packaging, native startup and installers. Its Linux job covers the native desktop build.

To rerun a failed tagged release, rerun its existing Actions job. To dispatch the workflow again, select the version tag itself with `gh workflow run release.yml --ref vX.Y.Z`. The builds use the commit selected by the GitHub event. The release workflow checks that the tag points to that commit and is reachable from `main`.

## What runs on a pull request

| Check | Coverage |
| --- | --- |
| [Linux packages](../.github/workflows/build.yml) and [desktop packages](../.github/workflows/desktop.yml) | The actual CLI on Linux amd64 and arm64, Windows amd64 and arm64, and Intel macOS. The macOS arm64 package is cross-built on Intel. |
| [Packaged recovery](../internal/app/packaged_recovery_test.go) | Three independent repositories using AES-256-GCM, XChaCha20-Poly1305 and encryption off. Check a dry run, two versions, added and deleted empty files, a Unicode name, full verification, a temporary restore and retention preview. |
| Disaster recovery | Remove the local secret and vault. Use a fresh cache and a kit with no cipher in the rescue profile. Reject a wrong fingerprint, compare restored bytes and check that corrupt data fails both verification and restore. Repair the fixture and verify again. |
| Console client | Check signed requests, pairing defaults, identity, replay prevention, reporting, revocation and update permissions. The Windows workflow explicitly includes these tests alongside the Linux and macOS package suites. |
| [Recovery and upgrades](#recovery-release-checks) | Exercise interrupted restores, previous releases, SMB, S3 and SQL on disposable systems. |

Use an **absolute path** to a trusted CLI. Each subtest creates its own temporary repository. Without the variable the packaged test skips, so check that all three cases ran.

```sh
SOVREL_TEST_MATRIX_CLI="$PWD/stage/sovrel" go test -count=1 -timeout=5m -v -run '^TestPackagedRecovery$' ./internal/app
```

```powershell
$env:SOVREL_TEST_MATRIX_CLI = (Resolve-Path .\stage\sovrel.exe).Path
go test -count=1 -timeout=5m -v -run '^TestPackagedRecovery$' ./internal/app
```

## Backup and recovery performance

The [beta 11 measurements](benchmarks/engine-080-r11.md) compare v0.7.1, the candidate and Snaper. Use two absolute paths to local CLI builds to repeat the offline upgrade and downgrade checks on Windows, Linux or macOS.

```sh
go test -count=1 -v ./tests/interop -args -previous="$PREVIOUS" -candidate="$CANDIDATE"
SOVREL_VOLATILE_TEST=1 go test -count=1 -run '^TestVolatileReplacementCost$' -v ./internal/engine
```

The cross-version test uses three isolated local repositories. Each version writes one generation, the other verifies the repository, tests a restore, and restores every file for an independent SHA-256 comparison. The replacement-cost fixture requires Unix rename semantics. It replaces a 64 MiB input during the first read and checks the final bytes against the replacement.

The [Beta 10 Btrfs report](benchmarks/engine-080-r10.md) includes the observed kernel waits, controlled restore comparisons and checks after publication. Run `go test -count=1 -run '^TestBtrfs' ./internal/maint` on Linux x64 or ARM64. Set `TMPDIR` to a private, disposable directory on the target filesystem to test its real filesystem gate.

The [Beta 9 verification and Btrfs report](benchmarks/engine-080-r9.md) compares full verification and repeated restores with v0.7.1. Use `--verify-compare PATH` in `tests/benchmark-million.py` to repeat the verification control on the same repository without interleaving restores.

The [Beta 8 restore and inventory report](benchmarks/engine-080-r8.md) covers the revised Linux Btrfs batches and progress estimates when source trees change. It includes the full timings, slowest runs and limits of the comparison.

The [Beta 7 restore report](benchmarks/engine-080-r7.md) compares full and selective recovery, file selection and verification with v0.7.1. It includes both the retained and single-copy workloads and links to the raw data.

See the [Beta 4 resource and recovery tests](benchmarks/engine-080-r4.md) for memory, disk writes, compatibility and paired restore timings against v0.7.1. The [Beta 3 full restore measurements](benchmarks/engine-080-r3.md) give the earlier results. Use `--temporary-restores` to release each synthetic restore after comparing its contents and metadata. The default retains every copy. Add `--mixed-permissions` to include owner-only, group-readable, world-readable and read-only files in the private test tree.

See the [0.8.0 beta acceptance notes](benchmarks/engine-080.md) for reproduction commands, individual timings and remaining validation. For comparisons of interrupted restores, see the [second beta measurements](benchmarks/engine-080-r2.md). Combine `--interrupt-restore` with `--interrupt-with` to start both copies with the same executable and `--resume-compare` to measure the reference reader before the candidate. Each reader resumes into its own disposable directory using the same restore point. Compare the published and staged counts before interpreting the timings.

The balanced reader mode alternates the same two binaries on a shared test repository. It checks every restored byte outside the timing window.

## Console acceptance check

Public CI tests the client and protocol without console credentials. Test a separately deployed console in an isolated environment before rollout. Use synthetic files, disposable invitations and a dedicated account.

1. [Pair the agent](agent-console.md) and check the approval code, device version, permissions and selected plans. Repeat with a separate monitoring-only profile and confirm remote requests are unavailable.
2. Run a scheduled backup, restore an older file and compare hashes. Check what happens when contact is lost and restored. Verify the last complete point separately from the last contact.
3. Issue a signed update request while a test backup is active. Check that the installer waits, then confirm the reported version and restore both the older and newer files.
4. Test alerts and acknowledgement with administrator and viewer roles. Revoke the agent, check that authentication fails and unpair the disposable profile.

## Windows Subsystem for Linux

Run the Linux CLI for the distribution’s architecture in a private directory on its Linux filesystem. Keep the keys, source, cache and repository there. A Windows-mounted drive such as `/mnt/c` has different permission semantics. Run `bash tests/cli-platform-e2e.sh /absolute/path/to/sovrel` and the packaged recovery test above. These checks are separate from native Windows CI.

On WSL 1 the CLI can back up and restore locally. Linux delegation of extra folders requires mount IDs from `statx`. Where unavailable, the agent refuses those folders. Configure sources locally. For automatic backups of Windows data, use the installed Windows agent. A manual run inside WSL does not test startup, systemd or VSS.

## DSM installer in a disposable container

Run `bash tests/dsm-package.sh /path/to/extracted-dsm-directory` with Docker and a matching native architecture. Preload `debian:bookworm-slim`. CI uses a fresh container from the Debian 12 Go image already downloaded for the build. The test never pulls an image. Only the package is mounted, read-only. The test uses a container-local `/volume1`, disables networking, backs up a Unicode filename, checks a keep-data reinstall and verifies that the external repository survives full removal. This test does not run Synology Task Scheduler.

## Installed Windows desktop

Use a disposable Windows VM, a synthetic local plan and an older installer. Record the SHA-256 hash of a test file and its restore point ID. Run the checks below on separate disposable profiles.

**Before migration**, if the legacy plan is readable by a standard user, install the candidate and keep the system agent stopped. With that account run `sovrel verify --restore-test` and `sovrel verify --full --restore-drill`. Repeat with **Full verification** and **Test my restore → Local vault**. Check that no new `.restore-test-*` or `.restore-drill-*` directories remain in Local AppData or the cache. Confirm that the configuration and keys have the same hashes and permissions. In Explorer, restore the oldest version to a directory containing a newer namesake. Compare the numbered copy with the older hash. Check that both the source and the existing file retain their original contents.

**Protected profile.** Review and migrate the test plan using the [system plan instructions](cli.md#system-and-personal-plans).

1. Confirm a standard user cannot read the protected configuration. From Explorer choose **Restore with CRDF Sovrel…** on the backed-up file. Cancel the Windows prompt. The application must not show an empty profile or open protected data.
2. Repeat and approve in the test session. Choose the earlier version, save it to an empty folder and compare SHA-256 hashes. The original source must be unchanged.
3. Reinstall with an existing enabled system task. Wait for `sovrel agent status` to show `daemon=running`. Verify a new automatic point and restore both versions. Compare the results with their recorded hashes and run `sovrel verify --full --restore-drill`.
4. Disable the agent in Sovrel, reinstall and confirm it stays off. Verify that a legacy plan awaiting administrator review is never started by the installer.

## Installed Linux desktop

Use a fresh disposable Debian VM with systemd, a desktop account and a tray host such as xfce4-panel. Keep the backup destination outside the profile and source tree. Use test secrets and synthetic data.

After installation, test with a fresh home directory that has no `.cache`. Run `sovrel-gui --smoke-test` from the desktop session. Check that `~/.cache` is private, that Fyne creates its application cache and that no cache errors appear. Repeat with a new absolute `XDG_CACHE_HOME`. Existing directory permissions must stay unchanged.

1. Unpack the matching Linux archive. Run `sudo ./install.sh --desktop --no-setup` and start a new login session as a normal user. Check `systemctl --user is-active default.target`.
2. In the installed GUI, create a local plan for a folder containing a known file. Test the destination, enable automatic backup and enter a test phrase. Confirm the schedule checkbox stays in place. Save the kit separately and wait for an automatic point. Check `systemctl --user is-active sovrel-agent.service`.
3. Restart the guest and sign in. Change the file, close the window and select **Back up now** in the tray. Reopen Sovrel, restore both points into separate empty directories and compare each with its original using `cmp`. Run `sovrel verify --full --restore-drill` as the desktop user.
4. On another disposable profile without an active user service manager, repeat setup. Confirm that the warning leaves the kit instructions and manual backup available. With a notification server, leave the plan enabled for at least 20 seconds. Expect a single stopped-agent notification. The successful manual operation should stay complete and should not produce a failure alert.
5. On a disposable system installation, run `sudo sovrel update --automatic-policy=off`, then `sudo sovrel uninstall --keep-data`. Reinstall and check that `/usr/local/bin/sovrel.update-policy` still contains `off` and a pre-upgrade point restores. Full removal deletes the standard local repository, so perform it only on a throwaway system.
6. In an isolated desktop session without a StatusNotifier host, launch `sovrel-gui --background`. Expect the window to appear after about 14 seconds. Use a private test directory (`umask 077`) and a mix of large and small files. Record SHA-256 checksums outside the source. Close the window while backing up and again while restoring the whole point into a new directory. Each time, the window should return and the operation should finish. Check file counts and all hashes. Close the idle window and confirm the desktop process exits. Repeat with a tray host, verify the icon reopens the window and then stop the panel while the window is hidden. Expect it to return within about 25 seconds.

## Reliability checks

For large directories, full and selective restores, see the [large-tree workloads and measurements](engine-050-beta2.md). Use a separate disposable volume for each run.

The [beta test report](beta-validation.md) records the platforms exercised and the remaining manual checks. For system capture tests, use a throwaway Docker engine with `debian:bookworm-slim` preloaded. Use a host CLI for Docker and a statically linked Linux CLI matching the container architecture for the synthetic Proxmox test. Run inventory tests only on disposable systems.

```sh
bash tests/docker-integration.sh /path/to/host/sovrel
bash tests/proxmox-stream.sh /path/to/linux/sovrel
SOVREL_TEST_INVENTORY=1 go test -count=1 -run TestCaptureRoundTrip ./internal/app
```

The [rescue image tests](system-recovery.md#offline-rescue-media) boot a restored copy and exercise the guided terminal on separate virtual disks. Neither test exposes a host block device to QEMU. To check the recovery prompts, folder choice, legacy kit fallback and bounded discovery independently, run `go test -count=1 -run 'TestRescue|TestRecoveryPrefixes' ./internal/app`.

The fixtures below use temporary repositories. They cover loss of the original machine, damaged objects, mismatched second copies, concurrent updates, translation placeholders and calendar status.

```sh
go test -race -count=1 -run 'TestDisasterAndRepair|TestRepairPreservesHistory|TestAutonomyAndIndependentRecovery|TestReplicaSyncAndOfflineRecovery' ./internal/app ./internal/maint
go test -count=1 -run 'TestEveryDesktopMessage|TestOverviewCountsAndCalendar' ./cmd/sovrel-gui
SOVREL_STRESS_TEST=1 SOVREL_LARGE_TEST=1 SOVREL_MILLION=1 go test -count=1 -timeout 15m ./...
```

See the [independent review brief](review-brief.md) for additional work that needs external assessment.

The build workflow records elapsed time, CPU time, peak resident memory and Zstandard profile results. The 3,200-file job checks cold, unchanged and 1% changed backups, verifies all data and restores every file from all three points. It fails on unexpected reads, uploaded content, file differences, more than 90 seconds per operation or over 1 GiB peak resident memory. These broad smoke-test limits detect major regressions. Use repeated runs on the same host for performance comparisons. Only the JSON summary and benchmark measurements are uploaded.

## Local repository

```sh
go test -mod=readonly ./...
go test -mod=readonly -race -count=1 ./...
go test -mod=readonly -count=1 -run 'TestDesktopDestinationJourney/local-' ./cmd/sovrel-gui
```

The desktop journey exercises creation, destination testing, backup, quick verification, snapshot selection, and restore with a real local repository. It includes AES-256-GCM, XChaCha20-Poly1305 and encryption off.

- Run the [file benchmark](../tests/benchmark-files.py) with an empty temporary directory to measure the initial pass, an unchanged pass and a 1% change across 100,000 files. It writes duration, peak memory and upload metrics to `results.json`.
- Run `SOVREL_LARGE_TEST=1 go test -timeout 10m -run TestOneGiBRecovery -v ./internal/engine` to verify deduplication after an insertion into a 1 GiB file and recover both versions.
- Run `SOVREL_STRESS_TEST=1 go test -timeout 15m -run TestThousandsOfFilesRoundTrip -v ./internal/app` to check two generations of 3,200 files with filters, additions, updates, deletions, links, full verification and selective restore.

## Restoring a single file

```sh
go test -count=1 -run '^(TestFileCopyJourney|TestRestoreFilterDoesNotWidenSelection|TestDesktopCounts|TestTranslatedScheduleRoundTrip)$' ./cmd/sovrel-gui
```

On macOS, run the following from a logged-in desktop session. It opens a temporary window under an isolated home, submits file URLs directly to the AppKit service using a private pasteboard and verifies the recovered bytes. It does not check Finder menu registration.

```sh
SOVREL_TEST_FILE_SERVICE=1 go test -tags production -count=1 -v -run '^TestMacFileService$' ./cmd/sovrel-gui
```

To also test **Open folder**, set `SOVREL_TEST_OPEN_FOLDER=1` alongside `SOVREL_TEST_FILE_SERVICE=1` in the same command. Keep the session unlocked and Finder available. The test checks the exact file URL passed to macOS and waits for Finder to become active. It does not read other Finder windows.

For the installed menu check, back up two different versions of `Données #1/Résumé été #1.txt` in an isolated profile. Put a third file with the same name in the output folder. Invoke the file manager menu, select the older version, cancel, then repeat and save. Compare the numbered copy with the original first version and confirm the source and existing destination are unchanged.

## Schedule changes and activity export

```sh
go test -mod=readonly -count=1 -run '^(TestAgentReloadsScheduleWhileIdle|TestScheduledBackupStatusShowsRetry|TestDaemonRetriesFromFailureCompletion)$' ./internal/app
go test -mod=readonly -count=1 -run '^(TestPlanScheduleSavesAutomatically|TestCopyActivityLogs|TestTrayCancelActionTargetsTheActiveBackup)$' ./cmd/sovrel-gui
```

These tests exercise live agent reloads, pausing and resuming a plan, retry status, automatic saves in the plan editor, clipboard export across plans, and the tray cancellation action. They use local fixtures and the desktop test driver.

## Native macOS window with an isolated profile

For macOS builds, including Parallels guests, prepare GLFW once in an empty build location. Run the following in the repository root in the same shell as the build and tests.

```sh
work=$(mktemp -d)
sh packaging/macos-glfw.sh "$work/glfw"
export GOFLAGS="-modfile=$work/glfw/sovrel.mod"
go build -mod=readonly -tags production -o "$work/sovrel-gui" ./cmd/sovrel-gui
```

The packaged application asks macOS for an accelerated OpenGL pixel format first. If that request returns no format, GLFW retries with the acceleration requirement removed. The system can then select its software renderer. This keeps the native window and controls. The build script copies the pinned dependency into the build directory and leaves the shared module cache untouched. A direct build without the alternate module file uses unmodified GLFW. Run the native journey in a graphical session on a guest with no accelerated OpenGL and check the installed application as well.

On a Mac with a desktop session, use a test build of the universal installer. Extract its payload into a new directory without replacing the installed application.

```sh
work=$(mktemp -d)
pkgutil --expand-full /path/to/installer.pkg "$work/expanded"
payload="$work/expanded/SovrelComponent.pkg/Payload/Library/Application Support/Sovrel-System"
open -n -W "$payload/Sovrel.app" --args --smoke-test
SOVREL_TEST_BUNDLE_CLI="$payload/bin/sovrel" go test -tags production -count=1 -timeout 2m -v -run '^TestMacBundleFirstRun$' ./cmd/sovrel-gui
```

The second check opens a native window using the Go test executable, drives setup and recovery with Fyne controls, and checks interoperability with the extracted CLI. It uses a temporary home. The installed-agent and installer checks still require a disposable machine.

## Installed agents

Release jobs use the native scheduler on Windows, macOS and Linux. Each job creates a disposable plan, enables its cadence, verifies two points produced by the background agent with the desktop closed, and restores both byte-for-byte. The older point is restored with the offline recovery identity and fingerprint. The test also checks that a paused plan produces no snapshot.

To run the same test against a disposable supervisor profile, point `SOVREL_AGENT_TEST_CONFIG` at its base configuration path and `SOVREL_AGENT_TEST_CLI` at the matching CLI. The test creates a temporary named plan next to the base configuration. On disposable Windows hosts with `SOVREL_AGENT_TEST_ACCOUNT=LocalSystem`, also run `TestInstalledWindowsAgentVolume` from an elevated session. It creates a private temporary directory below the system drive root and repeats the two-version test there. It leaves the drive permissions unchanged.

```sh
go test -mod=readonly -count=1 -v -run '^TestInstalledAgentBackupRestore$' -timeout 4m ./internal/app
```

## Remote destinations

Use disposable credentials, an isolated S3 bucket or SMB share, and test files created for the run.

- **S3 CLI.** Set `SOVREL_TEST_S3_BUCKET` and normal AWS credentials. For an S3-compatible provider, set `SOVREL_TEST_S3_ENDPOINT` and `AWS_REGION`. Run `go test -count=1 -run '^TestS3Recovery$' -v ./internal/app`. It performs backup, restore, repository integrity and same-repository account reconnection checks in a random test prefix, then cleans up that prefix.
- **S3 desktop.** Set `SOVREL_TEST_GUI_S3_ENDPOINT` to the isolated HTTPS endpoint, `SOVREL_TEST_S3_BUCKET` to the test bucket, and `AWS_REGION`, `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. Run `go test -count=1 -run 'TestDesktopDestinationJourney/s3' -v ./cmd/sovrel-gui`.
- **SMB CLI on Windows or macOS.** Set `SOVREL_TEST_SMB_SHARE`, `SOVREL_TEST_SMB_PORT`, `SOVREL_TEST_SMB_USER` and `SOVREL_TEST_SMB_PASSWORD` for a disposable share. Run `go test -count=1 -run '^TestSMBBackupRestoreIntegration$' -v ./internal/app`. This also tests reconnecting the saved credentials to the same repository.
- **SMB desktop on Windows or macOS.** Set `SOVREL_TEST_SMB_SHARE`, `SOVREL_TEST_SMB_USER` and `SOVREL_TEST_SMB_PASSWORD`. Run `go test -count=1 -run 'TestDesktopDestinationJourney/smb' -v ./cmd/sovrel-gui`. Set `SOVREL_TEST_SMB_READ_ONLY` as well for `TestDesktopSMBDestinationFeedback` to exercise read-only restore access and rejected write access.

## SQL integration

The [SQL integration script](../tests/sql-integration.sh) dumps and imports a database. Run it in a disposable MariaDB or MySQL container with the server, matching client and Linux `sovrel` binary available. The third argument selects `defaults` or `socket`. Run the socket case as a Linux account with matching database authentication. Pass `mixed` as the fourth argument to exercise MyISAM and MEMORY, confirm that transaction mode refuses them, and compare the rows and table engines after restore. Use `mariadb /path/to/sovrel socket mixed-unlocked` in an isolated container to test the default for newly added local socket jobs, verify that legacy jobs stay transactional and audit the SQL statements for explicit table locks. [Database setup guide](cli.md#mariadb-and-mysql-databases)

## Installed UI and screenshots

On a test machine, open CRDF Sovrel in the signed-in desktop session. Create a local plan and turn on its agent. Change the frequency under **Edit plan → Schedule** and confirm **Next backup** refreshes. Observe the tray icon during a backup, restore an earlier point into a fresh directory, and compare the restored bytes. Confirm the same snapshots appear in the CLI. Use **Activity → Copy logs** and paste the report into a text editor. For Parallels, the [Windows input helper](../tests/gui-windows-input.ps1) can send input to the installed window from the interactive guest session. Take a screenshot with `prlctl capture <vm> --file <image>` before selecting coordinates relative to the window's client area.

The [screenshot gallery](screenshots/README.md) describes the documentation renderer and its sample data. The renderer runs without a display server. Native installation, notification delivery and tray behavior should be checked in a real desktop session.

## Recovery release checks

The recovery workflow runs a process interruption test using the candidate CLI on Windows, macOS and Linux. To reproduce it locally, point `SOVREL_TEST_RESTORE_CLI` to the absolute path of a test CLI built from this checkout, then run `go test -count=1 -timeout=5m -v -run '^TestRestoreProcessDeath$' ./internal/app`. Allow at least 512 MiB of temporary space. Only the restore subprocess started by the test is terminated.

The test backs up 64 MiB of random data, interrupts an offline restore partway through the file, creates a newer point and resumes with `latest`. It checks the original SHA-256, unchanged source, removal of temporary plaintext, informational progress and a full verification with a restore drill. Separate tests in `internal/maint` simulate a write split inside a chunk, two partial files left by repeated interruptions, an interruption after publication and altered data.

The [recovery workflow](../.github/workflows/recovery.yml) runs on pull requests, twice a week, on demand and before main prereleases and tagged releases. On Linux, macOS and Windows it verifies signed archives for the two most recent stable versions, creates temporary backups, replaces the CLI and desktop pair, verifies and restores the data, compares the bytes and rolls back both executables. This checks the update mechanism separately from the native installers.

The Windows job exercises an interrupted SMB connection and a VSS backup of a locked file with DACL restoration. The Linux job uses disposable RustFS buckets for a dropped S3 upload and governance retention, then imports valid and invalid MariaDB dumps without networking. Run these tests only on isolated fixtures. A passing MariaDB test does not certify every MySQL variant or application schema.

The Go suite covers manifest pagination, missing pages blocking retention, stale pack hints after compaction, partial snapshots, read-only directory cleanup, scheduled drills and protection deadlines. Run `go test -race ./...` on a supported build host.
