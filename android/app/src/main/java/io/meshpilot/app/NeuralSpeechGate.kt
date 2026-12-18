package io.meshpilot.app

import android.content.res.AssetManager
import android.media.audiofx.AcousticEchoCanceler
import android.media.audiofx.NoiseSuppressor
import android.util.Log
import com.k2fsa.sherpa.onnx.OfflineSpeechDenoiserGtcrnModelConfig
import com.k2fsa.sherpa.onnx.OfflineSpeechDenoiserModelConfig
import com.k2fsa.sherpa.onnx.OnlineSpeechDenoiser
import com.k2fsa.sherpa.onnx.OnlineSpeechDenoiserConfig
import com.k2fsa.sherpa.onnx.SileroVadModelConfig
import com.k2fsa.sherpa.onnx.Vad
import com.k2fsa.sherpa.onnx.VadModelConfig
import kotlin.math.sqrt

// 离线神经语音前置门控：硬件降噪/回声消除 + GTCRN 神经语音增强 + Silero VAD v5 人声检测。
// 1. 嘈杂环境下先经 GTCRN 压掉车声、风噪、空调与背景轰鸣，再交 Silero VAD v5 判定真实人声与停顿；
// 2. 彻底替代容易在噪声下录满 18 秒的纯音量能量法，说完 ~1 秒干脆停麦；
// 3. 全程未检测到真实人声时在本地直接拦截，不上传云端、不触发大模型。
class NeuralSpeechGate private constructor(
    private val denoiser: OnlineSpeechDenoiser,
    private val vad: Vad
) {
    data class FrameDecision(
        val isSpeech: Boolean,
        val denoisedRms: Double,
        val completedSegmentSamples: Int
    )

    class HardwareEffectsHandle(
        private val ns: NoiseSuppressor?,
        private val aec: AcousticEchoCanceler?
    ) {
        fun release() {
            try {
                ns?.release()
            } catch (_: Exception) {
            }
            try {
                aec?.release()
            } catch (_: Exception) {
            }
        }
    }

    private val lock = Any()
    @Volatile
    private var released = false
    private val vadCarry = FloatArray(4096)
    private var vadCarryLen = 0

    fun reset() {
        synchronized(lock) {
            if (released) return
            vadCarryLen = 0
            try {
                denoiser.reset()
            } catch (_: Exception) {
            }
            try {
                vad.reset()
                vad.clear()
            } catch (_: Exception) {
            }
        }
    }

    fun processPcm(pcm: ShortArray, count: Int): FrameDecision {
        if (count <= 0 || released) {
            return FrameDecision(isSpeech = false, denoisedRms = 0.0, completedSegmentSamples = 0)
        }
        val floatIn = FloatArray(count)
        for (i in 0 until count) {
            floatIn[i] = pcm[i] / 32768.0f
        }
        synchronized(lock) {
            if (released) {
                return FrameDecision(isSpeech = false, denoisedRms = 0.0, completedSegmentSamples = 0)
            }
            val enhanced = denoiser.run(floatIn, SAMPLE_RATE).samples
            var sumSq = 0.0
            for (v in enhanced) {
                sumSq += v.toDouble() * v.toDouble()
            }
            val denoisedRms = if (enhanced.isNotEmpty()) sqrt(sumSq / enhanced.size.toDouble()) * 32768.0 else 0.0

            // 拼接到 512 采样点（32ms）对齐滑窗喂给 Silero VAD v5
            var offset = 0
            while (offset < enhanced.size) {
                val space = vadCarry.size - vadCarryLen
                val take = minOf(space, enhanced.size - offset)
                System.arraycopy(enhanced, offset, vadCarry, vadCarryLen, take)
                vadCarryLen += take
                offset += take

                while (vadCarryLen >= VAD_WINDOW) {
                    val block = vadCarry.copyOfRange(0, VAD_WINDOW)
                    vad.acceptWaveform(block)
                    val remain = vadCarryLen - VAD_WINDOW
                    if (remain > 0) {
                        System.arraycopy(vadCarry, VAD_WINDOW, vadCarry, 0, remain)
                    }
                    vadCarryLen = remain
                }
            }

            var completed = 0
            while (!vad.empty()) {
                completed += vad.front().samples.size
                vad.pop()
            }
            val speaking = vad.isSpeechDetected()
            return FrameDecision(
                isSpeech = speaking,
                denoisedRms = denoisedRms,
                completedSegmentSamples = completed
            )
        }
    }

    fun release() {
        synchronized(lock) {
            if (released) return
            released = true
            try {
                vad.release()
            } catch (_: Exception) {
            }
            try {
                denoiser.release()
            } catch (_: Exception) {
            }
        }
    }

    companion object {
        private const val TAG = "LinkNeuralSpeechGate"
        const val SAMPLE_RATE = 16000
        const val VAD_WINDOW = 512 // 32ms @ 16kHz（同时整除 GTCRN 帧移 256 与 Silero VAD v5 窗长 512）

        fun create(assets: AssetManager): NeuralSpeechGate {
            val denoiserCfg = OnlineSpeechDenoiserConfig(
                model = OfflineSpeechDenoiserModelConfig(
                    gtcrn = OfflineSpeechDenoiserGtcrnModelConfig(model = "vad/gtcrn_simple.onnx"),
                    numThreads = 2,
                    debug = false,
                    provider = "cpu"
                )
            )
            val denoiser = OnlineSpeechDenoiser(assets, denoiserCfg)

            val vadCfg = VadModelConfig(
                sileroVadModelConfig = SileroVadModelConfig(
                    model = "vad/silero_vad_v5.onnx",
                    threshold = 0.48f,
                    minSilenceDuration = 0.85f,
                    minSpeechDuration = 0.22f,
                    windowSize = VAD_WINDOW,
                    maxSpeechDuration = 20.0f
                ),
                sampleRate = SAMPLE_RATE,
                numThreads = 1,
                provider = "cpu",
                debug = false
            )
            val vad = Vad(assets, vadCfg)
            Log.i(TAG, "离线神经语音门控已就绪（GTCRN 降噪 + Silero VAD v5）")
            return NeuralSpeechGate(denoiser, vad)
        }

        fun attachHardwareEffects(audioSessionId: Int): HardwareEffectsHandle {
            var ns: NoiseSuppressor? = null
            var aec: AcousticEchoCanceler? = null
            try {
                if (NoiseSuppressor.isAvailable()) {
                    ns = NoiseSuppressor.create(audioSessionId)?.apply { enabled = true }
                }
            } catch (e: Exception) {
                Log.w(TAG, "启用硬件降噪 NoiseSuppressor 失败: ${e.message}")
            }
            try {
                if (AcousticEchoCanceler.isAvailable()) {
                    aec = AcousticEchoCanceler.create(audioSessionId)?.apply { enabled = true }
                }
            } catch (e: Exception) {
                Log.w(TAG, "启用硬件回声消除 AEC 失败: ${e.message}")
            }
            return HardwareEffectsHandle(ns, aec)
        }
    }
}
