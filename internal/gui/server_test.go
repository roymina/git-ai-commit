package gui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"git-ai-commit/internal/conflict"
	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/unity"
)

func TestGUIServerAuthAndConflictFlow(t *testing.T) {
	if !gitutil.IsGitAvailable() {
		t.Skip("系统未安装 git")
	}

	// 1. 搭建模拟大模型服务
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{"message": {"content": "<explanation>\n合并两边端口与超时配置。\n</explanation>\n<resolved_content>\nport=8080\ntimeout=45\n</resolved_content>"}}],
			"usage": {"prompt_tokens": 80, "completion_tokens": 25, "total_tokens": 105}
		}`))
	}))
	defer llmSrv.Close()

	t.Setenv("GIT_AI_COMMIT_BASE_URL", llmSrv.URL+"/v1")
	t.Setenv("GIT_AI_COMMIT_API_KEY", "sk-mock")
	t.Setenv("GIT_AI_COMMIT_MODEL", "mock-coder")

	// 2. 构造一个处于合并冲突状态的临时 Git 仓库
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

	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "cfg.ini"), []byte("port=80\ntimeout=10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "init")

	runGit("checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repoDir, "cfg.ini"), []byte("port=8080\ntimeout=30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "feature update")

	runGit("checkout", "-")
	if err := os.WriteFile(filepath.Join(repoDir, "cfg.ini"), []byte("port=9090\ntimeout=45\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "main update")

	// 触发合并冲突（预期返回非零退出码）
	mergeCmd := exec.Command("git", "merge", "feature")
	mergeCmd.Dir = repoDir
	_ = mergeCmd.Run()

	// 3. 初始化 GUI Server 并测试接口
	srv, err := NewServer(Options{Dir: repoDir, Version: "test", NoAutoExit: true})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	h := srv.Handler()

	// 无 Token 访问应被拒绝 (401)
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/repo/status", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("无 Token 应返回 401，实际 %d", unauthRec.Code)
	}

	callAPI := func(method, path string, body interface{}) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("X-Gix-Token", srv.Token())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 验证状态接口检测到 1 个冲突
	rec := callAPI(http.MethodGet, "/api/repo/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/repo/status 返回异常: %d %s", rec.Code, rec.Body.String())
	}
	var sum gitutil.RepoSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.ConflictCount != 1 || sum.ConflictOp != gitutil.ConflictOpMerge {
		t.Fatalf("预期检测到 1 个 merge 冲突，实际 count=%d op=%s", sum.ConflictCount, sum.ConflictOp)
	}

	// 调用 AI 解决冲突接口
	rec = callAPI(http.MethodPost, "/api/conflicts/resolve", map[string]string{"path": "cfg.ini"})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/conflicts/resolve 失败: %d %s", rec.Code, rec.Body.String())
	}
	var resolveOut struct {
		Explanation     string `json:"explanation"`
		ResolvedContent string `json:"resolved_content"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resolveOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resolveOut.ResolvedContent, "port=8080") {
		t.Fatalf("AI 解决结果不符: %+v", resolveOut)
	}

	// 尝试写入含残留冲突标记的内容应被安全拦截 (400)
	badRec := callAPI(http.MethodPost, "/api/conflicts/apply", map[string]interface{}{
		"path":    "cfg.ini",
		"content": "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> feature\n",
		"stage":   true,
	})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("含残留冲突标记的写入应返回 400，实际 %d", badRec.Code)
	}

	// 应用合法合并结果并暂存
	applyRec := callAPI(http.MethodPost, "/api/conflicts/apply", map[string]interface{}{
		"path":        "cfg.ini",
		"content":     resolveOut.ResolvedContent,
		"eol":         "\n",
		"trailing_nl": true,
		"stage":       true,
	})
	if applyRec.Code != http.StatusOK {
		t.Fatalf("/api/conflicts/apply 失败: %d %s", applyRec.Code, applyRec.Body.String())
	}

	// 完成合并提交
	contRec := callAPI(http.MethodPost, "/api/conflicts/continue", map[string]string{
		"commit_message": "merge: resolve cfg.ini via AI",
	})
	if contRec.Code != http.StatusOK {
		t.Fatalf("/api/conflicts/continue 失败: %d %s", contRec.Code, contRec.Body.String())
	}
	var contRes struct {
		OK      bool                `json:"ok"`
		Summary gitutil.RepoSummary `json:"summary"`
	}
	_ = json.Unmarshal(contRec.Body.Bytes(), &contRes)
	if !contRes.OK || contRes.Summary.ConflictCount != 0 || contRes.Summary.ConflictOp != gitutil.ConflictOpNone {
		t.Fatalf("合并收尾后应无冲突: %+v", contRes)
	}
}

