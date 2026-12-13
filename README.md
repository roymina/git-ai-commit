# Gix (`git-ai-commit`)

面向 Windows 的 **AI 增强型 Git 桌面面板与命令行工具**，完全基于 Go 1.19 标准库编写，无第三方依赖。

既可以像 **TortoiseGit** 一样在任意 Git 文件夹内通过 **Windows 右键菜单单入口「Gix Git 助手」** 直接唤出一体化图形界面（无黑框、无二级菜单），也可以在终端使用 `gix` 完成快捷操作，集成 **AI Commit 生成、Git Pull、Git Push、大模型智能合并冲突解决** 与可视化配置。

## 功能特点

- **一键右键唤出集成桌面面板**：免管理员权限注册单个右键入口「Gix Git 助手」（支持文件夹空白处右键和文件夹图标右键），点击直达集成面板；检测到仓库存在合并冲突时自动聚焦「AI 冲突解决」视图。
- **大模型智能冲突解决（核心亮点）**：
  - 自动检测 `merge` / `rebase` / `cherry-pick` 与手动冲突，识别文本冲突（2-way & 3-way diff3）、删除/修改冲突（`DU`/`UD`）与二进制文件冲突。
  - 自动采集 `Base` / `Ours` / `Theirs` 三方版本、周边代码上下文与双方提交记录；小/中型文件整文件综合分析，超大文件自动切换逐 Hunk 精准回填，不破坏无关代码。
  - 提供 **AI 中文解决思路说明、并排对比编辑、彩色 Diff 预览、三方原文对照、自然语言多轮重写、一键恢复原冲突、残留冲突标记安全拦截、保持原文件 CRLF/LF 行尾风格**，全部解决后直接引导完成合并提交或 `rebase --continue`。
- **Pull / Push 实时流式同步与智能联动**：
  - 支持合并拉取、变基拉取（`--rebase`）、仅快进（`--ff-only`）、关联上游（`-u`）、安全强推（`--force-with-lease`）与实时进度日志流。
  - `pull` 遇冲突自动弹出醒目横幅一键进入 AI 冲突解决；`push` 因远端领先被拒绝（`non-fast-forward`）时提供一键「先拉取并重试推送」。
- **AI Conventional Commits 生成**：自由配置 OpenAI 兼容接口（OpenAI、DeepSeek、通义千问、硅基流动、Ollama 等），支持文件勾选暂存/取消暂存、彩色 Diff 预览、按反馈重写、单行模式与「提交并推送」。
- **零依赖轻量架构**：无 Node 构建链、无外部 Go 依赖；编译输出 `gix.exe`（CLI）与无控制台黑框的 `gix-gui.exe`（基于本地回环 HTTP/SSE + `go:embed` 前端 + Edge `--app` 独立桌面窗口，关闭窗口自动优雅退出）。

## 环境要求

