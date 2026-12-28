# Backup startup after repository changes

The candidate builds on v0.9.0. No repository format, cipher, retention policy or cache schema change is required. The measurements below cover one Linux x86-64 host with a shared NVMe disk. Timing varies with competing disk activity.

## How to read the CLI

- **Counting files in the background** supplies an estimate. Other preparation work can continue after counting has finished.
- **Updating local deduplication cache** reports obsolete pack references removed from the local SQLite database. The counter advances after a transaction commits. The percentage applies only to cache cleanup.
- **Synchronizing backup indexes** counts remote indexes. The first upload can occur later, during source processing.
- **Cache preserved** means that the agent had cached packs and now sees neither packs nor committed restore points. It stops before deleting those references. Check the original storage location, repository identity and provider history. Run `sovrel verify --full` and preserve any independent copies. An index alone cannot restore the stored data.

After cancellation, the next run lists the remote objects again. Each committed batch removes the pack markers and corresponding chunk mappings together. An interrupted, uncommitted batch rolls back. The normal cleanup path bounds work by pack count, affected rows and elapsed time, checked between statements.

If at least 1,024 pack references are stale and only 1–32 remote packs remain, the agent can clear the four local lookup tables in one transaction. It then rebuilds the mappings from authenticated repository objects. This retains file hints and change history. A failed authentication prevents publication. This path can require extra index downloads.

## Isolated cache comparisons

The test used the installed v0.7.1, an unchanged v0.9.0 build and the candidate on the same host. Each trial copied the same disposable SQLite fixture back into the test profile, ran a backup of one unchanged 11-byte file, checked SQLite and its surviving mappings, repeated the backup, ran full verification with a restore drill, and compared the restored file byte for byte. All completed successfully. Each timed interval below is the first backup including cache maintenance. Fixture setup and validation are outside that interval.

Each version ran three times. The order was B/C/A, C/A/B, A/B/C, where A is v0.7.1, B is v0.9.0 and C is the candidate. All processes ran at reduced CPU and disk priority. Values are medians. CPU time combines user and system time. Write volumes use the Linux child process block-output counter and exclude fixture preparation.

| Fixture | Metric | v0.7.1 | v0.9.0 | Candidate |
| --- | --- | ---: | ---: | ---: |
| 73,080 stale, 1 live | Elapsed, s | 5.396 | 5.437 | 0.346 |
| | CPU, s | 4.681 | 5.124 | 0.297 |
| | Writes, MiB | 189.3 | 189.5 | 0.4 |
| 12,075 stale, 40 live | Elapsed, s | 6.153 | 4.728 | 4.694 |
| | CPU, s | 1.043 | 1.346 | 0.580 |
| | Writes, MiB | 100.5 | 100.6 | 73.4 |

Both fixtures used synthetic identifiers, including 75 compact packs each. Legacy packs held four mappings each in the first fixture and fourteen in the second. These databases were about 95 and 52 MiB. They reproduce pack counts and exercise both cleanup paths. They cannot predict maintenance time for a multi-gigabyte cache or external S3 throughput. For the second fixture the elapsed difference from v0.9.0 is within run-to-run variation.

## Ordinary operations

The built-in `sovrel benchmark --files 3200 --workers 4 --json` used a temporary local destination. The initial local benchmark ran before the final checkpoint threshold adjustment. This workload has no stale pack removal. The three-run median times in milliseconds were as follows.

| Operation | v0.7.1 | v0.9.0 | Candidate |
| --- | ---: | ---: | ---: |
| Initial backup | 219 | 222 | 210 |
| No changes | 50 | 26 | 31 |
| 1% changed | 76 | 42 | 39 |
| Full verification | 32 | 32 | 30 |
| Full restore | 564 | 542 | 525 |

The unchanged run took 5 ms longer than v0.9.0 in this sample. The cache cleanup speedup applies to workloads with many stale references. It is not a general backup speedup.

## Regression tests

```sh
go test ./internal/engine -run 'TestRetire|TestCacheCheckpointResumeIndexImport|TestSmallBackupChecksRemoteIntegrity'
go test ./internal/app -run 'TestBackupCacheCleanupLog|TestInventoryMigrationFromOlderCLI'
```

Tests cover cancellation after a checkpoint, rollback on a simulated SQLite failure, reauthentication of surviving indexes, an empty listing after a populated backup, progress reporting and reuse of the remaining data.
