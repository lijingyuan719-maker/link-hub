using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.Net;
using System.Runtime.InteropServices;
using System.Threading;
using System.Threading.Tasks;

namespace MeshPilotRdp;

/// <summary>
/// 零第三方依赖 Windows WASAPI 系统回环音频采集器 + 24kHz 单声道 IMA-ADPCM 4:1 压缩（仅 ~12 KB/s，静音零流量）
/// </summary>
internal static class AudioCapture
{
    private const int TargetSampleRate = 24000;
    private const int PacketSamples = 480; // 20ms @ 24kHz

    private static readonly int[] StepTable =
    {
        7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
        50, 55, 60, 66, 73, 80, 88, 97, 107, 118, 130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
        337, 371, 408, 449, 494, 544, 598, 658, 724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
        2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358, 5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
        15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767
    };

    private static readonly int[] IndexTable =
    {
        -1, -1, -1, -1, 2, 4, 6, 8,
        -1, -1, -1, -1, 2, 4, 6, 8
    };

    public static Task StreamAsync(HttpListenerResponse resp, CancellationToken ct)
    {
        // WASAPI COM 必须在独立 MTA 线程运行
        var tcs = new TaskCompletionSource<bool>();
        var thread = new Thread(() =>
        {
            try
            {
                RunWasapiLoop(resp, ct);
                tcs.TrySetResult(true);
            }
            catch (Exception ex)
            {
                tcs.TrySetException(ex);
            }
        });
        thread.IsBackground = true;
        thread.SetApartmentState(ApartmentState.MTA);
        thread.Start();
        return tcs.Task;
    }

