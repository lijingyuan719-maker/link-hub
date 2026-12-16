#!/usr/bin/env python3
"""
link-snap: 云端一键抓取任意受控设备实时桌面高清截图（经本地 LinkRDP 反向隧道）

用法：
  link-snap mac                      # 抓取 Mac 主屏，输出 /tmp/link-snap-mac-d0.jpg
  link-snap 家里台式机                # 支持直接按设备名称或别称抓屏
  link-snap win-2 1                  # 抓取指定设备扩展屏（显示器 2）
  link-snap mac all                  # 抓取全部显示器
  link-snap 家里台式机 --publish      # 抓图并发布到临时媒体库，输出可直接嵌入对话的 Markdown
  link-snap --info <设备名或ID>       # 查看目标电脑全部显示器分辨率
  link-snap --list                   # 列出所有支持远程抓屏的已接入设备
"""

import argparse
import glob
import http.cookiejar
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

FALLBACK_NODES = [
    {
        "id": "mac",
        "name": "Mac",
        "os": "macos",
        "rdpUrl": "http://127.0.0.1:18201",
        "tokenEnv": "MAC_MCP_TOKEN",
        "supportsRdp": True,
    },
    {
        "id": "win",
        "name": "Windows",
        "os": "windows",
        "rdpUrl": "http://127.0.0.1:18202",
        "tokenEnv": "WIN_MCP_TOKEN",
        "supportsRdp": True,
    },
]


def load_env_file(path: str) -> dict:
    env = {}
    if not os.path.exists(path):
        return env
    with open(path, "r", encoding="utf-8", errors="ignore") as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            k, v = line.split("=", 1)
            env[k.strip()] = v.strip().strip('"').strip("'")
    return env


def resolve_env_value(env_key: str, env_file: str) -> str:
    val = os.environ.get(env_key, "").strip()
    if val:
        return val
    return load_env_file(env_file).get(env_key, "").strip()


def load_rdp_nodes(env_file: str) -> list:
    env_map = load_env_file(env_file)
    nodes_path = (
        os.environ.get("AGENTHUB_NODES_PATH", "").strip()
        or env_map.get("AGENTHUB_NODES_PATH", "").strip()
        or "/opt/remote-agent-hub/hub-nodes.json"
    )
    items = []
    if os.path.isfile(nodes_path):
        try:
            with open(nodes_path, "r", encoding="utf-8") as fh:
                raw = json.load(fh)
            if isinstance(raw, list):
                for rec in raw:
                    if not isinstance(rec, dict) or not rec.get("supportsRdp"):
                        continue
                    nid = str(rec.get("id") or "").strip()
                    rdp_url = str(rec.get("rdpUrl") or "").strip()
                    if not nid or not rdp_url:
                        continue
                    token = str(rec.get("token") or "").strip()
                    if not token:
                        token_env = f"{nid.upper().replace('-', '_')}_MCP_TOKEN"
                        token = os.environ.get(token_env, "").strip() or env_map.get(token_env, "").strip()
                    items.append({
                        "id": nid,
                        "name": str(rec.get("name") or nid).strip(),
                        "aliases": [str(a).strip() for a in (rec.get("aliases") or []) if str(a).strip()],
                        "os": str(rec.get("os") or "").strip(),
                        "rdpUrl": rdp_url.rstrip("/"),
                        "token": token,
                    })
        except Exception:
            items = []

    if items:
        return items

    # 兼容尚未生成 hub-nodes.json 的旧环境
    fallback = []
    for rec in FALLBACK_NODES:
        nid = rec["id"]
        name_env = f"{nid.upper()}_NODE_NAME"
        url_env = f"{nid.upper()}_RDP_URL"
        token = os.environ.get(rec["tokenEnv"], "").strip() or env_map.get(rec["tokenEnv"], "").strip()
        fallback.append({
            "id": nid,
            "name": os.environ.get(name_env, "").strip() or env_map.get(name_env, "").strip() or rec["name"],
            "aliases": [],
            "os": rec["os"],
            "rdpUrl": (os.environ.get(url_env, "").strip() or env_map.get(url_env, "").strip() or rec["rdpUrl"]).rstrip("/"),
            "token": token,
        })
    return fallback


