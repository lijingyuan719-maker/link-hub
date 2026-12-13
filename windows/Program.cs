using System;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.IO.Compression;
using System.Net.Http;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using System.Windows.Forms;
using Microsoft.Web.WebView2.Core;
using Microsoft.Web.WebView2.WinForms;
using Microsoft.Win32;

namespace MeshPilot;

// Link (link-hub) Windows 原生桌面端（单实例互斥 + High-DPI 记忆窗口 + WebView2 + 托盘守护 + 软件内一键自更新）
internal static class Program
{
    public const string AppVersion = "1.0.2";
    public const int AppBuild = 3;

    private const string MutexName = @"Local\MeshPilot_Win_SingleInstance_v1";
    private const string ActivateEventName = @"Local\MeshPilot_Win_Activate_v1";

    [STAThread]
    private static void Main(string[] args)
    {
        // 若由自更新脚本带 --wait-pid 重启，先等待旧实例彻底退出后再抢单实例互斥锁
        for (int i = 0; i < args.Length - 1; i++)
        {
            if (args[i] == "--wait-pid" && int.TryParse(args[i + 1], out int oldPid) && oldPid > 0)
            {
                try
                {
                    using var oldProc = Process.GetProcessById(oldPid);
                    oldProc.WaitForExit(12000);
                }
                catch { }
            }
        }

        using var singleMutex = new Mutex(true, MutexName, out bool createdNew);
        using var activateEvent = new EventWaitHandle(false, EventResetMode.AutoReset, ActivateEventName);
        if (!createdNew)
        {
            // 已有运行中实例：唤醒其主窗口并立刻退出，避免产生多个托盘图标
            try { activateEvent.Set(); } catch { }
            return;
        }

        ApplicationConfiguration.Initialize();
        using var form = new HubForm(activateEvent);
        Application.Run(form);
    }
}

internal sealed class HubForm : Form
{
    private static readonly string AppDataDir = Path.Combine(
        Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
        "MeshPilot"
    );
    private static readonly string ConfigFilePath = Path.Combine(AppDataDir, "config.json");
    private static readonly string WindowStateFile = Path.Combine(AppDataDir, "window-state.json");
    private static readonly string ThemeFile = Path.Combine(AppDataDir, "theme.txt");

    private sealed record WindowStateData(int X, int Y, int Width, int Height, bool Maximized);

    private readonly string _hubUrl;
    private readonly string _loginUrl;
    private readonly string _hubPassword;
    private readonly string _restartScript;
    private readonly string _tunnelPidFile;
    private const string LocalReadyUrl = "http://127.0.0.1:18080/_readyz";

    private readonly EventWaitHandle _activateEvent;
    private readonly ManualResetEventSlim _stopWaitEvent = new(false);
    private WebView2 _webView = new();
    private readonly NotifyIcon _trayIcon = new();
    private readonly ToolStripMenuItem _nodeStatusItem = new("本机节点：检测中...") { Enabled = false };
    private readonly HttpClient _http = new() { Timeout = TimeSpan.FromSeconds(3) };
    private readonly System.Windows.Forms.Timer _probeTimer = new() { Interval = 10000 };
    private readonly System.Windows.Forms.Timer _saveBoundsTimer = new() { Interval = 400 };

    private bool _reallyExit;
    private bool _webFallbackDone;
    private bool _windowReady;
    private bool _wasMaximized;
    private bool _isDarkTheme;
    private bool _startupAutoChecked;
    private volatile bool _restartingNode;
    private volatile bool _updatingApp;
    private bool _recoveringWebView;
    private int _webViewCrashCount;
    private DateTime _lastWebViewCrashUtc = DateTime.MinValue;
    private DateTime _lastAutoReconnectUtc = DateTime.MinValue;

    [DllImport("dwmapi.dll")]
    private static extern int DwmSetWindowAttribute(IntPtr hwnd, int attr, ref int attrValue, int attrSize);

    [DllImport("user32.dll")]
    private static extern bool SetForegroundWindow(IntPtr hWnd);

    private void ApplyTitleBarTheme(bool dark)
    {
        _isDarkTheme = dark;
        var bg = dark ? Color.FromArgb(15, 17, 23) : Color.White;
        BackColor = bg;
        if (_webView.CoreWebView2 != null)
        {
            _webView.DefaultBackgroundColor = bg;
        }
        if (!IsHandleCreated) return;
        int val = dark ? 1 : 0;
        // DWMWA_USE_IMMERSIVE_DARK_MODE (Windows 11 / 10 20H1+)
        _ = DwmSetWindowAttribute(Handle, 20, ref val, Marshal.SizeOf<int>());
    }

    private static bool DetectInitialDarkTheme()
    {
        try
        {
            if (File.Exists(ThemeFile))
            {
                var saved = File.ReadAllText(ThemeFile).Trim().ToLowerInvariant();
                if (saved == "dark") return true;
                if (saved == "light") return false;
            }
            using var key = Registry.CurrentUser.OpenSubKey(@"Software\Microsoft\Windows\CurrentVersion\Themes\Personalize");
            if (key?.GetValue("AppsUseLightTheme") is int v)
            {
                return v == 0;
            }
        }
        catch { }
        return false;
    }

    private static string ReadConfigValue(string key, string fallback)
    {
        try
        {
            if (File.Exists(ConfigFilePath))
            {
                using var doc = JsonDocument.Parse(File.ReadAllText(ConfigFilePath));
                if (doc.RootElement.TryGetProperty(key, out var prop) && prop.ValueKind == JsonValueKind.String)
                {
                    var val = prop.GetString()?.Trim();
                    if (!string.IsNullOrEmpty(val)) return val;
                }
            }
        }
        catch { }
        return fallback;
    }

