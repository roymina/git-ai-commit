<#
.SYNOPSIS
    编译并将 git-ai-commit.exe 安装到 Windows 用户目录，同时自动加入用户 PATH 并创建命令缩写。
.DESCRIPTION
    安装完成后可在任意 Git 仓库目录下直接运行：
      git-ai-commit
      git ai-commit
      gic            (默认短命令，PowerShell / CMD / Git Bash 均无冲突)
.EXAMPLE
    .\scripts\install.ps1
    .\scripts\install.ps1 -Aliases @("gic", "gac")
#>
[CmdletBinding()]
param(
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "Programs\git-ai-commit"),
    [string[]]$Aliases = @("gic"),
    [switch]$NoAlias,
    [switch]$OverridePsGc,
    [switch]$NoPathUpdate
)

$ErrorActionPreference = "Stop"

$ProjectRoot = Split-Path -Parent $PSScriptRoot
Push-Location $ProjectRoot
try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw "未找到 Go 编译器，请先安装 Go 并确保其在 PATH 中。"
    }

    if (-not (Test-Path $InstallDir)) {
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    }

    $ExePath = Join-Path $InstallDir "git-ai-commit.exe"
    Write-Host "正在编译 git-ai-commit.exe ..." -ForegroundColor Cyan
    & go build -trimpath -ldflags "-s -w" -o $ExePath .\cmd\git-ai-commit
    if ($LASTEXITCODE -ne 0) {
        throw "go build 失败，退出码: $LASTEXITCODE"
    }
    Write-Host "已编译输出: $ExePath" -ForegroundColor Green

    $CreatedAliases = @()
    if (-not $NoAlias -and $Aliases.Count -gt 0) {
        foreach ($name in $Aliases) {
            $cleanName = $name.Trim()
            if ([string]::IsNullOrWhiteSpace($cleanName)) { continue }
            if ($cleanName.EndsWith(".exe", [System.StringComparison]::OrdinalIgnoreCase)) {
                $cleanName = $cleanName.Substring(0, $cleanName.Length - 4)
            }
            $AliasPath = Join-Path $InstallDir "$cleanName.exe"
            Copy-Item -Path $ExePath -Destination $AliasPath -Force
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
            Write-Host "提示: 重新打开 PowerShell 或执行 `. `$PROFILE` 后即可直接输入 `gc` 使用。" -ForegroundColor Yellow
        }
    } elseif ($CreatedAliases -contains "gc") {
        Write-Host ""
        Write-Host "注意: PowerShell 默认内置了别名 gc -> Get-Content，会优先于 gc.exe。" -ForegroundColor Yellow
        Write-Host "  • CMD / Git Bash 中可直接输入: gc" -ForegroundColor DarkGray
        Write-Host "  • PowerShell 中推荐使用无冲突缩写: gac" -ForegroundColor DarkGray
        Write-Host "  • 若希望在 PowerShell 中也直接输入 gc，请运行: .\scripts\install.ps1 -OverridePsGc" -ForegroundColor Yellow
    }

    Write-Host ""
    Write-Host "安装完成！你可以运行以下命令开始配置:" -ForegroundColor Green
    Write-Host "  git-ai-commit config init" -ForegroundColor White
    Write-Host "然后在任意 Git 仓库目录下运行:" -ForegroundColor Green
    $CmdList = @("git-ai-commit", "git ai-commit") + $CreatedAliases
    Write-Host ("  " + ($CmdList -join "  /  ")) -ForegroundColor White
}
finally {
    Pop-Location
}
