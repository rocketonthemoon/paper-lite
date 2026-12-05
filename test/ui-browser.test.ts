import test from "node:test";
import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import fs from "node:fs/promises";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { resolveServerBin } from "./helpers.ts";

// Server patches update S at once and paint on the next animation frame: a wait that saw S change also lets that
// frame run, so the assertions after it see the canvas.
const PAINTED = "new Promise((r) => requestAnimationFrame(() => setTimeout(() => r(true))))";
const PAPER_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

function findBrowser() {
  const env = process.env.CHROME_PATH;
  if (env && existsSync(env)) return env;
  const candidates = process.platform === "win32"
    ? [
        "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
        "C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe",
        "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
        "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
      ]
    : [
        "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
        "/Applications/Chromium.app/Contents/MacOS/Chromium",
        "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
        "/usr/local/bin/chrome-headless-shell",
        "/usr/bin/google-chrome",
        "/usr/bin/chromium",
        "/usr/bin/chromium-browser",
      ];
  for (const c of candidates) if (existsSync(c)) return c;
  if (process.platform !== "win32") {
    for (const cmd of ["chrome-headless-shell", "google-chrome", "chromium"]) {
      try {
        const out = execFileSync("which", [cmd], { encoding: "utf8" }).trim();
        if (out) return out;
      } catch {}
    }
  }
  return null;
}

async function freePort() {
  return new Promise<number>((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const { port } = srv.address() as import("node:net").AddressInfo;
      srv.close(() => resolve(port));
    });
  });
}

async function startTestServer(env: Record<string, string> = {}) {
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "pl-ui-srv-"));
  const port = await freePort();
  const baseUrl = `http://127.0.0.1:${port}`;
  const child = spawn(resolveServerBin(), [], {
    cwd: PAPER_ROOT,
    env: { ...process.env, HOST: "127.0.0.1", PORT: String(port), PUBLIC_URL: baseUrl, DATA_DIR: dataDir, CHROME_PATH: "", ...env },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let logs = "";
  child.stdout.on("data", (d) => { logs += d.toString(); });
  child.stderr.on("data", (d) => { logs += d.toString(); });

  const deadline = Date.now() + 10_000;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) throw new Error(`Server exited early (${child.exitCode}):\n${logs}`);
    try { if ((await fetch(`${baseUrl}/api/projects`)).ok) break; } catch {}
    await new Promise<void>((r) => setTimeout(r, 60));
  }
  return {
    baseUrl,
    stop: async () => {
      if (child.exitCode === null) {
        child.kill("SIGTERM");
        await new Promise<void>((r) => {
          const t = setTimeout(() => { try { child.kill("SIGKILL"); } catch {} r(); }, 5000);
          child.once("exit", () => { clearTimeout(t); r(); });
        });
      }
      await fs.rm(dataDir, { recursive: true, force: true }).catch(() => {});
    },
  };
}

async function startBrowser(bin) {
  const profileDir = await fs.mkdtemp(path.join(os.tmpdir(), "pl-ui-prof-"));
  const cdpPort = await freePort();
  const isHeadlessShell = path.basename(bin).includes("headless");
  const proc = spawn(bin, [
    ...(isHeadlessShell ? [] : ["--headless=new"]),
    "--no-sandbox",
    "--no-first-run",
    "--no-default-browser-check",
    "--disable-gpu",
    "--disable-dev-shm-usage",
    "--force-device-scale-factor=1",
    `--remote-debugging-port=${cdpPort}`,
    `--user-data-dir=${profileDir}`,
    "--window-size=1440,900",
    "about:blank",
  ], { stdio: ["ignore", "ignore", "pipe"] });

  let errLogs = "";
  proc.stderr.on("data", (d) => { errLogs += d.toString(); });

  const kill = async () => {
    if (proc.exitCode === null && proc.signalCode === null) {
      proc.kill("SIGTERM");
      await new Promise<void>((r) => {
        const t = setTimeout(() => { try { proc.kill("SIGKILL"); } catch {} r(); }, 1500);
        proc.once("exit", () => { clearTimeout(t); r(); });
      });
    }
    proc.stderr?.destroy(); // helper processes can inherit this pipe and keep the test process alive
    for (let i = 0; i < 6; i++) {
      try { await fs.rm(profileDir, { recursive: true, force: true }); break; } catch {
        await new Promise<void>((r) => setTimeout(r, 150));
      }
    }
  };

  // A cold Chrome on a busy CI runner can take well over 15s to open its DevTools port. If it never does, kill it:
  // a leaked browser keeps this test file's process alive and the whole `node --test` run hangs until CI gives up.
  let ws;
  try {
    let wsUrl = null;
    const deadline = Date.now() + 45_000;
    while (Date.now() < deadline) {
      if (proc.exitCode !== null) throw new Error(`Chrome exited (${proc.exitCode}):\n${errLogs}`);
      try {
        const pages = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json();
        const page = pages.find((p) => p.type === "page" && p.webSocketDebuggerUrl);
        if (page) { wsUrl = page.webSocketDebuggerUrl; break; }
      } catch {}
      await new Promise<void>((r) => setTimeout(r, 80));
    }
    assert.ok(wsUrl, `Timed out waiting for Chrome DevTools target:\n${errLogs}`);
    ws = new WebSocket(wsUrl);
    await new Promise((resolve, reject) => {
      ws.addEventListener("open", resolve, { once: true });
      ws.addEventListener("error", reject, { once: true });
    });
  } catch (err) {
    try { ws?.close(); } catch {}
    await kill();
    throw err;
  }

  let seq = 0;
  const pending = new Map();
  const runtimeErrors: string[] = [];
  ws.addEventListener("message", (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) reject(new Error(`${msg.error.code}: ${msg.error.message}`));
      else resolve(msg.result);
    } else if (msg.method === "Runtime.exceptionThrown") {
      runtimeErrors.push(msg.params.exceptionDetails?.exception?.description || msg.params.exceptionDetails?.text || "Runtime exception");
    } else if (msg.method === "Runtime.consoleAPICalled" && msg.params.type === "error") {
      const txt = (msg.params.args || []).map((a) => a.value ?? a.description ?? "").join(" ");
      if (!/fonts\.googleapis|fonts\.gstatic/i.test(txt)) runtimeErrors.push(txt);
    }
  });

  // A dead browser must fail the test, not hang it: reject in-flight calls when the socket closes or a call stalls.
  ws.addEventListener("close", () => { for (const { reject } of pending.values()) reject(new Error("Chrome connection closed")); pending.clear(); });
  const send = (method: string, params: Record<string, unknown> = {}) => new Promise<any>((resolve, reject) => {
    if (ws.readyState !== WebSocket.OPEN) { reject(new Error(`${method}: Chrome connection closed`)); return; }
    const id = ++seq;
    const timer = setTimeout(() => { pending.delete(id); reject(new Error(`${method}: no answer from Chrome in 30s`)); }, 30_000);
    pending.set(id, {
      resolve: (v) => { clearTimeout(timer); resolve(v); },
      reject: (e) => { clearTimeout(timer); reject(e); },
    });
    ws.send(JSON.stringify({ id, method, params }));
  });

  await send("Page.enable");
  await send("Runtime.enable");
  await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });

  const evalJs = async (expression) => {
    const res = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
    if (res.exceptionDetails) {
      throw new Error(res.exceptionDetails.exception?.description || res.exceptionDetails.text || "Eval failed");
    }
    return res.result?.value;
  };

  const stop = async () => {
    // Chrome often drops the socket before answering Browser.close, so never wait on the reply for long.
    await Promise.race([send("Browser.close").catch(() => {}), new Promise<void>((r) => setTimeout(r, 2000))]);
    try { ws.close(); } catch {}
    await kill();
  };

  return { send, evalJs, runtimeErrors, stop };
}

// The tool's error text, or null when the call succeeded.
async function mcpCallError(baseUrl: string, name: string, args: Record<string, any> = {}): Promise<string | null> {
  const res = await fetch(`${baseUrl}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", "accept": "application/json, text/event-stream" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }),
  });
  const raw = await res.text();
  const dataLine = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
  const body = dataLine ? JSON.parse(dataLine.slice(6)) : JSON.parse(raw);
  if (body.error) return body.error.message;
  return body.result?.isError ? body.result.content.map((c: any) => c.text).join("\n") : null;
}

async function mcpCall(baseUrl, name, args = {}) {
  const res = await fetch(`${baseUrl}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", "accept": "application/json, text/event-stream" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }),
  });
  const raw = await res.text();
  const dataLine = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
  const body = dataLine ? JSON.parse(dataLine.slice(6)) : JSON.parse(raw);
  if (body.error) throw new Error(body.error.message);
  return JSON.parse(body.result.content[0].text);
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

