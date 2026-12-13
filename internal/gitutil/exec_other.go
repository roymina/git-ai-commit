//go:build !windows

package gitutil

import "os/exec"

func configureHiddenCmd(cmd *exec.Cmd) {}
