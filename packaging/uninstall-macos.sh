#!/bin/sh
set -eu
umask 077

usage() { printf 'Usage: sudo sovrel uninstall [--keep-data]\n'; }
[ "$(id -u)" -eq 0 ] || { printf 'Run as root.\n' >&2; exit 1; }
keep=0
for arg in "$@"; do
  case "$arg" in
    --help|-h) usage; exit 0 ;;
    --keep-data) keep=1 ;;
    --purge-local|--yes) ;;
    *) printf 'Unknown option: %s\n' "$arg" >&2; exit 1 ;;
  esac
done
if [ "$keep" -eq 0 ]; then
  account=${SUDO_USER:-}
  [ -n "$account" ] && [ "$account" != root ] || { printf 'Set SUDO_USER to remove the recovery kit, or pass --keep-data.\n' >&2; exit 1; }
  home=$(dscl . -read "/Users/$account" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')
  [ -n "$home" ] && [ -d "$home" ] || { printf 'Cannot find the invoking account home directory.\n' >&2; exit 1; }
fi
if [ -n "${SUDO_USER:-}" ] && [ "${SUDO_USER:-}" != root ]; then
  login_home=$(dscl . -read "/Users/$SUDO_USER" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')
  if [ -n "$login_home" ]; then
    startup="$login_home/Library/LaunchAgents/fr.crdf.sovrel.gui.plist"
    if [ -f "$startup" ] && grep -q '<string>fr.crdf.sovrel.gui</string>' "$startup"; then
      rm -f "$startup"
    fi
  fi
fi
launchctl bootout system/com.sovrel.update >/dev/null 2>&1 || true
rm -f /Library/LaunchDaemons/com.sovrel.update.plist /usr/local/bin/sovrel.update-policy
launchctl bootout system/com.sovrel.agent >/dev/null 2>&1 || true
rm -f /Library/LaunchDaemons/com.sovrel.agent.plist
rm -rf /Applications/Sovrel.app
rm -f /usr/local/bin/sovrel /usr/local/sbin/sovrel-install /usr/local/sbin/sovrel-uninstall
pkgutil --forget fr.crdf.sovrel >/dev/null 2>&1 || true
if [ "$keep" -eq 0 ]; then
  rm -rf '/Library/Application Support/Sovrel' "$home/Sovrel-Recovery-Kit"
  printf 'Removed application, local configuration, cache and keys. Remote backups remain.\n'
else
  printf 'Removed application. Local configuration and keys remain.\n'
fi
