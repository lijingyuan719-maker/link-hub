using System;
using System.Buffers.Binary;
using System.Collections.Concurrent;
using System.Collections.Generic;
using System.Drawing;
using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.IO;
using System.Linq;
using System.Net;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using System.Windows.Forms;

namespace MeshPilotRdp;

internal static class Program
{
    private const int TileCols = 8;
    private const int TileRows = 6;
    private const int TotalTiles = TileCols * TileRows;

    private static readonly ConcurrentDictionary<string, RdpSessionState> Sessions = new();
    private static readonly object CaptureLock = new();
    private static readonly AutoResetEvent InputWakeEvent = new(false);
    private static long _lastInputTick;
    private static string _authToken = "";
    private static ImageCodecInfo? _jpegCodec;
    // 复用全屏与缩放位图缓冲，避免 4K 屏幕每帧分配释放 33MB 内存拖慢帧率
    private static Bitmap? _cachedRawBmp;
    private static Graphics? _cachedRawG;
    private static Bitmap? _cachedScaledBmp;
    private static Graphics? _cachedScaledG;

    [STAThread]
    private static int Main(string[] args)
    {
        // 启用每显示器高 DPI 感知，确保多屏与 125%/150%/200% 缩放下截图与点击坐标精确一致
        try { Native.SetProcessDpiAwarenessContext(new IntPtr(-4)); } catch { }

        using var singleInstance = new Mutex(true, @"Local\MeshPilotRdpAgent_v1", out bool createdNew);
        if (!createdNew)
        {
            Console.Error.WriteLine("MeshPilotRdp 已在运行，退出重复实例。");
            return 0;
        }

        _authToken = LoadAuthToken();
        if (string.IsNullOrWhiteSpace(_authToken))
        {
            Console.Error.WriteLine("未找到访问令牌（MESHPILOT_RDP_TOKEN 或 mcp-proxy.json），拒绝启动。");
            return 1;
        }

        _jpegCodec = ImageCodecInfo.GetImageEncoders().FirstOrDefault(c => c.MimeType == "image/jpeg");
        if (_jpegCodec == null)
        {
            Console.Error.WriteLine("系统缺少 JPEG 编码器。");
            return 1;
        }

        int port = 18092;
        if (int.TryParse(Environment.GetEnvironmentVariable("MESHPILOT_RDP_PORT"), out int envPort) && envPort > 0 && envPort < 65536)
        {
            port = envPort;
        }

        var listener = new HttpListener();
        listener.Prefixes.Add($"http://127.0.0.1:{port}/");
        listener.Start();

        var cts = new CancellationTokenSource();
        Console.CancelKeyPress += (_, e) => { e.Cancel = true; cts.Cancel(); };

        // 后台异步预探测最佳 H.264 硬件编码器，避免首次 /rdp/info 阻塞
        _ = Task.Run(() => { try { _ = H264Streamer.DetectBestEncoder(); } catch { } });

        // 后台定期清理超时会话缓存
        _ = Task.Run(async () =>
        {
            while (!cts.IsCancellationRequested)
            {
                await Task.Delay(60_000, cts.Token).ContinueWith(_ => { });
                var cutoff = DateTime.UtcNow.AddMinutes(-5);
                foreach (var kv in Sessions)
                {
                    if (kv.Value.LastAccessUtc < cutoff) Sessions.TryRemove(kv.Key, out _);
                }
            }
        });

        Task inputTail = Task.CompletedTask;
        while (!cts.IsCancellationRequested)
        {
            HttpListenerContext ctx;
            try
            {
                ctx = listener.GetContext();
            }
            catch
            {
                break;
            }
            // 键鼠按接收次序处理；视频和文件请求不进入输入队列。
            if (ctx.Request.Url?.AbsolutePath == "/rdp/input" && ctx.Request.HttpMethod == "POST")
            {
                inputTail = inputTail.ContinueWith(_ => HandleRequestAsync(ctx), TaskScheduler.Default).Unwrap();
            }
            else
            {
                _ = Task.Run(() => HandleRequestAsync(ctx), cts.Token);
            }
        }

        try { listener.Stop(); } catch { }
        return 0;
    }

    private static string LoadAuthToken()
    {
        var envToken = Environment.GetEnvironmentVariable("MESHPILOT_RDP_TOKEN");
        if (!string.IsNullOrWhiteSpace(envToken)) return envToken.Trim();

        var cfgPaths = new[]
        {
            Environment.GetEnvironmentVariable("MESHPILOT_MCP_CONFIG") ?? "",
            @"C:\remote-agent-hub\config\mcp-proxy.json",
            Path.Combine(AppContext.BaseDirectory, "mcp-proxy.json")
        };

        foreach (var path in cfgPaths)
        {
            if (string.IsNullOrWhiteSpace(path) || !File.Exists(path)) continue;
            try
            {
                using var doc = JsonDocument.Parse(File.ReadAllText(path, Encoding.UTF8));
                if (doc.RootElement.TryGetProperty("mcpProxy", out var proxy) &&
                    proxy.TryGetProperty("options", out var opts) &&
                    opts.TryGetProperty("authTokens", out var tokens) &&
                    tokens.ValueKind == JsonValueKind.Array)
                {
                    foreach (var t in tokens.EnumerateArray())
                    {
                        var val = t.GetString()?.Trim();
                        if (!string.IsNullOrEmpty(val)) return val;
                    }
                }
            }
            catch { }
        }
        return "";
    }

    private static bool CheckAuth(HttpListenerRequest req)
    {
        var auth = req.Headers["Authorization"] ?? "";
        if (auth.StartsWith("Bearer ", StringComparison.OrdinalIgnoreCase))
        {
            var token = auth.Substring(7).Trim();
            return FixedTimeEquals(token, _authToken);
        }
        return false;
    }

    private static bool FixedTimeEquals(string a, string b)
    {
        var ba = Encoding.UTF8.GetBytes(a);
        var bb = Encoding.UTF8.GetBytes(b);
        return System.Security.Cryptography.CryptographicOperations.FixedTimeEquals(ba, bb);
    }

