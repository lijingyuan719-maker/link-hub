# 注册 Link Windows 远程桌面代理、P2P 加速服务与 SSH 反向隧道为当前用户交互式登录自启计划任务
# 用法示例：
#   .\install_tasks.ps1 -BinDir "C:\link\rdp-agent\bin" -McpConfig "C:\link\config\mcp-proxy.json" -SshHost "root@your-server" -SshKey "C:\Users\you\.ssh\id_ed25519"
param(
    [Parameter(Mandatory = $true)]
    [string]$BinDir,
    [string]$McpConfig = "",
    [string]$LogDir = (Join-Path $env:LOCALAPPDATA "MeshPilot\logs"),
    [string]$SshHost = "",
    [string]$SshKey = "",
    [int]$RemotePort = 18202,
    [int]$LocalPort = 18092,
    [string]$PythonwExe = ""
)

$ErrorActionPreference = "Stop"

if (-not $PythonwExe) {
    $found = Get-Command pythonw.exe -ErrorAction SilentlyContinue
    if ($found) {
        $PythonwExe = $found.Source
    } else {
        throw "未找到 pythonw.exe，请先安装 Python 3 或通过 -PythonwExe 指定路径。"
    }
}

$GuardianPath = Join-Path $PSScriptRoot "rdp_guardian.py"
if (-not (Test-Path $GuardianPath)) {
    throw "未找到守护脚本：$GuardianPath"
}

$User = "$env:USERDOMAIN\$env:USERNAME"
$Settings = New-ScheduledTaskSettingsSet `
    -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries `
    -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -MultipleInstances IgnoreNew `
    -RestartCount 999 `
    -RestartInterval (New-TimeSpan -Minutes 1) `
    -StartWhenAvailable
$Trigger = New-ScheduledTaskTrigger -AtLogOn -User $User
# 必须使用 Interactive 登录令牌，确保 DXGI 桌面抓取与键鼠注入运行在当前桌面会话
$Principal = New-ScheduledTaskPrincipal -UserId $User -LogonType Interactive -RunLevel Limited

$CommonArgs = "--bin-dir `"$BinDir`" --log-dir `"$LogDir`" --local-port $LocalPort --remote-port $RemotePort"
if ($McpConfig) { $CommonArgs += " --mcp-config `"$McpConfig`"" }

$Tasks = @(
    @{ Name = "Link-RdpAgent"; Arg = "rdp-agent $CommonArgs" },
    @{ Name = "Link-RdpP2P";   Arg = "rdp-p2p $CommonArgs" }
)
if ($SshHost) {
    $TunnelArgs = "rdp-tunnel $CommonArgs --ssh-host `"$SshHost`""
    if ($SshKey) { $TunnelArgs += " --ssh-key `"$SshKey`"" }
    $Tasks += @{ Name = "Link-RdpTunnel"; Arg = $TunnelArgs }
}

foreach ($t in $Tasks) {
    $Action = New-ScheduledTaskAction -Execute $PythonwExe -Argument "`"$GuardianPath`" $($t.Arg)"
    Register-ScheduledTask -TaskName $t.Name -Action $Action -Trigger $Trigger -Principal $Principal -Settings $Settings -Force | Out-Null
    Start-ScheduledTask -TaskName $t.Name
    Write-Output "已注册并启动计划任务：$($t.Name)"
}
