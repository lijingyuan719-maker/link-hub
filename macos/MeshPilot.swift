import AppKit
import ApplicationServices
import CoreGraphics
import CryptoKit
import WebKit

private final class MacUpdateDownloader: NSObject, URLSessionDownloadDelegate {
    private let onProgress: (Int) -> Void
    private let onComplete: (Result<URL, Error>) -> Void
    private var lastPct = -1

    init(onProgress: @escaping (Int) -> Void, onComplete: @escaping (Result<URL, Error>) -> Void) {
        self.onProgress = onProgress
        self.onComplete = onComplete
    }

    func urlSession(_ session: URLSession, downloadTask: URLSessionDownloadTask, didWriteData bytesWritten: Int64, totalBytesWritten: Int64, totalBytesExpectedToWrite: Int64) {
        guard totalBytesExpectedToWrite > 0 else { return }
        let pct = min(98, max(1, Int((Double(totalBytesWritten) / Double(totalBytesExpectedToWrite)) * 98.0)))
        if pct != lastPct {
            lastPct = pct
            onProgress(pct)
        }
    }

    func urlSession(_ session: URLSession, downloadTask: URLSessionDownloadTask, didFinishDownloadingTo location: URL) {
        if let httpResp = downloadTask.response as? HTTPURLResponse, !(200...299).contains(httpResp.statusCode) {
            onComplete(.failure(NSError(domain: "LinkUpdate", code: httpResp.statusCode, userInfo: [NSLocalizedDescriptionKey: "下载失败 (HTTP \(httpResp.statusCode))"])))
            return
        }
        let dst = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent("link-macos-update-\(UUID().uuidString).zip")
        do {
            try? FileManager.default.removeItem(at: dst)
            try FileManager.default.moveItem(at: location, to: dst)
            onComplete(.success(dst))
        } catch {
            onComplete(.failure(error))
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        if let error {
            onComplete(.failure(error))
        }
    }
}

// 一体化节点运行配置：描述内嵌 mcp-proxy、LinkRDP (+ link-p2p) 与统一 SSH 多端口反向隧道参数
private struct EmbeddedNodeConfig {
    let enabled: Bool
    let mcpConfigPath: String
    let mcpProxyFallbackBin: String
    let workingDir: String
    let rdpPort: Int
    let p2pPort: Int
    let sshTarget: String
    let sshKeyPath: String
    let sshForwards: [String]
    let autoInstallTools: Bool
    let toolsDir: String

    static func load() -> EmbeddedNodeConfig {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        let env = ProcessInfo.processInfo.environment
        let nodeCfgPath = env["MESHPILOT_NODE_CONFIG"] ?? "\(home)/.config/meshpilot/node.json"

        var obj: [String: Any] = [:]
        if let data = try? Data(contentsOf: URL(fileURLWithPath: nodeCfgPath)),
           let parsed = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
            obj = parsed
        }

        func str(_ key: String, envKey: String? = nil, defaultVal: String = "") -> String {
            if let ek = envKey, let ev = env[ek]?.trimmingCharacters(in: .whitespacesAndNewlines), !ev.isEmpty {
                return (ev as NSString).expandingTildeInPath
            }
            if let v = obj[key] as? String, !v.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return (v.trimmingCharacters(in: .whitespacesAndNewlines) as NSString).expandingTildeInPath
            }
            return defaultVal.isEmpty ? "" : (defaultVal as NSString).expandingTildeInPath
        }

        func intVal(_ key: String, defaultVal: Int) -> Int {
            if let v = obj[key] as? Int, v > 0 { return v }
            return defaultVal
        }

        let defaultMcpConfig = ""
        let defaultWorkingDir = "\(home)/.local/state/link-hub"
        let defaultSshTarget = ""
        let defaultSshKey = ""
        let defaultForwards: [String] = []
        let defaultToolsDir = "\(home)/Library/Application Support/Link/tools"

        let mcpConfig = str("mcpConfig", envKey: "MESHPILOT_MCP_CONFIG", defaultVal: defaultMcpConfig)
        let mcpFallback = str("mcpProxyBin", defaultVal: "")
        let workDir = str("workingDir", defaultVal: defaultWorkingDir)
        let rdpPort = intVal("rdpPort", defaultVal: 18091)
        let p2pPort = intVal("p2pPort", defaultVal: 18093)
        let sshTarget = str("sshTarget", envKey: "MESHPILOT_SSH_TARGET", defaultVal: defaultSshTarget)
        let sshKey = str("sshKey", envKey: "MESHPILOT_SSH_KEY", defaultVal: defaultSshKey)
        let forwards: [String] = {
            if let arr = obj["sshForwards"] as? [String], !arr.isEmpty { return arr }
            return defaultForwards
        }()
        let autoInstall = (obj["autoInstallTools"] as? Bool) ?? true
        let toolsDir = str("toolsDir", defaultVal: defaultToolsDir)

        let explicitEnabled = obj["enabled"] as? Bool
        let hasConfigFile = !mcpConfig.isEmpty && FileManager.default.fileExists(atPath: mcpConfig)
        let enabled = explicitEnabled ?? hasConfigFile

        return EmbeddedNodeConfig(
            enabled: enabled && hasConfigFile,
            mcpConfigPath: mcpConfig,
            mcpProxyFallbackBin: mcpFallback,
            workingDir: workDir.isEmpty ? home : workDir,
            rdpPort: rdpPort,
            p2pPort: p2pPort,
            sshTarget: sshTarget,
            sshKeyPath: sshKey,
            sshForwards: forwards,
            autoInstallTools: autoInstall,
            toolsDir: toolsDir
        )
    }
}

// 内嵌本机节点服务看门狗：由 Link.app 统一拉起并守护 mcp-proxy、LinkRDP (+ link-p2p) 与单条多端口 SSH 反向隧道，
// 所有后台子进程均隶属于 Link.app 进程树，macOS 录屏/辅助功能/目录访问权限全部统一归口至 Link。
private final class EmbeddedNodeSupervisor {
    let config: EmbeddedNodeConfig
    private let lock = NSLock()
    private var stopped = false
    private var generation = 0
    private var procs: [String: Process] = [:]
    private let logDir: String

    init(config: EmbeddedNodeConfig) {
        self.config = config
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        self.logDir = "\(home)/.local/state/link-hub/logs"
        try? FileManager.default.createDirectory(atPath: logDir, withIntermediateDirectories: true)
    }

    var isEnabled: Bool { config.enabled }

    var isTunnelRunning: Bool {
        lock.lock()
        defer { lock.unlock() }
        return procs["ssh-tunnel"]?.isRunning ?? false
    }

    var isRdpRunning: Bool {
        lock.lock()
        defer { lock.unlock() }
        return procs["link-rdp"]?.isRunning ?? false
    }

