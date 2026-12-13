package io.meshpilot.app

import android.annotation.SuppressLint
import android.app.Activity
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.util.Log
import android.view.View
import android.view.WindowInsetsController
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.window.OnBackInvokedCallback
import android.window.OnBackInvokedDispatcher
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

// MeshPilot Android 客户端主页面：原生 WebView 外壳 + 服务端配置 + 持久 Cookie + 文件上传 + 状态栏主题桥接
class MainActivity : Activity() {

    private lateinit var webView: WebView
    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private val fileChooserReqCode = 1001
    private var backCallback: OnBackInvokedCallback? = null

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

        webView = WebView(this)
        setContentView(webView)
        applySystemBarsTheme(false)

        webView.addJavascriptInterface(AndroidThemeBridge(), "AgentHubAndroid")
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
                    // 若只选图片，优先弹出系统选择器（支持相册直选与文件管理双入口）
                    val chooser = Intent.createChooser(intent, "选择图片或文件")
                    @Suppress("DEPRECATION")
                    startActivityForResult(chooser, fileChooserReqCode)
                    true
                } catch (_: Exception) {
                    this@MainActivity.filePathCallback = null
                    false
                }
            }
        }

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            backCallback = OnBackInvokedCallback { handleBackAction() }
            onBackInvokedDispatcher.registerOnBackInvokedCallback(
                OnBackInvokedDispatcher.PRIORITY_DEFAULT,
                backCallback!!
            )
        }

        val hub = configuredHubUrl()
        if (hub.isEmpty()) {
            showSetupPage()
        } else {
            autoLoginAndLoad(hub, configuredPassword())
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
                val body = """{"password":"$password"}""".toByteArray(Charsets.UTF_8)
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
        if (requestCode == fileChooserReqCode) {
            val res: Array<Uri>? = if (resultCode == RESULT_OK && data != null) {
                val clip = data.clipData
                if (clip != null && clip.itemCount > 0) {
                    // 三星/安卓相册多选（即便只勾选 1 张）通常走 clipData 而 data.data 为空，
                    // 原生 FileChooserParams.parseResult 会忽略 clipData 导致选图无反应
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

    private inner class AndroidThemeBridge {
        @JavascriptInterface
        fun setTheme(dark: Boolean) {
            runOnUiThread {
                if (!isFinishing && !isDestroyed) applySystemBarsTheme(dark)
            }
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
                if (!isFinishing && !isDestroyed) webView.loadUrl(normalized)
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

    // 分屏切换和系统弹窗不一定触发网页可见性事件，显式通知远控端松键、暂停和恢复。
    override fun onResume() {
        super.onResume()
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
