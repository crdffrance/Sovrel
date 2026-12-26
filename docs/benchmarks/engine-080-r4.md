# Sovrel 0.8.0-beta.4 • restore performance and resource use

On one million small files, median restore time dropped from 31.87 to 26.84 seconds and median peak memory fell by 45%. Fresh 100,000-file restores also improved. Retained Btrfs copies still show variable latency. See the separate reader orders before interpreting the aggregate.

The [raw results](engine-080-r4.csv) include both reader hashes, timings, peak resident memory, CPU time and the number of files independently checked. The reference is v0.7.1 at 335942f. The local candidate builds on the [Beta 3 comparison](engine-080-r3.md). No release, service replacement or format migration was performed.

## Changes

- During a long upload, unchanged file hints survive successive cache checkpoints. When a pack is verified, Sovrel can store the changed rows against the authenticated base. The final hint remains recoverable from the local database. No checkpoint, pack verification or required sync is skipped.
- An in-flight console status write can now finish independently of CLI backup callbacks. At most one sample is pending. The transition to commit waits for the writer so a late sample cannot replace the final phase.
- For large, ordered trees of small single-chunk files on Linux amd64 and arm64, full restore keeps the complete binary chunk IDs, names, sizes, timestamps and permissions in compact directory records. It verifies every size against an authenticated index before publication. Publication retains the normal private staging, file and directory syncs, identity checks and exclusive renames.
- Unordered entries, extended attributes, links, name remapping, a resumed operation or an unsuitable filesystem cause a return to the ordinary restore path. Changing layout mid-manifest expands the exact preceding entries before normal validation continues.
- On all platforms, selective restore stores common prefixes of skipped names once per sequence. If a link or a change in ordering requires the complete namespace, the names are reconstructed before the remaining checks.

## Repeated cache writes

The same fixture was run three times on each revision. Two unresolved file hints in one page were filled one at a time with six cache checkpoints. The table counts the encrypted payload supplied to SQLite. Physical device writes also include SQLite pages, its journal and filesystem metadata.

| Version | Base bytes | Delta bytes | Total bytes |
| --- | ---: | ---: | ---: |
| v0.7.1 | 93,135 | 0 | 93,135 |
| Beta 4 | 18,627 | 636 | 19,263 |

This is a 79.3% reduction for that repeated write pattern. The test checks each lookup after the intermediate commits. To repeat on v0.7.1, copy `TestHintRepeatedCheckpoint` from `internal/engine/hint_pages_test.go`, log `c.timing.hintBytes` and `c.timing.deltaBytes` after the last commit and omit the assertion on the new write counts. Keep all the readback checks.

## Test environment

Linux ARM64 containers on the same host used four CPUs, 5,400 MiB memory and no network. Btrfs used disposable volumes. OverlayFS used disposable container layers. All restore timings below use local storage.

## Procedure

Each generator invocation creates one AES-256-GCM local repository, then modifies 1% of its files. The directory width is 1,024. Full restores use the second snapshot. Each timed command includes the CLI startup, namespace checks, repository reads, writes, metadata and syncs. Separate checks count files and directories, reject symlinks, compare each byte to deterministic test data and check mode, owner, group, modification time and link count. Those checks and any cleanup run outside the timed command.

In the 100,000-file series, each file holds 2 KiB. The paired comparisons use four rounds per reader in ABBA followed by BAAB order. Each round includes full verification, an older single file, a directory and the entire changed point. The 1,000,000-file test uses 32 bytes per file and two full restores per reader in ABBA order. These are small-file workloads. They do not measure large-file, VPN or S3 throughput.


The one-copy series uses the same repository for both readers, but removes each verified output before the next run. The fresh volume and fresh layer series create a new container, source tree, repository and destination for each measurement. Each version writes and restores its own point in those two series. OS caches stay enabled throughout. All timings below are medians. CPU time is user plus system time reported by the child process. The CSV keeps run order and the full set of observations, including the slowest runs.

## Full restores and a separate resume control

