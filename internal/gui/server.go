package gui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"git-ai-commit/internal/config"
	"git-ai-commit/internal/conflict"
	"git-ai-commit/internal/gitutil"
	"git-ai-commit/internal/llm"
	"git-ai-commit/internal/shellmenu"
	"git-ai-commit/internal/unity"
)

// Options 配置 GUI 服务的目标目录、默认页签与元信息。
type Options struct {
	Dir           string
	InitialAction string // "auto", "commit", "sync", "resolve", "settings"
	GUIExePath    string
	Version       string
	NoAutoExit    bool // 测试模式下关闭心跳自动退出
}

type backupSnapshot struct {
	RawBytes []byte
	EOL      string
}

// Server 提供本地回环 HTTP + SSE 服务，将前端桌面界面与核心 Git/AI 引擎桥接。
type Server struct {
	opts     Options
	token    string
	repo     *gitutil.Repo
	repoErr  error
	dir      string
	httpSrv  *http.Server
	listener net.Listener
	mux      *http.ServeMux

	mu              sync.Mutex
	lastPing        time.Time
	hasConnected    bool
	shutdownPending bool
	shutdownTimer   *time.Timer
	shutdownCh      chan struct{}
	shutdownOnce    sync.Once

	taskMu       sync.Mutex
	activeCancel context.CancelFunc

	backupMu sync.Mutex
	backups  map[string]backupSnapshot

	unityMu     sync.Mutex
	unityStatus unity.Status
	unityLoaded bool
}

// NewServer 初始化 GUI 本地服务（尚未绑定端口，测试可直接通过 Handler() 调用）。
func NewServer(opts Options) (*Server, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			dir = "."
		}
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	token, err := randomToken(24)
	if err != nil {
		return nil, err
	}

	repo, repoErr := gitutil.OpenRepo(dir)
	if repo == nil {
		repo = &gitutil.Repo{Dir: dir}
	}

	s := &Server{
		opts:       opts,
		token:      token,
		repo:       repo,
		repoErr:    repoErr,
		dir:        dir,
		mux:        http.NewServeMux(),
		lastPing:   time.Now(),
		shutdownCh: make(chan struct{}),
		backups:    make(map[string]backupSnapshot),
	}
	s.registerRoutes()
	return s, nil
}

// Token 返回本次启动的鉴权令牌（测试辅助使用）。
func (s *Server) Token() string {
	return s.token
}

// Handler 返回完整 HTTP 处理器。
func (s *Server) Handler() http.Handler {
	return s.mux
}

// StartAndRun 启动本地监听，唤起桌面窗口并阻塞直至窗口关闭或收到上下文取消。
func (s *Server) StartAndRun(ctx context.Context) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("启动本地 GUI 服务失败: %w", err)
	}
	s.listener = ln
	s.httpSrv = &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	url := fmt.Sprintf("http://%s/", ln.Addr().String())
	errCh := make(chan error, 1)
	go func() {
		if serr := s.httpSrv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			errCh <- serr
		}
		close(errCh)
	}()

	if err := LaunchDesktopWindow(url); err != nil {
		_ = s.httpSrv.Close()
		return err
	}

	if !s.opts.NoAutoExit {
		go s.watchHeartbeat()
	}

	select {
	case <-ctx.Done():
	case <-s.shutdownCh:
	case serr := <-errCh:
		if serr != nil {
			return serr
		}
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.httpSrv.Shutdown(shutCtx)
	return nil
}

func (s *Server) watchHeartbeat() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	startedAt := time.Now()
	for {
		select {
		case <-s.shutdownCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			connected := s.hasConnected
			last := s.lastPing
			s.mu.Unlock()

			if !connected {
				// 首次窗口冷启动给予 45 秒握手宽限
				if time.Since(startedAt) > 45*time.Second {
					s.triggerShutdown()
					return
				}
				continue
			}
			if time.Since(last) > 15*time.Second {
				s.triggerShutdown()
				return
			}
		}
	}
}

