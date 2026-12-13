package llm

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"git-ai-commit/internal/gitutil"
)

// ConflictFilePromptInput 描述整文件模式提交给大模型的冲突上下文。
type ConflictFilePromptInput struct {
	Path        string
	StatusCode  string
	Meta        gitutil.ConflictContextMeta
	RawContent  string
	BaseContent string
	ExtraPrompt string
	Language    string
}

// ConflictHunkPromptInput 描述单 Hunk（超大文件精准解决）模式提交给大模型的上下文。
type ConflictHunkPromptInput struct {
	Path          string
	HunkIndex     int
	TotalHunks    int
	Meta          gitutil.ConflictContextMeta
	ContextBefore string
	OursLabel     string
	OursContent   string
	BaseContent   string
	TheirsLabel   string
	TheirsContent string
	ContextAfter  string
	ExtraPrompt   string
	Language      string
}

// ConflictResolution 保存从大模型响应中解析出的解决说明与最终合并代码。
type ConflictResolution struct {
	Explanation string `json:"explanation"`
	Content     string `json:"content"`
}

// BuildConflictFileMessages 构造整文件模式的冲突解决对话消息。
func BuildConflictFileMessages(in ConflictFilePromptInput) []Message {
	return []Message{
		{Role: "system", Content: buildConflictSystemPrompt(in.Language, in.ExtraPrompt, false)},
		{Role: "user", Content: buildConflictFileUserPrompt(in)},
	}
}

// BuildConflictHunkMessages 构造单个冲突块（Hunk）模式的对话消息。
func BuildConflictHunkMessages(in ConflictHunkPromptInput) []Message {
	return []Message{
		{Role: "system", Content: buildConflictSystemPrompt(in.Language, in.ExtraPrompt, true)},
		{Role: "user", Content: buildConflictHunkUserPrompt(in)},
	}
}

// BuildConflictRevisionPrompt 构造用户针对当前合并结果提出修改要求后的多轮追问消息。
func BuildConflictRevisionPrompt(feedback string, isHunk bool) string {
	target := "合并后的完整文件内容"
	if isHunk {
		target = "该冲突块合并后的最终代码片段"
	}
	return fmt.Sprintf(`请严格按以下开发者指令重新合并并输出最终结果：
%s

要求：
1. 必须继续使用 <explanation>...</explanation> 与 <resolved_content>...</resolved_content> 标签输出。
2. <resolved_content> 内只能包含最终可直接写入文件的%s，严禁包含 Markdown 代码围栏（如 `+"```"+`）或任何冲突标记（<<<<<<< / ======= / >>>>>>>）。`, strings.TrimSpace(feedback), target)
}

func buildConflictSystemPrompt(language, extraPrompt string, isHunk bool) string {
	expLang := "简体中文"
	if language == "en" {
		expLang = "concise English"
	}
	scopeRule := "你需要输出合并解决后的【完整文件内容】，严禁省略未冲突的原有代码、严禁使用 `// ...` 或省略号替代任何原有代码行！"
	if isHunk {
		scopeRule = "你只需要输出【该冲突块内部】合并后的最终代码片段（不要重复输出前后文上下文行，只替换冲突标记块本身）。"
	}

	var sb strings.Builder
	sb.WriteString(`你是一位经验丰富的资深软件工程师，专长于精确解决 Git 合并/变基冲突。

请遵循以下核心工程原则：
1. 仔细理解双方（Ours/本地 与 Theirs/传入）的改动意图，若提供了共同祖先（Base）版本，请通过三方对比判断每一侧是新增、修改还是删除。
2. 在逻辑兼容时优先智能融合双方的有效变更（如合并 import、同时保留两边独立新增的功能、参数校验或错误修复）；若语义互斥，选择更安全、完整、不破坏编译与业务一致性的方案，并在说明中明确提醒开发者。
3. 严禁修改与冲突无关的代码、注释、缩进或格式风格。
4. 最终代码中绝对禁止残留任何 Git 冲突标记行（<<<<<<<、|||||||、=======、>>>>>>>）。
5. `)
	sb.WriteString(scopeRule)
	sb.WriteString("\n6. 严格按如下哨兵标签格式输出，不要在标签外添加任何前言、后记或 Markdown 代码块围栏：\n")
	sb.WriteString("<explanation>\n用" + expLang + "简要说明合并思路（2-4 句话，交代保留了哪一侧改动及潜在注意事项）\n</explanation>\n")
	sb.WriteString("<resolved_content>\n此处直接放置最终纯文本代码内容（禁止再包裹 ``` 代码块）\n</resolved_content>\n")

	if strings.TrimSpace(extraPrompt) != "" {
		sb.WriteString("\n附加团队规范：\n")
		sb.WriteString(strings.TrimSpace(extraPrompt))
	}
	return sb.String()
}

