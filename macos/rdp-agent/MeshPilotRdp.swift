import Foundation
import AppKit
import CoreGraphics
import ImageIO
import UniformTypeIdentifiers
import ApplicationServices
import ScreenCaptureKit
import Darwin

// MeshPilot macOS 原生远程桌面守护进程
// 基于 ScreenCaptureKit (GPU 缩放 + 硬件光标) + 8×6 脏瓦片差异编码 + CGEvent 键鼠注入
// 仅监听 127.0.0.1:18091，强制校验 Bearer Token

let TILE_COLS = 8
let TILE_ROWS = 6
let TOTAL_TILES = TILE_COLS * TILE_ROWS

final class RdpSessionState {
    var initialized = false
    var displayIdx = 0
    var width = 0
    var height = 0
    var seq: UInt32 = 0
    var tileHashes = [UInt64](repeating: 0, count: TOTAL_TILES)
    var lastAccess = Date()
}

final class InputWakeSignal {
    private let cond = NSCondition()
    private var gen: UInt64 = 0

    func signal() {
        cond.lock()
        gen &+= 1
        cond.broadcast()
        cond.unlock()
    }

    func wait(ms: Int) -> Bool {
        cond.lock()
        let startGen = gen
        let limit = Date(timeIntervalSinceNow: Double(ms) / 1000.0)
        while gen == startGen {
            if !cond.wait(until: limit) { break }
        }
        let woke = (gen != startGen)
        cond.unlock()
        return woke
    }
}

final class MeshPilotRdpMac {
    let authToken: String
    let port: UInt16
    private let sessionsLock = NSLock()
    private var sessions: [String: RdpSessionState] = [:]
    private let captureLock = NSLock()
    private let inputLock = NSLock()
    private let eventSource = CGEventSource(stateID: .hidSystemState)
    private var mouseButtonsMask: Int = 0
    private var lastMousePos: CGPoint?
    private var lastClickTime: TimeInterval = 0
    private var lastClickPos: CGPoint = .zero
    private var lastClickBtn: String = ""
    private var lastClickCount: Int64 = 0
    private var heldKeyFlags = CGEventFlags()
    private let inputWake = InputWakeSignal()
    private var privacyWindows: [NSWindow] = []
    private var privacyActive = false

    init(authToken: String, port: UInt16) {
        self.authToken = authToken
        self.port = port
    }

    func start() {
        let fd = socket(AF_INET, SOCK_STREAM, 0)
        guard fd >= 0 else {
            fputs("创建 socket 失败\n", stderr)
            exit(1)
        }
        var yes: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &yes, socklen_t(MemoryLayout<Int32>.size))

        var addr = sockaddr_in()
        addr.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        addr.sin_family = sa_family_t(AF_INET)
        addr.sin_port = port.bigEndian
        addr.sin_addr.s_addr = inet_addr("127.0.0.1")

        let bindRes = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        guard bindRes == 0 else {
            fputs("绑定 127.0.0.1:\(port) 失败: errno=\(errno)\n", stderr)
            exit(1)
        }
        guard listen(fd, 64) == 0 else {
            fputs("监听端口失败: errno=\(errno)\n", stderr)
            exit(1)
        }

        // 定期清理过期会话缓存
        DispatchQueue.global(qos: .utility).async { [weak self] in
            while true {
                sleep(60)
                guard let self = self else { return }
                let cutoff = Date(timeIntervalSinceNow: -300)
                self.sessionsLock.lock()
                self.sessions = self.sessions.filter { $0.value.lastAccess > cutoff }
                self.sessionsLock.unlock()
            }
        }

        // 忽略 SIGPIPE，避免远端主动断开连接时进程退出
        signal(SIGPIPE, SIG_IGN)

        let queue = DispatchQueue(label: "meshpilot.rdp.http", attributes: .concurrent)
        while true {
            var clientAddr = sockaddr_in()
            var addrLen = socklen_t(MemoryLayout<sockaddr_in>.size)
            let cfd = withUnsafeMutablePointer(to: &clientAddr) {
                $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                    accept(fd, $0, &addrLen)
                }
            }
            if cfd < 0 { continue }
            var tv = timeval(tv_sec: 15, tv_usec: 0)
            setsockopt(cfd, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
            setsockopt(cfd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
            queue.async { [weak self] in
                self?.handleConnection(cfd)
            }
        }
    }

    private func handleConnection(_ fd: Int32) {
        defer { close(fd) }
        var leftover = Data()
        while true {
            guard let req = readHTTPRequest(fd: fd, leftover: &leftover) else { return }
            if req.method == "GET" && (req.path == "/rdp/stream" || req.path == "/rdp/audio") {
                if !checkAuth(req) {
                    let unauth = jsonResponse(401, ["error": "unauthorized"])
                    _ = writeHTTPResponse(fd: fd, status: unauth.status, contentType: unauth.contentType, body: unauth.body, keepAlive: false)
                    return
                }
                if !CGPreflightScreenCaptureAccess() {
                    let denied = jsonResponse(403, [
                        "error": "permission_denied",
                        "message": "MacBook Air 尚未授予「录屏与系统录音」权限。请在「系统设置 → 隐私与安全性 → 录屏与系统录音」勾选 LinkRDP 后重试。"
                    ])
                    _ = writeHTTPResponse(fd: fd, status: denied.status, contentType: denied.contentType, body: denied.body, keepAlive: false)
                    return
                }
                if req.path == "/rdp/stream" {
                    handleH264Stream(fd: fd, req: req)
                } else {
                    handleAudioStream(fd: fd)
                }
                return
            }
            let keepAlive = (req.headers["connection"]?.lowercased() != "close")
            let resp = routeRequest(req)
            if !writeHTTPResponse(fd: fd, status: resp.status, contentType: resp.contentType, body: resp.body, keepAlive: keepAlive) {
                return
            }
            if !keepAlive { return }
        }
    }

    private func handleH264Stream(fd: Int32, req: HTTPRequest) {
        let displayIdx = max(0, min(16, Int(req.query["display"] ?? "0") ?? 0))
        let maxW = max(320, min(2560, Int(req.query["maxW"] ?? "1280") ?? 1280))
        let fps = max(10, min(60, Int(req.query["fps"] ?? "30") ?? 30))
        let bitrate = max(250, min(6000, Int(req.query["bitrate"] ?? "1400") ?? 1400))

        guard let display = resolveSCDisplay(displayIdx: displayIdx) else {
            let err = jsonResponse(503, ["error": "no_display", "message": "未检测到可用显示器"])
            _ = writeHTTPResponse(fd: fd, status: err.status, contentType: err.contentType, body: err.body, keepAlive: false)
            return
        }

        // Retina 2x 显示器下可按原生像素上限缩放，兼顾清晰度与低带宽；强制偶尺寸符合 H.264 规范
        let nativeMaxW = max(display.width, display.width * 2)
        let dstW = max(320, min(maxW, nativeMaxW) & ~1)
        let aspect = Double(max(1, display.height)) / Double(max(1, display.width))
        let dstH = max(180, Int((Double(dstW) * aspect).rounded()) & ~1)

        let session = MacH264StreamSession(fd: fd, dstW: dstW, dstH: dstH, fps: fps, bitrateKbps: bitrate)
        session.run(display: display)
    }

    private func handleAudioStream(fd: Int32) {
        guard let display = resolveSCDisplay(displayIdx: 0) else {
            let err = jsonResponse(503, ["error": "no_display", "message": "未检测到可用音频采集会话"])
            _ = writeHTTPResponse(fd: fd, status: err.status, contentType: err.contentType, body: err.body, keepAlive: false)
            return
        }
        let session = MacAudioStreamSession(fd: fd)
        session.run(display: display)
    }

    private struct HTTPRequest {
        let method: String
        let path: String
        let query: [String: String]
        let headers: [String: String]
        let body: Data
    }

    private struct HTTPResponse {
        let status: Int
        let contentType: String
        let body: Data
    }

