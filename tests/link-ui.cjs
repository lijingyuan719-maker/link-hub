const { chromium } = require("playwright");
const fs = require("node:fs"),
  path = require("node:path");
const nodes = [
  { id: "mac", name: "Mac", os: "macos" },
  { id: "win", name: "Windows", os: "windows" },
].map((x) => ({
  ...x,
  online: true,
  rdpOnline: true,
  supportsRdp: true,
  hasLocalMcp: true,
}));
const sessions = nodes.map((n, i) => ({
  id: "s" + i,
  nodeId: n.id,
  title: ["前端开发", "云端联调"][i],
  projectDir: "/test",
  updatedAt: Date.now(),
  model: { providerID: "agy", id: "test" },
}));
async function launch() {
  return chromium.launch({ channel: "chrome", headless: true });
}
async function start(browser, width = 1440, height = 900, handler) {
  const p = await browser.newPage({
    viewport: { width, height },
    hasTouch: width < 770,
    isMobile: width < 770,
  });
  p.setDefaultTimeout(3500);
  const posts = [];
  p.posts = posts;
  p.on("pageerror", (e) => errors.push(e.message));
  await p.route("**/*", async (r) => {
    const req = r.request(),
      url = new URL(req.url()),
      key = url.pathname;
    if (url.hostname !== "link.test") return r.abort();
    if (req.method() === "POST")
      posts.push([
        key,
        req.headers()["content-type"]?.includes("application/json")
          ? req.postDataJSON()
          : null,
      ]);
    if (handler && (await handler(r, key, req))) return;
    if (key.startsWith("/hub/")) {
      let res =
        {
          "/hub/api/auth/me": { authenticated: true },
          "/hub/api/nodes": { nodes },
          "/hub/api/sessions": { sessions },
          "/hub/api/models": {
            models: [{ id: "test", providerID: "agy", name: "Link" }],
          },
          "/hub/api/uploads": {
            name: "demo.txt",
            kind: "file",
            path: "/test/demo.txt",
          },
        }[key] || {};
      if (key.endsWith("/messages")) {
        let s = sessions.find((x) => key.includes("/" + x.id + "/"));
        res = {
          session: s,
          messages: [
            {
              role: "user",
              id: "q",
              text: "帮我看一下这个项目",
              createdAt: Date.now(),
            },
          ],
          total: 1,
        };
      }
      return r.fulfill({ json: res });
    }
    const f = path.join(
      process.cwd(),
      "server/web/",
      path.basename(key) || "index.html",
    );
    return fs.existsSync(f) ? r.fulfill({ path: f }) : r.abort();
  });
  await p.addInitScript(() => {
    window.RTCPeerConnection = undefined;
    window.sockets = [];
    window.WebSocket = class {
      static OPEN = 1;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.sent = [];
        this.readyState = 0;
        if (url.includes("/rdp/")) sockets.push(this);
        setTimeout(() => {
          if (this.readyState === 0) {
            this.readyState = 1;
            this.onopen?.({});
          }
        }, 0);
      }
      close() {
        this.readyState = 3;
        this.onclose?.({ code: 1006 });
      }
      send(d) {
        if (this.readyState !== 1) throw Error("closed");
        this.sent.push(JSON.parse(d));
      }
      recv(d) {
        this.onmessage?.({
          data: d instanceof ArrayBuffer ? d : JSON.stringify(d),
        });
      }
    };
    window.showFrame = (
      index = sockets.length - 1,
      color = "#267657",
      info = true,
      accessibility = true,
    ) => {
      const ws = sockets[index],
        node = new URL(ws.url).searchParams.get("node");
      if (info)
        ws.recv({
          type: "rdp.info",
          nodeId: node,
          os: node === "mac" ? "macos" : "windows",
          display: 0,
          activeCodec: "jpeg",
          permissions: { screenRecording: true, accessibility },
          displays: [
            { id: 0, width: 1366, height: 768, primary: true },
            { id: 1, width: 1920, height: 1080 },
          ],
        });
      const c = document.createElement("canvas");
      c.width = 640;
      c.height = 360;
      const ctx = c.getContext("2d");
      ctx.fillStyle = color;
      ctx.fillRect(0, 0, c.width, c.height);
      let raw = atob(c.toDataURL("image/jpeg").split(",")[1]);
      const a = new Uint8Array(28 + raw.length),
        v = new DataView(a.buffer);
      v.setUint16(0, 0x4d50);
      v.setUint16(8, 640);
      v.setUint16(10, 360);
      v.setUint16(12, 1);
      v.setUint16(20, 640);
      v.setUint16(22, 360);
      v.setUint32(24, raw.length);
      for (let i = 0; i < raw.length; i++) a[i + 28] = raw.charCodeAt(i);
      ws.recv(a.buffer);
    };
  });
  await p.goto("https://link.test/");
  await p.waitForFunction(
    () => window.MeshPilotBridge?.getNodes().length === 2,
  );
  return p;
}
async function open(p, node = "mac", access = true) {
  await p.evaluate((n) => MeshPilotRDP.open(n), node);
  await p.waitForFunction(() => sockets.at(-1)?.readyState === 1);
  await p.evaluate((x) => showFrame(undefined, undefined, true, x), access);
  await p.waitForSelector("#rdp-status-card.hidden", { state: "attached" });
  await p.waitForTimeout(80);
}

