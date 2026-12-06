using System;
using System.Collections.Generic;
using System.Drawing;
using System.IO;
using System.Linq;
using System.Net;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using System.Windows.Forms;

namespace MeshPilotRdp;

/// <summary>
/// 隐私黑屏幕布（WDA_EXCLUDEFROMCAPTURE + 鼠标穿透：物理显示器纯黑防窥，远控抓屏完全可见，断开自动恢复）
/// </summary>
internal static class PrivacyCurtain
{
    private const uint WDA_EXCLUDEFROMCAPTURE = 0x00000011;
    private const int WS_EX_LAYERED = 0x80000;
    private const int WS_EX_TRANSPARENT = 0x20;
    private const int WS_EX_TOOLWINDOW = 0x80;
    private const int WS_EX_NOACTIVATE = 0x08000000;
    private const int WM_HOTKEY = 0x0312;
    private const int HOTKEY_ID = 0x5150;
    private const uint MOD_ALT = 0x0001;
    private const uint MOD_CONTROL = 0x0002;
    private const uint MOD_SHIFT = 0x0004;

    private static readonly object LockObj = new();
    private static Thread? _uiThread;
    private static CurtainForm? _form;
    private static volatile bool _active;

    public static bool IsActive => _active;

    public static bool SetEnabled(bool enabled)
    {
        lock (LockObj)
        {
            if (enabled)
            {
                if (_active && _form != null && !_form.IsDisposed) return true;
                var ready = new ManualResetEventSlim(false);
                bool ok = false;
                _uiThread = new Thread(() =>
                {
                    try
                    {
                        var f = new CurtainForm(() => { _active = false; });
                        _form = f;
                        f.Load += (_, _) =>
                        {
                            // WDA_EXCLUDEFROMCAPTURE 让物理屏纯黑但 DXGI/GDI 采集完全穿透！
                            ok = SetWindowDisplayAffinity(f.Handle, WDA_EXCLUDEFROMCAPTURE);
                            _active = ok;
                            if (!ok) f.Close();
                            ready.Set();
                        };
                        Application.Run(f);
                    }
                    catch
                    {
                        ready.Set();
                    }
                    finally
                    {
                        _active = false;
                        _form = null;
                    }
                });
                _uiThread.IsBackground = true;
                _uiThread.SetApartmentState(ApartmentState.STA);
                _uiThread.Start();
                ready.Wait(3000);
                return ok;
            }
            else
            {
                _active = false;
                var f = _form;
                if (f != null && !f.IsDisposed)
                {
                    try
                    {
                        if (f.IsHandleCreated) f.BeginInvoke(new Action(() => f.Close()));
                        else f.Close();
                    }
                    catch { }
                }
                _form = null;
                return true;
            }
        }
    }

    private sealed class CurtainForm : Form
    {
        private readonly Action _onClosed;

        public CurtainForm(Action onClosed)
        {
            _onClosed = onClosed;
            FormBorderStyle = FormBorderStyle.None;
            BackColor = Color.Black;
            Opacity = 1.0;
            TopMost = true;
            ShowInTaskbar = false;
            StartPosition = FormStartPosition.Manual;
            Bounds = SystemInformation.VirtualScreen;
        }

        protected override CreateParams CreateParams
        {
            get
            {
                var cp = base.CreateParams;
                cp.ExStyle |= WS_EX_LAYERED | WS_EX_TRANSPARENT | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE;
                return cp;
            }
        }

        protected override bool ShowWithoutActivation => true;

        protected override void OnHandleCreated(EventArgs e)
        {
            base.OnHandleCreated(e);
            // 本地紧急退出热键：Ctrl+Alt+Shift+P，防止本机用户无法解除黑屏
            try { RegisterHotKey(Handle, HOTKEY_ID, MOD_CONTROL | MOD_ALT | MOD_SHIFT, (uint)Keys.P); } catch { }
        }

        protected override void WndProc(ref Message m)
        {
            if (m.Msg == WM_HOTKEY && m.WParam.ToInt32() == HOTKEY_ID)
            {
                Close();
                return;
            }
            base.WndProc(ref m);
        }

        protected override void OnFormClosed(FormClosedEventArgs e)
        {
            try { UnregisterHotKey(Handle, HOTKEY_ID); } catch { }
            _onClosed();
            base.OnFormClosed(e);
        }
    }

    [DllImport("user32.dll", SetLastError = true)]
    private static extern bool SetWindowDisplayAffinity(IntPtr hWnd, uint dwAffinity);

    [DllImport("user32.dll", SetLastError = true)]
    private static extern bool RegisterHotKey(IntPtr hWnd, int id, uint fsModifiers, uint vk);

    [DllImport("user32.dll", SetLastError = true)]
    private static extern bool UnregisterHotKey(IntPtr hWnd, int id);
}

/// <summary>
/// 安全文件传输服务：目录浏览、流式下载与流式上传（严禁扫描 OneDrive/iCloud 云盘按需占位目录）
/// </summary>
internal static class FileTransferHandler
{
    private const long MaxTransferBytes = 512L * 1024 * 1024; // 单文件上限 512MB

