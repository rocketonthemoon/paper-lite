// The headless renderer must recover when Chrome dies, before or during a job, instead of stalling its queue.
import test from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { Renderer } from "../server/renderer.ts";

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));
// Each step's limit must exceed the renderer's own worst case (start ≤ 15 s, page lookup, one CDP call ≤ 30 s),
// or a slow cold start on a busy CI runner (other suites start Chrome at the same time) fails the test spuriously.
const STEP_MS = 90_000;
const withTimeout = (p, ms, label) => {
  let timer;
  const limit = new Promise((_, reject) => { timer = setTimeout(() => reject(new Error(`${label} hung for ${ms}ms`)), ms); });
  return Promise.race([p, limit]).finally(() => clearTimeout(timer));
};

test("renderer recovers after Chrome exits between and during jobs", { timeout: 600_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }

  // Minimal stand-in for the /render/:id endpoint.
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><body style="margin:0"><div class="layer-board" style="width:300px;height:200px;background:#0000ff">
      <div class="layer-box" style="width:100px;height:50px;background:#fff"></div></div></body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const shot = () => renderer.screenshot({ artboardId: "board", nodeId: "box", width: 300, height: 200 });

  const first = await withTimeout(shot(), STEP_MS, "first screenshot");
  assert.equal(first.width, 100);
  assert.equal(first.height, 50);

  // Chrome dies while idle: the next job starts a fresh browser.
  renderer.proc!.kill("SIGKILL");
  await sleep(500);
  const second = await withTimeout(shot(), STEP_MS, "screenshot after Chrome exited");
  assert.equal(second.width, 100);

  // Chrome dies mid-job: that job fails fast, and the queue keeps working.
  const during = shot();
  await sleep(30);
  renderer.proc?.kill("SIGKILL");
  await withTimeout(during.then(() => "ok", () => "failed"), STEP_MS, "job interrupted by Chrome exit");
  const third = await withTimeout(shot(), STEP_MS, "screenshot after mid-job crash");
  assert.equal(third.width, 100);

  const computed = await withTimeout(renderer.computed({ artboardId: "board", nodeIds: ["box"], width: 300, height: 200, properties: ["width"] }), STEP_MS, "computed");
  assert.deepEqual(computed.box.box, { x: 0, y: 0, width: 100, height: 50 });
});