func buildConflictFileUserPrompt(in ConflictFilePromptInput) string {
	var sb strings.Builder
	sb.WriteString("请解决以下 Git 文件的合并冲突。\n\n")
	sb.WriteString("文件路径: " + in.Path + "\n")
	if ext := strings.TrimPrefix(filepath.Ext(in.Path), "."); ext != "" {
		sb.WriteString("文件类型: " + ext + "\n")
	}
	writeConflictMeta(&sb, in.Meta)

	if strings.TrimSpace(in.BaseContent) != "" {
		sb.WriteString("\n--- 共同祖先版本（Base，仅作三方对比参考）---\n")
		sb.WriteString(in.BaseContent)
		if !strings.HasSuffix(in.BaseContent, "\n") {
			sb.WriteString("\n")
		}
		sb.WriteString("--- Base 结束 ---\n")
	}

	sb.WriteString("\n--- 当前含冲突标记的完整文件内容 ---\n")
	sb.WriteString(in.RawContent)
	if !strings.HasSuffix(in.RawContent, "\n") {
		sb.WriteString("\n")
	}
	sb.WriteString("--- 文件内容结束 ---\n")
	return sb.String()
}

func buildConflictHunkUserPrompt(in ConflictHunkPromptInput) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("请解决文件 %s 的第 %d/%d 处冲突块。\n\n", in.Path, in.HunkIndex+1, in.TotalHunks))
	writeConflictMeta(&sb, in.Meta)

	if in.ContextBefore != "" {
		sb.WriteString("\n--- 冲突块之前的上下文（仅供参考，不要包含在输出中）---\n")
		sb.WriteString(in.ContextBefore)
		if !strings.HasSuffix(in.ContextBefore, "\n") {
			sb.WriteString("\n")
		}
	}

	sb.WriteString("\n--- 本地侧变更 (Ours: " + in.OursLabel + ") ---\n")
	sb.WriteString(in.OursContent)
	if !strings.HasSuffix(in.OursContent, "\n") && in.OursContent != "" {
		sb.WriteString("\n")
	}

	if in.BaseContent != "" {
		sb.WriteString("\n--- 共同祖先内容 (Base) ---\n")
		sb.WriteString(in.BaseContent)
		if !strings.HasSuffix(in.BaseContent, "\n") {
			sb.WriteString("\n")
		}
	}

	sb.WriteString("\n--- 传入侧变更 (Theirs: " + in.TheirsLabel + ") ---\n")
	sb.WriteString(in.TheirsContent)
	if !strings.HasSuffix(in.TheirsContent, "\n") && in.TheirsContent != "" {
		sb.WriteString("\n")
	}

	if in.ContextAfter != "" {
		sb.WriteString("\n--- 冲突块之后的上下文（仅供参考，不要包含在输出中）---\n")
		sb.WriteString(in.ContextAfter)
		if !strings.HasSuffix(in.ContextAfter, "\n") {
			sb.WriteString("\n")
		}
	}

	return sb.String()
}