def resolve_rdp_node(query: str, nodes: list):
    q = (query or "").strip().lower()
    if not q:
        return None
    for n in nodes:
        if n["id"].lower() == q:
            return n
    for n in nodes:
        if n["name"].lower() == q:
            return n
        for a in n.get("aliases") or []:
            if a.lower() == q:
                return n
    return None


def safe_file_tag(s: str) -> str:
    cleaned = re.sub(r"[^a-zA-Z0-9_-]+", "-", (s or "").strip()).strip("-")
    return cleaned or "node"


def cleanup_old_snaps(max_age_sec: int = 600) -> None:
    now = time.time()
    for p in glob.glob("/tmp/link-snap-*.jpg"):
        try:
            if now - os.path.getmtime(p) > max_age_sec:
                os.remove(p)
        except OSError:
            pass


def fetch_json(url: str, token: str, timeout: int = 8) -> dict:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {token}"})
    with opener.open(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def snap_display(rdp_url: str, token: str, node_id: str, display: int, quality: int, max_width: int):
    sid = f"snap-{int(time.time() * 1000)}-{display}"
    url = f"{rdp_url}/rdp/frame?display={display}&quality={quality}&maxWidth={max_width}&sid={sid}&keyframe=1"
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {token}"})
    with opener.open(req, timeout=12) as resp:
        raw = resp.read()
    # 剥离 LinkRDP 二进制帧头（定位 JPEG SOI 魔数 0xFF 0xD8 0xFF）
    idx = raw.find(b"\xff\xd8\xff")
    if idx < 0:
        raise RuntimeError(f"未在返回数据中找到有效 JPEG 帧（bytes={len(raw)}）")
    jpg = raw[idx:]
    out_path = f"/tmp/link-snap-{safe_file_tag(node_id)}-d{display}.jpg"
    with open(out_path, "wb") as f:
        f.write(jpg)
    return out_path, jpg


def publish_to_hub(jpg: bytes, filename: str, ttl: str, env_file: str) -> dict:
    base_url = os.environ.get("LINK_HUB_URL", "http://127.0.0.1:4100").strip().rstrip("/")
    password = resolve_env_value("OPENCODE_SERVER_PASSWORD", env_file) or resolve_env_value("HUB_PASSWORD", env_file)
    if not password:
        raise RuntimeError("未找到服务端登录口令（OPENCODE_SERVER_PASSWORD），无法发布截图到媒体库")

    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(
        urllib.request.ProxyHandler({}),
        urllib.request.HTTPCookieProcessor(jar),
    )

    login_body = json.dumps({"password": password}).encode("utf-8")
    login_req = urllib.request.Request(
        f"{base_url}/hub/api/auth/login",
        data=login_body,
        headers={"Content-Type": "application/json", "Accept": "application/json"},
        method="POST",
    )
    with opener.open(login_req, timeout=10) as resp:
        resp.read()

    boundary = f"----LinkSnapBoundary{uuid.uuid4().hex}"
    safe_fn = "".join(ch if 32 <= ord(ch) < 127 and ch not in ('"', "\\", "\r", "\n") else "_" for ch in filename)
    if not safe_fn.strip("_"):
        safe_fn = "screenshot.jpg"
    parts = [
        f"--{boundary}\r\nContent-Disposition: form-data; name=\"ttl\"\r\n\r\n{ttl}\r\n".encode("utf-8"),
        f"--{boundary}\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\n{filename}\r\n".encode("utf-8"),
        (
            f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{safe_fn}"\r\n'
            f"Content-Type: image/jpeg\r\n\r\n"
        ).encode("utf-8"),
        jpg,
        f"\r\n--{boundary}--\r\n".encode("utf-8"),
    ]
    body = b"".join(parts)
    up_req = urllib.request.Request(
        f"{base_url}/hub/api/media",
        data=body,
        headers={
            "Content-Type": f"multipart/form-data; boundary={boundary}",
            "Content-Length": str(len(body)),
            "Accept": "application/json",
        },
        method="POST",
    )
    try:
        with opener.open(up_req, timeout=20) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            return data.get("item") or data
    except urllib.error.HTTPError as exc:
        err_body = exc.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"发布截图失败 (HTTP {exc.code}): {err_body}") from None


