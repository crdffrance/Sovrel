# Btrfs restore latency in Sovrel 0.8.0-beta.10

High latency was reproducible on a Linux ARM64 Btrfs volume with quota groups enabled. It appeared after restoring many small files on the same filesystem and during a single large restore. The evidence comes from local, offline tests. It does not identify a fault on any production server.

**Local candidate only.** The final build removed the sampled quota stalls in this test and reduced the worst separate-volume time. Aggregate restore time increased. A different Btrfs wait remained under load. See the [final policy](#final-pressure-policy) and [interpretation](#interpretation) for the trade-off.

## What blocked the writers

The [instrumented runs](engine-080-r10-probe.csv) distinguish the time spent creating a file, reading its verified pack, writing it, setting its metadata and syncing the group. A separate observer sampled the child threads’ Linux wait channels, the destination subvolume’s quota reservation counter and the filesystem transaction counters about every 100 ms.

During restore four of the unmodified Beta 9 algorithm, the transaction metadata reservation rose from 72,484 to 91,234 MiB and fell to 1,117 MiB. Three threads were waiting in `try_flush_qgroup` across 48 samples. The longest file creation took 5.149 s and the longest write took 5.146 s. These overlapping times do not add together. The longest batch sync took 55 ms. All 38 packs were read and all 100,000 files synced.

Btrfs can wait for ordered writes and commit a transaction to release [per-transaction quota reservations](https://codebrowser.dev/linux/linux/fs/btrfs/qgroup.c.html#4137). Reservations are accounting values. The observation does not establish a full disk or a particular quota limit. Other writers on the filesystem can affect the counters.

## Policy and boundaries

The change targets the Linux x64 and ARM64 grouped restore of ordered, single-chunk files, at least 65,536 files averaging more than 512 bytes. The destination filesystem and subvolume are identified by an open descriptor. No archived name is used to locate sysfs entries. If the subvolume counter is unavailable, inaccessible, invalid or below either threshold, the kernel keeps its normal scheduling. This includes kernels without `STATX_SUBVOL`.

With reservations of at least 16 GiB and at least a third of filesystem capacity during a restore, the reader can request an [asynchronous transaction commit](https://codebrowser.dev/linux/linux/fs/btrfs/ioctl.c.html#3039). These thresholds are application heuristics. The request affects the entire destination filesystem and may incur extra I/O. It cannot guarantee that a writer will never wait for the filesystem.

- Check at a directory boundary every 131,072 published files when at least 65,536 files remain. Concurrent directory writers share one counter.
- At the end, defer the optional check until after successful CLI or desktop restore bookkeeping. Keep a handle to the original destination. At this point the final build uses a quarter of capacity and the same 16 GiB minimum to leave space for other writers. The first build used a third for both checks. Drop the handle on cancellation or failure.
- Keep the existing file and directory syncs, checks of sync completions, authenticated reads, identity and membership checks, exclusive publication and recovery markers. No quota, mount, privilege, repository or cipher changes.

## Diagnostic experiments

The following timings include instrumentation. Only the single large restore comparison alternated both algorithms on a shared volume in ABBA order. Totals in the last column include the independent validation pass, which can overlap background work. They exclude fixture creation and volume removal.

| Algorithm | Restores | Median (s) | Worst (s) | Longest open (ms) | Samples waiting on quota flush | CLI total (s) | With output checks (s) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Beta 9 | 8 × 100k | 3.974 | 9.768 | 5,149 | 48 | 37.999 | 53.969 |
| Unconditional end request, rejected | 8 × 100k | 8.191 | 10.671 | 89 | 0 | 62.926 | 89.663 |
| Pressure check at completion | 8 × 100k | 3.208 | 4.561 | 24 | 0 | 26.625 | 43.192 |
| Beta 9 | 2 × 450k | 28.506 | 32.255 | 8,254 | 120 | 57.013 | 82.585 |
| Pressure checks during and after restore | 2 × 450k | 23.513 | 25.211 | 2,383 | 0 | 47.025 | 82.046 |

The single large restore pilot reduced command time by 17.5% and the longest observed open by 71%. Some time moved to the independent validation pass. Including that pass, the aggregate reduction was only 0.7%. Waits during `btrfs_start_transaction` remained. The observer counts a sample once if any child thread was waiting. The CSV also records the sum across waiting threads. Blank reservation fields mean the early prototype did not record that counter.

## Comparison with ordinary binaries

[Command timings and hashes](engine-080-r10.csv) · [Kernel samples by restore](engine-080-r10-kernel.csv)

Both local builds identify as Beta 10. The executable hashes start with `acfa7617` for the first build and `a5379f5f` for the final candidate. The v0.7.1 reference uses the source tree at `335942f`. Beta 9 and Beta 10 are local builds. The tests used four CPUs, four CLI workers and a 5,400 MiB memory limit on Linux ARM64 under OrbStack. Each series used a fresh Docker volume on Btrfs with OS caches enabled. Docker volumes share their underlying filesystem. The data was synthetic, local and encrypted with AES-256-GCM. No network service or production data was involved.

Each repository received an initial point, a backup of unchanged files, then another after 1% of the files changed. The workload used 100,000 files of 2 KiB in directories of up to 1,024 files. Each full restore was preceded by a full verification. The timer includes CLI startup and all mandatory syncs. A separate comparison checked names, types, contents, modes, nanosecond modification times, owners, groups and link counts. The maxima are observed values. Sample sizes are too small to estimate high percentiles.

### Repeated restores with one version per volume

For the first comparison each executable wrote its own repository and retained all eight outputs. The external observer did not modify the executables. It polled during full restore commands only. Each restore of the 100k files was preceded by a full check and selective file and directory restores.

| Reader | Median (s) | Worst (s) | CLI total (s) | With output checks (s) | Median CPU (s) | Median RSS (MiB) | Quota wait samples |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| v0.7.1 | 4.041 | 9.532 | 38.210 | 53.949 | 2.511 | 198.2 | 44 |
| Beta 9 | 3.715 | 8.011 | 33.593 | 48.918 | 2.036 | 156.4 | 39 |
| First Beta 10 build | 3.770 | 5.817 | 31.439 | 48.985 | 2.354 | 152.4 | 0 |

Relative to v0.7.1, the worst observation fell 39.0% and the eight commands took 17.7% less time. Including the output checks saved 9.2%. Compared with Beta 9 the maximum fell 27.4% and the commands took 6.4% less time. The median was 1.5% slower and the time including output checks was essentially flat (+0.1%). CPU time rose relative to Beta 9. The intervention primarily targets long waits.

The fourth restore was slowest in both reference series. A quota wait was sampled in both cases. The first Beta 10 series had no sampled wait in that function. Short waits can occur between samples. Full verification interleaved with these restores took 3.143, 2.761 and 4.186 seconds in total for v0.7.1, Beta 9 and the first Beta 10 build respectively. The fifth verification of the first Beta 10 build took 1.485 seconds. Keeping the time for the next operation visible matters when a commit is asynchronous.

### Why the first threshold needed a second test

Two volumes used mixed readers with the same restore point per volume. On `keepA` v0.7.1 wrote the point. On `keepB` the first Beta 10 build wrote it. Each ran readers in ABBA BAAB order with the writer first. Every output matched. Across the two series the first Beta 10 reader took 35.103 s and the v0.7.1 reader took 29.267 s. The first Beta 10 reader finished first in just two of eight pairs. Restore four of `keepB` took 8.434 s, after two consecutive v0.7.1 commands. Those two series did not have a kernel observer. They show variability after switching versions, without establishing the specific wait for this observation.

### Final pressure policy

The second build retains the higher threshold during publication and uses the lower one only after successful operation cleanup. It does not force a commit on every operation. This leaves headroom for the next command and limits extra requests during active writes.

`final` uses only this reader. The `mixA` and `mixB` volumes repeat the two shared-reader orders with the revised binary. The same external observer ran on all three. The first mixed comparison did not have this observer. In `mixB` the first command ended near 30 GiB of reservations. The second started below 300 MiB and the fourth peaked near 62 GiB. Restore four took 4.85 s instead of 8.43 s in the earlier unobserved trial. These timings include unrelated differences between runs.

The separate-volume experiment was repeated in reverse order. The first series ran Beta 9, v0.7.1 and the final candidate on distinct volumes. The repeat ran the final candidate, v0.7.1 and Beta 9. Each separate-volume row represents eight full copies. The “Separate” rows pool both runs for each version, excluding the superseded build. The last column sums full verification, full and selective restore commands, and all independent comparisons. It excludes initial backups, fixture generation and deletion. The “Mixed” rows pool four commands per reader from each mixed volume.

| Series and reader | Median (s) | Worst (s) | Restore total (s) | With output checks (s) | Median CPU (s) | Median RSS (MiB) | Verify total (s) | All read operations with checks (s) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| isoBase · 0.7.1 | 4.041 | 9.532 | 38.210 | 53.949 | 2.511 | 198.229 | 3.143 | 59.071 |
| isoPrev · Beta 9 | 3.715 | 8.011 | 33.593 | 48.918 | 2.036 | 156.389 | 2.761 | 53.502 |
| final · Beta 10 | 5.416 | 6.696 | 43.397 | 64.193 | 3.537 | 165.510 | 3.373 | 70.082 |
| repeatNew · Beta 10 | 4.697 | 5.563 | 38.701 | 59.002 | 3.479 | 146.162 | 3.642 | 65.170 |
| repeatBase · 0.7.1 | 4.099 | 7.886 | 35.698 | 52.003 | 2.490 | 200.986 | 4.067 | 58.202 |
| repeatPrev · Beta 9 | 3.975 | 6.925 | 34.541 | 51.310 | 2.208 | 152.012 | 3.310 | 56.950 |
| Separate · 0.7.1 | 4.072 | 9.532 | 73.908 | 105.952 | 2.490 | 199.424 | 7.210 | 117.274 |
| Separate · Beta 10 | 4.959 | 6.696 | 82.098 | 123.194 | 3.479 | 155.475 | 7.015 | 135.252 |
| Separate · Beta 9 | 3.975 | 8.011 | 68.134 | 100.228 | 2.161 | 153.562 | 6.071 | 110.452 |
| mixA · 0.7.1 | 7.214 | 8.741 | 29.835 | 40.744 | 5.221 | 205.527 | 2.795 | 45.684 |
| mixA · Beta 10 | 6.574 | 18.877 | 37.438 | 50.641 | 4.080 | 145.260 | 2.674 | 54.848 |
| mixB · 0.7.1 | 3.664 | 4.410 | 14.931 | 22.966 | 2.440 | 207.887 | 1.895 | 25.946 |
| mixB · Beta 10 | 3.789 | 4.847 | 15.569 | 25.949 | 2.501 | 147.049 | 1.244 | 28.120 |
| Mixed · 0.7.1 | 5.538 | 8.741 | 44.766 | 63.711 | 4.139 | 206.445 | 4.690 | 71.630 |
| Mixed · Beta 10 | 5.130 | 18.877 | 53.007 | 76.590 | 3.043 | 147.049 | 3.917 | 82.967 |

### Interpretation

With separate volumes and two runs per version, the maximum across 16 full copies fell from 9.532 s in v0.7.1 to 6.696 s in the candidate (−29.8%). The median rose from 4.072 to 4.959 s. The commands together took 82.098 s against 73.908 s (+11.1%). Including output comparison they took 123.194 s against 105.952 s (+16.3%). Median peak RSS fell from 199.4 to 155.5 MiB. The data supports a reduction in quota stalls, with a throughput cost in this session. It does not show a general speedup or a bound on tail latency.

For the 16 separate full copies per reader, the observer counted 77 quota-wait samples on v0.7.1, 59 on Beta 9 and zero on the final Beta 10 build. Relative to Beta 9, the separate-volume maximum fell 16.4% but aggregate restore time rose 20.5%. The first Beta 10 build is reported separately so it does not dilute these results.

Across the two mixed volumes the candidate was faster in five of eight adjacent pairs. The median full restore went from 5.538 to 5.130 s and the median paired change was −1.36%. The slowest run reversed the aggregate result. The eight candidate commands took **53.007 s against 44.766 s** for v0.7.1. With independent comparisons they took 76.590 s against 63.711 s. The CPU and RSS medians favored the candidate. A command starting after another reader can benefit from that reader having initiated a transaction commit. Consequently the mixed test measures interoperability and variation under shared pressure, not independent throughput.

The slowest case, `mixA` restore eight, took **18.877 s**. No `try_flush_qgroup` wait was sampled. At least one thread was waiting in `btrfs_read_lock_root_node` in 77 samples, with two or more waiting in 53 of them. A filesystem transaction lasting about 2.55 s also completed during that command. The first 12 s preceded that commit. Other processes on the host were using roughly five CPU cores combined during this series. The observation identifies root-node contention, but does not establish that CPU contention alone caused the delay. The new policy targets quota flushes. It cannot remove every filesystem lock or isolate the VM from host load.

The external observer samples only the test process and reads the counters for the test filesystem. A zero quota wait count is not evidence that all Btrfs waits disappeared. All runs, including outliers, are retained in the results.

### Root-node contention experiment

A [separate comparison](engine-080-r10-stages.csv) kept four sync queues but limited staging to two concurrent groups instead of four. It used the final candidate and an experimental build in ABBA BAAB order. Each variant had 33 samples with at least one thread waiting on the root node. With four groups the four commands took 15.805 seconds, with a maximum of 4.620 seconds. Two groups took 16.153 seconds, with a maximum of 5.317 seconds. The totals including output validation were 24.134 and 24.536 seconds. All 800,000 full-copy comparisons matched. The reduced limit was rejected. This series did not reproduce the 18.877-second outlier from the mixed test.

### Separate verification checks

The verification-only series alternate two readers on the same repository in ABBA BAAB order twice. They do not include intervening restores or deletion. The verification code did not change between the two Beta 10 builds. The following measurements from the first build use both repository writers for the 100k series and Beta 10 as the writer for the million-file series.

| Series | Checks each | Median v0.7.1 / first build (s) | Total v0.7.1 / first build (s) | First build faster | Median paired change |
| --- | ---: | ---: | ---: | ---: | ---: |
| `checkA`, `checkB` · 100,000 × 2 KiB | 16 | 0.299 / 0.272 | 4.752 / 4.433 | 13/16 | −7.4% |
| `million` · 1,000,000 × 32 B | 8 | 1.507 / 1.252 | 15.747 / 14.054 | 8/8 | −13.0% |

These are full verifications of the data, including all packs. The number of entries in the million-file verification workload is distinct from the number of files per restore.

A further check on the final candidate (`tcheck`, 100k files) gave a median of 0.394 s against 0.391 s and totals of 3.250 s against 3.296 s. Four of eight pairs favored each reader. These measurements do not support claiming a consistent verification speedup on this small dataset.

## Functional checks

The main CSV contains 152 full verifications, 88 full restores and 176 selective restores. All 8,890,200 file comparisons matched. Counts include repeats and both local Beta 10 builds. The final candidate alone accounts for 32 full checks and 24 full restores in this table. The instrumented pilots and additional staging experiment are separate.

- The Linux ARM64 maintenance and engine suites passed. Targeted runs used a disposable Btrfs volume, a non-root account and a separate 4 MiB tmpfs for a real out-of-space write. Recovery covered an interrupted process and resumed 65,536-file trees at 8 B and 2 KiB. Corruption tests rejected damaged contents without publishing them. The maintenance scale fixture verified three snapshots of one million entries across 123 packs, including a test restore. Separate non-root tests covered two generations of a 1 GiB file, a 44,374,741-record change index, 1,048,576 sorted directory names, SQLite growth and permission failures.
- Six Btrfs-specific tests cover the two pressure thresholds and invalid counters, destination replacement, descriptor ownership across concurrent operations and cancellation, the filesystem gate, and sampling boundaries. Targeted Linux race tests passed for the maintenance and application packages.
- CLI recovery with v0.7.1 repositories passed for AES-256-GCM, XChaCha20-Poly1305 and encryption off. It covered a dry run, round trip, versioned restore, full check, source changes, pruning and status.
- macOS ARM64 passed the Go suite (14 packages with tests) and vet. Linux ARM64 and x64 passed vet for maintenance and application code. The Windows ARM64 and Linux x64 CLI builds compiled. The new code path is Linux-specific. Windows was not executed in this round.

## Repeat the comparison

Use an empty private scratch directory on a separate disposable Btrfs volume for every invocation. Keep all eight copies. For the single-reader control set `READER` and `WRITER` to the same executable. For the shared series assign the two versions and then reverse them. In the control the parent process also sampled Linux statistics. The stock driver reproduces the application workload without that extra observation.

```sh
python3 tests/benchmark-million.py "$SCRATCH" "$WRITER" \
  --restore-compare "$READER" --files 100000 --size 2048 --width 1024 \
  --workers 4 --full-verify --full-restore --balanced-readers

python3 tests/benchmark-million.py "$VERIFY_SCRATCH" "$WRITER" \
  --verify-compare "$READER" --files 100000 --size 2048 --width 1024 --workers 4

python3 tests/benchmark-million.py "$LARGE_SCRATCH" "$BETA10" \
  --verify-compare "$BASELINE" --files 1000000 --size 32 --width 1024 --workers 4
```

For the kernel measurement, identify the filesystem and subvolume containing the private output. Sample `/sys/fs/btrfs/<fsid>/qgroups/0_<subvol>/rsv_meta_pertrans`, `/sys/fs/btrfs/<fsid>/commit_stats` and `/proc/<child>/task/*/wchan` only for the test process. Compare waiting samples and peak reservation as well as end-to-end times. Never disable quotas or force a cache drop to reproduce these results.
