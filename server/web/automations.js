(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const openBtn = $("automations-btn");
  const navBadge = $("automations-count-badge");
  const modal = $("auto-modal");
  const bodyEl = $("auto-body");
  const footEl = $("auto-foot");
  const countBadge = $("auto-count-badge");
  const newBtn = $("auto-new-btn");
  const closeBtn = $("auto-close-btn");
  const cancelBtn = $("auto-form-cancel");
  const saveBtn = $("auto-form-save");
  if (!openBtn || !modal || !bodyEl) return;

  const WEEKDAY_LABELS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];

  const TEMPLATES = [
    {
      name: "每日工作区与待办晨报",
      scheduleKind: "weekly",
      timeOfDay: "09:00",
      weekdays: [1, 2, 3, 4, 5],
      sessionMode: "reuse_session",
      prompt: "检查当前项目目录的 Git 未提交改动、近期变更日志与待办事项，给我一份简洁明了的今日重点清单。",
    },
    {
      name: "定时邮件与消息重点摘要",
      scheduleKind: "weekly",
      timeOfDay: "09:30",
      weekdays: [1, 2, 3, 4, 5],
      sessionMode: "new_session",
      prompt: "帮我查看最近 12 小时内未读的重要邮件或待办通知，按紧急程度汇总成 3~5 条简报，忽略营销与自动抄送噪音。",
    },
    {
      name: "节点与服务健康巡检",
      scheduleKind: "interval",
      intervalMins: 360,
      sessionMode: "reuse_session",
      prompt: "巡检当前目标电脑的关键后台服务、磁盘剩余空间与异常报错日志；全部正常就一句话报平安，发现异常再展开排查建议。",
    },
  ];

  const ui = {
    open: false,
    mode: "list", // list | form
    loading: false,
    saving: false,
    runningId: "",
    tasks: [],
    expandedRuns: new Set(),
    editingId: "",
    draft: null,
  };

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }
  function esc(s) {
    return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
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

  function shortNodeName(nodeId) {
    const nodes = bridge()?.getNodes?.() || [];
    const hit = nodes.find((n) => n.id === nodeId);
    if (hit && hit.name) return hit.name;
    if (nodeId === "mac") return "MacBook Air";
    if (nodeId === "win") return "Windows";
    if (nodeId === "cloud") return "云端 Linux";
    return nodeId || "默认节点";
  }

  function shortDirName(dir) {
    if (!dir) return "默认目录";
    const parts = String(dir).replace(/[\\/]+$/, "").split(/[\\/]/);
    return parts[parts.length - 1] || dir;
  }

  function formatTs(ms) {
    if (!ms) return "—";
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return "—";
    const pad = (n) => String(n).padStart(2, "0");
    const now = new Date();
    const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
    const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1);
    const isTomorrow = d.getFullYear() === tomorrow.getFullYear() && d.getMonth() === tomorrow.getMonth() && d.getDate() === tomorrow.getDate();
    const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    if (sameDay) return `今天 ${hm}`;
    if (isTomorrow) return `明天 ${hm}`;
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`;
  }

  function formatScheduleLabel(t) {
    switch (t.scheduleKind) {
      case "daily":
        return `每天 ${t.timeOfDay || "09:00"}`;
      case "weekly": {
        const w = (t.weekdays || []).slice().sort((a, b) => a - b);
        let dayStr = w.map((x) => WEEKDAY_LABELS[x] || "").filter(Boolean).join("、");
        if (w.join(",") === "1,2,3,4,5") dayStr = "工作日";
        else if (w.join(",") === "0,6") dayStr = "周末";
        else if (w.length === 7) dayStr = "每天";
        return `${dayStr || "每周"} ${t.timeOfDay || "09:00"}`;
      }
      case "interval": {
        const m = Number(t.intervalMins) || 60;
        if (m >= 60 && m % 60 === 0) return `每 ${m / 60} 小时`;
        return `每 ${m} 分钟`;
      }
      case "once":
        return `单次 ${formatTs(t.runAt)}`;
      case "cron":
        return `Cron · ${t.cronExpr || ""}`;
      default:
        return t.scheduleKind || "定时";
    }
  }

  function toDateTimeLocalValue(ms) {
    const d = new Date(ms || (Date.now() + 30 * 60 * 1000));
    const pad = (n) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function syncBadges() {
    const enabledTasks = ui.tasks.filter((t) => t.enabled);
    const enabledCount = enabledTasks.length;
    if (countBadge) countBadge.textContent = `${enabledCount} 条启用 / 共 ${ui.tasks.length} 条`;
    if (navBadge) {
      navBadge.textContent = String(enabledCount);
      navBadge.classList.toggle("hidden", enabledCount === 0);
    }
    // 汇总每个绑定会话当前激活中的自动化任务，交由侧边栏实时渲染时钟状态标记
    const activeBySession = new Map();
    for (const t of enabledTasks) {
      const sid = (t.sessionId || (t.sessionMode === "reuse_session" ? t.lastSessionId : "") || "").trim();
      if (!sid) continue;
      if (!activeBySession.has(sid)) activeBySession.set(sid, []);
      activeBySession.get(sid).push({
        id: t.id,
        name: t.name || "定时自动化",
        nextRunAt: t.nextRunAt || 0,
        schedule: formatScheduleLabel(t),
      });
    }
    bridge()?.setActiveAutomationSessions?.(activeBySession);
  }

  async function loadAutomations(silent = false) {
    if (!silent) {
      ui.loading = true;
      render();
    }
    try {
      const data = await apiJson("/hub/api/automations");
      ui.tasks = Array.isArray(data.automations) ? data.automations : [];
      syncBadges();
    } catch (err) {
      console.error("[automations] 加载或同步失败:", err);
      if (!silent) toast(err.message || "加载自动化列表失败", "error");
    } finally {
      ui.loading = false;
      if (ui.open && (!silent || ui.mode === "list")) render();
    }
  }

  function makeEmptyDraft(prefill = null) {
    const b = bridge();
    const activeNode = b?.getActiveNodeId?.() || "mac";
    const nodes = b?.getNodes?.() || [];
    const nodeCfg = nodes.find((n) => n.id === activeNode) || nodes[0];
    const defaultDir = b?.getActiveProjectDir?.() || nodeCfg?.defaultDir || "";
    const base = {
      name: "",
      enabled: true,
      nodeId: activeNode,
      projectDir: defaultDir,
      modelId: "",
      prompt: "",
      scheduleKind: "daily",
      timeOfDay: "09:00",
      weekdays: [1, 2, 3, 4, 5],
      intervalMins: 60,
      runAtLocal: toDateTimeLocalValue(Date.now() + 30 * 60 * 1000),
      cronExpr: "0 9 * * 1-5",
      sessionMode: "new_session",
    };
    if (prefill) {
      Object.assign(base, prefill);
      if (prefill.runAt) base.runAtLocal = toDateTimeLocalValue(prefill.runAt);
      if (prefill.model && prefill.model.id) base.modelId = prefill.model.id;
    }
    return base;
  }

  function openForm(task = null, template = null) {
    ui.mode = "form";
    ui.editingId = task ? task.id : "";
    ui.draft = makeEmptyDraft(task || template);
    render();
    setTimeout(() => bodyEl.querySelector("#auto-f-name")?.focus(), 30);
  }

  function backToList() {
    ui.mode = "list";
    ui.editingId = "";
    ui.draft = null;
    render();
  }

  function renderList() {
    if (ui.loading && !ui.tasks.length) {
      return `<div class="auto-empty"><div class="auto-empty-sub">正在加载云端自动化任务...</div></div>`;
    }
    if (!ui.tasks.length) {
      const tplHtml = TEMPLATES.map((tp, idx) => `
        <button type="button" class="auto-tpl-card" data-auto-tpl="${idx}">
          <div class="auto-tpl-title">${esc(tp.name)}</div>
          <div class="auto-tpl-meta">${esc(formatScheduleLabel(tp))} · ${tp.sessionMode === "reuse_session" ? "复用上下文" : "每次新会话"}</div>
          <div class="auto-tpl-desc">${esc(tp.prompt)}</div>
        </button>
      `).join("");
      return `
        <div class="auto-empty">
          <div class="auto-empty-icon">⏰</div>
          <div class="auto-empty-title">还没有云端定时自动化</div>
          <div class="auto-empty-sub">云端 24/7 按计划自动唤醒 AI 在指定电脑上干活，执行结果会直接出现在左侧对话列表中。</div>
          <div class="auto-tpl-label">快速套用模板新建：</div>
          <div class="auto-tpl-grid">${tplHtml}</div>
        </div>
      `;
    }

    return `<div class="auto-list">${ui.tasks.map((t) => {
      const isBusy = ui.runningId === t.id || t.lastStatus === "running";
      const statusPill = !t.enabled
        ? `<span class="auto-status paused">已暂停</span>`
        : (t.lastStatus === "error"
          ? `<span class="auto-status err" title="${esc(t.lastError || "")}">上次异常 · 下次 ${esc(formatTs(t.nextRunAt))}</span>`
          : `<span class="auto-status ok">下次 ${esc(formatTs(t.nextRunAt))}</span>`);
      const runsOpen = ui.expandedRuns.has(t.id);
      const runs = Array.isArray(t.recentRuns) ? t.recentRuns : [];
      const runsHtml = runsOpen ? `
        <div class="auto-runs-box">
          ${runs.length ? runs.map((r) => `
            <div class="auto-run-row">
              <span class="auto-run-dot ${r.status === "ok" ? "ok" : (r.status === "error" ? "err" : "run")}"></span>
              <span class="auto-run-time">${esc(formatTs(r.startedAt))}</span>
              <span class="auto-run-trig">${r.trigger === "manual" ? "手动" : "定时"}</span>
              <span class="auto-run-msg" title="${esc(r.error || "")}">${r.status === "error" ? esc(r.error || "执行异常") : "已派发执行"}</span>
              ${r.sessionId ? `<button type="button" class="auto-link-btn" data-auto-open-sess="${esc(r.sessionId)}">查看会话</button>` : ""}
            </div>
          `).join("") : `<div class="auto-run-empty">暂无执行记录，点击「立即运行」可立刻测试</div>`}
        </div>
      ` : "";

      return `
        <div class="auto-card ${t.enabled ? "" : "is-disabled"}" data-auto-id="${esc(t.id)}">
          <div class="auto-card-top">
            <div class="auto-card-title-row">
              <span class="auto-card-name">${esc(t.name)}</span>
              ${statusPill}
            </div>
            <label class="auto-switch" title="${t.enabled ? "点击暂停此任务" : "点击启用此任务"}">
              <input type="checkbox" data-auto-toggle="${esc(t.id)}" ${t.enabled ? "checked" : ""} />
              <span class="auto-switch-track"></span>
            </label>
          </div>
          <div class="auto-card-meta">
            <span class="auto-chip">🖥 ${esc(shortNodeName(t.nodeId))}</span>
            <span class="auto-chip" title="${esc(t.projectDir || "")}">📁 ${esc(shortDirName(t.projectDir))}</span>
            <span class="auto-chip accent">⏱ ${esc(formatScheduleLabel(t))}</span>
            <span class="auto-chip">${t.sessionMode === "reuse_session" ? "💬 复用固定会话" : "🆕 每次新会话"}</span>
            ${t.model && t.model.id ? `<span class="auto-chip">🤖 ${esc(t.model.id)}</span>` : ""}
          </div>
          <div class="auto-card-prompt">${esc(t.prompt)}</div>
          <div class="auto-card-actions">
            <div class="auto-card-actions-left">
              <button type="button" class="auto-act-btn primary" data-auto-run="${esc(t.id)}" ${isBusy ? "disabled" : ""}>${isBusy ? "派发中..." : "▶ 立即运行"}</button>
              ${t.lastSessionId ? `<button type="button" class="auto-act-btn" data-auto-open-sess="${esc(t.lastSessionId)}">💬 最近会话</button>` : ""}
              <button type="button" class="auto-act-btn ${runsOpen ? "active" : ""}" data-auto-runs="${esc(t.id)}">📜 记录 (${runs.length})</button>
            </div>
            <div class="auto-card-actions-right">
              <button type="button" class="auto-act-btn" data-auto-edit="${esc(t.id)}">编辑</button>
              <button type="button" class="auto-act-btn danger" data-auto-del="${esc(t.id)}">删除</button>
            </div>
          </div>
          ${runsHtml}
        </div>
      `;
    }).join("")}</div>`;
  }

  function renderForm() {
    const d = ui.draft || makeEmptyDraft();
    const nodes = bridge()?.getNodes?.() || [
      { id: "mac", name: "MacBook Air", defaultDir: "" },
      { id: "win", name: "Windows", defaultDir: "" },
      { id: "cloud", name: "云端 Linux", defaultDir: "/opt/remote-agent-hub/workspace" },
    ];
    const models = bridge()?.getModels?.() || [];
    const nodeOpts = nodes.map((n) =>
      `<option value="${esc(n.id)}" ${n.id === d.nodeId ? "selected" : ""}>${esc(n.name || n.id)}</option>`
    ).join("");
    const modelOpts = `<option value="">跟随系统默认模型</option>` + models.map((m) =>
      `<option value="${esc(m.id)}" ${m.id === d.modelId ? "selected" : ""}>${esc(m.name || m.id)}</option>`
    ).join("");

    const schedTabs = [
      ["daily", "每天"],
      ["weekly", "每周"],
      ["interval", "按间隔"],
      ["once", "单次"],
      ["cron", "Cron"],
    ].map(([k, lbl]) =>
      `<button type="button" class="auto-seg-btn ${d.scheduleKind === k ? "active" : ""}" data-auto-sched="${k}">${lbl}</button>`
    ).join("");

    let schedDetail = "";
    if (d.scheduleKind === "daily") {
      schedDetail = `
        <div class="auto-inline-row">
          <label class="auto-inline-label">每天触发时间（北京时间）</label>
          <input id="auto-f-time" type="time" class="auto-input auto-time-input" value="${esc(d.timeOfDay || "09:00")}" />
        </div>
      `;
    } else if (d.scheduleKind === "weekly") {
      const sel = new Set(d.weekdays || []);
      const wdHtml = [1, 2, 3, 4, 5, 6, 0].map((wd) =>
        `<button type="button" class="auto-wd-chip ${sel.has(wd) ? "active" : ""}" data-auto-wd="${wd}">${WEEKDAY_LABELS[wd]}</button>`
      ).join("");
      schedDetail = `
        <div class="auto-wd-bar">
          ${wdHtml}
          <button type="button" class="auto-wd-quick" data-auto-wd-preset="work">工作日</button>
          <button type="button" class="auto-wd-quick" data-auto-wd-preset="weekend">周末</button>
        </div>
        <div class="auto-inline-row" style="margin-top:8px;">
          <label class="auto-inline-label">触发时间（北京时间）</label>
          <input id="auto-f-time" type="time" class="auto-input auto-time-input" value="${esc(d.timeOfDay || "09:00")}" />
        </div>
      `;
    } else if (d.scheduleKind === "interval") {
      const curM = Number(d.intervalMins) || 60;
      const presets = [[15, "15 分钟"], [30, "30 分钟"], [60, "1 小时"], [240, "4 小时"], [360, "6 小时"], [720, "12 小时"]];
      schedDetail = `
        <div class="auto-wd-bar">
          ${presets.map(([m, l]) => `<button type="button" class="auto-wd-chip ${curM === m ? "active" : ""}" data-auto-int="${m}">${l}</button>`).join("")}
        </div>
        <div class="auto-inline-row" style="margin-top:8px;">
          <label class="auto-inline-label">自定义间隔（分钟，5 ~ 10080）</label>
          <input id="auto-f-interval" type="number" min="5" max="10080" class="auto-input auto-num-input" value="${curM}" />
        </div>
      `;
    } else if (d.scheduleKind === "once") {
      schedDetail = `
        <div class="auto-inline-row">
          <label class="auto-inline-label">单次触发日期与时间（执行后自动停用）</label>
          <input id="auto-f-runat" type="datetime-local" class="auto-input" value="${esc(d.runAtLocal || toDateTimeLocalValue())}" />
        </div>
      `;
    } else if (d.scheduleKind === "cron") {
      schedDetail = `
        <div class="auto-inline-row">
          <input id="auto-f-cron" type="text" class="auto-input auto-mono" placeholder="分 时 日 月 周，例如 0 9 * * 1-5" value="${esc(d.cronExpr || "0 9 * * 1-5")}" />
        </div>
        <div class="auto-field-hint">标准 5 段 Cron（北京时间）：<code>分(0-59) 时(0-23) 日(1-31) 月(1-12) 周(0-6)</code>，如 <code>*/30 9-18 * * 1-5</code></div>
      `;
    }

    return `
      <div class="auto-form">
        <div class="auto-form-grid">
          <div class="auto-field">
            <label class="auto-label">任务名称</label>
            <input id="auto-f-name" type="text" class="auto-input" placeholder="例如：每日代码与待办巡检" value="${esc(d.name)}" />
          </div>
          <div class="auto-field">
            <label class="auto-label">执行电脑</label>
            <select id="auto-f-node" class="auto-input">${nodeOpts}</select>
          </div>
        </div>

        <div class="auto-form-grid">
          <div class="auto-field">
            <label class="auto-label">目标项目目录</label>
            <input id="auto-f-dir" type="text" class="auto-input auto-mono" placeholder="留空则使用该电脑默认工作目录" value="${esc(d.projectDir)}" />
          </div>
          <div class="auto-field">
            <label class="auto-label">指定模型（可选）</label>
            <select id="auto-f-model" class="auto-input">${modelOpts}</select>
          </div>
        </div>

        <div class="auto-field">
          <label class="auto-label">定时规则</label>
          <div class="auto-seg">${schedTabs}</div>
          <div class="auto-sched-box">${schedDetail}</div>
        </div>

        <div class="auto-field">
          <label class="auto-label">会话模式</label>
          <div class="auto-seg">
            <button type="button" class="auto-seg-btn ${d.sessionMode === "new_session" ? "active" : ""}" data-auto-smode="new_session">🆕 每次新建独立会话</button>
            <button type="button" class="auto-seg-btn ${d.sessionMode === "reuse_session" ? "active" : ""}" data-auto-smode="reuse_session">💬 复用固定会话（保留上次记忆）</button>
          </div>
        </div>

        <div class="auto-field">
          <label class="auto-label">定时执行的 AI 指令（Prompt）</label>
          <textarea id="auto-f-prompt" class="auto-textarea" rows="4" placeholder="写清楚你希望 AI 定时做什么，例如检查代码改动、巡检服务状态、汇总未读邮件并输出简报...">${esc(d.prompt)}</textarea>
        </div>
      </div>
    `;
  }

  function syncDraftFromDom() {
    if (!ui.draft) return;
    const nameEl = bodyEl.querySelector("#auto-f-name");
    const nodeEl = bodyEl.querySelector("#auto-f-node");
    const dirEl = bodyEl.querySelector("#auto-f-dir");
    const modelEl = bodyEl.querySelector("#auto-f-model");
    const promptEl = bodyEl.querySelector("#auto-f-prompt");
    const timeEl = bodyEl.querySelector("#auto-f-time");
    const intEl = bodyEl.querySelector("#auto-f-interval");
    const runAtEl = bodyEl.querySelector("#auto-f-runat");
    const cronEl = bodyEl.querySelector("#auto-f-cron");
    if (nameEl) ui.draft.name = nameEl.value;
    if (nodeEl) ui.draft.nodeId = nodeEl.value;
    if (dirEl) ui.draft.projectDir = dirEl.value;
    if (modelEl) ui.draft.modelId = modelEl.value;
    if (promptEl) ui.draft.prompt = promptEl.value;
    if (timeEl) ui.draft.timeOfDay = timeEl.value;
    if (intEl) ui.draft.intervalMins = parseInt(intEl.value, 10) || 60;
    if (runAtEl) ui.draft.runAtLocal = runAtEl.value;
    if (cronEl) ui.draft.cronExpr = cronEl.value;
  }

  function render() {
    syncBadges();
    const inForm = ui.mode === "form";
    newBtn.classList.toggle("hidden", inForm);
    footEl.classList.toggle("hidden", !inForm);
    saveBtn.disabled = ui.saving;
    saveBtn.textContent = ui.saving ? "保存中..." : (ui.editingId ? "保存修改" : "创建自动化");
    bodyEl.innerHTML = inForm ? renderForm() : renderList();
  }

  function openModal() {
    ui.open = true;
    ui.mode = "list";
    modal.classList.remove("hidden");
    loadAutomations(false);
  }

  function closeModal() {
    ui.open = false;
    modal.classList.add("hidden");
  }

  async function saveForm() {
    syncDraftFromDom();
    const d = ui.draft;
    if (!d) return;
    const payload = {
      name: (d.name || "").trim(),
      enabled: d.enabled !== false,
      nodeId: d.nodeId || "mac",
      projectDir: (d.projectDir || "").trim(),
      prompt: (d.prompt || "").trim(),
      scheduleKind: d.scheduleKind || "daily",
      timeOfDay: d.timeOfDay || "09:00",
      weekdays: Array.isArray(d.weekdays) ? d.weekdays : [],
      intervalMins: Number(d.intervalMins) || 60,
      cronExpr: (d.cronExpr || "").trim(),
      sessionMode: d.sessionMode || "new_session",
    };
    if (d.modelId) {
      const m = (bridge()?.getModels?.() || []).find((x) => x.id === d.modelId);
      payload.model = { providerID: (m && m.providerID) || "agy", id: d.modelId };
    } else if (ui.editingId) {
      payload.clearModel = true;
    }
    if (payload.scheduleKind === "once") {
      const ts = d.runAtLocal ? new Date(d.runAtLocal).getTime() : 0;
      if (!ts || Number.isNaN(ts)) {
        toast("请选择有效的单次触发日期与时间", "warn");
        return;
      }
      payload.runAt = ts;
    }

    ui.saving = true;
    render();
    try {
      if (ui.editingId) {
        await apiJson(`/hub/api/automations/${encodeURIComponent(ui.editingId)}`, {
          method: "PATCH",
          body: JSON.stringify(payload),
        });
        toast("已保存自动化任务", "success");
      } else {
        await apiJson("/hub/api/automations", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        toast("已创建云端自动化任务", "success");
      }
      backToList();
      await loadAutomations(true);
    } catch (err) {
      toast(err.message || "保存失败", "error");
    } finally {
      ui.saving = false;
      render();
    }
  }

  openBtn.addEventListener("click", openModal);
  closeBtn.addEventListener("click", closeModal);
  newBtn.addEventListener("click", () => openForm(null, null));
  cancelBtn.addEventListener("click", backToList);
  saveBtn.addEventListener("click", saveForm);
  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });

  bodyEl.addEventListener("change", async (e) => {
    const toggle = e.target.closest("[data-auto-toggle]");
    if (toggle) {
      const id = toggle.dataset.autoToggle;
      const enabled = toggle.checked;
      try {
        const res = await apiJson(`/hub/api/automations/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ enabled }),
        });
        const idx = ui.tasks.findIndex((t) => t.id === id);
        if (idx >= 0 && res.automation) ui.tasks[idx] = res.automation;
        toast(enabled ? "已启用自动化任务" : "已暂停自动化任务", "info");
        render();
      } catch (err) {
        toggle.checked = !enabled;
        toast(err.message || "切换状态失败", "error");
      }
      return;
    }
    if (e.target.id === "auto-f-node" && ui.draft) {
      const nextNodeId = e.target.value;
      ui.draft.nodeId = nextNodeId;
      const nodes = bridge()?.getNodes?.() || [];
      const hit = nodes.find((n) => n.id === nextNodeId);
      const dirEl = bodyEl.querySelector("#auto-f-dir");
      if (hit && hit.defaultDir && dirEl) {
        dirEl.value = hit.defaultDir;
        ui.draft.projectDir = hit.defaultDir;
      }
    }
  });

  bodyEl.addEventListener("click", async (e) => {
    const tplBtn = e.target.closest("[data-auto-tpl]");
    if (tplBtn) {
      const tp = TEMPLATES[Number(tplBtn.dataset.autoTpl)];
      if (tp) openForm(null, tp);
      return;
    }
    const schedBtn = e.target.closest("[data-auto-sched]");
    if (schedBtn && ui.draft) {
      syncDraftFromDom();
      ui.draft.scheduleKind = schedBtn.dataset.autoSched;
      render();
      return;
    }
    const smodeBtn = e.target.closest("[data-auto-smode]");
    if (smodeBtn && ui.draft) {
      syncDraftFromDom();
      ui.draft.sessionMode = smodeBtn.dataset.autoSmode;
      render();
      return;
    }
    const wdBtn = e.target.closest("[data-auto-wd]");
    if (wdBtn && ui.draft) {
      syncDraftFromDom();
      const wd = Number(wdBtn.dataset.autoWd);
      const set = new Set(ui.draft.weekdays || []);
      if (set.has(wd)) set.delete(wd);
      else set.add(wd);
      ui.draft.weekdays = [...set].sort((a, b) => a - b);
      render();
      return;
    }
    const wdPre = e.target.closest("[data-auto-wd-preset]");
    if (wdPre && ui.draft) {
      syncDraftFromDom();
      ui.draft.weekdays = wdPre.dataset.autoWdPreset === "weekend" ? [0, 6] : [1, 2, 3, 4, 5];
      render();
      return;
    }
    const intBtn = e.target.closest("[data-auto-int]");
    if (intBtn && ui.draft) {
      syncDraftFromDom();
      ui.draft.intervalMins = Number(intBtn.dataset.autoInt) || 60;
      render();
      return;
    }

    const openSess = e.target.closest("[data-auto-open-sess]");
    if (openSess) {
      const sid = openSess.dataset.autoOpenSess;
      closeModal();
      await bridge()?.openSessionById?.(sid);
      return;
    }
    const runsBtn = e.target.closest("[data-auto-runs]");
    if (runsBtn) {
      const id = runsBtn.dataset.autoRuns;
      if (ui.expandedRuns.has(id)) ui.expandedRuns.delete(id);
      else ui.expandedRuns.add(id);
      render();
      return;
    }
    const editBtn = e.target.closest("[data-auto-edit]");
    if (editBtn) {
      const task = ui.tasks.find((t) => t.id === editBtn.dataset.autoEdit);
      if (task) openForm(task, null);
      return;
    }
    const runBtn = e.target.closest("[data-auto-run]");
    if (runBtn) {
      const id = runBtn.dataset.autoRun;
      ui.runningId = id;
      render();
      try {
        const res = await apiJson(`/hub/api/automations/${encodeURIComponent(id)}/run`, { method: "POST" });
        const idx = ui.tasks.findIndex((t) => t.id === id);
        if (idx >= 0 && res.automation) ui.tasks[idx] = res.automation;
        toast("已触发执行，正在跳转到实时会话", "success");
        if (res.sessionId) {
          closeModal();
          await bridge()?.openSessionById?.(res.sessionId);
        }
      } catch (err) {
        toast(err.message || "触发运行失败", "error");
        await loadAutomations(true);
      } finally {
        ui.runningId = "";
        if (ui.open) render();
      }
      return;
    }
    const delBtn = e.target.closest("[data-auto-del]");
    if (delBtn) {
      const id = delBtn.dataset.autoDel;
      const task = ui.tasks.find((t) => t.id === id);
      const ok = bridge()?.confirmDialog
        ? await bridge().confirmDialog({
          title: "删除自动化任务",
          message: `确定删除「${task ? task.name : id}」吗？历史对话会话不会被删除。`,
          confirmText: "删除",
          danger: true,
        })
        : window.confirm("确定删除此自动化任务？");
      if (!ok) return;
      try {
        await apiJson(`/hub/api/automations/${encodeURIComponent(id)}`, { method: "DELETE" });
        ui.tasks = ui.tasks.filter((t) => t.id !== id);
        toast("已删除自动化任务", "info");
        render();
      } catch (err) {
        toast(err.message || "删除失败", "error");
      }
    }
  });

  function trySilentSync() {
    const appView = $("app-view");
    if (appView && !appView.classList.contains("hidden")) {
      loadAutomations(true);
    }
  }

  // 监听云端实时广播事件（含 link-auto CLI 增删改、登录完成、手机端打开侧边栏或切回前台），0ms 刷新角标与时钟图标
  let syncTimer = null;
  window.addEventListener("meshpilot:automations-changed", () => {
    const appView = $("app-view");
    if (!appView || appView.classList.contains("hidden")) return;
    if (syncTimer) clearTimeout(syncTimer);
    syncTimer = setTimeout(() => {
      syncTimer = null;
      loadAutomations(true);
    }, 150);
  });

  // 避免 app.js 的 showApp() 早于本脚本执行导致漏收首次 init 事件：加载完成即刻检查一次 + 延迟兜底检查
  trySilentSync();
  setTimeout(trySilentSync, 1200);
})();
