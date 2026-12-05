param(
    [string]$Version = "1.0.0",
    [string]$OutDir = ""
)

$ErrorActionPreference = "Stop"
$root = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
if (-not $OutDir) {
    $OutDir = Join-Path $root "dist-release"
}
$OutDir = [System.IO.Path]::GetFullPath($OutDir)
$stageRoot = Join-Path $OutDir "stage"

function Reset-Dir([string]$Path) {
    if (Test-Path $Path) {
        Remove-Item -LiteralPath $Path -Recurse -Force
    }
    New-Item -ItemType Directory -Path $Path | Out-Null
}

function Build-Exe([string]$Goos, [string]$Goarch, [string]$Output, [bool]$WindowsGui) {
    $oldGoos = $env:GOOS
    $oldGoarch = $env:GOARCH
    $oldCgo = $env:CGO_ENABLED
    try {
        $env:GOOS = $Goos
        $env:GOARCH = $Goarch
        $env:CGO_ENABLED = "0"
        $ldflags = "-s -w -X relaybot/internal/web.panelVersion=$Version"
        if ($WindowsGui) {
            $ldflags = "$ldflags -H windowsgui"
        }
        Push-Location $root
        try {
            & go build -trimpath -buildvcs=false -ldflags $ldflags -o $Output ./cmd/relaybot
            if ($LASTEXITCODE -ne 0) {
                throw "go build failed for $Goos/$Goarch"
            }
        } finally {
            Pop-Location
        }
    } finally {
        $env:GOOS = $oldGoos
        $env:GOARCH = $oldGoarch
        $env:CGO_ENABLED = $oldCgo
    }
}

function Write-Text([string]$Path, [string]$Text) {
    $dir = Split-Path -Parent $Path
    if ($dir -and -not (Test-Path $dir)) {
        New-Item -ItemType Directory -Path $dir -Force | Out-Null
    }
    [System.IO.File]::WriteAllText($Path, $Text, [System.Text.UTF8Encoding]::new($false))
}

function Get-Sha256([string]$Path) {
    $stream = [System.IO.File]::OpenRead($Path)
    try {
        $sha = [System.Security.Cryptography.SHA256]::Create()
        try {
            $bytes = $sha.ComputeHash($stream)
            return ([System.BitConverter]::ToString($bytes)).Replace("-", "").ToLowerInvariant()
        } finally {
            $sha.Dispose()
        }
    } finally {
        $stream.Dispose()
    }
}

Reset-Dir $stageRoot

$windowsReadme = @"
RelayBot $Version（Windows x64）

双击 RelayBot.exe 开始。首次运行会在浏览器打开初始化页面：
  1. 选择数据目录（默认是 RelayBot.exe 同目录下的 data）
  2. 选择面板端口（默认 8090；被占用时可改或自动选择）
  3. 在随后打开的页面设置管理员密码

初始化完成后，托盘图标菜单可以打开面板、数据目录、日志、设置端口、重启和退出。
适配器和插件不包含在本安装包中；请在面板安装或由管理员部署。
"@

$linuxReadme = @"
RelayBot $Version（Linux x64）

安装：
  sudo ./install.sh

安装脚本会创建 relaybot 系统用户、/opt/relaybot 和 /etc/relaybot/*.env，
安装并启用 relaybot.service 与 relaybot-runner.service。

首次初始化：
  sudo cat /opt/relaybot/data/setup-token.txt
  打开 http://127.0.0.1:8090/setup，填入令牌并设置管理员密码。
  默认优先使用 8090；若被占用，实际地址写在 /opt/relaybot/data/runtime.json。

端口/数据目录在 /etc/relaybot/host.env 中修改；修改后：
  sudo systemctl restart relaybot relaybot-runner

适配器和插件不包含在本安装包中；安装包通过面板或管理员部署。
"@

$winDir = Join-Path $stageRoot "windows-amd64"
$winApp = Join-Path $winDir "RelayBot"
New-Item -ItemType Directory -Path $winApp -Force | Out-Null
Build-Exe "windows" "amd64" (Join-Path $winApp "RelayBot.exe") $true
Write-Text (Join-Path $winApp "README.txt") $windowsReadme
$winZip = Join-Path $OutDir "RelayBot-$Version-windows-amd64.zip"
if (Test-Path $winZip) { Remove-Item -LiteralPath $winZip -Force }
Compress-Archive -Path $winApp -DestinationPath $winZip -CompressionLevel Optimal

$linuxDir = Join-Path $stageRoot "linux-amd64"
$linuxApp = Join-Path $linuxDir "relaybot"
New-Item -ItemType Directory -Path $linuxApp -Force | Out-Null
Build-Exe "linux" "amd64" (Join-Path $linuxApp "relaybot") $false
Write-Text (Join-Path $linuxApp "README.txt") $linuxReadme
Copy-Item -Path (Join-Path $PSScriptRoot "linux\install.sh") -Destination $linuxApp
Copy-Item -Path (Join-Path $PSScriptRoot "linux\relaybot.service") -Destination (Join-Path $linuxApp "relaybot.service")
Copy-Item -Path (Join-Path $PSScriptRoot "linux\relaybot-runner.service") -Destination (Join-Path $linuxApp "relaybot-runner.service")
$tarPath = Join-Path $OutDir "RelayBot-$Version-linux-amd64.tar.gz"
$gnuTar = (Get-Command tar -ErrorAction SilentlyContinue).Source
$tarOk = $false
if ($gnuTar) {
    # GNU tar can force POSIX modes on Windows and accepts an absolute -f path
    # with --force-local. bsdtar (in System32) does not have these options.
    & $gnuTar --force-local "--mode=u+rwx,go+rx" --owner=0 --group=0 -C $linuxDir -czf $tarPath "relaybot"
    $tarOk = $LASTEXITCODE -eq 0
}
if (-not $tarOk) {
    $tarExe = Join-Path $env:SystemRoot "System32\tar.exe"
    & $tarExe -C $linuxDir -czf $tarPath "relaybot"
    if ($LASTEXITCODE -ne 0) { throw "tar failed" }
}

$checksums = @()
foreach ($file in Get-ChildItem -Path $OutDir -File | Where-Object { $_.Name -like "RelayBot-$Version-*" } | Sort-Object Name) {
    $hash = Get-Sha256 $file.FullName
    $checksums += "$hash  $($file.Name)"
}
Write-Text (Join-Path $OutDir "SHA256SUMS.txt") (($checksums -join "`n") + "`n")

Write-Host "Release built in $OutDir"
Get-ChildItem -Path $OutDir -File | Where-Object { $_.Name -like "RelayBot-$Version-*" } | Select-Object Name, Length
