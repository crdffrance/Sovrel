#!/usr/bin/env python3
"""Measure a real large directory tree on a disposable Linux or macOS filesystem.

python3 tests/benchmark-million.py /empty/private/scratch /path/to/sovrel
Use a new empty directory per run. The caller owns cleanup. No network required.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import stat
import shutil
import subprocess
import sys
import tempfile
import time


def anonymous_files(pid, dest):
    """Count only the test child's open, unnamed inodes under our private output."""
    prefix = str(dest.resolve() / "files") + "/"
    count = 0
    try:
        for fd in Path(f"/proc/{pid}/fd").iterdir():
            try:
                target = os.readlink(fd)
            except FileNotFoundError:
                continue
            if target.startswith(prefix) and target.endswith(" (deleted)"):
                count += 1
    except (PermissionError, FileNotFoundError):
        return 0
    return count


def output_counts(dest, stop_early=False):
    """Staged directory contents do not count as published files."""
    published = pending = 0
    for folder, _, names in os.walk(dest / "files"):
        if Path(folder).name.startswith(".sovrel-part-dir-"):
            pending += len(names)
        else:
            pending += sum(n.startswith(".sovrel-part-") for n in names)
            published += sum(n.startswith("f") for n in names)
        if stop_early and pending >= 16 and published:
            break
    return published, pending


