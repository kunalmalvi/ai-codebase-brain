# Cross-platform release builds for AI Codebase Brain.
# Usage: .\build.ps1 [-Version 1.2.0]

param(
    [string]$Version = "",
    [string]$OutputDir = "dist"
)

$ErrorActionPreference = "Stop"
$Binary = "ai-codebase-brain"

if (-not $Version) {
    $Version = (git describe --tags --always --dirty 2>$null)
    if (-not $Version) { $Version = "dev" }
}

Write-Host "Building $Binary $Version" -ForegroundColor Cyan
if (!(Test-Path $OutputDir)) {
    New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
}

$platforms = @(
    @{GOOS = "windows"; GOARCH = "amd64"; Ext = ".exe"},
    @{GOOS = "windows"; GOARCH = "arm64"; Ext = ".exe"},
    @{GOOS = "darwin";  GOARCH = "amd64"; Ext = ""},
    @{GOOS = "darwin";  GOARCH = "arm64"; Ext = ""},
    @{GOOS = "linux";   GOARCH = "amd64"; Ext = ""},
    @{GOOS = "linux";   GOARCH = "arm64"; Ext = ""}
)

$env:CGO_ENABLED = "0"
foreach ($plat in $platforms) {
    $output = "$OutputDir/$Binary-$Version-$($plat.GOOS)-$($plat.GOARCH)$($plat.Ext)"
    Write-Host "  $($plat.GOOS)/$($plat.GOARCH) -> $output" -ForegroundColor Yellow
    $env:GOOS = $plat.GOOS
    $env:GOARCH = $plat.GOARCH
    & go build -ldflags="-s -w -X main.version=$Version" -o $output ./cmd/ai-codebase-brain
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Build failed for $($plat.GOOS)/$($plat.GOARCH)" -ForegroundColor Red
        exit 1
    }
}
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED

Write-Host ""
Write-Host "Done. Output in ${OutputDir}:" -ForegroundColor Green
Get-ChildItem $OutputDir | ForEach-Object { Write-Host "  $($_.Name)" }
