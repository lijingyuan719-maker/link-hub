using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Net;
using System.Threading;
using System.Threading.Tasks;

namespace MeshPilotRdp;

/// <summary>
/// Windows DXGI (ddagrab) 硬件抓屏 + 硬件/极速 H.264 编码流媒体输出
/// 自动探测 h264_amf / h264_nvenc / h264_qsv / libx264，实时切分 Annex-B Access Unit 为 MV 二进制包
/// </summary>
internal static class H264Streamer
{
    private static string? _ffmpegPath;
    private static string? _detectedEncoder;
    private static readonly object DetectLock = new();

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
        int gop = Math.Clamp(fps * 2, 30, 120);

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
        string args = $"-hide_banner -loglevel error -fflags nobuffer -flags low_delay -filter_complex \"{filter}\" {encArgs} -f h264 pipe:1";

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
            resp.StatusCode = 500;
            return;
        }

        // 消费 stderr 防止缓冲区满阻塞
        _ = Task.Run(async () =>
        {
            try { await proc.StandardError.ReadToEndAsync(); } catch { }
        });

        resp.StatusCode = 200;
        resp.ContentType = "application/octet-stream";
        resp.SendChunked = true;
        resp.Headers["X-MeshPilot-Encoder"] = enc;
        resp.Headers["X-MeshPilot-Width"] = dstW.ToString();
        resp.Headers["X-MeshPilot-Height"] = dstH.ToString();

        var sw = Stopwatch.StartNew();
        var stdout = proc.StandardOutput.BaseStream;
        var outStream = resp.OutputStream;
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

            await outStream.WriteAsync(frameBuf, 0, frameBuf.Length, ct);
            await outStream.FlushAsync(ct);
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
            while (!ct.IsCancellationRequested && !proc.HasExited)
            {
                int n = await stdout.ReadAsync(readBuf, 0, readBuf.Length, ct);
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
            }
        }
        catch { }
        finally
        {
            try { if (!proc.HasExited) proc.Kill(true); } catch { }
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
