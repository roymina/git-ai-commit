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
		sb.WriteString(" 保持完整的「标题 + 空行 + 分点正文说明（必要时含脚注）」结构，内容具体充实。")
	}
	return sb.String()
}

func buildSystemPrompt(opts GenerateOptions) string {
	langRule := "标题（subject）、正文（body）和脚注说明必须使用清晰、自然的简体中文编写（保留准确的代码标识符、API 名称、命令和英文 scope）。"
	example := `标准输出示例：
feat(gui): 重构桌面面板为现代极简风格并新增分支管理

- 取消左侧边栏，改为顶部一体化导航栏并新增浅色/深色主题切换
- 将提交页重构为经典两栏布局，增大代码 Diff 预览区域并将低频选项收纳至弹出面板
- 新增本地与远程分支管理（切换、新建、重命名、合并、删除与 Fetch Prune）
- 补充 gitutil 分支引擎及 GUI 分支接口单元测试`
	if opts.OneLine {
		example = "标准输出示例：\nfeat(auth): 支持自定义模型 API 地址与密钥校验"
	}

	if opts.Language == "en" {
		langRule = "Write the subject, body, and footer in clear, imperative English (e.g., 'add', 'fix', 'refactor', not 'added' or 'fixes')."
		if opts.OneLine {
			example = "Example:\nfeat(auth): support custom model base URL and API key validation"
		} else {
			example = `Example:
feat(gui): redesign desktop workbench and add branch management

- replace the sidebar with a unified top navigation bar and light/dark theme switch
- convert the commit view into a two-column layout with a wider diff stage and options popover
- add local and remote branch operations (checkout, create, rename, merge, delete, fetch prune)
- add unit tests for gitutil branch operations and GUI branch endpoints`
		}
	}

	bodyRule := `- 默认必须输出完整的 Conventional Commits 多行结构：标题后空一行，撰写清晰充实的正文（body），不要只输出干瘪的单行标题。
- 正文使用 2-5 条 "- " 列表分点说明：写清改动了哪些模块/组件、具体实现或修复内容以及变更动机/解决的问题，避免空洞复述标题。
- 仅当本次变更确属极微小改动（如 1-2 行拼写修正或单行注释调整）时，才可精简为 1 条说明或省略正文。
- 脚注（footer，按需）：若存在不兼容/破坏性变更，在正文后空一行补充 "BREAKING CHANGE: <具体影响与迁移说明>"；若开发者提示或上下文明确包含 Issue/PR 编号，补充 "Refs: #<编号>" 或 "Closes: #<编号>"。`
	if opts.OneLine {
		bodyRule = "- 必须只输出唯一一行标题（subject），禁止输出空行或任何正文（body）与脚注。"
	}

	var sb strings.Builder
	sb.WriteString(`你是一位资深软件工程师，专门根据 Git 暂存区变更生成符合 Conventional Commits 1.0.0（约定式提交）规范的高质量 Git Commit Message。

必须严格遵守以下规则：
1. 标准结构（Conventional Commits 1.0.0）：
   <type>(<scope>): <subject>

   <body>

   <footer>（可选）
   - scope 为小写英文模块/领域名（如 cli、gui、gitutil、config、api、docs），尽量结合变更路径提供准确的 scope；仅在改动跨全仓且无法归类时省略括号写作 <type>: <subject>。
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
   - 准确、具体地概括本次改动的核心意图，禁止“更新代码”“修改文件”“优化功能”等空泛表述。
   - 建议控制在 50 个字符以内（最多不超过 72 个字符），末尾不要加句号（"." 或 "。"）。
4. 语言要求：
   - `)
	sb.WriteString(langRule)
	sb.WriteString("\n5. 正文（body）与脚注（footer）要求：\n")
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
		sb.WriteString("请根据以下 Git 暂存区变更生成单行 Conventional Commits（约定式提交）标题。\n\n")
	} else {
		sb.WriteString("请根据以下 Git 暂存区变更生成完整、详实的 Conventional Commits（约定式提交）信息（包含标准标题、空行和分点正文说明）。\n\n")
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