def main() -> int:
    parser = argparse.ArgumentParser(description="云端一键抓取任意已接入设备的实时桌面截图")
    parser.add_argument("node", nargs="?", default="", help="目标设备 ID、设备名或别称（如 mac / win / 家里台式机）")
    parser.add_argument("display", nargs="?", default="0", help="显示器编号（默认 0），或 all 抓取全部")
    parser.add_argument("--list", action="store_true", help="列出当前全部可抓屏设备")
    parser.add_argument("--info", action="store_true", help="仅查询显示器列表与分辨率")
    parser.add_argument("--quality", type=int, default=78, help="JPEG 画质 40-95（默认 78）")
    parser.add_argument("--max-width", type=int, default=1440, help="最大宽度像素（默认 1440）")
    parser.add_argument("--publish", "--share", dest="publish", action="store_true", help="抓图后发布到临时媒体库并返回可内嵌 Markdown")
    parser.add_argument("--ttl", default="6h", help="配合 --publish 使用的过期时间（默认 6h）")
    parser.add_argument("--name", default="", help="配合 --publish 使用的自定义截图名称")
    parser.add_argument("--env-file", default="/opt/remote-agent-hub/env", help="中枢 env 文件路径")
    args = parser.parse_args()

    nodes = load_rdp_nodes(args.env_file)
    if args.list:
        for n in nodes:
            alias_text = f" 别称={','.join(n['aliases'])}" if n.get("aliases") else ""
            print(f"{n['id']}\t{n['name']}\tos={n.get('os', '?')}\trdp={n['rdpUrl']}{alias_text}")
        return 0

    if not args.node:
        parser.error("请指定目标设备 ID 或名称（可用 --list 查看所有设备）")

    target = resolve_rdp_node(args.node, nodes)
    if not target:
        avail = ", ".join(f"{n['name']}({n['id']})" for n in nodes)
        print(f"ERROR: 未找到支持远程抓屏的设备 {args.node!r}；可用设备：{avail}", file=sys.stderr)
        return 1

    token = target.get("token", "").strip()
    if not token:
        print(f"ERROR: 设备 {target['name']} ({target['id']}) 缺少访问令牌", file=sys.stderr)
        return 1

    rdp_url = target["rdpUrl"]
    cleanup_old_snaps()

    try:
        info = fetch_json(f"{rdp_url}/rdp/info", token)
    except urllib.error.URLError as e:
        print(f"ERROR: 无法连接 {target['name']} ({target['id']}) RDP 通道 ({rdp_url}): {e}", file=sys.stderr)
        return 2

    displays = info.get("displays") or []
    if args.info:
        print(f"node={target['id']} name={target['name']} os={info.get('os', target.get('os', '?'))} displays={len(displays)}")
        for d in displays:
            tag = "主屏" if d.get("primary") else "扩展"
            print(f"  display={d.get('id', 0)} {d.get('width')}x{d.get('height')} ({tag})")
        return 0

    if args.display == "all":
        targets = [int(d.get("id", 0)) for d in displays] or [0]
    else:
        try:
            targets = [int(args.display)]
        except ValueError:
            print(f"ERROR: 无效的显示器参数: {args.display}", file=sys.stderr)
            return 1

    node_label = target["name"] or target["id"]
    for did in targets:
        try:
            out_path, jpg = snap_display(rdp_url, token, target["id"], did, args.quality, args.max_width)
            size = len(jpg)
            dim = ""
            for d in displays:
                if int(d.get("id", -1)) == did:
                    dim = f" ({d.get('width')}x{d.get('height')})"
                    break
            print(f"{out_path}  [{size // 1024}KB]{dim}")
            if args.publish:
                pub_name = args.name.strip() if args.name and len(targets) == 1 else f"{node_label}_d{did}.jpg"
                item = publish_to_hub(jpg, pub_name, args.ttl, args.env_file)
                print(f"  URL:      {item.get('url', '')}")
                print(f"  Markdown: {item.get('markdown', '')}")
        except Exception as e:
            print(f"ERROR: 抓取或发布 {target['name']} ({target['id']}) 显示器 {did} 失败: {e}", file=sys.stderr)
            return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
