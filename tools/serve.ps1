# 一键本地预览：静态站 8787 + `/api/*` 反代 8791。
#
#   powershell -ExecutionPolicy Bypass -File tools/serve.ps1
#   powershell -ExecutionPolicy Bypass -File tools/serve.ps1 -Proxy http://127.0.0.1:13002
#
# 行为：
#   · 8791 上已经有服务在听 → 起静态站，把 /api/* 反代给它（真实后端联调）；
#   · 8791 空着 → 直接起 tools/mock-api.mjs（内存文件树，已带示例数据）；
#   · -Proxy 显式指定上游时以它为准，shim 自己换一个空闲端口。

param(
  [int]$Port = 8787,
  [int]$ApiPort = 8791,
  [string]$Proxy = "",
  [string]$HostName = "127.0.0.1"
)

$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch { }

$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

if (-not (Get-Command node -ErrorAction SilentlyContinue)) {
  Write-Host "需要 Node.js（>= 18）。装上后再跑这条命令。" -ForegroundColor Red
  exit 1
}
if (-not (Test-Path "tools\mock-api.mjs")) {
  Write-Host "找不到 tools\mock-api.mjs，请在仓库根执行。" -ForegroundColor Red
  exit 1
}

function Test-PortOpen {
  param([int]$Port)
  $client = New-Object System.Net.Sockets.TcpClient
  try {
    $async = $client.BeginConnect("127.0.0.1", $Port, $null, $null)
    if (-not $async.AsyncWaitHandle.WaitOne(300)) { return $false }
    $client.EndConnect($async)
    return $true
  } catch {
    return $false
  } finally {
    $client.Close()
  }
}

$backendUp = Test-PortOpen -Port $ApiPort

if ($Proxy) {
  Write-Host "用指定上游：$Proxy" -ForegroundColor Cyan
  $shimPort = $ApiPort + 1000
  while (Test-PortOpen -Port $shimPort) { $shimPort += 1 }
  node tools/mock-api.mjs --port $shimPort --web $Port --proxy $Proxy
} elseif ($backendUp) {
  Write-Host "检测到 127.0.0.1:$ApiPort 已有后端，静态站反代到它。" -ForegroundColor Cyan
  $shimPort = $ApiPort + 1000
  while (Test-PortOpen -Port $shimPort) { $shimPort += 1 }
  node tools/mock-api.mjs --port $shimPort --web $Port --proxy "http://127.0.0.1:$ApiPort"
} else {
  Write-Host "8791 上没有后端，使用 mock（内存文件树，已内置示例数据）。" -ForegroundColor Cyan
  Write-Host "mock 密码：xdrive" -ForegroundColor DarkGray
  node tools/mock-api.mjs --port $ApiPort --web $Port
}
