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
    const webRoot = path.resolve(process.cwd(), "server/web");
    const rel = key.replace(/^\/+/, "") || "index.html";
    const f = path.resolve(webRoot, rel);
    return f.startsWith(webRoot) && fs.existsSync(f) && fs.statSync(f).isFile()
      ? r.fulfill({ path: f })
      : r.abort();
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
        else window.hubSocket = this;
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
  await p
    .locator("#rdp-overlay")
    .evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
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
  await p.keyboard.press("j");
  assert(!(await p.evaluate(() => sockets[0].sent.some((m) => m.key === "j"))));
  await p.evaluate(() => showFrame(0, undefined, false));
  await p.waitForSelector("#rdp-status-card", { state: "hidden" });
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
    if (id === "auto") {
      if (!(await p.isVisible("[data-auto-del]")))
        await p.click("[data-auto-expand]");
      await p.click("[data-auto-del]");
      assert.match(await p.textContent("#dialog-message"), /主机巡检/);
      await p.click("#dialog-cancel-btn");
      assert.equal(await p.locator(".auto-row").count(), 1);
    }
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

test("手机黑边、菜单收起和快速滑动不误点，双击只执行两次", async (t) => {
  const p = await start(browser, 390, 844);
  t.after(() => p.close());
  await open(p);
  const mouse = () =>
    p.evaluate(() => sockets[0].sent.filter((m) => m.type === "mouse"));
  await p.touchscreen.tap(112, 180);
  const bar = await mouse();
  await p.tap("#rdp-device-btn");
  await p.touchscreen.tap(180, 515);
  const menu = await mouse();
  await p.evaluate(() => {
    const target = document.getElementById("rdp-stage");
    for (const [name, x] of [
      ["touchstart", 100],
      ["touchmove", 190],
      ["touchend", 190],
    ]) {
      const a = new Touch({ target, identifier: 5, clientX: x, clientY: 405 });
      target.dispatchEvent(
        new TouchEvent(name, {
          touches: name === "touchend" ? [] : [a],
          changedTouches: [a],
          cancelable: true,
        }),
      );
    }
  });
  const swipe = await mouse();
  await p.touchscreen.tap(252, 460);
  await p.touchscreen.tap(253, 461);
  const taps = (await mouse()).slice(swipe.length);
  assert.deepEqual(
    {
      bar: bar.length,
      menu: menu.length - bar.length,
      swipe: swipe.length - menu.length,
      clicks: taps.reduce(
        (n, m) =>
          n +
          (m.action === "dblclick"
            ? 2
            : ["click", "down"].includes(m.action)
              ? 1
              : 0),
        0,
      ),
      up: taps.filter((m) => m.action === "up").length,
    },
    { bar: 0, menu: 0, swipe: 0, clicks: 2, up: 2 },
  );
});
test("桌面点空白收起远控弹层时不穿透，下一次正常点击", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await open(p);
  await p.click("#rdp-bar-clip");
  await p.mouse.click(600, 550);
  assert(!(await p.isVisible("#rdp-clip-popover")));
  await p.mouse.click(610, 550);
  assert.deepEqual(
    await p.evaluate(() =>
      sockets[0].sent
        .filter((m) => m.type === "mouse" && ["down", "up"].includes(m.action))
        .map((m) => m.action),
    ),
    ["down", "up"],
  );
});

test("手机返回对话再恢复同屏，断线期间和首帧到达前不接受点击", async (t) => {
  const p = await start(browser, 320, 750);
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "原来的草稿");
  await open(p);
  const visibleTools = () =>
    p
      .locator(".rdp-bottom-pill")
      .evaluate((el) => el.scrollWidth <= el.clientWidth + 1);
  assert(await visibleTools());
  await p.tap("#rdp-zoom-btn");
  assert.equal(
    Math.round((await p.locator("#rdp-canvas").boundingBox()).width),
    640,
  );
  await p.tap("#rdp-kbd-toggle-btn");
  await p.fill("#rdp-text-input", "保留输入");
  await p.tap("#rdp-chat-btn");
  assert(await p.isVisible("#rdp-return-btn"));
  assert.equal(await p.inputValue("#composer-input"), "原来的草稿");
  assert(await p.evaluate(() => sockets[0].sent.at(-1).paused));
  await p.tap("#rdp-return-btn");
  assert.equal(await p.evaluate(() => sockets.length), 1);
  await p.touchscreen.tap(160, 290);
  assert(
    !(await p.evaluate(() => sockets[0].sent.some((e) => e.type === "mouse"))),
  );
  await p.evaluate(() => showFrame());
  await p.waitForSelector("#rdp-status-card.hidden", { state: "attached" });
  await p.tap("#rdp-kbd-toggle-btn");
  assert.equal(await p.inputValue("#rdp-text-input"), "保留输入");
  await p.tap("#rdp-text-send-btn");
  assert.equal(
    await p.evaluate(() => document.activeElement.id),
    "rdp-text-input",
  );
  await p.tap("#rdp-chat-btn");
  await p.evaluate(() => sockets[0].close());
  await p.tap("#rdp-return-btn");
  await p.waitForFunction(() => sockets[1]?.readyState === 1);
  assert.equal(
    await p.evaluate(() => new URL(sockets[1].url).searchParams.get("node")),
    "mac",
  );
  await p.evaluate(() => showFrame());
  await p.waitForSelector("#rdp-status-card.hidden", { state: "attached" });
  await p.tap("#rdp-chat-btn");
  await p.tap("#rdp-return-close");
  assert(!(await p.isVisible("#rdp-return-bar")));
  assert(await p.evaluate(() => sockets[1].readyState === 3));
});

