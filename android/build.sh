#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/.." && pwd)"
BUILD="$DIR/build"
SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Android/Sdk}}"

BT_VERSION="$(ls -1 "$SDK/build-tools" | sort -V | tail -n 1)"
BT="$SDK/build-tools/$BT_VERSION"
PLATFORM="$(ls -1 "$SDK/platforms" | grep '^android-' | sort -V | tail -n 1)"
ANDROID_JAR="$SDK/platforms/$PLATFORM/android.jar"

echo "Build-tools: $BT_VERSION, Platform: $PLATFORM"

rm -rf "$BUILD"
mkdir -p "$BUILD/gen" "$BUILD/classes" "$BUILD/dex" "$BUILD/native/lib/arm64-v8a"

cp "$ROOT/server/libghmcp.so" "$BUILD/native/lib/arm64-v8a/libghmcp.so"
cp "$ROOT/server/libgh.so" "$BUILD/native/lib/arm64-v8a/libgh.so"
chmod 755 "$BUILD/native/lib/arm64-v8a/"*.so

"$BT/aapt2" compile --dir "$DIR/res" -o "$BUILD/res.zip"
"$BT/aapt2" link \
  -o "$BUILD/unaligned.apk" \
  -I "$ANDROID_JAR" \
  --manifest "$DIR/AndroidManifest.xml" \
  --java "$BUILD/gen" \
  "$BUILD/res.zip"

find "$DIR/src" "$BUILD/gen" -name "*.java" > "$BUILD/sources.txt"
javac -encoding UTF-8 -source 11 -target 11 -Xlint:-options \
  -classpath "$ANDROID_JAR" -d "$BUILD/classes" @"$BUILD/sources.txt"

find "$BUILD/classes" -name "*.class" > "$BUILD/classes.txt"
# shellcheck disable=SC2046
"$BT/d8" --min-api 28 --lib "$ANDROID_JAR" --output "$BUILD/dex" $(cat "$BUILD/classes.txt")

cp "$BUILD/unaligned.apk" "$BUILD/with-dex.apk"
(cd "$BUILD/dex" && zip -q -u "$BUILD/with-dex.apk" classes.dex)
(cd "$BUILD/native" && zip -q -u -0 "$BUILD/with-dex.apk" "lib/arm64-v8a/libghmcp.so" "lib/arm64-v8a/libgh.so")

"$BT/zipalign" -f -P 16 4 "$BUILD/with-dex.apk" "$BUILD/aligned.apk"

KEYSTORE="$BUILD/debug.keystore"
keytool -genkeypair -keystore "$KEYSTORE" -storepass android -alias debug \
  -keypass android -keyalg RSA -keysize 2048 -validity 10000 \
  -dname "CN=GHMCP,O=Egor,C=US" >/dev/null 2>&1

"$BT/apksigner" sign --ks "$KEYSTORE" --ks-key-alias debug \
  --ks-pass pass:android --key-pass pass:android \
  --out "$BUILD/gh-mcp-android-arm64.apk" "$BUILD/aligned.apk"
"$BT/apksigner" verify "$BUILD/gh-mcp-android-arm64.apk"

ls -lh "$BUILD/gh-mcp-android-arm64.apk"
