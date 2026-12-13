#!/bin/sh
# Builds the installer's macOS app, for Apple Silicon and Intel, zipped:
#   scripts/build_installer_macos.sh 0.1.0  →  OpenQiara-Installer-macOS.zip
# Needs a Mac (the window is WebKit, through cgo). The app is signed ad hoc
# only: macOS asks to confirm the first opening.
set -eu
VERSION=${1:?version, e.g. 0.1.0}
APP="Installer OpenQiara.app"
OUT=$(mktemp -d)
trap 'rm -r "$OUT"' EXIT

for arch in arm64 amd64; do
    clang_arch=$arch
    [ "$arch" = amd64 ] && clang_arch=x86_64
    CGO_ENABLED=1 GOOS=darwin GOARCH=$arch CC="clang -arch $clang_arch" \
        CGO_CFLAGS="-mmacosx-version-min=11.0" CGO_LDFLAGS="-mmacosx-version-min=11.0" \
        go build -trimpath -ldflags="-s -w" -o "$OUT/installer-$arch" ./cmd/openqiara-installer
done

mkdir -p "$OUT/$APP/Contents/MacOS" "$OUT/$APP/Contents/Resources"
# icon.icns comes from icon.svg (magick, then iconutil), see the commit.
cp cmd/openqiara-installer/icon.icns "$OUT/$APP/Contents/Resources/"
lipo -create -output "$OUT/$APP/Contents/MacOS/openqiara-installer" "$OUT/installer-arm64" "$OUT/installer-amd64"
sed "s/__VERSION__/$VERSION/g" cmd/openqiara-installer/Info.plist > "$OUT/$APP/Contents/Info.plist"
codesign --force --deep --sign - "$OUT/$APP"
rm -f OpenQiara-Installer-macOS.zip
ditto -c -k --norsrc --noextattr --keepParent "$OUT/$APP" OpenQiara-Installer-macOS.zip
echo "OpenQiara-Installer-macOS.zip ($VERSION)"
