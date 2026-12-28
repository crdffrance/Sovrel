#!/bin/sh
set -eu
umask 077
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

fail() { printf 'sovrel install: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: sudo ./install.sh [--config FILE] [--public-key FILE]
                         [--recovery-kit DIR] [--secret FILE]
                         [--aws-credentials FILE] [--init] [--enable-daemon]
                         [--enable-timer]
                         [--recover]
                         [--no-setup] [--desktop]

Existing configuration and secrets are kept. Without a supplied public key,
a root-only recovery kit is created at /root/sovrel-recovery-kit. Copy it
off this server. --init initializes the repository; --enable-daemon starts
automatic backups. --enable-timer keeps the older systemd timer available.
--desktop installs graphics and user session dependencies on Debian and Ubuntu.
EOF
}
regular() { [ -f "$1" ] && [ ! -L "$1" ] || fail "Expected a regular file: $1"; }
no_link() { [ ! -L "$1" ] || fail "Refusing symbolic link: $1"; }
check_match() {
  if [ -n "$1" ] && [ -e "$2" ] && ! cmp -s "$1" "$2"; then
    fail "Supplied file differs from installed file: $2"
  fi
}

package_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
binary="$package_dir/sovrel"
gui_binary="$package_dir/sovrel-gui"
config_source="$package_dir/config.example.yaml"
[ ! -f "$package_dir/config.yaml" ] || config_source="$package_dir/config.yaml"
public_source=
secret_source=
credentials_source=
recovery_kit=/root/sovrel-recovery-kit
do_init=0
enable_timer=0
enable_daemon=0
auto_setup=1
explicit_config=0
recover_mode=0
install_desktop_deps=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --config|--public-key|--recovery-kit|--secret|--aws-credentials)
      [ "$#" -ge 2 ] || fail "Missing value for $1"
      case "$1" in
        --config) config_source=$2; explicit_config=1 ;;
        --public-key) public_source=$2 ;;
        --recovery-kit) recovery_kit=$2 ;;
        --secret) secret_source=$2 ;;
        --aws-credentials) credentials_source=$2 ;;
      esac
      shift 2 ;;
    --init) do_init=1; shift ;;
    --recover) recover_mode=1; shift ;;
    --enable-timer) enable_timer=1; shift ;;
    --enable-daemon) enable_daemon=1; shift ;;
    --no-setup) auto_setup=0; shift ;;
    --desktop) install_desktop_deps=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) fail "Unknown option: $1" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || fail "Run as root, for example: sudo ./install.sh"
[ -x "$binary" ] || fail "Package is missing the executable sovrel binary."
[ -x "$gui_binary" ] || fail "Package is missing the native Sovrel desktop binary."
regular "$package_dir/desktop/sovrel.desktop"
regular "$package_dir/desktop/sovrel.png"
regular "$config_source"
regular "$package_dir/uninstall.sh"
regular "$package_dir/systemd/sovrel-backup.service"
regular "$package_dir/systemd/sovrel-backup.timer"
regular "$package_dir/systemd/sovrel-daemon.service"
[ "$enable_timer" -eq 0 ] || [ "$enable_daemon" -eq 0 ] || fail "Choose --enable-daemon or --enable-timer, not both."
[ -z "$public_source" ] || regular "$public_source"
[ -z "$secret_source" ] || regular "$secret_source"
[ -z "$credentials_source" ] || regular "$credentials_source"

config_dest=/etc/sovrel/config.yaml
public_dest=/etc/sovrel/recovery-public.json
secret_dest=/etc/sovrel/secret
credentials_dest=/etc/sovrel/aws-credentials
vault_dest=/var/lib/sovrel/vault.json
binary_dest=/usr/local/bin/sovrel
gui_dest=/usr/local/bin/sovrel-gui
desktop_seal_dest=$binary_dest.previous-seal.json
uninstall_dest=/usr/local/sbin/sovrel-uninstall
for target in /etc/sovrel /var/lib/sovrel "$config_dest" "$public_dest" \
  "$secret_dest" "$credentials_dest" "$vault_dest" "$binary_dest" "$binary_dest.previous" "$binary_dest.update-policy" "$gui_dest" "$desktop_seal_dest" "$uninstall_dest"; do
  no_link "$target"