    public HubForm(EventWaitHandle activateEvent)
    {
        _activateEvent = activateEvent;
        Directory.CreateDirectory(AppDataDir);

        var rawUrl = Environment.GetEnvironmentVariable("MESHPILOT_URL");
        if (string.IsNullOrWhiteSpace(rawUrl)) rawUrl = ReadConfigValue("url", "http://127.0.0.1:4100/");
        _hubUrl = rawUrl.EndsWith('/') ? rawUrl : rawUrl + "/";
        _loginUrl = _hubUrl + "hub/api/auth/login";
        _hubPassword = Environment.GetEnvironmentVariable("MESHPILOT_PASSWORD") ?? ReadConfigValue("password", "");
        _restartScript = Environment.GetEnvironmentVariable("MESHPILOT_RESTART_SCRIPT") ?? ReadConfigValue("restartScript", "");
        _tunnelPidFile = Environment.GetEnvironmentVariable("MESHPILOT_TUNNEL_PID_FILE") ?? ReadConfigValue("tunnelPidFile", "");

        Text = "Link";
        MinimumSize = new Size(760, 540);
        ApplyInitialWindowBounds();

        _isDarkTheme = DetectInitialDarkTheme();
        var initBg = _isDarkTheme ? Color.FromArgb(15, 17, 23) : Color.White;
        BackColor = initBg;
        _webView.DefaultBackgroundColor = initBg;

        var icoPath = Path.Combine(AppContext.BaseDirectory, "icon.ico");
        if (File.Exists(icoPath))
        {
            Icon = new Icon(icoPath);
        }

        _webView.Dock = DockStyle.Fill;
        Controls.Add(_webView);

        InitTray();

        HandleCreated += (_, _) => ApplyTitleBarTheme(_isDarkTheme);
        ResizeEnd += (_, _) => ScheduleSaveBounds();
        Move += (_, _) => ScheduleSaveBounds();
        SizeChanged += (_, _) =>
        {
            if (!_windowReady) return;
            if (WindowState != FormWindowState.Minimized)
            {
                _wasMaximized = WindowState == FormWindowState.Maximized;
            }
            ScheduleSaveBounds();
        };
        _saveBoundsTimer.Tick += (_, _) =>
        {
            _saveBoundsTimer.Stop();
            SaveWindowBounds();
        };

        FormClosing += OnFormClosing;
        FormClosed += OnFormClosed;
        Shown += async (_, _) =>
        {
            _windowReady = true;
            SaveWindowBounds();
            await InitWebViewAsync();
        };

        SystemEvents.PowerModeChanged += OnPowerModeChanged;
        StartActivateListener();

        _probeTimer.Tick += async (_, _) => await ProbeLocalNodeAsync();
        _probeTimer.Start();
        _ = ProbeLocalNodeAsync();
    }

    private void ApplyInitialWindowBounds()
    {
        var primaryWa = Screen.PrimaryScreen?.WorkingArea ?? new Rectangle(0, 0, 1920, 1080);
        int defaultW = Math.Clamp((int)(primaryWa.Width * 0.78), 1160, 2100);
        int defaultH = Math.Clamp((int)(primaryWa.Height * 0.85), 760, 1280);

        WindowStateData? saved = null;
        try
        {
            if (File.Exists(WindowStateFile))
            {
                saved = JsonSerializer.Deserialize<WindowStateData>(File.ReadAllText(WindowStateFile));
            }
        }
        catch { }

        if (saved != null && saved.Width >= 760 && saved.Height >= 540)
        {
            var rect = new Rectangle(saved.X, saved.Y, saved.Width, saved.Height);
            bool visibleOnAnyScreen = false;
            foreach (var scr in Screen.AllScreens)
            {
                var inter = Rectangle.Intersect(scr.WorkingArea, rect);
                if (inter.Width >= 120 && inter.Height >= 80)
                {
                    visibleOnAnyScreen = true;
                    break;
                }
            }
            if (!visibleOnAnyScreen)
            {
                int w = Math.Min(saved.Width, primaryWa.Width);
                int h = Math.Min(saved.Height, primaryWa.Height);
                rect = new Rectangle(
                    primaryWa.Left + Math.Max(0, (primaryWa.Width - w) / 2),
                    primaryWa.Top + Math.Max(0, (primaryWa.Height - h) / 2),
                    w,
                    h
                );
            }
            StartPosition = FormStartPosition.Manual;
            Bounds = rect;
            if (saved.Maximized)
            {
                _wasMaximized = true;
                WindowState = FormWindowState.Maximized;
            }
            return;
        }

        StartPosition = FormStartPosition.Manual;
        Bounds = new Rectangle(
            primaryWa.Left + Math.Max(0, (primaryWa.Width - defaultW) / 2),
            primaryWa.Top + Math.Max(0, (primaryWa.Height - defaultH) / 2),
            defaultW,
            defaultH
        );
    }

    private void ScheduleSaveBounds()
    {
        if (!_windowReady || WindowState == FormWindowState.Minimized) return;
        _saveBoundsTimer.Stop();
        _saveBoundsTimer.Start();
    }

    private void SaveWindowBounds()
    {
        try
        {
            bool max = WindowState == FormWindowState.Maximized || _wasMaximized;
            Rectangle b = (WindowState == FormWindowState.Normal) ? Bounds : RestoreBounds;
            if (b.Width < 760 || b.Height < 540) return;
            var data = new WindowStateData(b.X, b.Y, b.Width, b.Height, max);
            File.WriteAllText(WindowStateFile, JsonSerializer.Serialize(data), Encoding.UTF8);
        }
        catch { }
    }

