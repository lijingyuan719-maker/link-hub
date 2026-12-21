// 统一处理网页弹层和原生返回键。远控连接不断流，只有顶层能接收操作。
window.LinkFocus = (() => {
  const byId = (id) => document.getElementById(id);
  const layers = [
    ...document.querySelectorAll(".modal-backdrop, #img-lightbox, #table-lightbox, #doc-lightbox, #chat-index"),
  ];
  const visible = (el) =>
    el.id === "chat-index" ? el.open : !el.classList.contains("hidden");
  const stack = [];
  const suspended = new Set();
  let previous = null;
  const top = () => stack.at(-1);
  const blocked = () => layers.some(visible);
  const targets = (el) =>
    [
      ...el.querySelectorAll(
        'input:not([disabled]),textarea,button:not([disabled]),select,a[href],[tabindex="0"]',
      ),
    ].filter((x) => x.getClientRects().length);
  function sync() {
    const last = top();
    for (let i = stack.length - 1; i >= 0; i--) {
      if (!visible(stack[i])) {
        stack[i].inert = false;
        stack[i].style.removeProperty("z-index");
        stack.splice(i, 1);
      }
    }
    for (const el of layers) {
      if (visible(el) && !stack.includes(el)) stack.push(el);
    }
    const current = top();
    if (current === last) return;
    if (current && !last) {
      previous = document.activeElement;
      if (document.fullscreenElement?.id === "rdp-overlay")
        document.exitFullscreen()?.catch(() => {});
      window.MeshPilotRDP?.suspendInput();
    }
    for (const el of suspended) el.inert = false;
    suspended.clear();
    if (current) {
      for (const el of document.body.children) {
        if (
          el.contains(current) ||
          el.inert ||
          layers.includes(el) ||
          el.tagName === "SCRIPT"
        )
          continue;
        el.inert = true;
        suspended.add(el);
      }
    }
    stack.forEach((el, i) => {
      el.inert = el !== current;
      el.style.zIndex = String(12500 + i);
      el.setAttribute("role", "dialog");
      el.setAttribute("aria-modal", "true");
    });
    if (current) {
      if (!current.contains(document.activeElement)) {
        current.tabIndex = -1;
        current.focus({ preventScroll: true });
      }
    } else {
      if (window.MeshPilotRDP?.handlesKeyboard())
        window.MeshPilotRDP.restoreInput();
      else if (
        previous?.isConnected &&
        previous.getClientRects().length &&
        document.activeElement === document.body
      )
        previous.focus({ preventScroll: true });
      previous = null;
    }
  }
  const observer = new MutationObserver(sync);
  for (const el of layers)
    observer.observe(el, {
      attributes: true,
      attributeFilter: ["class", "open"],
    });
  const closeIds = {
    "dir-modal": "dir-modal-close",
    "quota-modal": "quota-modal-close",
    "organize-modal": "organize-close-btn",
    "img-lightbox": "lightbox-close",
    "table-lightbox": "table-lb-close",
    "doc-lightbox": "doc-lb-close",
    "dialog-modal": "dialog-cancel-btn",
    "client-update-modal": "client-update-close-btn",
    "continue-modal": "continue-close",
    "bg-task-drawer": "bg-task-close",
  };
  function back() {
    sync();
    const layer = top();
    if (!layer) return false;
    if (layer.id === "chat-index") layer.close();
    else if (layer.id === "auto-modal" || layer.id === "todo-modal") {
      const key = layer.id.split("-")[0];
      byId(
        key +
          (byId(key + "-foot").classList.contains("hidden")
            ? "-close-btn"
            : "-form-cancel"),
      ).click();
    } else byId(closeIds[layer.id])?.click();
    return true;
  }
  document.addEventListener(
    "keydown",
    (e) => {
      if (e.key !== "Tab" || !top()) return;
      const list = targets(top());
      const idx = list.indexOf(document.activeElement);
      if (idx < 0 || (e.shiftKey ? idx === 0 : idx === list.length - 1)) {
        e.preventDefault();
        (e.shiftKey ? list.at(-1) : list[0])?.focus();
      }
    },
    true,
  );
  return { back, blocked };
})();
