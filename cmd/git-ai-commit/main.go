package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"git-ai-commit/internal/config"
	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/llm"
	"git-ai-commit/internal/ui"
)

// Version 可在编译时通过 -ldflags "-X main.Version=v0.2.0" 覆盖。
var Version = "0.2.0"

type runFlags struct {
	stageAll   bool
	printOnly  bool
	autoYes    bool
	copyClip   bool
	oneLine    bool
	hasOneLine bool
	noVerify   bool
	showVer    bool
	lang       string
	hint       string
	forceType  string
	baseURL    string
	apiKey     string
	model      string
	maxDiff    int
	timeoutSec int
}

func main() {
	ui.InitConsole()
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("错误:"), err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "ui", "gui":
			return runUICommand(args[1:])
		case "pull":
			return runPullCommand(args[1:])
		case "push":
			return runPushCommand(args[1:])
		case "resolve", "conflict":
			return runResolveCommand(args[1:])
		case "unity":
			return runUnityCommand(args[1:])
		case "menu", "context-menu":
			return runMenuCommand(args[1:])
		case "config":
			return runConfigCommand(args[1:])
		case "version":
			fmt.Printf("gix (git-ai-commit) %s\n", Version)
			return nil
		case "help":
			printMainHelp()
			return nil
		}
	}

	opts, err := parseRunFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if opts.showVer {
		fmt.Printf("gix (git-ai-commit) %s\n", Version)
		return nil
	}

	return runCommitWorkflow(opts)
}

func parseRunFlags(args []string) (runFlags, error) {
	var opts runFlags
	fs := flag.NewFlagSet("git-ai-commit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = printMainHelp

	fs.BoolVar(&opts.stageAll, "all", false, "自动执行 git add -A 暂存所有改动")
	fs.BoolVar(&opts.stageAll, "a", false, "同 --all")

	fs.BoolVar(&opts.printOnly, "print", false, "仅输出生成的 commit message 到标准输出，不执行提交")
	fs.BoolVar(&opts.printOnly, "p", false, "同 --print")

	fs.BoolVar(&opts.autoYes, "yes", false, "跳过交互确认，直接执行 git commit")
	fs.BoolVar(&opts.autoYes, "y", false, "同 --yes")

	fs.BoolVar(&opts.copyClip, "copy", false, "将生成的 commit message 复制到 Windows 剪贴板")
	fs.BoolVar(&opts.copyClip, "c", false, "同 --copy")

	fs.BoolVar(&opts.oneLine, "one-line", false, "仅生成单行标题，不生成正文 body")
	fs.BoolVar(&opts.oneLine, "1", false, "同 --one-line")

	fs.StringVar(&opts.lang, "lang", "", "输出语言: zh 或 en")
	fs.StringVar(&opts.lang, "l", "", "同 --lang")

	fs.StringVar(&opts.hint, "hint", "", "给模型的额外提示信息（如需求背景或 Issue 编号）")
	fs.StringVar(&opts.hint, "m", "", "同 --hint")

	fs.StringVar(&opts.forceType, "type", "", "强制指定 commit type（如 feat, fix, refactor）")
	fs.StringVar(&opts.forceType, "t", "", "同 --type")

	fs.StringVar(&opts.baseURL, "base-url", "", "临时覆盖大模型 Base URL")
	fs.StringVar(&opts.apiKey, "api-key", "", "临时覆盖大模型 API Key")
	fs.StringVar(&opts.model, "model", "", "临时覆盖大模型名称")
	fs.IntVar(&opts.maxDiff, "max-diff", 0, "临时覆盖发送给模型的最大 diff 字符数")
	fs.IntVar(&opts.timeoutSec, "timeout", 0, "临时覆盖接口超时秒数")
	fs.BoolVar(&opts.noVerify, "no-verify", false, "提交时向 git commit 传递 --no-verify")

	fs.BoolVar(&opts.showVer, "version", false, "显示版本号")
	fs.BoolVar(&opts.showVer, "v", false, "同 --version")

	if err := fs.Parse(args); err != nil {
		return opts, err
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "one-line" || f.Name == "1" {
			opts.hasOneLine = true
		}
	})

	if fs.NArg() > 0 {
		return opts, fmt.Errorf("未识别的参数: %s（运行 `git-ai-commit --help` 查看用法）", strings.Join(fs.Args(), " "))
	}

	return opts, nil
}

