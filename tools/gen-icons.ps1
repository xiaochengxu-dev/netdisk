# 从 icons/favicon.svg 的同一套几何生成 PNG 图标（GDI+，零依赖）。
#
# 几何口径（32 网格，与 favicon.svg 一致）：
#   圆角底板 r=7，生态品牌色 #FF7A45（与 XNote / XPlayer / XUI / XShell 一致）；匣盖 / 匣身描边 2.6；
#   锁扣实心。图形用深墨 #14161A —— 白色在品牌橙上只有 2.0:1，比墨色（6.4:1）弱一档；
#   笔画 2.6 ≈ 音匣的等效笔画（1.9/24 = 2.53），2.2 在 56px 下比邻居轻。
#   maskable 版本把图形缩到 60% 居中、底板铺满全幅（避免被系统裁掉）。
#
# 用法：
#   powershell -ExecutionPolicy Bypass -File tools/gen-icons.ps1
#   powershell -ExecutionPolicy Bypass -File tools/gen-icons.ps1 -OutDir D:\tmp\icons

param(
  [string]$OutDir = "",
  [int[]]$Sizes = @(192, 512)
)

$ErrorActionPreference = "Stop"
Add-Type -AssemblyName System.Drawing

$repoRoot = Split-Path -Parent $PSScriptRoot
if (-not $OutDir) { $OutDir = Join-Path $repoRoot "web\icons" }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir -Force | Out-Null }

$cTop = [System.Drawing.ColorTranslator]::FromHtml("#FF7A45")
$cBottom = [System.Drawing.ColorTranslator]::FromHtml("#FF7A45")
$ink = [System.Drawing.ColorTranslator]::FromHtml("#14161A")

function New-RoundedPath {
  param([single]$X, [single]$Y, [single]$W, [single]$H, [single]$R)
  $path = [System.Drawing.Drawing2D.GraphicsPath]::new()
  if ($R -le 0.01) {
    $path.AddRectangle([System.Drawing.RectangleF]::new($X, $Y, $W, $H))
    return $path
  }
  $d = $R * 2
  $path.AddArc($X, $Y, $d, $d, 180, 90)
  $path.AddArc($X + $W - $d, $Y, $d, $d, 270, 90)
  $path.AddArc($X + $W - $d, $Y + $H - $d, $d, $d, 0, 90)
  $path.AddArc($X, $Y + $H - $d, $d, $d, 90, 90)
  $path.CloseFigure()
  return $path
}

function New-IconBitmap {
  param([int]$Size, [bool]$Maskable)

  $bmp = [System.Drawing.Bitmap]::new($Size, $Size, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
  $g = [System.Drawing.Graphics]::FromImage($bmp)
  $g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
  $g.PixelOffsetMode = [System.Drawing.Drawing2D.PixelOffsetMode]::HighQuality
  $g.Clear([System.Drawing.Color]::Transparent)

  # 缩放：maskable 用 60% 安全区（图形居中，底板铺满）
  $S = if ($Maskable) { ($Size / 32.0) * 0.60 } else { $Size / 32.0 }
  $O = if ($Maskable) { ($Size - 32 * $S) / 2.0 } else { 0.0 }

  # 底板：maskable 铺满整幅，普通图标是圆角矩形
  $bgRadius = if ($Maskable) { 0.0 } else { 7.0 * $S }
  $bgInsets = if ($Maskable) { 0.0 } else { $O }
  $bgSize = [single]($Size - 2 * $bgInsets)
  $bgPath = New-RoundedPath -X $bgInsets -Y $bgInsets -W $bgSize -H $bgSize -R ([single]$bgRadius)
  $rect = [System.Drawing.RectangleF]::new($bgInsets, $bgInsets, $bgSize, $bgSize)
  $brush = [System.Drawing.Drawing2D.LinearGradientBrush]::new(
    $rect, $cTop, $cBottom, [System.Drawing.Drawing2D.LinearGradientMode]::Vertical)
  $g.FillPath($brush, $bgPath)
  $brush.Dispose()
  $bgPath.Dispose()

  $stroke = [single](2.6 * $S)
  $pen = [System.Drawing.Pen]::new($ink, $stroke)
  $pen.LineJoin = [System.Drawing.Drawing2D.LineJoin]::Round
  $pen.StartCap = [System.Drawing.Drawing2D.LineCap]::Round
  $pen.EndCap = [System.Drawing.Drawing2D.LineCap]::Round

  # 匣盖（圆角描边矩形）。整组图形相对原稿上移 2.0：原稿外接框中心在 y=18.0，
  # 比画布中心低 2 个单位（一排图标里明显往下掉）。口径见 .github/docs/icon-spec.md
  $lid = New-RoundedPath -X ([single]($O + 6.0 * $S)) -Y ([single]($O + 7.5 * $S)) `
    -W ([single](20 * $S)) -H ([single](5.6 * $S)) -R ([single](1.8 * $S))
  $g.DrawPath($pen, $lid)
  $lid.Dispose()

  # 匣身（三边描边：左右 + 圆角底）
  $bodyTop = [single]($O + 13.2 * $S)
  $bodyBottom = [single]($O + 24.6 * $S)
  $bodyLeft = [single]($O + 7.7 * $S)
  $bodyRight = [single]($O + 24.3 * $S)
  $corner = [single](2.0 * $S)
  $body = [System.Drawing.Drawing2D.GraphicsPath]::new()
  $body.AddLine($bodyLeft, $bodyTop, $bodyLeft, $bodyBottom - $corner)
  $body.AddArc($bodyLeft, $bodyBottom - 2 * $corner, 2 * $corner, 2 * $corner, 180, -90)
  $body.AddLine($bodyLeft + $corner, $bodyBottom, $bodyRight - $corner, $bodyBottom)
  $body.AddArc($bodyRight - 2 * $corner, $bodyBottom - 2 * $corner, 2 * $corner, 2 * $corner, 90, -90)
  $body.AddLine($bodyRight, $bodyBottom - $corner, $bodyRight, $bodyTop)
  $g.DrawPath($pen, $body)
  $body.Dispose()
  $pen.Dispose()

  # 锁扣
  $lockPath = New-RoundedPath -X ([single]($O + 13.2 * $S)) -Y ([single]($O + 16.2 * $S)) `
    -W ([single](5.6 * $S)) -H ([single](4.2 * $S)) -R ([single](1.0 * $S))
  $lockBrush = [System.Drawing.SolidBrush]::new($ink)
  $g.FillPath($lockBrush, $lockPath)
  $lockBrush.Dispose()
  $lockPath.Dispose()
  $g.Dispose()
  return $bmp
}

$targets = @()
foreach ($s in $Sizes) { $targets += @{ Name = "icon-$s.png"; Size = $s; Maskable = $false } }
$targets += @{ Name = "icon-maskable-512.png"; Size = 512; Maskable = $true }

foreach ($t in $targets) {
  $bmp = New-IconBitmap -Size $t.Size -Maskable $t.Maskable
  $path = Join-Path $OutDir $t.Name
  $bmp.Save($path, [System.Drawing.Imaging.ImageFormat]::Png)
  $bmp.Dispose()
  $len = (Get-Item $path).Length
  Write-Host ("生成 {0}  {1}x{2}  {3:N0} 字节" -f $t.Name, $t.Size, $t.Size, $len)
}

Write-Host "图标已从 favicon.svg 的几何生成到 $OutDir"
