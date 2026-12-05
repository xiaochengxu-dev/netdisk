# 一键联调：示例数据 + 后端 8791 + 静态站 8787。
#
#   powershell -ExecutionPolicy Bypass -File tools/dev.ps1
#   powershell -ExecutionPolicy Bypass -File tools/dev.ps1 -Port 8080 -ApiPort 8791
#
# 流程：
#   1. 如果 8791 上已经跑着真实后端（/api/healthz 通）→ 直接反代，并尽力补齐示例数据；
#   2. 否则回退到 tools/mock-api.mjs（内存树里已带中文名 / 嵌套目录 / 图片 / 音频 / 大文件）；
#   3. 静态站起在 8787，打开 http://127.0.0.1:8787/ 即可（mock 密码 xdrive）。

param(
  [int]$Port = 8787,
  [int]$ApiPort = 8791,
  [string]$Password = "xdrive"
)

$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch { }

$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

if (-not (Get-Command node -ErrorAction SilentlyContinue)) {
  Write-Host "需要 Node.js（>= 18）。" -ForegroundColor Red
  exit 1
}

function Test-Backend {
  param([int]$ApiPort)
  try {
    $res = Invoke-RestMethod -Uri "http://127.0.0.1:$ApiPort/api/healthz" -TimeoutSec 2 -ErrorAction Stop
    return $res
  } catch {
    return $null
  }
}

$health = Test-Backend -ApiPort $ApiPort

if ($health) {
  Write-Host "检测到真实后端：驱动 $($health.driver)，版本 $($health.version)" -ForegroundColor Cyan
  Write-Host "提示：示例数据需要登录后由 seed 写入；mock 自带完整示例数据。" -ForegroundColor DarkGray
  node tools/mock-api.mjs --port ($ApiPort + 1000) --web $Port --proxy "http://127.0.0.1:$ApiPort"
  exit 0
}

Write-Host "后端未就绪，回退 mock（内存文件树）。" -ForegroundColor Yellow
Write-Host "  示例数据：欢迎使用云匣.md / 图片 / 文档/2026 / 音频 / 大文件" -ForegroundColor DarkGray
Write-Host "  登录密码：$Password" -ForegroundColor DarkGray
Write-Host "  打开：http://127.0.0.1:$Port/" -ForegroundColor Green
node tools/mock-api.mjs --port $ApiPort --web $Port --password $Password
