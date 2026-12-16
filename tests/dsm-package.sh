#!/usr/bin/env bash
# Exercise DSM package paths inside an ephemeral Linux filesystem only.
set -euo pipefail
package=${1:?usage: bash tests/dsm-package.sh EXTRACTED_DSM_DIRECTORY}
package=$(cd "$package" && pwd -P)
test -x "$package/sovrel"
test -f "$package/config.example.yaml"
image=${SOVREL_BOOKWORM_IMAGE:-debian:bookworm-slim}
docker run --pull=never --rm --network none -i -v "$package:/package:ro" "$image" sh -eu <<'GUEST'
test ! -e /volume1
umask 077
mkdir -p /volume1/demo /volume1/external
printf 'first generation\n' > '/volume1/demo/été #1.txt'
cat >/tmp/config.yaml <<'YAML'
host: disposable-nas
repository:
  local_path: /volume1/external
  prefix: demo
cache_dir: /volume1/sovrel-admin/cache
local_vault: /volume1/sovrel-admin/vault.json
secret_file: /volume1/sovrel-admin/secret
secret_mode: file
recovery_public_key: /volume1/sovrel-admin/recovery-public.json
encryption: aes-256-gcm
backups:
  - path: /volume1/demo
YAML
admin=/volume1/sovrel-admin
cli=$admin/bin/sovrel
/package/install.sh --config /tmp/config.yaml --init --no-setup
test "$(cat "$cli.update-policy")" = stable
"$cli" update --automatic-policy=off
"$admin/backup-task.sh"
sha256sum "$admin/config.yaml" "$admin/secret" "$admin/vault.json" "$admin/recovery-kit/private.json" >/tmp/expected
"$admin/uninstall.sh" --keep-data
test ! -e "$cli"
test "$(cat "$cli.update-policy")" = off
/package/install.sh --no-setup
sha256sum -c /tmp/expected
test "$(cat "$cli.update-policy")" = off
"$cli" --config "$admin/config.yaml" verify --full --restore-drill
"$cli" --config "$admin/config.yaml" restore latest --to /volume1/restored
cmp '/volume1/demo/été #1.txt' '/volume1/restored/demo/été #1.txt'
find /volume1/external -type f -exec sha256sum {} + >/tmp/unchanged
test -s /tmp/unchanged
"$admin/uninstall.sh"
test ! -e "$admin"
sha256sum --quiet -c /tmp/unchanged
echo 'DSM package lifecycle passed in Linux container'
GUEST
