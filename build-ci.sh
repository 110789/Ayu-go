#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
APP_DIR="$PWD/app"
SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
BT="$SDK/build-tools/34.0.0"
ANDROID_JAR="$SDK/platforms/android-34/android.jar"
OUT="$PWD/out"
KEYSTORE="$PWD/ci.keystore"
KS_PASS="${KEYSTORE_PASSWORD:-android}"
KS_ALIAS="${KEY_ALIAS:-androiddebugkey}"

[ -x "$BT/aapt2" ] || { echo "missing aapt2: $BT"; exit 1; }
[ -f "$ANDROID_JAR" ] || { echo "missing android.jar: $ANDROID_JAR"; exit 1; }

# Build the daemon from source (no prebuilt binary in the repo anymore).
(cd src-pure/ayu/cmd/ayu && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$APP_DIR/src/main/assets/Ayu-go" .)
[ -f "$APP_DIR/src/main/assets/Ayu-go" ] || { echo "missing app/src/main/assets/Ayu-go"; exit 1; }

rm -rf "$OUT"
mkdir -p "$OUT/classes" "$OUT/dex" "$OUT/gen"

"$BT/aapt2" compile --dir "$APP_DIR/src/main/res" -o "$OUT/res.zip"
"$BT/aapt2" link -o "$OUT/app-unsigned.apk" -I "$ANDROID_JAR" \
    --manifest "$APP_DIR/src/main/AndroidManifest.xml" \
    -R "$OUT/res.zip" -A "$APP_DIR/src/main/assets" \
    --auto-add-overlay --java "$OUT/gen"

find "$APP_DIR/src/main/java" "$OUT/gen" -name '*.java' > "$OUT/sources.txt"
javac -encoding UTF-8 -cp "$ANDROID_JAR" -d "$OUT/classes" @"$OUT/sources.txt"
"$BT/d8" --min-api 26 --output "$OUT/dex" $(find "$OUT/classes" -name '*.class')
(cd "$OUT/dex" && zip -q -r ../app-unsigned.apk classes.dex)

if [ -n "${KEYSTORE_BASE64:-}" ]; then
    echo "$KEYSTORE_BASE64" | base64 -d > "$KEYSTORE"
else
    keytool -genkeypair -keystore "$KEYSTORE" -alias "$KS_ALIAS" \
        -storepass "$KS_PASS" -keypass "$KS_PASS" -keyalg RSA -keysize 2048 \
        -validity 10000 -dname "CN=Ayu-go, OU=native, O=ayu" >/dev/null 2>&1
fi
"$BT/zipalign" -f 4 "$OUT/app-unsigned.apk" "$OUT/Ayu-go-native.apk"
"$BT/apksigner" sign --ks "$KEYSTORE" --ks-pass "pass:$KS_PASS" \
    --key-pass "pass:$KS_PASS" --ks-key-alias "$KS_ALIAS" "$OUT/Ayu-go-native.apk"
"$BT/apksigner" verify --verbose "$OUT/Ayu-go-native.apk"
rm -f "$KEYSTORE"
ls -lh "$OUT/Ayu-go-native.apk"
