#!/bin/sh
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

fail() { printf 'sovrel uninstall: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: sudo sovrel-uninstall [--keep-data]

Removes the binary, systemd units, local configuration, credentials, secret,
vault, cache, local repository and the standard recovery kit. --keep-data
keeps local data for a later reinstall. Remote S3 repositories and recovery
kits stored outside /root/sovrel-recovery-kit are not deleted.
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
[ "$(id -u)" -eq 0 ] || fail "Run as root."
personal_unit=/etc/systemd/system/sovrel-personal@.service
if [ -f "$personal_unit" ] && [ ! -L "$personal_unit" ] &&
  grep -Fxq '# Managed by Sovrel. Personal backup agent.' "$personal_unit"; then
  if [ -d /run/systemd/system ]; then
    # Cover both enabled instances and services still running after disable.
    systemctl stop 'sovrel-personal@*.service'
    for link in /etc/systemd/system/multi-user.target.wants/sovrel-personal@*.service; do
      [ -L "$link" ] || continue
      systemctl disable "${link##*/}"
    done
  fi
  rm -f "$personal_unit"
fi

if [ "$keep_data" -eq 0 ]; then
  for path in /etc/sovrel /var/lib/sovrel /root/sovrel-recovery-kit; do
    [ ! -L "$path" ] || fail "Refusing to remove a symbolic link at $path."
  done
  if [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ] && [ -x /usr/local/bin/sovrel-gui ]; then
    user_home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
    [ -n "$user_home" ] || fail "Cannot identify the invoking desktop user's home directory."
    if [ -e "$user_home/.local/share/sovrel" ] || [ -e "$user_home/Sovrel-Recovery-Kit" ] ||
       [ -e "$user_home/.config/autostart/sovrel.desktop" ] || [ -e "$user_home/.config/systemd/user/sovrel-agent.service" ]; then
      command -v runuser >/dev/null 2>&1 || fail "runuser is required to remove personal desktop data."
      user_id=$(id -u "$SUDO_USER") || fail "Cannot identify the invoking desktop user."
      if [ -d "/run/user/$user_id" ]; then
        runuser -u "$SUDO_USER" -- env XDG_RUNTIME_DIR="/run/user/$user_id" /usr/local/bin/sovrel-gui --remove-personal-data ||
          fail "Could not remove the desktop user's local repository. Close Sovrel and retry."
      else
        runuser -u "$SUDO_USER" -- /usr/local/bin/sovrel-gui --remove-personal-data ||
          fail "Could not remove the desktop user's local repository. Close Sovrel and retry."
      fi
    fi
  fi
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl disable --now sovrel-daemon.service >/dev/null 2>&1 || true
  systemctl disable --now sovrel-update.timer >/dev/null 2>&1 || true
  systemctl disable --now sovrel-update-request.path >/dev/null 2>&1 || true
  systemctl stop sovrel-update-request.service >/dev/null 2>&1 || true
  systemctl stop sovrel-update.service >/dev/null 2>&1 || true
  systemctl disable --now sovrel-backup.timer >/dev/null 2>&1 || true
  systemctl stop sovrel-backup.service >/dev/null 2>&1 || true
  for unit in sovrel-daemon.service sovrel-backup.service sovrel-update.service sovrel-update-request.service; do
    if systemctl is-active --quiet "$unit"; then
      fail "$unit is still running; stop it before uninstalling."
    fi
  done
fi
rm -f /etc/systemd/system/sovrel-daemon.service \
  /etc/systemd/system/sovrel-backup.service /etc/systemd/system/sovrel-backup.timer \
  /etc/systemd/system/sovrel-update.service /etc/systemd/system/sovrel-update.timer /etc/systemd/system/sovrel-update-request.service /etc/systemd/system/sovrel-update-request.path
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload
fi
rm -f /usr/local/bin/sovrel /usr/local/bin/sovrel.previous /usr/local/bin/sovrel-gui \
  /usr/local/bin/sovrel-gui.previous /usr/local/bin/sovrel.previous-seal.json \
  /usr/local/bin/sovrel.update-status.json /usr/local/bin/sovrel.update.lock /usr/local/sbin/sovrel-uninstall
rm -f /usr/local/share/applications/sovrel.desktop \
  /usr/local/share/icons/hicolor/1024x1024/apps/sovrel.png

if [ "$keep_data" -eq 0 ]; then
  rm -f /usr/local/bin/sovrel.update-policy
  rm -rf /etc/sovrel /var/lib/sovrel
  rm -f /root/sovrel-recovery-kit/private.json \
    /root/sovrel-recovery-kit/public.json /root/sovrel-recovery-kit/fingerprint.txt
  rmdir /root/sovrel-recovery-kit 2>/dev/null || true
  printf 'Removed Sovrel configuration, keys, vault, cache and local repository.\n'
else
  printf 'Kept /etc/sovrel, /var/lib/sovrel, the recovery kit and the automatic update policy.\n'
fi
printf 'Sovrel is uninstalled. Remote S3 repositories were not changed.\n'
