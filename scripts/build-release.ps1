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
    $oldWork = $env:GOWORK
    try {
        $env:GOOS = $Goos
        $env:GOARCH = $Goarch
        $env:CGO_ENABLED = "0"
        # 发行包只按 go.release.mod/go.release.sum 解析依赖：SDK 走已发布的
        # 公开 tag，不用仓库内 sdk/ 目录，也忽略上层 go.work 里联调用的版本
        # 覆盖，保证同一提交构建结果可复现，也与许可清单一致。
        $env:GOWORK = "off"
        $ldflags = "-s -w -X github.com/wisdomLei/relaybot/internal/web.panelVersion=$Version"
        if ($WindowsGui) {
            $ldflags = "$ldflags -H windowsgui"
        }
        Push-Location $root
        try {
            & go build "-modfile=go.release.mod" -trimpath -buildvcs=false -ldflags $ldflags -o $Output ./cmd/relaybot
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
        $env:GOWORK = $oldWork
    }
}

# 从 release modfile 的直接与间接依赖抓取许可文本，按模块路径和版本放入
# licenses/<module>@<version>/。不使用手工副本，构建机只要能从模块缓存或
# 代理取到依赖就能复现。
function Copy-ModuleLicenses([string]$Destination) {
    $modules = @()
    Push-Location $root
    try {
        $oldWork = $env:GOWORK
        $env:GOWORK = "off"
        try {
            & go mod download "-modfile=go.release.mod"
            if ($LASTEXITCODE -ne 0) {
                throw "go mod download failed"
            }
            $goMod = & go mod edit "-modfile=go.release.mod" -json | ConvertFrom-Json
            foreach ($require in $goMod.Require) {
                $row = & go list -m "-modfile=go.release.mod" -f '{{.Path}}|{{.Version}}|{{.Dir}}' $require.Path
                if ($LASTEXITCODE -ne 0 -or -not $row) {
                    throw "cannot resolve module $($require.Path)"
                }
                $modules += $row
            }
        } finally {
            $env:GOWORK = $oldWork
        }
    } finally {
        Pop-Location
    }

    New-Item -ItemType Directory -Path $Destination -Force | Out-Null
    $count = 0
    foreach ($row in $modules) {
        $path, $version, $dir = $row.Split('|')
        if (-not $path -or -not $dir) {
            throw "cannot resolve module for '$row'"
        }
        if (-not (Test-Path -LiteralPath $dir)) {
            throw "module directory missing for $path $version"
        }
        $files = Get-ChildItem -LiteralPath $dir -File |
            Where-Object { $_.Name -match '^(LICEN[CS]E|COPYING|NOTICE)' }
        if (-not $files) {
            throw "no license file found for $path $version"
        }
        $moduleDir = Join-Path $Destination ("$path@$version")
        New-Item -ItemType Directory -Path $moduleDir -Force | Out-Null
        foreach ($file in $files) {
            Copy-Item -LiteralPath $file.FullName -Destination (Join-Path $moduleDir $file.Name)
            $count++
        }
    }
    if ($count -eq 0) {
        throw "no third-party license files were collected"
    }
    Write-Host "Collected $count third-party license file(s) into $Destination"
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

# 前置检查：发布物必须由 go.release.mod 构建，SDK 从已推送的公开 tag 解析。
# 校验和文件 go.release.sum 由 `go mod tidy -modfile=go.release.mod` 生成，
# 不存在或解析不到 SDK 版本时直接退出，避免带着本地 sdk/ 目录或错误版本打包。
$releaseModPath = Join-Path $root "go.release.mod"
$releaseSumPath = Join-Path $root "go.release.sum"
if (-not (Test-Path -LiteralPath $releaseModPath)) {
    throw "缺少 $releaseModPath：发布构建必须使用锁定公开 SDK tag 的 release modfile。"
}
if (-not (Test-Path -LiteralPath $releaseSumPath)) {
    throw "缺少 $releaseSumPath：请先推送 SDK tag（如 sdk/v0.1.0），然后在仓库根目录执行 'go mod tidy -modfile=go.release.mod' 生成校验和文件。"
}
$oldWorkForCheck = $env:GOWORK
$env:GOWORK = "off"
try {
    Push-Location $root
    try {
        $sdkReleaseVersion = & go list -m "-modfile=go.release.mod" -f '{{.Version}}' github.com/wisdomLei/relaybot/sdk 2>$null
        if ($LASTEXITCODE -ne 0 -or -not $sdkReleaseVersion) {
            throw "无法在 go.release.mod 中解析 github.com/wisdomLei/relaybot/sdk 的版本：请先推送 SDK tag（如 sdk/v0.1.0），再执行 'go mod tidy -modfile=go.release.mod' 生成 go.release.sum。"
        }
    } finally {
        Pop-Location
    }
} finally {
    $env:GOWORK = $oldWorkForCheck
}

Reset-Dir $stageRoot

$licensesSource = Join-Path $stageRoot "licenses"
Copy-ModuleLicenses $licensesSource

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
Copy-Item -Path (Join-Path $root "LICENSE") -Destination $winApp
Copy-Item -Path (Join-Path $root "THIRD_PARTY_NOTICES.md") -Destination $winApp
Copy-Item -Path $licensesSource -Destination (Join-Path $winApp "licenses") -Recurse
$winZip = Join-Path $OutDir "RelayBot-$Version-windows-amd64.zip"
if (Test-Path $winZip) { Remove-Item -LiteralPath $winZip -Force }
Compress-Archive -Path $winApp -DestinationPath $winZip -CompressionLevel Optimal

$linuxDir = Join-Path $stageRoot "linux-amd64"
$linuxApp = Join-Path $linuxDir "relaybot"
New-Item -ItemType Directory -Path $linuxApp -Force | Out-Null
Build-Exe "linux" "amd64" (Join-Path $linuxApp "relaybot") $false
Write-Text (Join-Path $linuxApp "README.txt") $linuxReadme
Copy-Item -Path (Join-Path $root "LICENSE") -Destination $linuxApp
Copy-Item -Path (Join-Path $root "THIRD_PARTY_NOTICES.md") -Destination $linuxApp
Copy-Item -Path $licensesSource -Destination (Join-Path $linuxApp "licenses") -Recurse
Copy-Item -Path (Join-Path $PSScriptRoot "linux\install.sh") -Destination $linuxApp
Copy-Item -Path (Join-Path $PSScriptRoot "linux\relaybot.service") -Destination (Join-Path $linuxApp "relaybot.service")
Copy-Item -Path (Join-Path $PSScriptRoot "linux\relaybot-runner.service") -Destination (Join-Path $linuxApp "relaybot-runner.service")
$tarPath = Join-Path $OutDir "RelayBot-$Version-linux-amd64.tar.gz"
# 只有 GNU tar 能在 Windows 上按 POSIX 模式打包；System32 的 bsdtar 会把
# install.sh 和主程序打成不可执行。优先找 Git for Windows 自带的 GNU tar。
function Find-GnuTar {
    $candidates = @()
    $cmd = Get-Command tar -ErrorAction SilentlyContinue
    if ($cmd) { $candidates += $cmd.Source }
    if ($env:ProgramFiles) {
        $candidates += (Join-Path $env:ProgramFiles "Git\usr\bin\tar.exe")
    }
    if ($env:LOCALAPPDATA) {
        $candidates += (Join-Path $env:LOCALAPPDATA "Programs\Git\usr\bin\tar.exe")
    }
    foreach ($candidate in $candidates) {
        if (-not (Test-Path -LiteralPath $candidate)) { continue }
        $version = & $candidate --version 2>$null | Select-Object -First 1
        if ($version -match "GNU tar") { return $candidate }
    }
    return $null
}
$gnuTar = Find-GnuTar
if (-not $gnuTar) {
    throw "GNU tar not found; the Linux tarball needs it to mark install.sh and relaybot executable"
}
# GNU tar can force POSIX modes on Windows and accepts an absolute -f path
# with --force-local. bsdtar (in System32) does not have these options.
# gzip lives next to tar, so put that directory on PATH for the call.
$oldPath = $env:PATH
$env:PATH = (Split-Path -Parent $gnuTar) + ";" + $oldPath
try {
    & $gnuTar --force-local "--mode=u+rwx,go+rx" --owner=0 --group=0 -C $linuxDir -czf $tarPath "relaybot"
    if ($LASTEXITCODE -ne 0) { throw "tar failed" }
} finally {
    $env:PATH = $oldPath
}

$checksums = @()
foreach ($file in Get-ChildItem -Path $OutDir -File | Where-Object { $_.Name -like "RelayBot-$Version-*" } | Sort-Object Name) {
    $hash = Get-Sha256 $file.FullName
    $checksums += "$hash  $($file.Name)"
}
Write-Text (Join-Path $OutDir "SHA256SUMS.txt") (($checksums -join "`n") + "`n")

Write-Host "Release built in $OutDir"
Get-ChildItem -Path $OutDir -File | Where-Object { $_.Name -like "RelayBot-$Version-*" } | Select-Object Name, Length
