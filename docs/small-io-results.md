# Small-file backup measurements

The biggest change was the first incremental pass. Sovrel now retains the
references for a group of small files that spans a checkpoint or two manifest
pages. The next backup can reuse verified locations without looking up each
chunk in SQLite. New caches also separate the search keys from the wide
encrypted values. Existing caches adopt this layout gradually.

## One million files

These are medians in seconds for the complete backup command. Lower is better.
CPU time sums user and system time across threads. Each version backed up
the same generated tree of **1,000,000 files of 32 bytes** with a maximum
of 4,032 files per directory. The encrypted destination was local.

| Scenario | Runs per build | v0.5.0 | Candidate | Elapsed change | CPU seconds before → after |
|---|---:|---:|---:|---:|---:|
| Initial backup, fresh repository | 2 | 31.28 | 32.31 | +3.3% | 31.54 → 36.37 |
| First unchanged backup | 2 | 11.51 | 4.30 | −62.6% | 12.24 → 5.50 |
| Subsequent unchanged backups | 12 | 2.96 | 2.51 | −15.2% | 3.59 → 3.18 |
| Unchanged tree with interrupted inventory | 12 | 3.20 | 2.62 | −18.3% | 4.57 → 3.44 |

The initial copy did not get faster. Treat that small difference cautiously
given the sample size. On a subsequent unchanged pass the median peak
resident memory grew from 181 to 256 MiB. The CLI read zero bytes of source
content and uploaded zero bytes of new content on every unchanged run.
Metadata and authenticated checks still involved I/O.

For the warm runs, the median number of read calls dropped from 608,803
to 93,095. Logical read volume fell from 2.28 GB to 0.42 GB. These Linux
process counters include reads served from memory. Physical disk reads
varied with the OS cache, and median disk writes stayed near 49 MB.
This test cannot predict throughput on a busy server or an S3 endpoint.

## Progress and interruption

With the inventory marked as interrupted, the median first percentage
appeared after 0.29 s, down from 0.94 s. The first ETA appeared after
2.10 s, previously 2.13 s. This measures availability of an estimate.
Time remaining can fluctuate when the mix of new and reused files changes.

In a separate test, the candidate received SIGINT during a real backup.
It preserved the completed count, reported no successful snapshot, and
reused the inventory on the next run. The retry validated all one million
cache hits. A completed estimate never substitutes for a source scan.

## Method and checks

* Linux ARM64, isolated container, two CPUs, 4 GiB memory limit, two workers,
  Btrfs, AES-256-GCM and automatic compression. No production data or network.
* The [raw observations](benchmarks/small-io-linux.jsonl) include executable
  hashes. `old` is v0.5.0. `last` and `candidate` are local builds. The latter
  also charges unused slots in partially filled groups against the memory
  bound. This tree had no omitted files.
* The fresh sequence was baseline, candidate, candidate, baseline. Each
  build used its own new repository and cache. The filesystem page cache
  stayed enabled. An additional instrumented first incremental pair is
  recorded separately from these runs.
* Each repeated scenario combined four alternating passes per version and
  eight more with reversed ordering. All observations are included. Load
  varied. In the first four retries median time increased from 4.09 to
  5.64 s. The next eight went from 3.12 to 2.51 s.
* For the retry measurement the disposable job's progress record was reset
  to `{"pending":true}` before each pass. File hints stayed intact. The
  harness used a 190-column terminal, elapsed wall time, process CPU time,
  peak RSS in KiB and the last sampled Linux process I/O counters.
* A restore of all 1,000,000 files passed a byte comparison. The previous
  and candidate binaries each verified the other's repository in full and
  restored a 4,032-file directory with identical contents. A separate
  interrupted restore also resumed and passed a million-file comparison.
* A direct upgrade run reused all 1,000,000 files with zero content reads
  and uploads. The candidate moved 384 of 7,937 existing cache groups
  during this run. Full verification passed after the upgrade.
* A synthetic change index round-tripped 44,374,741 rows. This exercised
  the index independently of filesystem enumeration. Two generations of a
  1 GiB test file were restored and checked by SHA-256.

To reproduce the base workload, run the [million-file harness](../tests/benchmark-million.py)
separately for each executable with a new private scratch directory.

```sh
python3 tests/benchmark-million.py "$(mktemp -d)" /path/to/sovrel \
  --files 1000000 --width 4032 --workers 2 --full-restore --interrupt-restore
```

The standard harness also modifies 1% of the files. Use the same unchanged
tree for repeated timing and run each build against its own warmed cache.
