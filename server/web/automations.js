/*
 * Link Hub 云端定时自动化管理面板（极简折叠列表版）：
 * - 默认每条仅展示 2 行（状态点 + 标题 + 开关；周期 · 下次时间 · 目标电脑），一屏看清全部任务
 * - 点击条目平滑展开完整指令、执行环境与最近记录，告别长 Prompt 与多行按钮堆叠
 */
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
    expanded: new Set(),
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
    const b = bridge();
    if (b?.getNodeDisplayName) {
      return b.getNodeDisplayName(nodeId);
    }
    const nodes = b?.getNodes?.() || [];
    const hit = nodes.find((n) => n.id === nodeId);
    if (hit && hit.name) return hit.name;
    if (nodeId === "cloud") return "云端";
    return nodeId || "默认设备";
  }

  function shortDirName(dir) {
    if (!dir) return "";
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
        return `Cron ${t.cronExpr || ""}`;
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
    if (countBadge) countBadge.textContent = `${enabledCount} 启用 / 共 ${ui.tasks.length}`;
    if (navBadge) {
      navBadge.textContent = String(enabledCount);
      navBadge.classList.toggle("hidden", enabledCount === 0);
    }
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

  let requestSeq = 0;
  const search = $("auto-search");
  const refresh = $("auto-refresh");
  const errorBox = $("auto-error");
  search.addEventListener("input", () => { render(); bodyEl.scrollTop = 0; });
  refresh.addEventListener("click", () => loadAutomations(false));

  async function loadAutomations(silent = false) {
    const seq = ++requestSeq;
    if (!silent) {
      ui.loading = true;
      refresh.disabled = true;
      render();
    }
    try {
      const data = await apiJson("/hub/api/automations");
      if (seq !== requestSeq) return;
      errorBox.textContent = "";
      ui.tasks = Array.isArray(data.automations) ? data.automations : [];
      syncBadges();
    } catch (err) {
      if (seq !== requestSeq) return;
      errorBox.textContent = `加载失败：${err.message}。${ui.tasks.length ? "保留上次列表，" : ""}请点刷新重试。`;
    } finally {
      if (seq === requestSeq) {
        ui.loading = false;
        refresh.disabled = false;
        if (ui.open && ui.mode === "list") render();
      }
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
      scriptOnly: false,
      scriptCmd: "",
      notifyOn: "output",
      jitterSec: 0,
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

  function runLabel(run) {
    const status = { running: "执行中", ok: "已结束", error: "执行异常", dispatched: "已派发，结果未跟踪" }[run.status] || run.status;
    if (!run.finishedAt || !run.startedAt || run.status === "dispatched") return status;
    const seconds = Math.max(0, (run.finishedAt - run.startedAt) / 1000);
    const duration = seconds < 60 ? `${seconds.toFixed(1)} 秒` : `${Math.floor(seconds / 60)} 分 ${Math.floor(seconds % 60)} 秒`;
    return `${status} · ${duration}`;
  }

  function renderTaskRow(t) {
    const isBusy = ui.runningId === t.id || t.lastStatus === "running";
    const isExpanded = ui.expanded.has(t.id);
    const runs = Array.isArray(t.recentRuns) ? t.recentRuns : [];
    const dirShort = shortDirName(t.projectDir);
    const locLabel = dirShort ? `${shortNodeName(t.nodeId)} / ${dirShort}` : shortNodeName(t.nodeId);

    const dotCls = !t.enabled
      ? "paused"
      : (isBusy ? "run" : (t.lastStatus === "error" ? "err" : "ok"));

    const nextText = !t.enabled
      ? "已暂停"
      : (t.lastStatus === "error"
        ? `上次异常 · 下次 ${formatTs(t.nextRunAt)}`
        : `下次 ${formatTs(t.nextRunAt)}`);

    const inCooldown = Boolean(t.cooldownUntil && t.cooldownUntil > Date.now());
    const precheckSummary = t.scriptOnly
      ? (t.lastPrecheckAt
        ? (t.lastPrecheckStatus === "error"
          ? `纯脚本异常(${formatTs(t.lastPrecheckAt)}): ${t.lastPrecheckNote || "失败"}`
          : `纯脚本0-Token ${formatTs(t.lastPrecheckAt)}`)
        : "纯脚本 0-Token")
      : (t.precheckCmd
        ? (t.lastPrecheckAt
          ? (t.lastPrecheckStatus === "error"
            ? `探针异常(${formatTs(t.lastPrecheckAt)}): ${t.lastPrecheckNote || "失败"}`
            : `0-Token探针 ${formatTs(t.lastPrecheckAt)} · 已省 ${t.precheckSkipCount || 0} 次`)
          : "0-Token探针已启用")
        : "");

    const cooldownSummary = inCooldown
      ? `冷却至 ${formatTs(t.cooldownUntil)}（连败 ${t.consecutiveFailures || 0} 次）`
      : (t.consecutiveFailures > 0 ? `连续失败 ${t.consecutiveFailures} 次` : "");

    const subParts = [
      esc(formatScheduleLabel(t)),
      t.jitterSec > 0 ? esc(`错峰 0~${t.jitterSec}s`) : "",
      `<span class="${t.lastStatus === "error" && t.enabled ? "auto-err-text" : ""}">${esc(nextText)}</span>`,
      esc(locLabel),
      precheckSummary ? `<span class="${t.lastPrecheckStatus === "error" ? "auto-err-text" : ""}">${esc(precheckSummary)}</span>` : "",
      cooldownSummary ? `<span class="auto-err-text">${esc(cooldownSummary)}</span>` : "",
    ].filter(Boolean);

    const detailMeta = [
      `目标：${shortNodeName(t.nodeId)}${t.projectDir ? ` (${t.projectDir})` : ""}`,
      t.scriptOnly ? "纯脚本直投（0-Token 不启动 AI）" : (t.sessionMode === "reuse_session" ? "复用会话" : "每次新会话"),
      t.model && t.model.id && !t.scriptOnly ? `模型：${t.model.id}` : "",
      t.jitterSec > 0 ? `错峰抖动：0~${t.jitterSec} 秒` : "",
      t.scriptOnly
        ? `脚本命令：${t.scriptCmd || t.precheckCmd || "未配置"}`
        : (t.precheckCmd ? `0-Token 探针：${t.lastPrecheckNote || "已配置"}（累计跳过 ${t.precheckSkipCount || 0} 次）` : ""),
      cooldownSummary || "",
    ].filter(Boolean).join(" · ");

    const runsHtml = runs.length
      ? runs.slice(0, 5).map((r) => `
          <div class="auto-run-row">
            <span class="auto-run-dot ${r.status === "ok" ? "ok" : (r.status === "error" ? "err" : "run")}"></span>
            <span class="auto-run-time">${esc(formatTs(r.startedAt))}</span>
            <span class="auto-run-msg" title="${esc(r.error || r.note || "")}">${r.trigger === "manual" ? "手动" : "定时"} · ${esc(runLabel(r))}${r.error ? "：" + esc(r.error) : (r.note ? " · " + esc(r.note) : "")}</span>
            ${r.sessionId ? `<button type="button" class="auto-link-btn" data-auto-open-sess="${esc(r.sessionId)}">查看会话</button>` : ""}
          </div>
        `).join("")
      : `<div class="auto-run-empty">暂无执行记录</div>`;

    return `
      <div class="auto-row${t.enabled ? "" : " is-disabled"}${isExpanded ? " is-expanded" : ""}" data-auto-id="${esc(t.id)}">
        <div class="auto-row-head" data-auto-expand="${esc(t.id)}">
          <span class="auto-dot ${dotCls}" title="${!t.enabled ? "已暂停" : (t.lastStatus === "error" ? esc(t.lastError || "上次异常") : "已启用")}"></span>
          <div class="auto-row-main">
            <div class="auto-row-name">${esc(t.name)}</div>
            <div class="auto-row-sub">${subParts.join(`<span class="todo-sep">·</span>`)}</div>
            ${runs.length ? `<div class="auto-last-run">
              <span class="${runs[0].status === "error" ? "auto-err-text" : ""}">${esc(runLabel(runs[0]))}</span>
              ${runs[0].sessionId ? `<button type="button" class="auto-link-btn" data-auto-open-sess="${esc(runs[0].sessionId)}">查看会话 →</button>` : ""}
            </div>` : ""}
          </div>
          <div class="auto-row-right">
            <button type="button" class="auto-mini-run" data-auto-run="${esc(t.id)}" ${isBusy ? "disabled" : ""}>${isBusy ? "运行中…" : "运行"}</button>
            <label class="auto-switch" title="${t.enabled ? "暂停" : "启用"}">
              <input type="checkbox" data-auto-toggle="${esc(t.id)}" ${t.enabled ? "checked" : ""} />
              <span class="auto-switch-track"></span>
            </label>
          </div>
        </div>
        ${isExpanded ? `
          <div class="auto-row-expand">
            <div class="auto-detail-meta">${esc(detailMeta)}</div>
            <div class="auto-detail-prompt">${esc(t.scriptOnly ? (t.scriptCmd || t.precheckCmd || t.prompt || "") : t.prompt)}</div>
            <div class="auto-runs-box">
              <div class="auto-runs-title">最近记录（${runs.length}）</div>
              ${runsHtml}
            </div>
            <div class="auto-detail-ops">
              <div class="auto-detail-ops-left">
                <button type="button" class="auto-act-btn primary" data-auto-run="${esc(t.id)}" ${isBusy ? "disabled" : ""}>${isBusy ? "执行中…" : "立即运行"}</button>
                ${t.lastSessionId ? `<button type="button" class="auto-act-btn" data-auto-open-sess="${esc(t.lastSessionId)}">最近会话</button>` : ""}
              </div>
              <div class="auto-detail-ops-right">
                <button type="button" class="auto-act-btn" data-auto-edit="${esc(t.id)}">编辑</button>
                <button type="button" class="auto-act-btn danger" data-auto-del="${esc(t.id)}">删除</button>
              </div>
            </div>
          </div>
        ` : ""}
      </div>
    `;
  }

  function renderList() {
    if (ui.loading && !ui.tasks.length) {
      return `<div class="auto-empty"><div class="auto-empty-sub">加载中…</div></div>`;
    }
    if (!ui.tasks.length && errorBox.textContent) return "";
    if (!ui.tasks.length) {
      const tplHtml = TEMPLATES.map((tp, idx) => `
        <button type="button" class="auto-tpl-card" data-auto-tpl="${idx}">
          <div class="auto-tpl-title">${esc(tp.name)}</div>
          <div class="auto-tpl-meta">${esc(formatScheduleLabel(tp))}</div>
        </button>
      `).join("");
      return `
        <div class="auto-empty">
          <div class="auto-empty-title">还没有定时自动化</div>
          <div class="auto-empty-sub">按计划自动在指定电脑上执行任务，点击模板可快速创建：</div>
          <div class="auto-tpl-grid">${tplHtml}</div>
        </div>
      `;
    }

    // 启用中的排前面，已暂停的沉底，扫一眼就能区分主次
    const terms = search.value.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const sorted = ui.tasks.filter((t) => {
      const text = [t.name, t.prompt, t.nodeId, shortNodeName(t.nodeId), t.projectDir, t.model?.id, t.lastError].join(" ").toLowerCase();
      return terms.every((term) => text.includes(term));
    }).sort((a, b) => {
      if (Boolean(a.enabled) !== Boolean(b.enabled)) return a.enabled ? -1 : 1;
      return (a.nextRunAt || Number.MAX_SAFE_INTEGER) - (b.nextRunAt || Number.MAX_SAFE_INTEGER);
    });

    if (!sorted.length) return '<div class="auto-empty">没有匹配的自动化任务</div>';
    return `<div class="auto-list">${sorted.map(renderTaskRow).join("")}</div>`;
  }

  function renderForm() {
    const d = ui.draft || makeEmptyDraft();
    const nodes = bridge()?.getNodes?.() || [
      { id: "mac", name: "MacBook Air", defaultDir: "" },
      { id: "win", name: "Windows", defaultDir: "" },
      { id: "cloud", name: "云端 Linux", defaultDir: "/opt/remote-agent-hub/workspace" },
    ];
    const models = bridge()?.getModels?.() || [];
    const nodeOpts = nodes.map((n) => {
      const label = bridge()?.getNodeDisplayName?.(n.id) || n.name || n.id;
      return `<option value="${esc(n.id)}" ${n.id === d.nodeId ? "selected" : ""}>${esc(label)}</option>`;
    }).join("");
    const modelOpts = `<option value="">默认模型</option>` + models.map((m) =>
      `<option value="${esc(m.id)}" ${m.id === d.modelId ? "selected" : ""}>${esc(m.name || m.id)}</option>`
    ).join("");

    const schedTabs = [
      ["daily", "每天"],
      ["weekly", "每周"],
      ["interval", "间隔"],
      ["once", "单次"],
      ["cron", "Cron"],
    ].map(([k, lbl]) =>
      `<button type="button" class="auto-seg-btn ${d.scheduleKind === k ? "active" : ""}" data-auto-sched="${k}">${lbl}</button>`
    ).join("");

    let schedDetail = "";
    if (d.scheduleKind === "daily") {
      schedDetail = `
        <div class="auto-inline-row">
          <label class="auto-inline-label">触发时间</label>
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
          <label class="auto-inline-label">触发时间</label>
          <input id="auto-f-time" type="time" class="auto-input auto-time-input" value="${esc(d.timeOfDay || "09:00")}" />
        </div>
      `;
    } else if (d.scheduleKind === "interval") {
      const curM = Number(d.intervalMins) || 60;
      const presets = [[15, "15 分钟"], [30, "30 分钟"], [60, "1 小时"], [240, "4 小时"], [360, "6 小时"]];
      schedDetail = `
        <div class="auto-wd-bar">
          ${presets.map(([m, l]) => `<button type="button" class="auto-wd-chip ${curM === m ? "active" : ""}" data-auto-int="${m}">${l}</button>`).join("")}
        </div>
        <div class="auto-inline-row" style="margin-top:8px;">
          <label class="auto-inline-label">自定义分钟（5~10080）</label>
          <input id="auto-f-interval" type="number" min="5" max="10080" class="auto-input auto-num-input" value="${curM}" />
        </div>
      `;
    } else if (d.scheduleKind === "once") {
      schedDetail = `
        <div class="auto-inline-row">
          <label class="auto-inline-label">触发时间（执行后自动停用）</label>
          <input id="auto-f-runat" type="datetime-local" class="auto-input" value="${esc(d.runAtLocal || toDateTimeLocalValue())}" />
        </div>
      `;
    } else if (d.scheduleKind === "cron") {
      schedDetail = `
        <div class="auto-inline-row">
          <input id="auto-f-cron" type="text" class="auto-input auto-mono" placeholder="分 时 日 月 周，如 0 9 * * 1-5" value="${esc(d.cronExpr || "0 9 * * 1-5")}" />
        </div>
      `;
    }

    const envSummary = `${shortNodeName(d.nodeId)}${shortDirName(d.projectDir) ? ` / ${shortDirName(d.projectDir)}` : ""} · ${d.sessionMode === "reuse_session" ? "复用会话" : "每次新会话"}`;

    return `
      <div class="auto-form">
        <div class="auto-field">
          <label class="auto-label">任务名称</label>
          <input id="auto-f-name" type="text" class="auto-input" placeholder="例如：每日重点邮件与待办巡检" value="${esc(d.name)}" />
        </div>

        <div class="auto-field">
          <label class="auto-label">定时规则</label>
          <div class="auto-seg">${schedTabs}</div>
          <div class="auto-sched-box">${schedDetail}</div>
        </div>

        <div class="auto-field">
          <label class="auto-label">执行指令（Prompt）</label>
          <textarea id="auto-f-prompt" class="auto-textarea" rows="5" placeholder="写清楚希望 AI 定时执行的具体任务…">${esc(d.prompt)}</textarea>
        </div>

        <details class="auto-adv-box"${ui.editingId ? " open" : ""}>
          <summary class="auto-adv-summary">执行环境与会话设置（${esc(envSummary)}）</summary>
          <div class="auto-adv-body">
            <div class="auto-form-grid">
              <div class="auto-field">
                <label class="auto-label">执行电脑</label>
                <select id="auto-f-node" class="auto-input">${nodeOpts}</select>
              </div>
              <div class="auto-field">
                <label class="auto-label">模型</label>
                <select id="auto-f-model" class="auto-input">${modelOpts}</select>
              </div>
            </div>
            <div class="auto-field">
              <label class="auto-label">工作目录</label>
              <input id="auto-f-dir" type="text" class="auto-input auto-mono" placeholder="留空使用默认工作目录" value="${esc(d.projectDir)}" />
            </div>
            <div class="auto-field">
              <label class="auto-label">会话模式</label>
              <div class="auto-seg">
                <button type="button" class="auto-seg-btn ${d.sessionMode === "new_session" ? "active" : ""}" data-auto-smode="new_session">每次新会话</button>
                <button type="button" class="auto-seg-btn ${d.sessionMode === "reuse_session" ? "active" : ""}" data-auto-smode="reuse_session">复用固定会话</button>
              </div>
            </div>
            <div class="auto-form-grid">
              <div class="auto-field">
                <label class="auto-label">错峰抖动（秒，0~3600）</label>
                <input id="auto-f-jitter" type="number" min="0" max="3600" class="auto-input auto-num-input" value="${Number(d.jitterSec) || 0}" />
              </div>
              <div class="auto-field">
                <label class="auto-label">纯脚本直投模式</label>
                <label class="auto-inline-row" style="gap:8px;cursor:pointer;padding-top:6px;">
                  <input id="auto-f-script-only" type="checkbox" ${d.scriptOnly ? "checked" : ""} />
                  <span>0-Token 仅运行脚本不拉起 AI</span>
                </label>
              </div>
            </div>
            <div class="auto-field">
              <label class="auto-label">纯脚本命令（启用纯脚本模式时必填）</label>
              <input id="auto-f-script-cmd" type="text" class="auto-input auto-mono" placeholder="例如：python3 /opt/remote-agent-hub/workspace/probes/check.py" value="${esc(d.scriptCmd || "")}" />
            </div>
          </div>
        </details>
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
    const jitterEl = bodyEl.querySelector("#auto-f-jitter");
    const scriptOnlyEl = bodyEl.querySelector("#auto-f-script-only");
    const scriptCmdEl = bodyEl.querySelector("#auto-f-script-cmd");
    if (nameEl) ui.draft.name = nameEl.value;
    if (nodeEl) ui.draft.nodeId = nodeEl.value;
    if (dirEl) ui.draft.projectDir = dirEl.value;
    if (modelEl) ui.draft.modelId = modelEl.value;
    if (promptEl) ui.draft.prompt = promptEl.value;
    if (timeEl) ui.draft.timeOfDay = timeEl.value;
    if (intEl) ui.draft.intervalMins = parseInt(intEl.value, 10) || 60;
    if (runAtEl) ui.draft.runAtLocal = runAtEl.value;
    if (cronEl) ui.draft.cronExpr = cronEl.value;
    if (jitterEl) ui.draft.jitterSec = Math.max(0, Math.min(3600, parseInt(jitterEl.value, 10) || 0));
    if (scriptOnlyEl) ui.draft.scriptOnly = Boolean(scriptOnlyEl.checked);
    if (scriptCmdEl) ui.draft.scriptCmd = scriptCmdEl.value;
  }

  function render() {
    $("auto-tools").classList.toggle("hidden", ui.mode !== "list");
    errorBox.classList.toggle("hidden", ui.mode !== "list" || !errorBox.textContent);
    syncBadges();
    const inForm = ui.mode === "form";
    newBtn.classList.toggle("hidden", inForm);
    footEl.classList.toggle("hidden", !inForm);
    saveBtn.disabled = ui.saving;
    saveBtn.textContent = ui.saving ? "保存中…" : "保存";
    bodyEl.innerHTML = inForm ? renderForm() : renderList();
  }

  function openModal() {
    search.value = "";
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
      scriptOnly: Boolean(d.scriptOnly),
      scriptCmd: (d.scriptCmd || "").trim(),
      jitterSec: Math.max(0, Math.min(3600, Number(d.jitterSec) || 0)),
    };
    if (d.modelId) {
      const m = (bridge()?.getModels?.() || []).find((x) => x.id === d.modelId);
      if (!m) {
        toast("所选模型已不可用，请重新选择", "error");
        return;
      }
      payload.model = { providerID: m.providerID, id: d.modelId };
    } else if (ui.editingId) {
      payload.clearModel = true;
    }
    if (payload.scheduleKind === "once") {
      const ts = d.runAtLocal ? new Date(d.runAtLocal).getTime() : 0;
      if (!ts || Number.isNaN(ts)) {
        toast("请选择有效的触发时间", "warn");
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
        toast("已保存", "success");
      } else {
        await apiJson("/hub/api/automations", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        toast("已创建自动化", "success");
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

  openBtn.addEventListener("click", () => {
    bridge()?.closeMobileDrawer?.();
    openModal();
  });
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
        toast(enabled ? "已启用" : "已暂停", "info");
        render();
      } catch (err) {
        toggle.checked = !enabled;
        toast(err.message || "切换失败", "error");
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
    // 开关和顶部运行按钮不触发整行展开
    if (e.target.closest(".auto-switch")) {
      e.stopPropagation();
      return;
    }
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
      e.stopPropagation();
      const sid = openSess.dataset.autoOpenSess;
      closeModal();
      await bridge()?.openSessionById?.(sid);
      return;
    }
    const editBtn = e.target.closest("[data-auto-edit]");
    if (editBtn) {
      e.stopPropagation();
      const task = ui.tasks.find((t) => t.id === editBtn.dataset.autoEdit);
      if (task) openForm(task, null);
      return;
    }
    const runBtn = e.target.closest("[data-auto-run]");
    if (runBtn) {
      e.stopPropagation();
      const id = runBtn.dataset.autoRun;
      ui.runningId = id;
      render();
      try {
        const res = await apiJson(`/hub/api/automations/${encodeURIComponent(id)}/run`, { method: "POST" });
        const idx = ui.tasks.findIndex((t) => t.id === id);
        if (idx >= 0 && res.automation) ui.tasks[idx] = res.automation;
        if (res.sessionId) {
          toast("已触发运行", "success");
          closeModal();
          await bridge()?.openSessionById?.(res.sessionId);
        } else if (res.automation && res.automation.scriptOnly) {
          toast(`纯脚本执行完成：${res.automation.lastPrecheckNote || "成功"}`, "success");
        } else if (res.automation && res.automation.lastPrecheckStatus === "idle") {
          toast(`探针核验无新事件，已 0-Token 跳过（${res.automation.lastPrecheckNote || "空闲"}）`, "info");
        } else {
          toast("已执行探针检查", "info");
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
      e.stopPropagation();
      const id = delBtn.dataset.autoDel;
      const task = ui.tasks.find((t) => t.id === id);
      const ok = bridge()?.confirmDialog
        ? await bridge().confirmDialog({
          title: "删除自动化",
          message: `确定删除「${task ? task.name : id}」吗？历史会话不会被删除。`,
          confirmText: "删除",
          danger: true,
        })
        : window.confirm("确定删除此自动化任务？");
      if (!ok) return;
      try {
        await apiJson(`/hub/api/automations/${encodeURIComponent(id)}`, { method: "DELETE" });
        ui.tasks = ui.tasks.filter((t) => t.id !== id);
        ui.expanded.delete(id);
        toast("已删除", "info");
        render();
      } catch (err) {
        toast(err.message || "删除失败", "error");
      }
      return;
    }
    const expBtn = e.target.closest("[data-auto-expand]");
    if (expBtn) {
      const id = expBtn.dataset.autoExpand;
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

  function trySilentSync() {
    const appView = $("app-view");
    if (appView && !appView.classList.contains("hidden")) {
      loadAutomations(true);
    }
  }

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

  trySilentSync();
  setTimeout(trySilentSync, 1200);
})();