func runCommitWorkflow(opts runFlags) error {
	if !gitutil.IsGitAvailable() {
		return errors.New("未在 PATH 中找到 git，请先安装 Git for Windows")
	}

	repoRoot, err := gitutil.RepoRoot()
	if err != nil {
		return err
	}

	loadRes, err := config.Load(repoRoot, config.Overrides{
		BaseURL:      opts.baseURL,
		APIKey:       opts.apiKey,
		Model:        opts.model,
		Language:     opts.lang,
		MaxDiffChars: opts.maxDiff,
		TimeoutSec:   opts.timeoutSec,
		OneLine:      opts.oneLine,
		HasOneLine:   opts.hasOneLine,
	})
	if err != nil {
		return err
	}
	cfg := loadRes.Config
	if err := cfg.Validate(); err != nil {
		return err
	}

	reader := bufio.NewReader(os.Stdin)

	// 若指定 -a/--all，先自动暂存所有文件变动
	if opts.stageAll {
		if err := gitutil.StageAll(); err != nil {
			return err
		}
		if !opts.printOnly {
			fmt.Fprintln(os.Stderr, ui.Dim("已执行 git add -A 暂存全部变更。"))
		}
	}

	staged, err := gitutil.StagedFiles()
	if err != nil {
		return err
	}

	if len(staged) == 0 {
		statusLines, serr := gitutil.StatusShort()
		if serr != nil {
			return serr
		}
		if len(statusLines) == 0 {
			return errors.New("当前 Git 仓库的工作区与暂存区均没有文件变动")
		}

		// 有未暂存改动：交互模式下贴心询问是否全部暂存
		if opts.printOnly || opts.autoYes || !ui.IsTerminal(os.Stdin) {
			return fmt.Errorf("暂存区为空，但检测到 %d 项未暂存改动；请先执行 `git add` 或附加 `-a/--all` 参数", len(statusLines))
		}

		fmt.Fprintf(os.Stderr, "%s 暂存区为空，检测到当前仓库有以下未暂存变动：\n", ui.Yellow("提示:"))
		limit := len(statusLines)
		if limit > 15 {
			limit = 15
		}
		for i := 0; i < limit; i++ {
			fmt.Fprintf(os.Stderr, "  %s\n", statusLines[i])
		}
		if len(statusLines) > limit {
			fmt.Fprintf(os.Stderr, "  ... 另有 %d 项变动\n", len(statusLines)-limit)
		}

		ans, rerr := promptLine(reader, os.Stderr, "是否立即执行 `git add -A` 暂存全部变动？[Y/n]: ")
		if rerr != nil {
			return rerr
		}
		ans = strings.ToLower(strings.TrimSpace(ans))
		if ans != "" && ans != "y" && ans != "yes" {
			fmt.Fprintln(os.Stderr, "已取消。你可以先使用 `git add <文件>` 手动暂存后再运行。")
			return nil
		}
		if err := gitutil.StageAll(); err != nil {
			return err
		}
	}

	changeCtx, err := gitutil.CollectStagedContext(cfg.MaxDiffChars)
	if err != nil {
		return err
	}

	if !opts.printOnly {
		truncNote := ""
		if changeCtx.DiffTruncated {
			truncNote = "（diff 较长已智能截断）"
		}
		fmt.Fprintf(os.Stderr, "%s 分支 %s | 已暂存 %d 个文件%s | 模型 %s\n",
			ui.Cyan("信息:"),
			ui.Bold(changeCtx.Branch),
			len(changeCtx.StagedFiles),
			truncNote,
			ui.Bold(cfg.Model),
		)
	}

	genOpts := llm.GenerateOptions{
		Language:    cfg.Language,
		OneLine:     cfg.OneLine,
		Hint:        opts.hint,
		ForceType:   opts.forceType,
		ExtraPrompt: cfg.ExtraPrompt,
	}

	client := llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
	baseMessages := llm.BuildInitialMessages(changeCtx, genOpts)
	conversation := append([]llm.Message(nil), baseMessages...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	res, err := generateWithSpinner(ctx, client, conversation, "正在调用大模型生成标准 Commit Message...")
	if err != nil {
		return err
	}
	currentMsg := res.Content

	if opts.copyClip {
		if cerr := ui.CopyToClipboard(currentMsg); cerr != nil {
			fmt.Fprintf(os.Stderr, "%s 复制到剪贴板失败: %v\n", ui.Yellow("警告:"), cerr)
		} else if !opts.printOnly {
			fmt.Fprintln(os.Stderr, ui.Green("已将生成的 Commit Message 复制到剪贴板。"))
		}
	}

	if opts.printOnly {
		fmt.Println(currentMsg)
		return nil
	}

	if opts.autoYes {
		printCommitBox(os.Stderr, currentMsg, res)
		return executeCommit(currentMsg, opts.noVerify)
	}

	// 交互式确认循环
	for {
		printCommitBox(os.Stderr, currentMsg, res)
		fmt.Fprintf(os.Stderr, "%s %s  %s  %s  %s  %s  %s\n",
			ui.Bold("请选择操作:"),
			ui.Green("[Enter/y] 提交"),
			ui.Cyan("[r] 重新生成"),
			ui.Cyan("[f] 补充要求重写"),
			ui.Cyan("[e] 编辑器修改"),
			ui.Cyan("[c] 复制并退出"),
			ui.Yellow("[q] 取消"),
		)

		choice, err := promptLine(reader, os.Stderr, "> ")
		if err != nil {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(os.Stderr, "\n已取消提交。")
				return nil
			}
			return err
		}

		switch strings.ToLower(strings.TrimSpace(choice)) {
		case "", "y", "yes":
			return executeCommit(currentMsg, opts.noVerify)

		case "r", "regen", "regenerate":
			conversation = append([]llm.Message(nil), baseMessages...)
			res, err = generateWithSpinner(ctx, client, conversation, "正在重新生成 Commit Message...")
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("生成失败:"), err)
				continue
			}
			currentMsg = res.Content

		case "f", "feedback":
			fb, perr := promptLine(reader, os.Stderr, "请输入修改要求（例如“更简短一点”或“补充说明修复了空指针”）: ")
			if perr != nil {
				return perr
			}
			fb = strings.TrimSpace(fb)
			if fb == "" {
				fmt.Fprintln(os.Stderr, ui.Dim("未输入修改意见，保留当前内容。"))
				continue
			}
			conversation = append(conversation,
				llm.Message{Role: "assistant", Content: currentMsg},
				llm.Message{Role: "user", Content: llm.BuildRevisionPrompt(fb, genOpts)},
			)
			res, err = generateWithSpinner(ctx, client, conversation, "正在按你的要求重写 Commit Message...")
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("重写失败:"), err)
				// 回退本次失败的对话轮次
				conversation = conversation[:len(conversation)-2]
				continue
			}
			currentMsg = res.Content

		case "e", "edit":
			edited, eerr := ui.EditText(currentMsg, gitutil.CoreEditor())
			if eerr != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("编辑失败:"), eerr)
				continue
			}
			if edited == "" {
				fmt.Fprintln(os.Stderr, ui.Yellow("编辑后的内容为空，已保留原内容（若要取消请输入 q）。"))
				continue
			}
			currentMsg = edited
			res = llm.Result{Content: edited}

		case "c", "copy":
			if cerr := ui.CopyToClipboard(currentMsg); cerr != nil {
				fmt.Fprintf(os.Stderr, "%s 复制失败: %v\n", ui.Red("错误:"), cerr)
				continue
			}
			fmt.Fprintln(os.Stderr, ui.Green("已复制到 Windows 剪贴板，未执行 git commit。"))
			return nil

		case "n", "no", "q", "quit", "exit":
			fmt.Fprintln(os.Stderr, "已取消提交。")
			return nil

		default:
			fmt.Fprintln(os.Stderr, ui.Yellow("无效选项，请输入 y / r / f / e / c / q。"))
		}
	}
}

