import AppKit
import WebKit

// MeshPilot macOS 原生桌面客户端（内置 WKWebView + 系统菜单栏本机节点状态托盘）
final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler {
    private var window: NSWindow!
    private var webView: WKWebView!
    private var statusItem: NSStatusItem!
    private var nodeStatusMenuItem: NSMenuItem!
    private var probeTimer: Timer?
    private var webFallbackDone = false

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

    private var loginURL: URL {
        return hubURL.appendingPathComponent("hub/api/auth/login")
    }

    private var restartScript: String {
        return ProcessInfo.processInfo.environment["MESHPILOT_RESTART_SCRIPT"]
            ?? loadLocalConfig()["restartScript"]
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".config/meshpilot/restart.sh").path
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
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showMainWindow()
        return true
    }

    private func setupMainMenu() {
        let mainMenu = NSMenu()

        let appMenuItem = NSMenuItem()
        let appMenu = NSMenu()
        appMenu.addItem(NSMenuItem(title: "关于 MeshPilot", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: ""))
        appMenu.addItem(.separator())
        appMenu.addItem(NSMenuItem(title: "隐藏窗口", action: #selector(hideMainWindow), keyEquivalent: "w"))
        appMenu.addItem(NSMenuItem(title: "退出 MeshPilot", action: #selector(quitApp), keyEquivalent: "q"))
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
            btn.image = NSImage(systemSymbolName: "cpu", accessibilityDescription: "MeshPilot")
            if btn.image == nil {
                btn.title = "云端"
            }
            btn.toolTip = "MeshPilot · Mac 节点状态"
        }

        let menu = NSMenu()
        nodeStatusMenuItem = NSMenuItem(title: "本机节点：检测中...", action: nil, keyEquivalent: "")
        nodeStatusMenuItem.isEnabled = false
        menu.addItem(nodeStatusMenuItem)
        menu.addItem(.separator())

        let openItem = NSMenuItem(title: "打开MeshPilot", action: #selector(showMainWindow), keyEquivalent: "")
        openItem.target = self
        menu.addItem(openItem)

        let reloadItem = NSMenuItem(title: "刷新对话界面", action: #selector(reloadPage), keyEquivalent: "")
        reloadItem.target = self
        menu.addItem(reloadItem)

        let restartNodeItem = NSMenuItem(title: "重启本机节点与隧道", action: #selector(restartLocalNode), keyEquivalent: "")
        restartNodeItem.target = self
        menu.addItem(restartNodeItem)

        let permItem = NSMenuItem(title: "打开系统录屏与辅助功能设置", action: #selector(openPrivacySettings), keyEquivalent: "")
        permItem.target = self
        menu.addItem(permItem)

        menu.addItem(.separator())
        let quitItem = NSMenuItem(title: "退出", action: #selector(quitApp), keyEquivalent: "")
        quitItem.target = self
        menu.addItem(quitItem)

        statusItem.menu = menu
    }

    private func setupWindow() {
        let cfg = WKWebViewConfiguration()
        cfg.websiteDataStore = .default()
        cfg.userContentController.add(self, name: "agentHubTheme")
        webView = WKWebView(frame: .zero, configuration: cfg)
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.allowsBackForwardNavigationGestures = true
        webView.customUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) AgentHubMac/1.0"

        window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 1180, height: 780),
            styleMask: [.titled, .closable, .miniaturizable, .resizable],
            backing: .buffered,
            defer: false
        )
        window.title = "MeshPilot"
        window.minSize = NSSize(width: 760, height: 540)
        window.center()
        window.delegate = self
        window.isReleasedWhenClosed = false
        window.contentView = webView
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)

        autoLoginAndLoad()
    }

    // 从环境变量或 ~/.config/meshpilot/config.json 读取可选口令
    private func resolvePassword() -> String {
        if let envPw = ProcessInfo.processInfo.environment["MESHPILOT_PASSWORD"], !envPw.isEmpty {
            return envPw
        }
        return loadLocalConfig()["password"] ?? ""
    }

    // 启动时若配置了口令则自动换取 HttpOnly Cookie，否则直达工作台登录页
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
                DispatchQueue.main.async {
                    self.webView.load(URLRequest(url: self.hubURL))
                }
                return
            }
            var fields: [String: String] = [:]
            for (k, v) in httpResp.allHeaderFields {
                fields["\(k)"] = "\(v)"
            }
            let cookies = HTTPCookie.cookies(withResponseHeaderFields: fields, for: self.loginURL)
            if cookies.isEmpty {
                DispatchQueue.main.async {
                    self.webView.load(URLRequest(url: self.hubURL))
                }
                return
            }
            DispatchQueue.main.async {
                let store = self.webView.configuration.websiteDataStore.httpCookieStore
                let group = DispatchGroup()
                for c in cookies {
                    group.enter()
                    store.setCookie(c) {
                        group.leave()
                    }
                }
                group.notify(queue: .main) {
                    self.webView.load(URLRequest(url: self.hubURL))
                }
            }
        }.resume()
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        // 点关闭按钮隐藏到系统托盘后台驻留
        sender.orderOut(nil)
        return false
    }

    @objc private func showMainWindow() {
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    @objc private func hideMainWindow() {
        window.orderOut(nil)
    }

    @objc private func reloadPage() {
        if webView.url == nil {
            webView.load(URLRequest(url: hubURL))
        } else {
            webView.reload()
        }
    }

    @objc private func newChat() {
        webView.evaluateJavaScript("window.__agentHubNewChat && window.__agentHubNewChat();", completionHandler: nil)
    }

    // 接收前端深浅主题消息并联动 macOS 窗口标题栏外观
    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.name == "agentHubTheme", let theme = message.body as? String else { return }
        DispatchQueue.main.async { [weak self] in
            self?.window.appearance = NSAppearance(named: theme == "dark" ? .darkAqua : .aqua)
        }
    }

    // 外链在系统默认浏览器打开，避免在客户端内跳转离开工作台
    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if let url = navigationAction.request.url,
           let scheme = url.scheme?.lowercased(),
           (scheme == "http" || scheme == "https" || scheme == "mailto"),
           url.host != hubURL.host {
            NSWorkspace.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let url = navigationAction.request.url {
            if url.host == hubURL.host {
                webView.load(navigationAction.request)
            } else {
                NSWorkspace.shared.open(url)
            }
        }
        return nil
    }

    @objc private func openPrivacySettings() {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility") {
            NSWorkspace.shared.open(url)
        }
    }

    @objc private func restartLocalNode() {
        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            guard let self else { return }
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/bin/bash")
            proc.arguments = [self.restartScript]
            try? proc.run()
            proc.waitUntilExit()
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) {
                self.probeLocalNode()
            }
        }
    }

    @objc private func quitApp() {
        NSApp.terminate(nil)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        guard !webFallbackDone,
              let urlStr = webView.url?.absoluteString,
              urlStr.hasPrefix(hubURL.absoluteString) else { return }
        webFallbackDone = true
        let pw = resolvePassword()
        if pw.isEmpty { return }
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
                body: JSON.stringify({password: '\(pw)'})
              }).then(function(r){ if (r.ok) location.reload(); });
            });
        })();
        """
        webView.evaluateJavaScript(js, completionHandler: nil)
    }

    // 支持文件选择弹窗（上传文本附件）
    func webView(
        _ webView: WKWebView,
        runOpenPanelWith parameters: WKOpenPanelParameters,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping ([URL]?) -> Void
    ) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseFiles = true
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.beginSheetModal(for: window) { resp in
            completionHandler(resp == .OK ? panel.urls : nil)
        }
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        let alert = NSAlert()
        alert.messageText = message
        alert.runModal()
        completionHandler()
    }

    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String, initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping (Bool) -> Void) {
        let alert = NSAlert()
        alert.messageText = message
        alert.addButton(withTitle: "确定")
        alert.addButton(withTitle: "取消")
        completionHandler(alert.runModal() == .alertFirstButtonReturn)
    }

    // 定期探测本地 mcp-proxy 与 SSH 隧道状态
    private func probeLocalNode() {
        let task = URLSession.shared.dataTask(with: localReadyURL) { [weak self] data, resp, err in
            let httpOK = (resp as? HTTPURLResponse)?.statusCode == 200
            var count = 0
            if let data,
               let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
               let sc = obj["serverCount"] as? Int {
                count = sc
            }
            let tunnelLabel = ProcessInfo.processInfo.environment["MESHPILOT_TUNNEL_LABEL"] ?? "io.meshpilot.ssh-tunnel"
            let tunnelUp = Self.isLaunchAgentRunning(tunnelLabel)
            DispatchQueue.main.async {
                guard let self else { return }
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
            }
        }
        task.resume()
    }

    private static func isLaunchAgentRunning(_ label: String) -> Bool {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        p.arguments = ["list", label]
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = Pipe()
        do {
            try p.run()
            p.waitUntilExit()
            return p.terminationStatus == 0
        } catch {
            return false
        }
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.run()
