#!/usr/bin/env bash
# Builds all four release binaries into huddle/bin/<os>-<arch>/ and packages
# dist/huddle-<version>.zip from the huddle/ skill folder, without caches.
set -euo pipefail

cd "$(dirname "$0")"

version=$(tr -d '[:space:]' < VERSION)
if [[ -z "$version" ]]; then
  echo "VERSION file is empty" >&2
  exit 1
fi

plugin=$(sed -n 's/^version = "\(.*\)"/\1/p' huddle/herdr-plugin.toml)
if [[ "$version" != "$plugin" ]]; then
  echo "version mismatch: VERSION says $version, huddle/herdr-plugin.toml says $plugin" >&2
  exit 1
fi

go_ver=$(sed -n 's/^var Version = "\(.*\)"/\1/p' internal/version/version.go)
if [[ "$version" != "$go_ver" ]]; then
  echo "version mismatch: VERSION says $version, internal/version/version.go says $go_ver" >&2
  exit 1
fi

if [[ ! -x huddle/bin/huddle ]]; then
  echo "huddle/bin/huddle launcher is missing or not executable" >&2
  exit 1
fi
if [[ ! -f huddle/bin/huddle.cmd ]]; then
  echo "huddle/bin/huddle.cmd launcher is missing" >&2
  exit 1
fi

TARGETS=(
  "darwin/arm64"
  "windows/amd64"
  "linux/amd64"
  "linux/arm64"
)

for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  out_dir="huddle/bin/${os}-${arch}"
  out_bin="${out_dir}/huddle"
  if [[ "$os" == "windows" ]]; then
    out_bin="${out_bin}.exe"
  fi
  mkdir -p "$out_dir"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -trimpath \
    -ldflags="-s -w -X github.com/DevriesL/huddle/internal/version.Version=${version}" \
    -o "$out_bin" \
    ./cmd/huddle
done

mkdir -p dist
rm -f "dist/huddle-${version}.zip"
zip -qr "dist/huddle-${version}.zip" huddle \
  -x '*/__pycache__/*' '*.pyc' '*/.DS_Store' '*.DS_Store'
echo "dist/huddle-${version}.zip"
