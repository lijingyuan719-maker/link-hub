#!/usr/bin/env python3
"""
Link Hub 临时媒体与文档分享 CLI（link-media）

用于在云端直接将本机、Mac 或 Windows 上的图片/Word/Excel/PDF 等小文件
发布到 Link Hub 临时对象存储（带单文件上限、自动过期 TTL 与独立下载限速），
返回可直接嵌入 AI 对话回复的 Markdown 图片或下载卡片语法。

常用示例：
  link-media put /tmp/chart.png --ttl 6h
  link-media put --node mac "/Users/alice/Documents/周报.docx" --ttl 24h
  link-media put --node win "C:\\Users\\alice\\Desktop\\报表.xlsx" --ttl 12h
  link-media list
  link-media delete med_xxx
"""

import argparse
import datetime
import http.cookiejar
import json
import mimetypes
import ntpath
import os
import posixpath
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid
from zoneinfo import ZoneInfo

TZ = ZoneInfo("Asia/Shanghai")
DEFAULT_MAX_BYTES = 15 * 1024 * 1024
BLOCKED_PATH_MARKERS = (
    "library/cloudstorage",
    "library/mobile documents",
    "onedrive",
    "icloud",
)


def load_env_value(key: str) -> str:
    val = os.environ.get(key, "").strip()
    if val:
        return val
    candidates = []
    if os.environ.get("LINK_HUB_ENV_FILE"):
        candidates.append(os.environ["LINK_HUB_ENV_FILE"])
    candidates.extend(["/opt/remote-agent-hub/env", "/opt/link-hub/env"])
    for path in candidates:
        if not os.path.isfile(path):
            continue
        try:
            with open(path, "r", encoding="utf-8") as fh:
                for raw in fh:
                    line = raw.strip()
                    if not line or line.startswith("#") or "=" not in line:
                        continue
                    k, v = line.split("=", 1)
                    if k.strip() == key:
                        return v.strip().strip('"').strip("'")
        except OSError:
            continue
    return ""


def check_not_cloud_placeholder(path: str) -> None:
    norm = path.replace("\\", "/").lower()
    for marker in BLOCKED_PATH_MARKERS:
        if marker in norm:
            raise RuntimeError(f"安全规范禁止读取云盘按需占位目录文件: {path}")


def resolve_node_meta(raw_node: str) -> tuple:
    """支持按节点 ID、设备名或别称解析出真实 (node_id, os_type)。"""
    q = (raw_node or "cloud").strip()
    if not q or q.lower() == "cloud":
        return "cloud", "linux"
    nodes_path = (
        os.environ.get("AGENTHUB_NODES_PATH", "").strip()
        or load_env_value("AGENTHUB_NODES_PATH")
        or "/opt/remote-agent-hub/hub-nodes.json"
    )
    if os.path.isfile(nodes_path):
        try:
            with open(nodes_path, "r", encoding="utf-8") as fh:
                items = json.load(fh)
            if isinstance(items, list):
                low = q.lower()
                for rec in items:
                    if str(rec.get("id") or "").strip().lower() == low:
                        return str(rec.get("id")).strip(), str(rec.get("os") or "").strip().lower()
                for rec in items:
                    if str(rec.get("name") or "").strip().lower() == low:
                        return str(rec.get("id")).strip(), str(rec.get("os") or "").strip().lower()
                    for alias in rec.get("aliases") or []:
                        if str(alias).strip().lower() == low:
                            return str(rec.get("id")).strip(), str(rec.get("os") or "").strip().lower()
        except Exception:
            pass
    if q.lower() == "win":
        return "win", "windows"
    if q.lower() == "mac":
        return "mac", "macos"
    return q, ""


def extract_filename(path: str, node_os: str) -> str:
    if node_os == "windows" or ("\\" in path and "/" not in path):
        name = ntpath.basename(path)
    else:
        name = posixpath.basename(path.replace("\\", "/"))
    return name.strip() or "file.bin"


def fmt_bytes(n: int) -> str:
    if n < 1024:
        return f"{n} B"
    if n < 1024 * 1024:
        return f"{n / 1024:.1f} KB"
    return f"{n / (1024 * 1024):.1f} MB"


def fmt_ts(ms: int) -> str:
    if not ms:
        return "-"
    dt = datetime.datetime.fromtimestamp(ms / 1000.0, tz=TZ)
    return dt.strftime("%Y-%m-%d %H:%M")


