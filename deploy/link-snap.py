#!/usr/bin/env python3
"""
link-snap: 云端一键抓取受控 Mac / Windows 任意显示器高清截图（经本地 LinkRDP 反向隧道）

用法：
  link-snap mac              # 抓取 Mac 主屏，输出 /tmp/link-snap-mac-d0.jpg
  link-snap mac 1            # 抓取 Mac 扩展屏（显示器 2）
  link-snap mac all          # 抓取 Mac 全部显示器
  link-snap win              # 抓取 Windows 主屏
  link-snap --info mac|win   # 查看目标电脑全部显示器分辨率
"""

import argparse
import glob
import json
import os
import sys
import time
import urllib.error
import urllib.request

NODE_PORTS = {
    "mac": ("127.0.0.1:18201", "MAC_MCP_TOKEN"),
    "win": ("127.0.0.1:18202", "WIN_MCP_TOKEN"),
}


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


def resolve_token(env_key: str, env_file: str) -> str:
    val = os.environ.get(env_key, "").strip()
    if val:
        return val
    return load_env_file(env_file).get(env_key, "").strip()


def cleanup_old_snaps(max_age_sec: int = 600) -> None:
    now = time.time()
    for p in glob.glob("/tmp/link-snap-*.jpg"):
        try:
            if now - os.path.getmtime(p) > max_age_sec:
                os.remove(p)
        except OSError:
            pass


def fetch_json(url: str, token: str, timeout: int = 8) -> dict:
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {token}"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def snap_display(addr: str, token: str, node: str, display: int, quality: int, max_width: int) -> str:
    sid = f"snap-{int(time.time() * 1000)}-{display}"
    url = f"http://{addr}/rdp/frame?display={display}&quality={quality}&maxWidth={max_width}&sid={sid}&keyframe=1"
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {token}"})
    with urllib.request.urlopen(req, timeout=12) as resp:
        raw = resp.read()
    # 剥离 LinkRDP 二进制帧头（定位 JPEG SOI 魔数 0xFF 0xD8 0xFF）
    idx = raw.find(b"\xff\xd8\xff")
    if idx < 0:
        raise RuntimeError(f"未在返回数据中找到有效 JPEG 帧（bytes={len(raw)}）")
    jpg = raw[idx:]
    out_path = f"/tmp/link-snap-{node}-d{display}.jpg"
    with open(out_path, "wb") as f:
        f.write(jpg)
    return out_path, len(jpg)


def main() -> int:
    parser = argparse.ArgumentParser(description="云端一键抓取 Mac/Windows 实时桌面截图")
    parser.add_argument("node", choices=["mac", "win"], help="目标节点：mac 或 win")
    parser.add_argument("display", nargs="?", default="0", help="显示器编号（默认 0），或 all 抓取全部")
    parser.add_argument("--info", action="store_true", help="仅查询显示器列表与分辨率")
    parser.add_argument("--quality", type=int, default=78, help="JPEG 画质 40-95（默认 78）")
    parser.add_argument("--max-width", type=int, default=1440, help="最大宽度像素（默认 1440）")
    parser.add_argument("--env-file", default="/opt/remote-agent-hub/env", help="中枢 env 文件路径")
    args = parser.parse_args()

    addr, token_key = NODE_PORTS[args.node]
    token = resolve_token(token_key, args.env_file)
    if not token:
        print(f"ERROR: 未找到 {token_key}（请检查环境变量或 {args.env_file}）", file=sys.stderr)
        return 1

    cleanup_old_snaps()

    try:
        info = fetch_json(f"http://{addr}/rdp/info", token)
    except urllib.error.URLError as e:
        print(f"ERROR: 无法连接 {args.node} RDP 通道 ({addr}): {e}", file=sys.stderr)
        return 2

    displays = info.get("displays") or []
    if args.info:
        print(f"node={args.node} os={info.get('os', '?')} displays={len(displays)}")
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

    for did in targets:
        try:
            out_path, size = snap_display(addr, token, args.node, did, args.quality, args.max_width)
            dim = ""
            for d in displays:
                if int(d.get("id", -1)) == did:
                    dim = f" ({d.get('width')}x{d.get('height')})"
                    break
            print(f"{out_path}  [{size // 1024}KB]{dim}")
        except Exception as e:
            print(f"ERROR: 抓取 {args.node} 显示器 {did} 失败: {e}", file=sys.stderr)
            return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
