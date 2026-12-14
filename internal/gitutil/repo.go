package gitutil

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// ConflictOp 表示仓库当前所处的冲突操作类型。
type ConflictOp string

const (
	ConflictOpNone       ConflictOp = "none"
	ConflictOpMerge      ConflictOp = "merge"
	ConflictOpRebase     ConflictOp = "rebase"
	ConflictOpCherryPick ConflictOp = "cherry-pick"
	ConflictOpManual     ConflictOp = "manual"
)

// FileStatus 表示工作区中单个文件的 Git 变更状态。
type FileStatus struct {
	Path         string `json:"path"`
	OrigPath     string `json:"orig_path,omitempty"`
	IndexCode    string `json:"index_code"`
	WorktreeCode string `json:"worktree_code"`
	StatusCode   string `json:"status_code"` // 例如 "M ", " M", "??", "UU", "DU"
	Staged       bool   `json:"staged"`
	Unstaged     bool   `json:"unstaged"`
	Untracked    bool   `json:"untracked"`
	Conflicted   bool   `json:"conflicted"`
}

// CommitBrief 表示一条简要的提交信息。
type CommitBrief struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

// RepoSummary 汇总当前仓库分支、上下游、变更与冲突概况。
type RepoSummary struct {
	IsRepo        bool          `json:"is_repo"`
	Dir           string        `json:"dir"`
	RepoRoot      string        `json:"repo_root"`
	RepoName      string        `json:"repo_name"`
	Branch        string        `json:"branch"`
	Upstream      string        `json:"upstream"`
	Ahead         int           `json:"ahead"`
	Behind        int           `json:"behind"`
	Remotes       []string      `json:"remotes"`
	ConflictOp    ConflictOp    `json:"conflict_op"`
	ConflictCount int           `json:"conflict_count"`
	StagedCount   int           `json:"staged_count"`
	UnstagedCount int           `json:"unstaged_count"`
	Files         []FileStatus  `json:"files"`
	Outgoing      []CommitBrief `json:"outgoing"`
	Incoming      []CommitBrief `json:"incoming"`
	Recent        []CommitBrief `json:"recent"`
	Error         string        `json:"error,omitempty"`
}

// PullOptions 控制 git pull 的执行策略。
type PullOptions struct {
	Remote    string   `json:"remote"`
	Branch    string   `json:"branch"`
	Mode      string   `json:"mode"` // "merge"（默认）, "rebase", "ff-only"
	ExtraArgs []string `json:"extra_args,omitempty"`
}

// PullResult 表示一次 git pull 执行后的结构化结果。
type PullResult struct {
	Success       bool       `json:"success"`
	ExitCode      int        `json:"exit_code"`
	Output        string     `json:"output"`
	HasConflicts  bool       `json:"has_conflicts"`
	ConflictOp    ConflictOp `json:"conflict_op"`
	ConflictFiles []string   `json:"conflict_files"`
}

// PushOptions 控制 git push 的执行策略。
type PushOptions struct {
	Remote         string   `json:"remote"`
	Branch         string   `json:"branch"`
	SetUpstream    bool     `json:"set_upstream"`
	ForceWithLease bool     `json:"force_with_lease"`
	Tags           bool     `json:"tags"`
	ExtraArgs      []string `json:"extra_args,omitempty"`
}

// PushResult 表示一次 git push 执行后的结构化结果。
type PushResult struct {
	Success             bool   `json:"success"`
	ExitCode            int    `json:"exit_code"`
	Output              string `json:"output"`
	RejectedRemoteAhead bool   `json:"rejected_remote_ahead"`
	NeedsUpstream       bool   `json:"needs_upstream"`
}

// ConflictContextMeta 提供冲突双方的分支与提交背景，帮助大模型理解改动意图。
type ConflictContextMeta struct {
	Operation   ConflictOp `json:"operation"`
	Branch      string     `json:"branch"`
	MergeMsg    string     `json:"merge_msg,omitempty"`
	OursHead    string     `json:"ours_head,omitempty"`
	TheirsHead  string     `json:"theirs_head,omitempty"`
	OursLabel   string     `json:"ours_label,omitempty"`
	TheirsLabel string     `json:"theirs_label,omitempty"`
}

