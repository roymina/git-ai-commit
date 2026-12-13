<#
.SYNOPSIS
    编译并安装 Gix（CLI: gix.exe / git-ai-commit.exe，无黑框 GUI: gix-gui.exe），自动加入用户 PATH 并注册 Windows 右键菜单。
.DESCRIPTION
    安装完成后：
      1. 在资源管理器任意 Git 文件夹内右键（Win11 下 Shift+右键 或「显示更多选项」）点击「Gix Git 助手」直接唤出集成面板。
      2. 在终端运行：gix / gix ui / gix pull / gix push / gix resolve / gix menu / git ai-commit
.EXAMPLE
    .\scripts\install.ps1
    .\scripts\install.ps1 -Aliases @("gix", "gic")
    .\scripts\install.ps1 -NoContextMenu
    .\scripts\install.ps1 -UninstallMenu
#>
[CmdletBinding()]
param(
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "Programs\git-ai-commit"),
    [string[]]$Aliases = @("gix"),
    [switch]$NoAlias,
    [switch]$NoContextMenu,
    [switch]$UninstallMenu,
    [switch]$OverridePsGc,
    [switch]$NoPathUpdate
)

$ErrorActionPreference = "Stop"

$ProjectRoot = Split-Path -Parent $PSScriptRoot
Push-Location $ProjectRoot
try {
    $CliExePath = Join-Path $InstallDir "git-ai-commit.exe"
    $GuiExePath = Join-Path $InstallDir "gix-gui.exe"

    if ($UninstallMenu) {
        if (Test-Path $CliExePath) {
            & $CliExePath menu uninstall
        } else {
            & go run .\cmd\git-ai-commit menu uninstall
        }
        return
    }

    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw "未找到 Go 编译器，请先安装 Go 并确保其在 PATH 中。"
    }

    if (-not (Test-Path $InstallDir)) {
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    }

    Write-Host "正在编译 CLI (git-ai-commit.exe / gix.exe) ..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w" -o $CliExePath .\cmd\git-ai-commit
    if ($LASTEXITCODE -ne 0) {
        throw "编译 CLI 失败，退出码: $LASTEXITCODE"
    }
    Write-Host "已编译输出: $CliExePath" -ForegroundColor Green

    Write-Host "正在编译无黑框桌面 GUI (gix-gui.exe) ..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w -H=windowsgui" -o $GuiExePath .\cmd\gix-gui
    if ($LASTEXITCODE -ne 0) {
        throw "编译 GUI 失败，退出码: $LASTEXITCODE"
    }
    Write-Host "已编译输出: $GuiExePath" -ForegroundColor Green

    $CreatedAliases = @()
    if (-not $NoAlias -and $Aliases.Count -gt 0) {
        foreach ($name in $Aliases) {
            $cleanName = $name.Trim()
            if ([string]::IsNullOrWhiteSpace($cleanName)) { continue }
            if ($cleanName.EndsWith(".exe", [System.StringComparison]::OrdinalIgnoreCase)) {
                $cleanName = $cleanName.Substring(0, $cleanName.Length - 4)
            }
            $AliasPath = Join-Path $InstallDir "$cleanName.exe"
            Copy-Item -Path $CliExePath -Destination $AliasPath -Force
            $CreatedAliases += $cleanName
            Write-Host "已创建短命令缩写: $cleanName ($AliasPath)" -ForegroundColor Green
        }
    }

    if (-not $NoPathUpdate) {
        $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
        $Entries = @()
        if ($UserPath) {
            $Entries = $UserPath -split ";" | Where-Object { $_ -and $_.Trim() -ne "" }
        }
        $NormalizedTarget = $InstallDir.TrimEnd("\")
        $Exists = $false
        foreach ($entry in $Entries) {
            if ($entry.TrimEnd("\").Equals($NormalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
                $Exists = $true
                break
            }
        }
        if (-not $Exists) {
            $NewPath = if ($Entries.Count -gt 0) { ($Entries -join ";") + ";" + $InstallDir } else { $InstallDir }
            [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
            Write-Host "已将安装目录添加到用户环境变量 PATH: $InstallDir" -ForegroundColor Green
            Write-Host "提示: 请重新打开一个新的 PowerShell/终端窗口使 PATH 生效。" -ForegroundColor Yellow
        } else {
            Write-Host "用户 PATH 中已包含安装目录: $InstallDir" -ForegroundColor DarkGray
        }
    }

    if (-not $NoContextMenu) {
        Write-Host "正在注册 Windows 资源管理器单入口右键菜单「Gix Git 助手」..." -ForegroundColor Cyan
        & $CliExePath menu install --exe $GuiExePath
        if ($LASTEXITCODE -ne 0) {
            Write-Host "警告: 右键菜单注册失败，可稍后手动运行 `gix menu install` 重试。" -ForegroundColor Yellow
        }
    }

    if ($OverridePsGc) {
        $ProfileDir = Split-Path -Parent $PROFILE
        if (-not (Test-Path $ProfileDir)) {
            New-Item -ItemType Directory -Path $ProfileDir -Force | Out-Null
        }
        if (-not (Test-Path $PROFILE)) {
            New-Item -ItemType File -Path $PROFILE -Force | Out-Null
        }
        $MarkerStart = "# >>> git-ai-commit gc alias >>>"
        $MarkerEnd = "# <<< git-ai-commit gc alias <<<"
        $Block = @"
$MarkerStart
Remove-Item Alias:gc -Force -ErrorAction SilentlyContinue
Set-Alias -Name gc -Value git-ai-commit
$MarkerEnd
"@
        $ExistingContent = Get-Content -Path $PROFILE -Raw -ErrorAction SilentlyContinue
        if ($null -eq $ExistingContent) { $ExistingContent = "" }

        if ($ExistingContent.Contains($MarkerStart)) {
            Write-Host "PowerShell 配置文件中已存在 gc 别名配置: $PROFILE" -ForegroundColor DarkGray
        } else {
            $Separator = if ($ExistingContent.Length -gt 0 -and -not $ExistingContent.EndsWith("`n")) { "`r`n`r`n" } elseif ($ExistingContent.Length -gt 0) { "`r`n" } else { "" }
            Add-Content -Path $PROFILE -Value ($Separator + $Block) -Encoding UTF8
            Write-Host "已在 PowerShell 配置文件中将 gc 绑定到 git-ai-commit: $PROFILE" -ForegroundColor Green
        }
    }

    Write-Host ""
    Write-Host "安装完成！" -ForegroundColor Green
    Write-Host "  • 图形界面: 在任意 Git 文件夹内右键（Win11 按 Shift+右键 或「显示更多选项」）点击「Gix Git 助手」" -ForegroundColor White
    Write-Host "  • 终端命令: gix / gix ui / gix pull / gix push / gix resolve / gix config init" -ForegroundColor White
}
finally {
    Pop-Location
}