| Full restore | Runs per reader | v0.7.1 | Beta 4 | Time change | CPU v0.7.1 | CPU Beta 4 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Btrfs, retained | 8 | 4.318 s | 3.988 s | -7.7% | 2.927 s | 2.340 s |
| OverlayFS, retained | 8 | 6.308 s | 3.909 s | -38.0% | 4.454 s | 2.715 s |
| Btrfs, fresh volume | 4 | 3.959 s | 3.749 s | -5.3% | 2.559 s | 2.037 s |
| OverlayFS, fresh layer | 4 | 3.123 s | 3.034 s | -2.9% | 2.175 s | 2.095 s |
| Btrfs, mixed modes | 4 | 3.835 s | 3.361 s | -12.4% | 2.883 s | 1.993 s |
| Btrfs, one copy | 4 | 3.930 s | 3.235 s | -17.7% | 2.125 s | 1.891 s |
| OverlayFS, one copy | 4 | 4.149 s | 3.878 s | -6.5% | 2.548 s | 2.521 s |
| Btrfs, one million | 2 | 31.872 s | 26.844 s | -15.8% | 23.842 s | 18.092 s |
| Resume, mixed modes | 1 | 9.846 s | 5.548 s | -43.7% | 6.443 s | 3.714 s |

The table below keeps the two reader orders separate for the retained series. A positive change means more time.

| Full restore, first reader | Runs per reader | v0.7.1 | Beta 4 | Time change | CPU v0.7.1 | CPU Beta 4 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Btrfs, Beta 4 | 4 | 3.970 s | 3.988 s | +0.4% | 2.659 s | 2.340 s |
| Btrfs, v0.7.1 | 4 | 5.620 s | 6.314 s | +12.3% | 3.980 s | 2.783 s |
| OverlayFS, v0.7.1 | 4 | 4.622 s | 3.711 s | -19.7% | 3.799 s | 2.500 s |
| OverlayFS, Beta 4 | 4 | 6.968 s | 4.378 s | -37.2% | 4.751 s | 3.065 s |

## Other operations

Median wall time across the retained and fresh-volume or fresh-layer series, in seconds. Each comparison uses the same set of runs for both versions.

| Filesystem | Operation | Runs per reader | v0.7.1 | Beta 4 | Change |
| --- | --- | ---: | ---: | ---: | ---: |
| Btrfs, retained | Full verification | 8 | 0.3795 s | 0.3474 s | -8.4% |
| Btrfs, retained | One file | 8 | 0.0812 s | 0.0762 s | -6.1% |
| Btrfs, retained | One folder | 8 | 0.1584 s | 0.1592 s | +0.5% |
| OverlayFS, retained | Full verification | 8 | 0.3455 s | 0.3339 s | -3.4% |
| OverlayFS, retained | One file | 8 | 0.0716 s | 0.0698 s | -2.4% |
| OverlayFS, retained | One folder | 8 | 0.1514 s | 0.1407 s | -7.1% |
| Btrfs, fresh volume | Full verification | 4 | 0.3237 s | 0.3377 s | +4.3% |
| Btrfs, fresh volume | One file | 4 | 0.0734 s | 0.0763 s | +4.0% |
| Btrfs, fresh volume | One folder | 4 | 0.1608 s | 0.1512 s | -6.0% |
| OverlayFS, fresh layer | Full verification | 4 | 0.3019 s | 0.2977 s | -1.4% |
| OverlayFS, fresh layer | One file | 4 | 0.0725 s | 0.0725 s | +0.0% |
| OverlayFS, fresh layer | One folder | 4 | 0.1326 s | 0.1370 s | +3.4% |

## Interpretation

- For one million files, v0.7.1 took 32.1112 and 31.6322 seconds. Beta 4 took 28.4916 and 25.1960 seconds. Median peak memory fell from 806.4 to 443.8 MiB and CPU time fell by 24.1%. All four restores matched on disk. Two runs per binary do not characterize tail latency.
- Retaining old destination trees creates substantial noise. On Btrfs the two reader orders separately show Beta 4 taking 0.4% and 12.3% longer, even though its pooled median is lower. The candidate was faster in four of eight adjacent pairs, used less CPU in seven and had lower peak memory in all eight. One pair took more than twice as long. A pooled median alone would overstate the improvement. The separate fresh-volume and one-copy timings are useful controls.
- The full verification on a fresh Btrfs volume took an extra 14 ms and the single file took an extra 3 ms. The single directory on a fresh OverlayFS layer took an extra 4 ms. This run does not establish a uniform speedup across filesystems and operations.
- The interruption trials started with 1,024 published files each. The v0.7.1 trial had 2,425 staging entries and Beta 4 had 2,587. Both resumed to 100,000 identical files. Only one sample per reader was taken, so do not project its time change onto other workloads.
- Including the Btrfs repeat below, the comparison covers 92 full restorations, 90 file restorations, 90 directory restorations, two resumed restorations and 93 full verifications. All 13,092,250 file comparisons succeeded. That figure counts repeated checks of the same fixtures.

### Btrfs repeat

