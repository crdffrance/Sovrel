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

## Why a one-file backup may mention thousands of indexes

Every job in the same repository can reuse content from other jobs. Each
pack has an index of the chunks it contains. The counter in
`Synchronizing backup indexes` measures indexes that need importing or
repairing across the repository. It does not count the files in the source.
File progress and the transfer ETA use separate counters.

Sovrel still checks the repository lock, lists packs and indexes, removes
stale local references and repairs missing indexes from authenticated packs.
These checks can take time, particularly when a store paginates large lists.
Keep the local cache on a persistent disk. Deleting it forces a rebuild.

For file jobs with more than 32 existing indexes missing locally, Sovrel can
start the scan straight away. If all the data can be reused from known
packs, even a job spanning multiple manifest pages skips that import.

For a small job (up to 128 entries including directories and 1 MiB of
logical content), only known chunks can be reused directly. Sovrel writes
any unknown content using conditional creates
and verifies the pack and its index by reading them back, including when
the same pack already exists. A different pack containing the same chunks
may duplicate up to 1 MiB of source data per small job.
An explicit `sovrel verify --full` still checks the entire repository.

When a larger job needs an unknown chunk, Sovrel imports the outstanding
indexes and rechecks pending chunks before the first pack is sent. This
can happen partway through a scan, even if the first files were unchanged.
Database exports, stream captures and mirrored
repositories always perform the initial synchronization. The reader can
queue up to two decoded indexes while SQLite saves the preceding ones.
One worker keeps the process sequential.

Sovrel commits verified batches to the local cache during both index import
and upload. Small batches of up to 4,096 chunks commit after 32 packs.
Denser batches commit at 262,144 chunks. A completed pack also triggers
a commit if at least 30 seconds have passed since the transaction began.
The last import batch commits before processing continues. A walk that
reuses existing packs still checkpoints file hints after 65,536 new records
or a write beyond the same time interval. After an
interruption, a new run may revisit source files and repeat the unfinished
batch. Only a published snapshot is a restore point. Cache checkpoints alone
never publish a snapshot or advance the file-change baseline. File hints
store the original high-entropy flag so a retry can still trigger the
unusual-change safeguard without rereading unchanged files.

For example, a small crontab backup can finish while thousands of existing
indexes remain outside the local cache. The backlog is shared with other
jobs using that cache. The next large backup with new content can still
need it. Removing the cache or interrupting a repair can make the next
scan slower.

## Resource use and verification

Sovrel batches up to 128 selected regular files of at most 64 KiB each.
Readers check file identity, size and timestamps. The writer processes the
results in source order. The read limit respects the worker setting and
periodically rechecks available memory and the runtime CPU limit. Paced
source reads and cautious roots use the regular path. Hard links retain
their identity checks. Set `--workers 1` for serial reads and publication.

One writer owns the cache across transactions. File hints are authenticated and
validated against the chunk index before reuse. Packs and manifest pages
share a bounded pool. Up to two page uploads can be pending. Each page
waits for its referenced packs. The snapshot is published only after all
pack and page checks succeed.

During a filtered backup, Sovrel reads large directory listings in batches
and sorts only matching regular files plus the directories and special
entries needed for traversal. The full directory still has to be enumerated.
Previews and estimates still account for exclusions. The writer reuses
validated pack references for small files in the current and waiting
manifest pages, avoiding a second SQLite lookup per cached chunk.

The repository format is unchanged. Large local change baselines are split
into authenticated 6 MiB pages. Sovrel skips rewriting an identical baseline
only after authenticating the header and comparing every page under the
writer lock. Changed baselines are replaced in one transaction. Each page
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

## Reproducing the repository index benchmarks

Use the same `internal/engine/index_sync_bench_test.go` on both revisions.
Run each command separately, with other workloads idle, and compare the
medians for the same scenario.

```sh
SOVREL_BENCH_INDEXES=3566 go test ./internal/engine -run '^$' -bench '^BenchmarkSingleFileIndexSync$' -benchtime=1x -benchmem -count=3
SOVREL_BENCH_INDEXES=1024 go test ./internal/engine -run '^$' -bench '^BenchmarkFullIndexSync$' -benchtime=1x -benchmem -count=3
```

The first benchmark writes one crontab-sized file to a repository with
one chunk per historical pack. The second uses 512 chunks per historical
pack and 256 files already stored in the repository. It also measures a retry
after interruption at 75% of the index import. The one-file retry interrupts
the preceding attempt at the end of the source walk.

Both benchmarks use a real encrypted repository format, SQLite, two workers
and an in-memory object store with a simulated 2 ms delay per store call.
Setup and validation are outside the timed interval. Counts include
verification reads. A logical list can require several requests on S3.
The timings exclude CLI startup, credentials, lease acquisition and WAN
conditions. They do not predict elapsed time on a production server.