// IndexStageEntry 记录 Git 索引中处于未合并状态的单个 stage 条目（1=Base, 2=Ours, 3=Theirs）。
type IndexStageEntry struct {
	Mode  string `json:"mode"`  // 如 "100644", "100755", "120000"
	OID   string `json:"oid"`   // Git 对象哈希（SHA-1 40位或 SHA-256 64位）
	Stage int    `json:"stage"` // 1, 2, 3
	Path  string `json:"path"`  // slash 风格相对路径
}

// Repo 封装针对特定目录的 Git 操作，支持 CLI 与 GUI 并发安全使用。
type Repo struct {
	Dir string
}

// OpenRepo 在指定目录打开 Git 仓库并返回标准化后的 RepoRoot。
func OpenRepo(dir string) (*Repo, error) {
	if !IsGitAvailable() {
		return nil, errors.New("未在 PATH 中找到 git，请先安装 Git for Windows")
	}
	target := strings.TrimSpace(dir)
	if target == "" {
		var err error
		target, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("获取当前目录失败: %w", err)
		}
	}
	r := &Repo{Dir: target}
	root, err := r.Root()
	if err != nil {
		return nil, err
	}
	return &Repo{Dir: filepath.FromSlash(root)}, nil
}

// Root 返回仓库根目录。
func (r *Repo) Root() (string, error) {
	out, err := r.runGit("rev-parse", "--show-toplevel")
	if err != nil {
		return "", errors.New("当前目录不是 Git 仓库，请在 Git 项目目录内运行此工具")
	}
	return strings.TrimSpace(out), nil
}

// GitDir 返回 .git 目录的绝对路径（兼容 worktree 与 submodule）。
func (r *Repo) GitDir() (string, error) {
	out, err := r.runGit("rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(r.Dir, filepath.FromSlash(p))
	}
	return filepath.Clean(p), nil
}

// CurrentBranch 返回当前分支名称。
func (r *Repo) CurrentBranch() string {
	out, err := r.runGit("symbolic-ref", "--short", "HEAD")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	out, err = r.runGit("rev-parse", "--abbrev-ref", "HEAD")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	return "(HEAD)"
}

// Upstream 返回当前分支的上游追踪分支（如 origin/main），未设置则返回空字符串。
func (r *Repo) Upstream() string {
	out, err := r.runGit("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// AheadBehind 返回当前分支相对上游的领先与落后提交数。
func (r *Repo) AheadBehind() (ahead, behind int) {
	out, err := r.runGit("rev-list", "--left-right", "--count", "HEAD...@{u}")
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) == 2 {
		ahead, _ = strconv.Atoi(fields[0])
		behind, _ = strconv.Atoi(fields[1])
	}
	return ahead, behind
}

// Remotes 返回所有配置的远端名称列表。
func (r *Repo) Remotes() []string {
	out, err := r.runGit("remote")
	if err != nil {
		return nil
	}
	return splitNonEmptyLines(out)
}

// Summary 汇总当前仓库完整状态，供 GUI 面板展示。
func (r *Repo) Summary() RepoSummary {
	sum := RepoSummary{
		Dir: r.Dir,
	}
	root, err := r.Root()
	if err != nil {
		sum.IsRepo = false
		sum.Error = err.Error()
		return sum
	}
	sum.IsRepo = true
	sum.RepoRoot = filepath.FromSlash(root)
	sum.RepoName = filepath.Base(sum.RepoRoot)
	sum.Branch = r.CurrentBranch()
	sum.Upstream = r.Upstream()
	if sum.Upstream != "" {
		sum.Ahead, sum.Behind = r.AheadBehind()
		sum.Outgoing = r.commitRange(sum.Upstream+"..HEAD", 10)
		sum.Incoming = r.commitRange("HEAD.."+sum.Upstream, 10)
	}
	sum.Remotes = r.Remotes()
	sum.Recent = r.commitRange("HEAD", 8)

	files, err := r.FileStatuses()
	if err == nil {
		sum.Files = files
		for _, f := range files {
			if f.Conflicted {
				sum.ConflictCount++
			}
			if f.Staged {
				sum.StagedCount++
			}
			if f.Unstaged || f.Untracked {
				sum.UnstagedCount++
			}
		}
	}

	op := r.ConflictOperation()
	if op == ConflictOpNone && sum.ConflictCount > 0 {
		op = ConflictOpManual
	}
	sum.ConflictOp = op
	return sum
}

// FileStatuses 解析 `git status --porcelain=v1 -z`，完整支持中文和含空格文件路径。
func (r *Repo) FileStatuses() ([]FileStatus, error) {
	out, err := r.runGit("status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("获取文件状态失败: %w", err)
	}
	return parsePorcelainZ(out), nil
}

func parsePorcelainZ(out string) []FileStatus {
	if out == "" {
		return nil
	}
	entries := strings.Split(out, "\x00")
	var result []FileStatus
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		x := e[0]
		y := e[1]
		path := e[3:]
		origPath := ""
		// 重命名或复制条目在 -z 模式下紧跟一个原路径字段
		if (x == 'R' || x == 'C' || y == 'R' || y == 'C') && i+1 < len(entries) {
			i++
			origPath = entries[i]
		}
		code := string([]byte{x, y})
		conflicted := isConflictCode(x, y)
		untracked := x == '?' && y == '?'
		staged := !untracked && !conflicted && x != ' ' && x != '!'
		unstaged := !untracked && !conflicted && y != ' ' && y != '!'

		result = append(result, FileStatus{
			Path:         path,
			OrigPath:     origPath,
			IndexCode:    string(x),
			WorktreeCode: string(y),
			StatusCode:   code,
			Staged:       staged,
			Unstaged:     unstaged,
			Untracked:    untracked,
			Conflicted:   conflicted,
		})
	}
	return result
}