test("renderer falls back to the next browser when one fails to start", { timeout: 120_000 }, async (t) => {
  if (!new Renderer("http://127.0.0.1:1").available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  // Point CHROME_PATH at something that is not a browser (Node exits on Chrome's flags), then load a fresh copy
  // of the module so its candidate list picks that up first.
  const saved = process.env.CHROME_PATH;
  process.env.CHROME_PATH = process.execPath;
  const { Renderer: FreshRenderer } = await import(`../server/renderer.ts?fallback=${Date.now()}`);
  if (saved === undefined) delete process.env.CHROME_PATH;
  else process.env.CHROME_PATH = saved;

  const server = http.createServer((req, res) => {
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<div class="layer-board" style="width:120px;height:80px;background:#0000ff"></div>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new FreshRenderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const shot = await withTimeout(renderer.screenshot({ artboardId: "board", nodeId: "board", width: 120, height: 80 }), 40_000, "screenshot with a broken first candidate");
  assert.equal(shot.width, 120);
  assert.notEqual(renderer.executable, process.execPath, "a real browser was used");
});

test("renderer reuses the loaded page only while the content key and size are unchanged", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  let color = "#0000ff", loads = 0;
  const server = http.createServer((req, res) => {
    if (!req.url!.startsWith("/render/")) { res.writeHead(404); return res.end(); } // e.g. /favicon.ico
    loads += 1;
    res.writeHead(200, { "content-type": "text/html" });
    const w = req.url!.includes("wide") ? 400 : 300;
    res.end(`<!doctype html><html><body style="margin:0"><div data-layer="${req.url!.split("/").pop()}" style="width:${w}px;height:200px;background:${color}"></div></body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  let version = 1;
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`, { contentKey: () => `v${version}` });
  t.after(() => { renderer.stop(); server.close(); });
  const bg = async (id = "board", width = 300) =>
    (await renderer.computed({ artboardId: id, nodeIds: [id], width, height: 200, properties: ["background-color", "width"] }))[id].styles;

  assert.equal((await bg())["background-color"], "rgb(0, 0, 255)");
  assert.equal(loads, 1);
  await bg();
  await renderer.screenshot({ artboardId: "board", nodeId: "board", width: 300, height: 200 });
  assert.equal(loads, 1, "unchanged content: no reload");

  color = "#ff0000";
  version = 2; // an edit
  assert.equal((await bg())["background-color"], "rgb(255, 0, 0)", "edit shows up on the next call");
  assert.equal(loads, 2);

  assert.equal((await bg("wide", 400)).width, "400px", "another artboard loads its own page");
  assert.equal(loads, 3);
  await bg("wide", 500);
  assert.equal(loads, 4, "a different viewport size reloads");

  renderer.stop(); // after a restart nothing is assumed to be loaded
  await bg("wide", 500);
  assert.equal(loads, 5);
});

test("renderer.audit and screenshot({ diagnostics: true }) detect broken images, overflow, fonts, tap targets, and contrast", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  const server = http.createServer((req, res) => {
    if (req.url === "/broken.png") { res.writeHead(404); return res.end(); }
    if (!req.url!.startsWith("/render/")) { res.writeHead(404); return res.end(); }
    const u = new URL(req.url!, "http://127.0.0.1");
    const w = Number(u.searchParams.get("width")) || 390;
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><body style="margin:0;background:#fff">
      <div data-layer="ab1" style="width:${w}px;height:600px;overflow:hidden;background:#ffffff">
        <img data-layer="img1" src="/broken.png" alt="Missing" style="width:40px;height:40px;display:block">
        <div data-layer="over1" style="width:200px;white-space:nowrap;font-family:Arial,sans-serif">This text intentionally overflows a 200px wide box without wrapping at all in the viewport</div>
        <div data-layer="clip1" style="width:120px;height:20px;overflow:hidden;font-family:Arial,sans-serif">Line 1<br>Line 2<br>Line 3</div>
        <p data-layer="font1" style="font-family:'NonExistentTestFont',sans-serif;color:#111111;margin:0">Unloaded font</p>
        <p data-layer="lowc1" style="font-family:Arial,sans-serif;font-size:14px;color:#b0b0b0;margin:0">Faint copy</p>
        <button data-layer="btn1" style="width:28px;height:28px;font-family:Arial,sans-serif">Ok</button>
      </div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const audit = await withTimeout(
    renderer.audit({ artboardId: "ab1", width: 800, height: 600, widthOverride: 390, checkContrast: true }),
    40_000,
    "audit",
  );
  assert.equal(audit.ok, false);
  assert.equal(audit.width, 390);
  assert.equal(audit.brokenImages.length, 1);
  assert.equal(audit.brokenImages[0].nodeId, "img1");
  assert.ok(audit.overflows.some((o) => o.nodeId === "over1"));
  assert.ok(audit.overflows.some((o) => o.nodeId === "clip1" && o.type === "clipped"));
  assert.ok(audit.missingFonts.some((f) => f.family === "NonExistentTestFont"));
  assert.ok(audit.tapTargets.some((b) => b.nodeId === "btn1" && b.width === 28));
  assert.ok(audit.lowContrast.some((c) => c.nodeId === "lowc1" && c.ratio < 4.5));

  const shot = await withTimeout(
    renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 390, height: 600, diagnostics: true, checkContrast: true }),
    40_000,
    "screenshot with diagnostics",
  );
  assert.ok(shot.png.length > 0);
  assert.equal(shot.diagnostics.ok, false);
  assert.equal(shot.diagnostics.summary.brokenImages, 1);
});

test("renderer.audit detects sibling overlap and stacking z-index", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  // Two absolutely positioned cards share the same coordinates; one has z-index:5 on top.
  // The audit must flag both as overlap (sibling rects share >100px²) and as stacking (z-index involved).
  const server = http.createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><body style="margin:0;background:#fff">
      <div data-layer="ab1" style="width:600px;height:400px;position:relative;background:#ffffff">
        <div data-layer="overlap-a" style="position:absolute;left:50px;top:50px;width:120px;height:80px;background:#eee"></div>
        <div data-layer="overlap-b" style="position:absolute;left:50px;top:50px;width:120px;height:80px;background:#ddd;z-index:5"></div>
        <div data-layer="lone" style="margin:8px;width:50px;height:50px;background:#f0f0f0"></div>
      </div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const audit = await withTimeout(
    renderer.audit({ artboardId: "ab1", width: 600, height: 400 }),
    40_000,
    "audit overlap",
  );
  // Per design, overlaps don't fail the audit (intentional overlapping siblings exist). Only the hard checks do.
  assert.equal(audit.ok, true, "overlaps are reported but not ok-blocking; a clean-overlap artboard is still ok");
  assert.equal(audit.summary.overlaps, 1, "exactly one overlap pair (overlap-a ↔ overlap-b)");
  assert.equal(audit.summary.stacking, 1, "overlap-b has z-index, so the same pair is also a stacking finding");
  const pair = audit.overlaps[0];
  assert.deepEqual([pair.a, pair.b].sort(), ["overlap-a", "overlap-b"]);
  assert.equal(pair.type, "fully-overlapped", "identical rects → fully contained");
  assert.ok(pair.area >= 120 * 80 - 1);
  // The lone sibling should not participate in any overlap or stacking pair.
  assert.ok(!audit.overlaps.some((p) => p.a === "lone" || p.b === "lone"));
  assert.ok(!audit.stacking.some((p) => p.a === "lone" || p.b === "lone"));
});

test("renderer.screenshot honours viewport rectangle and yields a smaller PNG than the full artboard", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  // Use a simple page; we only care about the resulting PNG dimensions and size-on-disk.
  const server = http.createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><body style="margin:0;background:#fff">
      <div data-layer="ab1" style="width:1000px;height:600px;background:linear-gradient(90deg,#fff,#222)"></div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const full = await withTimeout(
    renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 1000, height: 600 }),
    40_000,
    "full screenshot",
  );
  const cropped = await withTimeout(
    renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 1000, height: 600, viewport: { x: 0, y: 0, width: 400, height: 300 } }),
    40_000,
    "viewport screenshot",
  );
  assert.equal(cropped.width, 400);
  assert.equal(cropped.height, 300);
  // A 400×300 PNG must be smaller than a 1000×600 one (ignoring any fixed PNG overhead).
  assert.ok(cropped.png.length < full.png.length, `cropped (${cropped.png.length}B) should be smaller than full (${full.png.length}B)`);
});

