#!/bin/sh
set -eu
umask 077
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH

fail() { printf 'sovrel online install: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Usage: sudo sh install-debian.sh [Linux installer options]

Downloads the latest stable Debian archive, verifies its signed SHA-256
checksum, then runs the bundled installer. Pass --config FILE and --init to
set up a configured repository immediately.
EOF
}
if [ "${1:-}" = --help ] || [ "${1:-}" = -h ]; then
  usage
  exit 0
fi
[ "$(id -u)" -eq 0 ] || fail 'Run as root, for example with sudo.'
if ! command -v ssh-keygen >/dev/null 2>&1; then
  command -v apt-get >/dev/null 2>&1 || fail 'Install openssh-client before continuing.'
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates openssh-client
fi
for tool in curl ssh-keygen sha256sum tar awk grep sed uname mktemp; do
  command -v "$tool" >/dev/null 2>&1 || fail "Missing $tool. Install curl, openssh-client and ca-certificates."
done

case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail 'Only amd64 and arm64 are supported.' ;;
esac

work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT HUP INT TERM
api=https://api.github.com/repos/crdffrance/Sovrel/releases/latest
curl -fsSL --retry 3 --connect-timeout 10 --max-time 60 "$api" -o "$work_dir/latest.json"
tag=$(sed -n 's/^[[:space:]]*"tag_name": "\(v[^"[:space:]]*\)".*/\1/p' "$work_dir/latest.json")
[ "$(printf '%s\n' "$tag" | wc -l)" -eq 1 ] || fail 'The latest release tag is ambiguous.'
printf '%s\n' "$tag" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' ||
  fail 'The latest release has an invalid stable version tag.'

base="https://github.com/crdffrance/Sovrel/releases/download/$tag"
archive="sovrel-$tag-linux-$arch.tar.gz"
for name in SHA256SUMS SHA256SUMS.sig "$archive"; do
  curl -fsSL --retry 3 --connect-timeout 10 --max-time 300 "$base/$name" -o "$work_dir/$name"
done

printf '%s\n' 'sovrel-release ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAOjsaV0ZCt0YJ2SPoXvaIjDKwIdUE7xQDOWlNV4qmvo' > "$work_dir/allowed_signers"
ssh-keygen -Y verify -f "$work_dir/allowed_signers" -I sovrel-release -n file \
  -s "$work_dir/SHA256SUMS.sig" < "$work_dir/SHA256SUMS" >/dev/null ||
  fail 'The release checksum signature is invalid.'

awk -v name="$archive" '$2 == name {print}' "$work_dir/SHA256SUMS" > "$work_dir/archive.sum"
[ "$(wc -l < "$work_dir/archive.sum")" -eq 1 ] || fail 'The archive checksum is missing or ambiguous.'
(cd "$work_dir" && sha256sum --check --status archive.sum) || fail 'The archive checksum is invalid.'

tar -xzf "$work_dir/$archive" -C "$work_dir"
installer="$work_dir/sovrel-$tag-linux-$arch/install.sh"
[ -f "$installer" ] && [ -x "$installer" ] || fail 'The signed archive has no executable installer.'
printf 'Installing Sovrel %s for %s.\n' "$tag" "$arch"
if [ -t 0 ]; then
  "$installer" "$@"
elif [ -c /dev/tty ] && ( : < /dev/tty ) 2>/dev/null; then
  "$installer" "$@" < /dev/tty
else
  "$installer" "$@"
fi
