#!/bin/sh
# Builds the installer for Windows (x64, which Windows on ARM runs too):
#   scripts/build_installer_windows.sh 0.1.0  →  OpenQiara-Installer-Windows.exe
# Runs on Windows (Git Bash, the CI's) with a MinGW gcc, or elsewhere with
# CC/CXX set to a Windows cross compiler. The exe is not code-signed.
set -eu
VERSION=${1:?version, e.g. 0.1.0}
cd cmd/openqiara-installer
# Resources: the icon, and the manifest asking for administrator rights,
# which writing to a card's raw device needs on Windows.
go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --out rsrc \
    --icon icon-256.png --manifest gui --admin \
    --product-name "Installer OpenQiara" --file-description "Installer OpenQiara" \
    --product-version "$VERSION" --file-version "$VERSION"
cd ../..
GOOS=windows GOARCH=amd64 CGO_ENABLED=1 go build -trimpath \
    -ldflags="-s -w -H windowsgui" -o OpenQiara-Installer-Windows.exe ./cmd/openqiara-installer
rm cmd/openqiara-installer/rsrc_windows_amd64.syso
echo "OpenQiara-Installer-Windows.exe ($VERSION)"