test("编辑旧问题保留多行草稿，滚动按钮不遮挡，刷新直接恢复", async (t) => {
  const p = await start(browser, 390, 744);
  t.after(() => p.close());
  await select(p, "s0");
  const draft = "我正在编辑\n第二行\n第三行\n第四行";
  await p.fill("#composer-input", draft);
  await p.click("[data-edit-msg]");
  const after = draft + "\n帮我看一下这个项目";
  assert.equal(await p.inputValue("#composer-input"), after);
  await select(p, "s1");
  await select(p, "s0");
  assert.equal(await p.inputValue("#composer-input"), after);
  await p.evaluate(() => {
    document.getElementById("scroll-bottom-btn").classList.add("visible");
    document.getElementById("update-notice").classList.remove("hidden");
  });
  const toLatest = await p.locator("#scroll-bottom-btn").boundingBox();
  assert(
    toLatest.y + toLatest.height <=
      (await p.locator("#composer-input").boundingBox()).y,
  );
  await Promise.all([p.waitForEvent("load"), p.click("#update-reload-btn")]);
  await p.waitForFunction(
    (s) => document.querySelector("#composer-input").value === s,
    after,
  );
  assert(!p.posts.length);
});

test("对话目录支持跳到提问、搜索回复、加载更早内容和返回最新", async (t) => {
  const all = Array.from({ length: 56 }, (_, i) =>
    i % 2 === 0
      ? {
          id: "m" + i,
          role: "user",
          text: "第" + i + "次测试，检查设备显示器与连接状态",
          createdAt: Date.now(),
        }
      : {
          id: "m" + i,
          role: "assistant",
          parts: [
            {
              type: "text",
              text: "模拟回复 <img> " + i + "，已完成检查，没有发现错误",
            },
          ],
          createdAt: Date.now(),
        },
  );
  const p = await start(browser, 1220, 730, async (r, k, req) => {
    if (!k.endsWith("/s0/messages")) return false;
    const params = new URL(req.url()).searchParams;
    const end = params.has("before")
      ? all.findIndex((x) => x.id === params.get("before"))
      : all.length;
    const first = Math.max(0, end - Number(params.get("limit")));
    await r.fulfill({
      json: {
        messages: all.slice(first, end),
        total: all.length,
        hasMore: first > 0,
        session: sessions[0],
      },
    });
    return true;
  });
  t.after(() => p.close());
  await select(p, "s0");
  await p.click("#chat-index-btn");
  assert.equal(await p.locator("[data-jump]").count(), 12);
  await p.fill("#chat-index-search", "<img> 17");
  assert.equal(await p.locator("[data-jump]").count(), 0);
  await p.click("#chat-index-more");
  await p.waitForSelector("[data-jump]");
  assert.equal(await p.locator("#chat-index-list img").count(), 0);
  await p.press("#chat-index-search", "Enter");
  assert(!(await p.isVisible("#chat-index")));
  const visible = async (n) =>
    p
      .locator('[data-msg-id="m' + n + '"]')
      .evaluate(
        (e) =>
          Math.abs(
            e.getBoundingClientRect().top -
              document.getElementById("chat-scroll").getBoundingClientRect()
                .top -
              16,
          ) < 3,
      );
  assert(await visible(17));
  await p.click("#chat-index-btn");
  await p.fill("#chat-index-search", "次测试");
  for (let i = 0; i < 6; i++) await p.press("#chat-index-search", "ArrowDown");
  await p.press("#chat-index-search", "Enter");
  assert(await visible(42));
  await p.setViewportSize({ width: 390, height: 820 });
  await p.click("#chat-index-btn");
  await p.click("#chat-index-latest");
  assert(
    await p
      .locator("#chat-scroll")
      .evaluate((e) => e.scrollHeight - e.scrollTop - e.clientHeight < 2),
  );
  await p.click("#chat-index-btn");
  assert(await p.evaluate(() => __agentHubHandleBack()));
  assert(!(await p.isVisible("#chat-index")));
});

