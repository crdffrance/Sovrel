#!/bin/sh
set -eu
umask 077
PATH=/usr/bin:/bin:/usr/sbin:/sbin
export PATH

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
protected='/Library/Application Support/Sovrel-System'
cli="$protected/bin/sovrel"
publisher="$protected/bin/sovrel-publish"
app="$protected/Sovrel.app"
if [ "$already_installed" -eq 0 ]; then
  trusted_cli=$package_dir/sovrel
else
  trusted_cli=${SOVREL_INSTALL_CLI:-$cli}
fi
if [ "$already_installed" -eq 0 ]; then
  [ -f "$package_dir/sovrel" ] && [ -f "$package_dir/sovrel-gui" ] &&
    [ -f "$package_dir/sovrel-publish" ] || fail 'The package must contain Sovrel CLI, desktop and publisher binaries.'
fi
admin='/Library/Application Support/Sovrel'
kit="$home/Sovrel-Recovery-Kit"
account_uid=$(id -u "$account")
if [ -e "$admin" ] || [ -L "$admin" ]; then
  [ ! -L "$admin" ] && [ -d "$admin" ] &&
    [ "$(stat -f %u "$admin")" = "$account_uid" ] ||
    fail 'The existing desktop profile belongs to another account or is not a directory.'
fi
existing_vault=0
recover=0
if [ -e "$admin/vault.json" ]; then
  existing_vault=1
  [ -f "$admin/config.yaml" ] && [ -f "$admin/secret" ] && [ -f "$admin/recovery-public.json" ] || recover=1
fi
install -d -m 0700 -o "$account" "$admin"
# The recovery kit is in a desktop-owned home. Perform every operation in
# that home and in the desktop profile as the desktop account, so a planted
# link cannot make the privileged installer read or overwrite a system file.
/usr/bin/sudo -u "$account" /bin/mkdir -p "$kit"
/usr/bin/sudo -u "$account" /bin/chmod 0700 "$kit"
user_cli_dir=$(mktemp -d /private/tmp/sovrel-installer.XXXXXX)
staged=
trap 'rm -rf "$user_cli_dir"; if [ -n "$staged" ]; then rm -f "$staged"; fi' 0 HUP INT TERM
chmod 0755 "$user_cli_dir"
install -m 0755 "$trusted_cli" "$user_cli_dir/sovrel"
user_cli=$user_cli_dir/sovrel
# The protected payload is never installed through the group-writable
# /Applications directory or a Homebrew-controlled /usr/local directory.
guard_existing_payload() {
  path=$1
  if [ -e "$path" ] || [ -L "$path" ]; then
    [ ! -L "$path" ] && [ "$(stat -f %u "$path")" = 0 ] || fail "Untrusted installed path: $path"
    mode=$(stat -f %Lp "$path")
    [ "$((0$mode & 022))" -eq 0 ] || fail "Writable installed path: $path"
    [ "$(LC_ALL=C /bin/ls -lde "$path" | /usr/bin/wc -l | /usr/bin/tr -d ' ')" = 1 ] ||
      fail "Extended ACL on installed path: $path"
  fi
}
for path in /Library '/Library/Application Support' "$protected" "$protected/bin" \
  "$app" "$app/Contents" "$app/Contents/MacOS" "$app/Contents/Resources" \
  "$app/Contents/Resources/en.lproj" "$cli" "$publisher" \
  "$protected/bin/sovrel-install" "$protected/bin/sovrel-uninstall" \
  "$app/Contents/MacOS/Sovrel" "$app/Contents/Info.plist" \
  "$app/Contents/Resources/Sovrel.icns" \
  "$app/Contents/Resources/en.lproj/InfoPlist.strings"; do
  guard_existing_payload "$path"
