# Sovrel 0.8.0-beta.7 restore and file selection measurements

The [Beta 7 results](engine-080-r7.csv) compare the local candidate with Sovrel v0.7.1. The [Beta 6 data](engine-080-r6.csv) and [Beta 5 data](engine-080-r5.csv) include the intermediate trials. Each timed CLI record includes its binary hash. No repository format or key migration is required.

## Why these changes matter

On Btrfs, a large directory restore previously split the descriptor budget across four writers, each submitting 128 individual file sync requests at a time. Beta 5 and Beta 6 use two directories with two workers per directory for eligible compact trees. Each pair can prepare a batch of 256 files. A directory with 1,024 small files now needs four submissions instead of eight. Each of its 1,024 files still requires a successful full sync.

The two workers stage disjoint file ranges. On failure, both workers stop and join before the descriptor slots are closed, including slots past the first failure. The directory remains private until the required file and directory syncs finish, the parent and members pass the identity checks and an exclusive rename succeeds. The upper bound stays at 512 staged file descriptors. Existing CPU, memory, descriptor and filesystem gates remain in force. See [restore limits](../backup-throughput.md).

Beta 6 also separates the compact catalog decision for large ordered restores from the one used by repository verification. The latter keeps the v0.7.1 threshold of 32 indexes. A dense restore with eight indexes can still use the compact representation. Both formats validate the full identifiers and sizes. The catalog layout is local to the operation.

Beta 7 restricts pairing to eligible trees averaging at most 512 bytes per file. For larger averages, four independent directory writers keep the same overall limit. This threshold is a scheduling heuristic. It does not cap or filter file sizes. The reason for the change is the variable latency seen when the two workers share directory locks on the 2 KiB workloads.

## Measurement method

The Linux ARM64 containers had four CPUs, 5,400 MiB of memory and no network. All timed comparisons in this report used synthetic data on local storage. Timings include the CLI process and all required syncs. Verification of the output by the harness, generation of the original tree and deletion of temporary trees run outside the restore timer. The harness checks the full expected tree, every byte, permissions, timestamp, ownership and link count. It rejects unexpected files and symlinks.

The original writer creates an AES-256-GCM repository, saves the unchanged tree again and changes 1% of the files before saving a third point. Both readers then restore that last point. For 100,000 files of 2 KiB in directories of 1,024, each series uses ABBA followed by BAAB. A is the original writer, B is the other version. Each reader verifies the repository and restores one file from the original point, one directory and the entire changed point. In the retained series all outputs remain on the same volume. The reverse series swaps the original writer. Part of the first comparison coincided with a local build. Two additional retained series ran separately. For one million files of 32 bytes the order is ABBA, starting with the candidate. Each output is checked and released before the next restore. The operating system cache remains enabled.

## Final comparison


A million 32-byte files restored in 28.064 s with Beta 7 and 34.326 s with v0.7.1, a decrease of 18.2%. The median of peak resident memory fell from 803 to 454 MiB (−43.4%). The two Beta 7 restores took 30.656 and 25.472 s. The two v0.7.1 restores took 37.953 and 30.700 s. These are small samples on one virtualized storage stack.

| Btrfs workload | Runs per reader | v0.7.1 median | Beta 7 median | Time change | CPU v0.7.1 | CPU Beta 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Full restore, 1 million × 32 B | 2 | 34.326 s | 28.064 s | −18.2% | 25.296 s | 19.932 s |
| Full verify, 1 million × 32 B | 2 | 1.725 s | 1.758 s | +1.9% | 4.188 s | 4.098 s |
| Full restore, 100,000 × 2 KiB retained | 16 | 4.145 s | 4.652 s | +12.2% | 2.648 s | 2.355 s |
| Full verify, retained series | 16 | 0.354 s | 0.357 s | +0.6% | 0.662 s | 0.652 s |
| One file, retained series | 16 | 0.079 s | 0.082 s | +4.0% | 0.097 s | 0.097 s |
| One directory, retained series | 16 | 0.157 s | 0.148 s | −5.6% | 0.142 s | 0.126 s |
| Full restore, 100,000 × 2 KiB single copy | 8 | 3.640 s | 3.068 s | −15.7% | 2.258 s | 1.833 s |
| Full verify, single-copy series | 8 | 0.750 s | 0.675 s | −10.0% | 0.903 s | 0.792 s |
| One file, single-copy series | 8 | 0.082 s | 0.077 s | −5.6% | 0.101 s | 0.092 s |
| One directory, single-copy series | 8 | 0.156 s | 0.144 s | −7.5% | 0.140 s | 0.128 s |

