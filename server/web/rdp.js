(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  const overlay = $("rdp-overlay");
  if (!overlay) return;

  const openBtn = $("rdp-open-btn");
  const closeBtn = $("rdp-close-btn");
  const deviceBtn = $("rdp-device-btn");
  const deviceLabel = $("rdp-device-label");
  const devicePopover = $("rdp-device-popover");
  const deviceList = $("rdp-device-list");
  const displaySection = $("rdp-display-section");
  const displayList = $("rdp-display-list");
  const detailStats = $("rdp-detail-stats");

  const clipBtn = $("rdp-clip-btn");
  const clipPopover = $("rdp-clip-popover");
  const clipClose = $("rdp-clip-close");
  const clipTextarea = $("rdp-clip-textarea");
  const clipPullBtn = $("rdp-clip-pull");
  const clipPushBtn = $("rdp-clip-push");
  const clipPasteBtn = $("rdp-clip-paste");

  const signalDot = $("rdp-signal-dot");
  const miniDot = $("rdp-mini-dot");
  const miniPill = $("rdp-mini-pill");
  const miniText = $("rdp-mini-text");
  const statsEl = $("rdp-stats");

  const pauseBtn = $("rdp-pause-btn");
  const scaleBtn = $("rdp-scale-btn");
  const snapAiBtn = $("rdp-snap-ai-btn");
  const fullscreenBtn = $("rdp-fullscreen-btn");
  const collapseBtn = $("rdp-collapse-btn");

  const stage = $("rdp-stage");
  const viewport = $("rdp-viewport");
  const canvas = $("rdp-canvas");
  const ctx = canvas.getContext("2d", { alpha: false });
  const virtualCursor = $("rdp-virtual-cursor");
  const resetZoomBtn = $("rdp-reset-zoom-btn");
  const statusCard = $("rdp-status-card");
  const statusSpinner = $("rdp-status-spinner");
  const statusTitle = $("rdp-status-title");
  const statusDesc = $("rdp-status-desc");
  const statusActions = $("rdp-status-actions");
  const retryBtn = $("rdp-retry-btn");

  const textBar = $("rdp-text-bar");
  const textInput = $("rdp-text-input");
  const textSendBtn = $("rdp-text-send-btn");
  const textEnterBtn = $("rdp-text-enter-btn");
  const textCloseBtn = $("rdp-text-close-btn");
  const kbdToggleBtn = $("rdp-kbd-toggle-btn");
  const rightClickBtn = $("rdp-right-click-btn");
  const hotkeyToggleBtn = $("rdp-hotkey-toggle-btn");
  const hotkeyPanel = $("rdp-hotkey-panel");
  const hkEdit = $("rdp-hk-edit");
  const hkNav = $("rdp-hk-nav");
  const hkSys = $("rdp-hk-sys");
  const quickKeys = $("rdp-quick-keys");

  const state = {
    open: false,
    ws: null,
    nodeId: "",
    nodeName: "",
    targetOs: "windows",
    display: 0,
    displays: [],
    preset: localStorage.getItem("meshpilot_rdp_preset") || "balanced",
    paused: false,
    autoPausedByHide: false,
    hudCollapsed: false,
    scaleNative: false,
    hasFrame: false,
    streamW: 0,
    streamH: 0,
    // 流量与帧率统计
    totalBytes: 0,
    windowBytes: 0,
    windowFrames: 0,
    statsTimer: null,
    // 缩放与平移
    zoom: 1,
    panX: 0,
    panY: 0,
    // 手机触控模式：direct | trackpad
    touchMode: localStorage.getItem("meshpilot_rdp_touch") || "direct",
    rightClickArmed: false,
    cursorX: 0.5,
    cursorY: 0.5,
    // 节流状态
    lastMoveAt: 0,
    wheelAccX: 0,
    wheelAccY: 0,
    wheelTimer: null,
    wheelLastNx: 0.5,
    wheelLastNy: 0.5,
    decodeChain: Promise.resolve(),
  };

  function bridge() {
    return window.MeshPilotBridge || null;
  }

  function toast(msg, type = "info") {
    const b = bridge();
    if (b && b.showToast) b.showToast(msg, type);
  }

  function clamp(v, lo, hi) {
    return Math.max(lo, Math.min(hi, v));
  }

  function esc(s) {
    return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  function formatBytes(bytes) {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  }

  function setSignalState(mode) {
    for (const el of [signalDot, miniDot]) {
      if (!el) continue;
      el.classList.remove("live", "idle", "paused", "error");
      if (mode) el.classList.add(mode);
    }
  }

  function getRdpCapableNodes() {
    const b = bridge();
    const all = b ? (b.getNodes() || []) : [];
    return all.filter((n) => n.supportsRdp);
  }

  function pickDefaultNodeId(preferred) {
    const nodes = getRdpCapableNodes();
    if (preferred && nodes.some((n) => n.id === preferred)) return preferred;
    const b = bridge();
    const active = b ? b.getActiveNodeId() : "";
    if (active && nodes.some((n) => n.id === active)) return active;
    const rdpReady = nodes.find((n) => n.rdpOnline);
    if (rdpReady) return rdpReady.id;
    const online = nodes.find((n) => n.online);
    if (online) return online.id;
    return nodes[0] ? nodes[0].id : "win";
  }

  function closePopovers() {
    devicePopover.classList.add("hidden");
    clipPopover.classList.add("hidden");
  }

  function syncDeviceUI() {
    const nodes = getRdpCapableNodes();
    const cur = nodes.find((n) => n.id === state.nodeId);
    deviceLabel.textContent = cur ? (cur.name || cur.id) : (state.nodeName || state.nodeId || "远程设备");

    deviceList.innerHTML = nodes.map((n) => {
      const act = n.id === state.nodeId ? "active" : "";
      const st = n.rdpOnline ? "桌面就绪" : (n.online ? "隧道待连" : "离线");
      const dotCls = n.rdpOnline ? "live" : (n.online ? "paused" : "error");
      return `
        <button type="button" class="rdp-pop-item ${act}" data-rdp-pick-node="${esc(n.id)}">
          <span style="display:inline-flex;align-items:center;gap:8px;">
            <span class="rdp-signal-dot ${dotCls}"></span>
            <span>${esc(n.name || n.id)}</span>
          </span>
          <span class="rdp-pop-item-sub">${st}</span>
        </button>
      `;
    }).join("");

    if (state.displays && state.displays.length > 1) {
      displaySection.classList.remove("hidden");
      displayList.innerHTML = state.displays.map((d) => {
        const act = d.id === state.display ? "active" : "";
        return `
          <button type="button" class="rdp-pop-item ${act}" data-rdp-pick-display="${d.id}">
            <span>${esc(d.name || `显示器 ${d.id + 1}`)}</span>
            <span class="rdp-pop-item-sub">${d.primary ? "主屏" : "扩展"}</span>
          </button>
        `;
      }).join("");
    } else {
      displaySection.classList.add("hidden");
    }
  }

  function syncPresetButtons() {
    overlay.querySelectorAll("[data-rdp-preset]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpPreset === state.preset);
    });
  }

  function syncPauseUI() {
    const pIcon = pauseBtn.querySelector(".rdp-ico-pause");
    const rIcon = pauseBtn.querySelector(".rdp-ico-play");
    pauseBtn.classList.toggle("active", state.paused);
    if (pIcon) pIcon.classList.toggle("hidden", state.paused);
    if (rIcon) rIcon.classList.toggle("hidden", !state.paused);
  }

  function syncHudCollapseUI() {
    overlay.classList.toggle("hud-collapsed", state.hudCollapsed);
    miniPill.classList.toggle("hidden", !state.hudCollapsed);
    if (state.hudCollapsed) {
      closePopovers();
      hotkeyPanel.classList.add("hidden");
      hotkeyToggleBtn.classList.remove("active");
    }
  }

  function syncTouchModeUI() {
    overlay.querySelectorAll("[data-rdp-touch]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpTouch === state.touchMode);
    });
    if (state.touchMode === "trackpad" && state.hasFrame) {
      virtualCursor.classList.remove("hidden");
      updateVirtualCursorPos();
    } else {
      virtualCursor.classList.add("hidden");
    }
    rightClickBtn.classList.toggle("armed", state.rightClickArmed);
  }

  function renderHotkeys() {
    const isMac = state.targetOs === "macos";
    const mod = isMac ? "cmd" : "ctrl";
    const modL = isMac ? "⌘" : "Ctrl";

    const editItems = [
      { label: "Esc", kind: "combo", keys: ["esc"] },
      { label: "Tab", kind: "combo", keys: ["tab"] },
      { label: "回车", kind: "combo", keys: ["enter"] },
      { label: "退格", kind: "combo", keys: ["backspace"] },
      { label: `${modL}+C`, kind: "combo", keys: [mod, "c"] },
      { label: `${modL}+V`, kind: "combo", keys: [mod, "v"] },
      { label: `${modL}+Z`, kind: "combo", keys: [mod, "z"] },
      { label: `${modL}+A`, kind: "combo", keys: [mod, "a"] },
    ];
    const navItems = [
      { label: "↑", kind: "combo", keys: ["up"] },
      { label: "↓", kind: "combo", keys: ["down"] },
      { label: "←", kind: "combo", keys: ["left"] },
      { label: "→", kind: "combo", keys: ["right"] },
      { label: isMac ? "⌘+Tab" : "Alt+Tab", kind: "combo", keys: [isMac ? "cmd" : "alt", "tab"] },
      { label: isMac ? "聚焦搜索" : "Win 键", kind: "combo", keys: isMac ? ["cmd", "space"] : ["win"] },
      { label: "F5", kind: "combo", keys: ["f5"] },
      { label: "F11", kind: "combo", keys: ["f11"] },
    ];
    const sysItems = [
      { label: "显示桌面", kind: "system", action: "desktop" },
      { label: isMac ? "强制退出" : "任务管理器", kind: "system", action: "taskmgr" },
      { label: "锁定屏幕", kind: "system", action: "lock", danger: true },
    ];
    const pinnedQuick = [
      { label: "Esc", kind: "combo", keys: ["esc"] },
      { label: `${modL}+C`, kind: "combo", keys: [mod, "c"] },
      { label: `${modL}+V`, kind: "combo", keys: [mod, "v"] },
      { label: isMac ? "⌘+Tab" : "Alt+Tab", kind: "combo", keys: [isMac ? "cmd" : "alt", "tab"] },
    ];

    const renderGroup = (el, items) => {
      el.innerHTML = items.map((it, idx) =>
        `<button type="button" class="rdp-key-btn ${it.danger ? "danger" : ""}" data-hk-idx="${idx}">${esc(it.label)}</button>`
      ).join("");
      el._items = items;
    };

    renderGroup(hkEdit, editItems);
    renderGroup(hkNav, navItems);
    renderGroup(hkSys, sysItems);
    renderGroup(quickKeys, pinnedQuick);
  }

  function showStatus(title, desc, opts = {}) {
    statusTitle.textContent = title;
    statusDesc.textContent = desc || "";
    statusSpinner.classList.toggle("hidden", !opts.loading);
    statusActions.classList.toggle("hidden", !opts.retry);
    statusCard.classList.remove("hidden");
  }

  function hideStatus() {
    statusCard.classList.add("hidden");
  }

  function applyViewportTransform() {
    if (state.zoom <= 1.01) {
      state.zoom = 1;
      state.panX = 0;
      state.panY = 0;
      viewport.style.transform = "";
      resetZoomBtn.classList.add("hidden");
    } else {
      const sw = stage.clientWidth || 360;
      const sh = stage.clientHeight || 480;
      const maxX = (sw * (state.zoom - 1)) / 2 + 120;
      const maxY = (sh * (state.zoom - 1)) / 2 + 120;
      state.panX = clamp(state.panX, -maxX, maxX);
      state.panY = clamp(state.panY, -maxY, maxY);
      viewport.style.transform = `translate3d(${state.panX.toFixed(1)}px, ${state.panY.toFixed(1)}px, 0) scale(${state.zoom.toFixed(3)})`;
      resetZoomBtn.textContent = `还原 ${Math.round(state.zoom * 100)}%`;
      resetZoomBtn.classList.remove("hidden");
    }
    updateVirtualCursorPos();
  }

  function updateVirtualCursorPos() {
    if (state.touchMode !== "trackpad" || !state.hasFrame) return;
    const cw = canvas.offsetWidth;
    const ch = canvas.offsetHeight;
    if (!cw || !ch) return;
    virtualCursor.style.left = `${(state.cursorX * cw).toFixed(1)}px`;
    virtualCursor.style.top = `${(state.cursorY * ch).toFixed(1)}px`;
  }

  function clientPointToNormalized(clientX, clientY) {
    const rect = canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return null;
    const nx = clamp((clientX - rect.left) / rect.width, 0, 1);
    const ny = clamp((clientY - rect.top) / rect.height, 0, 1);
    return { nx, ny };
  }

  function showTapRipple(clientX, clientY, isRight = false) {
    const stageRect = stage.getBoundingClientRect();
    const dot = document.createElement("span");
    dot.className = "rdp-tap-ripple" + (isRight ? " right" : "");
    dot.style.left = `${clientX - stageRect.left}px`;
    dot.style.top = `${clientY - stageRect.top}px`;
    stage.appendChild(dot);
    setTimeout(() => dot.remove(), 420);
  }

  function sendWS(obj) {
    if (!state.ws || state.ws.readyState !== WebSocket.OPEN) return;
    try {
      state.ws.send(JSON.stringify(obj));
    } catch {}
  }

  function sendMouse(action, nx, ny, extra = {}) {
    sendWS({
      type: "mouse",
      display: state.display,
      action,
      x: Number(nx.toFixed(4)),
      y: Number(ny.toFixed(4)),
      ...extra,
    });
  }

  function sendMouseMoveThrottled(nx, ny) {
    const now = performance.now();
    if (now - state.lastMoveAt < 28) return;
    state.lastMoveAt = now;
    sendMouse("move", nx, ny);
  }

  function startStatsTimer() {
    stopStatsTimer();
    state.windowBytes = 0;
    state.windowFrames = 0;
    state.statsTimer = setInterval(() => {
      if (!state.open) return;
      const totalStr = formatBytes(state.totalBytes);
      const resStr = state.streamW ? `${state.streamW}×${state.streamH}` : "--";
      if (state.paused) {
        statsEl.textContent = "已暂停";
        miniText.textContent = "已暂停";
        detailStats.textContent = `${resStr} · 已暂停 · 累计 ${totalStr}`;
        setSignalState("paused");
        state.windowBytes = 0;
        state.windowFrames = 0;
        return;
      }
      const kbps = (state.windowBytes / 1024).toFixed(state.windowBytes < 10240 ? 1 : 0);
      if (state.windowFrames === 0 && state.hasFrame) {
        statsEl.textContent = "静止 0 KB/s";
        miniText.textContent = "静止省流";
        detailStats.textContent = `${resStr} · 静止零流量 · 累计 ${totalStr}`;
        setSignalState("idle");
      } else if (state.hasFrame) {
        statsEl.textContent = `${state.windowFrames}fps · ${kbps}KB/s`;
        miniText.textContent = `${state.windowFrames} fps`;
        detailStats.textContent = `${resStr} · ${state.windowFrames} fps · ${kbps} KB/s · 累计 ${totalStr}`;
        setSignalState("live");
      }
      state.windowBytes = 0;
      state.windowFrames = 0;
    }, 1000);
  }

  function stopStatsTimer() {
    if (state.statsTimer) {
      clearInterval(state.statsTimer);
      state.statsTimer = null;
    }
  }

  function disconnectWS() {
    if (state.ws) {
      const old = state.ws;
      state.ws = null;
      try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch {}
    }
  }

  async function renderBinaryFrame(arrayBuf) {
    if (arrayBuf.byteLength < 16) return;
    const view = new DataView(arrayBuf);
    if (view.getUint8(0) !== 0x4D || view.getUint8(1) !== 0x50) return;

    const seq = view.getUint32(4, false);
    const width = view.getUint16(8, false);
    const height = view.getUint16(10, false);
    const tileCount = view.getUint16(12, false);

    const tiles = [];
    let offset = 16;
    for (let i = 0; i < tileCount; i++) {
      if (offset + 12 > arrayBuf.byteLength) break;
      const x = view.getUint16(offset, false);
      const y = view.getUint16(offset + 2, false);
      const w = view.getUint16(offset + 4, false);
      const h = view.getUint16(offset + 6, false);
      const len = view.getUint32(offset + 8, false);
      offset += 12;
      if (offset + len > arrayBuf.byteLength) break;
      const slice = arrayBuf.slice(offset, offset + len);
      offset += len;
      tiles.push({ x, y, w, h, blob: new Blob([slice], { type: "image/jpeg" }) });
    }

    if (!tiles.length) {
      sendWS({ type: "ack", seq });
      return;
    }

    try {
      const bitmaps = await Promise.all(tiles.map((t) => createImageBitmap(t.blob)));
      if (!state.open) {
        bitmaps.forEach((b) => b.close());
        return;
      }
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width;
        canvas.height = height;
        state.streamW = width;
        state.streamH = height;
      }
      for (let i = 0; i < bitmaps.length; i++) {
        const t = tiles[i];
        ctx.drawImage(bitmaps[i], t.x, t.y, t.w, t.h);
        bitmaps[i].close();
      }

      if (!state.hasFrame) {
        state.hasFrame = true;
        hideStatus();
        setSignalState("live");
        syncTouchModeUI();
      }
      state.totalBytes += arrayBuf.byteLength;
      state.windowBytes += arrayBuf.byteLength;
      state.windowFrames += 1;
      sendWS({ type: "ack", seq });
    } catch {
      sendWS({ type: "ack", seq });
    }
  }

  function connect() {
    disconnectWS();
    state.hasFrame = false;
    state.paused = false;
    state.autoPausedByHide = false;
    syncPauseUI();
    syncDeviceUI();
    syncPresetButtons();
    setSignalState("");
    showStatus("正在建立远程桌面通道...", "脏瓦片差分 + 动态渐进清晰，静止画面零流量", { loading: true });
    statsEl.textContent = "连接中";
    miniText.textContent = "连接中";

    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const url = `${proto}//${location.host}/hub/api/rdp/ws?node=${encodeURIComponent(state.nodeId)}&preset=${encodeURIComponent(state.preset)}&display=${state.display}`;
    const ws = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    state.ws = ws;

    ws.onopen = () => {
      startStatsTimer();
    };

    ws.onmessage = (ev) => {
      if (ws !== state.ws) return;
      if (ev.data instanceof ArrayBuffer) {
        const buf = ev.data;
        state.decodeChain = state.decodeChain.then(() => renderBinaryFrame(buf));
        return;
      }
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "rdp.info") {
          state.nodeName = msg.nodeName || state.nodeId;
          state.targetOs = msg.os || "windows";
          state.displays = Array.isArray(msg.displays) ? msg.displays : [];
          state.display = typeof msg.display === "number" ? msg.display : 0;
          syncDeviceUI();
          renderHotkeys();
          if (msg.permissions && msg.permissions.screenRecording && !msg.permissions.accessibility) {
            toast("提示：目标电脑仅授权了屏幕画面，尚未开启辅助功能（暂仅可观看，无法点击输入）", "info");
          }
        } else if (msg.type === "rdp.error") {
          const title = msg.code === "permission_denied" ? "需要系统授权" : "无法连接远程桌面";
          showStatus(title, msg.message || "连接已断开", { loading: false, retry: true });
          statsEl.textContent = "未连接";
          miniText.textContent = "未连接";
          setSignalState("error");
        } else if (msg.type === "rdp.toast" && msg.message) {
          toast(msg.message, msg.level || "info");
        }
      } catch {}
    };

    ws.onerror = () => {
      if (ws !== state.ws) return;
      showStatus("远程桌面连接异常", "请确认目标电脑在线且网络通畅后重试", { loading: false, retry: true });
      statsEl.textContent = "异常";
      setSignalState("error");
    };

    ws.onclose = () => {
      if (ws !== state.ws) return;
      if (state.open && statusCard.classList.contains("hidden")) {
        showStatus("远程桌面通道已断开", "点击下方按钮可重新建立连接", { loading: false, retry: true });
        statsEl.textContent = "已断开";
        setSignalState("error");
      }
    };
  }

  function open(nodeId) {
    state.nodeId = pickDefaultNodeId(nodeId);
    state.display = 0;
    state.totalBytes = 0;
    state.zoom = 1;
    state.panX = 0;
    state.panY = 0;
    state.hudCollapsed = false;
    state.scaleNative = false;
    state.rightClickArmed = false;
    state.open = true;

    overlay.classList.remove("hidden", "scale-native");
    document.body.classList.add("rdp-active");
    closePopovers();
    hotkeyPanel.classList.add("hidden");
    hotkeyToggleBtn.classList.remove("active");
    textBar.classList.add("hidden");
    syncHudCollapseUI();
    applyViewportTransform();
    syncTouchModeUI();
    renderHotkeys();
    connect();
    setTimeout(() => stage.focus(), 60);
  }

  function close() {
    if (!state.open) return;
    state.open = false;
    disconnectWS();
    stopStatsTimer();
    closePopovers();
    textBar.classList.add("hidden");
    hotkeyPanel.classList.add("hidden");
    if (document.fullscreenElement === overlay) {
      document.exitFullscreen?.().catch(() => {});
    }
    overlay.classList.add("hidden");
    document.body.classList.remove("rdp-active");
  }

  // ==================== 顶部悬浮毛玻璃 HUD 交互 ====================

  if (openBtn) openBtn.addEventListener("click", () => open());
  closeBtn.addEventListener("click", close);
  retryBtn.addEventListener("click", connect);

  deviceBtn.addEventListener("click", (e) => {
    e.stopPropagation();
    const wasHidden = devicePopover.classList.contains("hidden");
    closePopovers();
    if (wasHidden) {
      syncDeviceUI();
      devicePopover.classList.remove("hidden");
    }
  });

  devicePopover.addEventListener("click", (e) => {
    const nodeBtn = e.target.closest("[data-rdp-pick-node]");
    if (nodeBtn) {
      const nextId = nodeBtn.dataset.rdpPickNode;
      closePopovers();
      if (nextId && nextId !== state.nodeId) {
        state.nodeId = nextId;
        state.display = 0;
        state.zoom = 1;
        state.panX = 0;
        state.panY = 0;
        applyViewportTransform();
        connect();
      }
      return;
    }
    const dispBtn = e.target.closest("[data-rdp-pick-display]");
    if (dispBtn) {
      const nextDisp = parseInt(dispBtn.dataset.rdpPickDisplay, 10) || 0;
      closePopovers();
      if (nextDisp !== state.display) {
        state.display = nextDisp;
        syncDeviceUI();
        sendWS({ type: "config", display: state.display, requestKeyframe: true });
      }
    }
  });

  // 双向剪贴板浮层
  clipBtn.addEventListener("click", async (e) => {
    e.stopPropagation();
    const wasHidden = clipPopover.classList.contains("hidden");
    closePopovers();
    if (wasHidden) {
      clipPopover.classList.remove("hidden");
      setTimeout(() => clipTextarea.focus(), 40);
    }
  });
  clipClose.addEventListener("click", () => clipPopover.classList.add("hidden"));

  async function pullRemoteClipboard() {
    try {
      const res = await fetch(`/hub/api/rdp/clipboard?node=${encodeURIComponent(state.nodeId)}`, { credentials: "same-origin" });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "读取失败");
      clipTextarea.value = data.text || "";
      if (data.text && navigator.clipboard?.writeText) {
        try { await navigator.clipboard.writeText(data.text); } catch {}
      }
      toast(data.text ? "已读取远端剪贴板并同步到本机" : "远端剪贴板当前为空", "success");
    } catch (err) {
      toast(err.message || "读取远端剪贴板失败", "error");
    }
  }

  async function pushRemoteClipboard(alsoPaste) {
    const text = clipTextarea.value;
    try {
      const res = await fetch(`/hub/api/rdp/clipboard?node=${encodeURIComponent(state.nodeId)}`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "写入失败");
      if (alsoPaste) {
        const mod = state.targetOs === "macos" ? "cmd" : "ctrl";
        sendWS({ type: "combo", keys: [mod, "v"] });
        clipPopover.classList.add("hidden");
        toast("已写入远端剪贴板并触发粘贴", "success");
      } else {
        toast("已写入远端电脑剪贴板", "success");
      }
    } catch (err) {
      toast(err.message || "写入远端剪贴板失败", "error");
    }
  }

  clipPullBtn.addEventListener("click", pullRemoteClipboard);
  clipPushBtn.addEventListener("click", () => pushRemoteClipboard(false));
  clipPasteBtn.addEventListener("click", () => pushRemoteClipboard(true));

  overlay.querySelectorAll("[data-rdp-preset]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const next = btn.dataset.rdpPreset;
      if (!next || next === state.preset) return;
      state.preset = next;
      try { localStorage.setItem("meshpilot_rdp_preset", next); } catch {}
      syncPresetButtons();
      sendWS({ type: "config", preset: next, requestKeyframe: true });
    });
  });

  pauseBtn.addEventListener("click", () => {
    state.paused = !state.paused;
    state.autoPausedByHide = false;
    syncPauseUI();
    sendWS({ type: "config", paused: state.paused, requestKeyframe: !state.paused });
  });

  scaleBtn.addEventListener("click", () => {
    state.scaleNative = !state.scaleNative;
    overlay.classList.toggle("scale-native", state.scaleNative);
    scaleBtn.classList.toggle("active", state.scaleNative);
    toast(state.scaleNative ? "已切换为 1:1 原始像素视图" : "已切换为自适应铺满视图", "info");
  });

  collapseBtn.addEventListener("click", () => {
    state.hudCollapsed = true;
    syncHudCollapseUI();
  });

  // 可拖动迷你悬浮球（拖动挪位，单击展开 HUD）
  let miniDrag = null;
  miniPill.addEventListener("pointerdown", (e) => {
    e.stopPropagation();
    const r = miniPill.getBoundingClientRect();
    miniDrag = { sx: e.clientX, sy: e.clientY, left: r.left, top: r.top, moved: false };
    try { miniPill.setPointerCapture(e.pointerId); } catch {}
  });
  miniPill.addEventListener("pointermove", (e) => {
    if (!miniDrag) return;
    const dx = e.clientX - miniDrag.sx;
    const dy = e.clientY - miniDrag.sy;
    if (!miniDrag.moved && Math.hypot(dx, dy) > 6) miniDrag.moved = true;
    if (!miniDrag.moved) return;
    const nx = clamp(miniDrag.left + dx, 8, window.innerWidth - miniPill.offsetWidth - 8);
    const ny = clamp(miniDrag.top + dy, 8, window.innerHeight - miniPill.offsetHeight - 8);
    miniPill.style.left = `${nx}px`;
    miniPill.style.top = `${ny}px`;
    miniPill.style.right = "auto";
  });
  miniPill.addEventListener("pointerup", (e) => {
    if (!miniDrag) return;
    const wasMoved = miniDrag.moved;
    miniDrag = null;
    try { miniPill.releasePointerCapture(e.pointerId); } catch {}
    if (!wasMoved) {
      state.hudCollapsed = false;
      syncHudCollapseUI();
    }
  });

  resetZoomBtn.addEventListener("click", () => {
    state.zoom = 1;
    state.panX = 0;
    state.panY = 0;
    applyViewportTransform();
  });

  if (fullscreenBtn) {
    fullscreenBtn.addEventListener("click", () => {
      if (document.fullscreenElement === overlay) {
        document.exitFullscreen?.().catch(() => {});
      } else {
        overlay.requestFullscreen?.().catch(() => {});
      }
    });
  }

  snapAiBtn.addEventListener("click", () => {
    if (!state.hasFrame) {
      toast("尚未收到远程桌面画面", "warn");
      return;
    }
    canvas.toBlob(async (blob) => {
      if (!blob) return;
      const b = bridge();
      if (!b || !b.attachFiles) return;
      const file = new File([blob], `remote-${state.nodeId}-${Date.now()}.png`, { type: "image/png" });
      close();
      await b.attachFiles([file]);
      toast("已截取远程画面并附到对话输入框", "success");
      b.focusComposer?.();
    }, "image/png");
  });

  // ==================== 底部胶囊：触控模式、快捷键抽屉、文本直输 ====================

  overlay.querySelectorAll("[data-rdp-touch]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.touchMode = btn.dataset.rdpTouch || "direct";
      state.rightClickArmed = false;
      try { localStorage.setItem("meshpilot_rdp_touch", state.touchMode); } catch {}
      syncTouchModeUI();
    });
  });

  rightClickBtn.addEventListener("click", () => {
    if (state.touchMode === "trackpad") {
      sendMouse("click", state.cursorX, state.cursorY, { button: "right" });
      navigator.vibrate?.(15);
    } else {
      state.rightClickArmed = !state.rightClickArmed;
      syncTouchModeUI();
      if (state.rightClickArmed) {
        toast("已开启单次右键：轻点画面任意位置触发右键", "info");
      }
    }
  });

  hotkeyToggleBtn.addEventListener("click", () => {
    const nextShow = hotkeyPanel.classList.contains("hidden");
    hotkeyPanel.classList.toggle("hidden", !nextShow);
    hotkeyToggleBtn.classList.toggle("active", nextShow);
    if (nextShow) textBar.classList.add("hidden");
  });

  function bindHotkeyContainer(el) {
    el.addEventListener("click", (e) => {
      const btn = e.target.closest("[data-hk-idx]");
      if (!btn) return;
      const it = el._items?.[Number(btn.dataset.hkIdx)];
      if (!it) return;
      if (it.kind === "system") {
        sendWS({ type: "system", action: it.action });
        toast(`已发送系统指令：${it.label}`, "info");
      } else {
        sendWS({ type: "combo", keys: it.keys });
      }
      navigator.vibrate?.(10);
    });
  }
  [hkEdit, hkNav, hkSys, quickKeys].forEach(bindHotkeyContainer);

  function sendTextBarContent(withEnter) {
    const val = textInput.value;
    if (val) {
      sendWS({ type: "text", text: val });
      textInput.value = "";
    }
    if (withEnter) {
      sendWS({ type: "key", action: "tap", key: "Enter", code: "Enter" });
    }
  }

  kbdToggleBtn.addEventListener("click", () => {
    const hidden = textBar.classList.toggle("hidden");
    if (!hidden) {
      hotkeyPanel.classList.add("hidden");
      hotkeyToggleBtn.classList.remove("active");
      setTimeout(() => textInput.focus(), 40);
    }
  });
  textSendBtn.addEventListener("click", () => sendTextBarContent(false));
  textEnterBtn.addEventListener("click", () => sendTextBarContent(true));
  textCloseBtn.addEventListener("click", () => {
    textBar.classList.add("hidden");
    textInput.blur();
  });
  textInput.addEventListener("keydown", (e) => {
    e.stopPropagation();
    if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      sendTextBarContent(true);
    } else if (e.key === "Escape") {
      textBar.classList.add("hidden");
      stage.focus();
    }
  });

  // 点击舞台空白处关闭悬浮弹层
  stage.addEventListener("pointerdown", () => {
    closePopovers();
  });

  // ==================== 桌面端键鼠精准透传 ====================

  function mapMouseButton(btn) {
    if (btn === 2) return "right";
    if (btn === 1) return "middle";
    return "left";
  }

  canvas.addEventListener("contextmenu", (e) => e.preventDefault());

  canvas.addEventListener("pointermove", (e) => {
    if (e.pointerType !== "mouse" || !state.hasFrame) return;
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    sendMouseMoveThrottled(pt.nx, pt.ny);
  });

  canvas.addEventListener("pointerdown", (e) => {
    if (e.pointerType !== "mouse" || !state.hasFrame) return;
    e.preventDefault();
    closePopovers();
    stage.focus();
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    try { canvas.setPointerCapture(e.pointerId); } catch {}
    sendMouse("down", pt.nx, pt.ny, { button: mapMouseButton(e.button) });
  });

  canvas.addEventListener("pointerup", (e) => {
    if (e.pointerType !== "mouse" || !state.hasFrame) return;
    e.preventDefault();
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    try { canvas.releasePointerCapture(e.pointerId); } catch {}
    sendMouse("up", pt.nx, pt.ny, { button: mapMouseButton(e.button) });
  });

  canvas.addEventListener("wheel", (e) => {
    if (!state.hasFrame) return;
    e.preventDefault();
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (pt) {
      state.wheelLastNx = pt.nx;
      state.wheelLastNy = pt.ny;
    }
    state.wheelAccX += e.deltaX;
    state.wheelAccY += e.deltaY;
    if (!state.wheelTimer) {
      state.wheelTimer = setTimeout(() => {
        const dx = state.wheelAccX;
        const dy = state.wheelAccY;
        state.wheelAccX = 0;
        state.wheelAccY = 0;
        state.wheelTimer = null;
        sendMouse("wheel", state.wheelLastNx, state.wheelLastNy, { deltaX: dx, deltaY: dy });
      }, 32);
    }
  }, { passive: false });

  window.addEventListener("keydown", (e) => {
    if (!state.open || !state.hasFrame) return;
    const tag = (document.activeElement?.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
    if (e.isComposing) return;
    if (e.key === "Control" || e.key === "Shift" || e.key === "Alt" || e.key === "Meta") return;

    e.preventDefault();
    sendWS({
      type: "key",
      action: "tap",
      key: e.key,
      code: e.code,
      ctrl: e.ctrlKey,
      alt: e.altKey,
      shift: e.shiftKey,
      meta: e.metaKey,
    });
  });

  // ==================== 手机端触控手势（直点 / 触控板 / 双指缩放与滚动） ====================

  let touchState = null;
  let lastTapTime = 0;
  let lastTapX = 0;
  let lastTapY = 0;

  function dist2(t1, t2) {
    return Math.hypot(t2.clientX - t1.clientX, t2.clientY - t1.clientY);
  }

  function clearLongPress() {
    if (touchState && touchState.longPressTimer) {
      clearTimeout(touchState.longPressTimer);
      touchState.longPressTimer = null;
    }
  }

  stage.addEventListener("touchstart", (e) => {
    if (!state.open || !state.hasFrame) return;
    if (e.target.closest("button, select, input, textarea")) return;
    closePopovers();
    e.preventDefault();

    if (e.touches.length === 1) {
      const t = e.touches[0];
      touchState = {
        mode: "single",
        startX: t.clientX,
        startY: t.clientY,
        lastX: t.clientX,
        lastY: t.clientY,
        moved: false,
        draggingRemote: false,
        longPressed: false,
        startTime: Date.now(),
        longPressTimer: null,
      };
      if (state.touchMode === "direct") {
        touchState.longPressTimer = setTimeout(() => {
          if (!touchState || touchState.moved) return;
          touchState.longPressed = true;
          const pt = clientPointToNormalized(t.clientX, t.clientY);
          if (pt) {
            sendMouse("click", pt.nx, pt.ny, { button: "right" });
            showTapRipple(t.clientX, t.clientY, true);
            navigator.vibrate?.(20);
          }
        }, 430);
      }
    } else if (e.touches.length === 2) {
      clearLongPress();
      const [t1, t2] = [e.touches[0], e.touches[1]];
      touchState = {
        mode: "pinch",
        startDist: Math.max(10, dist2(t1, t2)),
        startZoom: state.zoom,
        startPanX: state.panX,
        startPanY: state.panY,
        startMidX: (t1.clientX + t2.clientX) / 2,
        startMidY: (t1.clientY + t2.clientY) / 2,
        lastMidY: (t1.clientY + t2.clientY) / 2,
        moved: false,
        startTime: Date.now(),
      };
    }
  }, { passive: false });

  stage.addEventListener("touchmove", (e) => {
    if (!touchState || !state.open || !state.hasFrame) return;
    e.preventDefault();

    if (touchState.mode === "single" && e.touches.length === 1) {
      const t = e.touches[0];
      const dxTotal = t.clientX - touchState.startX;
      const dyTotal = t.clientY - touchState.startY;
      const stepX = t.clientX - touchState.lastX;
      const stepY = t.clientY - touchState.lastY;
      touchState.lastX = t.clientX;
      touchState.lastY = t.clientY;

      if (!touchState.moved && Math.hypot(dxTotal, dyTotal) > 9) {
        touchState.moved = true;
        clearLongPress();
      }
      if (!touchState.moved || touchState.longPressed) return;

      if (state.touchMode === "trackpad") {
        const rect = canvas.getBoundingClientRect();
        const sens = 1.35;
        if (rect.width > 0 && rect.height > 0) {
          state.cursorX = clamp(state.cursorX + (stepX * sens) / rect.width, 0, 1);
          state.cursorY = clamp(state.cursorY + (stepY * sens) / rect.height, 0, 1);
          updateVirtualCursorPos();
          sendMouseMoveThrottled(state.cursorX, state.cursorY);
        }
      } else if (state.zoom > 1.05 || state.scaleNative) {
        state.panX += stepX;
        state.panY += stepY;
        applyViewportTransform();
      } else {
        const pt = clientPointToNormalized(t.clientX, t.clientY);
        if (pt) {
          if (!touchState.draggingRemote) {
            const startPt = clientPointToNormalized(touchState.startX, touchState.startY) || pt;
            touchState.draggingRemote = true;
            sendMouse("down", startPt.nx, startPt.ny, { button: "left" });
          }
          sendMouseMoveThrottled(pt.nx, pt.ny);
        }
      }
    } else if (touchState.mode === "pinch" && e.touches.length === 2) {
      const [t1, t2] = [e.touches[0], e.touches[1]];
      const curDist = Math.max(10, dist2(t1, t2));
      const midX = (t1.clientX + t2.clientX) / 2;
      const midY = (t1.clientY + t2.clientY) / 2;
      const distRatio = curDist / touchState.startDist;
      const midDeltaX = midX - touchState.startMidX;
      const midDeltaY = midY - touchState.startMidY;

      if (Math.abs(distRatio - 1) > 0.08 || Math.hypot(midDeltaX, midDeltaY) > 10) {
        touchState.moved = true;
      }

      if (state.touchMode === "trackpad" && Math.abs(distRatio - 1) < 0.16) {
        const scrollStep = touchState.lastMidY - midY;
        touchState.lastMidY = midY;
        if (Math.abs(scrollStep) > 3) {
          sendMouse("wheel", state.cursorX, state.cursorY, { deltaX: 0, deltaY: scrollStep * 3.2 });
        }
      } else {
        state.zoom = clamp(touchState.startZoom * distRatio, 1, 4);
        state.panX = touchState.startPanX + midDeltaX;
        state.panY = touchState.startPanY + midDeltaY;
        applyViewportTransform();
      }
    }
  }, { passive: false });

  stage.addEventListener("touchend", (e) => {
    if (!touchState || !state.open || !state.hasFrame) return;
    clearLongPress();

    if (touchState.mode === "single") {
      if (touchState.draggingRemote) {
        const pt = clientPointToNormalized(touchState.lastX, touchState.lastY);
        if (pt) sendMouse("up", pt.nx, pt.ny, { button: "left" });
      } else if (!touchState.moved && !touchState.longPressed) {
        const now = Date.now();
        const isDouble = (now - lastTapTime < 280) && Math.hypot(touchState.startX - lastTapX, touchState.startY - lastTapY) < 28;
        lastTapTime = isDouble ? 0 : now;
        lastTapX = touchState.startX;
        lastTapY = touchState.startY;

        if (state.touchMode === "trackpad") {
          sendMouse(isDouble ? "dblclick" : "click", state.cursorX, state.cursorY, { button: "left" });
        } else {
          const pt = clientPointToNormalized(touchState.startX, touchState.startY);
          if (pt) {
            if (state.rightClickArmed) {
              state.rightClickArmed = false;
              syncTouchModeUI();
              sendMouse("click", pt.nx, pt.ny, { button: "right" });
              showTapRipple(touchState.startX, touchState.startY, true);
            } else {
              sendMouse(isDouble ? "dblclick" : "click", pt.nx, pt.ny, { button: "left" });
              showTapRipple(touchState.startX, touchState.startY, false);
            }
          }
        }
      }
    } else if (touchState.mode === "pinch" && !touchState.moved && Date.now() - touchState.startTime < 260) {
      if (state.touchMode === "trackpad") {
        sendMouse("click", state.cursorX, state.cursorY, { button: "right" });
      } else {
        const pt = clientPointToNormalized(touchState.startMidX, touchState.startMidY);
        if (pt) {
          sendMouse("click", pt.nx, pt.ny, { button: "right" });
          showTapRipple(touchState.startMidX, touchState.startMidY, true);
        }
      }
    }

    if (e.touches.length === 0) {
      touchState = null;
    }
  }, { passive: false });

  stage.addEventListener("touchcancel", () => {
    clearLongPress();
    touchState = null;
  });

  // 切后台自动零流量暂停
  document.addEventListener("visibilitychange", () => {
    if (!state.open) return;
    if (document.visibilityState === "hidden") {
      if (!state.paused) {
        state.autoPausedByHide = true;
        sendWS({ type: "config", paused: true });
      }
    } else if (document.visibilityState === "visible") {
      if (state.autoPausedByHide && !state.paused) {
        state.autoPausedByHide = false;
        sendWS({ type: "config", paused: false, requestKeyframe: true });
      }
    }
  });

  window.addEventListener("resize", () => {
    if (state.open) applyViewportTransform();
  });

  window.MeshPilotRDP = { open, close };
})();
