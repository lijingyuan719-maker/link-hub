(() => {
  "use strict";

  // Codex 风格可堆叠悬浮浏览器调试窗（直连目标机真实 Chrome CDP，零扩展共享登录态与 Cookie）
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }

  function getBrowserCapableNodes() {
    const nodes = bridge()?.getNodes?.() || [];
    const list = nodes.filter((n) => n.hasLocalMcp);
    return list.length ? list : [{ id: "mac", name: "Mac" }];
  }

  function pickDefaultNode() {
    const nodes = getBrowserCapableNodes();
    const active = bridge()?.getActiveNodeId?.() || "";
    if (active && nodes.some((n) => n.id === active)) return active;
    const hit = nodes.find((n) => n.online);
    return hit ? hit.id : nodes[0].id;
  }

  function nodeShortLabel(nodeId) {
    const nodes = bridge()?.getNodes?.() || [];
    const hit = nodes.find((n) => n.id === nodeId);
    const raw = (hit && hit.name) || nodeId || "设备";
    return raw.length > 10 ? raw.slice(0, 9) + "…" : raw;
  }

  function shortHost(u) {
    try {
      const parsed = new URL(u);
      return parsed.host || u;
    } catch {
      return (u || "").slice(0, 32);
    }
  }

  const dock = {
    windows: [],        // [{ id, nodeId, pages, pageId, title, url, expanded, live, showInput, showDevTools, devTab, consoleText, networkText, loading, error, blobUrl, inFlight }]
    activeId: null,
    stacked: true,      // true = 堆叠卡片模式（Codex 风格），false = 平铺展开
    minimized: false,
    posX: null,         // 拖拽后的自定义位置（right/bottom 默认右下角）
    posY: null,
    nextSeq: 1,
    pollTimer: null,
  };

  // 创建全局悬浮挂载层
  const root = document.createElement("div");
  root.id = "browser-dock-root";
  root.className = "bdock-root hidden";
  document.body.appendChild(root);

  const openBtn = $("browser-dock-btn");
  const badgeEl = $("browser-dock-badge");

  function syncTopbarBadge() {
    const count = dock.windows.length;
    if (openBtn) openBtn.classList.toggle("active", count > 0 && !dock.minimized);
    if (badgeEl) {
      badgeEl.textContent = String(count);
      badgeEl.classList.toggle("hidden", count === 0);
    }
  }

  async function apiJson(url, opts = {}) {
    const res = await fetch(url, {
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  function getWin(id) {
    return dock.windows.find((w) => w.id === id) || null;
  }

  function activeWin() {
    return getWin(dock.activeId) || dock.windows[dock.windows.length - 1] || null;
  }

  function revokeBlob(w) {
    // 标签或设备变更：失效旧截图、日志和已合并但尚未发出的滚轮操作。
    clearTimeout(w.wheelTimer);
    w.wheelTimer = null;
    w.wheelAccY = 0;
    if (bdTouchScroll?.w === w) bdTouchScroll = null;
    w.inFlight = w.logRequest = w.pageRequest = null;
    w.loading = false;
    w.consoleText = w.networkText = w.error = "";
    if (w && w.blobUrl) {
      try { URL.revokeObjectURL(w.blobUrl); } catch {}
      w.blobUrl = "";
    }
  }

  async function refreshPages(w, keepSelection = true) {
    if (!dock.windows.includes(w)) return;
    const request = w.pageRequest = Symbol();
    w.loading = true;
    w.error = "";
    renderDock();
    try {
      const r = await apiJson(`/hub/api/browser/pages?node=${encodeURIComponent(w.nodeId)}`);
      if (request !== w.pageRequest) return;
      w.pages = Array.isArray(r.pages) ? r.pages : [];
      let chosen = null;
      if (keepSelection && w.pageId) {
        chosen = w.pages.find((p) => p.id === w.pageId) || null;
      }
      if (!chosen) {
        // 多窗堆叠打开时，优先挑一个还没被其他悬浮窗占用的非空白标签页
        const usedIds = new Set(dock.windows.filter((x) => x.id !== w.id && x.nodeId === w.nodeId).map((x) => x.pageId));
        chosen = w.pages.find((p) => p.selected && !usedIds.has(p.id))
          || w.pages.find((p) => !usedIds.has(p.id) && !String(p.url || "").startsWith("chrome://"))
          || w.pages.find((p) => p.selected)
          || w.pages[0]
          || null;
      }
      if (w.pageId !== (chosen?.id || 0)) revokeBlob(w);
      if (chosen) {
        w.pageId = chosen.id;
        w.title = chosen.title || chosen.url || `标签 #${chosen.id}`;
        w.url = chosen.url || "";
      } else {
        w.pageId = 0;
        w.title = "暂无打开标签页";
        w.url = "";
      }
      w.loading = false;
      renderDock();
      if (w.pageId) {
        await refreshFrame(w);
        if (w.showDevTools) refreshDevTools(w);
      }
    } catch (err) {
      if (request !== w.pageRequest) return;
      w.loading = false;
      w.error = err.message || "无法连接桌面 Chrome";
      renderDock();
    }
  }

  async function refreshFrame(w) {
    if (!dock.windows.includes(w) || !w.pageId || w.inFlight) return;
    const request = w.inFlight = Symbol();
    try {
      const q = w.expanded ? 78 : 66;
      const res = await fetch(
        `/hub/api/browser/screenshot?node=${encodeURIComponent(w.nodeId)}&pageId=${w.pageId}&q=${q}&_=${Date.now()}`,
        { credentials: "same-origin" }
      );
      if (!res.ok) {
        const errData = await res.json().catch(() => ({}));
        throw new Error(errData.error || `截图失败 (HTTP ${res.status})`);
      }
      const blob = await res.blob();
      if (request !== w.inFlight) return;
      const nextUrl = URL.createObjectURL(blob);
      const prevUrl = w.blobUrl;
      w.blobUrl = nextUrl;
      w.error = "";
      // 直接更新 DOM 图像避免整卡重绘打断地址栏输入或焦点
      const imgEl = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-viewport-img`);
      if (imgEl) {
        imgEl.src = nextUrl;
        imgEl.classList.remove("hidden");
        const errBox = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-viewport-msg`);
        if (errBox) errBox.classList.add("hidden");
      } else {
        renderDock();
      }
      if (prevUrl) {
        setTimeout(() => { try { URL.revokeObjectURL(prevUrl); } catch {} }, 120);
      }
    } catch (err) {
      if (request !== w.inFlight) return;
      w.error = err.message || "抓屏失败";
      const errBox = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-viewport-msg`);
      if (errBox) {
        errBox.textContent = w.error;
        errBox.classList.remove("hidden");
      }
    } finally {
      if (request === w.inFlight) w.inFlight = null;
    }
  }

  async function refreshDevTools(w) {
    if (!dock.windows.includes(w) || !w.pageId) return;
    const request = w.logRequest = Symbol();
    try {
      const r = await apiJson(`/hub/api/browser/devtools?node=${encodeURIComponent(w.nodeId)}&pageId=${w.pageId}`);
      if (request !== w.logRequest) return;
      w.consoleText = r.consoleText || "(暂无 Console 日志)";
      w.networkText = r.networkText || "(暂无 Network 请求)";
      const pre = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-devtools-body`);
      if (pre) {
        pre.textContent = w.devTab === "network" ? w.networkText : w.consoleText;
      }
    } catch (err) {
      if (request !== w.logRequest) return;
      const pre = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-devtools-body`);
      if (pre) pre.textContent = `加载调试日志失败：${err.message}`;
    }
  }

  function ensurePollTimer() {
    if (dock.pollTimer) {
      clearInterval(dock.pollTimer);
      dock.pollTimer = null;
    }
    if (!dock.windows.length) return;
    dock.pollTimer = setInterval(() => {
      if (document.hidden || dock.minimized || !dock.windows.length || document.body.classList.contains("rdp-active")) return;
      if (dock.stacked) {
        const w = activeWin();
        if (w && w.live && w.pageId && !w.inFlight) refreshFrame(w);
      } else {
        for (const w of dock.windows) {
          if (w.live && w.pageId && !w.inFlight) refreshFrame(w);
        }
      }
    }, 1600);
  }

  function openWindow(nodeId, opts = {}) {
    const nodes = getBrowserCapableNodes();
    const targetNode = (nodeId && nodes.some((n) => n.id === nodeId)) ? nodeId : pickDefaultNode();
    if (dock.windows.length >= 6) {
      toast("最多同时打开 6 个悬浮调试窗", "info");
      return;
    }
    const w = {
      id: `bw_${dock.nextSeq++}`,
      nodeId: targetNode,
      pages: [],
      pageId: opts.pageId || 0,
      title: "正在连接 Chrome...",
      url: opts.url || "",
      expanded: false,
      live: true,
      showInput: false,
      showDevTools: false,
      devTab: "console",
      consoleText: "",
      networkText: "",
      loading: true,
      error: "",
      blobUrl: "",
      inFlight: false,
      wheelTimer: null,
      wheelAccY: 0,
    };
    dock.windows.push(w);
    dock.activeId = w.id;
    dock.minimized = false;
    renderDock();
    ensurePollTimer();
    refreshPages(w, Boolean(w.pageId));
  }

  function closeWindow(id) {
    const idx = dock.windows.findIndex((w) => w.id === id);
    if (idx < 0) return;
    const [removed] = dock.windows.splice(idx, 1);
    revokeBlob(removed);
    if (dock.activeId === id) {
      dock.activeId = dock.windows.length ? dock.windows[dock.windows.length - 1].id : null;
    }
    if (!dock.windows.length) {
      dock.minimized = false;
      dock.posX = null;
      dock.posY = null;
    }
    renderDock();
    ensurePollTimer();
  }

  function focusWindow(id) {
    const w = getWin(id);
    if (!w) return;
    dock.activeId = w.id;
    dock.minimized = false;
    renderDock();
    if (w.pageId) {
      refreshFrame(w);
      if (w.showDevTools) refreshDevTools(w);
    }
  }

  function applyDockPosition() {
    if (dock.posX !== null && dock.posY !== null && window.innerWidth > 768) {
      root.style.left = `${dock.posX}px`;
      root.style.top = `${dock.posY}px`;
      root.style.right = "auto";
      root.style.bottom = "auto";
    } else {
      root.style.left = "";
      root.style.top = "";
      root.style.right = "";
      root.style.bottom = "";
    }
  }

  function renderFullCardHtml(w, isFront) {
    const tabOpts = w.pages.map((p) => {
      const label = (p.title || p.url || `Tab #${p.id}`).slice(0, 34);
      return `<option value="${p.id}" ${p.id === w.pageId ? "selected" : ""}>${esc(label)}</option>`;
    }).join("") || `<option value="0">无可用标签页</option>`;

    const stackCount = dock.windows.length;
    const layoutToggleBtn = stackCount > 1
      ? `<button type="button" class="bdock-ico-btn" data-bd-act="toggle-stack" title="${dock.stacked ? "平铺展开全部窗口" : "切回 Codex 堆叠模式"}">${dock.stacked ? "⊞" : "⊟"}</button>`
      : "";

    return `
      <div class="bdock-card ${w.expanded ? "expanded" : ""} ${isFront ? "front" : ""}" data-wid="${w.id}">
        <div class="bdock-head" data-bd-drag="1">
          <div class="bdock-head-left">
            <span class="bdock-node-pill ${esc(w.nodeId)}" data-bd-act="switch-node" title="点击切换到下一台已接入 Chrome 的设备">${esc(nodeShortLabel(w.nodeId))}</span>
            <select class="bdock-tab-select" data-bd-tab="1" title="切换该电脑 Chrome 已打开的标签页（共享真实登录态）">${tabOpts}</select>
          </div>
          <div class="bdock-head-ops">
            <button type="button" class="bdock-ico-btn" data-bd-act="add-win" title="新增堆叠调试窗">＋</button>
            ${layoutToggleBtn}
            <button type="button" class="bdock-ico-btn" data-bd-act="expand" title="${w.expanded ? "还原小窗" : "放大预览"}">${w.expanded ? "↙" : "⤢"}</button>
            <button type="button" class="bdock-ico-btn" data-bd-act="minimize" title="最小化到右下角">—</button>
            <button type="button" class="bdock-ico-btn danger" data-bd-act="close" title="关闭此调试窗">✕</button>
          </div>
        </div>
        <div class="bdock-nav">
          <button type="button" class="bdock-nav-btn" data-bd-act="back" title="后退">←</button>
          <button type="button" class="bdock-nav-btn" data-bd-act="reload" title="刷新页面并同步最新截图">↻</button>
          <input type="text" class="bdock-url-input" data-bd-url="1" value="${esc(w.url)}" placeholder="输入网址按 Enter 跳转..." />
          <button type="button" class="bdock-nav-btn ${w.live ? "active" : ""}" data-bd-act="toggle-live" title="${w.live ? "暂停实时画面" : "开启实时画面"}">${w.live ? "⏸" : "▶"}</button>
          <button type="button" class="bdock-nav-btn ${w.showInput ? "active" : ""}" data-bd-act="toggle-input" title="发送文字/回车到页面焦点输入框">⌨</button>
          <button type="button" class="bdock-nav-btn ${w.showDevTools ? "active" : ""}" data-bd-act="toggle-devtools" title="展开/收起 Console 与 Network 调试栏">Dev</button>
        </div>
        <div class="bdock-viewport" data-bd-stage="1" title="直接点击画面交互 · 滚轮滚动页面">
          <img class="bdock-viewport-img ${w.blobUrl ? "" : "hidden"}" src="${esc(w.blobUrl)}" alt="Chrome 实时画面" draggable="false" />
          <div class="bdock-viewport-msg ${w.blobUrl && !w.error ? "hidden" : ""}">
            ${esc(w.error || (w.loading ? "正在连接桌面 Chrome（共享真实登录态）..." : "点击刷新获取页面画面"))}
          </div>
        </div>
        ${w.showInput ? `
          <div class="bdock-typebar">
            <input type="text" class="bdock-type-input" data-bd-type-input="1" placeholder="输入内容按 Enter 直接键入目标页面..." />
            <button type="button" class="bdock-type-send" data-bd-act="send-text">发送</button>
            <button type="button" class="bdock-type-key" data-bd-act="send-enter" title="发送 Enter 键">↵</button>
          </div>
        ` : ""}
        ${w.showDevTools ? `
          <div class="bdock-devtools">
            <div class="bdock-devtools-bar">
              <button type="button" class="bdock-dt-tab ${w.devTab === "console" ? "active" : ""}" data-bd-dt="console">Console</button>
              <button type="button" class="bdock-dt-tab ${w.devTab === "network" ? "active" : ""}" data-bd-dt="network">Network</button>
              <button type="button" class="bdock-dt-refresh" data-bd-act="refresh-dt">刷新日志</button>
            </div>
            <pre class="bdock-devtools-body">${esc(w.devTab === "network" ? (w.networkText || "加载中...") : (w.consoleText || "加载中..."))}</pre>
          </div>
        ` : ""}
      </div>
    `;
  }

  function renderDock() {
    syncTopbarBadge();
    if (!dock.windows.length) {
      root.classList.add("hidden");
      root.innerHTML = "";
      return;
    }
    root.classList.remove("hidden");
    root.classList.toggle("is-tiled", !dock.stacked);
    applyDockPosition();

    if (dock.minimized) {
      const front = activeWin();
      root.innerHTML = `
        <div class="bdock-minipill" data-bd-act="restore">
          <span class="dot online"></span>
          <span class="bdock-minipill-title">🌐 调试窗 (${dock.windows.length}) · ${esc((front?.title || "").slice(0, 16))}</span>
          <button type="button" class="bdock-ico-btn" data-bd-act="add-win" title="新增悬浮窗">＋</button>
        </div>
      `;
      return;
    }

    if (dock.stacked) {
      const front = activeWin();
      const others = dock.windows.filter((w) => w.id !== front.id);
      const stackHtml = others.map((w, idx) => {
        const depth = others.length - idx;
        const inset = Math.min(20, depth * 6);
        return `
          <div class="bdock-stack-peek" data-wid="${w.id}" data-bd-act="focus-win" style="margin-left:${inset}px;margin-right:${inset}px;" title="点击切到前台：${esc(w.title)}">
            <span class="bdock-node-pill mini ${w.nodeId}">${esc(nodeShortLabel(w.nodeId))}</span>
            <span class="bdock-stack-title">${esc(w.title)}</span>
            <span class="bdock-stack-host">${esc(shortHost(w.url))}</span>
            <button type="button" class="bdock-ico-btn danger" data-bd-act="close" title="关闭">✕</button>
          </div>
        `;
      }).join("");
      root.innerHTML = `<div class="bdock-stack-wrap">${stackHtml}${renderFullCardHtml(front, true)}</div>`;
    } else {
      root.innerHTML = `<div class="bdock-tile-wrap">${dock.windows.map((w) => renderFullCardHtml(w, w.id === dock.activeId)).join("")}</div>`;
    }
  }

  function showClickRipple(stageEl, clientX, clientY) {
    const rect = stageEl.getBoundingClientRect();
    const dot = document.createElement("span");
    dot.className = "bdock-ripple";
    dot.style.left = `${clientX - rect.left}px`;
    dot.style.top = `${clientY - rect.top}px`;
    stageEl.appendChild(dot);
    setTimeout(() => dot.remove(), 450);
  }

  // 事件委托：全部悬浮窗交互
  root.addEventListener("click", async (e) => {
    const actBtn = e.target.closest("[data-bd-act]");
    const cardEl = e.target.closest("[data-wid]");
    const w = cardEl ? getWin(cardEl.dataset.wid) : activeWin();

    if (actBtn) {
      const act = actBtn.dataset.bdAct;
      e.stopPropagation();
      if (act === "restore") {
        dock.minimized = false;
        renderDock();
        const f = activeWin();
        if (f && f.pageId) refreshFrame(f);
        return;
      }
      if (act === "add-win") {
        const nextNode = (w && dock.windows.length === 1) ? w.nodeId : pickDefaultNode();
        openWindow(nextNode);
        return;
      }
      if (act === "toggle-stack") {
        dock.stacked = !dock.stacked;
        renderDock();
        return;
      }
      if (act === "minimize") {
        dock.minimized = true;
        renderDock();
        return;
      }
      if (!w) return;
      if (act === "focus-win") {
        focusWindow(w.id);
        return;
      }
      if (act === "close") {
        closeWindow(w.id);
        return;
      }
      if (act === "expand") {
        w.expanded = !w.expanded;
        renderDock();
        if (w.pageId) refreshFrame(w);
        return;
      }
      if (act === "switch-node") {
        const list = getBrowserCapableNodes();
        if (list.length < 2) {
          toast("当前仅接入 1 台支持 Chrome 调试的设备", "info");
          return;
        }
        const idx = list.findIndex((n) => n.id === w.nodeId);
        const next = list[(idx + 1) % list.length];
        w.nodeId = next.id;
        w.pageId = 0;
        w.pages = [];
        w.url = "";
        w.title = `正在连接 ${next.name || next.id} Chrome…`;
        revokeBlob(w);
        refreshPages(w, false);
        return;
      }
      if (act === "toggle-live") {
        w.live = !w.live;
        renderDock();
        if (w.live && w.pageId) refreshFrame(w);
        return;
      }
      if (act === "toggle-input") {
        w.showInput = !w.showInput;
        renderDock();
        if (w.showInput) {
          setTimeout(() => root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-type-input`)?.focus(), 20);
        }
        return;
      }
      if (act === "toggle-devtools") {
        w.showDevTools = !w.showDevTools;
        renderDock();
        if (w.showDevTools && w.pageId) refreshDevTools(w);
        return;
      }
      if (act === "refresh-dt") {
        if (w.pageId) refreshDevTools(w);
        return;
      }
      if (act === "back" && w.pageId) {
        try {
          await apiJson("/hub/api/browser/navigate", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, type: "back" }),
          });
          setTimeout(() => refreshPages(w, true), 450);
        } catch (err) { toast(err.message, "error"); }
        return;
      }
      if (act === "reload") {
        if (!w.pageId) {
          refreshPages(w, false);
          return;
        }
        try {
          await apiJson("/hub/api/browser/navigate", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, type: "reload" }),
          });
          setTimeout(() => refreshFrame(w), 500);
          if (w.showDevTools) setTimeout(() => refreshDevTools(w), 700);
        } catch (err) { toast(err.message, "error"); }
        return;
      }
      if (act === "send-text" && w.pageId) {
        const inp = root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-type-input`);
        const text = inp ? inp.value : "";
        if (!text) return;
        try {
          await apiJson("/hub/api/browser/interact", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, action: "type", text }),
          });
          if (inp) inp.value = "";
          setTimeout(() => refreshFrame(w), 260);
        } catch (err) { toast(err.message, "error"); }
        return;
      }
      if (act === "send-enter" && w.pageId) {
        try {
          await apiJson("/hub/api/browser/interact", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, action: "key", key: "Enter" }),
          });
          setTimeout(() => refreshFrame(w), 320);
        } catch (err) { toast(err.message, "error"); }
        return;
      }
    }

    const dtTab = e.target.closest("[data-bd-dt]");
    if (dtTab && w) {
      w.devTab = dtTab.dataset.bdDt;
      renderDock();
      refreshDevTools(w);
      return;
    }

    // 直接点击实时页面截图进行真实 Chrome 交互
    const stageEl = e.target.closest("[data-bd-stage]");
    if (stageEl && w && w.pageId) {
      if (Date.now() - bdTouchLastScrollAt < 350) return;
      const img = stageEl.querySelector(".bdock-viewport-img");
      if (w.error || !img || img.classList.contains("hidden")) {
        refreshFrame(w);
        return;
      }
      const rect = img.getBoundingClientRect();
      if (!rect.width || !rect.height) return;
      const nx = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
      const ny = Math.max(0, Math.min(1, (e.clientY - rect.top) / rect.height));
      showClickRipple(stageEl, e.clientX, e.clientY);
      try {
        const r = await apiJson("/hub/api/browser/interact", {
          method: "POST",
          body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, action: "click", nx, ny }),
        });
        if (r && typeof r.result === "string" && r.result.includes('"isInput":true') && !w.showInput) {
          w.showInput = true;
          renderDock();
          setTimeout(() => root.querySelector(`.bdock-card[data-wid="${w.id}"] .bdock-type-input`)?.focus(), 30);
        }
        setTimeout(() => refreshFrame(w), 280);
      } catch (err) {
        toast(err.message || "页面点击失败", "error");
      }
    }
  });

  // 切换标签页下拉框
  root.addEventListener("change", (e) => {
    const sel = e.target.closest("[data-bd-tab]");
    const cardEl = e.target.closest("[data-wid]");
    if (!sel || !cardEl) return;
    const w = getWin(cardEl.dataset.wid);
    if (!w) return;
    const pid = parseInt(sel.value, 10) || 0;
    const found = w.pages.find((p) => p.id === pid);
    w.pageId = pid;
    if (found) {
      w.title = found.title || found.url || `标签 #${pid}`;
      w.url = found.url || "";
    }
    revokeBlob(w);
    renderDock();
    if (w.pageId) {
      refreshFrame(w);
      if (w.showDevTools) refreshDevTools(w);
    }
  });

  // 地址栏与文字输入栏 Enter 提交
  root.addEventListener("keydown", async (e) => {
    if (e.key !== "Enter" || e.isComposing || e.keyCode === 229) return;
    const cardEl = e.target.closest("[data-wid]");
    if (!cardEl) return;
    const w = getWin(cardEl.dataset.wid);
    if (!w) return;

    if (e.target.matches("[data-bd-url]")) {
      e.preventDefault();
      const targetUrl = e.target.value.trim();
      if (!targetUrl) return;
      try {
        if (!w.pageId) {
          const r = await apiJson("/hub/api/browser/new-page", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, url: targetUrl }),
          });
          w.pages = r.pages || [];
          const last = w.pages[w.pages.length - 1];
          if (last) { w.pageId = last.id; w.title = last.title; w.url = last.url; }
          renderDock();
          setTimeout(() => refreshFrame(w), 600);
        } else {
          await apiJson("/hub/api/browser/navigate", {
            method: "POST",
            body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, type: "url", url: targetUrl }),
          });
          w.url = targetUrl;
          setTimeout(() => refreshPages(w, true), 650);
        }
      } catch (err) { toast(err.message, "error"); }
    } else if (e.target.matches("[data-bd-type-input]") && w.pageId) {
      e.preventDefault();
      const text = e.target.value;
      if (!text) return;
      try {
        await apiJson("/hub/api/browser/interact", {
          method: "POST",
          body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, action: "type", text, submitKey: "Enter" }),
        });
        e.target.value = "";
        setTimeout(() => refreshFrame(w), 320);
      } catch (err) { toast(err.message, "error"); }
    }
  });

  // 鼠标滚轮滚动远程 Chrome 页面（节流合并）
  let bdTouchScroll = null;
  let bdTouchLastScrollAt = 0;

  function queueBrowserScroll(w, nx, ny, dy) {
    if (!w.blobUrl || w.error) return;
    w.wheelAccY += dy;
    if (w.wheelTimer) return;
    w.wheelTimer = setTimeout(async () => {
      const totalDy = w.wheelAccY;
      w.wheelAccY = 0;
      w.wheelTimer = null;
      if (!totalDy || !w.pageId) return;
      try {
        await apiJson("/hub/api/browser/interact", {
          method: "POST",
          body: JSON.stringify({ node: w.nodeId, pageId: w.pageId, action: "scroll", nx, ny, deltaY: totalDy }),
        });
        setTimeout(() => refreshFrame(w), 200);
      } catch {}
    }, 150);
  }

  root.addEventListener("wheel", (e) => {
    const stageEl = e.target.closest("[data-bd-stage]");
    const cardEl = e.target.closest("[data-wid]");
    if (!stageEl || !cardEl) return;
    const w = getWin(cardEl.dataset.wid);
    if (!w || !w.pageId) return;
    e.preventDefault();
    const img = stageEl.querySelector(".bdock-viewport-img");
    const rect = (img && !img.classList.contains("hidden") ? img : stageEl).getBoundingClientRect();
    const nx = Math.max(0, Math.min(1, (e.clientX - rect.left) / Math.max(1, rect.width)));
    const ny = Math.max(0, Math.min(1, (e.clientY - rect.top) / Math.max(1, rect.height)));
    queueBrowserScroll(w, nx, ny, e.deltaY);
  }, { passive: false });

  // 手机端双指滚动远程 Chrome 悬浮调试窗
  root.addEventListener("touchstart", (e) => {
    const stageEl = e.target.closest("[data-bd-stage]");
    const cardEl = e.target.closest("[data-wid]");
    if (!stageEl || !cardEl || e.touches.length !== 2) return;
    const w = getWin(cardEl.dataset.wid);
    if (!w || !w.pageId) return;
    e.preventDefault();
    const [t1, t2] = [e.touches[0], e.touches[1]];
    const midX = (t1.clientX + t2.clientX) / 2;
    const midY = (t1.clientY + t2.clientY) / 2;
    const img = stageEl.querySelector(".bdock-viewport-img");
    const rect = (img && !img.classList.contains("hidden") ? img : stageEl).getBoundingClientRect();
    bdTouchScroll = {
      w,
      ids: [t1.identifier, t2.identifier],
      nx: Math.max(0, Math.min(1, (midX - rect.left) / Math.max(1, rect.width))),
      ny: Math.max(0, Math.min(1, (midY - rect.top) / Math.max(1, rect.height))),
      lastMidY: midY,
    };
  }, { passive: false });

  root.addEventListener("touchmove", (e) => {
    if (!bdTouchScroll || e.touches.length !== 2) return;
    e.preventDefault();
    let t1 = null, t2 = null;
    for (let i = 0; i < e.touches.length; i++) {
      if (e.touches[i].identifier === bdTouchScroll.ids[0]) t1 = e.touches[i];
      else if (e.touches[i].identifier === bdTouchScroll.ids[1]) t2 = e.touches[i];
    }
    if (!t1 || !t2) return;
    const midY = (t1.clientY + t2.clientY) / 2;
    const moveY = Math.max(-90, Math.min(90, midY - bdTouchScroll.lastMidY));
    bdTouchScroll.lastMidY = midY;
    if (Math.abs(moveY) < 1) return;
    const natural = localStorage.getItem("meshpilot_rdp_natural_scroll") !== "0";
    const dir = natural ? -1 : 1;
    bdTouchLastScrollAt = Date.now();
    queueBrowserScroll(bdTouchScroll.w, bdTouchScroll.nx, bdTouchScroll.ny, moveY * dir * 3.0);
  }, { passive: false });

  root.addEventListener("touchend", (e) => {
    if (bdTouchScroll && e.touches.length < 2) {
      bdTouchScroll = null;
    }
  });
  root.addEventListener("touchcancel", () => { bdTouchScroll = null; });

  // 拖拽悬浮窗标题栏自由移动位置
  let dragState = null;
  root.addEventListener("pointerdown", (e) => {
    const head = e.target.closest("[data-bd-drag]");
    if (!head || window.innerWidth <= 768) return;
    if (e.target.closest("button, select, input")) return;
    const rect = root.getBoundingClientRect();
    dragState = { sx: e.clientX, sy: e.clientY, left: rect.left, top: rect.top };
    try { head.setPointerCapture(e.pointerId); } catch {}
    e.preventDefault();
  });
  window.addEventListener("pointermove", (e) => {
    if (!dragState) return;
    const maxX = Math.max(8, window.innerWidth - root.offsetWidth - 8);
    const maxY = Math.max(8, window.innerHeight - root.offsetHeight - 8);
    dock.posX = Math.max(8, Math.min(maxX, Math.round(dragState.left + (e.clientX - dragState.sx))));
    dock.posY = Math.max(8, Math.min(maxY, Math.round(dragState.top + (e.clientY - dragState.sy))));
    applyDockPosition();
  });
  window.addEventListener("pointerup", () => { dragState = null; });

  if (openBtn) {
    openBtn.addEventListener("click", () => {
      if (!dock.windows.length) {
        openWindow(pickDefaultNode());
      } else if (dock.minimized) {
        dock.minimized = false;
        renderDock();
        const f = activeWin();
        if (f && f.pageId) refreshFrame(f);
      } else {
        dock.minimized = true;
        renderDock();
      }
    });
  }

  window.LinkBrowserDock = {
    open: openWindow,
    toggle: () => { if (openBtn) openBtn.click(); },
    closeAll: () => {
      for (const w of dock.windows) revokeBlob(w);
      dock.windows = [];
      dock.activeId = null;
      dock.minimized = false;
      renderDock();
      ensurePollTimer();
    },
  };
})();
