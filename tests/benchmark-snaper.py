#!/usr/bin/env python3
"""Compare Linux CLIs with synthetic files and one isolated RustFS per trial.

See docs/snaper-benchmark.md. No host configuration or S3 credentials needed.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import secrets
import subprocess
import sys
import tempfile
import time

# These images must be preloaded. Docker never pulls images during the test.
SERVER = "rustfs/rustfs@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c"
CLIENT = "mcr.microsoft.com/playwright/python@sha256:678457c4c323b981d8b4befc57b95366bb1bb6aa30057b1269f6b171e8d9975a"
ENDPOINT = "http://127.0.0.1:9000"
BUCKET = "sovrelfixture"
CLI = "/usr/local/bin/bench-cli"
ACCESS = "snaperfixture"
SECRET = "disposableFixture001"
STAGES = ("initial", "unchanged", "changed-1pct", "retouched")


class Tree:
    def __init__(self, mixed, loose, tiny):
        self.mixed, self.loose, self.tiny = mixed, loose, tiny
        self.width = 4032 if tiny else 512

    def payload(self, i, modified):
        if self.tiny:
            return hashlib.sha256(f"{i}/{int(modified)}".encode()).digest()
        size = 96 << 10 if self.mixed and i % 16 == 7 else 2048
        return hashlib.shake_256(f"fixture-{i}-{int(modified)}".encode()).digest(size)

    def relative(self, i):
        if self.loose and i % self.width == 500:
            return Path(f"group-{i // self.width:04d}~note.bin")
        return Path(f"group-{i // self.width:04d}", f"file-{i:08d}.bin")


def run(argv):
    """Time one child including the CLI startup, but exclude fixture setup and checks."""
    with tempfile.TemporaryFile() as logs:
        start = time.monotonic()
        with subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=logs, stderr=logs) as child:
            _, status, usage = os.wait4(child.pid, 0)
            child.returncode = os.waitstatus_to_exitcode(status)
            elapsed = time.monotonic() - start
        logs.seek(0)
        text = logs.read().decode(errors="replace")
        if child.returncode:
            raise RuntimeError(f"{argv[:2]} failed ({child.returncode}): {text[-1200:]}")
    return text, {"seconds": round(elapsed, 6), "cpu_seconds": round(usage.ru_utime + usage.ru_stime, 6),
                  "peak_rss_kib": usage.ru_maxrss}


def configure(root, snaper, workers):
    source = root / "files"
    source.mkdir()
    secret = root / "key"
    if snaper:
        secret.write_text(secrets.token_hex(16))
        config = root / ".config/snaper/config.yaml"
        config.parent.mkdir(parents=True)
        config.write_text(f"""general:
  log_level: info
  index_cache_dir: {config.parent}/index_cache
  tmp_file_location: {root}
  tmp_file_threshold: 10485760
  block_file_threshold: 4194304
  encryption_key_file: {secret}
  enable_compression: true
  enable_md5_checksum: false
  concurrent_workers: {workers}
  manage_crontabs: false
s3:
  bucket: {BUCKET}
  access_key: {ACCESS}
  secret_key: {SECRET}
  endpoint: {ENDPOINT}
  region: us-east-1
  disable_ssl: true
  storage_class: STANDARD
  max_retries: 10
  max_requests_per_second: 100
  multipart_partsize: 5GB
  multipart_concurrency: 5
backups:
  files: []
  databases: []
agent:
  enabled: false
  scheduler:
    enabled: false