    private static async Task HandleRequestAsync(HttpListenerContext ctx)
    {
        var req = ctx.Request;
        var resp = ctx.Response;
        resp.KeepAlive = true;

        try
        {
            var path = req.Url?.AbsolutePath ?? "/";
            if (path == "/_health")
            {
                await WriteJsonAsync(resp, 200, new { ok = true, os = "windows" });
                return;
            }

            if (!CheckAuth(req))
            {
                await WriteJsonAsync(resp, 401, new { error = "unauthorized" });
                return;
            }

            if (path == "/rdp/info" && req.HttpMethod == "GET")
            {
                var screens = GetOrderedScreens();
                var displays = screens.Select((s, idx) => new
                {
                    id = idx,
                    name = s.Primary
                        ? $"主显示器 ({s.Bounds.Width}×{s.Bounds.Height})"
                        : $"显示器 {idx + 1} ({s.Bounds.Width}×{s.Bounds.Height})",
                    width = s.Bounds.Width,
                    height = s.Bounds.Height,
                    x = s.Bounds.X,
                    y = s.Bounds.Y,
                    primary = s.Primary
                }).ToArray();

                await WriteJsonAsync(resp, 200, new
                {
                    ok = true,
                    os = "windows",
                    hostname = Environment.MachineName,
                    displays,
                    capabilities = new
                    {
                        h264 = H264Streamer.IsAvailable,
                        encoder = H264Streamer.IsAvailable ? H264Streamer.DetectBestEncoder() : "",
                        audio = true,
                        privacy = true,
                        files = true
                    },
                    privacyActive = PrivacyCurtain.IsActive,
                    permissions = new
                    {
                        screenRecording = true,
                        accessibility = true,
                        hint = ""
                    }
                });
                return;
            }

            if (path == "/rdp/frame" && req.HttpMethod == "GET")
            {
                await HandleFrameAsync(req, resp);
                return;
            }

            if (path == "/rdp/stream" && req.HttpMethod == "GET")
            {
                var screens = GetOrderedScreens();
                int displayIdx = ParseInt(req.QueryString["display"], 0, 0, Math.Max(0, screens.Length - 1));
                var b = screens.Length > 0 ? screens[displayIdx].Bounds : new Rectangle(0, 0, 1920, 1080);
                int maxW = ParseInt(req.QueryString["maxW"], 1280, 320, 2560);
                int fps = ParseInt(req.QueryString["fps"], 30, 10, 60);
                int bitrate = ParseInt(req.QueryString["bitrate"], 1000, 250, 6000);
                using var streamCts = new CancellationTokenSource();
                await H264Streamer.StreamAsync(resp, displayIdx, b.Width, b.Height, maxW, fps, bitrate, streamCts.Token);
                return;
            }

            if (path == "/rdp/audio" && req.HttpMethod == "GET")
            {
                using var audioCts = new CancellationTokenSource();
                await AudioCapture.StreamAsync(resp, audioCts.Token);
                return;
            }

            if (path == "/rdp/privacy" && req.HttpMethod == "POST")
            {
                using var reader = new StreamReader(req.InputStream, Encoding.UTF8);
                string body = await reader.ReadToEndAsync();
                using var doc = JsonDocument.Parse(body);
                bool enabled = doc.RootElement.TryGetProperty("enabled", out var en) && en.GetBoolean();
                bool ok = PrivacyCurtain.SetEnabled(enabled);
                await WriteJsonAsync(resp, ok ? 200 : 500, new
                {
                    ok,
                    privacyActive = PrivacyCurtain.IsActive,
                    message = ok ? "" : "未能启用隐私黑屏（请确认 Windows 版本支持 WDA_EXCLUDEFROMCAPTURE）"
                });
                return;
            }

            if (path == "/rdp/files/list" && req.HttpMethod == "GET")
            {
                await FileTransferHandler.HandleListAsync(req, resp);
                return;
            }

            if (path == "/rdp/files/download" && req.HttpMethod == "GET")
            {
                await FileTransferHandler.HandleDownloadAsync(req, resp);
                return;
            }

            if (path == "/rdp/files/upload" && req.HttpMethod == "POST")
            {
                await FileTransferHandler.HandleUploadAsync(req, resp);
                return;
            }

            if (path == "/rdp/input" && req.HttpMethod == "POST")
            {
                await HandleInputAsync(req, resp);
                return;
            }

            if (path == "/rdp/clipboard")
            {
                await HandleClipboardAsync(req, resp);
                return;
            }

            if (path == "/rdp/p2p/offer" && req.HttpMethod == "POST")
            {
                await HandleP2POfferProxyAsync(req, resp);
                return;
            }

            await WriteJsonAsync(resp, 404, new { error = "not_found" });
        }
        catch (Exception ex)
        {
            try
            {
                await WriteJsonAsync(resp, 500, new { error = "internal_error", message = ex.Message });
            }
            catch { }
        }
        finally
        {
            try { resp.OutputStream.Close(); } catch { }
        }
    }

    private static Screen[] GetOrderedScreens()
    {
        var all = Screen.AllScreens;
        if (all == null || all.Length == 0) return Array.Empty<Screen>();
        return all.OrderByDescending(s => s.Primary).ThenBy(s => s.Bounds.X).ThenBy(s => s.Bounds.Y).ToArray();
    }

    private static async Task HandleFrameAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        var qs = req.QueryString;
        int displayIdx = ParseInt(qs["display"], 0, 0, 16);
        int maxW = ParseInt(qs["maxW"], 1280, 320, 2560);
        int quality = ParseInt(qs["q"], 62, 20, 95);
        bool forceKeyframe = qs["keyframe"] == "1" || qs["keyframe"] == "true";
        int waitMs = ParseInt(qs["waitMs"], 1200, 0, 5000);
        string sid = string.IsNullOrWhiteSpace(qs["sid"]) ? "default" : qs["sid"]!;

        var session = Sessions.GetOrAdd(sid, _ => new RdpSessionState());
        session.LastAccessUtc = DateTime.UtcNow;

        var deadline = Environment.TickCount64 + waitMs;
        byte[]? packet = null;

