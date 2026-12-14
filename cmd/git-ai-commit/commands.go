package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	"git-ai-commit/internal/config"
	"git-ai-commit/internal/conflict"
	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/gui"
	"git-ai-commit/internal/llm"
	"git-ai-commit/internal/shellmenu"
	"git-ai-commit/internal/ui"
	"git-ai-commit/internal/unity"
)

// runUICommand 从终端唤起 Gix 集成桌面面板。
func runUICommand(args []string) error {
	fs := flag.NewFlagSet("gix ui", flag.ContinueOnError)
	var dir, action string
	var foreground bool
	fs.StringVar(&dir, "dir", "", "目标仓库目录（默认当前目录）")
	fs.StringVar(&action, "action", "auto", "初始页签: auto / commit / sync / resolve / settings")
	fs.BoolVar(&foreground, "fg", false, "在前台托管 GUI 服务（不转发到 gix-gui.exe）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if dir == "" && fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		dir = cwd
	}
	absDir, err := filepath.Abs(dir)
	if err == nil {
		dir = absDir
	}

	// 优先启动同目录的无黑框 gix-gui.exe，不占用当前终端会话
	if !foreground {
		if guiExe := locateGUIExe(); guiExe != "" {
			cmd := exec.Command(guiExe, "--dir", dir, "--action", action)
			if err := cmd.Start(); err == nil {
				fmt.Fprintf(os.Stderr, "%s 已打开 Gix 桌面面板 (%s)\n", ui.Green("✔"), dir)
				return nil
			}
		}
	}

	// 回退：直接在当前进程内托管 GUI 本地服务并唤起窗口
	srv, err := gui.NewServer(gui.Options{
		Dir:           dir,
		InitialAction: action,
		GUIExePath:    locateGUIExe(),
		Version:       Version,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintf(os.Stderr, "%s 正在打开 Gix 桌面面板（关闭窗口后自动退出）...\n", ui.Cyan("信息:"))
	return srv.StartAndRun(ctx)
}

// runPullCommand 执行 `gix pull`，遇到合并冲突时自动引导进入 AI 冲突解决。
func runPullCommand(args []string) error {
	openGUI := false
	autoYes := false
	passArgs := make([]string, 0, len(args))
	for _, a := range args {
		switch a {
		case "--gui":
			openGUI = true
		case "--ai-yes":
			autoYes = true
		default:
			passArgs = append(passArgs, a)
		}
	}

	if openGUI {
		return runUICommand([]string{"--action", "sync"})
	}

	repo, err := gitutil.OpenRepo("")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	fmt.Fprintf(os.Stderr, "%s 正在执行 git pull %s...\n", ui.Cyan("信息:"), strings.Join(passArgs, " "))
	res, runErr := repo.Pull(ctx, gitutil.PullOptions{ExtraArgs: passArgs}, func(line string) {
		fmt.Fprintln(os.Stderr, line)
	})

	if res.HasConflicts {
		fmt.Fprintf(os.Stderr, "\n%s 检测到 %d 个合并冲突文件:\n", ui.Red("冲突:"), len(res.ConflictFiles))
		for _, p := range res.ConflictFiles {
			fmt.Fprintf(os.Stderr, "  • %s\n", ui.Yellow(p))
		}
		if autoYes {
			return runResolveWorkflow(repo, resolveCLIOptions{autoYes: true})
		}
		if !ui.IsTerminal(os.Stdin) {
			return errors.New("git pull 产生合并冲突，请运行 `gix resolve` 或 `gix ui` 使用大模型解决")
		}
		reader := bufio.NewReader(os.Stdin)
		ans, rerr := promptLine(reader, os.Stderr, "是否立即进入冲突解决？[Y] 终端逐文件选择 / [g] 打开图形界面 / [n] 退出: ")
		if rerr != nil {
			return nil
		}
		switch strings.ToLower(strings.TrimSpace(ans)) {
		case "", "y", "yes":
			return runResolveWorkflow(repo, resolveCLIOptions{})
		case "g", "gui":
			return runUICommand([]string{"--dir", repo.Dir, "--action", "resolve"})
		default:
			fmt.Fprintln(os.Stderr, "已暂缓处理。随时可运行 `gix resolve` 或右键「Gix Git 助手」解决冲突。")
			return nil
		}
	}

	if runErr != nil {
		return runErr
	}
	fmt.Fprintln(os.Stderr, ui.Green("✔ git pull 完成！"))
	return nil
}

// runPushCommand 执行 `gix push`，若远端存在新提交被拒绝则提供一键 pull + 解决冲突 + 重新推送。
func runPushCommand(args []string) error {
	openGUI := false
	passArgs := make([]string, 0, len(args))
	for _, a := range args {
		if a == "--gui" {
			openGUI = true
			continue
		}
		passArgs = append(passArgs, a)
	}
	if openGUI {
		return runUICommand([]string{"--action", "sync"})
	}

	repo, err := gitutil.OpenRepo("")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	fmt.Fprintf(os.Stderr, "%s 正在执行 git push %s...\n", ui.Cyan("信息:"), strings.Join(passArgs, " "))
	res, runErr := repo.Push(ctx, gitutil.PushOptions{ExtraArgs: passArgs}, func(line string) {
		fmt.Fprintln(os.Stderr, line)
	})
	if runErr == nil {
		fmt.Fprintln(os.Stderr, ui.Green("✔ git push 成功！"))
		return nil
	}

	if res.RejectedRemoteAhead && ui.IsTerminal(os.Stdin) {
		fmt.Fprintf(os.Stderr, "\n%s 远端分支存在新提交，推送被拒绝（non-fast-forward）。\n", ui.Yellow("提示:"))
		reader := bufio.NewReader(os.Stdin)
		ans, rerr := promptLine(reader, os.Stderr, "是否立即先拉取远端更新（遇冲突用 AI 解决）并重新推送？[Y/n]: ")
		if rerr != nil {
			return runErr
		}
		ans = strings.ToLower(strings.TrimSpace(ans))
		if ans == "" || ans == "y" || ans == "yes" {
			pullRes, pullErr := repo.Pull(ctx, gitutil.PullOptions{}, func(line string) {
				fmt.Fprintln(os.Stderr, line)
			})
			if pullRes.HasConflicts {
				if err := runResolveWorkflow(repo, resolveCLIOptions{}); err != nil {
					return err
				}
				// 确认冲突是否已全部解决且已收尾
				left, _ := repo.ConflictFilePaths()
				if len(left) > 0 || repo.ConflictOperation() != gitutil.ConflictOpNone {
					return errors.New("尚有未完成收尾的合并冲突，完成后请再次执行 `gix push`")
				}
			} else if pullErr != nil {
				return pullErr
			}

			fmt.Fprintf(os.Stderr, "%s 重新执行 git push...\n", ui.Cyan("信息:"))
			_, retryErr := repo.Push(ctx, gitutil.PushOptions{ExtraArgs: passArgs}, func(line string) {
				fmt.Fprintln(os.Stderr, line)
			})
			if retryErr != nil {
				return retryErr
			}
			fmt.Fprintln(os.Stderr, ui.Green("✔ 拉取并重新推送成功！"))
			return nil
		}
	}
	return runErr
}

type resolveCLIOptions struct {
	autoYes    bool
	openGUI    bool
	baseURL    string
	apiKey     string
	model      string
	lang       string
	timeoutSec int
	files      []string
}

// runResolveCommand 终端交互式调用大模型解决当前仓库冲突。
func runResolveCommand(args []string) error {
	fs := flag.NewFlagSet("gix resolve", flag.ContinueOnError)
	var opts resolveCLIOptions
	fs.BoolVar(&opts.autoYes, "yes", false, "自动应用 AI 合并方案并暂存，跳过逐文件确认")
	fs.BoolVar(&opts.autoYes, "y", false, "同 --yes")
	fs.BoolVar(&opts.openGUI, "gui", false, "在图形界面工作台中解决冲突")
	fs.StringVar(&opts.baseURL, "base-url", "", "临时覆盖 Base URL")
	fs.StringVar(&opts.apiKey, "api-key", "", "临时覆盖 API Key")
	fs.StringVar(&opts.model, "model", "", "临时覆盖模型名称")
	fs.StringVar(&opts.lang, "lang", "", "临时覆盖说明语言 (zh/en)")
	fs.IntVar(&opts.timeoutSec, "timeout", 0, "临时覆盖超时秒数")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	opts.files = fs.Args()

	if opts.openGUI {
		return runUICommand([]string{"--action", "resolve"})
	}

	repo, err := gitutil.OpenRepo("")
	if err != nil {
		return err
	}
	return runResolveWorkflow(repo, opts)
}

func runResolveWorkflow(repo *gitutil.Repo, opts resolveCLIOptions) error {
	loadRes, err := config.Load(repo.Dir, config.Overrides{
		BaseURL:    opts.baseURL,
		APIKey:     opts.apiKey,
		Model:      opts.model,
		Language:   opts.lang,
		TimeoutSec: opts.timeoutSec,
	})
	if err != nil {
		return err
	}
	cfg := loadRes.Config

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	allConflicts, meta, err := conflict.LoadAllConflicts(repo)
	if err != nil {
		return err
	}
	if len(allConflicts) == 0 {
		if meta.Operation != gitutil.ConflictOpNone && meta.Operation != gitutil.ConflictOpManual {
			return promptFinishConflictOp(repo, meta, bufio.NewReader(os.Stdin))
		}
		fmt.Fprintln(os.Stderr, ui.Green("✔ 当前仓库没有未解决的冲突文件。"))
		return nil
	}

	unitySt := unity.Detect(ctx, repo)
	conflict.AnnotateUnityAssets(allConflicts, unitySt)

	targets := filterConflictTargets(allConflicts, opts.files)
	if len(targets) == 0 {
		return errors.New("指定的文件路径当前不在冲突列表中")
	}

	var client *llm.Client
	ensureLLMClient := func() (*llm.Client, error) {
		if client != nil {
			return client, nil
		}
		if verr := cfg.Validate(); verr != nil {
			return nil, verr
		}
		client = llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
		return client, nil
	}

	if opts.autoYes || !ui.IsTerminal(os.Stdin) {
		return runResolveWorkflowAuto(ctx, repo, cfg, unitySt, meta, targets, ensureLLMClient, opts.autoYes)
	}
	return runResolveWorkflowInteractive(ctx, repo, cfg, unitySt, meta, targets, ensureLLMClient)
}

type cliConflictAction struct {
	Kind    string // "next", "select", "ours", "theirs", "delete", "ai", "unity", "undo", "finish", "quit"
	All     bool
	Indices []int // 0-based
}

func parseCLIConflictAction(input string, total int) (cliConflictAction, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return cliConflictAction{Kind: "next"}, nil
	}
	fields := strings.Fields(trimmed)
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "q", "quit", "exit":
		return cliConflictAction{Kind: "quit"}, nil
	case "f", "finish", "c", "continue":
		return cliConflictAction{Kind: "finish"}, nil
	}

	// 纯数字：进入单文件选择
	if len(fields) == 1 {
		if n, err := strconv.Atoi(cmd); err == nil {
			if n < 1 || n > total {
				return cliConflictAction{}, fmt.Errorf("编号 %d 超出范围（有效范围: 1-%d）", n, total)
			}
			return cliConflictAction{Kind: "select", Indices: []int{n - 1}}, nil
		}
	}

	var kind string
	switch cmd {
	case "o", "ours":
		kind = "ours"
	case "t", "theirs":
		kind = "theirs"
	case "d", "del", "delete":
		kind = "delete"
	case "a", "ai":
		kind = "ai"
	case "u", "unity":
		kind = "unity"
	case "r", "undo", "restore":
		kind = "undo"
	default:
		return cliConflictAction{}, fmt.Errorf("未识别的指令 %q，请输入文件编号，或使用 o / t / d / a / u / r / f / q", fields[0])
	}

	if len(fields) < 2 {
		return cliConflictAction{}, fmt.Errorf("指令 %q 缺少文件编号，例如：%s 1 或 %s all", cmd, cmd, cmd)
	}

	var indices []int
	seen := make(map[int]bool)
	for _, rawTok := range fields[1:] {
		for _, tok := range strings.Split(rawTok, ",") {
			tok = strings.TrimSpace(strings.ToLower(tok))
			if tok == "" {
				continue
			}
			if tok == "all" || tok == "*" {
				return cliConflictAction{Kind: kind, All: true}, nil
			}
			if strings.Contains(tok, "-") {
				parts := strings.SplitN(tok, "-", 2)
				start, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
				end, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
				if err1 != nil || err2 != nil || start < 1 || end > total || start > end {
					return cliConflictAction{}, fmt.Errorf("无效的编号范围 %q（有效范围: 1-%d）", tok, total)
				}
				for i := start; i <= end; i++ {
					if !seen[i-1] {
						seen[i-1] = true
						indices = append(indices, i-1)
					}
				}
				continue
			}
			n, err := strconv.Atoi(tok)
			if err != nil || n < 1 || n > total {
				return cliConflictAction{}, fmt.Errorf("无效的文件编号 %q（有效范围: 1-%d）", tok, total)
			}
			if !seen[n-1] {
				seen[n-1] = true
				indices = append(indices, n-1)
			}
		}
	}
	if len(indices) == 0 {
		return cliConflictAction{}, fmt.Errorf("请指定至少一个有效的文件编号（1-%d）或 all", total)
	}
	return cliConflictAction{Kind: kind, Indices: indices}, nil
}

