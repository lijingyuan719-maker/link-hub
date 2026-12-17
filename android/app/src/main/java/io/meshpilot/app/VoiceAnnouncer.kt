package io.meshpilot.app

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioDeviceInfo
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.os.Build
import android.os.Bundle
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Log
import java.util.ArrayDeque
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

// 后台耳机语音播报器：
// 1. 收到云端 voice.announcement 一句话完成回报后，通过 Android 本地 TTS 经由 A2DP 媒体/助理音频流播报，
//    绝不拉起 HFP 蓝牙通话麦通道，避免 Bose Ultra 耳机音质劣化。
// 2. 使用 AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK 轻压背景音乐音量，播报结束后自动恢复。
// 3. 默认仅在连接蓝牙/有线耳机时自动出声，防止办公室/公共场合外放打扰（仍同步弹系统视觉通知）。
class VoiceAnnouncer(context: Context) {

    private data class QueuedSpeech(
        val seq: Long,
        val text: String,
        val rate: Float,
        val onDone: (() -> Unit)? = null
    )

    private val appContext = context.applicationContext
    private val audioManager = appContext.getSystemService(AudioManager::class.java)
    private val prefs = appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val lock = Any()
    private val pendingQueue = ArrayDeque<QueuedSpeech>()
    private val utteranceCallbacks = HashMap<String, () -> Unit>()
    private val activeUtterances = AtomicInteger(0)
    private val released = AtomicBoolean(false)

    @Volatile
    private var tts: TextToSpeech? = null
    @Volatile
    private var ttsReady = false
    @Volatile
    private var ttsInitializing = false
    @Volatile
    private var focusRequest: AudioFocusRequest? = null

    private val speechAttrs: AudioAttributes = AudioAttributes.Builder()
        .setUsage(AudioAttributes.USAGE_ASSISTANT)
        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
        .build()

    fun getLastSeq(): Long = prefs.getLong(KEY_LAST_SEQ, 0L)

    fun isBaselineReady(): Boolean = prefs.getBoolean(KEY_BASELINE_READY, false)

    fun markBaselineSeq(latestSeq: Long) {
        synchronized(lock) {
            val prev = prefs.getLong(KEY_LAST_SEQ, 0L)
            val next = if (latestSeq > prev) latestSeq else prev
            prefs.edit()
                .putLong(KEY_LAST_SEQ, next)
                .putBoolean(KEY_BASELINE_READY, true)
                .apply()
        }
    }

    // 尝试播报一条云端完成回报；若已去重则返回 false，若未连耳机且未开启外放则仅推进序号不发声。
    fun announce(seq: Long, spokenText: String, speechRate: Double): Boolean {
        if (released.get()) return false
        val cleanText = spokenText.trim()
        if (cleanText.isEmpty()) return false

        synchronized(lock) {
            val last = prefs.getLong(KEY_LAST_SEQ, 0L)
            if (seq > 0L && seq <= last) {
                return false
            }
            if (seq > 0L) {
                prefs.edit()
                    .putLong(KEY_LAST_SEQ, seq)
                    .putBoolean(KEY_BASELINE_READY, true)
                    .apply()
            }
        }

        if (!prefs.getBoolean(KEY_VOICE_ENABLED, true)) {
            return false
        }
        val alwaysSpeak = prefs.getBoolean(KEY_ALWAYS_SPEAK, false)
        if (!alwaysSpeak && !isHeadsetConnected()) {
            Log.d(TAG, "当前未连接蓝牙或有线耳机，跳过外放语音播报 (seq=$seq)")
            return false
        }

        val rate = (if (speechRate > 0.1) speechRate.toFloat() else DEFAULT_SPEECH_RATE)
            .coerceIn(0.85f, 1.8f)

        synchronized(lock) {
            if (released.get()) return false
            if (ttsReady && tts != null) {
                speakNowLocked(QueuedSpeech(seq, cleanText, rate))
            } else {
                while (pendingQueue.size >= MAX_PENDING_QUEUE) {
                    pendingQueue.removeFirst()
                }
                pendingQueue.addLast(QueuedSpeech(seq, cleanText, rate))
                ensureTtsInitializedLocked()
            }
        }
        return true
    }