        while (true)
        {
            packet = CaptureAndDiff(session, displayIdx, maxW, quality, forceKeyframe);
            if (packet != null) break;

            long remain = deadline - Environment.TickCount64;
            if (remain <= 0)
            {
                resp.StatusCode = 204;
                resp.ContentLength64 = 0;
                return;
            }

            // 收到键鼠输入时缩短等待间隔，提升点击响应速度与高帧率上限
            int sleepMs = (int)Math.Min(remain, 24);
            if (InputWakeEvent.WaitOne(sleepMs))
            {
                await Task.Delay(12);
            }
        }

        resp.StatusCode = 200;
        resp.ContentType = "application/octet-stream";
        resp.ContentLength64 = packet.Length;
        await resp.OutputStream.WriteAsync(packet, 0, packet.Length);
    }

    private static Bitmap EnsureRawBitmap(int w, int h, out Graphics g)
    {
        if (_cachedRawBmp == null || _cachedRawBmp.Width != w || _cachedRawBmp.Height != h || _cachedRawG == null)
        {
            _cachedRawG?.Dispose();
            _cachedRawBmp?.Dispose();
            _cachedRawBmp = new Bitmap(w, h, PixelFormat.Format32bppArgb);
            _cachedRawG = Graphics.FromImage(_cachedRawBmp);
        }
        g = _cachedRawG;
        return _cachedRawBmp;
    }

    private static Bitmap EnsureScaledBitmap(int w, int h, out Graphics g)
    {
        if (_cachedScaledBmp == null || _cachedScaledBmp.Width != w || _cachedScaledBmp.Height != h || _cachedScaledG == null)
        {
            _cachedScaledG?.Dispose();
            _cachedScaledBmp?.Dispose();
            _cachedScaledBmp = new Bitmap(w, h, PixelFormat.Format32bppArgb);
            _cachedScaledG = Graphics.FromImage(_cachedScaledBmp);
            _cachedScaledG.CompositingMode = CompositingMode.SourceCopy;
            _cachedScaledG.CompositingQuality = CompositingQuality.HighSpeed;
            _cachedScaledG.InterpolationMode = InterpolationMode.Bilinear;
            _cachedScaledG.PixelOffsetMode = PixelOffsetMode.HighSpeed;
        }
        g = _cachedScaledG;
        return _cachedScaledBmp;
    }

    private static byte[]? CaptureAndDiff(RdpSessionState session, int displayIdx, int maxW, int quality, bool forceKeyframe)
    {
        var screens = GetOrderedScreens();
        if (screens.Length == 0) throw new InvalidOperationException("未检测到可用显示器");
        if (displayIdx >= screens.Length) displayIdx = 0;
        var bounds = screens[displayIdx].Bounds;

        int srcW = Math.Max(1, bounds.Width);
        int srcH = Math.Max(1, bounds.Height);
        int dstW = srcW <= maxW ? srcW : maxW;
        int dstH = Math.Max(2, (int)Math.Round(srcH * (dstW / (double)srcW)));
        // 对齐为偶数，避免前端缩放发虚
        dstW = Math.Max(320, dstW & ~1);
        dstH = Math.Max(180, dstH & ~1);

        lock (CaptureLock)
        {
            var rawBmp = EnsureRawBitmap(srcW, srcH, out var g);
            g.CopyFromScreen(bounds.X, bounds.Y, 0, 0, new Size(srcW, srcH), CopyPixelOperation.SourceCopy);
            DrawWindowsCursor(g, bounds.X, bounds.Y);

            Bitmap workBmp = rawBmp;
            if (dstW != srcW || dstH != srcH)
            {
                workBmp = EnsureScaledBitmap(dstW, dstH, out var sg);
                sg.DrawImage(rawBmp, 0, 0, dstW, dstH);
            }

            {
                var hashes = ComputeTileHashes(workBmp, dstW, dstH);
                bool needKeyframe = forceKeyframe ||
                                    !session.Initialized ||
                                    session.DisplayIdx != displayIdx ||
                                    session.Width != dstW ||
                                    session.Height != dstH;

                var dirtyGrid = new bool[TileRows, TileCols];
                int dirtyCount = 0;

                if (!needKeyframe)
                {
                    for (int r = 0; r < TileRows; r++)
                    {
                        for (int c = 0; c < TileCols; c++)
                        {
                            int idx = r * TileCols + c;
                            if (hashes[idx] != session.TileHashes[idx])
                            {
                                dirtyGrid[r, c] = true;
                                dirtyCount++;
                            }
                        }
                    }

                    if (dirtyCount == 0)
                    {
                        return null;
                    }

                    // 超过一半瓦片变化时，直接发单张整帧关键帧更省流且更快
                    if (dirtyCount > TotalTiles / 2)
                    {
                        needKeyframe = true;
                    }
                }

                Array.Copy(hashes, session.TileHashes, TotalTiles);
                session.DisplayIdx = displayIdx;
                session.Width = dstW;
                session.Height = dstH;
                session.Initialized = true;
                uint seq = ++session.Seq;

                var tiles = new List<(ushort X, ushort Y, ushort W, ushort H, byte[] Data)>();

                if (needKeyframe)
                {
                    byte[] jpg = EncodeJpeg(workBmp, quality);
                    tiles.Add((0, 0, (ushort)dstW, (ushort)dstH, jpg));
                    return BuildBinaryPacket(1, seq, (ushort)dstW, (ushort)dstH, tiles);
                }
                else
                {
                    // 将同行相邻脏瓦片合并为水平条带，大幅减少 JPEG 头开销
                    for (int r = 0; r < TileRows; r++)
                    {
                        int y0 = r * dstH / TileRows;
                        int y1 = (r + 1) * dstH / TileRows;
                        int h = y1 - y0;
                        int c = 0;
                        while (c < TileCols)
                        {
                            if (!dirtyGrid[r, c]) { c++; continue; }
                            int startC = c;
                            while (c < TileCols && dirtyGrid[r, c]) c++;
                            int x0 = startC * dstW / TileCols;
                            int x1 = c * dstW / TileCols;
                            int w = x1 - x0;
                            if (w <= 0 || h <= 0) continue;

                            using var crop = workBmp.Clone(new Rectangle(x0, y0, w, h), PixelFormat.Format32bppArgb);
                            byte[] jpg = EncodeJpeg(crop, quality);
                            tiles.Add(((ushort)x0, (ushort)y0, (ushort)w, (ushort)h, jpg));
                        }
                    }
                    return BuildBinaryPacket(2, seq, (ushort)dstW, (ushort)dstH, tiles);
                }
            }
        }
    }

    private static ulong[] ComputeTileHashes(Bitmap bmp, int width, int height)
    {
        var hashes = new ulong[TotalTiles];
        var rect = new Rectangle(0, 0, width, height);
        var data = bmp.LockBits(rect, ImageLockMode.ReadOnly, PixelFormat.Format32bppArgb);
        try
        {
            int stride = Math.Abs(data.Stride);
            int totalBytes = stride * height;
            byte[] pixels = System.Buffers.ArrayPool<byte>.Shared.Rent(totalBytes);
            try
            {
                Marshal.Copy(data.Scan0, pixels, 0, totalBytes);
                for (int r = 0; r < TileRows; r++)
                {
                    int y0 = r * height / TileRows;
                    int y1 = (r + 1) * height / TileRows;
                    for (int c = 0; c < TileCols; c++)
                    {
                        int x0 = c * width / TileCols;
                        int x1 = (c + 1) * width / TileCols;
                        ulong h = 14695981039346656037UL;
                        // 步长 2 像素采样，兼顾零漏检与亚毫秒级性能
                        for (int y = y0; y < y1; y += 2)
                        {
                            int rowBase = y * stride;
                            for (int x = x0; x < x1; x += 2)
                            {
                                int p = rowBase + (x << 2);
                                // 屏蔽最低 3 位微小抖动，避免透明合成/壁纸微噪触发无效重传
                                uint rgb = (uint)((pixels[p] & 0xF8) | ((pixels[p + 1] & 0xF8) << 8) | ((pixels[p + 2] & 0xF8) << 16));
                                h ^= rgb;
                                h *= 1099511628211UL;
                            }
                        }
                        hashes[r * TileCols + c] = h;
                    }
                }
            }
            finally
            {
                System.Buffers.ArrayPool<byte>.Shared.Return(pixels);
            }
        }
        finally
        {
            bmp.UnlockBits(data);
        }
        return hashes;
    }

    private static byte[] EncodeJpeg(Bitmap bmp, int quality)
    {
        using var ms = new MemoryStream(16384);
        using var ep = new EncoderParameters(1);
        ep.Param[0] = new EncoderParameter(System.Drawing.Imaging.Encoder.Quality, (long)quality);
        bmp.Save(ms, _jpegCodec!, ep);
        return ms.ToArray();
    }

    private static byte[] BuildBinaryPacket(byte frameType, uint seq, ushort width, ushort height, List<(ushort X, ushort Y, ushort W, ushort H, byte[] Data)> tiles)
    {
        int totalLen = 16;
        foreach (var t in tiles) totalLen += 12 + t.Data.Length;

        var buf = new byte[totalLen];
        buf[0] = 0x4D; // 'M'
        buf[1] = 0x50; // 'P'
        buf[2] = frameType;
        buf[3] = 1; // JPEG
        BinaryPrimitives.WriteUInt32BigEndian(buf.AsSpan(4, 4), seq);
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(8, 2), width);
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(10, 2), height);
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(12, 2), (ushort)tiles.Count);
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(14, 2), 0);

        int offset = 16;
        foreach (var t in tiles)
        {
            BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(offset, 2), t.X);
            BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(offset + 2, 2), t.Y);
            BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(offset + 4, 2), t.W);
            BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(offset + 6, 2), t.H);
            BinaryPrimitives.WriteUInt32BigEndian(buf.AsSpan(offset + 8, 4), (uint)t.Data.Length);
            Buffer.BlockCopy(t.Data, 0, buf, offset + 12, t.Data.Length);
            offset += 12 + t.Data.Length;
        }
        return buf;
    }

    private static void DrawWindowsCursor(Graphics g, int displayX, int displayY)
    {
        try
        {
            var pci = new Native.CURSORINFO { cbSize = Marshal.SizeOf<Native.CURSORINFO>() };
            if (!Native.GetCursorInfo(out pci) || (pci.flags & Native.CURSOR_SHOWING) == 0 || pci.hCursor == IntPtr.Zero)
                return;

            int hotX = 0, hotY = 0;
            IntPtr hIcon = Native.CopyIcon(pci.hCursor);
            if (hIcon == IntPtr.Zero) return;
            try
            {
                if (Native.GetIconInfo(hIcon, out var iconInfo))
                {
                    hotX = iconInfo.xHotspot;
                    hotY = iconInfo.yHotspot;
                    if (iconInfo.hbmMask != IntPtr.Zero) Native.DeleteObject(iconInfo.hbmMask);
                    if (iconInfo.hbmColor != IntPtr.Zero) Native.DeleteObject(iconInfo.hbmColor);
                }

                int drawX = pci.ptScreenPos.x - displayX - hotX;
                int drawY = pci.ptScreenPos.y - displayY - hotY;
                IntPtr hdc = g.GetHdc();
                try
                {
                    Native.DrawIconEx(hdc, drawX, drawY, hIcon, 0, 0, 0, IntPtr.Zero, Native.DI_NORMAL);
                }
                finally
                {
                    g.ReleaseHdc(hdc);
                }
            }
            finally
            {
                Native.DestroyIcon(hIcon);
            }
        }
        catch { }
    }

    private static async Task HandleInputAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        using var reader = new StreamReader(req.InputStream, Encoding.UTF8);
        string body = await reader.ReadToEndAsync();
        using var doc = JsonDocument.Parse(body);
        var root = doc.RootElement;
        string type = root.TryGetProperty("type", out var tp) ? (tp.GetString() ?? "") : "";

        switch (type)
        {
            case "mouse":
                InjectMouse(root);
                break;
            case "key":
                InjectKey(root);
                break;
            case "text":
                InjectUnicodeText(root.TryGetProperty("text", out var txt) ? (txt.GetString() ?? "") : "");
                break;
            case "combo":
                InjectCombo(root);
                break;
            case "system":
                HandleSystemAction(root.TryGetProperty("action", out var sa) ? (sa.GetString() ?? "") : "");
                break;
            default:
                await WriteJsonAsync(resp, 400, new { error = "unknown_input_type" });
                return;
        }

        Interlocked.Exchange(ref _lastInputTick, Environment.TickCount64);
        InputWakeEvent.Set();
        await WriteJsonAsync(resp, 200, new { ok = true });
    }

    private static void HandleSystemAction(string action)
    {
        switch (action.ToLowerInvariant())
        {
            case "lock":
                Native.LockWorkStation();
                break;
            case "desktop":
                InjectComboTokens(new[] { "win", "d" });
                break;
            case "taskmgr":
                InjectComboTokens(new[] { "ctrl", "shift", "esc" });
                break;
        }
    }

    private static void InjectComboTokens(string[] tokens)
    {
        var vks = new List<ushort>();
        foreach (var s in tokens)
        {
            ushort vk = MapComboTokenToVk(s);
            if (vk != 0) vks.Add(vk);
        }
        if (vks.Count == 0) return;
        var inputs = new List<Native.INPUT>();
        foreach (var vk in vks) inputs.Add(Native.KeyInput(vk, 0, IsExtendedKey(vk) ? Native.KEYEVENTF_EXTENDEDKEY : 0));
        for (int i = vks.Count - 1; i >= 0; i--) inputs.Add(Native.KeyInput(vks[i], 0, (IsExtendedKey(vks[i]) ? Native.KEYEVENTF_EXTENDEDKEY : 0) | Native.KEYEVENTF_KEYUP));
        var arr = inputs.ToArray();
        Native.SendInput((uint)arr.Length, arr, Marshal.SizeOf<Native.INPUT>());
    }

    private static readonly System.Net.Http.HttpClient LocalP2pClient = new() { Timeout = TimeSpan.FromSeconds(8) };

    private static async Task HandleP2POfferProxyAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        using var reader = new StreamReader(req.InputStream, Encoding.UTF8);
        string body = await reader.ReadToEndAsync();
        using var msg = new System.Net.Http.HttpRequestMessage(System.Net.Http.HttpMethod.Post, "http://127.0.0.1:18094/p2p/offer")
        {
            Content = new System.Net.Http.StringContent(body, Encoding.UTF8, "application/json")
        };
        msg.Headers.TryAddWithoutValidation("Authorization", "Bearer " + _authToken);
        using var upResp = await LocalP2pClient.SendAsync(msg);
        byte[] data = await upResp.Content.ReadAsByteArrayAsync();
        resp.StatusCode = (int)upResp.StatusCode;
        resp.ContentType = "application/json; charset=utf-8";
        resp.ContentLength64 = data.Length;
        await resp.OutputStream.WriteAsync(data, 0, data.Length);
    }

    private static async Task HandleClipboardAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        if (req.HttpMethod == "GET")
        {
            string text = RunOnStaThread(() => Clipboard.ContainsText() ? Clipboard.GetText() : "");
            await WriteJsonAsync(resp, 200, new { ok = true, text });
            return;
        }
        if (req.HttpMethod == "POST")
        {
            using var reader = new StreamReader(req.InputStream, Encoding.UTF8);
            string body = await reader.ReadToEndAsync();
            using var doc = JsonDocument.Parse(body);
            string text = doc.RootElement.TryGetProperty("text", out var t) ? (t.GetString() ?? "") : "";
            RunOnStaThread(() =>
            {
                if (string.IsNullOrEmpty(text)) Clipboard.Clear();
                else Clipboard.SetText(text);
                return true;
            });
            await WriteJsonAsync(resp, 200, new { ok = true });
            return;
        }
        await WriteJsonAsync(resp, 405, new { error = "method_not_allowed" });
    }

    private static T RunOnStaThread<T>(Func<T> func)
    {
        T result = default!;
        Exception? err = null;
        var t = new Thread(() =>
        {
            try { result = func(); }
            catch (Exception ex) { err = ex; }
        });
        t.SetApartmentState(ApartmentState.STA);
        t.Start();
        t.Join(2000);
        if (err != null) throw err;
        return result;
    }

    private static (int AbsX, int AbsY) MapNormalizedToVirtualDesktop(int displayIdx, double nx, double ny)
    {
        var screens = GetOrderedScreens();
        if (screens.Length == 0) return (0, 0);
        if (displayIdx < 0 || displayIdx >= screens.Length) displayIdx = 0;
        var b = screens[displayIdx].Bounds;

        nx = Math.Clamp(nx, 0.0, 1.0);
        ny = Math.Clamp(ny, 0.0, 1.0);
        int px = b.X + (int)Math.Round(nx * Math.Max(1, b.Width - 1));
        int py = b.Y + (int)Math.Round(ny * Math.Max(1, b.Height - 1));

        int vx = Native.GetSystemMetrics(Native.SM_XVIRTUALSCREEN);
        int vy = Native.GetSystemMetrics(Native.SM_YVIRTUALSCREEN);
        int vw = Math.Max(1, Native.GetSystemMetrics(Native.SM_CXVIRTUALSCREEN));
        int vh = Math.Max(1, Native.GetSystemMetrics(Native.SM_CYVIRTUALSCREEN));

        int absX = (int)Math.Round((px - vx) * 65535.0 / Math.Max(1, vw - 1));
        int absY = (int)Math.Round((py - vy) * 65535.0 / Math.Max(1, vh - 1));
        return (Math.Clamp(absX, 0, 65535), Math.Clamp(absY, 0, 65535));
    }

    private static void InjectMouse(JsonElement root)
    {
        int displayIdx = root.TryGetProperty("display", out var d) ? d.GetInt32() : 0;
        string action = root.TryGetProperty("action", out var a) ? (a.GetString() ?? "move") : "move";
        string button = root.TryGetProperty("button", out var b) ? (b.GetString() ?? "left") : "left";
        double nx = root.TryGetProperty("x", out var xEl) ? xEl.GetDouble() : 0.5;
        double ny = root.TryGetProperty("y", out var yEl) ? yEl.GetDouble() : 0.5;

        var (absX, absY) = MapNormalizedToVirtualDesktop(displayIdx, nx, ny);
        uint moveFlags = Native.MOUSEEVENTF_MOVE | Native.MOUSEEVENTF_ABSOLUTE | Native.MOUSEEVENTF_VIRTUALDESK;

        uint downFlag = button switch
        {
            "right" => Native.MOUSEEVENTF_RIGHTDOWN,
            "middle" => Native.MOUSEEVENTF_MIDDLEDOWN,
            _ => Native.MOUSEEVENTF_LEFTDOWN
        };
        uint upFlag = button switch
        {
            "right" => Native.MOUSEEVENTF_RIGHTUP,
            "middle" => Native.MOUSEEVENTF_MIDDLEUP,
            _ => Native.MOUSEEVENTF_LEFTUP
        };

        var inputs = new List<Native.INPUT>();
        switch (action)
        {
            case "move":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                break;
            case "down":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | downFlag));
                break;
            case "up":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | upFlag));
                break;
            case "click":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | downFlag));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | upFlag));
                break;
            case "dblclick":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | downFlag));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | upFlag));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | downFlag));
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags | upFlag));
                break;
            case "wheel":
                inputs.Add(Native.MouseInput(absX, absY, 0, moveFlags));
                double dy = root.TryGetProperty("deltaY", out var dyEl) ? dyEl.GetDouble() : 0;
                double dx = root.TryGetProperty("deltaX", out var dxEl) ? dxEl.GetDouble() : 0;
                if (Math.Abs(dy) > 0.1)
                {
                    int wheelVal = Math.Clamp((int)Math.Round(-dy * 1.2), -720, 720);
                    if (wheelVal == 0) wheelVal = dy > 0 ? -120 : 120;
                    inputs.Add(Native.MouseInput(0, 0, unchecked((uint)wheelVal), Native.MOUSEEVENTF_WHEEL));
                }
                if (Math.Abs(dx) > 0.1)
                {
                    int hwheelVal = Math.Clamp((int)Math.Round(dx * 1.2), -720, 720);
                    if (hwheelVal == 0) hwheelVal = dx > 0 ? 120 : -120;
                    inputs.Add(Native.MouseInput(0, 0, unchecked((uint)hwheelVal), Native.MOUSEEVENTF_HWHEEL));
                }
                break;
            case "release_all":
                inputs.Add(Native.MouseInput(0, 0, 0, Native.MOUSEEVENTF_LEFTUP));
                inputs.Add(Native.MouseInput(0, 0, 0, Native.MOUSEEVENTF_RIGHTUP));
                inputs.Add(Native.MouseInput(0, 0, 0, Native.MOUSEEVENTF_MIDDLEUP));
                break;
        }

        if (inputs.Count > 0)
        {
            var arr = inputs.ToArray();
            Native.SendInput((uint)arr.Length, arr, Marshal.SizeOf<Native.INPUT>());
        }
    }

    private static void InjectKey(JsonElement root)
    {
        string action = root.TryGetProperty("action", out var a) ? (a.GetString() ?? "tap") : "tap";
        string key = root.TryGetProperty("key", out var k) ? (k.GetString() ?? "") : "";
        string code = root.TryGetProperty("code", out var c) ? (c.GetString() ?? "") : "";
        bool ctrl = root.TryGetProperty("ctrl", out var ce) && ce.GetBoolean();
        bool alt = root.TryGetProperty("alt", out var ae) && ae.GetBoolean();
        bool shift = root.TryGetProperty("shift", out var se) && se.GetBoolean();
        bool meta = root.TryGetProperty("meta", out var me) && me.GetBoolean();

        // 若是普通可打印字符且无 Ctrl/Alt/Meta 修饰键，用 Unicode 注入兼容中英文符号
        if (action == "tap" && !ctrl && !alt && !meta && key.Length == 1 && !char.IsControl(key[0]))
        {
            InjectUnicodeText(key);
            return;
        }

        ushort vk = MapKeyToVk(code, key);
        if (vk == 0) return;

        var inputs = new List<Native.INPUT>();
        bool isExt = IsExtendedKey(vk);
        uint extFlag = isExt ? Native.KEYEVENTF_EXTENDEDKEY : 0;

        if (action == "down")
        {
            inputs.Add(Native.KeyInput(vk, 0, extFlag));
        }
        else if (action == "up")
        {
            inputs.Add(Native.KeyInput(vk, 0, extFlag | Native.KEYEVENTF_KEYUP));
        }
        else
        {
            if (ctrl) inputs.Add(Native.KeyInput(0x11, 0, 0));
            if (alt) inputs.Add(Native.KeyInput(0x12, 0, 0));
            if (shift) inputs.Add(Native.KeyInput(0x10, 0, 0));
            if (meta) inputs.Add(Native.KeyInput(0x5B, 0, Native.KEYEVENTF_EXTENDEDKEY));

            inputs.Add(Native.KeyInput(vk, 0, extFlag));
            inputs.Add(Native.KeyInput(vk, 0, extFlag | Native.KEYEVENTF_KEYUP));

            if (meta) inputs.Add(Native.KeyInput(0x5B, 0, Native.KEYEVENTF_EXTENDEDKEY | Native.KEYEVENTF_KEYUP));
            if (shift) inputs.Add(Native.KeyInput(0x10, 0, Native.KEYEVENTF_KEYUP));
            if (alt) inputs.Add(Native.KeyInput(0x12, 0, Native.KEYEVENTF_KEYUP));
            if (ctrl) inputs.Add(Native.KeyInput(0x11, 0, Native.KEYEVENTF_KEYUP));
        }

        var arr = inputs.ToArray();
        Native.SendInput((uint)arr.Length, arr, Marshal.SizeOf<Native.INPUT>());
    }

    private static void InjectCombo(JsonElement root)
    {
        if (!root.TryGetProperty("keys", out var keysEl) || keysEl.ValueKind != JsonValueKind.Array) return;
        var vks = new List<ushort>();
        foreach (var item in keysEl.EnumerateArray())
        {
            var s = (item.GetString() ?? "").Trim();
            ushort vk = MapComboTokenToVk(s);
            if (vk != 0) vks.Add(vk);
        }
        if (vks.Count == 0) return;

        var inputs = new List<Native.INPUT>();
        foreach (var vk in vks)
        {
            uint ext = IsExtendedKey(vk) ? Native.KEYEVENTF_EXTENDEDKEY : 0;
            inputs.Add(Native.KeyInput(vk, 0, ext));
        }
        for (int i = vks.Count - 1; i >= 0; i--)
        {
            uint ext = IsExtendedKey(vks[i]) ? Native.KEYEVENTF_EXTENDEDKEY : 0;
            inputs.Add(Native.KeyInput(vks[i], 0, ext | Native.KEYEVENTF_KEYUP));
        }
        var arr = inputs.ToArray();
        Native.SendInput((uint)arr.Length, arr, Marshal.SizeOf<Native.INPUT>());
    }

    private static void InjectUnicodeText(string text)
    {
        if (string.IsNullOrEmpty(text)) return;
        var inputs = new List<Native.INPUT>(text.Length * 2);
        foreach (char ch in text)
        {
            if (ch == '\r') continue;
            if (ch == '\n')
            {
                inputs.Add(Native.KeyInput(0x0D, 0, 0));
                inputs.Add(Native.KeyInput(0x0D, 0, Native.KEYEVENTF_KEYUP));
                continue;
            }
            inputs.Add(Native.KeyInput(0, ch, Native.KEYEVENTF_UNICODE));
            inputs.Add(Native.KeyInput(0, ch, Native.KEYEVENTF_UNICODE | Native.KEYEVENTF_KEYUP));
        }
        if (inputs.Count > 0)
        {
            var arr = inputs.ToArray();
            Native.SendInput((uint)arr.Length, arr, Marshal.SizeOf<Native.INPUT>());
        }
    }

    private static ushort MapComboTokenToVk(string token) => token.ToLowerInvariant() switch
    {
        "ctrl" or "control" => 0x11,
        "alt" or "option" => 0x12,
        "shift" => 0x10,
        "win" or "meta" or "cmd" or "super" => 0x5B,
        "tab" => 0x09,
        "esc" or "escape" => 0x1B,
        "enter" or "return" => 0x0D,
        "space" => 0x20,
        "backspace" => 0x08,
        "delete" or "del" => 0x2E,
        "up" or "arrowup" => 0x26,
        "down" or "arrowdown" => 0x28,
        "left" or "arrowleft" => 0x25,
        "right" or "arrowright" => 0x27,
        "home" => 0x24,
        "end" => 0x23,
        "pageup" => 0x21,
        "pagedown" => 0x22,
        "f1" => 0x70, "f2" => 0x71, "f3" => 0x72, "f4" => 0x73,
        "f5" => 0x74, "f6" => 0x75, "f7" => 0x76, "f8" => 0x77,
        "f9" => 0x78, "f10" => 0x79, "f11" => 0x7A, "f12" => 0x7B,
        var s when s.Length == 1 && s[0] >= 'a' && s[0] <= 'z' => (ushort)(s[0] - 'a' + 0x41),
        var s when s.Length == 1 && s[0] >= '0' && s[0] <= '9' => (ushort)(s[0] - '0' + 0x30),
        _ => 0
    };

    private static ushort MapKeyToVk(string code, string key)
    {
        if (code.StartsWith("Key") && code.Length == 4)
        {
            char c = char.ToUpperInvariant(code[3]);
            if (c >= 'A' && c <= 'Z') return (ushort)c;
        }
        if (code.StartsWith("Digit") && code.Length == 6)
        {
            char c = code[5];
            if (c >= '0' && c <= '9') return (ushort)c;
        }
        return (code, key) switch
        {
            ("Enter", _) or (_, "Enter") => 0x0D,
            ("NumpadEnter", _) => 0x0D,
            ("Backspace", _) or (_, "Backspace") => 0x08,
            ("Tab", _) or (_, "Tab") => 0x09,
            ("Escape", _) or (_, "Escape") => 0x1B,
            ("Space", _) or (_, " ") => 0x20,
            ("ArrowLeft", _) or (_, "ArrowLeft") => 0x25,
            ("ArrowUp", _) or (_, "ArrowUp") => 0x26,
            ("ArrowRight", _) or (_, "ArrowRight") => 0x27,
            ("ArrowDown", _) or (_, "ArrowDown") => 0x28,
            ("Delete", _) or (_, "Delete") => 0x2E,
            ("Insert", _) or (_, "Insert") => 0x2D,
            ("Home", _) or (_, "Home") => 0x24,
            ("End", _) or (_, "End") => 0x23,
            ("PageUp", _) or (_, "PageUp") => 0x21,
            ("PageDown", _) or (_, "PageDown") => 0x22,
            ("ControlLeft", _) or ("ControlRight", _) or (_, "Control") => 0x11,
            ("ShiftLeft", _) or ("ShiftRight", _) or (_, "Shift") => 0x10,
            ("AltLeft", _) or ("AltRight", _) or (_, "Alt") => 0x12,
            ("MetaLeft", _) or ("MetaRight", _) or (_, "Meta") => 0x5B,
            ("CapsLock", _) => 0x14,
            ("Minus", _) => 0xBD,
            ("Equal", _) => 0xBB,
            ("BracketLeft", _) => 0xDB,
            ("BracketRight", _) => 0xDD,
            ("Backslash", _) => 0xDC,
            ("Semicolon", _) => 0xBA,
            ("Quote", _) => 0xDE,
            ("Comma", _) => 0xBC,
            ("Period", _) => 0xBE,
            ("Slash", _) => 0xBF,
            ("Backquote", _) => 0xC0,
            ("F1", _) or (_, "F1") => 0x70,
            ("F2", _) or (_, "F2") => 0x71,
            ("F3", _) or (_, "F3") => 0x72,
            ("F4", _) or (_, "F4") => 0x73,
            ("F5", _) or (_, "F5") => 0x74,
            ("F6", _) or (_, "F6") => 0x75,
            ("F7", _) or (_, "F7") => 0x76,
            ("F8", _) or (_, "F8") => 0x77,
            ("F9", _) or (_, "F9") => 0x78,
            ("F10", _) or (_, "F10") => 0x79,
            ("F11", _) or (_, "F11") => 0x7A,
            ("F12", _) or (_, "F12") => 0x7B,
            _ => key.Length == 1 && char.IsLetterOrDigit(key[0]) ? (ushort)char.ToUpperInvariant(key[0]) : (ushort)0
        };
    }

    private static bool IsExtendedKey(ushort vk) =>
        vk is 0x21 or 0x22 or 0x23 or 0x24 or 0x25 or 0x26 or 0x27 or 0x28 or 0x2D or 0x2E or 0x5B or 0x5C;

    private static int ParseInt(string? raw, int def, int min, int max)
    {
        if (int.TryParse(raw, out int v)) return Math.Clamp(v, min, max);
        return def;
    }

    private static async Task WriteJsonAsync(HttpListenerResponse resp, int status, object payload)
    {
        byte[] data = JsonSerializer.SerializeToUtf8Bytes(payload);
        resp.StatusCode = status;
        resp.ContentType = "application/json; charset=utf-8";
        resp.ContentLength64 = data.Length;
        await resp.OutputStream.WriteAsync(data, 0, data.Length);
    }

    private sealed class RdpSessionState
    {
        public bool Initialized;
        public int DisplayIdx;
        public int Width;
        public int Height;
        public uint Seq;
        public readonly ulong[] TileHashes = new ulong[TotalTiles];
        public DateTime LastAccessUtc = DateTime.UtcNow;
    }
}

