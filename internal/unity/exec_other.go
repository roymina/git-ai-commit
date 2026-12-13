//go:build !windows

package unity

import "os/exec"

func configureHiddenCmd(cmd *exec.Cmd) {}