type cliConflictItem struct {
	File         conflict.ConflictFile
	Status       gitutil.FileStatus
	StageEntries []gitutil.IndexStageEntry
	Existed      bool
	Perm         os.FileMode
	RawBytes     []byte
	Resolved     bool
	Strategy     string // ours / theirs / delete / ai / unity / manual
}

func captureCLIConflictItems(repo *gitutil.Repo, targets []conflict.ConflictFile) []*cliConflictItem {
	allStages, _ := repo.UnmergedStageEntries("")
	stageByPath := make(map[string][]gitutil.IndexStageEntry)
	for _, e := range allStages {
		k := filepath.ToSlash(e.Path)
		stageByPath[k] = append(stageByPath[k], e)
	}

	items := make([]*cliConflictItem, 0, len(targets))
	for _, cf := range targets {
		norm := filepath.ToSlash(cf.Path)
		absPath := filepath.Join(repo.Dir, filepath.FromSlash(norm))
		var raw []byte
		existed := false
		perm := os.FileMode(0o644)
		if info, err := os.Stat(absPath); err == nil && !info.IsDir() {
			perm = info.Mode().Perm()
			if data, rerr := os.ReadFile(absPath); rerr == nil {
				raw = data
				existed = true
			}
		}
		items = append(items, &cliConflictItem{
			File: cf,
			Status: gitutil.FileStatus{
				Path:       cf.Path,
				StatusCode: cf.StatusCode,
				Conflicted: true,
			},
			StageEntries: stageByPath[norm],
			Existed:      existed,
			Perm:         perm,
			RawBytes:     raw,
		})
	}
	return items
}

