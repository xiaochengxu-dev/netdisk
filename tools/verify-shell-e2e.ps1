# 真壳验收辅助（只读）：检查「启用插件」是否真的落地并跑起来。
#
# 用法（PowerShell 5.1）：
#   powershell -NoProfile -ExecutionPolicy Bypass -File tools\verify-shell-e2e.ps1
#   ... -DataRoot "C:\Users\you\XShellData" -Origin "https://netdisk.xiaochengxu.dev"
#
# 退出码：0 = 全部通过；2 = 还在等用户操作（更新应用 / 启用服务）；1 = 有失败项。
# 它不改任何东西，只读 shell.db / 文件系统 / 回环端口。

param(
  [string]$DataRoot = (Join-Path $env:USERPROFILE 'XShellData'),
  [string]$Origin = 'https://netdisk.xiaochengxu.dev',
  [string]$ServiceId = 'xdrive'
)

$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:waiting = 0

function Ok([string]$m) { Write-Host "PASS  $m" -ForegroundColor Green }
function Wait([string]$m) { Write-Host "WAIT  $m" -ForegroundColor Yellow; $script:waiting++ }
function Fail([string]$m) { Write-Host "FAIL  $m" -ForegroundColor Red; $script:failed++ }
function Info([string]$m) { Write-Host "      $m" -ForegroundColor DarkGray }

$dbPath = Join-Path $DataRoot 'shell.db'
if (-not (Test-Path $dbPath)) { Fail "找不到 shell.db：$dbPath"; exit 1 }
if (-not (Get-Command python -ErrorAction SilentlyContinue)) { Fail '需要 python 读取 shell.db（只读）'; exit 1 }

# ---- 1. 从 shell.db 读出应用记录 + 服务审批 ----
$py = Join-Path $env:TEMP ("verify-shell-e2e-" + [guid]::NewGuid().ToString('N') + '.py')
@'
import json, sqlite3, sys
db = sqlite3.connect('file:' + sys.argv[1] + '?mode=ro', uri=True)
origin = sys.argv[2]
row = db.execute(
    'select app_id, manifest_snapshot, declared_perms, name from apps where origin = ?',
    (origin,),
).fetchone()
out = {'found': False, 'apps': []}
if row:
    app_id, snap, perms, name = row
    svc = []
    try:
        svc = ((json.loads(snap).get('x_shell') or {}).get('svc')) or []
    except Exception:
        pass
    approvals = []
    for r in db.execute(
        'select app_id, service_id, spec_hash, approved_at from svc_approvals'
    ):
        approvals.append({'app_id': r[0], 'service_id': r[1], 'spec_hash': r[2], 'approved_at': r[3]})
    out = {
        'found': True,
        'app_id': app_id,
        'name': name,
        'manifest_bytes': len(snap or ''),
        'svc': svc,
        'perms': json.loads(perms or '[]'),
        'approvals': approvals,
    }
print(json.dumps(out, ensure_ascii=False))
'@ | Set-Content -Path $py -Encoding UTF8
$raw = & python $py $dbPath $Origin
Remove-Item $py -Force -ErrorAction SilentlyContinue
$state = $raw | ConvertFrom-Json

if (-not $state.found) { Fail "壳里没有 $Origin 这个应用（先安装/更新应用）"; exit 1 }
Info "app_id=$($state.app_id) manifest=$($state.manifest_bytes) B"

# ---- 2. manifest 已更新到带 svc 的版本？ ----
$decl = $null
foreach ($d in @($state.svc)) { if ($d.id -eq $ServiceId) { $decl = $d } }
if ($null -eq $decl) {
  Wait 'manifest 还是旧版（没有 x_shell.svc）→ 面板里点「检查更新」并批准 svc.local'
} else {
  Ok "manifest 已声明服务 $ServiceId（args=$($decl.args -join ' ')）"
  if (($state.perms -contains 'svc.local') -eq $false) {
    Fail 'manifest 已带 svc，但权限列表没有 svc.local（发布产物不对）'
  } else {
    Ok '权限包含 svc.local'
  }
  if ($decl.artifact.sha256 -notmatch '^[0-9a-f]{64}$') {
    Fail "manifest 的 artifact.sha256 非法：$($decl.artifact.sha256)"
  }
}

# ---- 3. 安装审批 + exe 落位 + 哈希 ----
$approval = $null
foreach ($a in @($state.approvals)) {
  if ($a.app_id -eq $state.app_id -and $a.service_id -eq $ServiceId) { $approval = $a }
}
if ($null -eq $approval) {
  Wait '还没有 svc 安装审批（页面里点「启用插件」并在壳的确认框确认）'
} else {
  Ok "svc_approvals 已记录（$($approval.spec_hash.Substring(0, [Math]::Min(8, $approval.spec_hash.Length)))…）"
}