    var isMcpRunning: Bool {
        lock.lock()
        defer { lock.unlock() }
        return procs["mcp-proxy"]?.isRunning ?? false
    }

    private func helperBinaryPath(_ name: String) -> String? {
        let dir = Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS")
        let candidate = dir.appendingPathComponent(name).path
        return FileManager.default.isExecutableFile(atPath: candidate) ? candidate : nil
    }

    func start() {
        guard config.enabled else { return }
        lock.lock()
        stopped = false
        generation += 1
        let gen = generation
        lock.unlock()

        DispatchQueue.global(qos: .utility).async { [weak self] in
            guard let self else { return }
            self.reapOrphanHelpers()
            self.ensureLocalToolsIfNeeded()
            self.startManagedLoops(generation: gen)
        }
    }

    // 清理因 macOS 系统设置「退出并重新打开」(SIGKILL) 或强制退出遗留的 PPID=1 孤儿辅助进程，防止端口占用循环报错
    private func reapOrphanHelpers() {
        let macosDir = Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS").path
        let helperPrefixes = [
            "\(macosDir)/mcp-proxy",
            "\(macosDir)/LinkRDP",
            "\(macosDir)/link-p2p"
        ]
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/ps")
        p.arguments = ["-axo", "pid=,ppid=,args="]
        let out = Pipe()
        p.standardOutput = out
        p.standardError = Pipe()
        guard (try? p.run()) != nil else { return }
        let data = out.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        guard let text = String(data: data, encoding: .utf8) else { return }

        var orphanPids: [Int32] = []
        for rawLine in text.split(separator: "\n") {
            let line = rawLine.trimmingCharacters(in: .whitespaces)
            let parts = line.split(maxSplits: 2, omittingEmptySubsequences: true, whereSeparator: { $0 == " " || $0 == "\t" })
            guard parts.count == 3, let pid = Int32(parts[0]), let ppid = Int32(parts[1]), ppid == 1 else { continue }
            let cmd = String(parts[2])
            let isHelper = helperPrefixes.contains(where: { cmd.contains($0) })
            let isOurTunnel = !config.sshTarget.isEmpty && !config.sshForwards.isEmpty
                && cmd.contains("/usr/bin/ssh")
                && cmd.contains(config.sshTarget)
                && config.sshForwards.allSatisfy({ cmd.contains($0) })
            if isHelper || isOurTunnel {
                orphanPids.append(pid)
            }
        }
        guard !orphanPids.isEmpty else { return }
        for pid in orphanPids {
            let pk = Process()
            pk.executableURL = URL(fileURLWithPath: "/usr/bin/pkill")
            pk.arguments = ["-TERM", "-P", "\(pid)"]
            try? pk.run()
            pk.waitUntilExit()
            kill(pid, SIGTERM)
        }
        Thread.sleep(forTimeInterval: 0.6)
        for pid in orphanPids where kill(pid, 0) == 0 {
            kill(pid, SIGKILL)
        }
        Thread.sleep(forTimeInterval: 0.2)
    }

    func restartTunnel() {
        guard config.enabled else { return }
        lock.lock()
        let proc = procs["ssh-tunnel"]
        lock.unlock()
        if let proc, proc.isRunning {
            terminateTree(proc)
        }
    }

    func restartAll() {
        guard config.enabled else { return }
        stopAll()
        Thread.sleep(forTimeInterval: 0.4)
        start()
    }

    func stopAll() {
        lock.lock()
        stopped = true
        generation += 1
        let active = Array(procs.values)
        procs.removeAll()
        lock.unlock()

        for p in active {
            terminateTree(p)
        }
        let deadline = Date().addingTimeInterval(2.5)
        while Date() < deadline {
            if active.allSatisfy({ !$0.isRunning }) { break }
            Thread.sleep(forTimeInterval: 0.1)
        }
        for p in active where p.isRunning {
            killTreeHard(p)
        }
    }

    private func startManagedLoops(generation gen: Int) {
        // 1. 内嵌 mcp-proxy 网关（聚合 desktop-commander / peekaboo / chrome-devtools）
        let mcpBin = helperBinaryPath("mcp-proxy") ?? (FileManager.default.isExecutableFile(atPath: config.mcpProxyFallbackBin) ? config.mcpProxyFallbackBin : nil)
        if let mcpBin {
            spawnLoop(
                name: "mcp-proxy",
                generation: gen,
                backoffSeconds: 3.0,
                executable: mcpBin,
                arguments: ["-config", config.mcpConfigPath],
                workingDir: config.workingDir,
                extraEnv: [:]
            )
        }

        // 2. 内嵌 LinkRDP（启动后自动托管同目录 link-p2p）
        if let rdpBin = helperBinaryPath("LinkRDP") {
            spawnLoop(
                name: "link-rdp",
                generation: gen,
                backoffSeconds: 3.0,
                executable: rdpBin,
                arguments: [],
                workingDir: config.workingDir,
                extraEnv: [
                    "MESHPILOT_MCP_CONFIG": config.mcpConfigPath,
                    "MESHPILOT_RDP_PORT": "\(config.rdpPort)",
                    "MESHPILOT_P2P_PORT": "\(config.p2pPort)"
                ]
            )
        }

        // 3. 统一单连接 SSH 多端口反向隧道（一条连接同时转发 MCP 与远控端口）
        if !config.sshTarget.isEmpty && !config.sshKeyPath.isEmpty && !config.sshForwards.isEmpty && FileManager.default.fileExists(atPath: config.sshKeyPath) {
            var sshArgs = [
                "-i", config.sshKeyPath,
                "-N", "-T",
                "-o", "IdentitiesOnly=yes",
                "-o", "BatchMode=yes",
                "-o", "ExitOnForwardFailure=yes",
                "-o", "ServerAliveInterval=15",
                "-o", "ServerAliveCountMax=3",
                "-o", "StrictHostKeyChecking=accept-new",
                "-o", "ConnectionAttempts=3",
                "-o", "ConnectTimeout=10"
            ]
            for fwd in config.sshForwards {
                sshArgs.append("-R")
                sshArgs.append(fwd)
            }
            sshArgs.append(config.sshTarget)
            spawnLoop(
                name: "ssh-tunnel",
                generation: gen,
                backoffSeconds: 5.0,
                executable: "/usr/bin/ssh",
                arguments: sshArgs,
                workingDir: config.workingDir,
                extraEnv: [:]
            )
        }
    }