func restoreCLIConflictItem(repo *gitutil.Repo, unitySt unity.Status, item *cliConflictItem) error {
	norm := filepath.ToSlash(item.File.Path)
	absPath := filepath.Join(repo.Dir, filepath.FromSlash(norm))
	if len(item.StageEntries) > 0 {
		if err := repo.RestoreConflictIndex(norm, item.StageEntries); err != nil {
			return err
		}
		if item.Existed {
			if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
				return err
			}
			perm := item.Perm
			if perm == 0 {
				perm = 0o644
			}
			if err := os.WriteFile(absPath, item.RawBytes, perm); err != nil {
				return err
			}
		} else {
			if err := os.Remove(absPath); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	} else {
		if err := repo.RestoreConflictFallback(norm); err != nil {
			return err
		}
	}
	if reloaded, err := conflict.LoadConflictFile(repo, item.Status); err == nil {
		list := []conflict.ConflictFile{reloaded}
		conflict.AnnotateUnityAssets(list, unitySt)
		item.File = list[0]
	}
	item.Resolved = false
	item.Strategy = ""
	return nil
}

func cliStrategyLabel(strategy string) string {
	switch strategy {
	case "ours":
		return "保留本地(Ours)"
	case "theirs":
		return "保留传入(Theirs)"
	case "delete":
		return "已删除"
	case "ai":
		return "AI 合并"
	case "unity":
		return "Unity 合并"
	default:
		return "手动应用"
	}
}

func printCLIConflictTable(items []*cliConflictItem, meta gitutil.ConflictContextMeta, unitySt unity.Status) {
	unresolved := 0
	for _, it := range items {
		if !it.Resolved {
			unresolved++
		}
	}
	line := ui.Dim("────────────────────────────────────────────────────────────────────")
	fmt.Fprintf(os.Stderr, "\n%s 冲突文件清单（操作: %s | 未解决 %d / 共 %d）\n",
		ui.Cyan("冲突解决:"), ui.Bold(string(meta.Operation)), unresolved, len(items))
	if meta.OursHead != "" || meta.TheirsHead != "" {
		fmt.Fprintf(os.Stderr, "%s 本地(Ours): %s  |  传入(Theirs): %s\n",
			ui.Dim("分支状态:"), defaultDisplay(meta.OursHead, meta.Branch), defaultDisplay(meta.TheirsHead, meta.TheirsLabel))
	}
	fmt.Fprintln(os.Stderr, line)
	for i, it := range items {
		cf := it.File
		var stateTag string
		if it.Resolved {
			stateTag = ui.Green(fmt.Sprintf("[已解决: %s]", cliStrategyLabel(it.Strategy)))
		} else {
			stateTag = ui.Yellow("[未解决]")
		}
		var detail string
		if cf.IsBinary {
			detail = "二进制"
		} else if cf.IsDeleteMod && len(cf.Hunks) == 0 {
			if !cf.HasOurs && cf.HasTheirs {
				detail = "本地删除 / 传入修改"
			} else if cf.HasOurs && !cf.HasTheirs {
				detail = "本地修改 / 传入删除"
			} else {
				detail = "删除/修改冲突"
			}
		} else {
			detail = fmt.Sprintf("%d 处冲突", len(cf.Hunks))
		}
		if cf.IsUnityAsset {
			detail += " · " + cf.UnityAssetLabel
		}
		fmt.Fprintf(os.Stderr, "  %s  %-22s %s  %s  %s\n",
			ui.Bold(fmt.Sprintf("#%d", i+1)),
			stateTag,
			ui.Red(cf.StatusCode),
			cf.Path,
			ui.Dim("("+detail+")"),
		)
	}
	fmt.Fprintln(os.Stderr, line)
	unityHint := ""
	if unitySt.IsUnityProject && unitySt.Ready {
		unityHint = "  " + ui.Cyan("[u 编号] Unity合并")
	}
	if unresolved > 0 {
		fmt.Fprintf(os.Stderr, "%s %s  %s  %s  %s%s  %s  %s  %s\n",
			ui.Bold("指令:"),
			ui.Green("[编号/Enter] 逐文件选择"),
			ui.Cyan("[o 编号|all] 保留本地"),
			ui.Cyan("[t 编号|all] 保留传入"),
			ui.Cyan("[a 编号] AI合并"),
			unityHint,
			ui.Cyan("[d 编号] 删除"),
			ui.Yellow("[r 编号|all] 撤销"),
			ui.Yellow("[q] 退出"),
		)
	} else {
		fmt.Fprintf(os.Stderr, "%s %s  %s  %s\n",
			ui.Bold("已全部解决:"),
			ui.Green("[Enter/f] 完成收尾"),
			ui.Yellow("[r 编号|all] 撤销重选"),
			ui.Yellow("[q] 退出"),
		)
	}
}

