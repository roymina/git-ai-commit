package gitutil

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// BranchInfo 描述单个本地或远程分支的元信息。
type BranchInfo struct {
	Name          string `json:"name"`
	ShortName     string `json:"short_name"`
	Remote        string `json:"remote,omitempty"`
	IsRemote      bool   `json:"is_remote"`
	IsCurrent     bool   `json:"is_current"`
	Upstream      string `json:"upstream,omitempty"`
	Ahead         int    `json:"ahead,omitempty"`
	Behind        int    `json:"behind,omitempty"`
	Gone          bool   `json:"gone,omitempty"`
	CommitHash    string `json:"commit_hash"`
	CommitSubject string `json:"commit_subject"`
	CommitDate    string `json:"commit_date"`
}

// BranchListResult 汇总仓库的本地分支与远程分支列表。
type BranchListResult struct {
	Current string       `json:"current"`
	Local   []BranchInfo `json:"local"`
	Remote  []BranchInfo `json:"remote"`
}

// MergeResult 描述一次分支合并（git merge）的结构化结果。
type MergeResult struct {
	Success       bool       `json:"success"`
	ExitCode      int        `json:"exit_code"`
	Output        string     `json:"output"`
	HasConflicts  bool       `json:"has_conflicts"`
	ConflictOp    ConflictOp `json:"conflict_op"`
	ConflictFiles []string   `json:"conflict_files"`
}

var (
	reTrackAhead  = regexp.MustCompile(`ahead\s+(\d+)`)
	reTrackBehind = regexp.MustCompile(`behind\s+(\d+)`)
)

// ListBranches 返回当前仓库的所有本地分支和远程分支，按最近提交时间排序且当前分支置顶。
func (r *Repo) ListBranches() (BranchListResult, error) {
	res := BranchListResult{
		Current: r.CurrentBranch(),
		Local:   []BranchInfo{},
		Remote:  []BranchInfo{},
	}

	remotes := r.Remotes()
	sort.Slice(remotes, func(i, j int) bool {
		return len(remotes[i]) > len(remotes[j])
	})

	format := "%(HEAD)%1f%(refname:short)%1f%(refname)%1f%(symref)%1f%(upstream:short)%1f%(upstream:track)%1f%(objectname:short)%1f%(committerdate:relative)%1f%(contents:subject)"
	out, err := r.runGit("for-each-ref", "--sort=-committerdate", "--format="+format, "refs/heads", "refs/remotes")
	if err != nil {
		// 当仓库中个别分支因历史重写/部分克隆导致 upstream:track 解析失败时，降级跳过 %(upstream:track) 避免整个分支列表崩溃
		fallbackFormat := "%(HEAD)%1f%(refname:short)%1f%(refname)%1f%(symref)%1f%(upstream:short)%1f%1f%(objectname:short)%1f%(committerdate:relative)%1f%(contents:subject)"
		if fbOut, fbErr := r.runGit("for-each-ref", "--sort=-committerdate", "--format="+fallbackFormat, "refs/heads", "refs/remotes"); fbErr == nil {
			out = fbOut
			err = nil
		}
	}
	if err != nil {
		return res, fmt.Errorf("获取分支列表失败: %w", err)
	}

	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x1f")
		if len(parts) < 9 {
			continue
		}
		headMark := strings.TrimSpace(parts[0])
		shortRef := strings.TrimSpace(parts[1])
		fullRef := strings.TrimSpace(parts[2])
		symref := strings.TrimSpace(parts[3])
		upstream := strings.TrimSpace(parts[4])
		track := strings.TrimSpace(parts[5])
		commitHash := strings.TrimSpace(parts[6])
		commitDate := strings.TrimSpace(parts[7])
		commitSubject := strings.TrimSpace(parts[8])

		// 跳过远程 HEAD 符号引用（如 origin/HEAD -> origin/main）
		if strings.HasPrefix(fullRef, "refs/remotes/") && (symref != "" || strings.HasSuffix(fullRef, "/HEAD")) {
			continue
		}

		if strings.HasPrefix(fullRef, "refs/heads/") {
			ahead, behind, gone := parseUpstreamTrack(track)
			info := BranchInfo{
				Name:          shortRef,
				ShortName:     shortRef,
				IsRemote:      false,
				IsCurrent:     headMark == "*",
				Upstream:      upstream,
				Ahead:         ahead,
				Behind:        behind,
				Gone:          gone,
				CommitHash:    commitHash,
				CommitSubject: commitSubject,
				CommitDate:    commitDate,
			}
			res.Local = append(res.Local, info)
			if info.IsCurrent {
				res.Current = info.Name
			}
		} else if strings.HasPrefix(fullRef, "refs/remotes/") {
			remoteName, branchShort := splitRemoteBranch(shortRef, remotes)
			if branchShort == "" || branchShort == "HEAD" {
				continue
			}
			res.Remote = append(res.Remote, BranchInfo{
				Name:          shortRef,
				ShortName:     branchShort,
				Remote:        remoteName,
				IsRemote:      true,
				CommitHash:    commitHash,
				CommitSubject: commitSubject,
				CommitDate:    commitDate,
			})
		}
	}

	// 将当前分支置于本地分支列表最前
	sort.SliceStable(res.Local, func(i, j int) bool {
		return res.Local[i].IsCurrent && !res.Local[j].IsCurrent
	})

	return res, nil
}