test("远控可选另一台且不切换对话设备，云端会话必须先选目标", async (t) => {
  const cloud = { id: "cloud", name: "云端", online: true, supportsRdp: false };
  const p = await start(browser, 1250, 720, async (r, k) => {
    if (k.endsWith("/nodes")) {
      await r.fulfill({ json: { nodes: [nodes[0], cloud] } });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await p.click("#rdp-target-select");
  assert.equal(await p.locator("#node-menu [data-open-rdp]").count(), 1);
  await p.keyboard.press("Escape");
  await p.click("#pill-node");
  await p.click('[data-pick-node="cloud"]');
  await p.click("#rdp-open-btn");
  assert.equal(await p.evaluate(() => sockets.length), 0);
  await p.click('[data-open-rdp="mac"]');
  await p.waitForFunction(() => sockets[0]?.readyState === 1);
  assert.equal(
    await p.evaluate(() => new URL(sockets[0].url).searchParams.get("node")),
    "mac",
  );
  assert.equal(
    await p.evaluate(() => MeshPilotBridge.getActiveNodeId()),
    "cloud",
  );
});

test("桌面自适应后落点正确，支持切换原尺寸和退出全屏", async (t) => {
  const p = await start(browser, 1024, 768);
  t.after(() => p.close());
  await open(p);
  const box = () => p.locator("#rdp-canvas").boundingBox();
  const rect = await box();
  assert.equal(rect.width, 1024);
  assert.equal(rect.height, 576);
  for (const n of [0.03, 0.5, 0.95]) {
    await p.mouse.click(
      rect.x + rect.width * n,
      rect.y + rect.height * (1 - n),
    );
    const down = await p.evaluate(() =>
      sockets[0].sent.filter((x) => x.action === "down").at(-1),
    );
    assert(Math.abs(down.x - n) < 0.003 && Math.abs(down.y - (1 - n)) < 0.003);
  }
  await p.click("#rdp-bar-more");
  await p.click("#rdp-pop-scale-btn");
  assert.equal((await box()).width, 640);
  await p.click("#rdp-bar-more");
  await p.click("#rdp-pop-scale-btn");
  await p.click("#rdp-bar-fullscreen");
  await p.waitForFunction(
    () => document.fullscreenElement?.id === "rdp-overlay",
  );
  await p.click("#rdp-exit-fullscreen");
  await p.waitForFunction(() => !document.fullscreenElement);
  await p.setViewportSize({ width: 825, height: 610 });
  await p.waitForFunction(
    () =>
      Math.round(
        document.getElementById("rdp-canvas").getBoundingClientRect().width,
      ) === 825,
  );
});

test("滚轮第一下立即发送，快滚尾量不越过按键，输入确认只认当前序号", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await open(p, "win");
  const data = await p.evaluate(() => {
    const sock = sockets[0],
      c = document.getElementById("rdp-canvas");
    const rect = c.getBoundingClientRect();
    const wheel = (deltaY) =>
      c.dispatchEvent(
        new WheelEvent("wheel", {
          clientX: rect.x + rect.width / 2,
          clientY: rect.y + rect.height / 2,
          deltaY,
          cancelable: true,
          bubbles: true,
        }),
      );
    wheel(12);
    const first = sock.sent.find((m) => m.action === "wheel");
    wheel(20);
    wheel(30);
    window.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: "a",
        code: "KeyA",
        cancelable: true,
      }),
    );
    window.dispatchEvent(
      new KeyboardEvent("keyup", { key: "a", code: "KeyA", cancelable: true }),
    );
    if (first?.inputSeq) {
      sock.recv({ type: "rdp.inputAck", inputSeq: first.inputSeq + 1 });
      sock.recv({ type: "rdp.inputAck", inputSeq: first.inputSeq });
    }
    return {
      first,
      arr: sock.sent.filter((m) => ["key", "mouse"].includes(m.type)),
    };
  });
  assert.equal(data.first?.deltaY, 12);
  assert(data.first.inputSeq > 0);
  assert.deepEqual(
    data.arr.slice(-2).map((m) => m.action),
    ["down", "up"],
  );
  assert.equal(
    data.arr
      .filter((m) => m.action === "wheel")
      .reduce((n, m) => n + m.deltaY, 0),
    62,
  );
  await p.waitForFunction(() =>
    /输入确认 \d+ ms/.test(
      document.querySelector("#rdp-detail-stats").textContent,
    ),
  );
});
test("手机后台与网页隐藏通知去重，后台松键且手动暂停不会被自动恢复", async (t) => {
  const p = await start(browser, 412, 915);
  t.after(() => p.close());
  await open(p);
  const evt = (name) =>
    p.evaluate((name) => window.dispatchEvent(new Event(name)), name);
  await p.keyboard.down("Shift");
  await evt("link:pause");
  await evt("link:pause");
  await p.keyboard.press("z");
  await p.keyboard.up("Shift");
  await evt("link:resume");
  await evt("link:resume");
  const controls = () =>
    p.evaluate(() =>
      sockets[0].sent
        .filter((m) => m.type === "key" || typeof m.paused === "boolean")
        .map((m) => (m.type === "key" ? m.key + ":" + m.action : m.paused)),
    );
  assert.deepEqual((await controls()).slice(-4), [
    "Shift:down",
    "Shift:up",
    true,
    false,
  ]);
  await click(p, "rdp-pause-btn");
  const before = await controls();
  await evt("link:pause");
  await evt("link:resume");
  assert.deepEqual(await controls(), before);
});

test("通知接管远控焦点，返回逐层退出且恢复输入", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await open(p);
  await p.keyboard.down("Shift");
  await click(p, "todos-btn");
  await p.waitForSelector("#rdp-overlay[inert]", { state: "attached" });
  await p.keyboard.up("Shift");
  const keys = () =>
    p.evaluate(() => sockets[0].sent.filter((x) => x.type === "key"));
  assert.equal((await keys()).at(-1).action, "up");
  const n = (await keys()).length;
  await p.keyboard.type("x");
  assert.equal((await keys()).length, n);
  await p.evaluate(
    () =>
      void MeshPilotBridge.confirmDialog({ title: "确认", message: "测试" }),
  );
  const back = () => p.evaluate(() => __agentHubHandleBack(false));
  assert(await back());
  assert(await p.isVisible("#todo-modal"));
  assert(await back());
  assert(!(await p.isVisible("#todo-modal")));
  assert(await p.isVisible("#rdp-overlay"));
  await p.keyboard.type("y");
  assert.equal((await keys()).length, n + 2);
});

