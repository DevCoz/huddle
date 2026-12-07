#!/usr/bin/env bash
# Builds the three Rust release targets, compresses each binary into
# huddle/bin/<os>-<arch>/huddle.tar.xz, packages one zip per platform under
# dist/, prints a size table, and fails if any zip exceeds 524,288 bytes (512 KB).
set -euo pipefail

cd "$(dirname "$0")"
if [[ -d "$HOME/.cargo/bin" ]]; then
  export PATH="$HOME/.cargo/bin:$PATH"
fi

MAX_ZIP_BYTES=524288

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

# Format: "<rust-target>|<dist-slug>|<plat-dir>|<xz-mode>"
TARGETS=(
  "aarch64-apple-darwin|macos-arm64|darwin-arm64|arm64"
  "x86_64-unknown-linux-musl|linux-x64|linux-amd64|x64"
  "aarch64-unknown-linux-musl|linux-arm64|linux-arm64|arm64"
)

mkdir -p dist
STAGE_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/huddle-pkg.XXXXXX")
trap 'rm -rf "$STAGE_ROOT"' EXIT

file_size() {
  wc -c < "$1" | tr -d '[:space:]'
}

rows=()
failed=0

for spec in "${TARGETS[@]}"; do
  IFS='|' read -r target slug plat_dir xz_mode <<< "$spec"

  cargo build --release --target "$target"
  bin_src="target/${target}/release/huddle"
  raw_bytes=$(file_size "$bin_src")

  stage="${STAGE_ROOT}/${slug}"
  mkdir -p "${stage}/huddle/bin/${plat_dir}" "${stage}/huddle/references"

  # Copy skill docs, config, plugin manifest, and launchers (never caches or .DS_Store).
  cp huddle/SKILL.md huddle/README.md huddle/README.zh-CN.md huddle/agents.json huddle/herdr-plugin.toml "${stage}/huddle/"
  cp huddle/references/setup.md "${stage}/huddle/references/"
  # The Windows package and launcher are built by package-windows.py.
  cp -p huddle/bin/huddle "${stage}/huddle/bin/"

  # Pack binary as plain ustar tar inside xz.
  tar_src="${stage}/bin-src"
  mkdir -p "$tar_src"
  cp "$bin_src" "${tar_src}/huddle"
  chmod 0755 "${tar_src}/huddle"

  tar_xz="${stage}/huddle/bin/${plat_dir}/huddle.tar.xz"
  if [[ "$xz_mode" == "x64" ]]; then
    COPYFILE_DISABLE=1 tar --format=ustar --no-xattrs -cf - -C "$tar_src" huddle \
      | xz --x86 --lzma2=preset=9e,lc=4,lp=0,pb=0 > "$tar_xz"
  else
    COPYFILE_DISABLE=1 tar --format=ustar --no-xattrs -cf - -C "$tar_src" huddle \
      | xz --lzma2=preset=9e,lc=2,lp=2,pb=2 > "$tar_xz"
  fi
  xz_bytes=$(file_size "$tar_xz")

  zip_out="$(pwd)/dist/huddle-${version}-${slug}.zip"
  rm -f "$zip_out"
  (
    cd "$stage"
    zip -q -9 -X -r "$zip_out" huddle -x '*.xz'
    zip -q -0 -X "$zip_out" "huddle/bin/${plat_dir}/huddle.tar.xz"
  )
  zip_bytes=$(file_size "$zip_out")

  margin=$((MAX_ZIP_BYTES - zip_bytes))
  rows+=("$(printf '%-14s  %10d  %10d  %10d  %+10d' "$slug" "$raw_bytes" "$xz_bytes" "$zip_bytes" "$margin")")
  if (( zip_bytes > MAX_ZIP_BYTES )); then
    failed=1
  fi
done

printf '\n'
printf '%-14s  %10s  %10s  %10s  %10s\n' "PLATFORM" "RAW (B)" "TAR.XZ (B)" "ZIP (B)" "MARGIN (B)"
printf '%-14s  %10s  %10s  %10s  %10s\n' "--------------" "----------" "----------" "----------" "----------"
for row in "${rows[@]}"; do
  printf '%s\n' "$row"
done

printf '\n'
if (( failed != 0 )); then
  echo "FAIL: one or more zips exceed the 524,288-byte (512 KB) limit." >&2
  exit 1
fi
echo "OK: all release zips fit within 524,288 bytes (512 KB)."
