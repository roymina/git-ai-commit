//go:build !windows

package gui

import (
	"fmt"
	"os/exec"
	"runtime"
)

func LaunchDesktopWindow(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开图形界面失败: %w", err)
	}
	return nil
}
