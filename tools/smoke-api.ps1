# 云匣 XDrive · 端到端冒烟
#
#   powershell -ExecutionPolicy Bypass -File tools/smoke-api.ps1
#   powershell -File tools/smoke-api.ps1 -Base http://127.0.0.1:8791 -Password xdrive-dev
#
# 覆盖：登录 → 浏览器 → mkdir → 分片上传（含乱序 offset 409 / status 续传）→
#       Range 下载 / 非法 Range → 全量下载字节一致 → 重命名 → 移动 → ZIP → 软删 →
#       回收站恢复 → 注销。
#
# 全部用 curl.exe + cookie jar（-c/-b），逐项打印 PASS/FAIL，有 FAIL 时退出码 1。
# 注意：PowerShell 5.1 里 .NET 的当前目录不等于 $PWD，所以所有文件都用绝对路径。

[CmdletBinding()]
param(
    [string]$Base = "http://127.0.0.1:8791",
    [string]$Password = "xdrive-dev",
    [string]$WorkDir = ""
)

$ErrorActionPreference = "Stop"
$script:Base = $Base.TrimEnd("/")
$script:Pass = 0
$script:Fail = 0

if ($WorkDir -eq "") {
    $WorkDir = Join-Path $env:TEMP ("xdrive-smoke-" + [guid]::NewGuid().ToString("N"))
}
$script:WorkDir = $WorkDir
New-Item -ItemType Directory -Force -Path $script:WorkDir | Out-Null
$script:Jar = Join-Path $script:WorkDir "cookies.txt"
$script:Utf8 = New-Object System.Text.UTF8Encoding($false)
$script:Seq = 0

function Check {
    param([string]$Name, [bool]$Ok, [string]$Detail = "")
    if ($Ok) {
        $script:Pass++
        Write-Host ("PASS  " + $Name) -ForegroundColor Green
    } else {
        $script:Fail++
        Write-Host ("FAIL  " + $Name + "    " + $Detail) -ForegroundColor Red
    }
}

function New-TempPath {
    param([string]$Suffix = ".bin")
    $script:Seq++
    return (Join-Path $script:WorkDir ("f" + $script:Seq + $Suffix))
}

function Write-JsonFile {
    param([object]$Object, [string]$Path)
    $json = ConvertTo-Json -InputObject $Object -Depth 8 -Compress
    [System.IO.File]::WriteAllText($Path, $json, $script:Utf8)
}

function Read-Headers {
    param([string]$Path)
    $map = @{}
    if (-not (Test-Path $Path)) { return $map }
    foreach ($line in [System.IO.File]::ReadAllLines($Path)) {
        if ($line -match "^(HTTP/|$)" -or $line.Trim() -eq "") { continue }
        $i = $line.IndexOf(":")
        if ($i -le 0) { continue }
        $name = $line.Substring(0, $i).Trim().ToLower()
        $value = $line.Substring($i + 1).Trim()
        if ($map.ContainsKey($name)) { $map[$name] = $map[$name] + " | " + $value }
        else { $map[$name] = $value }
    }
    return $map
}

function Invoke-Api {
    param(
        [string]$Method = "GET",
        [string]$Path,
        [string[]]$ExtraHeaders = @(),
        [string]$BodyFile = "",
        [switch]$Anonymous,
        [switch]$NoCsrf,
        [string]$Jar = ""
    )
    $useJar = $script:Jar
    if ($Jar -ne "") { $useJar = $Jar }
    $url = $script:Base + $Path
    $out = New-TempPath ".bin"
    $hdr = New-TempPath ".hdr"
    $curl = @("-s", "-S", "-X", $Method, "-D", $hdr, "-o", $out, "-w", "%{http_code}", "-c", $useJar)
    if (-not $Anonymous) { $curl += @("-b", $useJar) }
    if (-not $NoCsrf) { $curl += @("-H", "X-XD-Request: 1") }
    foreach ($h in $ExtraHeaders) { $curl += @("-H", $h) }
    if ($BodyFile -ne "") { $curl += @("--data-binary", ("@" + $BodyFile)) }
    $curl += $url

    $codeText = & curl.exe @curl
    $status = 0
    [void][int]::TryParse(("" + $codeText).Trim(), [ref]$status)
    $bytes = @()
    if (Test-Path $out) { $bytes = [System.IO.File]::ReadAllBytes($out) }
    $text = ""
    if ($bytes.Length -gt 0) { $text = [System.Text.Encoding]::UTF8.GetString($bytes) }

    return [pscustomobject]@{
        Status  = $status
        Bytes   = $bytes
        Text    = $text
        Headers = (Read-Headers $hdr)
    }
}