// 从仓库根目录执行 node --test tests/link-ui.cjs，需要 Playwright 和 Chrome。所有网络均在浏览器上下文内模拟。
const { test, before, after } = require("node:test");
const assert = require("node:assert/strict");
let browser;
const errors = [];
before(async () => {
  browser = await launch();
});
after(async () => {
  await browser?.close();
  assert.deepEqual(errors, []);
});
function deferred() {
  let resolve;
  const ready = new Promise((r) => {
    resolve = r;
  });
  return { ready, resolve };
}
const click = (p, id) =>
  p.evaluate((id) => document.getElementById(id).click(), id);
const select = (p, id) =>
  p.evaluate((id) => MeshPilotBridge.selectSession(id), id);
const demo = (name = "demo.txt") => ({
  name,
  mimeType: "text/plain",
  buffer: Buffer.from("abc"),
});

test("切回聊天、暂停、切换显示器均不会把按键发往旧桌面", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await open(p);
  await p.keyboard.down("Shift");
  await p.click('[data-wtab-id="chat"]');
  await p.keyboard.up("Shift");
  await p.keyboard.press("k");
  assert.deepEqual(
    await p.evaluate(() =>
      sockets[0].sent
        .filter((x) => x.type === "key")
        .map((x) => [x.key, x.action]),
    ),
    [
      ["Shift", "down"],
      ["Shift", "up"],
    ],
  );
  await p.click('[data-wtab-id="rdp:mac:0"]');
  await click(p, "rdp-pause-btn");
  await p.keyboard.press("x");
  await p.click("#rdp-resume");
  await p.click('[data-wtab-id="rdp:mac:1"]');
  await p.keyboard.press("y");
  assert.equal(
    await p.evaluate(
      () => sockets[0].sent.filter((x) => x.type === "key").length,
    ),
    2,
  );
  await p.evaluate(() => showFrame(0, undefined, false));
  await p.waitForSelector("#rdp-status-card", { state: "hidden" });
  await p.keyboard.press("Control+k");
  assert.deepEqual(
    await p.evaluate(() =>
      sockets[0].sent.filter((x) => x.key === "k").map((x) => x.action),
    ),
    ["down", "up"],
  );
  assert.equal(
    await p.evaluate(() => document.activeElement.id === "session-search"),
    false,
  );
});
test("受限只读、手机顶栏、系统返回和断线输入", async (t) => {
  for (const w of [320, 390, 430]) {
    const p = await start(browser, w, 844);
    t.after(() => p.close());
    await open(p, "mac", false);
    await p.touchscreen.tap(w / 2, 410);
    assert.equal(
      await p.evaluate(() => sockets[0].sent.some((x) => x.type === "mouse")),
      false,
    );
    assert(await p.isVisible("#rdp-view-only"));
    for (const id of [
      "#rdp-close-btn",
      "#rdp-annotate-btn",
      "#rdp-more-mobile",
    ]) {
      let rect = await p.locator(id).boundingBox();
      assert(rect && rect.x >= 0 && rect.x + rect.width <= w);
    }
    await p.click("#rdp-more-mobile");
    assert(await p.isVisible("#rdp-files-btn"));
    assert(await p.evaluate(() => __agentHubHandleBack()));
    assert(!(await p.isVisible("#rdp-files-btn")));
    assert(await p.isVisible("#rdp-overlay"));
    await p.click("#rdp-kbd-toggle-btn");
    await p.fill("#rdp-text-input", "待发送");
    await p.evaluate(() => sockets[0].close());
    await click(p, "rdp-text-send-btn");
    assert.equal(await p.inputValue("#rdp-text-input"), "待发送");
    await p.evaluate(() => {
      __agentHubHandleBack();
      __agentHubHandleBack();
    });
    assert(!(await p.isVisible("#rdp-overlay")));
  }
});
test("首次连接后断线重连，明确权限错误不循环重试", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await open(p);
  await p.evaluate(() => sockets[0].close());
  assert.equal(await p.textContent("#rdp-bar-stats"), "重连中");
  await p.waitForFunction(() => sockets.length === 2);
  await p.evaluate(() => {
    sockets[1].recv({
      type: "rdp.error",
      code: "permission_denied",
      message: "授权失败",
    });
    sockets[1].close();
  });
  await p.waitForTimeout(1350);
  assert.equal(await p.textContent("#rdp-status-title"), "需要系统授权");
  assert.equal(await p.evaluate(() => sockets.length), 2);
});
test("慢上传绑定原会话且隔离草稿", async (t) => {
  const gate = deferred();
  const p = await start(browser, 1280, 760, async (r, k) => {
    if (k.endsWith("/uploads")) await gate.ready;
    return false;
  });
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "草稿 A");
  await p.setInputFiles("#file-input", demo());
  await p.waitForSelector(".attach-chip");
  await select(p, "s1");
  assert.equal(await p.locator(".attach-chip").count(), 0);
  await p.fill("#composer-input", "草稿 B");
  await select(p, "s0");
  await p.click("#send-btn");
  await select(p, "s1");
  const posted = p.waitForRequest("**/prompt");
  gate.resolve();
  const req = await posted;
  assert(req.url().endsWith("/s0/prompt"));
  assert.equal(req.postDataJSON().text, "草稿 A");
  assert.equal(await p.inputValue("#composer-input"), "草稿 B");
});