func TestGUIServerBranchEndpoints(t *testing.T) {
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

	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "init")

	srv, err := NewServer(Options{Dir: repoDir, Version: "test", NoAutoExit: true})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	h := srv.Handler()

	callAPI := func(method, path string, body interface{}) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("X-Gix-Token", srv.Token())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. 查询初始分支
	rec := callAPI(http.MethodGet, "/api/branches", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/branches 失败: %d %s", rec.Code, rec.Body.String())
	}
	var list gitutil.BranchListResult
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Local) != 1 || !list.Local[0].IsCurrent {
		t.Fatalf("初始本地分支列表异常: %+v", list)
	}
	mainBranch := list.Current

	// 2. 创建并切换到新分支
	rec = callAPI(http.MethodPost, "/api/branches/create", map[string]interface{}{
		"name":     "feat/ui-refresh",
		"checkout": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/branches/create 失败: %d %s", rec.Code, rec.Body.String())
	}

	// 在新分支提交改动
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "feat: branch edit")

	// 3. 重命名分支
	rec = callAPI(http.MethodPost, "/api/branches/rename", map[string]string{
		"old_name": "feat/ui-refresh",
		"new_name": "feat/clean-ui",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/branches/rename 失败: %d %s", rec.Code, rec.Body.String())
	}

	// 4. 切回主分支
	rec = callAPI(http.MethodPost, "/api/branches/checkout", map[string]interface{}{
		"name": mainBranch,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/branches/checkout 失败: %d %s", rec.Code, rec.Body.String())
	}

	// 5. 普通删除未合并分支应返回 409 unmerged=true
	rec = callAPI(http.MethodPost, "/api/branches/delete", map[string]interface{}{
		"name":  "feat/clean-ui",
		"force": false,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("未合并分支普通删除应返回 409，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 6. 合并该分支到主分支，再普通删除
	rec = callAPI(http.MethodPost, "/api/branches/merge", map[string]string{
		"source": "feat/clean-ui",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/branches/merge 失败: %d %s", rec.Code, rec.Body.String())
	}
	rec = callAPI(http.MethodPost, "/api/branches/delete", map[string]interface{}{
		"name":  "feat/clean-ui",
		"force": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("合并后删除分支应成功: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGUIServerUnityFlow(t *testing.T) {
	if !gitutil.IsGitAvailable() {
		t.Skip("系统未安装 git")
	}
	if runtime.GOOS != "windows" {
		t.Skip("mock .cmd 脚本仅在 Windows 下执行")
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
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")

	writeF("ProjectSettings/ProjectVersion.txt", "m_EditorVersion: 6000.0.43f1\n")
	writeF("ProjectSettings/EditorSettings.asset", "%YAML 1.1\nEditorSettings:\n  m_SerializationMode: 2\n")
	writeF("ProjectSettings/VersionControlSettings.asset", "%YAML 1.1\nVersionControlSettings:\n  m_Mode: Visible Meta Files\n")
	writeF("Assets/Scenes/Main.unity", "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: Hero\n")
	runGit("add", "-A")
	runGit("commit", "-m", "init unity repo")

	runGit("checkout", "-b", "feat/scene")
	writeF("Assets/Scenes/Main.unity", "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: HeroTheirs\n")
	runGit("add", "-A")
	runGit("commit", "-m", "theirs scene")

	runGit("checkout", "-")
	writeF("Assets/Scenes/Main.unity", "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: HeroOurs\n")
	runGit("add", "-A")
	runGit("commit", "-m", "ours scene")

	// 制造冲突
	mergeCmd := exec.Command("git", "merge", "feat/scene")
	mergeCmd.Dir = repoDir
	_ = mergeCmd.Run()

	// 在仓库局部配置指向 mock UnityYAMLMerge 脚本（合并后退出码 0）
	// 调用格式: mock merge -h -p --force --fallback none <base> <theirs> <ours> <dest>（shift 一次后 %9 为 dest）
	mockYM := filepath.Join(t.TempDir(), "UnityYAMLMerge.cmd")
	if err := os.WriteFile(mockYM, []byte("@echo off\r\n"+
		"shift\r\n"+
		"echo %%YAML 1.1> \"%~9\"\r\n"+
		"echo --- !u!1 ^&100>> \"%~9\"\r\n"+
		"echo GameObject:>> \"%~9\"\r\n"+
		"echo   m_Name: HeroMerged>> \"%~9\"\r\n"+
		"exit /b 0\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("config", "--local", "mergetool.unityyamlmerge.cmd", "'"+filepath.ToSlash(mockYM)+"' merge -p \"$BASE\" \"$REMOTE\" \"$LOCAL\" \"$MERGED\"")

	srv, err := NewServer(Options{Dir: repoDir, Version: "test", NoAutoExit: true})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	h := srv.Handler()

	callAPI := func(method, path string, body interface{}) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("X-Gix-Token", srv.Token())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. 检查 /api/unity/status
	rec := callAPI(http.MethodGet, "/api/unity/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/unity/status 失败: %d %s", rec.Code, rec.Body.String())
	}
	var ust unity.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &ust); err != nil {
		t.Fatal(err)
	}
	if !ust.IsUnityProject || !ust.Ready || ust.EditorVersion != "6000.0.43f1" {
		t.Fatalf("Unity 状态异常: %+v", ust)
	}

	// 2. 检查 /api/conflicts 已标注 is_unity_asset
	rec = callAPI(http.MethodGet, "/api/conflicts", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/conflicts 失败: %d %s", rec.Code, rec.Body.String())
	}
	var cResp struct {
		Files []conflict.ConflictFile `json:"files"`
		Unity unity.Status            `json:"unity"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cResp); err != nil {
		t.Fatal(err)
	}
	if len(cResp.Files) != 1 || !cResp.Files[0].IsUnityAsset || cResp.Files[0].UnityAssetKind != "scene" {
		t.Fatalf("冲突列表未正确标注 Unity 场景资产: %+v", cResp.Files)
	}

	// 3. 调用 /api/unity/resolve，干净合并应自动应用并暂存
	rec = callAPI(http.MethodPost, "/api/unity/resolve", map[string]interface{}{
		"path":       "Assets/Scenes/Main.unity",
		"auto_apply": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/unity/resolve 失败: %d %s", rec.Code, rec.Body.String())
	}
	var rResp struct {
		Clean       bool                `json:"clean"`
		AutoApplied bool                `json:"auto_applied"`
		Summary     gitutil.RepoSummary `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rResp); err != nil {
		t.Fatal(err)
	}
	if !rResp.Clean || !rResp.AutoApplied || rResp.Summary.ConflictCount != 0 {
		t.Fatalf("预期干净合并后自动应用并清除冲突: %+v", rResp)
	}

	// 校验磁盘内容已写入合并结果
	disk, _ := os.ReadFile(filepath.Join(repoDir, "Assets", "Scenes", "Main.unity"))
	if !strings.Contains(string(disk), "HeroMerged") {
		t.Fatalf("工作区文件未写入合并结果: %s", string(disk))
	}
}

func TestGUIServerPerFileConflictAndUndoFlow(t *testing.T) {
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

	writeF("a.txt", []byte("a=base\n"))
	writeF("b.txt", []byte("b=base\n"))
	writeF("del.txt", []byte("del=base\n"))
	writeF("img.bin", []byte{0x00, 0x01, 0x02})
	runGit("add", "-A")
	runGit("commit", "-m", "init")

	runGit("checkout", "-b", "feat/multi")
	writeF("a.txt", []byte("a=theirs\n"))
	writeF("b.txt", []byte("b=theirs\n"))
	writeF("del.txt", []byte("del=theirs\n"))
	writeF("img.bin", []byte{0x00, 0x09, 0x08})
	runGit("add", "-A")
	runGit("commit", "-m", "theirs changes")

	runGit("checkout", "-")
	writeF("a.txt", []byte("a=ours\n"))
	writeF("b.txt", []byte("b=ours\n"))
	runGit("rm", "del.txt")
	writeF("img.bin", []byte{0x00, 0x04, 0x05})
	runGit("add", "-A")
	runGit("commit", "-m", "ours changes")

	mergeCmd := exec.Command("git", "merge", "feat/multi")
	mergeCmd.Dir = repoDir
	_ = mergeCmd.Run()

	srv, err := NewServer(Options{Dir: repoDir, Version: "test", NoAutoExit: true})
	if err != nil {
		t.Fatalf("NewServer 失败: %v", err)
	}
	h := srv.Handler()

	callAPI := func(method, path string, body interface{}) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("X-Gix-Token", srv.Token())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	type conflictsResp struct {
		Files    []conflict.ConflictFile  `json:"files"`
		Resolved []ResolvedConflictRecord `json:"resolved"`
	}
	getConflicts := func() conflictsResp {
		t.Helper()
		rec := callAPI(http.MethodGet, "/api/conflicts", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("/api/conflicts 失败: %d %s", rec.Code, rec.Body.String())
		}
		var out conflictsResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. 初始应有 4 个未解决冲突、0 个已解决
	initState := getConflicts()
	if len(initState.Files) != 4 || len(initState.Resolved) != 0 {
		t.Fatalf("初始冲突数量异常: files=%d resolved=%d", len(initState.Files), len(initState.Resolved))
	}

	// 2. 使用 /api/conflicts/batch-side 逐文件混合选择策略：a.txt->ours, b.txt->theirs, img.bin->ours
	batchRec := callAPI(http.MethodPost, "/api/conflicts/batch-side", map[string]interface{}{
		"items": []map[string]string{
			{"path": "a.txt", "side": "ours"},
			{"path": "b.txt", "side": "theirs"},
			{"path": "img.bin", "side": "ours"},
		},
	})
	if batchRec.Code != http.StatusOK {
		t.Fatalf("/api/conflicts/batch-side 失败: %d %s", batchRec.Code, batchRec.Body.String())
	}

	afterBatch := getConflicts()
	if len(afterBatch.Files) != 1 || afterBatch.Files[0].Path != "del.txt" {
		t.Fatalf("批量选择后应只剩 del.txt，实际 %+v", afterBatch.Files)
	}
	if len(afterBatch.Resolved) != 3 {
		t.Fatalf("期望 3 条已解决记录，实际 %+v", afterBatch.Resolved)
	}

	// 校验磁盘内容与策略一致
	aDisk, _ := os.ReadFile(filepath.Join(repoDir, "a.txt"))
	bDisk, _ := os.ReadFile(filepath.Join(repoDir, "b.txt"))
	if strings.TrimSpace(string(aDisk)) != "a=ours" || strings.TrimSpace(string(bDisk)) != "b=theirs" {
		t.Fatalf("文件内容与所选版本不符: a=%q b=%q", string(aDisk), string(bDisk))
	}

	// 3. 撤销 b.txt，验证其精准恢复为未解决冲突，并改选 ours
	undoRec := callAPI(http.MethodPost, "/api/conflicts/restore", map[string]string{"path": "b.txt"})
	if undoRec.Code != http.StatusOK {
		t.Fatalf("撤销 b.txt 失败: %d %s", undoRec.Code, undoRec.Body.String())
	}
	afterUndo := getConflicts()
	if len(afterUndo.Files) != 2 || len(afterUndo.Resolved) != 2 {
		t.Fatalf("撤销后应为 2 未解决 / 2 已解决，实际 files=%d resolved=%d", len(afterUndo.Files), len(afterUndo.Resolved))
	}

	// 4. 测试批量撤销全部已解决文件
	batchUndoRec := callAPI(http.MethodPost, "/api/conflicts/batch-restore", map[string]interface{}{"paths": []string{}})
	if batchUndoRec.Code != http.StatusOK {
		t.Fatalf("批量撤销失败: %d %s", batchUndoRec.Code, batchUndoRec.Body.String())
	}
	afterBatchUndo := getConflicts()
	if len(afterBatchUndo.Files) != 4 || len(afterBatchUndo.Resolved) != 0 {
		t.Fatalf("全部撤销后应回到 4 未解决 / 0 已解决，实际 files=%d resolved=%d", len(afterBatchUndo.Files), len(afterBatchUndo.Resolved))
	}

	// 5. 全部使用 batch-side 解决（全部保留 theirs），然后完成合并提交并确认会话已清空
	finalBatch := callAPI(http.MethodPost, "/api/conflicts/batch-side", map[string]interface{}{
		"paths": []string{"a.txt", "b.txt", "del.txt", "img.bin"},
		"side":  "theirs",
	})
	if finalBatch.Code != http.StatusOK {
		t.Fatalf("最终批量选择失败: %d %s", finalBatch.Code, finalBatch.Body.String())
	}
	beforeCont := getConflicts()
	if len(beforeCont.Files) != 0 || len(beforeCont.Resolved) != 4 {
		t.Fatalf("收尾前应为 0 未解决 / 4 已解决，实际 files=%d resolved=%d", len(beforeCont.Files), len(beforeCont.Resolved))
	}

	contRec := callAPI(http.MethodPost, "/api/conflicts/continue", map[string]string{"commit_message": "merge: per-file choices"})
	if contRec.Code != http.StatusOK {
		t.Fatalf("完成合并失败: %d %s", contRec.Code, contRec.Body.String())
	}
	afterCont := getConflicts()
	if len(afterCont.Files) != 0 || len(afterCont.Resolved) != 0 {
		t.Fatalf("合并完成后应清空会话记录，实际 files=%d resolved=%d", len(afterCont.Files), len(afterCont.Resolved))
	}
}
