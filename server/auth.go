package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const sessionCookieName = "agenthub_session"

// AuthManager 负责口令校验与 HMAC Cookie 签发
type AuthManager struct {
	password string
	hmacKey  []byte
}

// NewAuthManager 初始化认证管理器
func NewAuthManager(password string) *AuthManager {
	sum := sha256.Sum256([]byte("agenthub-cookie-key:" + password))
	return &AuthManager{
		password: password,
		hmacKey:  sum[:],
	}
}

// CheckPassword 使用常量时间比较校验密码
func (a *AuthManager) CheckPassword(pw string) bool {
	if a.password == "" || pw == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(pw), []byte(a.password)) == 1
}

// IssueCookie 签发 30 天有效期的 HttpOnly 登录 Cookie
func (a *AuthManager) IssueCookie(w http.ResponseWriter, r *http.Request) {
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	payload := "v1:" + strconv.FormatInt(exp, 10)
	sig := a.sign(payload)
	val := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sig

	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    val,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   30 * 24 * 3600,
	})
}

// ClearCookie 清除登录 Cookie
func (a *AuthManager) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
}

// IsAuthenticated 判断请求是否携带合法 Cookie 或 Bearer 口令
func (a *AuthManager) IsAuthenticated(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Bearer ") {
		if a.CheckPassword(strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))) {
			return true
		}
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	parts := strings.SplitN(c.Value, ".", 2)
	if len(parts) != 2 {
		return false
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	payload := string(rawPayload)
	if !hmac.Equal([]byte(a.sign(payload)), []byte(parts[1])) {
		return false
	}
	segs := strings.SplitN(payload, ":", 2)
	if len(segs) != 2 || segs[0] != "v1" {
		return false
	}
	exp, err := strconv.ParseInt(segs[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	return true
}

func (a *AuthManager) sign(payload string) string {
	mac := hmac.New(sha256.New, a.hmacKey)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// RequireAuth 中间件：未授权一律返回 401
func (a *AuthManager) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.IsAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