func isConflictCode(x, y byte) bool {
	if x == 'U' || y == 'U' {
		return true
	}
	return (x == 'A' && y == 'A') || (x == 'D' && y == 'D')
}

// ConflictFiles 返回所有当前未合并（存在冲突）的文件状态列表。
func (r *Repo) ConflictFiles() ([]FileStatus, error) {
	files, err := r.FileStatuses()
	if err != nil {
		return nil, err
	}
	var conflicts []FileStatus
	for _, f := range files {
		if f.Conflicted {
			conflicts = append(conflicts, f)
		}
	}
	return conflicts, nil
}

// ConflictFilePaths 仅返回冲突文件的相对路径切片。
func (r *Repo) ConflictFilePaths() ([]string, error) {
	files, err := r.ConflictFiles()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	return paths, nil
}

// ConflictOperation 检测当前是否处于 merge / rebase / cherry-pick 状态。
func (r *Repo) ConflictOperation() ConflictOp {
	gitDir, err := r.GitDir()
	if err != nil {
		return ConflictOpNone
	}
	if fileExists(filepath.Join(gitDir, "MERGE_HEAD")) {
		return ConflictOpMerge
	}
	if fileExists(filepath.Join(gitDir, "rebase-merge")) || fileExists(filepath.Join(gitDir, "rebase-apply")) {
		return ConflictOpRebase
	}
	if fileExists(filepath.Join(gitDir, "CHERRY_PICK_HEAD")) {
		return ConflictOpCherryPick
	}
	return ConflictOpNone
}

// ConflictContextMeta 收集当前冲突操作的双方提交信息上下文。
func (r *Repo) ConflictContextMeta() ConflictContextMeta {
	op := r.ConflictOperation()
	if op == ConflictOpNone {
		if files, err := r.ConflictFiles(); err == nil && len(files) > 0 {
			op = ConflictOpManual
		}
	}
	meta := ConflictContextMeta{
		Operation: op,
		Branch:    r.CurrentBranch(),
		OursLabel: "HEAD (" + r.CurrentBranch() + ")",
	}
	if headMsg, err := r.runGit("log", "-n1", "--pretty=format:%h %s", "HEAD"); err == nil {
		meta.OursHead = strings.TrimSpace(headMsg)
	}

	gitDir, err := r.GitDir()
	if err == nil {
		if data, rerr := os.ReadFile(filepath.Join(gitDir, "MERGE_MSG")); rerr == nil {
			meta.MergeMsg = strings.TrimSpace(string(data))
		}
	}

	switch op {
	case ConflictOpMerge:
		meta.TheirsLabel = "MERGE_HEAD"
		if m, err := r.runGit("log", "-n1", "--pretty=format:%h %s", "MERGE_HEAD"); err == nil {
			meta.TheirsHead = strings.TrimSpace(m)
		}
	case ConflictOpRebase:
		meta.TheirsLabel = "REBASE_HEAD"
		if m, err := r.runGit("log", "-n1", "--pretty=format:%h %s", "REBASE_HEAD"); err == nil {
			meta.TheirsHead = strings.TrimSpace(m)
		}
	case ConflictOpCherryPick:
		meta.TheirsLabel = "CHERRY_PICK_HEAD"
		if m, err := r.runGit("log", "-n1", "--pretty=format:%h %s", "CHERRY_PICK_HEAD"); err == nil {
			meta.TheirsHead = strings.TrimSpace(m)
		}
	}
	return meta
}