done
install -d -m 0755 "$protected" "$protected/bin" "$app" "$app/Contents" "$app/Contents/MacOS"
if [ "$already_installed" -eq 0 ]; then
  install -m 0755 "$package_dir/sovrel" "$cli"
  install -m 0755 "$package_dir/sovrel-publish" "$publisher"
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
  install -m 0755 "$package_dir/install.sh" "$protected/bin/sovrel-install"
  install -m 0755 "$package_dir/uninstall.sh" "$protected/bin/sovrel-uninstall"
else
  [ -x "$cli" ] && [ -x "$publisher" ] && [ -x "$app/Contents/MacOS/Sovrel" ] &&
    [ -x "$protected/bin/sovrel-uninstall" ] || fail 'The installed package is incomplete.'
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$kit/private.json" ] && [ ! -e "$kit/public.json" ]; then
  /usr/bin/sudo -u "$account" "$user_cli" keygen --private "$kit/private.json" --public "$kit/public.json"
  /usr/bin/sudo -u "$account" /bin/chmod 0600 "$kit/private.json"
fi
if [ "$existing_vault" -eq 0 ]; then
  [ -f "$kit/private.json" ] && [ -f "$kit/public.json" ] || fail 'Recovery kit is incomplete.'
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$admin/recovery-public.json" ]; then
  /usr/bin/sudo -u "$account" /usr/bin/install -m 0600 "$kit/public.json" "$admin/recovery-public.json"
fi
if [ "$existing_vault" -eq 0 ] && [ ! -e "$admin/secret" ]; then
  /usr/bin/sudo -u "$account" /bin/sh -c \
    'umask 077; /usr/bin/head -c 32 /dev/urandom > "$1"' sh "$admin/secret"
  /usr/bin/sudo -u "$account" /bin/chmod 0600 "$admin/secret"
fi
updater_plist=/Library/LaunchDaemons/com.sovrel.update.plist
# Persistent root jobs only execute binaries beneath the protected system
# directory. Presentation links are never executable targets for these jobs.
protected_root_path() {
  path=$1
  [ ! -L "$path" ] && [ "$(stat -f %u "$path")" = 0 ] || return 1
  mode=$(stat -f %Lp "$path")
  [ "$((0$mode & 022))" -eq 0 ] || return 1
  [ "$(LC_ALL=C /bin/ls -lde "$path" | /usr/bin/wc -l | /usr/bin/tr -d ' ')" = 1 ]
}
protected_cli_path() {
  for path in /Library '/Library/Application Support' "$protected" "$protected/bin" "$cli" "$publisher"; do
    protected_root_path "$path" || return 1
  done
}
protected_desktop_path() {
  for path in "$app" "$app/Contents" "$app/Contents/MacOS" \
    "$app/Contents/MacOS/Sovrel" "$app/Contents/Info.plist"; do
    protected_root_path "$path" || return 1
  done
}
# Only replace a previous Sovrel updater. A symlink, writable plist, ACL, or
# unrelated job at this label must never become a root launchd program.
stop_managed_updater() {
  if /bin/launchctl print system/com.sovrel.update >/dev/null 2>&1; then
    /bin/launchctl bootout system/com.sovrel.update
  fi
}
reject_updater() {
  stop_managed_updater || true
  fail "$1"
}
check_managed_updater() {
  for path in /Library /Library/LaunchDaemons; do
    protected_root_path "$path" && [ -d "$path" ] ||
      reject_updater "Untrusted updater directory: $path"
  done
  if [ -e "$updater_plist" ] || [ -L "$updater_plist" ]; then
    protected_root_path "$updater_plist" && [ -f "$updater_plist" ] ||
      reject_updater "Untrusted updater configuration: $updater_plist"
    [ "$(/usr/libexec/PlistBuddy -c 'Print :Label' "$updater_plist" 2>/dev/null)" = com.sovrel.update ] ||
      reject_updater "Unexpected updater label: $updater_plist"
    if ! /usr/bin/grep -Fq 'exec /usr/local/bin/sovrel update --scheduled' "$updater_plist" &&
       ! /usr/bin/grep -Fq "exec '$cli' update --scheduled" "$updater_plist"; then
      reject_updater "Unexpected updater configuration: $updater_plist"
    fi
  elif /bin/launchctl print system/com.sovrel.update >/dev/null 2>&1; then
    reject_updater 'An updater is loaded without a managed Sovrel configuration.'
  fi
}
check_managed_updater
if protected_cli_path; then
  protected_desktop_path || fail 'The protected desktop bundle is not administrator-owned.'
  "$publisher"
  # The package payload replaces the desktop pair outside the signed updater.
  # Never reuse a rollback seal from the previous package installation.
  rm -f "$cli.previous-seal.json"
  system_config=/private/var/root/Sovrel/config.yaml
  if [ ! -e "$system_config.agent-disabled" ]; then
    "$cli" --config "$system_config" agent enable --user root
  fi
  if [ ! -e "$cli.update-policy" ]; then
    "$cli" update --automatic-policy=stable
  fi
  staged=$(mktemp /Library/LaunchDaemons/.sovrel-update.XXXXXX)
  cat > "$staged" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>com.sovrel.update</string>