test("重开页面后恢复会话文字与原附件，草稿不阻塞自动刷新", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "重启后继续");
  await p.setInputFiles("#file-input", demo());
  await p.waitForSelector(".attach-chip");
  const loaded = p.waitForEvent("load");
  await p.evaluate(() => {
    sessionStorage.clear();
    for (const frontendVersion of ["original", "new"])
      hubSocket.recv({ type: "server.hello", data: { frontendVersion } });
  });
  await loaded;
  await p.waitForSelector(".attach-chip");
  assert.equal(await p.inputValue("#composer-input"), "重启后继续");
  const file = await p.evaluate(async () => {
    const m = new Map();
    await LinkDrafts.load(m);
    return m.get("s0").attachments[0].file.text();
  });
  assert.equal(file, "abc");
  assert(!p.posts.length);
});
test("当前浏览器不等于本机，只有节点签名匹配才隐藏本机", async (t) => {
  const p = await start(browser, 390, 844, async (r, k) => {
    if (!k.endsWith("/client/identity")) return false;
    await r.fulfill({ json: { nodeId: "win" } });
    return true;
  });
  t.after(() => p.close());
  await select(p, "s1");
  assert.equal(await p.innerText("#rdp-target-label"), "远控 Windows");
  assert.equal(
    await p.evaluate(() => MeshPilotBridge.getLocalClientNodeId()),
    null,
  );
  await p.addInitScript(
    () =>
      (window.__LINK_NATIVE_APP__ = {
        platform: "windows",
        nodeProof: { nonce: "n", proof: "demo" },
      }),
  );
  await p.reload();
  await p.waitForFunction(
    () => window.MeshPilotBridge?.getNodes().length === 2,
  );
  assert.deepEqual(
    await p.evaluate(() =>
      MeshPilotBridge.getRemoteControlNodes().map((x) => x.id),
    ),
    ["mac"],
  );
  assert.equal(await p.innerText("#rdp-target-label"), "远控 Mac");
  assert(
    (await p.isVisible("#rdp-target-select")) ||
      (await p.isVisible("#rdp-open-btn")),
  );
});
test("工作切换不改变对话目标，画质和缩放各设备独立保存", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await select(p, "s0");
  await open(p);
  await p.click("[data-rdp-bar-preset=hd]");
  await click(p, "rdp-pop-scale-btn");
  await p.keyboard.press("Control+Alt+Digit3");
  await p.waitForFunction(() => sockets.at(-1).url.includes("win"));
  assert(await p.isVisible("[data-rdp-bar-preset=balanced].active"));
  assert(!(await p.locator("#rdp-overlay.scale-native").count()));
  await p.keyboard.press("Control+Alt+Digit2");
  assert(await p.isVisible("[data-rdp-bar-preset=hd].active"));
  assert(await p.locator("#rdp-overlay.scale-native").count());
  await p.keyboard.press("Control+Alt+Digit1");
  assert(!(await p.isVisible("#rdp-overlay")));
  assert.equal(
    await p.evaluate(() => MeshPilotBridge.getCurrentSessionId()),
    "s0",
  );
});
test("跨端结果列表、进度回写与本机草稿互不覆盖", async (t) => {
  const visits = [];
  const p = await start(browser, 1320, 880, async (r, k, req) => {
    if (k.endsWith("/sessions")) {
      await r.fulfill({
        json: {
          sessions: [
            sessions[0],
            {
              ...sessions[1],
              unreadResult: true,
              resultId: "r1",
              openedFrom: "macos",
              openedAt: Date.now(),
            },
          ],
        },
      });
      return true;
    }
    if (k.endsWith("/s1/messages")) {
      await r.fulfill({
        json: { messages: [{ id: "r1", role: "assistant", text: "完成" }] },
      });
      return true;
    }
    if (k.includes("/continuity/")) visits.push(req.postDataJSON());
    return false;
  });
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "私有草稿");
  await p.click("#continue-btn");
  const req = p.waitForResponse("**/continuity/s1");
  await p.click("[data-work=session][data-key=s1]");
  await req;
  assert.equal(visits.at(-1).resultId, "r1");
  assert(!JSON.stringify(visits).includes("私有草稿"));
  await p.click("#continue-btn");
  await p.click("[data-work=draft][data-key=s0]");
  await p.waitForFunction(
    () => document.querySelector("#composer-input").value === "私有草稿",
  );
  assert(!p.posts.length);
});