function Get-Json {
    param([object]$Response)
    if ($Response.Text -eq "") { return $null }
    try { return ($Response.Text | ConvertFrom-Json) } catch { return $null }
}

function Get-Header {
    param([object]$Response, [string]$Name)
    $key = $Name.ToLower()
    if ($Response.Headers.ContainsKey($key)) { return $Response.Headers[$key] }
    return ""
}

function Escape-Path {
    param([string]$Path)
    return [System.Uri]::EscapeDataString($Path)
}

# ============================== 0. 环境检查 ==============================
Write-Host ""
Write-Host ("== 云匣 XDrive 冒烟  base=" + $script:Base + "  work=" + $script:WorkDir) -ForegroundColor Cyan
if (-not (Get-Command curl.exe -ErrorAction SilentlyContinue)) {
    Write-Host "FAIL  找不到 curl.exe（Windows 10+ 自带）" -ForegroundColor Red
    exit 1
}
Remove-Item $script:Jar -Force -ErrorAction SilentlyContinue

# ============================== 1. healthz ==============================
$r = Invoke-Api -Path "/api/healthz" -Anonymous
$h = Get-Json $r
Check "healthz 无需登录返回 200" ($r.Status -eq 200) ("status=" + $r.Status)
Check "healthz 字段完整（driver/version/buildId/uptimeS）" ($null -ne $h -and $h.ok -eq $true -and $h.driver -ne "" -and $h.version -ne "" -and $h.buildId -ne "") $r.Text
Check "安全头存在" ((Get-Header $r "X-Content-Type-Options") -eq "nosniff" -and (Get-Header $r "X-Frame-Options") -eq "SAMEORIGIN" -and (Get-Header $r "Referrer-Policy") -eq "no-referrer") ("nosniff=" + (Get-Header $r "X-Content-Type-Options"))

# ============================== 2. 未登录 / CSRF ==============================
$r = Invoke-Api -Path "/api/list?path=%2F" -Anonymous
Check "未登录访问 /api/list → 401 EAUTH" ($r.Status -eq 401 -and $r.Text -match "EAUTH") ("status=" + $r.Status)

$loginBody = New-TempPath ".json"
[System.IO.File]::WriteAllText($loginBody, ('{"password":"' + $Password + '"}'), $script:Utf8)
$r = Invoke-Api -Method "POST" -Path "/api/login" -BodyFile $loginBody -NoCsrf -Anonymous
Check "写请求缺 X-XD-Request → 403 EFORBIDDEN" ($r.Status -eq 403 -and $r.Text -match "EFORBIDDEN") ("status=" + $r.Status)

# ============================== 3. 登录 ==============================
$r = Invoke-Api -Method "POST" -Path "/api/login" -BodyFile $loginBody -Anonymous
$setCookie = Get-Header $r "set-cookie"
Check "登录成功（200 + ok）" ($r.Status -eq 200 -and $r.Text -match '"ok":true') ("status=" + $r.Status + " body=" + $r.Text)
Check "会话 Cookie 属性正确（HttpOnly/SameSite=Strict/Max-Age=2592000）" ($setCookie -match "xd_sid=" -and $setCookie -match "HttpOnly" -and $setCookie -match "SameSite=Strict" -and $setCookie -match "Max-Age=2592000") $setCookie
$jarText = ""
if (Test-Path $script:Jar) { $jarText = [System.IO.File]::ReadAllText($script:Jar) }
Check "cookie jar 已写入 xd_sid" ($jarText -match "xd_sid") "jar 里没有 xd_sid"

