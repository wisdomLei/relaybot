# Build relaybot into dist\ for local development.
# The canonical development entry is scripts/Makefile; keep the go build flags
# below in sync with it. Plugin sources live in the sibling plugins repository
# and are installed as packages from the panel, not built here.
# ASCII-only output so Windows PowerShell 5.1 parses this file without a BOM.
[CmdletBinding()]
param(
    [string]$OutputDirectory = "dist"
)

$ErrorActionPreference = "Stop"
# 本脚本位于 scripts\，项目根目录是它的上一级。
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location -LiteralPath $root

$out = Join-Path $root $OutputDirectory
$destination = Join-Path $out "relaybot.exe"

New-Item -ItemType Directory -Force -Path $out | Out-Null

$env:CGO_ENABLED = "0"
Write-Host "go build ./cmd/relaybot -> $destination"
& go build -trimpath -buildvcs=false -ldflags "-s -w" -o $destination ./cmd/relaybot
if ($LASTEXITCODE -ne 0) {
    throw "go build failed (exit $LASTEXITCODE)"
}

# go build leaves an "exe~" backup when Windows keeps the previous executable
# open. Never keep those stale copies.
Get-ChildItem -LiteralPath $out -Recurse -File -Filter "*~" |
    Remove-Item -Force -ErrorAction SilentlyContinue

Write-Host ""
Write-Host "Build complete: $destination"
