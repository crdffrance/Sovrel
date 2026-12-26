# Sovrel 0.8.0 beta 11 performance and restore checks

Local evaluation on 25–26 December 2026. All data was generated in disposable directories or offline test repositories. No production service or repository took part. This is a development build. Timings are wall seconds unless stated otherwise. Short samples are descriptive, particularly on a shared filesystem.

## What changed

* Live large files get identity and size checks during the read and before a delayed pack submission. A rejected attempt can discard its own unsubmitted chunks. Already submitted packs still undergo readback. A second change can still result in an explicitly skipped file. See [the read and retry policy](../backup-throughput.md).
* Bounded cache lookups handle displaced pages and sparse updates. Hits still require authentication. The scheduler coalesces repeated events and retains full walks when coverage is uncertain. Slow large transfers checkpoint verified progress sooner.
* Adaptive S3 readback can start earlier after enough healthy measurements. The worker cap and backoff remain in effect. The CLI and compatible consoles report discarded work separately, with a fallback for older consoles.
* Full verification reuses page traversal for sampling. Dense restores group small files and reduce concurrency under sustained Btrfs pressure. Final syncs, checks on staged data and exclusive publication remain required. See the [earlier Btrfs observations](engine-080-r10.md).

## One million real files on Btrfs

The [local measurements](engine-080-r11.csv) used Linux ARM64 on an OrbStack volume, a limit of four CPUs and 5,400 MiB, and four CLI workers. Each ordinary file held 32 bytes, with up to 4,096 entries per directory. The paired readers used the same nine points within each series. The modified point changed 1% of the files. Each full restore had its own fresh destination. The independent comparison ran outside the timed interval.

| Operation | Series | Trials per build | 0.7.1 median | Beta 11 median | Change in time |
|---|---|---:|---:|---:|---:|
| Unchanged backup | millionAB | 3 | 2.548 | 2.393 | −6.1% |
| Full restore | millionAB | 2 | 35.863 | 28.671 | −20.1% |
| Full verification without restores | verifyM | 8 | 3.732 | 2.875 | −23.0% |

Both builds read zero source content and uploaded zero content on the paired unchanged passes. Median full restore CPU time was 17.96 and 17.31 seconds. The median of per-process peak RSS dropped from 822.2 to 485.6 MiB. Each million-file restore was compared file by file, including bytes, regular-file type, mode, owner, group, modification time and link count.

The results depend on filesystem activity. The first independent million-file series with three points per repository took 14.451 vs 12.661 seconds for the initial backup, 3.117 vs 2.339 unchanged and 3.963 vs 3.362 after editing 1%. Its single full restore was slightly slower with the candidate, 35.908 vs 36.343 seconds. In the paired series the two full checks before restores had medians of 3.516 vs 5.123 seconds, including a 7.383 second candidate observation. The separate verification-only run alternated readers in both orders. Its maxima were 5.651 vs 4.336 seconds. These results leave occasional stalls under mixed load unresolved.

With 100,000 files of 2 KiB and 1,024 entries per directory, the eight full restores per build in base100 and cand100 had medians of 4.184 vs 3.244 seconds and maxima of 9.251 vs 3.532 seconds. Median verification was 0.334 vs 0.358 seconds. On the same repository without interleaved restores, verifyAB had medians of 0.327 vs 0.301 seconds over eight checks per build. With concurrent host work, the paired restore series reached maxima of 16.592 vs 8.608 seconds. Quotas and durability settings were unchanged.

Across all local series, 91 restore selections accounted for 8,738,941 successful file comparisons including repeats. Two interrupted restores were started by 0.7.1 on separate disposable destinations. Each reader resumed one and matched all 100,000 files. Different interruption boundaries prevent a speed comparison. A separate rewrite of every file also passed.

## Same fixtures with Snaper

