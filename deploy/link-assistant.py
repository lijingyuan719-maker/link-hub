#!/usr/bin/env python3
"""
Link Hub 专属助理档案自检索与工作台 CLI（link-assistant）
供云端 Agent 直接跨历次窗口、长期记忆（memory.md）与自动工作日志（worklog.md）检索历史记录，
避免用户手动翻找旧对话窗口。
"""

import argparse
import datetime
import http.cookiejar
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from zoneinfo import ZoneInfo

TZ = ZoneInfo("Asia/Shanghai")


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


class HubClient:
    def __init__(self, base_url: str, password: str):
        self.base_url = base_url.rstrip("/")
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(self.jar),
        )
        self._req("POST", "/hub/api/auth/login", {"password": password})

    def _req(self, method: str, path: str, payload=None):
        url = self.base_url + path
        data = None
        headers = {"Accept": "application/json"}
        if payload is not None:
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with self.opener.open(req, timeout=15) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw.strip() else {}
        except urllib.error.HTTPError as exc:
            body = exc.read().decode("utf-8", errors="replace")
            try:
                err_msg = json.loads(body).get("error") or body
            except Exception:
                err_msg = body
            raise RuntimeError(f"HTTP {exc.code}: {err_msg}") from None


def fmt_ts(ms: int) -> str:
    if not ms:
        return "-"
    dt = datetime.datetime.fromtimestamp(ms / 1000.0, tz=TZ)
    return dt.strftime("%Y-%m-%d %H:%M")


def build_client() -> HubClient:
    base_url = os.environ.get("LINK_HUB_URL", "http://127.0.0.1:4100").strip()
    password = load_env_value("OPENCODE_SERVER_PASSWORD") or load_env_value("HUB_PASSWORD")
    if not password:
        raise RuntimeError("未找到服务端登录口令（OPENCODE_SERVER_PASSWORD），无法连接本地 Link Hub")
    return HubClient(base_url, password)


def cmd_list(args, cli: HubClient):
    data = cli._req("GET", "/hub/api/assistants")
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    items = data.get("assistants") or []
    if not items:
        print("暂无专属助理。")
        return
    for it in items:
        mode = "并行" if it.get("concurrencyMode") == "parallel" else "排队"
        print(
            f"- {it.get('slug')} ({it.get('name')}): 模式={mode}(上限{it.get('maxConcurrency', 3)}) "
            f"| 活跃任务={it.get('activeTaskCount', 0)} 排队={it.get('queuedCount', 0)} "
            f"| 待办={it.get('openTodoCount', 0)} 巡检={it.get('activeAutoCount', 0)}"
        )


def cmd_search(args, cli: HubClient):
    q = urllib.parse.quote(args.query)
    slug = urllib.parse.quote(args.assistant)
    data = cli._req("GET", f"/hub/api/assistants/{slug}/search?q={q}&limit={args.limit}")
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    hits = data.get("hits") or []
    if not hits:
        print(f"未在助理「{args.assistant}」的记忆、工作日志与历次窗口中找到包含「{args.query}」的记录。")
        return
    src_map = {"memory": "长期记忆", "worklog": "工作日志", "session": "历史对话"}
    print(f"共命中 {len(hits)} 条记录（助理: {args.assistant}，关键词: {args.query}）：")
    for idx, h in enumerate(hits, 1):
        src = src_map.get(h.get("source"), h.get("source"))
        ts = fmt_ts(h.get("timestamp") or 0)
        extra = ""
        if h.get("source") == "session":
            role = "用户" if h.get("role") == "user" else "助理"
            extra = f" · {h.get('sessionTitle') or h.get('sessionId')} ({role})"
        print(f"{idx}. [{src}{extra}] ({ts})\n   {h.get('snippet', '')}")


def cmd_workspace(args, cli: HubClient):
    slug = urllib.parse.quote(args.assistant)
    data = cli._req("GET", f"/hub/api/assistants/{slug}/workspace")
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    ws = data.get("workspace") or {}
    todos = ws.get("todos") or []
    notices = ws.get("notices") or []
    autos = ws.get("automations") or []
    print(f"待办({len(todos)}) | 通知({len(notices)}) | 定时巡检({len(autos)})")
    for t in todos[:10]:
        print(f"  [待办/{t.get('status')}] {t.get('title')} (截止: {t.get('dueAt') or '-'})")
    for a in autos[:10]:
        st = "启用" if a.get("enabled") else "暂停"
        print(f"  [巡检/{st}] {a.get('name')} (上次: {a.get('lastStatus') or '-'})")
    wl = (ws.get("worklog") or "").strip()
    if wl:
        print("\n近期工作日志:")
        lines = wl.splitlines()[-args.lines :]
        print("\n".join(lines))


def cmd_dispatch(args, cli: HubClient):
    slug = urllib.parse.quote(args.assistant)
    payload = {"title": args.title, "prompt": args.prompt}
    if args.node:
        payload["nodeId"] = args.node
    if args.dir:
        payload["projectDir"] = args.dir
    data = cli._req("POST", f"/hub/api/assistants/{slug}/dispatch", payload)
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    t = data.get("task") or {}
    print(f"已派发后台任务: taskId={t.get('taskId', '')} | 标题={t.get('label', args.title)} | 完成后会自动汇报到主对话。")