func runResolveWorkflowInteractive(
	ctx context.Context,
	repo *gitutil.Repo,
	cfg config.Config,
	unitySt unity.Status,
	meta gitutil.ConflictContextMeta,
	targets []conflict.ConflictFile,
	ensureLLMClient func() (*llm.Client, error),
) error {
	reader := bufio.NewReader(os.Stdin)
	items := captureCLIConflictItems(repo, targets)

	for {
		printCLIConflictTable(items, meta, unitySt)
		input, perr := promptLine(reader, os.Stderr, "> ")
		if perr != nil {
			if errors.Is(perr, io.EOF) {
				return nil
			}
			return perr
		}

		act, aerr := parseCLIConflictAction(input, len(items))
		if aerr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Yellow("提示:"), aerr)
			continue
		}

		switch act.Kind {
		case "quit":
			fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
			return nil

		case "finish":
			remaining, _ := repo.ConflictFilePaths()
			if len(remaining) > 0 {
				fmt.Fprintf(os.Stderr, "%s 仍有 %d 个冲突文件未解决，请先处理全部冲突。\n", ui.Yellow("提示:"), len(remaining))
				continue
			}
			if meta.Operation != gitutil.ConflictOpNone && meta.Operation != gitutil.ConflictOpManual {
				return promptFinishConflictOp(repo, meta, reader)
			}
			fmt.Fprintln(os.Stderr, ui.Green("✔ 所有冲突文件已解决并暂存。"))
			return nil

		case "next":
			nextIdx := -1
			for i, it := range items {
				if !it.Resolved {
					nextIdx = i
					break
				}
			}
			if nextIdx < 0 {
				if meta.Operation != gitutil.ConflictOpNone && meta.Operation != gitutil.ConflictOpManual {
					return promptFinishConflictOp(repo, meta, reader)
				}
				fmt.Fprintln(os.Stderr, ui.Green("✔ 所有冲突文件已解决并暂存。"))
				return nil
			}
			quit, herr := handleSingleFileMenuCLI(ctx, repo, cfg, unitySt, meta, items[nextIdx], ensureLLMClient, reader)
			if herr != nil {
				return herr
			}
			if quit {
				return nil
			}

		case "select":
			it := items[act.Indices[0]]
			if it.Resolved {
				fmt.Fprintf(os.Stderr, "%s #%d %s 已通过「%s」解决。如需重选，请先输入 `r %d` 撤销。\n",
					ui.Yellow("提示:"), act.Indices[0]+1, it.File.Path, cliStrategyLabel(it.Strategy), act.Indices[0]+1)
				continue
			}
			quit, herr := handleSingleFileMenuCLI(ctx, repo, cfg, unitySt, meta, it, ensureLLMClient, reader)
			if herr != nil {
				return herr
			}
			if quit {
				return nil
			}

		case "ours", "theirs", "delete":
			idxs := resolveTargetIndices(items, act, false)
			if len(idxs) == 0 {
				fmt.Fprintln(os.Stderr, ui.Yellow("没有匹配的可处理未解决文件。"))
				continue
			}
			for _, i := range idxs {
				it := items[i]
				if err := repo.CheckoutConflictSide(it.File.Path, act.Kind); err != nil {
					fmt.Fprintf(os.Stderr, "%s #%d %s 失败: %v\n", ui.Red("错误:"), i+1, it.File.Path, err)
					continue
				}
				it.Resolved = true
				it.Strategy = act.Kind
				fmt.Fprintf(os.Stderr, "%s #%d %s -> %s\n", ui.Green("✔"), i+1, it.File.Path, cliStrategyLabel(act.Kind))
			}

		case "undo":
			idxs := resolveTargetIndices(items, act, true)
			if len(idxs) == 0 {
				fmt.Fprintln(os.Stderr, ui.Yellow("没有可撤销的已解决文件。"))
				continue
			}
			for _, i := range idxs {
				it := items[i]
				if err := restoreCLIConflictItem(repo, unitySt, it); err != nil {
					fmt.Fprintf(os.Stderr, "%s 撤销 #%d %s 失败: %v\n", ui.Red("错误:"), i+1, it.File.Path, err)
					continue
				}
				fmt.Fprintf(os.Stderr, "%s 已撤销 #%d %s，恢复为未解决冲突态。\n", ui.Cyan("↺"), i+1, it.File.Path)
			}

		case "ai":
			idxs := resolveTargetIndices(items, act, false)
			if len(idxs) == 0 {
				fmt.Fprintln(os.Stderr, ui.Yellow("没有匹配的可处理未解决文件。"))
				continue
			}
			for _, i := range idxs {
				quit, err := runSingleFileAIResolveCLI(ctx, repo, cfg, meta, items[i], cfg.ExtraPrompt, ensureLLMClient, reader)
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s #%d %s AI 处理失败: %v\n", ui.Red("错误:"), i+1, items[i].File.Path, err)
				}
				if quit {
					return nil
				}
			}

		case "unity":
			idxs := resolveTargetIndices(items, act, false)
			if len(idxs) == 0 {
				fmt.Fprintln(os.Stderr, ui.Yellow("没有匹配的可处理未解决文件。"))
				continue
			}
			for _, i := range idxs {
				quit, err := runSingleFileUnityResolveCLI(ctx, repo, cfg, unitySt, meta, items[i], ensureLLMClient, reader)
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s #%d %s Unity 处理失败: %v\n", ui.Red("错误:"), i+1, items[i].File.Path, err)
				}
				if quit {
					return nil
				}
			}
		}
	}
}

func resolveTargetIndices(items []*cliConflictItem, act cliConflictAction, wantResolved bool) []int {
	if act.All {
		var out []int
		for i, it := range items {
			if it.Resolved == wantResolved {
				out = append(out, i)
			}
		}
		return out
	}
	var out []int
	for _, idx := range act.Indices {
		if idx < 0 || idx >= len(items) {
			continue
		}
		if items[idx].Resolved == wantResolved {
			out = append(out, idx)
		}
	}
	return out
}

