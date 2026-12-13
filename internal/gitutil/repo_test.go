package gitutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoPullPushAndConflictLifecycle(t *testing.T) {
	if !IsGitAvailable() {
		t.Skip("系统未安装 git")
	}

	base := t.TempDir()
	remoteDir := filepath.Join(base, "remote.git")
	cloneA := filepath.Join(base, "cloneA")
	cloneB := filepath.Join(base, "cloneB")

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v (in %s) failed: %v\n%s", args, dir, err, string(out))
		}
	}

	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(remoteDir, "init", "--bare")

	run(base, "clone", remoteDir, cloneA)
	run(cloneA, "config", "user.name", "Alice")
	run(cloneA, "config", "user.email", "alice@example.com")
	if err := os.WriteFile(filepath.Join(cloneA, "app.txt"), []byte("version=1\ntimeout=10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneA, "add", "-A")
	run(cloneA, "commit", "-m", "chore: initial commit")
	run(cloneA, "push", "-u", "origin", "HEAD")

	run(base, "clone", remoteDir, cloneB)
	run(cloneB, "config", "user.name", "Bob")
	run(cloneB, "config", "user.email", "bob@example.com")

	// Alice 在 cloneA 修改并推送
	if err := os.WriteFile(filepath.Join(cloneA, "app.txt"), []byte("version=2\ntimeout=30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneA, "add", "-A")
	run(cloneA, "commit", "-m", "feat: update timeout to 30")
	repoA, err := OpenRepo(cloneA)
	if err != nil {
		t.Fatalf("OpenRepo A 失败: %v", err)
	}
	pushResA, err := repoA.Push(context.Background(), PushOptions{}, nil)
	if err != nil || !pushResA.Success {
		t.Fatalf("cloneA Push 应成功: res=%+v err=%v", pushResA, err)
	}

	// Bob 在 cloneB 修改同一行并提交
	if err := os.WriteFile(filepath.Join(cloneB, "app.txt"), []byte("version=2\ntimeout=60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneB, "add", "-A")
	run(cloneB, "commit", "-m", "feat: update timeout to 60")

	repoB, err := OpenRepo(cloneB)
	if err != nil {
		t.Fatalf("OpenRepo B 失败: %v", err)
	}

	// 1. Bob 直接 Push 应被拒绝并标记 RejectedRemoteAhead
	pushResB, pushErr := repoB.Push(context.Background(), PushOptions{}, nil)
	if pushErr == nil || !pushResB.RejectedRemoteAhead {
		t.Fatalf("预期 cloneB Push 因远端领先被拒绝，实际 res=%+v err=%v", pushResB, pushErr)
	}

	// 2. Bob 执行 Pull（明确 merge 模式）应触发合并冲突
	pullResB, _ := repoB.Pull(context.Background(), PullOptions{ExtraArgs: []string{"--no-rebase"}}, nil)
	if !pullResB.HasConflicts || len(pullResB.ConflictFiles) != 1 || pullResB.ConflictFiles[0] != "app.txt" {
		t.Fatalf("预期 Pull 检测到 app.txt 冲突，实际 res=%+v", pullResB)
	}
	if pullResB.ConflictOp != ConflictOpMerge {
		t.Errorf("预期 ConflictOp=merge，实际 %s", pullResB.ConflictOp)
	}

	// 3. 验证 3-Way StageBlob 可正常读取 Base / Ours / Theirs
	baseBlob, ok1 := repoB.StageBlob(1, "app.txt")
	oursBlob, ok2 := repoB.StageBlob(2, "app.txt")
	theirsBlob, ok3 := repoB.StageBlob(3, "app.txt")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("期望 3-Way StageBlob 均可读取: ok1=%v ok2=%v ok3=%v", ok1, ok2, ok3)
	}
	if !strings.Contains(string(baseBlob), "timeout=10") ||
		!strings.Contains(string(oursBlob), "timeout=60") ||
		!strings.Contains(string(theirsBlob), "timeout=30") {
		t.Errorf("3-Way 内容不匹配:\nbase=%q\nours=%q\ntheirs=%q", string(baseBlob), string(oursBlob), string(theirsBlob))
	}

	// 4. 模拟解决冲突并暂存，随后 ContinueOperation 完成合并提交
	if err := os.WriteFile(filepath.Join(cloneB, "app.txt"), []byte("version=2\ntimeout=60\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := repoB.StageFiles([]string{"app.txt"}); err != nil {
		t.Fatalf("StageFiles 失败: %v", err)
	}
	_, hasMore, cerr := repoB.ContinueOperation(context.Background(), "merge: resolve timeout conflict")
	if cerr != nil || hasMore {
		t.Fatalf("ContinueOperation 失败: hasMore=%v err=%v", hasMore, cerr)
	}

	if repoB.ConflictOperation() != ConflictOpNone {
		t.Errorf("合并完成后 ConflictOperation 应为 none，实际 %s", repoB.ConflictOperation())
	}

	// 5. 解决合并后再次 Push 应成功
	pushResB2, err := repoB.Push(context.Background(), PushOptions{}, nil)
	if err != nil || !pushResB2.Success {
		t.Fatalf("解决冲突后重新 Push 应成功: res=%+v err=%v", pushResB2, err)
	}
}
