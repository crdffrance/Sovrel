# Sovrel 0.8.0-beta.3 • full restore comparison

Beta 3 restored a million small files in 28.21 seconds compared with 29.70 seconds on v0.7.1. The advantage depends on the workload. On a new Btrfs volume with 100,000 files, Beta 3 was 100 ms slower. Retaining previous copies also produced slower series. Keep this candidate in local testing.

This local comparison separates a restore into an empty directory from [resuming an interrupted operation](engine-080-r2.md). The reference uses the v0.7.1 source tree at 335942f. The [measurements](engine-080-r3.csv) include the version and SHA-256 of every reader. They cover Linux ARM64 containers with four CPUs, 5,400 MiB of memory and no network. Btrfs and OverlayFS use the same physical host.

## Changes and invariants

- Only a resume needs to check whether individual files in an eligible directory already exist. Fresh restores avoid that extra lookup. Reused files and partial slots still require authentication.
- A newly created private file without extended attributes may already have the requested owner, group and mode. Linux uses the mandatory post-timestamp descriptor stat to check all three. If any value differs, it applies the standard metadata path and records the final identity again. Other modes and files with extended metadata continue through the standard path.
- Each directory uses one bounded descriptor array. It closes the slots opened by the current batch, including incomplete batches, and clears them before reuse. No increase to the open-file budget is required.
- The reader retains authenticated pack reads, size checks, per-file sync, directory sync, staging membership checks, inode and change-time checks, and publication without replacement. The snapshot format, marker format and encryption settings are unchanged.

## Procedure

Each generator invocation creates one AES-256-GCM local repository, then modifies 1% of its files. The directory width is 1,024. Full restores use the second snapshot. Each timed command includes the CLI startup, namespace checks, repository reads, writes, metadata and syncs. Separate checks count files and directories, reject symlinks, compare each byte to deterministic test data and check mode, owner, group, modification time and link count. Those checks and any cleanup run outside the timed command.

In the 100,000-file series, each file holds 2 KiB. The paired comparisons use four rounds per reader in ABBA followed by BAAB order. Each round includes full verification, an older single file, a directory and the entire changed point. The 1,000,000-file test uses 32 bytes per file and two full restores per reader in ABBA order. These are small-file workloads. They do not measure large-file, VPN or S3 throughput.


The one-copy series uses the same repository for both readers, but removes each verified output before the next run. The fresh volume and fresh layer series create a new container, source tree, repository and destination for each measurement. Each version writes and restores its own point in those two series. OS caches stay enabled throughout. All timings below are medians. CPU time is user plus system time reported by the child process. The CSV keeps run order and the full set of observations, including the slowest runs.

## Full restores and a separate resume control

| Full restore | Runs per reader | v0.7.1 | Beta 3 | Time change | CPU v0.7.1 | CPU Beta 3 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Btrfs, retained | 8 | 4.404 s | 4.201 s | -4.6% | 2.304 s | 2.152 s |
| OverlayFS, retained | 8 | 4.672 s | 5.030 s | +7.7% | 3.416 s | 3.297 s |
| Btrfs, fresh volume | 4 | 2.910 s | 3.010 s | +3.4% | 1.809 s | 1.706 s |
| OverlayFS, fresh layer | 4 | 3.640 s | 3.395 s | -6.7% | 2.205 s | 2.325 s |
| Btrfs, mixed modes | 4 | 3.705 s | 3.608 s | -2.6% | 2.336 s | 2.510 s |
| Btrfs, one copy | 4 | 3.480 s | 2.847 s | -18.2% | 2.032 s | 1.670 s |
| OverlayFS, one copy | 4 | 3.833 s | 2.921 s | -23.8% | 2.463 s | 1.875 s |
| Btrfs, one million | 2 | 29.697 s | 28.214 s | -5.0% | 20.310 s | 19.121 s |
| Resume, mixed modes | 1 | 6.526 s | 6.194 s | -5.1% | 4.231 s | 4.234 s |

The table below keeps the two reader orders separate for the retained series. A positive change means more time.

| Full restore, first reader | Runs per reader | v0.7.1 | Beta 3 | Time change | CPU v0.7.1 | CPU Beta 3 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Btrfs, Beta 3 | 4 | 3.741 s | 4.201 s | +12.3% | 1.970 s | 2.152 s |
| Btrfs, v0.7.1 | 4 | 4.613 s | 5.397 s | +17.0% | 2.528 s | 3.180 s |
| OverlayFS, v0.7.1 | 4 | 4.810 s | 5.204 s | +8.2% | 3.092 s | 3.403 s |
| OverlayFS, Beta 3 | 4 | 4.537 s | 4.870 s | +7.3% | 3.569 s | 3.203 s |

## Other operations

Median wall time across the retained and fresh-volume or fresh-layer series, in seconds. Each comparison uses the same set of runs for both versions.

| Filesystem | Operation | Runs per reader | v0.7.1 | Beta 3 | Change |
| --- | --- | ---: | ---: | ---: | ---: |
| Btrfs, retained | Full verification | 8 | 0.3182 s | 0.3068 s | -3.6% |
| Btrfs, retained | One file | 8 | 0.0763 s | 0.0758 s | -0.7% |
| Btrfs, retained | One folder | 8 | 0.1382 s | 0.1440 s | +4.2% |
| OverlayFS, retained | Full verification | 8 | 0.3789 s | 0.3469 s | -8.4% |
| OverlayFS, retained | One file | 8 | 0.0799 s | 0.0771 s | -3.4% |
| OverlayFS, retained | One folder | 8 | 0.1568 s | 0.1508 s | -3.8% |
| Btrfs, fresh volume | Full verification | 4 | 0.2956 s | 0.2943 s | -0.4% |
| Btrfs, fresh volume | One file | 4 | 0.0690 s | 0.0666 s | -3.5% |
| Btrfs, fresh volume | One folder | 4 | 0.1326 s | 0.1392 s | +5.0% |
| OverlayFS, fresh layer | Full verification | 4 | 0.2856 s | 0.3083 s | +7.9% |
| OverlayFS, fresh layer | One file | 4 | 0.0747 s | 0.0728 s | -2.7% |
| OverlayFS, fresh layer | One folder | 4 | 0.1390 s | 0.1524 s | +9.7% |

