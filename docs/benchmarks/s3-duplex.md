# Large S3 uploads and time remaining

## First backup of 96 MiB

The comparison uses Sovrel v0.7.0 and the local scheduling changes on
macOS arm64 with Go 1.27.5. Times in seconds cover the entire backup
command including encryption, upload, readback and publication. Transfer
limits are shared by all requests in each direction. The last column
compares mean times. Negative numbers mean a shorter backup.

| Workload, added delay, up/down | v0.7.0 runs | Candidate runs | Mean seconds | Change |
| --- | ---: | ---: | ---: | ---: |
| 1 × 96 MiB, 40 ms, 40/40 Mbit/s | 35.315 / 35.990 | 27.063 / 27.549 | 35.65 → 27.31 | -23.4% |
| 96 × 1 MiB, 200 ms, 80/80 Mbit/s | 25.707 / 24.580 | 20.924 / 21.970 | 25.14 → 21.45 | -14.7% |
| 1 × 96 MiB, 40 ms, 40/160 Mbit/s | 23.142 | 22.217 | 23.14 → 22.22 | -4.0% |
| 96 × 1 MiB, local, uncapped | 1.182 / 0.882 | 1.168 / 0.896 | 1.03 → 1.03 | +0.0% |
| 96 × 1 MiB, 420 ms, uncapped | 11.642 / 11.791 | 12.086 / 11.823 | 11.72 → 11.95 | +2.0% |

The biggest improvement came when the two directions had similar limits.
With 40 Mbit/s each way, effective payload throughput including verification
rose from 2.69 to 3.52 MiB/s. The uncapped 420 ms runs took an additional
0.24 s on average. These small samples on a shared test host are indicative.
The proxy models latency and capacity. It cannot predict performance on a
particular VPN route or account for packet loss, TLS or provider throttling.

## Reproduction and compatibility

Use the [loopback RustFS setup](../s3-throughput.md#how-to-reproduce)
with the v0.7.0 source and the patched CLI. Build the test harness from the
patched tree. Set `SOVREL_BENCH_SHAPE=large` for one 96 MiB file or `bulk`
for 96 files of 1 MiB. Use `SOVREL_BENCH_DELAY`, `SOVREL_BENCH_UP_MBIT`
and `SOVREL_BENCH_DOWN_MBIT` from the table. Leave rate variables unset for
uncapped measurements. Run each writer with the opposite reader via
`SOVREL_BENCH_READER` and leave `SOVREL_BENCH_SELECTIVE` unset.

Each cold run used four workers, issued 63 requests and wrote 12 packs.
Each repeat backup uploaded zero content bytes. The other version ran
full verification and restored the first point. SHA-256 digests of all
restored files matched the sources. A separate integration test interrupted
a pack PUT and exercised recovery against the disposable server.

## ETA regression

The synthetic replay used 44,615,332 completed files out of an estimated
44,627,434. A 1 GiB file advanced at 4 MiB/s, with 440 MiB settled
at 110 seconds. Pending chunks fell from 54 to 50. The old calculation
mistook changes in the queue for file completions and reported 92h49m.
The current file had 584 MiB remaining, or 146 seconds at the measured rate.
The CLI now labels this as an estimate for that file. No job duration is
sent on the basis of that file alone. When the total byte inventory is
available, the job estimate includes outstanding verification work.

Run `go test ./internal/app -run 'TestLargeFile|TestS3Stagger'` for
clock-controlled regression tests and `go test ./internal/engine -run
TestLiveLargeFileBounds` to check the engine's live counters.
