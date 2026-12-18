using System;
using System.Collections.Generic;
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

// Link (link-hub) Windows 一体化原生桌面端：主界面 + 内嵌 mcp-proxy/MeshPilotRdp/meshpilot-p2p/SSH 隧道看门狗 + 作业树零残留回收 + 一键自更新
internal static class Program
{
    public const string AppVersion = "1.1.1";
    public const int AppBuild = 5;

    private const string MutexName = @"Local\MeshPilot_Win_SingleInstance_v1";
    private const string ActivateEventName = @"Local\MeshPilot_Win_Activate_v1";

    [STAThread]
    private static void Main(string[] args)
    {
        bool startInBackground = false;
        for (int i = 0; i < args.Length; i++)
        {
            if (string.Equals(args[i], "--background", StringComparison.OrdinalIgnoreCase))
            {
                startInBackground = true;
            }
            else if (args[i] == "--wait-pid" && i + 1 < args.Length && int.TryParse(args[i + 1], out int oldPid) && oldPid > 0)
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
            // 已有运行中实例：非静默拉起时唤醒主窗口并退出，避免重复启动内嵌服务
            if (!startInBackground)
            {
                try { activateEvent.Set(); } catch { }
            }
            return;
        }

        ApplicationConfiguration.Initialize();
        using var form = new HubForm(activateEvent, startInBackground);
        Application.Run(form);
    }
}

// Windows Job Object 封装：启用 KILL_ON_JOB_CLOSE，确保主进程退出或自更新时连同子孙进程彻底释放文件锁
internal sealed class ProcessJobGroup : IDisposable
{
    private const int JobObjectExtendedLimitInformation = 9;
    private const uint JobObjectLimitKillOnJobClose = 0x2000;

    [StructLayout(LayoutKind.Sequential)]
    private struct IO_COUNTERS
    {
        public ulong ReadOperationCount;
        public ulong WriteOperationCount;
        public ulong OtherOperationCount;
        public ulong ReadTransferCount;
        public ulong WriteTransferCount;
        public ulong OtherTransferCount;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct JOBOBJECT_BASIC_LIMIT_INFORMATION
    {
        public long PerProcessUserTimeLimit;
        public long PerJobUserTimeLimit;
        public uint LimitFlags;
        public UIntPtr MinimumWorkingSetSize;
        public UIntPtr MaximumWorkingSetSize;
        public uint ActiveProcessLimit;
        public UIntPtr Affinity;
        public uint PriorityClass;
        public uint SchedulingClass;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct JOBOBJECT_EXTENDED_LIMIT_INFORMATION
    {
        public JOBOBJECT_BASIC_LIMIT_INFORMATION BasicLimitInformation;
        public IO_COUNTERS IoInfo;
        public UIntPtr ProcessMemoryLimit;
        public UIntPtr JobMemoryLimit;
        public UIntPtr PeakProcessMemoryUsed;
        public UIntPtr PeakJobMemoryUsed;
    }

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern IntPtr CreateJobObjectW(IntPtr lpJobAttributes, string? lpName);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool SetInformationJobObject(IntPtr hJob, int infoType, ref JOBOBJECT_EXTENDED_LIMIT_INFORMATION lpJobObjectInfo, uint cbJobObjectInfoLength);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool AssignProcessToJobObject(IntPtr hJob, IntPtr hProcess);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool CloseHandle(IntPtr hObject);

    private IntPtr _handle;
    private readonly object _lock = new();

    public ProcessJobGroup()
    {
        _handle = CreateJobObjectW(IntPtr.Zero, null);
        if (_handle != IntPtr.Zero)
        {
            var info = new JOBOBJECT_EXTENDED_LIMIT_INFORMATION();
            info.BasicLimitInformation.LimitFlags = JobObjectLimitKillOnJobClose;
            SetInformationJobObject(_handle, JobObjectExtendedLimitInformation, ref info, (uint)Marshal.SizeOf<JOBOBJECT_EXTENDED_LIMIT_INFORMATION>());
        }
    }

    public void Assign(Process proc)
    {
        lock (_lock)
        {
            if (_handle == IntPtr.Zero) return;
            try { AssignProcessToJobObject(_handle, proc.Handle); } catch { }
        }
    }

    public void Dispose()
    {
        lock (_lock)
        {
            if (_handle != IntPtr.Zero)
            {
                CloseHandle(_handle);
                _handle = IntPtr.Zero;
            }
        }
    }
}

internal sealed class EmbeddedNodeConfig
{
    public bool Enabled { get; init; }
    public string McpConfigPath { get; init; } = "";
    public string McpProxyFallbackBin { get; init; } = "";
    public string WorkingDir { get; init; } = "";
    public string LogDir { get; init; } = "";
    public int RdpPort { get; init; } = 18092;
    public int P2pPort { get; init; } = 18094;
    public string FfmpegPath { get; init; } = "";
    public string SshTarget { get; init; } = "";
    public string SshKeyPath { get; init; } = "";
    public List<string> SshForwards { get; init; } = new();
    public bool AutoInstallTools { get; init; } = true;
    public string ToolsDir { get; init; } = "";

