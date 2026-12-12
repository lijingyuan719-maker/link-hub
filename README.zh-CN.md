# Link Hub（林克）

**自部署个人全终端 AI Agent 中枢 & 低带宽硬件远程桌面** —— 用一部手机或任意浏览器，同时串联操控你的 **macOS**、**Windows**、**Linux** 与 **Android** 设备，实现真正的「**AI 24/7 后台托管 + 人工 1 秒接管**」。

[English](./README.md) | [简体中文](./README.zh-CN.md)

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Backend-Go%20Single%20Binary-00ADD8?logo=go&logoColor=white)](./server)
[![Platforms](https://img.shields.io/badge/Platforms-macOS%20%7C%20Windows%20%7C%20Linux%20%7C%20Android%20%7C%20PWA-2ea44f)](#整体架构)
[![Protocols](https://img.shields.io/badge/Protocols-MCP%20%7C%20WebRTC%20P2P%20%7C%20H.264%20%7C%20CDP-6f42c1)](#核心能力)

---

## 为什么做 Link Hub（解决什么真实痛点？）

如果你同时拥有 **Mac 和 Windows** 电脑，并且希望在外面用**手机**或任意电脑指挥 AI 编程/运维 Agent 替你 24 小时干活，通常会遇到这四个割裂痛点：

1. **纯终端/网页桥接看不到桌面**：AI 跑到一半遇到登录验证、滑块验证码、系统弹窗或前端页面样式错位时，纯聊天窗束手无策，只能切去打开另一套远程桌面软件。
2. **传统远控软件（RustDesk / ToDesk / UU远程 / Parsec）没有 AI 协同中枢**：无法通过 MCP 同时调度多台电脑的 AI 会话，也不能在远控画面上随手圈选一个按钮让 AI 接着修。
3. **无头浏览器丢登录态、插件方案维护重**：想在对话旁边实时看网页调试效果与 Console/Network，传统沙盒浏览器全都要重新登录账号。
4. **轻量云服务器带宽小、手机远控手势别扭**：普通高码率远控在 5–6 Mbps 云主机上卡顿掉帧，且手机端缺少顺手的双指滚动、触控板拖拽锁定与高频快捷键条。

**Link Hub 用一个零前端构建依赖的 Go 单二进制文件把它们彻底融为一体**：平时由云端大脑经 **MCP** 跨设备调度你的 Mac/Windows/Linux；需要人工看一眼、点一下或调试网页时，1 秒切进内置 **低带宽 H.264/WebRTC 远程桌面** 或 **悬浮真实 Chrome 调试窗**。

---

## 整体架构

```mermaid
flowchart LR
  subgraph Clients["多端客户端 (Link)"]
    Web["Web / 手机 PWA"]
    MacApp["macOS 原生端 (Swift WKWebView)"]
    WinApp["Windows 原生端 (WinForms WebView2)"]
    AndApp["Android 原生端 (Kotlin WebView)"]
  end

  subgraph Cloud["Linux 云端中枢 (Go Single Binary)"]
    Hub["Link Server (:4100)<br/>WebSocket + H.264/JPEG RDP + Chrome CDP 预览 + 跨机直传 + P2P 信令"]
    Brain["Agent Runtime Adapter<br/>(Antigravity agy CLI / Codex CLI / OpenCode API)"]
  end

  subgraph Nodes["受控设备节点 (SSH Reverse Tunnel + MCP / RDP / P2P)"]
    MacNode["macOS 节点 (:18101 / :18201)<br/>MCP Proxy + ScreenCaptureKit RDP + Chrome CDP + P2P"]
    WinNode["Windows 节点 (:18102 / :18202)<br/>MCP Proxy + DXGI/H.264/WASAPI RDP + Chrome CDP + ADB + P2P"]
    LinuxNode["Linux 本机工作区"]
  end

  Clients <-->|"HTTPS + WSS / Bearer & HttpOnly Cookie"| Hub
  Clients -.->|"WebRTC UDP P2P Direct (打通时 0 云流量)"| Nodes
  Hub <-->|"Streaming RPC / JSONL Tail"| Brain
  Brain -->|"MCP HTTP Proxy"| MacNode
  Brain -->|"MCP HTTP Proxy"| WinNode
  Brain -->|"Local Shell"| LinuxNode
```

---

## 核心能力

### 1. 对标 Codex / ChatGPT 的多端 AI Agent 协同工作台
- **真实时间线交错展示**：严格按发生顺序交错呈现「思考/工具执行 → 阶段性说明 → 继续思考/执行 → 最终回答」，未完成前在正文下方常驻 `Thinking / Working` 动态状态条与计时器，一眼分清是在干活还是已结束。
- **真正的多会话并发与随时打断**：会话级 WebSocket 订阅，支持同时向 Mac、Windows、Linux 不同项目并行派发任务，生成途中随时追加指令或一键打断。
- **会话分叉、智能命名与工作区整理**：支持从任意历史楼层分叉出独立新对话（`⑂ 分叉`）、AI 一键智能重命名（`✨`）、侧边栏自由拖拽调宽与跨项目/设备整理会话、批量归档。
- **四端覆盖，零前端构建依赖**：纯 Go `embed.FS` 内嵌 HTML/CSS/JS 前端，单二进制部署到 Linux 云主机；配套 Swift（macOS）、.NET WinForms + WebView2（Windows）与 Kotlin WebView（Android）原生轻量壳。

### 2. 内置自适应低带宽远程桌面（含独立双窗与手机深度触控优化）
- **DXGI + 硬件 H.264 视频流（WebCodecs 硬解）**：Windows 端自动探测 `h264_amf` / `h264_nvenc` / `h264_qsv` / `libx264`，配合 DXGI `ddagrab` 硬件抓屏与静止桌面首帧唤醒，实测 1280×720 **30–45 fps** 仅需 **60–240 KB/s**，在 6 Mbps 轻量云主机上也能丝滑操作。
- **8×6 脏瓦片差分 JPEG 自动降级**：macOS ScreenCaptureKit 或不支持 WebCodecs 的环境自动回退，画面静止时 **0 KB/s**。
- **WebRTC P2P 静默打洞**：内置跨平台 Go 伴生进程（`p2p-agent`，`pion/webrtc/v4`）。打开远控先由云端秒出首帧，后台静默打洞成功即自动切为 **P2P 直连（0 云流量）**，无法穿透时无感保持云端流。
- **多显示器独立窗口 + 跨窗无缝拖窗**：拒绝同窗竖杠拼屏——可将受控电脑的每块显示器分别拉成独立的系统窗口（支持拖出标签、点 `↗` 或一键 **`⧉ 独立双窗`**），并在两个独立窗口之间直接按住拖动远端 Mac/Win 窗口（基于全局屏幕坐标实时路由，不断拖不掉窗）。
- **手机端远控触控状态机**：参考 RustDesk / Moonlight 打造，支持全模式**双指上下/左右惯性滚动**（自然/传统方向可切）、双指焦点缩放、双击按住左键拖拽锁定、速度曲线虚拟触控板（放大后视口自动追随光标）、横向可滑高频快捷指令条（`Esc / 复制 / 粘贴 / 撤销 / 全选 / 回车 / 退格 / Tab / 切窗`）以及 `visualViewport` 软键盘自动避让。
- **AI 画中画（PiP）与「标点问 AI」**：远控可缩为悬浮小窗边聊边看；点击「问 AI」直接在实时画面上打数字标号或圈选区域发给 AI 分析或操作。
- **WASAPI 系统音频、硬件隐私黑屏与 Mac ↔ Win 零落盘直传**：Windows 原生零依赖回环音频（IMA-ADPCM 约 12 KB/s）；物理屏防窥黑屏（`WDA_EXCLUDEFROMCAPTURE` / `NSWindow.sharingType = .none`）；跨机文件传输全程内存流式 `io.Copy`，不在云服务器落盘。

### 3. 悬浮可堆叠真实 Chrome 调试窗（零插件）
- 直接复用受控 Mac / Windows 本机 Chrome（经 MCP Chrome DevTools Protocol），**100% 共享真实 Cookie 与登录态，无需安装任何浏览器扩展**。
- 支持在对话界面上方同时打开多个堆叠/平铺预览窗，直接点击/输入/滚动（含手机双指滚动），并内置 **Console / Network** 实时调试抽屉。

---

## 目录结构

```text
link-hub/
├── server/                # Go 中枢服务端与内嵌零构建 PWA 前端
│   ├── main.go            # HTTP 服务、鉴权、Gzip、静态资源与 REST API
│   ├── ws.go              # WebSocket 多会话事件分发中心
│   ├── rdp.go             # H.264/JPEG 远程桌面、音频、隐私黑屏与 P2P 信令代理
│   ├── rdp_files.go       # 双向与 Mac ↔ Win 零落盘流式文件传输
│   ├── browser_preview.go # 零插件真实 Chrome CDP 悬浮预览与 DevTools 接口
│   ├── nodes.go           # 多节点注册、健康探测与环境变量配置
│   ├── cli_*.go           # CLI 共享会话、执行回执、设备与技能上下文
│   ├── adapter*.go        # Agent 运行时适配器（Antigravity agy / Codex / OpenCode）
│   └── web/               # 原生 PWA 前端 (index.html / style.css / app.js / rdp.js / browser-dock.js)
├── p2p-agent/             # 跨平台 WebRTC P2P 打洞伴生进程 (Go + pion/webrtc/v4)
├── windows/               # Windows 原生桌面壳 (.NET WinForms + WebView2)
│   └── rdp-agent/         # Windows 原生 RDP 代理 (DXGI+H.264 / WASAPI / 隐私黑屏 / 文件服务)
├── macos/                 # macOS 原生桌面壳 (Swift + WKWebView + 菜单栏状态)
│   └── rdp-agent/         # macOS 原生 RDP 代理 (ScreenCaptureKit / CGEvent / 隐私黑屏 / 文件服务)
├── android/               # Android 原生外壳 (Kotlin WebView)
└── deploy/                # .env.example / mcp-proxy 示例 / systemd 模板
```

---

## 快速开始

### 1. 编译部署 Linux 云端中枢

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o link-server .
```

参照 [`deploy/.env.example`](./deploy/.env.example) 与 [`deploy/systemd-link-hub.service`](./deploy/systemd-link-hub.service) 配置环境变量，前置 Nginx / Caddy 反代 HTTPS，并为 `/hub/api/ws`、`/hub/api/rdp/ws`、`/hub/api/events` 开启 WebSocket/SSE 透传（关闭 `proxy_buffering`）。

### 2. 接入受控设备节点（macOS / Windows）

1. **MCP 能力通道**：在各电脑运行 `mcp-proxy`（参考 `deploy/mcp-proxy.*.example.json`），将本地 `18080` 经 OpenSSH 反向隧道映射到云端 `18101`（Mac）/ `18102`（Windows）。
2. **远程桌面与 P2P（可选）**：
   - **Windows**：编译 `windows/rdp-agent/MeshPilotRdp.csproj`（同目录放置 `ffmpeg.exe` 即可启用 DXGI + 硬件 H.264）监听 `127.0.0.1:18092`，编译 `p2p-agent` 监听 `127.0.0.1:18094`；可运行 `windows/rdp-agent/install_tasks.ps1` 一键注册交互式开机自启计划任务。
   - **macOS**：运行 `bash macos/rdp-agent/setup_signing_cert.sh` 一次性生成本机 10 年期签名证书并构建 `/Applications/LinkRDP.app`（内置托管 `link-p2p` 并安装开机自启 `LaunchAgent`），在系统设置授权一次录屏与辅助功能后，后续通过 `bash macos/rdp-agent/build_and_sign.sh` 更新均自动保留授权。
   - 建立反向 SSH 隧道：

```bash
# macOS -> 云端 MCP (:18101) & RDP (:18201)
ssh -N -R 127.0.0.1:18101:127.0.0.1:18080 -R 127.0.0.1:18201:127.0.0.1:18091 user@your-server

# Windows -> 云端 MCP (:18102) & RDP (:18202)
ssh -N -R 127.0.0.1:18102:127.0.0.1:18080 -R 127.0.0.1:18202:127.0.0.1:18092 user@your-server
```

### 3. 启动各端 Link 客户端

- **Web / 手机 PWA**：浏览器打开 HTTPS 地址，手机端添加到主屏幕即可。
- **macOS / Windows / Android**：按需构建 [`macos/`](./macos)、[`windows/`](./windows) 或 [`android/`](./android) 轻量原生外壳。

---

## 可选的 Codex CLI 引擎

保留 `AGENTHUB_ADAPTER=agy`，按 [配置模板](deploy/.env.example) 指定 `LINK_CODEX_MODEL` 即可并列使用两个引擎。仅部署 Codex 时使用 `AGENTHUB_ADAPTER=codex`。更换前不要移除仍有历史会话或定时任务依赖的引擎。

1. 在服务账号下安装完整 Codex CLI，使用独立的登录和会话目录。用同一运行身份核对登录、模型权限、工作目录和工具依赖。Linux 单文件可执行程序不等同于完整包：缺少代码执行宿主时，文字问答可能成功而工具调用失败。
2. 设置服务端实际可用的模型与推理档位，默认档为 `medium`。在顶部模型列表选择 Codex 后可单独切换思考档位。自动化使用模型列表中的完整 ID，如 `link-auto once --provider codex --model gpt-6.3-astra@low ...`。额度栏标注的是 AGY 账户。
3. Link 通过本机标准输入输出驱动 [Codex app-server](https://learn.chatgpt.com/docs/app-server)，以云端工作区为运行目录，通过已有 MCP 隧道操作目标设备。不要把登录缓存、节点令牌或聊天内容提交到仓库。

普通对话使用工作区写入沙箱。远程终端等需要审批的操作交由 [Codex 自动审批](https://learn.chatgpt.com/docs/sandboxing/auto-review) 逐次判断，不无条件批准。智能标题使用只读临时线程。

同一 Link 会话中，每个引擎有独立的原生线程。跨引擎时仅交接最近可见文本（合计约 24000 字符，单条最多 4000 字符），不复制原始工具输出、历史附件和内部推理。恢复线程失败会显示错误，不会换引擎重试。新自动化的执行状态来自对应轮次的结束回执；这表示模型执行结束，实际业务操作仍需核对结果。

## 安全与隐私设计

- **严格 Fail-Closed 鉴权**：缺少口令/令牌拒绝启动；全部 HTTP、WebSocket、文件传输与 P2P 信令接口均强制鉴权。
- **云端零文件落盘**：跨机文件传输全程内存流式透传（`io.Copy`），不在云端保留大体积文件副本。
- **云盘占位目录保护**：硬编码拦截 OneDrive、iCloud、`Library/CloudStorage`、`Library/Mobile Documents`，防止意外触发按需下载。
- **开源脱敏承诺**：仓库不含任何个人服务器 IP、登录口令、私钥或真实本地路径。

## License

[MIT](./LICENSE)
