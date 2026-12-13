#!/usr/bin/env bash
# Link Hub 防打断安全热更新脚本（Drain-and-Restart）
# 用法：
#   link-safe-reload                  # 连续三次确认会话和远控均空闲后切换 .new 并重启
#   link-safe-reload --timer          # 供 systemd timer 周期巡检使用：无 .new 或当前繁忙时正常退出，下次继续
#   link-safe-reload --check          # 仅检查当前活跃会话数与预发布文件状态，不重启
#   link-safe-reload --restart-only   # 仅等待空闲后重启服务（不要求 .new 文件）
#   link-safe-reload --allow-legacy-healthz  # 仅用于从旧版本（无 busyCount 字段）首次升级过渡
# 可通过 /etc/default/link-safe-reload 或环境变量覆盖默认路径与参数。

set -euo pipefail

if [[ -f /etc/default/link-safe-reload ]]; then
  # shellcheck disable=SC1091
  source /etc/default/link-safe-reload
fi

LINK_HUB_BIN="${LINK_HUB_BIN:-/opt/link-hub/bin/link-server}"
LINK_HUB_NEW_BIN="${LINK_HUB_NEW_BIN:-${LINK_HUB_BIN}.new}"
LINK_HUB_SERVICE="${LINK_HUB_SERVICE:-link-hub.service}"
LINK_HUB_HEALTH_URL="${LINK_HUB_HEALTH_URL:-http://127.0.0.1:4100/hub/healthz}"
LINK_HUB_POLL_SEC="${LINK_HUB_POLL_SEC:-2}"
LINK_HUB_IDLE_STREAK="${LINK_HUB_IDLE_STREAK:-3}"
LINK_HUB_MAX_WAIT_SEC="${LINK_HUB_MAX_WAIT_SEC:-3600}"
LINK_HUB_LOCK_FILE="${LINK_HUB_LOCK_FILE:-/run/link-safe-reload.lock}"
LINK_HUB_LEGACY_WAIT_SEC="${LINK_HUB_LEGACY_WAIT_SEC:-15}"

CHECK_ONLY=0
RESTART_ONLY=0
ALLOW_LEGACY=0
TIMER_MODE=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --check|--dry-run)
      CHECK_ONLY=1
      shift
      ;;
    --timer)
      TIMER_MODE=1
      LINK_HUB_MAX_WAIT_SEC=45
      shift
      ;;
    --restart-only)
      RESTART_ONLY=1
      shift
      ;;
    --allow-legacy-healthz)
      ALLOW_LEGACY=1
      shift
      ;;
    --max-wait)
      LINK_HUB_MAX_WAIT_SEC="$2"
      shift 2
      ;;
    --idle-streak)
      LINK_HUB_IDLE_STREAK="$2"
      shift 2
      ;;
    --poll-interval)
      LINK_HUB_POLL_SEC="$2"
      shift 2
      ;;
    --legacy-wait-sec)
      LINK_HUB_LEGACY_WAIT_SEC="$2"
      shift 2
      ;;
    -h|--help)
      sed -n '2,9p' "$0"
      exit 0
      ;;
    *)
      echo "[link-safe-reload] 未知参数: $1" >&2
      exit 2
      ;;
  esac
done

log() {
  printf '[link-safe-reload %s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*"
}

# 读取健康检查 JSON，输出 tab 分隔字段：ok|err status busySupported busyCount pendingUpdate frontendVersion
query_health() {
  python3 - "$LINK_HUB_HEALTH_URL" <<'PY'
import json, sys, urllib.request
url = sys.argv[1]
try:
    with urllib.request.urlopen(url, timeout=3) as resp:
        data = json.loads(resp.read().decode("utf-8"))
except Exception as exc:
    print(f"err\t{exc}")
    sys.exit(0)
status = str(data.get("status", ""))
has_busy = "busyCount" in data and data.get("busySupported") is True
busy_supported = "1" if has_busy else "0"
# 旧版升级时健康接口仅报告会话数；新版同时纳入独立统计的远控连接。
busy_count = str(int(data["busyCount"]) + int(data.get("activeRdp", 0))) if has_busy else "-1"
pending = "1" if data.get("pendingUpdate") else "0"
ver = str(data.get("frontendVersion", ""))
print(f"ok\t{status}\t{busy_supported}\t{busy_count}\t{pending}\t{ver}")
PY
}

check_staged_file() {
  if [[ -f "$LINK_HUB_NEW_BIN" && -s "$LINK_HUB_NEW_BIN" ]]; then
    return 0
  fi
  return 1
}

if [[ "$CHECK_ONLY" -eq 1 ]]; then
  IFS=$'\t' read -r qstate f1 f2 f3 f4 f5 <<< "$(query_health)"
  if [[ "$qstate" != "ok" ]]; then
    log "健康检查失败 ($LINK_HUB_HEALTH_URL): $f1"
    exit 1
  fi
  staged_desc="无"
  if check_staged_file; then
    sz="$(stat -c '%s' "$LINK_HUB_NEW_BIN" 2>/dev/null || stat -f '%z' "$LINK_HUB_NEW_BIN")"
    sha="$(sha256sum "$LINK_HUB_NEW_BIN" 2>/dev/null | awk '{print $1}' || shasum -a 256 "$LINK_HUB_NEW_BIN" | awk '{print $1}')"
    staged_desc="就绪 (${sz} bytes, sha256=${sha:0:12}...)"
  fi
  log "服务: $LINK_HUB_SERVICE | status=$f1 | frontendVersion=$f5 | busySupported=$f2 | busyCount=$f3 | pendingUpdate(server)=$f4 | 预发布文件($LINK_HUB_NEW_BIN)=$staged_desc"
  exit 0