internal static class Native
{
    public const int SM_XVIRTUALSCREEN = 76;
    public const int SM_YVIRTUALSCREEN = 77;
    public const int SM_CXVIRTUALSCREEN = 78;
    public const int SM_CYVIRTUALSCREEN = 79;

    public const uint MOUSEEVENTF_MOVE = 0x0001;
    public const uint MOUSEEVENTF_LEFTDOWN = 0x0002;
    public const uint MOUSEEVENTF_LEFTUP = 0x0004;
    public const uint MOUSEEVENTF_RIGHTDOWN = 0x0008;
    public const uint MOUSEEVENTF_RIGHTUP = 0x0010;
    public const uint MOUSEEVENTF_MIDDLEDOWN = 0x0020;
    public const uint MOUSEEVENTF_MIDDLEUP = 0x0040;
    public const uint MOUSEEVENTF_WHEEL = 0x0800;
    public const uint MOUSEEVENTF_HWHEEL = 0x1000;
    public const uint MOUSEEVENTF_VIRTUALDESK = 0x4000;
    public const uint MOUSEEVENTF_ABSOLUTE = 0x8000;

    public const uint KEYEVENTF_EXTENDEDKEY = 0x0001;
    public const uint KEYEVENTF_KEYUP = 0x0002;
    public const uint KEYEVENTF_UNICODE = 0x0004;