func (s *Server) triggerShutdown() {
	s.shutdownOnce.Do(func() {
		close(s.shutdownCh)
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/", s.handleIndex)
	s.mux.HandleFunc("/favicon.svg", s.handleFaviconSVG)
	s.mux.HandleFunc("/favicon.ico", s.handleFaviconICO)
	s.mux.HandleFunc("/assets/", s.handleAsset)

	// 生命周期心跳与退出
	s.mux.HandleFunc("/api/ping", s.withAuth(s.handlePing))
	s.mux.HandleFunc("/api/shutdown", s.withAuth(s.handleShutdown))

	// 仓库状态、Diff 与暂存
	s.mux.HandleFunc("/api/repo/status", s.withAuth(s.handleRepoStatus))
	s.mux.HandleFunc("/api/repo/diff", s.withAuth(s.handleRepoDiff))
	s.mux.HandleFunc("/api/repo/stage", s.withAuth(s.handleStage))
	s.mux.HandleFunc("/api/repo/unstage", s.withAuth(s.handleUnstage))
	s.mux.HandleFunc("/api/repo/stage-all", s.withAuth(s.handleStageAll))

	// AI 提交
	s.mux.HandleFunc("/api/commit/generate", s.withAuth(s.handleCommitGenerate))
	s.mux.HandleFunc("/api/commit/execute", s.withAuth(s.handleCommitExecute))

	// 流式 Pull / Push 与取消
	s.mux.HandleFunc("/api/git/pull", s.withAuth(s.handleGitPull))
	s.mux.HandleFunc("/api/git/push", s.withAuth(s.handleGitPush))
	s.mux.HandleFunc("/api/git/cancel", s.withAuth(s.handleGitCancel))

	// 本地与远程分支管理
	s.mux.HandleFunc("/api/branches", s.withAuth(s.handleBranchesList))
	s.mux.HandleFunc("/api/branches/checkout", s.withAuth(s.handleBranchCheckout))
	s.mux.HandleFunc("/api/branches/create", s.withAuth(s.handleBranchCreate))
	s.mux.HandleFunc("/api/branches/rename", s.withAuth(s.handleBranchRename))
	s.mux.HandleFunc("/api/branches/delete", s.withAuth(s.handleBranchDelete))
	s.mux.HandleFunc("/api/branches/merge", s.withAuth(s.handleBranchMerge))
	s.mux.HandleFunc("/api/branches/fetch", s.withAuth(s.handleBranchFetch))

	// AI 冲突解决全流程
	s.mux.HandleFunc("/api/conflicts", s.withAuth(s.handleConflictsList))
	s.mux.HandleFunc("/api/conflicts/resolve", s.withAuth(s.handleConflictResolve))
	s.mux.HandleFunc("/api/conflicts/diff", s.withAuth(s.handleConflictDiff))
	s.mux.HandleFunc("/api/conflicts/apply", s.withAuth(s.handleConflictApply))
	s.mux.HandleFunc("/api/conflicts/side", s.withAuth(s.handleConflictSide))
	s.mux.HandleFunc("/api/conflicts/restore", s.withAuth(s.handleConflictRestore))
	s.mux.HandleFunc("/api/conflicts/continue", s.withAuth(s.handleConflictContinue))
	s.mux.HandleFunc("/api/conflicts/abort", s.withAuth(s.handleConflictAbort))

	// 配置与右键菜单管理
	s.mux.HandleFunc("/api/config", s.withAuth(s.handleConfig))
	s.mux.HandleFunc("/api/config/test", s.withAuth(s.handleConfigTest))
	s.mux.HandleFunc("/api/menu/status", s.withAuth(s.handleMenuStatus))
	s.mux.HandleFunc("/api/menu/install", s.withAuth(s.handleMenuInstall))
	s.mux.HandleFunc("/api/menu/uninstall", s.withAuth(s.handleMenuUninstall))

	// Unity 工程探测、一键配置与 UnityYAMLMerge 智能冲突解决
	s.mux.HandleFunc("/api/unity/status", s.withAuth(s.handleUnityStatus))
	s.mux.HandleFunc("/api/unity/setup", s.withAuth(s.handleUnitySetup))
	s.mux.HandleFunc("/api/unity/resolve", s.withAuth(s.handleUnityResolve))
	s.mux.HandleFunc("/api/unity/resolve-all", s.withAuth(s.handleUnityResolveAll))
	s.mux.HandleFunc("/api/unity/explain", s.withAuth(s.handleUnityExplain))
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		tok := r.Header.Get("X-Gix-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if tok != s.token {
			writeJSONError(w, http.StatusUnauthorized, "未授权的本地访问请求")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	raw, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "加载界面资源失败", http.StatusInternalServerError)
		return
	}

	boot := map[string]string{
		"token":         s.token,
		"initialAction": s.opts.InitialAction,
		"version":       s.opts.Version,
		"dir":           s.dir,
	}
	bootJSON, _ := json.Marshal(boot)
	page := strings.Replace(string(raw), "__GIX_BOOT_JSON__", string(bootJSON), 1)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(page))
}