    public static EmbeddedNodeConfig Load(string appDataDir)
    {
        var cfgPath = Environment.GetEnvironmentVariable("MESHPILOT_NODE_CONFIG");
        if (string.IsNullOrWhiteSpace(cfgPath))
        {
            cfgPath = Path.Combine(appDataDir, "node.json");
        }

        JsonDocument? doc = null;
        try
        {
            if (File.Exists(cfgPath))
            {
                doc = JsonDocument.Parse(File.ReadAllText(cfgPath, Encoding.UTF8));
            }
        }
        catch { }

        string ReadStr(string key, string? envKey, string fallback)
        {
            if (!string.IsNullOrEmpty(envKey))
            {
                var ev = Environment.GetEnvironmentVariable(envKey)?.Trim();
                if (!string.IsNullOrEmpty(ev)) return ev;
            }
            if (doc != null && doc.RootElement.TryGetProperty(key, out var p) && p.ValueKind == JsonValueKind.String)
            {
                var v = p.GetString()?.Trim();
                if (!string.IsNullOrEmpty(v)) return v;
            }
            return fallback;
        }

        int ReadInt(string key, int fallback)
        {
            if (doc != null && doc.RootElement.TryGetProperty(key, out var p) && p.ValueKind == JsonValueKind.Number && p.TryGetInt32(out int v) && v > 0)
            {
                return v;
            }
            return fallback;
        }

        bool? ReadBool(string key)
        {
            if (doc != null && doc.RootElement.TryGetProperty(key, out var p) && (p.ValueKind == JsonValueKind.True || p.ValueKind == JsonValueKind.False))
            {
                return p.GetBoolean();
            }
            return null;
        }

        // 开源默认空节点参数（按需通过 node.json 启用被控节点模式）
        const string defaultMcpConfig = "";
        string defaultWorkDir = appDataDir;
        string defaultLogDir = Path.Combine(appDataDir, "logs");
        const string defaultFfmpeg = "";
        const string defaultSshTarget = "";
        const string defaultSshKey = "";
        string[] defaultForwards = Array.Empty<string>();
        string defaultToolsDir = Path.Combine(appDataDir, "local-tools");

        var mcpCfg = ReadStr("mcpConfig", "MESHPILOT_MCP_CONFIG", defaultMcpConfig);
        var mcpFallback = ReadStr("mcpProxyBin", null, "");
        var workDir = ReadStr("workingDir", null, defaultWorkDir);
        var logDir = ReadStr("logDir", null, defaultLogDir);
        var rdpPort = ReadInt("rdpPort", 18092);
        var p2pPort = ReadInt("p2pPort", 18094);
        var ffmpegPath = ReadStr("ffmpegPath", "MESHPILOT_FFMPEG_PATH", defaultFfmpeg);
        var sshTarget = ReadStr("sshTarget", "MESHPILOT_SSH_TARGET", defaultSshTarget);
        var sshKey = ReadStr("sshKey", "MESHPILOT_SSH_KEY", defaultSshKey);
        var toolsDir = ReadStr("toolsDir", null, defaultToolsDir);
        var autoInstall = ReadBool("autoInstallTools") ?? true;

        var forwards = new List<string>();
        if (doc != null && doc.RootElement.TryGetProperty("sshForwards", out var arr) && arr.ValueKind == JsonValueKind.Array)
        {
            foreach (var item in arr.EnumerateArray())
            {
                if (item.ValueKind == JsonValueKind.String)
                {
                    var s = item.GetString()?.Trim();
                    if (!string.IsNullOrEmpty(s)) forwards.Add(s);
                }
            }
        }
        if (forwards.Count == 0)
        {
            forwards.AddRange(defaultForwards);
        }

        var explicitEnabled = ReadBool("enabled");
        bool hasCfg = !string.IsNullOrWhiteSpace(mcpCfg) && File.Exists(mcpCfg);
        bool enabled = (explicitEnabled ?? hasCfg) && hasCfg;

        doc?.Dispose();
        return new EmbeddedNodeConfig
        {
            Enabled = enabled,
            McpConfigPath = mcpCfg,
            McpProxyFallbackBin = mcpFallback,
            WorkingDir = string.IsNullOrWhiteSpace(workDir) ? appDataDir : workDir,
            LogDir = string.IsNullOrWhiteSpace(logDir) ? Path.Combine(appDataDir, "logs") : logDir,
            RdpPort = rdpPort,
            P2pPort = p2pPort,
            FfmpegPath = ffmpegPath,
            SshTarget = sshTarget,
            SshKeyPath = sshKey,
            SshForwards = forwards,
            AutoInstallTools = autoInstall,
            ToolsDir = toolsDir,
        };
    }
}

// 内嵌本机节点服务看门狗：在单一进程内托管 mcp-proxy.exe、MeshPilotRdp.exe、meshpilot-p2p.exe 与统一多端口 SSH 反向隧道
internal sealed class EmbeddedNodeSupervisor : IDisposable
{
    public EmbeddedNodeConfig Config { get; }
    private readonly object _lock = new();
    private readonly Dictionary<string, Process> _procs = new();
    private ProcessJobGroup? _job;
    private CancellationTokenSource? _cts;

