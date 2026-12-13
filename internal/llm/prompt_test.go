package llm

import (
	"strings"
	"testing"

	"git-ai-commit/internal/gitutil"
)

func TestBuildInitialMessagesConventionalCommitsDefault(t *testing.T) {
	ctx := gitutil.ChangeContext{
		Branch:     "main",
		NameStatus: "M\tinternal/gui/server.go",
		Diff:       "+func handleBranchesList() {}",
	}

	msgs := BuildInitialMessages(ctx, GenerateOptions{Language: "zh", OneLine: false})
	if len(msgs) != 2 {
		t.Fatalf("期望 2 条消息，实际 %d", len(msgs))
	}
	sys := msgs[0].Content
	usr := msgs[1].Content

	for _, want := range []string{
		"Conventional Commits 1.0.0",
		"默认必须输出完整的 Conventional Commits 多行结构",
		"<body>",
		"BREAKING CHANGE",
		"\n- ",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("默认系统提示词缺少关键约束 %q", want)
		}
	}
	if !strings.Contains(usr, "分点正文说明") {
		t.Errorf("默认用户提示词应强调包含分点正文说明")
	}

	// 单行模式应严格禁止正文
	oneLineMsgs := BuildInitialMessages(ctx, GenerateOptions{Language: "zh", OneLine: true})
	if !strings.Contains(oneLineMsgs[0].Content, "禁止输出空行或任何正文") {
		t.Errorf("OneLine 模式应禁止输出正文")
	}
	if strings.Contains(oneLineMsgs[0].Content, "默认必须输出完整的 Conventional Commits 多行结构") {
		t.Errorf("OneLine 模式不应要求多行正文")
	}
}
