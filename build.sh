#!/bin/bash
# 构建 Ayu-go 原生 App（无 Gradle，直接用 aapt2 + javac + d8）。
# 内嵌的 Ayu-go arm64 守护进程二进制放在 app/src/main/assets/Ayu-go。
set -e
APP_DIR="$(cd "$(dirname "$0")/app" && pwd)"
SDK="$HOME/workspace/ayu-app/sdk"
BT="$SDK/build-tools/34.0.0"
ANDROID_JAR="$SDK/platforms/android-34/android.jar"
OUT="$HOME/workspace/ayu-native-app/out"
KEYSTORE="$HOME/workspace/ayu-native-app/debug.keystore"

# JDK：优先用 PATH 里的 javac，没有就用家目录常驻的 toolchain JDK（VM 换机后系统 JDK 会丢）
if ! command -v javac >/dev/null 2>&1; then
    if [ -x "$HOME/workspace/.toolchain/jdk17/bin/javac" ]; then
        export PATH="$HOME/workspace/.toolchain/jdk17/bin:$PATH"
    fi
fi
command -v javac >/dev/null 2>&1 || { echo "缺 javac"; exit 1; }

[ -x "$BT/aapt2" ] || { echo "缺 aapt2：$BT"; exit 1; }
[ -x "$BT/d8" ] || { echo "缺 d8：$BT"; exit 1; }
[ -x "$BT/zipalign" ] || { echo "缺 zipalign：$BT"; exit 1; }
[ -x "$BT/apksigner" ] || { echo "缺 apksigner：$BT"; exit 1; }
command -v keytool >/dev/null 2>&1 || { echo "缺 keytool（PATH 里没有）"; exit 1; }
command -v zip >/dev/null 2>&1 || { echo "缺 zip（PATH 里没有）"; exit 1; }
command -v unzip >/dev/null 2>&1 || { echo "缺 unzip（PATH 里没有）"; exit 1; }
[ -f "$ANDROID_JAR" ] || { echo "缺 android.jar：$ANDROID_JAR"; exit 1; }
[ -f "$APP_DIR/src/main/assets/Ayu-go" ] || { echo "缺内嵌二进制：$APP_DIR/src/main/assets/Ayu-go"; exit 1; }
# 版本一致性（audit #7 A7-P2-20）：清单 / Java / Go / Makefile 四处版本必须一致，
# 不一致直接退出，别把版本错位的包打出来。Makefile 在 src-pure/ayu/Makefile。
ROOT_DIR="$(dirname "$APP_DIR")"
MANIFEST_VER="$(grep -o 'android:versionName="[^"]*"' "$APP_DIR/src/main/AndroidManifest.xml" | cut -d'"' -f2)"
MANIFEST_VC="$(grep -o 'android:versionCode="[^"]*"' "$APP_DIR/src/main/AndroidManifest.xml" | cut -d'"' -f2)"
JAVA_VER="$(grep -o 'VERSION = "[^"]*"' "$APP_DIR/src/main/java/com/ayugo/manager/DaemonManager.java" | head -1 | cut -d'"' -f2)"
GO_VER="$(grep -o 'var version = "[^"]*"' "$ROOT_DIR/src-pure/ayu/cmd/ayu/main.go" | cut -d'"' -f2)"
MAKE_VER="$(grep -o '^VERSION ?= [^ ]*' "$ROOT_DIR/src-pure/ayu/Makefile" | awk '{print $3}')"
[ "$MANIFEST_VER" = "1.0.167" ] && [ "$MANIFEST_VC" = "168" ] \
    && [ "$JAVA_VER" = "2.1.45" ] && [ "$GO_VER" = "2.1.45" ] && [ "$MAKE_VER" = "2.1.45" ] \
    || { echo "版本不一致：manifest=$MANIFEST_VER/$MANIFEST_VC Java=$JAVA_VER Go=$GO_VER Makefile=$MAKE_VER"; exit 1; }
# 默认管理目录一致性（1.0.151 audit B-7）：Go 的 defaultRoot（无 --dir
# 启动时锚点位置）与 Java 的 FIXED_ROOT 必须是同一个目录，对不上时
# 无 --dir 启动的守护进程发现流程会断，构建直接拦下。
JAVA_ROOT="$(grep -o 'FIXED_ROOT = "[^"]*"' "$APP_DIR/src/main/java/com/ayugo/manager/DaemonManager.java" | head -1 | cut -d'"' -f2)"
GO_ROOT="$(grep -o 'defaultRoot = "[^"]*"' "$ROOT_DIR/src-pure/ayu/cmd/ayu/instance_discovery.go" | cut -d'"' -f2)"
[ "$JAVA_ROOT" = "$GO_ROOT" ] && [ -n "$JAVA_ROOT" ] \
    || { echo "默认管理目录不一致：Java FIXED_ROOT=$JAVA_ROOT Go defaultRoot=$GO_ROOT"; exit 1; }
# 铁律：改 Go 源码后必须先手动重编再 cp 到 assets。打包前校验 asset 与新编
# 二进制一致，不一致（或新编文件缺失）直接退出，别把旧守护进程打进新包。
ARM64_BIN="$HOME/workspace/ayu-native-app/Ayu-go-arm64"
[ -f "$ARM64_BIN" ] || { echo "缺新编二进制：$ARM64_BIN（改 Go 后先手动重编，再 cp 到 assets）"; exit 1; }
[ "$(sha256sum "$APP_DIR/src/main/assets/Ayu-go" | cut -d' ' -f1)" = "$(sha256sum "$ARM64_BIN" | cut -d' ' -f1)" ] \
    || { echo "内嵌二进制与新编 Ayu-go-arm64 不一致：请先重编 Go 并 cp 到 assets 再打包"; exit 1; }

rm -rf "$OUT"
mkdir -p "$OUT/classes" "$OUT/dex" "$OUT/gen"

# 1. 编译资源
"$BT/aapt2" compile --dir "$APP_DIR/src/main/res" -o "$OUT/res.zip"

# 2. 链接（生成 APK 骨架 + R.java，带上 assets 里的守护进程二进制）
"$BT/aapt2" link -o "$OUT/app-unsigned.apk" \
    -I "$ANDROID_JAR" \
    --manifest "$APP_DIR/src/main/AndroidManifest.xml" \
    -R "$OUT/res.zip" \
    -A "$APP_DIR/src/main/assets" \
    --auto-add-overlay \
    --java "$OUT/gen"

# 3. 编译 Java（含 R.java）
find "$APP_DIR/src/main/java" "$OUT/gen" -name '*.java' > "$OUT/sources.txt"
javac -encoding UTF-8 -cp "$ANDROID_JAR" -d "$OUT/classes" @"$OUT/sources.txt"

# 4. 生成 dex（d8 只接受 .class/.jar/.dex 文件，不接受目录）
"$BT/d8" --min-api 26 --output "$OUT/dex" $(find "$OUT/classes" -name '*.class')

# 5. 把 dex 装进 APK
cd "$OUT/dex" && zip -q -r ../app-unsigned.apk classes.dex && cd "$OUT"

# 6. 对齐 + 签名
if [ ! -f "$KEYSTORE" ]; then
    keytool -genkeypair -keystore "$KEYSTORE" -alias androiddebugkey \
        -storepass android -keypass android -keyalg RSA -keysize 2048 \
        -validity 10000 -dname "CN=Ayu-go, OU=native, O=ayu" >/dev/null 2>&1
fi
"$BT/zipalign" -f 4 "$OUT/app-unsigned.apk" "$OUT/Ayu-go-native.apk"
"$BT/apksigner" sign --ks "$KEYSTORE" --ks-pass pass:android \
    --key-pass pass:android --ks-key-alias androiddebugkey \
    "$OUT/Ayu-go-native.apk"
"$BT/apksigner" verify --verbose "$OUT/Ayu-go-native.apk"

echo "----"
ls -lh "$OUT/Ayu-go-native.apk"
"$BT/aapt2" dump badging "$OUT/Ayu-go-native.apk" | head -8
unzip -l "$OUT/Ayu-go-native.apk" | grep -E 'assets/Ayu-go|classes.dex' 
