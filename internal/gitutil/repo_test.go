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

func TestConflictStageSnapshotAndRestore(t *testing.T) {
	if !IsGitAvailable() {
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
	writeF := func(rel string, data []byte) {
		t.Helper()
		p := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")

	zhSpacePath := "中文目录/hello world.txt"
	binPath := "assets/icon.bin"
	duPath := "docs/old.txt"

	writeF(zhSpacePath, []byte("line=base\n"))
	writeF(binPath, []byte{0x00, 0x01, 0x02, 0x03})
	writeF(duPath, []byte("old-base\n"))
	runGit("add", "-A")
	runGit("commit", "-m", "base")

	runGit("checkout", "-b", "incoming")
	writeF(zhSpacePath, []byte("line=theirs\n"))
	writeF(binPath, []byte{0x00, 0x09, 0x09, 0x09})
	writeF(duPath, []byte("old-theirs-modified\n"))
	runGit("add", "-A")
	runGit("commit", "-m", "incoming changes")

	runGit("checkout", "-")
	writeF(zhSpacePath, []byte("line=ours\n"))
	writeF(binPath, []byte{0x00, 0x05, 0x05, 0x05})
	runGit("rm", duPath)
	runGit("add", "-A")
	runGit("commit", "-m", "ours changes")

	mergeCmd := exec.Command("git", "merge", "incoming")
	mergeCmd.Dir = repoDir
	_ = mergeCmd.Run()

	repo, err := OpenRepo(repoDir)
	if err != nil {
		t.Fatalf("OpenRepo 失败: %v", err)
	}

	// 采集全部 unmerged stage 条目
	allStages, err := repo.UnmergedStageEntries("")
	if err != nil {
		t.Fatalf("UnmergedStageEntries 失败: %v", err)
	}
	stageMap := make(map[string][]IndexStageEntry)
	for _, e := range allStages {
		stageMap[e.Path] = append(stageMap[e.Path], e)
	}
	for _, p := range []string{zhSpacePath, binPath, duPath} {
		if len(stageMap[p]) < 2 {
			t.Fatalf("期望路径 %q 至少有 2 条 unmerged stage，实际 %+v", p, stageMap[p])
		}
	}

	// 保存工作区原始字节
	origZh, _ := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(zhSpacePath)))
	origBin, _ := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(binPath)))
	origDU, _ := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(duPath)))

	// 分别解决三个冲突文件：含空格中文选 ours、二进制选 theirs、DU 选 ours（会执行 git rm）
	if err := repo.CheckoutConflictSide(zhSpacePath, "ours"); err != nil {
		t.Fatalf("zhSpacePath ours 失败: %v", err)
	}
	if err := repo.CheckoutConflictSide(binPath, "theirs"); err != nil {
		t.Fatalf("binPath theirs 失败: %v", err)
	}
	if err := repo.CheckoutConflictSide(duPath, "ours"); err != nil {
		t.Fatalf("duPath ours(delete) 失败: %v", err)
	}

	left, err := repo.ConflictFilePaths()
	if err != nil || len(left) != 0 {
		t.Fatalf("三个冲突解决后应无剩余冲突，实际 left=%v err=%v", left, err)
	}

	// 逐个通过 RestoreConflictIndex + 工作区写回撤销恢复
	for _, tc := range []struct {
		path string
		raw  []byte
	}{
		{zhSpacePath, origZh},
		{binPath, origBin},
		{duPath, origDU},
	} {
		if err := repo.RestoreConflictIndex(tc.path, stageMap[tc.path]); err != nil {
			t.Fatalf("RestoreConflictIndex(%q) 失败: %v", tc.path, err)
		}
		writeF(tc.path, tc.raw)
	}

	restoredPaths, err := repo.ConflictFilePaths()
	if err != nil || len(restoredPaths) != 3 {
		t.Fatalf("撤销后应恢复全部 3 个冲突文件，实际 %v (err=%v)", restoredPaths, err)
	}
	if b, ok := repo.StageBlob(2, zhSpacePath); !ok || !strings.Contains(string(b), "line=ours") {
		t.Fatalf("撤销后 zhSpacePath stage 2 异常: ok=%v body=%q", ok, string(b))
	}
	if b, ok := repo.StageBlob(3, duPath); !ok || !strings.Contains(string(b), "old-theirs-modified") {
		t.Fatalf("撤销后 duPath stage 3 异常: ok=%v body=%q", ok, string(b))
	}
}