The 100,000-file retained workload still has variable wall time. Beta 7's median was 12.2% longer across all retained runs. Comparing adjacent trials gives a different result. Nine out of 16 pairs finished faster with Beta 7. The median of the paired time changes was −7.8% and the total time was 76.321 s versus 77.488 s. The medians for the four series changed by −18.5%, +1.7%, −13.3% and +12.8%. These numbers do not support claiming a consistent speedup on this workload. Peak resident memory fell in all 16 pairs, with medians of 204 and 154 MiB.

The per-reader median gives each executable's middle observation across the whole series. The paired change computes 100 × (candidate / reference − 1) for each pair before taking the median. Both are reported because storage conditions changed appreciably from one trial to the next.

In the single-copy control the test harness released each destination immediately after checking it. Both reader orders showed a lower median (−19.2% and −6.7%). Five of eight pairs were faster. The combined elapsed time was close, at 28.999 s for Beta 7 and 29.135 s for v0.7.1. The median peak memory fell by 21.3%. These trials did not isolate a cause for the wall-time variation.

On the million-file tree, median voluntary context switches fell from 178,387 to 116,756. Median output blocks were similar (8,929,148 versus 8,950,860). The improvement in the number of sync submissions does not imply a corresponding decrease in disk writes.

The [raw Beta 7 results](engine-080-r7.csv) cover 52 full verifications, 52 full restores and 98 selective restores, counting both versions. All 8,850,225 file comparisons passed. That total includes repeat checks of the same files. No trial was discarded for being slow.

## Beta 6 results

On Btrfs, 16 full restores per reader on retained 100,000-file trees took a median of 3.571 s for the reference and 3.783 s for Beta 6 (+5.9%). The first two series partially overlapped other local test activity. Both additional series also showed a slower median in the candidate. Median CPU time fell from 2.318 to 1.999 s, and median peak resident memory fell from 194,062 to 160,688 KiB. On a million 32-byte files the reference and candidate took 31.854 s and 25.620 s (−19.6%). The harness checked 102 restores and 7,233,825 files, counting each comparison.

Full verification interleaved with million-file restores took 1.772 s versus 2.205 s in two runs per reader. A separate control with eight verifications per reader on one shared repository gave 1.385 s versus 1.416 s (+2.2%), and 3.254 s versus 3.229 s of CPU time. In the 100,000-file control, 16 runs per reader gave 0.306 s versus 0.305 s. These results do not establish an improvement in verification speed.

## Intermediate measurements

On the Beta 5 build, four retained series of 100,000 files gave the following results. In each series both readers used the same repository. The paired change compares neighboring runs within each ABBA or BAAB block.

| Btrfs series | v0.7.1 median | Beta 5 median | Time change |
| --- | ---: | ---: | ---: |
| Reference first | 3.910 s | 3.906 s | −0.1% |
| Candidate first | 5.423 s | 4.128 s | −23.9% |
| Reference first, second run | 7.098 s | 5.768 s | −18.7% |
| Candidate first, second run | 4.605 s | 3.431 s | −25.5% |

The median paired time change was −8.4% versus +1.1% in [Beta 4](engine-080-r4.md). Beta 5 was faster in 10 of 16 pairs, used less CPU in 14 and less memory in all 16. The slowest full restores took 10.264 s for the reference and 9.142 s for Beta 5. Individual trials varied considerably.

The one-million-file comparison took 32.292 s versus 27.493 s, with median peak resident memory of 812 versus 440 MiB. On OverlayFS with 100,000 retained files the medians were 5.357 s versus 4.954 s. The separate one-copy Btrfs control ran during other local build activity and is included for correctness only. Both mixed-permission interruption trials resumed correctly. They started with different numbers of files already published (2,048 versus 1,024), so the 5.385 s and 6.136 s observations do not establish a speed change. Across these Beta 5 series the harness checked 154 restores and 9,051,250 files, counting repeat comparisons.

## Exact path selection

