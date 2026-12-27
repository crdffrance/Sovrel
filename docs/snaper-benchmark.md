# Comparing Sovrel with Snaper on disposable S3 storage

Run [the isolated comparison](../tests/benchmark-snaper.py) on a local Docker engine with a Unix socket. It supports Linux ARM64 executables on a matching CPU. The default comparison uses three read-only executables. Do not copy existing configurations, keys or repositories.

## Reproduce the test

1. Use the CLI from the [signed Sovrel v0.4.16 Linux release](https://github.com/crdffrance/Sovrel/releases/tag/v0.4.16) and build the candidate CLI with the same target architecture. Verify the release archive and the candidate's source revision before running.
2. Get the Linux ARM64 binary from [Snaper's official downloads](https://docs.datashelter.tech/cli/requisites/install/). Make the downloaded file executable. The vendor's latest download may change. Record the SHA-256 digest and version alongside each result.
3. Preload the two Docker images referenced in the script. Neither image is downloaded automatically during the benchmark.
4. Save the JSON lines on the host.

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly -trimpath \
  -buildvcs=false -ldflags "-s -w" \
  -o /path/to/sovrel-v0.5.0 ./cmd/sovrel
docker pull rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c
docker pull mcr.microsoft.com/playwright/python@sha256:678457c4c323b981d8b4befc57b95366bb1bb6aa30057b1269f6b171e8d9975a
python3 tests/benchmark-snaper.py \
  --snaper /path/to/snaper-linux-arm64 \
  --baseline /path/to/sovrel-v0.4.16 \
  --candidate /path/to/sovrel-v0.5.0 \
  --files 3200 --runs 3 --workers 2 > comparison.jsonl
```

A run uses a new RustFS server with networking disabled. Its only network interface is loopback, shared with an unprivileged client container. The S3 service uses synthetic credentials and accepts requests over HTTP inside that private network namespace. The client sees one read-only executable and no host source tree. There are no published ports. The synthetic sources, restores, local state and S3 storage live in disposable containers. Each container has a limit of two CPUs and 2 GiB of RAM.

## Workload and checks

Each repetition rotates the order of the products. Each product gets a fresh repository. Files are deterministic 2 KiB binary payloads, grouped into directories of up to 512 files. The content is mostly incompressible. The script runs four stages.

1. Back up the entire source.
2. Repeat without touching any file.
3. Replace 1% of the contents without changing lengths.
4. Update all file timestamps without changing any contents.

After each backup the script restores the latest point in a new directory. It compares all expected paths and the exact bytes for every file. An incorrect result terminates the trial. A per-stage SHA-256 over all file contents in deterministic order allows further comparison across runs. Checking the latest point establishes recoverability of that dataset. It cannot distinguish separate snapshots with identical content. It does not validate restored ACLs, ownership, hard links or timestamps.

After the full restore in stage 3 the script also restores the changed file `group-0000/file-00000000.bin` alone in another new directory. It checks the bytes and rejects any extra file. This measures a warm selective restore with `--path` in Sovrel or `--include` in Snaper. The JSON result is under `restore.selective`.

For larger runs, replace `--files 3200` with `--files 32000 --restore-changed-only`. This still runs all four backups. It restores the full tree and the selected file only after stage 3. Missing `restore` keys in the output indicate an untested stage.

Sovrel uses AES-256-GCM and automatic compression. Snaper runs with an encryption key file and compression enabled. The optional Snaper MD5 checksum is off. Snaper's scheduler, crontab management and agent stay disabled. Snaper's S3 rate setting remains at 100 requests per second. Both products use the requested worker count, though the two CLIs apply concurrency to different work.

The timer starts just before each CLI launch and stops after exit. CPU time and maximum resident memory come from the client process. Container setup, initialization, fixture creation, the server's own resource use, and independent post-restore checks are excluded. Report medians over whole trials. One-off timings should be labelled exploratory.

These are end-to-end CLI times for each tool with its own data layout, checks and write durability behavior. The benchmark cannot establish equivalence of those guarantees. Real filesystems with other users, very large metadata indexes, different compression ratios, WAN latency and VPNs may change the result substantially.

## Testing 0.9.0

The default change step still rewrites one file per hundred. Use `--change-percent 10` to rewrite every tenth file, including the first one. Each run compares the SHA-256 digest of every checked tree with the same stage from the other products and trials. Use the same input parameters, worker count and filesystem across products. Keep the CPU and storage idle during timed operations.

```sh
python3 tests/benchmark-snaper.py --baseline "$base" --candidate "$candidate" --snaper "$snaper" \
  --files 3200 --runs 3 --workers 4 --mixed --loose-files --client-volume --change-percent 10
python3 tests/benchmark-snaper.py --candidate "$candidate" --files 32000 --workers 4 \
  --client-volume --runs 1 --restore-changed-only --diagnostics
```

The optional diagnostic run records only aggregate Sovrel restore timing lines. Keep diagnostic timings separate from comparisons. The 0.9 reader can budget four to eight authenticated packs, depending on concurrency and available memory. See [measurements and limitations](benchmarks/engine-090.md).

### Four builds and regression checks

The optional `--previous` argument adds a fourth Linux executable, typically
the previous beta. All versions see the same synthetic source bytes and
worker limit. Use a separate, empty output file per workload. The benchmark
checks each restore independently and records input/output blocks, major
faults and CPU and wall time for each child. A full Sovrel repository
verification follows the selective restore. Snaper has no equivalent
verification step in this test.

```sh
python3 tests/benchmark-snaper.py --baseline "$base" --previous "$r5" \
  --candidate "$candidate" --snaper "$snaper" --tiny-tree --client-volume \
  --files 1000000 --runs 4 --workers 4 --restore-changed-only > million.jsonl
python3 tests/snaper-report.py --max-regression-percent 10 million.jsonl > million.csv
```

The optional gate compares each candidate median to the previous beta
(or baseline without `--previous`). It needs at least three balanced trials,
exits unsuccessfully on a regression beyond the chosen percentage and
rejects mixed builds, diagnostic runs, partial verification series and
differences in restored content. Do not mix diagnostics with timed results.
Keep the raw measurements even when a check fails.

Use `--files 100000` for a shorter initial check. Reserve at least 120 GB
for the client alone before a 10,000,000-file changed-only run, plus space
for the repository and filesystem overhead. Use a dedicated test host.
Repeat with `--change-percent 1`, `10` and `50`. For interruption tests use
`tests/benchmark-million.py` with `--interrupt-restore --full-restore` in
a private scratch directory. The interruption targets only its child.

The loopback-only Go S3 benchmark accepts `SOVREL_BENCH_SHAPE=stream` and
`SOVREL_BENCH_GIB=10` (1 through 100). It writes a reproducible file in
bounded buffers and checks its SHA-256 after restore. Set the Go test
timeout to cover the configured upload and download limits. Provision
space on both client and local S3 volumes before running. The local
space check reserves four times the payload plus 1 GiB, or eleven times
plus 1 GiB for eight alternating restores. A separate S3 disk must be
checked independently.

## Beta 14 results

A 1% edit in a tree of a million files exposed a slow path. At file
819,200 both the initial upload and the incremental upload cross an
8,192-item pack boundary. One folder needed four verified packs.
The three-pack planner could drop the directory optimization for
the entire selection. The [regression test](../internal/maint/restore_leaf_linux_test.go)
covers 12,096 files around this boundary. It planned zero folders on
beta 13 and all three on beta 14.

The Linux writer can use all four existing cache slots exclusively for
that folder. Other writers wait for it to finish. A fifth pack still
triggers the usual fallback. The [limits and write checks](backup-throughput.md)
continue to apply. No repository format change is required.

### Method

Use the reproduction command above with just the candidate and Snaper
and replace the benchmark arguments with the following.

```sh
python3 tests/benchmark-snaper.py \
  --snaper /path/to/snaper-linux-arm64 --candidate /path/to/sovrel-v0.5.0 \
  --files 1000000 --client-volume --workers 2 --runs 1 \
  --tiny-tree --restore-changed-only
```

The tiny tree uses a different deterministic 32-byte value for every
file and up to 4,032 files per folder. This stresses directory and file
creation. It is not representative of a large media archive. Each client
has a new Btrfs volume and a fresh isolated RustFS server. Limits are
two CPUs and 4 GiB per container. Times are seconds. The one-file
restore follows the full restore of the 1% edit. Each check independently
reconstructs the expected bytes and verifies the entire directory tree.

### One million files on S3

The table uses the [candidate run](benchmarks/restore-million-s3-beta14.jsonl)
and a [separate Snaper control](benchmarks/restore-million-s3-snaper-control-beta14.jsonl).
Each restore ran without concurrent QA workloads. For the control, use
just the Snaper executable and omit the final timestamp-only backup
from `STAGES` in a temporary copy of the script. It occurs after all
restore measurements. The first Snaper restore took 157.767 s
while other tests were active. The original measurements are retained
for transparency and excluded from this comparison.

| Operation | Beta 14 | Snaper 3.18.2 |
|---|---:|---:|
| Initial backup | 31.997 | 205.807 |
| Unchanged | 8.673 | 5.374 |
| 1% changed | 6.693 | 5.392 |
| Restore one | 1.243 | 1.623 |
| Restore all | 34.904 | 18.985 |
| Full restore CPU seconds | 20.206 | 29.705 |
| Full restore peak RSS (MiB) | 996.039 | 814.871 |

Both full restores matched 1,000,000 expected files. The full restore
took 83.9% more wall time with Sovrel on this one run.
Sovrel used 996.0 MiB of peak resident memory, Snaper 814.9 MiB.
This single result does not predict speed on a WAN, other payload sizes
or other operating systems. The unchanged Sovrel pass read zero bytes
of file content. The edit read 10,000 files and reused 990,000.

The [beta 13 control](benchmarks/restore-million-s3-beta13.jsonl)
restored the same million files in 39.219 s. Beta 14 reduced wall time
by 11.0% on this trial. CPU time fell from 31.84 to 20.21 seconds.
Peak RSS fell from 1,080.2 to 996.0 MiB. The selective restore took
0.85 s on beta 13 and 1.24 s on beta 14. The selective path was unchanged.
A single run cannot establish a trend. Both content digests matched.
Run this control with only `--baseline /path/to/beta13` as the executable
and the same three stages used for the Snaper control.

### [100,000 files on S3](benchmarks/restore-100k-s3-beta14.jsonl)

Use `--files 100000 --runs 3` with the same tiny tree. This series
rotated the order of the two tools. The table shows medians.
The three full restore times were 2.700 / 2.630 / 2.603 s for Sovrel
and 1.983 / 1.695 / 1.723 s for Snaper.

| Operation | Beta 14 | Snaper 3.18.2 |
|---|---:|---:|
| Initial backup | 1.179 | 21.884 |
| Unchanged | 0.737 | 0.621 |
| 1% changed | 0.592 | 0.612 |
| All timestamps changed | 0.838 | 21.271 |
| Restore one | 0.104 | 0.196 |
| Restore all | 2.630 | 1.723 |
| Full restore CPU seconds | 1.159 | 2.065 |
| Full restore peak RSS (MiB) | 112.641 | 142.859 |

### Write scheduling experiments

[Two short trials](benchmarks/restore-windowsize-beta14.jsonl)
used the same 32,000-file S3 restore point within each trial. The order
rotated over three passes. Each pass checked all restored paths and
bytes before clearing its temporary destination. The unmodified ARM64
binary is the reference for each trial.

The first trial doubled the sync batch from 256 to 512 files (`wide`),
doubled the number of writers from two to four (`four`) and tried both
(`widefour`). Combining them decreased median time from 0.809 to 0.729 s
but could quadruple open file counts. The second tried locking workers to
OS threads, reversing sync order, one writer, and overlapping sync with
the next 128 or 256 writes. The best median went from 0.863 to 0.844 s
with more CPU and up to twice as many descriptors. None of those variants
is enabled. Each file still requires successful sync and close before
publication.

### Interrupted and older restores

[Four forced interruptions](benchmarks/restore-resume-beta14.jsonl)
left both published and staged files. Each resumed restore matched
12,800 expected files. The [cross-version trial](benchmarks/restore-compat-beta14.jsonl)
started the restore with beta 13 and completed it with beta 14.
Linux and macOS CLI tests also opened v0.4.16 repositories with
AES-256-GCM, XChaCha20-Poly1305 and encryption off.

### One million files on local storage

Run [the large tree check](../tests/benchmark-million.py) with
`--files 1000000 --width 4032 --workers 2 --full-restore` on an
empty private directory. The [Linux ARM64 results](benchmarks/restore-million-beta14.jsonl)
cover one run on a disposable disk, AES-256-GCM, two workers and
one million distinct 32-byte payloads. The full restore follows
the 1% edit and matched every reference file. The times below
exclude reference generation and comparison.

| Stage | Wall seconds | CPU seconds | Peak RSS (MiB) |
|---|---:|---:|---:|
| Initial backup | 261.322 | 289.650 | 767.4 |
| Unchanged | 72.073 | 127.881 | 619.4 |
| 1% changed | 33.728 | 36.561 | 652.4 |
| Restore one file | 1.555 | 2.630 | 151.4 |
| Restore one folder | 2.086 | 3.119 | 168.4 |
| Restore all | 196.051 | 157.174 | 954.0 |

The local-storage trial above ran under concurrent test load and used
a different filesystem. It checked recovery after the generated source
was removed. Do not compare its times directly with the S3 run or
earlier betas.

## Beta 13 results

A few files in a parent directory could prevent whole-directory
publication throughout a large restore. Linux x64 and ARM64 now
retain a bounded set of authenticated chunks shared by the two
publication paths. Directory writers finish before the remaining
file writers consume those bytes. The [restore limits and fallback
rules](backup-throughput.md) describe when this applies. The backup
path and the repository format are unchanged.

Run the comparison above with beta 12 as the baseline, beta 13 as
the candidate and Snaper 3.18.2. Use three trials, two workers and
`--restore-changed-only`. The clients used Linux ARM64 and an isolated
RustFS server. Each trial restored the 1% edit in a fresh directory
and then selected one file from the same restore point. Checks cover
all paths, directory membership and the exact contents of every file.
All times are medians in seconds unless noted otherwise.

- For the irregular tree use `--client-volume --files 32000 --loose-files`.
  File 500 of each complete group of 512, counting from zero, is
  placed in the root. This changes 62 paths and no payloads.
- For the regular tree use `--client-volume --files 32000`. Both
  client volumes used Btrfs.
- For mixed sizes use `--files 12800 --mixed` on OverlayFS.

### [32,000 small files with 62 files in the source root](benchmarks/restore-loose-beta13.jsonl)

| Operation | Beta 12 | Beta 13 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 1.388 | 1.593 | 1.723 |
| Unchanged | 0.396 | 0.312 | 0.374 |
| 1% changed | 0.509 | 0.461 | 0.427 |
| All timestamps changed | 1.066 | 0.867 | 1.815 |
| Restore one | 0.126 | 0.127 | 0.133 |
| Restore all | 3.963 | 2.702 | 1.657 |
| Full restore CPU seconds | 2.513 | 1.531 | 2.028 |
| Full restore peak RSS (MiB) | 115.7 | 130.3 | 108.0 |

### [32,000 small files in regular directories](benchmarks/restore-regular-beta13.jsonl)

| Operation | Beta 12 | Beta 13 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 1.538 | 1.158 | 1.682 |
| Unchanged | 0.370 | 0.292 | 0.406 |
| 1% changed | 0.400 | 0.435 | 0.414 |
| All timestamps changed | 0.762 | 0.629 | 1.539 |
| Restore one | 0.118 | 0.102 | 0.139 |
| Restore all | 2.375 | 1.957 | 1.411 |
| Full restore CPU seconds | 1.197 | 1.108 | 1.982 |
| Full restore peak RSS (MiB) | 122.4 | 121.1 | 109.6 |

### [12,800 files of mixed sizes](benchmarks/restore-mixed-beta13.jsonl)

| Operation | Beta 12 | Beta 13 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 1.008 | 1.053 | 1.186 |
| Unchanged | 0.179 | 0.214 | 0.252 |
| 1% changed | 0.272 | 0.259 | 0.251 |
| All timestamps changed | 0.443 | 0.476 | 1.389 |
| Restore one | 0.073 | 0.093 | 0.184 |
| Restore all | 1.456 | 1.607 | 0.872 |
| Full restore CPU seconds | 0.846 | 0.787 | 1.197 |
| Full restore peak RSS (MiB) | 106.5 | 106.1 | 110.9 |

On the irregular tree median full restore time fell from 3.963 to
2.702 seconds. The mixed result was slower, and Snaper still finished
all three full restores sooner. The regular and mixed cases do not
use the additional retained chunks. These small samples are sensitive
to storage and CPU load. The backup code did not change.

### Interrupted and older restores

[Three interrupted restores](benchmarks/restore-resume-beta13.jsonl)
with 12,800 files in groups of 511 resumed on beta 13, including
a final directory of 25 files. A [fourth restore](benchmarks/restore-compat-beta13.jsonl)
began on beta 12 with mixed sizes and groups of 512, and resumed
on beta 13. Each restore matched all expected files.

### One million files on local storage

Run [the large tree check](../tests/benchmark-million.py) with
`--files 1000000 --width 4032 --workers 2 --full-restore` on an
empty private directory. The test harness discarded only its generated
source after the final backup and regenerated expected bytes independently. The [Linux ARM64 results](benchmarks/restore-million-beta13.jsonl)
cover one run on a disposable disk, AES-256-GCM, two workers and
one million distinct 32-byte payloads. The full restore follows
the 1% edit and matched every reference file. The times below
exclude reference generation and comparison.

| Stage | Wall seconds | CPU seconds | Peak RSS (MiB) |
|---|---:|---:|---:|
| Initial backup | 49.308 | 55.499 | 711.5 |
| Unchanged | 26.511 | 30.507 | 627.0 |
| 1% changed | 19.300 | 21.575 | 670.4 |
| Restore one file | 1.122 | 1.981 | 151.7 |
| Restore one folder | 1.455 | 2.320 | 168.2 |
| Restore all | 76.429 | 76.189 | 1011.0 |

## Beta 12 results

A fresh Linux restore can now synchronize a staged directory in
parallel with its last batch of file syncs. Both results are required.
The planner can also start one authenticated read ahead when pack
retrieval is slow. See [eligibility and recovery](backup-throughput.md).
There is no change to backup processing or the repository format.

### Linux client on OverlayFS

The [small-file run](benchmarks/restore-s3-beta12.jsonl) used
`--files 32000 --restore-changed-only`. The [mixed run](benchmarks/restore-mixed-s3-beta12.jsonl)
used `--files 12800 --mixed --restore-changed-only`. Each row shows
median wall seconds from three trials per CLI. The first two columns
use beta 11 and beta 12. All 18 full and 18 single-file restores
matched expected paths and bytes.

| Operation | Beta 11 | Beta 12 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Small, initial | 0.959 | 0.962 | 1.774 |
| Small, unchanged | 0.307 | 0.267 | 0.366 |
| Small, 1% changed | 0.376 | 0.278 | 0.360 |
| Small, all timestamps changed | 0.580 | 0.726 | 1.235 |
| Small, restore one | 0.102 | 0.086 | 0.108 |
| Small, restore all | 1.831 | 1.522 | 0.807 |
| Mixed, initial | 0.704 | 0.727 | 0.822 |
| Mixed, unchanged | 0.184 | 0.186 | 0.242 |
| Mixed, 1% changed | 0.239 | 0.227 | 0.243 |
| Mixed, all timestamps changed | 0.290 | 0.296 | 0.998 |
| Mixed, restore one | 0.066 | 0.051 | 0.070 |
| Mixed, restore all | 1.122 | 1.217 | 0.694 |

On this run full mixed restore time increased by 8.5% from beta 11.
Full small-file restore time decreased by 16.9%. The backup code is
unchanged. The trials include normal variation in storage and server
response times. Host disk space was limited. The private Go build
cache was cleared during the first small-file trial. Small-file full
restores ranged from 1.41 to 2.69 seconds for beta 12 and 1.74 to
5.07 seconds for beta 11. An earlier run before the failed-fetch fix
measured 2.78 and 2.75 seconds respectively, and the direction of
the mixed result also reversed. These results do not establish a
consistent local speedup. Snaper was faster on both full restores.

### Additional per-pack latency

A separate [timing experiment](benchmarks/restore-delay-beta12.jsonl)
measured the effect of slower reads on the same mixed S3 dataset.
Both Linux test builds inserted a cancellable 100 ms delay immediately
before each call to `engine.ReadPack` in `catalog.readPack` for a verified
cache miss. No delay was added to the standard builds. Using one repository
after the 1% edit, every restore used a fresh destination and verified
all paths and bytes. Four runs per build gave median times of 2.638 s
for beta 11 and 1.950 s for beta 12. The comparison isolates this
scenario from the standard CLI trials. It does not measure internet
throughput or Snaper.

### Linux client on a disposable disk volume

Add `--client-volume` to place the client's temporary data on a fresh
anonymous Docker volume. Docker removes it with the container. This
changes the filesystem for the source, cache and restore destination
together. The server remains isolated on the original writable layer.
The reported client filesystem here was Btrfs. Reproduce this
[two-product run](benchmarks/restore-s3-volume-beta12.jsonl) with the
candidate and Snaper, omitting `--baseline` and using
`--runs 4 --files 32000 --workers 2 --restore-changed-only --client-volume`.
The two CLIs alternated first position. All eight full and eight
single-file restores matched. Median times are wall seconds.

| Operation | Beta 12 | Snaper 3.18.2 |
|---|---:|---:|
| Initial backup | 0.673 | 1.005 |
| Unchanged | 0.213 | 0.328 |
| 1% changed | 0.264 | 0.320 |
| All timestamps changed | 0.435 | 1.046 |
| Restore one | 0.071 | 0.098 |
| Restore all | 1.626 | 0.790 |

### Recovery and compatibility

The [interruption test](benchmarks/restore-resume-beta12.jsonl)
stopped the child restore with both published and staged files on disk.
Three runs started with beta 12. The [fourth run](benchmarks/restore-compat-beta12.jsonl)
started with beta 11 and mixed file sizes. Beta 12 resumed all four runs,
which matched all 12,800 expected paths and contents each time.
Reproduce with the [beta 11 interruption commands](#recovery-and-compatibility-1)
substituting beta 12 for beta 11 and beta 11 for beta 10.

### One million files on local storage

This measurement used the beta 12 build before the fix that shares
a failed fetch between writers. The successful restore required no retries.

Run [the large tree check](../tests/benchmark-million.py) with
`--files 1000000 --width 4096 --workers 2 --full-restore` on an
empty private directory. In this run the harness removed the generated
source tree after the final backup to reduce peak disk use. The reference
bytes were regenerated independently from the file numbers. The [Linux ARM64 results](benchmarks/restore-million-beta12.jsonl)
cover one run on a disposable disk, AES-256-GCM, two workers and
one million distinct 32-byte payloads. The full restore follows
the 1% edit and matched every reference file. The times below
exclude reference generation and comparison.

| Stage | Wall seconds | CPU seconds | Peak RSS (MiB) |
|---|---:|---:|---:|
| Initial backup | 45.587 | 47.397 | 721.3 |
| Unchanged | 6.310 | 7.950 | 580.4 |
| 1% changed | 11.524 | 11.922 | 577.1 |
| Restore one file | 0.879 | 1.521 | 157.1 |
| Restore one folder | 1.096 | 1.661 | 158.5 |
| Restore all | 52.200 | 45.416 | 1016.7 |

## Beta 11 results

Beta 11 changes the Linux restore writer. The backup engine and the
repository format are the same as in beta 10. Run-to-run differences
between those two builds during backup are timing variation.

A fresh restore can now publish selected [whole directories](backup-throughput.md)
with a single no-replace rename. Every file still has to pass authentication,
metadata application, sync, close and final identity checks before publication.
The planner accounts for directories spanning two original packs and a third
incremental pack. It keeps file-by-pack ordering for fragmented inputs when
switching to directory order would revisit an evicted pack.

### Linux client on OverlayFS

The [small-file results](benchmarks/restore-s3-beta11.jsonl) cover
32,000 files of 2 KiB. The [mixed results](benchmarks/restore-mixed-s3-beta11.jsonl)
cover 12,800 files, including 800 of 96 KiB. Use the commands above
with beta 10 as baseline, beta 11 as candidate and Snaper 3.18.2.
Add `--files 32000 --restore-changed-only` for small files or
`--files 12800 --mixed --restore-changed-only` for mixed files.
Each column gives the median of three trials in wall seconds.
All 18 full and 18 single-file restores matched the reference data.

| Operation | Beta 10 | Beta 11 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Small, initial | 0.955 | 0.845 | 1.554 |
| Small, unchanged | 0.220 | 0.226 | 0.321 |
| Small, 1% changed | 0.326 | 0.338 | 0.334 |
| Small, all timestamps changed | 0.595 | 0.571 | 1.211 |
| Small, restore one | 0.081 | 0.097 | 0.109 |
| Small, restore all | 1.985 | 1.701 | 0.984 |
| Mixed, initial | 0.722 | 0.864 | 0.898 |
| Mixed, unchanged | 0.146 | 0.148 | 0.225 |
| Mixed, 1% changed | 0.164 | 0.186 | 0.217 |
| Mixed, all timestamps changed | 0.374 | 0.373 | 1.127 |
| Mixed, restore one | 0.056 | 0.052 | 0.079 |
| Mixed, restore all | 1.266 | 1.190 | 0.695 |

Full restore CPU time dropped from 1.453 to 0.932 seconds for the small
files and from 0.802 to 0.566 seconds for the mixed files. Median peak
client RSS on the mixed restore went from 136.3 to 106.5 MiB. On the small
restore it rose from 123.7 to 130.7 MiB. Elapsed full-restore time fell
by 14% and 6% respectively. The trial ranges overlap, so the exact gains
will vary with storage and load. Snaper remains faster on full restores.
The small-file backup with 1% changed differed by 4 ms between beta 11
and Snaper, within the variation of these trials.

### Linux client on a disposable disk volume

Add `--client-volume` to place the client's temporary data on a fresh
anonymous Docker volume. Docker removes it with the container. This
changes the filesystem for the source, cache and restore destination
together. The server remains isolated on the original writable layer.
The reported client filesystem here was Btrfs. Reproduce this
[two-product run](benchmarks/restore-s3-volume-beta11.jsonl) with the
candidate and Snaper, omitting `--baseline` and using
`--runs 4 --files 32000 --workers 2 --restore-changed-only --client-volume`.
The two CLIs alternated first position. All eight full and eight
single-file restores matched. Median times are wall seconds.

| Operation | Beta 11 | Snaper 3.18.2 |
|---|---:|---:|
| Initial backup | 0.751 | 1.192 |
| Unchanged | 0.225 | 0.336 |
| 1% changed | 0.297 | 0.336 |
| All timestamps changed | 0.519 | 1.065 |
| Restore one | 0.068 | 0.099 |
| Restore all | 1.627 | 0.667 |

### Recovery and compatibility

The [forced-stop results](benchmarks/restore-resume-beta11.jsonl) include
three interruptions in beta 11 with 524, 695 and 49 staged files, plus
an [interruption in beta 10](benchmarks/restore-compat-beta11.jsonl)
with 20 staged files. Each job resumed with beta 11 and all four sets
of 12,800 paths and contents matched the reference. Reproduce with
`tests/benchmark-million.py`, an empty private work directory and
`--files 12800 --width 512 --full-restore --interrupt-restore`. Add
`--mixed --compare /path/to/beta10 --interrupt-with /path/to/beta10`
for the cross-version test. Only use the interruption option with
the disposable test fixture. It terminates the child restore process.

### One million files on local storage

Run [the large tree check](../tests/benchmark-million.py) with
`--files 1000000 --width 4096 --workers 2 --full-restore` on an
empty private directory. The [Linux ARM64 results](benchmarks/restore-million-beta11.jsonl)
cover one run on a disposable disk, AES-256-GCM, two workers and
one million distinct 32-byte payloads. The full restore follows
the 1% edit and matched every reference file. The times below
exclude reference generation and comparison.

| Stage | Wall seconds | CPU seconds | Peak RSS (MiB) |
|---|---:|---:|---:|
| Initial backup | 24.192 | 28.596 | 564.0 |
| Unchanged | 6.575 | 7.992 | 431.0 |
| 1% changed | 7.977 | 8.588 | 647.0 |
| Restore one file | 0.848 | 1.507 | 160.5 |
| Restore one folder | 1.145 | 1.681 | 153.6 |
| Restore all | 68.054 | 71.872 | 1084.8 |

## Beta 10 results

This version keeps the bounded 8 MiB read batch and dispatches cache
misses directly to the next available reader. Each reader owns its
ID calculation. The writer processes results, errors and cache updates
in source order after all readers finish. The restore path is unchanged
from beta 9. There is no repository migration.

### Linux client on OverlayFS

The [small](benchmarks/restore-s3-beta10.jsonl) and
[mixed](benchmarks/restore-mixed-s3-beta10.jsonl) trials used the
commands above with beta 9 as baseline, beta 10 as candidate and
Snaper 3.18.2. Use `--files 32000 --restore-changed-only` for small files
and `--files 12800 --mixed --restore-changed-only` for mixed files.
Each column shows median wall seconds over three rotating runs under
the same two-CPU limit, using two workers. All 18 full and 18 selective
restores after the 1% change matched expected paths and content.

| Workload | Beta 9 | Beta 10 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Small, initial | 1.012 | 0.802 | 1.434 |
| Small, unchanged | 0.229 | 0.230 | 0.343 |
| Small, 1% changed | 0.327 | 0.333 | 0.339 |
| Small, all timestamps changed | 0.860 | 0.700 | 1.419 |
| Small, restore one | 0.098 | 0.099 | 0.105 |
| Small, restore all | 2.147 | 2.305 | 1.217 |
| Mixed, initial | 1.214 | 0.792 | 0.939 |
| Mixed, unchanged | 0.213 | 0.177 | 0.270 |
| Mixed, 1% changed | 0.194 | 0.179 | 0.227 |
| Mixed, all timestamps changed | 0.417 | 0.344 | 1.117 |
| Mixed, restore one | 0.065 | 0.056 | 0.101 |
| Mixed, restore all | 1.404 | 1.464 | 0.680 |

Initial backup CPU decreased from 1.227 to 1.023 seconds for the small
files, and from 1.118 to 0.762 seconds for the mixed set. Unchanged
small files and the 1% change case are close between Sovrel builds.
The 6 ms gap to Snaper for a 1% change on small files is smaller than
the observed run-to-run variation. For full restores, Snaper remains
faster. Times for the same binary under different host loads can
vary significantly. Use comparisons within a series.

The [local upgrade check](benchmarks/restore-compat-beta10.jsonl)
uses the mixed interruption command from beta 8 below, substituting
beta 9 for the previous binary and beta 10 for the candidate. Beta 10
completed the interrupted restore and all 12,800 files matched.

### Linux client on a disposable disk volume

Add `--client-volume` to place the client's temporary data on a fresh
anonymous Docker volume. Docker removes it with the container. This
changes the filesystem for the source, cache and restore destination
together. The server remains isolated on the original writable layer.
The reported client filesystem here was Btrfs. Reproduce this
[two-product run](benchmarks/restore-s3-volume-beta10.jsonl) with the
candidate and Snaper, omitting `--baseline` and using
`--runs 4 --files 32000 --workers 2 --restore-changed-only --client-volume`.
The two CLIs alternated first position. All eight full and eight
single-file restores matched. Median times are wall seconds.

| Operation | Beta 10 | Snaper 3.18.2 |
|---|---:|---:|
| Initial backup | 0.723 | 1.049 |
| Unchanged | 0.238 | 0.351 |
| 1% changed | 0.340 | 0.338 |
| All timestamps changed | 0.468 | 1.049 |
| Restore one | 0.070 | 0.100 |
| Restore all | 1.567 | 0.676 |

## Beta 9 results

These are the medians of three trials per CLI, rotating execution order.
Each trial used an isolated Linux ARM64 client with two CPUs, two
workers and a fresh RustFS server. Both the [32,000 small files](benchmarks/restore-s3-beta9.jsonl)
and the [12,800 mixed files](benchmarks/restore-mixed-s3-beta9.jsonl)
used the beta 8 commands below with beta 8 as baseline and beta 9 as
candidate. The 72 backups were followed at the 1% change stage by
18 full and 18 single-file restores across the three products. Every
checked path and byte matched. Values in the table are wall seconds.

| Workload | Beta 8 | Beta 9 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Small, initial | 0.873 | 0.729 | 1.156 |
| Small, unchanged | 0.233 | 0.249 | 0.341 |
| Small, 320 files changed | 0.321 | 0.280 | 0.327 |
| Small, all timestamps changed | 0.665 | 0.586 | 1.235 |
| Small, restore one changed file | 0.079 | 0.070 | 0.115 |
| Small, restore all | 1.996 | 1.492 | 0.798 |
| Mixed, initial | 0.712 | 0.712 | 0.812 |
| Mixed, unchanged | 0.177 | 0.167 | 0.248 |
| Mixed, 128 files changed | 0.236 | 0.210 | 0.263 |
| Mixed, all timestamps changed | 0.392 | 0.364 | 0.995 |
| Mixed, restore one changed file | 0.060 | 0.067 | 0.083 |
| Mixed, restore all | 1.277 | 1.346 | 0.593 |

Full restores are still slower than Snaper. Small-file full restores
ranged from 1.36 to 2.72 s on beta 9 and from 1.56 to 5.03 s on
beta 8. The wall times vary too much to attribute the full difference
to the code. Mixed full restore CPU fell from 0.777 to 0.689 s, but
median elapsed time increased by 0.069 s. The Linux publisher still
requires a full sync and a successful writer close before exposing each
file. This comparison measures the CLIs as shipped and does not infer
which guarantees the other CLI provides.

### Isolating pack work

Run this command on both checkouts with the same
`internal/engine/pack_perf_test.go` benchmark file.

```sh
go test -run '^$' -bench '^BenchmarkPackRoundTrip$' -count 3 -benchtime=250ms ./internal/engine
```

[Median results](benchmarks/pack-beta9.json) are per pack on macOS ARM64.
The random inputs use a fixed seed. The `text=true` case repeats a 32-byte
pattern. Tests include ID validation and framing, excluding storage I/O.
For 8,192 distinct 32-byte records, parsing went from 3.87 to 1.77 ms
and from 90,202 to 8,245 allocations. Encoding went from 4.66 to
2.81 ms. Parsing 4,096 random 2 KiB records went from 7.15 to 6.40 ms.
The benchmark is synthetic and cannot predict a restore time on disk.

### Restore recovery

[Four interrupted tests](benchmarks/restore-resume-beta9.jsonl)
covered three beta 9 interruptions and a beta 4 interruption. A
[separate mixed run](benchmarks/restore-compat-beta9.jsonl) interrupted
beta 8 and resumed with beta 9. Each resumed tree matched all 12,800
expected files. Reproduce using the interruption commands below with
the corresponding versions.

### One million files

The [one-million-file check](benchmarks/restore-million-beta9.jsonl) used
`tests/benchmark-million.py` with `--files 1000000 --width 4096 --full-restore`
on a disposable Linux disk layer (3 CPUs, 7,300 MiB memory limit, 2 workers).
Each file was a distinct deterministic 32-byte payload. Initial backup
took 48.33 s, unchanged 11.65 s and 1% changed 13.46 s. The last run read
10,000 files and reused 990,000. Restoring one old file took 0.85 s, a
4,096-file directory took 1.30 s and the entire changed snapshot took
77.95 s with 1,047 MiB peak CLI RSS. Validation compared all expected names
and bytes after each restore, outside the timer.

This was a single run under load. It was slower than the previous
[beta 8 run](benchmarks/restore-million-beta8.jsonl) of 52.22 s for the
full restore. These runs happened separately. There is no paired Snaper
measurement at this scale or evidence of a speedup at this scale.

## Beta 8 results

Compare beta 8 against beta 6 and Snaper 3.18.2 with three runs in
rotating order, two workers and `--restore-changed-only`. The two
[small](benchmarks/restore-s3-beta8.jsonl) and
[mixed](benchmarks/restore-mixed-s3-beta8.jsonl) datasets use
`--files 32000` and `--files 12800 --mixed` respectively. The mixed
dataset contains 12,000 files of 2 KiB and 800 files of 96 KiB.
All 18 complete and 18 single-file restores matched the expected
paths and bytes. Times below are median wall seconds on Linux ARM64.

| Workload | Beta 6 | Beta 8 | Snaper |
|---|---:|---:|---:|
| Small, initial | 0.761 | 0.733 | 1.003 |
| Small, unchanged | 0.247 | 0.250 | 0.341 |
| Small, 320 files changed | 0.301 | 0.298 | 0.337 |
| Small, all timestamps changed | 0.485 | 0.469 | 1.000 |
| Small, restore one changed file | 0.062 | 0.071 | 0.095 |
| Small, restore all | 1.486 | 1.440 | 0.625 |
| Mixed, initial | 0.738 | 0.708 | 0.781 |
| Mixed, unchanged | 0.266 | 0.181 | 0.261 |
| Mixed, 128 files changed | 0.307 | 0.204 | 0.264 |
| Mixed, all timestamps changed | 0.652 | 0.332 | 0.973 |
| Mixed, restore one changed file | 0.062 | 0.051 | 0.137 |
| Mixed, restore all | 3.841 | 1.002 | 0.433 |

Beta 8 groups input files up to the single-chunk boundary while
preserving the 8 MiB batch limit. On the mixed incremental backup
Sovrel read exactly 128 files (256 KiB) and reused 12,672. Median CPU
time fell from 0.227 to 0.138 s. Changes on uniform small files
were less conclusive. Mixed full restore CPU fell from 2.033 to
0.553 s with the grouped publication changes first measured in beta 7.
Median peak RSS for mixed full restores was 134 MiB for beta 6,
124 MiB for beta 8 and 101 MiB for Snaper. On the small-only restore,
the respective values were 141, 125 and 105 MiB. Full restores
remained about 2.3 times slower than Snaper on both datasets.
Each output still requires a successful full file sync and close
before publication. The comparison does not isolate the cost of
these requirements or test Snaper's behavior on a power outage.

For the [local mixed runs](benchmarks/restore-mixed-beta8.jsonl),
use the beta 7 local procedure with beta 6 and beta 8. Times for the
512-file directory were 0.156 and 0.161 s on beta 6, 0.089 and 0.088 s
on beta 8. Complete restores took 2.957 and 2.522 s on beta 6,
0.726 and 0.685 s on beta 8. The local workload uses 32-byte small
files and 96 KiB medium files.

[Four interrupted restores](benchmarks/restore-resume-beta8.jsonl)
recovered 12,800 small files each. Three began on beta 8 and one
on beta 4. The [mixed compatibility run](benchmarks/restore-compat-beta8.jsonl)
used the following options with beta 8 as the primary CLI.

```sh
python3 tests/benchmark-million.py /empty/private/scratch /path/to/beta8 \
  --files 12800 --width 512 --mixed --full-restore --compare /path/to/beta6 \
  --interrupt-restore --interrupt-with /path/to/beta6
```

The first downgrade pass read 79,027,200 bytes to rebuild local hints.
It reused all content without uploading it again. The six subsequent
alternating passes required no source content reads or content uploads.
Beta 8 resumed beta 6's interrupted restore and verified all files.

The [million-file disk run](benchmarks/restore-million-beta8.jsonl) used
the beta 4 local protocol with 32-byte files, 4,096 per directory.
Beta 8 took 29.443 s initially, 4.943 s unchanged and 8.996 s with 10,000
replacements. The restore took 0.611 s for an older file, 0.850 s for a
directory and 52.218 s for the entire tree (52.67 CPU seconds, 1,099 MiB
peak RSS). All checks passed. This single run used a local encrypted
repository. It does not measure Snaper or predict remote S3 performance.

## Beta 7 results

The [small-file comparison](benchmarks/restore-s3-beta7.jsonl) used the
same 32,000 files as beta 6. The [mixed S3 comparison](benchmarks/restore-mixed-s3-beta7.jsonl)
used `--mixed --files 12800`. The file at zero-based offset 7 in every 16
is 96 KiB. The others are 2 KiB. Both used `--restore-changed-only`,
two workers, three rotations and independent path and byte checks.
All 18 full and 18 selective checks passed.

| Median full restore | Beta 6 | Beta 7 | Snaper 3.18.2 |
|---|---:|---:|---:|
| 32,000 small files | 1.395 s | 1.384 s | 0.630 s |
| 12,800 mixed files | 4.361 s | 0.890 s | 0.424 s |

Mixed restore CPU time dropped from 2.144 to 0.540 s. Peak RSS increased
from 134 to 145 MiB. A medium file no longer forces the adjacent small
files into individual syncs. The small-only change was within run-to-run
variation. On mixed backups with 1% edits, beta 7 took 0.307 s versus
0.255 s for Snaper.

[Local mixed restores](benchmarks/restore-mixed-beta7.jsonl) used
`benchmark-million.py --files 12800 --width 512 --mixed --full-restore`
with two workers. Here the smaller files were 32 bytes. Beta 6 took
2.475 and 3.356 s. Beta 7 took 0.676 and 0.667 s. Each run also restored
a 512-file directory and an older file. All byte checks passed.

The [interruption test](benchmarks/restore-resume-beta7.jsonl) used
12,800 small files. All four recoveries passed, including a beta 4
interruption with 251 staged files. On [one million small files](benchmarks/restore-million-beta7.jsonl),
the complete restore took 53.684 s. Every path and file content matched.

## Beta 6 results

The [beta 6 comparison](benchmarks/restore-s3-beta6.jsonl) used local S3,
Linux ARM64, two workers, three repetitions in rotating order and 32,000
files. Run with `--restore-changed-only` and the beta 4 baseline. Times
are median seconds per CLI invocation. All nine full restores matched
the expected contents and paths. Each selective restore recovered just
the requested file.

| Operation | Sovrel beta 4 | Sovrel beta 6 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 0.798 | 0.749 | 1.068 |
| Unchanged | 0.240 | 0.232 | 0.339 |
| Changed 320 files | 0.286 | 0.294 | 0.337 |
| Touched every timestamp | 0.482 | 0.471 | 0.992 |
| Restore one changed file | 0.063 | 0.065 | 0.097 |
| Restore all files after edits | 1.751 | 1.301 | 0.631 |

Full restore time fell by 25.7% relative to beta 4. Snaper remained
about 2.1 times as fast on full restores. Ranges were 1.677–2.197 s
for beta 4, 1.276–1.323 s for beta 6 and 0.618–0.635 s for Snaper.
Median CPU seconds were 1.075, 0.919 and 0.826 respectively. Median
peak RSS was 137, 164 and 111 MiB. The fast path used more memory on
this workload. The restore changes did not alter the backup code.

A [separate local disk test](benchmarks/restore-sparse-beta6.jsonl)
used `tests/benchmark-million.py` with `--files 12800 --width 8 --full-restore`
on fresh scratch directories. Two runs per binary in ABBA order covered
1,600 small directories. Beta 5 took 2.499 and 1.983 s. Beta 6 took
0.508 and 0.451 s by allowing several directories to share a group.
All 12,800 files matched in every restore. This experiment used
generated 32-byte files, a local encrypted repository, three CPUs
and two workers. It did not time Snaper.

The [interruption tests](benchmarks/restore-resume-beta6.jsonl)
checked three beta 6 restarts plus one upgrade from beta 4 with
299 named staging files. All four restored exactly 12,800 files.
The median beta 6 restart took 0.529 s. The cross-version restart
took 0.625 s. Both figures exclude pre-interruption work and the
independent content comparison.

On the [million-file disk workload](benchmarks/restore-million-beta6.jsonl)
described in the beta 4 section, beta 6 took 26.006 s initially,
4.697 s unchanged and 6.955 s with 10,000 replacements. Restoring
one old file took 0.682 s, a 4,096-file directory took 0.939 s and
all files took 53.456 s (56.64 CPU seconds, 1040 MiB peak RSS).
The independent comparisons matched every expected file. These are
single runs with generated 32-byte files, separate from the S3 series.

## Beta 5 results

The [beta 5 trials](benchmarks/restore-s3-beta5.jsonl) used the beta 4
Linux ARM64 executable as the baseline with `--files 32000 --runs 3
--workers 2 --restore-changed-only`. The table shows median CLI times in
seconds. For each of the nine full restores the independent checks found
the expected paths and bytes. All nine selective restores matched too.

| Operation | Sovrel beta 4 | Sovrel beta 5 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 0.789 | 0.713 | 1.024 |
| Unchanged | 0.258 | 0.236 | 0.340 |
| Changed 320 files | 0.307 | 0.297 | 0.330 |
| Touched every timestamp | 0.525 | 0.473 | 0.959 |
| Restore one changed file | 0.068 | 0.068 | 0.099 |
| Restore all files after edits | 1.717 | 1.535 | 0.642 |

Beta 5 reduced the median full restore time by 10.6% relative to beta 4.
Full restores ranged from 1.663 to 1.726 s for beta 4, 1.453 to 1.591 s
for beta 5 and 0.623 to 0.656 s for Snaper. Snaper remained about 2.4
times as fast on this operation. Median CPU seconds were 1.048, 0.984
and 0.853 respectively. Median peak RSS was 140, 141 and 104 MiB.
This revision changed the restore path. Differences in backup times
should be treated as variation between runs.

The [interruption tests](benchmarks/restore-resume-beta5.jsonl) used the
12,800-file workload below. The private test child was interrupted with
both published and pending files. On supported Linux filesystems the
test counts unnamed files using the test child's open descriptors before
stopping it. Each run checked the authenticated resume marker and all
recovered contents. The median time for the three resumed beta 5 restores
was 0.541 s. The [previous series](benchmarks/restore-resume-beta4.jsonl)
had a median of 4.149 s. The exact interruption points varied.
In a fourth trial, beta 5 also resumed a beta 4 restore with 187 named
staging files left on disk. All 12,800 files matched in 0.560 s of CLI
time plus independent validation. To reproduce the cross-version test,
add `--interrupt-with /path/to/sovrel-beta4` to the interruption command.

## Beta 4 results

### 32,000 files on local S3

The [comparison with the released CLI](benchmarks/restore-s3-beta4-stable.jsonl)
used Linux ARM64, two workers, three repetitions in rotating order and
`--files 32000 --restore-changed-only`. Times below are medians in
seconds. All nine full restores matched the edited tree. All nine
selective restores returned just the requested file with the expected bytes.

| Operation | Sovrel v0.4.16 | Sovrel beta 4 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 1.023 | 0.744 | 1.030 |
| Unchanged | 0.432 | 0.238 | 0.353 |
| Changed 320 files | 0.540 | 0.287 | 0.336 |
| Touched every timestamp | 1.251 | 0.480 | 1.014 |
| Restore one changed file | 0.142 | 0.071 | 0.095 |
| Restore all files after edits | 15.512 | 1.765 | 0.657 |

Full restores took 15.04–19.82 s on v0.4.16, 1.70–1.90 s on beta 4
and 0.63–0.78 s on Snaper. Median CPU seconds were 5.02, 1.11 and
0.86 respectively. Median peak RSS was 148, 132 and 111 MiB.
The gain depends on workload. In the [3,200-file series](benchmarks/restore-s3-beta4-3200.jsonl),
which checked recovery after **each** backup, median full restore times
over 12 restores per product were 1.603, 0.250 and 0.132 s. The initial
backup on that smaller dataset took 0.233 s on v0.4.16 and 0.240 s on
beta 4. The selective restore took 0.045 and 0.050 s respectively.

### Incremental comparison against beta 3

These [raw trials against beta 3](benchmarks/restore-s3-beta4.jsonl) used
Linux ARM64, two workers, three repetitions in rotating order and
`--files 32000 --restore-changed-only`. To reproduce, use the beta 3 CLI
for `--baseline` in the command above. Each row gives the median number
of seconds per CLI invocation. The workload and integrity checks are
described above. Binary hashes are in the results.

| Operation | Sovrel beta 3 | Sovrel beta 4 | Snaper 3.18.2 |
|---|---:|---:|---:|
| Initial backup | 0.790 | 0.784 | 1.078 |
| Unchanged | 0.259 | 0.254 | 0.336 |
| Changed 320 files | 0.314 | 0.292 | 0.336 |
| Touched every timestamp | 0.612 | 0.511 | 0.984 |
| Restore one changed file | 0.087 | 0.069 | 0.098 |
| Restore all files after edits | 7.765 | 1.711 | 0.652 |

Beta 4 reduced median full restore time by 78%. Snaper still finished
the full restore about 2.6 times as fast. The three full restores took
7.52–16.13 s on beta 3 and 1.64–1.79 s on beta 4. Median CPU time fell
from 4.08 to 1.10 CPU seconds. Median peak RSS rose from 137 to 140 MiB.
Snaper used 0.86 CPU seconds and 102 MiB. Small differences in backup
time can fall within run-to-run variation.

The changes reduce allocation when writing manifest pages and speed up
decoding of the common single-chunk record. Other layouts still go
through the standard JSON decoder. On supported Linux filesystems
[Sovrel overlaps file syncs](backup-throughput.md#restoring-a-large-tree)
and checks every result before publication. This experiment measures
local S3 and client filesystem overhead. It does not measure internet
latency or establish equivalent durability guarantees between products.

### One million files on local disk

The [disk-backed run](benchmarks/restore-million-beta4.jsonl) used
`tests/benchmark-million.py` with `--files 1000000 --width 4096 --full-restore`
on Linux ARM64. The container had three CPUs and 7,300 MiB of memory.
The source, AES-256-GCM repository and destinations all used the
writable disk layer. Two workers processed generated 32-byte files.

| Operation | Wall seconds | Result |
|---|---:|---|
| Initial backup | 28.508 | 1,000,000 files read |
| Unchanged backup | 4.522 | 1,000,000 reused, zero content sent |
| Changed 1% | 6.579 | 10,000 read and 990,000 reused |
| Restore an older file | 0.713 | 1 matched |
| Restore the first directory | 0.969 | 4,096 matched |
| Restore the full edited tree | 77.965 | 1,000,000 matched |

The full restore used 94.41 CPU seconds and peaked at 1,174 MiB of RSS.
Independent path and byte comparisons ran after the timers stopped.
The path table and decoded entries still scale with file count.
A single run on tiny files does not predict the time or memory needed
for a production tree with tens of millions of paths. The older
[beta 2 disk run](engine-050-beta2.md#complete-restores) included a
deliberate pause and competing workloads. It is not a timing baseline.

For the [memory-backed control](benchmarks/restore-million-beta4-memory.jsonl),
the source and repository remained on disk. A separate empty tmpfs
of 4,500 MiB with 1,150,000 inodes was used with `--restore-parent /dest`.
This exercises individual syncs instead of Linux asynchronous groups.
All 1,000,000 files matched in the subsequent check. The restore took
12.504 s and peaked at 1,200 MiB of RSS. This is a separate trial with a
different target and does not include physical device latency.

### Crash recovery with small files

Run the following on a disposable disk-backed Linux volume with native
asynchronous sync support. The test stops only its own offline restore
child, after finding both published files and a group of staged files.
It checks the snapshot marker, resumes into the same destination,
compares each file and checks the final count. The synthetic repository
and recovery identity belong to this isolated test. Discard its private
scratch directory afterwards.

```sh
python3 tests/benchmark-million.py "$(mktemp -d)" /path/to/sovrel-v0.5.0 \
  --files 12800 --width 512 --workers 2 --full-restore --interrupt-restore
```

All [three interruptions](benchmarks/restore-resume-beta4.jsonl) left mixed
directories. They contained 59, 173 and 20 staged files respectively.
Each resumed restore produced 12,800 matching files. The reported resume
time excludes work done before interruption.

## Earlier measurements on Linux ARM64

The measured CLIs ran in local Docker containers on an ARM64 Mac. The Sovrel candidates were built with Go 1.27.5 from the development worktree based on `375dacedae64`. Each JSON record identifies the binary by its SHA-256 digest.

| CLI | SHA-256 |
| --- | --- |
| Sovrel v0.4.16 | `584252fcae8227ed916b74873209e53690ab56c67abb29d3d8fba0d5f3dcbbb3` |
| Sovrel 0.5.0-beta.1, first build | `c46bfac8efe400412df81e8b7b16176d926cbaddc9b4a66ca3fe9bbc4092e829` |
| Sovrel 0.5.0-beta.1, second build | `e54b3e5d8a4aeb2cc203d13ed24797a68128ae8b84e5605f045ac4801816dfde` |
| Snaper 3.18.2 | `3f2d4697c2a3ea466130bbf5d2fb1d9a66e0cd318a7ef4ea266564df6d838236` |

The first build was used for the 3,200-file comparison and exploratory 32,000-file run. The second build can reuse cached pack locations immediately after an initial backup. The repository format and read protections stay the same. Compare the products within each series. Combining these series would mix different builds, restore schedules and host load.

### Repeated comparison on 3,200 files

The [3,200-file results](benchmarks/snaper-3200.jsonl) cover 6.25 MiB per full backup, two workers and three repetitions. The table shows median wall time in seconds. All 36 full restores and nine selective restores passed the independent byte checks.

| Operation | Sovrel v0.4.16 | Sovrel 0.5.0-beta.1 | Snaper 3.18.2 |
| --- | ---: | ---: | ---: |
| Initial backup | 0.261 | 0.232 | 0.227 |
| No changes | 0.161 | 0.149 | 0.187 |
| Change 32 files | 0.175 | 0.121 | 0.180 |
| Touch every file | 0.181 | 0.149 | 0.297 |
| Restore all after changing 32 files | 1.459 | 1.270 | 0.140 |
| Restore one changed file | 0.041 | 0.038 | 0.058 |

The first candidate reduced backup time by 31% compared with v0.4.16 on the 1% change run. Median client CPU time for that backup was 0.061 s versus 0.106 s for v0.4.16 and 0.075 s for Snaper. Median peak memory for that operation was 37.7 MiB, 41.4 MiB and 41.7 MiB respectively. Both Sovrel versions read exactly 64 KiB of source data in that run. Neither read any source contents on the unchanged pass. Updating timestamps still required rereading all files, but uploaded no new file contents.

Across all 12 full restores per tool, median time was 1.464 s for v0.4.16, 1.326 s for the candidate and 0.139 s for Snaper. The candidate overlaps local file syncs while keeping the transfer limit, authentication, per-file sync and no-replace publication. Median client CPU time on those restores rose from 0.504 s to 0.519 s. Snaper was substantially faster on full restores. With such short operations, differences of a few milliseconds can easily come from startup or host load.

### Exploratory run under varying host load

In an [earlier single run on 32,000 files](benchmarks/snaper-32000-exploratory.jsonl), baseline and Snaper ran first. The candidate ran later on the shared machine. All 12 full restores passed. The candidate also passed a selective restore. The earlier baseline and Snaper runs did not include that selective check.

| Operation, seconds | Sovrel v0.4.16 | Sovrel 0.5.0-beta.1 | Snaper 3.18.2 |
| --- | ---: | ---: | ---: |
| Initial backup | 0.974 | 0.985 | 1.001 |
| No changes | 0.421 | 0.853 | 0.354 |
| Change 320 files | 0.555 | 0.469 | 0.339 |
| Touch every file | 1.401 | 1.558 | 1.024 |
| Restore all after changing 320 files | 14.242 | 17.644 | 0.852 |

The candidate took twice as long on the unchanged pass despite reporting 32,000 cache hits and zero bytes read from source contents. It also took longer to restore the modified tree. Different run times and varying host load make the cause uncertain. These one-off timings are separate from the repeated results.

### Repeated comparison on 32,000 files

For the [second build and the two reference CLIs](benchmarks/snaper-32000.jsonl), the workload was 62.5 MiB, two workers and three repetitions in rotating order with `--restore-changed-only`. Heavy tests were paused on the host. The values below are median wall times in seconds. All 36 backups completed. All nine full restores and nine selective restores after the 1% change passed the byte checks.

| Operation | Sovrel v0.4.16 | Sovrel 0.5.0-beta.1 | Snaper 3.18.2 | Time saved vs v0.4.16 |
| --- | ---: | ---: | ---: | ---: |
| Initial backup | 1.069 | 0.810 | 1.017 | 24% |
| No changes | 0.439 | 0.268 | 0.340 | 39% |
| Change 320 files | 0.523 | 0.331 | 0.338 | 37% |
| Touch every file | 1.174 | 0.666 | 1.046 | 43% |
| Restore all after changing 320 files | 15.700 | 13.661 | 0.733 | 13% |
| Restore one changed file | 0.132 | 0.139 | 0.102 | −5% |

For the 1% change, the second build read 640 KiB of source contents. Median client CPU time was 0.257 s and median peak memory was 94.3 MiB. The corresponding figures were 0.420 s and 122.3 MiB for v0.4.16, and 0.213 s and 45.6 MiB for Snaper. On each unchanged run the second build read zero source bytes and uploaded 1,172 bytes of metadata.

The 7 ms difference between the candidate and Snaper on the 1% change is within the observed timing variation. Full restore times ranged from 12.05 to 14.39 s on the candidate, 14.66 to 29.78 s on v0.4.16 and 0.68 to 0.74 s on Snaper. The candidate improved full restore times compared with v0.4.16 while remaining much slower than Snaper. Its median selective restore took 7 ms longer than v0.4.16. Extrapolating these timings to millions of files or remote S3 storage would be unreliable.

### Comparing measurements

Store each complete comparison in its own file. For a single fixture, pass either the combined log or separate logs for each product.

```sh
python3 tests/snaper-report.py comparison.jsonl > summary.csv
```

The report checks the three binary identities, input shape, trial balance, unchanged-content counters and matching restore digests. It lists the median elapsed time, median CPU time, median peak resident memory and the range of elapsed times. A single row per product gives one observation. The report cannot detect competing processes on a shared disk. Record contention and rerun affected stages in isolation.

### R7 large-tree comparison

Use an isolated host and monitor free space on the Docker storage device.
When two 10-million-file trees cannot coexist, use the same
`--reclaim-fixture` setting for every product. It requires the private
Docker client volume and the deterministic tiny tree. It runs initial,
unchanged and changed backups, removes just the generated source inside
the disposable volume, checks free space again, then restores the changed
point. This skips the timestamp-only step. Removal, generation and
validation are outside the measured CLI durations. Allow 60 GB for one
tree plus disk headroom for the database, S3 and filesystem overhead.
The container timeout for this mode is 150 minutes per binary.

```sh
python3 tests/benchmark-snaper.py --previous "$r6" --candidate "$r7" --snaper "$snaper" \
  --workers 4 --files 10000000 --runs 1 --tiny-tree --client-volume \
  --restore-changed-only --reclaim-fixture > large.jsonl
python3 tests/snaper-report.py large.jsonl > large.csv
```

All file names and bytes are checked against the deterministic generator.
The report checks the ordered SHA-256 digest across products and requires
the Sovrel full verification results. The metadata check with a live source
is a separate test. Run the normal two-tree protocol for those comparisons.
A single run measures a workload and cannot validate a regression threshold.
