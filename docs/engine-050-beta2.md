# Sovrel 0.5.0-beta.2 · Large trees and restore performance

This is a local engineering build. The workloads use generated files and
disposable repositories. No production host or customer bucket was involved.
The [operating guide](backup-throughput.md) explains how the engine uses
memory, checks data and resumes an interrupted operation.

## Two million files

On Linux ARM64 we created 2,000,000 distinct 32-byte files, in directories
of up to 32,768 files. The source, local repository and restore destinations
were on the container's disk-backed writable layer. We used three CPUs,
5,300 MiB of memory, two Sovrel workers, AES-256-GCM and automatic compression.
The table uses one run of each build on its own complete tree. Timings include CLI startup
and exclude fixture creation and independent content checks.

| Operation | Beta 1 | Beta 2 | Change in elapsed time | Peak RSS, beta 1 → beta 2 |
| --- | ---: | ---: | ---: | ---: |
| Initial backup | 125.06 s | 106.66 s | −14.7% | 558 → 556 MiB |
| Unchanged backup | 14.47 s | 29.75 s | +105.5% | 683 → 556 MiB |
| Backup after changing 1% | 24.32 s | 26.84 s | +10.4% | 618 → 494 MiB |
| Restore one old version | 4.97 s | 1.85 s | −62.7% | 1,762 → 282 MiB |
| Restore a directory of 32,768 files | 21.87 s | 11.94 s | −45.4% | 1,706 → 356 MiB |

[Beta 1 measurements](benchmarks/scale-beta1.jsonl) ·
[Beta 2 measurements](benchmarks/scale-beta2.jsonl)

The first pass used 121.89 versus 123.04 CPU seconds. Both versions read
zero file contents on the unchanged pass. The edited pass read exactly
20,000 files and reused 1,980,000. The edit retained the original size
of every file. The single restore returned the old bytes for a changed
file. The directory restore returned the edited versions and all unchanged
neighbours. Both checks compared every expected path and byte. Small
timing differences from a single pair of runs may be noise.

### How stable are the timings?

The first unchanged backup took 29.75 s in the beta 2 run above and
12.14 s in an independent rerun of the same executable. A backup with
1% changes took 26.84 s and 22.60 s respectively. The earlier beta 2
build took 13.81 s and 23.62 s. Cold-cache and first-repeat variance
remains significant. These results do not establish a consistent speedup
for either of those incremental scenarios.

To compare steady-state behaviour, the [alternating test](benchmarks/scale-alternating.jsonl)
used a single source tree, repository and cache. Beta 2 created the first
point and performed one warm-up pass. The next six unchanged backups ran
in order 1, 2, 2, 1, 1, 2. Each process saw 2,000,000 cache hits, read
zero content bytes and uploaded only metadata.

| Unchanged pass | Wall time in seconds | Median | Median CPU | Median peak RSS |
| --- | --- | ---: | ---: | ---: |
| Beta 1 | 9.03, 9.29, 9.11 | 9.11 s | 11.05 s | 455 MiB |
| Beta 2 | 8.20, 8.10, 8.06 | 8.10 s | 10.04 s | 268 MiB |

After alternating versions we changed 20,000 files, backed up again with
beta 2, then restored the old single file in 1.81 s and the new directory
in 10.36 s. Both independent content checks passed.

## Complete restores

The million-file workload uses the same content generator with 4,096
files per directory and 10,000 replacements. It restores a file from
the original point, then a directory and the entire edited point into
three fresh destinations. The independent check enumerates output files
and regenerates the expected contents for each path.

* [Memory-backed destination](benchmarks/restore-million-memory.jsonl).
  Restoring 1,000,000 files to Linux tmpfs took 14.34 s and 25.43 CPU
  seconds, with a peak RSS of 1,222 MiB. All 1,000,000 contents matched.
  The source and encrypted repository remained on disk. This measures
  processing with a very fast destination. It excludes device flush latency.
* [Disk-backed destination](benchmarks/restore-million-disk.jsonl).
  All 1,000,000 files matched. Peak RSS was 1,190 MiB. The 580.53 s
  recorded by the CLI harness includes a deliberate pause of around
  69 s and competition with other tests on the same physical drive.
  This run is a correctness check. Do not compare its timing to the
  memory-backed run or use it to predict production throughput.

A full restore still keeps the namespace, selected entries and chunk
locations in memory. Cost grows with paths, references, hard links and
extended attributes. A selective restore still validates all path names
and parents, even when it needs only one payload. The tests do not predict
the runtime or memory requirement of a 44-million-file full restore.

## Local S3 comparison

The [isolated comparison](snaper-benchmark.md) used the same encrypted
32,000-file fixture for each program. Each file contained 2 KiB. Three
trials rotated the product order using fresh RustFS servers on loopback.
Each row reports median wall time in seconds. The client and server each
had a two-CPU limit and 2 GiB memory budget. [Raw trials](benchmarks/restore-s3-32000.jsonl)
include binary hashes, CLI CPU seconds and peak RSS.

| Operation | Beta 1 | Beta 2 | Snaper 3.18.2 |
| --- | ---: | ---: | ---: |
| Initial backup | 0.843 | 0.749 | 1.046 |
| Unchanged | 0.273 | 0.240 | 0.343 |
| Replace 320 files | 0.335 | 0.304 | 0.348 |
| Touch all timestamps | 0.705 | 0.700 | 1.023 |
| Restore all after 320 edits | 13.111 | 7.486 | 0.747 |
| Restore one edited file | 0.141 | 0.117 | 0.100 |

