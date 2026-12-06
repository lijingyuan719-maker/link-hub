#!/usr/bin/env bash
# Link macOS 远程桌面守护应用（LinkRDP.app）统一编译与持久化签名脚本
# 优先复用本机已信任的代码签名证书（如 "Link Local Code Signing" 或 Apple Development），
# 确保后续重新编译/更新后 Designated Requirement 保持不变，macOS 隐私授权不失效。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
APP_DIR="${LINK_RDP_APP:-/Applications/LinkRDP.app}"
BUNDLE_ID="${LINK_RDP_BUNDLE_ID:-com.linkhub.rdp}"
P2P_BUNDLE_ID="${LINK_P2P_BUNDLE_ID:-com.linkhub.p2p}"
LAUNCH_LABEL="${LINK_RDP_LAUNCH_LABEL:-com.linkhub.rdp-agent}"
PLIST_PATH="$HOME/Library/LaunchAgents/${LAUNCH_LABEL}.plist"
LOG_DIR="${LINK_LOG_DIR:-$HOME/.local/state/link-hub/logs}"
SIGN_ALL=0

for arg in "$@"; do
  case "$arg" in
    --all) SIGN_ALL=1 ;;
  esac
done

mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources" "$LOG_DIR"

echo "==> [1/4] 编译 LinkRDP 原生守护进程（ScreenCaptureKit + VideoToolbox 硬件 H.264 / 音频）..."
swiftc -O \
  "$SCRIPT_DIR/MeshPilotRdp.swift" \
  "$SCRIPT_DIR/MacVideoAudioStream.swift" \
  -o "$APP_DIR/Contents/MacOS/LinkRDP.new" \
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
mv -f "$APP_DIR/Contents/MacOS/LinkRDP.new" "$APP_DIR/Contents/MacOS/LinkRDP"
chmod +x "$APP_DIR/Contents/MacOS/LinkRDP"

