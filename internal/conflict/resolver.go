package conflict

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/llm"
	"git-ai-commit/internal/unity"
)

// ResolveOptions 控制单次大模型冲突解决的参数。
type ResolveOptions struct {
	Language          string
	ExtraPrompt       string
	MaxFullFileRunes  int
	Feedback          string // 可选：多轮追问时的修改指令
	PreviousContent   string // 可选：上一轮模型生成的结果
	PreviousExplain   string
}

// ResolveOutcome 保存大模型单文件解决的完整结果。
type ResolveOutcome struct {
	Path             string     `json:"path"`
	Explanation      string     `json:"explanation"`
	ResolvedContent  string     `json:"resolved_content"`
	Mode             string     `json:"mode"` // "full-file" 或 "per-hunk"
	Diff             []DiffLine `json:"diff"`
	PromptTokens     int        `json:"prompt_tokens"`
	CompletionTokens int        `json:"completion_tokens"`
	TotalTokens      int        `json:"total_tokens"`
	Warning          string     `json:"warning,omitempty"`
}

// LoadConflictFile 从指定仓库读取单个冲突文件的磁盘内容、冲突块与 3-Way Stage 版本。
func LoadConflictFile(repo *gitutil.Repo, status gitutil.FileStatus) (ConflictFile, error) {
	cf := ConflictFile{
		Path:        status.Path,
		StatusCode:  status.StatusCode,
		EOL:         "\n",
		TrailingNL:  true,
		IsDeleteMod: status.StatusCode == "DU" || status.StatusCode == "UD" || status.StatusCode == "DD",
	}

	if baseBytes, ok := repo.StageBlob(1, status.Path); ok && !IsBinary(baseBytes) {
		cf.BaseText = strings.ReplaceAll(string(baseBytes), "\r\n", "\n")
	}
	if oursBytes, ok := repo.StageBlob(2, status.Path); ok {
		cf.HasOurs = true
		if IsBinary(oursBytes) {
			cf.IsBinary = true
		} else {
			cf.OursText = strings.ReplaceAll(string(oursBytes), "\r\n", "\n")
		}
	}
	if theirsBytes, ok := repo.StageBlob(3, status.Path); ok {
		cf.HasTheirs = true
		if IsBinary(theirsBytes) {
			cf.IsBinary = true
		} else {
			cf.TheirsText = strings.ReplaceAll(string(theirsBytes), "\r\n", "\n")
		}
	}

	absPath := filepath.Join(repo.Dir, filepath.FromSlash(status.Path))
	rawBytes, err := os.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) && cf.IsDeleteMod {
			return cf, nil
		}
		return cf, fmt.Errorf("读取冲突文件 %s 失败: %w", status.Path, err)
	}

	if IsBinary(rawBytes) {
		cf.IsBinary = true
		return cf, nil
	}

	rawStr := string(rawBytes)
	cf.EOL = DetectEOL(rawStr)
	lf := strings.ReplaceAll(rawStr, "\r\n", "\n")
	cf.TrailingNL = strings.HasSuffix(lf, "\n")
	cf.RawContent = lf
	cf.Hunks = ParseHunks(lf, 35)
	return cf, nil
}

// LoadAllConflicts 加载当前仓库中所有未解决的冲突文件。
func LoadAllConflicts(repo *gitutil.Repo) ([]ConflictFile, gitutil.ConflictContextMeta, error) {
	meta := repo.ConflictContextMeta()
	statuses, err := repo.ConflictFiles()
	if err != nil {
		return nil, meta, err
	}
	files := make([]ConflictFile, 0, len(statuses))
	for _, st := range statuses {
		cf, err := LoadConflictFile(repo, st)
		if err != nil {
			return nil, meta, err
		}
		files = append(files, cf)
	}
	return files, meta, nil
}

// AnnotateUnityAssets 为处于 Unity 工程内的冲突文件标注资产类型元数据。
func AnnotateUnityAssets(files []ConflictFile, st unity.Status) {
	if !st.IsUnityProject {
		return
	}
	for i := range files {
		if ok, kind, label := unity.ClassifyAsset(files[i].Path, st.ProjectRelPath); ok {
			files[i].IsUnityAsset = true
			files[i].UnityAssetKind = kind
			files[i].UnityAssetLabel = label
		}
	}
}