func parseUpstreamTrack(track string) (ahead, behind int, gone bool) {
	if track == "" {
		return 0, 0, false
	}
	lower := strings.ToLower(track)
	if strings.Contains(lower, "gone") {
		gone = true
	}
	if m := reTrackAhead.FindStringSubmatch(lower); len(m) == 2 {
		ahead, _ = strconv.Atoi(m[1])
	}
	if m := reTrackBehind.FindStringSubmatch(lower); len(m) == 2 {
		behind, _ = strconv.Atoi(m[1])
	}
	return ahead, behind, gone
}

func splitRemoteBranch(shortRef string, sortedRemotes []string) (remote, branch string) {
	for _, rm := range sortedRemotes {
		prefix := rm + "/"
		if strings.HasPrefix(shortRef, prefix) {
			return rm, strings.TrimPrefix(shortRef, prefix)
		}
	}
	idx := strings.IndexByte(shortRef, '/')
	if idx <= 0 {
		return "", shortRef
	}
	return shortRef[:idx], shortRef[idx+1:]
}

// ValidateBranchName 校验分支名称是否合法，同时拒绝以 '-' 开头的危险参数形式。
func (r *Repo) ValidateBranchName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("分支名称不能为空")
	}
	if strings.HasPrefix(name, "-") {
		return errors.New("分支名称不能以 '-' 开头")
	}
	if strings.ContainsAny(name, " \t\r\n") {
		return errors.New("分支名称不能包含空白字符")
	}
	if _, err := r.runGit("check-ref-format", "--branch", name); err != nil {
		return fmt.Errorf("分支名称 %q 不合法", name)
	}
	return nil
}

func (r *Repo) localBranchExists(name string) bool {
	_, err := r.runGit("show-ref", "--verify", "--quiet", "refs/heads/"+name)
	return err == nil
}

// CheckoutBranch 切换本地分支，或将远程分支检出为本地追踪分支。
// 返回最终切换到的本地分支名称。
func (r *Repo) CheckoutBranch(name string, isRemote bool, localName string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, "-") {
		return "", errors.New("目标分支名称无效")
	}

	if !isRemote {
		if _, err := r.runGit("checkout", name); err != nil {
			return "", fmt.Errorf("切换分支失败: %w", err)
		}
		return name, nil
	}

	// 远程分支检出
	targetLocal := strings.TrimSpace(localName)
	if targetLocal == "" {
		remotes := r.Remotes()
		sort.Slice(remotes, func(i, j int) bool {
			return len(remotes[i]) > len(remotes[j])
		})
		_, short := splitRemoteBranch(name, remotes)
		targetLocal = short
	}
	if err := r.ValidateBranchName(targetLocal); err != nil {
		return "", err
	}

	if r.localBranchExists(targetLocal) {
		if strings.TrimSpace(localName) != "" {
			return "", fmt.Errorf("本地分支 %q 已存在", targetLocal)
		}
		// 本地已存在同名分支，直接切换到该本地分支
		if _, err := r.runGit("checkout", targetLocal); err != nil {
			return "", fmt.Errorf("切换到本地分支 %s 失败: %w", targetLocal, err)
		}
		return targetLocal, nil
	}

	if _, err := r.runGit("checkout", "-b", targetLocal, "--track", name); err != nil {
		return "", fmt.Errorf("检出远程分支失败: %w", err)
	}
	return targetLocal, nil
}

// CreateBranch 基于当前 HEAD 或指定起点创建本地分支，并按需立即切换。
func (r *Repo) CreateBranch(name, startPoint string, checkout bool) error {
	name = strings.TrimSpace(name)
	if err := r.ValidateBranchName(name); err != nil {
		return err
	}
	if r.localBranchExists(name) {
		return fmt.Errorf("本地分支 %q 已存在", name)
	}

	startPoint = strings.TrimSpace(startPoint)
	if strings.HasPrefix(startPoint, "-") {
		return errors.New("分支起点无效")
	}

	var args []string
	if checkout {
		args = []string{"checkout", "-b", name}
	} else {
		args = []string{"branch", name}
	}
	if startPoint != "" {
		args = append(args, startPoint)
	}
	if _, err := r.runGit(args...); err != nil {
		return fmt.Errorf("创建分支失败: %w", err)
	}
	return nil
}