done
if [ -e "$binary_dest.update-policy" ]; then
  regular "$binary_dest.update-policy"
fi
if [ -e "$vault_dest" ]; then
  regular "$vault_dest"
  if [ ! -e "$config_dest" ] || [ ! -e "$secret_dest" ]; then
    [ "$recover_mode" -eq 1 ] || fail "Existing vault has missing config or secret. Reinstall with --recover and the original recovery kit; do not initialize a new repository."
  fi
else
  [ "$recover_mode" -eq 0 ] || fail "--recover requires an existing local vault."
fi
[ "$recover_mode" -eq 0 ] || [ "$do_init" -eq 0 ] || fail "--recover and --init cannot be combined."
[ "$recover_mode" -eq 0 ] || { [ "$enable_timer" -eq 0 ] && [ "$enable_daemon" -eq 0 ]; } || fail "Enable automatic backups after recovery."
if [ "$recover_mode" -eq 1 ]; then
  case "$recovery_kit" in /*) ;; *) fail "--recovery-kit must be an absolute path." ;; esac
  regular "$recovery_kit/private.json"
  regular "$recovery_kit/public.json"
  regular "$recovery_kit/fingerprint.txt"
fi
effective_config=$config_source
if [ -e "$config_dest" ]; then
  regular "$config_dest"
  effective_config=$config_dest
fi
config_get() { "$binary" --config "$effective_config" config-get "$1"; }
if [ "$recover_mode" -eq 0 ]; then
[ "$(config_get cache_dir)" = /var/lib/sovrel/cache ] || fail "Config must use cache_dir: /var/lib/sovrel/cache"
[ "$(config_get local_vault)" = "$vault_dest" ] || fail "Config must use local_vault: $vault_dest"
[ "$(config_get secret_file)" = "$secret_dest" ] || fail "Config must use secret_file: $secret_dest"
[ "$(config_get recovery_public_key)" = "$public_dest" ] || fail "Config must use recovery_public_key: $public_dest"
secret_mode=$(config_get secret_mode)
case "$secret_mode" in file|phrase) ;; *) fail "Unsupported secret_mode: $secret_mode" ;; esac
if [ "$secret_mode" = phrase ] && [ ! -e "$secret_dest" ] && [ -z "$secret_source" ]; then
  fail "Passphrase mode requires --secret FILE."
fi
if [ "$secret_mode" = file ] && [ -n "$secret_source" ]; then
  [ "$(wc -c < "$secret_source")" -eq 32 ] || fail "The supplied secret must contain exactly 32 bytes."
fi
fi
if [ "$do_init" -eq 1 ]; then
  bucket=$(config_get repository_bucket)
  local_path=$(config_get repository_local_path)
  [ "$bucket" != change-me ] || fail "Edit the S3 bucket in config.yaml before --init."
  [ -n "$bucket" ] || [ -n "$local_path" ] || fail "Configure an S3 bucket or local repository before --init."
  if [ -n "$bucket" ] && [ "$(config_get repository_has_credentials)" != true ]; then
    if [ -d /var/lib/sovrel ] && [ "$(stat -c %U /var/lib/sovrel)" = sovrel ]; then
      [ -f "$credentials_dest" ] || [ -n "$credentials_source" ] || fail "Configure S3 credentials in config.yaml."
    elif [ -n "${AWS_ACCESS_KEY_ID:-}${AWS_SECRET_ACCESS_KEY:-}${AWS_SESSION_TOKEN:-}" ]; then
      [ -n "${AWS_ACCESS_KEY_ID:-}" ] && [ -n "${AWS_SECRET_ACCESS_KEY:-}" ] || fail "Incomplete static AWS credentials."
    elif [ -f "$credentials_dest" ] || [ -n "$credentials_source" ] || [ -n "${AWS_SHARED_CREDENTIALS_FILE:-}" ]; then
      fail "System agents cannot use shared AWS profiles. Configure S3 credentials in config.yaml before --init."
    else
      printf 'No static credentials. Initialization requires an EC2 instance role.\n'
    fi
  fi
fi
if [ "$enable_timer" -eq 1 ] || [ "$enable_daemon" -eq 1 ]; then
  if [ "$do_init" -eq 0 ] && [ ! -f "$vault_dest" ]; then
    fail "Use --init before enabling automatic backups on a new installation."
  fi
fi
if [ "$enable_timer" -eq 1 ] || [ "$enable_daemon" -eq 1 ]; then
  command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ] ||
    fail "An active systemd instance is required to enable automatic backups."
fi
if [ -e "$vault_dest" ] && [ ! -e "$public_dest" ]; then
  if [ -z "$public_source" ] && [ -e "$recovery_kit/public.json" ]; then
    public_source=$recovery_kit/public.json
  fi
  [ -n "$public_source" ] || fail "Existing vault needs its original public key; supply --public-key FILE or the recovery kit."
  regular "$public_source"
  "$binary" key-check --vault "$vault_dest" --public "$public_source" || fail "Recovery public key does not match the existing vault."
fi
check_match "$public_source" "$public_dest"
check_match "$secret_source" "$secret_dest"
check_match "$credentials_source" "$credentials_dest"

if [ "$install_desktop_deps" -eq 1 ]; then
  command -v apt-get >/dev/null 2>&1 || fail "--desktop requires apt-get. Install the OpenGL and Wayland runtime libraries for your distribution."
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends libgl1 libgl1-mesa-dri libwayland-client0 libxkbcommon0 libxrandr2 libxinerama1 libxcursor1 libxi6 libxxf86vm1 \
    dbus-user-session libpam-systemd xdg-utils
fi

if ! getent passwd sovrel >/dev/null; then
  useradd --system --user-group --home-dir /var/lib/sovrel --shell /usr/sbin/nologin sovrel
fi
getent group sovrel >/dev/null || fail "The sovrel group is missing."
install -d -m 0750 -o root -g sovrel /etc/sovrel
# Keep ownership on upgrades. A new root agent needs a private state tree.
if [ ! -e /var/lib/sovrel ]; then
  install -d -m 0700 -o root -g root /var/lib/sovrel
fi
chmod 0700 /var/lib/sovrel
state_owner=$(stat -c %U /var/lib/sovrel)
case "$state_owner" in
  root|sovrel) ;;
  *) fail 'Unexpected owner of /var/lib/sovrel. Review the existing installation.' ;;
esac
mkdir -p /usr/local/bin /usr/local/sbin /etc/systemd/system
if [ ! -e "$config_dest" ]; then
  if [ ! -e "$vault_dest" ]; then
    install -m 0640 -o root -g "$state_owner" "$config_source" "$config_dest"
  fi
else
  printf 'Keeping existing configuration: %s\n' "$config_dest"
fi

if [ ! -e "$public_dest" ]; then
  if [ -z "$public_source" ]; then
    case "$recovery_kit" in /*) ;; *) fail "--recovery-kit must be an absolute path." ;; esac
    no_link "$recovery_kit"
    mkdir -p "$recovery_kit"
    chmod 0700 "$recovery_kit"
    no_link "$recovery_kit/private.json"
    no_link "$recovery_kit/public.json"
    if [ -e "$recovery_kit/private.json" ] || [ -e "$recovery_kit/public.json" ]; then
      regular "$recovery_kit/private.json"
      regular "$recovery_kit/public.json"
    else
      "$binary" keygen --private "$recovery_kit/private.json" --public "$recovery_kit/public.json"
    fi
    public_source="$recovery_kit/public.json"
    printf 'Recovery private key: %s/private.json\n' "$recovery_kit"
    printf 'Copy the recovery kit off this server and keep it private.\n'
  fi
  install -m 0640 -o root -g sovrel "$public_source" "$public_dest"
fi

if [ ! -e "$secret_dest" ]; then
  if [ -e "$vault_dest" ]; then
    : # The recovery assistant will install a new phrase after verifying the kit.
  elif [ -n "$secret_source" ]; then
    install -m 0600 -o "$state_owner" -g "$state_owner" "$secret_source" "$secret_dest"
  else
    (set -C; head -c 32 /dev/urandom > "$secret_dest")
    chown "$state_owner:$state_owner" "$secret_dest"
    chmod 0600 "$secret_dest"
  fi
else
  regular "$secret_dest"
  chown "$state_owner:$state_owner" "$secret_dest"
  chmod 0600 "$secret_dest"
fi
if [ "$recover_mode" -eq 0 ] && [ "$secret_mode" = file ]; then
  [ "$(wc -c < "$secret_dest")" -eq 32 ] || fail "Installed secret must contain exactly 32 bytes."
fi
if [ -n "$credentials_source" ] && [ ! -e "$credentials_dest" ]; then
  install -m 0600 -o "$state_owner" -g "$state_owner" "$credentials_source" "$credentials_dest"
elif [ -e "$credentials_dest" ]; then
  regular "$credentials_dest"
  chown "$state_owner:$state_owner" "$credentials_dest"
  chmod 0600 "$credentials_dest"
fi

# A native package install replaces the pair outside the signed desktop
# updater. Its old rollback seal no longer proves the new installation state.
if [ -e "$desktop_seal_dest" ]; then regular "$desktop_seal_dest"; fi
rm -f "$desktop_seal_dest"
install -m 0755 "$binary" "$binary_dest.new.$$"
if [ -e "$binary_dest" ]; then
  regular "$binary_dest"
  install -m 0755 "$binary_dest" "$binary_dest.previous.new.$$"
  mv -f "$binary_dest.previous.new.$$" "$binary_dest.previous"
fi
mv -f "$binary_dest.new.$$" "$binary_dest"
install -m 0755 "$gui_binary" "$gui_dest.new.$$"
mv -f "$gui_dest.new.$$" "$gui_dest"
install -d -m 0755 /usr/local/share/applications /usr/local/share/icons/hicolor/1024x1024/apps
install -m 0644 "$package_dir/desktop/sovrel.desktop" /usr/local/share/applications/sovrel.desktop
install -m 0644 "$package_dir/desktop/sovrel.png" /usr/local/share/icons/hicolor/1024x1024/apps/sovrel.png
install -m 0755 "$package_dir/uninstall.sh" "$uninstall_dest"
# A personal plan runs as its numeric desktop UID, even before sign-in.
# Registration is requested by the GUI when enabling scheduled backups.
personal_unit=/etc/systemd/system/sovrel-personal@.service
no_link "$personal_unit"
if [ -e "$personal_unit" ]; then
  regular "$personal_unit"
  grep -Fxq '# Managed by Sovrel. Personal backup agent.' "$personal_unit" ||
    fail "Refusing to overwrite an unmanaged personal service."
fi
personal_tmp=$(mktemp /etc/systemd/system/.sovrel-personal.XXXXXXXX)
cat > "$personal_tmp" <<'UNIT'
# Managed by Sovrel. Personal backup agent.
[Unit]
Description=CRDF Sovrel personal backup agent for UID %i
Wants=network-online.target
After=network-online.target local-fs.target

[Service]
Type=simple
User=%i
UMask=0077
NoNewPrivileges=true
ExecCondition=/usr/bin/test %i -gt 0
ExecStart=/usr/local/bin/sovrel --config ${HOME}/.local/share/sovrel/config.yaml agent run --all
Restart=always
RestartSec=15s
TimeoutStopSec=180s

[Install]
WantedBy=multi-user.target
UNIT
chmod 0644 "$personal_tmp"
mv -f "$personal_tmp" "$personal_unit"
install -m 0644 "$package_dir/systemd/sovrel-backup.service" /etc/systemd/system/sovrel-backup.service
install -m 0644 "$package_dir/systemd/sovrel-backup.timer" /etc/systemd/system/sovrel-backup.timer
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  if [ ! -e "$binary_dest.update-policy" ]; then
    "$binary_dest" update --automatic-policy=stable
  fi
  for unit in sovrel-update.service sovrel-update.timer sovrel-update-request.service sovrel-update-request.path; do
    target="/etc/systemd/system/$unit"
    no_link "$target"
    if [ -e "$target" ]; then
      regular "$target"
      grep -q '^# Managed by Sovrel.$' "$target" || fail "An unmanaged unit already exists: $target"
    fi
  done
  install -m 0644 "$package_dir/systemd/sovrel-update.service" /etc/systemd/system/sovrel-update.service
  install -m 0644 "$package_dir/systemd/sovrel-update.timer" /etc/systemd/system/sovrel-update.timer
  install -m 0644 "$package_dir/systemd/sovrel-update-request.path" /etc/systemd/system/sovrel-update-request.path
  install -m 0644 "$package_dir/systemd/sovrel-update-request.service" /etc/systemd/system/sovrel-update-request.service
  systemctl daemon-reload
  systemctl enable --now sovrel-update.timer sovrel-update-request.path
fi

if [ "$do_init" -eq 1 ]; then
  if [ "$state_owner" = sovrel ] && [ -f "$credentials_dest" ]; then
    export AWS_SHARED_CREDENTIALS_FILE="$credentials_dest"
  fi
  if [ "$state_owner" = sovrel ]; then
    runuser -u sovrel -- "$binary_dest" --config "$config_dest" init
  else
    "$binary_dest" --config "$config_dest" init
  fi
fi
if [ "$enable_timer" -eq 1 ]; then
  if systemctl is-active --quiet sovrel-daemon.service; then
    fail "The agent is running. Disable it after active backups finish before switching to the legacy timer."
  fi
  systemctl disable sovrel-daemon.service >/dev/null 2>&1 || true
  systemctl enable --now sovrel-backup.timer
fi
if [ "$enable_daemon" -eq 1 ]; then
  "$binary_dest" --config "$config_dest" agent enable --user "$state_owner"
elif [ "$enable_timer" -eq 0 ] && [ "$recover_mode" -eq 0 ] && [ -d /run/systemd/system ] &&
  [ ! -e "$config_dest.agent-disabled" ] && [ ! -e /etc/systemd/system/sovrel-daemon.service ] &&
  ! systemctl is-enabled --quiet sovrel-backup.timer; then
  "$binary_dest" --config "$config_dest" agent enable --user "$state_owner"
elif [ "$enable_timer" -eq 0 ] && [ "$recover_mode" -eq 0 ] && [ -d /run/systemd/system ] &&
  [ ! -e "$config_dest.agent-disabled" ] && [ -e /etc/systemd/system/sovrel-daemon.service ] &&
  systemctl is-enabled --quiet sovrel-daemon.service; then
  # Update the account only after the current operation has drained. The
  # managed unit is refreshed now; systemd uses it on the next service start.
  "$binary_dest" --config "$config_dest" agent enable --user "$state_owner"
fi
if [ "$state_owner" = sovrel ]; then
  printf 'Existing Sovrel state is owned by the legacy service account. Automatic backups remain under sovrel until an administrator migrates the state to a root-only directory. Preview with sudo sovrel agent migrate.\n' >&2
fi
printf 'Installed Sovrel at %s.\n' "$binary_dest"
if [ "$recover_mode" -eq 1 ]; then
  printf 'Recover the existing repository with: sudo sovrel setup --recover --kit %s\n' "$recovery_kit"
  if [ "$auto_setup" -eq 1 ] && [ -t 0 ]; then
    "$binary_dest" setup --recover --kit "$recovery_kit"
  fi
  exit 0
fi
if [ "$do_init" -eq 0 ] && [ "$auto_setup" -eq 1 ] && [ "$explicit_config" -eq 0 ] &&
  [ ! -f "$vault_dest" ] && [ -t 0 ]; then
  if ! "$binary_dest" setup; then
    printf 'Installation is complete. Run sudo sovrel setup to retry configuration.\n' >&2
  fi
fi
if [ "$do_init" -eq 0 ] && [ ! -f "$vault_dest" ]; then
  printf 'Initialize the repository as the backup account:\n'
  if [ "$state_owner" = sovrel ] && [ -f "$credentials_dest" ]; then
    printf '  sudo -u sovrel env AWS_SHARED_CREDENTIALS_FILE=%s %s --config %s init\n' \
      "$credentials_dest" "$binary_dest" "$config_dest"
  else
    printf '  sudo -u %s %s --config %s init\n' "$state_owner" "$binary_dest" "$config_dest"
  fi
fi
printf 'Uninstall with: sudo sovrel uninstall\n'