test("renderer.audit caps overlap iteration when a parent has many siblings", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  // 250 absolutely-positioned siblings under one parent, all stacked at the same coords.
  // The pairwise cap (MAX_SIBS=200) means we only check the first 200, and the findings cap (MAX_FINDINGS=25)
  // means we stop collecting overlap pairs after 25 — both flags must be set on the audit response.
  const sibs = Array.from({ length: 250 }, (_, i) =>
    `<div data-layer="s${i}" style="position:absolute;left:10px;top:10px;width:20px;height:20px;background:#eee"></div>`,
  ).join("");
  const server = http.createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><body style="margin:0;background:#fff">
      <div data-layer="ab1" style="width:400px;height:400px;position:relative;background:#fff">${sibs}</div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const audit = await withTimeout(
    renderer.audit({ artboardId: "ab1", width: 400, height: 400 }),
    40_000,
    "audit many siblings",
  );
  assert.ok(audit.summary.overlaps >= 25, "capped at MAX_FINDINGS=25 — should report 25 findings");
  assert.ok(audit.summary.overlaps <= 25, "no more than MAX_FINDINGS");
  assert.equal(audit.overlapsTruncated, true, "truncation flag set so caller knows count is a lower bound");
  assert.equal(audit.stackingTruncated, true, "stacking truncation flag mirrors overlap flag");
});

