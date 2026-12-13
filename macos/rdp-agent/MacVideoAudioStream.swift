import Foundation
import CoreGraphics
import CoreMedia
import CoreVideo
import VideoToolbox
import ScreenCaptureKit
import AudioToolbox
import Darwin

// macOS 原生 ScreenCaptureKit (SCStream) + Apple Silicon VideoToolbox 硬件 H.264 视频流
// 以及原生 ScreenCaptureKit 系统音频回环 (24kHz 单声道 IMA-ADPCM 4:1，静音零流量)
// 零第三方依赖，完全兼容 Link 云端中枢与前端 WebCodecs 硬解协议 (MV / MA 二进制包)

private func writeAllSocket(_ fd: Int32, _ data: Data) -> Bool {
    return data.withUnsafeBytes { raw in
        guard let base = raw.baseAddress else { return true }
        var sent = 0
        while sent < data.count {
            let n = send(fd, base.advanced(by: sent), data.count - sent, 0)
            if n <= 0 {
                if n < 0 && errno == EINTR { continue }
                return false
            }
            sent += n
        }
        return true
    }
}

private func isSocketPeerClosed(_ fd: Int32) -> Bool {
    var pfd = pollfd(fd: fd, events: Int16(POLLIN | POLLHUP | POLLERR), revents: 0)
    let r = poll(&pfd, 1, 0)
    if r < 0 { return true }
    if (pfd.revents & Int16(POLLHUP | POLLERR | POLLNVAL)) != 0 { return true }
    if (pfd.revents & Int16(POLLIN)) != 0 {
        var b: UInt8 = 0
        let n = recv(fd, &b, 1, MSG_PEEK | MSG_DONTWAIT)
        if n == 0 { return true }
        if n < 0 && errno != EAGAIN && errno != EWOULDBLOCK { return true }
    }
    return false
}

private func appendUInt32BE(_ out: inout Data, _ v: UInt32) {
    var be = v.bigEndian
    withUnsafeBytes(of: &be) { out.append(contentsOf: $0) }
}

private func appendUInt16BE(_ out: inout Data, _ v: UInt16) {
    var be = v.bigEndian
    withUnsafeBytes(of: &be) { out.append(contentsOf: $0) }
}

private func appendInt16BE(_ out: inout Data, _ v: Int16) {
    var be = v.bigEndian
    withUnsafeBytes(of: &be) { out.append(contentsOf: $0) }
}

private func configureStreamSocket(_ fd: Int32) {
    var one: Int32 = 1
    setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
    setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &one, socklen_t(MemoryLayout<Int32>.size))
    var tv = timeval(tv_sec: 10, tv_usec: 0)
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
}

// ==================== 1. 原生 VideoToolbox 硬件 H.264 视频流 ====================

final class MacH264StreamSession: NSObject, SCStreamOutput, SCStreamDelegate {
    private let fd: Int32
    private let dstW: Int
    private let dstH: Int
    private let fps: Int
    private let bitrateKbps: Int

    private let writeLock = NSLock()
    private let encodeQueue = DispatchQueue(label: "link.rdp.h264.encode", qos: .userInteractive)
    private let stopSema = DispatchSemaphore(value: 0)

    private var vtSession: VTCompressionSession?
    private var stream: SCStream?
    private var closed = false
    private var seq: UInt32 = 0
    private var frameCount: Int64 = 0
    private let startTime = DispatchTime.now().uptimeNanoseconds

    init(fd: Int32, dstW: Int, dstH: Int, fps: Int, bitrateKbps: Int) {
        self.fd = fd
        self.dstW = dstW
        self.dstH = dstH
        self.fps = fps
        self.bitrateKbps = bitrateKbps
        super.init()
    }

    private func markClosed() {
        writeLock.lock()
        let wasClosed = closed
        closed = true
        writeLock.unlock()
        if !wasClosed {
            stopSema.signal()
        }
    }

    private func isClosed() -> Bool {
        writeLock.lock()
        let c = closed
        writeLock.unlock()
        return c
    }

