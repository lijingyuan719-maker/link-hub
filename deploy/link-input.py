#!/usr/bin/env python3
"""
link-input: 经已授权的 LinkRDP 本地反向隧道向 Mac / Windows 发送远端键鼠与剪贴板操作

与 link-snap 走同一条满权限通道，完全绕开 mac_peekaboo 4.5.0 在微信/自绘应用上的
"did not return a confirmed outcome" 假报错，并原生支持与 link-snap 一致的屏幕坐标。

常用示例：
  link-input mac click 240 567 --snap                  # 点击逻辑坐标 (240,567) 并自动截屏
  link-input mac click 0.5 0.5                         # 点击屏幕正中（归一化 0~1 坐标）
  link-input mac dblclick 240 567                      # 双击
  link-input mac right-click 240 567                   # 右键点击
  link-input mac scroll 800 500 up --amount 8 --snap   # 在 (800,500) 向上滚动 8 档并截屏
  link-input mac drag 200 300 600 300                  # 拖拽
  link-input mac type "你好世界" --enter               # 直接输入 Unicode 文本并回车
  link-input mac combo cmd+c                           # 发送组合快捷键（支持 + 或空格分隔）
  link-input mac key enter                             # 按下单个功能键
  link-input mac clipboard --paste "多行中文消息"      # 写入剪贴板并自动 Cmd+V / Ctrl+V 粘贴
  link-input mac clipboard                             # 读取目标电脑当前剪贴板文本
  link-input mac batch --steps '[{"action":"click","x":240,"y":567},{"action":"type","text":"你好","enter":true}]' --snap
"""

import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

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

# 统一把常见按键别名映射到 Mac/Windows LinkRDP 均识别的标准 DOM key + code
KEY_ALIASES = {
    "enter": ("Enter", "Enter"),
    "return": ("Enter", "Enter"),
    "esc": ("Escape", "Escape"),
    "escape": ("Escape", "Escape"),
    "tab": ("Tab", "Tab"),
    "space": (" ", "Space"),
    "backspace": ("Backspace", "Backspace"),
    "bs": ("Backspace", "Backspace"),
    "delete": ("Delete", "Delete"),
    "del": ("Delete", "Delete"),
    "up": ("ArrowUp", "ArrowUp"),
    "arrowup": ("ArrowUp", "ArrowUp"),
    "down": ("ArrowDown", "ArrowDown"),
    "arrowdown": ("ArrowDown", "ArrowDown"),
    "left": ("ArrowLeft", "ArrowLeft"),
    "arrowleft": ("ArrowLeft", "ArrowLeft"),
    "right": ("ArrowRight", "ArrowRight"),
    "arrowright": ("ArrowRight", "ArrowRight"),
    "home": ("Home", "Home"),
    "end": ("End", "End"),
    "pageup": ("PageUp", "PageUp"),
    "pgup": ("PageUp", "PageUp"),
    "pagedown": ("PageDown", "PageDown"),
    "pgdn": ("PageDown", "PageDown"),
}
for _i in range(1, 13):
    KEY_ALIASES[f"f{_i}"] = (f"F{_i}", f"F{_i}")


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


