package io.meshpilot.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.media.AudioDeviceInfo
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.MediaRecorder
import android.media.ToneGenerator
import android.os.Build
import android.os.IBinder
import android.os.VibrationEffect
import android.os.Vibrator
import android.util.Log
import android.webkit.CookieManager
import com.k2fsa.sherpa.onnx.FeatureConfig
import com.k2fsa.sherpa.onnx.KeywordSpotter
import com.k2fsa.sherpa.onnx.KeywordSpotterConfig
import com.k2fsa.sherpa.onnx.OnlineModelConfig
import com.k2fsa.sherpa.onnx.OnlineTransducerModelConfig
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors
import java.util.concurrent.Semaphore
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.sqrt

// 本地离线常驻唤醒词监听服务（基于开源 k2-fsa/sherpa-onnx 3.3M 中文 KWS）：
// 1. 全程手机本地离线推理监听「你好小灵 / 嘿总管 / 小灵小灵」，零后台录音流量。
// 2. 支持双麦切换：
//    - 手机麦常驻（默认）：不占用蓝牙 HFP，Bose 耳机保持高音质 A2DP 听歌 + 播报；
//    - 耳机麦常驻（兜里模式）：保持 Bose 蓝牙通话麦常开，0 秒开麦延迟随喊随听。
// 3. 命中唤醒词后响清脆「叮」声，在同一条录音流里无缝录制后续指令并上传云端验声纹 + 执行，
//    网络请求和播报不阻塞唤醒；只有录音线程可以读取和释放麦克风与识别器。
class WakeWordService : Service() {

    private val running = AtomicBoolean(false)
    private val turnNumber = AtomicLong(0)
    private val followUp = AtomicLong(-1)
    private val pendingAudio = Semaphore(3)
    private val uploads = Executors.newFixedThreadPool(3)
    @Volatile
    private var workerThread: Thread? = null
    private var audioManager: AudioManager? = null
    private var announcer: VoiceAnnouncer? = null
    private var spotter: KeywordSpotter? = null
    private var speechGate: NeuralSpeechGate? = null

    private data class CapturedAudio(
        val wavBytes: ByteArray,
        val hasSpeech: Boolean,
        val speechMs: Long
    )