## Interpretation

- On fresh Btrfs volumes the median gap to the reference in this run was 3.4% or 100 ms. The two ranges overlap (2.62–3.19 s for v0.7.1, 2.68–3.29 s for Beta 3). The [Beta 2 campaign](engine-080-r2.md) reported a 32.7% gap in this setup. Absolute elapsed times for the reference also changed between campaigns. These observations cannot isolate a release-to-release effect.
- For one million files the individual v0.7.1 times were 29.0166 and 30.3772 seconds. Beta 3 took 28.0049 and 28.4223 seconds. Its median CPU time fell by 5.9%. Its median peak resident size rose from 775.0 to 813.6 MiB. Two observations per reader cannot establish a typical tail latency or memory ceiling.
- With all outputs retained, the Btrfs pooled median reverses the direction of both per-series comparisons. Both series separately favored v0.7.1. OverlayFS also had a slower median with Beta 3 in each retained series. A single pooled percentage would obscure this variability. There is still a risk of slower repeated restores under filesystem pressure.
- Both mixed-mode resumes started with the v0.7.1 CLI and 1,024 files already published. There were 2,689 staging entries in the reference run and 2,776 in the candidate run. Both finished with 100,000 matching files. The different interruption positions and single comparison make this a compatibility check.
- On Btrfs the median for `BenchmarkLeafMetadata` over five 750 ms samples fell from 1,081 ns to 482.9 ns per operation. This isolates only metadata calls on an open, private file. It excludes creation, content writes and syncs. An experimental overlap of writes and syncs failed to show a consistent benefit and was left out.

## Validation

Across both readers, the harness checked 226 restore outputs and 11,475,850 file instances, counting repeated copies. The totals cover 76 full restores, two resumes, 74 folder restores and 74 single-file restores. All comparisons matched. The CLIs also completed 77 full verifications.

- Linux ARM64 passed 253 maintenance tests and subtests with a real out-of-space write on a disposable 4 MiB tmpfs, permissions, extended attributes, collisions, changed data, cancellation, interrupted staging and the existing file identity checks. One macOS-specific test was skipped on Linux. Scale cases included a selective namespace of 1,048,576 entries, 365-day history and verification of three million-entry snapshots.
- The leaf tests ran twice more as an unprivileged user, excluding the case that requires root to change a file's group. Linux and macOS passed targeted Go race tests. A repeat build of the Linux ARM64 CLI was byte-identical to the timed binary.
- The macOS run passed `go vet ./...`, `go test -count=1 ./...` with scale fixtures and the packaged recovery matrix. The first attempt passed a directory as the test executable. The entire suite was rerun with the binary path.
- Linux and macOS ran packaged recovery plus `tests/cli-platform-e2e.sh` against v0.7.1 using AES-256-GCM, XChaCha20-Poly1305 and encryption off. The candidate restored the old point and the previous CLI verified and restored the new point.
- Linux amd64 and Windows amd64 and arm64 CLIs were cross-compiled. The new directory optimization only runs on Linux amd64 and arm64. These measurements do not cover a physical Linux disk, Windows execution, S3, or a VPN. No production service was used or updated.
## Reproduce

Use the same four-worker limit, a fresh empty private directory for each series, and trusted absolute paths to the CLIs. Run the following on each filesystem. The first CLI writes the fixture. Both read that repository. Use a new directory for every command, including repeats.

```sh
python3 tests/benchmark-million.py "$scratch" "$writer" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$reader" --balanced-readers
python3 tests/benchmark-million.py "$other" "$reader" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$writer" --balanced-readers --temporary-restores
python3 tests/benchmark-million.py "$large" "$candidate" --files 1000000 --size 32 --width 1024 --workers 4 --full-verify --full-restore --restore-compare "$reference" --temporary-restores
python3 tests/benchmark-million.py "$resume" "$candidate" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore --mixed-permissions --interrupt-restore --interrupt-with "$reference" --resume-compare "$reference"
```

For the retained series, repeat the first command on another empty tree with the reader and writer exchanged. The initial writer is Beta 3 for Btrfs and v0.7.1 for OverlayFS. For the mixed-mode series start with v0.7.1 and add `--mixed-permissions` to the first command on Btrfs. The last two commands run on Btrfs.

For each fresh run use the following command on a new Btrfs volume or in a new container layer with `binary` as both writer and reader. Use ABBA followed by BAAB. A is v0.7.1 for Btrfs and Beta 3 for OverlayFS.

```sh
python3 tests/benchmark-million.py "$fresh" "$binary" --files 100000 --size 2048 --width 1024 --workers 4 --full-verify --full-restore
```

By default the harness retains every restored tree. `--temporary-restores` creates a new private subdirectory for each restore, verifies it and releases it before the next trial. It cannot be combined with interruption. `--mixed-permissions` rotates file modes 0600, 0640, 0644 and 0400. Use only disposable data. The interruption command stops only children it created for the test. The original host and production services are never targets of these commands.
