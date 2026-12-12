#!/usr/bin/env python3
"""
Link Hub 云端 Microsoft Graph 邮件推送发送器（link-graph-mail.py）

使用官方 msal.PublicClientApplication 管理 token 缓存与自动续签，
支持从环境变量或 /opt/remote-agent-hub/env 读取配置（严禁硬编码凭据）：
  AGENTHUB_MAIL_TENANT      默认 common（企业租户如 example.onmicrosoft.com）
  AGENTHUB_MAIL_CLIENT_ID   Microsoft Entra / Office 公共客户端 ID
  AGENTHUB_MAIL_USER        登录账号（邮箱）
  AGENTHUB_MAIL_PASSWORD    登录密码（仅用于首次获取或 refresh_token 失效后自动续签）
  AGENTHUB_MAIL_TO          默认收件人（留空则发给 AGENTHUB_MAIL_USER）
  AGENTHUB_MAIL_CACHE_PATH  MSAL 令牌缓存路径（权限 0600，默认 /opt/remote-agent-hub/data/graph-token-cache.bin）

子命令：
  status                 验证凭据与 Graph 登录态（返回脱敏 JSON）
  send                   从 stdin 读取 JSON {"to": [...], "subject": "...", "body": "...", "bodyType": "Html"} 并发送
"""

import argparse
import fcntl
import json
import os
import sys
import urllib.error
import urllib.request
from contextlib import contextmanager
from pathlib import Path

import msal


DEFAULT_ENV_FILES = ["/opt/remote-agent-hub/env", "/opt/link-hub/env"]
DEFAULT_CACHE_PATH = "/opt/remote-agent-hub/data/graph-token-cache.bin"
DEFAULT_CLIENT_ID = "d3590ed6-52b3-4102-aeff-aad2292ab01c"
GRAPH_SCOPES = ["https://graph.microsoft.com/.default"]


def load_env_map() -> dict[str, str]:
    merged: dict[str, str] = {}
    candidates = []
    if os.environ.get("LINK_HUB_ENV_FILE"):
        candidates.append(os.environ["LINK_HUB_ENV_FILE"])
    candidates.extend(DEFAULT_ENV_FILES)
    for p in candidates:
        if not os.path.isfile(p):
            continue
        try:
            with open(p, "r", encoding="utf-8") as fh:
                for raw in fh:
                    line = raw.strip()
                    if not line or line.startswith("#") or "=" not in line:
                        continue
                    k, v = line.split("=", 1)
                    k = k.strip()
                    v = v.strip()
                    if len(v) >= 2 and ((v[0] == '"' and v[-1] == '"') or (v[0] == "'" and v[-1] == "'")):
                        v = v[1:-1]
                    merged[k] = v
        except OSError:
            continue
    for k, v in os.environ.items():
        if k.startswith("AGENTHUB_MAIL_"):
            merged[k] = v
    return merged


def load_cache(cache_path: Path) -> msal.SerializableTokenCache:
    cache = msal.SerializableTokenCache()
    if cache_path.is_file():
        try:
            cache.deserialize(cache_path.read_text(encoding="utf-8"))
        except Exception:
            pass
    return cache