// ResolveFileWithAI 调用大模型解决单个文本冲突文件；自动在整文件模式与逐 Hunk 精准模式之间切换。
func ResolveFileWithAI(
	ctx context.Context,
	client *llm.Client,
	cf ConflictFile,
	meta gitutil.ConflictContextMeta,
	opts ResolveOptions,
) (ResolveOutcome, error) {
	if cf.IsBinary {
		return ResolveOutcome{}, errors.New("二进制文件不支持大模型文本合并，请直接选择保留本地 (Ours) 或远端 (Theirs)")
	}
	if cf.IsDeleteMod && len(cf.Hunks) == 0 {
		return ResolveOutcome{}, errors.New("删除/修改冲突（DU/UD）请直接选择保留修改版或确认删除")
	}

	maxFull := opts.MaxFullFileRunes
	if maxFull < 16000 {
		maxFull = 16000
	}

	// 整文件模式（或无标准 Hunk 标记但需要 AI 审查融合时）
	totalRunes := utf8.RuneCountInString(cf.RawContent)
	if totalRunes <= maxFull || len(cf.Hunks) == 0 {
		return resolveFullFile(ctx, client, cf, meta, opts)
	}
	return resolvePerHunk(ctx, client, cf, meta, opts)
}

func resolveFullFile(
	ctx context.Context,
	client *llm.Client,
	cf ConflictFile,
	meta gitutil.ConflictContextMeta,
	opts ResolveOptions,
) (ResolveOutcome, error) {
	baseText := cf.BaseText
	// 若 Base 过大，则不整份附加，避免 token 爆炸
	if utf8.RuneCountInString(baseText) > 8000 {
		baseText = ""
	}

	messages := llm.BuildConflictFileMessages(llm.ConflictFilePromptInput{
		Path:        cf.Path,
		StatusCode:  cf.StatusCode,
		Meta:        meta,
		RawContent:  cf.RawContent,
		BaseContent: baseText,
		ExtraPrompt: opts.ExtraPrompt,
		Language:    opts.Language,
	})

	if strings.TrimSpace(opts.Feedback) != "" && opts.PreviousContent != "" {
		prevAssistant := fmt.Sprintf("<explanation>\n%s\n</explanation>\n<resolved_content>\n%s\n</resolved_content>",
			opts.PreviousExplain, opts.PreviousContent)
		messages = append(messages,
			llm.Message{Role: "assistant", Content: prevAssistant},
			llm.Message{Role: "user", Content: llm.BuildConflictRevisionPrompt(opts.Feedback, false)},
		)
	}

	res, err := client.CompleteRaw(ctx, messages)
	if err != nil {
		return ResolveOutcome{}, err
	}

	parsed, err := llm.ParseConflictResolution(res.Content)
	if err != nil {
		return ResolveOutcome{}, fmt.Errorf("解析大模型冲突解决结果失败: %w", err)
	}

	resolved := strings.ReplaceAll(parsed.Content, "\r\n", "\n")
	if cf.TrailingNL && resolved != "" && !strings.HasSuffix(resolved, "\n") {
		resolved += "\n"
	}

	warning := ""
	if HasConflictMarkers(resolved) {
		warning = "检测到输出中仍残留 Git 冲突标记，请在应用前人工检查或要求 AI 重新解决。"
	}

	return ResolveOutcome{
		Path:             cf.Path,
		Explanation:      defaultExplanation(parsed.Explanation),
		ResolvedContent:  resolved,
		Mode:             "full-file",
		Diff:             ComputeLineDiff(cf.RawContent, resolved, 3),
		PromptTokens:     res.PromptTokens,
		CompletionTokens: res.CompletionTokens,
		TotalTokens:      res.TotalTokens,
		Warning:          warning,
	}, nil
}

