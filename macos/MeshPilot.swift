import AppKit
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

// Link (link-hub) macOS 原生桌面客户端（窗口尺寸记忆 + WKWebView + 菜单栏节点/隧道守护 + 持久签名一键自更新）
final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler {
    private var window: NSWindow!
    private var webView: WKWebView!
    private var childWindows: [NSWindow] = []
    private var childWindowUrls: [ObjectIdentifier: String] = [:]
    private var fallbackCheckedViews: Set<ObjectIdentifier> = []
    private var statusItem: NSStatusItem!
    private var nodeStatusMenuItem: NSMenuItem!
    private var probeTimer: Timer?
    private var startupAutoChecked = false
    private var restartingNode = false
    private var lastAutoReconnect = Date.distantPast
    private var updateInFlight = false
    private var updateDownloader: MacUpdateDownloader?
    private var updateSession: URLSession?

    private var appVersion: String {
        (Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String)?.trimmingCharacters(in: .whitespacesAndNewlines).nilIfEmpty ?? "1.0.2"
    }

    private var appBuild: Int {
        Int((Bundle.main.infoDictionary?["CFBundleVersion"] as? String) ?? "") ?? 3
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

    private var restartScript: String {
        ProcessInfo.processInfo.environment["MESHPILOT_RESTART_SCRIPT"]
            ?? loadLocalConfig()["restartScript"]
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".config/meshpilot/restart.sh").path
    }

    private var tunnelLabel: String {
        ProcessInfo.processInfo.environment["MESHPILOT_TUNNEL_LABEL"]
            ?? loadLocalConfig()["tunnelLabel"]
            ?? "io.meshpilot.ssh-tunnel"
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.regular)
        setupMainMenu()
        setupStatusBar()
        setupWindow()
        probeLocalNode()
        probeTimer = Timer.scheduledTimer(withTimeInterval: 10.0, repeats: true) { [weak self] _ in
            self?.probeLocalNode()
        }
        NSWorkspace.shared.notificationCenter.addObserver(
            self,
            selector: #selector(handleSystemWake),
            name: NSWorkspace.didWakeNotification,
            object: nil
        )
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showMainWindow()
        return true
    }

    @objc private func handleSystemWake() {
        DispatchQueue.main.asyncAfter(deadline: .now() + 3.0) { [weak self] in
            self?.probeLocalNode(triggerAutoReconnect: true)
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
        appMenu.addItem(NSMenuItem(title: "退出 Link", action: #selector(quitApp), keyEquivalent: "q"))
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
            if btn.image == nil { btn.title = "MP" }
            btn.toolTip = "Link · Mac 节点状态"
        }
        let menu = NSMenu()
        nodeStatusMenuItem = NSMenuItem(title: "本机节点：检测中...", action: nil, keyEquivalent: "")
        nodeStatusMenuItem.isEnabled = false
        menu.addItem(nodeStatusMenuItem)
        menu.addItem(.separator())
        for (title, sel) in [
            ("打开 Link", #selector(showMainWindow)),
            ("开启新对话", #selector(newChatAndShow)),
            ("刷新对话界面", #selector(reloadPage)),
            ("检查客户端更新…", #selector(checkForUpdates)),
            ("重启本机节点与隧道", #selector(restartLocalNode)),
            ("打开系统录屏与辅助功能设置", #selector(openPrivacySettings)),
        ] {
            let item = NSMenuItem(title: title, action: sel, keyEquivalent: "")
            item.target = self
            menu.addItem(item)
        }
        menu.addItem(.separator())
        let quitItem = NSMenuItem(title: "退出 Link", action: #selector(quitApp), keyEquivalent: "")
        quitItem.target = self
        menu.addItem(quitItem)
        statusItem.menu = menu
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
        let nativeInfoJS = "window.__LINK_NATIVE_APP__ = { platform: 'macos', version: '\(appVersion)', build: \(appBuild), supportsSelfUpdate: true };"
        cfg.userContentController.addUserScript(WKUserScript(source: nativeInfoJS, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        webView = WKWebView(frame: .zero, configuration: cfg)
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.allowsBackForwardNavigationGestures = true
        webView.setValue(false, forKey: "drawsBackground")
        webView.customUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) LinkMac/1.0"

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
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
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
                guard let self, !self.restartingNode, Date().timeIntervalSince(self.lastAutoReconnect) >= 20 else { return }
                self.lastAutoReconnect = Date()
                self.nodeStatusMenuItem.title = "本机节点：页面触发重连，正在重启隧道..."
                self.runRestartScript()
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

    // macOS 原生一键自更新：携带登录 Cookie 流式下载 ZIP -> SHA-256 校验 -> 解压 -> 沿用本机持久代码签名证书重签 -> 原子替换并重启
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
                req.timeoutInterval = 120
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
        // 1. 优先沿用当前运行中 .app 的非 ad-hoc 证书 Authority，确保 macOS TCC 权限永久复用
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
        // 2. 兜底扫描本机钥匙串中已配置的持久代码签名证书（优先 Link Local Code Signing）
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

            // 沿用本机持久代码签名证书 + 当前 Bundle ID 重签新包，避免 macOS TCC 权限跨版本失效
            let signIdentity = detectPersistentSignIdentity(forAppPath: targetBundlePath)
            let bundleId = Bundle.main.bundleIdentifier ?? "io.meshpilot.app"
            if !signIdentity.isEmpty {
                let cs = Process()
                cs.executableURL = URL(fileURLWithPath: "/usr/bin/codesign")
                cs.arguments = ["--force", "--deep", "--sign", signIdentity, "--identifier", bundleId, newAppURL.path]
                try? cs.run()
                cs.waitUntilExit()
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
            while kill -0 "$OLD_PID" 2>/dev/null && [ "$i" -lt 60 ]; do
              sleep 0.2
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
            /usr/bin/open -n "$TARGET"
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

    @objc private func openPrivacySettings() {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility") { NSWorkspace.shared.open(url) }
    }

    @objc private func restartLocalNode() { runRestartScript() }

    private func runRestartScript() {
        guard !restartingNode, FileManager.default.fileExists(atPath: restartScript) else { return }
        restartingNode = true
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            guard let self else { return }
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/bin/bash")
            proc.arguments = [self.restartScript]
            try? proc.run()
            proc.waitUntilExit()
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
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

    private func probeLocalNode(triggerAutoReconnect: Bool = false) {
        let task = URLSession.shared.dataTask(with: localReadyURL) { [weak self] data, resp, err in
            let httpOK = (resp as? HTTPURLResponse)?.statusCode == 200
            var count = 0
            if let data, let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any], let sc = obj["serverCount"] as? Int { count = sc }
            let tunnelUp = Self.isLaunchAgentRunning(self?.tunnelLabel ?? "")
            DispatchQueue.main.async {
                guard let self else { return }
                let healthy = (err == nil && httpOK && tunnelUp)
                if err != nil || !httpOK {
                    self.nodeStatusMenuItem.title = "本机节点：mcp-proxy 离线"
                    self.statusItem.button?.title = "!"
                } else if !tunnelUp {
                    self.nodeStatusMenuItem.title = "本机节点：仅本地 (\(count) MCP · 隧道断开)"
                    self.statusItem.button?.title = "!"
                } else {
                    self.nodeStatusMenuItem.title = "本机节点：在线 (\(count) MCP · 隧道正常)"
                    self.statusItem.button?.title = ""
                }
                let shouldTry = triggerAutoReconnect || !self.startupAutoChecked || !healthy
                self.startupAutoChecked = true
                if !healthy && shouldTry && !self.restartingNode && Date().timeIntervalSince(self.lastAutoReconnect) >= 60 {
                    self.lastAutoReconnect = Date()
                    self.runRestartScript()
                }
            }
        }
        task.resume()
    }

    private static func isLaunchAgentRunning(_ label: String) -> Bool {
        guard !label.isEmpty else { return false }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        p.arguments = ["list", label]
        p.standardOutput = Pipe()
        p.standardError = Pipe()
        do { try p.run(); p.waitUntilExit(); return p.terminationStatus == 0 } catch { return false }
    }
}

private extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.run()