def cmd_tasks(args, cli: HubClient):
    slug = urllib.parse.quote(args.assistant)
    data = cli._req("GET", f"/hub/api/assistants/{slug}/tasks")
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    tasks = data.get("tasks") or []
    recent = data.get("recentFinished") or []
    if not tasks and not recent:
        print("当前没有正在运行或近期完成的后台任务。")
        return
    if tasks:
        print(f"运行中的后台任务（{len(tasks)} 个，可直接用 link-assistant send {args.assistant} <taskId> \"<补充>\" 中途传话）：")
        for t in tasks:
            ls = t.get("liveState") or {}
            if isinstance(ls, dict) and ls.get("detail") and ls.get("kind") != "thinking":
                extra = ls.get("detail")
                if ls.get("kind") == "subagent" and ls.get("subagentSteps"):
                    extra = f"{extra}（第 {ls.get('subagentSteps')} 步）"
                step = f" · 状态: {extra}"
            elif t.get("currentStep"):
                step = f" · 当前步骤: {t.get('currentStep')}"
            else:
                step = ""
            print(f"- {t.get('taskId')} | {t.get('label')} (始于 {fmt_ts(t.get('startedAt') or 0)}{step})")
    else:
        print("当前没有正在运行的后台任务。")
    if recent:
        if tasks:
            print()
        print(f"近期已完成可续接任务（{len(recent)} 个，可用 link-assistant send {args.assistant} <taskId> \"<追问/补充>\" 原脉络续接）：")
        status_map = {"succeeded": "已完成", "failed": "失败", "interrupted": "已取消"}
        for f in recent[:10]:
            st = status_map.get(f.get("status"), f.get("status") or "-")
            summary = f" · {f.get('summary')}" if f.get("summary") else ""
            print(f"- {f.get('taskId')} | {f.get('label')} [{st} · {fmt_ts(f.get('finishedAt') or 0)}]{summary}")


def cmd_send(args, cli: HubClient):
    slug = urllib.parse.quote(args.assistant)
    tid = urllib.parse.quote(args.task_id)
    data = cli._req("POST", f"/hub/api/assistants/{slug}/tasks/{tid}/send", {"message": args.message})
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    t = data.get("task") or {}
    label = t.get("label") or args.task_id
    mode = data.get("mode") or "steered"
    if mode == "resumed":
        print(f"已按原脉络续接后台任务: taskId={args.task_id} | 标题={label} | 完成后会自动汇报到主对话。")
    else:
        print(f"已向运行中的后台任务发送补充指令: taskId={args.task_id} | 标题={label} | 将保留上下文采纳并继续完成。")


def cmd_cancel(args, cli: HubClient):
    slug = urllib.parse.quote(args.assistant)
    tid = urllib.parse.quote(args.task_id)
    cli._req("POST", f"/hub/api/assistants/{slug}/tasks/{tid}/cancel", {})
    print(f"已请求取消后台任务: {args.task_id}")


def main():
    parser = argparse.ArgumentParser(prog="link-assistant", description="Link 专属助理后台派单与档案自检索工具")
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_list = sub.add_parser("list", help="列出所有专属助理及状态")
    p_list.add_argument("--json", action="store_true")

    p_search = sub.add_parser("search", help="跨长期记忆、工作日志与历次窗口检索历史记录")
    p_search.add_argument("assistant", help="助理 slug 或 ID（如 office / tokenhub / compute / link-dev）")
    p_search.add_argument("query", help="检索关键词（支持空格分词多词匹配）")
    p_search.add_argument("--limit", type=int, default=12)
    p_search.add_argument("--json", action="store_true")

    p_ws = sub.add_parser("workspace", help="查看助理关联的待办、巡检与近期工作日志")
    p_ws.add_argument("assistant", help="助理 slug 或 ID")
    p_ws.add_argument("--lines", type=int, default=15)
    p_ws.add_argument("--json", action="store_true")

    p_disp = sub.add_parser("dispatch", help="由主助理派发一个独立后台子任务静默执行，完成后自动汇报")
    p_disp.add_argument("assistant", help="助理 slug 或 ID")
    p_disp.add_argument("--title", required=True, help="简短任务名（展示给用户看，如：查飞书席位）")
    p_disp.add_argument("--prompt", required=True, help="清晰独立的任务描述与验收要求")
    p_disp.add_argument("--node", default="", help="可选覆盖目标设备（支持设备 ID、名称或别称）")
    p_disp.add_argument("--dir", default="", help="可选覆盖工作目录")
    p_disp.add_argument("--json", action="store_true")

    p_tasks = sub.add_parser("tasks", help="查看该助理正在运行及近期已完成可续接的后台任务列表")
    p_tasks.add_argument("assistant", help="助理 slug 或 ID")
    p_tasks.add_argument("--json", action="store_true")

    p_send = sub.add_parser("send", help="向运行中或刚完成的后台任务原脉络追加补充/追问指令")
    p_send.add_argument("assistant", help="助理 slug 或 ID")
    p_send.add_argument("task_id", help="后台任务 taskId")
    p_send.add_argument("message", help="补充说明、调整方向或追问内容")
    p_send.add_argument("--json", action="store_true")

    p_cancel = sub.add_parser("cancel", help="取消指定后台任务")
    p_cancel.add_argument("assistant", help="助理 slug 或 ID")
    p_cancel.add_argument("task_id", help="后台任务 taskId")

    args = parser.parse_args()
    try:
        cli = build_client()
        if args.cmd == "list":
            cmd_list(args, cli)
        elif args.cmd == "search":
            cmd_search(args, cli)
        elif args.cmd == "workspace":
            cmd_workspace(args, cli)
        elif args.cmd == "dispatch":
            cmd_dispatch(args, cli)
        elif args.cmd == "tasks":
            cmd_tasks(args, cli)
        elif args.cmd == "send":
            cmd_send(args, cli)
        elif args.cmd == "cancel":
            cmd_cancel(args, cli)
    except Exception as exc:
        print(f"错误: {exc}", file=sys.stderr)
        sys.exit(1)


if __name__ == "__main__":
    main()