<key>ProgramArguments</key><array><string>/bin/sh</string><string>-c</string>
<string>
for path in /Library '/Library/Application Support' \
  '/Library/Application Support/Sovrel-System' \
  '/Library/Application Support/Sovrel-System/bin' \
  '/Library/Application Support/Sovrel-System/bin/sovrel' \
  '/Library/Application Support/Sovrel-System/Sovrel.app' \
  '/Library/Application Support/Sovrel-System/Sovrel.app/Contents' \
  '/Library/Application Support/Sovrel-System/Sovrel.app/Contents/MacOS' \
  '/Library/Application Support/Sovrel-System/Sovrel.app/Contents/MacOS/Sovrel' \
  '/Library/Application Support/Sovrel-System/Sovrel.app/Contents/Info.plist'; do
  [ ! -L "$path" ] &amp;&amp; [ "$(/usr/bin/stat -f %u "$path")" = 0 ] || exit 1
  mode=$(/usr/bin/stat -f %Lp "$path")
  [ "$((0$mode &amp; 022))" -eq 0 ] || exit 1
  [ "$(LC_ALL=C /bin/ls -lde "$path" | /usr/bin/wc -l | /usr/bin/tr -d ' ')" = 1 ] || exit 1
done
exec '/Library/Application Support/Sovrel-System/bin/sovrel' update --scheduled
</string></array>
<key>RunAtLoad</key><true/>
<key>StartInterval</key><integer>86400</integer>
<key>ExitTimeOut</key><integer>180</integer>
</dict></plist>
EOF
  /usr/bin/plutil -lint "$staged"
  chmod 0644 "$staged"
  # launchd keeps the old job in memory until bootout. Replace the plist
  # atomically and bootstrap the new guard on every package upgrade.
  stop_managed_updater
  mv -f "$staged" "$updater_plist"
  staged=
  /bin/launchctl bootstrap system "$updater_plist"
else
  stop_managed_updater
  [ ! -e "$updater_plist" ] || rm -f "$updater_plist"
  fail 'The root agent and system updater require the protected Sovrel installation.'
fi
printf 'Installed the CRDF Sovrel desktop app and CLI. The recovery kit path is %s.\n' "$kit"
if [ "$recover" -eq 1 ]; then
  printf 'Existing vault detected with missing local setup. Open CRDF Sovrel and choose Recover, or run sovrel setup --recover with the original kit.\n'
  exit 0
fi
if [ ! -e "$admin/config.yaml.agent-disabled" ] &&
  { [ ! -e /Library/LaunchDaemons/com.sovrel.agent.plist ] ||
    ! /bin/launchctl print system/com.sovrel.agent >/dev/null 2>&1; }; then
  # Registration needs root, while the service itself runs as the owner of
  # this desktop profile. Never run its user-writable plans as root.
  "$cli" --config "$admin/config.yaml" agent enable --user "$account"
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
/usr/bin/sudo -u "$account" "$user_cli" setup
