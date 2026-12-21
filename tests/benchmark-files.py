#!/usr/bin/env python3
"""Run the opt-in synthetic file benchmark against sovrel's local object backend.

    go build -o /tmp/sovrel ./cmd/sovrel
    mkdir /tmp/sovrel-bench
    python3 tests/benchmark-files.py --binary /tmp/sovrel /tmp/sovrel-bench

The supplied directory must be empty. Data, logs and results.json remain there.
Compatible with Linux and macOS with Python 3.8+.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time


def content(i, changed):
    version = "modified" if changed else "initial"
    return (f"{i:06d} {version} local synthetic fixture\n" * 4).encode()


def filename(i):
    return Path(f"group-{i // 1000:03d}", f"file-{i:06d}")


def run_command(binary, config, work, name, args):
    out_path = work / (name + ".stdout")
    err_path = work / (name + ".stderr")
    start = time.monotonic()
    with out_path.open("wb") as out, err_path.open("wb") as err:
        with subprocess.Popen([str(binary), "--config", str(config), *args],
                              stdout=out, stderr=err) as proc:
            _, status, usage = os.wait4(proc.pid, 0)
            proc.returncode = (os.WEXITSTATUS(status) if os.WIFEXITED(status)
                               else -os.WTERMSIG(status))
            if proc.returncode:
                raise RuntimeError(f"{name} exited with {proc.returncode}; see {err_path}")
    rss_bytes = usage.ru_maxrss if sys.platform == "darwin" else usage.ru_maxrss * 1024
    return (out_path.read_text(), round(time.monotonic() - start, 3), rss_bytes,
            round(usage.ru_utime + usage.ru_stime, 3))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("directory", type=Path, help="existing empty scratch directory")
    parser.add_argument("--binary", required=True, type=Path, help="sovrel executable to test")
    parser.add_argument("--previous", type=Path, help="create the first point with this older CLI, then verify both versions")
    parser.add_argument("--files", type=int, default=100_000, help="multiple of 100; default 100000")
    parser.add_argument("--full-restore", action="store_true", help="restore and check every file at each point")
    parser.add_argument("--ci", action="store_true", help="enforce the 3200-file smoke-test budgets")
    args = parser.parse_args()
    if args.ci and (args.files != 3200 or not args.full_restore):
        parser.error("--ci requires --files 3200 --full-restore")
    base = args.directory
    binary = args.binary.resolve(strict=True)
    previous = args.previous.resolve(strict=True) if args.previous else binary
    if base.is_symlink() or not base.is_dir() or any(base.iterdir()):
        parser.error("scratch directory must be an existing, empty, non-symlink directory")
    if args.files < 100 or args.files % 100:
        parser.error("file count must be a positive multiple of 100")
    work = Path(tempfile.mkdtemp(prefix="sovrel-bench-", dir=base.resolve()))
    print(f"Fixture and results: {work}", flush=True)
    source = work / "source"
    source.mkdir()
    for i in range(args.files):
        p = source / filename(i)
        if i % 1000 == 0:
            p.parent.mkdir()
        p.write_bytes(content(i, False))

    keys = work / "keys"
    keys.mkdir(mode=0o700)
    master = keys / "master"
    with master.open("xb") as file:
        os.fchmod(file.fileno(), 0o600)
        file.write(os.urandom(32))
    objects = work / "objects"
    public = keys / "public"
    config = work / "config.yaml"
    config.write_text(json.dumps({
        "host": "synthetic-bench", "repository": {"local_path": str(objects)},
        "cache_dir": str(work / "cache"), "local_vault": str(keys / "binding"),
        "secret_file": str(master), "recovery_public_key": str(public),
        "backups": [{"name": "bench", "retention_days": 30,
                     "roots": [{"name": "files", "path": str(source)}]}],
    }))
    def run(label, *cmd):
        cli = previous if label in ("keygen", "init", "cold") else binary
        return run_command(cli, config, work, label, cmd)

    run("keygen", "keygen", "--private", str(keys / "private"), "--public", str(public))
    run("init", "init")
    results = []
    previous_packed = 0
    for stage in ("cold", "warm", "changed-1pct"):
        if stage == "changed-1pct":
            for i in range(0, args.files, 100):
                (source / filename(i)).write_bytes(content(i, True))
        stdout, seconds, rss_bytes, cpu_seconds = run(stage, "backup", "bench")
        record = next(json.loads(line) for line in stdout.splitlines() if line.startswith("{"))
        stats = record["Stats"]
        packed = sum(p.stat().st_size for p in (objects / "packs").iterdir() if p.is_file())
        delta = packed - previous_packed
        previous_packed = packed
        if stats["files"] != args.files or delta != stats["uploaded_content_bytes"]:
            raise RuntimeError(f"{stage}: file count or physical pack bytes disagree with {stats}")
        if stage == "warm" and (delta or stats["read_bytes"]):
            raise RuntimeError(f"unchanged pass read or uploaded content: {stats}")
        if stage == "changed-1pct":
            expected = sum(len(content(i, True)) for i in range(0, args.files, 100))
            if stats["read_bytes"] != expected or stats["new_bytes"] != expected:
                raise RuntimeError(f"changed pass must read exactly the modified 1%: {stats}")
        result = dict(stage=stage, files=args.files, seconds=seconds, max_rss_bytes=rss_bytes,
                      cpu_seconds=cpu_seconds, physical_new_pack_bytes=delta, snapshot=record["Snapshot"], stats=stats)
        results.append(result)
        print(json.dumps(result), flush=True)

    _, verify_seconds, verify_rss, verify_cpu = run("verify", "verify", "--full")
    for result in results:
        stage = result["stage"]
        rel = filename(0)
        dest = work / ("restore-" + stage)
        selection = [] if args.full_restore else ["--path", "files/" + rel.as_posix()]
        _, duration, rss, cpu = run("restore-" + stage, "restore", result["snapshot"],
                                    *selection, "--to", str(dest))
        result.update(restore_seconds=duration, restore_cpu_seconds=cpu,
                      restore_max_rss_bytes=rss, restored_files=args.files if args.full_restore else 1,
                      verify_all_seconds=verify_seconds, verify_all_cpu_seconds=verify_cpu,
                      verify_all_max_rss_bytes=verify_rss)
        if args.full_restore:
            for i in range(args.files):
                expected = content(i, stage == "changed-1pct" and i % 100 == 0)
                if (dest / "files" / filename(i)).read_bytes() != expected:
                    raise RuntimeError(f"{stage} restored incorrect bytes for {filename(i)}")
            if sum(p.is_file() for p in dest.rglob("*")) != args.files:
                raise RuntimeError(f"{stage} restored unexpected files")
        data = (dest / "files" / rel).read_bytes()
        if data != content(0, stage == "changed-1pct"):
            raise RuntimeError(f"{stage}: restored sample differs from expected bytes")
        result["restored_sample_sha256"] = hashlib.sha256(data).hexdigest()
    if args.previous:
        # Downgrade safety is tested against the same objects and local cache.
        # Neither CLI should have to rewrite the restore point.
        run_command(previous, config, work, "verify-previous", ["verify", "--full"])
        for row in results:
            dest = work / ("previous-" + row["stage"])
            run_command(previous, config, work, dest.name,
                        ["restore", row["snapshot"], "--path", "files/" + filename(0).as_posix(), "--to", str(dest)])
            if (dest / "files" / filename(0)).read_bytes() != content(0, row["stage"] == "changed-1pct"):
                raise RuntimeError("previous CLI returned incorrect content")
        print("Previous CLI verified the repository and restored a sample from every point.")
    (work / "results.json").write_text(json.dumps(results, indent=2) + "\n")
    for row in results:
        print(f"{row['stage']} backup {row['seconds']}s, restore {row['restore_seconds']}s, "
              f"CPU {row['cpu_seconds']}s / {row['restore_cpu_seconds']}s")
        if args.ci and (max(row["seconds"], row["restore_seconds"], verify_seconds) > 90 or
                        max(row["max_rss_bytes"], row["restore_max_rss_bytes"], verify_rss) > 1024**3):
            raise RuntimeError("3200-file benchmark exceeded 90 s or 1 GiB per operation")
    print("Verification and restore checks passed for all three snapshots.")


if __name__ == "__main__":
    main()
