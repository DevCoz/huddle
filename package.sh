#!/usr/bin/env bash
# Builds the three Rust release targets and packages one zip per platform
# under dist/, with the binary at huddle/bin/<os>-<arch>/huddle, then prints
# their sizes.
set -euo pipefail

cd "$(dirname "$0")"
if [[ -d "$HOME/.cargo/bin" ]]; then
  export PATH="$HOME/.cargo/bin:$PATH"
fi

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

cargo_ver=$(sed -n 's/^version = "\(.*\)"/\1/p' Cargo.toml | head -n 1)
if [[ "$version" != "$cargo_ver" ]]; then
  echo "version mismatch: VERSION says $version, Cargo.toml says $cargo_ver" >&2
  exit 1
fi

if [[ ! -x huddle/bin/huddle ]]; then
  echo "huddle/bin/huddle launcher is missing or not executable" >&2
  exit 1
fi

# Format: "<rust-target>|<dist-slug>|<plat-dir>"
TARGETS=(
  "aarch64-apple-darwin|macos-arm64|darwin-arm64"
  "x86_64-unknown-linux-musl|linux-x64|linux-amd64"
  "aarch64-unknown-linux-musl|linux-arm64|linux-arm64"
)

mkdir -p dist
STAGE_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/huddle-pkg.XXXXXX")
trap 'rm -rf "$STAGE_ROOT"' EXIT

file_size() {
  wc -c < "$1" | tr -d '[:space:]'
}

rows=()

for spec in "${TARGETS[@]}"; do
  IFS='|' read -r target slug plat_dir <<< "$spec"

  cargo build --release --target "$target"
  bin_src="target/${target}/release/huddle"
  raw_bytes=$(file_size "$bin_src")

  stage="${STAGE_ROOT}/${slug}"
  mkdir -p "${stage}/huddle/bin/${plat_dir}" "${stage}/huddle/references"

  # Copy skill docs, config, plugin manifest, and launchers (never caches or .DS_Store).
  while IFS= read -r name; do
    mkdir -p "$(dirname "${stage}/huddle/${name}")"
    cp "huddle/${name}" "${stage}/huddle/${name}"
  done < package-files.txt
  # The Windows package and launcher are built by package-windows.py.
  cp -p huddle/bin/huddle "${stage}/huddle/bin/"

  cp "$bin_src" "${stage}/huddle/bin/${plat_dir}/huddle"
  chmod 0755 "${stage}/huddle/bin/${plat_dir}/huddle"

  zip_out="$(pwd)/dist/huddle-${version}-${slug}.zip"
  rm -f "$zip_out"
  (cd "$stage" && zip -q -9 -X -r "$zip_out" huddle)
  zip_bytes=$(file_size "$zip_out")
  rows+=("$(printf '%-14s  %10d  %10d' "$slug" "$raw_bytes" "$zip_bytes")")
done

printf '\n'
printf '%-14s  %10s  %10s\n' "PLATFORM" "BINARY (B)" "ZIP (B)"
printf '%-14s  %10s  %10s\n' "--------------" "----------" "----------"
for row in "${rows[@]}"; do
  printf '%s\n' "$row"
done
