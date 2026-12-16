#!/usr/bin/env bash
# Run only against a disposable local Docker engine with the helper image preloaded.
set -euo pipefail
binary=${1:?pass the test Sovrel executable}
image=debian:bookworm-slim
docker image inspect "$image" >/dev/null
umask 077
dir=$(mktemp -d)
volume=$(docker volume create)
other=$(docker volume create)
writer=
cleanup() {
  if [[ -n $writer ]]; then docker stop "$writer" >/dev/null; fi
  docker volume rm "$volume" "$other" >/dev/null
  rm -rf "$dir"
}
trap cleanup EXIT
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
"$binary" capture add fixture docker-volume "$volume"
writer=$(docker run --rm --pull=never --network=none --detach -v "$volume:/data" "$image" sleep 120)
if "$binary" backup fixture; then echo "active volume was accepted" >&2; exit 1; fi
docker stop "$writer" >/dev/null
writer=
docker run --rm --pull=never --network=none -v "$volume:/data" "$image" sh -ec 'printf "disposable test\n" >/data/report && ln /data/report /data/second'
"$binary" backup fixture
"$binary" verify --full
"$binary" restore latest --to "$dir/restored"
docker run --rm -i --pull=never --network=none -v "$other:/data" "$image" tar -xf - -C /data < "$dir/restored/volume.tar"
docker run --rm --pull=never --network=none -v "$other:/data:ro" "$image" sh -ec 'test "$(cat /data/report)" = "disposable test" && test /data/report -ef /data/second'
echo "Idle Docker volume restored with matching data and link identity."
