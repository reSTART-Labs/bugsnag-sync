#!/bin/bash
#
# Compila bugsnag-sync para cada plataforma en ./build:
#   ./make.sh                 (versión "dev")
#   VERSION=v1.0.0 ./make.sh
#
set -euo pipefail

version=${VERSION:-dev}
os_archs=(darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64)

rm -rf build && mkdir build
for os_arch in "${os_archs[@]}"; do
  goos=${os_arch%/*}
  goarch=${os_arch#*/}
  out="build/bugsnag-sync-${version}-${goos}-${goarch}"
  [ "$goos" = windows ] && out="$out.exe"
  echo "→ $out"
  CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch go build -trimpath \
    -ldflags "-s -w -X github.com/reSTART-Labs/bugsnag-sync/pkg/common.PackageVersion=${version}" \
    -o "$out" .
done
