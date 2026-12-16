#!/usr/bin/env bash
# Boot a restored copy only. No host disks, networking or writable VM media.
set -euo pipefail
binary=${1:?pass the host CLI path}
image=${2:?pass an absolute path to the rescue image}
firmware=${3:?pass an x86-64 UEFI firmware file for QEMU}
umask 077
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
if [[ -n ${4:-} ]]; then
    cat "$4" "$firmware" >"$dir/firmware.fd"
    firmware="$dir/firmware.fd"
fi
export SOVREL_CONFIG="$dir/plan.yaml"
"$binary" keygen --private "$dir/private" --public "$dir/public"
head -c 32 /dev/urandom >"$dir/secret"
cat >"$SOVREL_CONFIG" <<YAML
host: disposable
repository: {local_path: $dir/repo}
local_vault: $dir/vault
secret_file: $dir/secret
recovery_public_key: $dir/public
cache_dir: $dir/cache
backups: []
YAML
"$binary" init
"$binary" capture add rescue image "$image"
"$binary" backup rescue
"$binary" verify --full
"$binary" restore latest --to "$dir/restored"
cmp "$image" "$dir/restored/disk.img"
python3 - "$dir/restored/disk.img" "$firmware" <<'PY'
import os, select, subprocess, sys, time

p = subprocess.Popen(["qemu-system-x86_64", "-machine", "q35", "-m", "1536",
    "-bios", sys.argv[2], "-drive", f"file={sys.argv[1]},format=raw,if=virtio,snapshot=on",
    "-device", "virtio-rng-pci", "-display", "none", "-serial", "stdio", "-net", "none", "-no-reboot"],
    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
try:
    stage = 0
    data = b""
    end = time.monotonic() + 180
    while time.monotonic() < end and p.poll() is None:
        if not select.select([p.stdout], [], [], 1)[0]:
            continue
        chunk = os.read(p.stdout.fileno(), 4096)
        if not chunk:
            break
        data = (data + chunk)[-8192:]
        if os.environ.get("SOVREL_BOOT_LOG"):
            print(repr(chunk), flush=True)
        if any(m in data for m in (b"Kernel panic", b"error: file", b"error: no such device", b"ERRO[")):
            raise RuntimeError("boot or recovery failed")
        if stage == 0 and b"serial console" in data:
            time.sleep(0.5)
            p.stdin.write(b"s")
            p.stdin.flush()
            stage = 1
        if stage == 1 and b"poweroff -f" in data:
            time.sleep(1)
            p.stdin.write(b"rescue-drill\r")
            p.stdin.flush()
            stage = 2
        if stage == 2 and b"SOVREL RESCUE DRILL PASSED" in data:
            print("Restored UEFI disk booted and completed the in-memory backup and restore drill.")
            break
    else:
        raise RuntimeError("boot or recovery timed out")
    if b"SOVREL RESCUE DRILL PASSED" not in data:
        raise RuntimeError("unexpected shutdown")
except Exception:
    print(repr(data[-2048:]), file=sys.stderr)
    raise
finally:
    p.kill()
    p.wait()
PY
