#!/bin/sh
set -eu
umask 077
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

fail() { printf 'sovrel install: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: ./install.sh [--config FILE] [--public-key FILE]
                    [--recovery-kit DIR] [--secret FILE]
                    [--aws-credentials FILE] [--init] [--recover] [--no-setup]

Install as root. New systemd installations start the agent at boot. Existing files
are kept. Without a supplied public key, a recovery kit is created at
/volume1/sovrel-admin/recovery-kit. Copy it off the NAS.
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
config_source="$package_dir/config.example.yaml"
[ ! -f "$package_dir/config.yaml" ] || config_source="$package_dir/config.yaml"
public_source=
secret_source=
credentials_source=
recovery_kit=/volume1/sovrel-admin/recovery-kit
do_init=0
auto_setup=1
explicit_config=0
recover_mode=0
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
    --no-setup) auto_setup=0; shift ;;
    -h|--help) usage; exit 0 ;;
    *) fail "Unknown option: $1" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || fail 'Run sudo ./install.sh.'
[ -x "$binary" ] || fail "Package is missing the executable sovrel binary."
regular "$config_source"
regular "$package_dir/uninstall.sh"
[ -z "$public_source" ] || regular "$public_source"
[ -z "$secret_source" ] || regular "$secret_source"
[ -z "$credentials_source" ] || regular "$credentials_source"

admin=/volume1/sovrel-admin
config_dest=$admin/config.yaml
public_dest=$admin/recovery-public.json
secret_dest=$admin/secret
credentials_dest=$admin/aws-credentials
vault_dest=$admin/vault.json
binary_dest=$admin/bin/sovrel
unit=/etc/systemd/system/sovrel-dsm.service
legacy_task=0
if [ -e "$admin/daemon-task.sh" ] || [ -e "$admin/backup-task.sh" ]; then
  legacy_task=1
fi
for target in "$admin" "$admin/bin" "$admin/cache" "$config_dest" "$public_dest" \
  "$secret_dest" "$credentials_dest" "$vault_dest" "$binary_dest" "$binary_dest.previous" \
  "$binary_dest.update-policy" "$admin/uninstall.sh" "$admin/backup-task.sh" "$admin/daemon-task.sh" "$admin/update-task.sh"; do
  no_link "$target"
done
if [ -e "$binary_dest.update-policy" ]; then regular "$binary_dest.update-policy"; fi
# Never elevate task scripts or a vault inherited from another account.
if [ -e "$admin" ]; then
  unsafe=$(find "$admin" -xdev \( ! -user root -o -type l -o -perm -0020 -o -perm -0002 \) -print -quit) ||
    fail "Could not check the existing installation."
  [ -z "$unsafe" ] || fail "An existing DSM installation is not root-private. Review its ownership and permissions before switching the task to root."
fi
if [ -e "$vault_dest" ]; then
  regular "$vault_dest"
  if [ ! -e "$config_dest" ] || [ ! -e "$secret_dest" ]; then
    [ "$recover_mode" -eq 1 ] || fail "Existing vault has missing config or secret. Reinstall with --recover and the original recovery kit."
  fi
else
  [ "$recover_mode" -eq 0 ] || fail "--recover requires an existing local vault."
fi
[ "$recover_mode" -eq 0 ] || [ "$do_init" -eq 0 ] || fail "--recover and --init cannot be combined."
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
[ "$(config_get cache_dir)" = "$admin/cache" ] || fail "Config must use cache_dir: $admin/cache"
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
    if [ -n "${AWS_ACCESS_KEY_ID:-}${AWS_SECRET_ACCESS_KEY:-}${AWS_SESSION_TOKEN:-}" ]; then
      [ -n "${AWS_ACCESS_KEY_ID:-}" ] && [ -n "${AWS_SECRET_ACCESS_KEY:-}" ] || fail "Incomplete static AWS credentials."
    elif [ -f "$credentials_dest" ] || [ -n "$credentials_source" ] || [ -n "${AWS_SHARED_CREDENTIALS_FILE:-}" ]; then
      fail "System agents cannot use shared AWS profiles. Configure S3 credentials in config.yaml before --init."
    else
      printf 'No static credentials. Initialization requires an EC2 instance role.\n'
    fi
  fi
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

mkdir -p "$admin/bin" "$admin/cache"
chmod 0700 "$admin" "$admin/bin" "$admin/cache"
if [ ! -e "$config_dest" ]; then
  if [ ! -e "$vault_dest" ]; then
    cp "$config_source" "$config_dest"
    chmod 0600 "$config_dest"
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
    printf 'Copy the recovery kit off the NAS and keep it private.\n'
  fi
  cp "$public_source" "$public_dest"
  chmod 0600 "$public_dest"
fi
if [ ! -e "$secret_dest" ]; then
  if [ -e "$vault_dest" ]; then
    : # The recovery assistant installs the new phrase.
  elif [ -n "$secret_source" ]; then
    cp "$secret_source" "$secret_dest"
    chmod 0600 "$secret_dest"
  else
    (set -C; head -c 32 /dev/urandom > "$secret_dest")
    chmod 0600 "$secret_dest"
  fi
else
  regular "$secret_dest"
  chmod 0600 "$secret_dest"
fi
if [ "$recover_mode" -eq 0 ] && [ "$secret_mode" = file ]; then
  [ "$(wc -c < "$secret_dest")" -eq 32 ] || fail "Installed secret must contain exactly 32 bytes."
