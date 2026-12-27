# Sovrel 0.9 performance measurements

## Ten million files on Linux (R8)

Four workers backed up ten million deterministic 32-byte files to a local RustFS S3 endpoint in an isolated Linux ARM64 VM. The client and server shared four vCPUs and 7 GiB of RAM. The temporary disk used ext4 with 1 KiB blocks. The data set emphasizes per-file overhead. It does not predict external S3 throughput over a VPN.

| Elapsed time in seconds | R7 | R8 before tuning | R8 after tuning |
| --- | ---: | ---: | ---: |
| First backup | 865.80 | 845.24 | 791.23 |
| No changes | 66.96 | 67.01 | 66.83 |
| 100,000 changed files | 125.23 | 122.67 | 104.80 |
| Full verification | 22.86 | 19.21 | 18.13 |
| Restore one file | 4.08 | 5.50 | 3.92 |
| Restore all files | 890.66 | 883.35 | 749.66 |

First backup times for R7 and tuned R8 and all unchanged times are means of two runs. Other rows use single observations. Each complete restore was checked independently against the expected paths and bytes. The local cache fell from 2,740 to 1,955 MB relative to R7. Uploaded metadata changed from 746 to 740 MB. With one change per hundred files, metadata still cost 420 MB. The measurements predate the final Windows directory timestamp and restore counter fixes.

## Fifth preview build (R5)

Linux ARM64 and amd64 can release the exclusive pack cache lock before writing a dense directory. A worker copies at most 2 MiB of authenticated payload for that directory, without retaining its pack slices. This optimization targets large trees of tiny files. It leaves file and directory synchronization, exclusive publication and the repository format unchanged.

The repeated comparison used Linux ARM64, Btrfs, local RustFS, four workers, two CPUs and a 4 GiB client limit. Each trial restored one million 32-byte files after changing 1%. R3 and R5 read the same point in R3/R5/R5/R3 order. Each trial passed independent path, content, type, mode, ownership, link count and modification time checks.

| Client | Full restore (seconds) | Mean CPU (seconds) | Mean peak MiB |
|---|---|---:|---:|
| R3 | 62.515, 39.123 | 29.426 | 479.9 |
| R5 | 34.059, 42.529 | 25.837 | 491.4 |
| Snaper 3.18.2 | 26.953 | 45.799 | 1147.9 |

The Snaper control used its own repository and passed the independent path and byte checks. Its previous observation was 19.874 s. The experimental R4 rolling sync queue was discarded after it took 26.454 and 40.516 s on a separate point versus 32.991 and 29.663 s for R3. The one-minute host load average dropped from 13.49 to 7.31 during the R5 comparison. Results are sensitive to host and disk activity. The Snaper observation was taken earlier on a separate repository. They do not establish an overall lead over Snaper.

## Third preview build (R3)

The R2 and R3 binaries both identify as 0.9.0-beta.1. R3 uses a smaller Zstandard window for large automatically compressed pages and a descriptor-based fast path on Linux for eligible private files. It still synchronizes every restored file and checks each completion. There is no repository format change.

| Full restore (seconds) | 0.8.0 | R3 | Snaper 3.18.2 |
|---|---:|---:|---:|
| 1,000,000 × 32 B | 44.465 | 32.260 | 19.874 |
| 32,000 × 2 KiB | 1.0342 | 0.9196 | 0.5464 |

The million-file comparison uses the R2 controls below and one isolated R3 run on the same fixtures. The 32,000-file row uses three new runs per tool in rotating order and reports medians. Both tests restored after changing 1% of the files. Each full restore passed independent path and content checks. Metadata uploaded on the million-file change fell from 42,313,201 bytes in R2 and 42,026,489 in 0.8.0 to 41,419,706 in R3. Changes spread over many pages still require rewriting those pages.

A separate local-disk check used a single R3 point with one million 32-byte files, four workers and directories of up to 4,096 files. Full restore averaged 34.062 s for R2 and 31.913 s for R3 in R3/R2/R2/R3 order. All four outputs passed separate byte, type, mode, owner, group, link count and modification time checks. This test uses a different fixture and storage path from the S3 comparison. Snaper still leads both S3 full-restore comparisons.