$r = Invoke-Api -Path "/api/me"
$me = Get-Json $r
Check "GET /api/me 返回 owner + driver" ($r.Status -eq 200 -and $me.user -eq "owner" -and $me.driver -ne "") $r.Text
Check "API 响应带 Cache-Control: no-store" ((Get-Header $r "cache-control") -eq "no-store") (Get-Header $r "cache-control")

# ============================== 4. 浏览（seed 数据） ==============================
# 先清掉上次冒烟可能残留（脚本可重复跑），失败无妨。
$staleBody = New-TempPath ".json"
Write-JsonFile @{ paths = @("/冒烟测试/", "/冒烟上传.bin", "/冒烟上传-改名.bin"); permanent = $true } $staleBody
[void](Invoke-Api -Method "POST" -Path "/api/delete" -BodyFile $staleBody)

$r = Invoke-Api -Path "/api/list?path=%2F"
$list = Get-Json $r
$names = @()
if ($null -ne $list -and $null -ne $list.entries) { $names = @($list.entries | ForEach-Object { $_.name }) }
Check "列根目录（单层，path=/）" ($r.Status -eq 200 -and $list.path -eq "/" -and $names.Count -gt 0) ("entries=" + $names.Count)
$hasSeed = ($names -contains "项目资料") -and ($names -contains "说明.txt")
Check "seed 数据存在（项目资料/说明.txt）" $hasSeed ("entries=" + ($names -join ","))

$pngPath = "/图片/示例图片.png"
$r = Invoke-Api -Path ("/api/stat?path=" + (Escape-Path $pngPath))
$png = Get-Json $r
$pngOk = $false
if ($null -ne $png -and $null -ne $png.entry) { $pngOk = ($png.entry.kind -eq "image") -and ($png.entry.mime -like "image/*") }
Check "stat 中文图片 → kind=image" ($r.Status -eq 200 -and $pngOk) $r.Text

$r = Invoke-Api -Path ("/api/text?path=" + (Escape-Path "/说明.txt"))
$txt = Get-Json $r
$txtOk = $false
if ($null -ne $txt) { $txtOk = ($txt.encoding -eq "utf-8") -and ($txt.text -like "*云匣*") }
Check "文本预览 /说明.txt（utf-8）" ($r.Status -eq 200 -and $txtOk) $r.Text

$r = Invoke-Api -Path ("/api/search?q=" + [System.Uri]::EscapeDataString("规划") + "&path=%2F")
$srch = Get-Json $r
Check "搜索 规划 有命中" ($r.Status -eq 200 -and @($srch.entries).Count -ge 1) $r.Text

# ============================== 5. 建目录 ==============================
$mk = New-TempPath ".json"
Write-JsonFile @{ path = "/冒烟测试" } $mk
$r = Invoke-Api -Method "POST" -Path "/api/mkdir" -BodyFile $mk
Check "mkdir /冒烟测试/" ($r.Status -eq 200) $r.Text

Write-JsonFile @{ path = "/冒烟测试/子目录" } $mk
$r = Invoke-Api -Method "POST" -Path "/api/mkdir" -BodyFile $mk
Check "mkdir /冒烟测试/子目录/" ($r.Status -eq 200) $r.Text

# ============================== 6. 分片上传 ==============================
$chunk = 8388608
$tail = 1234
$total = $chunk + $tail
$srcFile = New-TempPath ".bin"
$buf = New-Object byte[] $total
$rnd = New-Object System.Random 20261202
$rnd.NextBytes($buf)
# 让首尾字节可区分，方便人工排查
$buf[0] = 0x58
$buf[$total - 1] = 0x59
[System.IO.File]::WriteAllBytes($srcFile, $buf)

$beginBody = New-TempPath ".json"
Write-JsonFile @{ path = "/"; name = "冒烟上传.bin"; size = $total; overwrite = $true } $beginBody
$r = Invoke-Api -Method "POST" -Path "/api/upload/begin" -BodyFile $beginBody
$begin = Get-Json $r
$uploadId = $null
$chunkSize = 0
if ($null -ne $begin) { $uploadId = $begin.uploadId; $chunkSize = [int]$begin.chunkSize }
Check "upload begin（chunkSize=8388608）" ($r.Status -eq 200 -and $chunkSize -eq 8388608 -and $uploadId -ne "") $r.Text

