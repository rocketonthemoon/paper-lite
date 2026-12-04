#!/usr/bin/env bash
# Packages the macOS Wails .app bundle as a compressed .dmg with an
# Applications shortcut for drag-to-install.
# Usage: build-dmg.sh <version> <path-to-.app> <output-dir>
set -euo pipefail

version="${1:?version}"
app="${2:?app bundle}"
outdir="${3:?output dir}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
cp -R "$app" "$stage/Weft.app"
ln -s /Applications "$stage/Applications"

mkdir -p "$outdir"
out="$outdir/Weft_${version}_macos_universal.dmg"
hdiutil create -volname "Weft $version" -srcfolder "$stage" -fs HFS+ -format UDZO -ov "$out"
echo "$out"