// StageBlob 通过 `git show :<stage>:<relPath>` 读取三方版本原文：
// stage=1 为 Base（共同祖先），stage=2 为 Ours（当前分支），stage=3 为 Theirs（传入分支）。
func (r *Repo) StageBlob(stage int, relPath string) ([]byte, bool) {
	spec := fmt.Sprintf(":%d:%s", stage, filepath.ToSlash(relPath))
	cmd := exec.Command("git", "-c", "core.quotepath=false", "show", spec)
	cmd.Dir = r.Dir
	configureHiddenCmd(cmd)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	return outBuf.Bytes(), true
}

// StageFiles 暂存指定文件列表。
func (r *Repo) StageFiles(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"add", "--"}, paths...)
	if _, err := r.runGit(args...); err != nil {
		return fmt.Errorf("暂存文件失败: %w", err)
	}
	return nil
}

// UnstageFiles 取消暂存指定文件列表（兼容首次提交前的空 HEAD 仓库）。
func (r *Repo) UnstageFiles(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	// 检查是否存在 HEAD 提交
	if _, err := r.runGit("rev-parse", "--verify", "HEAD"); err != nil {
		args := append([]string{"rm", "--cached", "--"}, paths...)
		if _, rerr := r.runGit(args...); rerr != nil {
			return fmt.Errorf("取消暂存失败: %w", rerr)
		}
		return nil
	}
	args := append([]string{"reset", "HEAD", "--"}, paths...)
	if _, err := r.runGit(args...); err != nil {
		return fmt.Errorf("取消暂存失败: %w", err)
	}
	return nil
}

// StageAll 执行 `git add -A`。
func (r *Repo) StageAll() error {
	if _, err := r.runGit("add", "-A"); err != nil {
		return fmt.Errorf("执行 git add -A 失败: %w", err)
	}
	return nil
}

// StagedFiles 返回暂存区文件列表。
func (r *Repo) StagedFiles() ([]string, error) {
	out, err := r.runGit("diff", "--cached", "--name-only")
	if err != nil {
		return nil, fmt.Errorf("获取暂存区文件失败: %w", err)
	}
	return splitNonEmptyLines(out), nil
}

// FileDiff 返回指定文件的 diff；未跟踪文件将读取全文拼装为新增预览。
func (r *Repo) FileDiff(relPath string, staged bool) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", nil
	}
	var args []string
	if staged {
		args = []string{"diff", "--cached", "--no-color", "--unified=3", "--", relPath}
	} else {
		args = []string{"diff", "--no-color", "--unified=3", "--", relPath}
	}
	out, err := r.runGit(args...)
	if err == nil && strings.TrimSpace(out) != "" {
		return out, nil
	}

	// 如果是未跟踪的新文件，直接读取文件内容展示为新增预览
	if !staged {
		abs := filepath.Join(r.Dir, filepath.FromSlash(relPath))
		info, serr := os.Stat(abs)
		if serr == nil && !info.IsDir() {
			const maxPreview = 256 * 1024
			data, rerr := os.ReadFile(abs)
			if rerr == nil {
				if isBinaryBytes(data) {
					return fmt.Sprintf("Binary file %s (%d bytes)", relPath, len(data)), nil
				}
				truncated := false
				if len(data) > maxPreview {
					data = data[:maxPreview]
					truncated = true
				}
				var sb strings.Builder
				sb.WriteString(fmt.Sprintf("--- /dev/null\n+++ b/%s\n@@ -0,0 +1 @@\n", relPath))
				lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
				for _, line := range lines {
					sb.WriteString("+" + line + "\n")
				}
				if truncated {
					sb.WriteString("\n... [文件较大，预览已截断] ...\n")
				}
				return sb.String(), nil
			}
		}
	}
	return out, err
}

