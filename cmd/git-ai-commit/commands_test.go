package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"git-ai-commit/internal/conflict"
	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/unity"
)

func TestParseCLIConflictAction(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		total   int
		want    cliConflictAction
		wantErr bool
	}{
		{
			name:  "空输入默认处理下一个",
			input: "",
			total: 3,
			want:  cliConflictAction{Kind: "next"},
		},
		{
			name:  "纯编号进入单文件菜单",
			input: "2",
			total: 3,
			want:  cliConflictAction{Kind: "select", Indices: []int{1}},
		},
		{
			name:  "空格与逗号混合编号保留本地",
			input: "o 1,3 2",
			total: 4,
			want:  cliConflictAction{Kind: "ours", Indices: []int{0, 2, 1}},
		},
		{
			name:  "区间范围保留传入",
			input: "t 2-4",
			total: 4,
			want:  cliConflictAction{Kind: "theirs", Indices: []int{1, 2, 3}},
		},
		{
			name:  "全部保留本地",
			input: "ours all",
			total: 3,
			want:  cliConflictAction{Kind: "ours", All: true},
		},
		{
			name:  "撤销指定文件",
			input: "r 1",
			total: 3,
			want:  cliConflictAction{Kind: "undo", Indices: []int{0}},
		},
		{
			name:  "全部撤销",
			input: "undo *",
			total: 3,
			want:  cliConflictAction{Kind: "undo", All: true},
		},
		{
			name:  "AI 合并指定文件",
			input: "a 2",
			total: 3,
			want:  cliConflictAction{Kind: "ai", Indices: []int{1}},
		},
		{
			name:  "Unity 合并指定文件",
			input: "u 1",
			total: 2,
			want:  cliConflictAction{Kind: "unity", Indices: []int{0}},
		},
		{
			name:  "完成与退出",
			input: "f",
			total: 2,
			want:  cliConflictAction{Kind: "finish"},
		},
		{
			name:  "退出",
			input: "q",
			total: 2,
			want:  cliConflictAction{Kind: "quit"},
		},
		{
			name:    "编号越界报错",
			input:   "5",
			total:   3,
			wantErr: true,
		},
		{
			name:    "缺少编号参数报错",
			input:   "o",
			total:   3,
			wantErr: true,
		},
		{
			name:    "倒序区间报错",
			input:   "t 3-1",
			total:   4,
			wantErr: true,
		},
		{
			name:    "未知命令报错",
			input:   "xyz 1",
			total:   3,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCLIConflictAction(tc.input, tc.total)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望返回错误，实际 got=%+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("解析结果不符: got=%+v want=%+v", got, tc.want)
			}
		})
	}
}

func TestCLIConflictSessionCaptureAndUndo(t *testing.T) {
	if !gitutil.IsGitAvailable() {
		t.Skip("系统未安装 git")
	}

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	writeF := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	writeF("one.txt", "v=0\n")
	runGit("add", "-A")
	runGit("commit", "-m", "base")

	runGit("checkout", "-b", "branch-b")
	writeF("one.txt", "v=theirs\n")
	runGit("add", "-A")
	runGit("commit", "-m", "theirs")

	runGit("checkout", "-")
	writeF("one.txt", "v=ours\n")
	runGit("add", "-A")
	runGit("commit", "-m", "ours")

	mergeCmd := exec.Command("git", "merge", "branch-b")
	mergeCmd.Dir = repoDir
	_ = mergeCmd.Run()

	repo, err := gitutil.OpenRepo(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := conflict.LoadAllConflicts(repo)
	if err != nil || len(files) != 1 {
		t.Fatalf("预期加载 1 个冲突文件: len=%d err=%v", len(files), err)
	}
	unitySt := unity.Detect(context.Background(), repo)
	items := captureCLIConflictItems(repo, files)
	if len(items) != 1 || len(items[0].StageEntries) < 2 {
		t.Fatalf("CLI 快照采集异常: %+v", items)
	}

	if err := repo.CheckoutConflictSide("one.txt", "ours"); err != nil {
		t.Fatal(err)
	}
	items[0].Resolved = true
	items[0].Strategy = "ours"

	if err := restoreCLIConflictItem(repo, unitySt, items[0]); err != nil {
		t.Fatalf("CLI 撤销失败: %v", err)
	}
	if items[0].Resolved || items[0].Strategy != "" {
		t.Fatalf("撤销后状态应复位: %+v", items[0])
	}
	left, _ := repo.ConflictFilePaths()
	if len(left) != 1 || left[0] != "one.txt" {
		t.Fatalf("撤销后仓库应重新存在 one.txt 冲突，实际 %v", left)
	}
}