echo "==> [2/4] 准备内置 P2P 伴生进程与图标..."
if [ -f "$REPO_ROOT/p2p-agent/main.go" ] && command -v go >/dev/null 2>&1; then
  (cd "$REPO_ROOT/p2p-agent" && go build -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/link-p2p.new" .)
  mv -f "$APP_DIR/Contents/MacOS/link-p2p.new" "$APP_DIR/Contents/MacOS/link-p2p"
  chmod +x "$APP_DIR/Contents/MacOS/link-p2p"
elif [ -x "/Applications/MeshPilotRDP.app/Contents/MacOS/meshpilot-p2p" ]; then
  cp -f "/Applications/MeshPilotRDP.app/Contents/MacOS/meshpilot-p2p" "$APP_DIR/Contents/MacOS/link-p2p"
  chmod +x "$APP_DIR/Contents/MacOS/link-p2p"
fi
rm -f "$APP_DIR/Contents/MacOS/meshpilot-p2p"

if [ -f "$REPO_ROOT/macos/AppIcon.icns" ]; then
  cp -f "$REPO_ROOT/macos/AppIcon.icns" "$APP_DIR/Contents/Resources/AppIcon.icns"
fi

cat > "$APP_DIR/Contents/Info.plist" << EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleExecutable</key>
  <string>LinkRDP</string>
  <key>CFBundleIdentifier</key>
  <string>$BUNDLE_ID</string>
  <key>CFBundleName</key>
  <string>LinkRDP</string>
  <key>CFBundleDisplayName</key>
  <string>LinkRDP</string>
  <key>CFBundleVersion</key>
  <string>1</string>
  <key>CFBundleShortVersionString</key>
  <string>1.0.0</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>NSPrincipalClass</key>
  <string>NSApplication</string>
  <key>NSScreenCaptureUsageDescription</key>
  <string>LinkRDP 需要屏幕录制权限以提供远程桌面画面采集。</string>
  <key>LSUIElement</key>
  <true/>
</dict>
</plist>
EOF

echo "==> [3/4] 检测稳定代码签名证书..."
SIGN_ID="${LINK_SIGN_IDENTITY:-}"
if [ -z "$SIGN_ID" ]; then
  IDENTITIES="$(security find-identity -v -p codesigning 2>/dev/null || true)"
  if echo "$IDENTITIES" | grep -q "Link Local Code Signing"; then
    SIGN_ID="Link Local Code Signing"
  elif echo "$IDENTITIES" | grep -q "Apple Development:"; then
    SIGN_ID="$(echo "$IDENTITIES" | grep "Apple Development:" | head -n 1 | sed -E 's/.*"([^"]+)".*/\1/')"
  elif echo "$IDENTITIES" | grep -q "Developer ID Application:"; then
    SIGN_ID="$(echo "$IDENTITIES" | grep "Developer ID Application:" | head -n 1 | sed -E 's/.*"([^"]+)".*/\1/')"
  fi
fi

if [ -n "$SIGN_ID" ]; then
  echo "    使用稳定证书签名: $SIGN_ID"
  if [ -x "$APP_DIR/Contents/MacOS/link-p2p" ]; then
    codesign --force --sign "$SIGN_ID" --identifier "$P2P_BUNDLE_ID" "$APP_DIR/Contents/MacOS/link-p2p"
  fi
  codesign --force --sign "$SIGN_ID" --identifier "$BUNDLE_ID" "$APP_DIR"
  codesign --verify --strict "$APP_DIR"
  if [ "$SIGN_ALL" = "1" ]; then
    for CLIENT_APP in /Applications/Link.app /Applications/AgentHub.app; do
      if [ -d "$CLIENT_APP" ]; then
        CLIENT_ID="$(plutil -extract CFBundleIdentifier raw "$CLIENT_APP/Contents/Info.plist" 2>/dev/null || echo com.linkhub.client)"
        codesign --force --sign "$SIGN_ID" --identifier "$CLIENT_ID" "$CLIENT_APP"
        codesign --verify --strict "$CLIENT_APP"
      fi
    done
  fi
  echo "    当前签名策略（重编更新后保持不变）:"
  codesign -dv --requirements - "$APP_DIR" 2>&1 | grep -E "Identifier=|Authority=|designated =>"
else
  echo "    [警告] 本机尚未配置代码签名证书，暂时使用 ad-hoc 临时签名。" >&2
  echo "    [提示] 授权前请先执行一次: bash $SCRIPT_DIR/setup_signing_cert.sh" >&2
  if [ -x "$APP_DIR/Contents/MacOS/link-p2p" ]; then
    codesign --force --sign - --identifier "$P2P_BUNDLE_ID" "$APP_DIR/Contents/MacOS/link-p2p"
  fi
  codesign --force --sign - --identifier "$BUNDLE_ID" "$APP_DIR"
fi

echo "==> [4/4] 更新并热重载 LaunchAgent ($LAUNCH_LABEL)..."
cat > "$PLIST_PATH" << EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Link macOS 远程桌面守护进程（内置 P2P 伴生托管，开机自启与异常保活） -->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>$LAUNCH_LABEL</string>
  <key>AssociatedBundleIdentifiers</key>
  <string>$BUNDLE_ID</string>
  <key>LimitLoadToSessionType</key>
  <string>Aqua</string>
  <key>ProgramArguments</key>
  <array>
    <string>$APP_DIR/Contents/MacOS/LinkRDP</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>3</integer>
  <key>StandardOutPath</key>
  <string>$LOG_DIR/link-rdp.out.log</string>
  <key>StandardErrorPath</key>
  <string>$LOG_DIR/link-rdp.err.log</string>
</dict>
</plist>
EOF

UID_NUM="$(id -u)"
if launchctl print "gui/$UID_NUM/$LAUNCH_LABEL" >/dev/null 2>&1; then
  launchctl bootout "gui/$UID_NUM/$LAUNCH_LABEL" 2>/dev/null || true
  sleep 0.5
fi
launchctl bootstrap "gui/$UID_NUM" "$PLIST_PATH"
launchctl kickstart -k "gui/$UID_NUM/$LAUNCH_LABEL"

sleep 1.2
echo "==> 健康检查:"
curl -sS -m 3 http://127.0.0.1:18091/_health && echo ""
curl -sS -m 3 http://127.0.0.1:18093/_health && echo ""
echo "完成：$APP_DIR 已就绪。"
