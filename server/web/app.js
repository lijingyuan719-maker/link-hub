(() => {
  "use strict";

  // 本机只由客户端提供的节点证明确定。浏览器和仅控制端不按操作系统猜测。
  let LOCAL_CLIENT_NODE_ID = null;
  const nativeClient = window.__LINK_NATIVE_APP__;

  const state = {
    authenticated: false,
    nodes: [],
    favorites: [],
    models: [],
    modelsLoading: false,
    modelsError: "",
    sessions: [],
    sessionView: "projects",
    searchFocus: "",
    quota: null,
    quotaLoading: false,
    currentSessionId: null,
    detachedSession: null, // 查看后台隐藏子会话时的元数据兜底（不写入左侧列表）
    messages: [],
    hasMoreHistory: false,
    totalMessages: 0,
    loadingMoreHistory: false,
    sessionCache: new Map(), // 会话消息内存缓存（最多 15 条），切换回秒开
    toolDetailsCache: new Map(), // 按需拉取的工具详情缓存
    historyLimits: new Map(),
    readingPositions: new Map(),
    draftNodeId: LOCAL_CLIENT_NODE_ID || "mac",
    draftProjectDir: "",
    draftModel: { providerID: "", id: "" },
    drafts: new Map(), // 按会话保存未发送的输入框草稿
    unreadDoneSessions: new Set(),
    busyWatch: new Map(), // 「运行」视图追踪表：运行中及刚结束的会话均保留在此，避免结束后突然消失
    activeAutomationBySession: new Map(), // 按会话记录当前启用中的云端自动化任务（用于侧边栏实时时钟标记）
    assistantPrimarySessionIds: new Set(), // 置顶于「我的助理」区域的常驻主会话 ID（避免与下方项目树重复）
    assistantPolicyBySession: new Map(), // 按会话缓存助理并发策略（concurrencyMode / maxConcurrency）
    streaming: false,
    activeTasks: [], // 当前会话正在执行中的主线与并行子任务
    queuedItems: [], // 当前会话排队等待的待发指令
    busySendOverride: "", // 忙时发送临时覆盖：""(跟随默认) | "parallel" | "queue"
    sendingSessions: new Set(),
    get sending() { return this.sendingSessions.has(this.currentSessionId); },
    streamStartedAt: 0,
    livePhase: "",
    liveTimerHandle: null,
    attachments: [],
    ws: null,
    wsStatus: "connecting",
    wsFailCount: 0,
    wsReconnectTimer: null,
    wsPingTimer: null,
    eventSource: null,
    sseNeedsResync: false,
    frontendVersion: "",
    updateAvailable: false,
    renderRaf: 0,
    renderScrollMode: "none",
    streamingPatchId: null,
    autoScrollLocked: true,
    workToggleOverrides: new Map(),
    expandedSteps: new Set(),
    previewUrls: {},
    dirBrowser: { nodeId: "mac", path: "", parent: "" },
    projLimits: {},
    sessionLimits: {},
    showArchived: false,
    archivedLimit: 20,
    sidebarCollapsed: localStorage.getItem("agenthub_sidebar_collapsed") === "1",
    sidebarWidth: (() => {
      const n = parseInt(localStorage.getItem("agenthub_sidebar_width") || "272", 10);
      return Number.isFinite(n) ? Math.max(210, Math.min(440, n)) : 272;
    })(),
    projOrder: (() => {
      try {
        const raw = JSON.parse(localStorage.getItem("agenthub_proj_order_v1") || "{}");
        return (raw && typeof raw === "object") ? raw : {};
      } catch {
        return {};
      }
    })(),
    organizeSelected: new Set(),
    collapsedNodes: (() => {
      try {
        return new Set(JSON.parse(localStorage.getItem("agenthub_collapsed_nodes_v2") || "[]"));
      } catch {
        return new Set();
      }
    })(),
    expandedProjs: (() => {
      try {
        const raw = JSON.parse(localStorage.getItem("agenthub_expanded_projs_v2") || "null");
        if (raw && Array.isArray(raw.keys)) {
          return { init: Boolean(raw.init), keys: new Set(raw.keys) };
        }
      } catch {}
      return { init: false, keys: new Set() };
    })(),
  };

  function saveTreePrefs() {
    try {
      localStorage.setItem("agenthub_collapsed_nodes_v2", JSON.stringify([...state.collapsedNodes]));
      localStorage.setItem("agenthub_expanded_projs_v2", JSON.stringify({
        init: state.expandedProjs.init,
        keys: [...state.expandedProjs.keys],
      }));
      localStorage.setItem("agenthub_proj_order_v1", JSON.stringify(state.projOrder || {}));
    } catch {}
  }

  const $ = (id) => document.getElementById(id);

  // 平台自适应搜索快捷键提示
  (() => {
    const kbd = $("search-kbd");
    if (kbd) {
      const isMac = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent || "");
      kbd.textContent = isMac ? "⌘K" : "Ctrl K";
    }
  })();

  // 通知 macOS / Windows / Android 原生外壳同步标题栏与状态栏深浅主题
  function notifyNativeTheme(theme) {
    const isDark = theme === "dark";
    try {
      if (window.webkit?.messageHandlers?.agentHubTheme) {
        window.webkit.messageHandlers.agentHubTheme.postMessage(theme);
      }
    } catch {}
    try {
      if (window.chrome?.webview?.postMessage) {
        window.chrome.webview.postMessage(`theme:${theme}`);
      }
    } catch {}
    try {
      if (window.AgentHubAndroid?.setTheme) {
        window.AgentHubAndroid.setTheme(isDark);
      }
    } catch {}
  }

  // 初始化主题与桌面侧边栏折叠状态
  const savedTheme = localStorage.getItem("agenthub_theme") || "light";
  document.documentElement.dataset.theme = savedTheme;
  notifyNativeTheme(savedTheme);
  if (state.sidebarCollapsed && $("app-view")) {
    $("app-view").classList.add("sidebar-collapsed");
  }
  document.documentElement.style.setProperty("--sidebar-w", `${state.sidebarWidth}px`);

  // 代码块/表格/消息复制内存池（按内容生成稳定键，既避免重复渲染变更 DOM 属性，又防止清空旧按钮）
  const copyTextStore = new Map();
  function hashTextStable(str) {
    let h1 = 0x811c9dc5;
    let h2 = 0x01000193;
    for (let i = 0; i < str.length; i++) {
      const c = str.charCodeAt(i);
      h1 ^= c;
      h1 = Math.imul(h1, 0x01000193);
      h2 = Math.imul(h2 ^ c, 0x85ebca6b);
    }
    return `${str.length}_${(h1 >>> 0).toString(36)}_${(h2 >>> 0).toString(36)}`;
  }
  function registerCopyText(text) {
    const val = String(text || "");
    const baseKey = `cp_${hashTextStable(val)}`;
    let key = baseKey;
    let salt = 1;
    while (copyTextStore.has(key) && copyTextStore.get(key) !== val) {
      key = `${baseKey}_${salt++}`;
    }
    if (copyTextStore.has(key)) {
      // 刷新插入顺序，近似 LRU 淘汰
      copyTextStore.delete(key);
    } else if (copyTextStore.size >= 800) {
      const oldest = copyTextStore.keys().next().value;
      if (oldest !== undefined) copyTextStore.delete(oldest);
    }
    copyTextStore.set(key, val);
    return key;
  }

  async function copyToClipboard(text) {
    const val = String(text || "");
    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(val);
        return true;
      } catch {}
    }
    const ta = document.createElement("textarea");
    ta.value = val;
    ta.style.position = "fixed";
    ta.style.left = "-9999px";
    ta.style.top = "0";
    document.body.appendChild(ta);
    ta.focus();
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand("copy");
    } catch {}
    document.body.removeChild(ta);
    return ok;
  }

  // 轻量 Toast 提示（支持点击回调，如点击直达后台已完成会话）
  function showToast(msg, type = "info", durationMs = 2400, onClick = null) {
    const box = $("toast-container");
    if (!box) return;
    const el = document.createElement("div");
    el.className = `toast ${type}${onClick ? " clickable" : ""}`;
    el.textContent = msg;
    if (onClick) {
      el.addEventListener("click", () => {
        el.remove();
        onClick();
      });
    }
    box.appendChild(el);
    setTimeout(() => {
      el.style.opacity = "0";
      el.style.transition = "opacity 0.2s";
      setTimeout(() => el.remove(), 220);
    }, durationMs);
  }

  // 应用内确认/输入弹窗（替代原生 prompt / confirm）
  let activeDialogResolve = null;
  function openDialog(opts = {}) {
    return new Promise((resolve) => {
      if (activeDialogResolve) {
        activeDialogResolve(null);
        activeDialogResolve = null;
      }
      activeDialogResolve = resolve;
      $("dialog-title").textContent = opts.title || "提示";
      const msgEl = $("dialog-message");
      if (opts.message) {
        msgEl.textContent = opts.message;
        msgEl.classList.remove("hidden");
      } else {
        msgEl.classList.add("hidden");
      }
      const inp = $("dialog-input");
      const hasInput = opts.inputValue !== undefined;
      if (hasInput) {
        inp.value = opts.inputValue || "";
        inp.placeholder = opts.placeholder || "";
        inp.classList.remove("hidden");
      } else {
        inp.classList.add("hidden");
      }
      const confirmBtn = $("dialog-confirm-btn");
      confirmBtn.textContent = opts.confirmText || "确定";
      confirmBtn.classList.toggle("danger", Boolean(opts.danger));
      $("dialog-modal").classList.remove("hidden");
      if (hasInput) {
        setTimeout(() => {
          inp.focus();
          inp.select();
        }, 20);
      } else {
        (opts.danger ? $("dialog-cancel-btn") : confirmBtn).focus();
      }
    });
  }

  function closeDialog(confirmed) {
    const modal = $("dialog-modal");
    if (!modal || modal.classList.contains("hidden")) return;
    modal.classList.add("hidden");
    const resolve = activeDialogResolve;
    activeDialogResolve = null;
    if (!resolve) return;
    if (!confirmed) {
      resolve(null);
      return;
    }
    const inp = $("dialog-input");
    if (!inp.classList.contains("hidden")) {
      resolve(inp.value);
    } else {
      resolve(true);
    }
  }

  function openLightbox(src) {
    if (!src) return;
    $("lightbox-img").src = src;
    $("img-lightbox").classList.remove("hidden");
  }
  function closeLightbox() {
    const lb = $("img-lightbox");
    if (!lb || lb.classList.contains("hidden")) return;
    lb.classList.add("hidden");
    $("lightbox-img").src = "";
  }

  // 表格全屏一览灯箱（铺满整屏、支持横屏 90° 旋转、原大滑动与纯净截图）
  const tableLightboxState = {
    rotated: false,
    actualSize: false,
    clean: false,
    copyKey: "",
    hintTimer: 0,
  };

  function layoutTableLightbox() {
    const lb = $("table-lightbox");
    const stage = $("table-lb-stage");
    const frame = $("table-lb-frame");
    const sheet = $("table-lb-sheet");
    if (!lb || lb.classList.contains("hidden") || !stage || !frame || !sheet) return;

    lb.classList.toggle("is-clean", tableLightboxState.clean);
    stage.classList.toggle("is-actual", tableLightboxState.actualSize);

    const rotBtn = $("table-lb-rotate");
    const zoomBtn = $("table-lb-zoom");
    const cleanBtn = $("table-lb-clean");
    if (rotBtn) {
      rotBtn.classList.toggle("active", tableLightboxState.rotated);
      rotBtn.textContent = tableLightboxState.rotated ? "竖屏" : "横屏";
    }
    if (zoomBtn) {
      zoomBtn.classList.toggle("active", tableLightboxState.actualSize);
      zoomBtn.textContent = tableLightboxState.actualSize ? "全览" : "原大";
    }
    if (cleanBtn) {
      cleanBtn.classList.toggle("active", tableLightboxState.clean);
    }

    // 先以静态文档流读取表格在合理列宽上限下的自然宽高，避免绝对定位收缩干扰
    sheet.style.position = "static";
    sheet.style.transform = "none";
    sheet.style.width = "";
    sheet.style.height = "";
    frame.style.width = "";
    frame.style.height = "";

    const natW = Math.max(Math.ceil(sheet.scrollWidth), Math.ceil(sheet.offsetWidth), 1);
    const natH = Math.max(Math.ceil(sheet.scrollHeight), Math.ceil(sheet.offsetHeight), 1);
    sheet.style.position = "";

    const isMobile = window.innerWidth <= 760;
    const pad = isMobile ? 16 : 32;
    const maxScale = isMobile ? 1.35 : 1.15;
    const availW = Math.max(stage.clientWidth - pad, 120);
    const availH = Math.max(stage.clientHeight - pad, 120);

    if (tableLightboxState.actualSize) {
      frame.style.width = `${natW}px`;
      frame.style.height = `${natH}px`;
      sheet.style.width = `${natW}px`;
      sheet.style.height = `${natH}px`;
      sheet.style.transform = "translate(-50%, -50%)";
      return;
    }

    if (tableLightboxState.rotated) {
      const scale = Math.min(maxScale, availW / natH, availH / natW);
      frame.style.width = `${Math.ceil(natH * scale)}px`;
      frame.style.height = `${Math.ceil(natW * scale)}px`;
      sheet.style.width = `${natW}px`;
      sheet.style.height = `${natH}px`;
      sheet.style.transform = `translate(-50%, -50%) rotate(90deg) scale(${scale})`;
    } else {
      const scale = Math.min(maxScale, availW / natW, availH / natH);
      frame.style.width = `${Math.ceil(natW * scale)}px`;
      frame.style.height = `${Math.ceil(natH * scale)}px`;
      sheet.style.width = `${natW}px`;
      sheet.style.height = `${natH}px`;
      sheet.style.transform = `translate(-50%, -50%) scale(${scale})`;
    }
  }

  function openTableLightbox(tableEl, copyKey = "") {
    const lb = $("table-lightbox");
    const sheet = $("table-lb-sheet");
    const hint = $("table-lb-clean-hint");
    if (!lb || !sheet || !tableEl) return;

    clearTimeout(tableLightboxState.hintTimer);
    tableLightboxState.rotated = false;
    tableLightboxState.actualSize = false;
    tableLightboxState.clean = false;
    tableLightboxState.copyKey = copyKey || "";
    if (hint) hint.classList.add("hidden");

    const firstRow = tableEl.querySelector("tr");
    const colCount = Math.max(firstRow ? firstRow.children.length : 3, 2);
    sheet.style.maxWidth = `${Math.max(420, Math.min(1440, colCount * 190))}px`;
    sheet.innerHTML = "";
    const clone = tableEl.cloneNode(true);
    clone.classList.add("md-table-preview");
    sheet.appendChild(clone);

    const copyBtn = $("table-lb-copy");
    if (copyBtn) {
      copyBtn.classList.toggle("hidden", !tableLightboxState.copyKey);
      copyBtn.textContent = "复制";
    }

    lb.classList.remove("hidden");
    requestAnimationFrame(() => {
      layoutTableLightbox();
      const stage = $("table-lb-stage");
      if (stage) {
        stage.scrollTop = 0;
        stage.scrollLeft = 0;
      }
    });
  }

  function closeTableLightbox() {
    const lb = $("table-lightbox");
    if (!lb || lb.classList.contains("hidden")) return;
    clearTimeout(tableLightboxState.hintTimer);
    tableLightboxState.clean = false;
    lb.classList.remove("is-clean");
    lb.classList.add("hidden");
    const sheet = $("table-lb-sheet");
    if (sheet) sheet.innerHTML = "";
    const hint = $("table-lb-clean-hint");
    if (hint) hint.classList.add("hidden");
  }

  const docLightboxState = {
    mediaId: "",
    previewUrl: "",
    dlUrl: "",
    fileName: "",
    rawText: "",
    isMarkdown: false,
    rawMode: false,
    reqSeq: 0,
  };

  function isMacDesktopShell() {
    return Boolean(window.webkit?.messageHandlers?.agentHubTheme);
  }

  function extractMediaInfo(rawHref, fallbackName = "") {
    const raw = String(rawHref || "").trim();
    const m = raw.match(/^(\/hub\/api\/media\/(med_[0-9]+_[0-9a-f]{12})(?:\/([^?#\s]+))?)/i);
    if (!m) {
      return { id: "", cleanUrl: raw, dlUrl: raw, previewUrl: raw, fileName: fallbackName || "file" };
    }
    const cleanUrl = m[1];
    const id = m[2];
    let fileName = fallbackName || "";
    if (m[3]) {
      try { fileName = decodeURIComponent(m[3]); } catch { fileName = m[3]; }
    }
    if (!fileName) fileName = id;
    return {
      id,
      cleanUrl,
      dlUrl: `${cleanUrl}?download=1`,
      previewUrl: `${cleanUrl}?preview=1`,
      fileName,
    };
  }

  function isMarkdownFileName(nameOrHref) {
    const clean = String(nameOrHref || "").split("?")[0].toLowerCase();
    return /\.(md|markdown|mdx)$/.test(clean);
  }

  function isPreviewableTextMedia(nameOrHref) {
    const clean = String(nameOrHref || "").split("?")[0].toLowerCase();
    return /\.(md|markdown|mdx|txt|log|json|csv|tsv|ya?ml|xml|toml|ini|conf|env|sh|bash|zsh|py|go|rs|java|c|cc|cpp|h|hpp|sql|css|js|mjs|cjs|ts|tsx|jsx|html?)$/.test(clean);
  }

  async function downloadMediaFile(rawHref, fallbackName = "") {
    const info = extractMediaInfo(rawHref, fallbackName);
    if (isMacDesktopShell() && info.id) {
      showToast(`正在保存到本机下载目录：${info.fileName}…`, "info");
      try {
        const res = await api(`/hub/api/media/${encodeURIComponent(info.id)}/save`, {
          method: "POST",
          body: JSON.stringify({ nodeId: "mac" }),
          timeoutMs: 60000,
        });
        const savedPath = res?.path || info.fileName;
        showToast(`已保存到本机：${savedPath}`, "success");
      } catch (err) {
        showToast(`保存到本机失败：${err.message}`, "error");
      }
      return;
    }
    // 浏览器、Windows WebView2 与移动端：通过隐藏 iframe 触发附件下载，彻底杜绝顶层页面跳走
    const frame = document.createElement("iframe");
    frame.style.display = "none";
    frame.setAttribute("aria-hidden", "true");
    frame.src = info.dlUrl;
    document.body.appendChild(frame);
    setTimeout(() => {
      try { frame.remove(); } catch {}
    }, 60000);
  }

  function renderDocLightboxBody() {
    const body = $("doc-lb-body");
    const modeBtn = $("doc-lb-mode");
    if (!body) return;
    if (docLightboxState.isMarkdown && !docLightboxState.rawMode) {
      body.className = "doc-lb-paper md-body";
      body.innerHTML = renderMarkdown(docLightboxState.rawText);
      if (modeBtn) {
        modeBtn.classList.remove("hidden");
        modeBtn.textContent = "源码";
        modeBtn.classList.remove("active");
      }
    } else {
      body.className = "doc-lb-paper";
      body.innerHTML = `<pre class="doc-lb-raw"><code>${esc(docLightboxState.rawText)}</code></pre>`;
      if (modeBtn) {
        if (docLightboxState.isMarkdown) {
          modeBtn.classList.remove("hidden");
          modeBtn.textContent = "排版";
          modeBtn.classList.add("active");
        } else {
          modeBtn.classList.add("hidden");
        }
      }
    }
  }

  async function openDocLightbox(rawHref, dlHref = "", fallbackName = "") {
    const lb = $("doc-lightbox");
    const body = $("doc-lb-body");
    const titleEl = $("doc-lb-title");
    const dlBtn = $("doc-lb-download");
    const modeBtn = $("doc-lb-mode");
    if (!lb || !body) return;

    const info = extractMediaInfo(rawHref || dlHref, fallbackName);
    const seq = ++docLightboxState.reqSeq;
    docLightboxState.mediaId = info.id;
    docLightboxState.previewUrl = info.previewUrl;
    docLightboxState.dlUrl = dlHref || info.dlUrl;
    docLightboxState.fileName = info.fileName;
    docLightboxState.rawText = "";
    docLightboxState.isMarkdown = isMarkdownFileName(info.fileName);
    docLightboxState.rawMode = false;

    if (titleEl) {
      titleEl.textContent = info.fileName;
      titleEl.title = info.fileName;
    }
    if (dlBtn) {
      dlBtn.textContent = isMacDesktopShell() ? "保存到电脑" : "下载文件";
    }
    if (modeBtn) modeBtn.classList.add("hidden");
    body.className = "doc-lb-paper";
    body.innerHTML = `<div class="doc-lb-loading">正在加载文档内容…</div>`;
    lb.classList.remove("hidden");
    const stage = $("doc-lb-stage");
    if (stage) stage.scrollTop = 0;

    try {
      const resp = await fetch(info.previewUrl, { credentials: "same-origin" });
      if (seq !== docLightboxState.reqSeq) return;
      if (!resp.ok) {
        let errText = `文档加载失败 (HTTP ${resp.status})`;
        try {
          const j = await resp.json();
          if (j?.error) errText = j.error;
        } catch {}
        body.innerHTML = `<div class="doc-lb-error">${esc(errText)}</div>`;
        return;
      }
      const buf = await resp.arrayBuffer();
      if (seq !== docLightboxState.reqSeq) return;
      docLightboxState.rawText = new TextDecoder("utf-8").decode(buf);
      renderDocLightboxBody();
    } catch (err) {
      if (seq !== docLightboxState.reqSeq) return;
      body.innerHTML = `<div class="doc-lb-error">加载文档失败：${esc(err?.message || "网络异常")}</div>`;
    }
  }

  function closeDocLightbox() {
    const lb = $("doc-lightbox");
    if (!lb || lb.classList.contains("hidden")) return;
    docLightboxState.reqSeq += 1;
    docLightboxState.rawText = "";
    lb.classList.add("hidden");
    const body = $("doc-lb-body");
    if (body) body.innerHTML = "";
  }

  async function api(url, opts = {}) {
    const timeoutMs = opts.timeoutMs || 12000;
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), timeoutMs);
    const fetchOpts = { ...opts };
    delete fetchOpts.timeoutMs;
    const isFormData = typeof FormData !== "undefined" && fetchOpts.body instanceof FormData;
    const reqHeaders = isFormData
      ? { ...(fetchOpts.headers || {}) }
      : { "Content-Type": "application/json", ...(fetchOpts.headers || {}) };
    let res;
    try {
      res = await fetch(url, {
        credentials: "same-origin",
        ...fetchOpts,
        headers: reqHeaders,
        signal: ctrl.signal,
      });
    } catch (err) {
      if (err && err.name === "AbortError") {
        throw new Error("请求超时，请稍后重试");
      }
      throw err;
    } finally {
      clearTimeout(timer);
    }
    if (res.status === 401) {
      showLogin();
      throw new Error("登录状态已失效");
    }
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `请求失败 (${res.status})`);
    }
    return data;
  }

  function showLogin() {
    state.authenticated = false;
    closeRealtime();
    $("app-view").classList.add("hidden");
    $("login-view").classList.remove("hidden");
    $("link-tabbar")?.classList.add("hidden");
    document.body.classList.remove("has-desktop-tabs");
    $("login-password").focus();
  }

  function showApp() {
    state.authenticated = true;
    $("login-view").classList.add("hidden");
    $("app-view").classList.remove("hidden");
    $("app-view").classList.toggle("sidebar-collapsed", state.sidebarCollapsed);
    window.dispatchEvent(new CustomEvent("meshpilot:automations-changed", { detail: { action: "init" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:todos-changed", { detail: { action: "init" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:assistants-changed", { detail: { action: "init" } }));
    if (window.MeshPilotRDP?.initDesktopTabs) {
      window.MeshPilotRDP.initDesktopTabs({ standalone: isDetachedWindow, mode: isStandaloneRdp ? "rdp" : "chat" });
    }
  }

  function updateWsStatus(status) {
    state.wsStatus = status;
    const wrap = $("ws-status-dot");
    const txt = $("ws-status-text");
    if (!wrap || !txt) return;
    const dot = wrap.querySelector(".dot");
    if (status === "connected") {
      if (dot) dot.className = "dot online";
      txt.textContent = "实时";
      wrap.title = "WebSocket 实时长连接已就绪";
    } else if (status === "sse") {
      if (dot) dot.className = "dot online";
      txt.textContent = "SSE";
      wrap.title = "当前使用 SSE 实时通道";
    } else if (status === "reconnecting") {
      if (dot) dot.className = "dot warn";
      txt.textContent = "重连中";
      wrap.title = "实时通道正在自动重连";
    } else {
      if (dot) dot.className = "dot";
      txt.textContent = "连接中";
      wrap.title = "正在建立实时连接";
    }
  }

  function formatDurationSec(ms) {
    const s = Math.max(0, ms) / 1000;
    if (s >= 60) {
      const m = Math.floor(s / 60);
      const rem = Math.floor(s % 60);
      return `${m}m ${String(rem).padStart(2, "0")}s`;
    }
    return `${s.toFixed(1)}s`;
  }

  function syncTopbarStreamingUI() {
    const active = Boolean(state.streaming || state.sending);
    const topbar = document.querySelector(".topbar");
    if (topbar) topbar.classList.toggle("streaming", active);
    const pill = $("topbar-live-pill");
    if (pill) pill.classList.toggle("hidden", !active);
  }

  function formatStepElapsed(ms) {
    const sec = Math.max(0, Math.floor((ms || 0) / 1000));
    if (sec < 60) return `${sec}s`;
    const m = Math.floor(sec / 60);
    const rem = sec % 60;
    return `${m}m${String(rem).padStart(2, "0")}s`;
  }

  function formatActivityAgo(msAgo) {
    const sec = Math.max(0, Math.floor((msAgo || 0) / 1000));
    if (sec < 3) return "刚刚";
    if (sec < 60) return `${sec} 秒前`;
    const m = Math.floor(sec / 60);
    const rem = sec % 60;
    if (m < 60) return rem > 0 ? `${m} 分 ${rem} 秒前` : `${m} 分钟前`;
    const h = Math.floor(m / 60);
    return `${h} 小时前`;
  }

  function getMainLiveState() {
    const tasks = Array.isArray(state.activeTasks) ? state.activeTasks : [];
    const main = tasks.find((t) => t && !t.parallel && t.liveState);
    return main ? main.liveState : null;
  }

  function formatLiveStateDisplay(ls, fallbackPhase) {
    const now = Date.now();
    if (ls && ls.kind === "subagent") {
      const ago = ls.lastActivityAt ? formatActivityAgo(Math.max(0, now - ls.lastActivityAt)) : "";
      if ((ls.subagentCount || 1) > 1) {
        const suffix = ago ? `（最新 ${ago}活跃）` : "";
        return {
          title: "后台任务",
          sub: `· ${ls.subagentCount} 个子代理运行中${suffix}`,
          pill: "后台任务",
        };
      }
      const role = ls.subagentRole || "子代理";
      let meta = "";
      if (ls.subagentSteps > 0 && ago) meta = `（第 ${ls.subagentSteps} 步 · ${ago}活跃）`;
      else if (ls.subagentSteps > 0) meta = `（第 ${ls.subagentSteps} 步）`;
      else if (ago) meta = `（${ago}活跃）`;
      return {
        title: "后台任务",
        sub: `· ${role} 运行中${meta}`,
        pill: "后台任务",
      };
    }
    if (ls && ls.kind === "tool") {
      const base = ls.detail || "执行工具中";
      const dur = ls.stepStartedAt ? formatStepElapsed(Math.max(0, now - ls.stepStartedAt)) : "";
      return {
        title: ls.title || "Working",
        sub: dur ? `${base} · 已运行 ${dur}` : base,
        pill: "Working",
      };
    }
    if (ls && ls.kind === "schedule") {
      const base = ls.detail || "定时等待中";
      const dur = ls.stepStartedAt ? formatStepElapsed(Math.max(0, now - ls.stepStartedAt)) : "";
      return {
        title: ls.title || "定时等待",
        sub: dur ? `${base} · 已等待 ${dur}` : base,
        pill: "定时等待",
      };
    }
    if (ls && ls.kind === "workflow") {
      const base = ls.detail || "后台工作流运行中";
      const dur = ls.stepStartedAt ? formatStepElapsed(Math.max(0, now - ls.stepStartedAt)) : "";
      return {
        title: ls.title || "后台工作流",
        sub: dur ? `${base} · 已运行 ${dur}` : base,
        pill: "后台工作流",
      };
    }
    return {
      title: "Thinking",
      sub: state.livePhase || fallbackPhase || "正在继续思考与执行…",
      pill: "",
    };
  }

  function formatRunningStepSub(verb, target, ls) {
    const now = Date.now();
    const baseVerb = (verb && verb !== "工具执行") ? verb : (ls?.detail || "执行工具中");
    const elapsed = (ls && ls.stepStartedAt) ? formatStepElapsed(Math.max(0, now - ls.stepStartedAt)) : "";
    const parts = [baseVerb];
    if (elapsed) {
      parts.push(ls.kind === "schedule" ? `已等待 ${elapsed}` : `已运行 ${elapsed}`);
    }
    if (target) parts.push(target);
    return parts.join(" · ");
  }

  function currentLivePillLabel() {
    if (state.sending && !state.streaming) return "发送中";
    const ls = getMainLiveState();
    if (ls && ls.kind && ls.kind !== "thinking") {
      const disp = formatLiveStateDisplay(ls);
      if (disp.pill) return disp.pill;
    }
    const last = state.messages[state.messages.length - 1];
    if (last && last.role === "assistant" && Array.isArray(last.parts) && last.parts.length > 0) {
      const hasRunningTool = last.parts.some((p) => p.type === "tool" && p.status === "running");
      if (hasRunningTool) return "Working";
      const hasText = last.parts.some((p) => p.type === "text" && p.text);
      return hasText ? "Replying" : "Thinking";
    }
    return "Connecting";
  }

  function refreshLivePhaseDOM() {
    syncTopbarStreamingUI();
    const elapsed = state.streamStartedAt ? formatDurationSec(Date.now() - state.streamStartedAt) : "0.0s";
    const topTimer = $("topbar-live-timer");
    if (topTimer) topTimer.textContent = elapsed;
    const topText = $("topbar-live-text");
    if (topText) topText.textContent = currentLivePillLabel();

    const wrap = $("messages-wrap");
    if (!wrap) return;
    wrap.querySelectorAll(".live-timer").forEach((el) => {
      el.textContent = elapsed;
    });
    const ls = getMainLiveState();
    const lastAstRow = wrap.querySelector(".msg-row.assistant:last-child");
    if (lastAstRow) {
      lastAstRow.querySelectorAll(".pending-phase-text").forEach((el) => {
        const defPhase = el.dataset.defaultPhase || "正在继续思考与执行…";
        const isConnecting = el.dataset.connecting === "1";
        if (isConnecting && (!ls || !ls.kind || ls.kind === "thinking")) {
          if (state.livePhase) el.textContent = state.livePhase;
          return;
        }
        const disp = formatLiveStateDisplay(ls, defPhase);
        el.textContent = disp.sub;
        const head = el.closest(".work-head-left");
        const titleEl = head ? head.querySelector(".tail-live-title") : null;
        if (titleEl) titleEl.textContent = disp.title;
      });
      lastAstRow.querySelectorAll("[data-live-step-verb]").forEach((el) => {
        const verb = el.dataset.liveStepVerb || "";
        const target = el.dataset.liveStepTarget || "";
        el.textContent = formatRunningStepSub(verb, target, ls);
        const head = el.closest(".work-head-left");
        const titleEl = head ? head.querySelector(".work-title") : null;
        if (titleEl && ls && (ls.kind === "tool" || ls.kind === "workflow" || ls.kind === "schedule")) {
          titleEl.textContent = ls.title || "Working";
        }
      });
    }
    const ctb = $("concurrent-task-bar");
    if (ctb && !ctb.classList.contains("hidden")) {
      const now = Date.now();
      ctb.querySelectorAll(".ctb-timer[data-started-at]").forEach((el) => {
        const ts = Number(el.dataset.startedAt || 0);
        if (ts > 0) el.textContent = formatDurationSec(Math.max(0, now - ts));
      });
    }
  }

  function hasActiveParallelTasks() {
    return (Array.isArray(state.activeTasks) ? state.activeTasks : []).some((t) => t && t.parallel);
  }

  function startLiveTimer() {
    if ((state.streaming || state.sending) && !state.streamStartedAt) state.streamStartedAt = Date.now();
    syncTopbarStreamingUI();
    if (state.liveTimerHandle) return;
    state.liveTimerHandle = setInterval(() => {
      if (!state.streaming && !state.sending && !hasActiveParallelTasks()) {
        stopLiveTimer();
        return;
      }
      refreshLivePhaseDOM();
    }, 200);
  }

  function stopLiveTimer() {
    if (!state.streaming && !state.sending) {
      state.livePhase = "";
    }
    syncTopbarStreamingUI();
    if (hasActiveParallelTasks()) {
      startLiveTimer();
      return;
    }
    if (state.liveTimerHandle) {
      clearInterval(state.liveTimerHandle);
      state.liveTimerHandle = null;
    }
  }

  let rxPulseTimer = 0;
  function pulseWsRx() {
    const wrap = $("ws-status-dot");
    const dot = wrap ? wrap.querySelector(".dot") : null;
    if (!dot || state.wsStatus !== "connected") return;
    dot.classList.remove("rx-pulse");
    void dot.offsetWidth;
    dot.classList.add("rx-pulse");
    if (rxPulseTimer) clearTimeout(rxPulseTimer);
    rxPulseTimer = setTimeout(() => { dot.classList.remove("rx-pulse"); }, 460);
  }

  // 检查前端构建版本：发版重启后自动升级，若用户有输入草稿则提示不丢草稿
  function hasLocalWork() {
    const bgDraft = $("bg-task-drawer") && !$("bg-task-drawer").classList.contains("hidden") &&
      Boolean($("bg-task-send-input")?.value?.trim());
    return state.sendingSessions.size > 0 || bgDraft || window.MeshPilotRDP?.isOpen() ||
      ["auto-foot", "todo-foot"].some((id) => !$(id).classList.contains("hidden") && !$(id).closest(".modal-backdrop").classList.contains("hidden"));
  }
  function handleServerHello(ver) {
    if (!ver) return;
    if (!state.frontendVersion) {
      state.frontendVersion = ver;
      return;
    }
    if (state.frontendVersion === ver || state.updateAvailable) return;
    state.updateAvailable = true;
    const canRefresh = () => !hasLocalWork() && !state.streaming && !$("chat-index").open;
    if (canRefresh()) {
      showToast("界面已更新，正在刷新...", "info", 1200);
      setTimeout(async () => {
        if (await LinkDrafts.flush() && canRefresh()) location.reload();
        else $("update-notice")?.classList.remove("hidden");
      }, 900);
    } else if ($("update-notice")) {
      $("update-notice").classList.remove("hidden");
    }
  }

  function esc(str) {
    return String(str || "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function decodeEscapedAttr(str) {
    return String(str || "")
      .replace(/&quot;/g, "\"")
      .replace(/&gt;/g, ">")
      .replace(/&lt;/g, "<")
      .replace(/&amp;/g, "&");
  }

  // 离线零依赖单遍词法语法高亮器（防 XSS 与二次标签污染）
  const HL_KEYWORDS = new Set([
    "func", "package", "import", "return", "defer", "go", "select", "case", "default",
    "switch", "if", "else", "for", "range", "break", "continue", "type", "struct",
    "interface", "map", "chan", "var", "const", "true", "false", "nil", "null", "None",
    "True", "False", "undefined", "function", "async", "await", "let", "export", "from",
    "class", "extends", "new", "try", "catch", "finally", "throw", "typeof", "in", "of",
    "def", "lambda", "with", "as", "yield", "raise", "except", "elif", "pass", "not",
    "and", "or", "is", "global", "nonlocal", "pub", "fn", "mut", "impl", "trait", "enum",
    "match", "use", "mod", "crate", "where", "SELECT", "FROM", "WHERE", "INSERT", "INTO",
    "VALUES", "UPDATE", "SET", "DELETE", "JOIN", "LEFT", "ON", "GROUP", "BY", "ORDER",
    "LIMIT", "AS", "AND", "OR", "NOT", "CREATE", "TABLE", "ALTER", "DROP", "INDEX",
    "then", "fi", "do", "done", "esac", "export", "local", "echo", "exit", "val", "fun",
    "private", "public", "internal", "sealed", "override", "final", "static", "void",
  ]);
  const HL_TYPES = new Set([
    "string", "int", "int64", "int32", "uint", "byte", "rune", "bool", "float64", "error",
    "any", "String", "Number", "Boolean", "Array", "Object", "Promise", "Map", "Set",
    "Error", "JSON", "Math", "Date", "RegExp", "Buffer", "List", "Dict", "Tuple", "Optional",
    "View", "Context", "Intent", "Bundle", "Activity", "WebView", "NSWindow", "WKWebView",
  ]);

  function highlightCode(code, lang) {
    const src = String(code || "");
    if (!src || src.length > 30000) return esc(src);
    const l = String(lang || "").toLowerCase();
    const isHashComment = /^(py|python|sh|bash|zsh|yaml|yml|toml|ini|conf|dockerfile|rb|ruby|ps1|powershell|r)$/.test(l);
    const isSql = l === "sql";
    const isJson = l === "json" || l === "jsonc";

    let out = "";
    let i = 0;
    const n = src.length;
    while (i < n) {
      const ch = src[i];
      // 块注释 /* ... */
      if (ch === "/" && src[i + 1] === "*" && !isHashComment && !isJson) {
        const end = src.indexOf("*/", i + 2);
        const to = end === -1 ? n : end + 2;
        out += `<span class="hl-cmt">${esc(src.slice(i, to))}</span>`;
        i = to;
        continue;
      }
      // 行注释 //, #, --
      if ((ch === "/" && src[i + 1] === "/") || (ch === "#" && (isHashComment || l === "")) || (isSql && ch === "-" && src[i + 1] === "-")) {
        const end = src.indexOf("\n", i);
        const to = end === -1 ? n : end;
        out += `<span class="hl-cmt">${esc(src.slice(i, to))}</span>`;
        i = to;
        continue;
      }
      // 字符串字面量
      if (ch === "\"" || ch === "'" || ch === "`") {
        let j = i + 1;
        while (j < n) {
          if (src[j] === "\\") { j += 2; continue; }
          if (src[j] === ch) { j++; break; }
          if (ch !== "`" && src[j] === "\n") break;
          j++;
        }
        const tok = src.slice(i, j);
        // JSON key 检测（后跟冒号）
        let isJsonKey = false;
        if (isJson && ch === "\"") {
          let k = j;
          while (k < n && (src[k] === " " || src[k] === "\t")) k++;
          if (src[k] === ":") isJsonKey = true;
        }
        out += `<span class="${isJsonKey ? "hl-prop" : "hl-str"}">${esc(tok)}</span>`;
        i = j;
        continue;
      }
      // Shell 变量 $VAR
      if (ch === "$" && /[A-Za-z_{]/.test(src[i + 1] || "")) {
        let j = i + 1;
        if (src[j] === "{") {
          while (j < n && src[j] !== "}" && src[j] !== "\n") j++;
          if (src[j] === "}") j++;
        } else {
          while (j < n && /[A-Za-z0-9_]/.test(src[j])) j++;
        }
        out += `<span class="hl-prop">${esc(src.slice(i, j))}</span>`;
        i = j;
        continue;
      }
      // 数字
      if (/[0-9]/.test(ch) && (i === 0 || !/[A-Za-z0-9_$]/.test(src[i - 1]))) {
        let j = i + 1;
        while (j < n && /[0-9a-fA-FxXoObB._]/.test(src[j])) j++;
        out += `<span class="hl-num">${esc(src.slice(i, j))}</span>`;
        i = j;
        continue;
      }
      // 标识符、关键字、类型、函数调用
      if (/[A-Za-z_]/.test(ch)) {
        let j = i + 1;
        while (j < n && /[A-Za-z0-9_]/.test(src[j])) j++;
        const word = src.slice(i, j);
        if (HL_KEYWORDS.has(word) || (isSql && HL_KEYWORDS.has(word.toUpperCase()))) {
          out += `<span class="hl-kw">${esc(word)}</span>`;
        } else if (HL_TYPES.has(word)) {
          out += `<span class="hl-type">${esc(word)}</span>`;
        } else {
          let k = j;
          while (k < n && src[k] === " ") k++;
          if (src[k] === "(") {
            out += `<span class="hl-fn">${esc(word)}</span>`;
          } else {
            out += esc(word);
          }
        }
        i = j;
        continue;
      }
      out += esc(ch);
      i++;
    }
    return out;
  }

  // 将 LaTeX 公式渲染为 KaTeX HTML（离线内嵌，严格禁止不安全扩展，异常时安全退回纯文本）
  function renderMathHtml(tex, displayMode) {
    const expr = String(tex || "").trim();
    if (!expr) return "";
    if (window.katex && typeof window.katex.renderToString === "function") {
      try {
        const rendered = window.katex.renderToString(expr, {
          displayMode: !!displayMode,
          throwOnError: false,
          strict: "ignore",
          trust: false,
          output: "htmlAndMathml",
        });
        if (displayMode) {
          const key = registerCopyText(expr);
          return `<div class="md-math-block"><button class="copy-math-btn" type="button" data-copy-math="${esc(key)}" title="复制 LaTeX 公式">复制公式</button><div class="md-math-scroll">${rendered}</div></div>`;
        }
        return `<span class="md-math-inline">${rendered}</span>`;
      } catch {
        // KaTeX 内部异常时退回安全纯文本显示
      }
    }
    if (displayMode) {
      return `<div class="md-math-block md-math-fallback"><code>${esc(expr)}</code></div>`;
    }
    return `<code class="md-math-fallback">${esc(expr)}</code>`;
  }

  // 提取行内与单行公式占位符（在 Markdown 转义与粗斜体之前执行，避免 _ * ~ 等数学符号被误解析，并防止 $100 等货币金额误判）
  function extractInlineMath(src, mathTokens) {
    if (!src || (!src.includes("$") && !src.includes("\\(") && !src.includes("\\["))) {
      return src;
    }
    let out = "";
    let i = 0;
    const len = src.length;
    const pushMath = (expr, displayMode) => {
      const idx = mathTokens.length;
      mathTokens.push(renderMathHtml(expr, displayMode));
      return `\u0000MA_${idx}\u0000`;
    };

    while (i < len) {
      const ch = src[i];
      if (ch === "\\" && i + 1 < len) {
        const nxt = src[i + 1];
        // 行内 \( ... \)
        if (nxt === "(") {
          let j = i + 2;
          let found = -1;
          while (j < len) {
            if (src[j] === "\n" || src[j] === "\u0000") break;
            if (src[j] === "\\" && j + 1 < len) {
              if (src[j + 1] === ")") {
                found = j;
                break;
              }
              j += 2;
              continue;
            }
            j++;
          }
          if (found > i + 2) {
            const inner = src.slice(i + 2, found);
            if (inner.trim()) {
              out += pushMath(inner, false);
              i = found + 2;
              continue;
            }
          }
        }
        // 单行块级 \[ ... \]
        if (nxt === "[") {
          let j = i + 2;
          let found = -1;
          while (j < len) {
            if (src[j] === "\n" || src[j] === "\u0000") break;
            if (src[j] === "\\" && j + 1 < len) {
              if (src[j + 1] === "]") {
                found = j;
                break;
              }
              j += 2;
              continue;
            }
            j++;
          }
          if (found > i + 2) {
            const inner = src.slice(i + 2, found);
            if (inner.trim()) {
              out += pushMath(inner, true);
              i = found + 2;
              continue;
            }
          }
        }
        // 转义美元符号 \$ 按普通字符输出，不开启公式
        if (nxt === "$") {
          out += "$";
          i += 2;
          continue;
        }
        out += ch;
        i++;
        continue;
      }

      // 行内双美元 $$ ... $$
      if (ch === "$" && i + 1 < len && src[i + 1] === "$") {
        let j = i + 2;
        let found = -1;
        while (j < len - 1) {
          if (src[j] === "\n" || src[j] === "\u0000") break;
          if (src[j] === "\\" && j + 1 < len) {
            j += 2;
            continue;
          }
          if (src[j] === "$" && src[j + 1] === "$") {
            found = j;
            break;
          }
          j++;
        }
        if (found > i + 2) {
          const inner = src.slice(i + 2, found);
          if (inner.trim()) {
            out += pushMath(inner, true);
            i = found + 2;
            continue;
          }
        }
        out += "$$";
        i += 2;
        continue;
      }

      // 行内单美元 $ ... $（遵循 Pandoc/GFM 边界规则：开始后无空白、结束前无空白、结束后不紧跟数字，避免货币金额误渲染）
      if (ch === "$") {
        const prev = i > 0 ? src[i - 1] : "";
        const next = i + 1 < len ? src[i + 1] : "";
        const validOpen = next && !/\s/.test(next) && next !== "$" && next !== "\u0000" && !/[0-9]/.test(prev);
        if (validOpen) {
          let j = i + 1;
          let found = -1;
          while (j < len) {
            if (src[j] === "\n" || src[j] === "\u0000") break;
            if (src[j] === "\\" && j + 1 < len) {
              j += 2;
              continue;
            }
            if (src[j] === "$") {
              if (j + 1 < len && src[j + 1] === "$") break;
              const beforeClose = src[j - 1];
              const afterClose = j + 1 < len ? src[j + 1] : "";
              if (!/\s/.test(beforeClose) && !/[0-9]/.test(afterClose)) {
                found = j;
              }
              // 遇到首个未转义 $ 若不符合结束规则（如 "$100 到 $200"），立即终止本轮扫描避免跨金额误配对
              break;
            }
            j++;
          }
          if (found > i + 1) {
            const inner = src.slice(i + 1, found);
            if (inner.trim()) {
              out += pushMath(inner, false);
              i = found + 1;
              continue;
            }
          }
        }
        out += "$";
        i++;
        continue;
      }

      out += ch;
      i++;
    }
    return out;
  }

  function renderInline(raw, opts = {}) {
    if (!raw) return "";
    const inlineCodes = [];
    let s = String(raw).replace(/`([^`\n]+)`/g, (_, code) => {
      const idx = inlineCodes.length;
      inlineCodes.push(`<code>${esc(code)}</code>`);
      return `\u0000IC_${idx}\u0000`;
    });

    const brToken = "\u0000BR\u0000";
    if (opts.allowBr) {
      s = s.replace(/<br\s*\/?>/gi, brToken);
    }

    const mathTokens = [];
    s = extractInlineMath(s, mathTokens);

    s = esc(s);

    function fileBadgeIconByHref(href) {
      const clean = String(href || "").split("?")[0].toLowerCase();
      if (/\.(docx?|rtf)$/.test(clean)) return "📘";
      if (/\.(xlsx?|csv|tsv)$/.test(clean)) return "📗";
      if (/\.pdf$/.test(clean)) return "📕";
      if (/\.pptx?$/.test(clean)) return "📙";
      if (/\.(zip|tar|gz|tgz|7z|rar)$/.test(clean)) return "🗜️";
      if (/\.(png|jpe?g|webp|gif|svg)$/.test(clean)) return "🖼️";
      return "📄";
    }

    // 1. 主动内嵌图片：![说明](/hub/api/media/...) 或 https://...
    s = s.replace(/!\[([^\]]*)\]\(([^)\s]+)(?:\s+&quot;[^&]*&quot;)?\)/g, (_, alt, rawHref) => {
      const href = decodeEscapedAttr(rawHref).trim();
      const safeLocalMedia = /^\/hub\/api\/media\/med_[0-9]+_[0-9a-f]{12}(?:\/[^?\s#]*)?(?:\?[^#\s]*)?$/i.test(href);
      const safeHttps = /^https:\/\/[^\s]+$/i.test(href);
      if (!safeLocalMedia && !safeHttps) {
        return alt || "";
      }
      const info = safeLocalMedia ? extractMediaInfo(href, alt) : null;
      const dlHref = safeLocalMedia ? info.dlUrl : href;
      const capText = alt || "内嵌图片";
      const dlAttrs = safeLocalMedia
        ? ` data-media-dl="${esc(dlHref)}" data-media-name="${esc(info.fileName)}"`
        : "";
      return `<figure class="md-img-card"><img src="${esc(href)}" alt="${capText}" class="md-img-el" loading="lazy" data-lightbox-src="${esc(href)}" onerror="this.closest('.md-img-card')?.classList.add('is-broken')" /><figcaption class="md-img-cap"><span class="md-img-alt">${capText}</span><a class="md-img-dl" href="${esc(dlHref)}" download${dlAttrs} title="保存原图">下载原图</a></figcaption><div class="md-img-broken-tip">临时图片已过期或无法加载</div></figure>`;
    });

    // 2. 普通链接与 /hub/api/media/ 临时文件预览/下载卡片
    s = s.replace(/\[([^\]]+)\]\(([^)\s]+)(?:\s+&quot;[^&]*&quot;)?\)/g, (_, label, rawHref) => {
      const href = decodeEscapedAttr(rawHref).trim();
      if (/^\/hub\/api\/media\/med_[0-9]+_[0-9a-f]{12}(?:\/[^?\s#]*)?(?:\?[^#\s]*)?$/i.test(href)) {
        const info = extractMediaInfo(href, label);
        const icon = fileBadgeIconByHref(href);
        const previewable = isPreviewableTextMedia(info.fileName || href);
        const subText = previewable ? "点击内嵌预览 / 保存 · 过期自动清理" : "点击下载 · 限速保护 · 过期自动清理";
        const arrow = previewable ? "↗" : "↓";
        return `<a class="md-file-dl-card" href="${esc(info.dlUrl)}" download data-media-card="1" data-media-href="${esc(info.cleanUrl)}" data-media-dl="${esc(info.dlUrl)}" data-media-name="${esc(info.fileName)}"><span class="md-file-dl-icon">${icon}</span><span class="md-file-dl-meta"><span class="md-file-dl-title">${label}</span><span class="md-file-dl-sub">${subText}</span></span><span class="md-file-dl-arrow">${arrow}</span></a>`;
      }
      if (/^(https?:\/\/|mailto:)/i.test(href)) {
        return `<a class="md-link" href="${esc(href)}" target="_blank" rel="noopener noreferrer">${label}</a>`;
      }
      if (/^file:\/\//i.test(href)) {
        let fsPath = href.replace(/^file:\/\//i, "");
        try { fsPath = decodeURIComponent(fsPath); } catch {}
        return `<span class="md-file-chip" data-copy-path="${esc(fsPath)}" title="点击复制路径：${esc(fsPath)}">${label}</span>`;
      }
      return label;
    });

    s = s.replace(/\*\*\*([^*\n]+)\*\*\*/g, "<strong><em>$1</em></strong>");
    s = s.replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>");
    s = s.replace(/(^|[^*])\*([^*\n]+)\*(?!\*)/g, "$1<em>$2</em>");
    s = s.replace(/~~([^~\n]+)~~/g, "<del>$1</del>");

    if (opts.allowBr) {
      s = s.split(brToken).join("<br />");
    }
    if (mathTokens.length) {
      s = s.replace(/\u0000MA_(\d+)\u0000/g, (_, idx) => mathTokens[Number(idx)] || "");
    }
    s = s.replace(/\u0000IC_(\d+)\u0000/g, (_, idx) => inlineCodes[Number(idx)] || "");
    return s;
  }

  function splitTableRow(line) {
    let t = String(line || "").trim();
    if (t.startsWith("|")) t = t.slice(1);
    if (t.endsWith("|") && !t.endsWith("\\|")) t = t.slice(0, -1);
    const cells = [];
    let cur = "";
    for (let i = 0; i < t.length; i++) {
      if (t[i] === "\\" && i + 1 < t.length && t[i + 1] === "|") {
        cur += "|";
        i++;
      } else if (t[i] === "|") {
        cells.push(cur.trim());
        cur = "";
      } else {
        cur += t[i];
      }
    }
    cells.push(cur.trim());
    return cells;
  }

  function parseTableAlignRow(line) {
    if (!line || !line.includes("|")) return null;
    const cells = splitTableRow(line);
    if (!cells.length) return null;
    const aligns = [];
    for (const c of cells) {
      const m = c.trim().match(/^(:?)-{2,}(:?)$/);
      if (!m) return null;
      if (m[1] && m[2]) aligns.push("center");
      else if (m[2]) aligns.push("right");
      else if (m[1]) aligns.push("left");
      else aligns.push("");
    }
    return aligns;
  }

  function isFenceStart(line) {
    const m = String(line || "").match(/^\s{0,3}(`{3,}|~{3,})(.*)$/);
    if (!m) return null;
    const marker = m[1];
    const info = m[2].trim();
    if (marker[0] === "`" && info.includes("`")) return null;
    return { ch: marker[0], len: marker.length, lang: info.split(/\s+/)[0] || "" };
  }

  // 判断某行是否为独立块级公式起始行（纯单行 $$...$$ / \[...\] 或多行块级公式起始）
  function isMathBlockLine(line) {
    const t = String(line || "").trim();
    if (t.startsWith("$$")) {
      const closePos = t.indexOf("$$", 2);
      return closePos === -1 || closePos === t.length - 2;
    }
    if (t.startsWith("\\[")) {
      const closePos = t.indexOf("\\]", 2);
      return closePos === -1 || closePos === t.length - 2;
    }
    return false;
  }

  function isSpecialBlockLine(line) {
    const t = String(line || "");
    if (!t.trim()) return true;
    if (isFenceStart(t)) return true;
    if (isMathBlockLine(t)) return true;
    if (/^\s{0,3}#{1,4}\s+/.test(t)) return true;
    if (/^\s{0,3}([-*_])(?:\s*\1){2,}\s*$/.test(t)) return true;
    if (/^\s{0,3}>\s?/.test(t)) return true;
    if (/^\s*([-*+]|\d+\.)\s+/.test(t)) return true;
    return false;
  }

  function renderCodeBlockHtml(lang, code, streamingOpen) {
    const normLang = String(lang || "").trim().toLowerCase();
    if (normLang === "math" && !streamingOpen && String(code || "").trim()) {
      return renderMathHtml(code, true);
    }
    const key = registerCopyText(code);
    const highlighted = highlightCode(code, lang);
    if (window.LinkDiagrams && window.LinkDiagrams.isDiagramLang(lang)) {
      return window.LinkDiagrams.renderBlockHtml(lang, code, streamingOpen, key, highlighted);
    }
    const label = esc(lang || "code");
    const streamBadge = streamingOpen ? `<span class="code-streaming-tag">输出中...</span>` : "";
    return `<div class="code-block"><div class="code-head"><span><span class="code-lang">${label}</span>${streamBadge}</span><div class="code-head-actions"><button class="wrap-code-btn" type="button" title="切换自动换行">折行</button><button class="copy-code-btn" type="button" data-copy-key="${esc(key)}">复制</button></div></div><pre><code>${highlighted}</code></pre></div>`;
  }

  function parseListBlock(lines, startIdx) {
    const firstMatch = lines[startIdx].match(/^(\s*)([-*+]|\d+\.)\s+(.*)$/);
    const baseIndent = firstMatch[1].length;
    const isOrdered = /\d+\./.test(firstMatch[2]);
    const tag = isOrdered ? "ol" : "ul";
    const items = [];
    let i = startIdx;

    while (i < lines.length) {
      const m = lines[i].match(/^(\s*)([-*+]|\d+\.)\s+(.*)$/);
      if (!m) break;
      const indent = m[1].length;
      const itemOrdered = /\d+\./.test(m[2]);
      if (indent < baseIndent) break;
      if (indent === baseIndent && itemOrdered !== isOrdered) break;

      if (indent > baseIndent) {
        if (items.length === 0) break;
        const sub = parseListBlock(lines, i);
        items[items.length - 1].children.push(sub.html);
        i = sub.nextIdx;
        continue;
      }

      let content = m[3];
      let taskHtml = "";
      let isTask = false;
      const taskMatch = content.match(/^\[( |x|X)\]\s+(.*)$/);
      if (!isOrdered && taskMatch) {
        isTask = true;
        const checked = taskMatch[1].toLowerCase() === "x";
        taskHtml = `<span class="md-task-box ${checked ? "checked" : ""}">${checked ? "✓" : ""}</span>`;
        content = taskMatch[2];
      }
      items.push({ html: taskHtml + renderInline(content, { allowBr: true }), isTask, children: [] });
      i++;
    }

    const liHtml = items.map((it) => {
      const cls = it.isTask ? ` class="md-task-item"` : "";
      const body = it.isTask ? `<span>${it.html}</span>` : it.html;
      return `<li${cls}>${body}${it.children.join("")}</li>`;
    }).join("");
    return { html: `<${tag}>${liHtml}</${tag}>`, nextIdx: i };
  }

  const CALLOUT_LABELS = {
    NOTE: "说明",
    TIP: "建议",
    IMPORTANT: "重点",
    WARNING: "注意",
    CAUTION: "警告",
  };

  function renderMarkdownBlocks(lines) {
    const out = [];
    let i = 0;

    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) {
        i++;
        continue;
      }

      const fence = isFenceStart(line);
      if (fence) {
        i++;
        const codeLines = [];
        let closed = false;
        while (i < lines.length) {
          const closeMatch = lines[i].match(/^\s{0,3}(`{3,}|~{3,})\s*$/);
          if (closeMatch && closeMatch[1][0] === fence.ch && closeMatch[1].length >= fence.len) {
            closed = true;
            i++;
            break;
          }
          codeLines.push(lines[i]);
          i++;
        }
        out.push(renderCodeBlockHtml(fence.lang, codeLines.join("\n"), !closed));
        continue;
      }

      // 块级数学公式：支持单行/多行 $$ ... $$ 与 \[ ... \]
      if (isMathBlockLine(line)) {
        const trimmed = line.trim();
        const isDollar = trimmed.startsWith("$$");
        const closeDelim = isDollar ? "$$" : "\\]";
        const closePos = trimmed.indexOf(closeDelim, 2);
        if (closePos === trimmed.length - 2 && trimmed.length > 4) {
          out.push(renderMathHtml(trimmed.slice(2, -2), true));
          i++;
          continue;
        }
        const mathLines = [];
        const firstRest = trimmed.slice(2).trim();
        if (firstRest) mathLines.push(firstRest);
        i++;
        let closed = false;
        while (i < lines.length) {
          const ml = lines[i];
          const mt = ml.trim();
          const endIdx = mt.lastIndexOf(closeDelim);
          if (endIdx !== -1 && endIdx === mt.length - 2) {
            const before = mt.slice(0, endIdx).trim();
            if (before) mathLines.push(before);
            closed = true;
            i++;
            break;
          }
          mathLines.push(ml);
          i++;
        }
        const expr = mathLines.join("\n").trim();
        if (closed && expr) {
          out.push(renderMathHtml(expr, true));
        } else if (expr) {
          out.push(`<div class="md-math-block is-streaming"><pre><code>${esc(expr)}</code></pre></div>`);
        }
        continue;
      }

      if (line.includes("|") && i + 1 < lines.length) {
        const aligns = parseTableAlignRow(lines[i + 1]);
        if (aligns) {
          const rawTableLines = [line, lines[i + 1]];
          const headers = splitTableRow(line);
          i += 2;
          const rows = [];
          while (i < lines.length) {
            const rl = lines[i];
            if (!rl.trim() || !rl.includes("|") || isSpecialBlockLine(rl)) break;
            rawTableLines.push(rl);
            rows.push(splitTableRow(rl));
            i++;
          }
          const tableCopyKey = registerCopyText(rawTableLines.join("\n"));
          const colCount = Math.max(headers.length, aligns.length);
          const alignStyle = (idx) => {
            const al = aligns[idx] || "";
            return al ? ` style="text-align:${al}"` : "";
          };
          const thHtml = Array.from({ length: colCount }, (_, idx) =>
            `<th${alignStyle(idx)}>${renderInline(headers[idx] || "", { allowBr: true })}</th>`
          ).join("");
          const bodyHtml = rows.map((row) => {
            const tds = Array.from({ length: colCount }, (_, idx) =>
              `<td${alignStyle(idx)}>${renderInline(row[idx] || "", { allowBr: true })}</td>`
            ).join("");
            return `<tr>${tds}</tr>`;
          }).join("");
          const tableMeta = `表格 · ${rows.length}行 × ${colCount}列`;
          out.push(`<div class="md-table-wrap"><div class="md-table-bar"><span class="md-table-meta">${tableMeta}</span><div class="md-table-actions"><button class="md-table-act-btn view-table-btn" type="button" data-view-table="${esc(tableCopyKey)}" title="全屏一览表格（铺满屏幕方便截图）">全屏一览</button><button class="md-table-act-btn copy-table-btn" type="button" data-copy-table="${esc(tableCopyKey)}" title="复制 Markdown 表格">复制</button></div></div><div class="md-table-scroll"><table class="md-table"><thead><tr>${thHtml}</tr></thead>${rows.length ? `<tbody>${bodyHtml}</tbody>` : ""}</table></div></div>`);
          continue;
        }
      }

      const headMatch = line.match(/^\s{0,3}(#{1,4})\s+(.*)$/);
      if (headMatch) {
        const lvl = headMatch[1].length;
        out.push(`<h${lvl}>${renderInline(headMatch[2].replace(/\s+#+\s*$/, ""), { allowBr: false })}</h${lvl}>`);
        i++;
        continue;
      }

      if (/^\s{0,3}([-*_])(?:\s*\1){2,}\s*$/.test(line)) {
        out.push("<hr />");
        i++;
        continue;
      }

      if (/^\s{0,3}>\s?/.test(line)) {
        const qLines = [];
        while (i < lines.length && /^\s{0,3}>\s?/.test(lines[i])) {
          qLines.push(lines[i].replace(/^\s{0,3}>\s?/, ""));
          i++;
        }
        const firstCallout = qLines[0]?.trim().match(/^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]$/i);
        if (firstCallout) {
          const kind = firstCallout[1].toUpperCase();
          const rest = qLines.slice(1);
          out.push(`<div class="md-callout ${kind.toLowerCase()}"><div class="md-callout-title">${CALLOUT_LABELS[kind] || kind}</div>${renderMarkdownBlocks(rest)}</div>`);
        } else {
          out.push(`<blockquote>${renderMarkdownBlocks(qLines)}</blockquote>`);
        }
        continue;
      }

      if (/^\s*([-*+]|\d+\.)\s+/.test(line)) {
        const parsed = parseListBlock(lines, i);
        out.push(parsed.html);
        i = parsed.nextIdx;
        continue;
      }

      const paraLines = [];
      while (i < lines.length) {
        const pl = lines[i];
        if (isSpecialBlockLine(pl)) break;
        if (pl.includes("|") && i + 1 < lines.length && parseTableAlignRow(lines[i + 1])) break;
        paraLines.push(pl);
        i++;
      }
      if (paraLines.length) {
        const pHtml = paraLines.map((pl) => renderInline(pl, { allowBr: true })).join("<br />");
        out.push(`<p>${pHtml}</p>`);
      } else {
        out.push(`<p>${renderInline(line, { allowBr: true })}</p>`);
        i++;
      }
    }

    return out.join("\n");
  }

  function renderMarkdown(raw) {
    if (!raw) return "";
    // 实时流式展示阶段即剥离语音控制标签，避免页面闪现原始 <voice_ack>/<voice_done>
    const cleaned = String(raw)
      .replace(/<voice_ack>([\s\S]*?)<\/voice_ack>/g, "$1")
      .replace(/<voice_done>[\s\S]*?<\/voice_done>/g, "")
      .replace(/<\/?voice_(?:ack|done)>/g, "");
    const normalized = cleaned.replace(/\r\n?/g, "\n");
    return renderMarkdownBlocks(normalized.split("\n"));
  }

  const CHEV_RIGHT_SVG = `<svg class="tree-chev-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m9 6 6 6-6 6"/></svg>`;
  const CHEV_RIGHT_OPEN_SVG = `<svg class="tree-chev-svg open" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m9 6 6 6-6 6"/></svg>`;
  const FOLDER_SVG = `<svg class="tree-proj-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>`;
  const CHAT_SVG = `<svg class="tree-proj-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>`;
  const PLUS_MINI_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><path d="M12 5v14M5 12h14"/></svg>`;
  const EDIT_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>`;
  const SPARKLE_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="m12 3-1.9 5.8a2 2 0 0 1-1.3 1.3L3 12l5.8 1.9a2 2 0 0 1 1.3 1.3L12 21l1.9-5.8a2 2 0 0 1 1.3-1.3L21 12l-5.8-1.9a2 2 0 0 1-1.3-1.3Z"/></svg>`;
  const FORK_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><circle cx="18" cy="6" r="3"/><path d="M18 9v2c0 .6-.4 1-1 1H7c-.6 0-1-.4-1-1V9"/><path d="M12 12v3"/></svg>`;
  const CLOSE_MINI_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M18 6 6 18M6 6l12 12"/></svg>`;
  const RESTORE_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7v6h6"/><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/></svg>`;
  const ARCHIVE_BOX_SVG = `<svg class="tree-proj-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="4" width="20" height="5" rx="1"/><path d="M4 9v9a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9"/><path d="M10 13h4"/></svg>`;
  const COPY_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`;
  const RETRY_SVG = `<svg class="icon-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>`;
  const WORK_CHEV_SVG = `<svg class="work-chev-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m9 6 6 6-6 6"/></svg>`;

  function currentSession() {
    const found = state.sessions.find((s) => s.id === state.currentSessionId);
    if (found) return found;
    if (state.detachedSession && state.detachedSession.id === state.currentSessionId) {
      return state.detachedSession;
    }
    return null;
  }

  function activeNodeId() {
    return currentSession()?.nodeId || state.draftNodeId || "mac";
  }

  function activeProjectDir() {
    const s = currentSession();
    return s ? (s.projectDir || "") : state.draftProjectDir;
  }

  // 会话在左侧目录树里的固定归属位置（切换顶部工作机器/目录时保持不变）
  function sessionHomeNode(s) {
    return (s && (s.homeNodeId || s.nodeId)) || "mac";
  }

  function sessionHomeDir(s) {
    if (!s) return "";
    return s.homeNodeId ? (s.homeProjectDir || "") : (s.projectDir || "");
  }

  function activeModel() {
    const session = currentSession();
    if (!session) return state.draftModel;
    if (session.model?.id) return session.model;
    // 历史未选模型的会话属于原默认引擎，不继承另一份新对话草稿的选择。
    return { providerID: "", id: "" };
  }

  function findNode(id) {
    return state.nodes.find((n) => n.id === id) || { id, name: id, online: false, statusText: "未知" };
  }

  function shortDir(p) {
    if (!p) return "未选项目目录";
    const norm = p.replace(/\\/g, "/").replace(/\/+$/, "");
    const parts = norm.split("/").filter(Boolean);
    return parts.length ? parts[parts.length - 1] : p;
  }

  function formatTime(ts) {
    if (!ts) return "";
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return "";
    const pad = (n) => String(n).padStart(2, "0");
    return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  // 紧凑相对时间（3m / 1h / 2d / 2mo），用于高密度单行侧边栏对话列表
  function formatRelativeTime(ts) {
    if (!ts) return "";
    const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diffSec < 60) return "1m";
    const mins = Math.floor(diffSec / 60);
    if (mins < 60) return `${mins}m`;
    const hrs = Math.floor(mins / 60);
    if (hrs < 24) return `${hrs}h`;
    const days = Math.floor(hrs / 24);
    if (days < 60) return `${days}d`;
    const months = Math.floor(days / 30);
    if (months < 12) return `${months}mo`;
    return `${Math.floor(days / 365)}y`;
  }

  const EFFORT_ORDER = ["low", "medium", "high", "xhigh", "max", "ultra", "persistent"];
  const EFFORT_LABELS = { low: "低", medium: "中", high: "高", xhigh: "极高", max: "最高", ultra: "Ultra", persistent: "持续" };

  function parseModelVariant(m) {
    const id = String(m?.id || "");
    const name = String(m?.name || id);
    if (m.effort) return { key: id, baseName: name.replace(/\s*\([^()]+\)$/, ""), effort: m.effort };
    const idMatch = id.match(/^(.*)-(low|medium|high|xhigh|max)$/i);
    if (idMatch) {
      const effort = idMatch[2].toLowerCase();
      const baseName = name.replace(/\s*\((Low|Medium|High|XHigh|Max)\)\s*$/i, "").trim() || idMatch[1];
      return { key: idMatch[1], baseName, effort };
    }
    const nameMatch = name.match(/^(.*)\s*\((Low|Medium|High|XHigh|Max)\)\s*$/i);
    if (nameMatch) {
      const effort = nameMatch[2].toLowerCase();
      return { key: id, baseName: nameMatch[1].trim(), effort };
    }
    return { key: id, baseName: name, effort: "" };
  }

  function getModelFamilies() {
    const map = new Map();
    const order = [];
    for (const m of state.models) {
      const parsed = parseModelVariant(m);
      const groupKey = `${m.providerID || ""}::${parsed.baseName}`;
      if (!map.has(groupKey)) {
        const fam = {
          key: groupKey,
          name: parsed.baseName,
          providerID: m.providerID || "agy",
          variants: [],
        };
        map.set(groupKey, fam);
        order.push(fam);
      }
      map.get(groupKey).variants.push({
        providerID: m.providerID,
        id: m.id,
        name: m.name,
        free: Boolean(m.free),
        effort: parsed.effort,
        isDefault: !!m.defaultEffort,
      });
    }
    for (const fam of order) {
      fam.variants.sort((a, b) => {
        const ia = EFFORT_ORDER.indexOf(a.effort);
        const ib = EFFORT_ORDER.indexOf(b.effort);
        return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
      });
    }
    return order;
  }

  function findModelFamilyAndEffort(modelRef) {
    const families = getModelFamilies();
    if (!families.length) return { family: null, variant: null, effort: "" };
    const mid = modelRef?.id || "";
    const pid = modelRef?.providerID || "";
    for (const fam of families) {
      const v = fam.variants.find((x) => x.id === mid && (!pid || x.providerID === pid));
      if (v) return { family: fam, variant: v, effort: v.effort || "" };
    }
    if (mid) return { family: null, variant: null, effort: "" };
    const firstFam = families[0];
    const firstVar = firstFam.variants.find((v) => v.isDefault || v.id === state.models[0].id);
    return { family: firstFam, variant: firstVar, effort: firstVar?.effort || "" };
  }

  function pickVariantForFamily(fam, preferredEffort) {
    if (!fam || !fam.variants.length) return null;
    const configured = fam.variants.find((v) => v.isDefault);
    if (configured) return configured;
    if (preferredEffort) {
      const exact = fam.variants.find((v) => v.effort === preferredEffort);
      if (exact) return exact;
    }
    for (const fallback of ["high", "medium", "low", "xhigh", "max"]) {
      const hit = fam.variants.find((v) => v.effort === fallback);
      if (hit) return hit;
    }
    return fam.variants[0];
  }

  function isLocalClientNode(nodeId) {
    return Boolean(LOCAL_CLIENT_NODE_ID && nodeId && nodeId === LOCAL_CLIENT_NODE_ID);
  }

  function isNativeLocalClientNode(nodeId) {
    return isLocalClientNode(nodeId);
  }

  // 获取可远控的目标电脑列表：桌面端自动排除本机（避免自己远控自己套娃），手机端保留全部可远控设备
  function getRemoteControlNodes() {
    return state.nodes.filter((n) => n.supportsRdp && !isLocalClientNode(n.id));
  }

  // 只有对话设备明确或已识别为本机且仅有一个远端时才直达，否则先选目标。
  function resolveDefaultRdpTarget() {
    const allowed = getRemoteControlNodes();
    if (!allowed.length) return null;
    const curId = activeNodeId();
    const curAllowed = allowed.find((n) => n.id === curId);
    if (curAllowed) return curAllowed;
    return isLocalClientNode(curId) && allowed.length === 1 ? allowed[0] : null;
  }

  const nodeRecoverState = {
    inFlight: new Map(),
    lastAutoAt: new Map(),
    pollTimer: null,
    pollDeadline: 0,
  };

  function notifyDesktopReconnectNode() {
    try {
      if (window.chrome && window.chrome.webview && typeof window.chrome.webview.postMessage === "function") {
        window.chrome.webview.postMessage("reconnect-node");
      }
    } catch {}
    try {
      if (window.webkit && window.webkit.messageHandlers && window.webkit.messageHandlers.agentHubTheme) {
        window.webkit.messageHandlers.agentHubTheme.postMessage("reconnect-node");
      }
    } catch {}
  }

  function applySingleNodeStatus(nodeStatus) {
    if (!nodeStatus || !nodeStatus.id) return;
    const idx = state.nodes.findIndex((n) => n.id === nodeStatus.id);
    if (idx >= 0) {
      state.nodes[idx] = nodeStatus;
    } else {
      state.nodes.push(nodeStatus);
    }
    renderNodeStatusBar();
    renderTopContext();
    renderSessions();
  }

  function scheduleFastNodePoll(nodeId, durationMs = 12000) {
    const deadline = Date.now() + durationMs;
    if (deadline > nodeRecoverState.pollDeadline) {
      nodeRecoverState.pollDeadline = deadline;
    }
    if (nodeRecoverState.pollTimer) return;
    nodeRecoverState.pollTimer = setInterval(async () => {
      if (!state.authenticated || Date.now() > nodeRecoverState.pollDeadline) {
        clearInterval(nodeRecoverState.pollTimer);
        nodeRecoverState.pollTimer = null;
        renderTopContext();
        return;
      }
      await loadNodes();
      const target = findNode(nodeId);
      if (target && target.online) {
        clearInterval(nodeRecoverState.pollTimer);
        nodeRecoverState.pollTimer = null;
        nodeRecoverState.pollDeadline = 0;
        renderTopContext();
      }
    }, 2000);
  }

  async function triggerNodeRecover(nodeId, { manual = false, bypassCooldown = false, waitAfterEvictMs = 0 } = {}) {
    if (!nodeId || !state.authenticated) return null;
    if (nodeRecoverState.inFlight.has(nodeId)) {
      return nodeRecoverState.inFlight.get(nodeId);
    }
    const now = Date.now();
    if (!manual && !bypassCooldown) {
      const last = nodeRecoverState.lastAutoAt.get(nodeId) || 0;
      if (now - last < 20000) return null;
      nodeRecoverState.lastAutoAt.set(nodeId, now);
    }
    const task = (async () => {
      renderTopContext();
      try {
        const res = await api(`/hub/api/nodes/${encodeURIComponent(nodeId)}/recover`, {
          method: "POST",
          timeoutMs: 8000,
        });
        if (res && res.node) {
          applySingleNodeStatus(res.node);
        }
        if (res?.reason === "partial_online") {
          if (manual) showToast(res.node?.rdpOnline ? "远控可用，工具通道暂未恢复" : res.online ? "工具可用，远控暂未恢复" : "两个通道状态不一致，暂不重置连接", "info");
          scheduleFastNodePoll(nodeId, 12000);
          return res;
        }
        if (res && res.online) {
          if (manual) showToast(`${res.node?.name || nodeId} 已恢复在线`, "success");
          return res;
        }
        // 已释放的隧道交由桌面端守护进程重连，避免再次断开刚恢复的连接。
        const reconnectLocal = res?.reason === "tunnel_not_connected" && !res?.node?.rdpOnline && isNativeLocalClientNode(nodeId);
        if (reconnectLocal) {
          notifyDesktopReconnectNode();
        }
        if (waitAfterEvictMs > 0) {
          await new Promise((resolve) => setTimeout(resolve, waitAfterEvictMs));
          await loadNodes();
          const fresh = findNode(nodeId);
          if (fresh && fresh.online) {
            return { ...res, online: true, node: fresh };
          }
        }
        scheduleFastNodePoll(nodeId, 12000);
        if (manual) {
          if (res && res.evicted) {
            showToast("已释放旧的僵死隧道，正在等待新隧道自动重连…", "info");
          } else if (reconnectLocal) {
            showToast("已通知本机桌面端仅重连 SSH 隧道（不中断 Chrome），请稍候…", "info");
          } else {
            showToast(`${res?.node?.name || nodeId} 隧道仍未连接（${res?.node?.statusText || "离线"}）`, "error");
          }
        }
        return res;
      } catch (err) {
        if (manual) showToast(err.message || "触发节点重连失败", "error");
        return null;
      } finally {
        nodeRecoverState.inFlight.delete(nodeId);
        renderTopContext();
      }
    })();
    nodeRecoverState.inFlight.set(nodeId, task);
    return task;
  }

  function compactNodeLabel(node) {
    if (!node) return "设备";
    if (isLocalClientNode(node.id)) return "本地电脑";
    const raw = (node.name && String(node.name).trim()) || (node.id === "cloud" ? "云端" : node.id);
    return raw.length > 10 ? raw.slice(0, 9) + "…" : raw;
  }

  function renderTopContext() {
    const node = findNode(activeNodeId());
    const isMobile = window.innerWidth <= 768;
    const rdpTarget = resolveDefaultRdpTarget();
    const rdpNodes = getRemoteControlNodes();
    const rdpOpenBtn = $("rdp-open-btn");
    const rdpSelectBtn = $("rdp-target-select");
    if (rdpTarget) {
      $("rdp-target-label").textContent = "远控 " + compactNodeLabel(rdpTarget);
      const targetHint = "远控 " + (rdpTarget.name || rdpTarget.id);
      rdpOpenBtn.title = targetHint;
      rdpOpenBtn.setAttribute("aria-label", targetHint);
      rdpOpenBtn.disabled = false;
    } else if (rdpNodes.length) {
      $("rdp-target-label").textContent = "选设备";
      rdpOpenBtn.title = "选择要远控的电脑";
      rdpOpenBtn.setAttribute("aria-label", rdpOpenBtn.title);
      rdpOpenBtn.disabled = false;
    } else {
      $("rdp-target-label").textContent = "无设备";
      rdpOpenBtn.title = "当前没有其他可远控电脑";
      rdpOpenBtn.setAttribute("aria-label", "当前没有其他可远控电脑");
      rdpOpenBtn.disabled = true;
    }
    if (rdpSelectBtn) {
      // 只有 1 台可远控电脑时仍保留菜单入口，若 0 台则禁用
      rdpSelectBtn.disabled = rdpNodes.length === 0;
    }
    const sess = currentSession();
    const mobileTitle = $("mobile-topbar-title");
    $("chat-index-btn").disabled = !state.currentSessionId;
    if (mobileTitle) {
      const rawTitle = (sess && sess.title) ? sess.title : "Link";
      const autoList = sess ? (state.activeAutomationBySession.get(sess.id) || []) : [];
      if (autoList.length) {
        const autoTip = `已激活定时自动化：${autoList.map((a) => `${a.name}${a.nextRunAt ? `（下次 ${formatAutoClockNext(a.nextRunAt)}）` : ""}`).join("；")}`;
        const cleanTitle = String(rawTitle).replace(/^⏰\s+/, "");
        mobileTitle.innerHTML = `<span class="session-auto-clock" title="${esc(autoTip)}" aria-label="已激活定时自动化">${CLOCK_MINI_SVG}</span><span class="topbar-title-text">${esc(cleanTitle)}</span>`;
        mobileTitle.title = `${cleanTitle} · ${autoTip}`;
      } else {
        mobileTitle.textContent = rawTitle;
        mobileTitle.title = rawTitle;
      }
    }
    const dot = $("pill-node-dot");
    dot.className = "dot " + (node.online ? "online" : "offline");
    const baseNodeName = node.name || node.id;
    const pillNodeLabel = isLocalClientNode(node.id)
      ? "本地电脑"
      : (isMobile ? compactNodeLabel(node) : baseNodeName);
    $("pill-node-text").textContent = pillNodeLabel;
    $("pill-node").title = isLocalClientNode(node.id)
      ? `本地电脑 · ${baseNodeName}（点击切换目标设备）`
      : `${baseNodeName}（点击切换目标设备）`;

    const dir = activeProjectDir();
    $("pill-dir-text").textContent = dir ? shortDir(dir) : "选择项目目录";
    $("pill-dir").title = dir || "点击浏览目标电脑上的项目文件夹";

    const m = activeModel();
    const { family, effort } = findModelFamilyAndEffort(m);
    if (family) {
      $("pill-model-text").textContent = (isMobile && effort)
        ? `${family.name} · ${EFFORT_LABELS[effort] || effort}`
        : family.name;
      const effortWrap = $("effort-pill-wrap");
      const effortBtn = $("pill-effort");
      const hasEfforts = family.variants.some((v) => Boolean(v.effort));
      if (effortWrap && effortBtn) {
        if (isMobile) {
          effortWrap.classList.add("hidden");
        } else {
          effortWrap.classList.remove("hidden");
          if (hasEfforts) {
            $("pill-effort-text").textContent = `思考：${EFFORT_LABELS[effort] || effort}`;
            effortBtn.title = "点击切换当前模型思考深度";
          } else {
            $("pill-effort-text").textContent = "思考：固定";
            effortBtn.title = "CLI 模式下 Orchestrator 思考深度为固定预设，暂不支持单独调节";
          }
        }
      }
    } else {
      $("pill-model-text").textContent = m.id || "加载模型...";
      if ($("effort-pill-wrap")) $("effort-pill-wrap").classList.add("hidden");
    }

    const banner = $("banner-notice");
    if (node.hasLocalMcp && !node.online) {
      const isSelfLocal = Boolean(LOCAL_CLIENT_NODE_ID && node.id === LOCAL_CLIENT_NODE_ID);
      const recovering = nodeRecoverState.inFlight.has(node.id) || Boolean(nodeRecoverState.pollTimer && Date.now() <= nodeRecoverState.pollDeadline);
      if (isSelfLocal && !recovering) {
        triggerNodeRecover(node.id, { manual: false });
      }
      const msgText = isSelfLocal
        ? (recovering
          ? `本机 (${node.name}) 桌面客户端在线，远程控制隧道正在自动释放旧连接并重连…`
          : `本机 (${node.name}) 远程控制隧道暂未接通（${node.statusText}），可点击右侧立即重连。`)
        : `当前会话绑定的 ${node.name} 已离线（${node.statusText}），对话历史仍完整保留，无法远程执行该电脑本地操作。`;
      const btnLabel = recovering ? "重连中…" : (isSelfLocal ? "立即重连" : "重试/释放旧隧道");
      banner.innerHTML = `<span>${esc(msgText)}</span><button type="button" class="banner-action-btn" data-recover-node="${esc(node.id)}"${recovering ? " disabled" : ""}>${esc(btnLabel)}</button>`;
      banner.classList.remove("hidden");
    } else {
      banner.classList.add("hidden");
      banner.innerHTML = "";
    }
    window.dispatchEvent(new CustomEvent("meshpilot:session-ui-sync"));
  }

  function renderNodeStatusBar() {
    const bar = $("node-status-bar");
    const remoteNodes = state.nodes.filter((n) => n.hasLocalMcp || n.supportsRdp);
    bar.innerHTML = remoteNodes
      .map((n) => {
        const isSelf = isLocalClientNode(n.id);
        const label = isSelf ? "本机" : compactNodeLabel(n);
        const tip = isSelf
          ? `本地电脑 (${n.name || n.id}) · ${n.statusText}（点击管理设备或改名）`
          : `${n.name || n.id} · ${n.statusText}（点击管理设备或改名）`;
        return `<span class="node-mini" title="${esc(tip)}"><span class="dot ${n.online ? "online" : "offline"}"></span>${esc(label)}</span>`;
      })
      .join("");
  }

  function rawNodeName(nodeId) {
    const n = findNode(nodeId);
    if (n && n.name && n.name !== nodeId) return n.name;
    if (nodeId === "cloud") return "腾讯云";
    return nodeId || "设备";
  }

  function nodeDisplayName(nodeId) {
    const base = rawNodeName(nodeId);
    if (isLocalClientNode(nodeId)) {
      return `本地电脑 (${base})`;
    }
    return base;
  }

  function ensureSessionGroupExpanded(id) {
    const s = state.sessions.find((x) => x.id === id);
    if (!s) return;
    if (s.archived) {
      state.showArchived = true;
      return;
    }
    const nodeId = sessionHomeNode(s);
    const projKey = `proj:${nodeId}|${sessionHomeDir(s)}`;
    state.collapsedNodes.delete(`node:${nodeId}`);
    state.expandedProjs.keys.add(projKey);
    state.expandedProjs.init = true;
    saveTreePrefs();
  }

  const CLOCK_MINI_SVG = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9"/><polyline points="12 7 12 12 15.5 14"/></svg>';

  function formatAutoClockNext(ms) {
    if (!ms) return "";
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return "";
    const p = (n) => String(n).padStart(2, "0");
    return `${p(d.getHours())}:${p(d.getMinutes())}`;
  }

  function markBusyWatch(sessionID, busy, outcome = "") {
    if (!sessionID) return;
    if (busy) {
      state.busyWatch.set(sessionID, { done: false, outcome: "", doneAt: 0 });
      return;
    }
    const prev = state.busyWatch.get(sessionID);
    if (!prev) return;
    if (!prev.done) {
      state.busyWatch.set(sessionID, {
        done: true,
        outcome: outcome || prev.outcome || "succeeded",
        doneAt: Date.now(),
      });
    } else if (outcome) {
      prev.outcome = outcome;
    }
    // 最多保留最近 20 条已结束记录，避免长时间驻留无限累积
    const doneEntries = [...state.busyWatch.entries()].filter(([, v]) => v.done);
    if (doneEntries.length > 20) {
      doneEntries.sort((a, b) => (a[1].doneAt || 0) - (b[1].doneAt || 0));
      for (let i = 0; i < doneEntries.length - 20; i++) {
        state.busyWatch.delete(doneEntries[i][0]);
      }
    }
  }

  function renderSessionItem(s, busyDoneInfo = null) {
    const active = s.id === state.currentSessionId ? "active" : "";
    const busyCls = s.busy ? "is-busy" : (busyDoneInfo ? `is-busy-done is-${busyDoneInfo.cls}` : "");
    const archCls = s.archived ? "is-archived" : "";
    const relTm = s.busy ? "运行中" : (busyDoneInfo ? busyDoneInfo.label : formatRelativeTime(s.updatedAt));
    const fullTm = formatTime(s.updatedAt);
    const hasDraft = state.drafts.has(s.id) && s.id !== state.currentSessionId;
    const draftTag = hasDraft ? `<span class="session-draft-tag">草稿</span>` : "";
    const statusDot = s.busy
      ? `<span class="session-busy-dot" title="后台运行中"></span>`
      : (busyDoneInfo
        ? `<span class="session-done-dot ${busyDoneInfo.cls}" title="${esc(busyDoneInfo.label)}"></span>`
        : (state.unreadDoneSessions.has(s.id) ? `<span class="session-unread-dot" title="有新回复"></span>` : ""));
    const autoList = state.activeAutomationBySession.get(s.id) || [];
    const autoTip = autoList.length
      ? `已激活定时自动化：${autoList.map((a) => `${a.name}${a.nextRunAt ? `（下次 ${formatAutoClockNext(a.nextRunAt)}）` : ""}`).join("；")}`
      : "";
    const autoClockHtml = autoList.length
      ? `<span class="session-auto-clock" title="${esc(autoTip)}" aria-label="已激活定时自动化">${CLOCK_MINI_SVG}</span>`
      : "";
    // 已有实时时钟徽章时隐藏历史遗留的「⏰ 」标题前缀，避免双时钟重复显示
    const displayTitle = autoList.length ? String(s.title || "").replace(/^⏰\s+/, "") : s.title;
    const projHint = s.archived ? `${nodeDisplayName(s.nodeId || "mac")}${s.projectDir ? " · " + shortDir(s.projectDir) : ""}` : "";
    const tip = [displayTitle, autoTip, projHint, fullTm].filter(Boolean).join(" · ");
    const opsHtml = s.archived
      ? `
          <button class="session-op-btn" type="button" data-op="unarchive" title="取消归档">${RESTORE_SVG}</button>
          <button class="session-op-btn danger" type="button" data-op="delete" title="永久删除">${CLOSE_MINI_SVG}</button>
        `
      : `
          <button class="session-op-btn ai-title" type="button" data-op="auto-title" title="AI 根据对话内容智能命名">${SPARKLE_SVG}</button>
          <button class="session-op-btn" type="button" data-op="rename" title="手动重命名">${EDIT_SVG}</button>
          <button class="session-op-btn" type="button" data-op="archive" title="归档对话">${CLOSE_MINI_SVG}</button>
        `;
    return `
      <div class="session-item tree-session ${active} ${busyCls} ${archCls}" data-id="${esc(s.id)}" draggable="${s.archived ? "false" : "true"}" title="${esc(tip)}">
        <div class="session-main">
          ${statusDot}
          ${autoClockHtml}
          <span class="session-title">${esc(displayTitle)}</span>
          ${draftTag}
        </div>
        <span class="session-time">${esc(relTm)}</span>
        <div class="session-ops">${opsHtml}</div>
      </div>
    `;
  }

  function renderSessions() {
    workView.refresh();
    const terms = $("session-search").value.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const el = $("session-list");
    const activeSessions = state.sessions.filter((s) => !s.archived);
    const views = [
      ["projects", "项目"], ["recent", "最近"],
      ["busy", "运行", activeSessions.filter((s) => s.busy).length],
      ["drafts", "草稿", state.sessions.filter((s) => state.drafts.has(s.id)).length],
    ];
    const view = state.sessionView;
    const buttons = views.map(([key, label, count]) =>
      `<button type="button" data-session-view="${key}" aria-pressed="${view === key}">${label}${count ? ` <b>${count}</b>` : ""}</button>`
    ).join("");
    const strip = $("session-views");
    if (strip._buttons !== buttons) { strip.innerHTML = buttons; strip._buttons = buttons; }
    if (terms.length || view !== "projects") {
      const projectNames = new Map(state.favorites.map((f) => [`${f.nodeId || "mac"}|${f.projectDir}`, f.label]));
      const results = state.sessions.filter((s) => {
        if (view === "busy") {
          if (s.archived) return false;
          if (!s.busy && !state.busyWatch.has(s.id)) return false;
        }
        if (view === "drafts" && !state.drafts.has(s.id)) return false;
        if (!terms.length && view === "recent" && s.archived) return false;
        const haystack = [s.title, s.nodeId, nodeDisplayName(s.nodeId), s.projectDir, sessionHomeDir(s),
          projectNames.get(`${sessionHomeNode(s)}|${sessionHomeDir(s)}`),
          s.model?.providerID, s.model?.id, s.archived ? "已归档" : ""].join(" ").toLowerCase();
        return terms.every((term) => haystack.includes(term));
      }).sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0));

      const renderHitRow = (s, busyDoneInfo = null) => {
        const meta = [s.archived ? "已归档" : "", nodeDisplayName(s.nodeId), shortDir(s.projectDir || ""), s.model?.providerID === "codex" ? "Codex" : ""].filter(Boolean).join(" · ");
        return `<div class="session-hit">${renderSessionItem(s, busyDoneInfo)}<div class="session-hit-meta" data-jump="${esc(s.id)}">${esc(meta)}</div></div>`;
      };

      let html = "";
      if (view === "busy" && results.length) {
        const runningList = results.filter((s) => s.busy);
        const finishedList = results.filter((s) => !s.busy).sort((a, b) => {
          const da = state.busyWatch.get(a.id)?.doneAt || a.updatedAt || 0;
          const db = state.busyWatch.get(b.id)?.doneAt || b.updatedAt || 0;
          return db - da;
        });
        const doneLabel = (s) => {
          const oc = state.busyWatch.get(s.id)?.outcome || s.outcome || "succeeded";
          if (oc === "failed") return { cls: "failed", label: "执行失败" };
          if (oc === "interrupted") return { cls: "interrupted", label: "已中止" };
          return { cls: "done", label: "已完成" };
        };
        const parts = [];
        if (runningList.length) {
          parts.push(runningList.map((s) => renderHitRow(s)).join(""));
        }
        if (finishedList.length) {
          parts.push(
            `<div class="busy-section-head"><span>已结束 (${finishedList.length})</span><button type="button" class="busy-clear-btn" data-busy-clear="1">清空</button></div>` +
            finishedList.map((s) => renderHitRow(s, doneLabel(s))).join("")
          );
        }
        html = parts.join("");
      } else {
        html = results.map((s) => renderHitRow(s)).join("");
      }
      if (!html) {
        html = `<p class="session-no-hit">${terms.length ? "没有匹配的会话" : view === "busy" ? "没有运行中的任务" : view === "drafts" ? "没有未发送的草稿" : "暂无会话"}</p>`;
      }
      if (el._lastHtml !== html) { el.innerHTML = html; el._lastHtml = html; }
      window.dispatchEvent(new CustomEvent("meshpilot:session-ui-sync"));
      return;
    }
    renderProjectTree(activeSessions, el);
    window.dispatchEvent(new CustomEvent("meshpilot:session-ui-sync"));
  }

  function renderProjectTree(activeSessions, el) {
    const treeSessions = activeSessions.filter((s) => !state.assistantPrimarySessionIds.has(s.id));
    const archivedSessions = state.sessions.filter((s) => Boolean(s.archived));

    const configuredOrder = state.nodes.length
      ? state.nodes.map((n) => n.id)
      : ["mac", "win", "cloud"];
    const nodeSet = new Set(configuredOrder);
    treeSessions.forEach((s) => nodeSet.add(sessionHomeNode(s)));
    state.favorites.forEach((f) => nodeSet.add(f.nodeId || "mac"));
    const nodeIds = [...configuredOrder, ...[...nodeSet].filter((id) => !configuredOrder.includes(id))];

    const sections = [];
    let autoExpandedAny = false;
    for (const nodeId of nodeIds) {
      const nodeSessions = treeSessions.filter((s) => sessionHomeNode(s) === nodeId);
      const nodeFavs = state.favorites.filter((f) => (f.nodeId || "mac") === nodeId);
      const cfgNode = state.nodes.find((n) => n.id === nodeId);
      const isRemoteDevice = Boolean(cfgNode && (cfgNode.hasLocalMcp || cfgNode.supportsRdp));
      if (!isRemoteDevice && nodeSessions.length === 0 && nodeFavs.length === 0) {
        continue;
      }

      const projMap = new Map();
      const ensureProj = (dir, labelHint) => {
        const key = dir || "";
        if (!projMap.has(key)) {
          projMap.set(key, {
            dir: key,
            label: key ? (labelHint || shortDir(key)) : "通用对话",
            sessions: [],
            isFav: false,
            latestAt: 0,
          });
        } else if (labelHint && key) {
          projMap.get(key).label = labelHint;
        }
        return projMap.get(key);
      };

      for (const f of nodeFavs) {
        const g = ensureProj(f.projectDir, f.label);
        g.isFav = true;
      }
      for (const s of nodeSessions) {
        const g = ensureProj(sessionHomeDir(s), "");
        g.sessions.push(s);
        if ((s.updatedAt || 0) > g.latestAt) {
          g.latestAt = s.updatedAt || 0;
        }
      }

      const projects = [...projMap.values()];

      const customOrder = Array.isArray(state.projOrder[nodeId]) ? state.projOrder[nodeId] : [];
      projects.sort((a, b) => {
        if ((a.dir === "") !== (b.dir === "")) return a.dir === "" ? 1 : -1;
        const ia = customOrder.indexOf(a.dir);
        const ib = customOrder.indexOf(b.dir);
        if (ia >= 0 && ib >= 0 && ia !== ib) return ia - ib;
        if (ia >= 0 !== ib >= 0) return ia >= 0 ? -1 : 1;
        if (b.latestAt !== a.latestAt) return b.latestAt - a.latestAt;
        if (a.isFav !== b.isFav) return a.isFav ? -1 : 1;
        return a.label.localeCompare(b.label, "zh-CN");
      });

      if (!state.expandedProjs.init && state.sessions.length > 0 && projects.length > 0) {
        const firstKey = `proj:${nodeId}|${projects[0].dir}`;
        state.expandedProjs.keys.add(firstKey);
        autoExpandedAny = true;
      }

      const nodeInfo = findNode(nodeId);
      const nodeKey = `node:${nodeId}`;
      const nodeCollapsed = state.collapsedNodes.has(nodeKey);
      const totalCount = projects.reduce((acc, p) => acc + p.sessions.length, 0);

      let projLimit = (state.projLimits[nodeId] || 5);
      if (state.currentSessionId) {
        const curIdx = projects.findIndex((p) => p.sessions.some((s) => s.id === state.currentSessionId));
        if (curIdx >= projLimit) {
          projLimit = curIdx + 1;
        }
      }
      const visibleProjects = projects.slice(0, projLimit);

      let projHtml = visibleProjects.map((p) => {
        const projKey = `proj:${nodeId}|${p.dir}`;
        const hasCurrent = Boolean(state.currentSessionId && p.sessions.some((s) => s.id === state.currentSessionId));
        // 仅按用户的展开/折叠偏好决定（搜索时临时展开），允许折叠包含当前选中对话的项目分组
        const projExpanded = state.expandedProjs.keys.has(projKey);
        const iconSvg = p.dir ? FOLDER_SVG : CHAT_SVG;

        // 每个项目默认展示 5 条对话，按 5 条步进展开/收起
        let sessLimit = (state.sessionLimits[projKey] || 5);
        if (hasCurrent) {
          const sIdx = p.sessions.findIndex((s) => s.id === state.currentSessionId);
          if (sIdx >= sessLimit) {
            sessLimit = sIdx + 1;
          }
        }
        const visibleSessions = p.sessions.slice(0, sessLimit);
        const remSessions = p.sessions.length - visibleSessions.length;

        let sessionsHtml = p.sessions.length
          ? visibleSessions.map(renderSessionItem).join("")
          : `<div class="tree-empty-hint">暂无对话，点右侧新建</div>`;
        if ((remSessions > 0 || sessLimit > 5)) {
          sessionsHtml += `
            <div class="tree-more-row">
              ${remSessions > 0 ? `<button class="tree-more-btn" type="button" data-more-sessions="${esc(projKey)}">展开更多（还有 ${remSessions} 条）</button>` : ""}
              ${sessLimit > 5 ? `<button class="tree-less-btn" type="button" data-less-sessions="${esc(projKey)}">收起</button>` : ""}
            </div>
          `;
        }

        const projBusyCount = p.sessions.filter((s) => s.busy).length;
        const projBusyBadge = projBusyCount > 0
          ? `<span class="tree-busy-badge" title="${projBusyCount} 个对话运行中"><span class="live-bars mini" aria-hidden="true"><i></i><i></i><i></i></span>${projBusyCount}</span>`
          : "";
        const collapsedActiveDot = (hasCurrent && !projExpanded)
          ? `<span class="tree-active-dot" title="当前选中对话在此分组内"></span>`
          : "";
        const canRemoveProj = Boolean(p.dir || p.sessions.length > 0);
        const delProjBtn = canRemoveProj
          ? `<button class="tree-add-btn tree-del-btn" type="button" data-del-proj-node="${esc(nodeId)}" data-del-proj-dir="${esc(p.dir)}" data-del-proj-label="${esc(p.label)}" title="${p.sessions.length ? "归档此项目下全部对话并移除" : "移除此项目收藏"}">${CLOSE_MINI_SVG}</button>`
          : "";

        return `
          <div class="tree-proj" data-proj-node="${esc(nodeId)}" data-proj-dir="${esc(p.dir)}">
            <div class="tree-proj-head ${hasCurrent && !projExpanded ? "has-active-collapsed" : ""}" data-toggle-proj="${esc(projKey)}" draggable="${p.dir ? "true" : "false"}" title="${esc(p.dir || "未绑定项目目录")}">
              <div class="tree-proj-left">
                ${projExpanded ? CHEV_RIGHT_OPEN_SVG : CHEV_RIGHT_SVG}
                ${iconSvg}
                <span class="tree-proj-name">${esc(p.label)}</span>
                ${collapsedActiveDot}
                ${projBusyBadge}
              </div>
              <div class="tree-actions">
                <span class="tree-count">${p.sessions.length}</span>
                ${delProjBtn}
                <button class="tree-add-btn" type="button" data-new-node="${esc(nodeId)}" data-new-dir="${esc(p.dir)}" title="在此项目下新建对话">${PLUS_MINI_SVG}</button>
              </div>
            </div>
            ${projExpanded ? `<div class="tree-sessions">${sessionsHtml}</div>` : ""}
          </div>
        `;
      }).join("") || `<div class="tree-empty-hint">暂无项目对话</div>`;

      const remProjs = projects.length - visibleProjects.length;
      if (remProjs > 0) {
        projHtml += `<div class="tree-more-row"><button class="tree-more-btn" type="button" data-more-projs="${esc(nodeId)}">展开更多项目（还有 ${remProjs} 个）</button></div>`;
      }

      const nodeBusyCount = nodeSessions.filter((s) => s.busy).length;
      const nodeBusyBadge = nodeBusyCount > 0
        ? `<span class="tree-busy-badge" title="${nodeBusyCount} 个对话运行中"><span class="live-bars mini" aria-hidden="true"><i></i><i></i><i></i></span>${nodeBusyCount}</span>`
        : "";
      const nodeHasCurrent = Boolean(state.currentSessionId && nodeSessions.some((s) => s.id === state.currentSessionId));
      const nodeActiveDot = (nodeHasCurrent && nodeCollapsed)
        ? `<span class="tree-active-dot" title="当前选中对话在此设备下"></span>`
        : "";

      sections.push(`
        <div class="tree-node" data-node-id="${esc(nodeId)}">
          <div class="tree-node-head ${nodeHasCurrent && nodeCollapsed ? "has-active-collapsed" : ""}" data-toggle-node="${esc(nodeKey)}">
            <div class="tree-node-left">
              ${nodeCollapsed ? CHEV_RIGHT_SVG : CHEV_RIGHT_OPEN_SVG}
              <span class="dot ${nodeInfo.online ? "online" : "offline"}"></span>
              <span class="tree-node-name">${esc(nodeDisplayName(nodeId))}</span>
              ${nodeActiveDot}
              ${nodeBusyBadge}
            </div>
            <div class="tree-actions">
              <span class="tree-count">${totalCount}</span>
              <button class="tree-add-btn" type="button" data-new-node="${esc(nodeId)}" data-new-dir="" title="在此电脑新建对话">${PLUS_MINI_SVG}</button>
            </div>
          </div>
          ${nodeCollapsed ? "" : `<div class="tree-node-body">${projHtml}</div>`}
        </div>
      `);
    }

    if (autoExpandedAny) {
      state.expandedProjs.init = true;
      saveTreePrefs();
    }

    if (archivedSessions.length > 0) {
      const hasCurrentArchived = Boolean(state.currentSessionId && archivedSessions.some((s) => s.id === state.currentSessionId));
      const archExpanded = state.showArchived;
      const sortedArch = [...archivedSessions].sort((a, b) => (b.archivedAt || b.updatedAt || 0) - (a.archivedAt || a.updatedAt || 0));
      const limit = state.archivedLimit;
      const visibleArch = sortedArch.slice(0, limit);
      const remArch = sortedArch.length - visibleArch.length;
      const archMoreHtml = (remArch > 0)
        ? `<div class="tree-more-row"><button class="tree-more-btn" type="button" data-more-archived="1">展开更多归档（还有 ${remArch} 条）</button></div>`
        : "";
      const archActiveDot = (hasCurrentArchived && !archExpanded)
        ? `<span class="tree-active-dot" title="当前选中对话在已归档中"></span>`
        : "";
      sections.push(`
        <div class="tree-archived-section">
          <div class="tree-archived-head ${hasCurrentArchived && !archExpanded ? "has-active-collapsed" : ""}" data-toggle-archived="1" title="点击展开或收起已归档对话">
            <div class="tree-node-left">
              ${archExpanded ? CHEV_RIGHT_OPEN_SVG : CHEV_RIGHT_SVG}
              ${ARCHIVE_BOX_SVG}
              <span class="tree-node-name">已归档</span>
              ${archActiveDot}
            </div>
            <span class="tree-count">${archivedSessions.length}</span>
          </div>
          ${archExpanded ? `<div class="tree-sessions">${visibleArch.map(renderSessionItem).join("")}${archMoreHtml}</div>` : ""}
        </div>
      `);
    }

    const nextHtml = sections.length
      ? sections.join("")
      : `<div style="padding:18px 8px;text-align:center;color:var(--text-light);font-size:12px;">无匹配对话或项目</div>`;
    if (el._lastHtml !== nextHtml) {
      const prevTop = el.scrollTop;
      el._lastHtml = nextHtml;
      el.innerHTML = nextHtml;
      el.scrollTop = prevTop;
    }
  }

  function renderWelcomeFavorites() {
    const box = $("welcome-favorites");
    if (!state.favorites.length) {
      box.innerHTML = state.nodes
        .filter((n) => n.hasLocalMcp || n.supportsRdp)
        .map((n) => `
          <div class="fav-card" data-quick-node="${esc(n.id)}" data-quick-dir="${esc(n.defaultDir)}">
            <div class="fav-card-title">${esc(n.name || n.id)}（${n.online ? "在线" : "离线"}）</div>
            <div class="fav-card-path">${esc(n.defaultDir || n.id)}</div>
          </div>
        `).join("");
      return;
    }
    box.innerHTML = state.favorites.map((f) => {
      return `
        <div class="fav-card" data-quick-node="${esc(f.nodeId)}" data-quick-dir="${esc(f.projectDir)}">
          <div class="fav-card-title">${esc(nodeDisplayName(f.nodeId))} · ${esc(f.label)}</div>
          <div class="fav-card-path">${esc(f.projectDir)}</div>
        </div>
      `;
    }).join("");
  }

  const MCP_KIND_LABELS = {
    desktop: "文件",
    peekaboo: "桌面",
    gui: "桌面",
    chrome: "Chrome",
  };

  function resolveMcpServerLabel(serverName) {
    const raw = String(serverName || "").trim();
    if (!raw) return "远程工具";
    const m = raw.match(/^([a-z0-9_]+)_(desktop|peekaboo|gui|chrome)$/i);
    if (m) {
      const prefix = m[1].toLowerCase();
      const kind = MCP_KIND_LABELS[m[2].toLowerCase()] || m[2];
      const hit = state.nodes.find((n) => {
        const np = (n.mcpPrefix || n.id || "").toLowerCase().replace(/-/g, "_");
        return np === prefix;
      });
      if (hit && hit.name) return `${hit.name} ${kind}`;
    }
    return raw;
  }

  function shortPathName(p) {
    if (!p) return "";
    const segs = String(p).replace(/\\/g, "/").split("/").filter(Boolean);
    return segs.length ? segs[segs.length - 1] : String(p);
  }

  function parseToolInputObj(raw) {
    if (!raw) return null;
    if (typeof raw === "object") return raw;
    if (typeof raw === "string") {
      try {
        const parsed = JSON.parse(raw);
        return (parsed && typeof parsed === "object") ? parsed : null;
      } catch {
        return null;
      }
    }
    return null;
  }

  function getToolRawName(p) {
    if (!p) return "";
    if (Array.isArray(p.subTools) && p.subTools.length === 1 && p.subTools[0]) {
      return String(p.subTools[0]);
    }
    return String(p.toolName || "");
  }

  function normalizeStepStatus(raw) {
    const s = String(raw || "").trim().toLowerCase();
    if (s === "done" || s === "completed") return "done";
    if (s === "in_progress" || s === "inprogress" || s === "running") return "in_progress";
    if (s === "failed" || s === "error") return "failed";
    if (s === "skipped" || s === "canceled" || s === "cancelled") return "skipped";
    return "pending";
  }

  function extractStepsFromPart(p) {
    if (!p || p.type !== "tool" || p.status === "error") return null;
    const name = getToolRawName(p);
    if (name !== "update_steps" && name !== "update_plan") return null;
    const inp = parseToolInputObj(p.input);
    if (!inp) return null;
    const rawArr = Array.isArray(inp.steps) ? inp.steps : (Array.isArray(inp.plan) ? inp.plan : null);
    if (!rawArr || !rawArr.length) return null;
    const steps = [];
    for (const item of rawArr) {
      if (!item || typeof item !== "object") continue;
      const title = String(item.title || item.step || "").trim();
      if (!title) continue;
      steps.push({ title, status: normalizeStepStatus(item.status) });
    }
    if (!steps.length) return null;
    const explanation = typeof inp.explanation === "string" ? inp.explanation.trim() : "";
    return { steps, explanation, toolId: p.toolId || "" };
  }

  function extractPlanSummary(planText) {
    const lines = String(planText || "").split(/\r?\n/);
    for (const rawLine of lines) {
      const cleaned = rawLine
        .replace(/^\s*#{1,6}\s*/, "")
        .replace(/^\s*[-*+>]\s*/, "")
        .replace(/^\s*\d+[.)、]\s*/, "")
        .replace(/\*\*(.*?)\*\*/g, "$1")
        .replace(/`([^`]+)`/g, "$1")
        .trim();
      if (cleaned) return cleaned.slice(0, 68);
    }
    return "查看完整执行方案";
  }

  function extractPlanFromPart(p) {
    if (!p || p.type !== "tool" || p.status === "error") return null;
    const name = getToolRawName(p);
    if (name !== "exit_plan_mode") return null;
    const cacheKey = `${state.currentSessionId || ""}:${p.toolId || ""}`;
    const cached = p.toolId ? state.toolDetailsCache.get(cacheKey) : null;
    const inp = parseToolInputObj(cached && cached.input ? cached.input : p.input);
    if (!inp || typeof inp.plan !== "string" || !inp.plan.trim()) return null;
    const plan = inp.plan.trim();
    return {
      toolId: p.toolId || "",
      plan,
      summary: extractPlanSummary(plan),
      detailOmitted: Boolean(p.detailOmitted && !cached),
    };
  }

  function renderStepsCard(msgId, snapshot, isLiveTurn) {
    if (!snapshot || !snapshot.steps || !snapshot.steps.length) return "";
    const steps = snapshot.steps;
    const total = steps.length;
    const doneCount = steps.filter((s) => s.status === "done").length;
    const failedCount = steps.filter((s) => s.status === "failed").length;
    const activeSteps = steps.filter((s) => s.status === "in_progress");
    const allDone = doneCount === total;
    const hasRunning = isLiveTurn && activeSteps.length > 0;
    const pct = Math.round((doneCount / total) * 100);

    const cardKey = `steps:${msgId}`;
    const collapsed = state.workToggleOverrides.has(cardKey)
      ? state.workToggleOverrides.get(cardKey)
      : false;

    let pillCls = "neutral";
    let pillText = `${doneCount}/${total} 已完成`;
    if (failedCount > 0) {
      pillCls = "err";
      pillText = `异常 · ${doneCount}/${total}`;
    } else if (allDone) {
      pillCls = "done";
      pillText = `${total}/${total} 全部完成`;
    } else if (hasRunning) {
      pillCls = "live";
      pillText = `进行中 · ${doneCount}/${total}`;
    }

    const headSub = activeSteps.length > 0
      ? activeSteps.map((s) => s.title).join(" / ")
      : (snapshot.explanation || (allDone ? "所有规划节点已完成" : ""));

    const nodesHtml = collapsed ? "" : steps.map((s, idx) => {
      const st = s.status;
      let badgeHtml = `${idx + 1}`;
      let tagHtml = "";
      if (st === "done") {
        badgeHtml = "✓";
      } else if (st === "in_progress") {
        badgeHtml = isLiveTurn ? `<span class="step-node-pulse"></span>` : `${idx + 1}`;
        tagHtml = `<span class="agent-step-tag live">${isLiveTurn ? "进行中" : "已停在此步"}</span>`;
      } else if (st === "failed") {
        badgeHtml = "✕";
        tagHtml = `<span class="agent-step-tag err">失败</span>`;
      } else if (st === "skipped") {
        badgeHtml = "–";
        tagHtml = `<span class="agent-step-tag muted">已跳过</span>`;
      }
      return `
        <div class="agent-step-node st-${esc(st)}${isLiveTurn && st === "in_progress" ? " is-live" : ""}">
          <span class="agent-step-badge" aria-hidden="true">${badgeHtml}</span>
          <div class="agent-step-content">
            <span class="agent-step-title">${esc(s.title)}</span>
            ${tagHtml}
          </div>
        </div>
      `;
    }).join("");

    const headDotHtml = hasRunning
      ? `<span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span>`
      : `<span class="agent-steps-dot ${allDone ? "done" : failedCount > 0 ? "err" : ""}"></span>`;

    return `
      <div class="agent-steps-card ${collapsed ? "collapsed" : ""} ${allDone ? "is-all-done" : ""}">
        <div class="agent-steps-head" data-toggle-steps-card="${esc(cardKey)}">
          <div class="agent-steps-head-left">
            ${headDotHtml}
            <span class="agent-steps-title">执行节点</span>
            ${collapsed && headSub ? `<span class="agent-steps-sub" title="${esc(headSub)}">${esc(headSub)}</span>` : ""}
          </div>
          <div class="agent-steps-head-right">
            <span class="agent-steps-pill ${pillCls}">${esc(pillText)}</span>
            ${WORK_CHEV_SVG}
          </div>
        </div>
        <div class="agent-steps-progress" aria-hidden="true">
          <i class="${hasRunning ? "is-live" : allDone ? "is-done" : failedCount > 0 ? "is-err" : ""}" style="width:${pct}%"></i>
        </div>
        <div class="agent-steps-body-wrap">
          <div class="agent-steps-body-inner">
            ${snapshot.explanation && !collapsed ? `<div class="agent-steps-note">${esc(snapshot.explanation)}</div>` : ""}
            <div class="agent-steps-list">${nodesHtml}</div>
          </div>
        </div>
      </div>
    `;
  }

  function renderPlanCard(msgId, planItem, idx, defaultExpanded) {
    if (!planItem || !planItem.plan) return "";
    const planKey = `plan:${msgId}:${idx}`;
    const collapsed = state.workToggleOverrides.has(planKey)
      ? state.workToggleOverrides.get(planKey)
      : !defaultExpanded;
    const bodyHtml = collapsed ? "" : `<div class="agent-plan-md md-body">${renderMarkdown(planItem.plan)}</div>`;
    return `
      <div class="agent-plan-card ${collapsed ? "collapsed" : ""}">
        <div class="agent-plan-head" data-toggle-plan-card="${esc(planKey)}" data-tool-id="${esc(planItem.toolId || "")}" data-omitted="${planItem.detailOmitted ? "1" : ""}">
          <div class="agent-plan-head-left">
            <span class="agent-plan-badge">执行方案</span>
            <span class="agent-plan-summary" title="${esc(planItem.summary)}">${esc(planItem.summary)}</span>
          </div>
          <div class="agent-plan-head-right">
            <span class="agent-plan-toggle-hint">${collapsed ? "展开" : "收起"}</span>
            ${WORK_CHEV_SVG}
          </div>
        </div>
        <div class="agent-plan-body-wrap">
          <div class="agent-plan-body-inner">${bodyHtml}</div>
        </div>
      </div>
    `;
  }

  function formatToolStep(p) {
    const rawName = (p.subTools && p.subTools.length) ? p.subTools.join(", ") : (p.toolName || "工具调用");
    let inp = parseToolInputObj(p.input);
    if ((rawName === "update_steps" || rawName === "update_plan") && inp) {
      const snap = extractStepsFromPart(p);
      if (snap) {
        const done = snap.steps.filter((s) => s.status === "done").length;
        const active = snap.steps.find((s) => s.status === "in_progress");
        const target = active ? `${done}/${snap.steps.length} · ${active.title}` : `${done}/${snap.steps.length} 完成`;
        return { verb: "更新执行步骤", target, dim: true };
      }
      return { verb: "更新执行步骤", target: "", dim: true };
    }
    if (rawName === "exit_plan_mode") {
      const target = (inp && typeof inp.plan === "string") ? extractPlanSummary(inp.plan) : "";
      return { verb: "提交执行方案", target, dim: false };
    }
    if (rawName === "enter_plan_mode") {
      return { verb: "进入规划模式", target: "", dim: true };
    }
    if (rawName === "invoke_subagent" && inp && typeof inp === "object") {
      const role = String(inp.Role || inp.TypeName || "子智能体").trim();
      const brief = String(inp.Prompt || "").replace(/\s+/g, " ").trim().slice(0, 76);
      return { verb: `🤖 子智能体 · ${role}`, target: brief, dim: false, subagent: true };
    }
    if (rawName === "define_subagent" && inp && typeof inp === "object") {
      return { verb: "🤖 定义子智能体", target: String(inp.Name || inp.Description || "").slice(0, 64), dim: true, subagent: true };
    }
    if (rawName === "send_message" && inp && typeof inp === "object") {
      return { verb: "💬 协同子智能体", target: String(inp.Message || "").replace(/\s+/g, " ").slice(0, 72), dim: false, subagent: true };
    }
    if (rawName === "manage_subagents" && inp && typeof inp === "object") {
      return { verb: "🤖 管理子智能体", target: String(inp.Action || ""), dim: true, subagent: true };
    }
    if (rawName === "call_mcp_tool" && inp && typeof inp === "object") {
      const srv = resolveMcpServerLabel(inp.ServerName);
      const tn = inp.ToolName || "调用";
      const args = (inp.Arguments && typeof inp.Arguments === "object") ? inp.Arguments : {};
      const argVal = args.path || args.Path || args.CommandLine || args.command || args.url || args.app || args.window_id || args.query || "";
      const target = argVal ? String(argVal).slice(0, 76) : "";
      return { verb: `${srv} · ${tn}`, target, dim: false };
    }
    if ((rawName === "read_file" || rawName === "view_file") && inp && typeof inp === "object") {
      const fp = inp.Path || inp.AbsolutePath || inp.path || "";
      if (String(fp).includes("/mcp/")) {
        return { verb: "加载工具定义", target: shortPathName(fp), dim: true };
      }
      return { verb: "读取文件", target: shortPathName(fp) || fp, dim: false };
    }
    if ((rawName === "write_file" || rawName === "write_to_file" || rawName === "edit_file" || rawName === "replace_file_content" || rawName === "multi_replace_file_content") && inp && typeof inp === "object") {
      const fp = inp.Path || inp.TargetFile || inp.file_path || "";
      return { verb: "编辑文件", target: shortPathName(fp) || fp, dim: false };
    }
    if (rawName === "run_command" && inp && typeof inp === "object") {
      const cmd = inp.CommandLine || "";
      return { verb: "执行命令", target: String(cmd).slice(0, 72), dim: false };
    }
    if ((rawName === "list_dir" || rawName === "find_by_name" || rawName === "grep_search") && inp && typeof inp === "object") {
      const target = inp.DirectoryPath || inp.SearchDirectory || inp.Query || inp.Pattern || "";
      return { verb: rawName, target: String(target).slice(0, 72), dim: false };
    }
    return { verb: rawName, target: "", dim: false };
  }

  // 贴底判定阈值收紧到 24px，避免用户刚往上轻滚就被下一帧流式输出拉回底部
  let lastChatScrollTop = 0;
  let programmaticScroll = false;
  let chatScrollTouchStartY = 0;

  function distanceFromBottom(sc) {
    if (!sc) return 0;
    return sc.scrollHeight - sc.scrollTop - sc.clientHeight;
  }

  function isNearBottom(sc) {
    if (!sc) return true;
    return distanceFromBottom(sc) <= 24;
  }

  function updateScrollBottomBtn() {
    const sc = $("chat-scroll");
    const btn = $("scroll-bottom-btn");
    if (!sc || !btn) return;
    const hasChat = Boolean(state.currentSessionId && state.messages.length);
    const farFromBottom = distanceFromBottom(sc) > 120;
    if (hasChat && !farFromBottom && currentSession()?.unreadResult) workView.visit();
    const show = hasChat && farFromBottom;
    btn.classList.toggle("visible", show);
    btn.setAttribute("aria-hidden", show ? "false" : "true");
  }

  function scrollChatToBottom() {
    const sc = $("chat-scroll");
    if (!sc) return;
    programmaticScroll = true;
    sc.scrollTop = sc.scrollHeight;
    lastChatScrollTop = sc.scrollTop;
    state.autoScrollLocked = true;
    updateScrollBottomBtn();
    requestAnimationFrame(() => {
      programmaticScroll = false;
    });
  }

  function scheduleRenderMessages(scrollMode = "auto", patchMsgId = null) {
    if (scrollMode === "force") {
      state.renderScrollMode = "force";
      state.streamingPatchId = null;
    } else if (scrollMode === "auto" && state.renderScrollMode !== "force") {
      state.renderScrollMode = "auto";
    }
    if (patchMsgId && state.renderScrollMode !== "force") {
      if (!state.streamingPatchId) {
        state.streamingPatchId = patchMsgId;
      } else if (state.streamingPatchId !== patchMsgId) {
        state.streamingPatchId = null;
      }
    } else if (!patchMsgId) {
      state.streamingPatchId = null;
    }

    if (state.renderRaf) return;
    state.renderRaf = requestAnimationFrame(() => {
      state.renderRaf = 0;
      const mode = state.renderScrollMode;
      const patchId = state.streamingPatchId;
      state.renderScrollMode = "none";
      state.streamingPatchId = null;

      if (patchId && patchStreamingMessage(patchId, mode)) {
        return;
      }
      renderMessages(mode);
    });
  }

  function isWorkCollapsed(workKey, active, shouldCollapseByDefault) {
    if (state.workToggleOverrides.has(workKey)) {
      return state.workToggleOverrides.get(workKey);
    }
    return !active && shouldCollapseByDefault;
  }

  function renderWorkSection(workKey, msgId, workParts, isLiveTurn, hasLaterBlock, isTrailingWork) {
    if (!workParts.length) return "";
    const runningPart = [...workParts].reverse().find((p) => p.type === "tool" && p.status === "running");
    const toolCount = workParts.filter((p) => p.type === "tool").length;
    const active = isLiveTurn && (Boolean(runningPart) || isTrailingWork);
    const collapsed = isWorkCollapsed(workKey, active, hasLaterBlock || !isLiveTurn);

    const ls = active ? getMainLiveState() : null;
    let titleText = active ? (runningPart ? "Working" : "Thinking") : (toolCount > 0 ? `Worked · ${toolCount} 步` : "Thought");
    let subHint = "";
    let titleCls = active ? "shimmer" : "";
    let subCls = "work-sub";
    let subAttrs = "";
    if (runningPart) {
      const info = formatToolStep(runningPart);
      if (ls && (ls.kind === "tool" || ls.kind === "workflow" || ls.kind === "schedule")) {
        titleText = ls.title || "Working";
      }
      subHint = active ? formatRunningStepSub(info.verb, info.target, ls) : (info.target ? `${info.verb} ${info.target}` : info.verb);
      if (active) {
        subAttrs = ` data-live-step-verb="${esc(info.verb)}" data-live-step-target="${esc(info.target || "")}"`;
      }
    } else if (active) {
      const disp = formatLiveStateDisplay(ls, "正在深度思考...");
      titleText = disp.title;
      subHint = disp.sub;
      titleCls = "shimmer tail-live-title";
      subCls = "work-sub pending-phase-text";
      subAttrs = ` data-default-phase="正在深度思考..."`;
    }

    // 折叠状态下不生成任何步骤与大详情 DOM，消除数百个隐藏大节点造成的卡顿
    const timelineHtml = collapsed ? "" : workParts.map((p, idx) => {
      if (p.type === "reasoning") {
        return `<div class="work-thought">${esc(p.text)}</div>`;
      }
      const info = formatToolStep(p);
      const stepKey = `${msgId}:${p.toolId || `${workKey}-${idx}`}`;
      const open = state.expandedSteps.has(stepKey);
      const stCls = p.status === "completed" ? "done" : p.status === "error" ? "err" : "run";
      const stIcon = p.status === "completed" ? "✓" : p.status === "error" ? "✕" : "◌";
      let detailHtml = "";
      if (open) {
        const cacheKey = `${state.currentSessionId || ""}:${p.toolId || ""}`;
        const cached = p.toolId ? state.toolDetailsCache.get(cacheKey) : null;
        if (p.detailOmitted && !cached && p.toolId) {
          detailHtml = `<div class="work-step-detail">正在加载参数与输出详情...</div>`;
        } else {
          const rawInp = cached ? cached.input : p.input;
          const rawOut = cached ? cached.output : p.output;
          const detail = [
            rawInp ? "参数:\n" + (typeof rawInp === "string" ? rawInp : JSON.stringify(rawInp, null, 2)) : "",
            rawOut ? "结果:\n" + rawOut : "",
          ].filter(Boolean).join("\n\n");
          if (detail) {
            detailHtml = `<div class="work-step-detail">${esc(detail)}</div>`;
          }
        }
      }
      return `
        <div class="work-step ${info.dim ? "dim" : ""} ${info.subagent ? "is-subagent" : ""}">
          <div class="work-step-row" data-toggle-step="${esc(stepKey)}" data-tool-id="${esc(p.toolId || "")}" data-omitted="${p.detailOmitted ? "1" : ""}">
            <span class="work-step-icon ${stCls}">${stIcon}</span>
            <span class="work-step-verb">${esc(info.verb)}</span>
            ${info.target ? `<span class="work-step-target" title="${esc(info.target)}">${esc(info.target)}</span>` : ""}
          </div>
          ${detailHtml}
        </div>
      `;
    }).join("");

    const activeIndicatorHtml = active
      ? `<span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span>`
      : `<span class="work-dot done"></span>`;
    const timerHtml = active
      ? `<span class="live-timer">${esc(state.streamStartedAt ? formatDurationSec(Date.now() - state.streamStartedAt) : "0.0s")}</span>`
      : "";

    return `
      <div class="agent-work ${collapsed ? "collapsed" : ""}">
        <div class="work-head" data-toggle-work="${esc(workKey)}">
          <div class="work-head-left">
            ${activeIndicatorHtml}
            <span class="work-title ${titleCls}">${esc(titleText)}</span>
            ${subHint ? `<span class="${subCls}"${subAttrs}>${esc(subHint)}</span>` : ""}
            ${timerHtml}
          </div>
          ${WORK_CHEV_SVG}
        </div>
        <div class="work-timeline-wrap"><div class="work-timeline-inner"><div class="work-timeline">${timelineHtml}</div></div></div>
      </div>
    `;
  }

  function buildPendingPlaceholderHtml(phaseText) {
    const timer = state.streamStartedAt ? formatDurationSec(Date.now() - state.streamStartedAt) : "0.0s";
    const ls = getMainLiveState();
    if (ls && ls.kind && ls.kind !== "thinking") {
      const disp = formatLiveStateDisplay(ls, phaseText);
      return `<div class="agent-work"><div class="work-head tail-only"><div class="work-head-left"><span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span><span class="work-title shimmer tail-live-title">${esc(disp.title)}</span><span class="work-sub pending-phase-text" data-connecting="1" data-default-phase="${esc(phaseText)}">${esc(disp.sub)}</span><span class="live-timer">${esc(timer)}</span></div></div></div>`;
    }
    return `<div class="agent-work"><div class="work-head tail-only"><div class="work-head-left"><span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span><span class="work-title shimmer tail-live-title">Connecting</span><span class="work-sub pending-phase-text" data-connecting="1" data-default-phase="${esc(phaseText)}">${esc(phaseText)}</span><span class="live-timer">${esc(timer)}</span></div></div></div>`;
  }

  function buildTailLiveIndicatorHtml(phaseText) {
    const timer = state.streamStartedAt ? formatDurationSec(Date.now() - state.streamStartedAt) : "0.0s";
    const defPhase = phaseText || "正在继续思考与执行…";
    const disp = formatLiveStateDisplay(getMainLiveState(), defPhase);
    return `<div class="agent-work tail-live"><div class="work-head tail-only"><div class="work-head-left"><span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span><span class="work-title shimmer tail-live-title">${esc(disp.title)}</span><span class="work-sub pending-phase-text" data-default-phase="${esc(defPhase)}">${esc(disp.sub)}</span><span class="live-timer">${esc(timer)}</span></div></div></div>`;
  }

  function getQueuedUserIdSet() {
    const set = new Set();
    for (const q of (Array.isArray(state.queuedItems) ? state.queuedItems : [])) {
      if (q && q.userMessageId) set.add(q.userMessageId);
    }
    return set;
  }

  function isUserMsgQueued(m, queuedSet) {
    if (!m || m.role !== "user") return false;
    if (queuedSet && m.id && queuedSet.has(m.id)) return true;
    return Boolean(m.queued);
  }

  function clearStaleQueuedFlags() {
    const queuedSet = getQueuedUserIdSet();
    for (const m of state.messages) {
      if (m && m.queued && (!m.id || !String(m.id).startsWith("local-")) && !queuedSet.has(m.id)) {
        delete m.queued;
      }
    }
  }

  function buildAssistantInnerHtml(m, mIdx, totalMsgs, lastUserIdx = -1, lastAssistantIdx = -1) {
    const parts = m.parts || [];
    const msgId = m.id || `msg-${mIdx}`;
    const mainActiveTask = (Array.isArray(state.activeTasks) ? state.activeTasks : []).find((t) => t && !t.parallel && t.assistantMessageId);
    const activeTurnMatch = mainActiveTask
      ? (mainActiveTask.assistantMessageId === m.id)
      : (lastAssistantIdx >= 0 ? (mIdx === lastAssistantIdx && mIdx > lastUserIdx) : (mIdx === totalMsgs - 1));
    const isLiveTurn = Boolean(m.pending) || (state.streaming && activeTurnMatch && !m.taskId);

    // 仅由主助理后台派发的异步交付卡片，顶部附带极简柔和标签（点击可查看执行轨迹与原脉络续接）
    const quoteBarHtml = (m.taskId && m.taskLabel)
      ? `<button type="button" class="bg-deliverable-tag is-clickable" data-inspect-task="${esc(m.taskId)}" data-inspect-label="${esc(m.taskLabel)}" title="点击查看完整执行轨迹或续接追问"><span class="bg-deliv-dot">✓</span><span>后台任务完成 · ${esc(m.taskLabel)}</span><span class="bg-deliv-open">详情 ↗</span></button>`
      : "";

    // 提取本轮结构化执行节点快照（取最新一次有效 update_steps/update_plan）与已提交的执行方案卡
    let latestStepsSnap = null;
    const planCards = [];
    const promotedPartSet = new Set();
    for (const p of parts) {
      const snap = extractStepsFromPart(p);
      if (snap) {
        latestStepsSnap = snap;
        promotedPartSet.add(p);
        continue;
      }
      const planItem = extractPlanFromPart(p);
      if (planItem) {
        planCards.push(planItem);
        promotedPartSet.add(p);
      }
    }

    // 模仿 ChatGPT / Codex：严格按真实发生的时间线顺序穿插渲染「思考/工具」与「正文段落」
    const blocks = [];
    for (const p of parts) {
      if (promotedPartSet.has(p)) continue;
      if (p.type === "reasoning" || p.type === "tool") {
        const prev = blocks[blocks.length - 1];
        if (prev && prev.kind === "work") {
          prev.parts.push(p);
        } else {
          blocks.push({ kind: "work", parts: [p] });
        }
      } else if (p.type === "text" && p.text) {
        const prev = blocks[blocks.length - 1];
        if (prev && prev.kind === "text") {
          prev.text += (prev.text && p.text ? "\n\n" : "") + p.text;
        } else {
          blocks.push({ kind: "text", text: p.text });
        }
      }
    }

    const textBlocks = blocks.filter((b) => b.kind === "text");
    const planCardsHtml = planCards.map((it, idx) =>
      renderPlanCard(msgId, it, idx, isLiveTurn && textBlocks.length === 0 && idx === planCards.length - 1)
    ).join("");
    const stepsCardHtml = latestStepsSnap ? renderStepsCard(msgId, latestStepsSnap, isLiveTurn) : "";
    let workGroupSeq = 0;
    const timelineHtml = blocks.map((b, bIdx) => {
      const isLastBlock = bIdx === blocks.length - 1;
      if (b.kind === "work") {
        const wKey = `${msgId}:w${workGroupSeq++}`;
        return renderWorkSection(wKey, msgId, b.parts, isLiveTurn, !isLastBlock, isLastBlock);
      }
      const showCursor = isLiveTurn && isLastBlock;
      return `<div class="md-body${showCursor ? " streaming" : ""}">${renderMarkdown(b.text)}</div>`;
    }).join("");

    // 被动发现亮点：若工具执行产物包含 /hub/api/media/... 链接且模型未主动嵌入正文，自动在底部补充去重预览/下载条
    let passiveMediaHtml = "";
    if (!isLiveTurn && blocks.length > 0) {
      const bodyTextJoined = textBlocks.map((b) => b.text).join("\n");
      const seenMediaIds = new Set();
      const mediaRe = /\/hub\/api\/media\/(med_[0-9]+_[0-9a-f]{12})(?:\/([^\s"'`<>?)\]]+))?/gi;
      let bm;
      while ((bm = mediaRe.exec(bodyTextJoined)) !== null) {
        seenMediaIds.add(bm[1]);
      }
      const discovered = [];
      for (const p of (m.parts || [])) {
        if (p.type !== "tool" || !p.output) continue;
        const outStr = String(p.output);
        let tm;
        mediaRe.lastIndex = 0;
        while ((tm = mediaRe.exec(outStr)) !== null) {
          const mid = tm[1];
          if (seenMediaIds.has(mid)) continue;
          seenMediaIds.add(mid);
          const rawUrl = tm[0];
          let fname = tm[2] || mid;
          try { fname = decodeURIComponent(fname); } catch {}
          const isImg = /\.(png|jpe?g|webp|gif)$/i.test(fname);
          discovered.push({ id: mid, url: rawUrl, name: fname, isImg });
        }
      }
      if (discovered.length > 0) {
        const itemsHtml = discovered.map((it) => {
          const dlUrl = `${it.url}?download=1`;
          if (it.isImg) {
            return `<figure class="md-img-card compact"><img src="${esc(it.url)}" alt="${esc(it.name)}" class="md-img-el" loading="lazy" data-lightbox-src="${esc(it.url)}" onerror="this.closest('.md-img-card')?.classList.add('is-broken')" /><figcaption class="md-img-cap"><span class="md-img-alt">${esc(it.name)}</span><a class="md-img-dl" href="${esc(dlUrl)}" download data-media-dl="${esc(dlUrl)}" data-media-name="${esc(it.name)}">下载</a></figcaption><div class="md-img-broken-tip">临时图片已过期</div></figure>`;
          }
          const previewable = isPreviewableTextMedia(it.name || it.url);
          const subText = previewable ? "工具产物 · 点击内嵌预览 / 保存" : "工具产物 · 点击下载";
          const arrow = previewable ? "↗" : "↓";
          return `<a class="md-file-dl-card" href="${esc(dlUrl)}" download data-media-card="1" data-media-href="${esc(it.url)}" data-media-dl="${esc(dlUrl)}" data-media-name="${esc(it.name)}"><span class="md-file-dl-icon">📄</span><span class="md-file-dl-meta"><span class="md-file-dl-title">${esc(it.name)}</span><span class="md-file-dl-sub">${subText}</span></span><span class="md-file-dl-arrow">${arrow}</span></a>`;
        }).join("");
        passiveMediaHtml = `<div class="passive-media-strip">${itemsHtml}</div>`;
      }
    }

    // 本轮仍在运行中且最后一段是文字时，在文字正下方紧跟一个 Thinking 状态条，一眼可知仍在继续工作而非已结束
    const tailLiveHtml = (isLiveTurn && blocks.length > 0 && blocks[blocks.length - 1].kind === "text")
      ? buildTailLiveIndicatorHtml(state.livePhase || "正在继续思考与执行…")
      : "";

    const pendingPhase = m.taskId ? "并行子代理正在执行…" : (state.livePhase || "云端正在运行中，等待回复…");
    const coreBody = (planCardsHtml + stepsCardHtml + timelineHtml + passiveMediaHtml + tailLiveHtml) || (isLiveTurn ? buildPendingPlaceholderHtml(pendingPhase) : "");
    const body = quoteBarHtml + coreBody;

    let actionsHtml = "";
    if (!isLiveTurn && textBlocks.length > 0) {
      const fullRaw = textBlocks.map((b) => b.text).join("\n\n");
      const copyKey = registerCopyText(fullRaw);
      const isLastMsg = (mIdx === totalMsgs - 1);
      const regenBtn = isLastMsg
        ? `<button class="msg-action-btn" type="button" data-regen-idx="${mIdx}" title="重新生成本条回复">${RETRY_SVG}<span>重新生成</span></button>`
        : "";
      const canFork = Boolean(m.id && !m.pending && !String(m.id).startsWith("local-") && !String(m.id).startsWith("pending-"));
      const forkBtn = canFork
        ? `<button class="msg-action-btn" type="button" data-fork-msg="${esc(m.id)}" title="从此处分叉出独立新对话">${FORK_SVG}<span>分叉</span></button>`
        : "";
      const tm = m.createdAt ? `<span class="msg-time">${esc(formatTime(m.createdAt))}</span>` : "";
      actionsHtml = `
        <div class="msg-actions">
          <button class="msg-action-btn" type="button" data-copy-msg="${esc(copyKey)}" title="复制回复全文">${COPY_SVG}<span>复制</span></button>
          ${forkBtn}
          ${regenBtn}
          ${tm}
        </div>
      `;
    }
    return { body, actionsHtml };
  }

  // 捕获/恢复容器内长表格与代码块的横向滚动位置，防止局部或全量重绘把用户已向右滚动的表格弹回最左端
  function captureHorizontalScrolls(root) {
    if (!root) return null;
    const tables = root.querySelectorAll(".md-table-wrap");
    const pres = root.querySelectorAll("pre");
    let hasNonZero = false;
    const tPos = [];
    for (let i = 0; i < tables.length; i++) {
      const sl = tables[i].scrollLeft;
      tPos.push(sl);
      if (sl > 0) hasNonZero = true;
    }
    const pPos = [];
    for (let i = 0; i < pres.length; i++) {
      const sl = pres[i].scrollLeft;
      pPos.push(sl);
      if (sl > 0) hasNonZero = true;
    }
    return hasNonZero ? { tPos, pPos } : null;
  }

  function restoreHorizontalScrolls(root, snap) {
    if (!root || !snap) return;
    const tables = root.querySelectorAll(".md-table-wrap");
    for (let i = 0; i < tables.length && i < snap.tPos.length; i++) {
      if (snap.tPos[i] > 0) tables[i].scrollLeft = snap.tPos[i];
    }
    const pres = root.querySelectorAll("pre");
    for (let i = 0; i < pres.length && i < snap.pPos.length; i++) {
      if (snap.pPos[i] > 0) pres[i].scrollLeft = snap.pPos[i];
    }
  }

  function patchStreamingMessage(msgId, scrollMode) {
    const wrap = $("messages-wrap");
    if (!wrap || !state.currentSessionId || !state.messages.length) return false;
    const totalMsgs = state.messages.length;
    let mIdx = -1;
    for (let i = totalMsgs - 1; i >= 0; i--) {
      const cand = state.messages[i];
      if (cand && cand.role === "assistant" && (cand.id || `msg-${i}`) === msgId) {
        mIdx = i;
        break;
      }
    }
    if (mIdx < 0) return false;
    const m = state.messages[mIdx];

    const escapedId = (typeof CSS !== "undefined" && CSS.escape) ? CSS.escape(msgId) : msgId;
    const targetRow = wrap.querySelector(`.msg-row.assistant[data-msg-id="${escapedId}"]`);
    if (!targetRow) return false;

    const bubble = targetRow.querySelector(".bubble-assistant");
    if (!bubble) return false;

    const sc = $("chat-scroll");
    const prevScrollTop = sc ? sc.scrollTop : 0;
    const queuedUserIds = getQueuedUserIdSet();
    let lastUserIdx = -1;
    let lastAssistantIdx = -1;
    for (let i = totalMsgs - 1; i >= 0; i--) {
      if (lastUserIdx < 0 && state.messages[i].role === "user" && !isUserMsgQueued(state.messages[i], queuedUserIds)) lastUserIdx = i;
      if (lastAssistantIdx < 0 && state.messages[i].role === "assistant") lastAssistantIdx = i;
      if (lastUserIdx >= 0 && lastAssistantIdx >= 0) break;
    }
    const { body } = buildAssistantInnerHtml(m, mIdx, totalMsgs, lastUserIdx, lastAssistantIdx);
    const hScrolls = captureHorizontalScrolls(bubble);
    bubble.innerHTML = body;
    restoreHorizontalScrolls(bubble, hScrolls);
    // 同步清理 _lastInnerHtml 标记，避免后续完整 diff 认为整行未更新
    targetRow._lastInnerHtml = "";

    if (scrollMode === "force" || (scrollMode === "auto" && state.autoScrollLocked)) {
      scrollChatToBottom();
    } else {
      if (sc && Math.abs(sc.scrollTop - prevScrollTop) > 1) {
        programmaticScroll = true;
        sc.scrollTop = prevScrollTop;
        lastChatScrollTop = sc.scrollTop;
        requestAnimationFrame(() => {
          programmaticScroll = false;
        });
      }
      updateScrollBottomBtn();
    }
    updateSendButton();
    return true;
  }

  // 渲染用户气泡正文：历史消息中的大段内联【附件: ...】自动折叠，[文件: ...]/[图片: ...] 展示为清爽胶囊
  function renderUserBubbleBody(rawText) {
    const src = String(rawText || "");
    if (!src) return "";
    const parts = [];
    const inlineRe = /【附件:\s*([^】\n]+)】\n```[^\n]*\n([\s\S]*?)\n```/g;
    let lastIdx = 0;
    let m;
    while ((m = inlineRe.exec(src)) !== null) {
      if (m.index > lastIdx) {
        parts.push({ type: "text", val: src.slice(lastIdx, m.index) });
      }
      parts.push({ type: "inline", name: m[1].trim(), content: m[2] });
      lastIdx = inlineRe.lastIndex;
    }
    if (lastIdx < src.length) {
      parts.push({ type: "text", val: src.slice(lastIdx) });
    }

    const chips = [];
    const htmlChunks = [];
    for (const part of parts) {
      if (part.type === "inline") {
        const lineCount = part.content ? part.content.split("\n").length : 0;
        htmlChunks.push(
          `<details class="user-inline-attach"><summary>📎 附件：${esc(part.name)}（${lineCount} 行，点击展开）</summary><pre class="user-inline-attach-pre">${esc(part.content)}</pre></details>`
        );
        continue;
      }
      let txt = part.val;
      // 抽离 [文件: xxx] 与 [图片: xxx] 标记为底部精致附件胶囊
      txt = txt.replace(/\[(文件|图片):\s*([^\]]+)\]/g, (_, kind, name) => {
        chips.push({ kind, name: name.trim() });
        return "";
      });
      const cleaned = txt.replace(/\n{3,}/g, "\n\n").trim();
      if (cleaned) {
        htmlChunks.push(`<div class="user-bubble-text">${esc(cleaned)}</div>`);
      }
    }
    if (chips.length) {
      const chipHtml = chips
        .map((c) => `<span class="user-att-badge" title="${esc(c.name)}">${c.kind === "文件" ? "📎" : "🖼️"} ${esc(c.name)}</span>`)
        .join("");
      htmlChunks.push(`<div class="user-att-row">${chipHtml}</div>`);
    }
    return htmlChunks.join("") || `<div class="user-bubble-text">${esc(src)}</div>`;
  }

  function renderMessages(scrollMode = "auto") {
    const sc = $("chat-scroll");
    const shouldKeepAuto = scrollMode === "force" || (scrollMode === "auto" && state.autoScrollLocked);
    const prevScrollTop = sc ? sc.scrollTop : 0;

    const wrap = $("messages-wrap");
    const welcome = $("welcome-view");
    if (!state.currentSessionId || !state.messages.length) {
      wrap.innerHTML = "";
      welcome.classList.remove("hidden");
      renderWelcomeFavorites();
    } else {
      welcome.classList.add("hidden");
      clearStaleQueuedFlags();
      const totalMsgs = state.messages.length;
      const queuedUserIds = getQueuedUserIdSet();
      let lastUserIdx = -1;
      let lastAssistantIdx = -1;
      for (let i = totalMsgs - 1; i >= 0; i--) {
        if (lastUserIdx < 0 && state.messages[i].role === "user" && !isUserMsgQueued(state.messages[i], queuedUserIds)) lastUserIdx = i;
        if (lastAssistantIdx < 0 && state.messages[i].role === "assistant") lastAssistantIdx = i;
        if (lastUserIdx >= 0 && lastAssistantIdx >= 0) break;
      }
      const hiddenCount = Math.max(0, (state.totalMessages || totalMsgs) - totalMsgs);
      const desiredRows = [];
      if (state.hasMoreHistory) {
        desiredRows.push({
          key: "__load_more__",
          className: "load-more-row",
          msgId: "",
          innerHtml: `<button id="load-more-history-btn" class="load-more-history-btn" type="button" ${state.loadingMoreHistory ? "disabled" : ""}>${state.loadingMoreHistory ? "正在加载…" : `↑ 查看前 ${Math.min(24, hiddenCount)} 条 · 还有 ${hiddenCount} 条`}</button>`,
        });
      }
      for (let mIdx = 0; mIdx < totalMsgs; mIdx++) {
        const m = state.messages[mIdx];
        if (m.role === "user") {
          const imgs = (m.previewUrls && m.previewUrls.length)
            ? `<div class="user-img-row">${m.previewUrls.map((u) => `<img src="${esc(u)}" class="user-img-preview" data-lightbox-src="${esc(u)}" alt="用户图片" />`).join("")}</div>`
            : "";
          const copyKey = registerCopyText(m.text || "");
          const uid = m.id || `user-${mIdx}`;
          const canForkUser = Boolean(m.id && !String(m.id).startsWith("local-") && !String(m.id).startsWith("pending-"));
          const userForkBtn = canForkUser
            ? `<button class="msg-action-btn" type="button" data-fork-msg="${esc(m.id)}" title="从此处分叉出独立新对话">${FORK_SVG}<span>分叉</span></button>`
            : "";
          desiredRows.push({
            key: `u:${uid}`,
            className: "msg-row user",
            msgId: uid,
            innerHtml: `
              <div class="bubble-user">${imgs}${renderUserBubbleBody(m.text)}</div>
              <div class="msg-actions">
                <button class="msg-action-btn" type="button" data-edit-msg="${esc(copyKey)}" title="填入输入框编辑重发">${EDIT_SVG}<span>编辑</span></button>
                <button class="msg-action-btn" type="button" data-copy-msg="${esc(copyKey)}" title="复制问题">${COPY_SVG}<span>复制</span></button>
                ${userForkBtn}
              </div>
            `,
          });
          continue;
        }
        if (m.role === "error") {
          const eid = m.id || `err-${mIdx}`;
          desiredRows.push({
            key: `e:${eid}`,
            className: "msg-row error",
            msgId: eid,
            innerHtml: `<div class="bubble-error">${esc(m.text)}</div>`,
          });
          continue;
        }
        const mid = m.id || `msg-${mIdx}`;
        const { body, actionsHtml } = buildAssistantInnerHtml(m, mIdx, totalMsgs, lastUserIdx, lastAssistantIdx);
        desiredRows.push({
          key: `a:${mid}`,
          className: "msg-row assistant",
          msgId: mid,
          innerHtml: `<div class="bubble-assistant">${body}</div>${actionsHtml}`,
        });
      }
      const tailMsg = totalMsgs > 0 ? state.messages[totalMsgs - 1] : null;
      const tailIsQueuedUser = Boolean(tailMsg && isUserMsgQueued(tailMsg, queuedUserIds));
      if (state.streaming && tailMsg && tailMsg.role !== "assistant" && !tailIsQueuedUser) {
        desiredRows.push({
          key: "a:pending-virtual",
          className: "msg-row assistant",
          msgId: "pending-virtual",
          innerHtml: `<div class="bubble-assistant">${buildPendingPlaceholderHtml(state.livePhase || "云端正在运行中，等待回复…")}</div>`,
        });
      }

      // 按行 key 增量复用 DOM：未变化的消息节点完全不动，避免长表格横向滚动条跳回左端、图片闪烁或选区丢失
      const existingByKey = new Map();
      const toRemove = [];
      for (const child of Array.from(wrap.children)) {
        const rk = child.dataset && child.dataset.rowKey;
        if (rk && !existingByKey.has(rk)) {
          existingByKey.set(rk, child);
        } else {
          toRemove.push(child);
        }
      }
      for (const orphan of toRemove) {
        wrap.removeChild(orphan);
      }

      for (let i = 0; i < desiredRows.length; i++) {
        const spec = desiredRows[i];
        let node = existingByKey.get(spec.key);
        if (node) {
          existingByKey.delete(spec.key);
          if (node.className !== spec.className) node.className = spec.className;
          if (spec.msgId) {
            if (node.dataset.msgId !== spec.msgId) node.dataset.msgId = spec.msgId;
          } else if (node.dataset.msgId) {
            delete node.dataset.msgId;
          }
          if (node._lastInnerHtml !== spec.innerHtml) {
            const hScrolls = captureHorizontalScrolls(node);
            node.innerHTML = spec.innerHtml;
            node._lastInnerHtml = spec.innerHtml;
            restoreHorizontalScrolls(node, hScrolls);
          }
        } else {
          node = document.createElement("div");
          node.dataset.rowKey = spec.key;
          node.className = spec.className;
          if (spec.msgId) node.dataset.msgId = spec.msgId;
          node.innerHTML = spec.innerHtml;
          node._lastInnerHtml = spec.innerHtml;
        }
        const curAtPos = wrap.children[i];
        if (curAtPos !== node) {
          wrap.insertBefore(node, curAtPos || null);
        }
      }
      for (const stale of existingByKey.values()) {
        if (stale.parentNode === wrap) wrap.removeChild(stale);
      }
      if (window.LinkDiagrams) {
        window.LinkDiagrams.hydrate(wrap, false);
      }
    }

    if (shouldKeepAuto) {
      scrollChatToBottom();
    } else if (sc) {
      if (Math.abs(sc.scrollTop - prevScrollTop) > 1) {
        programmaticScroll = true;
        sc.scrollTop = prevScrollTop;
        lastChatScrollTop = sc.scrollTop;
        requestAnimationFrame(() => {
          programmaticScroll = false;
        });
      }
      updateScrollBottomBtn();
    } else {
      updateScrollBottomBtn();
    }
    updateSendButton();
  }

  function jumpToMessageId(msgId) {
    if (!msgId) return false;
    const wrap = $("messages-wrap");
    if (!wrap) return false;
    const escaped = (typeof CSS !== "undefined" && CSS.escape) ? CSS.escape(msgId) : msgId;
    const row = wrap.querySelector(`[data-msg-id="${escaped}"]`);
    if (!row) return false;
    const sc = $("chat-scroll");
    if (sc) {
      state.autoScrollLocked = false;
      sc.scrollTop += row.getBoundingClientRect().top - sc.getBoundingClientRect().top - 24;
      lastChatScrollTop = sc.scrollTop;
      state.autoScrollLocked = isNearBottom(sc);
      updateScrollBottomBtn();
    }
    if (!matchMedia("(prefers-reduced-motion: reduce)").matches) {
      row.animate([{ backgroundColor: "var(--accent-soft)" }, { backgroundColor: "transparent" }], 1400);
    }
    return true;
  }

  function formatBgTaskStepLabel(t) {
    const ls = t && t.liveState;
    if (ls && ls.kind && ls.kind !== "thinking") {
      if (ls.kind === "subagent") {
        if ((ls.subagentCount || 1) > 1) return `${ls.subagentCount} 个子代理`;
        const role = ls.subagentRole || "子代理";
        return ls.subagentSteps > 0 ? `${role}·第${ls.subagentSteps}步` : role;
      }
      if (ls.detail) return ls.detail;
    }
    return t && t.currentStep ? t.currentStep : "";
  }

  const bgTaskDrawer = {
    open: false,
    sessionId: "",
    taskId: "",
    label: "",
    detail: null,
    loading: false,
    error: "",
    sending: false,
    canceling: false,
    pollTimer: null,
    liveTickTimer: null,
    fetchSeq: 0,
    promptExpanded: false,
    expandedTools: new Set(),
    lastBodyFingerprint: "",
    eventsBound: false,
  };

  function formatBgTaskClock(ts) {
    if (!ts) return "";
    const d = new Date(ts);
    if (Number.isNaN(d.getTime())) return "";
    return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}:${String(d.getSeconds()).padStart(2, "0")}`;
  }

  function formatBgTaskDetailElapsed(detail) {
    if (!detail) return "0.0s";
    if (detail.status === "running" && detail.startedAt > 0) {
      return formatDurationSec(Math.max(0, Date.now() - detail.startedAt));
    }
    if (detail.elapsedMs > 0) {
      return formatDurationSec(detail.elapsedMs);
    }
    if (detail.startedAt > 0 && detail.finishedAt >= detail.startedAt) {
      return formatDurationSec(detail.finishedAt - detail.startedAt);
    }
    return detail.status === "running" ? "0.0s" : "";
  }

  function formatBgTaskDetailPhase(detail) {
    if (!detail) return bgTaskDrawer.loading ? "正在加载实时进展…" : "";
    if (detail.status === "running") {
      const ls = detail.liveState;
      if (ls && ls.kind && ls.kind !== "thinking") {
        const disp = formatLiveStateDisplay(ls, detail.currentStep || "正在执行中…");
        return disp.sub ? `${disp.title} ${disp.sub}` : disp.title;
      }
      if (ls && ls.detail) return ls.detail;
      if (detail.currentStep) return `正在执行：${detail.currentStep}`;
      return "后台专员正在思考与推进…";
    }
    const finTime = detail.finishedAt ? formatBgTaskClock(detail.finishedAt) : "";
    if (detail.status === "canceled") {
      return finTime ? `已于 ${finTime} 取消` : "该后台任务已取消";
    }
    if (detail.status === "failed") {
      const reason = detail.error || (detail.liveState && detail.liveState.detail) || "执行失败";
      return finTime ? `${finTime} · ${reason}` : reason;
    }
    return finTime ? `已于 ${finTime} 完成并交付结果` : "已完成并交付结果";
  }

  function stopBgTaskDrawerTimers() {
    if (bgTaskDrawer.pollTimer) {
      clearInterval(bgTaskDrawer.pollTimer);
      bgTaskDrawer.pollTimer = null;
    }
    if (bgTaskDrawer.liveTickTimer) {
      clearInterval(bgTaskDrawer.liveTickTimer);
      bgTaskDrawer.liveTickTimer = null;
    }
  }

  function ensureBgTaskDrawerTimers() {
    if (!bgTaskDrawer.open) {
      stopBgTaskDrawerTimers();
      return;
    }
    const isRunning = !bgTaskDrawer.detail || bgTaskDrawer.detail.status === "running";
    if (!isRunning) {
      stopBgTaskDrawerTimers();
      return;
    }
    if (!bgTaskDrawer.pollTimer) {
      bgTaskDrawer.pollTimer = setInterval(() => {
        if (!bgTaskDrawer.open) {
          stopBgTaskDrawerTimers();
          return;
        }
        fetchBgTaskDetail(true);
      }, 2000);
    }
    if (!bgTaskDrawer.liveTickTimer) {
      bgTaskDrawer.liveTickTimer = setInterval(() => {
        if (!bgTaskDrawer.open || (bgTaskDrawer.detail && bgTaskDrawer.detail.status !== "running")) {
          stopBgTaskDrawerTimers();
          return;
        }
        const timerEl = $("bg-task-timer");
        if (timerEl && bgTaskDrawer.detail) {
          timerEl.textContent = formatBgTaskDetailElapsed(bgTaskDrawer.detail);
        }
        const phaseEl = $("bg-task-phase");
        if (phaseEl && bgTaskDrawer.detail) {
          phaseEl.textContent = formatBgTaskDetailPhase(bgTaskDrawer.detail);
        }
      }, 200);
    }
  }

  function bindBgTaskDrawerEvents() {
    if (bgTaskDrawer.eventsBound) return;
    const drawer = $("bg-task-drawer");
    if (!drawer) return;
    bgTaskDrawer.eventsBound = true;

    drawer.addEventListener("click", (ev) => {
      if (ev.target === drawer) closeBgTaskDrawer();
    });
    $("bg-task-close")?.addEventListener("click", () => closeBgTaskDrawer());
    $("bg-task-cancel-btn")?.addEventListener("click", () => cancelBgTaskFromDrawer());
    $("bg-task-send-form")?.addEventListener("submit", (ev) => {
      ev.preventDefault();
      submitBgTaskDrawerSend();
    });
    $("bg-task-body")?.addEventListener("click", (ev) => {
      const goalToggle = ev.target.closest("[data-bg-toggle-goal]");
      if (goalToggle) {
        bgTaskDrawer.promptExpanded = !bgTaskDrawer.promptExpanded;
        renderBgTaskBody(true, true);
        return;
      }
      const toolToggle = ev.target.closest("[data-bg-toggle-tool]");
      if (toolToggle) {
        const key = toolToggle.dataset.bgToggleTool;
        if (!key) return;
        if (bgTaskDrawer.expandedTools.has(key)) bgTaskDrawer.expandedTools.delete(key);
        else bgTaskDrawer.expandedTools.add(key);
        renderBgTaskBody(true, true);
      }
    });
  }

  function renderBgTaskHeader() {
    const detail = bgTaskDrawer.detail;
    const status = detail ? detail.status : "running";
    const titleEl = $("bg-task-title");
    if (titleEl) {
      titleEl.textContent = (detail && detail.label) || bgTaskDrawer.label || "后台任务详情";
    }
    const badgeEl = $("bg-task-status-badge");
    if (badgeEl) {
      const map = {
        running: { text: "运行中", cls: "is-running" },
        completed: { text: "已完成", cls: "is-completed" },
        failed: { text: "执行失败", cls: "is-failed" },
        canceled: { text: "已取消", cls: "is-canceled" },
      };
      const st = map[status] || map.completed;
      badgeEl.textContent = st.text;
      badgeEl.className = `bg-task-status ${st.cls}`;
    }
    const timerEl = $("bg-task-timer");
    if (timerEl) {
      const elapsedStr = formatBgTaskDetailElapsed(detail);
      timerEl.textContent = elapsedStr;
      timerEl.classList.toggle("hidden", !elapsedStr);
    }
    const phaseEl = $("bg-task-phase");
    if (phaseEl) {
      phaseEl.textContent = formatBgTaskDetailPhase(detail);
    }
    const nodeMetaEl = $("bg-task-node-meta");
    if (nodeMetaEl) {
      const parts = [];
      if (detail && detail.nodeId) parts.push(nodeDisplayName(detail.nodeId));
      if (detail && detail.projectDir) parts.push(shortDir(detail.projectDir));
      if (parts.length > 0) {
        nodeMetaEl.textContent = parts.join(" · ");
        nodeMetaEl.classList.remove("hidden");
      } else {
        nodeMetaEl.textContent = "";
        nodeMetaEl.classList.add("hidden");
      }
    }
    const cancelBtn = $("bg-task-cancel-btn");
    if (cancelBtn) {
      const showCancel = Boolean(detail && detail.status === "running" && detail.canCancel !== false);
      cancelBtn.classList.toggle("hidden", !showCancel);
      cancelBtn.disabled = bgTaskDrawer.canceling;
      cancelBtn.textContent = bgTaskDrawer.canceling ? "取消中…" : "取消任务";
    }
    const inp = $("bg-task-send-input");
    const submitBtn = $("bg-task-send-btn");
    const hintEl = $("bg-task-foot-hint");
    const canFollow = !detail || detail.canFollowUp !== false;
    if (inp) {
      inp.disabled = bgTaskDrawer.sending || !canFollow;
      if (!canFollow) {
        inp.placeholder = "该会话已归档，仅支持查看历史轨迹";
      } else if (status === "running") {
        inp.placeholder = "追加补充指令或调整方向，回车立即传给该后台专员…";
      } else {
        inp.placeholder = "继续追问或补充要求，回车按原脉络续接…";
      }
    }
    if (submitBtn) {
      submitBtn.disabled = bgTaskDrawer.sending || !canFollow;
      submitBtn.textContent = bgTaskDrawer.sending ? "发送中…" : (status === "running" ? "发送" : "续接");
    }
    if (hintEl) {
      if (!canFollow) {
        hintEl.textContent = "会话已归档，无法继续追加指令";
      } else if (status === "running") {
        hintEl.textContent = "运行中随时插话：保留上下文与已做进度，不会重头开始";
      } else {
        hintEl.textContent = "已保留原任务脉络，发送后自动拉起续跑并实时跟踪进展";
      }
    }
  }

  function buildBgTaskToolDetailText(p) {
    const blocks = [];
    if (p.input !== undefined && p.input !== null && p.input !== "") {
      const rawInp = typeof p.input === "string" ? p.input : JSON.stringify(p.input, null, 2);
      if (rawInp && rawInp !== "{}") {
        blocks.push("参数:\n" + rawInp);
      }
    }
    if (p.output) {
      blocks.push("结果:\n" + String(p.output));
    }
    return blocks.join("\n\n");
  }

  function renderBgTaskBody(force = false, preserveScroll = false) {
    const body = $("bg-task-body");
    if (!body) return;
    const detail = bgTaskDrawer.detail;
    const fp = JSON.stringify({
      loading: bgTaskDrawer.loading && !detail,
      error: bgTaskDrawer.error,
      status: detail?.status || "",
      prompt: detail?.prompt || "",
      promptExpanded: bgTaskDrawer.promptExpanded,
      steers: detail?.steers || [],
      parts: detail?.parts || [],
      summary: detail?.summary || "",
      detailError: detail?.error || "",
      expanded: [...bgTaskDrawer.expandedTools].sort(),
    });
    if (!force && fp === bgTaskDrawer.lastBodyFingerprint) return;
    bgTaskDrawer.lastBodyFingerprint = fp;

    const prevScrollTop = body.scrollTop;
    const wasNearBottom = body.scrollHeight > body.clientHeight && (body.scrollHeight - body.scrollTop - body.clientHeight) <= 32;

    if (bgTaskDrawer.loading && !detail) {
      body.innerHTML = `<div class="bg-td-empty"><span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span><span>正在拉取后台任务实时进展…</span></div>`;
      return;
    }
    if (bgTaskDrawer.error && !detail) {
      body.innerHTML = `<div class="bg-td-error-box">${esc(bgTaskDrawer.error)}</div>`;
      return;
    }
    if (!detail) {
      body.innerHTML = `<div class="bg-td-empty">暂无任务详情</div>`;
      return;
    }

    const sections = [];

    // 1. 初始任务目标（支持折叠展开）
    if (detail.prompt) {
      const cleanOneLine = detail.prompt.replace(/\s+/g, " ").trim();
      const canCollapse = cleanOneLine.length > 84 || detail.prompt.includes("\n");
      const expanded = bgTaskDrawer.promptExpanded || !canCollapse;
      const preview = cleanOneLine.length > 88 ? cleanOneLine.slice(0, 88) + "…" : cleanOneLine;
      sections.push(`
        <section class="bg-td-section bg-td-goal">
          <button type="button" class="bg-td-goal-head" ${canCollapse ? `data-bg-toggle-goal="1"` : "disabled"}>
            <span class="bg-td-sec-label">任务目标</span>
            ${!expanded ? `<span class="bg-td-goal-preview">${esc(preview)}</span>` : ""}
            ${canCollapse ? `<span class="bg-td-chevron">${expanded ? "▾" : "▸"}</span>` : ""}
          </button>
          ${expanded ? `<div class="bg-td-goal-body">${esc(detail.prompt)}</div>` : ""}
        </section>
      `);
    }

    // 2. 运行中/续接收到过的中途补充指令
    const steers = Array.isArray(detail.steers) ? detail.steers : [];
    if (steers.length > 0) {
      const steerItems = steers.map((s) => {
        const ts = formatBgTaskClock(s.enqueuedAt);
        const stateTag = s.applied
          ? `<span class="bg-td-steer-tag is-applied">已采纳</span>`
          : `<span class="bg-td-steer-tag is-pending">待采纳</span>`;
        return `
          <div class="bg-td-steer-item">
            <div class="bg-td-steer-meta">${stateTag}${ts ? `<span class="bg-td-steer-time">${esc(ts)}</span>` : ""}</div>
            <div class="bg-td-steer-msg">${esc(s.message || "")}</div>
          </div>
        `;
      }).join("");
      sections.push(`
        <section class="bg-td-section bg-td-steers">
          <div class="bg-td-sec-head">
            <span class="bg-td-sec-label">中途补充与续接</span>
            <span class="bg-td-sec-count">${steers.length} 条</span>
          </div>
          <div class="bg-td-steer-list">${steerItems}</div>
        </section>
      `);
    }

    // 3. 提取最新结构化步骤清单 + 时间线轨迹
    const allParts = Array.isArray(detail.parts) ? detail.parts : [];
    let latestSteps = null;
    const promotedStepParts = new Set();
    for (const p of allParts) {
      const snap = extractStepsFromPart(p);
      if (snap) {
        latestSteps = snap;
        promotedStepParts.add(p);
      }
    }
    if (latestSteps && latestSteps.steps.length > 0) {
      const doneCnt = latestSteps.steps.filter((s) => s.status === "done").length;
      const stepRows = latestSteps.steps.map((s) => {
        const icon = s.status === "done" ? "✓" : s.status === "in_progress" ? "◌" : s.status === "failed" ? "✕" : "○";
        const cls = s.status === "done" ? "done" : s.status === "in_progress" ? "run" : s.status === "failed" ? "err" : "pending";
        return `<div class="bg-td-step-row ${cls}"><span class="bg-td-step-ic">${icon}</span><span class="bg-td-step-txt">${esc(s.title)}</span></div>`;
      }).join("");
      sections.push(`
        <section class="bg-td-section bg-td-steps">
          <div class="bg-td-sec-head">
            <span class="bg-td-sec-label">执行进度</span>
            <span class="bg-td-sec-count">${doneCnt}/${latestSteps.steps.length} 完成</span>
          </div>
          <div class="bg-td-step-list">${stepRows}</div>
        </section>
      `);
    }

    const timelineParts = allParts.filter((p) => !promotedStepParts.has(p));
    const toolParts = timelineParts.filter((p) => p && p.type === "tool");
    const runningTools = toolParts.filter((p) => p.status === "running").length;
    const toolMeta = toolParts.length > 0
      ? `共 ${toolParts.length} 次工具调用${runningTools > 0 ? ` · ${runningTools} 个进行中` : ""}`
      : (detail.status === "running" ? "等待首个步骤" : "无工具调用");

    let timelineHtml = "";
    if (timelineParts.length === 0) {
      if (detail.status === "running") {
        timelineHtml = `<div class="bg-td-empty is-inline"><span class="live-bars" aria-hidden="true"><i></i><i></i><i></i></span><span>后台专员已启动，正在分析任务并准备第一步…</span></div>`;
      } else if (detail.summary) {
        timelineHtml = `<div class="bg-td-text md-body">${renderMarkdown(detail.summary)}</div>`;
      } else if (!detail.error) {
        timelineHtml = `<div class="bg-td-empty is-inline">暂无步骤记录</div>`;
      }
    } else {
      timelineHtml = timelineParts.map((p, idx) => {
        if (!p) return "";
        if (p.type === "reasoning") {
          const txt = String(p.text || "").trim();
          if (!txt) return "";
          return `
            <div class="bg-td-thought">
              <div class="bg-td-thought-tag">思考</div>
              <div class="bg-td-thought-body">${esc(txt)}</div>
            </div>
          `;
        }
        if (p.type === "text") {
          const txt = String(p.text || "").trim();
          if (!txt) return "";
          return `<div class="bg-td-text md-body">${renderMarkdown(txt)}</div>`;
        }
        if (p.type === "tool") {
          const info = formatToolStep(p);
          const key = `${p.toolId || "tool"}-${idx}`;
          const detailText = buildBgTaskToolDetailText(p);
          const hasDetail = Boolean(detailText);
          const open = hasDetail && bgTaskDrawer.expandedTools.has(key);
          const stMap = {
            completed: { cls: "done", ic: "✓", label: "" },
            error: { cls: "err", ic: "✕", label: "失败" },
            interrupted: { cls: "muted", ic: "–", label: "已中止" },
            running: { cls: "run", ic: "◌", label: "运行中" },
          };
          const st = stMap[p.status] || stMap.run;
          return `
            <div class="bg-td-tool ${open ? "is-open" : ""} ${info.dim ? "is-dim" : ""}">
              <button type="button" class="bg-td-tool-head" ${hasDetail ? `data-bg-toggle-tool="${esc(key)}"` : "disabled"}>
                <span class="bg-td-tool-ic ${st.cls}">${st.ic}</span>
                <span class="bg-td-tool-verb">${esc(info.verb)}</span>
                ${info.target ? `<span class="bg-td-tool-target" title="${esc(info.target)}">${esc(info.target)}</span>` : ""}
                ${st.label ? `<span class="bg-td-tool-badge ${st.cls}">${st.label}</span>` : ""}
                ${hasDetail ? `<span class="bg-td-chevron">${open ? "▾" : "▸"}</span>` : ""}
              </button>
              ${open ? `<pre class="bg-td-tool-detail">${esc(detailText)}</pre>` : ""}
            </div>
          `;
        }
        return "";
      }).filter(Boolean).join("");
    }

    sections.push(`
      <section class="bg-td-section bg-td-timeline">
        <div class="bg-td-sec-head">
          <span class="bg-td-sec-label">执行轨迹与输出</span>
          <span class="bg-td-sec-count">${esc(toolMeta)}</span>
        </div>
        <div class="bg-td-timeline-list">${timelineHtml}</div>
      </section>
    `);

    if (detail.error) {
      const alreadyShown = timelineParts.some((p) => p && p.type === "text" && String(p.text || "").includes(detail.error));
      if (!alreadyShown) {
        sections.push(`<div class="bg-td-error-box">${esc(detail.error)}</div>`);
      }
    }

    if (bgTaskDrawer.error) {
      sections.push(`<div class="bg-td-warn-box">最近刷新异常：${esc(bgTaskDrawer.error)}</div>`);
    }

    body.innerHTML = sections.join("");
    if (window.LinkDiagrams) {
      window.LinkDiagrams.hydrate(body, false);
    }

    if (preserveScroll) {
      body.scrollTop = prevScrollTop;
    } else if (wasNearBottom && detail.status === "running") {
      body.scrollTop = body.scrollHeight;
    } else {
      body.scrollTop = prevScrollTop;
    }
  }

  async function fetchBgTaskDetail(silent = false) {
    if (!bgTaskDrawer.open || !bgTaskDrawer.sessionId || !bgTaskDrawer.taskId) return;
    const seq = ++bgTaskDrawer.fetchSeq;
    const sid = bgTaskDrawer.sessionId;
    const tid = bgTaskDrawer.taskId;
    if (!silent && !bgTaskDrawer.detail) {
      bgTaskDrawer.loading = true;
      renderBgTaskHeader();
      renderBgTaskBody(true);
    }
    try {
      const data = await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tasks/${encodeURIComponent(tid)}`);
      if (!bgTaskDrawer.open || seq !== bgTaskDrawer.fetchSeq || bgTaskDrawer.sessionId !== sid || bgTaskDrawer.taskId !== tid) {
        return;
      }
      bgTaskDrawer.detail = data;
      if (data && data.label) bgTaskDrawer.label = data.label;
      bgTaskDrawer.loading = false;
      bgTaskDrawer.error = "";
      renderBgTaskHeader();
      renderBgTaskBody(false);
      if (data && data.status === "running") {
        ensureBgTaskDrawerTimers();
      } else {
        stopBgTaskDrawerTimers();
      }
    } catch (err) {
      if (!bgTaskDrawer.open || seq !== bgTaskDrawer.fetchSeq) return;
      bgTaskDrawer.loading = false;
      bgTaskDrawer.error = err.message || "加载后台任务详情失败";
      renderBgTaskHeader();
      renderBgTaskBody(false);
      if (!bgTaskDrawer.detail) {
        stopBgTaskDrawerTimers();
      }
    }
  }

  function closeBgTaskDrawer() {
    if (!bgTaskDrawer.open) return;
    bgTaskDrawer.open = false;
    bgTaskDrawer.fetchSeq++;
    stopBgTaskDrawerTimers();
    const drawer = $("bg-task-drawer");
    if (drawer) drawer.classList.add("hidden");
    renderConcurrentTaskBar();
  }

  function openBgTaskDrawer(sessionId, taskId, label, opts = {}) {
    if (!sessionId || !taskId) return;
    bindBgTaskDrawerEvents();
    const drawer = $("bg-task-drawer");
    if (!drawer) return;

    const isSame = bgTaskDrawer.sessionId === sessionId && bgTaskDrawer.taskId === taskId;
    bgTaskDrawer.open = true;
    bgTaskDrawer.sessionId = sessionId;
    bgTaskDrawer.taskId = taskId;
    bgTaskDrawer.label = label || (isSame ? bgTaskDrawer.label : "后台任务");
    bgTaskDrawer.error = "";
    bgTaskDrawer.sending = false;
    bgTaskDrawer.canceling = false;

    if (!isSame) {
      bgTaskDrawer.detail = null;
      bgTaskDrawer.promptExpanded = false;
      bgTaskDrawer.expandedTools.clear();
      bgTaskDrawer.lastBodyFingerprint = "";
      const inp = $("bg-task-send-input");
      if (inp) inp.value = "";
      const body = $("bg-task-body");
      if (body) body.scrollTop = 0;

      // 用当前顶栏 activeTasks 中的元信息做首帧即时填充，避免白屏闪烁
      const activeMatch = (Array.isArray(state.activeTasks) ? state.activeTasks : [])
        .find((t) => t && t.taskId === taskId);
      if (activeMatch && state.currentSessionId === sessionId) {
        bgTaskDrawer.detail = {
          sessionId,
          taskId,
          label: activeMatch.label || bgTaskDrawer.label,
          status: "running",
          startedAt: activeMatch.startedAt || 0,
          elapsedMs: activeMatch.startedAt ? Math.max(0, Date.now() - activeMatch.startedAt) : 0,
          currentStep: activeMatch.currentStep || "",
          liveState: activeMatch.liveState || null,
          steers: [],
          parts: [],
          canFollowUp: true,
          canCancel: true,
        };
      }
    }

    drawer.classList.remove("hidden");
    renderBgTaskHeader();
    renderBgTaskBody(true);
    renderConcurrentTaskBar();
    ensureBgTaskDrawerTimers();
    fetchBgTaskDetail(false);

    if (opts && opts.focusInput) {
      setTimeout(() => {
        const inp = $("bg-task-send-input");
        if (inp && !inp.disabled && bgTaskDrawer.open) inp.focus();
      }, 40);
    }
  }

  async function submitBgTaskDrawerSend() {
    if (bgTaskDrawer.sending || !bgTaskDrawer.open || !bgTaskDrawer.sessionId || !bgTaskDrawer.taskId) return;
    const inp = $("bg-task-send-input");
    const message = inp ? inp.value.trim() : "";
    if (!message) {
      if (inp) inp.focus();
      return;
    }
    const sid = bgTaskDrawer.sessionId;
    const tid = bgTaskDrawer.taskId;
    const label = (bgTaskDrawer.detail && bgTaskDrawer.detail.label) || bgTaskDrawer.label || "后台任务";
    bgTaskDrawer.sending = true;
    renderBgTaskHeader();
    try {
      const res = await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tasks/${encodeURIComponent(tid)}/send`, {
        method: "POST",
        body: JSON.stringify({ message }),
      });
      if (inp) inp.value = "";
      bgTaskDrawer.sending = false;
      if (res && res.task && state.currentSessionId === sid) {
        const idx = (state.activeTasks || []).findIndex((t) => t && t.taskId === tid);
        if (idx >= 0) {
          state.activeTasks[idx] = res.task;
        } else {
          state.activeTasks = [...(state.activeTasks || []), res.task];
        }
        renderConcurrentTaskBar();
        startLiveTimer();
      }
      if (bgTaskDrawer.open && bgTaskDrawer.sessionId === sid && bgTaskDrawer.taskId === tid) {
        if (bgTaskDrawer.detail) {
          bgTaskDrawer.detail = {
            ...bgTaskDrawer.detail,
            status: "running",
            canCancel: true,
            startedAt: (res && res.task && res.task.startedAt) || bgTaskDrawer.detail.startedAt || Date.now(),
          };
        }
        renderBgTaskHeader();
        ensureBgTaskDrawerTimers();
        fetchBgTaskDetail(true);
      }
      const toastMsg = res && res.mode === "resumed"
        ? `已按原脉络续接「${label}」`
        : `已向「${label}」发送补充，将保留上下文继续执行`;
      showToast(toastMsg, "success", 2600);
      scheduleLoadSessions();
    } catch (err) {
      bgTaskDrawer.sending = false;
      renderBgTaskHeader();
      if (inp && bgTaskDrawer.open) inp.focus();
      showToast(err.message || "发送补充指令失败", "error");
    }
  }

  async function cancelBgTaskFromDrawer() {
    if (bgTaskDrawer.canceling || !bgTaskDrawer.open || !bgTaskDrawer.sessionId || !bgTaskDrawer.taskId) return;
    const sid = bgTaskDrawer.sessionId;
    const tid = bgTaskDrawer.taskId;
    bgTaskDrawer.canceling = true;
    renderBgTaskHeader();
    try {
      await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tasks/${encodeURIComponent(tid)}/cancel`, { method: "POST" });
      showToast("已请求取消该后台任务", "info", 2000);
      setTimeout(() => {
        if (bgTaskDrawer.open && bgTaskDrawer.sessionId === sid && bgTaskDrawer.taskId === tid) {
          fetchBgTaskDetail(true);
        }
      }, 260);
    } catch (err) {
      showToast(err.message || "取消任务失败", "error");
    } finally {
      bgTaskDrawer.canceling = false;
      if (bgTaskDrawer.open) renderBgTaskHeader();
    }
  }

  function renderConcurrentTaskBar() {
    const bar = $("concurrent-task-bar");
    if (!bar) return;
    // 仅在主助理派发了后台静默子任务时展示轻状态条；普通对话与忙时直接插话完全隐藏，不显示队列条
    const bgTasks = (Array.isArray(state.activeTasks) ? state.activeTasks : []).filter((t) => t && t.parallel);
    if (!state.currentSessionId || bgTasks.length === 0) {
      bar.classList.add("hidden");
      if (bar.innerHTML) bar.innerHTML = "";
      return;
    }
    const now = Date.now();
    const bgChips = bgTasks.map((t) => {
      const dur = t.startedAt ? formatDurationSec(Math.max(0, now - t.startedAt)) : "0.0s";
      const label = t.label || "后台任务";
      const stepText = formatBgTaskStepLabel(t);
      const stepHtml = stepText ? `<span class="ctb-step">${esc(stepText)}</span>` : "";
      const tip = stepText ? `点击查看实时进展 · ${label} · ${stepText}` : `点击查看实时进展 · ${label}`;
      const isInspecting = Boolean(
        bgTaskDrawer.open &&
        bgTaskDrawer.sessionId === state.currentSessionId &&
        bgTaskDrawer.taskId === t.taskId
      );
      return `
        <div class="ctb-chip is-parallel is-clickable${isInspecting ? " is-inspecting" : ""}" data-inspect-task="${esc(t.taskId)}" data-inspect-label="${esc(label)}" title="${esc(tip)}">
          <span class="ctb-dot" aria-hidden="true">●</span>
          <span class="ctb-label">${esc(label)}</span>
          ${stepHtml}
          <span class="ctb-timer" data-started-at="${Number(t.startedAt || 0)}">${esc(dur)}</span>
          <button type="button" class="ctb-chip-send${isInspecting ? " is-active" : ""}" data-send-task="${esc(t.taskId)}" data-send-label="${esc(label)}" title="打开详情并追加补充指令" aria-label="向此后台任务传话">补充</button>
          <button type="button" class="ctb-chip-x" data-cancel-task="${esc(t.taskId)}" title="取消此后台任务" aria-label="取消后台任务">✕</button>
        </div>
      `;
    }).join("");

    bar.innerHTML = `<span class="ctb-head-tag">后台并行 ${bgTasks.length}</span><div class="ctb-list">${bgChips}</div>`;
    bar.classList.remove("hidden");
    startLiveTimer();
  }

  function updateSendButton() {
    syncTopbarStreamingUI();
    renderConcurrentTaskBar();
    const btn = $("send-btn");
    const stopBtn = $("stop-btn");
    const sendIcon = btn ? btn.querySelector(".icon-send") : null;
    const stopIcon = btn ? btn.querySelector(".icon-stop") : null;
    const input = $("composer-input");
    const hasContent = Boolean((input && input.value.trim()) || state.attachments.length);

    if (input) {
      input.placeholder = state.streaming
        ? "想到什么直接继续发，主助理会合并一并处理..."
        : "输入任务或问题...";
    }
    if (stopBtn) {
      stopBtn.classList.toggle("hidden", !state.streaming);
      stopBtn.disabled = !state.streaming;
      stopBtn.title = "停止当前回复";
    }
    if (!btn) return;
    if (state.streaming) {
      btn.classList.remove("stop", "idle");
      btn.classList.toggle("steer", hasContent);
      btn.classList.toggle("hidden", !hasContent);
      btn.title = state.sending ? "正在发送..." : "发送（将交给主助理合并处理）";
      if (sendIcon) sendIcon.classList.remove("hidden");
      if (stopIcon) stopIcon.classList.add("hidden");
      btn.disabled = state.sending;
    } else {
      btn.classList.remove("stop", "steer", "hidden");
      btn.title = state.sending ? "正在发送..." : "发送";
      if (sendIcon) sendIcon.classList.remove("hidden");
      if (stopIcon) stopIcon.classList.add("hidden");
      btn.disabled = state.sending;
      btn.classList.toggle("idle", !state.sending && !hasContent);
    }
  }

  function draftKey(id = state.currentSessionId) {
    return id || "__new__:" + JSON.stringify([state.draftNodeId,state.draftProjectDir]);
  }
  function writeDraft(key, data) {
    const prev = state.drafts.get(key);
    if (!data && !prev) return;
    if (data) state.drafts.set(key, data);
    else state.drafts.delete(key);
    LinkDrafts.save(key, data, prev);
  }
  function saveCurrentDraft() {
    const key = draftKey();
    const val = $("composer-input").value;
    const prev = state.drafts.get(key);
    if (prev && prev.text === val && prev.attachments.length === state.attachments.length &&
      prev.attachments.every((a,i) => a === state.attachments[i])) return;
    const data = val.trim() || state.attachments.length ? {
      text:val, attachments:[...state.attachments], updatedAt:Date.now(),
      nodeId:activeNodeId(), projectDir:activeProjectDir(), sessionId:state.currentSessionId
    } : null;
    writeDraft(key, data);
    if (!!prev !== !!data && state.currentSessionId) renderSessions();
  }

  function restoreSessionDraft(sessionId, remember = true) {
    const inp = $("composer-input");
    if (!inp) return;
    const key = draftKey(sessionId);
    if (remember) try { localStorage.setItem("link.lastDraftKey",key); } catch {}
    const saved = state.drafts.get(key);
    inp.value = saved?.text || "";
    state.attachments = saved?.attachments.slice() || [];
    renderAttachments();
    inp.style.height = "auto";
    if (saved) {
      inp.style.height = Math.min(inp.scrollHeight, 180) + "px";
    }
    updateSendButton();
  }

  function renderChatSkeleton() {
    return `
      <div class="chat-skeleton" aria-hidden="true">
        <div class="skel-row user"><div class="skel-pill skel-shimmer"></div></div>
        <div class="skel-row">
          <div class="skel-line w90 skel-shimmer"></div>
          <div class="skel-line w75 skel-shimmer"></div>
          <div class="skel-line w55 skel-shimmer"></div>
        </div>
      </div>
    `;
  }

  function shortGroupName(name) {
    if (!name) return "";
    if (name.toLowerCase().includes("gemini")) return "Gemini";
    if (name.toLowerCase().includes("claude")) return "Claude";
    return name;
  }

  function formatResetTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "";
    const pad = (n) => String(n).padStart(2, "0");
    const abs = `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
    const diffMs = d.getTime() - Date.now();
    if (diffMs <= 0) return `${abs}（已可重置）`;
    const totalMin = Math.round(diffMs / 60000);
    const days = Math.floor(totalMin / 1440);
    const hrs = Math.floor((totalMin % 1440) / 60);
    const mins = totalMin % 60;
    const rel = days > 0 ? `${days}天${hrs}小时后` : hrs > 0 ? `${hrs}小时${mins}分后` : `${mins}分钟后`;
    return `${abs}（约 ${rel}刷新）`;
  }

  function renderQuotaPill() {
    const pillText = $("quota-pill-text");
    const menuBar = $("model-quota-bar");
    const q = state.quota;
    if (!q || !q.supported) {
      if (pillText) pillText.textContent = state.quotaLoading ? "刷新中..." : "暂不可用";
      if (menuBar) menuBar.classList.add("hidden");
      return;
    }
    const parts = (q.groups || []).map((g) => {
      const b5 = (g.buckets || []).find((b) => b.window === "5h") || (g.buckets || [])[0];
      if (!b5) return "";
      return `${shortGroupName(g.name)} ${b5.remainingPercent}%`;
    }).filter(Boolean);
    const summary = "AGY · " + (parts.join(" · ") || "点击查看");
    if (pillText) pillText.textContent = summary;
    if (menuBar) {
      menuBar.innerHTML = `<span>当前可用额度：${esc(summary)}</span><span>详情 ›</span>`;
      menuBar.classList.remove("hidden");
    }
  }

  function renderQuotaModal() {
    const body = $("quota-modal-body");
    const badge = $("quota-updated-badge");
    const btn = $("quota-refresh-btn");
    if (btn) {
      btn.disabled = state.quotaLoading;
      const span = btn.querySelector("span");
      if (span) span.textContent = state.quotaLoading ? "刷新中..." : "刷新额度";
    }
    const q = state.quota;
    if (!q) {
      if (badge) badge.textContent = state.quotaLoading ? "查询中..." : "未获取";
      body.innerHTML = `<div style="padding:20px;text-align:center;color:var(--text-muted);font-size:13px;">${state.quotaLoading ? "正在读取 Antigravity 账户额度..." : "点击右上「刷新额度」获取最新状态"}</div>`;
      return;
    }
    if (badge) {
      badge.textContent = q.updatedAt ? `更新于 ${formatTime(q.updatedAt)}` : "实时同步";
    }
    if (!q.supported) {
      body.innerHTML = `<div style="padding:18px;text-align:center;color:var(--text-muted);font-size:13px;">当前引擎暂不支持额度查询</div>`;
      return;
    }
    const groupsHtml = (q.groups || []).map((g) => {
      const rowsHtml = (g.buckets || []).map((b) => {
        const pct = Math.max(0, Math.min(100, Number(b.remainingPercent ?? Math.round((b.remainingFraction || 0) * 100))));
        const cls = pct >= 50 ? "ok" : pct >= 20 ? "warn" : "low";
        const label = b.window === "5h" ? "5 小时滚动窗口" : b.window === "weekly" ? "每周总额度" : (b.name || b.id);
        const resetTxt = formatResetTime(b.resetTime);
        return `
          <div class="quota-row">
            <div class="quota-row-top">
              <span>${esc(label)}</span>
              <span class="quota-pct">${pct}%</span>
            </div>
            <div class="quota-bar-track"><div class="quota-bar-fill ${cls}" style="width:${pct}%"></div></div>
            ${resetTxt ? `<div class="quota-reset">重置时间：${esc(resetTxt)}</div>` : `<div class="quota-reset">尚未触发消耗窗口</div>`}
          </div>
        `;
      }).join("");
      return `
        <div class="quota-group">
          <div>
            <div class="quota-group-title">${esc(g.name)}</div>
            ${g.description ? `<div class="quota-group-sub">${esc(g.description)}</div>` : ""}
          </div>
          ${rowsHtml}
        </div>
      `;
    }).join("");
    body.innerHTML = groupsHtml + (q.description ? `<div class="quota-desc">${esc(q.description)}</div>` : "");
  }

  function openQuotaModal() {
    closeMenus();
    closeMobileDrawer();
    $("quota-modal").classList.remove("hidden");
    renderQuotaModal();
    if (!state.quota && !state.quotaLoading) {
      loadQuota(false);
    }
  }

  function closeQuotaModal() {
    $("quota-modal").classList.add("hidden");
  }

  function applyNodesList(nextNodes) {
    state.nodes = Array.isArray(nextNodes) ? nextNodes : [];
    renderNodeStatusBar();
    renderTopContext();
    renderSessions();
    renderWelcomeFavorites();
    window.dispatchEvent(new CustomEvent("meshpilot:nodes-updated", { detail: { nodes: state.nodes } }));
  }

  function loadNodes() {
    return api("/hub/api/nodes").then((r) => {
      applyNodesList(r.nodes || []);
    }).catch(() => {});
  }

  function loadFavorites() {
    return api("/hub/api/favorites").then((r) => {
      state.favorites = r.favorites || [];
      renderSessions();
      if (!state.currentSessionId || !state.messages.length) {
        renderWelcomeFavorites();
      }
    }).catch(() => {});
  }

  function loadModels() {
    state.modelsLoading = true;
    state.modelsError = "";
    if (!$("model-menu").classList.contains("hidden")) {
      renderModelList($("model-search").value || "");
    }
    return api("/hub/api/models", { timeoutMs: 25000 }).then((r) => {
      state.models = r.models || [];
      state.modelsLoading = false;
      state.modelsError = state.models.length ? "" : "服务端未返回可用模型";
      if (state.models.length && !state.models.some((m) => m.providerID === state.draftModel.providerID && m.id === state.draftModel.id)) {
        state.draftModel = { providerID: state.models[0].providerID, id: state.models[0].id };
      }
      renderTopContext();
      if (!$("model-menu").classList.contains("hidden")) {
        renderModelEffortBar();
        renderModelList($("model-search").value || "");
      }
    }).catch((err) => {
      state.modelsLoading = false;
      state.modelsError = (err && err.message) ? err.message : "加载模型列表失败";
      if (!$("model-menu").classList.contains("hidden")) {
        renderModelList($("model-search").value || "");
      }
    });
  }

  const workView = createLinkContinuity({state,api,esc,formatTime,nodeDisplayName,startNewChat,loadSessions,showToast,closeMobileDrawer});
  function applySessions(sessions) {
    state.sessions = sessions || [];
    state.unreadDoneSessions = new Set(state.sessions.filter(s => s.unreadResult).map(s => s.id));
    const byId = new Map();
    for (const s of state.sessions) {
      byId.set(s.id, s);
      if (s.busy && !s.archived) {
        markBusyWatch(s.id, true);
      }
    }
    for (const [id, entry] of [...state.busyWatch.entries()]) {
      const s = byId.get(id);
      if (!s || s.archived) {
        state.busyWatch.delete(id);
      } else if (!s.busy && !entry.done) {
        markBusyWatch(id, false, s.outcome || "succeeded");
      }
    }
  }
  let restartSession = null;
  function loadSessions() {
    return api("/hub/api/sessions").then((r) => {
      applySessions(r.sessions);
      const cur = currentSession();
      if (cur && typeof cur.busy === "boolean" && cur.busy !== state.streaming) {
        state.streaming = cur.busy;
        updateSendButton();
      }
      renderSessions();
      renderTopContext();
      // 首屏刷新自动恢复上次停留的会话
      if (!state.currentSessionId) {
        try {
          const lastId = sessionStorage.getItem("agenthub_last_session") || restartSession;
          restartSession = null;
          if (lastId && state.sessions.some((s) => s.id === lastId)) {
            selectSession(lastId);
          }
        } catch {}
      }
    }).catch(() => {});
  }

  function loadQuota(force = false) {
    state.quotaLoading = true;
    renderQuotaPill();
    if (!$("quota-modal").classList.contains("hidden")) {
      renderQuotaModal();
    }
    const url = force ? "/hub/api/quota?refresh=1" : "/hub/api/quota";
    return api(url, { timeoutMs: force ? 25000 : 12000 }).then((q) => {
      state.quota = q;
      state.quotaLoading = false;
      renderQuotaPill();
      if (!$("quota-modal").classList.contains("hidden")) {
        renderQuotaModal();
      }
    }).catch((err) => {
      state.quotaLoading = false;
      renderQuotaPill();
      if (!$("quota-modal").classList.contains("hidden")) {
        $("quota-modal-body").innerHTML = `<div style="padding:18px;color:var(--red);font-size:13px;">${esc(err.message)}</div>`;
      }
    });
  }

  async function identifyNode() {
    if (!nativeClient?.nodeProof) return;
    try {
      const res = await api("/hub/api/client/identity", {method:"POST",body:JSON.stringify(nativeClient.nodeProof)});
      LOCAL_CLIENT_NODE_ID = res.nodeId;
      state.draftNodeId = res.nodeId;
    } catch (err) {
      showToast("无法确认本机节点：" + err.message,"error");
    }
  }
  async function loadAll() {
    composer.readOnly = true;
    await Promise.all([identifyNode(), LinkDrafts.load(state.drafts).catch(() => {
      showToast("无法读取本机草稿，检查浏览器存储权限","error");
    })]);
    try {
      const lastKey = sessionStorage.getItem("agenthub_last_session") || localStorage.getItem("link.lastDraftKey");
      const saved = state.drafts.get(lastKey);
      if (saved?.sessionId) restartSession = saved.sessionId;
      else if (saved) {
        state.draftNodeId = saved.nodeId;
        state.draftProjectDir = saved.projectDir;
      }
    } catch {}
    // 切回上次会话时，先还原新对话的输入，避免用空白输入删掉另一个草稿。
    if (!state.currentSessionId) restoreSessionDraft(null, !restartSession);
    composer.readOnly = false;
    renderNodeStatusBar();
    renderSessions();
    renderTopContext();
    renderMessages("force");
    renderQuotaPill();
    connectRealtime();

    loadSessions();
    loadModels();
    loadFavorites();
    loadNodes();
    loadQuota(false);
  }

  function mergePreviewUrls(serverMsgs) {
    return (serverMsgs || []).map((m) => {
      if (m.role === "user" && state.previewUrls[m.id]) {
        return { ...m, previewUrls: state.previewUrls[m.id] };
      }
      return m;
    });
  }

  function messagesUrl(id) {
    const base = `/hub/api/sessions/${encodeURIComponent(id)}/messages`;
    return `${base}?limit=${state.historyLimits.get(id) || 24}&lite=1`;
  }

  function writeSessionCache(id, msgs, total, hasMore) {
    if (!id) return;
    if (state.sessionCache.has(id)) state.sessionCache.delete(id);
    state.sessionCache.set(id, { messages: msgs, total, hasMore });
    if (state.sessionCache.size > 15) {
      const oldestKey = state.sessionCache.keys().next().value;
      state.sessionCache.delete(oldestKey);
      state.readingPositions.delete(oldestKey);
      state.historyLimits.delete(oldestKey);
    }
  }

  async function loadMoreHistory() {
    const sid = state.currentSessionId;
    if (!sid || state.loadingMoreHistory) return;
    const sc = $("chat-scroll");
    const before = state.messages[0]?.id;
    if (!before) return;
    state.loadingMoreHistory = true;
    renderMessages("none");
    try {
      const res = await api(`/hub/api/sessions/${encodeURIComponent(sid)}/messages?lite=1&limit=24&before=${encodeURIComponent(before)}`);
      if (state.currentSessionId !== sid) return;
      if (state.messages[0]?.id !== before) {
        state.loadingMoreHistory = false;
        renderMessages("none");
        return;
      }
      const anchor = $("messages-wrap").querySelector("[data-msg-id]");
      const oldY = anchor?.getBoundingClientRect().top;
      const prevTop = sc.scrollTop;
      const seen = new Set(state.messages.map((m) => m.id));
      state.messages = [...mergePreviewUrls(res.messages).filter((m) => !seen.has(m.id)), ...state.messages];
      state.historyLimits.set(sid, Math.max(24, state.messages.length));
      state.totalMessages = res.total || state.messages.length;
      state.hasMoreHistory = Boolean(res.hasMore);
      state.loadingMoreHistory = false;
      writeSessionCache(sid, state.messages, state.totalMessages, state.hasMoreHistory);
      renderMessages("none");
      if (anchor?.isConnected) {
        sc.scrollTop = prevTop + anchor.getBoundingClientRect().top - oldY;
        updateScrollBottomBtn();
      }
    } catch (err) {
      if (state.currentSessionId !== sid) return;
      state.loadingMoreHistory = false;
      renderMessages("none");
      showToast(err.message || "加载历史消息失败", "error");
    }
  }

  // 目录只索引已加载的提问和回复正文；用户主动加载更早的记录时复用历史分页。
  const chatIndex = $("chat-index");
  const indexList = $("chat-index-list");
  const indexSearch = $("chat-index-search");
  const indexMore = $("chat-index-more");
  let indexMatches = [];
  let indexSelection = 0;

  function renderIndex(keepPosition = false) {
    if (!chatIndex.open) return;
    const term = indexSearch.value.trim().toLowerCase();
    const offset = keepPosition ? indexList.scrollTop : 0;
    indexMatches = [];
    indexSelection = 0;
    const rows = [];
    for (let i = state.messages.length - 1; i >= 0; i--) {
      const m = state.messages[i];
      const mine = m.role === "user";
      if (!mine && (!term || m.role !== "assistant")) continue;
      const raw = mine ? (m.text || "图片提问") : (m.parts || []).filter((part) => part.type === "text").map((part) => part.text).join(" ");
      const line = raw.replace(/\s+/g, " ").trim();
      const at = term ? line.toLowerCase().indexOf(term) : 0;
      if (at < 0) continue;
      const start = Math.max(0, at - 16);
      const end = at + term.length;
      const preview = (start ? "…" : "") + esc(line.slice(start, at)) +
        (term ? `<mark>${esc(line.slice(at, end))}</mark>` : "") + esc(line.slice(end, end + 100));
      const idx = indexMatches.push(m) - 1;
      rows.push(`<button type="button" class="index-result" data-jump="${idx}">
        <span class="index-role">${mine ? "提问" : "回复"}</span>
        <span class="index-preview">${preview}</span>
        <time>${formatTime(m.createdAt)}</time>
      </button>`);
    }
    const total = state.totalMessages || state.messages.length;
    $("chat-index-summary").textContent = `${rows.length} ${term ? "条匹配" : "次提问"} · 已加载 ${state.messages.length} / ${total} 条消息`;
    indexList.innerHTML = rows.join("") || `<p>${term ? "已加载的消息中没有匹配内容" : "已加载的记录中还没有提问"}</p>`;
    indexList.scrollTop = offset;
    indexMore.hidden = !state.hasMoreHistory;
    indexMore.disabled = state.loadingMoreHistory;
    indexMore.textContent = state.loadingMoreHistory ? "加载中…" : "加载更早的记录";
    if (rows.length) indexList.firstElementChild.classList.add("selected");
  }

  function jumpToTurn(m) {
    const i = state.messages.indexOf(m);
    const id = m.id || (m.role === "user" ? "user-" : "msg-") + i;
    const row = $("messages-wrap").querySelector('[data-msg-id="' + CSS.escape(id) + '"]');
    if (!row) return renderIndex();
    chatIndex.close();
    const sc = $("chat-scroll");
    state.autoScrollLocked = false;
    sc.scrollTop += row.getBoundingClientRect().top - sc.getBoundingClientRect().top - 16;
    lastChatScrollTop = sc.scrollTop;
    state.autoScrollLocked = isNearBottom(sc);
    updateScrollBottomBtn();
    if (!matchMedia("(prefers-reduced-motion: reduce)").matches) {
      row.animate([{ backgroundColor: "var(--accent-soft)" }, { backgroundColor: "transparent" }], 1450);
    }
  }

  $("chat-index-btn").addEventListener("click", () => {
    closeMenus();
    indexSearch.value = "";
    chatIndex.showModal();
    renderIndex();
    if (window.innerWidth > 768) indexSearch.focus();
  });
  $("chat-index-close").addEventListener("click", () => chatIndex.close());
  $("chat-index-latest").addEventListener("click", () => {
    chatIndex.close();
    scrollChatToBottom();
  });
  chatIndex.addEventListener("click", (e) => {
    if (e.target !== chatIndex) return;
    const box = chatIndex.getBoundingClientRect();
    if (e.clientX < box.left || e.clientX > box.right || e.clientY < box.top || e.clientY > box.bottom) chatIndex.close();
  });
  chatIndex.addEventListener("close", () => {
    indexMatches = [];
    indexList.replaceChildren();
  });
  indexList.addEventListener("click", (e) => {
    const item = e.target.closest("[data-jump]");
    if (item) jumpToTurn(indexMatches[Number(item.dataset.jump)]);
  });
  indexSearch.addEventListener("input", () => renderIndex());
  indexSearch.addEventListener("keydown", (e) => {
    if (e.isComposing || e.keyCode === 229 || !indexMatches.length) return;
    if (e.key === "Enter") {
      e.preventDefault();
      jumpToTurn(indexMatches[indexSelection]);
    } else if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      e.preventDefault();
      indexList.children[indexSelection].classList.remove("selected");
      indexSelection = Math.max(0, Math.min(indexMatches.length - 1, indexSelection + (e.key === "ArrowUp" ? -1 : 1)));
      const next = indexList.children[indexSelection];
      next.classList.add("selected");
      next.scrollIntoView({ block: "nearest" });
    }
  });
  indexMore.addEventListener("click", async () => {
    const loading = loadMoreHistory();
    renderIndex(true);
    await loading;
    renderIndex(true);
  });

  function saveReadingPosition() {
    const sid = state.currentSessionId;
    if (!sid) return;
    const sc = $("chat-scroll");
    if (isNearBottom(sc)) state.readingPositions.delete(sid);
    else state.readingPositions.set(sid, sc.scrollTop);
  }

  async function selectSession(id) {
    const isSwitching = id !== state.currentSessionId;
    if (isSwitching) $("chat-index").close();
    saveReadingPosition();
    saveCurrentDraft();
    state.currentSessionId = id;
    if (isSwitching) {
      closeBgTaskDrawer();
      state.loadingMoreHistory = false;
      state.busySendOverride = "";
      const curS = currentSession();
      state.streaming = Boolean(curS?.busy);
      state.activeTasks = Array.isArray(curS?.activeTasks) ? curS.activeTasks : [];
      state.queuedItems = Array.isArray(curS?.queuedItems) ? curS.queuedItems : [];
      ensureSessionGroupExpanded(id);
    }
    state.streamStartedAt = 0;
    try { sessionStorage.setItem("agenthub_last_session", id); } catch {}
    state.autoScrollLocked = true;
    closeMobileDrawer();
    restoreSessionDraft(id);
    renderSessions();
    renderTopContext();
    subscribeSessionWS(id);

    const wrap = $("messages-wrap");
    const cached = state.sessionCache.get(id);
    let skelTimer = null;
    if (cached) {
      state.messages = cached.messages;
      state.totalMessages = cached.total;
      state.hasMoreHistory = cached.hasMore;
      const sess = currentSession();
      state.streaming = Boolean(sess && sess.busy);
      if (state.streaming) {
        state.streamStartedAt = (sess && sess.busyStartedAt) || Date.now();
        startLiveTimer();
      } else {
        stopLiveTimer();
      }
      const position = state.readingPositions.get(id);
      state.autoScrollLocked = position === undefined;
      renderMessages(state.autoScrollLocked ? "force" : "none");
      if (position !== undefined) {
        $("chat-scroll").scrollTop = position;
        updateScrollBottomBtn();
      }
    } else if (wrap) {
      state.hasMoreHistory = false;
      state.totalMessages = 0;
      $("welcome-view").classList.add("hidden");
      skelTimer = setTimeout(() => {
        if (state.currentSessionId === id) {
          wrap.innerHTML = renderChatSkeleton();
        }
      }, 120);
    }

    const prevMeta = cached ? getLocalSyncMeta() : null;
    const prevBusy = state.streaming;
    const prevHasMore = state.hasMoreHistory;

    try {
      const res = await api(messagesUrl(id));
      clearTimeout(skelTimer);
      if (state.currentSessionId !== id) return;
      const freshMsgs = mergePreviewUrls(res.messages);
      const total = typeof res.total === "number" ? res.total : freshMsgs.length;
      const hasMore = Boolean(res.hasMore);
      const freshLastId = freshMsgs.length ? (freshMsgs[freshMsgs.length - 1].id || "") : "";
      state.messages = freshMsgs;
      state.totalMessages = total;
      state.hasMoreHistory = hasMore;
      writeSessionCache(id, freshMsgs, total, hasMore);
      if (res.session && !state.sessions.some((s) => s.id === id)) {
        state.detachedSession = res.session;
      } else {
        state.detachedSession = null;
      }
      const sess = currentSession();
      const isBusy = typeof res.busy === "boolean" ? res.busy : Boolean(sess && sess.busy);
      const nextActiveTasks = Array.isArray(res.session?.activeTasks) ? res.session.activeTasks : (isBusy ? (sess?.activeTasks || []) : []);
      const nextQueuedItems = Array.isArray(res.session?.queuedItems) ? res.session.queuedItems : [];
      if (sess) {
        sess.busy = isBusy;
        sess.activeTasks = nextActiveTasks;
        sess.queuedItems = nextQueuedItems;
        sess.queuedCount = nextQueuedItems.length;
        if (res.busyStartedAt) sess.busyStartedAt = res.busyStartedAt;
      }
      state.streaming = isBusy;
      state.activeTasks = nextActiveTasks;
      state.queuedItems = nextQueuedItems;
      if (isBusy) {
        state.streamStartedAt = res.busyStartedAt || (sess && sess.busyStartedAt) || state.streamStartedAt || Date.now();
        startLiveTimer();
      } else {
        stopLiveTimer();
      }
      renderSessions();
      renderTopContext();
      const nextSig = calcLocalLastContentSig();
      const needRender = !cached ||
        freshLastId !== prevMeta.lastMessageID ||
        total !== prevMeta.messageCount ||
        nextSig !== prevMeta.lastContentSig ||
        isBusy !== prevBusy ||
        hasMore !== prevHasMore;
      if (needRender) {
        renderMessages(cached ? "none" : "force");
      } else {
        updateSendButton();
      }
      requestAnimationFrame(() => { if (id === state.currentSessionId) workView.visit(true); });
      return true;
    } catch (err) {
      clearTimeout(skelTimer);
      if (!cached && state.currentSessionId === id && wrap) {
        wrap.innerHTML = `<div class="msg-row error"><div class="bubble-error">${esc(err.message || "加载对话失败")}</div></div>`;
      }
    }
  }

  function startNewChat(nodeId, projectDir) {
    $("chat-index").close();
    closeBgTaskDrawer();
    saveReadingPosition();
    saveCurrentDraft();
    if (typeof nodeId === "string" && nodeId) {
      state.draftNodeId = nodeId;
    }
    if (typeof projectDir === "string") {
      state.draftProjectDir = projectDir;
    }
    state.currentSessionId = null;
    state.loadingMoreHistory = false;
    state.detachedSession = null;
    try { sessionStorage.removeItem("agenthub_last_session"); } catch {}
    state.messages = [];
    state.streaming = false;
    state.activeTasks = [];
    state.queuedItems = [];
    state.busySendOverride = "";
    stopLiveTimer();
    state.autoScrollLocked = true;
    closeMobileDrawer();
    restoreSessionDraft(null);
    renderSessions();
    renderTopContext();
    renderMessages("force");
    $("composer-input").focus();
  }
  window.__agentHubNewChat = () => startNewChat();

  function ensureAssistantMsg(msgId) {
    let m = state.messages.find((x) => x.id === msgId);
    if (!m) {
      m = { id: msgId, role: "assistant", createdAt: Date.now(), parts: [] };
      state.messages.push(m);
    }
    return m;
  }

  function syncSessionBusy(sessionID, busy, outcome = "") {
    const s = state.sessions.find((x) => x.id === sessionID);
    const nextBusy = Boolean(busy);
    if (nextBusy) {
      markBusyWatch(sessionID, true);
    } else if (s?.busy || state.busyWatch.has(sessionID)) {
      if (!state.busyWatch.has(sessionID)) markBusyWatch(sessionID, true);
      markBusyWatch(sessionID, false, outcome || s?.outcome || "succeeded");
    }
    if (s && Boolean(s.busy) !== nextBusy) {
      s.busy = nextBusy;
      if (!nextBusy && outcome) s.outcome = outcome;
      renderSessions();
    }
    return s;
  }

  function mergePartialSnapshot(incoming) {
    if (!Array.isArray(incoming) || !incoming.length) return;
    const normalized = mergePreviewUrls(incoming);
    if (!state.messages.length) {
      state.messages = normalized;
      return;
    }
    const rebuildIndex = () => {
      const m = new Map();
      state.messages.forEach((msg, idx) => { if (msg.id) m.set(msg.id, idx); });
      return m;
    };
    let byId = rebuildIndex();

    for (let i = 0; i < normalized.length; i++) {
      const m = normalized[i];
      if (m.id && byId.has(m.id)) {
        const existingIdx = byId.get(m.id);
        const prev = state.messages[existingIdx];
        state.messages[existingIdx] = {
          ...m,
          previewUrls: (m.previewUrls && m.previewUrls.length) ? m.previewUrls : (prev ? prev.previewUrls : undefined),
        };
        continue;
      }
      if (m.role === "user") {
        let localIdx = -1;
        for (let j = state.messages.length - 1; j >= 0; j--) {
          const x = state.messages[j];
          if (x && x.role === "user" && x.id && x.id.startsWith("local-")) {
            const sameText = (x.text || "").trim() === (m.text || "").trim();
            const recentTail = (j >= state.messages.length - 2) && (Date.now() - (x.createdAt || 0) < 20000);
            if (sameText || recentTail) {
              localIdx = j;
              break;
            }
          }
        }
        if (localIdx >= 0) {
          const prev = state.messages[localIdx];
          state.messages[localIdx] = {
            ...m,
            previewUrls: (m.previewUrls && m.previewUrls.length) ? m.previewUrls : prev.previewUrls,
          };
          byId = rebuildIndex();
          continue;
        }
        // 若同一轮后续消息已在列表中，则将遗漏的 user 消息插回其前方，绝不追加到回复末尾
        const nextMsg = normalized[i + 1];
        if (nextMsg && nextMsg.id && byId.has(nextMsg.id)) {
          const anchorIdx = byId.get(nextMsg.id);
          const beforeAnchor = anchorIdx > 0 ? state.messages[anchorIdx - 1] : null;
          if (beforeAnchor && beforeAnchor.role === "user" && (beforeAnchor.text || "").trim() === (m.text || "").trim()) {
            state.messages[anchorIdx - 1] = {
              ...m,
              previewUrls: (m.previewUrls && m.previewUrls.length) ? m.previewUrls : beforeAnchor.previewUrls,
            };
          } else {
            state.messages.splice(anchorIdx, 0, m);
          }
          byId = rebuildIndex();
          continue;
        }
      } else if (m.role === "assistant") {
        let pendingIdx = -1;
        for (let j = state.messages.length - 1; j >= 0; j--) {
          const x = state.messages[j];
          if (x && x.role === "assistant" && (x.pending || (x.id && x.id.startsWith("pending-")))) {
            pendingIdx = j;
            break;
          }
        }
        if (pendingIdx >= 0) {
          state.messages[pendingIdx] = m;
          byId = rebuildIndex();
          continue;
        }
      }
      state.messages.push(m);
      byId = rebuildIndex();
    }
  }

  let sessionSyncInFlight = false;
  let lastResumeSyncAt = 0;
  let lastStreamDeltaAt = 0;
  let listRefreshTimer = null;

  function scheduleLoadSessions() {
    if (listRefreshTimer) return;
    listRefreshTimer = setTimeout(() => {
      listRefreshTimer = null;
      if (state.authenticated) loadSessions();
    }, 220);
  }

  function calcLocalLastContentSig() {
    if (!state.messages.length) return 0;
    const m = state.messages[state.messages.length - 1];
    if (!m || m.pending) return 0;
    const parts = Array.isArray(m.parts) ? m.parts : [];
    // 与后端 ws.go calcLastMessageSignature 保持一致（不计入 lite 已裁剪的 p.output）
    let sig = (m.text || "").length + parts.length * 100;
    for (const p of parts) {
      sig += (p.text || "").length;
      if (p.status === "completed" || p.status === "error") sig += 50;
    }
    return sig;
  }

  function getLocalSyncMeta() {
    let lastServerId = "";
    for (let i = state.messages.length - 1; i >= 0; i--) {
      const m = state.messages[i];
      if (!m || !m.id || m.pending || m.id.startsWith("local-") || m.id.startsWith("pending-")) continue;
      lastServerId = m.id;
      break;
    }
    const localCount = typeof state.totalMessages === "number" && state.totalMessages > 0
      ? state.totalMessages
      : state.messages.filter((m) => m && m.id && !m.pending && !m.id.startsWith("local-") && !m.id.startsWith("pending-")).length;
    return { lastMessageID: lastServerId, messageCount: localCount, lastContentSig: calcLocalLastContentSig() };
  }

  function syncCurrentSessionMessages(sid, scrollOnNew = true) {
    if (!sid || sid !== state.currentSessionId || !state.authenticated) return;
    if (state.sending || sessionSyncInFlight) return;
    sessionSyncInFlight = true;
    const prevMeta = getLocalSyncMeta();
    const prevBusy = state.streaming;
    const prevHasMore = state.hasMoreHistory;
    api(messagesUrl(sid))
      .then((r) => {
        if (state.currentSessionId !== sid || state.sending) return;
        const fresh = mergePreviewUrls(r.messages);
        const total = typeof r.total === "number" ? r.total : fresh.length;
        const hasMore = Boolean(r.hasMore);
        const freshLastId = fresh.length ? (fresh[fresh.length - 1].id || "") : "";
        state.messages = fresh;
        state.totalMessages = total;
        state.hasMoreHistory = hasMore;
        lastStreamDeltaAt = Date.now();
        const nextSig = calcLocalLastContentSig();
        const changed = (freshLastId !== prevMeta.lastMessageID) || (total !== prevMeta.messageCount) || (nextSig !== prevMeta.lastContentSig);
        writeSessionCache(sid, fresh, total, hasMore);
        if (Array.isArray(r.session?.activeTasks)) {
          state.activeTasks = r.session.activeTasks;
        } else if (r.busy === false) {
          state.activeTasks = [];
        }
        if (Array.isArray(r.session?.queuedItems)) {
          state.queuedItems = r.session.queuedItems;
        }
        let busyChanged = false;
        if (typeof r.busy === "boolean") {
          busyChanged = (r.busy !== prevBusy);
          state.streaming = r.busy;
          if (r.busy) {
            if (r.busyStartedAt) state.streamStartedAt = r.busyStartedAt;
            startLiveTimer();
          } else {
            stopLiveTimer();
          }
          syncSessionBusy(sid, r.busy);
          updateSendButton();
        }
        if (changed || busyChanged || hasMore !== prevHasMore) {
          renderMessages((scrollOnNew && changed && state.autoScrollLocked) ? "auto" : "none");
        } else if (state.streaming) {
          refreshLivePhaseDOM();
        }
      })
      .catch(() => {})
      .finally(() => {
        sessionSyncInFlight = false;
      });
  }

  function reconcileServerSyncState(d) {
    if (!d || !d.sessionID || d.sessionID !== state.currentSessionId || state.sending) return;
    if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
    if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
    renderConcurrentTaskBar();
    const meta = getLocalSyncMeta();
    const serverLastId = d.lastMessageID || "";
    const serverCount = typeof d.messageCount === "number" ? d.messageCount : -1;
    const serverSig = typeof d.lastContentSig === "number" ? d.lastContentSig : -1;
    const serverBusy = typeof d.busy === "boolean" ? d.busy : null;
    const missedMsg = (serverLastId && serverLastId !== meta.lastMessageID) ||
      (serverCount >= 0 && serverCount !== meta.messageCount) ||
      (serverSig >= 0 && serverSig !== meta.lastContentSig);
    const busyMismatch = serverBusy !== null && serverBusy !== Boolean(state.streaming);
    if (missedMsg || busyMismatch) {
      syncCurrentSessionMessages(d.sessionID, true);
    }
  }

  // 进行中会话防卡死看门狗：若正在运行（或停在 Connecting）且超过 2.5s 未收到流式增量，自动拉取最新进度，彻底根除假 Connecting！
  setInterval(() => {
    if (!state.authenticated || !state.currentSessionId || state.sending) return;
    const lastMsg = state.messages[state.messages.length - 1];
    const stuckConnecting = Boolean(lastMsg && lastMsg.role === "assistant" && (lastMsg.pending || (!lastMsg.parts || lastMsg.parts.length === 0)));
    if ((state.streaming || stuckConnecting) && (Date.now() - lastStreamDeltaAt > 2500)) {
      syncCurrentSessionMessages(state.currentSessionId, true);
    }
  }, 2500);

  function handleSSEEvent(ev) {
    if (!ev || !ev.type) return;
    pulseWsRx();
    const d = ev.data || {};
    if (ev.type === "server.hello") {
      handleServerHello(d.frontendVersion);
      return;
    }
    if (ev.type === "session.list.changed" || ev.type === "continuity.changed") {
      scheduleLoadSessions();
      return;
    }
    if (ev.type === "automations.changed") {
      window.dispatchEvent(new CustomEvent("meshpilot:automations-changed", { detail: d }));
      return;
    }
    if (ev.type === "todos.changed") {
      window.dispatchEvent(new CustomEvent("meshpilot:todos-changed", { detail: d }));
      return;
    }
    if (ev.type === "assistants.changed") {
      window.dispatchEvent(new CustomEvent("meshpilot:assistants-changed", { detail: d }));
      return;
    }
    if (ev.type === "session.status") {
      if (d.sessionID && d.sessionID === state.currentSessionId) {
        const busy = Boolean(d.busy);
        if (!busy && state.sending) {
          return;
        }
        state.streaming = busy;
        if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
        else if (!busy) state.activeTasks = [];
        if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
        if (busy) {
          if (d.busyStartedAt) state.streamStartedAt = d.busyStartedAt;
          startLiveTimer();
        } else {
          stopLiveTimer();
        }
        syncSessionBusy(d.sessionID, busy);
        updateSendButton();
        if (busy) refreshLivePhaseDOM();
        reconcileServerSyncState(d);
      }
      return;
    }
    if (ev.type === "session.snapshot") {
      if (d.sessionID && d.sessionID === state.currentSessionId) {
        const prevCount = state.messages.length;
        const prevLastId = prevCount ? (state.messages[prevCount - 1].id || "") : "";
        if (d.partial) {
          mergePartialSnapshot(d.messages);
        } else {
          state.messages = mergePreviewUrls(d.messages);
        }
        lastStreamDeltaAt = Date.now();
        if (typeof d.total === "number" && d.total >= state.messages.length) {
          state.totalMessages = d.total;
        } else {
          state.totalMessages = Math.max(state.totalMessages || 0, state.messages.length);
        }
        writeSessionCache(d.sessionID, state.messages, state.totalMessages, state.hasMoreHistory);
        const busy = Boolean(d.busy);
        state.streaming = busy;
        if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
        else if (!busy) state.activeTasks = [];
        if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
        if (busy) {
          if (d.busyStartedAt) state.streamStartedAt = d.busyStartedAt;
          startLiveTimer();
        } else {
          stopLiveTimer();
        }
        syncSessionBusy(d.sessionID, busy);
        updateSendButton();
        const nextLastId = state.messages.length ? (state.messages[state.messages.length - 1].id || "") : "";
        const appended = (state.messages.length > prevCount) || (nextLastId !== prevLastId);
        scheduleRenderMessages((appended && state.autoScrollLocked) ? "auto" : "none", null);
      }
      return;
    }

    const sid = d.sessionID;
    if (!sid || sid !== state.currentSessionId) {
      if (ev.type === "session.user.message" || ev.type === "session.execution.started" || ev.type === "session.task.started") {
        state.sessionCache.delete(sid);
        if (!syncSessionBusy(sid, true)) {
          scheduleLoadSessions();
        }
      } else if (ev.type === "session.execution.succeeded" || ev.type === "session.execution.failed" || ev.type === "session.execution.interrupted") {
        state.sessionCache.delete(sid);
        const stillBusy = Number(d.remainingActive || 0) > 0 || Boolean(d.hasCoalescedNext);
        if (ev.type === "session.execution.succeeded" && !stillBusy) {
          state.unreadDoneSessions.add(sid);
        }
        const outcome = ev.type.replace("session.execution.", "");
        const bgSess = syncSessionBusy(sid, stillBusy, stillBusy ? "" : outcome);
        renderSessions();
        if (ev.type === "session.execution.succeeded" && !stillBusy && bgSess && bgSess.title) {
          const tag = d.parallel && d.taskLabel ? ` · ${d.taskLabel}` : "";
          showToast(`「${bgSess.title}${tag}」已回复 · 点击查看`, "success", 3600, () => selectSession(sid));
        }
        scheduleLoadSessions();
      } else if (ev.type === "session.task.finished") {
        state.sessionCache.delete(sid);
        if (d.status === "succeeded") {
          state.unreadDoneSessions.add(sid);
          const lbl = d.taskLabel ? `「${d.taskLabel}」` : "后台任务";
          showToast(`${lbl}已完成 · 点击查看`, "success", 4200, () => selectSession(sid));
        }
        renderSessions();
        scheduleLoadSessions();
      } else if (ev.type === "session.queue.changed") {
        scheduleLoadSessions();
      }
      return;
    }

    if (ev.type === "session.task.started" || ev.type === "session.task.finished" || ev.type === "session.queue.changed") {
      if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
      if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
      if (ev.type === "session.task.finished" && d.message) {
        mergePartialSnapshot([d.message]);
        state.totalMessages = Math.max(state.totalMessages || 0, state.messages.length);
        writeSessionCache(sid, state.messages, state.totalMessages, state.hasMoreHistory);
        scheduleRenderMessages(state.autoScrollLocked ? "auto" : "none", null);
      } else if (ev.type === "session.queue.changed") {
        scheduleRenderMessages("none", null);
      }
      if (bgTaskDrawer.open && bgTaskDrawer.sessionId === sid) {
        const hitFinish = ev.type === "session.task.finished" && d.taskID === bgTaskDrawer.taskId;
        const hitStart = ev.type === "session.task.started" && d.task && d.task.taskId === bgTaskDrawer.taskId;
        if (hitFinish || hitStart) {
          fetchBgTaskDetail(true);
        }
      }
      if (hasActiveParallelTasks()) startLiveTimer();
      else if (!state.streaming && !state.sending) stopLiveTimer();
      updateSendButton();
      return;
    }

    if (ev.type === "session.user.message") {
      if (d.message) {
        mergePartialSnapshot([d.message]);
      }
      if (typeof d.messageCount === "number" && d.messageCount > (state.totalMessages || 0)) {
        state.totalMessages = d.messageCount;
      }
      if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
      if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
      // 忙时默认直接插话：落用户气泡并立刻保持流式切换状态，等新轮次秒接管
      if (d.steered) {
        state.streaming = true;
        lastStreamDeltaAt = Date.now();
        state.livePhase = "收到补充，正在采纳并继续…";
        writeSessionCache(sid, state.messages, state.totalMessages || state.messages.length, state.hasMoreHistory);
        startLiveTimer();
        syncSessionBusy(sid, true);
        updateSendButton();
        scheduleRenderMessages("auto", null);
        return;
      }
      // 忙时连发合批消息（显式队列模式兼容）
      if (d.coalesced) {
        writeSessionCache(sid, state.messages, state.totalMessages || state.messages.length, state.hasMoreHistory);
        updateSendButton();
        scheduleRenderMessages(state.autoScrollLocked ? "auto" : "none", null);
        return;
      }
      state.streaming = true;
      state.streamStartedAt = d.busyStartedAt || Date.now();
      lastStreamDeltaAt = Date.now();
      state.livePhase = "收到新消息，主助理正在思考…";
      if (d.assistantMessageID) {
        let targetMsg = null;
        for (let i = state.messages.length - 1; i >= 0; i--) {
          if (state.messages[i] && state.messages[i].role === "assistant" && state.messages[i].pending) {
            targetMsg = state.messages[i];
            break;
          }
        }
        if (targetMsg) {
          targetMsg.id = d.assistantMessageID;
          targetMsg.pending = false;
        } else {
          targetMsg = ensureAssistantMsg(d.assistantMessageID);
        }
        if (d.replyToID) targetMsg.replyToId = d.replyToID;
        if (d.replyPreview) targetMsg.replyPreview = d.replyPreview;
      }
      writeSessionCache(sid, state.messages, state.totalMessages || state.messages.length, state.hasMoreHistory);
      startLiveTimer();
      syncSessionBusy(sid, true);
      updateSendButton();
      scheduleRenderMessages(state.autoScrollLocked ? "auto" : "none", null);
      return;
    }

    if (ev.type === "session.execution.started") {
      if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
      if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
      state.streaming = true;
      state.streamStartedAt = d.busyStartedAt || state.streamStartedAt || Date.now();
      lastStreamDeltaAt = Date.now();
      state.livePhase = "收到补充，正在继续执行…";
      if (d.assistantMessageID) {
        let pendingMsg = null;
        for (let i = state.messages.length - 1; i >= 0; i--) {
          if (state.messages[i] && state.messages[i].role === "assistant" && state.messages[i].pending) {
            pendingMsg = state.messages[i];
            break;
          }
        }
        if (pendingMsg) {
          pendingMsg.id = d.assistantMessageID;
          pendingMsg.pending = false;
        } else {
          ensureAssistantMsg(d.assistantMessageID);
        }
      }
      startLiveTimer();
      refreshLivePhaseDOM();
      syncSessionBusy(sid, true);
      updateSendButton();
      scheduleRenderMessages(state.autoScrollLocked ? "auto" : "none", null);
      return;
    }

    if (ev.type === "session.execution.succeeded" || ev.type === "session.execution.failed" || ev.type === "session.execution.interrupted") {
      const hasNext = Boolean(d.hasCoalescedNext);
      if (Array.isArray(d.activeTasks)) state.activeTasks = d.activeTasks;
      if (Array.isArray(d.queuedItems)) state.queuedItems = d.queuedItems;
      state.streaming = hasNext;
      lastStreamDeltaAt = Date.now();
      if (hasNext) {
        // 紧接着将由插话/补充轮次无缝接管，跳过瞬态全量覆盖，避免刚发出的补充气泡与思考占位闪烁
        syncSessionBusy(sid, true);
        updateSendButton();
        scheduleRenderMessages("none", null);
        return;
      }
      stopLiveTimer();
      state.messages = state.messages.filter((m) => !(m.pending && (!m.parts || !m.parts.length)));
      const outcome = ev.type.replace("session.execution.", "");
      syncSessionBusy(sid, false, outcome);
      updateSendButton();
      Promise.all([
        api(messagesUrl(sid)),
        api("/hub/api/sessions"),
      ]).then(([mr, sr]) => {
        if (state.currentSessionId === sid) {
          const fresh = mergePreviewUrls(mr.messages);
          const total = typeof mr.total === "number" ? mr.total : fresh.length;
          const hasMore = Boolean(mr.hasMore);
          state.messages = fresh;
          state.totalMessages = total;
          state.hasMoreHistory = hasMore;
          writeSessionCache(sid, fresh, total, hasMore);
          if (Array.isArray(mr.session?.activeTasks)) state.activeTasks = mr.session.activeTasks;
          if (Array.isArray(mr.session?.queuedItems)) state.queuedItems = mr.session.queuedItems;
          if (typeof mr.busy === "boolean") {
            state.streaming = mr.busy;
            if (mr.busy) startLiveTimer();
            else stopLiveTimer();
          }
          renderMessages(state.autoScrollLocked ? "auto" : "none");
        }
        applySessions(sr.sessions);
        requestAnimationFrame(() => workView.visit());
        renderSessions();
      }).catch(() => {
        setTimeout(() => {
          if (state.currentSessionId === sid) syncCurrentSessionMessages(sid, true);
        }, 1500);
      });
      loadQuota(false);
      return;
    }

    if (!state.streaming) {
      state.streaming = true;
      startLiveTimer();
      syncSessionBusy(sid, true);
      updateSendButton();
    }

    const msgId = d.assistantMessageID;
    if (!msgId) return;
    lastStreamDeltaAt = Date.now();
    const lastMsg = state.messages[state.messages.length - 1];
    let upgradedPending = false;
    if (lastMsg && lastMsg.role === "assistant" && lastMsg.pending) {
      const oldId = lastMsg.id;
      lastMsg.id = msgId;
      lastMsg.pending = false;
      const wrap = $("messages-wrap");
      const escapedOld = (typeof CSS !== "undefined" && CSS.escape) ? CSS.escape(oldId) : oldId;
      const row = wrap ? wrap.querySelector(`.msg-row.assistant[data-msg-id="${escapedOld}"]`) : null;
      if (row) row.dataset.msgId = msgId;
      upgradedPending = true;
    }
    const existed = upgradedPending || state.messages.some((x) => x.id === msgId);
    const m = ensureAssistantMsg(msgId);
    state.livePhase = "";

    if (ev.type === "session.reasoning.started") {
      const tail = m.parts[m.parts.length - 1];
      if (!tail || tail.type !== "reasoning" || tail.text) {
        m.parts.push({ type: "reasoning", text: "" });
      }
    } else if (ev.type === "session.reasoning.delta") {
      // 仅追加到末尾同类型段落；若中间穿插了正文或工具则自然新开一段，保持真实时间线
      let tail = m.parts[m.parts.length - 1];
      if (!tail || tail.type !== "reasoning") {
        tail = { type: "reasoning", text: "" };
        m.parts.push(tail);
      }
      tail.text += (d.delta || "");
    } else if (ev.type === "session.text.started") {
      const tail = m.parts[m.parts.length - 1];
      if (!tail || tail.type !== "text" || tail.text) {
        m.parts.push({ type: "text", text: "" });
      }
    } else if (ev.type === "session.text.delta") {
      let tail = m.parts[m.parts.length - 1];
      if (!tail || tail.type !== "text") {
        tail = { type: "text", text: "" };
        m.parts.push(tail);
      }
      tail.text += (d.delta || "");
    } else if (ev.type === "session.text.ended" && d.text) {
      let tail = m.parts[m.parts.length - 1];
      if (!tail || tail.type !== "text") {
        tail = { type: "text", text: d.text };
        m.parts.push(tail);
      } else {
        tail.text = d.text;
      }
    } else if (ev.type === "session.tool.input.started" || ev.type === "session.tool.called") {
      let tp = m.parts.find((p) => p.type === "tool" && p.toolId === d.id);
      if (!tp) {
        tp = { type: "tool", toolId: d.id, toolName: "工具执行", status: "running" };
        m.parts.push(tp);
      }
      if (d.input) tp.input = d.input;
    } else if (ev.type === "session.tool.progress") {
      const tp = m.parts.find((p) => p.type === "tool" && p.toolId === d.id);
      if (tp && d.metadata && Array.isArray(d.metadata.toolCalls)) {
        tp.subTools = d.metadata.toolCalls.map((t) => t.tool).filter(Boolean);
        if (tp.subTools.length === 1) tp.toolName = tp.subTools[0];
      }
      if (tp && d.input) tp.input = d.input;
    } else if (ev.type === "session.tool.success" || ev.type === "session.tool.error") {
      const tp = m.parts.find((p) => p.type === "tool" && p.toolId === d.id);
      if (tp) {
        tp.status = ev.type === "session.tool.success" ? "completed" : "error";
        if (d.input) tp.input = d.input;
        if (Array.isArray(d.content)) {
          tp.output = d.content.filter((c) => c.type === "text").map((c) => c.text).join("\n");
        }
      }
    }
    scheduleRenderMessages("auto", existed ? msgId : null);
  }

  function closeSSE() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
  }

  function closeRealtime() {
    if (state.wsReconnectTimer) {
      clearTimeout(state.wsReconnectTimer);
      state.wsReconnectTimer = null;
    }
    if (state.wsPingTimer) {
      clearInterval(state.wsPingTimer);
      state.wsPingTimer = null;
    }
    if (state.ws) {
      try { state.ws.onclose = null; state.ws.close(); } catch {}
      state.ws = null;
    }
    closeSSE();
  }

  function subscribeSessionWS(sessionId) {
    if (!sessionId || !state.ws || state.ws.readyState !== WebSocket.OPEN) return;
    try {
      const meta = (sessionId === state.currentSessionId)
        ? getLocalSyncMeta()
        : { lastMessageID: "", messageCount: 0, lastContentSig: 0 };
      state.ws.send(JSON.stringify({
        type: "subscribe",
        sessionID: sessionId,
        lastMessageID: meta.lastMessageID,
        messageCount: meta.messageCount,
        lastContentSig: meta.lastContentSig,
      }));
    } catch {}
  }

  function connectSSEFallback() {
    closeSSE();
    if (!state.authenticated) return;
    state.sseNeedsResync = false;
    const es = new EventSource("/hub/api/events");
    state.eventSource = es;
    es.onopen = () => {
      updateWsStatus("sse");
      if (state.sseNeedsResync) {
        state.sseNeedsResync = false;
        loadSessions();
        loadModels();
        loadNodes();
        loadQuota(false);
        if (state.currentSessionId) selectSession(state.currentSessionId).catch(() => {});
      }
    };
    es.onmessage = (e) => {
      if (!e.data) return;
      try { handleSSEEvent(JSON.parse(e.data)); } catch {}
    };
    es.onerror = () => {
      state.sseNeedsResync = true;
      updateWsStatus("reconnecting");
    };
  }

  function connectRealtime() {
    closeRealtime();
    if (!state.authenticated) return;
    if (typeof WebSocket === "undefined") {
      connectSSEFallback();
      return;
    }
    updateWsStatus(state.wsFailCount > 0 ? "reconnecting" : "connecting");
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const wsUrl = `${proto}//${location.host}/hub/api/ws`;
    const ws = new WebSocket(wsUrl);
    state.ws = ws;

    ws.onopen = () => {
      const wasRetry = state.wsFailCount > 0;
      state.wsFailCount = 0;
      updateWsStatus("connected");
      closeSSE();
      if (state.currentSessionId) {
        subscribeSessionWS(state.currentSessionId);
      }
      const tailMsg = state.messages[state.messages.length - 1];
      const needActiveSync = Boolean(state.streaming || (tailMsg && tailMsg.role === "assistant" && (tailMsg.pending || !tailMsg.parts || tailMsg.parts.length === 0)));
      if (wasRetry) {
        loadSessions();
        loadModels();
        loadNodes();
      }
      if (state.currentSessionId && (wasRetry || needActiveSync)) {
        syncCurrentSessionMessages(state.currentSessionId, true);
      }
      state.wsPingTimer = setInterval(() => {
        if (ws.readyState === WebSocket.OPEN) {
          try {
            ws.send(JSON.stringify({
              type: "ping",
              sessionID: state.currentSessionId || "",
            }));
          } catch {}
        }
      }, 10000);
    };

    ws.onmessage = (e) => {
      if (!e.data) return;
      try {
        const msg = JSON.parse(e.data);
        if (msg.type === "pong") {
          pulseWsRx();
          if (msg.data) reconcileServerSyncState(msg.data);
          return;
        }
        handleSSEEvent(msg);
      } catch {}
    };

    ws.onerror = () => {
      try { ws.close(); } catch {}
    };

    ws.onclose = () => {
      if (state.wsPingTimer) {
        clearInterval(state.wsPingTimer);
        state.wsPingTimer = null;
      }
      if (state.ws === ws) state.ws = null;
      if (!state.authenticated) return;
      state.wsFailCount += 1;
      updateWsStatus("reconnecting");
      if (state.wsFailCount >= 3 && !state.eventSource) {
        connectSSEFallback();
      }
      const delay = Math.min(5000, 500 * Math.pow(2, Math.min(state.wsFailCount - 1, 3)));
      state.wsReconnectTimer = setTimeout(() => {
        if (state.authenticated) connectRealtime();
      }, delay);
    };
  }

  function fileToBase64(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result || ""));
      reader.onerror = () => reject(new Error("读取图片失败"));
      reader.readAsDataURL(file);
    });
  }

  async function submitPromptText(text, uploadedImages = [], previewUrls = [], optimisticText = "", opts = {}) {
    // 发送对象在点击时确定；上传、新建会话等异步步骤不能重新读取当前标签。
    const target = opts.target || { id: state.currentSessionId, model: activeModel() };
    const shouldInterrupt = Boolean(opts.interrupt);
    const dispatchMode = String(opts.dispatchMode || (shouldInterrupt ? "interrupt" : "auto"));
    const isBusySteer = Boolean(opts.wasStreaming && !shouldInterrupt && target.id);
    const nowMs = Date.now();
    const localId = "local-" + nowMs;
    const pendingId = "pending-" + nowMs;

    if (state.currentSessionId === target.id) {
      state.autoScrollLocked = true;
      state.streaming = true;
      if (shouldInterrupt || isBusySteer || !state.streamStartedAt) {
        state.streamStartedAt = Date.now();
      }
      // 无论普通发送、强制打断还是忙时默认插话，都在最底部追加用户气泡与思考占位（清理旧的空占位）
      state.messages = state.messages.filter((m) => !(m.pending && (!m.parts || !m.parts.length)));
      if (isBusySteer) {
        state.livePhase = "已收到补充，正在采纳并继续…";
      } else if (shouldInterrupt) {
        state.livePhase = "正在打断当前步骤并切换新指令…";
      } else {
        state.livePhase = target.id ? "正在建立云端连接…" : "正在创建对话并连接云端…";
      }
      state.messages.push(
        {
          id: localId,
          role: "user",
          text: optimisticText || text,
          previewUrls,
          createdAt: nowMs,
        },
        {
          id: pendingId,
          role: "assistant",
          pending: true,
          createdAt: nowMs,
          parts: [],
        }
      );
      if (state.currentSessionId) syncSessionBusy(state.currentSessionId, true);
      updateSendButton();
      startLiveTimer();
      renderMessages("force");

      const rows = $("messages-wrap").querySelectorAll(".msg-row.user");
      const lastUser = rows[rows.length - 1];
      if (lastUser) lastUser.classList.add("enter-anim");
    }

    try {
      if (!target.id) {
        const titleSeed = text || uploadedImages[0]?.name || "新对话";
        const title = titleSeed.replace(/\s+/g, " ").slice(0, 22);
        const { session } = await api("/hub/api/sessions", {
          method: "POST",
          body: JSON.stringify({ title, nodeId: target.nodeId, projectDir: target.projectDir, model: target.model }),
        });
        if (!state.sessions.some((s) => s.id === session.id)) state.sessions.unshift(session);
        state.sendingSessions.delete(null);
        target.id = session.id;
        state.sendingSessions.add(target.id);
        if (!state.currentSessionId && target.initialKey === draftKey()) {
          state.currentSessionId = target.id;
          writeDraft(target.initialKey, null);
          saveCurrentDraft();
          ensureSessionGroupExpanded(target.id);
          try { sessionStorage.setItem("agenthub_last_session", target.id); } catch {}
          renderTopContext();
          subscribeSessionWS(target.id);
        }
        renderSessions();
      }

      syncSessionBusy(target.id, true);
      if (state.currentSessionId === target.id && !isBusySteer) {
        state.livePhase = shouldInterrupt ? "正在切换新指令…" : "正在发送指令至云端中枢…";
        refreshLivePhaseDOM();
      }
      const promptRes = await api(`/hub/api/sessions/${encodeURIComponent(target.id)}/prompt`, {
        method: "POST",
        body: JSON.stringify({
          text,
          images: uploadedImages,
          model: target.model,
          interrupt: shouldInterrupt,
          dispatchMode,
        }),
      });
      if (promptRes?.userMessageId && previewUrls.length) state.previewUrls[promptRes.userMessageId] = previewUrls;
      if (state.currentSessionId !== target.id) {
        state.sessionCache.delete(target.id);
        return true;
      }
      const localMsg = state.messages.find((m) => m.id === localId);
      if (localMsg && promptRes?.userMessageId) localMsg.id = promptRes.userMessageId;
      if (promptRes?.mode === "steered") {
        state.livePhase = "已收到补充，正在采纳并继续…";
        refreshLivePhaseDOM();
        renderMessages("force");
        updateSendButton();
        return true;
      }
      if (promptRes?.mode === "coalesced") {
        state.messages = state.messages.filter((m) => m.id !== pendingId);
        renderMessages("force");
        updateSendButton();
        return true;
      }
      if (state.messages.some((m) => m.id === pendingId && m.pending)) {
        state.livePhase = "已连上云端大脑，正在唤醒 Agent…";
        refreshLivePhaseDOM();
      }
      return true;
    } catch (err) {
      if (target.id && !isBusySteer) {
        syncSessionBusy(target.id, false);
        state.sessionCache.delete(target.id);
      }
      if (state.currentSessionId === target.id) {
        if (!isBusySteer) {
          state.streaming = false;
          stopLiveTimer();
        }
        state.messages = state.messages.filter((m) => m.id !== pendingId && m.id !== localId);
        state.messages.push({ id: "err-" + Date.now(), role: "error", text: err.message, createdAt: Date.now() });
        renderMessages("force");
        updateSendButton();
      }
      throw err;
    }
  }

  async function handleStop() {
    if (!state.streaming || !state.currentSessionId) return;
    if (Date.now() - state.streamStartedAt < 600) {
      return;
    }
    const sid = state.currentSessionId;
    try {
      await api(`/hub/api/sessions/${encodeURIComponent(sid)}/interrupt`, { method: "POST" });
      syncSessionBusy(sid, false);
      if (state.currentSessionId !== sid) return;
      state.streaming = false;
      state.activeTasks = (state.activeTasks || []).filter((t) => t && t.parallel);
      state.queuedItems = [];
      stopLiveTimer();
      state.messages = state.messages.filter((m) => !(m.pending && (!m.parts || !m.parts.length)));
      updateSendButton();
    } catch (err) {
      showToast(err.message || "中止请求失败", "error");
    }
  }

  async function handleSend() {
    if (state.sending) return false;
    const wasStreaming = Boolean(state.streaming);

    const input = $("composer-input");
    const rawText = input.value.trim();
    const pendingAtts = [...state.attachments];
    if (!rawText && !pendingAtts.length) return;

    const uploadAttachments = pendingAtts.filter((a) => a.kind === "image" || a.kind === "file");
    const text = rawText;

    const target = { id: state.currentSessionId, nodeId: activeNodeId(), projectDir: activeProjectDir(), model: activeModel(), initialKey:draftKey() };
    state.sendingSessions.add(target.id);
    input.value = "";
    input.style.height = "auto";
    state.attachments = [];
    saveCurrentDraft();
    renderAttachments();
    if (!wasStreaming || !state.streamStartedAt) {
      state.streamStartedAt = Date.now();
    }
    const sendNode = findNode(activeNodeId());
    if (sendNode && sendNode.hasLocalMcp && !sendNode.online && LOCAL_CLIENT_NODE_ID && sendNode.id === LOCAL_CLIENT_NODE_ID) {
      state.livePhase = `正在确认本机 (${sendNode.name}) 隧道连接…`;
      startLiveTimer();
      updateSendButton();
      // 若只是旧轮询缓存未刷新或云端残留半死隧道占坑，发送前先即时释放并短等重连，避免误将本机报为离线
      await triggerNodeRecover(sendNode.id, { manual: false, bypassCooldown: true, waitAfterEvictMs: 2600 });
    }
    if (uploadAttachments.length) {
      state.livePhase = uploadAttachments.some((a) => a.kind === "file") ? "正在上传附件文件…" : "正在上传附件图片…";
      startLiveTimer();
    }
    updateSendButton();
    const uploadedImages = [];
    const previewUrls = [];
    try {
      for (const att of uploadAttachments) {
        const fd = new FormData();
        fd.append("file", att.file, att.name);
        const res = await api("/hub/api/uploads", {
          method: "POST",
          timeoutMs: 60000,
          body: fd,
        });
        const resolvedKind = res.kind || att.kind;
        uploadedImages.push({ name: res.name || att.name, path: res.path, kind: resolvedKind });
        if (att.kind === "image" && att.previewUrl) previewUrls.push(att.previewUrl);
      }

      const attTags = uploadedImages.map((a) => (a.kind === "file" ? `[文件: ${a.name}]` : `[图片: ${a.name}]`)).join(" ");
      const optimisticText = text && attTags ? `${text}\n${attTags}` : (text || attTags);
      return await submitPromptText(text, uploadedImages, previewUrls, optimisticText, {
        interrupt: false,
        wasStreaming,
        dispatchMode: "auto",
        target,
      });
    } catch (err) {
      const key = target.id || target.initialKey;
      const draft = state.drafts.get(key);
      writeDraft(key, {
        sessionId:target.id, nodeId:target.nodeId, projectDir:target.projectDir, updatedAt:Date.now(),
        text: [text, draft?.text].filter(Boolean).join("\n"),
        attachments: [...pendingAtts, ...(draft?.attachments || [])],
      });
      if (key === draftKey()) {
        if (!state.streaming) stopLiveTimer();
        restoreSessionDraft(target.id);
      }
      renderSessions();
      showToast(`${err.message || "发送失败"}，已保留原会话草稿`, "error");
      return false;
    } finally {
      state.sendingSessions.delete(target.id);
      updateSendButton();
    }
  }

  async function regenerateFromMessage(mIdx) {
    if (state.streaming || !state.currentSessionId) return;
    let userText = "";
    for (let i = mIdx - 1; i >= 0; i--) {
      if (state.messages[i] && state.messages[i].role === "user" && state.messages[i].text) {
        userText = state.messages[i].text;
        break;
      }
    }
    if (!userText) {
      showToast("未找到可重试的上一条提问", "error");
      return;
    }
    await submitPromptText(userText, [], [], userText).catch((err) => showToast(err.message, "error"));
  }

  function renderAttachments() {
    const bar = $("attachment-bar");
    if (!state.attachments.length) {
      bar.classList.add("hidden");
      bar.innerHTML = "";
      updateSendButton();
      return;
    }
    bar.classList.remove("hidden");
    bar.innerHTML = state.attachments.map((a, i) => {
      if (a.kind === "image") {
        return `
          <span class="attach-img-chip" title="${esc(a.name)}">
            <img src="${esc(a.previewUrl)}" class="attach-thumb" data-lightbox-src="${esc(a.previewUrl)}" alt="" />
            <span class="attach-img-name">${esc(a.name)}</span>
            <button type="button" data-rm-att="${i}" class="attach-rm-btn">✕</button>
          </span>
        `;
      }
      if (a.kind === "file") {
        const sz = formatAttachmentSize(a.size || 0);
        return `<span class="attach-chip" title="${esc(a.name)}">📎 ${esc(a.name)}${sz ? ` (${esc(sz)})` : ""} <button type="button" data-rm-att="${i}" class="attach-rm-btn">✕</button></span>`;
      }
      return `<span class="attach-chip">${esc(a.name)} <button type="button" data-rm-att="${i}" class="attach-rm-btn">✕</button></span>`;
    }).join("");
    updateSendButton();
  }

  function closeMenus() {
    $("node-menu").classList.add("hidden");
    $("model-menu").classList.add("hidden");
    if ($("effort-menu")) $("effort-menu").classList.add("hidden");
    if ($("sheet-backdrop")) $("sheet-backdrop").classList.add("hidden");
    ["pill-node", "pill-model", "pill-effort"].forEach((id) => {
      const btn = $(id);
      if (btn) btn.classList.remove("menu-open");
    });
  }

  function positionMenu(anchorEl, menuEl) {
    // 脱离祖先包含块统一挂载到 body，按视口自动判断向上或向下弹出（适配底部输入栏控件）
    if (menuEl && menuEl.parentElement !== document.body) {
      document.body.appendChild(menuEl);
    }
    if (window.innerWidth <= 768) {
      menuEl.style.left = "";
      menuEl.style.top = "";
      menuEl.style.transformOrigin = "";
      if ($("sheet-backdrop")) $("sheet-backdrop").classList.remove("hidden");
      return;
    }
    const rect = anchorEl.getBoundingClientRect();
    const menuW = menuEl.offsetWidth || (menuEl.classList.contains("popover-model") ? 300 : 220);
    const menuH = menuEl.offsetHeight || 260;
    const left = Math.max(8, Math.min(rect.left, window.innerWidth - menuW - 8));
    const spaceBelow = window.innerHeight - rect.bottom - 10;
    const spaceAbove = rect.top - 10;
    let top;
    if (spaceBelow < menuH && spaceAbove > spaceBelow) {
      top = Math.max(8, rect.top - menuH - 6);
      menuEl.style.transformOrigin = "bottom left";
    } else {
      top = Math.min(window.innerHeight - menuH - 8, rect.bottom + 6);
      menuEl.style.transformOrigin = "top left";
    }
    menuEl.style.left = Math.round(left) + "px";
    menuEl.style.top = Math.round(Math.max(8, top)) + "px";
  }

  function openNodeMenu(remoteOnly = false) {
    const menu = $("node-menu");
    const anchor = remoteOnly ? "rdp-open-btn" : "pill-node";
    const wasOpen = !menu.classList.contains("hidden") && menu.dataset.anchor === anchor;
    closeMenus();
    if (wasOpen) return;
    menu.dataset.anchor = anchor;
    if (remoteOnly) {
      const nodes = getRemoteControlNodes();
      if (!nodes.length) return showToast("当前没有其他可远控的电脑", "warn");
      menu.innerHTML = '<div class="rdp-target-caption">仅打开远控，不切换对话设备</div>' + nodes.map((n) =>
        `<button type="button" class="menu-item" data-open-rdp="${esc(n.id)}">
          <span><span class="dot ${n.rdpOnline ? "online" : "offline"}"></span> ${esc(n.name)}</span>
          <span class="menu-item-sub">${n.rdpOnline ? "就绪" : n.online ? "待连接" : "离线"}</span>
        </button>`).join("");
      menu.classList.remove("hidden");
      positionMenu($(anchor), menu);
      return;
    }
    const cur = activeNodeId();
    // 桌面端将本地电脑排在最前并明确标注，且本机行不显示「远程桌面」按钮（手机端 LOCAL_CLIENT_NODE_ID 为 null，完全照旧）
    const orderedNodes = state.nodes.slice().sort((a, b) => {
      const aLocal = isLocalClientNode(a.id) ? 0 : 1;
      const bLocal = isLocalClientNode(b.id) ? 0 : 1;
      return aLocal - bLocal;
    });
    menu.innerHTML = orderedNodes.map((n) => {
      const isSelf = isLocalClientNode(n.id);
      const labelHtml = isSelf
        ? `本地电脑 <span class="menu-item-sub">· ${esc(n.name || n.id)}</span>`
        : esc(n.name || n.id);
      const canRemote = n.supportsRdp && !isSelf;
      return `
      <div class="menu-item ${n.id === cur ? "active" : ""}" data-pick-node="${esc(n.id)}">
        <span><span class="dot ${n.online ? "online" : "offline"}"></span> ${labelHtml}</span>
        <span class="node-menu-right">
          ${canRemote ? `<button type="button" class="node-rdp-chip ${n.rdpOnline ? "online" : ""}" data-open-rdp="${esc(n.id)}" title="打开 ${esc(n.name)} 远程桌面">远程桌面</button>` : ""}
          <span class="menu-item-sub">${esc(n.online ? "在线" : "离线")}</span>
        </span>
      </div>`;
    }).join("") + `
      <div class="node-menu-divider"></div>
      <div class="menu-item node-menu-manage" data-open-devices="1">
        <span>＋ 管理设备 / 命名与接入…</span>
      </div>`;
    $("pill-node").classList.add("menu-open");
    menu.classList.remove("hidden");
    positionMenu($("pill-node"), menu);
  }

  function renderModelEffortBar() {
    const sec = $("model-effort-section");
    if (!sec) return;
    const { family, effort } = findModelFamilyAndEffort(activeModel());
    if (!family) {
      sec.classList.add("hidden");
      sec.innerHTML = "";
      return;
    }
    const adjustable = family.variants.filter((v) => Boolean(v.effort));
    sec.classList.remove("hidden");
    if (!adjustable.length) {
      sec.innerHTML = `
        <div class="effort-label"><span>思考深度</span><span>固定预设</span></div>
        <div class="effort-fixed-note">CLI 版 Orchestrator 采用固定推理深度协同（桌面端才支持独立调 Planner/Executor 档位）。</div>
      `;
      return;
    }
    const btns = adjustable.map((v) => {
      const act = v.effort === effort ? "active" : "";
      return `<button type="button" class="effort-seg-btn ${act}" data-pick-effort-provider="${esc(v.providerID)}" data-pick-effort-id="${esc(v.id)}">${esc(EFFORT_LABELS[v.effort] || v.effort)}</button>`;
    }).join("");
    sec.innerHTML = `
      <div class="effort-label"><span>思考深度</span><span>${esc(EFFORT_LABELS[effort] || effort)}</span></div>
      <div class="effort-seg">${btns}</div>
    `;
  }

  function renderModelList(filter = "") {
    if (!state.models.length) {
      if (state.modelsLoading) {
        $("model-list").innerHTML = `<div style="padding:12px 10px;color:var(--text-light);font-size:12px;">正在加载可用模型...</div>`;
        return;
      }
      if (state.modelsError) {
        $("model-list").innerHTML = `
          <div style="padding:10px;display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:12px;color:var(--text-muted);">
            <span style="min-width:0;overflow:hidden;text-overflow:ellipsis;" title="${esc(state.modelsError)}">模型加载失败：${esc(state.modelsError)}</span>
            <button type="button" class="menu-retry-btn" data-retry-models="1">重试</button>
          </div>
        `;
        return;
      }
    }
    const kw = filter.trim().toLowerCase();
    const { family: activeFam } = findModelFamilyAndEffort(activeModel());
    const families = getModelFamilies().filter((f) => {
      if (!kw) return true;
      return f.name.toLowerCase().includes(kw) || f.variants.some((v) => v.id.toLowerCase().includes(kw));
    });
    $("model-list").innerHTML = families.map((f) => {
      const act = activeFam && activeFam.key === f.key ? "active" : "";
      const hasEfforts = f.variants.some((v) => Boolean(v.effort));
      const badge = f.providerID === "codex" ? "CLI 试用" : (hasEfforts ? `${f.variants.length} 档思考` : "协同固定");
      return `
        <div class="menu-item ${act}" data-pick-family="${esc(f.key)}">
          <span>${esc(f.name)}</span>
          <span class="menu-item-sub">${esc(badge)}</span>
        </div>
      `;
    }).join("") || `<div style="padding:10px;color:var(--text-light);font-size:12px;">无匹配模型</div>`;
    if (!$("model-menu").classList.contains("hidden")) {
      positionMenu($("pill-model"), $("model-menu"));
    }
  }

  function openModelMenu() {
    const menu = $("model-menu");
    const wasOpen = !menu.classList.contains("hidden");
    closeMenus();
    if (wasOpen) return;
    $("model-search").value = "";
    if (!state.models.length && !state.modelsLoading) {
      loadModels();
    }
    renderModelEffortBar();
    renderModelList("");
    $("pill-model").classList.add("menu-open");
    menu.classList.remove("hidden");
    positionMenu($("pill-model"), menu);
    if (window.innerWidth > 768) {
      $("model-search").focus();
    }
  }

  function openEffortMenu() {
    const menu = $("effort-menu");
    if (!menu) return;
    const wasOpen = !menu.classList.contains("hidden");
    closeMenus();
    if (wasOpen) return;

    const { family, effort } = findModelFamilyAndEffort(activeModel());
    const adjustable = family ? family.variants.filter((v) => Boolean(v.effort)) : [];
    if (!adjustable.length) {
      menu.innerHTML = `<div class="effort-fixed-note" style="padding:6px 8px;">CLI 模式下 <strong>${esc(family?.name || "Orchestrator")}</strong> 思考深度为固定预设（非可调模型）；如需手动控制思考深度，请切换到 Gemini 4 或 Claude 模型。</div>`;
    } else {
      menu.innerHTML = adjustable.map((v) => {
        const act = v.effort === effort ? "active" : "";
        return `
          <div class="menu-item ${act}" data-pick-effort-provider="${esc(v.providerID)}" data-pick-effort-id="${esc(v.id)}">
            <span>思考深度：${esc(EFFORT_LABELS[v.effort] || v.effort)}</span>
            <span class="menu-item-sub">${esc(v.effort)}</span>
          </div>
        `;
      }).join("");
    }
    $("pill-effort").classList.add("menu-open");
    menu.classList.remove("hidden");
    positionMenu($("pill-effort"), menu);
  }

  async function updateContextBinding(patch) {
    if (state.currentSessionId) {
      const sess = currentSession();
      await api(`/hub/api/sessions/${encodeURIComponent(state.currentSessionId)}`, {
        method: "PATCH",
        body: JSON.stringify(patch),
      });
      if (sess) {
        // 切换顶部工作机器或目录前先冻结原左侧归属位置，避免对话在左侧目录树发生漂移
        if ((patch.nodeId !== undefined || patch.projectDir !== undefined) && !sess.homeNodeId) {
          sess.homeNodeId = sess.nodeId || "mac";
          sess.homeProjectDir = sess.projectDir || "";
        }
        if (patch.nodeId !== undefined) sess.nodeId = patch.nodeId;
        if (patch.projectDir !== undefined) sess.projectDir = patch.projectDir;
        if (patch.model !== undefined) sess.model = patch.model;
      }
      renderSessions();
    } else {
      const previousKey = draftKey();
      saveCurrentDraft();
      if (patch.nodeId !== undefined) state.draftNodeId = patch.nodeId;
      if (patch.projectDir !== undefined) state.draftProjectDir = patch.projectDir;
      if (draftKey() !== previousKey) restoreSessionDraft(null);
      if (patch.model !== undefined) state.draftModel = patch.model;
    }
    renderTopContext();
  }

  function collectNodeExistingProjects(nodeId) {
    const map = new Map();
    for (const f of state.favorites) {
      if ((f.nodeId || "mac") !== nodeId || !f.projectDir) continue;
      map.set(f.projectDir, {
        dir: f.projectDir,
        label: f.label || shortDir(f.projectDir),
        count: 0,
        latestAt: 0,
        isFav: true,
        favId: f.id,
      });
    }
    for (const s of state.sessions) {
      if ((s.nodeId || "mac") !== nodeId || !s.projectDir) continue;
      const dir = s.projectDir;
      const cur = map.get(dir) || {
        dir,
        label: shortDir(dir),
        count: 0,
        latestAt: 0,
        isFav: false,
        favId: "",
      };
      cur.count += 1;
      if ((s.updatedAt || 0) > cur.latestAt) cur.latestAt = s.updatedAt || 0;
      map.set(dir, cur);
    }
    const curDir = activeProjectDir();
    return [...map.values()].sort((a, b) => {
      if ((a.dir === curDir) !== (b.dir === curDir)) return a.dir === curDir ? -1 : 1;
      if (a.isFav !== b.isFav) return a.isFav ? -1 : 1;
      if (b.latestAt !== a.latestAt) return b.latestAt - a.latestAt;
      if (b.count !== a.count) return b.count - a.count;
      return a.label.localeCompare(b.label, "zh-CN");
    });
  }

  function renderDirExistingProjects(nodeId) {
    const box = $("dir-existing-list");
    if (!box) return;
    const list = collectNodeExistingProjects(nodeId);
    const curDir = activeProjectDir();
    if (!list.length) {
      box.innerHTML = `<div style="font-size:12px;color:var(--text-light);padding:4px 2px;">该电脑暂无已有项目记录，可在下方浏览并选择文件夹</div>`;
      return;
    }
    box.innerHTML = list.map((p) => {
      const isCur = p.dir === curDir;
      const star = p.isFav ? `<span style="color:var(--amber);" title="已收藏">★</span>` : "";
      const countText = p.count > 0 ? `${p.count} 条对话` : "已收藏";
      return `
        <div class="dir-proj-row ${isCur ? "active" : ""}" data-proj-pick="${esc(p.dir)}" data-proj-node="${esc(nodeId)}" title="${esc(p.dir)}">
          <div class="dir-proj-main">
            ${FOLDER_SVG}
            <div class="dir-proj-text">
              <div class="dir-proj-name">${star}<span>${esc(p.label)}</span>${isCur ? `<span style="font-size:10.5px;color:var(--accent);">当前</span>` : ""}</div>
              <div class="dir-proj-path">${esc(p.dir)}</div>
            </div>
          </div>
          <div class="dir-proj-meta">
            <span class="dir-proj-count">${esc(countText)}</span>
            <button type="button" class="dir-proj-browse" data-proj-browse="${esc(p.dir)}" title="在下方浏览此目录的子文件夹">浏览</button>
          </div>
        </div>
      `;
    }).join("");
  }

  function renderDirFavorites() {
    const sec = $("dir-favs-section");
    const box = $("dir-favs-list");
    if (!box) return;
    const curNode = state.dirBrowser.nodeId || activeNodeId();
    const otherFavs = state.favorites.filter((f) => (f.nodeId || "mac") !== curNode);
    if (!otherFavs.length) {
      if (sec) sec.classList.add("hidden");
      box.innerHTML = "";
      return;
    }
    if (sec) sec.classList.remove("hidden");
    box.innerHTML = otherFavs.map((f) => `
      <span class="fav-chip" data-fav-node="${esc(f.nodeId)}" data-fav-dir="${esc(f.projectDir)}">
        <span>${esc(compactNodeLabel(findNode(f.nodeId)))} · ${esc(f.label)}</span>
        <span data-del-fav="${esc(f.id)}" style="color:var(--text-light);padding:0 2px;">✕</span>
      </span>
    `).join("");
  }

  async function loadDir(nodeId, path) {
    state.dirBrowser.nodeId = nodeId;
    $("dir-modal-node").textContent = findNode(nodeId).name;
    $("dir-list").innerHTML = `<div style="padding:20px;text-align:center;color:var(--text-light);font-size:12.5px;">正在读取目录...</div>`;
    try {
      const q = path ? `?path=${encodeURIComponent(path)}` : "";
      const res = await api(`/hub/api/nodes/${encodeURIComponent(nodeId)}/dirs${q}`);
      state.dirBrowser.path = res.path;
      state.dirBrowser.parent = res.parent;
      $("dir-path-input").value = res.path;
      const dirs = res.dirs || [];
      $("dir-list").innerHTML = dirs.length
        ? dirs.map((d) => `<div class="dir-item" data-dir-enter="${esc(d.path)}">${FOLDER_SVG}<span>${esc(d.name)}</span></div>`).join("")
        : `<div style="padding:20px;text-align:center;color:var(--text-light);font-size:12.5px;">该目录下无子文件夹</div>`;
    } catch (err) {
      $("dir-list").innerHTML = `<div style="padding:16px;color:var(--red);font-size:12.5px;">${esc(err.message)}</div>`;
    }
  }

  function openDirModal() {
    closeMenus();
    const nodeId = activeNodeId();
    state.dirBrowser.nodeId = nodeId;
    $("dir-modal-node").textContent = findNode(nodeId).name;
    renderDirExistingProjects(nodeId);
    renderDirFavorites();
    $("dir-modal").classList.remove("hidden");
    const curDir = activeProjectDir();
    $("dir-path-input").value = curDir || findNode(nodeId).defaultDir || "";
    loadDir(nodeId, curDir);
  }

  function closeDirModal() {
    $("dir-modal").classList.add("hidden");
  }

  let drawerCloseTimer = 0;
  function openMobileDrawer() {
    if (drawerCloseTimer) { clearTimeout(drawerCloseTimer); drawerCloseTimer = 0; }
    const sb = $("sidebar");
    const bd = $("drawer-backdrop");
    sb.classList.remove("dragging");
    sb.style.transform = "";
    bd.classList.remove("dragging", "hidden");
    bd.style.opacity = "";
    requestAnimationFrame(() => {
      sb.classList.add("open");
      bd.classList.add("visible");
    });
  }

  function closeMobileDrawer() {
    if (drawerCloseTimer) { clearTimeout(drawerCloseTimer); drawerCloseTimer = 0; }
    const sb = $("sidebar");
    const bd = $("drawer-backdrop");
    sb.classList.remove("dragging", "open");
    sb.style.transform = "";
    bd.classList.remove("dragging", "visible");
    bd.style.opacity = "";
    drawerCloseTimer = setTimeout(() => {
      if (!sb.classList.contains("open")) {
        bd.classList.add("hidden");
      }
      drawerCloseTimer = 0;
    }, 280);
  }

  function toggleDesktopSidebar() {
    state.sidebarCollapsed = !state.sidebarCollapsed;
    localStorage.setItem("agenthub_sidebar_collapsed", state.sidebarCollapsed ? "1" : "0");
    $("app-view").classList.toggle("sidebar-collapsed", state.sidebarCollapsed);
  }

  window.__agentHubHandleBack = (keyboard = false) => {
    if (LinkFocus.back()) return true;
    if (window.MeshPilotRDP?.handleBack(keyboard)) return true;
    if (!$("node-menu").classList.contains("hidden") || !$("model-menu").classList.contains("hidden") || ($("effort-menu") && !$("effort-menu").classList.contains("hidden"))) {
      closeMenus();
      return true;
    }
    if ($("sidebar").classList.contains("open")) {
      closeMobileDrawer();
      return true;
    }
    return false;
  };

  $("login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    $("login-error").classList.add("hidden");
    const pw = $("login-password").value;
    try {
      await fetch("/hub/api/auth/login", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ password: pw }),
      }).then(async (r) => {
        if (!r.ok) {
          const d = await r.json().catch(() => ({}));
          throw new Error(d.error || "登录失败");
        }
      });
      $("login-password").value = "";
      if (isStandaloneRdp) {
        location.reload();
        return;
      }
      showApp();
      await loadAll();
    } catch (err) {
      $("login-error").textContent = err.message;
      $("login-error").classList.remove("hidden");
    }
  });

  $("logout-btn").addEventListener("click", async () => {
    await fetch("/hub/api/auth/logout", { method: "POST", credentials: "same-origin" });
    showLogin();
  });

  $("theme-btn").addEventListener("click", () => {
    const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
    document.documentElement.dataset.theme = next;
    localStorage.setItem("agenthub_theme", next);
    notifyNativeTheme(next);
    window.dispatchEvent(new CustomEvent("meshpilot:theme-changed", { detail: { theme: next } }));
  });

  $("new-chat-btn").addEventListener("click", () => startNewChat());
  const sessionSearch = $("session-search");
  function resetSessionView() {
    state.searchFocus = "";
    renderSessions();
    $("session-list").scrollTop = 0;
  }
  $("session-views").addEventListener("click", (e) => {
    const mode = e.target.closest("[data-session-view]")?.dataset.sessionView;
    if (!mode) return;
    state.sessionView = mode;
    if (mode === "busy") {
      for (const s of state.sessions) {
        if (s.busy && !s.archived) markBusyWatch(s.id, true);
      }
    }
    if (mode === "projects") sessionSearch.value = "";
    resetSessionView();
  });
  $("session-list").addEventListener("click", (e) => {
    if (e.target.closest("[data-busy-clear]")) {
      e.stopPropagation();
      for (const [id, entry] of [...state.busyWatch.entries()]) {
        if (entry.done) state.busyWatch.delete(id);
      }
      renderSessions();
      return;
    }
    const id = e.target.closest("[data-jump]")?.dataset.jump;
    if (id) selectSession(id);
  });
  sessionSearch.addEventListener("input", resetSessionView);
  sessionSearch.addEventListener("keydown", (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === "Escape" && sessionSearch.value) {
      e.preventDefault();
      e.stopPropagation();
      sessionSearch.value = "";
      resetSessionView();
      return;
    }
    if (!["ArrowDown", "ArrowUp", "Enter"].includes(e.key)) return;
    const rows = Array.from($("session-list").querySelectorAll(".session-item"));
    if (!rows.length) return;
    e.preventDefault();
    const index = rows.findIndex((r) => r.dataset.id === state.searchFocus);
    if (e.key === "Enter") {
      selectSession(rows[Math.max(index, 0)].dataset.id);
      sessionSearch.blur();
      return;
    }
    const n = index < 0 ? (e.key === "ArrowUp" ? rows.length - 1 : 0) :
      (index + rows.length + (e.key === "ArrowUp" ? -1 : 1)) % rows.length;
    rows[index]?.classList.remove("search-focus");
    rows[n].classList.add("search-focus");
    rows[n].scrollIntoView({ block: "nearest" });
    state.searchFocus = rows[n].dataset.id;
  });
  $("menu-btn").addEventListener("click", () => {
    openMobileDrawer();
    window.dispatchEvent(new CustomEvent("meshpilot:automations-changed", { detail: { action: "drawer" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:todos-changed", { detail: { action: "drawer" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:assistants-changed", { detail: { action: "drawer" } }));
  });
  $("drawer-backdrop").addEventListener("click", closeMobileDrawer);
  if ($("sidebar-toggle-btn")) {
    $("sidebar-toggle-btn").addEventListener("click", toggleDesktopSidebar);
  }
  if ($("update-reload-btn")) {
    $("update-reload-btn").addEventListener("click", async () => {
      if (hasLocalWork() && !await openDialog({
        title: "现在刷新界面？",
        message: "刷新会关闭远控，中断发送或丢失未保存的表单编辑。聊天草稿和附件已自动保存在本机。",
        danger: true,
        confirmText: "仍然刷新",
      })) return;
      if (await LinkDrafts.flush()) location.reload();
    });
  }

  const chatScrollEl = $("chat-scroll");
  if (chatScrollEl) {
    // 用户主动向上滚轮（看上文）立即解除自动贴底，绝不与高频流式帧抢滚轮
    chatScrollEl.addEventListener("wheel", (e) => {
      if (e.deltaY < 0) {
        state.autoScrollLocked = false;
        updateScrollBottomBtn();
      }
    }, { passive: true });
    // 触屏设备手指下滑查看上文时同样立即解除自动贴底
    chatScrollEl.addEventListener("touchstart", (e) => {
      if (e.touches && e.touches.length) {
        chatScrollTouchStartY = e.touches[0].clientY;
      }
    }, { passive: true });
    chatScrollEl.addEventListener("touchmove", (e) => {
      if (e.touches && e.touches.length && (e.touches[0].clientY - chatScrollTouchStartY) > 6) {
        state.autoScrollLocked = false;
        updateScrollBottomBtn();
      }
    }, { passive: true });
    chatScrollEl.addEventListener("scroll", () => {
      const curTop = chatScrollEl.scrollTop;
      if (programmaticScroll) {
        lastChatScrollTop = curTop;
        return;
      }
      // 拖动滚动条或按键向上移动时立刻解除锁定；只有滚回紧贴底部（<=24px）才重新跟随
      if (curTop < lastChatScrollTop - 2) {
        state.autoScrollLocked = false;
      } else if (isNearBottom(chatScrollEl)) {
        state.autoScrollLocked = true;
      } else {
        state.autoScrollLocked = false;
      }
      lastChatScrollTop = curTop;
      updateScrollBottomBtn();
    }, { passive: true });
  }
  if ($("scroll-bottom-btn")) {
    $("scroll-bottom-btn").addEventListener("click", () => scrollChatToBottom());
  }

  $("dialog-close-btn").addEventListener("click", () => closeDialog(false));
  $("dialog-cancel-btn").addEventListener("click", () => closeDialog(false));
  $("dialog-confirm-btn").addEventListener("click", () => closeDialog(true));
  $("dialog-modal").addEventListener("click", (e) => {
    if (e.target === $("dialog-modal")) closeDialog(false);
  });
  $("dialog-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      closeDialog(true);
    }
  });

  $("lightbox-close").addEventListener("click", closeLightbox);
  $("img-lightbox").addEventListener("click", (e) => {
    if (e.target === $("img-lightbox")) closeLightbox();
  });

  $("table-lb-close").addEventListener("click", closeTableLightbox);
  $("table-lb-rotate").addEventListener("click", () => {
    tableLightboxState.rotated = !tableLightboxState.rotated;
    if (tableLightboxState.rotated) tableLightboxState.actualSize = false;
    requestAnimationFrame(layoutTableLightbox);
  });
  $("table-lb-zoom").addEventListener("click", () => {
    tableLightboxState.actualSize = !tableLightboxState.actualSize;
    if (tableLightboxState.actualSize) tableLightboxState.rotated = false;
    requestAnimationFrame(layoutTableLightbox);
  });
  $("table-lb-clean").addEventListener("click", (e) => {
    // 开启纯净模式的点击不应再被外层识别为恢复工具栏。
    e.stopPropagation();
    tableLightboxState.clean = !tableLightboxState.clean;
    const hint = $("table-lb-clean-hint");
    clearTimeout(tableLightboxState.hintTimer);
    if (tableLightboxState.clean && hint) {
      hint.classList.remove("hidden");
      tableLightboxState.hintTimer = setTimeout(() => {
        hint.classList.add("hidden");
      }, 1300);
    } else if (hint) {
      hint.classList.add("hidden");
    }
    requestAnimationFrame(layoutTableLightbox);
  });
  $("table-lb-copy").addEventListener("click", async () => {
    const raw = copyTextStore.get(tableLightboxState.copyKey) || "";
    if (raw && (await copyToClipboard(raw))) {
      const btn = $("table-lb-copy");
      btn.textContent = "已复制";
      setTimeout(() => { btn.textContent = "复制"; }, 1200);
    }
  });
  $("table-lightbox").addEventListener("click", (e) => {
    if (tableLightboxState.clean) {
      // 纯净截图模式下轻点任意处恢复工具栏（阻止误触表内链接，方便继续操作或点返回）
      e.preventDefault();
      tableLightboxState.clean = false;
      clearTimeout(tableLightboxState.hintTimer);
      $("table-lb-clean-hint")?.classList.add("hidden");
      requestAnimationFrame(layoutTableLightbox);
      return;
    }
    if (e.target === $("table-lb-stage")) {
      closeTableLightbox();
    }
  });
  window.addEventListener("resize", () => {
    if (!$("table-lightbox").classList.contains("hidden")) {
      requestAnimationFrame(layoutTableLightbox);
    }
  });

  $("doc-lb-close")?.addEventListener("click", closeDocLightbox);
  $("doc-lb-mode")?.addEventListener("click", () => {
    if (!docLightboxState.isMarkdown) return;
    docLightboxState.rawMode = !docLightboxState.rawMode;
    renderDocLightboxBody();
  });
  $("doc-lb-copy")?.addEventListener("click", async () => {
    if (!docLightboxState.rawText) return;
    if (await copyToClipboard(docLightboxState.rawText)) {
      const btn = $("doc-lb-copy");
      if (btn) {
        btn.textContent = "已复制";
        setTimeout(() => { btn.textContent = "复制全文"; }, 1200);
      }
      showToast("已复制全文到剪贴板", "success");
    }
  });
  $("doc-lb-download")?.addEventListener("click", () => {
    if (!docLightboxState.dlUrl) return;
    downloadMediaFile(docLightboxState.dlUrl, docLightboxState.fileName);
  });
  $("doc-lb-stage")?.addEventListener("click", async (e) => {
    if (e.target === $("doc-lb-stage")) {
      closeDocLightbox();
      return;
    }
    const copyCodeBtn = e.target.closest(".copy-code-btn");
    if (copyCodeBtn) {
      const key = copyCodeBtn.dataset.copyKey || "";
      const txt = copyTextStore.get(key) || copyCodeBtn.closest(".code-block")?.querySelector("code")?.textContent || "";
      if (txt && (await copyToClipboard(txt))) {
        copyCodeBtn.textContent = "已复制";
        setTimeout(() => { copyCodeBtn.textContent = "复制"; }, 1200);
      }
      return;
    }
    const wrapBtn = e.target.closest(".wrap-code-btn");
    if (wrapBtn) {
      const blk = wrapBtn.closest(".code-block");
      if (blk) {
        const wrapped = blk.classList.toggle("wrap");
        wrapBtn.classList.toggle("active", wrapped);
      }
    }
  });

  $("quota-pill").addEventListener("click", openQuotaModal);
  $("model-quota-bar").addEventListener("click", (e) => {
    e.stopPropagation();
    openQuotaModal();
  });
  $("quota-modal-close").addEventListener("click", closeQuotaModal);
  $("quota-modal").addEventListener("click", (e) => {
    if (e.target === $("quota-modal")) closeQuotaModal();
  });
  $("quota-refresh-btn").addEventListener("click", () => loadQuota(true));

  $("session-list").addEventListener("click", async (e) => {
    const newBtn = e.target.closest("[data-new-node]");
    if (newBtn) {
      e.stopPropagation();
      startNewChat(newBtn.dataset.newNode, newBtn.dataset.newDir ?? "");
      return;
    }
    const delProjBtn = e.target.closest("[data-del-proj-node]");
    if (delProjBtn) {
      e.stopPropagation();
      const targetNode = delProjBtn.dataset.delProjNode || "mac";
      const targetDir = delProjBtn.dataset.delProjDir ?? "";
      const label = delProjBtn.dataset.delProjLabel || shortDir(targetDir) || "该项目";
      const matchingSessions = state.sessions.filter(
        (s) => !s.archived && sessionHomeNode(s) === targetNode && sessionHomeDir(s) === targetDir
      );
      const matchingFavs = state.favorites.filter(
        (f) => (f.nodeId || "mac") === targetNode && (f.projectDir || "") === targetDir
      );
      if (matchingSessions.length > 0) {
        const ok = await openDialog({
          title: "归档并移除项目分组",
          message: `确定将「${label}」下的 ${matchingSessions.length} 条活跃对话全部归档${matchingFavs.length ? "并移除项目收藏" : ""}吗？（对话会保留在底部「已归档」中，随时可恢复）`,
          confirmText: "全部归档",
        });
        if (!ok) return;
        try {
          const r = await api("/hub/api/sessions/batch-archive", {
            method: "POST",
            body: JSON.stringify({ nodeId: targetNode, projectDir: targetDir }),
          });
          const archSet = new Set(r.archivedIds || []);
          for (const s of state.sessions) {
            if (archSet.has(s.id)) {
              s.archived = true;
              s.archivedAt = Date.now();
            }
          }
          for (const f of matchingFavs) {
            try { await api(`/hub/api/favorites?id=${encodeURIComponent(f.id)}`, { method: "DELETE" }); } catch {}
          }
          if (matchingFavs.length) {
            const rmIds = new Set(matchingFavs.map((f) => f.id));
            state.favorites = state.favorites.filter((f) => !rmIds.has(f.id));
          }
          if (state.currentSessionId && archSet.has(state.currentSessionId)) {
            const nextActive = state.sessions.find((x) => !x.archived);
            if (nextActive) await selectSession(nextActive.id);
            else startNewChat();
          } else {
            renderSessions();
          }
          showToast(`已归档「${label}」下 ${r.count || archSet.size} 条对话`, "success");
        } catch (err) {
          showToast(err.message || "归档项目失败", "error");
        }
      } else if (matchingFavs.length > 0) {
        try {
          for (const f of matchingFavs) {
            await api(`/hub/api/favorites?id=${encodeURIComponent(f.id)}`, { method: "DELETE" });
          }
          const rmIds = new Set(matchingFavs.map((f) => f.id));
          state.favorites = state.favorites.filter((f) => !rmIds.has(f.id));
          renderSessions();
          showToast(`已移除项目「${label}」`, "success");
        } catch (err) {
          showToast(err.message || "移除项目失败", "error");
        }
      }
      return;
    }
    const moreProjsBtn = e.target.closest("[data-more-projs]");
    if (moreProjsBtn) {
      e.stopPropagation();
      const nid = moreProjsBtn.dataset.moreProjs;
      state.projLimits[nid] = (state.projLimits[nid] || 5) + 5;
      renderSessions();
      return;
    }
    const moreSessBtn = e.target.closest("[data-more-sessions]");
    if (moreSessBtn) {
      e.stopPropagation();
      const pkey = moreSessBtn.dataset.moreSessions;
      state.sessionLimits[pkey] = (state.sessionLimits[pkey] || 5) + 5;
      renderSessions();
      return;
    }
    const lessSessBtn = e.target.closest("[data-less-sessions]");
    if (lessSessBtn) {
      e.stopPropagation();
      delete state.sessionLimits[lessSessBtn.dataset.lessSessions];
      renderSessions();
      return;
    }
    const toggleNode = e.target.closest("[data-toggle-node]");
    if (toggleNode) {
      const key = toggleNode.dataset.toggleNode;
      if (state.collapsedNodes.has(key)) {
        state.collapsedNodes.delete(key);
      } else {
        state.collapsedNodes.add(key);
      }
      saveTreePrefs();
      renderSessions();
      return;
    }
    const toggleProj = e.target.closest("[data-toggle-proj]");
    if (toggleProj) {
      const key = toggleProj.dataset.toggleProj;
      if (state.expandedProjs.keys.has(key)) {
        state.expandedProjs.keys.delete(key);
      } else {
        state.expandedProjs.keys.add(key);
      }
      state.expandedProjs.init = true;
      saveTreePrefs();
      renderSessions();
      return;
    }
    const toggleArchived = e.target.closest("[data-toggle-archived]");
    if (toggleArchived) {
      state.showArchived = !state.showArchived;
      renderSessions();
      return;
    }
    const moreArchived = e.target.closest("[data-more-archived]");
    if (moreArchived) {
      e.stopPropagation();
      state.archivedLimit += 20;
      renderSessions();
      return;
    }
    const opBtn = e.target.closest("[data-op]");
    const item = e.target.closest(".session-item");
    if (!item) return;
    const id = item.dataset.id;
    if (opBtn) {
      e.stopPropagation();
      const op = opBtn.dataset.op;
      const cur = state.sessions.find((x) => x.id === id);
      if (op === "auto-title") {
        opBtn.classList.add("loading");
        showToast("正在根据完整对话内容智能命名…", "info", 2200);
        try {
          const r = await api(`/hub/api/sessions/${encodeURIComponent(id)}/auto-title`, {
            method: "POST",
            timeoutMs: 30000,
          });
          if (r && r.title) {
            if (cur) cur.title = r.title;
            renderSessions();
            renderTopContext();
            showToast(`已智能命名为「${r.title}」`, "success");
          }
        } catch (err) {
          showToast(err.message || "智能命名失败", "error");
        } finally {
          opBtn.classList.remove("loading");
        }
      } else if (op === "rename") {
        const nextTitle = await openDialog({
          title: "重命名对话",
          inputValue: cur ? cur.title : "",
          placeholder: "输入新的对话名称",
          confirmText: "保存",
        });
        if (nextTitle && String(nextTitle).trim()) {
          const clean = String(nextTitle).trim();
          await api(`/hub/api/sessions/${encodeURIComponent(id)}`, {
            method: "PATCH",
            body: JSON.stringify({ title: clean }),
          });
          if (cur) cur.title = clean;
          renderSessions();
          showToast("已重命名对话", "success");
        }
      } else if (op === "archive") {
        await api(`/hub/api/sessions/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ archived: true }),
        });
        if (cur) {
          cur.archived = true;
          cur.archivedAt = Date.now();
        }
        if (state.currentSessionId === id) {
          const nextActive = state.sessions.find((x) => !x.archived && x.id !== id);
          if (nextActive) {
            await selectSession(nextActive.id);
          } else {
            startNewChat();
          }
        } else {
          renderSessions();
        }
        const label = cur ? cur.title : "该对话";
        showToast(`已归档「${label}」 · 点击撤销`, "info", 4500, async () => {
          try {
            await api(`/hub/api/sessions/${encodeURIComponent(id)}`, {
              method: "PATCH",
              body: JSON.stringify({ archived: false }),
            });
            const sObj = state.sessions.find((x) => x.id === id);
            if (sObj) {
              sObj.archived = false;
              sObj.archivedAt = 0;
            }
            renderSessions();
            showToast(`已恢复「${label}」`, "success", 2200);
          } catch (err) {
            showToast(err.message || "撤销归档失败", "error");
          }
        });
      } else if (op === "unarchive") {
        await api(`/hub/api/sessions/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ archived: false }),
        });
        if (cur) {
          cur.archived = false;
          cur.archivedAt = 0;
        }
        renderSessions();
        showToast(`已从归档恢复「${cur ? cur.title : "该对话"}」`, "success", 2400);
      } else if (op === "delete") {
        const ok = await openDialog({
          title: "永久删除对话",
          message: `确认永久删除「${cur ? cur.title : "该对话"}」的聊天记录吗？删除后无法恢复。`,
          confirmText: "永久删除",
          danger: true,
        });
        if (ok) {
          await api(`/hub/api/sessions/${encodeURIComponent(id)}`, { method: "DELETE" });
          state.sessions = state.sessions.filter((x) => x.id !== id);
          if (state.currentSessionId === id) {
            startNewChat();
          }
          writeDraft(id, null);
          renderSessions();
          showToast("对话已永久删除", "success");
        }
      }
      return;
    }
    await selectSession(id);
  });

  // 侧边栏桌面端拖拽调宽（210px ~ 440px，双击恢复默认 272px）
  (() => {
    const resizer = $("sidebar-resizer");
    const appView = $("app-view");
    if (!resizer || !appView) return;
    let dragging = false;
    let startX = 0;
    let startW = state.sidebarWidth || 272;
    resizer.addEventListener("pointerdown", (e) => {
      if (window.innerWidth <= 768 || state.sidebarCollapsed) return;
      dragging = true;
      startX = e.clientX;
      startW = state.sidebarWidth || 272;
      appView.classList.add("sidebar-resizing");
      try { resizer.setPointerCapture(e.pointerId); } catch {}
      e.preventDefault();
    });
    resizer.addEventListener("pointermove", (e) => {
      if (!dragging) return;
      const next = Math.max(210, Math.min(440, Math.round(startW + (e.clientX - startX))));
      state.sidebarWidth = next;
      document.documentElement.style.setProperty("--sidebar-w", `${next}px`);
    });
    const finishResize = () => {
      if (!dragging) return;
      dragging = false;
      appView.classList.remove("sidebar-resizing");
      try { localStorage.setItem("agenthub_sidebar_width", String(state.sidebarWidth)); } catch {}
    };
    resizer.addEventListener("pointerup", finishResize);
    resizer.addEventListener("pointercancel", finishResize);
    resizer.addEventListener("dblclick", () => {
      state.sidebarWidth = 272;
      document.documentElement.style.setProperty("--sidebar-w", "272px");
      try { localStorage.setItem("agenthub_sidebar_width", "272"); } catch {}
    });
  })();

  // 侧边栏拖拽：支持拖拽对话跨项目/跨设备归类，以及拖拽项目分组重新排序
  (() => {
    const listEl = $("session-list");
    if (!listEl) return;
    let dragKind = ""; // "session" | "project"
    let dragSessionId = "";
    let dragProjNode = "";
    let dragProjDir = "";

    const clearDragHighlights = () => {
      listEl.querySelectorAll(".drag-over, .drag-reorder-top, .is-dragging").forEach((n) => {
        n.classList.remove("drag-over", "drag-reorder-top", "is-dragging");
      });
    };

    listEl.addEventListener("dragstart", (e) => {
      const sessItem = e.target.closest(".session-item[draggable='true']");
      if (sessItem) {
        dragKind = "session";
        dragSessionId = sessItem.dataset.id || "";
        sessItem.classList.add("is-dragging");
        if (e.dataTransfer) {
          e.dataTransfer.effectAllowed = "move";
          e.dataTransfer.setData("text/plain", `session:${dragSessionId}`);
        }
        return;
      }
      const projHead = e.target.closest(".tree-proj-head[draggable='true']");
      if (projHead) {
        const projEl = projHead.closest(".tree-proj");
        if (!projEl) return;
        dragKind = "project";
        dragProjNode = projEl.dataset.projNode || "";
        dragProjDir = projEl.dataset.projDir || "";
        if (e.dataTransfer) {
          e.dataTransfer.effectAllowed = "move";
          e.dataTransfer.setData("text/plain", `project:${dragProjNode}|${dragProjDir}`);
        }
      }
    });

    listEl.addEventListener("dragover", (e) => {
      if (!dragKind) return;
      if (dragKind === "session") {
        const projEl = e.target.closest(".tree-proj");
        const nodeEl = !projEl ? e.target.closest(".tree-node") : null;
        if (!projEl && !nodeEl) return;
        e.preventDefault();
        if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
        listEl.querySelectorAll(".drag-over").forEach((n) => {
          if (n !== (projEl || nodeEl)) n.classList.remove("drag-over");
        });
        (projEl || nodeEl).classList.add("drag-over");
      } else if (dragKind === "project") {
        const projEl = e.target.closest(".tree-proj");
        if (!projEl || projEl.dataset.projNode !== dragProjNode || !projEl.dataset.projDir || projEl.dataset.projDir === dragProjDir) return;
        e.preventDefault();
        if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
        listEl.querySelectorAll(".drag-reorder-top").forEach((n) => {
          if (n !== projEl) n.classList.remove("drag-reorder-top");
        });
        projEl.classList.add("drag-reorder-top");
      }
    });

    listEl.addEventListener("dragleave", (e) => {
      if (!e.relatedTarget || !listEl.contains(e.relatedTarget)) {
        listEl.querySelectorAll(".drag-over, .drag-reorder-top").forEach((n) => {
          n.classList.remove("drag-over", "drag-reorder-top");
        });
      }
    });

    listEl.addEventListener("dragend", () => {
      dragKind = "";
      dragSessionId = "";
      dragProjNode = "";
      dragProjDir = "";
      clearDragHighlights();
    });

    listEl.addEventListener("drop", async (e) => {
      if (!dragKind) return;
      e.preventDefault();
      const kind = dragKind;
      const sid = dragSessionId;
      const pNode = dragProjNode;
      const pDir = dragProjDir;
      dragKind = "";
      dragSessionId = "";
      dragProjNode = "";
      dragProjDir = "";
      clearDragHighlights();

      if (kind === "session" && sid) {
        const projEl = e.target.closest(".tree-proj");
        const nodeEl = !projEl ? e.target.closest(".tree-node") : null;
        if (!projEl && !nodeEl) return;
        const targetNode = projEl ? (projEl.dataset.projNode || "mac") : (nodeEl.dataset.nodeId || "mac");
        const targetDir = projEl ? (projEl.dataset.projDir ?? "") : "";
        const sess = state.sessions.find((x) => x.id === sid);
        if (!sess) return;
        if ((sess.nodeId || "mac") === targetNode && (sess.projectDir || "") === targetDir) return;
        try {
          await api(`/hub/api/sessions/${encodeURIComponent(sid)}`, {
            method: "PATCH",
            body: JSON.stringify({ nodeId: targetNode, projectDir: targetDir }),
          });
          sess.nodeId = targetNode;
          sess.projectDir = targetDir;
          state.expandedProjs.keys.add(`proj:${targetNode}|${targetDir}`);
          state.expandedProjs.init = true;
          saveTreePrefs();
          renderSessions();
          if (state.currentSessionId === sid) renderTopContext();
          showToast(`已移动到「${nodeDisplayName(targetNode)} · ${targetDir ? shortDir(targetDir) : "通用对话"}」`, "success", 2200);
        } catch (err) {
          showToast(err.message || "移动对话失败", "error");
        }
      } else if (kind === "project" && pNode && pDir) {
        const targetProj = e.target.closest(".tree-proj");
        if (!targetProj || targetProj.dataset.projNode !== pNode) return;
        const targetDir = targetProj.dataset.projDir || "";
        if (!targetDir || targetDir === pDir) return;
        const visibleDirs = Array.from(listEl.querySelectorAll(`.tree-proj[data-proj-node="${CSS.escape(pNode)}"]`))
          .map((el) => el.dataset.projDir || "")
          .filter(Boolean);
        const curList = [...new Set([...visibleDirs, ...(Array.isArray(state.projOrder[pNode]) ? state.projOrder[pNode] : [])])];
        const filtered = curList.filter((d) => d !== pDir);
        const targetIdx = filtered.indexOf(targetDir);
        if (targetIdx >= 0) {
          filtered.splice(targetIdx, 0, pDir);
        } else {
          filtered.push(pDir);
        }
        state.projOrder[pNode] = filtered;
        saveTreePrefs();
        renderSessions();
      }
    });
  })();

  // 批量整理弹窗（一键智能命名与批量归档）
  function renderOrganizeModal() {
    const listEl = $("organize-list");
    const badge = $("organize-count-badge");
    const statusEl = $("organize-status");
    const activeList = state.sessions
      .filter((s) => !s.archived)
      .sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0));
    const activeIds = new Set(activeList.map((s) => s.id));
    for (const id of [...state.organizeSelected]) {
      if (!activeIds.has(id)) state.organizeSelected.delete(id);
    }
    if (badge) badge.textContent = `${activeList.length} 条活跃`;
    if (statusEl) statusEl.textContent = `已选 ${state.organizeSelected.size} 条对话`;
    if (!listEl) return;
    if (!activeList.length) {
      listEl.innerHTML = `<div style="padding:28px;text-align:center;color:var(--text-light);font-size:12.5px;">暂无需要整理的活跃对话</div>`;
      return;
    }
    listEl.innerHTML = activeList.map((s) => {
      const checked = state.organizeSelected.has(s.id);
      const loc = `${nodeDisplayName(s.nodeId || "mac")}${s.projectDir ? " · " + shortDir(s.projectDir) : " · 通用对话"}`;
      return `
        <label class="organize-row ${checked ? "checked" : ""}" data-org-id="${esc(s.id)}">
          <input type="checkbox" ${checked ? "checked" : ""} data-org-check="${esc(s.id)}" />
          <div class="organize-row-main">
            <span class="organize-row-title">${esc(s.title)}</span>
            <span class="organize-row-meta">${esc(loc)}${s.busy ? " · 运行中" : ""}</span>
          </div>
          <span class="organize-row-time">${esc(formatRelativeTime(s.updatedAt))}</span>
        </label>
      `;
    }).join("");
  }

  function openOrganizeModal() {
    state.organizeSelected.clear();
    renderOrganizeModal();
    $("organize-modal").classList.remove("hidden");
  }

  function closeOrganizeModal() {
    $("organize-modal").classList.add("hidden");
  }

  if ($("batch-organize-btn")) {
    $("batch-organize-btn").addEventListener("click", openOrganizeModal);
  }
  if ($("organize-close-btn")) {
    $("organize-close-btn").addEventListener("click", closeOrganizeModal);
  }
  if ($("organize-modal")) {
    $("organize-modal").addEventListener("click", (e) => {
      if (e.target === $("organize-modal")) closeOrganizeModal();
    });
  }
  if ($("organize-list")) {
    $("organize-list").addEventListener("change", (e) => {
      const cb = e.target.closest("[data-org-check]");
      if (!cb) return;
      const id = cb.dataset.orgCheck;
      if (cb.checked) state.organizeSelected.add(id);
      else state.organizeSelected.delete(id);
      const row = cb.closest(".organize-row");
      if (row) row.classList.toggle("checked", cb.checked);
      if ($("organize-status")) $("organize-status").textContent = `已选 ${state.organizeSelected.size} 条对话`;
    });
  }
  document.querySelectorAll("[data-org-select]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const mode = btn.dataset.orgSelect;
      const activeList = state.sessions.filter((s) => !s.archived);
      state.organizeSelected.clear();
      if (mode === "all") {
        activeList.forEach((s) => state.organizeSelected.add(s.id));
      } else if (mode !== "none") {
        const days = parseInt(mode, 10) || 7;
        const cutoff = Date.now() - days * 24 * 3600 * 1000;
        activeList.forEach((s) => {
          if (!s.busy && (s.updatedAt || 0) < cutoff) state.organizeSelected.add(s.id);
        });
      }
      renderOrganizeModal();
    });
  });
  if ($("organize-archive-btn")) {
    $("organize-archive-btn").addEventListener("click", async () => {
      const ids = [...state.organizeSelected];
      if (!ids.length) {
        showToast("请先勾选要归档的对话", "info");
        return;
      }
      const btn = $("organize-archive-btn");
      btn.disabled = true;
      try {
        const r = await api("/hub/api/sessions/batch-archive", {
          method: "POST",
          body: JSON.stringify({ ids }),
        });
        const archSet = new Set(r.archivedIds || []);
        for (const s of state.sessions) {
          if (archSet.has(s.id)) {
            s.archived = true;
            s.archivedAt = Date.now();
          }
        }
        state.organizeSelected.clear();
        if (state.currentSessionId && archSet.has(state.currentSessionId)) {
          const nextActive = state.sessions.find((x) => !x.archived);
          if (nextActive) await selectSession(nextActive.id);
          else startNewChat();
        } else {
          renderSessions();
        }
        renderOrganizeModal();
        showToast(`已批量归档 ${r.count || archSet.size} 条对话`, "success");
      } catch (err) {
        showToast(err.message || "批量归档失败", "error");
      } finally {
        btn.disabled = false;
      }
    });
  }
  if ($("organize-rename-btn")) {
    $("organize-rename-btn").addEventListener("click", async () => {
      const ids = [...state.organizeSelected];
      if (!ids.length) {
        showToast("请先勾选要智能命名的对话", "info");
        return;
      }
      const btn = $("organize-rename-btn");
      const statusEl = $("organize-status");
      btn.disabled = true;
      let okCount = 0;
      let failCount = 0;
      for (let i = 0; i < ids.length; i++) {
        const id = ids[i];
        if (statusEl) statusEl.textContent = `正在智能命名 ${i + 1}/${ids.length}…`;
        try {
          const r = await api(`/hub/api/sessions/${encodeURIComponent(id)}/auto-title`, {
            method: "POST",
            timeoutMs: 30000,
          });
          if (r && r.title) {
            const s = state.sessions.find((x) => x.id === id);
            if (s) s.title = r.title;
            okCount++;
            renderSessions();
            renderOrganizeModal();
            if (state.currentSessionId === id) renderTopContext();
          } else {
            failCount++;
          }
        } catch {
          failCount++;
        }
      }
      btn.disabled = false;
      if (statusEl) statusEl.textContent = `已选 ${state.organizeSelected.size} 条对话`;
      if (failCount === 0) {
        showToast(`已完成 ${okCount} 条对话的 AI 智能命名`, "success");
      } else {
        showToast(`智能命名完成：成功 ${okCount} 条，失败 ${failCount} 条`, "warn");
      }
    });
  }

  $("pill-node").addEventListener("click", (e) => { e.stopPropagation(); openNodeMenu(); });
  $("rdp-target-select").addEventListener("click", (e) => {
    e.stopPropagation();
    openNodeMenu(true);
  });
  $("rdp-open-btn").addEventListener("click", (e) => {
    e.stopPropagation();
    const target = resolveDefaultRdpTarget();
    if (!target) return openNodeMenu(true);
    closeMenus();
    window.MeshPilotRDP.openFromChat(target.id);
  });
  $("pill-model").addEventListener("click", (e) => { e.stopPropagation(); openModelMenu(); });
  if ($("pill-effort")) {
    $("pill-effort").addEventListener("click", (e) => { e.stopPropagation(); openEffortMenu(); });
  }
  $("pill-dir").addEventListener("click", openDirModal);

  $("node-menu").addEventListener("click", async (e) => {
    const devBtn = e.target.closest("[data-open-devices]");
    if (devBtn) {
      e.stopPropagation();
      closeMenus();
      window.MeshPilotDevices?.open?.();
      return;
    }
    const rdpBtn = e.target.closest("[data-open-rdp]");
    if (rdpBtn) {
      e.stopPropagation();
      const targetId = rdpBtn.dataset.openRdp;
      closeMenus();
      window.MeshPilotRDP.openFromChat(targetId);
      return;
    }
    const it = e.target.closest("[data-pick-node]");
    if (!it) return;
    const nodeId = it.dataset.pickNode;
    closeMenus();
    if (nodeId === activeNodeId()) return;
    const defDir = findNode(nodeId).defaultDir || "";
    await updateContextBinding({ nodeId, projectDir: defDir });
  });

  if ($("node-status-bar")) {
    $("node-status-bar").addEventListener("click", () => {
      window.MeshPilotDevices?.open?.();
    });
  }

  $("model-search").addEventListener("input", (e) => renderModelList(e.target.value));
  $("model-menu").addEventListener("click", async (e) => {
    if (e.target.id === "model-search") { e.stopPropagation(); return; }
    const retryBtn = e.target.closest("[data-retry-models]");
    if (retryBtn) {
      e.stopPropagation();
      loadModels();
      return;
    }
    const effBtn = e.target.closest("[data-pick-effort-id]");
    if (effBtn) {
      e.stopPropagation();
      const model = { providerID: effBtn.dataset.pickEffortProvider, id: effBtn.dataset.pickEffortId };
      await updateContextBinding({ model });
      renderModelEffortBar();
      return;
    }
    const famItem = e.target.closest("[data-pick-family]");
    if (!famItem) return;
    const fam = getModelFamilies().find((f) => f.key === famItem.dataset.pickFamily);
    if (!fam) return;
    const current = findModelFamilyAndEffort(activeModel());
    const chosen = fam && fam.key === current.family?.key
      ? current.variant : pickVariantForFamily(fam, current.effort);
    if (!chosen) return;
    closeMenus();
    await updateContextBinding({ model: { providerID: chosen.providerID, id: chosen.id } });
  });
  if ($("effort-menu")) {
    $("effort-menu").addEventListener("click", async (e) => {
      const it = e.target.closest("[data-pick-effort-id]");
      if (!it) return;
      const model = { providerID: it.dataset.pickEffortProvider, id: it.dataset.pickEffortId };
      closeMenus();
      await updateContextBinding({ model });
    });
  }
  window.addEventListener("resize", () => {
    renderTopContext();
    if (!$("node-menu").classList.contains("hidden")) positionMenu($($("node-menu").dataset.anchor), $("node-menu"));
    if (!$("model-menu").classList.contains("hidden")) positionMenu($("pill-model"), $("model-menu"));
    if ($("effort-menu") && !$("effort-menu").classList.contains("hidden")) positionMenu($("pill-effort"), $("effort-menu"));
  });

  document.addEventListener("click", (e) => {
    if (!e.target.closest(".popover-menu") && !e.target.closest(".pill-btn")) {
      closeMenus();
    }
  });

  $("welcome-favorites").addEventListener("click", async (e) => {
    const card = e.target.closest("[data-quick-node]");
    if (!card) return;
    await updateContextBinding({ nodeId: card.dataset.quickNode, projectDir: card.dataset.quickDir });
    $("composer-input").focus();
  });

  $("messages-wrap").addEventListener("click", async (e) => {
    const jumpQuote = e.target.closest("[data-jump-msg-id]");
    if (jumpQuote) {
      jumpToMessageId(jumpQuote.dataset.jumpMsgId);
      return;
    }
    const moreBtn = e.target.closest("#load-more-history-btn");
    if (moreBtn) {
      await loadMoreHistory();
      return;
    }
    const imgEl = e.target.closest("[data-lightbox-src]");
    if (imgEl) {
      openLightbox(imgEl.dataset.lightboxSrc);
      return;
    }
    const mediaCard = e.target.closest(".md-file-dl-card");
    if (mediaCard) {
      e.preventDefault();
      e.stopPropagation();
      const mediaHref = mediaCard.dataset.mediaHref || mediaCard.getAttribute("href") || "";
      const mediaDl = mediaCard.dataset.mediaDl || mediaCard.getAttribute("href") || "";
      const mediaName = mediaCard.dataset.mediaName || "";
      if (isPreviewableTextMedia(mediaName || mediaHref)) {
        openDocLightbox(mediaHref, mediaDl, mediaName);
      } else {
        downloadMediaFile(mediaDl || mediaHref, mediaName);
      }
      return;
    }
    const mediaImgDl = e.target.closest(".md-img-dl[data-media-dl]");
    if (mediaImgDl) {
      e.preventDefault();
      e.stopPropagation();
      downloadMediaFile(mediaImgDl.dataset.mediaDl || mediaImgDl.getAttribute("href") || "", mediaImgDl.dataset.mediaName || "");
      return;
    }
    const fileChip = e.target.closest("[data-copy-path]");
    if (fileChip) {
      if (await copyToClipboard(fileChip.dataset.copyPath)) {
        showToast("已复制文件路径", "success");
      }
      return;
    }
    const stepsHead = e.target.closest("[data-toggle-steps-card]");
    if (stepsHead) {
      const cid = stepsHead.dataset.toggleStepsCard;
      const box = stepsHead.closest(".agent-steps-card");
      const curCollapsed = box ? box.classList.contains("collapsed") : false;
      state.workToggleOverrides.set(cid, !curCollapsed);
      renderMessages("none");
      return;
    }
    const planHead = e.target.closest("[data-toggle-plan-card]");
    if (planHead) {
      const pid = planHead.dataset.togglePlanCard;
      const box = planHead.closest(".agent-plan-card");
      const curCollapsed = box ? box.classList.contains("collapsed") : true;
      const nextCollapsed = !curCollapsed;
      state.workToggleOverrides.set(pid, nextCollapsed);
      renderMessages("none");
      const toolId = planHead.dataset.toolId || "";
      const omitted = planHead.dataset.omitted === "1";
      const sid = state.currentSessionId;
      const cacheKey = `${sid || ""}:${toolId}`;
      if (!nextCollapsed && omitted && sid && toolId && !state.toolDetailsCache.has(cacheKey)) {
        try {
          const det = await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tools/${encodeURIComponent(toolId)}`);
          state.toolDetailsCache.set(cacheKey, det);
          if (state.currentSessionId === sid) renderMessages("none");
        } catch {}
      }
      return;
    }
    const workHead = e.target.closest("[data-toggle-work]");
    if (workHead) {
      const wid = workHead.dataset.toggleWork;
      const workBox = workHead.closest(".agent-work");
      const curCollapsed = workBox ? workBox.classList.contains("collapsed") : false;
      state.workToggleOverrides.set(wid, !curCollapsed);
      renderMessages("none");
      return;
    }
    const stepRow = e.target.closest("[data-toggle-step]");
    if (stepRow) {
      const sk = stepRow.dataset.toggleStep;
      const toolId = stepRow.dataset.toolId || "";
      const omitted = stepRow.dataset.omitted === "1";
      if (state.expandedSteps.has(sk)) {
        state.expandedSteps.delete(sk);
        renderMessages("none");
      } else {
        state.expandedSteps.add(sk);
        renderMessages("none");
        const sid = state.currentSessionId;
        const cacheKey = `${sid || ""}:${toolId}`;
        if (omitted && sid && toolId && !state.toolDetailsCache.has(cacheKey)) {
          try {
            const det = await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tools/${encodeURIComponent(toolId)}`);
            state.toolDetailsCache.set(cacheKey, det);
            if (state.currentSessionId === sid) renderMessages("none");
          } catch (err) {
            state.toolDetailsCache.set(cacheKey, { input: null, output: `加载详情失败：${err.message}` });
            if (state.currentSessionId === sid) renderMessages("none");
          }
        }
      }
      return;
    }
    const wrapBtn = e.target.closest(".wrap-code-btn");
    if (wrapBtn) {
      const blk = wrapBtn.closest(".code-block");
      if (blk) {
        const wrapped = blk.classList.toggle("wrap");
        wrapBtn.classList.toggle("active", wrapped);
      }
      return;
    }
    const copyCodeBtn = e.target.closest(".copy-code-btn");
    if (copyCodeBtn) {
      const raw = copyTextStore.get(copyCodeBtn.dataset.copyKey) || "";
      if (await copyToClipboard(raw)) {
        copyCodeBtn.textContent = "已复制";
        setTimeout(() => { copyCodeBtn.textContent = "复制"; }, 1200);
      }
      return;
    }
    const viewTableBtn = e.target.closest("[data-view-table]");
    if (viewTableBtn) {
      const wrap = viewTableBtn.closest(".md-table-wrap");
      const tableEl = wrap?.querySelector("table.md-table");
      if (tableEl) {
        openTableLightbox(tableEl, viewTableBtn.dataset.viewTable || "");
      }
      return;
    }
    const copyTableBtn = e.target.closest("[data-copy-table]");
    if (copyTableBtn) {
      const raw = copyTextStore.get(copyTableBtn.dataset.copyTable) || "";
      if (await copyToClipboard(raw)) {
        const orig = copyTableBtn.dataset.origLabel || copyTableBtn.textContent || "复制";
        copyTableBtn.dataset.origLabel = orig;
        copyTableBtn.textContent = "已复制";
        setTimeout(() => { copyTableBtn.textContent = orig; }, 1200);
      }
      return;
    }
    const copyMathBtn = e.target.closest("[data-copy-math]");
    if (copyMathBtn) {
      const raw = copyTextStore.get(copyMathBtn.dataset.copyMath) || "";
      if (await copyToClipboard(raw)) {
        copyMathBtn.textContent = "已复制";
        setTimeout(() => { copyMathBtn.textContent = "复制公式"; }, 1200);
      }
      return;
    }
    const editMsgBtn = e.target.closest("[data-edit-msg]");
    if (editMsgBtn) {
      const raw = copyTextStore.get(editMsgBtn.dataset.editMsg) || "";
      const inp = $("composer-input");
      if (inp && raw) {
        if (inp.value.trim() && inp.value !== raw) {
          if (!inp.value.endsWith("\n" + raw)) inp.value += "\n" + raw;
          showToast("原草稿已保留，旧问题放在下方，可编辑后发送", "info");
        } else {
          inp.value = raw;
        }
        inp.dispatchEvent(new Event("input"));
        inp.focus();
        inp.setSelectionRange(inp.value.length, inp.value.length);
        inp.scrollTop = inp.scrollHeight;
      }
      return;
    }
    const copyMsgBtn = e.target.closest("[data-copy-msg]");
    if (copyMsgBtn) {
      const raw = copyTextStore.get(copyMsgBtn.dataset.copyMsg) || "";
      if (await copyToClipboard(raw)) {
        copyMsgBtn.classList.add("copied");
        const sp = copyMsgBtn.querySelector("span");
        if (sp) sp.textContent = "已复制";
        setTimeout(() => {
          copyMsgBtn.classList.remove("copied");
          if (sp) sp.textContent = "复制";
        }, 1200);
      }
      return;
    }
    const forkBtn = e.target.closest("[data-fork-msg]");
    if (forkBtn && state.currentSessionId) {
      const upToMessageId = forkBtn.dataset.forkMsg || "";
      forkBtn.disabled = true;
      try {
        const r = await api(`/hub/api/sessions/${encodeURIComponent(state.currentSessionId)}/fork`, {
          method: "POST",
          body: JSON.stringify({ upToMessageId }),
        });
        if (r && r.session) {
          state.sessions.unshift(r.session);
          await selectSession(r.session.id);
          showToast("已从此处分叉出独立新对话，可直接继续提问", "success");
        }
      } catch (err) {
        showToast(err.message || "分叉对话失败", "error");
      } finally {
        forkBtn.disabled = false;
      }
      return;
    }
    const regenBtn = e.target.closest("[data-regen-idx]");
    if (regenBtn) {
      await regenerateFromMessage(Number(regenBtn.dataset.regenIdx));
    }
  });

  $("dir-modal-close").addEventListener("click", closeDirModal);
  $("dir-cancel-btn").addEventListener("click", closeDirModal);
  $("dir-modal").addEventListener("click", (e) => {
    if (e.target === $("dir-modal")) closeDirModal();
  });
  $("dir-up-btn").addEventListener("click", () => loadDir(state.dirBrowser.nodeId, state.dirBrowser.parent));
  $("dir-go-btn").addEventListener("click", () => loadDir(state.dirBrowser.nodeId, $("dir-path-input").value.trim()));
  $("dir-path-input").addEventListener("keydown", (e) => {
    if (e.key === "Enter") { e.preventDefault(); loadDir(state.dirBrowser.nodeId, $("dir-path-input").value.trim()); }
  });
  $("dir-list").addEventListener("click", (e) => {
    const it = e.target.closest("[data-dir-enter]");
    if (it) loadDir(state.dirBrowser.nodeId, it.dataset.dirEnter);
  });
  $("dir-fav-btn").addEventListener("click", async () => {
    const p = $("dir-path-input").value.trim() || state.dirBrowser.path;
    if (!p) return;
    const res = await api("/hub/api/favorites", {
      method: "POST",
      body: JSON.stringify({ nodeId: state.dirBrowser.nodeId, projectDir: p }),
    });
    state.favorites = res.favorites || [];
    renderDirExistingProjects(state.dirBrowser.nodeId);
    renderDirFavorites();
    renderWelcomeFavorites();
    renderSessions();
    showToast("已加入常用项目", "success");
  });
  if ($("dir-existing-list")) {
    $("dir-existing-list").addEventListener("click", async (e) => {
      const browseBtn = e.target.closest("[data-proj-browse]");
      if (browseBtn) {
        e.stopPropagation();
        loadDir(state.dirBrowser.nodeId || activeNodeId(), browseBtn.dataset.projBrowse);
        return;
      }
      const row = e.target.closest("[data-proj-pick]");
      if (row) {
        await updateContextBinding({ nodeId: row.dataset.projNode, projectDir: row.dataset.projPick });
        closeDirModal();
      }
    });
  }
  $("dir-favs-list").addEventListener("click", async (e) => {
    const del = e.target.closest("[data-del-fav]");
    if (del) {
      e.stopPropagation();
      const res = await api(`/hub/api/favorites?id=${encodeURIComponent(del.dataset.delFav)}`, { method: "DELETE" });
      state.favorites = res.favorites || [];
      renderDirExistingProjects(state.dirBrowser.nodeId || activeNodeId());
      renderDirFavorites();
      renderWelcomeFavorites();
      renderSessions();
      return;
    }
    const chip = e.target.closest("[data-fav-node]");
    if (chip) {
      await updateContextBinding({ nodeId: chip.dataset.favNode, projectDir: chip.dataset.favDir });
      closeDirModal();
    }
  });
  $("dir-confirm-btn").addEventListener("click", async () => {
    const p = $("dir-path-input").value.trim() || state.dirBrowser.path;
    await updateContextBinding({ nodeId: state.dirBrowser.nodeId, projectDir: p });
    closeDirModal();
  });
  $("dir-clear-btn").addEventListener("click", async () => {
    await updateContextBinding({ projectDir: "" });
    closeDirModal();
  });

  const composer = $("composer-input");
  composer.addEventListener("input", () => {
    composer.style.height = "auto";
    composer.style.height = Math.min(composer.scrollHeight, 180) + "px";
    saveCurrentDraft();
    updateSendButton();
  });
  composer.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      handleSend();
    }
  });
  async function handleSteerCurrentSession(btn) {
    const sid = state.currentSessionId;
    if (!sid) return;
    if (btn) {
      btn.disabled = true;
      btn.textContent = "插话中…";
    }
    try {
      await api(`/hub/api/sessions/${encodeURIComponent(sid)}/steer`, { method: "POST" });
      showToast("已采纳补充消息，正在无缝续跑", "success", 2200);
    } catch (err) {
      showToast(err.message || "立即插话失败", "error");
      if (btn) {
        btn.disabled = false;
        btn.textContent = "立即插话";
      }
    }
  }
  if ($("stop-btn")) {
    $("stop-btn").addEventListener("click", handleStop);
    $("concurrent-task-bar")?.addEventListener("click", async (e) => {
      const steerBtn = e.target.closest("[data-steer-session]");
      if (steerBtn) {
        await handleSteerCurrentSession(steerBtn);
        return;
      }
      const sid = state.currentSessionId;
      if (!sid) return;
      const sendTaskBtn = e.target.closest("[data-send-task]");
      if (sendTaskBtn) {
        openBgTaskDrawer(sid, sendTaskBtn.dataset.sendTask, sendTaskBtn.dataset.sendLabel || "后台任务", { focusInput: true });
        return;
      }
      const cancelTaskBtn = e.target.closest("[data-cancel-task]");
      if (cancelTaskBtn) {
        const taskId = cancelTaskBtn.dataset.cancelTask;
        try {
          await api(`/hub/api/sessions/${encodeURIComponent(sid)}/tasks/${encodeURIComponent(taskId)}/cancel`, { method: "POST" });
          if (bgTaskDrawer.open && bgTaskDrawer.sessionId === sid && bgTaskDrawer.taskId === taskId) {
            setTimeout(() => fetchBgTaskDetail(true), 240);
          }
          showToast("已请求取消该后台任务", "info", 2000);
        } catch (err) {
          showToast(err.message || "取消任务失败", "error");
        }
        return;
      }
      const inspectChip = e.target.closest("[data-inspect-task]");
      if (inspectChip) {
        openBgTaskDrawer(sid, inspectChip.dataset.inspectTask, inspectChip.dataset.inspectLabel || "后台任务", { focusInput: false });
      }
    });
  }
  $("messages-wrap")?.addEventListener("click", async (e) => {
    const steerBtn = e.target.closest("[data-steer-session]");
    if (steerBtn) {
      e.stopPropagation();
      await handleSteerCurrentSession(steerBtn);
      return;
    }
    const inspectTag = e.target.closest("[data-inspect-task]");
    if (inspectTag && state.currentSessionId) {
      e.stopPropagation();
      openBgTaskDrawer(state.currentSessionId, inspectTag.dataset.inspectTask, inspectTag.dataset.inspectLabel || "后台任务", { focusInput: false });
    }
  });
  $("send-btn").addEventListener("click", handleSend);

  const INLINE_IMAGE_MIMES = new Set(["image/png", "image/jpeg", "image/jpg", "image/webp", "image/gif"]);
  const MAX_UPLOAD_FILE_BYTES = 25 * 1024 * 1024;

  function formatAttachmentSize(bytes) {
    if (!bytes || bytes <= 0) return "";
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(bytes < 10240 ? 1 : 0)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  }

  // 所有非图片文件（含 .html/.md/.txt/.json/.py/.xlsx/.pdf 等）统一走云端临时文件上传，不再展开到消息正文刷屏
  async function addAttachmentFiles(files) {
    const before = state.attachments.length;
    for (const file of files) {
      if (!file) continue;
      const mime = (file.type || "").toLowerCase();
      if (INLINE_IMAGE_MIMES.has(mime)) {
        if (file.size > 15 * 1024 * 1024) {
          showToast(`图片 ${file.name || ""} 请勿超过 15 MB`, "error");
          continue;
        }
        const previewUrl = URL.createObjectURL(file);
        const ext = mime.split("/")[1]?.replace("jpeg", "jpg") || "png";
        const name = file.name && file.name !== "image.png" ? file.name : `screenshot-${Date.now()}.${ext}`;
        state.attachments.push({ kind: "image", name, mimeType: mime, file, previewUrl });
      } else {
        if (file.size > MAX_UPLOAD_FILE_BYTES) {
          showToast(`附件 ${file.name || ""} 请勿超过 25 MB`, "error");
          continue;
        }
        state.attachments.push({
          kind: "file",
          name: file.name || `attachment-${Date.now()}.bin`,
          mimeType: file.type || "application/octet-stream",
          size: file.size || 0,
          file,
        });
      }
    }
    saveCurrentDraft();
    renderAttachments();
    return state.attachments.length - before;
  }

  $("file-input").addEventListener("change", async (e) => {
    const files = [...(e.target.files || [])];
    await addAttachmentFiles(files);
    e.target.value = "";
  });

  composer.addEventListener("paste", async (e) => {
    const items = [...(e.clipboardData?.items || [])];
    const pastedFiles = [];
    for (const it of items) {
      if (it.kind === "file") {
        const f = it.getAsFile();
        if (f) pastedFiles.push(f);
      }
    }
    if (!pastedFiles.length) return;
    const plainTxt = e.clipboardData?.getData("text/plain") || "";
    if (!plainTxt) {
      e.preventDefault();
    }
    await addAttachmentFiles(pastedFiles);
    const allImages = pastedFiles.every((f) => INLINE_IMAGE_MIMES.has((f.type || "").toLowerCase()));
    showToast(`已添加 ${pastedFiles.length} 个${allImages ? "图片" : "附件"}`, "success");
  });

  // 全窗口文件拖拽上传遮罩
  let dragDepth = 0;
  const dropOverlay = $("drop-overlay");
  const hasFileDrag = (e) => e.dataTransfer && [...(e.dataTransfer.types || [])].includes("Files");
  window.addEventListener("dragenter", (e) => {
    if (!state.authenticated || !hasFileDrag(e)) return;
    e.preventDefault();
    dragDepth++;
    if (dropOverlay) dropOverlay.classList.remove("hidden");
  });
  window.addEventListener("dragover", (e) => {
    if (!state.authenticated || !hasFileDrag(e)) return;
    e.preventDefault();
  });
  window.addEventListener("dragleave", () => {
    if (dragDepth <= 0) return;
    dragDepth--;
    if (dragDepth === 0 && dropOverlay) dropOverlay.classList.add("hidden");
  });
  window.addEventListener("drop", async (e) => {
    if (!state.authenticated || !hasFileDrag(e)) return;
    e.preventDefault();
    dragDepth = 0;
    if (dropOverlay) dropOverlay.classList.add("hidden");
    const files = [...(e.dataTransfer?.files || [])];
    if (files.length) await addAttachmentFiles(files);
  });

  const bannerNoticeEl = $("banner-notice");
  if (bannerNoticeEl) {
    bannerNoticeEl.addEventListener("click", (e) => {
      const btn = e.target.closest("[data-recover-node]");
      if (!btn || btn.disabled) return;
      const nodeId = btn.dataset.recoverNode;
      if (nodeId) triggerNodeRecover(nodeId, { manual: true });
    });
  }

  $("attachment-bar").addEventListener("click", (e) => {
    const thumb = e.target.closest("[data-lightbox-src]");
    if (thumb) {
      openLightbox(thumb.dataset.lightboxSrc);
      return;
    }
    const btn = e.target.closest("[data-rm-att]");
    if (!btn) return;
    const idx = Number(btn.dataset.rmAtt);
    const removed = state.attachments.splice(idx, 1)[0];
    if (removed && removed.previewUrl) {
      try { URL.revokeObjectURL(removed.previewUrl); } catch {}
    }
    saveCurrentDraft();
    renderAttachments();
  });

  document.addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    if (e.key === "Escape") {
      if (window.__agentHubHandleBack(true)) {
        e.preventDefault();
      }
      return;
    }
    if (LinkFocus.blocked() || window.MeshPilotRDP?.handlesKeyboard()) return;
    if ($("chat-index").open) return;
    const mod = e.metaKey || e.ctrlKey;
    if (!mod) return;
    if (e.key.toLowerCase() === "k") {
      e.preventDefault();
      if (window.innerWidth <= 768) {
        openMobileDrawer();
      } else if (state.sidebarCollapsed) {
        toggleDesktopSidebar();
      }
      setTimeout(() => {
        $("session-search").focus();
        $("session-search").select();
      }, 30);
    } else if (e.key === "\\") {
      if (window.innerWidth > 768) {
        e.preventDefault();
        toggleDesktopSidebar();
      }
    }
  });

  if ($("sheet-backdrop")) {
    $("sheet-backdrop").addEventListener("click", closeMenus);
  }
  if ($("mobile-new-chat-btn")) {
    $("mobile-new-chat-btn").addEventListener("click", () => startNewChat());
  }

  // 响应式把「电脑 / 目录 / 模型 / 思考深度」切到手机端拇指操作区，桌面端置于输入框底部附件按钮旁
  function syncResponsiveLayout() {
    const pills = document.querySelector(".context-pills");
    const mobileSlot = $("mobile-context-slot");
    const composerLeft = $("composer-bar-left");
    if (!pills || !mobileSlot || !composerLeft) return;
    if (window.innerWidth <= 768) {
      if (pills.parentElement !== mobileSlot) {
        mobileSlot.appendChild(pills);
      }
    } else if (pills.parentElement !== composerLeft) {
      composerLeft.appendChild(pills);
    }
    renderTopContext();
  }
  const mobileMq = window.matchMedia("(max-width: 768px)");
  if (mobileMq.addEventListener) {
    mobileMq.addEventListener("change", syncResponsiveLayout);
  }
  syncResponsiveLayout();

  // 移动端 60fps 跟手右滑拉开 / 左滑关闭抽屉手势（带速度惯性判定，避免在代码块/表格横滑时误触）
  let touchStartX = 0;
  let touchStartY = 0;
  let touchStartTime = 0;
  let touchDrawerOpen = false;
  let touchTracking = false;
  let touchEligible = false;
  let touchDrawerW = 280;
  let touchLastProgress = 0;

  function isInsideHorizontalScroller(target) {
    let el = target;
    while (el && el !== document.body) {
      if (el.matches && el.matches("pre, table, .md-table-wrap, .context-pills, .attachment-bar, input, textarea")) {
        return true;
      }
      if (el.scrollWidth > el.clientWidth + 4 && getComputedStyle(el).overflowX !== "visible") {
        return true;
      }
      el = el.parentElement;
    }
    return false;
  }

  document.addEventListener("touchstart", (e) => {
    if (window.innerWidth > 768 || e.touches.length !== 1) return;
    if (!$("dir-modal").classList.contains("hidden") || !$("quota-modal").classList.contains("hidden") || !$("img-lightbox").classList.contains("hidden") || ($("doc-lightbox") && !$("doc-lightbox").classList.contains("hidden")) || ($("rdp-overlay") && !$("rdp-overlay").classList.contains("hidden"))) {
      touchEligible = false;
      return;
    }
    const t = e.touches[0];
    const sb = $("sidebar");
    touchStartX = t.clientX;
    touchStartY = t.clientY;
    touchStartTime = Date.now();
    touchDrawerOpen = sb.classList.contains("open");
    touchDrawerW = sb.offsetWidth || 280;
    touchTracking = false;
    if (touchDrawerOpen) {
      touchEligible = true;
      touchLastProgress = 1;
    } else {
      const fromLeftEdge = touchStartX <= 72;
      const inChat = Boolean(e.target && e.target.closest && e.target.closest(".chat-scroll, .welcome-view"));
      touchEligible = (fromLeftEdge || inChat) && !isInsideHorizontalScroller(e.target);
      touchLastProgress = 0;
    }
  }, { passive: true });

  document.addEventListener("touchmove", (e) => {
    if (!touchEligible || window.innerWidth > 768 || e.touches.length !== 1) return;
    const t = e.touches[0];
    const dx = t.clientX - touchStartX;
    const dy = t.clientY - touchStartY;
    if (!touchTracking) {
      if (Math.abs(dy) > 14 && Math.abs(dy) > Math.abs(dx)) {
        touchEligible = false;
        return;
      }
      if ((!touchDrawerOpen && dx > 12 && dx > Math.abs(dy) * 1.25) ||
          (touchDrawerOpen && dx < -12 && Math.abs(dx) > Math.abs(dy) * 1.25)) {
        touchTracking = true;
        closeMenus();
        const sb = $("sidebar");
        const bd = $("drawer-backdrop");
        sb.classList.add("dragging");
        bd.classList.remove("hidden");
        bd.classList.add("dragging");
      } else {
        return;
      }
    }
    const base = touchDrawerOpen ? 0 : -touchDrawerW;
    const tx = Math.max(-touchDrawerW, Math.min(0, base + dx));
    touchLastProgress = 1 + tx / touchDrawerW;
    $("sidebar").style.transform = `translate3d(${tx}px, 0, 0)`;
    $("drawer-backdrop").style.opacity = String(Math.max(0, Math.min(1, touchLastProgress)));
  }, { passive: true });

  function finishDrawerSwipe(e) {
    if (!touchTracking) {
      touchEligible = false;
      return;
    }
    touchTracking = false;
    touchEligible = false;
    const t = (e.changedTouches && e.changedTouches[0]) || null;
    const dx = t ? (t.clientX - touchStartX) : 0;
    const dt = Math.max(16, Date.now() - touchStartTime);
    const vx = dx / dt;
    if (touchDrawerOpen) {
      if (touchLastProgress < 0.68 || vx < -0.32) {
        closeMobileDrawer();
      } else {
        openMobileDrawer();
      }
    } else {
      if (touchLastProgress > 0.32 || vx > 0.32) {
        openMobileDrawer();
      } else {
        closeMobileDrawer();
      }
    }
  }
  document.addEventListener("touchend", finishDrawerSwipe, { passive: true });
  document.addEventListener("touchcancel", finishDrawerSwipe, { passive: true });

  setInterval(() => {
    if (!state.authenticated) return;
    api("/hub/api/nodes").then((r) => {
      state.nodes = r.nodes || [];
      renderNodeStatusBar();
      renderTopContext();
      renderSessions();
    }).catch(() => {});
  }, 15000);

  function resyncOnResume(force = false) {
    if (!state.authenticated) return;
    const now = Date.now();
    if (!force && now - lastResumeSyncAt < 1800) return;
    lastResumeSyncAt = now;
    if (!state.ws || state.ws.readyState !== WebSocket.OPEN) {
      connectRealtime();
    } else if (state.currentSessionId) {
      subscribeSessionWS(state.currentSessionId);
    }
    loadSessions();
    window.dispatchEvent(new CustomEvent("meshpilot:automations-changed", { detail: { action: "resume" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:todos-changed", { detail: { action: "resume" } }));
    window.dispatchEvent(new CustomEvent("meshpilot:assistants-changed", { detail: { action: "resume" } }));
    loadModels();
    loadNodes();
    loadQuota(false);
    if (state.currentSessionId) {
      syncCurrentSessionMessages(state.currentSessionId, true);
    }
  }

  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      resyncOnResume(false);
    }
  });
  window.addEventListener("focus", () => resyncOnResume(false));
  window.addEventListener("online", () => resyncOnResume(true));

  // 检测 Windows/macOS 原生桌面壳，去掉与系统标题栏重复的品牌栏，改为 Codex 风格单行侧边栏头部
  function initNativeDesktopChrome() {
    const ua = navigator.userAgent || "";
    const isNativeDesktop = /LinkWindows|LinkMac|MeshPilotWindows|AgentHubWindows|AgentHubDesktop|MeshPilotMac|AgentHubMac/i.test(ua);
    if (!isNativeDesktop) return;
    document.body.classList.add("native-desktop");
    const head = document.querySelector(".sidebar-head");
    const newBtn = $("new-chat-btn");
    const themeBtn = $("theme-btn");
    if (head && newBtn && themeBtn && newBtn.parentElement !== head) {
      head.insertBefore(newBtn, themeBtn);
    }
  }
  // 向独立模块（如远程桌面 rdp.js、悬浮浏览器、自动化管理）暴露安全桥接接口
  window.MeshPilotBridge = {
    getNodes: () => state.nodes,
    setNodes: (list) => applyNodesList(list),
    refreshNodes: () => loadNodes(),
    getLocalClientNodeId: () => LOCAL_CLIENT_NODE_ID,
    isLocalClientNode: (nodeId) => isLocalClientNode(nodeId),
    getNodeDisplayName: (nodeId) => nodeDisplayName(nodeId),
    getRemoteControlNodes: () => getRemoteControlNodes(),
    getModels: () => state.models,
    getCurrentModel: () => state.currentModel,
    getActiveNodeId: () => activeNodeId(),
    getActiveProjectDir: () => activeProjectDir(),
    attachFiles: (files) => addAttachmentFiles(files),
    hasDraft: () => Boolean(composer.value.trim() || state.attachments.length || state.sending),
    showToast: (msg, type) => showToast(msg, type),
    confirmDialog: openDialog,
    getCurrentSessionId: () => state.currentSessionId,
    getCurrentSession: () => currentSession(),
    getSessions: () => state.sessions,
    getUnreadDoneSessions: () => state.unreadDoneSessions,
    isAuthenticated: () => state.authenticated,
    refreshSessions: () => loadSessions(),
    openSessionById: async (sessionId) => {
      if (!sessionId) return false;
      closeMobileDrawer();
      window.MeshPilotRDP?.showChat();
      await loadSessions();
      return Boolean(await selectSession(sessionId)) && state.currentSessionId === sessionId;
    },
    selectSession: async (sessionId) => {
      return window.MeshPilotBridge.openSessionById(sessionId);
    },
    setActiveAutomationSessions: (map) => {
      state.activeAutomationBySession = map instanceof Map ? map : new Map();
      renderSessions();
      renderTopContext();
    },
    setAssistantSessions: (ids) => {
      const next = ids instanceof Set ? new Set(ids) : new Set(Array.isArray(ids) ? ids : []);
      const prev = state.assistantPrimarySessionIds;
      let changed = next.size !== prev.size;
      if (!changed) {
        for (const id of next) {
          if (!prev.has(id)) { changed = true; break; }
        }
      }
      state.assistantPrimarySessionIds = next;
      if (changed) renderSessions();
    },
    setAssistantPolicies: (policyMap) => {
      state.assistantPolicyBySession = policyMap instanceof Map ? policyMap : new Map();
      if (state.currentSessionId && state.streaming) updateSendButton();
    },
    jumpToMessageId: (msgId) => jumpToMessageId(msgId),
    focusComposer: () => { if (composer) composer.focus(); },
    closeMobileDrawer: () => closeMobileDrawer(),
    resyncChat: () => resyncOnResume(true),
    fillComposerAndSend: async (text, autoSend) => {
      if (composer && text) {
        composer.value = composer.value ? `${composer.value}\n${text}` : text;
        composer.dispatchEvent(new Event("input"));
      }
      if (autoSend) {
        return handleSend();
      } else if (composer) {
        composer.focus();
      }
    },
  };

  initNativeDesktopChrome();

  const urlParams = new URLSearchParams(location.search);
  const pageMode = urlParams.get("mode") || "";
  const isStandaloneRdp = pageMode === "rdp";
  const isDetachedWindow = urlParams.get("detached") === "1" || isStandaloneRdp;
  if (isStandaloneRdp) {
    document.body.classList.add("rdp-standalone");
  }

  (async () => {
    let authed = false;
    try {
      const res = await fetch("/hub/api/auth/me", { credentials: "same-origin" }).then((r) => r.json());
      authed = Boolean(res && res.authenticated);
    } catch {
      authed = false;
    }
    if (!authed) {
      showLogin();
      return;
    }
    if (isStandaloneRdp) {
      state.authenticated = true;
      $("login-view")?.classList.add("hidden");
      $("app-view")?.classList.add("hidden");
      await identifyNode();
      await loadNodes().catch(() => {});
      const targetNode = urlParams.get("node") || "";
      const dispParam = parseInt(urlParams.get("display") || "0", 10);
      const multiView = urlParams.get("view") === "all";
      if (window.MeshPilotRDP) {
        window.MeshPilotRDP.initDesktopTabs?.({ standalone: true, mode: "rdp" });
        window.MeshPilotRDP.open(targetNode, {
          display: Number.isFinite(dispParam) && dispParam >= 0 ? dispParam : 0,
          multiView,
          standalone: true,
        });
      }
    } else {
      showApp();
      loadAll();
    }
  })();
})();
