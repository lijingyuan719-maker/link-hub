// 草稿只保存在本设备。文字、文件分表，同一次修改原子提交，打字不重复复制文件。
window.LinkDrafts = (() => {
  let db;
  const pending = new Set(),
    failures = new Set();
  function done(tx) {
    return new Promise((resolve, reject) => {
      tx.oncomplete = resolve;
      tx.onabort = () => reject(tx.error || new Error("草稿写入中断"));
    });
  }
  async function load(drafts) {
    db = await new Promise((resolve, reject) => {
      const req = indexedDB.open("link-composer", 1);
      req.onupgradeneeded = () => {
        req.result.createObjectStore("drafts", { keyPath: "key" });
        req.result.createObjectStore("files", { keyPath: "key" });
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
    const tx = db.transaction(["drafts", "files"]);
    const rows = tx.objectStore("drafts").getAll();
    const files = tx.objectStore("files").getAll();
    await done(tx);
    const all = new Map(files.result.map((row) => [row.key, row.attachments]));
    for (const row of rows.result) {
      const attachments = all.get(row.key) || [];
      for (const item of attachments)
        if (item.kind === "image")
          item.previewUrl = URL.createObjectURL(item.file);
      drafts.set(row.key, { ...row, attachments });
    }
  }
  function save(key, draft, prev) {
    const run = async () => {
      const tx = db.transaction(["drafts", "files"], "readwrite");
      const rows = tx.objectStore("drafts"),
        files = tx.objectStore("files");
      if (!draft) {
        rows.delete(key);
        files.delete(key);
      } else {
        const { attachments, ...data } = draft;
        rows.put({ ...data, key });
        if (!attachments.length) files.delete(key);
        else if (
          failures.has(key) ||
          attachments.length !== prev?.attachments.length ||
          attachments.some((a, i) => a.file !== prev.attachments[i].file)
        ) {
          files.put({
            key,
            attachments: attachments.map(({ previewUrl, ...item }) => item),
          });
        }
      }
      await done(tx);
    };
    const task = run()
      .then(
        () => failures.delete(key),
        () => {
          if (!failures.has(key))
            window.MeshPilotBridge.showToast(
              "本机草稿保存失败，请勿关闭页面，检查存储空间",
              "error",
            );
          failures.add(key);
        },
      )
      .finally(() => pending.delete(task));
    pending.add(task);
  }
  async function flush() {
    while (pending.size) await Promise.all([...pending]);
    if (!failures.size) return true;
    window.MeshPilotBridge.showToast("草稿未能写入本机，已停止刷新", "error");
    return false;
  }
  return { load, save, flush };
})();