    public EmbeddedNodeSupervisor(EmbeddedNodeConfig config)
    {
        Config = config;
        try { Directory.CreateDirectory(Config.LogDir); } catch { }
    }

    public bool IsEnabled => Config.Enabled;

    public bool IsTunnelRunning
    {
        get
        {
            lock (_lock)
            {
                return _procs.TryGetValue("ssh-tunnel", out var p) && !p.HasExited;
            }
        }
    }

    private string? ResolveServiceExe(string exeName, string? fallbackPath = null)
    {
        var bundled = Path.Combine(AppContext.BaseDirectory, "services", exeName);
        if (File.Exists(bundled)) return bundled;
        var rootSame = Path.Combine(AppContext.BaseDirectory, exeName);
        if (File.Exists(rootSame)) return rootSame;
        if (!string.IsNullOrWhiteSpace(fallbackPath) && File.Exists(fallbackPath)) return fallbackPath;
        return null;
    }

    public void Start()
    {
        if (!Config.Enabled) return;
        CancellationToken token;
        lock (_lock)
        {
            if (_cts != null) return;
            _job = new ProcessJobGroup();
            _cts = new CancellationTokenSource();
            token = _cts.Token;
        }

        _ = Task.Run(() =>
        {
            EnsureLocalToolsIfNeeded(token);
            if (token.IsCancellationRequested) return;
            LaunchAllLoops(token);
        }, token);
    }