func generateWithSpinner(ctx context.Context, client *llm.Client, messages []llm.Message, label string) (llm.Result, error) {
	sp := ui.StartSpinner(label)
	res, err := client.Complete(ctx, messages)
	sp.Stop()
	return res, err
}

func executeCommit(message string, noVerify bool) error {
	out, err := gitutil.Commit(message, noVerify)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, ui.Green("✔ Git 提交成功！"))
	if out != "" {
		fmt.Fprintln(os.Stderr, ui.Dim(out))
	}
	return nil
}

func printCommitBox(w io.Writer, msg string, res llm.Result) {
	line := ui.Dim("────────────────────────────────────────────────────────────")
	fmt.Fprintln(w)
	fmt.Fprintln(w, line)
	fmt.Fprintln(w, ui.Bold(msg))
	fmt.Fprintln(w, line)
	if res.TotalTokens > 0 {
		fmt.Fprintf(w, "%s\n", ui.Dim(fmt.Sprintf("Token 用量: 输入 %d / 输出 %d / 总计 %d", res.PromptTokens, res.CompletionTokens, res.TotalTokens)))
	}
}

func runConfigCommand(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printConfigHelp()
		return nil
	}

	switch args[0] {
	case "init":
		return runConfigInit()
	case "show":
		return runConfigShow()
	case "set":
		if len(args) < 3 {
			return errors.New("用法: git-ai-commit config set <key> <value>\n支持的 key: base-url, api-key, model, lang, max-diff, timeout, temperature, one-line, extra-prompt")
		}
		return runConfigSet(args[1], strings.Join(args[2:], " "))
	case "path":
		p, err := config.UserConfigPath()
		if err != nil {
			return err
		}
		fmt.Println(p)
		return nil
	case "test":
		return runConfigTest(args[1:])
	default:
		return fmt.Errorf("未知 config 子命令 %q（支持: init, show, set, path, test）", args[0])
	}
}