fi

# 周期巡检模式：无预发布文件时静默退出，零开销
if [[ "$TIMER_MODE" -eq 1 && "$RESTART_ONLY" -eq 0 ]] && ! check_staged_file; then
  exit 0
fi

# 非 --check 模式：加文件锁防止并发热更新互相冲突
exec 9>"$LINK_HUB_LOCK_FILE"
if ! flock -n 9; then
  if [[ "$TIMER_MODE" -eq 1 ]]; then
    exit 0
  fi
  log "已有另一个 link-safe-reload 任务正在等待空闲切换，退出避免冲突"
  exit 1
fi

if [[ "$RESTART_ONLY" -eq 0 ]]; then
  if ! check_staged_file; then
    if [[ "$TIMER_MODE" -eq 1 ]]; then
      exit 0
    fi
    log "错误: 未找到非空预发布文件 $LINK_HUB_NEW_BIN，拒绝执行重启" >&2
    exit 1
  fi
fi

start_ts="$(date +%s)"
idle_hits=0
last_log_ts=0

log "开始等待所有活跃会话空闲（service=$LINK_HUB_SERVICE, 连续空闲阈值=${LINK_HUB_IDLE_STREAK} 次 × ${LINK_HUB_POLL_SEC}s, 最长等待=${LINK_HUB_MAX_WAIT_SEC}s）"

while true; do
  if [[ "$RESTART_ONLY" -eq 0 ]] && ! check_staged_file; then
    log "预发布文件 $LINK_HUB_NEW_BIN 已由其他任务完成切换，退出等待"
    exit 0
  fi
  now_ts="$(date +%s)"
  elapsed=$(( now_ts - start_ts ))
  if (( elapsed >= LINK_HUB_MAX_WAIT_SEC )); then
    if [[ "$TIMER_MODE" -eq 1 ]]; then
      log "本轮巡检窗口内仍有活跃会话，留待下一分钟继续检测（不打断对话）"
      exit 0
    fi
    log "已达最长等待时间 ${LINK_HUB_MAX_WAIT_SEC}s，仍有会话运行或服务状态不可判定；为避免打断对话，已取消本次重启" >&2
    exit 2
  fi

  IFS=$'\t' read -r qstate status busy_supported busy_count pending_srv ver <<< "$(query_health)"
  if [[ "$qstate" != "ok" || "$status" != "ok" ]]; then
    idle_hits=0
    if (( now_ts - last_log_ts >= 10 )); then
      log "健康检查暂不可用 (${status})，继续等待 (${elapsed}s/${LINK_HUB_MAX_WAIT_SEC}s)..."
      last_log_ts="$now_ts"
    fi
    sleep "$LINK_HUB_POLL_SEC"
    continue
  fi

  if [[ "$busy_supported" != "1" ]]; then
    if [[ "$ALLOW_LEGACY" -eq 1 ]]; then
      log "检测到旧版服务端尚未暴露 busyCount，按 --allow-legacy-healthz 等待 ${LINK_HUB_LEGACY_WAIT_SEC}s 后执行一次性过渡切换..."
      sleep "$LINK_HUB_LEGACY_WAIT_SEC"
      break
    fi
    log "错误: 当前运行中的服务端未返回 busySupported=true/busyCount，无法确认是否空闲！若为首次从旧版升级，请显式传入 --allow-legacy-healthz" >&2
    exit 3
  fi

  if [[ "$busy_count" -eq 0 ]]; then
    idle_hits=$(( idle_hits + 1 ))
    log "当前活跃会话数 = 0（连续空闲 ${idle_hits}/${LINK_HUB_IDLE_STREAK}）"
    if (( idle_hits >= LINK_HUB_IDLE_STREAK )); then
      break
    fi
  else
    idle_hits=0
    if (( now_ts - last_log_ts >= 10 )); then
      log "仍有 ${busy_count} 个活跃会话或远控连接，继续等待 (${elapsed}s/${LINK_HUB_MAX_WAIT_SEC}s)..."
      last_log_ts="$now_ts"
    fi
  fi

  sleep "$LINK_HUB_POLL_SEC"
done

if [[ "$RESTART_ONLY" -eq 0 ]]; then
  if ! check_staged_file; then
    log "错误: 切换前预发布文件 $LINK_HUB_NEW_BIN 已消失，取消重启" >&2
    exit 1
  fi
  chmod 0755 "$LINK_HUB_NEW_BIN"
  mv -f "$LINK_HUB_NEW_BIN" "$LINK_HUB_BIN"
  log "已原子替换二进制: $LINK_HUB_NEW_BIN -> $LINK_HUB_BIN"
fi

log "所有会话已空闲，正在平滑重启 $LINK_HUB_SERVICE..."
systemctl restart "$LINK_HUB_SERVICE"

for _ in $(seq 1 15); do
  sleep 1
  IFS=$'\t' read -r qstate status busy_supported busy_count pending_srv ver <<< "$(query_health)"
  if [[ "$qstate" == "ok" && "$status" == "ok" ]]; then
    log "热更新完成！服务已就绪 (frontendVersion=${ver}, busySupported=${busy_supported}, busyCount=${busy_count})"
    exit 0
  fi
done

log "警告: 重启后 15s 内健康检查未返回 ok，请检查 journalctl -u $LINK_HUB_SERVICE" >&2
exit 1
