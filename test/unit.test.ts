import test from "node:test";
import assert from "node:assert/strict";

test("ui root-css: parse, serialize, definedClasses, and baseStyles round-trip", async () => {
  const { WeftRootCss } = await import("../ui/src/lib/root-css.ts");
  const css = `
    :root { --brand: #0000ff; --pad: 16px; }
    .card {
      padding: var(--pad);
      &:hover { box-shadow: 0 1px 2px #000; }
      @media (max-width: 640px) { padding: 8px; }
    }
  `;
  const parsed = WeftRootCss.parse(css);
  assert.deepEqual(parsed.vars, { "--brand": "#0000ff", "--pad": "16px" });
  assert.deepEqual(parsed.rules.map((r) => [r.selector, r.media || ""]), [
    [".card", ""],
    [".card:hover", ""],
    [".card", "(max-width: 640px)"],
  ]);
  const text = WeftRootCss.toText(parsed);
  assert.deepEqual(WeftRootCss.parse(text), parsed);
  assert.deepEqual(WeftRootCss.definedClasses(parsed), ["card"]);
  const parts = WeftRootCss.canvasCssParts(parsed, "#world");
  assert.match(parts.head, /--brand: #0000ff/);
  assert.match(parts.tail, /@container weft-artboard \(max-width: 640px\)/);
});

test("ui time: stamp shows the date for steps that aren't from today", async () => {
  const { clock, stamp, fullStamp } = await import("../ui/src/editor/time.ts");
  const now = new Date(2026, 10, 28, 12, 0, 0);
  const today = new Date(2026, 10, 28, 9, 5, 0).toISOString();
  const yesterday = new Date(2026, 10, 27, 9, 5, 0).toISOString();
  const lastYear = new Date(2025, 2, 1, 9, 5, 0).toISOString();
  assert.equal(stamp(today, now), clock(today), "today: time only");
  assert.notEqual(stamp(yesterday, now), clock(yesterday));
  assert.ok(stamp(yesterday, now).endsWith(clock(yesterday)), "other days: date then time");
  assert.match(stamp(lastYear, now), /2025/, "another year shows the year");
  assert.doesNotMatch(stamp(yesterday, now), /2026/, "this year's dates omit the year");
  assert.match(fullStamp(yesterday), /2026/);
  assert.equal(stamp("not a date", now), "");
  // @ts-expect-error: checks a missing value at runtime
  assert.equal(fullStamp(undefined), "");
});

test("auto-alignment math: page-center priority, sibling edges, equal gaps, hysteresis, bypass, resize & align/distribute", async () => {
  const { computeSnapGuides, computeDistanceGuides, computeAlignUpdates } = await import("../ui/src/editor/align.ts");
  const parentRect = { x: 0, y: 0, w: 400, h: 600 };

  // 1. Page center priority over nearby sibling edge
  const centerRes = computeSnapGuides(
    { x: 152, y: 80, w: 100, h: 40 }, // centerX = 202 (2px from parent center 200)
    {
      parentRect,
      siblings: [{ id: "s1", rect: { x: 148, y: 200, w: 80, h: 40 } }], // left = 148 (4px from 152)
    },
    { zoom: 1 },
  );
  assert.equal(centerRes.rect.x, 150, "page-center wins over slightly further/lower-priority sibling edge");
  assert.equal(centerRes.centeredX, true);
  assert.ok(centerRes.lines.some((l) => l.axis === "x" && l.kind === "page-center" && l.coord === 200));

  // 2. Sibling edge alignment + ticks
  const edgeRes = computeSnapGuides(
    { x: 43, y: 120, w: 80, h: 40 },
    { parentRect, siblings: [{ id: "s1", rect: { x: 40, y: 20, w: 100, h: 40 } }] },
    { zoom: 1 },
  );
  assert.equal(edgeRes.rect.x, 40);
  const edgeLine = edgeRes.lines.find((l) => l.axis === "x" && l.coord === 40);
  assert.ok(edgeLine && edgeLine.ticks && edgeLine.ticks.length >= 2);

  // 3. Equal-gap insertion between two siblings
  const gapRes = computeSnapGuides(
    { x: 123, y: 60, w: 60, h: 40 },
    {
      parentRect: null,
      siblings: [
        { id: "a", rect: { x: 0, y: 60, w: 100, h: 40 } },
        { id: "b", rect: { x: 200, y: 60, w: 100, h: 40 } },
      ],
    },
    { zoom: 1 },
  );
  assert.equal(gapRes.rect.x, 120, "snaps cleanly to 20px gap on both left and right");
  assert.equal(gapRes.gaps.length, 2);
  assert.deepEqual(gapRes.gaps.map((g) => g.size), [20, 20]);

  // 4. Parent padding snapping
  const padRes = computeSnapGuides(
    { x: 27, y: 100, w: 80, h: 40 },
    { parentRect, parentPadding: { top: 24, right: 24, bottom: 24, left: 24 }, siblings: [] },
    { zoom: 1 },
  );
  assert.equal(padRes.rect.x, 24);
  assert.ok(padRes.lines.some((l) => l.kind === "padding" && l.coord === 24));

  // 5. Zoom-normalized threshold & sticky hysteresis exit
  const zoomLocked = computeSnapGuides(
    { x: 158, y: 50, w: 100, h: 40 }, // 8px from 150 -> snapped at 50% zoom (threshold = 12px)
    { parentRect, siblings: [] },
    { zoom: 0.5 },
  );
  assert.equal(zoomLocked.rect.x, 150);
  const stayLocked = computeSnapGuides(
    { x: 157, y: 50, w: 100, h: 40 }, // 7px from lock (> 6px enter threshold, <= 8.1px exitThreshold at 100% zoom)
    { parentRect, siblings: [] },
    { zoom: 1, prevLock: { x: { snapped: 150, kind: "page-center" } } },
  );
  assert.equal(stayLocked.rect.x, 150, "hysteresis holds snap within exit threshold");
  const released = computeSnapGuides(
    { x: 162, y: 50, w: 100, h: 40 }, // 12px away > exitThreshold (8.1px)
    { parentRect, siblings: [] },
    { zoom: 1, prevLock: { x: { snapped: 150, kind: "page-center" } } },
  );
  assert.equal(released.rect.x, 162);

  // 6. Ctrl bypass & grid fallback
  const bypassed = computeSnapGuides({ x: 152, y: 83, w: 100, h: 40 }, { parentRect, siblings: [] }, { bypass: true, snapGrid: true, gridSize: 8 });
  assert.deepEqual(bypassed.rect, { x: 152, y: 83, w: 100, h: 40 });
  assert.equal(bypassed.lines.length, 0);

  const gridOnly = computeSnapGuides({ x: 152, y: 83, w: 100, h: 40 }, { parentRect, siblings: [] }, { smartGuides: false, snapGrid: true, gridSize: 8 });
  assert.deepEqual(gridOnly.rect, { x: 152, y: 80, w: 100, h: 40 });
  assert.equal(gridOnly.lines.length, 0);

  // 7. Resize right-edge snapping to sibling edge
  const resizeRes = computeSnapGuides(
    { x: 40, y: 40, w: 98, h: 40 }, // right = 138, 2px from sibling right 140
    { parentRect, siblings: [{ id: "s1", rect: { x: 40, y: 120, w: 100, h: 40 } }] },
    { edges: { right: true }, zoom: 1 },
  );
  assert.equal(resizeRes.rect.w, 100);

  // 8. Alt distance guides
  const dists = computeDistanceGuides(
    { x: 140, y: 100, w: 60, h: 40 },
    { parentRect, siblings: [{ id: "left", rect: { x: 20, y: 100, w: 80, h: 40 } }] },
  );
  assert.equal(dists.find((d) => d.axis === "x" && d.target === "sibling")?.size, 40);
  assert.equal(dists.find((d) => d.axis === "x" && d.target === "parent")?.size, 200);
  assert.equal(dists.find((d) => d.axis === "y" && d.from === 0)?.size, 100);

  // 9. Align / Distribute / Tidy helpers
  const items = [
    { id: "a", rect: { x: 10, y: 20, w: 50, h: 30 }, movable: true },
    { id: "b", rect: { x: 100, y: 28, w: 60, h: 40 }, movable: true },
    { id: "c", rect: { x: 260, y: 14, w: 40, h: 30 }, movable: true },
    { id: "d", rect: { x: 500, y: 500, w: 40, h: 40 }, movable: false },
  ];
  assert.deepEqual(computeAlignUpdates(items, "top", { x: 0, y: 0, w: 400, h: 300 }), [
    { id: "a", top: 0 },
    { id: "b", top: 0 },
    { id: "c", top: 0 },
  ]);
  assert.deepEqual(computeAlignUpdates(items, "distribute-h"), [
    { id: "b", left: 130 },
  ]);
  assert.deepEqual(computeAlignUpdates(items, "tidy"), [
    { id: "a", top: 14 },
    { id: "b", left: 132, top: 14 },
    { id: "c", left: 264 },
  ]);
});

test("ui css-cache: caches rootParts and untouched artboards across subtree edits, reorders, and prunes", async () => {
  const { createCanvasCssCache } = await import("../ui/src/editor/css-cache.ts");
  const { WeftRootCss } = await import("../ui/src/lib/root-css.ts");

  let rootCalls = 0;
  const layerCalls: string[] = [];
  const cache = createCanvasCssCache({
    canvasCssParts(root, scope) {
      rootCalls += 1;
      return WeftRootCss.canvasCssParts(root, scope);
    },
    layerCss(layers, scope, selectorOf) {
      if (layers[0]) layerCalls.push(layers[0][0]);
      return WeftRootCss.layerCss(layers, scope, selectorOf);
    },
  });

  const root = { vars: { "--bg": "#ffffff" }, rules: [] };
  const ab1 = { id: "ab1", name: "A", tag: "div", parentId: "p1", children: ["c1"], styles: { width: "400px" }, attrs: {}, text: "" };
  const c1 = { id: "c1", name: "C1", tag: "p", parentId: "ab1", children: [], styles: { color: "red" }, attrs: {}, text: "hi" };
  const ab2 = { id: "ab2", name: "B", tag: "div", parentId: "p1", children: ["c2"], styles: { width: "400px" }, attrs: {}, text: "" };
  const c2 = { id: "c2", name: "C2", tag: "p", parentId: "ab2", children: [], styles: { color: "blue" }, attrs: {}, text: "yo" };
  const nodes: Record<string, any> = { ab1, c1, ab2, c2 };
  const sel = (id: string) => `.wn-${id}`;

  // Initial pass computes root and both artboards once.
  assert.equal(cache.rootParts(root, "#world").changed, true);
  assert.equal(cache.artboardCss(nodes, "ab1", "#world", sel).changed, true);
  assert.equal(cache.artboardCss(nodes, "ab2", "#world", sel).changed, true);
  assert.equal(rootCalls, 1);
  assert.deepEqual(layerCalls, ["ab1", "ab2"]);

  // Unchanged render hits cache for root and all artboards.
  assert.equal(cache.rootParts(root, "#world").changed, false);
  assert.equal(cache.artboardCss(nodes, "ab1", "#world", sel).changed, false);
  assert.equal(cache.artboardCss(nodes, "ab2", "#world", sel).changed, false);
  assert.equal(rootCalls, 1);
  assert.deepEqual(layerCalls, ["ab1", "ab2"]);

  // Replacing child c1 in ab1 invalidates only ab1, leaving ab2 cached.
  nodes.c1 = { ...c1, styles: { color: "green" } };
  const r1 = cache.artboardCss(nodes, "ab1", "#world", sel);
  const r2 = cache.artboardCss(nodes, "ab2", "#world", sel);
  assert.equal(r1.changed, true);
  assert.match(r1.css, /color: green/);
  assert.equal(r2.changed, false);
  assert.deepEqual(layerCalls, ["ab1", "ab2", "ab1"]);

  // Adding/reordering children under ab1 invalidates ab1 even when ab1.styles is unchanged.
  const c3 = { id: "c3", name: "C3", tag: "span", parentId: "ab1", children: [], styles: { fontSize: "12px" }, attrs: {}, text: "!" };
  nodes.c3 = c3;
  nodes.ab1 = { ...ab1, children: ["c1", "c3"] };
  const r1b = cache.artboardCss(nodes, "ab1", "#world", sel);
  assert.equal(r1b.changed, true);
  assert.match(r1b.css, /font-size: 12px/);
  assert.equal(cache.artboardCss(nodes, "ab2", "#world", sel).changed, false);
  assert.deepEqual(layerCalls, ["ab1", "ab2", "ab1", "ab1"]);

  // Root CSS replacement invalidates rootParts.
  const root2 = { vars: { "--bg": "#000000" }, rules: [] };
  const rp2 = cache.rootParts(root2, "#world");
  assert.equal(rp2.changed, true);
  assert.match(rp2.head, /--bg: #000000/);
  assert.equal(rootCalls, 2);

  // Prune drops inactive artboards so switching back rebuilds cleanly.
  cache.prune(new Set(["ab1"]));
  assert.equal(cache.artboardCss(nodes, "ab2", "#world", sel).changed, true);
  assert.deepEqual(layerCalls, ["ab1", "ab2", "ab1", "ab1", "ab2"]);
});

test("ui indexes: memoizes root CSS lookups, class usage counts, and open comment badges", async () => {
  const { createRootCssIndex, createClassUsageIndex, indexOpenComments } = await import("../ui/src/editor/indexes.ts");

  const rulesRaw: any[] = [
    { selector: ".card", styles: { display: "flex", padding: "12px" } },
    { selector: ".card", styles: { padding: "16px", gap: "8px" } },
    { selector: ".card:hover", styles: { backgroundColor: "#eeeeee" } },
    { selector: ".card", media: "(max-width: 640px)", styles: { flexDirection: "column" } },
    { selector: ".btn.primary", styles: { color: "#ffffff" } },
  ];
  let ruleReads = 0;
  const rulesProxy = new Proxy(rulesRaw, {
    get(target, prop, receiver) {
      if (typeof prop === "string" && /^\d+$/.test(prop)) ruleReads += 1;
      return Reflect.get(target, prop, receiver);
    },
  });
  const root1 = { vars: {}, rules: rulesProxy } as any;
  const rootCssIdx = createRootCssIndex();

  assert.deepEqual(rootCssIdx.baseStylesOf(root1, "card"), { display: "flex", padding: "16px", gap: "8px" });
  const initialReads = ruleReads;
  assert.ok(initialReads > 0);

  // Subsequent queries against same rootCss ref do not rescan root.rules
  assert.deepEqual(rootCssIdx.definedClasses(root1).sort(), ["btn", "card", "primary"]);
  assert.equal(rootCssIdx.rulesUsing(root1, "card").length, 2);
  assert.equal(rootCssIdx.rulesUsing(root1, "btn").length, 1);
  assert.deepEqual(rootCssIdx.effectiveClassStyles(root1, { id: "n1", name: "N", tag: "div", parentId: "ab", children: [], text: "", styles: {}, attrs: {}, classes: ["card", "missing"] }), { display: "flex", padding: "16px", gap: "8px" });
  assert.deepEqual(rootCssIdx.effectiveClassStyles(root1, { id: "n2", name: "N2", tag: "div", parentId: "ab", children: [], text: "", styles: {}, attrs: {} }), {});
  assert.equal(ruleReads, initialReads, "same rootCss reference reuses indexed maps");

  // New rootCss reference invalidates
  const root2 = { vars: {}, rules: [{ selector: ".card", styles: { display: "block" } }] } as any;
  assert.deepEqual(rootCssIdx.baseStylesOf(root2, "card"), { display: "block" });

  // Class usage index scans nodes once per (id, version, nodes)
  let ownKeyCalls = 0;
  const rawNodes = {
    a: { id: "a", name: "A", tag: "div", parentId: "p", children: [], text: "", styles: {}, attrs: {}, classes: ["card", "card"] },
    b: { id: "b", name: "B", tag: "div", parentId: "p", children: [], text: "", styles: {}, attrs: {}, classes: ["card", "btn"] },
  };
  const nodesProxy = new Proxy(rawNodes, {
    ownKeys(target) { ownKeyCalls += 1; return Reflect.ownKeys(target); },
  });
  const doc1 = { id: "proj1", version: 5, nodes: nodesProxy } as any;
  const usageIdx = createClassUsageIndex();
  assert.equal(usageIdx.count(doc1, "card"), 2);
  assert.equal(usageIdx.count(doc1, "btn"), 1);
  assert.equal(usageIdx.count(doc1, "unused"), 0);
  assert.equal(ownKeyCalls, 1, "nodes scanned once across multiple classUsage queries");

  // Version change invalidates class usage cache
  const doc2 = { id: "proj1", version: 6, nodes: { a: rawNodes.a } } as any;
  assert.equal(usageIdx.count(doc2, "card"), 1);
  assert.equal(usageIdx.count(doc2, "btn"), 0);

  // Open comment badge indexing
  const badges = indexOpenComments([
    { id: "c1", nodeId: "n1", status: "open" },
    { id: "c2", nodeId: "n1", status: "replied" },
    { id: "c3", nodeId: "n1", status: "resolved" },
    { id: "c4", nodeId: "n2", status: "resolved" },
    { id: "c5", nodeId: "n3", status: "open" },
  ] as any[]);
  assert.deepEqual(badges.get("n1"), { count: 2, replied: true });
  assert.equal(badges.get("n2"), undefined);
  assert.deepEqual(badges.get("n3"), { count: 1, replied: false });
});

test("ui desktop bridge: detects Wails environment and resolves public origin cleanly", async () => {
  const { isDesktop, publicOrigin, initRuntime, setRuntimePublicUrl } = await import("../ui/src/lib/desktop.ts");

  const webWin = { location: { hostname: "127.0.0.1", origin: "http://127.0.0.1:41234" } };
  const wailsHostWin = { location: { hostname: "wails.localhost", origin: "wails://wails.localhost" } };
  const wailsRuntimeWin = { runtime: { BrowserOpenURL: () => {} }, location: { hostname: "localhost", origin: "wails://wails.localhost" } };

  assert.equal(isDesktop(undefined), false);
  assert.equal(isDesktop(webWin), false);
  assert.equal(isDesktop(wailsHostWin), true);
  assert.equal(isDesktop(wailsRuntimeWin), true);

  assert.equal(publicOrigin(webWin), "http://127.0.0.1:41234");
  assert.equal(publicOrigin(wailsHostWin), "http://127.0.0.1:3000");

  const info = await initRuntime((async () => ({
    ok: true,
    json: async () => ({ publicUrl: "http://127.0.0.1:3456/", mcpUrl: "http://127.0.0.1:3456/mcp", version: "0.3.0" }),
  })) as unknown as typeof fetch, wailsHostWin);
  assert.deepEqual(info, { publicUrl: "http://127.0.0.1:3456", mcpUrl: "http://127.0.0.1:3456/mcp", version: "0.3.0" });
  assert.equal(publicOrigin(wailsHostWin), "http://127.0.0.1:3456");
  // Browser mode still uses its real location.origin rather than overwriting with runtime publicUrl.
  assert.equal(publicOrigin(webWin), "http://127.0.0.1:41234");

  // Reset and verify Wails Go binding fallback if /api/runtime fails.
  setRuntimePublicUrl("");
  const infoFallback = await initRuntime((async () => { throw new Error("offline"); }) as unknown as typeof fetch, {
    location: { hostname: "wails.localhost", origin: "wails://wails.localhost" },
    go: { main: { DesktopApp: { GetServerInfo: async () => ({ publicUrl: "http://127.0.0.1:4001/" }) } } },
  });
  assert.deepEqual(infoFallback, { publicUrl: "http://127.0.0.1:4001", mcpUrl: "http://127.0.0.1:4001/mcp" });
  assert.equal(publicOrigin(wailsHostWin), "http://127.0.0.1:4001");
  setRuntimePublicUrl("");
});

test("ui desktop helpers: parses workspace names, normalizes settings, and handles needsWorkspace runtime", async () => {
  const { folderDisplayName, normalizeDesktopSettings, desktopAppBindings, initRuntime, setRuntimePublicUrl } = await import("../ui/src/lib/desktop.ts");

  assert.equal(folderDisplayName("/Users/alex/Documents/Weft"), "Weft");
  assert.equal(folderDisplayName("C:\\Users\\alex\\DesignWork\\"), "DesignWork");
  assert.equal(folderDisplayName(""), "");

  assert.deepEqual(normalizeDesktopSettings({
    defaultWorkspaceDir: "/tmp/ws",
    recentWorkspaces: ["/tmp/a", "", "/tmp/b"],
    autoOpenDefault: true,
  }), {
    defaultWorkspaceDir: "/tmp/ws",
    recentWorkspaces: ["/tmp/a", "/tmp/b"],
    autoOpenDefault: true,
  });

  const fakeWin = {
    location: { hostname: "wails.localhost", origin: "wails://wails.localhost" },
    go: {
      main: {
        DesktopApp: {
          SelectWorkspace: async () => ({ publicUrl: "http://127.0.0.1:4100", mcpUrl: "http://127.0.0.1:4100/mcp", dataDir: "/tmp/ws", needsWorkspace: false }),
          GetSyncSnapshot: async () => ({ state: { source: "init", state: null }, projects: { projects: [] } }),
        },
      },
    },
  };
  assert.ok(desktopAppBindings(fakeWin)?.SelectWorkspace);
  assert.ok(desktopAppBindings(fakeWin)?.GetSyncSnapshot);

  setRuntimePublicUrl("");
  const info = await initRuntime((async () => ({
    ok: true,
    json: async () => ({
      publicUrl: "http://127.0.0.1:4100",
      mcpUrl: "http://127.0.0.1:4100/mcp",
      version: "0.3.0",
      desktop: true,
      needsWorkspace: true,
      dataDir: "",
      settings: { defaultWorkspaceDir: "/Users/alex/Documents/Weft", recentWorkspaces: ["/Users/alex/Work"], autoOpenDefault: false },
    }),
  })) as unknown as typeof fetch, fakeWin);

  assert.deepEqual(info, {
    publicUrl: "http://127.0.0.1:4100",
    mcpUrl: "http://127.0.0.1:4100/mcp",
    version: "0.3.0",
    desktop: true,
    needsWorkspace: true,
    dataDir: "",
    settings: {
      defaultWorkspaceDir: "/Users/alex/Documents/Weft",
      recentWorkspaces: ["/Users/alex/Work"],
      autoOpenDefault: false,
    },
  });
  setRuntimePublicUrl("");
});
