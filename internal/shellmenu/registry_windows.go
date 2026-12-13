//go:build windows

package shellmenu

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	hkeyCurrentUser = uintptr(0x80000001)
	keyRead         = 0x20019
	keyWrite        = 0x20006
	regSZ           = 1

	menuLabel     = "Gix Git 助手"
	bgShellKey    = `Software\Classes\Directory\Background\shell\Gix`
	dirShellKey   = `Software\Classes\Directory\shell\Gix`
	legacyBgKey   = `Software\Classes\Directory\Background\shell\GixMenu`
	legacyDirKey  = `Software\Classes\Directory\shell\GixMenu`
)

var (
	advapi32            = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
	procRegOpenKeyExW   = advapi32.NewProc("RegOpenKeyExW")
	procRegSetValueExW  = advapi32.NewProc("RegSetValueExW")
	procRegQueryValueW  = advapi32.NewProc("RegQueryValueExW")
	procRegDeleteTreeW  = advapi32.NewProc("RegDeleteTreeW")
	procRegCloseKey     = advapi32.NewProc("RegCloseKey")
)

// MenuStatus 描述当前 Windows 右键菜单的注册状态。
type MenuStatus struct {
	Supported   bool   `json:"supported"`
	Installed   bool   `json:"installed"`
	MenuLabel   string `json:"menu_label"`
	CommandPath string `json:"command_path,omitempty"`
	IconPath    string `json:"icon_path,omitempty"`
	Hint        string `json:"hint"`
}

// Install 免管理员权限在 HKCU 下注册单个右键菜单入口「Gix Git 助手」（无二级子菜单）。
// 支持在文件夹空白处右键以及直接右键文件夹图标唤出集成面板。
func Install(guiExePath string) error {
	absExe, err := filepath.Abs(guiExePath)
	if err != nil {
		return fmt.Errorf("解析 gix-gui.exe 路径失败: %w", err)
	}
	if _, err := os.Stat(absExe); err != nil {
		return fmt.Errorf("未找到 GUI 可执行文件 %s: %w", absExe, err)
	}

	iconPath, err := EnsureIconFile(filepath.Dir(absExe))
	if err != nil {
		// 图标生成失败不阻断菜单注册，回退到 exe 路径
		iconPath = absExe
	}

	// 清理可能存在的旧级联键
	_ = regDeleteTree(legacyBgKey)
	_ = regDeleteTree(legacyDirKey)

	bgCmd := fmt.Sprintf(`"%s" --dir "%%V"`, absExe)
	dirCmd := fmt.Sprintf(`"%s" --dir "%%1"`, absExe)

	if err := writeSingleEntry(bgShellKey, menuLabel, iconPath, bgCmd); err != nil {
		return fmt.Errorf("注册文件夹背景右键菜单失败: %w", err)
	}
	if err := writeSingleEntry(dirShellKey, menuLabel, iconPath, dirCmd); err != nil {
		return fmt.Errorf("注册文件夹右键菜单失败: %w", err)
	}
	return nil
}

// Uninstall 彻底移除 HKCU 中的 Gix 右键菜单项。
func Uninstall() error {
	keys := []string{bgShellKey, dirShellKey, legacyBgKey, legacyDirKey}
	for _, k := range keys {
		if err := regDeleteTree(k); err != nil {
			return fmt.Errorf("卸载右键菜单键 %s 失败: %w", k, err)
		}
	}
	return nil
}

// Status 检查当前右键菜单是否已注册。
func Status() MenuStatus {
	st := MenuStatus{
		Supported: true,
		MenuLabel: menuLabel,
		Hint:      "Windows 10 直接显示在一级右键菜单；Windows 11 默认显示在 Shift+右键 或「显示更多选项」中。",
	}
	cmdVal, ok := regReadString(bgShellKey+`\command`, "")
	if ok && cmdVal != "" {
		st.Installed = true
		st.CommandPath = cmdVal
		if iconVal, iok := regReadString(bgShellKey, "Icon"); iok {
			st.IconPath = iconVal
		}
	}
	return st
}

func writeSingleEntry(baseKey, label, iconPath, command string) error {
	if err := regSetString(baseKey, "", label); err != nil {
		return err
	}
	if err := regSetString(baseKey, "MUIVerb", label); err != nil {
		return err
	}
	if iconPath != "" {
		if err := regSetString(baseKey, "Icon", iconPath); err != nil {
			return err
		}
	}
	return regSetString(baseKey+`\command`, "", command)
}

func regSetString(subKey, valueName, value string) error {
	subKeyPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return err
	}
	var hKey uintptr
	r1, _, _ := procRegCreateKeyExW.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(subKeyPtr)),
		0,
		0,
		0,
		keyWrite,
		0,
		uintptr(unsafe.Pointer(&hKey)),
		0,
	)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	defer procRegCloseKey.Call(hKey)

	var namePtr *uint16
	if valueName != "" {
		namePtr, err = syscall.UTF16PtrFromString(valueName)
		if err != nil {
			return err
		}
	}
	valUTF16, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	byteLen := uint32(len(valUTF16) * 2)
	r2, _, _ := procRegSetValueExW.Call(
		hKey,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		regSZ,
		uintptr(unsafe.Pointer(&valUTF16[0])),
		uintptr(byteLen),
	)
	if r2 != 0 {
		return syscall.Errno(r2)
	}
	return nil
}

func regReadString(subKey, valueName string) (string, bool) {
	subKeyPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return "", false
	}
	var hKey uintptr
	r1, _, _ := procRegOpenKeyExW.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(subKeyPtr)),
		0,
		keyRead,
		uintptr(unsafe.Pointer(&hKey)),
	)
	if r1 != 0 {
		return "", false
	}
	defer procRegCloseKey.Call(hKey)

	var namePtr *uint16
	if valueName != "" {
		namePtr, err = syscall.UTF16PtrFromString(valueName)
		if err != nil {
			return "", false
		}
	}
	var dataType uint32
	var bufSize uint32
	r2, _, _ := procRegQueryValueW.Call(
		hKey,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&dataType)),
		0,
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r2 != 0 || bufSize == 0 {
		return "", false
	}

	buf := make([]uint16, bufSize/2+1)
	r3, _, _ := procRegQueryValueW.Call(
		hKey,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&dataType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r3 != 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf), true
}

func regDeleteTree(subKey string) error {
	subKeyPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return err
	}
	r1, _, _ := procRegDeleteTreeW.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(subKeyPtr)),
	)
	// ERROR_FILE_NOT_FOUND (2) 或 ERROR_PATH_NOT_FOUND (3) 视为已卸载，不报错
	if r1 != 0 && r1 != 2 && r1 != 3 {
		return syscall.Errno(r1)
	}
	return nil
}