func handleSingleFileMenuCLI(
	ctx context.Context,
	repo *gitutil.Repo,
	cfg config.Config,
	unitySt unity.Status,
	meta gitutil.ConflictContextMeta,
	item *cliConflictItem,
	ensureLLMClient func() (*llm.Client, error),
	reader *bufio.Reader,
) (bool, error) {
	cf := item.File
	isSpecial := cf.IsBinary || (cf.IsDeleteMod && len(cf.Hunks) == 0)
	assetHint := ""
	if cf.IsUnityAsset {
		assetHint = " [" + cf.UnityAssetLabel + "]"
	}
	fmt.Fprintf(os.Stderr, "\n%s %s (%s)%s\n", ui.Bold("▶"), ui.Yellow(cf.Path), cf.StatusCode, ui.Cyan(assetHint))

	oursLabel := "[o] 保留本地(Ours)"
	if cf.IsDeleteMod && !cf.HasOurs {
		oursLabel = "[o] 保留本地(删除)"
	}
	theirsLabel := "[t] 保留传入(Theirs)"
	if cf.IsDeleteMod && !cf.HasTheirs {
		theirsLabel = "[t] 保留传入(删除)"
	}

	var optsText []string
	optsText = append(optsText, ui.Cyan(oursLabel), ui.Cyan(theirsLabel))
	if !isSpecial {
		if cf.IsUnityAsset && unitySt.Ready {
			optsText = append(optsText, ui.Cyan("[u] Unity智能合并"))
		}
		optsText = append(optsText, ui.Green("[a] AI智能合并"), ui.Cyan("[e] 编辑器修改"))
	}
	if cf.IsDeleteMod || cf.IsBinary {
		optsText = append(optsText, ui.Red("[d] 删除"))
	}
	optsText = append(optsText, ui.Yellow("[s] 返回列表"), ui.Yellow("[q] 退出"))
	fmt.Fprintf(os.Stderr, "%s %s\n", ui.Bold("请选择此文件的处理方式:"), strings.Join(optsText, "  "))

	choice, err := promptLine(reader, os.Stderr, "> ")
	if err != nil {
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		return false, err
	}

	switch strings.ToLower(strings.TrimSpace(choice)) {
	case "o", "ours":
		if err := repo.CheckoutConflictSide(cf.Path, "ours"); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
			return false, nil
		}
		item.Resolved = true
		item.Strategy = "ours"
		fmt.Fprintf(os.Stderr, "%s 已采用本地版本并暂存 %s\n", ui.Green("✔"), cf.Path)
		return false, nil

	case "t", "theirs":
		if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
			return false, nil
		}
		item.Resolved = true
		item.Strategy = "theirs"
		fmt.Fprintf(os.Stderr, "%s 已采用远端版本并暂存 %s\n", ui.Green("✔"), cf.Path)
		return false, nil

	case "d", "delete":
		if err := repo.CheckoutConflictSide(cf.Path, "delete"); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
			return false, nil
		}
		item.Resolved = true
		item.Strategy = "delete"
		fmt.Fprintf(os.Stderr, "%s 已删除冲突文件 %s\n", ui.Green("✔"), cf.Path)
		return false, nil

	case "u", "unity":
		if isSpecial || !cf.IsUnityAsset {
			fmt.Fprintln(os.Stderr, ui.Yellow("该文件不是可语义合并的 Unity YAML 资产。"))
			return false, nil
		}
		return runSingleFileUnityResolveCLI(ctx, repo, cfg, unitySt, meta, item, ensureLLMClient, reader)

	case "a", "ai":
		if isSpecial {
			fmt.Fprintln(os.Stderr, ui.Yellow("二进制或删除/修改冲突不支持 AI 文本合并，请选择 [o] / [t] / [d]。"))
			return false, nil
		}
		return runSingleFileAIResolveCLI(ctx, repo, cfg, meta, item, cfg.ExtraPrompt, ensureLLMClient, reader)

	case "e", "edit":
		if isSpecial {
			fmt.Fprintln(os.Stderr, ui.Yellow("该冲突类型不支持文本编辑。"))
			return false, nil
		}
		edited, eerr := ui.EditText(cf.RawContent, gitutil.CoreEditor())
		if eerr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("编辑失败:"), eerr)
			return false, nil
		}
		if strings.TrimSpace(edited) == "" {
			fmt.Fprintln(os.Stderr, ui.Dim("未保存内容，已返回列表。"))
			return false, nil
		}
		if err := conflict.WriteAndStageResolved(repo, cf.Path, edited, cf.EOL, cf.TrailingNL, true); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("写入被阻止:"), err)
			return false, nil
		}
		item.Resolved = true
		item.Strategy = "manual"
		fmt.Fprintf(os.Stderr, "%s 已写入编辑结果并暂存 %s\n", ui.Green("✔"), cf.Path)
		return false, nil

	case "q", "quit":
		fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
		return true, nil

	default:
		return false, nil
	}
}

func runSingleFileUnityResolveCLI(
	ctx context.Context,
	repo *gitutil.Repo,
	cfg config.Config,
	unitySt unity.Status,
	meta gitutil.ConflictContextMeta,
	item *cliConflictItem,
	ensureLLMClient func() (*llm.Client, error),
	reader *bufio.Reader,
) (bool, error) {
	cf := item.File
	if !cf.IsUnityAsset {
		fmt.Fprintf(os.Stderr, "%s %s 不是 Unity YAML 资产。\n", ui.Yellow("提示:"), cf.Path)
		return false, nil
	}
	if !unitySt.Ready {
		fmt.Fprintf(os.Stderr, "%s UnityYAMLMerge 尚未配置就绪，请先运行 `gix unity setup` 或查看 `gix unity status`。\n", ui.Yellow("警告:"))
		return false, nil
	}
	spU := ui.StartSpinner(fmt.Sprintf("正在使用 UnityYAMLMerge 语义合并 %s...", cf.Path))
	mres, uerr := unity.ResolveAsset(ctx, repo, unitySt, cf.Path)
	spU.Stop()
	if uerr != nil {
		return false, uerr
	}
	if mres.Clean {
		if werr := conflict.WriteAndStageResolved(repo, cf.Path, mres.MergedContent, cf.EOL, cf.TrailingNL, true); werr != nil {
			return false, werr
		}
		item.Resolved = true
		item.Strategy = "unity"
		fmt.Fprintf(os.Stderr, "%s [UnityYAMLMerge] %s（已写入并暂存，可输入 r 撤销）\n", ui.Green("✔"), mres.Explanation)
		return false, nil
	}
	extraPrompt := cfg.ExtraPrompt
	fmt.Fprintf(os.Stderr, "%s [UnityYAMLMerge] %s\n", ui.Yellow("真冲突:"), mres.Explanation)
	if mres.SemanticExplain != "" {
		fmt.Fprintf(os.Stderr, "%s\n%s\n", ui.Cyan("Unity 对象/组件级变更说明:"), mres.SemanticExplain)
		extraPrompt = strings.TrimSpace(extraPrompt + "\n\n注意：当前文件是 " + cf.UnityAssetLabel + "（Unity YAML），请保持 fileID/guid 引用完整。\nUnity 对象/组件级冲突说明：\n" + mres.SemanticExplain)
	}
	ans, perr := promptLine(reader, os.Stderr, "请选择后续处理: [a] 转 AI 辅助解决 / [o] 本地(Ours) / [t] 远端(Theirs) / [s] 返回列表 / [q] 退出: ")
	if perr != nil {
		if errors.Is(perr, io.EOF) {
			return true, nil
		}
		return false, perr
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "o", "ours":
		if err := repo.CheckoutConflictSide(cf.Path, "ours"); err != nil {
			return false, err
		}
		item.Resolved = true
		item.Strategy = "ours"
		fmt.Fprintf(os.Stderr, "%s 已采用本地版本并暂存 %s\n", ui.Green("✔"), cf.Path)
		return false, nil
	case "t", "theirs":
		if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
			return false, err
		}
		item.Resolved = true
		item.Strategy = "theirs"
		fmt.Fprintf(os.Stderr, "%s 已采用远端版本并暂存 %s\n", ui.Green("✔"), cf.Path)
		return false, nil
	case "q", "quit":
		fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
		return true, nil
	case "a", "ai":
		return runSingleFileAIResolveCLI(ctx, repo, cfg, meta, item, extraPrompt, ensureLLMClient, reader)
	default:
		return false, nil
	}
}

