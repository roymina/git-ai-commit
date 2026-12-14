package unity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"git-ai-commit/internal/gitutil"
)

// MergeResult 描述单个 Unity 资产执行 UnityYAMLMerge 后的结果。
type MergeResult struct {
	Path            string `json:"path"`
	AssetKind       string `json:"asset_kind"`
	AssetLabel      string `json:"asset_label"`
	Clean           bool   `json:"clean"`
	HasConflicts    bool   `json:"has_conflicts"`
	ExitCode        int    `json:"exit_code"`
	MergedContent   string `json:"merged_content"` // 规范化为 \n 后的内容
	Explanation     string `json:"explanation"`
	SemanticExplain string `json:"semantic_explain,omitempty"`
	Warning         string `json:"warning,omitempty"`
	RawOutput       string `json:"raw_output,omitempty"`
}

// ExplainResult 保存 `unity vcs explain` 对冲突资产的对象/组件级语义解释。
type ExplainResult struct {
	Path      string `json:"path"`
	Available bool   `json:"available"`
	Summary   string `json:"summary"`
}

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// ResolveAsset 使用 UnityYAMLMerge 对单个处于冲突状态的 Unity YAML 资产执行 3-Way 语义合并。
// 不会直接改写工作区文件，调用方可安全预览或按策略自动应用并暂存。
func ResolveAsset(ctx context.Context, repo *gitutil.Repo, st Status, relPath string) (MergeResult, error) {
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	if repo == nil || relPath == "" {
		return MergeResult{}, errors.New("缺少仓库或文件路径")
	}
	if !st.IsUnityProject {
		return MergeResult{}, errors.New("当前仓库不是 Unity 工程")
	}
	if st.YAMLMergePath == "" || !fileExists(st.YAMLMergePath) {
		return MergeResult{}, errors.New("未找到可用的 UnityYAMLMerge 可执行文件，请先完成 Unity 智能合并配置")
	}

	_, kind, label := ClassifyAsset(relPath, st.ProjectRelPath)
	if label == "" {
		label = "Unity 资产"
	}

	baseBytes, hasBase := repo.StageBlob(1, relPath)
	oursBytes, hasOurs := repo.StageBlob(2, relPath)
	theirsBytes, hasTheirs := repo.StageBlob(3, relPath)

	if !hasOurs || !hasTheirs {
		return MergeResult{}, errors.New("该资产属于删除/修改冲突（缺少本地或传入版本），请直接选择保留某一侧或删除文件")
	}
	if isBinaryBytes(oursBytes) || isBinaryBytes(theirsBytes) || (hasBase && isBinaryBytes(baseBytes)) {
		return MergeResult{}, errors.New("检测到该 Unity 资产为二进制序列化格式，无法使用 UnityYAMLMerge。请先在 Unity 中开启 Force Text 并重新序列化，或直接选择保留本地 (Ours) / 传入 (Theirs)")
	}
	if !looksLikeUnityYAML(oursBytes) && !looksLikeUnityYAML(theirsBytes) {
		return MergeResult{}, errors.New("该文件未包含标准 Unity YAML 头（%YAML），无法使用 UnityYAMLMerge 语义合并")
	}

	tmpDir, err := os.MkdirTemp("", "gix-unity-merge-*")
	if err != nil {
		return MergeResult{}, fmt.Errorf("创建临时合并目录失败: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	ext := filepath.Ext(relPath)
	if ext == "" {
		ext = ".unity"
	}
	baseFile := filepath.Join(tmpDir, "base"+ext)
	theirsFile := filepath.Join(tmpDir, "theirs"+ext)
	oursFile := filepath.Join(tmpDir, "ours"+ext)
	mergedFile := filepath.Join(tmpDir, "merged"+ext)

	if !hasBase {
		baseBytes = nil
	}
	if err := os.WriteFile(baseFile, baseBytes, 0o600); err != nil {
		return MergeResult{}, fmt.Errorf("写入 Base 临时文件失败: %w", err)
	}
	if err := os.WriteFile(theirsFile, theirsBytes, 0o600); err != nil {
		return MergeResult{}, fmt.Errorf("写入 Theirs 临时文件失败: %w", err)
	}
	if err := os.WriteFile(oursFile, oursBytes, 0o600); err != nil {
		return MergeResult{}, fmt.Errorf("写入 Ours 临时文件失败: %w", err)
	}

	// UnityYAMLMerge 参数规范：merge -h -p --force --fallback none <base> <left(theirs/REMOTE)> <right(ours/LOCAL)> <dest(MERGED)>
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		cctx,
		st.YAMLMergePath,
		"merge", "-h", "-p", "--force", "--fallback", "none",
		baseFile, theirsFile, oursFile, mergedFile,
	)
	if st.ProjectRoot != "" {
		cmd.Dir = st.ProjectRoot
	} else {
		cmd.Dir = repo.Dir
	}
	configureHiddenCmd(cmd)

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		exitCode = 1
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	rawOut := strings.TrimSpace(strings.TrimSpace(outBuf.String()) + "\n" + strings.TrimSpace(errBuf.String()))

	mergedBytes, readErr := os.ReadFile(mergedFile)
	mergedLF := ""
	if readErr == nil && len(mergedBytes) > 0 {
		mergedLF = strings.ReplaceAll(string(mergedBytes), "\r\n", "\n")
	}

	// 退出码 0 且成功产出内容 -> 干净语义合并
	if exitCode == 0 && readErr == nil && len(mergedBytes) > 0 && !containsGitConflictMarkers(mergedLF) {
		return MergeResult{
			Path:          relPath,
			AssetKind:     kind,
			AssetLabel:    label,
			Clean:         true,
			HasConflicts:  false,
			ExitCode:      0,
			MergedContent: mergedLF,
			Explanation:   fmt.Sprintf("UnityYAMLMerge 已完成 %s 的语义合并，所有非冲突对象与组件改动均已无损保留。", label),
			RawOutput:     rawOut,
		}, nil
	}

	// 退出码 2 / 3（或退出码 0 但结果含冲突标记）：存在同一对象同一属性的真实冲突
	if exitCode == 2 || exitCode == 3 || (exitCode == 0 && containsGitConflictMarkers(mergedLF)) {
		if mergedLF == "" {
			// 若未产出预合并目标文件，回退读取工作区原文，便于后续继续编辑或交由 AI 处理
			if workBytes, werr := os.ReadFile(filepath.Join(repo.Dir, filepath.FromSlash(relPath))); werr == nil {
				mergedLF = strings.ReplaceAll(string(workBytes), "\r\n", "\n")
			}
		}

		semExplain := ""
		if st.CLIInstalled {
			if exp, eerr := ExplainConflict(ctx, repo, st, relPath); eerr == nil && exp.Available {
				semExplain = exp.Summary
			}
		}
		if rawOut != "" {
			if semExplain == "" {
				semExplain = rawOut
			} else if strings.Contains(rawOut, "Conflicts:") {
				semExplain = semExplain + "\n\n[UnityYAMLMerge 冲突字段详情]\n" + rawOut
			}
		}

		reason := "双方修改了同一对象或同一组件属性，UnityYAMLMerge 无法自动决断。"
		if exitCode == 3 {
			reason = "检测到涉及 Unity 类型依赖规则的复杂冲突，需要人工确认或结合语义说明进一步处理。"
		}

		return MergeResult{
			Path:            relPath,
			AssetKind:       kind,
			AssetLabel:      label,
			Clean:           false,
			HasConflicts:    true,
			ExitCode:        exitCode,
			MergedContent:   mergedLF,
			Explanation:     reason,
			SemanticExplain: semExplain,
			Warning:         "UnityYAMLMerge 检测到无法自动合并的语义真冲突，可查看对象级差异说明后选择「AI 辅助解决」或采用 Ours / Theirs。",
			RawOutput:       rawOut,
		}, nil
	}

	// 其他错误（如退出码 1、超限、可执行文件异常）
	if cctx.Err() != nil {
		return MergeResult{}, fmt.Errorf("UnityYAMLMerge 执行超时或已取消: %w", cctx.Err())
	}
	if rawOut != "" {
		return MergeResult{}, fmt.Errorf("UnityYAMLMerge 执行失败（退出码 %d）: %s", exitCode, rawOut)
	}
	return MergeResult{}, fmt.Errorf("UnityYAMLMerge 执行失败（退出码 %d）: %v", exitCode, runErr)
}

// ExplainConflict 调用 `unity vcs explain` 获取冲突资产的对象与组件级人类可读说明。
func ExplainConflict(ctx context.Context, repo *gitutil.Repo, st Status, relPath string) (ExplainResult, error) {
	relPath = filepath.ToSlash(strings.TrimSpace(relPath))
	res := ExplainResult{Path: relPath}
	if !st.CLIInstalled || st.CLIPath == "" || !st.IsUnityProject {
		return res, nil
	}

	// 换算为相对于 Unity 工程目录的路径
	argPath := relPath
	projRel := strings.Trim(filepath.ToSlash(st.ProjectRelPath), "/")
	if projRel != "" && projRel != "." {
		prefix := projRel + "/"
		if strings.HasPrefix(strings.ToLower(argPath), strings.ToLower(prefix)) {
			argPath = argPath[len(prefix):]
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		cctx,
		st.CLIPath,
		"vcs", "explain", argPath,
		"--format", "human", "--no-color", "--no-banner", "--non-interactive",
	)
	cmd.Dir = st.ProjectRoot
	configureHiddenCmd(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return res, nil
	}
	cleaned := strings.TrimSpace(ansiEscapeRe.ReplaceAllString(outBuf.String(), ""))
	if cleaned == "" {
		return res, nil
	}
	res.Available = true
	res.Summary = cleaned
	return res, nil
}

func looksLikeUnityYAML(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	headLen := len(data)
	if headLen > 256 {
		headLen = 256
	}
	head := strings.TrimPrefix(string(data[:headLen]), "\xef\xbb\xbf")
	head = strings.TrimSpace(head)
	return strings.HasPrefix(head, "%YAML") || strings.Contains(head, "%TAG !u!")
}

func containsGitConflictMarkers(lf string) bool {
	hasStart := false
	hasMid := false
	for _, line := range strings.Split(lf, "\n") {
		if strings.HasPrefix(line, "<<<<<<<") {
			hasStart = true
		} else if line == "=======" {
			hasMid = true
		} else if strings.HasPrefix(line, ">>>>>>>") && (hasStart || hasMid) {
			return true
		}
	}
	return false
}
