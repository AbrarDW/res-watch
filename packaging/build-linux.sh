#!/usr/bin/env bash
# Build the Linux release files into dist/: .deb, .rpm and .tar.gz for amd64 and arm64.
#   packaging/build-linux.sh 0.2.0          needs: go
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=${1:?usage: packaging/build-linux.sh VERSION}
NFPM=github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p dist
go run ./packaging/notices "$work/THIRD_PARTY_NOTICES.txt"

for arch in amd64 arm64; do
  dir="$work/$arch"; mkdir -p "$dir"
  GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/AbrarDW/res-watch.Version=$VERSION" -o "$dir/reswatch" ./cmd/reswatch
  cp LICENSE "$work/THIRD_PARTY_NOTICES.txt" "$dir/"
  chmod 755 "$dir/reswatch"; chmod 644 "$dir/LICENSE" "$dir/THIRD_PARTY_NOTICES.txt"
  tar -C "$dir" --owner=0 --group=0 -czf "dist/reswatch_${VERSION}_linux_${arch}.tar.gz" reswatch LICENSE THIRD_PARTY_NOTICES.txt
  for fmt in deb rpm; do
    # nfpm may need a newer Go than go.mod; setup-go sets GOTOOLCHAIN=local, which would refuse it
    GOTOOLCHAIN=auto VERSION="$VERSION" ARCH="$arch" DIR="$dir" go run "$NFPM" package \
      --config packaging/linux/nfpm.yaml --packager "$fmt" --target "dist/reswatch_${VERSION}_linux_${arch}.$fmt"
  done
done
ls -l dist
