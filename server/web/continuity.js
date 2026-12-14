// 最近打开和阅读进度随账号同步；草稿、未发送的附件只在当前设备列出。
window.createLinkContinuity = ({
  state,
  api,
  esc,
  formatTime,
  nodeDisplayName,
  startNewChat,
  loadSessions,
  showToast,
  closeMobileDrawer,
}) => {
  const $ = (id) => document.getElementById(id);
  const modal = $("continue-modal"),
    body = $("continue-body"),
    badge = $("continue-badge");
  const isOpen = () => !modal.classList.contains("hidden");
  const close = () => modal.classList.add("hidden");
  let lastVisit = "";
  const visible = () =>
    !document.hidden &&
    document.hasFocus() &&
    !LinkFocus.blocked() &&
    !window.MeshPilotRDP?.handlesKeyboard();

  async function visit(opened = false) {
    const s = state.sessions.find((s) => s.id === state.currentSessionId);
    if (!s || !visible()) return;
    const last = state.messages.at(-1);
    const scroller = $("chat-scroll");
    const atEnd =
      scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 100;
    const resultId =
      atEnd && !state.streaming && s.resultId && s.resultId === last?.id
        ? last.id
        : "";
    if (!opened && (!resultId || !s.unreadResult)) return;
    const signature = JSON.stringify([s.id, resultId]);
    if (signature === lastVisit) return;
    lastVisit = signature;
    const device =
      window.__LINK_NATIVE_APP__?.platform ||
      (window.AgentHubAndroid ? "android" : "web");
    try {
      await api("/hub/api/continuity/" + encodeURIComponent(s.id), {
        method: "PUT",
        body: JSON.stringify({ device, resultId }),
      });
      if (resultId && s.resultId === resultId) {
        s.unreadResult = false;
        state.unreadDoneSessions.delete(s.id);
        refresh();
      }
    } catch (err) {
      if (lastVisit === signature) lastVisit = "";
      showToast("工作进度未同步：" + err.message, "error");
    }
  }

  function refresh() {
    const all = state.sessions.filter((s) => !s.archived && !s.hidden);
    const unread = all.filter((s) => s.unreadResult && !s.busy);
    badge.classList.toggle("hidden", !unread.length);
    badge.textContent = String(unread.length);
    if (!isOpen()) return;
    const project = (s) =>
      [nodeDisplayName(s.nodeId), s.projectDir].filter(Boolean).join(" · ");
    const origin = {
      macos: "Mac",
      windows: "Windows",
      android: "手机",
      web: "网页",
    };
    const row = (
      action,
      id,
      title,
      sub,
      tag,
    ) => `<button type="button" data-work="${action}" data-key="${esc(id)}">
       <span><strong>${esc(title)}</strong><small>${esc(sub)}</small></span><em>${esc(tag)}</em></button>`;
    const session = (s, tag) =>
      row("session", s.id, s.title || "未命名对话", project(s), tag);
    const group = (title, rows) =>
      rows.length ? `<section><h3>${title}</h3>${rows.join("")}</section>` : "";
    const failure = (s) =>
      s.outcome === "failed" || s.outcome === "interrupted";
    const latest = all
      .filter((s) => !s.busy && !s.unreadResult)
      .sort((a, b) => (b.openedAt || b.updatedAt) - (a.openedAt || a.updatedAt))
      .slice(0, 6);
    const tasks = window.MeshPilotTodos?.activeItems() || [];
    const drafts = [...state.drafts].sort(
      (a, b) => b[1].updatedAt - a[1].updatedAt,
    );
    const html =
      group(
        "需要关注",
        unread
          .filter(failure)
          .map((s) =>
            session(s, s.outcome === "failed" ? "执行失败" : "已中止"),
          ),
      ) +
      group(
        "新回复",
        unread.filter((s) => !failure(s)).map((s) => session(s, "查看结果")),
      ) +
      group(
        "进行中",
        all.filter((s) => s.busy).map((s) => session(s, "查看进度")),
      ) +
      group(
        "最近工作",
        latest.map((s) =>
          session(
            s,
            [origin[s.openedFrom], formatTime(s.openedAt || s.updatedAt)]
              .filter(Boolean)
              .join(" · "),
          ),
        ),
      ) +
      group(
        "待处理",
        tasks
          .slice(0, 5)
          .map((it) => {
            const detail = row(
              it.kind,
              it.id,
              it.title,
              it.source || "",
              it.kind === "notice" ? "通知" : "待办",
            );
            return `<div class="work-task">${detail}
              <button type="button" data-work="ask-ai" data-kind="${esc(it.kind)}" data-key="${esc(it.id)}">交给 AI</button></div>`;
          }),
      ) +
      group(
        "本机草稿",
        drafts.map(([key, d]) =>
          row(
            "draft",
            key,
            d.text.trim().slice(0, 55) || d.attachments[0]?.name || "草稿",
            project(d),
            d.attachments.length ? d.attachments.length + " 个附件" : "接着写",
          ),
        ),
      );
    const focus = body.contains(document.activeElement)
      ? document.activeElement.dataset
      : null;
    body.innerHTML = html || "<p>暂无进行中的工作</p>";
    if (focus)
      [...body.querySelectorAll("button")]
        .find(
          (b) => b.dataset.key === focus.key && b.dataset.work === focus.work,
        )
        ?.focus({ preventScroll: true });
  }

  $("continue-btn").onclick = () => {
    closeMobileDrawer();
    modal.classList.remove("hidden");
    refresh();
    loadSessions();
  };
  $("continue-close").onclick = close;
  modal.addEventListener("click", (e) => {
    if (e.target === modal) close();
  });
  body.addEventListener("click", async (e) => {
    const btn = e.target.closest("[data-work]");
    if (!btn) return;
    const { work, key } = btn.dataset;
    close();
    if (work === "ask-ai")
      return window.MeshPilotTodos.open(btn.dataset.kind, key, work);
    if (work === "notice" || work === "todo")
      return window.MeshPilotTodos.open(work, key);
    const draft = work === "draft" && state.drafts.get(key);
    if (work === "draft" && !draft) return refresh();
    window.MeshPilotRDP?.showChat();
    if (draft && !draft.sessionId)
      return startNewChat(draft.nodeId, draft.projectDir);
    const id = draft ? draft.sessionId : key;
    if (!(await window.MeshPilotBridge.openSessionById(id)))
      return showToast("未能打开原会话", "error");
    if (draft) $("composer-input").focus();
    else {
      $("chat-scroll").scrollTop = $("chat-scroll").scrollHeight;
      visit(true);
    }
  });
  window.addEventListener("link:tasks", refresh);
  window.addEventListener("link:chat-visible", () => visit(true));
  window.addEventListener("focus", () => visit());
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) visit();
  });
  return { refresh, visit };
};
