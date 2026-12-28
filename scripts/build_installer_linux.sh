#!/bin/sh
# Builds the installer for Linux (x64):
#   scripts/build_installer_linux.sh  →  OpenQiara-Installer-Linux.tar.gz
# Runs anywhere: without a window of its own (window_other.go), it needs no
# cgo, and one static binary suits every distribution. A tarball, because a
# browser's download loses the executable bit.
set -eu
DIR=OpenQiara-Installer-Linux
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" \
    -o "$DIR/openqiara-installer" ./cmd/openqiara-installer
# A Mac's tar would add its extended attributes, which Linux's warns about.
COPYFILE_DISABLE=1 tar --no-xattrs -czf "$DIR.tar.gz" -C "$DIR" openqiara-installer
echo "$DIR.tar.gz"
