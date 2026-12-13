//go:build windows

package ui

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	enableVirtualTerminalProcessing = 0x0004
	cfUnicodeText                   = 13
	gmemMoveable                    = 0x0002
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	user32                 = syscall.NewLazyDLL("user32.dll")
	procGetConsoleMode     = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode     = kernel32.NewProc("SetConsoleMode")
	procGlobalAlloc        = kernel32.NewProc("GlobalAlloc")
	procGlobalLock         = kernel32.NewProc("GlobalLock")
	procGlobalUnlock       = kernel32.NewProc("GlobalUnlock")
	procGlobalFree         = kernel32.NewProc("GlobalFree")
	procRtlMoveMemory      = kernel32.NewProc("RtlMoveMemory")
	procOpenClipboard      = user32.NewProc("OpenClipboard")
	procCloseClipboard     = user32.NewProc("CloseClipboard")
	procEmptyClipboard     = user32.NewProc("EmptyClipboard")
	procSetClipboardData   = user32.NewProc("SetClipboardData")
	colorEnabled           = false
)

// InitConsole 在 Windows 控制台上尝试启用 ANSI 转义序列支持。
func InitConsole() {
	if os.Getenv("NO_COLOR") != "" {
		colorEnabled = false
		return
	}
	outOK := enableVT(os.Stdout)
	errOK := enableVT(os.Stderr)
	colorEnabled = outOK || errOK
}

// IsTerminal 判断给定文件句柄是否连接到交互式控制台。
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	r1, _, _ := procGetConsoleMode.Call(f.Fd(), uintptr(unsafe.Pointer(&mode)))
	return r1 != 0
}

func enableVT(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	r1, _, _ := procGetConsoleMode.Call(f.Fd(), uintptr(unsafe.Pointer(&mode)))
	if r1 == 0 {
		return false
	}
	mode |= enableVirtualTerminalProcessing
	r2, _, _ := procSetConsoleMode.Call(f.Fd(), uintptr(mode))
	return r2 != 0
}

// CopyToClipboard 使用 Windows 原生 CF_UNICODETEXT 写入剪贴板，完整支持中文 UTF-16。
func CopyToClipboard(text string) error {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	utf16Data, err := syscall.UTF16FromString(normalized)
	if err != nil {
		return fmt.Errorf("编码剪贴板文本失败: %w", err)
	}

	var opened bool
	for i := 0; i < 5; i++ {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			opened = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !opened {
		return fmt.Errorf("无法打开 Windows 剪贴板（可能正被其他程序占用）")
	}
	defer procCloseClipboard.Call()

	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("清空剪贴板失败: %w", err)
	}

	sizeBytes := uintptr(len(utf16Data) * 2)
	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, sizeBytes)
	if hMem == 0 {
		return fmt.Errorf("分配剪贴板内存失败: %w", err)
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("锁定剪贴板内存失败: %w", err)
	}

	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&utf16Data[0])), sizeBytes)
	procGlobalUnlock.Call(hMem)

	if r, _, err := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("写入剪贴板数据失败: %w", err)
	}
	// SetClipboardData 成功后由系统接管 hMem，不可手动释放。
	return nil
}