    private func setupEncoder() -> Bool {
        let encoderSpec: [CFString: Any] = [
            kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder: kCFBooleanTrue!
        ]
        var sessionOut: VTCompressionSession?
        let selfPtr = Unmanaged.passUnretained(self).toOpaque()
        let cb: VTCompressionOutputCallback = { outputRefCon, _, status, _, sampleBuffer in
            guard status == noErr,
                  let refCon = outputRefCon,
                  let sb = sampleBuffer else { return }
            let me = Unmanaged<MacH264StreamSession>.fromOpaque(refCon).takeUnretainedValue()
            me.handleEncodedSampleBuffer(sb)
        }

        let status = VTCompressionSessionCreate(
            allocator: kCFAllocatorDefault,
            width: Int32(dstW),
            height: Int32(dstH),
            codecType: kCMVideoCodecType_H264,
            encoderSpecification: encoderSpec as CFDictionary,
            imageBufferAttributes: nil,
            compressedDataAllocator: nil,
            outputCallback: cb,
            refcon: selfPtr,
            compressionSessionOut: &sessionOut
        )
        guard status == noErr, let sess = sessionOut else {
            fputs("[LinkRDP] VTCompressionSessionCreate 失败: \(status)\n", stderr)
            return false
        }

        // 弱网丢帧后尽早恢复参考链，静止桌面同时按时间限制刷新间隔。
        let gop = max(1, fps * 3 / 4)
        let avgBitrate = bitrateKbps * 1000
        let maxBytesPerSec = Int(Double(bitrateKbps) * 1.35 * 1000.0 / 8.0)

        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_Baseline_AutoLevel)
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_MaxFrameDelayCount, value: NSNumber(value: 1))
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: fps))
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: gop))
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, value: NSNumber(value: 0.75))
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: avgBitrate))
        VTSessionSetProperty(sess, key: kVTCompressionPropertyKey_DataRateLimits, value: [NSNumber(value: maxBytesPerSec), NSNumber(value: 1)] as CFArray)

        VTCompressionSessionPrepareToEncodeFrames(sess)
        self.vtSession = sess
        return true
    }

    func run(display: SCDisplay) {
        guard setupEncoder() else {
            let errHdr = "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = writeAllSocket(fd, Data(errHdr.utf8))
            return
        }

        configureStreamSocket(fd)

        let filter = SCContentFilter(display: display, excludingWindows: [])
        let cfg = SCStreamConfiguration()
        cfg.width = dstW
        cfg.height = dstH
        cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
        cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(fps))
        cfg.queueDepth = 3
        cfg.showsCursor = true
        cfg.scalesToFit = true

        let scStream = SCStream(filter: filter, configuration: cfg, delegate: self)
        self.stream = scStream

        do {
            try scStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: encodeQueue)
        } catch {
            fputs("[LinkRDP] SCStream addStreamOutput 失败: \(error)\n", stderr)
            teardown()
            let errHdr = "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = writeAllSocket(fd, Data(errHdr.utf8))
            return
        }

        let startSema = DispatchSemaphore(value: 0)
        var startErr: Error?
        scStream.startCapture { err in
            startErr = err
            startSema.signal()
        }
        _ = startSema.wait(timeout: .now() + 6.0)
        if let err = startErr {
            fputs("[LinkRDP] SCStream startCapture 失败: \(err)\n", stderr)
            teardown()
            let errHdr = "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = writeAllSocket(fd, Data(errHdr.utf8))
            return
        }

        // 流已就绪，立刻发送 HTTP 200 响应头（流式透传，关闭时自然结束）
        let header =
            "HTTP/1.1 200 OK\r\n" +
            "Content-Type: application/octet-stream\r\n" +
            "X-MeshPilot-Encoder: videotoolbox\r\n" +
            "X-MeshPilot-Width: \(dstW)\r\n" +
            "X-MeshPilot-Height: \(dstH)\r\n" +
            "Connection: close\r\n\r\n"
        if !writeAllSocket(fd, Data(header.utf8)) {
            teardown()
            return
        }

        // 轮询客户端连接存活（即使桌面完全静止无新帧，客户端断开后 250ms 内立即释放抓屏资源）
        while !isClosed() {
            if stopSema.wait(timeout: .now() + 0.25) == .success {
                break
            }
            if isSocketPeerClosed(fd) {
                markClosed()
                break
            }
        }
        teardown()
    }

    private func teardown() {
        markClosed()
        if let scStream = stream {
            stream = nil
            let s = DispatchSemaphore(value: 0)
            scStream.stopCapture { _ in s.signal() }
            _ = s.wait(timeout: .now() + 2.0)
        }
        encodeQueue.sync {
            if let sess = self.vtSession {
                VTCompressionSessionInvalidate(sess)
                self.vtSession = nil
            }
        }
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        markClosed()
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen, !isClosed() else { return }
        guard CMSampleBufferIsValid(sampleBuffer) else { return }

        // 跳过非完整帧（例如空闲态状态通知包）
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let first = attachments.first,
           let statusRaw = first[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw),
           status != .complete {
            return
        }

        guard let pixelBuffer = CMSampleBufferGetImageBuffer(sampleBuffer),
              let sess = vtSession else { return }

        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        let dur = CMTime(value: 1, timescale: CMTimeScale(fps))
        var frameProps: CFDictionary? = nil
        if frameCount == 0 {
            frameProps = [kVTEncodeFrameOptionKey_ForceKeyFrame: kCFBooleanTrue!] as CFDictionary
        }
        frameCount += 1

        var flags: VTEncodeInfoFlags = []
        VTCompressionSessionEncodeFrame(
            sess,
            imageBuffer: pixelBuffer,
            presentationTimeStamp: pts,
            duration: dur,
            frameProperties: frameProps,
            sourceFrameRefcon: nil,
            infoFlagsOut: &flags
        )
    }

    private func handleEncodedSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        guard !isClosed(), CMSampleBufferDataIsReady(sampleBuffer) else { return }

        var isKey = true
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[CFString: Any]],
           let first = attachments.first,
           let notSync = first[kCMSampleAttachmentKey_NotSync] as? Bool,
           notSync {
            isKey = false
        }

        var annexB = Data(capacity: 32768)
        let startCode: [UInt8] = [0x00, 0x00, 0x00, 0x01]

        // 每个关键帧头部强制注入完整 SPS + PPS，保证 WebCodecs 随时秒开与弱网丢帧自愈
        if isKey, let fmt = CMSampleBufferGetFormatDescription(sampleBuffer) {
            var psCount: Int = 0
            var nalHeaderLen: Int32 = 4
            CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                fmt,
                parameterSetIndex: 0,
                parameterSetPointerOut: nil,
                parameterSetSizeOut: nil,
                parameterSetCountOut: &psCount,
                nalUnitHeaderLengthOut: &nalHeaderLen
            )
            for idx in 0..<psCount {
                var ptr: UnsafePointer<UInt8>?
                var size: Int = 0
                let st = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                    fmt,
                    parameterSetIndex: idx,
                    parameterSetPointerOut: &ptr,
                    parameterSetSizeOut: &size,
                    parameterSetCountOut: nil,
                    nalUnitHeaderLengthOut: nil
                )
                if st == noErr, let p = ptr, size > 0 {
                    annexB.append(contentsOf: startCode)
                    annexB.append(p, count: size)
                }
            }
        }

        // 将 AVCC 4字节长度前缀转换为标准 Annex-B 00 00 00 01 NAL 序列
        guard let blockBuf = CMSampleBufferGetDataBuffer(sampleBuffer) else { return }
        var totalLen: Int = 0
        var dataPtr: UnsafeMutablePointer<Int8>?
        guard CMBlockBufferGetDataPointer(blockBuf, atOffset: 0, lengthAtOffsetOut: nil, totalLengthOut: &totalLen, dataPointerOut: &dataPtr) == kCMBlockBufferNoErr,
              let basePtr = dataPtr, totalLen > 4 else { return }

        var offset = 0
        while offset + 4 <= totalLen {
            var nalLenBE: UInt32 = 0
            memcpy(&nalLenBE, basePtr.advanced(by: offset), 4)
            let nalLen = Int(UInt32(bigEndian: nalLenBE))
            offset += 4
            if nalLen <= 0 || offset + nalLen > totalLen { break }
            annexB.append(contentsOf: startCode)
            basePtr.advanced(by: offset).withMemoryRebound(to: UInt8.self, capacity: nalLen) { u8 in
                annexB.append(u8, count: nalLen)
            }
            offset += nalLen
        }

        guard !annexB.isEmpty else { return }

        writeLock.lock()
        if closed {
            writeLock.unlock()
            return
        }
        seq &+= 1
        let curSeq = seq
        let elapsedMs = UInt32(min(UInt64(UInt32.max), (DispatchTime.now().uptimeNanoseconds - startTime) / 1_000_000))

        let pktLen = UInt32(16 + annexB.count)
        var frame = Data(capacity: 20 + annexB.count)
        appendUInt32BE(&frame, pktLen)
        frame.append(0x4D) // 'M'
        frame.append(0x56) // 'V'
        frame.append(isKey ? 1 : 0)
        frame.append(1)    // H.264 Annex-B
        appendUInt32BE(&frame, curSeq)
        appendUInt16BE(&frame, UInt16(dstW))
        appendUInt16BE(&frame, UInt16(dstH))
        appendUInt32BE(&frame, elapsedMs)
        frame.append(annexB)

        let ok = writeAllSocket(fd, frame)
        if !ok {
            closed = true
            writeLock.unlock()
            stopSema.signal()
            return
        }
        writeLock.unlock()
    }
}

