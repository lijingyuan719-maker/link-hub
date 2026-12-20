package io.meshpilot.app

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioDeviceInfo
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.MediaPlayer
import android.os.Build
import android.os.Bundle
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Log
import android.webkit.CookieManager
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.util.ArrayDeque
import java.util.Locale
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

// 随身总管语音播报器（神经网络真人嗓音优先 + Google TTS 兜底）：
// 1. 优先请求云端 /hub/api/voice/tts（微软 Edge Neural 中文真人嗓音 24kHz MP3），经 MediaPlayer + A2DP 立体声播报，
//    音质通透自然、绝不拉起蓝牙通话麦通道。
// 2. 使用 AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK 轻压背景音乐音量，播完立刻恢复并删除缓存临时音频。
// 3. 若网络不可达或云端超时，平滑回退本地 TTS（显式优先 Google 语音引擎，绕开生硬的三星 SMT 机械音）。
// 4. 后台任务完成播报默认仅在连接蓝牙/有线耳机时自动出声，防止办公室外放打扰。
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
    private val pendingLocalQueue = ArrayDeque<QueuedSpeech>()
    private val utteranceCallbacks = HashMap<String, () -> Unit>()
    private val activeUtterances = AtomicInteger(0)
    private val released = AtomicBoolean(false)
    private val playbackExecutor = Executors.newSingleThreadExecutor { r ->
        Thread(r, "LinkVoicePlayer").apply { isDaemon = true }
    }

    @Volatile
    private var interruptPlayer: (() -> Unit)? = null
    private val playbackEpoch = AtomicInteger(0)

    // 麦克风线程只发出停止信号，播放器仍由原播放线程释放。
    fun interruptPlayback() {
        playbackEpoch.incrementAndGet()
        interruptPlayer?.invoke()
        synchronized(lock) {
            if (tts?.isSpeaking == true) {
                tts?.stop()
                utteranceCallbacks.clear()
                activeUtterances.set(0)
                abandonAudioFocus()
            }
        }
    }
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

    // 后台 SSE 完成播报：按单调 seq 去重，默认仅连接耳机时出声。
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
            .coerceIn(0.85f, 1.6f)
        enqueueSpeech(QueuedSpeech(seq, cleanText, rate, null))
        return true
    }

    // 前台语音对话与声纹录制引导专用：不限耳机检测，优先播放真人神经语音，播完触发 onDone。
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
            .coerceIn(0.85f, 1.6f)
        enqueueSpeech(QueuedSpeech(0L, cleanText, rate, onDone))
    }

    private fun enqueueSpeech(item: QueuedSpeech) {
        val epoch = playbackEpoch.get()
        try {
            playbackExecutor.execute {
                if (released.get()) {
                    safeInvoke(item.onDone)
                    return@execute
                }
                if (epoch != playbackEpoch.get()) return@execute
                val playedNeural = tryPlayNeuralTtsBlocking(item, epoch)
                if (epoch != playbackEpoch.get() || released.get()) return@execute
                if (playedNeural) {
                    safeInvoke(item.onDone)
                } else {
                    speakViaLocalTts(item)
                }
            }
        } catch (e: Exception) {
            Log.w(TAG, "入队语音播报失败: ${e.message}")
            safeInvoke(item.onDone)
        }
    }

    private fun readHubUrl(): String {
        val raw = appContext.getSharedPreferences("meshpilot", Context.MODE_PRIVATE)
            .getString("hub_url", "")?.trim() ?: ""
        if (raw.isEmpty()) return ""
        return if (raw.endsWith("/")) raw else "$raw/"
    }

    private fun readAutoPassword(): String {
        return appContext.getSharedPreferences("meshpilot", Context.MODE_PRIVATE)
            .getString("auto_password", "")?.trim() ?: ""
    }

    private fun readCookie(hubUrl: String): String {
        val webCookie = try {
            CookieManager.getInstance().getCookie(hubUrl) ?: ""
        } catch (_: Exception) {
            ""
        }
        if (webCookie.isNotBlank()) return webCookie
        return appContext.getSharedPreferences("meshpilot_notify", Context.MODE_PRIVATE)
            .getString("auth_cookie", "") ?: ""
    }

    // 优先请求云端 24kHz 真人神经语音 MP3 并经由 A2DP 立体声轻压音乐播报
    private fun tryPlayNeuralTtsBlocking(item: QueuedSpeech, epoch: Int): Boolean {
        val hubUrl = readHubUrl()
        if (hubUrl.isEmpty()) return false
        var conn: HttpURLConnection? = null
        var tmpFile: File? = null
        return try {
            conn = (URL("${hubUrl}hub/api/voice/tts").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 5000
                readTimeout = 8000
                doOutput = true
                setRequestProperty("Content-Type", "application/json; charset=utf-8")
                val pw = readAutoPassword()
                if (pw.isNotEmpty()) setRequestProperty("Authorization", "Bearer $pw")
                val ck = readCookie(hubUrl)
                if (ck.isNotEmpty()) setRequestProperty("Cookie", ck)
            }
            val voiceName = prefs.getString(KEY_VOICE_NAME, DEFAULT_NEURAL_VOICE) ?: DEFAULT_NEURAL_VOICE
            val body = JSONObject()
                .put("text", item.text)
                .put("voice", voiceName)
                .put("rate", item.rate.toDouble())
                .toString()
                .toByteArray(Charsets.UTF_8)
            conn.outputStream.use { it.write(body) }
            if (conn.responseCode != 200) {
                Log.w(TAG, "云端神经语音返回 HTTP ${conn.responseCode}，回退本地语音")
                return false
            }
            val mp3Bytes = conn.inputStream.use { it.readBytes() }
            if (mp3Bytes.size < 256 || released.get()) return false

            tmpFile = File.createTempFile("link_tts_", ".mp3", appContext.cacheDir)
            FileOutputStream(tmpFile).use { it.write(mp3Bytes) }

            playMp3FileBlocking(tmpFile, epoch)
        } catch (e: Exception) {
            Log.w(TAG, "云端神经语音播放失败，回退本地 TTS: ${e.message}")
            false
        } finally {
            conn?.disconnect()
            try {
                tmpFile?.delete()
            } catch (_: Exception) {
            }
        }
    }

    private fun playMp3FileBlocking(file: File, epoch: Int): Boolean {
        if (released.get()) return false
        val latch = CountDownLatch(1)
        val okFlag = AtomicBoolean(false)
        var mp: MediaPlayer? = null
        try {
            synchronized(lock) {
                requestDuckAudioFocusLocked()
            }
            activeUtterances.incrementAndGet()
            mp = MediaPlayer().apply {
                setAudioAttributes(speechAttrs)
                setDataSource(file.absolutePath)
                setOnCompletionListener {
                    okFlag.set(true)
                    latch.countDown()
                }
                setOnErrorListener { _, what, extra ->
                    Log.w(TAG, "MediaPlayer 播放错误 what=$what extra=$extra")
                    latch.countDown()
                    true
                }
                prepare()
            }
            interruptPlayer = { latch.countDown() }
            if (epoch != playbackEpoch.get() || released.get()) return true
            mp.start()
            latch.await(25, TimeUnit.SECONDS)
            return okFlag.get()
        } catch (e: Exception) {
            Log.w(TAG, "MediaPlayer 播放异常: ${e.message}")
            return false
        } finally {
            interruptPlayer = null
            try {
                mp?.stop()
            } catch (_: Exception) {
            }
            try {
                mp?.release()
            } catch (_: Exception) {
            }
            val left = activeUtterances.decrementAndGet()
            if (left <= 0) {
                activeUtterances.set(0)
                abandonAudioFocus()
            }
        }
    }

    // 离线或弱网兜底：优先使用 Google 语音合成（绕开三星机械音）
    private fun speakViaLocalTts(item: QueuedSpeech) {
        synchronized(lock) {
            if (released.get()) {
                safeInvoke(item.onDone)
                return
            }
            if (ttsReady && tts != null) {
                speakLocalNowLocked(item)
            } else {
                while (pendingLocalQueue.size >= MAX_PENDING_QUEUE) {
                    pendingLocalQueue.removeFirst()
                }
                pendingLocalQueue.addLast(item)
                ensureLocalTtsInitializedLocked(preferGoogle = true)
            }
        }
    }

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

    private fun ensureLocalTtsInitializedLocked(preferGoogle: Boolean) {
        if (ttsReady || ttsInitializing || released.get()) return
        ttsInitializing = true
        try {
            var instance: TextToSpeech? = null
            val listener = TextToSpeech.OnInitListener { status ->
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
                        if (preferGoogle) {
                            // 若指定 Google 引擎不可用，自动降级一次系统默认 TTS
                            ensureLocalTtsInitializedLocked(preferGoogle = false)
                            return@synchronized
                        }
                        Log.w(TAG, "本地 TTS 初始化失败 status=$status")
                        while (pendingLocalQueue.isNotEmpty()) {
                            safeInvoke(pendingLocalQueue.removeFirst().onDone)
                        }
                        return@synchronized
                    }
                    val engine = instance ?: return@synchronized
                    configureTtsEngine(engine)
                    tts = engine
                    ttsReady = true
                    while (pendingLocalQueue.isNotEmpty()) {
                        speakLocalNowLocked(pendingLocalQueue.removeFirst())
                    }
                }
            }
            instance = if (preferGoogle) {
                TextToSpeech(appContext, listener, GOOGLE_TTS_ENGINE)
            } else {
                TextToSpeech(appContext, listener)
            }
        } catch (e: Exception) {
            ttsInitializing = false
            Log.w(TAG, "创建本地 TextToSpeech 异常: ${e.message}")
            if (preferGoogle) {
                ensureLocalTtsInitializedLocked(preferGoogle = false)
            }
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
                override fun onDone(utteranceId: String?) { onUtteranceFinished(utteranceId) }
                @Deprecated("Deprecated in Java")
                override fun onError(utteranceId: String?) { onUtteranceFinished(utteranceId) }
                override fun onError(utteranceId: String?, errorCode: Int) {
                    onUtteranceFinished(utteranceId)
                }
            })
        } catch (e: Exception) {
            Log.w(TAG, "配置本地 TTS 引擎失败: ${e.message}")
        }
    }

    private fun speakLocalNowLocked(item: QueuedSpeech) {
        val engine = tts ?: run {
            safeInvoke(item.onDone)
            return
        }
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
                onUtteranceFinished(utteranceId)
            }
        } catch (e: Exception) {
            safeInvoke(item.onDone)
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
        safeInvoke(cb)
    }

    private fun safeInvoke(cb: (() -> Unit)?) {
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
        interruptPlayback()
        synchronized(lock) {
            pendingLocalQueue.clear()
            utteranceCallbacks.clear()
            ttsReady = false
            ttsInitializing = false
            try {
                tts?.stop()
                tts?.shutdown()
            } catch (_: Exception) {
            }
            tts = null
        }
        playbackExecutor.shutdownNow()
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
        private const val KEY_VOICE_NAME = "neural_voice_name"
        private const val DEFAULT_NEURAL_VOICE = "zh-CN-XiaoxiaoNeural"
        private const val GOOGLE_TTS_ENGINE = "com.google.android.tts"
        private const val DEFAULT_SPEECH_RATE = 1.25f
        private const val MAX_PENDING_QUEUE = 5
    }
}