    public const int CURSOR_SHOWING = 0x00000001;
    public const uint DI_NORMAL = 0x0003;

    [DllImport("user32.dll")]
    public static extern bool SetProcessDpiAwarenessContext(IntPtr dpiContext);

    [DllImport("user32.dll")]
    public static extern bool LockWorkStation();

    [DllImport("user32.dll")]
    public static extern int GetSystemMetrics(int nIndex);

    [DllImport("user32.dll", SetLastError = true)]
    public static extern uint SendInput(uint nInputs, INPUT[] pInputs, int cbSize);

    [DllImport("user32.dll")]
    public static extern bool GetCursorInfo(out CURSORINFO pci);

    [DllImport("user32.dll")]
    public static extern IntPtr CopyIcon(IntPtr hIcon);

    [DllImport("user32.dll")]
    public static extern bool DestroyIcon(IntPtr hIcon);

    [DllImport("user32.dll")]
    public static extern bool GetIconInfo(IntPtr hIcon, out ICONINFO piconinfo);

    [DllImport("user32.dll")]
    public static extern bool DrawIconEx(IntPtr hdc, int xLeft, int yTop, IntPtr hIcon, int cxWidth, int cyWidth, uint istepIfAniCur, IntPtr hbrFlickerFreeDraw, uint diFlags);

