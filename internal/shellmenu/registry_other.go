//go:build !windows

package shellmenu

import "errors"

// MenuStatus 描述当前右键菜单的注册状态。
type MenuStatus struct {
	Supported   bool   `json:"supported"`
	Installed   bool   `json:"installed"`
	MenuLabel   string `json:"menu_label"`
	CommandPath string `json:"command_path,omitempty"`
	IconPath    string `json:"icon_path,omitempty"`
	Hint        string `json:"hint"`
}

func Install(guiExePath string) error {
	return errors.New("资源管理器右键菜单注册仅支持 Windows 系统")
}

func Uninstall() error {
	return errors.New("资源管理器右键菜单卸载仅支持 Windows 系统")
}

func Status() MenuStatus {
	return MenuStatus{
		Supported: false,
		Installed: false,
		MenuLabel: "Gix Git 助手",
		Hint:      "右键菜单集成仅在 Windows 环境下可用。",
	}
}
