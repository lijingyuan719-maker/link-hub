using System;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.Net.Http;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;
using System.Threading.Tasks;
using System.Windows.Forms;
using Microsoft.Web.WebView2.Core;
using Microsoft.Web.WebView2.WinForms;

namespace MeshPilot;

// MeshPilot Windows 原生桌面端（WebView2 + 系统托盘节点状态守护）
internal static class Program
{
    [STAThread]
    private static void Main()
    {
        ApplicationConfiguration.Initialize();
        Application.Run(new HubForm());
    }
}

internal sealed class HubForm : Form
{
    private static readonly string ConfigFilePath = Path.Combine(
        Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
        "MeshPilot",
        "config.json"
    );

    private readonly string _hubUrl;
    private readonly string _loginUrl;
    private readonly string _hubPassword;
    private readonly string _restartScript;
    private const string LocalReadyUrl = "http://127.0.0.1:18080/_readyz";

    private readonly WebView2 _webView = new();
    private readonly NotifyIcon _trayIcon = new();
    private readonly ToolStripMenuItem _nodeStatusItem = new("本机节点：检测中...") { Enabled = false };
    private readonly HttpClient _http = new() { Timeout = TimeSpan.FromSeconds(3) };
    private readonly System.Windows.Forms.Timer _probeTimer = new() { Interval = 10000 };
    private bool _reallyExit;
    private bool _webFallbackDone;

    [DllImport("dwmapi.dll")]
    private static extern int DwmSetWindowAttribute(IntPtr hwnd, int attr, ref int attrValue, int attrSize);

