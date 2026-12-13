package llm

import (
	"fmt"
	"strings"

	"git-ai-commit/internal/gitutil"
)

// GenerateOptions 控制本次生成 commit message 的附加要求。
type GenerateOptions struct {
	Language    string // "zh" 或 "en"
	OneLine     bool   // 仅输出单行标题
	Hint        string // 用户额外上下文提示
	ForceType   string // 强制指定 Conventional Commit type
	ExtraPrompt string // 配置文件中的附加规则
}

// BuildInitialMessages 构造首次生成 Conventional Commits 信息的对话消息。
func BuildInitialMessages(ctx gitutil.ChangeContext, opts GenerateOptions) []Message {
	return []Message{
		{Role: "system", Content: buildSystemPrompt(opts)},
		{Role: "user", Content: buildUserPrompt(ctx, opts)},
	}
}

// BuildRevisionPrompt 构造根据用户反馈重写 commit message 的追加消息。
func BuildRevisionPrompt(feedback string, opts GenerateOptions) string {
	var sb strings.Builder
	sb.WriteString("请根据以下修改意见重新生成 Git Commit Message：\n")
	sb.WriteString(strings.TrimSpace(feedback))
	sb.WriteString("\n\n严格遵守 Conventional Commits 规范，只输出最终的 commit message 纯文本，不要包含任何解释或 Markdown 代码块。")
	if opts.OneLine {
		sb.WriteString(" 仅输出单行标题，不要包含正文。")
	}
	return sb.String()
}

func buildSystemPrompt(opts GenerateOptions) string {
	langRule := "subject 和可选的 body 必须使用简洁、自然的简体中文编写（保留准确的代码标识符、专有名词和英文 scope）。"
	example := "示例：\nfeat(auth): 支持自定义模型 API 地址与密钥校验"
	if opts.Language == "en" {
		langRule = "Write the subject and optional body in concise, imperative English (e.g., 'add', 'fix', 'refactor', not 'added' or 'fixes')."
		example = "Example:\nfeat(auth): support custom model base URL and API key validation"
	}

	bodyRule := `- 当改动简单单一时，只输出一行标题即可，不需要冗余正文。
- 当改动涉及多个文件/模块、有重要设计动机或破坏性变更时，在标题后空一行，补充 2-4 条简洁的 "- " 列表正文说明改动要点与原因。
- 若存在破坏性变更，请在末尾补充 "BREAKING CHANGE: ..." 说明。`
	if opts.OneLine {
		bodyRule = "- 必须只输出唯一一行标题（subject），禁止输出空行或任何正文（body）与脚注。"
	}

	var sb strings.Builder
	sb.WriteString(`你是一位资深软件工程师，专门根据 Git 暂存区变更生成符合 Conventional Commits 1.0.0 规范的高质量 Git Commit Message。

必须严格遵守以下规则：
1. 格式规范：
   <type>(<scope>): <subject>
   （scope 为可选的小写英文模块名，如 cli、config、api、ui；若改动跨全局或无明确模块，可省略括号写作 <type>: <subject>）
2. 允许的 type（仅限以下标准类型）：
   - feat: 新增功能
   - fix: 修复缺陷
   - docs: 仅文档变更
   - style: 不影响代码逻辑的格式/样式调整
   - refactor: 重构（既不新增功能也不修复 bug）
   - perf: 性能优化
   - test: 新增或修改测试
   - build: 构建系统或外部依赖变更
   - ci: CI/CD 配置变更
   - chore: 其他不修改源码或测试的杂项维护
   - revert: 回滚历史提交
3. 标题（subject）要求：
   - 精炼准确地概括本次改动的核心意图，避免空泛表述（禁止“更新代码”“修改文件”等笼统描述）。
   - 控制在 50 个字符以内（最多不超过 72 个字符），末尾不要加句号（"." 或 "。"）。
4. 语言要求：
   - `)
	sb.WriteString(langRule)
	sb.WriteString("\n5. 正文（body）要求：\n")
	sb.WriteString(bodyRule)
	sb.WriteString("\n6. 输出要求：\n")
	sb.WriteString(`   - 只输出最终可直接用于 git commit 的纯文本 commit message。
   - 禁止输出 Markdown 代码块标记（如 ` + "```" + `）、引号包裹、前言解释或任何额外说明。
`)
	sb.WriteString(example)

	if strings.TrimSpace(opts.ForceType) != "" {
		sb.WriteString(fmt.Sprintf("\n7. 强制要求：本次提交的 <type> 必须使用 %q。", strings.TrimSpace(opts.ForceType)))
	}
	if strings.TrimSpace(opts.ExtraPrompt) != "" {
		sb.WriteString("\n8. 团队/用户自定义附加要求：\n")
		sb.WriteString(strings.TrimSpace(opts.ExtraPrompt))
	}
	return sb.String()
}

func buildUserPrompt(ctx gitutil.ChangeContext, opts GenerateOptions) string {
	var sb strings.Builder
	sb.WriteString("请根据以下 Git 暂存区变更生成标准的 Conventional Commit Message。\n\n")

	if ctx.Branch != "" {
		sb.WriteString("当前分支: " + ctx.Branch + "\n")
	}

	if strings.TrimSpace(opts.Hint) != "" {
		sb.WriteString("开发者补充背景: " + strings.TrimSpace(opts.Hint) + "\n")
	}

	if len(ctx.RecentCommits) > 0 {
		sb.WriteString("\n最近提交记录（仅作风格与 scope 命名参考）：\n")
		for _, c := range ctx.RecentCommits {
			sb.WriteString("- " + c + "\n")
		}
	}

	sb.WriteString("\n变更文件清单（git diff --cached --name-status）：\n")
	sb.WriteString(ctx.NameStatus)
	sb.WriteString("\n")

	if ctx.Stat != "" {
		sb.WriteString("\n变更统计（git diff --cached --stat）：\n")
		sb.WriteString(ctx.Stat)
		sb.WriteString("\n")
	}

	if ctx.Diff != "" {
		sb.WriteString("\n具体代码差异（git diff --cached）：\n")
		sb.WriteString(ctx.Diff)
		sb.WriteString("\n")
	}

	if ctx.DiffTruncated {
		sb.WriteString("\n注意：部分较长的 diff 内容已被截断，请结合变更文件清单和统计信息综合归纳。\n")
	}

	return sb.String()
}
