#!/usr/bin/env bash
set -euo pipefail
# Do not inherit a permissive runner mask for the local repository or keys.
umask 077

binary=${1:?usage: cli-platform-e2e.sh SOVREL_BINARY}
candidate=$binary
previous=${SOVREL_E2E_PREVIOUS:-$candidate}
profile=${SOVREL_E2E_PROFILE:-xchacha20-poly1305}
case "$profile" in
  aes-256-gcm|xchacha20-poly1305|off) ;;
  *) echo "Unsupported encryption profile" >&2; exit 1 ;;
esac
binary=$previous
work=$(mktemp -d "${TMPDIR:-/tmp}/sovrel-cli-e2e.XXXXXX")
if [[ ${SOVREL_E2E_KEEP:-0} == 1 ]]; then
  printf 'TEST_ROOT=%s\n' "$work"
else
  trap 'rm -rf "$work"' EXIT
fi

mkdir -p "$work/source" "$work/extra" "$work/repository"
printf 'original\n' > "$work/source/sample.txt"
if [[ -n ${SOVREL_E2E_PREVIOUS:-} ]]; then
  # Cross page boundaries and exercise the legacy single-file cache.
  for ((n=0; n<300; n++)); do
    printf '%06d\n' "$n" > "$work/source/small-$n"
  done
fi
printf 'additional\n' > "$work/extra/extra.txt"

"$binary" keygen --private "$work/private.json" --public "$work/public.json" >/dev/null
printf 'Disposable test phrase with sufficient length\n' > "$work/secret"
chmod 600 "$work/secret"

cat > "$work/config.yaml" <<EOF
host: platform-test
repository:
  local_path: $work/repository
  prefix: sovrel/platform-test
cache_dir: $work/cache
local_vault: $work/vault.json
secret_file: $work/secret
secret_mode: phrase
recovery_public_key: $work/public.json
encryption: $profile
retention_days: 30
backups:
  - name: source
    path: $work/source
EOF
chmod 600 "$work/config.yaml"

"$binary" --config "$work/config.yaml" init >/dev/null
"$binary" --config "$work/config.yaml" backup --all --dry-run >/dev/null
"$binary" --config "$work/config.yaml" backup --all >/dev/null
first_snapshot=$("$binary" --config "$work/config.yaml" snapshots | awk 'NR == 1 {print $1}')
test -n "$first_snapshot"
binary=$candidate
"$binary" --config "$work/config.yaml" verify --full --restore-drill >/dev/null
"$binary" --config "$work/config.yaml" restore "$first_snapshot" --to "$work/first-restore" >/dev/null
diff -r "$work/source" "$work/first-restore/source"

printf 'revised\n' > "$work/source/sample.txt"
"$binary" --config "$work/config.yaml" backup files --path "$work/extra" --name extra --configure >/dev/null
"$binary" --config "$work/config.yaml" backup --all >/dev/null
if [[ -n ${SOVREL_E2E_PREVIOUS:-} ]]; then
  "$candidate" --config "$work/config.yaml" backup --all >/dev/null
  "$previous" --config "$work/config.yaml" verify --full >/dev/null
fi
binary=$previous
"$binary" --config "$work/config.yaml" restore files --name source --path "$work/source-restore" --latest >/dev/null
"$binary" --config "$work/config.yaml" restore files --name extra --path "$work/extra-restore" --latest >/dev/null
diff -r "$work/source" "$work/source-restore/source"
cmp "$work/extra/extra.txt" "$work/extra-restore/extra/extra.txt"
"$binary" --config "$work/config.yaml" restore "$first_snapshot" --to "$work/old-restore" >/dev/null
printf 'original\n' | cmp - "$work/old-restore/source/sample.txt"
binary=$candidate
"$binary" --config "$work/config.yaml" prune --dry-run >/dev/null
"$binary" --config "$work/config.yaml" verify --full >/dev/null
"$binary" --config "$work/config.yaml" prune --apply >/dev/null
"$binary" --config "$work/config.yaml" verify --full >/dev/null
"$binary" --config "$work/config.yaml" status >/dev/null
"$binary" --config "$work/config.yaml" backup list >/dev/null
"$binary" --config "$work/config.yaml" agent status >/dev/null
"$binary" --config "$work/config.yaml" delete files --name extra >/dev/null
if "$binary" --config "$work/config.yaml" backup list | grep -q '^extra[[:space:]]'; then
  printf 'removed source is still configured\n' >&2
  exit 1
fi

printf 'PASS: CLI dry run, round trip, versioned restore, full verify, source add/remove, prune, status\n'