// CollectStagedContext 收集该仓库暂存区上下文用于生成 Commit Message。
func (r *Repo) CollectStagedContext(maxDiffChars int) (ChangeContext, error) {
	files, err := r.StagedFiles()
	if err != nil {
		return ChangeContext{}, err
	}
	if len(files) == 0 {
		return ChangeContext{}, errors.New("暂存区为空，没有检测到待提交的变更")
	}

	nameStatus, err := r.runGit("diff", "--cached", "--name-status")
	if err != nil {
		return ChangeContext{}, fmt.Errorf("获取变更文件列表失败: %w", err)
	}

	stat, err := r.runGit("diff", "--cached", "--stat")
	if err != nil {
		return ChangeContext{}, fmt.Errorf("获取变更统计失败: %w", err)
	}

	diffArgs := []string{"diff", "--cached", "--no-color", "--unified=3", "--", "."}
	diffArgs = append(diffArgs, excludedDiffPathspecs...)
	diff, err := r.runGit(diffArgs...)
	if err != nil {
		diff, err = r.runGit("diff", "--cached", "--no-color", "--unified=3")
		if err != nil {
			return ChangeContext{}, fmt.Errorf("获取暂存区 diff 失败: %w", err)
		}
	}

	if strings.TrimSpace(diff) == "" {
		if fallback, ferr := r.runGit("diff", "--cached", "--no-color", "--unified=1"); ferr == nil {
			diff = fallback
		}
	}

	truncated := false
	if maxDiffChars > 0 {
		diff, truncated = TruncateUTF8(diff, maxDiffChars)
	}

	var recent []string
	if out, rerr := r.runGit("log", "-n5", "--pretty=format:%s"); rerr == nil {
		recent = splitNonEmptyLines(out)
	}

	return ChangeContext{
		Branch:        r.CurrentBranch(),
		NameStatus:    strings.TrimSpace(nameStatus),
		Stat:          strings.TrimSpace(stat),
		Diff:          strings.TrimSpace(diff),
		DiffTruncated: truncated,
		RecentCommits: recent,
		StagedFiles:   files,
	}, nil
}

