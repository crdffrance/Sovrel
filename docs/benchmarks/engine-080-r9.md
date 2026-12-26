# Sovrel 0.8.0-beta.9 full verification and Btrfs restores

The reference is the v0.7.1 source tree at 335942f. The [measurements](engine-080-r9.csv) retain individual timings and the SHA-256 digest of each executable. [Beta 8](engine-080-r8.md) is a historical comparison from a separate session. Only the v0.7.1 and Beta 9 runs below share volumes and restore points.

## Changes under test

- Full verification checks file sizes against the immutable chunk catalog inside the existing authenticated page readers. The ordered visitor still checks names, parent relationships and links. Unselected files are checked. The verifier still reads every data pack, validates indexes and performs the usual restore sample.
- The common compact index decoder checks sorted lowercase IDs, lengths, entry count and total size. Other encodings use the original JSON decoder with the original validations. Exact two-digit decoding speeds up compact catalog lookups. No identifier is shortened.
- For eligible Btrfs trees with at least 65,536 files and an average above 512 bytes, four independent directory writers can submit up to 128 file syncs each. Beta 8 submitted up to 256 per queue using two directories. Both layouts cap staged file descriptors at 512. The tiny-file layout is unchanged. The existing CPU, memory, worker and descriptor checks still apply.
- Publication still waits for full file and directory syncs, checks file identity, membership and metadata, then uses an exclusive rename. No repository format, cipher, minimum validation or durability requirement changed.

## Protocol

Linux ARM64, four CPUs, 5,400 MiB, four CLI workers and a fresh Btrfs volume per series. The offline containers used synthetic files, AES-256-GCM and local repositories. No network service or production data was involved. OS caches stayed enabled.

The writer made an initial point, a second point with unchanged content and a third after modifying 1% of the files. Each pair of readers used the same repository in both directions. The CLI timer includes startup and required syncs. Independent validation and cleanup run outside it. Each restored file was checked for path, type, content, mode, nanosecond modification time, owner, group and link count.

| Series | Files | Protocol |
| --- | --- | --- |
| keptA–D | 100,000 × 2 KiB | Retain all copies on the same volume. Concurrent Windows QA preparation or execution overlapped portions of B and C. |
| keptE–F | 100,000 × 2 KiB | Repeat with neither Windows testing nor other Sovrel benchmarks running. |
| singleA–B | 100,000 × 2 KiB | Release each copy after checking it. Background filesystem work can continue into the next CLI command. |
| checkA–B | 1 million × 32 B | Two rounds of ABBA BAAB full verifications with no intervening restores. |
| million | 1 million × 32 B | Four full restores in ABBA order, releasing copies after validation. One full verification before each full restore. |

In each sequence A means the repository writer and B means the other version. v0.7.1 wrote series ending in A, C or E. Beta 9 wrote series ending in B, D or F and the million-file restore series. The 100k series ran ABBA BAAB. Each reader verified the repository, restored one file from the earlier point, one directory from the latest point and the full latest tree. Directory width was 1,024.

## Measurements

Medians are in seconds. Peak RSS is the median of per-process maxima. Negative time changes indicate a reduction. The last three rows measure different writers on different repositories. They serve as backup controls.

| Workload | Runs each | v0.7.1 (s) | Beta 9 (s) | Time change | CPU (s) v0.7.1 / Beta 9 | Peak RSS (MiB) v0.7.1 / Beta 9 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 100k retained, all | 24 | 4.139 | 4.083 | -1.4% | 2.547 / 2.463 | 206.0 / 154.8 |
| 100k retained, A–D | 16 | 3.926 | 4.083 | +4.0% | 2.540 / 2.473 | 206.3 / 157.5 |
| 100k retained, E–F | 8 | 4.243 | 4.180 | -1.5% | 2.566 / 2.428 | 195.0 / 149.5 |
| 100k one copy | 8 | 4.647 | 4.682 | +0.7% | 3.428 / 2.693 | 184.0 / 156.7 |
| 1M one copy | 2 | 28.830 | 24.867 | -13.7% | 19.681 / 17.019 | 833.4 / 451.4 |
| Verify · 1M, isolated | 16 | 2.410 | 1.915 | -20.5% | 3.447 / 2.920 | 301.8 / 251.8 |
| Verify · 1M, interleaved | 2 | 1.579 | 1.132 | -28.3% | 3.580 / 2.940 | 317.1 / 256.9 |
| Verify · 100k retained | 24 | 0.357 | 0.367 | +2.8% | 0.661 / 0.681 | 135.7 / 136.4 |
| Verify · 100k one copy | 8 | 0.878 | 1.001 | +14.0% | 1.008 / 1.122 | 136.4 / 129.1 |
| One file · 100k retained | 24 | 0.079 | 0.079 | -0.1% | 0.094 / 0.092 | 58.4 / 58.3 |
| One directory · 100k retained | 24 | 0.150 | 0.158 | +5.2% | 0.131 / 0.138 | 58.4 / 58.3 |
| One file · 100k one copy | 8 | 0.079 | 0.085 | +8.2% | 0.109 / 0.113 | 58.4 / 58.3 |
| One directory · 100k one copy | 8 | 0.192 | 0.181 | -6.1% | 0.164 / 0.155 | 58.4 / 58.3 |
| Backup · initial | 4 | 1.346 | 1.353 | +0.6% | 2.375 / 2.347 | 199.3 / 234.4 |
| Backup · unchanged | 4 | 0.349 | 0.406 | +16.6% | 0.348 / 0.409 | 96.3 / 98.6 |
| Backup · change-1pct | 4 | 0.444 | 0.491 | +10.4% | 0.456 / 0.490 | 136.5 / 137.1 |