    private func readHTTPRequest(fd: Int32, leftover: inout Data) -> HTTPRequest? {
        let sep = Data("\r\n\r\n".utf8)
        var buf = [UInt8](repeating: 0, count: 8192)
        while leftover.range(of: sep) == nil {
            let n = recv(fd, &buf, buf.count, 0)
            if n <= 0 { return nil }
            leftover.append(buf, count: n)
            if leftover.count > 1_048_576 { return nil }
        }
        guard let hdrEnd = leftover.range(of: sep) else { return nil }
        let hdrData = leftover.subdata(in: 0..<hdrEnd.lowerBound)
        leftover.removeSubrange(0..<hdrEnd.upperBound)

        guard let hdrStr = String(data: hdrData, encoding: .utf8) else { return nil }
        let lines = hdrStr.components(separatedBy: "\r\n")
        guard let firstLine = lines.first else { return nil }
        let parts = firstLine.split(separator: " ", maxSplits: 2)
        guard parts.count >= 2 else { return nil }
        let method = String(parts[0])
        let rawTarget = String(parts[1])

        var path = rawTarget
        var query: [String: String] = [:]
        if let qIdx = rawTarget.firstIndex(of: "?") {
            path = String(rawTarget[..<qIdx])
            let qs = String(rawTarget[rawTarget.index(after: qIdx)...])
            for pair in qs.split(separator: "&") {
                let kv = pair.split(separator: "=", maxSplits: 1)
                if kv.count == 2 {
                    let k = String(kv[0]).removingPercentEncoding ?? String(kv[0])
                    let v = String(kv[1]).removingPercentEncoding ?? String(kv[1])
                    query[k] = v
                }
            }
        }

        var headers: [String: String] = [:]
        for line in lines.dropFirst() {
            if let colon = line.firstIndex(of: ":") {
                let k = line[..<colon].trimmingCharacters(in: .whitespaces).lowercased()
                let v = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
                headers[k] = v
            }
        }

        let isChunked = (headers["transfer-encoding"]?.lowercased().contains("chunked") == true)
        var body = Data()
        let maxBody = 128 * 1024 * 1024
        if isChunked {
            let crlf = Data("\r\n".utf8)
            while true {
                while leftover.range(of: crlf) == nil {
                    let n = recv(fd, &buf, buf.count, 0)
                    if n <= 0 { return nil }
                    leftover.append(buf, count: n)
                }
                guard let lineEnd = leftover.range(of: crlf) else { return nil }
                let sizeStr = (String(data: leftover.subdata(in: 0..<lineEnd.lowerBound), encoding: .utf8) ?? "").split(separator: ";").first.map(String.init) ?? "0"
                leftover.removeSubrange(0..<lineEnd.upperBound)
                let chunkSize = Int(sizeStr.trimmingCharacters(in: .whitespaces), radix: 16) ?? 0
                if chunkSize == 0 {
                    // 消费末尾 CRLF
                    while leftover.count < 2 {
                        let n = recv(fd, &buf, buf.count, 0)
                        if n <= 0 { break }
                        leftover.append(buf, count: n)
                    }
                    if leftover.count >= 2 { leftover.removeSubrange(0..<2) }
                    break
                }
                if body.count + chunkSize > maxBody { return nil }
                while leftover.count < chunkSize + 2 {
                    let n = recv(fd, &buf, buf.count, 0)
                    if n <= 0 { return nil }
                    leftover.append(buf, count: n)
                }
                body.append(leftover.subdata(in: 0..<chunkSize))
                leftover.removeSubrange(0..<(chunkSize + 2))
            }
        } else {
            let contentLen = Int(headers["content-length"] ?? "0") ?? 0
            if contentLen > maxBody { return nil }
            while leftover.count < contentLen {
                let n = recv(fd, &buf, buf.count, 0)
                if n <= 0 { return nil }
                leftover.append(buf, count: n)
            }
            if contentLen > 0 {
                body = leftover.subdata(in: 0..<contentLen)
                leftover.removeSubrange(0..<contentLen)
            }
        }

        return HTTPRequest(method: method, path: path, query: query, headers: headers, body: body)
    }

    private func writeHTTPResponse(fd: Int32, status: Int, contentType: String, body: Data, keepAlive: Bool) -> Bool {
        let statusText: String = {
            switch status {
            case 200: return "OK"
            case 204: return "No Content"
            case 400: return "Bad Request"
            case 401: return "Unauthorized"
            case 403: return "Forbidden"
            case 404: return "Not Found"
            default: return "Internal Server Error"
            }
        }()
        var header = "HTTP/1.1 \(status) \(statusText)\r\n"
        if status != 204 {
            header += "Content-Type: \(contentType)\r\n"
        }
        header += "Content-Length: \(body.count)\r\n"
        header += "Connection: \(keepAlive ? "keep-alive" : "close")\r\n\r\n"

        var out = Data(header.utf8)
        if !body.isEmpty { out.append(body) }
        return out.withUnsafeBytes { raw in
            guard let ptr = raw.baseAddress else { return true }
            var sent = 0
            while sent < out.count {
                let n = send(fd, ptr.advanced(by: sent), out.count - sent, 0)
                if n <= 0 { return false }
                sent += n
            }
            return true
        }
    }

    private func jsonResponse(_ status: Int, _ obj: Any) -> HTTPResponse {
        let data = (try? JSONSerialization.data(withJSONObject: obj, options: [])) ?? Data("{}".utf8)
        return HTTPResponse(status: status, contentType: "application/json; charset=utf-8", body: data)
    }

    private func checkAuth(_ req: HTTPRequest) -> Bool {
        guard let auth = req.headers["authorization"], auth.lowercased().hasPrefix("bearer ") else {
            return false
        }
        let provided = String(auth.dropFirst(7)).trimmingCharacters(in: .whitespaces)
        return constantTimeEqual(provided, authToken)
    }

    private func constantTimeEqual(_ a: String, _ b: String) -> Bool {
        let ba = Array(a.utf8)
        let bb = Array(b.utf8)
        if ba.count != bb.count { return false }
        var diff: UInt8 = 0
        for i in 0..<ba.count { diff |= ba[i] ^ bb[i] }
        return diff == 0
    }

    private func routeRequest(_ req: HTTPRequest) -> HTTPResponse {
        if req.path == "/_health" {
            return jsonResponse(200, ["ok": true, "os": "macos"])
        }
        if !checkAuth(req) {
            return jsonResponse(401, ["error": "unauthorized"])
        }
        if req.path == "/rdp/info" && req.method == "GET" {
            return handleInfo()
        }
        if req.path == "/rdp/frame" && req.method == "GET" {
            return handleFrame(req)
        }
        if req.path == "/rdp/input" && req.method == "POST" {
            return handleInput(req)
        }
        if req.path == "/rdp/clipboard" {
            return handleClipboard(req)
        }
        if req.path == "/rdp/privacy" && req.method == "POST" {
            return handlePrivacy(req)
        }
        if req.path == "/rdp/audio" && req.method == "GET" {
            return jsonResponse(501, [
                "error": "audio_not_supported",
                "message": "macOS 系统音频回传需安装虚拟声卡（如 BlackHole）；Windows 端支持原生零配置系统音频回传。"
            ])
        }
        if req.path == "/rdp/files/list" && req.method == "GET" {
            return handleFilesList(req)
        }
        if req.path == "/rdp/files/download" && req.method == "GET" {
            return handleFilesDownload(req)
        }
        if req.path == "/rdp/files/upload" && req.method == "POST" {
            return handleFilesUpload(req)
        }
        if req.path == "/rdp/p2p/offer" && req.method == "POST" {
            return handleP2POfferProxy(req)
        }
        if req.path == "/rdp/request-permissions" && req.method == "POST" {
            return handleRequestPermissions(req)
        }
        return jsonResponse(404, ["error": "not_found"])
    }

    // 触发 macOS 官方隐私权限注册接口，使 LinkRDP 自动出现在「系统设置」列表中，方便用户直接拨动开关
    private func handleRequestPermissions(_ req: HTTPRequest) -> HTTPResponse {
        let target = (req.query["target"] ?? "all").lowercased()
        let result = triggerSystemPermissionPrompts(target: target)
        return jsonResponse(200, [
            "ok": true,
            "screenRecording": result.screen,
            "accessibility": result.accessibility,
            "scResult": result.scNote
        ])
    }

    private func listActiveDisplays() -> [CGDirectDisplayID] {
        var count: UInt32 = 0
        CGGetActiveDisplayList(0, nil, &count)
        if count == 0 { return [] }
        var ids = [CGDirectDisplayID](repeating: 0, count: Int(count))
        CGGetActiveDisplayList(count, &ids, &count)
        let mainId = CGMainDisplayID()
        return ids.sorted { a, b in
            if a == mainId { return true }
            if b == mainId { return false }
            return CGDisplayBounds(a).origin.x < CGDisplayBounds(b).origin.x
        }
    }

