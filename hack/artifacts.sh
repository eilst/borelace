#!/usr/bin/env bash
set -euo pipefail
version=${1:?supply a version such as 0.1.0}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
mkdir -p dist
export CGO_ENABLED=0
for arch in amd64 arm64; do
  GOOS=linux GOARCH=$arch go build -buildvcs=false -trimpath -ldflags="-s -w" -o "dist/operator-linux-$arch" ./cmd/operator
  for os in linux darwin windows; do
    dest="dist/borelace-$os-$arch"
    if [[ $os == windows ]]; then dest+=.exe; fi
    GOOS=$os GOARCH=$arch go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$version" -o "$dest" ./cmd/borelace
  done
done
helm package charts/borelace --version "$version" --app-version "$version" --destination dist
