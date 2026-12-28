#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: build-release.sh VERSION ARCH [OUTPUT_DIR]}
arch=${2:?usage: build-release.sh VERSION ARCH [OUTPUT_DIR]}
output_dir=${3:-dist}

if [[ ! $version =~ ^(v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta)\.[0-9]+)?|main-[0-9a-f]{64})$ ]]; then
  echo "Invalid release version: $version" >&2
  exit 1
fi
case "$arch" in
  amd64|arm64) ;;
  *) echo "Unsupported architecture: $arch" >&2; exit 1 ;;
esac

repo_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
mkdir -p "$output_dir"
output_dir=$(cd "$output_dir" && pwd)
work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT
cd "$repo_dir"

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -trimpath \
  -ldflags="-s -w -X sovrel.local/sovrel/internal/app.Version=$version" \
  -o "$work_dir/sovrel" ./cmd/sovrel

if [[ $(go env GOHOSTARCH) != "$arch" || $(go env GOHOSTOS) != linux ]]; then
  echo "Build the native Linux desktop app on a Linux $arch runner." >&2
  exit 1
fi
CGO_ENABLED=1 GOOS=linux GOARCH="$arch" go build -mod=readonly -trimpath \
  -ldflags="-s -w -X sovrel.local/sovrel/internal/app.Version=$version" \
  -o "$work_dir/sovrel-gui" ./cmd/sovrel-gui

for platform in linux dsm; do
  package="sovrel-$version-$platform-$arch"
  stage="$work_dir/$package"
  mkdir -p "$stage"
  install -m 0755 "$work_dir/sovrel" "$stage/sovrel"
  install -m 0644 README.md "$stage/README.md"
  install -m 0644 LICENSE "$stage/LICENSE"
  mkdir -p "$stage/docs/screenshots" "$stage/packaging/assets"
  install -m 0644 docs/*.md "$stage/docs/"
  install -m 0644 docs/screenshots/*.png docs/screenshots/README.md "$stage/docs/screenshots/"
  install -m 0644 packaging/assets/Sovrel.png "$stage/packaging/assets/Sovrel.png"
  if [[ $platform == linux ]]; then
	install -m 0755 "$work_dir/sovrel-gui" "$stage/sovrel-gui"
	mkdir -p "$stage/desktop"
	install -m 0644 packaging/sovrel.desktop "$stage/desktop/sovrel.desktop"
	install -m 0644 packaging/assets/Sovrel.png "$stage/desktop/sovrel.png"
    install -m 0755 packaging/install-linux.sh "$stage/install.sh"
    install -m 0755 packaging/uninstall-linux.sh "$stage/uninstall.sh"
    install -m 0644 examples/debian.yaml "$stage/config.example.yaml"
    mkdir -p "$stage/systemd"
    install -m 0644 packaging/systemd/sovrel-backup.service packaging/systemd/sovrel-backup.timer \
      packaging/systemd/sovrel-update.service packaging/systemd/sovrel-update.timer packaging/systemd/sovrel-update-request.service packaging/systemd/sovrel-update-request.path internal/app/sovrel-daemon.service "$stage/systemd/"
  else
    install -m 0755 packaging/install-dsm.sh "$stage/install.sh"
    install -m 0755 packaging/uninstall-dsm.sh "$stage/uninstall.sh"
    install -m 0644 examples/dsm.yaml "$stage/config.example.yaml"
  fi
  tar -czf "$output_dir/$package.tar.gz" -C "$work_dir" "$package"
done