    private func openRollingLogHandle(_ name: String) -> FileHandle? {
        let path = "\(logDir)/\(name).log"
        let fm = FileManager.default
        if let attrs = try? fm.attributesOfItem(atPath: path),
           let size = attrs[.size] as? UInt64,
           size > 10 * 1024 * 1024 {
            try? Data().write(to: URL(fileURLWithPath: path))
        }
        if !fm.fileExists(atPath: path) {
            fm.createFile(atPath: path, contents: nil)
        }
        guard let fh = FileHandle(forWritingAtPath: path) else { return nil }
        _ = try? fh.seekToEnd()
        return fh
    }

    private func spawnLoop(
        name: String,
        generation gen: Int,
        backoffSeconds: TimeInterval,
        executable: String,
        arguments: [String],
        workingDir: String,
        extraEnv: [String: String]
    ) {
        DispatchQueue.global(qos: .utility).async { [weak self] in
            while let self {
                self.lock.lock()
                let cancelled = self.stopped || self.generation != gen
                self.lock.unlock()
                if cancelled { return }

                let proc = Process()
                proc.executableURL = URL(fileURLWithPath: executable)
                proc.arguments = arguments
                if FileManager.default.fileExists(atPath: workingDir) {
                    proc.currentDirectoryURL = URL(fileURLWithPath: workingDir)
                }
                var env = ProcessInfo.processInfo.environment
                for (k, v) in extraEnv { env[k] = v }
                proc.environment = env

                let logHandle = self.openRollingLogHandle(name)
                if let logHandle {
                    proc.standardOutput = logHandle
                    proc.standardError = logHandle
                }

                do {
                    try proc.run()
                    self.lock.lock()
                    if self.stopped || self.generation != gen {
                        self.lock.unlock()
                        self.terminateTree(proc)
                        try? logHandle?.close()
                        return
                    }
                    self.procs[name] = proc
                    self.lock.unlock()

                    proc.waitUntilExit()
                } catch {
                    if let logHandle, let data = "[\(name)] 启动失败: \(error)\n".data(using: .utf8) {
                        logHandle.write(data)
                    }
                }
                try? logHandle?.close()

                self.lock.lock()
                if self.procs[name] === proc {
                    self.procs.removeValue(forKey: name)
                }
                let shouldExit = self.stopped || self.generation != gen
                self.lock.unlock()
                if shouldExit { return }

                Thread.sleep(forTimeInterval: backoffSeconds)
            }
        }
    }

    // 面向新安装机器：若配置开启自动装插件且 Node MCP 工具包缺失，自动拉起一次 npm install
    private func ensureLocalToolsIfNeeded() {
        guard config.autoInstallTools, !config.toolsDir.isEmpty else { return }
        let fm = FileManager.default
        let marker = "\(config.toolsDir)/node_modules/@wonderwhy-er/desktop-commander/package.json"
        if fm.fileExists(atPath: marker) { return }

        guard let npmPath = findNpmExecutable() else { return }
        try? fm.createDirectory(atPath: config.toolsDir, withIntermediateDirectories: true)
        let pkgPath = "\(config.toolsDir)/package.json"
        if !fm.fileExists(atPath: pkgPath) {
            let initPkg = "{\"name\":\"link-local-tools\",\"version\":\"1.0.0\",\"private\":true}\n"
            try? initPkg.write(toFile: pkgPath, atomically: true, encoding: .utf8)
        }
        let logHandle = openRollingLogHandle("tools-install")
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: npmPath)
        proc.arguments = ["install", "--no-audit", "--no-fund", "@wonderwhy-er/desktop-commander", "chrome-devtools-mcp"]
        proc.currentDirectoryURL = URL(fileURLWithPath: config.toolsDir)
        var env = ProcessInfo.processInfo.environment
        let npmDir = URL(fileURLWithPath: npmPath).deletingLastPathComponent().path
        env["PATH"] = "\(npmDir):/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
        proc.environment = env
        if let logHandle {
            proc.standardOutput = logHandle
            proc.standardError = logHandle
        }
        try? proc.run()
        proc.waitUntilExit()
        try? logHandle?.close()
    }

    private func findNpmExecutable() -> String? {
        let fm = FileManager.default
        let home = fm.homeDirectoryForCurrentUser.path
        var candidates = ["/opt/homebrew/bin/npm", "/usr/local/bin/npm", "/usr/bin/npm"]
        let nvmDir = "\(home)/.nvm/versions/node"
        if let vers = try? fm.contentsOfDirectory(atPath: nvmDir) {
            for v in vers.sorted().reversed() {
                candidates.insert("\(nvmDir)/\(v)/bin/npm", at: 0)
            }
        }
        return candidates.first(where: { fm.isExecutableFile(atPath: $0) })
    }

    private func terminateTree(_ proc: Process) {
        let pid = proc.processIdentifier
        if pid > 0 {
            let pk = Process()
            pk.executableURL = URL(fileURLWithPath: "/usr/bin/pkill")
            pk.arguments = ["-TERM", "-P", "\(pid)"]
            try? pk.run()
            pk.waitUntilExit()
        }
        if proc.isRunning {
            proc.terminate()
        }
    }

    private func killTreeHard(_ proc: Process) {
        let pid = proc.processIdentifier
        if pid > 0 {
            let pk = Process()
            pk.executableURL = URL(fileURLWithPath: "/usr/bin/pkill")
            pk.arguments = ["-KILL", "-P", "\(pid)"]
            try? pk.run()
            pk.waitUntilExit()
            kill(pid, SIGKILL)
        }
    }
}