// ==================== 2. 原生 ScreenCaptureKit 系统音频回环 (24kHz IMA-ADPCM) ====================

final class MacAudioStreamSession: NSObject, SCStreamOutput, SCStreamDelegate {
    private static let targetSampleRate: UInt16 = 24000
    private static let packetSamples = 480 // 20ms @ 24kHz
    private static let stepTable: [Int] = [
        7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
        50, 55, 60, 66, 73, 80, 88, 97, 107, 118, 130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
        337, 371, 408, 449, 494, 544, 598, 658, 724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
        2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358, 5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
        15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767
    ]
    private static let indexTable: [Int] = [
        -1, -1, -1, -1, 2, 4, 6, 8,
        -1, -1, -1, -1, 2, 4, 6, 8
    ]

    private let fd: Int32
    private let writeLock = NSLock()
    private let audioQueue = DispatchQueue(label: "link.rdp.audio.capture", qos: .userInitiated)
    private let stopSema = DispatchSemaphore(value: 0)

    private var stream: SCStream?
    private var closed = false
    private var pcmRing: [Int16] = []
    private var stepIndex = 0
    private var silentPackets = 0

    init(fd: Int32) {
        self.fd = fd
        super.init()
    }

    private func markClosed() {
        writeLock.lock()
        let wasClosed = closed
        closed = true
        writeLock.unlock()
        if !wasClosed { stopSema.signal() }
    }

