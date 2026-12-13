package gitutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepoBranchLifecycleAndRemoteManagement(t *testing.T) {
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

	// cloneA 初始化主分支并推送
	run(base, "clone", remoteDir, cloneA)
	run(cloneA, "config", "user.name", "Alice")
	run(cloneA, "config", "user.email", "alice@example.com")
	if err := os.WriteFile(filepath.Join(cloneA, "app.txt"), []byte("line=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneA, "add", "-A")
	run(cloneA, "commit", "-m", "chore: init")
	run(cloneA, "push", "-u", "origin", "HEAD")
	defaultBranch := (&Repo{Dir: cloneA}).CurrentBranch()

	// cloneA 创建远程特性分支 feature/remote-only 并推送
	run(cloneA, "checkout", "-b", "feature/remote-only")
	if err := os.WriteFile(filepath.Join(cloneA, "remote.txt"), []byte("from remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneA, "add", "-A")
	run(cloneA, "commit", "-m", "feat: add remote.txt")
	run(cloneA, "push", "-u", "origin", "feature/remote-only")
	run(cloneA, "checkout", defaultBranch)

	// cloneB 克隆仓库进行全面测试
	run(base, "clone", remoteDir, cloneB)
	run(cloneB, "config", "user.name", "Bob")
	run(cloneB, "config", "user.email", "bob@example.com")

	repoB, err := OpenRepo(cloneB)
	if err != nil {
		t.Fatalf("OpenRepo B 失败: %v", err)
	}

	// 1. 列出本地和远程分支（应过滤 origin/HEAD）
	list, err := repoB.ListBranches()
	if err != nil {
		t.Fatalf("ListBranches 失败: %v", err)
	}
	if list.Current != defaultBranch || len(list.Local) != 1 || !list.Local[0].IsCurrent {
		t.Fatalf("本地分支不符合预期: %+v", list)
	}
	hasRemoteFeature := false
	for _, rb := range list.Remote {
		if rb.ShortName == "HEAD" {
			t.Fatalf("不应包含远程 HEAD 符号引用: %+v", rb)
		}
		if rb.Name == "origin/feature/remote-only" && rb.Remote == "origin" && rb.ShortName == "feature/remote-only" {
			hasRemoteFeature = true
		}
	}
	if !hasRemoteFeature {
		t.Fatalf("未列出远程分支 origin/feature/remote-only: %+v", list.Remote)
	}

	// 2. 非法分支名应被拒绝
	if err := repoB.ValidateBranchName("-bad"); err == nil {
		t.Fatalf("应拒绝 '-' 开头的分支名")
	}
	if err := repoB.ValidateBranchName("bad name"); err == nil {
		t.Fatalf("应拒绝包含空格的分支名")
	}

	// 3. 检出远程分支为本地追踪分支
	checked, err := repoB.CheckoutBranch("origin/feature/remote-only", true, "")
	if err != nil || checked != "feature/remote-only" {
		t.Fatalf("检出远程分支失败: checked=%q err=%v", checked, err)
	}
	if repoB.CurrentBranch() != "feature/remote-only" {
		t.Fatalf("当前分支应为 feature/remote-only，实际 %s", repoB.CurrentBranch())
	}

	// 4. 新建本地分支、写入未合并提交、重命名
	if err := repoB.CreateBranch("dev-temp", "", true); err != nil {
		t.Fatalf("CreateBranch 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "app.txt"), []byte("line=dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneB, "add", "-A")
	run(cloneB, "commit", "-m", "feat: dev change")

	if err := repoB.RenameBranch("dev-temp", "dev-renamed"); err != nil {
		t.Fatalf("RenameBranch 失败: %v", err)
	}
	if repoB.CurrentBranch() != "dev-renamed" {
		t.Fatalf("重命名后当前分支应为 dev-renamed，实际 %s", repoB.CurrentBranch())
	}

	// 5. 禁止删除当前分支
	if _, err := repoB.DeleteLocalBranch("dev-renamed", false); err == nil {
		t.Fatalf("不应允许删除当前所在分支")
	}

	// 6. 切回默认分支并写入冲突改动，测试合并冲突检测
	if _, err := repoB.CheckoutBranch(defaultBranch, false, ""); err != nil {
		t.Fatalf("切回默认分支失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cloneB, "app.txt"), []byte("line=main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(cloneB, "add", "-A")
	run(cloneB, "commit", "-m", "feat: main change")

	mergeRes, mergeErr := repoB.MergeBranch(context.Background(), "dev-renamed")
	if mergeErr == nil || !mergeRes.HasConflicts || len(mergeRes.ConflictFiles) == 0 {
		t.Fatalf("预期合并产生冲突: res=%+v err=%v", mergeRes, mergeErr)
	}
	if _, err := repoB.AbortOperation(context.Background()); err != nil {
		t.Fatalf("AbortOperation 失败: %v", err)
	}

	// 7. 普通删除未合并本地分支应返回 unmerged=true，强制删除应成功
	unmerged, err := repoB.DeleteLocalBranch("dev-renamed", false)
	if err == nil || !unmerged {
		t.Fatalf("未合并分支普通删除应返回 unmerged=true: unmerged=%v err=%v", unmerged, err)
	}
	if _, err := repoB.DeleteLocalBranch("dev-renamed", true); err != nil {
		t.Fatalf("强制删除本地分支失败: %v", err)
	}

	// 8. 删除远程分支并 FetchPrune 验证已清理
	if _, err := repoB.DeleteRemoteBranch(context.Background(), "origin", "feature/remote-only"); err != nil {
		t.Fatalf("DeleteRemoteBranch 失败: %v", err)
	}
	if _, err := repoB.FetchPrune(context.Background(), ""); err != nil {
		t.Fatalf("FetchPrune 失败: %v", err)
	}
	afterList, err := repoB.ListBranches()
	if err != nil {
		t.Fatalf("ListBranches after delete 失败: %v", err)
	}
	for _, rb := range afterList.Remote {
		if rb.Name == "origin/feature/remote-only" {
			t.Fatalf("删除并 prune 后不应再存在 origin/feature/remote-only")
		}
	}
}
