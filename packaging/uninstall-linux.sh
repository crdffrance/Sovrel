#!/bin/sh
set -eu

fail() { printf 'sovrel uninstall: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: sudo sovrel-uninstall [--purge-local --yes]

By default, this removes the binary and systemd units while keeping local
configuration, credentials, keys, vault and cache. --purge-local --yes also
removes those local files. The S3 repository and any separate recovery kit
are never deleted.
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
[ "$(id -u)" -eq 0 ] || fail "Run as root."
if [ "$purge" -eq 1 ] && [ "$yes" -ne 1 ]; then
  fail "Local keys and the vault would be deleted. Repeat with --purge-local --yes."
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl disable --now sovrel-daemon.service >/dev/null 2>&1 || true
  systemctl disable --now sovrel-backup.timer >/dev/null 2>&1 || true
  systemctl stop sovrel-backup.service >/dev/null 2>&1 || true
fi
rm -f /etc/systemd/system/sovrel-daemon.service \
  /etc/systemd/system/sovrel-backup.service /etc/systemd/system/sovrel-backup.timer
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload
fi
rm -f /usr/local/bin/sovrel /usr/local/bin/sovrel.previous \
  /usr/local/bin/sovrel.update.lock /usr/local/sbin/sovrel-uninstall

if [ "$purge" -eq 1 ]; then
  [ ! -L /etc/sovrel ] && [ ! -L /var/lib/sovrel ] ||
    fail "Refusing to purge through a symbolic link."
  rm -f /etc/sovrel/config.yaml /etc/sovrel/aws-credentials \
    /etc/sovrel/secret /etc/sovrel/recovery-public.json /var/lib/sovrel/vault.json
  rm -rf /var/lib/sovrel/cache
  rmdir /etc/sovrel /var/lib/sovrel 2>/dev/null || true
  printf 'Removed the installed local configuration and state.\n'
else
  printf 'Kept /etc/sovrel and /var/lib/sovrel for recovery or reinstallation.\n'
fi
printf 'Sovrel is uninstalled. The remote repository and recovery kit were not changed.\n'
