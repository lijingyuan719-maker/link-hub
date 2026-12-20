(() => {
  "use strict";

  // 动态设备管理：支持接入任意台电脑（Windows / macOS / Linux）、自定义名称与别称、查看一键接入配置
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s || "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const modal = $("devices-modal");
  const titleEl = $("devices-modal-title");
  const countEl = $("devices-count-badge");
  const newBtn = $("devices-new-btn");
  const closeBtn = $("devices-close-btn");
  const bodyEl = $("devices-body");
  const errEl = $("devices-error");
  const footEl = $("devices-foot");
  const footHintEl = $("devices-foot-hint");
  const cancelBtn = $("devices-form-cancel");
  const saveBtn = $("devices-form-save");
  const deleteBtn = $("devices-form-delete");
  const sidebarEntryBtn = $("devices-manage-btn");

  if (!modal || !bodyEl) return;

  const ui = {
    view: "list", // list | form | setup
    editingId: "",
    saving: false,
    setupBundle: null,
    draft: null,
  };

  function bridge() { return window.MeshPilotBridge || null; }
  function toast(msg, type = "info") { bridge()?.showToast?.(msg, type); }

  function setError(msg) {
    if (!errEl) return;
    if (msg) {
      errEl.textContent = msg;
      errEl.classList.remove("hidden");
    } else {
      errEl.textContent = "";
      errEl.classList.add("hidden");
    }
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

  function osLabel(osType) {
    if (osType === "macos") return "macOS";
    if (osType === "windows") return "Windows";
    if (osType === "linux") return "Linux";
    return osType || "未知";
  }

  function isCloudNode(n) {
    return Boolean(n && !n.hasLocalMcp && !n.supportsRdp);
  }

  async function copyText(text, label) {
    try {
      await navigator.clipboard.writeText(text || "");
      toast(`已复制${label || "内容"}`, "success");
    } catch {
      const ta = document.createElement("textarea");
      ta.value = text || "";
      document.body.appendChild(ta);
      ta.select();
      try { document.execCommand("copy"); toast(`已复制${label || "内容"}`, "success"); } catch {}
      document.body.removeChild(ta);
    }
  }

  function render() {
    const nodes = bridge()?.getNodes?.() || [];
    const onlineCount = nodes.filter((n) => n.online).length;
    if (countEl) countEl.textContent = `${onlineCount}/${nodes.length} 在线`;

    if (ui.view === "list") {
      if (titleEl) titleEl.textContent = "设备管理与命名";
      if (newBtn) newBtn.classList.remove("hidden");
      if (footEl) footEl.classList.add("hidden");
      renderList(nodes);
      return;
    }

    if (ui.view === "form") {
      if (titleEl) titleEl.textContent = ui.editingId ? "编辑设备与命名" : "接入新设备";
      if (newBtn) newBtn.classList.add("hidden");
      if (footEl) footEl.classList.remove("hidden");
      if (saveBtn) {
        saveBtn.classList.remove("hidden");
        saveBtn.disabled = ui.saving;
        saveBtn.textContent = ui.saving ? "保存中…" : (ui.editingId ? "保存修改" : "创建并生成接入配置");
      }
      const curNode = ui.editingId ? nodes.find((n) => n.id === ui.editingId) : null;
      if (deleteBtn) {
        if (curNode && !curNode.builtIn && !isCloudNode(curNode)) {
          deleteBtn.classList.remove("hidden");
        } else {
          deleteBtn.classList.add("hidden");
        }
      }
      if (footHintEl) {
        footHintEl.textContent = "改名后，界面和 AI 对话均会立刻生效，可直接叫设备名";
      }
      renderForm();
      return;
    }

    if (ui.view === "setup") {
      if (titleEl) titleEl.textContent = `接入配置 · ${ui.setupBundle?.name || ""}`;
      if (newBtn) newBtn.classList.add("hidden");
      if (footEl) footEl.classList.remove("hidden");
      if (saveBtn) saveBtn.classList.add("hidden");
      if (deleteBtn) deleteBtn.classList.add("hidden");
      if (footHintEl) footHintEl.textContent = "将配置写入新设备客户端后，设备上线会自动变绿";
      renderSetup();
    }
  }

  function renderList(nodes) {
    if (!nodes.length) {
      bodyEl.innerHTML = `<div class="dev-empty">暂无设备记录，点击右上角「＋ 接入新设备」添加第一台电脑。</div>`;
      return;
    }
    const localId = bridge()?.getLocalClientNodeId?.() || "";
    bodyEl.innerHTML = `
      <div class="dev-tip">给每台电脑起个顺口的名字或别称（如「主力 Mac」「家里台式机」「办公室测试机」），以后聊天直接叫名儿，不用再区分系统。</div>
      <div class="dev-list">
        ${nodes.map((n) => {
          const cloud = isCloudNode(n);
          const isLocal = Boolean(localId && localId === n.id);
          const aliases = Array.isArray(n.aliases) && n.aliases.length
            ? `<span class="dev-meta-tag">别称：${esc(n.aliases.join(" / "))}</span>`
            : "";
          const ports = !cloud
            ? `<span class="dev-meta-tag">${n.mcpPort ? `MCP:${n.mcpPort}` : "无MCP"}${n.rdpPort ? ` · RDP:${n.rdpPort}` : ""}</span>`
            : `<span class="dev-meta-tag">云端本机</span>`;
          const mcpTools = n.hasLocalMcp && n.mcpPrefix
            ? `<span class="dev-meta-tag">工具前缀：${esc(n.mcpPrefix)}_*</span>`
            : "";
          return `
            <div class="dev-card">
              <div class="dev-card-main">
                <div class="dev-card-head">
                  <span class="dot ${n.online ? "online" : "offline"}"></span>
                  <span class="dev-card-name">${esc(n.name || n.id)}</span>
                  ${isLocal ? `<span class="dev-badge local">本机</span>` : ""}
                  <span class="dev-badge os">${esc(osLabel(n.os))}</span>
                  <span class="dev-card-id">${esc(n.id)}</span>
                </div>
                <div class="dev-card-meta">
                  <span class="dev-status-text ${n.online ? "online" : "offline"}">${esc(n.statusText || (n.online ? "在线" : "离线"))}</span>
                  ${aliases}
                  ${ports}
                  ${mcpTools}
                </div>
                ${n.defaultDir ? `<div class="dev-card-dir" title="${esc(n.defaultDir)}">默认目录：${esc(n.defaultDir)}</div>` : ""}
                ${n.notes ? `<div class="dev-card-notes">${esc(n.notes)}</div>` : ""}
              </div>
              <div class="dev-card-ops">
                <button type="button" class="btn-ghost dev-op-btn" data-dev-edit="${esc(n.id)}">命名 / 编辑</button>
                ${!cloud ? `<button type="button" class="btn-ghost dev-op-btn" data-dev-setup="${esc(n.id)}">接入配置</button>` : ""}
              </div>
            </div>
          `;
        }).join("")}
      </div>
    `;
  }

  function renderForm() {
    const d = ui.draft || {};
    const isEdit = Boolean(ui.editingId);
    const cloud = Boolean(d.isCloud);
    bodyEl.innerHTML = `
      <div class="dev-form">
        <div class="dev-form-row two">
          <label class="dev-field">
            <span>设备名称 <em>*</em></span>
            <input id="dev-f-name" class="ast-input" type="text" maxlength="40" value="${esc(d.name || "")}" placeholder="如：家里台式机 / 办公室主力本 / 测试机" />
          </label>
          <label class="dev-field">
            <span>系统类型</span>
            <select id="dev-f-os" class="ast-input"${cloud ? " disabled" : ""}>
              <option value="windows"${d.os === "windows" ? " selected" : ""}>Windows</option>
              <option value="macos"${d.os === "macos" ? " selected" : ""}>macOS</option>
              <option value="linux"${d.os === "linux" ? " selected" : ""}>Linux</option>
            </select>
          </label>
        </div>
        <div class="dev-form-row">
          <label class="dev-field">
            <span>别称（选填，逗号分隔）</span>
            <input id="dev-f-aliases" class="ast-input" type="text" value="${esc(d.aliasesText || "")}" placeholder="如：台式机, 家里电脑（聊天里叫这些别称 AI 也能秒懂）" />
          </label>
        </div>
        <div class="dev-form-row">
          <label class="dev-field">
            <span>默认工作目录（选填）</span>
            <input id="dev-f-dir" class="ast-input" type="text" value="${esc(d.defaultDir || "")}" placeholder="${d.os === "windows" ? "如：C:\\workspace 或 C:\\Users\\你的用户名" : "如：/Users/你的用户名/project"}" />
          </label>
        </div>
        <div class="dev-form-row">
          <label class="dev-field">
            <span>设备备注（选填，AI 可见）</span>
            <input id="dev-f-notes" class="ast-input" type="text" maxlength="160" value="${esc(d.notes || "")}" placeholder="如：接了三星手机 ADB / 装了 GPU 跑本地模型 / 放家里书房" />
          </label>
        </div>
        ${!cloud ? `
          <div class="dev-caps">
            <label class="dev-check">
              <input id="dev-f-mcp" type="checkbox"${d.hasLocalMcp !== false ? " checked" : ""} />
              <span><b>AI 远控 (MCP)</b> · 自动向 AI 注册该设备的文件、命令行、GUI 与 Chrome 工具</span>
            </label>
            <label class="dev-check">
              <input id="dev-f-rdp" type="checkbox"${d.supportsRdp !== false ? " checked" : ""} />
              <span><b>远程桌面与文件 (RDP)</b> · 支持看屏操控、云端一键抓屏与跨机传文件</span>
            </label>
          </div>
          <details class="dev-advanced">
            <summary>高级设置（设备 ID、自定义隧道端口与令牌）</summary>
            <div class="dev-form-row three" style="margin-top:10px;">
              <label class="dev-field">
                <span>设备 ID${isEdit ? "（不可改）" : "（留空自动生成）"}</span>
                <input id="dev-f-id" class="ast-input" type="text" value="${esc(d.id || "")}" placeholder="如：win-home"${isEdit ? " disabled" : ""} />
              </label>
              <label class="dev-field">
                <span>MCP 端口（留空自动分配）</span>
                <input id="dev-f-mcp-port" class="ast-input" type="number" min="1025" max="65535" value="${d.mcpPort ? esc(d.mcpPort) : ""}" placeholder="自动如 18103" />
              </label>
              <label class="dev-field">
                <span>RDP 端口（留空自动分配）</span>
                <input id="dev-f-rdp-port" class="ast-input" type="number" min="1025" max="65535" value="${d.rdpPort ? esc(d.rdpPort) : ""}" placeholder="自动如 18203" />
              </label>
            </div>
            ${isEdit ? `
              <label class="dev-check" style="margin-top:8px;">
                <input id="dev-f-rotate" type="checkbox" />
                <span>保存时重新生成该设备的访问令牌（需同步更新该电脑上的配置）</span>
              </label>
            ` : ""}
          </details>
        ` : ""}
      </div>
    `;
  }

  function renderSetup() {
    const b = ui.setupBundle;
    if (!b) {
      bodyEl.innerHTML = `<div class="dev-empty">正在读取接入配置…</div>`;
      return;
    }
    const mcpServersText = (b.mcpServers || []).join(", ");
    bodyEl.innerHTML = `
      <div class="dev-setup">
        <div class="dev-setup-summary">
          <div><b>设备 ID：</b><code>${esc(b.id)}</code> &nbsp;·&nbsp; <b>系统：</b>${esc(osLabel(b.OS || b.os))}</div>
          <div><b>分配端口：</b>${b.mcpPort ? `MCP <code>127.0.0.1:${b.mcpPort}</code>` : "未启用 MCP"}${b.rdpPort ? ` &nbsp;·&nbsp; RDP <code>127.0.0.1:${b.rdpPort}</code>` : ""}</div>
          ${mcpServersText ? `<div><b>AI 工具名：</b><code>${esc(mcpServersText)}</code></div>` : ""}
          ${b.agyMcpNote ? `<div class="dev-setup-note">${esc(b.agyMcpNote)}</div>` : ""}
        </div>

        <div class="dev-code-block">
          <div class="dev-code-head">
            <span>1. 访问令牌 (Bearer Token)</span>
            <button type="button" class="btn-ghost dev-copy-btn" data-copy-field="token">复制令牌</button>
          </div>
          <pre class="dev-code-pre">${esc(b.token || "(未配置)")}</pre>
        </div>

        ${b.nodeJson ? `
          <div class="dev-code-block">
            <div class="dev-code-head">
              <span>2. 客户端 node.json（放入新电脑 MeshPilot 数据目录）</span>
              <button type="button" class="btn-ghost dev-copy-btn" data-copy-field="nodeJson">复制 JSON</button>
            </div>
            <pre class="dev-code-pre">${esc(b.nodeJson)}</pre>
          </div>
        ` : ""}

        ${b.mcpProxyJson ? `
          <div class="dev-code-block">
            <div class="dev-code-head">
              <span>3. 客户端 mcp-proxy.json（远程桌面也需要，保存到 node.json 的 mcpConfig 路径）</span>
              <button type="button" class="btn-ghost dev-copy-btn" data-copy-field="mcpProxyJson">复制 JSON</button>
            </div>
            <pre class="dev-code-pre">${esc(b.mcpProxyJson)}</pre>
          </div>
        ` : ""}

        ${b.sshCommand ? `
          <div class="dev-code-block">
            <div class="dev-code-head">
              <span>参考：SSH 反向隧道命令</span>
              <button type="button" class="btn-ghost dev-copy-btn" data-copy-field="sshCommand">复制命令</button>
            </div>
            <pre class="dev-code-pre">${esc(b.sshCommand)}</pre>
          </div>
        ` : ""}
      </div>
    `;
  }

  function openNewForm() {
    setError("");
    ui.editingId = "";
    ui.draft = {
      id: "",
      name: "",
      aliasesText: "",
      os: "windows",
      defaultDir: "",
      notes: "",
      hasLocalMcp: true,
      supportsRdp: true,
      mcpPort: "",
      rdpPort: "",
      isCloud: false,
    };
    ui.view = "form";
    render();
    setTimeout(() => $("dev-f-name")?.focus(), 20);
  }

  function openEditForm(nodeId) {
    setError("");
    const nodes = bridge()?.getNodes?.() || [];
    const n = nodes.find((x) => x.id === nodeId);
    if (!n) return;
    ui.editingId = n.id;
    ui.draft = {
      id: n.id,
      name: n.name || "",
      aliasesText: Array.isArray(n.aliases) ? n.aliases.join(", ") : "",
      os: n.os || "windows",
      defaultDir: n.defaultDir || "",
      notes: n.notes || "",
      hasLocalMcp: Boolean(n.hasLocalMcp),
      supportsRdp: Boolean(n.supportsRdp),
      mcpPort: n.mcpPort || "",
      rdpPort: n.rdpPort || "",
      isCloud: isCloudNode(n),
    };
    ui.view = "form";
    render();
    setTimeout(() => $("dev-f-name")?.focus(), 20);
  }

  async function openSetupView(nodeId) {
    setError("");
    ui.setupBundle = null;
    ui.view = "setup";
    render();
    try {
      const res = await apiJson(`/hub/api/nodes/${encodeURIComponent(nodeId)}/setup`);
      ui.setupBundle = res.setup || null;
      render();
    } catch (err) {
      setError(err.message || "读取接入配置失败");
      ui.view = "list";
      render();
    }
  }

  async function submitForm() {
    if (ui.saving) return;
    setError("");
    const name = ($("dev-f-name")?.value || "").trim();
    if (!name) {
      setError("请填写设备名称");
      $("dev-f-name")?.focus();
      return;
    }
    const aliasesRaw = ($("dev-f-aliases")?.value || "").trim();
    const aliases = aliasesRaw
      ? aliasesRaw.split(/[,，;；]+/).map((s) => s.trim()).filter(Boolean)
      : [];
    const defaultDir = ($("dev-f-dir")?.value || "").trim();
    const notes = ($("dev-f-notes")?.value || "").trim();
    const isCloud = Boolean(ui.draft?.isCloud);

    const payload = { name, aliases, defaultDir, notes };
    if (!isCloud) {
      payload.os = $("dev-f-os")?.value || "windows";
      payload.hasLocalMcp = Boolean($("dev-f-mcp")?.checked);
      payload.supportsRdp = Boolean($("dev-f-rdp")?.checked);
      const mcpPortVal = parseInt(($("dev-f-mcp-port")?.value || "").trim(), 10);
      const rdpPortVal = parseInt(($("dev-f-rdp-port")?.value || "").trim(), 10);
      if (mcpPortVal > 0) payload.mcpPort = mcpPortVal;
      if (rdpPortVal > 0) payload.rdpPort = rdpPortVal;
      if (!ui.editingId) {
        const customId = ($("dev-f-id")?.value || "").trim();
        if (customId) payload.id = customId;
      } else if ($("dev-f-rotate")?.checked) {
        payload.rotateToken = true;
      }
    }

    ui.saving = true;
    render();
    try {
      let res;
      if (ui.editingId) {
        res = await apiJson(`/hub/api/nodes/${encodeURIComponent(ui.editingId)}`, {
          method: "PATCH",
          body: JSON.stringify(payload),
        });
        if (Array.isArray(res.nodes)) bridge()?.setNodes?.(res.nodes);
        toast(`已更新设备「${res.node?.name || name}」`, "success");
        if (payload.rotateToken && res.setup) {
          ui.setupBundle = res.setup;
          ui.view = "setup";
        } else {
          ui.view = "list";
        }
      } else {
        res = await apiJson("/hub/api/nodes", {
          method: "POST",
          body: JSON.stringify(payload),
        });
        if (Array.isArray(res.nodes)) bridge()?.setNodes?.(res.nodes);
        toast(`已接入新设备「${res.node?.name || name}」`, "success");
        ui.setupBundle = res.setup || null;
        ui.view = ui.setupBundle ? "setup" : "list";
      }
    } catch (err) {
      setError(err.message || "保存失败");
    } finally {
      ui.saving = false;
      render();
    }
  }

  async function deleteCurrent() {
    const id = ui.editingId;
    if (!id) return;
    const nodes = bridge()?.getNodes?.() || [];
    const cur = nodes.find((n) => n.id === id);
    const label = cur?.name || id;
    const ok = bridge()?.confirmDialog
      ? await bridge().confirmDialog({
          title: `删除设备「${label}」`,
          message: "删除后将移除该设备的远程入口与云端 MCP 注册（不会删除已有历史对话归档）。确定继续吗？",
          confirmText: "删除",
          danger: true,
        })
      : window.confirm(`确定删除设备「${label}」？`);
    if (!ok) return;

    setError("");
    try {
      const res = await apiJson(`/hub/api/nodes/${encodeURIComponent(id)}`, { method: "DELETE" });
      if (Array.isArray(res.nodes)) bridge()?.setNodes?.(res.nodes);
      toast(`已删除设备「${label}」`, "success");
      ui.editingId = "";
      ui.view = "list";
      render();
    } catch (err) {
      setError(err.message || "删除失败");
    }
  }

  async function openModal() {
    setError("");
    ui.view = "list";
    ui.editingId = "";
    ui.setupBundle = null;
    modal.classList.remove("hidden");
    render();
    await bridge()?.refreshNodes?.();
    if (!modal.classList.contains("hidden") && ui.view === "list") render();
  }

  function closeModal() {
    modal.classList.add("hidden");
  }

  if (sidebarEntryBtn) sidebarEntryBtn.addEventListener("click", openModal);
  if (newBtn) newBtn.addEventListener("click", openNewForm);
  if (closeBtn) closeBtn.addEventListener("click", closeModal);
  if (cancelBtn) {
    cancelBtn.addEventListener("click", () => {
      setError("");
      ui.view = "list";
      ui.editingId = "";
      render();
    });
  }
  if (saveBtn) saveBtn.addEventListener("click", submitForm);
  if (deleteBtn) deleteBtn.addEventListener("click", deleteCurrent);

  modal.addEventListener("click", (e) => {
    if (e.target === modal) closeModal();
  });

  bodyEl.addEventListener("click", (e) => {
    const editBtn = e.target.closest("[data-dev-edit]");
    if (editBtn) {
      openEditForm(editBtn.dataset.devEdit);
      return;
    }
    const setupBtn = e.target.closest("[data-dev-setup]");
    if (setupBtn) {
      openSetupView(setupBtn.dataset.devSetup);
      return;
    }
    const copyBtn = e.target.closest("[data-copy-field]");
    if (copyBtn && ui.setupBundle) {
      const f = copyBtn.dataset.copyField;
      copyText(ui.setupBundle[f] || "", f === "token" ? "令牌" : f === "sshCommand" ? " SSH 命令" : "配置 JSON");
    }
  });

  window.addEventListener("meshpilot:nodes-updated", () => {
    if (!modal.classList.contains("hidden") && ui.view === "list") render();
  });

  window.MeshPilotDevices = {
    open: openModal,
    close: closeModal,
  };
})();