test("browser E2E: Light Precision UI, Command Palette (250+ layers), HUD, Context Bar, Dashboard & Viewports", { timeout: 180_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }

  // Register each cleanup as soon as its resource exists, so a failed browser start still stops the server.
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());

  const ab = await mcpCall(srv.baseUrl, "create_artboard", {
    name: "Studio Landing",
    width: 420,
    height: 1600,
    styles: { backgroundColor: "#ffffff" },
  });
  const items = Array.from({ length: 245 }, (_, i) => `<p data-name="Row ${i}" style="font-size:12px">Row ${i}</p>`).join("");
  await mcpCall(srv.baseUrl, "write_html", {
    parentId: ab.id,
    html: `<div data-name="Main Stack" style="display:flex; flex-direction:column; gap:4px; padding:16px">
      ${items}
      <button data-name="Deep Target Label" style="background-color:rgb(0, 0, 255); color:#ffffff; padding:8px 12px">Deep Action</button>
      <img data-name="Hero Image" src="data:image/png;base64,iVBORw0KGgo=" alt="Hero">
    </div>`,
  });
  const found = await mcpCall(srv.baseUrl, "find_nodes", { query: "Deep Target Label" });
  const deepId = found.nodes[0].id;
  await mcpCall(srv.baseUrl, "update_styles", {
    updates: [{ nodeIds: [deepId], styles: { borderRadius: 6 } }],
  });

  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await sleep(600);

  await cdp.evalJs(`new Promise((res, rej) => {
    const t = setTimeout(() => rej(new Error("SSE live timeout")), 6000);
    const tick = () => document.querySelector("#live.live") ? (clearTimeout(t), res(true)) : setTimeout(tick, 50);
    tick();
  })`);

  // 1. Light Precision CSS tokens + SVG logo favicon
  const theme = await cdp.evalJs(`(() => {
    const cs = getComputedStyle(document.documentElement);
    return {
      panel: cs.getPropertyValue("--panel").trim(),
      accent: cs.getPropertyValue("--accent").trim(),
      agent: cs.getPropertyValue("--agent").trim(),
      title: document.title,
      favicon: document.querySelector('link[rel="icon"]')?.getAttribute("href"),
      stage: cs.getPropertyValue("--stage").trim(),
      hasFavicon: Boolean(document.querySelector('link[rel="icon"]')),
      hudVisible: getComputedStyle(document.getElementById("stage-hud")).display !== "none"
    };
  })()`);
  assert.equal(theme.panel, "#ffffff");
  assert.equal(theme.accent, "#3b66f5", "selection blue is the focus accent");
  assert.equal(theme.agent, "#d96b43", "agent orange");
  assert.match(theme.title, /weft$/);
  assert.equal(theme.favicon, "/favicon.svg");
  assert.equal(theme.stage, "#f1f4f8");
  assert.equal(theme.hasFavicon, true);
  assert.equal(theme.hudVisible, true);

  // 2. Command Palette (⌘K): finds Deep Target Label beyond index 240 with breadcrumb & selects it
  await cdp.send("Input.dispatchKeyEvent", { type: "keyDown", key: "k", code: "KeyK", modifiers: 2 });
  await sleep(100);
  await cdp.evalJs(`(() => {
    const inp = document.getElementById("cmdk-input");
    inp.value = "Deep Target";
    inp.dispatchEvent(new Event("input", { bubbles: true }));
    return document.querySelectorAll("#cmdk-list .cmdk-item").length;
  })()`);
  const cmdkResult = await cdp.evalJs(`(() => {
    const item = document.querySelector("#cmdk-list .cmdk-item");
    if (!item) return null;
    const text = item.textContent;
    item.click();
    return text;
  })()`);
  assert.ok(cmdkResult && cmdkResult.includes("Deep Target Label"), `Expected Deep Target Label in CmdK, got: ${cmdkResult}`);
  assert.match(cmdkResult, /Studio Landing · button/);
  await sleep(250);

  // 3. Selection -> Context Bar, Right Inspector Header + Footer + Collapsed CSS JSON + Live MCP badge + RGB hex conversion
  const selCheck = await cdp.evalJs(`(() => {
    const ctx = document.getElementById("ctx-bar");
    const rh = document.getElementById("right-head");
    const foot = document.getElementById("inspector-foot");
    const cssJson = document.getElementById("css-json");
    const colorInput = document.querySelector('.swatch input[data-style="backgroundColor"]');
    const mcpBadge = rh.querySelector(".mcp-badge");
    return {
      ctxDisplay: getComputedStyle(ctx).display,
      ctxName: document.getElementById("ctx-name").textContent,
      ctxFlexHidden: document.getElementById("ctx-flex").hidden,
      rightKind: rh.querySelector(".right-id")?.dataset.kind,
      hasMcpBadge: Boolean(mcpBadge),
      footHidden: foot.hidden,
      cssJsonCollapsed: !cssJson,
      pickedHex: colorInput?.value
    };
  })()`);
  assert.equal(selCheck.ctxDisplay, "flex");
  assert.equal(selCheck.ctxName, "Deep Target Label");
  assert.equal(selCheck.ctxFlexHidden, false);
  assert.equal(selCheck.rightKind, "layer");
  assert.equal(selCheck.hasMcpBadge, true);
  assert.equal(selCheck.footHidden, true, "copy actions moved to the context bar and Export menu");
  assert.equal(selCheck.cssJsonCollapsed, true);
  assert.equal(selCheck.pickedHex, "#0000ff");

  // finish_working_on_nodes clears the MCP badge live in #right-head via SSE
  await mcpCall(srv.baseUrl, "finish_working_on_nodes", {});
  await sleep(150);
  assert.equal(await cdp.evalJs(`Boolean(document.querySelector("#right-head .mcp-badge"))`), false);

  // Expand Raw CSS JSON on click
  await cdp.evalJs(`document.querySelector('[data-action="toggle-css-json"]').click()`);
  assert.equal(await cdp.evalJs(`Boolean(document.getElementById("css-json"))`), true);

  // Select tall Studio Landing artboard and pan slightly off-top -> ctx-bar stays clamped visible
  await cdp.evalJs(`(() => {
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, bubbles: true }));
    const inp = document.getElementById("cmdk-input");
    inp.value = "Studio Landing Artboard";
    inp.dispatchEvent(new Event("input", { bubbles: true }));
    document.querySelector("#cmdk-list .cmdk-item")?.click();
  })()`);
  await sleep(150);
  const clampedCtx = await cdp.evalJs(`(() => {
    const st = document.getElementById("stage");
    st.dispatchEvent(new WheelEvent("wheel", { deltaY: 220, cancelable: true }));
    const ctx = document.getElementById("ctx-bar");
    const r = ctx.getBoundingClientRect();
    const sr = st.getBoundingClientRect();
    return {
      display: getComputedStyle(ctx).display,
      topRel: Math.round(r.top - sr.top),
      bottomRel: Math.round(sr.bottom - r.bottom),
    };
  })()`);
  assert.equal(clampedCtx.display, "flex");
  assert.ok(clampedCtx.topRel >= 47, `Expected ctx-bar top >= 48, got ${clampedCtx.topRel}`);

  // Selecting Hero Image via Cmd+K hides + Flex button & shows empty fill swatch
  await cdp.evalJs(`(() => {
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, bubbles: true }));
    const inp = document.getElementById("cmdk-input");
    inp.value = "Hero Image";
    inp.dispatchEvent(new Event("input", { bubbles: true }));
    document.querySelector("#cmdk-list .cmdk-item")?.click();
  })()`);
  await sleep(150);
  const imgCheck = await cdp.evalJs(`({
    ctxFlexHidden: document.getElementById("ctx-flex").hidden,
    emptySwatch: Boolean(document.querySelector('.swatch.empty input[data-style="backgroundColor"]'))
  })`);
  assert.equal(imgCheck.ctxFlexHidden, true);
  assert.equal(imgCheck.emptySwatch, true);

  // 4. Floating HUD: Snap toggle + Hide UI + Show UI
  await cdp.evalJs(`document.getElementById("snap-btn").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("snap-btn").classList.contains("snap-on")`), true);

  await cdp.evalJs(`document.getElementById("hud-hide-ui").click()`);
  await sleep(60);
  assert.deepEqual(await cdp.evalJs(`({
    hidden: document.getElementById("app").classList.contains("ui-hidden"),
    hudDisplay: getComputedStyle(document.getElementById("stage-hud")).display,
    hudToggle: document.getElementById("hud-hide-ui").textContent,
    showUiDisplay: getComputedStyle(document.getElementById("show-ui")).display
  })`), { hidden: true, hudDisplay: "flex", hudToggle: "Show UI", showUiDisplay: "flex" });

  await cdp.evalJs(`document.getElementById("show-ui").click()`);
  await sleep(60);
  assert.equal(await cdp.evalJs(`document.getElementById("app").classList.contains("ui-hidden")`), false);

  // 5. Layer filter Escape clears filter smoothly
  await cdp.evalJs(`(() => {
    const lf = document.getElementById("layer-filter");
    lf.focus();
    lf.value = "Deep Target";
    lf.dispatchEvent(new Event("input", { bubbles: true }));
  })()`);
  assert.equal(await cdp.evalJs(`document.querySelectorAll("#layers .row").length`), 1);
  await cdp.evalJs(`document.getElementById("layer-filter").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  assert.equal(await cdp.evalJs(`document.getElementById("layer-filter").value`), "");

  // 6. Responsive viewports: zero overflow + HUD inside #stage at 768, 1024, 1440px
  for (const [w, h] of [[768, 900], [1024, 768], [1440, 900]]) {
    await cdp.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: false });
    await sleep(120);
    const box = await cdp.evalJs(`(() => {
      const s = document.getElementById("stage").getBoundingClientRect();
      const hud = document.getElementById("stage-hud").getBoundingClientRect();
      const bar = document.getElementById("topbar").getBoundingClientRect();
      const tools = document.getElementById("rail").getBoundingClientRect();
      return {
        overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
        hudInside: hud.left >= s.left - 1 && hud.right <= s.right + 1,
        toolsInside: tools.left >= bar.left - 1 && tools.right <= bar.right + 1
      };
    })()`);
    assert.equal(box.overflow, false, `Horizontal overflow at ${w}x${h}`);
    assert.equal(box.hudInside, true, `HUD clipped at ${w}x${h}`);
    assert.equal(box.toolsInside, true, `Toolbar clipped at ${w}x${h}`);
  }

  // 7. Dashboard: Grid/List switch, Search + Escape clear, New project modal, Delete modal
  await cdp.evalJs(`document.getElementById("dash-btn").click()`);
  await sleep(150);
  assert.equal(await cdp.evalJs(`document.getElementById("dashboard").hidden`), false);
  await cdp.evalJs(`document.querySelector('[data-dash-view="list"]').click()`);
  assert.equal(await cdp.evalJs(`Boolean(document.querySelector("#dash-content .dash-list"))`), true);
  await cdp.evalJs(`document.querySelector('[data-dash-view="grid"]').click()`);
  assert.equal(await cdp.evalJs(`Boolean(document.querySelector("#dash-content .dash-grid"))`), true);

  await cdp.evalJs(`document.getElementById("dash-new").click()`);
  await cdp.evalJs(`(() => {
    const inp = document.getElementById("dash-modal-input");
    inp.value = "Second Light Project";
    document.getElementById("dash-modal-ok").click();
  })()`);
  await cdp.evalJs(`new Promise((res, rej) => {
    const t = setTimeout(() => rej(new Error("Project create timeout: " + document.getElementById("project-name").textContent)), 6000);
    const tick = () => document.getElementById("project-name").textContent === "Second Light Project" ? (clearTimeout(t), res(true)) : setTimeout(tick, 40);
    tick();
  })`);
  assert.equal(await cdp.evalJs(`document.getElementById("project-name").textContent`), "Second Light Project");

  await cdp.evalJs(`document.getElementById("dash-btn").click()`);
  await sleep(150);
  const bgStyle = await cdp.evalJs(`(() => {
    const ds = document.getElementById("dash-search");
    ds.value = "Second";
    ds.dispatchEvent(new Event("input", { bubbles: true }));
    const cards = document.querySelectorAll(".dash-card");
    const thumbBg = cards[0]?.querySelector(".dash-thumb")?.style.background;
    ds.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    return { countWhileFiltered: cards.length, clearedValue: ds.value, thumbBg };
  })()`);
  assert.equal(bgStyle.countWhileFiltered, 1);
  assert.equal(bgStyle.clearedValue, "");
  assert.match(bgStyle.thumbBg, /238,\s*242,\s*246|#eef2f6/i);

  // Delete Second Light Project via Dashboard actions menu + confirmation modal
  await cdp.evalJs(`(() => {
    const activeCard = document.querySelector(".dash-card.active [data-dash-menu]");
    activeCard.click();
    document.querySelector('#dash-menu [data-dact="delete"]').click();
    document.getElementById("dash-modal-ok").click();
  })()`);
  await cdp.evalJs(`new Promise((res, rej) => {
    const t = setTimeout(() => rej(new Error("Project delete timeout")), 6000);
    const tick = () => document.querySelectorAll(".dash-card").length === 1 ? (clearTimeout(t), res(true)) : setTimeout(tick, 40);
    tick();
  })`);
  assert.equal(await cdp.evalJs(`document.querySelectorAll(".dash-card").length`), 1);

  assert.deepEqual(cdp.runtimeErrors, [], `Unexpected browser console/runtime errors: ${cdp.runtimeErrors.join(" | ")}`);
});

test("browser: edits arrive as patches and only changed canvas elements are rebuilt", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };

  const ab = await mcpCall(srv.baseUrl, "create_artboard", { name: "Patch board", width: 400, height: 900 });
  await mcpCall(srv.baseUrl, "write_html", {
    parentId: ab.id,
    html: `<div data-name="List" style="display:flex;flex-direction:column;gap:4px">${Array.from({ length: 40 }, (_, i) => `<p data-name="Item ${i}">Item ${i}</p>`).join("")}</div>`,
  });
  const list = (await mcpCall(srv.baseUrl, "find_nodes", { query: "List" })).nodes.find((n) => n.name === "List").id;
  const items = (await rest("GET", "/api/state")).nodes[list].children;

  await cdp.send("Page.navigate", { url: srv.baseUrl });
  // Patches update S at once and render on the next animation frame, so a wait also lets that frame paint.
  const painted = () => cdp.evalJs("new Promise((r) => requestAnimationFrame(() => setTimeout(() => r(true))))");
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await painted(); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  await waitFor(`document.querySelectorAll('#world [data-node-id]').length >= 42 && document.querySelector("#live.live")`, "canvas + live");

  // Tag every canvas element so we can tell reused elements from rebuilt ones.
  const tag = () => cdp.evalJs(`(() => { let i = 0; for (const el of document.querySelectorAll('#world [data-node-id]')) el.__probe = ++i; return i; })()`);
  const kept = (ids) => cdp.evalJs(`${JSON.stringify(ids)}.map((id) => Boolean(document.querySelector('#world [data-node-id="' + id + '"]')?.__probe))`);
  const text = (id) => cdp.evalJs(`document.querySelector('#world [data-node-id="${id}"]')?.textContent ?? null`);
  const version = () => cdp.evalJs("S.version");

  // A style edit: only that element is rebuilt; its siblings and ancestors stay the same DOM objects.
  await tag();
  let v = await version();
  await mcpCall(srv.baseUrl, "update_styles", { updates: [{ nodeIds: [items[3]], styles: { color: "rgb(255, 0, 0)" } }] });
  await waitFor(`S.version > ${v}`, "style patch");
  await waitFor(`getComputedStyle(document.querySelector('#world [data-node-id="${items[3]}"]')).color === "rgb(255, 0, 0)"`, "new color");
  assert.deepEqual(await kept([ab.id, list, items[0], items[4], items[39]]), [true, true, true, true, true]);
  assert.deepEqual(await kept([items[3]]), [false], "the edited element was rebuilt");

  // Text edit, delete and reorder.
  await tag();
  v = await version();
  await mcpCall(srv.baseUrl, "set_text_content", { updates: [{ nodeId: items[5], text: "Changed" }] });
  await mcpCall(srv.baseUrl, "delete_nodes", { nodeIds: [items[6]] });
  await rest("PATCH", `/api/nodes/${items[39]}`, { parentId: list, index: 0 });
  await waitFor(`S.version >= ${v + 3}`, "three patches");
  assert.equal(await text(items[5]), "Changed");
  assert.equal(await text(items[6]), null, "deleted element is gone");
  assert.equal(await cdp.evalJs(`document.querySelector('#world [data-node-id="${list}"]').firstElementChild.dataset.nodeId`), items[39]);
  assert.deepEqual(await kept([items[0], items[10], items[39]]), [true, true, true], "moved and untouched elements are reused");

  // Undo and redo patch too.
  v = await version();
  await rest("POST", "/api/undo");
  await rest("POST", "/api/undo");
  await waitFor(`S.version >= ${v + 2}`, "undo patches");
  assert.equal(await text(items[6]), "Item 6", "undo brings the deleted element back");
  assert.equal(await cdp.evalJs(`document.querySelector('#world [data-node-id="${list}"]').firstElementChild.dataset.nodeId`), items[0]);
  await rest("POST", "/api/redo");
  await waitFor(`S.version >= ${v + 3}`, "redo patch");
  assert.equal(await text(items[6]), null);

  // A tab that missed a step reloads the whole document and ends up identical to the server.
  await cdp.evalJs("S.version -= 5");
  await mcpCall(srv.baseUrl, "rename_nodes", { updates: [{ nodeId: items[7], name: "Renamed" }] });
  const server = await rest("GET", "/api/state");
  await waitFor(`S.version === ${server.version}`, "resync");
  assert.equal(await cdp.evalJs("JSON.stringify(S.nodes)"), JSON.stringify(server.nodes));
  assert.equal(await cdp.evalJs("document.querySelectorAll('#world [data-node-id]').length"), Object.keys(server.nodes).length - server.pages.length);
});

test("browser: History panel (Svelte) shows steps, saves and restores checkpoints, filters, keeps git drafts", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const click = (sel) => cdp.evalJs(`document.querySelector(${JSON.stringify(sel)}).click()`);
  const type = (sel, value) => cdp.evalJs(`(() => { const el = document.querySelector(${JSON.stringify(sel)}); el.value = ${JSON.stringify(value)}; el.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  const key = (sel, k) => cdp.evalJs(`document.querySelector(${JSON.stringify(sel)}).dispatchEvent(new KeyboardEvent("keydown", { key: ${JSON.stringify(k)}, bubbles: true, cancelable: true }))`);
  const count = (sel) => cdp.evalJs(`document.querySelectorAll(${JSON.stringify(sel)}).length`);

  const s0 = await rest("GET", "/api/state");
  const board = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board" });
  await rest("PATCH", `/api/nodes/${board.id}`, { name: "Board 2" });
  await mcpCall(srv.baseUrl, "rename_nodes", { updates: [{ nodeId: board.id, name: "Agent board" }] });

  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && document.querySelector('#right-tabs [data-tab="history"]')`, "app");
  await click('#right-tabs [data-tab="history"]');
  await waitFor(`!document.querySelector("#history-panel").hidden && document.querySelectorAll("#history-panel .hist-step").length === 3`, "three steps");
  // Steps are grouped into runs by author; the newest step is the agent's, current, and its run is headed by the agent's name.
  const agentName = (await rest("GET", "/api/history")).entries.at(-1).agentName;
  assert.ok(agentName, "agent steps carry the agent's name");
  const agentColor = (await rest("GET", "/api/history")).entries.at(-1).agentColor;
  assert.match(agentColor, /^#[0-9a-f]{6}$/i, "and the agent's colour");
  assert.equal(await cdp.evalJs(`document.querySelector("#history-panel .hist-run.agent").style.getPropertyValue("--who")`), agentColor, "the run is drawn in that colour");
  assert.equal(await cdp.evalJs(`document.querySelector("#history-panel .hist-step.cur").closest(".hist-run").classList.contains("agent")`), true, "newest (agent) step is current");
  assert.equal(await cdp.evalJs(`document.querySelector("#history-panel .hist-run.agent .hist-who").textContent`), agentName);
  assert.equal(await cdp.evalJs(`document.querySelector("#history-panel .hist-step.cur .hist-now")?.textContent`), "Now");
  assert.equal(await cdp.evalJs(`document.querySelector("#history-panel .hist-step.cur .hist-lbl").textContent`), "RenamedAgent board", "steps say what they did");
  assert.equal(await count("#history-panel .hist-run"), 2, "your two steps form one run");
  assert.equal(await cdp.evalJs(`document.querySelector(".hist-count").textContent`), "3 / 60");

  // Jump back by clicking the oldest step; the server moves and the panel follows.
  await click('#history-panel .hist-step[data-index="0"]');
  await waitFor(`document.querySelector(".hist-count").textContent === "1 / 60"`, "jump");
  assert.equal((await rest("GET", "/api/history")).cursor, 0);
  assert.equal(await count("#history-panel .hist-step.undone"), 2);
  await rest("POST", "/api/history/jump", { index: 2 });
  await waitFor(`document.querySelector(".hist-count").textContent === "3 / 60"`, "jump forward");

  // Save a checkpoint: the name field appears focused with a default, Enter saves.
  await click('[data-hist="cp-new"]');
  await waitFor(`document.activeElement?.id === "cp-name" && /^Checkpoint /.test(document.activeElement.value)`, "name field focused");
  await type("#cp-name", "Before experiment");
  await key("#cp-name", "Enter");
  await waitFor(`[...document.querySelectorAll(".hist-cps .cp-name")].some((e) => e.textContent === "Before experiment")`, "checkpoint listed");
  const cp = (await rest("GET", "/api/checkpoints")).find((c) => c.name === "Before experiment");
  assert.ok(cp, "saved on the server");
  // Escape cancels naming without saving.
  await click('[data-hist="cp-new"]');
  await waitFor(`document.activeElement?.id === "cp-name"`, "name field again");
  await key("#cp-name", "Escape");
  await waitFor(`!document.querySelector("#cp-name")`, "naming cancelled");

  // Restore it after a change.
  await rest("PATCH", `/api/nodes/${board.id}`, { name: "Changed" });
  await click(`[data-hist="cp-restore"][data-id="${cp.id}"]`);
  for (let i = 0; i < 100 && (await rest("GET", "/api/state")).nodes[board.id].name !== "Agent board"; i++) await sleep(50);
  assert.equal((await rest("GET", "/api/state")).nodes[board.id].name, "Agent board");

  // Filter chips: one per author; the agent's chip shows only its steps, All shows everything again.
  const steps = await count("#history-panel .hist-step");
  await click('[data-hist="filter"][data-f="agent"]');
  await waitFor(`[...document.querySelectorAll("#history-panel .hist-run")].every((r) => r.classList.contains("agent"))`, "agent filter");
  assert.ok((await count("#history-panel .hist-step")) < steps);
  await click('[data-hist="filter"][data-f="all"]');
  await waitFor(`document.querySelectorAll("#history-panel .hist-step").length === ${steps}`, "filter reset");

  // Git form: what you type survives live updates; Escape closes it.
  await click('[data-hist="git-edit"]');
  await waitFor(`document.activeElement?.id === "git-url"`, "git form focused");
  await type("#git-url", "https://github.com/you/design.git");
  await type("#git-token", "secret-token");
  await rest("PATCH", `/api/nodes/${board.id}`, { name: "Live update" }); // sends a history event
  await waitFor(`document.querySelector(".hist-count").textContent.startsWith("${steps + 1} ")`, "history event arrived");
  assert.equal(await cdp.evalJs(`document.querySelector("#git-url").value`), "https://github.com/you/design.git");
  assert.equal(await cdp.evalJs(`document.querySelector("#git-token").value`), "secret-token");
  await key("#git-token", "Escape");
  await waitFor(`!document.querySelector(".git-form") && document.querySelector('[data-hist="git-edit"]')`, "git form closed");

  // Undo last agent run is enabled while an agent step is in effect, and undoes back to before it.
  assert.equal(await cdp.evalJs(`document.querySelector('[data-hist="undo-agent"]').disabled`), false);
  await click('[data-hist="undo-agent"]');
  await waitFor(`document.querySelector('[data-hist="undo-agent"]').disabled`, "agent run undone");
  assert.equal((await rest("GET", "/api/history")).cursor, 1);
});

test("browser: command palette (Svelte): arrows wrap, count, empty state, Esc button, reopen resets, click runs", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const s0 = await rest("GET", "/api/state");
  const board = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board" });
  const a = await rest("POST", "/api/nodes", { parentId: board.id, tag: "p", name: "Alpha", text: "a" });
  const b = await rest("POST", "/api/nodes", { parentId: board.id, tag: "p", name: "Beta", text: "b" });

  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && S?.nodes?.[${JSON.stringify(a.id)}]`, "app");

  // Palette: open, filter, arrows wrap, count, Esc button.
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, bubbles: true }))`);
  await waitFor(`!document.getElementById("cmdk").hidden && document.activeElement?.id === "cmdk-input"`, "palette open + focused");
  await cdp.evalJs(`(() => { const i = document.getElementById("cmdk-input"); i.value = "alpha"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  const n = await cdp.evalJs(`document.querySelectorAll("#cmdk-list .cmdk-item").length`);
  assert.ok(n >= 1);
  assert.equal(await cdp.evalJs(`document.getElementById("cmdk-count").textContent`), `${n} ${n === 1 ? "result" : "results"}`);
  const keyIn = (k) => cdp.evalJs(`document.getElementById("cmdk-input").dispatchEvent(new KeyboardEvent("keydown", { key: "${k}", bubbles: true, cancelable: true }))`);
  await keyIn("ArrowUp");
  assert.equal(await cdp.evalJs(`document.querySelector(".cmdk-item.on")?.dataset.cmdkIdx`), String(n - 1), "ArrowUp from the top wraps to the last");
  await keyIn("ArrowDown");
  assert.equal(await cdp.evalJs(`document.querySelector(".cmdk-item.on")?.dataset.cmdkIdx`), "0", "ArrowDown from the last wraps to the first");
  await cdp.evalJs(`(() => { const i = document.getElementById("cmdk-input"); i.value = "zzzz nothing"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  assert.equal(await cdp.evalJs(`document.querySelector("#cmdk-list .cmdk-empty")?.textContent`), "No matching commands or layers.");
  await cdp.evalJs(`document.getElementById("cmdk-esc").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("cmdk").hidden`), true);
  // Reopening starts from an empty query; clicking a layer result selects it.
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, bubbles: true }))`);
  assert.equal(await cdp.evalJs(`document.getElementById("cmdk-input").value`), "");
  await cdp.evalJs(`(() => { const i = document.getElementById("cmdk-input"); i.value = "beta"; i.dispatchEvent(new Event("input", { bubbles: true })); [...document.querySelectorAll("#cmdk-list .cmdk-item")].find((x) => x.querySelector(".cmdk-label").textContent === "Beta").click(); })()`);
  await waitFor(`sel === ${JSON.stringify(b.id)} && document.getElementById("cmdk").hidden`, "clicked result selects the layer");
});

