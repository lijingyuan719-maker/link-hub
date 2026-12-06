#!/usr/bin/env bash
# 一次性创建本机 10 年期代码签名证书 "Link Local Code Signing"（仅信任 codeSign 策略）
# 目的：让 /Applications/LinkRDP.app（及 Link 客户端）拥有固定 certificate leaf 签名要求，
# 以后任意重新编译、升级打包，macOS「屏幕录制 / 辅助功能」授权均自动沿用，无需再次配置。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CERT_NAME="Link Local Code Signing"
LOGIN_KC="$HOME/Library/Keychains/login.keychain-db"

if security find-identity -v -p codesigning 2>/dev/null | grep -Fq "$CERT_NAME"; then
  echo "==> 已检测到有效证书「$CERT_NAME」，直接沿用并重新签名..."
  exec bash "$SCRIPT_DIR/build_and_sign.sh" --all
fi

TMPD="$(mktemp -d /tmp/link-codesign.XXXXXX)"
trap 'rm -rf "$TMPD"' EXIT

if security find-identity -p codesigning 2>/dev/null | grep -Fq "$CERT_NAME"; then
  echo "==> 检测到钥匙串中已有未信任的「$CERT_NAME」，直接复用并申请代码签名信任（避免重复证书）..."
  security find-certificate -c "$CERT_NAME" -p "$LOGIN_KC" > "$TMPD/cert.pem"
else
  echo "==> [1/3] 生成 10 年期本机代码签名证书 ($CERT_NAME)..."
  cat > "$TMPD/ext.cnf" << 'EOF'
[req]
distinguished_name = dn
x509_extensions = v3_codesign
prompt = no
[dn]
CN = Link Local Code Signing
[v3_codesign]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature
extendedKeyUsage = critical, codeSigning
subjectKeyIdentifier = hash
EOF

  openssl req -x509 -newkey rsa:2048 -nodes \
    -keyout "$TMPD/key.pem" -out "$TMPD/cert.pem" \
    -days 3650 -config "$TMPD/ext.cnf" 2>/dev/null

  P12_PASS="$(openssl rand -hex 16)"
  openssl pkcs12 -export -legacy \
    -inkey "$TMPD/key.pem" -in "$TMPD/cert.pem" \
    -out "$TMPD/cert.p12" -passout "pass:$P12_PASS" 2>/dev/null || \
  openssl pkcs12 -export \
    -inkey "$TMPD/key.pem" -in "$TMPD/cert.pem" \
    -out "$TMPD/cert.p12" -passout "pass:$P12_PASS" 2>/dev/null

  echo "==> [2/3] 导入私钥与证书到登录钥匙串..."
  security import "$TMPD/cert.p12" -k "$LOGIN_KC" -P "$P12_PASS" -T /usr/bin/codesign
fi

echo "==> 设为仅信任代码签名策略（接下来 macOS 会弹出一次指纹/密码确认）..."
security add-trusted-cert -r trustRoot -p codeSign -k "$LOGIN_KC" "$TMPD/cert.pem"

if ! security find-identity -v -p codesigning 2>/dev/null | grep -Fq "$CERT_NAME"; then
  echo "[错误] 证书未处于有效代码签名信任状态（可能取消了系统确认弹窗），已中止。" >&2
  exit 1
fi

echo "==> [3/3] 使用稳定证书重签 LinkRDP.app 与 Link 客户端..."
echo "    （若系统弹出一次钥匙串访问确认，请点击「始终允许」，此后升级均免弹窗）"
bash "$SCRIPT_DIR/build_and_sign.sh" --all

echo ""
echo "✅ 持久化信任体系已建立！接下来只需在系统设置中为 LinkRDP 开启一次权限："
echo "   1. 系统设置 → 隐私与安全性 → 录屏与系统录音 → 添加并勾选 LinkRDP"
echo "   2. 系统设置 → 隐私与安全性 → 辅助功能 → 添加并勾选 LinkRDP"
echo "   此后重新编译/更新 LinkRDP，macOS 将自动沿用上述授权，不再失效。"

echo "==> 触发 LinkRDP 向系统隐私列表自动注册..."
open -n -W "/Applications/LinkRDP.app" --args --request-permissions 2>/dev/null || true
killall "System Settings" 2>/dev/null || true
sleep 0.6
open "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture" 2>/dev/null || true
open -R "/Applications/LinkRDP.app" 2>/dev/null || true
