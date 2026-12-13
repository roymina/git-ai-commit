//go:build windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// LaunchDesktopWindow 优先使用 Microsoft Edge（次选 Chrome）的 --app 独立桌面窗口模式打开本地面板；
// 若均不可用则回退到系统默认浏览器。
func LaunchDesktopWindow(targetURL string) error {
	profileDir := edgeAppProfileDir()
	_ = os.MkdirAll(profileDir, 0o755)

	if browserExe := findAppBrowser(); browserExe != "" {
		args := []string{
			"--app=" + targetURL,
			"--window-size=1280,840",
			"--user-data-dir=" + profileDir,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-features=TranslateUI",
		}
		cmd := exec.Command(browserExe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := cmd.Start(); err == nil {
			return nil
		}
	}

	// 回退：使用系统默认浏览器打开
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开图形界面窗口失败: %w", err)
	}
	return nil
}

func findAppBrowser() string {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, p := range candidates {
		if p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	for _, name := range []string{"msedge.exe", "chrome.exe"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func edgeAppProfileDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "git-ai-commit", "edge-app-profile")
}