test("browser: Comments panel (Svelte): open/resolved tabs, rows open threads, live updates", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const s0 = await rest("GET", "/api/state");
  const board = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board" });
  const a = await rest("POST", "/api/nodes", { parentId: board.id, tag: "p", name: "Alpha", text: "a" });
  const b = await rest("POST", "/api/nodes", { parentId: board.id, tag: "p", name: "Beta", text: "b" });
  const ca = await rest("POST", "/api/comments", { nodeId: a.id, text: "Fix alpha" });
  const cb = await rest("POST", "/api/comments", { nodeId: b.id, text: "Beta is fine" });
  await rest("PATCH", `/api/comments/${cb.id}`, { status: "resolved" });
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && S?.nodes?.[${JSON.stringify(a.id)}]`, "app");

  // Open / resolved tabs with counts; a row opens its thread.
  await cdp.evalJs(`document.querySelector('#right-tabs [data-tab="comments"]').click()`);
  await waitFor(`document.querySelectorAll("#comments-panel .cmt-row").length === 1`, "one open comment");
  assert.equal(await cdp.evalJs(`document.querySelector('#comments-panel [data-cf="open"]').textContent`), "Open1");
  assert.equal(await cdp.evalJs(`document.querySelector('#comments-panel [data-cf="resolved"]').textContent`), "Resolved1");
  assert.equal(await cdp.evalJs(`document.querySelector("#comments-panel .cmt-row strong").textContent`), "Alpha");
  await cdp.evalJs(`document.querySelector('#comments-panel [data-cf="resolved"]').click()`);
  assert.equal(await cdp.evalJs(`document.querySelector("#comments-panel .cmt-row strong").textContent`), "Beta");
  assert.ok(await cdp.evalJs(`Boolean(document.querySelector("#comments-panel .cmt-row .cmt-pin.resolved svg"))`), "resolved pin shows a check");
  await cdp.evalJs(`document.querySelector('#comments-panel [data-cf="open"]').click()`);
  await cdp.evalJs(`document.querySelector('#comments-panel .cmt-row[data-open-cmt="${ca.id}"]').click()`);
  await waitFor(`!document.getElementById("comment-thread").hidden && document.querySelector("#comment-thread .ct-text")?.textContent === "Fix alpha"`, "thread opened");
  // A new comment from elsewhere shows up live.
  const cc = await rest("POST", "/api/comments", { nodeId: b.id, text: "Another" });
  await waitFor(`document.querySelector('#comments-panel [data-cf="open"]').textContent === "Open2"`, "live update");
  // An agent's reply shows under your note with the agent's name, drawn in its colour.
  const cd = await rest("POST", "/api/comments", { nodeId: board.id, text: "Tighten the board" });
  await mcpCall(srv.baseUrl, "reply_to_comment", { id: cd.id, text: "Done, tightened it." });
  const reply = (await rest("GET", "/api/comments")).find((c) => c.id === cd.id).messages.at(-1);
  assert.match(reply.color, /^#[0-9a-f]{6}$/i, "the reply records the agent's colour");
  const row = `document.querySelector('#comments-panel .cmt-row[data-open-cmt="${cd.id}"]')`;
  await waitFor(`${row}?.querySelector(".cmt-msg.reply.agent .cmt-reply-who")?.textContent === ${JSON.stringify(reply.author)}`, "agent reply in the row");
  assert.equal(await cdp.evalJs(`${row}.querySelector(".cmt-st").textContent`), "Replied");
  assert.equal(await cdp.evalJs(`${row}.querySelector(".cmt-row-prev").textContent`), "Tighten the board", "your note stays on top");
  assert.equal(await cdp.evalJs(`${row}.style.getPropertyValue("--who")`), reply.color);

  // Thread popover (comments/CommentThread.svelte): the More menu opens and closes on a click elsewhere in it.
  const q = (s) => `document.querySelector('#comment-thread ${s}')`;
  await cdp.evalJs(`${q('[data-ct="more-toggle"]')}.click()`);
  assert.equal(await cdp.evalJs(`${q("#ct-more-menu")}.hidden`), false);
  assert.equal(await cdp.evalJs(`${q('[data-ct="more-toggle"]')}.getAttribute("aria-expanded")`), "true");
  await cdp.evalJs(`${q(".ct-msgs")}.click()`);
  assert.equal(await cdp.evalJs(`${q("#ct-more-menu")}.hidden`), true, "click elsewhere closes the menu");
  // A draft and the visibility toggle survive live updates to the same thread, and reset for another thread.
  const typeDraft = (v) => cdp.evalJs(`(() => { const ta = document.getElementById("ct-input"); ta.value = ${JSON.stringify(v)}; ta.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await typeDraft("half-written");
  await cdp.evalJs(`document.getElementById("ct-vis").click()`);
  await mcpCall(srv.baseUrl, "reply_to_comment", { id: ca.id, text: "On it" });
  await waitFor(`document.querySelectorAll("#comment-thread .ct-msg").length === 2`, "reply arrives");
  assert.equal(await cdp.evalJs(`document.getElementById("ct-input").value`), "half-written");
  assert.equal(await cdp.evalJs(`document.getElementById("ct-vis").classList.contains("on")`), false);
  await cdp.evalJs(`document.querySelector('#comment-pins [data-pin-id="${cc.id}"]').click()`);
  await waitFor(`document.querySelector("#comment-thread .ct-text")?.textContent === "Another"`, "other thread");
  assert.equal(await cdp.evalJs(`document.getElementById("ct-input").value`), "", "fresh composer for another thread");
  assert.equal(await cdp.evalJs(`document.getElementById("ct-vis").classList.contains("on")`), true);
  assert.ok(await cdp.evalJs(`document.querySelector('#comment-pins [data-pin-id="${cc.id}"]').classList.contains("sel")`), "its pin is highlighted");
  // Ctrl+Enter replies and clears; Escape closes.
  await typeDraft("Thanks");
  await cdp.evalJs(`document.getElementById("ct-input").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }))`);
  await waitFor(`document.querySelectorAll("#comment-thread .ct-msg").length === 2 && document.getElementById("ct-input").value === ""`, "reply sent");
  assert.equal((await rest("GET", "/api/comments")).find((c) => c.id === cc.id).messages[1].text, "Thanks");
  await cdp.evalJs(`document.getElementById("ct-input").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  await waitFor(`document.getElementById("comment-thread").hidden && !document.querySelector("#comment-thread .ct-head")`, "closed");
});

test("browser: Layers panel (Svelte): rename cancel / live updates / artboard label, hover box, refused drops", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const s0 = await rest("GET", "/api/state");
  const board = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board", styles: { width: "300px", height: "200px" } });
  const card = await rest("POST", "/api/nodes", { parentId: board.id, tag: "div", name: "Card" });
  const img = await rest("POST", "/api/nodes", { parentId: board.id, tag: "img", name: "Photo", attrs: { src: "data:image/png;base64,iVBORw0KGgo=" } });
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  const row = (id) => `document.querySelector('#layers .row[data-id="${id}"]')`;
  await waitFor(`document.querySelector("#live.live") && ${row(board.id)}`, "tree");
  await cdp.evalJs(`${row(board.id)}.querySelector("[data-twist]").click()`); // new artboards start collapsed
  await waitFor(`${row(card.id)} && ${row(img.id)}`, "board expanded");
  const keyIn = (k) => cdp.evalJs(`document.querySelector("#layers .row input").dispatchEvent(new KeyboardEvent("keydown", { key: "${k}", bubbles: true }))`);

  // Double-click → rename box; a live update meanwhile keeps it and what was typed; Escape cancels.
  await cdp.evalJs(`${row(card.id)}.querySelector(".nm").dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  await waitFor(`document.activeElement === document.querySelector('#layers .row[data-id="${card.id}"] input')`, "rename input focused");
  await cdp.evalJs(`(() => { const i = document.querySelector("#layers .row input"); i.value = "Half typed"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await rest("PATCH", `/api/nodes/${board.id}`, { name: "Board (edited elsewhere)" });
  await waitFor(`${row(board.id)}.querySelector(".nm").textContent === "Board (edited elsewhere)"`, "live update arrived");
  assert.equal(await cdp.evalJs(`document.querySelector("#layers .row input")?.value`), "Half typed", "rename survives live updates");
  await keyIn("Escape");
  await waitFor(`!document.querySelector("#layers .row input")`, "rename closed");
  assert.equal(await cdp.evalJs(`${row(card.id)}.querySelector(".nm").textContent`), "Card");
  assert.equal((await rest("GET", "/api/state")).nodes[card.id].name, "Card", "Escape doesn't save");

  // Double-clicking an artboard's label on the canvas renames it in the tree.
  await cdp.evalJs(`document.querySelector('#labels .ab-label[data-id="${board.id}"]').dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  await waitFor(`document.activeElement === document.querySelector('#layers .row[data-id="${board.id}"] input')`, "artboard rename");
  await cdp.evalJs(`(() => { const i = document.querySelector("#layers .row input"); i.value = "Renamed board"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await keyIn("Enter");
  for (let i = 0; i < 100 && (await rest("GET", "/api/state")).nodes[board.id].name !== "Renamed board"; i++) await sleep(50);
  assert.equal((await rest("GET", "/api/state")).nodes[board.id].name, "Renamed board");

  // Hovering a row shows the canvas hover box; leaving the tree hides it.
  await cdp.evalJs(`${row(card.id)}.dispatchEvent(new PointerEvent("pointerover", { bubbles: true }))`);
  assert.equal(await cdp.evalJs("hoverId"), card.id);
  assert.equal(await cdp.evalJs(`getComputedStyle(document.getElementById("hover-box")).display`), "block");
  await cdp.evalJs(`document.getElementById("layers").dispatchEvent(new PointerEvent("pointerleave"))`);
  assert.equal(await cdp.evalJs("hoverId"), null);

  // Dropping into an <img> is refused with a toast; nothing moves.
  await cdp.evalJs(`(() => {
    const from = ${row(card.id)}, to = ${row(img.id)};
    const r = to.getBoundingClientRect(), dt = new DataTransfer(), y = r.top + r.height * 0.5;
    from.dispatchEvent(new DragEvent("dragstart", { bubbles: true, dataTransfer: dt }));
    to.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: dt, clientY: y }));
    to.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt, clientY: y }));
  })()`);
  await sleep(300);
  assert.equal((await rest("GET", "/api/state")).nodes[card.id].parentId, board.id, "card stays in the board");
  assert.equal(await cdp.evalJs(`document.querySelectorAll("#layers .drop-before, #layers .drop-after, #layers .drop-inside").length`), 0, "drop highlight cleared");

  // An agent's edit shows up live, with its MCP badge while it works.
  await mcpCall(srv.baseUrl, "write_html", { parentId: card.id, html: `<p data-name="From agent">Hi</p>` });
  await waitFor(`!${row(card.id)}.querySelector(".tw").classList.contains("none")`, "card gains an expand arrow");
  await cdp.evalJs(`${row(card.id)}.querySelector("[data-twist]").click()`);
  await waitFor(`[...document.querySelectorAll("#layers .row .nm")].some((n) => n.textContent === "From agent")`, "agent layer in tree");
});

test("browser: Inspector (Svelte): updates held while typing, Escape cancels, Enter/arrows commit, fresh fields per layer", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const node = async (id) => (await rest("GET", "/api/state")).nodes[id];
  await rest("PATCH", "/api/root-css", { classes: { card: { padding: "8px" }, muted: { color: "#777" } } });
  const s0 = await rest("GET", "/api/state");
  const board = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board", styles: { width: "300px", height: "200px" } });
  const a = await rest("POST", "/api/nodes", { parentId: board.id, tag: "div", name: "A", styles: { width: "100px" } });
  const b = await rest("POST", "/api/nodes", { parentId: board.id, tag: "div", name: "B", styles: { width: "50px" } });
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && S?.nodes?.[${JSON.stringify(a.id)}]`, "app");
  await cdp.evalJs(`select(${JSON.stringify(a.id)})`);
  const W = `document.querySelector('#inspector input[data-style="width"]')`;
  await waitFor(`${W}?.value === "100"`, "A's width shown");
  // Real typing (CDP insertText), so the browser fires "change" when the field is left, as for a person.
  const typeW = async (v) => {
    await cdp.evalJs(`(() => { const i = ${W}; i.focus(); i.select(); })()`);
    await cdp.send("Input.insertText", { text: v });
  };
  const keyW = (k, extra = {}) => cdp.evalJs(`${W}.dispatchEvent(new KeyboardEvent("keydown", { key: "${k}", bubbles: true, cancelable: true, ...${JSON.stringify(extra)} }))`);

  // Typing is not overwritten by a live update; the update shows once the field is left.
  await typeW("120");
  await rest("PATCH", `/api/nodes/${a.id}`, { name: "A (renamed elsewhere)" });
  await waitFor(`S.nodes[${JSON.stringify(a.id)}].name === "A (renamed elsewhere)"`, "update arrived");
  assert.equal(await cdp.evalJs(`${W}.value`), "120", "typed value kept while editing");
  assert.equal(await cdp.evalJs(`document.querySelector('#inspector input[data-field="name"]').value`), "A", "held back while a field is focused");

  // Escape discards what was typed and shows the saved values, including the held-back update.
  await keyW("Escape");
  await waitFor(`document.querySelector('#inspector input[data-field="name"]').value === "A (renamed elsewhere)"`, "held-back update shown");
  await waitFor(`${W}.value === "100"`, "field shows the saved value again");
  await sleep(300);
  assert.equal((await node(a.id)).styles.width, "100px", "Escape doesn't save");

  // Enter commits; arrow keys step (Shift = 10).
  await typeW("140");
  await keyW("Enter");
  for (let i = 0; i < 100 && (await node(a.id)).styles.width !== "140px"; i++) await sleep(50);
  assert.equal((await node(a.id)).styles.width, "140px");
  await cdp.evalJs(`${W}.focus()`);
  await keyW("ArrowUp", { shiftKey: true });
  for (let i = 0; i < 100 && (await node(a.id)).styles.width !== "150px"; i++) await sleep(50);
  assert.equal((await node(a.id)).styles.width, "150px");
  await cdp.evalJs(`${W}.blur()`);

  // Another layer gets its own fields; edits from elsewhere update the open layer in place.
  await cdp.evalJs(`select(${JSON.stringify(b.id)})`);
  await waitFor(`${W}.value === "50"`, "B's width");
  await rest("PATCH", `/api/nodes/${b.id}`, { styles: { width: 75 } });
  await waitFor(`${W}.value === "75"`, "live update in place");

  // Adding a shared class from the picker applies it and resets the picker.
  await cdp.evalJs(`(() => { const s = document.querySelector('#inspector select[data-class-add]'); s.value = "card"; s.dispatchEvent(new Event("change", { bubbles: true })); })()`);
  await waitFor(`[...document.querySelectorAll("#inspector .class-chip")].some((c) => c.textContent.startsWith(".card"))`, "class chip");
  assert.deepEqual((await node(b.id)).classes, ["card"]);
  assert.equal(await cdp.evalJs(`document.querySelector('#inspector select[data-class-add]').value`), "", "picker reset");
  assert.deepEqual(await cdp.evalJs(`[...document.querySelectorAll('#inspector select[data-class-add] option')].map((o) => o.value)`), ["", "muted"]);

  // Nothing selected: the page settings, with the root CSS text.
  await cdp.evalJs("select(null)");
  await waitFor(`document.getElementById("root-css")?.value.includes(".card")`, "page panel with root CSS");
});

