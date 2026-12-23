# Restore and verification follow-up

Local tests only. The results compare v0.6.0, the first v0.7.0-beta.1 build and a local correction to that beta. Both development executables report the same version. The CSV files distinguish them by their SHA-256 digests and the labels `beta` and `rc`. This is not a published release.

## Changes under test

- During verification and selective restore, an increasing sequence of validated paths proves uniqueness. Keep exact unselected file names in per-page slices instead of indexing each one in a hash table. A hard link, out-of-order path or unresolved parent expands the saved prefix into the original namespace before continuing. This also covers a duplicate across two pages. Retain the original page numbers so a selected hard-link target can be fetched again and authenticated.
- For a full restore, reuse the bounded page capacity estimate when collecting names. Keep the sort fallback for historical manifests. The estimate never determines which entries to restore.
- Convert a compact chunk identifier to all 32 bytes in one pass, requiring exactly 64 lowercase hexadecimal characters. Verify every chunk size and pack membership as before. No page, pack or index is exempted from authentication. File synchronization, exclusive publication and resume checks remain in place.

## Same repository, six readers

Each workload uses one disposable encrypted repository, a new destination per restore and four workers. Reader order is v0.6.0, beta, correction, correction, beta, v0.6.0. Each reader performs full verification, restores one file from the first point and restores one folder and the entire tree from the changed point. The harness checks counts and every restored byte. Means are seconds from two runs per reader. Later reads can benefit from caching or face more disk pressure as restored copies accumulate. Small differences are inconclusive.

| Platform and operation | v0.6.0 | Beta | Correction |
|---|---:|---:|---:|
| macOS, full verification | 0.0819 | 0.0746 | 0.0692 |
| macOS, one file | 0.0581 | 0.0641 | 0.0570 |
| macOS, folder | 0.6672 | 0.6433 | 0.5926 |
| macOS, all files | 7.8314 | 7.5548 | 7.5507 |
| Linux, full verification | 0.4059 | 0.3432 | 0.2429 |
| Linux, one file | 0.0910 | 0.0930 | 0.0760 |
| Linux, folder | 0.1519 | 0.1416 | 0.1242 |
| Linux, all files | 4.1369 | 3.3923 | 3.5775 |

[macOS samples](engine-070-r2-mac.csv) use 3,200 files of 2 KiB in groups of 256 on Apple silicon. [Linux ARM64 samples](engine-070-r2-lin.csv) use 131,200 files of 32 bytes in groups of 1,024 with four CPUs and 4,200 MiB. Compare builds within each platform. The Linux full restore took 5.5% longer than the first beta on this workload and 13.5% less time than v0.6.0.

## Windows 11 under Parallels

[Windows ARM64 samples](engine-070-r2-windows.csv) come from two independent AES-256-GCM repositories on the guest's local disk. The corrected CLI wrote three points per repository with four workers, 3,200 files of 2 KiB in groups of 256, one unchanged pass and a rewrite of every hundredth file. Each reader verified all three points, recovered the first file from the original point and restored the first directory and the entire changed tree. Counts and bytes matched for all 55,312 output files. The elapsed times include CLI startup and exclude the comparison of restored bytes.

Series A ran v0.6.0, beta, the shared correction before the Windows changes (`before-win`) and the final correction (`rc`), then repeated in reverse order. Series B started with the opposite order and mirrored it. Each column gives mean elapsed seconds from four observations per operation.

| Operation | v0.6.0 | Beta | Before Windows changes | Correction |
|---|---:|---:|---:|---:|
| Full verification | 0.10575 | 0.10900 | 0.12025 | 0.10900 |
| One file | 0.10100 | 0.14475 | 0.10200 | 0.10275 |
| Folder | 0.64175 | 0.63250 | 0.63050 | 0.55575 |
| All files | 5.81575 | 5.78300 | 5.91550 | 4.56825 |

Windows now sets file times through the open staging handle before synchronization. The single-threaded preflight reuses the parent check for adjacent siblings and resets it at directory boundaries. Rooted writes, exclusive creation, synchronization and no-replace publication remain mandatory. A regression test compares the exact modification times and payloads of 96 files at 100 ns intervals.

The mean full restore took 21.45% less time than v0.6.0 and 22.8% less than the build before the Windows changes. The corrected samples ranged from 3.916 to 6.349 seconds. The folder restore took 13.4% less time than v0.6.0. Verification and single-file restore were 3.25 and 1.75 ms slower than v0.6.0 on average. These small differences fall within the observed variation.