The [three-way results](engine-080-r11-snaper.csv) use the Linux ARM64 clients, a new isolated RustFS instance per trial, two CPUs, 2 GiB and four workers. Each row is the median of three trials per client with rotating order. All ordinary files held 2 KiB. Retouching changed timestamps without changing content. Times include CLI startup and exclude fixture preparation and the independent post-restore checks. These are end-to-end comparisons with different repository formats and durability policies.

| Files | Operation | 0.7.1 | Beta 11 | Snaper 3.18.2 |
|---:|---|---:|---:|---:|
| 3,200 | Initial | 0.2102 | 0.2190 | 0.2325 |
| 3,200 | Unchanged | 0.1122 | 0.1026 | 0.1848 |
| 3,200 | 1% edited | 0.1396 | 0.1127 | 0.1881 |
| 3,200 | Retouched | 0.0921 | 0.1008 | 0.2780 |
| 3,200 | Full restore after edits | 0.1849 | 0.1788 | 0.1256 |
| 32,000 | Initial | 0.5413 | 0.5232 | 0.8472 |
| 32,000 | Unchanged | 0.1584 | 0.1612 | 0.3066 |
| 32,000 | 1% edited | 0.2238 | 0.2223 | 0.3052 |
| 32,000 | Retouched | 0.3079 | 0.3469 | 0.9039 |
| 32,000 | Full restore after edits | 1.1699 | 0.9863 | 0.5348 |

All 45 full restores matched the expected SHA-256 results for their stages, covering 403,200 files including repeats. All 18 selective checks passed. The larger fixture restored only the point after the 1% edit. On that fixture beta 11 took 15.7% less time to restore than 0.7.1 and 84.4% more time than Snaper. It took 12.7% longer than 0.7.1 to back up retouched files. There was no million-file Snaper comparison.

## Live replacement

The [replacement fixture](engine-080-r11-volatile.csv) on macOS atomically replaced one 64 MiB input early in its first read. Both builds restored the replacement with the expected SHA-256. Across two trials per build, bytes consumed fell from 134,217,728 to 72,875,841 and content uploaded from 134,225,722 to 67,112,917 bytes. Mean elapsed time including the retry wait fell from 583 to 437 ms. The result applies to early replacement and does not predict the savings for a change near EOF.

## S3 over a simulated constrained link

The [eight independent trials](engine-080-r11-s3.csv) used real RustFS on loopback with one incompressible 96 MiB input, a 90 ms proxy delay, aggregate body ceilings of 60 Mbit/s up and 160 Mbit/s down and adaptive workers. The order was reference, candidate, candidate, reference, then the reverse. Each build read the points it wrote. Each cold backup used 12 packs and 63 requests, each unchanged run uploaded zero content, and every restored file passed independent SHA-256 comparison.

| Operation | 0.7.1 median | Beta 11 median | 0.7.1 range | Beta 11 range |
|---|---:|---:|---:|---:|
| Initial backup | 20.061 | 19.819 | 19.390–21.028 | 19.402–20.567 |
| Unchanged backup | 1.851 | 1.784 | 1.816–2.060 | 1.782–1.823 |
| Full verification | 12.579 | 14.341 | 9.403–15.562 | 9.608–15.486 |
| Full restore | 11.318 | 14.940 | 8.824–14.832 | 8.920–15.393 |

Three of the last four clients completed restores in about nine seconds, compared with about fifteen for most of the other runs. All restores made 32 requests. These four-trial medians leave an apparent regression that warrants a separate same-point control.

### Paired read control

For the [paired reader trials](engine-080-r11-s3-readers.csv) the candidate wrote the two points once. Each reader then verified the same repository and restored the same first point four times in alternating order, checking every digest. The link limits and delay were unchanged. The output directories were fresh. The cache and server were shared.

| Operation | 0.7.1 median | Beta 11 median | Change in time |
|---|---:|---:|---:|
| Full verification | 9.6080 | 9.5755 | −0.3% |
| Full restore | 8.8720 | 9.0375 | +1.9% |

