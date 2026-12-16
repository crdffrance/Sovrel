#!/usr/bin/env python3
"""Boot a trusted rescue build in QEMU and restore two points to a new disk.

No networking, host block devices, privileged containers or host mounts in
the guest. Debian's filesystem tools work on disposable regular files.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import subprocess
import tempfile
import time


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.digest()


def ext4(work, *args):
    # Only the synthetic data directory is shared with the unprivileged helper.
    return subprocess.run([
        "docker", "run", "--rm", "--network", "none", "--cap-drop=ALL",
        "--user", f"{os.getuid()}:{os.getgid()}", "-v", f"{work}:/data",
        "-w", "/data", "debian:bookworm-slim", *args
    ], check=True, stdout=subprocess.PIPE).stdout


def fixture(work, binary, phrase):
    def cli(*args):
        return subprocess.check_output([binary, "--config", work / "plan.yaml", *args])

    for name in ("docs", "usb", "key"):
        (work / name).mkdir()
    cli("keygen", "--private", work / "key/private.json", "--public", work / "public")
    (work / "secret").write_bytes(phrase + b"\n")
    (work / "plan.yaml").write_text(json.dumps({
        "host": "lost-computer", "repository": {
            "local_path": str(work / "usb/backup"),
            "prefix": "sovrel/lost-computer/20261216-080000-abcdef123456",
        },
        "cache_dir": str(work / "cache"), "local_vault": str(work / "vault"),
        "secret_file": str(work / "secret"), "secret_mode": "phrase",
        "recovery_public_key": str(work / "public"), "encryption": "xchacha20-poly1305",
        "backups": [{"name": "docs", "roots": [{"name": "docs", "path": str(work / "docs")}]}],
    }))
    fp = re.search(rb"repository fingerprint: ([0-9a-f]{64})", cli("init"))
    if not fp:
        raise RuntimeError("no fingerprint")
    (work / "key/fingerprint.txt").write_bytes(fp[1] + b"\n")
    versions = [secrets.token_bytes(131072), secrets.token_bytes(16384)]
    for data in versions:
        (work / "docs/sample").write_bytes(data)
        cli("backup", "--all")
        time.sleep(1)
    cli("verify", "--full")
    # Only the encrypted repository and the separate kit enter the VM.
    for name in ("usb", "key", "output"):
        path = work / (name + ".raw")
        with path.open("wb") as disk:
            disk.truncate(64 * 1024 * 1024)
        src = ["-d", name] if name != "output" else []
        ext4(work, "/sbin/mke2fs", "-t", "ext4", "-q", "-F", *src, path.name)
    return versions


def dialog(vm, phrase):
    pending = b""
    deadline = time.monotonic() + 300

    def wait(marker):
        nonlocal pending
        while marker not in pending:
            if time.monotonic() >= deadline or vm.poll() is not None:
                raise RuntimeError(f"waiting for {marker!r}, last output {pending[-750:]!r}")
            if not select.select([vm.stdout], [], [], 1)[0]:
                continue
            block = os.read(vm.stdout.fileno(), 4096)
            if not block:
                raise RuntimeError(f"unexpected shutdown before {marker!r}")
            pending = (pending + block)[-8192:]
            if phrase in pending:
                raise RuntimeError("phrase echoed to the console")
            if any(x in pending for x in (b"ERRO[", b"Kernel panic", b"mount: mounting", b"\nFAILURE\r")):
                raise RuntimeError(f"guest failed: {pending[-750:]!r}")
        pending = pending.split(marker, 1)[1]

    def send(command):
        vm.stdin.write(command + b"\r")
        vm.stdin.flush()

    wait(b"serial console")
    time.sleep(0.5)
    vm.stdin.write(b"s")
    vm.stdin.flush()
    wait(b"poweroff -f")
    time.sleep(1)
    send(b"rescue-files")
    wait(b"Mount the offline source read-only")
    send(b"mount -t ext4 -o ro,noload,nodev,nosuid,noexec /dev/sda /mnt/repo")
    send(b"rescue-files")
    wait(b"Mount a separate writable disk")
    send(b"mount -t ext4 -o nodev,nosuid,noexec /dev/vdb /mnt/output")
    send(b"rescue-files ../output")
    wait(b"Choose a repository under")
    print("Missing disks and outside paths rejected.", flush=True)
    send(b"rescue-files")
    wait(b"Backup folder \"sovrel/lost-computer/20261216-080000-abcdef123456\"")
    wait(b"Unlock with phrase or kit")
    send(b"phrase")
    wait(b"Recovery phrase (hidden): ")
    send(phrase)
    wait(b"Point number")
    send(b"2")
    wait(b"Restore this point")
    send(b"y")
    wait(b"Restored files to")
    print("Restored the older point using only the phrase.", flush=True)
    send(b"mv /mnt/output/recovered /mnt/output/older && echo RENAMED || echo FAILURE")
    wait(b"\nRENAMED")
    send(b"mkdir /mnt/key && mount -t ext4 -o ro,noload,nodev,nosuid,noexec /dev/vdc /mnt/key")
    send(b"mkdir /root/kit && cp /mnt/key/private.json /mnt/key/fingerprint.txt /root/kit && chmod 600 /root/kit/* && umount /mnt/key && echo READY || echo FAILURE")
    wait(b"\nREADY")
    send(b"rescue-files")
    wait(b"Unlock with phrase or kit")
    send(b"kit")
    wait(b"fingerprint.txt: ")
    send(b"/root/kit")
    wait(b"Point number")
    send(b"1")
    wait(b"Restore this point")
    send(b"y")
    wait(b"Restored files to")
    print("Restored the latest point using the kit.", flush=True)
    send(b"sync && umount /mnt/output && umount /mnt/repo && echo DISKS-DETACHED || echo FAILURE")
    wait(b"\nDISKS-DETACHED")
    send(b"poweroff -f")
    if vm.wait(timeout=20):
        raise RuntimeError("guest shutdown failed")


def run(work, args):
    phrase = secrets.token_hex(24).encode()
    versions = fixture(work, args.binary, phrase)
    for path in (args.image, args.code, args.variables):
        if path and not path.is_file():
            raise ValueError("use a regular image or firmware file")
    shutil.copyfile(args.image, work / "boot.img")
    firmware = (args.variables.read_bytes() if args.variables else b"") + args.code.read_bytes()
    (work / "firmware.fd").write_bytes(firmware)
    sources = [work / name for name in ("usb.raw", "key.raw", "boot.img")]
    original = list(map(digest, sources))
    vm = subprocess.Popen([
        "qemu-system-x86_64", "-machine", "q35", "-m", "1536", "-bios", "firmware.fd",
        "-drive", "file=boot.img,if=virtio,format=raw,snapshot=on",
        "-drive", "file=output.raw,if=virtio,format=raw",
        "-drive", "file=key.raw,if=virtio,format=raw,readonly=on",
        "-device", "qemu-xhci", "-drive", "file=usb.raw,if=none,id=usb,format=raw,readonly=on",
        "-device", "usb-storage,drive=usb", "-device", "virtio-rng-pci",
        "-display", "none", "-serial", "stdio", "-net", "none", "-no-reboot"
    ], cwd=work, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        dialog(vm, phrase)
    finally:
        if vm.poll() is None:
            vm.kill()
        vm.wait()
    if original != list(map(digest, sources)):
        raise RuntimeError("a source image changed")
    for folder, expected in zip(("older", "recovered"), versions):
        data = ext4(work, "/sbin/debugfs", "-R", f"cat /{folder}/docs/sample", "output.raw")
        if data != expected:
            raise RuntimeError(f"file mismatch for {folder}")
    print("PASS: both versions match byte for byte. All source image hashes unchanged.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("binary", "image", "code", "variables"):
        parser.add_argument(name, type=Path, **({"nargs": "?"} if name == "variables" else {}))
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as root:
        run(Path(root), parser.parse_args())