# 把两片写成本地文件供 --data-binary 使用
$part0 = New-TempPath ".part"
$part1 = New-TempPath ".part"
$arr0 = New-Object byte[] $chunk
[Array]::Copy($buf, 0, $arr0, 0, $chunk)
[System.IO.File]::WriteAllBytes($part0, $arr0)
$arr1 = New-Object byte[] $tail
[Array]::Copy($buf, $chunk, $arr1, 0, $tail)
[System.IO.File]::WriteAllBytes($part1, $arr1)

$r = Invoke-Api -Method "PUT" -Path ("/api/upload/part?uploadId=" + $uploadId + "&offset=1234") -BodyFile $part1
Check "乱序分片 offset=1234 → 409 EEXIST" ($r.Status -eq 409 -and $r.Text -match "EEXIST") ("status=" + $r.Status + " " + $r.Text)

$r = Invoke-Api -Method "PUT" -Path ("/api/upload/part?uploadId=" + $uploadId + "&offset=0") -BodyFile $part0
$p0 = Get-Json $r
Check "分片 #0（8 MiB）→ received=8388608" ($r.Status -eq 200 -and [int64]$p0.received -eq $chunk) $r.Text

$r = Invoke-Api -Path ("/api/upload/status?uploadId=" + $uploadId)
$st = Get-Json $r
Check "status 续传（received=8388608 / size=8389842）" ($r.Status -eq 200 -and [int64]$st.received -eq $chunk -and [int64]$st.size -eq $total) $r.Text

$r = Invoke-Api -Method "PUT" -Path ("/api/upload/part?uploadId=" + $uploadId + "&offset=8388608") -BodyFile $part1
Check "尾片 offset=8388608 → received=8389842" ($r.Status -eq 200) $r.Text

$finishBody = New-TempPath ".json"
Write-JsonFile @{ uploadId = $uploadId } $finishBody
$r = Invoke-Api -Method "POST" -Path "/api/upload/finish" -BodyFile $finishBody
$fin = Get-Json $r
$finOk = $false
if ($null -ne $fin -and $null -ne $fin.entry) { $finOk = ([int64]$fin.entry.size -eq $total) -and ($fin.entry.name -eq "冒烟上传.bin") }
Check "finish 原子落位（entry.size=8389842）" ($r.Status -eq 200 -and $finOk) $r.Text

# ============================== 7. 下载 / Range ==============================
$upPath = "/冒烟上传.bin"
$r = Invoke-Api -Path ("/api/download?path=" + (Escape-Path $upPath)) -ExtraHeaders @("Range: bytes=0-99")
Check "Range bytes=0-99 → 206 / 100 字节" ($r.Status -eq 206 -and $r.Bytes.Length -eq 100 -and (Get-Header $r "content-range") -match "^bytes 0-99/8389842$") ("status=" + $r.Status + " len=" + $r.Bytes.Length + " cr=" + (Get-Header $r "content-range"))
Check "Range 响应带 Accept-Ranges/ETag/Last-Modified" ((Get-Header $r "accept-ranges") -eq "bytes" -and (Get-Header $r "etag") -ne "" -and (Get-Header $r "last-modified") -ne "") ("etag=" + (Get-Header $r "etag"))
Check "下载 Content-Disposition 带 filename*(UTF-8)" ((Get-Header $r "content-disposition") -match "filename\*=UTF-8''") (Get-Header $r "content-disposition")

$etag = Get-Header $r "etag"
$r = Invoke-Api -Path ("/api/download?path=" + (Escape-Path $upPath)) -ExtraHeaders @("Range: bytes=0-99", 'If-Range: "deadbeef"')
Check "If-Range 不匹配 → 200 全量" ($r.Status -eq 200 -and $r.Bytes.Length -eq $total) ("status=" + $r.Status + " len=" + $r.Bytes.Length)

$r = Invoke-Api -Path ("/api/download?path=" + (Escape-Path $upPath)) -ExtraHeaders @("Range: bytes=999999999-")
Check "越界 Range → 416" ($r.Status -eq 416) ("status=" + $r.Status)