test("browser: pages list (Svelte): rename survives live updates, Escape cancels, click switches page", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const s0 = await rest("GET", "/api/state");
  const p2 = await rest("POST", "/api/pages", { name: "Second" });
  await rest("POST", `/api/pages/${s0.rootId}/open`);
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelectorAll("#pages .page-row").length === 2`, "page rows");
  const row = (id) => `document.querySelector('#pages .page-row[data-page="${id}"]')`;
  assert.equal(await cdp.evalJs(`${row(s0.rootId)}.classList.contains("cur")`), true);

  // Rename: the box keeps what was typed through a live update; Escape cancels.
  await cdp.evalJs(`${row(p2.id)}.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  await waitFor(`document.activeElement === document.querySelector("#pages input")`, "rename box");
  await cdp.evalJs(`(() => { const i = document.querySelector("#pages input"); i.value = "Half"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await rest("POST", "/api/pages", { name: "Third" });
  await waitFor(`document.querySelectorAll("#pages .page-row").length === 3`, "live update");
  assert.equal(await cdp.evalJs(`document.querySelector("#pages input").value`), "Half");
  await cdp.evalJs(`document.querySelector("#pages input").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  await waitFor(`!document.querySelector("#pages input") && ${row(p2.id)}.querySelector(".nm").textContent === "Second"`, "cancelled");
  assert.equal((await rest("GET", "/api/state")).nodes[p2.id].name, "Second");
  // Clicking a row switches page.
  await cdp.evalJs(`${row(p2.id)}.click()`);
  await waitFor(`${row(p2.id)}.classList.contains("cur")`, "switched page");
});