Each restore fetched 100,693,731 body bytes in 3,107 paced reads. The median sum of proxy wake-up delays was 5.227 seconds for the reference and 5.284 for the candidate. Concurrent waits overlap. These sums cannot be subtracted from elapsed time or attributed to the backup engine. The large gap in independent trials did not repeat under this control, but all four candidate restores took longer than the slowest reference restore. Further work should focus on the remaining restore cost and retouched-file reads before promotion.

## Correctness and limits

* Linux ARM64 ran the engine, application, maintenance and fleet suites in unprivileged containers. Separate stress tests covered full disks, abrupt process death, resume, selective namespace validation, dense directories, retention up to 365 generations and a 950,000-entry ledger. A separate 1 GiB edit-and-recovery test checked content hashes. The change index test used 44,374,741 synthetic records.
* A scale test verified three snapshots of ten million logical entries sharing 1,221 packs in 30.019 seconds including a sample restore. The largest physical tree in the paired trials had one million files.
* macOS ARM64 passed the Go suite, vet and focused race-detector checks for backup, cancellation, progress, cache lookups, verification and related paths. Windows 11 ARM64 in Parallels passed engine, maintenance, fleet and selected application tests. The first Windows application run had 14 failures under LocalSystem with an uninstalled profile and missing time zone data. All 14 passed in the user session with time zone data embedded for tests. This run did not exercise the installed service, VSS, SMB integration or the Windows symlink test that requires special privileges.
* On each platform, both version directions passed full verification, a restore drill and SHA-256 comparison of 302 restored files for each of AES-256-GCM, XChaCha20-Poly1305 and encryption off. This checks the tested repository versions and profiles. It does not establish compatibility with every historical release or metadata mapping between operating systems.
* The companion console passed its Go tests in an isolated copy with the two required uninstall fixtures, 28 JavaScript tests and Chromium checks of transfer rates, discarded counters and the offline transition at 360 px in French and 1,360 px in English.
* There was no production access, real VPN throughput measurement, public S3 measurement or deployment. Timing comparisons were on Linux ARM64 except for live replacement. The other platforms provide functional coverage.

## Reproduction

Use an unprivileged disposable Linux environment for the file tests. Prepare two separate, empty, private directories on the same filesystem with space for the source and restored copies. Use absolute paths to the CLI builds. The alternating runs below share a repository within a series. Do not mix their verification timings.

```sh
python3 tests/benchmark-million.py "$FIRST" "$CANDIDATE" --workers 4 \
  --files 1000000 --size 32 --width 4096 --compare "$PREVIOUS" \
  --full-verify --full-restore --restore-compare "$PREVIOUS" --temporary-restores
python3 tests/benchmark-million.py "$SECOND" "$CANDIDATE" --workers 4 \
  --files 1000000 --size 32 --width 4096 --compare "$PREVIOUS" \
  --verify-compare "$PREVIOUS"
```

For the three-way comparison, use the [offline harness](../../tests/benchmark-snaper.py) on a Docker host with the required test images available locally. Supply Linux binaries for the client architecture.

```sh
python3 tests/benchmark-snaper.py --baseline "$PREVIOUS" --candidate "$CANDIDATE" \
  --snaper "$SNAPER" --files 3200 --runs 3 --workers 4 --client-volume
python3 tests/benchmark-snaper.py --baseline "$PREVIOUS" --candidate "$CANDIDATE" \
  --snaper "$SNAPER" --files 32000 --runs 3 --workers 4 --client-volume --restore-changed-only
```

The CSV files identify the clients by SHA-256. See [testing](../testing.md) for cross-version and live replacement commands. The [S3 harness](../../tests/s3bench/s3_test.go) uses a disposable loopback endpoint. Use the large shape, a 90 ms delay, upload and download limits of 60 and 160 Mbit/s, and adaptive workers. Run each build with its own reader. Use opposite starting builds for the two series.

For the paired S3 control, also set `SOVREL_BENCH_COMPARE_READER` to the 0.7.1 client with the candidate as writer. See the [reader protocol](../s3-throughput.md#compare-readers-on-the-same-restore-point).