def encode_multipart(fields: dict, file_field: str, filename: str, content_type: str, data: bytes):
    boundary = f"----LinkMediaBoundary{uuid.uuid4().hex}"
    chunks = []
    for k, v in fields.items():
        if v is None or v == "":
            continue
        chunks.append(f"--{boundary}\r\n".encode("utf-8"))
        chunks.append(
            f'Content-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode("utf-8")
        )
    # 头部 filename 做最小 ASCII 安全化，原始中文名通过单独的 name 表单字段无损透传
    safe_fn = "".join(ch if 32 <= ord(ch) < 127 and ch not in ('"', "\\", "\r", "\n") else "_" for ch in filename)
    if not safe_fn.strip("_"):
        safe_fn = "upload.bin"
    chunks.append(f"--{boundary}\r\n".encode("utf-8"))
    chunks.append(
        (
            f'Content-Disposition: form-data; name="{file_field}"; filename="{safe_fn}"\r\n'
            f"Content-Type: {content_type or 'application/octet-stream'}\r\n\r\n"
        ).encode("utf-8")
    )
    chunks.append(data)
    chunks.append(f"\r\n--{boundary}--\r\n".encode("utf-8"))
    return b"".join(chunks), f"multipart/form-data; boundary={boundary}"


class HubMediaClient:
    def __init__(self, base_url: str, password: str):
        self.base_url = base_url.rstrip("/")
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(self.jar),
        )
        self._login(password)

    def _req_json(self, method: str, path: str, payload=None, timeout: int = 20):
        url = self.base_url + path
        data = None
        headers = {"Accept": "application/json"}
        if payload is not None:
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self.opener.open(req, timeout=timeout) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw.strip() else {}
        except urllib.error.HTTPError as exc:
            body = exc.read().decode("utf-8", errors="replace")
            try:
                err_msg = json.loads(body).get("error") or body
            except Exception:
                err_msg = body
            raise RuntimeError(f"HTTP {exc.code}: {err_msg}") from None

    def _login(self, password: str):
        self._req_json("POST", "/hub/api/auth/login", {"password": password})

    def fetch_remote_file(self, node: str, remote_path: str, max_bytes: int) -> bytes:
        qs = urllib.parse.urlencode({"node": node, "path": remote_path})
        url = f"{self.base_url}/hub/api/rdp/files/download?{qs}"
        req = urllib.request.Request(url, method="GET")
        try:
            with self.opener.open(req, timeout=60) as resp:
                cl = resp.headers.get("Content-Length")
                if cl and cl.isdigit() and int(cl) > max_bytes:
                    raise RuntimeError(
                        f"目标文件过大 ({fmt_bytes(int(cl))})，超过单文件上限 ({fmt_bytes(max_bytes)})"
                    )
                buf = bytearray()
                while True:
                    chunk = resp.read(65536)
                    if not chunk:
                        break
                    buf.extend(chunk)
                    if len(buf) > max_bytes:
                        raise RuntimeError(
                            f"目标文件超过单文件上限 ({fmt_bytes(max_bytes)})，已中止拉取"
                        )
                return bytes(buf)
        except urllib.error.HTTPError as exc:
            body = exc.read().decode("utf-8", errors="replace")
            try:
                err_msg = json.loads(body).get("error") or body
            except Exception:
                err_msg = body
            raise RuntimeError(f"从 {node} 拉取文件失败 (HTTP {exc.code}): {err_msg}") from None

    def upload(self, filename: str, data: bytes, ttl: str, content_type: str = "") -> dict:
        if not content_type:
            guessed, _ = mimetypes.guess_type(filename)
            content_type = guessed or "application/octet-stream"
        body, ctype = encode_multipart(
            {"ttl": ttl, "name": filename},
            file_field="file",
            filename=filename,
            content_type=content_type,
            data=data,
        )
        req = urllib.request.Request(
            self.base_url + "/hub/api/media",
            data=body,
            headers={
                "Content-Type": ctype,
                "Content-Length": str(len(body)),
                "Accept": "application/json",
            },
            method="POST",
        )
        try:
            with self.opener.open(req, timeout=60) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw)
        except urllib.error.HTTPError as exc:
            body_text = exc.read().decode("utf-8", errors="replace")
            try:
                err_msg = json.loads(body_text).get("error") or body_text
            except Exception:
                err_msg = body_text
            raise RuntimeError(f"上传临时媒体失败 (HTTP {exc.code}): {err_msg}") from None


def resolve_max_bytes() -> int:
    raw = load_env_value("AGENTHUB_MEDIA_MAX_BYTES")
    if raw and raw.isdigit() and int(raw) > 0:
        return int(raw)
    return DEFAULT_MAX_BYTES


def build_client() -> HubMediaClient:
    base_url = os.environ.get("LINK_HUB_URL", "http://127.0.0.1:4100").strip()
    password = load_env_value("OPENCODE_SERVER_PASSWORD") or load_env_value("HUB_PASSWORD")
    if not password:
        raise RuntimeError("未找到服务端登录口令（OPENCODE_SERVER_PASSWORD），无法连接本地 Link Hub")
    return HubMediaClient(base_url, password)


