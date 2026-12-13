# git-ai-commit (`gic`)

面向 Windows 的 Git 提交信息生成工具，使用 Go 标准库编写，无第三方依赖。

在任意 Git 仓库目录下运行 `gic`，工具会读取当前仓库的变更内容，调用你配置的 OpenAI 兼容大模型接口，生成符合 [Conventional Commits](https://www.conventionalcommits.org/) 规范的 Commit Message。生成后可以直接提交、重新生成、按反馈重写、用本地编辑器修改或复制到剪贴板。

## 功能特点

- **自由配置模型后端**：`Base URL`、`API Key` 和 `Model` 均支持自定义，兼容 OpenAI、DeepSeek、通义千问（DashScope）、硅基流动、OpenRouter、OneAPI / NewAPI、本地 Ollama 与 LM Studio 等 OpenAI Chat Completions 协议接口。本地地址（`localhost` / `127.0.0.1`）允许不填 API Key。
- **自动检测 Git 变更**：在仓库根目录或任意子目录下都能运行；读取暂存区 diff、文件变更状态、统计摘要和最近 5 条提交记录作为上下文。暂存区为空但工作区有未暂存改动时，交互模式会列出变动文件并询问是否直接 `git add -A`。
- **大 diff 处理**：默认跳过常见锁文件与压缩产物（`package-lock.json`、`pnpm-lock.yaml`、`yarn.lock`、`go.sum`、`Cargo.lock`、`*.min.js`、`*.min.css`、`*.map`、`*.svg`）的正文 diff，同时保留 `--stat` 摘要；超出长度上限时按 UTF-8 字符边界截断。
- **贴合 Windows 环境**：编译为单个 `.exe`；提交时通过 `git commit -F -` 传入 UTF-8 内容，避免命令行引号转义和中文乱码；剪贴板复制调用 Windows 原生 `CF_UNICODETEXT` 接口；安装后支持 `gic`、`git-ai-commit` 和 `git ai-commit` 三种调用方式。
- **结果清洗与容错**：自动剥离推理模型的 `<think>...</think>` 标签与外层 Markdown 代码块；遇到不支持自定义 `temperature` 参数的模型时会自动重试。

## 环境要求

- Windows 10 / 11
- [Git for Windows](https://git-scm.com/download/win)（需在 `PATH` 中）
- [Go](https://go.dev/dl/) 1.19 及以上（仅源码编译时需要）

## 安装

克隆仓库并在项目根目录打开 PowerShell：

```powershell
git clone https://github.com/roymina/git-ai-commit.git
cd git-ai-commit
.\scripts\install.ps1
```

安装脚本会完成两件事：
1. 编译生成 `git-ai-commit.exe` 和默认缩写 `gic.exe` 到 `%LOCALAPPDATA%\Programs\git-ai-commit`。
2. 将该目录写入当前用户的 `PATH` 环境变量。

重新打开一个终端窗口后，即可在任意 Git 仓库目录下运行 `gic`、`git-ai-commit` 或 `git ai-commit`。

如需指定其他缩写名称（例如同时安装 `gic` 和 `gac`）：

```powershell
.\scripts\install.ps1 -Aliases @("gic", "gac")
```

如果只想在当前目录编译而不安装到 `PATH`：

```powershell
go build -trimpath -ldflags "-s -w" -o .\bin\git-ai-commit.exe .\cmd\git-ai-commit
```

## 配置大模型

### 交互式配置向导

```powershell
gic config init
```

按提示依次填写 `Base URL`、`API Key`、`Model` 和默认语言（`zh` 或 `en`）。配置会保存到 `%APPDATA%\git-ai-commit\config.json`，保存后可直接测试连通性。

### 常见服务商配置示例

```powershell
# DeepSeek
gic config set base-url https://api.deepseek.com/v1
gic config set api-key sk-你的密钥
gic config set model deepseek-chat

# OpenAI
gic config set base-url https://api.openai.com/v1
gic config set api-key sk-你的密钥
gic config set model gpt-4o-mini

# 阿里云百炼 / 通义千问（OpenAI 兼容模式）
gic config set base-url https://dashscope.aliyuncs.com/compatible-mode/v1
gic config set api-key sk-你的密钥
gic config set model qwen-plus

# 硅基流动 (SiliconFlow)
gic config set base-url https://api.siliconflow.cn/v1
gic config set api-key sk-你的密钥
gic config set model Qwen/Qwen2.5-Coder-32B-Instruct

# 本地 Ollama（localhost 无需 API Key）
gic config set base-url http://localhost:11434/v1
gic config set api-key ""
gic config set model qwen2.5-coder:7b
```

查看当前生效配置与测试连通性：

```powershell
gic config show
gic config test
```

### 配置项说明

可通过 `gic config set <key> <value>` 修改以下配置项：

| 配置项 | 说明 | 默认值 |
| --- | --- | --- |
| `base-url` | OpenAI 兼容接口基础地址（通常含 `/v1`） | `https://api.openai.com/v1` |
| `api-key` | 接口访问密钥（本地服务可留空） | 空 |
| `model` | 模型名称 | `gpt-4o-mini` |
| `lang` | Commit Message 语言（`zh` / `en`） | `zh` |
| `one-line` | 是否仅输出单行标题（`true` / `false`） | `false` |
| `max-diff` | 发送给模型的最大 diff 字符数 | `12000` |
| `timeout` | HTTP 请求超时秒数 | `60` |
| `temperature` | 采样温度（`0` ~ `2`） | `0.3` |
| `extra-prompt` | 附加在系统提示词末尾的自定义规范 | 空 |

### 配置优先级

优先级从高到低依次为：

1. **命令行参数**：`--base-url`、`--api-key`、`--model`、`--lang`、`--max-diff`、`--timeout`、`-1/--one-line`
2. **环境变量**：
   - `GIT_AI_COMMIT_BASE_URL`（回退 `OPENAI_BASE_URL`、`OPENAI_API_BASE`）
   - `GIT_AI_COMMIT_API_KEY`（回退 `OPENAI_API_KEY`）
   - `GIT_AI_COMMIT_MODEL`（回退 `OPENAI_MODEL`）
   - `GIT_AI_COMMIT_LANG`、`GIT_AI_COMMIT_MAX_DIFF`、`GIT_AI_COMMIT_TIMEOUT`
3. **项目级配置**：仓库根目录下的 `.git-ai-commit.json`（可选，适合按仓库覆盖语言、模型或团队规范）
4. **用户级配置**：`%APPDATA%\git-ai-commit\config.json`（可通过 `GIT_AI_COMMIT_CONFIG` 环境变量指定路径）
5. **内置默认值**

## 使用方式

进入任意 Git 仓库目录后运行：

```powershell
# 默认交互模式：检查暂存区（若为空则询问是否一键暂存），生成后确认操作
gic

# 自动执行 git add -A 后生成
gic -a

# 生成后跳过确认直接 git commit
gic -a -y

# 仅打印生成的 commit message 到标准输出，不提交（适合脚本或管道）
gic --print

# 临时切换英文输出
gic --lang en

# 只生成单行标题，并补充背景提示
gic -1 -m "关联 Issue #42，修复并发超时"

# 强制指定提交类型，同时复制到 Windows 剪贴板
gic -t fix -c

# 临时换用其他接口和模型执行一次
gic --base-url http://localhost:11434/v1 --model qwen2.5-coder:7b
```

### 命令行参数一览

| 参数 | 说明 |
| --- | --- |
| `-a`, `--all` | 先执行 `git add -A` 暂存全部变动 |
| `-p`, `--print` | 仅输出 Commit Message 到标准输出，不进入交互或提交 |
| `-y`, `--yes` | 跳过交互确认，直接执行 `git commit` |
| `-c`, `--copy` | 自动复制到 Windows 剪贴板 |
| `-1`, `--one-line` | 仅生成单行标题，不生成正文 body |
| `-l`, `--lang <zh\|en>` | 覆盖输出语言 |
| `-m`, `--hint <文本>` | 补充修改背景、Issue 编号等提示 |
| `-t`, `--type <类型>` | 强制指定 Conventional Commit type（如 `feat`、`fix`、`refactor`） |
| `--base-url <URL>` | 临时覆盖 Base URL |
| `--api-key <KEY>` | 临时覆盖 API Key |
| `--model <NAME>` | 临时覆盖模型名称 |
| `--max-diff <N>` | 临时覆盖最大 diff 字符数 |
| `--timeout <秒>` | 临时覆盖请求超时秒数 |
| `--no-verify` | 提交时向 `git commit` 透传 `--no-verify` |
| `-v`, `--version` | 显示版本号 |
| `-h`, `--help` | 显示帮助信息 |

### 交互模式快捷操作

生成结果展示后，可输入对应按键继续：

- `Enter` / `y`：执行 `git commit` 提交
- `r`：重新生成一版
- `f`：输入修改意见（如“更简短一点”“强调修复了空指针”），让模型按要求重写
- `e`：打开本地编辑器手动修改（依次查找 `GIT_EDITOR`、`VISUAL`、`EDITOR`、`git core.editor`，默认 `notepad.exe`）
- `c`：复制到 Windows 剪贴板并退出，不执行提交
- `q`：取消退出

## 项目结构

```text
git-ai-commit/
├── cmd/git-ai-commit/   # CLI 入口、参数解析与交互流程
├── internal/
│   ├── config/          # 配置加载、优先级合并与校验
│   ├── gitutil/         # Git 仓库状态检测、diff 采集与安全提交
│   ├── llm/             # OpenAI 兼容客户端、输出清洗与提示词构造
│   └── ui/              # Windows 控制台颜色、剪贴板、加载动画与外部编辑器
├── scripts/install.ps1  # Windows 编译与 PATH 安装脚本
└── go.mod
```

## 测试

```powershell
go vet ./...
go test -v ./...
```
