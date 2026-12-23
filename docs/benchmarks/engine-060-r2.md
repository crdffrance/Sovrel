# Sovrel 0.6.0 performance qualification

Local release candidate, 22 December 2026. **Hold for further validation.** The current stable reference is 0.5.1 at `67d765a`. No release or service replacement was performed. [Measurements in JSON Lines](engine-060-r2.jsonl) distinguish executable hashes and experiments. The [first beta report](engine-060.md) is historical.

Elapsed times include the CLI process up to successful exit, in seconds. A negative change means faster completion. CPU time is summed across threads. Fixture generation and independent comparisons after the CLI exits are outside the timer. Results on a shared machine can vary substantially. Treat single runs as diagnostics. A five percent threshold requires repeated measurements on equivalent resources.

## What changed

* Linux batches use a directory descriptor and a checked read for eligible small, single-link regular files. The file descriptor and final path must match the scanned device, inode, size and timestamps. The existing rooted reader remains available. The CLI coalesces frequent callbacks, while preserving initial and final progress.
* File hint pages, chunk lookups and transaction checkpoints have explicit resource limits. A dense initial traversal may group hint commits after exhausting the resident index. Cache data remains disposable. Publication still requires authenticated data and a committed snapshot.
* Transfer work overlaps across bounded queues. The progress calculation accounts for outstanding work and considers both file count and bytes. A debug-only summary reports phase durations, chunk queries, registration and checkpoints. Nested timings overlap.
* Restore validates canonical names, parents, uniqueness and links even outside the selection. Ordered directories can avoid a second namespace pass. Small selections retain only the needed entries and link targets. Large points can use four decoders while keeping two simultaneous reads. Linux write concurrency increases only for eligible large workloads. Existing files are never replaced during restore.

R2 introduced the file reader, timings and sparse validation. R2b raised the four-writer threshold to 65,536 after a 32,000-file regression. R3 added dense SQLite checkpoint grouping and ordering. R4 adds bounded reservation for selective restore and overlapping small-page decoding. R5 is the final local candidate. It also streams committed snapshots during verification. The R3 and R4 backup benchmarks below predate that change. No format, authorization, key derivation or retention policy changes were made.

## Direct three-way comparison

Linux ARM64, isolated RustFS on loopback, four requested workers, two client CPUs, fresh repositories. The [harness](../../tests/benchmark-snaper.py) supplies identical generated content to Sovrel and Snaper 3.18.2, changes one percent, restores those contents, checks the entire tree and restores one file. It finally touches timestamps without changing bytes. Sovrel uses AES-256-GCM and Snaper uses its encryption file. Each retains its own verification, compression, metadata and durability semantics. Matching file hashes do not imply identical guarantees.

### 32,000 files of 2 KiB

Five trials per executable, rotated order. The table uses medians. CPU, memory and individual times for each executable are in the raw results.

| Operation | 0.5.1 | 0.6.0 | Snaper | vs 0.5.1 | vs Snaper |
|---|---:|---:|---:|---:|---:|
| initial | 0.5902 | 0.6006 | 0.8794 | +1.8% | -31.7% |
| unchanged | 0.2086 | 0.2251 | 0.3380 | +7.9% | -33.4% |
| changed-1pct | 0.2789 | 0.2838 | 0.3290 | +1.8% | -13.7% |
| restore | 1.0254 | 1.0362 | 0.6044 | +1.1% | +71.4% |
| selective | 0.0654 | 0.0710 | 0.0989 | +8.5% | -28.2% |
| retouched | 0.3915 | 0.3444 | 0.8819 | -12.0% | -61.0% |

| 0.6.0 | Elapsed range (s) | Median CPU (s) | Median peak RSS (MiB) |
|---|---:|---:|---:|
| initial | 0.5442–2.4134 | 0.672 | 198.3 |
| unchanged | 0.1983–0.3702 | 0.189 | 79.8 |
| changed-1pct | 0.2372–0.3776 | 0.209 | 98.1 |
| restore | 1.0035–1.5456 | 0.594 | 121.5 |
| selective | 0.0625–0.0865 | 0.038 | 34.6 |
| retouched | 0.3116–4.9990 | 0.303 | 100.2 |

