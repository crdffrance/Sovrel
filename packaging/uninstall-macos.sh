#!/bin/sh
set -eu
umask 077
PATH=/usr/bin:/bin:/usr/sbin:/sbin
export PATH

protected='/Library/Application Support/Sovrel-System'
cli="$protected/bin/sovrel"
app="$protected/Sovrel.app"

remove_presentation_link() {
  link=$1
  target=$2
  if [ -L "$link" ] && [ "$(readlink "$link")" = "$target" ]; then
    rm -f "$link"
  fi
}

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
for path in /Library '/Library/Application Support' "$protected" "$protected/bin"; do
  if [ -e "$path" ] || [ -L "$path" ]; then
    mode=$(stat -f %Lp "$path")
    if [ -L "$path" ] || [ ! -d "$path" ] || [ "$(stat -f %u "$path")" != 0 ] ||
       [ "$((0$mode & 022))" -ne 0 ] ||
       [ "$(LC_ALL=C /bin/ls -lde "$path" | /usr/bin/wc -l | /usr/bin/tr -d ' ')" != 1 ]; then
      printf 'The protected Sovrel path is not safe to remove: %s\n' "$path" >&2
      exit 1
    fi
  fi
done
if [ "$keep" -eq 0 ]; then
  desktop_profile='/Library/Application Support/Sovrel'
  if [ -e "$desktop_profile" ] || [ -L "$desktop_profile" ]; then
    [ ! -L "$desktop_profile" ] && [ -d "$desktop_profile" ] &&
      [ "$(stat -f %u "$desktop_profile")" = "$(id -u "$account")" ] || {
        printf 'The desktop profile belongs to another account or is a link: %s\n' "$desktop_profile" >&2
        exit 1
      }
  fi
fi
# Refuse before deleting any file if launchd still owns a service.
launchctl print system >/dev/null 2>&1 || { printf 'Cannot query launchd.\n' >&2; exit 1; }
for unit in com.sovrel.update com.sovrel.system-agent com.sovrel.agent; do
  if launchctl print "system/$unit" >/dev/null 2>&1; then
    launchctl bootout "system/$unit" || exit 1
    # bootout can return before launchd finishes removing a running job.
    # Do not remove binaries or user data while a service is still listed.
    remaining=30
    while launchctl print "system/$unit" >/dev/null 2>&1; do
      if [ "$remaining" -eq 0 ]; then
        printf 'Service still loaded after 30 seconds: %s\n' "$unit" >&2
        exit 1
      fi
      sleep 1
      remaining=$((remaining - 1))
    done
    launchctl print system >/dev/null 2>&1 || { printf 'Cannot query launchd.\n' >&2; exit 1; }
  fi
done
if [ -n "${SUDO_USER:-}" ] && [ "${SUDO_USER:-}" != root ]; then
  login_home=$(dscl . -read "/Users/$SUDO_USER" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')
  if [ -n "$login_home" ]; then
    startup="$login_home/Library/LaunchAgents/fr.crdf.sovrel.gui.plist"
    if [ -f "$startup" ] && grep -q '<string>fr.crdf.sovrel.gui</string>' "$startup"; then
      rm -f "$startup"
    fi
  fi
fi
rm -f /Library/LaunchDaemons/com.sovrel.update.plist
rm -f /Library/LaunchDaemons/com.sovrel.system-agent.plist
rm -f /Library/LaunchDaemons/com.sovrel.agent.plist
remove_presentation_link /Applications/Sovrel.app "$app"
remove_presentation_link /usr/local/bin/sovrel "$cli"
remove_presentation_link /usr/local/sbin/sovrel-install "$protected/bin/sovrel-install"
remove_presentation_link /usr/local/sbin/sovrel-uninstall "$protected/bin/sovrel-uninstall"
# Keep the privileged updater preference in its original protected directory.
# Never import policy from the desktop user's writable profile.
if [ "$keep" -eq 1 ] && [ -f "$cli.update-policy" ] && [ ! -L "$cli.update-policy" ]; then
  for parent in "$protected" "$protected/bin"; do
    for item in "$parent"/* "$parent"/.[!.]* "$parent"/..?*; do
      case "$item" in
        "$protected/bin"|"$cli.update-policy") continue ;;
      esac
      if [ -e "$item" ] || [ -L "$item" ]; then rm -rf "$item"; fi
    done
  done
elif [ -d "$protected" ]; then
  rm -rf "$protected"
fi
pkgutil --forget fr.crdf.sovrel >/dev/null 2>&1 || true
if [ "$keep" -eq 0 ]; then
  rm -rf /private/var/root/Sovrel /private/var/root/Sovrel-Recovery-Kit
  desktop_profile='/Library/Application Support/Sovrel'
  if [ -e "$desktop_profile" ] || [ -L "$desktop_profile" ]; then
    [ ! -L "$desktop_profile" ] && [ -d "$desktop_profile" ] &&
      [ "$(stat -f %u "$desktop_profile")" = "$(id -u "$account")" ] || {
        printf 'The desktop profile belongs to another account or is a link: %s\n' "$desktop_profile" >&2
        exit 1
      }
    # The desktop account removes its own, possibly user-controlled tree.
    # Root only removes the now-empty directory entry in the protected parent.
    /usr/bin/sudo -u "$account" /bin/sh -c '
      for item in "$1"/* "$1"/.[!.]* "$1"/..?*; do
        [ -e "$item" ] || [ -L "$item" ] || continue
        /bin/rm -rf "$item"
      done
    ' sh "$desktop_profile"
    /bin/rmdir "$desktop_profile"
  fi
  /usr/bin/sudo -u "$account" /bin/rm -rf "$home/Sovrel-Recovery-Kit"
  printf 'Removed application, local configuration, cache and keys. Remote backups remain.\n'
else
  printf 'Removed application. Local configuration and keys remain.\n'
fi
