# Sovrel 0.6.0 engine checks

This is a local candidate built from the 0.5.1 tag at `67d765a` with Go
1.27.5. The comparison uses the [same test program](../../tests/benchmark-million.py)
and four requested workers for both builds. The [measurement log](engine-060.jsonl)
includes executable hashes and per-stage CPU time and maximum resident memory
for file tests. Times are elapsed seconds. Negative changes mean less time.

## Linux file workloads

The Linux ARM64 container ran without a network connection, with four
CPUs and a 5,300 MiB memory limit. Each new tree had one million distinct
32-byte files, up to 1,024 per directory, with a fresh AES-256-GCM repository
and cache. The test restores one original file, a changed directory and the
entire updated tree. It checks every restored byte outside the timed interval.

| One million files | 0.5.1 | 0.6.0 | Change | CPU seconds, old → new | Peak MiB, old → new |
| --- | ---: | ---: | ---: | ---: | ---: |
| Initial | 22.518 | 25.950 | +15.2% | 27.17 → 30.60 | 411 → 310 |
| First unchanged | 2.876 | 5.190 | +80.5% | 3.61 → 6.66 | 236 → 232 |
| Change 1% | 5.425 | 5.701 | +5.1% | 5.37 → 5.30 | 405 → 527 |
| Restore 1,024 files | 0.618 | 0.669 | +8.2% | 1.05 → 1.04 | 150 → 148 |
| Restore all | 39.615 | 38.428 | −3.0% | 30.17 → 30.22 | 949 → 966 |

The first unchanged run on the new repository was much slower, despite
reusing all content. That difference did not persist across repeated passes.
The full restore gained about 1.2 seconds. It did not reach a twofold speedup.

For paired passes both binaries read the same source, cache and repository.
The comparison ran 0.5.1, 0.6.0, 0.6.0, 0.5.1, 0.5.1, 0.6.0. The median time
was 2.632 s vs 2.548 s (−3.2%). Both reused all file contents. The times
include command startup, repository access and snapshot publication.
The same-tree comparison only measures already cached data.

The other rows use independent repositories. The candidate performed the
six extra paired passes before changing 1% of the files. Each build has one
full result, so differences can include cache temperature and storage load.
An earlier development run overlapping a separate S3 test took 89.62 s to
back up and 70.22 s to restore. Its one million contents matched. It is
excluded from the sequential comparison because the host was shared and
the code subsequently changed.

### Repeated independent repositories

The Linux test was repeated at 128,000 files with fresh repositories in
stable, candidate, candidate, stable order. No extra unchanged passes were
inserted. The table gives the median of two runs per build. All four full
restores matched. Initial candidate times ranged from 1.449 to 1.790 s.
The slower first unchanged pass from the million-file run did not repeat
at this scale. The initial and changed-file medians still warrant attention
before a broad release.

| 128,000 files | 0.5.1 | 0.6.0 | Change |
| --- | ---: | ---: | ---: |
| Initial | 1.4898 | 1.6197 | +8.7% |
| First unchanged | 0.4012 | 0.4024 | +0.3% |
| Change 1% | 0.6153 | 0.6537 | +6.2% |
| Restore 1,024 files | 0.1427 | 0.1356 | −5.0% |
| Restore all | 3.1910 | 3.1807 | −0.3% |

## Production host, isolated test

On the x86-64 Linux server the production backup stayed active throughout
the test. A non-privileged temporary service ran the binaries with no network
access, a private temporary filesystem in memory, no home directory access,
a 150% CPU quota, 1,300 MiB memory ceiling and low scheduling priority.
The production configuration and data directory were inaccessible. The
test created its own keys and repositories and used no production files.

| 22,000 files, two passes per version | 0.5.1 | 0.6.0 | Change |
| --- | ---: | ---: | ---: |
| Initial | 0.8642 | 0.8705 | +0.7% |
| First unchanged | 0.1551 | 0.1771 | +14.2% |
| Change 1% | 0.2402 | 0.2707 | +12.7% |
| Restore 1,024 files | 0.1161 | 0.0905 | −22.0% |
| Restore all | 1.8701 | 1.9375 | +3.6% |