In this run the unchanged and single-file medians were over the 5% regression threshold. Full restoration was close to 0.5.1 and slower than Snaper. The timing ranges include outliers. The following six paired reruns exclude Snaper to focus on the two Sovrel builds.

| Six paired repeats | 0.5.1 | R5 | Change |
|---|---:|---:|---:|
| initial | 0.5851 | 0.5620 | -3.9% |
| unchanged | 0.2096 | 0.2122 | +1.2% |
| changed-1pct | 0.2522 | 0.2778 | +10.1% |
| restore | 1.0540 | 1.0653 | +1.1% |
| selective | 0.0657 | 0.0659 | +0.2% |
| retouched | 0.3793 | 0.3249 | -14.3% |

The unchanged and selective regressions did not recur at the original magnitude. However the 1% pass took longer in **all six pairs**, about 26 ms more at the median. Both builds read exactly 320 files and 655,360 bytes, with similar CPU time and uploaded bytes. The timing alone cannot establish the cause. Retain the checked write and release protocol when isolating that difference.

### One million 32-byte files

One run per product, 4,032 files per group, R3. This run overlapped other disk work, including a separate ten-million-file experiment. The restore timings here predate R4's decoder changes.

| Operation | 0.5.1 | 0.6.0 | Snaper | vs 0.5.1 | vs Snaper |
|---|---:|---:|---:|---:|---:|
| initial | 106.4657 | 43.3918 | 262.0243 | -59.2% | -83.4% |
| unchanged | 9.8391 | 10.0581 | 9.5157 | +2.2% | +5.7% |
| changed-1pct | 28.2600 | 18.9698 | 7.6983 | -32.9% | +146.4% |
| restore | 89.3374 | 69.2190 | 59.4941 | -22.5% | +16.3% |
| selective | 1.6935 | 1.4113 | 3.7769 | -16.7% | -62.6% |
| retouched | 37.5488 | 30.4664 | 319.9522 | -18.9% | -90.5% |

| 0.6.0 | Elapsed range (s) | Median CPU (s) | Median peak RSS (MiB) |
|---|---:|---:|---:|
| initial | 43.3918–43.3918 | 52.355 | 501.7 |
| unchanged | 10.0581–10.0581 | 15.095 | 267.1 |
| changed-1pct | 18.9698–18.9698 | 21.977 | 456.1 |
| restore | 69.2190–69.2190 | 35.185 | 972.1 |
| selective | 1.4113–1.4113 | 1.986 | 187.3 |
| retouched | 30.4664–30.4664 | 40.722 | 328.4 |

## Local disk

Linux ARM64, OverlayFS, four CPUs and four workers. 1.2 million distinct 32-byte files, width 1,024, generated for each build. The test restores one original file, a changed directory and the entire changed snapshot into fresh destinations, counts files and compares every byte. One sample per build. The baseline and candidate ran at different times. The control file executable predates the new block I/O fields.

| Phase | 0.5.1 | R2 | R4 | R4 change | CPU 0.5.1 → R4 | Peak MiB 0.5.1 → R4 |
|---|---:|---:|---:|---:|---:|---:|
| initial | 35.333 | 35.703 | 27.738 | -21.5% | 47.50 → 31.31 | 446.6 → 402.1 |
| unchanged | 7.596 | 6.034 | 3.744 | -50.7% | 9.73 → 4.76 | 282.1 → 278.6 |
| change-1pct | 10.717 | 8.043 | 7.210 | -32.7% | 11.33 → 7.17 | 501.6 → 284.3 |
| restore-one | 0.842 | 0.894 | 0.382 | -54.6% | 1.56 → 1.04 | 200.6 → 212.8 |
| restore-group | 0.917 | 0.933 | 0.476 | -48.1% | 1.74 → 1.10 | 231.8 → 225.9 |
| restore-all | 80.428 | 54.764 | 42.660 | -47.0% | 81.13 → 32.76 | 1123.5 → 1045.8 |

### Ten million physical files

R2b, 32 bytes per file, width 4,032, four CPUs, 5,900 MiB limit, one run. This exercises the earlier checkpoint policy. The candidate then changed its checkpoint policy. There is no paired 0.5.1 control at this size.

