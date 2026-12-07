# Link（林克 · `link-hub`）

**个人全终端互联与 AI 协同工作台** —— 统一串联 **Linux 云端大脑**、**macOS**、**Windows** 与 **手机**。  
既是 24/7 云端多端异步 AI Agent 工作台，也原生内置低带宽 **DXGI + H.264 硬件远程桌面、WebRTC P2P 直连打洞、WASAPI 系统音频回传、物理屏防窥隐私黑屏、Windows ↔ Mac 跨机流式文件直传、AI 画中画与标点提问**，实现真正的「AI 后台托管 + 人工随时接管」。

---

## 整体架构

```mermaid
flowchart LR
  subgraph Clients["多端客户端 (Link)"]
    Web["Web / PWA 浏览器"]
    MacApp["macOS 原生端 (Swift WKWebView)"]
    WinApp["Windows 原生端 (WinForms WebView2)"]
    AndApp["Android 原生端 (Kotlin WebView)"]
  end

  subgraph Cloud["Linux 云端中枢 (Go Single Binary)"]
    Hub["Link Server (:4100)<br/>WebSocket + H.264/JPEG RDP + Cross-File + P2P Signal"]
    Brain["Agent Runtime Adapter<br/>(agy CLI / OpenCode API)"]
  end

  subgraph Nodes["受控设备节点 (SSH Reverse Tunnel + MCP / RDP / P2P)"]
    MacNode["macOS 节点 (:18101 / :18201)<br/>MCP Proxy + ScreenCaptureKit RDP + P2P"]
    WinNode["Windows 节点 (:18102 / :18202)<br/>MCP Proxy + DXGI/H.264/WASAPI RDP + P2P"]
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

### 1. 多端 AI Agent 协同工作台
- **四端覆盖，零前端构建依赖**：纯 Go `embed.FS` 内嵌 HTML/CSS/JS 前端，单二进制部署到 Linux 云主机；配套 Swift（macOS）、.NET WinForms + WebView2（Windows）与 Kotlin WebView（Android）原生轻量外壳。
- **0ms 即时反馈与实时心跳**：发送瞬间生成乐观占位卡片，实时展示连接阶段（上传附件 → 建立云端连接 → 唤醒 Agent → Thinking / Working）、0.2s 精度计时器与顶栏进度流光。
- **真正的多会话并发与随时打断**：会话级 WebSocket 订阅（`subscribe` / `unsubscribe`），支持同时向多台设备或不同项目目录并行下发任务，互不阻塞，支持生成途中追加指令或一键打断。
- **移动端单手优化**：底部拇指控制区（`电脑 / 项目目录 / 模型·思考深度`）、60fps 跟手右滑对话抽屉、弹簧 Bottom Sheet 面板。
- **断网/关机不丢进度**：云端保留唯一对话归档，前端热版本自动检测更新且保留输入草稿。

### 2. 内置自适应低带宽远程桌面
- **DXGI + 硬件 H.264 视频流（WebCodecs 硬解）**：Windows 端自动探测 `h264_amf` / `h264_nvenc` / `h264_qsv` / `libx264`，配合 DXGI `ddagrab` 硬件抓屏，实测 1280×720 流畅运行 **30~45 fps** 仅需约 **60~240 KB/s**，在 6 Mbps 轻量云主机上也能丝滑操作。
- **8×6 脏瓦片差分 JPEG 自动降级**：若目标机未启用 H.264（如 macOS ScreenCaptureKit）或浏览器不支持 WebCodecs，自动回退为脏瓦片差分 + 动态渐进清晰编码，画面静止时 **0 KB/s**。
- **WebRTC P2P STUN/ICE 尝试打洞**：内置跨平台 Go 伴生进程（`p2p-agent`，基于 `pion/webrtc/v4`）。打开远程桌面后先由云端流秒出画面，同时后台静默尝试 UDP 直连——同局域网或可穿透 NAT 下自动切为 **P2P 直连（0 云流量）**，对称 NAT 无法穿透时无感保持云端流。
- **WASAPI 系统音频回传**：Windows 原生零依赖 COM 回环采集 + 24 kHz IMA-ADPCM 4:1 压缩（有声约 12 KB/s，静音 0 KB/s），前端 Web Audio API 低延迟播放。
- **隐私黑屏防窥模式**：Windows 采用 `WDA_EXCLUDEFROMCAPTURE` + 鼠标穿透，macOS 采用 `NSWindow.sharingType = .none`——被控电脑物理显示器纯黑防旁人窥视，而远控画面完全可见；断开连接后云端自动解除黑屏，Windows 本机另设紧急热键 `Ctrl+Alt+Shift+P`。
- **双向文件传输 & 跨设备流式直传**：支持手机/浏览器 ↔ 电脑文件上传下载，更支持 **Windows ↔ Mac 跨机一键直传**（云端纯 `io.Copy` 流式转发，不在服务器落盘留存副本）。
- **AI 画中画（PiP）与「标点问 AI」**：远程桌面可一键缩为可拖动浮窗悬浮在对话上方；点击「问 AI」可在画面上打红圈数字标号或圈选区域，直接指着界面让 AI 帮你分析或操作。
- **悬浮毛玻璃 HUD & 完整程序员软键盘**：100% 全画幅沉浸式舞台、可折叠工具条与可拖动悬浮球、手机端「直点 / 触控板 + 双指缩放滚动」、带单点触发/双击锁定的 `Ctrl / Alt / Shift / Win(⌘)` 完整软键盘及中英文直输栏。

---

## 目录结构

```text
link-hub/
├── server/                # Go 中枢服务端与内嵌 Web 工作台
│   ├── main.go            # HTTP 服务、Gzip、静态资源与 API 路由
│   ├── ws.go              # WebSocket 多会话事件分发中心
│   ├── rdp.go             # H.264/JPEG 远程桌面、音频、隐私黑屏与 P2P 信令代理
│   ├── rdp_files.go       # 双向与跨设备零落盘流式文件传输
│   ├── nodes.go           # 节点注册、健康探测与环境变量配置
│   ├── adapter*.go        # Agent 运行时适配器（agy / OpenCode）
│   └── web/               # 零打包依赖 PWA 前端 (index.html / style.css / app.js / rdp.js)
├── p2p-agent/             # 跨平台 WebRTC P2P 打洞伴生进程 (Go + pion/webrtc/v4)
├── windows/               # Windows 原生桌面壳 (.NET 10 WinForms + WebView2)
│   └── rdp-agent/         # Windows 原生 RDP 代理 (DXGI+H.264 / WASAPI / 隐私黑屏 / 文件服务)
├── macos/                 # macOS 原生桌面壳 (Swift + WKWebView + 菜单栏状态)
│   └── rdp-agent/         # macOS 原生 RDP 代理 (ScreenCaptureKit / CGEvent / 隐私黑屏 / 文件服务)
├── android/               # Android 原生外壳 (Kotlin WebView + 状态栏主题桥接)
└── deploy/                # .env.example / mcp-proxy 示例 / systemd 模板
```

---

## 快速开始

### 1. 部署 Linux 云端中枢

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o link-server .
```

