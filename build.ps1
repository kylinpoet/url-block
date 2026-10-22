# 一键编译脚本：生成服务端与客户端可执行文件
# 用法：在项目根目录执行  .\build.ps1
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot

Write-Host "=== 编译 url-block ===" -ForegroundColor Cyan

# 服务端：保留控制台窗口便于教师查看日志
Write-Host "[1/2] 编译服务端 urlblock-server.exe ..."
go build -trimpath -ldflags "-s -w" -o urlblock-server.exe ./cmd/server
if ($LASTEXITCODE -ne 0) { Write-Error "服务端编译失败"; exit 1 }

# 客户端：-H windowsgui 隐藏控制台窗口，静默常驻
Write-Host "[2/2] 编译客户端 urlblock-client.exe ..."
go build -trimpath -ldflags "-s -w -H windowsgui" -o urlblock-client.exe ./cmd/client
if ($LASTEXITCODE -ne 0) { Write-Error "客户端编译失败"; exit 1 }

Write-Host "=== 完成 ===" -ForegroundColor Green
Get-Item urlblock-server.exe, urlblock-client.exe | Format-Table Name, Length, LastWriteTime
Write-Host ""
Write-Host "部署提示："
Write-Host "  教师机: urlblock-server.exe + rules.json（自动生成）"
Write-Host "  学生机: urlblock-client.exe（无需任何参数，默认连接 http://10.230.39.247:8777）"
