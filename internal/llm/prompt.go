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
	sb.WriteString("\n\n严格遵守 Conventional Commits 1.0.0（约定式提交）规范，只输出最终的 commit message 纯文本，不要包含任何解释或 Markdown 代码块。")
	if opts.OneLine {
		sb.WriteString(" 仅输出单行标题，不要包含正文。")
	} else {
		sb.WriteString(" 保持「简洁标题 + 空行 + 2-3 条简短要点」的紧凑结构，表达精炼不啰嗦。")
	}
	return sb.String()
}

func buildSystemPrompt(opts GenerateOptions) string {
	langRule := "标题和正文使用简洁、自然的简体中文编写，措辞凝练不啰嗦（保留准确的代码标识符和英文 scope）。"
	example := `标准输出示例：
feat(gui): 重构桌面界面并新增分支管理

- 改为顶部一体化导航与浅色/深色主题切换
- 提交页重构为两栏布局并收纳低频选项
- 新增本地与远程分支切换、新建、合并及删除`
	if opts.OneLine {
		example = "标准输出示例：\nfeat(auth): 支持自定义模型 API 地址与密钥校验"
	}

	if opts.Language == "en" {
		langRule = "Write the subject and body in concise, imperative English (e.g., 'add', 'fix', 'refactor'). Keep every line brief and direct."
		if opts.OneLine {
			example = "Example:\nfeat(auth): support custom model base URL and API key validation"
		} else {
			example = `Example:
feat(gui): simplify desktop UI and add branch management

- switch to unified top navigation with light/dark theme toggle
- redesign commit view as two columns with options popover
- add local and remote branch checkout, create, merge, and delete`
		}
	}

	bodyRule := `- 默认输出紧凑的 Conventional Commits 多行结构：标题后空一行，附带 2-3 条简短的 "- " 要点列表。
- 每条要点控制在一句短话内（中文约 12-28 字），只概括核心变更，不要展开函数/参数等琐碎细节，也不要重复标题。
- 仅当改动非常小（如单一小修复或几行微调）时，精简为 1 条要点或仅保留标题。
- 仅在存在不兼容变更或上下文明确提及 Issue 时，才在末尾补充 "BREAKING CHANGE: ..." 或 "Refs: #..."。`
	if opts.OneLine {
		bodyRule = "- 必须只输出唯一一行标题（subject），禁止输出空行或任何正文（body）与脚注。"
	}

	var sb strings.Builder
	sb.WriteString(`你是一位资深软件工程师，专门根据 Git 暂存区变更生成符合 Conventional Commits 1.0.0（约定式提交）规范、精炼清晰的 Git Commit Message。

必须严格遵守以下规则：
1. 标准结构（Conventional Commits 1.0.0）：
   <type>(<scope>): <subject>

   <body>

   <footer>（按需）
   - scope 为小写英文模块名（如 cli、gui、gitutil、config、api、docs）；改动跨全仓时可省略括号写作 <type>: <subject>。
2. 允许的 type（仅限以下标准类型）：
   - feat: 新增功能
   - fix: 修复缺陷
   - docs: 仅文档变更
   - style: 格式/样式调整
   - refactor: 重构
   - perf: 性能优化
   - test: 测试变更
   - build: 构建或依赖变更
   - ci: CI/CD 变更
   - chore: 杂项维护
   - revert: 回滚提交
3. 标题（subject）要求：
   - 一句话精准概括核心改动，禁止“更新代码”“修改文件”等空泛表述。
   - 尽量精简在 35 字符以内（最多不超过 50 字符），末尾不要加句号（"." 或 "。"）。
4. 语言要求：
   - `)
	sb.WriteString(langRule)
	sb.WriteString("\n5. 正文（body）与长度控制：\n")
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
	if opts.OneLine {
		sb.WriteString("请根据以下 Git 暂存区变更生成简洁的单行 Conventional Commits（约定式提交）标题。\n\n")
	} else {
		sb.WriteString("请根据以下 Git 暂存区变更生成简洁、规范的 Conventional Commits（约定式提交）信息（标题 + 空行 + 2-3 条简短要点，控制篇幅不啰嗦）。\n\n")
	}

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
