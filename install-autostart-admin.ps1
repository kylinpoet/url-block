# ============================================================
# 把 urlblock-client.exe 设置为「登录时以管理员身份自启」
# （Windows 计划任务，最高权限，登录自动运行、不弹 UAC）
#
# 用途：解决远程控制时 regedit / 任务管理器等「管理员权限窗口」
#       无法接收鼠标键盘的问题（Windows UIPI 隔离）。
# 用法：双击 install-autostart-admin.cmd（会自动请求管理员权限）。
#       每个学生机运行一次即可，之后版本自动升级不受影响。
#
# 额外提权应用：见下方 $extraApps 数组（当前含 极域电子教室学生端
#   StudentMain.exe），会为每个应用建计划任务 Elevate-<程序名>。
# ============================================================

$ErrorActionPreference = 'Stop'
$taskName = 'URLBlockClient'
$exe = Join-Path $PSScriptRoot 'urlblock-client.exe'
$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name

# 额外需要「登录时以管理员身份自启」的应用（绝对路径，按需增删）
# 每个应用会创建一个计划任务 Elevate-<程序名>（最高权限、登录自启、不弹 UAC）
$extraApps = @(
    'C:\Program Files (x86)\Mythware\极域多媒体教室互动管理系统软件V2.0\StudentMain.exe'
)

Write-Host "=== 配置 urlblock-client 管理员自启 ===" -ForegroundColor Cyan

if (-not (Test-Path -LiteralPath $exe)) {
    Write-Host "[错误] 未找到 $exe" -ForegroundColor Red
    Write-Host "请把本脚本和 urlblock-client.exe 放在同一目录后再运行。"
    exit 1
}

# 1) 创建计划任务（登录时以最高权限运行）
$ok = $false
try {
    $action = New-ScheduledTaskAction -Execute $exe
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
    $principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew
    Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger `
        -Principal $principal -Settings $settings -Force | Out-Null
    $ok = $true
    Write-Host "[1/4] 计划任务已创建：$taskName（登录时以管理员身份运行 $exe）"
} catch {
    Write-Host "[提示] Register-ScheduledTask 不可用（$($_.Exception.Message)），改用 schtasks ..." -ForegroundColor Yellow
    & schtasks /Create /TN $taskName /TR "`"$exe`"" /SC ONLOGON /RL HIGHEST /F | Out-Host
    if ($LASTEXITCODE -eq 0) { $ok = $true }
}
if (-not $ok) {
    Write-Host "[错误] 创建计划任务失败，请确认当前账户属于管理员组。" -ForegroundColor Red
    exit 1
}

# 2) 清理「启动」文件夹里指向客户端的旧快捷方式
#    （否则开机时快捷方式会以普通权限抢先拉起实例，与计划任务抢运行）
$startup = [Environment]::GetFolderPath('Startup')
$removed = 0
if ($startup -and (Test-Path -LiteralPath $startup)) {
    $ws = New-Object -ComObject WScript.Shell
    Get-ChildItem -LiteralPath $startup -Filter '*.lnk' -ErrorAction SilentlyContinue | ForEach-Object {
        try {
            $sc = $ws.CreateShortcut($_.FullName)
            if ($sc.TargetPath -and ([IO.Path]::GetFileName($sc.TargetPath) -ieq 'urlblock-client.exe')) {
                Remove-Item -LiteralPath $_.FullName -Force
                Write-Host "[2/4] 已移除启动快捷方式：$($_.FullName)"
                $removed++
            }
        } catch {}
    }
}
if ($removed -eq 0) {
    Write-Host "[2/4] 启动文件夹中没有发现客户端快捷方式（无需清理）"
}

# 3) 额外提权应用：每个应用创建一个「登录时以最高权限运行」的计划任务
#    同时清理指向同一 exe 的启动快捷方式 / Run 注册表自启，
#    避免开机时被普通权限实例抢先启动（那样提权就失效了）
function Get-ExeFromCommand([string]$cmd) {
    if (-not $cmd) { return '' }
    $cmd = $cmd.Trim()
    if ($cmd.StartsWith('"')) {
        $end = $cmd.IndexOf('"', 1)
        if ($end -gt 0) { return $cmd.Substring(1, $end - 1) }
        return $cmd.Trim('"')
    }
    $sp = $cmd.IndexOf(' ')
    if ($sp -gt 0) { return $cmd.Substring(0, $sp) }
    return $cmd
}
function Test-SameExe([string]$a, [string]$b) {
    if (-not $a -or -not $b) { return $false }
    try { return ([IO.Path]::GetFullPath($a) -ieq [IO.Path]::GetFullPath($b)) } catch { return $false }
}

