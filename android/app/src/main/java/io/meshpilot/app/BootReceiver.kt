package io.meshpilot.app

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

// 开机与应用升级后自动恢复后台消息监听服务
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        val act = intent?.action ?: return
        if (act == Intent.ACTION_BOOT_COMPLETED || act == Intent.ACTION_MY_PACKAGE_REPLACED) {
            val hubUrl = context.getSharedPreferences("meshpilot", Context.MODE_PRIVATE)
                .getString("hub_url", "")?.trim() ?: ""
            if (hubUrl.isNotEmpty()) {
                HubNotificationService.ensureStarted(context)
            }
        }
    }
}
