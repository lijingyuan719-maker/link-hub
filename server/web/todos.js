/*
 * Link Hub 个人待办与重要通知工作台（前端模块）：
 * - 实时同步云端 /hub/api/todos 与 WS/SSE todos.changed 事件，毫秒级刷新侧边栏与移动端角标
 * - 支持 待办事项 / 重要通知 / 已完成 三视图、一键交给 AI 处理、通知一键转待办、跳转来源会话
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
    items: [],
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
    if (sameDay) return `今天 ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function priorityMeta(item) {
    if (item.kind === "notice") {
      if (item.priority === "urgent") return { label: "紧急通知", cls: "urgent" };
      if (item.priority === "warn") return { label: "重要提醒", cls: "high" };
      return { label: "一般通知", cls: "normal" };
    }
    if (item.priority === "urgent") return { label: "紧急", cls: "urgent" };
    if (item.priority === "high") return { label: "重要", cls: "high" };
    return { label: "普通", cls: "normal" };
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
      const parts = [];
      parts.push(`${activeTodos} 条待办`);
      if (unreadNotices > 0) parts.push(`${unreadNotices} 条未读通知`);
      countBadge.textContent = parts.join(" · ");
    }
  }

  async function refreshTodos(silent = false) {
    if (!silent) {
      ui.loading = true;
      if (ui.open && ui.mode === "list") render();
    }
    try {
      const data = await apiJson("/hub/api/todos");
      ui.items = Array.isArray(data.items) ? data.items : [];
      ui.summary = data.summary || ui.summary;
      updateBadges();
    } catch (err) {
      if (!silent) toast(err.message || "加载待办与通知失败", "error");
    } finally {
      ui.loading = false;
      if (ui.open && ui.mode === "list") render();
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

  function renderList() {
    const s = ui.summary || {};
    const activeTodoCount = (s.openTodos || 0) + (s.inProgressTodos || 0);
    const unreadNoticeCount = s.unreadNotices || 0;
    const doneCount = s.doneTodos || 0;

    const tabsHtml = `
      <div class="todo-toolbar">
        <div class="todo-tabs" role="tablist">
          <button type="button" class="todo-tab${ui.tab === "todo" ? " active" : ""}" data-todo-tab="todo">
            待办事项 <span class="todo-tab-num">${activeTodoCount}</span>
          </button>
          <button type="button" class="todo-tab${ui.tab === "notice" ? " active" : ""}" data-todo-tab="notice">
            重要通知 <span class="todo-tab-num${unreadNoticeCount > 0 ? " alert" : ""}">${unreadNoticeCount > 0 ? `${unreadNoticeCount} 未读` : (s.totalNotices || 0)}</span>
          </button>
          <button type="button" class="todo-tab${ui.tab === "done" ? " active" : ""}" data-todo-tab="done">
            已完成 <span class="todo-tab-num">${doneCount}</span>
          </button>
        </div>
        ${ui.tab === "notice" && unreadNoticeCount > 0 ? `<button type="button" class="btn-ghost todo-mark-all-btn" data-todo-action="mark-all-read">全部标已读</button>` : ""}
      </div>
    `;

    if (ui.loading && !ui.items.length) {
      return tabsHtml + `<div class="todo-empty">正在加载待办与通知…</div>`;
    }

    let list = [];
    if (ui.tab === "todo") {
      list = ui.items.filter((x) => x.kind !== "notice" && x.status !== "done");
    } else if (ui.tab === "notice") {
      list = ui.items.filter((x) => x.kind === "notice");
    } else {
      list = ui.items.filter((x) => x.kind !== "notice" && x.status === "done");
    }

    if (!list.length) {
      const emptyTips = {
        todo: "当前没有待处理事项。你可以点击右上角「＋ 新建」，或直接在对话里对 AI 说“帮我记一个待办…”。",
        notice: "暂无重要通知。定时自动化巡检或 AI 发现重要异常时，可通过 link-todo 写入提醒并在此高亮展示。",
        done: "还没有已完成的事项。",
      };
      return tabsHtml + `<div class="todo-empty">${emptyTips[ui.tab] || "暂无记录"}</div>`;
    }

    const cardsHtml = list.map((it) => {
      const pm = priorityMeta(it);
      const tagsHtml = (it.tags || []).map((t) => `<span class="todo-tag">#${esc(t)}</span>`).join("");
      const dueHtml = it.dueAt ? `<span class="todo-meta-chip due">截止 ${esc(it.dueAt)}</span>` : "";
      const srcHtml = it.source ? `<span class="todo-meta-chip">${esc(it.source)}</span>` : "";
      const timeHtml = `<span class="todo-time">${esc(formatTs(it.status === "done" && it.completedAt ? it.completedAt : (it.updatedAt || it.createdAt)))}</span>`;
      // 若该条目由后台自动化子会话产出且存在派发主会话，默认优先导向主会话，避免跳进左侧不可见的临时子会话
      const primarySid = it.originSessionId || it.sessionId || "";
      const subRunSid = (it.originSessionId && it.sessionId && it.sessionId !== it.originSessionId) ? it.sessionId : "";
      const jumpBtn = primarySid
        ? `<button type="button" class="todo-op-btn" data-todo-action="jump" data-session-id="${esc(primarySid)}" title="${it.originSessionId ? "切回派发该任务的主对话继续处理" : "切回产生该条目的原对话继续"}">${it.originSessionId ? "主对话" : "原对话"}</button>`
        : "";
      const originBtn = subRunSid
        ? `<button type="button" class="todo-op-btn" data-todo-action="jump" data-session-id="${esc(subRunSid)}" title="查看本次后台自动化巡检的原始子会话记录">巡检记录</button>`
        : "";

      if (it.kind === "notice") {
        const unreadCls = it.read ? "" : " is-unread";
        return `
          <div class="todo-card notice-card${unreadCls}" data-todo-id="${esc(it.id)}">
            <div class="todo-card-main">
              <div class="todo-card-top">
                <span class="todo-prio ${pm.cls}">${pm.label}</span>
                ${!it.read ? `<span class="todo-unread-pill">未读</span>` : ""}
                <span class="todo-card-title">${esc(it.title)}</span>
              </div>
              ${it.detail ? `<div class="todo-card-detail">${esc(it.detail)}</div>` : ""}
              <div class="todo-card-meta">${srcHtml}${tagsHtml}${timeHtml}</div>
            </div>
            <div class="todo-card-ops">
              ${!it.read ? `<button type="button" class="todo-op-btn primary" data-todo-action="mark-read">标已读</button>` : ""}
              <button type="button" class="todo-op-btn" data-todo-action="convert">转待办</button>
              <button type="button" class="todo-op-btn" data-todo-action="ask-ai">让 AI 处理</button>
              ${jumpBtn}
              ${originBtn}
              <button type="button" class="todo-op-btn danger" data-todo-action="delete">删除</button>
            </div>
          </div>
        `;
      }

      const isDone = it.status === "done";
      const isDoing = it.status === "in_progress";
      return `
        <div class="todo-card${isDone ? " is-done" : ""}${isDoing ? " is-doing" : ""}" data-todo-id="${esc(it.id)}">
          <button type="button" class="todo-check-btn${isDone ? " checked" : ""}" data-todo-action="toggle-done" title="${isDone ? "重新打开" : "标记完成"}" aria-label="${isDone ? "重新打开" : "标记完成"}">
            ${isDone ? "✓" : ""}
          </button>
          <div class="todo-card-main">
            <div class="todo-card-top">
              <span class="todo-prio ${pm.cls}">${pm.label}</span>
              ${isDoing ? `<span class="todo-status-pill">处理中</span>` : ""}
              <span class="todo-card-title">${esc(it.title)}</span>
            </div>
            ${it.detail ? `<div class="todo-card-detail">${esc(it.detail)}</div>` : ""}
            ${it.note ? `<div class="todo-card-note">备注：${esc(it.note)}</div>` : ""}
            <div class="todo-card-meta">${dueHtml}${srcHtml}${tagsHtml}${timeHtml}</div>
          </div>
          <div class="todo-card-ops">
            ${!isDone ? `<button type="button" class="todo-op-btn primary" data-todo-action="ask-ai">交给 AI</button>` : ""}
            ${!isDone && !isDoing ? `<button type="button" class="todo-op-btn" data-todo-action="start">开始</button>` : ""}
            ${jumpBtn}
            ${originBtn}
            <button type="button" class="todo-op-btn" data-todo-action="edit">编辑</button>
            <button type="button" class="todo-op-btn danger" data-todo-action="delete">删除</button>
          </div>
        </div>
      `;
    }).join("");

    return tabsHtml + `<div class="todo-list">${cardsHtml}</div>`;
  }

  function renderForm() {
    const d = ui.draft || defaultDraft("todo");
    const isNotice = d.kind === "notice";
    const prioOptions = isNotice
      ? [
          { v: "info", label: "一般通知" },
          { v: "warn", label: "重要提醒" },
          { v: "urgent", label: "紧急通知" },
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
          <label class="auto-label">记录类型</label>
          <div class="todo-kind-seg">
            <button type="button" class="todo-kind-btn${!isNotice ? " active" : ""}" data-todo-draft-kind="todo">待办事项</button>
            <button type="button" class="todo-kind-btn${isNotice ? " active" : ""}" data-todo-draft-kind="notice">重要通知</button>
          </div>
        </div>` : ""}
        <div class="auto-field">
          <label class="auto-label" for="todo-f-title">${isNotice ? "通知标题" : "待办标题"} *</label>
          <input id="todo-f-title" class="auto-input" type="text" maxlength="140" placeholder="${isNotice ? "例如：BW1000 压测完成，待验收报告" : "例如：核对 910B 压测数据并发邮件给团队"}" value="${esc(d.title)}" />
        </div>
        <div class="auto-form-grid">
          <div class="auto-field">
            <label class="auto-label" for="todo-f-priority">${isNotice ? "通知级别" : "优先级"}</label>
            <select id="todo-f-priority" class="auto-input">
              ${prioOptions.map((o) => `<option value="${o.v}"${d.priority === o.v ? " selected" : ""}>${o.label}</option>`).join("")}
            </select>
          </div>
          ${!isNotice ? `
          <div class="auto-field">
            <label class="auto-label" for="todo-f-due">截止时间（可选）</label>
            <input id="todo-f-due" class="auto-input" type="text" placeholder="如：今天 18:00 / 2026-12-15" value="${esc(d.dueAt)}" />
          </div>` : `
          <div class="auto-field">
            <label class="auto-label" for="todo-f-tags">标签（逗号分隔，可选）</label>
            <input id="todo-f-tags" class="auto-input" type="text" placeholder="如：巡检, 告警" value="${esc(d.tagsText)}" />
          </div>`}
        </div>
        ${!isNotice ? `
        <div class="auto-field">
          <label class="auto-label" for="todo-f-tags">标签（逗号分隔，可选）</label>
          <input id="todo-f-tags" class="auto-input" type="text" placeholder="如：压测, TokenHub, OA" value="${esc(d.tagsText)}" />
        </div>` : ""}
        <div class="auto-field">
          <label class="auto-label" for="todo-f-detail">详细说明 / 交付要点</label>
          <textarea id="todo-f-detail" class="auto-textarea" rows="4" placeholder="补充上下文、服务器地址、涉及文件或预期结果，方便后续交给 AI 一键处理…">${esc(d.detail)}</textarea>
        </div>
        ${ui.editingId && !isNotice ? `
        <div class="auto-field">
          <label class="auto-label" for="todo-f-note">处理备注 / 结单记录</label>
          <input id="todo-f-note" class="auto-input" type="text" placeholder="记录当前进展或完成结果" value="${esc(d.note)}" />
        </div>` : ""}
      </div>
    `;
  }

  function render() {
    updateBadges();
    if (ui.mode === "form") {
      if (newBtn) newBtn.classList.add("hidden");
      if (aiSummaryBtn) aiSummaryBtn.classList.add("hidden");
      if (footEl) footEl.classList.remove("hidden");
      if (saveBtn) {
        saveBtn.disabled = ui.saving;
        saveBtn.textContent = ui.saving ? "保存中…" : (ui.editingId ? "保存修改" : "确认添加");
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
        toast("已更新", "success");
      } else {
        payload.source = "手动添加";
        await apiJson("/hub/api/todos", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        toast(d.kind === "notice" ? "已添加重要通知" : "已添加待办事项", "success");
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

  async function handleItemAction(action, cardEl, btnEl) {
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
    if (action === "jump") {
      const sid = btnEl?.dataset?.sessionId;
      const openFn = bridge()?.openSessionById || bridge()?.selectSession;
      if (sid && openFn) {
        closeModal();
        try {
          await openFn(sid);
          bridge()?.focusComposer?.();
        } catch (err) {
          toast(err?.message || "无法打开该对话（可能已被删除）", "error");
        }
      }
      return;
    }

    const id = cardEl?.dataset?.todoId;
    const item = ui.items.find((x) => x.id === id);
    if (!id || !item) return;

    try {
      if (action === "toggle-done") {
        const nextStatus = item.status === "done" ? "open" : "done";
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: nextStatus }),
        });
        toast(nextStatus === "done" ? "已标记完成" : "已重新打开", "success");
        await refreshTodos(true);
        render();
      } else if (action === "start") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "in_progress" }),
        });
        toast("已标记为处理中", "info");
        await refreshTodos(true);
        render();
      } else if (action === "mark-read") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ read: true }),
        });
        await refreshTodos(true);
        render();
      } else if (action === "convert") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}/convert`, { method: "POST" });
        toast("已转为待办事项并标原通知为已读", "success");
        ui.tab = "todo";
        await refreshTodos(true);
        render();
      } else if (action === "edit") {
        openForm(item);
      } else if (action === "delete") {
        await apiJson(`/hub/api/todos/${encodeURIComponent(id)}`, { method: "DELETE" });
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
        closeModal();
        // 若存在派发主会话则默认切回主会话处理，避免落入左侧看不见的临时巡检子会话；否则切回原对话
        const targetSid = item.originSessionId || item.sessionId || "";
        const openFn = bridge()?.openSessionById || bridge()?.selectSession;
        let switchedToOrigin = false;
        if (targetSid && openFn && bridge()?.getCurrentSessionId?.() !== targetSid) {
          try {
            await openFn(targetSid);
            switchedToOrigin = true;
          } catch {
            // 原会话已不存在时留在当前对话继续，不阻断用户操作
          }
        }
        if (bridge()?.fillComposerAndSend) {
          await bridge().fillComposerAndSend(prompt, false);
          toast(
            switchedToOrigin
              ? (item.originSessionId
                ? "已切回主对话并填入指令，按回车即可继续处理"
                : "已切回原对话并填入指令，按回车即可沿原上下文继续处理")
              : "已将处理指令填入输入框，按回车即可让 AI 开始处理",
            "info"
          );
        }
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
      const card = actBtn.closest(".todo-card");
      handleItemAction(actBtn.dataset.todoAction, card, actBtn);
    }
  });

  window.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && ui.open) closeModal();
  });

  window.addEventListener("meshpilot:todos-changed", () => {
    refreshTodos(true);
  });

  // 首次加载时若已登录则拉取角标
  setTimeout(() => refreshTodos(true), 400);
})();
