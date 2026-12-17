package io.meshpilot.app

import android.Manifest
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.AudioAttributes
import android.media.RingtoneManager
import android.os.Build
import android.util.Log
import org.json.JSONArray

// 原生待办与通知弹窗管理器：负责注册系统高优弹窗渠道、持久化去重以及点击直达对应条目
object TodoNotifier {
    const val CHANNEL_NOTICE = "link_notices"
    const val CHANNEL_TODO = "link_todos"
    const val CHANNEL_VOICE = "link_voice"
    const val CHANNEL_SERVICE = "link_bg_sync_v2"
    const val SERVICE_NOTIF_ID = 10001

    private const val PREFS_NAME = "meshpilot_notify"
    private const val KEY_SEEN_IDS = "seen_ids_json"
    private const val KEY_BASELINE_READY = "baseline_ready"
    private const val MAX_SEEN_IDS = 400
    private val lock = Any()

    fun ensureChannels(context: Context) {
        val nm = context.getSystemService(NotificationManager::class.java) ?: return
        val soundUri = RingtoneManager.getDefaultUri(RingtoneManager.TYPE_NOTIFICATION)
        val audioAttrs = AudioAttributes.Builder()
            .setUsage(AudioAttributes.USAGE_NOTIFICATION)
            .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
            .build()

        val noticeChannel = NotificationChannel(
            CHANNEL_NOTICE,
            "重要通知",
            NotificationManager.IMPORTANCE_HIGH
        ).apply {
            description = "Link 云端重要通知与紧急告警（支持顶部横幅弹出与声音提醒）"
            enableVibration(true)
            vibrationPattern = longArrayOf(0, 180, 100, 180)
            setSound(soundUri, audioAttrs)
            lockscreenVisibility = Notification.VISIBILITY_PUBLIC
            setShowBadge(true)
        }

        val todoChannel = NotificationChannel(
            CHANNEL_TODO,
            "新增待办",
            NotificationManager.IMPORTANCE_HIGH
        ).apply {
            description = "Link 新增待办事项实时提醒"
            enableVibration(true)
            vibrationPattern = longArrayOf(0, 140)
            setSound(soundUri, audioAttrs)
            lockscreenVisibility = Notification.VISIBILITY_PUBLIC
            setShowBadge(true)
        }

        val voiceChannel = NotificationChannel(
            CHANNEL_VOICE,
            "随身语音汇报",
            NotificationManager.IMPORTANCE_DEFAULT
        ).apply {
            description = "随身总管后台任务完成时的耳机语音汇报记录（静音，不与耳机 TTS 语音重叠）"
            enableVibration(false)
            setSound(null, null)
            lockscreenVisibility = Notification.VISIBILITY_PUBLIC
            setShowBadge(false)
        }

        val serviceChannel = NotificationChannel(
            CHANNEL_SERVICE,
            "后台语音与消息通道",
            NotificationManager.IMPORTANCE_LOW
        ).apply {
            description = "保持与 Link 云端实时连接，下拉通知栏可直接点击「随身说话」或「录声纹」"
            setShowBadge(false)
            enableLights(false)
            enableVibration(false)
            setSound(null, null)
        }

        nm.createNotificationChannel(noticeChannel)
        nm.createNotificationChannel(todoChannel)
        nm.createNotificationChannel(voiceChannel)
        nm.createNotificationChannel(serviceChannel)
    }

