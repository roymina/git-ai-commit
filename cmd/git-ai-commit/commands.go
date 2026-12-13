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
		ans, rerr := promptLine(reader, os.Stderr, "是否立即调用大模型解决冲突？[Y] 终端解决 / [g] 打开图形界面 / [n] 退出: ")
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

	reader := bufio.NewReader(os.Stdin)

	unityTag := ""
	if unitySt.IsUnityProject {
		if unitySt.Ready {
			unityTag = " | Unity Smart Merge: 已就绪"
		} else {
			unityTag = " | Unity Smart Merge: 未配置"
		}
	}
	fmt.Fprintf(os.Stderr, "%s 检测到 %d 个冲突文件（操作: %s | 模型: %s%s）\n",
		ui.Cyan("冲突解决:"), len(targets), ui.Bold(string(meta.Operation)), ui.Bold(cfg.Model), unityTag)

	for idx, cf := range targets {
		assetHint := ""
		if cf.IsUnityAsset {
			assetHint = " [" + cf.UnityAssetLabel + "]"
		}
		fmt.Fprintf(os.Stderr, "\n%s [%d/%d] %s (%s)%s\n",
			ui.Bold("▶"), idx+1, len(targets), ui.Yellow(cf.Path), cf.StatusCode, ui.Cyan(assetHint))

		// 二进制或删除/修改冲突单独引导
		if cf.IsBinary || (cf.IsDeleteMod && len(cf.Hunks) == 0) {
			if opts.autoYes || !ui.IsTerminal(os.Stdin) {
				fmt.Fprintf(os.Stderr, "%s %s 属于特殊冲突（%s），自动模式已跳过，请手动确认。\n",
					ui.Yellow("跳过:"), cf.Path, cf.StatusCode)
				continue
			}
			ans, perr := promptLine(reader, os.Stderr, "请选择处理方式: [o] 本地(Ours) / [t] 远端(Theirs) / [d] 删除 / [s] 跳过: ")
			if perr != nil {
				return perr
			}
			switch strings.ToLower(strings.TrimSpace(ans)) {
			case "o", "ours":
				if err := repo.CheckoutConflictSide(cf.Path, "ours"); err != nil {
					return err
				}
				fmt.Fprintln(os.Stderr, ui.Green("✔ 已采用本地版本并暂存。"))
			case "t", "theirs":
				if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
					return err
				}
				fmt.Fprintln(os.Stderr, ui.Green("✔ 已采用远端版本并暂存。"))
			case "d", "delete":
				if err := repo.CheckoutConflictSide(cf.Path, "delete"); err != nil {
					return err
				}
				fmt.Fprintln(os.Stderr, ui.Green("✔ 已删除冲突文件。"))
			default:
				fmt.Fprintln(os.Stderr, ui.Dim("已跳过该文件。"))
			}
			continue
		}

		// Unity 资产自动路由：已配置就绪时优先走 UnityYAMLMerge 语义合并（干净合并直接自动应用并暂存）
		extraPrompt := cfg.ExtraPrompt
		if cf.IsUnityAsset {
			if unitySt.Ready {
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
					fmt.Fprintf(os.Stderr, "%s [UnityYAMLMerge] %s\n", ui.Yellow("真冲突:"), mres.Explanation)
					if mres.SemanticExplain != "" {
						fmt.Fprintf(os.Stderr, "%s\n%s\n", ui.Cyan("Unity 对象/组件级变更说明:"), mres.SemanticExplain)
						extraPrompt = strings.TrimSpace(extraPrompt + "\n\n注意：当前文件是 " + cf.UnityAssetLabel + "（Unity YAML），请保持 fileID/guid 引用完整。\nUnity 对象/组件级冲突说明：\n" + mres.SemanticExplain)
					}
					if opts.autoYes || !ui.IsTerminal(os.Stdin) {
						fmt.Fprintf(os.Stderr, "%s %s 存在同属性语义冲突，自动模式已跳过，请在终端交互或 GUI 中确认。\n", ui.Yellow("跳过:"), cf.Path)
						continue
					}
					ans, perr := promptLine(reader, os.Stderr, "请选择后续处理: [a] 转 AI 辅助解决 / [o] 本地(Ours) / [t] 远端(Theirs) / [s] 跳过 / [q] 退出: ")
					if perr != nil {
						if errors.Is(perr, io.EOF) {
							return nil
						}
						return perr
					}
					switch strings.ToLower(strings.TrimSpace(ans)) {
					case "o", "ours":
						if err := repo.CheckoutConflictSide(cf.Path, "ours"); err != nil {
							return err
						}
						fmt.Fprintf(os.Stderr, "%s 已采用本地版本并暂存 %s\n", ui.Green("✔"), cf.Path)
						continue
					case "t", "theirs":
						if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
							return err
						}
						fmt.Fprintf(os.Stderr, "%s 已采用远端版本并暂存 %s\n", ui.Green("✔"), cf.Path)
						continue
					case "q", "quit":
						fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
						return nil
					case "", "a", "ai":
						// 继续走下方 AI 辅助解决（已注入 Unity 语义说明）
					default:
						fmt.Fprintln(os.Stderr, ui.Dim("已跳过 "+cf.Path))
						continue
					}
				}
			} else {
				fmt.Fprintf(os.Stderr, "%s 检测到 Unity 资产冲突但 UnityYAMLMerge 尚未配置就绪，建议先运行 `gix unity setup` 或查看 `gix unity status`。\n", ui.Yellow("警告:"))
			}
		}

		llmClient, cerr := ensureLLMClient()
		if cerr != nil {
			return cerr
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
			fmt.Fprintf(os.Stderr, "%s AI 解决 %s 失败: %v\n", ui.Red("错误:"), cf.Path, rerr)
			if opts.autoYes {
				continue
			}
		}

		if opts.autoYes {
			if outcome.Warning != "" {
				fmt.Fprintf(os.Stderr, "%s %s: %s（已跳过写入）\n", ui.Yellow("警告:"), cf.Path, outcome.Warning)
				continue
			}
			if err := conflict.WriteAndStageResolved(repo, cf.Path, outcome.ResolvedContent, cf.EOL, cf.TrailingNL, true); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "%s 已自动应用并暂存: %s\n", ui.Green("✔"), cf.Path)
			continue
		}

		// 交互式确认循环
		for {
			printConflictOutcomeCLI(outcome)
			fmt.Fprintf(os.Stderr, "%s %s  %s  %s  %s  %s  %s  %s\n",
				ui.Bold("请选择:"),
				ui.Green("[Enter/a] 应用并暂存"),
				ui.Cyan("[f] 提要求重写"),
				ui.Cyan("[o] 采用本地"),
				ui.Cyan("[t] 采用远端"),
				ui.Cyan("[e] 编辑器修改"),
				ui.Yellow("[s] 跳过"),
				ui.Yellow("[q] 退出"),
			)
			choice, perr := promptLine(reader, os.Stderr, "> ")
			if perr != nil {
				if errors.Is(perr, io.EOF) {
					return nil
				}
				return perr
			}

			doneFile := false
			switch strings.ToLower(strings.TrimSpace(choice)) {
			case "", "a", "y", "yes", "apply":
				if err := conflict.WriteAndStageResolved(repo, cf.Path, outcome.ResolvedContent, cf.EOL, cf.TrailingNL, true); err != nil {
					fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("写入被阻止:"), err)
					continue
				}
				fmt.Fprintf(os.Stderr, "%s 已写入并暂存 %s\n", ui.Green("✔"), cf.Path)
				doneFile = true

			case "f", "feedback":
				fb, ferr := promptLine(reader, os.Stderr, "请输入需要大模型调整的要求: ")
				if ferr != nil {
					return ferr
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
				fmt.Fprintf(os.Stderr, "%s 已采用本地版本并暂存 %s\n", ui.Green("✔"), cf.Path)
				doneFile = true

			case "t", "theirs":
				if err := repo.CheckoutConflictSide(cf.Path, "theirs"); err != nil {
					fmt.Fprintf(os.Stderr, "%s %v\n", ui.Red("失败:"), err)
					continue
				}
				fmt.Fprintf(os.Stderr, "%s 已采用远端版本并暂存 %s\n", ui.Green("✔"), cf.Path)
				doneFile = true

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
				fmt.Fprintln(os.Stderr, ui.Dim("已跳过 "+cf.Path))
				doneFile = true

			case "q", "quit":
				fmt.Fprintln(os.Stderr, "已退出冲突解决流程。")
				return nil

			default:
				fmt.Fprintln(os.Stderr, ui.Yellow("无效选项，请输入 a / f / o / t / e / s / q。"))
			}

			if doneFile {
				break
			}
		}
	}

	// 检查是否全部解决并引导收尾
	remaining, _ := repo.ConflictFilePaths()
	if len(remaining) == 0 && meta.Operation != gitutil.ConflictOpNone && meta.Operation != gitutil.ConflictOpManual {
		if opts.autoYes {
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
			return nil
		}
		if ui.IsTerminal(os.Stdin) {
			return promptFinishConflictOp(repo, meta, reader)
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
