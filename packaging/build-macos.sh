#!/usr/bin/env bash
# Build the macOS release files into dist/: a universal (Apple silicon + Intel) .pkg and .tar.gz.
#   packaging/build-macos.sh 0.2.0          needs: macOS with the command line tools, go
# The package is not signed or notarised (that needs a paid Apple Developer account).
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=${1:?usage: packaging/build-macos.sh VERSION}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
doc="$work/root/usr/local/share/doc/reswatch"
mkdir -p dist "$work/root/usr/local/bin" "$doc"
cp LICENSE "$doc/"
go run ./packaging/notices "$doc/THIRD_PARTY_NOTICES.txt"
chmod 644 "$doc"/*

for arch in amd64 arm64; do
  GOOS=darwin GOARCH=$arch CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/AbrarDW/res-watch.Version=$VERSION" -o "$work/reswatch-$arch" ./cmd/reswatch
done
bin="$work/root/usr/local/bin/reswatch"
lipo -create -output "$bin" "$work/reswatch-amd64" "$work/reswatch-arm64"
chmod 755 "$bin"
codesign --force --sign - "$bin"   # ad-hoc signature: Apple silicon refuses to run unsigned code

tar -czf "dist/reswatch_${VERSION}_macos_universal.tar.gz" \
  -C "$(dirname "$bin")" reswatch -C "$doc" LICENSE THIRD_PARTY_NOTICES.txt
pkgbuild --root "$work/root" --identifier dev.reswatch.pkg --version "$VERSION" --install-location / \
  "dist/reswatch_${VERSION}_macos_universal.pkg"
ls -l dist