On Linux, adaptive S3 reads for restore and full verification can retain two workers on busy multi-core hosts with sufficient memory. Explicit worker settings, battery constraints and configured bandwidth limits take precedence. In a two-CPU simulation with the same 96 MiB point, 90 ms request delay and 160 Mbit/s download limit, median restore went from 15.212 s in 0.8.0 to 9.448 s in R3. Median full verification went from 15.474 s to 9.821 s. Four trials per build issued 32 requests per restore and 42 per verification. Other tests shared the host.

On an actual S3 endpoint over a VPN, full restore averaged 30.44 s in 0.8.0 and 15.96 s in R3. Full verification averaged 19.92 s and 13.42 s respectively. Both clients read the same isolated encrypted point of 8,195 synthetic files (about 17 MiB) twice in ABBA order. These timings are sensitive to network variation and do not predict performance on a large production tree.

## Earlier preview (R2) on one million small files

These are engineering observations from Linux ARM64 containers on Btrfs with a disposable S3-compatible RustFS service. Each CLI used four workers, two CPUs, a 4 GiB limit and a fresh client volume. Each file contained 32 deterministic bytes. The last directory contained 64 files. One percent of the files changed before recovery. Restored paths and contents were checked separately from timing.

| Operation (seconds) | 0.8.0 | 0.9.0-beta.1 | Snaper 3.18.2 |
|---|---:|---:|---:|
| First backup | 17.604 | 12.259 | 247.225 |
| Unchanged | 3.735 | 2.403 | 5.945 |
| 1% changed | 4.765 | 3.870 | 5.431 |
| Only timestamps changed | 13.180 | 9.326 | 283.288 |
| Restore all | 44.465 | 30.653 | 19.874 |
| Restore one file | 1.124 | 0.818 | 1.454 |

Each cell uses one observation. The Snaper control replaces a first series affected by concurrent disk activity during restore (70.507 s). The timestamp-only measurement comes from the first series. First backups for Snaper overlapped other checks. These numbers characterize many directory entries with just 30.5 MiB of payload. A large live repository over a VPN requires separate measurements.

Peak client memory for full restore fell from 811.2 MiB to 493.5 MiB. During the 1% change it rose from 182.3 MiB to 201.0 MiB. Snaper used 1,155.0 MiB and 107.3 MiB respectively. All Sovrel unchanged runs reported zero source bytes read and zero content uploaded.

## Earlier preview (R2) on 32,000 files of 2 KiB

Median seconds across ten repetitions per product with rotating order, four workers, a two-CPU limit and 2 GiB per container. All 30 full and 30 one-file restores after changing 320 files passed independent content checks.

| Operation | 0.8.0 | 0.9.0-beta.1 | Snaper 3.18.2 |
|---|---:|---:|---:|
| First backup | 0.5412 | 0.5290 | 0.8358 |
| Unchanged | 0.2020 | 0.1904 | 0.3410 |
| 1% changed | 0.2464 | 0.2381 | 0.3253 |
| Only timestamps changed | 0.3096 | 0.3007 | 0.8465 |
| Restore all | 1.0388 | 0.9625 | 0.5328 |
| Restore one file | 0.0620 | 0.0645 | 0.0975 |

Snaper remains faster at full restore. A separate limited-link simulation with 96 MiB of data, 90 ms delay and four reads per build showed 2.1% longer full checks and 2.9% longer restores for this preview than for 0.8.0. Request counts held at 42 for verification and 32 for recovery. The host was shared.

## Reproduction

The first command requires an empty private scratch directory on an isolated machine. The second uses disposable containers and the image digests pinned in the harness. Set the paths to local executables built for that machine or for the Docker client respectively. Build the two Sovrel versions with the same compiler and flags.

```sh
python3 tests/benchmark-million.py "$scratch" "$candidate" --files 1000000 --size 32 --width 4096 \
  --workers 4 --compare "$base" --full-verify --full-restore --restore-compare "$base" --temporary-restores
python3 tests/benchmark-snaper.py --baseline "$base" --candidate "$candidate" --snaper "$snaper" \
  --files 32000 --workers 4 --runs 10 --client-volume --restore-changed-only
```

For the million-file S3 comparison, replace the file count with 1000000 and use `--tiny-tree --runs 1` in the second command. Save stdout and validate the run with `python3 tests/snaper-report.py comparison.jsonl`.

Repeat the first command with the executables swapped and a new scratch directory. The read-only recovery workflow runs a smaller paired test on changes and the million-file case on its schedule. It rejects missing evidence and content mismatches. Timing is reported separately from functional pass/fail.
