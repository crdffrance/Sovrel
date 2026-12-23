# Engine 0.7 development measurements

These are local experiments against 0.6.0 with generated files. No live server, customer data, VPN or production bucket was used. Results on a saturated volume or a high-latency link can differ substantially.

See the [restore and full verification follow-up](engine-070-r2.md) for a separate three-build comparison after the first beta. The numbers below retain the original baseline.

## What changed

- New packs with at least 512 keys use full 32-byte IDs and pack ordinals in SQLite. Older rows remain readable. A 0.6 reader can reimport the corresponding authenticated remote indexes. The first run after downgrading can therefore take longer. A cache rebuild is never required for recovery.
- Sparse stamp updates use at most one authenticated patch per page. A digest ties the patch to its base. Changes above one eighth of the original payload replace the page. A stale patch cannot override a base replaced by another agent.
- A large complete in-memory index can seed 256 authenticated membership partitions with a 16 MiB ceiling. The generation depends on the live indexed packs. Cold partitions can be built progressively from bounded ID ranges. A negative answer may avoid a database read. A positive answer always needs an exact lookup. Missing, stale or damaged partitions fall back to ordinary lookup.
- The ordered small-file pipeline overlaps a second group of reads with processing the first. It retains the existing 8 MiB data cap, reduces parallelism under disk pressure and joins readers before returning.
- Single S3 destinations can reuse previous page boundaries and live pack numbers. Cached IDs predict when to try a GET before a PUT. Every existing page still needs authenticated, byte-for-byte readback. Missing objects go through the ordinary conditional upload. Mirrors retain their normal write and repair rules.
- Inotify and ReadDirectoryChangesW registration enumerates directories in batches of 256 without sorting regular files. Existing Windows USN cursors and macOS FSEvents replay remain in use. Unknown and network mounts force whole-plan selection. Extra runs can select affected local jobs. A selected job still gets a real scan. Missing events never certify a file as unchanged. Scheduled full scans, lost-event handling and recovery after restart remain in place.
- Restore retains manifest order when already sorted. Legacy ordering gets sorted normally. The catalog can use compact keys earlier for large full restores. Linux can stage complete sibling directories with up to 16,384 files within the existing byte, descriptor and verified-pack limits. macOS uses exclusive rename where supported. Both retain collision checks, file sync and authenticated reads.

## Linux backup and restore

[Raw measurements (CSV)](engine-070.csv) include the binary SHA-256, wall time, process CPU time, peak RSS in KiB, block counts in 512-byte units and file comparison counts. A run number identifies one generated repository within a scenario. The two same-snapshot scenarios alternate readers on a single repository. Compare the full restores within each of those scenarios separately from the fresh runs.

Fresh isolated Linux ARM64 containers, encrypted local repository, four workers, generated unique data. Each run verifies the repository and compares every restored file with its expected version. Output blocks use Linux process I/O accounting, converted to MiB. They include all writes charged to the process, including the repository and cache. They do not measure SSD wear.

### Wide folders

Three runs per binary, in A B B A B A order. Two CPUs and 2,200 MiB, 65,600 files of 32 bytes, 8,192 per directory. Values are medians in seconds.

| Stage | 0.6.0 | Candidate |
|---|---:|---:|
| Initial backup | 0.745 | 0.658 |
| Unchanged | 0.215 | 0.212 |
| 1% changed | 0.368 | 0.312 |
| Full verification | 0.139 | 0.139 |
| Restore one file | 0.065 | 0.066 |
| Restore one directory | 0.332 | 0.331 |
| Restore all | 2.101 | 1.495 |

Median process writes on the 1% pass fell from 40.45 to 11.09 MiB. All 393,600 files across the six full restores matched. A separate attempt at overlapping half-size fsync groups regressed the 32,000-file restore by 20% and was discarded.

### Million-file run

Four CPUs and 4,200 MiB, 1,060,000 files of 32 bytes, 1,024 per directory. Two runs per binary in opposite order, each with a fresh generated tree and repository. The first candidate preceded a small cache warm-up change. Values are medians in seconds. These are small samples, not confidence intervals.

| Stage | 0.6.0 | Candidate | Time change |
|---|---:|---:|---:|
| Initial backup | 28.938 | 19.829 | −31.5% |
| Unchanged | 3.281 | 3.361 | +2.4% |
| 1% changed | 5.783 | 5.062 | −12.5% |
| Full verification | 2.883 | 3.482 | +20.8% |
| Restore one file | 0.447 | 0.495 | +10.6% |
| Restore one directory | 0.514 | 0.601 | +17.0% |
| Restore all | 43.713 | 49.975 | +14.3% |