// Commit 使用标准输入（UTF-8）安全执行 `git commit -F -`。
func (r *Repo) Commit(message string, noVerify bool) (string, error) {
	args := []string{"-c", "core.quotepath=false", "commit", "-F", "-"}
	if noVerify {
		args = append(args, "--no-verify")
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = r.Dir
	configureHiddenCmd(cmd)
	cmd.Stdin = strings.NewReader(message)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	combined := combineOutErr(outBuf.String(), errBuf.String())
	if err != nil {
		if combined != "" {
			return combined, fmt.Errorf("git commit 执行失败: %s", combined)
		}
		return "", fmt.Errorf("git commit 执行失败: %w", err)
	}
	return combined, nil
}

// Pull 流式执行 `git pull` 并在结束后自动检测是否发生合并/变基冲突。
func (r *Repo) Pull(ctx context.Context, opts PullOptions, onLine func(string)) (PullResult, error) {
	args := []string{"pull", "--progress"}
	switch strings.ToLower(strings.TrimSpace(opts.Mode)) {
	case "rebase":
		args = append(args, "--rebase")
	case "ff-only":
		args = append(args, "--ff-only")
	}
	args = append(args, opts.ExtraArgs...)
	if strings.TrimSpace(opts.Remote) != "" {
		args = append(args, strings.TrimSpace(opts.Remote))
		if strings.TrimSpace(opts.Branch) != "" {
			args = append(args, strings.TrimSpace(opts.Branch))
		}
	}

	output, exitCode, runErr := r.StreamGit(ctx, args, onLine)
	conflictPaths, _ := r.ConflictFilePaths()
	op := r.ConflictOperation()
	if op == ConflictOpNone && len(conflictPaths) > 0 {
		op = ConflictOpManual
	}
	hasConflicts := len(conflictPaths) > 0

	res := PullResult{
		Success:       runErr == nil && !hasConflicts,
		ExitCode:      exitCode,
		Output:        output,
		HasConflicts:  hasConflicts,
		ConflictOp:    op,
		ConflictFiles: conflictPaths,
	}
	return res, runErr
}

// Push 流式执行 `git push` 并识别远端领先（non-fast-forward）等常见拒绝原因。
func (r *Repo) Push(ctx context.Context, opts PushOptions, onLine func(string)) (PushResult, error) {
	args := []string{"push", "--progress"}
	if opts.SetUpstream {
		args = append(args, "-u")
	}
	if opts.ForceWithLease {
		args = append(args, "--force-with-lease")
	}
	if opts.Tags {
		args = append(args, "--tags")
	}
	args = append(args, opts.ExtraArgs...)
	if strings.TrimSpace(opts.Remote) != "" {
		args = append(args, strings.TrimSpace(opts.Remote))
		if strings.TrimSpace(opts.Branch) != "" {
			args = append(args, strings.TrimSpace(opts.Branch))
		}
	}

	output, exitCode, runErr := r.StreamGit(ctx, args, onLine)
	lower := strings.ToLower(output)
	rejectedAhead := runErr != nil && (strings.Contains(lower, "non-fast-forward") ||
		strings.Contains(lower, "fetch first") ||
		strings.Contains(lower, "updates were rejected because the remote contains work") ||
		strings.Contains(lower, "tip of your current branch is behind"))
	needsUpstream := runErr != nil && (strings.Contains(lower, "has no upstream branch") ||
		strings.Contains(lower, "no upstream branch"))

	return PushResult{
		Success:             runErr == nil,
		ExitCode:            exitCode,
		Output:              output,
		RejectedRemoteAhead: rejectedAhead,
		NeedsUpstream:       needsUpstream,
	}, runErr
}

// CheckoutConflictSide 针对单个冲突文件应用本地（ours）、远端（theirs）或删除（delete）策略并标记已解决。
func (r *Repo) CheckoutConflictSide(relPath, side string) error {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return errors.New("文件路径不能为空")
	}
	switch strings.ToLower(strings.TrimSpace(side)) {
	case "ours":
		if _, ok := r.StageBlob(2, relPath); !ok {
			// 本地侧是删除该文件
			if _, err := r.runGit("rm", "-f", "--", relPath); err != nil {
				return fmt.Errorf("应用本地删除策略失败: %w", err)
			}
			return nil
		}
		if _, err := r.runGit("checkout", "--ours", "--", relPath); err != nil {
			return fmt.Errorf("检出本地版本失败: %w", err)
		}
		return r.StageFiles([]string{relPath})

	case "theirs":
		if _, ok := r.StageBlob(3, relPath); !ok {
			// 远端侧是删除该文件
			if _, err := r.runGit("rm", "-f", "--", relPath); err != nil {
				return fmt.Errorf("应用远端删除策略失败: %w", err)
			}
			return nil
		}
		if _, err := r.runGit("checkout", "--theirs", "--", relPath); err != nil {
			return fmt.Errorf("检出远端版本失败: %w", err)
		}
		return r.StageFiles([]string{relPath})

	case "delete":
		if _, err := r.runGit("rm", "-f", "--", relPath); err != nil {
			return fmt.Errorf("删除冲突文件失败: %w", err)
		}
		return nil

	default:
		return fmt.Errorf("不支持的冲突解决策略: %q（支持 ours / theirs / delete）", side)
	}
}

// UnmergedStageEntries 读取指定路径（为空时读取全部）在 Git 索引中的 unmerged stage 1/2/3 条目。
func (r *Repo) UnmergedStageEntries(relPath string) ([]IndexStageEntry, error) {
	args := []string{"ls-files", "-u", "-z"}
	if p := filepath.ToSlash(strings.TrimSpace(relPath)); p != "" {
		args = append(args, "--", p)
	}
	out, err := r.runGit(args...)
	if err != nil {
		return nil, fmt.Errorf("读取冲突索引条目失败: %w", err)
	}
	if out == "" {
		return nil, nil
	}
	parts := strings.Split(out, "\x00")
	entries := make([]IndexStageEntry, 0, len(parts))
	for _, rec := range parts {
		if rec == "" {
			continue
		}
		tabIdx := strings.IndexByte(rec, '\t')
		if tabIdx <= 0 || tabIdx+1 >= len(rec) {
			continue
		}
		metaFields := strings.Fields(rec[:tabIdx])
		if len(metaFields) != 3 {
			continue
		}
		stage, serr := strconv.Atoi(metaFields[2])
		if serr != nil || stage < 1 || stage > 3 {
			continue
		}
		entries = append(entries, IndexStageEntry{
			Mode:  metaFields[0],
			OID:   metaFields[1],
			Stage: stage,
			Path:  filepath.ToSlash(rec[tabIdx+1:]),
		})
	}
	return entries, nil
}

