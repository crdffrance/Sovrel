# Sovrel 0.8.0-beta.1 • local acceptance notes

These are disposable workloads. The baseline uses the v0.7.1 source tree at 335942f. The [local samples](engine-080.csv) distinguish binaries by SHA-256, including early development builds that still print 0.7.1. The Linux tests used ARM64 containers with four CPUs, 5,400 MiB of RAM and no network. The Mac tests ran locally. No production endpoint, live VPN, real customer repository or Snaper binary was used.

## A million files, then an interrupted restore

The initial engineering build wrote one million 32-byte files grouped into directories of 1,024 entries. The initial backup took 14.20 s. On three alternating unchanged passes per build, v0.7.1 averaged 3.06 s and the candidate 2.81 s. Each pass reused 32,000,000 bytes without reading file contents or uploading content. These small, cached files are a metadata workload.

After 10,000 files changed, the candidate read 320,000 source bytes in 4.67 s. It verified the repository in 3.30 s. We stopped the v0.7.1 restore after 1,024 published files, then resumed with the candidate using the same offline identity and destination. The resumed command took 84.05 s. A separate byte comparison matched **1,000,000 of 1,000,000 files**. This measures a resume, not a cold restore.

The release candidate subsequently passed the namespace test with 1,048,576 entries and verification with three snapshots of a million entries on Linux and macOS. The full million-file interruption exercise used the earlier build. A local repository removed before a scheduled job and returned after failure triggered a successful retry on both systems in about 10 seconds, with no initialization while absent.

## Repeated local comparisons

The two retained 100,000-file runs each used 2 KiB files, a 1% edit and four workers. Each run alternated both readers against the same encrypted repository. The second run reversed the order and used a new repository. All eight complete restores matched. The medians below use only the kept-forward and kept-reverse rows.

| Operation | v0.7.1 | Beta |
| --- | ---: | ---: |
| Unchanged backup, six observations each | 0.341 s | 0.327 s |
| Full verification, four observations each | 0.561 s | 0.557 s |
| Full restore, four observations each | 4.005 s | 4.541 s |

Full restore times ranged from 3.46 to 6.04 seconds on v0.7.1 and from 3.37 to 5.91 seconds on the beta. The two middle runs were slower in both orders. The observed 13.4% longer median warrants another test on dedicated storage. Earlier exploratory rows are retained separately as paired, paired-reverse and paired-final. We dropped a Unix publication-loop change and kept all file synchronization, namespace and link checks. Selection now reuses manifest order and still sorts unordered archives.

On macOS, two earlier tests per executable on 6,400 files of 2 KiB each gave mean initial times of 0.408 s and 0.323 s, and full restores of 14.92 s and 15.38 s respectively. Verification was 58 ms and 68 ms. These short trials do not establish a general speedup.

## Same-point reader check

The balanced rows use an additional 32,000-file repository with four observations per reader. Each build restored the same selections. All 24 byte comparisons passed. Median time to recover one file fell from 49.8 ms to 44.8 ms. A directory of 1,024 files took 117.4 ms and 122.2 ms respectively. Full verification took 180.7 ms and 170.8 ms. A full restore took 1.037 s and 1.166 s, a 12.5% increase. This second full-restore result reinforces the need to investigate the slower median before release.

## Local S3 simulation

The [eight runs](engine-080-s3.csv) used RustFS behind a latency and throughput proxy, a single 96 MiB incompressible file, four workers and 90 ms of added delay. Each profile alternated writers in ABBA order. The opposite build verified and restored each repository, including SHA-256 comparison of the output. The S3 measurements used the early engine build before the additional first-pack checkpoint. Each first backup made 63 requests for 12 packs and their metadata. Each unchanged run sent zero content bytes.

| Upload / download ceiling | Stage | v0.7.1 mean | Candidate mean |
| --- | --- | ---: | ---: |
| 60 / 160 Mbit/s | Initial | 16.874 s | 16.182 s |
| 60 / 160 Mbit/s | Unchanged | 1.641 s | 1.668 s |
| 60 / 160 Mbit/s | Verify | 7.040 s | 7.372 s |
| 60 / 160 Mbit/s | Restore | 6.432 s | 6.522 s |
| 60 / 60 Mbit/s | Initial | 18.528 s | 18.630 s |
| 60 / 60 Mbit/s | Unchanged | 1.646 s | 1.708 s |
| 60 / 60 Mbit/s | Verify | 15.543 s | 15.447 s |
| 60 / 60 Mbit/s | Restore | 14.854 s | 14.816 s |

The asymmetric initial transfer was 4.1% faster. On the symmetric profile the elapsed time was 0.6% longer. The proxy simulates body rate limits and latency. It does not reproduce the VPN, packet loss or provider throttling.

## Repeat the checks

Use a new empty, private scratch directory for each run. Keep both executables outside it. The benchmark writes complete copies and retains its scratch files. The interruption flag stops only its disposable, offline restore child.

```sh
python3 tests/benchmark-million.py "$scratch" "$candidate" --workers 4 --files 1000000 --size 32 --width 1024 --compare "$previous" --full-verify --full-restore --interrupt-restore --interrupt-with "$previous"
python3 tests/benchmark-million.py "$second_scratch" "$candidate" --workers 4 --files 32000 --size 2048 --width 1024 --compare "$previous" --full-verify --full-restore --restore-compare "$previous" --balanced-readers
SOVREL_LARGE_TEST=1 SOVREL_VERIFY_ENTRIES=1000000 SOVREL_SELECTIVE_SCALE=1 go test -count=1 ./internal/engine ./internal/maint
go test -count=1 -run 'Test(DaemonRetries|Retry|TransferMetrics|IdleState)' ./internal/app
```

The balanced reader sequence is ABBA followed by BAAB. One reader restores a single file, a directory and the complete point per round. Each round includes full verification. The content comparisons run outside the timed commands. Restoring old and new points was also exercised in both directions with AES-256-GCM, XChaCha20-Poly1305 and encryption off. No repository format change is required.