| Phase | Time (s) | CPU (s) | Peak (MiB) |
|---|---:|---:|---:|
| keygen | 0.07 | 0.01 | 45.2 |
| init | 0.01 | 0.01 | 45.2 |
| initial | 2390.92 | 2327.13 | 1110.1 |
| unchanged | 289.21 | 536.50 | 1116.9 |
| change-1pct | 267.93 | 363.06 | 1062.8 |
| restore-one | 8.53 | 19.46 | 1409.4 |
| restore-group | 7.93 | 17.35 | 1341.5 |

The unchanged walk read zero source bytes, uploaded no file data and still downloaded 420,974,241 bytes for verification. The 1% pass uploaded 426,072,537 bytes of metadata. Tiny unique files scattered across most pages remain expensive. The first file from the original point and all 4,032 files in one directory from the changed point matched. No full ten-million-file restore was attempted.

### Out-of-memory failure and fix

After both restores, 0.5.1 attempted full verification on that same repository. The test container reported an OOM event and exit 137 at the 5,900 MiB limit. It was automatically removed. There is no successful 0.5.1 verification for that volume.

The original verifier expanded complete manifests in memory. Up to two snapshots could be expanded concurrently. R5 validates each committed page, checking all names, sizes, references, parents and links. To preserve the daily sample selection it counts eligible entries per page and authenticates a previous page again if needed. Large indexes are verified one snapshot at a time. Full verification still reads all packs.

On a separate synthetic repository R5 checked three committed points of 10,000,000 entries each sharing authenticated pages, 10,000,000 unique chunks and 1,221 packs. The full check including a restore sample took 64.86 s under the same 5,900 MiB limit. This recreated the scale with generated manifests and packs. The original source tree was no longer present. The cgroup reached its memory limit including filesystem cache. Anonymous memory samples reached 5.72 GB. The index and namespace still scale with repository size. Large restores and cleanup have separate memory requirements.

## Server 3

The live backup kept running throughout the server experiments. A transient Linux service could only use generated input and a private local repository. It ran as a dynamic unprivileged user with a private network and temporary directory, hidden home and Sovrel production directories, read-only system files, idle disk priority and a 150% CPU quota. No production repository credentials were required. Test files and binaries were removed. The 260,000-file run used an in-memory filesystem and a 5,700 MiB memory limit. The last 66,000-file run was limited to 1,450 MiB. It does not measure the production disk, VPN or S3.

R4 wrote a new 260,000-file tree in 7.83 s. The three interleaved pairs on an unchanged tree gave medians of 1.3384 s for 0.5.1 and 1.3164 s for R4 (−1.6%). No file contents were reread or uploaded on these passes. The one-percent change took 1.84 s. A full restore took 24.94 s. All 260,000 files matched. Both executables verified all 64 packs. The small timing difference is within plausible run-to-run variation.

R5 was checked separately on 66,000 generated files with diagnostic counters. The median paired unchanged times were 0.3896 s on 0.5.1 and 0.3906 s on R5. Full verification took 0.669 s and full restoration took 5.922 s. All contents matched, both versions verified 18 packs and the live backup was still active after 8 h 29 min. No installation was modified.

## S3 link tests

A local HTTP proxy in front of disposable RustFS added one delay per request and a shared body budget per direction. It preserved the same conditions through full verification and restore. The results represent the added link characteristics, not the production provider. The 40,960-file scenario uses 1,300-byte files. Unless marked otherwise, the restore column measures one file. One pass per profile. R2 cross-reader runs used the other executable to verify both points and read the first point. See [reproduction notes](../s3-throughput.md).