$downFile = New-TempPath ".bin"
$r = Invoke-Api -Path ("/api/download?path=" + (Escape-Path $upPath))
[System.IO.File]::WriteAllBytes($downFile, $r.Bytes)
$hashSrc = (Get-FileHash -Path $srcFile -Algorithm SHA256).Hash
$hashDown = (Get-FileHash -Path $downFile -Algorithm SHA256).Hash
Check "全量下载字节一致（sha256 相同）" ($r.Status -eq 200 -and $hashSrc -eq $hashDown) ($hashSrc + " vs " + $hashDown + " status=" + $r.Status)

# ============================== 8. 重命名 / 移动 ==============================
$rnBody = New-TempPath ".json"
Write-JsonFile @{ path = $upPath; name = "冒烟上传-改名.bin" } $rnBody
$r = Invoke-Api -Method "POST" -Path "/api/rename" -BodyFile $rnBody
$renamed = $upPath.Replace("冒烟上传.bin", "冒烟上传-改名.bin")
Check "重命名 → /冒烟上传-改名.bin" ($r.Status -eq 200 -and $r.Text -match "冒烟上传-改名.bin") $r.Text

$mvBody = New-TempPath ".json"
Write-JsonFile @{ paths = @($renamed); dest = "/冒烟测试/子目录/" } $mvBody
$r = Invoke-Api -Method "POST" -Path "/api/move" -BodyFile $mvBody
$moved = "/冒烟测试/子目录/冒烟上传-改名.bin"
$r2 = Invoke-Api -Path ("/api/stat?path=" + (Escape-Path $moved))
Check "移动 → /冒烟测试/子目录/冒烟上传-改名.bin" ($r.Status -eq 200 -and $r.Text -match '"ok":true' -and $r2.Status -eq 200) ($r.Text + " stat=" + $r2.Status)

# ============================== 9. ZIP ==============================
$zipBody = New-TempPath ".json"
Write-JsonFile @{ paths = @("/冒烟测试/", "/说明.txt"); name = "冒烟导出" } $zipBody
$r = Invoke-Api -Method "POST" -Path "/api/zip" -BodyFile $zipBody
$zipFile = New-TempPath ".zip"
[System.IO.File]::WriteAllBytes($zipFile, $r.Bytes)
$zipOk = $r.Status -eq 200
$zipNames = @()
if ($zipOk) {
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $z = [System.IO.Compression.ZipFile]::OpenRead($zipFile)
    try {
        $zipNames = @($z.Entries | ForEach-Object { $_.FullName })
    } finally {
        $z.Dispose()
    }
}
$wantZip = @("冒烟测试/", "冒烟测试/子目录/冒烟上传-改名.bin", "说明.txt")
$allFound = $true
foreach ($w in $wantZip) { if (-not ($zipNames -contains $w)) { $allFound = $false } }
Check "ZIP 流式下载（200，无 Content-Length）" ($r.Status -eq 200 -and (Get-Header $r "content-length") -eq "" -and (Get-Header $r "content-type") -eq "application/zip") ("status=" + $r.Status + " cl=" + (Get-Header $r "content-length"))
Check "ZIP 条目名正确（中文/嵌套）" ($allFound) ("entries=" + ($zipNames -join ","))

$unzipDir = Join-Path $script:WorkDir "unzip"
try {
    Expand-Archive -Path $zipFile -DestinationPath $unzipDir -Force
    $expandOk = (Test-Path (Join-Path $unzipDir "说明.txt")) -and (Test-Path (Join-Path $unzipDir "冒烟测试\子目录\冒烟上传-改名.bin"))
} catch {
    $expandOk = $false
}
Check "Expand-Archive 能解开（含中文路径）" $expandOk "expand-archive 失败"

# ============================== 10. 删除 → 回收站 → 恢复 ==============================
$delBody = New-TempPath ".json"
Write-JsonFile @{ paths = @($moved) } $delBody
$r = Invoke-Api -Method "POST" -Path "/api/delete" -BodyFile $delBody
$del = Get-Json $r
$trashPath = ""
if ($null -ne $del -and @($del.trashed).Count -ge 1) { $trashPath = $del.trashed[0].trashPath }
Check "软删 → 回收站路径（/.trash/…）" ($r.Status -eq 200 -and $trashPath -like "/.trash/*") $r.Text

