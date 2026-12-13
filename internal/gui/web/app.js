(() => {
  const boot = window.__GIX_BOOT__ || {};
  const TOKEN = boot.token || "";

  const state = {
    view: "commit",
    summary: null,
    selectedFile: null, // { path, staged }
    conflicts: [],
    conflictMeta: null,
    activeConflictPath: "",
    // 每个冲突文件的本地 AI 草案与编辑态缓存：path -> { content, explanation, warning, stats, diff }
    conflictDrafts: {},
    compareMode: "split",
    streaming: false,
    configLoaded: false,
  };

  const $ = (id) => document.getElementById(id);

  // ---------------- 网络请求与 SSE 工具 ----------------
  async function api(path, options = {}) {
    const headers = Object.assign({ "X-Gix-Token": TOKEN }, options.headers || {});
    if (options.body && typeof options.body === "object" && !(options.body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(options.body);
    }
    const resp = await fetch(path, { ...options, headers });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `请求失败 (${resp.status})`);
    }
    return data;
  }

  async function apiSSE(path, bodyObj, handlers) {
    const resp = await fetch(path, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-Gix-Token": TOKEN,
      },
      body: JSON.stringify(bodyObj || {}),
    });
    if (!resp.ok) {
      const errData = await resp.json().catch(() => ({}));
      throw new Error(errData.error || `请求失败 (${resp.status})`);
    }

    const reader = resp.body.getReader();
    const decoder = new TextDecoder("utf-8");
    let buffer = "";

    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      const chunks = buffer.split("\n\n");
      buffer = chunks.pop() || "";

      for (const chunk of chunks) {
        let evName = "message";
        let dataStr = "";
        for (const line of chunk.split("\n")) {
          if (line.startsWith("event:")) evName = line.slice(6).trim();
          else if (line.startsWith("data:")) dataStr += line.slice(5).trim();
        }
        if (!dataStr) continue;
        try {
          const payload = JSON.parse(dataStr);
          if (handlers && handlers[evName]) handlers[evName](payload);
        } catch (_) {}
      }
    }
  }

  // ---------------- 心跳保活与关闭优雅退出 ----------------
  function startLifecycle() {
    const ping = () => {
      fetch("/api/ping", { headers: { "X-Gix-Token": TOKEN } }).catch(() => {});
    };
    ping();
    setInterval(ping, 3000);
    window.addEventListener("beforeunload", () => {
      try {
        navigator.sendBeacon(`/api/shutdown?token=${encodeURIComponent(TOKEN)}`, "");
      } catch (_) {}
    });
  }

  function toast(msg, type = "info", duration = 3500) {
    const el = document.createElement("div");
    el.className = `toast ${type}`;
    el.textContent = msg;
    $("toast-container").appendChild(el);
    setTimeout(() => el.remove(), duration);
  }

  function setBusy(btn, busy, busyLabel) {
    if (!btn) return;
    if (busy) {
      if (!btn.dataset.origText) btn.dataset.origText = btn.textContent;
      btn.disabled = true;
      if (busyLabel) btn.textContent = busyLabel;
    } else {
      btn.disabled = false;
      if (btn.dataset.origText) btn.textContent = btn.dataset.origText;
    }
  }

  function escapeHtml(s) {
    return String(s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;");
  }

  // ---------------- 视图切换与全局状态刷新 ----------------
  function switchView(viewName) {
    state.view = viewName;
    document.querySelectorAll(".nav-item").forEach((b) => {
      b.classList.toggle("active", b.dataset.view === viewName);
    });

    const isRepo = state.summary && state.summary.is_repo;
    const showNonRepo = !isRepo && viewName !== "settings";
    $("non-repo-banner").classList.toggle("hidden", !showNonRepo);

    document.querySelectorAll(".view").forEach((v) => {
      const target = v.id === `view-${viewName}` && !showNonRepo;
      v.classList.toggle("active", target);
    });

    if (viewName === "resolve" && isRepo) {
      loadConflicts();
    } else if (viewName === "settings") {
      loadSettings();
    }
  }

  async function refreshStatus(isInitial = false) {
    try {
      const sum = await api("/api/repo/status");
      applySummary(sum, isInitial);
    } catch (err) {
      toast("刷新仓库状态失败: " + err.message, "error");
    }
  }

  function applySummary(sum, isInitial = false) {
    state.summary = sum;
    $("repo-path").textContent = sum.repo_root || sum.dir || boot.dir || "";

    if (!sum.is_repo) {
      $("repo-name").textContent = "非 Git 目录";
      $("branch-pill").classList.add("hidden");
      $("sync-pill").classList.add("hidden");
      $("conflict-alert-pill").classList.add("hidden");
      $("non-repo-msg").textContent = sum.error || "该路径未检测到 .git 仓库。";
      $("quick-pull-btn").disabled = true;
      $("quick-push-btn").disabled = true;
      if (isInitial) {
        switchView(boot.initialAction === "settings" ? "settings" : "commit");
      } else {
        switchView(state.view);
      }
      return;
    }

    $("quick-pull-btn").disabled = false;
    $("quick-push-btn").disabled = false;
    $("repo-name").textContent = sum.repo_name;
    document.title = `Gix — ${sum.repo_name} (${sum.branch})`;

    $("branch-pill").textContent = `⎇ ${sum.branch}`;
    $("branch-pill").classList.remove("hidden");

    if (sum.upstream) {
      $("sync-pill").textContent = `↑${sum.ahead} ↓${sum.behind}`;
      $("sync-pill").title = `上游分支: ${sum.upstream}`;
      $("sync-pill").classList.remove("hidden");
    } else {
      $("sync-pill").textContent = "无上游分支";
      $("sync-pill").classList.remove("hidden");
    }

    const totalChanges = (sum.staged_count || 0) + (sum.unstaged_count || 0);
    const changesBadge = $("badge-changes");
    changesBadge.textContent = String(totalChanges);
    changesBadge.classList.toggle("hidden", totalChanges === 0);

    const syncBadge = $("badge-sync");
    if (sum.ahead > 0 || sum.behind > 0) {
      syncBadge.textContent = `↑${sum.ahead}↓${sum.behind}`;
      syncBadge.classList.remove("hidden");
    } else {
      syncBadge.classList.add("hidden");
    }

    const hasConflict = (sum.conflict_count || 0) > 0 || (sum.conflict_op && sum.conflict_op !== "none");
    const cBadge = $("badge-conflicts");
    cBadge.textContent = String(sum.conflict_count || 0);
    cBadge.classList.toggle("hidden", !hasConflict);

    const alertPill = $("conflict-alert-pill");
    if (hasConflict) {
      alertPill.textContent = sum.conflict_count > 0
        ? `⚡ ${sum.conflict_count} 个冲突待解决`
        : `⚡ ${sum.conflict_op} 待完成`;
      alertPill.classList.remove("hidden");
    } else {
      alertPill.classList.add("hidden");
    }

    renderCommitFiles(sum);
    renderSyncInfo(sum);

    if (isInitial) {
      let target = boot.initialAction || "auto";
      if (target === "pull" || target === "push") target = "sync";
      if (target === "auto" || target === "panel" || target === "") {
        target = hasConflict ? "resolve" : "commit";
      }
      switchView(target);
    } else if (state.view === "resolve") {
      loadConflicts();
    }
  }

  // ---------------- 视图 1：AI 提交 ----------------
  function renderCommitFiles(sum) {
    const files = sum.files || [];
    const staged = files.filter((f) => f.staged);
    const unstaged = files.filter((f) => f.unstaged || f.untracked || f.conflicted);

    $("staged-count").textContent = String(staged.length);
    $("unstaged-count").textContent = String(unstaged.length);

    renderFileGroup($("staged-list"), staged, true);
    renderFileGroup($("unstaged-list"), unstaged, false);
  }

  function renderFileGroup(container, list, isStaged) {
    container.innerHTML = "";
    if (!list.length) {
      const empty = document.createElement("div");
      empty.className = "muted-xs";
      empty.style.padding = "4px 8px";
      empty.textContent = "暂无文件";
      container.appendChild(empty);
      return;
    }

    for (const f of list) {
      const row = document.createElement("div");
      const isSelected = state.selectedFile &&
        state.selectedFile.path === f.path &&
        state.selectedFile.staged === isStaged;
      row.className = "file-item" + (isSelected ? " selected" : "");

      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = isStaged;
      cb.disabled = f.conflicted;
      cb.addEventListener("click", async (e) => {
        e.stopPropagation();
        try {
          const endpoint = cb.checked ? "/api/repo/stage" : "/api/repo/unstage";
          const nextSum = await api(endpoint, { method: "POST", body: { paths: [f.path] } });
          applySummary(nextSum);
        } catch (err) {
          cb.checked = !cb.checked;
          toast(err.message, "error");
        }
      });

      const badge = document.createElement("span");
      const code = f.conflicted ? f.status_code : (isStaged ? f.index_code : (f.untracked ? "?" : f.worktree_code));
      const cls = f.conflicted ? "st-U" : (code === "?" ? "st-Q" : `st-${code}`);
      badge.className = `status-badge ${cls}`;
      badge.textContent = code.trim() || "M";

      const name = document.createElement("span");
      name.className = "file-item-name";
      name.textContent = f.path;
      name.title = f.path;

      row.appendChild(cb);
      row.appendChild(badge);
      row.appendChild(name);
      row.addEventListener("click", () => selectCommitFile(f.path, isStaged));
      container.appendChild(row);
    }
  }

  async function selectCommitFile(path, staged) {
    state.selectedFile = { path, staged };
    renderCommitFiles(state.summary);
    $("commit-diff-title").textContent = path;
    const tag = $("commit-diff-tag");
    tag.textContent = staged ? "已暂存 Diff" : "工作区 Diff";
    tag.classList.remove("hidden");

    try {
      const data = await api(`/api/repo/diff?path=${encodeURIComponent(path)}&staged=${staged ? "1" : "0"}`);
      renderUnifiedDiffText($("commit-diff-body"), data.diff || "");
    } catch (err) {
      $("commit-diff-body").textContent = "加载 Diff 失败: " + err.message;
    }
  }

  function renderUnifiedDiffText(container, diffText) {
    container.classList.remove("empty-state");
    if (!diffText.trim()) {
      container.classList.add("empty-state");
      container.textContent = "该文件没有可显示的文本差异。";
      return;
    }
    const html = diffText.replace(/\r\n/g, "\n").split("\n").map((line) => {
      let cls = "diff-ctx";
      if (line.startsWith("@@")) cls = "diff-hunk";
      else if (line.startsWith("+") && !line.startsWith("+++")) cls = "diff-add";
      else if (line.startsWith("-") && !line.startsWith("---")) cls = "diff-del";
      return `<div class="diff-line ${cls}">${escapeHtml(line)}</div>`;
    }).join("");
    container.innerHTML = html;
  }

  async function generateCommitMessage(feedback = "") {
    const btn = feedback ? $("btn-commit-rewrite") : $("btn-ai-commit");
    const hasStaged = state.summary && state.summary.staged_count > 0;
    const hasUnstaged = state.summary && state.summary.unstaged_count > 0;
    let autoStage = false;
    if (!hasStaged && hasUnstaged) {
      autoStage = true;
    }

    setBusy(btn, true, feedback ? "重写中..." : "正在调用大模型生成...");
    try {
      const res = await api("/api/commit/generate", {
        method: "POST",
        body: {
          language: $("commit-lang").value,
          one_line: $("commit-oneline").checked,
          has_one_line: true,
          hint: $("commit-hint").value,
          force_type: $("commit-type").value,
          feedback,
          previous_message: $("commit-message").value,
          auto_stage_all: autoStage,
        },
      });
      $("commit-message").value = res.message;
      if (res.total_tokens > 0) {
        $("commit-token-info").textContent = `Token: ${res.total_tokens}`;
      }
      if (autoStage) {
        toast("暂存区为空，已自动暂存全部变更并生成提交信息", "info");
        await refreshStatus();
      }
      if (feedback) $("commit-feedback").value = "";
      toast("Commit Message 生成完成", "success");
    } catch (err) {
      toast("生成失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function executeCommit(alsoPush = false) {
    const msg = $("commit-message").value.trim();
    if (!msg) {
      toast("请先生成或输入 Commit Message", "warn");
      return;
    }
    const btn = alsoPush ? $("btn-commit-push") : $("btn-commit-only");
    setBusy(btn, true, alsoPush ? "提交并推送中..." : "提交中...");
    try {
      const res = await api("/api/commit/execute", {
        method: "POST",
        body: {
          message: msg,
          no_verify: $("commit-noverify").checked,
        },
      });
      $("commit-message").value = "";
      $("commit-token-info").textContent = "";
      applySummary(res.summary);
      toast("Git 提交成功！", "success");

      if (alsoPush) {
        switchView("sync");
        await runGitPush();
      }
    } catch (err) {
      toast("提交失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  // ---------------- 视图 2：拉取 / 推送 ----------------
  function renderSyncInfo(sum) {
    $("ahead-tag").textContent = `领先 ${sum.ahead || 0}`;
    $("behind-tag").textContent = `落后 ${sum.behind || 0}`;

    const remotes = sum.remotes && sum.remotes.length ? sum.remotes : ["origin"];
    for (const selId of ["pull-remote", "push-remote"]) {
      const sel = $(selId);
      const prev = sel.value;
      sel.innerHTML = `<option value="">默认远端</option>` +
        remotes.map((r) => `<option value="${escapeHtml(r)}">${escapeHtml(r)}</option>`).join("");
      if (prev && remotes.includes(prev)) sel.value = prev;
    }

    const listEl = $("sync-commits-list");
    listEl.innerHTML = "";

    const sections = [
      { title: `待推送提交 (${(sum.outgoing || []).length})`, items: sum.outgoing || [] },
      { title: `远端待拉取 (${(sum.incoming || []).length})`, items: sum.incoming || [] },
      { title: "最近提交记录", items: sum.recent || [] },
    ];
    for (const sec of sections) {
      if (!sec.items.length) continue;
      const h = document.createElement("div");
      h.className = "file-group-title";
      h.textContent = sec.title;
      listEl.appendChild(h);
      for (const c of sec.items) {
        const div = document.createElement("div");
        div.className = "commit-row";
        div.innerHTML = `
          <div class="commit-row-top">
            <span class="commit-hash">${escapeHtml(c.hash)}</span>
            <span>${escapeHtml(c.author)} · ${escapeHtml(c.date)}</span>
          </div>
          <div>${escapeHtml(c.subject)}</div>
        `;
        listEl.appendChild(div);
      }
    }
  }

  function appendLog(line) {
    const pre = $("git-log-output");
    if (pre.textContent.startsWith("就绪。")) pre.textContent = "";
    pre.textContent += (pre.textContent ? "\n" : "") + line;
    pre.scrollTop = pre.scrollHeight;
  }

  async function runGitPull(onDone) {
    if (state.streaming) return;
    state.streaming = true;
    $("sync-conflict-banner").classList.add("hidden");
    $("sync-rejected-banner").classList.add("hidden");
    $("btn-cancel-git").classList.remove("hidden");
    setBusy($("btn-run-pull"), true, "正在拉取...");
    setBusy($("quick-pull-btn"), true, "拉取中...");

    try {
      await apiSSE("/api/git/pull", {
        remote: $("pull-remote").value,
        branch: $("pull-branch").value.trim(),
        mode: $("pull-mode").value,
      }, {
        log: (d) => appendLog(d.line),
        done: (d) => {
          if (d.summary) applySummary(d.summary);
          const r = d.result || {};
          if (r.has_conflicts) {
            $("sync-conflict-title").textContent = `拉取过程中检测到 ${(r.conflict_files || []).length} 个合并冲突文件！`;
            $("sync-conflict-files").textContent = (r.conflict_files || []).join(", ");
            $("sync-conflict-banner").classList.remove("hidden");
            toast("检测到合并冲突，可一键使用 AI 解决", "warn", 5000);
          } else if (r.success) {
            appendLog("✔ Pull 完成。");
            toast("Git Pull 成功！", "success");
          } else {
            appendLog("✖ " + (d.error || "Pull 失败"));
            toast("Pull 失败，请查看日志", "error", 5000);
          }
          if (onDone) onDone(r);
        },
      });
    } catch (err) {
      appendLog("✖ " + err.message);
      toast("Pull 请求异常: " + err.message, "error");
    } finally {
      state.streaming = false;
      $("btn-cancel-git").classList.add("hidden");
      setBusy($("btn-run-pull"), false);
      setBusy($("quick-pull-btn"), false);
    }
  }

  async function runGitPush() {
    if (state.streaming) return;
    state.streaming = true;
    $("sync-rejected-banner").classList.add("hidden");
    $("btn-cancel-git").classList.remove("hidden");
    setBusy($("btn-run-push"), true, "正在推送...");
    setBusy($("quick-push-btn"), true, "推送中...");

    const setUpstream = $("push-set-upstream").checked ||
      (state.summary && !state.summary.upstream);

    try {
      await apiSSE("/api/git/push", {
        remote: $("push-remote").value,
        branch: $("push-branch").value.trim(),
        set_upstream: setUpstream,
        force_with_lease: $("push-force-lease").checked,
        tags: $("push-tags").checked,
      }, {
        log: (d) => appendLog(d.line),
        done: (d) => {
          if (d.summary) applySummary(d.summary);
          const r = d.result || {};
          if (r.success) {
            appendLog("✔ Push 完成。");
            toast("Git Push 成功！", "success");
          } else if (r.rejected_remote_ahead) {
            $("sync-rejected-banner").classList.remove("hidden");
            appendLog("⚠ 远端领先，推送被拒绝（non-fast-forward）。");
            toast("远端有新提交，请先拉取再推送", "warn", 5000);
          } else {
            appendLog("✖ " + (d.error || "Push 失败"));
            toast("Push 失败，请查看日志", "error", 5000);
          }
        },
      });
    } catch (err) {
      appendLog("✖ " + err.message);
      toast("Push 请求异常: " + err.message, "error");
    } finally {
      state.streaming = false;
      $("btn-cancel-git").classList.add("hidden");
      setBusy($("btn-run-push"), false);
      setBusy($("quick-push-btn"), false);
    }
  }

  // ---------------- 视图 3：AI 冲突解决 ----------------
  async function loadConflicts() {
    try {
      const data = await api("/api/conflicts");
      state.conflicts = data.files || [];
      state.conflictMeta = data.meta || { operation: "none" };
      renderConflictWorkspace();
    } catch (err) {
      toast("加载冲突列表失败: " + err.message, "error");
    }
  }

  function renderConflictWorkspace() {
    const files = state.conflicts;
    const meta = state.conflictMeta || { operation: "none" };
    const op = meta.operation || "none";
    const inOp = op !== "none" && op !== "manual";

    const opNames = {
      none: "无冲突",
      merge: "MERGE 合并中",
      rebase: "REBASE 变基中",
      "cherry-pick": "CHERRY-PICK 中",
      manual: "检测到冲突",
    };
    const opBadge = $("resolve-op-badge");
    opBadge.textContent = opNames[op] || op;
    opBadge.className = "pill " + (files.length > 0 ? "pill-danger" : (inOp ? "pill-success" : ""));

    $("resolve-heads-info").textContent = [
      meta.ours_head ? `本地: ${meta.ours_head}` : "",
      meta.theirs_head ? `传入: ${meta.theirs_head}` : "",
    ].filter(Boolean).join("  |  ");

    $("btn-conflict-abort").classList.toggle("hidden", !inOp);
    $("btn-ai-resolve-all").classList.toggle("hidden", files.length === 0);

    // 情况 1：所有文件冲突已解决，但 merge/rebase 仍待完成提交/继续
    if (files.length === 0 && inOp) {
      $("resolve-progress-text").textContent = "所有冲突文件已解决，等待完成收尾操作";
      $("resolve-empty").classList.add("hidden");
      $("resolve-workspace").classList.add("hidden");
      $("resolve-finish-card").classList.remove("hidden");
      $("btn-conflict-continue").classList.remove("hidden");

      const isMerge = op === "merge";
      $("resolve-merge-msg-box").classList.toggle("hidden", !isMerge);
      if (isMerge && !$("resolve-merge-msg").value && meta.merge_msg) {
        $("resolve-merge-msg").value = meta.merge_msg.split("\n")[0];
      }
      $("btn-finish-operation").textContent = isMerge ? "✔ 完成合并提交 (git commit)" : `▶ 继续 ${op} (--continue)`;
      return;
    }

    $("resolve-finish-card").classList.add("hidden");
    $("btn-conflict-continue").classList.add("hidden");

    // 情况 2：彻底无冲突
    if (files.length === 0) {
      $("resolve-progress-text").textContent = "当前工作区干净，无合并冲突";
      $("resolve-empty").classList.remove("hidden");
      $("resolve-workspace").classList.add("hidden");
      return;
    }

    // 情况 3：存在待解决冲突文件
    $("resolve-progress-text").textContent = `尚有 ${files.length} 个冲突文件待解决`;
    $("resolve-empty").classList.add("hidden");
    $("resolve-workspace").classList.remove("hidden");

    // 保持当前选中文件或默认选中第一个
    if (!files.some((f) => f.path === state.activeConflictPath)) {
      state.activeConflictPath = files[0].path;
    }

    const listEl = $("conflict-file-list");
    listEl.innerHTML = "";
    for (const f of files) {
      const draft = state.conflictDrafts[f.path];
      const item = document.createElement("div");
      item.className = "file-item" + (f.path === state.activeConflictPath ? " selected" : "");
      const tagText = f.is_binary ? "BIN" : (f.is_delete_mod ? f.status_code : `${(f.hunks || []).length}处`);
      item.innerHTML = `
        <span class="status-badge st-U">${escapeHtml(f.status_code)}</span>
        <span class="file-item-name" title="${escapeHtml(f.path)}">${escapeHtml(f.path)}</span>
        <span class="tag">${draft ? "AI就绪" : escapeHtml(tagText)}</span>
      `;
      item.addEventListener("click", () => {
        state.activeConflictPath = f.path;
        renderConflictWorkspace();
      });
      listEl.appendChild(item);
    }

    renderActiveConflictFile();
  }

  function getActiveConflictFile() {
    return state.conflicts.find((f) => f.path === state.activeConflictPath) || null;
  }

  function renderActiveConflictFile() {
    const f = getActiveConflictFile();
    if (!f) return;

    $("active-conflict-path").textContent = f.path;
    const hunkCount = (f.hunks || []).length;
    $("active-conflict-meta").textContent = f.is_binary
      ? "二进制文件冲突"
      : (f.is_delete_mod ? `删除/修改冲突 (${f.status_code})` : `${hunkCount} 处文本冲突 · ${f.eol === "\r\n" ? "CRLF" : "LF"}`);

    const isSpecial = f.is_binary || (f.is_delete_mod && hunkCount === 0);
    $("special-conflict-card").classList.toggle("hidden", !isSpecial);
    $("text-conflict-area").classList.toggle("hidden", isSpecial);
    $("btn-ai-resolve-one").disabled = isSpecial;
    $("btn-apply-conflict").disabled = isSpecial;

    if (isSpecial) {
      $("special-conflict-title").textContent = f.is_binary
        ? `二进制文件冲突：${f.path}`
        : `删除/修改冲突 (${f.status_code})：${f.path}`;
      $("special-conflict-desc").textContent = f.is_binary
        ? "二进制文件无法进行文本级合并，请直接选择保留本地版本或远端版本。"
        : "一侧修改了此文件而另一侧删除了此文件，请确认要保留哪一侧或直接删除。";
      return;
    }

    // 渲染左侧高亮冲突原文
    renderRawConflictView($("conflict-raw-view"), f.raw_content || "");

    // 渲染三方原文
    $("threeway-ours").textContent = f.ours_text || "(无本地版本内容)";
    $("threeway-base").textContent = f.base_text || "(无共同祖先版本内容)";
    $("threeway-theirs").textContent = f.theirs_text || "(无传入版本内容)";

    // 同步右侧合并编辑区与 AI 说明
    const draft = state.conflictDrafts[f.path];
    if (draft) {
      $("conflict-resolved-editor").value = draft.content;
      $("ai-explain-box").classList.remove("hidden");
      $("ai-explain-text").textContent = draft.explanation || "";
      $("ai-resolve-stats").textContent = draft.stats || "";
      const warnEl = $("ai-warning-text");
      if (draft.warning) {
        warnEl.textContent = "⚠ " + draft.warning;
        warnEl.classList.remove("hidden");
      } else {
        warnEl.classList.add("hidden");
      }
      renderDiffLines($("conflict-diff-view"), draft.diff || []);
    } else {
      $("conflict-resolved-editor").value = f.raw_content || "";
      $("ai-explain-box").classList.add("hidden");
      $("conflict-diff-view").innerHTML = `<div class="diff-viewer empty-state">尚未生成合并方案，点击上方「✨ AI 解决此文件」即可对比差异</div>`;
    }
    updateMarkerCheck();
  }

  function renderRawConflictView(container, rawText) {
    const lines = rawText.split("\n");
    let zone = "normal";
    container.innerHTML = lines.map((line, idx) => {
      let cls = "";
      if (/^<{7,}/.test(line)) {
        cls = "raw-marker";
        zone = "ours";
      } else if (/^\|{7,}/.test(line)) {
        cls = "raw-marker";
        zone = "base";
      } else if (/^={7,}$/.test(line)) {
        cls = "raw-marker";
        zone = "theirs";
      } else if (/^>{7,}/.test(line)) {
        cls = "raw-marker";
        zone = "normal";
      } else if (zone === "ours") {
        cls = "raw-ours";
      } else if (zone === "base") {
        cls = "raw-base";
      } else if (zone === "theirs") {
        cls = "raw-theirs";
      }
      return `<div class="raw-line ${cls}"><span class="diff-ln">${idx + 1}</span><span>${escapeHtml(line)}</span></div>`;
    }).join("");
  }

  function renderDiffLines(container, diffLines) {
    if (!diffLines || !diffLines.length) {
      container.innerHTML = `<div class="diff-viewer empty-state">当前合并结果与原文件没有差异</div>`;
      return;
    }
    container.innerHTML = diffLines.map((l) => {
      let cls = "diff-ctx";
      let prefix = " ";
      if (l.type === "add") { cls = "diff-add"; prefix = "+"; }
      else if (l.type === "del") { cls = "diff-del"; prefix = "-"; }
      else if (l.type === "sep") { cls = "diff-hunk"; prefix = ""; }
      const ln = l.type === "sep" ? "..." : (l.new_line || l.old_line || "");
      return `<div class="diff-line ${cls}"><span class="diff-ln">${ln}</span><span>${escapeHtml(prefix + l.text)}</span></div>`;
    }).join("");
  }

  function hasConflictMarkersLocal(text) {
    return /^<{7,}/m.test(text) && /^={7,}$/m.test(text) && /^>{7,}/m.test(text);
  }

  function updateMarkerCheck() {
    const val = $("conflict-resolved-editor").value || "";
    const has = hasConflictMarkersLocal(val);
    $("marker-check-pill").classList.toggle("hidden", !has);
  }

  async function refreshConflictDiffPreview() {
    const f = getActiveConflictFile();
    if (!f) return;
    const edited = $("conflict-resolved-editor").value;
    try {
      const data = await api("/api/conflicts/diff", {
        method: "POST",
        body: { old_text: f.raw_content || "", new_text: edited },
      });
      renderDiffLines($("conflict-diff-view"), data.diff || []);
      $("marker-check-pill").classList.toggle("hidden", !data.has_markers);
    } catch (_) {}
  }

  async function resolveConflictWithAI(fileObj, feedback = "") {
    if (!fileObj) return false;
    const draft = state.conflictDrafts[fileObj.path] || {};
    const res = await api("/api/conflicts/resolve", {
      method: "POST",
      body: {
        path: fileObj.path,
        feedback,
        previous_content: feedback ? ($("conflict-resolved-editor").value || draft.content || "") : "",
        previous_explain: feedback ? (draft.explanation || "") : "",
      },
    });
    const modeTag = res.mode === "per-hunk" ? "逐块精准模式" : "整文件上下文模式";
    const tokTag = res.total_tokens > 0 ? ` · Token: ${res.total_tokens}` : "";
    state.conflictDrafts[fileObj.path] = {
      content: res.resolved_content,
      explanation: res.explanation,
      warning: res.warning || "",
      stats: `${modeTag}${tokTag}`,
      diff: res.diff || [],
    };
    return true;
  }

  async function handleResolveOne(feedback = "") {
    const f = getActiveConflictFile();
    if (!f) return;
    const btn = feedback ? $("btn-conflict-rewrite") : $("btn-ai-resolve-one");
    setBusy(btn, true, feedback ? "AI 重写中..." : "AI 正在分析冲突...");
    try {
      await resolveConflictWithAI(f, feedback);
      if (feedback) $("conflict-feedback-input").value = "";
      renderConflictWorkspace();
      toast(`已完成 ${f.path} 的 AI 合并方案，请核对后点击「应用并标记已解决」`, "success");
    } catch (err) {
      toast("AI 解决冲突失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleResolveAll() {
    const targets = state.conflicts.filter((f) => !f.is_binary && !(f.is_delete_mod && !(f.hunks || []).length));
    if (!targets.length) {
      toast("当前没有可由大模型直接处理的文本冲突文件", "warn");
      return;
    }
    const btn = $("btn-ai-resolve-all");
    setBusy(btn, true, `AI 正在解决 0/${targets.length}...`);
    let okCount = 0;
    try {
      for (let i = 0; i < targets.length; i++) {
        btn.textContent = `AI 正在解决 ${i + 1}/${targets.length}...`;
        try {
          await resolveConflictWithAI(targets[i], "");
          okCount++;
        } catch (err) {
          toast(`${targets[i].path} 解决失败: ${err.message}`, "error");
        }
      }
      renderConflictWorkspace();
      toast(`AI 已为 ${okCount}/${targets.length} 个冲突文件生成方案，请逐一确认应用`, "success", 4500);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleApplyConflict() {
    const f = getActiveConflictFile();
    if (!f) return;
    const content = $("conflict-resolved-editor").value;
    if (hasConflictMarkersLocal(content)) {
      toast("代码中仍包含未清理的 Git 冲突标记（<<<<<<< / ======= / >>>>>>>），请先清理后再应用", "error", 5000);
      return;
    }
    const btn = $("btn-apply-conflict");
    setBusy(btn, true, "写入并暂存中...");
    try {
      const res = await api("/api/conflicts/apply", {
        method: "POST",
        body: {
          path: f.path,
          content,
          eol: f.eol || "\n",
          trailing_nl: f.trailing_nl !== false,
          stage: true,
        },
      });
      delete state.conflictDrafts[f.path];
      toast(`已保存并标记解决: ${f.path}`, "success");
      applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast("应用失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleSideStrategy(side) {
    const f = getActiveConflictFile();
    if (!f) return;
    try {
      const res = await api("/api/conflicts/side", {
        method: "POST",
        body: { path: f.path, side },
      });
      delete state.conflictDrafts[f.path];
      toast(`已对 ${f.path} 应用策略: ${side}`, "success");
      applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast("应用策略失败: " + err.message, "error");
    }
  }

  async function handleRestoreConflict() {
    const f = getActiveConflictFile();
    if (!f) return;
    try {
      const res = await api("/api/conflicts/restore", {
        method: "POST",
        body: { path: f.path },
      });
      delete state.conflictDrafts[f.path];
      $("conflict-resolved-editor").value = res.raw_content || "";
      toast(`已恢复 ${f.path} 的原始冲突内容`, "info");
      await loadConflicts();
    } catch (err) {
      toast(err.message, "error");
    }
  }

  async function handleFinishOperation() {
    const btn = $("btn-finish-operation");
    const msg = $("resolve-merge-msg").value.trim();
    setBusy(btn, true, "正在完成操作...");
    try {
      const res = await api("/api/conflicts/continue", {
        method: "POST",
        body: { commit_message: msg },
      });
      applySummary(res.summary);
      if (res.has_more_conflicts) {
        toast("下一个变基提交存在新冲突，请继续使用 AI 解决", "warn", 4500);
        await loadConflicts();
      } else if (res.ok) {
        $("resolve-merge-msg").value = "";
        toast("✔ 冲突合并收尾完成！", "success", 4000);
        await loadConflicts();
      } else {
        toast("收尾失败: " + (res.error || res.output), "error", 5000);
      }
    } catch (err) {
      toast("收尾失败: " + err.message, "error");
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleAbortOperation() {
    if (!confirm("确定要中止当前的合并/变基操作并恢复到操作前状态吗？")) return;
    try {
      const res = await api("/api/conflicts/abort", { method: "POST" });
      state.conflictDrafts = {};
      applySummary(res.summary);
      await loadConflicts();
      toast("已中止当前冲突操作", "info");
    } catch (err) {
      toast("中止失败: " + err.message, "error");
    }
  }

  // ---------------- 视图 4：设置与右键菜单 ----------------
  async function loadSettings() {
    try {
      const [cfgData, menuData] = await Promise.all([
        api("/api/config"),
        api("/api/menu/status"),
      ]);
      const eff = cfgData.effective || {};
      const user = cfgData.user_config || eff;
      $("model-indicator").textContent = `模型: ${eff.model || "--"}`;
      $("config-path-hint").textContent = cfgData.user_config_path || "";
      $("cfg-base-url").value = user.base_url || eff.base_url || "";
      $("cfg-api-key").value = "";
      $("cfg-key-mask").textContent = `(当前: ${cfgData.effective_key_mask || "未设置"})`;
      $("cfg-model").value = user.model || eff.model || "";
      $("cfg-lang").value = user.language || eff.language || "zh";
      $("cfg-max-diff").value = user.max_diff_chars || 12000;
      $("cfg-timeout").value = user.timeout_sec || 60;
      $("cfg-temp").value = user.temperature != null ? user.temperature : 0.3;
      $("cfg-oneline").checked = !!user.one_line;
      $("cfg-extra-prompt").value = user.extra_prompt || "";

      if (!state.configLoaded) {
        $("commit-lang").value = eff.language || "zh";
        $("commit-oneline").checked = !!eff.one_line;
        state.configLoaded = true;
      }

      renderMenuStatus(menuData);
    } catch (err) {
      toast("加载配置失败: " + err.message, "error");
    }
  }

  function renderMenuStatus(st) {
    const pill = $("menu-status-pill");
    if (!st.supported) {
      pill.textContent = "不支持";
      pill.className = "pill";
      $("btn-menu-install").disabled = true;
      $("btn-menu-uninstall").disabled = true;
    } else if (st.installed) {
      pill.textContent = "已安装";
      pill.className = "pill pill-success";
    } else {
      pill.textContent = "未安装";
      pill.className = "pill pill-warn";
    }
    $("menu-detail-box").textContent = st.installed
      ? `菜单名称: ${st.menu_label}\n启动命令: ${st.command_path}\n图标路径: ${st.icon_path || "(默认)"}`
      : "尚未在当前用户注册表中注册资源管理器右键菜单。";
    $("menu-hint-text").textContent = st.hint || "";
  }

  async function saveSettings() {
    const btn = $("btn-save-config");
    const rawKey = $("cfg-api-key").value.trim();
    const keepKey = rawKey === "";
    const finalKey = rawKey === "-" ? "" : rawKey;

    setBusy(btn, true, "保存中...");
    try {
      await api("/api/config", {
        method: "POST",
        body: {
          base_url: $("cfg-base-url").value.trim(),
          api_key: finalKey,
          keep_api_key: keepKey,
          model: $("cfg-model").value.trim(),
          language: $("cfg-lang").value,
          max_diff_chars: parseInt($("cfg-max-diff").value, 10) || 12000,
          timeout_sec: parseInt($("cfg-timeout").value, 10) || 60,
          temperature: parseFloat($("cfg-temp").value) || 0.3,
          one_line: $("cfg-oneline").checked,
          extra_prompt: $("cfg-extra-prompt").value.trim(),
        },
      });
      toast("配置已保存！", "success");
      await loadSettings();
    } catch (err) {
      toast("保存配置失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function testConfig() {
    const btn = $("btn-test-config");
    const box = $("config-test-result");
    const rawKey = $("cfg-api-key").value.trim();
    box.classList.add("hidden");
    setBusy(btn, true, "正在连接测试...");
    try {
      const res = await api("/api/config/test", {
        method: "POST",
        body: {
          base_url: $("cfg-base-url").value.trim(),
          api_key: rawKey === "-" ? "" : rawKey,
          keep_api_key: rawKey === "",
          model: $("cfg-model").value.trim(),
          timeout_sec: parseInt($("cfg-timeout").value, 10) || 30,
        },
      });
      box.className = "test-result ok";
      box.textContent = `✔ 连接成功！耗时 ${res.elapsed_ms}ms · 模型 ${res.model} · 回复: ${res.reply}`;
      box.classList.remove("hidden");
    } catch (err) {
      box.className = "test-result err";
      box.textContent = "✖ 连接失败: " + err.message;
      box.classList.remove("hidden");
    } finally {
      setBusy(btn, false);
    }
  }

  // ---------------- 事件绑定与初始化 ----------------
  function bindEvents() {
    // 导航
    document.querySelectorAll(".nav-item").forEach((btn) => {
      btn.addEventListener("click", () => switchView(btn.dataset.view));
    });
    $("conflict-alert-pill").addEventListener("click", () => switchView("resolve"));
    $("non-repo-refresh").addEventListener("click", () => refreshStatus());
    $("non-repo-settings").addEventListener("click", () => switchView("settings"));
    $("refresh-btn").addEventListener("click", () => refreshStatus());

    // 顶部快捷 Pull / Push
    $("quick-pull-btn").addEventListener("click", () => {
      switchView("sync");
      runGitPull();
    });
    $("quick-push-btn").addEventListener("click", () => {
      switchView("sync");
      runGitPush();
    });

    // AI 提交视图
    $("btn-stage-all").addEventListener("click", async () => {
      try {
        applySummary(await api("/api/repo/stage-all", { method: "POST" }));
      } catch (e) { toast(e.message, "error"); }
    });
    $("btn-unstage-all").addEventListener("click", async () => {
      const staged = (state.summary?.files || []).filter((f) => f.staged).map((f) => f.path);
      if (!staged.length) return;
      try {
        applySummary(await api("/api/repo/unstage", { method: "POST", body: { paths: staged } }));
      } catch (e) { toast(e.message, "error"); }
    });
    $("btn-ai-commit").addEventListener("click", () => generateCommitMessage(""));
    $("btn-commit-rewrite").addEventListener("click", () => {
      const fb = $("commit-feedback").value.trim();
      if (!fb) return toast("请输入重写意见", "warn");
      generateCommitMessage(fb);
    });
    $("commit-feedback").addEventListener("keydown", (e) => {
      if (e.key === "Enter") $("btn-commit-rewrite").click();
    });
    $("btn-commit-only").addEventListener("click", () => executeCommit(false));
    $("btn-commit-push").addEventListener("click", () => executeCommit(true));

    // Sync 视图
    $("btn-run-pull").addEventListener("click", () => runGitPull());
    $("btn-run-push").addEventListener("click", () => runGitPush());
    $("btn-cancel-git").addEventListener("click", () => api("/api/git/cancel", { method: "POST" }).catch(() => {}));
    $("btn-clear-log").addEventListener("click", () => { $("git-log-output").textContent = ""; });
    $("btn-goto-resolve").addEventListener("click", () => switchView("resolve"));
    $("btn-pull-then-push").addEventListener("click", () => {
      runGitPull((res) => {
        if (res.has_conflicts) {
          switchView("resolve");
        } else if (res.success) {
          runGitPush();
        }
      });
    });

    // AI 冲突解决视图
    $("btn-ai-resolve-all").addEventListener("click", handleResolveAll);
    $("btn-ai-resolve-one").addEventListener("click", () => handleResolveOne(""));
    $("btn-conflict-rewrite").addEventListener("click", () => {
      const fb = $("conflict-feedback-input").value.trim();
      if (!fb) return toast("请输入需要大模型调整的要求", "warn");
      handleResolveOne(fb);
    });
    $("conflict-feedback-input").addEventListener("keydown", (e) => {
      if (e.key === "Enter") $("btn-conflict-rewrite").click();
    });
    $("btn-apply-conflict").addEventListener("click", handleApplyConflict);
    $("btn-side-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-side-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-special-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-special-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-special-delete").addEventListener("click", () => handleSideStrategy("delete"));
    $("btn-restore-conflict").addEventListener("click", handleRestoreConflict);
    $("btn-finish-operation").addEventListener("click", handleFinishOperation);
    $("btn-conflict-continue").addEventListener("click", handleFinishOperation);
    $("btn-conflict-abort").addEventListener("click", handleAbortOperation);

    $("btn-ai-merge-msg").addEventListener("click", async () => {
      const btn = $("btn-ai-merge-msg");
      setBusy(btn, true, "生成中...");
      try {
        const res = await api("/api/commit/generate", {
          method: "POST",
          body: { language: $("commit-lang").value, one_line: true, has_one_line: true, hint: "合并冲突后的 Merge 提交" },
        });
        $("resolve-merge-msg").value = res.message.split("\n")[0];
      } catch (err) {
        toast("生成合并提交信息失败: " + err.message, "error");
      } finally {
        setBusy(btn, false);
      }
    });

    // 冲突对比子标签
    document.querySelectorAll(".subtab").forEach((tab) => {
      tab.addEventListener("click", () => {
        state.compareMode = tab.dataset.mode;
        document.querySelectorAll(".subtab").forEach((t) => t.classList.toggle("active", t === tab));
        document.querySelectorAll(".compare-mode").forEach((m) => m.classList.toggle("active", m.id === `mode-${state.compareMode}`));
        if (state.compareMode === "diff") refreshConflictDiffPreview();
      });
    });

    $("conflict-resolved-editor").addEventListener("input", () => {
      const f = getActiveConflictFile();
      if (f) {
        if (!state.conflictDrafts[f.path]) state.conflictDrafts[f.path] = {};
        state.conflictDrafts[f.path].content = $("conflict-resolved-editor").value;
      }
      updateMarkerCheck();
    });

    // 设置视图
    document.querySelectorAll(".preset-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        $("cfg-base-url").value = btn.dataset.url;
        $("cfg-model").value = btn.dataset.model;
      });
    });
    $("btn-save-config").addEventListener("click", saveSettings);
    $("btn-test-config").addEventListener("click", testConfig);
    $("btn-menu-install").addEventListener("click", async () => {
      try {
        renderMenuStatus(await api("/api/menu/install", { method: "POST" }));
        toast("✔ 已成功安装 Windows 右键菜单「Gix Git 助手」", "success");
      } catch (err) {
        toast("安装失败: " + err.message, "error", 5000);
      }
    });
    $("btn-menu-uninstall").addEventListener("click", async () => {
      try {
        renderMenuStatus(await api("/api/menu/uninstall", { method: "POST" }));
        toast("已卸载 Windows 右键菜单", "info");
      } catch (err) {
        toast("卸载失败: " + err.message, "error", 5000);
      }
    });
  }

  // 启动入口
  $("version-indicator").textContent = `Gix ${boot.version || ""}`.trim();
  bindEvents();
  startLifecycle();
  loadSettings();
  refreshStatus(true);
})();