$exe = Join-Path $DataRoot ("apps\{0}\svc\{1}\{1}.exe" -f $state.app_id, $ServiceId)
if (-not (Test-Path $exe)) {
  Wait "插件 exe 还没落位：$exe"
} else {
  $size = (Get-Item $exe).Length
  $sha = (Get-FileHash $exe -Algorithm SHA256).Hash.ToLower()
  if ($null -ne $decl -and $sha -eq $decl.artifact.sha256) {
    Ok "插件 exe 已落位且哈希与 manifest 一致（$size B）"
  } else {
    Fail "插件 exe 哈希与 manifest 不一致：$sha"
  }
}

# ---- 4. 进程 + 端口 + healthz ----
$procs = @(Get-Process xdrive -ErrorAction SilentlyContinue | Where-Object {
  $_.Path -and $_.Path.StartsWith($DataRoot, [StringComparison]::OrdinalIgnoreCase)
})
if (-not $procs) {
  Wait '插件没有在跑（先打开应用，或点页面的「启用插件」）'
} else {
  Ok "服务进程在跑（pid=$($procs[0].Id)）"
  $ports = @()
  foreach ($p in $procs) {
    $ports += @(Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue | Where-Object { $_.OwningProcess -eq $p.Id })
  }
  if (-not $ports) {
    Fail '进程在跑但没监听回环端口'
  } else {
    $port = $ports[0].LocalPort
    Ok "监听 127.0.0.1:$port"
    try {
      $h = Invoke-RestMethod -Uri ("http://127.0.0.1:{0}/api/healthz" -f $port) -TimeoutSec 5
      Ok "healthz ok=$($h.ok) version=$($h.version) setupRequired=$($h.setupRequired)"
      $pre = Invoke-WebRequest -Uri ("http://127.0.0.1:{0}/api/list?path=/" -f $port) -Method Options `
        -Headers @{ Origin = $Origin; 'Access-Control-Request-Method' = 'GET'; 'Access-Control-Request-Headers' = 'authorization' } `
        -UseBasicParsing -TimeoutSec 5
      $acao = [string]$pre.Headers['Access-Control-Allow-Origin']
      if ($acao -eq $Origin) { Ok 'CORS 预检放行应用来源' } else { Fail "CORS 预检来源不对：$acao" }
    } catch {
      Fail "healthz/CORS 失败：$($_.Exception.Message)"
    }
  }
}

# ---- 5. 数据目录 ----
$appData = Join-Path $DataRoot ("apps\{0}\data" -f $state.app_id)
$svcData = Join-Path $appData $ServiceId
if (Test-Path $svcData) {
  $files = @(Get-ChildItem $svcData -Recurse -File -ErrorAction SilentlyContinue)
  Ok "服务数据目录存在（$($files.Count) 个文件）：$svcData"
} else {
  Wait "服务数据目录还没生成：$svcData"
}

# ---- 6. 审计事件 ----
$auditDir = Join-Path $DataRoot 'audit'
$installed = 0
$started = 0
if (Test-Path $auditDir) {
  foreach ($f in @(Get-ChildItem $auditDir -Filter '*.jsonl' -ErrorAction SilentlyContinue)) {
    foreach ($line in (Get-Content $f.FullName -ErrorAction SilentlyContinue)) {
      $isThisApp = $line -match ('"app_id":"' + [regex]::Escape($state.app_id) + '"')
      if ($isThisApp -and $line -match '"event":"svc\.install"') { $installed++ }
      if ($isThisApp -and $line -match '"event":"svc\.start"') { $started++ }
    }
  }
}
if ($installed -gt 0) { Ok "本应用审计有 svc.install（$installed 次）" } else { Wait '本应用审计里还没有 svc.install' }
if ($started -gt 0) { Ok "本应用审计有 svc.start（$started 次）" } else { Wait '本应用审计里还没有 svc.start' }

# ---- 汇总 ----
Write-Host ''
if ($script:failed -gt 0) {
  Write-Host "结论：$($script:failed) 项失败，$($script:waiting) 项待发生" -ForegroundColor Red
  exit 1
}
if ($script:waiting -gt 0) {
  Write-Host "结论：还没走到最后一步（$($script:waiting) 项待发生）" -ForegroundColor Yellow
  exit 2
}
Write-Host '结论：真壳链路全部通过' -ForegroundColor Green
exit 0
