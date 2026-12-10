/*
 * Link Hub 对话架构图渲染器（支持 Mermaid 与内联 SVG）：
 * - 按需懒加载本地自托管 /mermaid.min.js（离线可用，不拖慢无图对话首屏）
 * - SVG 内存缓存防流式输出闪烁，支持亮/暗主题实时重绘
 * - 支持 图表/源码 切换、一键下载 SVG、全屏交互查看器（桌面滚轮/拖拽 + 手机双指捏合缩放/单指平移/双击复位）
 */
(function () {
  "use strict";

  const svgCache = new Map(); // cacheKey (theme::kind::code) -> { svg, error }
  const codeStore = new Map(); // key -> { kind, code }
  let mermaidLoadPromise = null;
  let lastInitTheme = "";
  let renderSeq = 0;
  let renderQueue = Promise.resolve();

  function currentTheme() {
    return document.documentElement.dataset.theme === "dark" ? "dark" : "light";
  }

  function hashString(str) {
    let h1 = 0xdeadbeef ^ str.length;
    let h2 = 0x41c6ce57 ^ str.length;
    for (let i = 0; i < str.length; i++) {
      const ch = str.charCodeAt(i);
      h1 = Math.imul(h1 ^ ch, 2654435761);
      h2 = Math.imul(h2 ^ ch, 1597334677);
    }
    h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
    h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
    return (4294967296 * (2097151 & h2) + (h1 >>> 0)).toString(36);
  }

  function escHtml(s) {
    return String(s == null ? "" : s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  // 对内联 SVG 做严格安全清洗，去除脚本、事件处理器与危险外链
  function sanitizeSvg(raw) {
    const parser = new DOMParser();
    const doc = parser.parseFromString(String(raw || ""), "image/svg+xml");
    const parseErr = doc.querySelector("parsererror");
    const svg = doc.documentElement;
    if (parseErr || !svg || svg.tagName.toLowerCase() !== "svg") {
      throw new Error("SVG 语法格式无效");
    }
    const blockedTags = new Set(["script", "foreignobject", "iframe", "object", "embed", "link", "meta"]);
    const walk = (el) => {
      for (const child of Array.from(el.children)) {
        const tag = child.tagName.toLowerCase();
        if (blockedTags.has(tag)) {
          child.remove();
          continue;
        }
        for (const attr of Array.from(child.attributes)) {
          const name = attr.name.toLowerCase();
          const val = String(attr.value || "").trim().toLowerCase();
          if (name.startsWith("on") || val.startsWith("javascript:") || val.startsWith("data:text/html")) {
            child.removeAttribute(attr.name);
          }
        }
        walk(child);
      }
    };
    for (const attr of Array.from(svg.attributes)) {
      const name = attr.name.toLowerCase();
      if (name.startsWith("on")) svg.removeAttribute(attr.name);
    }
    walk(svg);
    if (!svg.getAttribute("xmlns")) {
      svg.setAttribute("xmlns", "http://www.w3.org/2000/svg");
    }
    return new XMLSerializer().serializeToString(svg);
  }

  function loadMermaidRuntime() {
    if (window.mermaid && typeof window.mermaid.render === "function") {
      return Promise.resolve(window.mermaid);
    }
    if (mermaidLoadPromise) return mermaidLoadPromise;
    mermaidLoadPromise = new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = "/mermaid.min.js";
      script.async = true;
      script.onload = () => {
        if (window.mermaid && typeof window.mermaid.render === "function") {
          resolve(window.mermaid);
        } else {
          mermaidLoadPromise = null;
          reject(new Error("Mermaid 运行时加载异常"));
        }
      };
      script.onerror = () => {
        mermaidLoadPromise = null;
        reject(new Error("无法加载本地 /mermaid.min.js"));
      };
      document.head.appendChild(script);
    });
    return mermaidLoadPromise;
  }

  function ensureMermaidTheme(mermaid, theme) {
    if (lastInitTheme === theme) return;
    lastInitTheme = theme;
    const isDark = theme === "dark";
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: "strict",
      theme: isDark ? "dark" : "default",
      fontFamily: '-apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif',
      flowchart: {
        useMaxWidth: false,
        htmlLabels: true,
        curve: "basis",
      },
      sequence: {
        useMaxWidth: false,
        wrap: true,
      },
      themeVariables: isDark
        ? {
            background: "transparent",
            primaryColor: "#1e293b",
            primaryTextColor: "#f1f5f9",
            primaryBorderColor: "#475569",
            lineColor: "#94a3b8",
            secondaryColor: "#172554",
            tertiaryColor: "#0f172a",
          }
        : {
            background: "transparent",
            primaryColor: "#eff6ff",
            primaryTextColor: "#0f172a",
            primaryBorderColor: "#3b82f6",
            lineColor: "#475569",
            secondaryColor: "#f8fafc",
            tertiaryColor: "#f1f5f9",
          },
    });
  }

  function isDiagramLang(lang) {
    const l = String(lang || "").trim().toLowerCase();
    return l === "mermaid" || l === "svg";
  }

  function cacheKeyFor(theme, kind, code) {
    return `${theme}::${kind}::${hashString(code)}`;
  }

  // 生成架构图 HTML 卡片；已命中缓存时同步内联 SVG，保证流式渲染 0 闪烁
  function renderBlockHtml(lang, code, streamingOpen, copyKey, highlightedHtml) {
    const kind = String(lang || "").trim().toLowerCase();
    const trimmed = String(code || "").trim();
    const idKey = `${kind}_${hashString(trimmed)}`;
    codeStore.set(idKey, { kind, code: trimmed });
    if (codeStore.size > 300) {
      const oldest = codeStore.keys().next().value;
      codeStore.delete(oldest);
    }

    const titleText = kind === "mermaid" ? "架构图 · Mermaid" : "矢量图 · SVG";
    const iconSvg = '<svg class="diagram-title-icon" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/><rect x="8.5" y="14" width="7" height="7" rx="1.5"/><path d="M6.5 10v2a1 1 0 0 0 1 1h9a1 1 0 0 0 1-1v-2"/><path d="M12 13v1"/></svg>';

    if (streamingOpen) {
      return `
        <div class="diagram-card is-streaming" data-diagram-key="${escHtml(idKey)}" data-diagram-kind="${escHtml(kind)}">
          <div class="diagram-head">
            <span class="diagram-title">${iconSvg}<span>${titleText}</span><span class="code-streaming-tag">绘制中...</span></span>
            <div class="diagram-actions">
              <button class="copy-code-btn" type="button" data-copy-key="${escHtml(copyKey)}">复制</button>
            </div>
          </div>
          <div class="diagram-source"><pre><code>${highlightedHtml}</code></pre></div>
        </div>
      `;
    }

    const theme = currentTheme();
    const cKey = cacheKeyFor(theme, kind, trimmed);
    const cached = svgCache.get(cKey);
    let stageHtml = "";
    let stateAttr = "pending";
    let showSourceDefault = false;

    if (cached && cached.svg) {
      stageHtml = `<div class="diagram-svg-inner">${cached.svg}</div><span class="diagram-zoom-hint">点击放大查看</span>`;
      stateAttr = "ready";
    } else if (cached && cached.error) {
      stageHtml = `<div class="diagram-error">图表渲染失败：${escHtml(cached.error)}</div>`;
      stateAttr = "error";
      showSourceDefault = true;
    } else {
      stageHtml = `<div class="diagram-loading"><span class="diagram-spinner"></span>正在渲染图表…</div>`;
      stateAttr = "pending";
    }

    return `
      <div class="diagram-card${showSourceDefault ? " show-source" : ""}" data-diagram-key="${escHtml(idKey)}" data-diagram-kind="${escHtml(kind)}" data-diagram-state="${stateAttr}" data-diagram-theme="${escHtml(theme)}">
        <div class="diagram-head">
          <span class="diagram-title">${iconSvg}<span>${titleText}</span></span>
          <div class="diagram-actions">
            <div class="diagram-mode-seg" role="group" aria-label="视图切换">
              <button type="button" class="diagram-mode-btn${showSourceDefault ? "" : " active"}" data-diagram-view="chart">图表</button>
              <button type="button" class="diagram-mode-btn${showSourceDefault ? " active" : ""}" data-diagram-view="source">源码</button>
            </div>
            <button type="button" class="diagram-btn" data-diagram-action="zoom" title="全屏缩放查看">放大</button>
            <button type="button" class="diagram-btn" data-diagram-action="download" title="下载 SVG 矢量图">下载</button>
            <button type="button" class="copy-code-btn" data-copy-key="${escHtml(copyKey)}">复制</button>
          </div>
        </div>
        <div class="diagram-stage" data-diagram-action="zoom" title="点击全屏缩放查看">${stageHtml}</div>
        <div class="diagram-source"><pre><code>${highlightedHtml}</code></pre></div>
      </div>
    `;
  }

  async function renderSingleSvg(kind, code, theme) {
    const cKey = cacheKeyFor(theme, kind, code);
    if (svgCache.has(cKey)) return svgCache.get(cKey);
    try {
      let svg = "";
      if (kind === "svg") {
        svg = sanitizeSvg(code);
      } else {
        const mermaid = await loadMermaidRuntime();
        ensureMermaidTheme(mermaid, theme);
        const uid = `mmd_${Date.now().toString(36)}_${++renderSeq}`;
        // Mermaid v11 render 在并发或切主题时建议串行执行，避免全局状态竞争
        const out = await mermaid.render(uid, code);
        svg = out && out.svg ? out.svg : "";
        if (!svg) throw new Error("未生成有效 SVG 内容");
      }
      const entry = { svg, error: "" };
      svgCache.set(cKey, entry);
      if (svgCache.size > 160) {
        const oldest = svgCache.keys().next().value;
        svgCache.delete(oldest);
      }
      return entry;
    } catch (err) {
      // 清理 Mermaid 报错时可能残留在 body 的临时错误容器
      document.querySelectorAll('div[id^="dmmd_"], svg[id^="mmd_"]').forEach((el) => {
        if (el.parentElement === document.body) el.remove();
      });
      const msg = (err && err.message) ? err.message : String(err || "语法错误");
      const entry = { svg: "", error: msg };
      svgCache.set(cKey, entry);
      return entry;
    }
  }

  // 扫描容器内待渲染或主题过期的架构图卡片并异步水合
  function hydrate(rootEl, forceThemeRefresh) {
    const scope = rootEl || document;
    const theme = currentTheme();
    const cards = Array.from(scope.querySelectorAll(".diagram-card:not(.is-streaming)"));
    if (!cards.length) return;

    const pending = cards.filter((card) => {
      const st = card.dataset.diagramState;
      const cardTheme = card.dataset.diagramTheme || "";
      if (forceThemeRefresh && cardTheme !== theme) return true;
      return st === "pending" || (st === "ready" && cardTheme !== theme);
    });
    if (!pending.length) return;

    renderQueue = renderQueue.then(async () => {
      for (const card of pending) {
        if (!card.isConnected) continue;
        const key = card.dataset.diagramKey || "";
        const kind = card.dataset.diagramKind || "mermaid";
        const item = codeStore.get(key);
        if (!item || !item.code) continue;

        const nowTheme = currentTheme();
        const result = await renderSingleSvg(kind, item.code, nowTheme);
        if (!card.isConnected) continue;
        const stage = card.querySelector(".diagram-stage");
        if (!stage) continue;

        card.dataset.diagramTheme = nowTheme;
        if (result.svg) {
          stage.innerHTML = `<div class="diagram-svg-inner">${result.svg}</div><span class="diagram-zoom-hint">点击放大查看</span>`;
          card.dataset.diagramState = "ready";
        } else {
          stage.innerHTML = `<div class="diagram-error">图表渲染失败：${escHtml(result.error)}</div>`;
          card.dataset.diagramState = "error";
          card.classList.add("show-source");
          const srcBtn = card.querySelector('[data-diagram-view="source"]');
          const chartBtn = card.querySelector('[data-diagram-view="chart"]');
          if (srcBtn) srcBtn.classList.add("active");
          if (chartBtn) chartBtn.classList.remove("active");
        }
      }
    }).catch(() => {});
  }

  function downloadSvg(svgMarkup, filenameBase) {
    if (!svgMarkup) return;
    const blob = new Blob([svgMarkup], { type: "image/svg+xml;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${filenameBase || "diagram"}.svg`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  // ===================== 全屏交互缩放灯箱（桌面鼠标 + 手机单指拖拽/双指捏合） =====================
  let modalEl = null;
  let modalViewport = null;
  let modalCanvas = null;
  let modalScaleLabel = null;
  let activeSvgMarkup = "";
  let activeDownloadName = "architecture-diagram";

  const viewState = {
    scale: 1,
    tx: 0,
    ty: 0,
    baseW: 800,
    baseH: 600,
    dragging: false,
    dragStartX: 0,
    dragStartY: 0,
    dragOriginTx: 0,
    dragOriginTy: 0,
    pinching: false,
    pinchDist0: 0,
    pinchScale0: 1,
    pinchMidX: 0,
    pinchMidY: 0,
    pinchTx0: 0,
    pinchTy0: 0,
    lastTapAt: 0,
  };

  function applyTransform() {
    if (!modalCanvas) return;
    modalCanvas.style.transform = `translate3d(${viewState.tx.toFixed(1)}px, ${viewState.ty.toFixed(1)}px, 0) scale(${viewState.scale.toFixed(3)})`;
    if (modalScaleLabel) {
      modalScaleLabel.textContent = `${Math.round(viewState.scale * 100)}%`;
    }
  }

  function clampScale(s) {
    return Math.min(6, Math.max(0.2, s));
  }

  function zoomAroundPoint(nextScale, clientX, clientY) {
    if (!modalViewport) return;
    const rect = modalViewport.getBoundingClientRect();
    const px = clientX - rect.left;
    const py = clientY - rect.top;
    const clamped = clampScale(nextScale);
    const ratio = clamped / viewState.scale;
    viewState.tx = px - (px - viewState.tx) * ratio;
    viewState.ty = py - (py - viewState.ty) * ratio;
    viewState.scale = clamped;
    applyTransform();
  }

  function fitDiagramToViewport() {
    if (!modalViewport || !modalCanvas) return;
    const svg = modalCanvas.querySelector("svg");
    if (!svg) return;
    // 读取 SVG 固有宽高（优先 viewBox，其次 bbox/width 属性）
    let w = 0;
    let h = 0;
    const vb = svg.getAttribute("viewBox");
    if (vb) {
      const nums = vb.trim().split(/[\s,]+/).map(Number);
      if (nums.length === 4 && nums[2] > 0 && nums[3] > 0) {
        w = nums[2];
        h = nums[3];
      }
    }
    if (!w || !h) {
      const r = svg.getBoundingClientRect();
      w = r.width / (viewState.scale || 1) || 800;
      h = r.height / (viewState.scale || 1) || 500;
    }
    svg.style.width = `${w}px`;
    svg.style.height = `${h}px`;
    svg.style.maxWidth = "none";
    svg.style.maxHeight = "none";
    viewState.baseW = w;
    viewState.baseH = h;

    const vr = modalViewport.getBoundingClientRect();
    const pad = vr.width <= 640 ? 24 : 48;
    const availW = Math.max(120, vr.width - pad * 2);
    const availH = Math.max(120, vr.height - pad * 2);
    const fitScale = clampScale(Math.min(availW / w, availH / h, 1.8));
    viewState.scale = fitScale;
    viewState.tx = (vr.width - w * fitScale) / 2;
    viewState.ty = (vr.height - h * fitScale) / 2;
    applyTransform();
  }

  function closeModal() {
    if (!modalEl) return;
    modalEl.classList.add("hidden");
    document.body.classList.remove("diagram-modal-open");
    if (modalCanvas) modalCanvas.innerHTML = "";
    activeSvgMarkup = "";
  }

  function ensureModal() {
    if (modalEl) return;
    modalEl = document.createElement("div");
    modalEl.id = "diagram-lightbox";
    modalEl.className = "diagram-lightbox hidden";
    modalEl.innerHTML = `
      <div class="diagram-lb-bar">
        <div class="diagram-lb-title">架构图预览</div>
        <div class="diagram-lb-controls">
          <button type="button" class="diagram-lb-btn" data-lb="out" title="缩小">−</button>
          <button type="button" class="diagram-lb-btn diagram-lb-scale" data-lb="reset" title="点击复位到适应屏幕">100%</button>
          <button type="button" class="diagram-lb-btn" data-lb="in" title="放大">+</button>
          <button type="button" class="diagram-lb-btn" data-lb="fit" title="适应屏幕">适应</button>
          <button type="button" class="diagram-lb-btn" data-lb="download" title="下载 SVG">下载</button>
          <button type="button" class="diagram-lb-btn diagram-lb-close" data-lb="close" title="关闭">✕</button>
        </div>
      </div>
      <div class="diagram-lb-viewport">
        <div class="diagram-lb-canvas"></div>
      </div>
      <div class="diagram-lb-tip">双指捏合或滚轮缩放 · 拖动平移 · 双击复位</div>
    `;
    document.body.appendChild(modalEl);
    modalViewport = modalEl.querySelector(".diagram-lb-viewport");
    modalCanvas = modalEl.querySelector(".diagram-lb-canvas");
    modalScaleLabel = modalEl.querySelector(".diagram-lb-scale");

    modalEl.addEventListener("click", (e) => {
      const btn = e.target.closest("[data-lb]");
      if (!btn) return;
      const act = btn.dataset.lb;
      const vr = modalViewport.getBoundingClientRect();
      const cx = vr.left + vr.width / 2;
      const cy = vr.top + vr.height / 2;
      if (act === "close") closeModal();
      else if (act === "in") zoomAroundPoint(viewState.scale * 1.28, cx, cy);
      else if (act === "out") zoomAroundPoint(viewState.scale / 1.28, cx, cy);
      else if (act === "fit" || act === "reset") fitDiagramToViewport();
      else if (act === "download") downloadSvg(activeSvgMarkup, activeDownloadName);
    });

    // 桌面鼠标滚轮缩放
    modalViewport.addEventListener("wheel", (e) => {
      e.preventDefault();
      const factor = e.deltaY < 0 ? 1.15 : 1 / 1.15;
      zoomAroundPoint(viewState.scale * factor, e.clientX, e.clientY);
    }, { passive: false });

    // 桌面鼠标拖拽平移
    modalViewport.addEventListener("mousedown", (e) => {
      if (e.button !== 0) return;
      viewState.dragging = true;
      viewState.dragStartX = e.clientX;
      viewState.dragStartY = e.clientY;
      viewState.dragOriginTx = viewState.tx;
      viewState.dragOriginTy = viewState.ty;
      modalViewport.classList.add("is-dragging");
    });
    window.addEventListener("mousemove", (e) => {
      if (!viewState.dragging) return;
      viewState.tx = viewState.dragOriginTx + (e.clientX - viewState.dragStartX);
      viewState.ty = viewState.dragOriginTy + (e.clientY - viewState.dragStartY);
      applyTransform();
    });
    window.addEventListener("mouseup", () => {
      if (!viewState.dragging) return;
      viewState.dragging = false;
      modalViewport.classList.remove("is-dragging");
    });

    // 桌面双击切换放大/适应屏幕
    modalViewport.addEventListener("dblclick", (e) => {
      if (viewState.scale < 1.35) {
        zoomAroundPoint(2.0, e.clientX, e.clientY);
      } else {
        fitDiagramToViewport();
      }
    });

    // 手机单指拖拽 + 双指捏合缩放 + 双击复位
    modalViewport.addEventListener("touchstart", (e) => {
      if (e.touches.length === 1) {
        const now = Date.now();
        if (now - viewState.lastTapAt < 280) {
          e.preventDefault();
          const t = e.touches[0];
          if (viewState.scale < 1.35) {
            zoomAroundPoint(2.0, t.clientX, t.clientY);
          } else {
            fitDiagramToViewport();
          }
          viewState.lastTapAt = 0;
          return;
        }
        viewState.lastTapAt = now;
        viewState.pinching = false;
        viewState.dragging = true;
        viewState.dragStartX = e.touches[0].clientX;
        viewState.dragStartY = e.touches[0].clientY;
        viewState.dragOriginTx = viewState.tx;
        viewState.dragOriginTy = viewState.ty;
      } else if (e.touches.length === 2) {
        e.preventDefault();
        viewState.dragging = false;
        viewState.pinching = true;
        const t0 = e.touches[0];
        const t1 = e.touches[1];
        const rect = modalViewport.getBoundingClientRect();
        viewState.pinchDist0 = Math.hypot(t1.clientX - t0.clientX, t1.clientY - t0.clientY) || 1;
        viewState.pinchScale0 = viewState.scale;
        viewState.pinchMidX = (t0.clientX + t1.clientX) / 2 - rect.left;
        viewState.pinchMidY = (t0.clientY + t1.clientY) / 2 - rect.top;
        viewState.pinchTx0 = viewState.tx;
        viewState.pinchTy0 = viewState.ty;
      }
    }, { passive: false });

    modalViewport.addEventListener("touchmove", (e) => {
      if (viewState.pinching && e.touches.length === 2) {
        e.preventDefault();
        const t0 = e.touches[0];
        const t1 = e.touches[1];
        const dist = Math.hypot(t1.clientX - t0.clientX, t1.clientY - t0.clientY) || 1;
        const rect = modalViewport.getBoundingClientRect();
        const curMidX = (t0.clientX + t1.clientX) / 2 - rect.left;
        const curMidY = (t0.clientY + t1.clientY) / 2 - rect.top;
        const nextScale = clampScale(viewState.pinchScale0 * (dist / viewState.pinchDist0));
        const ratio = nextScale / viewState.pinchScale0;
        viewState.scale = nextScale;
        viewState.tx = curMidX - (viewState.pinchMidX - viewState.pinchTx0) * ratio;
        viewState.ty = curMidY - (viewState.pinchMidY - viewState.pinchTy0) * ratio;
        applyTransform();
      } else if (viewState.dragging && e.touches.length === 1) {
        e.preventDefault();
        viewState.tx = viewState.dragOriginTx + (e.touches[0].clientX - viewState.dragStartX);
        viewState.ty = viewState.dragOriginTy + (e.touches[0].clientY - viewState.dragStartY);
        applyTransform();
      }
    }, { passive: false });

    modalViewport.addEventListener("touchend", (e) => {
      if (e.touches.length < 2) viewState.pinching = false;
      if (e.touches.length === 0) viewState.dragging = false;
      else if (e.touches.length === 1) {
        viewState.dragging = true;
        viewState.dragStartX = e.touches[0].clientX;
        viewState.dragStartY = e.touches[0].clientY;
        viewState.dragOriginTx = viewState.tx;
        viewState.dragOriginTy = viewState.ty;
      }
    });

    window.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && modalEl && !modalEl.classList.contains("hidden")) {
        closeModal();
      }
    });
    window.addEventListener("resize", () => {
      if (modalEl && !modalEl.classList.contains("hidden")) {
        fitDiagramToViewport();
      }
    });
  }

  function openModalWithSvg(svgMarkup, title) {
    if (!svgMarkup) return;
    ensureModal();
    activeSvgMarkup = svgMarkup;
    activeDownloadName = title || "architecture-diagram";
    modalCanvas.innerHTML = svgMarkup;
    modalEl.classList.remove("hidden");
    document.body.classList.add("diagram-modal-open");
    requestAnimationFrame(() => fitDiagramToViewport());
  }

  // 全局事件委托：处理卡片内的 图表/源码 切换、放大、下载
  document.addEventListener("click", (e) => {
    const viewBtn = e.target.closest("[data-diagram-view]");
    if (viewBtn) {
      const card = viewBtn.closest(".diagram-card");
      if (!card) return;
      const mode = viewBtn.dataset.diagramView;
      const showSrc = mode === "source";
      card.classList.toggle("show-source", showSrc);
      card.querySelectorAll("[data-diagram-view]").forEach((b) => {
        b.classList.toggle("active", b.dataset.diagramView === mode);
      });
      return;
    }

    const actBtn = e.target.closest("[data-diagram-action]");
    if (actBtn) {
      const card = actBtn.closest(".diagram-card");
      if (!card) return;
      const action = actBtn.dataset.diagramAction;
      if (action === "zoom" && card.dataset.diagramState !== "ready") return;
      const svgEl = card.querySelector(".diagram-svg-inner svg");
      if (!svgEl) return;
      const svgMarkup = new XMLSerializer().serializeToString(svgEl);
      const kind = card.dataset.diagramKind || "diagram";
      if (action === "zoom") {
        openModalWithSvg(svgMarkup, `link-${kind}-${Date.now()}`);
      } else if (action === "download") {
        downloadSvg(svgMarkup, `link-${kind}-${Date.now()}`);
      }
    }
  });

  // 主题切换时自动重绘当前页面的全部 Mermaid 图表
  window.addEventListener("meshpilot:theme-changed", () => {
    hydrate(document, true);
  });

  window.LinkDiagrams = {
    isDiagramLang,
    renderBlockHtml,
    hydrate,
    openModalWithSvg,
  };
})();
