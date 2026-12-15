# Reproduce the tests

[README](../README.md) · [Desktop guide](desktop.md) · [CLI operations](cli.md) · [Repositories](repositories.md)

Use the Go version in [go.mod](../go.mod). For a Linux build with UI tests, install the OpenGL, X11, Wayland and xkbcommon development libraries used by the [build workflow](../.github/workflows/build.yml). `make release` builds Linux amd64 and arm64 CLI binaries under `dist/` and writes `SHA256SUMS` for those local builds. The [desktop workflow](../.github/workflows/desktop.yml) covers Windows and macOS packaging, native startup and installers. Its Linux job covers the native desktop build.

To rerun a failed tagged release, rerun its existing Actions job. To dispatch the workflow again, select the version tag itself with `gh workflow run release.yml --ref vX.Y.Z`. The builds use the commit selected by the GitHub event. The release workflow checks that the tag points to that commit and is reachable from `main`.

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

## Schedule changes and activity export

```sh
go test -mod=readonly -count=1 -run '^(TestAgentReloadsScheduleWhileIdle|TestScheduledBackupStatusShowsRetry|TestDaemonRetriesFromFailureCompletion)$' ./internal/app
go test -mod=readonly -count=1 -run '^(TestPlanScheduleSavesAutomatically|TestCopyActivityLogs|TestTrayCancelActionTargetsTheActiveBackup)$' ./cmd/sovrel-gui
```

These tests exercise live agent reloads, pausing and resuming a plan, retry status, automatic saves in the plan editor, clipboard export across plans, and the tray cancellation action. They use local fixtures and the desktop test driver.

## Installed agents

Release jobs use the native scheduler on Windows, macOS and Linux. Each job creates a disposable plan, enables its cadence, verifies two points produced by the background agent with the desktop closed, and restores both byte-for-byte. The older point is restored with the offline recovery identity and fingerprint. The test also checks that a paused plan produces no snapshot.

To run the same test against a disposable supervisor profile, point `SOVREL_AGENT_TEST_CONFIG` at its base configuration path and `SOVREL_AGENT_TEST_CLI` at the matching CLI. The test creates a temporary named plan next to the base configuration.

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

The [recovery workflow](../.github/workflows/recovery.yml) runs twice a week, on demand and before main prereleases and tagged releases. On Linux, macOS and Windows it verifies signed archives for the two most recent stable versions, creates temporary backups, replaces the CLI and desktop pair, verifies and restores the data, compares the bytes and rolls back both executables. This checks the update mechanism separately from the native installers.

The Windows job exercises an interrupted SMB connection and a VSS backup of a locked file with DACL restoration. The Linux job uses disposable RustFS buckets for a dropped S3 upload and governance retention, then imports valid and invalid MariaDB dumps without networking. Run these tests only on isolated fixtures. A passing MariaDB test does not certify every MySQL variant or application schema.

The Go suite covers manifest pagination, missing pages blocking retention, stale pack hints after compaction, partial snapshots, read-only directory cleanup, scheduled drills and protection deadlines. Run `go test -race ./...` on a supported build host.
