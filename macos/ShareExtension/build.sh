#!/bin/sh
# Called from macos/build.sh in its private staging directory. Never install.
set -eu
arch=$1
app=$2
stage=$3
mode=$4
extension="$app/Contents/PlugIns/TailShareShare.appex"
mkdir -p "$extension/Contents/MacOS"
cp ShareExtension/Info.plist "$extension/Contents/Info.plist"
plutil -lint "$extension/Contents/Info.plist"
xcrun swiftc -swift-version 5 -parse-as-library -O -application-extension \
    -module-name TailShareShare -target "$arch-apple-macosx13.0" \
    -sdk "$(xcrun --sdk macosx --show-sdk-path)" -Xlinker -e -Xlinker _NSExtensionMain \
    Sources/Language.swift Sources/SharedDraft.swift ShareExtension/ShareViewController.swift \
    -o "$extension/Contents/MacOS/TailShareShare"
lipo "$extension/Contents/MacOS/TailShareShare" -verify_arch "$arch"
[ "$mode" != check ] || exit 0

: "${TAILSHARE_TEAM_ID:?Set the Apple team identifier}"
: "${TAILSHARE_SIGN_IDENTITY:?Set a local signing identity for both targets}"
printf '%s\n' "$TAILSHARE_TEAM_ID" | LC_ALL=C grep -Eq '^[A-Z0-9]{10}$'
[ "${#TAILSHARE_TEAM_ID}" -eq 10 ] && [ "$TAILSHARE_SIGN_IDENTITY" != - ] || exit 2
group="$TAILSHARE_TEAM_ID.io.github.bropines.tailshare.mac"
for target in "$app" "$extension"; do
    plutil -insert TailShareGroup -string "$group" "$target/Contents/Info.plist"
done
for target in host extension; do
    ent="$stage/$target.entitlements"
    plutil -create xml1 "$ent"
    /usr/libexec/PlistBuddy -c 'Add :com.apple.security.application-groups array' \
        -c "Add :com.apple.security.application-groups:0 string $group" "$ent"
done
/usr/libexec/PlistBuddy -c 'Add :com.apple.security.app-sandbox bool true' "$stage/extension.entitlements"
codesign --force --options runtime --sign "$TAILSHARE_SIGN_IDENTITY" --entitlements "$stage/extension.entitlements" "$extension"
codesign --force --options runtime --sign "$TAILSHARE_SIGN_IDENTITY" "$app/Contents/Helpers/tailshare"
codesign --force --options runtime --sign "$TAILSHARE_SIGN_IDENTITY" --entitlements "$stage/host.entitlements" "$app"
for target in "$app" "$extension"; do
    codesign -dv "$target" 2>&1 | grep -Fx "TeamIdentifier=$TAILSHARE_TEAM_ID" >/dev/null
done
