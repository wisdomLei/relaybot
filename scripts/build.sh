#!/usr/bin/env sh
# Build RelayBot for the current OS.
# The Windows build remains build.ps1; this script is for macOS and Linux
# (and any POSIX shell with Go installed).
# The canonical development entry is scripts/Makefile; keep the go build flags
# below in sync with it.
# Plugins are not built here: their sources live in the sibling plugins
# repository and are installed as packages from the panel.
set -eu

# 本脚本位于 scripts/，先切到项目根目录，保证相对路径都指向仓库。
cd "$(dirname "$0")/.."

GO=${GO:-go}
OUT=${OUT:-dist}

build() {
    destination=$1
    package=$2
    mkdir -p "$(dirname "$destination")"
    echo "go build $package -> $destination"
    CGO_ENABLED=0 "$GO" build -trimpath -buildvcs=false -ldflags "-s -w" -o "$destination" "$package"
}

build "$OUT/relaybot" ./cmd/relaybot

echo "build complete: $OUT"