    private func isClosed() -> Bool {
        writeLock.lock()
        let c = closed
        writeLock.unlock()
        return c
    }

    func run(display: SCDisplay) {
        configureStreamSocket(fd)

        let filter = SCContentFilter(display: display, excludingWindows: [])
        let cfg = SCStreamConfiguration()
        // 最小化视频占位开销，仅采集系统回环音频
        cfg.width = 2
        cfg.height = 2
        cfg.minimumFrameInterval = CMTime(value: 1, timescale: 1)
        cfg.capturesAudio = true
        cfg.excludesCurrentProcessAudio = true
        cfg.sampleRate = Int(Self.targetSampleRate)
        cfg.channelCount = 1

        let scStream = SCStream(filter: filter, configuration: cfg, delegate: self)
        self.stream = scStream

        do {
            try scStream.addStreamOutput(self, type: .audio, sampleHandlerQueue: audioQueue)
        } catch {
            fputs("[LinkRDP] SCStream audio addStreamOutput 失败: \(error)\n", stderr)
            let errHdr = "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = writeAllSocket(fd, Data(errHdr.utf8))
            return
        }

        let startSema = DispatchSemaphore(value: 0)
        var startErr: Error?
        scStream.startCapture { err in
            startErr = err
            startSema.signal()
        }
        _ = startSema.wait(timeout: .now() + 6.0)
        if let err = startErr {
            fputs("[LinkRDP] SCStream audio startCapture 失败: \(err)\n", stderr)
            let errHdr = "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
            _ = writeAllSocket(fd, Data(errHdr.utf8))
            return
        }

        // 立即冲刷 HTTP 200 头 + 1 个极小就绪静音包，防止静音时客户端连接超时
        let header =
            "HTTP/1.1 200 OK\r\n" +
            "Content-Type: application/octet-stream\r\n" +
            "Connection: close\r\n\r\n"
        var initPayload = Data(header.utf8)
        var tmpIdx = 0
        initPayload.append(Self.encodeImaAdpcmPacket([Int16](repeating: 0, count: 16), stepIndex: &tmpIdx))
        if !writeAllSocket(fd, initPayload) {
            teardown()
            return
        }

        while !isClosed() {
            if stopSema.wait(timeout: .now() + 0.25) == .success {
                break
            }
            if isSocketPeerClosed(fd) {
                markClosed()
                break
            }
        }
        teardown()
    }