var (
	faviconICOOnce sync.Once
	faviconICOData []byte
)

func (s *Server) handleFaviconSVG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(shellmenu.IconSVG()))
}

func (s *Server) handleFaviconICO(w http.ResponseWriter, r *http.Request) {
	faviconICOOnce.Do(func() {
		faviconICOData, _ = shellmenu.IconICOBytes()
	})
	if len(faviconICOData) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(faviconICOData)
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/assets/")
	if name == "" || strings.Contains(name, "..") || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(webFS, "web/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch filepath.Ext(name) {
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	}
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hasConnected = true
	s.lastPing = time.Now()
	if s.shutdownTimer != nil {
		s.shutdownTimer.Stop()
		s.shutdownTimer = nil
		s.shutdownPending = false
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if !s.opts.NoAutoExit {
		s.mu.Lock()
		if !s.shutdownPending {
			s.shutdownPending = true
			// 预留 1.5 秒，若用户只是按 F5 刷新页面，下一次 /api/ping 会取消退出
			s.shutdownTimer = time.AfterFunc(1500*time.Millisecond, func() {
				s.triggerShutdown()
			})
		}
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRepoStatus(w http.ResponseWriter, r *http.Request) {
	// 每次刷新重新探测是否变成合法仓库
	if repo, err := gitutil.OpenRepo(s.dir); err == nil {
		s.repo = repo
		s.repoErr = nil
	}
	sum := s.repo.Summary()
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleRepoDiff(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	staged := r.URL.Query().Get("staged") == "1" || r.URL.Query().Get("staged") == "true"
	diff, err := s.repo.FileDiff(path, staged)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"path":   path,
		"staged": staged,
		"diff":   diff,
	})
}

func (s *Server) handleStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.StageFiles(req.Paths); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.repo.Summary())
}

func (s *Server) handleUnstage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.UnstageFiles(req.Paths); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.repo.Summary())
}

func (s *Server) handleStageAll(w http.ResponseWriter, r *http.Request) {
	if err := s.repo.StageAll(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.repo.Summary())
}

