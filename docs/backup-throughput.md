# Backing up large file trees

Run your usual backup command. A new source starts with live counts. A later
run uses the previous estimate. Add `--estimate` if you need a count before
the backup starts and can afford an additional walk. File changes during a
backup can still make an estimate inaccurate.

## Reading progress

A normal first run makes one pass. Sovrel stores the file count and logical
size in the local repository cache as soon as the source walk finishes,
before the final transfers and publication. An explicit `--estimate` also
saves its complete inventory immediately. A dry run leaves this cache alone.

If the first walk is interrupted without a known total, the next run uses
one additional metadata reader alongside the backup. This can increase
disk activity until the count finishes. A partial walk never replaces a
complete count. Changing the source selection invalidates the corresponding
estimate. Existing backups and older completed estimates remain readable.
If an older CLI left an interruption in the same plan's local journal,
Sovrel can also count that source in the background on the next attempt.
If neither an inventory nor a matching interruption survives, the total
stays unknown until a walk finishes. Use `--estimate` for a pre-count.

A compatible console receives the same estimates as the CLI. The overall
percentage covers all selected file jobs when their sizes are known. The
current job's reuse and deduplication describe its processed content. An
idle or disconnected agent cannot provide a reliable remaining time.
An interrupted run does not confirm the creation of a restore point.

* **Progress** uses logical bytes across the selected files. For several
  file jobs, `Overall` combines actual bytes from completed jobs with the
  current and remaining estimates when sizes are known.
* **ETA** extrapolates recent work after index synchronization. Data waiting
  for upload or verification still counts as outstanding work. The rate
  can change sharply when moving from cached files to new content.
* **Files per second** helps compare trees with many small files.
* **Processed** includes both new and reused file contents.
* **Sent** tracks uploaded content. Compression and deduplication can
  substantially reduce it. Pack uploads finish in bursts and read-back
  verification takes time. Check the final snapshot summary for totals.

The desktop also displays recent file throughput during manual and scheduled
backups. Rates are local observations. A fast cache hit can make processing
faster than the network.

## Resource use and verification

Sovrel batches up to 128 selected regular files of at most 64 KiB each.
Readers check file identity, size and timestamps. The writer processes the
results in source order. The read limit respects the worker setting and
periodically rechecks available memory and the runtime CPU limit. Paced
source reads and cautious roots use the regular path. Hard links retain
their identity checks. Set `--workers 1` for serial reads and publication.

One writer owns the cache transaction. File hints are authenticated and
validated against the chunk index before reuse. Packs and manifest pages
share a bounded pool. Up to two page uploads can be pending. Each page
waits for its referenced packs. The snapshot is published only after all
pack and page checks succeed.

The repository format is unchanged. Large local change baselines are split
into authenticated 6 MiB pages and replaced in one transaction. Each page
is bound to the job, generation and position. A missing or unreadable page
triggers the existing cleanup safeguard. See [downgrades and unusual
changes](cli.md#unusual-changes). Memory and cache storage for change
tracking still grow with the number of files. The batch limit only bounds
source read-ahead.

## Reproducing the benchmark

Use the same hardware, Go toolchain and worker settings for both revisions.
Copy `internal/engine/small_bench_test.go` into a clean checkout of v0.4.12
and run this command in each tree independently.

```sh
go test ./internal/engine -run '^$' -bench '^BenchmarkSmallFiles$' -benchtime=1x -count=3 -timeout=15m
```

Compare median elapsed time within each scenario. Each sample uses 32,768
deterministic 2 KiB files, a fresh encrypted repository and four workers.
The warm scenarios first run an untimed backup into the same repository.
The timed part includes the engine backup through publication. Fixture
creation, reading back the committed manifest for the test and optional CLI
pre-scans are outside the timer. Delay scenarios add 165 ms per object
write and read using a local store. They model latency without simulating
provider throttling or network bandwidth.

Optional scale tests exercise a million synthetic manifest entries and a
1,064,993,784-byte local baseline. The latter uses repeated input buffers
and requires at least 3 GiB of temporary disk space. These tests exercise
formats and limits independently of file enumeration.

```sh
SOVREL_MILLION=1 go test -count=1 -run '^TestStreamCommittedDirectory$' ./internal/engine
SOVREL_CHANGE_VOLUME=1 go test -count=1 -run '^TestLargeChangeIndex$' ./internal/engine
```