The backup walk now builds a lookup table once for eight or more literal include paths. The index filters ordinary files in unselected directories before sorting. The normal walker still checks retained entries. Matching a directory includes its subtree, and exclusions and protected paths still apply. Wildcards, ambiguous patterns and short lists use the original matcher. The fast path does not speed up unfiltered backups or change restore selection.

In three macOS ARM64 microbenchmark samples, checking 4,096 sibling names against 128 literal includes took a median of 102.76 ms with the general matcher and 33.69 µs using the index, including its construction. The index allocated 6,616 bytes per iteration. This measures only filtering, excluding filesystem enumeration and all data transfers.


## Inventory consistency on an unchanged tree

The Linux control generated 1,000,000 regular files plus deliberately excluded files and directories. Each full directory had 1,025 eligible files, spanning multiple directory reads. The count used for the progress estimate and the independent metadata walk both returned 1,000,000 files with no unintended omissions. The same test runs on 3,073 files by default. This comparison checks a fixed tree. A count collected during concurrent changes cannot serve as a snapshot completeness check.

In two other scale checks, the reader processed one million entries across 123 authenticated pages with a maximum sampled Go heap of 40.9 MiB. The sorted-name buffers used 14,683,136 bytes for 1,048,576 names. Neither figure measures the full process's peak resident memory during a restore.

## Correctness checks

- Linux ARM64 exercised split descriptor windows with collisions at both ends of each half and an odd final batch. It also checked partial sync submissions, failed file and directory syncs, a full volume, cancellation and retry, file replacement, permissions, hard links and attempts to add an unexpected file. The 65,536-file test used four workers before cancellation and two on resume. The actual Btrfs container ran the test as well. The Linux tests also ran with the Go race detector on the affected maintenance paths. Linux, macOS and Windows all exercised recovery after stopping the actual CLI during a restore.
- The macOS run included Go vet, 14 Go packages with tests, large fixtures, the desktop package, targeted race tests and the packaged CLI. The desktop linker reported a duplicate `-lobjc` flag and completed. Linux and macOS both ran the v0.7.1 compatibility script in AES-256-GCM, XChaCha20-Poly1305 and encryption-off modes.
- Windows 11 ARM64 ran Beta 6 and Beta 7 with the packaged CLI, interrupted restore, directory junctions, catalog thresholds, compact metadata, large selections, path filters and blocked console progress. Its directory-junction fixture now uses the native `mklink /J` command with a 30-second limit. The earlier helper stalled while starting PowerShell. A Unix-only directory test skipped on Windows and ran on Unix.
- These results cover the engine and CLI. They do not measure desktop interaction, a real S3 upload, a VPN connection or a complete production backup.

## Reproduce

Use the [Beta 4 comparison procedure](engine-080-r4.md#reproduce) for full restores. Use private empty test directories and absolute paths to both CLI binaries. For the 100,000-file retained series, run the reference writer first and the candidate writer second, then repeat both orders. Add `--temporary-restores` and run each order once more for the 100,000-file single-copy control. The 1,000,000-file series starts with the candidate. Keep four workers and leave the filesystem cache enabled.

For the separate verification control, create a 100,000-file fixture with v0.7.1. On the same configuration, run `verify --full --workers 4` in ABBA BAAB order four times with no restore in between. A denotes v0.7.1. Repeat on 1,000,000 files in the same order twice. The raw series in the Beta 6 CSV are named `verifyonly` and `verifylarge`.

Run the targeted checks from the checkout with a Go toolchain that matches `go.mod`.

```sh
go test ./internal/engine -run 'Test(LiteralSelectionEquivalence|SelectedFiles|DirectoryCount)'
# On a disposable Linux volume with more than a million free inodes
SOVREL_MILLION=1 go test -count=1 -v ./internal/engine -run '^Test(DirectoryCount.*|MillionDirectoryNames|StreamCommittedDirectory)$'
go test ./internal/engine -run '^$' -bench '^BenchmarkSelectedSiblings$' -benchtime=450ms -count=3
go test ./internal/maint -run 'Test(CatalogThresholds|CompactMembership|DenseRestoreLossless)'
# Linux amd64 or arm64, TMPDIR on a disposable Btrfs volume
SOVREL_LARGE_TEST=1 go test -count=1 ./internal/maint -run 'Test(DenseLeafRestoreAndResume|LeafPublication|LeafSplitWindows|LeafWorkerLayout|LeafReuseAfterPartialWindow|LeafSyncRequiresBothResults)'
```
