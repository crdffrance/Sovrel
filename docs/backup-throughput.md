# Backing up and restoring large file trees

The [0.8.0 beta comparison](benchmarks/engine-080-r11.md) covers large trees, changing files and S3.
See the [0.7.0 backup measurements](benchmarks/engine-070.md) and
[restore and verification results](benchmarks/engine-070-r2.md) for timings,
workload sizes and limitations. The [0.6.0 report](benchmarks/engine-060-r2.md)
provides the earlier baseline.

Run your usual backup command. A new source starts with live counts. A later
run uses the previous estimate. Add `--estimate` if you need a count before
the backup starts and can afford an additional walk. File changes during a
backup can still make an estimate inaccurate.

See the [small-file I/O comparison](small-io-results.md) and the [release candidate benchmarks](snaper-benchmark.md#beta-14-results). Existing repositories and restore points
use the same format. Keep the local cache between runs. Even an unchanged
tree requires a metadata walk to detect changes.

## Reading progress

Example file counters for a run with 32 changed files out of 3,200

```text
Source files · cache 3168/3200 (99.0%)  read 32 files (64.0 KiB)  metadata sent 134.1 KiB
```

A cache hit avoids a file content read after its identity and chunk references
pass validation. The denominator counts successful file reads and cache hits.
Hard-link aliases do not require another read. Deduplication is measured in
bytes. A file with changed timestamps can require a full read even when the
resulting backup reuses every byte. Source byte counts include data processed
on a discarded attempt. Metadata uploads are separate from content uploads.
On Linux, cache disk activity measures the whole cache device where available.
Older consoles can still receive progress without these extra counters.

For a live regular file of at least 8 MiB, the writer rechecks the open file
and the rooted path after the first 4 MiB of classified data, then every
8 MiB or one second at chunk boundaries. It checks again before submitting
a pack after a wait. These are check intervals, so a blocking read can take
longer. The final length and identity checks remain mandatory. Frozen sources,
cloud placeholders and archive streams retain their own read policies.

On rejection, the writer drops only new chunks of this attempt that have
not yet been submitted. Chunks borrowed from another file remain available.
Submitted packs finish the usual readback. A changed file can be retried
once after the walk of its root, with one shared 200 ms settling interval
and an 8 MiB queue for relative names. A persistent change remains visible
as an omission or fails the operation under the configured strict policy.
The counters describe classified source bytes and uncompressed bytes held
back. They exclude unconsumed read-ahead and do not estimate network savings.

The first run begins copying immediately. On Linux and macOS, a large new
directory tree gets a background count after 4,096 files. If the first run
stopped without a total, the retry starts counting right away. This extra
reader yields under pressure. It uses directory entry types where available,
checks directory identity and respects path exclusions. It never reads file
contents. Filesystems without type information may require metadata lookups.

The count is an estimate. A protected hard link can appear in the count
and still be excluded during backup. The normal scan independently checks
every file and its identity. Delegated, marker-based, cautious, snapshot
and include-filtered sources use the full estimator on retry, as do
platforms without the fast count. Use `--estimate` for a detailed pre-scan.

The local repository cache retains completed counts across interruptions.
A completed source walk without omissions records actual totals before
the final uploads finish. On a live tree the count may differ from the
earlier estimate. Once the source walk finishes, Sovrel stops projecting
a scan ETA during the remaining uploads. A complete walk also updates
the displayed totals. Partial counts never replace a good inventory.
Changing sources or filters invalidates scoped estimates. A dry run leaves
the inventory alone.

For new caches, SQLite keeps encrypted file records separate from the
search keys. Older caches stay readable. On access, the agent can move
up to 64 authenticated groups per second into the new layout. It pauses
these optional moves under resource pressure or below 512 MiB of free
cache space. Keep the existing cache in place. Downgrading can cause
additional source reads while rebuilding local hints.

A compatible console receives the same estimates as the CLI. The overall
percentage covers all selected file jobs when their sizes are known. The
current job's reuse and deduplication describe its processed content. An
idle or disconnected agent cannot provide a reliable remaining time.
An interrupted run does not confirm the creation of a restore point.

* **Progress** uses file counts for a single job with at least 4,096
  files averaging up to 32 KiB each, or when only a count is known.
  The CLI marks these estimates with `files`. For several file jobs, `Overall` combines actual bytes from completed jobs with the
  current and remaining estimates when sizes are known.
* **ETA** extrapolates recent work after index synchronization. Data waiting
  for upload or verification still counts as outstanding work. The rate
  can change sharply when moving from cached files to new content.
  While counting files, each queued unique chunk represents approximately
  one outstanding small file. Mixed file sizes can make this conservative.
  For a single file job with enough observations, Sovrel takes the slower
  forecast from file count and byte volume over the most recent two minutes.
  This includes time between confirmed packs. If the transfer stalls the ETA
  disappears. For a tree of a million or more files, the CLI also shows
  the byte percentage when it differs from file progress by five percentage
  points or more. The display reserves 100% for a committed restore point.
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
A delayed request no longer blocks importing completed independent indexes.
One worker keeps the process sequential.

Sovrel commits verified batches to the local cache during both index import
and upload. Small batches of up to 4,096 chunks commit after 32 packs.
Denser batches commit at 262,144 chunks. A completed pack also triggers
a commit if at least 30 seconds have passed since the transaction began.
The first confirmed pack also triggers an early checkpoint when at
least 8,192 new file hints are pending and the transaction is at least
one second old. The last import batch commits before processing continues.

On warm or sparse walks, a batch of 65,536 file hints also triggers a
checkpoint. A cold walk may group up to 262,144 hints once the exact
resident chunk set has given way to a membership filter. This requires
at least 32,768 pending chunks, a SQLite cache budget of at least 32 MiB
and at least 4 GiB available on the cache volume. If the space probe
fails, Sovrel keeps the shorter interval. Each batch still checks the
30-second limit. After an
interruption, a new run may revisit source files and repeat the unfinished
batch. Only a published snapshot is a restore point. Cache checkpoints alone
never publish a snapshot or advance the file-change baseline. File hints
store the original high-entropy flag so a retry can still trigger the
unusual-change safeguard without rereading unchanged files.

After an operation finishes, the CLI writes a local authenticated receipt
before releasing its remote repository lock. If the release is interrupted,
a later run using that cache can replace the exact matching finished lock
with a conditional write. A process killed during a backup cannot leave
this receipt for that operation. Age alone never authorizes recovery.
Confirm that the owner has stopped before any manual unlock.

For example, a small crontab backup can finish while thousands of existing
indexes remain outside the local cache. The backlog is shared with other
jobs using that cache. The next large backup with new content can still
need it. Removing the cache or interrupting a repair can make the next
scan slower.

## Resource use and verification

### Scanning large directories

On Linux and macOS, Sovrel sorts names in groups of up to 8,192. For a
larger directory it stores shared prefixes compactly in memory and merges
the groups in name order. It reads metadata as needed. Memory use still
grows with the number and length of names. Windows uses the
metadata supplied by directory enumeration. Very deep paths use the
ordinary listing. With include filters, the backup can filter before
sorting. Previews and estimates still account for exclusions. If a directory
becomes a named pipe between inspection and descent, the Unix scanner
reports the change instead of waiting for a writer.

Sovrel batches up to 128 regular files of at most 256 KiB each.
A batch contains at most 8 MiB of source data. The reader starts a new
batch before exceeding either limit. This includes files that still
fit in one chunk and previously interrupted the batch. Eligible
scans overlap metadata lookup with the previous batch. Readers check
identity, size and timestamps. Hard links retain their identity checks.
The writer preserves source order. Read concurrency adjusts to memory,
CPU and observed latency within the worker limit. Paced reads and cautious
roots use the ordinary path. Use `--workers 1` for serial reads and publication.

On Linux, supported kernels can open eligible nested files relative to
the saved root directory descriptor in one lookup. Symlink traversal and
escape from the root are forbidden. The standard rooted implementation
remains available on other kernels. Both paths check the file identity
before and after reading. Two high disk utilization samples are required
before reducing concurrency on that signal alone. A slow read batch,
memory limits or system pressure can reduce concurrency sooner.

### Reusing files and chunks

One writer owns the cache across transactions. Authenticated pages group
16 to 128 small-file hints. Pages containing files larger than 64 KiB
have a separate local key prefix. Older versions ignore these pages
and can reread source files during the first scan after a downgrade.
Original pages keep their 64 KiB validation limit. Snapshot formats
and chunk boundaries are unchanged. When an insertion or deletion shifts later
files, Sovrel retains eight pages in either direction. If at least half the
batch is still missing after a full forward window, it probes up to eight
more pages per batch, remembering the displacement within this directory.
A probe never grants a cache hit on its own. Each hit
must match the keyed absolute path and file stamp. Reuse requires a
registered pack with its index present. Misses can fall back to older
individual hints or a fresh read. Unchanged pages avoid re-encoding and
SQLite writes. An empty file cache skips lookups for older records and
still writes hints for the next run.

After 128 overlay probes, the writer can index the keys of up to 4,096
sparse changes in memory to avoid querying absent records. Larger or
incomplete sets use the ordinary lookup. Matching overlays still require
authentication and a match with the digest of the original page.
During a slow transfer of a file of at least 32 MiB, a completed pack can
also trigger a checkpoint after ten seconds when the transaction holds at
most 4,096 new chunks. This saves verified work locally. Only a committed
snapshot is a restore point.

The writer keeps up to 16,384 recently verified chunk locations for
manifest assembly and batched duplicate lookup. A location can be reused
only while its pack is still registered. A cache miss or eviction falls
back to the usual index lookup. If a complete in-memory chunk index outgrows its budget,
a Bloom filter of up to 16 MiB can identify new chunks without a database
query. Possible matches still require a lookup. Sovrel skips building this
filter from an already large on-disk index. The SQLite page cache targets
1 to 512 MiB according to available memory. The in-memory chunk tables
have a separate budget. They shrink at a memory check even when the
SQLite setting stays unchanged. Total process memory can be higher.

Packs and manifest pages share a bounded pool. Normally one page waits for
its packs and at most two page publications overlap. Each page waits for
its own verified packs. Sovrel publishes the snapshot only after all pack
and page checks succeed.

### Distant S3 storage

Sovrel times successful S3 GET response headers, including listings. It
adds no probes. A counter between zero and four goes up when a response
takes at least 120 ms and down for a faster response. At two or more,
a direct S3 backup can stage up to four pages, subject to available memory
(one slot per 256 MiB), the worker limit and network backoff. One worker,
paced backups and mirrored stores keep the ordinary staging policy. The
worker limit still applies across data, index and manifest requests.

On these longer links the writer can carry the last part of a pack across
a page boundary while another upload is in flight. It does this below
6 MiB and 6,144 chunks, within the existing 8 MiB target and 8,192 chunk
limit. A page that needs the data forces a flush before it can be indexed.
This changes grouping only. Chunk boundaries, repository format, encryption
and the checks before publishing a restore point stay the same.

For high-latency S3 pack uploads without Object Lock, the client can send
the signed request body without waiting for HTTP 100 Continue. The
conditional create and full authenticated readback are still mandatory.
The transfer window compares payload rates in separate size bands for
uploads and downloads. This helps avoid mistaking small objects for a drop
in throughput. Errors and repeated slow transfers still reduce concurrency.
After at least four healthy large-upload observations, the wait for a
readback slot can shrink from two seconds to the measured transfer time
for 4 MiB, with a 200 ms floor. After backoff, the conservative delay applies.
The configured concurrency limit never increases.

See the [local S3 comparison and reproduction steps](s3-throughput.md).

For direct S3 backups, a previously reused manifest page can make a
read-first check worthwhile. The full stored page must authenticate and
match exactly. Missing pages still go through conditional creation and
readback. Mirrored and retention-locked stores retain their write policy.

### Detecting unusual changes

Sovrel compares each run with an authenticated local baseline. Above
524,288 records it can index the previous 6 MiB pages directly and reuse
their memory as it consumes them. Large deletions or a different traversal
order can keep old and new pages in memory together. Memory and cache
storage still grow with file count.

The writer checks every old page before reusing it. Sparse edits use
authenticated patches. Dense edits replace pages. The update commits
atomically and binds pages to their job, generation and position.
Omissions leave the baseline unchanged. Missing or unreadable pages
pause cleanup pending review. See [unusual changes](cli.md#unusual-changes).

## Restoring a large tree

Use [a selective restore](cli.md#browse-and-restore-a-folder) to recover
a few paths. Sovrel still authenticates the manifest and checks all names,
parents and hard-link targets. It retains full metadata only for selected
entries and required targets. A hard link can require rereading its target
page. When several locations are recorded for a chunk, Sovrel can try
another authenticated index if the first index has disappeared or no
longer lists that chunk. If the hints are exhausted, the full index scan
is still available. Integrity checks also apply to the alternate copy.

Selecting a large folder reuses the validated path table and fully
selected manifest pages. A small selection releases unrelated metadata
before content downloads. Full restores and automated restore drills
both keep decoded pages without assembling a second array of entries.
The path table and decoded entries still grow with the size of the tree.

With multiple workers and at least 2 GiB of estimated memory available,
Sovrel can decode two manifest pages concurrently. On points with at
least 32 pages and 4 GiB available, up to four workers can decode small
authenticated pages. At most two fetches or large page expansions can
run at a time. A selective restore still validates all names, parents
and link targets before publishing files. It groups interleaved
files by pack to reduce repeated downloads and verifies restored bytes
against the repository. Independent files can finish in any order.

On Linux AMD64 and ARM64, Sovrel can overlap individual file syncs
when at least 512 regular files are pending and at least two workers
are available.
Groups hold 32 to 256 files, up to 16 MiB total and at most 32 directory
runs. Each file must fit within 512 KiB and at most one chunk. A few
medium files can now share the same group as their smaller neighbors.
Sovrel holds a handle for each parent directory and checks its identity
again after syncing, before publishing any file in the group. At most
two groups are active. Each group waits for every sync result
before publishing any file. A short submission uses ordinary syncs for
the remaining files. A failed sync stops the restore and leaves the
restore marker in place. The next pack can be fetched while the current
group is written. This shares the download limit and the verified cache.

On Linux x64 and ARM64, a restore can also publish whole
directories on Btrfs, ext4, XFS and OverlayFS. This requires support for
no-replace renames and private parent directories. The planner looks for
at least two selected directories with 128 to 16,384 regular files each,
up to 16 MiB per directory, without subdirectories or hard links.
A directory can span up to four packs, including two original packs
and two incremental packs. A writer that needs all four cache slots
gets exclusive access while publishing that directory. Normally two
writers and read-ahead can run concurrently. With at least 65,536 files
in eligible directories, four workers, four available CPUs, a 512 MiB memory budget
and a descriptor limit of at least 1,024, four writers can work on
independent directories. Each stages up to 128 files. On Btrfs this
limits the number of files waiting on each sync batch. The exception
is an ordered tree of single-chunk files averaging 512 bytes or less.
On Btrfs these tiny files use two writers per directory, two directories
at a time and up to 256 files per sync submission. Each file still
requires its own successful sync. The directory is published only after all writers finish. At most
512 staged file descriptors are open across all writers. During resume,
only untouched directories qualify for grouping. Directories with more
than four packs use the ordinary restore path. If the planned order
would revisit an evicted pack, Sovrel falls back to grouping files
by pack.

When many small files are restored to Btrfs, per-transaction metadata
reservations can accumulate across commands. On Linux x64 and ARM64
Sovrel checks for this on ordered single-chunk trees of at least 65,536
files averaging more than 512 bytes. It reads only the destination
subvolume's `rsv_meta_pertrans` counter in sysfs. The counter describes
quota reservations, so it can exceed the size of the restored data.

On this path, if two batches take at least 100 ms each within one second,
the four-writer path limits batches to 64 files and the last two writers
share a lane for 500 ms. This state belongs to one restore. Normal capacity
returns when the pressure clears.

Sovrel can request an asynchronous Btrfs transaction commit when this
counter reaches 16 GiB and a fraction of filesystem capacity. During a
restore the threshold is one third of capacity. Sovrel checks at most
once per 131,072 published files with at least 65,536 left. The CLI
and desktop check again after a successful restore closes the repository
and local records. This last check uses one quarter of capacity to leave
room for subsequent writes. The request affects the whole Btrfs
filesystem. It changes no settings and other writers can still wait for
a transaction. Missing kernel support, inaccessible counters and denied
requests leave scheduling to the kernel. Every mandatory sync and
publication check still runs and failures still stop the restore.

A file outside these directories can share a pack with the directory
writers. For a single-chunk file, the writers retain a copy of just
the requested chunk after verifying the whole pack and its index. The
ordinary file writer can then use it even if the original pack has
left the four-pack cache. This is limited to 2,048 distinct chunks
and 4 MiB of payload per restore. Repeated content counts once.
If either limit is exceeded or a shared file needs multiple chunks,
the original pack grouping handles the complete selection. This
temporary data is never written to the repository or kept for a
subsequent attempt. Resume continues to verify existing output.

After a verified pack read takes at least 40 ms, two writers waiting
on the same pack can benefit from fetching another selected pack up to two
directories ahead. Only one such request can be active. It uses the same
download slots, pack authentication and four-pack cache. Faster reads turn
off this extra work again. Files outside the selection cannot trigger
a speculative request. If a pack cannot be read, concurrent writers
share the error until this folder group stops. The next restore
attempt can fetch the pack again.

Each writer builds one private sibling directory at a time. Once all
content and metadata writes are complete, the directory sync can run
concurrently with the final batch of file syncs. Both must succeed and
each file must close successfully. The writer checks the parent,
membership and file identities again before renaming the directory
without replacing existing data. The file counter advances at that point.
At most two writers run, each with up to 256 data files open at once.

After an interruption, leave the restore marker and hidden staging
directories in place. Retry the same restore with beta 11 or a compatible
newer version. Sovrel checks each staged file against the snapshot
before reusing it through normal partial-file recovery. Unknown entries,
changed data or conflicting destinations stop the restore. The space
check can count pending files again, so allow up to 32 MiB extra for
the two directories, plus filesystem overhead. This changes local
staging only. The repository and older restore points remain unchanged.

On a compatible Linux volume, grouped files up to 64 KiB without prior
partial copies can be written to unnamed inodes. The writer is closed and the
inode identity checked before a file is linked at its final name without
replacement. An interruption discards any unpublished anonymous files.
Rerun the same restore in the same directory. Sovrel checks completed
files and reads missing files from the repository. On resume, Sovrel
checks both authenticated staging names under the open parent directory.
If either is present or a lookup is inconclusive, the file goes through
the named resume checks. Larger files use named staging. If the kernel or
filesystem operations are unavailable, Sovrel also uses named staging.

Memory-backed destinations, limited descriptor budgets and systems
without the required kernel support use individual syncs. On this path,
up to 16 local file operations can overlap for fresh restores of many
small files. The worker limit still caps downloads and content writes.
Individual syncs on resumed and single-worker restores use the configured
limit. See [measurements on disk and S3](snaper-benchmark.md#beta-8-results).

Each file is synced and closed before publication. For named staging,
Linux uses an atomic no-replace rename where supported and can fall back
to a hard link. Existing files are preserved. Links and final directory
metadata wait for file workers to finish.

## Verifying large histories

The verifier checks committed manifests in pages. It validates file sizes,
references, names and parent relationships, including those outside the
daily restore sample. For a large index it processes one namespace at a
time. It counts eligible files per page and can authenticate a page again
to recover the daily sample. The existing page readers check chunk
sizes against the immutable catalog after authenticating and decoding
each page. Name and parent checks run in manifest order. Full verification
still reads every data pack.

The reader recognizes sorted compact indexes with lowercase hexadecimal
chunk IDs and positive decimal sizes. It checks each size, the entry count
and the combined size. Other encodings use the existing JSON decoder
and validation from the beginning of the index. The repository format
is unchanged.

Memory use grows with unique chunk IDs and paths. These changes do not
give a fixed memory bound for a complete repository. The opt-in test below
constructs three committed snapshots sharing the same authenticated pages,
verifies every pack and checks the restore sample. Keep the fixture small
on shared machines. A run with ten million entries needs several GiB of
free disk space and memory.

```sh
SOVREL_VERIFY_ENTRIES=33000 go test -count=1 -run '^TestVerifyVolume$' ./internal/maint
SOVREL_HISTORY_SCALE=1 go test -count=1 -run '^TestRetentionHistoryScale$' ./internal/maint
```

## Profiling a backup

Use `sovrel --debug backup --all` on a test profile. The final timing
summary separates opening and reconciling the cache, processing sources
and finishing outstanding work. Chunk lookup timings cover batched
queries for small files. Registration includes any checkpoint triggered
by that operation. These counters overlap the main phases. Adding them
would overestimate elapsed time. The summary contains only counts and
durations. Other debug lines may contain paths, so keep logs private.

The [0.6.0 qualification report](benchmarks/engine-060-r2.md) describes
the measurements and their limitations. On Linux, create a private empty
scratch directory for each run of `tests/benchmark-million.py`. Choose
`--change-percent 1`, `10` or `100` for the final pass after an unchanged
backup. Add `--full-verify` to check the repository and `--full-restore`
to compare every restored file. Reserve `--diagnostics` for separate
profiling runs. The benchmark reports CPU seconds, peak RSS in KiB,
block I/O counters, major faults and voluntary context switches per
command. Block counters depend on the filesystem and OS cache.

## Reproducing the benchmark

See [beta 2 measurements](engine-050-beta2.md), [beta 1 results](engine-050-results.md)
and [the isolated S3 comparison](snaper-benchmark.md).

Keep the hardware, Go toolchain, worker settings and
`internal/engine/small_bench_test.go` identical across revisions.
Run this command in each checkout independently.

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

Optional scale tests exercise a million synthetic manifest entries,
1,048,576 generated names and a 1,064,993,784-byte local baseline. The
baseline uses repeated input buffers and requires at least 3 GiB of
temporary disk space. These tests exercise formats and limits independently
of file enumeration.

```sh
SOVREL_MILLION=1 go test -count=1 -run '^Test(StreamCommittedDirectory|MillionDirectoryNames)$' ./internal/engine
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
