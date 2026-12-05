// Drives the canvas UI with real mouse and keyboard input (CDP Input events) and checks the server state after each action.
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

const WEFT_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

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

async function startServer() {
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "pl-ui-int-"));
  const port = await freePort();
  const baseUrl = `http://127.0.0.1:${port}`;
  const child = spawn(resolveServerBin(), [], {
    cwd: WEFT_ROOT,
    env: { ...process.env, HOST: "127.0.0.1", PORT: String(port), PUBLIC_URL: baseUrl, DATA_DIR: dataDir, CHROME_PATH: "" },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let logs = "";
  child.stdout.on("data", (d) => { logs += d; });
  child.stderr.on("data", (d) => { logs += d; });
  for (let i = 0; i < 200; i++) {
    if (child.exitCode !== null) throw new Error(`Server exited early:\n${logs}`);
    try { if ((await fetch(`${baseUrl}/api/projects`)).ok) break; } catch {}
    await sleep(50);
  }
  return {
    baseUrl, dataDir, logs: () => logs,
    stop: async () => {
      if (child.exitCode === null) {
        child.kill("SIGTERM");
        await new Promise<void>((r) => { const t = setTimeout(r, 1500); child.once("exit", () => { clearTimeout(t); r(); }); });
      }
      for (let i = 0; i < 6; i++) {
        try { await fs.rm(dataDir, { recursive: true, force: true }); break; } catch { await sleep(150); }
      }
    },
  };
}

async function startBrowser(bin, url) {
  const profileDir = await fs.mkdtemp(path.join(os.tmpdir(), "pl-ui-int-prof-"));
  const cdpPort = await freePort();
  const proc = spawn(bin, [
    ...(path.basename(bin).includes("headless") ? [] : ["--headless=new"]),
    "--no-sandbox", "--no-first-run", "--no-default-browser-check", "--disable-gpu", "--disable-dev-shm-usage", "--force-device-scale-factor=1",
    `--remote-debugging-port=${cdpPort}`, `--user-data-dir=${profileDir}`, "--window-size=1440,900", "about:blank",
  ], { stdio: "ignore" });
  const kill = async () => {
    if (proc.exitCode === null && proc.signalCode === null) {
      proc.kill("SIGTERM");
      await new Promise<void>((r) => {
        const t = setTimeout(() => { try { proc.kill("SIGKILL"); } catch {} r(); }, 1500);
        proc.once("exit", () => { clearTimeout(t); r(); });
      });
    }
    for (let i = 0; i < 6; i++) {
      try { await fs.rm(profileDir, { recursive: true, force: true }); break; } catch { await sleep(200); }
    }
  };
  // A cold Chrome on a busy CI runner can take well over 15s to open its DevTools port. If it never does, kill it:
  // a leaked browser keeps this test file's process alive and the whole `node --test` run hangs until CI gives up.
  let ws;
  try {
    let wsUrl;
    const deadline = Date.now() + 45_000;
    while (!wsUrl && Date.now() < deadline) {
      if (proc.exitCode !== null) throw new Error(`Chrome exited (${proc.exitCode})`);
      try { wsUrl = (await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json()).find((p) => p.type === "page")?.webSocketDebuggerUrl; } catch {}
      if (!wsUrl) await sleep(80);
    }
    assert.ok(wsUrl, "Chrome DevTools target");
    ws = new WebSocket(wsUrl);
    await new Promise((r, j) => { ws.addEventListener("open", r, { once: true }); ws.addEventListener("error", j, { once: true }); });
  } catch (err) {
    try { ws?.close(); } catch {}
    await kill();
    throw err;
  }
  let seq = 0;
  const pending = new Map();
  const errors: string[] = [];
  const downloads: string[] = [];
  ws.addEventListener("message", (ev) => {
    const m = JSON.parse(ev.data);
    if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return; }
    if (m.method === "Runtime.exceptionThrown") errors.push(m.params.exceptionDetails?.exception?.description || m.params.exceptionDetails?.text);
    if (m.method === "Runtime.consoleAPICalled" && m.params.type === "error") {
      const txt = (m.params.args || []).map((a) => a.value ?? a.description ?? "").join(" ");
      if (!/fonts\.(googleapis|gstatic)/.test(txt)) errors.push(txt);
    }
    if (m.method === "Browser.downloadWillBegin") downloads.push(m.params.suggestedFilename);
  });
  // A dead browser must fail the test, not hang it: reject in-flight calls when the socket closes or a call stalls.
  ws.addEventListener("close", () => { for (const fail of pending.values()) fail({ error: { message: "Chrome connection closed" } }); pending.clear(); });
  const send = (method: string, params: Record<string, unknown> = {}) => new Promise<any>((resolve, reject) => {
    if (ws.readyState !== WebSocket.OPEN) { reject(new Error(`${method}: Chrome connection closed`)); return; }
    const id = ++seq;
    const timer = setTimeout(() => { pending.delete(id); reject(new Error(`${method}: no answer from Chrome in 30s`)); }, 30_000);
    pending.set(id, (m) => { clearTimeout(timer); return m.error ? reject(new Error(`${method}: ${m.error.message}`)) : resolve(m.result); });
    ws.send(JSON.stringify({ id, method, params }));
  });
  await send("Runtime.enable");
  await send("Page.enable");
  await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
  // PL_UI_CPU_THROTTLE=4 slows the page down like a busy CI runner, to shake out timing assumptions locally.
  if (Number(process.env.PL_UI_CPU_THROTTLE) > 1) await send("Emulation.setCPUThrottlingRate", { rate: Number(process.env.PL_UI_CPU_THROTTLE) });
  // PL_UI_SSE_DELAY=300 holds every live update for that many ms, imitating a UI that lags behind the server.
  if (Number(process.env.PL_UI_SSE_DELAY) > 0) {
    await send("Page.addScriptToEvaluateOnNewDocument", { source: `(() => {
      const add = EventSource.prototype.addEventListener;
      EventSource.prototype.addEventListener = function (type, fn, opts) {
        return add.call(this, type, (ev) => setTimeout(() => fn(ev), ${Number(process.env.PL_UI_SSE_DELAY)}), opts);
      };
    })();` });
  }
  await send("Browser.setDownloadBehavior", { behavior: "allowAndName", downloadPath: profileDir, eventsEnabled: true }).catch(() => {});
  await send("Browser.grantPermissions", { permissions: ["clipboardReadWrite", "clipboardSanitizedWrite"], origin: new URL(url).origin }).catch(() => {});
  await send("Page.navigate", { url });

  const evalJs = async (expression) => {
    const r = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true, userGesture: true });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text);
    return r.result?.value;
  };
  const mouse = async (type, x, y, extra = {}) => send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mouseReleased" ? 0 : 1, clickCount: 1, ...extra });
  const move = (x, y, buttons = 0) => send("Input.dispatchMouseEvent", { type: "mouseMoved", x, y, button: buttons ? "left" : "none", buttons });
  const click = async (x, y, clickCount = 1) => {
    await move(x, y);
    await mouse("mousePressed", x, y, { clickCount });
    await mouse("mouseReleased", x, y, { clickCount });
  };
  const drag = async (x0, y0, x1, y1, steps = 8) => {
    await move(x0, y0);
    await mouse("mousePressed", x0, y0);
    for (let i = 1; i <= steps; i++) {
      await move(x0 + ((x1 - x0) * i) / steps, y0 + ((y1 - y0) * i) / steps, 1);
      await sleep(16);
    }
    await mouse("mouseReleased", x1, y1);
  };
  const KEYS = {
    Enter: { code: "Enter", keyCode: 13, text: "\r" }, Escape: { code: "Escape", keyCode: 27 }, Delete: { code: "Delete", keyCode: 46 },
    Backspace: { code: "Backspace", keyCode: 8 }, Tab: { code: "Tab", keyCode: 9 }, ArrowLeft: { code: "ArrowLeft", keyCode: 37 }, ArrowUp: { code: "ArrowUp", keyCode: 38 },
    ArrowRight: { code: "ArrowRight", keyCode: 39 }, ArrowDown: { code: "ArrowDown", keyCode: 40 }, " ": { code: "Space", keyCode: 32 },
    "\\": { code: "Backslash", keyCode: 220 },
  };
  // modifiers: 1 Alt, 2 Ctrl, 4 Meta, 8 Shift
  const key = async (k, modifiers = 0) => {
    const info = KEYS[k] || { code: /^[0-9]$/.test(k) ? `Digit${k}` : `Key${k.toUpperCase()}`, keyCode: k.toUpperCase().charCodeAt(0) };
    const shifted = modifiers & 8;
    const keyValue = k.length === 1 && shifted ? ({ 1: "!", 2: "@", 0: ")" }[k] ?? k.toUpperCase()) : k;
    const text = modifiers & 6 ? undefined : info.text ?? (k.length === 1 ? keyValue : undefined);
    await send("Input.dispatchKeyEvent", { type: text ? "keyDown" : "rawKeyDown", key: keyValue, code: info.code, windowsVirtualKeyCode: info.keyCode, modifiers, text });
    await send("Input.dispatchKeyEvent", { type: "keyUp", key: keyValue, code: info.code, windowsVirtualKeyCode: info.keyCode, modifiers });
  };
  const type = async (text) => send("Input.insertText", { text });
  const close = async () => {
    // Chrome often drops the socket before answering Browser.close, so never wait on the reply for long.
    await Promise.race([send("Browser.close").catch(() => {}), sleep(2000)]);
    try { ws.close(); } catch {}
    await kill();
  };
  return { send, evalJs, mouse, move, click, drag, key, type, errors, downloads, close };
}

