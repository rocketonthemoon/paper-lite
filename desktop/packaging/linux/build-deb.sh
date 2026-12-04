#!/usr/bin/env bash
# Packages the Linux Wails binary as a .deb.
# Usage: build-deb.sh <version> <path-to-weft-binary> <output-dir>
# Runtime dependencies come from dpkg-shlibdeps, so they match the libraries
# the binary links against (GTK 3, WebKitGTK 4.1, ...) on the build distro.
set -euo pipefail

version="${1:?version}"
bin="${2:?binary}"
outdir="${3:?output dir}"
here="$(cd "$(dirname "$0")" && pwd)"
icon="$here/../../build/appicon.png"
arch="$(dpkg --print-architecture)"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
root="$work/root"

install -Dm755 "$bin" "$root/usr/bin/weft"
install -Dm644 "$here/weft.desktop" "$root/usr/share/applications/weft.desktop"
install -Dm644 "$icon" "$root/usr/share/pixmaps/weft.png"

# dpkg-shlibdeps needs a debian/control next to it to run.
mkdir -p "$work/debian"
printf 'Source: weft\n\nPackage: weft\nArchitecture: any\n' > "$work/debian/control"
depends="$(cd "$work" && dpkg-shlibdeps -O -e root/usr/bin/weft | sed -n 's/^shlibs:Depends=//p')"

[ -n "$depends" ] || { echo "dpkg-shlibdeps found no dependencies" >&2; exit 1; }

mkdir -p "$root/DEBIAN"
cat > "$root/DEBIAN/control" <<CONTROL
Package: weft
Version: $version
Section: graphics
Priority: optional
Architecture: $arch
Maintainer: Weft <noreply@weft.invalid>
Installed-Size: $(du -sk "$root/usr" | cut -f1)
Depends: ${depends}
Description: Self-hosted HTML/CSS design canvas with a live MCP server
 Weft is a desktop design canvas for HTML and CSS that exposes
 a live MCP server so agents can read and edit designs.
CONTROL

mkdir -p "$outdir"
out="$outdir/weft_${version}_${arch}.deb"
dpkg-deb --root-owner-group --build "$root" "$out"
echo "$out"