def rdp_request(url: str, token: str, method: str = "GET", payload=None, timeout: int = 10) -> tuple:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    headers = {"Authorization": f"Bearer {token}"}
    data = None
    if payload is not None:
        data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with opener.open(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        try:
            err_obj = json.loads(body)
            msg = err_obj.get("message") or err_obj.get("error") or body
        except Exception:
            msg = body
        raise RuntimeError(f"HTTP {exc.code}: {msg}") from None


def fetch_info(rdp_url: str, token: str) -> dict:
    _, raw = rdp_request(f"{rdp_url}/rdp/info", token, method="GET", timeout=8)
    return json.loads(raw.decode("utf-8"))


def send_input(rdp_url: str, token: str, payload: dict) -> None:
    _, raw = rdp_request(f"{rdp_url}/rdp/input", token, method="POST", payload=payload, timeout=10)
    if raw:
        try:
            obj = json.loads(raw.decode("utf-8"))
            if isinstance(obj, dict) and obj.get("ok") is False:
                raise RuntimeError(obj.get("message") or obj.get("error") or str(obj))
        except json.JSONDecodeError:
            pass


def snap_display(rdp_url: str, token: str, node_id: str, display: int, quality: int = 78, max_width: int = 1440) -> tuple:
    sid = f"snap-{int(time.time() * 1000)}-{display}"
    url = f"{rdp_url}/rdp/frame?display={display}&quality={quality}&maxWidth={max_width}&sid={sid}&keyframe=1"
    _, raw = rdp_request(url, token, method="GET", timeout=12)
    idx = raw.find(b"\xff\xd8\xff")
    if idx < 0:
        raise RuntimeError(f"截屏未返回有效 JPEG 帧（bytes={len(raw)}）")
    jpg = raw[idx:]
    out_path = f"/tmp/link-snap-{safe_file_tag(node_id)}-d{display}.jpg"
    with open(out_path, "wb") as f:
        f.write(jpg)
    return out_path, len(jpg)


def parse_ref_size(ref_str: str):
    if not ref_str:
        return None
    m = re.match(r"^\s*(\d+)\s*[xX×,]\s*(\d+)\s*$", ref_str)
    if not m:
        raise ValueError(f"无效的 --ref 分辨率格式（应为 宽x高，例如 1710x1112）: {ref_str!r}")
    w, h = int(m.group(1)), int(m.group(2))
    if w <= 0 or h <= 0:
        raise ValueError(f"--ref 宽高必须大于 0: {ref_str!r}")
    return w, h


def parse_xy_pair(tokens: list) -> tuple:
    """支持 'x y' 或 'x,y' 两种坐标写法"""
    if len(tokens) == 1 and "," in tokens[0]:
        parts = [p.strip() for p in tokens[0].split(",")]
        if len(parts) != 2:
            raise ValueError(f"坐标格式错误（期望 x,y）: {tokens[0]!r}")
        return float(parts[0]), float(parts[1])
    if len(tokens) == 2:
        return float(tokens[0]), float(tokens[1])
    raise ValueError(f"坐标参数数量错误（期望 x y 或 x,y）: {tokens!r}")


def get_display_wh(info: dict, display_idx: int) -> tuple:
    displays = info.get("displays") or []
    for d in displays:
        if int(d.get("id", -1)) == display_idx:
            return int(d.get("width") or 1920), int(d.get("height") or 1080)
    if displays:
        d0 = displays[min(max(0, display_idx), len(displays) - 1)]
        return int(d0.get("width") or 1920), int(d0.get("height") or 1080)
    return 1920, 1080


def to_normalized(x: float, y: float, disp_w: int, disp_h: int, force_px: bool = False, ref_wh=None) -> tuple:
    """将逻辑像素或归一化坐标转为 LinkRDP 所需的 [0.0, 1.0] 归一化坐标"""
    if ref_wh is not None:
        rw, rh = ref_wh
        nx = x / max(1.0, float(rw - 1))
        ny = y / max(1.0, float(rh - 1))
        px_x, px_y = x, y
    elif not force_px and 0.0 <= x <= 1.0 and 0.0 <= y <= 1.0:
        nx, ny = x, y
        px_x = round(nx * max(1, disp_w - 1))
        px_y = round(ny * max(1, disp_h - 1))
    else:
        nx = x / max(1.0, float(disp_w - 1))
        ny = y / max(1.0, float(disp_h - 1))
        px_x, px_y = x, y
    nx = max(0.0, min(1.0, nx))
    ny = max(0.0, min(1.0, ny))
    return nx, ny, px_x, px_y


def parse_mods(mods_str: str) -> dict:
    out = {}
    if not mods_str:
        return out
    for raw in re.split(r"[,+\s]+", mods_str.strip()):
        k = raw.strip().lower()
        if not k:
            continue
        if k in ("ctrl", "control"):
            out["ctrl"] = True
        elif k in ("alt", "option"):
            out["alt"] = True
        elif k == "shift":
            out["shift"] = True
        elif k in ("cmd", "meta", "win", "super"):
            out["meta"] = True
        else:
            raise ValueError(f"不支持的修饰键: {raw!r}（可选: ctrl, alt/option, shift, cmd/win）")
    return out


def map_single_key(raw_key: str) -> tuple:
    k = (raw_key or "").strip()
    if not k:
        raise ValueError("按键名不能为空")
    low = k.lower()
    if low in KEY_ALIASES:
        return KEY_ALIASES[low]
    if len(k) == 1:
        ch = k
        if "a" <= ch.lower() <= "z":
            return ch, f"Key{ch.upper()}"
        if "0" <= ch <= "9":
            return ch, f"Digit{ch}"
        punct_map = {
            "-": "Minus", "=": "Equal", "[": "BracketLeft", "]": "BracketRight",
            "\\": "Backslash", ";": "Semicolon", "'": "Quote", ",": "Comma",
            ".": "Period", "/": "Slash", "`": "Backquote",
        }
        if ch in punct_map:
            return ch, punct_map[ch]
        return ch, ""
    return k, k


def make_common_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(add_help=False)
    p.add_argument("-d", "--display", type=int, default=0, help="目标显示器编号（默认 0 主屏）")
    p.add_argument("--px", action="store_true", help="强制按像素坐标解析（即使 x/y <= 1）")
    p.add_argument("--ref", default="", help="指定像素坐标参考宽高（默认自动采用 link-snap 同款逻辑分辨率）")
    p.add_argument("--snap", action="store_true", help="操作完成后等待片刻并自动截屏，输出 /tmp/link-snap-*.jpg")
    p.add_argument("--snap-delay", type=float, default=0.35, help="配合 --snap 使用的操作后等待秒数（默认 0.35）")
    p.add_argument("--env-file", default="/opt/remote-agent-hub/env", help="中枢 env 文件路径")
    return p


def build_parser() -> argparse.ArgumentParser:
    common = make_common_parser()
    parser = argparse.ArgumentParser(
        prog="link-input",
        description="经 LinkRDP 通道向 Mac / Windows 发送可靠远端键鼠与剪贴板输入（零 Peekaboo 假报错）",
    )
    parser.add_argument("--list", action="store_true", help="列出全部支持远程键鼠控制的设备")
    parser.add_argument("--env-file", default="/opt/remote-agent-hub/env", help="中枢 env 文件路径")

    sub = parser.add_subparsers(dest="action")

    p_click = sub.add_parser("click", parents=[common], help="鼠标点击（支持像素坐标或 0~1 归一化坐标）")
    p_click.add_argument("coords", nargs="+", help="坐标：x y 或 x,y")
    p_click.add_argument("--button", choices=["left", "right", "middle"], default="left", help="鼠标按键（默认 left）")
    p_click.add_argument("--double", action="store_true", help="双击")
    p_click.add_argument("--right", action="store_true", help="右键点击（等同 --button right）")
    p_click.add_argument("--mods", default="", help="附加修饰键（如 cmd,shift）")

    p_dbl = sub.add_parser("dblclick", parents=[common], help="鼠标左键双击")
    p_dbl.add_argument("coords", nargs="+", help="坐标：x y 或 x,y")
    p_dbl.add_argument("--mods", default="", help="附加修饰键")

    p_rclick = sub.add_parser("right-click", parents=[common], help="鼠标右键点击")
    p_rclick.add_argument("coords", nargs="+", help="坐标：x y 或 x,y")
    p_rclick.add_argument("--mods", default="", help="附加修饰键")

    p_move = sub.add_parser("move", parents=[common], help="移动鼠标指针")
    p_move.add_argument("coords", nargs="+", help="坐标：x y 或 x,y")

    p_drag = sub.add_parser("drag", parents=[common], help="按住鼠标从起点拖到终点")
    p_drag.add_argument("coords", nargs="+", help="起点与终点：x1 y1 x2 y2 或 x1,y1 x2,y2")
    p_drag.add_argument("--button", choices=["left", "right", "middle"], default="left", help="鼠标按键（默认 left）")
    p_drag.add_argument("--steps", type=int, default=12, help="平滑插值步数（默认 12）")

    p_scroll = sub.add_parser("scroll", parents=[common], help="在指定位置（默认屏幕中心）滚动滚轮")
    p_scroll.add_argument("params", nargs="+", help="格式：[x y | x,y] <up|down|left|right>")
    p_scroll.add_argument("--amount", type=int, default=5, help="滚动档数/次数（默认 5，约半屏）")
    p_scroll.add_argument("--step-delta", type=float, default=180.0, help="单次滚轮像素增量（默认 180）")
    p_scroll.add_argument("--delay-ms", type=int, default=35, help="多次滚动间隔毫秒（默认 35）")

    p_type = sub.add_parser("type", parents=[common], help="直接输入文本（支持中文 Unicode）")
    p_type.add_argument("text", help="要输入的文本内容")
    p_type.add_argument("--enter", action="store_true", help="输入后自动按 Enter")
    p_type.add_argument("--via-clipboard", action="store_true", help="改走剪贴板+粘贴（适合长段落或多行文本）")

    p_key = sub.add_parser("key", parents=[common], help="按下单个功能键或字符键")
    p_key.add_argument("key_name", help="按键名（如 enter / esc / tab / space / backspace / up / down / f5）")
    p_key.add_argument("--mods", default="", help="附加修饰键（如 cmd,shift）")

    p_combo = sub.add_parser("combo", parents=[common], help="发送组合快捷键（如 cmd+c / ctrl+v / cmd+space）")
    p_combo.add_argument("keys", nargs="+", help="快捷键，支持 cmd+c 或 cmd c")

    p_clip = sub.add_parser("clipboard", parents=[common], help="读取、写入或一键粘贴目标电脑剪贴板")
    p_clip.add_argument("--set", dest="set_text", default=None, help="写入目标电脑剪贴板")
    p_clip.add_argument("--paste", dest="paste_text", default=None, help="写入剪贴板并自动执行 Cmd+V / Ctrl+V")

    sub.add_parser("release", parents=[common], help="安全释放所有按下的鼠标键与修饰键")

    p_batch = sub.add_parser("batch", parents=[common], help="单次按顺序执行多步键鼠/剪贴板/等待动作序列（遇错即停）")
    p_batch.add_argument("--steps", default="", help="JSON 数组格式的动作序列；省略时从 stdin 读取")
    p_batch.add_argument("--file", dest="steps_file", default="", help="从指定 JSON 文件读取动作序列")
    p_batch.add_argument("--step-delay", default="120", help="相邻步骤默认间隔毫秒数（默认 120ms，也支持如 0.2s / 150ms）")
    p_batch.add_argument("--json", action="store_true", help="以结构化 JSON 输出各步执行结果")
    return parser


def parse_delay_ms(raw) -> float:
    """将步骤间隔解析为毫秒数，兼容 120 / '120' / '120ms' / '0.2s'。"""
    if raw is None or raw == "":
        return 120.0
    if isinstance(raw, (int, float)):
        v = float(raw)
        if v < 0:
            raise ValueError(f"延迟不能为负数: {raw!r}")
        return v
    s = str(raw).strip().lower()
    if s.endswith("ms"):
        v = float(s[:-2].strip())
    elif s.endswith("s"):
        v = float(s[:-1].strip()) * 1000.0
    else:
        v = float(s)
    if v < 0:
        raise ValueError(f"延迟不能为负数: {raw!r}")
    return v


def extract_step_xy(step: dict, required: bool = True):
    """从单步字典中提取 (x, y) 坐标，支持 x/y 或 coords:[x,y] 或 coords:'x,y'。"""
    if "x" in step and "y" in step and step["x"] is not None and step["y"] is not None:
        return float(step["x"]), float(step["y"])
    coords = step.get("coords")
    if isinstance(coords, (list, tuple)) and len(coords) == 2:
        return float(coords[0]), float(coords[1])
    if isinstance(coords, str) and coords.strip():
        parts = re.split(r"[\s,]+", coords.strip())
        return parse_xy_pair(parts)
    if required:
        raise ValueError("缺少坐标参数（请提供 x/y 或 coords:[x,y]）")
    return None


def extract_step_drag_xy(step: dict) -> tuple:
    if all(k in step and step[k] is not None for k in ("x1", "y1", "x2", "y2")):
        return float(step["x1"]), float(step["y1"]), float(step["x2"]), float(step["y2"])
    frm = step.get("from")
    to = step.get("to")
    if isinstance(frm, (list, tuple)) and len(frm) == 2 and isinstance(to, (list, tuple)) and len(to) == 2:
        return float(frm[0]), float(frm[1]), float(to[0]), float(to[1])
    coords = step.get("coords")
    if isinstance(coords, (list, tuple)) and len(coords) == 4:
        return float(coords[0]), float(coords[1]), float(coords[2]), float(coords[3])
    raise ValueError("drag 缺少起点/终点坐标（请提供 x1/y1/x2/y2 或 from/to）")


def normalize_batch_action(step: dict) -> str:
    raw = str(step.get("action") or step.get("op") or step.get("type") or "").strip().lower()
    aliases = {
        "right_click": "right-click",
        "rclick": "right-click",
        "double_click": "dblclick",
        "double-click": "dblclick",
        "wait": "sleep",
    }
    return aliases.get(raw, raw)


SUPPORTED_BATCH_ACTIONS = {
    "click", "dblclick", "right-click", "move", "scroll", "drag",
    "type", "key", "combo", "clipboard", "sleep", "release",
}


def load_and_validate_batch_steps(steps_arg: str, steps_file: str) -> list:
    if steps_file:
        with open(steps_file, "r", encoding="utf-8") as fh:
            raw_text = fh.read()
    elif steps_arg:
        raw_text = steps_arg
    else:
        if sys.stdin.isatty():
            raise ValueError("batch 需要通过 --steps '<JSON>'、--file <路径> 或 stdin 传入动作 JSON 数组")
        raw_text = sys.stdin.read()

    if not raw_text.strip():
        raise ValueError("batch 动作序列为空")
    try:
        parsed = json.loads(raw_text)
    except json.JSONDecodeError as exc:
        raise ValueError(f"batch JSON 解析失败: {exc}") from None

    if not isinstance(parsed, list) or len(parsed) == 0:
        raise ValueError("batch 输入必须是非空 JSON 数组")

    # 预先完成全量结构校验，避免执行到后半段才发现语法错误导致远端桌面临时半完成
    for idx, item in enumerate(parsed, start=1):
        if not isinstance(item, dict):
            raise ValueError(f"第 {idx} 步必须是 JSON 对象")
        act = normalize_batch_action(item)
        if act not in SUPPORTED_BATCH_ACTIONS:
            raise ValueError(f"第 {idx} 步包含不支持的动作 {act!r}（支持: {', '.join(sorted(SUPPORTED_BATCH_ACTIONS))}）")
        if act in ("click", "dblclick", "right-click", "move"):
            extract_step_xy(item, required=True)
            if item.get("mods"):
                parse_mods(str(item["mods"]))
        elif act == "drag":
            extract_step_drag_xy(item)
        elif act == "scroll":
            extract_step_xy(item, required=False)
            direction = str(item.get("direction") or item.get("dir") or "").strip().lower()
            if direction not in ("up", "down", "left", "right"):
                raise ValueError(f"第 {idx} 步 scroll 缺少有效 direction（up/down/left/right）")
        elif act == "type":
            if "text" not in item or item["text"] is None:
                raise ValueError(f"第 {idx} 步 type 缺少 text 字段")
        elif act == "key":
            kname = str(item.get("key") or item.get("key_name") or item.get("name") or "").strip()
            map_single_key(kname)
            if item.get("mods"):
                parse_mods(str(item["mods"]))
        elif act == "combo":
            raw_keys = item.get("keys")
            if isinstance(raw_keys, str):
                ks = [s.strip() for s in re.split(r"[+\s]+", raw_keys) if s.strip()]
            elif isinstance(raw_keys, list):
                ks = [str(s).strip() for s in raw_keys if str(s).strip()]
            else:
                ks = []
            if not ks:
                raise ValueError(f"第 {idx} 步 combo 缺少有效 keys")
        elif act == "sleep":
            if "ms" in item and item["ms"] is not None:
                val = parse_delay_ms(item["ms"])
            elif "seconds" in item and item["seconds"] is not None:
                val = float(item["seconds"]) * 1000.0
            elif "sec" in item and item["sec"] is not None:
                val = float(item["sec"]) * 1000.0
            elif "duration" in item and item["duration"] is not None:
                val = parse_delay_ms(item["duration"])
            else:
                raise ValueError(f"第 {idx} 步 sleep 缺少 ms 或 seconds 参数")
            if val < 0 or val > 60000:
                raise ValueError(f"第 {idx} 步 sleep 时长超出范围 (0~60000ms): {val}")
        elif act == "clipboard":
            pass
        if item.get("ref"):
            parse_ref_size(str(item["ref"]))
    return parsed


def execute_single_batch_step(
    step: dict,
    *,
    rdp_url: str,
    token: str,
    info: dict,
    target_os: str,
    default_display: int,
    default_px: bool,
    default_ref_wh,
) -> dict:
    """执行 batch 中的单步动作并返回可读摘要与可选附加数据。"""
    act = normalize_batch_action(step)
    display = int(step.get("display", default_display))
    force_px = bool(step.get("px", default_px))
    ref_wh = parse_ref_size(str(step["ref"])) if step.get("ref") else default_ref_wh
    disp_w, disp_h = get_display_wh(info, display)

    if act in ("click", "dblclick", "right-click"):
        x, y = extract_step_xy(step, required=True)
        nx, ny, px_x, px_y = to_normalized(x, y, disp_w, disp_h, force_px, ref_wh)
        mods = parse_mods(str(step.get("mods") or ""))
        button = str(step.get("button") or "left").lower()
        if button not in ("left", "right", "middle"):
            raise ValueError(f"不支持的鼠标按键: {button!r}")
        mouse_act = "click"
        if act == "dblclick" or bool(step.get("double")):
            mouse_act = "dblclick"
        elif act == "right-click" or bool(step.get("right")):
            button = "right"
        payload = {"type": "mouse", "action": mouse_act, "display": display, "button": button, "x": nx, "y": ny}
        payload.update(mods)
        send_input(rdp_url, token, payload)
        return {"action": act, "summary": f"{mouse_act}({button}) at {px_x:g},{px_y:g} (norm={nx:.3f},{ny:.3f})"}

    if act == "move":
        x, y = extract_step_xy(step, required=True)
        nx, ny, px_x, px_y = to_normalized(x, y, disp_w, disp_h, force_px, ref_wh)
        send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": display, "x": nx, "y": ny})
        return {"action": act, "summary": f"move to {px_x:g},{px_y:g} (norm={nx:.3f},{ny:.3f})"}

    if act == "drag":
        x1, y1, x2, y2 = extract_step_drag_xy(step)
        button = str(step.get("button") or "left").lower()
        if button not in ("left", "right", "middle"):
            raise ValueError(f"不支持的鼠标按键: {button!r}")
        nx1, ny1, px1, py1 = to_normalized(x1, y1, disp_w, disp_h, force_px, ref_wh)
        nx2, ny2, px2, py2 = to_normalized(x2, y2, disp_w, disp_h, force_px, ref_wh)
        steps_cnt = max(2, min(60, int(step.get("steps") or 12)))
        send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": display, "x": nx1, "y": ny1})
        time.sleep(0.02)
        send_input(rdp_url, token, {"type": "mouse", "action": "down", "display": display, "button": button, "x": nx1, "y": ny1})
        btn_mask = 2 if button == "right" else (4 if button == "middle" else 1)
        for s in range(1, steps_cnt + 1):
            ratio = s / float(steps_cnt)
            mx = nx1 + (nx2 - nx1) * ratio
            my = ny1 + (ny2 - ny1) * ratio
            time.sleep(0.015)
            send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": display, "buttons": btn_mask, "x": mx, "y": my})
        time.sleep(0.02)
        send_input(rdp_url, token, {"type": "mouse", "action": "up", "display": display, "button": button, "x": nx2, "y": ny2})
        return {"action": act, "summary": f"drag({button}) {px1:g},{py1:g} -> {px2:g},{py2:g}"}

    if act == "scroll":
        direction = str(step.get("direction") or step.get("dir") or "").strip().lower()
        xy = extract_step_xy(step, required=False)
        if xy is None:
            nx, ny, px_x, px_y = 0.5, 0.5, disp_w // 2, disp_h // 2
        else:
            nx, ny, px_x, px_y = to_normalized(xy[0], xy[1], disp_w, disp_h, force_px, ref_wh)
        amount = max(1, min(100, int(step.get("amount") or 5)))
        step_delta = max(20.0, min(600.0, float(step.get("step_delta", step.get("stepDelta", 180.0)))))
        delay_ms = int(step.get("delay_ms", step.get("delayMs", 35)))
        dx, dy = 0.0, 0.0
        if direction == "up":
            dy = -step_delta
        elif direction == "down":
            dy = step_delta
        elif direction == "left":
            dx = -step_delta
        elif direction == "right":
            dx = step_delta
        delay_s = max(0.0, min(1.0, delay_ms / 1000.0))
        for idx in range(amount):
            send_input(rdp_url, token, {
                "type": "mouse", "action": "wheel", "display": display,
                "x": nx, "y": ny, "deltaX": dx, "deltaY": dy,
            })
            if idx + 1 < amount and delay_s > 0:
                time.sleep(delay_s)
        return {"action": act, "summary": f"scroll {direction} x{amount} at {px_x:g},{px_y:g}"}

    if act == "type":
        text = str(step.get("text") or "")
        via_clip = bool(step.get("via_clipboard", step.get("viaClipboard", False)))
        enter = bool(step.get("enter", False))
        if via_clip:
            rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": text})
            time.sleep(0.05)
            paste_keys = ["cmd", "v"] if target_os == "macos" else ["ctrl", "v"]
            send_input(rdp_url, token, {"type": "combo", "keys": paste_keys})
        else:
            send_input(rdp_url, token, {"type": "text", "text": text})
        if enter:
            time.sleep(0.04)
            send_input(rdp_url, token, {"type": "key", "action": "tap", "key": "Enter", "code": "Enter"})
        return {"action": act, "summary": f"type {len(text)} chars" + (" + Enter" if enter else "")}

    if act == "key":
        kname = str(step.get("key") or step.get("key_name") or step.get("name") or "").strip()
        k_val, c_val = map_single_key(kname)
        mods_raw = str(step.get("mods") or "")
        mods = parse_mods(mods_raw)
        payload = {"type": "key", "action": "tap", "key": k_val, "code": c_val}
        payload.update(mods)
        send_input(rdp_url, token, payload)
        return {"action": act, "summary": f"key {kname}" + (f" (mods={mods_raw})" if mods_raw else "")}

    if act == "combo":
        raw_keys = step.get("keys")
        flat_keys = []
        if isinstance(raw_keys, str):
            flat_keys = [s.strip() for s in re.split(r"[+\s]+", raw_keys) if s.strip()]
        elif isinstance(raw_keys, list):
            for tok in raw_keys:
                for subtok in str(tok).split("+"):
                    s = subtok.strip()
                    if s:
                        flat_keys.append(s)
        send_input(rdp_url, token, {"type": "combo", "keys": flat_keys})
        return {"action": act, "summary": f"combo {'+'.join(flat_keys)}"}

    if act == "clipboard":
        if step.get("paste") is not None:
            txt = str(step["paste"])
            rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": txt})
            time.sleep(0.05)
            paste_keys = ["cmd", "v"] if target_os == "macos" else ["ctrl", "v"]
            send_input(rdp_url, token, {"type": "combo", "keys": paste_keys})
            return {"action": act, "summary": f"clipboard set+paste ({len(txt)} chars)"}
        if step.get("set") is not None:
            txt = str(step["set"])
            rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": txt})
            return {"action": act, "summary": f"clipboard set ({len(txt)} chars)"}
        _, raw = rdp_request(f"{rdp_url}/rdp/clipboard", token, method="GET")
        obj = json.loads(raw.decode("utf-8"))
        txt = str(obj.get("text", ""))
        return {"action": act, "summary": f"clipboard get ({len(txt)} chars)", "text": txt}

    if act == "sleep":
        if "ms" in step and step["ms"] is not None:
            ms = parse_delay_ms(step["ms"])
        elif "seconds" in step and step["seconds"] is not None:
            ms = float(step["seconds"]) * 1000.0
        elif "sec" in step and step["sec"] is not None:
            ms = float(step["sec"]) * 1000.0
        else:
            ms = parse_delay_ms(step.get("duration"))
        if ms > 0:
            time.sleep(ms / 1000.0)
        return {"action": act, "summary": f"sleep {ms:g}ms"}

    if act == "release":
        send_input(rdp_url, token, {"type": "mouse", "action": "release_all"})
        return {"action": act, "summary": "release_all"}

    raise ValueError(f"不支持的批量动作: {act!r}")


def main() -> int:
    argv = sys.argv[1:]
    # 兼容 --list / -h / --help 放在最前面
    if not argv or argv[0] in ("-h", "--help"):
        build_parser().print_help()
        print("\n调用格式：link-input <设备ID或名称> <click|dblclick|right-click|move|drag|scroll|type|key|combo|clipboard|release|batch> [参数...]")
        return 0

    if argv[0] == "--list":
        env_file = "/opt/remote-agent-hub/env"
        if "--env-file" in argv:
            idx = argv.index("--env-file")
            if idx + 1 < len(argv):
                env_file = argv[idx + 1]
        for n in load_rdp_nodes(env_file):
            alias_text = f" 别称={','.join(n['aliases'])}" if n.get("aliases") else ""
            print(f"{n['id']}\t{n['name']}\tos={n.get('os', '?')}\trdp={n['rdpUrl']}{alias_text}")
        return 0

    node_query = argv[0]
    rest = argv[1:]
    if not rest or rest[0] in ("-h", "--help"):
        build_parser().print_help()
        return 0

    parser = build_parser()
    args = parser.parse_args(rest)
    if not args.action:
        parser.error("请指定操作子命令（click / scroll / type / key / combo / clipboard 等）")

    nodes = load_rdp_nodes(args.env_file)
    target = resolve_rdp_node(node_query, nodes)
    if not target:
        avail = ", ".join(f"{n['name']}({n['id']})" for n in nodes)
        print(f"ERROR: 未找到支持远程控制的设备 {node_query!r}；可用设备：{avail}", file=sys.stderr)
        return 1

    token = target.get("token", "").strip()
    if not token:
        print(f"ERROR: 设备 {target['name']} ({target['id']}) 缺少访问令牌", file=sys.stderr)
        return 1

    rdp_url = target["rdpUrl"]
    try:
        info = fetch_info(rdp_url, token)
    except urllib.error.URLError as e:
        print(f"ERROR: 无法连接 {target['name']} ({target['id']}) LinkRDP 通道 ({rdp_url}): {e}", file=sys.stderr)
        return 2
    except Exception as e:
        print(f"ERROR: 读取 {target['name']} ({target['id']}) 状态失败: {e}", file=sys.stderr)
        return 3

    perms = info.get("permissions") or {}
    if perms and perms.get("accessibility") is False:
        hint = perms.get("hint") or "目标机尚未授予「辅助功能」权限"
        print(f"ERROR: {hint}", file=sys.stderr)
        return 3

    target_os = (info.get("os") or target.get("os") or "").lower()
    disp_w, disp_h = get_display_wh(info, args.display)
    try:
        ref_wh = parse_ref_size(args.ref)
    except ValueError as e:
        print(f"ERROR: {e}", file=sys.stderr)
        return 1

    try:
        summary = ""
        if args.action in ("click", "dblclick", "right-click"):
            x, y = parse_xy_pair(args.coords)
            nx, ny, px_x, px_y = to_normalized(x, y, disp_w, disp_h, args.px, ref_wh)
            mods = parse_mods(getattr(args, "mods", ""))
            button = getattr(args, "button", "left")
            act = "click"
            if args.action == "dblclick" or getattr(args, "double", False):
                act = "dblclick"
            elif args.action == "right-click" or getattr(args, "right", False):
                button = "right"
            payload = {"type": "mouse", "action": act, "display": args.display, "button": button, "x": nx, "y": ny}
            payload.update(mods)
            send_input(rdp_url, token, payload)
            summary = f"{act}({button}) at {px_x:g},{px_y:g} (norm={nx:.3f},{ny:.3f} on {disp_w}x{disp_h})"

        elif args.action == "move":
            x, y = parse_xy_pair(args.coords)
            nx, ny, px_x, px_y = to_normalized(x, y, disp_w, disp_h, args.px, ref_wh)
            send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": args.display, "x": nx, "y": ny})
            summary = f"move to {px_x:g},{px_y:g} (norm={nx:.3f},{ny:.3f})"

        elif args.action == "drag":
            cs = args.coords
            if len(cs) == 2 and "," in cs[0] and "," in cs[1]:
                x1, y1 = parse_xy_pair([cs[0]])
                x2, y2 = parse_xy_pair([cs[1]])
            elif len(cs) == 4:
                x1, y1, x2, y2 = float(cs[0]), float(cs[1]), float(cs[2]), float(cs[3])
            else:
                raise ValueError("drag 需要 4 个数字 (x1 y1 x2 y2) 或 2 对坐标 (x1,y1 x2,y2)")
            nx1, ny1, px1, py1 = to_normalized(x1, y1, disp_w, disp_h, args.px, ref_wh)
            nx2, ny2, px2, py2 = to_normalized(x2, y2, disp_w, disp_h, args.px, ref_wh)
            steps = max(2, min(60, args.steps))
            send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": args.display, "x": nx1, "y": ny1})
            time.sleep(0.02)
            send_input(rdp_url, token, {"type": "mouse", "action": "down", "display": args.display, "button": args.button, "x": nx1, "y": ny1})
            btn_mask = 2 if args.button == "right" else (4 if args.button == "middle" else 1)
            for s in range(1, steps + 1):
                ratio = s / float(steps)
                mx = nx1 + (nx2 - nx1) * ratio
                my = ny1 + (ny2 - ny1) * ratio
                time.sleep(0.015)
                send_input(rdp_url, token, {"type": "mouse", "action": "move", "display": args.display, "buttons": btn_mask, "x": mx, "y": my})
            time.sleep(0.02)
            send_input(rdp_url, token, {"type": "mouse", "action": "up", "display": args.display, "button": args.button, "x": nx2, "y": ny2})
            summary = f"drag({args.button}) {px1:g},{py1:g} -> {px2:g},{py2:g}"

        elif args.action == "scroll":
            ps = args.params
            direction = ps[-1].strip().lower()
            if direction not in ("up", "down", "left", "right"):
                raise ValueError(f"滚动方向必须为 up/down/left/right，收到: {ps[-1]!r}")
            coord_tokens = ps[:-1]
            if not coord_tokens:
                nx, ny, px_x, px_y = 0.5, 0.5, disp_w // 2, disp_h // 2
            else:
                x, y = parse_xy_pair(coord_tokens)
                nx, ny, px_x, px_y = to_normalized(x, y, disp_w, disp_h, args.px, ref_wh)
            amount = max(1, min(100, args.amount))
            step_delta = max(20.0, min(600.0, args.step_delta))
            dx, dy = 0.0, 0.0
            if direction == "up":
                dy = -step_delta
            elif direction == "down":
                dy = step_delta
            elif direction == "left":
                dx = -step_delta
            elif direction == "right":
                dx = step_delta
            delay_s = max(0.0, min(1.0, args.delay_ms / 1000.0))
            for idx in range(amount):
                send_input(rdp_url, token, {
                    "type": "mouse",
                    "action": "wheel",
                    "display": args.display,
                    "x": nx,
                    "y": ny,
                    "deltaX": dx,
                    "deltaY": dy,
                })
                if idx + 1 < amount and delay_s > 0:
                    time.sleep(delay_s)
            summary = f"scroll {direction} x{amount} at {px_x:g},{px_y:g} (norm={nx:.3f},{ny:.3f})"

        elif args.action == "type":
            if args.via_clipboard:
                rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": args.text})
                time.sleep(0.05)
                paste_keys = ["cmd", "v"] if target_os == "macos" else ["ctrl", "v"]
                send_input(rdp_url, token, {"type": "combo", "keys": paste_keys})
            else:
                send_input(rdp_url, token, {"type": "text", "text": args.text})
            if args.enter:
                time.sleep(0.04)
                send_input(rdp_url, token, {"type": "key", "action": "tap", "key": "Enter", "code": "Enter"})
            summary = f"type {len(args.text)} chars" + (" + Enter" if args.enter else "")

        elif args.action == "key":
            k_val, c_val = map_single_key(args.key_name)
            mods = parse_mods(args.mods)
            payload = {"type": "key", "action": "tap", "key": k_val, "code": c_val}
            payload.update(mods)
            send_input(rdp_url, token, payload)
            summary = f"key {args.key_name}" + (f" (mods={args.mods})" if args.mods else "")

        elif args.action == "combo":
            flat_keys = []
            for tok in args.keys:
                for subtok in tok.split("+"):
                    s = subtok.strip()
                    if s:
                        flat_keys.append(s)
            if not flat_keys:
                raise ValueError("combo 至少需要一个按键")
            send_input(rdp_url, token, {"type": "combo", "keys": flat_keys})
            summary = f"combo {'+'.join(flat_keys)}"

        elif args.action == "clipboard":
            if args.paste_text is not None:
                rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": args.paste_text})
                time.sleep(0.05)
                paste_keys = ["cmd", "v"] if target_os == "macos" else ["ctrl", "v"]
                send_input(rdp_url, token, {"type": "combo", "keys": paste_keys})
                summary = f"clipboard set+paste ({len(args.paste_text)} chars)"
            elif args.set_text is not None:
                rdp_request(f"{rdp_url}/rdp/clipboard", token, method="POST", payload={"text": args.set_text})
                summary = f"clipboard set ({len(args.set_text)} chars)"
            else:
                _, raw = rdp_request(f"{rdp_url}/rdp/clipboard", token, method="GET")
                obj = json.loads(raw.decode("utf-8"))
                print(obj.get("text", ""))
                return 0

        elif args.action == "release":
            send_input(rdp_url, token, {"type": "mouse", "action": "release_all"})
            summary = "release_all"

        elif args.action == "batch":
            steps = load_and_validate_batch_steps(args.steps, args.steps_file)
            step_delay_ms = parse_delay_ms(args.step_delay)
            total = len(steps)
            results = []
            for idx, step in enumerate(steps, start=1):
                act_name = normalize_batch_action(step)
                try:
                    res = execute_single_batch_step(
                        step,
                        rdp_url=rdp_url,
                        token=token,
                        info=info,
                        target_os=target_os,
                        default_display=args.display,
                        default_px=args.px,
                        default_ref_wh=ref_wh,
                    )
                    res["step"] = idx
                    results.append(res)
                except Exception as step_err:
                    err_payload = {
                        "ok": False,
                        "node": target["id"],
                        "display": args.display,
                        "total": total,
                        "completed": idx - 1,
                        "failedStep": idx,
                        "failedAction": act_name,
                        "error": str(step_err),
                        "results": results,
                    }
                    if args.json:
                        print(json.dumps(err_payload, ensure_ascii=False))
                    else:
                        print(
                            f"ERROR: batch 在第 {idx}/{total} 步 ({act_name}) 失败（已完成 {idx - 1}/{total} 步）: {step_err}",
                            file=sys.stderr,
                        )
                    return 3
                if idx < total:
                    next_act = normalize_batch_action(steps[idx])
                    custom_delay = step.get("delay_ms", step.get("after_ms"))
                    wait_ms = parse_delay_ms(custom_delay) if custom_delay is not None else (
                        0.0 if (act_name == "sleep" or next_act == "sleep") else step_delay_ms
                    )
                    if wait_ms > 0:
                        time.sleep(wait_ms / 1000.0)

            snap_info = None
            if args.snap:
                if args.snap_delay > 0:
                    time.sleep(args.snap_delay)
                out_path, sz = snap_display(rdp_url, token, target["id"], args.display)
                snap_info = {"path": out_path, "bytes": sz, "width": disp_w, "height": disp_h}

            if args.json:
                out_obj = {
                    "ok": True,
                    "node": target["id"],
                    "display": args.display,
                    "total": total,
                    "completed": total,
                    "results": results,
                }
                if snap_info:
                    out_obj["snap"] = snap_info
                print(json.dumps(out_obj, ensure_ascii=False))
            else:
                print(f"OK: {target['id']}[d{args.display}] batch completed {total}/{total} steps")
                for r in results:
                    line = f"  [{r['step']}/{total}] {r['summary']}"
                    if "text" in r:
                        line += f" -> {r['text']}"
                    print(line)
                if snap_info:
                    print(f"{snap_info['path']}  [{snap_info['bytes'] // 1024}KB] ({disp_w}x{disp_h})")
            return 0

        print(f"OK: {target['id']}[d{args.display}] {summary}")

        if args.snap:
            if args.snap_delay > 0:
                time.sleep(args.snap_delay)
            out_path, sz = snap_display(rdp_url, token, target["id"], args.display)
            print(f"{out_path}  [{sz // 1024}KB] ({disp_w}x{disp_h})")
        return 0

    except ValueError as e:
        print(f"ERROR: {e}", file=sys.stderr)
        return 1
    except urllib.error.URLError as e:
        print(f"ERROR: LinkRDP 网络连接失败: {e}", file=sys.stderr)
        return 2
    except Exception as e:
        print(f"ERROR: {e}", file=sys.stderr)
        return 3


if __name__ == "__main__":
    sys.exit(main())