$extraOk = @()
foreach ($app in $extraApps) {
    $appName = [IO.Path]::GetFileNameWithoutExtension($app)
    if (-not (Test-Path -LiteralPath $app)) {
        Write-Host "[3/4] 跳过 $appName：未找到 $app" -ForegroundColor Yellow
        continue
    }
    $appTask = "Elevate-$appName"
    $appDir = Split-Path -Parent $app

    # 3.1 创建计划任务（工作目录设为 exe 所在目录，部分程序依赖同目录配置/DLL）
    $taskOk = $false
    try {
        $appAction = New-ScheduledTaskAction -Execute $app -WorkingDirectory $appDir
        $appTrigger = New-ScheduledTaskTrigger -AtLogOn -User $user
        $appPrincipal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest
        $appSettings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
            -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew
        Register-ScheduledTask -TaskName $appTask -Action $appAction -Trigger $appTrigger `
            -Principal $appPrincipal -Settings $appSettings -Force | Out-Null
        $taskOk = $true
    } catch {
        Write-Host "[提示] Register-ScheduledTask 不可用（$($_.Exception.Message)），改用 schtasks ..." -ForegroundColor Yellow
        & schtasks /Create /TN $appTask /TR "`"$app`"" /SC ONLOGON /RL HIGHEST /F | Out-Host
        if ($LASTEXITCODE -eq 0) { $taskOk = $true }
    }
    if (-not $taskOk) {
        Write-Host "[3/4] 创建 $appTask 失败，已跳过 $appName" -ForegroundColor Yellow
        continue
    }
    $extraOk += $appName
    Write-Host "[3/4] 已创建计划任务：$appTask（登录时以管理员身份运行 $app）"

    # 3.2 清理「启动」文件夹里指向该 exe 的快捷方式
    if ($startup -and (Test-Path -LiteralPath $startup)) {
        $ws2 = New-Object -ComObject WScript.Shell
        Get-ChildItem -LiteralPath $startup -Filter '*.lnk' -ErrorAction SilentlyContinue | ForEach-Object {
            try {
                $sc2 = $ws2.CreateShortcut($_.FullName)
                if ($sc2.TargetPath -and (Test-SameExe $sc2.TargetPath $app)) {
                    Remove-Item -LiteralPath $_.FullName -Force
                    Write-Host "[3/4] 已移除启动快捷方式：$($_.FullName)"
                }
            } catch {}
        }
    }

    # 3.3 清理 Run 注册表里指向该 exe 的普通权限自启项（HKCU + HKLM/WOW6432Node）
    $runKeys = @(
        'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run',
        'HKLM:\Software\Microsoft\Windows\CurrentVersion\Run',
        'HKLM:\Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Run'
    )
    foreach ($rk in $runKeys) {
        if (-not (Test-Path $rk)) { continue }
        try {
            $props = Get-ItemProperty -Path $rk -ErrorAction Stop
            foreach ($p in $props.PSObject.Properties) {
                if ($p.Name -like 'PS*') { continue }
                $val = [string]$p.Value
                if (Test-SameExe (Get-ExeFromCommand $val) $app) {
                    Remove-ItemProperty -Path $rk -Name $p.Name -Force -ErrorAction SilentlyContinue
                    Write-Host "[3/4] 已移除注册表自启项：$rk -> $($p.Name)"
                }
            }
        } catch {}
    }

    # 3.4 立即生效：结束当前普通权限实例，再通过计划任务以管理员身份拉起
    Get-Process -Name $appName -ErrorAction SilentlyContinue | ForEach-Object {
        try {
            if ($_.Path -and (Test-SameExe $_.Path $app)) {
                Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
                Write-Host "[3/4] 已结束普通权限实例：$appName (PID $($_.Id))"
            }
        } catch {}
    }
    Start-Sleep -Milliseconds 500
    try { Start-ScheduledTask -TaskName $appTask } catch { & schtasks /Run /TN $appTask | Out-Null }
    Write-Host "[3/4] 已通过计划任务启动 $appName（管理员权限）"
}

# 4) 立即以管理员身份启动（新实例会自动结束旧的普通权限实例）
try { Start-ScheduledTask -TaskName $taskName } catch { & schtasks /Run /TN $taskName | Out-Null }
Write-Host "[4/4] 已通过计划任务启动客户端（管理员权限）"

Write-Host ""
Write-Host "完成：以后开机会自动以管理员身份运行 urlblock-client.exe。" -ForegroundColor Green
if ($extraOk.Count -gt 0) {
    Write-Host "同时已配置提权自启的应用：$($extraOk -join '、')" -ForegroundColor Green
}
Write-Host "若「启动」文件夹里仍有客户端快捷方式未自动清理，请手动删除。"
Write-Host ""
Write-Host "关于 UAC 弹窗："
Write-Host "  regedit 等程序启动时若弹出「用户账户控制」授权框，它位于独立的安全桌面，"
Write-Host "  任何远程控制都看不到画面也点不到。可在机房关闭 UAC 安全桌面（推荐）："
Write-Host "  组策略 → 计算机配置 → Windows 设置 → 安全设置 → 本地策略 → 安全选项 →"
Write-Host "  「用户账户控制: 提示提升时切换到安全桌面」设为「已禁用」；"
Write-Host "  或把「用户账户控制: 以管理员批准模式运行所有管理员」设为「已禁用」。"
Write-Host ""