参照 [`deploy/.env.example`](./deploy/.env.example) 与 [`deploy/systemd-link-hub.service`](./deploy/systemd-link-hub.service) 配置环境变量（访问密码、MCP/RDP 节点地址与令牌），前置 Nginx / Caddy 反代 HTTPS，并确保开启 WebSocket/SSE 透传（`/hub/api/ws`、`/hub/api/rdp/ws`、`/hub/api/events`，关闭 `proxy_buffering`）。

### 2. 接入受控设备节点（macOS / Windows）

1. **MCP 能力通道**：在各电脑运行 `mcp-proxy`（参考 `deploy/mcp-proxy.*.example.json`），将本地 `18080` 通过 OpenSSH 反向隧道映射到云端 `18101`（Mac）/ `18102`（Windows）。
2. **远程桌面与 P2P（可选）**：
   - **Windows**：编译 `windows/rdp-agent/MeshPilotRdp.csproj`（同目录放置 `ffmpeg.exe` 即可启用 DXGI + 硬件 H.264），监听 `127.0.0.1:18092`；交叉编译 `p2p-agent` 监听 `127.0.0.1:18094`；可运行 `windows/rdp-agent/install_tasks.ps1` 一键注册交互式开机自启与断线守护计划任务（`Link-RdpAgent` / `Link-RdpP2P` / `Link-RdpTunnel`）。
   - **macOS**：直接运行 `bash macos/rdp-agent/setup_signing_cert.sh`（一次性生成本机 10 年期 `codeSign` 签名证书并构建 `/Applications/LinkRDP.app`，内置自动托管 `link-p2p` 并安装开机自启 `LaunchAgent`），随后仅需在「系统设置 → 隐私与安全性」中为 `LinkRDP` 开启一次「录屏与系统录音」与「辅助功能」权限；此后重新编译更新均直接运行 `bash macos/rdp-agent/build_and_sign.sh`，macOS 将自动沿用已有授权无需重复配置。
   - 建立独立反向隧道：

```bash
# macOS -> 云端 MCP (:18101) & RDP (:18201)
ssh -N -R 127.0.0.1:18101:127.0.0.1:18080 -R 127.0.0.1:18201:127.0.0.1:18091 user@your-server

# Windows -> 云端 MCP (:18102) & RDP (:18202)
ssh -N -R 127.0.0.1:18102:127.0.0.1:18080 -R 127.0.0.1:18202:127.0.0.1:18092 user@your-server
```

### 3. 启动各端 Link 客户端

- **Web / PWA**：直接用浏览器打开 HTTPS 地址，手机端可添加到主屏幕。
- **macOS**：编译 `macos/MeshPilot.swift`（通过 `~/.config/meshpilot/config.json` 或环境变量 `MESHPILOT_URL` 指定服务端地址）。
- **Windows**：使用 `dotnet build windows/MeshPilot.csproj`（通过 `%LOCALAPPDATA%\MeshPilot\config.json` 或环境变量 `MESHPILOT_URL` 指定地址）。
- **Android**：使用 Gradle / Android Studio 构建 `android/`，首次打开填入 HTTPS 地址即可持久登录。

---

## 安全与隐私设计

- **严格 Fail-Closed 鉴权**：云端中枢与本地节点代理缺少访问口令/令牌时拒绝启动；所有 WebSocket、文件传输与 P2P 信令接口均强制鉴权。
- **云端零文件落盘**：跨机文件传输全程内存流式透传（`io.Copy`），不在云端保留用户大文件副本。
- **云盘占位目录保护**：文件浏览与目录接口硬编码拦截 OneDrive、iCloud、`Library/CloudStorage`、`Library/Mobile Documents`，防止意外触发大体积云端按需下载。
- **开源脱敏承诺**：仓库不包含任何个人服务器 IP、登录口令、私钥或真实本地路径，所有环境配置均通过环境变量与本地配置文件注入。

## License

[MIT](./LICENSE)
