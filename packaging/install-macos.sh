#!/bin/sh
set -eu
umask 077

fail() { printf 'sovrel install: %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || fail 'Run this script with sudo.'
account=${SUDO_USER:-}
[ -n "$account" ] && [ "$account" != root ] || fail 'Run sudo from the account that will use Sovrel.'
id "$account" >/dev/null 2>&1 || fail 'The invoking account does not exist.'
home=$(dscl . -read "/Users/$account" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')
[ -n "$home" ] && [ -d "$home" ] || fail 'Cannot find the invoking account home directory.'
package_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
[ -f "$package_dir/sovrel" ] && [ -f "$package_dir/sovrel-gui" ] || fail 'The package must contain sovrel and sovrel-gui.'
admin='/Library/Application Support/Sovrel'
kit="$home/Sovrel-Recovery-Kit"
app='/Applications/Sovrel.app'
if [ -e "$admin/vault.json" ]; then
  [ -f "$admin/config.yaml" ] && [ -f "$admin/secret" ] && [ -f "$admin/recovery-public.json" ] || fail 'Existing vault is incomplete; recover it before reinstalling.'
fi
install -d -m 0700 -o "$account" "$admin" "$kit"
install -d -m 0755 "$app/Contents/MacOS"
install -m 0755 "$package_dir/sovrel" /usr/local/bin/sovrel
install -m 0755 "$package_dir/sovrel-gui" "$app/Contents/MacOS/Sovrel"
install -m 0644 "$package_dir/Info.plist" "$app/Contents/Info.plist"
install -m 0755 "$package_dir/uninstall.sh" /usr/local/sbin/sovrel-uninstall
if [ ! -e "$kit/private.json" ] && [ ! -e "$kit/public.json" ]; then
  /usr/local/bin/sovrel keygen --private "$kit/private.json" --public "$kit/public.json"
  chown "$account" "$kit/private.json" "$kit/public.json"
  chmod 0600 "$kit/private.json"
fi
[ -f "$kit/private.json" ] && [ -f "$kit/public.json" ] || fail 'Recovery kit is incomplete.'
if [ ! -e "$admin/recovery-public.json" ]; then
  install -m 0600 -o "$account" "$kit/public.json" "$admin/recovery-public.json"
fi
if [ ! -e "$admin/secret" ]; then
  head -c 32 /dev/urandom > "$admin/secret"
  chown "$account" "$admin/secret"
  chmod 0600 "$admin/secret"
fi
printf 'Installed Sovrel CLI and desktop app. The recovery key is at %s.\n' "$kit"
printf 'Copy the recovery kit off this Mac and keep it private.\n'
printf 'Starting first-time configuration...\n'
sudo -u "$account" /usr/local/bin/sovrel setup