| Build | Delay | Up/down Mbit/s | Workers | Cold | Warm | Verify | Restore | Requests cold/warm |
|---|---:|---:|---|---:|---:|---:|---:|---:|
| 0.5.1 | 420ms | free/free | fixed | 18.124 | 9.121 | 11.511 | 5.446 | 71/24 |
| R2 | 420ms | free/free | fixed | 13.726 | 8.354 | 10.625 | 5.333 | 55/26 |
| R2 | 150ms | 50/50 | fixed | 20.198 | 3.501 | 13.713 | 4.162 | 55/26 |
| 0.5.1 | 150ms | 50/50 | fixed | 21.006 | 3.658 | 14.036 | 4.200 | 71/24 |
| 0.5.1 | 50ms | 200/200 | fixed | 6.565 | 1.765 | 4.420 | 1.387 | 71/24 |
| R2 | 50ms | 200/200 | fixed | 6.948 | 2.215 | 4.224 | 1.484 | 71/24 |
| R2 | 0s | 10/10 | fixed | 78.421 | 2.887 | 49.008 | 10.171 | 71/24 |
| 0.5.1 | 0s | 10/10 | fixed | 78.267 | 2.824 | 48.613 | 9.516 | 71/24 |
| 0.5.1 | 420ms | 50/50 | fixed | 30.506 | 8.977 | 21.556 | 7.483 | 71/24 |
| R2 | 420ms | 50/50 | fixed | 29.643 | 9.385 | 26.702 | 8.154 | 55/26 |
| R4 | 150ms | 10/200 | fixed | 55.626 | 4.923 | 6.998 | 2.758 | 55/26 |
| 0.5.1 | 150ms | 10/200 | fixed | 53.125 | 4.037 | 7.046 | 2.623 | 71/24 |
| 0.5.1 | 420ms | free/free | adaptive | 21.160 | 8.608 | 11.234 | 6.428 | 71/24 |
| R4 | 420ms | free/free | adaptive | 17.674 | 8.517 | 9.906 | 5.512 | 55/24 |
| R4 | 420ms | free/free | fixed | 14.467 | 8.105 | 10.706 | 5.416 | 55/26 |
| 0.5.1 | 420ms | free/free | fixed | 19.483 | 10.675 | 11.729 | 5.382 | 71/24 |

On the first 420 ms run the cold path reduced calls from 71 to 55 and data packs from 11 to 7. On the bulk 96 MiB workload, both made 63 calls and the elapsed times were 11.93 and 12.01 s. The small-file benefit is sensitive to bandwidth. At 10 Mbit/s symmetric with no injected delay both required about 78 s. A candidate warm-path probe using one publisher reduced calls from 26 to 23, but increased median time from 8.18 to 9.04 s across two trials. That probe was discarded.

For R4 at 420 ms with no bandwidth cap, the fixed four-worker run took 14.467 s compared with 19.483 s for 0.5.1 (−25.7%). With adaptation enabled, 17.674 s vs 21.160 s (−16.5%). At a simulated 10 Mbit/s up and 200 Mbit/s down with 150 ms delay, R4 took 55.626 s vs 53.125 s (+4.7%). These are independent single samples. The profile of the live VPN was not changed or measured by this test.

## Index and recovery experiments

The Linux SQLite growth test inserted 1,179,648 unique IDs using a 32 MiB page cache. Against 35.61 s and 4.92 GB written for the control, ordered writes took 33.63 s and 4.43 GB. Grouping 262,144 rows took 21.26 s and 3.96 GB. The small-page variant took 40.95 s and 5.30 GB. Linux process write counters include WAL and checkpoint traffic. These isolated results cannot be interpreted as wall-clock gains on a full backup.

An external test module also compared sorted dual indexes, reopening each, checking 8,192 hits and misses, dropping a pack, and checking it again. With 1,179,648 references, SQLite TEXT, SQLite BLOB and Pebble took 30.65, 17.01 and 2.65 s to write respectively, before final compaction and close. Pebble required a further 1.59 s. At 44,367,872 references Pebble took 362.42 s plus 80.53 s and occupied 4.88 GB. This says nothing about saving 44 million actual files. SQLite remains the sole production cache. A migration would require full-cycle evidence, interrupted writes, capacity failures, rebuilds and rollback.

The separate selective namespace test with 1,048,576 authenticated entries took about 394 ms with R3 and 328 ms with R4 (median). Total allocations per pass dropped from 828 MB to 772 MB. This excludes block retrieval and destination I/O. A separate change index round trip exercised 44,374,741 synthetic records.

## History and recovery after retention

The macOS history fixture uses legacy inline manifests, one shared file and one distinct file per day. It checks the object list before and after the preview, preserves a pinned old point and seven days, then verifies the repository and restores every retained point. The 1-, 30- and 365-point cases also passed on Linux. For 365 points on macOS, one sample gave the following timings.

