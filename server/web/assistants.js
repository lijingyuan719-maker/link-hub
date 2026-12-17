/**
 * Link Hub 原生「我的助理」模块（专属业务 AI 助理）：
 * - 侧边栏置顶展示每位业务助理（类似 Grok Bot / Muse），点开即进入该助理常驻主窗口
 * - 对话顶部展示专属助理上下文条，支持「记忆与设定」「沉淀记忆」「换新窗口」
 * - 实时同步 /hub/api/assistants 与 assistants.changed 事件，支持独立 persona.md / memory.md 编辑与历史窗口回溯
 */
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const sectionEl = $("assistants-section");
  const toggleBtn = $("assistants-toggle-btn");
  const countEl = $("assistants-count");
  const addBtn = $("assistants-add-btn");
  const listEl = $("assistants-list");
  const bannerEl = $("assistant-banner");
  const modal = $("assistant-modal");
  const modalTitle = $("assistant-modal-title");
  const modalBadge = $("assistant-modal-badge");
  const modalTabs = $("assistant-modal-tabs");
  const modalBody = $("assistant-modal-body");
  const modalClose = $("assistant-modal-close");
  const modalCancel = $("assistant-modal-cancel");
  const modalSave = $("assistant-modal-save");
  const modalDelete = $("assistant-modal-delete");
  if (!sectionEl || !listEl || !modal || !modalBody) return;

  const COLLAPSE_KEY = "link_assistants_collapsed";
  const EMOJI_PRESETS = ["⚡", "🖥️", "📨", "🛠️", "📊", "🧠", "🛡️", "🚀", "📝", "🔍", "🎯", "🤖"];
  const COLOR_PRESETS = ["#3b82f6", "#8b5cf6", "#10b981", "#f59e0b", "#ef4444", "#ec4899", "#06b6d4", "#64748b"];

  const GEAR_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></svg>`;

  const ui = {
    items: [],
    collapsed: localStorage.getItem(COLLAPSE_KEY) === "1",
    loading: false,
    openingId: "",
    modalOpen: false,
    modalMode: "edit", // create | edit
    modalTab: "memory", // memory | workspace | history | config
    saving: false,
    deleting: false,
    detail: null,
    draft: null,
    workspace: null,
    workspaceLoading: false,
    searchQuery: "",
    searchHits: null,
    searchLoading: false,
    reqSeq: 0,
  };

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }
  function esc(s) {
    return String(s == null ? "" : s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  async function apiJson(url, opts = {}) {
    const res = await fetch(url, {
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `请求失败 (HTTP ${res.status})`);
    return data;
  }

  function hexToSoftBg(hex, alpha = 0.14) {
    const clean = String(hex || "#3b82f6").replace("#", "");
    if (clean.length !== 6) return `rgba(59, 130, 246, ${alpha})`;
    const r = parseInt(clean.slice(0, 2), 16);
    const g = parseInt(clean.slice(2, 4), 16);
    const b = parseInt(clean.slice(4, 6), 16);
    if ([r, g, b].some(Number.isNaN)) return `rgba(59, 130, 246, ${alpha})`;
    return `rgba(${r}, ${g}, ${b}, ${alpha})`;
  }

  function formatRelTime(ms) {
    if (!ms) return "";
    const diff = Date.now() - ms;
    if (diff < 60 * 1000) return "刚刚";
    if (diff < 3600 * 1000) return `${Math.floor(diff / 60000)}分钟前`;
    if (diff < 24 * 3600 * 1000) return `${Math.floor(diff / 3600000)}小时前`;
    const d = new Date(ms);
    const pad = (n) => String(n).padStart(2, "0");
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  }

  function formatFullTs(ms) {
    if (!ms) return "尚未写入";
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return "";
    const pad = (n) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function sessionMapById() {
    const sessions = bridge()?.getSessions?.() || [];
    const map = new Map();
    for (const s of sessions) {
      if (s && s.id) map.set(s.id, s);
    }
    return map;
  }

  function findAssistantForSession(sess) {
    if (!sess) return null;
    if (sess.assistantId) {
      const exact = ui.items.find((a) => a.id === sess.assistantId);
      if (exact) return exact;
    }
    return ui.items.find((a) =>
      (a.sessionId && a.sessionId === sess.id) ||
      (Array.isArray(a.historyIds) && a.historyIds.includes(sess.id))
    ) || null;
  }

  function syncPrimarySessionsToTree() {
    const ids = new Set();
    const policies = new Map();
    for (const a of ui.items) {
      const policy = {
        assistantId: a.id,
        concurrencyMode: a.concurrencyMode || "parallel",
        maxConcurrency: a.maxConcurrency || 3,
      };
      if (a.sessionId && a.sessionExists) {
        ids.add(a.sessionId);
        policies.set(a.sessionId, policy);
      }
      if (Array.isArray(a.historyIds)) {
        for (const hid of a.historyIds) {
          if (hid) policies.set(hid, policy);
        }
      }
    }
    bridge()?.setAssistantSessions?.(ids);
    bridge()?.setAssistantPolicies?.(policies);
  }

  function applyCollapseUI() {
    sectionEl.classList.toggle("is-collapsed", ui.collapsed);
    if (toggleBtn) toggleBtn.setAttribute("aria-expanded", String(!ui.collapsed));
  }

  function renderSidebar() {
    applyCollapseUI();
    const sMap = sessionMapById();
    const unreadSet = bridge()?.getUnreadDoneSessions?.() || new Set();
    const curSess = bridge()?.getCurrentSession?.();
    const activeAst = findAssistantForSession(curSess);

    let busyTotal = 0;
    const rows = ui.items.map((a) => {
      const liveSess = a.sessionId ? sMap.get(a.sessionId) : null;
      const isBusy = liveSess ? Boolean(liveSess.busy) : Boolean(a.busy);
      const bgCnt = liveSess && Array.isArray(liveSess.activeTasks)
        ? liveSess.activeTasks.filter((t) => t && t.parallel).length
        : Math.max(0, (a.activeTaskCount || 0) - (isBusy ? 1 : 0));
      const affairCnt = (a.openTodoCount || 0) + (a.unreadNoticeCount || 0);
      if (isBusy || bgCnt > 0) busyTotal++;
      const hasUnread = Boolean(a.sessionId && unreadSet.has(a.sessionId) && (!curSess || curSess.id !== a.sessionId));
      const isActive = Boolean(activeAst && activeAst.id === a.id);
      const lastAt = liveSess?.updatedAt || a.lastActiveAt || 0;
      const statusParts = [];
      if (isBusy) {
        statusParts.push(`<span class="ast-status-busy">回复中</span>`);
      } else if (bgCnt > 0) {
        statusParts.push(`<span class="ast-status-busy">后台 ${bgCnt}</span>`);
      } else if (affairCnt > 0) {
        statusParts.push(`<span class="ast-status-affair" title="${affairCnt} 项关联待办/未读通知">${affairCnt}</span>`);
      }
      const statusText = statusParts.join("");
      const timeTip = lastAt ? ` · 最近活跃 ${formatRelTime(lastAt)}` : "";
      const color = a.color || "#3b82f6";
      const avatarStyle = `background:${hexToSoftBg(color, 0.14)};border-color:${hexToSoftBg(color, 0.34)};`;
      const activeStyle = isActive ? `--ast-accent:${esc(color)};` : "";
      const roleLine = a.role || (a.projectDir ? a.projectDir.split(/[\\/]/).filter(Boolean).pop() : "点击开启专属对话");

      return `
        <div class="ast-row${isActive ? " active" : ""}${isBusy ? " is-busy" : ""}" data-ast-id="${esc(a.id)}" style="${activeStyle}" role="button" tabindex="0" title="${esc(a.name)}${a.role ? " · " + esc(a.role) : ""}${esc(timeTip)}">
          <span class="ast-avatar" style="${avatarStyle}">
            <span class="ast-emoji">${esc(a.avatar || "🤖")}</span>
            ${isBusy ? `<span class="ast-dot busy" aria-label="运行中"></span>` : (hasUnread ? `<span class="ast-dot unread" aria-label="有新回复"></span>` : "")}
          </span>
          <span class="ast-meta">
            <span class="ast-top">
              <span class="ast-name">${esc(a.name)}</span>
              ${statusText}
            </span>
            <span class="ast-role">${esc(roleLine)}</span>
          </span>
          <button type="button" class="ast-gear-btn" data-ast-edit="${esc(a.id)}" title="记忆与设定" aria-label="配置 ${esc(a.name)}">${GEAR_SVG}</button>
        </div>
      `;
    });

    if (countEl) {
      if (ui.items.length > 0) {
        countEl.innerHTML = busyTotal > 0
          ? `${ui.items.length}<span class="ast-head-busy-dot" title="${busyTotal} 位助理运行中"></span>`
          : `${ui.items.length}`;
      } else {
        countEl.textContent = "";
      }
    }

    const html = rows.length
      ? rows.join("")
      : `<div class="ast-empty">点击右上角 ＋ 创建专属业务助理</div>`;
    if (listEl._lastHtml !== html) {
      listEl.innerHTML = html;
      listEl._lastHtml = html;
    }
  }

  function renderBanner() {
    if (!bannerEl) return;
    const curSess = bridge()?.getCurrentSession?.();
    const ast = findAssistantForSession(curSess);
    if (!ast || !curSess) {
      if (!bannerEl.classList.contains("hidden")) {
        bannerEl.classList.add("hidden");
        bannerEl.innerHTML = "";
        bannerEl._lastKey = "";
      }
      return;
    }

    const isHistory = Boolean(ast.sessionId && curSess.id !== ast.sessionId);
    const isBusy = Boolean(curSess.busy);
    const isChief = ast.id === "ast_chief" || ast.slug === "chief";
    const affairCnt = (ast.openTodoCount || 0) + (ast.unreadNoticeCount || 0);
    const color = ast.color || "#3b82f6";
    const key = [
      ast.id, ast.name, ast.avatar, ast.role, color, curSess.id,
      isHistory ? "1" : "0", isBusy ? "1" : "0", isChief ? "1" : "0", affairCnt,
    ].join("|");
    if (bannerEl._lastKey === key && !bannerEl.classList.contains("hidden")) return;
    bannerEl._lastKey = key;

    const avatarStyle = `background:${hexToSoftBg(color, 0.16)};border-color:${hexToSoftBg(color, 0.36)};`;
    const historyBadge = isHistory ? `<span class="ast-banner-hist-tag">历史窗口</span>` : "";
    const dotHtml = affairCnt > 0 ? `<span class="ast-btn-dot" title="${affairCnt} 项待办/未读通知"></span>` : "";
    const voiceBtnsHtml = isChief
      ? `
        <button type="button" class="ast-banner-btn primary" data-banner-act="voice-talk" data-ast-id="${esc(ast.id)}" title="呼出蓝牙耳机随身语音对话">🎙️ 语音</button>
        <button type="button" class="ast-banner-btn subtle" data-banner-act="voice-enroll" data-ast-id="${esc(ast.id)}" title="复读 5 遍建立或测试专属声纹">🔐 声纹</button>
      `
      : "";
    const actionsHtml = isHistory
      ? `
        <button type="button" class="ast-banner-btn primary" data-banner-act="return-main" data-ast-id="${esc(ast.id)}">回到当前窗口</button>
        <button type="button" class="ast-banner-btn subtle" data-banner-act="config" data-ast-id="${esc(ast.id)}">记忆与档案</button>
      `
      : `
        ${voiceBtnsHtml}
        <button type="button" class="ast-banner-btn subtle" data-banner-act="config" data-ast-id="${esc(ast.id)}" title="查看记忆、待办、巡检、跨窗档案与设定">记忆与档案${dotHtml}</button>
        <div class="ast-more-wrap">
          <button type="button" class="ast-banner-btn subtle ast-more-trigger" data-banner-act="toggle-menu" aria-haspopup="menu" aria-expanded="false" title="更多操作">⋯</button>
          <div class="ast-more-menu hidden" role="menu">
            <button type="button" class="ast-more-item" role="menuitem" data-banner-act="workspace" data-ast-id="${esc(ast.id)}">事务与日志${affairCnt > 0 ? ` (${affairCnt})` : ""}</button>
            <button type="button" class="ast-more-item" role="menuitem" data-banner-act="search" data-ast-id="${esc(ast.id)}">跨窗搜档案</button>
            <button type="button" class="ast-more-item" role="menuitem" data-banner-act="memorize" data-ast-id="${esc(ast.id)}" ${isBusy ? "disabled" : ""}>沉淀记忆</button>
            <button type="button" class="ast-more-item" role="menuitem" data-banner-act="new-window" data-ast-id="${esc(ast.id)}" ${isBusy ? "disabled" : ""}>换新窗口</button>
          </div>
        </div>
      `;

    bannerEl.innerHTML = `
      <div class="ast-banner-left">
        <span class="ast-banner-avatar" style="${avatarStyle}">${esc(ast.avatar || "🤖")}</span>
        <span class="ast-banner-name">${esc(ast.name)}</span>
        ${historyBadge}
        ${ast.role ? `<span class="ast-banner-role">${esc(ast.role)}</span>` : ""}
      </div>
      <div class="ast-banner-actions">${actionsHtml}</div>
    `;
    bannerEl.classList.remove("hidden");
  }

  async function refreshAssistants(silent = true) {
    if (!bridge()?.isAuthenticated?.()) return;
    const seq = ++ui.reqSeq;
    if (!silent) ui.loading = true;
    try {
      const data = await apiJson("/hub/api/assistants");
      if (seq !== ui.reqSeq) return;
      ui.items = Array.isArray(data.assistants) ? data.assistants : [];
      syncPrimarySessionsToTree();
      renderSidebar();
      renderBanner();
    } catch (err) {
      if (!silent) toast(`加载专属助理失败: ${err.message}`, "error");
    } finally {
      if (seq === ui.reqSeq) ui.loading = false;
    }
  }

  async function openAssistantChat(id) {
    if (!id || ui.openingId) return;
    ui.openingId = id;
    try {
      const resp = await apiJson(`/hub/api/assistants/${encodeURIComponent(id)}/open`, { method: "POST" });
      if (resp.assistant) {
        const idx = ui.items.findIndex((x) => x.id === id);
        if (idx >= 0) ui.items[idx] = resp.assistant;
      }
      syncPrimarySessionsToTree();
      if (resp.session?.id) {
        await bridge()?.openSessionById?.(resp.session.id);
      }
      renderSidebar();
      renderBanner();
      bridge()?.focusComposer?.();
    } catch (err) {
      toast(`打开助理对话失败: ${err.message}`, "error");
    } finally {
      ui.openingId = "";
    }
  }

  async function triggerConsolidateMemory(id) {
    const ast = ui.items.find((x) => x.id === id);
    if (!ast) return;
    const curSess = bridge()?.getCurrentSession?.();
    if (curSess?.busy) {
      toast("当前助理正在运行中，请等本轮完成后再沉淀记忆", "info");
      return;
    }
    const memPath = ast.memoryPath || `/opt/remote-agent-hub/workspace/assistants/${ast.slug}/memory.md`;
    const promptText = `请梳理本窗口对话中产生的重要结论、核心配置变更、决策和待跟进事项，用简洁清晰的 Markdown 结构更新到你的长期记忆文件（腾讯云本机路径：${memPath}），保留原有仍有效的基线信息、去除过时条目，完成后简短告诉我新增/更新了哪几条记忆。`;
    await bridge()?.fillComposerAndSend?.(promptText, true);
  }

  async function triggerNewWindow(id) {
    const ast = ui.items.find((x) => x.id === id);
    if (!ast) return;
    const curSess = bridge()?.getCurrentSession?.();
    if (curSess?.busy) {
      toast("当前助理正在运行中，请先等待本轮结束或中止后再换新窗口", "info");
      return;
    }
    const ok = await bridge()?.confirmDialog?.({
      title: `为「${ast.name}」换新窗口？`,
      message: "当前对话会保留在「记忆与设定 → 历史窗口」中随时可查；新窗口上下文完全干净，并自动继承最新人设与长期记忆。\n\n如果本窗口刚产出重要结论尚未记录，建议先点「沉淀记忆」再换窗。",
      confirmText: "开启新窗口",
      cancelText: "取消",
    });
    if (!ok) return;
    try {
      const resp = await apiJson(`/hub/api/assistants/${encodeURIComponent(id)}/new-window`, {
        method: "POST",
        body: JSON.stringify({ archiveOld: true }),
      });
      if (resp.assistant) {
        const idx = ui.items.findIndex((x) => x.id === id);
        if (idx >= 0) ui.items[idx] = resp.assistant;
      }
      syncPrimarySessionsToTree();
      if (resp.session?.id) {
        await bridge()?.openSessionById?.(resp.session.id);
      }
      renderSidebar();
      renderBanner();
      if (resp.reused) {
        toast("当前窗口还是全新的空对话，直接开始聊即可", "info");
      } else {
        toast(`已为「${ast.name}」开启新窗口，旧窗口已归档到历史窗口`, "success");
      }
      bridge()?.focusComposer?.();
    } catch (err) {
      toast(`换新窗口失败: ${err.message}`, "error");
    }
  }

  // ==================== 创建 / 记忆与设定弹窗 ====================

  function buildNodeOptions(selectedNode) {
    const rawNodes = bridge()?.getNodes?.() || [];
    const fallback = [
      { id: "mac", name: "Mac" },
      { id: "win", name: "Windows" },
      { id: "cloud", name: "云端主机" },
    ];
    const nodes = rawNodes.length ? rawNodes : fallback;
    const hasSelected = nodes.some((n) => n.id === selectedNode);
    const list = hasSelected || !selectedNode ? nodes : [...nodes, { id: selectedNode, name: selectedNode }];
    return list.map((n) => {
      const sel = n.id === selectedNode ? " selected" : "";
      const label = bridge()?.getNodeDisplayName?.(n.id) || n.name || n.id;
      return `<option value="${esc(n.id)}"${sel}>${esc(label)} (${esc(n.id)})</option>`;
    }).join("");
  }

  function buildModelOptions(selectedModel) {
    const models = bridge()?.getModels?.() || [];
    const curKey = selectedModel && selectedModel.id ? `${selectedModel.providerID || ""}|${selectedModel.id}` : "";
    const opts = [`<option value=""${curKey === "" ? " selected" : ""}>跟随当前全局模型选择</option>`];
    const seen = new Set();
    for (const m of models) {
      const key = `${m.providerID || ""}|${m.id}`;
      if (seen.has(key)) continue;
      seen.add(key);
      const label = m.effort ? `${m.name || m.id} (${m.effort})` : (m.name || m.id);
      opts.push(`<option value="${esc(key)}"${key === curKey ? " selected" : ""}>${esc(label)}</option>`);
    }
    return opts.join("");
  }

  function captureFormToDraft() {
    if (!ui.draft) return;
    const readVal = (id) => {
      const el = $(id);
      return el ? el.value : null;
    };
    const name = readVal("ast-f-name");
    if (name !== null) ui.draft.name = name;
    const role = readVal("ast-f-role");
    if (role !== null) ui.draft.role = role;
    const avatar = readVal("ast-f-avatar");
    if (avatar !== null) ui.draft.avatar = avatar;
    const color = readVal("ast-f-color");
    if (color !== null) ui.draft.color = color;
    const nodeId = readVal("ast-f-node");
    if (nodeId !== null) ui.draft.nodeId = nodeId;
    const projectDir = readVal("ast-f-dir");
    if (projectDir !== null) ui.draft.projectDir = projectDir;
    const modelVal = readVal("ast-f-model");
    if (modelVal !== null) {
      if (!modelVal) {
        ui.draft.model = null;
      } else {
        const sep = modelVal.indexOf("|");
        ui.draft.model = sep >= 0
          ? { providerID: modelVal.slice(0, sep), id: modelVal.slice(sep + 1) }
          : { providerID: "", id: modelVal };
      }
    }
    const persona = readVal("ast-f-persona");
    if (persona !== null) ui.draft.persona = persona;
    const memory = readVal("ast-f-memory");
    if (memory !== null) ui.draft.memory = memory;
    const concMode = readVal("ast-f-concurrency");
    if (concMode !== null) ui.draft.concurrencyMode = concMode;
    const maxConc = readVal("ast-f-max-conc");
    if (maxConc !== null) ui.draft.maxConcurrency = Math.max(1, Math.min(5, parseInt(maxConc, 10) || 3));
    const autoWL = $("ast-f-autoworklog");
    if (autoWL) ui.draft.autoWorklog = Boolean(autoWL.checked);
  }

  function renderConfigFieldsHtml(d) {
    const emojiChips = EMOJI_PRESETS.map((em) =>
      `<button type="button" class="ast-emoji-pick${d.avatar === em ? " active" : ""}" data-pick-emoji="${esc(em)}">${esc(em)}</button>`
    ).join("");
    const colorChips = COLOR_PRESETS.map((c) =>
      `<button type="button" class="ast-color-pick${(d.color || "").toLowerCase() === c ? " active" : ""}" data-pick-color="${esc(c)}" style="background:${esc(c)};" aria-label="选择主题色 ${esc(c)}"></button>`
    ).join("");

    return `
      <div class="ast-form-grid">
        <label class="ast-field">
          <span class="ast-label">助理名称 <b class="ast-req">*</b></span>
          <input id="ast-f-name" type="text" class="ast-input" placeholder="例如：数据报表助理 / 客户支持助理" value="${esc(d.name || "")}" maxlength="40" />
        </label>
        <label class="ast-field">
          <span class="ast-label">一句话职责简介</span>
          <input id="ast-f-role" type="text" class="ast-input" placeholder="简述它专职负责哪类业务，显示在侧边栏与顶部条" value="${esc(d.role || "")}" maxlength="80" />
        </label>
      </div>

      <div class="ast-form-grid">
        <div class="ast-field">
          <span class="ast-label">头像图标</span>
          <div class="ast-emoji-bar">
            <input id="ast-f-avatar" type="text" class="ast-input ast-avatar-input" value="${esc(d.avatar || "🤖")}" maxlength="8" />
            <div class="ast-emoji-presets">${emojiChips}</div>
          </div>
        </div>
        <div class="ast-field">
          <span class="ast-label">主题标识色</span>
          <div class="ast-color-bar">
            <input id="ast-f-color" type="hidden" value="${esc(d.color || "#3b82f6")}" />
            ${colorChips}
          </div>
        </div>
      </div>

      <div class="ast-form-grid">
        <label class="ast-field">
          <span class="ast-label">默认工作电脑</span>
          <select id="ast-f-node" class="ast-input">${buildNodeOptions(d.nodeId || "mac")}</select>
        </label>
        <label class="ast-field">
          <span class="ast-label">默认工作目录</span>
          <input id="ast-f-dir" type="text" class="ast-input" placeholder="/Users/... 或 /opt/remote-agent-hub/workspace" value="${esc(d.projectDir || "")}" />
        </label>
      </div>

      <label class="ast-field">
        <span class="ast-label">默认模型（可选）</span>
        <select id="ast-f-model" class="ast-input">${buildModelOptions(d.model)}</select>
      </label>

      <label class="ast-check-field">
        <input id="ast-f-autoworklog" type="checkbox"${d.autoWorklog !== false ? " checked" : ""} />
        <span>每轮完成后自动记录精炼工作日志（<code>worklog.md</code>），换新窗口或跨天追问时自动继承并可自检索</span>
      </label>
    `;
  }

  function renderMemoryFieldsHtml(d, detail) {
    const metaHint = detail
      ? `<div class="ast-path-hint">
          <span>长期记忆文件：<code>${esc(detail.memoryPath || "")}</code></span>
          <span>最近更新：${esc(formatFullTs(detail.memoryUpdatedAt))}</span>
        </div>`
      : `<div class="ast-path-hint"><span>创建后会自动在腾讯云工作区生成独立的 <code>persona.md</code> 与 <code>memory.md</code>，每轮对话自动注入并支持随时改写。</span></div>`;

    return `
      ${metaHint}
      <label class="ast-field">
        <span class="ast-label">长期记忆（memory.md）<span class="ast-sub-hint">记录本业务线的长期基线、账号环境、重要决策与待办；改动后下一轮自动生效</span></span>
        <textarea id="ast-f-memory" class="ast-textarea ast-textarea-lg" rows="9" placeholder="# 长期记忆&#10;&#10;## 关键基线与环境&#10;- ...">${esc(d.memory || "")}</textarea>
      </label>
      <label class="ast-field">
        <span class="ast-label">人设与工作规范（persona.md）<span class="ast-sub-hint">定义助理的角色定位、汇报风格与操作约束</span></span>
        <textarea id="ast-f-persona" class="ast-textarea" rows="6" placeholder="# 人设与工作规范&#10;&#10;## 职责范围&#10;- ...">${esc(d.persona || "")}</textarea>
      </label>
    `;
  }

  function renderWorkspaceTabHtml(detail) {
    if (!detail) return "";
    if (ui.workspaceLoading && !ui.workspace) {
      return `<div class="ast-hist-empty">正在加载本助理关联的待办、定时巡检与工作日志…</div>`;
    }
    const ws = ui.workspace || { todos: [], notices: [], automations: [], worklog: detail.worklog || "" };
    const openTodos = (ws.todos || []).filter((t) => t.status !== "done");
    const unreadNotices = (ws.notices || []).filter((n) => !n.read);
    const autos = ws.automations || [];
    const wlText = String(ws.worklog || detail.worklog || "").trim();

    const todoRows = openTodos.length
      ? openTodos.slice(0, 12).map((t) => `
          <div class="ast-ws-item">
            <div class="ast-ws-item-main">
              <span class="ast-ws-badge todo">${t.priority === "urgent" ? "紧急" : (t.priority === "high" ? "高优" : "待办")}</span>
              <span class="ast-ws-title">${esc(t.title)}</span>
              ${t.dueAt ? `<span class="ast-ws-meta">截止 ${esc(t.dueAt)}</span>` : ""}
            </div>
            <button type="button" class="ast-ws-act" data-ws-done-todo="${esc(t.id)}" title="标记已完成">✓ 结单</button>
          </div>
        `).join("")
      : `<div class="ast-hist-empty">暂无挂在此助理下的未完成待办。对话中交代事项时助理会自动通过 <code>link-todo</code> 记账。</div>`;

    const noticeRows = unreadNotices.length
      ? `<div class="ast-hist-section">
          <div class="ast-hist-label">未读通知（${unreadNotices.length}）</div>
          <div class="ast-ws-list">${unreadNotices.slice(0, 8).map((n) => `
            <div class="ast-ws-item">
              <div class="ast-ws-item-main">
                <span class="ast-ws-badge notice">${n.priority === "urgent" ? "紧急通知" : (n.priority === "warn" ? "告警" : "通知")}</span>
                <span class="ast-ws-title">${esc(n.title)}</span>
              </div>
              <button type="button" class="ast-ws-act" data-ws-read-notice="${esc(n.id)}">已读</button>
            </div>
          `).join("")}</div>
        </div>`
      : "";

    const autoRows = autos.length
      ? autos.slice(0, 10).map((a) => `
          <div class="ast-ws-item">
            <div class="ast-ws-item-main">
              <span class="ast-ws-badge ${a.enabled ? "auto-on" : "auto-off"}">${a.enabled ? "巡检中" : "已暂停"}</span>
              <span class="ast-ws-title">${esc(a.name)}</span>
              <span class="ast-ws-meta">${a.lastRunAt ? `上次 ${esc(formatRelTime(a.lastRunAt))}` : "尚未触发"}${a.lastStatus ? ` · ${esc(a.lastStatus)}` : ""}</span>
            </div>
            <button type="button" class="ast-ws-act" data-ws-run-auto="${esc(a.id)}" title="立刻手动触发一次">▶ 运行</button>
          </div>
        `).join("")
      : `<div class="ast-hist-empty">暂无归属此助理的云端定时巡检。长任务（>5 分钟）交给我会自动通过 <code>link-auto</code> 挂后台盯盘。</div>`;

    const wlLines = wlText
      ? wlText.split("\n").filter((l) => l.trim() && !l.trim().startsWith("#")).slice(-14).reverse()
      : [];
    const wlHtml = wlLines.length
      ? `<div class="ast-worklog-box">${wlLines.map((l) => `<div class="ast-worklog-line">${esc(l.replace(/^[-*]\s*/, ""))}</div>`).join("")}</div>`
      : `<div class="ast-hist-empty">尚无自动工作日志。每次实质对话或并行子任务完成后，服务端会自动摘要记录到 <code>worklog.md</code>，换新窗口也不用担心遗忘。</div>`;

    return `
      <div class="ast-hist-section">
        <div class="ast-hist-label">关联待办（${openTodos.length}）</div>
        <div class="ast-ws-list">${todoRows}</div>
      </div>
      ${noticeRows}
      <div class="ast-hist-section">
        <div class="ast-hist-label">后台定时巡检（${autos.length}）</div>
        <div class="ast-ws-list">${autoRows}</div>
      </div>
      <div class="ast-hist-section">
        <div class="ast-hist-label">自动工作日志（近期 ${wlLines.length} 条 · 免手动沉淀）</div>
        ${wlHtml}
      </div>
    `;
  }

  function renderHistoryTabHtml(detail) {
    if (!detail) return "";
    const srcLabelMap = { memory: "长期记忆", worklog: "工作日志", session: "历史对话" };
    let searchResultHtml = "";
    if (ui.searchLoading) {
      searchResultHtml = `<div class="ast-hist-empty">正在检索记忆、工作日志与历次窗口…</div>`;
    } else if (Array.isArray(ui.searchHits)) {
      if (ui.searchHits.length === 0) {
        searchResultHtml = `<div class="ast-hist-empty">未找到与「${esc(ui.searchQuery)}」匹配的记录。</div>`;
      } else {
        searchResultHtml = `<div class="ast-search-results">${ui.searchHits.map((h) => {
          const srcLabel = srcLabelMap[h.source] || h.source;
          const jumpAttrs = h.sessionId ? `data-open-sid="${esc(h.sessionId)}" data-jump-mid="${esc(h.messageId || "")}" role="button" tabindex="0"` : "";
          const metaParts = [srcLabel];
          if (h.sessionTitle) metaParts.push(h.sessionTitle);
          if (h.role) metaParts.push(h.role === "user" ? "我问" : "助理答");
          if (h.timestamp) metaParts.push(formatFullTs(h.timestamp));
          return `
            <div class="ast-search-hit${h.sessionId ? " clickable" : ""}" ${jumpAttrs}>
              <div class="ast-search-hit-meta">
                <span class="ast-search-src ${esc(h.source || "")}">${esc(srcLabel)}</span>
                <span class="ast-search-sub">${esc(metaParts.slice(1).join(" · "))}</span>
              </div>
              <div class="ast-search-snippet">${esc(h.snippet || "")}</div>
            </div>
          `;
        }).join("")}</div>`;
      }
    }

    const curRow = detail.sessionExists && detail.sessionId
      ? `
        <div class="ast-hist-row current" data-open-sid="${esc(detail.sessionId)}" role="button" tabindex="0">
          <div class="ast-hist-main">
            <span class="ast-hist-title">${esc(detail.name)}</span>
            <span class="ast-hist-pill current">当前主窗口</span>
          </div>
          <div class="ast-hist-sub">${detail.messageCount || 0} 条消息 · 最近活跃 ${esc(formatFullTs(detail.lastActiveAt))}</div>
        </div>
      `
      : `<div class="ast-hist-empty">尚未开启主窗口，关闭弹窗后在侧边栏点击该助理即可开启。</div>`;

    const historyItems = Array.isArray(detail.history) ? detail.history : [];
    const histRows = historyItems.length
      ? historyItems.map((h) => {
          if (!h.exists) {
            return `<div class="ast-hist-row missing"><div class="ast-hist-main"><span class="ast-hist-title">历史会话已删除</span></div><div class="ast-hist-sub">${esc(h.sessionId)}</div></div>`;
          }
          return `
            <div class="ast-hist-row" data-open-sid="${esc(h.sessionId)}" role="button" tabindex="0">
              <div class="ast-hist-main">
                <span class="ast-hist-title">${esc(h.title || "历史窗口")}</span>
                ${h.archived ? `<span class="ast-hist-pill">已归档</span>` : ""}
              </div>
              <div class="ast-hist-sub">${h.messageCount || 0} 条消息 · ${esc(formatFullTs(h.updatedAt))}</div>
            </div>
          `;
        }).join("")
      : `<div class="ast-hist-empty">暂无历史窗口。点击对话顶部的「换新窗口」后，旧对话会自动归档并留在这里方便随时回看。</div>`;

    return `
      <div class="ast-hist-section">
        <div class="ast-hist-label">跨窗口与记忆档案检索（平时也可直接问助理，它会自动检索）</div>
        <div class="ast-search-bar">
          <input id="ast-archive-search" type="search" class="ast-input" placeholder="输入关键词搜索长期记忆、工作日志与历次窗口（回车搜索）…" value="${esc(ui.searchQuery || "")}" />
          <button type="button" class="ast-banner-btn primary" id="ast-archive-search-btn">搜索</button>
        </div>
        ${searchResultHtml}
      </div>
      <div class="ast-hist-section">
        <div class="ast-hist-label">当前窗口</div>
        ${curRow}
      </div>
      <div class="ast-hist-section">
        <div class="ast-hist-label">历次换窗沉淀（${historyItems.length}）</div>
        <div class="ast-hist-list">${histRows}</div>
      </div>
    `;
  }

  async function loadWorkspace(id) {
    if (!id) return;
    ui.workspaceLoading = true;
    if (ui.modalOpen && ui.modalTab === "workspace") renderModal();
    try {
      const data = await apiJson(`/hub/api/assistants/${encodeURIComponent(id)}/workspace`);
      if (ui.detail && ui.detail.id === id) {
        ui.workspace = data.workspace || null;
      }
    } catch (err) {
      toast(`加载助理事务失败: ${err.message}`, "error");
    } finally {
      ui.workspaceLoading = false;
      if (ui.modalOpen && ui.modalTab === "workspace") renderModal();
    }
  }

  async function runArchiveSearch(query) {
    if (!ui.detail?.id) return;
    const q = String(query || "").trim();
    ui.searchQuery = q;
    if (!q) {
      ui.searchHits = null;
      ui.searchLoading = false;
      if (ui.modalOpen && ui.modalTab === "history") renderModal();
      return;
    }
    ui.searchLoading = true;
    if (ui.modalOpen && ui.modalTab === "history") renderModal();
    try {
      const data = await apiJson(`/hub/api/assistants/${encodeURIComponent(ui.detail.id)}/search?q=${encodeURIComponent(q)}&limit=20`);
      ui.searchHits = Array.isArray(data.hits) ? data.hits : [];
    } catch (err) {
      toast(`检索档案失败: ${err.message}`, "error");
      ui.searchHits = [];
    } finally {
      ui.searchLoading = false;
      if (ui.modalOpen && ui.modalTab === "history") {
        renderModal();
        const inp = $("ast-archive-search");
        if (inp) {
          inp.focus();
          inp.setSelectionRange(inp.value.length, inp.value.length);
        }
      }
    }
  }

  function renderModal() {
    if (!ui.modalOpen) return;
    const isCreate = ui.modalMode === "create";
    const d = ui.draft || {};

    if (modalTitle) {
      modalTitle.textContent = isCreate
        ? "新建专属业务助理"
        : `${d.avatar || "🤖"} ${d.name || "专属助理"}`;
    }
    if (modalBadge) {
      if (!isCreate && ui.detail) {
        modalBadge.textContent = `${ui.detail.messageCount || 0} 条消息`;
        modalBadge.classList.remove("hidden");
      } else {
        modalBadge.classList.add("hidden");
      }
    }
    if (modalDelete) {
      modalDelete.classList.toggle("hidden", isCreate);
      modalDelete.disabled = ui.saving || ui.deleting;
    }
    if (modalSave) {
      const hideSave = !isCreate && (ui.modalTab === "history" || ui.modalTab === "workspace");
      modalSave.classList.toggle("hidden", hideSave);
      modalSave.disabled = ui.saving || ui.deleting;
      modalSave.textContent = ui.saving
        ? "保存中..."
        : (isCreate ? "创建并开启对话" : "保存改动");
    }

    if (modalTabs) {
      if (isCreate) {
        modalTabs.classList.add("hidden");
        modalTabs.innerHTML = "";
      } else {
        const histCount = ui.detail?.history?.length || 0;
        const affairCnt = (ui.detail?.openTodoCount || 0) + (ui.detail?.unreadNoticeCount || 0) + (ui.detail?.activeAutoCount || 0);
        const tabs = [
          ["memory", "记忆与人设"],
          ["workspace", `事务与日志${affairCnt ? ` (${affairCnt})` : ""}`],
          ["history", `搜档案与历史${histCount ? ` (${histCount})` : ""}`],
          ["config", "基础配置"],
        ];
        modalTabs.innerHTML = tabs.map(([key, label]) =>
          `<button type="button" class="ast-tab-btn${ui.modalTab === key ? " active" : ""}" data-ast-tab="${key}" role="tab" aria-selected="${ui.modalTab === key}">${esc(label)}</button>`
        ).join("");
        modalTabs.classList.remove("hidden");
      }
    }

    if (isCreate) {
      modalBody.innerHTML = `<div class="ast-form-wrap">${renderConfigFieldsHtml(d)}${renderMemoryFieldsHtml(d, null)}</div>`;
    } else if (ui.modalTab === "memory") {
      modalBody.innerHTML = `<div class="ast-form-wrap">${renderMemoryFieldsHtml(d, ui.detail)}</div>`;
    } else if (ui.modalTab === "workspace") {
      modalBody.innerHTML = `<div class="ast-form-wrap">${renderWorkspaceTabHtml(ui.detail)}</div>`;
    } else if (ui.modalTab === "config") {
      modalBody.innerHTML = `<div class="ast-form-wrap">${renderConfigFieldsHtml(d)}</div>`;
    } else {
      modalBody.innerHTML = `<div class="ast-form-wrap">${renderHistoryTabHtml(ui.detail)}</div>`;
    }
  }

  function openCreateModal() {
    ui.modalMode = "create";
    ui.modalTab = "config";
    ui.detail = null;
    ui.workspace = null;
    ui.searchQuery = "";
    ui.searchHits = null;
    ui.draft = {
      name: "",
      role: "",
      avatar: "🎯",
      color: "#3b82f6",
      nodeId: bridge()?.getActiveNodeId?.() || "mac",
      projectDir: bridge()?.getActiveProjectDir?.() || "",
      model: null,
      concurrencyMode: "parallel",
      maxConcurrency: 3,
      autoWorklog: true,
      persona: "",
      memory: "",
    };
    ui.modalOpen = true;
    modal.classList.remove("hidden");
    renderModal();
    setTimeout(() => $("ast-f-name")?.focus(), 40);
  }

  async function openEditModal(id, initialTab = "memory") {
    try {
      const data = await apiJson(`/hub/api/assistants/${encodeURIComponent(id)}`);
      const detail = data.assistant;
      if (!detail) throw new Error("未返回助理详情");
      ui.modalMode = "edit";
      ui.modalTab = initialTab;
      ui.detail = detail;
      ui.workspace = null;
      ui.searchQuery = "";
      ui.searchHits = null;
      ui.draft = {
        id: detail.id,
        name: detail.name || "",
        role: detail.role || "",
        avatar: detail.avatar || "🤖",
        color: detail.color || "#3b82f6",
        nodeId: detail.nodeId || "mac",
        projectDir: detail.projectDir || "",
        model: detail.model ? { ...detail.model } : null,
        concurrencyMode: detail.concurrencyMode || "parallel",
        maxConcurrency: detail.maxConcurrency || 3,
        autoWorklog: detail.autoWorklog !== false,
        persona: detail.persona || "",
        memory: detail.memory || "",
      };
      ui.modalOpen = true;
      modal.classList.remove("hidden");
      renderModal();
      if (initialTab === "workspace") {
        loadWorkspace(detail.id);
      } else if (initialTab === "history") {
        setTimeout(() => $("ast-archive-search")?.focus(), 40);
      }
    } catch (err) {
      toast(`加载助理配置失败: ${err.message}`, "error");
    }
  }

  function closeModal() {
    ui.modalOpen = false;
    modal.classList.add("hidden");
  }

  async function saveModal() {
    if (ui.saving) return;
    captureFormToDraft();
    const d = ui.draft || {};
    const name = String(d.name || "").trim();
    if (!name) {
      toast("请填写助理名称", "error");
      if (ui.modalMode === "edit" && ui.modalTab !== "config") {
        ui.modalTab = "config";
        renderModal();
      }
      setTimeout(() => $("ast-f-name")?.focus(), 30);
      return;
    }

    ui.saving = true;
    renderModal();
    try {
      const payload = {
        name,
        role: String(d.role || "").trim(),
        avatar: String(d.avatar || "🤖").trim() || "🤖",
        color: String(d.color || "#3b82f6").trim() || "#3b82f6",
        nodeId: d.nodeId || "mac",
        projectDir: String(d.projectDir || "").trim(),
        concurrencyMode: d.concurrencyMode || "parallel",
        maxConcurrency: Math.max(1, Math.min(5, Number(d.maxConcurrency || 3))),
        autoWorklog: d.autoWorklog !== false,
        persona: d.persona != null ? String(d.persona) : undefined,
        memory: d.memory != null ? String(d.memory) : undefined,
      };
      if (d.model && d.model.id) {
        payload.model = d.model;
      } else {
        payload.clearModel = true;
      }

      if (ui.modalMode === "create") {
        const res = await apiJson("/hub/api/assistants", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        const created = res.assistant;
        closeModal();
        await refreshAssistants(true);
        toast(`已创建专属助理「${name}」`, "success");
        if (created?.id) {
          await openAssistantChat(created.id);
        }
      } else {
        await apiJson(`/hub/api/assistants/${encodeURIComponent(ui.detail.id)}`, {
          method: "PATCH",
          body: JSON.stringify(payload),
        });
        closeModal();
        await refreshAssistants(true);
        await bridge()?.refreshSessions?.();
        toast("助理记忆与设定已保存，下一轮对话自动生效", "success");
      }
    } catch (err) {
      toast(`保存失败: ${err.message}`, "error");
    } finally {
      ui.saving = false;
      if (ui.modalOpen) renderModal();
    }
  }

  async function deleteAssistantInModal() {
    if (!ui.detail?.id || ui.deleting) return;
    const name = ui.detail.name || "该助理";
    const ok = await bridge()?.confirmDialog?.({
      title: `删除专属助理「${name}」？`,
      message: "仅移除侧边栏的助理入口，原有历史对话记录与磁盘 Markdown 记忆文件都会保留，不会误删历史内容。",
      danger: true,
      confirmText: "确认删除",
      cancelText: "取消",
    });
    if (!ok) return;
    ui.deleting = true;
    renderModal();
    try {
      await apiJson(`/hub/api/assistants/${encodeURIComponent(ui.detail.id)}`, { method: "DELETE" });
      closeModal();
      await refreshAssistants(true);
      toast(`已移除助理「${name}」`, "info");
    } catch (err) {
      toast(`删除失败: ${err.message}`, "error");
    } finally {
      ui.deleting = false;
      if (ui.modalOpen) renderModal();
    }
  }

  // ==================== 事件绑定 ====================

  toggleBtn?.addEventListener("click", () => {
    ui.collapsed = !ui.collapsed;
    localStorage.setItem(COLLAPSE_KEY, ui.collapsed ? "1" : "0");
    applyCollapseUI();
  });

  addBtn?.addEventListener("click", () => {
    openCreateModal();
  });

  listEl.addEventListener("click", (e) => {
    const editBtn = e.target.closest("[data-ast-edit]");
    if (editBtn) {
      e.stopPropagation();
      openEditModal(editBtn.dataset.astEdit, "memory");
      return;
    }
    const row = e.target.closest("[data-ast-id]");
    if (row) {
      openAssistantChat(row.dataset.astId);
    }
  });

  listEl.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" && e.key !== " ") return;
    if (e.target.closest("[data-ast-edit]")) return;
    const row = e.target.closest("[data-ast-id]");
    if (row) {
      e.preventDefault();
      openAssistantChat(row.dataset.astId);
    }
  });

  function closeBannerMenu() {
    const menu = bannerEl?.querySelector(".ast-more-menu");
    const trig = bannerEl?.querySelector(".ast-more-trigger");
    if (menu) menu.classList.add("hidden");
    if (trig) trig.setAttribute("aria-expanded", "false");
  }

  async function triggerNativeVoice(mode = "talk") {
    if (typeof window.AgentHubAndroid?.openVoiceAssistant === "function") {
      window.AgentHubAndroid.openVoiceAssistant(mode);
      return;
    }
    if (window.AgentHubAndroid) {
      toast("请在侧边栏左下角点「客户端」一键更新至 v1.0.7，即可直接点按钮呼出耳机语音与录声纹", "info");
      return;
    }
    try {
      const vp = await apiJson("/hub/api/voice/voiceprint");
      const cnt = Number(vp.sampleCount || 0);
      const state = vp.enabled ? `已启用声纹保护（${cnt} 条样本）` : `未启用声纹保护（已录 ${cnt}/3 遍）`;
      toast(`随身语音在线 · ${state}。在手机 Link App 中点此按钮可直接语音/录声纹`, "info");
    } catch (err) {
      toast(`读取语音状态失败: ${err.message}`, "error");
    }
  }

  const voiceTopBtn = $("voice-assist-btn");
  if (voiceTopBtn) {
    let lpTimer = null;
    let longPressed = false;
    voiceTopBtn.addEventListener("pointerdown", () => {
      longPressed = false;
      clearTimeout(lpTimer);
      lpTimer = setTimeout(() => {
        longPressed = true;
        triggerNativeVoice("enroll");
      }, 520);
    });
    const cancelLp = () => { clearTimeout(lpTimer); };
    voiceTopBtn.addEventListener("pointerup", cancelLp);
    voiceTopBtn.addEventListener("pointerleave", cancelLp);
    voiceTopBtn.addEventListener("pointercancel", cancelLp);
    voiceTopBtn.addEventListener("click", (e) => {
      e.preventDefault();
      if (longPressed) {
        longPressed = false;
        return;
      }
      triggerNativeVoice("talk");
    });
    voiceTopBtn.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      triggerNativeVoice("enroll");
    });
  }

  bannerEl?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-banner-act]");
    if (!btn) return;
    const act = btn.dataset.bannerAct;
    const id = btn.dataset.astId;
    if (act === "voice-talk") {
      closeBannerMenu();
      triggerNativeVoice("talk");
      return;
    }
    if (act === "voice-enroll") {
      closeBannerMenu();
      triggerNativeVoice("enroll");
      return;
    }
    if (act === "toggle-menu") {
      e.stopPropagation();
      const menu = bannerEl.querySelector(".ast-more-menu");
      if (!menu) return;
      const willOpen = menu.classList.contains("hidden");
      menu.classList.toggle("hidden", !willOpen);
      btn.setAttribute("aria-expanded", String(willOpen));
      return;
    }
    closeBannerMenu();
    if (act === "workspace") {
      openEditModal(id, "workspace");
    } else if (act === "search") {
      openEditModal(id, "history");
    } else if (act === "config") {
      openEditModal(id, "memory");
    } else if (act === "memorize") {
      triggerConsolidateMemory(id);
    } else if (act === "new-window") {
      triggerNewWindow(id);
    } else if (act === "return-main") {
      openAssistantChat(id);
    }
  });

  document.addEventListener("click", (e) => {
    if (bannerEl && !bannerEl.contains(e.target)) {
      closeBannerMenu();
    }
  });

  modalTabs?.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-ast-tab]");
    if (!btn) return;
    const nextTab = btn.dataset.astTab;
    if (!nextTab || nextTab === ui.modalTab) return;
    captureFormToDraft();
    ui.modalTab = nextTab;
    renderModal();
    if (nextTab === "workspace" && ui.detail?.id && !ui.workspace && !ui.workspaceLoading) {
      loadWorkspace(ui.detail.id);
    } else if (nextTab === "history") {
      setTimeout(() => $("ast-archive-search")?.focus(), 30);
    }
  });

  modalBody.addEventListener("click", async (e) => {
    if (e.target.closest("#ast-archive-search-btn")) {
      runArchiveSearch($("ast-archive-search")?.value || "");
      return;
    }
    const doneTodoBtn = e.target.closest("[data-ws-done-todo]");
    if (doneTodoBtn) {
      const tid = doneTodoBtn.dataset.wsDoneTodo;
      try {
        await apiJson(`/hub/api/todos/${encodeURIComponent(tid)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "done" }),
        });
        toast("待办已结单", "success");
        if (ui.detail?.id) loadWorkspace(ui.detail.id);
        refreshAssistants(true);
      } catch (err) {
        toast(`结单失败: ${err.message}`, "error");
      }
      return;
    }
    const readNoticeBtn = e.target.closest("[data-ws-read-notice]");
    if (readNoticeBtn) {
      const nid = readNoticeBtn.dataset.wsReadNotice;
      try {
        await apiJson(`/hub/api/todos/${encodeURIComponent(nid)}`, {
          method: "PATCH",
          body: JSON.stringify({ read: true }),
        });
        if (ui.detail?.id) loadWorkspace(ui.detail.id);
        refreshAssistants(true);
      } catch (err) {
        toast(`标记已读失败: ${err.message}`, "error");
      }
      return;
    }
    const runAutoBtn = e.target.closest("[data-ws-run-auto]");
    if (runAutoBtn) {
      const aid = runAutoBtn.dataset.wsRunAuto;
      try {
        await apiJson(`/hub/api/automations/${encodeURIComponent(aid)}/run`, { method: "POST" });
        toast("已触发该巡检任务", "success");
        if (ui.detail?.id) loadWorkspace(ui.detail.id);
      } catch (err) {
        toast(`触发失败: ${err.message}`, "error");
      }
      return;
    }
    const emojiBtn = e.target.closest("[data-pick-emoji]");
    if (emojiBtn) {
      const em = emojiBtn.dataset.pickEmoji;
      const inp = $("ast-f-avatar");
      if (inp) inp.value = em;
      if (ui.draft) ui.draft.avatar = em;
      modalBody.querySelectorAll(".ast-emoji-pick").forEach((b) => b.classList.toggle("active", b === emojiBtn));
      return;
    }
    const colorBtn = e.target.closest("[data-pick-color]");
    if (colorBtn) {
      const c = colorBtn.dataset.pickColor;
      const inp = $("ast-f-color");
      if (inp) inp.value = c;
      if (ui.draft) ui.draft.color = c;
      modalBody.querySelectorAll(".ast-color-pick").forEach((b) => b.classList.toggle("active", b === colorBtn));
      return;
    }
    const histRow = e.target.closest("[data-open-sid]");
    if (histRow) {
      const sid = histRow.dataset.openSid;
      const mid = histRow.dataset.jumpMid || "";
      closeModal();
      await bridge()?.openSessionById?.(sid);
      if (mid) {
        setTimeout(() => bridge()?.jumpToMessageId?.(mid), 160);
      }
    }
  });

  modalBody.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && e.target && e.target.id === "ast-archive-search") {
      e.preventDefault();
      runArchiveSearch(e.target.value || "");
    }
  });

  modalClose?.addEventListener("click", closeModal);
  modalCancel?.addEventListener("click", closeModal);
  modalSave?.addEventListener("click", saveModal);
  modalDelete?.addEventListener("click", deleteAssistantInModal);
  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && ui.modalOpen) closeModal();
  });

  window.addEventListener("meshpilot:assistants-changed", () => {
    refreshAssistants(true);
  });
  window.addEventListener("meshpilot:todos-changed", () => {
    refreshAssistants(true);
  });
  window.addEventListener("meshpilot:automations-changed", () => {
    refreshAssistants(true);
  });

  let syncRaf = 0;
  window.addEventListener("meshpilot:session-ui-sync", () => {
    if (syncRaf) return;
    syncRaf = requestAnimationFrame(() => {
      syncRaf = 0;
      renderSidebar();
      renderBanner();
    });
  });

  applyCollapseUI();
  if (bridge()?.isAuthenticated?.()) {
    refreshAssistants(true);
  }
})();
