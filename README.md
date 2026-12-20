# Link Hub (林克)

**Self-Hosted Multi-Device AI Agent Hub & Low-Bandwidth Remote Desktop** — Control your **macOS**, **Windows**, and **Linux** computers from your **phone** or browser, combining **24/7 background AI coding agents (MCP)** with **one-click H.264 / WebRTC remote desktop** and **extensionless live Chrome DevTools windows**.

[English](./README.md) | [简体中文](./README.zh-CN.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Backend-Go%20Single%20Binary-00ADD8?logo=go&logoColor=white)](./server)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows%20%7C%20Linux%20%7C%20Android%20%7C%20PWA-2ea44f)](#architecture)
[![Protocols](https://img.shields.io/badge/Protocols-MCP%20%7C%20WebRTC%20P2P%20%7C%20H.264%20%7C%20CDP-6f42c1)](#core-capabilities)

---

## Why Link Hub Exists (The Pain Points It Solves)

If you use AI coding agents (**Antigravity CLI**, **OpenCode**, **Claude Code / Codex-style workflows**) across **both a Mac and a Windows PC**, and want to steer them **from your phone on the go**, you quickly hit a wall with existing tools:

- **Terminal-only mobile bridges have no screen**: When an AI agent hits an SSO login, CAPTCHA, macOS permission dialog, or a broken frontend layout, you cannot see or click the desktop without switching to a separate remote desktop app.
- **Traditional remote desktop tools (RustDesk / Parsec / TeamViewer / ToDesk) have no AI workspace**: You cannot run 24/7 asynchronous multi-machine AI tasks, share MCP tools across Mac & Windows, circle a bug on screen to ask AI, or fork conversations.
- **Browser extensions break on real logins**: Sandboxed headless browsers lose your cookies/2FA, while extensions add maintenance friction.
- **Heavy video streams lag on cheap cloud servers**: Standard RDP/VNC struggles on 5–6 Mbps VPS bandwidth and lacks comfortable phone gestures (two-finger scroll, trackpad drag-lock, mobile shortcut strip).

**Link Hub solves all of these in a single self-hosted Go binary**: let AI run autonomously across your Mac, Windows, and Linux machines over **MCP**, and jump into **60–240 KB/s H.264/WebRTC Remote Desktop** or **floating live Chrome DevTools previews** in one click whenever a human touch is needed.

---

## 中文简介（痛点速览）

> 完整中文文档请查看 👉 **[README.zh-CN.md](./README.zh-CN.md)**

**Link（林克）** 是一个可自部署的**个人全终端 AI Agent 中枢 + 低带宽远程桌面工作台**，帮你用一部手机或任意浏览器同时操控家里的 **Mac、Windows 与 Linux 电脑**：

- **AI 24/7 云端异步干活 + 人工 1 秒接管**：日常任务交给云端 AI 通过 MCP 跨设备执行；遇到登录验证、弹窗或界面微调，直接切进内置远程桌面或悬浮 Chrome 调试窗手动点一下，甚至可以在屏幕上**圈选标号直接问 AI**。
- **小水管 VPS 也能丝滑远控**：Windows 端 DXGI + 硬件 H.264（WebCodecs 硬解，720p 30–45fps 仅需 60–240 KB/s），macOS 端 ScreenCaptureKit 脏瓦片差分（静止 0 KB/s），并支持后台 WebRTC P2P 直连打洞（0 云流量）。
- **真正的多屏独立窗口跨窗拖窗**：把受控电脑的多块显示器拉成各自独立的系统窗口，直接在两个窗口之间流畅拖动远端窗口，无需同窗竖杠拼屏。
- **手机端丝滑远程操控**：全模式双指上下/左右惯性滚动、焦点捏合缩放、双击按住左键拖拽、速度曲线触控板、移动端横向快捷指令条与软键盘自动避让。

---

## How Link Hub Compares

| Capability | **Link Hub** | Pure Remote Desktop (RustDesk / Parsec / ToDesk) | Mobile CLI Bridges (Switchboard / AgentsRoom) | Single-OS MCP Plugins (Windows-MCP / macOS-Use) |
| :--- | :---: | :---: | :---: | :---: |
| **24/7 Cloud AI Agent Workspace (Web/PWA/Mobile)** | ✅ | ❌ | ✅ | ❌ |
| **Multi-Device MCP Orchestration (Mac + Win + Linux)** | ✅ | ❌ | Partial | Single OS |
| **Built-In Low-Bandwidth H.264 + WebRTC P2P Remote Desktop** | ✅ | ✅ | ❌ | ❌ |
| **Multi-Monitor Independent Windows + Cross-Window Drag** | ✅ | Partial | ❌ | ❌ |
| **Mobile Two-Finger Scroll, Trackpad & Drag-Lock Gestures** | ✅ | ✅ | ❌ | ❌ |
| **Annotate / Circle on Remote Screen to Ask AI** | ✅ | ❌ | ❌ | ❌ |
| **Extensionless Floating Live Chrome DevTools (Shared Real Cookies)** | ✅ | ❌ | ❌ | ❌ |
| **Hardware Privacy Blackout Screen & Mac ↔ Win Streaming File Transfer** | ✅ | Partial | ❌ | ❌ |
| **Zero-Build Single Go Binary Deployment** | ✅ | ❌ | Partial | ❌ |

---

[自迭代检查、语音资源与三端发布](deploy/自迭代发布.md)

## Architecture

```mermaid
flowchart LR
  subgraph Clients["Multi-Platform Clients (Link)"]
    Web["Web / Mobile PWA"]
    MacApp["macOS Native App (Swift WKWebView)"]
    WinApp["Windows Native App (WinForms WebView2)"]
    AndApp["Android Native App (Kotlin WebView)"]
  end

  subgraph Cloud["Linux Cloud Hub (Single Go Binary)"]
    Hub["Link Server (:4100)<br/>WebSocket + H.264/JPEG RDP + CDP Preview + Cross-File + P2P Signal"]
    Brain["Agent Runtime Adapter<br/>(Antigravity agy CLI / Codex CLI / OpenCode API)"]
  end

  subgraph Nodes["Controlled Devices (SSH Reverse Tunnel + MCP / RDP / P2P)"]
    MacNode["macOS Node (:18101 / :18201)<br/>MCP Proxy + ScreenCaptureKit RDP + Chrome CDP + P2P"]
    WinNode["Windows Node (:18102 / :18202)<br/>MCP Proxy + DXGI/H.264/WASAPI RDP + Chrome CDP + ADB + P2P"]
    LinuxNode["Linux Local Workspace"]
  end

  Clients <-->|"HTTPS + WSS (Bearer / HttpOnly Cookie)"| Hub
  Clients -.->|"WebRTC UDP P2P Direct (0 Cloud Bandwidth)"| Nodes
  Hub <-->|"Streaming RPC / JSONL Tail"| Brain
  Brain -->|"MCP HTTP Proxy"| MacNode
  Brain -->|"MCP HTTP Proxy"| WinNode
  Brain -->|"Local Shell"| LinuxNode
```

---

## Core Capabilities

### 1. Codex / ChatGPT-Grade Multi-Device AI Workspace
- **Interleaved Chronological Timeline**: Renders thinking/tool-call blocks and commentary paragraphs in true chronological order (`Working` → text → `Thinking` / `Working` → final answer), with a live bottom status indicator while a turn is still running.
- **Multi-Session Concurrency & Steering**: Per-session WebSocket subscriptions allow running parallel AI tasks across your Mac, Windows, and Linux workspaces simultaneously, with mid-stream interruption and instant follow-up.
- **Conversation Forking & Smart Organization**: Branch a new conversation from any historical message (`⑂ Fork`), one-click AI smart title generation (`✨`), drag-and-drop project/session organization, and batch archiving.
- **Zero-Build Single Binary + Native Shells**: Pure Go `embed.FS` serves the full responsive Web/PWA frontend with zero Node build pipeline, paired with lightweight native wrappers for macOS (Swift), Windows (.NET WinForms + WebView2), and Android (Kotlin).

### 2. Low-Bandwidth Adaptive Remote Desktop (Built-In)
- **DXGI + Hardware H.264 (WebCodecs Hardware Decode)**: Windows automatically probes `h264_amf` / `h264_nvenc` / `h264_qsv` / `libx264` with DXGI `ddagrab` (plus static-desktop wake pulse), delivering **30–45 fps at 1280×720 in 60–240 KB/s**.
- **8×6 Dirty-Tile Progressive JPEG Fallback**: Automatic fallback for macOS ScreenCaptureKit or non-WebCodecs browsers, consuming **0 KB/s** on idle screens.
- **Silent Background WebRTC P2P Hole-Punching**: Cross-platform Go sidecar (`p2p-agent`, `pion/webrtc/v4`) opens the cloud stream instantly for fast first-frame display, then upgrades to direct UDP P2P (**0 cloud bandwidth**) whenever NAT permits.
- **True Multi-Monitor Detached Windows & Cross-Window Dragging**: Tear each remote monitor out into its own independent OS window (`↗` or `⧉ Separate Windows`), arrange them freely across your physical monitors, and drag remote Mac/Windows windows smoothly across them via synchronized global screen-coordinate routing.
- **Mobile-First Remote Touch Engine**: Modeled on RustDesk/Moonlight touch state machines — universal two-finger vertical/horizontal scrolling with inertial glide (both Direct and Trackpad modes), focal-point pinch zoom, double-tap-and-hold left-button drag lock, velocity-curved trackpad with zoomed auto-pan, scrollable mobile shortcut strip (`Esc`, `Copy`, `Paste`, `Undo`, `Enter`, `Tab`, `Switch Window`), and `visualViewport` soft-keyboard adaptation.
- **Annotate-to-AI ("Circle & Ask AI") & Picture-in-Picture**: Collapse the remote desktop into a draggable PiP window above chat, or click **Ask AI** to draw numbered pins/circles on the live screen and attach them straight to your prompt.
- **WASAPI System Audio, Privacy Blackout & Zero-Disk Mac ↔ Win Transfer**: Native Windows loopback audio (`IMA-ADPCM` ~12 KB/s), OS-level privacy blackout (`WDA_EXCLUDEFROMCAPTURE` / `NSWindow.sharingType = .none`), and memory-streamed (`io.Copy`) Mac ↔ Windows file transfer with zero cloud disk storage.

### 3. Floating Stackable Chrome Debug Windows (Zero Extension)
- Connects directly to your Mac or Windows desktop Chrome over **Chrome DevTools Protocol (CDP)** via MCP — **100% shared real login sessions & cookies, zero browser extension required**.
- Open multiple stacked or tiled floating browser previews directly over the chat workspace, interact via click/type/scroll (including mobile two-finger scroll), and inspect live **Console** and **Network** logs in a built-in DevTools drawer.

---

## Repository Structure

```text
link-hub/
├── server/                # Go cloud hub server + embedded zero-build PWA frontend
│   ├── main.go            # HTTP server, auth, Gzip, static assets & REST APIs
│   ├── ws.go              # Per-session WebSocket multiplexer
│   ├── rdp.go             # H.264/JPEG remote desktop, audio, privacy & P2P signaling proxy
│   ├── rdp_files.go       # Zero-disk streaming file transfer (Device ↔ Browser / Mac ↔ Win)
│   ├── browser_preview.go # Extensionless Chrome CDP floating preview & DevTools API
│   ├── nodes.go           # Multi-device node registry, health checks & env config
│   ├── adapter*.go        # Agent runtime adapters (Antigravity agy CLI / Codex / OpenCode)
│   └── web/               # Vanilla HTML/CSS/JS PWA (index.html, style.css, app.js, rdp.js, browser-dock.js)
├── p2p-agent/             # Cross-platform WebRTC P2P sidecar (Go + pion/webrtc/v4)
├── windows/               # Windows native wrapper (.NET WinForms + WebView2)
│   └── rdp-agent/         # Windows RDP agent (DXGI+H.264 / WASAPI / Privacy / Files)
├── macos/                 # macOS native wrapper (Swift + WKWebView + menu bar)
│   └── rdp-agent/         # macOS RDP agent (ScreenCaptureKit / CGEvent / Privacy / Files)
├── android/               # Android native wrapper (Kotlin WebView)
└── deploy/                # .env.example, mcp-proxy templates & systemd unit
```

---

## Quick Start

### 1. Build & Deploy the Linux Cloud Hub

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o link-server .
```

Configure environment variables using [`deploy/.env.example`](./deploy/.env.example) and [`deploy/systemd-link-hub.service`](./deploy/systemd-link-hub.service). Put Nginx or Caddy in front with HTTPS and WebSocket/SSE proxying enabled for `/hub/api/ws`, `/hub/api/rdp/ws`, and `/hub/api/events` (`proxy_buffering off`).

### 2. Connect Your Mac & Windows Nodes

1. **MCP Bridge**: Run `mcp-proxy` on each machine (see `deploy/mcp-proxy.*.example.json`) and forward local `:18080` to the cloud hub (`:18101` for macOS, `:18102` for Windows).
2. **Remote Desktop & WebRTC P2P (Optional)**:
   - **Windows**: Build `windows/rdp-agent/MeshPilotRdp.csproj` (place `ffmpeg.exe` alongside it for DXGI + hardware H.264) on `127.0.0.1:18092` and `p2p-agent` on `127.0.0.1:18094`. Run `windows/rdp-agent/install_tasks.ps1` to register auto-start scheduled tasks.
   - **macOS**: Run `bash macos/rdp-agent/setup_signing_cert.sh` once to create a 10-year local `codeSign` certificate and build `/Applications/LinkRDP.app` (bundles `link-p2p` and installs a `LaunchAgent`). Grant Screen Recording & Accessibility once; subsequent rebuilds via `bash macos/rdp-agent/build_and_sign.sh` preserve macOS TCC permissions automatically.
   - **Reverse SSH Tunnels**:

```bash
# macOS -> Cloud Hub MCP (:18101) & RDP (:18201)
ssh -N -R 127.0.0.1:18101:127.0.0.1:18080 -R 127.0.0.1:18201:127.0.0.1:18091 user@your-server

# Windows -> Cloud Hub MCP (:18102) & RDP (:18202)
ssh -N -R 127.0.0.1:18102:127.0.0.1:18080 -R 127.0.0.1:18202:127.0.0.1:18092 user@your-server
```

### 3. Open Link on Any Device

- **Web / Phone PWA**: Visit your HTTPS URL and choose **Add to Home Screen**.
- **macOS / Windows / Android**: Build the lightweight native shells in [`macos/`](./macos), [`windows/`](./windows), or [`android/`](./android).

---

## Frequently Asked Questions (FAQ)

**Can I control both my Mac and Windows PC from my phone with an AI coding agent?**  
Yes. Link Hub connects both machines to one cloud hub via reverse SSH tunnels + MCP, lets you switch target devices and project folders per chat session, and includes a mobile-optimized remote desktop with two-finger scrolling and virtual trackpad when you need direct GUI control.

**Does it work on a low-bandwidth VPS (e.g., 5–6 Mbps cloud server)?**  
Yes. Windows streams hardware-encoded H.264 via DXGI (`60–240 KB/s` at 720p 30–45fps), macOS uses dirty-tile JPEG (`0 KB/s` when static), and the built-in WebRTC P2P sidecar automatically upgrades to direct UDP (`0` cloud bandwidth) whenever your network allows NAT traversal.

**How does the floating Chrome preview keep my logins without a browser extension?**  
It talks directly to your real desktop Chrome instance over Chrome DevTools Protocol (CDP) via MCP, so all existing cookies, SSO sessions, and DevTools Console/Network logs are available immediately without installing any extension.

**Does Link Hub store my files or secrets on the cloud server?**  
No. Cross-machine file transfers stream directly in memory (`io.Copy`) without touching cloud disk, on-demand cloud-drive placeholders (iCloud / OneDrive / `Library/CloudStorage`) are explicitly blocked from scanning, and all auth/tokens fail closed via environment variables.

---

## Security & Privacy

- **Fail-Closed Authentication**: Refuses to start without configured passwords/tokens; enforces authentication on all HTTP, WebSocket, file-transfer, and P2P signaling endpoints.
- **Zero Cloud Disk Copies**: Mac ↔ Windows file transfers stream directly through memory (`io.Copy`).
- **Cloud-Drive Placeholder Guard**: Hardcoded protection blocks scanning OneDrive, iCloud, `Library/CloudStorage`, and `Library/Mobile Documents`.
- **Clean Open-Source Config**: Zero hardcoded IPs, credentials, private keys, or personal paths — all runtime settings are injected through environment variables and local config files.

## License

[MIT](./LICENSE)