func runConfigInit() error {
	cfg, cfgPath, existed, err := config.LoadUserFile()
	if err != nil {
		return err
	}

	reader := bufio.NewReader(os.Stdin)
	fmt.Println(ui.Bold("=== git-ai-commit 配置向导 ==="))
	fmt.Printf("配置文件路径: %s\n", ui.Dim(cfgPath))
	if existed {
		fmt.Println(ui.Dim("检测到已有配置，直接按回车可保留当前值。"))
	}
	fmt.Println()
	fmt.Println(ui.Dim("常见 OpenAI 兼容 Base URL 示例:"))
	fmt.Println(ui.Dim("  • OpenAI:    https://api.openai.com/v1"))
	fmt.Println(ui.Dim("  • DeepSeek:  https://api.deepseek.com/v1"))
	fmt.Println(ui.Dim("  • 硅基流动:   https://api.siliconflow.cn/v1"))
	fmt.Println(ui.Dim("  • 通义千问:   https://dashscope.aliyuncs.com/compatible-mode/v1"))
	fmt.Println(ui.Dim("  • Ollama:    http://localhost:11434/v1  (API Key 可留空)"))
	fmt.Println()

	// 1. Base URL
	for {
		in, err := promptLine(reader, os.Stdout, fmt.Sprintf("1. Base URL [%s]: ", cfg.BaseURL))
		if err != nil {
			return err
		}
		if strings.TrimSpace(in) == "" {
			break
		}
		if err := config.SetKey(&cfg, "base-url", in); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("输入无效:"), err)
			continue
		}
		break
	}

	// 2. API Key
	keyHint := config.MaskAPIKey(cfg.APIKey)
	inKey, err := promptLine(reader, os.Stdout, fmt.Sprintf("2. API Key [%s] (回车保留，输入 - 清空): ", keyHint))
	if err != nil {
		return err
	}
	inKey = strings.TrimSpace(inKey)
	if inKey == "-" {
		cfg.APIKey = ""
	} else if inKey != "" {
		cfg.APIKey = inKey
	}

	// 3. Model
	for {
		inModel, err := promptLine(reader, os.Stdout, fmt.Sprintf("3. 模型名称 (Model) [%s]: ", cfg.Model))
		if err != nil {
			return err
		}
		if strings.TrimSpace(inModel) == "" {
			break
		}
		if err := config.SetKey(&cfg, "model", inModel); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("输入无效:"), err)
			continue
		}
		break
	}

	// 4. Language
	for {
		inLang, err := promptLine(reader, os.Stdout, fmt.Sprintf("4. Commit 默认语言 (zh/en) [%s]: ", cfg.Language))
		if err != nil {
			return err
		}
		if strings.TrimSpace(inLang) == "" {
			break
		}
		if err := config.SetKey(&cfg, "lang", inLang); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("输入无效:"), err)
			continue
		}
		break
	}

	savedPath, err := config.SaveUserFile(cfg)
	if err != nil {
		return err
	}
	fmt.Printf("\n%s 配置已保存至 %s\n", ui.Green("✔"), savedPath)

	ans, err := promptLine(reader, os.Stdout, "是否立即测试模型连通性？[Y/n]: ")
	if err != nil {
		return nil
	}
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans == "" || ans == "y" || ans == "yes" {
		return testConfigObject(cfg)
	}
	return nil
}

