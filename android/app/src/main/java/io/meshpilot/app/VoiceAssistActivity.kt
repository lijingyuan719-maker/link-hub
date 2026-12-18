package io.meshpilot.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.media.AudioDeviceInfo
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.MediaRecorder
import android.media.ToneGenerator
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.VibrationEffect
import android.os.Vibrator
import android.util.Log
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.webkit.CookieManager
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.min
import kotlin.math.sqrt

// 随身总管原生语音浮层与声纹录制页：
// 1. 响应系统 ACTION_ASSIST / ACTION_VOICE_COMMAND，设为默认数字助理后长按 Bose 耳机即可免打开 App 呼出。
// 2. 录音阶段按需短暂开启蓝牙耳机麦（SCO / BLE），带智能端点静音检测，说完瞬间立刻释放通道切回 A2DP 高音质立体声。
// 3. 支持「🎙️ 语音对话」「🔐 复读 5 遍录声纹」「🧪 声纹自测」三种闭环模式。
class VoiceAssistActivity : Activity() {

    private val mainHandler = Handler(Looper.getMainLooper())
    private val recording = AtomicBoolean(false)
    private val stopRequested = AtomicBoolean(false)
    private val destroyed = AtomicBoolean(false)

    private var audioManager: AudioManager? = null
    private var announcer: VoiceAnnouncer? = null
    private var speechGate: NeuralSpeechGate? = null
    private var workerThread: Thread? = null

    private data class CaptureOutcome(
        val wavBytes: ByteArray?,
        val hasSpeech: Boolean,
        val micChannel: String
    )

    // 当前模式：talk | enroll | verify
    @Volatile
    private var mode: String = MODE_TALK
    @Volatile
    private var autoContinueEnroll: Boolean = false
    @Volatile
    private var enrolledCount: Int = 0
    @Volatile
    private var voiceprintEnabled: Boolean = false

