# S3 backup performance on a distant link

These preliminary measurements cover the S3 changes alone. See the
[0.6.0 engine report](benchmarks/engine-060.md) for the combined build.

## Results on an isolated S3 server

Figures are median elapsed seconds per backup with four workers. A negative
change means less time. Each pair uses both builds on the same workload.

| File tree | Delay added | HTTP body limit | Pairs | First backup v0.5.1 → candidate | Change | Unchanged v0.5.1 → candidate |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 40,960 × 1,300 B | 420 ms | None | 3 | 16.377 → 12.860 | −21.5% | 8.541 → 8.118 |
| 40,960 × 512 B, repeated in threes | 420 ms | None | 2 | 16.133 → 11.674 | −27.6% | 8.477 → 8.062 |
| 96 × 1 MiB | 420 ms | None | 3 | 11.798 → 11.822 | +0.2% | 6.688 → 6.684 |
| 40,960 × 1,300 B | 0 ms | None | 3 | 1.127 → 1.175 | +4.3% | 0.386 → 0.320 |
| 40,960 × 1,300 B, adaptive | 420 ms | None | 1 | 19.226 → 15.491 | −19.4% | 8.483 → 8.475 |
| 40,960 × 1,300 B | 420 ms | 50 Mbit/s | 2 | 27.367 → 26.794 | −2.1% | 8.925 → 8.459 |
| 40,960 × 1,300 B | 0 ms | 50 Mbit/s | 2 | 16.462 → 16.480 | +0.1% | 0.707 → 0.734 |

The first run with 1,300-byte files at 420 ms reduced requests from 71 to 55
and pack writes from 11 to 7. Peak simultaneous pack requests
rose from three to four. The unchanged run needed two extra requests
(26 versus 24) when more pages started concurrently before the first
confirmed match. No new content was sent. The repeated-content workload
reduced pack writes from six to three. The larger files already filled
their packs, with 63 requests and 12 packs in both builds.

The short local run took 48 ms longer on the first pass. The small
sample sizes do not establish a general slowdown or speedup on fast links.
The adaptive result is exploratory. For three pairs the order was AB,
BA, AB, for two pairs AB, BA, with A denoting v0.5.1.

## Measurement method

The [raw results](benchmarks/s3-latency.jsonl) compare the CLI built
from v0.5.1 (`67d765a`, labelled `baseline`) with the local changes
(`final`) using Go 1.27.5 on macOS arm64. Each sample starts with a new
repository, a fresh cache and deterministic file contents. The same
binary backs up the unchanged tree a second time. Timings cover the
entire backup command, including remote readback. Setup, generation of
the source tree, subsequent full verification and restore are outside
the timed interval.

A local HTTP proxy adds either zero or 420 ms before forwarding each
request to RustFS, including metadata calls. The optional rate limit
shares one HTTP body budget among all workers in each direction during
the backup. This models application-level delays and throughput.
It does not reproduce TCP packet loss, TLS overhead, real VPN routing,
S3 provider throttling, production disk contention or the variety in a
live file tree. A gain in this experiment cannot predict the completion
time of a specific production backup.

`requests` counts all requests to the proxy during a backup. `packs`
counts data pack PUTs, and `peak` counts simultaneous data pack PUTs
and GETs. `uploaded` counts content bytes. `verified` includes metadata.
On the unchanged run the CLI must upload zero new content. The other
binary must successfully verify both snapshots, restore a selected file
from the first one, and match its SHA-256 digest.

An additional cross-version check omitted selective restore. The candidate
created both points for 40,960 unique files with 420 ms delay. The v0.5.1
CLI ran full verification and restored the entire first tree. All 40,960
file digests matched. Verification and restore used the local endpoint with
the delay turned off. This is a compatibility check, not a restore speed
comparison.

## Correctness checks

The macOS arm64 test run included all Go packages, `go vet ./...`, and
the race detector on `internal/app`, `internal/engine` and
`internal/store`. Focused tests ran eight times. The local RustFS
integration covered a disconnected upload, full verification, rejection
of corrupted content, recovery and an Object Lock bucket. A separate
HTTP fixture returned success without the requested retention, which
Sovrel rejected. Engine tests held back the first index, allowed a later
pack to finish and checked that a corrupted index or cancellation could
not publish the dependent page. CLI binaries were cross-compiled for
Linux and Windows on amd64 and arm64. Those binaries were not used for
the timings.

