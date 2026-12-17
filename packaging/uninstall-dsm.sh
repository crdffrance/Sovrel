#!/bin/sh
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

fail() { printf 'sovrel uninstall: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: /volume1/sovrel-admin/uninstall.sh [--keep-data]

First remove the Sovrel task in DSM Task Scheduler. This removes the binary,
configuration, credentials, secret, vault, cache, standard recovery kit and
standard local repository. --keep-data keeps local data for a later reinstall.
Remote S3 repositories and recovery kits outside the administration directory
are not deleted.
EOF
}
keep_data=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --keep-data) keep_data=1 ;;
    --purge-local|--yes) : ;; # accepted for older scripts
    -h|--help) usage; exit 0 ;;
    *) fail "Unknown option: $1" ;;
  esac
  shift
done
admin=/volume1/sovrel-admin
[ ! -L "$admin" ] || fail "Refusing a symbolic link at $admin"
[ ! -L "$admin/bin" ] || fail "Refusing a symbolic link at $admin/bin"
if [ "$keep_data" -eq 0 ]; then
  [ ! -L /volume1/sovrel-repository ] || fail "Refusing a symbolic link at /volume1/sovrel-repository"
fi
unit=/etc/systemd/system/sovrel-dsm.service
if [ -e "$unit" ] || [ -L "$unit" ]; then
  [ -f "$unit" ] && [ ! -L "$unit" ] && grep -Fxq '# Managed by Sovrel. DSM boot service.' "$unit" ||
    fail "Refusing to remove an unmanaged DSM service."
  /usr/bin/systemctl disable --now sovrel-dsm.service
  rm -f "$unit"
  /usr/bin/systemctl daemon-reload
fi
rm -f "$admin/bin/sovrel" "$admin/bin/sovrel.previous" \
  "$admin/bin/sovrel.update.lock" "$admin/backup-task.sh" \
  "$admin/daemon-task.sh" "$admin/update-task.sh" "$admin/uninstall.sh"
rmdir "$admin/bin" 2>/dev/null || true
if [ "$keep_data" -eq 0 ]; then
  rm -rf "$admin" /volume1/sovrel-repository
  printf 'Removed Sovrel configuration, keys, vault, cache and local repository.\n'
else
  printf 'Kept %s for recovery or reinstallation.\n' "$admin"
fi
printf 'Remove the Sovrel task in DSM Task Scheduler if it still exists.\n'
printf 'Remote S3 repositories were not changed.\n'