    private void StartActivateListener()
    {
        var t = new Thread(() =>
        {
            var handles = new WaitHandle[] { _stopWaitEvent.WaitHandle, _activateEvent };
            while (!_stopWaitEvent.IsSet)
            {
                int idx = WaitHandle.WaitAny(handles);
                if (idx == 0) break;
                if (idx == 1 && IsHandleCreated && !IsDisposed)
                {
                    try { BeginInvoke(ShowMainWindow); } catch { }
                }
            }
        })
        {
            IsBackground = true,
            Name = "MeshPilotActivateListener"
        };
        t.Start();
    }

    private void OnPowerModeChanged(object? sender, PowerModeChangedEventArgs e)
    {
        if (e.Mode != PowerModes.Resume) return;
        _ = Task.Run(async () =>
        {
            await Task.Delay(3000);
            await TryAutoReconnectAsync("sleep-resume");
        });
    }

    private void InitTray()
    {
        var menu = new ContextMenuStrip();
        menu.Items.Add(_nodeStatusItem);
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add("打开 Link", null, (_, _) => ShowMainWindow());
        menu.Items.Add("开启新对话", null, (_, _) =>
        {
            ShowMainWindow();
            if (_webView.CoreWebView2 != null)
            {
                _ = _webView.CoreWebView2.ExecuteScriptAsync("window.__agentHubNewChat && window.__agentHubNewChat();");
            }
        });
        menu.Items.Add("刷新对话界面", null, (_, _) =>
        {
            if (_webView.CoreWebView2 != null)
            {
                _webView.Reload();
            }
        });
        menu.Items.Add("检查客户端更新…", null, (_, _) =>
        {
            ShowMainWindow();
            if (_webView.CoreWebView2 != null)
            {
                _ = _webView.CoreWebView2.ExecuteScriptAsync("window.__linkCheckClientUpdate && window.__linkCheckClientUpdate(true);");
            }
        });
        menu.Items.Add("重启本机节点与隧道", null, (_, _) => _ = RestartLocalNodeAsync(silent: false));
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add("退出 Link", null, (_, _) => ExitApp());

        _trayIcon.Icon = Icon ?? SystemIcons.Application;
        _trayIcon.Text = "Link · Windows 节点";
        _trayIcon.ContextMenuStrip = menu;
        _trayIcon.MouseClick += (_, e) =>
        {
            if (e.Button == MouseButtons.Left) ShowMainWindow();
        };
        _trayIcon.DoubleClick += (_, _) => ShowMainWindow();
        _trayIcon.Visible = true;
    }

    private void ExitApp()
    {
        _reallyExit = true;
        SaveWindowBounds();
        _trayIcon.Visible = false;
        Application.Exit();
    }