func runConfigShow() error {
	repoRoot, _ := gitutil.RepoRoot()
	res, err := config.Load(repoRoot, config.Overrides{})
	if err != nil {
		return err
	}
	c := res.Config

	fmt.Println(ui.Bold("=== 当前生效配置 ==="))
	userStatus := "未创建"
	if res.UserConfigFound {
		userStatus = "已加载"
	}
	fmt.Printf("用户配置文件: %s (%s)\n", res.UserConfigPath, userStatus)
	if res.ProjectFound {
		fmt.Printf("项目配置文件: %s (已加载)\n", res.ProjectConfigPath)
	}
	fmt.Println()
	fmt.Printf("  base-url     : %s\n", c.BaseURL)
	fmt.Printf("  api-key      : %s\n", config.MaskAPIKey(c.APIKey))
	fmt.Printf("  model        : %s\n", c.Model)
	fmt.Printf("  lang         : %s\n", c.Language)
	fmt.Printf("  one-line     : %v\n", c.OneLine)
	fmt.Printf("  max-diff     : %d\n", c.MaxDiffChars)
	fmt.Printf("  timeout      : %ds\n", c.TimeoutSec)
	fmt.Printf("  temperature  : %.2f\n", c.Temperature)
	if c.ExtraPrompt != "" {
		fmt.Printf("  extra-prompt : %s\n", c.ExtraPrompt)
	}
	fmt.Println()
	fmt.Println(ui.Dim("优先级: 命令行参数 > 环境变量 > 项目配置(.git-ai-commit.json) > 用户配置 > 默认值"))
	return nil
}

func runConfigSet(key, value string) error {
	cfg, _, _, err := config.LoadUserFile()
	if err != nil {
		return err
	}
	if err := config.SetKey(&cfg, key, value); err != nil {
		return err
	}
	path, err := config.SaveUserFile(cfg)
	if err != nil {
		return err
	}
	displayVal := value
	if strings.Contains(strings.ToLower(key), "key") {
		displayVal = config.MaskAPIKey(value)
	}
	fmt.Printf("%s 已更新 %s = %s (%s)\n", ui.Green("✔"), key, displayVal, path)
	return nil
}

func runConfigTest(args []string) error {
	fs := flag.NewFlagSet("config test", flag.ContinueOnError)
	var baseURL, apiKey, model string
	var timeoutSec int
	fs.StringVar(&baseURL, "base-url", "", "临时覆盖 Base URL")
	fs.StringVar(&apiKey, "api-key", "", "临时覆盖 API Key")
	fs.StringVar(&model, "model", "", "临时覆盖模型名称")
	fs.IntVar(&timeoutSec, "timeout", 0, "临时覆盖超时秒数")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	repoRoot, _ := gitutil.RepoRoot()
	res, err := config.Load(repoRoot, config.Overrides{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		Model:      model,
		TimeoutSec: timeoutSec,
	})
	if err != nil {
		return err
	}
	return testConfigObject(res.Config)
}