    private func teardown() {
        markClosed()
        if let scStream = stream {
            stream = nil
            let s = DispatchSemaphore(value: 0)
            scStream.stopCapture { _ in s.signal() }
            _ = s.wait(timeout: .now() + 2.0)
        }
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        markClosed()
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .audio, !isClosed(), CMSampleBufferIsValid(sampleBuffer) else { return }
        guard let fmtDesc = CMSampleBufferGetFormatDescription(sampleBuffer),
              let asbdPtr = CMAudioFormatDescriptionGetStreamBasicDescription(fmtDesc) else { return }
        let asbd = asbdPtr.pointee
        let numFrames = CMSampleBufferGetNumSamples(sampleBuffer)
        if numFrames <= 0 { return }

        var blockBuffer: CMBlockBuffer?
        let ablSize = MemoryLayout<AudioBufferList>.size + MemoryLayout<AudioBuffer>.size * max(0, Int(asbd.mChannelsPerFrame) - 1)
        let ablRaw = UnsafeMutableRawPointer.allocate(byteCount: ablSize, alignment: MemoryLayout<AudioBufferList>.alignment)
        defer { ablRaw.deallocate() }
        let ablPtr = ablRaw.bindMemory(to: AudioBufferList.self, capacity: 1)

        let st = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: nil,
            bufferListOut: ablPtr,
            bufferListSize: ablSize,
            blockBufferAllocator: nil,
            blockBufferMemoryAllocator: nil,
            flags: kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
            blockBufferOut: &blockBuffer
        )
        guard st == noErr else { return }

        let isFloat = (asbd.mFormatFlags & kAudioFormatFlagIsFloat) != 0
        let isNonInterleaved = (asbd.mFormatFlags & kAudioFormatFlagIsNonInterleaved) != 0
        let channels = max(1, Int(asbd.mChannelsPerFrame))
        let srcRate = max(8000.0, asbd.mSampleRate)
        let ratio = srcRate / Double(Self.targetSampleRate)

        let buffers = UnsafeMutableAudioBufferListPointer(ablPtr)
        guard let firstBuf = buffers.first, let rawData = firstBuf.mData, firstBuf.mDataByteSize > 0 else { return }

        var monoFloat = [Float](repeating: 0, count: numFrames)
        if isFloat {
            if isNonInterleaved {
                let bCount = min(channels, buffers.count)
                for ch in 0..<bCount {
                    guard let mData = buffers[ch].mData else { continue }
                    let n = min(numFrames, Int(buffers[ch].mDataByteSize) / MemoryLayout<Float>.size)
                    let fptr = mData.assumingMemoryBound(to: Float.self)
                    for i in 0..<n { monoFloat[i] += fptr[i] }
                }
                if bCount > 1 {
                    let inv = 1.0 / Float(bCount)
                    for i in 0..<numFrames { monoFloat[i] *= inv }
                }
            } else {
                let fptr = rawData.assumingMemoryBound(to: Float.self)
                let avail = Int(firstBuf.mDataByteSize) / (MemoryLayout<Float>.size * channels)
                let n = min(numFrames, avail)
                for i in 0..<n {
                    var sum: Float = 0
                    for ch in 0..<channels { sum += fptr[i * channels + ch] }
                    monoFloat[i] = sum / Float(channels)
                }
            }
        } else {
            // 16-bit Signed Int PCM 兜底
            let iptr = rawData.assumingMemoryBound(to: Int16.self)
            let avail = Int(firstBuf.mDataByteSize) / (MemoryLayout<Int16>.size * channels)
            let n = min(numFrames, avail)
            for i in 0..<n {
                var sum: Float = 0
                for ch in 0..<channels { sum += Float(iptr[i * channels + ch]) / 32768.0 }
                monoFloat[i] = sum / Float(channels)
            }
        }

