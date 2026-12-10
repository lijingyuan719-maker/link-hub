import AppKit
import WebKit

// Link (link-hub) macOS 原生桌面客户端（窗口尺寸记忆 + WKWebView + 菜单栏节点/隧道守护与唤醒重连）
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
        guard msg == "dark" || msg == "light" else { return }
        UserDefaults.standard.set(msg, forKey: "MeshPilotTheme")
        let dark = (msg == "dark")
        DispatchQueue.main.async { [weak self] in
            self?.window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            self?.window.backgroundColor = dark ? NSColor(calibratedRed: 0.067, green: 0.071, blue: 0.082, alpha: 1.0) : .white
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

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.run()
