#!/bin/sh
set -eu
export COPYFILE_DISABLE=1

[ "$#" -eq 4 ] || { printf 'Usage: %s AMD64_ARCHIVE ARM64_ARCHIVE RELEASE_LABEL PACKAGE_VERSION\n' "$0" >&2; exit 2; }
amd64_archive=$1
arm64_archive=$2
release_label=$3
package_version=$4
case "$release_label" in
  *[!A-Za-z0-9._-]*|'') printf 'Invalid release label.\n' >&2; exit 2 ;;
esac
case "$package_version" in
  *[!0-9.]*|'') printf 'Invalid package version.\n' >&2; exit 2 ;;
esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
mkdir -p "$work/amd64" "$work/arm64" "$work/resources" \
  "$work/root/Applications/Sovrel.app/Contents/MacOS" \
  "$work/root/Applications/Sovrel.app/Contents/Resources/en.lproj" \
  "$work/root/usr/local/bin" "$work/root/usr/local/sbin"
tar -xzf "$amd64_archive" -C "$work/amd64"
tar -xzf "$arm64_archive" -C "$work/arm64"
for arch in amd64 arm64; do
  [ -f "$work/$arch/sovrel" ] && [ -f "$work/$arch/sovrel-gui" ] || {
    printf 'Missing %s desktop binaries.\n' "$arch" >&2
    exit 1
  }
done
lipo -create "$work/amd64/sovrel" "$work/arm64/sovrel" -output "$work/root/usr/local/bin/sovrel"
lipo -create "$work/amd64/sovrel-gui" "$work/arm64/sovrel-gui" \
  -output "$work/root/Applications/Sovrel.app/Contents/MacOS/Sovrel"
for binary in "$work/root/usr/local/bin/sovrel" "$work/root/Applications/Sovrel.app/Contents/MacOS/Sovrel"; do
  lipo "$binary" -verify_arch x86_64
  lipo "$binary" -verify_arch arm64
done
chmod 0755 "$work/root/usr/local/bin/sovrel" "$work/root/Applications/Sovrel.app/Contents/MacOS/Sovrel"
install -m 0644 packaging/Info.plist "$work/root/Applications/Sovrel.app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Add :CFBundleShortVersionString string $package_version" \
  "$work/root/Applications/Sovrel.app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Add :CFBundleVersion string $package_version" \
  "$work/root/Applications/Sovrel.app/Contents/Info.plist"
# Keep the existing bundle filename so Finder can read its localized name.
install -m 0644 packaging/InfoPlist.strings \
  "$work/root/Applications/Sovrel.app/Contents/Resources/en.lproj/InfoPlist.strings"
install -m 0644 packaging/assets/Sovrel.icns \
  "$work/root/Applications/Sovrel.app/Contents/Resources/Sovrel.icns"
install -m 0755 packaging/install-macos.sh "$work/root/usr/local/sbin/sovrel-install"
install -m 0755 packaging/uninstall-macos.sh "$work/root/usr/local/sbin/sovrel-uninstall"
xattr -cr "$work/root"
output_dir=${SOVREL_DIST_DIR:-dist}
mkdir -p "$output_dir"
pkgbuild --root "$work/root" --ownership recommended --scripts packaging/macos-pkg-scripts \
  --identifier fr.crdf.sovrel --version "$package_version" --install-location / \
  "$work/SovrelComponent.pkg"

sed "s/@VERSION@/$package_version/g" packaging/macos-installer/welcome.rtf > "$work/resources/welcome.rtf"
install -m 0644 packaging/macos-installer/conclusion.rtf "$work/resources/conclusion.rtf"
install -m 0644 packaging/assets/Sovrel-setup-mac.png "$work/resources/Sovrel-setup-mac.png"
productbuild --distribution packaging/macos-installer/Distribution.xml --resources "$work/resources" \
  --package-path "$work" "$output_dir/sovrel-$release_label-setup-macos-universal.pkg"