    [DllImport("gdi32.dll")]
    public static extern bool DeleteObject(IntPtr hObject);

    public static INPUT MouseInput(int dx, int dy, uint mouseData, uint dwFlags) => new()
    {
        type = 0,
        u = new InputUnion
        {
            mi = new MOUSEINPUT { dx = dx, dy = dy, mouseData = mouseData, dwFlags = dwFlags }
        }
    };

    public static INPUT KeyInput(ushort wVk, ushort wScan, uint dwFlags) => new()
    {
        type = 1,
        u = new InputUnion
        {
            ki = new KEYBDINPUT { wVk = wVk, wScan = wScan, dwFlags = dwFlags }
        }
    };

    [StructLayout(LayoutKind.Sequential)]
    public struct POINT { public int x; public int y; }

    [StructLayout(LayoutKind.Sequential)]
    public struct CURSORINFO
    {
        public int cbSize;
        public int flags;
        public IntPtr hCursor;
        public POINT ptScreenPos;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct ICONINFO
    {
        public bool fIcon;
        public int xHotspot;
        public int yHotspot;
        public IntPtr hbmMask;
        public IntPtr hbmColor;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct INPUT
    {
        public uint type;
        public InputUnion u;
    }

    [StructLayout(LayoutKind.Explicit)]
    public struct InputUnion
    {
        [FieldOffset(0)] public MOUSEINPUT mi;
        [FieldOffset(0)] public KEYBDINPUT ki;
        [FieldOffset(0)] public HARDWAREINPUT hi;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct MOUSEINPUT
    {
        public int dx;
        public int dy;
        public uint mouseData;
        public uint dwFlags;
        public uint time;
        public UIntPtr dwExtraInfo;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct KEYBDINPUT
    {
        public ushort wVk;
        public ushort wScan;
        public uint dwFlags;
        public uint time;
        public UIntPtr dwExtraInfo;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct HARDWAREINPUT
    {
        public uint uMsg;
        public ushort wParamL;
        public ushort wParamH;
    }
}