def cmd_put(args, cli: HubMediaClient) -> int:
    src_path = args.path.strip()
    check_not_cloud_placeholder(src_path)
    max_bytes = resolve_max_bytes()
    node_id, node_os = resolve_node_meta(args.node)
    filename = (args.name or "").strip() or extract_filename(src_path, node_os)

    if node_id == "cloud":
        if not os.path.isfile(src_path):
            raise RuntimeError(f"云端文件不存在: {src_path}")
        size = os.path.getsize(src_path)
        if size <= 0:
            raise RuntimeError(f"文件为空，无法发布: {src_path}")
        if size > max_bytes:
            raise RuntimeError(f"文件过大 ({fmt_bytes(size)})，超过单文件上限 ({fmt_bytes(max_bytes)})")
        with open(src_path, "rb") as fh:
            data = fh.read()
    else:
        data = cli.fetch_remote_file(node_id, src_path, max_bytes)
        if not data:
            raise RuntimeError(f"目标文件为空，无法发布: {src_path}")

    res = cli.upload(filename=filename, data=data, ttl=args.ttl)
    item = res.get("item") or res
    if args.json:
        print(json.dumps(item, ensure_ascii=False, indent=2))
        return 0

    kind = "图片预览" if item.get("isImage") else "文档下载"
    print(f"已发布临时文件 ({kind})")
    print(f"  ID:       {item.get('id', '')}")
    print(f"  名称:     {item.get('name', '')} ({fmt_bytes(int(item.get('size', 0)))})")
    print(f"  过期时间: {fmt_ts(int(item.get('expiresAt', 0)))}")
    print(f"  链接:     {item.get('url', '')}")
    if item.get("downloadUrl"):
        print(f"  下载地址: {item.get('downloadUrl', '')}")
    print(f"  Markdown: {item.get('markdown', '')}")
    return 0


def cmd_list(args, cli: HubMediaClient) -> int:
    data = cli._req_json("GET", "/hub/api/media")
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return 0
    items = data.get("items") or []
    total = int(data.get("totalBytes", 0))
    max_file = int(data.get("maxFileBytes", DEFAULT_MAX_BYTES))
    max_total = int(data.get("maxTotalBytes", 200 * 1024 * 1024))
    rate_kbps = int(data.get("rateKBps", 512))
    print(
        f"临时媒体库: 共 {len(items)} 项 | 已用 {fmt_bytes(total)} / {fmt_bytes(max_total)} "
        f"| 单文件上限 {fmt_bytes(max_file)} | 独立下载限速 {rate_kbps} KB/s"
    )
    if not items:
        print("当前没有未过期的临时文件。")
        return 0
    for it in items:
        tag = "图" if it.get("isImage") else "档"
        print(
            f"  {it.get('id')} | [{tag}] {it.get('name')} ({fmt_bytes(int(it.get('size', 0)))}) "
            f"| 过期={fmt_ts(int(it.get('expiresAt', 0)))} | {it.get('url')}"
        )
    return 0


def cmd_delete(args, cli: HubMediaClient) -> int:
    item_id = urllib.parse.quote(args.id.strip(), safe="")
    cli._req_json("DELETE", f"/hub/api/media/{item_id}")
    print(f"已删除临时文件: {args.id.strip()}")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="Link Hub 临时图片/文件分享 CLI（带 TTL 与限速下载）")
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_put = sub.add_parser("put", help="将云端或任意已接入设备的文件发布为临时分享对象并返回 Markdown")
    p_put.add_argument("path", help="目标文件绝对路径")
    p_put.add_argument("--node", default="cloud", help="文件所在设备 ID、名称或别称（默认 cloud）")
    p_put.add_argument("--ttl", default="24h", help="过期时间，如 30m / 6h / 24h / 7d（默认 24h）")
    p_put.add_argument("--name", default="", help="自定义展示文件名（默认取原文件名）")
    p_put.add_argument("--json", action="store_true", help="输出 JSON")

    p_list = sub.add_parser("list", help="列出当前所有未过期的临时文件与配额使用情况")
    p_list.add_argument("--json", action="store_true", help="输出 JSON")

    p_del = sub.add_parser("delete", help="手动删除指定 ID 的临时文件")
    p_del.add_argument("id", help="临时文件 ID（如 med_...）")

    args = parser.parse_args()
    try:
        cli = build_client()
        if args.cmd == "put":
            return cmd_put(args, cli)
        if args.cmd == "list":
            return cmd_list(args, cli)
        if args.cmd == "delete":
            return cmd_delete(args, cli)
    except Exception as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