    public void RestartTunnel()
    {
        if (!Config.Enabled) return;
        Process? p;
        lock (_lock)
        {
            _procs.TryGetValue("ssh-tunnel", out p);
        }
        if (p != null)
        {
            try { if (!p.HasExited) p.Kill(entireProcessTree: true); } catch { }
        }
    }

    public async Task RestartAllAsync()
    {
        if (!Config.Enabled) return;
        StopAll();
        await Task.Delay(500);
        Start();
    }

    public void StopAll()
    {
        CancellationTokenSource? oldCts;
        ProcessJobGroup? oldJob;
        List<Process> active;
        lock (_lock)
        {
            oldCts = _cts;
            _cts = null;
            oldJob = _job;
            _job = null;
            active = new List<Process>(_procs.Values);
            _procs.Clear();
        }
        try { oldCts?.Cancel(); } catch { }
        foreach (var p in active)
        {
            try { if (!p.HasExited) p.Kill(entireProcessTree: true); } catch { }
        }
        // 关闭 Job Object 句柄：由 Windows 内核立刻清理全部关联子进程与孙进程
        try { oldJob?.Dispose(); } catch { }
        try { oldCts?.Dispose(); } catch { }
    }

    public void Dispose() => StopAll();

    private void LaunchAllLoops(CancellationToken token)
    {
        // 1. 内嵌 mcp-proxy.exe（聚合 desktop-commander / agent-desktop / chrome-devtools）
        var mcpExe = ResolveServiceExe("mcp-proxy.exe", Config.McpProxyFallbackBin);
        if (!string.IsNullOrEmpty(mcpExe))
        {
            StartServiceLoop(
                name: "mcp-proxy",
                exePath: mcpExe,
                args: new[] { "-config", Config.McpConfigPath },
                workingDir: Config.WorkingDir,
                extraEnv: null,
                retrySeconds: 3,
                token: token
            );
        }

        // 2. 内嵌远程桌面代理 MeshPilotRdp.exe
        var rdpExe = ResolveServiceExe("MeshPilotRdp.exe");
        if (!string.IsNullOrEmpty(rdpExe))
        {
            var rdpEnv = new Dictionary<string, string>
            {
                ["MESHPILOT_MCP_CONFIG"] = Config.McpConfigPath,
                ["MESHPILOT_RDP_PORT"] = Config.RdpPort.ToString(),
            };
            if (!string.IsNullOrWhiteSpace(Config.FfmpegPath))
            {
                rdpEnv["MESHPILOT_FFMPEG_PATH"] = Config.FfmpegPath;
            }
            StartServiceLoop(
                name: "rdp-agent",
                exePath: rdpExe,
                args: Array.Empty<string>(),
                workingDir: Path.GetDirectoryName(rdpExe) ?? Config.WorkingDir,
                extraEnv: rdpEnv,
                retrySeconds: 3,
                token: token
            );
        }

        // 3. 内嵌远程桌面 P2P 加速服务 meshpilot-p2p.exe
        var p2pExe = ResolveServiceExe("meshpilot-p2p.exe");
        if (!string.IsNullOrEmpty(p2pExe))
        {
            var p2pEnv = new Dictionary<string, string>
            {
                ["MESHPILOT_MCP_CONFIG"] = Config.McpConfigPath,
                ["MESHPILOT_P2P_PORT"] = Config.P2pPort.ToString(),
                ["MESHPILOT_RDP_BASE"] = $"http://127.0.0.1:{Config.RdpPort}",
            };
            StartServiceLoop(
                name: "rdp-p2p",
                exePath: p2pExe,
                args: Array.Empty<string>(),
                workingDir: Path.GetDirectoryName(p2pExe) ?? Config.WorkingDir,
                extraEnv: p2pEnv,
                retrySeconds: 5,
                token: token
            );
        }

        // 4. 统一单连接 SSH 多端口反向隧道（一条连接同时转发 MCP 与远控端口）
        var sshExe = @"C:\WINDOWS\System32\OpenSSH\ssh.exe";
        if (!File.Exists(sshExe)) sshExe = "ssh.exe";
        if (!string.IsNullOrWhiteSpace(Config.SshTarget) &&
            !string.IsNullOrWhiteSpace(Config.SshKeyPath) &&
            File.Exists(Config.SshKeyPath) &&
            Config.SshForwards.Count > 0)
        {
            var sshArgs = new List<string>
            {
                "-i", Config.SshKeyPath,
                "-N", "-T",
                "-o", "IdentitiesOnly=yes",
                "-o", "BatchMode=yes",
                "-o", "StrictHostKeyChecking=accept-new",
                "-o", "ExitOnForwardFailure=yes",
                "-o", "ServerAliveInterval=15",
                "-o", "ServerAliveCountMax=3",
                "-o", "ConnectionAttempts=3",
                "-o", "ConnectTimeout=10",
            };
            foreach (var fwd in Config.SshForwards)
            {
                sshArgs.Add("-R");
                sshArgs.Add(fwd);
            }
            sshArgs.Add(Config.SshTarget);
            StartServiceLoop(
                name: "ssh-tunnel",
                exePath: sshExe,
                args: sshArgs,
                workingDir: Config.WorkingDir,
                extraEnv: null,
                retrySeconds: 5,
                token: token
            );
        }
    }

