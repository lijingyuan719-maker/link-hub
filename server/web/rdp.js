(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const overlay = $("rdp-overlay");
  if (!overlay) return;

  // ==================== DOM 引用 ====================
  const closeBtn = $("rdp-close-btn");
  const deviceBtn = $("rdp-device-btn");
  const deviceLabel = $("rdp-device-label");
  const transportBadge = $("rdp-transport-badge");
  const devicePopover = $("rdp-device-popover");
  const deviceList = $("rdp-device-list");
  const displaySection = $("rdp-display-section");
  const displayList = $("rdp-display-list");
  const detailStats = $("rdp-detail-stats");
  const codecH264Btn = $("rdp-codec-h264");
  const codecJpegBtn = $("rdp-codec-jpeg");
  const p2pRetryBtn = $("rdp-p2p-retry");
  const scrollDirBtn = $("rdp-scroll-dir-btn");
  const keymapBtn = $("rdp-keymap-btn");
  const popScaleBtn = $("rdp-pop-scale-btn");
  const popPauseBtn = $("rdp-pop-pause-btn");
  const popoutBtn = $("rdp-popout-btn");
  const displayTabs = $("rdp-display-tabs");
  const multiGrid = $("rdp-multi-grid");
  const tearGhost = $("rdp-tear-ghost");

  // 桌面端浏览器式统一多标签栏 DOM
  const linkTabbar = $("link-tabbar");
  const linkTabList = $("link-tab-list");
  const linkTabAddBtn = $("link-tab-add-btn");
  const linkTabAddMenu = $("link-tab-add-menu");
  const linkTabRdpTools = $("link-tab-rdp-tools");
  const barStatsEl = $("rdp-bar-stats");
  const barAudioBtn = $("rdp-bar-audio");
  const barPrivacyBtn = $("rdp-bar-privacy");
  const barFilesBtn = $("rdp-bar-files");
  const barClipBtn = $("rdp-bar-clip");
  const barAnnotateBtn = $("rdp-bar-annotate");
  const barMoreBtn = $("rdp-bar-more");
  const barFullscreenBtn = $("rdp-bar-fullscreen");

  const audioBtn = $("rdp-audio-btn");
  const privacyBtn = $("rdp-privacy-btn");
  const privacyBadge = $("rdp-privacy-badge");
  const privacyOffBtn = $("rdp-privacy-off-btn");
  const filesBtn = $("rdp-files-btn");
  const filesPopover = $("rdp-files-popover");
  const filesClose = $("rdp-files-close");
  const filesNodeTabs = $("rdp-files-node-tabs");
  const filesUpBtn = $("rdp-files-up");
  const filesRefreshBtn = $("rdp-files-refresh");
  const filesUploadInput = $("rdp-files-upload-input");
  const filesPathEl = $("rdp-files-path");
  const filesListEl = $("rdp-files-list");

  const clipBtn = $("rdp-clip-btn");
  const clipPopover = $("rdp-clip-popover");
  const clipClose = $("rdp-clip-close");
  const clipTextarea = $("rdp-clip-textarea");
  const clipPullBtn = $("rdp-clip-pull");
  const clipPushBtn = $("rdp-clip-push");
  const clipPasteBtn = $("rdp-clip-paste");

  const pipBtn = $("rdp-pip-btn");
  const pipBar = $("rdp-pip-bar");
  const pipDot = $("rdp-pip-dot");
  const pipName = $("rdp-pip-name");
  const pipAnnotateBtn = $("rdp-pip-annotate-btn");
  const pipExpandBtn = $("rdp-pip-expand-btn");
  const pipCloseBtn = $("rdp-pip-close-btn");

  const annotateBtn = $("rdp-annotate-btn");
  const annotateLayer = $("rdp-annotate-layer");
  const annotateCanvas = $("rdp-annotate-canvas");
  const annotateCtx = annotateCanvas.getContext("2d");
  const annotateInput = $("rdp-annotate-input");
  const annotateUndoBtn = $("rdp-annotate-undo");
  const annotateCancelBtn = $("rdp-annotate-cancel");
  const annotateAttachBtn = $("rdp-annotate-attach");
  const annotateSendBtn = $("rdp-annotate-send");

  const signalDot = $("rdp-signal-dot");
  const miniDot = $("rdp-mini-dot");
  const miniPill = $("rdp-mini-pill");
  const miniText = $("rdp-mini-text");
  const statsEl = $("rdp-stats");

  const pauseBtn = $("rdp-pause-btn");
  const scaleBtn = $("rdp-scale-btn");
  const fullscreenBtn = $("rdp-fullscreen-btn");
  const collapseBtn = $("rdp-collapse-btn");

  const stage = $("rdp-stage");
  const viewport = $("rdp-viewport");
  const canvas = $("rdp-canvas");
  const ctx = canvas.getContext("2d", { alpha: false });
  const virtualCursor = $("rdp-virtual-cursor");
  const resetZoomBtn = $("rdp-reset-zoom-btn");
  const gestureBadge = $("rdp-gesture-badge");
  const hudBottom = $("rdp-hud-bottom");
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
  const vkbdToggleBtn = $("rdp-vkbd-toggle-btn");
  const vkbdPanel = $("rdp-vkbd-panel");
  const vkbdClose = $("rdp-vkbd-close");
  const vkbdQwerty = $("rdp-vkbd-qwerty");
  const vkbdFn = $("rdp-vkbd-fn");
  const vkMetaBtn = $("rdp-vk-meta");
  const quickKeys = $("rdp-quick-keys");
  const mobileQuickStrip = $("rdp-mobile-quick-strip");

  const supportsWebCodecs = typeof window.VideoDecoder === "function" && typeof window.EncodedVideoChunk === "function";
  const isClientMac = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent || "");
  const isDesktopViewport = () => window.innerWidth > 768 && !matchMedia("(pointer: coarse) and (max-height: 540px)").matches;
  const pageUrlParams = new URLSearchParams(location.search);
  const isDetachedPage = pageUrlParams.get("detached") === "1" || pageUrlParams.get("mode") === "rdp";
  const winId = `rdp-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
  const dragChannel = (typeof window.BroadcastChannel === "function") ? new BroadcastChannel("link_rdp_drag") : null;

  // ==================== 状态中心 ====================
  const state = {
    open: false,
    standalone: false,
    tabReturnedToMain: false,
    desktopTabsReady: false,
    desktopTabs: [],
    activeTabId: "chat",
    multiView: false,
    multiVertical: false,
    multiPanes: [],
    ws: null,
    pc: null,
    dc: null,
    p2pActive: false,
    p2pStatus: "idle", // idle | trying | connected | relay
    p2pTimer: null,
    p2pPendingAuto: false,
    p2pAutoTimer: null,
    p2pFrameWatchdog: null,
    p2pGotFrame: false,
    connectStage1Timer: null,
    connectStage2Timer: null,
    reconnectTimer: null,
    autoReconnectTries: 0,
    hasExplicitError: false,
    nodeId: "",
    nodeName: "",
    targetOs: "windows",
    display: 0,
    displays: [],
    capabilities: { h264: false, encoder: "", audio: false, privacy: false, files: false },
    activeCodec: supportsWebCodecs ? "h264" : "jpeg",
    preset: localStorage.getItem("meshpilot_rdp_preset") || "balanced",
    paused: false,
    autoPausedByHide: false,
    audioEnabled: false,
    privacyActive: false,
    hudCollapsed: false,
    pipMode: false,
    scaleNative: false,
    hasFrame: false,
    frameEpoch: 0,
    readOnly: false,
    streamW: 0,
    streamH: 0,
    // 键鼠交互增强
    swapWinCtrlToMacCmd: localStorage.getItem("meshpilot_rdp_swap_ctrl_cmd") !== "0",
    activeButtons: 0,
    activeDragDisplay: 0,
    pendingMove: null,
    pendingMoveTimer: null,
    heldKeys: new Map(),
    rightCtrlHeld: false,
    peerWindows: new Map(),
    remoteHandoff: null,
    screenOffsetX: null,
    screenOffsetY: null,
    lastWinScreenX: null,
    lastWinScreenY: null,
    lastPeerDrop: null,
    activeHoverPeerId: "",
    // 统计
    totalBytes: 0,
    windowBytes: 0,
    windowFrames: 0,
    statsTimer: null,
    inputSeq: 0,
    inputProbe: null,
    inputLatency: null,
    appPaused: false,
    // 缩放与平移
    zoom: 1,
    panX: 0,
    panY: 0,
    // 触控
    touchMode: localStorage.getItem("meshpilot_rdp_touch") || "direct",
    naturalScroll: localStorage.getItem("meshpilot_rdp_natural_scroll") !== "0",
    rightClickArmed: false,
    cursorX: 0.5,
    cursorY: 0.5,
    lastMoveAt: -Infinity,
    lastWheelAt: -Infinity,
    wheelTarget: null,
    lastTouchWheelAt: -Infinity,
    wheelAccX: 0,
    wheelAccY: 0,
    wheelTimer: null,
    wheelLastNx: 0.5,
    wheelLastNy: 0.5,
    touchWheelAccX: 0,
    touchWheelAccY: 0,
    touchWheelTimer: null,
    touchWheelNx: 0.5,
    touchWheelNy: 0.5,
    scrollMomentumRaf: 0,
    gestureBadgeTimer: null,
    decodeChain: Promise.resolve(),
    // WebCodecs 解码器
    decoder: null,
    decoderCodecStr: "",
    decoderW: 0,
    decoderH: 0,
    decoderErrorCount: 0,
    decoderWaitingKey: true,
    // P2P MC 分片重组缓冲
    mcChunks: new Map(),
    // 文件传输当前浏览状态
    filesNodeId: "",
    filesPath: "",
    filesParent: "",
    // 虚拟键盘粘滞修饰键：0=关闭, 1=单次触发, 2=锁定
    vkMods: { ctrl: 0, alt: 0, shift: 0, meta: 0 },
  };

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }
  function clamp(v, lo, hi) { return Math.max(lo, Math.min(hi, v)); }
  function esc(s) {
    return String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }
  function formatBytes(bytes) {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  }

  function setSignalState(mode) {
    for (const el of [signalDot, miniDot, pipDot]) {
      if (!el) continue;
      el.classList.remove("live", "idle", "paused", "error");
      if (mode) el.classList.add(mode);
    }
  }

  function isLocalHostNode(nodeId) {
    return Boolean(nodeId && bridge()?.isLocalClientNode?.(nodeId));
  }

  // 全部支持文件传输/隧道的电脑（用于跨机文件互传，含本机）
  function getFileCapableNodes() {
    const all = bridge()?.getNodes?.() || [];
    return all.filter((n) => n.supportsRdp);
  }

  // 允许远程桌面控制的电脑：桌面端排除本机（避免自己远控自己），手机端保留全部可远控设备
  function getRdpCapableNodes() {
    return getFileCapableNodes().filter((n) => !isLocalHostNode(n.id));
  }

  function pickDefaultNodeId(preferred) {
    const nodes = getRdpCapableNodes();
    if (preferred) return nodes.some((n) => n.id === preferred) ? preferred : "";
    const active = bridge()?.getActiveNodeId?.() || "";
    if (active && nodes.some((n) => n.id === active)) return active;
    const rdpReady = nodes.find((n) => n.rdpOnline);
    if (rdpReady) return rdpReady.id;
    const online = nodes.find((n) => n.online);
    if (online) return online.id;
    return nodes[0]?.id || "";
  }

  const moreMobile = $("rdp-more-mobile");
  function setMoreOpen(show) {
    moreMobile.closest(".rdp-top-pill").classList.toggle("more-open", show);
    moreMobile.setAttribute("aria-expanded", String(show));
  }
  moreMobile.addEventListener("click", () => {
    const expand = moreMobile.getAttribute("aria-expanded") !== "true";
    closePopovers();
    setMoreOpen(expand);
  });
  function closePopovers() {
    clearDrop();
    setMoreOpen(false);
    devicePopover.classList.add("hidden");
    clipPopover.classList.add("hidden");
    filesPopover.classList.add("hidden");
  }

  function syncTransportBadge() {
    const codecLabel = state.activeCodec === "h264" ? "H.264" : "JPEG";
    if (state.p2pActive && state.p2pGotFrame) {
      transportBadge.textContent = `⚡ ${codecLabel} · P2P直连`;
      transportBadge.classList.add("p2p");
      transportBadge.title = "当前已通过 WebRTC UDP 直连（0 云端流量）";
    } else if (state.p2pStatus === "trying") {
      transportBadge.textContent = `${codecLabel} · 尝试P2P...`;
      transportBadge.classList.remove("p2p");
      transportBadge.title = "正在后台尝试 STUN/ICE 打洞，同时云端流无缝播放";
    } else {
      transportBadge.textContent = `${codecLabel} · 云端中转`;
      transportBadge.classList.remove("p2p");
      transportBadge.title = "当前网络 NAT 无法直连，已自动走云端低延迟中转（点击重试 P2P）";
    }
    codecH264Btn.classList.toggle("rdp-btn-accent", state.activeCodec === "h264");
    codecJpegBtn.classList.toggle("rdp-btn-accent", state.activeCodec === "jpeg");
  }

  function syncAudioUI() {
    audioBtn.classList.toggle("active", state.audioEnabled);
    audioBtn.querySelector(".rdp-ico-muted")?.classList.toggle("hidden", state.audioEnabled);
    audioBtn.querySelector(".rdp-ico-sound")?.classList.toggle("hidden", !state.audioEnabled);
    if (barAudioBtn) {
      barAudioBtn.textContent = state.audioEnabled ? "🔊" : "🔇";
      barAudioBtn.classList.toggle("active", state.audioEnabled);
    }
  }

  function syncPrivacyUI() {
    privacyBtn.classList.toggle("active", state.privacyActive);
    privacyBadge.classList.toggle("hidden", !state.privacyActive || state.pipMode);
    if (barPrivacyBtn) {
      barPrivacyBtn.classList.toggle("active", state.privacyActive);
    }
  }

  function syncDeviceUI() {
    const nodes = getRdpCapableNodes();
    const cur = nodes.find((n) => n.id === state.nodeId);
    const label = cur ? (cur.name || cur.id) : (state.nodeName || state.nodeId || "远程设备");
    deviceLabel.textContent = label;
    pipName.textContent = label;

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
        const act = (!state.multiView && d.id === state.display) ? "active" : "";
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
    syncKeymapUI();
    syncScrollDirUI();
    renderDisplayTabs();
    updateStandaloneTitle();
    syncTransportBadge();
  }

  function syncKeymapUI() {
    if (!keymapBtn) return;
    const show = isDesktopViewport() && !isClientMac && state.targetOs === "macos";
    keymapBtn.classList.toggle("hidden", !show);
    keymapBtn.textContent = state.swapWinCtrlToMacCmd ? "⌘/Ctrl 映射：开" : "⌘/Ctrl 映射：关";
    keymapBtn.classList.toggle("rdp-btn-accent", state.swapWinCtrlToMacCmd);
  }

  function syncScrollDirUI() {
    if (!scrollDirBtn) return;
    scrollDirBtn.textContent = state.naturalScroll ? "双指滚动：自然" : "双指滚动：传统";
    scrollDirBtn.classList.toggle("rdp-btn-accent", state.naturalScroll);
  }

  function updateStandaloneTitle() {
    if (!state.standalone) return;
    const dev = state.nodeName || state.nodeId || "远程桌面";
    if (state.multiView) {
      document.title = `Link 远控 · ${dev} · 双屏并排`;
    } else {
      const disp = (state.displays || []).find((d) => d.id === state.display);
      const dName = disp ? (disp.primary ? "主显示器" : `显示器 ${disp.id + 1}`) : `显示器 ${state.display + 1}`;
      document.title = `Link 远控 · ${dev} · ${dName}`;
    }
  }

  function launchNativeOrBrowserPopup(url, name, dropPos = null, customSize = null) {
    const w = (customSize && Number.isFinite(customSize.w))
      ? Math.max(640, Math.round(customSize.w))
      : Math.min(1440, Math.max(960, Math.round(window.screen.availWidth * 0.7)));
    const h = (customSize && Number.isFinite(customSize.h))
      ? Math.max(480, Math.round(customSize.h))
      : Math.min(900, Math.max(620, Math.round(window.screen.availHeight * 0.76)));
    const left = dropPos && Number.isFinite(dropPos.x)
      ? Math.max(0, Math.round(dropPos.x))
      : Math.max(20, Math.min(window.screen.availWidth - w - 20, (window.screenX || 60) + 48));
    const top = dropPos && Number.isFinite(dropPos.y)
      ? Math.max(0, Math.round(dropPos.y))
      : Math.max(20, Math.min(window.screen.availHeight - h - 20, (window.screenY || 40) + 48));
    const sep = url.includes("?") ? "&" : "?";
    const fullUrl = `${url}${sep}detached=1&wx=${left}&wy=${top}&ww=${w}&wh=${h}`;

    // Windows Link 原生客户端：直接经 WebView2 通道弹出原生同 Cookie 窗口（绝不弹外部浏览器）
    if (window.chrome && window.chrome.webview && typeof window.chrome.webview.postMessage === "function") {
      try {
        window.chrome.webview.postMessage(`popout:${fullUrl}`);
        return true;
      } catch {}
    }
    const popup = window.open(fullUrl, name, `popup=yes,width=${w},height=${h},left=${left},top=${top},resizable=yes`);
    if (!popup) {
      toast("浏览器拦截了新窗口，请允许本站点弹出窗口后重试", "warn");
      return false;
    }
    try { popup.focus(); } catch {}
    return true;
  }

  function openDetachedWindow(nodeId, displayIdx = 0, multiView = false, dropPos = null, customSize = null) {
    const targetNode = nodeId || state.nodeId;
    const url = `${location.origin}/?mode=rdp&node=${encodeURIComponent(targetNode)}&display=${displayIdx}${multiView ? "&view=all" : ""}`;
    const name = `link_rdp_${targetNode}_${displayIdx}_${Date.now().toString(36)}`;
    return launchNativeOrBrowserPopup(url, name, dropPos, customSize);
  }

  // 一键将多显示器分别拆成多个独立 OS 窗口（非同窗竖杠拼屏），摆放在桌面上可直接跨窗拖动远端窗口
  function openAllDisplaysAsSeparateWindows() {
    const displays = state.displays || [];
    if (displays.length < 2) {
      toast("当前设备只有 1 块显示器", "info");
      return;
    }
    const availW = window.screen.availWidth || 1440;
    const availH = window.screen.availHeight || 900;
    const winW = Math.min(1180, Math.max(680, Math.floor((availW - 36) / 2)));
    const winH = Math.min(860, Math.max(540, Math.round(availH * 0.8)));
    const baseTop = Math.max(24, Math.round((availH - winH) / 2));

    let opened = 0;
    let slot = 1;
    for (const d of displays) {
      if (d.id === state.display) continue;
      // 若该显示器已在另一个独立窗口打开，直接聚焦而不重复开窗
      const existingPeer = findPeerByDisplay(state.nodeId, d.id);
      if (existingPeer) {
        broadcastPeer({ type: "focus_peer", targetWinId: existingPeer.id });
        continue;
      }
      const left = Math.min(Math.max(12, availW - winW - 12), Math.max(12, 12 + slot * (winW + 12)));
      const ok = openDetachedWindow(state.nodeId, d.id, false, { x: left, y: baseTop }, { w: winW, h: winH });
      if (ok) {
        opened += 1;
        slot += 1;
        // 主窗口标签栏同步移除已拆出的显示器标签（关闭独立窗时自动收回）
        const tid = makeRdpTabId(state.nodeId, d.id, false);
        const idx = state.desktopTabs.findIndex((t) => t.id === tid);
        if (idx >= 0 && state.desktopTabs.length > 1 && state.activeTabId !== tid) {
          state.desktopTabs.splice(idx, 1);
        }
      }
    }
    renderWorkspaceTabs();
    if (opened > 0) {
      toast(`已拉出 ${opened} 个独立显示器窗口，可自由摆放并在窗口间直接拖动远端窗口`, "success");
    } else {
      toast("另一块显示器已在独立窗口中打开，可直接把远端窗口跨窗拖过去", "info");
    }
  }

  function openDetachedChatWindow(dropPos = null) {
    const url = `${location.origin}/?mode=chat`;
    const name = `link_chat_${Date.now().toString(36)}`;
    return launchNativeOrBrowserPopup(url, name, dropPos);
  }

  function renderDisplayTabs() {
    if (!displayTabs) return;
    if (!isDesktopViewport() || state.pipMode || !state.open || !state.displays || !state.displays.length) {
      displayTabs.classList.add("hidden");
      return;
    }
    displayTabs.classList.remove("hidden");
    const dispHtml = state.displays.map((d) => {
      const active = d.id === state.display;
      const shortName = d.primary ? "主显示器" : `显示器 ${d.id + 1}`;
      const sizeStr = (d.width && d.height) ? `${d.width}×${d.height}` : "";
      return `
        <div class="rdp-dtab ${active ? "active" : ""}" role="tab" data-dtab-display="${d.id}" title="单击切换显示器 · 向下拖出或点 ↗ 拆为独立窗口">
          <span>🖥 ${esc(shortName)}</span>
          ${sizeStr ? `<span class="rdp-dtab-sub">${esc(sizeStr)}</span>` : ""}
          <button type="button" class="rdp-dtab-pop" data-dtab-pop="${d.id}" title="将「${esc(shortName)}」拆出为独立窗口">↗</button>
        </div>
      `;
    }).join("");

    let popAllBtn = "";
    if (state.displays.length > 1) {
      popAllBtn = `
        <button type="button" class="rdp-dtab rdp-dtab-action" data-dtab-pop-all="1" title="把其他显示器也拉成独立窗口，自由摆放并支持窗口间直接拖动远端窗口">⧉ 独立双窗</button>
      `;
    }
    displayTabs.innerHTML = dispHtml + popAllBtn;
  }

  function teardownMultiPanes() {
    for (const p of state.multiPanes) {
      if (p.ws) {
        try { p.ws.onclose = null; p.ws.onerror = null; p.ws.onmessage = null; p.ws.close(); } catch {}
      }
      if (p.decoder) {
        try { p.decoder.close(); } catch {}
      }
    }
    state.multiPanes = [];
    if (multiGrid) {
      multiGrid.innerHTML = "";
      multiGrid.classList.add("hidden");
    }
    viewport.classList.remove("hidden");
  }

  function createPaneDecoder(pane) {
    pane.decoder = null;
    pane.decoderCodecStr = "";
    pane.decoderWaitingKey = true;
    pane.decodeChain = Promise.resolve();

    const resetDec = () => {
      if (pane.decoder) {
        try { pane.decoder.close(); } catch {}
        pane.decoder = null;
      }
      pane.decoderCodecStr = "";
      pane.decoderWaitingKey = true;
    };

    pane.handleBinary = (arrayBuf) => {
      if (!(arrayBuf instanceof ArrayBuffer) || arrayBuf.byteLength < 16) return;
      const view = new DataView(arrayBuf);
      const m0 = view.getUint8(0), m1 = view.getUint8(1);
      if (m0 === 0x4D && m1 === 0x56 && supportsWebCodecs) {
        const isKey = (view.getUint8(2) & 1) !== 0;
        const w = view.getUint16(8, false);
        const h = view.getUint16(10, false);
        const tsMs = view.getUint32(12, false);
        const nalBytes = new Uint8Array(arrayBuf, 16);
        if (!nalBytes.byteLength) return;
        if (pane.decoderWaitingKey && !isKey) return;
        if (isKey) {
          const codecStr = parseAvcCodecFromAnnexB(nalBytes);
          if (!pane.decoder || pane.decoder.state !== "configured" || pane.decoderCodecStr !== codecStr) {
            resetDec();
            try {
              const dec = new VideoDecoder({
                output: (frame) => {
                  try {
                    if (!state.open || !state.multiView || !state.multiPanes.includes(pane) || pane.decoder !== dec || pane.failed) return;
                    const fw = frame.displayWidth || frame.codedWidth || w;
                    const fh = frame.displayHeight || frame.codedHeight || h;
                    if (pane.canvas.width !== fw || pane.canvas.height !== fh) {
                      pane.canvas.width = fw;
                      pane.canvas.height = fh;
                    }
                    pane.ctx.drawImage(frame, 0, 0, fw, fh);
                    pane.ready = true;
                    markFirstFrameReady();
                    state.windowFrames += 1;
                  } finally {
                    frame.close();
                  }
                },
                error: () => { resetDec(); },
              });
              dec.configure({ codec: codecStr, optimizeForLatency: true, hardwareAcceleration: "prefer-hardware" });
              pane.decoder = dec;
              pane.decoderCodecStr = codecStr;
            } catch {
              resetDec();
              return;
            }
          }
          pane.decoderWaitingKey = false;
        }
        if (!pane.decoder || pane.decoder.state !== "configured") return;
        if (pane.decoder.decodeQueueSize > 3 && !isKey) {
          pane.decoderWaitingKey = true;
          return;
        }
        try {
          pane.decoder.decode(new EncodedVideoChunk({
            type: isKey ? "key" : "delta",
            timestamp: tsMs * 1000,
            data: nalBytes,
          }));
          state.totalBytes += arrayBuf.byteLength;
          state.windowBytes += arrayBuf.byteLength;
        } catch {
          pane.decoderWaitingKey = true;
        }
      } else if (m0 === 0x4D && m1 === 0x50) {
        pane.decodeChain = pane.decodeChain.then(async () => {
          const seq = view.getUint32(4, false);
          const width = view.getUint16(8, false);
          const height = view.getUint16(10, false);
          const tileCount = view.getUint16(12, false);
          let off = 16;
          const tiles = [];
          for (let i = 0; i < tileCount; i++) {
            if (off + 12 > arrayBuf.byteLength) break;
            const x = view.getUint16(off, false);
            const y = view.getUint16(off + 2, false);
            const tw = view.getUint16(off + 4, false);
            const th = view.getUint16(off + 6, false);
            const len = view.getUint32(off + 8, false);
            off += 12;
            if (off + len > arrayBuf.byteLength) break;
            tiles.push({ x, y, w: tw, h: th, blob: new Blob([arrayBuf.slice(off, off + len)], { type: "image/jpeg" }) });
            off += len;
          }
          try {
            const bitmaps = await Promise.all(tiles.map((t) => createImageBitmap(t.blob)));
            if (!state.open || !state.multiView || !state.multiPanes.includes(pane) || pane.failed || !bitmaps.length) { bitmaps.forEach((b) => b.close()); return; }
            if (pane.canvas.width !== width || pane.canvas.height !== height) {
              pane.canvas.width = width;
              pane.canvas.height = height;
            }
            for (let i = 0; i < bitmaps.length; i++) {
              pane.ctx.drawImage(bitmaps[i], tiles[i].x, tiles[i].y, tiles[i].w, tiles[i].h);
              bitmaps[i].close();
            }
            pane.ready = true;
            markFirstFrameReady();
            state.totalBytes += arrayBuf.byteLength;
            state.windowBytes += arrayBuf.byteLength;
            state.windowFrames += 1;
          } catch {}
          if (pane.ws && pane.ws.readyState === WebSocket.OPEN) {
            try { pane.ws.send(JSON.stringify({ type: "ack", seq })); } catch {}
          }
        });
      }
    };
  }

  function enterMultiView() {
    if (!isDesktopViewport() || !state.displays || state.displays.length < 2) return;
    invalidateFrame();
    teardownMultiPanes();
    state.multiView = true;
    state.zoom = 1; state.panX = 0; state.panY = 0;
    applyViewportTransform();
    viewport.classList.add("hidden");
    multiGrid.classList.remove("hidden");
    multiGrid.classList.toggle("vertical", state.multiVertical);

    // 暂停主 WS 的单屏视频流（保留主 WS 负责统一有序键鼠与音频），每个显示器各自开独立硬解画布
    closeP2P();
    sendWS({ type: "config", paused: true });

    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const panePreset = state.preset === "hd" ? "balanced" : state.preset;
    for (const d of state.displays) {
      const paneEl = document.createElement("div");
      paneEl.className = "rdp-screen-pane";
      paneEl.dataset.paneDisplay = String(d.id);

      const c = document.createElement("canvas");
      c.addEventListener("contextmenu", (e) => e.preventDefault());
      const tag = document.createElement("div");
      tag.className = "rdp-screen-tag";
      const label = d.primary ? "主显示器" : `显示器 ${d.id + 1}`;
      tag.innerHTML = `<span>${esc(label)}</span><button type="button" data-pane-pop="${d.id}" title="拆出独立窗">↗</button>`;
      paneEl.appendChild(c);
      paneEl.appendChild(tag);
      multiGrid.appendChild(paneEl);

      const pane = {
        display: d.id,
        el: paneEl,
        canvas: c,
        ctx: c.getContext("2d", { alpha: false }),
        ws: null,
      };
      createPaneDecoder(pane);

      const u = `${proto}//${location.host}/hub/api/rdp/ws?node=${encodeURIComponent(state.nodeId)}&preset=${encodeURIComponent(panePreset)}&display=${d.id}&codec=${state.activeCodec}`;
      const pws = new WebSocket(u);
      pws.binaryType = "arraybuffer";
      const failPane = (message) => {
        if (pane.failed || !state.multiPanes.includes(pane)) return;
        pane.failed = true;
        pane.ready = false;
        releaseAllInputs();
        pane.ctx.clearRect(0, 0, c.width, c.height);
        const retry = document.createElement("button");
        retry.type = "button";
        retry.className = "rdp-state-chip";
        retry.textContent = `${label} 已断开 · 重连双屏`;
        retry.title = message;
        retry.addEventListener("click", () => enterMultiView());
        pane.el.appendChild(retry);
      };
      pws.onmessage = (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          if (!pane.failed) pane.handleBinary(ev.data);
        } else {
          const msg = JSON.parse(ev.data);
          if (msg.type === "rdp.error") failPane(msg.message || "画面中断");
        }
      };
      pws.onclose = () => failPane("画面通道已断开");
      pane.ws = pws;
      state.multiPanes.push(pane);
    }
    syncDeviceUI();
  }

  function exitMultiView(targetDisplay = state.display) {
    if (!state.multiView) return;
    state.multiView = false;
    state.display = targetDisplay;
    teardownMultiPanes();
    requestDisplay(targetDisplay);
  }

  function requestDisplay(display) {
    invalidateFrame();
    if (!state.p2pActive && state.pc) closeP2P();
    state.display = display;
    state.paused = false;
    state.autoPausedByHide = false;
    setStreamLabel("切换中", "");
    showStatus("正在切换显示器", "等待新画面，期间不会接收键鼠输入", { loading: true });
    startConnectWatchdog(state.ws, "display");
    sendControl({ type: "config", paused: false, display, preset: state.preset, codec: state.activeCodec, requestKeyframe: true });
    syncDeviceUI();
    if (!state.standalone) syncDesktopTabsOnOpen();
  }

  // 初次连接沿用用户原来的偏好，之后只读写目标电脑自己的设置。
  const defaultPrefs = {
    preset:state.preset, touchMode:state.touchMode, naturalScroll:state.naturalScroll,
    swapWinCtrlToMacCmd:state.swapWinCtrlToMacCmd, zoom:1, scaleNative:false, autoHide:false, autoQuality:false
  };
  const prefsKey = () => "link.remote." + state.nodeId;
  function savePrefs() {
    const prefs = {};
    for (const k of Object.keys(defaultPrefs)) prefs[k] = state[k];
    if (state.autoQuality) prefs.preset = "balanced";
    try { localStorage.setItem(prefsKey(), JSON.stringify(prefs)); }
    catch { toast("无法保存此设备的远控设置","error"); }
  }
  function loadPrefs() {
    let prefs;
    try { prefs = JSON.parse(localStorage.getItem(prefsKey())); }
    catch { toast("无法读取此设备的远控设置","error"); }
    for (const k of Object.keys(defaultPrefs)) state[k] = prefs?.[k] ?? defaultPrefs[k];
    syncPresetButtons();
    syncKeymapUI();
    syncScaleUI();
    syncBarMode();
  }
  let hideTimer;
  function syncBarMode() {
    clearTimeout(hideTimer);
    document.body.classList.remove("link-autohide");
    $("rdp-autohide-btn").textContent = "自动收起工具栏：" + (state.autoHide ? "开" : "关");
    if (!state.autoHide || !state.open || !isDesktopViewport()) return;
    hideTimer = setTimeout(() => {
      if (overlay.classList.contains("hidden") || state.pipMode) return;
      if (state.activeButtons || state.heldKeys.size || linkTabbar.matches(":hover,:focus-within") ||
          LinkFocus.blocked() || [filesPopover,clipPopover,devicePopover].some(el => !el.classList.contains("hidden"))) {
        syncBarMode();
        return;
      }
      document.body.classList.add("link-autohide");
    },2800);
  }
  $("rdp-autohide-btn").onclick = () => {
    state.autoHide = !state.autoHide;
    savePrefs();
    syncBarMode();
  };
  window.addEventListener("pointermove", e => {
    if (state.open && state.autoHide && !state.activeButtons && e.clientY < 6 && e.pointerType === "mouse") syncBarMode();
  });

  function syncPresetButtons() {
    const mode = state.autoQuality ? "auto" : state.preset;
    overlay.querySelectorAll("[data-rdp-preset]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpPreset === mode);
    });
    document.querySelectorAll("[data-rdp-bar-preset]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpBarPreset === mode);
    });
  }

  function syncPauseUI() {
    const showPause = state.paused && !overlay.classList.contains("hidden") && state.hasFrame;
    $("rdp-resume").classList.toggle("hidden", !showPause);
    $("rdp-view-only").classList.toggle("hidden", !state.readOnly || !state.hasFrame || showPause);
    overlay.classList.toggle("input-locked", state.paused || state.readOnly || !state.hasFrame);
    if (showPause) setStreamLabel("已暂停", "paused");
    pauseBtn.classList.toggle("active", state.paused);
    pauseBtn.querySelector(".rdp-ico-pause")?.classList.toggle("hidden", state.paused);
    pauseBtn.querySelector(".rdp-ico-play")?.classList.toggle("hidden", !state.paused);
    if (popPauseBtn) {
      popPauseBtn.textContent = state.paused ? "恢复画面" : "暂停画面";
      popPauseBtn.classList.toggle("rdp-btn-accent", state.paused);
    }
  }

  function syncHudCollapseUI() {
    overlay.classList.toggle("hud-collapsed", state.hudCollapsed && !state.pipMode);
    miniPill.classList.toggle("hidden", !state.hudCollapsed || state.pipMode);
    if (state.hudCollapsed) {
      closePopovers();
      vkbdPanel.classList.add("hidden");
      vkbdToggleBtn.classList.remove("active");
    }
    renderDisplayTabs();
  }

  function setPipMode(enable) {
    if (enable) releaseAllInputs();
    state.pipMode = enable;
    overlay.classList.toggle("pip-mode", enable);
    pipBar.classList.toggle("hidden", !enable);
    if (enable) {
      document.body.classList.remove("rdp-active");
      closePopovers();
      vkbdPanel.classList.add("hidden");
      textBar.classList.add("hidden");
      state.zoom = 1;
      state.panX = 0;
      state.panY = 0;
      applyViewportTransform();
    } else {
      document.body.classList.add("rdp-active");
      overlay.style.left = "";
      overlay.style.top = "";
      overlay.style.right = "";
      overlay.style.bottom = "";
      overlay.style.width = "";
      overlay.style.height = "";
    }
    syncPrivacyUI();
    syncHudCollapseUI();
  }

  function syncTouchModeUI() {
    overlay.querySelectorAll("[data-rdp-touch]").forEach((btn) => {
      btn.classList.toggle("active", btn.dataset.rdpTouch === state.touchMode);
    });
    if (state.touchMode === "trackpad" && state.hasFrame && !state.pipMode) {
      virtualCursor.classList.remove("hidden");
      updateVirtualCursorPos();
    } else {
      virtualCursor.classList.add("hidden");
    }
    rightClickBtn.classList.toggle("armed", state.rightClickArmed);
  }

  // ==================== IMA-ADPCM 低延迟音频解码器 (Web Audio API) ====================
  const ADPCM_STEPS = [
    7,8,9,10,11,12,13,14,16,17,19,21,23,25,28,31,34,37,41,45,50,55,60,66,73,80,88,97,107,118,130,143,
    157,173,190,209,230,253,279,307,337,371,408,449,494,544,598,658,724,796,876,963,1060,1166,1282,1411,
    1552,1707,1878,2066,2272,2499,2749,3024,3327,3660,4026,4428,4871,5358,5894,6484,7132,7845,8630,9493,
    10442,11487,12635,13899,15289,16818,18500,20350,22385,24623,27086,29794,32767
  ];
  const ADPCM_IDX = [-1,-1,-1,-1,2,4,6,8,-1,-1,-1,-1,2,4,6,8];
  let audioCtx = null;
  let audioNextTime = 0;

  function ensureAudioContext() {
    if (!audioCtx) {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (AC) audioCtx = new AC();
    }
    if (audioCtx && audioCtx.state === "suspended") {
      audioCtx.resume().catch(() => {});
    }
    return audioCtx;
  }

  function playAdpcmPacket(arrayBuf) {
    if (!state.audioEnabled || arrayBuf.byteLength < 12) return;
    const ac = ensureAudioContext();
    if (!ac) return;
    const dv = new DataView(arrayBuf);
    const sampleRate = dv.getUint16(4, false) || 24000;
    let predictor = dv.getInt16(6, false);
    let stepIndex = clamp(dv.getUint8(8), 0, 88);
    const sampleCount = dv.getUint16(10, false);
    if (sampleCount <= 0 || sampleCount > 8192) return;

    const pcm = new Float32Array(sampleCount);
    pcm[0] = predictor / 32768;
    const data = new Uint8Array(arrayBuf, 12);

    for (let i = 1; i < sampleCount; i++) {
      const nibIdx = i - 1;
      const byteVal = data[nibIdx >> 1] || 0;
      const code = (nibIdx & 1) === 0 ? (byteVal & 0x0F) : ((byteVal >> 4) & 0x0F);
      const step = ADPCM_STEPS[stepIndex];
      let diff = step >> 3;
      if (code & 4) diff += step;
      if (code & 2) diff += step >> 1;
      if (code & 1) diff += step >> 2;
      predictor = (code & 8) ? (predictor - diff) : (predictor + diff);
      predictor = clamp(predictor, -32768, 32767);
      stepIndex = clamp(stepIndex + ADPCM_IDX[code], 0, 88);
      pcm[i] = predictor / 32768;
    }

    const buf = ac.createBuffer(1, sampleCount, sampleRate);
    buf.getChannelData(0).set(pcm);
    const src = ac.createBufferSource();
    src.buffer = buf;
    src.connect(ac.destination);

    const now = ac.currentTime;
    if (audioNextTime < now || audioNextTime - now > 0.22) {
      audioNextTime = now + 0.035;
    }
    src.start(audioNextTime);
    audioNextTime += buf.duration;
  }

  // ==================== WebCodecs H.264 硬件解码器 (MV 包) ====================
  const decodeAt = new Map();
  function resetH264Decoder() {
    decodeAt.clear();
    if (state.decoder) {
      try { state.decoder.close(); } catch {}
      state.decoder = null;
    }
    state.decoderCodecStr = "";
    state.decoderW = 0;
    state.decoderH = 0;
    state.decoderErrorCount = 0;
    state.decoderWaitingKey = true;
  }

  function parseAvcCodecFromAnnexB(bytes) {
    // 扫描 SPS NAL (type 7)，提取 profile_idc / constraints / level_idc 拼装精确 avc1.PPCCLL
    for (let i = 0; i < bytes.length - 6; i++) {
      let sc = 0;
      if (bytes[i] === 0 && bytes[i + 1] === 0 && bytes[i + 2] === 1) sc = 3;
      else if (bytes[i] === 0 && bytes[i + 1] === 0 && bytes[i + 2] === 0 && bytes[i + 3] === 1) sc = 4;
      if (sc > 0 && (bytes[i + sc] & 0x1F) === 7) {
        const p = bytes[i + sc + 1].toString(16).padStart(2, "0").toUpperCase();
        const c = bytes[i + sc + 2].toString(16).padStart(2, "0").toUpperCase();
        const l = bytes[i + sc + 3].toString(16).padStart(2, "0").toUpperCase();
        return `avc1.${p}${c}${l}`;
      }
    }
    return "avc1.42E01F";
  }

  function handleH264Packet(arrayBuf) {
    if (!supportsWebCodecs || arrayBuf.byteLength <= 16) return;
    const view = new DataView(arrayBuf);
    const isKey = (view.getUint8(2) & 1) !== 0;
    const width = view.getUint16(8, false);
    const height = view.getUint16(10, false);
    const tsMs = view.getUint32(12, false);
    const nalBytes = new Uint8Array(arrayBuf, 16);

    if (!state.decoder || state.decoder.state === "closed" || (isKey && (width !== state.decoderW || height !== state.decoderH))) {
      if (!isKey) return;
      const codecStr = parseAvcCodecFromAnnexB(nalBytes);
      resetH264Decoder();
      try {
        const dec = new VideoDecoder({
          output: (frame) => {
            if (!state.open || state.decoder !== dec) { frame.close(); return; }
            const fw = frame.displayWidth || width;
            const fh = frame.displayHeight || height;
            if (canvas.width !== fw || canvas.height !== fh) {
              canvas.width = fw;
              canvas.height = fh;
              state.streamW = fw;
              state.streamH = fh;
              fitRemoteFrame();
            }
            ctx.drawImage(frame, 0, 0, fw, fh);
            const start = decodeAt.get(frame.timestamp);
            if (start !== undefined) sampleDecode(start);
            decodeAt.delete(frame.timestamp);
            frame.close();
            state.decoderErrorCount = 0;
            markFirstFrameReady();
            state.windowFrames += 1;
          },
          error: () => {
            if (state.decoder !== dec) return;
            resetH264Decoder();
            // 硬件解码异常时透明切回 JPEG 脏瓦片
            if (state.open && state.activeCodec === "h264") {
              state.activeCodec = "jpeg";
              syncTransportBadge();
              sendControl({ type: "config", codec: "jpeg", requestKeyframe: true });
              toast("浏览器 H.264 解码异常，已自动切换为 JPEG 脏瓦片模式", "warn");
            }
          },
        });
        dec.configure({
          codec: codecStr,
          optimizeForLatency: true,
          hardwareAcceleration: "prefer-hardware",
        });
        state.decoder = dec;
        state.decoderCodecStr = codecStr;
        state.decoderW = width;
        state.decoderH = height;
        state.decoderErrorCount = 0;
        state.decoderWaitingKey = false;
      } catch {
        resetH264Decoder();
        state.activeCodec = "jpeg";
        syncTransportBadge();
        sendControl({ type: "config", codec: "jpeg", requestKeyframe: true });
        toast("浏览器无法初始化 H.264 解码器，已切换为 JPEG 脏瓦片模式", "warn");
        return;
      }
    }

    if (state.decoderWaitingKey && !isKey) return;
    if (state.decoder.decodeQueueSize > 3 && !isKey) {
      quality.backlog = true;
      state.decoderWaitingKey = true;
      sendControl({type:"config",requestKeyframe:true});
      return;
    }
    if (isKey) state.decoderWaitingKey = false;

    try {
      if (decodeAt.size > 32) decodeAt.delete(decodeAt.keys().next().value);
      decodeAt.set(tsMs*1000,performance.now());
      state.decoder.decode(new EncodedVideoChunk({
        type: isKey ? "key" : "delta",
        timestamp: tsMs * 1000,
        data: nalBytes,
      }));
      state.totalBytes += arrayBuf.byteLength;
      state.windowBytes += arrayBuf.byteLength;
    } catch {
      state.decoderWaitingKey = true;
      state.decoderErrorCount = (state.decoderErrorCount || 0) + 1;
      if (state.decoderErrorCount >= 2 && state.open && state.activeCodec === "h264") {
        resetH264Decoder();
        state.activeCodec = "jpeg";
        syncTransportBadge();
        sendControl({ type: "config", codec: "jpeg", requestKeyframe: true });
        toast("浏览器 H.264 解码连续失败，已切换为 JPEG 脏瓦片模式", "warn");
      }
    }
  }

  // ==================== JPEG 脏瓦片解码器 (MP 包) ====================
  async function handleJpegPacket(arrayBuf, epoch) {
    const started = performance.now();
    if (epoch !== state.frameEpoch || arrayBuf.byteLength < 16) return;
    const view = new DataView(arrayBuf);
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
      if (!state.open || epoch !== state.frameEpoch) {
        bitmaps.forEach((b) => b.close());
        return;
      }
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width;
        canvas.height = height;
        state.streamW = width;
        state.streamH = height;
        fitRemoteFrame();
      }
      for (let i = 0; i < bitmaps.length; i++) {
        const t = tiles[i];
        ctx.drawImage(bitmaps[i], t.x, t.y, t.w, t.h);
        bitmaps[i].close();
      }
      sampleDecode(started);
      markFirstFrameReady();
      state.totalBytes += arrayBuf.byteLength;
      state.windowBytes += arrayBuf.byteLength;
      state.windowFrames += 1;
    } catch {
      // 解码失败不能标记首帧就绪；仍允许同一视频流发送后续帧。
    } finally {
      if (epoch === state.frameEpoch) sendWS({ type: "ack", seq });
    }
  }

  // ==================== 统一二进制包分发（支持 MV / MP / MA / MC 分片重组） ====================
  function dispatchBinaryPacket(arrayBuf) {
    if (!(arrayBuf instanceof ArrayBuffer) || arrayBuf.byteLength < 4) return;
    const view = new DataView(arrayBuf);
    const m0 = view.getUint8(0);
    const m1 = view.getUint8(1);

    // MC: P2P DataChannel 大帧分片重组
    if (m0 === 0x4D && m1 === 0x43 && arrayBuf.byteLength > 6) {
      const msgId = view.getUint16(2, false);
      const idx = view.getUint8(4);
      const total = view.getUint8(5);
      let entry = state.mcChunks.get(msgId);
      if (!entry) {
        if (state.mcChunks.size > 12) state.mcChunks.clear();
        entry = { parts: new Array(total), got: 0, total };
        state.mcChunks.set(msgId, entry);
      }
      if (!entry.parts[idx]) {
        entry.parts[idx] = new Uint8Array(arrayBuf, 6);
        entry.got++;
      }
      if (entry.got === entry.total) {
        state.mcChunks.delete(msgId);
        let sum = 0;
        for (const p of entry.parts) sum += p.byteLength;
        const merged = new Uint8Array(sum);
        let pos = 0;
        for (const p of entry.parts) { merged.set(p, pos); pos += p.byteLength; }
        dispatchBinaryPacket(merged.buffer);
      }
      return;
    }

    if (m0 === 0x4D && m1 === 0x56) { // MV: H.264 Video
      handleH264Packet(arrayBuf);
    } else if (m0 === 0x4D && m1 === 0x50) { // MP: Dirty-Tile JPEG
      const epoch = state.frameEpoch;
      state.decodeChain = state.decodeChain.then(() => handleJpegPacket(arrayBuf, epoch));
    } else if (m0 === 0x4D && m1 === 0x41) { // MA: IMA-ADPCM Audio
      playAdpcmPacket(arrayBuf);
    }
  }

  // ==================== WebRTC P2P 打洞引擎（直连成功零云流量，失败无缝云中转） ====================
  function closeP2P() {
    clearP2PAutoTimer();
    if (state.p2pTimer) { clearTimeout(state.p2pTimer); state.p2pTimer = null; }
    if (state.p2pFrameWatchdog) { clearTimeout(state.p2pFrameWatchdog); state.p2pFrameWatchdog = null; }
    state.p2pGotFrame = false;
    if (state.dc) {
      try { state.dc.onopen = null; state.dc.onclose = null; state.dc.onmessage = null; state.dc.close(); } catch {}
      state.dc = null;
    }
    if (state.pc) {
      try { state.pc.oniceconnectionstatechange = null; state.pc.close(); } catch {}
      state.pc = null;
    }
    state.p2pActive = false;
    state.p2pStatus = "relay";
    state.mcChunks.clear();
    syncTransportBadge();
  }

  function onDirectLost() {
    const active = state.p2pActive;
    if (active) releaseAllInputs();
    closeP2P();
    if (!active || !state.open) return;
    if (!hasControlChannel()) return onTransportLost();
    if (state.paused || !inForeground()) return;
    invalidateFrame();
    setStreamLabel("恢复中", "paused");
    showStatus("直连中断", "正在恢复云端中转画面", { loading: true });
    startConnectWatchdog(state.ws);
    sendWS({ type: "config", paused: false, codec: state.activeCodec, preset: state.preset, display: state.display, requestKeyframe: true });
    if (state.audioEnabled) sendWS({ type: "audio", enabled: true });
  }

  async function attemptP2PDirect(manual = false) {
    if (!inForeground() || !state.hasFrame || state.paused || state.multiView || state.p2pActive || typeof window.RTCPeerConnection !== "function") return;
    closeP2P();
    state.p2pStatus = "trying";
    syncTransportBadge();
    if (manual) toast("正在尝试 WebRTC STUN/ICE 打洞直连...", "info");

    let pc;
    try {
      pc = new RTCPeerConnection({
        iceServers: [
          { urls: "stun:stun.miwifi.com:3478" },
          { urls: "stun:stun.qq.com:3478" },
          { urls: "stun:stun.l.google.com:19302" },
        ],
      });
      state.pc = pc;
      const dc = pc.createDataChannel("rdp", { ordered: true });
      dc.binaryType = "arraybuffer";
      state.dc = dc;

      dc.onopen = () => {
        if (!state.open || dc !== state.dc) return;
        if (!inForeground() || state.paused || state.multiView || state.heldKeys.size || state.activeButtons || touchState) {
          closeP2P();
          return;
        }
        resetFrameDecoders();
        if (state.p2pTimer) { clearTimeout(state.p2pTimer); state.p2pTimer = null; }
        state.p2pActive = true;
        state.p2pGotFrame = false;
        // P2P 打通！立刻暂停云端中转（云端带宽降为 0 KB/s），由 P2P DataChannel 接管画面/音频/键鼠
        sendWS({ type: "config", paused: true });
        sendWS({ type: "audio", enabled: false });
        if (state.audioEnabled) {
          try { dc.send(JSON.stringify({ type: "audio", enabled: true })); } catch {}
        }
        // 监控 P2P 首帧：若 4.5 秒内未收到任何画面包，主动切回云端中转防止黑屏假死
        state.p2pFrameWatchdog = setTimeout(() => {
          state.p2pFrameWatchdog = null;
          if (state.open && dc === state.dc && state.p2pActive && !state.p2pGotFrame) {
            onDirectLost();
          }
        }, 4500);
        syncTransportBadge();
      };

      dc.onmessage = (ev) => {
        if (dc !== state.dc || !state.open) return;
        if (ev.data instanceof ArrayBuffer) {
          dispatchBinaryPacket(ev.data);
        } else if (typeof ev.data === "string" && state.p2pActive) {
          let msg;
          try { msg = JSON.parse(ev.data); } catch { return; }
          if (msg.type === "rdp.inputAck") recordInputAck(msg, true);
          if (msg.type === "rdp.inputError") {
            state.hasExplicitError = true;
            invalidateFrame();
            closeP2P();
            stopStatsTimer();
            setStreamLabel("输入中断", "error");
            showStatus("直连输入中断", msg.message, { loading: false, retry: true });
          }
        }
      };

      dc.onclose = () => {
        if (dc === state.dc) onDirectLost();
      };

      pc.oniceconnectionstatechange = () => {
        if (pc !== state.pc) return;
        if (pc.iceConnectionState === "failed" || pc.iceConnectionState === "disconnected") {
          onDirectLost();
        }
      };

      const offer = await pc.createOffer();
      await pc.setLocalDescription(offer);

      // 等待最多 2.2s 收集本机与 STUN 候选地址
      await new Promise((resolve) => {
        if (pc.iceGatheringState === "complete") return resolve();
        const t = setTimeout(resolve, 2200);
        pc.addEventListener("icegatheringstatechange", () => {
          if (pc.iceGatheringState === "complete") { clearTimeout(t); resolve(); }
        });
      });
      if (!state.open || pc !== state.pc) return;

      const resp = await fetch(`/hub/api/rdp/p2p/offer?node=${encodeURIComponent(state.nodeId)}`, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          type: pc.localDescription.type,
          sdp: pc.localDescription.sdp,
          preset: state.preset,
          display: state.display,
          codec: state.activeCodec,
        }),
      });
      const ans = await resp.json();
      if (!resp.ok || !ans.sdp) throw new Error(ans.error || "P2P 信令不可用");
      if (!state.open || pc !== state.pc) return;
      await pc.setRemoteDescription({ type: ans.type || "answer", sdp: ans.sdp });
      if (pc !== state.pc) return;

      // 6 秒内未打通则干净释放，保持云端中转不受任何影响
      state.p2pTimer = setTimeout(() => {
        if (!state.p2pActive && pc === state.pc) {
          closeP2P();
          if (manual) toast("当前网络 NAT 限制无法直连打洞，继续保持云端 H.264 流畅中转", "info");
        }
      }, 6000);
    } catch (err) {
      if (pc && state.pc !== pc) return;
      closeP2P();
      if (manual) toast(`P2P 尝试未成功：${err.message || "保持云端中转"}`, "info");
    }
  }

  // ==================== 通道发送封装（自动优先走 P2P，否则走云端 WSS） ====================
  function sendWS(obj) {
    if (state.ws?.readyState !== WebSocket.OPEN) return false;
    try { state.ws.send(JSON.stringify(obj)); return true; } catch { return false; }
  }

  function hasControlChannel() {
    return state.p2pActive ? state.dc?.readyState === "open" : state.ws?.readyState === WebSocket.OPEN;
  }

  function inForeground() {
    return state.open && !overlay.classList.contains("hidden") && !document.hidden && !state.appPaused && !state.autoPausedByHide;
  }

  function canControl() {
    return !LinkFocus.blocked() && inForeground() && !state.pipMode && !state.paused && !state.readOnly && state.hasFrame &&
      !state.hasExplicitError && hasControlChannel() && annotateLayer.classList.contains("hidden");
  }

  function writeControl(obj) {
    if (state.p2pActive) {
      if (state.dc?.readyState !== "open") return false;
      try { state.dc.send(JSON.stringify(obj)); return true; } catch { return false; }
    }
    return sendWS(obj);
  }

  function recordInputAck(msg, direct) {
    const probe = state.inputProbe;
    if (!probe || msg.inputSeq !== probe.seq || probe.direct !== direct || state.p2pActive !== direct) return;
    const now = performance.now();
    state.inputLatency = { ms: Math.round(now - probe.at), at: now, direct };
    state.inputProbe = null;
  }

  function sendControl(obj) {
    // 暂停、后台、断线和只读画面均不可向远端注入操作；流配置和松键单独处理。
    if (obj.type === "config" || obj.type === "audio") return writeControl(obj);
    if (!canControl()) return false;
    if (obj.action !== "move") flushPendingMouseMove();
    if (obj.action !== "wheel" && state.wheelTarget) flushWheel();
    // 只抽样序号和往返时间；这是电脑处理输入的回执，不是画面渲染延迟。
    const now = performance.now();
    if ((!state.inputProbe || now - state.inputProbe.at > 4000) &&
        (!state.inputLatency || now - state.inputLatency.at >= 500)) {
      const seq = ++state.inputSeq;
      if (!writeControl({ ...obj, inputSeq: seq })) return false;
      state.inputProbe = { seq, at: now, direct: state.p2pActive };
      return true;
    }
    return writeControl(obj);
  }

  function extractMouseMods(e) {
    if (!e) return {};
    const swap = !isClientMac && state.targetOs === "macos" && state.swapWinCtrlToMacCmd;
    let ctrl = Boolean(e.ctrlKey);
    let meta = Boolean(e.metaKey);
    if (swap && ctrl && !state.rightCtrlHeld) {
      meta = true;
      ctrl = false;
    }
    return { ctrl, alt: Boolean(e.altKey), shift: Boolean(e.shiftKey), meta };
  }

  function cancelPendingMouseMove() {
    if (state.pendingMoveTimer) {
      clearTimeout(state.pendingMoveTimer);
      state.pendingMoveTimer = null;
    }
    state.pendingMove = null;
  }

  function flushPendingMouseMove() {
    if (state.pendingMoveTimer) {
      clearTimeout(state.pendingMoveTimer);
      state.pendingMoveTimer = null;
    }
    if (state.pendingMove) {
      const p = state.pendingMove;
      state.pendingMove = null;
      state.lastMoveAt = performance.now();
      sendControl(p);
    }
  }

  function sendMouse(action, nx, ny, extra = {}) {
    const targetDisplay = (typeof extra.display === "number") ? extra.display : state.display;
    sendControl({
      type: "mouse",
      display: targetDisplay,
      action,
      x: Number(nx.toFixed(4)),
      y: Number(ny.toFixed(4)),
      ...extra,
    });
  }

  function sendMouseMoveThrottled(nx, ny, extra = {}) {
    const targetDisplay = (typeof extra.display === "number") ? extra.display : state.display;
    const payload = {
      type: "mouse",
      display: targetDisplay,
      action: "move",
      x: Number(nx.toFixed(4)),
      y: Number(ny.toFixed(4)),
      ...extra,
    };
    // 移动与拖拽都按约 60Hz 发送；第一条立即送达，最后一个位置不丢。
    const interval = 16;
    const now = performance.now();
    const remain = interval - (now - state.lastMoveAt);
    if (remain <= 0) {
      if (state.pendingMoveTimer) {
        clearTimeout(state.pendingMoveTimer);
        state.pendingMoveTimer = null;
      }
      state.pendingMove = null;
      state.lastMoveAt = now;
      sendControl(payload);
    } else {
      state.pendingMove = payload;
      if (!state.pendingMoveTimer) {
        state.pendingMoveTimer = setTimeout(() => {
          state.pendingMoveTimer = null;
          flushPendingMouseMove();
        }, remain);
      }
    }
  }

  function releaseAllInputs() {
    cancelPendingMouseMove();
    cancelScrollMomentum();
    clearLongPress();
    clearTimeout(state.wheelTimer);
    clearTimeout(state.touchWheelTimer);
    state.wheelTimer = state.touchWheelTimer = null;
    state.wheelTarget = null;
    state.lastMoveAt = state.lastWheelAt = state.lastTouchWheelAt = -Infinity;
    state.wheelAccX = state.wheelAccY = state.touchWheelAccX = state.touchWheelAccY = 0;
    // Windows 的 release_all 只松鼠标，修饰键需要沿原通道显式抬起。
    for (const key of Array.from(state.heldKeys.values()).reverse()) {
      writeControl({ ...key, action: "up", ctrl: false, shift: false, alt: false, meta: false });
    }
    if (state.activeButtons || touchState?.draggingRemote) writeControl({ type: "mouse", action: "release_all" });
    state.activeButtons = 0;
    state.heldKeys.clear();
    state.rightCtrlHeld = state.rightClickArmed = false;
    state.lastPeerDrop = state.remoteHandoff = touchState = null;
    lastTapTime = 0;
    virtualCursor.classList.remove("dragging");
    hideGestureBadge();
    state.vkMods = { ctrl: 0, alt: 0, shift: 0, meta: 0 };
    syncVkModUI();
    syncTouchModeUI();
  }

  // 多独立窗口同设备状态广播、全局屏幕坐标校准与无缝跨窗拖窗路由
  function calibrateScreenOffset(e) {
    if (!e || typeof e.screenX !== "number" || typeof e.clientX !== "number") return;
    if (!Number.isFinite(e.screenX) || !Number.isFinite(e.clientX)) return;
    state.screenOffsetX = e.screenX - e.clientX;
    state.screenOffsetY = e.screenY - e.clientY;
    state.lastWinScreenX = window.screenX;
    state.lastWinScreenY = window.screenY;
  }

  function getCanvasScreenRect() {
    if (!state.open || state.pipMode || overlay.classList.contains("hidden")) return null;
    const r = canvas.getBoundingClientRect();
    if (!r || r.width < 20 || r.height < 20) return null;
    // 若用户移动了浏览器/客户端窗口位置，则清除旧偏移重新估算，直到下一次鼠标经过精确校准
    if (state.lastWinScreenX !== null && (window.screenX !== state.lastWinScreenX || window.screenY !== state.lastWinScreenY)) {
      state.screenOffsetX = null;
      state.screenOffsetY = null;
    }
    const ox = (state.screenOffsetX !== null)
      ? state.screenOffsetX
      : (window.screenX || 0) + Math.max(0, Math.round(((window.outerWidth || 0) - (window.innerWidth || 0)) / 2));
    const oy = (state.screenOffsetY !== null)
      ? state.screenOffsetY
      : (window.screenY || 0) + Math.max(0, (window.outerHeight || 0) - (window.innerHeight || 0));
    return {
      left: Math.round(ox + r.left),
      top: Math.round(oy + r.top),
      width: Math.round(r.width),
      height: Math.round(r.height),
    };
  }

  function broadcastPeer(msg) {
    if (!dragChannel) return;
    try {
      const payload = { from: winId, nodeId: state.nodeId, display: state.display, ts: Date.now(), ...msg };
      if ((msg.type === "hello" || msg.type === "alive") && !payload.rect) {
        payload.rect = getCanvasScreenRect();
      }
      dragChannel.postMessage(payload);
    } catch {}
  }

  function hasSiblingPeerWindow() {
    const now = Date.now();
    for (const [id, info] of state.peerWindows.entries()) {
      if (now - info.ts > 12000) state.peerWindows.delete(id);
      else if (info.nodeId === state.nodeId) return true;
    }
    return false;
  }

  function findPeerByDisplay(nodeId, displayIdx) {
    const now = Date.now();
    for (const [id, info] of state.peerWindows.entries()) {
      if (now - info.ts > 12000) { state.peerWindows.delete(id); continue; }
      if (info.nodeId === nodeId && info.display === displayIdx) return { id, ...info };
    }
    return null;
  }

  function hitTestPeerWindow(screenX, screenY) {
    if (!Number.isFinite(screenX) || !Number.isFinite(screenY)) return null;
    const now = Date.now();
    for (const [id, info] of state.peerWindows.entries()) {
      if (now - info.ts > 12000) { state.peerWindows.delete(id); continue; }
      if (info.nodeId !== state.nodeId || !info.rect || info.rect.width < 20 || info.rect.height < 20) continue;
      const rc = info.rect;
      if (screenX >= rc.left && screenX <= rc.left + rc.width && screenY >= rc.top && screenY <= rc.top + rc.height) {
        return {
          winId: id,
          display: info.display,
          nx: clamp((screenX - rc.left) / rc.width, 0, 1),
          ny: clamp((screenY - rc.top) / rc.height, 0, 1),
        };
      }
    }
    return null;
  }

  function setPeerDragHover(targetWinId) {
    const next = targetWinId || "";
    if (state.activeHoverPeerId === next) return;
    if (state.activeHoverPeerId) {
      broadcastPeer({ type: "drag_hover", targetWinId: state.activeHoverPeerId, active: false });
    }
    state.activeHoverPeerId = next;
    if (next) {
      broadcastPeer({ type: "drag_hover", targetWinId: next, active: true });
    }
  }

  if (dragChannel) {
    dragChannel.onmessage = (ev) => {
      const m = ev.data;
      if (!m || m.from === winId) return;
      if (m.type === "hello" || m.type === "alive") {
        if (m.nodeId) {
          state.peerWindows.set(m.from, {
            nodeId: m.nodeId,
            display: typeof m.display === "number" ? m.display : 0,
            rect: m.rect || null,
            ts: Date.now(),
          });
        }
        if (m.type === "hello" && state.open && state.nodeId) broadcastPeer({ type: "alive" });
      } else if (m.type === "query_rect") {
        if (state.open && state.nodeId && (!m.nodeId || m.nodeId === state.nodeId)) {
          broadcastPeer({ type: "alive" });
        }
      } else if (m.type === "bye") {
        state.peerWindows.delete(m.from);
      } else if (m.type === "drag_hover") {
        overlay.classList.toggle("peer-drag-target", Boolean(m.active && m.targetWinId === winId));
      } else if (m.type === "focus_peer") {
        if (m.targetWinId === winId) {
          try { window.focus(); } catch {}
        }
      } else if (m.type === "drag_handoff" && state.open && m.nodeId === state.nodeId) {
        state.remoteHandoff = { buttons: m.buttons || 1, button: m.button || "left", ts: Date.now() };
      } else if (m.type === "drag_done" && m.nodeId === state.nodeId) {
        state.remoteHandoff = null;
        state.activeButtons = 0;
        overlay.classList.remove("peer-drag-target");
      } else if (m.type === "tab_return" && m.tab) {
        reclaimDetachedTab(m.tab);
      }
    };
    setInterval(() => {
      if (state.open && state.nodeId) broadcastPeer({ type: "alive" });
    }, 2500);
    // 窗口在桌面上被拖动到新位置时，实时同步最新屏幕坐标给其它显示器窗口
    let lastBroadX = window.screenX;
    let lastBroadY = window.screenY;
    setInterval(() => {
      if (!state.open || !state.nodeId || !hasSiblingPeerWindow()) return;
      if (window.screenX !== lastBroadX || window.screenY !== lastBroadY) {
        lastBroadX = window.screenX;
        lastBroadY = window.screenY;
        state.screenOffsetX = null;
        state.screenOffsetY = null;
        broadcastPeer({ type: "alive" });
      }
    }, 700);
    const handleWindowUnload = () => {
      returnCurrentTabToMain();
      broadcastPeer({ type: "bye" });
    };
    window.addEventListener("pagehide", handleWindowUnload);
    window.addEventListener("beforeunload", handleWindowUnload);
  }

  // ==================== 状态条与连接生命周期 ====================
  function showStatus(title, desc, opts = {}) {
    statusTitle.textContent = title;
    statusDesc.textContent = desc || "";
    statusSpinner.classList.toggle("hidden", !opts.loading);
    statusActions.classList.toggle("hidden", !opts.retry);
    statusCard.classList.remove("hidden");
  }
  function hideStatus() { statusCard.classList.add("hidden"); }

  function setStreamLabel(label, signal) {
    for (const el of [statsEl, miniText, barStatsEl]) if (el) el.textContent = label;
    detailStats.textContent = label;
    setSignalState(signal);
  }

  // 切流后还在排队的 JPEG、分片和异步硬解回调不能让旧桌面重新变成可操作状态。
  function resetFrameDecoders() {
    resetQualitySamples();
    state.inputProbe = state.inputLatency = null;
    state.frameEpoch++;
    state.decodeChain = Promise.resolve();
    state.mcChunks.clear();
    resetH264Decoder();
  }

  function invalidateFrame() {
    releaseAllInputs();
    resetFrameDecoders();
    state.hasFrame = false;
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    syncPauseUI();
    syncTouchModeUI();
  }

  // 只比较控制端自身的时钟。输入确认不是画面回显，静止时也不能根据低帧率推断拥堵。
  let quality;
  function resetQualitySamples() {
    quality = {slow:0,fast:0,sum:0,count:0,backlog:false,changed:0,ackAt:0};
  }
  resetQualitySamples();
  function sampleDecode(start) {
    quality.sum += performance.now() - start;
    quality.count++;
  }
  function qualityDetails(ack) {
    const q = quality;
    const decode = q.count ? Math.round(q.sum/q.count) : null;
    const backlog = q.backlog;
    q.sum = q.count = 0;
    q.backlog = false;
    const input = ack && ack.at > q.ackAt ? ack.ms : null;
    if (ack) q.ackAt = ack.at;
    if (state.autoQuality && !state.paused && state.hasFrame && inForeground() && !state.multiView) {
      const slow = backlog || input > 200 || decode > 60;
      const fast = input !== null && input < 95 && decode !== null && decode < 25;
      q.slow = slow ? q.slow + 1 : 0;
      q.fast = fast ? q.fast + 1 : 0;
      if (!state.heldKeys.size && !state.activeButtons && !LinkFocus.blocked() &&
          (!q.changed || performance.now() - q.changed > 10000)) {
        const next = q.slow >= 3 ? "eco" : q.fast >= 8 ? "balanced" : null;
        if (next && state.preset !== next) {
          applyQuality(next);
          q.changed = performance.now();
          q.fast = q.slow = 0;
          toast(next === "eco" ? "自动画质 · 延迟持续偏高，已切换省流" : "自动画质 · 连接稳定，已恢复均衡","info");
        }
      }
    }
    return (decode !== null ? " · 解码绘制 " + decode + " ms" : "") +
      (backlog ? " · 解码积压" : "") + (state.autoQuality ? " · 自动/" + (state.preset === "eco" ? "省流" : "均衡") : "");
  }

  function startStatsTimer() {
    stopStatsTimer();
    state.windowBytes = 0;
    state.windowFrames = 0;
    state.statsTimer = setInterval(() => {
      if (!state.open) return;
      const totalStr = formatBytes(state.totalBytes);
      const resStr = state.streamW ? `${state.streamW}×${state.streamH}` : "--";
      const encInfo = state.activeCodec === "h264"
        ? `H.264 (${state.capabilities.encoder || "hw"})`
        : "JPEG 脏瓦片";
      const sample = state.inputLatency;
      const recent = sample && sample.direct === state.p2pActive && performance.now() - sample.at < 10000;
      const pathInfo = (state.p2pActive ? "P2P直连" : "云端中转") +
        (recent ? ` · 输入确认 ${sample.ms} ms` : "") + qualityDetails(recent ? sample : null);
      if (barStatsEl) barStatsEl.title = pathInfo;

      if (state.paused) {
        statsEl.textContent = "已暂停";
        miniText.textContent = "已暂停";
        if (barStatsEl) barStatsEl.textContent = "已暂停";
        detailStats.textContent = `${resStr} · ${encInfo} · 已暂停 · 累计 ${totalStr}`;
        setSignalState("paused");
        state.windowBytes = 0;
        state.windowFrames = 0;
        return;
      }
      const kbps = (state.windowBytes / 1024).toFixed(state.windowBytes < 10240 ? 1 : 0);
      if (state.windowFrames === 0 && state.hasFrame) {
        statsEl.textContent = "静止 0KB/s";
        miniText.textContent = "静止省流";
        if (barStatsEl) barStatsEl.textContent = "静止 0KB/s";
        detailStats.textContent = `${resStr} · ${encInfo} · ${pathInfo} · 静止零流量 · 累计 ${totalStr}`;
        setSignalState("idle");
      } else if (state.hasFrame) {
        statsEl.textContent = isDesktopViewport() ? `${state.windowFrames}fps · ${kbps}KB/s` : `${state.windowFrames} fps`;
        miniText.textContent = `${state.windowFrames} fps`;
        if (barStatsEl) barStatsEl.textContent = `${state.windowFrames}fps · ${kbps}KB/s`;
        detailStats.textContent = `${resStr} · ${encInfo} · ${pathInfo} · ${state.windowFrames} fps · ${kbps} KB/s · 累计 ${totalStr}`;
        setSignalState("live");
      }
      state.windowBytes = 0;
      state.windowFrames = 0;
    }, 1000);
  }
  function stopStatsTimer() {
    if (state.statsTimer) { clearInterval(state.statsTimer); state.statsTimer = null; }
  }

  function clearConnectWatchdog() {
    if (state.connectStage1Timer) { clearTimeout(state.connectStage1Timer); state.connectStage1Timer = null; }
    if (state.connectStage2Timer) { clearTimeout(state.connectStage2Timer); state.connectStage2Timer = null; }
  }

  function clearReconnectTimer() {
    if (state.reconnectTimer) { clearTimeout(state.reconnectTimer); state.reconnectTimer = null; }
  }

  function clearP2PAutoTimer() {
    if (state.p2pAutoTimer) { clearTimeout(state.p2pAutoTimer); state.p2pAutoTimer = null; }
  }

  function markFirstFrameReady() {
    if (state.hasExplicitError) return;
    if (state.p2pActive && !state.p2pGotFrame) {
      state.p2pGotFrame = true;
      state.p2pStatus = "connected";
      clearTimeout(state.p2pFrameWatchdog);
      state.p2pFrameWatchdog = null;
      syncTransportBadge();
    }
    clearConnectWatchdog();
    clearReconnectTimer();
    state.autoReconnectTries = 0;
    if (!state.hasFrame) {
      state.hasFrame = true;
      hideStatus();
      setStreamLabel(state.readOnly ? "仅观看" : "已连接", "live");
      syncPauseUI();
      syncTouchModeUI();
      // 首帧成功渲染后再启动后台 P2P 打洞，避免连接期争抢 DXGI 会话或过早暂停云端流
      if (state.p2pPendingAuto && state.open && !state.multiView && !state.p2pActive) {
        state.p2pPendingAuto = false;
        clearP2PAutoTimer();
        const wsRef = state.ws;
        state.p2pAutoTimer = setTimeout(() => {
          state.p2pAutoTimer = null;
          if (state.open && !state.multiView && wsRef === state.ws && !state.p2pActive) {
            attemptP2PDirect(false);
          }
        }, 1200);
      }
    }
  }

  function startConnectWatchdog(wsRef, reason = "connect") {
    clearConnectWatchdog();
    state.connectStage1Timer = setTimeout(() => {
      state.connectStage1Timer = null;
      if (!state.open || state.hasFrame || (wsRef && wsRef !== state.ws)) return;
      if (state.ws && state.ws.readyState === WebSocket.OPEN) {
        if (state.activeCodec === "h264") {
          state.activeCodec = "jpeg";
          resetH264Decoder();
          syncTransportBadge();
          sendControl({ type: "config", codec: "jpeg", requestKeyframe: true });
          showStatus(
            "正在切换兼容画面通道...",
            "H.264 硬件流 4.5 秒内未收到首帧，已自动切换为 JPEG 脏瓦片模式（也可点击下方重试）",
            { loading: true, retry: true }
          );
          toast("H.264 首帧超时，已自动切换为 JPEG 脏瓦片模式", "warn");
        } else {
          showStatus(
            reason === "display" ? "正在等待新显示器首帧..." : "等待目标电脑首帧画面...",
            "通道已连通但首帧响应较慢，可稍候或点击下方重新连接",
            { loading: true, retry: true }
          );
        }
      } else {
        showStatus(
          "远程桌面握手较慢...",
          "正在等待云端 WebSocket 握手响应，可稍候或点击下方重试",
          { loading: true, retry: true }
        );
      }
    }, 4500);

    state.connectStage2Timer = setTimeout(() => {
      state.connectStage2Timer = null;
      if (!state.open || state.hasFrame || (wsRef && wsRef !== state.ws)) return;
      disconnectWS();
      stopStatsTimer();
      setStreamLabel("超时", "error");
      showStatus(
        "远程桌面连接超时",
        "超过 10 秒未收到目标电脑首帧画面，请确认目标电脑未锁屏且网络畅通后重试",
        { loading: false, retry: true }
      );
    }, 10500);
  }

  function disconnectWS() {
    clearConnectWatchdog();
    clearReconnectTimer();
    clearP2PAutoTimer();
    if (state.ws) {
      const old = state.ws;
      state.ws = null;
      try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch {}
    }
  }

  function connect(isAutoRetry = false) {
    if (!isAutoRetry) {
      state.autoReconnectTries = 0;
    }
    invalidateFrame();
    stopStatsTimer();
    closeP2P();
    disconnectWS();
    if (state.multiView) {
      state.pendingMultiView = true;
      state.multiView = false;
      teardownMultiPanes();
    }
    state.displays = [];
    state.readOnly = false;
    state.hasExplicitError = false;
    state.p2pPendingAuto = false;
    state.paused = false;
    state.autoPausedByHide = false;
    state.audioEnabled = false;
    state.privacyActive = false;
    state.activeCodec = supportsWebCodecs ? "h264" : "jpeg";
    syncPauseUI();
    syncAudioUI();
    syncPrivacyUI();
    syncDeviceUI();
    syncPresetButtons();
    setSignalState("");
    showStatus(
      isAutoRetry ? "正在重新建立远程桌面通道..." : "正在建立远程桌面通道...",
      "优先启用 DXGI + H.264 硬件流并自动尝试 P2P 直连",
      { loading: true, retry: isAutoRetry }
    );
    setStreamLabel("连接中", "");

    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const url = `${proto}//${location.host}/hub/api/rdp/ws?node=${encodeURIComponent(state.nodeId)}&preset=${encodeURIComponent(state.preset)}&display=${state.display}&codec=${state.activeCodec}`;
    const ws = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    state.ws = ws;
    startConnectWatchdog(ws, "connect");

    ws.onopen = () => {
      if (state.ws !== ws) return;
      startStatsTimer();
    };

    ws.onmessage = (ev) => {
      if (ws !== state.ws) return;
      if (ev.data instanceof ArrayBuffer) {
        if (state.p2pActive || state.hasExplicitError || (state.multiView && new DataView(ev.data).getUint16(0) !== 0x4d41)) return;
        dispatchBinaryPacket(ev.data);
        return;
      }
      try {
        const msg = JSON.parse(ev.data);
        if (msg.type === "rdp.inputAck") return recordInputAck(msg, false);
        if (msg.type === "rdp.info") {
          state.nodeName = msg.nodeName || state.nodeId;
          state.targetOs = msg.os || "windows";
          state.displays = Array.isArray(msg.displays) ? msg.displays : [];
          state.display = typeof msg.display === "number" ? msg.display : 0;
          state.capabilities = msg.capabilities || {};
          state.readOnly = msg.permissions?.accessibility === false;
          state.activeCodec = msg.activeCodec || "jpeg";
          state.privacyActive = Boolean(msg.privacyActive);
          syncDeviceUI();
          syncPrivacyUI();
          renderVirtualKeyboard();
          syncDesktopTabsOnInfo();
          if (state.pendingMultiView && state.displays.length > 1 && isDesktopViewport()) {
            state.pendingMultiView = false;
            enterMultiView();
          }
          if (msg.permissions && msg.permissions.screenRecording && !msg.permissions.accessibility) {
            toast("提示：目标电脑仅授权了屏幕画面，尚未开启辅助功能（暂仅可观看，无法点击输入）", "info");
          }
          // 标记首帧渲染完成后再后台尝试 WebRTC P2P 打洞（避免连接期争抢 DXGI 或阻塞首帧）
          if (!state.multiView && (!msg.permissions || msg.permissions.screenRecording !== false)) {
            if (state.hasFrame) {
              clearP2PAutoTimer();
              state.p2pAutoTimer = setTimeout(() => {
                state.p2pAutoTimer = null;
                if (state.open && !state.multiView && ws === state.ws && !state.p2pActive) attemptP2PDirect(false);
              }, 1200);
            } else {
              state.p2pPendingAuto = true;
            }
          }
        } else if (msg.type === "rdp.codec" && msg.codec) {
          state.activeCodec = msg.codec;
          if (state.activeCodec !== "h264") resetH264Decoder();
          syncTransportBadge();
        } else if (msg.type === "rdp.audio_state") {
          if (state.p2pActive) return;
          state.audioEnabled = Boolean(msg.enabled);
          syncAudioUI();
        } else if (msg.type === "rdp.privacy_state") {
          state.privacyActive = Boolean(msg.enabled);
          syncPrivacyUI();
          toast(state.privacyActive ? "🛡️ 隐私黑屏已开启（远端物理显示器纯黑，本机画面正常）" : "已关闭隐私黑屏，远端显示器恢复显示", "info");
        } else if (msg.type === "rdp.error") {
          state.hasExplicitError = true;
          invalidateFrame();
          stopStatsTimer();
          setStreamLabel("未连接", "error");
          clearConnectWatchdog();
          clearReconnectTimer();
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
      // 网络错误后浏览器会派发 close，在同一处决定是否重连；权限错误单独提示。
      if (ws === state.ws && !state.hasExplicitError && !state.p2pActive) setStreamLabel("连接异常", "error");
    };

    ws.onclose = () => {
      if (ws !== state.ws || !state.open || state.p2pActive || state.hasExplicitError) return;
      onTransportLost();
    };
  }

  function onTransportLost() {
    clearConnectWatchdog();
    clearP2PAutoTimer();
    stopStatsTimer();
    invalidateFrame();
    if (state.pc) closeP2P();
    if (state.multiView) {
      state.pendingMultiView = true;
      state.multiView = false;
      teardownMultiPanes();
    }
    if (inForeground() && !state.paused && state.autoReconnectTries < 2) {
      const attempt = ++state.autoReconnectTries;
      setStreamLabel("重连中", "paused");
      showStatus("正在恢复远程桌面", `连接中断，正在第 ${attempt}/2 次重连。不会重发键鼠操作。`, { loading: true, retry: true });
      clearReconnectTimer();
      state.reconnectTimer = setTimeout(() => {
        state.reconnectTimer = null;
        if (inForeground() && !state.paused) connect(true);
        else if (state.open) showDisconnected();
      }, 1200 * attempt);
      return;
    }
    showDisconnected();
  }

  function showDisconnected() {
    setStreamLabel("已断开", "error");
    showStatus("远程桌面已断开", "确认设备在线后重新连接。未发送的文字仍在输入框中。", { retry: true });
  }

  function open(nodeId, opts = {}) {
    if (nodeId && isLocalHostNode(nodeId)) {
      return toast("当前就在这台电脑上，无需远程控制本机", "info");
    }
    const target = pickDefaultNodeId(nodeId);
    if (!target) return toast("当前没有其他可远控的电脑，请刷新设备列表后重试", "warn");
    $("rdp-return-bar").classList.add("hidden");
    if (state.open) releaseAllInputs();
    if (state.nodeId !== target) {
      textInput.value = "";
      clipTextarea.value = "";
      state.filesRequest = null;
      state.filesNodeId = state.filesPath = state.filesParent = "";
      state.nodeName = "";
      state.displays = [];
    }
    state.nodeId = target;
    state.standalone = Boolean(opts && opts.standalone);
    state.display = (opts && typeof opts.display === "number" && opts.display >= 0) ? opts.display : 0;
    state.multiView = false;
    state.pendingMultiView = Boolean(opts && opts.multiView);
    teardownMultiPanes();
    state.totalBytes = 0;
    state.zoom = 1;
    state.panX = 0;
    state.panY = 0;
    state.hudCollapsed = false;
    state.pipMode = false;
    state.scaleNative = false;
    state.rightClickArmed = false;
    state.activeButtons = 0;
    state.heldKeys.clear();
    state.rightCtrlHeld = false;
    state.open = true;

    overlay.classList.remove("hidden", "scale-native", "pip-mode");
    loadPrefs();
    pipBar.classList.add("hidden");
    annotateLayer.classList.add("hidden");
    document.body.classList.add("rdp-active");
    if (state.standalone) document.body.classList.add("rdp-standalone");
    closePopovers();
    vkbdPanel.classList.add("hidden");
    vkbdToggleBtn.classList.remove("active");
    textBar.classList.add("hidden");
    syncMobilePanelState();
    syncVisualViewportOffset();
    syncHudCollapseUI();
    applyViewportTransform();
    syncTouchModeUI();
    syncScrollDirUI();
    renderVirtualKeyboard();
    syncDesktopTabsOnOpen();
    broadcastPeer({ type: "hello" });
    connect();
    stage.focus({ preventScroll: true });
  }

  function close() {
    if (!state.open) return;
    $("rdp-return-bar").classList.add("hidden");
    cancelScrollMomentum();
    flushTouchWheel();
    hideGestureBadge();
    virtualCursor.classList.remove("dragging");
    overlay.classList.remove("peer-drag-target");
    setPeerDragHover("");
    overlay.style.setProperty("--rdp-kb-offset", "0px");
    releaseAllInputs();
    broadcastPeer({ type: "bye" });
    if (state.privacyActive) {
      sendWS({ type: "privacy", enabled: false });
      state.privacyActive = false;
    }
    state.open = false;
    clearTimeout(hideTimer);
    document.body.classList.remove("link-autohide");
    invalidateFrame();
    state.multiView = false;
    state.pendingMultiView = false;
    teardownMultiPanes();
    closeP2P();
    disconnectWS();
    resetH264Decoder();
    stopStatsTimer();
    closePopovers();
    textBar.classList.add("hidden");
    vkbdPanel.classList.add("hidden");
    annotateLayer.classList.add("hidden");
    setPipMode(false);
    if (document.fullscreenElement === overlay) {
      document.exitFullscreen?.().catch(() => {});
    }
    if (state.standalone) {
      returnCurrentTabToMain();
      window.close();
      setTimeout(() => {
        if (!window.closed) location.href = "/";
      }, 150);
      return;
    }
    overlay.classList.add("hidden");
    document.body.classList.remove("rdp-active");
    // 关闭远控时在桌面端标签栏移除远控标签并切回「对话」标签
    if (state.desktopTabsReady) {
      state.desktopTabs = state.desktopTabs.filter((t) => t.kind === "chat");
      if (!state.desktopTabs.length) {
        state.desktopTabs.push({ id: "chat", kind: "chat", label: "💬 对话", closable: false });
      }
      state.activeTabId = "chat";
      renderWorkspaceTabs();
    }
  }

  // ==================== 缩放、光标与涟漪 ====================
  function fitRemoteFrame() {
    if (!state.open || !stage.clientWidth || !stage.clientHeight || !canvas.width || !canvas.height) return;
    // 只调整显示大小，不改变解码像素；点击坐标仍以完整画面的实际边界为准。
    const native = state.scaleNative && isDesktopViewport() && !state.pipMode;
    const ratio = native ? 1 : Math.min(stage.clientWidth / canvas.width, stage.clientHeight / canvas.height);
    canvas.style.width = (canvas.width * ratio) + "px";
    canvas.style.height = (canvas.height * ratio) + "px";
    applyViewportTransform();
  }
  new ResizeObserver(fitRemoteFrame).observe(stage);

  function applyViewportTransform() {
    const zoomBtn = $("rdp-zoom-btn");
    zoomBtn.textContent = state.zoom <= 1.01 ? "放大" : "还原";
    zoomBtn.setAttribute("aria-pressed", String(state.zoom > 1.01));
    if (state.zoom <= 1.01) {
      state.zoom = 1;
      state.panX = 0;
      state.panY = 0;
      viewport.style.transform = "";
      resetZoomBtn.classList.add("hidden");
    } else {
      // 按画面尺寸限制平移；竖屏的黑边不是桌面，不允许把画面整个推走。
      const maxX = Math.max(0, (canvas.offsetWidth * state.zoom - stage.clientWidth) / 2);
      const maxY = Math.max(0, (canvas.offsetHeight * state.zoom - stage.clientHeight) / 2 + (state.hudCollapsed ? 0 : 90));
      state.panX = clamp(state.panX, -maxX, maxX);
      state.panY = clamp(state.panY, -maxY, maxY);
      viewport.style.transform = `translate3d(${state.panX.toFixed(1)}px, ${state.panY.toFixed(1)}px, 0) scale(${state.zoom.toFixed(3)})`;
      resetZoomBtn.textContent = `还原 ${Math.round(state.zoom * 100)}%`;
      resetZoomBtn.classList.remove("hidden");
    }
    updateVirtualCursorPos();
  }

  function updateVirtualCursorPos() {
    if (state.touchMode !== "trackpad" || !state.hasFrame || state.pipMode) return;
    const cw = canvas.offsetWidth;
    const ch = canvas.offsetHeight;
    if (!cw || !ch) return;
    virtualCursor.style.left = `${(state.cursorX * cw).toFixed(1)}px`;
    virtualCursor.style.top = `${(state.cursorY * ch).toFixed(1)}px`;
  }

  function clientPointToNormalized(clientX, clientY, insideOnly = false) {
    const rect = canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return null;
    if (insideOnly && (clientX < rect.left || clientX > rect.right || clientY < rect.top || clientY > rect.bottom)) return null;
    return {
      nx: clamp((clientX - rect.left) / rect.width, 0, 1),
      ny: clamp((clientY - rect.top) / rect.height, 0, 1),
    };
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

  // ==================== 标点/圈选问 AI ("指着界面跟 AI 聊") ====================
  let annBaseImg = null;
  let annItems = []; // {type: 'pin', x, y, num} | {type: 'stroke', pts: [{x,y}]}
  let annDrawing = null;

  function openAnnotateMode() {
    if (!state.hasFrame || !canvas.width) {
      toast("尚未收到远程桌面画面", "warn");
      return;
    }
    releaseAllInputs();
    closePopovers();
    annItems = [];
    annDrawing = null;
    annotateInput.value = "";
    annotateCanvas.width = canvas.width;
    annotateCanvas.height = canvas.height;
    // 快照当前远程画面作为底图
    const off = document.createElement("canvas");
    off.width = canvas.width;
    off.height = canvas.height;
    off.getContext("2d").drawImage(canvas, 0, 0);
    annBaseImg = off;
    redrawAnnotateCanvas();
    annotateLayer.classList.remove("hidden");
  }

  function redrawAnnotateCanvas() {
    if (!annBaseImg) return;
    annotateCtx.clearRect(0, 0, annotateCanvas.width, annotateCanvas.height);
    annotateCtx.drawImage(annBaseImg, 0, 0);
    const scaleFactor = Math.max(1, annotateCanvas.width / 1000);

    for (const it of annItems) {
      if (it.type === "stroke" && it.pts.length > 1) {
        annotateCtx.save();
        annotateCtx.strokeStyle = "#ef4444";
        annotateCtx.lineWidth = 4 * scaleFactor;
        annotateCtx.lineCap = "round";
        annotateCtx.lineJoin = "round";
        annotateCtx.shadowColor = "rgba(0,0,0,0.65)";
        annotateCtx.shadowBlur = 6 * scaleFactor;
        annotateCtx.beginPath();
        annotateCtx.moveTo(it.pts[0].x, it.pts[0].y);
        for (let i = 1; i < it.pts.length; i++) annotateCtx.lineTo(it.pts[i].x, it.pts[i].y);
        annotateCtx.stroke();
        annotateCtx.restore();
      } else if (it.type === "pin") {
        const r = 16 * scaleFactor;
        annotateCtx.save();
        annotateCtx.shadowColor = "rgba(0,0,0,0.65)";
        annotateCtx.shadowBlur = 8 * scaleFactor;
        annotateCtx.beginPath();
        annotateCtx.arc(it.x, it.y, r, 0, Math.PI * 2);
        annotateCtx.fillStyle = "#ef4444";
        annotateCtx.fill();
        annotateCtx.lineWidth = 2.5 * scaleFactor;
        annotateCtx.strokeStyle = "#ffffff";
        annotateCtx.stroke();
        annotateCtx.fillStyle = "#ffffff";
        annotateCtx.font = `bold ${Math.round(15 * scaleFactor)}px system-ui, sans-serif`;
        annotateCtx.textAlign = "center";
        annotateCtx.textBaseline = "middle";
        annotateCtx.fillText(String(it.num), it.x, it.y + 1);
        annotateCtx.restore();
      }
    }
  }

  function annPoint(e) {
    const r = annotateCanvas.getBoundingClientRect();
    return {
      x: clamp((e.clientX - r.left) / r.width, 0, 1) * annotateCanvas.width,
      y: clamp((e.clientY - r.top) / r.height, 0, 1) * annotateCanvas.height,
    };
  }

  annotateCanvas.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    const pt = annPoint(e);
    annDrawing = { startX: pt.x, startY: pt.y, pts: [pt], moved: false };
    try { annotateCanvas.setPointerCapture(e.pointerId); } catch {}
  });
  annotateCanvas.addEventListener("pointermove", (e) => {
    if (!annDrawing) return;
    const pt = annPoint(e);
    if (!annDrawing.moved && Math.hypot(pt.x - annDrawing.startX, pt.y - annDrawing.startY) > 12) {
      annDrawing.moved = true;
      annItems.push({ type: "stroke", pts: annDrawing.pts });
    }
    if (annDrawing.moved) {
      annDrawing.pts.push(pt);
      redrawAnnotateCanvas();
    }
  });
  annotateCanvas.addEventListener("pointerup", () => {
    if (!annDrawing) return;
    if (!annDrawing.moved) {
      const pinCount = annItems.filter((x) => x.type === "pin").length + 1;
      annItems.push({ type: "pin", x: annDrawing.startX, y: annDrawing.startY, num: pinCount });
      redrawAnnotateCanvas();
    }
    annDrawing = null;
  });

  annotateUndoBtn.addEventListener("click", () => {
    annItems.pop();
    redrawAnnotateCanvas();
  });
  annotateCancelBtn.addEventListener("click", () => {
    annotateLayer.classList.add("hidden");
  });

  function submitAnnotation(autoSend) {
    const epoch = state.frameEpoch;
    const sid = bridge()?.getCurrentSessionId?.();
    const userPrompt = annotateInput.value.trim();
    if (annotateSendBtn.disabled) return;
    annotateSendBtn.disabled = annotateAttachBtn.disabled = true;
    annotateCanvas.toBlob(async (blob) => {
      annotateSendBtn.disabled = annotateAttachBtn.disabled = false;
      if (!blob) return toast("标注截图生成失败，请重试", "error");
      const b = bridge();
      if (annotateLayer.classList.contains("hidden")) return;
      if (epoch !== state.frameEpoch || sid !== b?.getCurrentSessionId?.()) return toast("会话或画面已切换，标注未发送", "warn");
      const file = new File([blob], `remote-annotated-${state.nodeId}-${Date.now()}.png`, { type: "image/png" });
      const hasDraft = b.hasDraft();
      if (!await b.attachFiles([file])) return;
      annotateLayer.classList.add("hidden");
      if (state.desktopTabsReady && state.desktopTabs.some((t) => t.kind === "chat")) {
        activateWorkspaceTab("chat");
      } else {
        setPipMode(true);
      }
      const sendNow = autoSend && !hasDraft;
      const sent = await b.fillComposerAndSend(userPrompt, sendNow);
      if (sent) toast("标注截图已发送", "success");
      else if (autoSend && hasDraft) toast("已有未发草稿，标注已附到输入框，请核对后发送", "info");
      else if (!autoSend) toast("标注截图已附到输入框", "success");
    }, "image/png");
  }

  annotateAttachBtn.addEventListener("click", () => submitAnnotation(false));
  annotateSendBtn.addEventListener("click", () => submitAnnotation(true));
  annotateInput.addEventListener("keydown", (e) => {
    e.stopPropagation();
    if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      submitAnnotation(true);
    }
  });

  // ==================== 文件传输与 Windows ↔ Mac 跨机直传 ====================
  let dropped = [];
  function clearDrop() {
    dropped = [];
    $("rdp-drop-panel").classList.add("hidden");
    overlay.classList.remove("receiving-drop");
  }
  function stageDrop(files) {
    const node = state.nodeId;
    const path = state.filesNodeId === node ? state.filesPath : "";
    closePopovers();
    releaseAllInputs();
    filesPopover.classList.remove("hidden");
    dropped = files;
    $("rdp-drop-panel").classList.remove("hidden");
    $("rdp-drop-label").textContent = files.length > 1 ? files.length + " 个文件" : files[0].name;
    loadFilesList(node,path);
  }
  $("rdp-drop-cancel").onclick = clearDrop;
  $("rdp-drop-send").onclick = () => {
    const names = new Set(state.fileNames);
    for (const file of dropped) {
      const name = file.name.normalize().toLowerCase();
      if (names.has(name)) return toast("有同名文件：" + file.name + "，请改名或换个目录","warn");
      names.add(name);
    }
    const files = dropped;
    clearDrop();
    uploadFiles(files);
  };
  for (const type of ["dragenter","dragover","dragleave","drop"]) {
    window.addEventListener(type, e => {
      if (!inForeground() || state.pipMode || !e.dataTransfer?.types.includes("Files")) return;
      e.preventDefault();
      e.stopImmediatePropagation();
      if (LinkFocus.blocked()) return;
      if (type === "dragleave") {
        if (!e.relatedTarget) overlay.classList.remove("receiving-drop");
        return;
      }
      overlay.classList.toggle("receiving-drop",type !== "drop");
      e.dataTransfer.dropEffect = "copy";
      if (type !== "drop") return;
      if ([...e.dataTransfer.items].some(it => it.webkitGetAsEntry?.()?.isDirectory)) return toast("请拖入文件，暂不支持文件夹","warn");
      const files = [...e.dataTransfer.files];
      if (files.length) stageDrop(files);
    }, true);
  }

  async function loadFilesList(nodeId, targetPath = "") {
    const request = Symbol();
    state.filesRequest = request;
    filesUploadInput.disabled = true;
    $("rdp-drop-send").disabled = true;
    filesUpBtn.disabled = true;
    filesPathEl.textContent = targetPath || "正在加载…";
    state.filesNodeId = nodeId;
    const nodes = getFileCapableNodes();
    filesNodeTabs.innerHTML = nodes.map((n) => {
      const display = n.name || n.id;
      const label = isLocalHostNode(n.id) ? `${display} (本机)` : display;
      return `<button type="button" class="rdp-seg-btn ${n.id === nodeId ? "active" : ""}" data-fnode="${esc(n.id)}">${esc(label)}</button>`;
    }).join("");
    filesListEl.innerHTML = `<div style="padding:18px;text-align:center;color:#94a3b8;font-size:12px;">正在读取目录...</div>`;

    try {
      const u = `/hub/api/rdp/files/list?node=${encodeURIComponent(nodeId)}&path=${encodeURIComponent(targetPath)}`;
      const res = await fetch(u, { credentials: "same-origin" });
      const data = await res.json();
      if (request !== state.filesRequest) return;
      if (!res.ok) throw new Error(data.error || "读取失败");
      state.filesPath = data.path || "";
      state.filesParent = data.parent || "";
      filesUpBtn.disabled = !state.filesParent;
      filesUploadInput.disabled = false;
      filesPathEl.textContent = state.filesPath;

      const otherNodes = nodes.filter((n) => n.id !== nodeId && n.rdpOnline);
      const entries = data.entries || [];
      state.fileNames = entries.map(item => item.name.normalize().toLowerCase());
      $("rdp-drop-send").textContent = "传到 " + shortNodeTitle(nodeId);
      $("rdp-drop-send").disabled = !data.path;
      if (!entries.length) {
        filesListEl.innerHTML = `<div style="padding:18px;text-align:center;color:#64748b;font-size:12px;">此目录为空</div>`;
        return;
      }

      filesListEl.innerHTML = entries.map((it) => {
        if (it.isDir) {
          return `
            <div class="rdp-file-row">
              <span class="rdp-file-name" data-open-dir="${esc(it.path)}">📁 <span>${esc(it.name)}</span></span>
              <span class="rdp-file-meta">文件夹</span>
            </div>
          `;
        }
        const xferBtns = otherNodes.map((o) => {
          const dstShort = isLocalHostNode(o.id) ? "本机" : shortNodeTitle(o.id);
          const dstTitle = isLocalHostNode(o.id) ? `本地电脑 (${o.name || o.id})` : (o.name || o.id);
          return `<button type="button" class="rdp-file-op xfer" data-xfer-path="${esc(it.path)}" data-xfer-to="${esc(o.id)}" title="直接流式传输到 ${esc(dstTitle)} 的 Downloads 文件夹">⇄ 传给${esc(dstShort)}</button>`;
        }).join("");
        return `
          <div class="rdp-file-row">
            <span class="rdp-file-name" title="${esc(it.name)}">📄 <span>${esc(it.name)}</span></span>
            <span class="rdp-file-meta">${formatBytes(it.size || 0)}</span>
            <span class="rdp-file-ops">
              <button type="button" class="rdp-file-op" data-dl-path="${esc(it.path)}">⬇</button>
              ${xferBtns}
            </span>
          </div>
        `;
      }).join("");
    } catch (err) {
      if (request !== state.filesRequest) return;
      filesPathEl.textContent = "读取失败";
      filesListEl.innerHTML = `<div style="padding:16px;text-align:center;color:#fca5a5;font-size:12px;">${esc(err.message || "目录读取失败")}</div>`;
    }
  }

  filesBtn.addEventListener("click", (e) => {
    e.stopPropagation();
    const wasHidden = filesPopover.classList.contains("hidden");
    closePopovers();
    if (wasHidden) {
      filesPopover.classList.remove("hidden");
      loadFilesList(state.filesNodeId || state.nodeId, state.filesNodeId === state.nodeId ? state.filesPath : "");
    }
  });
  filesClose.addEventListener("click", () => { clearDrop(); filesPopover.classList.add("hidden"); });
  filesNodeTabs.addEventListener("click", (e) => {
    const b = e.target.closest("[data-fnode]");
    if (b) loadFilesList(b.dataset.fnode, "");
  });
  filesUpBtn.addEventListener("click", () => {
    if (state.filesParent) loadFilesList(state.filesNodeId, state.filesParent);
  });
  filesRefreshBtn.addEventListener("click", () => loadFilesList(state.filesNodeId, state.filesPath));

  filesUploadInput.addEventListener("change", (e) => {
    const files = [...(e.target.files || [])];
    e.target.value = "";
    uploadFiles(files);
  });
  async function uploadFiles(files) {
    const { filesNodeId, filesPath, filesRequest } = state;
    for (const f of files) {
      toast(`正在上传 ${f.name} (${formatBytes(f.size)})...`, "info");
      try {
        const u = `/hub/api/rdp/files/upload?node=${encodeURIComponent(filesNodeId)}&dir=${encodeURIComponent(filesPath)}&name=${encodeURIComponent(f.name)}`;
        const res = await fetch(u, { method: "POST", credentials: "same-origin", body: f });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || "上传失败");
        toast(`已上传 ${f.name} 到 ${shortNodeTitle(filesNodeId)} · ${filesPath}`, "success");
      } catch (err) {
        toast(`上传 ${f.name} 失败: ${err.message}`, "error");
      }
    }
    if (state.filesRequest === filesRequest) loadFilesList(filesNodeId, filesPath);
  }

  filesListEl.addEventListener("click", async (e) => {
    const dirEl = e.target.closest("[data-open-dir]");
    if (dirEl) {
      loadFilesList(state.filesNodeId, dirEl.dataset.openDir);
      return;
    }
    const dlBtn = e.target.closest("[data-dl-path]");
    if (dlBtn) {
      const u = `/hub/api/rdp/files/download?node=${encodeURIComponent(state.filesNodeId)}&path=${encodeURIComponent(dlBtn.dataset.dlPath)}`;
      window.open(u, "_blank");
      return;
    }
    const xferBtn = e.target.closest("[data-xfer-path]");
    if (xferBtn) {
      const fromPath = xferBtn.dataset.xferPath;
      const toNode = xferBtn.dataset.xferTo;
      xferBtn.disabled = true;
      const origTxt = xferBtn.textContent;
      xferBtn.textContent = "传输中...";
      try {
        const res = await fetch("/hub/api/rdp/files/transfer", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ fromNode: state.filesNodeId, fromPath, toNode, toDir: "" }),
        });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || "跨机传输失败");
        const sec = ((data.elapsedMs || 0) / 1000).toFixed(1);
        toast(`已直传 ${data.name} (${formatBytes(data.size || 0)} · ${sec}s) 到 ${data.path}`, "success");
      } catch (err) {
        toast(err.message || "跨机传输失败", "error");
      } finally {
        xferBtn.disabled = false;
        xferBtn.textContent = origTxt;
      }
    }
  });

  // ==================== 完整程序员虚拟键盘（带单次/锁定修饰键） ====================
  function syncVkModUI() {
    vkbdPanel.querySelectorAll("[data-vk-mod]").forEach((btn) => {
      const st = state.vkMods[btn.dataset.vkMod] || 0;
      btn.classList.toggle("armed", st === 1);
      btn.classList.toggle("locked", st === 2);
    });
  }

  function renderVirtualKeyboard() {
    const isMac = state.targetOs === "macos";
    if (vkMetaBtn) vkMetaBtn.textContent = isMac ? "⌘ Cmd" : "Win";
    const mod = isMac ? "cmd" : "ctrl";
    const modL = isMac ? "⌘" : "Ctrl";

    const qRows = [
      [["Esc","Escape"],["1","Digit1"],["2","Digit2"],["3","Digit3"],["4","Digit4"],["5","Digit5"],["6","Digit6"],["7","Digit7"],["8","Digit8"],["9","Digit9"],["0","Digit0"],["-","Minus"],["=","Equal"],["⌫","Backspace","wide"]],
      [["Tab","Tab","wide"],["Q","KeyQ"],["W","KeyW"],["E","KeyE"],["R","KeyR"],["T","KeyT"],["Y","KeyY"],["U","KeyU"],["I","KeyI"],["O","KeyO"],["P","KeyP"],["[","BracketLeft"],["]","BracketRight"],["\\","Backslash"]],
      [["A","KeyA"],["S","KeyS"],["D","KeyD"],["F","KeyF"],["G","KeyG"],["H","KeyH"],["J","KeyJ"],["K","KeyK"],["L","KeyL"],[";","Semicolon"],["'","Quote"],["Enter","Enter","wide"]],
      [["Z","KeyZ"],["X","KeyX"],["C","KeyC"],["V","KeyV"],["B","KeyB"],["N","KeyN"],["M","KeyM"],[",","Comma"],[".","Period"],["/","Slash"],["↑","ArrowUp"]],
      [["`","Backquote"],["Space","Space","space"],["←","ArrowLeft"],["↓","ArrowDown"],["→","ArrowRight"]],
    ];

    vkbdQwerty.innerHTML = qRows.map((row) =>
      `<div class="rdp-vk-row">${row.map(([lbl, code, cls]) =>
        `<button type="button" class="rdp-vk-key ${cls || ""}" data-vk-code="${code}" data-vk-label="${esc(lbl)}">${esc(lbl)}</button>`
      ).join("")}</div>`
    ).join("");

    const fnRows = [
      [["F1","F1"],["F2","F2"],["F3","F3"],["F4","F4"],["F5","F5"],["F6","F6"],["F7","F7"],["F8","F8"],["F9","F9"],["F10","F10"],["F11","F11"],["F12","F12"]],
      [["Ins","Insert"],["Del","Delete"],["Home","Home"],["End","End"],["PgUp","PageUp"],["PgDn","PageDown"]],
    ];
    const comboRow = [
      { l: `${modL}+C`, k: [mod, "c"] },
      { l: `${modL}+V`, k: [mod, "v"] },
      { l: `${modL}+Z`, k: [mod, "z"] },
      { l: `${modL}+A`, k: [mod, "a"] },
      { l: isMac ? "⌘+Tab" : "Alt+Tab", k: [isMac ? "cmd" : "alt", "tab"] },
      { l: isMac ? "聚焦搜索" : "开始菜单", k: isMac ? ["cmd", "space"] : ["win"] },
    ];
    const sysRow = [
      { l: "显示桌面", a: "desktop" },
      { l: isMac ? "强制退出" : "任务管理器", a: "taskmgr" },
      { l: "锁定屏幕", a: "lock", danger: true },
    ];

    vkbdFn.innerHTML =
      fnRows.map((row) => `<div class="rdp-vk-row">${row.map(([lbl, code]) =>
        `<button type="button" class="rdp-vk-key" data-vk-code="${code}" data-vk-label="${lbl}">${lbl}</button>`
      ).join("")}</div>`).join("") +
      `<div class="rdp-vk-row">${comboRow.map((c, idx) =>
        `<button type="button" class="rdp-vk-key" data-vk-combo="${idx}">${esc(c.l)}</button>`
      ).join("")}</div>` +
      `<div class="rdp-vk-row">${sysRow.map((s) =>
        `<button type="button" class="rdp-vk-key ${s.danger ? "danger" : ""}" data-vk-sys="${s.a}">${esc(s.l)}</button>`
      ).join("")}</div>`;
    vkbdFn._combos = comboRow;

    const pinned = [
      { l: "Esc", k: ["esc"] },
      { l: `${modL}+C`, k: [mod, "c"] },
      { l: `${modL}+V`, k: [mod, "v"] },
      { l: isMac ? "⌘+Tab" : "Alt+Tab", k: [isMac ? "cmd" : "alt", "tab"] },
    ];
    quickKeys.innerHTML = pinned.map((c, idx) =>
      `<button type="button" class="rdp-key-btn" data-qk="${idx}">${esc(c.l)}</button>`
    ).join("");
    quickKeys._items = pinned;

    // 手机端横向可滑常用快捷键条（单指一键直达高频操作）
    if (mobileQuickStrip) {
      const mobilePinned = [
        { l: "Esc", type: "combo", k: ["esc"] },
        { l: "复制", type: "combo", k: [mod, "c"] },
        { l: "粘贴", type: "combo", k: [mod, "v"] },
        { l: "撤销", type: "combo", k: [mod, "z"] },
        { l: "全选", type: "combo", k: [mod, "a"] },
        { l: "回车", type: "key", code: "Enter", key: "Enter" },
        { l: "退格", type: "key", code: "Backspace", key: "Backspace" },
        { l: "Tab", type: "key", code: "Tab", key: "Tab" },
        { l: "切窗", type: "combo", k: [isMac ? "cmd" : "alt", "tab"] },
      ];
      mobileQuickStrip.innerHTML = mobilePinned.map((c, idx) =>
        `<button type="button" class="rdp-mq-chip" data-mq="${idx}">${esc(c.l)}</button>`
      ).join("");
      mobileQuickStrip._items = mobilePinned;
    }
  }

  vkbdPanel.addEventListener("click", (e) => {
    const modBtn = e.target.closest("[data-vk-mod]");
    if (modBtn) {
      const m = modBtn.dataset.vkMod;
      state.vkMods[m] = ((state.vkMods[m] || 0) + 1) % 3;
      syncVkModUI();
      navigator.vibrate?.(10);
      return;
    }
    const tabBtn = e.target.closest("[data-vk-tab]");
    if (tabBtn) {
      const tab = tabBtn.dataset.vkTab;
      vkbdPanel.querySelectorAll("[data-vk-tab]").forEach((b) => b.classList.toggle("active", b.dataset.vkTab === tab));
      vkbdQwerty.classList.toggle("hidden", tab !== "qwerty");
      vkbdFn.classList.toggle("hidden", tab !== "fn");
      return;
    }
    const sysBtn = e.target.closest("[data-vk-sys]");
    if (sysBtn) {
      sendControl({ type: "system", action: sysBtn.dataset.vkSys });
      toast(`已发送系统指令：${sysBtn.textContent}`, "info");
      return;
    }
    const comboBtn = e.target.closest("[data-vk-combo]");
    if (comboBtn) {
      const c = vkbdFn._combos?.[Number(comboBtn.dataset.vkCombo)];
      if (c) sendControl({ type: "combo", keys: c.k });
      navigator.vibrate?.(10);
      return;
    }
    const keyBtn = e.target.closest("[data-vk-code]");
    if (keyBtn) {
      const code = keyBtn.dataset.vkCode;
      const lbl = keyBtn.dataset.vkLabel || "";
      const ctrl = state.vkMods.ctrl > 0;
      const alt = state.vkMods.alt > 0;
      const shift = state.vkMods.shift > 0;
      const meta = state.vkMods.meta > 0;
      const keyStr = code === "Space" ? " " : (lbl.length === 1 ? (shift ? lbl.toUpperCase() : lbl.toLowerCase()) : code);
      sendControl({ type: "key", action: "tap", key: keyStr, code, ctrl, alt, shift, meta });
      // 单次触发的修饰键发完自动弹起，锁定(2)则保持
      for (const k of ["ctrl", "alt", "shift", "meta"]) {
        if (state.vkMods[k] === 1) state.vkMods[k] = 0;
      }
      syncVkModUI();
      navigator.vibrate?.(8);
    }
  });

  quickKeys.addEventListener("click", (e) => {
    const b = e.target.closest("[data-qk]");
    if (!b) return;
    const it = quickKeys._items?.[Number(b.dataset.qk)];
    if (it) sendControl({ type: "combo", keys: it.k });
  });

  if (mobileQuickStrip) {
    mobileQuickStrip.addEventListener("click", (e) => {
      const b = e.target.closest("[data-mq]");
      if (!b) return;
      const it = mobileQuickStrip._items?.[Number(b.dataset.mq)];
      if (!it) return;
      if (it.type === "key") {
        sendControl({ type: "key", action: "tap", key: it.key, code: it.code });
      } else {
        sendControl({ type: "combo", keys: it.k });
      }
      navigator.vibrate?.(8);
    });
  }

  // ==================== 顶栏与功能按钮事件绑定 ====================
  function returnToChat() {
    if (!state.open || state.standalone) return;
    releaseAllInputs();
    closePopovers();
    textCloseBtn.click();
    vkbdClose.click();
    clearConnectWatchdog();
    state.paused = true;
    setStreamsPaused(true);
    overlay.classList.add("hidden");
    document.body.classList.remove("rdp-active");
    $("rdp-return-btn").textContent = "返回 " + shortNodeTitle(state.nodeId) + " 远控 · 屏幕 " + (state.display + 1);
    $("rdp-return-bar").classList.remove("hidden");
    document.body.classList.remove("link-autohide");
    window.dispatchEvent(new Event("link:chat-visible"));
    bridge()?.resyncChat?.();
  }

  function resumeDesktop() {
    syncBarMode();
    $("rdp-return-bar").classList.add("hidden");
    overlay.classList.remove("hidden");
    document.body.classList.add("rdp-active");
    if (!hasControlChannel() || state.hasExplicitError) connect();
    else {
      state.paused = false;
      state.autoPausedByHide = false;
      invalidateFrame();
      setStreamLabel("恢复中", "");
      showStatus("正在恢复远程桌面", "等待新画面", { loading: true });
      startConnectWatchdog(state.ws);
      setStreamsPaused(false);
    }
    syncDesktopTabsOnOpen();
    stage.focus({ preventScroll: true });
  }
  $("rdp-chat-btn").addEventListener("click", () => {
    if (state.desktopTabsReady) activateWorkspaceTab("chat");
    else returnToChat();
  });
  $("rdp-return-btn").addEventListener("click", resumeDesktop);
  $("rdp-return-close").addEventListener("click", close);
  function openFromChat(id) {
    if (state.open && state.nodeId === id && overlay.classList.contains("hidden")) resumeDesktop();
    else if (state.pipMode && state.nodeId === id) setPipMode(false);
    else open(id);
  }
  closeBtn.addEventListener("click", close);
  retryBtn.addEventListener("click", () => connect(false));
  transportBadge.addEventListener("click", () => attemptP2PDirect(true));
  p2pRetryBtn.addEventListener("click", () => { closePopovers(); attemptP2PDirect(true); });

  codecH264Btn.addEventListener("click", () => {
    closePopovers();
    if (!supportsWebCodecs) { toast("当前浏览器不支持 WebCodecs H.264 硬解", "warn"); return; }
    if (!state.capabilities.h264) { toast("目标电脑暂未启用 H.264 编码流", "warn"); return; }
    state.activeCodec = "h264";
    resetH264Decoder();
    syncTransportBadge();
    sendControl({ type: "config", codec: "h264", requestKeyframe: true });
  });
  codecJpegBtn.addEventListener("click", () => {
    closePopovers();
    state.activeCodec = "jpeg";
    resetH264Decoder();
    syncTransportBadge();
    sendControl({ type: "config", codec: "jpeg", requestKeyframe: true });
  });

  audioBtn.addEventListener("click", () => {
    const next = !state.audioEnabled;
    if (next) ensureAudioContext();
    state.audioEnabled = next;
    syncAudioUI();
    sendControl({ type: "audio", enabled: next });
  });

  privacyBtn.addEventListener("click", () => {
    sendWS({ type: "privacy", enabled: !state.privacyActive });
  });
  privacyOffBtn.addEventListener("click", () => {
    sendWS({ type: "privacy", enabled: false });
  });

  pipBtn.addEventListener("click", () => setPipMode(true));
  pipExpandBtn.addEventListener("click", () => setPipMode(false));
  pipCloseBtn.addEventListener("click", close);
  pipAnnotateBtn.addEventListener("click", openAnnotateMode);
  annotateBtn.addEventListener("click", openAnnotateMode);

  // 画中画窗口拖动
  let pipDrag = null;
  pipBar.addEventListener("pointerdown", (e) => {
    if (e.target.closest("button")) return;
    const r = overlay.getBoundingClientRect();
    pipDrag = { sx: e.clientX, sy: e.clientY, left: r.left, top: r.top };
    try { pipBar.setPointerCapture(e.pointerId); } catch {}
  });
  pipBar.addEventListener("pointermove", (e) => {
    if (!pipDrag || !state.pipMode) return;
    const nx = clamp(pipDrag.left + (e.clientX - pipDrag.sx), 6, window.innerWidth - overlay.offsetWidth - 6);
    const ny = clamp(pipDrag.top + (e.clientY - pipDrag.sy), 6, window.innerHeight - overlay.offsetHeight - 6);
    overlay.style.left = `${nx}px`;
    overlay.style.top = `${ny}px`;
    overlay.style.right = "auto";
    overlay.style.bottom = "auto";
  });
  pipBar.addEventListener("pointerup", () => { pipDrag = null; });

  deviceBtn.addEventListener("click", (e) => {
    e.stopPropagation();
    const wasHidden = devicePopover.classList.contains("hidden");
    closePopovers();
    if (wasHidden) { syncDeviceUI(); devicePopover.classList.remove("hidden"); }
  });
  devicePopover.addEventListener("click", (e) => {
    const nb = e.target.closest("[data-rdp-pick-node]");
    if (nb) {
      const nextId = nb.dataset.rdpPickNode;
      closePopovers();
      if (nextId && nextId !== state.nodeId) {
        open(nextId, { standalone: state.standalone });
      }
      return;
    }
    const db = e.target.closest("[data-rdp-pick-display]");
    if (db) {
      const nextDisp = parseInt(db.dataset.rdpPickDisplay, 10) || 0;
      closePopovers();
      if (state.multiView) {
        exitMultiView(nextDisp);
      } else if (nextDisp !== state.display) {
        requestDisplay(nextDisp);
      }
    }
  });

  // 双指滚动方向开关（自然滚动 / 传统滚动）
  if (scrollDirBtn) {
    scrollDirBtn.addEventListener("click", () => {
      state.naturalScroll = !state.naturalScroll;
      savePrefs();
      syncScrollDirUI();
      toast(state.naturalScroll ? "双指滚动：自然方向（手指上滑页面下滚，与手机原生一致）" : "双指滚动：传统方向（手指下滑页面下滚）", "info");
    });
  }

  // ⌘/Ctrl 映射开关
  if (keymapBtn) {
    keymapBtn.addEventListener("click", () => {
      state.swapWinCtrlToMacCmd = !state.swapWinCtrlToMacCmd;
      savePrefs();
      syncKeymapUI();
      toast(state.swapWinCtrlToMacCmd ? "已开启：Windows 左 Ctrl 自动映射为 Mac ⌘ (右 Ctrl 保留为 Control)" : "已关闭：按原始 Ctrl/Meta 键位发送", "info");
    });
  }

  // 拆出为独立远控窗口（让远控窗口与 AI 对话窗口彻底分离）
  if (popoutBtn) {
    popoutBtn.addEventListener("click", () => {
      const ok = openDetachedWindow(state.nodeId, state.display, state.multiView);
      if (ok && !state.standalone) {
        close();
        toast("已拆出为独立远控窗口，可与对话窗口自由并排摆放", "success");
      }
    });
  }

  // 桌面端分页式显示器标签栏（点击切换 · 点击 ↗ 拆窗 · 向下/向外拖拽拉出独立窗口 · 一键独立双窗）
  if (displayTabs) {
    let tabTear = null;
    displayTabs.addEventListener("click", (e) => {
      const pop = e.target.closest("[data-dtab-pop]");
      if (pop) {
        e.stopPropagation();
        const did = parseInt(pop.dataset.dtabPop, 10) || 0;
        openDetachedWindow(state.nodeId, did, false);
        return;
      }
      if (e.target.closest("[data-dtab-pop-all]")) {
        openAllDisplaysAsSeparateWindows();
        return;
      }
      const tab = e.target.closest("[data-dtab-display]");
      if (tab && !tab._justTorn) {
        const nextDisp = parseInt(tab.dataset.dtabDisplay, 10) || 0;
        if (state.multiView) {
          exitMultiView(nextDisp);
        } else if (nextDisp !== state.display) {
          requestDisplay(nextDisp);
        }
      }
    });

    displayTabs.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || e.target.closest("[data-dtab-pop], [data-dtab-pop-all]")) return;
      const tab = e.target.closest("[data-dtab-display]");
      if (!tab) return;
      const did = parseInt(tab.dataset.dtabDisplay, 10) || 0;
      const disp = (state.displays || []).find((d) => d.id === did);
      const label = disp ? (disp.primary ? "主显示器" : `显示器 ${disp.id + 1}`) : `显示器 ${did + 1}`;
      tabTear = { tab, did, label, sx: e.clientX, sy: e.clientY, torn: false, pointerId: e.pointerId };
      try { displayTabs.setPointerCapture(e.pointerId); } catch {}
    });

    displayTabs.addEventListener("pointermove", (e) => {
      if (!tabTear) return;
      const dist = Math.hypot(e.clientX - tabTear.sx, e.clientY - tabTear.sy);
      const dy = e.clientY - tabTear.sy;
      if (!tabTear.torn && (dy > 38 || dist > 56)) {
        tabTear.torn = true;
        if (tearGhost) {
          tearGhost.textContent = `↗ 松手拉出「${tabTear.label}」独立窗口`;
          tearGhost.classList.remove("hidden");
        }
      }
      if (tabTear.torn && tearGhost) {
        tearGhost.style.left = `${e.clientX}px`;
        tearGhost.style.top = `${e.clientY + 26}px`;
      }
    });

    const finishTabTear = (e) => {
      if (!tabTear) return;
      const t = tabTear;
      tabTear = null;
      try { displayTabs.releasePointerCapture(t.pointerId); } catch {}
      if (tearGhost) tearGhost.classList.add("hidden");
      if (t.torn) {
        t.tab._justTorn = true;
        setTimeout(() => { t.tab._justTorn = false; }, 120);
        openDetachedWindow(state.nodeId, t.did, false);
      }
    };
    displayTabs.addEventListener("pointerup", finishTabTear);
    displayTabs.addEventListener("pointercancel", finishTabTear);
  }

  // 双向剪贴板
  clipBtn.addEventListener("click", (e) => {
    e.stopPropagation();
    const wasHidden = clipPopover.classList.contains("hidden");
    closePopovers();
    if (wasHidden) { clipPopover.classList.remove("hidden"); setTimeout(() => clipTextarea.focus(), 40); }
  });
  clipClose.addEventListener("click", () => clipPopover.classList.add("hidden"));
  clipPullBtn.addEventListener("click", async () => {
    const epoch = state.frameEpoch;
    const initial = clipTextarea.value;
    clipPullBtn.disabled = true;
    try {
      const res = await fetch(`/hub/api/rdp/clipboard?node=${encodeURIComponent(state.nodeId)}`, { credentials: "same-origin" });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "读取失败");
      if (epoch !== state.frameEpoch || clipPopover.classList.contains("hidden") || initial !== clipTextarea.value) return;
      clipTextarea.value = data.text || "";
      if (!data.text) return toast("远端剪贴板为空", "info");
      try {
        await navigator.clipboard.writeText(data.text);
        toast("已同步到本机剪贴板", "success");
      } catch { toast("已读取，但本机未允许写入，请手动复制", "warn"); }
    } catch (err) { toast(err.message || "读取失败", "error"); }
    finally { clipPullBtn.disabled = false; }
  });
  async function pushRemoteClipboard(alsoPaste) {
    const epoch = state.frameEpoch;
    const label = shortNodeTitle(state.nodeId);
    if (alsoPaste && !canControl()) return toast("当前无法控制，未写入或粘贴", "warn");
    clipPushBtn.disabled = clipPasteBtn.disabled = true;
    try {
      const res = await fetch(`/hub/api/rdp/clipboard?node=${encodeURIComponent(state.nodeId)}`, {
        method: "POST", credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text: clipTextarea.value }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "写入失败");
      if (alsoPaste) {
        if (epoch !== state.frameEpoch || clipPopover.classList.contains("hidden") ||
            !sendControl({ type: "combo", keys: [state.targetOs === "macos" ? "cmd" : "ctrl", "v"] })) {
          return toast(`已写入 ${label}，当前画面或连接已变化，未粘贴`, "warn");
        }
        clipPopover.classList.add("hidden");
        toast(`已写入 ${label} 并发送粘贴快捷键`, "success");
      } else {
        toast(`已写入 ${label} 剪贴板`, "success");
      }
    } catch (err) { toast(err.message || "写入失败", "error"); }
    finally { clipPushBtn.disabled = clipPasteBtn.disabled = false; }
  }
  clipPushBtn.addEventListener("click", () => pushRemoteClipboard(false));
  clipPasteBtn.addEventListener("click", () => pushRemoteClipboard(true));

  function applyQuality(next) {
    if (!next || next === state.preset) return;
    state.preset = next;
    if (state.multiView) {
      const preset = next === "hd" ? "balanced" : next;
      for (const p of state.multiPanes) {
        if (p.ws?.readyState === WebSocket.OPEN) {
          p.ws.send(JSON.stringify({type:"config",preset,requestKeyframe:true}));
        }
      }
    } else {
      resetH264Decoder();
      sendControl({type:"config",preset:next,requestKeyframe:true});
    }
  }

  overlay.querySelectorAll("[data-rdp-preset]").forEach(btn => {
    btn.addEventListener("click", () => {
      const next = btn.dataset.rdpPreset;
      state.autoQuality = next === "auto";
      resetQualitySamples();
      applyQuality(state.autoQuality ? "balanced" : next);
      syncPresetButtons();
      savePrefs();
    });
  });

  function setStreamsPaused(pausedVal) {
    if (state.multiView) {
      for (const p of state.multiPanes) {
        if (p.ws && p.ws.readyState === WebSocket.OPEN) {
          try { p.ws.send(JSON.stringify({ type: "config", paused: pausedVal, requestKeyframe: !pausedVal })); } catch {}
        }
      }
    } else {
      sendControl({ type: "config", paused: pausedVal, requestKeyframe: !pausedVal });
    }
  }

  pauseBtn.addEventListener("click", () => {
    if (!state.paused) releaseAllInputs();
    state.paused = !state.paused;
    state.autoPausedByHide = false;
    syncPauseUI();
    setStreamsPaused(state.paused);
  });
  $("rdp-resume").addEventListener("click", () => { if (state.paused) pauseBtn.click(); });

  function syncScaleUI() {
    overlay.classList.toggle("scale-native", state.scaleNative);
    fitRemoteFrame();
    scaleBtn.classList.toggle("active", state.scaleNative);
    if (popScaleBtn) {
      popScaleBtn.textContent = state.scaleNative ? "画面：1:1 原尺寸" : "画面：自适应";
      popScaleBtn.classList.toggle("rdp-btn-accent", state.scaleNative);
    }
  }
  scaleBtn.addEventListener("click", () => {
    state.scaleNative = !state.scaleNative;
    syncScaleUI();
    savePrefs();
    closePopovers();
    toast(state.scaleNative ? "已切换为 1:1 原始像素视图" : "已切换为自适应铺满视图", "info");
  });
  if (popScaleBtn) popScaleBtn.addEventListener("click", () => scaleBtn.click());
  if (popPauseBtn) popPauseBtn.addEventListener("click", () => pauseBtn.click());

  collapseBtn.addEventListener("click", () => { state.hudCollapsed = true; syncHudCollapseUI(); });

  let miniDrag = null;
  miniPill.addEventListener("pointerdown", (e) => {
    e.stopPropagation();
    const r = miniPill.getBoundingClientRect();
    miniDrag = { sx: e.clientX, sy: e.clientY, left: r.left, top: r.top, moved: false };
    try { miniPill.setPointerCapture(e.pointerId); } catch {}
  });
  miniPill.addEventListener("pointermove", (e) => {
    if (!miniDrag) return;
    const dx = e.clientX - miniDrag.sx, dy = e.clientY - miniDrag.sy;
    if (!miniDrag.moved && Math.hypot(dx, dy) > 6) miniDrag.moved = true;
    if (!miniDrag.moved) return;
    miniPill.style.left = `${clamp(miniDrag.left + dx, 8, window.innerWidth - miniPill.offsetWidth - 8)}px`;
    miniPill.style.top = `${clamp(miniDrag.top + dy, 8, window.innerHeight - miniPill.offsetHeight - 8)}px`;
    miniPill.style.right = "auto";
  });
  miniPill.addEventListener("pointerup", (e) => {
    if (!miniDrag) return;
    const moved = miniDrag.moved;
    miniDrag = null;
    try { miniPill.releasePointerCapture(e.pointerId); } catch {}
    if (!moved) { state.hudCollapsed = false; syncHudCollapseUI(); }
  });

  resetZoomBtn.addEventListener("click", () => { state.zoom = 1; state.panX = 0; state.panY = 0; applyViewportTransform(); savePrefs(); });
  $("rdp-zoom-btn").addEventListener("click", () => {
    if (state.zoom > 1.01) return resetZoomBtn.click();
    if (!state.hasFrame) return;
    state.zoom = 2;
    if (state.touchMode === "trackpad") {
      state.panX = (0.5 - state.cursorX) * canvas.offsetWidth * state.zoom;
      state.panY = (0.5 - state.cursorY) * canvas.offsetHeight * state.zoom;
    }
    applyViewportTransform();
    savePrefs();
    showGestureBadge(state.touchMode === "trackpad" ? "双指缩放 · 随指针移动" : "单指平移 · 双指缩放", 1700);
  });
  if (fullscreenBtn) {
    fullscreenBtn.addEventListener("click", () => {
      closePopovers();
      if (document.fullscreenElement === overlay) document.exitFullscreen().catch(() => toast("未能退出全屏", "warn"));
      else if (overlay.requestFullscreen) overlay.requestFullscreen().catch(() => toast("浏览器未允许全屏", "warn"));
      else toast("当前浏览器不支持全屏", "warn");
    });
  }
  $("rdp-exit-fullscreen").addEventListener("click", () => fullscreenBtn.click());

  overlay.querySelectorAll("[data-rdp-touch]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.touchMode = btn.dataset.rdpTouch || "direct";
      state.rightClickArmed = false;
      savePrefs();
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
      if (state.rightClickArmed) toast("已开启单次右键：轻点画面任意位置触发右键", "info");
    }
  });

  function syncMobilePanelState() {
    if (!hudBottom) return;
    const anyPanelOpen = !vkbdPanel.classList.contains("hidden") || !textBar.classList.contains("hidden");
    hudBottom.classList.toggle("panel-open", anyPanelOpen);
  }

  vkbdToggleBtn.addEventListener("click", () => {
    const show = vkbdPanel.classList.contains("hidden");
    vkbdPanel.classList.toggle("hidden", !show);
    vkbdToggleBtn.classList.toggle("active", show);
    if (show) textBar.classList.add("hidden");
    syncMobilePanelState();
  });
  vkbdClose.addEventListener("click", () => {
    vkbdPanel.classList.add("hidden");
    vkbdToggleBtn.classList.remove("active");
    syncMobilePanelState();
  });

  function sendTextBarContent(withEnter) {
    const val = textInput.value;
    if (val && !sendControl({ type: "text", text: val })) {
      toast("文字未发送，已保留输入。请确认远控可操作后再试", "warn");
      return;
    }
    if (val) textInput.value = "";
    if (withEnter && !sendControl({ type: "key", action: "tap", key: "Enter", code: "Enter" })) toast("回车未发送", "warn");
  }
  kbdToggleBtn.addEventListener("click", () => {
    const hidden = textBar.classList.toggle("hidden");
    if (!hidden) {
      vkbdPanel.classList.add("hidden");
      vkbdToggleBtn.classList.remove("active");
      textInput.focus({ preventScroll: true });
    }
    syncMobilePanelState();
    syncVisualViewportOffset();
  });
  for (const btn of [textSendBtn, textEnterBtn]) {
    btn.addEventListener("pointerdown", (e) => {
      if (document.activeElement === textInput) e.preventDefault();
    });
  }
  textSendBtn.addEventListener("click", () => sendTextBarContent(false));
  textEnterBtn.addEventListener("click", () => sendTextBarContent(true));
  textCloseBtn.addEventListener("click", () => {
    textBar.classList.add("hidden");
    textInput.blur();
    syncMobilePanelState();
    syncVisualViewportOffset();
  });
  textInput.addEventListener("keydown", (e) => {
    e.stopPropagation();
    if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); sendTextBarContent(true); }
    else if (e.key === "Escape") { textBar.classList.add("hidden"); syncMobilePanelState(); stage.focus(); }
  });

  $("rdp-menu-dismiss").addEventListener("click", () => {
    closePopovers();
    stage.focus({ preventScroll: true });
  });

  // ==================== 桌面端键鼠精准透传（支持原生拖动、跨屏拖动、跨窗交接与全键盘修饰键） ====================
  let lastTouchEventAt = -Infinity;
  function isRecentTouch() { return (performance.now() - lastTouchEventAt) < 500; }
  function mapMouseButton(btn) { return btn === 2 ? "right" : (btn === 1 ? "middle" : "left"); }
  function buttonBit(btn) { return btn === 2 ? 2 : (btn === 1 ? 4 : 1); }

  canvas.addEventListener("contextmenu", (e) => e.preventDefault());

  canvas.addEventListener("pointerenter", (e) => {
    if (e.pointerType !== "mouse" || isRecentTouch() || !state.hasFrame || state.pipMode || state.multiView) return;
    calibrateScreenOffset(e);
    if (hasSiblingPeerWindow()) broadcastPeer({ type: "alive" });
    // 兼容旧交接路径：若源窗口已释放捕获且鼠标按住拖入本窗，直接接管
    if (state.remoteHandoff && (Date.now() - state.remoteHandoff.ts < 3000) && (e.buttons & 7)) {
      state.activeButtons = e.buttons & 7;
      state.activeDragDisplay = state.display;
      state.remoteHandoff = null;
      const pt = clientPointToNormalized(e.clientX, e.clientY);
      if (pt) {
        sendMouse("move", pt.nx, pt.ny, { display: state.display, buttons: state.activeButtons, ...extractMouseMods(e) });
      }
    }
  });

  canvas.addEventListener("pointermove", (e) => {
    if (e.pointerType !== "mouse" || isRecentTouch() || !state.hasFrame || state.pipMode || state.multiView) return;
    calibrateScreenOffset(e);
    const btns = e.buttons & 7;

    if (state.activeButtons !== 0 && btns === 0) {
      // 用户在窗口外松开了鼠标按键，自动补发释放防止远端粘滞
      state.activeButtons = 0;
      setPeerDragHover("");
      flushPendingMouseMove();
      const peer = hitTestPeerWindow(e.screenX, e.screenY) || state.lastPeerDrop;
      if (peer && state.activeDragDisplay !== state.display) {
        sendMouse("up", peer.nx, peer.ny, { display: peer.display, button: "left", buttons: 0, ...extractMouseMods(e) });
      } else {
        const pt = clientPointToNormalized(e.clientX, e.clientY);
        if (pt) sendMouse("up", pt.nx, pt.ny, { display: state.display, button: "left", buttons: 0, ...extractMouseMods(e) });
      }
      state.lastPeerDrop = null;
      state.activeDragDisplay = state.display;
      broadcastPeer({ type: "drag_done" });
      return;
    }

    // 核心：按住鼠标拖窗且存在同设备的另一块独立显示器窗口时，保持 PointerCapture，
    // 直接按全局屏幕坐标实时路由到目标独立窗口所属的远端显示器，全程不断拖、不丢 pointerup！
    if (btns !== 0 && hasSiblingPeerWindow()) {
      const peer = hitTestPeerWindow(e.screenX, e.screenY);
      if (peer) {
        state.activeDragDisplay = peer.display;
        state.lastPeerDrop = peer;
        setPeerDragHover(peer.winId);
        sendMouseMoveThrottled(peer.nx, peer.ny, { display: peer.display, buttons: btns, ...extractMouseMods(e) });
        return;
      }
      // 若鼠标正穿过两个独立窗口之间的桌面缝隙：
      const rect = canvas.getBoundingClientRect();
      const insideSelf = e.clientX >= rect.left && e.clientX <= rect.right && e.clientY >= rect.top && e.clientY <= rect.bottom;
      if (!insideSelf) {
        setPeerDragHover("");
        if (state.activeDragDisplay !== state.display) {
          // 已进入过另一块屏但在窗外缝隙中，暂不把窗口扯回原屏，等待进入目标窗或返回本窗
          return;
        }
      } else {
        setPeerDragHover("");
        state.activeDragDisplay = state.display;
        state.lastPeerDrop = null;
      }
    }

    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    sendMouseMoveThrottled(pt.nx, pt.ny, { display: state.display, buttons: btns, ...extractMouseMods(e) });
  });

  canvas.addEventListener("pointerdown", (e) => {
    if (e.pointerType !== "mouse" || isRecentTouch() || !state.hasFrame || state.multiView) return;
    if (state.pipMode) { setPipMode(false); return; }
    if (!canControl()) return;
    e.preventDefault();
    closePopovers();
    stage.focus();
    calibrateScreenOffset(e);
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    flushPendingMouseMove();
    const btn = mapMouseButton(e.button);
    state.activeButtons = (e.buttons & 7) || buttonBit(e.button);
    state.activeDragDisplay = state.display;
    state.lastPeerDrop = null;
    setPeerDragHover("");
    // 按下瞬间向所有同设备独立窗口广播一次坐标刷新，确保跨窗拖动前拿到最新窗口位置
    if (hasSiblingPeerWindow()) broadcastPeer({ type: "query_rect" });
    try { canvas.setPointerCapture(e.pointerId); } catch {}
    sendMouse("down", pt.nx, pt.ny, { display: state.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
  });

  canvas.addEventListener("pointerup", (e) => {
    if (e.pointerType !== "mouse" || isRecentTouch() || !state.hasFrame || state.pipMode || state.multiView) return;
    e.preventDefault();
    flushPendingMouseMove();
    const btn = mapMouseButton(e.button);
    state.activeButtons = e.buttons & 7;
    try { canvas.releasePointerCapture(e.pointerId); } catch {}
    setPeerDragHover("");

    const peer = hasSiblingPeerWindow() ? hitTestPeerWindow(e.screenX, e.screenY) : null;
    if (peer) {
      sendMouse("up", peer.nx, peer.ny, { display: peer.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
      if (state.activeButtons === 0) {
        broadcastPeer({ type: "focus_peer", targetWinId: peer.winId });
        broadcastPeer({ type: "drag_done" });
      }
      state.lastPeerDrop = null;
      state.activeDragDisplay = state.display;
      return;
    }
    if (state.activeDragDisplay !== state.display && state.lastPeerDrop) {
      const drop = state.lastPeerDrop;
      sendMouse("up", drop.nx, drop.ny, { display: drop.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
      if (state.activeButtons === 0) broadcastPeer({ type: "drag_done" });
      state.lastPeerDrop = null;
      state.activeDragDisplay = state.display;
      return;
    }

    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (!pt) return;
    sendMouse("up", pt.nx, pt.ny, { display: state.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
    if (state.activeButtons === 0) broadcastPeer({ type: "drag_done" });
    state.lastPeerDrop = null;
    state.activeDragDisplay = state.display;
  });

  function flushWheel() {
    clearTimeout(state.wheelTimer);
    const target = state.wheelTarget;
    const deltaX = state.wheelAccX, deltaY = state.wheelAccY;
    state.wheelTarget = state.wheelTimer = null;
    state.wheelAccX = state.wheelAccY = 0;
    if (!target) return;
    state.lastWheelAt = performance.now();
    sendMouse("wheel", target.nx, target.ny, { display: target.display, deltaX, deltaY, ...target.mods });
  }

  function queueWheel(e, nx, ny, display) {
    if (!canControl()) return;
    flushPendingMouseMove();
    const mods = extractMouseMods(e);
    const prev = state.wheelTarget;
    if (prev && (display !== prev.display || Object.keys(mods).some(k => mods[k] !== prev.mods[k]))) flushWheel();
    state.wheelTarget = { nx, ny, display, mods };
    state.wheelAccX += e.deltaX;
    state.wheelAccY += e.deltaY;
    const remaining = 16 - (performance.now() - state.lastWheelAt);
    if (remaining <= 0) flushWheel();
    else if (!state.wheelTimer) state.wheelTimer = setTimeout(flushWheel, remaining);
  }

  canvas.addEventListener("wheel", (e) => {
    if (!canControl() || state.multiView) return;
    e.preventDefault();
    const pt = clientPointToNormalized(e.clientX, e.clientY);
    if (pt) { state.wheelLastNx = pt.nx; state.wheelLastNy = pt.ny; }
    queueWheel(e, state.wheelLastNx, state.wheelLastNy, state.display);
  }, { passive: false });

  // ===== 双屏并排舞台：无缝跨显示器鼠标移动与窗口拖动 =====
  function hitTestMultiPane(clientX, clientY) {
    let best = null;
    let bestDist = Infinity;
    for (const p of state.multiPanes) {
      const r = p.canvas.getBoundingClientRect();
      if (!p.ready) {
        const bounds = p.el.getBoundingClientRect();
        if (clientX >= bounds.left && clientX <= bounds.right && clientY >= bounds.top && clientY <= bounds.bottom) return null;
        continue;
      }
      if (!r.width || !r.height) continue;
      if (clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom) {
        return {
          pane: p,
          display: p.display,
          nx: clamp((clientX - r.left) / r.width, 0, 1),
          ny: clamp((clientY - r.top) / r.height, 0, 1),
        };
      }
      const cx = clamp(clientX, r.left, r.right);
      const cy = clamp(clientY, r.top, r.bottom);
      const d = Math.hypot(clientX - cx, clientY - cy);
      if (d < bestDist) {
        bestDist = d;
        best = {
          pane: p,
          display: p.display,
          nx: clamp((cx - r.left) / r.width, 0, 1),
          ny: clamp((cy - r.top) / r.height, 0, 1),
        };
      }
    }
    return best;
  }

  function highlightMultiPane(activePane) {
    for (const p of state.multiPanes) {
      p.el.classList.toggle("active-hover", p === activePane);
    }
  }

  if (multiGrid) {
    multiGrid.addEventListener("contextmenu", (e) => e.preventDefault());
    multiGrid.addEventListener("click", (e) => {
      const pop = e.target.closest("[data-pane-pop]");
      if (pop) {
        e.stopPropagation();
        const did = parseInt(pop.dataset.panePop, 10) || 0;
        openDetachedWindow(state.nodeId, did, false);
      }
    });
    multiGrid.addEventListener("pointerdown", (e) => {
      if (e.pointerType !== "mouse" || !state.multiView || !canControl()) return;
      if (e.target.closest("button")) return;
      e.preventDefault();
      closePopovers();
      stage.focus();
      const hit = hitTestMultiPane(e.clientX, e.clientY);
      if (!hit) return;
      flushPendingMouseMove();
      highlightMultiPane(hit.pane);
      const btn = mapMouseButton(e.button);
      state.activeButtons = (e.buttons & 7) || buttonBit(e.button);
      state.activeDragDisplay = hit.display;
      try { multiGrid.setPointerCapture(e.pointerId); } catch {}
      sendMouse("down", hit.nx, hit.ny, { display: hit.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
    });
    multiGrid.addEventListener("pointermove", (e) => {
      if (e.pointerType !== "mouse" || !state.multiView) return;
      const hit = hitTestMultiPane(e.clientX, e.clientY);
      if (!hit) return;
      highlightMultiPane(hit.pane);
      const btns = e.buttons & 7;
      state.activeDragDisplay = hit.display;
      sendMouseMoveThrottled(hit.nx, hit.ny, { display: hit.display, buttons: btns, ...extractMouseMods(e) });
    });
    multiGrid.addEventListener("pointerup", (e) => {
      if (e.pointerType !== "mouse" || !state.multiView) return;
      if (e.target.closest("[data-pane-pop]")) return;
      e.preventDefault();
      const hit = hitTestMultiPane(e.clientX, e.clientY);
      if (!hit) { releaseAllInputs(); return; }
      flushPendingMouseMove();
      const btn = mapMouseButton(e.button);
      state.activeButtons = e.buttons & 7;
      try { multiGrid.releasePointerCapture(e.pointerId); } catch {}
      sendMouse("up", hit.nx, hit.ny, { display: hit.display, button: btn, buttons: state.activeButtons, ...extractMouseMods(e) });
    });
    multiGrid.addEventListener("wheel", (e) => {
      if (!state.multiView) return;
      e.preventDefault();
      const hit = hitTestMultiPane(e.clientX, e.clientY);
      if (!hit) return;
      queueWheel(e, hit.nx, hit.ny, hit.display);
    }, { passive: false });
  }

  // ===== 桌面端全键盘 down/up 映射（含 Windows 左 Ctrl ↔ Mac ⌘ 自动映射与失焦防卡键） =====
  function buildMappedKeyPayload(e, action) {
    const swap = !isClientMac && state.targetOs === "macos" && state.swapWinCtrlToMacCmd;
    let code = e.code || "";
    let key = e.key || "";
    let ctrl = Boolean(e.ctrlKey);
    let alt = Boolean(e.altKey);
    let shift = Boolean(e.shiftKey);
    let meta = Boolean(e.metaKey);

    if (code === "ControlRight") {
      state.rightCtrlHeld = (action === "down");
    }
    if (swap) {
      if (code === "ControlLeft") {
        code = "MetaLeft";
        key = "Meta";
        meta = (action === "down");
        ctrl = state.rightCtrlHeld;
      } else if (code === "MetaLeft") {
        code = "ControlLeft";
        key = "Control";
        ctrl = (action === "down");
        meta = false;
      } else if (ctrl && !state.rightCtrlHeld) {
        meta = true;
        ctrl = false;
      }
    }
    return { type: "key", action, key, code, ctrl, alt, shift, meta };
  }

  window.addEventListener("keydown", (e) => {
    if (!canControl() || e.defaultPrevented) return;
    if (moreMobile.getAttribute("aria-expanded") === "true" || [devicePopover, clipPopover, filesPopover].some((el) => !el.classList.contains("hidden"))) return;
    const tag = (document.activeElement?.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
    if (e.isComposing || e.keyCode === 229) return;
    e.preventDefault();
    const payload = buildMappedKeyPayload(e, "down");
    if (sendControl(payload)) state.heldKeys.set(e.code || e.key, payload);
  });

  window.addEventListener("keyup", (e) => {
    if (!state.open || state.pipMode) return;
    const k = e.code || e.key;
    if (!state.heldKeys.has(k)) return;
    e.preventDefault();
    state.heldKeys.delete(k);
    const payload = buildMappedKeyPayload(e, "up");
    sendControl(payload);
  });

  window.addEventListener("blur", () => {
    if (!state.open) return;
    // 若正在向同设备另一个远控窗口交接拖动手柄，不发 release_all，保留拖动连续性
    if (state.activeButtons && hasSiblingPeerWindow()) {
      for (const [, p] of state.heldKeys.entries()) {
        sendControl({ ...p, action: "up" });
      }
      state.heldKeys.clear();
      state.rightCtrlHeld = false;
      return;
    }
    releaseAllInputs();
  });

  // ==================== 手机端触控手势（全模式双指滚动 + 惯性滑动 + 焦点缩放 + 双击拖拽 + 加速触控板 + 软键盘避让） ====================
  let touchState = null;
  let lastTapTime = 0, lastTapX = 0, lastTapY = 0;

  function dist2(t1, t2) { return Math.hypot(t2.clientX - t1.clientX, t2.clientY - t1.clientY); }
  function clearLongPress() {
    if (touchState?.longPressTimer) { clearTimeout(touchState.longPressTimer); touchState.longPressTimer = null; }
  }

  function showGestureBadge(text, autoHideMs = 0) {
    if (!gestureBadge) return;
    if (state.gestureBadgeTimer) { clearTimeout(state.gestureBadgeTimer); state.gestureBadgeTimer = null; }
    gestureBadge.textContent = text;
    gestureBadge.classList.remove("hidden", "fading");
    if (autoHideMs > 0) {
      state.gestureBadgeTimer = setTimeout(() => {
        gestureBadge.classList.add("fading");
        state.gestureBadgeTimer = setTimeout(() => {
          gestureBadge.classList.add("hidden");
          gestureBadge.classList.remove("fading");
          state.gestureBadgeTimer = null;
        }, 200);
      }, autoHideMs);
    }
  }

  function hideGestureBadge() {
    if (!gestureBadge) return;
    if (state.gestureBadgeTimer) { clearTimeout(state.gestureBadgeTimer); state.gestureBadgeTimer = null; }
    gestureBadge.classList.add("hidden");
    gestureBadge.classList.remove("fading");
  }

  function cancelScrollMomentum() {
    if (state.scrollMomentumRaf) {
      cancelAnimationFrame(state.scrollMomentumRaf);
      state.scrollMomentumRaf = 0;
    }
  }

  function flushTouchWheel() {
    if (state.touchWheelTimer) {
      clearTimeout(state.touchWheelTimer);
      state.touchWheelTimer = null;
    }
    const dx = state.touchWheelAccX;
    const dy = state.touchWheelAccY;
    state.touchWheelAccX = 0;
    state.touchWheelAccY = 0;
    if (Math.abs(dx) > 0.2 || Math.abs(dy) > 0.2) {
      state.lastTouchWheelAt = performance.now();
      sendMouse("wheel", state.touchWheelNx, state.touchWheelNy, {
        deltaX: Number(dx.toFixed(1)),
        deltaY: Number(dy.toFixed(1)),
      });
    }
  }

  function queueTouchWheel(nx, ny, dx, dy) {
    state.touchWheelNx = nx;
    state.touchWheelNy = ny;
    state.touchWheelAccX += dx;
    state.touchWheelAccY += dy;
    const remaining = 16 - (performance.now() - state.lastTouchWheelAt);
    if (remaining <= 0) flushTouchWheel();
    else if (!state.touchWheelTimer) state.touchWheelTimer = setTimeout(flushTouchWheel, remaining);
  }

  function startScrollMomentum(nx, ny, initDxPerFrame, initDyPerFrame) {
    cancelScrollMomentum();
    let vx = clamp(initDxPerFrame, -160, 160);
    let vy = clamp(initDyPerFrame, -160, 160);
    if (Math.hypot(vx, vy) < 3.5) return;
    const startedAt = performance.now();
    let lastTs = startedAt;
    const step = (now) => {
      if (!state.open || !state.hasFrame || state.pipMode || now - startedAt > 300) {
        state.scrollMomentumRaf = 0;
        flushTouchWheel();
        return;
      }
      const dt = clamp(now - lastTs, 8, 36);
      lastTs = now;
      const factor = dt / 16.67;
      queueTouchWheel(nx, ny, vx * factor, vy * factor);
      const decay = Math.pow(0.87, factor);
      vx *= decay;
      vy *= decay;
      if (Math.hypot(vx, vy) < 1.8) {
        state.scrollMomentumRaf = 0;
        flushTouchWheel();
        return;
      }
      state.scrollMomentumRaf = requestAnimationFrame(step);
    };
    state.scrollMomentumRaf = requestAnimationFrame(step);
  }

  // 触控板在放大视图下自动平移视口，避免虚拟光标移出可见区域
  function autoPanForVirtualCursor() {
    if (state.touchMode !== "trackpad" || state.zoom <= 1.05) return;
    const sr = stage.getBoundingClientRect();
    const cr = virtualCursor.getBoundingClientRect();
    if (!sr.width || !sr.height || !cr.width) return;
    const cx = cr.left + cr.width / 2;
    const cy = cr.top + cr.height / 2;
    const margin = 46;
    let changed = false;
    if (cx < sr.left + margin) { state.panX += (sr.left + margin - cx); changed = true; }
    else if (cx > sr.right - margin) { state.panX -= (cx - (sr.right - margin)); changed = true; }
    if (cy < sr.top + margin) { state.panY += (sr.top + margin - cy); changed = true; }
    else if (cy > sr.bottom - margin) { state.panY -= (cy - (sr.bottom - margin)); changed = true; }
    if (changed) applyViewportTransform();
  }

  function finishRemoteTouchDrag(clientX, clientY) {
    if (!touchState?.draggingRemote) return;
    touchState.draggingRemote = false;
    virtualCursor.classList.remove("dragging");
    flushPendingMouseMove();
    if (state.touchMode === "trackpad") {
      sendMouse("up", state.cursorX, state.cursorY, { button: "left", buttons: 0 });
    } else {
      const pt = clientPointToNormalized(clientX, clientY);
      if (pt) sendMouse("up", pt.nx, pt.ny, { button: "left", buttons: 0 });
    }
    hideGestureBadge();
  }

  // 和桌面鼠标一致，每次轻点只产生一对按下和松开；由受控端识别连续点击。
  function tapPrimary(nx, ny) {
    flushPendingMouseMove();
    sendMouse("down", nx, ny, { button: "left", buttons: 1 });
    sendMouse("up", nx, ny, { button: "left", buttons: 0 });
  }

  function syncVisualViewportOffset() {
    if (!state.open || isDesktopViewport()) {
      overlay.style.setProperty("--rdp-kb-offset", "0px");
      return;
    }
    const vv = window.visualViewport;
    if (!vv) return;
    const kbHeight = Math.max(0, Math.round(window.innerHeight - vv.height - vv.offsetTop));
    overlay.style.setProperty("--rdp-kb-offset", `${kbHeight > 80 ? kbHeight : 0}px`);
  }

  if (window.visualViewport) {
    window.visualViewport.addEventListener("resize", syncVisualViewportOffset);
    window.visualViewport.addEventListener("scroll", syncVisualViewportOffset);
  }

  let lastMultiTouchEndAt = 0;

  function findTouchById(touchList, id) {
    for (let i = 0; i < touchList.length; i++) {
      if (touchList[i].identifier === id) return touchList[i];
    }
    return null;
  }

  function startTwoFingerState(t1, t2, now, perfNow, carryScroll = null) {
    clearLongPress();
    cancelPendingMouseMove();
    lastTapTime = 0;
    const midX = (t1.clientX + t2.clientX) / 2;
    const midY = (t1.clientY + t2.clientY) / 2;
    // 延续连续双指滚（2→1→2）时保留原落点与滚动锁，避免指针来回跳动
    if (carryScroll && carryScroll.wasScroll) {
      touchState = {
        phase: "two_scroll",
        hadMultiTouch: true,
        pairIds: [t1.identifier, t2.identifier],
        start1X: t1.clientX, start1Y: t1.clientY,
        start2X: t2.clientX, start2Y: t2.clientY,
        startDist: Math.max(10, dist2(t1, t2)),
        startZoom: state.zoom,
        startPanX: state.panX,
        startPanY: state.panY,
        startMidX: midX,
        startMidY: midY,
        lastMidX: midX,
        lastMidY: midY,
        lastTs: perfNow,
        velX: 0,
        velY: 0,
        scrollAxis: carryScroll.scrollAxis || null,
        targetNx: carryScroll.targetNx,
        targetNy: carryScroll.targetNy,
        moved: true,
        momentumStarted: false,
        startTime: now,
      };
      return;
    }
    const targetPt = state.touchMode === "trackpad"
      ? { nx: state.cursorX, ny: state.cursorY }
      : (clientPointToNormalized(midX, midY) || { nx: 0.5, ny: 0.5 });
    touchState = {
      phase: "two_pending", // two_pending | two_scroll | two_pinch
      hadMultiTouch: true,
      pairIds: [t1.identifier, t2.identifier],
      start1X: t1.clientX, start1Y: t1.clientY,
      start2X: t2.clientX, start2Y: t2.clientY,
      startDist: Math.max(10, dist2(t1, t2)),
      startZoom: state.zoom,
      startPanX: state.panX,
      startPanY: state.panY,
      startMidX: midX,
      startMidY: midY,
      lastMidX: midX,
      lastMidY: midY,
      lastTs: perfNow,
      velX: 0,
      velY: 0,
      scrollAxis: null, // null | "y" | "x" | "free"
      targetNx: targetPt.nx,
      targetNy: targetPt.ny,
      moved: false,
      momentumStarted: false,
      startTime: now,
    };
  }

  stage.addEventListener("touchstart", (e) => {
    if (!state.open || !state.hasFrame) return;
    if (state.pipMode) { setPipMode(false); return; }
    if (e.target.closest("button, select, input, textarea")) return;
    const now = Date.now();
    const perfNow = performance.now();
    lastTouchEventAt = perfNow;
    closePopovers();
    cancelScrollMomentum();
    e.preventDefault();

    if (e.touches.length === 1) {
      // 如果仍处于多指手势后的锁定态，绝不降级为单指点击或移动
      if (touchState?.hadMultiTouch) return;
      const t = e.touches[0];
      // 直点不能把画面外的黑边映射到远端屏幕边缘；触控板仍能在整个舞台移动指针。
      if (state.touchMode === "direct" && !clientPointToNormalized(t.clientX, t.clientY, true)) {
        lastTapTime = 0;
        return;
      }
      const recentMulti = (perfNow - lastMultiTouchEndAt) < 220;
      const isDoubleWindow = !recentMulti
        && (now - lastTapTime < 280)
        && Math.hypot(t.clientX - lastTapX, t.clientY - lastTapY) < 32;
      touchState = {
        phase: "single_pending",
        hadMultiTouch: false,
        primaryId: t.identifier,
        startX: t.clientX,
        startY: t.clientY,
        lastX: t.clientX,
        lastY: t.clientY,
        startPerf: perfNow,
        lastTs: perfNow,
        recentMulti,
        moved: false,
        pendingDoubleHold: isDoubleWindow,
        draggingRemote: false,
        panningViewport: false,
        longPressed: false,
        startTime: now,
        longPressTimer: null,
      };
      if (state.touchMode === "direct" && !isDoubleWindow) {
        touchState.longPressTimer = setTimeout(() => {
          if (!touchState || touchState.phase !== "single_pending" || touchState.moved || touchState.hadMultiTouch) return;
          touchState.longPressed = true;
          const pt = clientPointToNormalized(t.clientX, t.clientY);
          if (pt) {
            sendMouse("click", pt.nx, pt.ny, { button: "right" });
            showTapRipple(t.clientX, t.clientY, true);
            showGestureBadge("右键点击", 750);
            navigator.vibrate?.(20);
          }
        }, 430);
      }
    } else if (e.touches.length === 2) {
      const carry = (touchState?.phase === "locked_after_multi" && touchState.wasScroll)
        ? { wasScroll: true, targetNx: touchState.targetNx, targetNy: touchState.targetNy, scrollAxis: touchState.scrollAxis }
        : null;
      if (touchState?.draggingRemote) {
        finishRemoteTouchDrag(touchState.lastX, touchState.lastY);
      }
      startTwoFingerState(e.touches[0], e.touches[1], now, perfNow, carry);
    } else if (e.touches.length >= 3) {
      clearLongPress();
      cancelPendingMouseMove();
      lastTapTime = 0;
      if (touchState?.draggingRemote) {
        finishRemoteTouchDrag(touchState.lastX, touchState.lastY);
      }
      flushTouchWheel();
      const cx = (e.touches[0].clientX + e.touches[1].clientX + e.touches[2].clientX) / 3;
      const cy = (e.touches[0].clientY + e.touches[1].clientY + e.touches[2].clientY) / 3;
      touchState = {
        phase: "three_pending",
        hadMultiTouch: true,
        startX: cx,
        startY: cy,
        moved: false,
        startTime: now,
      };
    }
  }, { passive: false });

  stage.addEventListener("touchmove", (e) => {
    if (!touchState || !state.open || !state.hasFrame || state.pipMode) return;
    const perfNow = performance.now();
    lastTouchEventAt = perfNow;
    e.preventDefault();

    // 多指抬起一根手指后的锁定阶段：彻底吞掉残余单指微动，防止指针乱飘或误点击
    if (touchState.phase === "locked_after_multi") return;

    if ((touchState.phase === "single_pending" || touchState.phase === "single_active") && e.touches.length === 1 && !touchState.hadMultiTouch) {
      const t = findTouchById(e.touches, touchState.primaryId);
      if (!t) return;
      const dxTotal = t.clientX - touchState.startX;
      const dyTotal = t.clientY - touchState.startY;
      const totalDist = Math.hypot(dxTotal, dyTotal);

      if (touchState.phase === "single_pending") {
        if (touchState.longPressed) return;
        const elapsed = perfNow - touchState.startPerf;
        // 双指落手容错窗：参考 RustDesk / Moonlight，等待第二根手指落屏，绝不提前触发左键按下或指针飘移
        if (touchState.pendingDoubleHold) {
          if (totalDist <= 7) return;
          touchState.moved = true;
          touchState.pendingDoubleHold = false;
          touchState.phase = "single_active";
          lastTapTime = 0;
          clearLongPress();
          touchState.draggingRemote = true;
          if (state.touchMode === "trackpad") {
            sendMouse("down", state.cursorX, state.cursorY, { button: "left", buttons: 1 });
            virtualCursor.classList.add("dragging");
          } else {
            const startPt = clientPointToNormalized(touchState.startX, touchState.startY);
            if (startPt) sendMouse("down", startPt.nx, startPt.ny, { button: "left", buttons: 1 });
          }
          touchState.lastX = t.clientX;
          touchState.lastY = t.clientY;
          touchState.lastTs = perfNow;
          showGestureBadge("✋ 拖拽锁定");
          navigator.vibrate?.(15);
          return;
        }

        const isTrackpad = state.touchMode === "trackpad";
        const graceMs = isTrackpad
          ? (touchState.recentMulti ? 110 : 55)
          : (touchState.recentMulti ? 150 : 90);
        const slopPx = isTrackpad ? 8 : 14;
        // 触控板非连滚场景下极快单指甩动（>30px）直接响应；其余一律守住双指容错窗
        const fastTrackpadBypass = isTrackpad && !touchState.recentMulti && totalDist > 30;

        if (totalDist < slopPx) return;
        // 快速划过后在容错窗内松手，也不应把它当作轻点。
        touchState.moved = true;
        if (elapsed < graceMs && !fastTrackpadBypass) {
          // 仍处于双指落手容错窗内，仅取消长按定时器，绝不提前发任何 mouse down/move！
          clearLongPress();
          return;
        }

        // 正式提交为单指活动态，重新锚定 lastX/lastY 消除起步跳变
        clearLongPress();
        touchState.moved = true;
        touchState.phase = "single_active";
        touchState.lastX = t.clientX;
        touchState.lastY = t.clientY;
        touchState.lastTs = perfNow;

        if (!isTrackpad) {
          if (state.zoom > 1.05 || state.scaleNative) {
            touchState.panningViewport = true;
          } else {
            const startPt = clientPointToNormalized(touchState.startX, touchState.startY) || clientPointToNormalized(t.clientX, t.clientY);
            if (startPt) {
              touchState.draggingRemote = true;
              sendMouse("down", startPt.nx, startPt.ny, { button: "left", buttons: 1 });
            }
          }
        }
        return;
      }

      // single_active：按严格 identifier 增量推进，单帧限幅防触控毛刺导致指针飞出
      const rawStepX = t.clientX - touchState.lastX;
      const rawStepY = t.clientY - touchState.lastY;
      const dt = clamp(perfNow - (touchState.lastTs || perfNow), 8, 40);
      touchState.lastX = t.clientX;
      touchState.lastY = t.clientY;
      touchState.lastTs = perfNow;

      const stepX = clamp(rawStepX, -90, 90);
      const stepY = clamp(rawStepY, -90, 90);

      if (state.touchMode === "trackpad") {
        const rect = canvas.getBoundingClientRect();
        if (rect.width > 0 && rect.height > 0) {
          const speed = Math.hypot(stepX, stepY) / dt; // px/ms
          const gain = 0.85 + clamp(speed * 0.75, 0, 1.35);
          state.cursorX = clamp(state.cursorX + (stepX * gain) / rect.width, 0, 1);
          state.cursorY = clamp(state.cursorY + (stepY * gain) / rect.height, 0, 1);
          updateVirtualCursorPos();
          autoPanForVirtualCursor();
          sendMouseMoveThrottled(state.cursorX, state.cursorY, touchState.draggingRemote ? { buttons: 1 } : {});
        }
      } else if (touchState.draggingRemote) {
        const pt = clientPointToNormalized(t.clientX, t.clientY);
        if (pt) sendMouseMoveThrottled(pt.nx, pt.ny, { buttons: 1 });
      } else if (touchState.panningViewport) {
        state.panX += stepX;
        state.panY += stepY;
        applyViewportTransform();
      }
    } else if ((touchState.phase === "two_pending" || touchState.phase === "two_scroll" || touchState.phase === "two_pinch") && e.touches.length === 2) {
      const t1 = findTouchById(e.touches, touchState.pairIds[0]) || e.touches[0];
      const t2 = findTouchById(e.touches, touchState.pairIds[1]) || e.touches[1];
      if (!t1 || !t2 || t1.identifier === t2.identifier) return;

      const curDist = Math.max(10, dist2(t1, t2));
      const midX = (t1.clientX + t2.clientX) / 2;
      const midY = (t1.clientY + t2.clientY) / 2;
      const distRatio = curDist / touchState.startDist;
      const distDelta = Math.abs(curDist - touchState.startDist);
      const midDeltaX = midX - touchState.startMidX;
      const midDeltaY = midY - touchState.startMidY;
      const midMove = Math.hypot(midDeltaX, midDeltaY);

      if (Math.abs(distRatio - 1) > 0.08 || midMove > 10) touchState.moved = true;

      // 向量点积意图判定：双指同向平行滑动 → 双指滚动；双指反向捏合/张开 → 焦点缩放
      if (touchState.phase === "two_pending") {
        const d1x = t1.clientX - touchState.start1X;
        const d1y = t1.clientY - touchState.start1Y;
        const d2x = t2.clientX - touchState.start2X;
        const d2y = t2.clientY - touchState.start2Y;
        const dot = d1x * d2x + d1y * d2y;

        if ((dot < -40 && distDelta > 16) || (distDelta > 20 && distDelta > midMove * 0.72 && Math.abs(distRatio - 1) > 0.08)) {
          touchState.phase = "two_pinch";
        } else if (midMove > 10 && (dot >= -20 || distDelta < midMove * 0.65)) {
          touchState.phase = "two_scroll";
          cancelPendingMouseMove();
          const dir = state.naturalScroll ? -1 : 1;
          const initScale = 2.2;
          const nx = state.touchMode === "trackpad" ? state.cursorX : touchState.targetNx;
          const ny = state.touchMode === "trackpad" ? state.cursorY : touchState.targetNy;
          if (Math.abs(midDeltaY) >= Math.abs(midDeltaX) * 1.35) {
            touchState.scrollAxis = "y";
            showGestureBadge("⇅ 双指滚动", 850);
            queueTouchWheel(nx, ny, 0, midDeltaY * dir * initScale);
          } else if (Math.abs(midDeltaX) >= Math.abs(midDeltaY) * 1.35) {
            touchState.scrollAxis = "x";
            showGestureBadge("⇄ 横向滚动", 850);
            queueTouchWheel(nx, ny, midDeltaX * dir * initScale, 0);
          } else {
            touchState.scrollAxis = "free";
            showGestureBadge("✥ 双指滚动", 850);
            queueTouchWheel(nx, ny, midDeltaX * dir * initScale, midDeltaY * dir * initScale);
          }
          touchState.lastMidX = midX;
          touchState.lastMidY = midY;
          touchState.lastTs = perfNow;
          return;
        } else {
          return;
        }
      }

      if (touchState.phase === "two_scroll") {
        const dt = clamp(perfNow - (touchState.lastTs || perfNow), 8, 40);
        let moveX = clamp(midX - touchState.lastMidX, -90, 90);
        let moveY = clamp(midY - touchState.lastMidY, -90, 90);
        touchState.lastMidX = midX;
        touchState.lastMidY = midY;
        touchState.lastTs = perfNow;

        if (touchState.scrollAxis === "y" && Math.abs(moveX) < Math.abs(moveY) * 0.45) {
          moveX = 0;
        } else if (touchState.scrollAxis === "x" && Math.abs(moveY) < Math.abs(moveX) * 0.45) {
          moveY = 0;
        }

        const dir = state.naturalScroll ? -1 : 1;
        const scrollGain = 2.4;
        const nx = state.touchMode === "trackpad" ? state.cursorX : touchState.targetNx;
        const ny = state.touchMode === "trackpad" ? state.cursorY : touchState.targetNy;
        if (Math.abs(moveX) > 0.3 || Math.abs(moveY) > 0.3) {
          queueTouchWheel(nx, ny, moveX * dir * scrollGain, moveY * dir * scrollGain);
          const instVx = moveX / dt;
          const instVy = moveY / dt;
          touchState.velX = touchState.velX * 0.35 + instVx * 0.65;
          touchState.velY = touchState.velY * 0.35 + instVy * 0.65;
        }
      } else if (touchState.phase === "two_pinch") {
        const rawZoom = clamp(touchState.startZoom * distRatio, 1, 4);
        const nextZoom = rawZoom <= 1.03 ? 1 : rawZoom;
        const sr = stage.getBoundingClientRect();
        const focusX = touchState.startMidX - (sr.left + sr.width / 2);
        const focusY = touchState.startMidY - (sr.top + sr.height / 2);
        const zoomFactor = nextZoom / Math.max(0.01, touchState.startZoom);
        state.zoom = nextZoom;
        state.panX = focusX - (focusX - touchState.startPanX) * zoomFactor + midDeltaX;
        state.panY = focusY - (focusY - touchState.startPanY) * zoomFactor + midDeltaY;
        applyViewportTransform();
        showGestureBadge(`缩放 ${Math.round(state.zoom * 100)}%`, 850);
      }
    } else if (touchState.phase === "three_pending" && e.touches.length >= 3) {
      const cx = (e.touches[0].clientX + e.touches[1].clientX + e.touches[2].clientX) / 3;
      const cy = (e.touches[0].clientY + e.touches[1].clientY + e.touches[2].clientY) / 3;
      if (Math.hypot(cx - touchState.startX, cy - touchState.startY) > 18) touchState.moved = true;
    }
  }, { passive: false });

  stage.addEventListener("touchend", (e) => {
    if (!touchState || !state.open || !state.hasFrame || state.pipMode) return;
    if (touchState.hadMultiTouch && !e.touches.length) savePrefs();
    const perfNow = performance.now();
    lastTouchEventAt = perfNow;
    clearLongPress();

    if ((touchState.phase === "single_pending" || touchState.phase === "single_active") && !touchState.hadMultiTouch && e.touches.length === 0) {
      if (touchState.draggingRemote) {
        finishRemoteTouchDrag(touchState.lastX, touchState.lastY);
      } else if (touchState.phase === "single_pending" && !touchState.moved && !touchState.longPressed && canControl()) {
        const now = Date.now();
        const isDouble = touchState.pendingDoubleHold
          || (!touchState.recentMulti && (now - lastTapTime < 280) && Math.hypot(touchState.startX - lastTapX, touchState.startY - lastTapY) < 32);
        const x = isDouble ? lastTapX : touchState.startX;
        const y = isDouble ? lastTapY : touchState.startY;
        lastTapTime = isDouble || state.rightClickArmed ? 0 : now;
        lastTapX = touchState.startX;
        lastTapY = touchState.startY;
        if (state.touchMode === "trackpad") {
          tapPrimary(state.cursorX, state.cursorY);
        } else {
          const pt = clientPointToNormalized(x, y, true);
          if (pt) {
            if (state.rightClickArmed) {
              state.rightClickArmed = false;
              syncTouchModeUI();
              sendMouse("click", pt.nx, pt.ny, { button: "right" });
              showTapRipple(touchState.startX, touchState.startY, true);
            } else {
              tapPrimary(pt.nx, pt.ny);
              showTapRipple(touchState.startX, touchState.startY, false);
            }
          }
        }
      }
      touchState = null;
      return;
    }

    if (touchState.phase === "two_scroll") {
      if (e.touches.length < 2 && !touchState.momentumStarted) {
        touchState.momentumStarted = true;
        flushTouchWheel();
        const recentlyMoved = (perfNow - (touchState.lastTs || 0)) < 90;
        const speed = Math.hypot(touchState.velX || 0, touchState.velY || 0);
        if (recentlyMoved && speed > 0.24) {
          const dir = state.naturalScroll ? -1 : 1;
          const nx = state.touchMode === "trackpad" ? state.cursorX : touchState.targetNx;
          const ny = state.touchMode === "trackpad" ? state.cursorY : touchState.targetNy;
          startScrollMomentum(nx, ny, touchState.velX * 16.67 * dir * 2.0, touchState.velY * 16.67 * dir * 2.0);
        }
      }
      if (e.touches.length > 0) {
        // 还有一根手指留在屏幕上：切入锁定态，既防误点，又支持 2→1→2 无缝继续滚
        touchState = {
          phase: "locked_after_multi",
          hadMultiTouch: true,
          wasScroll: true,
          targetNx: touchState.targetNx,
          targetNy: touchState.targetNy,
          scrollAxis: touchState.scrollAxis,
        };
        return;
      }
    } else if (touchState.phase === "two_pending") {
      if (!touchState.moved && Date.now() - touchState.startTime < 280 && e.touches.length === 0) {
        if (state.touchMode === "trackpad") {
          sendMouse("click", state.cursorX, state.cursorY, { button: "right" });
        } else {
          const pt = clientPointToNormalized(touchState.startMidX, touchState.startMidY);
          if (pt) {
            sendMouse("click", pt.nx, pt.ny, { button: "right" });
            showTapRipple(touchState.startMidX, touchState.startMidY, true);
          }
        }
        showGestureBadge("右键点击", 750);
        navigator.vibrate?.(15);
      } else if (e.touches.length > 0 && touchState.moved) {
        touchState = { phase: "locked_after_multi", hadMultiTouch: true, wasScroll: false };
        return;
      }
    } else if (touchState.phase === "two_pinch" && e.touches.length > 0) {
      touchState = { phase: "locked_after_multi", hadMultiTouch: true, wasScroll: false };
      return;
    } else if (touchState.phase === "three_pending" && !touchState.moved && Date.now() - touchState.startTime < 320 && e.touches.length === 0) {
      if (state.hudCollapsed) {
        state.hudCollapsed = false;
        syncHudCollapseUI();
        showGestureBadge("已展开工具栏", 950);
      } else {
        vkbdToggleBtn.click();
        showGestureBadge(vkbdPanel.classList.contains("hidden") ? "⌨ 已收起键盘" : "⌨ 已展开键盘", 950);
      }
      navigator.vibrate?.(12);
    }

    if (e.touches.length === 0) {
      if (touchState?.hadMultiTouch) {
        lastMultiTouchEndAt = perfNow;
        lastTapTime = 0;
      }
      touchState = null;
    }
  }, { passive: false });

  stage.addEventListener("touchcancel", () => {
    lastTouchEventAt = performance.now();
    clearLongPress();
    cancelPendingMouseMove();
    cancelScrollMomentum();
    flushTouchWheel();
    if (touchState?.draggingRemote) {
      finishRemoteTouchDrag(touchState.lastX, touchState.lastY);
    }
    if (touchState?.hadMultiTouch) {
      lastMultiTouchEndAt = performance.now();
      lastTapTime = 0;
    }
    touchState = null;
  });

  function syncAppVisibility() {
    if (!state.open) return;
    if (state.appPaused || document.hidden) {
      if (state.autoPausedByHide) return;
      releaseAllInputs();
      if (!state.paused) { state.autoPausedByHide = true; setStreamsPaused(true); }
    } else if (!overlay.classList.contains("hidden")) {
      if (state.autoPausedByHide && !state.paused) {
        state.autoPausedByHide = false;
        if (!hasControlChannel() && !state.hasExplicitError && !state.reconnectTimer && state.ws?.readyState === WebSocket.CLOSED) {
          onTransportLost();
        } else {
          setStreamsPaused(false);
        }
      }
    }
  }
  document.addEventListener("visibilitychange", syncAppVisibility);
  window.addEventListener("link:pause", () => { state.appPaused = true; syncAppVisibility(); });
  window.addEventListener("link:resume", () => { state.appPaused = false; syncAppVisibility(); });

  // ==================== 桌面端浏览器式统一多标签栏（对话 + 远控显示器分页，一拉即出原生独立窗） ====================
  function shortNodeTitle(nodeId) {
    const all = bridge()?.getNodes?.() || [];
    const found = all.find((n) => n.id === nodeId);
    const raw = (found && found.name) || state.nodeName || nodeId || "远控";
    return raw.length > 10 ? raw.slice(0, 9) + "…" : raw;
  }

  function makeRdpTabId(nodeId, display, multiView) {
    return multiView ? `rdp:${nodeId}:all` : `rdp:${nodeId}:${display}`;
  }

  // 在远端拿到数字键之前处理工作区切换（Ctrl+Alt+1 回对话，Ctrl+Alt+2..9 按已接入设备顺序切远控），同时释放已经发出的修饰键。
  window.addEventListener("keydown", e => {
    if (!state.desktopTabsReady || e.defaultPrevented || e.isComposing || e.repeat || !e.ctrlKey || !e.altKey ||
        e.shiftKey || e.metaKey || !/^Digit[1-9]$/.test(e.code) || LinkFocus.blocked() ||
        e.target.closest?.("input,textarea,select,[contenteditable=true]")) return;
    const digit = Number(e.code.slice(5));
    let node = "";
    if (digit >= 2) {
      const rdpNodes = getRdpCapableNodes();
      const target = rdpNodes[digit - 2];
      if (!target) return;
      node = target.id;
    }
    const tab = state.desktopTabs.find(t => node ? t.nodeId === node : t.kind === "chat");
    if (!node && !tab) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (state.open) releaseAllInputs();
    if (tab) activateWorkspaceTab(tab.id);
    else open(node,{standalone:state.standalone});
  },true);

  function initDesktopTabs(opts = {}) {
    if (!linkTabbar || !isDesktopViewport()) return;
    if (state.desktopTabsReady) {
      renderWorkspaceTabs();
      return;
    }
    state.desktopTabsReady = true;
    document.body.classList.add("has-desktop-tabs");
    linkTabbar.classList.remove("hidden");
    const standalone = Boolean(opts && opts.standalone);
    const mode = (opts && opts.mode) || "chat";
    if (mode !== "rdp") {
      state.desktopTabs = [{ id: "chat", kind: "chat", label: "💬 对话", closable: standalone }];
      state.activeTabId = "chat";
    } else {
      state.desktopTabs = [];
    }
    renderWorkspaceTabs();
  }

  function syncDesktopTabsOnOpen() {
    if (!isDesktopViewport()) return;
    if (!state.desktopTabsReady) {
      initDesktopTabs({ standalone: state.standalone, mode: state.standalone ? "rdp" : "chat" });
    }
    const id = makeRdpTabId(state.nodeId, state.display, state.pendingMultiView || state.multiView);
    const dev = shortNodeTitle(state.nodeId);
    const label = (state.pendingMultiView || state.multiView)
      ? `⊞ ${dev} · 双屏并排`
      : `🖥 ${dev} · ${state.display === 0 ? "主显示器" : `显示器 ${state.display + 1}`}`;
    if (!state.desktopTabs.some((t) => t.id === id)) {
      state.desktopTabs.push({
        id,
        kind: "rdp",
        nodeId: state.nodeId,
        display: state.display,
        multiView: Boolean(state.pendingMultiView || state.multiView),
        label,
        sub: "",
        closable: true,
      });
    }
    state.activeTabId = id;
    renderWorkspaceTabs();
  }

  function syncDesktopTabsOnInfo() {
    if (!state.desktopTabsReady || !isDesktopViewport()) return;
    const dev = shortNodeTitle(state.nodeId);
    const displays = state.displays || [];
    // 主工作台窗口：多显示器设备铺出每个独立显示器标签（不再生成竖杠「双屏并排」标签，支持逐个拖出或一键拉成独立双窗！）
    if (!state.standalone && displays.length > 0) {
      // 清理可能残留的旧并排标签
      state.desktopTabs = state.desktopTabs.filter((t) => !(t.kind === "rdp" && t.nodeId === state.nodeId && t.multiView));
      for (const d of displays) {
        const tid = makeRdpTabId(state.nodeId, d.id, false);
        const lbl = `🖥 ${dev} · ${d.primary ? "主显示器" : `显示器 ${d.id + 1}`}`;
        const sub = (d.width && d.height) ? `${d.width}×${d.height}` : "";
        const existing = state.desktopTabs.find((t) => t.id === tid);
        if (existing) {
          existing.label = lbl;
          existing.sub = sub;
        } else {
          state.desktopTabs.push({
            id: tid,
            kind: "rdp",
            nodeId: state.nodeId,
            display: d.id,
            multiView: false,
            label: lbl,
            sub,
            closable: true,
          });
        }
      }
    } else {
      // 独立远控窗口：更新当前标签名称与分辨率
      const cur = state.desktopTabs.find((t) => t.id === state.activeTabId);
      if (cur && cur.kind === "rdp") {
        const d = displays.find((x) => x.id === cur.display);
        cur.label = `🖥 ${dev} · ${d && d.primary ? "主显示器" : `显示器 ${cur.display + 1}`}`;
        cur.sub = (d && d.width && d.height) ? `${d.width}×${d.height}` : "";
      }
    }
    renderWorkspaceTabs();
  }

  function parseTabFromUrl(rawUrl) {
    try {
      const u = new URL(rawUrl, location.origin);
      const mode = u.searchParams.get("mode") || "";
      if (mode === "chat") {
        return { id: "chat", kind: "chat", label: "💬 对话", sub: "", closable: false };
      }
      if (mode === "rdp") {
        const nodeId = u.searchParams.get("node") || "";
        if (!nodeId) return null;
        const dispRaw = parseInt(u.searchParams.get("display") || "0", 10);
        const display = Number.isFinite(dispRaw) && dispRaw >= 0 ? dispRaw : 0;
        const multiView = u.searchParams.get("view") === "all";
        const dev = shortNodeTitle(nodeId);
        const label = multiView
          ? `⊞ ${dev} · 双屏并排`
          : `🖥 ${dev} · ${display === 0 ? "主显示器" : `显示器 ${display + 1}`}`;
        return {
          id: makeRdpTabId(nodeId, display, multiView),
          kind: "rdp",
          nodeId,
          display,
          multiView,
          label,
          sub: "",
          closable: true,
        };
      }
    } catch {}
    return null;
  }

  function buildCurrentDetachedTabInfo() {
    const cur = state.desktopTabs.find((t) => t.id === state.activeTabId) || state.desktopTabs[0];
    if (cur) {
      return {
        id: cur.id,
        kind: cur.kind,
        nodeId: cur.nodeId || "",
        display: cur.display || 0,
        multiView: Boolean(cur.multiView),
        label: cur.label,
        sub: cur.sub || "",
        closable: cur.kind !== "chat",
      };
    }
    return parseTabFromUrl(location.href);
  }

  function returnCurrentTabToMain() {
    if (!(state.standalone || isDetachedPage) || state.tabReturnedToMain) return;
    state.tabReturnedToMain = true;
    const tab = buildCurrentDetachedTabInfo();
    if (tab) {
      broadcastPeer({ type: "tab_return", tab });
    }
  }

  function sortDesktopTabs() {
    state.desktopTabs.sort((a, b) => {
      if (a.kind === "chat" && b.kind !== "chat") return -1;
      if (b.kind === "chat" && a.kind !== "chat") return 1;
      const na = a.nodeId || "";
      const nb = b.nodeId || "";
      if (na !== nb) return na.localeCompare(nb);
      const ra = a.multiView ? 9999 : (a.display || 0);
      const rb = b.multiView ? 9999 : (b.display || 0);
      return ra - rb;
    });
  }

  function reclaimDetachedTab(tabOrUrl) {
    if (state.standalone || isDetachedPage || !state.desktopTabsReady) return;
    const raw = (typeof tabOrUrl === "string") ? parseTabFromUrl(tabOrUrl) : tabOrUrl;
    if (!raw || !raw.id) return;
    if (state.desktopTabs.some((t) => t.id === raw.id)) return;
    const tab = {
      id: raw.id,
      kind: raw.kind || "rdp",
      nodeId: raw.nodeId || "",
      display: Number.isFinite(raw.display) ? raw.display : 0,
      multiView: Boolean(raw.multiView),
      label: raw.label || (raw.kind === "chat" ? "💬 对话" : `🖥 ${shortNodeTitle(raw.nodeId)}`),
      sub: raw.sub || "",
      closable: raw.kind !== "chat",
    };
    if (tab.kind === "rdp" && state.nodeId === tab.nodeId && state.displays.length && !tab.multiView) {
      const d = state.displays.find((x) => x.id === tab.display);
      if (d) {
        tab.label = `🖥 ${shortNodeTitle(tab.nodeId)} · ${d.primary ? "主显示器" : `显示器 ${d.id + 1}`}`;
        tab.sub = (d.width && d.height) ? `${d.width}×${d.height}` : tab.sub;
      }
    }
    state.desktopTabs.push(tab);
    sortDesktopTabs();
    renderWorkspaceTabs();
    toast(`已将「${tab.label}」收回主窗口标签栏`, "info");
  }

  function renderWorkspaceTabs() {
    if (!linkTabList || !state.desktopTabsReady) return;
    const isDetached = state.standalone || isDetachedPage;
    const tabsHtml = state.desktopTabs.map((t) => {
      const act = t.id === state.activeTabId ? "active" : "";
      const popHtml = (!isDetached && t.kind === "rdp")
        ? `<button type="button" class="link-wtab-pop" data-wtab-pop="${esc(t.id)}" title="拉出为独立窗口（支持多显示器间跨窗拖动远端窗口）">↗</button>`
        : "";
      const closeHtml = t.closable
        ? `<button type="button" class="link-wtab-close" data-wtab-close="${esc(t.id)}" title="关闭标签页">✕</button>`
        : "";
      const subHtml = t.sub ? `<span class="link-wtab-sub">${esc(t.sub)}</span>` : "";
      const tip = isDetached
        ? "独立窗口 · 关闭窗口自动收回主窗口标签栏"
        : "单击切换 · 点 ↗ 或向下拖出即拆为独立窗口";
      return `
        <div class="link-wtab ${act}" role="tab" data-wtab-id="${esc(t.id)}" title="${tip}">
          <span>${esc(t.label)}</span>
          ${subHtml}
          ${popHtml}
          ${closeHtml}
        </div>
      `;
    }).join("");
    const activeTab = state.desktopTabs.find((t) => t.id === state.activeTabId);
    const showingRdp = Boolean(activeTab && activeTab.kind === "rdp" && state.open);
    const splitBtnHtml = (showingRdp && state.displays && state.displays.length > 1)
      ? `<button type="button" class="link-wtab-split" data-wtab-pop-all="1" title="将其他显示器也拆成独立窗口，自由摆放并支持窗口间直接拖动远端窗口">⧉ 独立双窗</button>`
      : "";
    const dockBtnHtml = isDetached
      ? `<button type="button" class="link-wtab-dock" data-wtab-dock="1" title="关闭独立窗口并将此标签收回主窗口">↩ 收回主窗</button>`
      : "";
    linkTabList.innerHTML = tabsHtml + splitBtnHtml + dockBtnHtml;

    if (linkTabRdpTools) linkTabRdpTools.classList.toggle("hidden", !showingRdp);
    const current = linkTabList.querySelector(".link-wtab.active");
    current?.scrollIntoView({ inline: "nearest", block: "nearest" });
    if (barAnnotateBtn) barAnnotateBtn.classList.toggle("hidden", state.standalone);
    syncPresetButtons();
    syncAudioUI();
    syncPrivacyUI();
  }

  function activateWorkspaceTab(tabId) {
    const tab = state.desktopTabs.find((t) => t.id === tabId);
    if (!tab) return;
    state.activeTabId = tab.id;
    closePopovers();
    if (tab.kind === "chat") {
      // 切回 AI 对话：隐藏远控画布并暂停视频流（0 流量，随时秒切回），并立即同步最新对话消息
      if (state.open) returnToChat();
      const appView = $("app-view");
      if (appView) appView.classList.remove("hidden");
      renderWorkspaceTabs();
      return;
    }

    // 切到某个远控标签页
    if (state.open && state.nodeId === tab.nodeId && overlay.classList.contains("hidden") &&
        !state.multiView && !tab.multiView && state.display === tab.display) {
      resumeDesktop();
      return;
    }
    $("rdp-return-bar").classList.add("hidden");
    overlay.classList.remove("hidden");
    document.body.classList.add("rdp-active");
    const wsAlive = Boolean(state.ws && state.ws.readyState === WebSocket.OPEN);
    if (!state.open || state.nodeId !== tab.nodeId || !wsAlive) {
      open(tab.nodeId, { display: tab.display || 0, multiView: Boolean(tab.multiView), standalone: state.standalone });
      return;
    }
    // 同一台设备且长连接存活：秒切单屏/双屏并排并自动恢复视频流
    state.paused = false;
    state.autoPausedByHide = false;
    syncPauseUI();
    if (tab.multiView) {
      hideStatus();
      if (!state.multiView) enterMultiView();
      else setStreamsPaused(false);
    } else {
      const nextDisp = tab.display || 0;
      if (state.multiView) {
        exitMultiView(nextDisp);
      } else {
        if (state.display !== nextDisp) requestDisplay(nextDisp);
        else setStreamsPaused(false);
      }
    }
    renderWorkspaceTabs();
    stage.focus({ preventScroll: true });
  }

  function closeWorkspaceTab(tabId) {
    const idx = state.desktopTabs.findIndex((t) => t.id === tabId);
    if (idx < 0) return;
    const removed = state.desktopTabs[idx];
    state.desktopTabs.splice(idx, 1);

    if (state.desktopTabs.length === 0) {
      if (state.standalone || isDetachedPage) {
        returnCurrentTabToMain();
        if (state.open) close();
        else window.close();
      } else {
        // 主窗口绝不自我关闭：若标签清空则自动恢复「对话」标签
        state.desktopTabs = [{ id: "chat", kind: "chat", label: "💬 对话", sub: "", closable: false }];
        state.activeTabId = "chat";
        if (state.open) close();
        else activateWorkspaceTab("chat");
      }
      return;
    }

    const stillHasRdp = state.desktopTabs.some((t) => t.kind === "rdp");
    if (!stillHasRdp && state.open) {
      close();
      return;
    }

    if (state.activeTabId === removed.id) {
      const next = state.desktopTabs[Math.max(0, idx - 1)] || state.desktopTabs[0];
      activateWorkspaceTab(next.id);
    } else {
      renderWorkspaceTabs();
    }
  }

  function tearOutWorkspaceTab(tab, dropPos) {
    if (!tab) return;
    let ok = false;
    if (tab.kind === "chat") {
      ok = openDetachedChatWindow(dropPos);
    } else {
      ok = openDetachedWindow(tab.nodeId, tab.display || 0, Boolean(tab.multiView), dropPos);
    }
    if (!ok) return;
    // 若当前窗口还保留有其它标签，则将撕出的标签从本窗口移除（关闭独立窗口时会自动收回！）
    if (state.desktopTabs.length > 1) {
      closeWorkspaceTab(tab.id);
    }
  }

  // 绑定顶部浏览器式标签栏的点击、拖拽撕窗与「＋」菜单（严禁在 pointerdown 抢占 PointerCapture，否则吞掉单击事件！）
  if (linkTabList) {
    let wtabDrag = null;
    linkTabList.addEventListener("click", (e) => {
      const dockEl = e.target.closest("[data-wtab-dock]");
      if (dockEl) {
        e.stopPropagation();
        returnCurrentTabToMain();
        if (state.open) close();
        else window.close();
        return;
      }
      if (e.target.closest("[data-wtab-pop-all]")) {
        e.stopPropagation();
        openAllDisplaysAsSeparateWindows();
        return;
      }
      const popEl = e.target.closest("[data-wtab-pop]");
      if (popEl) {
        e.stopPropagation();
        const tab = state.desktopTabs.find((t) => t.id === popEl.dataset.wtabPop);
        if (tab) tearOutWorkspaceTab(tab, null);
        return;
      }
      const closeEl = e.target.closest("[data-wtab-close]");
      if (closeEl) {
        e.stopPropagation();
        closeWorkspaceTab(closeEl.dataset.wtabClose);
        return;
      }
      const tabEl = e.target.closest("[data-wtab-id]");
      if (tabEl && !tabEl._justHandled) {
        activateWorkspaceTab(tabEl.dataset.wtabId);
      }
    });

    linkTabList.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || e.target.closest("[data-wtab-close], [data-wtab-dock], [data-wtab-pop], [data-wtab-pop-all]")) return;
      const tabEl = e.target.closest("[data-wtab-id]");
      if (!tabEl) return;
      const tab = state.desktopTabs.find((t) => t.id === tabEl.dataset.wtabId);
      if (!tab) return;
      wtabDrag = { tab, tabEl, sx: e.clientX, sy: e.clientY, torn: false, pointerId: e.pointerId };
    });

    window.addEventListener("pointermove", (e) => {
      if (!wtabDrag || e.pointerId !== wtabDrag.pointerId) return;
      const dy = e.clientY - wtabDrag.sy;
      const dist = Math.hypot(e.clientX - wtabDrag.sx, dy);
      if (!wtabDrag.torn && !(state.standalone || isDetachedPage) && (dy > 34 || dist > 52)) {
        wtabDrag.torn = true;
        if (tearGhost) {
          tearGhost.textContent = `↗ 松手拆出独立窗口：${wtabDrag.tab.label}`;
          tearGhost.classList.remove("hidden");
        }
      }
      if (wtabDrag.torn && tearGhost) {
        tearGhost.style.left = `${e.clientX}px`;
        tearGhost.style.top = `${e.clientY + 26}px`;
      }
    });

    const finishWtabDrag = (e) => {
      if (!wtabDrag || (e.pointerId !== undefined && e.pointerId !== wtabDrag.pointerId)) return;
      const d = wtabDrag;
      wtabDrag = null;
      if (tearGhost) tearGhost.classList.add("hidden");
      if (d.torn) {
        d.tabEl._justHandled = true;
        setTimeout(() => { d.tabEl._justHandled = false; }, 160);
        const dropPos = {
          x: (window.screenX || 0) + e.clientX - 420,
          y: (window.screenY || 0) + e.clientY - 24,
        };
        tearOutWorkspaceTab(d.tab, dropPos);
      } else if (e.type === "pointerup") {
        const dist = Math.hypot(e.clientX - d.sx, e.clientY - d.sy);
        if (dist <= 16) {
          d.tabEl._justHandled = true;
          setTimeout(() => { d.tabEl._justHandled = false; }, 160);
          activateWorkspaceTab(d.tab.id);
        }
      }
    };
    window.addEventListener("pointerup", finishWtabDrag);
    window.addEventListener("pointercancel", finishWtabDrag);
  }

  window.__linkReturnDetachedTab = reclaimDetachedTab;

  if (linkTabAddBtn && linkTabAddMenu) {
    linkTabAddBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      const willOpen = linkTabAddMenu.classList.contains("hidden");
      closePopovers();
      if (!willOpen) {
        linkTabAddMenu.classList.add("hidden");
        return;
      }
      const nodes = getRdpCapableNodes();
      let html = nodes.map((n) => {
        const st = n.rdpOnline ? "就绪" : (n.online ? "待连" : "离线");
        return `<button type="button" class="link-tab-add-item" data-add-rdp-node="${esc(n.id)}"><span>🖥 远控 ${esc(n.name || n.id)}</span><span style="opacity:0.65;font-size:11px;">${st}</span></button>`;
      }).join("");
      html += `<button type="button" class="link-tab-add-item" data-add-new-chat="1"><span>💬 新开独立对话窗口</span><span style="opacity:0.65;font-size:11px;">↗</span></button>`;
      linkTabAddMenu.innerHTML = html;
      linkTabAddMenu.classList.remove("hidden");
    });

    linkTabAddMenu.addEventListener("click", (e) => {
      const nodeBtn = e.target.closest("[data-add-rdp-node]");
      if (nodeBtn) {
        linkTabAddMenu.classList.add("hidden");
        open(nodeBtn.dataset.addRdpNode, { display: 0, standalone: state.standalone });
        return;
      }
      if (e.target.closest("[data-add-new-chat]")) {
        linkTabAddMenu.classList.add("hidden");
        openDetachedChatWindow();
      }
    });

    document.addEventListener("click", (e) => {
      if (!e.target.closest("#link-tab-add-wrap")) linkTabAddMenu.classList.add("hidden");
    });
  }

  // 顶部精简桌面端远控工具按钮绑定
  document.querySelectorAll("[data-rdp-bar-preset]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const p = btn.dataset.rdpBarPreset;
      const mirror = overlay.querySelector(`[data-rdp-preset="${p}"]`);
      if (mirror) mirror.click();
    });
  });
  if (barAudioBtn) barAudioBtn.addEventListener("click", () => audioBtn.click());
  if (barPrivacyBtn) barPrivacyBtn.addEventListener("click", () => privacyBtn.click());
  if (barFilesBtn) barFilesBtn.addEventListener("click", (e) => { e.stopPropagation(); filesBtn.click(); });
  if (barClipBtn) barClipBtn.addEventListener("click", (e) => { e.stopPropagation(); clipBtn.click(); });
  if (barAnnotateBtn) barAnnotateBtn.addEventListener("click", () => annotateBtn.click());
  if (barMoreBtn) barMoreBtn.addEventListener("click", (e) => { e.stopPropagation(); deviceBtn.click(); });
  if (barFullscreenBtn) barFullscreenBtn.addEventListener("click", () => fullscreenBtn && fullscreenBtn.click());

  window.addEventListener("resize", () => {
    if (state.open && !state.pipMode) {
      applyViewportTransform();
      if (hasSiblingPeerWindow()) broadcastPeer({ type: "alive" });
    }
    if (state.desktopTabsReady) {
      const show = isDesktopViewport();
      document.body.classList.toggle("has-desktop-tabs", show);
      if (linkTabbar) linkTabbar.classList.toggle("hidden", !show);
    }
  });

  // 系统返回键逐层收起；键盘 Esc 在没有浮层时仍发给受控电脑。
  function handleBack(keyboard) {
    if (!inForeground() || (state.pipMode && keyboard && annotateLayer.classList.contains("hidden"))) return false;
    if (!annotateLayer.classList.contains("hidden")) annotateCancelBtn.click();
    else if ([clipPopover, filesPopover, devicePopover].some((p) => !p.classList.contains("hidden")) ||
      moreMobile.getAttribute("aria-expanded") === "true") closePopovers();
    else if (!textBar.classList.contains("hidden")) textCloseBtn.click();
    else if (!vkbdPanel.classList.contains("hidden")) vkbdClose.click();
    else if (keyboard) return false;
    else if (state.hudCollapsed) { state.hudCollapsed = false; syncHudCollapseUI(); }
    else if (state.zoom > 1.01) resetZoomBtn.click();
    else close();
    return true;
  }

  window.MeshPilotRDP = { open, close, openFromChat, initDesktopTabs, handleBack, isOpen: () => state.open,
    suspendInput: () => { if (state.open) releaseAllInputs(); },
    restoreInput: () => { if (canControl()) stage.focus({ preventScroll: true }); },
    showChat: () => { if (state.open && !overlay.classList.contains("hidden")) $("rdp-chat-btn").click(); },
    handlesKeyboard: () => inForeground() && !state.pipMode };
})();