    private async Task InitWebViewAsync()
    {
        try
        {
            var userDataDir = Path.Combine(AppDataDir, "WebView2");
            Directory.CreateDirectory(userDataDir);
            var env = await CoreWebView2Environment.CreateAsync(null, userDataDir);
            await _webView.EnsureCoreWebView2Async(env);
            _webView.CoreWebView2.Settings.IsStatusBarEnabled = false;
            _webView.CoreWebView2.Settings.AreDefaultContextMenusEnabled = true;
            _webView.CoreWebView2.Settings.UserAgent += " LinkWindows/1.0";
            _webView.CoreWebView2.ProcessFailed += (_, args) =>
            {
                if (IsDisposed || _reallyExit) return;
                if (args.ProcessFailedKind == CoreWebView2ProcessFailedKind.BrowserProcessExited)
                {
                    BeginInvoke(() => _ = RecoverWebViewAfterBrowserCrashAsync());
                }
                else if (args.ProcessFailedKind == CoreWebView2ProcessFailedKind.RenderProcessExited ||
                         args.ProcessFailedKind == CoreWebView2ProcessFailedKind.RenderProcessUnresponsive)
                {
                    BeginInvoke(() =>
                    {
                        try { _webView.Reload(); } catch { }
                    });
                }
            };
            await _webView.CoreWebView2.AddScriptToExecuteOnDocumentCreatedAsync(
                $"window.__LINK_NATIVE_APP__ = {{ platform: 'windows', version: '{Program.AppVersion}', build: {Program.AppBuild}, supportsSelfUpdate: true }};"
            );
            _webView.CoreWebView2.WebMessageReceived += (_, e) =>
            {
                var msg = e.TryGetWebMessageAsString();
                if (msg == "theme:dark" || msg == "theme:light")
                {
                    var dark = msg == "theme:dark";
                    try { File.WriteAllText(ThemeFile, dark ? "dark" : "light", Encoding.UTF8); } catch { }
                    BeginInvoke(() => ApplyTitleBarTheme(dark));
                }
                else if (msg == "reconnect-node")
                {
                    _ = Task.Run(() => TryAutoReconnectAsync("web-request", forceRestart: true));
                }
                else if (msg != null && msg.StartsWith("update:start:", StringComparison.Ordinal))
                {
                    var payload = msg.Substring("update:start:".Length).Trim();
                    _ = StartNativeUpdateAsync(payload);
                }
                else if (msg != null && msg.StartsWith("popout:", StringComparison.Ordinal))
                {
                    var rawUrl = msg.Substring("popout:".Length).Trim();
                    if (Uri.TryCreate(rawUrl, UriKind.Absolute, out var popUri) &&
                        Uri.TryCreate(_hubUrl, UriKind.Absolute, out var hubUri) &&
                        string.Equals(popUri.Host, hubUri.Host, StringComparison.OrdinalIgnoreCase))
                    {
                        BeginInvoke(() => OpenDetachedRdpWindow(popUri, env));
                    }
                }
            };
            _webView.CoreWebView2.NewWindowRequested += (_, e) =>
            {
                if (Uri.TryCreate(e.Uri, UriKind.Absolute, out var uri) &&
                    (uri.Scheme == Uri.UriSchemeHttp || uri.Scheme == Uri.UriSchemeHttps))
                {
                    e.Handled = true;
                    if (Uri.TryCreate(_hubUrl, UriKind.Absolute, out var hubUri) &&
                        string.Equals(uri.Host, hubUri.Host, StringComparison.OrdinalIgnoreCase) &&
                        (uri.Query.Contains("detached=1", StringComparison.OrdinalIgnoreCase) ||
                         uri.Query.Contains("mode=rdp", StringComparison.OrdinalIgnoreCase) ||
                         uri.Query.Contains("mode=chat", StringComparison.OrdinalIgnoreCase)))
                    {
                        BeginInvoke(() => OpenDetachedRdpWindow(uri, env));
                    }
                    else
                    {
                        Process.Start(new ProcessStartInfo(uri.AbsoluteUri) { UseShellExecute = true });
                    }
                }
            };
            _webView.CoreWebView2.NavigationCompleted += async (_, args) =>
            {
                if (_webFallbackDone || !args.IsSuccess || string.IsNullOrEmpty(_hubPassword)) return;
                var src = _webView.CoreWebView2.Source ?? "";
                if (!src.StartsWith(_hubUrl, StringComparison.OrdinalIgnoreCase)) return;
                _webFallbackDone = true;
                var jsPw = JsonSerializer.Serialize(_hubPassword);
                var js = $@"(function(){{
                  fetch('/hub/api/auth/me', {{credentials:'same-origin'}})
                    .then(function(r){{ return r.json(); }})
                    .then(function(d){{
                      if (d && d.authenticated) return;
                      return fetch('/hub/api/auth/login', {{
                        method: 'POST',
                        credentials: 'same-origin',
                        headers: {{'Content-Type': 'application/json'}},
                        body: JSON.stringify({{password: {jsPw}}})
                      }}).then(function(r){{ if (r.ok) location.reload(); }});
                    }});
                }})();";
                try { await _webView.CoreWebView2.ExecuteScriptAsync(js); } catch { }
            };
            await AutoLoginCookieAsync();
            _webView.Source = new Uri(_hubUrl);
        }
        catch (Exception ex)
        {
            MessageBox.Show($"初始化 WebView2 失败：{ex.Message}", "Link", MessageBoxButtons.OK, MessageBoxIcon.Error);
        }
    }

    // WebView2 主进程异常退出时自动重建容器，防止长时间挂机白屏
    private async Task RecoverWebViewAfterBrowserCrashAsync()
    {
        if (_recoveringWebView || IsDisposed || _reallyExit) return;
        _recoveringWebView = true;
        try
        {
            var now = DateTime.UtcNow;
            if ((now - _lastWebViewCrashUtc).TotalSeconds > 60)
            {
                _webViewCrashCount = 0;
            }
            _lastWebViewCrashUtc = now;
            _webViewCrashCount++;
            if (_webViewCrashCount > 5) return;

            await Task.Delay(1000);
            if (IsDisposed || _reallyExit) return;

            var oldView = _webView;
            var newView = new WebView2
            {
                Dock = DockStyle.Fill,
                DefaultBackgroundColor = _isDarkTheme ? Color.FromArgb(15, 17, 23) : Color.White
            };

            Controls.Remove(oldView);
            try { oldView.Dispose(); } catch { }

            _webView = newView;
            _webFallbackDone = false;
            Controls.Add(_webView);
            await InitWebViewAsync();
        }
        catch { }
        finally
        {
            _recoveringWebView = false;
        }
    }

    private void EmitUpdateProgress(string state, int progress, string message)
    {
        if (IsDisposed || _webView.CoreWebView2 == null) return;
        var json = JsonSerializer.Serialize(new { state, progress, message });
        try
        {
            BeginInvoke(() =>
            {
                if (!IsDisposed && _webView.CoreWebView2 != null)
                {
                    _ = _webView.CoreWebView2.ExecuteScriptAsync($"window.__linkNativeUpdateProgress && window.__linkNativeUpdateProgress({json});");
                }
            });
        }
        catch { }
    }

    // Windows 原生一键自更新：携带 WebView2 Cookie 流式下载 ZIP -> 校验 SHA-256 -> 解压 -> 后台脚本等待退出后覆盖目录并重启
    private async Task StartNativeUpdateAsync(string jsonPayload)
    {
        if (_updatingApp) return;
        var currentExe = Environment.ProcessPath;
        if (string.IsNullOrWhiteSpace(currentExe) || !File.Exists(currentExe))
        {
            EmitUpdateProgress("error", 0, "无法定位当前客户端可执行文件路径");
            return;
        }
        var installDir = Path.GetDirectoryName(currentExe);
        var exeName = Path.GetFileName(currentExe);
        if (string.IsNullOrWhiteSpace(installDir) || string.IsNullOrWhiteSpace(exeName))
        {
            EmitUpdateProgress("error", 0, "无法解析当前客户端安装目录");
            return;
        }

        string rawUrl = "", expectedHash = "", targetVersion = "";
        try
        {
            using var doc = JsonDocument.Parse(jsonPayload);
            var root = doc.RootElement;
            rawUrl = root.TryGetProperty("url", out var u) ? (u.GetString() ?? "") : "";
            expectedHash = root.TryGetProperty("sha256", out var s) ? (s.GetString() ?? "").Trim().ToLowerInvariant() : "";
            targetVersion = root.TryGetProperty("version", out var v) ? (v.GetString() ?? "") : "";
        }
        catch (Exception ex)
        {
            EmitUpdateProgress("error", 0, $"更新参数解析失败：{ex.Message}");
            return;
        }
        if (expectedHash.Length != 64)
        {
            EmitUpdateProgress("error", 0, "服务端未提供合法 SHA-256 校验值，已拒绝升级");
            return;
        }
        if (!Uri.TryCreate(rawUrl, UriKind.Absolute, out var dlUri))
        {
            if (!Uri.TryCreate(new Uri(_hubUrl), rawUrl, out dlUri))
            {
                EmitUpdateProgress("error", 0, "更新下载地址无效");
                return;
            }
        }

        _updatingApp = true;
        var pid = Environment.ProcessId;
        var workDir = Path.Combine(Path.GetTempPath(), $"link-win-upd-{pid}-{Guid.NewGuid():N}");
        var zipPath = Path.Combine(workDir, "update.zip");
        var stageDir = Path.Combine(workDir, "stage");

        try
        {
            Directory.CreateDirectory(workDir);
            EmitUpdateProgress("downloading", 2, $"正在下载 Link v{targetVersion}…");

            string cookieHeader = "";
            try
            {
                if (_webView.CoreWebView2 != null)
                {
                    var cookies = await _webView.CoreWebView2.CookieManager.GetCookiesAsync(dlUri.ToString());
                    var sb = new StringBuilder();
                    foreach (var c in cookies)
                    {
                        if (sb.Length > 0) sb.Append("; ");
                        sb.Append(c.Name).Append('=').Append(c.Value);
                    }
                    cookieHeader = sb.ToString();
                }
            }
            catch { }

            using var dlClient = new HttpClient { Timeout = TimeSpan.FromMinutes(3) };
            using var req = new HttpRequestMessage(HttpMethod.Get, dlUri);
            if (!string.IsNullOrEmpty(cookieHeader))
            {
                req.Headers.TryAddWithoutValidation("Cookie", cookieHeader);
            }
            using var resp = await dlClient.SendAsync(req, HttpCompletionOption.ResponseHeadersRead);
            if (!resp.IsSuccessStatusCode)
            {
                throw new InvalidOperationException($"下载失败 (HTTP {(int)resp.StatusCode})");
            }

            var totalBytes = resp.Content.Headers.ContentLength ?? -1L;
            using var hasher = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
            await using (var netStream = await resp.Content.ReadAsStreamAsync())
            await using (var fs = File.Create(zipPath))
            {
                var buf = new byte[65536];
                long readTotal = 0;
                int lastPct = 2;
                int n;
                while ((n = await netStream.ReadAsync(buf, 0, buf.Length)) > 0)
                {
                    await fs.WriteAsync(buf, 0, n);
                    hasher.AppendData(buf, 0, n);
                    readTotal += n;
                    if (totalBytes > 0)
                    {
                        int pct = Math.Clamp((int)((readTotal * 96L) / totalBytes), 2, 98);
                        if (pct != lastPct)
                        {
                            lastPct = pct;
                            EmitUpdateProgress("downloading", pct, $"正在下载 Link v{targetVersion}（{pct}%）…");
                        }
                    }
                }
            }

            EmitUpdateProgress("verifying", 99, "正在校验安装包 SHA-256…");
            var actualHash = Convert.ToHexString(hasher.GetHashAndReset()).ToLowerInvariant();
            if (!string.Equals(actualHash, expectedHash, StringComparison.Ordinal))
            {
                throw new InvalidOperationException("安装包 SHA-256 校验失败，已中止升级");
            }

            EmitUpdateProgress("installing", 100, $"校验通过，正在解压并重启至 v{targetVersion}…");
            ZipFile.ExtractToDirectory(zipPath, stageDir, overwriteFiles: true);
            var stagedExe = Path.Combine(stageDir, exeName);
            if (!File.Exists(stagedExe))
            {
                // 兼容 ZIP 内多包一层子目录的情况
                var subDirs = Directory.GetDirectories(stageDir);
                if (subDirs.Length == 1 && File.Exists(Path.Combine(subDirs[0], exeName)))
                {
                    stageDir = subDirs[0];
                    stagedExe = Path.Combine(stageDir, exeName);
                }
            }
            if (!File.Exists(stagedExe))
            {
                throw new InvalidOperationException($"更新包中未找到主程序 {exeName}");
            }

            var psPath = Path.Combine(workDir, "apply-update.ps1");
            var escStage = stageDir.Replace("'", "''");
            var escInstall = installDir.Replace("'", "''");
            var escExe = currentExe.Replace("'", "''");
            var escWork = workDir.Replace("'", "''");
            var psScript = $@"
$ErrorActionPreference = 'Stop'
$oldPid = {pid}
for ($i = 0; $i -lt 80; $i++) {{
    if (-not (Get-Process -Id $oldPid -ErrorAction SilentlyContinue)) {{ break }}
    Start-Sleep -Milliseconds 250
}}
Start-Sleep -Milliseconds 400
$copied = $false
for ($try = 0; $try -lt 20; $try++) {{
    try {{
        Copy-Item -Path '{escStage}\*' -Destination '{escInstall}' -Recurse -Force
        $copied = $true
        break
    }} catch {{
        Start-Sleep -Milliseconds 350
    }}
}}
if (-not $copied) {{
    Copy-Item -Path '{escStage}\*' -Destination '{escInstall}' -Recurse -Force
}}
Start-Process -FilePath '{escExe}' -ArgumentList '--wait-pid', '{pid}'
Start-Sleep -Seconds 2
Remove-Item -Path '{escWork}' -Recurse -Force -ErrorAction SilentlyContinue
";
            await File.WriteAllTextAsync(psPath, psScript, new UTF8Encoding(encoderShouldEmitUTF8Identifier: true));

            Process.Start(new ProcessStartInfo
            {
                FileName = "powershell.exe",
                Arguments = $"-NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File \"{psPath}\"",
                UseShellExecute = false,
                CreateNoWindow = true,
            });

            BeginInvoke(() => ExitApp());
        }
        catch (Exception ex)
        {
            _updatingApp = false;
            try { if (Directory.Exists(workDir)) Directory.Delete(workDir, true); } catch { }
            EmitUpdateProgress("error", 0, $"升级失败：{ex.Message}");
        }
    }

    private static int ParseQueryInt(string query, string key, int fallback)
    {
        if (string.IsNullOrEmpty(query)) return fallback;
        var q = query.TrimStart('?');
        foreach (var pair in q.Split('&', StringSplitOptions.RemoveEmptyEntries))
        {
            var kv = pair.Split('=', 2);
            if (kv.Length == 2 && string.Equals(kv[0], key, StringComparison.OrdinalIgnoreCase) &&
                int.TryParse(Uri.UnescapeDataString(kv[1]), out var val))
            {
                return val;
            }
        }
        return fallback;
    }

    // 拆出原生独立窗口（对话或远控标签页均可拖出，复用同一 WebView2 登录 Cookie，绝不弹外部浏览器）
    private async void OpenDetachedRdpWindow(Uri uri, CoreWebView2Environment env)
    {
        bool isChat = uri.Query.Contains("mode=chat", StringComparison.OrdinalIgnoreCase);
        int reqW = Math.Clamp(ParseQueryInt(uri.Query, "ww", 1280), 780, 2200);
        int reqH = Math.Clamp(ParseQueryInt(uri.Query, "wh", 820), 500, 1400);
        int reqX = ParseQueryInt(uri.Query, "wx", int.MinValue);
        int reqY = ParseQueryInt(uri.Query, "wy", int.MinValue);

        var popup = new Form
        {
            Text = isChat ? "Link · 对话" : "Link 远控",
            Width = reqW,
            Height = reqH,
            MinimumSize = new Size(760, 480),
            StartPosition = (reqX != int.MinValue && reqY != int.MinValue) ? FormStartPosition.Manual : FormStartPosition.CenterScreen,
            BackColor = isChat ? (_isDarkTheme ? Color.FromArgb(15, 17, 23) : Color.White) : Color.FromArgb(7, 9, 14),
            Icon = this.Icon,
        };
        if (reqX != int.MinValue && reqY != int.MinValue)
        {
            var wa = Screen.FromPoint(new Point(reqX, reqY)).WorkingArea;
            var cx = Math.Clamp(reqX, wa.Left, Math.Max(wa.Left, wa.Right - Math.Min(reqW, wa.Width)));
            var cy = Math.Clamp(reqY, wa.Top, Math.Max(wa.Top, wa.Bottom - Math.Min(reqH, wa.Height)));
            popup.Location = new Point(cx, cy);
        }
        popup.HandleCreated += (_, _) =>
        {
            int dark = (isChat && !_isDarkTheme) ? 0 : 1;
            _ = DwmSetWindowAttribute(popup.Handle, 20, ref dark, Marshal.SizeOf<int>());
            _ = DwmSetWindowAttribute(popup.Handle, 19, ref dark, Marshal.SizeOf<int>());
        };
        var childView = new WebView2
        {
            Dock = DockStyle.Fill,
            DefaultBackgroundColor = popup.BackColor,
        };
        popup.Controls.Add(childView);
        popup.FormClosed += (_, _) =>
        {
            if (IsDisposed || _webView.CoreWebView2 == null) return;
            var jsUrl = JsonSerializer.Serialize(uri.AbsoluteUri);
            try
            {
                BeginInvoke(() =>
                {
                    if (!IsDisposed && _webView.CoreWebView2 != null)
                    {
                        _ = _webView.CoreWebView2.ExecuteScriptAsync($"window.__linkReturnDetachedTab && window.__linkReturnDetachedTab({jsUrl});");
                    }
                });
            }
            catch { }
        };
        popup.Show();
        try
        {
            await childView.EnsureCoreWebView2Async(env);
            childView.CoreWebView2.Settings.IsStatusBarEnabled = false;
            childView.CoreWebView2.Settings.AreDefaultContextMenusEnabled = true;
            childView.CoreWebView2.Settings.UserAgent += " LinkWindows/1.0";
            // 同步主窗口 Cookie 到独立窗口，避免重复登录
            bool hasSessionCookie = false;
            try
            {
                if (_webView.CoreWebView2 != null)
                {
                    var mainCookies = await _webView.CoreWebView2.CookieManager.GetCookiesAsync(_hubUrl);
                    foreach (var c in mainCookies)
                    {
                        if (string.Equals(c.Name, "agenthub_session", StringComparison.Ordinal))
                        {
                            hasSessionCookie = true;
                        }
                        childView.CoreWebView2.CookieManager.AddOrUpdateCookie(c);
                    }
                }
            }
            catch { }
            if (!hasSessionCookie && !string.IsNullOrEmpty(_hubPassword))
            {
                await AutoLoginCookieAsync(childView.CoreWebView2.CookieManager);
            }
            bool childFallbackDone = false;
            childView.CoreWebView2.NavigationCompleted += async (_, args) =>
            {
                if (childFallbackDone || !args.IsSuccess || string.IsNullOrEmpty(_hubPassword)) return;
                var src = childView.CoreWebView2.Source ?? "";
                if (!src.StartsWith(_hubUrl, StringComparison.OrdinalIgnoreCase)) return;
                childFallbackDone = true;
                var jsPw = JsonSerializer.Serialize(_hubPassword);
                var js = $@"(function(){{
                  fetch('/hub/api/auth/me', {{credentials:'same-origin'}})
                    .then(function(r){{ return r.json(); }})
                    .then(function(d){{
                      if (d && d.authenticated) return;
                      return fetch('/hub/api/auth/login', {{
                        method: 'POST',
                        credentials: 'same-origin',
                        headers: {{'Content-Type': 'application/json'}},
                        body: JSON.stringify({{password: {jsPw}}})
                      }}).then(function(r){{ if (r.ok) location.reload(); }});
                    }});
                }})();";
                try { await childView.CoreWebView2.ExecuteScriptAsync(js); } catch { }
            };
            childView.CoreWebView2.DocumentTitleChanged += (_, _) =>
            {
                if (!popup.IsDisposed && !string.IsNullOrWhiteSpace(childView.CoreWebView2.DocumentTitle))
                {
                    popup.Text = childView.CoreWebView2.DocumentTitle;
                }
            };
            childView.CoreWebView2.WindowCloseRequested += (_, _) =>
            {
                if (!popup.IsDisposed) popup.Close();
            };
            childView.CoreWebView2.WebMessageReceived += (_, e) =>
            {
                var msg = e.TryGetWebMessageAsString();
                if (msg != null && msg.StartsWith("popout:", StringComparison.Ordinal))
                {
                    var rawUrl = msg.Substring("popout:".Length).Trim();
                    if (Uri.TryCreate(rawUrl, UriKind.Absolute, out var nextUri) &&
                        Uri.TryCreate(_hubUrl, UriKind.Absolute, out var hubUri) &&
                        string.Equals(nextUri.Host, hubUri.Host, StringComparison.OrdinalIgnoreCase))
                    {
                        BeginInvoke(() => OpenDetachedRdpWindow(nextUri, env));
                    }
                }
            };
            childView.CoreWebView2.NewWindowRequested += (_, e) =>
            {
                if (Uri.TryCreate(e.Uri, UriKind.Absolute, out var nextUri) &&
                    (nextUri.Scheme == Uri.UriSchemeHttp || nextUri.Scheme == Uri.UriSchemeHttps))
                {
                    e.Handled = true;
                    if (Uri.TryCreate(_hubUrl, UriKind.Absolute, out var hubUri) &&
                        string.Equals(nextUri.Host, hubUri.Host, StringComparison.OrdinalIgnoreCase) &&
                        (nextUri.Query.Contains("detached=1", StringComparison.OrdinalIgnoreCase) ||
                         nextUri.Query.Contains("mode=rdp", StringComparison.OrdinalIgnoreCase) ||
                         nextUri.Query.Contains("mode=chat", StringComparison.OrdinalIgnoreCase)))
                    {
                        BeginInvoke(() => OpenDetachedRdpWindow(nextUri, env));
                    }
                    else
                    {
                        Process.Start(new ProcessStartInfo(nextUri.AbsoluteUri) { UseShellExecute = true });
                    }
                }
            };
            childView.Source = uri;
        }
        catch
        {
            if (!popup.IsDisposed) popup.Close();
        }
    }

    // 启动时若配置了口令则自动换取 30 天 HttpOnly Cookie 并写入 WebView2 CookieStore
    private async Task AutoLoginCookieAsync(CoreWebView2CookieManager? targetMgr = null)
    {
        if (string.IsNullOrEmpty(_hubPassword)) return;
        try
        {
            var mgr = targetMgr ?? _webView.CoreWebView2?.CookieManager;
            if (mgr == null) return;
            using var handler = new HttpClientHandler { UseCookies = false };
            using var client = new HttpClient(handler) { Timeout = TimeSpan.FromSeconds(5) };
            var payload = JsonSerializer.Serialize(new { password = _hubPassword });
            using var content = new StringContent(payload, Encoding.UTF8, "application/json");
            using var resp = await client.PostAsync(_loginUrl, content);
            if (!resp.IsSuccessStatusCode || !resp.Headers.TryGetValues("Set-Cookie", out var setCookies))
            {
                return;
            }
            var host = new Uri(_hubUrl).Host;
            foreach (var raw in setCookies)
            {
                var firstPart = raw.Split(';')[0].Trim();
                const string prefix = "agenthub_session=";
                if (!firstPart.StartsWith(prefix, StringComparison.Ordinal))
                {
                    continue;
                }
                var val = firstPart.Substring(prefix.Length);
                var cookie = mgr.CreateCookie(
                    "agenthub_session",
                    val,
                    host,
                    "/"
                );
                cookie.IsHttpOnly = true;
                cookie.IsSecure = true;
                cookie.SameSite = CoreWebView2CookieSameSiteKind.Lax;
                cookie.Expires = DateTime.UtcNow.AddDays(30);
                mgr.AddOrUpdateCookie(cookie);
            }
        }
        catch
        {
            // 网络离线时不阻塞页面打开，由工作台提示当前连接状态
        }
    }

    private void ShowMainWindow()
    {
        if (!Visible)
        {
            Show();
        }
        if (WindowState == FormWindowState.Minimized)
        {
            WindowState = _wasMaximized ? FormWindowState.Maximized : FormWindowState.Normal;
        }
        else if (_wasMaximized && WindowState != FormWindowState.Maximized)
        {
            WindowState = FormWindowState.Maximized;
        }
        BringToFront();
        if (IsHandleCreated)
        {
            _ = SetForegroundWindow(Handle);
        }
        Activate();
    }

    private void OnFormClosing(object? sender, FormClosingEventArgs e)
    {
        SaveWindowBounds();
        if (!_reallyExit && e.CloseReason == CloseReason.UserClosing)
        {
            e.Cancel = true;
            Hide();
        }
    }

    private void OnFormClosed(object? sender, FormClosedEventArgs e)
    {
        _probeTimer.Stop();
        _saveBoundsTimer.Stop();
        SystemEvents.PowerModeChanged -= OnPowerModeChanged;
        _stopWaitEvent.Set();
        _trayIcon.Visible = false;
        _trayIcon.Dispose();
    }

    private bool IsTunnelAlive()
    {
        if (string.IsNullOrEmpty(_tunnelPidFile)) return true;
        try
        {
            if (!File.Exists(_tunnelPidFile)) return false;
            var raw = File.ReadAllText(_tunnelPidFile).Trim();
            if (!int.TryParse(raw, out int pid) || pid <= 0) return false;
            using var proc = Process.GetProcessById(pid);
            return !proc.HasExited && proc.ProcessName.Contains("ssh", StringComparison.OrdinalIgnoreCase);
        }
        catch
        {
            return false;
        }
    }

    private async Task<(bool mcpOk, int count, bool tunnelOk)> CheckHealthOnceAsync()
    {
        bool tunnelOk = IsTunnelAlive();
        try
        {
            using var resp = await _http.GetAsync(LocalReadyUrl);
            var txt = await resp.Content.ReadAsStringAsync();
            int count = 0;
            if (!string.IsNullOrWhiteSpace(txt))
            {
                using var doc = JsonDocument.Parse(txt);
                if (doc.RootElement.TryGetProperty("serverCount", out var sc))
                {
                    count = sc.GetInt32();
                }
            }
            return (resp.IsSuccessStatusCode, count, tunnelOk);
        }
        catch
        {
            return (false, 0, tunnelOk);
        }
    }

    private async Task TryAutoReconnectAsync(string reason, bool forceRestart = false)
    {
        if (_restartingNode || string.IsNullOrEmpty(_restartScript)) return;
        int cooldownSec = forceRestart ? 20 : 60;
        if ((DateTime.UtcNow - _lastAutoReconnectUtc).TotalSeconds < cooldownSec) return;
        if (!forceRestart)
        {
            var (mcpOk, _, tunnelOk) = await CheckHealthOnceAsync();
            if (mcpOk && tunnelOk) return;
        }

        _lastAutoReconnectUtc = DateTime.UtcNow;
        if (IsHandleCreated && !IsDisposed)
        {
            BeginInvoke(() => _nodeStatusItem.Text = $"本机节点：检测到离线({reason})，正在自动重连...");
        }
        await RestartLocalNodeAsync(silent: true);
    }

    private async Task RestartLocalNodeAsync(bool silent)
    {
        if (_restartingNode) return;
        if (string.IsNullOrEmpty(_restartScript) || !File.Exists(_restartScript))
        {
            if (!silent)
            {
                MessageBox.Show("请在 config.json 中配置 restartScript 路径", "Link", MessageBoxButtons.OK, MessageBoxIcon.Warning);
            }
            return;
        }
        _restartingNode = true;
        try
        {
            using var proc = Process.Start(new ProcessStartInfo
            {
                FileName = "powershell.exe",
                Arguments = $"-NoProfile -ExecutionPolicy Bypass -File \"{_restartScript}\"",
                CreateNoWindow = true,
                UseShellExecute = false
            });
            if (proc != null)
            {
                await proc.WaitForExitAsync();
            }
        }
        catch
        {
            // 探测定时任务会如实反映节点状态
        }
        finally
        {
            _restartingNode = false;
        }
        await ProbeLocalNodeAsync();
    }

    private async Task ProbeLocalNodeAsync()
    {
        var (mcpOk, count, tunnelOk) = await CheckHealthOnceAsync();
        string status;
        if (!mcpOk)
        {
            status = "本机节点：mcp-proxy 离线";
        }
        else if (!tunnelOk)
        {
            status = $"本机节点：仅本地 ({count} MCP · 隧道断开)";
        }
        else
        {
            status = $"本机节点：在线 ({count} MCP · 隧道正常)";
        }

        if (IsHandleCreated && !IsDisposed)
        {
            BeginInvoke(() => _nodeStatusItem.Text = status);
        }

        if (!_startupAutoChecked)
        {
            _startupAutoChecked = true;
            if (!mcpOk || !tunnelOk)
            {
                _ = TryAutoReconnectAsync("startup");
            }
        }
        else if (!mcpOk || !tunnelOk)
        {
            _ = TryAutoReconnectAsync("periodic-probe");
        }
    }
}
