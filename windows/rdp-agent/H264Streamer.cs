using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Net;
using System.Runtime.InteropServices;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;

namespace MeshPilotRdp;

/// <summary>
/// Windows DXGI (ddagrab) 硬件抓屏 + 硬件/极速 H.264 编码流媒体输出
/// 自动探测 h264_amf / h264_nvenc / h264_qsv / libx264，实时切分 Annex-B Access Unit 为 MV 二进制包
/// </summary>
internal static class H264Streamer
{
    private sealed class ActiveStream
    {
        public required CancellationTokenSource Cts;
        public required Process Proc;
        public required long StartedTicks;
    }

    private static string? _ffmpegPath;
    private static string? _detectedEncoder;
    private static readonly object DetectLock = new();
    private static readonly object StreamsLock = new();
    // Windows DXGI 桌面复制单屏硬上限为 4 路会话：单屏最多保留 2 路并发流（兼容主连接 + P2P 平滑切换），新流进入时自动淘汰最旧僵死进程
    private static readonly Dictionary<int, List<ActiveStream>> ActiveByDisplay = new();
    private const int MaxConcurrentPerDisplay = 2;
    private const uint MOUSEEVENTF_MOVE = 0x0001;

    [DllImport("user32.dll")]
    private static extern void mouse_event(uint dwFlags, int dx, int dy, uint dwData, UIntPtr dwExtraInfo);

    public static string? FindFfmpeg()
    {
        if (_ffmpegPath != null && File.Exists(_ffmpegPath)) return _ffmpegPath;
        var candidates = new[]
        {
            Environment.GetEnvironmentVariable("MESHPILOT_FFMPEG_PATH") ?? "",
            Path.Combine(AppContext.BaseDirectory, "ffmpeg.exe"),
            @"C:\remote-agent-hub\rdp-agent\bin\ffmpeg.exe",
            "ffmpeg.exe"
        };
        foreach (var c in candidates)
        {
            if (string.IsNullOrWhiteSpace(c)) continue;
            if (c == "ffmpeg.exe")
            {
                try
                {
                    using var p = Process.Start(new ProcessStartInfo("where.exe", "ffmpeg.exe")
                    {
                        RedirectStandardOutput = true,
                        UseShellExecute = false,
                        CreateNoWindow = true
                    });
                    var outLine = p?.StandardOutput.ReadLine()?.Trim();
                    p?.WaitForExit(1500);
                    if (!string.IsNullOrEmpty(outLine) && File.Exists(outLine))
                    {
                        _ffmpegPath = outLine;
                        return _ffmpegPath;
                    }
                }
                catch { }
            }
            else if (File.Exists(c))
            {
                _ffmpegPath = c;
                return _ffmpegPath;
            }
        }
        return null;
    }

    public static bool IsAvailable => FindFfmpeg() != null;

    public static string DetectBestEncoder()
    {
        lock (DetectLock)
        {
            if (!string.IsNullOrEmpty(_detectedEncoder)) return _detectedEncoder;
            var ff = FindFfmpeg();
            if (ff == null) return "libx264";

            // 优先探测真实可用的硬件编码器（用极短测试帧验证，避免仅编译支持但驱动不支持）
            foreach (var enc in new[] { "h264_amf", "h264_nvenc", "h264_qsv" })
            {
                if (ProbeEncoder(ff, enc))
                {
                    _detectedEncoder = enc;
                    return enc;
                }
            }
            _detectedEncoder = "libx264";
            return _detectedEncoder;
        }
    }

    private static bool ProbeEncoder(string ff, string enc)
    {
        try
        {
            var psi = new ProcessStartInfo(ff, $"-hide_banner -loglevel error -f lavfi -i color=c=black:s=256x256:r=10 -frames:v 1 -pix_fmt nv12 -c:v {enc} -f null -")
            {
                UseShellExecute = false,
                CreateNoWindow = true,
                RedirectStandardError = true,
                RedirectStandardOutput = true
            };
            using var p = Process.Start(psi);
            if (p == null) return false;
            p.WaitForExit(3500);
            return p.ExitCode == 0;
        }
        catch
        {
            return false;
        }
    }

