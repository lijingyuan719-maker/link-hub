# -*- coding: utf-8 -*-
"""
Link Windows 远程桌面无控制台守护脚本（通过 pythonw.exe 运行）。
支持守护 rdp-agent (18092)、rdp-p2p (18094) 与 rdp-tunnel (SSH 反向隧道)，
所有路径与隧道参数均通过命令行参数或环境变量注入，不含任何个人配置。
"""
import argparse
import os
import signal
import subprocess
import time
from datetime import datetime

MAX_LOG_BYTES = 10 * 1024 * 1024
_stop_requested = False
_active_proc = None


def _rotate_log(path: str) -> None:
    if os.path.exists(path) and os.path.getsize(path) > MAX_LOG_BYTES:
        bak = path + ".1"
        if os.path.exists(bak):
            os.remove(bak)
        os.replace(path, bak)


def _write_log(path: str, msg: str) -> None:
    ts = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
    with open(path, "a", encoding="utf-8") as fp:
        fp.write(f"[{ts}] [rdp_guardian pid={os.getpid()}] {msg}\n")


def _handle_sig(signum, frame) -> None:
    global _stop_requested
    _stop_requested = True
    if _active_proc is not None and _active_proc.poll() is None:
        try:
            _active_proc.terminate()
        except Exception:
            pass


def main() -> int:
    global _active_proc
    parser = argparse.ArgumentParser(description="Link Windows RDP 无控制台守护脚本")
    parser.add_argument("target", choices=["rdp-agent", "rdp-p2p", "rdp-tunnel"])
    parser.add_argument("--bin-dir", default=os.environ.get("MESHPILOT_RDP_BIN_DIR", os.path.dirname(os.path.abspath(__file__))))
    parser.add_argument("--log-dir", default=os.environ.get("MESHPILOT_LOG_DIR", os.path.join(os.path.expanduser("~"), ".meshpilot", "logs")))
    parser.add_argument("--mcp-config", default=os.environ.get("MESHPILOT_MCP_CONFIG", ""))
    parser.add_argument("--ssh-host", default=os.environ.get("MESHPILOT_SSH_HOST", ""))
    parser.add_argument("--ssh-key", default=os.environ.get("MESHPILOT_SSH_KEY", ""))
    parser.add_argument("--remote-port", type=int, default=int(os.environ.get("MESHPILOT_RDP_REMOTE_PORT", "18202")))
    parser.add_argument("--local-port", type=int, default=int(os.environ.get("MESHPILOT_RDP_LOCAL_PORT", "18092")))
    args = parser.parse_args()

    os.makedirs(args.log_dir, exist_ok=True)
    log_path = os.path.join(args.log_dir, f"{args.target}.log")
    pid_path = os.path.join(args.log_dir, f"{args.target}.pid")
    guard_pid_path = os.path.join(args.log_dir, f"{args.target}-guard.pid")

    proc_env = os.environ.copy()
    if args.mcp_config:
        proc_env["MESHPILOT_MCP_CONFIG"] = args.mcp_config

    if args.target == "rdp-agent":
        cmd = [os.path.join(args.bin_dir, "MeshPilotRdp.exe")]
        cwd = args.bin_dir
        retry_sec = 3
        label = f"Windows 远程桌面代理 ({args.local_port})"
    elif args.target == "rdp-p2p":
        cmd = [os.path.join(args.bin_dir, "meshpilot-p2p.exe")]
        cwd = args.bin_dir
        retry_sec = 5
        label = "Windows 远程桌面 P2P 加速服务 (18094)"
    else:
        if not args.ssh_host:
            _write_log(log_path, "缺少 --ssh-host 或 MESHPILOT_SSH_HOST，拒绝启动隧道。")
            return 2
        cmd = [r"C:\WINDOWS\System32\OpenSSH\ssh.exe"]
        if args.ssh_key:
            cmd.extend(["-i", args.ssh_key, "-o", "IdentitiesOnly=yes"])
        cmd.extend([
            "-N", "-T",
            "-o", "BatchMode=yes",
            "-o", "StrictHostKeyChecking=accept-new",
            "-o", "ExitOnForwardFailure=yes",
            "-o", "ServerAliveInterval=15",
            "-o", "ServerAliveCountMax=3",
            "-o", "ConnectionAttempts=3",
            "-R", f"127.0.0.1:{args.remote_port}:127.0.0.1:{args.local_port}",
            args.ssh_host,
        ])
        cwd = args.bin_dir
        retry_sec = 5
        label = f"远程桌面 SSH 反向隧道 ({args.remote_port}->{args.local_port})"

    with open(guard_pid_path, "w", encoding="ascii") as fp:
        fp.write(str(os.getpid()))

    signal.signal(signal.SIGTERM, _handle_sig)
    signal.signal(signal.SIGINT, _handle_sig)
    creation_flags = getattr(subprocess, "CREATE_NO_WINDOW", 0x08000000)

    while not _stop_requested:
        try:
            _rotate_log(log_path)
            _write_log(log_path, f"正在启动 {label}...")
            with open(log_path, "a", encoding="utf-8", buffering=1) as log_fp:
                _active_proc = subprocess.Popen(
                    cmd,
                    cwd=cwd,
                    env=proc_env,
                    stdout=log_fp,
                    stderr=subprocess.STDOUT,
                    creationflags=creation_flags,
                )
                with open(pid_path, "w", encoding="ascii") as pid_fp:
                    pid_fp.write(str(_active_proc.pid))
                rc = _active_proc.wait()
            _active_proc = None
            if _stop_requested:
                _write_log(log_path, f"{label} 已按请求停止，退出码={rc}。")
                break
            _write_log(log_path, f"{label} 已退出，退出码={rc}，{retry_sec} 秒后自动重启...")
        except Exception as exc:
            _write_log(log_path, f"守护循环异常：{exc!r}")
        if not _stop_requested:
            time.sleep(retry_sec)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
