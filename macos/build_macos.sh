#!/usr/bin/env bash
# 编译并打包 Link macOS 原生客户端（自动沿用本机持久代码签名证书，避免 macOS TCC 权限跨版本失效）
# 用法示例：
#   ./macos/build_macos.sh                                   # 构建开源版 Link.app 与 Link-macOS.zip
#   LINK_APP_VERSION=1.0.2 LINK_APP_BUILD=3 ./macos/build_macos.sh
#   LINK_BUNDLE_ID=com.example.link LINK_CODESIGN_IDENTITY="Link Local Code Signing" ./macos/build_macos.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
APP_VERSION="${LINK_APP_VERSION:-1.0.2}"
APP_BUILD="${LINK_APP_BUILD:-3}"
BUNDLE_ID="${LINK_BUNDLE_ID:-io.meshpilot.app}"
EXEC_NAME="${LINK_EXEC_NAME:-Link}"
DISPLAY_NAME="${LINK_DISPLAY_NAME:-Link}"
SWIFT_SRC="${LINK_SWIFT_SRC:-$SCRIPT_DIR/MeshPilot.swift}"
ICON_SRC="${LINK_ICON_SRC:-$SCRIPT_DIR/AppIcon.icns}"
OUT_DIR="${LINK_OUT_DIR:-$SCRIPT_DIR/dist}"
APP_DIR="$OUT_DIR/Link.app"
ZIP_PATH="$OUT_DIR/Link-macOS.zip"

mkdir -p "$OUT_DIR"
rm -rf "$APP_DIR" "$ZIP_PATH"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

ARCH="$(uname -m)"
echo "[macOS] 1/4 编译 ${DISPLAY_NAME} v${APP_VERSION} (build ${APP_BUILD}, arch=${ARCH})..."
swiftc -O \
  -framework AppKit \
  -framework WebKit \
  -framework CryptoKit \
  -o "$APP_DIR/Contents/MacOS/$EXEC_NAME" \
  "$SWIFT_SRC"
chmod +x "$APP_DIR/Contents/MacOS/$EXEC_NAME"

if [ -f "$ICON_SRC" ]; then
  cp "$ICON_SRC" "$APP_DIR/Contents/Resources/AppIcon.icns"
fi

cat > "$APP_DIR/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleExecutable</key>
  <string>${EXEC_NAME}</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>CFBundleIdentifier</key>
  <string>${BUNDLE_ID}</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>${DISPLAY_NAME}</string>
  <key>CFBundleDisplayName</key>
  <string>${DISPLAY_NAME}</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>${APP_VERSION}</string>
  <key>CFBundleVersion</key>
  <string>${APP_BUILD}</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
PLIST

# 自动查找本机持久代码签名证书（确保 TCC 录屏/辅助功能/目录权限跨版本永久复用）
SIGN_ID="${LINK_CODESIGN_IDENTITY:-}"
if [ -z "$SIGN_ID" ]; then
  SIGN_ID="$(security find-identity -v -p codesigning 2>/dev/null | sed -n 's/.*"\(.*Link Local Code Signing.*\)".*/\1/p' | head -n 1 || true)"
fi
if [ -z "$SIGN_ID" ]; then
  SIGN_ID="$(security find-identity -v -p codesigning 2>/dev/null | sed -n 's/.*"\([^"]*\)".*/\1/p' | head -n 1 || true)"
fi

if [ -n "$SIGN_ID" ]; then
  echo "[macOS] 2/4 使用持久证书签名: ${SIGN_ID} (identifier=${BUNDLE_ID})..."
  codesign --force --deep --sign "$SIGN_ID" --identifier "$BUNDLE_ID" "$APP_DIR"
else
  echo "[macOS] 2/4 未检测到持久签名证书，使用 ad-hoc 签名（可运行 ./macos/create_local_cert.sh 创建持久证书免重授权）..."
  codesign --force --deep --sign - --identifier "$BUNDLE_ID" "$APP_DIR"
fi

echo "[macOS] 3/4 生成端内自更新 ZIP 包..."
/usr/bin/ditto -c -k --sequesterRsrc --keepParent "$APP_DIR" "$ZIP_PATH"

echo "[macOS] 4/4 构建完成："
codesign -dvv "$APP_DIR" 2>&1 | grep -E "Identifier=|Authority=|Format=" || true
ls -lh "$ZIP_PATH"
shasum -a 256 "$ZIP_PATH"