func testConfigObject(cfg config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	endpoint := llm.BuildChatCompletionsURL(cfg.BaseURL)
	fmt.Printf("正在测试连接: %s (模型: %s)\n", endpoint, cfg.Model)

	client := llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	start := time.Now()
	sp := ui.StartSpinner("正在等待大模型响应...")
	res, err := client.TestConnection(ctx)
	sp.Stop()
	if err != nil {
		return err
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	fmt.Printf("%s 连接成功！耗时 %v，模型回复: %s\n", ui.Green("✔"), elapsed, ui.Cyan(res.Content))
	return nil
}

func promptLine(r *bufio.Reader, w io.Writer, prompt string) (string, error) {
	fmt.Fprint(w, prompt)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if errors.Is(err, io.EOF) && line == "" {
		return "", io.EOF
	}
	return line, nil
}

func printMainHelp() {
	fmt.Printf(`gix (git-ai-commit) %s — Windows AI Git 桌面面板与命令行助手（AI 提交 / Pull / Push / 大模型智能冲突解决）

用法:
  gix [参数]                           终端内分析暂存区变更并交互式 AI 生成/提交
  gix ui [--dir 路径]                  直接打开 Gix 集成图形面板（也可在文件夹右键点击「Gix Git 助手」）
  gix pull [git pull 参数]             流式执行 git pull，遇合并冲突自动引导大模型解决
  gix push [git push 参数]             流式执行 git push，远端领先被拒时一键联动 pull + 解决冲突 + 重推
  gix resolve [文件...]                终端交互式解决当前仓库合并冲突（Unity 资产自动优先走 UnityYAMLMerge，支持 -y / --gui）
  gix unity <status|setup>             检测 Unity 工程与 Smart Merge 状态，或通过 Unity CLI 一键配置
  gix menu <install|uninstall|status>  管理 Windows 资源管理器单入口右键菜单「Gix Git 助手」
  gix config <子命令>                  管理大模型配置（init / show / set / path / test）
  gix version                          显示版本号

AI 提交常用参数:
  -a, --all                自动执行 git add -A 暂存所有改动后再生成
  -p, --print              仅生成并打印 commit message 到标准输出，不执行提交
  -y, --yes                跳过交互确认，直接执行 git commit
  -c, --copy               将生成的 commit message 复制到 Windows 剪贴板
  -1, --one-line           仅生成单行标题，不生成多行正文
  -l, --lang <zh|en>       输出语言（默认 zh，可切换 en）
  -m, --hint <文本>         提供额外上下文或背景提示（如需求说明、Issue 编号）
  -t, --type <类型>         强制指定提交类型（feat/fix/docs/refactor/chore 等）
  --no-verify              执行 git commit 时附加 --no-verify

大模型参数（临时覆盖配置）:
  --base-url <URL>         OpenAI 兼容接口地址（如 https://api.deepseek.com/v1）
  --api-key <KEY>          接口 API Key（本地 Ollama 可留空）
  --model <NAME>           模型名称（如 gpt-4o-mini、deepseek-chat、qwen2.5-coder）
  --max-diff <N>           发送给模型的最大 diff 字符数（默认 12000）
  --timeout <秒>           HTTP 请求超时秒数（默认 60）

环境变量（优先级低于命令行参数，高于配置文件）:
  GIT_AI_COMMIT_BASE_URL / OPENAI_BASE_URL
  GIT_AI_COMMIT_API_KEY  / OPENAI_API_KEY
  GIT_AI_COMMIT_MODEL    / OPENAI_MODEL
  GIT_AI_COMMIT_LANG

快速开始:
  1. 安装并注册右键菜单:  .\scripts\install.ps1
  2. 初始化大模型配置:    gix config init  （或在图形面板「设置」页配置）
  3. 唤出图形界面:       文件夹内右键「Gix Git 助手」或终端运行 gix ui
  4. 终端快捷 AI 提交:    gix -a
`, Version)
}

func printConfigHelp() {
	fmt.Println(`用法: git-ai-commit config <子命令>

子命令:
  init                 交互式配置向导（Base URL / API Key / Model / 默认语言）
  show                 查看当前最终生效的配置信息
  set <key> <value>    修改单个用户配置项
  path                 打印用户配置文件路径
  test                 发送测试请求验证大模型连通性

支持的配置项 (set <key>):
  base-url       大模型 OpenAI 兼容 Base URL
  api-key        API Key
  model          模型名称
  lang           默认语言（zh 或 en）
  one-line       是否默认仅输出单行标题（true 或 false）
  max-diff       发送给模型的最大 diff 字符数（默认 12000）
  timeout        接口超时秒数（默认 60）
  temperature    采样温度（0 ~ 2，默认 0.3）
  extra-prompt   附加到系统提示词末尾的自定义规范`)
}