    // 前台语音对话与声纹录制引导专用：不限耳机检测，直接走 A2DP/系统助理通道播报，播完回调 onDone。
    fun speakDirect(spokenText: String, speechRate: Double = 1.25, onDone: (() -> Unit)? = null) {
        if (released.get()) {
            onDone?.invoke()
            return
        }
        val cleanText = spokenText.trim()
        if (cleanText.isEmpty()) {
            onDone?.invoke()
            return
        }
        val rate = (if (speechRate > 0.1) speechRate.toFloat() else DEFAULT_SPEECH_RATE)
            .coerceIn(0.85f, 1.8f)
        synchronized(lock) {
            if (released.get()) {
                onDone?.invoke()
                return
            }
            if (ttsReady && tts != null) {
                speakNowLocked(QueuedSpeech(0L, cleanText, rate, onDone))
            } else {
                while (pendingQueue.size >= MAX_PENDING_QUEUE) {
                    pendingQueue.removeFirst()
                }
                pendingQueue.addLast(QueuedSpeech(0L, cleanText, rate, onDone))
                ensureTtsInitializedLocked()
            }
        }
    }

    // 检测当前是否连接了蓝牙耳机、BLE 耳机、有线耳机或 USB 耳机（无需额外蓝牙扫描权限）
    fun isHeadsetConnected(): Boolean {
        val am = audioManager ?: return false
        val outputs = try {
            am.getDevices(AudioManager.GET_DEVICES_OUTPUTS)
        } catch (_: Exception) {
            return false
        }
        for (dev in outputs) {
            when (dev.type) {
                AudioDeviceInfo.TYPE_BLUETOOTH_A2DP,
                AudioDeviceInfo.TYPE_BLUETOOTH_SCO,
                AudioDeviceInfo.TYPE_WIRED_HEADSET,
                AudioDeviceInfo.TYPE_WIRED_HEADPHONES,
                AudioDeviceInfo.TYPE_USB_HEADSET -> return true
                else -> {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                        if (dev.type == AudioDeviceInfo.TYPE_BLE_HEADSET ||
                            dev.type == AudioDeviceInfo.TYPE_BLE_SPEAKER
                        ) {
                            return true
                        }
                    }
                }
            }
        }
        return false
    }

    private fun ensureTtsInitializedLocked() {
        if (ttsReady || ttsInitializing || released.get()) return
        ttsInitializing = true
        try {
            var instance: TextToSpeech? = null
            instance = TextToSpeech(appContext) { status ->
                synchronized(lock) {
                    ttsInitializing = false
                    if (released.get()) {
                        try {
                            instance?.shutdown()
                        } catch (_: Exception) {
                        }
                        return@synchronized
                    }
                    if (status != TextToSpeech.SUCCESS) {
                        Log.w(TAG, "Android TTS 初始化失败 status=$status")
                        pendingQueue.clear()
                        return@synchronized
                    }
                    val engine = instance ?: return@synchronized
                    configureTtsEngine(engine)
                    tts = engine
                    ttsReady = true
                    while (pendingQueue.isNotEmpty()) {
                        speakNowLocked(pendingQueue.removeFirst())
                    }
                }
            }
        } catch (e: Exception) {
            ttsInitializing = false
            Log.w(TAG, "创建 TextToSpeech 实例异常: ${e.message}")
        }
    }

    private fun configureTtsEngine(engine: TextToSpeech) {
        try {
            engine.setAudioAttributes(speechAttrs)
            val zhRes = engine.setLanguage(Locale.SIMPLIFIED_CHINESE)
            if (zhRes == TextToSpeech.LANG_MISSING_DATA || zhRes == TextToSpeech.LANG_NOT_SUPPORTED) {
                val fallback = engine.setLanguage(Locale.CHINA)
                if (fallback == TextToSpeech.LANG_MISSING_DATA || fallback == TextToSpeech.LANG_NOT_SUPPORTED) {
                    engine.setLanguage(Locale.getDefault())
                }
            }
            engine.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                override fun onStart(utteranceId: String?) {}

                override fun onDone(utteranceId: String?) {
                    onUtteranceFinished(utteranceId)
                }

                @Deprecated("Deprecated in Java")
                override fun onError(utteranceId: String?) {
                    onUtteranceFinished(utteranceId)
                }

                override fun onError(utteranceId: String?, errorCode: Int) {
                    Log.w(TAG, "TTS 播报出错 id=$utteranceId code=$errorCode")
                    onUtteranceFinished(utteranceId)
                }
            })
        } catch (e: Exception) {
            Log.w(TAG, "配置 TTS 引擎参数失败: ${e.message}")
        }
    }

    private fun speakNowLocked(item: QueuedSpeech) {
        val engine = tts ?: return
        try {
            requestDuckAudioFocusLocked()
            engine.setSpeechRate(item.rate)
            val params = Bundle().apply {
                putFloat(TextToSpeech.Engine.KEY_PARAM_VOLUME, 1.0f)
            }
            val utteranceId = "link_voice_${item.seq}_${System.nanoTime()}"
            if (item.onDone != null) {
                utteranceCallbacks[utteranceId] = item.onDone
            }
            activeUtterances.incrementAndGet()
            val code = engine.speak(item.text, TextToSpeech.QUEUE_ADD, params, utteranceId)
            if (code != TextToSpeech.SUCCESS) {
                Log.w(TAG, "TTS speak 返回失败 code=$code")
                onUtteranceFinished(utteranceId)
            }
        } catch (e: Exception) {
            Log.w(TAG, "执行 TTS 播报异常: ${e.message}")
            item.onDone?.invoke()
            onUtteranceFinished(null)
        }
    }

    private fun requestDuckAudioFocusLocked() {
        val am = audioManager ?: return
        if (focusRequest != null) return
        try {
            val req = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                .setAudioAttributes(speechAttrs)
                .setAcceptsDelayedFocusGain(false)
                .setWillPauseWhenDucked(false)
                .build()
            if (am.requestAudioFocus(req) == AudioManager.AUDIOFOCUS_REQUEST_GRANTED) {
                focusRequest = req
            }
        } catch (e: Exception) {
            Log.w(TAG, "申请轻压背景音乐音频焦点失败: ${e.message}")
        }
    }

    private fun onUtteranceFinished(utteranceId: String?) {
        val cb = if (utteranceId != null) {
            synchronized(lock) { utteranceCallbacks.remove(utteranceId) }
        } else {
            null
        }
        val left = activeUtterances.decrementAndGet()
        if (left <= 0) {
            activeUtterances.set(0)
            abandonAudioFocus()
        }
        try {
            cb?.invoke()
        } catch (_: Exception) {
        }
    }

    private fun abandonAudioFocus() {
        synchronized(lock) {
            val req = focusRequest ?: return
            focusRequest = null
            try {
                audioManager?.abandonAudioFocusRequest(req)
            } catch (_: Exception) {
            }
        }
    }

    fun shutdown() {
        if (!released.compareAndSet(false, true)) return
        synchronized(lock) {
            pendingQueue.clear()
            ttsReady = false
            ttsInitializing = false
            try {
                tts?.stop()
                tts?.shutdown()
            } catch (_: Exception) {
            }
            tts = null
        }
        activeUtterances.set(0)
        abandonAudioFocus()
    }

    companion object {
        private const val TAG = "LinkVoiceAnnouncer"
        private const val PREFS_NAME = "meshpilot_voice"
        private const val KEY_LAST_SEQ = "last_seq"
        private const val KEY_BASELINE_READY = "baseline_ready"
        private const val KEY_VOICE_ENABLED = "voice_enabled"
        private const val KEY_ALWAYS_SPEAK = "always_speak"
        private const val DEFAULT_SPEECH_RATE = 1.25f
        private const val MAX_PENDING_QUEUE = 5
    }
}