    private static void RunWasapiLoop(HttpListenerResponse resp, CancellationToken ct)
    {
        var enumerator = (IMMDeviceEnumerator)new MMDeviceEnumeratorCom();
        int hr = enumerator.GetDefaultAudioEndpoint(0 /* eRender */, 0 /* eConsole */, out var device);
        if (hr != 0 || device == null)
        {
            resp.StatusCode = 503;
            return;
        }

        Guid iidAudioClient = new("1CB9AD4C-DBFA-4c32-B178-C2F568A703B2");
        hr = device.Activate(ref iidAudioClient, 23 /* CLSCTX_ALL */, IntPtr.Zero, out var audioClientObj);
        if (hr != 0 || audioClientObj is not IAudioClient audioClient)
        {
            resp.StatusCode = 503;
            return;
        }

        IntPtr mixFmtPtr = IntPtr.Zero;
        IAudioCaptureClient? captureClient = null;
        try
        {
            hr = audioClient.GetMixFormat(out mixFmtPtr);
            if (hr != 0 || mixFmtPtr == IntPtr.Zero)
            {
                resp.StatusCode = 503;
                return;
            }

            var fmt = Marshal.PtrToStructure<WAVEFORMATEX>(mixFmtPtr);
            int srcRate = Math.Max(8000, (int)fmt.nSamplesPerSec);
            int channels = Math.Max(1, (int)fmt.nChannels);
            int bitsPerSample = fmt.wBitsPerSample;
            bool isFloat = fmt.wFormatTag == 3 || (fmt.wFormatTag == 0xFFFE && bitsPerSample == 32);

            // AUDCLNT_SHAREMODE_SHARED = 0, AUDCLNT_STREAMFLAGS_LOOPBACK = 0x00020000
            hr = audioClient.Initialize(0, 0x00020000, 1_000_000 /* 100ms */, 0, mixFmtPtr, IntPtr.Zero);
            if (hr != 0)
            {
                resp.StatusCode = 503;
                return;
            }

            Guid iidCapture = new("C8ADBD64-E71E-48a0-A4DE-185C395CD317");
            hr = audioClient.GetService(ref iidCapture, out var capObj);
            if (hr != 0 || capObj is not IAudioCaptureClient cc)
            {
                resp.StatusCode = 503;
                return;
            }
            captureClient = cc;

            hr = audioClient.Start();
            if (hr != 0)
            {
                resp.StatusCode = 503;
                return;
            }

            resp.StatusCode = 200;
            resp.ContentType = "application/octet-stream";
            resp.SendChunked = true;
            var outStream = resp.OutputStream;
            // 立即发送 1 包极小静音就绪包，强制 HttpListener 立刻刷出 HTTP 200 响应头（即使当前系统无声也不阻塞）
            int initIdx = 0;
            byte[] readyPkt = EncodeImaAdpcmPacket(new short[16], ref initIdx);
            outStream.Write(readyPkt, 0, readyPkt.Length);
            outStream.Flush();

            var pcmAccum = new List<short>(PacketSamples * 2);
            double ratio = srcRate / (double)TargetSampleRate;
            double resamplePos = 0.0;
            int adpcmStepIndex = 0;

            while (!ct.IsCancellationRequested)
            {
                hr = captureClient.GetNextPacketSize(out uint packetFrames);
                if (hr != 0) break;
                if (packetFrames == 0)
                {
                    Thread.Sleep(10);
                    continue;
                }

                while (packetFrames > 0 && !ct.IsCancellationRequested)
                {
                    hr = captureClient.GetBuffer(out IntPtr dataPtr, out uint numFrames, out uint flags, out _, out _);
                    if (hr != 0) break;
                    try
                    {
                        bool silentFlag = (flags & 0x2) != 0; // AUDCLNT_BUFFERFLAGS_SILENT
                        if (!silentFlag && numFrames > 0 && dataPtr != IntPtr.Zero)
                        {
                            int nFrames = (int)numFrames;
                            var mono = new float[nFrames];
                            if (isFloat && bitsPerSample == 32)
                            {
                                var raw = new float[nFrames * channels];
                                Marshal.Copy(dataPtr, raw, 0, raw.Length);
                                for (int i = 0; i < nFrames; i++)
                                {
                                    float sum = 0f;
                                    int baseIdx = i * channels;
                                    for (int c = 0; c < channels; c++) sum += raw[baseIdx + c];
                                    mono[i] = sum / channels;
                                }
                            }
                            else if (bitsPerSample == 16)
                            {
                                var raw = new short[nFrames * channels];
                                Marshal.Copy(dataPtr, raw, 0, raw.Length);
                                for (int i = 0; i < nFrames; i++)
                                {
                                    float sum = 0f;
                                    int baseIdx = i * channels;
                                    for (int c = 0; c < channels; c++) sum += raw[baseIdx + c] / 32768f;
                                    mono[i] = sum / channels;
                                }
                            }

                            while (resamplePos < nFrames)
                            {
                                int idx0 = (int)resamplePos;
                                int idx1 = Math.Min(idx0 + 1, nFrames - 1);
                                double frac = resamplePos - idx0;
                                float sample = (float)(mono[idx0] * (1.0 - frac) + mono[idx1] * frac);
                                int s16 = (int)Math.Round(Math.Clamp(sample, -1f, 1f) * 32767f);
                                pcmAccum.Add((short)Math.Clamp(s16, -32768, 32767));
                                resamplePos += ratio;
                            }
                            resamplePos -= nFrames;
                        }
                    }
                    finally
                    {
                        captureClient.ReleaseBuffer(numFrames);
                    }

                    while (pcmAccum.Count >= PacketSamples)
                    {
                        var chunk = new short[PacketSamples];
                        pcmAccum.CopyTo(0, chunk, 0, PacketSamples);
                        pcmAccum.RemoveRange(0, PacketSamples);

                        // 静音门限：完全静音时不发送网络包，节省流量
                        long energy = 0;
                        for (int i = 0; i < chunk.Length; i++) energy += Math.Abs(chunk[i]);
                        if (energy / chunk.Length < 12) continue;

                        byte[] packet = EncodeImaAdpcmPacket(chunk, ref adpcmStepIndex);
                        outStream.Write(packet, 0, packet.Length);
                        outStream.Flush();
                    }

                    hr = captureClient.GetNextPacketSize(out packetFrames);
                    if (hr != 0) break;
                }
            }
        }
        catch { }
        finally
        {
            try { audioClient.Stop(); } catch { }
            if (mixFmtPtr != IntPtr.Zero) Marshal.FreeCoTaskMem(mixFmtPtr);
            if (captureClient != null) Marshal.ReleaseComObject(captureClient);
            Marshal.ReleaseComObject(audioClient);
            Marshal.ReleaseComObject(device);
            Marshal.ReleaseComObject(enumerator);
        }
    }