    private func handleInfo() -> HTTPResponse {
        let hasScreen = CGPreflightScreenCaptureAccess()
        let hasAx = AXIsProcessTrusted()
        var hintParts: [String] = []
        if !hasScreen {
            hintParts.append("尚未授予「屏幕录制」权限（无法采集 Mac 画面）")
        }
        if !hasAx {
            hintParts.append("尚未授予「辅助功能」权限（无法远程点击/输入）")
        }
        let hint = hintParts.isEmpty ? "" : (hintParts.joined(separator: "；") + "。请在 Mac 上打开「系统设置 → 隐私与安全性」勾选 LinkRDP 并重新连接。")

        let mainId = CGMainDisplayID()
        let ids = listActiveDisplays()
        var displays: [[String: Any]] = []
        for (idx, did) in ids.enumerated() {
            let b = CGDisplayBounds(did)
            let w = Int(b.width)
            let h = Int(b.height)
            let isPrimary = (did == mainId)
            displays.append([
                "id": idx,
                "name": isPrimary ? "主显示器 (\(w)×\(h))" : "显示器 \(idx + 1) (\(w)×\(h))",
                "width": w,
                "height": h,
                "x": Int(b.origin.x),
                "y": Int(b.origin.y),
                "primary": isPrimary
            ])
        }

        return jsonResponse(200, [
            "ok": true,
            "os": "macos",
            "hostname": Host.current().localizedName ?? "Mac",
            "displays": displays,
            "capabilities": [
                "h264": true,
                "encoder": "videotoolbox",
                "audio": true,
                "privacy": true,
                "files": true
            ],
            "privacyActive": privacyActive,
            "permissions": [
                "screenRecording": hasScreen,
                "accessibility": hasAx,
                "hint": hint
            ]
        ])
    }

    private func getSession(_ sid: String) -> RdpSessionState {
        sessionsLock.lock()
        defer { sessionsLock.unlock() }
        if let existing = sessions[sid] {
            existing.lastAccess = Date()
            return existing
        }
        let s = RdpSessionState()
        sessions[sid] = s
        return s
    }

    private func handleFrame(_ req: HTTPRequest) -> HTTPResponse {
        if !CGPreflightScreenCaptureAccess() {
            return jsonResponse(403, [
                "error": "permission_denied",
                "message": "MacBook Air 尚未授予「屏幕录制」权限。请在 Mac 上打开「系统设置 → 隐私与安全性 → 屏幕录制」勾选 LinkRDP 后重试。"
            ])
        }

        let displayIdx = max(0, min(16, Int(req.query["display"] ?? "0") ?? 0))
        let maxW = max(320, min(2560, Int(req.query["maxW"] ?? "1280") ?? 1280))
        let quality = max(20, min(95, Int(req.query["q"] ?? "62") ?? 62))
        let forceKeyframe = (req.query["keyframe"] == "1" || req.query["keyframe"] == "true")
        let waitMs = max(0, min(5000, Int(req.query["waitMs"] ?? "1200") ?? 1200))
        let sid = (req.query["sid"]?.isEmpty == false) ? req.query["sid"]! : "default"

        let session = getSession(sid)
        let deadline = Date(timeIntervalSinceNow: Double(waitMs) / 1000.0)

        while true {
            do {
                if let packet = try captureAndDiff(session: session, displayIdx: displayIdx, maxW: maxW, quality: quality, forceKeyframe: forceKeyframe) {
                    return HTTPResponse(status: 200, contentType: "application/octet-stream", body: packet)
                }
            } catch {
                return jsonResponse(500, ["error": "capture_failed", "message": error.localizedDescription])
            }

            let remainMs = Int(deadline.timeIntervalSinceNow * 1000.0)
            if remainMs <= 0 {
                return HTTPResponse(status: 204, contentType: "application/octet-stream", body: Data())
            }
            if inputWake.wait(ms: min(remainMs, 24)) {
                usleep(12_000)
            }
        }
    }

    private func captureDisplayImage(displayIdx: Int, maxW: Int) throws -> (CGImage, Int, Int) {
        let sema = DispatchSemaphore(value: 0)
        var captured: CGImage?
        var capError: Error?
        var outW = 0
        var outH = 0

        Task {
            do {
                let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
                let mainId = CGMainDisplayID()
                let displays = content.displays.sorted { a, b in
                    if a.displayID == mainId { return true }
                    if b.displayID == mainId { return false }
                    return a.frame.origin.x < b.frame.origin.x
                }
                guard !displays.isEmpty else {
                    throw NSError(domain: "MeshPilotRdp", code: 1, userInfo: [NSLocalizedDescriptionKey: "未检测到可用显示器"])
                }
                let target = displays[min(displayIdx, displays.count - 1)]
                let srcW = max(1, target.width)
                let srcH = max(1, target.height)
                var dstW = min(srcW, maxW)
                var dstH = max(2, Int(round(Double(srcH) * (Double(dstW) / Double(srcW)))))
                dstW = max(320, dstW & ~1)
                dstH = max(180, dstH & ~1)

                let filter = SCContentFilter(display: target, excludingWindows: [])
                let cfg = SCStreamConfiguration()
                cfg.width = dstW
                cfg.height = dstH
                cfg.showsCursor = true
                cfg.scalesToFit = true

                let img = try await SCScreenshotManager.captureImage(contentFilter: filter, configuration: cfg)
                captured = img
                outW = img.width
                outH = img.height
            } catch {
                capError = error
            }
            sema.signal()
        }

        _ = sema.wait(timeout: .now() + 5.0)
        if let err = capError { throw err }
        guard let img = captured else {
            throw NSError(domain: "MeshPilotRdp", code: 2, userInfo: [NSLocalizedDescriptionKey: "采集画面超时"])
        }
        return (img, outW, outH)
    }

    private func captureAndDiff(session: RdpSessionState, displayIdx: Int, maxW: Int, quality: Int, forceKeyframe: Bool) throws -> Data? {
        captureLock.lock()
        defer { captureLock.unlock() }

        let (img, w, h) = try captureDisplayImage(displayIdx: displayIdx, maxW: maxW)
        let hashes = computeTileHashes(img: img, width: w, height: h)

        var needKeyframe = forceKeyframe || !session.initialized || session.displayIdx != displayIdx || session.width != w || session.height != h
        var dirtyGrid = [[Bool]](repeating: [Bool](repeating: false, count: TILE_COLS), count: TILE_ROWS)
        var dirtyCount = 0

        if !needKeyframe {
            for r in 0..<TILE_ROWS {
                for c in 0..<TILE_COLS {
                    let idx = r * TILE_COLS + c
                    if hashes[idx] != session.tileHashes[idx] {
                        dirtyGrid[r][c] = true
                        dirtyCount += 1
                    }
                }
            }
            if dirtyCount == 0 { return nil }
            if dirtyCount > TOTAL_TILES / 2 { needKeyframe = true }
        }

        session.tileHashes = hashes
        session.displayIdx = displayIdx
        session.width = w
        session.height = h
        session.initialized = true
        session.seq &+= 1
        let seq = session.seq

        var tiles: [(UInt16, UInt16, UInt16, UInt16, Data)] = []
        let qFloat = Double(quality) / 100.0

        if needKeyframe {
            guard let jpg = encodeJpeg(img: img, quality: qFloat) else {
                throw NSError(domain: "MeshPilotRdp", code: 3, userInfo: [NSLocalizedDescriptionKey: "JPEG 编码失败"])
            }
            tiles.append((0, 0, UInt16(w), UInt16(h), jpg))
            return buildBinaryPacket(frameType: 1, seq: seq, width: UInt16(w), height: UInt16(h), tiles: tiles)
        } else {
            for r in 0..<TILE_ROWS {
                let y0 = r * h / TILE_ROWS
                let y1 = (r + 1) * h / TILE_ROWS
                let th = y1 - y0
                var c = 0
                while c < TILE_COLS {
                    if !dirtyGrid[r][c] { c += 1; continue }
                    let startC = c
                    while c < TILE_COLS && dirtyGrid[r][c] { c += 1 }
                    let x0 = startC * w / TILE_COLS
                    let x1 = c * w / TILE_COLS
                    let tw = x1 - x0
                    if tw <= 0 || th <= 0 { continue }
                    if let crop = img.cropping(to: CGRect(x: x0, y: y0, width: tw, height: th)),
                       let jpg = encodeJpeg(img: crop, quality: qFloat) {
                        tiles.append((UInt16(x0), UInt16(y0), UInt16(tw), UInt16(th), jpg))
                    }
                }
            }
            return buildBinaryPacket(frameType: 2, seq: seq, width: UInt16(w), height: UInt16(h), tiles: tiles)
        }
    }

