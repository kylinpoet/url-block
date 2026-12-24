# 一键编译脚本：生成服务端与客户端可执行文件（带版本号，支持客户端自动升级）
# 用法：在项目根目录执行  .\build.ps1
#       也可指定版本号：.\build.ps1 -Version 2026.12.21.1
param(
    [string]$Version = ""
)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

if (-not $Version) {
    $Version = Get-Date -Format "yyyy.MM.dd.HHmm"
}

Write-Host "=== 编译 url-block（版本 $Version）===" -ForegroundColor Cyan

$ldBase = "-s -w -X url-block/internal/version.Version=$Version"

# 服务端：保留控制台窗口便于教师查看日志
Write-Host "[1/2] 编译服务端 urlblock-server.exe ..."
go build -trimpath -ldflags "$ldBase" -o urlblock-server.exe ./cmd/server
if ($LASTEXITCODE -ne 0) { Write-Error "服务端编译失败"; exit 1 }

# 客户端：-H windowsgui 隐藏控制台窗口，静默常驻
Write-Host "[2/2] 编译客户端 urlblock-client.exe ..."
$ldClient = "$ldBase -X url-block/internal/version.ClientStamp=urlblock-client-version=$Version -H windowsgui"
go build -trimpath -ldflags "$ldClient" -o urlblock-client.exe ./cmd/client
if ($LASTEXITCODE -ne 0) { Write-Error "客户端编译失败"; exit 1 }

Write-Host "=== 完成 ===" -ForegroundColor Green
Get-Item urlblock-server.exe, urlblock-client.exe | Format-Table Name, Length, LastWriteTime
Write-Host ""
Write-Host "部署提示："
Write-Host "  教师机: urlblock-server.exe + urlblock-client.exe（同目录；服务端会把它作为新客户端自动下发给学生机）"
Write-Host "  学生机: urlblock-client.exe（无需任何参数，默认连接 http://10.230.39.247:8777）"