test("旧剪贴板写入完成时不能把粘贴键发给另一台电脑", async (t) => {
  const gate = deferred(),
    startWrite = deferred();
  const p = await start(browser, 1280, 800, async (r, k) => {
    if (k.endsWith("/clipboard")) {
      startWrite.resolve();
      await gate.ready;
    }
    return false;
  });
  t.after(() => p.close());
  await open(p);
  await p.click("#rdp-bar-clip");
  await p.fill("#rdp-clip-textarea", "Mac 文本");
  await p.click("#rdp-clip-paste");
  await startWrite.ready;
  await open(p, "win");
  gate.resolve();
  await p.waitForFunction(
    () => !document.querySelector("#rdp-clip-paste").disabled,
  );
  assert(
    !(await p.evaluate(() => sockets[1].sent.some((x) => x.type === "combo"))),
  );
  assert.equal(await p.inputValue("#rdp-clip-textarea"), "");
});
test("连续翻页定位和组合查找，切回会话保留阅读位置", async (t) => {
  const all = Array.from({ length: 70 }, (_, i) => ({
    role: "user",
    text: "第 " + i + " 条测试消息",
    id: "q" + i,
    createdAt: Date.now(),
  }));
  const p = await start(browser, 1150, 690, async (r, k, req) => {
    if (!k.endsWith("/s0/messages")) return false;
    const args = new URL(req.url()).searchParams;
    const end = args.get("before")
      ? all.findIndex((m) => m.id === args.get("before"))
      : all.length;
    const limit = Number(args.get("limit"));
    const startAt = Math.max(0, end - limit);
    await r.fulfill({
      json: {
        session: sessions[0],
        messages: all.slice(startAt, end),
        total: all.length,
        hasMore: startAt > 0,
      },
    });
    return true;
  });
  t.after(() => p.close());
  await p.fill("#session-search", "mac 前端");
  await p.press("#session-search", "Enter");
  await p.waitForSelector('[data-msg-id="q46"]');
  await p.evaluate(
    () => (document.querySelector("#chat-scroll").scrollTop = 0),
  );
  await p.waitForTimeout(80);
  const anchor = () =>
    p
      .locator('[data-msg-id="q46"]')
      .evaluate((e) => e.getBoundingClientRect().top);
  const y = await anchor();
  await p.click("#load-more-history-btn");
  await p.waitForSelector('[data-msg-id="q22"]', { state: "attached" });
  await p.waitForTimeout(60);
  assert(Math.abs(y - (await anchor())) < 3, "上一页插入后锚点移动");
  assert.equal(await p.locator("[data-msg-id]").count(), 48);
  await select(p, "s1");
  await select(p, "s0");
  assert(Math.abs(y - (await anchor())) < 3, "切回会话丢失阅读位置");
});
test("自动化、待办的搜索、失败重试与编辑保护", async (t) => {
  let fail = false;
  const p = await start(browser, 1200, 740, async (r, k) => {
    if (!["/hub/api/automations", "/hub/api/todos"].includes(k)) return false;
    if (fail) await r.fulfill({ status: 503, json: { error: "临时不可用" } });
    else
      await r.fulfill({
        json: {
          items: [
            { id: "t1", title: "检查屏幕", status: "open", kind: "todo" },
          ],
          automations: [
            {
              id: "a1",
              name: "主机巡检",
              enabled: true,
              nodeId: "mac",
              prompt: "检查运行状态",
              recentRuns: [
                {
                  startedAt: 100000,
                  finishedAt: 153500,
                  status: "ok",
                  sessionId: "s0",
                },
              ],
            },
          ],
        },
      });
    return true;
  });
  t.after(() => p.close());
  for (const [id, button, query] of [
    ["auto", "automations", "Mac 巡检"],
    ["todo", "todos", "屏幕"],
  ]) {
    await p.click("#" + button + "-btn");
    await p.waitForSelector("." + id + "-row");
    await p.fill("#" + id + "-search", "zzzz");
    assert.equal(await p.locator("." + id + "-row").count(), 0);
    await p.fill("#" + id + "-search", query);
    assert.equal(await p.locator("." + id + "-row").count(), 1);
    if (id === "auto")
      assert.match(await p.textContent(".auto-last-run"), /53.5 秒/);
    fail = true;
    await p.click("#" + id + "-refresh");
    await p.waitForSelector("#" + id + "-error");
    assert.equal(await p.locator("." + id + "-row").count(), 1);
    fail = false;
    await p.click("#" + id + "-refresh");
    await p.waitForSelector("#" + id + "-error", { state: "hidden" });
    await p.click("#" + id + "-new-btn");
    await p.evaluate(() => __agentHubHandleBack());
    assert(await p.isVisible("#" + id + "-search"));
    await p.evaluate(() => __agentHubHandleBack());
    assert(!(await p.isVisible("#" + id + "-modal")));
  }
});