    private lateinit var titleView: TextView
    private lateinit var badgeView: TextView
    private lateinit var statusView: TextView
    private lateinit var detailView: TextView
    private lateinit var levelBar: ProgressBar
    private lateinit var phraseRow: LinearLayout
    private lateinit var phraseInput: EditText
    private lateinit var primaryBtn: Button
    private lateinit var secondaryBtn: Button
    private lateinit var extraBtn: Button
    private lateinit var resetBtn: Button
    private lateinit var wakeToggleBtn: Button
    private lateinit var wakeMicBtn: Button

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WakeWordService.pausedForUi.set(true)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O_MR1) {
            setShowWhenLocked(true)
            setTurnScreenOn(true)
        } else {
            @Suppress("DEPRECATION")
            window.addFlags(
                WindowManager.LayoutParams.FLAG_SHOW_WHEN_LOCKED or
                    WindowManager.LayoutParams.FLAG_TURN_SCREEN_ON
            )
        }
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)

        audioManager = getSystemService(AudioManager::class.java)
        announcer = VoiceAnnouncer(applicationContext)
        HubNotificationService.ensureStarted(this)

        mode = parseMode(intent)
        buildUI()
        refreshVoiceprintStatus()

        if (ensureRecordPermission()) {
            if (mode == MODE_TALK) {
                mainHandler.postDelayed({ startCaptureRound() }, 220L)
            } else {
                updateModeUI()
            }
        }
    }

    override fun onNewIntent(intent: Intent?) {
        super.onNewIntent(intent)
        setIntent(intent)
        val nextMode = parseMode(intent)
        mode = nextMode
        autoContinueEnroll = false
        stopRequested.set(true)
        updateModeUI()
        refreshVoiceprintStatus()
        if (mode == MODE_TALK && hasRecordPermission()) {
            mainHandler.postDelayed({ startCaptureRound() }, 250L)
        }
    }

    override fun onDestroy() {
        destroyed.set(true)
        stopRequested.set(true)
        autoContinueEnroll = false
        releaseBluetoothMic()
        try {
            speechGate?.release()
        } catch (_: Exception) {
        }
        speechGate = null
        announcer?.shutdown()
        announcer = null
        WakeWordService.pausedForUi.set(false)
        super.onDestroy()
    }

    private fun parseMode(intent: Intent?): String {
        val raw = intent?.getStringExtra(EXTRA_MODE)?.trim()?.lowercase() ?: ""
        return when (raw) {
            MODE_ENROLL -> MODE_ENROLL
            MODE_VERIFY -> MODE_VERIFY
            else -> MODE_TALK
        }
    }

    private fun dp(v: Int): Int =
        TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), resources.displayMetrics).toInt()

    private fun buildUI() {
        val root = FrameLayout(this).apply {
            setBackgroundColor(Color.parseColor("#88000000"))
            setOnClickListener {
                if (!recording.get()) finish()
            }
        }

        val cardBg = GradientDrawable().apply {
            setColor(Color.parseColor("#181C24"))
            cornerRadius = dp(24).toFloat()
            setStroke(dp(1), Color.parseColor("#2E3748"))
        }

        val card = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = cardBg
            setPadding(dp(20), dp(20), dp(20), dp(18))
            isClickable = true
        }

        val header = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        titleView = TextView(this).apply {
            text = "🎙️ 随身总管"
            setTextColor(Color.WHITE)
            textSize = 19f
            typeface = Typeface.DEFAULT_BOLD
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        }
        badgeView = TextView(this).apply {
            text = "声纹加载中…"
            setTextColor(Color.parseColor("#93C5FD"))
            textSize = 12f
            setPadding(dp(10), dp(4), dp(10), dp(4))
            background = GradientDrawable().apply {
                setColor(Color.parseColor("#1E293B"))
                cornerRadius = dp(12).toFloat()
            }
        }
        header.addView(titleView)
        header.addView(badgeView)
        card.addView(header)

        statusView = TextView(this).apply {
            text = "正在准备耳机麦克风…"
            setTextColor(Color.parseColor("#E2E8F0"))
            textSize = 16f
            setPadding(0, dp(14), 0, dp(6))
        }
        card.addView(statusView)

        detailView = TextView(this).apply {
            text = "支持补充/另外/进度/记一下/取消/重播等语音触发词"
            setTextColor(Color.parseColor("#94A3B8"))
            textSize = 13f
            setPadding(0, 0, 0, dp(12))
        }
        card.addView(detailView)

        levelBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            progress = 0
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dp(8)).apply {
                bottomMargin = dp(14)
            }
        }
        card.addView(levelBar)

        phraseRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            visibility = View.GONE
            setPadding(0, 0, 0, dp(12))
        }
        val phraseLabel = TextView(this).apply {
            text = "触发词："
            setTextColor(Color.parseColor("#CBD5E1"))
            textSize = 14f
        }
        phraseInput = EditText(this).apply {
            setText(getSharedPreferences("meshpilot_voice", MODE_PRIVATE).getString("wake_phrase", "嘿总管"))
            setTextColor(Color.WHITE)
            setHintTextColor(Color.parseColor("#64748B"))
            hint = "如：嘿总管 / 小灵"
            textSize = 14f
            setSingleLine(true)
            setPadding(dp(10), dp(8), dp(10), dp(8))
            background = GradientDrawable().apply {
                setColor(Color.parseColor("#0F172A"))
                cornerRadius = dp(10).toFloat()
                setStroke(dp(1), Color.parseColor("#334155"))
            }
            layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
        }
        phraseRow.addView(phraseLabel)
        phraseRow.addView(phraseInput)
        card.addView(phraseRow)

        val btnRow1 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
        }
        primaryBtn = makeActionButton("🎙️ 开始说话", "#2563EB") {
            if (recording.get()) {
                stopRequested.set(true)
                statusView.text = "已结束收音，正在识别…"
            } else {
                if (mode == MODE_ENROLL) {
                    autoContinueEnroll = true
                }
                startCaptureRound()
            }
        }
        secondaryBtn = makeActionButton("🔐 声纹录制", "#334155") {
            autoContinueEnroll = false
            if (recording.get()) stopRequested.set(true)
            mode = if (mode == MODE_ENROLL) MODE_TALK else MODE_ENROLL
            updateModeUI()
        }
        btnRow1.addView(primaryBtn, LinearLayout.LayoutParams(0, dp(46), 1.3f).apply { marginEnd = dp(8) })
        btnRow1.addView(secondaryBtn, LinearLayout.LayoutParams(0, dp(46), 1f))
        card.addView(btnRow1)

        val btnRow2 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, dp(8), 0, 0)
        }
        extraBtn = makeActionButton("🧪 测一下声纹", "#1E293B") {
            autoContinueEnroll = false
            mode = MODE_VERIFY
            updateModeUI()
            startCaptureRound()
        }
        resetBtn = makeActionButton("清空重录", "#451A1A") {
            clearVoiceprintSamples()
        }
        val closeBtn = makeActionButton("收起", "#1E293B") {
            stopRequested.set(true)
            autoContinueEnroll = false
            finish()
        }
        btnRow2.addView(extraBtn, LinearLayout.LayoutParams(0, dp(40), 1.2f).apply { marginEnd = dp(8) })
        btnRow2.addView(resetBtn, LinearLayout.LayoutParams(0, dp(40), 0.9f).apply { marginEnd = dp(8) })
        btnRow2.addView(closeBtn, LinearLayout.LayoutParams(0, dp(40), 0.7f))
        card.addView(btnRow2)

        val btnRow3 = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, dp(8), 0, 0)
        }
        wakeToggleBtn = makeActionButton("⚪ 常驻唤醒：关", "#1E293B") {
            if (!ensureRecordPermission()) return@makeActionButton
            val willEnable = !WakeWordService.isEnabledPref(this)
            if (willEnable) {
                WakeWordService.start(this)
                statusView.text = "✅ 常驻监听已开启（收起本卡片后即开始听「你好小灵」）"
                detailView.text = "支持随时喊「你好小灵」或「嘿总管」免按键唤醒，全程离线零流量"
            } else {
                WakeWordService.stop(this)
                statusView.text = "已关闭常驻唤醒监听"
            }
            refreshWakeButtons()
        }
        wakeMicBtn = makeActionButton("📱 手机麦监听", "#1E293B") {
            val nextBt = !WakeWordService.isUseBtMicPref(this)
            WakeWordService.setUseBtMicPref(this, nextBt)
            WakeWordService.reloadMicMode(this)
            refreshWakeButtons()
            detailView.text = if (nextBt) {
                "🎧 耳机麦常驻：手机放兜里也能 0 秒喊「你好小灵」（耳机保持通话态，不听歌时推荐）"
            } else {
                "📱 手机麦监听：完全不影响 Bose 耳机听歌音质，手机放手边即可随时喊「你好小灵」"
            }
        }
        btnRow3.addView(wakeToggleBtn, LinearLayout.LayoutParams(0, dp(40), 1.15f).apply { marginEnd = dp(8) })
        btnRow3.addView(wakeMicBtn, LinearLayout.LayoutParams(0, dp(40), 1f))
        card.addView(btnRow3)
        refreshWakeButtons()

        val lp = FrameLayout.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT,
            Gravity.BOTTOM
        ).apply {
            setMargins(dp(14), dp(14), dp(14), dp(22))
        }
        root.addView(card, lp)
        setContentView(root)
        updateModeUI()
    }

    private fun makeActionButton(label: String, bgHex: String, onClick: () -> Unit): Button {
        return Button(this).apply {
            text = label
            isAllCaps = false
            setTextColor(Color.WHITE)
            textSize = 14f
            background = GradientDrawable().apply {
                setColor(Color.parseColor(bgHex))
                cornerRadius = dp(12).toFloat()
            }
            setOnClickListener { onClick() }
        }
    }

    private fun refreshWakeButtons() {
        val enabled = WakeWordService.isEnabledPref(this) || WakeWordService.isRunning.get()
        val useBt = WakeWordService.isUseBtMicPref(this)
        wakeToggleBtn.text = if (enabled) "🟢 常驻「你好小灵」: 开" else "⚪ 常驻「你好小灵」: 关"
        (wakeToggleBtn.background as? GradientDrawable)?.setColor(
            Color.parseColor(if (enabled) "#14532D" else "#1E293B")
        )
        wakeMicBtn.text = if (useBt) "🎧 耳机麦常驻" else "📱 手机麦监听"
    }

    private fun updateModeUI() {
        when (mode) {
            MODE_ENROLL -> {
                titleView.text = "🔐 专属声纹与触发词录制"
                phraseRow.visibility = View.VISIBLE
                resetBtn.visibility = View.VISIBLE
                primaryBtn.text = if (recording.get()) "⏹ 说完了，立即提交" else "🎙️ 开始连录（复读 5 遍）"
                secondaryBtn.text = "🎙️ 回到对话"
                if (!recording.get()) {
                    statusView.text = "已录 $enrolledCount / 5 遍（录满 3 遍自动启用声纹保护）"
                    detailView.text = "建议听见「叮」声后说 2～3 秒自然句（如「你好小灵，帮我看看今天安排」），声纹最稳。"
                }
            }
            MODE_VERIFY -> {
                titleView.text = "🧪 声纹识别自测"
                phraseRow.visibility = View.GONE
                resetBtn.visibility = View.GONE
                primaryBtn.text = if (recording.get()) "⏹ 说完了，立即校验" else "🎙️ 再试说一句"
                secondaryBtn.text = "🔐 返回录制"
            }
            else -> {
                titleView.text = "🎙️ 随身总管"
                phraseRow.visibility = View.GONE
                resetBtn.visibility = View.GONE
                primaryBtn.text = if (recording.get()) "⏹ 说完了，立即发送" else "🎙️ 再说一句"
                secondaryBtn.text = "🔐 声纹设置"
            }
        }
    }

    private fun hasRecordPermission(): Boolean {
        return checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
    }

    private fun ensureRecordPermission(): Boolean {
        val perms = ArrayList<String>()
        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            perms.add(Manifest.permission.RECORD_AUDIO)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
            checkSelfPermission(Manifest.permission.BLUETOOTH_CONNECT) != PackageManager.PERMISSION_GRANTED
        ) {
            perms.add(Manifest.permission.BLUETOOTH_CONNECT)
        }
        if (perms.isNotEmpty()) {
            requestPermissions(perms.toTypedArray(), REQ_PERMS)
            statusView.text = "请先授予麦克风与蓝牙连接权限"
            return false
        }
        return true
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_PERMS) {
            if (hasRecordPermission()) {
                if (mode == MODE_TALK) {
                    startCaptureRound()
                } else {
                    updateModeUI()
                }
            } else {
                statusView.text = "未获得录音权限，无法使用耳机语音输入"
            }
        }
    }

    private fun readHubUrl(): String {
        val raw = getSharedPreferences("meshpilot", MODE_PRIVATE).getString("hub_url", "")?.trim() ?: ""
        if (raw.isEmpty()) return ""
        return if (raw.endsWith("/")) raw else "$raw/"
    }

    private fun readAuthHeaders(hubUrl: String): Pair<String, String> {
        val password = getSharedPreferences("meshpilot", MODE_PRIVATE).getString("auto_password", "")?.trim() ?: ""
        val cookie = try {
            CookieManager.getInstance().getCookie(hubUrl) ?: ""
        } catch (_: Exception) {
            ""
        }.ifBlank {
            getSharedPreferences("meshpilot_notify", MODE_PRIVATE).getString("auth_cookie", "") ?: ""
        }
        return cookie to password
    }

    private fun applyAuth(conn: HttpURLConnection, hubUrl: String) {
        val (cookie, password) = readAuthHeaders(hubUrl)
        if (password.isNotEmpty()) {
            conn.setRequestProperty("Authorization", "Bearer $password")
        }
        if (cookie.isNotEmpty()) {
            conn.setRequestProperty("Cookie", cookie)
        }
    }

    private fun refreshVoiceprintStatus() {
        val hubUrl = readHubUrl()
        if (hubUrl.isEmpty()) {
            badgeView.text = "未登录 Link"
            return
        }
        Thread {
            var conn: HttpURLConnection? = null
            try {
                conn = (URL("${hubUrl}hub/api/voice/voiceprint").openConnection() as HttpURLConnection).apply {
                    requestMethod = "GET"
                    connectTimeout = 6000
                    readTimeout = 6000
                    applyAuth(this, hubUrl)
                }
                if (conn.responseCode != 200) return@Thread
                val body = conn.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
                val root = JSONObject(body)
                enrolledCount = root.optInt("sampleCount", 0)
                val adaptiveCount = root.optInt("adaptiveCount", 0)
                val modelMismatch = root.optBoolean("modelMismatch", false)
                voiceprintEnabled = root.optBoolean("enabled", false)
                val engine = root.optJSONObject("engine")
                val speakerReady = engine?.optBoolean("speakerReady", false) ?: false
                val sttReady = engine?.optBoolean("sttReady", false) ?: false
                val badge = when {
                    !speakerReady || !sttReady -> "引擎加载中"
                    modelMismatch -> "需升级重录声纹"
                    voiceprintEnabled && adaptiveCount > 0 -> "声纹已保护 · ${enrolledCount}铁锚+${adaptiveCount}学习"
                    voiceprintEnabled -> "声纹已保护 · ${enrolledCount}样本"
                    enrolledCount > 0 -> "已录 ${enrolledCount}/3 遍"
                    else -> "未录声纹"
                }
                mainHandler.post {
                    if (destroyed.get()) return@post
                    badgeView.text = badge
                    if (mode == MODE_ENROLL && !recording.get()) {
                        updateModeUI()
                    }
                }
            } catch (e: Exception) {
                Log.w(TAG, "获取声纹状态失败: ${e.message}")
            } finally {
                conn?.disconnect()
            }
        }.start()
    }

    private fun clearVoiceprintSamples() {
        val hubUrl = readHubUrl()
        if (hubUrl.isEmpty()) return
        statusView.text = "正在清空已有声纹…"
        Thread {
            var conn: HttpURLConnection? = null
            try {
                conn = (URL("${hubUrl}hub/api/voice/voiceprint").openConnection() as HttpURLConnection).apply {
                    requestMethod = "DELETE"
                    connectTimeout = 6000
                    readTimeout = 6000
                    applyAuth(this, hubUrl)
                }
                val ok = conn.responseCode in 200..299
                mainHandler.post {
                    if (destroyed.get()) return@post
                    if (ok) {
                        enrolledCount = 0
                        voiceprintEnabled = false
                        badgeView.text = "未录声纹"
                        statusView.text = "已清空旧声纹，点击下方按钮重新复读 5 遍。"
                        detailView.text = "建议戴着常用的 Bose 耳机在正常语速下录制。"
                    } else {
                        statusView.text = "清空声纹失败（HTTP ${conn.responseCode}）"
                    }
                }
            } catch (e: Exception) {
                mainHandler.post { statusView.text = "清空失败：${e.message}" }
            } finally {
                conn?.disconnect()
            }
        }.start()
    }

    private fun startCaptureRound() {
        if (destroyed.get()) return
        if (!ensureRecordPermission()) return
        if (!recording.compareAndSet(false, true)) return
        stopRequested.set(false)

        val currentMode = mode
        val phrase = phraseInput.text?.toString()?.trim()?.ifEmpty { "嘿总管" } ?: "嘿总管"
        if (currentMode == MODE_ENROLL) {
            getSharedPreferences("meshpilot_voice", MODE_PRIVATE).edit().putString("wake_phrase", phrase).apply()
        }

        mainHandler.post {
            updateModeUI()
            levelBar.progress = 0
            statusView.text = "⏳ 正在唤醒蓝牙耳机麦克风…"
            detailView.text = "Bose 耳机切麦通常需 1～2 秒，听到「叮」声再开口即可一字不落"
        }

        workerThread = Thread({
            val outcome = recordUtteranceWav(
                currentMode = currentMode,
                phrase = phrase,
                maxDurationMs = if (currentMode == MODE_ENROLL) 8000L else 20000L
            )
            recording.set(false)
            if (destroyed.get()) return@Thread
            if (outcome.wavBytes == null || outcome.wavBytes.size <= 44 || !outcome.hasSpeech) {
                mainHandler.post {
                    updateModeUI()
                    statusView.text = if (!outcome.hasSpeech) {
                        "未检测到你说话（已自动过滤环境噪音），请听到「叮」声后再开口"
                    } else {
                        "未采集到声音，请听到「叮」声后再开口重试"
                    }
                }
                return@Thread
            }
            uploadAndHandle(currentMode, phrase, outcome.wavBytes, outcome.micChannel)
        }, "LinkVoiceCapture").apply {
            isDaemon = true
            start()
        }
    }

    private fun playCueTone(isStart: Boolean, viaVoiceCall: Boolean) {
        try {
            val stream = if (viaVoiceCall) AudioManager.STREAM_VOICE_CALL else AudioManager.STREAM_MUSIC
            val tone = if (isStart) ToneGenerator.TONE_PROP_BEEP else ToneGenerator.TONE_PROP_ACK
            val tg = ToneGenerator(stream, 68)
            tg.startTone(tone, if (isStart) 90 else 65)
            mainHandler.postDelayed({
                try {
                    tg.release()
                } catch (_: Exception) {
                }
            }, 260L)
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

    private fun acquireBluetoothMic(): Pair<AudioDeviceInfo?, String> {
        val am = audioManager ?: return null to ""
        return try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val devs = am.availableCommunicationDevices
                val bt = devs.firstOrNull {
                    it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                        it.type == AudioDeviceInfo.TYPE_BLE_HEADSET
                }
                if (bt != null) {
                    val label = bt.productName?.toString()?.trim()?.ifEmpty { "蓝牙耳机" } ?: "蓝牙耳机"
                    am.mode = AudioManager.MODE_IN_COMMUNICATION
                    val ok = am.setCommunicationDevice(bt)
                    if (ok) {
                        val btIn = findBluetoothInputDevice()
                        return btIn to label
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
                val btIn = findBluetoothInputDevice()
                val label = btIn?.productName?.toString()?.trim()?.ifEmpty { "蓝牙耳机" } ?: "蓝牙耳机"
                return btIn to label
            }
            null to ""
        } catch (e: Exception) {
            Log.w(TAG, "切换蓝牙麦克风失败，回退手机本机麦: ${e.message}")
            null to ""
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

    private fun getOrCreateSpeechGate(): NeuralSpeechGate? {
        speechGate?.let { return it }
        return try {
            val g = NeuralSpeechGate.create(assets)
            speechGate = g
            g
        } catch (e: Exception) {
            Log.e(TAG, "初始化神经降噪/Silero VAD 门控失败: ${e.message}", e)
            null
        }
    }

    @SuppressLint("MissingPermission")
    private fun recordUtteranceWav(currentMode: String, phrase: String, maxDurationMs: Long): CaptureOutcome {
        val gate = getOrCreateSpeechGate()
            ?: return CaptureOutcome(wavBytes = null, hasSpeech = false, micChannel = "phone-mic")
        gate.reset()

        val (btInput, btLabel) = acquireBluetoothMic()
        val wantBt = btLabel.isNotEmpty()
        if (wantBt) {
            mainHandler.post {
                statusView.text = "⏳ 正在唤醒 $btLabel 麦克风…"
                detailView.text = "正在等待耳机蓝牙通话麦就绪，听到「叮」声再说话"
            }
        }
        val sampleRate = NeuralSpeechGate.SAMPLE_RATE
        val minBuf = AudioRecord.getMinBufferSize(
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)

        var recorder: AudioRecord? = null
        var hwEffects: NeuralSpeechGate.HardwareEffectsHandle? = null
        var routedBt = false
        try {
            val source = if (wantBt) MediaRecorder.AudioSource.VOICE_COMMUNICATION else MediaRecorder.AudioSource.VOICE_RECOGNITION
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
            if (recorder.state != AudioRecord.STATE_INITIALIZED) {
                return CaptureOutcome(wavBytes = null, hasSpeech = false, micChannel = "phone-mic")
            }
            if (btInput != null) {
                recorder.setPreferredDevice(btInput)
            }
            hwEffects = NeuralSpeechGate.attachHardwareEffects(recorder.audioSessionId)

            val pcmOut = ByteArrayOutputStream(sampleRate * 2 * 6)
            val handshakeChunk = ShortArray(1600) // 100ms
            val vadChunk = ShortArray(NeuralSpeechGate.VAD_WINDOW) // 32ms
            recorder.startRecording()

            // 等待蓝牙耳机 SCO 麦克风真正握手完成（Bose Open Earbuds Ultra 通常需要 1.0~1.8 秒）
            var activeMicLabel = "手机麦克风"
            if (wantBt) {
                val waitStart = System.currentTimeMillis()
                var nonZeroFrames = 0
                while (!destroyed.get() && !stopRequested.get()) {
                    val read = recorder.read(handshakeChunk, 0, handshakeChunk.size)
                    val routed = recorder.routedDevice
                    val isBtNow = routed != null && (
                        routed.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                            (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && routed.type == AudioDeviceInfo.TYPE_BLE_HEADSET)
                        )
                    if (isBtNow) {
                        routedBt = true
                        activeMicLabel = routed?.productName?.toString()?.trim()?.ifEmpty { btLabel } ?: btLabel
                    }
                    if (read > 0) {
                        var sumSq = 0.0
                        for (i in 0 until read) {
                            val s = handshakeChunk[i].toInt()
                            sumSq += s.toDouble() * s.toDouble()
                        }
                        val rms = sqrt(sumSq / read.toDouble())
                        if (rms >= 3.0) nonZeroFrames++
                    }
                    val waited = System.currentTimeMillis() - waitStart
                    if ((routedBt && nonZeroFrames >= 2 && waited >= 450L) || waited >= 2400L) {
                        break
                    }
                }
                if (!routedBt) {
                    val routed = recorder.routedDevice
                    activeMicLabel = routed?.productName?.toString()?.trim()?.ifEmpty { "手机麦克风" } ?: "手机麦克风"
                }
                recorder.read(handshakeChunk, 0, handshakeChunk.size)
            }

            val micChannel = if (routedBt) "bose-ultra" else "phone-mic"
            if (destroyed.get() || stopRequested.get()) {
                try {
                    recorder.stop()
                } catch (_: Exception) {
                }
                return CaptureOutcome(wavBytes = null, hasSpeech = false, micChannel = micChannel)
            }

            // 耳机麦真正就绪：响一声清晰「叮」+ 微震，并明确显示当前收音设备名
            playCueTone(isStart = true, viaVoiceCall = routedBt)
            val micBadge = if (routedBt) "🎧 $activeMicLabel" else "📱 $activeMicLabel"
            mainHandler.post {
                statusView.text = when (currentMode) {
                    MODE_ENROLL -> "🟢 麦已开，请复读第 ${enrolledCount + 1} 遍：「$phrase」"
                    MODE_VERIFY -> "🟢 麦已开，请试说一句验证声纹…"
                    else -> "🟢 麦已开，请讲…"
                }
                detailView.text = "当前收音：$micBadge · 神经降噪+VAD 开启，说完自动发"
            }

            // 跳过「叮」提示音本身约 160ms，防止提示音被录进声纹特征里
            val skipUntil = System.currentTimeMillis() + 160L
            while (!destroyed.get() && !stopRequested.get() && System.currentTimeMillis() < skipUntil) {
                recorder.read(vadChunk, 0, vadChunk.size)
            }

            val startMs = System.currentTimeMillis()
            var activeSpeechMs = 0L
            var lastSpeechMs = startMs
            var frameCount = 0

            while (!destroyed.get() && !stopRequested.get()) {
                val read = recorder.read(vadChunk, 0, vadChunk.size)
                if (read <= 0) continue
                frameCount++

                for (i in 0 until read) {
                    val s = vadChunk[i].toInt()
                    pcmOut.write(s and 0xff)
                    pcmOut.write((s shr 8) and 0xff)
                }
                val decision = gate.processPcm(vadChunk, read)
                val now = System.currentTimeMillis()
                if (decision.isSpeech) {
                    activeSpeechMs += (read * 1000L) / sampleRate
                    lastSpeechMs = now
                }
                if (frameCount % 3 == 0) {
                    val uiLevel = min(100, ((decision.denoisedRms / 3800.0) * 100.0).toInt())
                    mainHandler.post { levelBar.progress = uiLevel }
                }

                val speechConfirmed = activeSpeechMs >= 256L
                val elapsed = now - startMs
                // 神经降噪 + Silero VAD v5 判定说完后，停顿 1.05s 自动干脆停麦
                if (speechConfirmed && (now - lastSpeechMs) >= 1050L && elapsed >= 900L) {
                    break
                }
                if (!speechConfirmed && elapsed >= 6500L) {
                    break
                }
                if (elapsed >= maxDurationMs) {
                    break
                }
            }

            playCueTone(isStart = false, viaVoiceCall = routedBt)
            try {
                recorder.stop()
            } catch (_: Exception) {
            }
            val pcmBytes = pcmOut.toByteArray()
            val hasSpeech = activeSpeechMs >= 256L
            Log.i(TAG, "浮层神经VAD收音完成: mode=$currentMode channel=$micChannel hasSpeech=$hasSpeech speechMs=$activeSpeechMs bytes=${pcmBytes.size}")
            if (pcmBytes.size < 3200 || !hasSpeech) {
                return CaptureOutcome(wavBytes = null, hasSpeech = false, micChannel = micChannel)
            }
            return CaptureOutcome(
                wavBytes = wrapPcmAsWav(pcmBytes, sampleRate),
                hasSpeech = true,
                micChannel = micChannel
            )
        } catch (e: Exception) {
            Log.w(TAG, "录音采集失败: ${e.message}")
            return CaptureOutcome(wavBytes = null, hasSpeech = false, micChannel = if (routedBt) "bose-ultra" else "phone-mic")
        } finally {
            try {
                hwEffects?.release()
            } catch (_: Exception) {
            }
            try {
                recorder?.release()
            } catch (_: Exception) {
            }
            // 录音结束瞬间立即释放 SCO 通道，等 260ms 让 Bose 稳稳切回高音质 A2DP 立体声再播报
            releaseBluetoothMic()
            try {
                Thread.sleep(260L)
            } catch (_: InterruptedException) {
            }
            mainHandler.post { levelBar.progress = 0 }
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
        header[20] = 1; header[21] = 0 // PCM
        header[22] = 1; header[23] = 0 // Mono
        writeIntLE(header, 24, sampleRate)
        writeIntLE(header, 28, byteRate)
        header[32] = 2; header[33] = 0 // BlockAlign
        header[34] = 16; header[35] = 0 // BitsPerSample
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

    private fun uploadAndHandle(currentMode: String, phrase: String, wavBytes: ByteArray, micChannel: String) {
        val hubUrl = readHubUrl()
        if (hubUrl.isEmpty()) {
            mainHandler.post {
                updateModeUI()
                statusView.text = "尚未配置 Link 服务器，请先打开 Link 主界面登录。"
            }
            return
        }

        mainHandler.post {
            updateModeUI()
            statusView.text = when (currentMode) {
                MODE_ENROLL -> "正在提取声纹特征并校验清晰度…"
                MODE_VERIFY -> "正在比对声纹特征…"
                else -> "正在验声纹并交给随身总管…"
            }
        }

        val encPhrase = URLEncoder.encode(phrase, "UTF-8")
        val encSource = URLEncoder.encode(micChannel, "UTF-8")
        val endpoint = when (currentMode) {
            MODE_ENROLL -> "${hubUrl}hub/api/voice/voiceprint/enroll?phrase=$encPhrase&source=$encSource"
            MODE_VERIFY -> "${hubUrl}hub/api/voice/voiceprint/verify"
            else -> "${hubUrl}hub/api/voice/audio-turn?source=$encSource&ackWaitMs=25000"
        }

        var conn: HttpURLConnection? = null
        try {
            conn = (URL(endpoint).openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 10000
                readTimeout = 35000
                doOutput = true
                setRequestProperty("Content-Type", "audio/wav")
                applyAuth(this, hubUrl)
            }
            conn.outputStream.use { it.write(wavBytes) }
            val code = conn.responseCode
            val stream = if (code in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() } ?: ""
            val root = if (body.isNotBlank()) JSONObject(body) else JSONObject()

            if (code !in 200..299) {
                val errMsg = root.optString("error", "请求失败 HTTP $code")
                mainHandler.post {
                    statusView.text = "执行失败：$errMsg"
                }
                announcer?.speakDirect("出了点问题，$errMsg", 1.25)
                return
            }

            val spoken = root.optString("spokenText", "").trim()
            val rate = root.optDouble("speechRate", 1.25)
            val transcript = root.optString("transcript", "").trim()

            when (currentMode) {
                MODE_ENROLL -> {
                    val ok = root.optBoolean("ok", false)
                    if (ok) {
                        enrolledCount = root.optInt("sampleCount", enrolledCount + 1)
                        voiceprintEnabled = root.optBoolean("enabled", voiceprintEnabled)
                    }
                    val selfScore = root.optDouble("selfCheckScore", 0.0)
                    val scoreText = if (selfScore > 0.01) " · 匹配度 ${(selfScore * 100).toInt()}%" else ""
                    mainHandler.post {
                        badgeView.text = if (voiceprintEnabled) "声纹已保护 · ${enrolledCount}样本" else "已录 ${enrolledCount}/3 遍"
                        statusView.text = spoken.ifEmpty { "第 $enrolledCount 遍已录入" }
                        detailView.text = "听写：「$transcript」$scoreText"
                        updateModeUI()
                    }
                    val shouldLoop = autoContinueEnroll && enrolledCount < 5
                    announcer?.speakDirect(spoken, rate) {
                        if (shouldLoop && !destroyed.get()) {
                            mainHandler.postDelayed({ startCaptureRound() }, 350L)
                        } else {
                            autoContinueEnroll = false
                        }
                    }
                }
                MODE_VERIFY -> {
                    val verified = root.optBoolean("verified", false)
                    val score = (root.optDouble("score", 0.0) * 100).toInt()
                    val centroid = (root.optDouble("centroidScore", 0.0) * 100).toInt()
                    val best = (root.optDouble("bestSampleScore", 0.0) * 100).toInt()
                    val threshold = (root.optDouble("threshold", 0.45) * 100).toInt()
                    mainHandler.post {
                        statusView.text = if (verified) "✅ 本人声纹通过（$score% / 阈值 $threshold%）" else "⛔ 声纹未通过（$score% / 阈值 $threshold%）"
                        detailView.text = "听写：「$transcript」 · 质心 $centroid% / 最佳样本 $best%"
                    }
                    announcer?.speakDirect(spoken, rate)
                }
                else -> {
                    val action = root.optString("action", "")
                    val verified = root.optBoolean("verified", true)
                    val vpScore = (root.optDouble("voiceprintScore", 0.0) * 100).toInt()
                    val scoreHint = if (vpScore > 0) " · 声纹 $vpScore%" else ""
                    mainHandler.post {
                        statusView.text = spoken.ifEmpty { "已交给随身总管处理" }
                        detailView.text = if (!verified) {
                            "⛔ 已拦截非本人语音（声纹 $vpScore%）"
                        } else {
                            "你说：「$transcript」$scoreHint"
                        }
                    }
                    val autoDismiss = action == "async" || action == "todo" || action == "cancel" || action == "direct"
                    val isWakeOnly = action == "wake_ack"
                    announcer?.speakDirect(spoken, rate) {
                        if (destroyed.get()) return@speakDirect
                        if (isWakeOnly) {
                            // 只喊了一声触发词，播完“在呢，请讲”后立刻无缝继续听下一句指令
                            mainHandler.postDelayed({ startCaptureRound() }, 250L)
                        } else if (autoDismiss) {
                            mainHandler.postDelayed({
                                if (!recording.get() && !destroyed.get()) finish()
                            }, 1600L)
                        }
                    }
                }
            }
        } catch (e: Exception) {
            Log.w(TAG, "上传语音请求异常: ${e.message}")
            mainHandler.post {
                statusView.text = "连接 Link 服务端失败：${e.message}"
            }
        } finally {
            conn?.disconnect()
        }
    }

    companion object {
        private const val TAG = "LinkVoiceAssist"
        private const val REQ_PERMS = 2048
        const val EXTRA_MODE = "mode"
        const val MODE_TALK = "talk"
        const val MODE_ENROLL = "enroll"
        const val MODE_VERIFY = "verify"
    }
}
