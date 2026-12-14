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
protected="$work/root/Library/Application Support/Sovrel-System"
mkdir -p "$work/amd64" "$work/arm64" "$work/resources" "$work/scripts" \
  "$protected/bin" "$protected/Sovrel.app/Contents/MacOS" \
  "$protected/Sovrel.app/Contents/Resources/en.lproj"
tar -xzf "$amd64_archive" -C "$work/amd64"
tar -xzf "$arm64_archive" -C "$work/arm64"
for arch in amd64 arm64; do
  [ -f "$work/$arch/sovrel" ] && [ -f "$work/$arch/sovrel-gui" ] && [ -f "$work/$arch/sovrel-publish" ] || {
    printf 'Missing %s desktop binaries.\n' "$arch" >&2
    exit 1
  }
done
lipo -create "$work/amd64/sovrel" "$work/arm64/sovrel" -output "$protected/bin/sovrel"
lipo -create "$work/amd64/sovrel-gui" "$work/arm64/sovrel-gui" \
  -output "$protected/Sovrel.app/Contents/MacOS/Sovrel"
lipo -create "$work/amd64/sovrel-publish" "$work/arm64/sovrel-publish" \
  -output "$protected/bin/sovrel-publish"
for binary in "$protected/bin/sovrel" "$protected/Sovrel.app/Contents/MacOS/Sovrel" "$protected/bin/sovrel-publish"; do
  lipo "$binary" -verify_arch x86_64
  lipo "$binary" -verify_arch arm64
done
chmod 0755 "$protected/bin/sovrel" "$protected/Sovrel.app/Contents/MacOS/Sovrel" "$protected/bin/sovrel-publish"
install -m 0644 packaging/Info.plist "$protected/Sovrel.app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Add :CFBundleShortVersionString string $package_version" \
  "$protected/Sovrel.app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Add :CFBundleVersion string $package_version" \
  "$protected/Sovrel.app/Contents/Info.plist"
# Keep the existing bundle filename so Finder can read its localized name.
install -m 0644 packaging/InfoPlist.strings \
  "$protected/Sovrel.app/Contents/Resources/en.lproj/InfoPlist.strings"
install -m 0644 packaging/assets/Sovrel.icns \
  "$protected/Sovrel.app/Contents/Resources/Sovrel.icns"
install -m 0755 packaging/install-macos.sh "$protected/bin/sovrel-install"
install -m 0755 packaging/uninstall-macos.sh "$protected/bin/sovrel-uninstall"
install -m 0755 packaging/macos-pkg-scripts/preinstall "$work/scripts/preinstall"
install -m 0755 packaging/macos-pkg-scripts/postinstall "$work/scripts/postinstall"
install -m 0755 packaging/install-macos.sh "$work/scripts/sovrel-install"
install -m 0755 "$protected/bin/sovrel" "$work/scripts/sovrel"
xattr -cr "$work/root"
output_dir=${SOVREL_DIST_DIR:-dist}
mkdir -p "$output_dir"
# An older Sovrel package installed this bundle in /Applications. PackageKit
# otherwise relocates the new, protected bundle back over that old location,
# leaving the protected payload incomplete during an upgrade.
pkgbuild --analyze --root "$work/root" "$work/components.plist"
[ "$(/usr/libexec/PlistBuddy -c 'Print :0:RootRelativeBundlePath' "$work/components.plist")" = \
  'Library/Application Support/Sovrel-System/Sovrel.app' ] || {
    printf 'Unexpected macOS package bundle layout.\n' >&2
    exit 1
  }
if /usr/libexec/PlistBuddy -c 'Print :0:BundleIsRelocatable' "$work/components.plist" >/dev/null 2>&1; then
  /usr/libexec/PlistBuddy -c 'Set :0:BundleIsRelocatable false' "$work/components.plist"
else
  /usr/libexec/PlistBuddy -c 'Add :0:BundleIsRelocatable bool false' "$work/components.plist"
fi
pkgbuild --root "$work/root" --component-plist "$work/components.plist" \
  --ownership recommended --scripts "$work/scripts" \
  --identifier fr.crdf.sovrel --version "$package_version" --install-location / \
  "$work/SovrelComponent.pkg"
pkgutil --expand-full "$work/SovrelComponent.pkg" "$work/inspection"
test -f "$work/inspection/Scripts/preinstall" \
  && cmp -s packaging/macos-pkg-scripts/preinstall "$work/inspection/Scripts/preinstall" \
  && test -f "$work/inspection/Scripts/postinstall" \
  && cmp -s packaging/macos-pkg-scripts/postinstall "$work/inspection/Scripts/postinstall" \
  && cmp -s packaging/install-macos.sh "$work/inspection/Scripts/sovrel-install" \
  && cmp -s "$protected/bin/sovrel" "$work/inspection/Scripts/sovrel" \
  && test ! -e "$work/root/Applications" && test ! -e "$work/root/usr/local" || {
    printf 'macOS package is missing its trusted postinstall helper or CLI.\n' >&2
    exit 1
  }

sed "s/@VERSION@/$package_version/g" packaging/macos-installer/welcome.rtf > "$work/resources/welcome.rtf"
install -m 0644 packaging/macos-installer/conclusion.rtf "$work/resources/conclusion.rtf"
install -m 0644 packaging/assets/Sovrel-setup-mac.png "$work/resources/Sovrel-setup-mac.png"
productbuild --distribution packaging/macos-installer/Distribution.xml --resources "$work/resources" \
  --package-path "$work" "$output_dir/sovrel-$release_label-setup-macos-universal.pkg"
