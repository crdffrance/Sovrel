# Sovrel 0.5.0-beta.1 engine qualification

This is a local release candidate. No package was published. All workloads
used generated data and disposable repositories. The tests never accessed
the production scanner, its source tree, its credentials or its VPN.

## What changes in a backup

* Small-file metadata collection can overlap one ordered batch. The writer
  still checks identity, source changes, exclusions and chunk availability.
* Authenticated cache pages cover adjacent small files. The writer uses the
  pack references that it already resolved for the manifest. It saves only
  registered references, and a checkpoint can persist hints without pack
  locations. A cache miss or a pruned pack returns to the ordinary lookup.
* Large change baselines can reuse authenticated pages and store sparse
  differences. Omitted entries do not advance the baseline. A suspect
  baseline retains the cleanup safeguard.
* Change notifications can narrow an **extra** run to the affected local
  jobs. An extra run does not replace the scheduled whole-plan backup.
  An individual root with 44 million files still requires a metadata walk.
  There is no assumption that a quiet directory is unchanged.
* The reader adjusts to memory, CPU and observed latency. Linux can also
  report pressure and device activity. The optional background count after
  interruption yields to the real backup under pressure. S3 uses measured
  responses to limit concurrent work. Independent index downloads can finish
  out of order. See [resource use](backup-throughput.md#resource-use-and-verification)
  and [interruption handling](cli.md#interrupted-transfers-and-restore-tests).
* On a new restore with many small files, local syncs overlap while reads and
  content writes stay within the worker limit. The publishing window has a
  maximum of 16 files. Each file retains its sync, close and no-replace
  publication checks. Resume and single-worker restores use the original
  window.

## Timings and interpretation

The [S3 comparison against Snaper and Sovrel v0.4.16](snaper-benchmark.md)
reports separate CLI timings, CPU consumption, memory, checks, version
identifiers and raw data. Do not combine the initial and final candidate
measurements. The final cache improvement records pack references as soon
as the writer finishes the first manifest. The earlier series shows why
recording just the file stamp and chunk ID was insufficient.

A cache hit is different from a deduplicated byte. On the 3,200-file
fixture, changing 32 files required 32 reads and 3,168 cache hits. Updating
all the timestamps required reading all the contents, but uploading zero
new content. New restore points still require metadata.

## Engine timings on macOS ARM64

The [raw results](benchmarks/engine-darwin-arm64.jsonl) cover three samples
per case, with one timed iteration per sample. These medians exclude setup
and CLI startup. The machine was a Mac with an M3 Pro. A four-worker
backup of 32,768 generated files of 2 KiB each used zero simulated latency.

| Operation | v0.4.16 | 0.5.0-beta.1 |
| --- | ---: | ---: |
| Initial pass | 1,385.5 ms | 1,193.4 ms |
| Unchanged pass | 461.0 ms | 232.7 ms |
| Unchanged files per second | 71,077 | 140,801 |
| Single crontab, cold cache | 30.73 ms | 30.79 ms |
| Single crontab, after interruption | 27.68 ms | 28.18 ms |
| Single crontab, warm cache | 15.71 ms | 15.97 ms |

The single-file benchmark used two workers, 3,566 unrelated indexes and
a simulated 2 ms delay per store operation. Both versions required just
one index GET on cold or interrupted runs and none on a warm run. The
v0.4.16 optimization was already effective in this case.

Two algorithm comparisons ran inside the candidate. With four workers
and 64 simulated index requests, every eighth request took 12 ms and
the others took 1 ms. Processing results as they arrived took 47.2 ms
compared with 119.0 ms in input order. Saving the local change baseline
of 1,048,576 records after changing about 1% took 21.4 ms with sparse
pages and 86.5 ms with a full rewrite. Cumulative allocations for this
step increased from 25.2 MB to 52.3 MB. This measures allocated bytes
over time, not peak resident memory.

```sh
go test ./internal/engine -run '^$' -bench '^BenchmarkSmallFiles$/^latency=0s$' -benchtime=1x -benchmem -count=3
SOVREL_BENCH_INDEXES=3566 go test ./internal/engine -run '^$' -bench '^BenchmarkSingleFileIndexSync$' -benchtime=1x -benchmem -count=3
go test ./internal/engine -run '^$' -bench '^Benchmark(IndexTailLatency|SparseChangePages)$' -benchtime=1x -benchmem -count=3
```

## Local upgrade on 270,000 synthetic files

The [results](benchmarks/tree-270000.json) are a compatibility check with
one run per step. On an isolated Linux ARM64 container with two CPUs and
4 GiB of RAM, both source and repository were on a private in-memory
filesystem. Those times do not estimate disk performance.

| Step | CLI | Elapsed | Read file contents | Uploaded content |
| --- | --- | ---: | ---: | ---: |
| Create the repository and first point | v0.4.16 | 7.311 s | 270,000 files | 27,542,343 B |
| Import old hints and back up unchanged files | 0.5.0-beta.1 | 3.288 s | 0 files | 0 B |
| Modify one file in 100 and back up again | 0.5.0-beta.1 | 1.148 s | 2,700 files | 280,443 B |

The unchanged point uploaded 4,788 bytes of metadata. The next run reused
267,300 files without reading their content. This crosses the 262,144-row
boundary of a change-baseline page. Both CLIs completed full verification
and each restored and byte-checked a selected file from all three snapshots.
The file changed in the last snapshot. This distinguishes the new version
from the older contents.

```sh
python3 tests/benchmark-files.py --previous /path/to/old-cli --binary /path/to/candidate --files 270000 /private/empty-scratch-directory
```

## Validation scope

| Platform or case | Evidence |
| --- | --- |
| macOS ARM64 | Go 1.27.5, native `go vet ./...`, `go test -count=1 ./...`, race detector on engine, app, maintenance, storage, fleet and parallel work. The final cache revision also passed the engine race suite. |
| Linux ARM64 | Isolated Go 1.27.5 container, `go test -tags=ci ./...` with GUI test driver. 525 top-level tests and 200 subtests passed. Six skipped tests passed in dedicated unprivileged or disk-full fixtures and one new missing-pack test passed separately. 18 top-level tests and 3 subtests were skipped in that environment, including external services, installed profiles and OS-specific cases. |
| Windows 11 ARM64 | Native VM on an earlier beta build. 11 engine cases, 4 progress cases and packaged recovery in each of the three protection modes passed. The VM entered a prolonged shutdown before the additional downgrade exercise. The final cache revision requires a native Windows rerun. |
| Cross-compilation | The final CLI built for Windows ARM64 and AMD64, Linux AMD64 and macOS AMD64. The engine and app test executables built for both Windows targets. Cross-compilation does not exercise the binaries. |
| Console | Go race tests, 22 JavaScript tests and a strict legacy-decoder test. The additional traffic contains numeric counters only. No live fleet was used. |
| Mixed versions | On macOS and Linux, the old CLI created the repository and first restore point. The candidate verified and restored the old point, then added a new source and new points. The earlier CLI verified the repository and read both old and new points. The exercise covered AES-256-GCM, XChaCha20-Poly1305 and encryption off. |
| Failure cases | Interrupted cache saves, missing packs, altered authenticated pages, changing sources, changed lock owner, interrupted S3 response, unexpected range, cancellation, restore resume, disk full and refusing replacement. |
| Volume | A synthetic 44,374,741-record change baseline round trip (1,064,993,784 bytes), a million manifest entries in 123 authenticated pages, and two generations of a 1 GiB file with a leading insertion and SHA-256 validation on both restores. These are separate tests. |

Old restore points keep their format. A v0.4.16 agent encountering the newer
**local** change baseline for a large modified tree can pause cleanup pending
review after a downgrade. See [unusual changes](cli.md#unusual-changes).
The page cache target does not cap total RAM. The previous-file change map
still scales with the number of files.

## Reproducing the checks

Use disposable directories and two CLI executables compiled for the host.
The reference source used for local builds was `375dacedae64`.
The isolated S3 comparison uses the published Linux ARM64 baseline.

```sh
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./internal/engine ./internal/app ./internal/maint ./internal/store ./internal/fleet ./internal/parallel
SOVREL_LARGE_TEST=1 SOVREL_MILLION=1 SOVREL_CHANGE_VOLUME=1 go test -count=1 -run '^TestStreamCommittedDirectory$|^TestLargeChangeIndex$|^TestOneGiBRecovery$' ./internal/engine
for mode in aes-256-gcm xchacha20-poly1305 off; do
  SOVREL_E2E_PREVIOUS=/path/to/old-cli SOVREL_E2E_PROFILE="$mode" bash tests/cli-platform-e2e.sh /path/to/candidate
done
```

These tests do not establish throughput on production storage, under VPN
latency or alongside concurrent workloads. They do not qualify installers
or the live console for deployment.