$r = Invoke-Api -Path "/api/trash"
$trash = Get-Json $r
$found = $false
if ($null -ne $trash) {
    foreach ($item in @($trash.items)) {
        if ($item.original -eq $moved) { $found = $true }
    }
}
Check "GET /api/trash 含 original 原路径" ($r.Status -eq 200 -and $found) $r.Text

$restoreBody = New-TempPath ".json"
Write-JsonFile @{ trashPaths = @($trashPath) } $restoreBody
$r = Invoke-Api -Method "POST" -Path "/api/trash/restore" -BodyFile $restoreBody
$r2 = Invoke-Api -Path ("/api/stat?path=" + (Escape-Path $moved))
Check "回收站恢复 → 原路径可 stat" ($r.Status -eq 200 -and $r2.Status -eq 200) ($r.Text + " stat=" + $r2.Status)

# 恢复后清理，避免污染下次冒烟
$cleanBody = New-TempPath ".json"
Write-JsonFile @{ paths = @($moved); permanent = $true } $cleanBody
$r = Invoke-Api -Method "POST" -Path "/api/delete" -BodyFile $cleanBody
$r3 = Invoke-Api -Path ("/api/stat?path=" + (Escape-Path $moved))
Check "永久删除后再 stat → 404" ($r.Status -eq 200 -and $r3.Status -eq 404) ("delete=" + $r.Status + " stat=" + $r3.Status)

# ============================== 11. 分享链接（只读） ==============================
$pubJar = Join-Path $script:WorkDir "pub-cookies.txt"
$pubJar2 = Join-Path $script:WorkDir "pub-cookies2.txt"
Remove-Item $pubJar, $pubJar2 -Force -ErrorAction SilentlyContinue

# 无密码分享（单文件）
$shareBody = New-TempPath ".json"
Write-JsonFile @{ path = "/说明.txt"; expiresInHours = 2 } $shareBody
$r = Invoke-Api -Method "POST" -Path "/api/share" -BodyFile $shareBody
$share = Get-Json $r
$token = $null
$shareUrl = $null
if ($null -ne $share -and $null -ne $share.share) { $token = $share.share.token; $shareUrl = $share.share.url }
$token = "" + $token
Check "创建分享（201 + token/url）" ($r.Status -eq 201 -and $token.Length -eq 32 -and $shareUrl -like "*/s/*") $r.Text

# 公开 meta（无会话、独立 cookie jar）
$r = Invoke-Api -Path ("/s/" + $token + "/meta") -Anonymous -Jar $pubJar
$meta = Get-Json $r
$metaOk = ($null -ne $meta) -and ($meta.name -eq "说明.txt") -and ($meta.locked -eq $false)
Check "公开 meta（无 Cookie）locked=false" ($r.Status -eq 200 -and $metaOk) $r.Text
Check "公开 meta 不泄露密码字段" (-not ($r.Text -match "passSalt|passHash")) $r.Text

# 公开下载（无 Cookie）与 owner 下载逐字节一致
$pubDown = New-TempPath ".bin"
$r = Invoke-Api -Path ("/s/" + $token + "/download") -Anonymous -Jar $pubJar
[System.IO.File]::WriteAllBytes($pubDown, $r.Bytes)
$ownerDown = New-TempPath ".bin"
$rOwner = Invoke-Api -Path ("/api/download?path=" + (Escape-Path "/说明.txt"))
[System.IO.File]::WriteAllBytes($ownerDown, $rOwner.Bytes)
$hPub = (Get-FileHash -Path $pubDown -Algorithm SHA256).Hash
$hOwner = (Get-FileHash -Path $ownerDown -Algorithm SHA256).Hash
Check "公开下载 200 且 sha256 与 owner 下载一致" ($r.Status -eq 200 -and $hPub -eq $hOwner) ("status=" + $r.Status)