    private static bool IsBlockedCloudPath(string path)
    {
        var norm = path.Replace('\\', '/').ToLowerInvariant();
        return norm.Contains("onedrive") ||
               norm.Contains("icloud") ||
               norm.Contains("library/cloudstorage") ||
               norm.Contains("library/mobile documents");
    }

    public static async Task HandleListAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        string target = (req.QueryString["path"] ?? "").Trim();
        if (string.IsNullOrEmpty(target))
        {
            target = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        }
        if (IsBlockedCloudPath(target))
        {
            await WriteJsonAsync(resp, 403, new { error = "已禁止访问 OneDrive / iCloud 云盘按需占位目录" });
            return;
        }
        if (!Directory.Exists(target))
        {
            await WriteJsonAsync(resp, 404, new { error = "目录不存在: " + target });
            return;
        }

        var di = new DirectoryInfo(target);
        string parent = di.Parent?.FullName ?? "";
        var entries = new List<object>();

        try
        {
            foreach (var d in di.EnumerateDirectories().OrderBy(x => x.Name, StringComparer.OrdinalIgnoreCase))
            {
                if ((d.Attributes & FileAttributes.System) != 0) continue;
                if (IsBlockedCloudPath(d.FullName)) continue;
                entries.Add(new
                {
                    name = d.Name,
                    path = d.FullName,
                    isDir = true,
                    size = 0L,
                    mtime = new DateTimeOffset(d.LastWriteTimeUtc).ToUnixTimeSeconds()
                });
            }
            foreach (var f in di.EnumerateFiles().OrderBy(x => x.Name, StringComparer.OrdinalIgnoreCase))
            {
                if ((f.Attributes & FileAttributes.System) != 0) continue;
                entries.Add(new
                {
                    name = f.Name,
                    path = f.FullName,
                    isDir = false,
                    size = f.Length,
                    mtime = new DateTimeOffset(f.LastWriteTimeUtc).ToUnixTimeSeconds()
                });
            }
        }
        catch (Exception ex)
        {
            await WriteJsonAsync(resp, 500, new { error = "读取目录失败: " + ex.Message });
            return;
        }

        await WriteJsonAsync(resp, 200, new { ok = true, path = di.FullName, parent, entries });
    }

    public static async Task HandleDownloadAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        string filePath = (req.QueryString["path"] ?? "").Trim();
        if (string.IsNullOrEmpty(filePath) || IsBlockedCloudPath(filePath))
        {
            await WriteJsonAsync(resp, 403, new { error = "路径非法或禁止访问云盘目录" });
            return;
        }
        if (!File.Exists(filePath))
        {
            await WriteJsonAsync(resp, 404, new { error = "文件不存在" });
            return;
        }
        var fi = new FileInfo(filePath);
        if (fi.Length > MaxTransferBytes)
        {
            await WriteJsonAsync(resp, 413, new { error = "文件超过 512MB 传输上限" });
            return;
        }

        resp.StatusCode = 200;
        resp.ContentType = "application/octet-stream";
        resp.ContentLength64 = fi.Length;
        resp.Headers["Content-Disposition"] = $"attachment; filename*=UTF-8''{Uri.EscapeDataString(fi.Name)}";

        await using var fs = new FileStream(filePath, FileMode.Open, FileAccess.Read, FileShare.ReadWrite, 65536, true);
        await fs.CopyToAsync(resp.OutputStream, 65536);
    }

    public static async Task HandleUploadAsync(HttpListenerRequest req, HttpListenerResponse resp)
    {
        string dir = (req.QueryString["dir"] ?? "").Trim();
        string rawName = (req.QueryString["name"] ?? "").Trim();
        if (string.IsNullOrEmpty(dir))
        {
            dir = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), "Downloads");
        }
        if (IsBlockedCloudPath(dir))
        {
            await WriteJsonAsync(resp, 403, new { error = "禁止写入 OneDrive / iCloud 云盘目录" });
            return;
        }
        string safeName = Path.GetFileName(rawName);
        if (string.IsNullOrWhiteSpace(safeName) || safeName == "." || safeName == "..")
        {
            await WriteJsonAsync(resp, 400, new { error = "文件名无效" });
            return;
        }
        Directory.CreateDirectory(dir);
        string dstPath = Path.Combine(dir, safeName);

        long written = 0;
        var buf = new byte[65536];
        await using (var fs = new FileStream(dstPath, FileMode.Create, FileAccess.Write, FileShare.None, 65536, true))
        {
            int n;
            while ((n = await req.InputStream.ReadAsync(buf, 0, buf.Length)) > 0)
            {
                written += n;
                if (written > MaxTransferBytes)
                {
                    await WriteJsonAsync(resp, 413, new { error = "上传文件超过 512MB 上限" });
                    return;
                }
                await fs.WriteAsync(buf, 0, n);
            }
        }

        await WriteJsonAsync(resp, 200, new { ok = true, path = dstPath, size = written });
    }

    private static async Task WriteJsonAsync(HttpListenerResponse resp, int status, object payload)
    {
        byte[] data = JsonSerializer.SerializeToUtf8Bytes(payload);
        resp.StatusCode = status;
        resp.ContentType = "application/json; charset=utf-8";
        resp.ContentLength64 = data.Length;
        await resp.OutputStream.WriteAsync(data, 0, data.Length);
    }
}