// RenameBranch 重命名本地分支。
func (r *Repo) RenameBranch(oldName, newName string) error {
	oldName = strings.TrimSpace(oldName)
	newName = strings.TrimSpace(newName)
	if oldName == "" || strings.HasPrefix(oldName, "-") {
		return errors.New("原分支名称无效")
	}
	if err := r.ValidateBranchName(newName); err != nil {
		return err
	}
	if oldName == newName {
		return nil
	}
	if r.localBranchExists(newName) {
		return fmt.Errorf("本地分支 %q 已存在", newName)
	}
	if _, err := r.runGit("branch", "-m", oldName, newName); err != nil {
		return fmt.Errorf("重命名分支失败: %w", err)
	}
	return nil
}

// DeleteLocalBranch 删除本地分支；当 force=false 且分支未完全合并时返回 unmerged=true。
func (r *Repo) DeleteLocalBranch(name string, force bool) (unmerged bool, err error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.HasPrefix(name, "-") {
		return false, errors.New("分支名称无效")
	}
	if name == r.CurrentBranch() {
		return false, errors.New("不能删除当前所在的分支，请先切换到其他分支")
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	if _, runErr := r.runGit("branch", flag, name); runErr != nil {
		lower := strings.ToLower(runErr.Error())
		if !force && strings.Contains(lower, "not fully merged") {
			return true, fmt.Errorf("分支 %q 包含尚未合并的提交，是否强制删除？", name)
		}
		return false, fmt.Errorf("删除本地分支失败: %w", runErr)
	}
	return false, nil
}

// DeleteRemoteBranch 删除指定远端上的分支。
func (r *Repo) DeleteRemoteBranch(ctx context.Context, remote, shortName string) (string, error) {
	remote = strings.TrimSpace(remote)
	shortName = strings.TrimSpace(shortName)
	if remote == "" || strings.HasPrefix(remote, "-") {
		return "", errors.New("远端名称无效")
	}
	if shortName == "" || strings.HasPrefix(shortName, "-") {
		return "", errors.New("远程分支名称无效")
	}
	out, _, err := r.StreamGit(ctx, []string{"push", remote, "--delete", shortName}, nil)
	if err != nil {
		if out != "" {
			return out, fmt.Errorf("删除远程分支失败: %s", out)
		}
		return "", fmt.Errorf("删除远程分支失败: %w", err)
	}
	return out, nil
}

// MergeBranch 将指定本地或远程分支合并到当前分支，并自动检测是否产生合并冲突。
func (r *Repo) MergeBranch(ctx context.Context, source string) (MergeResult, error) {
	source = strings.TrimSpace(source)
	if source == "" || strings.HasPrefix(source, "-") {
		return MergeResult{}, errors.New("待合并分支名称无效")
	}
	if source == r.CurrentBranch() {
		return MergeResult{}, errors.New("不能将当前分支合并到自身")
	}

	output, exitCode, runErr := r.StreamGit(ctx, []string{"merge", source}, nil)
	conflictPaths, _ := r.ConflictFilePaths()
	op := r.ConflictOperation()
	if op == ConflictOpNone && len(conflictPaths) > 0 {
		op = ConflictOpManual
	}
	hasConflicts := len(conflictPaths) > 0

	res := MergeResult{
		Success:       runErr == nil && !hasConflicts,
		ExitCode:      exitCode,
		Output:        output,
		HasConflicts:  hasConflicts,
		ConflictOp:    op,
		ConflictFiles: conflictPaths,
	}
	return res, runErr
}

// FetchPrune 拉取远程分支最新引用并自动清理已被远端删除的追踪分支。
func (r *Repo) FetchPrune(ctx context.Context, remote string) (string, error) {
	remote = strings.TrimSpace(remote)
	if strings.HasPrefix(remote, "-") {
		return "", errors.New("远端名称无效")
	}
	args := []string{"fetch", "--prune"}
	if remote == "" {
		args = append(args, "--all")
	} else {
		args = append(args, remote)
	}
	out, _, err := r.StreamGit(ctx, args, nil)
	if err != nil {
		if out != "" {
			return out, fmt.Errorf("拉取远程分支失败: %s", out)
		}
		return "", fmt.Errorf("拉取远程分支失败: %w", err)
	}
	return out, nil
}