async function mcp(baseUrl, name, args = {}) {
  const res = await fetch(`${baseUrl}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", accept: "application/json, text/event-stream" },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }),
  });
  const raw = await res.text();
  const line = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
  const body = JSON.parse(line ? line.slice(6) : raw);
  const text = body.result?.content?.find((c) => c.type === "text")?.text;
  if (body.error || body.result?.isError) throw new Error(text || body.error.message);
  try { return JSON.parse(text); } catch { return text; }
}

test("UI interactions: drawing, editing, shortcuts, panels, projects and live sync", { skip: !findBrowser() && "no Chrome/Chromium available", timeout: 300_000 }, async (t) => {
  // Register each cleanup as soon as its resource exists, so a failed browser start still stops the server.
  const srv = await startServer();
  t.after(() => srv.stop());
  const B = srv.baseUrl;
  const ui = await startBrowser(findBrowser(), `${B}/`);
  t.after(() => ui.close());

  const state = async () => (await fetch(`${B}/api/state`)).json();
  const nodes = async () => Object.values<any>((await state()).nodes);
  const nodeBy = async (pred) => (await nodes()).find(pred);
  const rect = (selector) => ui.evalJs(`(() => { const el = document.querySelector(${JSON.stringify(selector)}); if (!el) return null; const r = el.getBoundingClientRect(); return { x: r.left, y: r.top, w: r.width, h: r.height, cx: r.left + r.width / 2, cy: r.top + r.height / 2 }; })()`);
  const nodeRect = (id) => rect(`#world [data-node-id="${id}"]`);
  const uiSel = () => ui.evalJs("sel");
  // The server applies a change before the browser hears about it over SSE. Keyboard shortcuts and panels act on the
  // UI's copy of the state, so after every wait we also let the UI catch up to the server's project + version.
  // (On a busy CI runner that gap is long enough for e.g. a second Shift+A to see stale styles.)
  const ms = Number(process.env.PL_UI_WAIT_MS) || 8000;
  const synced = async () => {
    const end = Date.now() + ms;
    let ui0, srv0;
    while (Date.now() < end) {
      srv0 = await state();
      ui0 = await ui.evalJs("S ? { id: S.id, version: S.version } : null");
      // Patches update S at once and paint on the next animation frame: let that frame run too.
      if (ui0 && ui0.id === srv0.id && ui0.version === srv0.version) return ui.evalJs("new Promise((r) => requestAnimationFrame(() => setTimeout(() => r(true))))");
      await sleep(40);
    }
    assert.fail(`UI never caught up with the server (ui ${JSON.stringify(ui0)} vs server ${JSON.stringify({ id: srv0?.id, version: srv0?.version })})`);
  };
  const waitFor = async (fn, label, timeout = ms) => {
    const end = Date.now() + timeout;
    let last;
    while (Date.now() < end) {
      last = await fn();
      if (last) { await synced(); return last; }
      await sleep(80);
    }
    const ctx = await ui.evalJs(`JSON.stringify({ busy, editingId, pendingRender, sel, tool, toast: document.getElementById("toast").textContent })`).catch(() => "?");
    assert.fail(`Timed out waiting for: ${label} (last: ${JSON.stringify(last)}; ui: ${ctx})`);
  };
  const settle = () => sleep(250);
  // Select from script, then wait for any in-flight UI requests so the selection sticks.
  const pick = async (id) => { await settle(); await ui.evalJs(`select(${JSON.stringify(id)})`); await waitFor(async () => (await uiSel()) === id, `select ${id}`); };

  await waitFor(() => ui.evalJs(`Boolean(document.getElementById("live-text")?.textContent.includes("Live"))`), "live sync");
  await waitFor(() => ui.evalJs("Boolean(window.interact)"), "editor started (interact.js set up)");

  // ---------------------------------------------------------------- drawing tools
  let board, rectId, textId;
  await t.test("a fresh install opens on the dashboard; Escape goes to the blank canvas", async () => {
    await waitFor(() => ui.evalJs(`!document.getElementById("dashboard").hidden && location.hash === "#dashboard"`), "dashboard on first run");
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "back on the canvas");
  });

  await t.test("F + drag on empty canvas draws an artboard", async () => {
    await ui.key("f");
    assert.equal(await ui.evalJs("tool"), "frame");
    await ui.drag(500, 200, 900, 560);
    const ab = await waitFor(() => nodeBy((n) => n.name.startsWith("Frame")), "artboard created");
    board = ab.id;
    assert.equal(ab.styles.width, "400px");
    assert.equal(ab.styles.height, "360px");
    assert.equal(ab.styles.position, "absolute");
    await waitFor(async () => (await ui.evalJs("tool")) === "select", "tool returns to Select");
    await waitFor(async () => (await uiSel()) === board, "new artboard is selected");
  });

  await t.test("R + drag inside an artboard draws a child rectangle", async () => {
    await ui.key("r");
    const b = await nodeRect(board);
    await ui.drag(b.x + 40, b.y + 40, b.x + 140, b.y + 120);
    const r = await waitFor(() => nodeBy((n) => n.name === "Rectangle"), "rectangle created");
    rectId = r.id;
    assert.equal(r.parentId, board);
    assert.equal(r.styles.left, "40px");
    assert.equal(r.styles.top, "40px");
    assert.equal(r.styles.width, "100px");
    assert.equal(r.styles.height, "80px");
  });

  await t.test("a live re-render mid-draw still places the layer where it was drawn", async () => {
    await ui.key("r");
    const b = await nodeRect(board);
    await ui.move(b.x + 200, b.y + 160);
    await ui.mouse("mousePressed", b.x + 200, b.y + 160);
    await ui.evalJs("render(), true"); // what an SSE update (e.g. an agent's edit) does between pointerdown and pointerup
    await ui.move(b.x + 260, b.y + 220, 1);
    await ui.mouse("mouseReleased", b.x + 260, b.y + 220);
    const r = await waitFor(() => nodeBy((n) => n.name === "Rectangle" && n.id !== rectId), "second rectangle created");
    assert.equal(r.parentId, board);
    assert.equal(r.styles.left, "200px", "measured against the artboard's live element, not a detached one");
    assert.equal(r.styles.top, "160px");
    await mcp(B, "delete_nodes", { nodeIds: [r.id] });
    await waitFor(async () => !(await nodeBy((n) => n.id === r.id)), "cleanup");
  });

  await t.test("a tool change mid-draw or a late server reply doesn't change what gets drawn", async () => {
    const b = await nodeRect(board);
    const at = (left, top) => nodeBy((n) => n.parentId === board && n.styles.left === left && n.styles.top === top);
    // The tool is fixed when the gesture starts.
    await ui.key("r");
    await ui.move(b.x + 200, b.y + 240);
    await ui.mouse("mousePressed", b.x + 200, b.y + 240);
    await ui.evalJs(`setTool("select"), true`);
    await ui.move(b.x + 240, b.y + 280, 1);
    await ui.mouse("mouseReleased", b.x + 240, b.y + 280);
    const first = await waitFor(() => at("200px", "240px"), "shape drawn");
    assert.equal(first.name, "Rectangle");
    assert.equal(first.styles.backgroundColor, "#dde3e9");

    // A slow create reply must not knock the user out of a tool they picked while it was in flight.
    await ui.evalJs(`(() => { const f = window.fetch; window.__restoreFetch = () => { window.fetch = f; };
      window.fetch = (u, o) => o?.method === "POST" && String(u).endsWith("/api/nodes") ? new Promise((r) => setTimeout(r, 700)).then(() => f(u, o)) : f(u, o);
      return true; })()`);
    try {
      await ui.key("r");
      await ui.drag(b.x + 296, b.y + 40, b.x + 336, b.y + 80);
      await ui.key("f"); // pick another tool before the reply lands
      const second = await waitFor(() => at("296px", "40px"), "slow shape created");
      await sleep(150);
      assert.equal(await ui.evalJs("tool"), "frame", "the late reply left the user's new tool alone");
      await ui.evalJs(`setTool("select"), true`);
      await mcp(B, "delete_nodes", { nodeIds: [first.id, second.id] });
    } finally {
      await ui.evalJs("window.__restoreFetch(), true");
    }
    // Without interference the tool still returns to Select after drawing.
    await ui.key("r");
    await ui.drag(b.x + 296, b.y + 120, b.x + 336, b.y + 160);
    const third = await waitFor(() => at("296px", "120px"), "normal shape created");
    await waitFor(async () => (await ui.evalJs("tool")) === "select", "tool returns to Select");
    await mcp(B, "delete_nodes", { nodeIds: [third.id] });
    await waitFor(async () => !(await nodeBy((n) => n.id === third.id)), "cleanup");
  });

  await t.test("T + click creates a text layer in edit mode; Enter commits typed text", async () => {
    await ui.key("t");
    const b = await nodeRect(board);
    await ui.click(b.x + 40, b.y + 220);
    textId = (await waitFor(() => nodeBy((n) => n.tag === "p" && n.parentId === board), "text created")).id;
    await waitFor(() => ui.evalJs("editingId"), "edit mode");
    await ui.type("Hello canvas");
    await ui.key("Enter");
    await waitFor(async () => (await nodeBy((n) => n.id === textId))?.text === "Hello canvas", "text saved");
    assert.equal(await ui.evalJs("editingId"), null);
  });

  await t.test("double-click a text layer edits it; Escape keeps the typing (as in Figma); Ctrl+Z undoes it", async () => {
    const r = await nodeRect(textId);
    await ui.click(r.cx, r.cy);
    await ui.click(r.cx, r.cy, 2);
    await waitFor(() => ui.evalJs("editingId"), "edit mode via dblclick");
    await ui.type("Kept on Escape");
    await ui.key("Escape");
    await waitFor(async () => (await nodeBy((n) => n.id === textId))?.text === "Kept on Escape", "Escape saves the text");
    assert.equal(await ui.evalJs("editingId"), null);
    await ui.key("z", 2);
    await waitFor(async () => (await nodeBy((n) => n.id === textId))?.text === "Hello canvas", "Ctrl+Z restores the old text");
  });

  // ---------------------------------------------------------------- select / move / resize
  await t.test("click selects; drag moves; corner drag resizes", async () => {
    let r = await nodeRect(rectId);
    await ui.click(r.cx, r.cy);
    await waitFor(async () => (await uiSel()) === rectId, "rectangle selected");
    await ui.drag(r.cx, r.cy, r.cx + 30, r.cy + 20);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.left === "70px", "moved");
    assert.equal((await nodeBy((n) => n.id === rectId)).styles.top, "60px");

    // Resizing from the bottom-right corner grows the box by the pointer movement.
    r = await nodeRect(rectId);
    await ui.drag(r.x + r.w - 2, r.y + r.h - 2, r.x + r.w + 48, r.y + r.h + 18);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.width === "150px", "resized width");
    assert.equal((await nodeBy((n) => n.id === rectId)).styles.height, "100px");
  });

  await t.test("the selection's corner handles resize, pressed outside the layer too", async () => {
    // The squares sit half outside the layer: pressing their outer half used to hit whatever was behind.
    let r = await nodeRect(rectId);
    const start = await nodeBy((n) => n.id === rectId);
    const w0 = parseFloat(start.styles.width), h0 = parseFloat(start.styles.height);
    await ui.drag(r.x + r.w + 4, r.y + r.h + 4, r.x + r.w + 24, r.y + r.h + 14);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.width === `${w0 + 20}px`, "bottom-right handle widened");
    assert.equal((await nodeBy((n) => n.id === rectId)).styles.height, `${h0 + 10}px`);
    // Top-left: the box grows up and left, so its position moves with it.
    r = await nodeRect(rectId);
    const before = await nodeBy((n) => n.id === rectId);
    await ui.drag(r.x - 4, r.y - 4, r.x - 14, r.y - 24);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.width === `${w0 + 30}px`, "top-left handle widened");
    const after = await nodeBy((n) => n.id === rectId);
    assert.equal(after.styles.height, `${h0 + 30}px`);
    assert.equal(after.styles.left, `${parseFloat(before.styles.left) - 10}px`);
    assert.equal(after.styles.top, `${parseFloat(before.styles.top) - 20}px`);
    assert.equal(await uiSel(), rectId, "still the same layer selected (the press didn't select what was behind)");
    // Put it back for the tests that follow.
    const { left, top, width, height } = start.styles;
    await fetch(`${B}/api/nodes/${rectId}`, { method: "PATCH", headers: { "content-type": "application/json" }, body: JSON.stringify({ styles: { left, top, width, height } }) });
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.left === left, "restored");
  });

  await t.test("arrow keys nudge (Shift = 10px); snap rounds moves to 8px", async () => {
    await ui.key("ArrowRight");
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.left === "71px", "nudge 1px");
    await ui.key("ArrowDown", 8);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.top === "70px", "nudge 10px");
    await ui.key("g", 8);
    assert.equal(await ui.evalJs(`document.getElementById("snap").checked`), true);
    // Snap shows the 8px grid on the canvas and inside each artboard, layered beneath the artboard's layers.
    assert.equal(await ui.evalJs(`getComputedStyle(document.getElementById("grid")).display`), "block");
    const abGrid = await ui.evalJs(`(() => { const el = document.querySelector('#world > [data-node-id="${board}"]'), b = getComputedStyle(el, "::before");
      return { content: b.content, zIndex: b.zIndex, isolation: getComputedStyle(el).isolation, image: b.backgroundImage.includes("data:image/svg+xml") }; })()`);
    assert.deepEqual(abGrid, { content: '""', zIndex: "-1", isolation: "isolate", image: true }, "artboard grid sits under the layers");
    const r = await nodeRect(rectId);
    await ui.drag(r.cx, r.cy, r.cx + 13, r.cy + 5);
    await waitFor(async () => { const s = (await nodeBy((n) => n.id === rectId)).styles; return parseFloat(s.left) % 8 === 0 && parseFloat(s.top) % 8 === 0 && s.left !== "71px"; }, "snapped to 8px");
    await ui.key("g", 8);
    assert.equal(await ui.evalJs(`document.getElementById("snap").checked`), false);
    assert.equal(await ui.evalJs(`getComputedStyle(document.getElementById("grid")).display`), "none", "grid hides with Snap off");
  });

  await t.test("Ctrl+D duplicates, Delete removes, Ctrl+Z / Ctrl+Shift+Z undo and redo", async () => {
    const count = async () => (await nodes()).length;
    const before = await count();
    await ui.key("d", 2);
    await waitFor(async () => (await count()) === before + 1, "duplicated");
    await waitFor(async () => (await uiSel()) !== rectId, "duplicate becomes the selection");
    await ui.key("Delete");
    await waitFor(async () => (await count()) === before, "deleted");
    await ui.key("z", 2);
    await waitFor(async () => (await count()) === before + 1, "undo restores");
    await ui.key("z", 10);
    await waitFor(async () => (await count()) === before, "redo deletes again");
  });

  await t.test("Escape selects the parent, Enter the first child, Shift+A toggles flex fully", async () => {
    await pick(rectId);
    await ui.key("Escape");
    assert.equal(await uiSel(), board);
    await ui.key("Enter");
    assert.equal(await uiSel(), (await nodeBy((n) => n.id === board)).children[0]);
    await ui.evalJs(`select(${JSON.stringify(rectId)})`);
    await ui.key("a", 8);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.display === "flex", "flex on");
    await ui.key("a", 8);
    await waitFor(async () => !(await nodeBy((n) => n.id === rectId)).styles.display, "flex off");
    const st = (await nodeBy((n) => n.id === rectId)).styles;
    assert.equal(st.flexDirection, undefined, "removing flex also clears flexDirection");
    assert.equal(st.gap, undefined, "removing flex also clears gap");
  });

  // ---------------------------------------------------------------- inspector
  await t.test("inspector fields edit name, size, fill, opacity, tag, flex and raw CSS", async () => {
    await ui.evalJs(`select(${JSON.stringify(rectId)})`);
    const setField = (selector, value) => ui.evalJs(`(() => { const el = document.querySelector('#inspector ${selector}'); el.focus(); el.value = ${JSON.stringify(value)}; el.dispatchEvent(new Event("change", { bubbles: true })); el.blur(); return true; })()`);
    const styles = async () => (await nodeBy((n) => n.id === rectId)).styles;

    await setField('[data-field="name"]', "Card");
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).name === "Card", "renamed");
    await setField('input[data-style="width"]', "222");
    await waitFor(async () => (await styles()).width === "222px", "width");
    await setField('input[data-style="backgroundColor"]:not([type=color])', "#0000ff");
    await waitFor(async () => (await styles()).backgroundColor === "#0000ff", "fill");
    await setField('input[data-style="opacity"]', "50");
    await waitFor(async () => (await styles()).opacity === "0.5", "opacity");
    await setField('input[data-style="borderRadius"]', "12");
    await waitFor(async () => (await styles()).borderRadius === "12px", "radius");

    // Values CSS would reject are refused (the field shows the real value again); simple sums are worked out.
    for (const [sel, bad] of [['input[data-style="width"]', "abc"], ['input[data-style="width"]', "-40"], ['input[data-style="backgroundColor"]:not([type=color])', "notacolor"]]) {
      const before = await styles();
      await setField(sel, bad);
      await waitFor(() => ui.evalJs(`/isn't a valid/.test(document.querySelector("#toast .toast-msg")?.textContent || "")`), `"${bad}" refused`);
      await settle();
      assert.deepEqual(await styles(), before, `"${bad}" changed nothing`);
      assert.notEqual(await ui.evalJs(`document.querySelector('#inspector ${sel}').value`), bad, "the field shows the real value again");
    }
    assert.match(await ui.evalJs(`document.querySelector("#toast .toast-msg").textContent`), /“notacolor” isn't a valid background color value/);
    await setField('input[data-style="width"]', "(100 + 11) * 2");
    await waitFor(async () => (await styles()).width === "222px", "a sum in a number field");

    // ArrowUp steps a numeric field
    const h0 = parseFloat((await styles()).height);
    await ui.evalJs(`document.querySelector('#inspector input[data-style="height"]').focus()`);
    await ui.key("ArrowUp", 8);
    await waitFor(async () => (await styles()).height === `${h0 + 10}px`, "Shift+ArrowUp adds 10");
    await ui.evalJs("document.activeElement.blur()");

    await ui.evalJs(`document.querySelector('#inspector [data-action="flex"]').click()`);
    await waitFor(async () => (await styles()).display === "flex", "flex via inspector");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#inspector [data-action="dir"][data-dir="row"]'))`), "flex controls");
    await ui.evalJs(`document.querySelector('#inspector [data-action="dir"][data-dir="row"]').click()`);
    await waitFor(async () => (await styles()).flexDirection === "row", "direction row");
    await ui.evalJs(`document.querySelector('#inspector [data-action="align"][data-j="center"][data-a="center"]').click()`);
    await waitFor(async () => (await styles()).justifyContent === "center" && (await styles()).alignItems === "center", "align center");
    await ui.evalJs(`document.querySelector('#inspector [data-action="unflex"]').click()`);
    await waitFor(async () => !(await styles()).display && !(await styles()).justifyContent, "unflex clears flex props");

    await ui.evalJs(`document.querySelector('#inspector [data-action="toggle-css-json"]').click()`);
    await ui.evalJs(`(() => { const ta = document.getElementById("css-json"); const v = JSON.parse(ta.value); v.boxShadow = "0 1px 2px #000"; delete v.opacity; ta.value = JSON.stringify(v); document.querySelector('[data-action="apply-css"]').click(); })()`);
    await waitFor(async () => (await styles()).boxShadow === "0 1px 2px #000" && !(await styles()).opacity, "raw CSS applied");
    await ui.evalJs(`document.querySelector('#inspector [data-action="toggle-css-json"]').click()`);

    await setField('select[data-field="tag"]', "section");
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).tag === "section", "tag changed");
    assert.equal(await ui.evalJs(`document.querySelector('#world [data-node-id="${rectId}"]').tagName`), "SECTION");
  });

  await t.test("root CSS: the page editor defines variables, classes, states, breakpoints and nesting for the canvas", async () => {
    const post = async (body) => (await fetch(`${B}/api/nodes`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) })).json();
    const tile = await post({ parentId: board, name: "Tile", tag: "div", styles: { width: 120, height: 60, borderRadius: 6 } });
    const tileText = await post({ parentId: tile.id, name: "Tile label", tag: "span", text: "Tile" });
    const node = async () => (await state()).nodes[tile.id];
    const root = async () => (await state()).rootCss;
    const rule = async (selector: string, media?: string) => (await root()).rules.find((r) => r.selector === selector && (r.media || "") === (media || ""));
    const cs = (id, prop) => ui.evalJs(`(() => { const el = document.querySelector('#world [data-node-id="${id}"]'); return el ? getComputedStyle(el).${prop} : null; })()`);
    const applyRoot = (css) => ui.evalJs(`(() => { const ta = document.getElementById("root-css"); ta.value = ${JSON.stringify(css)}; document.querySelector('[data-action="apply-root-css"]').click(); return true; })()`);
    const css1 = `:root {
  --brand: #0000ff;
  --pad: 10px;
}

.tile {
  background-color: var(--brand);
  padding: var(--pad);
  &:hover {
    background-color: #000000;
  }
  & .tile-label {
    color: #ff0000;
  }
  @media (max-width: 395px) {
    padding: 2px;
  }
}

.tile-label {
  font-size: 13px;
}`;

    await ui.evalJs("select(null)");
    await waitFor(() => ui.evalJs(`Boolean(document.getElementById("root-css"))`), "root CSS editor on the page panel");
    await applyRoot(css1);
    await waitFor(async () => (await root()).vars["--brand"] === "#0000ff" && (await rule(".tile:hover"))?.styles.backgroundColor === "#000000", "root CSS saved");
    await waitFor(() => ui.evalJs(`document.querySelector("#root-css-sec .sec-h").textContent.includes("2 variables · 2 classes · 5 rules")`), "counts shown");
    assert.equal(await ui.evalJs(`document.getElementById("root-css").value`), css1, "the editor shows the nested text exactly as written");
    assert.equal(await ui.evalJs(`document.querySelector("#root-css-sec .var-row .sw").style.background`), "rgb(0, 0, 255)", "colour variables get a swatch");

    // Add the shared classes to layers from their inspector.
    const addClass = async (id, name) => {
      await pick(id);
      await waitFor(() => ui.evalJs(`Boolean(document.querySelector("#inspector [data-class-add] option[value='${name}']"))`), `class picker offers .${name}`);
      await ui.evalJs(`(() => { const s = document.querySelector("#inspector [data-class-add]"); s.value = ${JSON.stringify(name)}; s.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    };
    await addClass(tile.id, "tile");
    await waitFor(async () => JSON.stringify((await node()).classes) === '["tile"]', "class added");
    await addClass(tileText.id, "tile-label");
    await waitFor(async () => JSON.stringify((await state()).nodes[tileText.id].classes) === '["tile-label"]', "nested-rule class added");
    await waitFor(async () => (await cs(tile.id, "paddingTop")) === "10px", "class styles render on the canvas");
    assert.equal(await cs(tile.id, "backgroundColor"), "rgb(0, 0, 255)", "variables resolve on the canvas");
    assert.equal(await cs(tile.id, "borderTopLeftRadius"), "6px", "the layer's own styles still apply");
    assert.equal(await cs(tileText.id, "color"), "rgb(255, 0, 0)", "nested rule applies");
    assert.equal(await cs(tileText.id, "fontSize"), "13px");
    assert.match(await ui.evalJs(`document.querySelector("#inspector .class-chip").title`), /font-size: 13px/);
    assert.equal(await ui.evalJs(`document.querySelector('#world [data-node-id="${tile.id}"]').classList.contains("wc-tile")`), true, "canvas classes are prefixed");

    // :hover is real on the canvas.
    await ui.evalJs("select(null)");
    await settle();
    const r = await nodeRect(tile.id);
    await ui.move(r.x + 4, r.y + 4);
    await waitFor(async () => (await cs(tile.id, "backgroundColor")) === "rgb(0, 0, 0)", ":hover applies on the canvas");
    await ui.move(5, 5);
    await waitFor(async () => (await cs(tile.id, "backgroundColor")) === "rgb(0, 0, 255)", "hover ends");

    // Width @media follows the artboard, not the editor window: the 390px artboard gets the mobile padding, the 400px one doesn't.
    const phone = await post({ parentId: (await state()).rootId, name: "Phone", tag: "div", styles: { left: 4000, top: 0, width: 390, height: 200 } });
    const phoneTile = await post({ parentId: phone.id, name: "Phone tile", tag: "div", classes: ["tile"] });
    await waitFor(async () => (await cs(phoneTile.id, "paddingTop")) === "2px", "breakpoint applies inside the 390px artboard");
    assert.equal(await cs(tile.id, "paddingTop"), "10px", "but not inside the wider artboard");

    // Canvas viewport preset toggle previews the 400px artboard at 390px without mutating saved styles.
    const savedBoardWidth = (await state()).nodes[board].styles.width;
    await ui.evalJs(`document.querySelector('#labels .ab-label[data-id="${board}"] .ab-vp-btn[data-vp="390"]').click()`);
    await waitFor(async () => (await cs(tile.id, "paddingTop")) === "2px", "390px viewport toggle triggers @media breakpoint");
    assert.equal((await state()).nodes[board].styles.width, savedBoardWidth, "viewport preview does not mutate saved width");
    await ui.evalJs(`document.querySelector('#labels .ab-label[data-id="${board}"] .ab-vp-btn[data-vp="390"]').click()`);
    await waitFor(async () => (await cs(tile.id, "paddingTop")) === "10px", "toggling off restores 400px layout");

    // Editing one variable restyles the layers.
    await waitFor(() => ui.evalJs(`Boolean(document.getElementById("root-css"))`), "editor");
    await applyRoot(css1.replace("--pad: 10px", "--pad: 14px").replace("#0000ff", "#00aa00"));
    await waitFor(async () => (await cs(tile.id, "paddingTop")) === "14px" && (await cs(tile.id, "backgroundColor")) === "rgb(0, 170, 0)", "variable change restyles the layer");

    // A parse error is reported and nothing changes.
    const v = (await state()).version;
    await applyRoot(".tile { #bad { color: red; } }");
    await waitFor(() => ui.evalJs(`document.getElementById("toast").textContent.includes("ids and attribute selectors")`), "error toast");
    assert.equal((await state()).version, v);

    // Make a class from a layer's own styles: the styles move into the root CSS, placement stays on the layer.
    await pick(tile.id);
    await ui.evalJs(`window.prompt = () => "tile-base"`);
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#inspector [data-action="make-class"]:not([disabled])'))`), "make class enabled");
    await ui.evalJs(`document.querySelector('#inspector [data-action="make-class"]').click()`);
    await waitFor(async () => JSON.stringify((await node()).classes) === '["tile","tile-base"]', "new class applied");
    assert.deepEqual((await rule(".tile-base")).styles, { width: "120px", height: "60px", borderRadius: "6px" });
    assert.deepEqual(Object.keys((await node()).styles), [], "the layer no longer repeats those styles");
    await waitFor(async () => (await cs(tile.id, "width")) === "120px" && (await cs(tile.id, "borderTopLeftRadius")) === "6px", "looks the same after moving styles to the class");

    // Remove a class from the layer with its chip.
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#inspector [data-action="remove-class"][data-class="tile"]'))`), "chip");
    await ui.evalJs(`document.querySelector('#inspector [data-action="remove-class"][data-class="tile"]').click()`);
    await waitFor(async () => JSON.stringify((await node()).classes) === '["tile-base"]', "class removed from layer");

    // Deleting a class that layers use asks first, then takes it off them.
    await ui.evalJs("select(null)");
    await waitFor(() => ui.evalJs(`Boolean(document.getElementById("root-css"))`), "editor");
    await ui.evalJs(`window.__asked = ""; window.confirm = (m) => { window.__asked = m; return false; }`);
    await applyRoot(":root { --brand: #00aa00; } .tile { color: red; }");
    await waitFor(() => ui.evalJs("window.__asked"), "confirm shown");
    assert.match(await ui.evalJs("window.__asked"), /\.tile-base \(1 layer\)/);
    assert.ok(await rule(".tile-base"), "cancelling keeps the class");
    await ui.evalJs(`window.confirm = () => true`);
    await applyRoot("");
    await waitFor(async () => !Object.keys((await root()).vars).length && !(await root()).rules.length && !(await node()).classes, "root CSS cleared and classes taken off the layers");
    for (const id of [tile.id, phone.id]) await fetch(`${B}/api/nodes/${id}`, { method: "DELETE" });
    await synced();
  });

  await t.test("preview: selecting a screen offers Preview, which opens a live page in a new tab", async () => {
    await ui.evalJs(`window.__opened = []; window.open = (url, target) => { window.__opened.push([url, target]); return {}; }`);
    await pick(board);
    await waitFor(() => ui.evalJs(`getComputedStyle(document.getElementById("ctx-preview")).display !== "none" && getComputedStyle(document.getElementById("ctx-bar")).display !== "none"`), "Preview in the context bar for a screen");
    await ui.evalJs(`document.getElementById("ctx-preview").click()`);
    assert.deepEqual(await ui.evalJs("window.__opened"), [[`/preview/${board}`, "_blank"]]);
    await waitFor(() => ui.evalJs(`document.getElementById("toast").textContent.startsWith("Previewing")`), "toast");

    // Inside a screen: the context bar stays compact, but P and the inspector header still preview the screen.
    await pick(rectId);
    await waitFor(() => ui.evalJs(`getComputedStyle(document.getElementById("ctx-preview")).display === "none"`), "no context-bar Preview on a layer");
    await ui.evalJs(`document.querySelector('#right-head [data-action="preview"]').click()`);
    await ui.evalJs("document.activeElement.blur()");
    await ui.key("p");
    assert.deepEqual((await ui.evalJs("window.__opened")).slice(1), [[`/preview/${board}`, "_blank"], [`/preview/${board}`, "_blank"]]);

    // A blocked pop-up is explained.
    await ui.evalJs(`window.open = () => null`);
    await ui.key("p");
    await waitFor(() => ui.evalJs(`document.getElementById("toast").textContent.includes("blocked the preview tab")`), "pop-up blocked message");

    // The preview page itself: the screen at its width, live-reloading when the screen changes.
    await ui.evalJs(`(() => { const f = document.createElement("iframe"); f.id = "__pv"; f.style.cssText = "position:fixed;left:0;top:0;width:900px;height:700px;opacity:0;pointer-events:none"; f.src = "/preview/${board}"; document.body.append(f); })()`);
    const inner = (expr) => ui.evalJs(`(() => { try { const d = document.getElementById("__pv").contentDocument.getElementById("frame").contentDocument; return ${expr}; } catch { return null; } })()`);
    await waitFor(() => inner(`Boolean(d.querySelector('[data-layer="${rectId}"]'))`), "preview frame shows the screen");
    await waitFor(() => ui.evalJs(`document.getElementById("__pv").contentDocument.getElementById("live").textContent.includes("Live")`), "preview is live");
    const boardWidth = (await nodeBy((n) => n.id === board)).styles.width;
    assert.equal(await ui.evalJs(`document.getElementById("__pv").contentDocument.getElementById("frame").offsetWidth + "px"`), boardWidth);
    const label = await nodeBy((n) => n.parentId === board && n.tag === "p");
    await fetch(`${B}/api/nodes/${label.id}`, { method: "PATCH", headers: { "content-type": "application/json" }, body: JSON.stringify({ text: "Live preview text" }) });
    await waitFor(() => inner(`d.body.textContent.includes("Live preview text")`), "preview reloads after an edit");
    await ui.evalJs(`document.getElementById("__pv").contentDocument.getElementById("w-fill").click()`);
    // Fills the preview window's content area (a vertical scrollbar may take a few pixels).
    await waitFor(() => ui.evalJs(`(() => { const d = document.getElementById("__pv").contentDocument; return d.getElementById("frame").offsetWidth === d.getElementById("main").clientWidth && d.getElementById("frame").offsetWidth > 850; })()`), "Fill window stretches the frame");
    await waitFor(() => inner(`d.querySelector('[data-layer="${board}"]').offsetWidth === d.documentElement.clientWidth`), "the screen fills the frame");
    await fetch(`${B}/api/nodes/${label.id}`, { method: "PATCH", headers: { "content-type": "application/json" }, body: JSON.stringify({ text: label.text }) });
    await ui.evalJs(`document.getElementById("__pv").remove(); delete window.open; window.__opened = null`);
    await synced();
  });

  await t.test("text inspector: font size, weight, alignment and text area", async () => {
    await ui.evalJs(`select(${JSON.stringify(textId)})`);
    const st = async () => (await nodeBy((n) => n.id === textId));
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector input[data-style="fontSize"]'); el.value = "28"; el.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    await waitFor(async () => (await st()).styles.fontSize === "28px", "font size");
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector select[data-style="fontWeight"]'); el.value = "700"; el.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    await waitFor(async () => (await st()).styles.fontWeight === "700", "weight");
    await ui.evalJs(`document.querySelector('#inspector [data-action="textAlign"][data-v="center"]').click()`);
    await waitFor(async () => (await st()).styles.textAlign === "center", "align");
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector textarea[data-field="text"]'); el.value = "Edited in inspector"; el.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    await waitFor(async () => (await st()).text === "Edited in inspector", "text area");
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector input[data-style="fontFamily"]'); el.value = "Geist Mono"; el.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    await waitFor(async () => (await st()).styles.fontFamily === "'Geist Mono', ui-monospace, monospace", "font family stack");
  });

  await t.test("context bar: + Flex, Duplicate and Copy HTML", async () => {
    await ui.evalJs(`select(${JSON.stringify(rectId)})`);
    await waitFor(() => ui.evalJs(`getComputedStyle(document.getElementById("ctx-bar")).display === "flex"`), "context bar visible");
    const flexBtn = await rect("#ctx-flex");
    await ui.click(flexBtn.cx, flexBtn.cy);
    await waitFor(async () => (await nodeBy((n) => n.id === rectId)).styles.display === "flex", "ctx flex");
    const count = (await nodes()).length;
    const dupBtn = await rect('#ctx-bar [data-ctx="duplicate"]');
    await ui.click(dupBtn.cx, dupBtn.cy);
    await waitFor(async () => (await nodes()).length > count, "ctx duplicate");
    await waitFor(async () => (await uiSel()) !== rectId, "duplicate selected");
    await pick(rectId);
    const copyBtn = await rect('#ctx-bar [data-ctx="copy"]');
    await ui.click(copyBtn.cx, copyBtn.cy);
    const clip = await waitFor(() => ui.evalJs("navigator.clipboard.readText().catch(() => '')"), "clipboard");
    assert.match(clip, new RegExp(`class="layer-${rectId}"`));
  });

  // ---------------------------------------------------------------- layers panel
  await t.test("layers: click selects, twist collapses, double-click renames, filter finds", async () => {
    const row = await rect(`#layers .row[data-id="${textId}"]`);
    await ui.click(row.cx, row.cy);
    assert.equal(await uiSel(), textId);
    await ui.click(row.x + 40, row.cy, 2);
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#layers .row input'))`), "rename input");
    await ui.evalJs(`document.querySelector('#layers .row input').select()`);
    await ui.type("Headline");
    await ui.key("Enter");
    await waitFor(async () => (await nodeBy((n) => n.id === textId)).name === "Headline", "renamed in layers");

    await ui.evalJs(`select(null)`);
    const twist = await rect(`#layers .row[data-id="${board}"] [data-twist]`);
    await ui.click(twist.cx, twist.cy);
    assert.equal(await ui.evalJs(`Boolean(document.querySelector('#layers .row[data-id="${textId}"]'))`), false, "collapsed");
    await ui.click(twist.cx, twist.cy);
    assert.equal(await ui.evalJs(`Boolean(document.querySelector('#layers .row[data-id="${textId}"]'))`), true, "expanded");

    await ui.key("f", 2);
    assert.equal(await ui.evalJs("document.activeElement.id"), "layer-filter");
    await ui.type("headl");
    assert.deepEqual(await ui.evalJs(`[...document.querySelectorAll('#layers .row')].map((r) => r.dataset.id)`), [textId]);
    await ui.key("Escape");
    assert.ok((await ui.evalJs(`document.querySelectorAll('#layers .row').length`)) > 1, "Escape clears the filter");
  });

  await t.test("layers: drag to reorder; artboards cannot be nested", async () => {
    const dnd = (fromId, toId, frac) => ui.evalJs(`(() => {
      const from = document.querySelector('#layers .row[data-id="${fromId}"]'), to = document.querySelector('#layers .row[data-id="${toId}"]');
      const r = to.getBoundingClientRect(), dt = new DataTransfer(), y = r.top + r.height * ${frac};
      from.dispatchEvent(new DragEvent("dragstart", { bubbles: true, dataTransfer: dt }));
      to.dispatchEvent(new DragEvent("dragover", { bubbles: true, cancelable: true, dataTransfer: dt, clientY: y }));
      to.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer: dt, clientY: y }));
      from.dispatchEvent(new DragEvent("dragend", { bubbles: true, dataTransfer: dt }));
    })()`);
    const kids0 = (await nodeBy((n) => n.id === board)).children;
    const last = kids0[kids0.length - 1];
    await dnd(last, kids0[0], 0.1);
    await waitFor(async () => (await nodeBy((n) => n.id === board)).children[0] === last, "moved to the top");

    const second = await mcp(B, "create_artboard", { name: "Second board" });
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#layers .row[data-id="${second.id}"]'))`), "second board row");
    await dnd(second.id, board, 0.5);
    await settle();
    assert.equal((await nodeBy((n) => n.id === second.id)).parentId, (await state()).rootId, "an artboard dropped on another artboard stays top-level");
    await mcp(B, "delete_nodes", { nodeIds: [second.id] });
  });

  // ---------------------------------------------------------------- view
  await t.test("zoom: Ctrl+wheel, zoom menu, Shift+0/1/2, HUD fit; pan with Hand and Space", async () => {
    const z = () => ui.evalJs("view.z");
    await ui.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: 700, y: 400, deltaX: 0, deltaY: -200, modifiers: 2 });
    await waitFor(async () => (await z()) > 1.2, "ctrl+wheel zooms in");
    await ui.key("0", 8);
    assert.equal(await z(), 1, "Shift+0 → 100%");
    const zb = await rect("#zoom-btn");
    await ui.click(zb.cx, zb.cy);
    const zin = await rect('#zoom-menu [data-zoom="in"]');
    await ui.click(zin.cx, zin.cy);
    assert.equal(await z(), 1.25);
    // Escape closes the zoom menu, like the Export and project menus.
    await ui.click(zb.cx, zb.cy);
    await waitFor(() => ui.evalJs(`!document.getElementById("zoom-menu").hidden`), "zoom menu open");
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("zoom-menu").hidden`), "Escape closes the zoom menu");
    await ui.key("1", 8);
    const fitZ = await z();
    assert.ok(fitZ > 0 && fitZ <= 1, `Shift+1 fits (z=${fitZ})`);
    await ui.evalJs(`select(${JSON.stringify(rectId)})`);
    await ui.key("2", 8);
    assert.ok((await z()) > fitZ, "Shift+2 zooms to the selection");
    const hud = await rect("#hud-fit");
    await ui.click(hud.cx, hud.cy);
    assert.equal(await z(), fitZ);

    const v0 = await ui.evalJs("({ x: view.x, y: view.y })");
    await ui.key("h");
    await ui.drag(300, 700, 360, 740);
    const v1 = await ui.evalJs("({ x: view.x, y: view.y })");
    assert.deepEqual([Math.round(v1.x - v0.x), Math.round(v1.y - v0.y)], [60, 40], "hand tool pans");
    await ui.key("v");
    await ui.send("Input.dispatchKeyEvent", { type: "keyDown", key: " ", code: "Space", windowsVirtualKeyCode: 32, text: " " });
    await ui.drag(300, 700, 280, 690);
    await ui.send("Input.dispatchKeyEvent", { type: "keyUp", key: " ", code: "Space", windowsVirtualKeyCode: 32 });
    const v2 = await ui.evalJs("({ x: view.x, y: view.y })");
    assert.deepEqual([Math.round(v2.x - v1.x), Math.round(v2.y - v1.y)], [-20, -10], "space+drag pans");
    assert.equal(await ui.evalJs("tool"), "select");
  });

  await t.test("Ctrl+\\ hides and shows the studio UI", async () => {
    await ui.key("\\", 2);
    assert.equal(await ui.evalJs(`app.classList.contains("ui-hidden")`), true);
    const show = await rect("#show-ui");
    await ui.click(show.cx, show.cy);
    assert.equal(await ui.evalJs(`app.classList.contains("ui-hidden")`), false);
  });

  // ---------------------------------------------------------------- command palette
  await t.test("command palette: Ctrl+K, search, arrow + Enter runs, Escape closes", async () => {
    await ui.evalJs("select(null)");
    await ui.key("k", 2);
    assert.equal(await ui.evalJs(`document.getElementById("cmdk").hidden`), false);
    await ui.type("headline");
    await ui.key("Enter");
    assert.equal(await ui.evalJs(`document.getElementById("cmdk").hidden`), true);
    assert.equal(await uiSel(), textId, "running a layer entry selects it");
    await ui.key("k", 2);
    await ui.type("tool rect");
    await ui.key("Enter");
    assert.equal(await ui.evalJs("tool"), "rect");
    await ui.key("v");
    await ui.key("k", 2);
    await ui.key("Escape");
    assert.equal(await ui.evalJs(`document.getElementById("cmdk").hidden`), true);
  });

  // ---------------------------------------------------------------- pages
  await t.test("pages: add, switch, rename, delete (with confirm)", async () => {
    const first = (await state()).rootId;
    await ui.evalJs(`document.getElementById("add-page").click()`);
    const page2 = await waitFor(async () => { const s = await state(); return s.pages.length === 2 && s.rootId !== first ? s.rootId : null; }, "page added + current");
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#pages .page-row").length === 2`), "page rows");
    const row1 = await rect(`#pages .page-row[data-page="${first}"]`);
    await ui.click(row1.cx - 40, row1.cy);
    await waitFor(async () => (await state()).rootId === first, "switched back");
    const row2 = await rect(`#pages .page-row[data-page="${page2}"] .nm`);
    await ui.click(row2.cx, row2.cy, 2);
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector("#pages input"))`), "page rename input");
    await ui.evalJs(`document.querySelector("#pages input").select()`);
    await ui.type("Mobile");
    await ui.key("Enter");
    await waitFor(async () => (await state()).nodes[page2]?.name === "Mobile", "page renamed");
    await ui.evalJs("window.confirm = () => true");
    await ui.evalJs(`document.querySelector('[data-del-page="${page2}"]').click()`);
    await waitFor(async () => (await state()).pages.length === 1, "page deleted");
  });

  await t.test("page panel: background chips, Google font add/remove, font upload, MCP copy", async () => {
    await ui.evalJs("select(null)");
    await settle();
    await ui.evalJs(`document.querySelector('[data-action="page-bg"][data-bg="#282828"]').click()`);
    await waitFor(async () => { const s = await state(); return s.nodes[s.rootId].styles.backgroundColor === "#282828"; }, "dark page");
    await ui.evalJs(`document.querySelector('[data-action="page-bg"][data-bg="#eef2f6"]').click()`);

    await ui.evalJs(`(() => { document.getElementById("google-family").value = "Inter"; document.querySelector('[data-action="add-google"]').click(); })()`);
    const inter = await waitFor(async () => (await (await fetch(`${B}/api/fonts`)).json()).find((f) => f.family === "Inter"), "Google font added");
    await waitFor(() => ui.evalJs(`[...document.querySelectorAll("#inspector .font-row .fam")].some((e) => e.textContent === "Inter")`), "font listed");

    const ttf = Buffer.alloc(64);
    ttf.writeUInt32BE(0x00010000, 0);
    const fontPath = path.join(srv.dataDir, "Brand-Bold.ttf");
    await fs.writeFile(fontPath, ttf);
    const { root } = await ui.send("DOM.getDocument", { depth: -1, pierce: true });
    const { nodeId } = await ui.send("DOM.querySelector", { nodeId: root.nodeId, selector: "#font-file" });
    await ui.send("DOM.setFileInputFiles", { nodeId, files: [fontPath] });
    await ui.evalJs(`document.getElementById("font-file").dispatchEvent(new Event("change", { bubbles: true }))`);
    await waitFor(async () => (await (await fetch(`${B}/api/fonts`)).json()).some((f) => f.family === "Brand" && f.weight === 700), "font uploaded");

    await ui.evalJs("window.confirm = () => true");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('[data-action="remove-font"][data-id="${inter.id}"]'))`), "remove button");
    await ui.evalJs(`document.querySelector('[data-action="remove-font"][data-id="${inter.id}"]').click()`);
    await waitFor(async () => !(await (await fetch(`${B}/api/fonts`)).json()).some((f) => f.id === inter.id), "font removed");

    await ui.evalJs(`document.querySelector('[data-action="copy-mcp"]').click()`);
    await waitFor(async () => (await ui.evalJs("navigator.clipboard.readText().catch(() => '')")) === `claude mcp add --transport http weft ${B}/mcp`, "MCP command copied");
  });

  await t.test("export: page Copy JSX and project ZIP download", async () => {
    await ui.evalJs(`document.querySelector('#inspector [data-action="copy"][data-format="jsx"]').click()`);
    await waitFor(async () => /export function/.test(await ui.evalJs("navigator.clipboard.readText().catch(() => '')")), "JSX copied");
    await ui.evalJs(`document.querySelector('#inspector [data-action="export-zip"][data-format="both"]').click()`);
    await waitFor(() => ui.evalJs(`document.getElementById("toast").textContent.startsWith("Exported")`), "zip exported toast");
    await waitFor(() => ui.downloads.some((f) => f.endsWith(".zip")), "zip download started");
  });

  // ---------------------------------------------------------------- projects
  await t.test("project menu: new, rename, duplicate, switch, delete", async () => {
    const projects = async () => (await fetch(`${B}/api/projects`)).json();
    const startId = (await state()).id;
    const openMenu = async () => { const b = await rect("#project-btn"); await ui.click(b.cx, b.cy); };

    await openMenu();
    await ui.evalJs(`document.querySelector('#project-menu [data-act="rename"]').click()`);
    await ui.evalJs(`document.getElementById("menu-input").select()`);
    await ui.type("Studio");
    await ui.key("Enter");
    await waitFor(async () => (await state()).name === "Studio", "renamed project");

    await openMenu();
    await ui.evalJs(`document.querySelector('#project-menu [data-act="duplicate"]').click()`);
    await waitFor(async () => (await projects()).some((p) => p.name === "Studio copy"), "duplicated project");

    await openMenu();
    await ui.evalJs(`document.querySelector('#project-menu [data-act="new"]').click()`);
    await ui.evalJs(`document.getElementById("menu-input").select()`);
    await ui.type("Fresh");
    await ui.key("Enter");
    await waitFor(async () => (await state()).name === "Fresh", "new project opened");
    await waitFor(() => ui.evalJs(`document.getElementById("project-name").textContent === "Fresh"`), "UI shows new project");

    await openMenu();
    await ui.evalJs(`document.querySelector('#project-menu [data-open="${startId}"]').click()`);
    await waitFor(async () => (await state()).id === startId, "switched project");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${board}"]'))`), "canvas shows the reopened project");

    const fresh = (await projects()).find((p) => p.name === "Fresh");
    await ui.evalJs(`document.querySelector('#project-menu [data-open="${fresh.id}"]')?.click() ?? (document.getElementById("project-btn").click(), document.querySelector('#project-menu [data-open="${fresh.id}"]').click())`);
    await waitFor(async () => (await state()).id === fresh.id, "opened Fresh");
    await openMenu();
    await ui.evalJs(`document.querySelector('#project-menu [data-act="delete"]').click()`);
    await ui.evalJs(`document.querySelector('#project-menu [data-ok]').click()`);
    await waitFor(async () => !(await projects()).some((p) => p.id === fresh.id), "deleted project");
    await waitFor(async () => (await state()).id !== fresh.id, "another project opens after deleting the active one");
    await waitFor(() => ui.evalJs(`document.getElementById("project-name").textContent !== "Fresh"`), "UI follows to the remaining project");
  });

  await t.test("dashboard: open, search, sort, list/grid, card menu, open project, back", async () => {
    await ui.key("p", 10);
    await waitFor(() => ui.evalJs(`!document.getElementById("dashboard").hidden`), "dashboard via Ctrl+Shift+P");
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#dash-content .dash-card").length >= 2`), "cards");
    await ui.evalJs(`(() => { const s = document.getElementById("dash-search"); s.value = "copy"; s.dispatchEvent(new Event("input", { bubbles: true })); })()`);
    assert.equal(await ui.evalJs(`document.querySelectorAll("#dash-content .dash-card").length`), 1);
    await ui.evalJs(`document.getElementById("dash-search-clear").click()`);
    await ui.evalJs(`(() => { const s = document.getElementById("dash-sort"); s.value = "name"; s.dispatchEvent(new Event("change", { bubbles: true })); })()`);
    const names = await ui.evalJs(`[...document.querySelectorAll("#dash-content .dash-name")].map((e) => e.textContent)`);
    assert.deepEqual(names, [...names].sort((a, b) => a.localeCompare(b)), "sorted by name");
    await ui.evalJs(`document.querySelector('[data-dash-view="list"]').click()`);
    assert.ok(await ui.evalJs(`document.querySelectorAll("#dash-content .dash-row").length >= 2`));
    await ui.evalJs(`document.querySelector('[data-dash-view="grid"]').click()`);

    const copyCard = await ui.evalJs(`[...document.querySelectorAll("#dash-content .dash-card")].find((c) => c.textContent.includes("Studio copy")).dataset.pid`);
    await ui.evalJs(`document.querySelector('[data-dash-menu="${copyCard}"]').click()`);
    await ui.evalJs(`document.querySelector('#dash-menu [data-dact="rename"]').click()`);
    await ui.evalJs(`document.getElementById("dash-modal-input").select()`);
    await ui.type("Archive");
    await ui.key("Enter");
    await waitFor(async () => (await (await fetch(`${B}/api/projects`)).json()).some((p) => p.name === "Archive"), "renamed from dashboard");
    await waitFor(() => ui.evalJs(`[...document.querySelectorAll("#dash-content .dash-name")].some((e) => e.textContent === "Archive")`), "dashboard refreshed");

    await ui.evalJs(`document.querySelector('[data-dash-menu="${copyCard}"]').click()`);
    await ui.evalJs(`document.querySelector('#dash-menu [data-dact="delete"]').click()`);
    await ui.evalJs(`document.getElementById("dash-modal-ok").click()`);
    await waitFor(async () => !(await (await fetch(`${B}/api/projects`)).json()).some((p) => p.id === copyCard), "deleted from dashboard");

    await ui.evalJs(`document.getElementById("dash-new").click()`);
    await ui.evalJs(`document.getElementById("dash-modal-input").select()`);
    await ui.type("From dashboard");
    await ui.key("Enter");
    await waitFor(async () => (await state()).name === "From dashboard", "created + opened from dashboard");
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "dashboard closes after creating");

    await ui.evalJs(`document.getElementById("dash-btn").click()`);
    const studio = (await (await fetch(`${B}/api/projects`)).json()).find((p) => p.name === "Studio");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#dash-content [data-open-project="${studio.id}"]'))`), "studio card");
    await ui.evalJs(`document.querySelector('#dash-content .dash-meta[data-open-project="${studio.id}"]').click()`);
    await waitFor(async () => (await state()).id === studio.id, "opened from card");
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "dashboard closed");
  });

  // ---------------------------------------------------------------- live sync with an agent
  await t.test("agent edits over MCP appear live, with selection focus and presence badges", async () => {
    const res = await mcp(B, "write_html", { parentId: board, html: `<div data-name="Agent card" style="position:absolute; left:10px; top:300px; width:120px; height:40px; background:#a7e66b">hi</div>` });
    const id = res.created[0].id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${id}"]'))`), "agent node rendered");
    // set_selection focuses the layer in the UI, which also expands its parent in the layers tree.
    await mcp(B, "set_selection", { nodeIds: [id] });
    await waitFor(async () => (await uiSel()) === id, "agent selection focused in UI");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#layers .row[data-id="${id}"] .mcp-badge'))`), "MCP badge in layers");
    await mcp(B, "finish_working_on_nodes");
    await waitFor(() => ui.evalJs(`!document.querySelector('#layers .mcp-badge')`), "badges cleared");
    // set_selection zooms to the layer on the next animation frame. Measure only once the view has stopped moving,
    // or the click can land where the layer used to be and deselect it instead.
    await waitFor(() => ui.evalJs(`new Promise((r) => { const w = document.getElementById("world"), t0 = w.style.transform;
      requestAnimationFrame(() => requestAnimationFrame(() => r(w.style.transform === t0))); })`), "view settled after agent zoom");
    const rr = await nodeRect(id);
    await ui.click(rr.cx, rr.cy);
    await waitFor(async () => (await (await fetch(`${B}/mcp`, {
      method: "POST", headers: { "content-type": "application/json", accept: "application/json, text/event-stream" },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "get_selection", arguments: {} } }),
    })).text()).includes(id), "UI selection visible to agents");
  });

  // ---------------------------------------------------------------- export menu, cmdk hl/tab, activity, cursors, comments
  await t.test("export menu: syntax preview, Ctrl C hint, layer count and ZIP slug", async () => {
    const res = await mcp(B, "write_html", { parentId: board, html: `<div data-name="Hero Card" style="position:absolute;left:16px;top:16px;width:180px;height:60px;background:#ffffff;border-radius:12px">Export me</div>` });
    const heroId = res.created[0].id;
    await pick(heroId);
    await ui.evalJs(`document.getElementById("export-btn").click()`);
    await waitFor(() => ui.evalJs(`!document.getElementById("export-menu").hidden`), "export menu open");
    const info = await ui.evalJs(`(() => {
      const m = document.getElementById("export-menu");
      return {
        hasTags: Boolean(m.querySelector(".exp-code .t")),
        hasNums: Boolean(m.querySelector(".exp-code .n")),
        hasStrs: Boolean(m.querySelector(".exp-code .s")),
        ctrlC: m.querySelector('[data-exp="copy-sel-html"] .exp-kbd')?.textContent,
        meta: m.querySelector(".exp-scope.subtle .exp-meta")?.textContent,
        dl: m.querySelector('[data-exp="download-zip"]')?.textContent?.trim(),
      };
    })()`);
    assert.ok(info.hasTags && info.hasNums && info.hasStrs, "syntax spans rendered");
    assert.equal(info.ctrlC, "Ctrl C");
    assert.match(info.meta, /layer/, "project layer count shown");
    assert.match(info.dl, /^Download [a-z0-9-]+\.zip$/, "slug filename trimmed");
    await ui.evalJs(`document.querySelector('#export-menu [data-exp-fmt="jsx"]').click()`);
    assert.equal(await ui.evalJs(`document.querySelector('#export-menu [data-exp-fmt="jsx"]').classList.contains("on")`), true);
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("export-menu").hidden`), "export menu closed on Escape");
  });

  await t.test("command palette: hl() entity escaping and Tab / Shift+Tab group cycling", async () => {
    const ampersand = await mcp(B, "write_html", { parentId: board, html: `<p data-name="Terms & Conditions">Legal &amp; copy</p>` });
    const ampId = ampersand.created[0].id;
    await waitFor(() => ui.evalJs(`Boolean(S?.nodes[${JSON.stringify(ampId)}])`), "ampersand node synced");
    await pick(null);
    await ui.key("k", 2);
    await waitFor(() => ui.evalJs(`!document.getElementById("cmdk").hidden`), "cmdk open");
    const beforeGroup = await ui.evalJs(`(() => {
      const on = document.querySelector(".cmdk-item.on");
      let p = on?.previousElementSibling;
      while (p && !p.classList.contains("cmdk-group")) p = p.previousElementSibling;
      return p?.textContent || "";
    })()`);
    await ui.key("Tab");
    const afterGroup = await ui.evalJs(`(() => {
      const on = document.querySelector(".cmdk-item.on");
      let p = on?.previousElementSibling;
      while (p && !p.classList.contains("cmdk-group")) p = p.previousElementSibling;
      return p?.textContent || "";
    })()`);
    assert.notEqual(afterGroup, beforeGroup, "Tab jumps to next group");
    await ui.key("Tab", 8);
    const backGroup = await ui.evalJs(`(() => {
      const on = document.querySelector(".cmdk-item.on");
      let p = on?.previousElementSibling;
      while (p && !p.classList.contains("cmdk-group")) p = p.previousElementSibling;
      return p?.textContent || "";
    })()`);
    assert.equal(backGroup, beforeGroup, "Shift+Tab jumps back to previous group");

    await ui.evalJs(`(() => { const i = document.getElementById("cmdk-input"); i.value = "& conditions"; i.dispatchEvent(new Event("input", { bubbles: true })); })()`);
    const labelHtml = await ui.evalJs(`document.querySelector(".cmdk-item .cmdk-label")?.innerHTML || ""`);
    assert.ok(labelHtml.includes("<mark>&amp;</mark>"), `expected clean highlighted entity in ${labelHtml}`);
    assert.ok(!labelHtml.includes("&<mark>amp</mark>"), "entity must not be corrupted by hl()");
    await ui.key("Escape");
  });

  await t.test("dashboard activity: live/ended agent sessions and revert to checkpoint", async () => {
    await mcp(B, "set_session_title", { text: "Polish Pricing Card" });
    await mcp(B, "write_html", { parentId: board, html: `<div data-name="Session Target" style="width:80px;height:30px">V1</div>` });
    await ui.key("p", 10);
    await waitFor(() => ui.evalJs(`!document.getElementById("dashboard").hidden`), "dashboard open");
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#dash-activity .dash-act-row").length >= 1`), "activity rows shown");
    const rowTitle = await ui.evalJs(`document.querySelector("#dash-activity .dash-act-info strong")?.textContent || ""`);
    assert.equal(rowTitle, "Polish Pricing Card");
    assert.equal(await ui.evalJs(`document.querySelector("#dash-activity .dash-act-pill.live")?.textContent`), "Live");
    await ui.evalJs(`document.querySelector('[data-act-filter="agent"]').click()`);
    assert.ok(await ui.evalJs(`document.querySelectorAll("#dash-activity .dash-act-row").length >= 1`), "agent filter matches active session");
    await ui.evalJs(`document.querySelector('[data-act-filter="all"]').click()`);
    await mcp(B, "finish_working_on_nodes");
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#dash-activity [data-act-revert]:not([disabled])'))`), "revert button enabled after agent finishes");
    await ui.evalJs(`document.querySelector('#dash-activity [data-act-revert]:not([disabled])').click()`);
    await waitFor(() => ui.evalJs(`document.getElementById("toast").textContent.includes("Reverted")`), "revert toast shown");
    await ui.evalJs(`document.getElementById("dash-back").click()`);
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "returned to editor");
  });

  await t.test("multi-agent presence: clean Paper artboard ring, scaled dot strip, follow button & top chip", async () => {
    const targetRes = await mcp(B, "write_html", { parentId: board, html: `<div data-name="Cursor Target" style="position:absolute;left:24px;top:360px;width:120px;height:40px">cursor</div>` });
    const tid = targetRes.created[0].id;
    const callAsAgent = async (agentKey, name, tool, args) => {
      const headers = { "content-type": "application/json", accept: "application/json, text/event-stream", "x-weft-client": agentKey };
      await fetch(`${B}/mcp`, { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name, version: "1" } } }) });
      const res = await fetch(`${B}/mcp`, { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/call", params: { name: tool, arguments: args } }) });
      const raw = await res.text();
      const line = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
      const body = JSON.parse(line ? line.slice(6) : raw);
      if (body.error || body.result?.isError) throw new Error(body.error?.message || "MCP call failed");
    };
    await callAsAgent("agent-primary", "Claude", "update_styles", { updates: [{ nodeIds: [tid], styles: { opacity: 0.95 } }] });
    await callAsAgent("agent-reader", "Reviewer", "get_node_info", { nodeIds: [tid] });
    await waitFor(() => ui.evalJs(`!document.getElementById("top-agent-chip").hidden && document.querySelectorAll("#top-agent-chip .agent-avatar").length >= 2 && Boolean(document.querySelector("#agents .agent-ab-ring"))`), "multi-agent chip avatars & active artboard ring visible");

    const uiState = await ui.evalJs(`(() => ({
      hasBox: Boolean(document.querySelector("#agents .agent-box")),
      hasCursor: Boolean(document.querySelector("#agents .agent-cursor")),
      dots: document.querySelectorAll("#agents .agent-dots i").length,
      followPressed: document.getElementById("follow-agent-btn")?.getAttribute("aria-pressed"),
    }))()`);
    assert.equal(uiState.hasBox, false, "no obstructive .agent-box overlay over layers");
    assert.equal(uiState.hasCursor, false, "no floating .agent-cursor over artboard");
    assert.equal(uiState.dots, 32, "2x16 dot-matrix strip rendered above active artboard");

    await ui.evalJs(`document.getElementById("follow-agent-btn").click()`);
    assert.equal(await ui.evalJs(`document.getElementById("follow-agent-btn").classList.contains("follow-on")`), true);
    await ui.evalJs(`document.getElementById("follow-agent-btn").click()`);
    await callAsAgent("agent-primary", "Claude", "finish_working_on_nodes", {});
    await callAsAgent("agent-reader", "Reviewer", "finish_working_on_nodes", {});
  });

  await t.test("comments: create, MCP readAt/reply with linked step, draft preservation, resolve toggle and orphan restore", async () => {
    const boxRes = await mcp(B, "write_html", { parentId: board, html: `<div data-name="Comment Target" style="position:absolute;left:30px;top:420px;width:140px;height:48px">commentable</div>` });
    const cidNode = boxRes.created[0].id;
    await pick(cidNode);
    await ui.evalJs(`openNewComment(${JSON.stringify(cidNode)})`);
    await waitFor(() => ui.evalJs(`!document.getElementById("comment-thread").hidden`), "draft comment composer open");

    await ui.type("Make this card pop");
    await ui.evalJs(`document.querySelector('#comment-thread [data-ct="send"]').click()`);
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#comment-pins .cmt-pin").length >= 1 && document.getElementById("comments-tab-count").textContent === "1"`), "comment pin and tab badge rendered");
    const cmtId = await ui.evalJs(`activeThreadId`);

    // markRead is opt-in (default false) so read-only agent loops don't silently bump readAt. Pass it here because
    // the rest of this test relies on the comment having moved to "read" after the agent sees it.
    const listed = await mcp(B, "get_comments", { markRead: true });
    const found = listed.find((x) => x.id === cmtId);
    assert.equal(found.status, "read");
    assert.ok(found.readAt, "readAt timestamp recorded");

    await ui.evalJs(`(() => { const ta = document.getElementById("ct-input"); ta.focus(); ta.value = "Draft reply in progress"; })()`);
    await mcp(B, "reply_to_comment", { id: cmtId, text: "Updated padding and contrast", linkStep: true });

    await waitFor(() => ui.evalJs(`document.querySelectorAll("#comment-thread .ct-msg").length === 2`), "agent reply appeared via SSE");
    const draftAfter = await ui.evalJs(`document.getElementById("ct-input")?.value`);
    assert.equal(draftAfter, "Draft reply in progress", "SSE comments update must not wipe user draft in #ct-input");
    assert.ok(await ui.evalJs(`document.getElementById("toast").textContent.includes("replied to your comment")`), "reply toast shown");
    assert.match(await ui.evalJs(`document.querySelector("#comment-thread .ct-link code")?.textContent || ""`), /· step \d+/, "linkedStep shows step number");

    await ui.evalJs(`document.querySelector('#right-tabs [data-tab="comments"]').click()`);
    await waitFor(() => ui.evalJs(`!document.getElementById("comments-panel").hidden && document.querySelectorAll("#comments-panel .cmt-row").length >= 1`), "comments panel populated");
    await ui.evalJs(`document.querySelector('#comment-thread [data-ct="resolve"]').click()`);
    await waitFor(() => ui.evalJs(`document.getElementById("comment-thread").hidden && document.querySelectorAll("#comment-pins .cmt-pin").length === 0`), "resolved pin hidden by default");
    await ui.evalJs(`document.getElementById("show-resolved-pins").click()`);
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#comment-pins .cmt-pin.resolved").length === 1`), "resolved pin shown when checkbox checked");

    const orphanNodeRes = await mcp(B, "write_html", { parentId: board, html: `<div data-name="Orphan Banner" style="position:absolute;left:30px;top:490px;width:140px;height:36px">bye</div>` });
    const orphanNodeId = orphanNodeRes.created[0].id;
    await fetch(`${B}/api/comments`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ nodeId: orphanNodeId, text: "Check alignment" }) });
    // The user deletes the layer (an agent's delete would move the thread to the parent instead).
    await fetch(`${B}/api/nodes/${orphanNodeId}`, { method: "DELETE" });
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector("#comments-panel .cmt-row.orphaned .cmt-del"))`), "orphaned comment badge shown");
    assert.equal(await ui.evalJs(`document.querySelector("#comments-panel .cmt-row.orphaned strong.del")?.textContent`), "Orphan Banner");
    assert.match(await ui.evalJs(`document.querySelector("#comments-panel .cmt-row.orphaned .cmt-del")?.title || ""`), /Removed in step \d+/);
    await ui.evalJs(`document.querySelector('#comments-panel [data-restore-orphan]').click()`);
    await waitFor(() => ui.evalJs(`!document.querySelector("#comments-panel .cmt-row.orphaned")`), "Restore recovers deleted layer & clears orphan state");
  });
  await t.test("multi-select: marquee, Shift+click, move together, nudge, duplicate, delete, Ctrl+A", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Multi", width: 600, height: 400 });
    const made = await mcp(B, "write_html", { parentId: ab.id, html: [
      `<div data-name="Box A" style="position:absolute;left:200px;top:60px;width:80px;height:60px;background:#36f"></div>`,
      `<div data-name="Box B" style="position:absolute;left:320px;top:60px;width:80px;height:60px;background:#f60"></div>`,
      `<div data-name="Box C" style="position:absolute;left:200px;top:260px;width:80px;height:60px;background:#0a0"></div>`,
    ].join("") });
    const [A, Bx, C] = made.created.map((c) => c.id);
    const multi = () => ui.evalJs(`JSON.stringify(window.weft ? (${"window.__multi = document.querySelectorAll('#world .is-selected').length"}, [...document.querySelectorAll('#world .is-selected')].map((e) => e.dataset.nodeId).sort()) : [])`).then(JSON.parse);
    const styles = async (id) => (await nodeBy((n) => n.id === id)).styles;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${C}"]'))`), "boxes on the canvas");
    await pick(ab.id);
    await ui.key("2", 8); // Shift+2: zoom to the artboard
    await settle();
    await ui.key("Escape");
    await waitFor(async () => (await uiSel()) === null, "nothing selected");

    // Marquee from the artboard's background over A and B (not C) selects those two.
    let a = await nodeRect(A), b = await nodeRect(Bx);
    const board = await nodeRect(ab.id);
    await ui.drag(board.x + 8, board.y + 8, b.x + b.w + 10, b.y + b.h + 10);
    await waitFor(async () => JSON.stringify(await multi()) === JSON.stringify([A, Bx].sort()), "A and B selected by the marquee");
    assert.equal(await ui.evalJs(`document.getElementById("sel-box").classList.contains("multi")`), true, "one box around both, without handles");
    assert.equal(await ui.evalJs(`[...document.querySelectorAll("#multi-boxes .multi-box")].filter((e) => e.style.display !== "none").length`), 2);
    assert.match(await ui.evalJs(`document.querySelector("#inspector .sec-h")?.textContent || ""`), /2 layers selected/);
    assert.equal(await ui.evalJs(`document.querySelector("#right-head .right-title").textContent`), "2 layers");
    assert.equal(await ui.evalJs(`document.querySelector('#right-head [data-action="preview"]')`), null, "no Preview for several layers");
    assert.equal(await ui.evalJs(`getComputedStyle(document.getElementById("ctx-bar")).display`), "flex");
    assert.equal(await ui.evalJs(`Boolean(document.querySelector('#ctx-bar [data-ctx="align-left"]'))`), true, "multi-select ctx-bar shows align tools");

    // Dragging one of them moves both, as one undo step.
    // Counted by id: the history is capped, so its length can stay the same when a step is added.
    const before = new Set((await (await fetch(`${B}/api/history`)).json()).entries.map((e) => e.id));
    a = await nodeRect(A);
    const z = await ui.evalJs("view.z");
    await ui.drag(a.cx, a.cy, a.cx + 40 * z, a.cy + 20 * z);
    await waitFor(async () => (await styles(A)).left === "240px" && (await styles(Bx)).left === "360px", "both moved");
    assert.equal((await styles(A)).top, "80px");
    assert.equal((await styles(Bx)).top, "80px");
    assert.equal((await styles(C)).left, "200px", "C stayed");
    const hist = (await (await fetch(`${B}/api/history`)).json()).entries;
    assert.equal(hist.filter((e) => !before.has(e.id)).length, 1, "one history entry for the move");
    assert.match(JSON.stringify(hist.at(-1)), /2 layers/);

    // Shift+click adds C, then takes B out.
    const shiftClick = async (r) => { await ui.move(r.cx, r.cy); await ui.mouse("mousePressed", r.cx, r.cy, { modifiers: 8 }); await ui.mouse("mouseReleased", r.cx, r.cy, { modifiers: 8 }); };
    await shiftClick(await nodeRect(C));
    await waitFor(async () => (await multi()).length === 3, "C added");
    await shiftClick(await nodeRect(Bx));
    await waitFor(async () => JSON.stringify(await multi()) === JSON.stringify([A, C].sort()), "B taken out");

    // Arrow keys nudge everything selected.
    await ui.key("ArrowRight");
    await waitFor(async () => (await styles(A)).left === "241px" && (await styles(C)).left === "201px", "nudged together");
    assert.equal((await styles(Bx)).left, "360px");

    // Ctrl+D duplicates both and selects the copies; Delete removes them; one undo brings both back.
    await ui.key("d", 2);
    await waitFor(async () => { const m = await multi(); return m.length === 2 && !m.includes(A) && !m.includes(C); }, "copies selected");
    const copies = await multi();
    await ui.key("Delete");
    await waitFor(async () => !(await nodeBy((n) => copies.includes(n.id))), "copies deleted");
    assert.equal(await uiSel(), null);
    await ui.key("z", 2);
    await waitFor(async () => (await nodes()).filter((n) => copies.includes(n.id)).length === 2, "one undo restores both copies");

    // Ctrl+A selects the layers at the same level; Escape clears.
    await pick(A);
    await ui.key("a", 2);
    await waitFor(async () => (await multi()).length === (await nodes()).filter((n) => n.parentId === ab.id).length, "all siblings selected");
    await ui.key("Escape");
    await waitFor(async () => (await multi()).length === 0, "cleared");

    // Shift+click in the Layers panel toggles a layer into the selection.
    await pick(A);
    await ui.evalJs(`document.querySelector('#layers .row[data-id="${C}"]').dispatchEvent(new MouseEvent("click", { bubbles: true, shiftKey: true }))`);
    await waitFor(async () => JSON.stringify(await multi()) === JSON.stringify([A, C].sort()), "row Shift+click adds C");
    assert.equal(await ui.evalJs(`document.querySelectorAll("#layers .row.sel").length`), 2);

    // From empty canvas the marquee selects artboards.
    await ui.key("Escape");
    const ab2 = await nodeRect(ab.id);
    await ui.drag(ab2.x - 30, ab2.y + ab2.h + 30, ab2.x + 40, ab2.y + ab2.h - 40);
    await waitFor(async () => (await multi()).includes(ab.id) || (await uiSel()) === ab.id, "artboard selected by a marquee from empty canvas");
    await ui.key("Escape");
    await mcp(B, "delete_nodes", { nodeIds: [ab.id] });
  });

  await t.test("smart guides & auto-alignment: HUD toggle, center snap, Ctrl bypass, align/distribute & undo", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Align Test", x: 1800, y: 0, width: 400, height: 300 });
    const made = await mcp(B, "write_html", {
      parentId: ab.id,
      html: [
        `<div style="position:absolute;left:20px;top:40px;width:80px;height:40px;background:#e2e8f0">C1</div>`,
        `<div style="position:absolute;left:147px;top:120px;width:100px;height:40px;background:#cbd5e1">C2</div>`,
        `<div style="position:absolute;left:300px;top:64px;width:80px;height:40px;background:#94a3b8">C3</div>`,
      ].join(""),
    });
    const [c1, c2, c3] = made.created.map((x) => x.id);
    const styles = async (id) => (await nodeBy((n) => n.id === id)).styles;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${c3}"]'))`), "align test layers on canvas");
    await pick(ab.id);
    await ui.key("2", 8); // Shift+2 zoom to artboard
    await settle();

    // HUD Guides toggle + Alt+Shift+G
    assert.equal(await ui.evalJs(`document.getElementById("guides-btn").classList.contains("snap-on")`), true);
    await ui.evalJs(`document.getElementById("guides-btn").click()`);
    await waitFor(() => ui.evalJs(`!document.getElementById("guides-btn").classList.contains("snap-on")`), "guides toggled off");
    await ui.key("g", 9); // Alt (1) + Shift (8) + G
    await waitFor(() => ui.evalJs(`document.getElementById("guides-btn").classList.contains("snap-on")`), "guides toggled back on with Alt+Shift+G");

    // Drag C2 near parent center (left 147 -> +3 -> 150) and inspect SVG guide overlay mid-drag
    await pick(c2);
    const z = await ui.evalJs("view.z");
    let r2 = await nodeRect(c2);
    await ui.move(r2.cx, r2.cy);
    await ui.mouse("mousePressed", r2.cx, r2.cy);
    await ui.move(r2.cx + 3 * z, r2.cy, 1);
    await sleep(60);
    const overlayState = await ui.evalJs(`(() => ({
      display: getComputedStyle(document.getElementById("guides-overlay")).display,
      lines: document.querySelectorAll("#guides-svg line").length,
      centerText: document.querySelector("#guides-badges .guide-pill.center")?.textContent || "",
    }))()`);
    assert.equal(overlayState.display, "block", "smart guide overlay shown while dragging");
    assert.ok(overlayState.lines >= 1, "SVG snap line rendered");
    assert.equal(overlayState.centerText, "Page center");
    await ui.mouse("mouseReleased", r2.cx + 3 * z, r2.cy);
    await waitFor(async () => (await styles(c2)).left === "150px", "C2 snapped to parent horizontal center");

    // Ctrl+drag bypasses snapping (press first, then hold Ctrl during drag)
    r2 = await nodeRect(c2);
    await ui.move(r2.cx, r2.cy);
    await ui.mouse("mousePressed", r2.cx, r2.cy);
    for (let i = 1; i <= 4; i++) {
      await ui.send("Input.dispatchMouseEvent", { type: "mouseMoved", x: r2.cx + (3 * z * i) / 4, y: r2.cy, button: "left", buttons: 1, modifiers: 2 });
      await sleep(16);
    }
    await ui.mouse("mouseReleased", r2.cx + 3 * z, r2.cy, { modifiers: 2 });
    await waitFor(async () => (await styles(c2)).left === "153px", "Ctrl+drag bypassed center snap");

    // Multi-select C1, C2, C3 -> Context Bar Align Top & Distribute H + Undo
    await pick(c1);
    await ui.key("a", 2);
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#world .is-selected").length === 3`), "3 layers selected");
    await ui.evalJs(`document.querySelector('#ctx-bar [data-ctx="align-top"]').click()`);
    await waitFor(async () => (await styles(c2)).top === "40px" && (await styles(c3)).top === "40px", "all aligned to top");
    await ui.evalJs(`document.querySelector('#ctx-bar [data-ctx="distribute-h"]').click()`);
    await waitFor(async () => (await styles(c2)).left === "150px", "evenly distributed horizontally");
    await ui.key("z", 2); // Ctrl+Z undoes distribute in 1 step
    await waitFor(async () => (await styles(c2)).left === "153px", "one undo restores pre-distribute position");

    // Inspector Artboard scope -> Align Middle
    await ui.evalJs(`document.querySelector('#inspector [data-action="align-scope"][data-scope="parent"]').click()`);
    await waitFor(() => ui.evalJs(`document.querySelector('#inspector [data-action="align-scope"][data-scope="parent"]').classList.contains("on")`), "scope switched to Artboard");
    await ui.evalJs(`document.querySelector('#inspector [data-action="align-op"][data-op="middle"]').click()`);
    await waitFor(async () => (await styles(c1)).top === "130px" && (await styles(c2)).top === "130px" && (await styles(c3)).top === "130px", "aligned middle to artboard");

    await ui.key("Escape");
    await mcp(B, "delete_nodes", { nodeIds: [ab.id] });
  });

  await t.test("progressive MCP agent loading: clean blank canvas, dot strip scaling on zoom-out, ring & cleanup", async () => {
    const startPage = await ui.evalJs("S.rootId");
    const emptyPg = await mcp(B, "create_page", { name: "Loading Empty Page" });
    await waitFor(() => ui.evalJs(`S?.rootId === ${JSON.stringify(emptyPg.id)}`), "switched to empty page");
    await mcp(B, "finish_working_on_nodes", {});
    await waitFor(() => ui.evalJs("!document.getElementById(\"empty-onboarding\").hidden"), "onboarding shown on blank page");

    const callNamed = async (tool, args = {}) => {
      const headers = { "content-type": "application/json", accept: "application/json, text/event-stream", "x-weft-client": "loading-agent" };
      await fetch(`${B}/mcp`, { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "Claude", version: "1" } } }) });
      const res = await fetch(`${B}/mcp`, { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/call", params: { name: tool, arguments: args } }) });
      const raw = await res.text();
      const line = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
      const body = JSON.parse(line ? line.slice(6) : raw);
      if (body.error || body.result?.isError) throw new Error(body.error?.message || "MCP call failed");
      return JSON.parse(body.result.content[0].text);
    };

    // 1. Pre-layer MCP call activates topbar pill while keeping blank canvas free of any ghost card
    await callNamed("update_root_css", { css: ":root { --brand: #d96b43; }" });
    await waitFor(() => ui.evalJs(`(() => {
      const chip = document.getElementById("top-agent-chip");
      const ghost = document.querySelector("#agents .agent-ghost");
      const onb = document.getElementById("empty-onboarding");
      return Boolean(chip && !chip.hidden && !ghost && onb?.hidden);
    })()`), "top chip shown without canvas ghost card on node-less MCP call");
    const preState = await ui.evalJs(`({
      status: document.getElementById("agent-status")?.textContent,
      pill: document.querySelector("#top-agent-chip .agent-live-pill")?.textContent,
    })`);
    assert.equal(preState.status, "MCP · active");
    assert.match(preState.pill || "", /Setting tokens/);

    // 2. Artboard scaffold renders dot strip above artboard + crisp perimeter ring (no shimmer/pill covering artboard)
    const ab = await callNamed("create_artboard", { name: "Hero Shell", width: 800, height: 500, styles: { backgroundColor: "#ffffff" } });
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector("#agents .agent-ab-ring")) && document.querySelectorAll("#agents .agent-dots i").length === 32`), "dot strip and artboard ring rendered on empty artboard");
    const scaffoldInfo = await ui.evalJs(`({
      hasShimmer: Boolean(document.querySelector("#agents .agent-shimmer")),
      hasBox: Boolean(document.querySelector("#agents .agent-box")),
      toolText: document.querySelector("#top-agent-chip .agent-live-tool")?.textContent,
    })`);
    assert.equal(scaffoldInfo.hasShimmer, false, "no shimmer card covering artboard");
    assert.equal(scaffoldInfo.hasBox, false, "no box overlay covering artboard");
    assert.equal(scaffoldInfo.toolText, "create_artboard", "topbar pill shows active MCP tool name");

    // 2b. start_section draws a plain outlined box for just the next section in the layout itself, at the top of the empty artboard
    await callNamed("start_section", { parentId: ab.id, name: "Hero", height: 200 });
    const abSel = `'#world [data-node-id=' + JSON.stringify(${JSON.stringify(ab.id)}) + ']'`;
    await waitFor(() => ui.evalJs(`document.querySelectorAll("#world .weft-pending").length === 1`), "wireframe for the next section");
    const ph = await ui.evalJs(`(() => {
      const ab = document.querySelector(${abSel});
      const el = ab.querySelector(":scope > .weft-pending");
      const p = el.getBoundingClientRect(), a = ab.getBoundingClientRect();
      return { inLayout: Boolean(el), name: el.dataset.pendingFor,
        pill: document.querySelector("#top-agent-chip .agent-live-pill")?.textContent, overlay: Boolean(document.querySelector("#agents .agent-shimmer, #agents .agent-box")),
        top: p.top - a.top, w: p.width - a.width, h: p.height / view.z, layers: S.nodes[${JSON.stringify(ab.id)}].children.length };
    })()`);
    assert.equal(ph.name, "Hero");
    assert.equal(ph.overlay, false, "no overlay card");
    assert.equal(ph.layers, 0, "the wireframe is not a layer");
    assert.match(ph.pill || "", /Starting Hero/);
    assert.ok(Math.abs(ph.top) < 2 && Math.abs(ph.w) < 2 && Math.abs(ph.h - 200) < 2, `wireframe fills the artboard top: ${JSON.stringify(ph)}`);

    // 3. write_html streams children cleanly without canvas overlays or toast spam, and dot strip scales down on zoom-out so it never overflows artboard width
    const wrote = await callNamed("write_html", { parentId: ab.id, html: `<div data-name="Hero" style="padding:32px;font-size:24px;color:#111318">Ready</div>` });
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id=' + JSON.stringify(${JSON.stringify(wrote.created[0].id)}) + ']'))`), "streamed child rendered");
    await waitFor(() => ui.evalJs(`!document.querySelector("#world .weft-pending")`), "write_html replaces the wireframe");
    // The new layers build in: outline of their box first, then their content, then plain layers again.
    const heroSel = `'#world [data-node-id=' + JSON.stringify(${JSON.stringify(wrote.created[0].id)}) + ']'`;
    await waitFor(() => ui.evalJs(`document.querySelector(${heroSel})?.classList.contains("wn-mcp-wire") || document.querySelector(${heroSel})?.classList.contains("wn-mcp-reveal")`), "new layer starts as an outline");
    await waitFor(() => ui.evalJs(`(() => { const el = document.querySelector(${heroSel}); return Boolean(el) && !el.classList.contains("wn-mcp-wire") && !el.classList.contains("wn-mcp-reveal") && getComputedStyle(el).color !== "rgba(0, 0, 0, 0)"; })()`), "content filled in");
    // The next wireframe goes below what is already there.
    await callNamed("start_section", { parentId: ab.id, name: "Features", height: 120 });
    await waitFor(() => ui.evalJs(`(() => {
      const p = document.querySelector("#world .weft-pending")?.getBoundingClientRect();
      const hero = document.querySelector('#world [data-node-id=' + JSON.stringify(${JSON.stringify(wrote.created[0].id)}) + ']').getBoundingClientRect();
      return Boolean(p && Math.abs(p.top - hero.bottom) < 2);
    })()`), "next wireframe sits below the written section");
    const toastMsg = await ui.evalJs(`document.getElementById("toast")?.textContent || ""`);
    assert.equal(toastMsg.includes("Updated by agent"), false, "no noisy Updated by agent toast spam during MCP writes");

    // Zoom out with Ctrl+wheel and confirm dot strip shrinks so it never overlaps adjacent artboards
    const dotW100 = await ui.evalJs(`document.querySelector("#agents .agent-dots")?.getBoundingClientRect().width || 0`);
    for (let i = 0; i < 4; i++) {
      await ui.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: 700, y: 400, deltaX: 0, deltaY: 160, modifiers: 2 });
    }
    await waitFor(() => ui.evalJs(`view.z < 0.45 && view.z > 0.12`), "zoomed out cleanly");
    const zoomFit = await ui.evalJs(`(() => {
      const dots = document.querySelector("#agents .agent-dots");
      const ring = document.querySelector("#agents .agent-ab-ring");
      if (!dots || !ring) return null;
      const dr = dots.getBoundingClientRect();
      const rr = ring.getBoundingClientRect();
      return { z: view.z, dotW: dr.width, abW: rr.width };
    })()`);
    assert.ok(zoomFit && zoomFit.dotW < dotW100 && zoomFit.dotW <= zoomFit.abW, `dot strip (${zoomFit?.dotW} vs ${dotW100} at 100%) shrinks below zoomed artboard width (${zoomFit?.abW}) at z=${zoomFit?.z}`);
    await ui.key("0", 8); // Shift+0 restores 100%

    // 4. finish_working_on_nodes resets status & clears all overlays
    await callNamed("finish_working_on_nodes", {});
    await waitFor(() => ui.evalJs(`(() => {
      const chip = document.getElementById("top-agent-chip");
      const st = document.getElementById("agent-status")?.textContent;
      return Boolean(chip?.hidden && st === "MCP · ready" && !document.querySelector("#agents .agent-dots") && !document.querySelector("#agents .agent-ab-ring") && !document.querySelector("#world .weft-pending"));
    })()`), "all loading overlays and top chip cleared on finish");

    await mcp(B, "switch_page", { pageId: startPage });
    await waitFor(() => ui.evalJs(`S?.rootId === ${JSON.stringify(startPage)}`), "restored starting page");
    await mcp(B, "delete_page", { pageId: emptyPg.id });
    await mcp(B, "finish_working_on_nodes", {});
  });

  await t.test("held and mistimed keys: Delete / Ctrl+D / arrows repeat safely; gestures and comment threads block edits", async () => {
    // Auto-repeat: one keyDown, then repeats flagged autoRepeat (as a held key sends them), then keyUp.
    const hold = async (k, code, keyCode, repeats, modifiers = 0) => {
      const base = { key: k, code, windowsVirtualKeyCode: keyCode, modifiers };
      await ui.send("Input.dispatchKeyEvent", { type: "rawKeyDown", ...base });
      for (let i = 0; i < repeats; i++) await ui.send("Input.dispatchKeyEvent", { type: "rawKeyDown", autoRepeat: true, ...base });
      await ui.send("Input.dispatchKeyEvent", { type: "keyUp", ...base });
    };
    const ab = await mcp(B, "create_artboard", { name: "Held keys", width: 600, height: 400 });
    await mcp(B, "write_html", { parentId: ab.id, html: `<div data-name="Held outer" style="position:absolute;left:40px;top:40px;width:300px;height:300px;background:#eee"><div data-name="Held inner" style="position:absolute;left:100px;top:100px;width:50px;height:50px;background:#f00"></div></div>` });
    const outer = (await nodeBy((n) => n.name === "Held outer")).id;
    const inner = (await nodeBy((n) => n.name === "Held inner")).id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${inner}"]'))`), "layers on the canvas");

    // Holding Delete deletes the selected layer only, not its parent and grandparent in turn.
    await pick(inner);
    await hold("Delete", "Delete", 46, 15);
    await waitFor(async () => !(await nodeBy((n) => n.id === inner)), "inner deleted");
    await sleep(600);
    assert.ok(await nodeBy((n) => n.id === outer), "the parent survives a held Delete");
    assert.ok(await nodeBy((n) => n.id === ab.id), "the artboard survives a held Delete");

    // Holding Ctrl+D makes one copy.
    await pick(outer);
    await hold("d", "KeyD", 68, 10, 2);
    await waitFor(async () => (await nodes()).filter((n) => n.name?.startsWith("Held outer")).length >= 2, "one duplicate");
    await sleep(600);
    assert.equal((await nodes()).filter((n) => n.name?.startsWith("Held outer")).length, 2, "a held Ctrl+D duplicates once");

    // Ten quick arrow presses move the layer 10px even though the server's patches lag behind the keys.
    await pick(outer);
    const left0 = parseFloat((await nodeBy((n) => n.id === outer)).styles.left);
    for (let i = 0; i < 10; i++) await ui.key("ArrowRight");
    await waitFor(async () => parseFloat((await nodeBy((n) => n.id === outer)).styles.left) === left0 + 10, "nudged 10px");
    await sleep(400);
    assert.equal(parseFloat((await nodeBy((n) => n.id === outer)).styles.left), left0 + 10);

    // Ctrl+Z right after arrows (before the nudge was sent) undoes the nudge instead of the step before it, with
    // the nudge landing afterwards; and the next arrow starts from where the undo left the layer.
    await ui.key("ArrowRight");
    await ui.key("ArrowRight");
    await ui.key("z", 2);
    await sleep(600);
    await synced();
    const afterUndo = parseFloat((await nodeBy((n) => n.id === outer)).styles.left);
    assert.notEqual(afterUndo, left0 + 12, "the nudge didn't land after the undo");
    await ui.key("ArrowRight");
    await waitFor(async () => parseFloat((await nodeBy((n) => n.id === outer)).styles.left) === afterUndo + 1, "the next nudge starts from the undone position");
    await sleep(400);
    assert.equal(parseFloat((await nodeBy((n) => n.id === outer)).styles.left), afterUndo + 1);

    // Ctrl+Z and Delete while the mouse is down on a layer (a drag about to start) do nothing.
    await ui.key("2", 8); // Shift+2: zoom to the selection so the press lands on it
    await settle();
    const v0 = (await state()).version;
    const r = await nodeRect(outer);
    await ui.move(r.x + 20, r.y + 20);
    await ui.mouse("mousePressed", r.x + 20, r.y + 20);
    assert.equal(await ui.evalJs("pointerHeld"), true, "the press is on the canvas");
    await ui.key("z", 2);
    await ui.key("Delete");
    await ui.mouse("mouseReleased", r.x + 20, r.y + 20);
    await sleep(500);
    assert.equal((await state()).version, v0, "no undo or delete happened mid-gesture");
    assert.ok(await nodeBy((n) => n.id === outer));

    // With a comment thread open (focus outside its text box), Delete doesn't delete the layer behind it.
    await pick(outer);
    await ui.evalJs(`openNewComment(${JSON.stringify(outer)}); document.activeElement?.blur(); true`);
    await waitFor(() => ui.evalJs(`!document.getElementById("comment-thread").hidden`), "comment thread open");
    await ui.key("Delete");
    await sleep(400);
    assert.ok(await nodeBy((n) => n.id === outer), "Delete with a thread open keeps the layer");
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("comment-thread").hidden`), "thread closed");

    // A selection whose layer vanished locally (before the render that clears it) doesn't throw on Enter / arrows / Escape.
    await pick(outer);
    // (As an agent's delete patch leaves it: gone from S and from its parent, while `sel` still names it.)
    await ui.evalJs(`(() => { const id = ${JSON.stringify(outer)}, p = S.nodes[S.nodes[id].parentId]; p.children = p.children.filter((c) => c !== id); delete S.nodes[id]; return true; })()`);
    await ui.key("Enter");
    await ui.key("ArrowLeft");
    await ui.key("Escape");
    await mcp(B, "delete_nodes", { nodeIds: [outer] }); // and the server agrees, so the tab stays in sync
    await waitFor(async () => (await uiSel()) === null, "selection cleared");
  });

  await t.test("inspector: a half-typed field commits to its own layer; absolute keeps the spot; no negative sizes", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Inspector target", width: 600, height: 400 });
    await mcp(B, "write_html", { parentId: ab.id, html: `<div data-name="Insp A" style="position:absolute;left:40px;top:40px;width:100px;height:80px;background:#36f"></div><div data-name="Insp B" style="position:absolute;left:300px;top:40px;width:100px;height:80px;background:#f60"></div><div data-name="Insp static parent" style="position:absolute;left:40px;top:200px;width:400px;height:150px;padding:0"><div data-name="Insp static wrap" style="padding:20px 0 0 30px"><div data-name="Insp static kid" style="width:50px;height:30px;background:#0a0"></div></div></div>` });
    const A = (await nodeBy((n) => n.name === "Insp A")).id, Bn = (await nodeBy((n) => n.name === "Insp B")).id;
    const kid = (await nodeBy((n) => n.name === "Insp static kid")).id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${kid}"]'))`), "layers on the canvas");
    await pick(ab.id);
    await ui.key("2", 8); // zoom to the artboard so A and B are both on screen
    await settle();
    await pick(A);
    await ui.evalJs(`document.querySelector('#right-tabs [data-tab="design"]').click(); true`); // an earlier test left another tab open
    await waitFor(() => ui.evalJs(`!document.getElementById("inspector").hidden`), "design tab");

    // Type a width for A, then click B on the canvas without pressing Enter: the width lands on A, not B.
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector input[data-style="width"]'); el.focus(); el.select(); return true; })()`);
    await ui.type("240");
    assert.equal(await ui.evalJs(`document.activeElement?.value`), "240", "typed into the width field");
    const b = await nodeRect(Bn);
    await ui.click(b.x + b.w / 2, b.y + b.h / 2);
    await waitFor(async () => (await uiSel()) === Bn, "the click selected B");
    await waitFor(async () => (await nodeBy((n) => n.id === A)).styles.width === "240px", "A gets the typed width");
    await sleep(300);
    assert.equal((await nodeBy((n) => n.id === Bn)).styles.width, "100px", "B (selected by the click) keeps its width");

    // Switching a static layer to absolute keeps it where it was inside its (static) parent.
    await pick(kid);
    const before = await nodeRect(kid);
    await ui.evalJs(`(() => { const s = document.querySelector('#inspector select[data-style="position"]'); s.focus(); s.value = "absolute"; s.dispatchEvent(new Event("change", { bubbles: true })); s.blur(); return true; })()`);
    await waitFor(async () => (await nodeBy((n) => n.id === kid)).styles.position === "absolute", "absolute");
    await settle();
    const after = await nodeRect(kid);
    assert.ok(Math.abs(after.x - before.x) < 2 && Math.abs(after.y - before.y) < 2, `layer stayed put (${JSON.stringify(before)} → ${JSON.stringify(after)})`);

    // Negative sizes: typed values are refused, arrow-stepping stops at 0.
    await pick(A);
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector input[data-style="borderRadius"]'); el.focus(); el.value = "-8"; el.dispatchEvent(new Event("change", { bubbles: true })); el.blur(); return true; })()`);
    await sleep(300);
    assert.notEqual((await nodeBy((n) => n.id === A)).styles.borderRadius, "-8px", "negative radius refused");
    await ui.evalJs(`(() => { const el = document.querySelector('#inspector input[data-style="borderRadius"]'); el.focus(); el.value = "0"; el.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); return el.value; })()`).then((v) => assert.equal(v, "0", "ArrowDown at 0 stays 0"));
    await ui.evalJs(`document.activeElement?.blur(); true`);
  });

  await t.test("one open project: stale-project writes are refused; text edits don't silently overwrite; agent undo is named", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Two windows", width: 600, height: 300 });
    await mcp(B, "write_html", { parentId: ab.id, html: `<p data-name="Shared text" style="position:absolute;left:40px;top:40px;font-size:24px">Original</p>` });
    const p = (await nodeBy((n) => n.name === "Shared text")).id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${p}"]'))`), "text on the canvas");

    // A change sent for a project this tab no longer shows (another window switched) is refused, with a toast.
    const v0 = (await state()).version;
    const realId = await ui.evalJs("S.id");
    await ui.evalJs(`S.id = "someone-elses-project"; true`);
    await ui.evalJs(`api("PATCH", "/api/nodes/${p}", { name: "Should not land" }).then(() => true)`);
    await ui.evalJs(`S.id = ${JSON.stringify(realId)}; true`);
    assert.match(await ui.evalJs(`document.getElementById("toast").textContent`), /switched in another window/);
    assert.equal((await state()).version, v0, "nothing changed on the server");

    // Typing into a text layer while an agent rewrites it asks before replacing the agent's text.
    await pick(ab.id);
    await ui.key("2", 8);
    await settle();
    const r = await nodeRect(p);
    await ui.click(r.cx, r.cy);
    await ui.click(r.cx, r.cy, 2);
    await waitFor(() => ui.evalJs("editingId"), "editing");
    await ui.type("Mine");
    await mcp(B, "set_text_content", { updates: [{ nodeId: p, text: "Theirs" }] });
    await waitFor(async () => (await nodeBy((n) => n.id === p)).text === "Theirs", "agent's text on the server");
    await waitFor(() => ui.evalJs(`S.nodes[${JSON.stringify(p)}].text === "Theirs"`), "agent's text reached the tab");
    await ui.evalJs(`window.__confirms = []; window.confirm = (m) => { window.__confirms.push(m); return false; }; true`);
    await ui.key("Enter");
    await waitFor(() => ui.evalJs("window.__confirms.length === 1"), "asked before overwriting");
    assert.match(await ui.evalJs("window.__confirms[0]"), /Someone else changed this text/);
    await sleep(300);
    assert.equal((await nodeBy((n) => n.id === p)).text, "Theirs", "declining keeps the other edit");
    await ui.evalJs("delete window.confirm; true");

    // Ctrl+Z right after an agent's edit says whose edit it undid.
    await mcp(B, "rename_nodes", { updates: [{ nodeId: p, name: "Agent renamed" }] });
    await waitFor(() => ui.evalJs(`window.weft.history.entries[window.weft.history.cursor]?.source === "mcp"`), "agent step is the latest");
    await ui.evalJs("select(null)");
    await ui.key("z", 2);
    await waitFor(() => ui.evalJs(`/^Undid .*'s “/.test(document.getElementById("toast").textContent)`), "undo names the agent's step");
    await waitFor(async () => (await nodeBy((n) => n.id === p)).name === "Shared text", "agent rename undone");
  });

  await t.test("double submits, failed dialogs, IME Enter and leaving mid-edit don't lose or repeat input", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Input safety", width: 600, height: 300 });
    await mcp(B, "write_html", { parentId: ab.id, html: `<p data-name="Leave text" style="position:absolute;left:40px;top:40px;font-size:24px">Before</p>` });
    const p = (await nodeBy((n) => n.name === "Leave text")).id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${p}"]'))`), "text on the canvas");

    // Ctrl+Enter twice (or a double-click on Comment) posts one comment.
    const commentList = async () => (await (await fetch(`${B}/api/comments`)).json()) as any[];
    const before = (await commentList()).length;
    await ui.evalJs(`openNewComment(${JSON.stringify(p)}); true`);
    await waitFor(() => ui.evalJs(`Boolean(document.getElementById("ct-input"))`), "comment box");
    await ui.evalJs(`(() => { const ta = document.getElementById("ct-input"); ta.value = "Only once"; ta.dispatchEvent(new Event("input", { bubbles: true })); const b = document.querySelector('[data-ct="send"]'); b.click(); b.click(); return true; })()`);
    await waitFor(async () => (await commentList()).length > before, "comment posted");
    await sleep(500);
    const after = (await commentList()).filter((c) => c.messages?.[0]?.text === "Only once");
    assert.equal(after.length, 1, "a double-click posts one comment");
    await ui.key("Escape");

    // A New project dialog whose request fails stays open with the typed name.
    await ui.key("p", 10);
    await waitFor(() => ui.evalJs(`!document.getElementById("dashboard").hidden`), "dashboard");
    await ui.evalJs(`document.getElementById("dash-new").click(); true`);
    await waitFor(() => ui.evalJs(`Boolean(document.getElementById("dash-modal-input"))`), "new project dialog");
    await ui.evalJs(`(() => { window.__realFetch = window.fetch; window.fetch = (u, o) => (String(u) === "/api/projects" && o?.method === "POST" ? Promise.resolve(new Response(JSON.stringify({ error: "disk full" }), { status: 500, headers: { "content-type": "application/json" } })) : window.__realFetch(u, o)); const i = document.getElementById("dash-modal-input"); i.value = "Keep this name"; document.getElementById("dash-modal-ok").click(); return true; })()`);
    await sleep(400);
    assert.equal(await ui.evalJs(`document.getElementById("dash-modal").hidden`), false, "the dialog stays open after a failure");
    assert.equal(await ui.evalJs(`document.getElementById("dash-modal-input")?.value`), "Keep this name", "with the typed name");
    await ui.evalJs(`window.fetch = window.__realFetch; document.getElementById("dash-modal-cancel").click(); true`);
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "back on the canvas");

    // Enter while an IME is composing doesn't end a text edit.
    await pick(ab.id);
    await ui.key("2", 8);
    await settle();
    const r = await nodeRect(p);
    await ui.click(r.cx, r.cy);
    await ui.click(r.cx, r.cy, 2);
    await waitFor(() => ui.evalJs("editingId"), "editing");
    await ui.evalJs(`document.querySelector('#world [data-node-id="${p}"]').dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", keyCode: 229, isComposing: true, bubbles: true })); true`);
    assert.ok(await ui.evalJs("editingId"), "still editing after a composing Enter");

    // Leaving the page mid-edit commits what was typed.
    await ui.type("After");
    await ui.evalJs(`window.dispatchEvent(new PageTransitionEvent("pagehide")); window.dispatchEvent(new PageTransitionEvent("pageshow")); true`);
    await waitFor(async () => (await nodeBy((n) => n.id === p)).text === "After", "the edit reached the server");
  });

  await t.test("dropping and pasting files: raw uploads, cascades, non-images, stray drops, covered canvas, failed layers", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Drops", width: 800, height: 600 });
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${ab.id}"]'))`), "artboard on the canvas");
    await pick(ab.id);
    await ui.key("2", 8);
    await settle();
    const assets = async () => (await (await fetch(`${B}/api/assets`)).json()) as any[];
    const images = async () => (await nodes()).filter((n) => n.tag === "img" && n.parentId === ab.id);
    // Helpers in the page: a small PNG file, and a synthetic file drop at a point on a target.
    await ui.evalJs(`(() => {
      window.__png = (name) => new Promise((res) => { const c = document.createElement("canvas"); c.width = 40; c.height = 30; c.getContext("2d").fillRect(0, 0, 40, 30); c.toBlob((b) => res(new File([b], name, { type: "image/png" })), "image/png"); });
      window.__drop = (target, files, x, y) => { const dt = new DataTransfer(); for (const f of files) dt.items.add(f); const ev = new DragEvent("drop", { dataTransfer: dt, clientX: x, clientY: y, bubbles: true, cancelable: true }); target.dispatchEvent(ev); return ev.defaultPrevented; };
      window.__uploads = []; window.__realFetch2 = window.fetch;
      window.fetch = (u, o) => { if (String(u).startsWith("/api/assets") && o?.method === "POST") window.__uploads.push(new Headers(o.headers).get("content-type")); return window.__realFetch2(u, o); };
      return true; })()`);
    const r = await nodeRect(ab.id);

    // Three images dropped at once: uploaded as raw image bodies (not base64 JSON), placed in a cascade.
    const before = (await images()).length;
    await ui.evalJs(`(async () => { const fs = [await __png("a.png"), await __png("b.png"), await __png("c.png")]; return __drop(document.getElementById("stage"), fs, ${r.x + 100}, ${r.y + 100}); })()`);
    await waitFor(async () => (await images()).length === before + 3, "three image layers");
    assert.deepEqual(await ui.evalJs("__uploads"), ["image/png", "image/png", "image/png"], "raw uploads with the image type");
    const lefts = new Set((await images()).slice(-3).map((n) => n.styles?.left));
    assert.equal(lefts.size, 3, "dropped images don't stack on one spot");

    // A text file dropped on the canvas adds nothing and says why.
    await ui.evalJs(`__drop(document.getElementById("stage"), [new File(["hi"], "notes.txt", { type: "text/plain" })], ${r.cx}, ${r.cy})`);
    await waitFor(() => ui.evalJs(`/Only images/.test(document.getElementById("toast").textContent)`), "non-image toast");

    // A file dropped outside the canvas (the layers panel) is caught instead of making the browser open it.
    const prevented = await ui.evalJs(`(async () => { const el = document.getElementById("layers") || document.body; const dt = new DataTransfer(); dt.items.add(await __png("stray.png")); const ov = new DragEvent("dragover", { dataTransfer: dt, bubbles: true, cancelable: true }); el.dispatchEvent(ov); return ov.defaultPrevented && __drop(el, [await __png("stray.png")], 10, 10); })()`);
    assert.equal(prevented, true, "stray file drops are prevented");

    // Pasting an image while the dashboard covers the canvas adds nothing to the hidden page.
    const n0 = (await images()).length;
    await ui.key("p", 10);
    await waitFor(() => ui.evalJs(`!document.getElementById("dashboard").hidden`), "dashboard");
    await ui.evalJs(`(async () => { const dt = new DataTransfer(); dt.items.add(await __png("pasted.png")); window.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true })); return true; })()`);
    await sleep(600);
    assert.equal((await images()).length, n0, "no layer added behind the dashboard");
    await ui.key("Escape");
    await waitFor(() => ui.evalJs(`document.getElementById("dashboard").hidden`), "back on the canvas");

    // If the layer can't be created, the uploaded asset is removed rather than left orphaned.
    const a0 = (await assets()).length;
    await ui.evalJs(`(() => { const f = window.fetch; window.__realFetch3 = f; window.fetch = (u, o) => (String(u) === "/api/nodes" && o?.method === "POST" ? Promise.resolve(new Response(JSON.stringify({ error: "nope" }), { status: 500, headers: { "content-type": "application/json" } })) : f(u, o)); return true; })()`);
    await ui.evalJs(`(async () => __drop(document.getElementById("stage"), [await __png("orphan.png")], ${r.cx}, ${r.cy}))()`);
    await waitFor(() => ui.evalJs(`/nope/.test(document.getElementById("toast").textContent)`), "failure toast");
    await waitFor(async () => (await assets()).length === a0, "asset removed again");
    await ui.evalJs(`window.fetch = window.__realFetch2; true`);
  });

  await t.test("connection trouble: unsaved moves snap back, hung requests time out, one offline notice, SSE reconnects, blur ends a drag, storage errors", async () => {
    const ab = await mcp(B, "create_artboard", { name: "Flaky", width: 600, height: 400 });
    await mcp(B, "write_html", { parentId: ab.id, html: `<div data-name="Mover" style="position:absolute;left:40px;top:40px;width:120px;height:80px;background:#4c7dff"></div>` });
    const id = (await nodeBy((n) => n.name === "Mover")).id;
    await waitFor(() => ui.evalJs(`Boolean(document.querySelector('#world [data-node-id="${id}"]'))`), "layer on the canvas");
    await pick(ab.id);
    await ui.key("2", 8);
    await settle();
    const toastText = () => ui.evalJs(`document.getElementById("toast").textContent`);
    const home = await nodeRect(id);
    const atHome = async () => { const now = await nodeRect(id); return Math.abs(now.x - home.x) < 1 && Math.abs(now.y - home.y) < 1; };

    // A move the server refuses doesn't stay on screen looking saved.
    let r = await nodeRect(id);
    await ui.click(r.cx, r.cy);
    await waitFor(async () => (await uiSel()) === id, "layer selected");
    await ui.evalJs(`(() => { window.__f = window.fetch; window.fetch = (u, o) => (o?.method === "PATCH" && String(u).startsWith("/api/nodes/") ? Promise.resolve(new Response(JSON.stringify({ error: "disk full" }), { status: 500, headers: { "content-type": "application/json" } })) : window.__f(u, o)); return true; })()`);
    await ui.drag(r.cx, r.cy, r.cx + 60, r.cy + 40);
    await waitFor(async () => /not saved/.test(await toastText()), "not-saved toast");
    await waitFor(atHome, "the layer went back");
    assert.equal((await nodeBy((n) => n.id === id)).styles.left, "40px");
    await ui.evalJs(`window.fetch = window.__f; true`);

    // A request the server never answers gives up with a message instead of hanging forever.
    await ui.evalJs(`(() => { window.__f = window.fetch; window.fetch = (u, o) => (String(u) === "/api/hang" ? new Promise((_, rej) => o.signal.addEventListener("abort", () => rej(new DOMException("aborted", "AbortError")))) : window.__f(u, o)); return true; })()`);
    const hung = await ui.evalJs(`api("POST", "/api/hang", {}, { timeoutMs: 300 }).then((v) => v === null)`);
    assert.equal(hung, true, "the hung request settles");
    assert.match(await toastText(), /didn't answer in time/);
    await ui.evalJs(`window.fetch = window.__f; true`);

    // Offline: one notice, not one error per edit; and a notice when it's back.
    await ui.evalJs(`(() => { window.__f = window.fetch; window.fetch = (u, o) => (String(u).startsWith("/api/nodes") ? Promise.reject(new TypeError("Failed to fetch")) : window.__f(u, o)); window.dispatchEvent(new Event("offline")); return true; })()`);
    await waitFor(async () => /Can't reach weft/.test(await toastText()), "offline notice");
    await ui.evalJs(`Promise.all([api("PATCH", "/api/nodes/x", {}), api("PATCH", "/api/nodes/y", {})]).then(() => true)`);
    assert.match(await toastText(), /Can't reach weft/, "edits made while offline don't each toast an error");
    await ui.evalJs(`window.fetch = window.__f; window.dispatchEvent(new Event("online")); true`);
    await waitFor(async () => /Connection is back/.test(await toastText()), "back online notice");

    // One malformed event doesn't throw; a connection the browser gave up on is started again.
    await ui.evalJs(`eventSource.dispatchEvent(new MessageEvent("presence", { data: "{not json" })); true`);
    const before = await ui.evalJs(`(() => { window.__es = eventSource; eventSource.close(); eventSource.dispatchEvent(new Event("error")); return document.getElementById("live-text").textContent; })()`);
    assert.match(before, /Disconnected/);
    await waitFor(() => ui.evalJs(`eventSource !== window.__es && eventSource.readyState === EventSource.OPEN`), "a new connection", 8000);
    await waitFor(async () => /Live/.test(await ui.evalJs(`document.getElementById("live-text").textContent`)), "live again");

    // weft itself stopped while the browser is online: the live connection drops, and edits made meanwhile get one
    // notice between them, not an error each.
    await ui.evalJs(`(() => { window.__toasts = []; window.__onToast = () => window.__toasts.push(document.getElementById("toast").textContent); weft.events.addEventListener("toast", window.__onToast); window.__f = window.fetch; window.fetch = (u, o) => (String(u).startsWith("/api/nodes") ? Promise.reject(new TypeError("Failed to fetch")) : window.__f(u, o)); eventSource.dispatchEvent(new Event("error")); return true; })()`);
    await ui.evalJs(`(async () => { for (let i = 0; i < 4; i++) await api("PATCH", "/api/nodes/x" + i, {}); return true; })()`);
    const downToasts = await ui.evalJs(`window.__toasts`);
    assert.equal(downToasts.length, 1, `one notice while weft is unreachable, got ${JSON.stringify(downToasts)}`);
    assert.match(downToasts[0], /Can't reach weft/);
    await ui.evalJs(`window.fetch = window.__f; eventSource.dispatchEvent(new Event("open")); weft.events.removeEventListener("toast", window.__onToast); true`);
    await waitFor(async () => /Connection is back/.test(await toastText()), "back once the live connection reopens");

    // Switching away mid-drag (alt-tab, a system dialog) ends the drag instead of leaving the editor busy.
    r = await nodeRect(id);
    await ui.move(r.cx, r.cy);
    await ui.mouse("mousePressed", r.cx, r.cy);
    for (let i = 1; i <= 4; i++) { await ui.move(r.cx + i * 10, r.cy + i * 5, 1); await sleep(16); }
    await waitFor(() => ui.evalJs("busy"), "dragging");
    await ui.evalJs(`window.dispatchEvent(new Event("blur")); true`);
    assert.equal(await ui.evalJs("busy"), false, "blur ends the drag");
    await waitFor(atHome, "the layer went back after the cancelled drag");
    await ui.mouse("mouseReleased", r.cx + 40, r.cy + 20);
    await sleep(200);
    assert.equal((await nodeBy((n) => n.id === id)).styles.left, "40px", "nothing saved by the release after the cancel");

    // Storage that refuses writes (full, or blocked) doesn't break the toggles that save preferences.
    const snapWas = await ui.evalJs(`document.getElementById("snap").checked`);
    await ui.evalJs(`(() => { window.__set = Storage.prototype.setItem; Storage.prototype.setItem = () => { throw new DOMException("full", "QuotaExceededError"); }; document.getElementById("snap-btn").click(); return true; })()`);
    assert.equal(await ui.evalJs(`document.getElementById("snap").checked`), !snapWas, "the toggle still toggles");
    await ui.evalJs(`Storage.prototype.setItem = window.__set; document.getElementById("snap-btn").click(); true`);
  });

  await t.test("no runtime errors in the UI and none logged by the server", () => {
    assert.deepEqual(ui.errors, []);
    assert.doesNotMatch(srv.logs(), /TypeError|ReferenceError|\[weft\] (?!MCP)/);
  });
});