func runSingleFileAIResolveCLI(
	ctx context.Context,
	repo *gitutil.Repo,
	cfg config.Config,
	meta gitutil.ConflictContextMeta,
	item *cliConflictItem,
	extraPrompt string,
	ensureLLMClient func() (*llm.Client, error),
	reader *bufio.Reader,
) (bool, error) {
	cf := item.File
	if cf.IsBinary || (cf.IsDeleteMod && len(cf.Hunks) == 0) {
		return false, errors.New("二进制或删除/修改冲突不支持 AI 文本合并")
	}
	llmClient, cerr := ensureLLMClient()
	if cerr != nil {
		return false, cerr
	}
	resolveOpts := conflict.ResolveOptions{
		Language:         cfg.Language,
		ExtraPrompt:      extraPrompt,
		MaxFullFileRunes: cfg.MaxDiffChars,
	}
	sp := ui.StartSpinner(fmt.Sprintf("正在调用大模型分析并解决 %s (%d 处冲突)...", cf.Path, len(cf.Hunks)))
	outcome, rerr := conflict.ResolveFileWithAI(ctx, llmClient, cf, meta, resolveOpts)
	sp.Stop()
	if rerr != nil {
		return false, rerr
	}

	for {
		printConflictOutcomeCLI(outcome)
		fmt.Fprintf(os.Stderr, "%s %s  %s  %s  %s  %s  %s  %s\n",
			ui.Bold("请选择:"),
			ui.Green("[Enter/a] 应用并暂存"),
			ui.Cyan("[f] 提要求重写"),
			ui.Cyan("[o] 采用本地"),
			ui.Cyan("[t] 采用远端"),
			ui.Cyan("[e] 编辑器修改"),
			ui.Yellow("[s] 返回列表"),
			ui.Yellow("[q] 退出"),
		)
		choice, perr := promptLine(reader, os.Stderr, "> ")
		if perr != nil {
			if errors.Is(perr, io.EOF) {
				return true, nil
			}
			return false, perr
		}

		switch strings.ToLower(strings.TrimSpace(choice)) {
		case "", "a", "y", "yes", "apply":
			if err := conflict.WriteAndStageResolved(repo, cf.Path, outcome.ResolvedContent, cf.EOL, cf.TrailingNL, true); err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("写入被阻止:"), err)
				continue
			}
			item.Resolved = true
			item.Strategy = "ai"
			fmt.Fprintf(os.Stderr, "%s 已写入并暂存 %s\n", ui.Green("✔"), cf.Path)
			return false, nil

		case "f", "feedback":
			fb, ferr := promptLine(reader, os.Stderr, "请输入需要大模型调整的要求: ")
			if ferr != nil {
				return false, ferr
			}
			fb = strings.TrimSpace(fb)
			if fb == "" {
				continue
			}
			sp2 := ui.StartSpinner("正在按要求重新合并...")
			nextOut, nerr := conflict.ResolveFileWithAI(ctx, llmClient, cf, meta, conflict.ResolveOptions{
				Language:         cfg.Language,
				ExtraPrompt:      extraPrompt,
				MaxFullFileRunes: cfg.MaxDiffChars,
				Feedback:         fb,
				PreviousContent:  outcome.ResolvedContent,
				PreviousExplain:  outcome.Explanation,
			})
			sp2.Stop()
			if nerr != nil {
				fmt.Fprintf(os.Stderr, "%s 重写失败: %v\n", ui.Red("错误:"), nerr)
				continue
			}
			outcome = nextOut

		case "o", "ours":
			if err := repo.CheckoutConflictSide(cf.Path, "ours"); err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
				continue
			}
			item.Resolved = true
			item.Strategy = "ours"
			fmt.Fprintf(os.Stderr, "%s 已采用本地版本并暂存 %s\n", ui.Green("✔"), cf.Path)
			return false, nil

		case "t", "theirs":
			if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
				continue
			}
			item.Resolved = true
			item.Strategy = "theirs"
			fmt.Fprintf(os.Stderr, "%s 已采用远端版本并暂存 %s\n", ui.Green("✔"), cf.Path)
			return false, nil

		case "e", "edit":
			edited, eerr := ui.EditText(outcome.ResolvedContent, gitutil.CoreEditor())
			if eerr != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("编辑失败:"), eerr)
				continue
			}
			if edited != "" {
				outcome.ResolvedContent = edited
				outcome.Diff = conflict.ComputeLineDiff(cf.RawContent, edited, 3)
				outcome.Warning = ""
				if conflict.HasConflictMarkers(edited) {
					outcome.Warning = "编辑结果中仍残留冲突标记"
				}
			}

		case "s", "skip":
			return false, nil

		case "q", "quit":
			fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
			return true, nil

		default:
			fmt.Fprintln(os.Stderr, ui.Yellow("无效选项，请输入 a / f / o / t / e / s / q。"))
		}
	}
}

