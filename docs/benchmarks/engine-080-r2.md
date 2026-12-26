# Sovrel 0.8.0-beta.2 • restoring large trees

These [raw measurements](engine-080-r2.csv) cover the CLI on a local Linux ARM64 container with four CPUs, 5,400 MiB of memory and no network. The reference build uses the v0.7.1 source tree at 335942f. [Beta 1](engine-080.md) provides the previous measurements. The workloads use synthetic data, AES-256-GCM, four workers, folders of 1,024 files and a second backup with 1% of files changed.

## What changed

Previously an interruption disabled directory batching across the entire destination. On Linux amd64 and arm64 the reader can now batch untouched folders after checking the restore marker and existing files. Published files, partial slots and interrupted folders still go through recovery checks. A failed lookup of a staging path other than absence disqualifies that folder. Existing limits for workers, memory and open files still apply. The shared cache holds at most 2,048 chunks and 4 MiB. On resume, an overflow can require fetching and authenticating the affected packs again.

Each file is still synced. The reader checks inode identity, change time, size, link count and directory membership before publishing a folder without replacement. The snapshot format and marker format are unchanged. Other systems retain their existing restore paths.

## Two interrupted restores of the same million-file snapshot

Each file held 32 bytes. The first backup took 14.33 s, the unchanged backup 3.01 s and the 1% edit 6.02 s. Full verification took 4.17 s. These results primarily measure filesystem and metadata costs. The input contains only about 30.5 MiB of file data.

The harness interrupted the v0.7.1 offline reader twice in separate private folders and checked the authenticated snapshot selection on resume. The reference reader ran first. Command timings exclude the separate byte comparison.

| Measurement | v0.7.1 | Beta 2 |
| --- | ---: | ---: |
| Published before interruption | 2,048 | 1,024 |
| Staged at interruption | 1,805 | 3,101 |
| Resume elapsed | 68.9842 s | 42.2530 s |
| CPU time | 76.0363 s | 36.7067 s |
| Peak resident memory | 925,284 KiB | 778,348 KiB |
| Files matched after resume | 1,000,000 | 1,000,000 |

Elapsed time fell by 38.7% and CPU time by 51.7% in this pair. The two interruptions occurred at slightly different positions. Reader order, filesystem caches and disk contention can affect a single comparison. These results do not predict large-file transfer rates, remote storage performance or the time to restore a production server.

Four additional interrupted runs used 100,000 files of 2 KiB, each with a fresh repository. The order was Beta 2, reference, reference, Beta 2. Mean resume time was 6.41 s for Beta 2 and 7.82 s for the reference. All four byte comparisons passed. The ranges overlap.

## Restore to an empty destination

Each of three fresh repositories held 100,000 files of 2 KiB. Each round restored a file from the original point and a directory and the full tree from the edited point. A full verification preceded these restores. Each reader occupied each position exactly once across the three six-round series. The table shows median wall time over six observations per reader. All 54 comparisons passed.

| Operation | v0.7.1 | Beta 1 | Beta 2 |
| --- | ---: | ---: | ---: |
| Full verification | 411.4 ms | 336.2 ms | 313.3 ms |
| One file | 78.5 ms | 72.4 ms | 72.4 ms |
| One directory | 152.5 ms | 139.7 ms | 150.4 ms |
| Complete tree | 4.565 s | 4.011 s | 5.734 s |

The complete-tree median on the OverlayFS container layer was 25.6% longer with Beta 2 than v0.7.1. The slowest run occupied the third position in each series, once per binary. Full restore times ranged from 3.22 to 13.21 s for v0.7.1 and from 3.04 to 10.15 s for Beta 2. Disk and scheduler variance make the change hard to attribute.

An instrumented 100,000-file Beta 1 restore took 3.54 s. Of this, 3.39 s went to folder publication. We also tried two writers with larger sync groups and a double buffer overlapping writes and syncs. Neither produced a convincing improvement, so the existing synchronous publication checks and descriptor limits remain in use.

## Dedicated Btrfs volume

A second comparison used the same encrypted repository for eight restores on an anonymous Btrfs volume. Each round kept its own output. The sequence was Beta 2, reference, reference, Beta 2, reference, Beta 2, Beta 2, reference. All 24 byte comparisons passed. The `volume` rows show the timings.