func writeConflictMeta(sb *strings.Builder, meta gitutil.ConflictContextMeta) {
	if meta.Operation != "" && meta.Operation != gitutil.ConflictOpNone {
		sb.WriteString("操作类型: " + string(meta.Operation) + "\n")
	}
	if meta.Branch != "" {
		sb.WriteString("当前分支: " + meta.Branch + "\n")
	}
	if meta.OursHead != "" {
		sb.WriteString("本地最新提交 (Ours): " + meta.OursHead + "\n")
	}
	if meta.TheirsHead != "" {
		sb.WriteString("传入提交 (Theirs): " + meta.TheirsHead + "\n")
	}
	if meta.MergeMsg != "" {
		sb.WriteString("合并说明: " + strings.Split(meta.MergeMsg, "\n")[0] + "\n")
	}
}

// ParseConflictResolution 从大模型原始输出中提取合并说明与合并后的纯代码内容。
// 优先解析 <explanation> / <resolved_content> 哨兵标签，兼容 JSON 与 Markdown 代码围栏回退。
func ParseConflictResolution(raw string) (ConflictResolution, error) {
	cleaned := StripThinkTags(raw)
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return ConflictResolution{}, fmt.Errorf("大模型返回内容为空")
	}

	// 1. 优先解析哨兵标签（对各种代码转义零干扰）
	exp, hasExp := extractTagContent(cleaned, "explanation")
	code, hasCode := extractTagContent(cleaned, "resolved_content")
	if hasCode {
		code = stripOptionalCodeFence(code)
		return ConflictResolution{
			Explanation: strings.TrimSpace(exp),
			Content:     code,
		}, nil
	}

	// 2. 兼容部分模型习惯返回 JSON 的情况
	jsonCandidate := stripOptionalCodeFence(trimmed)
	if strings.HasPrefix(jsonCandidate, "{") {
		var parsed struct {
			Explanation     string `json:"explanation"`
			ResolvedContent string `json:"resolved_content"`
			ResolvedCode    string `json:"resolved_code"`
			Content         string `json:"content"`
		}
		if err := json.Unmarshal([]byte(jsonCandidate), &parsed); err == nil {
			content := parsed.ResolvedContent
			if content == "" {
				content = parsed.ResolvedCode
			}
			if content == "" {
				content = parsed.Content
			}
			if content != "" {
				return ConflictResolution{
					Explanation: strings.TrimSpace(parsed.Explanation),
					Content:     content,
				}, nil
			}
		}
	}

	// 3. 回退兼容：提取 Markdown 代码块
	if idx := strings.Index(trimmed, "```"); idx >= 0 {
		prefixExp := strings.TrimSpace(trimmed[:idx])
		if hasExp && strings.TrimSpace(exp) != "" {
			prefixExp = strings.TrimSpace(exp)
		}
		block := extractFirstCodeFence(trimmed[idx:])
		return ConflictResolution{
			Explanation: prefixExp,
			Content:     block,
		}, nil
	}

	return ConflictResolution{
		Explanation: strings.TrimSpace(exp),
		Content:     cleaned,
	}, nil
}

func extractTagContent(s, tag string) (string, bool) {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(s, openTag)
	if start < 0 {
		return "", false
	}
	bodyStart := start + len(openTag)
	end := strings.LastIndex(s[bodyStart:], closeTag)
	if end < 0 {
		// 即使模型遗漏闭合标签，只要存在起始标签也尽力提取
		body := s[bodyStart:]
		return trimSingleBoundaryNewlines(body), true
	}
	body := s[bodyStart : bodyStart+end]
	return trimSingleBoundaryNewlines(body), true
}

func trimSingleBoundaryNewlines(s string) string {
	s = strings.TrimPrefix(s, "\n")
	s = strings.TrimSuffix(s, "\n")
	return s
}

func stripOptionalCodeFence(s string) string {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "```") {
		return s
	}
	lines := strings.Split(t, "\n")
	if len(lines) < 2 {
		return s
	}
	end := len(lines) - 1
	for end > 0 && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	if strings.TrimSpace(lines[end]) == "```" {
		return strings.Join(lines[1:end], "\n")
	}
	return strings.Join(lines[1:], "\n")
}

func extractFirstCodeFence(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "```" {
			return strings.Join(lines[1:i], "\n")
		}
	}
	return strings.Join(lines[1:], "\n")
}
