#!/usr/bin/env python3
"""
Link Hub 个人待办与重要通知管理 CLI（link-todo）
供云端 Agent 与定时自动化任务直接读写个人待办事项和重要通知提醒，
数据持久化保存在云端，并实时推送到桌面端/手机端左侧「待办与通知」角标与列表。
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
        self._login(password)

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

    def _login(self, password: str):
        self._req("POST", "/hub/api/auth/login", {"password": password})


def fmt_ts(ms: int) -> str:
    if not ms:
        return "-"
    dt = datetime.datetime.fromtimestamp(ms / 1000.0, tz=TZ)
    return dt.strftime("%Y-%m-%d %H:%M")


def parse_tags(raw: str):
    if not raw:
        return []
    return [x.strip() for x in raw.replace("，", ",").split(",") if x.strip()]


def build_client() -> HubClient:
    base_url = os.environ.get("LINK_HUB_URL", "http://127.0.0.1:4100").strip()
    password = load_env_value("OPENCODE_SERVER_PASSWORD") or load_env_value("HUB_PASSWORD")
    if not password:
        raise RuntimeError("未找到服务端登录口令（OPENCODE_SERVER_PASSWORD），无法连接本地 Link Hub")
    return HubClient(base_url, password)


def cmd_list(args, cli: HubClient):
    qs = {}
    if args.kind:
        qs["kind"] = args.kind
    if args.status:
        qs["status"] = args.status
    if args.unread:
        qs["unread"] = "1"
    path = "/hub/api/todos"
    if qs:
        path += "?" + urllib.parse.urlencode(qs)
    data = cli._req("GET", path)
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return
    summary = data.get("summary") or {}
    items = data.get("items") or []
    print(
        f"汇总: 待处理待办={summary.get('openTodos', 0)} | 处理中={summary.get('inProgressTodos', 0)} | "
        f"已完成={summary.get('doneTodos', 0)} | 未读通知={summary.get('unreadNotices', 0)}"
    )
    if not items:
        print("当前没有匹配的待办或通知。")
        return
    for it in items:
        kind = it.get("kind", "todo")
        prio = it.get("priority", "")
        if kind == "notice":
            flag = "未读" if not it.get("read") else "已读"
            line = f"{it['id']} | [通知/{prio}/{flag}] {it.get('title','')}"
        else:
            line = f"{it['id']} | [待办/{prio}/{it.get('status','open')}] {it.get('title','')}"
        extras = []
        if it.get("dueAt"):
            extras.append(f"截止={it['dueAt']}")
        if it.get("source"):
            extras.append(f"来源={it['source']}")
        if it.get("tags"):
            extras.append("标签=" + ",".join(it["tags"]))
        if it.get("note"):
            extras.append(f"备注={it['note']}")
        extras.append(f"更新={fmt_ts(it.get('updatedAt', 0))}")
        print(line + " (" + " | ".join(extras) + ")")
        if it.get("detail"):
            print(f"    说明: {it['detail']}")


def cmd_add(args, cli: HubClient):
    payload = {
        "kind": "todo",
        "title": args.title,
        "detail": args.detail or "",
        "priority": args.priority,
        "dueAt": args.due or "",
        "tags": parse_tags(args.tags or ""),
        "source": args.source or "AI 对话",
        "sessionId": args.session or "",
        "originSessionId": args.origin_session or "",
    }
    res = cli._req("POST", "/hub/api/todos", payload)
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已添加待办: {it.get('id')} | [{it.get('priority')}] {it.get('title')}")


def cmd_notify(args, cli: HubClient):
    payload = {
        "kind": "notice",
        "title": args.title,
        "detail": args.detail or "",
        "priority": args.level,
        "tags": parse_tags(args.tags or ""),
        "source": args.source or "自动化通知",
        "sessionId": args.session or "",
        "originSessionId": args.origin_session or "",
    }
    res = cli._req("POST", "/hub/api/todos", payload)
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已发送重要通知: {it.get('id')} | [{it.get('priority')}] {it.get('title')}")


def cmd_update(args, cli: HubClient):
    payload = {}
    if args.title is not None:
        payload["title"] = args.title
    if args.detail is not None:
        payload["detail"] = args.detail
    if args.priority is not None:
        payload["priority"] = args.priority
    if args.status is not None:
        payload["status"] = args.status
    if args.due is not None:
        payload["dueAt"] = args.due
    if args.tags is not None:
        payload["tags"] = parse_tags(args.tags)
    if args.note is not None:
        payload["note"] = args.note
    if args.read is not None:
        payload["read"] = args.read == "true"
    res = cli._req("PATCH", f"/hub/api/todos/{urllib.parse.quote(args.id, safe='')}", payload)
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已更新: {it.get('id')} | status={it.get('status')} read={it.get('read')} | {it.get('title')}")


def cmd_quick_status(status: str, args, cli: HubClient):
    payload = {"status": status}
    if getattr(args, "note", None) is not None:
        payload["note"] = args.note
    res = cli._req("PATCH", f"/hub/api/todos/{urllib.parse.quote(args.id, safe='')}", payload)
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已更新待办状态 ({status}): {it.get('id')} | {it.get('title')}")


def cmd_read(args, cli: HubClient):
    res = cli._req("PATCH", f"/hub/api/todos/{urllib.parse.quote(args.id, safe='')}", {"read": True})
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已标为已读: {it.get('id')} | {it.get('title')}")


def cmd_read_all(args, cli: HubClient):
    res = cli._req("POST", "/hub/api/todos/mark-all-read", {})
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    print(f"已将 {res.get('changed', 0)} 条通知标为已读。")


def cmd_convert(args, cli: HubClient):
    res = cli._req("POST", f"/hub/api/todos/{urllib.parse.quote(args.id, safe='')}/convert", {})
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    it = res.get("item") or {}
    print(f"已转为待办: {it.get('id')} | [{it.get('priority')}] {it.get('title')}")


def cmd_delete(args, cli: HubClient):
    res = cli._req("DELETE", f"/hub/api/todos/{urllib.parse.quote(args.id, safe='')}")
    if args.json:
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return
    print(f"已删除: {args.id}")


def main() -> int:
    parser = argparse.ArgumentParser(
        prog="link-todo",
        description="Link Hub 个人待办与重要通知管理 CLI（实时同步到桌面端/手机端角标与列表）",
    )
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_list = sub.add_parser("list", help="列出待办事项与通知")
    p_list.add_argument("--kind", choices=["all", "todo", "notice"], default="all")
    p_list.add_argument("--status", choices=["all", "open", "in_progress", "done"], default="all")
    p_list.add_argument("--unread", action="store_true", help="仅显示未读通知")
    p_list.add_argument("--json", action="store_true")

    p_add = sub.add_parser("add", help="新增一条个人待办")
    p_add.add_argument("title", help="待办标题")
    p_add.add_argument("--detail", default="", help="详细说明、背景或交付要点")
    p_add.add_argument("--priority", choices=["normal", "high", "urgent"], default="normal")
    p_add.add_argument("--due", default="", help="截止时间，如 '今天 18:00' 或 '2026-12-15'")
    p_add.add_argument("--tags", default="", help="标签（逗号分隔）")
    p_add.add_argument("--source", default="AI 对话", help="来源描述")
    p_add.add_argument("--session", default="", help="关联会话 ID")
    p_add.add_argument("--origin-session", default="", help="派发来源会话 ID（自动化场景使用）")
    p_add.add_argument("--json", action="store_true")

    p_notify = sub.add_parser("notify", help="写入一条重要通知提醒（默认未读并点亮角标）")
    p_notify.add_argument("title", help="通知标题")
    p_notify.add_argument("--detail", default="", help="通知正文/关键结论/处理建议")
    p_notify.add_argument("--level", choices=["info", "warn", "urgent"], default="warn")
    p_notify.add_argument("--tags", default="", help="标签（逗号分隔）")
    p_notify.add_argument("--source", default="自动化通知", help="来源描述")
    p_notify.add_argument("--session", default="", help="关联会话 ID")
    p_notify.add_argument("--origin-session", default="", help="派发来源会话 ID（自动化场景使用）")
    p_notify.add_argument("--json", action="store_true")

    p_start = sub.add_parser("start", help="将待办标为处理中")
    p_start.add_argument("id")
    p_start.add_argument("--note", default=None)
    p_start.add_argument("--json", action="store_true")

    p_done = sub.add_parser("done", help="将待办标为已完成")
    p_done.add_argument("id")
    p_done.add_argument("--note", default=None, help="完成结果备注")
    p_done.add_argument("--json", action="store_true")

    p_reopen = sub.add_parser("reopen", help="重新打开待办")
    p_reopen.add_argument("id")
    p_reopen.add_argument("--json", action="store_true")

    p_read = sub.add_parser("read", help="将指定通知标为已读")
    p_read.add_argument("id")
    p_read.add_argument("--json", action="store_true")

    p_rall = sub.add_parser("read-all", help="全部通知一键标已读")
    p_rall.add_argument("--json", action="store_true")

    p_conv = sub.add_parser("convert", help="将通知转为待办并标原通知为已读")
    p_conv.add_argument("id")
    p_conv.add_argument("--json", action="store_true")

    p_upd = sub.add_parser("update", help="更新待办或通知字段")
    p_upd.add_argument("id")
    p_upd.add_argument("--title", default=None)
    p_upd.add_argument("--detail", default=None)
    p_upd.add_argument("--priority", default=None)
    p_upd.add_argument("--status", choices=["open", "in_progress", "done"], default=None)
    p_upd.add_argument("--due", default=None)
    p_upd.add_argument("--tags", default=None)
    p_upd.add_argument("--note", default=None)
    p_upd.add_argument("--read", choices=["true", "false"], default=None)
    p_upd.add_argument("--json", action="store_true")

    p_del = sub.add_parser("delete", help="删除指定待办或通知")
    p_del.add_argument("id")
    p_del.add_argument("--json", action="store_true")

    args = parser.parse_args()
    try:
        cli = build_client()
        if args.cmd == "list":
            cmd_list(args, cli)
        elif args.cmd == "add":
            cmd_add(args, cli)
        elif args.cmd == "notify":
            cmd_notify(args, cli)
        elif args.cmd == "start":
            cmd_quick_status("in_progress", args, cli)
        elif args.cmd == "done":
            cmd_quick_status("done", args, cli)
        elif args.cmd == "reopen":
            cmd_quick_status("open", args, cli)
        elif args.cmd == "read":
            cmd_read(args, cli)
        elif args.cmd == "read-all":
            cmd_read_all(args, cli)
        elif args.cmd == "convert":
            cmd_convert(args, cli)
        elif args.cmd == "update":
            cmd_update(args, cli)
        elif args.cmd == "delete":
            cmd_delete(args, cli)
    except Exception as exc:
        print(f"错误: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
