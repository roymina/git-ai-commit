package gitutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	input := "你好世界，这是一段包含中文和English的测试文本"
	got, truncated := TruncateUTF8(input, 6)
	if !truncated {
		t.Fatal("期望触发截断")
	}
	if !utf8.ValidString(got) {
		t.Fatal("截断结果不是合法的 UTF-8 字符串")
	}
	if !strings.HasPrefix(got, "你好世界，这") {
		t.Errorf("截断前缀不正确: %q", got)
	}

	got2, truncated2 := TruncateUTF8(input, 100)
	if truncated2 || got2 != input {
		t.Errorf("未超过上限时不应截断: truncated=%v, got=%q", truncated2, got2)
	}
}

func TestGitRepoWorkflow(t *testing.T) {
	if !IsGitAvailable() {
		t.Skip("系统未安装 git")
	}

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origDir) }()

	mustRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	mustRun("init")
	mustRun("config", "user.name", "Test User")
	mustRun("config", "user.email", "test@example.com")

	// 创建一个含中文名的新文件
	testFile := filepath.Join(tmpDir, "说明文档.md")
	if err := os.WriteFile(testFile, []byte("# 测试\n新增功能说明\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	root, err := RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot 失败: %v", err)
	}
	if root == "" {
		t.Fatal("RepoRoot 不应为空")
	}

	status, err := StatusShort()
	if err != nil || len(status) != 1 {
		t.Fatalf("期望检测到 1 个未暂存文件，实际 status=%v, err=%v", status, err)
	}

	if err := StageAll(); err != nil {
		t.Fatalf("StageAll 失败: %v", err)
	}

	ctx, err := CollectStagedContext(4000)
	if err != nil {
		t.Fatalf("CollectStagedContext 失败: %v", err)
	}
	if len(ctx.StagedFiles) != 1 || ctx.StagedFiles[0] != "说明文档.md" {
		t.Errorf("期望检测到中文文件名 说明文档.md，实际: %v", ctx.StagedFiles)
	}
	if !strings.Contains(ctx.Diff, "新增功能说明") {
		t.Errorf("diff 中应包含新增文本内容，实际: %q", ctx.Diff)
	}

	wantMsg := "docs(readme): 新增中文说明文档\n\n- 补充项目测试说明"
	if _, err := Commit(wantMsg, true); err != nil {
		t.Fatalf("Commit 失败: %v", err)
	}

	out, err := exec.Command("git", "log", "-1", "--pretty=%B").Output()
	if err != nil {
		t.Fatal(err)
	}
	gotMsg := strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
	if gotMsg != wantMsg {
		t.Errorf("提交记录不匹配:\n期望:\n%s\n实际:\n%s", wantMsg, gotMsg)
	}
}