    private static byte[] EncodeImaAdpcmPacket(short[] samples, ref int stepIndex)
    {
        int n = samples.Length;
        int predictor = samples[0];
        int startIndex = Math.Clamp(stepIndex, 0, 88);
        int nibbleCount = n - 1;
        int dataBytes = (nibbleCount + 1) / 2;
        int pktLen = 12 + dataBytes;

        var buf = new byte[4 + pktLen];
        BinaryPrimitives.WriteUInt32BigEndian(buf.AsSpan(0, 4), (uint)pktLen);
        buf[4] = 0x4D; // 'M'
        buf[5] = 0x41; // 'A'
        buf[6] = 1;    // IMA-ADPCM
        buf[7] = 1;    // mono
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(8, 2), TargetSampleRate);
        BinaryPrimitives.WriteInt16BigEndian(buf.AsSpan(10, 2), (short)predictor);
        buf[12] = (byte)startIndex;
        buf[13] = 0;
        BinaryPrimitives.WriteUInt16BigEndian(buf.AsSpan(14, 2), (ushort)n);

        int idx = startIndex;
        int outPos = 16;
        for (int i = 1; i < n; i++)
        {
            int step = StepTable[idx];
            int diff = samples[i] - predictor;
            int code = 0;
            if (diff < 0)
            {
                code = 8;
                diff = -diff;
            }
            int vpdiff = step >> 3;
            if (diff >= step) { code |= 4; diff -= step; vpdiff += step; }
            step >>= 1;
            if (diff >= step) { code |= 2; diff -= step; vpdiff += step; }
            step >>= 1;
            if (diff >= step) { code |= 1; vpdiff += step; }

            if ((code & 8) != 0) predictor -= vpdiff;
            else predictor += vpdiff;
            predictor = Math.Clamp(predictor, -32768, 32767);

            idx = Math.Clamp(idx + IndexTable[code], 0, 88);

            int nibIdx = i - 1;
            if ((nibIdx & 1) == 0) buf[outPos + (nibIdx >> 1)] = (byte)(code & 0x0F);
            else buf[outPos + (nibIdx >> 1)] |= (byte)((code & 0x0F) << 4);
        }
        stepIndex = idx;
        return buf;
    }

    [StructLayout(LayoutKind.Sequential, Pack = 2)]
    private struct WAVEFORMATEX
    {
        public ushort wFormatTag;
        public ushort nChannels;
        public uint nSamplesPerSec;
        public uint nAvgBytesPerSec;
        public ushort nBlockAlign;
        public ushort wBitsPerSample;
        public ushort cbSize;
    }

    [ComImport, Guid("BCDE0395-E52F-467C-8E3D-C4579291692E")]
    private class MMDeviceEnumeratorCom { }

    [ComImport, Guid("A95664D2-9614-4F35-A746-DE8DB63617E6"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    private interface IMMDeviceEnumerator
    {
        int EnumAudioEndpoints(int dataFlow, int dwStateMask, out IntPtr ppDevices);
        int GetDefaultAudioEndpoint(int dataFlow, int role, out IMMDevice ppEndpoint);
    }

    [ComImport, Guid("D666063F-1587-4E43-81F1-B948E807363F"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    private interface IMMDevice
    {
        int Activate(ref Guid iid, int dwClsCtx, IntPtr pActivationParams, [MarshalAs(UnmanagedType.IUnknown)] out object ppInterface);
    }

    [ComImport, Guid("1CB9AD4C-DBFA-4c32-B178-C2F568A703B2"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    private interface IAudioClient
    {
        int Initialize(int shareMode, uint streamFlags, long hnsBufferDuration, long hnsPeriodicity, IntPtr pFormat, IntPtr audioSessionGuid);
        int GetBufferSize(out uint pNumBufferFrames);
        int GetStreamLatency(out long phnsLatency);
        int GetCurrentPadding(out uint pNumPaddingFrames);
        int IsFormatSupported(int shareMode, IntPtr pFormat, out IntPtr ppClosestMatch);
        int GetMixFormat(out IntPtr ppDeviceFormat);
        int GetDevicePeriod(out long phnsDefaultDevicePeriod, out long phnsMinimumDevicePeriod);
        int Start();
        int Stop();
        int Reset();
        int SetEventHandle(IntPtr eventHandle);
        int GetService(ref Guid riid, [MarshalAs(UnmanagedType.IUnknown)] out object ppv);
    }

    [ComImport, Guid("C8ADBD64-E71E-48a0-A4DE-185C395CD317"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    private interface IAudioCaptureClient
    {
        int GetBuffer(out IntPtr ppData, out uint pNumFramesToRead, out uint pdwFlags, out ulong pu64DevicePosition, out ulong pu64QPCPosition);
        int ReleaseBuffer(uint numFramesRead);
        int GetNextPacketSize(out uint pNumFramesInNextPacket);
    }
}