An additional engine test (`SOVREL_VERIFY_ENTRIES=1000000`, `TestVerifyVolume` in `internal/maint`) used three snapshots sharing one million entries and 123 packs per trial. Each trial built a fresh fixture, fully verified it with four workers and checked a sample restore. The timer excludes fixture creation. In execution order, v0.6.0 took 3.3393 s, the correction took 2.9989 and 2.8478 s, then v0.6.0 took 3.1979 s. The mean fell from 3.2686 to 2.9234 s (10.6%). The large ledger test with 950,000 entries and the 1 GiB recovery test also passed with `SOVREL_LARGE_TEST=1`.

## Fresh million-file repositories

[Individual Linux ARM64 runs](engine-070-r2-large.csv) used 1,060,000 files of 32 bytes, 1,024 per directory, four CPUs, 4,200 MiB, four workers, and AES-256-GCM. Each run created three points including a 1% rewrite, verified them and restored the latest tree into a new destination. All 6,360,000 files from the six complete restores matched. Run order was correction, v0.6.0, beta and then the reverse. The first series overlapped a short Windows cross-build during the reference workload. A separate workload used several host cores during the second series. Total elapsed time includes filesystem and CPU contention.

| Operation | v0.6.0 seconds | Beta seconds | Correction seconds |
|---|---:|---:|---:|
| Full verification | 5.221 / 3.824 | 2.451 / 4.014 | 1.982 / 3.392 |
| Restore one file | 0.635 / 0.640 | 0.429 / 0.692 | 0.357 / 0.660 |
| Restore one folder | 0.716 / 0.700 | 0.545 / 0.815 | 0.448 / 0.945 |
| Restore all | 45.079 / 82.015 | 42.601 / 88.117 | 47.446 / 49.463 |

| Mean process CPU seconds | v0.6.0 | Beta | Correction |
|---|---:|---:|---:|
| Full verification | 6.678 | 5.860 | 3.778 |
| Restore one file | 1.153 | 1.057 | 0.747 |
| Restore one folder | 1.233 | 1.111 | 0.859 |
| Restore all | 62.710 | 68.440 | 41.801 |

The corrected reader used 298 MiB peak RSS for full verification on each run, down from 382 and 392 MiB for the beta. Elapsed verification time improved on both runs. Full restore averaged 48.45 seconds versus 63.55 and 65.36. The first corrected run was still slower than both references, and a single folder was slower in the second run. Two passes under changing load cannot establish a universal speedup. Storage sync and publication remain part of the measured work.

## Reproduction

Run from the worktree using a fresh private directory and binaries built for the test OS. The scale harness leaves generated data in the scratch directory. Use a disposable filesystem and reserve space for all six outputs. For the macOS matrix, use 3,200 files, size 2,048 and width 256.

```sh
python3 tests/benchmark-million.py "$(mktemp -d)" "$FIXED" \
  --reader-matrix "$BASE" "$BETA" --size 32 --files 131200 --width 1024 \
  --workers 4 --full-verify --full-restore --diagnostics
```

For fresh repositories, omit `--reader-matrix` and its arguments, set `--files 1060000`, and run each build in a separate disposable Linux container. No production service or bucket is needed.

## Correctness checks

- The macOS Go suite, vet and race detection for the maintenance package passed. The native scale tests selected the first, last and middle file from 1,048,576 entries, then verified three million-entry snapshots with a restore check.
- Linux ARM64 passed the maintenance and engine suites and selected CLI tests. A disposable restore started with v0.6.0 was interrupted after publication had begun. The corrected build resumed it, and all 33,000 files matched.
- Linux and macOS passed both directions of CLI compatibility with v0.6.0 for AES-256-GCM, XChaCha20-Poly1305 and encryption off. Tests included dry run, versioned restore, full verification, source changes, prune and status.
- New regression cases cover duplicates across pages, file/directory conflicts, missing parents, non-directory parents, child-first archives, cross-page hard links, missing targets and out-of-order names. Every byte value at each of the 64 identifier positions was tested against the canonical alphabet.
- Windows 11 ARM64 under Parallels passed the engine and maintenance suites with 212 top-level tests passing in the standard run, plus selected CLI tests. Both the file and parent symlink replacement tests ran. The x64 CLI was cross-compiled only.
- Windows passed six cross-version CLI runs, writing with v0.6.0 and reading with the corrected build and vice versa under each of the three encryption settings. A separate XChaCha20-Poly1305 workload backed up 32,001 files twice, verified the repository and restored the first point in 43.77 seconds. Each restored file matched the expected content.
- Windows also exercised selective reads over 1,048,576 entries and retention histories of 1, 30 and 365 points. The million-entry Windows checks exercise metadata and sampled recovery. The million-file physical restores were run on Linux.