    override fun onCreate() {
        super.onCreate()
        TodoNotifier.ensureChannels(this)
        audioManager = getSystemService(AudioManager::class.java)
        announcer = VoiceAnnouncer(applicationContext)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            setEnabledPref(this, false)
            stopSelf()
            return START_NOT_STICKY
        }
        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            Log.w(TAG, "缺少 RECORD_AUDIO 权限，无法启动常驻唤醒监听")
            setEnabledPref(this, false)
            stopSelf()
            return START_NOT_STICKY
        }

        val notif = buildWakeNotification("待命中 · 喊「你好小灵」随时唤醒")
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                startForeground(
                    WAKE_NOTIF_ID,
                    notif,
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE
                )
            } else {
                startForeground(WAKE_NOTIF_ID, notif)
            }
        } catch (e: Exception) {
            Log.w(TAG, "启动麦克风前台服务失败: ${e.message}")
            setEnabledPref(this, false)
            stopSelf()
            return START_NOT_STICKY
        }

        isRunning.set(true)
        if (running.compareAndSet(false, true)) {
            workerThread = Thread({ try { runWakeLoop() } finally { releaseRecognition() } }, "LinkWakeWord").apply {
                isDaemon = true
                start()
            }
        } else if (intent?.action == ACTION_RELOAD_MIC) {
            // 切换手机麦/耳机麦时标记重启录音循环
            reloadRequested.set(true)
        }
        return START_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        running.set(false)
        isRunning.set(false)
        reloadRequested.set(false)
        workerThread?.interrupt()
        workerThread = null
        uploads.shutdownNow()
        announcer?.shutdown()
        announcer = null
        super.onDestroy()
    }

    private fun releaseRecognition() {
        try {
            spotter?.release()
        } finally {
            spotter = null
            speechGate?.release()
            speechGate = null
        }
    }

    private fun buildWakeNotification(statusText: String): Notification {
        val useBt = isUseBtMicPref(this)
        val micTag = if (useBt) "🎧 耳机麦常驻" else "📱 手机麦监听"
        val openIntent = Intent(this, VoiceAssistActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
            putExtra(VoiceAssistActivity.EXTRA_MODE, VoiceAssistActivity.MODE_TALK)
        }
        val openPi = PendingIntent.getActivity(
            this,
            WAKE_NOTIF_ID + 1,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val stopIntent = Intent(this, WakeWordService::class.java).apply {
            action = ACTION_STOP
        }
        val stopPi = PendingIntent.getService(
            this,
            WAKE_NOTIF_ID + 2,
            stopIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        return Notification.Builder(this, TodoNotifier.CHANNEL_SERVICE)
            .setSmallIcon(R.drawable.ic_stat_link)
            .setContentTitle("随身总管常驻监听中（$micTag）")
            .setContentText(statusText)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setContentIntent(openPi)
            .addAction(Notification.Action.Builder(null, "停止监听", stopPi).build())
            .build()
    }

    private fun updateNotification(statusText: String) {
        try {
            val nm = getSystemService(android.app.NotificationManager::class.java) ?: return
            nm.notify(WAKE_NOTIF_ID, buildWakeNotification(statusText))
        } catch (_: Exception) {
        }
    }

    private fun initSpotter(): KeywordSpotter? {
        spotter?.let { return it }
        return try {
            val cfg = KeywordSpotterConfig(
                featConfig = FeatureConfig(sampleRate = 16000, featureDim = 80),
                modelConfig = OnlineModelConfig(
                    transducer = OnlineTransducerModelConfig(
                        encoder = "kws/encoder.int8.onnx",
                        decoder = "kws/decoder.int8.onnx",
                        joiner = "kws/joiner.int8.onnx"
                    ),
                    tokens = "kws/tokens.txt",
                    numThreads = 2,
                    debug = false,
                    provider = "cpu",
                    modelType = "zipformer2"
                ),
                maxActivePaths = 4,
                keywordsFile = "kws/keywords.txt",
                keywordsScore = 1.5f,
                keywordsThreshold = 0.25f,
                numTrailingBlanks = 1
            )
            val kws = KeywordSpotter(assets, cfg)
            spotter = kws
            Log.i(TAG, "sherpa-onnx 3.3M 中文离线唤醒引擎加载成功")
            kws
        } catch (e: Exception) {
            Log.e(TAG, "加载 sherpa-onnx KWS 模型失败: ${e.message}", e)
            null
        }
    }

    private fun initSpeechGate(): NeuralSpeechGate? {
        speechGate?.let { return it }
        return try {
            val gate = NeuralSpeechGate.create(assets)
            speechGate = gate
            gate
        } catch (e: Exception) {
            Log.e(TAG, "加载离线神经降噪/Silero VAD 门控失败: ${e.message}", e)
            null
        }
    }

    private fun runWakeLoop() {
        val kws = initSpotter()
        val gate = initSpeechGate()
        if (kws == null || gate == null) {
            updateNotification("离线唤醒或神经 VAD 引擎加载失败，请重试")
            stopSelf()
            return
        }

        while (running.get() && !Thread.currentThread().isInterrupted) {
            if (pausedForUi.get()) {
                sleepSafely(250L)
                continue
            }
            reloadRequested.set(false)
            val useBt = isUseBtMicPref(this)
            runSingleRecorderSession(kws, useBt)
            if (running.get() && !pausedForUi.get() && !reloadRequested.get()) {
                sleepSafely(600L)
            }
        }
    }

    private fun findBluetoothInputDevice(): AudioDeviceInfo? {
        val am = audioManager ?: return null
        return try {
            am.getDevices(AudioManager.GET_DEVICES_INPUTS).firstOrNull {
                it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                    (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && it.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
            }
        } catch (_: Exception) {
            null
        }
    }

    private fun acquireBluetoothMicIfNeeded(useBt: Boolean): AudioDeviceInfo? {
        if (!useBt) return null
        val am = audioManager ?: return null
        return try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val bt = am.availableCommunicationDevices.firstOrNull {
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        it.type == AudioDeviceInfo.TYPE_BLE_HEADSET
                }
                if (bt != null) {
                    am.mode = AudioManager.MODE_IN_COMMUNICATION
                    if (am.setCommunicationDevice(bt)) {
                        return findBluetoothInputDevice()
                    }
                }
            }
            @Suppress("DEPRECATION")
            if (am.isBluetoothScoAvailableOffCall) {
                am.mode = AudioManager.MODE_IN_COMMUNICATION
                @Suppress("DEPRECATION")
                am.startBluetoothSco()
                @Suppress("DEPRECATION")
                am.isBluetoothScoOn = true
                return findBluetoothInputDevice()
            }
            null
        } catch (e: Exception) {
            Log.w(TAG, "常驻监听切蓝牙麦失败，暂用手机麦: ${e.message}")
            null
        }
    }

    private fun releaseBluetoothMic() {
        val am = audioManager ?: return
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                am.clearCommunicationDevice()
            }
            @Suppress("DEPRECATION")
            if (am.isBluetoothScoOn) {
                @Suppress("DEPRECATION")
                am.isBluetoothScoOn = false
                @Suppress("DEPRECATION")
                am.stopBluetoothSco()
            }
            am.mode = AudioManager.MODE_NORMAL
        } catch (_: Exception) {
        }
    }

    @SuppressLint("MissingPermission")
    private fun runSingleRecorderSession(kws: KeywordSpotter, useBt: Boolean) {
        val btIn = acquireBluetoothMicIfNeeded(useBt)
        val sampleRate = 16000
        val minBuf = AudioRecord.getMinBufferSize(
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)

        var recorder: AudioRecord? = null
        var hwEffects: NeuralSpeechGate.HardwareEffectsHandle? = null
        val stream = kws.createStream()
        try {
            val source = if (useBt && btIn != null) MediaRecorder.AudioSource.VOICE_COMMUNICATION else MediaRecorder.AudioSource.VOICE_RECOGNITION
            recorder = AudioRecord(
                source,
                sampleRate,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                minBuf * 2
            )
            if (recorder.state != AudioRecord.STATE_INITIALIZED) {
                recorder.release()
                recorder = AudioRecord(
                    MediaRecorder.AudioSource.MIC,
                    sampleRate,
                    AudioFormat.CHANNEL_IN_MONO,
                    AudioFormat.ENCODING_PCM_16BIT,
                    minBuf * 2
                )
            }
            if (recorder.state != AudioRecord.STATE_INITIALIZED) return
            if (useBt && btIn != null) {
                recorder.setPreferredDevice(btIn)
            }
            hwEffects = NeuralSpeechGate.attachHardwareEffects(recorder.audioSessionId)

            recorder.startRecording()
            updateNotification("待命中 · 喊「你好小灵」或「嘿总管」随时唤醒")

            // 1.8 秒循环缓冲：完整保留唤醒词及紧跟其后的连贯语音，像 Siri 一样一字不漏
            val preRollMaxShorts = sampleRate * 18 / 10
            val preRoll = ShortArray(preRollMaxShorts)
            var preRollPos = 0
            var preRollFilled = false

            val chunk = ShortArray(1600) // 100ms
            val floatBuf = FloatArray(chunk.size)

            while (running.get() && !pausedForUi.get() && !reloadRequested.get() && !Thread.currentThread().isInterrupted) {
                val follow = followUp.getAndSet(-1)
                if (follow >= 0 && follow == turnNumber.get()) {
                    playCue(isStart = true, viaVoiceCall = useBt)
                    val next = captureCommandWav(recorder, ByteArray(0), followOnly = true)
                    if (next != null && next.hasSpeech) submitTurn(next, useBt, follow, false)
                    kws.reset(stream)
                    preRollPos = 0
                    preRollFilled = false
                    continue
                }
                val read = recorder.read(chunk, 0, chunk.size)
                if (read <= 0) continue

                for (i in 0 until read) {
                    val s = chunk[i]
                    floatBuf[i] = s / 32768.0f
                    preRoll[preRollPos] = s
                    preRollPos++
                    if (preRollPos >= preRollMaxShorts) {
                        preRollPos = 0
                        preRollFilled = true
                    }
                }

                stream.acceptWaveform(if (read == chunk.size) floatBuf else floatBuf.copyOf(read), sampleRate)
                while (kws.isReady(stream)) {
                    kws.decode(stream)
                }
                val kw = kws.getResult(stream).keyword.trim()
                if (kw.isNotEmpty()) {
                    Log.i(TAG, "本地唤醒词命中: $kw")
                    kws.reset(stream)

                    // 抽取最近 1.5s 唤醒词片段作为声纹前导
                    val prePcm = extractPreRollPcm(preRoll, preRollPos, preRollFilled)
                    preRollPos = 0
                    preRollFilled = false

                    handleWakeTrigger(recorder, prePcm, kw, useBt)

                    // 清空播报期间可能残留的旧缓冲，重新干净待命
                    kws.reset(stream)
                    updateNotification("待命中 · 喊「你好小灵」随时唤醒")
                }
            }
            try {
                recorder.stop()
            } catch (_: Exception) {
            }
        } catch (e: Exception) {
            Log.w(TAG, "常驻唤醒录音异常: ${e.message}")
        } finally {
            try {
                stream.release()
            } catch (_: Exception) {
            }
            try {
                hwEffects?.release()
            } catch (_: Exception) {
            }
            try {
                recorder?.release()
            } catch (_: Exception) {
            }
            if (useBt) {
                releaseBluetoothMic()
            }
        }
    }

    private fun extractPreRollPcm(ring: ShortArray, pos: Int, filled: Boolean): ByteArray {
        val total = if (filled) ring.size else pos
        val out = ByteArrayOutputStream(total * 2)
        if (filled) {
            for (i in pos until ring.size) {
                val s = ring[i].toInt()
                out.write(s and 0xff)
                out.write((s shr 8) and 0xff)
            }
        }
        for (i in 0 until pos) {
            val s = ring[i].toInt()
            out.write(s and 0xff)
            out.write((s shr 8) and 0xff)
        }
        return out.toByteArray()
    }

    private fun handleWakeTrigger(recorder: AudioRecord, preRollPcm: ByteArray, keyword: String, useBt: Boolean) {
        val turn = turnNumber.incrementAndGet()
        announcer?.interruptPlayback()
        updateNotification("已唤醒（$keyword），正在听你的指令…")
        playCue(isStart = true, viaVoiceCall = useBt)
        val captured = captureCommandWav(recorder, preRollPcm, followOnly = false) ?: return
        playCue(isStart = false, viaVoiceCall = useBt)
        submitTurn(captured, useBt, turn, true)
    }

    private fun submitTurn(captured: CapturedAudio, useBt: Boolean, turn: Long, allowFollow: Boolean) {
        if (!running.get() || pausedForUi.get() || reloadRequested.get()) return
        if (!pendingAudio.tryAcquire()) {
            announcer?.speakDirect("还有三条语音在处理，这条没有发送。")
            return
        }
        try {
            uploads.execute {
                try {
                    val resp = uploadAudioTurn(captured.wavBytes, if (useBt) "wakeword-bose" else "wakeword-phone")
                    if (!running.get()) return@execute
                    if (resp == null) {
                        announcer?.speakDirect("没收到回执，请先查看对话确认是否已执行。")
                        return@execute
                    }
                    if (!resp.optBoolean("ok", false)) {
                        announcer?.speakDirect("语音请求失败，" + resp.optString("error", "服务端未返回原因").take(50))
                        return@execute
                    }
                    val action = resp.optString("action")
                    val spoken = resp.optString("spokenText").trim()
                    // 新一轮已开始就不再播放过期的“在呢”，但任务结果不可丢。
                    if (action == "wake_ack" && turn != turnNumber.get()) return@execute
                    if (spoken.isNotEmpty()) {
                        announcer?.speakDirect(spoken, resp.optDouble("speechRate", 1.25)) {
                            if (allowFollow && action == "wake_ack" && turn == turnNumber.get() &&
                                running.get() && !pausedForUi.get() && !reloadRequested.get()) followUp.set(turn)
                        }
                    }
                } finally {
                    pendingAudio.release()
                }
            }
        } catch (e: java.util.concurrent.RejectedExecutionException) {
            pendingAudio.release()
            Log.w(TAG, "唤醒服务已停止，本次请求未发送")
        }
    }

    private fun captureCommandWav(recorder: AudioRecord, preRollPcm: ByteArray, followOnly: Boolean): CapturedAudio? {
        val gate = initSpeechGate() ?: return null
        gate.reset()

        val sampleRate = NeuralSpeechGate.SAMPLE_RATE
        val livePcmOut = ByteArrayOutputStream(sampleRate * 2 * 8)
        val chunk = ShortArray(NeuralSpeechGate.VAD_WINDOW) // 32ms @ 16kHz
        val startMs = System.currentTimeMillis()
        var activeSpeechMs = 0L
        var lastSpeechMs = startMs
        val maxWaitNoSpeech = if (followOnly) 5500L else 1600L
        val minElapsed = if (followOnly) 750L else 420L

        while (running.get() && !pausedForUi.get() && !reloadRequested.get()) {
            val read = recorder.read(chunk, 0, chunk.size)
            if (read <= 0) continue
            for (i in 0 until read) {
                val s = chunk[i].toInt()
                livePcmOut.write(s and 0xff)
                livePcmOut.write((s shr 8) and 0xff)
            }
            val decision = gate.processPcm(chunk, read)
            val now = System.currentTimeMillis()
            if (decision.isSpeech) {
                activeSpeechMs += (read * 1000L) / sampleRate
                lastSpeechMs = now
            }
            val speechConfirmed = activeSpeechMs >= 256L
            val elapsed = now - startMs
            // 经 GTCRN 降噪 + Silero VAD v5 确认说完话，停顿 0.95s 立刻干脆停麦（嘈杂环境绝不傻等 18 秒）
            if (speechConfirmed && (now - lastSpeechMs) >= 950L && elapsed >= minElapsed) {
                break
            }
            if (!speechConfirmed && elapsed >= maxWaitNoSpeech) {
                break
            }
            if (elapsed >= 18000L) {
                break
            }
        }

        val elapsed = System.currentTimeMillis() - startMs
        val hasSpeech = activeSpeechMs >= 256L
        Log.i(TAG, "神经VAD收音完成: followOnly=$followOnly hasSpeech=$hasSpeech speechMs=$activeSpeechMs elapsedMs=$elapsed")

        val finalPcm = ByteArrayOutputStream(preRollPcm.size + livePcmOut.size())
        if (preRollPcm.isNotEmpty()) {
            finalPcm.write(preRollPcm)
        }
        // 若唤醒词后确实接着说话，拼接完整音频；若只喊了唤醒词未续说，仅传唤醒词前导供验声纹，不夹带环境噪音
        if (hasSpeech) {
            finalPcm.write(livePcmOut.toByteArray())
        }
        val bytes = finalPcm.toByteArray()
        if (bytes.size < 4800) return null
        return CapturedAudio(
            wavBytes = wrapPcmAsWav(bytes, sampleRate),
            hasSpeech = hasSpeech,
            speechMs = activeSpeechMs
        )
    }

    private fun playCue(isStart: Boolean, viaVoiceCall: Boolean) {
        try {
            val stream = if (viaVoiceCall) AudioManager.STREAM_VOICE_CALL else AudioManager.STREAM_MUSIC
            val tone = if (isStart) ToneGenerator.TONE_PROP_BEEP else ToneGenerator.TONE_PROP_ACK
            val tg = ToneGenerator(stream, 68)
            tg.startTone(tone, if (isStart) 85 else 60)
            Thread {
                sleepSafely(260L)
                try {
                    tg.release()
                } catch (_: Exception) {
                }
            }.start()
        } catch (_: Exception) {
        }
        if (isStart) {
            try {
                @Suppress("DEPRECATION")
                val vib = getSystemService(Vibrator::class.java)
                if (vib != null && vib.hasVibrator()) {
                    vib.vibrate(VibrationEffect.createOneShot(32L, VibrationEffect.DEFAULT_AMPLITUDE))
                }
            } catch (_: Exception) {
            }
        }
    }

    private fun readHubUrl(): String {
        val raw = getSharedPreferences("meshpilot", MODE_PRIVATE).getString("hub_url", "")?.trim() ?: ""
        if (raw.isEmpty()) return ""
        return if (raw.endsWith("/")) raw else "$raw/"
    }

    private fun readAutoPassword(): String {
        return getSharedPreferences("meshpilot", MODE_PRIVATE).getString("auto_password", "")?.trim() ?: ""
    }

    private fun uploadAudioTurn(wavBytes: ByteArray, source: String): JSONObject? {
        val hubUrl = readHubUrl()
        if (hubUrl.isEmpty()) return null
        var conn: HttpURLConnection? = null
        return try {
            conn = (URL("${hubUrl}hub/api/voice/audio-turn?source=$source&ackWaitMs=5000").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 10000
                readTimeout = 75000
                doOutput = true
                setRequestProperty("Content-Type", "audio/wav")
                val pw = readAutoPassword()
                if (pw.isNotEmpty()) setRequestProperty("Authorization", "Bearer $pw")
                val ck = try {
                    CookieManager.getInstance().getCookie(hubUrl) ?: ""
                } catch (_: Exception) {
                    ""
                }.ifBlank {
                    getSharedPreferences("meshpilot_notify", MODE_PRIVATE).getString("auth_cookie", "") ?: ""
                }
                if (ck.isNotEmpty()) setRequestProperty("Cookie", ck)
            }
            conn.outputStream.use { it.write(wavBytes) }
            val code = conn.responseCode
            val stream = if (code in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() } ?: ""
            if (code !in 200..299) JSONObject().put("ok", false).put("error", "服务返回 HTTP $code")
            else if (body.isNotBlank()) JSONObject(body) else null
        } catch (e: Exception) {
            Log.w(TAG, "常驻唤醒上传语音指令失败: ${e.message}")
            null
        } finally {
            conn?.disconnect()
        }
    }

    private fun wrapPcmAsWav(pcm: ByteArray, sampleRate: Int): ByteArray {
        val totalDataLen = pcm.size + 36
        val byteRate = sampleRate * 2
        val header = ByteArray(44)
        header[0] = 'R'.code.toByte(); header[1] = 'I'.code.toByte(); header[2] = 'F'.code.toByte(); header[3] = 'F'.code.toByte()
        writeIntLE(header, 4, totalDataLen)
        header[8] = 'W'.code.toByte(); header[9] = 'A'.code.toByte(); header[10] = 'V'.code.toByte(); header[11] = 'E'.code.toByte()
        header[12] = 'f'.code.toByte(); header[13] = 'm'.code.toByte(); header[14] = 't'.code.toByte(); header[15] = ' '.code.toByte()
        writeIntLE(header, 16, 16)
        header[20] = 1; header[21] = 0
        header[22] = 1; header[23] = 0
        writeIntLE(header, 24, sampleRate)
        writeIntLE(header, 28, byteRate)
        header[32] = 2; header[33] = 0
        header[34] = 16; header[35] = 0
        header[36] = 'd'.code.toByte(); header[37] = 'a'.code.toByte(); header[38] = 't'.code.toByte(); header[39] = 'a'.code.toByte()
        writeIntLE(header, 40, pcm.size)
        val out = ByteArray(44 + pcm.size)
        System.arraycopy(header, 0, out, 0, 44)
        System.arraycopy(pcm, 0, out, 44, pcm.size)
        return out
    }

    private fun writeIntLE(buf: ByteArray, offset: Int, value: Int) {
        buf[offset] = (value and 0xff).toByte()
        buf[offset + 1] = ((value shr 8) and 0xff).toByte()
        buf[offset + 2] = ((value shr 16) and 0xff).toByte()
        buf[offset + 3] = ((value shr 24) and 0xff).toByte()
    }

    private fun sleepSafely(ms: Long) {
        try {
            Thread.sleep(ms)
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        }
    }

    companion object {
        private const val TAG = "LinkWakeWord"
        private const val PREFS_NAME = "meshpilot_voice"
        private const val KEY_ALWAYS_LISTEN = "always_listen_enabled"
        private const val KEY_LISTEN_USE_BT = "listen_use_bt_mic"
        private const val WAKE_NOTIF_ID = 10002
        const val ACTION_STOP = "link.wake.STOP"
        const val ACTION_RELOAD_MIC = "link.wake.RELOAD_MIC"

        val isRunning = AtomicBoolean(false)
        val pausedForUi = AtomicBoolean(false)
        private val reloadRequested = AtomicBoolean(false)

        fun isEnabledPref(ctx: Context): Boolean =
            ctx.getSharedPreferences(PREFS_NAME, MODE_PRIVATE).getBoolean(KEY_ALWAYS_LISTEN, false)

        fun setEnabledPref(ctx: Context, enabled: Boolean) {
            ctx.getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit().putBoolean(KEY_ALWAYS_LISTEN, enabled).apply()
        }

        fun isUseBtMicPref(ctx: Context): Boolean =
            ctx.getSharedPreferences(PREFS_NAME, MODE_PRIVATE).getBoolean(KEY_LISTEN_USE_BT, false)

        fun setUseBtMicPref(ctx: Context, useBt: Boolean) {
            ctx.getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit().putBoolean(KEY_LISTEN_USE_BT, useBt).apply()
        }

        fun start(ctx: Context) {
            setEnabledPref(ctx, true)
            val appCtx = ctx.applicationContext
            val intent = Intent(appCtx, WakeWordService::class.java)
            try {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    appCtx.startForegroundService(intent)
                } else {
                    appCtx.startService(intent)
                }
            } catch (e: Exception) {
                Log.w(TAG, "启动常驻唤醒服务失败: ${e.message}")
            }
        }

        fun stop(ctx: Context) {
            setEnabledPref(ctx, false)
            try {
                ctx.applicationContext.stopService(Intent(ctx.applicationContext, WakeWordService::class.java))
            } catch (_: Exception) {
            }
        }

        fun reloadMicMode(ctx: Context) {
            if (!isRunning.get()) return
            val appCtx = ctx.applicationContext
            val intent = Intent(appCtx, WakeWordService::class.java).apply { action = ACTION_RELOAD_MIC }
            try {
                appCtx.startService(intent)
            } catch (_: Exception) {
            }
        }
    }
}
