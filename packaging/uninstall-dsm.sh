#!/bin/sh
set -eu

fail() { printf 'sovrel uninstall: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: /volume1/sovrel-admin/uninstall.sh [--purge-local --yes]

First remove the Sovrel task in DSM Task Scheduler. By default, this removes
the executable and task script but keeps configuration, credentials, keys,
vault and cache. --purge-local --yes removes those local files too. The S3
repository and separate recovery kit are never deleted.
EOF
}
purge=0
yes=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --purge-local) purge=1 ;;
    --yes) yes=1 ;;
    -h|--help) usage; exit 0 ;;
    *) fail "Unknown option: $1" ;;
  esac
  shift
done
if [ "$purge" -eq 1 ] && [ "$yes" -ne 1 ]; then
  fail "Local keys and the vault would be deleted. Repeat with --purge-local --yes."
fi
admin=/volume1/sovrel-admin
[ ! -L "$admin" ] || fail "Refusing a symbolic link at $admin"
[ ! -L "$admin/bin" ] || fail "Refusing a symbolic link at $admin/bin"
rm -f "$admin/bin/sovrel" "$admin/bin/sovrel.previous" \
  "$admin/bin/sovrel.update.lock" "$admin/backup-task.sh" \
  "$admin/daemon-task.sh" "$admin/uninstall.sh"
rmdir "$admin/bin" 2>/dev/null || true
if [ "$purge" -eq 1 ]; then
  rm -f "$admin/config.yaml" "$admin/aws-credentials" "$admin/secret" \
    "$admin/recovery-public.json" "$admin/vault.json"
  rm -rf "$admin/cache"
  rmdir "$admin" 2>/dev/null || true
  printf 'Removed the local configuration and state.\n'
else
  printf 'Kept %s for recovery or reinstallation.\n' "$admin"
fi
printf 'Remove the Sovrel task in DSM Task Scheduler if it still exists.\n'
printf 'The remote repository and recovery kit were not changed.\n'