After the first two retained Btrfs series, we repeated both reader orders, keeping all the original observations. The same 100,000-file command ran first with v0.7.1 as the writer and then with Beta 4. Each median covers four runs per binary.

| First reader | v0.7.1 | Beta 4 | Time change | CPU v0.7.1 | CPU Beta 4 |
| --- | ---: | ---: | ---: | ---: | ---: |
| v0.7.1 | 5.541 s | 5.308 s | -4.2% | 4.147 s | 3.461 s |
| Beta 4 | 3.329 s | 3.358 s | +0.9% | 2.323 s | 1.917 s |

Across all four retained Btrfs series, pairing neighboring restore runs within each ABBA or BAAB block gives 16 pairs. Median paired changes were +1.1% wall time, -14.2% CPU time and -22.4% peak memory. The candidate used less memory in every pair and less CPU in 15 pairs, but finished sooner in only seven pairs. Treat the wall-time difference on retained Btrfs copies as unresolved.

## Validation

- Linux ARM64 passed 272 maintenance tests and subtests with large fixtures, including an actual full-volume failure in a 4 MiB tmpfs. The compact path was tested with cancellation, changed data, replacement, extra entries, write and sync failures, a publication collision, mixed permissions and a 65,536-file resume. The leaf checks also ran twice as a non-root user.
- Windows 11 ARM64 in Parallels ran the packaged CLI against private test repositories in AES-256-GCM, XChaCha20-Poly1305 and encryption-off modes. The process-interruption test resumed a restore interrupted after 8,452,455 bytes. The engine tested selective reads from 1,048,576 entries and full verification of three million-entry snapshots. The original compact fixture inherited Windows user and group IDs of -1. It now supplies explicit Linux IDs and still tests rejection of invalid ownership. The unprivileged session skipped the linked-ancestor check. It passed separately in a disposable Windows system-only test directory, with no change to the user's privileges. No Windows service was installed.
- macOS passed `go vet ./...`, `go test -count=1 ./...` with scale fixtures, the packaged CLI recovery and process-death tests, and targeted race runs. The tests included the desktop Go package. No manual GUI interaction was part of these measurements.
- Linux passed targeted race tests, packaged CLI recovery and the CLI process-death test. On both Linux and macOS the CLI compatibility script ran against v0.7.1 with all three encryption settings. The Linux amd64 and Windows amd64 CLI binaries also cross-compiled. Timings apply only to Linux ARM64.
- The Linux engine passed 213 tests and subtests, then ran six further checks as an unprivileged user. These covered cache growth, permissions, 44,374,741 synthetic change records, 1,048,576 directory names and two generations of a 1 GiB file with SHA-256 readback. The change-record test is distinct from restoring that many files.
- Rebuilding the Linux ARM64 candidate produced the same SHA-256 as the measured binary. No live repository write was part of this comparison.

## Reproduce

Use the same four-worker limit, a fresh empty private directory for each series, and trusted absolute paths to the CLIs. Run the following on each filesystem. The first CLI writes the fixture. Both read that repository. Use a new directory for every command, including repeats.

```sh
python3 tests/benchmark-million.py "$scratch" "$writer" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$reader" --balanced-readers
python3 tests/benchmark-million.py "$other" "$reader" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$writer" --balanced-readers --temporary-restores
python3 tests/benchmark-million.py "$large" "$candidate" --files 1000000 --size 32 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$reference" --temporary-restores
python3 tests/benchmark-million.py "$resume" "$candidate" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --mixed-permissions --interrupt-restore --interrupt-with "$reference" --resume-compare "$reference"
```

For the retained series, repeat the first command on another empty tree with the reader and writer exchanged. The initial writer is Beta 4 for Btrfs and v0.7.1 for OverlayFS. For the mixed-mode series start with v0.7.1 and add `--mixed-permissions` to the first command on Btrfs. The last two commands run on Btrfs.

For each fresh run use the following command on a new Btrfs volume or in a new container layer with `binary` as both writer and reader. Use ABBA followed by BAAB. A is v0.7.1 for Btrfs and Beta 4 for OverlayFS.

```sh
python3 tests/benchmark-million.py "$fresh" "$binary" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore
```

By default the harness retains every restored tree. `--temporary-restores` creates a new private subdirectory for each restore, verifies it and releases it before the next trial. It cannot be combined with interruption. `--mixed-permissions` rotates file modes 0600, 0640, 0644 and 0400. Use only disposable data. The interruption command stops only children it created for the test. The original host and production services are never targets of these commands.
