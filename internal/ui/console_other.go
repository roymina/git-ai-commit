//go:build !windows

package ui

import (
	"errors"
	"os"
)

var colorEnabled = false

// InitConsole 在非 Windows 平台上根据终端状态初始化 ANSI 颜色开关。
func InitConsole() {
	if os.Getenv("NO_COLOR") != "" {
		colorEnabled = false
		return
	}
	colorEnabled = IsTerminal(os.Stdout) || IsTerminal(os.Stderr)
}

// IsTerminal 判断给定文件句柄是否为字符设备终端。
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// CopyToClipboard 非 Windows 平台占位实现。
func CopyToClipboard(text string) error {
	return errors.New("当前仅内置了 Windows 原生剪贴板支持")
}