func resolvePerHunk(
	ctx context.Context,
	client *llm.Client,
	cf ConflictFile,
	meta gitutil.ConflictContextMeta,
	opts ResolveOptions,
) (ResolveOutcome, error) {
	resolvedMap := make(map[int]string, len(cf.Hunks))
	var explanations []string
	var totalPrompt, totalCompletion, totalTokens int

	for _, h := range cf.Hunks {
		messages := llm.BuildConflictHunkMessages(llm.ConflictHunkPromptInput{
			Path:          cf.Path,
			HunkIndex:     h.Index,
			TotalHunks:    len(cf.Hunks),
			Meta:          meta,
			ContextBefore: h.ContextBefore,
			OursLabel:     h.OursLabel,
			OursContent:   h.OursContent,
			BaseContent:   h.BaseContent,
			TheirsLabel:   h.TheirsLabel,
			TheirsContent: h.TheirsContent,
			ContextAfter:  h.ContextAfter,
			ExtraPrompt:   opts.ExtraPrompt,
			Language:      opts.Language,
		})
		if strings.TrimSpace(opts.Feedback) != "" {
			messages = append(messages, llm.Message{
				Role:    "user",
				Content: llm.BuildConflictRevisionPrompt(opts.Feedback, true),
			})
		}

		res, err := client.CompleteRaw(ctx, messages)
		if err != nil {
			return ResolveOutcome{}, fmt.Errorf("解决第 %d/%d 处冲突块失败: %w", h.Index+1, len(cf.Hunks), err)
		}
		totalPrompt += res.PromptTokens
		totalCompletion += res.CompletionTokens
		totalTokens += res.TotalTokens

		parsed, err := llm.ParseConflictResolution(res.Content)
		if err != nil {
			return ResolveOutcome{}, fmt.Errorf("解析第 %d 处冲突块结果失败: %w", h.Index+1, err)
		}
		resolvedMap[h.Index] = parsed.Content
		if parsed.Explanation != "" {
			explanations = append(explanations, fmt.Sprintf("[冲突 #%d] %s", h.Index+1, parsed.Explanation))
		}
	}

	merged, err := ApplyHunkResolutions(cf.RawContent, cf.Hunks, resolvedMap)
	if err != nil {
		return ResolveOutcome{}, err
	}

	warning := ""
	if HasConflictMarkers(merged) {
		warning = "检测到合并结果中仍残留 Git 冲突标记，请检查后再应用。"
	}

	return ResolveOutcome{
		Path:             cf.Path,
		Explanation:      defaultExplanation(strings.Join(explanations, "\n")),
		ResolvedContent:  merged,
		Mode:             "per-hunk",
		Diff:             ComputeLineDiff(cf.RawContent, merged, 3),
		PromptTokens:     totalPrompt,
		CompletionTokens: totalCompletion,
		TotalTokens:      totalTokens,
		Warning:          warning,
	}, nil
}

// WriteAndStageResolved 安全校验后写回目标文件（保留原行尾风格）并可选执行 `git add`。
func WriteAndStageResolved(repo *gitutil.Repo, relPath, resolvedLF, eol string, trailingNL, stage bool) error {
	if HasConflictMarkers(resolvedLF) {
		return errors.New("内容中仍包含未清理的 Git 冲突标记（<<<<<<< / ======= / >>>>>>>），已阻止写入")
	}
	absPath := filepath.Join(repo.Dir, filepath.FromSlash(relPath))
	// 安全检查：防止越界路径写入仓库之外
	cleanRepo := filepath.Clean(repo.Dir)
	cleanAbs := filepath.Clean(absPath)
	relCheck, err := filepath.Rel(cleanRepo, cleanAbs)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return fmt.Errorf("非法文件路径: %s", relPath)
	}

	finalContent := RestoreEOL(resolvedLF, eol, trailingNL)
	perm := os.FileMode(0o644)
	if info, serr := os.Stat(cleanAbs); serr == nil {
		perm = info.Mode().Perm()
	}
	if err := os.WriteFile(cleanAbs, []byte(finalContent), perm); err != nil {
		return fmt.Errorf("写入解决结果失败 (%s): %w", relPath, err)
	}
	if stage {
		return repo.StageFiles([]string{relPath})
	}
	return nil
}

func defaultExplanation(s string) string {
	if strings.TrimSpace(s) == "" {
		return "大模型已完成冲突分析并生成合并后的代码，请结合差异对比核对关键逻辑。"
	}
	return strings.TrimSpace(s)
}