fi
if [ -n "$credentials_source" ] && [ ! -e "$credentials_dest" ]; then
  cp "$credentials_source" "$credentials_dest"
  chmod 0600 "$credentials_dest"
elif [ -e "$credentials_dest" ]; then
  regular "$credentials_dest"
  chmod 0600 "$credentials_dest"
fi

cp "$binary" "$binary_dest.new.$$"
chmod 0755 "$binary_dest.new.$$"
if [ -e "$binary_dest" ]; then
  regular "$binary_dest"
  cp "$binary_dest" "$binary_dest.previous.new.$$"
  chmod 0755 "$binary_dest.previous.new.$$"
  mv -f "$binary_dest.previous.new.$$" "$binary_dest.previous"
fi
mv -f "$binary_dest.new.$$" "$binary_dest"
cp "$package_dir/uninstall.sh" "$admin/uninstall.sh"
chmod 0700 "$admin/uninstall.sh"
if [ ! -e "$admin/backup-task.sh" ]; then
  (set -C; cat > "$admin/backup-task.sh" <<'EOF'
#!/bin/sh
set -eu
umask 077
id_command=/bin/id
[ -x /usr/bin/id ] && id_command=/usr/bin/id
[ "$("$id_command" -u)" -eq 0 ] || { echo 'Select root in DSM Task Scheduler.' >&2; exit 1; }
exec /volume1/sovrel-admin/bin/sovrel --config /volume1/sovrel-admin/config.yaml backup --all
EOF
  )
  chmod 0700 "$admin/backup-task.sh"
else
  regular "$admin/backup-task.sh"
  printf 'Keeping existing scheduled task script: %s\n' "$admin/backup-task.sh"
fi
if [ ! -e "$admin/daemon-task.sh" ]; then
  (set -C; cat > "$admin/daemon-task.sh" <<'EOF'
#!/bin/sh
set -eu
umask 077
id_command=/bin/id
[ -x /usr/bin/id ] && id_command=/usr/bin/id
[ "$("$id_command" -u)" -eq 0 ] || { echo 'Select root in DSM Task Scheduler.' >&2; exit 1; }
exec /volume1/sovrel-admin/bin/sovrel --config /volume1/sovrel-admin/config.yaml daemon run
EOF
  )
  chmod 0700 "$admin/daemon-task.sh"
else
  regular "$admin/daemon-task.sh"
  printf 'Keeping existing daemon task script: %s\n' "$admin/daemon-task.sh"
fi

if [ "$(id -u)" -eq 0 ] && [ "$(stat -c %u "$admin")" = 0 ] && [ "$(stat -c %u "$admin/bin")" = 0 ]; then
  if [ ! -e "$binary_dest.update-policy" ]; then
    "$binary_dest" update --automatic-policy=stable
  fi
  if [ ! -e "$admin/update-task.sh" ]; then
    (set -C; cat > "$admin/update-task.sh" <<'EOF'
#!/bin/sh
set -eu
exec /volume1/sovrel-admin/bin/sovrel update --scheduled
EOF
    )
    chmod 0700 "$admin/update-task.sh"
  else
    regular "$admin/update-task.sh"
  fi
  printf 'In DSM Task Scheduler, run %s/update-task.sh daily as root.\n' "$admin"
fi

if [ "$do_init" -eq 1 ]; then
  "$binary_dest" --config "$config_dest" init
fi
printf 'Installed Sovrel at %s.\n' "$binary_dest"
if [ "$recover_mode" -eq 1 ]; then
  printf 'Recover the existing repository with: %s setup --recover --kit %s\n' "$binary_dest" "$recovery_kit"
  if [ "$auto_setup" -eq 1 ] && [ -t 0 ]; then
    "$binary_dest" setup --recover --kit "$recovery_kit"
  fi
  exit 0
fi
if [ "$do_init" -eq 0 ] && [ "$auto_setup" -eq 1 ] && [ "$explicit_config" -eq 0 ] &&
  [ ! -f "$vault_dest" ] && [ -t 0 ]; then
  if ! "$binary_dest" setup; then
    printf 'Installation is complete. Run %s setup to retry configuration.\n' "$binary_dest" >&2
  fi
fi
if [ "$do_init" -eq 0 ] && [ ! -f "$vault_dest" ]; then
  printf 'Initialize the repository as root:\n'
  printf '  %s --config %s init\n' "$binary_dest" "$config_dest"
fi
if [ -e "$config_dest.agent-disabled" ]; then
  printf 'Keeping the backup agent disabled.\n'
elif [ -d /run/systemd/system ] && [ -x /usr/bin/systemctl ] && [ -d /etc/systemd/system ] &&
  { [ "$legacy_task" -eq 0 ] || [ -e "$unit" ]; }; then
  if [ ! -e "$unit" ] || /usr/bin/systemctl is-enabled --quiet sovrel-dsm.service; then
    "$binary_dest" --config "$config_dest" agent enable
  else
    printf 'Keeping the DSM system service disabled. Run sudo %s agent enable to resume.\n' "$binary_dest"
  fi
elif [ -e "$unit" ]; then
  fail "Cannot check the installed DSM boot service. Check systemd before enabling another task."
else
  printf 'Automatic registration unavailable or legacy tasks detected. Check DSM Task Scheduler.\n'
  printf 'In DSM Task Scheduler, run %s/daemon-task.sh at boot as root.\n' "$admin"
  printf 'For a daily scheduled task instead, use %s/backup-task.sh. Enable only one.\n' "$admin"
  printf 'Remove the DSM scheduled task before running %s/uninstall.sh.\n' "$admin"
fi
