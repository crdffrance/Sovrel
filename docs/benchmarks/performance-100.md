# Sovrel v1.0.0 compared with v0.9.0

28 December 2026 · Linux amd64 · four workers · production host with a separate backup running throughout. All benchmarks used disposable data. No production restore point was modified. Times include command startup for S3, while the local benchmark times individual phases.

## S3 over the host VPN

Four new repositories on the same MEGA S3 endpoint used separate prefixes, separate vaults, AES-256-GCM and automatic compression. Each source contained 512 small files and one 48 MiB file, 48.5 MiB in total. The writer order was A/B/B/A. The opposite release read each snapshot, ran `verify --full` and restored to a fresh directory. SHA-256 digests and relative paths matched for all 513 files on each of four runs. Initialization, key generation and the final file comparison are outside the timed intervals.

| Writer | Backup (s) | Reader | Full verification (s) | Restore (s) | Metadata written (bytes) |
| --- | ---: | --- | ---: | ---: | ---: |
| A · v0.9.0 | 32.306 | B · v1.0.0 | 17.573 | 19.509 | 41,055 |
| B · v1.0.0 | 25.625 | A · v0.9.0 | 20.515 | 22.715 | 41,731 |
| B · v1.0.0 | 28.000 | A · v0.9.0 | 16.904 | 18.563 | 41,731 |
| A · v0.9.0 | 31.373 | B · v1.0.0 | 19.050 | 23.166 | 41,337 |

| Operation, grouped by the version performing it | Mean v0.9.0 (s) | Mean v1.0.0 (s) | Elapsed time change |
| --- | ---: | ---: | ---: |
| Backup | 31.84 | 26.81 | −15.8% |
| Full verification | 18.71 | 18.31 | −2.1% |
| Restore | 20.64 | 21.34 | +3.4% |

All runs uploaded 44,587,590 content bytes and reused 6 MiB. Readback bytes matched uploaded content plus metadata in each run. Metadata grew by 535 bytes on average. With only two observations per release, the small differences in restore and verification overlap ordinary variation. These trials test the whole binary. They cannot isolate the contribution of individual optimizations or predict the duration of a complete multi-million-file plan.

## Small files

`sovrel benchmark --files N --workers 4 --json` ran with a private temporary directory, an isolated network namespace, low CPU priority and idle I/O priority. Files were 2 KiB each. Each trial included full verification and a byte comparison after restore. Unchanged backups uploaded zero content bytes. Values are median milliseconds, with alternating versions. NVMe values use rounded observations.

| Phase | NVMe 10,000 files · A | NVMe · B | tmpfs 100,000 files · A | tmpfs · B |
| --- | ---: | ---: | ---: | ---: |
| Initial | 298 | 301 | 1,330.11 | 1,370.26 |
| Unchanged | 56 | 67 | 273.31 | 278.20 |
| 1% changed | 102 | 117 | 497.09 | 492.62 |
| Full verification | 55 | 52 | 364.10 | 396.89 |
| Full restore | 1,058 | 991 | 2,368.17 | 2,312.10 |

Nine NVMe trials and three tmpfs trials per release. The v1.0.0 results show slower incremental backups on NVMe and slower verification in memory. The local results do not establish an overall speedup. See [cache reconciliation](cache-reconciliation.md) for separate tests of obsolete cache entries and the interrupted cleanup path.

## Safety and scope

The update bounds outstanding upload and verification work, retains the shared request limit, and requires authenticated readback before publishing the corresponding index. Local cache changes preserve the existing schema. Optional console telemetry negotiation can be reused briefly. Authentication and command authorization are checked independently.

The full Go suite ran on macOS, with additional race tests for the changed code paths. Linux ran targeted engine and application tests plus the benchmarks above. Windows amd64, macOS arm64 and Linux arm64 CLI builds were checked by compilation. The Linux rollout covered one host's CLI and agent. The separate backup process kept its original binary, so its live progress is excluded from all v1.0.0 results.

| Linux amd64 CLI | SHA-256 |
| --- | --- |
| v0.9.0 | `d7651f0bfefbab4ce29c99f7d914ed0cacad8ce91f911f1a72d66b3ad15d1cd1` |
| v1.0.0 | `a1c0a6d89168a91ff566431ee93a40a1667513fad9b0e289cf178e74464afd3e` |