test("慢网络通知可查看对话与回到原主会话且去掉冗余按钮，不自动发消息", async (t) => {
  const item = {
    id: "nt1",
    kind: "notice",
    title: "巡检",
    originSessionId: "s0",
    sessionId: "s1",
    read: false,
  };
  const writes = [];
  const p = await start(browser, 392, 840, async (r, k, req) => {
    if (k === "/hub/api/todos/nt1") {
      const v = req.postDataJSON();
      writes.push(v);
      Object.assign(item, v);
      await r.fulfill({ json: { item } });
      return true;
    }
    if (k === "/hub/api/todos") {
      await new Promise((resolve) => setTimeout(resolve, 180));
      await r.fulfill({ json: { items: [item] } });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await select(p, "s0");
  await p.fill("#composer-input", "不覆盖我");
  await p.evaluate(() => MeshPilotTodos.open("notice", "nt1"));
  await p.waitForSelector(".todo-row.is-flash");
  // 已去掉 15 分钟后、补充指令、发邮件、转为待办
  for (const removed of ["snooze", "reply", "convert", "resend-mail"]) {
    assert.equal(await p.locator(`[data-todo-action="${removed}"]`).count(), 0);
  }
  await p.click('.todo-row-quick [data-todo-action="result"]');
  await p.waitForFunction(() => MeshPilotBridge.getCurrentSessionId() === "s1");
  await p.evaluate(() => MeshPilotTodos.open("notice", "nt1"));
  await p.waitForSelector(".todo-row-ops [data-todo-action=jump]");
  await p.click(".todo-row-ops [data-todo-action=jump]");
  await p.waitForFunction(() => MeshPilotBridge.getCurrentSessionId() === "s0");
  assert.equal(await p.inputValue("#composer-input"), "不覆盖我");
  assert(writes.some((x) => x.read));
  assert(!p.posts.length);
});
test("拖入远控只显示设备与目录，冲突时不覆盖，也不作为聊天附件", async (t) => {
  const p = await start(browser, 1440, 880, async (r, k) => {
    if (k.endsWith("/files/list")) {
      await r.fulfill({
        json: {
          path: "/work",
          entries: [{ name: "old.txt", path: "/work/old.txt" }],
        },
      });
      return true;
    }
    if (k.endsWith("/files/upload")) {
      await r.fulfill({ json: { ok: true } });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await open(p);
  const drop = async (name) => {
    await p.evaluate((name) => {
      const dt = new DataTransfer();
      dt.items.add(new File(["only-test"], name));
      document
        .querySelector("#rdp-stage")
        .dispatchEvent(
          new DragEvent("drop", {
            bubbles: true,
            dataTransfer: dt,
            cancelable: true,
          }),
        );
    }, name);
    await p.waitForSelector("#rdp-drop-send:enabled");
  };
  await drop("old.txt");
  await p.click("#rdp-drop-send");
  assert(!p.posts.length);
  await drop("new.txt");
  assert(!p.posts.length);
  const uploaded = p.waitForRequest("**/files/upload?*");
  await p.click("#rdp-drop-send");
  const u = new URL((await uploaded).url());
  assert.equal(u.searchParams.get("node"), "mac");
  assert.equal(u.searchParams.get("dir"), "/work");
  assert.equal(await p.locator(".attach-chip").count(), 0);
});

test("新对话草稿按设备隔离，重启先打开已有会话也不丢失", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  const add = (node) =>
    p.evaluate(
      (n) =>
        document
          .querySelector('[data-new-node="' + n + '"][data-new-dir=""]')
          .click(),
      node,
    );
  await add("mac");
  await p.fill("#composer-input", "Mac草稿");
  await add("win");
  assert.equal(await p.inputValue("#composer-input"), "");
  await p.fill("#composer-input", "Win草稿");
  await select(p, "s0");
  await p.fill("#composer-input", "已有会话");
  await p.evaluate(() => LinkDrafts.flush());
  await p.reload();
  await p.waitForFunction(
    () => document.querySelector("#composer-input").value === "已有会话",
  );
  await add("mac");
  assert.equal(await p.inputValue("#composer-input"), "Mac草稿");
  await add("win");
  assert.equal(await p.inputValue("#composer-input"), "Win草稿");
});
test("连续高延迟才触发自动省流，手动画质不会被改变", async (t) => {
  const p = await start(browser);
  t.after(() => p.close());
  await p.addInitScript(() => {
    const real = setInterval;
    window.setInterval = (fn, ms, ...args) => {
      if (ms === 1000 && fn.toString().includes("windowFrames")) {
        window.tick = fn;
        return 0;
      }
      return real(fn, ms, ...args);
    };
    let now = 100;
    performance.now = () => now;
    window.lag = () => {
      const ws = sockets.at(-1);
      now += 1100;
      for (const kind of ["keydown", "keyup"])
        window.dispatchEvent(
          new KeyboardEvent(kind, { key: "a", code: "KeyA", cancelable: true }),
        );
      now += 245;
      const key = ws.sent.filter((m) => m.inputSeq).at(-1);
      ws.recv({ type: "rdp.inputAck", inputSeq: key.inputSeq });
      tick();
    };
  });
  await p.reload();
  await p.waitForFunction(
    () => window.MeshPilotBridge?.getNodes().length === 2,
  );
  await open(p);
  await p.click("[data-rdp-bar-preset=auto]");
  const configs = () =>
    p.evaluate(() =>
      sockets[0].sent
        .filter((x) => x.type === "config" && x.preset)
        .map((x) => x.preset),
    );
  await p.evaluate(() => {
    lag();
    lag();
  });
  assert(!(await configs()).includes("eco"));
  await p.evaluate(() => lag());
  assert.equal((await configs()).at(-1), "eco");
  await p.click("[data-rdp-bar-preset=hd]");
  await p.evaluate(() => {
    lag();
    lag();
    lag();
  });
  assert.equal((await configs()).at(-1), "hd");
});

test("任务规划方案卡与执行节点进度卡独立展示并支持实时刷新与折叠", async (t) => {
  const customMessages = [
    { id: "u-plan", role: "user", text: "帮我完成发布流程", createdAt: Date.now() - 5000 },
    {
      id: "a-plan",
      role: "assistant",
      createdAt: Date.now() - 1000,
      parts: [
        {
          type: "tool",
          toolId: "tool-plan-ok",
          toolName: "exit_plan_mode",
          status: "completed",
          input: { plan: "### 发布计划\n1. 先跑单测\n2. 再热更新" },
          output: "Plan mode is off.",
        },
        {
          type: "tool",
          toolId: "tool-steps-1",
          toolName: "update_steps",
          status: "completed",
          input: {
            steps: [
              { title: "运行单元测试", status: "in_progress" },
              { title: "构建发布产物", status: "pending" },
            ],
          },
          output: "OK",
        },
        {
          type: "tool",
          toolId: "tool-cmd-1",
          toolName: "run_command",
          status: "completed",
          input: { CommandLine: "go test ./..." },
          output: "PASS",
        },
        {
          type: "tool",
          toolId: "tool-steps-2",
          toolName: "update_steps",
          status: "completed",
          input: {
            explanation: "已完成前两步，准备发布",
            steps: [
              { title: "运行单元测试", status: "done" },
              { title: "构建发布产物", status: "done" },
              { title: "安全热更新", status: "in_progress" },
              { title: "线上核验", status: "pending" },
            ],
          },
          output: "OK",
        },
        {
          type: "tool",
          toolId: "tool-plan-err",
          toolName: "exit_plan_mode",
          status: "error",
          input: { plan: "误调用" },
          output: "ERROR: unknown tool",
        },
        { type: "text", text: "正在继续处理。" },
      ],
    },
  ];
  const p = await start(browser, 1440, 900, async (r, key) => {
    if (key === "/hub/api/sessions/s0/messages") {
      await r.fulfill({
        json: {
          session: sessions[0],
          messages: customMessages,
          total: customMessages.length,
        },
      });
      return true;
    }
    return false;
  });
  t.after(() => p.close());
  await p.fill("#session-search", "mac 前端");
  await p.press("#session-search", "Enter");
  await p.waitForSelector(".agent-steps-card");

  // 验证执行节点卡使用最新一次快照（4 个节点，2/4 已完成），且默认展开
  assert.equal(await p.locator(".agent-step-node").count(), 4);
  assert.equal(await p.locator(".agent-step-node.st-done").count(), 2);
  assert.equal(await p.locator(".agent-step-node.st-in_progress").count(), 1);
  assert.equal(await p.locator(".agent-step-node.st-pending").count(), 1);
  const pill = await p.locator(".agent-steps-pill").textContent();
  assert.match(pill, /2\/4/);

  // 折叠后仍展示当前步骤摘要，再点可重新展开
  await p.click("[data-toggle-steps-card]");
  assert.equal(await p.locator(".agent-steps-card.collapsed").count(), 1);
  assert.match(await p.locator(".agent-steps-sub").textContent(), /安全热更新/);
  await p.click("[data-toggle-steps-card]");
  assert.equal(await p.locator(".agent-steps-card.collapsed").count(), 0);

  // 验证成功提交的执行方案以 Markdown 折叠卡片展示而非原始 JSON
  assert.equal(await p.locator(".agent-plan-card.collapsed").count(), 1);
  await p.click("[data-toggle-plan-card]");
  assert.equal(await p.locator(".agent-plan-card.collapsed").count(), 0);
  const planHtml = await p.locator(".agent-plan-md").innerHTML();
  assert.match(planHtml, /<h3[^>]*>发布计划<\/h3>/);
  assert.match(planHtml, /先跑单测/);

  // 展开 Worked 详情，确认已提升的 update_steps 去重不刷屏，但真实命令和失败工具仍保留可见
  await p.click("[data-toggle-work]");
  const verbs = await p.locator(".work-step-verb").allTextContents();
  assert(!verbs.includes("更新执行步骤"), `重复的 update_steps 应去重，实际: ${verbs.join(", ")}`);
  assert(verbs.includes("执行命令"), `真实工具调用应保留，实际: ${verbs.join(", ")}`);
  assert(verbs.includes("提交执行方案"), `失败的 exit_plan_mode 应如实保留，实际: ${verbs.join(", ")}`);

  // 验证流式推送新的 update_steps（含后置 parameters 补推）可实时推进执行节点卡到 4/4 全部完成
  await p.evaluate(() => {
    const hs = window.hubSocket;
    hs.recv({
      type: "session.tool.called",
      data: { sessionID: "s0", assistantMessageID: "a-plan", id: "tool-steps-3" },
    });
    hs.recv({
      type: "session.tool.progress",
      data: {
        sessionID: "s0",
        assistantMessageID: "a-plan",
        id: "tool-steps-3",
        metadata: { toolCalls: [{ tool: "update_steps" }] },
      },
    });
    hs.recv({
      type: "session.tool.success",
      data: {
        sessionID: "s0",
        assistantMessageID: "a-plan",
        id: "tool-steps-3",
        input: {
          steps: [
            { title: "运行单元测试", status: "done" },
            { title: "构建发布产物", status: "done" },
            { title: "安全热更新", status: "done" },
            { title: "线上核验", status: "done" },
          ],
        },
        content: [{ type: "text", text: "OK" }],
      },
    });
  });
  await p.waitForFunction(() =>
    (document.querySelector(".agent-steps-pill")?.textContent || "").includes("4/4"),
  );
  assert.equal(await p.locator(".agent-step-node.st-done").count(), 4);
  assert.equal(await p.locator(".agent-steps-card.is-all-done").count(), 1);
});

const workItems = [
  {
    id: "linked",
    kind: "todo",
    status: "in_progress",
    title: "检查发布进展，继续昨天的排查",
    sessionId: "s1",
    originSessionId: "s0",
    detail: "我想知道卡在哪里",
    note: "刚开始",
  },
  {
    id: "local",
    kind: "todo",
    status: "open",
    title: "安排本周开发计划",
    priority: "urgent",
  },
  {
    id: "notice",
    kind: "notice",
    title: "任务更新",
    sessionId: "s1",
    read: false,
  },
  {
    id: "closed",
    kind: "todo",
    title: "已完成无备注",
    status: "done",
    sessionId: "s1",
  },
  {
    id: "summary",
    kind: "todo",
    title: "已完成有记录",
    status: "done",
    note: "完成验收",
    sessionId: "s1",
  },
];
async function tasksFixture(r, k) {
  if (k !== "/hub/api/todos") return false;
  await r.fulfill({
    json: {
      items: workItems,
      summary: {
        openTodos: 1,
        inProgressTodos: 1,
        doneTodos: 2,
        unreadNotices: 1,
        totalNotices: 1,
      },
    },
  });
  return true;
}

for (const width of [1360, 375, 320]) {
  test(
    "待办列表无需展开，一次点击交给 AI，未完成不显示结果：" + width,
    async (t) => {
      const p = await start(browser, width, 810, tasksFixture);
      t.after(() => p.close());
      await select(p, "s1");
      await p.evaluate(() => MeshPilotTodos.open("todo"));
      await p.waitForSelector(".todo-row");
      const current = p.locator("[data-todo-id=linked]");
      const manual = p.locator("[data-todo-id=local]");
      const ask = "[data-todo-action=ask-ai]";
      assert.equal(await p.locator(".todo-row-expand").count(), 0);
      assert.equal(
        await p.locator("#todo-body").getByText("查看结果").count(),
        0,
      );
      assert.equal(await p.locator(".todo-check-btn").count(), 0);
      assert.equal(await p.locator("[data-todo-action=start]").count(), 0);
      assert(await current.locator(ask).isVisible());
      assert(await current.getByText("完成").isVisible());
      assert(await current.getByText("查看对话").isVisible());
      assert(await manual.getByText("完成").isVisible());
      assert(await manual.locator(ask).isVisible());
      assert(
        await p.evaluate(() =>
          [
            ...document.querySelectorAll(
              ".todo-row,.todo-head-btn,.todo-modal-card .modal-head",
            ),
          ].every(
            (el) =>
              el.clientWidth >= el.scrollWidth &&
              el.scrollHeight <= el.clientHeight + 1,
          ),
        ),
      );
      await current.locator(ask).click();
      await p.waitForFunction(() =>
        document
          .getElementById("composer-input")
          .value.includes("继续昨天的排查"),
      );
      assert.equal(
        await p.evaluate(() => MeshPilotBridge.getCurrentSessionId()),
        "s0",
      );
      assert(!(await p.isVisible("#todo-modal")));
      assert(!p.posts.length);
      await select(p, "s1");
      await p.evaluate(() => MeshPilotTodos.open("todo"));
      await manual.locator(ask).click();
      assert.match(await p.inputValue("#composer-input"), /安排本周开发计划/);
      assert.equal(
        await p.evaluate(() => MeshPilotBridge.getCurrentSessionId()),
        "s1",
      );
      assert(!p.posts.length);
    },
  );
}

test("通知与结单记录分开，草稿追加可取消", async (t) => {
  const p = await start(browser, 390, 850, tasksFixture);
  t.after(() => p.close());
  await select(p, "s1");
  await p.fill("#composer-input", "我自己的草稿");
  await p.evaluate(() => MeshPilotTodos.open("notice"));
  await p.waitForSelector(".todo-row");
  assert(await p.locator("[data-todo-action=mark-read]").isVisible());
  await p.click("[data-todo-action=ask-ai]");
  await p.click("#dialog-cancel-btn");
  assert.equal(await p.inputValue("#composer-input"), "我自己的草稿");
  await p.evaluate(() => MeshPilotTodos.open("done"));
  assert(
    await p.locator("[data-todo-id=closed]").getByText("查看对话").isVisible(),
  );
  assert.equal(await p.locator("#todo-body").getByText("查看结果").count(), 1);
  await p.click("[data-todo-id=summary] button[aria-expanded]");
  assert.match(await p.innerText(".todo-row-note"), /完成验收/);
  assert(!p.posts.length);
});
test("继续工作和系统通知都可直接填入指令，不触发模型", async (t) => {
  const p = await start(browser, 1280, 820, tasksFixture);
  t.after(() => p.close());
  await select(p, "s1");
  await p.click("#continue-btn");
  await p.click("[data-work=ask-ai][data-key=linked]");
  await p.waitForFunction(() =>
    document.getElementById("composer-input").value.includes("检查发布进展"),
  );
  await p.evaluate(() => MeshPilotTodos.open("notice", "notice", "ask-ai"));
  await p.waitForFunction(() =>
    document.getElementById("composer-input").value.includes("任务更新"),
  );
  assert.equal(
    await p.evaluate(() => MeshPilotBridge.getCurrentSessionId()),
    "s1",
  );
  assert(!p.posts.length);
});

test("KaTeX 数学公式支持行内与块级渲染且不误伤货币和代码", async (t) => {
  const sampleMd = [
    "按每天 8 小时办公（$28800 \\text{s}$）平摊，峰值系数 $K_{\\text{peak}}$ 一般取 **$3 \\sim 5$**（早高峰/午后集中使用）。",
    "",
    "1. **$N_{\\text{active}}$（真正同时跑在内存里的活跃对话数，In-Flight Turns）**——用排队论 利特尔法则 (Little's Law) 直接算：",
    "",
    "$$N_{\\text{active}} = \\lambda_{\\text{peak}} \\times T_{\\text{turn}}$$",
    "",
    "- $T_{\\text{turn}}$ 是单轮 Agent 任务的平均持续时间（一般 **$30 \\sim 60\\text{s}$**）。",
    "- 关键洞察：哪怕每秒只有 $2.5$ 个人发消息，同一时刻也会有 $2.5 \\times 40 = 100$ 条活跃 Loop。",
    "",
    "### 1. 内存（RAM）——决定单机能不能扛住",
    "$$",
    "\\text{RAM}_{\\text{total}} = \\alpha_{\\text{mem}} \\times \\Big( \\text{RAM}_{\\text{base}} + N_{\\text{conn}} \\times M_{\\text{conn}} + N_{\\text{active}} \\times M_{\\text{turn}} \\Big) + M_{\\text{hot\\_cache}}",
    "$$",
    "",
    "也支持 \\(E = mc^2\\) 与块级：",
    "\\[",
    "\\sum_{i=1}^{n} x_i",
    "\\]",
    "以及 fenced math：",
    "```math",
    "\\int_0^1 x^2\\,dx = \\frac{1}{3}",
    "```",
    "",
    "不误伤边界：成本 $100 到 $200 美元（$50/$80），单价 \\$12，行内代码 `$not_math$`，其中公式 $x = 1$ 仍正常渲染。",
  ].join("\n");

  const mathHandler = async (r, key) => {
    if (key.endsWith("/messages")) {
      await r.fulfill({
        json: {
          session: sessions[0],
          messages: [
            { role: "user", id: "u1", text: "算一下并发与内存公式", createdAt: Date.now() - 1000 },
            { role: "assistant", id: "a1", parts: [{type:"text",text:sampleMd}], createdAt: Date.now() },
          ],
          total: 2,
        },
      });
      return true;
    }
    return false;
  };

  const p = await start(browser, 390, 844, mathHandler);
  t.after(() => p.close());
  await select(p, "s0");
  await p.waitForSelector(".md-math-block .katex-display");

  const info = await p.evaluate(() => {
    const body = document.querySelector(".md-body:has(.md-math-block)");
    const blocks = body.querySelectorAll(".md-math-block .katex-display").length;
    const inlines = body.querySelectorAll(".md-math-inline .katex").length;
    const codes = Array.from(body.querySelectorAll("code")).map((el) => el.textContent);
    const katexErrors = body.querySelectorAll(".katex-error").length;
    const rawText = body.innerText || "";
    const pageOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
    return { blocks, inlines, codes, katexErrors, rawText, pageOverflow };
  });

  // 4 个块级公式（单行 $$、多行 $$、\[...\]、```math）全部渲染为 KaTeX display
  assert.equal(info.blocks, 4);
  // 至少 9 个行内公式全部渲染为 KaTeX inline
  assert(info.inlines >= 9, `inline math count too low: ${info.inlines}`);
  // 零 KaTeX 语法报错
  assert.equal(info.katexErrors, 0);
  // 原样 LaTeX 源码不再裸露在正文里
  assert(!info.rawText.includes("\\text{peak}"));
  assert(!info.rawText.includes("\\lambda_{\\text{peak}}"));
  assert(!info.rawText.includes("\\Big("));
  // 货币金额与行内代码不被误判为公式
  assert(info.rawText.includes("$100 到 $200"));
  assert(info.rawText.includes("$50/$80"));
  assert(info.rawText.includes("$12"));
  assert(info.codes.includes("$not_math$"));
  // 390px 手机端长公式通过内部横向滚动承载，整页不撑破
  assert.equal(info.pageOverflow, false);
});

test("手机端表格顶栏不遮挡正文且支持全屏一览、横屏、纯净截图与返回", async (t) => {
  const sampleMd = [
    "| 配置方案 | 架构 | 上下文 | 单流速度 (tok/s) | 并发吞吐 (tok/s) | 显存余量 | 备注说明 |",
    "| --- | --- | --- | ---: | ---: | --- | --- |",
    "| GLM-5.3-Flash C0-1M | DP8+EP8 | 1M | 85.4 | 1620.0 | 49.90M KV | 官方稳态配置，适合长上下文高并发压测与上线 |",
    "| MiniMax-M3.1-Flash M2 | TP8+EP8 | 1M | 72.1 | 980.5 | 8.58M KV | 统一大池，适合超长单流场景，价格待校准 $0.50 |",
  ].join("\n");

  const tableHandler = async (r, key) => {
    if (key.endsWith("/messages")) {
      await r.fulfill({
        json: {
          session: sessions[0],
          messages: [
            { role: "user", id: "u1", text: "对比表格", createdAt: Date.now() - 1000 },
            { role: "assistant", id: "a1", parts: [{type:"text",text:sampleMd}], createdAt: Date.now() },
          ],
          total: 2,
        },
      });
      return true;
    }
    return false;
  };

  const p = await start(browser, 390, 844, tableHandler);
  t.after(() => p.close());
  await select(p, "s0");
  await p.waitForSelector(".md-table-bar .view-table-btn");

  // 1. 顶栏与表格正文垂直分离，按钮不覆盖首行表头
  const overlapCheck = await p.evaluate(() => {
    const bar = document.querySelector(".md-table-bar").getBoundingClientRect();
    const table = document.querySelector(".md-table-scroll table.md-table").getBoundingClientRect();
    const meta = document.querySelector(".md-table-meta")?.textContent || "";
    return { barBottom: bar.bottom, tableTop: table.top, meta };
  });
  assert(overlapCheck.barBottom <= overlapCheck.tableTop + 1, "表格工具栏不得遮挡表头");
  assert.equal(overlapCheck.meta, "表格 · 2行 × 7列");

  // 2. 点击全屏一览打开铺满视口的表格灯箱
  await p.click(".md-table-bar .view-table-btn");
  await p.waitForSelector("#table-lightbox:not(.hidden)");
  await p.waitForFunction(() => {
    const box = document.querySelector("#table-lb-sheet").getBoundingClientRect();
    return box.width > 0 && box.left >= -1 && box.right <= window.innerWidth + 1;
  });
  const fitRect = await p.evaluate(() => {
    const sheet = document.querySelector("#table-lb-sheet").getBoundingClientRect();
    return {
      left: sheet.left,
      right: sheet.right,
      top: sheet.top,
      bottom: sheet.bottom,
      vw: window.innerWidth,
      vh: window.innerHeight,
    };
  });
  assert(fitRect.left >= -1 && fitRect.right <= fitRect.vw + 1, "全屏一览横向须完整落入屏幕内");
  assert(fitRect.top >= 0 && fitRect.bottom <= fitRect.vh + 1, "全屏一览纵向须完整落入屏幕内");

  // 3. 横屏旋转 90° 后仍完整落入屏幕且按钮切换为“竖屏”
  await p.click("#table-lb-rotate");
  await p.waitForSelector('#table-lb-sheet[style*="rotate(90deg)"]');
  const rotState = await p.evaluate(() => ({
    label: document.getElementById("table-lb-rotate").textContent,
    transform: document.getElementById("table-lb-sheet").style.transform,
  }));
  assert.equal(rotState.label, "竖屏");
  assert(rotState.transform.includes("rotate(90deg)"));

  // 4. 纯净模式隐藏顶栏，轻点屏幕恢复顶栏
  await p.click("#table-lb-clean");
  await p.waitForSelector("#table-lightbox.is-clean");
  assert(await p.evaluate(() => document.getElementById("table-lightbox").classList.contains("is-clean")));
  await p.click("#table-lb-stage");
  await p.waitForSelector("#table-lightbox:not(.is-clean)");
  assert(!(await p.evaluate(() => document.getElementById("table-lightbox").classList.contains("is-clean"))));

  // 5. 支持系统返回手势一键关闭返回对话
  assert(await p.evaluate(() => __agentHubHandleBack()));
  assert(await p.evaluate(() => document.getElementById("table-lightbox").classList.contains("hidden")));
});