test("browser: project menu (Svelte): forms, Cancel / Escape back to the list, live list, outside click closes", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && document.getElementById("project-name").textContent`, "app");
  // Project menu: rename form, Cancel / Escape back to the list; the list updates live, and an open form survives it.
  await cdp.evalJs(`document.getElementById("project-btn").click()`);
  await waitFor(`!document.getElementById("project-menu").hidden && document.querySelector('#project-menu [data-act="rename"]')`, "menu open");
  await cdp.evalJs(`document.querySelector('#project-menu [data-act="rename"]').click()`);
  await waitFor(`document.activeElement?.id === "menu-input"`, "rename form");
  await cdp.evalJs(`document.querySelector("#project-menu [data-cancel]").click()`);
  await waitFor(`document.querySelector('#project-menu [data-act="rename"]')`, "back to the list");
  await rest("POST", "/api/projects", { name: "Made elsewhere" });
  await waitFor(`[...document.querySelectorAll("#project-menu .pn")].some((e) => e.textContent === "Made elsewhere")`, "list updates live");
  await cdp.evalJs(`document.querySelector('#project-menu [data-act="new"]').click()`);
  await waitFor(`document.activeElement?.id === "menu-input"`, "new form");
  await cdp.evalJs(`(() => { const i = document.getElementById("menu-input"); i.value = "Typed name"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await rest("POST", "/api/projects", { name: "Another" });
  await sleep(300);
  assert.equal(await cdp.evalJs(`document.getElementById("menu-input")?.value`), "Typed name", "form survives live updates");
  await cdp.evalJs(`document.getElementById("menu-input").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  await waitFor(`!document.getElementById("menu-input") && !document.getElementById("project-menu").hidden`, "Escape returns to the list, menu stays open");
  // Clicking outside closes it.
  await cdp.evalJs(`document.getElementById("stage").dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))`);
  assert.equal(await cdp.evalJs(`document.getElementById("project-menu").hidden`), true);
});

test("browser: dashboard (Svelte): thumbnails kept across unrelated updates, activity filter, clear search, new-project card", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const a = await rest("GET", "/api/state");
  // Edit A first: an untouched startup project is a placeholder that the next new project replaces.
  await rest("POST", "/api/nodes", { parentId: a.rootId, tag: "div", name: "Board", styles: { width: "300px", height: "200px" } });
  const other = await rest("POST", "/api/projects", { name: "Other" });
  await rest("POST", `/api/projects/${a.id}/open`);
  await cdp.send("Page.navigate", { url: `${srv.baseUrl}/#dashboard` });
  const card = (id) => `document.querySelector('#dash-content [data-pid="${id}"]')`;
  await waitFor(`${card(a.id)}?.querySelector(".dash-thumb-world")?.children.length > 0`, "A's thumbnail drawn");

  // An update to another project leaves A's drawn thumbnail alone.
  await cdp.evalJs(`${card(a.id)}.querySelector(".dash-thumb-world").firstElementChild.__probe = 1`);
  await rest("PATCH", `/api/projects/${other.id}`, { name: "Other renamed" });
  await waitFor(`${card(other.id)}?.querySelector(".dash-name").textContent === "Other renamed"`, "rename shown");
  assert.equal(await cdp.evalJs(`${card(a.id)}.querySelector(".dash-thumb-world").firstElementChild.__probe`), 1, "thumbnail not redrawn");

  // Activity filter.
  await waitFor(`document.querySelectorAll("#dash-activity .dash-act-row").length === 1`, "one session (from You)");
  await cdp.evalJs(`document.querySelector('#dash-activity [data-act-filter="agent"]').click()`);
  await waitFor(`document.querySelector("#dash-activity .dash-act-empty")`, "agent filter: none");
  await cdp.evalJs(`document.querySelector('#dash-activity [data-act-filter="you"]').click()`);
  await waitFor(`document.querySelectorAll("#dash-activity .dash-act-row").length === 1`, "you filter");

  // Search with no match → empty state → Clear search brings the cards back.
  await cdp.evalJs(`(() => { const i = document.getElementById("dash-search"); i.value = "nothing like this"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
  await waitFor(`document.querySelector("#dash-content .dash-empty strong")?.textContent === "No projects match “nothing like this”"`, "empty state");
  await cdp.evalJs(`document.getElementById("dash-clear").click()`);
  await waitFor(`document.querySelectorAll("#dash-content .dash-card").length === 2 && document.getElementById("dash-search").value === ""`, "cleared");

  // The "New project" card opens the dialog.
  await cdp.evalJs(`document.getElementById("dash-grid-new").click()`);
  await waitFor(`!document.getElementById("dash-modal").hidden && document.getElementById("dash-modal-input")`, "new project dialog");
});

test("browser: canvas overlay (Svelte): artboard labels, context bar, breadcrumb and agent cursors follow live edits", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const rest = async (method: string, url: string, body?: Record<string, unknown>) => {
    const res = await fetch(srv.baseUrl + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
    assert.ok(res.ok, `${method} ${url} → ${res.status}`);
    return res.json();
  };
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const s0 = await rest("GET", "/api/state");
  const ab = await rest("POST", "/api/nodes", { parentId: s0.rootId, tag: "section", name: "Home", styles: { left: 0, top: 0, width: 600, height: 400 } });
  const card = await rest("POST", "/api/nodes", { parentId: ab.id, tag: "div", name: "Card", styles: { position: "absolute", left: "20px", top: "40px", width: "100px", height: "50px" } });
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  const label = `document.querySelector('#labels .ab-label[data-id="${ab.id}"]')`;
  await waitFor(`document.querySelector("#live.live") && ${label}`, "label");
  assert.equal(await cdp.evalJs(`document.getElementById("crumb-ab").textContent`), "Home");
  assert.equal(await cdp.evalJs(`document.getElementById("crumb-page").textContent`), "Page 1");

  // The label element is kept across live edits; its text and selection state update in place.
  await cdp.evalJs(`window.__label = ${label}`);
  await rest("PATCH", `/api/nodes/${ab.id}`, { name: "Home v2" });
  await waitFor(`${label}?.querySelector(".ab-nm").textContent === "Home v2"`, "renamed label");
  assert.ok(await cdp.evalJs(`window.__label === ${label}`), "same label element");
  await cdp.evalJs(`select(${JSON.stringify(ab.id)})`);
  assert.ok(await cdp.evalJs(`${label}.classList.contains("sel")`));
  assert.equal(await cdp.evalJs(`document.getElementById("ctx-preview").hidden`), false, "screens offer Preview");

  // Context bar for a layer: name, no Preview, Flex icon follows the layer's display.
  await cdp.evalJs(`select(${JSON.stringify(card.id)})`);
  assert.equal(await cdp.evalJs(`document.getElementById("ctx-name").textContent`), "Card");
  assert.equal(await cdp.evalJs(`document.getElementById("ctx-preview").hidden`), true);
  assert.equal(await cdp.evalJs(`document.getElementById("crumb-ab").textContent`), "Home v2", "breadcrumb shows the selection's artboard");
  const flexPath = `document.querySelector("#ctx-flex path").getAttribute("d")`;
  assert.equal(await cdp.evalJs(flexPath), "M8 3v10M3 8h10");
  await rest("PATCH", `/api/nodes/${card.id}`, { styles: { display: "flex" } });
  await waitFor(`${flexPath} === "M3.5 8h9"`, "flex icon after live edit");
  const bar = await cdp.evalJs(`(() => { const b = document.getElementById("ctx-bar").getBoundingClientRect(), c = document.querySelector('#world [data-node-id="${card.id}"]').getBoundingClientRect(); return { show: getComputedStyle(document.getElementById("ctx-bar")).display, above: b.bottom <= c.top }; })()`);
  assert.deepEqual(bar, { show: "flex", above: true }, "bar shown above the layer");

  // An agent working on the card: clean artboard ring & dot strip (no overlay on top of layers); clicking the topbar agent avatar selects the layer.
  await cdp.evalJs(`select(null)`);
  await mcpCall(srv.baseUrl, "update_styles", { updates: [{ nodeIds: [card.id], styles: { opacity: 0.9 } }] });
  await waitFor(`document.querySelectorAll("#agents .agent-ab-ring").length === 1 && document.querySelectorAll("#agents .agent-dots i").length === 32 && !document.querySelector("#agents .agent-box") && !document.querySelector("#agents .agent-cursor") && Boolean(document.querySelector("#top-agent-chip .agent-avatar"))`, "agent ring, dot strip & top avatar without canvas overlays");
  await cdp.evalJs(`document.querySelector("#top-agent-chip .agent-avatar").click()`);
  await waitFor(`sel === ${JSON.stringify(card.id)}`, "top agent avatar click selects");

  // Export menu (ExportMenu.svelte): the selection's preview, and the ZIP format is kept between openings.
  await cdp.evalJs(`document.getElementById("export-btn").click()`);
  await waitFor(`!document.getElementById("export-menu").hidden && document.querySelector("#export-menu .exp-code")`, "export menu");
  assert.match(await cdp.evalJs(`document.querySelector("#export-menu .exp-code").textContent`), /^<div style=\{\{\n {2}position: "absolute", left: 20, top: 40,\n/);
  assert.equal(await cdp.evalJs(`document.querySelector('#export-menu [data-exp="download-zip"]').textContent.trim()`), "Download untitled.zip");
  await cdp.evalJs(`document.querySelector('#export-menu [data-exp-fmt="jsx"]').click()`);
  await cdp.evalJs(`document.getElementById("export-btn").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("export-menu").hidden`), true);
  await cdp.evalJs(`select(null); document.getElementById("export-btn").click()`);
  assert.equal(await cdp.evalJs(`Boolean(document.querySelector("#export-menu .exp-code"))`), false, "no selection section");
  assert.ok(await cdp.evalJs(`document.querySelector('#export-menu [data-exp-fmt="jsx"]').classList.contains("on")`), "format kept");
});

test("browser: toast and dashboard dialog / card menu (Svelte)", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  // A fresh install opens on the dashboard by itself, and the blank startup project isn't listed: only "New project".
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  // Wait for the page to finish loading, so no toast from startup can replace the one this test shows.
  await waitFor(`document.readyState === "complete" && document.querySelector("#live.live") && !document.getElementById("dashboard").hidden && location.hash === "#dashboard"`, "dashboard on first run");
  await waitFor(`document.getElementById("dash-summary").textContent === "No projects yet"`, "empty dashboard");
  assert.equal(await cdp.evalJs(`document.querySelectorAll("#dash-content [data-dash-menu]").length`), 0);
  assert.ok(await cdp.evalJs(`Boolean(document.getElementById("dash-grid-new")) && !document.getElementById("dash-clear")`));
  assert.equal(await cdp.evalJs(`document.getElementById("dash-recent-h").hidden`), true, "no empty Recent heading");

  // Toast: text is escaped, the action runs its callback and hides the toast.
  await cdp.evalJs(`toast("<b>Saved</b>", { agent: true, action: "Undo", onAction: () => { window.__acted = true; } })`);
  assert.equal(await cdp.evalJs(`document.querySelector("#toast .toast-msg").textContent`), "<b>Saved</b>");
  assert.ok(await cdp.evalJs(`Boolean(document.querySelector("#toast .toast-dot")) && document.getElementById("toast").classList.contains("show")`));
  await cdp.evalJs(`document.querySelector("#toast .toast-act").click()`);
  assert.equal(await cdp.evalJs(`window.__acted === true && !document.getElementById("toast").classList.contains("show")`), true);
  await cdp.evalJs(`toast("Plain")`);
  assert.equal(await cdp.evalJs(`document.querySelector("#toast .toast-act")`), null, "no action button");

  // New project dialog: prefilled; an empty name is refused; Enter with a name creates the project.
  await cdp.evalJs(`document.getElementById("dash-new").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal-input").value`), "Untitled");
  await cdp.evalJs(`document.getElementById("dash-modal-input").value = "  "; document.getElementById("dash-modal-ok").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal").hidden`), false, "empty name keeps the dialog open");
  await cdp.evalJs(`(() => { const i = document.getElementById("dash-modal-input"); i.value = "Made here"; i.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); })()`);
  await waitFor(`document.getElementById("project-name").textContent === "Made here" && document.getElementById("dashboard").hidden`, "project created and opened");
  // The untouched startup "Untitled" project was a placeholder: the new project replaced it.
  await cdp.evalJs(`openDashboard(true)`);
  await waitFor(`document.querySelectorAll("#dash-content [data-dash-menu]").length === 1 && document.querySelector("#dash-content .dash-card")?.textContent.includes("Made here")`, "placeholder replaced");

  // Card menu: deleting the only project is allowed; the workspace reseeds an Untitled placeholder.
  await cdp.evalJs(`document.querySelector("#dash-content [data-dash-menu]").click()`);
  assert.equal(await cdp.evalJs(`document.querySelector('#dash-menu [data-dact="delete"]').disabled`), false);
  // Rename dialog: prefilled and selected; Escape closes. A new dialog starts from its own value, not leftover typing.
  await cdp.evalJs(`document.querySelector('#dash-menu [data-dact="rename"]').click()`);
  assert.equal(await cdp.evalJs(`document.activeElement.id`), "dash-modal-input");
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal-input").value`), "Made here");
  await cdp.evalJs(`document.getElementById("dash-modal-input").value = "typed"`);
  await cdp.evalJs(`document.getElementById("dash-modal-input").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal").hidden && !document.querySelector(".dash-dialog")`), true);

  await cdp.evalJs(`document.getElementById("dash-new").click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal-input").value`), "Untitled");
  await cdp.evalJs(`document.getElementById("dash-modal-input").dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
  await fetch(`${srv.baseUrl}/api/projects`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ name: "Second" }) });
  // With two projects, delete is allowed and confirms without an input.
  await cdp.evalJs(`openDashboard(true)`);
  await waitFor(`document.querySelectorAll("#dash-content [data-dash-menu]").length === 2`, "two cards");
  await cdp.evalJs(`document.querySelector("#dash-content [data-dash-menu]").click()`);
  assert.equal(await cdp.evalJs(`document.querySelector('#dash-menu [data-dact="delete"]').disabled`), false);
  await cdp.evalJs(`document.querySelector('#dash-menu [data-dact="delete"]').click()`);
  assert.equal(await cdp.evalJs(`document.getElementById("dash-modal-input")`), null);
  assert.match(await cdp.evalJs(`document.querySelector(".dash-dialog h3").textContent`), /^Delete /);
  await cdp.evalJs(`document.getElementById("dash-modal-cancel").click()`);

  // A recent-projects row and a card's thumbnail open their project and close the dashboard.
  const other = await cdp.evalJs(`[...document.querySelectorAll("#dash-recent-list .dash-recent-row")].find((r) => !r.classList.contains("active")).dataset.openProject`);
  await cdp.evalJs(`document.querySelector('#dash-recent-list [data-open-project="${other}"]').click()`);
  await waitFor(`S?.id === ${JSON.stringify(other)} && document.getElementById("dashboard").hidden`, "opened from the recent list");
  await cdp.evalJs(`openDashboard(true)`);
  const back = await cdp.evalJs(`document.querySelector(".dash-card:not(.active)").dataset.pid`);
  await cdp.evalJs(`document.querySelector('.dash-card[data-pid="${back}"] .dash-thumb').click()`);
  await waitFor(`S?.id === ${JSON.stringify(back)} && document.getElementById("dashboard").hidden`, "opened from a thumbnail");
});

test("browser: get_computed_styles is measured in the open editor tab, matching headless Chrome", { timeout: 180_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const call = (name: string, args?: Record<string, any>) => mcpCall(srv.baseUrl, name, args);
  // A design that exercises layout: flex, grid, padding, gap, text, a root CSS class with a variable, absolute.
  await call("update_root_css", { vars: { "--accent": "#3355ff" }, classes: { pill: { borderRadius: "999px", backgroundColor: "var(--accent)", padding: "6px 12px" } } });
  const ab = await call("create_artboard", { name: "Measure", width: 640, height: 480 });
  await call("write_html", { parentId: ab.id, html: `<section data-name="Wrap" style="display:flex;flex-direction:column;gap:12px;padding:24px">
    <h1 data-name="Title" style="font-size:28px;font-weight:700;line-height:1.2;letter-spacing:-0.5px">Hello there</h1>
    <div data-name="Row" style="display:flex;justify-content:space-between;align-items:center;gap:8px">
      <span data-name="Pill" class="pill">Tag</span><button data-name="Btn" style="padding:8px 16px;border:1px solid #ccc;border-radius:8px">Go</button>
    </div>
    <div data-name="Grid" style="display:grid;grid-template-columns:repeat(3, 1fr);gap:10px"><div data-name="Cell" style="height:40px;background:#eee"></div><div style="height:40px"></div><div style="height:40px"></div></div>
  </section><div data-name="Badge" style="position:absolute;right:16px;top:16px;width:20px;height:20px;border-radius:50%;opacity:0.8;background:#f60"></div>` });
  const s = await (await fetch(`${srv.baseUrl}/api/state`)).json();
  const ids = Object.values<any>(s.nodes).filter((n) => n.id === ab.id || ["Wrap", "Title", "Row", "Pill", "Btn", "Grid", "Cell", "Badge"].includes(n.name)).map((n) => n.id);
  assert.equal(ids.length, 9);

  // Headless Chrome only (no editor tab connected yet).
  const fromChrome = await call("get_computed_styles", { nodeIds: ids });
  const fromChromePlacement = await call("get_computed_styles", { nodeIds: ids, properties: ["position", "left", "top", "right", "bottom", "inset", "width", "height", "transform"] });

  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.readyState === "complete" && document.querySelector("#live.live") && document.fonts.status === "loaded" && document.querySelector('#world [data-node-id="${ab.id}"]')`, "artboard on the canvas");
  // Record the tab's answers.
  await cdp.evalJs(`(() => { window.__answers = []; const f = window.fetch; window.fetch = (u, o) => { if (String(u).startsWith("/api/measure/")) window.__answers.push(JSON.parse(o.body)); return f(u, o); }; })()`);

  const fromTab = await call("get_computed_styles", { nodeIds: ids });
  assert.equal(await cdp.evalJs(`window.__answers.length === 1 && Boolean(window.__answers[0].result)`), true, "the tab answered");
  assert.deepEqual(fromTab, fromChrome, "same styles and boxes as headless Chrome");

  // Zoomed out, boxes are still in design pixels.
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "-", ctrlKey: true, bubbles: true }))`);
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "-", ctrlKey: true, bubbles: true }))`);
  assert.ok(await cdp.evalJs(`view.z < 1`));
  assert.deepEqual(await call("get_computed_styles", { nodeIds: ids }), fromChrome, "zoom doesn't change the boxes");
  assert.equal(await cdp.evalJs(`window.__answers.length === 2 && Boolean(window.__answers[1].result)`), true);

  // Placement properties: the artboard is reported as the render page has it (relative at 0,0), layers as laid out.
  const placement = { nodeIds: ids, properties: ["position", "left", "top", "right", "bottom", "inset", "width", "height", "transform"] };
  assert.deepEqual(await call("get_computed_styles", placement), fromChromePlacement);
  assert.equal(await cdp.evalJs(`Boolean(window.__answers.at(-1).result)`), true);

  // Previewed at another width on the canvas (390 / 834 / 1440 toggles), the tab declines; back to normal, it answers.
  await cdp.evalJs(`window.weft.setViewportOverride(${JSON.stringify(ab.id)}, 390)`);
  assert.deepEqual(await call("get_computed_styles", { nodeIds: ids }), fromChrome, "Chrome measures the artboard at its own width");
  assert.equal(await cdp.evalJs(`window.__answers.at(-1).unavailable === true`), true, "declined while previewing at 390px");
  await cdp.evalJs(`window.weft.setViewportOverride(${JSON.stringify(ab.id)}, null)`);
  await call("get_computed_styles", { nodeIds: ids });
  assert.equal(await cdp.evalJs(`Boolean(window.__answers.at(-1).result)`), true, "answers again without the preview");

  // An artboard that hugs its content could lay out differently on the canvas: the tab declines.
  const hug = await call("create_artboard", { name: "Hug", width: 300, height: 200 });
  await call("update_styles", { updates: [{ nodeIds: [hug.id], styles: { height: "fit-content" } }] });
  await waitFor(`S.nodes[${JSON.stringify(hug.id)}]?.styles.height === "fit-content"`, "hug artboard synced");
  const n = (await cdp.evalJs(`window.__answers.length`));
  await call("get_computed_styles", { nodeIds: [hug.id] });
  assert.equal(await cdp.evalJs(`window.__answers.length === ${n + 1} && window.__answers.at(-1).unavailable === true`), true, "declined for a hug artboard");

  // On another page the tab can't see the artboard: it says so and headless Chrome answers instead.
  await call("create_page", { name: "Other" });
  await waitFor(`S.rootId !== ${JSON.stringify(s.rootId)} && !document.querySelector('#world [data-node-id="${ab.id}"]')`, "other page shown");
  assert.deepEqual(await call("get_computed_styles", { nodeIds: ids }), fromChrome);
  assert.equal(await cdp.evalJs(`window.__answers.at(-1).unavailable === true`), true, "the tab declined");
});