// RestoreConflictIndex 通过 `git update-index --index-info` 将已暂存或已删除的路径精准恢复为原始 stage 1/2/3 冲突态。
func (r *Repo) RestoreConflictIndex(relPath string, entries []IndexStageEntry) error {
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if relPath == "" {
		return errors.New("文件路径不能为空")
	}
	if len(entries) == 0 {
		return errors.New("缺少原始冲突索引快照，无法恢复未合并状态")
	}

	oidLen := len(entries[0].OID)
	if oidLen < 40 {
		oidLen = 40
	}
	zeroOID := strings.Repeat("0", oidLen)

	var sb strings.Builder
	fmt.Fprintf(&sb, "0 %s\t%s\n", zeroOID, quoteIndexInfoPath(relPath))
	validCount := 0
	for _, e := range entries {
		if e.Stage < 1 || e.Stage > 3 || strings.TrimSpace(e.Mode) == "" || strings.TrimSpace(e.OID) == "" {
			continue
		}
		p := filepath.ToSlash(strings.TrimSpace(e.Path))
		if p == "" {
			p = relPath
		}
		fmt.Fprintf(&sb, "%s %s %d\t%s\n", e.Mode, e.OID, e.Stage, quoteIndexInfoPath(p))
		validCount++
	}
	if validCount == 0 {
		return errors.New("原始冲突索引快照无效")
	}

	cmd := exec.Command("git", "-c", "core.quotepath=false", "update-index", "--index-info")
	if r.Dir != "" {
		cmd.Dir = r.Dir
	}
	configureHiddenCmd(cmd)
	cmd.Stdin = strings.NewReader(sb.String())
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := combineOutErr(outBuf.String(), errBuf.String())
		if msg != "" {
			return fmt.Errorf("恢复冲突索引失败: %s", msg)
		}
		return fmt.Errorf("恢复冲突索引失败: %w", err)
	}
	return nil
}

// RestoreConflictFallback 在缺少内存索引快照时，尝试通过 `git checkout -m` 还原单个文件的冲突状态。
func (r *Repo) RestoreConflictFallback(relPath string) error {
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if relPath == "" {
		return errors.New("文件路径不能为空")
	}
	if _, err := r.runGit("checkout", "-m", "--", relPath); err != nil {
		return fmt.Errorf("恢复原始冲突失败: %w", err)
	}
	return nil
}

