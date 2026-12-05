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
[ -x "$BT/d8" ] || { echo "missing d8: $BT"; exit 1; }
[ -x "$BT/zipalign" ] || { echo "missing zipalign: $BT"; exit 1; }
[ -x "$BT/apksigner" ] || { echo "missing apksigner: $BT"; exit 1; }
command -v keytool >/dev/null 2>&1 || { echo "missing keytool"; exit 1; }
command -v zip >/dev/null 2>&1 || { echo "missing zip"; exit 1; }
command -v unzip >/dev/null 2>&1 || { echo "missing unzip"; exit 1; }
command -v javac >/dev/null 2>&1 || { echo "missing javac"; exit 1; }
[ -f "$ANDROID_JAR" ] || { echo "missing android.jar: $ANDROID_JAR"; exit 1; }
# 版本一致性（audit #7 A7-P2-20）：清单 / Java / Go / Makefile 四处版本必须一致，
# 不一致直接退出。Makefile 在 src-pure/ayu/Makefile。检查在 Go 构建之前，
# 版本不对时退出前不在 assets/ 里留下一个刚编好的二进制（与 build.sh 同序）。
MANIFEST_VER="$(grep -o 'android:versionName="[^"]*"' "$APP_DIR/src/main/AndroidManifest.xml" | cut -d'"' -f2)"
MANIFEST_VC="$(grep -o 'android:versionCode="[^"]*"' "$APP_DIR/src/main/AndroidManifest.xml" | cut -d'"' -f2)"
JAVA_VER="$(grep -o 'VERSION = "[^"]*"' "$APP_DIR/src/main/java/com/ayugo/manager/DaemonManager.java" | head -1 | cut -d'"' -f2)"
GO_VER="$(grep -o 'var version = "[^"]*"' "$PWD/src-pure/ayu/cmd/ayu/main.go" | cut -d'"' -f2)"
MAKE_VER="$(grep -o '^VERSION ?= [^ ]*' "$PWD/src-pure/ayu/Makefile" | awk '{print $3}')"
[ "$MANIFEST_VER" = "1.0.167" ] && [ "$MANIFEST_VC" = "168" ] \
    && [ "$JAVA_VER" = "2.1.45" ] && [ "$GO_VER" = "2.1.45" ] && [ "$MAKE_VER" = "2.1.45" ] \
    || { echo "version mismatch: manifest=$MANIFEST_VER/$MANIFEST_VC Java=$JAVA_VER Go=$GO_VER Makefile=$MAKE_VER"; exit 1; }
# 默认管理目录一致性（1.0.151 audit B-7）：Go 的 defaultRoot（无 --dir
# 启动时锚点位置）与 Java 的 FIXED_ROOT 必须是同一个目录。
JAVA_ROOT="$(grep -o 'FIXED_ROOT = "[^"]*"' "$APP_DIR/src/main/java/com/ayugo/manager/DaemonManager.java" | head -1 | cut -d'"' -f2)"
GO_ROOT="$(grep -o 'defaultRoot = "[^"]*"' "$PWD/src-pure/ayu/cmd/ayu/instance_discovery.go" | cut -d'"' -f2)"
[ "$JAVA_ROOT" = "$GO_ROOT" ] && [ -n "$JAVA_ROOT" ] \
    || { echo "default root mismatch: Java FIXED_ROOT=$JAVA_ROOT Go defaultRoot=$GO_ROOT"; exit 1; }
# CI 也编 Go（audit #7 A7-P1-2）：守护进程必须从源码现编进 assets，改了 Go
# 源码没重拷也不再可能发旧二进制。go 由 build.yml 的 setup-go 步骤提供。
command -v go >/dev/null 2>&1 || { echo "missing go: setup-go step required"; exit 1; }
(cd "$PWD/src-pure/ayu/cmd/ayu" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$APP_DIR/src/main/assets/Ayu-go" .)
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