    private void StartServiceLoop(
        string name,
        string exePath,
        IEnumerable<string> args,
        string workingDir,
        Dictionary<string, string>? extraEnv,
        int retrySeconds,
        CancellationToken token)
    {
        _ = Task.Run(async () =>
        {
            var argList = new List<string>(args);
            var logPath = Path.Combine(Config.LogDir, $"link-{name}.log");

            while (!token.IsCancellationRequested)
            {
                Process? proc = null;
                StreamWriter? logWriter = null;
                try
                {
                    if (File.Exists(logPath) && new FileInfo(logPath).Length > 10 * 1024 * 1024)
                    {
                        try { File.WriteAllText(logPath, ""); } catch { }
                    }
                    logWriter = new StreamWriter(new FileStream(logPath, FileMode.Append, FileAccess.Write, FileShare.ReadWrite), Encoding.UTF8) { AutoFlush = true };

                    var psi = new ProcessStartInfo
                    {
                        FileName = exePath,
                        WorkingDirectory = Directory.Exists(workingDir) ? workingDir : AppContext.BaseDirectory,
                        UseShellExecute = false,
                        CreateNoWindow = true,
                        RedirectStandardOutput = true,
                        RedirectStandardError = true,
                        StandardOutputEncoding = Encoding.UTF8,
                        StandardErrorEncoding = Encoding.UTF8,
                    };
                    foreach (var a in argList) psi.ArgumentList.Add(a);
                    if (extraEnv != null)
                    {
                        foreach (var kv in extraEnv) psi.Environment[kv.Key] = kv.Value;
                    }

                    proc = new Process { StartInfo = psi };
                    var writerRef = logWriter;
                    proc.OutputDataReceived += (_, e) => { if (e.Data != null) { try { writerRef.WriteLine(e.Data); } catch { } } };
                    proc.ErrorDataReceived += (_, e) => { if (e.Data != null) { try { writerRef.WriteLine(e.Data); } catch { } } };

                    if (proc.Start())
                    {
                        lock (_lock)
                        {
                            if (token.IsCancellationRequested || _job == null)
                            {
                                try { proc.Kill(entireProcessTree: true); } catch { }
                                return;
                            }
                            _job.Assign(proc);
                            _procs[name] = proc;
                        }
                        proc.BeginOutputReadLine();
                        proc.BeginErrorReadLine();
                        await proc.WaitForExitAsync(token);
                    }
                }
                catch (OperationCanceledException)
                {
                    break;
                }
                catch (Exception ex)
                {
                    try { logWriter?.WriteLine($"[{DateTime.Now:HH:mm:ss}] [{name}] 启动异常: {ex.Message}"); } catch { }
                }
                finally
                {
                    lock (_lock)
                    {
                        if (proc != null && _procs.TryGetValue(name, out var cur) && ReferenceEquals(cur, proc))
                        {
                            _procs.Remove(name);
                        }
                    }
                    try { proc?.Dispose(); } catch { }
                    try { logWriter?.Dispose(); } catch { }
                }

                if (token.IsCancellationRequested) break;
                try { await Task.Delay(TimeSpan.FromSeconds(retrySeconds), token); } catch { break; }
            }
        }, token);
    }

