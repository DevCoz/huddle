#!/bin/sh
# Builds dist/huddle-<version>.zip: the huddle/ skill folder, without caches.
set -e
cd "$(dirname "$0")"
version=$(sed -n 's/^__version__ = "\(.*\)"/\1/p' huddle/lib/huddle/__init__.py)
plugin=$(sed -n 's/^version = "\(.*\)"/\1/p' huddle/herdr-plugin.toml)
if [ "$version" != "$plugin" ]; then
  echo "version mismatch: __init__.py says $version, herdr-plugin.toml says $plugin" >&2
  exit 1
fi
mkdir -p dist
rm -f "dist/huddle-$version.zip"
zip -qr "dist/huddle-$version.zip" huddle -x '*/__pycache__/*' '*.pyc' '*/.DS_Store'
echo "dist/huddle-$version.zip"
