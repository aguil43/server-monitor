#!/bin/sh
# Compila los ejecutables de Linux y Windows en dist/. Requiere Go (https://go.dev/dl).
set -eu
cd "$(dirname "$0")"
VERSION=${VERSION:-1.0.0}
for t in linux/amd64 linux/arm64 windows/amd64; do
  os=${t%/*} arch=${t#*/} ext=
  [ "$os" = windows ] && ext=.exe
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "dist/srvmon-$os-$arch$ext" .
done