## How to reproduce

Use an isolated RustFS instance with a fresh bucket called `sovreltest`
on the loopback interface. The harness is opt-in. It uses only fixture
credentials, generates a random repository prefix for every run and
removes the objects under that prefix after verification. Never use a
production bucket for this benchmark.

Run these commands from the repository root on a disposable machine with
Go, Docker and a curl build with AWS SigV4 support. Use a free
local port and the same Go toolchain for both binaries.

```bash
set -eu
scratch=$(mktemp -d)
mkdir "$scratch/base"
git archive v0.5.1 | tar -xf - -C "$scratch/base"
(cd "$scratch/base" && go build -mod=readonly -o "$scratch/baseline" ./cmd/sovrel)
go build -mod=readonly -o "$scratch/final" ./cmd/sovrel
go test -c -o "$scratch/bench" ./tests/s3bench
export SOVREL_TEST_S3_ENDPOINT=http://127.0.0.1:19852
fixture=$(docker run --rm -d -p 127.0.0.1:19852:9000 \
  -e RUSTFS_ACCESS_KEY=sovrelfixture -e RUSTFS_SECRET_KEY=disposableFixture001 \
  -e RUSTFS_VOLUMES=/data \
  rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c)
trap 'docker stop "$fixture"' EXIT
curl --retry-all-errors --retry 8 --retry-connrefused --retry-delay 2 \
  --aws-sigv4 aws:amz:us-east-1:s3 -u sovrelfixture:disposableFixture001 \
  -fsS -X PUT "$SOVREL_TEST_S3_ENDPOINT/sovreltest"
for build in baseline final final baseline baseline final; do
  reader=final
  if [ "$build" = final ]; then reader=baseline; fi
  SOVREL_BENCH_CLI="$scratch/$build" SOVREL_BENCH_READER="$scratch/$reader" \
    SOVREL_BENCH_SHAPE=small SOVREL_BENCH_DELAY=420ms SOVREL_BENCH_SELECTIVE=1 \
    "$scratch/bench" -test.v -test.timeout=15m
done
```

Set `SOVREL_BENCH_DELAY=0ms` to remove the added latency. The proxy stays
in the path for both measurements. Use `SOVREL_BENCH_SHAPE=bulk` for 96
files of 1 MiB or `sparse` for 40,960 files of 512 bytes with repeated
content in groups of three. Set `SOVREL_BENCH_ADAPTIVE=1` for an adaptive
window with four workers as its ceiling. Omit `SOVREL_BENCH_SELECTIVE`
to restore the entire first snapshot and compare all files by SHA-256.

Set `SOVREL_BENCH_MBIT=50` for a 50 Mbit/s HTTP body limit in each
direction. To model asymmetric links, override either direction with
`SOVREL_BENCH_UP_MBIT=10` and `SOVREL_BENCH_DOWN_MBIT=200`. Leave
all three unset to run without an artificial rate limit.

The current harness applies the same latency and bandwidth limit to backup,
full verification and restore. It reports elapsed time and request counts
for each operation separately. LIST, GET, PUT and HEAD are reported
separately. The total also counts other requests such as DELETE.
Verification and restore are timed on the
reader selected by `SOVREL_BENCH_READER` when set. Historical runs before
this change only imposed the link profile during backup.

### Compare readers on the same restore point

For a paired comparison, set `SOVREL_BENCH_COMPARE_READER` to the absolute
path of a second trusted CLI. The same fixture runs eight verify and restore
pairs in ABBA BAAB order. Reader A defaults to the writer unless
`SOVREL_BENCH_READER` is set. Reader B is the comparison binary. Provide
space for eight restored copies and keep the endpoint disposable. Each
restore uses a new directory and an independent content check. The client
cache and local object store stay warm between trials.

With a download limit, the Downlink log records the payload bytes, number
of paced reads and the sum of wake-up delays after their target times.
These delays include host scheduling effects and may overlap across
requests. Do not subtract them from elapsed time. Compare readers within
a single series and keep both the original and the paired results.
See [beta 11 measurements](benchmarks/engine-080-r11.md).
