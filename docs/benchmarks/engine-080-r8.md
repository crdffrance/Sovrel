# Sovrel 0.8.0-beta.8 restore and inventory checks

This comparison uses the [same workloads as Beta 7](engine-080-r7.md). The reference is the v0.7.1 source tree at 335942f. The [timings](engine-080-r8.csv) identify each executable by SHA-256. These are local Linux tests with synthetic data. They do not measure an S3 upload or a production recovery.

## What changed

**Btrfs**. With at least 65,536 files in eligible directories, four workers and enough CPU, memory and open descriptors, the Linux reader now assigns two directories at a time to large, ordered single-chunk trees on Btrfs. It uses full 256-file sync batches even when the average file is larger than 512 bytes. For those larger averages, one writer prepares each directory. The smaller files retain paired staging. A directory with 1,024 files requires four batches in place of eight. Each file still has its own full sync, and there are at most 512 staged file descriptors. File contents, metadata, directory membership, identity checks and exclusive publication are unchanged. Other filesystems keep the previous scheduling policy.

**Live source trees**. A file count may be taken while other processes are adding and removing files. A previously saved inventory may also be out of date. The scanner already saved the actual totals for a future run. The display could keep using the old estimate while the last uploads were still being checked. The completed scan now updates progress for the current run, suppresses the obsolete scan ETA and reports a different file count when one was available. A partial scan preserves the earlier reference. Success still requires the repository commit.

## Comparison

The Linux ARM64 containers ran offline with four CPUs, 5,400 MiB of memory and a fresh Btrfs volume per series. The CLI used four workers and AES-256-GCM. Each writer saved a new tree, an unchanged copy and another point with 1% of the files changed. The readers read the same repository in each series. The harness independently verified the restored paths, counts, file bytes, permissions, timestamps, owners, groups and link counts. Generation, independent comparisons and cleanup ran outside the CLI timer.

For 100,000 files of 2 KiB, each series ran ABBA then BAAB, where A is the repository writer and B the other executable. The reference wrote series A and C and the candidate wrote B and D. The four retained series kept all copies on the same volume. In two additional series the harness removed each copy after checking it. The one-million-file workload used 32-byte files, released each copy and ran in ABBA order with the candidate first. The directory width was 1,024. The OS caches remained enabled.

Times below are medians, in seconds. RSS denotes the median of peak resident memory in MiB. Negative changes indicate a reduction.

| Workload | Runs each | v0.7.1 | Beta 8 | Change | CPU v0.7.1 | CPU Beta 8 | RSS v0.7.1 | RSS Beta 8 | RSS change |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Full restore · 100k retained | 16 | 4.081 | 3.451 | -15.4% | 2.318 | 1.971 | 199.9 | 149.3 | -25.3% |
| Full verify · 100k retained | 16 | 0.326 | 0.323 | -1.0% | 0.604 | 0.584 | 127.5 | 129.4 | +1.5% |
| One file · 100k retained | 16 | 0.078 | 0.071 | -9.1% | 0.092 | 0.086 | 58.3 | 58.3 | -0.1% |
| One directory · 100k retained | 16 | 0.151 | 0.145 | -4.1% | 0.128 | 0.119 | 58.3 | 58.3 | -0.1% |
| Full restore · 100k single copy | 8 | 4.075 | 3.670 | -9.9% | 2.402 | 1.762 | 206.9 | 157.5 | -23.9% |
| Full verify · 100k single copy | 8 | 0.927 | 0.816 | -11.9% | 0.997 | 0.794 | 131.8 | 127.3 | -3.4% |
| One file · 100k single copy | 8 | 0.080 | 0.078 | -2.8% | 0.092 | 0.093 | 58.4 | 58.4 | -0.1% |
| One directory · 100k single copy | 8 | 0.153 | 0.158 | +3.0% | 0.127 | 0.122 | 58.4 | 58.4 | -0.1% |
| Full restore · 1 million single copy | 2 | 30.305 | 25.699 | -15.2% | 21.275 | 18.065 | 790.3 | 456.2 | -42.3% |
| Full verify · 1 million single copy | 2 | 1.474 | 1.607 | +9.0% | 3.474 | 3.613 | 315.1 | 262.3 | -16.8% |

These measurements cover 52 full verifications, 52 full restores and 98 partial restores, with 8,850,225 file comparisons including repeats. Both versions read the other's restore points. Neither reader reported a mismatch.

### Slow runs and repeated restores