def interrupt_restore(command, work, dest, snapshot, suffix=""):
    """Interrupt only our isolated child once both final and staged files exist."""
    deadline = time.monotonic() + 120
    anonymous = 0
    with (work / f"interruption{suffix}.log").open("wb") as log, subprocess.Popen(
            command, stdin=subprocess.DEVNULL, stdout=log, stderr=log) as child:
        try:
            while child.poll() is None and time.monotonic() < deadline:
                time.sleep(0.002)
                published, pending = output_counts(dest, stop_early=True)
                if published and pending < 16:
                    anonymous = anonymous_files(child.pid, dest)
                if (pending >= 16 or anonymous >= 16) and published:
                    child.kill()
                    break
        finally:
            if child.poll() is None:
                child.kill()
            status = child.wait()
    if status != -signal.SIGKILL or time.monotonic() >= deadline:
        raise RuntimeError(f"missed the grouped restore window, see interruption{suffix}.log")
    marker = (dest / ".sovrel-restore-v1").read_bytes()
    if len(marker) != 128 or marker[:64] != snapshot.encode():
        raise RuntimeError("incorrect restore marker after interruption")
    published, pending = output_counts(dest)
    if (pending < 2 and anonymous < 16) or not published:
        raise RuntimeError("no mixed group left to resume")
    print(json.dumps(dict(stage="restore-interrupted"+suffix, staged=pending, anonymous_before_stop=anonymous, published=published)), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scratch", type=Path)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--size", type=int, default=32, choices=(32, 2048), help="bytes per ordinary file")
    parser.add_argument("--files", type=int, default=2_000_000)
    parser.add_argument("--width", type=int, default=32_768)
    parser.add_argument("--workers", type=int, default=2)
    parser.add_argument("--change-percent", type=int, choices=(1, 10, 100), default=1)
    parser.add_argument("--diagnostics", action="store_true", help="collect debug spans from a separate profiling run")
    parser.add_argument("--full-verify", action="store_true")
    parser.add_argument("--mixed-permissions", action="store_true",
                        help="include owner-readable, group-readable and read-only files in the private tree")
    parser.add_argument("--mixed", action="store_true", help="use a 96 KiB file at offset 7 in every 16 entries")
    parser.add_argument("--full-restore", action="store_true")
    parser.add_argument("--interrupt-with", type=Path,
                        help="start the interrupted restore with a previous compatible executable")
    parser.add_argument("--resume-compare", type=Path,
                        help="also interrupt and resume with this reference reader on the same point, before the candidate")
    parser.add_argument("--interrupt-restore", action="store_true",
                        help="kill the disposable full restore during a group of syncs, then resume it")
    parser.add_argument("--compare", type=Path, help="also alternate unchanged passes with this compatible CLI")
    parser.add_argument("--restore-compare", type=Path, help="restore the changed point in ABBA order with a compatible second binary")
    parser.add_argument("--verify-compare", type=Path,
                        help="run only full checks after backup, with both readers in ABBA BAAB order twice")
    parser.add_argument("--balanced-readers", action="store_true",
                        help="also alternate selective restores, reversing ABBA to BAAB on the same repository")
    parser.add_argument("--reader-matrix", type=Path, nargs=2, metavar=("BASE", "PREVIOUS"),
                        help="compare two references and the candidate on the same point in ABCCBA order")
    parser.add_argument("--temporary-restores", action="store_true",
                        help="use a new temporary directory for each restore and release it after comparison")
    parser.add_argument("--restore-parent", type=Path, help="empty private directory on a separate filesystem")
    args = parser.parse_args()
    base = args.scratch
    if base.is_symlink() or not base.is_dir() or any(base.iterdir()) or base.stat().st_mode & 0o077:
        parser.error("use an empty private scratch directory")
    files, width = args.files, args.width
    if args.verify_compare and (args.full_restore or args.restore_compare or args.restore_parent
                                or args.temporary_restores or args.balanced_readers or args.reader_matrix
                                or args.interrupt_restore):
        parser.error("--verify-compare cannot be combined with restore options")
    if args.reader_matrix and (not args.full_restore or not args.full_verify or args.restore_compare or args.interrupt_restore):
        parser.error("--reader-matrix requires --full-verify and --full-restore without --restore-compare or interruption")
    if args.balanced_readers and (not args.restore_compare or not args.full_verify):
        parser.error("--balanced-readers needs --restore-compare, --full-verify and --full-restore")
    if args.restore_compare and (not args.full_restore or args.interrupt_restore):
        parser.error("--restore-compare needs --full-restore without interruption")
    if args.temporary_restores and args.interrupt_restore:
        parser.error("--temporary-restores cannot be combined with interruption")
    if args.resume_compare and not args.interrupt_restore:
        parser.error("--resume-compare requires --interrupt-restore")
    if args.interrupt_with and not args.interrupt_restore:
        parser.error("--interrupt-with requires --interrupt-restore")
    if args.interrupt_restore and (not args.full_restore or files < 4096 or width < 256 or args.workers < 2):
        parser.error("--interrupt-restore needs --full-restore, 4096+ files, width 256+ and 2+ workers")
    if files < 100 or files % 100 or width < 1 or width > files:
        parser.error("use a multiple of 100 files and a positive group size within the tree")
    output = args.restore_parent
    if output is not None and (output.is_symlink() or not output.is_dir() or any(output.iterdir())
                               or output.stat().st_mode & 0o077 or output.stat().st_dev == base.stat().st_dev):
        parser.error("restore parent must be an empty private directory on another filesystem")

    def check(root, count, size):
        if shutil.disk_usage(root).free < count * size or 0 < os.statvfs(root).f_favail < count + 1024:
            parser.error(f"insufficient free space or inodes on {root}")

    stride = 100 // args.change_percent
    changed_stage = f"change-{args.change_percent}pct"

    def body(i, modified=False):
        seed = f"{i}/{int(modified and i % stride == 0)}".encode()
        if args.mixed and i % 16 == 7:
            return hashlib.shake_256(seed).digest(96 << 10)
        return hashlib.sha256(seed).digest() if args.size == 32 else hashlib.shake_256(seed).digest(args.size)

    copies = (files if args.full_restore else 0) * (4 if args.restore_compare else 1) + width + 1
    if args.resume_compare:
        copies += files
    if args.reader_matrix:
        copies *= 6
    if args.balanced_readers:
        copies = 8 * (files + width + 1)
    if args.temporary_restores:
        copies = files if args.full_restore else width
    if args.verify_compare:
        copies = 0
    # Include the repository, sources and restored copies in the budget.
    overhead = ((16 << 10) if args.mixed else 0) + 2 * args.size
    check(base, files if output else files + copies, 5500 + overhead)
    if output:
        check(output, copies, 4300 + overhead)
    os.umask(0o077)
    work = Path(tempfile.mkdtemp(dir=base.resolve()))
    src = work / "source"
    src.mkdir()
    config = work / "bench.yaml"
    (work / "secret").write_bytes(os.urandom(32))
    config.write_text(json.dumps({
        "host": "scale", "repository": {"local_path": str(work / "repository")},
        "cache_dir": str(work / "cache"), "local_vault": str(work / "vault"),
        "secret_file": str(work / "secret"), "recovery_public_key": str(work / "public"),
        "compression": "auto", "encryption": "aes-256-gcm",
        "backups": [{"name": "tree", "retention_days": 30, "roots": [{"name": "files", "path": str(src)}]}],
    }))
    cli = [str(args.binary.resolve(strict=True)), "--config", str(config)]
    if args.diagnostics:
        cli.append("--debug")
    worker_flag = ["--workers", str(args.workers)]

    def identify(binary):
        path = binary.resolve(strict=True)
        version = subprocess.check_output([str(path), "version"], text=True).strip()
        return str(path), version, hashlib.sha256(path.read_bytes()).hexdigest()

    candidate = identify(args.binary)
    baseline = identify(args.compare) if args.compare else None

    def run(stage, *cmd, build=candidate):
        cli[0], version, digest = build
        with (work / (stage + ".log")).open("wb") as err, (work / (stage + ".out")).open("wb") as out:
            start = time.monotonic()
            with subprocess.Popen([*cli, *cmd], stdout=out, stderr=err, stdin=subprocess.DEVNULL) as p:
                _, status, usage = os.wait4(p.pid, 0)
                p.returncode = os.waitstatus_to_exitcode(status)
                if p.returncode:
                    raise RuntimeError(f"{stage} failed, see {err.name}")
        timing = dict(version=version, binary_sha256=digest, files=files, size=args.size, width=width, workers=args.workers, stage=stage,
                      seconds=round(time.monotonic()-start, 4), peak_kib=usage.ru_maxrss // (1024 if sys.platform == "darwin" else 1),
                      input_blocks=usage.ru_inblock, output_blocks=usage.ru_oublock,
                      major_faults=usage.ru_majflt, voluntary_switches=usage.ru_nvcsw,
                      cpu_seconds=round(usage.ru_utime+usage.ru_stime, 4))
        if args.temporary_restores:
            timing["temporary_restores"] = True
        if args.mixed:
            timing["mixed"] = True
        if args.mixed_permissions:
            timing["mixed_permissions"] = True
        if cmd[0] == "backup":
            result = next(json.loads(l) for l in Path(out.name).read_text().splitlines() if l.startswith('{"Job"'))
            stats = result["Stats"]
            if args.diagnostics:
                with Path(err.name).open() as log:
                    timing["spans"] = [line.partition("Backup timings: ")[2].strip()
                                       for line in log if "Backup timings: " in line]
            expected = {"initial": files, changed_stage: files // stride}.get(stage, 0)
            # Even strides cannot hit index 7 modulo 16. A complete rewrite does.
            medium = (files + 8) // 16 if args.mixed and expected == files else 0
            read_bytes = expected * args.size + medium * ((96 << 10) - args.size)
            if stage == "baseline-cache-warmup":
                # Only this extra pass may rebuild local hints after a downgrade.
                # It must still deduplicate all content. Every paired run below
                # must have zero source reads and zero content uploads.
                medium_files = (files + 8) // 16 if args.mixed else 0
                maximum = files * args.size + medium_files * ((96 << 10) - args.size)
                if not 0 <= stats["read_bytes"] <= maximum or stats["reused_bytes"] != maximum:
                    raise RuntimeError(f"unexpected downgrade counters {stats}")
            elif stats["read_bytes"] != read_bytes:
                raise RuntimeError(f"unexpected source read counters {stats}")
            if stats["files"] != files or (
                    not expected and stats["uploaded_content_bytes"]):
                raise RuntimeError(f"unexpected backup counters {stats}")
            timing["stats"] = stats
        print(json.dumps(timing), flush=True)
        if cmd[0] == "backup":
            return result["Snapshot"]

    def name(i):
        return f"d{i // width:06d}/f{i:08d}"

    run("keygen", "keygen", "--private", str(work / "private"), "--public", str(work / "public"))
    run("init", "init")
    for i in range(files):
        target = src / name(i)
        if i % width == 0:
            target.parent.mkdir()
        target.write_bytes(body(i))
        if args.mixed_permissions:
            target.chmod((0o600, 0o640, 0o644, 0o400)[i % 4])
    initial_file = (src / name(0)).lstat()
    initial = run("initial", "backup", "tree", *worker_flag)
    run("unchanged", "backup", "tree", *worker_flag)
    if baseline:
        # The older client may rebuild compact local pages even for tiny files.
        # Record this cold downgrade separately from the six warm passes.
        run("baseline-cache-warmup", "backup", "tree", *worker_flag, build=baseline)
        # Same tree, repository and cache. Reverse the order each round.
        for i, build in enumerate((baseline, candidate, candidate, baseline, baseline, candidate), 1):
            run(f"paired-{i}", "backup", "tree", *worker_flag, build=build)
    for i in range(0, files, stride):
        target = src / name(i)
        if args.mixed_permissions and i % 4 == 3:
            target.chmod(0o600)
        target.write_bytes(body(i, True))
        if args.mixed_permissions and i % 4 == 3:
            target.chmod(0o400)
    latest = run(changed_stage, "backup", "tree", *worker_flag)
    if args.verify_compare:
        other = identify(args.verify_compare)
        readers = (candidate, other, other, candidate, other, candidate, candidate, other)
        for i, reader in enumerate(readers * 2, 1):
            run(f"verify-all-{i}", "verify", "--full", *worker_flag, build=reader)
        return
    if args.full_verify and not args.reader_matrix and not args.restore_compare:
        run("verify-all", "verify", "--full", *worker_flag)
    other = identify(args.restore_compare) if args.restore_compare else None
    actions = [("restore-one", initial, "files/" + name(0), 1, candidate),
               ("restore-group", latest, "files/d000000", width, candidate)]
    if args.resume_compare:
        actions.append(("restore-all-reference", latest, "", files, identify(args.resume_compare)))
    if args.full_restore:
        actions.append(("restore-all", latest, "", files, candidate))
    if args.reader_matrix or args.balanced_readers:
        if args.reader_matrix:
            a, b = map(identify, args.reader_matrix)
            readers = (a, b, candidate, candidate, b, a)
        else:
            readers = (candidate, other, other, candidate, other, candidate, candidate, other)
        actions = [(f"{label}-{i}", snap, pattern, count, reader)
                   for i, reader in enumerate(readers, 1)
                   for label, snap, pattern, count, _ in actions]
    elif other:
        actions.pop()
        actions.extend((f"restore-all-{i}", latest, "", files, build)
                       for i, build in enumerate((candidate, other, other, candidate), 1))
    def restore_and_check(dest, stage, snap, pattern, count, reader):
        selection = ["--path", pattern] if pattern else []
        action = ["restore", snap, "--to", str(dest), *selection, *worker_flag]
        if args.interrupt_restore and stage.startswith("restore-all"):
            suffix = stage.removeprefix("restore-all")
            # The generated repository has no other writer. Offline mode avoids
            # leaving a stale remote lock when the test child is killed.
            fp = re.search(r"^repository fingerprint: ([0-9a-f]{64})$", (work / "init.out").read_text(), re.M)
            if not fp:
                raise RuntimeError("expected a disposable repository fingerprint")
            action = ["--read-only", "--identity", str(work / "private"), "--fingerprint", fp[1], *action]
            child, version, digest = identify(args.interrupt_with) if args.interrupt_with else candidate
            print(json.dumps(dict(stage="restore-start"+suffix, version=version, binary_sha256=digest)), flush=True)
            interrupt_restore([child, *cli[1:], *action], work, dest, snap, suffix)
            stage = "restore-resumed" + suffix
        run(stage, *action, build=reader)
        check_started = time.monotonic()
        seen = folders = 0
        for parent, directories, children in os.walk(dest):
            if any((Path(parent) / d).is_symlink() for d in directories):
                raise RuntimeError("unexpected directory symlink")
            seen += len(children)
            folders += len(directories)
        if seen != count or folders != 1 + (count + width - 1) // width:
            raise RuntimeError("unexpected file or directory count after restore")
        for i in range(count):
            target = dest / "files" / name(i)
            actual = target.lstat()
            if not stat.S_ISREG(actual.st_mode) or target.read_bytes() != body(i, snap == latest):
                raise RuntimeError(f"content mismatch for {i}")
            # Only the single-file selection uses the point before the edits.
            expected = initial_file if pattern == "files/" + name(0) else (src / name(i)).lstat()
            if (stat.S_IMODE(actual.st_mode) != stat.S_IMODE(expected.st_mode)
                    or actual.st_mtime_ns != expected.st_mtime_ns
                    or actual.st_uid != expected.st_uid or actual.st_gid != expected.st_gid
                    or actual.st_nlink != 1):
                raise RuntimeError(f"metadata mismatch for {i}")
        print(json.dumps(dict(stage=stage+"-checked", identical=count,
                              check_seconds=round(time.monotonic()-check_started, 4))), flush=True)

    for stage, snap, pattern, count, reader in actions:
        if args.full_verify and (args.reader_matrix or other):
            first = "restore-one-" if args.reader_matrix or args.balanced_readers else "restore-all-"
            if stage.startswith(first):
                run("verify-all-" + stage.split("-")[-1], "verify", "--full", *worker_flag, build=reader)
        if args.temporary_restores:
            with tempfile.TemporaryDirectory(dir=output or work, prefix="trial-") as trial:
                restore_and_check(Path(trial) / stage, stage, snap, pattern, count, reader)
        else:
            restore_and_check((output or work) / stage, stage, snap, pattern, count, reader)


if __name__ == "__main__":
    main()