| Median elapsed | v0.7.1 | Beta 2 |
| --- | ---: | ---: |
| Full verification | 333.3 ms | 332.2 ms |
| One file | 67.5 ms | 76.3 ms |
| One directory | 141.4 ms | 139.0 ms |
| Complete tree | 3.545 s | 4.959 s |

The full-restore median was 39.9% longer. The slowest run took 10.22 s on the reference. The fastest took 2.72 s on Beta 2. This was a separate volume inside the same local Docker environment.

## One fresh Btrfs volume per run

For a separate control, each of eight runs created and read its own encrypted repository on a new anonymous volume. The reference and Beta 2 alternated in ABBA followed by BAAB order. This avoids accumulating copies in a single filesystem tree, while introducing variation between repositories and container launches. The `fresh` rows include all eight runs.

| Median elapsed | v0.7.1 | Beta 2 |
| --- | ---: | ---: |
| Full verification | 397.0 ms | 466.8 ms |
| One file | 85.0 ms | 96.2 ms |
| One directory | 173.6 ms | 213.8 ms |
| Complete tree | 3.827 s | 5.081 s |

The median full restore took 32.7% longer, with 3.72 CPU seconds versus 2.80. The slower median persisted even with a fresh destination volume for each run. Accumulated output alone does not explain the difference. Keep the candidate in local testing. The next comparison should isolate file creation, metadata operations and sync waits per writer on a quiet dedicated Linux disk.

Across the seven reported series, 118 comparisons matched 5,839,975 restored file instances across all readers. Repeated copies count separately. The table includes exploratory interrupted runs in their own series. No published snapshot or production backup was modified.

## Validation

- Linux ARM64 passed the maintenance suite with a real out-of-space write on a disposable 4 MiB tmpfs, retention histories up to 365 days, selective lookup over 1,048,576 entries, the large ledger and verification of three million-entry snapshots. The Mac-only temporary-path test was skipped there.
- The resume tests cover complete files, staged directories, a partial slot, a second interruption, changed bytes, a stale staging link and the shared-cache limit. Targeted Go race checks passed on Linux and macOS.
- macOS passed `go vet ./...`, `go test -count=1 ./...` with large fixtures and the packaged recovery matrix. The CLI compatibility script ran against v0.7.1 for AES-256-GCM, XChaCha20-Poly1305 and encryption off.
- The Windows amd64 and arm64 CLIs and Linux amd64 CLI were cross-compiled. Windows was not run. No production host, VPN or S3 service was used in this round.

## Reproduce the measurements

Use a private empty scratch directory per run. Set `base`, `first` and `candidate` to the absolute paths of the 0.7.1, Beta 1 and Beta 2 CLIs. The first command deliberately stops only its disposable offline children. The data generator keeps its test trees, so budget space for all copies. Timing lines report the executable digest, version, elapsed and CPU times, peak memory and block counts. A successful comparison produces a separate count of matching files.

```sh
python3 tests/benchmark-million.py "$scratch" "$candidate" --workers 4 --files 1000000 --size 32 --width 1024 --full-verify --full-restore --interrupt-restore --interrupt-with "$base" --resume-compare "$base"
python3 tests/benchmark-million.py "$scratch1" "$candidate" --workers 4 --files 100000 --size 2048 --width 1024 --full-verify --full-restore --reader-matrix "$base" "$first"
python3 tests/benchmark-million.py "$scratch2" "$first" --workers 4 --files 100000 --size 2048 --width 1024 --full-verify --full-restore --reader-matrix "$candidate" "$base"
python3 tests/benchmark-million.py "$scratch3" "$base" --workers 4 --files 100000 --size 2048 --width 1024 --full-verify --full-restore --reader-matrix "$first" "$candidate"
python3 tests/benchmark-million.py "$scratch_on_btrfs" "$candidate" --workers 4 --files 100000 --size 2048 --width 1024 --full-verify --full-restore --restore-compare "$base" --balanced-readers
```

The `resumes` rows use the first command with 100,000 files of 2 KiB and no `--resume-compare`. Choose the CLI for each run in the stated order. The `paired1m` rows use the first command as written. The `cold1`, `cold2` and `cold3` labels mean an empty restore destination. The operating system's filesystem caches were left intact.

The `fresh` rows use the last command without `--restore-compare` or `--balanced-readers`. Use a new Btrfs volume per run with the chosen binary as both writer and reader. Alternate the reference and Beta 2 in ABBA then BAAB order. Only the `volume`, `cold1`, `cold2`, `cold3` and `fresh` series include separate content check timings. The interruption series records the number matched.
