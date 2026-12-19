#!/usr/bin/env bash
# Compile the actual historical codecs under separate import paths. All test
# messages contain synthetic data. Never copy a private console into this repo.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cp go.mod go.sum "$work/"
mkdir -p "$work/current"
cp internal/fleet/*.go "$work/current/"
cp tests/testdata/console_compat_test.go "$work/"
run_against() {
  local other=$1
  echo "Testing against $other"
  (cd "$work" && GOWORK=off go test -mod=readonly -count=1 -v .)
}
historical() {
  local rev=$1
  mkdir "$work/peer"
  git archive "$rev" internal/fleet | tar -xf - -C "$work/peer" --strip-components=2
  run_against "$rev"
  mv "$work/peer" "$work/$rev"
}
historical 6f780591558d1edd8e17ba3b3db66d99af10d1708f8e6cbd250810be14e77972 # v0.4.5
historical d37638d509288c919db528b8116c002c8e9cb25cd5761a9cdbaf6e96c0f28cf4 # v0.4.6
if [[ -n "${SOVREL_CONSOLE_SRC:-}" ]]; then
  mkdir "$work/peer"
  cp "$SOVREL_CONSOLE_SRC"/internal/fleet/*.go "$work/peer/"
  run_against 'local console'
fi
