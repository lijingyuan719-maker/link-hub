#!/usr/bin/env bash
# 为当前 Mac 一键在「登录」钥匙串中创建持久自签代码签名证书 "Link Local Code Signing"
# 用途：配合 build_macos.sh 与客户端自更新，让 macOS TCC（录屏/辅助功能/目录访问）一次授权、跨版本永久复用。
set -euo pipefail

CERT_NAME="${1:-Link Local Code Signing}"
if security find-identity -v -p codesigning 2>/dev/null | grep -Fq "\"$CERT_NAME\""; then
  echo "已存在有效的代码签名证书：$CERT_NAME"
  security find-identity -v -p codesigning | grep -F "\"$CERT_NAME\""
  exit 0
fi

TMP_DIR="$(mktemp -d /tmp/link-cert-XXXXXX)"
trap 'rm -rf "$TMP_DIR"' EXIT

cat > "$TMP_DIR/cert.cfg" <<EOF
[ req ]
default_bits       = 2048
distinguished_name = req_dn
x509_extensions    = v3_codesign
prompt             = no

[ req_dn ]
CN = ${CERT_NAME}

[ v3_codesign ]
keyUsage         = critical, digitalSignature
extendedKeyUsage = critical, codeSigning
basicConstraints = critical, CA:false
EOF

openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
  -config "$TMP_DIR/cert.cfg" \
  -keyout "$TMP_DIR/key.pem" \
  -out "$TMP_DIR/cert.pem" >/dev/null 2>&1

openssl pkcs12 -export -legacy \
  -inkey "$TMP_DIR/key.pem" \
  -in "$TMP_DIR/cert.pem" \
  -out "$TMP_DIR/cert.p12" \
  -passout pass:linklocal >/dev/null 2>&1

KEYCHAIN="$HOME/Library/Keychains/login.keychain-db"
security import "$TMP_DIR/cert.p12" -k "$KEYCHAIN" -P linklocal -T /usr/bin/codesign
security add-trusted-cert -p codeSign -k "$KEYCHAIN" "$TMP_DIR/cert.pem"
echo "已创建并信任持久代码签名证书：$CERT_NAME"
security find-identity -v -p codesigning | grep -F "\"$CERT_NAME\"" || true