    private void ApplyTitleBarTheme(bool dark)
    {
        if (!IsHandleCreated) return;
        int val = dark ? 1 : 0;
        // DWMWA_USE_IMMERSIVE_DARK_MODE (Windows 11 / 10 20H1+)
        _ = DwmSetWindowAttribute(Handle, 20, ref val, Marshal.SizeOf<int>());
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

    public HubForm()
    {
        var rawUrl = Environment.GetEnvironmentVariable("MESHPILOT_URL");
        if (string.IsNullOrWhiteSpace(rawUrl)) rawUrl = ReadConfigValue("url", "http://127.0.0.1:4100/");
        _hubUrl = rawUrl.EndsWith('/') ? rawUrl : rawUrl + "/";
        _loginUrl = _hubUrl + "hub/api/auth/login";
        _hubPassword = Environment.GetEnvironmentVariable("MESHPILOT_PASSWORD") ?? ReadConfigValue("password", "");
        _restartScript = Environment.GetEnvironmentVariable("MESHPILOT_RESTART_SCRIPT") ?? ReadConfigValue("restartScript", "");

        Text = "MeshPilot";
        Width = 1180;
        Height = 780;
        MinimumSize = new Size(760, 540);
        StartPosition = FormStartPosition.CenterScreen;

        var icoPath = Path.Combine(AppContext.BaseDirectory, "icon.ico");
        if (File.Exists(icoPath))
        {
            Icon = new Icon(icoPath);
        }

        _webView.Dock = DockStyle.Fill;
        Controls.Add(_webView);

        InitTray();
        FormClosing += OnFormClosing;
        Shown += async (_, _) => await InitWebViewAsync();

        _probeTimer.Tick += async (_, _) => await ProbeLocalNodeAsync();
        _probeTimer.Start();
        _ = ProbeLocalNodeAsync();
    }

    private void InitTray()
    {
        var menu = new ContextMenuStrip();
        menu.Items.Add(_nodeStatusItem);
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add("打开MeshPilot", null, (_, _) => ShowMainWindow());
        menu.Items.Add("刷新对话界面", null, (_, _) =>
        {
            if (_webView.CoreWebView2 != null)
            {
                _webView.Reload();
            }
        });
        menu.Items.Add("重启本机节点与隧道", null, (_, _) => RestartLocalNode());
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add("退出", null, (_, _) =>
        {
            _reallyExit = true;
            _trayIcon.Visible = false;
            Application.Exit();
        });

        _trayIcon.Icon = Icon ?? SystemIcons.Application;
        _trayIcon.Text = "MeshPilot · Windows 节点";
        _trayIcon.ContextMenuStrip = menu;
        _trayIcon.DoubleClick += (_, _) => ShowMainWindow();
        _trayIcon.Visible = true;
    }

    private async Task InitWebViewAsync()
    {
        try
        {
            var userDataDir = Path.Combine(
                Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
                "AgentHub",
                "WebView2"
            );
            Directory.CreateDirectory(userDataDir);
            var env = await CoreWebView2Environment.CreateAsync(null, userDataDir);
            await _webView.EnsureCoreWebView2Async(env);
            _webView.CoreWebView2.Settings.IsStatusBarEnabled = false;
            _webView.CoreWebView2.Settings.AreDefaultContextMenusEnabled = true;
            _webView.CoreWebView2.Settings.UserAgent += " AgentHubWindows/1.0";
            _webView.CoreWebView2.WebMessageReceived += (_, e) =>
            {
                var msg = e.TryGetWebMessageAsString();
                if (msg == "theme:dark") BeginInvoke(() => ApplyTitleBarTheme(true));
                else if (msg == "theme:light") BeginInvoke(() => ApplyTitleBarTheme(false));
            };
            _webView.CoreWebView2.NewWindowRequested += (_, e) =>
            {
                if (Uri.TryCreate(e.Uri, UriKind.Absolute, out var uri) &&
                    (uri.Scheme == Uri.UriSchemeHttp || uri.Scheme == Uri.UriSchemeHttps))
                {
                    e.Handled = true;
                    Process.Start(new ProcessStartInfo(uri.AbsoluteUri) { UseShellExecute = true });
                }
            };
            _webView.CoreWebView2.NavigationCompleted += (_, args) =>
            {
                if (_webFallbackDone || !args.IsSuccess) return;
                _webFallbackDone = true;
            };
            await AutoLoginCookieAsync();
            _webView.Source = new Uri(_hubUrl);
        }
        catch (Exception ex)
        {
            MessageBox.Show($"初始化 WebView2 失败：{ex.Message}", "MeshPilot", MessageBoxButtons.OK, MessageBoxIcon.Error);
        }
    }

    // 启动时若配置了口令则自动换取 30 天 HttpOnly Cookie 并写入 WebView2 CookieStore
    private async Task AutoLoginCookieAsync()
    {
        if (string.IsNullOrEmpty(_hubPassword)) return;
        try
        {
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
                var cookie = _webView.CoreWebView2.CookieManager.CreateCookie(
                    "agenthub_session",
                    val,
                    host,
                    "/"
                );
                cookie.IsHttpOnly = true;
                cookie.IsSecure = true;
                cookie.SameSite = CoreWebView2CookieSameSiteKind.Lax;
                cookie.Expires = DateTime.UtcNow.AddDays(30);
                _webView.CoreWebView2.CookieManager.AddOrUpdateCookie(cookie);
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
            WindowState = FormWindowState.Normal;
        }
        Activate();
    }

    private void OnFormClosing(object? sender, FormClosingEventArgs e)
    {
        if (!_reallyExit && e.CloseReason == CloseReason.UserClosing)
        {
            e.Cancel = true;
            Hide();
        }
    }

    private void RestartLocalNode()
    {
        if (string.IsNullOrEmpty(_restartScript) || !File.Exists(_restartScript))
        {
            MessageBox.Show("请在 config.json 中配置 restartScript 路径", "MeshPilot", MessageBoxButtons.OK, MessageBoxIcon.Warning);
            return;
        }
        Task.Run(async () =>
        {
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
            await ProbeLocalNodeAsync();
        });
    }

    private async Task ProbeLocalNodeAsync()
    {
        try
        {
            using var resp = await _http.GetAsync(LocalReadyUrl);
            var txt = await resp.Content.ReadAsStringAsync();
            var count = 0;
            if (!string.IsNullOrWhiteSpace(txt))
            {
                using var doc = JsonDocument.Parse(txt);
                if (doc.RootElement.TryGetProperty("serverCount", out var sc))
                {
                    count = sc.GetInt32();
                }
            }
            var status = resp.IsSuccessStatusCode
                ? $"本机节点：在线 ({count} MCP)"
                : $"本机节点：异常 HTTP {(int)resp.StatusCode}";
            BeginInvoke(() => _nodeStatusItem.Text = status);
        }
        catch
        {
            BeginInvoke(() => _nodeStatusItem.Text = "本机节点：mcp-proxy 离线");
        }
    }
}