test("renderer.audit detects missingGlyphs (tofu / .notdef) separately from missingFonts", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "content-type": "text/html; charset=utf-8" });
    if (req.url!.includes("clean")) {
      res.end(`<!doctype html><html><head><meta charset="utf-8"></head><body style="margin:0;background:#fff">
        <div data-layer="clean" style="width:400px;height:200px;background:#fff">
          <p data-layer="ok1" style="margin:0;font-family:Arial,sans-serif;color:#111">Ship cleanly</p>
        </div>
      </body></html>`);
      return;
    }
    res.end(`<!doctype html><html><head><meta charset="utf-8"></head><body style="margin:0;background:#fff">
      <div data-layer="tofu" style="width:400px;height:200px;background:#fff">
        <p data-layer="glyph1" style="margin:0;font-family:Arial,sans-serif;color:#111">Missing \uE999 glyph</p>
      </div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const clean = await withTimeout(renderer.audit({ artboardId: "clean", width: 400, height: 200 }), 40_000, "clean glyphs");
  assert.equal(clean.ok, true);
  assert.equal(clean.summary.missingGlyphs, 0);

  const bad = await withTimeout(renderer.audit({ artboardId: "tofu", width: 400, height: 200 }), 40_000, "missing glyph");
  assert.equal(bad.ok, false);
  assert.equal(bad.summary.missingFonts, 0);
  assert.equal(bad.summary.missingGlyphs, 1);
  assert.equal(bad.missingGlyphs[0].nodeId, "glyph1");
  assert.equal(bad.missingGlyphs[0].char, "\uE999");
  assert.equal(bad.missingGlyphs[0].codepoint, "U+E999");
});

test("renderer.audit suppresses intentional backdrop overlaps painted behind content but keeps mis-ordered ones", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  const png1x1 = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
  const server = http.createServer((req, res) => {
    res.writeHead(200, { "content-type": "text/html; charset=utf-8" });
    if (req.url!.includes("hero-bad")) {
      res.end(`<!doctype html><html><body style="margin:0;background:#fff">
        <div data-layer="hero-bad" style="width:600px;height:400px;position:relative;background:#fff">
          <img data-layer="bad-bg" src="${png1x1}" alt="bg" style="position:absolute;inset:0;width:100%;height:100%;object-fit:cover;display:block;z-index:10">
          <div data-layer="bad-card" style="position:relative;z-index:1;width:300px;margin:80px auto;padding:20px;background:#fff">Covered copy</div>
        </div>
      </body></html>`);
      return;
    }
    res.end(`<!doctype html><html><body style="margin:0;background:#fff">
      <div data-layer="hero-ok" style="width:600px;height:400px;position:relative;background:#fff">
        <img data-layer="hero-bg" src="${png1x1}" alt="bg" style="position:absolute;inset:0;width:100%;height:100%;object-fit:cover;display:block">
        <div data-layer="hero-scrim" style="position:absolute;inset:0;background:rgba(0,0,0,0.18)"></div>
        <div data-layer="hero-glow" aria-hidden="true" style="position:absolute;left:120px;top:60px;width:240px;height:180px;background:rgba(0,0,255,0.08)"></div>
        <div data-layer="hero-card" style="position:relative;width:320px;margin:80px auto;padding:20px;background:#fff">Floating card</div>
      </div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`);
  t.after(() => { renderer.stop(); server.close(); });

  const okRes = await withTimeout(renderer.audit({ artboardId: "hero-ok", width: 600, height: 400 }), 40_000, "hero backdrop ok");
  assert.equal(okRes.ok, true);
  assert.equal(okRes.summary.brokenImages, 0);
  assert.equal(okRes.summary.overlaps, 0);
  assert.equal(okRes.summary.stacking, 0);

  const badRes = await withTimeout(renderer.audit({ artboardId: "hero-bad", width: 600, height: 400 }), 40_000, "hero backdrop mis-ordered");
  assert.equal(badRes.summary.overlaps, 1);
  assert.equal(badRes.summary.stacking, 1);
  assert.deepEqual([badRes.overlaps[0].a, badRes.overlaps[0].b].sort(), ["bad-bg", "bad-card"]);
});

test("renderer reuses loaded DOM across widthOverride viewports and scopes contentKey per artboard", { timeout: 120_000 }, async (t) => {
  const probe = new Renderer("http://127.0.0.1:1");
  if (!probe.available) {
    t.skip("no Chrome/Chromium available");
    return;
  }
  let loads = 0;
  let version = 1;
  const versions: Record<string, number> = { ab1: 1, ab2: 1 };
  const server = http.createServer((req, res) => {
    if (!req.url!.startsWith("/render/")) { res.writeHead(404); return res.end(); }
    loads += 1;
    const u = new URL(req.url!, "http://127.0.0.1");
    const ab = u.pathname.split("/").pop()!;
    const w = Number(u.searchParams.get("width")) || 1200;
    const wCss = u.searchParams.has("width") ? `body>[data-layer="${ab}"]{width:${w}px!important}` : "";
    res.writeHead(200, { "content-type": "text/html" });
    res.end(`<!doctype html><html><head>
      <style>html,body{margin:0}[data-layer="box"]{height:60px;background:#0000ff}@media (max-width:640px){[data-layer="box"]{background:#00ff00}}</style>
      <style id="weft-width-override">${wCss}</style>
    </head><body>
      <div data-layer="${ab}" style="width:1000px;height:120px"><div data-layer="box">hi</div></div>
    </body></html>`);
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  const renderer = new Renderer(`http://127.0.0.1:${(server.address() as import("node:net").AddressInfo).port}`, {
    contentKey: (ab) => `${ab}:${versions[ab] ?? version}`,
  });
  t.after(() => { renderer.stop(); server.close(); });

  const s1 = await renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 390, height: 120, widthOverride: 390, reuseDom: true });
  assert.equal(loads, 1);
  assert.equal(s1.width, 390);

  // Switching to 834px and 1280px reuses the loaded DOM without Page.navigate
  const s2 = await renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 834, height: 120, widthOverride: 834, reuseDom: true });
  const s3 = await renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 1280, height: 120, widthOverride: 1280, reuseDom: true });
  assert.equal(loads, 1, "multi-viewport screenshots reuse loaded DOM with zero extra Page.navigate");
  assert.equal(s2.width, 834);
  assert.equal(s3.width, 1280);

  // Returning to base width (no widthOverride) also reuses DOM and clears #weft-width-override
  const s4 = await renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 1000, height: 120, reuseDom: true });
  assert.equal(loads, 1);
  assert.equal(s4.width, 1000);

  // Editing an unrelated artboard (ab2) does not invalidate ab1
  versions.ab2 += 1;
  const s5 = await renderer.screenshot({ artboardId: "ab1", nodeId: "ab1", width: 1000, height: 120 });
  assert.equal(loads, 1, "edit on ab2 leaves ab1 cached");
  assert.equal(s5.width, 1000);
});