    fun hasNotificationPermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
                return false
            }
        }
        val nm = context.getSystemService(NotificationManager::class.java)
        return nm?.areNotificationsEnabled() ?: true
    }

    fun buildServiceNotification(context: Context): Notification {
        ensureChannels(context)
        val openIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val pi = PendingIntent.getActivity(
            context,
            SERVICE_NOTIF_ID,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val talkIntent = Intent(context, VoiceAssistActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
            putExtra(VoiceAssistActivity.EXTRA_MODE, VoiceAssistActivity.MODE_TALK)
        }
        val talkPi = PendingIntent.getActivity(
            context,
            SERVICE_NOTIF_ID + 101,
            talkIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val enrollIntent = Intent(context, VoiceAssistActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
            putExtra(VoiceAssistActivity.EXTRA_MODE, VoiceAssistActivity.MODE_ENROLL)
        }
        val enrollPi = PendingIntent.getActivity(
            context,
            SERVICE_NOTIF_ID + 102,
            enrollIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        return Notification.Builder(context, CHANNEL_SERVICE)
            .setSmallIcon(R.drawable.ic_stat_link)
            .setContentTitle("Link 消息通道运行中")
            .setContentText("正在实时接收云端待办、通知与耳机播报")
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setContentIntent(pi)
            .addAction(Notification.Action.Builder(null, "🎙️ 随身说话", talkPi).build())
            .addAction(Notification.Action.Builder(null, "🔐 录声纹", enrollPi).build())
            .build()
    }

    fun isBaselineReady(context: Context): Boolean {
        synchronized(lock) {
            return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .getBoolean(KEY_BASELINE_READY, false)
        }
    }

    // 首次同步只把历史条目写入去重基线，避免一装上就把旧消息全部弹屏
    fun markBaseline(context: Context, ids: Collection<String>) {
        synchronized(lock) {
            val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            val list = loadSeenListLocked(prefs)
            for (id in ids) {
                if (id.isNotBlank() && !list.contains(id)) {
                    list.add(id)
                }
            }
            trimSeenListLocked(list)
            saveSeenListLocked(prefs, list, baselineReady = true)
        }
    }

    private fun notificationId(id: String) = (id.hashCode() and 0x7fffffff).let { if (it == SERVICE_NOTIF_ID) it + 1 else it }

    fun cancel(context: Context, id: String) {
        if (id.isNotBlank()) context.getSystemService(NotificationManager::class.java)?.cancel(notificationId(id))
    }

    fun notifyIfNew(
        context: Context,
        id: String,
        kind: String,
        priority: String,
        title: String,
        detail: String,
        source: String = "",
        remindedAt: Long = 0L,
        hasSession: Boolean = false
    ): Boolean {
        val cleanId = id.trim()
        val cleanTitle = title.trim()
        if (cleanId.isEmpty() || cleanTitle.isEmpty()) return false

        synchronized(lock) {
            val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            val seen = loadSeenListLocked(prefs)
            val key = if (remindedAt > 0) "$cleanId:$remindedAt" else cleanId
            if (seen.contains(key)) {
                return false
            }
            seen.add(key)
            trimSeenListLocked(seen)
            saveSeenListLocked(prefs, seen, baselineReady = true)
        }

        if (!hasNotificationPermission(context)) {
            Log.w("LinkNotify", "未获得系统通知权限，跳过弹窗 id=$cleanId")
            return false
        }

        ensureChannels(context)
        val nm = context.getSystemService(NotificationManager::class.java) ?: return false
        val isNotice = kind == "notice"
        val channelId = if (isNotice) CHANNEL_NOTICE else CHANNEL_TODO

        val prefix = if (isNotice) {
            when (priority) {
                "urgent" -> "紧急通知 · "
                "warn" -> "重要提醒 · "
                else -> "新通知 · "
            }
        } else {
            when (priority) {
                "urgent" -> "紧急待办 · "
                "high" -> "重要待办 · "
                else -> "新待办 · "
            }
        }

        val cleanDetail = detail.trim()
        val cleanSource = source.trim().removePrefix("自动化:").removePrefix("自动化：").trim()
        val bodyText = when {
            cleanDetail.isNotEmpty() -> cleanDetail
            cleanSource.isNotEmpty() -> "来源：$cleanSource"
            else -> "点击打开 Link 查看详情"
        }

        val notifId = notificationId(cleanId)
        val openIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
            putExtra(MainActivity.EXTRA_OPEN_TODO_TAB, if (isNotice) "notice" else "todo")
            putExtra(MainActivity.EXTRA_OPEN_TODO_ID, cleanId)
        }
        val pendingIntent = PendingIntent.getActivity(
            context,
            notifId,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val builder = Notification.Builder(context, channelId)
            .setSmallIcon(R.drawable.ic_stat_link)
            .setContentTitle(prefix + cleanTitle)
            .setContentText(bodyText.replace('\n', ' '))
            .setStyle(Notification.BigTextStyle().bigText(bodyText))
            .setAutoCancel(true)
            .setWhen(System.currentTimeMillis())
            .setShowWhen(true)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setCategory(if (isNotice) Notification.CATEGORY_MESSAGE else Notification.CATEGORY_REMINDER)
            .setContentIntent(pendingIntent)

        val actions = buildList {
            add("ask-ai" to "交给 AI")
            if (hasSession) {
                add("result" to "查看对话")
                add("reply" to "补充指令")
            }
        }
        for ((action, label) in actions) {
            val intent = Intent(openIntent).setAction("link.todo.$action").putExtra(MainActivity.EXTRA_TODO_ACTION, action)
            val pi = PendingIntent.getActivity(context, notifId, intent, PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
            builder.addAction(Notification.Action.Builder(null, label, pi).build())
        }
        if (cleanSource.isNotEmpty()) {
            builder.setSubText(cleanSource)
        }

        return try {
            nm.notify(notifId, builder.build())
            true
        } catch (e: SecurityException) {
            Log.w("LinkNotify", "发送系统通知被权限拦截: ${e.message}")
            false
        }
    }

    // 随身总管静音视觉记录：不发叮咚提示音、不震动，避免与蓝牙耳机 TTS 语音重叠；点击直达 Link 主界面
    fun notifyVoiceAnnouncement(
        context: Context,
        id: String,
        title: String,
        spokenText: String
    ): Boolean {
        val cleanId = id.trim()
        val cleanText = spokenText.trim()
        if (cleanId.isEmpty() || cleanText.isEmpty()) return false
        if (!hasNotificationPermission(context)) return false

        ensureChannels(context)
        val nm = context.getSystemService(NotificationManager::class.java) ?: return false
        val notifId = notificationId(cleanId)
        val openIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP
        }
        val pi = PendingIntent.getActivity(
            context,
            notifId,
            openIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        val notif = Notification.Builder(context, CHANNEL_VOICE)
            .setSmallIcon(R.drawable.ic_stat_link)
            .setContentTitle(title.ifBlank { "随身总管" })
            .setContentText(cleanText)
            .setStyle(Notification.BigTextStyle().bigText(cleanText))
            .setAutoCancel(true)
            .setOnlyAlertOnce(true)
            .setWhen(System.currentTimeMillis())
            .setShowWhen(true)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setContentIntent(pi)
            .build()
        return try {
            nm.notify(notifId, notif)
            true
        } catch (e: SecurityException) {
            Log.w("LinkNotify", "发送语音汇报通知被权限拦截: ${e.message}")
            false
        }
    }

    private fun loadSeenListLocked(prefs: android.content.SharedPreferences): MutableList<String> {
        val raw = prefs.getString(KEY_SEEN_IDS, "") ?: ""
        val out = ArrayList<String>()
        if (raw.isBlank()) return out
        try {
            val arr = JSONArray(raw)
            for (i in 0 until arr.length()) {
                val s = arr.optString(i, "")
                if (s.isNotEmpty()) out.add(s)
            }
        } catch (_: Exception) {
        }
        return out
    }

    private fun trimSeenListLocked(list: MutableList<String>) {
        while (list.size > MAX_SEEN_IDS) {
            list.removeAt(0)
        }
    }

    private fun saveSeenListLocked(
        prefs: android.content.SharedPreferences,
        list: List<String>,
        baselineReady: Boolean
    ) {
        val arr = JSONArray()
        for (id in list) arr.put(id)
        prefs.edit()
            .putString(KEY_SEEN_IDS, arr.toString())
            .putBoolean(KEY_BASELINE_READY, baselineReady)
            .apply()
    }
}