test("browser: UI polish regressions (ellipsis, dark stage contrast, #sel-size collision, narrow HUD, inherited flex, shortcut)", { timeout: 120_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  const srv = await startTestServer();
  t.after(() => srv.stop());
  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  const call = (name: string, args?: Record<string, any>) => mcpCall(srv.baseUrl, name, args);

  await call("update_root_css", {
    classes: { "flex-card": { display: "flex", flexDirection: "column", gap: "8px", padding: "12px" } },
  });
  const topAb = await call("create_artboard", { name: "Very Long Artboard Screen Title That Should Ellipsize Cleanly", width: 800, height: 500, x: 0, y: 0 });
  const botAb = await call("create_artboard", { name: "Bottom Screen Directly Below", width: 800, height: 500, x: 0, y: 560 });
  await call("write_html", {
    parentId: topAb.id,
    html: `<div data-name="Class Flex" class="flex-card"><span style="letter-spacing:-0.03em">Hello</span></div>`,
  });
  const s = await (await fetch(`${srv.baseUrl}/api/state`)).json();
  const cardId = Object.values<any>(s.nodes).find((n) => n.name === "Class Flex")?.id;
  assert.ok(cardId, "Class Flex layer exists");

  await cdp.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.querySelector("#live.live") && document.querySelector('#labels .ab-label[data-id="${topAb.id}"]')`, "canvas loaded");

  // 1. .ab-nm uses display:block + ellipsis
  const nmStyle = await cdp.evalJs(`(() => {
    const nm = document.querySelector('#labels .ab-label[data-id="${topAb.id}"] .ab-nm');
    const cs = getComputedStyle(nm);
    return { display: cs.display, textOverflow: cs.textOverflow };
  })()`);
  assert.deepEqual(nmStyle, { display: "block", textOverflow: "ellipsis" });

  // 2. Dark page background gives high-contrast labels on #stage.stage-dark
  await cdp.evalJs(`document.querySelector('#inspector [data-action="page-bg"][data-bg="#282828"]').click()`);
  await waitFor(`document.getElementById("stage").classList.contains("stage-dark")`, "dark stage active");
  const darkLabelColor = await cdp.evalJs(`getComputedStyle(document.querySelector('#labels .ab-label[data-id="${botAb.id}"]')).color`);
  const rgbMatch = darkLabelColor.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
  assert.ok(rgbMatch && Number(rgbMatch[1]) > 180, `Expected light label on dark stage, got ${darkLabelColor}`);

  // 3. Project menu shortcut hint matches Ctrl Shift P
  await cdp.evalJs(`document.getElementById("project-btn").click()`);
  await waitFor(`!document.getElementById("project-menu").hidden`, "project menu open");
  assert.equal(await cdp.evalJs(`document.querySelector('#project-menu [data-act="dashboard"] .meta')?.textContent?.trim()`), "Ctrl Shift P");
  await cdp.evalJs(`document.getElementById("project-btn").click()`);

  // 4. Stacked artboards at zoomed-out scale: selecting topAb moves #sel-size inside #sel-box instead of overlapping botAb label
  await cdp.evalJs(`(() => { select(${JSON.stringify(topAb.id)}); while (view.z > 0.25) document.dispatchEvent(new KeyboardEvent("keydown", { key: "-", ctrlKey: true, bubbles: true })); })()`);
  await waitFor(`document.querySelector('#labels .ab-label[data-id="${botAb.id}"]') && getComputedStyle(document.getElementById("sel-box")).display === "block"`, "zoomed out selection");
  const selPos = await cdp.evalJs(`(() => {
    const ss = document.getElementById("sel-size").getBoundingClientRect();
    const bl = document.querySelector('#labels .ab-label[data-id="${botAb.id}"]').getBoundingClientRect();
    const sb = document.getElementById("sel-box").getBoundingClientRect();
    return {
      insideBox: ss.bottom <= sb.bottom + 2 && ss.top >= sb.top - 2,
      noOverlap: ss.bottom <= bl.top + 1 || ss.top >= bl.bottom - 1,
      occluded: document.querySelector('#labels .ab-label[data-id="${botAb.id}"]').classList.contains("occluded"),
    };
  })()`);
  assert.equal(selPos.insideBox, true, "sel-size sits inside sel-box when stacked tightly");
  assert.equal(selPos.noOverlap, true, "sel-size does not collide with lower artboard label");
  assert.equal(selPos.occluded, true, "occluded lower label gets pill backdrop");

  // 5. Class-inherited display: flex shows in inspector + unflex works (and preserves untouched sibling artboard stylesheet)
  await cdp.evalJs(`window.__botSheet = document.getElementById("canvas-css-ab-" + ${JSON.stringify(botAb.id)});`);
  await cdp.evalJs(`select(${JSON.stringify(cardId)})`);
  await waitFor(`Boolean(document.querySelector('#inspector [data-action="dir"]'))`, "inherited flex controls rendered");
  const dispText = await cdp.evalJs(`document.querySelector('#inspector select[data-style="display"] option[value=""]')?.textContent`);
  assert.equal(dispText, "default (flex)");
  await cdp.evalJs(`document.querySelector('#inspector [data-action="unflex"]').click()`);
  await waitFor(`S.nodes[${JSON.stringify(cardId)}]?.styles.display === "block"`, "unflex sets display block when inherited from class");
  const sheetCheck = await cdp.evalJs(`({
    sameBotSheet: document.getElementById("canvas-css-ab-" + ${JSON.stringify(botAb.id)}) === window.__botSheet,
    topHasBlock: document.getElementById("canvas-css-ab-" + ${JSON.stringify(topAb.id)})?.textContent?.includes("display: block;")
  })`);
  assert.equal(sheetCheck.sameBotSheet, true, "untouched sibling artboard stylesheet element stays intact");
  assert.equal(sheetCheck.topHasBlock, true, "edited artboard stylesheet reflects display: block");

  // 6. Narrow viewport 768x700: #ctx-bar zero overflow, #layer-filter-kbd hidden, #live-text does not collide
  await cdp.evalJs(`select(${JSON.stringify(topAb.id)})`);
  await cdp.send("Emulation.setDeviceMetricsOverride", { width: 768, height: 700, deviceScaleFactor: 1, mobile: false });
  await sleep(150);
  const narrow = await cdp.evalJs(`(() => {
    const ctx = document.getElementById("ctx-bar");
    const kbd = document.getElementById("layer-filter-kbd");
    const ltEl = document.getElementById("live-text");
    const lt = ltEl.getBoundingClientRect();
    const ag = document.getElementById("agent-status").getBoundingClientRect();
    return {
      overflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      ctxOverflow: ctx.scrollWidth > ctx.clientWidth + 1,
      kbdDisplay: getComputedStyle(kbd).display,
      liveNoOverlap: lt.right <= ag.left + 1,
      liveNotTruncated: ltEl.scrollWidth <= ltEl.clientWidth + 1,
    };
  })()`);
  assert.equal(narrow.overflow, false, "no page horizontal overflow at 768x700");
  assert.equal(narrow.ctxOverflow, false, "ctx-bar fits without horizontal scroll at 768x700");
  assert.equal(narrow.kbdDisplay, "none", "layer-filter-kbd hidden at 768px");
  assert.equal(narrow.liveNoOverlap, true, "live status does not overlap agent pill");
  assert.equal(narrow.liveNotTruncated, true, "live status does not truncate at 768px");

  // 7. Overlay batching: hover isolates from full overlay, wheel burst coalesces behind rAF, debounces view persistence, and avoids reads after writes during pan
  await cdp.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false });
  await sleep(100);
  await cdp.evalJs(`select(${JSON.stringify(cardId)})`);
  await sleep(100);
  const perfCheck = await cdp.evalJs(`(() => {
    const origDispatch = weft.events.dispatchEvent.bind(weft.events);
    const origGetRect = Element.prototype.getBoundingClientRect;
    const origSetItem = Storage.prototype.setItem;
    let overlayCount = 0;
    let commentPinCount = 0;
    let stageRectReads = 0;
    let readsAfterOverlayWrite = 0;
    let viewSaves = 0;
    let phaseAfterOverlay = false;
    const st = document.getElementById("stage");
    weft.events.dispatchEvent = (ev) => {
      if (ev.type === "overlay") { overlayCount++; phaseAfterOverlay = true; }
      if (ev.type === "comment-pins") commentPinCount++;
      return origDispatch(ev);
    };
    Element.prototype.getBoundingClientRect = function (...args) {
      if (this === st) stageRectReads++;
      if (phaseAfterOverlay) readsAfterOverlayWrite++;
      return origGetRect.apply(this, args);
    };
    Storage.prototype.setItem = function (k, v) {
      if (String(k).startsWith("weft:view:")) viewSaves++;
      return origSetItem.call(this, k, v);
    };
    try {
      const botRow = document.querySelector('#layers .row[data-id="' + ${JSON.stringify(botAb.id)} + '"]');
      botRow.dispatchEvent(new PointerEvent("pointerover", { bubbles: true }));
      const hoverOnDisplay = getComputedStyle(document.getElementById("hover-box")).display;
      document.getElementById("layers").dispatchEvent(new PointerEvent("pointerleave"));
      const hoverOverlayCount = overlayCount;
      const hoverCommentCount = commentPinCount;

      // Reset counters for wheel burst test
      overlayCount = 0;
      commentPinCount = 0;
      stageRectReads = 0;
      readsAfterOverlayWrite = 0;
      viewSaves = 0;
      for (let i = 0; i < 6; i++) {
        phaseAfterOverlay = false;
        st.dispatchEvent(new WheelEvent("wheel", { deltaY: 16, cancelable: true }));
      }
      phaseAfterOverlay = false;
      window.__overlayPerfCheck = {
        hoverOnDisplay,
        hoverOverlayCount,
        hoverCommentCount,
        syncOverlayCount: overlayCount,
        syncStageRectReads: stageRectReads,
        readsAfterOverlayWrite,
        syncViewSaves: viewSaves,
        getStats: () => ({ overlayCount, stageRectReads, viewSaves }),
        restore: () => {
          weft.events.dispatchEvent = origDispatch;
          Element.prototype.getBoundingClientRect = origGetRect;
          Storage.prototype.setItem = origSetItem;
        },
      };
      return {
        hoverOnDisplay,
        hoverOverlayCount,
        hoverCommentCount,
        syncOverlayCount: overlayCount,
        syncStageRectReads: stageRectReads,
        readsAfterOverlayWrite,
        syncViewSaves: viewSaves,
      };
    } catch (err) {
      weft.events.dispatchEvent = origDispatch;
      Element.prototype.getBoundingClientRect = origGetRect;
      Storage.prototype.setItem = origSetItem;
      throw err;
    }
  })()`);
  assert.equal(perfCheck.hoverOnDisplay, "block", "hover shows #hover-box");
  assert.equal(perfCheck.hoverOverlayCount, 0, "hover does not trigger full overlay rebuild");
  assert.equal(perfCheck.hoverCommentCount, 0, "hover does not trigger comment pin rebuild");
  assert.equal(perfCheck.syncOverlayCount, 1, "6 wheel ticks coalesce to 1 leading overlay update in the same frame");
  assert.equal(perfCheck.syncStageRectReads, 7, "6 wheel ticks read stage rect once per wheel + once in leading updateOverlay");
  assert.equal(perfCheck.readsAfterOverlayWrite, 0, "steady-state pan performs zero DOM rect reads after overlay writes");
  assert.equal(perfCheck.syncViewSaves, 0, "wheel burst does not write localStorage synchronously");

  await sleep(220);
  const settledPerf = await cdp.evalJs(`(() => { const r = window.__overlayPerfCheck.getStats(); window.__overlayPerfCheck.restore(); return r; })()`);
  assert.equal(settledPerf.overlayCount, 2, "wheel burst flushes exactly 1 trailing rAF overlay update (leading + trailing = 2 total)");
  assert.equal(settledPerf.viewSaves, 1, "debounced localStorage view save flushes once after burst settles");
});

test("browser: without headless Chrome, audit_artboard runs in the open editor tab and matches Chrome", { timeout: 180_000 }, async (t) => {
  const browserBin = findBrowser();
  if (!browserBin) {
    t.skip("No headless Chromium/Chrome binary found");
    return;
  }
  // A small mobile artboard with one of each finding: a tiny button (tap target), low-contrast text, clipped text.
  const build = async (call: (name: string, args?: Record<string, any>) => Promise<any>) => {
    const ab = await call("create_artboard", { name: "Audit", width: 390, height: 600 });
    await call("write_html", { parentId: ab.id, html: `<section data-name="Wrap" style="display:flex;flex-direction:column;gap:12px;padding:24px;background:#ffffff">
      <button data-name="Tiny" style="width:30px;height:30px;padding:0">x</button>
      <p data-name="Faint" style="color:#cccccc;font-size:14px">Hard to read</p>
      <div data-name="Clip" style="width:80px;overflow:hidden;white-space:nowrap">This line is much too long to fit</div>
    </section>` });
    return ab;
  };
  // Drop ids (each server makes its own) so the two reports can be compared.
  const strip = (v: any): any => Array.isArray(v) ? v.map(strip)
    : v && typeof v === "object" ? Object.fromEntries(Object.entries(v).filter(([k]) => !/^(nodeId|id|artboardId|renderedIn|cached)$/.test(k)).map(([k, x]) => [k, strip(x)]))
    : v;

  // The reference: headless Chrome.
  const chromeSrv = await startTestServer({ CHROME_PATH: browserBin });
  t.after(() => chromeSrv.stop());
  const chromeCall = (name: string, args?: Record<string, any>) => mcpCall(chromeSrv.baseUrl, name, args);
  const chromeAb = await build(chromeCall);
  const fromChrome = await chromeCall("audit_artboard", { nodeIds: [chromeAb.id], checkContrast: true });
  assert.equal(fromChrome.summary.tapTargets, 1, JSON.stringify(fromChrome));
  assert.equal(fromChrome.summary.lowContrast, 1, JSON.stringify(fromChrome));
  assert.ok(fromChrome.summary.overflows >= 1, JSON.stringify(fromChrome));

  // Same design on a server that never starts Chrome.
  const srv = await startTestServer({ WEFT_RENDERER: "off" });
  t.after(() => srv.stop());
  const call = (name: string, args?: Record<string, any>) => mcpCall(srv.baseUrl, name, args);
  const ab = await build(call);
  assert.match(await mcpCallError(srv.baseUrl, "audit_artboard", { nodeIds: [ab.id], checkContrast: true }) ?? "", /no open editor tab could audit/, "no tab: the audit can't run");

  const cdp = await startBrowser(browserBin);
  t.after(() => cdp.stop());
  const waitFor = async (expr: string, label?: string) => {
    for (let i = 0; i < 100; i++) { if (await cdp.evalJs(expr)) { await cdp.evalJs(PAINTED); return; } await sleep(50); }
    assert.fail(`timed out waiting for ${label}`);
  };
  await cdp.send("Page.navigate", { url: srv.baseUrl });
  await waitFor(`document.readyState === "complete" && document.querySelector("#live.live") && document.fonts.status === "loaded" && document.querySelector('#world [data-node-id="${ab.id}"]')`, "artboard on the canvas");

  const fromTab = await call("audit_artboard", { nodeIds: [ab.id], checkContrast: true });
  assert.equal(fromTab.audits[0].renderedIn, "editor", JSON.stringify(fromTab));
  assert.deepEqual(strip(fromTab), strip(fromChrome), "same findings as headless Chrome");

  // Zoomed out, sizes are still in design pixels.
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "-", ctrlKey: true, bubbles: true }))`);
  await cdp.evalJs(`document.dispatchEvent(new KeyboardEvent("keydown", { key: "-", ctrlKey: true, bubbles: true }))`);
  assert.ok(await cdp.evalJs(`view.z < 1`));
  assert.deepEqual(strip(await call("audit_artboard", { nodeIds: [ab.id], checkContrast: true })), strip(fromChrome), "zoom doesn't change the findings");

  // The tab lays the artboard out at its own width only: an audit at another width can't run there.
  assert.match(await mcpCallError(srv.baseUrl, "audit_artboard", { nodeIds: [ab.id], width: 1440 }) ?? "", /no open editor tab could audit/);
});
