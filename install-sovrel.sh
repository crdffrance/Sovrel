#!/bin/bash
set -euo pipefail
umask 077
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

if (( EUID != 0 )); then
  printf 'Run this installer as root: sudo bash install-sovrel.sh\n' >&2
  exit 1
fi

if ! command -v curl >/dev/null 2>&1 ||
   ! command -v ssh-keygen >/dev/null 2>&1 ||
   [[ ! -f /etc/ssl/certs/ca-certificates.crt ]]; then
  command -v apt-get >/dev/null 2>&1 || {
    printf 'Debian with apt-get is required.\n' >&2
    exit 1
  }
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl openssh-client >/dev/null
fi

work_dir=$(mktemp -d)
trap 'rm -rf -- "$work_dir"' EXIT
release_url=https://github.com/crdffrance/Sovrel/releases/latest/download

curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 \
  --connect-timeout 10 --max-time 120 \
  "$release_url/install-debian.sh" -o "$work_dir/install-debian.sh"
curl --proto '=https' --proto-redir '=https' -fsSL --retry 3 \
  --connect-timeout 10 --max-time 120 \
  "$release_url/install-debian.sh.sig" -o "$work_dir/install-debian.sh.sig"

printf '%s\n' \
  'sovrel-release ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAOjsaV0ZCt0YJ2SPoXvaIjDKwIdUE7xQDOWlNV4qmvo' \
  > "$work_dir/allowed_signers"
if ! ssh-keygen -Y verify -f "$work_dir/allowed_signers" \
  -I sovrel-release -n file -s "$work_dir/install-debian.sh.sig" \
  < "$work_dir/install-debian.sh" >/dev/null; then
  printf 'The downloaded installer signature is invalid; nothing was installed.\n' >&2
  exit 1
fi

printf 'Installer signature verified. Installing Sovrel...\n'
recover_existing=0
if [[ -f /var/lib/sovrel/vault.json ]] &&
   { [[ ! -f /etc/sovrel/config.yaml ]] || [[ ! -f /etc/sovrel/secret ]]; }; then
  recover_existing=1
fi
if (( recover_existing )); then
  bash "$work_dir/install-debian.sh" --no-setup --recover
else
  bash "$work_dir/install-debian.sh" --no-setup
fi

if [[ -f /var/lib/sovrel/vault.json ]]; then
  if (( recover_existing )); then
    if ! (: </dev/tty) 2>/dev/null; then
      printf 'Sovrel is installed. Restore its original configuration with: sudo sovrel setup --recover\n' >&2
      exit 1
    fi
    printf 'Starting recovery of the existing repository...\n'
    /usr/local/bin/sovrel setup --recover </dev/tty
  else
    printf 'Sovrel is installed and already configured.\n'
  fi
  exit 0
fi

if ! (: </dev/tty) 2>/dev/null; then
  printf 'Sovrel is installed. Open an interactive terminal and run: sudo sovrel setup\n' >&2
  exit 1
fi

printf 'Starting first-time setup...\n'
/usr/local/bin/sovrel setup </dev/tty
if [[ ! -f /var/lib/sovrel/vault.json ]]; then
  printf 'Setup is unfinished. Resume it with: sudo sovrel setup\n' >&2
  exit 1
fi
