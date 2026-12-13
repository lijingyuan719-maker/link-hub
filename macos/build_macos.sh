#!/usr/bin/env bash
# 编译并打包 Link macOS 一体化原生客户端（主界面 + 内嵌 LinkRDP + link-p2p + mcp-proxy + 持久代码签名）
# 全部后台能力由单个 Link.app 统一拉起，macOS TCC 权限归口至唯一应用，升级持久不丢权限。
# 用法示例：
#   ./macos/build_macos.sh
#   LINK_APP_VERSION=1.1.0 LINK_APP_BUILD=4 LINK_MCP_PROXY_BIN=/path/to/mcp-proxy ./macos/build_macos.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
APP_VERSION="${LINK_APP_VERSION:-1.1.1}"
APP_BUILD="${LINK_APP_BUILD:-5}"
BUNDLE_ID="${LINK_BUNDLE_ID:-io.meshpilot.app}"
EXEC_NAME="${LINK_EXEC_NAME:-Link}"
DISPLAY_NAME="${LINK_DISPLAY_NAME:-Link}"
SWIFT_SRC="${LINK_SWIFT_SRC:-$SCRIPT_DIR/MeshPilot.swift}"
ICON_SRC="${LINK_ICON_SRC:-$SCRIPT_DIR/AppIcon.icns}"
OUT_DIR="${LINK_OUT_DIR:-$SCRIPT_DIR/dist}"
INCLUDE_RDP="${LINK_INCLUDE_RDP:-1}"
MCP_PROXY_BIN="${LINK_MCP_PROXY_BIN:-}"
APP_DIR="$OUT_DIR/Link.app"
ZIP_PATH="$OUT_DIR/Link-macOS.zip"

mkdir -p "$OUT_DIR"
rm -rf "$APP_DIR" "$ZIP_PATH"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

ARCH="$(uname -m)"
echo "[macOS] 1/5 编译主客户端 ${DISPLAY_NAME} v${APP_VERSION} (build ${APP_BUILD}, arch=${ARCH})..."
swiftc -O \
  -framework AppKit \
  -framework WebKit \
  -framework CryptoKit \
  -framework CoreGraphics \
  -framework ApplicationServices \
  -o "$APP_DIR/Contents/MacOS/$EXEC_NAME" \
  "$SWIFT_SRC"
chmod +x "$APP_DIR/Contents/MacOS/$EXEC_NAME"

if [ "$INCLUDE_RDP" = "1" ] && [ -f "$SCRIPT_DIR/rdp-agent/MeshPilotRdp.swift" ]; then
  echo "[macOS] 2/5 编译并内嵌远程桌面引擎 LinkRDP 与 P2P 伴生进程..."
  swiftc -O \
    "$SCRIPT_DIR/rdp-agent/MeshPilotRdp.swift" \
    "$SCRIPT_DIR/rdp-agent/MacVideoAudioStream.swift" \
    -o "$APP_DIR/Contents/MacOS/LinkRDP" \
    -framework AppKit \
    -framework CoreGraphics \
    -framework ImageIO \
    -framework UniformTypeIdentifiers \
    -framework ApplicationServices \
    -framework ScreenCaptureKit \
    -framework VideoToolbox \
    -framework CoreMedia \
    -framework CoreVideo \
    -framework AudioToolbox
  chmod +x "$APP_DIR/Contents/MacOS/LinkRDP"

  if [ -f "$REPO_ROOT/p2p-agent/main.go" ] && command -v go >/dev/null 2>&1; then
    (cd "$REPO_ROOT/p2p-agent" && go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/link-p2p" .)
    chmod +x "$APP_DIR/Contents/MacOS/link-p2p"
  elif [ -x "/Applications/LinkRDP.app/Contents/MacOS/link-p2p" ]; then
    cp -f "/Applications/LinkRDP.app/Contents/MacOS/link-p2p" "$APP_DIR/Contents/MacOS/link-p2p"
    chmod +x "$APP_DIR/Contents/MacOS/link-p2p"
  fi
fi

# 可选内嵌 mcp-proxy 二进制（传入 LINK_MCP_PROXY_BIN 或在 PATH 中找到时自动打入包内）
if [ -z "$MCP_PROXY_BIN" ] && command -v mcp-proxy >/dev/null 2>&1; then
  MCP_PROXY_BIN="$(command -v mcp-proxy)"
fi
if [ -n "$MCP_PROXY_BIN" ] && [ -x "$MCP_PROXY_BIN" ]; then
  echo "[macOS]     内嵌 mcp-proxy: $MCP_PROXY_BIN"
  cp -f "$MCP_PROXY_BIN" "$APP_DIR/Contents/MacOS/mcp-proxy"
  chmod +x "$APP_DIR/Contents/MacOS/mcp-proxy"
fi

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
  <key>NSScreenCaptureUsageDescription</key>
  <string>Link 需要屏幕录制权限以提供远程桌面画面采集。</string>
  <key>NSMicrophoneUsageDescription</key>
  <string>Link 需要音频权限以支持远程桌面声音回传。</string>
  <key>NSAppleEventsUsageDescription</key>
  <string>Link 需要自动化权限以协助 AI 操作本机应用与窗口。</string>
  <key>NSLocalNetworkUsageDescription</key>
  <string>Link 需要本地网络权限以连接本机节点服务与局域网 P2P 加速。</string>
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

SIGN_TARGET="${SIGN_ID:--}"
if [ -n "$SIGN_ID" ]; then
  echo "[macOS] 3/5 由内向外使用持久证书签名: ${SIGN_ID} (identifier=${BUNDLE_ID})..."
else
  echo "[macOS] 3/5 未检测到持久签名证书，使用 ad-hoc 签名（可运行 ./macos/create_local_cert.sh 创建持久证书）..."
fi

for helper in "$APP_DIR/Contents/MacOS/"*; do
  [ -f "$helper" ] || continue
  base="$(basename "$helper")"
  if [ "$base" = "$EXEC_NAME" ]; then
    continue
  fi
  codesign --force --sign "$SIGN_TARGET" --identifier "${BUNDLE_ID}.${base}" "$helper"
done
codesign --force --sign "$SIGN_TARGET" --identifier "$BUNDLE_ID" "$APP_DIR"
codesign --verify --deep --strict "$APP_DIR"

echo "[macOS] 4/5 生成端内自更新一体化 ZIP 包..."
/usr/bin/ditto -c -k --sequesterRsrc --keepParent "$APP_DIR" "$ZIP_PATH"

echo "[macOS] 5/5 构建完成："
codesign -dvv "$APP_DIR" 2>&1 | grep -E "Identifier=|Authority=|Format=" || true
ls -lh "$APP_DIR/Contents/MacOS/" "$ZIP_PATH"
shasum -a 256 "$ZIP_PATH"