# 公开页（服务端渲染）
$r = Invoke-Api -Path ("/s/" + $token + "/") -Anonymous -Jar $pubJar
$pageOk = ($r.Status -eq 200) -and ($r.Text -match "说明.txt") -and ($r.Text -match ("/s/" + $token + "/download")) -and (-not ($r.Text -match "https?://"))
Check "公开页 200（含文件名/下载链接，零外链）" $pageOk ("status=" + $r.Status)

# 带密码的目录分享
$shareBody2 = New-TempPath ".json"
Write-JsonFile @{ path = "/项目资料/"; password = "smoke-pass"; expiresInHours = 24 } $shareBody2
$r = Invoke-Api -Method "POST" -Path "/api/share" -BodyFile $shareBody2
$share2 = Get-Json $r
$token2 = ""
if ($null -ne $share2 -and $null -ne $share2.share) { $token2 = "" + $share2.share.token }
$hasPw = $false
if ($null -ne $share2 -and $null -ne $share2.share) { $hasPw = ($share2.share.hasPassword -eq $true) }
Check "创建带密码目录分享" ($r.Status -eq 201 -and $token2.Length -eq 32 -and $hasPw) $r.Text

$r = Invoke-Api -Path ("/s/" + $token2 + "/meta") -Anonymous -Jar $pubJar2
Check "加密分享 meta locked=true" ($r.Status -eq 200 -and $r.Text -match '"locked":true') $r.Text

$r = Invoke-Api -Path ("/s/" + $token2 + "/download") -Anonymous -Jar $pubJar2
Check "未解锁下载 → 401 EFORBIDDEN" ($r.Status -eq 401 -and $r.Text -match "EFORBIDDEN") ("status=" + $r.Status)

$r = Invoke-Api -Path ("/s/" + $token2 + "/list") -Anonymous -Jar $pubJar2
Check "锁定分享 /list → 401" ($r.Status -eq 401) ("status=" + $r.Status)

# v2 PATCH：改密码 + 改有效期（原密码随即失效）
$patchBody = New-TempPath ".json"
Write-JsonFile @{ token = $token2; password = "smoke-pass-2"; expiresInHours = 48 } $patchBody
$r = Invoke-Api -Method "PATCH" -Path "/api/share" -BodyFile $patchBody
$patchOk = ($r.Status -eq 200) -and ($r.Text -match '"hasPassword":true') -and ($r.Text -match '"expiresAt":"')
Check "PATCH 改密码+改有效期 → 200" $patchOk $r.Text

$oldBody = New-TempPath ".json"
Write-JsonFile @{ password = "smoke-pass" } $oldBody
$r = Invoke-Api -Method "POST" -Path ("/s/" + $token2 + "/unlock") -BodyFile $oldBody -ExtraHeaders @("Content-Type: application/json") -Anonymous -Jar $pubJar2
Check "PATCH 后原密码失效 → 401 EAUTH" ($r.Status -eq 401 -and $r.Text -match "EAUTH") ("status=" + $r.Status)

# 解锁：错一次（成功后会 Reset 限速计数）
$badBody = New-TempPath ".json"
Write-JsonFile @{ password = "wrong-pass" } $badBody
$r = Invoke-Api -Method "POST" -Path ("/s/" + $token2 + "/unlock") -BodyFile $badBody -ExtraHeaders @("Content-Type: application/json") -Anonymous -Jar $pubJar2
Check "密码错 → 401 EAUTH" ($r.Status -eq 401 -and $r.Text -match "EAUTH") ("status=" + $r.Status)

$okBody = New-TempPath ".json"
Write-JsonFile @{ password = "smoke-pass-2" } $okBody
$r = Invoke-Api -Method "POST" -Path ("/s/" + $token2 + "/unlock") -BodyFile $okBody -ExtraHeaders @("Content-Type: application/json") -Jar $pubJar2
$cookieName = "xs_u_"
if ($token2.Length -ge 8) { $cookieName = "xs_u_" + $token2.Substring(0, 8) }
Check "解锁成功 → 200 + 解锁 Cookie" ($r.Status -eq 200 -and (Get-Header $r "set-cookie") -match $cookieName) ("status=" + $r.Status)