def save_cache(cache: msal.SerializableTokenCache, cache_path: Path) -> None:
    if not cache.has_state_changed:
        return
    cache_path.parent.mkdir(parents=True, exist_ok=True)
    tmp_path = cache_path.with_suffix(".tmp")
    fd = os.open(str(tmp_path), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(cache.serialize())
    except Exception:
        try:
            tmp_path.unlink(missing_ok=True)
        except OSError:
            pass
        raise
    os.chmod(str(tmp_path), 0o600)
    os.replace(str(tmp_path), str(cache_path))


@contextmanager
def cache_file_lock(cache_path: Path):
    cache_path.parent.mkdir(parents=True, exist_ok=True)
    lock_path = cache_path.with_suffix(".lock")
    fd = os.open(str(lock_path), os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


def acquire_token(cfg: dict[str, str], force_refresh: bool = False) -> tuple[str, str]:
    tenant = (cfg.get("AGENTHUB_MAIL_TENANT") or "").strip()
    client_id = (cfg.get("AGENTHUB_MAIL_CLIENT_ID") or DEFAULT_CLIENT_ID).strip()
    username = (cfg.get("AGENTHUB_MAIL_USER") or "").strip()
    password = cfg.get("AGENTHUB_MAIL_PASSWORD") or ""
    cache_path = Path((cfg.get("AGENTHUB_MAIL_CACHE_PATH") or DEFAULT_CACHE_PATH).strip())

    if not tenant:
        raise RuntimeError("缺少 AGENTHUB_MAIL_TENANT 配置")
    if not username:
        raise RuntimeError("缺少 AGENTHUB_MAIL_USER 配置")

    authority = f"https://login.microsoftonline.com/{tenant}"
    with cache_file_lock(cache_path):
        cache = load_cache(cache_path)
        app = msal.PublicClientApplication(
            client_id=client_id,
            authority=authority,
            token_cache=cache,
        )

        result = None
        accounts = app.get_accounts(username=username) or app.get_accounts()
        if accounts:
            result = app.acquire_token_silent(
                GRAPH_SCOPES,
                account=accounts[0],
                force_refresh=force_refresh,
            )

        if not result or "access_token" not in result:
            if not password:
                detail = str((result or {}).get("error_description") or (result or {}).get("error") or "")
                hint = f"（{detail[:200]}）" if detail else ""
                raise RuntimeError(f"令牌缓存不可用或已过期，请从本机同步最新的 MSAL 令牌缓存{hint}")
            result = app.acquire_token_by_username_password(
                username=username,
                password=password,
                scopes=GRAPH_SCOPES,
            )

        if not result or "access_token" not in result:
            detail = str((result or {}).get("error_description") or (result or {}).get("error") or "未知认证失败")
            raise RuntimeError(f"Microsoft Graph 认证失败: {detail[:300]}")

        save_cache(cache, cache_path)
        claims = result.get("id_token_claims") or {}
        account_name = str(claims.get("preferred_username") or username)
        return str(result["access_token"]), account_name


def graph_call(method: str, path: str, token: str, payload: dict | None = None, timeout: int = 20) -> tuple[int, str]:
    url = "https://graph.microsoft.com/v1.0" + path
    data = None
    headers = {
        "Authorization": f"Bearer {token}",
        "Accept": "application/json",
    }
    if payload is not None:
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read().decode("utf-8", errors="replace")
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        try:
            err_msg = json.loads(body).get("error", {}).get("message") or body
        except Exception:
            err_msg = body
        raise RuntimeError(f"Graph HTTP {exc.code}: {err_msg[:300]}") from None


def cmd_status(cfg: dict[str, str]) -> int:
    token, account = acquire_token(cfg)
    status_code, body = graph_call("GET", "/me?$select=id,displayName,userPrincipalName", token)
    profile = json.loads(body) if body.strip() else {}
    print(json.dumps({
        "ok": True,
        "httpStatus": status_code,
        "account": profile.get("userPrincipalName") or account,
        "displayName": profile.get("displayName") or "",
        "defaultTo": (cfg.get("AGENTHUB_MAIL_TO") or account).strip(),
    }, ensure_ascii=False))
    return 0


def cmd_send(cfg: dict[str, str]) -> int:
    raw = sys.stdin.read()
    if not raw.strip():
        raise RuntimeError("stdin 缺少邮件 JSON 载荷")
    req_data = json.loads(raw)
    subject = str(req_data.get("subject") or "").strip()
    body_content = str(req_data.get("body") or "")
    body_type = str(req_data.get("bodyType") or "Html").strip() or "Html"
    if not subject:
        raise RuntimeError("缺少邮件主题 subject")

    token, account = acquire_token(cfg)
    to_list = req_data.get("to") or []
    if isinstance(to_list, str):
        to_list = [x.strip() for x in to_list.split(",") if x.strip()]
    if not to_list:
        default_to = (cfg.get("AGENTHUB_MAIL_TO") or account).strip()
        to_list = [x.strip() for x in default_to.split(",") if x.strip()]
    if not to_list:
        raise RuntimeError("缺少收件人地址")

    save_to_sent = bool(req_data.get("saveToSentItems", False))
    graph_payload = {
        "message": {
            "subject": subject,
            "body": {
                "contentType": "HTML" if body_type.lower() == "html" else "Text",
                "content": body_content,
            },
            "toRecipients": [{"emailAddress": {"address": addr}} for addr in to_list],
        },
        "saveToSentItems": save_to_sent,
    }
    status_code, _ = graph_call("POST", "/me/sendMail", token, payload=graph_payload, timeout=25)
    print(json.dumps({
        "ok": True,
        "httpStatus": status_code,
        "account": account,
        "to": to_list,
        "subject": subject,
    }, ensure_ascii=False))
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="Link Hub 云端 Microsoft Graph 邮件发送器")
    parser.add_argument("action", choices=["status", "send"], help="操作类型")
    args = parser.parse_args()
    try:
        cfg = load_env_map()
        if args.action == "status":
            return cmd_status(cfg)
        return cmd_send(cfg)
    except Exception as exc:
        print(json.dumps({"ok": False, "error": str(exc)}, ensure_ascii=False))
        return 1


if __name__ == "__main__":
    sys.exit(main())