// Link (link-hub) macOS 一体化原生桌面客户端：主界面 + 内嵌 LinkRDP/link-p2p/mcp-proxy/SSH 隧道守护 + 统一 TCC 权限 + 持久签名自更新
final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler {
    private var window: NSWindow!
    private var webView: WKWebView!
    private var childWindows: [NSWindow] = []
    private var childWindowUrls: [ObjectIdentifier: String] = [:]
    private var fallbackCheckedViews: Set<ObjectIdentifier> = []
    private var statusItem: NSStatusItem!
    private var nodeStatusMenuItem: NSMenuItem!
    private var permStatusMenuItem: NSMenuItem!
    private var probeTimer: Timer?
    private var restartingNode = false
    private var lastAutoReconnect = Date.distantPast
    private var updateInFlight = false
    private var updateDownloader: MacUpdateDownloader?
    private var updateSession: URLSession?
    private var supervisor: EmbeddedNodeSupervisor!
    private let startInBackground: Bool

    init(startInBackground: Bool) {
        self.startInBackground = startInBackground
        super.init()
    }

    private var appVersion: String {
        (Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines).nilIfEmpty ?? "1.1.0"
    }

    private var appBuild: Int {
        Int((Bundle.main.infoDictionary?["CFBundleVersion"] as? String) ?? "") ?? 4
    }

    private let configPath = FileManager.default.homeDirectoryForCurrentUser
        .appendingPathComponent(".config/meshpilot/config.json").path
    private let localReadyURL = URL(string: "http://127.0.0.1:18080/_readyz")!

    private func loadLocalConfig() -> [String: String] {
        guard let data = try? Data(contentsOf: URL(fileURLWithPath: configPath)),
              let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return [:]
        }
        var out: [String: String] = [:]
        for (k, v) in json {
            if let s = v as? String { out[k] = s }
        }
        return out
    }

    private var hubURL: URL {
        let raw = ProcessInfo.processInfo.environment["MESHPILOT_URL"]
            ?? loadLocalConfig()["url"]
            ?? "http://127.0.0.1:4100/"
        let normalized = raw.hasSuffix("/") ? raw : raw + "/"
        return URL(string: normalized) ?? URL(string: "http://127.0.0.1:4100/")!
    }

    private var loginURL: URL { hubURL.appendingPathComponent("hub/api/auth/login") }

    private var rdpHealthURL: URL {
        URL(string: "http://127.0.0.1:\(supervisor.config.rdpPort)/_health")!
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.regular)
        supervisor = EmbeddedNodeSupervisor(config: EmbeddedNodeConfig.load())
        supervisor.start()

        setupMainMenu()
        setupStatusBar()
        setupWindow()
        refreshPermissionStatus()
        probeLocalNode()
        probeTimer = Timer.scheduledTimer(withTimeInterval: 10.0, repeats: true) { [weak self] _ in
            self?.refreshPermissionStatus()
            self?.probeLocalNode()
        }
        NSWorkspace.shared.notificationCenter.addObserver(
            self,
            selector: #selector(handleSystemWake),
            name: NSWorkspace.didWakeNotification,
            object: nil
        )
    }

    func applicationWillTerminate(_ notification: Notification) {
        probeTimer?.invalidate()
        supervisor?.stopAll()
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showMainWindow()
        return true
    }

    @objc private func handleSystemWake() {
        DispatchQueue.main.asyncAfter(deadline: .now() + 3.0) { [weak self] in
            guard let self else { return }
            if self.supervisor.isEnabled {
                self.supervisor.restartTunnel()
            }
            self.probeLocalNode()
        }
    }

    private func setupMainMenu() {
        let mainMenu = NSMenu()
        let appMenuItem = NSMenuItem()
        let appMenu = NSMenu()
        appMenu.addItem(NSMenuItem(title: "关于 Link", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: ""))
        let checkUpdItem = NSMenuItem(title: "检查客户端更新…", action: #selector(checkForUpdates), keyEquivalent: "")
        checkUpdItem.target = self
        appMenu.addItem(checkUpdItem)
        appMenu.addItem(.separator())
        appMenu.addItem(NSMenuItem(title: "隐藏窗口", action: #selector(hideMainWindow), keyEquivalent: "w"))
        appMenu.addItem(NSMenuItem(title: "退出 Link（停止本机节点）", action: #selector(quitApp), keyEquivalent: "q"))
        appMenuItem.submenu = appMenu
        mainMenu.addItem(appMenuItem)

        let editMenuItem = NSMenuItem()
        let editMenu = NSMenu(title: "编辑")
        editMenu.addItem(NSMenuItem(title: "撤销", action: Selector(("undo:")), keyEquivalent: "z"))
        editMenu.addItem(NSMenuItem(title: "重做", action: Selector(("redo:")), keyEquivalent: "Z"))
        editMenu.addItem(.separator())
        editMenu.addItem(NSMenuItem(title: "剪切", action: #selector(NSText.cut(_:)), keyEquivalent: "x"))
        editMenu.addItem(NSMenuItem(title: "拷贝", action: #selector(NSText.copy(_:)), keyEquivalent: "c"))
        editMenu.addItem(NSMenuItem(title: "粘贴", action: #selector(NSText.paste(_:)), keyEquivalent: "v"))
        editMenu.addItem(NSMenuItem(title: "全选", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a"))
        editMenuItem.submenu = editMenu
        mainMenu.addItem(editMenuItem)

        let viewMenuItem = NSMenuItem()
        let viewMenu = NSMenu(title: "视图")
        viewMenu.addItem(NSMenuItem(title: "开启新对话", action: #selector(newChat), keyEquivalent: "n"))
        viewMenu.addItem(NSMenuItem(title: "刷新页面", action: #selector(reloadPage), keyEquivalent: "r"))
        viewMenuItem.submenu = viewMenu
        mainMenu.addItem(viewMenuItem)
        NSApp.mainMenu = mainMenu
    }

    private func setupStatusBar() {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let btn = statusItem.button {
            btn.image = NSImage(systemSymbolName: "cpu", accessibilityDescription: "Link")
            if btn.image == nil { btn.title = "Link" }
            btn.toolTip = "Link · Mac 一体化节点"
        }
        let menu = NSMenu()
        nodeStatusMenuItem = NSMenuItem(title: "本机节点：检测中...", action: nil, keyEquivalent: "")
        nodeStatusMenuItem.isEnabled = false
        menu.addItem(nodeStatusMenuItem)

        permStatusMenuItem = NSMenuItem(title: "系统权限：检测中...", action: #selector(requestAndOpenPrivacySettings), keyEquivalent: "")
        permStatusMenuItem.target = self
        menu.addItem(permStatusMenuItem)

        menu.addItem(.separator())
        for (title, sel) in [
            ("打开 Link", #selector(showMainWindow)),
            ("开启新对话", #selector(newChatAndShow)),
            ("刷新对话界面", #selector(reloadPage)),
            ("检查客户端更新…", #selector(checkForUpdates)),
            ("重启本机节点与隧道", #selector(restartLocalNode)),
            ("注册并打开录屏 / 辅助功能设置", #selector(requestAndOpenPrivacySettings)),
        ] {
            let item = NSMenuItem(title: title, action: sel, keyEquivalent: "")
            item.target = self
            menu.addItem(item)
        }
        menu.addItem(.separator())
        let quitItem = NSMenuItem(title: "退出 Link（停止本机节点）", action: #selector(quitApp), keyEquivalent: "")
        quitItem.target = self
        menu.addItem(quitItem)
        statusItem.menu = menu
    }

    private func refreshPermissionStatus() {
        let screenOK = CGPreflightScreenCaptureAccess()
        let axOK = AXIsProcessTrusted()
        let sMark = screenOK ? "✓" : "未授权"
        let aMark = axOK ? "✓" : "未授权"
        permStatusMenuItem?.title = "系统权限：录屏 \(sMark) · 辅助功能 \(aMark)"
    }

    private func computeDefaultWindowRect() -> NSRect {
        let vf = NSScreen.main?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let w = min(max(vf.width * 0.78, 1120), 1560)
        let h = min(max(vf.height * 0.85, 720), 1020)
        return NSRect(x: vf.origin.x + max(0, (vf.width - w) / 2), y: vf.origin.y + max(0, (vf.height - h) / 2), width: w, height: h)
    }

    private func setupWindow() {
        let cfg = WKWebViewConfiguration()
        cfg.websiteDataStore = .default()
        cfg.userContentController.add(self, name: "agentHubTheme")
        // 本机标识只用于区分远端设备，不把节点口令传入网页。
        var proof = "null"
        if supervisor.isEnabled,
           let data = FileManager.default.contents(atPath: supervisor.config.mcpConfigPath),
           let json = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
           let proxy = json["mcpProxy"] as? [String: Any],
           let options = proxy["options"] as? [String: Any],
           let tokens = options["authTokens"] as? [String],
           let token = tokens.first?.trimmingCharacters(in: .whitespacesAndNewlines), !token.isEmpty {
            let nonce = UUID().uuidString
            let mac = HMAC<SHA256>.authenticationCode(for: Data("link-node:v1:\(nonce)".utf8), using: SymmetricKey(data: Data(token.utf8)))
            let hex = mac.map { String(format: "%02x", $0) }.joined()
            proof = "{nonce:'\(nonce)',proof:'\(hex)'}"
        }
        let hub = String(decoding: try! JSONEncoder().encode(hubURL.absoluteString), as: UTF8.self)
        let nativeInfoJS = "if (location.origin === new URL(\(hub)).origin) window.__LINK_NATIVE_APP__ = { platform: 'macos', version: '\(appVersion)', build: \(appBuild), supportsSelfUpdate: true, unifiedNode: true, nodeProof: \(proof) };"
        cfg.userContentController.addUserScript(WKUserScript(source: nativeInfoJS, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        webView = WKWebView(frame: .zero, configuration: cfg)
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.allowsBackForwardNavigationGestures = true
        webView.setValue(false, forKey: "drawsBackground")
        webView.customUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) LinkMac/1.1"

        let initialRect = computeDefaultWindowRect()
        window = NSWindow(contentRect: initialRect, styleMask: [.titled, .closable, .miniaturizable, .resizable], backing: .buffered, defer: false)
        window.title = "Link"
        window.minSize = NSSize(width: 760, height: 540)
        if !window.setFrameUsingName("MeshPilotMainWindow") {
            window.setFrame(initialRect, display: false)
        }
        window.setFrameAutosaveName("MeshPilotMainWindow")

        let savedTheme = UserDefaults.standard.string(forKey: "MeshPilotTheme")
        let isDark = savedTheme == "dark" ? true : (savedTheme == "light" ? false : NSApp.effectiveAppearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua)
        window.appearance = NSAppearance(named: isDark ? .darkAqua : .aqua)
        window.backgroundColor = isDark ? NSColor(calibratedRed: 0.067, green: 0.071, blue: 0.082, alpha: 1.0) : .white

        window.delegate = self
        window.isReleasedWhenClosed = false
        window.contentView = webView
        if !startInBackground {
            window.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
        }
        autoLoginAndLoad()
    }

    private func resolvePassword() -> String {
        if let envPw = ProcessInfo.processInfo.environment["MESHPILOT_PASSWORD"], !envPw.isEmpty { return envPw }
        return loadLocalConfig()["password"] ?? ""
    }

    private func autoLoginAndLoad() {
        let pw = resolvePassword()
        if pw.isEmpty {
            webView.load(URLRequest(url: hubURL))
            return
        }
        var req = URLRequest(url: loginURL)
        req.httpMethod = "POST"
        req.timeoutInterval = 5
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONSerialization.data(withJSONObject: ["password": pw])
        URLSession.shared.dataTask(with: req) { [weak self] _, response, _ in
            guard let self else { return }
            guard let httpResp = response as? HTTPURLResponse, (200...299).contains(httpResp.statusCode) else {
                DispatchQueue.main.async { self.webView.load(URLRequest(url: self.hubURL)) }
                return
            }
            var fields: [String: String] = [:]
            for (k, v) in httpResp.allHeaderFields { fields["\(k)"] = "\(v)" }
            let cookies = HTTPCookie.cookies(withResponseHeaderFields: fields, for: self.loginURL)
            if cookies.isEmpty {
                DispatchQueue.main.async { self.webView.load(URLRequest(url: self.hubURL)) }
                return
            }
            DispatchQueue.main.async {
                let store = self.webView.configuration.websiteDataStore.httpCookieStore
                let group = DispatchGroup()
                for c in cookies { group.enter(); store.setCookie(c) { group.leave() } }
                group.notify(queue: .main) { self.webView.load(URLRequest(url: self.hubURL)) }
            }
        }.resume()
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        if sender !== self.window {
            return true
        }
        sender.saveFrame(usingName: "MeshPilotMainWindow")
        sender.orderOut(nil)
        return false
    }

    @objc private func showMainWindow() { window.makeKeyAndOrderFront(nil); NSApp.activate(ignoringOtherApps: true) }
    @objc private func hideMainWindow() { window.saveFrame(usingName: "MeshPilotMainWindow"); window.orderOut(nil) }
    @objc private func reloadPage() { if webView.url == nil { webView.load(URLRequest(url: hubURL)) } else { webView.reload() } }
    @objc private func newChat() { webView.evaluateJavaScript("window.__agentHubNewChat && window.__agentHubNewChat();", completionHandler: nil) }
    @objc private func newChatAndShow() { showMainWindow(); newChat() }
    @objc private func quitApp() { window.saveFrame(usingName: "MeshPilotMainWindow"); NSApp.terminate(nil) }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.name == "agentHubTheme", let msg = message.body as? String else { return }
        if msg == "reconnect-node" {
            DispatchQueue.main.async { [weak self] in
                guard let self, !self.restartingNode, Date().timeIntervalSince(self.lastAutoReconnect) >= 15 else { return }
                self.lastAutoReconnect = Date()
                self.nodeStatusMenuItem.title = "本机节点：正在重启隧道与服务..."
                self.restartLocalNode()
            }
            return
        }
        if msg.hasPrefix("update:start:") {
            let jsonPart = String(msg.dropFirst("update:start:".count))
            if let data = jsonPart.data(using: .utf8),
               let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
               let urlStr = obj["url"] as? String,
               let shaStr = obj["sha256"] as? String {
                let verStr = (obj["version"] as? String) ?? ""
                startNativeUpdate(rawURL: urlStr, expectedSHA256: shaStr, targetVersion: verStr)
            } else {
                emitUpdateProgress(state: "error", progress: 0, message: "更新参数格式无效")
            }
            return
        }
        guard msg == "dark" || msg == "light" else { return }
        UserDefaults.standard.set(msg, forKey: "MeshPilotTheme")
        let dark = (msg == "dark")
        DispatchQueue.main.async { [weak self] in
            self?.window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            self?.window.backgroundColor = dark ? NSColor(calibratedRed: 0.067, green: 0.071, blue: 0.082, alpha: 1.0) : .white
        }
    }

    @objc private func checkForUpdates() {
        showMainWindow()
        webView.evaluateJavaScript("window.__linkCheckClientUpdate && window.__linkCheckClientUpdate(true);", completionHandler: nil)
    }

    private func emitUpdateProgress(state: String, progress: Int, message: String) {
        let payload: [String: Any] = ["state": state, "progress": progress, "message": message]
        guard let raw = try? JSONSerialization.data(withJSONObject: payload),
              let jsonStr = String(data: raw, encoding: .utf8) else { return }
        DispatchQueue.main.async { [weak self] in
            self?.webView?.evaluateJavaScript("window.__linkNativeUpdateProgress && window.__linkNativeUpdateProgress(\(jsonStr));", completionHandler: nil)
        }
    }

    // macOS 一体化自更新：携带登录 Cookie 流式下载 ZIP -> SHA-256 校验 -> 解压 -> 由内向外沿用持久证书重签 -> 优雅停内嵌服务后原子替换并重启
    private func startNativeUpdate(rawURL: String, expectedSHA256: String, targetVersion: String) {
        guard !updateInFlight else { return }
        let bundlePath = Bundle.main.bundlePath
        if !bundlePath.hasSuffix(".app") {
            emitUpdateProgress(state: "error", progress: 0, message: "当前以裸二进制运行，不支持自动覆盖安装：\(bundlePath)")
            return
        }
        let expectedHash = expectedSHA256.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard expectedHash.count == 64 else {
            emitUpdateProgress(state: "error", progress: 0, message: "服务端未提供合法 SHA-256 校验值，已拒绝安装")
            return
        }
        let dlURL: URL? = (rawURL.hasPrefix("http://") || rawURL.hasPrefix("https://"))
            ? URL(string: rawURL)
            : URL(string: rawURL, relativeTo: hubURL)?.absoluteURL
        guard let downloadURL = dlURL else {
            emitUpdateProgress(state: "error", progress: 0, message: "更新下载地址无效")
            return
        }

        updateInFlight = true
        emitUpdateProgress(state: "downloading", progress: 2, message: "正在下载 Link v\(targetVersion)…")

        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.webView.configuration.websiteDataStore.httpCookieStore.getAllCookies { cookies in
                var req = URLRequest(url: downloadURL)
                req.timeoutInterval = 180
                let matched = cookies.filter { c in
                    guard let host = downloadURL.host else { return false }
                    let dom = c.domain.hasPrefix(".") ? String(c.domain.dropFirst()) : c.domain
                    return host == dom || host.hasSuffix("." + dom)
                }
                let cookieHeader = matched.map { "\($0.name)=\($0.value)" }.joined(separator: "; ")
                if !cookieHeader.isEmpty {
                    req.setValue(cookieHeader, forHTTPHeaderField: "Cookie")
                }

                let downloader = MacUpdateDownloader(
                    onProgress: { [weak self] pct in
                        self?.emitUpdateProgress(state: "downloading", progress: pct, message: "正在下载 Link v\(targetVersion)（\(pct)%）…")
                    },
                    onComplete: { [weak self] result in
                        guard let self else { return }
                        switch result {
                        case .failure(let err):
                            self.updateInFlight = false
                            self.emitUpdateProgress(state: "error", progress: 0, message: "下载失败：\(err.localizedDescription)")
                        case .success(let zipURL):
                            DispatchQueue.global(qos: .userInitiated).async {
                                self.verifyAndInstallMacZip(zipURL: zipURL, expectedHash: expectedHash, targetBundlePath: bundlePath, targetVersion: targetVersion)
                            }
                        }
                    }
                )
                let session = URLSession(configuration: .ephemeral, delegate: downloader, delegateQueue: nil)
                self.updateDownloader = downloader
                self.updateSession = session
                session.downloadTask(with: req).resume()
            }
        }
    }

    private func computeFileSHA256(url: URL) throws -> String {
        let fh = try FileHandle(forReadingFrom: url)
        defer { try? fh.close() }
        var hasher = SHA256()
        while autoreleasepool(invoking: {
            let chunk = fh.readData(ofLength: 1024 * 1024)
            if chunk.isEmpty { return false }
            hasher.update(data: chunk)
            return true
        }) {}
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
    }

    private func detectPersistentSignIdentity(forAppPath appPath: String) -> String {
        let p1 = Process()
        p1.executableURL = URL(fileURLWithPath: "/usr/bin/codesign")
        p1.arguments = ["-dvv", appPath]
        let errPipe = Pipe()
        p1.standardOutput = Pipe()
        p1.standardError = errPipe
        if (try? p1.run()) != nil {
            p1.waitUntilExit()
            let text = String(data: errPipe.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
            for line in text.split(separator: "\n") {
                let trimmed = line.trimmingCharacters(in: .whitespaces)
                if trimmed.hasPrefix("Authority=") {
                    let auth = String(trimmed.dropFirst("Authority=".count)).trimmingCharacters(in: .whitespaces)
                    if !auth.isEmpty && auth.lowercased() != "adhoc" {
                        return auth
                    }
                }
            }
        }
        let p2 = Process()
        p2.executableURL = URL(fileURLWithPath: "/usr/bin/security")
        p2.arguments = ["find-identity", "-v", "-p", "codesigning"]
        let outPipe = Pipe()
        p2.standardOutput = outPipe
        p2.standardError = Pipe()
        if (try? p2.run()) != nil {
            p2.waitUntilExit()
            let text = String(data: outPipe.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
            var fallback = ""
            for line in text.split(separator: "\n") {
                guard let q1 = line.firstIndex(of: "\""), let q2 = line.lastIndex(of: "\""), q2 > q1 else { continue }
                let name = String(line[line.index(after: q1)..<q2]).trimmingCharacters(in: .whitespaces)
                if name.isEmpty { continue }
                if name.lowercased().contains("link local code signing") || name.lowercased().contains("meshpilot") {
                    return name
                }
                if fallback.isEmpty { fallback = name }
            }
            if !fallback.isEmpty { return fallback }
        }
        return ""
    }

    // 由内向外使用持久证书重签全部内嵌辅助二进制与主 .app，保证 macOS TCC 权限不失效
    private func resignAppBundleInsideOut(appURL: URL, signIdentity: String, bundleId: String) {
        let fm = FileManager.default
        let macosDir = appURL.appendingPathComponent("Contents/MacOS")
        let mainExec = (NSDictionary(contentsOf: appURL.appendingPathComponent("Contents/Info.plist"))?["CFBundleExecutable"] as? String) ?? ""
        if let files = try? fm.contentsOfDirectory(at: macosDir, includingPropertiesForKeys: nil) {
            for f in files where f.lastPathComponent != mainExec {
                let cs = Process()
                cs.executableURL = URL(fileURLWithPath: "/usr/bin/codesign")
                cs.arguments = ["--force", "--sign", signIdentity, "--identifier", "\(bundleId).\(f.lastPathComponent)", f.path]
                try? cs.run()
                cs.waitUntilExit()
            }
        }
        let outer = Process()
        outer.executableURL = URL(fileURLWithPath: "/usr/bin/codesign")
        outer.arguments = ["--force", "--sign", signIdentity, "--identifier", bundleId, appURL.path]
        try? outer.run()
        outer.waitUntilExit()
    }

    private func verifyAndInstallMacZip(zipURL: URL, expectedHash: String, targetBundlePath: String, targetVersion: String) {
        let fm = FileManager.default
        let extractDir = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("link-macos-extract-\(ProcessInfo.processInfo.processIdentifier)")
        defer { try? fm.removeItem(at: zipURL) }

        emitUpdateProgress(state: "verifying", progress: 99, message: "正在校验安装包 SHA-256…")
        do {
            let actualHash = try computeFileSHA256(url: zipURL)
            if actualHash != expectedHash {
                updateInFlight = false
                emitUpdateProgress(state: "error", progress: 0, message: "安装包 SHA-256 校验失败，已中止升级")
                return
            }

            emitUpdateProgress(state: "installing", progress: 100, message: "校验通过，正在沿用签名并重启至 v\(targetVersion)…")
            try? fm.removeItem(at: extractDir)
            try fm.createDirectory(at: extractDir, withIntermediateDirectories: true)

            let ditto = Process()
            ditto.executableURL = URL(fileURLWithPath: "/usr/bin/ditto")
            ditto.arguments = ["-xk", zipURL.path, extractDir.path]
            try ditto.run()
            ditto.waitUntilExit()
            if ditto.terminationStatus != 0 {
                throw NSError(domain: "LinkUpdate", code: Int(ditto.terminationStatus), userInfo: [NSLocalizedDescriptionKey: "解压更新包失败 (ditto exit \(ditto.terminationStatus))"])
            }

            let items = try fm.contentsOfDirectory(at: extractDir, includingPropertiesForKeys: nil)
            guard let newAppURL = items.first(where: { $0.pathExtension == "app" }) else {
                throw NSError(domain: "LinkUpdate", code: 2, userInfo: [NSLocalizedDescriptionKey: "更新包内未找到 .app 应用包"])
            }

            let signIdentity = detectPersistentSignIdentity(forAppPath: targetBundlePath)
            let bundleId = Bundle.main.bundleIdentifier ?? "io.meshpilot.app"
            if !signIdentity.isEmpty {
                resignAppBundleInsideOut(appURL: newAppURL, signIdentity: signIdentity, bundleId: bundleId)
            }

            let pid = ProcessInfo.processInfo.processIdentifier
            let scriptPath = NSTemporaryDirectory() + "link-macos-swap-\(pid).sh"
            let escTarget = targetBundlePath.replacingOccurrences(of: "'", with: "'\\''")
            let escNewApp = newAppURL.path.replacingOccurrences(of: "'", with: "'\\''")
            let escExtract = extractDir.path.replacingOccurrences(of: "'", with: "'\\''")
            let script = """
            #!/bin/sh
            set -e
            OLD_PID=\(pid)
            TARGET='\(escTarget)'
            NEW_APP='\(escNewApp)'
            EXTRACT_DIR='\(escExtract)'
            BACKUP="${TARGET}.bak.${OLD_PID}"
            i=0
            while kill -0 "$OLD_PID" 2>/dev/null && [ "$i" -lt 80 ]; do
              sleep 0.25
              i=$((i + 1))
            done
            rm -rf "$BACKUP"
            mv "$TARGET" "$BACKUP"
            if ! mv "$NEW_APP" "$TARGET"; then
              mv "$BACKUP" "$TARGET"
              exit 1
            fi
            rm -rf "$BACKUP" "$EXTRACT_DIR"
            /usr/bin/xattr -dr com.apple.quarantine "$TARGET" 2>/dev/null || true
            /usr/bin/open -n "$TARGET" --args --wait-pid "$OLD_PID"
            rm -f "$0"
            """
            try script.write(toFile: scriptPath, atomically: true, encoding: .utf8)
            try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: scriptPath)

            let helper = Process()
            helper.executableURL = URL(fileURLWithPath: "/bin/sh")
            helper.arguments = [scriptPath]
            try helper.run()

            DispatchQueue.main.asyncAfter(deadline: .now() + 0.35) {
                NSApp.terminate(nil)
            }
        } catch {
            updateInFlight = false
            try? fm.removeItem(at: extractDir)
            emitUpdateProgress(state: "error", progress: 0, message: "安装失败：\(error.localizedDescription)")
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if let url = navigationAction.request.url, let scheme = url.scheme?.lowercased(), (scheme == "http" || scheme == "https" || scheme == "mailto"), url.host != hubURL.host {
            NSWorkspace.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        guard let url = navigationAction.request.url else { return nil }
        let q = url.query ?? ""
        if url.host == hubURL.host && (q.contains("detached=1") || q.contains("mode=rdp") || q.contains("mode=chat")) {
            let comps = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
            func qInt(_ k: String) -> CGFloat? {
                guard let v = comps.first(where: { $0.name == k })?.value, let d = Double(v) else { return nil }
                return CGFloat(d)
            }
            let isChat = q.contains("mode=chat")
            let w = max(780, qInt("ww") ?? CGFloat(windowFeatures.width?.doubleValue ?? 1280))
            let h = max(500, qInt("wh") ?? CGFloat(windowFeatures.height?.doubleValue ?? 800))
            let pop = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: w, height: h),
                styleMask: [.titled, .closable, .miniaturizable, .resizable],
                backing: .buffered,
                defer: false
            )
            pop.title = isChat ? "Link · 对话" : "Link 远控"
            pop.appearance = NSAppearance(named: .darkAqua)
            pop.backgroundColor = NSColor(calibratedRed: 0.04, green: 0.05, blue: 0.07, alpha: 1.0)
            pop.isReleasedWhenClosed = false
            if let wx = qInt("wx"), let wy = qInt("wy"), let scr = NSScreen.main {
                let cocoaY = max(20, scr.frame.height - wy - h)
                pop.setFrameOrigin(NSPoint(x: max(10, wx), y: cocoaY))
            } else {
                pop.center()
            }
            let childWeb = WKWebView(frame: pop.contentView!.bounds, configuration: configuration)
            childWeb.autoresizingMask = [.width, .height]
            childWeb.navigationDelegate = self
            childWeb.uiDelegate = self
            childWeb.customUserAgent = webView.customUserAgent
            pop.contentView = childWeb
            pop.delegate = self
            childWindows.append(pop)
            childWindowUrls[ObjectIdentifier(pop)] = url.absoluteString
            pop.makeKeyAndOrderFront(nil)
            return childWeb
        }
        if url.host == hubURL.host {
            webView.load(navigationAction.request)
        } else {
            NSWorkspace.shared.open(url)
        }
        return nil
    }

    func webViewDidClose(_ webView: WKWebView) {
        if let win = webView.window, win !== self.window {
            win.close()
        }
    }

    func windowWillClose(_ notification: Notification) {
        if let win = notification.object as? NSWindow, win !== self.window {
            if let childWeb = win.contentView as? WKWebView {
                fallbackCheckedViews.remove(ObjectIdentifier(childWeb))
            }
            let closedUrl = childWindowUrls.removeValue(forKey: ObjectIdentifier(win))
            childWindows.removeAll { $0 === win }
            if let closedUrl,
               let data = try? JSONSerialization.data(withJSONObject: [closedUrl]),
               let arrStr = String(data: data, encoding: .utf8),
               arrStr.count >= 2 {
                let jsStr = String(arrStr.dropFirst().dropLast())
                DispatchQueue.main.async { [weak self] in
                    self?.webView.evaluateJavaScript("window.__linkReturnDetachedTab && window.__linkReturnDetachedTab(\(jsStr));", completionHandler: nil)
                }
            }
        }
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        if let win = webView.window, win !== self.window, let t = webView.title, !t.isEmpty {
            win.title = t
        }
        let vid = ObjectIdentifier(webView)
        guard !fallbackCheckedViews.contains(vid),
              let urlStr = webView.url?.absoluteString,
              urlStr.hasPrefix(hubURL.absoluteString) else { return }
        fallbackCheckedViews.insert(vid)
        let pw = resolvePassword()
        guard !pw.isEmpty,
              let data = try? JSONSerialization.data(withJSONObject: [pw]),
              let arrStr = String(data: data, encoding: .utf8),
              arrStr.count >= 2 else { return }
        let jsPw = String(arrStr.dropFirst().dropLast())
        let js = """
        (function(){
          fetch('/hub/api/auth/me', {credentials:'same-origin'})
            .then(function(r){ return r.json(); })
            .then(function(d){
              if (d && d.authenticated) return;
              return fetch('/hub/api/auth/login', {
                method: 'POST',
                credentials: 'same-origin',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({password: \(jsPw)})
              }).then(function(r){ if (r.ok) location.reload(); });
            });
        })();
        """
        webView.evaluateJavaScript(js, completionHandler: nil)
    }

    @objc private func requestAndOpenPrivacySettings() {
        _ = CGRequestScreenCaptureAccess()
        let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
        _ = AXIsProcessTrustedWithOptions(opts)
        refreshPermissionStatus()
        let urlStr = CGPreflightScreenCaptureAccess()
            ? "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility"
            : "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"
        if let url = URL(string: urlStr) {
            NSWorkspace.shared.open(url)
        }
    }

    @objc private func restartLocalNode() {
        guard !restartingNode, supervisor.isEnabled else { return }
        restartingNode = true
        nodeStatusMenuItem.title = "本机节点：正在重启内嵌服务与隧道..."
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            guard let self else { return }
            self.supervisor.restartAll()
            DispatchQueue.main.asyncAfter(deadline: .now() + 2.0) {
                self.restartingNode = false
                self.probeLocalNode()
            }
        }
    }

    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.begin { resp in completionHandler(resp == .OK ? panel.urls : nil) }
    }

    private func probeLocalNode() {
        guard supervisor.isEnabled else {
            nodeStatusMenuItem.title = "本机节点：仅控制端模式"
            statusItem.button?.title = ""
            return
        }

        let group = DispatchGroup()
        var mcpOK = false
        var mcpCount = 0
        var rdpOK = false

        group.enter()
        URLSession.shared.dataTask(with: localReadyURL) { data, resp, err in
            if err == nil && (resp as? HTTPURLResponse)?.statusCode == 200 {
                mcpOK = true
                if let data, let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any], let sc = obj["serverCount"] as? Int {
                    mcpCount = sc
                }
            }
            group.leave()
        }.resume()

        group.enter()
        URLSession.shared.dataTask(with: rdpHealthURL) { _, resp, err in
            if err == nil && (resp as? HTTPURLResponse)?.statusCode == 200 {
                rdpOK = true
            }
            group.leave()
        }.resume()

        group.notify(queue: .main) { [weak self] in
            guard let self else { return }
            let tunnelUp = self.supervisor.isTunnelRunning
            let rdpText = rdpOK ? "远控" : "远控启动中"
            if !mcpOK {
                self.nodeStatusMenuItem.title = "本机节点：mcp-proxy 启动中/离线"
                self.statusItem.button?.title = "!"
            } else if !tunnelUp {
                self.nodeStatusMenuItem.title = "本机节点：仅本地 (\(mcpCount) MCP · \(rdpText) · 隧道重连中)"
                self.statusItem.button?.title = "!"
            } else {
                self.nodeStatusMenuItem.title = "本机节点：在线 (\(mcpCount) MCP · \(rdpText) · 隧道正常)"
                self.statusItem.button?.title = ""
            }
        }
    }
}

private extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

// 启动前解析 --wait-pid 与 --background，保证自更新交接端口干净且开机可静默进菜单栏
let cliArgs = CommandLine.arguments
if let idx = cliArgs.firstIndex(of: "--wait-pid"), idx + 1 < cliArgs.count, let oldPid = Int32(cliArgs[idx + 1]), oldPid > 0 {
    let deadline = Date().addingTimeInterval(12.0)
    while Date() < deadline && kill(oldPid, 0) == 0 {
        Thread.sleep(forTimeInterval: 0.2)
    }
}
let startInBackground = cliArgs.contains("--background")

// 单实例防重复拉起：若已有同 BundleID 实例存活，直接激活旧窗口并退出，避免重复启动内嵌服务
if let bid = Bundle.main.bundleIdentifier {
    let others = NSRunningApplication.runningApplications(withBundleIdentifier: bid)
        .filter { $0.processIdentifier != ProcessInfo.processInfo.processIdentifier }
    if let existing = others.first {
        if !startInBackground {
            existing.activate(options: [.activateIgnoringOtherApps])
        }
        exit(0)
    }
}

let app = NSApplication.shared
let delegate = AppDelegate(startInBackground: startInBackground)
app.delegate = delegate
app.run()