    public static async Task StreamAsync(HttpListenerResponse resp, int displayIdx, int srcW, int srcH, int maxW, int fps, int bitrateKbps, CancellationToken ct)
    {
        var ff = FindFfmpeg();
        if (ff == null)
        {
            resp.StatusCode = 501;
            return;
        }

        int dstW = srcW <= maxW ? srcW : maxW;
        int dstH = Math.Max(2, (int)Math.Round(srcH * (dstW / (double)srcW)));
        dstW = Math.Max(320, dstW & ~1);
        dstH = Math.Max(180, dstH & ~1);
        fps = Math.Clamp(fps, 10, 60);
        bitrateKbps = Math.Clamp(bitrateKbps, 250, 6000);
        int maxrate = (int)(bitrateKbps * 1.35);
        int bufsize = Math.Max(250, bitrateKbps / 2);
        int gop = fps * 3 / 4;

        string enc = DetectBestEncoder();
        string pixFmt = enc == "libx264" ? "yuv420p" : "nv12";
        string encArgs = enc switch
        {
            "h264_amf" => $"-c:v h264_amf -usage ultralowlatency -quality speed -profile:v constrained_baseline -rc vbr_latency -bf 0 -g {gop} -b:v {bitrateKbps}k -maxrate {maxrate}k -bufsize {bufsize}k",
            "h264_nvenc" => $"-c:v h264_nvenc -preset p1 -tune ull -profile:v baseline -rc vbr -bf 0 -g {gop} -b:v {bitrateKbps}k -maxrate {maxrate}k -bufsize {bufsize}k",
            "h264_qsv" => $"-c:v h264_qsv -preset veryfast -profile:v baseline -bf 0 -g {gop} -b:v {bitrateKbps}k -maxrate {maxrate}k -bufsize {bufsize}k",
            _ => $"-c:v libx264 -preset ultrafast -tune zerolatency -profile:v baseline -bf 0 -g {gop} -b:v {bitrateKbps}k -maxrate {maxrate}k -bufsize {bufsize}k"
        };

        // 使用 DXGI ddagrab 硬件桌面复制抓取屏幕（自带硬件光标且自动穿透 WDA_EXCLUDEFROMCAPTURE 隐私黑屏）
        string filter = $"ddagrab=output_idx={displayIdx}:framerate={fps}:draw_mouse=1,hwdownload,format=bgra,scale={dstW}:{dstH}:flags=fast_bilinear,format={pixFmt}";
        string args = $"-hide_banner -loglevel error -fflags nobuffer -flags low_delay -filter_complex \"{filter}\" {encArgs} -flush_packets 1 -f h264 pipe:1";

        bool headersSent = false;
        string? lastStderr = null;

        // 延迟至首帧真正产出时才提交 HTTP 200；若遇到瞬态 DXGI_ERROR_ACCESS_LOST (0x887a0026) 允许快速重拉一次，
        // 若仍无首帧则返回 HTTP 503 + 真实错误原因，绝不返回空 200 导致云端和前端无限空转
        for (int attempt = 0; attempt < 2 && !ct.IsCancellationRequested; attempt++)
        {
            // 启动新流前先释放同屏超限的旧流，绝不耗尽 Windows DXGI 4 路桌面复制上限
            List<ActiveStream>? evicted = null;
            lock (StreamsLock)
            {
                if (!ActiveByDisplay.TryGetValue(displayIdx, out var list))
                {
                    list = new List<ActiveStream>();
                    ActiveByDisplay[displayIdx] = list;
                }
                list.RemoveAll(s => { try { return s.Proc.HasExited; } catch { return true; } });
                while (list.Count >= MaxConcurrentPerDisplay)
                {
                    evicted ??= new List<ActiveStream>();
                    evicted.Add(list[0]);
                    list.RemoveAt(0);
                }
            }
            if (evicted != null)
            {
                foreach (var old in evicted)
                {
                    try { old.Cts.Cancel(); } catch { }
                    try { if (!old.Proc.HasExited) old.Proc.Kill(true); } catch { }
                }
                try { await Task.Delay(80, ct); } catch { return; }
            }

            var psi = new ProcessStartInfo(ff, args)
            {
                UseShellExecute = false,
                CreateNoWindow = true,
                RedirectStandardOutput = true,
                RedirectStandardError = true
            };

            using var proc = Process.Start(psi);
            if (proc == null)
            {
                lastStderr = "无法启动 ffmpeg 编码进程";
                break;
            }

            using var linkedCts = CancellationTokenSource.CreateLinkedTokenSource(ct);
            var streamEntry = new ActiveStream
            {
                Cts = linkedCts,
                Proc = proc,
                StartedTicks = Environment.TickCount64
            };
            lock (StreamsLock)
            {
                if (!ActiveByDisplay.TryGetValue(displayIdx, out var list))
                {
                    list = new List<ActiveStream>();
                    ActiveByDisplay[displayIdx] = list;
                }
                list.Add(streamEntry);
            }
            using var killReg = linkedCts.Token.Register(() =>
            {
                try { if (!proc.HasExited) proc.Kill(true); } catch { }
            });

            // 实时记录 stderr 到日志并保留首条有效报错（既防止缓冲区满阻塞，也便于定位 DXGI 错误）
            string? attemptErr = null;
            var stderrTask = Task.Run(async () =>
            {
                try
                {
                    while (true)
                    {
                        var line = await proc.StandardError.ReadLineAsync();
                        if (line == null) break;
                        if (!string.IsNullOrWhiteSpace(line))
                        {
                            if (attemptErr == null || line.Contains("887a0026", StringComparison.OrdinalIgnoreCase))
                            {
                                attemptErr = line.Trim();
                            }
                            Console.Error.WriteLine($"[H264Streamer d={displayIdx}] {line}");
                        }
                    }
                }
                catch { }
            });

            // Windows 静态桌面无像素变化时，DXGI ddagrab 会在 AcquireNextFrame 无限阻塞等待首帧；
            // 启动阶段触发极轻量的 0 像素相对鼠标事件即可唤醒 DWM 立刻吐出首帧（不移动光标、不干扰焦点）
            using var wakeCts = CancellationTokenSource.CreateLinkedTokenSource(linkedCts.Token);
            _ = Task.Run(async () =>
            {
                foreach (int delayMs in new[] { 150, 350, 650, 1200 })
                {
                    try { await Task.Delay(delayMs, wakeCts.Token); } catch { return; }
                    if (Volatile.Read(ref headersSent) || wakeCts.IsCancellationRequested || proc.HasExited) return;
                    try { mouse_event(MOUSEEVENTF_MOVE, 0, 0, 0, UIntPtr.Zero); } catch { }
                }
            });

            var sw = Stopwatch.StartNew();
            var stdout = proc.StandardOutput.BaseStream;
            var readBuf = new byte[65536];
            var pending = new MemoryStream(131072);
            byte[]? cachedSps = null;
            byte[]? cachedPps = null;
            var currentAu = new MemoryStream(131072);
            bool currentAuHasVcl = false;
            bool currentAuIsKey = false;
            uint seq = 0;

            async Task FlushAccessUnitAsync()
            {
                if (!currentAuHasVcl || currentAu.Length == 0)
                {
                    currentAu.SetLength(0);
                    currentAuHasVcl = false;
                    currentAuIsKey = false;
                    return;
                }

                byte[] auBytes;
                if (currentAuIsKey && cachedSps != null && cachedPps != null)
                {
                    // 确保每个 IDR 关键帧头部都带完整 SPS + PPS，前端 WebCodecs 随时可秒开或丢帧恢复
                    using var ms = new MemoryStream(cachedSps.Length + cachedPps.Length + (int)currentAu.Length);
                    ms.Write(cachedSps, 0, cachedSps.Length);
                    ms.Write(cachedPps, 0, cachedPps.Length);
                    currentAu.WriteTo(ms);
                    auBytes = ms.ToArray();
                }
                else
                {
                    auBytes = currentAu.ToArray();
                }

                currentAu.SetLength(0);
                currentAuHasVcl = false;
                bool isKey = currentAuIsKey;
                currentAuIsKey = false;

                // 构建 length(4B) + MV 包头(16B) + Annex-B 载荷
                int pktLen = 16 + auBytes.Length;
                var frameBuf = new byte[4 + pktLen];
                BinaryPrimitives.WriteUInt32BigEndian(frameBuf.AsSpan(0, 4), (uint)pktLen);
                frameBuf[4] = 0x4D; // 'M'
                frameBuf[5] = 0x56; // 'V'
                frameBuf[6] = isKey ? (byte)1 : (byte)0;
                frameBuf[7] = 1; // H.264 Annex-B
                BinaryPrimitives.WriteUInt32BigEndian(frameBuf.AsSpan(8, 4), ++seq);
                BinaryPrimitives.WriteUInt16BigEndian(frameBuf.AsSpan(12, 2), (ushort)dstW);
                BinaryPrimitives.WriteUInt16BigEndian(frameBuf.AsSpan(14, 2), (ushort)dstH);
                BinaryPrimitives.WriteUInt32BigEndian(frameBuf.AsSpan(16, 4), (uint)sw.ElapsedMilliseconds);
                Buffer.BlockCopy(auBytes, 0, frameBuf, 20, auBytes.Length);

                if (!Volatile.Read(ref headersSent))
                {
                    Volatile.Write(ref headersSent, true);
                    try { wakeCts.Cancel(); } catch { }
                    resp.StatusCode = 200;
                    resp.ContentType = "application/octet-stream";
                    resp.SendChunked = true;
                    resp.Headers["X-MeshPilot-Encoder"] = enc;
                    resp.Headers["X-MeshPilot-Width"] = dstW.ToString();
                    resp.Headers["X-MeshPilot-Height"] = dstH.ToString();
                }

                using var writeCts = CancellationTokenSource.CreateLinkedTokenSource(linkedCts.Token);
                writeCts.CancelAfter(5000);
                var outStream = resp.OutputStream;
                await outStream.WriteAsync(frameBuf, 0, frameBuf.Length, writeCts.Token);
                await outStream.FlushAsync(writeCts.Token);
            }

            async Task ProcessNalAsync(byte[] nal)
            {
                if (nal.Length < 5) return;
                int scLen = (nal[0] == 0 && nal[1] == 0 && nal[2] == 0 && nal[3] == 1) ? 4 : 3;
                int nalType = nal[scLen] & 0x1F;

                if (nalType == 9) // AUD：新帧分隔符
                {
                    if (currentAuHasVcl) await FlushAccessUnitAsync();
                    return;
                }
                if (nalType == 7) // SPS
                {
                    if (currentAuHasVcl) await FlushAccessUnitAsync();
                    cachedSps = nal;
                    return;
                }
                if (nalType == 8) // PPS
                {
                    cachedPps = nal;
                    return;
                }
                if (nalType == 6) // SEI
                {
                    return;
                }
                if (nalType == 5 || nalType == 1) // IDR 或 P-slice
                {
                    // 如果编码器未插 AUD，则遇到下一个 VCL 且首字节指示新帧（first_mb_in_slice == 0，即 MSB 为 1）时切分
                    if (currentAuHasVcl && (nal.Length > scLen + 1 && (nal[scLen + 1] & 0x80) != 0))
                    {
                        await FlushAccessUnitAsync();
                    }
                    currentAu.Write(nal, 0, nal.Length);
                    currentAuHasVcl = true;
                    if (nalType == 5) currentAuIsKey = true;
                }
            }

            try
            {
                while (!linkedCts.IsCancellationRequested && !proc.HasExited)
                {
                    using var readCts = CancellationTokenSource.CreateLinkedTokenSource(linkedCts.Token);
                    // 首帧严格限时 4.5s，避免 DXGI 挂死把客户端永久卡在连接中
                    readCts.CancelAfter(headersSent ? 10000 : 4500);
                    int n = await stdout.ReadAsync(readBuf, 0, readBuf.Length, readCts.Token);
                    if (n <= 0) break;
                    pending.Write(readBuf, 0, n);

                    byte[] buf = pending.GetBuffer();
                    int len = (int)pending.Length;
                    var starts = FindStartCodes(buf, len);
                    if (starts.Count >= 2)
                    {
                        for (int i = 0; i < starts.Count - 1; i++)
                        {
                            int s = starts[i];
                            int e = starts[i + 1];
                            var nal = new byte[e - s];
                            Buffer.BlockCopy(buf, s, nal, 0, nal.Length);
                            await ProcessNalAsync(nal);
                        }
                        int tailStart = starts[starts.Count - 1];
                        int tailLen = len - tailStart;
                        Buffer.BlockCopy(buf, tailStart, buf, 0, tailLen);
                        pending.SetLength(tailLen);
                    }
                    // 下帧的起始头已能确定上一帧完整，无需再等下一整个 NAL 到齐。
                    // 只预读头，不消费尾片；多切片的非首片仍归入当前帧。
                    if (currentAuHasVcl && starts.Count > 0 && pending.Length >= 5)
                    {
                        int sc = buf[2] == 1 ? 3 : 4;
                        int type = buf[sc] & 0x1F;
                        if (type is 7 or 9 ||
                            ((type is 1 or 5) && pending.Length > sc + 1 && (buf[sc + 1] & 0x80) != 0))
                            await FlushAccessUnitAsync();
                    }
                }
            }
            catch (OperationCanceledException) when (!linkedCts.IsCancellationRequested && !headersSent)
            {
                attemptErr ??= "DXGI H.264 首帧等待超时 (4.5s)";
            }
            catch { }
            finally
            {
                lock (StreamsLock)
                {
                    if (ActiveByDisplay.TryGetValue(displayIdx, out var list))
                    {
                        list.Remove(streamEntry);
                    }
                }
                try { if (!proc.HasExited) proc.Kill(true); } catch { }
            }

            if (headersSent)
            {
                return;
            }

            // 等待最多 150ms 让 stderr 日志刷完，以便拿到精确的 DXGI 错误码
            try { await Task.WhenAny(stderrTask, Task.Delay(150)); } catch { }
            if (!string.IsNullOrWhiteSpace(attemptErr))
            {
                lastStderr = attemptErr;
            }

            bool isTransientAccessLost = lastStderr != null &&
                lastStderr.Contains("887a0026", StringComparison.OrdinalIgnoreCase);
            if (attempt == 0 && isTransientAccessLost && !ct.IsCancellationRequested)
            {
                try { await Task.Delay(250, ct); } catch { return; }
                continue;
            }
            break;
        }

        if (!headersSent && !ct.IsCancellationRequested)
        {
            try
            {
                string reason = string.IsNullOrWhiteSpace(lastStderr)
                    ? "Windows DXGI H.264 首帧采集失败（可能处于锁屏/UAC/显示模式切换）"
                    : $"Windows DXGI H.264 采集失败: {lastStderr}";
                byte[] errBytes = JsonSerializer.SerializeToUtf8Bytes(new
                {
                    error = "h264_capture_failed",
                    message = reason
                });
                resp.StatusCode = 503;
                resp.ContentType = "application/json; charset=utf-8";
                resp.ContentLength64 = errBytes.Length;
                await resp.OutputStream.WriteAsync(errBytes, 0, errBytes.Length, ct);
            }
            catch { }
        }
    }

    private static List<int> FindStartCodes(byte[] buf, int len)
    {
        var list = new List<int>(16);
        int i = 0;
        while (i <= len - 4)
        {
            if (buf[i] == 0 && buf[i + 1] == 0)
            {
                if (buf[i + 2] == 1)
                {
                    list.Add(i);
                    i += 3;
                    continue;
                }
                if (buf[i + 2] == 0 && buf[i + 3] == 1)
                {
                    list.Add(i);
                    i += 4;
                    continue;
                }
            }
            i++;
        }
        return list;
    }
}