        // 若采样率非 24kHz 则线性重采样至 24kHz
        if abs(ratio - 1.0) < 0.01 {
            for f in monoFloat {
                let clamped = max(-1.0, min(1.0, f))
                pcmRing.append(Int16(clamped * 32767.0))
            }
        } else {
            let outCount = max(1, Int(Double(monoFloat.count) / ratio))
            for i in 0..<outCount {
                let pos = Double(i) * ratio
                let idx = min(monoFloat.count - 1, Int(pos))
                let nextIdx = min(monoFloat.count - 1, idx + 1)
                let frac = Float(pos - Double(idx))
                let s = monoFloat[idx] * (1.0 - frac) + monoFloat[nextIdx] * frac
                pcmRing.append(Int16(max(-1.0, min(1.0, s)) * 32767.0))
            }
        }

        while pcmRing.count >= Self.packetSamples {
            let chunk = Array(pcmRing[0..<Self.packetSamples])
            pcmRing.removeFirst(Self.packetSamples)

            var peak: Int32 = 0
            for s in chunk {
                let a = abs(Int32(s))
                if a > peak { peak = a }
            }
            if peak < 18 {
                silentPackets += 1
                // 连续静音超过 60ms 后静默零流量（不发送空包）
                if silentPackets > 3 { continue }
            } else {
                silentPackets = 0
            }

            let pkt = Self.encodeImaAdpcmPacket(chunk, stepIndex: &stepIndex)
            writeLock.lock()
            let dead = closed
            if !dead && !writeAllSocket(fd, pkt) {
                closed = true
                writeLock.unlock()
                stopSema.signal()
                return
            }
            writeLock.unlock()
            if dead { return }
        }
    }

    private static func encodeImaAdpcmPacket(_ samples: [Int16], stepIndex: inout Int) -> Data {
        let n = samples.count
        var predictor = Int(samples[0])
        let startIndex = max(0, min(88, stepIndex))
        let nibbleCount = max(0, n - 1)
        let dataBytes = (nibbleCount + 1) / 2
        let pktLen = UInt32(12 + dataBytes)

        var buf = Data(capacity: 4 + Int(pktLen))
        appendUInt32BE(&buf, pktLen)
        buf.append(0x4D) // 'M'
        buf.append(0x41) // 'A'
        buf.append(1)    // IMA-ADPCM
        buf.append(1)    // mono
        appendUInt16BE(&buf, targetSampleRate)
        appendInt16BE(&buf, Int16(predictor))
        buf.append(UInt8(startIndex))
        buf.append(0)
        appendUInt16BE(&buf, UInt16(n))

        var nibBytes = [UInt8](repeating: 0, count: dataBytes)
        var idx = startIndex
        for i in 1..<n {
            var step = stepTable[idx]
            var diff = Int(samples[i]) - predictor
            var code = 0
            if diff < 0 {
                code = 8
                diff = -diff
            }
            var vpdiff = step >> 3
            if diff >= step { code |= 4; diff -= step; vpdiff += step }
            step >>= 1
            if diff >= step { code |= 2; diff -= step; vpdiff += step }
            step >>= 1
            if diff >= step { code |= 1; vpdiff += step }

            if (code & 8) != 0 { predictor -= vpdiff } else { predictor += vpdiff }
            predictor = max(-32768, min(32767, predictor))
            idx = max(0, min(88, idx + indexTable[code]))

            let nibIdx = i - 1
            if (nibIdx & 1) == 0 {
                nibBytes[nibIdx >> 1] = UInt8(code & 0x0F)
            } else {
                nibBytes[nibIdx >> 1] |= UInt8((code & 0x0F) << 4)
            }
        }
        stepIndex = idx
        buf.append(contentsOf: nibBytes)
        return buf
    }
}

// 辅助：查找目标显示器（主显示器排第 0 位，与 /rdp/info 顺序一致）
func resolveSCDisplay(displayIdx: Int) -> SCDisplay? {
    let sema = DispatchSemaphore(value: 0)
    var found: SCDisplay?
    Task {
        defer { sema.signal() }
        do {
            let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
            let mainId = CGMainDisplayID()
            let displays = content.displays.sorted { a, b in
                if a.displayID == mainId { return true }
                if b.displayID == mainId { return false }
                return a.frame.origin.x < b.frame.origin.x
            }
            guard !displays.isEmpty else { return }
            let idx = max(0, min(displays.count - 1, displayIdx))
            found = displays[idx]
        } catch {
            fputs("[LinkRDP] resolveSCDisplay 失败: \(error)\n", stderr)
        }
    }
    _ = sema.wait(timeout: .now() + 5.0)
    return found
}
