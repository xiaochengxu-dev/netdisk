<#
.SYNOPSIS
  Build the local cache accelerator (xdrive-locald) into build/ for Windows and Linux.

.DESCRIPTION
  Cross-compiles server/cmd/xdrive-locald with CGO_ENABLED=0 (pure stdlib, no deps).
  The Windows binary is the one XShell hosts via svc.*; the Linux one is for
  inspection/other shells. Prints each output path and size.

.EXAMPLE
  powershell -File tools/build-locald.ps1
  powershell -File tools/build-locald.ps1 -Version 0.2.0
#>
[CmdletBinding()]
param(
    [string]$Version = "0.1.0"
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $root "build"
$serverDir = Join-Path $root "server"

function Step($msg) { Write-Host "== $msg" -ForegroundColor Cyan }
function Die($msg) { Write-Host "ERROR: $msg" -ForegroundColor Red; exit 1 }

if (-not (Get-Command go -ErrorAction SilentlyContinue)) { Die "go not found in PATH" }
if (-not (Test-Path (Join-Path $serverDir "go.mod"))) { Die "server/go.mod not found under $root" }

New-Item -ItemType Directory -Force -Path $buildDir | Out-Null

$ldflags = "-s -w -X xdrive/internal/build.Version=$Version"

$targets = @(
    @{ GOOS = "windows"; GOARCH = "amd64"; Out = "xdrive-locald.exe" },
    @{ GOOS = "linux";   GOARCH = "amd64"; Out = "xdrive-locald-linux-amd64" }
)

# Save and restore GOOS/GOARCH/CGO_ENABLED so the rest of the shell is unaffected.
$saved = @{}
foreach ($name in @("CGO_ENABLED", "GOOS", "GOARCH")) {
    $saved[$name] = [Environment]::GetEnvironmentVariable($name)
}

try {
    $env:CGO_ENABLED = "0"
    foreach ($t in $targets) {
        $env:GOOS = $t.GOOS
        $env:GOARCH = $t.GOARCH
        $out = Join-Path $buildDir $t.Out
        Step ("build {0}/{1} -> {2}" -f $t.GOOS, $t.GOARCH, $t.Out)
        Push-Location $serverDir
        try {
            go build -trimpath -ldflags $ldflags -o $out ./cmd/xdrive-locald
            if ($LASTEXITCODE -ne 0) { Die ("go build failed for {0}/{1}" -f $t.GOOS, $t.GOARCH) }
        } finally {
            Pop-Location
        }
        if (-not (Test-Path $out)) { Die "missing output: $out" }
    }
} finally {
    foreach ($name in @("CGO_ENABLED", "GOOS", "GOARCH")) {
        $value = $saved[$name]
        if ($null -eq $value) { Remove-Item ("Env:" + $name) -ErrorAction SilentlyContinue }
        else { Set-Item ("Env:" + $name) $value }
    }
}

Step "done"
foreach ($t in $targets) {
    $out = Join-Path $buildDir $t.Out
    $size = (Get-Item $out).Length
    Write-Host ("   {0,-32} {1,12:N0} bytes ({2:N1} MB)" -f $t.Out, $size, ($size / 1MB))
}
