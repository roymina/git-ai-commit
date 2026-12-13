<#
.SYNOPSIS
    一键编译并生成 Gix 的 Windows MSI 安装包 (WiX Toolset v4)。
.DESCRIPTION
    编译 gix.exe、git-ai-commit.exe 与无黑框桌面程序 gix-gui.exe，导出专属图标 gix.ico，
    使用 WiX Toolset v4 生成带简体中文安装向导的 perUser MSI 安装包（免管理员权限，支持右键菜单与 PATH 自动安装/卸载）。
.EXAMPLE
    .\scripts\build-msi.ps1
    .\scripts\build-msi.ps1 -Version 0.2.0
#>
[CmdletBinding()]
param(
    [string]$Version = "0.2.0",
    [string]$OutDir = ""
)

$ErrorActionPreference = "Stop"

$ProjectRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $OutDir = Join-Path $ProjectRoot "dist"
}
$InstallerDir = Join-Path $ProjectRoot "installer"
$StagingDir = Join-Path $InstallerDir "staging"
$WxsPath = Join-Path $InstallerDir "Package.wxs"
$LicensePath = Join-Path $InstallerDir "License.rtf"

Push-Location $ProjectRoot
try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw "未找到 Go 编译器，请先安装 Go。"
    }
    if (-not (Get-Command wix -ErrorAction SilentlyContinue)) {
        throw "未找到 WiX Toolset v4 (wix.exe)。可通过 `dotnet tool install --global wix --version 4.0.5` 安装。"
    }

    # 确保 WixToolset.UI.wixext 扩展已安装
    $extList = (& wix extension list -g 2>$null | Out-String)
    if ($extList -notmatch "WixToolset\.UI\.wixext") {
        $wixVer = ((& wix --version) -split '\+')[0].Trim()
        Write-Host "正在安装 WiX UI 扩展 WixToolset.UI.wixext/$wixVer ..." -ForegroundColor Cyan
        & wix extension add -g "WixToolset.UI.wixext/$wixVer"
        if ($LASTEXITCODE -ne 0) {
            throw "安装 WixToolset.UI.wixext 失败"
        }
    }

    if (Test-Path $StagingDir) {
        Remove-Item -Path $StagingDir -Recurse -Force
    }
    New-Item -ItemType Directory -Path $StagingDir -Force | Out-Null
    New-Item -ItemType Directory -Path $OutDir -Force | Out-Null

    $GixExe = Join-Path $StagingDir "gix.exe"
    $GitAiCommitExe = Join-Path $StagingDir "git-ai-commit.exe"
    $GixGuiExe = Join-Path $StagingDir "gix-gui.exe"

    Write-Host "[1/4] 正在编译 CLI (gix.exe / git-ai-commit.exe) v$Version ..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w -X main.Version=$Version" -o $GixExe .\cmd\git-ai-commit
    if ($LASTEXITCODE -ne 0) { throw "编译 CLI 失败" }
    Copy-Item -Path $GixExe -Destination $GitAiCommitExe -Force

    Write-Host "[2/4] 正在编译无黑框 GUI (gix-gui.exe) v$Version ..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w -H=windowsgui -X main.Version=$Version" -o $GixGuiExe .\cmd\gix-gui
    if ($LASTEXITCODE -ne 0) { throw "编译 GUI 失败" }

    Write-Host "[3/4] 正在生成专属产品图标 (gix.ico) ..." -ForegroundColor Cyan
    & go run .\installer\gen-icon -out $StagingDir | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "生成 gix.ico 失败" }

    $MsiName = "Gix-$Version-x64.msi"
    $MsiPath = Join-Path $OutDir $MsiName

    Write-Host "[4/4] 正在使用 WiX v4 打包 $MsiName ..." -ForegroundColor Cyan
    & wix build `
        -arch x64 `
        -culture zh-CN `
        -ext WixToolset.UI.wixext `
        -d "ProductVersion=$Version" `
        -d "StagingDir=$StagingDir" `
        -d "LicenseRtf=$LicensePath" `
        -o $MsiPath `
        $WxsPath
    if ($LASTEXITCODE -ne 0) {
        throw "wix build 失败，退出码: $LASTEXITCODE"
    }

    $Item = Get-Item $MsiPath
    $Hash = (Get-FileHash -Path $MsiPath -Algorithm SHA256).Hash
    Write-Host ""
    Write-Host "✔ MSI 安装包构建成功！" -ForegroundColor Green
    Write-Host ("  输出路径: {0}" -f $Item.FullName) -ForegroundColor White
    Write-Host ("  文件大小: {0:N2} MB ({1} 字节)" -f ($Item.Length / 1MB), $Item.Length) -ForegroundColor White
    Write-Host ("  SHA256  : {0}" -f $Hash) -ForegroundColor DarkGray
}
finally {
    Pop-Location
}
