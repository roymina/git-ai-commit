(() => {
  const boot = window.__GIX_BOOT__ || {};
  const TOKEN = boot.token || "";

  const state = {
    view: "commit",
    summary: null,
    selectedFile: null, // { path, staged }
    branches: { current: "", local: [], remote: [] },
    branchesLoaded: false,
    branchScope: "all",
    branchQuery: "",
    conflicts: [],
    resolvedConflicts: [],
    conflictMeta: null,
    activeConflictPath: "",
    selectedConflictPaths: new Set(),
    conflictFilter: "",
    conflictDrafts: {}, // path -> { content, explanation, warning, stats, diff, source }
    compareMode: "split",
    streaming: false,
    configLoaded: false,
    defaultCommitLang: "zh",
    defaultCommitOneLine: false,
    unityStatus: null,
    unitySetupResult: null,
  };

  const $ = (id) => document.getElementById(id);

  // ---------------- 网络请求与 SSE ----------------
  async function api(path, options = {}) {
    const headers = Object.assign({ "X-Gix-Token": TOKEN }, options.headers || {});
    let body = options.body;
    if (body && typeof body === "object" && !(body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(body);
    }
    const resp = await fetch(path, { ...options, headers, body });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      const err = new Error(data.error || `请求失败 (${resp.status})`);
      err.status = resp.status;
      err.data = data;
      throw err;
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

  // ---------------- 生命周期保活 ----------------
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

  // ---------------- 通用工具 ----------------
  function toast(msg, type = "info", duration = 3400) {
    const el = document.createElement("div");
    el.className = `toast ${type}`;
    el.textContent = msg;
    $("toast-container").appendChild(el);
    setTimeout(() => el.remove(), duration);
  }

  function setBusy(btn, busy, busyLabel) {
    if (!btn) return;
    const labelEl = btn.querySelector(".btn-label") || btn;
    if (busy) {
      if (labelEl.dataset.origText == null) labelEl.dataset.origText = labelEl.textContent;
      btn.disabled = true;
      if (busyLabel) labelEl.textContent = busyLabel;
    } else {
      btn.disabled = false;
      if (labelEl.dataset.origText != null) {
        labelEl.textContent = labelEl.dataset.origText;
      }
    }
  }

  function escapeHtml(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function svgIcon(id, cls = "ic") {
    return `<svg class="${cls}" aria-hidden="true"><use href="#${id}"></use></svg>`;
  }

  // ---------------- 主题管理 (Light / Dark / System) ----------------
  const mediaDark = window.matchMedia("(prefers-color-scheme: dark)");

  function getThemePref() {
    try {
      return localStorage.getItem("gix-theme") || "light";
    } catch (_) {
      return "light";
    }
  }

  function applyTheme(pref) {
    const normalized = pref === "dark" || pref === "system" ? pref : "light";
    try {
      localStorage.setItem("gix-theme", normalized);
    } catch (_) {}
    const resolved = normalized === "system" ? (mediaDark.matches ? "dark" : "light") : normalized;
    document.documentElement.dataset.theme = resolved;
    document.documentElement.dataset.themePref = normalized;

    $("theme-icon-sun").classList.toggle("hidden", resolved !== "dark");
    $("theme-icon-moon").classList.toggle("hidden", resolved === "dark");

    document.querySelectorAll(".theme-opt").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.themePref === normalized);
    });
  }

  function initTheme() {
    applyTheme(getThemePref());
    if (mediaDark.addEventListener) {
      mediaDark.addEventListener("change", () => {
        if (getThemePref() === "system") applyTheme("system");
      });
    }
  }

  // ---------------- 自定义极简 Modal ----------------
  let modalResolver = null;

  function closeModal(result) {
    $("app-modal-backdrop").classList.add("hidden");
    if (modalResolver) {
      const fn = modalResolver;
      modalResolver = null;
      fn(result);
    }
  }

  function openConfirmModal({ title, desc, confirmText = "确定", danger = false }) {
    return new Promise((resolve) => {
      modalResolver = resolve;
      $("modal-title").textContent = title || "确认操作";
      $("modal-desc").textContent = desc || "";
      $("modal-input-wrap").classList.add("hidden");
      const confirmBtn = $("modal-confirm-btn");
      confirmBtn.textContent = confirmText;
      confirmBtn.className = `btn btn-sm ${danger ? "btn-danger" : "btn-primary"}`;
      $("app-modal-backdrop").classList.remove("hidden");
      confirmBtn.focus();
    });
  }

  function openPromptModal({ title, desc, defaultValue = "", placeholder = "", confirmText = "确定" }) {
    return new Promise((resolve) => {
      modalResolver = (ok) => {
        if (!ok) return resolve(null);
        resolve($("modal-input").value.trim());
      };
      $("modal-title").textContent = title || "输入内容";
      $("modal-desc").textContent = desc || "";
      $("modal-input-wrap").classList.remove("hidden");
      const input = $("modal-input");
      input.value = defaultValue;
      input.placeholder = placeholder;
      const confirmBtn = $("modal-confirm-btn");
      confirmBtn.textContent = confirmText;
      confirmBtn.className = "btn btn-primary btn-sm";
      $("app-modal-backdrop").classList.remove("hidden");
      setTimeout(() => {
        input.focus();
        input.select();
      }, 20);
    });
  }

  // ---------------- 统一 Popover 管理 ----------------
  const popovers = [
    { triggerId: "branch-trigger", panelId: "branch-popover" },
    { triggerId: "btn-commit-options", panelId: "commit-options-popover" },
    { triggerId: "btn-conflict-more", panelId: "conflict-more-menu" },
  ];

  function closeContextMenu() {
    const menu = $("conflict-context-menu");
    if (menu) {
      menu.classList.add("hidden");
      menu.innerHTML = "";
    }
  }

  function closeAllPopovers(exceptPanelId = "") {
    closeContextMenu();
    for (const p of popovers) {
      if (p.panelId === exceptPanelId) continue;
      const panel = $(p.panelId);
      const trigger = $(p.triggerId);
      if (panel) panel.classList.add("hidden");
      if (trigger) trigger.setAttribute("aria-expanded", "false");
    }
  }

  function togglePopover(triggerId, panelId, onOpen) {
    const panel = $(panelId);
    const trigger = $(triggerId);
    if (!panel || !trigger) return;
    const willOpen = panel.classList.contains("hidden");
    closeAllPopovers(willOpen ? panelId : "");
    panel.classList.toggle("hidden", !willOpen);
    trigger.setAttribute("aria-expanded", willOpen ? "true" : "false");
    if (willOpen && onOpen) onOpen();
  }

  // ---------------- 视图切换与全局状态 ----------------
  function switchView(viewName) {
    closeAllPopovers();
    state.view = viewName;
    document.querySelectorAll(".nav-tab").forEach((b) => {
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
    const btn = $("refresh-btn");
    btn.classList.add("is-spinning");
    try {
      const [sum] = await Promise.all([
        api("/api/repo/status"),
        loadUnityStatus(!isInitial),
      ]);
      applySummary(sum, isInitial);
      if (sum.is_repo && !$("branch-popover").classList.contains("hidden")) {
        loadBranches();
      }
    } catch (err) {
      toast("刷新状态失败: " + err.message, "error");
    } finally {
      btn.classList.remove("is-spinning");
    }
  }

  // ---------------- Unity 工程探测、徽标与配置弹窗 ----------------
  async function loadUnityStatus(forceRefresh = false) {
    try {
      const q = forceRefresh ? "?refresh=1" : "";
      const st = await api(`/api/unity/status${q}`);
      state.unityStatus = st;
      renderUnityUI();
      if (state.view === "resolve" && state.conflicts.length > 0) {
        renderConflictWorkspace();
      }
      return st;
    } catch (_) {
      return null;
    }
  }

  function isUnityReady() {
    return !!(state.unityStatus && state.unityStatus.is_unity_project && state.unityStatus.ready);
  }

  function renderUnityUI() {
    const st = state.unityStatus;
    const badge = $("unity-badge-btn");
    if (!st || !st.is_unity_project) {
      badge.classList.add("hidden");
    } else {
      badge.classList.remove("hidden");
      const label = st.editor_short_version ? `Unity ${st.editor_short_version}` : "Unity";
      $("unity-badge-text").textContent = label;
      const dot = $("unity-badge-dot");
      if (st.ready) {
        badge.className = "unity-badge is-ready";
        dot.className = "unity-dot dot-ok";
        badge.title = "Unity 智能合并 (UnityYAMLMerge) 已就绪，点击查看详情";
      } else {
        badge.className = "unity-badge is-pending";
        dot.className = "unity-dot dot-warn";
        badge.title = "检测到 Unity 工程，智能合并尚未配置，点击前往设置";
      }
    }

    renderUnitySettingsCard();
    if (!$("unity-modal-backdrop").classList.contains("hidden")) {
      renderUnityModal();
    }
  }

  function renderUnitySettingsCard() {
    const st = state.unityStatus;
    const pill = $("settings-unity-pill");
    const desc = $("settings-unity-desc");
    const detail = $("settings-unity-detail");
    const openBtn = $("btn-settings-unity-open");
    if (!pill) return;

    if (!st || !st.is_unity_project) {
      pill.textContent = "非 Unity 仓库";
      pill.className = "micro-tag";
      desc.textContent = "当前仓库未检测到 Unity 工程（需要包含 Assets 与 ProjectSettings 目录）。";
      detail.classList.add("hidden");
      openBtn.classList.add("hidden");
      return;
    }

    openBtn.classList.remove("hidden");
    if (st.ready) {
      pill.textContent = "已就绪";
      pill.className = "micro-tag tag-success";
      desc.textContent = "当前 Unity 工程已配置好 UnityYAMLMerge，解决场景与预制件冲突时将自动优先走智能合并流程。";
    } else {
      pill.textContent = "待配置";
      pill.className = "micro-tag tag-warn";
      desc.textContent = st.cli_installed
        ? "检测到 Unity CLI，点击下方按钮即可一键完成仓库局部 Smart Merge 与 ProjectSettings 配置。"
        : "未检测到 Unity CLI，点击下方按钮查看分步配置引导（已自动预填探测到的本地工具路径）。";
    }

    const lines = [
      `工程目录: ${st.project_rel_path || "."}`,
      `Unity 版本: ${st.editor_version || "未知"}`,
      `Unity CLI: ${st.cli_installed ? `已启用 (${st.cli_version || "ok"})` : "未安装"}`,
      `UnityYAMLMerge: ${st.yaml_merge_path || "未定位"}`,
    ];
    detail.textContent = lines.join("\n");
    detail.classList.remove("hidden");
  }

  function openUnityModal() {
    closeAllPopovers();
    renderUnityModal();
    $("unity-modal-backdrop").classList.remove("hidden");
  }

  function closeUnityModal() {
    $("unity-modal-backdrop").classList.add("hidden");
  }

  function renderUnityModal() {
    const st = state.unityStatus;
    if (!st || !st.is_unity_project) {
      closeUnityModal();
      return;
    }

    const pill = $("unity-modal-status-pill");
    if (st.ready) {
      pill.textContent = "已就绪";
      pill.className = "micro-tag tag-success";
    } else {
      pill.textContent = "待配置";
      pill.className = "micro-tag tag-warn";
    }

    const envItems = [
      { label: "Unity 工程位置", val: st.project_rel_path === "." ? "仓库根目录 (.)" : st.project_rel_path, title: st.project_root || "" },
      { label: "项目 Unity 版本", val: st.editor_version || "未检测到", title: st.editor_version || "" },
      {
        label: "Unity CLI 状态",
        val: st.cli_installed ? `已启用 (${st.cli_version || "ok"})` : "未安装",
        title: st.cli_path || "未在 PATH 找到 unity",
      },
      {
        label: "UnityYAMLMerge 工具",
        val: st.yaml_merge_path ? (st.matched_editor_version ? `已定位 (${st.matched_editor_version})` : "已定位") : "未找到",
        title: st.yaml_merge_path || "未在本机找到 UnityYAMLMerge",
      },
    ];
    $("unity-env-grid").innerHTML = envItems.map((it) => `
      <div class="unity-env-item" title="${escapeHtml(it.title)}">
        <div class="unity-env-label">${escapeHtml(it.label)}</div>
        <div class="unity-env-val mono">${escapeHtml(it.val)}</div>
      </div>
    `).join("");

    const checks = st.checks || [];
    $("unity-checks-list").innerHTML = checks.map((c) => `
      <div class="unity-check-row">
        <span class="unity-check-icon ${c.ok ? "ok" : "warn"}">${c.ok ? "✓" : "!"}</span>
        <div class="unity-check-main">
          <div class="unity-check-label">${escapeHtml(c.label)}</div>
          <div class="unity-check-detail">${escapeHtml(c.detail)}</div>
          ${c.warning ? `<div class="unity-check-warn">${escapeHtml(c.warning)}</div>` : ""}
        </div>
      </div>
    `).join("");

    const cliBox = $("unity-cli-setup-box");
    const guideBox = $("unity-manual-guide-box");
    if (st.cli_installed) {
      cliBox.classList.remove("hidden");
      guideBox.classList.add("hidden");
      $("unity-cli-ver-tag").textContent = st.cli_version ? `unity ${st.cli_version}` : "unity CLI";
      const btnLabel = $("btn-unity-oneclick-setup").querySelector(".btn-label");
      if (btnLabel) {
        btnLabel.textContent = st.ready ? "重新校验并同步配置" : "一键配置 Unity 智能合并";
      }
      renderUnitySetupSteps();
    } else {
      cliBox.classList.add("hidden");
      guideBox.classList.remove("hidden");
      const g = st.manual_guide || {};
      $("unity-guide-cli-cmd").textContent = g.install_cli_command || "irm https://unity.com/install.ps1 | iex";
      $("unity-guide-gitattr").textContent = g.gitattributes_text || "*.unity text merge=unityyamlmerge\n*.prefab text merge=unityyamlmerge";
      $("unity-guide-gitcfg").textContent = g.git_config_text || "";
      $("unity-guide-note").textContent = g.note || "";
    }
  }

  function renderUnitySetupSteps() {
    const box = $("unity-setup-steps");
    const res = state.unitySetupResult;
    if (!res || !res.steps || !res.steps.length) {
      box.classList.add("hidden");
      box.innerHTML = "";
      return;
    }
    box.classList.remove("hidden");
    box.innerHTML = res.steps.map((s) => `
      <div class="unity-check-row">
        <span class="unity-check-icon ${s.ok ? "ok" : "warn"}">${s.ok ? "✓" : "!"}</span>
        <div class="unity-check-main">
          <div class="unity-check-label">${escapeHtml(s.name)}</div>
          <div class="unity-check-detail">${escapeHtml(s.detail)}</div>
          ${s.warning ? `<div class="unity-check-warn">${escapeHtml(s.warning)}</div>` : ""}
        </div>
      </div>
    `).join("");
  }

  async function handleUnityOneClickSetup() {
    const btn = $("btn-unity-oneclick-setup");
    setBusy(btn, true, "正在配置...");
    try {
      const fixPS = $("unity-fix-ps-checkbox").checked;
      const res = await api("/api/unity/setup", {
        method: "POST",
        body: { fix_project_settings: fixPS },
      });
      state.unitySetupResult = res;
      if (res.status) {
        state.unityStatus = res.status;
      }
      renderUnityUI();
      renderUnityModal();
      if (res.ok) {
        toast("Unity 智能合并配置完成，已就绪！", "success", 4200);
      } else {
        toast("已完成部分配置，请查看体检清单中的提示项", "warn", 5000);
      }
      await refreshStatus();
    } catch (err) {
      toast("Unity 一键配置失败: " + err.message, "error", 5500);
    } finally {
      setBusy(btn, false);
    }
  }

  function applySummary(sum, isInitial = false) {
    state.summary = sum;
    const fullPath = sum.repo_root || sum.dir || boot.dir || "";
    $("repo-copy-btn").title = fullPath ? `${fullPath}（点击复制路径）` : "当前目录";

    if (!sum.is_repo) {
      $("repo-name").textContent = "非 Git 目录";
      $("repo-divider").classList.add("hidden");
      $("branch-anchor").classList.add("hidden");
      $("conflict-alert-pill").classList.add("hidden");
      $("non-repo-msg").textContent = sum.error || "该路径未检测到 .git 仓库。";
      if (isInitial) {
        switchView(boot.initialAction === "settings" ? "settings" : "commit");
      } else {
        switchView(state.view);
      }
      return;
    }

    $("repo-name").textContent = sum.repo_name;
    $("repo-divider").classList.remove("hidden");
    $("branch-anchor").classList.remove("hidden");
    $("branch-label").textContent = sum.branch || "HEAD";
    document.title = `Gix — ${sum.repo_name} (${sum.branch})`;

    const totalChanges = (sum.staged_count || 0) + (sum.unstaged_count || 0);
    const changesBadge = $("badge-changes");
    changesBadge.textContent = String(totalChanges);
    changesBadge.classList.toggle("hidden", totalChanges === 0);
    $("total-changes-pill").textContent = String(totalChanges);

    const syncBadge = $("badge-sync");
    if (sum.ahead > 0 || sum.behind > 0) {
      const parts = [];
      if (sum.ahead > 0) parts.push(`↑${sum.ahead}`);
      if (sum.behind > 0) parts.push(`↓${sum.behind}`);
      syncBadge.textContent = parts.join(" ");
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
      $("conflict-alert-text").textContent = sum.conflict_count > 0
        ? `${sum.conflict_count} 个冲突`
        : `${sum.conflict_op} 待完成`;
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

  // ---------------- 顶栏本地 & 远程分支管理 ----------------
  async function loadBranches() {
    if (!state.summary || !state.summary.is_repo) return;
    try {
      const data = await api("/api/branches");
      applyBranches(data);
    } catch (err) {
      toast("加载分支列表失败: " + err.message, "error");
    }
  }

  function applyBranches(data) {
    state.branches = {
      current: data.current || "",
      local: data.local || [],
      remote: data.remote || [],
    };
    state.branchesLoaded = true;
    $("branch-local-count").textContent = String(state.branches.local.length);
    $("branch-remote-count").textContent = String(state.branches.remote.length);
    renderBranchStartSelect();
    renderBranchList();
  }

  function renderBranchStartSelect() {
    const sel = $("branch-new-start");
    const prev = sel.value;
    const opts = [`<option value="">基于当前 (${escapeHtml(state.branches.current || "HEAD")})</option>`];
    if (state.branches.local.length) {
      opts.push(`<optgroup label="本地分支">`);
      for (const b of state.branches.local) {
        opts.push(`<option value="${escapeHtml(b.name)}">${escapeHtml(b.name)}</option>`);
      }
      opts.push(`</optgroup>`);
    }
    if (state.branches.remote.length) {
      opts.push(`<optgroup label="远程分支">`);
      for (const b of state.branches.remote) {
        opts.push(`<option value="${escapeHtml(b.name)}">${escapeHtml(b.name)}</option>`);
      }
      opts.push(`</optgroup>`);
    }
    sel.innerHTML = opts.join("");
    if (prev) sel.value = prev;
  }

  function renderBranchList() {
    const container = $("branch-list");
    container.innerHTML = "";
    const q = state.branchQuery.trim().toLowerCase();
    const match = (b) => {
      if (!q) return true;
      return (b.name || "").toLowerCase().includes(q) ||
        (b.commit_subject || "").toLowerCase().includes(q);
    };

    const showLocal = state.branchScope === "all" || state.branchScope === "local";
    const showRemote = state.branchScope === "all" || state.branchScope === "remote";
    const locals = showLocal ? state.branches.local.filter(match) : [];
    const remotes = showRemote ? state.branches.remote.filter(match) : [];

    if (!locals.length && !remotes.length) {
      const empty = document.createElement("div");
      empty.className = "branch-empty";
      empty.textContent = q ? "没有匹配的分支" : "暂无分支记录";
      container.appendChild(empty);
      return;
    }

    if (locals.length) {
      if (state.branchScope === "all") {
        const g = document.createElement("div");
        g.className = "branch-group-title";
        g.innerHTML = `<span>本地分支</span><span>${locals.length}</span>`;
        container.appendChild(g);
      }
      for (const b of locals) {
        container.appendChild(buildBranchRow(b));
      }
    }

    if (remotes.length) {
      if (state.branchScope === "all") {
        const g = document.createElement("div");
        g.className = "branch-group-title";
        g.innerHTML = `<span>远程分支</span><span>${remotes.length}</span>`;
        container.appendChild(g);
      }
      for (const b of remotes) {
        container.appendChild(buildBranchRow(b));
      }
    }
  }

  function buildBranchRow(b) {
    const row = document.createElement("div");
    row.className = "branch-row" + (b.is_current ? " current" : "");
    row.tabIndex = 0;

    let statusTag = "";
    if (!b.is_remote) {
      if (b.gone) {
        statusTag = `<span class="micro-tag tag-warn">上游已删</span>`;
      } else if (b.ahead > 0 || b.behind > 0) {
        const p = [];
        if (b.ahead > 0) p.push(`↑${b.ahead}`);
        if (b.behind > 0) p.push(`↓${b.behind}`);
        statusTag = `<span class="micro-tag">${p.join(" ")}</span>`;
      }
    }

    const nameHtml = b.is_remote && b.remote
      ? `<span class="branch-row-remote-prefix">${escapeHtml(b.remote)}/</span>${escapeHtml(b.short_name)}`
      : escapeHtml(b.name);

    const iconId = b.is_current ? "ic-check" : (b.is_remote ? "ic-globe" : "ic-branch");

    row.innerHTML = `
      <span class="branch-row-icon">${svgIcon(iconId, "ic ic-sm")}</span>
      <div class="branch-row-main">
        <div class="branch-row-top">
          <span class="branch-row-name" title="${escapeHtml(b.name)}">${nameHtml}</span>
          ${statusTag}
        </div>
        <div class="branch-row-sub" title="${escapeHtml(b.commit_subject || "")}">${escapeHtml(b.commit_hash || "")} ${escapeHtml(b.commit_subject || "")}</div>
      </div>
      <div class="branch-row-right">
        <span class="branch-row-date">${escapeHtml(b.commit_date || "")}</span>
        <div class="branch-row-actions"></div>
      </div>
    `;

    const actions = row.querySelector(".branch-row-actions");

    if (!b.is_current) {
      const mergeBtn = document.createElement("button");
      mergeBtn.type = "button";
      mergeBtn.className = "icon-btn icon-btn-sm";
      mergeBtn.title = `合并 ${b.name} 到当前分支`;
      mergeBtn.setAttribute("aria-label", `合并 ${b.name}`);
      mergeBtn.innerHTML = svgIcon("ic-merge", "ic ic-xs");
      mergeBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        handleMergeBranch(b);
      });
      actions.appendChild(mergeBtn);
    }

    if (!b.is_remote) {
      const renameBtn = document.createElement("button");
      renameBtn.type = "button";
      renameBtn.className = "icon-btn icon-btn-sm";
      renameBtn.title = `重命名 ${b.name}`;
      renameBtn.setAttribute("aria-label", `重命名 ${b.name}`);
      renameBtn.innerHTML = svgIcon("ic-edit", "ic ic-xs");
      renameBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        handleRenameBranch(b);
      });
      actions.appendChild(renameBtn);
    }

    if (!b.is_current) {
      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "icon-btn icon-btn-sm text-danger";
      delBtn.title = b.is_remote ? `删除远程分支 ${b.name}` : `删除本地分支 ${b.name}`;
      delBtn.setAttribute("aria-label", `删除 ${b.name}`);
      delBtn.innerHTML = svgIcon("ic-trash", "ic ic-xs");
      delBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        handleDeleteBranch(b);
      });
      actions.appendChild(delBtn);
    }

    if (!b.is_current) {
      row.addEventListener("click", () => handleCheckoutBranch(b));
      row.addEventListener("keydown", (e) => {
        if (e.key === "Enter") handleCheckoutBranch(b);
      });
    }

    return row;
  }

  async function handleCheckoutBranch(b) {
    try {
      const res = await api("/api/branches/checkout", {
        method: "POST",
        body: { name: b.name, is_remote: !!b.is_remote },
      });
      state.selectedFile = null;
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      closeAllPopovers();
      toast(
        b.is_remote
          ? `已检出远程分支并切换到本地分支 ${res.branch}`
          : `已切换到分支 ${res.branch}`,
        "success"
      );
    } catch (err) {
      toast(err.message, "error", 5000);
    }
  }

  async function handleCreateBranch() {
    const name = $("branch-new-name").value.trim();
    if (!name) {
      toast("请输入新分支名称", "warn");
      $("branch-new-name").focus();
      return;
    }
    const startPoint = $("branch-new-start").value;
    const btn = $("btn-branch-create-submit");
    setBusy(btn, true, "创建中...");
    try {
      const res = await api("/api/branches/create", {
        method: "POST",
        body: { name, start_point: startPoint, checkout: true },
      });
      $("branch-new-name").value = "";
      $("branch-create-box").classList.add("hidden");
      state.selectedFile = null;
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      closeAllPopovers();
      toast(`已创建并切换到分支 ${name}`, "success");
    } catch (err) {
      toast(err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleRenameBranch(b) {
    const newName = await openPromptModal({
      title: "重命名本地分支",
      desc: `为分支 ${b.name} 输入新名称：`,
      defaultValue: b.name,
      placeholder: "输入新的分支名",
      confirmText: "保存",
    });
    if (!newName || newName === b.name) return;
    try {
      const res = await api("/api/branches/rename", {
        method: "POST",
        body: { old_name: b.name, new_name: newName },
      });
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      toast(`已重命名为 ${newName}`, "success");
    } catch (err) {
      toast(err.message, "error", 5000);
    }
  }

  async function handleDeleteBranch(b) {
    if (b.is_remote) {
      const ok = await openConfirmModal({
        title: "删除远程分支",
        desc: `确定从远端 ${b.remote} 永久删除分支 ${b.short_name}？该操作会影响团队成员。`,
        confirmText: "删除远程分支",
        danger: true,
      });
      if (!ok) return;
      try {
        const res = await api("/api/branches/delete", {
          method: "POST",
          body: { name: b.name, remote: b.remote, short_name: b.short_name, is_remote: true },
        });
        if (res.branches) applyBranches(res.branches);
        if (res.summary) applySummary(res.summary);
        toast(`已删除远程分支 ${b.name}`, "success");
      } catch (err) {
        toast(err.message, "error", 5000);
      }
      return;
    }

    const ok = await openConfirmModal({
      title: "删除本地分支",
      desc: `确定删除本地分支 ${b.name}？`,
      confirmText: "删除",
      danger: true,
    });
    if (!ok) return;

    try {
      const res = await api("/api/branches/delete", {
        method: "POST",
        body: { name: b.name, is_remote: false, force: false },
      });
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      toast(`已删除本地分支 ${b.name}`, "success");
    } catch (err) {
      if (err.status === 409 && err.data && err.data.unmerged) {
        const forceOk = await openConfirmModal({
          title: "分支尚未完全合并",
          desc: `本地分支 ${b.name} 包含未合并的提交，是否强制删除 (-D)？`,
          confirmText: "强制删除",
          danger: true,
        });
        if (!forceOk) return;
        try {
          const res = await api("/api/branches/delete", {
            method: "POST",
            body: { name: b.name, is_remote: false, force: true },
          });
          if (res.branches) applyBranches(res.branches);
          if (res.summary) applySummary(res.summary);
          toast(`已强制删除本地分支 ${b.name}`, "success");
        } catch (ferr) {
          toast(ferr.message, "error", 5000);
        }
      } else {
        toast(err.message, "error", 5000);
      }
    }
  }

  async function handleMergeBranch(b) {
    const current = state.summary ? state.summary.branch : "当前分支";
    const ok = await openConfirmModal({
      title: "合并分支",
      desc: `将 ${b.name} 合并到当前分支 ${current}？`,
      confirmText: "执行合并",
    });
    if (!ok) return;
    try {
      const res = await api("/api/branches/merge", {
        method: "POST",
        body: { source: b.name },
      });
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      closeAllPopovers();
      const r = res.result || {};
      if (r.has_conflicts) {
        toast(`合并 ${b.name} 产生 ${(r.conflict_files || []).length} 个冲突，已进入冲突解决`, "warn", 4500);
        switchView("resolve");
      } else if (r.success) {
        toast(`已将 ${b.name} 合并到 ${current}`, "success");
      } else {
        toast("合并失败: " + (res.error || r.output || "未知错误"), "error", 5000);
      }
    } catch (err) {
      toast("合并失败: " + err.message, "error", 5000);
    }
  }

  async function handleFetchBranches() {
    const btn = $("btn-branch-fetch");
    btn.disabled = true;
    btn.classList.add("is-spinning");
    try {
      const res = await api("/api/branches/fetch", { method: "POST", body: {} });
      if (res.branches) applyBranches(res.branches);
      if (res.summary) applySummary(res.summary);
      toast("已同步远程分支列表", "success");
    } catch (err) {
      toast(err.message, "error", 5000);
    } finally {
      btn.disabled = false;
      btn.classList.remove("is-spinning");
    }
  }

  // ---------------- 视图 1：提交（经典两栏） ----------------
  function renderCommitFiles(sum) {
    const files = sum.files || [];
    const staged = files.filter((f) => f.staged);
    const unstaged = files.filter((f) => f.unstaged || f.untracked || f.conflicted);

    $("staged-count").textContent = String(staged.length);
    $("unstaged-count").textContent = String(unstaged.length);

    renderFileGroup($("staged-list"), staged, true);
    renderFileGroup($("unstaged-list"), unstaged, false);

    // 校验当前选中文件是否依然有效；若无选中且存在文件则自动选中首项
    const allPairs = [
      ...staged.map((f) => ({ path: f.path, staged: true })),
      ...unstaged.map((f) => ({ path: f.path, staged: false })),
    ];
    if (allPairs.length === 0) {
      state.selectedFile = null;
      $("commit-diff-title").textContent = "工作区干净";
      $("commit-diff-tag").classList.add("hidden");
      $("btn-diff-toggle-stage").classList.add("hidden");
      const body = $("commit-diff-body");
      body.classList.add("empty-state");
      body.textContent = "当前没有未提交的变更文件";
      return;
    }

    const stillExists = state.selectedFile &&
      allPairs.some((p) => p.path === state.selectedFile.path && p.staged === state.selectedFile.staged);
    if (!stillExists) {
      selectCommitFile(allPairs[0].path, allPairs[0].staged);
    } else {
      updateDiffHeaderControls();
    }
  }

  function splitPathParts(p) {
    const norm = String(p || "").replace(/\\/g, "/");
    const idx = norm.lastIndexOf("/");
    if (idx < 0) return { base: norm, dir: "" };
    return { base: norm.slice(idx + 1), dir: norm.slice(0, idx) };
  }

  function renderFileGroup(container, list, isStaged) {
    container.innerHTML = "";
    if (!list.length) {
      const empty = document.createElement("div");
      empty.className = "file-empty-hint";
      empty.textContent = isStaged ? "暂无已暂存文件" : "暂无未暂存变更";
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
          if (state.selectedFile && state.selectedFile.path === f.path) {
            state.selectedFile = { path: f.path, staged: cb.checked };
          }
          applySummary(nextSum);
        } catch (err) {
          cb.checked = !cb.checked;
          toast(err.message, "error");
        }
      });

      const code = f.conflicted ? "U" : (isStaged ? f.index_code : (f.untracked ? "?" : f.worktree_code));
      const cleanCode = (code || "M").trim() || "M";
      const cls = f.conflicted ? "st-U" : (cleanCode === "?" ? "st-Q" : `st-${cleanCode}`);
      const badge = document.createElement("span");
      badge.className = `status-letter ${cls}`;
      badge.textContent = cleanCode;

      const { base, dir } = splitPathParts(f.path);
      const textWrap = document.createElement("div");
      textWrap.className = "file-item-text";
      textWrap.title = f.path;
      textWrap.innerHTML = `<span class="file-item-base">${escapeHtml(base)}</span>` +
        (dir ? `<span class="file-item-dir">${escapeHtml(dir)}</span>` : "");

      row.appendChild(cb);
      row.appendChild(textWrap);
      row.appendChild(badge);
      row.addEventListener("click", () => selectCommitFile(f.path, isStaged));
      container.appendChild(row);
    }
  }

  function updateDiffHeaderControls() {
    const sel = state.selectedFile;
    const tag = $("commit-diff-tag");
    const toggleBtn = $("btn-diff-toggle-stage");
    if (!sel) {
      tag.classList.add("hidden");
      toggleBtn.classList.add("hidden");
      return;
    }
    $("commit-diff-title").textContent = sel.path;
    tag.textContent = sel.staged ? "已暂存" : "工作区";
    tag.className = `micro-tag ${sel.staged ? "tag-success" : ""}`;
    toggleBtn.textContent = sel.staged ? "取消暂存" : "暂存此文件";
    toggleBtn.classList.remove("hidden");
  }

  async function selectCommitFile(path, staged) {
    state.selectedFile = { path, staged };
    // 更新选中高亮（不触发递归）
    document.querySelectorAll("#staged-list .file-item, #unstaged-list .file-item").forEach((el) => {
      const titleEl = el.querySelector(".file-item-text");
      const inStaged = el.parentElement && el.parentElement.id === "staged-list";
      el.classList.toggle("selected", titleEl && titleEl.title === path && inStaged === staged);
    });
    updateDiffHeaderControls();

    try {
      const data = await api(`/api/repo/diff?path=${encodeURIComponent(path)}&staged=${staged ? "1" : "0"}`);
      renderUnifiedDiffText($("commit-diff-body"), data.diff || "");
    } catch (err) {
      const body = $("commit-diff-body");
      body.classList.add("empty-state");
      body.textContent = "加载差异失败: " + err.message;
    }
  }

  function renderUnifiedDiffText(container, diffText) {
    container.classList.remove("empty-state");
    if (!diffText.trim()) {
      container.classList.add("empty-state");
      container.textContent = "该文件没有可显示的文本差异";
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

  function updateCommitOptionsDot() {
    const modified =
      $("commit-type").value !== "" ||
      $("commit-hint").value.trim() !== "" ||
      $("commit-noverify").checked ||
      $("commit-lang").value !== state.defaultCommitLang ||
      $("commit-oneline").checked !== state.defaultCommitOneLine;
    $("commit-options-dot").classList.toggle("hidden", !modified);
  }

  function updateCommitRefineVisibility() {
    const hasMsg = $("commit-message").value.trim().length > 0;
    $("btn-commit-refine-toggle").classList.toggle("hidden", !hasMsg);
    if (!hasMsg) {
      $("commit-refine-bar").classList.add("hidden");
    }
  }

  async function generateCommitMessage(feedback = "") {
    const btn = feedback ? $("btn-commit-rewrite") : $("btn-ai-commit");
    const hasStaged = state.summary && state.summary.staged_count > 0;
    const hasUnstaged = state.summary && state.summary.unstaged_count > 0;
    const autoStage = !hasStaged && hasUnstaged;

    setBusy(btn, true, feedback ? "重写中..." : "生成中...");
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
      updateCommitRefineVisibility();
      if (res.total_tokens > 0) {
        $("commit-token-info").textContent = `${res.total_tokens} tok`;
      }
      if (autoStage) {
        toast("已自动暂存全部变更并生成提交信息", "info");
        await refreshStatus();
      }
      if (feedback) {
        $("commit-feedback").value = "";
        $("commit-refine-bar").classList.add("hidden");
      }
      toast("提交信息已生成", "success");
    } catch (err) {
      toast("生成失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function executeCommit(alsoPush = false) {
    const msg = $("commit-message").value.trim();
    if (!msg) {
      toast("请先输入或生成提交信息", "warn");
      $("commit-message").focus();
      return;
    }
    const btn = alsoPush ? $("btn-commit-push") : $("btn-commit-only");
    setBusy(btn, true, alsoPush ? "提交中..." : "提交中...");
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
      updateCommitRefineVisibility();
      state.selectedFile = null;
      applySummary(res.summary);
      toast("提交成功", "success");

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

  // ---------------- 视图 2：同步 ----------------
  function renderSyncInfo(sum) {
    $("ahead-count").textContent = String(sum.ahead || 0);
    $("behind-count").textContent = String(sum.behind || 0);

    const pair = sum.upstream
      ? `${sum.branch} ↔ ${sum.upstream}`
      : `${sum.branch}（未关联上游）`;
    $("sync-branch-pair").textContent = pair;

    const statusEl = $("sync-status-summary");
    if (!sum.upstream) {
      statusEl.textContent = "待发布";
      statusEl.className = "micro-tag tag-warn";
    } else if (sum.ahead === 0 && sum.behind === 0) {
      statusEl.textContent = "已同步";
      statusEl.className = "micro-tag tag-success";
    } else {
      const parts = [];
      if (sum.ahead > 0) parts.push(`领先 ${sum.ahead}`);
      if (sum.behind > 0) parts.push(`落后 ${sum.behind}`);
      statusEl.textContent = parts.join(" · ");
      statusEl.className = "micro-tag tag-accent";
    }

    const remotes = sum.remotes && sum.remotes.length ? sum.remotes : ["origin"];
    for (const selId of ["pull-remote", "push-remote"]) {
      const sel = $(selId);
      const prev = sel.value;
      sel.innerHTML = `<option value="">默认远端</option>` +
        remotes.map((r) => `<option value="${escapeHtml(r)}">${escapeHtml(r)}</option>`).join("");
      if (prev && remotes.includes(prev)) sel.value = prev;
    }

    renderSyncActiveFlags();

    const listEl = $("sync-commits-list");
    listEl.innerHTML = "";
    const sections = [
      { title: `待推送提交 (${(sum.outgoing || []).length})`, items: sum.outgoing || [] },
      { title: `待拉取提交 (${(sum.incoming || []).length})`, items: sum.incoming || [] },
      { title: "最近提交", items: sum.recent || [] },
    ];

    let renderedAny = false;
    for (const sec of sections) {
      if (!sec.items.length) continue;
      renderedAny = true;
      const wrap = document.createElement("div");
      const h = document.createElement("div");
      h.className = "timeline-section-title";
      h.textContent = sec.title;
      wrap.appendChild(h);

      const group = document.createElement("div");
      group.className = "timeline-group";
      for (const c of sec.items) {
        const div = document.createElement("div");
        div.className = "commit-row";
        div.innerHTML = `
          <div class="commit-subject" title="${escapeHtml(c.subject)}">${escapeHtml(c.subject)}</div>
          <div class="commit-meta">
            <span>${escapeHtml(c.author)}</span>
            <span>${escapeHtml(c.date)}</span>
            <span class="commit-hash">${escapeHtml(c.hash)}</span>
          </div>
        `;
        group.appendChild(div);
      }
      wrap.appendChild(group);
      listEl.appendChild(wrap);
    }

    if (!renderedAny) {
      const empty = document.createElement("div");
      empty.className = "branch-empty";
      empty.textContent = "暂无提交记录";
      listEl.appendChild(empty);
    }
  }

  function renderSyncActiveFlags() {
    const flags = [];
    const mode = $("pull-mode").value;
    if (mode === "rebase") flags.push("Rebase");
    else if (mode === "ff-only") flags.push("FF-only");
    if ($("push-force-lease").checked) flags.push("--force-with-lease");
    if ($("push-tags").checked) flags.push("--tags");
    if ($("push-set-upstream").checked) flags.push("-u");

    const box = $("sync-active-flags");
    box.innerHTML = flags.map((f) => `<span class="micro-tag tag-warn">${escapeHtml(f)}</span>`).join("");
  }

  function setLogDrawerOpen(open) {
    const drawer = $("sync-log-drawer");
    drawer.classList.toggle("collapsed", !open);
    $("btn-toggle-log").setAttribute("aria-expanded", open ? "true" : "false");
  }

  function appendLog(line) {
    const pre = $("git-log-output");
    if (pre.textContent.startsWith("就绪。")) pre.textContent = "";
    pre.textContent += (pre.textContent ? "\n" : "") + line;
    pre.scrollTop = pre.scrollHeight;
    $("log-latest-line").textContent = line;
  }

  async function runGitPull(onDone) {
    if (state.streaming) return;
    state.streaming = true;
    setLogDrawerOpen(true);
    $("sync-conflict-banner").classList.add("hidden");
    $("sync-rejected-banner").classList.add("hidden");
    $("btn-cancel-git").classList.remove("hidden");
    setBusy($("btn-run-pull"), true, "拉取中...");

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
            $("sync-conflict-title").textContent = `拉取过程中检测到 ${(r.conflict_files || []).length} 个冲突文件`;
            $("sync-conflict-files").textContent = (r.conflict_files || []).join(", ");
            $("sync-conflict-banner").classList.remove("hidden");
            toast("检测到合并冲突，可前往 AI 解决", "warn", 4500);
          } else if (r.success) {
            appendLog("[完成] Pull 成功");
            toast("拉取完成", "success");
          } else {
            appendLog("[失败] " + (d.error || "Pull 失败"));
            toast("拉取失败，请查看日志", "error", 5000);
          }
          if (onDone) onDone(r);
        },
      });
    } catch (err) {
      appendLog("[异常] " + err.message);
      toast("拉取请求失败: " + err.message, "error");
    } finally {
      state.streaming = false;
      $("btn-cancel-git").classList.add("hidden");
      setBusy($("btn-run-pull"), false);
    }
  }

  async function runGitPush() {
    if (state.streaming) return;
    state.streaming = true;
    setLogDrawerOpen(true);
    $("sync-rejected-banner").classList.add("hidden");
    $("btn-cancel-git").classList.remove("hidden");
    setBusy($("btn-run-push"), true, "推送中...");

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
            appendLog("[完成] Push 成功");
            toast("推送完成", "success");
          } else if (r.rejected_remote_ahead) {
            $("sync-rejected-banner").classList.remove("hidden");
            appendLog("[提示] 远端存在新提交，推送被拒绝 (non-fast-forward)");
            toast("远端有更新，请先拉取再推送", "warn", 4500);
          } else {
            appendLog("[失败] " + (d.error || "Push 失败"));
            toast("推送失败，请查看日志", "error", 5000);
          }
        },
      });
    } catch (err) {
      appendLog("[异常] " + err.message);
      toast("推送请求失败: " + err.message, "error");
    } finally {
      state.streaming = false;
      $("btn-cancel-git").classList.add("hidden");
      setBusy($("btn-run-push"), false);
    }
  }

  // ---------------- 视图 3：冲突解决（TortoiseGit 风格逐文件清单 + 对比工作台） ----------------
  async function loadConflicts() {
    try {
      const data = await api("/api/conflicts");
      state.conflicts = data.files || [];
      state.resolvedConflicts = data.resolved || [];
      state.conflictMeta = data.meta || { operation: "none" };
      const activePaths = new Set(state.conflicts.map((f) => f.path));
      for (const p of Array.from(state.selectedConflictPaths)) {
        if (!activePaths.has(p)) state.selectedConflictPaths.delete(p);
      }
      if (data.unity) {
        state.unityStatus = data.unity;
        renderUnityUI();
      }
      renderConflictWorkspace();
    } catch (err) {
      toast("加载冲突列表失败: " + err.message, "error");
    }
  }

  function isSpecialConflict(f) {
    return !!(f && (f.is_binary || (f.is_delete_mod && !(f.hunks || []).length)));
  }

  function conflictSideLabel(f, side) {
    if (side === "ours") {
      if (f && f.is_delete_mod && !f.has_ours) return "本地(删)";
      return "本地";
    }
    if (side === "theirs") {
      if (f && f.is_delete_mod && !f.has_theirs) return "传入(删)";
      return "传入";
    }
    return "删除";
  }

  function strategyBadgeClass(strategy) {
    switch (strategy) {
      case "ours": return "micro-tag tag-accent";
      case "theirs": return "micro-tag tag-success";
      case "delete": return "micro-tag tag-danger";
      case "unity": return "micro-tag tag-unity";
      case "ai": return "micro-tag tag-accent";
      default: return "micro-tag";
    }
  }

  function getFilteredUnresolvedConflicts() {
    const q = state.conflictFilter.trim().toLowerCase();
    if (!q) return state.conflicts;
    return state.conflicts.filter((f) => (f.path || "").toLowerCase().includes(q));
  }

  function getFilteredResolvedConflicts() {
    const q = state.conflictFilter.trim().toLowerCase();
    if (!q) return state.resolvedConflicts;
    return state.resolvedConflicts.filter((f) => (f.path || "").toLowerCase().includes(q));
  }

  function renderConflictWorkspace() {
    closeContextMenu();
    const files = state.conflicts;
    const resolved = state.resolvedConflicts;
    const meta = state.conflictMeta || { operation: "none" };
    const op = meta.operation || "none";
    const inOp = op !== "none" && op !== "manual";

    const opNames = {
      none: "无冲突",
      merge: "MERGE",
      rebase: "REBASE",
      "cherry-pick": "CHERRY-PICK",
      manual: "冲突",
    };
    const opBadge = $("resolve-op-badge");
    opBadge.textContent = opNames[op] || op;
    opBadge.className = "micro-tag " + (files.length > 0 ? "tag-danger" : (inOp || resolved.length > 0 ? "tag-success" : ""));

    $("resolve-heads-info").textContent = [
      meta.ours_head ? `本地: ${meta.ours_head}` : "",
      meta.theirs_head ? `传入: ${meta.theirs_head}` : "",
    ].filter(Boolean).join("  ·  ");

    $("btn-conflict-abort").classList.toggle("hidden", !inOp);
    $("btn-ai-resolve-all").classList.toggle("hidden", files.length === 0);

    const unityFiles = files.filter((f) => f.is_unity_asset && !isSpecialConflict(f));
    const unityReady = isUnityReady();
    const unityBanner = $("unity-conflict-banner");
    if (unityFiles.length > 0 && state.unityStatus && state.unityStatus.is_unity_project) {
      unityBanner.classList.remove("hidden");
      if (unityReady) {
        unityBanner.className = "banner banner-success";
        $("unity-conflict-banner-title").textContent = `检测到 ${unityFiles.length} 个 Unity 资产冲突（UnityYAMLMerge 已就绪）`;
        $("unity-conflict-banner-desc").textContent = "可在下方列表逐文件选择保留本地/传入，或手动点击「Unity」按钮 / 右侧批量合并执行 UnityYAMLMerge（已合并资产支持一键撤销）。";
        $("btn-unity-banner-setup").classList.add("hidden");
        $("btn-unity-resolve-all").classList.remove("hidden");
      } else {
        unityBanner.className = "banner banner-warn";
        $("unity-conflict-banner-title").textContent = `检测到 ${unityFiles.length} 个 Unity 资产冲突，UnityYAMLMerge 尚未配置就绪`;
        $("unity-conflict-banner-desc").textContent = "可在列表中逐文件选择保留本地/传入，或先配置 Unity 智能合并后再处理场景与预制件。";
        $("btn-unity-banner-setup").classList.remove("hidden");
        $("btn-unity-resolve-all").classList.add("hidden");
      }
    } else {
      unityBanner.classList.add("hidden");
    }

    const resolveAllLabel = $("btn-ai-resolve-all").querySelector(".btn-label");
    if (resolveAllLabel && !$("btn-ai-resolve-all").disabled) {
      const nextText = (unityReady && unityFiles.length > 0) ? "智能批量解决" : "AI 批量生成";
      resolveAllLabel.textContent = nextText;
      resolveAllLabel.dataset.origText = nextText;
    }

    // 顶部收尾横幅与完成按钮
    const showFinish = files.length === 0 && inOp;
    $("resolve-finish-card").classList.toggle("hidden", !showFinish);
    $("btn-conflict-continue").classList.toggle("hidden", !showFinish);
    if (showFinish) {
      const isMerge = op === "merge";
      $("resolve-merge-msg-box").classList.toggle("hidden", !isMerge);
      if (isMerge && !$("resolve-merge-msg").value && meta.merge_msg) {
        $("resolve-merge-msg").value = meta.merge_msg.split("\n")[0];
      }
      const finishLabel = isMerge ? "完成合并提交" : `继续 ${op}`;
      $("btn-finish-operation").querySelector(".btn-label").textContent = finishLabel;
      $("btn-conflict-continue").querySelector(".btn-label").textContent = finishLabel;
    }

    // 进度描述
    if (files.length > 0 && resolved.length > 0) {
      $("resolve-progress-text").textContent = `剩余 ${files.length} 个未解决 · 已解决 ${resolved.length} 个`;
    } else if (files.length > 0) {
      $("resolve-progress-text").textContent = `共 ${files.length} 个冲突文件，可逐文件选择保留版本或合并`;
    } else if (showFinish) {
      $("resolve-progress-text").textContent = resolved.length > 0
        ? `所有冲突已解决（共 ${resolved.length} 个），等待完成收尾`
        : "所有冲突已解决，等待完成收尾";
    } else if (resolved.length > 0) {
      $("resolve-progress-text").textContent = `已处理 ${resolved.length} 个冲突文件（支持撤销重选）`;
    } else {
      $("resolve-progress-text").textContent = "工作区干净，无合并冲突";
    }

    // 完全无冲突且无会话已解决记录 -> 展示空态
    if (files.length === 0 && resolved.length === 0) {
      $("resolve-empty").classList.toggle("hidden", showFinish);
      $("resolve-workspace").classList.add("hidden");
      return;
    }

    $("resolve-empty").classList.add("hidden");
    $("resolve-workspace").classList.remove("hidden");

    if (files.length > 0 && !files.some((f) => f.path === state.activeConflictPath)) {
      state.activeConflictPath = files[0].path;
    }

    renderConflictSidebar();

    if (files.length === 0) {
      $("resolved-all-placeholder").classList.remove("hidden");
      $("conflict-workbench-active").classList.add("hidden");
    } else {
      $("resolved-all-placeholder").classList.add("hidden");
      $("conflict-workbench-active").classList.remove("hidden");
      renderActiveConflictFile();
    }
  }

  function renderConflictSidebar() {
    const allFiles = state.conflicts;
    const allResolved = state.resolvedConflicts;
    const visibleFiles = getFilteredUnresolvedConflicts();
    const visibleResolved = getFilteredResolvedConflicts();
    const unityReady = isUnityReady();

    $("conflict-sidebar-counts").textContent = allResolved.length > 0
      ? `${allFiles.length} 待处理 / ${allResolved.length} 已解决`
      : String(allFiles.length);
    $("conflict-unresolved-count").textContent = String(visibleFiles.length);
    $("conflict-resolved-count").textContent = String(visibleResolved.length);

    // 同步全选复选框
    const selectAllEl = $("conflict-select-all");
    const checkedVisible = visibleFiles.filter((f) => state.selectedConflictPaths.has(f.path)).length;
    selectAllEl.disabled = visibleFiles.length === 0;
    selectAllEl.checked = visibleFiles.length > 0 && checkedVisible === visibleFiles.length;
    selectAllEl.indeterminate = checkedVisible > 0 && checkedVisible < visibleFiles.length;

    // 同步批量操作条
    const selectedObjs = allFiles.filter((f) => state.selectedConflictPaths.has(f.path));
    const selectedCount = selectedObjs.length;
    const batchBar = $("conflict-batch-bar");
    batchBar.classList.toggle("has-selection", selectedCount > 0);
    batchBar.classList.toggle("hidden", allFiles.length === 0);
    $("conflict-selected-count").textContent = selectedCount > 0
      ? `已勾选 ${selectedCount} 个文件`
      : "勾选文件可批量选版本";

    const hasAITargets = selectedObjs.some((f) => !isSpecialConflict(f));
    const hasUnityTargets = unityReady && selectedObjs.some((f) => f.is_unity_asset && !isSpecialConflict(f));
    const hasDeleteTargets = selectedObjs.some((f) => f.is_delete_mod);

    $("btn-batch-ours").disabled = selectedCount === 0;
    $("btn-batch-theirs").disabled = selectedCount === 0;
    $("btn-batch-ai").disabled = !hasAITargets;
    $("btn-batch-unity").classList.toggle("hidden", !hasUnityTargets);
    $("btn-batch-unity").disabled = !hasUnityTargets;
    $("btn-batch-delete").classList.toggle("hidden", !hasDeleteTargets);
    $("btn-batch-delete").disabled = !hasDeleteTargets;

    // 未解决分组
    $("conflict-unresolved-group").classList.toggle("hidden", allFiles.length === 0);
    const listEl = $("conflict-file-list");
    listEl.innerHTML = "";
    if (allFiles.length > 0 && visibleFiles.length === 0) {
      listEl.innerHTML = `<div class="file-empty-hint">没有匹配的未解决文件</div>`;
    }
    const meta = state.conflictMeta || {};
    const oursTip = meta.ours_head ? `采用本地版本 (Ours): ${meta.ours_head}` : "采用本地版本 (Ours)";
    const theirsTip = meta.theirs_head ? `采用传入版本 (Theirs): ${meta.theirs_head}` : "采用传入版本 (Theirs)";

    for (const f of visibleFiles) {
      const draft = state.conflictDrafts[f.path];
      const isSelected = f.path === state.activeConflictPath;
      const isChecked = state.selectedConflictPaths.has(f.path);
      const special = isSpecialConflict(f);

      const card = document.createElement("div");
      card.className = "conflict-card" + (isSelected ? " selected" : "") + (isChecked ? " checked" : "");

      let tagText = draft ? (draft.hasConflicts ? "待确认" : "已生成") : (f.is_binary ? "BIN" : (f.is_delete_mod ? f.status_code : `${(f.hunks || []).length}处`));
      let tagCls = draft ? (draft.hasConflicts ? "micro-tag tag-warn" : "micro-tag tag-accent") : "micro-tag";
      if (!draft && f.is_unity_asset && !f.is_binary) {
        tagText = f.unity_asset_kind === "scene" ? "Scene" : (f.unity_asset_kind === "prefab" ? "Prefab" : "Unity");
        tagCls = "micro-tag tag-unity";
      }

      const { base, dir } = splitPathParts(f.path);
      const topRow = document.createElement("div");
      topRow.className = "conflict-card-top";

      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = isChecked;
      cb.title = "勾选以参与批量操作";
      cb.addEventListener("click", (e) => {
        e.stopPropagation();
        if (cb.checked) state.selectedConflictPaths.add(f.path);
        else state.selectedConflictPaths.delete(f.path);
        renderConflictSidebar();
      });

      const statusSpan = document.createElement("span");
      statusSpan.className = "status-letter st-U";
      statusSpan.textContent = f.status_code;

      const textWrap = document.createElement("div");
      textWrap.className = "file-item-text";
      textWrap.title = f.path;
      textWrap.innerHTML = `<span class="file-item-base">${escapeHtml(base)}</span>` +
        (dir ? `<span class="file-item-dir">${escapeHtml(dir)}</span>` : "");

      const tagSpan = document.createElement("span");
      tagSpan.className = tagCls;
      tagSpan.textContent = tagText;

      topRow.appendChild(cb);
      topRow.appendChild(statusSpan);
      topRow.appendChild(textWrap);
      topRow.appendChild(tagSpan);

      // 第二行：逐文件快捷版本选择按钮组
      const actRow = document.createElement("div");
      actRow.className = "conflict-card-actions";

      const mkBtn = (label, cls, title, onClick) => {
        const b = document.createElement("button");
        b.type = "button";
        b.className = `mini-act-btn ${cls || ""}`.trim();
        b.textContent = label;
        b.title = title;
        b.addEventListener("click", (e) => {
          e.stopPropagation();
          onClick(b);
        });
        return b;
      };

      actRow.appendChild(mkBtn(conflictSideLabel(f, "ours"), "", oursTip, () => handleSideStrategy("ours", f.path)));
      actRow.appendChild(mkBtn(conflictSideLabel(f, "theirs"), "", theirsTip, () => handleSideStrategy("theirs", f.path)));

      if (!special) {
        if (f.is_unity_asset && unityReady) {
          actRow.appendChild(mkBtn("Unity", "mini-act-unity", "使用 UnityYAMLMerge 语义合并此资产", (btn) => {
            state.activeConflictPath = f.path;
            handleUnityResolveOne(f.path, btn);
          }));
        }
        actRow.appendChild(mkBtn("AI", "mini-act-accent", "使用大模型生成合并方案并在右侧审阅", (btn) => {
          state.activeConflictPath = f.path;
          renderConflictWorkspace();
          handleResolveOne("", f.path, btn);
        }));
      }
      if (f.is_delete_mod) {
        actRow.appendChild(mkBtn("删除", "mini-act-danger", "删除此冲突文件并标记已解决", () => handleSideStrategy("delete", f.path)));
      }

      card.appendChild(topRow);
      card.appendChild(actRow);

      card.addEventListener("click", () => {
        state.activeConflictPath = f.path;
        renderConflictWorkspace();
      });
      card.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        e.stopPropagation();
        const targetPaths = (state.selectedConflictPaths.has(f.path) && state.selectedConflictPaths.size > 1)
          ? Array.from(state.selectedConflictPaths)
          : [f.path];
        openConflictContextMenu(e, { kind: "unresolved", paths: targetPaths, primary: f });
      });

      listEl.appendChild(card);
    }

    // 已解决分组（可一键撤销重选）
    const resolvedGroup = $("conflict-resolved-group");
    resolvedGroup.classList.toggle("hidden", allResolved.length === 0);
    const resListEl = $("conflict-resolved-list");
    resListEl.innerHTML = "";
    if (allResolved.length > 0 && visibleResolved.length === 0) {
      resListEl.innerHTML = `<div class="file-empty-hint">没有匹配的已解决文件</div>`;
    }
    for (const rec of visibleResolved) {
      const { base, dir } = splitPathParts(rec.path);
      const row = document.createElement("div");
      row.className = "conflict-resolved-item";
      row.title = `${rec.path}（${rec.strategy_label}）`;

      const icon = document.createElement("span");
      icon.className = "conflict-resolved-icon";
      icon.innerHTML = svgIcon("ic-check", "ic ic-xs");

      const info = document.createElement("div");
      info.className = "conflict-resolved-info";
      info.innerHTML = `
        <div class="conflict-resolved-path">
          <span class="file-item-base">${escapeHtml(base)}</span>
          ${dir ? `<span class="file-item-dir">${escapeHtml(dir)}</span>` : ""}
        </div>
        <div class="conflict-resolved-meta">
          <span class="${strategyBadgeClass(rec.strategy)}">${escapeHtml(rec.strategy_label)}</span>
          ${rec.resolved_at ? `<span class="meta-text">${escapeHtml(rec.resolved_at)}</span>` : ""}
        </div>
      `;

      const undoBtn = document.createElement("button");
      undoBtn.type = "button";
      undoBtn.className = "mini-act-btn";
      undoBtn.textContent = "撤销";
      undoBtn.title = "撤销此次选择，精准恢复为未合并冲突状态以重新选择版本";
      undoBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        handleUndoResolved(rec.path, undoBtn);
      });

      row.appendChild(icon);
      row.appendChild(info);
      row.appendChild(undoBtn);
      row.addEventListener("contextmenu", (e) => {
        e.preventDefault();
        e.stopPropagation();
        openConflictContextMenu(e, { kind: "resolved", paths: [rec.path], record: rec });
      });
      resListEl.appendChild(row);
    }
  }

  function openConflictContextMenu(event, target) {
    closeAllPopovers();
    const menu = $("conflict-context-menu");
    if (!menu) return;
    menu.innerHTML = "";

    const addHeader = (text) => {
      const h = document.createElement("div");
      h.className = "context-menu-header";
      h.textContent = text;
      h.title = text;
      menu.appendChild(h);
    };
    const addDivider = () => {
      const d = document.createElement("div");
      d.className = "menu-divider";
      menu.appendChild(d);
    };
    const addItem = (label, onClick, danger = false) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "menu-item" + (danger ? " text-danger" : "");
      btn.setAttribute("role", "menuitem");
      btn.textContent = label;
      btn.addEventListener("click", () => {
        closeContextMenu();
        onClick();
      });
      menu.appendChild(btn);
    };

    if (target.kind === "resolved") {
      const rec = target.record;
      addHeader(`${rec.path}（${rec.strategy_label}）`);
      addItem("撤销解决，恢复为冲突态重新选择", () => handleUndoResolved(rec.path));
      if (state.resolvedConflicts.length > 1) {
        addDivider();
        addItem(`撤销全部 ${state.resolvedConflicts.length} 个已解决文件`, () => handleUndoAllResolved(), true);
      }
    } else {
      const paths = target.paths || [];
      const isBatch = paths.length > 1;
      const primary = target.primary;
      const pathSet = new Set(paths);
      const targets = state.conflicts.filter((f) => pathSet.has(f.path));
      const unityReady = isUnityReady();
      const textTargets = targets.filter((f) => !isSpecialConflict(f));
      const unityTargets = unityReady ? targets.filter((f) => f.is_unity_asset && !isSpecialConflict(f)) : [];
      const hasDeleteMod = targets.some((f) => f.is_delete_mod);

      addHeader(isBatch ? `对已勾选的 ${paths.length} 个文件执行：` : (primary ? primary.path : paths[0]));

      if (isBatch) {
        addItem(`全部保留本地版本 (Ours) (${paths.length})`, () => handleBatchSideStrategy("ours", paths));
        addItem(`全部保留传入版本 (Theirs) (${paths.length})`, () => handleBatchSideStrategy("theirs", paths));
        if (hasDeleteMod) {
          addItem(`全部删除选中文件 (${paths.length})`, () => handleBatchSideStrategy("delete", paths), true);
        }
        if (textTargets.length > 0 || unityTargets.length > 0) {
          addDivider();
          if (unityTargets.length > 0) {
            addItem(`Unity 智能合并选中资产 (${unityTargets.length})`, () => handleBatchUnityResolve(unityTargets.map((f) => f.path)));
          }
          if (textTargets.length > 0) {
            addItem(`AI 批量生成合并方案 (${textTargets.length})`, () => handleBatchAIResolve(textTargets.map((f) => f.path)));
          }
        }
      } else if (primary) {
        addItem(`采用本地版本 (Ours)${primary.is_delete_mod && !primary.has_ours ? "（删除文件）" : ""}`, () => handleSideStrategy("ours", primary.path));
        addItem(`采用传入版本 (Theirs)${primary.is_delete_mod && !primary.has_theirs ? "（删除文件）" : ""}`, () => handleSideStrategy("theirs", primary.path));
        if (primary.is_delete_mod || primary.is_binary) {
          addItem("删除此冲突文件", () => handleSideStrategy("delete", primary.path), true);
        }
        if (!isSpecialConflict(primary)) {
          addDivider();
          if (primary.is_unity_asset && unityReady) {
            addItem("使用 UnityYAMLMerge 语义合并", () => {
              state.activeConflictPath = primary.path;
              handleUnityResolveOne(primary.path);
            });
          }
          addItem("使用 AI 生成合并方案", () => {
            state.activeConflictPath = primary.path;
            renderConflictWorkspace();
            handleResolveOne("", primary.path);
          });
          addItem("在右侧对比并手动编辑", () => {
            state.activeConflictPath = primary.path;
            renderConflictWorkspace();
          });
        }
        addDivider();
        addItem("恢复原始冲突内容", () => {
          state.activeConflictPath = primary.path;
          handleRestoreConflict(primary.path);
        });
      }
    }

    menu.classList.remove("hidden");
    const rect = menu.getBoundingClientRect();
    let x = event.clientX;
    let y = event.clientY;
    if (x + rect.width > window.innerWidth - 8) x = Math.max(8, window.innerWidth - rect.width - 8);
    if (y + rect.height > window.innerHeight - 8) y = Math.max(8, window.innerHeight - rect.height - 8);
    menu.style.left = `${x}px`;
    menu.style.top = `${y}px`;
  }

  function getActiveConflictFile() {
    return state.conflicts.find((f) => f.path === state.activeConflictPath) || null;
  }

  function renderActiveConflictFile() {
    const f = getActiveConflictFile();
    if (!f) return;

    $("active-conflict-path").textContent = f.path;
    const unityTag = $("active-unity-tag");
    if (f.is_unity_asset) {
      unityTag.textContent = f.unity_asset_label || "Unity 资产";
      unityTag.classList.remove("hidden");
    } else {
      unityTag.classList.add("hidden");
    }
    const hunkCount = (f.hunks || []).length;
    $("active-conflict-meta").textContent = f.is_binary
      ? "二进制冲突"
      : (f.is_delete_mod ? `删除/修改 (${f.status_code})` : `${hunkCount} 处冲突 · ${f.eol === "\r\n" ? "CRLF" : "LF"}`);

    // 顶栏一级快捷「保留本地 / 保留传入」按钮文案适配 DU/UD
    const barOursLabel = $("btn-bar-ours").querySelector(".btn-label");
    if (barOursLabel) barOursLabel.textContent = (f.is_delete_mod && !f.has_ours) ? "保留本地(删)" : "保留本地";
    const barTheirsLabel = $("btn-bar-theirs").querySelector(".btn-label");
    if (barTheirsLabel) barTheirsLabel.textContent = (f.is_delete_mod && !f.has_theirs) ? "保留传入(删)" : "保留传入";

    const isSpecial = isSpecialConflict(f);
    const useUnityPrimary = !isSpecial && f.is_unity_asset && isUnityReady();
    $("special-conflict-card").classList.toggle("hidden", !isSpecial);
    $("text-conflict-area").classList.toggle("hidden", isSpecial);
    $("btn-unity-resolve-one").classList.toggle("hidden", !useUnityPrimary);
    $("btn-unity-resolve-one").disabled = !useUnityPrimary;

    const aiBtn = $("btn-ai-resolve-one");
    aiBtn.disabled = isSpecial;
    aiBtn.className = useUnityPrimary ? "btn btn-secondary btn-sm" : "btn btn-accent-soft btn-sm";
    const aiLabel = aiBtn.querySelector(".btn-label");
    if (aiLabel) {
      const nextText = useUnityPrimary ? "AI 辅助" : "AI 解决";
      aiLabel.textContent = nextText;
      aiLabel.dataset.origText = nextText;
    }
    $("btn-apply-conflict").disabled = isSpecial;

    if (isSpecial) {
      $("special-conflict-title").textContent = f.is_binary
        ? `二进制文件冲突：${f.path}`
        : `删除/修改冲突 (${f.status_code})：${f.path}`;
      $("special-conflict-desc").textContent = f.is_binary
        ? (f.is_unity_asset
          ? "该 Unity 资产当前为二进制序列化格式，无法使用 UnityYAMLMerge 或文本合并，请选择保留本地或传入版本。"
          : "二进制文件无法进行文本合并，请选择保留本地或传入版本。")
        : "一侧修改了文件而另一侧删除了文件，请确认保留哪一侧或直接删除。";
      $("btn-special-ours").textContent = (f.is_delete_mod && !f.has_ours) ? "保留本地 (删除文件)" : "保留本地 (Ours)";
      $("btn-special-theirs").textContent = (f.is_delete_mod && !f.has_theirs) ? "保留传入 (删除文件)" : "保留传入 (Theirs)";
      return;
    }

    renderRawConflictView($("conflict-raw-view"), f.raw_content || "");
    $("threeway-ours").textContent = f.ours_text || "(无本地版本)";
    $("threeway-base").textContent = f.base_text || "(无共同祖先版本)";
    $("threeway-theirs").textContent = f.theirs_text || "(无传入版本)";

    const draft = state.conflictDrafts[f.path];
    const unityExplainBox = $("unity-explain-box");
    if (draft && (draft.unityNote || draft.semanticExplain)) {
      unityExplainBox.classList.remove("hidden");
      $("unity-explain-summary").textContent = draft.unityNote || "UnityYAMLMerge 已分析冲突，请查看对象级差异说明";
      const semEl = $("unity-semantic-text");
      if (draft.semanticExplain) {
        semEl.textContent = draft.semanticExplain;
        semEl.classList.remove("hidden");
        $("unity-explain-detail").classList.remove("hidden");
        $("btn-unity-explain-toggle").setAttribute("aria-expanded", "true");
      } else {
        semEl.classList.add("hidden");
        $("unity-explain-detail").classList.add("hidden");
        $("btn-unity-explain-toggle").setAttribute("aria-expanded", "false");
      }
    } else {
      unityExplainBox.classList.add("hidden");
    }

    if (draft && draft.explanation) {
      $("conflict-resolved-editor").value = draft.content;
      $("ai-explain-box").classList.remove("hidden");
      const oneLineSummary = draft.explanation.replace(/\s+/g, " ").trim();
      $("ai-explain-summary").textContent = oneLineSummary;
      $("ai-explain-text").textContent = draft.explanation;
      $("ai-resolve-stats").textContent = draft.stats || "";
      const warnEl = $("ai-warning-text");
      if (draft.warning) {
        warnEl.textContent = draft.warning;
        warnEl.classList.remove("hidden");
        $("ai-explain-detail").classList.remove("hidden");
        $("btn-explain-toggle").setAttribute("aria-expanded", "true");
      } else {
        warnEl.classList.add("hidden");
      }
      renderDiffLines($("conflict-diff-view"), draft.diff || []);
    } else if (draft && draft.content != null) {
      $("conflict-resolved-editor").value = draft.content;
      $("ai-explain-box").classList.add("hidden");
      renderDiffLines($("conflict-diff-view"), draft.diff || []);
    } else {
      $("conflict-resolved-editor").value = f.raw_content || "";
      $("ai-explain-box").classList.add("hidden");
      $("conflict-diff-view").innerHTML = `<div class="diff-viewer empty-state">尚未生成合并方案，点击「AI 解决」即可查看差异</div>`;
    }
    updateMarkerCheck();
  }

  function renderRawConflictView(container, rawText) {
    const lines = rawText.split("\n");
    let zone = "normal";
    container.innerHTML = lines.map((line, idx) => {
      let cls = "";
      if (/^<{7,}/.test(line)) { cls = "raw-marker"; zone = "ours"; }
      else if (/^\|{7,}/.test(line)) { cls = "raw-marker"; zone = "base"; }
      else if (/^={7,}$/.test(line)) { cls = "raw-marker"; zone = "theirs"; }
      else if (/^>{7,}/.test(line)) { cls = "raw-marker"; zone = "normal"; }
      else if (zone === "ours") cls = "raw-ours";
      else if (zone === "base") cls = "raw-base";
      else if (zone === "theirs") cls = "raw-theirs";
      return `<div class="raw-line ${cls}"><span class="diff-ln">${idx + 1}</span><span>${escapeHtml(line)}</span></div>`;
    }).join("");
  }

  function renderDiffLines(container, diffLines) {
    if (!diffLines || !diffLines.length) {
      container.innerHTML = `<div class="diff-viewer empty-state">当前结果与原文件无差异</div>`;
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
    $("marker-check-pill").classList.toggle("hidden", !hasConflictMarkersLocal(val));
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
        unity_explain: draft.semanticExplain || "",
      },
    });
    const modeTag = res.mode === "per-hunk" ? "逐块模式" : "整文件模式";
    const tokTag = res.total_tokens > 0 ? ` · ${res.total_tokens} tok` : "";
    state.conflictDrafts[fileObj.path] = {
      content: res.resolved_content,
      explanation: res.explanation,
      warning: res.warning || "",
      stats: `${modeTag}${tokTag}`,
      diff: res.diff || [],
      unityNote: draft.unityNote || "",
      semanticExplain: draft.semanticExplain || "",
      hasConflicts: false,
      source: "ai",
    };
    return true;
  }

  async function handleUnityResolveOne(targetPath = "", triggerBtn = null) {
    const f = targetPath ? state.conflicts.find((x) => x.path === targetPath) : getActiveConflictFile();
    if (!f) return;
    const btn = triggerBtn || $("btn-unity-resolve-one");
    setBusy(btn, true, "合并中...");
    try {
      const res = await api("/api/unity/resolve", {
        method: "POST",
        body: { path: f.path, auto_apply: true },
      });
      if (res.auto_applied) {
        delete state.conflictDrafts[f.path];
        state.selectedConflictPaths.delete(f.path);
        toast(`UnityYAMLMerge 已合并并暂存：${f.path}（可在左侧撤销）`, "success", 4200);
        if (res.summary) applySummary(res.summary);
        await loadConflicts();
        return;
      }
      state.activeConflictPath = f.path;
      state.conflictDrafts[f.path] = {
        content: res.resolved_content != null ? res.resolved_content : (f.raw_content || ""),
        explanation: "",
        unityNote: res.explanation || "存在无法自动合并的同属性语义冲突",
        semanticExplain: res.semantic_explain || "",
        warning: res.warning || "",
        stats: "UnityYAMLMerge · 需确认",
        diff: res.diff || [],
        hasConflicts: !!res.has_conflicts,
        source: "unity",
      };
      renderConflictWorkspace();
      toast("UnityYAMLMerge 检测到同属性真冲突，可查看对象级说明后使用「AI 辅助」或选择 Ours / Theirs", "warn", 5200);
    } catch (err) {
      toast("Unity 智能合并失败: " + err.message, "error", 5500);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleUnityResolveAll() {
    const btn = $("btn-unity-resolve-all");
    setBusy(btn, true, "智能合并中...");
    try {
      const res = await api("/api/unity/resolve-all", {
        method: "POST",
        body: { auto_apply: true },
      });
      for (const it of (res.items || [])) {
        if (it.auto_applied) {
          delete state.conflictDrafts[it.path];
          state.selectedConflictPaths.delete(it.path);
        } else if (it.has_conflicts) {
          state.conflictDrafts[it.path] = {
            content: it.resolved_content || "",
            explanation: "",
            unityNote: it.explanation || "存在无法自动合并的同属性语义冲突",
            semanticExplain: it.semantic_explain || "",
            warning: it.warning || "",
            stats: "UnityYAMLMerge · 需确认",
            diff: it.diff || [],
            hasConflicts: true,
            source: "unity",
          };
        }
      }
      if (res.summary) applySummary(res.summary);
      await loadConflicts();
      const parts = [];
      if (res.applied_count > 0) parts.push(`已合并并暂存 ${res.applied_count} 个`);
      if (res.conflict_count > 0) parts.push(`${res.conflict_count} 个存在同属性真冲突待确认`);
      if (res.error_count > 0) parts.push(`${res.error_count} 个失败`);
      toast(`UnityYAMLMerge 完成：${parts.join("，") || "无待处理 Unity 资产"}`, res.conflict_count > 0 || res.error_count > 0 ? "warn" : "success", 5000);
    } catch (err) {
      toast("Unity 批量合并失败: " + err.message, "error", 5500);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleBatchUnityResolve(paths) {
    const pathSet = new Set(paths || Array.from(state.selectedConflictPaths));
    const targets = state.conflicts.filter((f) => pathSet.has(f.path) && f.is_unity_asset && !isSpecialConflict(f));
    if (!targets.length) {
      toast("所选文件中没有可 Unity 智能合并的资产", "warn");
      return;
    }
    const btn = $("btn-batch-unity");
    setBusy(btn, true, `合并 0/${targets.length}`);
    let applied = 0;
    let conflicted = 0;
    let failed = 0;
    let lastSummary = null;
    try {
      for (let i = 0; i < targets.length; i++) {
        btn.textContent = `合并 ${i + 1}/${targets.length}`;
        const f = targets[i];
        try {
          const res = await api("/api/unity/resolve", {
            method: "POST",
            body: { path: f.path, auto_apply: true },
          });
          if (res.summary) lastSummary = res.summary;
          if (res.auto_applied) {
            applied++;
            delete state.conflictDrafts[f.path];
            state.selectedConflictPaths.delete(f.path);
          } else if (res.has_conflicts) {
            conflicted++;
            state.conflictDrafts[f.path] = {
              content: res.resolved_content != null ? res.resolved_content : (f.raw_content || ""),
              explanation: "",
              unityNote: res.explanation || "存在无法自动合并的同属性语义冲突",
              semanticExplain: res.semantic_explain || "",
              warning: res.warning || "",
              stats: "UnityYAMLMerge · 需确认",
              diff: res.diff || [],
              hasConflicts: true,
              source: "unity",
            };
          }
        } catch (err) {
          failed++;
          toast(`${f.path} 失败: ${err.message}`, "error");
        }
      }
      if (lastSummary) applySummary(lastSummary);
      await loadConflicts();
      const parts = [];
      if (applied > 0) parts.push(`已合并并暂存 ${applied} 个`);
      if (conflicted > 0) parts.push(`${conflicted} 个存在真冲突待确认`);
      if (failed > 0) parts.push(`${failed} 个失败`);
      toast(`Unity 批量合并：${parts.join("，")}`, conflicted > 0 || failed > 0 ? "warn" : "success", 4800);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleResolveOne(feedback = "", targetPath = "", triggerBtn = null) {
    const f = targetPath ? state.conflicts.find((x) => x.path === targetPath) : getActiveConflictFile();
    if (!f) return;
    const btn = triggerBtn || (feedback ? $("btn-conflict-rewrite") : $("btn-ai-resolve-one"));
    setBusy(btn, true, feedback ? "合并中..." : "分析中...");
    try {
      await resolveConflictWithAI(f, feedback);
      if (feedback) $("conflict-feedback-input").value = "";
      state.activeConflictPath = f.path;
      renderConflictWorkspace();
      toast(`已生成 ${f.path} 合并方案，核对后点击「应用」`, "success");
    } catch (err) {
      toast("AI 解决冲突失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleBatchAIResolve(paths) {
    const pathSet = new Set(paths || Array.from(state.selectedConflictPaths));
    const targets = state.conflicts.filter((f) => pathSet.has(f.path) && !isSpecialConflict(f));
    if (!targets.length) {
      toast("所选文件中没有支持 AI 合并的文本文件（二进制或删除冲突请直接选本地/传入）", "warn", 4200);
      return;
    }
    const btn = $("btn-batch-ai");
    setBusy(btn, true, `AI 0/${targets.length}`);
    let ok = 0;
    try {
      for (let i = 0; i < targets.length; i++) {
        btn.textContent = `AI ${i + 1}/${targets.length}`;
        try {
          await resolveConflictWithAI(targets[i], "");
          ok++;
        } catch (err) {
          toast(`${targets[i].path} 失败: ${err.message}`, "error");
        }
      }
      if (targets.length > 0) {
        state.activeConflictPath = targets[0].path;
      }
      renderConflictWorkspace();
      toast(`已为 ${ok}/${targets.length} 个选中文件生成 AI 方案，请核对后点击「应用」`, ok === targets.length ? "success" : "warn", 4600);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleResolveAll() {
    const targets = state.conflicts.filter((f) => !isSpecialConflict(f));
    if (!targets.length) {
      toast("没有可智能合并的文本冲突文件", "warn");
      return;
    }

    const unityReady = isUnityReady();
    const unityTargets = unityReady ? targets.filter((f) => f.is_unity_asset) : [];
    const aiTargets = unityReady ? targets.filter((f) => !f.is_unity_asset) : targets;

    const btn = $("btn-ai-resolve-all");
    const labelEl = btn.querySelector(".btn-label");
    setBusy(btn, true, "处理中...");
    let unityApplied = 0;
    let unityRemained = 0;
    let aiOk = 0;

    try {
      if (unityTargets.length > 0) {
        if (labelEl) labelEl.textContent = `Unity 合并 (${unityTargets.length})`;
        const ures = await api("/api/unity/resolve-all", {
          method: "POST",
          body: { auto_apply: true },
        });
        unityApplied = ures.applied_count || 0;
        unityRemained = ures.conflict_count || 0;
        for (const it of (ures.items || [])) {
          if (it.auto_applied) {
            delete state.conflictDrafts[it.path];
            state.selectedConflictPaths.delete(it.path);
          } else if (it.has_conflicts) {
            state.conflictDrafts[it.path] = {
              content: it.resolved_content || "",
              explanation: "",
              unityNote: it.explanation || "存在无法自动合并的同属性语义冲突",
              semanticExplain: it.semantic_explain || "",
              warning: it.warning || "",
              stats: "UnityYAMLMerge · 需确认",
              diff: it.diff || [],
              hasConflicts: true,
              source: "unity",
            };
          }
        }
        if (ures.summary) applySummary(ures.summary);
      }

      for (let i = 0; i < aiTargets.length; i++) {
        if (labelEl) labelEl.textContent = `AI 处理 ${i + 1}/${aiTargets.length}`;
        try {
          await resolveConflictWithAI(aiTargets[i], "");
          aiOk++;
        } catch (err) {
          toast(`${aiTargets[i].path} 失败: ${err.message}`, "error");
        }
      }

      await loadConflicts();
      const summaryParts = [];
      if (unityTargets.length > 0) {
        summaryParts.push(`Unity 合并暂存 ${unityApplied}/${unityTargets.length}`);
        if (unityRemained > 0) summaryParts.push(`${unityRemained} 个 Unity 真冲突待确认`);
      }
      if (aiTargets.length > 0) {
        summaryParts.push(`AI 生成 ${aiOk}/${aiTargets.length} 个代码方案`);
      }
      toast(summaryParts.join("；") || "处理完成", unityRemained > 0 ? "warn" : "success", 4800);
    } catch (err) {
      toast("批量解决失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleApplyConflict() {
    const f = getActiveConflictFile();
    if (!f) return;
    const content = $("conflict-resolved-editor").value;
    if (hasConflictMarkersLocal(content)) {
      toast("代码中仍存在未清理的 Git 冲突标记，请先处理后再应用", "error", 5000);
      return;
    }
    const draft = state.conflictDrafts[f.path];
    const source = (draft && draft.source) ? draft.source : "manual";
    const btn = $("btn-apply-conflict");
    setBusy(btn, true, "应用中...");
    try {
      const res = await api("/api/conflicts/apply", {
        method: "POST",
        body: {
          path: f.path,
          content,
          eol: f.eol || "\n",
          trailing_nl: f.trailing_nl !== false,
          stage: true,
          source,
        },
      });
      delete state.conflictDrafts[f.path];
      state.selectedConflictPaths.delete(f.path);
      toast(`已应用并标记解决: ${f.path}（可在左侧撤销）`, "success");
      applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast("应用失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  function sideActionLabel(side) {
    if (side === "ours") return "保留本地 (Ours)";
    if (side === "theirs") return "保留传入 (Theirs)";
    if (side === "delete") return "删除文件";
    return side;
  }

  async function handleSideStrategy(side, targetPath = "") {
    closeAllPopovers();
    const f = targetPath ? state.conflicts.find((x) => x.path === targetPath) : getActiveConflictFile();
    if (!f) return;
    try {
      const res = await api("/api/conflicts/side", {
        method: "POST",
        body: { path: f.path, side },
      });
      delete state.conflictDrafts[f.path];
      state.selectedConflictPaths.delete(f.path);
      toast(`已${sideActionLabel(side)}: ${f.path}（可在左侧撤销）`, "success");
      applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast("应用策略失败: " + err.message, "error", 5000);
    }
  }

  async function handleBatchSideStrategy(side, paths = null) {
    closeAllPopovers();
    const list = paths && paths.length ? paths : Array.from(state.selectedConflictPaths);
    if (!list.length) {
      toast("请先勾选至少一个冲突文件", "warn");
      return;
    }
    const btnMap = { ours: $("btn-batch-ours"), theirs: $("btn-batch-theirs"), delete: $("btn-batch-delete") };
    const btn = btnMap[side];
    setBusy(btn, true, "处理中...");
    try {
      const res = await api("/api/conflicts/batch-side", {
        method: "POST",
        body: { paths: list, side },
      });
      for (const r of (res.results || [])) {
        if (r.ok) {
          delete state.conflictDrafts[r.path];
          state.selectedConflictPaths.delete(r.path);
        }
      }
      if (res.summary) applySummary(res.summary);
      await loadConflicts();
      if (res.failed > 0) {
        toast(`批量${sideActionLabel(side)}：成功 ${res.succeeded} 个，失败 ${res.failed} 个`, "warn", 4800);
      } else {
        toast(`已对 ${res.succeeded} 个文件执行「${sideActionLabel(side)}」（可随时撤销）`, "success", 4200);
      }
    } catch (err) {
      toast("批量操作失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleRestoreConflict(targetPath = "") {
    closeAllPopovers();
    const f = targetPath ? state.conflicts.find((x) => x.path === targetPath) : getActiveConflictFile();
    if (!f) return;
    try {
      const res = await api("/api/conflicts/restore", {
        method: "POST",
        body: { path: f.path },
      });
      delete state.conflictDrafts[f.path];
      if ($("conflict-resolved-editor")) {
        $("conflict-resolved-editor").value = res.raw_content || "";
      }
      toast(`已恢复原始冲突: ${f.path}`, "info");
      if (res.summary) applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast(err.message, "error");
    }
  }

  async function handleUndoResolved(path, triggerBtn = null) {
    closeAllPopovers();
    if (!path) return;
    if (triggerBtn) setBusy(triggerBtn, true, "撤销中...");
    try {
      const res = await api("/api/conflicts/restore", {
        method: "POST",
        body: { path },
      });
      delete state.conflictDrafts[path];
      state.activeConflictPath = path;
      toast(`已撤销解决，恢复为冲突态: ${path}`, "info");
      if (res.summary) applySummary(res.summary);
      await loadConflicts();
    } catch (err) {
      toast("撤销失败: " + err.message, "error", 5000);
    } finally {
      if (triggerBtn) setBusy(triggerBtn, false);
    }
  }

  async function handleUndoAllResolved() {
    closeAllPopovers();
    if (!state.resolvedConflicts.length) return;
    const btn = $("btn-undo-all-resolved");
    setBusy(btn, true, "撤销中...");
    try {
      const res = await api("/api/conflicts/batch-restore", {
        method: "POST",
        body: { paths: [] },
      });
      for (const r of (res.results || [])) {
        if (r.ok) delete state.conflictDrafts[r.path];
      }
      if (res.summary) applySummary(res.summary);
      await loadConflicts();
      toast(`已撤销 ${res.restored} 个文件并恢复为冲突态`, res.failed > 0 ? "warn" : "info", 4000);
    } catch (err) {
      toast("批量撤销失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleFinishOperation() {
    const btn = $("btn-finish-operation");
    const msg = $("resolve-merge-msg").value.trim();
    setBusy(btn, true, "执行中...");
    try {
      const res = await api("/api/conflicts/continue", {
        method: "POST",
        body: { commit_message: msg },
      });
      applySummary(res.summary);
      if (res.has_more_conflicts) {
        toast("下一个提交存在新冲突，请继续解决", "warn", 4500);
        await loadConflicts();
      } else if (res.ok) {
        $("resolve-merge-msg").value = "";
        toast("冲突合并已完成", "success", 3800);
        await loadConflicts();
      } else {
        toast("操作失败: " + (res.error || res.output), "error", 5000);
      }
    } catch (err) {
      toast("操作失败: " + err.message, "error");
    } finally {
      setBusy(btn, false);
    }
  }

  async function handleAbortOperation() {
    const ok = await openConfirmModal({
      title: "中止当前操作",
      desc: "确定中止当前的合并/变基操作并恢复到操作前状态？未保存的合并修改将丢失。",
      confirmText: "确认中止",
      danger: true,
    });
    if (!ok) return;
    try {
      const res = await api("/api/conflicts/abort", { method: "POST" });
      state.conflictDrafts = {};
      applySummary(res.summary);
      await loadConflicts();
      toast("已中止当前操作", "info");
    } catch (err) {
      toast("中止失败: " + err.message, "error");
    }
  }

  // ---------------- 视图 4：设置 ----------------
  async function loadSettings() {
    try {
      const [cfgData, menuData] = await Promise.all([
        api("/api/config"),
        api("/api/menu/status"),
      ]);
      const eff = cfgData.effective || {};
      const user = cfgData.user_config || eff;
      $("model-indicator").textContent = eff.model || "未配置模型";
      $("config-path-hint").textContent = cfgData.user_config_path || "";
      $("cfg-base-url").value = user.base_url || eff.base_url || "";
      $("cfg-api-key").value = "";
      const maskText = cfgData.effective_key_mask || "未设置";
      $("cfg-key-mask").textContent = `(${maskText})`;
      $("cfg-key-mask").title = maskText;
      $("cfg-model").value = user.model || eff.model || "";
      $("cfg-lang").value = user.language || eff.language || "zh";
      $("cfg-max-diff").value = user.max_diff_chars || 12000;
      $("cfg-timeout").value = user.timeout_sec || 60;
      $("cfg-temp").value = user.temperature != null ? user.temperature : 0.3;
      $("cfg-oneline").checked = !!user.one_line;
      $("cfg-extra-prompt").value = user.extra_prompt || "";

      state.defaultCommitLang = eff.language || "zh";
      state.defaultCommitOneLine = !!eff.one_line;
      if (!state.configLoaded) {
        $("commit-lang").value = state.defaultCommitLang;
        $("commit-oneline").checked = state.defaultCommitOneLine;
        state.configLoaded = true;
      }
      updateCommitOptionsDot();
      renderMenuStatus(menuData);
    } catch (err) {
      toast("加载配置失败: " + err.message, "error");
    }
  }

  function renderMenuStatus(st) {
    const pill = $("menu-status-pill");
    if (!st.supported) {
      pill.textContent = "不支持";
      pill.className = "micro-tag";
      $("btn-menu-install").disabled = true;
      $("btn-menu-uninstall").disabled = true;
    } else if (st.installed) {
      pill.textContent = "已安装";
      pill.className = "micro-tag tag-success";
    } else {
      pill.textContent = "未安装";
      pill.className = "micro-tag tag-warn";
    }
    $("menu-detail-box").textContent = st.installed
      ? `入口名称: ${st.menu_label}\n启动路径: ${st.command_path}\n图标路径: ${st.icon_path || "(默认)"}`
      : "尚未注册资源管理器右键菜单。";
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
      toast("配置已保存", "success");
      await loadSettings();
    } catch (err) {
      toast("保存失败: " + err.message, "error", 5000);
    } finally {
      setBusy(btn, false);
    }
  }

  async function testConfig() {
    const btn = $("btn-test-config");
    const box = $("config-test-result");
    const rawKey = $("cfg-api-key").value.trim();
    box.classList.add("hidden");
    setBusy(btn, true, "测试中...");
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
      box.textContent = `连接成功 · ${res.elapsed_ms}ms · ${res.model} · ${res.reply}`;
      box.classList.remove("hidden");
    } catch (err) {
      box.className = "test-result err";
      box.textContent = "连接失败: " + err.message;
      box.classList.remove("hidden");
    } finally {
      setBusy(btn, false);
    }
  }

  // ---------------- 事件绑定 ----------------
  function bindEvents() {
    // 全局点击外部关闭 Popover / 右键菜单，Esc 关闭 Modal 或 Popover
    document.addEventListener("click", (e) => {
      if (!e.target.closest(".context-menu")) {
        closeContextMenu();
      }
      if (!e.target.closest(".popover-anchor")) {
        closeAllPopovers();
      }
    });
    window.addEventListener("resize", closeContextMenu);
    window.addEventListener("scroll", closeContextMenu, true);
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        if (!$("unity-modal-backdrop").classList.contains("hidden")) {
          closeUnityModal();
        } else if (!$("app-modal-backdrop").classList.contains("hidden")) {
          closeModal(false);
        } else {
          closeAllPopovers();
        }
      }
    });

    // Unity 徽标、配置弹窗与复制按钮事件
    $("unity-badge-btn").addEventListener("click", openUnityModal);
    $("unity-modal-close-btn").addEventListener("click", closeUnityModal);
    $("unity-modal-done-btn").addEventListener("click", closeUnityModal);
    $("unity-modal-backdrop").addEventListener("click", (e) => {
      if (e.target === $("unity-modal-backdrop")) closeUnityModal();
    });
    $("btn-unity-modal-refresh").addEventListener("click", async () => {
      const btn = $("btn-unity-modal-refresh");
      btn.classList.add("is-spinning");
      try {
        await loadUnityStatus(true);
        toast("已刷新 Unity 探测状态", "info", 2200);
      } finally {
        btn.classList.remove("is-spinning");
      }
    });
    $("btn-unity-oneclick-setup").addEventListener("click", handleUnityOneClickSetup);
    $("btn-unity-banner-setup").addEventListener("click", openUnityModal);
    $("btn-unity-resolve-all").addEventListener("click", handleUnityResolveAll);
    $("btn-unity-resolve-one").addEventListener("click", () => handleUnityResolveOne());
    $("btn-settings-unity-open").addEventListener("click", openUnityModal);
    $("btn-settings-unity-refresh").addEventListener("click", async () => {
      await loadUnityStatus(true);
      toast("已重新探测 Unity 工程状态", "info", 2200);
    });
    $("btn-unity-explain-toggle").addEventListener("click", () => {
      const detail = $("unity-explain-detail");
      const open = detail.classList.contains("hidden");
      detail.classList.toggle("hidden", !open);
      $("btn-unity-explain-toggle").setAttribute("aria-expanded", open ? "true" : "false");
    });
    document.querySelectorAll(".unity-copy-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        const targetId = btn.dataset.copyTarget;
        const el = targetId ? $(targetId) : null;
        const text = el ? el.textContent : "";
        if (!text) return;
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text)
            .then(() => toast("已复制到剪贴板", "success", 2000))
            .catch(() => toast("复制失败，请手动选中复制", "warn"));
        }
      });
    });

    // 自定义 Modal 事件
    $("modal-close-btn").addEventListener("click", () => closeModal(false));
    $("modal-cancel-btn").addEventListener("click", () => closeModal(false));
    $("modal-confirm-btn").addEventListener("click", () => closeModal(true));
    $("app-modal-backdrop").addEventListener("click", (e) => {
      if (e.target === $("app-modal-backdrop")) closeModal(false);
    });
    $("modal-input").addEventListener("keydown", (e) => {
      if (e.key === "Enter") closeModal(true);
    });

    // 顶栏导航与快捷操作
    document.querySelectorAll(".nav-tab").forEach((btn) => {
      btn.addEventListener("click", () => switchView(btn.dataset.view));
    });
    $("conflict-alert-pill").addEventListener("click", () => switchView("resolve"));
    $("non-repo-refresh").addEventListener("click", () => refreshStatus());
    $("non-repo-settings").addEventListener("click", () => switchView("settings"));
    $("refresh-btn").addEventListener("click", () => refreshStatus());
    $("model-indicator").addEventListener("click", () => switchView("settings"));

    $("repo-copy-btn").addEventListener("click", () => {
      const p = state.summary && (state.summary.repo_root || state.summary.dir);
      if (!p) return;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(p).then(() => toast("已复制仓库路径", "info", 2000)).catch(() => {});
      }
    });

    $("theme-toggle-btn").addEventListener("click", () => {
      const current = document.documentElement.dataset.theme === "dark" ? "dark" : "light";
      applyTheme(current === "dark" ? "light" : "dark");
    });

    // 分支管理面板
    $("branch-trigger").addEventListener("click", (e) => {
      e.stopPropagation();
      togglePopover("branch-trigger", "branch-popover", () => {
        loadBranches();
        setTimeout(() => $("branch-search").focus(), 30);
      });
    });
    $("branch-search").addEventListener("input", (e) => {
      state.branchQuery = e.target.value;
      renderBranchList();
    });
    document.querySelectorAll(".branch-filter").forEach((btn) => {
      btn.addEventListener("click", () => {
        state.branchScope = btn.dataset.scope;
        document.querySelectorAll(".branch-filter").forEach((b) => b.classList.toggle("active", b === btn));
        renderBranchList();
      });
    });
    $("btn-branch-fetch").addEventListener("click", handleFetchBranches);
    $("btn-branch-new-toggle").addEventListener("click", () => {
      const box = $("branch-create-box");
      const opening = box.classList.contains("hidden");
      box.classList.toggle("hidden", !opening);
      if (opening) {
        renderBranchStartSelect();
        $("branch-new-name").focus();
      }
    });
    $("btn-branch-create-cancel").addEventListener("click", () => {
      $("branch-create-box").classList.add("hidden");
    });
    $("btn-branch-create-submit").addEventListener("click", handleCreateBranch);
    $("branch-new-name").addEventListener("keydown", (e) => {
      if (e.key === "Enter") handleCreateBranch();
    });

    // 视图 1：提交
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
    $("btn-diff-toggle-stage").addEventListener("click", async () => {
      const sel = state.selectedFile;
      if (!sel) return;
      try {
        const endpoint = sel.staged ? "/api/repo/unstage" : "/api/repo/stage";
        const nextSum = await api(endpoint, { method: "POST", body: { paths: [sel.path] } });
        state.selectedFile = { path: sel.path, staged: !sel.staged };
        applySummary(nextSum);
      } catch (e) { toast(e.message, "error"); }
    });

    $("btn-commit-options").addEventListener("click", (e) => {
      e.stopPropagation();
      togglePopover("btn-commit-options", "commit-options-popover");
    });
    for (const id of ["commit-lang", "commit-type", "commit-hint", "commit-oneline", "commit-noverify"]) {
      $(id).addEventListener("change", updateCommitOptionsDot);
      $(id).addEventListener("input", updateCommitOptionsDot);
    }

    $("btn-ai-commit").addEventListener("click", () => generateCommitMessage(""));
    $("btn-commit-refine-toggle").addEventListener("click", () => {
      const bar = $("commit-refine-bar");
      const open = bar.classList.contains("hidden");
      bar.classList.toggle("hidden", !open);
      if (open) $("commit-feedback").focus();
    });
    $("btn-commit-rewrite").addEventListener("click", () => {
      const fb = $("commit-feedback").value.trim();
      if (!fb) return toast("请输入微调要求", "warn");
      generateCommitMessage(fb);
    });
    $("commit-feedback").addEventListener("keydown", (e) => {
      if (e.key === "Enter") $("btn-commit-rewrite").click();
    });
    $("commit-message").addEventListener("input", updateCommitRefineVisibility);
    $("commit-message").addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
        e.preventDefault();
        executeCommit(false);
      }
    });
    $("btn-commit-only").addEventListener("click", () => executeCommit(false));
    $("btn-commit-push").addEventListener("click", () => executeCommit(true));

    // 视图 2：同步
    $("btn-sync-branches").addEventListener("click", (e) => {
      e.stopPropagation();
      togglePopover("branch-trigger", "branch-popover", () => {
        loadBranches();
        setTimeout(() => $("branch-search").focus(), 30);
      });
    });
    $("btn-sync-options-toggle").addEventListener("click", () => {
      const panel = $("sync-options-panel");
      const open = panel.classList.contains("hidden");
      panel.classList.toggle("hidden", !open);
      $("btn-sync-options-toggle").setAttribute("aria-expanded", open ? "true" : "false");
    });
    for (const id of ["pull-mode", "push-set-upstream", "push-force-lease", "push-tags"]) {
      $(id).addEventListener("change", renderSyncActiveFlags);
    }
    $("btn-run-pull").addEventListener("click", () => runGitPull());
    $("btn-run-push").addEventListener("click", () => runGitPush());
    $("btn-cancel-git").addEventListener("click", () => api("/api/git/cancel", { method: "POST" }).catch(() => {}));
    $("btn-clear-log").addEventListener("click", () => {
      $("git-log-output").textContent = "";
      $("log-latest-line").textContent = "已清空";
    });
    $("btn-toggle-log").addEventListener("click", () => {
      const isCollapsed = $("sync-log-drawer").classList.contains("collapsed");
      setLogDrawerOpen(isCollapsed);
    });
    $("btn-goto-resolve").addEventListener("click", () => switchView("resolve"));
    $("btn-pull-then-push").addEventListener("click", () => {
      runGitPull((res) => {
        if (res.has_conflicts) switchView("resolve");
        else if (res.success) runGitPush();
      });
    });

    // 视图 3：冲突解决
    $("conflict-select-all").addEventListener("change", (e) => {
      const visible = getFilteredUnresolvedConflicts();
      if (e.target.checked) {
        for (const f of visible) state.selectedConflictPaths.add(f.path);
      } else {
        for (const f of visible) state.selectedConflictPaths.delete(f.path);
      }
      renderConflictSidebar();
    });
    $("conflict-filter-input").addEventListener("input", (e) => {
      state.conflictFilter = e.target.value;
      renderConflictSidebar();
    });
    $("btn-batch-ours").addEventListener("click", () => handleBatchSideStrategy("ours"));
    $("btn-batch-theirs").addEventListener("click", () => handleBatchSideStrategy("theirs"));
    $("btn-batch-ai").addEventListener("click", () => handleBatchAIResolve());
    $("btn-batch-unity").addEventListener("click", () => handleBatchUnityResolve());
    $("btn-batch-delete").addEventListener("click", () => handleBatchSideStrategy("delete"));
    $("btn-undo-all-resolved").addEventListener("click", handleUndoAllResolved);

    $("btn-ai-resolve-all").addEventListener("click", handleResolveAll);
    $("btn-ai-resolve-one").addEventListener("click", () => handleResolveOne(""));
    $("btn-conflict-rewrite").addEventListener("click", () => {
      const fb = $("conflict-feedback-input").value.trim();
      if (!fb) return toast("请输入微调要求", "warn");
      handleResolveOne(fb);
    });
    $("conflict-feedback-input").addEventListener("keydown", (e) => {
      if (e.key === "Enter") $("btn-conflict-rewrite").click();
    });
    $("btn-apply-conflict").addEventListener("click", handleApplyConflict);
    $("btn-conflict-more").addEventListener("click", (e) => {
      e.stopPropagation();
      togglePopover("btn-conflict-more", "conflict-more-menu");
    });
    $("btn-bar-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-bar-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-threeway-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-threeway-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-side-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-side-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-side-delete").addEventListener("click", () => handleSideStrategy("delete"));
    $("btn-special-ours").addEventListener("click", () => handleSideStrategy("ours"));
    $("btn-special-theirs").addEventListener("click", () => handleSideStrategy("theirs"));
    $("btn-special-delete").addEventListener("click", () => handleSideStrategy("delete"));
    $("btn-restore-conflict").addEventListener("click", () => handleRestoreConflict());
    $("btn-finish-operation").addEventListener("click", handleFinishOperation);
    $("btn-conflict-continue").addEventListener("click", handleFinishOperation);
    $("btn-conflict-abort").addEventListener("click", handleAbortOperation);

    $("btn-explain-toggle").addEventListener("click", () => {
      const detail = $("ai-explain-detail");
      const open = detail.classList.contains("hidden");
      detail.classList.toggle("hidden", !open);
      $("btn-explain-toggle").setAttribute("aria-expanded", open ? "true" : "false");
    });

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

    // 视图 4：设置
    document.querySelectorAll(".preset-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        $("cfg-base-url").value = btn.dataset.url;
        $("cfg-model").value = btn.dataset.model;
      });
    });
    document.querySelectorAll(".theme-opt").forEach((btn) => {
      btn.addEventListener("click", () => applyTheme(btn.dataset.themePref));
    });
    $("btn-save-config").addEventListener("click", saveSettings);
    $("btn-test-config").addEventListener("click", testConfig);
    $("btn-menu-install").addEventListener("click", async () => {
      try {
        renderMenuStatus(await api("/api/menu/install", { method: "POST" }));
        toast("已安装 Windows 右键菜单", "success");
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

  // ---------------- 启动 ----------------
  $("version-indicator").textContent = `Gix ${boot.version || ""}`.trim();
  initTheme();
  bindEvents();
  startLifecycle();
  loadSettings();
  refreshStatus(true);
})();
