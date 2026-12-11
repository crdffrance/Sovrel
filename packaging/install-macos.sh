#!/bin/sh
set -eu
umask 077

fail() { printf 'sovrel install: %s\n' "$*" >&2; exit 1; }
no_setup=0
already_installed=0
for arg in "$@"; do
  case "$arg" in
    --no-setup) no_setup=1 ;;
    --already-installed) already_installed=1 ;;
    *) fail "Unknown option: $arg" ;;
  esac
done
[ "$(id -u)" -eq 0 ] || fail 'Run this script with sudo.'
account=${SUDO_USER:-}
[ -n "$account" ] && [ "$account" != root ] || fail 'Run sudo from the account that will use Sovrel.'
id "$account" >/dev/null 2>&1 || fail 'The invoking account does not exist.'
home=$(dscl . -read "/Users/$account" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')
[ -n "$home" ] && [ -d "$home" ] || fail 'Cannot find the invoking account home directory.'
package_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ "$already_installed" -eq 0 ]; then
  [ -f "$package_dir/sovrel" ] && [ -f "$package_dir/sovrel-gui" ] || fail 'The package must contain sovrel and sovrel-gui.'
fi
admin='/Library/Application Support/Sovrel'
kit="$home/Sovrel-Recovery-Kit"
app='/Applications/Sovrel.app'
existing_vault=0
recover=0
if [ -e "$admin/vault.json" ]; then
  existing_vault=1
  [ -f "$admin/config.yaml" ] && [ -f "$admin/secret" ] && [ -f "$admin/recovery-public.json" ] || recover=1
fi
install -d -m 0700 -o "$account" "$admin" "$kit"
install -d -m 0755 "$app" "$app/Contents" "$app/Contents/MacOS"
install -d -m 0755 /usr/local/bin /usr/local/sbin
if [ "$already_installed" -eq 0 ]; then
  install -m 0755 "$package_dir/sovrel" /usr/local/bin/sovrel
  install -m 0755 "$package_dir/sovrel-gui" "$app/Contents/MacOS/Sovrel"
  install -m 0644 "$package_dir/Info.plist" "$app/Contents/Info.plist"
  if [ -f "$package_dir/InfoPlist.strings" ]; then
    install -d -m 0755 "$app/Contents/Resources/en.lproj"
    install -m 0644 "$package_dir/InfoPlist.strings" "$app/Contents/Resources/en.lproj/InfoPlist.strings"
  fi
  if [ -f "$package_dir/Sovrel.icns" ]; then
    install -d -m 0755 "$app/Contents/Resources"
    install -m 0644 "$package_dir/Sovrel.icns" "$app/Contents/Resources/Sovrel.icns"
  fi
  install -m 0755 "$package_dir/uninstall.sh" /usr/local/sbin/sovrel-uninstall
else
  [ -x /usr/local/bin/sovrel ] && [ -x "$app/Contents/MacOS/Sovrel" ] &&
    [ -x /usr/local/sbin/sovrel-uninstall ] || fail 'The installed package is incomplete.'
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$kit/private.json" ] && [ ! -e "$kit/public.json" ]; then
  /usr/local/bin/sovrel keygen --private "$kit/private.json" --public "$kit/public.json"
  chown "$account" "$kit/private.json" "$kit/public.json"
  chmod 0600 "$kit/private.json"
fi
if [ "$existing_vault" -eq 0 ]; then
  [ -f "$kit/private.json" ] && [ -f "$kit/public.json" ] || fail 'Recovery kit is incomplete.'
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$admin/recovery-public.json" ]; then
  install -m 0600 -o "$account" "$kit/public.json" "$admin/recovery-public.json"
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$admin/secret" ]; then
  head -c 32 /dev/urandom > "$admin/secret"
  chown "$account" "$admin/secret"
  chmod 0600 "$admin/secret"
fi
printf 'Installed the CRDF Sovrel desktop app and CLI. The recovery kit path is %s.\n' "$kit"
if [ "$recover" -eq 1 ]; then
  printf 'Existing vault detected with missing local setup. Open CRDF Sovrel and choose Recover, or run sovrel setup --recover with the original kit.\n'
  exit 0
fi
if [ "$existing_vault" -eq 1 ]; then
  printf 'Existing repository retained; no new recovery key was generated.\n'
  [ -f "$kit/private.json" ] && [ -f "$kit/public.json" ] || printf 'The original recovery kit is missing at this path; keep your external copy safe.\n'
  exit 0
fi
printf 'Copy the recovery kit off this Mac and keep it private.\n'
if [ "$no_setup" -eq 1 ]; then
  printf 'Run sovrel setup or open CRDF Sovrel to finish configuration.\n'
  exit 0
fi
printf 'Starting first-time configuration...\n'
sudo -u "$account" /usr/local/bin/sovrel setup
