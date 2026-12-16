#!/usr/bin/env python3
"""
Link Hub 云端持久化自动化管理 CLI（link-auto）
供云端 Agent 在长任务等待、定时巡检、周期汇报时直接创建/管理持久化云端自动化任务，
任务直接显示在前端左侧「⏰ 自动化」，服务重启不丢失，不占用当前会话 busy 状态。
"""

import argparse
import datetime
import http.cookiejar
import json
import os
import re
import sys
import urllib.error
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
        except Exception as exc:
            raise RuntimeError(f"请求 Link Hub 失败 ({url}): {exc}") from None

    def _login(self, password: str):
        self._req("POST", "/hub/api/auth/login", {"password": password})

    def list_tasks(self):
        return self._req("GET", "/hub/api/automations")

    def create_task(self, payload: dict):
        return self._req("POST", "/hub/api/automations", payload)

    def patch_task(self, task_id: str, payload: dict):
        return self._req("PATCH", f"/hub/api/automations/{task_id}", payload)

    def run_task(self, task_id: str):
        return self._req("POST", f"/hub/api/automations/{task_id}/run", {})

    def delete_task(self, task_id: str):
        return self._req("DELETE", f"/hub/api/automations/{task_id}")


def parse_duration_minutes(spec: str) -> int:
    s = spec.strip().lower()
    m = re.fullmatch(r"(\d+)\s*([mh]?)", s)
    if not m:
        raise ValueError(f"无效时间间隔 '{spec}'，支持示例: 30m / 2h / 45")
    num = int(m.group(1))
    unit = m.group(2) or "m"
    return num * 60 if unit == "h" else num


def parse_once_target_ms(in_spec: str, at_spec: str) -> int:
    now = datetime.datetime.now(TZ)
    if in_spec:
        mins = parse_duration_minutes(in_spec)
        if mins < 1:
            raise ValueError("--in 延迟至少为 1m")
        return int((now + datetime.timedelta(minutes=mins)).timestamp() * 1000)
    if at_spec:
        s = at_spec.strip().replace("T", " ")
        for fmt in ("%Y-%m-%d %H:%M", "%Y-%m-%d %H:%M:%S", "%H:%M"):
            try:
                dt = datetime.datetime.strptime(s, fmt)
                if fmt == "%H:%M":
                    dt = now.replace(hour=dt.hour, minute=dt.minute, second=0, microsecond=0)
                    if dt <= now:
                        dt += datetime.timedelta(days=1)
                else:
                    dt = dt.replace(tzinfo=TZ)
                return int(dt.timestamp() * 1000)
            except ValueError:
                continue
        raise ValueError(f"无效触发时间 '{at_spec}'，支持格式: 'YYYY-MM-DD HH:MM' 或 'HH:MM'")
    raise ValueError("once 模式必须提供 --in（如 40m）或 --at（如 '2026-12-08 18:30'）")


def fmt_ts(ms: int) -> str:
    if not ms:
        return "-"
    return datetime.datetime.fromtimestamp(ms / 1000.0, TZ).strftime("%Y-%m-%d %H:%M")


def build_common_payload(args) -> dict:
    payload = {
        "name": args.name.strip(),
        "prompt": args.prompt.strip(),
        "nodeId": args.node.strip(),
        "enabled": True,
    }
    if args.dir:
        payload["projectDir"] = args.dir.strip()
    if args.session:
        payload["sessionMode"] = "reuse_session"
        payload["sessionId"] = args.session.strip()
    else:
        payload["sessionMode"] = args.session_mode
    if args.origin_session:
        payload["originSessionId"] = args.origin_session.strip()
    if args.precheck:
        payload["precheckCmd"] = args.precheck.strip()
    if args.precheck_timeout:
        payload["precheckTimeoutSec"] = args.precheck_timeout
    if args.provider and not args.model.strip():
        raise ValueError("指定 --provider 时请同时指定 --model")
    if args.model:
        payload["model"] = {"providerID": args.provider or "agy", "id": args.model.strip()}
    return payload


def add_common_create_args(p: argparse.ArgumentParser):
    p.add_argument("--name", required=True, help="任务名称（会直接展示在左侧 ⏰ 自动化列表）")
    p.add_argument("--prompt", required=True, help="到点自动发送给 Agent 的完整执行指令")
    p.add_argument("--node", default="mac", help="目标设备 ID、名称或别称（如 mac / win / 家里台式机 / cloud），默认 mac")
    p.add_argument("--dir", default="", help="目标工作目录（建议显式指定）")
    p.add_argument("--session", default="", help="绑定当前会话 ID（传入则自动启用 reuse_session 回到原对话继续）")
    p.add_argument("--origin-session", default="", help="记录派发该自动化的来源会话 ID（用于待办/通知一键回到派发上下文）")
    p.add_argument("--precheck", default="", help="0-Token 前置探针命令（仅输出 PRECHECK_OK_IDLE 时跳过唤醒 AI）")
    p.add_argument("--precheck-timeout", type=int, default=0, help="前置探针超时秒数（默认 25s）")
    p.add_argument(
        "--session-mode",
        default="new_session",
        choices=["new_session", "reuse_session"],
        help="未传 --session 时的会话策略，默认 new_session",
    )
    p.add_argument("--provider", choices=["agy", "codex"], help="指定模型所属引擎，旧命令默认 agy")
    p.add_argument("--model", default="", help="指定 Link 模型 ID，例如 --provider codex --model gpt-6.3-astra@low")
    p.add_argument("--json", action="store_true", help="以原始 JSON 输出结果")


