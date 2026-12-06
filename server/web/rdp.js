(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  const overlay = $("rdp-overlay");
  if (!overlay) return;

  const openBtn = $("rdp-open-btn");
  const closeBtn = $("rdp-close-btn");
  const nodeSelect = $("rdp-node-select");
  const displaySelect = $("rdp-display-select");
  const statsEl = $("rdp-stats");
  const pauseBtn = $("rdp-pause-btn");
  const snapAiBtn = $("rdp-snap-ai-btn");
  const fullscreenBtn = $("rdp-fullscreen-btn");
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
  const hotkeyStrip = $("rdp-hotkey-strip");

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
    hasFrame: false,
    streamW: 0,
    streamH: 0,
    // 流量与帧率统计
    totalBytes: 0,
    windowBytes: 0,
    windowFrames: 0,
    statsTimer: null,
    // 缩放与平移（主要用于手机端精准点击）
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
    // 解码串行锁，防止弱网乱序覆盖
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

  function formatBytes(bytes) {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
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

  function syncNodeSelector() {
    const nodes = getRdpCapableNodes();
    nodeSelect.innerHTML = nodes.map((n) => {
      const badge = n.rdpOnline ? "● " : (n.online ? "○ " : "✕ ");
      const sel = n.id === state.nodeId ? "selected" : "";
      return `<option value="${n.id}" ${sel}>${badge}${n.name || n.id}</option>`;
    }).join("");
  }

  function syncDisplaySelector() {
    if (!state.displays || state.displays.length <= 1) {
      displaySelect.classList.add("hidden");
      return;
    }
    displaySelect.classList.remove("hidden");
    displaySelect.innerHTML = state.displays.map((d) => {
      const sel = d.id === state.display ? "selected" : "";
      return `<option value="${d.id}" ${sel}>${d.name || `显示器 ${d.id + 1}`}</option>`;
    }).join("");
  }

  function syncPresetButtons() {
    overlay.querySelectorAll("[data-rdp-preset]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpPreset === state.preset);
    });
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
    const modLabel = isMac ? "⌘" : "Ctrl";
    const items = [
      { label: "Esc", keys: ["esc"] },
      { label: "Tab", keys: ["tab"] },
      { label: "回车", keys: ["enter"] },
      { label: "退格", keys: ["backspace"] },
      { label: `${modLabel}+C`, keys: [mod, "c"] },
      { label: `${modLabel}+V`, keys: [mod, "v"] },
      { label: `${modLabel}+Z`, keys: [mod, "z"] },
      { label: `${modLabel}+A`, keys: [mod, "a"] },
      { label: isMac ? "⌘+Tab" : "Alt+Tab", keys: [isMac ? "cmd" : "alt", "tab"] },
      { label: isMac ? "聚焦搜索" : "Win 键", keys: isMac ? ["cmd", "space"] : ["win"] },
      { label: "↑", keys: ["up"] },
      { label: "↓", keys: ["down"] },
      { label: "←", keys: ["left"] },
      { label: "→", keys: ["right"] },
    ];
    hotkeyStrip.innerHTML = items.map((it, idx) =>
      `<button type="button" class="rdp-key-btn" data-hotkey-idx="${idx}">${it.label}</button>`
    ).join("");
    hotkeyStrip._items = items;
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
      const maxX = (sw * (state.zoom - 1)) / 2 + 80;
      const maxY = (sh * (state.zoom - 1)) / 2 + 80;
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
    if (now - state.lastMoveAt < 34) return;
    state.lastMoveAt = now;
    sendMouse("move", nx, ny);
  }

  function startStatsTimer() {
    stopStatsTimer();
    state.windowBytes = 0;
    state.windowFrames = 0;
    state.statsTimer = setInterval(() => {
      if (!state.open) return;
      if (state.paused) {
        statsEl.textContent = `已暂停 · 0 KB/s · 总计 ${formatBytes(state.totalBytes)}`;
        state.windowBytes = 0;
        state.windowFrames = 0;
        return;
      }
      const kbps = (state.windowBytes / 1024).toFixed(state.windowBytes < 10240 ? 1 : 0);
      if (state.windowFrames === 0 && state.hasFrame) {
        statsEl.textContent = `静止省流 · 0 KB/s · 总计 ${formatBytes(state.totalBytes)}`;
      } else {
        statsEl.textContent = `${state.windowFrames} fps · ${kbps} KB/s · ${formatBytes(state.totalBytes)}`;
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
    pauseBtn.textContent = "暂停";
    pauseBtn.classList.remove("active");
    syncNodeSelector();
    syncPresetButtons();
    showStatus("正在建立远程桌面通道...", "采用脏瓦片差分编码，画面静止时不消耗流量", { loading: true });
    statsEl.textContent = "连接中...";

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
          syncDisplaySelector();
          renderHotkeys();
          if (msg.permissions && msg.permissions.screenRecording && !msg.permissions.accessibility) {
            toast("提示：目标电脑仅授权了屏幕画面，尚未开启辅助功能（暂仅可观看，无法点击输入）", "info");
          }
        } else if (msg.type === "rdp.error") {
          const title = msg.code === "permission_denied" ? "需要系统授权" : "无法连接远程桌面";
          showStatus(title, msg.message || "连接已断开", { loading: false, retry: true });
          statsEl.textContent = "未连接";
        } else if (msg.type === "rdp.toast" && msg.message) {
          toast(msg.message, msg.level || "info");
        }
      } catch {}
    };

    ws.onerror = () => {
      if (ws !== state.ws) return;
      showStatus("远程桌面连接异常", "请确认目标电脑在线且网络通畅后重试", { loading: false, retry: true });
      statsEl.textContent = "连接中断";
    };

    ws.onclose = () => {
      if (ws !== state.ws) return;
      if (state.open && statusCard.classList.contains("hidden")) {
        showStatus("远程桌面通道已断开", "点击下方按钮可重新建立连接", { loading: false, retry: true });
        statsEl.textContent = "已断开";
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
    state.rightClickArmed = false;
    state.open = true;

    overlay.classList.remove("hidden");
    document.body.classList.add("rdp-active");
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
    textBar.classList.add("hidden");
    if (document.fullscreenElement === overlay) {
      document.exitFullscreen?.().catch(() => {});
    }
    overlay.classList.add("hidden");
    document.body.classList.remove("rdp-active");
  }

  // ==================== 顶栏与工具栏交互 ====================

  if (openBtn) {
    openBtn.addEventListener("click", () => open());
  }
  closeBtn.addEventListener("click", close);
  retryBtn.addEventListener("click", connect);

  nodeSelect.addEventListener("change", () => {
    state.nodeId = nodeSelect.value;
    state.display = 0;
    state.zoom = 1;
    state.panX = 0;
    state.panY = 0;
    applyViewportTransform();
    connect();
  });

  displaySelect.addEventListener("change", () => {
    state.display = parseInt(displaySelect.value, 10) || 0;
    sendWS({ type: "config", display: state.display, requestKeyframe: true });
  });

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
    pauseBtn.textContent = state.paused ? "恢复" : "暂停";
    pauseBtn.classList.toggle("active", state.paused);
    sendWS({ type: "config", paused: state.paused, requestKeyframe: !state.paused });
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

  // 触控模式切换 & 右键 & 文本直输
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

  hotkeyStrip.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-hotkey-idx]");
    if (!btn) return;
    const item = hotkeyStrip._items?.[Number(btn.dataset.hotkeyIdx)];
    if (!item) return;
    sendWS({ type: "combo", keys: item.keys });
    navigator.vibrate?.(10);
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
      }, 40);
    }
  }, { passive: false });

  // 键盘事件拦截：焦点不在文本输入栏或下拉框时直接发给远端电脑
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
    if (e.target.closest("button, select, input")) return;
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
      } else if (state.zoom > 1.05) {
        // 放大状态下：单指平滑拖动画布平移，方便够到屏幕角落
        state.panX += stepX;
        state.panY += stepY;
        applyViewportTransform();
      } else {
        // 100% 视图下：单指拖动转为远端鼠标左键拖拽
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
        // 触控板模式下双指上下滑 -> 远端滚轮滚动
        const scrollStep = touchState.lastMidY - midY;
        touchState.lastMidY = midY;
        if (Math.abs(scrollStep) > 3) {
          sendMouse("wheel", state.cursorX, state.cursorY, { deltaX: 0, deltaY: scrollStep * 3.2 });
        }
      } else {
        // 双指捏合缩放 + 平移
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
      // 双指轻点 -> 右键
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

  // 切到后台自动暂停采集（零流量），切回前台自动恢复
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