- Windows 10 / 11（内置 Microsoft Edge 或已安装 Chrome）
- [Git for Windows](https://git-scm.com/download/win)（需在 `PATH` 中）
- [Go](https://go.dev/dl/) 1.19 及以上（仅源码编译时需要）

## 安装与注册右键菜单

### 方式一：使用 MSI 图形化安装包（推荐）

本项目内置基于 **WiX Toolset v4** 的标准 Windows 安装包工程，生成的 `.msi` 采用每用户（`perUser`）免管理员权限安装，内置简体中文安装向导，可自定义安装目录并勾选「Windows 右键菜单」与「用户 PATH 环境变量」，通过 Windows 控制面板卸载时自动事务清理所有文件、右键菜单和环境变量。

构建 `.msi` 安装包：

```powershell
.\scripts\build-msi.ps1 -Version 0.2.0
# 输出: .\dist\Gix-0.2.0-x64.msi
```

双击 `dist\Gix-0.2.0-x64.msi` 按向导完成安装即可（新版本可直接平滑覆盖升级）。

### 方式二：使用 PowerShell 脚本从源码一键安装

克隆仓库并在项目根目录打开 PowerShell：

```powershell
git clone https://github.com/roymina/git-ai-commit.git
cd git-ai-commit
.\scripts\install.ps1
```

安装脚本会自动完成：
1. 编译 `git-ai-commit.exe`、默认短命令 `gix.exe` 以及无黑框桌面程序 `gix-gui.exe` 到 `%LOCALAPPDATA%\Programs\git-ai-commit`。
2. 将安装目录加入当前用户的 `PATH` 环境变量。
3. 免管理员权限在当前用户注册表（`HKCU`）中注册单个右键菜单入口 **「Gix Git 助手」**（并生成专属图标 `gix.ico`）。

> **Windows 11 右键菜单提示**：免管理员权限的 `HKCU` 注册表菜单在 Windows 10 中直接显示在一级菜单，在 Windows 11 中默认显示在 **Shift + 右键** 或 **右键 → 显示更多选项** 中。

常用安装脚本参数：

```powershell
# 同时保留 gix 和旧名称 gic
.\scripts\install.ps1 -Aliases @("gix", "gic")

# 仅安装程序，不注册右键菜单
.\scripts\install.ps1 -NoContextMenu

# 卸载右键菜单
.\scripts\install.ps1 -UninstallMenu
```

仅在当前目录编译而不安装：

```powershell
go build -trimpath -ldflags "-s -w" -o .\bin\gix.exe .\cmd\git-ai-commit
go build -trimpath -ldflags "-s -w -H=windowsgui" -o .\bin\gix-gui.exe .\cmd\gix-gui
```

## 图形界面使用方式

1. 在任意 Git 项目文件夹内空白处或文件夹图标上右键（Win11 按 `Shift + 右键`），点击 **「Gix Git 助手」**；或在终端中运行 `gix ui`。
2. 弹出的一体化面板集成全部功能：
   - **顶部快捷栏**：实时查看仓库名、分支、`↑领先 ↓落后` 状态与冲突警报，支持一键快速 Pull / Push / 刷新。
   - **AI 提交**：勾选暂存/取消暂存文件、查看彩色 Diff、调用大模型生成/重写 Commit Message、执行提交或提交并推送。
   - **拉取 / 推送**：按策略执行 Pull/Push，查看流式日志与待推/待拉提交预览，遇冲突或被拒自动联动引导。
   - **AI 冲突解决**：单文件或批量调用大模型解决冲突，查看中文合并理由与并排/Diff/三方对照，支持对话微调、选择 Ours/Theirs、恢复原冲突及一键收尾提交/继续变基。
   - **设置**：可视化配置大模型（含 DeepSeek / OpenAI / 通义千问 / 硅基流动 / Ollama 快捷预设）、测试连通性，以及一键安装/卸载 Windows 右键菜单。

## 终端命令行 (`gix`) 使用方式

```powershell
# 默认终端 AI Commit 交互流程（保留全部原有参数）
gix
gix -a
gix -a -y
gix --print

# 从终端直接唤起一体化图形界面
gix ui

# 终端流式 Pull（遇合并冲突自动引导进入 AI 冲突解决）
gix pull
gix pull --rebase

# 终端流式 Push（远端领先被拒时交互引导先 pull + AI 解决冲突 + 重推）
gix push

# 终端交互式调用大模型解决当前仓库合并冲突（支持 -y 自动应用，或 --gui 打开图形界面）
gix resolve
gix resolve -y
gix resolve --gui

# 管理 Windows 右键菜单
gix menu install
gix menu status
gix menu uninstall

# 大模型配置管理
gix config init
gix config show
gix config test
gix config set base-url https://api.deepseek.com/v1
gix config set api-key sk-你的密钥
gix config set model deepseek-chat
```

### 配置优先级

优先级从高到低依次为：
1. **命令行参数**：`--base-url`、`--api-key`、`--model`、`--lang`、`--max-diff`、`--timeout`、`-1/--one-line`
2. **环境变量**：`GIT_AI_COMMIT_BASE_URL` / `OPENAI_BASE_URL`、`GIT_AI_COMMIT_API_KEY` / `OPENAI_API_KEY`、`GIT_AI_COMMIT_MODEL` / `OPENAI_MODEL`、`GIT_AI_COMMIT_LANG`
3. **项目级配置**：仓库根目录下的 `.git-ai-commit.json`
4. **用户级配置**：`%APPDATA%\git-ai-commit\config.json`（与 GUI 设置页完全共用）
5. **内置默认值**

## 项目结构

```text
git-ai-commit/
├── cmd/
│   ├── git-ai-commit/   # gix CLI 入口（AI Commit / ui / pull / push / resolve / menu / config）
│   └── gix-gui/         # 无控制台黑框桌面 GUI 启动器
├── internal/
│   ├── config/          # 配置加载、优先级合并与校验
│   ├── conflict/        # 2-way/3-way 冲突解析、LCS Diff、大模型解决编排与安全回写
│   ├── gitutil/         # 目录隔离 Repo、无黑框子进程、流式 Pull/Push 与 3-Way Blob 读取
│   ├── gui/             # 本地回环 HTTP/SSE 服务、Edge --app 启动器与 go:embed 前端工作台
│   ├── llm/             # OpenAI 兼容客户端、Commit 与 Conflict Prompt 及响应解析
│   ├── shellmenu/       # Windows HKCU 单入口右键菜单注册与内置 ICO 图标生成
│   └── ui/              # Windows 控制台颜色、剪贴板、加载动画与外部编辑器
├── scripts/install.ps1  # Windows 编译、PATH 配置与右键菜单一键安装脚本
└── go.mod
```

## 测试

```powershell
go vet ./...
go test -v ./...
```
