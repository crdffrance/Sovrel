#!/usr/bin/env bash
# Exercises the CLI contract only, without /etc/pve, disks or a cluster on the host.
set -euo pipefail
binary=${1:?pass the static Linux CLI matching the container architecture}
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cp "$binary" "$dir/sovrel"
printf 'VMA\0synthetic stream for Sovrel' | zstd -q >"$dir/fixture.zst"
docker run --network=none --pull=never --rm -i -v "$dir:/qa:ro" debian:bookworm-slim bash -se <<'CONTAINER'
set -eu
umask 077
cd /root
test ! -e /usr/bin/vzdump
mkdir -p /etc/pve/qemu-server
touch /etc/pve/qemu-server/800.conf
cat >/usr/bin/vzdump <<'SH'
#!/bin/sh
test "$*" = "800 --mode snapshot --stdout --compress zstd" || exit 99
cat /qa/fixture.zst
test ! -f /root/truncated
SH
chmod 700 /usr/bin/vzdump
/qa/sovrel keygen --private /root/private --public /root/public
head -c 32 /dev/urandom >/root/secret
cat >config.yaml <<'YAML'
host: disposable
repository: {local_path: /root/repo}
local_vault: /root/vault
secret_file: /root/secret
recovery_public_key: /root/public
cache_dir: /root/cache
backups: []
YAML
export SOVREL_CONFIG=/root/config.yaml
/qa/sovrel init
/qa/sovrel capture add guest proxmox-vm 800
touch truncated
if /qa/sovrel backup guest; then exit 1; fi
test -z "$(/qa/sovrel snapshots)"
rm truncated
/qa/sovrel backup guest
/qa/sovrel verify --full
/qa/sovrel restore latest --to /root/out
cmp /qa/fixture.zst out/vzdump-qemu-800.vma.zst
echo 'Synthetic stream restored. No hypervisor or actual VM archive was used.'
CONTAINER