    private func computeTileHashes(img: CGImage, width: Int, height: Int) -> [UInt64] {
        var hashes = [UInt64](repeating: 0, count: TOTAL_TILES)
        let bytesPerRow = width * 4
        var pixels = [UInt8](repeating: 0, count: bytesPerRow * height)
        let cs = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: &pixels,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: cs,
            bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue
        ) else { return hashes }

        ctx.draw(img, in: CGRect(x: 0, y: 0, width: width, height: height))

        for r in 0..<TILE_ROWS {
            let y0 = r * height / TILE_ROWS
            let y1 = (r + 1) * height / TILE_ROWS
            for c in 0..<TILE_COLS {
                let x0 = c * width / TILE_COLS
                let x1 = (c + 1) * width / TILE_COLS
                var hVal: UInt64 = 14695981039346656037
                var y = y0
                while y < y1 {
                    let rowBase = y * bytesPerRow
                    var x = x0
                    while x < x1 {
                        let p = rowBase + (x << 2)
                        let rgb = UInt64(pixels[p] & 0xF8) | (UInt64(pixels[p + 1] & 0xF8) << 8) | (UInt64(pixels[p + 2] & 0xF8) << 16)
                        hVal ^= rgb
                        hVal = hVal &* 1099511628211
                        x += 2
                    }
                    y += 2
                }
                hashes[r * TILE_COLS + c] = hVal
            }
        }
        return hashes
    }

    private func encodeJpeg(img: CGImage, quality: Double) -> Data? {
        let out = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil) else {
            return nil
        }
        let opts: [CFString: Any] = [kCGImageDestinationLossyCompressionQuality: quality]
        CGImageDestinationAddImage(dest, img, opts as CFDictionary)
        guard CGImageDestinationFinalize(dest) else { return nil }
        return out as Data
    }

    private func buildBinaryPacket(frameType: UInt8, seq: UInt32, width: UInt16, height: UInt16, tiles: [(UInt16, UInt16, UInt16, UInt16, Data)]) -> Data {
        var total = 16
        for t in tiles { total += 12 + t.4.count }
        var data = Data(capacity: total)
        data.append(0x4D) // 'M'
        data.append(0x50) // 'P'
        data.append(frameType)
        data.append(1) // JPEG
        appendBE32(&data, seq)
        appendBE16(&data, width)
        appendBE16(&data, height)
        appendBE16(&data, UInt16(tiles.count))
        appendBE16(&data, 0)
        for t in tiles {
            appendBE16(&data, t.0)
            appendBE16(&data, t.1)
            appendBE16(&data, t.2)
            appendBE16(&data, t.3)
            appendBE32(&data, UInt32(t.4.count))
            data.append(t.4)
        }
        return data
    }

    private func appendBE16(_ data: inout Data, _ v: UInt16) {
        var be = v.bigEndian
        withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
    }

    private func appendBE32(_ data: inout Data, _ v: UInt32) {
        var be = v.bigEndian
        withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
    }

    private func handleInput(_ req: HTTPRequest) -> HTTPResponse {
        if !AXIsProcessTrusted() {
            return jsonResponse(403, [
                "error": "permission_denied",
                "message": "MacBook Air 尚未授予「辅助功能」权限，无法响应远程键鼠。请在「系统设置 → 隐私与安全性 → 辅助功能」勾选 LinkRDP。"
            ])
        }
        guard let obj = (try? JSONSerialization.jsonObject(with: req.body)) as? [String: Any],
              let type = obj["type"] as? String else {
            return jsonResponse(400, ["error": "invalid_json"])
        }
        switch type {
        case "mouse":
            injectMouse(obj)
        case "key":
            injectKey(obj)
        case "text":
            injectUnicodeText((obj["text"] as? String) ?? "")
        case "combo":
            injectCombo(obj)
        case "system":
            let act = ((obj["action"] as? String) ?? "").lowercased()
            if act == "lock" {
                injectCombo(["keys": ["cmd", "ctrl", "q"]])
            } else if act == "desktop" {
                injectCombo(["keys": ["cmd", "f3"]])
            } else if act == "taskmgr" {
                injectCombo(["keys": ["cmd", "alt", "esc"]])
            }
        default:
            return jsonResponse(400, ["error": "unknown_input_type"])
        }
        inputWake.signal()
        return jsonResponse(200, ["ok": true])
    }

    private func handleP2POfferProxy(_ req: HTTPRequest) -> HTTPResponse {
        guard let url = URL(string: "http://127.0.0.1:18093/p2p/offer") else {
            return jsonResponse(500, ["error": "bad_url"])
        }
        var urlReq = URLRequest(url: url, timeoutInterval: 8)
        urlReq.httpMethod = "POST"
        urlReq.httpBody = req.body
        urlReq.setValue("application/json", forHTTPHeaderField: "Content-Type")
        urlReq.setValue("Bearer \(authToken)", forHTTPHeaderField: "Authorization")

        let sema = DispatchSemaphore(value: 0)
        var outStatus = 502
        var outData = Data("{\"error\":\"p2p_unreachable\"}".utf8)
        URLSession.shared.dataTask(with: urlReq) { data, resp, _ in
            if let http = resp as? HTTPURLResponse { outStatus = http.statusCode }
            if let d = data, !d.isEmpty { outData = d }
            sema.signal()
        }.resume()
        _ = sema.wait(timeout: .now() + 8.5)
        return HTTPResponse(status: outStatus, contentType: "application/json; charset=utf-8", body: outData)
    }

    private func handleClipboard(_ req: HTTPRequest) -> HTTPResponse {
        if req.method == "GET" {
            let text = NSPasteboard.general.string(forType: .string) ?? ""
            return jsonResponse(200, ["ok": true, "text": text])
        }
        if req.method == "POST" {
            guard let obj = (try? JSONSerialization.jsonObject(with: req.body)) as? [String: Any] else {
                return jsonResponse(400, ["error": "invalid_json"])
            }
            let text = (obj["text"] as? String) ?? ""
            NSPasteboard.general.clearContents()
            if !text.isEmpty {
                NSPasteboard.general.setString(text, forType: .string)
            }
            return jsonResponse(200, ["ok": true])
        }
        return jsonResponse(405, ["error": "method_not_allowed"])
    }

    private func handlePrivacy(_ req: HTTPRequest) -> HTTPResponse {
        guard let obj = (try? JSONSerialization.jsonObject(with: req.body)) as? [String: Any] else {
            return jsonResponse(400, ["error": "invalid_json"])
        }
        let enabled = (obj["enabled"] as? Bool) ?? false
        DispatchQueue.main.sync {
            for w in self.privacyWindows { w.orderOut(nil) }
            self.privacyWindows.removeAll()
            if enabled {
                for scr in NSScreen.screens {
                    let w = NSWindow(contentRect: scr.frame, styleMask: [.borderless], backing: .buffered, defer: false)
                    w.backgroundColor = .black
                    w.isOpaque = true
                    w.level = .screenSaver
                    w.ignoresMouseEvents = true
                    w.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]
                    // sharingType = .none 使物理屏纯黑但 ScreenCaptureKit 采集完全穿透！
                    w.sharingType = .none
                    w.orderFrontRegardless()
                    self.privacyWindows.append(w)
                }
                self.privacyActive = !self.privacyWindows.isEmpty
            } else {
                self.privacyActive = false
            }
        }
        return jsonResponse(200, ["ok": true, "privacyActive": privacyActive])
    }

    private func isBlockedCloudPath(_ path: String) -> Bool {
        let norm = path.lowercased()
        return norm.contains("library/cloudstorage") ||
               norm.contains("library/mobile documents") ||
               norm.contains("onedrive") ||
               norm.contains("icloud")
    }

    private func handleFilesList(_ req: HTTPRequest) -> HTTPResponse {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        var target = (req.query["path"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if target.isEmpty { target = home }
        if isBlockedCloudPath(target) {
            return jsonResponse(403, ["error": "已禁止访问 OneDrive / iCloud 云盘按需占位目录"])
        }
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: target, isDirectory: &isDir), isDir.boolValue else {
            return jsonResponse(404, ["error": "目录不存在: \(target)"])
        }
        let url = URL(fileURLWithPath: target).standardizedFileURL
        let parent = url.path == "/" ? "" : url.deletingLastPathComponent().path
        guard let names = try? FileManager.default.contentsOfDirectory(atPath: url.path) else {
            return jsonResponse(500, ["error": "无法读取目录内容"])
        }
        var dirs: [[String: Any]] = []
        var files: [[String: Any]] = []
        for name in names.sorted(by: { $0.localizedCaseInsensitiveCompare($1) == .orderedAscending }) {
            if name.hasPrefix(".") { continue }
            let full = url.appendingPathComponent(name).path
            if isBlockedCloudPath(full) { continue }
            guard let attrs = try? FileManager.default.attributesOfItem(atPath: full) else { continue }
            let ftype = attrs[.type] as? FileAttributeType
            let mtime = Int(((attrs[.modificationDate] as? Date)?.timeIntervalSince1970) ?? 0)
            if ftype == .typeDirectory {
                dirs.append(["name": name, "path": full, "isDir": true, "size": 0, "mtime": mtime])
            } else if ftype == .typeRegular {
                let sz = (attrs[.size] as? NSNumber)?.int64Value ?? 0
                files.append(["name": name, "path": full, "isDir": false, "size": sz, "mtime": mtime])
            }
        }
        return jsonResponse(200, ["ok": true, "path": url.path, "parent": parent, "entries": dirs + files])
    }

    private func handleFilesDownload(_ req: HTTPRequest) -> HTTPResponse {
        let path = (req.query["path"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if path.isEmpty || isBlockedCloudPath(path) {
            return jsonResponse(403, ["error": "路径非法或禁止访问云盘目录"])
        }
        guard let attrs = try? FileManager.default.attributesOfItem(atPath: path),
              (attrs[.type] as? FileAttributeType) == .typeRegular else {
            return jsonResponse(404, ["error": "文件不存在"])
        }
        let sz = (attrs[.size] as? NSNumber)?.int64Value ?? 0
        if sz > 128 * 1024 * 1024 {
            return jsonResponse(413, ["error": "单文件超过 128MB 传输上限"])
        }
        guard let data = FileManager.default.contents(atPath: path) else {
            return jsonResponse(500, ["error": "读取文件失败"])
        }
        return HTTPResponse(status: 200, contentType: "application/octet-stream", body: data)
    }

    private func handleFilesUpload(_ req: HTTPRequest) -> HTTPResponse {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        var dir = (req.query["dir"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if dir.isEmpty { dir = "\(home)/Downloads" }
        if isBlockedCloudPath(dir) {
            return jsonResponse(403, ["error": "禁止写入 OneDrive / iCloud 云盘目录"])
        }
        let rawName = (req.query["name"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let safeName = URL(fileURLWithPath: rawName).lastPathComponent
        if safeName.isEmpty || safeName == "." || safeName == ".." || safeName == "/" {
            return jsonResponse(400, ["error": "文件名无效"])
        }
        do {
            try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
            let dst = URL(fileURLWithPath: dir).appendingPathComponent(safeName).path
            try req.body.write(to: URL(fileURLWithPath: dst))
            return jsonResponse(200, ["ok": true, "path": dst, "size": req.body.count])
        } catch {
            return jsonResponse(500, ["error": "保存文件失败: \(error.localizedDescription)"])
        }
    }

    private func mapNormalizedPoint(displayIdx: Int, nx: Double, ny: Double) -> CGPoint {
        let ids = listActiveDisplays()
        guard !ids.isEmpty else { return .zero }
        let did = ids[min(max(0, displayIdx), ids.count - 1)]
        let b = CGDisplayBounds(did)
        let cx = max(0.0, min(1.0, nx))
        let cy = max(0.0, min(1.0, ny))
        return CGPoint(x: b.origin.x + cx * max(1.0, b.width - 1.0), y: b.origin.y + cy * max(1.0, b.height - 1.0))
    }

    private func injectMouse(_ obj: [String: Any]) {
        inputLock.lock()
        defer { inputLock.unlock() }

        let action = (obj["action"] as? String) ?? "move"
        if action == "release_all" {
            let pt = lastMousePos ?? (CGEvent(source: nil)?.location ?? .zero)
            if (mouseButtonsMask & 1) != 0 {
                CGEvent(mouseEventSource: eventSource, mouseType: .leftMouseUp, mouseCursorPosition: pt, mouseButton: .left)?.post(tap: .cghidEventTap)
            }
            if (mouseButtonsMask & 2) != 0 {
                CGEvent(mouseEventSource: eventSource, mouseType: .rightMouseUp, mouseCursorPosition: pt, mouseButton: .right)?.post(tap: .cghidEventTap)
            }
            if (mouseButtonsMask & 4) != 0 {
                CGEvent(mouseEventSource: eventSource, mouseType: .otherMouseUp, mouseCursorPosition: pt, mouseButton: .center)?.post(tap: .cghidEventTap)
            }
            mouseButtonsMask = 0
            if !heldKeyFlags.isEmpty {
                heldKeyFlags = CGEventFlags()
                for vk: CGKeyCode in [55, 56, 58, 59] {
                    if let ev = CGEvent(keyboardEventSource: eventSource, virtualKey: vk, keyDown: false) {
                        ev.type = .flagsChanged
                        ev.flags = CGEventFlags()
                        ev.post(tap: .cghidEventTap)
                    }
                }
            }
            return
        }

        let displayIdx = (obj["display"] as? Int) ?? 0
        let button = (obj["button"] as? String) ?? "left"
        let nx = (obj["x"] as? Double) ?? 0.5
        let ny = (obj["y"] as? Double) ?? 0.5
        let pt = mapNormalizedPoint(displayIdx: displayIdx, nx: nx, ny: ny)

        let prevPt = lastMousePos ?? pt
        let dx = Int64(round(pt.x - prevPt.x))
        let dy = Int64(round(pt.y - prevPt.y))
        lastMousePos = pt

        // 结合显式修饰键（Shift+点击 / Cmd+拖动 等）与常驻修饰键状态
        var evFlags = heldKeyFlags
        if let ctrl = obj["ctrl"] as? Bool { if ctrl { evFlags.insert(.maskControl) } else { evFlags.remove(.maskControl) } }
        if let alt = obj["alt"] as? Bool { if alt { evFlags.insert(.maskAlternate) } else { evFlags.remove(.maskAlternate) } }
        if let shift = obj["shift"] as? Bool { if shift { evFlags.insert(.maskShift) } else { evFlags.remove(.maskShift) } }
        if let meta = obj["meta"] as? Bool { if meta { evFlags.insert(.maskCommand) } else { evFlags.remove(.maskCommand) } }

        let btnBit: Int = (button == "right") ? 2 : ((button == "middle") ? 4 : 1)
        let cgBtn: CGMouseButton = (button == "right") ? .right : ((button == "middle") ? .center : .left)
        let downType: CGEventType = (button == "right") ? .rightMouseDown : ((button == "middle") ? .otherMouseDown : .leftMouseDown)
        let upType: CGEventType = (button == "right") ? .rightMouseUp : ((button == "middle") ? .otherMouseUp : .leftMouseUp)

        switch action {
        case "move":
            // 若前端随包上报真实 buttons 掩码，则与本地按键状态对齐，防止异常丢包导致卡住或断拖
            if let mask = obj["buttons"] as? Int {
                mouseButtonsMask = mask & 7
            }
            let moveType: CGEventType
            let moveBtn: CGMouseButton
            if (mouseButtonsMask & 1) != 0 {
                moveType = .leftMouseDragged
                moveBtn = .left
            } else if (mouseButtonsMask & 2) != 0 {
                moveType = .rightMouseDragged
                moveBtn = .right
            } else if (mouseButtonsMask & 4) != 0 {
                moveType = .otherMouseDragged
                moveBtn = .center
            } else {
                moveType = .mouseMoved
                moveBtn = .left
            }
            if let ev = CGEvent(mouseEventSource: eventSource, mouseType: moveType, mouseCursorPosition: pt, mouseButton: moveBtn) {
                ev.flags = evFlags
                ev.setIntegerValueField(.mouseEventDeltaX, value: dx)
                ev.setIntegerValueField(.mouseEventDeltaY, value: dy)
                ev.post(tap: .cghidEventTap)
            }
        case "down":
            // 按下前仅在无按键按住且位置跳变时先对齐一次光标，确保命中标题栏/按钮精确像素
            if mouseButtonsMask == 0 && (abs(dx) > 1 || abs(dy) > 1) {
                if let mv = CGEvent(mouseEventSource: eventSource, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left) {
                    mv.flags = evFlags
                    mv.post(tap: .cghidEventTap)
                }
            }
            mouseButtonsMask |= btnBit
            let now = Date().timeIntervalSince1970
            if now - lastClickTime < 0.48 && button == lastClickBtn && hypot(pt.x - lastClickPos.x, pt.y - lastClickPos.y) <= 6.0 {
                lastClickCount = min(3, lastClickCount + 1)
            } else {
                lastClickCount = 1
            }
            lastClickTime = now
            lastClickPos = pt
            lastClickBtn = button

            if let ev = CGEvent(mouseEventSource: eventSource, mouseType: downType, mouseCursorPosition: pt, mouseButton: cgBtn) {
                ev.flags = evFlags
                ev.setIntegerValueField(.mouseEventClickState, value: lastClickCount)
                ev.post(tap: .cghidEventTap)
            }
        case "up":
            mouseButtonsMask &= ~btnBit
            if let ev = CGEvent(mouseEventSource: eventSource, mouseType: upType, mouseCursorPosition: pt, mouseButton: cgBtn) {
                ev.flags = evFlags
                ev.setIntegerValueField(.mouseEventClickState, value: max(1, lastClickCount))
                ev.post(tap: .cghidEventTap)
            }
        case "click":
            if mouseButtonsMask == 0 {
                if let mv = CGEvent(mouseEventSource: eventSource, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left) {
                    mv.flags = evFlags
                    mv.post(tap: .cghidEventTap)
                }
            }
            for t in [downType, upType] {
                if let ev = CGEvent(mouseEventSource: eventSource, mouseType: t, mouseCursorPosition: pt, mouseButton: cgBtn) {
                    ev.flags = evFlags
                    ev.setIntegerValueField(.mouseEventClickState, value: 1)
                    ev.post(tap: .cghidEventTap)
                }
            }
        case "dblclick":
            if mouseButtonsMask == 0 {
                if let mv = CGEvent(mouseEventSource: eventSource, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left) {
                    mv.flags = evFlags
                    mv.post(tap: .cghidEventTap)
                }
            }
            for clickState: Int64 in [1, 2] {
                if let d = CGEvent(mouseEventSource: eventSource, mouseType: downType, mouseCursorPosition: pt, mouseButton: cgBtn) {
                    d.flags = evFlags
                    d.setIntegerValueField(.mouseEventClickState, value: clickState)
                    d.post(tap: .cghidEventTap)
                }
                if let u = CGEvent(mouseEventSource: eventSource, mouseType: upType, mouseCursorPosition: pt, mouseButton: cgBtn) {
                    u.flags = evFlags
                    u.setIntegerValueField(.mouseEventClickState, value: clickState)
                    u.post(tap: .cghidEventTap)
                }
            }
        case "wheel":
            if mouseButtonsMask == 0 {
                CGEvent(mouseEventSource: eventSource, mouseType: .mouseMoved, mouseCursorPosition: pt, mouseButton: .left)?.post(tap: .cghidEventTap)
            }
            let wdy = (obj["deltaY"] as? Double) ?? 0
            let wdx = (obj["deltaX"] as? Double) ?? 0
            let sy = Int32(max(-160, min(160, Int(round(-wdy * 0.65)))))
            let sx = Int32(max(-160, min(160, Int(round(-wdx * 0.65)))))
            if let ev = CGEvent(scrollWheelEvent2Source: eventSource, units: .pixel, wheelCount: 2, wheel1: sy, wheel2: sx, wheel3: 0) {
                ev.flags = evFlags
                ev.post(tap: .cghidEventTap)
            }
        default:
            break
        }
    }

    private func modifierFlagForCode(_ code: String) -> CGEventFlags? {
        switch code {
        case "ControlLeft", "ControlRight": return .maskControl
        case "ShiftLeft", "ShiftRight": return .maskShift
        case "AltLeft", "AltRight": return .maskAlternate
        case "MetaLeft", "MetaRight": return .maskCommand
        default: return nil
        }
    }

    private func injectKey(_ obj: [String: Any]) {
        inputLock.lock()
        defer { inputLock.unlock() }

        let action = (obj["action"] as? String) ?? "tap"
        let key = (obj["key"] as? String) ?? ""
        let code = (obj["code"] as? String) ?? ""
        let ctrl = (obj["ctrl"] as? Bool) ?? false
        let alt = (obj["alt"] as? Bool) ?? false
        let shift = (obj["shift"] as? Bool) ?? false
        let meta = (obj["meta"] as? Bool) ?? false

        // 独立修饰键必须通过 .flagsChanged 注入，才能触发 Shift+拖动 / Option 菜单 / Cmd+点击
        if let modFlag = modifierFlagForCode(code), let vk = mapMacKeyCode(code: code, key: key) {
            if action == "down" {
                heldKeyFlags.insert(modFlag)
            } else if action == "up" {
                heldKeyFlags.remove(modFlag)
            }
            if let ev = CGEvent(keyboardEventSource: eventSource, virtualKey: vk, keyDown: action != "up") {
                ev.type = .flagsChanged
                ev.flags = heldKeyFlags
                ev.post(tap: .cghidEventTap)
            }
            return
        }

        // 非 ASCII 字符（如中文/全角标点）且无功能修饰键时走 Unicode 注入
        if action == "tap" && !ctrl && !alt && !meta && key.count == 1, let scalar = key.unicodeScalars.first, scalar.value > 127 {
            injectUnicodeText(key)
            return
        }

        guard let vk = mapMacKeyCode(code: code, key: key) else {
            if action == "tap" && !ctrl && !alt && !meta && key.count == 1 {
                injectUnicodeText(key)
            }
            return
        }
        var flags = CGEventFlags()
        if ctrl { flags.insert(.maskControl) }
        if alt { flags.insert(.maskAlternate) }
        if shift { flags.insert(.maskShift) }
        if meta { flags.insert(.maskCommand) }

        if action == "down" || action == "tap" {
            if let ev = CGEvent(keyboardEventSource: eventSource, virtualKey: vk, keyDown: true) {
                ev.flags = flags
                ev.post(tap: .cghidEventTap)
            }
        }
        if action == "up" || action == "tap" {
            if let ev = CGEvent(keyboardEventSource: eventSource, virtualKey: vk, keyDown: false) {
                ev.flags = flags
                ev.post(tap: .cghidEventTap)
            }
        }
    }

    private func injectCombo(_ obj: [String: Any]) {
        guard let keys = obj["keys"] as? [String], !keys.isEmpty else { return }
        var flags = CGEventFlags()
        var mainKey: CGKeyCode?
        for raw in keys {
            let k = raw.lowercased()
            switch k {
            case "cmd", "meta", "win", "super": flags.insert(.maskCommand)
            case "ctrl", "control": flags.insert(.maskControl)
            case "alt", "option": flags.insert(.maskAlternate)
            case "shift": flags.insert(.maskShift)
            default:
                mainKey = mapComboTokenMac(k)
            }
        }
        if let vk = mainKey {
            if let d = CGEvent(keyboardEventSource: nil, virtualKey: vk, keyDown: true) {
                d.flags = flags
                d.post(tap: .cghidEventTap)
            }
            if let u = CGEvent(keyboardEventSource: nil, virtualKey: vk, keyDown: false) {
                u.flags = flags
                u.post(tap: .cghidEventTap)
            }
        } else if flags.contains(.maskCommand) {
            // 单按 Command 打开/切换 Spotlight（或由前端发 cmd+space）
            if let d = CGEvent(keyboardEventSource: nil, virtualKey: 55, keyDown: true) { d.post(tap: .cghidEventTap) }
            if let u = CGEvent(keyboardEventSource: nil, virtualKey: 55, keyDown: false) { u.post(tap: .cghidEventTap) }
        }
    }

    private func injectUnicodeText(_ text: String) {
        if text.isEmpty { return }
        let utf16 = Array(text.utf16)
        var i = 0
        while i < utf16.count {
            if utf16[i] == 10 {
                if let d = CGEvent(keyboardEventSource: nil, virtualKey: 36, keyDown: true) { d.post(tap: .cghidEventTap) }
                if let u = CGEvent(keyboardEventSource: nil, virtualKey: 36, keyDown: false) { u.post(tap: .cghidEventTap) }
                i += 1
                continue
            }
            var end = min(i + 16, utf16.count)
            for j in i..<end {
                if utf16[j] == 10 { end = j; break }
            }
            var chunk = Array(utf16[i..<end])
            if let d = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: true) {
                d.keyboardSetUnicodeString(stringLength: chunk.count, unicodeString: &chunk)
                d.post(tap: .cghidEventTap)
            }
            if let u = CGEvent(keyboardEventSource: nil, virtualKey: 0, keyDown: false) {
                u.keyboardSetUnicodeString(stringLength: chunk.count, unicodeString: &chunk)
                u.post(tap: .cghidEventTap)
            }
            i = end
        }
    }

    private func mapComboTokenMac(_ t: String) -> CGKeyCode? {
        let table: [String: CGKeyCode] = [
            "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
            "b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17,
            "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "9": 25, "7": 26, "8": 28, "0": 29,
            "o": 31, "u": 32, "i": 34, "p": 35, "l": 37, "j": 38, "k": 40, "n": 45, "m": 46,
            "enter": 36, "return": 36, "tab": 48, "space": 49, "backspace": 51, "esc": 53, "escape": 53,
            "delete": 117, "del": 117, "home": 115, "end": 119, "pageup": 116, "pagedown": 121,
            "left": 123, "arrowleft": 123, "right": 124, "arrowright": 124, "down": 125, "arrowdown": 125, "up": 126, "arrowup": 126,
            "f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97, "f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111
        ]
        return table[t]
    }

    private func mapMacKeyCode(code: String, key: String) -> CGKeyCode? {
        if code.hasPrefix("Key"), code.count == 4 {
            return mapComboTokenMac(String(code.last!).lowercased())
        }
        if code.hasPrefix("Digit"), code.count == 6 {
            return mapComboTokenMac(String(code.last!))
        }
        if let mapped = mapComboTokenMac(code.lowercased()) ?? mapComboTokenMac(key.lowercased()) {
            return mapped
        }
        switch code {
        case "Minus": return 27
        case "Equal": return 24
        case "BracketLeft": return 33
        case "BracketRight": return 30
        case "Backslash": return 42
        case "Semicolon": return 41
        case "Quote": return 39
        case "Comma": return 43
        case "Period": return 47
        case "Slash": return 44
        case "Backquote": return 50
        case "IntlBackslash": return 10
        case "CapsLock": return 57
        case "Numpad0": return 82
        case "Numpad1": return 83
        case "Numpad2": return 84
        case "Numpad3": return 85
        case "Numpad4": return 86
        case "Numpad5": return 87
        case "Numpad6": return 88
        case "Numpad7": return 89
        case "Numpad8": return 91
        case "Numpad9": return 92
        case "NumpadDecimal": return 65
        case "NumpadMultiply": return 67
        case "NumpadAdd": return 69
        case "NumpadDivide": return 75
        case "NumpadEnter": return 76
        case "NumpadSubtract": return 78
        case "ControlLeft": return 59
        case "ControlRight": return 62
        case "ShiftLeft": return 56
        case "ShiftRight": return 60
        case "AltLeft": return 58
        case "AltRight": return 61
        case "MetaLeft": return 55
        case "MetaRight": return 54
        default: return nil
        }
    }
}

func loadAuthToken() -> String {
    if let envTok = ProcessInfo.processInfo.environment["MESHPILOT_RDP_TOKEN"]?.trimmingCharacters(in: .whitespacesAndNewlines), !envTok.isEmpty {
        return envTok
    }
    let home = FileManager.default.homeDirectoryForCurrentUser.path
    let candidates = [
        ProcessInfo.processInfo.environment["MESHPILOT_MCP_CONFIG"] ?? "",
        "\(home)/project/misc/remote-agent-hub/config/mcp-proxy.json",
        "\(home)/.config/meshpilot/mcp-proxy.json"
    ]
    for path in candidates where !path.isEmpty {
        guard let data = FileManager.default.contents(atPath: path),
              let json = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              let proxy = json["mcpProxy"] as? [String: Any],
              let opts = proxy["options"] as? [String: Any],
              let tokens = opts["authTokens"] as? [String],
              let first = tokens.first?.trimmingCharacters(in: .whitespacesAndNewlines),
              !first.isEmpty else { continue }
        return first
    }
    return ""
}

// 内置 WebRTC P2P 伴生进程守护器：避免额外维护独立 LaunchAgent
final class P2PSupervisor {
    private let lock = NSLock()
    private var child: Process?
    private var stopped = false
    private let binPath: String
    private let authToken: String
    private let rdpPort: UInt16

    init?(authToken: String, rdpPort: UInt16) {
        let exeURL = URL(fileURLWithPath: CommandLine.arguments[0]).resolvingSymlinksInPath()
        let dir = exeURL.deletingLastPathComponent()
        let candidates = ["link-p2p", "meshpilot-p2p"].map { dir.appendingPathComponent($0).path }
        guard let found = candidates.first(where: { FileManager.default.isExecutableFile(atPath: $0) }) else {
            return nil
        }
        self.binPath = found
        self.authToken = authToken
        self.rdpPort = rdpPort
    }

    func start() {
        DispatchQueue.global(qos: .utility).async { [weak self] in
            self?.loop()
        }
    }

    func stop() {
        lock.lock()
        stopped = true
        let proc = child
        child = nil
        lock.unlock()
        if let proc = proc, proc.isRunning {
            proc.terminate()
        }
    }

    private func loop() {
        while true {
            lock.lock()
            let shouldStop = stopped
            lock.unlock()
            if shouldStop { return }

            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: binPath)
            var env = ProcessInfo.processInfo.environment
            env["MESHPILOT_RDP_TOKEN"] = authToken
            env["MESHPILOT_RDP_BASE"] = "http://127.0.0.1:\(rdpPort)"
            if env["MESHPILOT_P2P_PORT"] == nil {
                env["MESHPILOT_P2P_PORT"] = "18093"
            }
            proc.environment = env

            do {
                try proc.run()
                lock.lock()
                if stopped {
                    lock.unlock()
                    proc.terminate()
                    return
                }
                child = proc
                lock.unlock()
                proc.waitUntilExit()
            } catch {
                fputs("[LinkRDP] 启动内置 P2P 伴生进程失败: \(error)\n", stderr)
            }

            lock.lock()
            if child === proc { child = nil }
            let shouldExit = stopped
            lock.unlock()
            if shouldExit { return }
            Thread.sleep(forTimeInterval: 3.0)
        }
    }
}

// 统一调用 macOS 官方权限请求接口（ScreenCaptureKit + CoreGraphics + ApplicationServices）
// 使 LinkRDP 自动向系统注册并出现在「录屏与系统录音」与「辅助功能」列表中
func triggerSystemPermissionPrompts(target: String = "all") -> (screen: Bool, accessibility: Bool, scNote: String) {
    var screenGranted = CGPreflightScreenCaptureAccess()
    var axGranted = AXIsProcessTrusted()
    var scNote = "skipped"

    let runMain = {
        NSApplication.shared.activate(ignoringOtherApps: true)
        if (target == "all" || target == "screen") && !screenGranted {
            screenGranted = CGRequestScreenCaptureAccess()
        }
        if (target == "all" || target == "accessibility") && !axGranted {
            let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            axGranted = AXIsProcessTrustedWithOptions(opts)
            _ = CGRequestPostEventAccess()
            var focused: CFTypeRef?
            _ = AXUIElementCopyAttributeValue(AXUIElementCreateSystemWide(), kAXFocusedApplicationAttribute as CFString, &focused)
        }
    }
    if Thread.isMainThread {
        runMain()
    } else {
        DispatchQueue.main.sync(execute: runMain)
    }

    if (target == "all" || target == "screen") && !screenGranted {
        let sema = DispatchSemaphore(value: 0)
        Task {
            do {
                let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
                scNote = "ok(displays=\(content.displays.count))"
                screenGranted = true
            } catch {
                scNote = "prompted(\(error.localizedDescription))"
            }
            sema.signal()
        }
        if sema.wait(timeout: .now() + 4.0) == .timedOut {
            scNote = "prompted(timeout_waiting_user)"
        }
    }
    return (screenGranted, axGranted, scNote)
}

// 原生权限引导窗口代理：在完整 NSApplication.run() 事件循环中触发 ScreenCaptureKit 与辅助功能授权，
// 避免在主线程阻塞或无窗口上下文被 macOS 静默拒绝对话框
final class PermissionPromptAppDelegate: NSObject, NSApplicationDelegate {
    private let target: String
    private var window: NSWindow?
    private let screenLabel = NSTextField(labelWithString: "")
    private let axLabel = NSTextField(labelWithString: "")
    private let statusLabel = NSTextField(labelWithString: "正在向 macOS 注册 LinkRDP 权限请求...")
    private var timer: Timer?

    init(target: String) {
        self.target = target
        super.init()
    }

    private func logMsg(_ msg: String) {
        let line = "[\(ISO8601DateFormatter().string(from: Date()))] \(msg)\n"
        fputs(line, stdout)
        fflush(stdout)
        let path = "/tmp/linkrdp_perm_gui.log"
        if let data = line.data(using: .utf8) {
            if FileManager.default.fileExists(atPath: path), let fh = FileHandle(forWritingAtPath: path) {
                fh.seekToEndOfFile()
                fh.write(data)
                fh.closeFile()
            } else {
                try? data.write(to: URL(fileURLWithPath: path))
            }
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let win = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 460, height: 230),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        win.title = "LinkRDP 权限初始化"
        win.center()
        win.level = .floating

        let root = NSView(frame: win.contentView!.bounds)

        let title = NSTextField(labelWithString: "LinkRDP 远程桌面一次性授权")
        title.font = .boldSystemFont(ofSize: 16)
        title.frame = NSRect(x: 24, y: 184, width: 412, height: 24)
        root.addSubview(title)

        screenLabel.font = .systemFont(ofSize: 13)
        screenLabel.frame = NSRect(x: 24, y: 146, width: 412, height: 22)
        root.addSubview(screenLabel)

        axLabel.font = .systemFont(ofSize: 13)
        axLabel.frame = NSRect(x: 24, y: 118, width: 412, height: 22)
        root.addSubview(axLabel)

        statusLabel.font = .systemFont(ofSize: 12)
        statusLabel.textColor = .secondaryLabelColor
        statusLabel.frame = NSRect(x: 24, y: 74, width: 412, height: 34)
        statusLabel.maximumNumberOfLines = 2
        root.addSubview(statusLabel)

        let btnReq = NSButton(title: "一键请求两项授权", target: self, action: #selector(triggerAgain))
        btnReq.bezelStyle = .rounded
        btnReq.keyEquivalent = "\r"
        btnReq.frame = NSRect(x: 24, y: 24, width: 136, height: 32)
        root.addSubview(btnReq)

        let btnScreen = NSButton(title: "录屏与系统录音", target: self, action: #selector(openScreenPane))
        btnScreen.bezelStyle = .rounded
        btnScreen.frame = NSRect(x: 170, y: 24, width: 132, height: 32)
        root.addSubview(btnScreen)

        let btnAx = NSButton(title: "辅助功能", target: self, action: #selector(openAxPane))
        btnAx.bezelStyle = .rounded
        btnAx.frame = NSRect(x: 312, y: 24, width: 124, height: 32)
        root.addSubview(btnAx)

        win.contentView = root
        win.makeKeyAndOrderFront(nil)
        self.window = win
        NSApp.activate(ignoringOtherApps: true)
        refreshStatus()

        // 监听系统解锁事件：若当前处于锁屏状态，解锁瞬间自动重新触发系统授权弹窗
        DistributedNotificationCenter.default().addObserver(
            self,
            selector: #selector(onScreenUnlocked),
            name: NSNotification.Name("com.apple.screenIsUnlocked"),
            object: nil
        )

        if !isScreenLockedNow() {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.35) { [weak self] in
                self?.requestPermissionsLive()
            }
        } else {
            statusLabel.stringValue = "检测到 Mac 当前已锁屏，解锁后将自动弹出系统授权提示。"
            logMsg("screen_locked_waiting_for_unlock")
        }
        timer = Timer.scheduledTimer(withTimeInterval: 1.0, repeats: true) { [weak self] _ in
            self?.refreshStatus()
        }
    }

    private func isScreenLockedNow() -> Bool {
        guard let d = CGSessionCopyCurrentDictionary() as? [String: Any],
              let locked = d["CGSSessionScreenIsLocked"] as? Int else {
            return false
        }
        return locked != 0
    }

    @objc private func onScreenUnlocked() {
        logMsg("screen_unlocked_auto_trigger")
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.8) { [weak self] in
            self?.window?.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
            self?.requestPermissionsLive()
        }
    }

    @objc private func triggerAgain() {
        requestPermissionsLive()
    }

    private func requestPermissionsLive() {
        let hasScreen = CGPreflightScreenCaptureAccess()
        let hasAx = AXIsProcessTrusted()
        logMsg("start_live target=\(target) preflight_screen=\(hasScreen) preflight_ax=\(hasAx)")

        if (target == "all" || target == "accessibility") && !hasAx {
            let opts = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            let axRes = AXIsProcessTrustedWithOptions(opts)
            let postRes = CGRequestPostEventAccess()
            var focused: CFTypeRef?
            _ = AXUIElementCopyAttributeValue(AXUIElementCreateSystemWide(), kAXFocusedApplicationAttribute as CFString, &focused)
            logMsg("ax_requested trusted=\(axRes) postEvent=\(postRes)")
        }

        if (target == "all" || target == "screen") && !hasScreen {
            _ = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID)
            let cgRes = CGRequestScreenCaptureAccess()
            logMsg("cg_request_screen=\(cgRes)")
            let t0 = Date()
            Task {
                do {
                    let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
                    let ms = Int(Date().timeIntervalSince(t0) * 1000)
                    await MainActor.run {
                        self.logMsg("sc_shareable_ok displays=\(content.displays.count) elapsed_ms=\(ms)")
                        self.refreshStatus()
                    }
                } catch {
                    let ms = Int(Date().timeIntervalSince(t0) * 1000)
                    await MainActor.run {
                        self.logMsg("sc_shareable_err elapsed_ms=\(ms) err=\(error)")
                        self.statusLabel.stringValue = "若列表未自动出现 LinkRDP，请直接从右侧 Finder 把高亮的 LinkRDP 拖进列表即可。"
                        self.refreshStatus()
                    }
                }
            }
        }
    }

    private func refreshStatus() {
        let s = CGPreflightScreenCaptureAccess()
        let a = AXIsProcessTrusted()
        screenLabel.stringValue = s ? "1. 录屏与系统录音：✅ 已开启" : "1. 录屏与系统录音：⏳ 待开启（勾选 LinkRDP）"
        axLabel.stringValue = a ? "2. 辅助功能：✅ 已开启" : "2. 辅助功能：⏳ 待开启（勾选 LinkRDP）"
        if s && a {
            statusLabel.stringValue = "✅ 两项权限已全部就绪，3 秒后自动关闭此窗口。"
            timer?.invalidate()
            DispatchQueue.main.asyncAfter(deadline: .now() + 3.0) {
                NSApp.terminate(nil)
            }
        }
    }

    @objc private func openScreenPane() {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture") {
            NSWorkspace.shared.open(url)
        }
    }

    @objc private func openAxPane() {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility") {
            NSWorkspace.shared.open(url)
        }
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        return true
    }
}

@main
enum LinkRDPMain {
    private static var p2pSupervisor: P2PSupervisor?
    private static var sigTermSrc: DispatchSourceSignal?
    private static var sigIntSrc: DispatchSourceSignal?
    private static var promptDelegate: PermissionPromptAppDelegate?

    static func main() {
        // 独立权限引导模式：通过 `open -n /Applications/LinkRDP.app --args --request-permissions` 运行，
        // 在真实 AppKit 窗口与主事件循环中触发系统原生授权弹窗，并将 LinkRDP 写入隐私列表。
        if CommandLine.arguments.contains("--request-permissions") {
            let targetArg: String
            if let idx = CommandLine.arguments.firstIndex(of: "--target"), idx + 1 < CommandLine.arguments.count {
                targetArg = CommandLine.arguments[idx + 1]
            } else {
                targetArg = "all"
            }
            let app = NSApplication.shared
            app.setActivationPolicy(.regular)
            let delegate = PermissionPromptAppDelegate(target: targetArg)
            promptDelegate = delegate
            app.delegate = delegate
            app.run()
            exit(0)
        }

        let token = loadAuthToken()
        guard !token.isEmpty else {
            fputs("未找到访问令牌（MESHPILOT_RDP_TOKEN 或 mcp-proxy.json），拒绝启动。\n", stderr)
            exit(1)
        }
        let port = UInt16(ProcessInfo.processInfo.environment["MESHPILOT_RDP_PORT"] ?? "18091") ?? 18091
        let sup = P2PSupervisor(authToken: token, rdpPort: port)
        p2pSupervisor = sup
        sup?.start()

        // 优雅处理 SIGPIPE / SIGTERM / SIGINT，避免客户端断开流触发崩溃，退出时同步回收子进程
        signal(SIGPIPE, SIG_IGN)
        signal(SIGTERM, SIG_IGN)
        signal(SIGINT, SIG_IGN)
        let termSrc = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        termSrc.setEventHandler {
            sup?.stop()
            exit(0)
        }
        termSrc.resume()
        sigTermSrc = termSrc

        let intSrc = DispatchSource.makeSignalSource(signal: SIGINT, queue: .main)
        intSrc.setEventHandler {
            sup?.stop()
            exit(0)
        }
        intSrc.resume()
        sigIntSrc = intSrc

        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        let server = MeshPilotRdpMac(authToken: token, port: port)
        DispatchQueue.global(qos: .userInteractive).async {
            server.start()
        }
        app.run()
    }
}