| Operation | 0.5.1 | R4 |
|---|---:|---:|
| Status | 40.1 ms | 34.7 ms |
| Scheduled verify | 38.0 ms | 30.8 ms |
| Full verify | 36.9 ms | 32.6 ms |
| Preview | 37.3 ms | 26.2 ms |
| Apply | 6.84 s | 7.09 s |
| Verify retained data | 20.4 ms | 23.7 ms |

The scheduled Linux recovery workflow now exercises an unchanged backup, a 1% rewrite, full verification and byte comparison of 128,000 restored files. It also checks the large namespace and 365-point fixture. The workload passed in local containers. The remote GitHub Actions runner was not invoked.

## Compatibility and fault checks

* macOS ARM64, old-to-new and new-to-old CLI tests with AES-256-GCM, XChaCha20-Poly1305 and encryption off. Full Go suite, vet and focused race checks. Linux ARM64 application, engine and recovery suites run in containers. Windows x64 cross-build. On Windows under Parallels the earlier R2 CLI ran both directions for all three modes, plus targeted engine and recovery tests. R5 still needs a native Windows rerun. Parallels continued to show the Windows guest as stopping. No forced shutdown was attempted.
* Linux mixed sizes and widths 127, 128, 4,096 and 4,097 with one to eight workers and changes of 1, 10 and 100 percent. A forced stop during a 40,000-file restore with the old reader was resumed by the candidate and all files were checked. Additional tests cover link substitution, replacement, cancellation, corrupt metadata, bounded reads, and path collisions.
* Disposable S3 recovery, connection disruption, object lock and an encrypted 48 MiB SQL stream. Samba integration against a local test server. Isolated MariaDB and PostgreSQL dumps followed by imports, including mixed MariaDB engines. A separate 70 GiB highly repetitive synthetic stream tested encrypted staging and authenticated byte comparison. The stored form was only 16.85 MB. A real database of this size will usually have different compression and I/O costs. Smaller tests interrupted staging at four positions. No live database was accessed.

## Reproducing the measurements

Build each CLI in a clean checkout with the same Go compiler and flags. Run these commands on a Linux ARM64 benchmark host with a local Docker daemon, the pinned images from the three-way harness, and a private empty scratch directory. Use a fresh directory per run. Set `BASE`, `CANDIDATE`, `SNAPER` and `EMPTY` to local paths. The million-file tests write a large number of inodes. Use a disposable volume with room for both the sources and restored files.

```sh
python3 tests/benchmark-snaper.py --baseline "$BASE" --candidate "$CANDIDATE" --snaper "$SNAPER" --files 32000 --workers 4 --runs 5 --restore-changed-only
python3 tests/benchmark-snaper.py --baseline "$BASE" --candidate "$CANDIDATE" --snaper "$SNAPER" --files 1000000 --workers 4 --runs 1 --tiny-tree --restore-changed-only
python3 tests/benchmark-million.py "$EMPTY" "$CANDIDATE" --files 1200000 --width 1024 --workers 4 --full-restore
SOVREL_SELECTIVE_SCALE=1 SOVREL_HISTORY_SCALE=1 go test -count=1 -v -run '^Test(SelectiveNamespace|RetentionHistory)Scale$' ./internal/maint
SOVREL_VERIFY_ENTRIES=33000 go test -count=1 -v -run '^TestVerifyVolume$' ./internal/maint
```

For the high-memory test, opt into `SOVREL_VERIFY_ENTRIES=10000000` on an isolated worker. The standalone `cachelab` module in the review bundle accepts `-backend sqlite`, `-backend compact` or `-backend pebble` and `-rows` in multiples of 65,536. It uses disposable synthetic keys and has no access to the agent repository.

## Release gates still open

Resolve the small S3 incremental regression. Measure a paired final run on ten million files, then use a dedicated volume for about 44 million actual files and their complete restoration. Reproduce the production mix of compressed JSON files and long-lived caches on disk. Repeat on native NTFS and APFS, including agent restart, desktop progress and controlled restoration after a failed transfer. Validate deployment and rollback separately. Repeat any apparent regression above five percent on quiet hardware. Do not extrapolate the loopback timings to a live server.
