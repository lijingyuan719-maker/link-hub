package io.meshpilot.app

import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.util.Log
import android.webkit.CookieManager
import org.json.JSONObject
import java.io.BufferedReader
import java.io.InputStreamReader
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.atomic.AtomicBoolean

// 后台实时待办与通知监听服务：通过云端 SSE 长连接 + 断线重连对账，在锁屏与后台状态下即时弹出原生系统消息
class HubNotificationService : Service() {

    private val running = AtomicBoolean(false)
    @Volatile
    private var workerThread: Thread? = null
    @Volatile
    private var activeConn: HttpURLConnection? = null
    @Volatile
    private var voiceAnnouncer: VoiceAnnouncer? = null

    override fun onCreate() {
        super.onCreate()
        TodoNotifier.ensureChannels(this)
        voiceAnnouncer = VoiceAnnouncer(applicationContext)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val notif = TodoNotifier.buildServiceNotification(this)
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                startForeground(
                    TodoNotifier.SERVICE_NOTIF_ID,
                    notif,
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
                )
            } else {
                startForeground(TodoNotifier.SERVICE_NOTIF_ID, notif)
            }
        } catch (e: Exception) {
            Log.w("LinkNotifySvc", "startForeground 异常: ${e.message}")
            stopSelf()
            return START_NOT_STICKY
        }

        if (running.compareAndSet(false, true)) {
            workerThread = Thread({ runLoop() }, "LinkHubSSE").apply {
                isDaemon = true
                start()
            }
        }
        return START_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        running.set(false)
        try {
            activeConn?.disconnect()
        } catch (_: Exception) {
        }
        workerThread?.interrupt()
        workerThread = null
        try {
            voiceAnnouncer?.shutdown()
        } catch (_: Exception) {
        }
        voiceAnnouncer = null
        super.onDestroy()
    }

    private fun readHubUrl(): String {
        val raw = getSharedPreferences("meshpilot", MODE_PRIVATE).getString("hub_url", "")?.trim() ?: ""
        if (raw.isEmpty()) return ""
        return if (raw.endsWith("/")) raw else "$raw/"
    }

    private fun readAutoPassword(): String {
        return getSharedPreferences("meshpilot", MODE_PRIVATE).getString("auto_password", "")?.trim() ?: ""
    }

    private fun readCookieHeader(hubUrl: String): String {
        val webCookie = try {
            CookieManager.getInstance().getCookie(hubUrl) ?: ""
        } catch (_: Exception) {
            ""
        }
        if (webCookie.isNotBlank()) return webCookie
        return getSharedPreferences("meshpilot_notify", MODE_PRIVATE).getString("auth_cookie", "") ?: ""
    }

    private fun saveCookieHeader(hubUrl: String, setCookies: List<String>): String {
        val pairs = ArrayList<String>()
        val cm = try { CookieManager.getInstance() } catch (_: Exception) { null }
        for (raw in setCookies) {
            val pair = raw.substringBefore(";").trim()
            if (pair.isNotEmpty()) pairs.add(pair)
            try {
                cm?.setCookie(hubUrl, raw)
            } catch (_: Exception) {
            }
        }
        try {
            cm?.flush()
        } catch (_: Exception) {
        }
        val merged = pairs.joinToString("; ")
        if (merged.isNotEmpty()) {
            getSharedPreferences("meshpilot_notify", MODE_PRIVATE)
                .edit()
                .putString("auth_cookie", merged)
                .apply()
        }
        return merged
    }

    private fun loginForCookie(hubUrl: String, password: String): String {
        if (password.isEmpty()) return ""
        var conn: HttpURLConnection? = null
        return try {
            conn = (URL("${hubUrl}hub/api/auth/login").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 8000
                readTimeout = 8000
                doOutput = true
                setRequestProperty("Content-Type", "application/json; charset=utf-8")
            }
            val payload = JSONObject().put("password", password).toString().toByteArray(Charsets.UTF_8)
            conn.outputStream.use { it.write(payload) }
            if (conn.responseCode in 200..299) {
                val cookies = conn.headerFields
                    .filterKeys { it != null && it.equals("Set-Cookie", ignoreCase = true) }
                    .values
                    .flatten()
                    .filter { it.isNotBlank() }
                saveCookieHeader(hubUrl, cookies)
            } else {
                ""
            }
        } catch (e: Exception) {
            Log.w("LinkNotifySvc", "后台自动续签 Cookie 失败: ${e.message}")
            ""
        } finally {
            conn?.disconnect()
        }
    }

    private fun runLoop() {
        var backoffMs = 3000L
        while (running.get() && !Thread.currentThread().isInterrupted) {
            val hubUrl = readHubUrl()
            if (hubUrl.isEmpty()) {
                sleepSafely(5000L)
                continue
            }
            try {
                var cookie = readCookieHeader(hubUrl)
                if (cookie.isBlank()) {
                    cookie = loginForCookie(hubUrl, readAutoPassword())
                }
                if (cookie.isBlank()) {
                    sleepSafely(8000L)
                    continue
                }

                // 每次建立/恢复连接前拉一次列表：首次建立基线，断线重连后补弹断网期间错过的通知
                val syncCode = syncTodosSnapshot(hubUrl, cookie)
                if (syncCode == 401 || syncCode == 403) {
                    val fresh = loginForCookie(hubUrl, readAutoPassword())
                    if (fresh.isNotBlank()) {
                        cookie = fresh
                        syncTodosSnapshot(hubUrl, cookie)
                    } else {
                        sleepSafely(10000L)
                        continue
                    }
                }
                // 同步随身总管语音完成播报基线，并补播断网 3 分钟内错过的新汇报
                syncVoiceAnnouncements(hubUrl, cookie)

                val connectedOk = streamEvents(hubUrl, cookie)
                backoffMs = if (connectedOk) 3000L else (backoffMs * 2).coerceAtMost(30000L)
            } catch (e: Exception) {
                Log.w("LinkNotifySvc", "SSE 监听异常，将自动重连: ${e.message}")
                backoffMs = (backoffMs * 2).coerceAtMost(30000L)
            }
            if (running.get()) {
                sleepSafely(backoffMs)
            }
        }
    }

    private fun syncTodosSnapshot(hubUrl: String, cookie: String): Int {
        var conn: HttpURLConnection? = null
        return try {
            conn = (URL("${hubUrl}hub/api/todos").openConnection() as HttpURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = 8000
                readTimeout = 10000
                setRequestProperty("Accept", "application/json")
                setRequestProperty("Cookie", cookie)
            }
            val code = conn.responseCode
            if (code != 200) return code
            val body = conn.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
            val root = JSONObject(body)
            val items = root.optJSONArray("items") ?: return 200

            if (!TodoNotifier.isBaselineReady(this)) {
                val ids = ArrayList<String>(items.length())
                for (i in 0 until items.length()) {
                    val obj = items.optJSONObject(i) ?: continue
                    val id = obj.optString("id", "")
                    val at = obj.optLong("remindedAt", 0L)
                    if (id.isNotEmpty()) ids.add(if (at > 0) "$id:$at" else id)
                }
                TodoNotifier.markBaseline(this, ids)
                return 200
            }

            // 已有基线时，对新产生的未读通知与未完成待办补弹系统通知
            for (i in 0 until items.length()) {
                val obj = items.optJSONObject(i) ?: continue
                val id = obj.optString("id", "")
                val kind = obj.optString("kind", "todo")
                val read = obj.optBoolean("read", false)
                val status = obj.optString("status", "open")
                if ((kind == "notice" && read) || (kind != "notice" && status == "done") || obj.optLong("snoozeUntil") > 0) {
                    TodoNotifier.cancel(this, id)
                    continue
                }
                val detail = buildItemDetail(obj)
                TodoNotifier.notifyIfNew(
                    context = this,
                    id = id,
                    kind = kind,
                    priority = obj.optString("priority", "normal"),
                    title = obj.optString("title", ""),
                    detail = detail,
                    source = obj.optString("source", ""),
                    remindedAt = obj.optLong("remindedAt"),
                    hasSession = obj.optString("sessionId").isNotBlank() || obj.optString("originSessionId").isNotBlank()
                )
            }
            200
        } catch (e: Exception) {
            Log.w("LinkNotifySvc", "同步待办列表失败: ${e.message}")
            -1
        } finally {
            conn?.disconnect()
        }
    }

    private fun streamEvents(hubUrl: String, cookie: String): Boolean {
        var conn: HttpURLConnection? = null
        var receivedAny = false
        try {
            conn = (URL("${hubUrl}hub/api/events").openConnection() as HttpURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = 10000
                // 云端每 15 秒发送一次 heartbeat，45 秒无字节即判定半开断线立即重连
                readTimeout = 45000
                setRequestProperty("Accept", "text/event-stream")
                setRequestProperty("Cache-Control", "no-cache")
                setRequestProperty("Cookie", cookie)
            }
            activeConn = conn
            val code = conn.responseCode
            if (code != 200) {
                Log.w("LinkNotifySvc", "SSE 握手返回 HTTP $code")
                return false
            }

            val reader = BufferedReader(InputStreamReader(conn.inputStream, Charsets.UTF_8))
            val dataBuf = StringBuilder()
            while (running.get() && !Thread.currentThread().isInterrupted) {
                val line = reader.readLine() ?: break
                receivedAny = true
                when {
                    line.startsWith("data:") -> {
                        if (dataBuf.isNotEmpty()) dataBuf.append('\n')
                        dataBuf.append(line.substring(5).trimStart())
                    }
                    line.isEmpty() -> {
                        if (dataBuf.isNotEmpty()) {
                            handleSsePayload(dataBuf.toString(), hubUrl, cookie)
                            dataBuf.setLength(0)
                        }
                    }
                }
            }
            return receivedAny
        } finally {
            activeConn = null
            conn?.disconnect()
        }
    }

    private fun handleSsePayload(rawJson: String, hubUrl: String, cookie: String) {
        try {
            val ev = JSONObject(rawJson)
            val evType = ev.optString("type", "")
            if (evType == "voice.announcement") {
                val data = ev.optJSONObject("data") ?: return
                val ann = data.optJSONObject("announcement") ?: data
                handleVoiceAnnouncement(ann, allowSpeak = true)
                return
            }
            if (evType != "todos.changed") return
            val data = ev.optJSONObject("data") ?: return
            val action = data.optString("action")
            if (action == "delete") {
                TodoNotifier.cancel(this, data.optString("id"))
                return
            }
            if (action == "convert" || action == "mark_all_read") {
                syncTodosSnapshot(hubUrl, cookie)
                return
            }

            val item = data.optJSONObject("item")
            if (item != null) {
                val id = item.optString("id", "")
                val kind = item.optString("kind", "todo")
                val read = item.optBoolean("read", false)
                val status = item.optString("status", "open")
                if ((kind == "notice" && read) || (kind != "notice" && status == "done") || item.optLong("snoozeUntil") > 0) {
                    TodoNotifier.cancel(this, id)
                    return
                }
                if (action != "create" && action != "remind") return
                TodoNotifier.notifyIfNew(
                    context = this,
                    id = id,
                    kind = kind,
                    priority = item.optString("priority", "normal"),
                    title = item.optString("title", ""),
                    detail = buildItemDetail(item),
                    source = item.optString("source", ""),
                    remindedAt = item.optLong("remindedAt"),
                    hasSession = item.optString("sessionId").isNotBlank() || item.optString("originSessionId").isNotBlank()
                )
            } else {
                // 兼容尚未携带 item 字段的旧服务端
                syncTodosSnapshot(hubUrl, cookie)
            }
        } catch (e: Exception) {
            Log.w("LinkNotifySvc", "解析 SSE 事件失败: ${e.message}")
        }
    }

    private fun syncVoiceAnnouncements(hubUrl: String, cookie: String) {
        val announcer = voiceAnnouncer ?: return
        var conn: HttpURLConnection? = null
        try {
            val baselineReady = announcer.isBaselineReady()
            val after = if (baselineReady) announcer.getLastSeq() else 0L
            val query = if (baselineReady) "after=$after&limit=10" else "limit=1"
            conn = (URL("${hubUrl}hub/api/voice/announcements?$query").openConnection() as HttpURLConnection).apply {
                requestMethod = "GET"
                connectTimeout = 8000
                readTimeout = 8000
                setRequestProperty("Accept", "application/json")
                setRequestProperty("Cookie", cookie)
            }
            if (conn.responseCode != 200) return
            val body = conn.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
            val root = JSONObject(body)
            val latestSeq = root.optLong("latestSeq", 0L)
            if (!baselineReady) {
                announcer.markBaselineSeq(latestSeq)
                return
            }
            val arr = root.optJSONArray("announcements") ?: return
            val nowMs = System.currentTimeMillis()
            for (i in 0 until arr.length()) {
                val ann = arr.optJSONObject(i) ?: continue
                val createdAt = ann.optLong("createdAt", 0L)
                // 仅补播 3 分钟内新产生的完成播报，避免断网很久重连后刷屏打扰
                val fresh = createdAt <= 0L || (nowMs - createdAt) <= 180_000L
                handleVoiceAnnouncement(ann, allowSpeak = fresh)
            }
            if (latestSeq > announcer.getLastSeq()) {
                announcer.markBaselineSeq(latestSeq)
            }
        } catch (e: Exception) {
            Log.w("LinkNotifySvc", "同步语音播报列表失败: ${e.message}")
        } finally {
            conn?.disconnect()
        }
    }

    private fun handleVoiceAnnouncement(ann: JSONObject, allowSpeak: Boolean) {
        val seq = ann.optLong("seq", 0L)
        val spokenText = ann.optString("spokenText", "").trim()
        if (spokenText.isEmpty()) return
        val speechRate = ann.optDouble("speechRate", 1.25)
        val taskLabel = ann.optString("taskLabel", "").trim()
        val kind = ann.optString("kind", "task_done")

        val announcer = voiceAnnouncer
        if (allowSpeak && announcer != null) {
            announcer.announce(seq, spokenText, speechRate)
        } else if (seq > 0L && announcer != null) {
            announcer.markBaselineSeq(seq)
        }

        // 同时落一条轻量视觉通知，方便摘下耳机后一键点回随身总管对话看详情
        val title = when {
            taskLabel.isNotEmpty() -> "随身总管 · $taskLabel"
            kind == "task_failed" -> "随身总管 · 执行异常"
            else -> "随身总管 · 任务完成"
        }
        val notifId = if (seq > 0L) "voice_$seq" else ann.optString("id", "voice_${System.currentTimeMillis()}")
        TodoNotifier.notifyVoiceAnnouncement(
            context = this,
            id = notifId,
            title = title,
            spokenText = spokenText
        )
    }

    private fun buildItemDetail(obj: JSONObject): String {
        val detail = obj.optString("detail", "").trim()
        val dueAt = obj.optString("dueAt", "").trim()
        return when {
            dueAt.isNotEmpty() && detail.isNotEmpty() -> "截止：$dueAt\n$detail"
            detail.isNotEmpty() -> detail
            dueAt.isNotEmpty() -> "截止：$dueAt"
            else -> ""
        }
    }

    private fun sleepSafely(ms: Long) {
        try {
            Thread.sleep(ms)
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        }
    }

    companion object {
        fun ensureStarted(context: Context) {
            try {
                val appCtx = context.applicationContext
                val intent = Intent(appCtx, HubNotificationService::class.java)
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    appCtx.startForegroundService(intent)
                } else {
                    appCtx.startService(intent)
                }
            } catch (e: Exception) {
                Log.w("LinkNotifySvc", "拉起后台推送服务受限: ${e.message}")
            }
        }
    }
}
