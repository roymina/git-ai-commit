package gitutil

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf8"
)

// ChangeContext 包含发送给大模型所需的 Git 变更上下文。
type ChangeContext struct {
	Branch        string
	NameStatus    string
	Stat          string
	Diff          string
	DiffTruncated bool
	RecentCommits []string
	StagedFiles   []string
}

// 默认过滤掉体积大、噪音高、对语义贡献极低的锁文件与构建产物 diff
// （这些文件仍会出现在 --stat 和 --name-status 摘要中）。
var excludedDiffPathspecs = []string{
	":(exclude)package-lock.json",
	":(exclude)pnpm-lock.yaml",
	":(exclude)yarn.lock",
	":(exclude)bun.lockb",
	":(exclude)go.sum",
	":(exclude)Cargo.lock",
	":(exclude)composer.lock",
	":(exclude)poetry.lock",
	":(exclude)*.min.js",
	":(exclude)*.min.css",
	":(exclude)*.map",
	":(exclude)*.svg",
}

// IsGitAvailable 检查系统 PATH 中是否安装了 git。
func IsGitAvailable() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

// RepoRoot 返回当前目录所属 Git 仓库的根目录；若不在 Git 仓库内则返回错误。
func RepoRoot() (string, error) {
	out, err := runGit("rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("当前目录不是 Git 仓库，请在 Git 项目目录内运行此工具")
	}
	return strings.TrimSpace(out), nil
}

// CurrentBranch 返回当前分支名称（首次提交前的空仓库返回 "(未初始化分支)"）。
func CurrentBranch() string {
	out, err := runGit("symbolic-ref", "--short", "HEAD")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	out, err = runGit("rev-parse", "--abbrev-ref", "HEAD")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	return "(HEAD)"
}

// StagedFiles 返回暂存区（staged）中的所有变更文件路径。
func StagedFiles() ([]string, error) {
	out, err := runGit("diff", "--cached", "--name-only")
	if err != nil {
		return nil, fmt.Errorf("获取暂存区文件失败: %w", err)
	}
	return splitNonEmptyLines(out), nil
}

// StatusShort 返回工作区简短状态（用于检测未暂存或未跟踪的文件变动）。
func StatusShort() ([]string, error) {
	out, err := runGit("status", "--short")
	if err != nil {
		return nil, fmt.Errorf("获取 Git 状态失败: %w", err)
	}
	return splitNonEmptyLines(out), nil
}

// StageAll 执行 `git add -A` 暂存当前仓库所有文件变动。
func StageAll() error {
	if _, err := runGit("add", "-A"); err != nil {
		return fmt.Errorf("执行 git add -A 失败: %w", err)
	}
	return nil
}

// CollectStagedContext 收集暂存区的文件变动摘要、过滤后的 diff 与最近提交风格参考。
func CollectStagedContext(maxDiffChars int) (ChangeContext, error) {
	files, err := StagedFiles()
	if err != nil {
		return ChangeContext{}, err
	}
	if len(files) == 0 {
		return ChangeContext{}, errors.New("暂存区为空，没有检测到待提交的变更")
	}

	nameStatus, err := runGit("diff", "--cached", "--name-status")
	if err != nil {
		return ChangeContext{}, fmt.Errorf("获取变更文件列表失败: %w", err)
	}

	stat, err := runGit("diff", "--cached", "--stat")
	if err != nil {
		return ChangeContext{}, fmt.Errorf("获取变更统计失败: %w", err)
	}

	diffArgs := []string{"diff", "--cached", "--no-color", "--unified=3", "--", "."}
	diffArgs = append(diffArgs, excludedDiffPathspecs...)
	diff, err := runGit(diffArgs...)
	if err != nil {
		// 某些极老版本 git 或特殊路径下若 pathspec 失败，回退到标准 diff
		diff, err = runGit("diff", "--cached", "--no-color", "--unified=3")
		if err != nil {
			return ChangeContext{}, fmt.Errorf("获取暂存区 diff 失败: %w", err)
		}
	}

	// 如果所有变更都落在被排除的锁文件/资源文件中，则尝试获取未过滤 diff 以便模型看到上下文
	if strings.TrimSpace(diff) == "" {
		if fallback, ferr := runGit("diff", "--cached", "--no-color", "--unified=1"); ferr == nil {
			diff = fallback
		}
	}

	truncated := false
	if maxDiffChars > 0 {
		diff, truncated = TruncateUTF8(diff, maxDiffChars)
	}

	recent := recentCommits(5)

	return ChangeContext{
		Branch:        CurrentBranch(),
		NameStatus:    strings.TrimSpace(nameStatus),
		Stat:          strings.TrimSpace(stat),
		Diff:          strings.TrimSpace(diff),
		DiffTruncated: truncated,
		RecentCommits: recent,
		StagedFiles:   files,
	}, nil
}

// Commit 使用标准输入（UTF-8）安全执行 `git commit -F -`，避免 Windows 命令行引号转义问题。
func Commit(message string, noVerify bool) (string, error) {
	args := []string{"-c", "core.quotepath=false", "commit", "-F", "-"}
	if noVerify {
		args = append(args, "--no-verify")
	}

	cmd := exec.Command("git", args...)
	configureHiddenCmd(cmd)
	cmd.Stdin = strings.NewReader(message)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	combined := strings.TrimSpace(outBuf.String())
	if stderr := strings.TrimSpace(errBuf.String()); stderr != "" {
		if combined != "" {
			combined += "\n" + stderr
		} else {
			combined = stderr
		}
	}
	if err != nil {
		if combined != "" {
			return combined, fmt.Errorf("git commit 执行失败: %s", combined)
		}
		return "", fmt.Errorf("git commit 执行失败: %w", err)
	}
	return combined, nil
}

// CoreEditor 读取 git 配置的 core.editor（若未设置则返回空字符串）。
func CoreEditor() string {
	out, err := runGit("config", "--get", "core.editor")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// TruncateUTF8 按字符（rune）数安全截断文本，不会破坏多字节 UTF-8 中文字符。
func TruncateUTF8(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		return s, false
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s, false
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx] + "\n\n... [diff 已截断，超出最大字符限制] ...", true
		}
		count++
	}
	return s, false
}

func recentCommits(n int) []string {
	out, err := runGit("log", fmt.Sprintf("-n%d", n), "--pretty=format:%s")
	if err != nil {
		return nil
	}
	return splitNonEmptyLines(out)
}

func runGit(args ...string) (string, error) {
	fullArgs := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	configureHiddenCmd(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(errBuf.String())
		if errMsg != "" {
			return "", fmt.Errorf("%s (%w)", errMsg, err)
		}
		return "", err
	}
	return outBuf.String(), nil
}

func splitNonEmptyLines(s string) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}