Median process writes fell from 3,949.59 to 1,720.98 MiB on the first backup and from 648.34 to 142.83 MiB on the changed backup. Median peak RSS on the first backup dropped from 383 to 230 MiB. On the changed backup it increased from 270 to 309 MiB. The four complete restores matched all 4,240,000 files. Full restore was slower in both runs. Full verification varied from 2.48 to 4.49 seconds for the candidate. A release decision needs more measurements of both operations on the target filesystem.

### Same-snapshot comparison

The optional flag `--restore-compare /path/to/previous` runs the candidate, previous, previous and candidate against the same changed restore point. Each restore uses its own destination. Budget space and inodes for four complete copies in addition to the source, cache and repository. On 131,200 files with 4,200 MiB the times were 5.234, 3.437, 4.641 and 3.727 seconds. A separate experiment on 262,400 files with two concurrent directory writers instead of up to four gave mixed results, so the adaptive limit was retained.

At 1,060,000 files, four CPUs and 6,200 MiB, the candidate created the point. The four complete restores took 46.591, 61.827, 69.677 and 49.534 seconds respectively. All 4,240,000 comparisons passed. Mean elapsed time was 48.062 seconds for the candidate and 65.752 seconds for 0.6.0, a 26.9% reduction in this experiment. This test also demonstrates that 0.6.0 can read a new point. Successive restores retained their output trees, so cache pressure and disk state could change between passes. The memory limits and repository setup differ from the fresh runs. The opposite results preclude a general claim of faster restores.

## S3 page reuse

The loopback RustFS fixture used by [the S3 harness](../s3-throughput.md) ran with 15 ms added per request, no body rate limit and four workers. Set `SOVREL_BENCH_SHAPE=insert` and leave selective restore disabled. The fixture backs up 40,960 unique files of 1,300 bytes, repeats the operation and inserts one new file before the others. Each build then verifies the other build's repository and restores all 40,961 files. Both SHA-256 comparisons passed. One paired run, with other tests sharing the host.

| After insertion | 0.6.0 | Candidate |
|---|---:|---:|
| Manifest page PUTs | 6 | 1 |
| Manifest PUT body bytes | 1,731,420 | 340,239 |
| All requests | 32 | 27 |
| Verified bytes | 1,732,972 | 1,728,620 |

On the unchanged run the candidate issued zero page PUTs. A page PUT can include an already stored object in the baseline. This table counts attempted request bodies. Editing data on every page can still require uploading every page. Readback bandwidth and latency remain important.

## Local index experiment

The separate [cache benchmark](../../tests/cachebench/main.go) exercises 32 packs of 8,192 unique IDs, both lookup directions, reopening, 20,000 pairs of hits and misses and removing a pack. SQLite uses WAL and full synchronization. Pebble uses synchronous batches and an explicit flush and compaction. One macOS run. All times are milliseconds.

| Index | Insert | Settle and close | Lookups | Remove pack | Bytes after close |
|---|---:|---:|---:|---:|---:|
| SQLite text | 2813 | 0 | 181 | 96 | 82,980,864 |
| SQLite compact | 1003 | 0 | 166 | 34 | 23,187,456 |
| Pebble prototype | 775 | 296 | 120 | 9 | 21,976,115 |

Zero denotes a duration below one millisecond. Removal uses known synthetic keys for Pebble, whereas SQLite deletes by pack. These results describe the index workload only. SQLite retains existing transactional checkpoints and downgrade behavior. Pebble stays in a separate test module and is absent from the shipped dependency graph.

## Reproduce

Use fresh private scratch space for each invocation. The scale harness leaves its generated tree in the scratch area. Run it in a disposable Linux container with enough free space and inodes. The default local CLI diagnostic uses a different, compressible workload.

```sh
(cd tests/cachebench && for mode in text compact pebble; do go run . -index "$mode" -packs 32; done)
go build -trimpath -o /tmp/sovrel-candidate ./cmd/sovrel
python3 tests/benchmark-million.py "$(mktemp -d)" /tmp/sovrel-candidate \
  --files 65600 --size 32 --width 8192 --workers 4 --full-verify --full-restore --diagnostics
python3 tests/benchmark-million.py "$(mktemp -d)" /tmp/sovrel-candidate \
  --files 1060000 --size 32 --width 1024 --workers 4 --full-verify --full-restore --diagnostics
```

For interruption coverage, also run with 33,000 files of 2,048 bytes, width 8,192 and `--compare /path/to/previous --interrupt-restore --interrupt-with /path/to/previous`. The tested 0.6.0 restore was stopped after publication began. The candidate resumed and all 33,000 files matched. Linux CLI round trips passed with AES-256-GCM, XChaCha20-Poly1305 and encryption off.
