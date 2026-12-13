/*
 * Link 三端客户端版本检测与软件内一键自更新模块：
 * - 统一对接 macOS (WKWebView) / Windows (WebView2) / Android (WebView) 原生更新桥接
 * - 启动自动静默检测新版本；侧边栏底部提供「更新」入口，浏览器端也可一键下载三端安装包
 */
(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const openBtn = $("client-update-btn");
  const modal = $("client-update-modal");
  const bodyEl = $("client-update-body");
  const closeBtn = $("client-update-close-btn");
  const refreshBtn = $("client-update-refresh-btn");
  if (!openBtn || !modal || !bodyEl) return;

  const PLATFORM_NAMES = {
    macos: "macOS 客户端",
    windows: "Windows 客户端",
    android: "Android 客户端",
  };

  const state = {
    open: false,
    loading: false,
    error: "",
    checked: false,
    hasUpdate: false,
    latest: null,
    releases: {},
    bannerDismissedKey: "",
    progress: null, // { state: downloading|verifying|installing|done|error, progress: 0..100, message: "" }
  };

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }
  function esc(s) {
    return String(s == null ? "" : s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  function formatBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return "";
    if (v < 1024 * 1024) return `${(v / 1024).toFixed(0)} KB`;
    return `${(v / (1024 * 1024)).toFixed(2)} MB`;
  }

  function detectNativeInfo() {
    if (window.__LINK_NATIVE_APP__ && typeof window.__LINK_NATIVE_APP__ === "object") {
      return window.__LINK_NATIVE_APP__;
    }
    try {
      if (window.AgentHubAndroid?.getClientInfo) {
        const parsed = JSON.parse(window.AgentHubAndroid.getClientInfo());
        if (parsed && parsed.platform) {
          window.__LINK_NATIVE_APP__ = parsed;
          return parsed;
        }
      }
    } catch {}

    // 兼容旧版尚未注入 __LINK_NATIVE_APP__ 的桌面/安卓外壳（让旧客户端也能一眼看到新版本并下载覆盖）
    const ua = navigator.userAgent || "";
    if (/LinkMac|MeshPilotMac|AgentHubMac/i.test(ua)) {
      return { platform: "macos", version: "1.0.0", build: 1, supportsSelfUpdate: false };
    }
    if (/LinkWindows|MeshPilotWindows|AgentHubWindows/i.test(ua)) {
      return { platform: "windows", version: "1.0.0", build: 1, supportsSelfUpdate: false };
    }
    if (/LinkAndroid|AgentHubAndroid/i.test(ua)) {
      return { platform: "android", version: "1.0.2", build: 3, supportsSelfUpdate: false };
    }
    return null;
  }

  function updateSidebarButton() {
    if (!openBtn) return;
    openBtn.classList.toggle("has-update", state.hasUpdate);
    openBtn.textContent = state.hasUpdate ? "新版本" : "客户端";
    const info = detectNativeInfo();
    openBtn.title = state.hasUpdate && state.latest
      ? `发现 ${PLATFORM_NAMES[info?.platform] || "客户端"} v${state.latest.version}，点击一键升级`
      : "查看客户端版本与下载安装包";
  }

  function showUpdateBanner() {
    const info = detectNativeInfo();
    if (!info || !state.hasUpdate || !state.latest) return;
    const key = `${info.platform}:${state.latest.version}:${state.latest.build}`;
    if (state.bannerDismissedKey === key) return;
    let bar = document.getElementById("client-update-banner");
    if (!bar) {
      bar = document.createElement("div");
      bar.id = "client-update-banner";
      bar.className = "client-update-banner";
      document.body.appendChild(bar);
    }
    bar.innerHTML = `
      <span class="client-update-banner-dot"></span>
      <span class="client-update-banner-text">发现 ${esc(PLATFORM_NAMES[info.platform] || "客户端")} <strong>v${esc(state.latest.version)}</strong></span>
      <button type="button" class="client-update-banner-act" data-cu-act="open">查看升级</button>
      <button type="button" class="client-update-banner-x" data-cu-act="dismiss" aria-label="忽略">×</button>
    `;
    bar.onclick = (e) => {
      const act = e.target.closest("[data-cu-act]")?.dataset?.cuAct;
      if (act === "dismiss") {
        state.bannerDismissedKey = key;
        bar.remove();
      } else if (act === "open") {
        bar.remove();
        openModal();
      }
    };
  }

  async function triggerNativeInstall(rel) {
    const info = detectNativeInfo();
    if (!rel || !rel.downloadUrl || !rel.sha256) {
      toast("更新包元数据不完整，无法开始升级", "error");
      return;
    }
    const absUrl = new URL(rel.downloadUrl, window.location.origin).toString();
    const payload = {
      url: absUrl,
      sha256: rel.sha256,
      version: rel.version || "",
      build: Number(rel.build || 0),
    };

    if (!info || !info.supportsSelfUpdate) {
      // 旧版外壳或普通浏览器：走直接下载安装包
      window.location.href = absUrl;
      toast("正在下载新版本安装包…", "info");
      return;
    }

    if (!await LinkDrafts.flush()) return;
    state.progress = { state: "downloading", progress: 1, message: `正在准备下载 v${rel.version}…` };
    render();

    try {
      if (info.platform === "macos" && window.webkit?.messageHandlers?.agentHubTheme) {
        window.webkit.messageHandlers.agentHubTheme.postMessage("update:start:" + JSON.stringify(payload));
        return;
      }
      if (info.platform === "windows" && window.chrome?.webview?.postMessage) {
        window.chrome.webview.postMessage("update:start:" + JSON.stringify(payload));
        return;
      }
      if (info.platform === "android" && window.AgentHubAndroid?.startNativeUpdate) {
        window.AgentHubAndroid.startNativeUpdate(absUrl, rel.sha256, rel.version || "");
        return;
      }
      throw new Error("当前客户端暂未注册原生自更新通道");
    } catch (err) {
      state.progress = { state: "error", progress: 0, message: err.message || "启动原生升级失败" };
      render();
    }
  }

  async function checkUpdates({ silent = true, openIfManual = false } = {}) {
    const info = detectNativeInfo();
    if (!silent) {
      state.loading = true;
      state.error = "";
      if (state.open) render();
    }
    try {
      const qs = new URLSearchParams();
      if (info?.platform) qs.set("platform", info.platform);
      if (info?.version) qs.set("version", info.version);
      if (info?.build) qs.set("build", String(info.build));
      const res = await fetch(`/hub/api/updates/check?${qs.toString()}`, { credentials: "same-origin" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      state.checked = true;
      state.hasUpdate = Boolean(data.hasUpdate);
      state.latest = data.latest || null;
      state.releases = data.releases || {};
      state.error = "";
      updateSidebarButton();
      if (state.hasUpdate && silent) {
        showUpdateBanner();
      }
      if (openIfManual) {
        openModal(false);
      }
    } catch (err) {
      state.error = err.message || "检查更新失败";
      if (!silent) toast(state.error, "error");
    } finally {
      state.loading = false;
      if (state.open) render();
    }
  }

  function renderProgressBox() {
    const p = state.progress;
    if (!p) return "";
    const pct = Math.max(0, Math.min(100, Number(p.progress || 0)));
    const cls = p.state === "error" ? " is-err" : (p.state === "done" ? " is-done" : "");
    return `
      <div class="cu-progress${cls}">
        <div class="cu-progress-head">
          <span>${esc(p.message || "正在更新…")}</span>
          ${p.state !== "error" ? `<span>${pct}%</span>` : ""}
        </div>
        ${p.state !== "error" ? `<div class="cu-progress-track"><div class="cu-progress-bar" style="width:${pct}%"></div></div>` : ""}
      </div>
    `;
  }

  function render() {
    const info = detectNativeInfo();
    const isBusy = state.progress && ["downloading", "verifying", "installing"].includes(state.progress.state);

    let currentCard = "";
    if (info) {
      const platName = PLATFORM_NAMES[info.platform] || info.platform;
      const latest = state.latest;
      const statusBadge = state.loading
        ? `<span class="cu-badge">检查中…</span>`
        : (state.hasUpdate && latest
          ? `<span class="cu-badge is-new">可升级至 v${esc(latest.version)}</span>`
          : `<span class="cu-badge is-ok">已是最新</span>`);

      let actionHtml = "";
      if (state.hasUpdate && latest) {
        const btnText = info.supportsSelfUpdate
          ? (isBusy ? "升级中…" : `一键升级至 v${latest.version}`)
          : `下载新版安装包 v${latest.version}`;
        actionHtml = `
          <div class="cu-current-actions">
            <button type="button" class="btn-primary cu-upgrade-btn" data-cu-upgrade="1" ${isBusy ? "disabled" : ""}>${esc(btnText)}</button>
            ${!info.supportsSelfUpdate ? `<span class="cu-tip">当前外壳为早期版本，下载覆盖安装一次后即可开启后续软件内一键自更新</span>` : ""}
          </div>
        `;
      }

      currentCard = `
        <div class="cu-card">
          <div class="cu-card-head">
            <div>
              <div class="cu-card-title">${esc(platName)}</div>
              <div class="cu-card-sub">当前版本 v${esc(info.version || "1.0.0")} (build ${esc(info.build || 1)})${info.platform === "macos" ? " · 持久签名防丢权限" : ""}</div>
            </div>
            ${statusBadge}
          </div>
          ${latest?.notes ? `<div class="cu-notes">${esc(latest.notes)}</div>` : ""}
          ${renderProgressBox()}
          ${actionHtml}
        </div>
      `;
    } else {
      currentCard = `
        <div class="cu-card">
          <div class="cu-card-head">
            <div>
              <div class="cu-card-title">当前在浏览器中运行</div>
              <div class="cu-card-sub">网页端随云端自动热更新，下方可随时下载桌面与手机客户端</div>
            </div>
            <span class="cu-badge is-ok">Web 自动同步</span>
          </div>
        </div>
      `;
    }

    const order = ["macos", "windows", "android"];
    const rowsHtml = order.map((plat) => {
      const rel = state.releases?.[plat];
      if (!rel) {
        return `
          <div class="cu-rel-row is-empty">
            <div class="cu-rel-info">
              <div class="cu-rel-name">${esc(PLATFORM_NAMES[plat])}</div>
              <div class="cu-rel-meta">尚未发布安装包</div>
            </div>
          </div>
        `;
      }
      const isCur = info?.platform === plat;
      return `
        <div class="cu-rel-row">
          <div class="cu-rel-info">
            <div class="cu-rel-name">${esc(PLATFORM_NAMES[plat])}${isCur ? ` <span class="cu-cur-tag">当前设备</span>` : ""}</div>
            <div class="cu-rel-meta">v${esc(rel.version)} (build ${esc(rel.build)}) · ${esc(formatBytes(rel.size))}${rel.notes ? ` · ${esc(rel.notes)}` : ""}</div>
          </div>
          <a class="btn-ghost cu-dl-btn" href="${esc(rel.downloadUrl)}" download="${esc(rel.fileName || "")}">下载</a>
        </div>
      `;
    }).join("");

    const errHtml = state.error ? `<div class="cu-err">${esc(state.error)}</div>` : "";
    bodyEl.innerHTML = `
      ${errHtml}
      ${currentCard}
      <div class="cu-section-title">全部客户端安装包</div>
      <div class="cu-rel-list">${rowsHtml}</div>
    `;
  }

  function openModal(triggerRefresh = true) {
    state.open = true;
    modal.classList.remove("hidden");
    render();
    if (triggerRefresh) {
      checkUpdates({ silent: false, openIfManual: false });
    }
  }

  function closeModal() {
    state.open = false;
    modal.classList.add("hidden");
  }

  openBtn.addEventListener("click", () => {
    bridge()?.closeMobileDrawer?.();
    openModal(true);
  });
  if (closeBtn) closeBtn.addEventListener("click", closeModal);
  if (refreshBtn) refreshBtn.addEventListener("click", () => checkUpdates({ silent: false }));
  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });

  bodyEl.addEventListener("click", (e) => {
    if (e.target.closest("[data-cu-upgrade]")) {
      triggerNativeInstall(state.latest);
    }
  });

  window.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !e.defaultPrevented && state.open) closeModal();
  });

  // 供原生壳（托盘菜单 / 回调）双向调用
  window.__linkCheckClientUpdate = (manual = true) => {
    checkUpdates({ silent: !manual, openIfManual: Boolean(manual) });
  };
  window.__linkNativeUpdateProgress = (payload) => {
    if (!payload || typeof payload !== "object") return;
    state.progress = {
      state: String(payload.state || "downloading"),
      progress: Number(payload.progress || 0),
      message: String(payload.message || ""),
    };
    if (!state.open && state.progress.state === "error") {
      toast(state.progress.message || "更新失败", "error");
    }
    if (state.open) render();
  };

  // 页面登录后 2.5 秒静默检查一次新版本
  setTimeout(() => {
    const appView = $("app-view");
    if (appView && !appView.classList.contains("hidden")) {
      checkUpdates({ silent: true });
    }
  }, 2500);

  window.addEventListener("meshpilot:todos-changed", (ev) => {
    if (ev?.detail?.action === "init" && !state.checked) {
      setTimeout(() => checkUpdates({ silent: true }), 1500);
    }
  });

  updateSidebarButton();
})();
