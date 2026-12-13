package gui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git-ai-commit/internal/gitutil"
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