// runResolveWorkflowAuto 保留显式 --yes / 非交互管道模式下的自动解决流程。
func runResolveWorkflowAuto(
	ctx context.Context,
	repo *gitutil.Repo,
	cfg config.Config,
	unitySt unity.Status,
	meta gitutil.ConflictContextMeta,
	targets []conflict.ConflictFile,
	ensureLLMClient func() (*llm.Client, error),
	autoYes bool,
) error {
	unityTag := ""
	if unitySt.IsUnityProject {
		if unitySt.Ready {
			unityTag = " | Unity Smart Merge: 已就绪"
		} else {
			unityTag = " | Unity Smart Merge: 未配置"
		}
	}
	fmt.Fprintf(os.Stderr, "%s 自动模式检测到 %d 个冲突文件（操作: %s | 模型: %s%s）\n",
		ui.Cyan("冲突解决:"), len(targets), ui.Bold(string(meta.Operation)), ui.Bold(cfg.Model), unityTag)

	for idx, cf := range targets {
		assetHint := ""
		if cf.IsUnityAsset {
			assetHint = " [" + cf.UnityAssetLabel + "]"
		}
		fmt.Fprintf(os.Stderr, "\n%s [%d/%d] %s (%s)%s\n",
			ui.Bold("▶"), idx+1, len(targets), ui.Yellow(cf.Path), cf.StatusCode, ui.Cyan(assetHint))

		if cf.IsBinary || (cf.IsDeleteMod && len(cf.Hunks) == 0) {
			fmt.Fprintf(os.Stderr, "%s %s 属于特殊冲突（%s），自动模式已跳过，请手动确认。\n",
				ui.Yellow("跳过:"), cf.Path, cf.StatusCode)
			continue
		}

		if cf.IsUnityAsset && unitySt.Ready {
			spU := ui.StartSpinner(fmt.Sprintf("正在使用 UnityYAMLMerge 语义合并 %s...", cf.Path))
			mres, uerr := unity.ResolveAsset(ctx, repo, unitySt, cf.Path)
			spU.Stop()
			if uerr != nil {
				fmt.Fprintf(os.Stderr, "%s UnityYAMLMerge 处理失败: %v\n", ui.Yellow("提示:"), uerr)
			} else if mres.Clean {
				if werr := conflict.WriteAndStageResolved(repo, cf.Path, mres.MergedContent, cf.EOL, cf.TrailingNL, true); werr != nil {
					return werr
				}
				fmt.Fprintf(os.Stderr, "%s [UnityYAMLMerge] %s（已自动写入并暂存）\n", ui.Green("✔"), mres.Explanation)
				continue
			} else if mres.HasConflicts {
				fmt.Fprintf(os.Stderr, "%s %s 存在同属性语义冲突，自动模式已跳过，请在终端交互或 GUI 中确认。\n", ui.Yellow("跳过:"), cf.Path)
				continue
			}
		}

		llmClient, cerr := ensureLLMClient()
		if cerr != nil {
			return cerr
		}
		sp := ui.StartSpinner(fmt.Sprintf("正在调用大模型分析并解决 %s (%d 处冲突)...", cf.Path, len(cf.Hunks)))
		outcome, rerr := conflict.ResolveFileWithAI(ctx, llmClient, cf, meta, conflict.ResolveOptions{
			Language:         cfg.Language,
			ExtraPrompt:      cfg.ExtraPrompt,
			MaxFullFileRunes: cfg.MaxDiffChars,
		})
		sp.Stop()
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "%s AI 解决 %s 失败: %v\n", ui.Red("错误:"), cf.Path, rerr)
			continue
		}
		if outcome.Warning != "" {
			fmt.Fprintf(os.Stderr, "%s %s: %s（已跳过写入）\n", ui.Yellow("警告:"), cf.Path, outcome.Warning)
			continue
		}
		if err := conflict.WriteAndStageResolved(repo, cf.Path, outcome.ResolvedContent, cf.EOL, cf.TrailingNL, true); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%s 已自动应用并暂存: %s\n", ui.Green("✔"), cf.Path)
	}

	remaining, _ := repo.ConflictFilePaths()
	if autoYes && len(remaining) == 0 && meta.Operation != gitutil.ConflictOpNone && meta.Operation != gitutil.ConflictOpManual {
		out, hasMore, cerr := repo.ContinueOperation(ctx, "")
		if cerr != nil {
			return cerr
		}
		if out != "" {
			fmt.Fprintln(os.Stderr, ui.Dim(out))
		}
		if hasMore {
			fmt.Fprintln(os.Stderr, ui.Yellow("检测到下一轮变基冲突，请再次运行 `gix resolve`。"))
		} else {
			fmt.Fprintln(os.Stderr, ui.Green("✔ 已自动完成冲突收尾操作！"))
		}
	}
	return nil
}

func promptFinishConflictOp(repo *gitutil.Repo, meta gitutil.ConflictContextMeta, reader *bufio.Reader) error {
	actionHint := "完成合并提交 (git commit --no-edit)"
	if meta.Operation == gitutil.ConflictOpRebase {
		actionHint = "继续变基 (git rebase --continue)"
	} else if meta.Operation == gitutil.ConflictOpCherryPick {
		actionHint = "继续 Cherry-pick (git cherry-pick --continue)"
	}
	ans, err := promptLine(reader, os.Stderr, fmt.Sprintf("\n所有冲突已解决！是否立即%s？[Y/n]: ", actionHint))
	if err != nil {
		return nil
	}
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans != "" && ans != "y" && ans != "yes" {
		return nil
	}
	out, hasMore, cerr := repo.ContinueOperation(context.Background(), "")
	if cerr != nil {
		return cerr
	}
	if out != "" {
		fmt.Fprintln(os.Stderr, ui.Dim(out))
	}
	if hasMore {
		fmt.Fprintln(os.Stderr, ui.Yellow("下一轮提交出现新冲突，将继续进入解决流程..."))
		return runResolveWorkflow(repo, resolveCLIOptions{})
	}
	fmt.Fprintln(os.Stderr, ui.Green("✔ 合并/变基已顺利完成！"))
	return nil
}

func printConflictOutcomeCLI(out conflict.ResolveOutcome) {
	line := ui.Dim("────────────────────────────────────────────────────────────")
	fmt.Fprintln(os.Stderr, line)
	fmt.Fprintf(os.Stderr, "%s %s\n", ui.Cyan("AI 合并思路:"), out.Explanation)
	if out.Warning != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.Red("安全告警:"), out.Warning)
	}
	if len(out.Diff) > 0 {
		fmt.Fprintln(os.Stderr, ui.Bold("\n差异预览:"))
		for _, dl := range out.Diff {
			switch dl.Type {
			case "sep":
				fmt.Fprintln(os.Stderr, ui.Cyan(dl.Text))
			case "add":
				fmt.Fprintln(os.Stderr, ui.Green("+"+dl.Text))
			case "del":
				fmt.Fprintln(os.Stderr, ui.Red("-"+dl.Text))
			default:
				fmt.Fprintln(os.Stderr, ui.Dim(" "+dl.Text))
			}
		}
	}
	if out.TotalTokens > 0 {
		fmt.Fprintf(os.Stderr, "\n%s\n", ui.Dim(fmt.Sprintf("模式: %s | Token: %d", out.Mode, out.TotalTokens)))
	}
	fmt.Fprintln(os.Stderr, line)
}

func filterConflictTargets(all []conflict.ConflictFile, wanted []string) []conflict.ConflictFile {
	if len(wanted) == 0 {
		return all
	}
	set := make(map[string]bool, len(wanted))
	for _, w := range wanted {
		set[filepath.ToSlash(filepath.Clean(w))] = true
	}
	var out []conflict.ConflictFile
	for _, f := range all {
		if set[filepath.ToSlash(f.Path)] {
			out = append(out, f)
		}
	}
	return out
}