func quoteIndexInfoPath(p string) string {
	needsQuote := strings.HasPrefix(p, `"`) || strings.ContainsAny(p, "\\\"\t\n\r")
	if !needsQuote {
		return p
	}
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\t':
			sb.WriteString(`\t`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		default:
			sb.WriteByte(p[i])
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// ContinueOperation 在冲突全部解决并暂存后，完成 merge 提交或继续 rebase / cherry-pick。
func (r *Repo) ContinueOperation(ctx context.Context, commitMsg string) (string, bool, error) {
	remaining, err := r.ConflictFilePaths()
	if err == nil && len(remaining) > 0 {
		return "", true, fmt.Errorf("仍有 %d 个冲突文件未标记解决: %s", len(remaining), strings.Join(remaining, ", "))
	}

	op := r.ConflictOperation()
	switch op {
	case ConflictOpMerge:
		if strings.TrimSpace(commitMsg) != "" {
			out, cerr := r.Commit(commitMsg, false)
			return out, false, cerr
		}
		out, _, cerr := r.StreamGit(ctx, []string{"commit", "--no-edit"}, nil)
		return out, false, cerr

	case ConflictOpRebase:
		// 禁止 rebase --continue 弹出阻塞式编辑器
		out, _, cerr := r.StreamGitWithEnv(ctx, []string{"rebase", "--continue"}, []string{"GIT_EDITOR=true"}, nil)
		nextConflicts, _ := r.ConflictFilePaths()
		return out, len(nextConflicts) > 0, cerr

	case ConflictOpCherryPick:
		out, _, cerr := r.StreamGitWithEnv(ctx, []string{"cherry-pick", "--continue"}, []string{"GIT_EDITOR=true"}, nil)
		nextConflicts, _ := r.ConflictFilePaths()
		return out, len(nextConflicts) > 0, cerr

	default:
		if strings.TrimSpace(commitMsg) != "" {
			out, cerr := r.Commit(commitMsg, false)
			return out, false, cerr
		}
		return "所有冲突文件已解决并暂存。", false, nil
	}
}

// AbortOperation 中止当前正在进行的 merge / rebase / cherry-pick。
func (r *Repo) AbortOperation(ctx context.Context) (string, error) {
	op := r.ConflictOperation()
	switch op {
	case ConflictOpMerge:
		out, _, err := r.StreamGit(ctx, []string{"merge", "--abort"}, nil)
		return out, err
	case ConflictOpRebase:
		out, _, err := r.StreamGit(ctx, []string{"rebase", "--abort"}, nil)
		return out, err
	case ConflictOpCherryPick:
		out, _, err := r.StreamGit(ctx, []string{"cherry-pick", "--abort"}, nil)
		return out, err
	default:
		return "", errors.New("当前没有可中止的 merge / rebase / cherry-pick 操作")
	}
}

// StreamGit 执行 Git 命令并逐行回调输出（支持 \r 进度行）。
func (r *Repo) StreamGit(ctx context.Context, args []string, onLine func(string)) (string, int, error) {
	return r.StreamGitWithEnv(ctx, args, nil, onLine)
}

// StreamGitWithEnv 与 StreamGit 相同，允许追加额外环境变量。
func (r *Repo) StreamGitWithEnv(ctx context.Context, args []string, extraEnv []string, onLine func(string)) (string, int, error) {
	fullArgs := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = r.Dir
	configureHiddenCmd(cmd)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return "", -1, fmt.Errorf("启动 git %s 失败: %w", strings.Join(args, " "), err)
	}

	var (
		allLines []string
		mu       sync.Mutex
		wg       sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		reader := bufio.NewReader(pr)
		var buf strings.Builder
		flush := func() {
			line := strings.TrimRight(buf.String(), "\r\n")
			buf.Reset()
			if line == "" {
				return
			}
			mu.Lock()
			allLines = append(allLines, line)
			mu.Unlock()
			if onLine != nil {
				onLine(line)
			}
		}
		for {
			b, err := reader.ReadByte()
			if err != nil {
				flush()
				return
			}
			if b == '\n' || b == '\r' {
				flush()
			} else {
				buf.WriteByte(b)
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	wg.Wait()
	_ = pr.Close()

	exitCode := 0
	if waitErr != nil {
		exitCode = 1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}

	output := strings.Join(allLines, "\n")
	if waitErr != nil {
		if ctx.Err() != nil {
			return output, exitCode, fmt.Errorf("操作已取消: %w", ctx.Err())
		}
		return output, exitCode, fmt.Errorf("git %s 执行失败（退出码 %d）", args[0], exitCode)
	}
	return output, exitCode, nil
}

func (r *Repo) commitRange(spec string, limit int) []CommitBrief {
	out, err := r.runGit("log", fmt.Sprintf("-n%d", limit), "--pretty=format:%h%x1f%s%x1f%an%x1f%ar", spec)
	if err != nil {
		return nil
	}
	lines := splitNonEmptyLines(out)
	res := make([]CommitBrief, 0, len(lines))
	for _, line := range lines {
		parts := strings.Split(line, "\x1f")
		if len(parts) < 4 {
			continue
		}
		res = append(res, CommitBrief{
			Hash:    parts[0],
			Subject: parts[1],
			Author:  parts[2],
			Date:    parts[3],
		})
	}
	return res
}

// ConfigGet 读取当前仓库生效的 Git 配置项（含 local 与 global）。
func (r *Repo) ConfigGet(key string) (string, bool) {
	out, err := r.runGit("config", "--get", key)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(out), true
}

// ConfigGetLocal 仅读取当前仓库局部 .git/config 中的配置项。
func (r *Repo) ConfigGetLocal(key string) (string, bool) {
	out, err := r.runGit("config", "--local", "--get", key)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(out), true
}

// ConfigSetLocal 向当前仓库局部 .git/config 写入配置项。
func (r *Repo) ConfigSetLocal(key, value string) error {
	if _, err := r.runGit("config", "--local", key, value); err != nil {
		return fmt.Errorf("写入仓库本地 Git 配置 %s 失败: %w", key, err)
	}
	return nil
}

func (r *Repo) runGit(args ...string) (string, error) {
	fullArgs := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := exec.Command("git", fullArgs...)
	if r.Dir != "" {
		cmd.Dir = r.Dir
	}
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

func combineOutErr(stdout, stderr string) string {
	combined := strings.TrimSpace(stdout)
	if s := strings.TrimSpace(stderr); s != "" {
		if combined != "" {
			combined += "\n" + s
		} else {
			combined = s
		}
	}
	return combined
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isBinaryBytes(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) >= 0
}
