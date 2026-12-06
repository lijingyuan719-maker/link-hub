# Link（林克 / link-hub）

**个人全终端互联与 AI 协同工作台** —— 把你的 **Linux 云端大脑**、**macOS**、**Windows** 与 **手机** 统一串联起来。既是 24/7 云端多端 AI Agent 协同中枢，也内置了低带宽 **DXGI + H.264 硬件远程桌面、WebRTC P2P 直连打洞、WASAPI 音频回传、隐私黑屏防窥、Windows ↔ Mac 跨机文件直传、AI 画中画标点提问**，实现真正的“AI 托管 + 人工随时接管”。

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

  subgraph Nodes["受控设备节点 (SSH Reverse Tunnel + MCP/RDP/P2P)"]
    MacNode["macOS 节点 (:18101 / :18201)<br/>MCP Proxy + ScreenCaptureKit RDP + P2P"]
    WinNode["Windows 节点 (:18102 / :18202)<br/>MCP Proxy + DXGI/H.264/WASAPI RDP + P2P"]
    LinuxNode["Linux 本机工作区"]
  end

  Clients <-->|"HTTPS + WSS / Bearer & HttpOnly Cookie"| Hub
  Clients -.->|"WebRTC UDP P2P Direct (0 云流量)"| Nodes
  Hub <-->|"Streaming RPC / JSONL Tail"| Brain
  Brain -->|"MCP HTTP Proxy"| MacNode
  Brain -->|"MCP HTTP Proxy"| WinNode
  Brain -->|"Local Shell"| LinuxNode
```

## 核心特性

- **四端覆盖，零前端构建依赖**：纯 Go `embed.FS` 内嵌 HTML/CSS/JS 前端，单二进制部署到 Linux 云主机，配套 Swift (`macOS`)、.NET WinForms + WebView2 (`Windows`) 与 Kotlin WebView (`Android`) 轻量桌面/移动外壳。
- **内置自适应低带宽远程桌面 (`feat/remote-desktop`)**：Windows 支持 DXGI + 硬件 H.264 (`h264_amf`/`nvenc`/`qsv`/`x264`) 30~45fps 流（60 KB/s 起）、自动降级 8×6 脏瓦片 JPEG、WebRTC P2P STUN/ICE 尝试打洞、WASAPI 系统音频回传、物理屏防窥隐私黑屏、Windows ↔ Mac 零云落盘跨机传文件、AI 画中画与标点/圈选直接问 AI、完整粘滞修饰键软键盘。
- **0ms 即时反馈与实时心跳**：消息发出瞬间生成乐观占位卡片，实时展示连接阶段（上传图片 → 建立云端连接 → 唤醒 Agent → Thinking / Working）、0.2s 精度计时器、顶栏流光进度条及 WebSocket RX 脉冲指示。
- **真正的多会话并发**：基于会话级订阅（`subscribe` / `unsubscribe`）与 WebSocket 复用，支持在同一时间向多个不同设备或项目发起并行任务，互不阻塞或误中断。
- **Markdown 与工具调用时间轴**：支持完整 GFM 表格（可横向滚动）、Callout 高亮块、代码块高亮复制、推理与工具步骤可折叠时间轴与按需详情拉取（`?limit=24&lite=1`），长历史秒开。
- **断网/关机不丢状态**：云端保持唯一对话数据源与热版本自动检测更新，本地草稿自动保留。

## 目录结构

```text
link-hub/
├── server/          # Go 中枢服务端与内嵌 Web 工作台 (含 RDP 代理与跨机文件直传)
│   ├── main.go      # HTTP 服务、Gzip、静态资源与 API 路由
│   ├── ws.go        # WebSocket 多会话事件分发中心
│   ├── rdp.go       # H.264/JPEG 远程桌面、音频、隐私黑屏与 P2P 信令代理
│   ├── rdp_files.go # 双向与跨设备零落盘流式文件传输
│   ├── nodes.go     # 节点注册、健康探测与环境变量配置
│   ├── adapter*.go  # Agent 运行时适配器
│   └── web/         # 零打包依赖 PWA 前端 (HTML/CSS/JS)
├── p2p-agent/       # 跨平台 WebRTC P2P 打洞伴生进程 (Go + pion/webrtc)
├── macos/           # macOS 原生外壳 + ScreenCaptureKit RDP 守护进程
├── windows/         # Windows 原生外壳 + DXGI/H.264/WASAPI/隐私黑屏 RDP 守护进程
├── android/         # Android 原生外壳 (Kotlin WebView + 状态栏主题桥接)
└── deploy/          # .env.example / mcp-proxy 示例 / systemd 模板
```

## 快速开始

### 1. 部署 Linux 云端中枢

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o meshpilot-server .
```

参照 `deploy/.env.example` 与 `deploy/systemd-meshpilot.service` 配置环境变量（包括访问口令、MCP 节点地址与密钥），前置 Nginx/Caddy 反代 HTTPS（注意同时转发 `/hub/api/ws` 与 `/hub/api/events` 的 WebSocket/SSE 长连接）。

### 2. 接入受控电脑节点（macOS / Windows）

在各设备本地运行 `mcp-proxy`（配置见 `deploy/mcp-proxy.mac.example.json` 与 `deploy/mcp-proxy.windows.example.json`），通过 OpenSSH 反向隧道映射至云端中枢：

```bash
# macOS -> 云端 127.0.0.1:18101
ssh -N -R 127.0.0.1:18101:127.0.0.1:18080 user@your-server

# Windows -> 云端 127.0.0.1:18102
ssh -N -R 127.0.0.1:18102:127.0.0.1:18080 user@your-server
```

### 3. 启动各端客户端

- **Web / PWA**：直接浏览器打开部署好的 HTTPS 地址即可使用，手机可添加到主屏幕。
- **macOS**：编译 `macos/MeshPilot.swift`（配置 `~/.config/meshpilot/config.json` 中的 `url` 或设置 `MESHPILOT_URL` 环境变量）。
- **Windows**：使用 `dotnet build windows/MeshPilot.csproj`（配置 `%LOCALAPPDATA%\MeshPilot\config.json` 或环境变量 `MESHPILOT_URL`）。
- **Android**：使用 Gradle / Android Studio 构建 `android/`，首次打开输入你的 MeshPilot HTTPS 地址即可持久连接。

## 安全与开源说明

仓库内不包含任何服务器 IP、登录口令、私钥或本机用户名目录路径，所有节点地址、端口与密钥均通过环境变量或本机配置文件注入。

## License

[MIT](./LICENSE)
