<#
.SYNOPSIS
  云匣 XDrive 手工兜底发布（正常发布 = git push，走 webhook 流水线）。

.DESCRIPTION
  本机交叉编译 linux/amd64 → 注入 build-id → scp 二进制/静态站/vhost → 远端原子替换
  → systemctl restart → 公网自校验。幂等，可反复跑。

.EXAMPLE
  pwsh tools/deploy.ps1              # 全流程
  pwsh tools/deploy.ps1 -SkipBuild   # 只发静态站（后端没改）
  pwsh tools/deploy.ps1 -DryRun      # 只在本地产出注入后的产物，不发布
#>
[CmdletBinding()]
param(
    [switch]$SkipBuild,
    [switch]$SkipStatic,
    [switch]$DryRun,
    [string]$Remote = "mf01-frp",
    [string]$SiteHost = "netdisk.xiaochengxu.dev",
    [int]$Port = 13002
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$stamp = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
$sha = (git -C $root rev-parse --short HEAD 2>$null)
if (-not $sha) { $sha = "local" }
$buildId = "$stamp-$sha"

function Step($msg) { Write-Host "== $msg" -ForegroundColor Cyan }
function Die($msg) { Write-Host "ERROR: $msg" -ForegroundColor Red; exit 1 }

$build = Join-Path $root "build"
New-Item -ItemType Directory -Force -Path $build | Out-Null

# ---------- 1. 门禁 ----------
Step "1/7 门禁"
Push-Location $root
try {
    node tools/check-web.js
    if ($LASTEXITCODE -ne 0) { Die "前端门禁未通过" }
} finally { Pop-Location }

Push-Location (Join-Path $root "server")
try {
    go vet ./...
    if ($LASTEXITCODE -ne 0) { Die "go vet 未通过" }
    go test ./...
    if ($LASTEXITCODE -ne 0) { Die "go test 未通过" }
} finally { Pop-Location }

# ---------- 2. 交叉编译 ----------
$binPath = Join-Path $build "xdrive-linux-amd64"
if (-not $SkipBuild) {
    Step "2/7 交叉编译 linux/amd64（build-id=$buildId）"
    $ld = "-s -w -X xdrive/internal/build.Version=0.1.0 -X xdrive/internal/build.BuildID=$buildId -X xdrive/internal/build.Commit=$sha"
    $env:CGO_ENABLED = "0"; $env:GOOS = "linux"; $env:GOARCH = "amd64"
    Push-Location (Join-Path $root "server")
    try {
        go build -trimpath -ldflags $ld -o $binPath ./cmd/xdrive
        if ($LASTEXITCODE -ne 0) { Die "交叉编译失败" }
    } finally {
        Pop-Location
        Remove-Item Env:CGO_ENABLED,Env:GOOS,Env:GOARCH -ErrorAction SilentlyContinue
    }
    if (-not (Test-Path $binPath)) { Die "没有产物：$binPath" }
    Write-Host ("   二进制 {0:N1} MB" -f ((Get-Item $binPath).Length / 1MB))
}

# ---------- 3. 注入 build-id（与 webhook 流水线同一口径）----------
Step "3/7 注入 build-id 到 web/"
$web = Join-Path $root "web"
$buildJson = @{
    buildId     = $buildId
    commit      = $sha
    commitShort = $sha
    builtAt     = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
    repo        = "xiaochengxu-dev/netdisk"
} | ConvertTo-Json
[IO.File]::WriteAllText((Join-Path $web "build.json"), $buildJson + "`n", (New-Object Text.UTF8Encoding($false)))

$sw = Join-Path $web "sw.js"
$swText = [IO.File]::ReadAllText($sw)
$swText = [regex]::Replace($swText, '(?m)^const VERSION = "[^"]*";', "const VERSION = `"$buildId`";")
[IO.File]::WriteAllText($sw, $swText, (New-Object Text.UTF8Encoding($false)))
if ($swText -notmatch [regex]::Escape("const VERSION = `"$buildId`";")) { Die "sw.js 注入失败" }

$htmlCount = 0
Get-ChildItem $web -Filter *.html -File | ForEach-Object {
    $t = [IO.File]::ReadAllText($_.FullName)
    $t = [regex]::Replace($t, 'name="build-id" content="[^"]*"', "name=`"build-id`" content=`"$buildId`"")
    [IO.File]::WriteAllText($_.FullName, $t, (New-Object Text.UTF8Encoding($false)))
    if ($t -match [regex]::Escape("name=`"build-id`" content=`"$buildId`"")) { $htmlCount++ }
}
if ($htmlCount -eq 0) { Die "没有任何页面注入 build-id" }
Write-Host "   build-id=$buildId（$htmlCount 个页面 + sw.js + build.json）"

# 预压缩文本资源（nginx gzip_static 直接吐 .gz，线上零 CPU）；必须在 build-id 注入之后跑
node (Join-Path $root "tools/precompress-web.js")
if ($LASTEXITCODE -ne 0) { Die "预压缩静态资源失败（tools/precompress-web.js）" }

if ($DryRun) {
    Step "dry-run 结束：产物在 $binPath 与 $web"
    exit 0
}

# ---------- 4. 上传 ----------
Step "4/7 上传到 $Remote"
$remoteTmp = "/tmp/xdrive-deploy-$stamp"
ssh $Remote "mkdir -p $remoteTmp"
if ($LASTEXITCODE -ne 0) { Die "无法连接 $Remote（先 ssh $Remote 确认密钥）" }

if (-not $SkipBuild) {
    scp $binPath "${Remote}:$remoteTmp/xdrive"
    if ($LASTEXITCODE -ne 0) { Die "上传二进制失败" }
}
if (-not $SkipStatic) {
    # 静态站打包（排除 build 产物；vendor 要带上）
    $tar = Join-Path $build "web.tar"
    tar -cf $tar -C $web .
    if ($LASTEXITCODE -ne 0) { Die "打包静态站失败" }
    scp $tar "${Remote}:$remoteTmp/web.tar"
    if ($LASTEXITCODE -ne 0) { Die "上传静态站失败" }
}
scp (Join-Path $root "deploy/xiaozhai/90-netdisk.conf") "${Remote}:$remoteTmp/90-netdisk.conf"
scp (Join-Path $root "deploy/xiaozhai/xdrive.service") "${Remote}:$remoteTmp/xdrive.service"

# ---------- 5. 远端安装 ----------
Step "5/7 远端安装（原子替换）"
$remoteScript = @"
set -euo pipefail
LIVE=`$HOME/zhai-demo/nginx/html/netdisk
CONF=`$HOME/zhai-demo/nginx/conf.d
STAMP=$stamp
mkdir -p `$LIVE `$HOME/xdrive
# 备份
mkdir -p `$HOME/xdrive/backups
if [ -f `$HOME/xdrive/xdrive ]; then cp -a `$HOME/xdrive/xdrive `$HOME/xdrive/backups/xdrive-`$STAMP; fi
if [ -d `$LIVE ]; then tar -czf `$HOME/xdrive/backups/web-`$STAMP.tar.gz -C `$LIVE . 2>/dev/null || true; fi
ls -1t `$HOME/xdrive/backups/xdrive-* 2>/dev/null | tail -n +11 | xargs -r rm -f
ls -1t `$HOME/xdrive/backups/web-*.tar.gz 2>/dev/null | tail -n +11 | xargs -r rm -f
# 二进制
if [ -f $remoteTmp/xdrive ]; then
  install -m 755 $remoteTmp/xdrive `$HOME/xdrive/xdrive.new
  mv -f `$HOME/xdrive/xdrive.new `$HOME/xdrive/xdrive
  echo "binary installed"
fi
# 静态站
if [ -f $remoteTmp/web.tar ]; then
  rm -rf $remoteTmp/extract && mkdir -p $remoteTmp/extract
  tar -xf $remoteTmp/web.tar -C $remoteTmp/extract
  rsync -a --delete --chmod=D755,F644 $remoteTmp/extract/ `$LIVE/
  echo "static installed: `$(find `$LIVE -type f | wc -l) files"
fi
# vhost
if [ -f $remoteTmp/90-netdisk.conf ] && ! cmp -s $remoteTmp/90-netdisk.conf `$CONF/90-netdisk.conf; then
  [ -f `$CONF/90-netdisk.conf ] && cp -a `$CONF/90-netdisk.conf `$CONF/90-netdisk.conf.bak-`$STAMP || true
  install -m 644 $remoteTmp/90-netdisk.conf `$CONF/90-netdisk.conf
  echo "vhost updated"
fi
# unit
if [ -f $remoteTmp/xdrive.service ] && ! cmp -s $remoteTmp/xdrive.service /etc/systemd/system/xdrive.service; then
  sudo install -m 644 $remoteTmp/xdrive.service /etc/systemd/system/xdrive.service
  sudo systemctl daemon-reload
  echo "unit updated"
fi
docker exec zhai-demo-router nginx -t >/dev/null 2>&1
docker exec zhai-demo-router nginx -s reload
sudo systemctl enable xdrive >/dev/null 2>&1 || true
sudo systemctl restart xdrive
for i in `$(seq 1 30); do
  if curl -fsS --max-time 3 http://127.0.0.1:$Port/api/healthz >/dev/null 2>&1; then echo "HEALTHY"; exit 0; fi
  sleep 1
done
echo "UNHEALTHY"; sudo journalctl -u xdrive -n 40 --no-pager; exit 1
"@
$remoteScript = $remoteScript -replace "`r`n", "`n"
$remoteScript | ssh $Remote "bash -s"
if ($LASTEXITCODE -ne 0) { Die "远端安装/重启失败（看上面的 journalctl）" }

# ---------- 6. 清理 ----------
Step "6/7 清理远端临时目录"
ssh $Remote "rm -rf $remoteTmp"

# ---------- 7. 公网自校验 ----------
Step "7/7 公网自校验 https://$SiteHost"
Start-Sleep -Seconds 2
$health = (curl.exe -fsS --max-time 25 "https://$SiteHost/api/healthz?nocache=$stamp") | ConvertFrom-Json
if ($health.buildId -ne $buildId) { Die "线上 buildId 不一致：期望 $buildId，实际 $($health.buildId)" }
$home200 = (curl.exe -sS -o NUL -w "%{http_code}" --max-time 25 "https://$SiteHost/")
if ($home200 -ne "200") { Die "线上首页 HTTP $home200" }
$swBody = curl.exe -fsS --max-time 25 "https://$SiteHost/sw.js?nocache=$stamp"
if ($swBody -notmatch [regex]::Escape("const VERSION = `"$buildId`";")) { Die "线上 sw.js VERSION 不是本次 build-id" }

Write-Host ""
Write-Host "发布完成：https://$SiteHost/ → build $buildId" -ForegroundColor Green