test("P2P 连接后收到半个分片不代表画面可用，双通道中断要重连", async (t) => {
  const p = await start(browser, 1200, 720, async (r, k) => {
    if (!k.endsWith("/offer")) return false;
    await r.fulfill({ json: { type: "answer", sdp: "fake" } });
    return true;
  });
  t.after(() => p.close());
  await p.evaluate(() => {
    window.RTCPeerConnection = class {
      iceGatheringState = "complete";
      createDataChannel() {
        return (window.channel = { readyState: "open", send() {}, close() {} });
      }
      createOffer() {
        return { sdp: "test", type: "offer" };
      }
      setLocalDescription(x) {
        this.localDescription = x;
      }
      setRemoteDescription() {
        window.channel.onopen();
      }
      close() {}
    };
  });
  await open(p);
  await click(p, "rdp-p2p-retry");
  await p.waitForFunction(
    () => !!window.channel && sockets[0].sent.some((x) => x.paused),
  );
  await p.evaluate(() =>
    channel.onmessage({ data: new Uint8Array([77, 67, 0, 1, 0, 2, 4]).buffer }),
  );
  assert(
    !(await p
      .locator("#rdp-transport-badge")
      .evaluate((el) => el.classList.contains("p2p"))),
  );
  await p.evaluate(() => {
    const fake = {
      url: sockets[0].url,
      recv(data) {
        channel.onmessage({ data });
      },
    };
    sockets.push(fake);
    showFrame(1, undefined, false);
    sockets.pop();
  });
  await p.waitForSelector("#rdp-transport-badge.p2p", { state: "attached" });
  await p.evaluate(() => {
    sockets[0].close();
    channel.onclose();
  });
  assert.equal(await p.textContent("#rdp-bar-stats"), "重连中");
});
test("远程浏览器慢截图不会覆盖切换后的标签页", async (t) => {
  const gate = deferred(),
    seen = deferred();
  const p = await start(browser, 1340, 768, async (r, k, req) => {
    if (k.endsWith("/pages")) {
      await r.fulfill({
        json: {
          pages: [
            { id: 1, title: "A" },
            { id: 2, title: "B" },
          ],
        },
      });
      return true;
    }
    if (k.endsWith("/screenshot")) {
      const pid = new URL(req.url()).searchParams.get("pageId");
      if (pid === "1") {
        seen.resolve();
        await gate.ready;
      }
      await r.fulfill({
        path: path.resolve(
          "server/web/icon-" + (pid === "1" ? 192 : 512) + ".png",
        ),
      });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await p.click("#browser-dock-btn");
  await seen.ready;
  await p.selectOption("[data-bd-tab]", "2");
  await p.waitForFunction(
    () => document.querySelector(".bdock-viewport-img")?.naturalWidth === 512,
  );
  gate.resolve();
  await p.waitForTimeout(140);
  assert.equal(
    await p.locator(".bdock-viewport-img").evaluate((e) => e.naturalWidth),
    512,
  );
});

test("手机横屏不丢触控入口，标注发给 AI 不覆盖草稿", async (t) => {
  const p = await start(browser, 390, 844);
  t.after(() => p.close());
  await p.setViewportSize({ width: 844, height: 390 });
  await select(p, "s0");
  await p.fill("#composer-input", "不要自动发送");
  await open(p);
  assert(await p.isVisible("#rdp-more-mobile"));
  assert(await p.isVisible("#rdp-close-btn"));
  await p.click("#rdp-annotate-btn");
  await p.fill("#rdp-annotate-input", "看这张图");
  await p.click("#rdp-annotate-send");
  await p.waitForSelector(".attach-img-chip");
  assert.match(
    await p.inputValue("#composer-input"),
    /不要自动发送[\s\S]*看这张图/,
  );
  assert(!p.posts.some(([url]) => url.endsWith("/prompt")));
});
test("批量上传中切到另一台电脑，后续文件仍在原目录", async (t) => {
  const gate = deferred(),
    started = deferred(),
    urls = [];
  const p = await start(browser, 1280, 820, async (r, k, req) => {
    const u = new URL(req.url());
    if (k.endsWith("/files/list")) {
      await r.fulfill({
        json: {
          path: u.searchParams.get("node") === "mac" ? "/mac/home" : "/win/dir",
          entries: [],
        },
      });
      return true;
    }
    if (k.endsWith("/files/upload")) {
      urls.push([u.searchParams.get("node"), u.searchParams.get("dir")]);
      started.resolve();
      await gate.ready;
      await r.fulfill({ json: { ok: true } });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await open(p);
  await p.click("#rdp-bar-files");
  await p.waitForFunction(
    () => !document.getElementById("rdp-files-upload-input").disabled,
  );
  await p.setInputFiles("#rdp-files-upload-input", [demo(), demo("b.txt")]);
  await started.ready;
  await p.click('[data-fnode="win"]');
  await p.waitForFunction(
    () => document.getElementById("rdp-files-path").textContent === "/win/dir",
  );
  const second = p.waitForResponse(
    (r) => r.url().includes("/files/upload?") && r.url().includes("name=b.txt"),
  );
  gate.resolve();
  await second;
  assert.deepEqual(urls, [
    ["mac", "/mac/home"],
    ["mac", "/mac/home"],
  ]);
});
test("发送出错时恢复文字和附件，新输入也保留", async (t) => {
  const gate = deferred();
  const p = await start(browser, 1000, 740, async (r, k) => {
    if (!k.endsWith("/prompt")) return false;
    await gate.ready;
    await r.fulfill({ status: 503, json: { error: "模拟服务不可用" } });
    return true;
  });
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "原消息");
  await p.setInputFiles("#file-input", demo());
  const sent = p.waitForRequest("**/prompt");
  await p.click("#send-btn");
  await sent;
  await p.fill("#composer-input", "新输入");
  gate.resolve();
  await p.waitForSelector(".attach-chip");
  assert.equal(await p.inputValue("#composer-input"), "原消息\n新输入");
});

test("双屏的一个画面断开时该区域不产生鼠标操作", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await p.evaluate(() =>
    MeshPilotRDP.open("mac", { multiView: true, standalone: true }),
  );
  await p.waitForFunction(() => sockets[0]?.readyState === 1);
  await p.evaluate(() =>
    sockets[0].recv({
      type: "rdp.info",
      display: 0,
      activeCodec: "jpeg",
      displays: [{ id: 0, primary: true }, { id: 1 }],
    }),
  );
  await p.waitForFunction(() => sockets[2]?.readyState === 1);
  await p.evaluate(() => {
    showFrame(1, undefined, false);
    showFrame(2, undefined, false);
  });
  await p.waitForFunction(() =>
    Array.from(document.querySelectorAll(".rdp-screen-pane canvas")).every(
      (c) => c.width === 640,
    ),
  );
  await p.evaluate(() => sockets[2].close());
  await p.waitForSelector(".rdp-screen-pane .rdp-state-chip");
  const rect = await p.locator('[data-pane-display="1"] canvas').boundingBox();
  await p.mouse.click(rect.x + 30, rect.y + 30);
  assert(
    !(await p.evaluate(() =>
      sockets[0].sent.some((x) => x.type === "mouse" && x.action === "down"),
    )),
  );
});