The order was candidate, stable, stable, candidate. All four full restores
matched. Both binaries completed a full verification of all four repositories.
On a shared set of 66,000 files, alternating versions gave median unchanged
times of 0.4789 and 0.4654 s (−2.8%). All 66,000 restored files matched.
The small differences vary across runs. These results cannot predict
throughput on a busy NVMe volume or over a production VPN.

## S3

The RustFS fixture listened on the local loopback interface. The proxy
added 420 ms per request. There was no bandwidth cap. Each backup included
readback. The other binary ran a full integrity check and restored one
selected file from the original point. The test compared SHA-256 digests.
Each row is one run. A second run with the earlier development build
also restored the full trees in both directions.

| Source | 0.5.1 | 0.6.0 | Change | Requests, old → new |
| --- | ---: | ---: | ---: | ---: |
| 40,960 × 1,300 bytes | 16.495 | 12.874 | −22.0% | 71 → 55 |
| Same files unchanged | 8.564 | 8.145 | −4.9% | 24 → 26 |
| 96 × 1 MiB | 11.918 | 11.923 | <0.1% | 63 → 63 |
| Same files unchanged | 6.734 | 6.738 | +0.1% | 16 → 16 |

The small-file transfer used seven packs instead of eleven. Peak concurrent
pack requests rose from three to four, respecting the configured limit.
Neither version sent new file content during the unchanged pass. The
Object Lock and disconnected recovery checks passed, including a simulated
48 MiB SQL export. These experiments isolate the effect of latency. They
do not establish the upload rate of a production bucket.

## One small file with 3,566 existing indexes

The engine benchmark adds a 2 ms delay per store operation. The median of
three runs was 27.04 → 27.18 ms for a new cache, 26.72 → 26.73 ms after
an interruption, and 14.95 → 14.78 ms with a warm cache. Both versions
read a single index for the new pack and zero indexes on a warm backup.
The small-job shortcut already existed in 0.5.1. Synchronizing the entire
repository for a larger job has a different cost.

The additional million-name and million-entry tests and the large
change-index test passed.

## Safety and compatibility

* The macOS CLI tests opened repositories in both directions for AES-256-GCM,
  XChaCha20-Poly1305 and plaintext. No repository format change is required.
* An interrupted Linux restore with 272 published files from 0.5.1 resumed
  with 0.6.0. All 40,000 restored contents matched the expected version.
* The Linux regression tests exercise replacement during read, a redirected
  parent, a named pipe, and the rooted fallback. The cache tests cover
  interrupted transfers, stale file stamps and delayed pack verification.
* The release receipt is bound to the exact finished lock. Concurrent
  changes invalidate the conditional write. A missing receipt never
  authorizes takeover on the basis of lock age.
* The SQL retry test uses local client fixtures. The macOS and Linux
  suites do not amount to a live Windows, SMB or production SQL test.
  The Windows x64 CLI was cross-compiled.

## Reproduction

Use an empty private directory per command, with enough space and inodes
for both source and output. Run each comparison alone.

```sh
python3 tests/benchmark-million.py "$CANDIDATE_DIR" "$NEW" --files 1000000 --width 1024 --workers 4 --full-restore --compare "$OLD"
python3 tests/benchmark-million.py "$CONTROL_DIR" "$OLD" --files 1000000 --width 1024 --workers 4 --full-restore
python3 tests/benchmark-million.py "$RESUME_DIR" "$NEW" --files 40000 --width 10000 --workers 4 --full-restore --interrupt-restore --interrupt-with "$OLD"
```

See the [index benchmarks](../backup-throughput.md#reproducing-the-repository-index-benchmarks)
and [loopback S3 instructions](../s3-throughput.md).
