package io.meshpilot.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.DownloadManager
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.provider.Settings
import android.util.Log
import android.view.View
import android.view.WindowInsetsController
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.URLUtil
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Toast
import android.window.OnBackInvokedCallback
import android.window.OnBackInvokedDispatcher
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.security.MessageDigest
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

// Link Android 客户端主页面：原生 WebView 外壳 + 服务端配置 + 持久 Cookie + 文件上传 + 原生通知栏推送与直达跳转
class MainActivity : Activity() {

    companion object {
        const val EXTRA_OPEN_TODO_TAB = "open_todo_tab"
        const val EXTRA_OPEN_TODO_ID = "open_todo_id"
        const val EXTRA_TODO_ACTION = "todo_action"
        private const val REQ_FILE_CHOOSER = 1001
        private const val REQ_POST_NOTIFICATIONS = 1002
    }

    private lateinit var webView: WebView
    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private var backCallback: OnBackInvokedCallback? = null
    private var pendingTodoTab: String? = null
    private var pendingTodoId: String? = null
    private var pendingTodoAction: String? = null
    private val updateInFlight = AtomicBoolean(false)
    @Volatile
    private var pendingInstallAfterPermission = false

    private fun currentVersionInfo(): Pair<String, Long> {
        return try {
            val pi = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                packageManager.getPackageInfo(packageName, PackageManager.PackageInfoFlags.of(0))
            } else {
                @Suppress("DEPRECATION")
                packageManager.getPackageInfo(packageName, 0)
            }
            val ver = pi.versionName ?: "1.0.3"
            val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) pi.longVersionCode else {
                @Suppress("DEPRECATION")
                pi.versionCode.toLong()
            }
            ver to code
        } catch (_: Exception) {
            "1.0.3" to 4L
        }
    }

    private fun buildNativeInfoJson(): String {
        val (ver, code) = currentVersionInfo()
        return JSONObject()
            .put("platform", "android")
            .put("version", ver)
            .put("build", code)
            .put("supportsSelfUpdate", true)
            .toString()
    }

    private fun injectNativeAppInfo() {
        val json = buildNativeInfoJson()
        webView.evaluateJavascript("window.__LINK_NATIVE_APP__ = $json;", null)
    }

    private fun emitUpdateProgress(state: String, progress: Int, message: String) {
        val payload = JSONObject()
            .put("state", state)
            .put("progress", progress)
            .put("message", message)
            .toString()
        runOnUiThread {
            if (!isFinishing && !isDestroyed) {
                webView.evaluateJavascript(
                    "window.__linkNativeUpdateProgress && window.__linkNativeUpdateProgress($payload);",
                    null
                )
            }
        }
    }

    private fun prefs() = getSharedPreferences("meshpilot", MODE_PRIVATE)

    private fun configuredHubUrl(): String {
        val raw = prefs().getString("hub_url", "")?.trim() ?: ""
        if (raw.isEmpty()) return ""
        return if (raw.endsWith("/")) raw else "$raw/"
    }

    private fun configuredPassword(): String {
        return prefs().getString("auto_password", "")?.trim() ?: ""
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        TodoNotifier.ensureChannels(this)
        captureTodoTargetFromIntent(intent)

        webView = WebView(this)
        setContentView(webView)
        applySystemBarsTheme(false)

        webView.addJavascriptInterface(AndroidBridge(), "AgentHubAndroid")
        webView.addJavascriptInterface(SetupBridge(), "MeshPilotSetup")

        val cm = CookieManager.getInstance()
        cm.setAcceptCookie(true)
        cm.setAcceptThirdPartyCookies(webView, true)

        webView.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            databaseEnabled = true
            cacheMode = WebSettings.LOAD_DEFAULT
            useWideViewPort = true
            loadWithOverviewMode = true
            allowFileAccess = true
            userAgentString = "$userAgentString LinkAndroid/1.0"
        }

        webView.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val uri = request.url
                val targetHost = try { Uri.parse(configuredHubUrl()).host } catch (_: Exception) { null }
                if (!targetHost.isNullOrEmpty() && uri.host == targetHost) {
                    return false
                }
                startActivity(Intent(Intent.ACTION_VIEW, uri))
                return true
            }

            override fun onReceivedError(
                view: WebView,
                request: WebResourceRequest,
                error: WebResourceError
            ) {
                if (request.isForMainFrame) {
                    val hub = configuredHubUrl()
                    val offlineHtml = """
                        <!doctype html><html lang="zh-CN"><head><meta charset="utf-8"/>
                        <meta name="viewport" content="width=device-width,initial-scale=1"/>
                        <style>
                          body{font-family:sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;background:#f7f8fa;color:#181c25;}
                          .card{text-align:center;padding:28px 24px;background:#fff;border-radius:16px;box-shadow:0 6px 24px rgba(0,0,0,.08);max-width:310px;}
                          button{margin-top:12px;background:#1664ff;color:#fff;border:none;padding:10px 20px;border-radius:10px;font-size:14px;}
                          .ghost{background:#eef1f6;color:#333;margin-left:8px;}
                        </style></head><body><div class="card">
                          <h3>暂未连接到 Link 中枢</h3>
                          <p style="font-size:13px;color:#687082;">请检查当前网络或服务端地址设置</p>
                          <button onclick="location.replace('$hub')">重新连接</button>
                          <button class="ghost" onclick="MeshPilotSetup.reset()">重设地址</button>
                        </div></body></html>
                    """.trimIndent()
                    view.loadDataWithBaseURL(null, offlineHtml, "text/html", "utf-8", null)
                }
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                CookieManager.getInstance().flush()
                if (url != null && configuredHubUrl().isNotEmpty() && url.startsWith(configuredHubUrl())) {
                    injectNativeAppInfo()
                    HubNotificationService.ensureStarted(this@MainActivity)
                    flushPendingTodoTarget()
                }
            }
        }

        webView.webChromeClient = object : WebChromeClient() {
            override fun onShowFileChooser(
                webView: WebView?,
                filePathCallback: ValueCallback<Array<Uri>>,
                fileChooserParams: FileChooserParams
            ): Boolean {
                this@MainActivity.filePathCallback?.onReceiveValue(null)
                this@MainActivity.filePathCallback = filePathCallback
                return try {
                    val allowMultiple = fileChooserParams.mode == FileChooserParams.MODE_OPEN_MULTIPLE
                    val acceptTypes = fileChooserParams.acceptTypes
                        ?.map { it.trim() }
                        ?.filter { it.isNotEmpty() }
                        .orEmpty()
                    val intent = Intent(Intent.ACTION_GET_CONTENT).apply {
                        addCategory(Intent.CATEGORY_OPENABLE)
                        type = if (acceptTypes.size == 1) acceptTypes[0] else "*/*"
                        if (acceptTypes.size > 1) {
                            putExtra(Intent.EXTRA_MIME_TYPES, acceptTypes.toTypedArray())
                        }
                        putExtra(Intent.EXTRA_ALLOW_MULTIPLE, allowMultiple)
                        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                    }
                    val chooser = Intent.createChooser(intent, "选择图片或文件")
                    @Suppress("DEPRECATION")
                    startActivityForResult(chooser, REQ_FILE_CHOOSER)
                    true
                } catch (_: Exception) {
                    this@MainActivity.filePathCallback = null
                    false
                }
            }
        }

        // 支持页面内普通文档/附件下载（如对话内嵌文件卡或手动下载链接），携带登录 Cookie 交由系统 DownloadManager 落盘并弹通知栏进度
        webView.setDownloadListener { url, userAgent, contentDisposition, mimeType, _ ->
            try {
                val fileName = URLUtil.guessFileName(url, contentDisposition, mimeType)
                    .ifBlank { "download.bin" }
                val req = DownloadManager.Request(Uri.parse(url)).apply {
                    if (!mimeType.isNullOrBlank()) setMimeType(mimeType)
                    val cookie = CookieManager.getInstance().getCookie(url)
                        ?: CookieManager.getInstance().getCookie(configuredHubUrl())
                    if (!cookie.isNullOrBlank()) addRequestHeader("Cookie", cookie)
                    if (!userAgent.isNullOrBlank()) addRequestHeader("User-Agent", userAgent)
                    setTitle(fileName)
                    setDescription("正在通过 Link 下载文件")
                    setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED)
                    setDestinationInExternalPublicDir(Environment.DIRECTORY_DOWNLOADS, fileName)
                }
                val dm = getSystemService(DOWNLOAD_SERVICE) as DownloadManager
                dm.enqueue(req)
                Toast.makeText(this@MainActivity, "已开始下载：$fileName", Toast.LENGTH_SHORT).show()
            } catch (e: Exception) {
                Toast.makeText(this@MainActivity, "下载失败：${e.message}", Toast.LENGTH_LONG).show()
            }
        }

        // 启动时清理超过 10 分钟的历史残留更新缓存，避免私有缓存长期堆积旧 APK
        cleanupStaleUpdateCache()

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            backCallback = OnBackInvokedCallback { handleBackAction() }
            onBackInvokedDispatcher.registerOnBackInvokedCallback(
                OnBackInvokedDispatcher.PRIORITY_DEFAULT,
                backCallback!!
            )
            requestNotificationPermissionIfNeeded()
        }

        val hub = configuredHubUrl()
        if (hub.isEmpty()) {
            showSetupPage()
        } else {
            HubNotificationService.ensureStarted(this)
            autoLoginAndLoad(hub, configuredPassword())
        }
    }

    override fun onNewIntent(intent: Intent?) {
        super.onNewIntent(intent)
        setIntent(intent)
        captureTodoTargetFromIntent(intent)
        flushPendingTodoTarget()
    }

    private fun captureTodoTargetFromIntent(intent: Intent?) {
        val tab = intent?.getStringExtra(EXTRA_OPEN_TODO_TAB)?.trim()
        val id = intent?.getStringExtra(EXTRA_OPEN_TODO_ID)?.trim()
        if (!tab.isNullOrEmpty() || !id.isNullOrEmpty()) {
            pendingTodoTab = tab ?: "notice"
            pendingTodoId = id ?: ""
            pendingTodoAction = intent?.getStringExtra(EXTRA_TODO_ACTION)?.takeIf { it in setOf("ask-ai", "reply", "result") }
        }
    }

    private fun flushPendingTodoTarget() {
        val tab = pendingTodoTab ?: return
        val id = pendingTodoId ?: ""
        pendingTodoTab = null
        pendingTodoId = null
        val qTab = JSONObject.quote(tab)
        val qId = JSONObject.quote(id)
        val qAction = JSONObject.quote(pendingTodoAction ?: "")
        pendingTodoAction = null
        val js = """
            (function(){
              var tab = $qTab, id = $qId;
              if (window.MeshPilotTodos && typeof window.MeshPilotTodos.open === 'function') {
                window.MeshPilotTodos.open(tab, id, $qAction);
              } else {
                window.__pendingOpenTodo = { tab: tab, id: id, action: $qAction };
              }
            })();
        """.trimIndent()
        webView.post { webView.evaluateJavascript(js, null) }
    }

    private fun requestNotificationPermissionIfNeeded() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
                requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQ_POST_NOTIFICATIONS)
            }
        }
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_POST_NOTIFICATIONS && configuredHubUrl().isNotEmpty()) {
            HubNotificationService.ensureStarted(this)
        }
    }

    private fun showSetupPage() {
        val setupHtml = """
            <!doctype html><html lang="zh-CN"><head><meta charset="utf-8"/>
            <meta name="viewport" content="width=device-width,initial-scale=1"/>
            <style>
              body{font-family:sans-serif;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;background:#f7f8fa;color:#181c25;}
              .card{width:88%;max-width:340px;padding:28px 22px;background:#fff;border-radius:18px;box-shadow:0 8px 28px rgba(0,0,0,.08);}
              h2{margin:0 0 8px;font-size:20px;}
              p{margin:0 0 18px;font-size:13px;color:#687082;line-height:1.5;}
              input{width:100%;box-sizing:border-box;padding:11px 12px;border:1px solid #d7dde8;border-radius:10px;font-size:14px;margin-bottom:12px;}
              button{width:100%;padding:12px;background:#1664ff;color:#fff;border:none;border-radius:10px;font-size:15px;font-weight:600;}
            </style></head><body><div class="card">
              <h2>Link</h2>
              <p>请输入你部署的 Link (link-hub) HTTPS 服务端地址。</p>
              <input id="url" type="url" placeholder="https://your-meshpilot.example.com" />
              <button onclick="save()">连接工作台</button>
            </div><script>
              function save(){
                var u = (document.getElementById('url').value || '').trim();
                if(!u){ alert('请输入服务端地址'); return; }
                MeshPilotSetup.saveUrl(u);
              }
            </script></body></html>
        """.trimIndent()
        webView.loadDataWithBaseURL(null, setupHtml, "text/html", "utf-8", null)
    }

    private fun autoLoginAndLoad(hubUrl: String, password: String) {
        if (password.isEmpty()) {
            webView.loadUrl(hubUrl)
            return
        }
        val loginUrl = "${hubUrl}hub/api/auth/login"
        Thread {
            var conn: HttpURLConnection? = null
            try {
                conn = (URL(loginUrl).openConnection() as HttpURLConnection).apply {
                    requestMethod = "POST"
                    connectTimeout = 5000
                    readTimeout = 5000
                    doOutput = true
                    setRequestProperty("Content-Type", "application/json; charset=utf-8")
                }
                val body = JSONObject().put("password", password).toString().toByteArray(Charsets.UTF_8)
                conn.outputStream.use { it.write(body) }

                if (conn.responseCode in 200..299) {
                    val cookies = conn.headerFields
                        .filterKeys { it != null && it.equals("Set-Cookie", ignoreCase = true) }
                        .values
                        .flatten()
                        .filter { it.isNotBlank() }
                    if (cookies.isNotEmpty()) {
                        val latch = CountDownLatch(cookies.size)
                        runOnUiThread {
                            if (isFinishing || isDestroyed) {
                                repeat(cookies.size) { latch.countDown() }
                                return@runOnUiThread
                            }
                            val cm = CookieManager.getInstance()
                            for (cookieStr in cookies) {
                                cm.setCookie(hubUrl, cookieStr) { latch.countDown() }
                            }
                            cm.flush()
                        }
                        latch.await(2, TimeUnit.SECONDS)
                    }
                }
            } catch (e: Exception) {
                Log.w("MeshPilot", "autoLogin preflight failed: ${e.message}")
            } finally {
                conn?.disconnect()
                runOnUiThread {
                    if (!isFinishing && !isDestroyed) {
                        webView.loadUrl(hubUrl)
                    }
                }
            }
        }.start()
    }

    private fun handleBackAction() {
        webView.evaluateJavascript(
            "(function(){return window.__agentHubHandleBack ? window.__agentHubHandleBack() : false;})()"
        ) { result ->
            if (result == "true") return@evaluateJavascript
            if (webView.canGoBack()) webView.goBack() else finish()
        }
    }

    @Deprecated("兼容 Android 12 及以下系统返回键")
    override fun onBackPressed() {
        handleBackAction()
    }

    @Deprecated("文件选择结果回调")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        if (requestCode == REQ_FILE_CHOOSER) {
            val res: Array<Uri>? = if (resultCode == RESULT_OK && data != null) {
                val clip = data.clipData
                if (clip != null && clip.itemCount > 0) {
                    Array(clip.itemCount) { i -> clip.getItemAt(i).uri }
                } else if (data.data != null) {
                    arrayOf(data.data!!)
                } else {
                    WebChromeClient.FileChooserParams.parseResult(resultCode, data)
                }
            } else {
                null
            }
            filePathCallback?.onReceiveValue(res)
            filePathCallback = null
        } else {
            super.onActivityResult(requestCode, resultCode, data)
        }
    }

    private inner class AndroidBridge {
        @JavascriptInterface
        fun setTheme(dark: Boolean) {
            runOnUiThread {
                if (!isFinishing && !isDestroyed) applySystemBarsTheme(dark)
            }
        }

        @JavascriptInterface
        fun notifyWork(id: String, kind: String, priority: String, title: String, body: String, at: String, hasSession: Boolean) {
            TodoNotifier.notifyIfNew(applicationContext, id, kind, priority, title, body, remindedAt = at.toLong(), hasSession = hasSession)
        }

        @JavascriptInterface
        fun notifyTodo(id: String, kind: String, priority: String, title: String, body: String) {
            TodoNotifier.notifyIfNew(
                context = applicationContext,
                id = id,
                kind = kind,
                priority = priority,
                title = title,
                detail = body
            )
        }

        @JavascriptInterface
        fun ensureNotificationService() {
            if (configuredHubUrl().isNotEmpty()) {
                HubNotificationService.ensureStarted(this@MainActivity)
            }
        }

        @JavascriptInterface
        fun getClientInfo(): String {
            return buildNativeInfoJson()
        }

        @JavascriptInterface
        fun startNativeUpdate(rawUrl: String, expectedSha256: String, targetVersion: String) {
            beginAndroidSelfUpdate(rawUrl, expectedSha256, targetVersion)
        }

        @JavascriptInterface
        fun openVoiceAssistant(mode: String) {
            val cleanMode = when (mode.trim().lowercase()) {
                VoiceAssistActivity.MODE_ENROLL -> VoiceAssistActivity.MODE_ENROLL
                VoiceAssistActivity.MODE_VERIFY -> VoiceAssistActivity.MODE_VERIFY
                else -> VoiceAssistActivity.MODE_TALK
            }
            runOnUiThread {
                try {
                    val intent = Intent(this@MainActivity, VoiceAssistActivity::class.java).apply {
                        addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP)
                        putExtra(VoiceAssistActivity.EXTRA_MODE, cleanMode)
                    }
                    startActivity(intent)
                } catch (_: Exception) {
                }
            }
        }
    }

    private fun beginAndroidSelfUpdate(rawUrl: String, expectedSha256: String, targetVersion: String) {
        if (!updateInFlight.compareAndSet(false, true)) return
        val expected = expectedSha256.trim().lowercase()
        if (expected.length != 64) {
            updateInFlight.set(false)
            emitUpdateProgress("error", 0, "服务端未提供合法 SHA-256 校验值，已中止升级")
            return
        }
        val dlUrl = rawUrl.trim()
        if (dlUrl.isEmpty()) {
            updateInFlight.set(false)
            emitUpdateProgress("error", 0, "更新下载地址为空")
            return
        }

        Thread({
            var conn: HttpURLConnection? = null
            val apkFile = UpdateApkProvider.getApkFile(this)
            val tmpFile = File(apkFile.parentFile, "Link.apk.tmp")
            try {
                emitUpdateProgress("downloading", 2, "正在下载 Link v$targetVersion…")
                val cookie = try {
                    CookieManager.getInstance().getCookie(dlUrl)
                        ?: CookieManager.getInstance().getCookie(configuredHubUrl())
                        ?: ""
                } catch (_: Exception) {
                    ""
                }
                conn = (URL(dlUrl).openConnection() as HttpURLConnection).apply {
                    requestMethod = "GET"
                    connectTimeout = 12000
                    readTimeout = 30000
                    if (cookie.isNotBlank()) {
                        setRequestProperty("Cookie", cookie)
                    }
                }
                val code = conn.responseCode
                if (code !in 200..299) {
                    throw IllegalStateException("下载安装包失败 (HTTP $code)")
                }
                val total = conn.contentLengthLong
                val md = MessageDigest.getInstance("SHA-256")
                var readTotal = 0L
                var lastPct = 2
                if (tmpFile.exists()) tmpFile.delete()
                conn.inputStream.use { input ->
                    FileOutputStream(tmpFile).use { output ->
                        val buf = ByteArray(32 * 1024)
                        while (true) {
                            val n = input.read(buf)
                            if (n <= 0) break
                            output.write(buf, 0, n)
                            md.update(buf, 0, n)
                            readTotal += n
                            if (total > 0L) {
                                val pct = ((readTotal * 96L) / total).toInt().coerceIn(2, 98)
                                if (pct != lastPct) {
                                    lastPct = pct
                                    emitUpdateProgress("downloading", pct, "正在下载 Link v$targetVersion（$pct%）…")
                                }
                            }
                        }
                    }
                }

                emitUpdateProgress("verifying", 99, "正在校验安装包 SHA-256…")
                val actual = md.digest().joinToString("") { "%02x".format(it) }
                if (actual != expected) {
                    tmpFile.delete()
                    throw IllegalStateException("安装包 SHA-256 校验不匹配，已拒绝安装")
                }
                if (apkFile.exists()) apkFile.delete()
                if (!tmpFile.renameTo(apkFile)) {
                    throw IllegalStateException("保存更新包失败")
                }

                runOnUiThread {
                    launchApkInstaller()
                }
            } catch (e: Exception) {
                try { tmpFile.delete() } catch (_: Exception) {}
                emitUpdateProgress("error", 0, "升级失败：${e.message ?: "未知错误"}")
            } finally {
                conn?.disconnect()
                updateInFlight.set(false)
            }
        }, "LinkApkUpdater").start()
    }

    private fun cleanupStaleUpdateCache() {
        try {
            val dir = File(cacheDir, "updates")
            if (!dir.isDirectory) return
            val cutoff = System.currentTimeMillis() - 10 * 60 * 1000L
            dir.listFiles()?.forEach { f ->
                if (f.name.endsWith(".tmp") || f.lastModified() < cutoff) {
                    f.delete()
                }
            }
        } catch (_: Exception) {
        }
    }

    private fun launchApkInstaller() {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && !packageManager.canRequestPackageInstalls()) {
                pendingInstallAfterPermission = true
                emitUpdateProgress("installing", 100, "请在系统设置中允许 Link 安装应用更新，返回后将自动继续…")
                val permIntent = Intent(
                    Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                    Uri.parse("package:$packageName")
                ).apply {
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(permIntent)
                return
            }
            pendingInstallAfterPermission = false
            val intent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(UpdateApkProvider.apkUri(this@MainActivity), "application/vnd.android.package-archive")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            startActivity(intent)
            emitUpdateProgress("done", 100, "已调起系统安装界面，请确认完成升级")
        } catch (e: Exception) {
            emitUpdateProgress("error", 0, "调起系统安装界面失败：${e.message}")
        }
    }

    private inner class SetupBridge {
        @JavascriptInterface
        fun saveUrl(rawUrl: String) {
            val clean = rawUrl.trim()
            if (clean.isEmpty()) return
            val normalized = if (clean.endsWith("/")) clean else "$clean/"
            prefs().edit().putString("hub_url", normalized).apply()
            runOnUiThread {
                if (!isFinishing && !isDestroyed) {
                    HubNotificationService.ensureStarted(this@MainActivity)
                    webView.loadUrl(normalized)
                }
            }
        }

        @JavascriptInterface
        fun reset() {
            prefs().edit().remove("hub_url").apply()
            runOnUiThread {
                if (!isFinishing && !isDestroyed) showSetupPage()
            }
        }
    }

    private fun applySystemBarsTheme(dark: Boolean) {
        val bg = if (dark) Color.parseColor("#0F1117") else Color.WHITE
        window.statusBarColor = bg
        window.navigationBarColor = bg
        window.decorView.post {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                val mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or
                    WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
                window.insetsController?.setSystemBarsAppearance(if (dark) 0 else mask, mask)
            } else {
                @Suppress("DEPRECATION")
                window.decorView.systemUiVisibility = if (dark) 0 else View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR
            }
        }
    }

    override fun onResume() {
        super.onResume()
        if (pendingInstallAfterPermission && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && packageManager.canRequestPackageInstalls()) {
            launchApkInstaller()
        }
        if (configuredHubUrl().isNotEmpty()) {
            HubNotificationService.ensureStarted(this)
        }
        webView.evaluateJavascript("window.dispatchEvent(new Event('link:resume'))", null)
    }

    override fun onPause() {
        webView.evaluateJavascript("window.dispatchEvent(new Event('link:pause'))", null)
        super.onPause()
        CookieManager.getInstance().flush()
    }

    override fun onDestroy() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU && backCallback != null) {
            onBackInvokedDispatcher.unregisterOnBackInvokedCallback(backCallback!!)
        }
        webView.destroy()
        super.onDestroy()
    }
}
