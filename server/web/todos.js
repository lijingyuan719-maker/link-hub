/*
 * Link Hub 个人待办与通知面板（极简折叠列表版）：
 * - 实时同步 /hub/api/todos 与 todos.changed 事件
 * - 默认每条仅展示标题 + 2 行摘要 + 轻元信息，点击展开正文与完整动作，避免长通知糊屏
 * - 集成云端自动邮件推送状态与单条失败重发
 */
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const openBtn = $("todos-btn");
  const navBadge = $("todos-count-badge");
  const mobileMenuBtn = $("menu-btn");
  const modal = $("todo-modal");
  const bodyEl = $("todo-body");
  const footEl = $("todo-foot");
  const countBadge = $("todo-count-badge");
  const aiSummaryBtn = $("todo-ai-read-btn");
  const newBtn = $("todo-new-btn");
  const closeBtn = $("todo-close-btn");
  const cancelBtn = $("todo-form-cancel");
  const saveBtn = $("todo-form-save");
  if (!openBtn || !modal || !bodyEl) return;

  const ui = {
    open: false,
    mode: "list", // list | form
    tab: "todo",  // todo | notice | done
    loading: false,
    saving: false,
    testingMail: false,
    items: [],
    expanded: new Set(),
    knownIds: new Set(),
    notifiedIds: new Set(),
    localCreatedIds: new Set(),
    initialized: false,
    mail: { enabled: false, to: "", lastSentAt: 0, lastError: "" },
    summary: { openTodos: 0, inProgressTodos: 0, doneTodos: 0, unreadNotices: 0, totalNotices: 0, urgentActive: 0, totalBadge: 0 },
    editingId: "",
    draft: null,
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

  function formatTs(ms) {
    if (!ms) return "";
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return "";
    const now = new Date();
    const pad = (n) => String(n).padStart(2, "0");
    const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
    if (sameDay) return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function shortSource(src) {
    if (!src) return "";
    return String(src).replace(/^自动化[:：]\s*/, "").trim();
  }

  function updateBadges() {
    const s = ui.summary || {};
    const total = Number(s.totalBadge || 0);
    const activeTodos = Number(s.openTodos || 0) + Number(s.inProgressTodos || 0);
    const unreadNotices = Number(s.unreadNotices || 0);
    const hasAlert = Number(s.urgentActive || 0) > 0 || unreadNotices > 0;

    if (navBadge) {
      if (total > 0) {
        navBadge.textContent = total > 99 ? "99+" : String(total);
        navBadge.classList.remove("hidden");
        navBadge.classList.toggle("is-alert", hasAlert);
      } else {
        navBadge.classList.add("hidden");
        navBadge.classList.remove("is-alert");
      }
    }
    if (mobileMenuBtn) {
      mobileMenuBtn.classList.toggle("has-todo-alert", hasAlert);
    }
    if (countBadge) {
      const parts = [`${activeTodos} 待办`];
      if (unreadNotices > 0) parts.push(`${unreadNotices} 未读`);
      countBadge.textContent = parts.join(" · ");
    }
  }

  let requestSeq = 0;
  const search = $("todo-search");
  const refresh = $("todo-refresh");
  const errorBox = $("todo-error");
  search.addEventListener("input", () => { render(); bodyEl.scrollTop = 0; });
  refresh.addEventListener("click", () => refreshTodos(false));

  async function refreshTodos(silent = false, allowPopup = false) {
    const seq = ++requestSeq;
    if (!silent) {
      ui.loading = true;
      refresh.disabled = true;
      if (ui.open && ui.mode === "list") render();
    }
    try {
      const data = await apiJson("/hub/api/todos");
      if (seq !== requestSeq) return;
      errorBox.textContent = "";
      const nextItems = Array.isArray(data.items) ? data.items : [];
      if (ui.initialized && allowPopup) {
        for (const it of nextItems) {
          if (!it || !it.id || it.snoozeUntil || ui.knownIds.has(alertKey(it))) continue;
          if (it.kind === "notice" && it.read) continue;
          if (it.kind !== "notice" && it.status === "done") continue;
          notifyNewItem(it);
        }
      }
      for (const it of nextItems) {
        if (it && it.id) ui.knownIds.add(alertKey(it));
      }
      ui.initialized = true;
      ui.items = nextItems;
      reconcileAlerts(nextItems);
      window.dispatchEvent(new Event("link:tasks"));
      ui.summary = data.summary || ui.summary;
      if (data.mail) ui.mail = data.mail;
      updateBadges();
    } catch (err) {
      if (seq !== requestSeq) return;
      errorBox.textContent = `加载失败：${err.message}。${ui.items.length ? "保留上次列表，" : ""}请点刷新重试。`;
    } finally {
      if (seq === requestSeq) {
        ui.loading = false;
        refresh.disabled = false;
        if (ui.open && ui.mode === "list") render();
        revealPending();
      }
    }
  }

  function defaultDraft(kind) {
    const k = kind === "notice" ? "notice" : "todo";
    return {
      kind: k,
      title: "",
      detail: "",
      priority: k === "notice" ? "warn" : "normal",
      dueAt: "",
      tagsText: "",
      note: "",
    };
  }

  function openModal(initialTab) {
    search.value = "";
    ui.open = true;
    ui.mode = "list";
    if (initialTab) {
      ui.tab = initialTab;
    } else if ((ui.summary?.unreadNotices || 0) > 0 && (ui.summary?.openTodos || 0) + (ui.summary?.inProgressTodos || 0) === 0) {
      ui.tab = "notice";
    }
    modal.classList.remove("hidden");
    render();
    refreshTodos(false);
  }

  function closeModal() {
    pendingTarget = null;
    ui.open = false;
    modal.classList.add("hidden");
  }

  function openForm(item) {
    ui.mode = "form";
    if (item) {
      ui.editingId = item.id;
      ui.draft = {
        kind: item.kind || "todo",
        title: item.title || "",
        detail: item.detail || "",
        priority: item.priority || (item.kind === "notice" ? "info" : "normal"),
        dueAt: item.dueAt || "",
        tagsText: Array.isArray(item.tags) ? item.tags.join(", ") : "",
        note: item.note || "",
      };
    } else {
      ui.editingId = "";
      ui.draft = defaultDraft(ui.tab === "notice" ? "notice" : "todo");
    }
    render();
  }

  function renderMailStrip(unreadNoticeCount) {
    const m = ui.mail || {};
    const statusText = m.enabled
      ? `自动同步邮件${m.to ? ` · ${esc(m.to)}` : ""}`
      : "邮件自动推送未启用";
    const errTip = m.lastError ? ` title="${esc(m.lastError)}"` : "";
    return `
      <div class="todo-mail-bar">
        <div class="todo-mail-info"${errTip}>
          <span class="todo-dot ${m.enabled ? (m.lastError ? "warn" : "ok") : "muted"}"></span>
          <span>${statusText}</span>
        </div>
        <div class="todo-mail-actions">
          ${m.enabled ? `<button type="button" class="todo-link-act" data-todo-action="test-mail" ${ui.testingMail ? "disabled" : ""}>${ui.testingMail ? "发送中…" : "测试邮件"}</button>` : ""}
          ${unreadNoticeCount > 0 ? `<button type="button" class="todo-link-act" data-todo-action="mark-all-read">全部已读</button>` : ""}
        </div>
      </div>
    `;
  }

  function mailBadgeHtml(it) {
    if (it.kind !== "notice" || !it.mailStatus) return "";
    if (it.mailStatus === "sent") return `<span class="todo-mail-tag ok">已发邮件</span>`;
    if (it.mailStatus === "pending") return `<span class="todo-mail-tag pending">发邮件中…</span>`;
    if (it.mailStatus === "failed") {
      return `<button type="button" class="todo-mail-tag err" data-todo-action="resend-mail" title="${esc(it.mailError || "点击重试发送邮件")}">邮件失败 · 重发</button>`;
    }
    return "";
  }

  function renderRow(it) {
    const isExpanded = ui.expanded.has(it.id);
    const isNotice = it.kind === "notice";
    const isDone = !isNotice && it.status === "done";
    const isDoing = !isNotice && it.status === "in_progress";
    const timeStr = formatTs(isDone && it.completedAt ? it.completedAt : (it.updatedAt || it.createdAt));
    const src = shortSource(it.source);

    const primarySid = it.originSessionId || it.sessionId || "";
    const subRunSid = (it.originSessionId && it.sessionId && it.sessionId !== it.originSessionId) ? it.sessionId : "";

    // 极简元信息行（纯文本点分隔，不堆砌边框胶囊）
    const metaParts = [];
    if (it.snoozeUntil) metaParts.push("<span>稍后提醒 · " + esc(formatTs(it.snoozeUntil)) + "</span>");
    if (it.dueAt) metaParts.push(`<span class="todo-meta-due">截止 ${esc(it.dueAt)}</span>`);
    if (src) metaParts.push(`<span>${esc(src)}</span>`);
    if (it.tags && it.tags.length && isExpanded) {
      metaParts.push(`<span>${it.tags.map((t) => `#${esc(t)}`).join(" ")}</span>`);
    }
    const mailTag = mailBadgeHtml(it);

    let levelMark = "";
    if (it.priority === "urgent") {
      levelMark = `<span class="todo-level urgent">紧急</span>`;
    } else if (isDoing) {
      levelMark = `<span class="todo-level doing">进行中</span>`;
    }

    const leftControl = isNotice
      ? `<span class="todo-status-dot ${it.read ? "read" : (it.priority === "urgent" ? "urgent" : (it.priority === "warn" ? "warn" : "unread"))}" title="${it.read ? "已读" : "未读"}"></span>`
      : `<button type="button" class="todo-check-btn${isDone ? " checked" : ""}" data-todo-action="toggle-done" title="${isDone ? "重新打开" : "标记完成"}" aria-label="${isDone ? "重新打开" : "标记完成"}">${isDone ? "✓" : ""}</button>`;

    const quickOps = primarySid ? '<button type="button" class="todo-mini-btn primary" data-todo-action="result">查看结果</button>' : isNotice
      ? `
        ${!it.read ? `<button type="button" class="todo-mini-btn primary" data-todo-action="mark-read">已读</button>` : ""}
        <button type="button" class="todo-mini-btn" data-todo-action="ask-ai">交给 AI</button>
      `
      : `
        ${!isDone ? `<button type="button" class="todo-mini-btn" data-todo-action="ask-ai">交给 AI</button>` : ""}
      `;

    const expandedOps = isNotice
      ? `
        ${!it.read ? `<button type="button" class="todo-op-btn primary" data-todo-action="mark-read">标为已读</button>` : ""}
        <button type="button" class="todo-op-btn" data-todo-action="convert">转为待办</button>
        <button type="button" class="todo-op-btn" data-todo-action="ask-ai">交给 AI</button>
        ${primarySid ? `<button type="button" class="todo-op-btn" data-todo-action="jump" data-session-id="${esc(primarySid)}">${it.originSessionId ? "原主对话" : "原对话"}</button>` : ""}
        ${subRunSid ? `<button type="button" class="todo-op-btn" data-todo-action="jump" data-session-id="${esc(subRunSid)}">巡检会话</button>` : ""}
        ${ui.mail?.enabled && it.mailStatus !== "pending" ? `<button type="button" class="todo-op-btn" data-todo-action="resend-mail">${it.mailStatus === "sent" ? "补发邮件" : "发邮件"}</button>` : ""}
        <button type="button" class="todo-op-btn danger" data-todo-action="delete">删除</button>
      `
      : `
        ${!isDone ? `<button type="button" class="todo-op-btn primary" data-todo-action="ask-ai">交给 AI</button>` : ""}
        ${!isDone && !isDoing ? `<button type="button" class="todo-op-btn" data-todo-action="start">开始处理</button>` : ""}
        ${primarySid ? `<button type="button" class="todo-op-btn" data-todo-action="jump" data-session-id="${esc(primarySid)}">${it.originSessionId ? "原主对话" : "原对话"}</button>` : ""}
        <button type="button" class="todo-op-btn" data-todo-action="edit">编辑</button>
        <button type="button" class="todo-op-btn danger" data-todo-action="delete">删除</button>
      `;

    const rowCls = [
      "todo-row",
      isNotice ? "is-notice" : "is-todo",
      isNotice && !it.read ? "is-unread" : "",
      isNotice && it.read ? "is-read" : "",
      isDone ? "is-done" : "",
      isExpanded ? "is-expanded" : "",
    ].filter(Boolean).join(" ");

    return `
      <div class="${rowCls}" data-todo-id="${esc(it.id)}">
        <div class="todo-row-head" data-todo-toggle="${esc(it.id)}">
          <div class="todo-row-left">${leftControl}</div>
          <div class="todo-row-main">
            <div class="todo-row-title-line">
              ${levelMark}
              <span class="todo-row-title">${esc(it.title)}</span>
              <span class="todo-row-time">${esc(timeStr)}</span>
            </div>
            ${!isExpanded && it.detail ? `<div class="todo-row-preview">${esc(it.detail)}</div>` : ""}
            ${(metaParts.length || mailTag) ? `<div class="todo-row-meta">${metaParts.join(`<span class="todo-sep">·</span>`)}${metaParts.length && mailTag ? `<span class="todo-sep">·</span>` : ""}${mailTag}</div>` : ""}
          </div>
          <div class="todo-row-quick">${quickOps}</div>
        </div>
        ${isExpanded ? `
          <div class="todo-row-expand">
            ${it.detail ? `<div class="todo-row-detail">${esc(it.detail)}</div>` : `<div class="todo-row-detail muted">无详细说明</div>`}
            ${it.note ? `<div class="todo-row-note">备注：${esc(it.note)}</div>` : ""}
            ${it.mailStatus === "failed" && it.mailError ? `<div class="todo-row-mail-err">邮件失败原因：${esc(it.mailError)}</div>` : ""}
            <div class="todo-row-ops">
              ${primarySid ? '<button type="button" class="todo-op-btn primary" data-todo-action="result">查看结果</button><button type="button" class="todo-op-btn" data-todo-action="reply">补充指令</button>' : ""}
              ${it.snoozeUntil ? '<button type="button" class="todo-op-btn" data-todo-action="unsnooze">取消稍后提醒</button>' : (!isDone && (!isNotice || !it.read) ? '<button type="button" class="todo-op-btn" data-todo-action="snooze">15 分钟后提醒</button>' : "")}
              ${expandedOps}
            </div>
          </div>
        ` : ""}
      </div>
    `;
  }

  function renderList() {
    const s = ui.summary || {};
    const activeTodoCount = (s.openTodos || 0) + (s.inProgressTodos || 0);
    const unreadNoticeCount = s.unreadNotices || 0;
    const totalNoticeCount = s.totalNotices || 0;
    const doneCount = s.doneTodos || 0;

    const tabsHtml = `
      <div class="todo-toolbar">
        <div class="todo-tabs" role="tablist">
          <button type="button" class="todo-tab${ui.tab === "todo" ? " active" : ""}" data-todo-tab="todo">
            待办 <span class="todo-tab-num">${activeTodoCount}</span>
          </button>
          <button type="button" class="todo-tab${ui.tab === "notice" ? " active" : ""}" data-todo-tab="notice">
            通知 <span class="todo-tab-num${unreadNoticeCount > 0 ? " alert" : ""}">${unreadNoticeCount > 0 ? unreadNoticeCount : totalNoticeCount}</span>
          </button>
          <button type="button" class="todo-tab${ui.tab === "done" ? " active" : ""}" data-todo-tab="done">
            已完成 <span class="todo-tab-num">${doneCount}</span>
          </button>
        </div>
      </div>
      ${ui.tab === "notice" ? renderMailStrip(unreadNoticeCount) : ""}
    `;

    if (ui.loading && !ui.items.length) {
      return tabsHtml + `<div class="todo-empty">加载中…</div>`;
    }

    let list = [];
    if (ui.tab === "todo") {
      list = ui.items.filter((x) => x.kind !== "notice" && x.status !== "done");
    } else if (ui.tab === "notice") {
      list = ui.items.filter((x) => x.kind === "notice");
    } else {
      list = ui.items.filter((x) => x.kind !== "notice" && x.status === "done");
    }

    if (!ui.items.length && errorBox.textContent) return tabsHtml;
    const terms = search.value.toLowerCase().trim().split(/\s+/).filter(Boolean);
    if (terms.length) {
      list = list.filter((it) => {
        const text = [it.title, it.detail, it.note, it.tags].join(" ").toLowerCase();
        return terms.every((word) => text.includes(word));
      });
      if (!list.length) return tabsHtml + '<div class="todo-empty">当前分类没有匹配的事项</div>';
    }
    if (!list.length) {
      const emptyTips = {
        todo: "当前没有待办事项",
        notice: "暂无通知",
        done: "还没有已完成的事项",
      };
      return tabsHtml + `<div class="todo-empty">${emptyTips[ui.tab] || "暂无记录"}</div>`;
    }

    return tabsHtml + `<div class="todo-list">${list.map(renderRow).join("")}</div>`;
  }

  function renderForm() {
    const d = ui.draft || defaultDraft("todo");
    const isNotice = d.kind === "notice";
    const prioOptions = isNotice
      ? [
          { v: "info", label: "一般" },
          { v: "warn", label: "重要" },
          { v: "urgent", label: "紧急" },
        ]
      : [
          { v: "normal", label: "普通" },
          { v: "high", label: "重要" },
          { v: "urgent", label: "紧急" },
        ];

    return `
      <div class="todo-form">
        ${!ui.editingId ? `
        <div class="auto-field">
          <div class="todo-kind-seg">
            <button type="button" class="todo-kind-btn${!isNotice ? " active" : ""}" data-todo-draft-kind="todo">待办事项</button>
            <button type="button" class="todo-kind-btn${isNotice ? " active" : ""}" data-todo-draft-kind="notice">重要通知（自动发邮件）</button>
          </div>
        </div>` : ""}
        <div class="auto-field">
          <label class="auto-label" for="todo-f-title">标题 *</label>
          <input id="todo-f-title" class="auto-input" type="text" maxlength="140" placeholder="${isNotice ? "输入通知主题" : "输入待办内容"}" value="${esc(d.title)}" />
        </div>
        <div class="auto-form-grid">
          <div class="auto-field">
            <label class="auto-label" for="todo-f-priority">${isNotice ? "级别" : "优先级"}</label>
            <select id="todo-f-priority" class="auto-input">
              ${prioOptions.map((o) => `<option value="${o.v}"${d.priority === o.v ? " selected" : ""}>${o.label}</option>`).join("")}
            </select>
          </div>
          ${!isNotice ? `
          <div class="auto-field">
            <label class="auto-label" for="todo-f-due">截止时间</label>
            <input id="todo-f-due" class="auto-input" type="text" placeholder="可选，如 今天 18:00" value="${esc(d.dueAt)}" />
          </div>` : `
          <div class="auto-field">
            <label class="auto-label" for="todo-f-tags">标签</label>
            <input id="todo-f-tags" class="auto-input" type="text" placeholder="可选，逗号分隔" value="${esc(d.tagsText)}" />
          </div>`}
        </div>
        <div class="auto-field">
          <label class="auto-label" for="todo-f-detail">详细说明</label>
          <textarea id="todo-f-detail" class="auto-textarea" rows="4" placeholder="补充上下文、链接或要点…">${esc(d.detail)}</textarea>
        </div>
        ${ui.editingId && !isNotice ? `
        <div class="auto-field">
          <label class="auto-label" for="todo-f-note">备注</label>
          <input id="todo-f-note" class="auto-input" type="text" placeholder="进展或结单说明" value="${esc(d.note)}" />
        </div>` : ""}
      </div>
    `;
  }

  function render() {
    $("todo-tools").classList.toggle("hidden", ui.mode !== "list");
    errorBox.classList.toggle("hidden", ui.mode !== "list" || !errorBox.textContent);
    updateBadges();
    if (ui.mode === "form") {
      if (newBtn) newBtn.classList.add("hidden");
      if (aiSummaryBtn) aiSummaryBtn.classList.add("hidden");
      if (footEl) footEl.classList.remove("hidden");
      if (saveBtn) {
        saveBtn.disabled = ui.saving;
        saveBtn.textContent = ui.saving ? "保存中…" : "保存";
      }
      bodyEl.innerHTML = renderForm();
      const titleInput = $("todo-f-title");
      if (titleInput && !titleInput.value) setTimeout(() => titleInput.focus(), 30);
    } else {
      if (newBtn) newBtn.classList.remove("hidden");
      if (aiSummaryBtn) aiSummaryBtn.classList.remove("hidden");
      if (footEl) footEl.classList.add("hidden");
      bodyEl.innerHTML = renderList();
    }
  }

  function collectDraftFromDom() {
    const d = ui.draft || defaultDraft("todo");
    const titleEl = $("todo-f-title");
    const prioEl = $("todo-f-priority");
    const dueEl = $("todo-f-due");
    const tagsEl = $("todo-f-tags");
    const detailEl = $("todo-f-detail");
    const noteEl = $("todo-f-note");
    if (titleEl) d.title = titleEl.value.trim();
    if (prioEl) d.priority = prioEl.value;
    if (dueEl) d.dueAt = dueEl.value.trim();
    if (tagsEl) d.tagsText = tagsEl.value.trim();
    if (detailEl) d.detail = detailEl.value.trim();
    if (noteEl) d.note = noteEl.value.trim();
    ui.draft = d;
    return d;
  }

  async function saveForm() {
    if (ui.saving) return;
    const d = collectDraftFromDom();
    if (!d.title) {
      toast("请填写标题", "error");
      $("todo-f-title")?.focus();
      return;
    }
    const tags = d.tagsText
      ? d.tagsText.split(/[,，\s]+/).map((x) => x.trim()).filter(Boolean)
      : [];
    ui.saving = true;
    render();
    try {
      const payload = {
        kind: d.kind,
        title: d.title,
        detail: d.detail,
        priority: d.priority,
        dueAt: d.dueAt,
        tags,
        note: d.note,
      };
      if (ui.editingId) {
        await apiJson(`/hub/api/todos/${encodeURIComponent(ui.editingId)}`, {
          method: "PATCH",
          body: JSON.stringify(payload),
        });
        toast("已保存", "success");
      } else {
        payload.source = "手动添加";
        const created = await apiJson("/hub/api/todos", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        if (created?.item?.id) {
          ui.localCreatedIds.add(created.item.id);
          ui.knownIds.add(created.item.id);
        }
        toast(d.kind === "notice" ? "已添加通知（正同步邮件）" : "已添加待办", "success");
        ui.tab = d.kind === "notice" ? "notice" : "todo";
      }
      ui.mode = "list";
      await refreshTodos(true);
      render();
    } catch (err) {
      toast(err.message || "保存失败", "error");
    } finally {
      ui.saving = false;
      if (ui.open) render();
    }
  }

  async function handleItemAction(action, rowEl, btnEl) {
    if (action === "mark-all-read") {
      try {
        await apiJson("/hub/api/todos/mark-all-read", { method: "POST" });
        toast("全部通知已标为已读", "success");
        await refreshTodos(true);
        render();
      } catch (err) {
        toast(err.message || "操作失败", "error");
      }
      return;
    }
    if (action === "test-mail") {
      if (ui.testingMail) return;
      ui.testingMail = true;
      render();
      try {
        const res = await apiJson("/hub/api/todos/mail/test", { method: "POST" });
        if (res.mail) ui.mail = res.mail;
        toast("测试邮件已提交发送，请查收邮箱", "success");
      } catch (err) {
        toast(err.message || "测试邮件发送失败", "error");
        await refreshTodos(true);
      } finally {
        ui.testingMail = false;
        if (ui.open) render();
      }
      return;
    }
    if (action === "jump") {
      const sid = btnEl?.dataset?.sessionId;
      const openFn = bridge()?.openSessionById || bridge()?.selectSession;
      if (sid && openFn) {
        closeModal();
        try {
          if (!await openFn(sid)) throw new Error("无法打开该对话");
          bridge()?.focusComposer?.();
        } catch (err) {
          toast(err?.message || "无法打开该对话（可能已被删除）", "error");
        }
      }
      return;
    }

    const id = rowEl?.dataset?.todoId;
    const item = ui.items.find((x) => x.id === id);
    if (!id || !item) return;

    try {
      if (action === "snooze" || action === "unsnooze") {
        const snoozeUntil = action === "snooze" ? Date.now()+900000 : 0;
        await apiJson("/hub/api/todos/"+encodeURIComponent(id),{method:"PATCH",body:JSON.stringify({snoozeUntil})});
        toast(snoozeUntil ? "15 分钟后再次提醒" : "已取消稍后提醒","success");
        await refreshTodos(true);
      } else if (action === "result" || action === "reply") {
        const sid = action === "result" ? item.sessionId || item.originSessionId : item.originSessionId || item.sessionId;
        if (!sid) throw new Error("此事项没有关联会话");
        closeModal();
        if (!await bridge().openSessionById(sid)) throw new Error("无法打开关联会话，事项已保留");
        if (action === "reply") bridge().focusComposer();
        else $("chat-scroll").scrollTop = $("chat-scroll").scrollHeight;
        if (item.kind === "notice" && !item.read) {
          await apiJson("/hub/api/todos/"+encodeURIComponent(id),{method:"PATCH",body:JSON.stringify({read:true})});
          await refreshTodos(true);
        }
      } else if (action === "toggle-done") {
        const nextStatus = item.status === "done" ? "open" : "done";
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: nextStatus }),
        });
        toast(nextStatus === "done" ? "已完成" : "已重新打开", "success");
        await refreshTodos(true);
        render();
      } else if (action === "start") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "in_progress" }),
        });
        toast("已标为处理中", "info");
        await refreshTodos(true);
        render();
      } else if (action === "mark-read") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ read: true }),
        });
        await refreshTodos(true);
        render();
      } else if (action === "resend-mail") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}/resend-mail`, { method: "POST" });
        toast("已重新触发邮件发送", "info");
        await refreshTodos(true);
        render();
      } else if (action === "convert") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}/convert`, { method: "POST" });
        toast("已转为待办", "success");
        ui.tab = "todo";
        await refreshTodos(true);
        render();
      } else if (action === "edit") {
        openForm(item);
      } else if (action === "delete") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, { method: "DELETE" });
        ui.expanded.delete(id);
        toast("已删除", "success");
        await refreshTodos(true);
        render();
      } else if (action === "ask-ai") {
        const prefix = item.kind === "notice" ? "通知" : "待办";
        const detailPart = item.detail ? `：${item.detail}` : "";
        const duePart = item.dueAt ? `（截止：${item.dueAt}）` : "";
        const finishHint = item.kind === "notice"
          ? `处理完后请通过 link-todo read ${item.id} 标为已读（如还有后续事项可转为待办）。`
          : `处理过程中可先用 link-todo start ${item.id} 标为处理中，完成后用 link-todo done ${item.id} --note "<结果摘要>" 结单。`;
        const prompt = `请帮我处理${prefix}《${item.title}》${duePart}${detailPart}。${finishHint}`;
        const origin = item.originSessionId || item.sessionId;
        const sid = origin || bridge().getCurrentSessionId();
        if (!origin && !await bridge().confirmDialog({
          title:"填入当前对话？", message:"这条事项没有关联会话。处理指令将追加到当前输入框，不会直接发送。", confirmText:"填入"
        })) return;
        closeModal();
        if (origin && !await bridge().openSessionById(sid)) throw new Error("无法打开关联对话，未填入指令");
        if (origin && bridge().hasDraft() && !await bridge().confirmDialog({
          title:"保留原稿并追加处理指令？", message:"当前对话已有草稿。追加后仍由你确认发送。", confirmText:"追加"
        })) return;
        if (bridge().getCurrentSessionId() !== sid) throw new Error("会话已切换，未填入指令");
        window.MeshPilotRDP?.showChat();
        await bridge().fillComposerAndSend(prompt,false);
        toast("已填入指令，请确认后发送","info");
      }
    } catch (err) {
      toast(err.message || "操作失败", "error");
    }
  }

  openBtn.addEventListener("click", () => {
    bridge()?.closeMobileDrawer?.();
    openModal();
  });
  if (closeBtn) closeBtn.addEventListener("click", closeModal);
  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });
  if (newBtn) newBtn.addEventListener("click", () => openForm(null));
  if (cancelBtn) cancelBtn.addEventListener("click", () => { ui.mode = "list"; render(); });
  if (saveBtn) saveBtn.addEventListener("click", saveForm);
  if (aiSummaryBtn) {
    aiSummaryBtn.addEventListener("click", async () => {
      closeModal();
      const prompt = "请用 link-todo list 读取我当前所有未完成的待办事项和未读重要通知，按紧急程度给我清晰梳理一下重点、建议处理顺序，并问我要先处理哪一项（回复里直接说事项主题和要点，不用暴露内部编号）。";
      if (bridge()?.fillComposerAndSend) {
        await bridge().fillComposerAndSend(prompt, true);
      }
    });
  }

  bodyEl.addEventListener("click", (e) => {
    const tabBtn = e.target.closest("[data-todo-tab]");
    if (tabBtn) {
      ui.tab = tabBtn.dataset.todoTab || "todo";
      render();
      return;
    }
    const kindBtn = e.target.closest("[data-todo-draft-kind]");
    if (kindBtn) {
      collectDraftFromDom();
      const nextKind = kindBtn.dataset.todoDraftKind === "notice" ? "notice" : "todo";
      if (ui.draft && ui.draft.kind !== nextKind) {
        ui.draft.kind = nextKind;
        ui.draft.priority = nextKind === "notice" ? "warn" : "normal";
        render();
      }
      return;
    }
    const actBtn = e.target.closest("[data-todo-action]");
    if (actBtn) {
      e.stopPropagation();
      const row = actBtn.closest(".todo-row");
      handleItemAction(actBtn.dataset.todoAction, row, actBtn);
      return;
    }
    const toggleEl = e.target.closest("[data-todo-toggle]");
    if (toggleEl) {
      const id = toggleEl.dataset.todoToggle;
      if (ui.expanded.has(id)) ui.expanded.delete(id);
      else ui.expanded.add(id);
      render();
    }
  });

  window.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !ui.open || e.defaultPrevented || e.isComposing) return;
    if (ui.mode === "form") cancelBtn.click();
    else closeModal();
  });

  function ensureLiveBannerStack() {
    let stack = document.getElementById("todo-live-stack");
    if (!stack) {
      stack = document.createElement("div");
      stack.id = "todo-live-stack";
      stack.className = "todo-live-stack";
      document.body.appendChild(stack);
    }
    return stack;
  }

  let pendingTarget = null;
  function openTodoTarget(tab, itemId, action = "") {
    const targetTab = tab === "notice" ? "notice" : (tab === "done" ? "done" : "todo");
    pendingTarget = itemId ? {itemId,action} : null;
    if (itemId) ui.expanded.add(itemId);
    openModal(targetTab);
  }
  function revealPending() {
    if (!pendingTarget || !ui.open || ui.mode !== "list" || errorBox.textContent) return;
    const {itemId,action} = pendingTarget;
    pendingTarget = null;
    const row = bodyEl.querySelector(`.todo-row[data-todo-id="${CSS.escape(itemId)}"]`);
    if (!row) return toast("该事项已处理或不存在","info");
    if (["result","reply","snooze"].includes(action)) {
      handleItemAction(action,row);
      return;
    }
    row.scrollIntoView({block:"center"});
    row.classList.add("is-flash");
    setTimeout(() => row.classList.remove("is-flash"), 1400);
  }

  function showPopupBanner(item) {
    const stack = ensureLiveBannerStack();
    const isNotice = item.kind === "notice";
    const levelCls = item.priority === "urgent" ? "urgent" : ((item.priority === "warn" || item.priority === "high") ? "warn" : "info");
    const kindLabel = isNotice
      ? (item.priority === "urgent" ? "紧急通知" : (item.priority === "warn" ? "重要提醒" : "新通知"))
      : (item.priority === "urgent" ? "紧急待办" : "新待办");
    const summaryText = (item.detail || (item.dueAt ? `截止 ${item.dueAt}` : "") || shortSource(item.source) || "点击查看详情").trim();

    const el = document.createElement("div");
    el.className = `todo-live-banner level-${levelCls}`;
    el.dataset.itemId = item.id;
    el.innerHTML = `
      <span class="todo-live-dot ${levelCls}"></span>
      <div class="todo-live-body">
        <div class="todo-live-head">
          <span class="todo-live-kind">${esc(kindLabel)}</span>
          <span class="todo-live-title">${esc(item.title || "")}</span>
        </div>
        ${summaryText ? `<div class="todo-live-desc">${esc(summaryText)}</div>` : ""}
        <div class="todo-alert-actions">
          ${item.sessionId || item.originSessionId ? '<button type="button" class="todo-mini-btn primary" data-live="result">查看结果</button><button type="button" class="todo-mini-btn" data-live="reply">补充指令</button>' : '<button type="button" class="todo-mini-btn primary" data-live="">查看详情</button>'}
          <button type="button" class="todo-mini-btn" data-live="snooze">稍后提醒</button>
        </div>
      </div>
      <button type="button" class="todo-live-close" aria-label="关闭">×</button>
    `;

    const dismiss = () => {
      if (!el.parentNode) return;
      el.classList.add("is-leaving");
      setTimeout(() => el.remove(), 180);
    };

    el.addEventListener("click", (ev) => {
      if (ev.target.closest(".todo-live-close")) {
        ev.stopPropagation();
        dismiss();
        return;
      }
      dismiss();
      openTodoTarget(isNotice ? "notice" : "todo", item.id, ev.target.closest("[data-live]")?.dataset.live);
    });

    while (stack.children.length >= 2) {
      stack.firstElementChild?.remove();
    }
    stack.appendChild(el);
    requestAnimationFrame(() => el.classList.add("is-visible"));
    setTimeout(dismiss, item.priority === "urgent" ? 12000 : 7500);
  }

  const systemAlerts = new Map();
  const alertKey = item => item.remindedAt ? item.id + ":" + item.remindedAt : item.id;
  function reconcileAlerts(items) {
    const active = new Set(items.filter(it => !it.snoozeUntil && (it.kind === "notice" ? !it.read : it.status !== "done")).map(it => it.id));
    document.querySelectorAll(".todo-live-banner").forEach(el => { if (!active.has(el.dataset.itemId)) el.remove(); });
    for (const [id,n] of systemAlerts) if (!active.has(id)) n.close();
  }
  function notifyNewItem(item) {
    if (!item?.id || item.snoozeUntil || (item.kind === "notice" ? item.read : item.status === "done")) return;
    const key = alertKey(item);
    if (ui.notifiedIds.has(key) || ui.localCreatedIds.has(key)) return;
    ui.notifiedIds.add(key);
    ui.knownIds.add(key);

    const isNotice = item.kind === "notice";
    const bodyText = (item.detail || (item.dueAt ? `截止 ${item.dueAt}` : "") || shortSource(item.source) || "").trim();

    // 1. Android 原生壳：同步推送给原生系统通知通道（原生侧按 item.id 严格去重，不会重复弹）
    try {
      if (window.AgentHubAndroid?.notifyWork) {
        window.AgentHubAndroid.notifyWork(String(item.id),item.kind,String(item.priority || "normal"),String(item.title || ""),bodyText,
          String(item.remindedAt || 0),Boolean(item.sessionId || item.originSessionId));
      } else if (window.AgentHubAndroid?.notifyTodo && !item.remindedAt) {
        window.AgentHubAndroid.notifyTodo(
          String(item.id),
          isNotice ? "notice" : "todo",
          String(item.priority || "normal"),
          String(item.title || ""),
          bodyText
        );
      }
    } catch {}

    // 2. 应用内顶部可点击消息提示横幅（手机端与桌面端均即时可见）
    showPopupBanner(item);

    // 3. 普通浏览器后台兜底：若已授予系统通知权限，弹出标准 Web Notification
    try {
      if (!window.AgentHubAndroid && typeof Notification !== "undefined" && Notification.permission === "granted" && document.hidden) {
        const prefix = isNotice ? (item.priority === "urgent" ? "[紧急通知] " : "[通知] ") : "[新待办] ";
        const n = new Notification(prefix + (item.title || ""), {
          body: bodyText.slice(0, 140),
          tag: item.id,
        });
        systemAlerts.set(item.id,n);
        n.onclose = () => { if (systemAlerts.get(item.id) === n) systemAlerts.delete(item.id); };
        n.onclick = () => {
          try { window.focus(); } catch {}
          openTodoTarget(isNotice ? "notice" : "todo", item.id);
          n.close();
        };
      }
    } catch {}
  }

  window.MeshPilotTodos = {
    activeItems: () => ui.items.filter(it => !(it.snoozeUntil > Date.now()) && (it.kind === "notice" ? !it.read : it.status !== "done")),
    open(tab, itemId, action) {
      openTodoTarget(tab, itemId, action);
    },
  };

  window.addEventListener("meshpilot:todos-changed", (ev) => {
    const d = ev?.detail || {};
    if (["create","remind"].includes(d.action) && d.item && d.item.id) {
      notifyNewItem(d.item);
    }
    refreshTodos(true, d.action === "create" || d.action === "resume");
  });

  if (window.__pendingOpenTodo && typeof window.__pendingOpenTodo === "object") {
    const pending = window.__pendingOpenTodo;
    window.__pendingOpenTodo = null;
    openTodoTarget(pending.tab, pending.id, pending.action);
  }

  setTimeout(() => refreshTodos(true, false), 400);
})();
