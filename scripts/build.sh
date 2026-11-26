#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_VERSION="$(tr -d '[:space:]' < "${ROOT}/VERSION")"
VERSION="${VERSION:-${BASE_VERSION}-dev}"
TARGETS=(
  "darwin/arm64"
  "windows/amd64"
  "linux/amd64"
  "linux/arm64"
)

cd "$ROOT"

for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  out_dir="dist/bin/${os}-${arch}"
  out_bin="${out_dir}/huddle"
  if [[ "$os" == "windows" ]]; then
    out_bin="${out_bin}.exe"
  fi
  mkdir -p "$out_dir"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -trimpath \
    -ldflags="-s -w -X github.com/DevriesL/huddle/internal/version.Version=${VERSION}" \
    -o "$out_bin" \
    ./cmd/huddle
  echo "built ${out_bin}"
done
