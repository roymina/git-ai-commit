package ui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// EditText 调用外部编辑器编辑 commit message 并返回编辑后的非注释内容。
func EditText(initial, gitCoreEditor string) (string, error) {
	tmpFile, err := os.CreateTemp("", "git-ai-commit-*.txt")
	if err != nil {
		return "", fmt.Errorf("创建临时编辑文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	content := initial + "\n\n# 请编辑上方 Git Commit Message，保存并关闭编辑器后继续。\n# 以 '#' 开头的注释行会自动忽略；若清空全部内容则取消提交。\n"
	if _, err := tmpFile.WriteString(content); err != nil {
		tmpFile.Close()
		return "", fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}

	editorCmd := resolveEditor(gitCoreEditor)
	parts := splitCommandLine(editorCmd)
	if len(parts) == 0 {
		return "", fmt.Errorf("无法解析编辑器命令: %q", editorCmd)
	}

	args := append(parts[1:], tmpPath)
	cmd := exec.Command(parts[0], args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("运行编辑器 (%s) 失败: %w", editorCmd, err)
	}

	editedBytes, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", fmt.Errorf("读取编辑结果失败: %w", err)
	}

	raw := strings.ReplaceAll(string(editedBytes), "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		kept = append(kept, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(strings.Join(kept, "\n")), nil
}

func resolveEditor(gitCoreEditor string) string {
	candidates := []string{
		os.Getenv("GIT_EDITOR"),
		os.Getenv("VISUAL"),
		os.Getenv("EDITOR"),
		gitCoreEditor,
	}
	for _, c := range candidates {
		if v := strings.TrimSpace(c); v != "" {
			return v
		}
	}
	if runtime.GOOS == "windows" {
		return "notepad.exe"
	}
	return "vi"
}

// splitCommandLine 解析带引号的编辑器命令行，如 `"C:\Program Files\VS Code\code.exe" --wait`。
func splitCommandLine(s string) []string {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
				continue
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
				continue
			}
		case ' ', '\t':
			if !inSingle && !inDouble {
				if cur.Len() > 0 {
					args = append(args, cur.String())
					cur.Reset()
				}
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}