func (s *Server) handleCommitGenerate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Language        string `json:"language"`
		OneLine         bool   `json:"one_line"`
		HasOneLine      bool   `json:"has_one_line"`
		Hint            string `json:"hint"`
		ForceType       string `json:"force_type"`
		Feedback        string `json:"feedback"`
		PreviousMessage string `json:"previous_message"`
		AutoStageAll    bool   `json:"auto_stage_all"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg, err := s.loadEffectiveConfig(config.Overrides{
		Language:   req.Language,
		OneLine:    req.OneLine,
		HasOneLine: req.HasOneLine,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := cfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.AutoStageAll {
		if err := s.repo.StageAll(); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	changeCtx, err := s.repo.CollectStagedContext(cfg.MaxDiffChars)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	genOpts := llm.GenerateOptions{
		Language:    cfg.Language,
		OneLine:     cfg.OneLine,
		Hint:        req.Hint,
		ForceType:   req.ForceType,
		ExtraPrompt: cfg.ExtraPrompt,
	}
	messages := llm.BuildInitialMessages(changeCtx, genOpts)
	if strings.TrimSpace(req.Feedback) != "" && strings.TrimSpace(req.PreviousMessage) != "" {
		messages = append(messages,
			llm.Message{Role: "assistant", Content: req.PreviousMessage},
			llm.Message{Role: "user", Content: llm.BuildRevisionPrompt(req.Feedback, genOpts)},
		)
	}

	client := llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
	res, err := client.Complete(r.Context(), messages)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message":           res.Content,
		"prompt_tokens":     res.PromptTokens,
		"completion_tokens": res.CompletionTokens,
		"total_tokens":      res.TotalTokens,
		"diff_truncated":    changeCtx.DiffTruncated,
		"staged_count":      len(changeCtx.StagedFiles),
		"model":             cfg.Model,
	})
}

func (s *Server) handleCommitExecute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message  string `json:"message"`
		NoVerify bool   `json:"no_verify"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		writeJSONError(w, http.StatusBadRequest, "提交信息不能为空")
		return
	}
	out, err := s.repo.Commit(msg, req.NoVerify)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":      true,
		"output":  out,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleGitPull(w http.ResponseWriter, r *http.Request) {
	var req gitutil.PullOptions
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := s.beginStreamTask(r.Context())
	defer cancel()

	flusher := startSSE(w)
	sendSSE(w, flusher, "log", map[string]string{"line": fmt.Sprintf("$ git pull (%s)", defaultStr(req.Mode, "merge"))})

	res, err := s.repo.Pull(ctx, req, func(line string) {
		sendSSE(w, flusher, "log", map[string]string{"line": line})
	})

	errText := ""
	if err != nil {
		errText = err.Error()
	}
	sendSSE(w, flusher, "done", map[string]interface{}{
		"result":  res,
		"error":   errText,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleGitPush(w http.ResponseWriter, r *http.Request) {
	var req gitutil.PushOptions
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := s.beginStreamTask(r.Context())
	defer cancel()

	flusher := startSSE(w)
	sendSSE(w, flusher, "log", map[string]string{"line": "$ git push"})

	res, err := s.repo.Push(ctx, req, func(line string) {
		sendSSE(w, flusher, "log", map[string]string{"line": line})
	})

	errText := ""
	if err != nil {
		errText = err.Error()
	}
	sendSSE(w, flusher, "done", map[string]interface{}{
		"result":  res,
		"error":   errText,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleGitCancel(w http.ResponseWriter, r *http.Request) {
	s.taskMu.Lock()
	cancel := s.activeCancel
	s.taskMu.Unlock()
	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBranchesList(w http.ResponseWriter, r *http.Request) {
	list, err := s.repo.ListBranches()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleBranchCheckout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string `json:"name"`
		IsRemote  bool   `json:"is_remote"`
		LocalName string `json:"local_name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	checked, err := s.repo.CheckoutBranch(req.Name, req.IsRemote, req.LocalName)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"branch":   checked,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) handleBranchCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		StartPoint string `json:"start_point"`
		Checkout   *bool  `json:"checkout"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	checkout := true
	if req.Checkout != nil {
		checkout = *req.Checkout
	}
	if err := s.repo.CreateBranch(req.Name, req.StartPoint, checkout); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) handleBranchRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldName string `json:"old_name"`
		NewName string `json:"new_name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.RenameBranch(req.OldName, req.NewName); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) handleBranchDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string `json:"name"`
		ShortName string `json:"short_name"`
		Remote    string `json:"remote"`
		IsRemote  bool   `json:"is_remote"`
		Force     bool   `json:"force"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.IsRemote {
		remote := strings.TrimSpace(req.Remote)
		short := strings.TrimSpace(req.ShortName)
		if remote == "" && strings.Contains(req.Name, "/") {
			idx := strings.IndexByte(req.Name, '/')
			remote = req.Name[:idx]
			short = req.Name[idx+1:]
		}
		if _, err := s.repo.DeleteRemoteBranch(r.Context(), remote, short); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		unmerged, err := s.repo.DeleteLocalBranch(req.Name, req.Force)
		if err != nil {
			if unmerged {
				writeJSON(w, http.StatusConflict, map[string]interface{}{
					"error":    err.Error(),
					"unmerged": true,
				})
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) handleBranchMerge(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source string `json:"source"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.repo.MergeBranch(r.Context(), req.Source)
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       res.Success,
		"result":   res,
		"error":    errText,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) handleBranchFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Remote string `json:"remote"`
	}
	_ = decodeJSON(r, &req)
	out, err := s.repo.FetchPrune(r.Context(), req.Remote)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	branches, _ := s.repo.ListBranches()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":       true,
		"output":   out,
		"summary":  s.repo.Summary(),
		"branches": branches,
	})
}

func (s *Server) beginStreamTask(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	s.taskMu.Lock()
	if s.activeCancel != nil {
		s.activeCancel()
	}
	s.activeCancel = cancel
	s.taskMu.Unlock()

	return ctx, func() {
		cancel()
		s.taskMu.Lock()
		s.activeCancel = nil
		s.taskMu.Unlock()
	}
}

func (s *Server) handleConflictsList(w http.ResponseWriter, r *http.Request) {
	files, meta, err := conflict.LoadAllConflicts(s.repo)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	unitySt := s.getUnityStatus(r.Context(), false)
	conflict.AnnotateUnityAssets(files, unitySt)
	// 首次加载时记录原始冲突备份，便于用户随时恢复
	for _, f := range files {
		s.ensureBackup(f.Path, f.EOL)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"meta":  meta,
		"files": files,
		"unity": unitySt,
	})
}

func (s *Server) handleConflictResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path            string `json:"path"`
		Feedback        string `json:"feedback"`
		PreviousContent string `json:"previous_content"`
		PreviousExplain string `json:"previous_explain"`
		UnityExplain    string `json:"unity_explain"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	cfg, err := s.loadEffectiveConfig(config.Overrides{})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := cfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	cf, meta, err := s.findConflictFile(req.Path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.ensureBackup(cf.Path, cf.EOL)

	extraPrompt := cfg.ExtraPrompt
	unitySt := s.getUnityStatus(r.Context(), false)
	if unitySt.IsUnityProject {
		if ok, _, label := unity.ClassifyAsset(cf.Path, unitySt.ProjectRelPath); ok {
			var sb strings.Builder
			if strings.TrimSpace(extraPrompt) != "" {
				sb.WriteString(strings.TrimSpace(extraPrompt))
				sb.WriteString("\n\n")
			}
			sb.WriteString(fmt.Sprintf("注意：当前文件是 %s（Unity YAML 序列化格式）。请严格保持 YAML 缩进、--- !u! 对象头、fileID 与 guid 引用完整无损坏，不要擅自改动无关节点的 fileID。", label))
			if strings.TrimSpace(req.UnityExplain) != "" {
				sb.WriteString("\n\n以下是 Unity CLI 解析出的对象/组件级语义差异说明，请以此为准进行合并：\n")
				sb.WriteString(strings.TrimSpace(req.UnityExplain))
			}
			extraPrompt = sb.String()
		}
	}

	client := llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
	outcome, err := conflict.ResolveFileWithAI(r.Context(), client, cf, meta, conflict.ResolveOptions{
		Language:         cfg.Language,
		ExtraPrompt:      extraPrompt,
		MaxFullFileRunes: cfg.MaxDiffChars,
		Feedback:         req.Feedback,
		PreviousContent:  req.PreviousContent,
		PreviousExplain:  req.PreviousExplain,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Server) handleConflictDiff(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldText string `json:"old_text"`
		NewText string `json:"new_text"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	diff := conflict.ComputeLineDiff(req.OldText, req.NewText, 3)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"diff":        diff,
		"has_markers": conflict.HasConflictMarkers(req.NewText),
	})
}

func (s *Server) handleConflictApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		EOL        string `json:"eol"`
		TrailingNL bool   `json:"trailing_nl"`
		Stage      bool   `json:"stage"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.EOL == "" {
		req.EOL = "\n"
	}
	s.ensureBackup(req.Path, req.EOL)

	if err := conflict.WriteAndStageResolved(s.repo, req.Path, req.Content, req.EOL, req.TrailingNL, req.Stage); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":      true,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleConflictSide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
		Side string `json:"side"` // "ours", "theirs", "delete"
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.ensureBackup(req.Path, "\n")
	if err := s.repo.CheckoutConflictSide(req.Path, req.Side); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":      true,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleConflictRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.backupMu.Lock()
	snap, ok := s.backups[req.Path]
	s.backupMu.Unlock()
	if !ok {
		writeJSONError(w, http.StatusNotFound, "没有找到该文件的原始冲突备份")
		return
	}
	absPath := filepath.Join(s.repo.Dir, filepath.FromSlash(req.Path))
	if err := os.WriteFile(absPath, snap.RawBytes, 0o644); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("恢复原始文件失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":          true,
		"raw_content": strings.ReplaceAll(string(snap.RawBytes), "\r\n", "\n"),
	})
}

func (s *Server) handleConflictContinue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CommitMessage string `json:"commit_message"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	out, hasMore, err := s.repo.ContinueOperation(r.Context(), req.CommitMessage)
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":                 err == nil,
		"output":             out,
		"has_more_conflicts": hasMore,
		"error":              errText,
		"summary":            s.repo.Summary(),
	})
}

func (s *Server) handleConflictAbort(w http.ResponseWriter, r *http.Request) {
	out, err := s.repo.AbortOperation(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":      true,
		"output":  out,
		"summary": s.repo.Summary(),
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		res, err := config.Load(s.repoRootOrEmpty(), config.Overrides{})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		userCfg, userPath, existed, _ := config.LoadUserFile()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"effective":           res.Config,
			"effective_key_mask":  config.MaskAPIKey(res.Config.APIKey),
			"user_config":         userCfg,
			"user_config_path":    userPath,
			"user_config_existed": existed,
			"project_config_path": res.ProjectConfigPath,
			"project_found":       res.ProjectFound,
		})

	case http.MethodPost:
		var req struct {
			BaseURL      string  `json:"base_url"`
			APIKey       string  `json:"api_key"`
			KeepAPIKey   bool    `json:"keep_api_key"`
			Model        string  `json:"model"`
			Language     string  `json:"language"`
			MaxDiffChars int     `json:"max_diff_chars"`
			TimeoutSec   int     `json:"timeout_sec"`
			Temperature  float64 `json:"temperature"`
			OneLine      bool    `json:"one_line"`
			ExtraPrompt  string  `json:"extra_prompt"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg, _, _, err := config.LoadUserFile()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := config.SetKey(&cfg, "base-url", req.BaseURL); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !req.KeepAPIKey {
			cfg.APIKey = strings.TrimSpace(req.APIKey)
		}
		if err := config.SetKey(&cfg, "model", req.Model); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := config.SetKey(&cfg, "lang", req.Language); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.MaxDiffChars > 0 {
			if err := config.SetKey(&cfg, "max-diff", fmt.Sprintf("%d", req.MaxDiffChars)); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if req.TimeoutSec > 0 {
			if err := config.SetKey(&cfg, "timeout", fmt.Sprintf("%d", req.TimeoutSec)); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if err := config.SetKey(&cfg, "temperature", fmt.Sprintf("%.2f", req.Temperature)); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg.OneLine = req.OneLine
		cfg.ExtraPrompt = strings.TrimSpace(req.ExtraPrompt)

		savedPath, err := config.SaveUserFile(cfg)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":   true,
			"path": savedPath,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "不支持的请求方法")
	}
}

func (s *Server) handleConfigTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BaseURL    string `json:"base_url"`
		APIKey     string `json:"api_key"`
		KeepAPIKey bool   `json:"keep_api_key"`
		Model      string `json:"model"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	_ = decodeJSON(r, &req)

	overrides := config.Overrides{
		BaseURL:    req.BaseURL,
		Model:      req.Model,
		TimeoutSec: req.TimeoutSec,
	}
	if !req.KeepAPIKey && strings.TrimSpace(req.APIKey) != "" {
		overrides.APIKey = req.APIKey
	}

	cfg, err := s.loadEffectiveConfig(overrides)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := cfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	client := llm.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Temperature, cfg.TimeoutSec)
	start := time.Now()
	res, err := client.TestConnection(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":         true,
		"reply":      res.Content,
		"elapsed_ms": time.Since(start).Milliseconds(),
		"endpoint":   llm.BuildChatCompletionsURL(cfg.BaseURL),
		"model":      cfg.Model,
	})
}

func (s *Server) handleMenuStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, shellmenu.Status())
}

func (s *Server) handleMenuInstall(w http.ResponseWriter, r *http.Request) {
	exePath := strings.TrimSpace(s.opts.GUIExePath)
	if exePath == "" {
		if self, err := os.Executable(); err == nil {
			exePath = self
		}
	}
	if err := shellmenu.Install(exePath); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, shellmenu.Status())
}

func (s *Server) handleMenuUninstall(w http.ResponseWriter, r *http.Request) {
	if err := shellmenu.Uninstall(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, shellmenu.Status())
}

func (s *Server) getUnityStatus(ctx context.Context, forceRefresh bool) unity.Status {
	s.unityMu.Lock()
	if !forceRefresh && s.unityLoaded {
		st := s.unityStatus
		s.unityMu.Unlock()
		return st
	}
	s.unityMu.Unlock()

	st := unity.Detect(ctx, s.repo)
	s.unityMu.Lock()
	s.unityStatus = st
	s.unityLoaded = true
	s.unityMu.Unlock()
	return st
}

func (s *Server) setUnityStatus(st unity.Status) {
	s.unityMu.Lock()
	s.unityStatus = st
	s.unityLoaded = true
	s.unityMu.Unlock()
}

func (s *Server) handleUnityStatus(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	st := s.getUnityStatus(r.Context(), force)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUnitySetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	var req struct {
		FixProjectSettings *bool `json:"fix_project_settings"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	fixPS := true
	if req.FixProjectSettings != nil {
		fixPS = *req.FixProjectSettings
	}
	res, err := unity.SetupWithCLI(r.Context(), s.repo, unity.SetupOptions{
		FixProjectSettings: fixPS,
	})
	if err != nil {
		if res.Status.IsUnityProject {
			s.setUnityStatus(res.Status)
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.setUnityStatus(res.Status)
	writeJSON(w, http.StatusOK, res)
}

type unityResolveAPIItem struct {
	Path            string              `json:"path"`
	AssetKind       string              `json:"asset_kind,omitempty"`
	AssetLabel      string              `json:"asset_label,omitempty"`
	Mode            string              `json:"mode"`
	Clean           bool                `json:"clean"`
	HasConflicts    bool                `json:"has_conflicts"`
	AutoApplied     bool                `json:"auto_applied"`
	ExitCode        int                 `json:"exit_code"`
	ResolvedContent string              `json:"resolved_content,omitempty"`
	Explanation     string              `json:"explanation,omitempty"`
	SemanticExplain string              `json:"semantic_explain,omitempty"`
	Warning         string              `json:"warning,omitempty"`
	Error           string              `json:"error,omitempty"`
	Diff            []conflict.DiffLine `json:"diff,omitempty"`
}

func (s *Server) handleUnityResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	var req struct {
		Path      string `json:"path"`
		AutoApply *bool  `json:"auto_apply"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	autoApply := true
	if req.AutoApply != nil {
		autoApply = *req.AutoApply
	}

	cf, _, err := s.findConflictFile(req.Path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	st := s.getUnityStatus(r.Context(), false)
	if !st.IsUnityProject || !st.Ready {
		st = s.getUnityStatus(r.Context(), true)
	}
	if !st.IsUnityProject {
		writeJSONError(w, http.StatusBadRequest, "当前仓库未检测到 Unity 工程")
		return
	}
	if !st.Ready {
		writeJSONError(w, http.StatusBadRequest, "Unity 智能合并尚未配置就绪，请先点击顶栏 Unity 徽标完成配置")
		return
	}

	s.ensureBackup(cf.Path, cf.EOL)
	mres, err := unity.ResolveAsset(r.Context(), s.repo, st, cf.Path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	item := unityResolveAPIItem{
		Path:            mres.Path,
		AssetKind:       mres.AssetKind,
		AssetLabel:      mres.AssetLabel,
		Mode:            "unity-yaml-merge",
		Clean:           mres.Clean,
		HasConflicts:    mres.HasConflicts,
		ExitCode:        mres.ExitCode,
		ResolvedContent: mres.MergedContent,
		Explanation:     mres.Explanation,
		SemanticExplain: mres.SemanticExplain,
		Warning:         mres.Warning,
		Diff:            conflict.ComputeLineDiff(cf.RawContent, mres.MergedContent, 3),
	}

	if mres.Clean && autoApply {
		if werr := conflict.WriteAndStageResolved(s.repo, cf.Path, mres.MergedContent, cf.EOL, cf.TrailingNL, true); werr != nil {
			writeJSONError(w, http.StatusBadRequest, werr.Error())
			return
		}
		item.AutoApplied = true
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"item":             item,
		"path":             item.Path,
		"asset_kind":       item.AssetKind,
		"asset_label":      item.AssetLabel,
		"mode":             item.Mode,
		"clean":            item.Clean,
		"has_conflicts":    item.HasConflicts,
		"auto_applied":     item.AutoApplied,
		"exit_code":        item.ExitCode,
		"resolved_content": item.ResolvedContent,
		"explanation":      item.Explanation,
		"semantic_explain": item.SemanticExplain,
		"warning":          item.Warning,
		"diff":             item.Diff,
		"summary":          s.repo.Summary(),
	})
}

func (s *Server) handleUnityResolveAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "仅支持 POST 请求")
		return
	}
	var req struct {
		AutoApply *bool `json:"auto_apply"`
	}
	_ = decodeJSON(r, &req)
	autoApply := true
	if req.AutoApply != nil {
		autoApply = *req.AutoApply
	}

	st := s.getUnityStatus(r.Context(), false)
	if !st.IsUnityProject || !st.Ready {
		st = s.getUnityStatus(r.Context(), true)
	}
	if !st.IsUnityProject || !st.Ready {
		writeJSONError(w, http.StatusBadRequest, "Unity 智能合并尚未配置就绪，无法批量执行")
		return
	}

	files, _, err := conflict.LoadAllConflicts(s.repo)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	conflict.AnnotateUnityAssets(files, st)

	var items []unityResolveAPIItem
	var cleanCount, appliedCount, conflictCount, errorCount int
	for _, cf := range files {
		if !cf.IsUnityAsset || cf.IsBinary || (cf.IsDeleteMod && len(cf.Hunks) == 0) {
			continue
		}
		s.ensureBackup(cf.Path, cf.EOL)
		mres, rerr := unity.ResolveAsset(r.Context(), s.repo, st, cf.Path)
		if rerr != nil {
			errorCount++
			items = append(items, unityResolveAPIItem{
				Path:       cf.Path,
				AssetKind:  cf.UnityAssetKind,
				AssetLabel: cf.UnityAssetLabel,
				Mode:       "unity-yaml-merge",
				Error:      rerr.Error(),
			})
			continue
		}

		item := unityResolveAPIItem{
			Path:            mres.Path,
			AssetKind:       mres.AssetKind,
			AssetLabel:      mres.AssetLabel,
			Mode:            "unity-yaml-merge",
			Clean:           mres.Clean,
			HasConflicts:    mres.HasConflicts,
			ExitCode:        mres.ExitCode,
			ResolvedContent: mres.MergedContent,
			Explanation:     mres.Explanation,
			SemanticExplain: mres.SemanticExplain,
			Warning:         mres.Warning,
			Diff:            conflict.ComputeLineDiff(cf.RawContent, mres.MergedContent, 3),
		}
		if mres.Clean {
			cleanCount++
			if autoApply {
				if werr := conflict.WriteAndStageResolved(s.repo, cf.Path, mres.MergedContent, cf.EOL, cf.TrailingNL, true); werr != nil {
					errorCount++
					item.Error = werr.Error()
				} else {
					item.AutoApplied = true
					appliedCount++
				}
			}
		} else if mres.HasConflicts {
			conflictCount++
		}
		items = append(items, item)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"total":          len(items),
		"clean_count":    cleanCount,
		"applied_count":  appliedCount,
		"conflict_count": conflictCount,
		"error_count":    errorCount,
		"items":          items,
		"summary":        s.repo.Summary(),
	})
}

func (s *Server) handleUnityExplain(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少 path 参数")
		return
	}
	st := s.getUnityStatus(r.Context(), false)
	exp, err := unity.ExplainConflict(r.Context(), s.repo, st, path)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, exp)
}

func (s *Server) findConflictFile(path string) (conflict.ConflictFile, gitutil.ConflictContextMeta, error) {
	files, meta, err := conflict.LoadAllConflicts(s.repo)
	if err != nil {
		return conflict.ConflictFile{}, meta, err
	}
	target := filepath.ToSlash(strings.TrimSpace(path))
	for _, f := range files {
		if filepath.ToSlash(f.Path) == target {
			return f, meta, nil
		}
	}
	return conflict.ConflictFile{}, meta, fmt.Errorf("未找到处于冲突状态的文件: %s", path)
}

func (s *Server) ensureBackup(relPath, eol string) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	if _, exists := s.backups[relPath]; exists {
		return
	}
	absPath := filepath.Join(s.repo.Dir, filepath.FromSlash(relPath))
	if data, err := os.ReadFile(absPath); err == nil {
		s.backups[relPath] = backupSnapshot{RawBytes: data, EOL: eol}
	}
}

func (s *Server) repoRootOrEmpty() string {
	if root, err := s.repo.Root(); err == nil {
		return root
	}
	return ""
}

func (s *Server) loadEffectiveConfig(o config.Overrides) (config.Config, error) {
	res, err := config.Load(s.repoRootOrEmpty(), o)
	if err != nil {
		return config.Config{}, err
	}
	return res.Config, nil
}

func startSSE(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	return flusher
}

func sendSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload interface{}) {
	data, _ := json.Marshal(payload)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	if flusher != nil {
		flusher.Flush()
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst interface{}) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, context.Canceled) {
		if err.Error() == "EOF" {
			return nil
		}
		return fmt.Errorf("解析请求参数失败: %w", err)
	}
	return nil
}

func randomToken(byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func defaultStr(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}
