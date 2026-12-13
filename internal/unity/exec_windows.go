//go:build windows

package unity

import (
	"os/exec"
	"syscall"
)

// configureHiddenCmd 在 Windows 上隐藏后台 unity / UnityYAMLMerge 子进程的控制台窗口，避免 GUI 模式下闪黑框。
func configureHiddenCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
	}
}