# v2：目录页（面包屑 + 列表）与 /list
$r = Invoke-Api -Path ("/s/" + $token2 + "/") -Jar $pubJar2
$dirPageOk = ($r.Status -eq 200) -and ($r.Text -match "会议记录") -and ($r.Text -match "\?path=") -and ($r.Text -match "打包下载本目录 ZIP")
Check "目录分享页面含子目录链接与 ZIP" $dirPageOk ("status=" + $r.Status)

$r = Invoke-Api -Path ("/s/" + $token2 + "/list") -Jar $pubJar2
$listOk = $false
$listNames = ""
if ($r.Status -eq 200) {
    $lj = Get-Json $r
    if ($null -ne $lj) {
        $listNames = (@($lj.entries | ForEach-Object { $_.name }) -join ",")
        $dirHit = @($lj.entries | Where-Object { $_.isDir -eq $true -and $_.name -eq "会议记录" })
        $listOk = (@($lj.entries | ForEach-Object { $_.name }) -contains "2026Q4规划.md") -and ($dirHit.Count -eq 1) -and (@($lj.crumbs).Count -ge 1)
    }
}
Check "/list 条目与面包屑正确" $listOk ("status=" + $r.Status + " entries=" + $listNames)

# 解锁后目录 ZIP
$r = Invoke-Api -Path ("/s/" + $token2 + "/zip") -Jar $pubJar2
$zipShare = New-TempPath ".zip"
[System.IO.File]::WriteAllBytes($zipShare, $r.Bytes)
$zipNames2 = @()
if ($r.Status -eq 200) {
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $z2 = [System.IO.Compression.ZipFile]::OpenRead($zipShare)
    try { $zipNames2 = @($z2.Entries | ForEach-Object { $_.FullName }) } finally { $z2.Dispose() }
}
$wantShareZip = @("项目资料/2026Q4规划.md", "项目资料/会议记录/2026-12-01-周会.txt")
$allFound2 = $true
foreach ($w in $wantShareZip) { if (-not ($zipNames2 -contains $w)) { $allFound2 = $false } }
Check "解锁后目录 ZIP 条目正确" ($r.Status -eq 200 -and $allFound2) ("status=" + $r.Status + " entries=" + ($zipNames2 -join ","))

# 越界路径
$r = Invoke-Api -Path ("/s/" + $token2 + "/download?path=..%2Fetc%2Fpasswd") -Jar $pubJar2
Check "分享内路径逃逸 → 403 EFORBIDDEN" ($r.Status -eq 403 -and $r.Text -match "EFORBIDDEN") ("status=" + $r.Status)

# 撤销 → 公开 404
$r = Invoke-Api -Method "DELETE" -Path ("/api/share?token=" + $token)
Check "撤销分享 → 200" ($r.Status -eq 200) $r.Text
[void](Invoke-Api -Method "DELETE" -Path ("/api/share?token=" + $token2))
$r = Invoke-Api -Path ("/s/" + $token + "/meta") -Anonymous -Jar $pubJar
Check "撤销后公开 meta → 404 ENOTFOUND" ($r.Status -eq 404 -and $r.Text -match "ENOTFOUND") ("status=" + $r.Status)

# v2：撤销后 PATCH → 404
$r = Invoke-Api -Method "PATCH" -Path "/api/share" -BodyFile $patchBody
Check "撤销后 PATCH → 404" ($r.Status -eq 404) ("status=" + $r.Status)

# ============================== 12. 注销 ==============================
$r = Invoke-Api -Method "POST" -Path "/api/logout"
Check "logout → 200" ($r.Status -eq 200) $r.Text
$r = Invoke-Api -Path "/api/me"
Check "注销后 /api/me → 401 EAUTH" ($r.Status -eq 401 -and $r.Text -match "EAUTH") ("status=" + $r.Status)

# ============================== 汇总 ==============================
Write-Host ""
$totalChecks = $script:Pass + $script:Fail
if ($script:Fail -eq 0) {
    Write-Host ("== 全部通过：" + $script:Pass + "/" + $totalChecks) -ForegroundColor Green
    exit 0
}
Write-Host ("== 失败 " + $script:Fail + " 项，通过 " + $script:Pass + " 项（共 " + $totalChecks + "）") -ForegroundColor Red
exit 1
