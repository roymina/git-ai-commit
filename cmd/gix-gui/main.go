package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"git-ai-commit/internal/gui"
)

// Version 可在编译时通过 -ldflags "-X main.Version=v0.2.0" 覆盖。
var Version = "0.2.0"

func main() {
	var dir string
	var action string
	flag.StringVar(&dir, "dir", "", "目标 Git 仓库目录路径")
	flag.StringVar(&action, "action", "auto", "初始界面视图: auto / commit / sync / resolve / settings")
	flag.Parse()

	if dir == "" && flag.NArg() > 0 {
		dir = flag.Arg(0)
	}
	dir = sanitizeDirArg(dir)

	exePath, _ := os.Executable()
	srv, err := gui.NewServer(gui.Options{
		Dir:           dir,
		InitialAction: action,
		GUIExePath:    exePath,
		Version:       Version,
	})
	if err != nil {
		reportFatal(err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := srv.StartAndRun(ctx); err != nil {
		reportFatal(err)
		os.Exit(1)
	}
}

// sanitizeDirArg 处理 Windows 资源管理器右键菜单传入根目录（如 "D:\"）时可能导致的尾部引号转义。
func sanitizeDirArg(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"`)
	if len(s) == 2 && s[1] == ':' {
		s += `\`
	}
	if s == "" {
		if cwd, err := os.Getwd(); err == nil {
			return cwd
		}
	}
	return filepath.Clean(s)
}

func reportFatal(err error) {
	if err == nil {
		return
	}
	// 无控制台窗口模式下将致命错误记录到用户数据目录，便于排查
	base := os.Getenv("LOCALAPPDATA")
	if base != "" {
		logDir := filepath.Join(base, "git-ai-commit")
		_ = os.MkdirAll(logDir, 0o755)
		_ = os.WriteFile(filepath.Join(logDir, "gix-gui-error.log"), []byte(err.Error()+"\n"), 0o644)
	}
	fmt.Fprintf(os.Stderr, "gix-gui 启动失败: %v\n", err)
}