### Full verification

The isolated million-file control in [Beta 8](engine-080-r8.md#separate-verification-control) had a 6.0% increase in pooled median wall time versus v0.7.1. In this session Beta 9 finished first in 15 of 16 adjacent comparisons. The median change for those pairs was −17.5% for time, −10.1% for CPU and −16.8% for peak RSS. The combined time for all 16 full checks fell from 35.035 to 30.047 seconds.

The timing distribution shifted within each series, so a single pooled median can overstate the improvement. On the v0.7.1 repository, the medians were 1.601 and 1.317 seconds. On the Beta 9 repository they were 2.653 and 2.491 seconds. The interleaved checks before the million-file restores also improved, with only two samples per reader.

On the 100k series where the previous output was deleted between restores, the median verification time rose from 0.878 to 1.001 seconds. This interleaved workload remains slower at the median. The total time for those eight checks rose from 8.155 to 8.346 seconds.
[The isolated small-file check](engine-080-r9-small.csv) repeats the verification-only driver on 100,000 files of 2 KiB. With no intervening restores or deletions, Beta 9 won 15 of 16 adjacent comparisons, with a median paired time reduction of 7.4%. Pooled medians were 0.317 and 0.294 seconds. This separates the speed of the verification path from variable latency when other filesystem work is interleaved. It does not identify a single cause for the longer times after deletion.

### Repeated restores on Btrfs

The table uses maxima, not a population percentile. Each adjacent pair contains one reader of each version on the same volume. All runs are included.

| Full restore series | Runs each | Total (s) v0.7.1 / Beta 9 | Total change | Worst (s) v0.7.1 / Beta 9 | Beta 9 wins in adjacent pairs |
| --- | ---: | ---: | ---: | ---: | ---: |
| 100k retained, all | 24 | 103.226 / 112.648 | +9.1% | 7.663 / 11.496 | 13/24 |
| 100k retained, A–D | 16 | 69.253 / 76.104 | +9.9% | 7.663 / 11.496 | 8/16 |
| 100k retained, E–F | 8 | 33.973 / 36.544 | +7.6% | 5.388 / 8.256 | 5/8 |
| 100k one copy | 8 | 48.103 / 40.685 | -15.4% | 11.822 / 7.113 | 5/8 |
| 1M one copy | 2 | 57.660 / 49.734 | -13.7% | 29.946 / 25.454 | 2/2 |
| keptA | 4 | 16.572 / 18.074 | +9.1% | 4.779 / 5.451 | 2/4 |
| keptB | 4 | 22.364 / 22.437 | +0.3% | 7.663 / 11.496 | 3/4 |
| keptC | 4 | 15.594 / 14.820 | -5.0% | 5.183 / 4.933 | 2/4 |
| keptD | 4 | 14.723 / 20.773 | +41.1% | 3.964 / 8.602 | 1/4 |
| keptE | 4 | 17.245 / 18.381 | +6.6% | 4.663 / 8.256 | 3/4 |
| keptF | 4 | 16.728 / 18.163 | +8.6% | 5.388 / 5.500 | 2/4 |

The 24 retained restores per version gave a 1.4% lower median but **9.1% higher aggregate time** for Beta 9. On this workload a single slow run cost more than several faster runs saved. A spike of 11.496 seconds occurred during the session that also transferred Windows QA binaries. Another spike of 8.256 seconds occurred in the separate repeat with no concurrent Windows tests. Neither observation establishes causation. The smaller per-queue limit alone did not resolve retained-copy tail latency.

Two full restores per executable on the one-million-file workload favored the new reader. Median wall time fell from 28.830 to 24.867 seconds and median peak RSS fell 45.8%. These samples cannot establish a high percentile.

The one-copy 100k workload had its slowest restore at 7.113 seconds on Beta 9 and 11.822 seconds on v0.7.1. The eight copies took 40.685 and 48.103 seconds in total respectively. Median time increased by 0.7%.

### Which restore layouts were rejected

A temporary four-way comparison first favored two directories with at most 128 pending syncs each. Over four copies per variant on a shared test volume the totals were 22.765 seconds for that layout, 23.086 seconds for v0.7.1, 29.410 seconds for four queues of 128 and 25.140 seconds for four writers sharing two sync slots.

[Independent runs on four fresh volumes](engine-080-r9-limited.csv) did not confirm the improvement. The test binary with SHA-256 starting with `36562a7a` used the same verification code as Beta 9 and limited this Btrfs path to two 128-file queues. It was rejected. The cleanA and cleanB series repeat the retained protocol. The reclaimA and reclaimB series repeat the one-copy protocol. A designates v0.7.1 as the repository writer and B designates the experimental build. All 32 full checks and 96 restores succeeded with 3,232,800 file comparisons.

| 100k files | Runs each | Median (s) v0.7.1 / experimental | Total (s) v0.7.1 / experimental | Worst (s) v0.7.1 / experimental |
| --- | ---: | ---: | ---: | ---: |
| Retained | 8 | 4.031 / 4.402 | 34.407 / 39.829 | 7.506 / 9.261 |
| One copy | 8 | 3.849 / 4.922 | 31.069 / 36.416 | 5.190 / 5.378 |

Other experiments included staging another half-batch during file sync, early writeback requests and immediate file-cache eviction. None provided a consistent tail improvement without a cost in throughput or I/O. These trials did not disable file syncs, skip validation or change on-disk formats.

### Where the long waits occurred

[An instrumented comparison](engine-080-r9-trace.csv) ran the same eight-copy retained workload with four and two queues of 128, in ABBA BAAB order. Every full restore submitted 100,000 files for sync. None needed the per-file fallback. On the slowest four-queue restore (8.995 seconds), the longest batch spent 4.604 seconds in staging. The longest sync call took 0.133 seconds. Staging includes source lookup, reading verified data, exclusive file creation, writing contents and applying metadata. These timings locate the wait within the application. They do not prove which kernel or storage operation caused it.

`publishing_ms` is wall time in the directory publisher. The other phase totals add up worker times and can exceed wall time. The `_max` columns are the longest individual intervals in milliseconds. `rename_ms` includes final directory checks. Instrumentation was compiled only for this test.

## Integrity and compatibility checks

- The main comparison includes 100 full verifications, 68 full restores and 130 selective restores. All 10,466,625 file comparisons, including repeats, matched. The reference read points created by Beta 9 and Beta 9 read v0.7.1 points. The held-out 100k verification control adds 32 full checks.
- Linux ARM64 ran the engine and maintenance suites, tests on a real Btrfs container volume, unprivileged permission and inventory tests, interrupted and resumed 65,536-file restores for both size classes, disk exhaustion, corruption handling and targeted race tests. The change index round trip covered 44,374,741 synthetic records. That number is distinct from the number of files restored.
- macOS ARM64 passed the complete Go test suite (14 packages with tests), vet, targeted race tests, and the benchmark driver's verification-only ordering and conflict checks. The index decoder fuzz test ran 223,573 executions, with no difference from the reference decoder on the tested inputs.
- The Linux and macOS CLI tests included repositories written by v0.7.1, AES-256-GCM, XChaCha20-Poly1305 and encryption off, versioned restore, full checks, pruning and status.
- Windows 11 ARM64 in Parallels passed 42 top-level tests as a standard user, including three snapshots of a million entries with a restore sample, recovery in all three modes and process termination followed by resume. The separate verification-ledger test passed under the guest system account after the standard account lacked permission to create the test symlink. The Unix-only directory traversal test was skipped on Windows. The guest test binaries were removed. The Windows and Linux amd64 CLIs were cross-compiled only.
- Timing results apply to the offline Linux environment. The other platforms ran functional tests. No production service, remote repository or VPN was involved.

## Repeat the comparison

Use an empty private scratch directory on a new Btrfs volume for each command. Supply absolute paths to both binaries. Swap the paths when repeating with the other writer. The benchmark stores generated secrets and test data inside the scratch directory. Treat it as disposable.

```sh
python3 tests/benchmark-million.py "$KEEP" "$WRITER" --restore-compare "$READER" \
  --files 100000 --size 2048 --width 1024 --workers 4 \
  --full-verify --full-restore --balanced-readers

python3 tests/benchmark-million.py "$SINGLE" "$WRITER" --restore-compare "$READER" \
  --files 100000 --size 2048 --width 1024 --workers 4 \
  --full-verify --full-restore --balanced-readers --temporary-restores

python3 tests/benchmark-million.py "$VERIFY" "$WRITER" --verify-compare "$READER" \
  --files 1000000 --size 32 --width 1024 --workers 4

python3 tests/benchmark-million.py "$LARGE" "$WRITER" --restore-compare "$READER" \
  --files 1000000 --size 32 --width 1024 --workers 4 \
  --full-verify --full-restore --temporary-restores
```

The verification-only option reproduces the separate control originally run with a temporary copy of the benchmark driver. The control exits after the 16 checks. The original timing rows for that control include the temporary restore option inherited from the fixture, but no restores ran in those two series.