All nine full restores returned the same content hash. Each separate
one-file restore produced just the selected file. Full restore time for
beta 2 ranged from 7.33 to 10.09 s. Median CPU time fell from 5.37 to
4.30 s and median peak RSS from 157 to 124 MiB. Snaper was about ten
times faster at full restore here. The comparison measures end-to-end
CLI behaviour. It does not establish equivalent durability guarantees
or isolate the cause of the gap. Sovrel synchronizes every restored file
before publication and refuses to replace an existing destination.

The [final CLI rerun](benchmarks/restore-s3-beta2-final.jsonl) used
the same workload for three further trials of beta 2 alone. Median full
restore time was 8.938 s, median CPU time was 4.424 s
and median peak RSS was 136.2 MiB. The selective restore took
0.094 s. All three full restores matched the earlier checksums.
This series is separate from the rotating comparison.

## Safety and compatibility

* The repository format stays unchanged. On macOS and Linux, the v0.4.16
  CLI created a repository and restore point. The candidate restored that
  point, made new backups and verified them. The old CLI could read the
  new points. This covered AES-256-GCM, XChaCha20-Poly1305 and encryption
  off. A downgrade can still require review of a new local change baseline
  before cleanup, as described in [the beta 1 report](engine-050-results.md).
* Regression tests cover interrupted restore, a concurrent destination file,
  stale pack locations, malformed unselected paths, hard links across pages,
  path selection, change-index growth from two to five pages, collisions
  in cache hints and corrupted or missing data. A file that changes while
  being read is never assumed to be safe for cache reuse.
* A round trip through the local change database exercised 44,374,741
  synthetic records (1,064,993,784 bytes). It reuses buffers and repeated
  rows to exercise storage limits. Separate tests exercised 1,048,576
  generated names, 1,000,000 entries across 123 authenticated pages, a
  verification ledger of 950,000 records and two generations of a 1 GiB
  source with a leading insertion. Both large restores passed SHA-256 checks.
* macOS ARM64 passed 552 top-level tests, with 23 skips. Linux ARM64
  passed 555, with 25 skips. These are counts from the main Go suites,
  excluding subtests and the separately enabled cases above. The macOS
  race detector passed on the engine, CLI, maintenance, storage, worker
  pool and fleet packages. CLI browsing was rerun with the race detector
  after the final change. Go vet passed.
* On an isolated Linux memory volume, the 200,000-file integration test
  restored two generations. It checked SHA-256 for 200,000 and 200,025
  files respectively, and checked hard links, symbolic links, exclusions
  and file modes. The macOS stress run of that size was stopped because
  it competed with the Linux disk workload. The macOS rerun passed with
  3,200 and 3,225 files. The process-death tests resumed interrupted
  restores. A separate Linux run covered permissions and an actual full
  filesystem under an unprivileged user.
* Windows ARM64 and x64 CLI and test binaries compiled. The Windows VM
  remained in the stopping state, so there is no native Windows result for
  this build. Installer, live service, external SMB and SQL checks were
  outside this run.

## Build provenance

The two-million-file table uses the last local CLI build. The [earlier
large-tree run](benchmarks/scale-beta2-early.jsonl) is retained separately.
The full million-file disk test used the same restore engine before the
final CLI browse and version-label changes. The in-memory test and the
rotating S3 trials were earlier development builds, before the final
in-place grouping and listing changes. Each dataset records the measured
Linux binary's SHA-256. These local runs do not qualify a release or
predict performance over a WAN.

## Reproduce

Use the [large-tree driver](../tests/benchmark-million.py) inside a disposable
Linux environment. Use a fresh private directory for each run. Allow room
for the sources, restored copies, inodes and cache. The test intentionally
leaves the test repository and private recovery material inside that directory.
Destroy the disposable environment after the check.

```sh
umask 077
go build -trimpath -buildvcs=false -ldflags '-s -w' -o ./sovrel-test ./cmd/sovrel
python3 tests/benchmark-million.py "$(mktemp -d)" ./sovrel-test --files 2000000 --width 32768
python3 tests/benchmark-million.py "$(mktemp -d)" ./sovrel-test --compare /path/to/beta1 --files 2000000
python3 tests/benchmark-million.py "$(mktemp -d)" ./sovrel-test --files 1000000 --width 4096 --full-restore
SOVREL_LARGE_TEST=1 SOVREL_MILLION=1 SOVREL_CHANGE_VOLUME=1 go test -count=1 -p 1 \
  -run '^Test(StreamCommittedDirectory|LargeChangeIndex|OneGiBRecovery|MillionDirectoryNames|LedgerBeyondLegacyLimit)$' \
  ./internal/engine ./internal/maint
SOVREL_STRESS_TEST=200000 go test -count=1 -timeout 60m -run '^TestThousandsOfFilesRoundTrip$' ./internal/app
```

For the memory-backed experiment, add `--restore-parent /dest` with an
empty private tmpfs of 4,500 MiB and at least 1,150,000 inodes on a
separate mount, and raise the container memory limit to 7,300 MiB.
Use the [S3 harness](../tests/benchmark-snaper.py) with the two beta
executables and Snaper, passing `--files 32000 --workers 2 --runs 3 --restore-changed-only`.