""")
        run([CLI, "config", "validate"])
        args = ["--name", "fixture", "--concurrent", str(workers), "--encryption-key-file", str(secret)]
        return ([CLI, "backup", "files", "--path", str(source), *args],
                [CLI, "restore", "files", "--latest", "--yes", *args, "--path"])
    secret.write_bytes(os.urandom(32))
    config = root / "config.yaml"
    public = root / "public"
    config.write_text(json.dumps({
        "host": "synthetic-bench", "repository": {
            "bucket": BUCKET, "endpoint": ENDPOINT, "region": "us-east-1", "prefix": "benchmark",
            "access_key_id": ACCESS, "secret_access_key": SECRET, "path_style": True},
        "cache_dir": str(root / "cache"), "recovery_public_key": str(public),
        "secret_file": str(secret), "local_vault": str(root / "vault"),
        "compression": "auto", "encryption": "aes-256-gcm",
        "backups": [{"name": "fixture", "retention_days": 30,
                     "roots": [{"name": "files", "path": str(source)}]}]}))
    cmd = [CLI, "--config", str(config)]
    run([*cmd, "keygen", "--private", str(root / "private"), "--public", str(public)])
    run([*cmd, "init"])
    return ([*cmd, "backup", "fixture", "--workers", str(workers)],
            [*cmd, "restore", "latest", "--workers", str(workers), "--to"])


def raise_walk_error(error):
    raise error


def verify_tree(root, count, changed, tree):
    if not root.is_dir() or root.is_symlink():
        raise RuntimeError("Missing or unexpected restore root")
    # Keep only directory names and one directory listing at a time.
    expected = {f"group-{i // tree.width:04d}" for i in range(0, count, tree.width)}
    seen = 0
    for parent, directories, files in os.walk(root, onerror=raise_walk_error):
        if Path(parent) == root:
            if set(directories) != expected or any((root / d).is_symlink() for d in directories):
                raise RuntimeError("Unexpected restore directories")
        elif directories:
            raise RuntimeError("Unexpected nested restore directory")
        seen += len(files)
    if seen != count:
        raise RuntimeError("Unexpected restore file count")
    digest = hashlib.sha256()
    for i in range(count):
        target = root / tree.relative(i)
        if target.is_symlink() or not target.is_file():
            raise RuntimeError(f"Missing regular file {i}")
        data = target.read_bytes()
        if data != tree.payload(i, changed and i % 100 == 0):
            raise RuntimeError(f"Incorrect restored bytes for file {i}")
        digest.update(data)
    return digest.hexdigest()


def fixture(product, count, workers, restore_mode, tree):
    if os.getuid() != 65534 or not Path("/.dockerenv").exists() or os.listdir("/sys/class/net") != ["lo"]:
        raise RuntimeError("The fixture must run in a disposable, unprivileged, offline container")
    for _ in range(60):
        health = subprocess.run(["curl", "-qfs", "--max-time", "2", f"{ENDPOINT}/health"],
                                stdout=subprocess.DEVNULL)
        if health.returncode == 0:
            break
        time.sleep(0.5)
    # RustFS health can turn green just before S3 starts accepting PUTs.
    run(["curl", "-qfsS", "--max-time", "20", "--retry", "5", "--aws-sigv4", "aws:amz:us-east-1:s3",
         "-X", "PUT", "-u", ACCESS + ":" + SECRET, ENDPOINT + "/" + BUCKET])
    os.umask(0o077)
    fs = subprocess.check_output(["stat", "-f", "-c", "%T", "/tmp"], text=True).strip()
    root = Path(tempfile.mkdtemp(dir="/tmp"))
    os.environ.update(HOME=str(root), XDG_CONFIG_HOME=str(root / ".config"))
    snaper = product == "snaper"
    version = run([CLI, "--version" if snaper else "version"])[0].strip()
    backup, restore = configure(root, snaper, workers)
    source = root / "files"
    if tree.tiny:
        disk = os.statvfs(root)
        copies = 2 if restore_mode == "changed-only" else 1 + len(STAGES)
        if disk.f_bavail * disk.f_frsize < count * copies * 6000:
            raise RuntimeError("Insufficient space for generated files and restores")
        print(f"{product}: generating {count} files", file=sys.stderr, flush=True)
    for i in range(count):
        file = source / tree.relative(i)
        if i % tree.width == 0:
            file.parent.mkdir()
        file.write_bytes(tree.payload(i, False))
    for stage in STAGES:
        if stage != "initial":
            # Snaper's snapshot labels have one-second resolution.
            time.sleep(1.1)
        if stage == "changed-1pct":
            for i in range(0, count, 100):
                (source / tree.relative(i)).write_bytes(tree.payload(i, True))
        if stage == "retouched":
            for i in range(count):
                os.utime(source / tree.relative(i))
        if tree.tiny:
            print(f"{product}: {stage}", file=sys.stderr, flush=True)
        output, saving = run(backup)
        if not snaper:
            stats = next(json.loads(l)["Stats"] for l in output.splitlines() if l.startswith('{"Job"'))
            saving["stats"] = stats
            if stage == "unchanged" and (stats["read_bytes"] or stats["uploaded_content_bytes"]):
                raise RuntimeError("Sovrel unexpectedly reread or uploaded unchanged content")
        row = {"product": product, "version": version, "stage": stage,
               "files": count, "workers": workers, "platform": platform.machine(), "client_filesystem": fs,
               "backup": saving}
        if tree.tiny:
            row["tiny_tree"] = True
        if tree.loose:
            row["loose_files"] = True
        if tree.mixed:
            row["mixed"] = True
        if restore_mode == "changed-only" and stage != "changed-1pct":
            print(json.dumps(row), flush=True)
            continue
        destination = root / ("restore-" + stage)
        if tree.tiny:
            print(f"{product}: restoring {count} files", file=sys.stderr, flush=True)
        _, restoring = run([*restore, str(destination)])
        if tree.tiny:
            print(f"{product}: checking all restored paths and bytes", file=sys.stderr, flush=True)
        if not snaper:
            if [p.name for p in destination.iterdir()] != ["files"]:
                raise RuntimeError("Unexpected entries outside the restored source")
            destination /= "files"
        digest = verify_tree(destination, count, stage in ("changed-1pct", "retouched"), tree)
        if stage == "changed-1pct":
            selected = root / "selected"
            name = tree.relative(0)
            selection = ["--include", str(name)] if snaper else ["--path", "files/" + str(name)]
            _, selective = run([*restore, str(selected), *selection])
            expected = (selected if snaper else selected / "files") / name
            actual = [p for p in selected.rglob("*") if not p.is_dir() or p.is_symlink()]
            if actual != [expected] or expected.is_symlink() or expected.read_bytes() != tree.payload(0, True):
                raise RuntimeError(f"Invalid selective restore: expected {expected}, found {actual[:3]}")
            restoring["selective"] = selective
        row.update(restore=restoring, restored_sha256=digest)
        print(json.dumps(row), flush=True)


def trial(product, path, count, workers, restore_mode, mixed, volume, loose, tiny):
    options = ["docker", "run", "--pull=never", "--rm", "--memory=4g" if tiny else "--memory=2g", "--cpus=2",
               "--pids-limit=512", "--security-opt=no-new-privileges"]
    server = subprocess.check_output([
        *options, "-d", "--network=none", "-e", "RUSTFS_ACCESS_KEY=" + ACCESS,
        "-e", "RUSTFS_SECRET_KEY=" + SECRET, "-e", "RUSTFS_VOLUMES=/data", SERVER], text=True).strip()
    try:
        # No host ports, source trees or credentials. Docker removes the
        # anonymous disk volume with the client. Never mount a named volume.
        scratch = ["--mount", "type=volume,dst=/tmp"] if volume else []
        cmd = [*options, *scratch, "--network=container:" + server, "--user=65534:65534", "--cap-drop=ALL",
               "--workdir=/tmp", "--mount", f"type=bind,src={path},dst={CLI},readonly", "-i", CLIENT,
               "timeout", "45m", "python3", "-I", "-u", "-", "--fixture", product, str(count), str(workers),
               restore_mode, "tiny" if tiny else "mixed" if mixed else "small", "loose" if loose else "regular"]
        with Path(__file__).open("rb") as source:
            proc = subprocess.run(cmd, stdin=source, stdout=subprocess.PIPE, text=True, check=True)
        rows = [json.loads(row) for row in proc.stdout.splitlines()]
        if [r["stage"] for r in rows] != list(STAGES):
            raise RuntimeError("Incomplete trial")
        restored = [r["stage"] for r in rows if r.get("restored_sha256")]
        required = ["changed-1pct"] if restore_mode == "changed-only" else list(STAGES)
        if restored != required or not rows[2]["restore"].get("selective"):
            raise RuntimeError("Incomplete restore checks")
        return rows
    finally:
        subprocess.run(["docker", "stop", "--time=2", server], stdout=subprocess.DEVNULL, check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("snaper", "baseline", "candidate"):
        parser.add_argument("--" + name, type=Path, help="Local Linux executable for " + name)
    parser.add_argument("--files", type=int, default=3200)
    parser.add_argument("--workers", type=int, default=2)
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--client-volume", action="store_true",
                        help="Use a disposable Docker disk volume for client data instead of the writable layer")
    parser.add_argument("--loose-files", action="store_true", help="move file 500 in each group of 512 to the source root")
    parser.add_argument("--tiny-tree", action="store_true", help="32-byte payloads in groups of 4032, 4 GiB per container")
    parser.add_argument("--mixed", action="store_true", help="use a 96 KiB file at offset 7 in every 16 entries")
    parser.add_argument("--restore-changed-only", action="store_true",
                        help="Only restore and validate after the 1%% change stage")
    args = parser.parse_args()
    if args.tiny_tree and (args.mixed or args.loose_files):
        parser.error("--tiny-tree cannot be combined with --mixed or --loose-files")
    restore_mode = "changed-only" if args.restore_changed_only else "all"
    binaries = [(name, p.resolve(strict=True)) for name, p in
                (("baseline", args.baseline), ("snaper", args.snaper), ("candidate", args.candidate)) if p]
    if not binaries or args.files <= 0 or args.files % 100 or args.runs < 1 or not 1 <= args.workers <= 16:
        parser.error("Pass one or more Linux executables, a multiple of 100 files, positive runs and 1-16 workers")
    daemon = subprocess.check_output(
        ["docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"], text=True).strip()
    if not daemon.startswith("unix:///") or not os.environ.get("DOCKER_HOST", daemon).startswith("unix:///"):
        parser.error("Use a local Docker engine with a Unix socket")
    hashes = {}
    for _, path in binaries:
        if any(c in str(path) for c in ',\n\r"') or not path.is_file() or not os.access(path, os.X_OK):
            parser.error(f"Expected an executable without commas in its path: {path}")
        hashes[path] = hashlib.sha256(path.read_bytes()).hexdigest()
    for i in range(args.runs):
        for product, path in binaries[i % len(binaries):] + binaries[:i % len(binaries)]:
            print(f"Trial {i+1}: {product}", file=sys.stderr, flush=True)
            rows = trial(product, path, args.files, args.workers, restore_mode, args.mixed, args.client_volume, args.loose_files, args.tiny_tree)
            if hashlib.sha256(path.read_bytes()).hexdigest() != hashes[path]:
                raise RuntimeError(f"The {product} binary changed during the benchmark")
            for row in rows:
                if args.client_volume:
                    row["client_volume"] = True
                row.update(trial=i + 1, binary_sha256=hashes[path])
                print(json.dumps(row), flush=True)


if __name__ == "__main__":
    if len(sys.argv) == 8 and sys.argv[1] == "--fixture":
        fixture(sys.argv[2], int(sys.argv[3]), int(sys.argv[4]), sys.argv[5],
                Tree(sys.argv[6] == "mixed", sys.argv[7] == "loose", sys.argv[6] == "tiny"))
    else:
        main()