The retained workload had regressed by 12.2% in the [Beta 7 comparison](engine-080-r7.md#final-comparison). Beta 8 reduced the pooled median by 15.4% against the current reference runs, but a long tail remains. All measurements are included.

| Workload | Runs each | v0.7.1 | Beta 8 | Change | CPU v0.7.1 | CPU Beta 8 | RSS v0.7.1 | RSS Beta 8 | RSS change |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Retained series A | 4 | 4.566 | 3.907 | -14.4% | 2.330 | 1.933 | 203.2 | 147.4 | -27.5% |
| Retained series B | 4 | 4.168 | 3.451 | -17.2% | 2.313 | 1.868 | 197.3 | 147.2 | -25.4% |
| Retained series C | 4 | 3.175 | 3.808 | +19.9% | 2.206 | 1.968 | 203.8 | 151.5 | -25.7% |
| Retained series D | 4 | 4.343 | 3.741 | -13.9% | 2.793 | 2.120 | 190.8 | 145.1 | -23.9% |

Pairing adjacent runs within each series gives another view of the variation.

- With copies retained, Beta 8 finished first in 9 of 16 pairs. The median paired time change was −10.1%. In series C one restore took 11.453 s, longer than the worst v0.7.1 run across all series of this workload (6.783 s). The 16 Beta 8 restores took 71.592 s in total, 7.4% longer than the 66.641 s for v0.7.1. The lower median does not guarantee a shorter queue of repeated restores.
- With one copy at a time, Beta 8 finished first in 6 of 8 pairs. The median paired change was −3.3%. Total time fell from 33.176 s to 30.209 s and the slowest run from 6.002 s to 4.468 s. One-directory recovery in this series rose by about 5 ms.
- The two million-file pairs both favored Beta 8. Its median time fell by 15.2%, with 42.3% lower peak RSS. Two runs per version are insufficient to estimate tail latency. The million-file tests keep the same tiny-file writer layout as Beta 7.

### Backup controls

Each 100,000-file writer built three repositories across the six series. The harness checked file counts, expected source reads and zero content uploaded on unchanged backups. These controls describe the writers on different local volumes. They are less comparable than two readers using the same restore point.

| Workload | Runs each | v0.7.1 | Beta 8 | Change | CPU v0.7.1 | CPU Beta 8 | RSS v0.7.1 | RSS Beta 8 | RSS change |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| First backup | 3 | 1.308 | 1.214 | -7.2% | 2.249 | 2.010 | 209.5 | 204.8 | -2.2% |
| Unchanged | 3 | 0.332 | 0.317 | -4.5% | 0.341 | 0.317 | 98.9 | 94.7 | -4.2% |
| 1% changed | 3 | 0.432 | 0.411 | -4.8% | 0.428 | 0.404 | 138.1 | 138.3 | +0.1% |

### Separate verification control

With a million files the two interleaved full verifications per executable took 1.474 s for v0.7.1 and 1.607 s for Beta 8. To separate verification from the restore workload, the [additional control](engine-080-r8-verify.csv) repeated the same setup with no intervening restores. Each of the two writers generated its own repository. The test ran `verify --full --workers 4` in ABBA BAAB order twice on each, with A denoting that repository's writer.

| Repository writer | Runs each | v0.7.1 | Beta 8 | Change | CPU v0.7.1 | CPU Beta 8 | RSS v0.7.1 | RSS Beta 8 | RSS change |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| v0.7.1 | 8 | 1.446 | 1.528 | +5.7% | 3.343 | 3.406 | 314.7 | 261.9 | −16.8% |
| Beta 8 | 8 | 1.695 | 2.164 | +27.6% | 3.193 | 3.233 | 306.7 | 250.7 | −18.2% |
| Both | 16 | 1.462 | 1.549 | +6.0% | 3.281 | 3.334 | 313.7 | 259.9 | −17.2% |

The second series shifted from around 2.7 s to around 1.4 s midway through the run for both executables. The median of adjacent paired changes was +5.6% in each series. Beta 8 was slower in 12 of the 16 pairs, despite lower memory usage. All verifications completed successfully.

### Cost of tracking unselected paths

Full verification still checks all names, parents and hard links. For sorted files, Beta 8 stores common prefixes compactly so it can recover the exact names if later entries require the full map. To measure that tradeoff, a [separate four-way control](engine-080-r8-probe.csv) used one million files written by v0.7.1. On the same repository it rotated the order of four readers and then reversed each order. Each reader verified all three points eight times.

| Reader | Median seconds | Median CPU seconds | Median peak MiB |
| --- | ---: | ---: | ---: |
| v0.7.1 | 1.336 | 3.175 | 317.9 |
| Beta 8 | 1.378 | 3.165 | 260.8 |
| Experiment with eight-byte prefix comparisons | 1.366 | 3.115 | 263.1 |
| Experiment retaining full strings | 1.347 | 3.159 | 318.1 |

The experimental builds changed only the in-memory path handling using temporary Go overlays. Keeping full strings recovered 31 ms of median elapsed time at a cost of about 57 MiB of peak memory. Comparing eight bytes at a time saved 12 ms in the median, within the variation between runs. Neither experimental build is included. This control suggests a tradeoff in path handling but cannot explain all of the observed variability.

### Where the restore time went

Two [instrumented series](engine-080-r8-sync.csv) repeated the 100,000-file retained workload. Separate builds used temporary Go overlays to time the directory publication phase (`publishLeaves`), each batch (`writeLeafBatch`) and its synchronization (`syncLeafBatch`). The counters ran only in those diagnostic binaries. The main table excludes them.

- Each full restore passed 100,000 files through the sync routine. The reference submitted 782 batches and Beta 8 submitted 391. All 16 full copies passed the independent file comparison.
- Summed across workers, sync time accounted for 62.3% of batch time on the reference and 59.1% on Beta 8. Workers run concurrently, so these fractions describe cumulative batch time. They cannot be applied directly to elapsed time. The median wall times of these instrumented runs were 4.031 s and 4.591 s respectively. The instrumented runs did not reproduce a consistent speedup.
- The slowest instrumented Beta 8 restore took 7.629 s, including 7.518 s in directory publication. Its workers accumulated 14.228 s in batches, including 4.833 s in syncs. A considerable part of that delay occurred outside the sync calls. This measurement does not establish a cause for the uninstrumented 11.453 s run.

The raw data record the publication phase in `publishing_ms`, total worker time in `group_ms`, sync time in `sync_ms`, longest single sync in `worst_ms` and the number of sync groups taking at least 100 ms in `over_100ms`.

## Correctness checks

- Linux ARM64 compared the fast inventory and full metadata walk on 1,000,000 real synthetic files, plus excluded entries. Both counts were exact. The separate large change-index fixture round-tripped 44,374,741 records (1,064,993,784 bytes). Those are simulated records, not that many restored files.
- On Linux, both the 8-byte and 2 KiB fixtures interrupted a 65,536-file restore with four workers and resumed with two. The suite also exercised file and directory sync failures, collisions, source changes, cancellation, full storage, permissions under an unprivileged user, protected paths and recovery of both generations of a 1 GiB file.
- The CLI tests checked the last pre-commit sample after a tree shrank and then grew. Additional cases cover incomplete scans, pending transfers, empty input and changes from a 44-million-file estimate. Linux, macOS and Windows ran the recovery matrix for AES-256-GCM, XChaCha20-Poly1305 and encryption off, plus interrupted restore and resume with the actual CLI. Linux and macOS also ran the cross-version CLI script with the reference binary and all three modes.
- macOS ARM64 passed Go vet and all 14 packages with tests, including the desktop package. The linker warned about a duplicate `-lobjc` flag. Targeted Go race tests passed on macOS and Linux. The Windows 11 ARM64 VM ran 29 top-level tests across the engine, restore and app packages. The Unix-only rooted directory test skipped on Windows and passed on Linux.
- The Linux CLI was rebuilt and compared byte for byte with the benchmark executable. Linux and Windows x86-64 also cross-compiled. Timings refer to the Linux ARM64 system only. This run did not test a live S3 destination, VPN, graphical workflows or a full production restore.

## Reproduce

Follow the [Beta 4 setup](engine-080-r4.md#reproduce) to build the binaries and prepare private empty scratch directories. Use separate volumes for each series. Repeat the 100,000-file command four times, alternating the two executable arguments. Then repeat in both orders with `--temporary-restores`. The two partial selections for each reader are the first file before the edits and a whole directory on the updated point.

```sh
python3 tests/benchmark-million.py "$SCRATCH" "$REFERENCE" \
  --files 100000 --size 2048 --width 1024 --workers 4 \
  --full-verify --full-restore --restore-compare "$CANDIDATE" --balanced-readers

python3 tests/benchmark-million.py "$SECOND_SCRATCH" "$CANDIDATE" \
  --files 1000000 --size 32 --width 1024 --workers 4 \
  --full-verify --full-restore --restore-compare "$REFERENCE" --temporary-restores

go test -race -count=1 -run '^TestInventory' ./internal/app
# Use a private test directory on a disposable Btrfs volume on Linux.
TMPDIR="$BTRFS_TMP" SOVREL_LARGE_TEST=1 go test -count=1 \
  -run '^Test(LeafWorkerLayout|DenseLeafRestoreAndResume|LeafPublication|LeafSplitWindows)$' ./internal/maint
```