    // 面向新安装机器：若配置开启自动装插件且 Node MCP 工具包缺失，自动拉起一次 npm install
    private void EnsureLocalToolsIfNeeded(CancellationToken token)
    {
        if (!Config.AutoInstallTools || string.IsNullOrWhiteSpace(Config.ToolsDir)) return;
        var marker = Path.Combine(Config.ToolsDir, "node_modules", "@wonderwhy-er", "desktop-commander", "package.json");
        if (File.Exists(marker)) return;

        var npmCmd = @"C:\Program Files\nodejs\npm.cmd";
        if (!File.Exists(npmCmd)) npmCmd = "npm.cmd";
        try
        {
            Directory.CreateDirectory(Config.ToolsDir);
            var pkgJson = Path.Combine(Config.ToolsDir, "package.json");
            if (!File.Exists(pkgJson))
            {
                File.WriteAllText(pkgJson, "{\"name\":\"link-local-tools\",\"version\":\"1.0.0\",\"private\":true}\n", Encoding.UTF8);
            }
            using var p = Process.Start(new ProcessStartInfo
            {
                FileName = npmCmd,
                Arguments = "install --no-audit --no-fund @wonderwhy-er/desktop-commander chrome-devtools-mcp",
                WorkingDirectory = Config.ToolsDir,
                UseShellExecute = false,
                CreateNoWindow = true,
            });
            if (p != null)
            {
                p.WaitForExitAsync(token).GetAwaiter().GetResult();
            }
        }
        catch { }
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
    private const string LocalReadyUrl = "http://127.0.0.1:18080/_readyz";
    private readonly string _rdpHealthUrl;

    private readonly EventWaitHandle _activateEvent;
    private readonly ManualResetEventSlim _stopWaitEvent = new(false);
    private readonly EmbeddedNodeSupervisor _supervisor;
    private WebView2 _webView = new();
    private readonly NotifyIcon _trayIcon = new();
    private readonly ToolStripMenuItem _nodeStatusItem = new("本机节点：检测中...") { Enabled = false };
    private readonly HttpClient _http = new() { Timeout = TimeSpan.FromSeconds(3) };
    private readonly System.Windows.Forms.Timer _probeTimer = new() { Interval = 10000 };
    private readonly System.Windows.Forms.Timer _saveBoundsTimer = new() { Interval = 400 };

    private bool _allowVisible;
    private bool _webViewStarted;
    private bool _reallyExit;
    private bool _webFallbackDone;
    private bool _windowReady;
    private bool _wasMaximized;
    private bool _isDarkTheme;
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

    protected override void SetVisibleCore(bool value)
    {
        if (!_allowVisible && value)
        {
            if (!IsHandleCreated) CreateHandle();
            base.SetVisibleCore(false);
            return;
        }
        base.SetVisibleCore(value);
    }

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

    public HubForm(EventWaitHandle activateEvent, bool startInBackground)
    {
        _activateEvent = activateEvent;
        _allowVisible = !startInBackground;
        Directory.CreateDirectory(AppDataDir);

        var rawUrl = Environment.GetEnvironmentVariable("MESHPILOT_URL");
        if (string.IsNullOrWhiteSpace(rawUrl)) rawUrl = ReadConfigValue("url", "http://127.0.0.1:4100/");
        _hubUrl = rawUrl.EndsWith('/') ? rawUrl : rawUrl + "/";
        _loginUrl = _hubUrl + "hub/api/auth/login";
        _hubPassword = Environment.GetEnvironmentVariable("MESHPILOT_PASSWORD") ?? ReadConfigValue("password", "");

        _supervisor = new EmbeddedNodeSupervisor(EmbeddedNodeConfig.Load(AppDataDir));
        _rdpHealthUrl = $"http://127.0.0.1:{_supervisor.Config.RdpPort}/_health";
        _supervisor.Start();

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
            if (!_webViewStarted)
            {
                _webViewStarted = true;
                await InitWebViewAsync();
            }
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
            _supervisor.RestartTunnel();
            await ProbeLocalNodeAsync();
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
        menu.Items.Add("重启本机节点与隧道", null, (_, _) => _ = RestartLocalNodeAsync());
        menu.Items.Add(new ToolStripSeparator());
        menu.Items.Add("退出 Link（停止本机节点）", null, (_, _) => ExitApp());

        _trayIcon.Icon = Icon ?? SystemIcons.Application;
        _trayIcon.Text = "Link · Windows 一体化节点";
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
        _supervisor.StopAll();
        _trayIcon.Visible = false;
        Application.Exit();
    }

    // 仅在可信主文档中提供节点签名，子窗口不可发起客户端升级。
    private string NativeInfoScript(bool supportsSelfUpdate)
    {
        object? nodeProof = null;
        if (_supervisor.IsEnabled)
        {
            try
            {
                using var doc = JsonDocument.Parse(File.ReadAllText(_supervisor.Config.McpConfigPath, Encoding.UTF8));
                var token = doc.RootElement.GetProperty("mcpProxy").GetProperty("options").GetProperty("authTokens")[0].GetString()?.Trim();
                if (!string.IsNullOrEmpty(token))
                {
                    var nonce = Guid.NewGuid().ToString();
                    var digest = HMACSHA256.HashData(Encoding.UTF8.GetBytes(token), Encoding.UTF8.GetBytes("link-node:v1:" + nonce));
                    nodeProof = new { nonce, proof = Convert.ToHexString(digest).ToLowerInvariant() };
                }
            }
            catch (Exception ex) { Debug.WriteLine("无法读取节点标识：" + ex.GetType().Name); }
        }
        var info = JsonSerializer.Serialize(new { platform = "windows", version = Program.AppVersion, build = Program.AppBuild, supportsSelfUpdate, unifiedNode = true, nodeProof });
        return $"if (window.top === window && location.origin === new URL({JsonSerializer.Serialize(_hubUrl)}).origin) window.__LINK_NATIVE_APP__ = {info};";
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
            _webView.CoreWebView2.Settings.UserAgent += " LinkWindows/1.1";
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
            await _webView.CoreWebView2.AddScriptToExecuteOnDocumentCreatedAsync(NativeInfoScript(true));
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
                    if ((DateTime.UtcNow - _lastAutoReconnectUtc).TotalSeconds >= 15)
                    {
                        _lastAutoReconnectUtc = DateTime.UtcNow;
                        // 仅重连 SSH 隧道，保留本机 mcp-proxy / chrome-devtools-mcp，避免 Chrome 反复弹远程调试授权
                        _ = ReconnectTunnelOnlyAsync();
                    }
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

    // Windows 一体化自更新：流式下载 ZIP -> 校验 SHA-256 -> 解压 -> 停止内嵌作业树释放全部文件锁 -> 覆盖目录并重启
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
Start-Sleep -Milliseconds 500
$copied = $false
for ($try = 0; $try -lt 25; $try++) {{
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
            await childView.CoreWebView2.AddScriptToExecuteOnDocumentCreatedAsync(NativeInfoScript(false));
            childView.CoreWebView2.Settings.IsStatusBarEnabled = false;
            childView.CoreWebView2.Settings.AreDefaultContextMenusEnabled = true;
            childView.CoreWebView2.Settings.UserAgent += " LinkWindows/1.1";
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
                var cookie = mgr.CreateCookie("agenthub_session", val, host, "/");
                cookie.IsHttpOnly = true;
                cookie.IsSecure = true;
                cookie.SameSite = CoreWebView2CookieSameSiteKind.Lax;
                cookie.Expires = DateTime.UtcNow.AddDays(30);
                mgr.AddOrUpdateCookie(cookie);
            }
        }
        catch { }
    }

    private void ShowMainWindow()
    {
        _allowVisible = true;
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
        _supervisor.Dispose();
        _stopWaitEvent.Set();
        _trayIcon.Visible = false;
        _trayIcon.Dispose();
    }

    private async Task ReconnectTunnelOnlyAsync()
    {
        if (_restartingNode || !_supervisor.IsEnabled) return;
        _restartingNode = true;
        if (IsHandleCreated && !IsDisposed)
        {
            BeginInvoke(() => _nodeStatusItem.Text = "本机节点：正在重连 SSH 隧道...");
        }
        try
        {
            _supervisor.RestartTunnel();
            await Task.Delay(1500);
        }
        finally
        {
            _restartingNode = false;
        }
        await ProbeLocalNodeAsync();
    }

    private async Task RestartLocalNodeAsync()
    {
        if (_restartingNode || !_supervisor.IsEnabled) return;
        _restartingNode = true;
        if (IsHandleCreated && !IsDisposed)
        {
            BeginInvoke(() => _nodeStatusItem.Text = "本机节点：正在重启内嵌服务与隧道...");
        }
        try
        {
            await _supervisor.RestartAllAsync();
            await Task.Delay(1500);
        }
        finally
        {
            _restartingNode = false;
        }
        await ProbeLocalNodeAsync();
    }

    private async Task ProbeLocalNodeAsync()
    {
        if (!_supervisor.IsEnabled)
        {
            if (IsHandleCreated && !IsDisposed)
            {
                BeginInvoke(() => _nodeStatusItem.Text = "本机节点：仅控制端模式");
            }
            return;
        }

        bool mcpOk = false;
        int count = 0;
        bool rdpOk = false;
        try
        {
            using var resp = await _http.GetAsync(LocalReadyUrl);
            var txt = await resp.Content.ReadAsStringAsync();
            if (resp.IsSuccessStatusCode && !string.IsNullOrWhiteSpace(txt))
            {
                mcpOk = true;
                using var doc = JsonDocument.Parse(txt);
                if (doc.RootElement.TryGetProperty("serverCount", out var sc))
                {
                    count = sc.GetInt32();
                }
            }
        }
        catch { }

        try
        {
            using var resp = await _http.GetAsync(_rdpHealthUrl);
            rdpOk = resp.IsSuccessStatusCode;
        }
        catch { }

        bool tunnelOk = _supervisor.IsTunnelRunning;
        string rdpText = rdpOk ? "远控" : "远控启动中";
        string status;
        if (!mcpOk)
        {
            status = "本机节点：mcp-proxy 启动中/离线";
        }
        else if (!tunnelOk)
        {
            status = $"本机节点：仅本地 ({count} MCP · {rdpText} · 隧道重连中)";
        }
        else
        {
            status = $"本机节点：在线 ({count} MCP · {rdpText} · 隧道正常)";
        }

        if (IsHandleCreated && !IsDisposed)
        {
            BeginInvoke(() => _nodeStatusItem.Text = status);
        }
    }
}