// runUnityCommand 检测 Unity 工程状态或通过 Unity CLI 一键配置 UnityYAMLMerge 智能合并。
func runUnityCommand(args []string) error {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	if sub == "help" || (len(args) > 0 && (args[0] == "-h" || args[0] == "--help")) {
		fmt.Println(`用法: gix unity <子命令>

子命令:
  status                    探测当前仓库是否为 Unity 工程并检查 Smart Merge (UnityYAMLMerge) 配置状态
  setup [--no-fix-settings] 当已启用 Unity CLI 时，一键配置仓库局部 Smart Merge 及 ProjectSettings`)
		return nil
	}

	repo, err := gitutil.OpenRepo("")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	switch sub {
	case "status":
		st := unity.Detect(ctx, repo)
		if !st.IsUnityProject {
			fmt.Println("当前 Git 仓库未检测到 Unity 工程（需包含 Assets 与 ProjectSettings 目录）。")
			return nil
		}
		printUnityStatusCLI(st)
		return nil

	case "setup":
		fs := flag.NewFlagSet("gix unity setup", flag.ContinueOnError)
		var noFixSettings bool
		fs.BoolVar(&noFixSettings, "no-fix-settings", false, "跳过自动修复 ProjectSettings（Force Text / Visible Meta Files）")
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}

		st := unity.Detect(ctx, repo)
		if !st.IsUnityProject {
			return errors.New("当前仓库未检测到 Unity 工程目录")
		}
		if !st.CLIInstalled {
			fmt.Fprintf(os.Stderr, "%s 未检测到 Unity CLI (unity)，无法自动执行一键设置。\n\n", ui.Yellow("提示:"))
			printUnityManualGuideCLI(st)
			return nil
		}

		sp := ui.StartSpinner("正在通过 Unity CLI 一键配置仓库局部 UnityYAMLMerge...")
		res, serr := unity.SetupWithCLI(ctx, repo, unity.SetupOptions{
			FixProjectSettings: !noFixSettings,
		})
		sp.Stop()
		if serr != nil {
			return serr
		}
		for _, step := range res.Steps {
			mark := ui.Green("✔")
			if !step.OK {
				mark = ui.Yellow("!")
			}
			fmt.Printf("%s %s: %s\n", mark, ui.Bold(step.Name), step.Detail)
			if step.Warning != "" {
				fmt.Printf("  %s %s\n", ui.Yellow("注意:"), step.Warning)
			}
		}
		if res.OK {
			fmt.Printf("\n%s Unity 智能合并已配置就绪！解决 .unity / .prefab 冲突时将自动走 UnityYAMLMerge 流程。\n", ui.Green("✔"))
		} else {
			fmt.Printf("\n%s 部分检查项仍需关注，可运行 `gix unity status` 查看详情。\n", ui.Yellow("提示:"))
		}
		return nil

	default:
		return fmt.Errorf("未知 unity 子命令 %q（支持: status, setup）", sub)
	}
}

func printUnityStatusCLI(st unity.Status) {
	stateLabel := ui.Yellow("待配置")
	if st.Ready {
		stateLabel = ui.Green("已就绪")
	}
	fmt.Printf("Unity 工程状态: %s\n", stateLabel)
	fmt.Printf("  工程目录:       %s\n", st.ProjectRelPath)
	fmt.Printf("  Unity 版本:     %s\n", defaultDisplay(st.EditorVersion, "未知"))
	if st.CLIInstalled {
		fmt.Printf("  Unity CLI:      %s (%s)\n", ui.Green("已启用"), defaultDisplay(st.CLIVersion, st.CLIPath))
	} else {
		fmt.Printf("  Unity CLI:      %s\n", ui.Yellow("未安装"))
	}
	fmt.Printf("  UnityYAMLMerge: %s\n", defaultDisplay(st.YAMLMergePath, "未找到"))
	fmt.Println("\n配置体检清单:")
	for _, c := range st.Checks {
		mark := ui.Green("✔")
		if !c.OK {
			mark = ui.Yellow("!")
		}
		fmt.Printf("  %s %s — %s\n", mark, c.Label, c.Detail)
		if c.Warning != "" {
			fmt.Printf("    %s %s\n", ui.Dim("提示:"), c.Warning)
		}
	}
	if !st.Ready {
		fmt.Println()
		if st.CLIInstalled {
			fmt.Printf("检测到 Unity CLI 可用，运行 %s 即可一键完成全部配置。\n", ui.Cyan("gix unity setup"))
		} else {
			printUnityManualGuideCLI(st)
		}
	}
}

func printUnityManualGuideCLI(st unity.Status) {
	g := st.ManualGuide
	fmt.Println(ui.Bold("推荐：安装 Unity CLI 后运行 `gix unity setup` 一键配置："))
	fmt.Printf("  %s\n\n", ui.Cyan(g.InstallCLICommand))
	fmt.Println(ui.Bold("或按以下步骤手动配置（仓库局部生效）："))
	fmt.Println("  1) Unity 中开启 Edit > Project Settings > Editor > Asset Serialization = Force Text")
	fmt.Println("     并开启 Edit > Project Settings > Version Control > Mode = Visible Meta Files")
	fmt.Println("  2) 在仓库根目录 .gitattributes 中添加：")
	for _, line := range strings.Split(g.GitAttributesText, "\n") {
		fmt.Printf("     %s\n", line)
	}
	fmt.Println("  3) 在仓库 .git/config 中添加：")
	for _, line := range strings.Split(g.GitConfigText, "\n") {
		fmt.Printf("     %s\n", line)
	}
	fmt.Printf("\n%s\n", ui.Dim(g.Note))
}

func defaultDisplay(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}

// runMenuCommand 管理 Windows 资源管理器单入口右键菜单「Gix Git 助手」。
func runMenuCommand(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(`用法: gix menu <子命令>

子命令:
  install [--exe <路径>]   注册 Windows 资源管理器右键菜单「Gix Git 助手」（免管理员权限）
  uninstall                卸载 Windows 资源管理器右键菜单
  status                   查看当前右键菜单安装状态`)
		return nil
	}

	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("gix menu install", flag.ContinueOnError)
		var exePath string
		fs.StringVar(&exePath, "exe", "", "指定 gix-gui.exe 路径（默认自动查找同目录）")
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if exePath == "" {
			exePath = locateGUIExe()
		}
		if exePath == "" {
			return errors.New("未在同目录找到 gix-gui.exe，请先运行 `.\\scripts\\install.ps1` 或通过 `--exe` 指定路径")
		}
		if err := shellmenu.Install(exePath); err != nil {
			return err
		}
		st := shellmenu.Status()
		fmt.Printf("%s 已注册 Windows 右键菜单「%s」（单入口，无二级菜单）\n", ui.Green("✔"), st.MenuLabel)
		fmt.Printf("  启动命令: %s\n", ui.Dim(st.CommandPath))
		fmt.Printf("  提示: %s\n", ui.Dim(st.Hint))
		return nil

	case "uninstall":
		if err := shellmenu.Uninstall(); err != nil {
			return err
		}
		fmt.Printf("%s 已卸载 Windows 右键菜单「Gix Git 助手」。\n", ui.Green("✔"))
		return nil

	case "status":
		st := shellmenu.Status()
		if !st.Supported {
			fmt.Println(st.Hint)
			return nil
		}
		if st.Installed {
			fmt.Printf("%s 右键菜单已安装: %s\n", ui.Green("✔"), st.MenuLabel)
			fmt.Printf("  启动命令: %s\n", st.CommandPath)
			if st.IconPath != "" {
				fmt.Printf("  菜单图标: %s\n", st.IconPath)
			}
		} else {
			fmt.Printf("%s 右键菜单尚未安装（可运行 `gix menu install` 安装）。\n", ui.Yellow("未安装:"))
		}
		fmt.Println(ui.Dim(st.Hint))
		return nil

	default:
		return fmt.Errorf("未知 menu 子命令 %q（支持: install, uninstall, status）", args[0])
	}
}

func locateGUIExe() string {
	self, err := os.Executable()
	if err == nil {
		cand := filepath.Join(filepath.Dir(self), "gix-gui.exe")
		if info, serr := os.Stat(cand); serr == nil && !info.IsDir() {
			return cand
		}
	}
	if p, err := exec.LookPath("gix-gui.exe"); err == nil {
		return p
	}
	return ""
}