def main():
    parser = argparse.ArgumentParser(
        prog="link-auto",
        description="Link Hub 云端持久化自动化管理 CLI（服务重启不丢，直连左侧 ⏰ 自动化）",
    )
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_list = sub.add_parser("list", help="列出所有云端自动化任务")
    p_list.add_argument("--json", action="store_true")

    p_once = sub.add_parser("once", help="创建单次延迟/定时任务（执行一次后自动停用）")
    add_common_create_args(p_once)
    p_once.add_argument("--in", dest="in_spec", default="", help="相对延迟，如 20m / 40m / 2h")
    p_once.add_argument("--at", dest="at_spec", default="", help="北京时间绝对时刻，如 '2026-12-08 18:30' 或 '18:30'")

    p_iv = sub.add_parser("interval", help="创建固定间隔周期巡检任务（>= 5m，任务结束后可 delete 清理）")
    add_common_create_args(p_iv)
    p_iv.add_argument("--every", required=True, help="间隔时长，如 15m / 30m / 1h")

    p_daily = sub.add_parser("daily", help="创建每日固定时间任务")
    add_common_create_args(p_daily)
    p_daily.add_argument("--at", required=True, help="北京时间 HH:MM，如 09:00")

    p_cron = sub.add_parser("cron", help="创建 Cron 表达式定时任务")
    add_common_create_args(p_cron)
    p_cron.add_argument("--expr", required=True, help="标准 5 段 Cron（北京时间），如 '0 9 * * 1-5'")

    for act, help_text in [
        ("pause", "暂停指定自动化任务"),
        ("resume", "恢复启用指定自动化任务"),
        ("run", "立即手动触发一次指定任务"),
        ("delete", "删除指定自动化任务"),
    ]:
        p_act = sub.add_parser(act, help=help_text)
        p_act.add_argument("id", help="自动化任务 ID（如 auto_...）")
        p_act.add_argument("--json", action="store_true")

    args = parser.parse_args()
    password = load_env_value("OPENCODE_SERVER_PASSWORD")
    if not password:
        print("错误: 无法读取 OPENCODE_SERVER_PASSWORD，请检查 /opt/remote-agent-hub/env", file=sys.stderr)
        sys.exit(1)
    base_url = os.environ.get("LINK_HUB_BASE_URL", "http://127.0.0.1:4100")

    try:
        client = HubClient(base_url, password)
        if args.cmd == "list":
            res = client.list_tasks()
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
                return
            tasks = res.get("automations") or []
            if not tasks:
                print("当前没有已配置的云端自动化任务。")
                return
            for t in tasks:
                st = "启用" if t.get("enabled") else "暂停"
                sid = t.get("sessionId") or "-"
                print(
                    f"{t.get('id')} | [{st}] {t.get('name')} | kind={t.get('scheduleKind')} "
                    f"| next={fmt_ts(t.get('nextRunAt', 0))} | mode={t.get('sessionMode')} ({sid}) "
                    f"| runs={t.get('runCount', 0)} | last={t.get('lastStatus') or '-'}"
                )
            return

        if args.cmd in ("once", "interval", "daily", "cron"):
            payload = build_common_payload(args)
            if args.cmd == "once":
                payload["scheduleKind"] = "once"
                payload["runAt"] = parse_once_target_ms(args.in_spec, args.at_spec)
            elif args.cmd == "interval":
                mins = parse_duration_minutes(args.every)
                payload["scheduleKind"] = "interval"
                payload["intervalMins"] = mins
            elif args.cmd == "daily":
                payload["scheduleKind"] = "daily"
                payload["timeOfDay"] = args.at.strip()
            elif args.cmd == "cron":
                payload["scheduleKind"] = "cron"
                payload["cronExpr"] = args.expr.strip()
            res = client.create_task(payload)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
                return
            t = res.get("automation") or {}
            print(
                f"已创建云端自动化任务: {t.get('id')} | {t.get('name')} | "
                f"nextRunAt={fmt_ts(t.get('nextRunAt', 0))} | sessionMode={t.get('sessionMode')} "
                f"sessionId={t.get('sessionId') or '-'}"
            )
            return

        if args.cmd == "pause":
            res = client.patch_task(args.id, {"enabled": False})
        elif args.cmd == "resume":
            res = client.patch_task(args.id, {"enabled": True})
        elif args.cmd == "run":
            res = client.run_task(args.id)
        elif args.cmd == "delete":
            res = client.delete_task(args.id)
        else:
            raise RuntimeError(f"未知命令: {args.cmd}")

        if args.json:
            print(json.dumps(res, ensure_ascii=False, indent=2))
        else:
            print(f"操作成功 ({args.cmd}): {args.id}")
    except Exception as exc:
        print(f"错误: {exc}", file=sys.stderr)
        sys.exit(1)


if __name__ == "__main__":
    main()
