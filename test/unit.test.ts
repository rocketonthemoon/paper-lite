import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";

import {
  HttpError,
  cleanName,
  cleanTag,
  emptyPage,
  emptyProject,
  lenientMerge,
  mergeAttrs,
  mergeStyles,
  normalizeProject,
  cleanClassList,
  mergeRootCss,
  parseRootCss,
  rootCssText,
  varsIn,
  rootBaseClasses,
  definedRootClasses,
  analyzeRootCssUsage,
  pruneUnusedRootCss,
} from "../server/model.ts";
import { htmlToSpecs, parseInlineStyle } from "../server/html-import.ts";
import { expandIconSpecs, parseSvgIcon } from "../server/icons.ts";
import { AssetLibrary, inferUploadMeta, isPrivateIp, parseMultipartAsset } from "../server/assets.ts";
import { FontLibrary, familiesIn, parseFontFileName, renameWithRetry } from "../server/fonts.ts";
import { analyzeDesignLint, exportDesignTokens, importDesignTokens } from "../server/design-tokens.ts";
import { extractCustomFontFamilies, parseRgbaColor, blendColor, contrastRatio, isLargeText, buildDomAuditScript } from "../server/audit.ts";
import type { Doc } from "../server/types.ts";

test("model: cleanTag normalises case and rejects disallowed tags", () => {
  assert.equal(cleanTag("DIV"), "div");
  assert.equal(cleanTag("Section"), "section");
  assert.equal(cleanTag(""), "div");
  assert.equal(cleanTag("svg"), "svg");
  assert.throws(() => cleanTag("script"), HttpError);
  assert.throws(() => cleanTag("iframe"), HttpError);
});

test("model: mergeStyles converts numbers, deletes empty/null, blocks unsafe values", () => {
  const s1 = mergeStyles({}, { width: 320, height: "auto", opacity: 0.5, fontWeight: 600, zIndex: 2 });
  assert.deepEqual(s1, {
    width: "320px",
    height: "auto",
    opacity: "0.5",
    fontWeight: "600",
    zIndex: "2",
  });

  const s2 = mergeStyles(s1, { width: null, height: "", backgroundColor: "#0000ff" });
  assert.deepEqual(s2, {
    opacity: "0.5",
    fontWeight: "600",
    zIndex: "2",
    backgroundColor: "#0000ff",
  });

  assert.throws(() => mergeStyles({}, { "font-size": "12px" }), /camelCase/);
  assert.throws(() => mergeStyles({}, { width: Infinity }), /Invalid number/);
  assert.throws(() => mergeStyles({}, { color: "red; background:url(x)" }), /Unsafe value/);
  assert.throws(() => mergeStyles({}, { backgroundImage: "javascript:alert(1)" }), /Unsafe value/);
  assert.throws(() => mergeStyles({}, { width: "expression(alert(1))" }), /Unsafe value/);
});

test("model: mergeAttrs validates HTML URLs and SVG presentation attributes", () => {
  const a = mergeAttrs({}, { href: "https://example.com", alt: "logo" }, "a");
  assert.deepEqual(a, { href: "https://example.com", alt: "logo" });
  assert.deepEqual(mergeAttrs(a, { href: null }, "a"), { alt: "logo" });

  // Bare relative URLs (no scheme, no leading slash) are accepted alongside "./", "../", "/" and "#fragment",
  // so an agent can link from one project page to another without bypass MCP.
  for (const ok of ["./tools.html", "../tools.html", "tools.html", "docs/intro.html", "/about", "#section", "https://x.dev", "http://localhost:3000/api/assets/abc.png", "https://example.com:8443/wiki/File:Logo.png", "http://[::1]:3000/a.png", "data:image/png;base64,AAA"]) {
    assert.deepEqual(mergeAttrs({}, { src: ok }, "img"), { src: ok }, `should accept ${ok}`);
  }
  // Schemes that aren't http(s) or data:image, plus ".." and " " (whitespace), are still refused.
  for (const bad of ["javascript:alert(1)", "vbscript:msgbox(1)", "mailto:foo@bar", "tel:+1234567890", "file:///etc/passwd", "http://javascript:alert(1)", "data:audio/wav;base64,AAA", "..", "foo bar.html"]) {
    assert.throws(() => mergeAttrs({}, { href: bad }, "a"), /Unsafe URL/, `should reject ${bad}`);
  }
  assert.throws(() => mergeAttrs({}, { onclick: "evil()" }, "div"), /not supported/);

  const svg = mergeAttrs({}, { viewBox: "0 0 32 32", fill: "#0000ff", "stroke-width": "2" }, "svg");
  assert.deepEqual(svg, { viewBox: "0 0 32 32", fill: "#0000ff", "stroke-width": "2" });
  assert.throws(() => mergeAttrs({}, { href: "#bad" }, "svg"), /not supported/);
  assert.throws(() => mergeAttrs({}, { fill: "url(#grad)" }, "path"), /Unsafe value/);
});

test("model: mergeAttrs allows safe semantic attributes (type, role, aria-*, title, tabindex, target, rel)", () => {
  assert.deepEqual(
    mergeAttrs({}, { type: "button", role: "switch", "aria-label": "Toggle dark mode", "aria-pressed": "false", title: "Hi", tabindex: "0" }, "button"),
    { type: "button", role: "switch", "aria-label": "Toggle dark mode", "aria-pressed": "false", title: "Hi", tabindex: "0" },
  );
  assert.deepEqual(mergeAttrs({}, { href: "https://x.dev", target: "_blank" }, "a"), { href: "https://x.dev", target: "_blank", rel: "noopener noreferrer" });
  assert.deepEqual(mergeAttrs({}, { target: "_blank", rel: "noopener" }, "a"), { target: "_blank", rel: "noopener" });

  assert.throws(() => mergeAttrs({}, { type: "evil" }, "button"), /Unsupported value for type/);
  assert.throws(() => mergeAttrs({}, { type: "button" }, "div"), /only supported on <button>/);
  assert.throws(() => mergeAttrs({}, { target: "_top" }, "a"), /Unsupported value for target/);
  assert.throws(() => mergeAttrs({}, { role: "x\" onclick=\"y" }, "div"), /Unsafe value for role/);
  assert.throws(() => mergeAttrs({}, { "aria-label": "a\u0000b" }, "div"), /Unsafe value/);
  assert.throws(() => mergeAttrs({}, { "aria-label": "<script>x</script>" }, "div"), /Unsafe value for aria-label/);
  assert.throws(() => mergeAttrs({}, { title: "a > b" }, "div"), /Unsafe value for title/);
  assert.deepEqual(mergeAttrs({}, { "aria-label": "x".repeat(200) }, "div"), { "aria-label": "x".repeat(200) });
  assert.throws(() => mergeAttrs({}, { "aria-label": "x".repeat(201) }, "div"), /too long/);
  assert.deepEqual(mergeAttrs({}, { tabindex: "-1" }, "div"), { tabindex: "-1" });
  for (const bad of ["1.5", "abc", "1000", "0 onclick"]) assert.throws(() => mergeAttrs({}, { tabindex: bad }, "div"), /Unsafe value for tabindex/, bad);
  for (const bad of ["onclick", "onmouseover", "style", "id", "class", "aria-", "data-x"]) {
    assert.throws(() => mergeAttrs({}, { [bad]: "1" }, "div"), /not supported/, bad);
  }
});

test("model: lenientMerge keeps valid properties and records capped warnings", () => {
  const warnings = [];
  const res = lenientMerge(mergeStyles, { width: 100, "bad-key": 12, color: "#0a0b0d", height: "x;y" }, warnings, "Card");
  assert.deepEqual(res, { width: "100px", color: "#0a0b0d" });
  assert.equal(warnings.length, 2);
  assert.match(warnings[0], /Card:/);
});

test("model: cleanName, emptyProject, and normalizeProject handle legacy & malformed docs", () => {
  assert.equal(cleanName("   "), "Untitled");
  assert.equal(cleanName("a".repeat(200)).length, 120);
  assert.equal(emptyPage("Spec", "pg01").name, "Spec");

  const p = emptyProject("abcd1234", "  Demo  ");
  assert.equal(p.id, "abcd1234");
  assert.equal(p.name, "Demo");
  assert.equal(p.pages.length, 1);
  assert.equal(p.nodes[p.rootId].name, "Page 1");

  const warnings = [];
  const legacy = normalizeProject({
    rootId: "root",
    nodes: {
      root: { id: "root", name: "Main", tag: "div", children: ["ab1", "missing", "ab1"] },
      ab1: { id: "ab1", name: "Hero", tag: "script", children: [], text: "Hello", styles: { width: 390, bad: "{bad}" } },
    },
  }, { id: "proj1", warnings });

  assert.deepEqual(legacy.pages, ["root"]);
  assert.deepEqual(legacy.nodes.root.children, ["ab1"]); // deduped & skipped missing
  assert.equal(legacy.nodes.ab1.tag, "div"); // downgraded with warning
  assert.deepEqual(legacy.nodes.ab1.styles, { width: "390px" });
  assert.equal(warnings.length, 2);

  assert.throws(() => normalizeProject({ nodes: {} }), /no pages/);
  assert.throws(() => normalizeProject(null), /nodes object/);
});

test("model: normalizeProject keeps comment page, layer name and resolved time across reloads", () => {
  const doc = {
    rootId: "root",
    nodes: { root: { id: "root", name: "Main", tag: "div", children: [] } },
    comments: [
      { id: "c1", nodeId: "gone1", pageId: "root", layerName: "Deleted card", status: "resolved", resolvedAt: "2026-01-02T00:00:00.000Z", messages: [{ text: "hi" }] },
      { id: "c2", nodeId: "n2", pageId: "../../x", layerName: 42, messages: [{ text: "yo" }] },
    ],
  };
  const [kept, cleaned] = normalizeProject(doc, { id: "p1" }).comments;
  assert.equal(kept.pageId, "root");
  assert.equal(kept.layerName, "Deleted card");
  assert.equal(kept.resolvedAt, "2026-01-02T00:00:00.000Z");
  assert.equal(cleaned.pageId, undefined, "invalid page ids are dropped");
  assert.equal(cleaned.layerName, undefined, "non-string layer names are dropped");
});

test("model: normalizeProject preserves linkedGroupId, previewWidths, and shared linked children while dropping dangling IDs", () => {
  const mkRaw = (order: string[]) => ({
    pages: ["p1"],
    rootId: "p1",
    nodes: {
      p1: { id: "p1", name: "Page 1", tag: "div", children: order },
      desk: {
        id: "desk", name: "Desktop", tag: "div", parentId: "p1",
        linkedGroupId: "grp1", previewWidths: [1280, -10, 1440],
        children: ["hero", "ghostChild"],
      },
      mob: {
        id: "mob", name: "Mobile", tag: "div", parentId: "p1",
        linkedGroupId: "grp1",
        children: ["hero", "hero", "ghostChild"],
      },
      hero: {
        id: "hero", name: "Hero", tag: "section", parentId: "desk",
        linkedGroupId: "grp1", children: ["copy"],
      },
      copy: {
        id: "copy", name: "Copy", tag: "p", parentId: "hero",
        linkedGroupId: "grp1", text: "Hi", children: [],
      },
    },
  });
  for (const order of [["desk", "mob"], ["mob", "desk"]]) {
    const doc = normalizeProject(mkRaw(order), { id: "linkedproj" });
    assert.equal(doc.nodes.desk.linkedGroupId, "grp1");
    assert.equal(doc.nodes.mob.linkedGroupId, "grp1");
    assert.deepEqual(doc.nodes.desk.previewWidths, [1280, 1440]);
    assert.deepEqual(doc.nodes.desk.children, ["hero"]);
    assert.deepEqual(doc.nodes.mob.children, ["hero"]);
    assert.equal(doc.nodes.hero.linkedGroupId, "grp1");
    assert.equal(doc.nodes.copy.linkedGroupId, "grp1");
  }
});

test("html-import: parseInlineStyle handles urls, quotes, vendor prefixes, and custom props", () => {
  const styles = parseInlineStyle(
    "color: #0000ff !important; background-image: url('data:image/svg+xml;utf8,<svg/>'); -webkit-backdrop-filter: blur(8px); --token: 4px; font-size: 16px;"
  );
  assert.deepEqual(styles, {
    color: "#0000ff",
    backgroundImage: "url('data:image/svg+xml;utf8,<svg/>')",
    WebkitBackdropFilter: "blur(8px)",
    fontSize: "16px",
  });
});

test("html-import: htmlToSpecs parses layout, aliases, SVG namespace, mixed text, and strips scripts", () => {
  const { specs, warnings } = htmlToSpecs(`
    <!-- ignored comment -->
    <script>alert(1)</script>
    <section data-name="Hero Card" class="hero" onclick="bad()" style="display:flex; flex-direction:column; gap:12px">
      <h1>Welcome <b>team</b> today</h1>
      <svg viewBox="0 0 24 24"><defs><path d="M1 1 L10 10"/></defs></svg>
      <img src="https://example.com/a.png" alt="Preview">
    </section>
  `);
  assert.equal(specs.length, 1);
  assert.deepEqual(warnings, [`Event handler attribute "onclick" isn't allowed; dropped`]);
  assert.deepEqual(specs[0].classes, ["hero"], "class names are kept for the root CSS");

  const root = specs[0];
  assert.equal(root.name, "Hero Card");
  assert.equal(root.tag, "section");
  assert.equal(root.styles.flexDirection, "column");
  assert.equal(root.children.length, 3);

  const h1 = root.children[0];
  assert.equal(h1.tag, "h1");
  assert.equal(h1.children.length, 3);
  assert.equal(h1.children[0].text, "Welcome ");
  assert.equal(h1.children[1].tag, "strong");
  assert.equal(h1.children[1].text, "team");
  assert.equal(h1.children[2].text, " today");

  const svg = root.children[1];
  assert.equal(svg.tag, "svg");
  assert.equal(svg.attrs.viewBox, "0 0 24 24");
  assert.equal(svg.children[0].tag, "g"); // defs -> g alias

  const img = root.children[2];
  assert.equal(img.tag, "img");
  assert.equal(img.attrs.alt, "Preview");
});

test("html-import: lossy tag mappings warn once per tag; same-meaning swaps stay quiet", () => {
  const { specs, warnings } = htmlToSpecs(`<b>x</b><i>y</i><table><tr><td>a</td><td>b</td></tr></table><table></table><input>`);
  assert.deepEqual(specs.map((s) => s.tag), ["strong", "em", "div", "div", "div"]);
  assert.equal(warnings.filter((w) => /<table>/.test(w)).length, 1, "one warning per tag, not per element");
  assert.equal(warnings.filter((w) => /<td>/.test(w)).length, 1);
  assert.ok(warnings.some((w) => /<tr>/.test(w)) && warnings.some((w) => /<input>/.test(w)));
  assert.ok(!warnings.some((w) => /<b>|<i>/.test(w)), "b/i map silently");
  assert.deepEqual(htmlToSpecs("<b>bold</b><em>e</em>").warnings, []);
});

test("fonts: parseFontFileName, familiesIn, and FontLibrary manage Google and uploaded fonts", async () => {
  assert.deepEqual(parseFontFileName("Inter-SemiBoldItalic.woff2"), { family: "Inter", weight: 600, style: "italic" });
  assert.deepEqual(parseFontFileName("GeistMono_VariableFont[wght].ttf"), { family: "Geist Mono", weight: 400, style: "normal" });
  assert.deepEqual(familiesIn("'Geist', system-ui, sans-serif"), ["Geist", "system-ui", "sans-serif"]);

  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "pl-fonts-"));
  try {
    const lib = new FontLibrary(tmp);
    await lib.load();
    assert.ok(lib.families().includes("Geist"));
    assert.ok(lib.families().includes("Geist Mono"));

    await assert.rejects(() => lib.remove("builtin-geist"), /Built-in fonts/);

    const g = await lib.addGoogle({ family: "Space Grotesk", axes: "wght@400;700" });
    assert.equal(g.source, "google");
    await assert.rejects(() => lib.addGoogle({ family: "Space Grotesk" }), /already in the library/);
    await assert.rejects(() => lib.addGoogle({ family: "Bad;Font" }), /Invalid Google Fonts/);

    // Minimal valid WOFF2 header signature
    const woff2 = Buffer.concat([Buffer.from("wOF2"), Buffer.alloc(64)]);
    const up = await lib.addUpload({ fileName: "CustomSans-Bold.woff2", data: woff2 });
    assert.equal(up.format, "woff2");
    assert.equal(up.weight, 700);
    assert.equal(up.family, "Custom Sans");
    assert.ok(lib.fileFor(up.file!));

    const css = lib.css({ families: ["Space Grotesk", "Custom Sans"], baseUrl: "http://localhost:3000" });
    assert.match(css, /fonts\.googleapis\.com\/css2\?family=Space\+Grotesk:wght@400;700/);
    assert.match(css, /@font-face/);
    assert.match(css, /Custom Sans/);

    await assert.rejects(() => lib.addUpload({ fileName: "bad.woff2", data: Buffer.from("NOTAFONT") }), /Not a font file/);

    await lib.remove(up.id);
    assert.equal(lib.fileFor(up.file!), null);
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});

test("fonts: overlapping library changes all succeed and are all saved", async () => {
  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "pl-fonts-race-"));
  try {
    const lib = new FontLibrary(tmp);
    await lib.load();
    const families = ["Inter", "Manrope", "Sora", "Outfit", "Lexend", "Urbanist", "Figtree", "Onest"];
    const added = await Promise.all(families.map((family) => lib.addGoogle({ family })));
    await Promise.all(added.slice(0, 3).map((f) => lib.remove(f.id)));

    const onDisk = JSON.parse(await fs.readFile(path.join(tmp, "fonts.json"), "utf8")).map((f) => f.family).sort();
    assert.deepEqual(onDisk, families.slice(3).sort(), "fonts.json reflects every change");
    assert.deepEqual((await fs.readdir(tmp)).filter((f) => f.endsWith(".tmp")), [], "no temp files left");
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});

test("fonts: addGoogle rejects 400/404 from Google Fonts and accepts with warning when offline", async () => {
  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "pl-fonts-google-"));
  try {
    const lib = new FontLibrary(tmp);
    await lib.load();

    // 1. Google Fonts 400 / 404 refuses the family without adding it
    await assert.rejects(
      () => lib.addGoogle({
        family: "Definitely Not A Font 123",
        fetchImpl: async (url) => {
          assert.equal(String(url), "https://fonts.googleapis.com/css2?family=Definitely+Not+A+Font+123&display=swap");
          return new Response("Missing font family", { status: 400 });
        },
      }),
      (err) => err instanceof HttpError && err.status === 400 && /was not found/.test(err.message),
    );
    await assert.rejects(
      () => lib.addGoogle({
        family: "Inter",
        axes: "wght@999",
        fetchImpl: async () => new Response("Missing axes", { status: 404 }),
      }),
      (err) => err instanceof HttpError && err.status === 400 && /axes "wght@999"/.test(err.message),
    );
    assert.equal(lib.list().some((f) => f.family === "Definitely Not A Font 123"), false);

    // 2. Network error (offline) accepts with a warning, without persisting the warning on disk
    const offline = await lib.addGoogle({
      family: "Offline Sans",
      fetchImpl: async () => { throw new TypeError("fetch failed"); },
    });
    assert.equal(offline.family, "Offline Sans");
    assert.match(offline.warning || "", /Could not reach Google Fonts/);

    // 3. Upstream 5xx accepts with a warning
    const flaky = await lib.addGoogle({
      family: "Flaky Sans",
      fetchImpl: async () => new Response("Unavailable", { status: 503 }),
    });
    assert.match(flaky.warning || "", /HTTP 503/);

    // 4. Verified 200 succeeds without a warning
    const verified = await lib.addGoogle({
      family: "Verified Sans",
      axes: "wght@400;700",
      fetchImpl: async (url) => {
        assert.equal(String(url), "https://fonts.googleapis.com/css2?family=Verified+Sans:wght@400;700&display=swap");
        return new Response("@font-face {}", { status: 200 });
      },
    });
    assert.equal(verified.warning, undefined);

    // 5. Concurrent duplicate requests for the same family reject the second after verification
    const slowOk = async () => {
      await new Promise((r) => setTimeout(r, 20));
      return new Response("@font-face {}", { status: 200 });
    };
    const [r1, r2] = await Promise.allSettled([
      lib.addGoogle({ family: "Race Sans", fetchImpl: slowOk }),
      lib.addGoogle({ family: "Race Sans", fetchImpl: slowOk }),
    ]);
    assert.equal([r1, r2].filter((r) => r.status === "fulfilled").length, 1);
    assert.equal([r1, r2].filter((r) => r.status === "rejected").length, 1);

    const onDisk = JSON.parse(await fs.readFile(path.join(tmp, "fonts.json"), "utf8"));
    assert.ok(onDisk.every((f) => f.warning === undefined), "warning is transient and never persisted to fonts.json");
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});

test("fonts: renameWithRetry renames, and fails fast on errors that aren't transient locks", async () => {
  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "pl-rename-"));
  try {
    const a = path.join(tmp, "a.json"), b = path.join(tmp, "b.json");
    await fs.writeFile(a, "{}");
    await renameWithRetry(a, b);
    assert.equal(await fs.readFile(b, "utf8"), "{}");
    const t0 = Date.now();
    await assert.rejects(() => renameWithRetry(path.join(tmp, "missing.json"), b), { code: "ENOENT" });
    assert.ok(Date.now() - t0 < 100, "a missing file is not retried");
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});

test("audit: WCAG color, contrast, font extraction, and script generation", () => {
  assert.deepEqual(
    extractCustomFontFamilies("'Bebas Neue', 'Inter', system-ui, sans-serif"),
    ["Bebas Neue", "Inter"],
  );
  assert.deepEqual(extractCustomFontFamilies("system-ui, -apple-system, sans-serif"), []);

  assert.deepEqual(parseRgbaColor("rgb(255, 0, 128)"), { r: 255, g: 0, b: 128, a: 1 });
  assert.deepEqual(parseRgbaColor("rgba(0, 0, 0, 0.5)"), { r: 0, g: 0, b: 0, a: 0.5 });
  assert.equal(parseRgbaColor("not-a-color"), null);

  const halfBlackOnWhite = blendColor({ r: 0, g: 0, b: 0, a: 0.5 }, { r: 255, g: 255, b: 255, a: 1 });
  assert.equal(Math.round(halfBlackOnWhite.r), 128);

  assert.equal(contrastRatio("rgb(0, 0, 0)", "rgb(255, 255, 255)"), 21);
  assert.ok(contrastRatio("rgb(153, 153, 153)", "rgb(255, 255, 255)")! < 4.5);
  assert.ok(contrastRatio("rgba(0, 0, 0, 0.5)", "rgb(255, 255, 255)")! < 4.5);

  assert.equal(isLargeText("24px", "400"), true);
  assert.equal(isLargeText("19px", "700"), true);
  assert.equal(isLargeText("16px", "400"), false);

  const script = buildDomAuditScript({ artboardId: "ab123456", width: 390, checkContrast: true });
  assert.match(script, /ab123456/);
  assert.match(script, /brokenImages/);
  assert.match(script, /lowContrast/);
  assert.match(script, /missingGlyphs/);
  assert.match(script, /getNotdef/);
  assert.match(script, /isBackdropLayer/);
});

test("root CSS: nesting, states and @media parse into ordered rules and round-trip as text", () => {
  const css = `/* brand */
    :root { --brand: #0000ff; --pad: 16px }
    @media (prefers-color-scheme: dark) { :root { --brand: #9ab8ff; } }
    .card {
      padding: var(--pad);
      &:hover { box-shadow: 0 1px 2px #000; }
      & > .title { font-size: 20px; }
      .icon, .badge { width: 16px; }
      &__footer { margin-top: 8px; }
      &.is-active:not(:first-child) { outline: 1px solid var(--brand); }
      @media (max-width: 640px) { padding: 8px; &:hover { box-shadow: none; } @media (min-width: 320px) { gap: 4px; } }
    }
    ul li:nth-child(2n + 1)::before { content: "•"; }
    .btn:has(> svg) { gap: 6px; --btn-gap: 6px; }`;
  const parsed = parseRootCss(css);
  assert.deepEqual(parsed.vars, { "--brand": "#0000ff", "--pad": "16px" });
  assert.deepEqual(parsed.rules.map((r) => [r.selector, r.media || ""]), [
    [":root", "(prefers-color-scheme: dark)"],
    [".card", ""],
    [".card:hover", ""],
    [".card > .title", ""],
    [".card .icon, .card .badge", ""],
    [".card__footer", ""],
    [".card.is-active:not(:first-child)", ""],
    [".card", "(max-width: 640px)"],
    [".card:hover", "(max-width: 640px)"],
    [".card", "(max-width: 640px) and (min-width: 320px)"],
    ["ul li:nth-child(2n + 1)::before", ""],
    [".btn:has(> svg)", ""],
  ]);
  assert.deepEqual(parsed.rules[11].styles, { gap: "6px", "--btn-gap": "6px" }, "classes can scope their own variables");

  const root = mergeRootCss(null, { css }, { replace: true });
  const text = rootCssText(root);
  assert.match(text, /^\.card \{\n {2}padding: var\(--pad\);\n {2}&:hover \{\n {4}box-shadow: 0 1px 2px #000;\n {2}\}\n {2}& > \.title \{/m, "rules nest under their class");
  assert.match(text, / {2}@media \(max-width: 640px\) \{\n {4}padding: 8px;\n {4}&:hover \{/);
  assert.deepEqual(mergeRootCss(null, { css: text }, { replace: true }), root, "the text round-trips exactly");
  assert.deepEqual(definedRootClasses(root).sort(), ["badge", "btn", "card", "card__footer", "icon", "is-active", "title"]);
  assert.deepEqual(rootBaseClasses(root), { card: { padding: "var(--pad)" }, card__footer: { marginTop: "8px" } });

  for (const [bad, why] of [
    ["#id { color: red; }", /ids and attribute selectors/],
    [".a[href] { color: red; }", /ids and attribute selectors/],
    ["& { color: red; }", /& only works inside a rule/],
    [".a { color: red;", /Missing "\}"/],
    [".a { color: red; } }", /Unexpected "\}"/],
    ["@supports (display: grid) { .a { color: red; } }", /@supports isn't supported/],
    [".a:hoverx { color: red; }", /:hoverx isn't supported/],
    ["table { color: red; }", /<table> isn't a canvas tag/],
    ["color: red;", /needs a selector/],
    [".a::before .b { color: red; }", /Nothing can follow a pseudo-element/],
    [":root { color: red; }", /only holds variables/],
    [".a { :root { --x: 1px; } }", /:root can't be nested/],
    [".a:nth-child(foo) { color: red; }", /Bad :nth-child\(\) argument/],
    ["@media { .a { color: red; } }", /needs a query/],
    ["@media (max-width: 1px), print { .a { @media (min-width: 1px) { color: red; } } }", /comma lists/],
    [".a { b { c { d { e { f { g { h { i { color: red; } } } } } } } } }", /Nesting is limited|isn't a canvas tag/],
    [".a { color red; }", /Bad declaration/],
    ["/* open", /Unclosed/],
  ] as [string, RegExp][]) assert.throws(() => parseRootCss(bad), why, bad);
  assert.throws(() => mergeRootCss(null, { css: ".a { color: red; } } .b { x: y }" }), (err) => err instanceof HttpError && err.status === 400);
  assert.throws(() => mergeRootCss(null, { css: ".a { background: url(javascript:alert(1)); }" }), /Unsafe value/);
  assert.throws(() => mergeRootCss(null, { css: ".a { color: red</style> }" }), /Unsafe value|Bad declaration/);
});

test("root CSS: merging text, vars and classes keeps rule order and validates everything", () => {
  let root = mergeRootCss(null, { css: ".card { padding: 4px; &:hover { color: red; } }" });
  root = mergeRootCss(root, { css: ".card { margin: 0; } .pill { border-radius: 999px; }", vars: { "--gap": 8 } });
  assert.deepEqual(root.rules.map((r) => r.selector), [".card", ".card:hover", ".pill"], "same selector + media merges in place");
  assert.deepEqual(root.rules[0].styles, { padding: "4px", margin: "0" });
  assert.equal(root.vars["--gap"], "8");
  root = mergeRootCss(root, { classes: { card: { padding: null }, chip: { gap: 4 }, pill: null } });
  assert.deepEqual(root.rules.map((r) => r.selector), [".card", ".card:hover", ".chip"]);
  assert.equal(root.rules[2].styles.gap, "4px");
  assert.deepEqual(mergeRootCss(root, { classes: { card: { margin: null } } }).rules.map((r) => r.selector), [".card:hover", ".chip"], "an emptied rule is removed");
  const replaced = mergeRootCss(root, { css: ".a { color: red; } .b { color: blue; } .a { color: green; }" }, { replace: true });
  assert.deepEqual(replaced.rules.map((r) => r.selector), [".a", ".b", ".a"], "replace keeps the author's order exactly");
  assert.deepEqual(replaced.vars, {});
  assert.equal(root.rules[0].styles.margin, "0", "merging never mutates the base");
  assert.throws(() => mergeRootCss(null, { vars: { color: "red" } }), /--color-primary/);
  assert.throws(() => mergeRootCss(null, { classes: { "a b": {} } }), /start with a letter/);
  assert.throws(() => mergeRootCss(null, { classes: { a: { "font-size": "1px" } } }), /camelCase/);
  assert.throws(() => mergeRootCss(null, { classes: { a: ["bad"] } }), /object of camelCase/);

  assert.deepEqual(cleanClassList("card  card primary"), ["card", "primary"]);
  assert.deepEqual(cleanClassList(["a", "", null]), ["a"]);
  assert.throws(() => cleanClassList(["9lives"]), /start with a letter/);
  assert.deepEqual(varsIn("1px solid var(--line, var(--fallback))"), ["--line", "--fallback"]);
});

test("root CSS: key cleaning, null deletions, @media canonicalization, and unused CSS pruning", () => {
  // P0 #1: quoted/trimmed keys and null deletions on both vars and classes
  let root = mergeRootCss(null, {
    vars: { "\"--nf-border\"": "1px solid #333", " --nf-keep ": "#fff" },
    classes: { "\"nf-mobile-btn-list\"": { display: "flex", gap: 8 }, "nf-card": { padding: 12 } },
  });
  assert.deepEqual(root.vars, { "--nf-border": "1px solid #333", "--nf-keep": "#fff" });
  assert.deepEqual(rootBaseClasses(root), {
    "nf-mobile-btn-list": { display: "flex", gap: "8px" },
    "nf-card": { padding: "12px" },
  });
  root = mergeRootCss(root, { vars: { "--nf-border": null }, classes: { "nf-mobile-btn-list": null } });
  assert.deepEqual(root.vars, { "--nf-keep": "#fff" });
  assert.deepEqual(rootBaseClasses(root), { "nf-card": { padding: "12px" } });

  root = mergeRootCss(root, { vars: { " \"--nf-keep\" ": null }, classes: { "'nf-card'": null } });
  assert.deepEqual(root.vars, {});
  assert.deepEqual(root.rules, []);

  // P0 #2: canonical @media normalization & coalescing between top-level and nested @media
  const fromTopAndNested = mergeRootCss(null, {
    css: `
      .nf-card { padding: 16px; @media (max-width:640px) { padding: 8px; } }
      @media ( max-width : 640px ) { .nf-card { margin: 4px; gap: 6px; } }
    `,
  }, { replace: true });
  const mediaRules = fromTopAndNested.rules.filter((r) => r.selector === ".nf-card" && r.media);
  assert.equal(mediaRules.length, 1, "top-level and nested @media coalesce into one canonical rule");
  assert.equal(mediaRules[0].media, "(max-width: 640px)");
  assert.deepEqual(mediaRules[0].styles, { padding: "8px", margin: "4px", gap: "6px" });

  // Incremental update into nested @media merges cleanly too
  const updatedMedia = mergeRootCss(fromTopAndNested, {
    css: "@media (max-width: 640px) { .nf-card { gap: 10px; } }",
  });
  assert.equal(updatedMedia.rules.filter((r) => r.selector === ".nf-card" && r.media).length, 1);
  assert.equal(updatedMedia.rules[1].styles.gap, "10px");

  // P0 #3: analyzeRootCssUsage (with transitive vars) and pruneUnusedRootCss
  const sys = mergeRootCss(null, {
    css: `
      :root {
        --base-blue: #0055ff;
        --brand: var(--base-blue);
        --dead-base: #999999;
        --dead-var: var(--dead-base);
        --inline-only: 14px;
      }
      @media (prefers-color-scheme: dark) {
        :root { --brand: #9ab8ff; --dead-var: #111111; }
      }
      .used-btn { color: var(--brand); }
      .dead-btn { color: var(--dead-var); }
    `,
  });
  const nodes = {
    a: { id: "a", tag: "button", classes: ["used-btn"], styles: { fontSize: "var(--inline-only)" } },
  };
  const report = analyzeRootCssUsage(sys, nodes);
  assert.deepEqual(report.usage, { "used-btn": 1 });
  assert.deepEqual(report.unusedClasses, ["dead-btn"]);
  assert.deepEqual(report.unusedVars.sort(), ["--dead-base", "--dead-var"]);

  const pruned = pruneUnusedRootCss(sys, nodes);
  assert.deepEqual(Object.keys(pruned.vars).sort(), ["--base-blue", "--brand", "--inline-only"]);
  assert.deepEqual(definedRootClasses(pruned), ["used-btn"]);
  const darkVars = pruned.rules.find((r) => r.selector === ":root")?.styles;
  assert.deepEqual(darkVars, { "--brand": "#9ab8ff" }, "unused dark-mode var is pruned too");
});

test("normalizeProject keeps root CSS and layer classes, dropping invalid entries leniently", () => {
  const raw = {
    pages: ["p"], rootId: "p",
    nodes: { p: { name: "Page", tag: "div", children: ["a"] }, a: { name: "A", tag: "div", children: [], classes: ["card", "bad name", "card"] } },
    rootCss: {
      vars: { "--ok": "1px", nope: "2px" },
      rules: [{ selector: ".card:hover", styles: { color: "red" } }, { selector: "#bad", styles: { color: "red" } }, { selector: ".x", media: "(max-width: 1px)", styles: { "bad-key": "1px" } }],
      classes: { card: { padding: "4px" } },
    },
  };
  const warnings = [];
  const doc = normalizeProject(raw, { warnings });
  assert.deepEqual(doc.rootCss, { vars: { "--ok": "1px" }, rules: [{ selector: ".card:hover", styles: { color: "red" } }, { selector: ".card", styles: { padding: "4px" } }] }, "older { classes } saves become rules");
  assert.deepEqual(doc.nodes.a.classes, ["card"], "valid names are kept, invalid ones reported");
  assert.ok(warnings.length >= 4, warnings.join("\n"));
  assert.throws(() => normalizeProject({ ...raw, nodes: { p: raw.nodes.p, a: { ...raw.nodes.a, classes: ["card"] } } }), /look like --color-primary/, "strict loading rejects bad root CSS");
  assert.deepEqual(normalizeProject({ nodes: { p: { name: "P", tag: "div" } }, pages: ["p"] }).rootCss, { vars: {}, rules: [] }, "older projects get an empty root CSS");
});

test("icons: parseSvgIcon validates/sanitises SVG assets and expandIconSpecs expands self-closing <icon />", () => {
  const icon = parseSvgIcon("nf-n", '<svg viewBox="0 0 24 24" width="24" height="24" fill="none"><path d="M4 2V22M20 2V22" stroke="#e50914" stroke-width="4"/></svg>');
  assert.equal(icon.name, "nf-n");
  assert.equal(icon.viewBox, "0 0 24 24");
  assert.equal(icon.children.length, 1);

  assert.throws(() => parseSvgIcon("bad name", "<svg><path d='M0 0'/></svg>"), /letters, digits/);
  assert.throws(() => parseSvgIcon("bad-url", '<svg><path d="M0 0" fill="url(#g)"/></svg>'), /unsafe/i);
  assert.throws(() => parseSvgIcon("bad-script", '<svg><script>alert(1)</script></svg>'), /unsafe/i);
  assert.throws(() => parseSvgIcon("bad-use", '<svg><use href="#x"/></svg>'), /unsafe/i);

  const { specs, warnings } = htmlToSpecs('<div><icon name="nf-n" width="16" style="opacity: 0.8" /><icon name="missing" /><span>Title</span></div>');
  const expanded = expandIconSpecs(specs, { "nf-n": icon }, warnings);
  assert.equal(expanded.length, 1);
  assert.equal(expanded[0].children!.length, 2, "self-closing <icon /> does not swallow following sibling and missing icon is skipped");
  assert.equal(expanded[0].children![0].tag, "svg");
  assert.equal(expanded[0].children![0].attrs!.width, "16");
  assert.equal(expanded[0].children![0].styles!.opacity, "0.8");
  assert.equal(expanded[0].children![1].tag, "span");
  assert.ok(warnings.some((w) => /missing.*isn't registered/.test(w)));

  const doc = normalizeProject({
    pages: ["p"], rootId: "p",
    nodes: { p: { name: "P", tag: "div", children: [] } },
    icons: { "nf-n": icon },
  }, { id: "icproj" });
  assert.equal(doc.icons["nf-n"].viewBox, "0 0 24 24");
});

test("design-tokens: W3C DTCG export/import round-trips vars, aliases, collisions and composites", () => {
  const doc = {
    rootCss: {
      vars: {
        "--color-primary": "#0000ff",
        "--color-accent": "var(--color-primary)",
        "--radius": "12px",
        "--radius-lg": "20px",
        "--space-4": "16px",
        "--font-ui": "'Geist', sans-serif",
      },
      rules: [],
    },
  };
  const tokens = exportDesignTokens(doc);
  assert.equal(tokens.color.primary.$type, "color");
  assert.equal(tokens.color.accent.$value, "{color.primary}");
  assert.equal(tokens.radius.$root.$value, "12px", "leaf/group collision uses $root");
  assert.equal(tokens.radius.lg.$value, "20px");
  assert.equal(tokens.font.ui.$type, "fontFamily");

  const reimported = importDesignTokens(tokens);
  assert.deepEqual(reimported.vars, doc.rootCss.vars, "W3C tokens round-trip back to :root vars losslessly");

  const dtcg = importDesignTokens({
    spacing: { $type: "dimension", sm: { $value: { value: 8, unit: "px" } } },
    brand: { $type: "color", base: { $value: { colorSpace: "srgb", components: [1, 0, 0] } }, alias: { $value: "{brand.base}" } },
    heading: { $type: "typography", $value: { fontFamily: ["Inter", "sans-serif"], fontSize: { value: 24, unit: "px" } } },
  });
  assert.equal(dtcg.vars["--spacing-sm"], "8px");
  assert.equal(dtcg.vars["--brand-base"], "#ff0000");
  assert.equal(dtcg.vars["--brand-alias"], "var(--brand-base)");
  assert.equal(dtcg.vars["--heading-font-family"], "Inter, sans-serif");
  assert.equal(dtcg.vars["--heading-font-size"], "24px");
});

test("design-tokens: analyzeDesignLint catches spacing, radii, font-size, shorthand and color tokens", () => {
  const doc = {
    pages: ["p1"],
    nodes: {
      p1: { id: "p1", children: ["n1"] },
      n1: {
        id: "n1",
        name: "Card",
        parentId: "p1",
        styles: {
          padding: "12px 16px",
          borderRadius: "10px",
          fontSize: "19px",
          color: "rgb(0, 0, 255)",
          backgroundColor: "#ff00ff",
        },
      },
    },
    rootCss: {
      vars: {
        "--color-primary": "#0000ff",
        "--space-3": "12px",
        "--space-4": "16px",
        "--radius-md": "8px",
        "--font-size-md": "16px",
      },
      rules: [],
    },
  };
  const hints = analyzeDesignLint(["n1"], doc as unknown as Doc);
  assert.ok(hints.some((h) => /12px 16px repeats root variable values/.test(h)), hints.join("\n"));
  assert.ok(hints.some((h) => /borderRadius: 10px doesn't use a radius token/.test(h)), hints.join("\n"));
  assert.ok(hints.some((h) => /fontSize: 19px doesn't use a font-size token/.test(h)), hints.join("\n"));
  assert.ok(hints.some((h) => /color: rgb\(0, 0, 255\) matches the root variable --color-primary/.test(h)), hints.join("\n"));
  assert.ok(hints.some((h) => /backgroundColor: #ff00ff doesn't use a color token/.test(h)), hints.join("\n"));
  assert.deepEqual(analyzeDesignLint(["n1"], doc as unknown as Doc, { lint: false }), []);
});

test("design-tokens: analyzeDesignLint only suggests tokens of the property's category; lint:false silences suggestions", () => {
  const mk = (styles) => ({
    pages: ["p1"],
    nodes: { p1: { id: "p1", children: ["n1"] }, n1: { id: "n1", name: "Box", parentId: "p1", styles } },
    rootCss: {
      vars: {
        "--radius-lg": "18px", "--radius-md": "12px", "--fs-md": "16px", "--space-3": "12px",
        "--color-x": "#123456", "--shadow-float": "0 8px 24px rgba(0,0,0,.12)", "--size-18": "18px",
      },
      rules: [],
    },
  });
  const run = (styles, opts?) => analyzeDesignLint(["n1"], mk(styles) as unknown as Doc, opts);

  let h = run({ fontSize: "18px" });
  assert.ok(!h.some((x) => /--radius-lg/.test(x)), h.join("\n"));
  assert.ok(h.some((x) => /fontSize: 18px is the root variable --size-18/.test(x)), "uncategorized variables still match: " + h.join("\n"));

  h = run({ padding: "16px" });
  assert.ok(!h.some((x) => /--fs-md/.test(x)), h.join("\n"));

  h = run({ gap: "12px" });
  assert.ok(h.some((x) => /gap: 12px is the root variable --space-3; use var\(--space-3\) so/.test(x)), h.join("\n"));
  assert.ok(!h.some((x) => /--radius-md/.test(x)), h.join("\n"));

  h = run({ borderRadius: "18px", fontSize: "12px", width: "18px" });
  assert.ok(h.some((x) => /borderRadius: 18px is the root variable --radius-lg( \/ --size-18)?;/.test(x)), h.join("\n"));
  assert.ok(!h.some((x) => /fontSize: 12px.*(--space-3|--radius-md)/.test(x)), h.join("\n"));
  assert.ok(!h.some((x) => /width: 18px.*--radius-lg/.test(x)), h.join("\n"));

  h = run({ color: "#123456", border: "1px solid #123456", boxShadow: "0 8px 24px rgba(0,0,0,.12)" });
  assert.ok(h.some((x) => /color: #123456 is the root variable --color-x/.test(x)), h.join("\n"));
  assert.ok(h.some((x) => /border: 1px solid #123456 repeats root variable values \(#123456 → var\(--color-x\)\)/.test(x)), h.join("\n"));
  assert.ok(h.some((x) => /boxShadow: .* is the root variable --shadow-float/.test(x)), h.join("\n"));

  assert.deepEqual(run({ fontSize: "18px", color: "#123456", padding: "16px" }, { lint: false }), [], "lint:false emits no token suggestions");
  h = run({ color: "var(--missing)" }, { lint: false });
  assert.ok(h.some((x) => /var\(--missing\) isn't defined/.test(x)), "unknown variables are still reported with lint:false");
});

test("htmlToSpecs captures data-component and data-slot, and normalizeProject preserves components", () => {
  const { specs } = htmlToSpecs('<div data-component="hero-card"><span data-slot="title">Hi</span></div>');
  assert.equal(specs[0].component, "hero-card");
  assert.equal(specs[0].children[0].slot, "title");

  const doc = normalizeProject({
    pages: ["p"],
    rootId: "p",
    nodes: {
      p: { name: "Page", tag: "div", children: ["c1"] },
      c1: {
        name: "Card", tag: "div", children: [],
        componentId: "hero-card", componentKey: "root",
        componentOverrides: { text: true, styles: ["width", "bad-style!"] },
      },
    },
    components: {
      "hero-card": {
        id: "hero-card",
        name: "hero-card",
        tree: { key: "root", tag: "div", name: "Card", text: "", styles: { padding: 12 }, attrs: {}, children: [] },
      },
      "bad name": { id: "bad name", tree: { key: "root", tag: "div", children: [] } },
    },
  }, { warnings: [] });

  assert.ok(doc.components["hero-card"]);
  assert.equal(doc.components["bad name"], undefined);
  assert.equal(doc.components["hero-card"].tree.styles.padding, "12px");
  assert.deepEqual(doc.nodes.c1.componentOverrides, { text: true, styles: ["width"] });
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

test("root CSS: width-only @media rules keep source order so the cascade matches the browser", () => {
  // The cascade uses source order: the later rule in source wins. mergeRootCss must not reorder, so the
  // rendered stylesheet behaves the same as one written by hand and pasted into a browser.
  const cascadeOrder = mergeRootCss(null, {
    css: `.display-h1 { @media (max-width: 640px) { font-size: 36px; } @media (max-width: 1023px) { font-size: 48px; } }`,
  }, { replace: true });
  assert.deepEqual(cascadeOrder.rules.map((r) => r.media), ["(max-width: 640px)", "(max-width: 1023px)"], "max-width groups keep source order (later rule wins)");

  const minWidths = mergeRootCss(null, {
    css: `.display-h1 { @media (min-width: 1024px) { font-size: 64px; } @media (min-width: 320px) { font-size: 40px; } }`,
  }, { replace: true });
  assert.deepEqual(minWidths.rules.map((r) => r.media), ["(min-width: 1024px)", "(min-width: 320px)"], "min-width groups keep source order");

  // Non-width @media blocks (prefers-color-scheme, etc.) also keep their source order, so a color-scheme
  // rule written between two width rules doesn't get yanked to the end.
  const themed = mergeRootCss(null, {
    css: `.btn { @media (max-width: 640px) { padding: 4px; } @media (prefers-color-scheme: dark) { color: white; } @media (max-width: 1023px) { padding: 8px; } }`,
  }, { replace: true });
  assert.deepEqual(themed.rules.map((r) => r.media), ["(max-width: 640px)", "(prefers-color-scheme: dark)", "(max-width: 1023px)"], "non-width @media stays interleaved with width rules");

  // A base rule written after a width rule still hoists above it, even though it's encountered later in source order.
  const hoisted = mergeRootCss(null, {
    css: `.x { @media (max-width: 640px) { padding: 4px; } padding: 8px; }`,
  }, { replace: true });
  assert.equal(hoisted.rules[0].media, undefined, "base rule hoists above the @media block that follows it in source");
  assert.equal(hoisted.rules[1].media, "(max-width: 640px)", "the @media block stays in its original source position");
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

test("assets: isPrivateIp identifies loopback, private, link-local, unique-local, and mapped IPv6 addresses", () => {
  for (const priv of [
    "127.0.0.1", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1",
    "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
    "::", "::1", "fc00::1", "fd12:3456::1", "fe80::1%eth0", "ff02::1",
    "::ffff:127.0.0.1", "::ffff:7f00:1", "::ffff:10.0.0.5",
  ]) {
    assert.equal(isPrivateIp(priv), true, `expected ${priv} to be private`);
  }
  for (const pub of ["8.8.8.8", "93.184.216.34", "172.32.0.1", "2606:4700:4700::1111"]) {
    assert.equal(isPrivateIp(pub), false, `expected ${pub} to be public`);
  }
});

test("assets: AssetLibrary.addFromUrl enforces SSRF protections, infers extensions/MIME, and caps size", async () => {
  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "pl-assets-url-"));
  try {
    const lib = new AssetLibrary(tmp);
    await lib.load();

    // 1. SSRF checks reject non-HTTP schemes, local hosts, and private IPs before any network call
    for (const bad of [
      "file:///etc/passwd",
      "ftp://93.184.216.34/a.png",
      "http://localhost:3000/a.png",
      "http://api.internal/secret.png",
      "http://127.0.0.1/a.png",
      "http://169.254.169.254/latest/meta-data",
      "http://[::1]/a.png",
      "http://10.0.0.5/a.png",
    ]) {
      await assert.rejects(
        () => lib.addFromUrl(bad, { allowPrivate: false, fetchImpl: async () => new Response("nope") }),
        HttpError,
        `should reject ${bad}`,
      );
    }

    // 2. Public-to-private redirect is refused on the redirect hop
    await assert.rejects(
      () => lib.addFromUrl("https://93.184.216.34/start.png", {
        allowPrivate: false,
        fetchImpl: async () => new Response(null, { status: 302, headers: { location: "http://127.0.0.1/internal" } }),
      }),
      /Refusing to fetch private or local asset URL host/,
    );

    // 3. Extensionless URL infers extension from Content-Type
    const jpegBytes = Buffer.from([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10]);
    const fromMime = await lib.addFromUrl("https://93.184.216.34/photo?w=1200", {
      allowPrivate: false,
      fetchImpl: async () => new Response(jpegBytes, { status: 200, headers: { "content-type": "image/jpeg; charset=binary" } }),
    });
    assert.equal(fromMime.format, "jpg");
    assert.equal(fromMime.name, "photo.jpg");
    assert.ok(fromMime.file.endsWith(".jpg"));
    assert.equal(Buffer.compare(await fs.readFile(lib.pathFor(fromMime.file)), jpegBytes), 0);

    // 4. Content-Disposition filename wins over URL path
    const pngBytes = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00]);
    const fromDisp = await lib.addFromUrl("https://93.184.216.34/download?id=9", {
      allowPrivate: false,
      fetchImpl: async () => new Response(pngBytes, {
        status: 200,
        headers: { "content-type": "application/octet-stream", "content-disposition": 'attachment; filename="banner.png"' },
      }),
    });
    assert.equal(fromDisp.name, "banner.png");
    assert.equal(fromDisp.format, "png");

    // 5. Generic octet-stream falls back to magic-byte sniffing (SVG)
    const svgBytes = Buffer.from(`<svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`, "utf8");
    const fromSniff = await lib.addFromUrl("https://93.184.216.34/raw", {
      allowPrivate: false,
      kind: "reference",
      fetchImpl: async () => new Response(svgBytes, { status: 200, headers: { "content-type": "application/octet-stream" } }),
    });
    assert.equal(fromSniff.name, "raw.svg");
    assert.equal(fromSniff.format, "svg");
    assert.equal(fromSniff.kind, "reference");

    // 6. Upstream HTTP 404 surfaces cleanly
    await assert.rejects(
      () => lib.addFromUrl("https://93.184.216.34/missing.png", {
        allowPrivate: false,
        fetchImpl: async () => new Response("Not Found", { status: 404 }),
      }),
      /HTTP 404/,
    );

    // 7. Oversized payload (Content-Length or streamed body > 25 MB) throws HttpError(413)
    await assert.rejects(
      () => lib.addFromUrl("https://93.184.216.34/huge.png", {
        allowPrivate: false,
        fetchImpl: async () => new Response(new Uint8Array(16), { status: 200, headers: { "content-length": String(26 * 1024 * 1024) } }),
      }),
      (err) => err instanceof HttpError && err.status === 413,
    );
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});

test("assets: parseMultipartAsset extracts binary file and fields without utf8 corruption", () => {
  const boundary = "----WeftBoundary123";
  const bin = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0x00, 0xfe]);
  const body = Buffer.concat([
    Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="kind"\r\n\r\nreference\r\n`),
    Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="file"; filename="robot.png"\r\nContent-Type: image/png\r\n\r\n`),
    bin,
    Buffer.from(`\r\n--${boundary}--\r\n`),
  ]);
  const parsed = parseMultipartAsset(body, `multipart/form-data; boundary=${boundary}`);
  assert.equal(parsed.fileName, "robot.png");
  assert.equal(parsed.mime, "image/png");
  assert.equal(parsed.kind, "reference");
  assert.equal(Buffer.compare(parsed.data, bin), 0);

  const meta = inferUploadMeta(bin, { fileName: "generated", contentType: "application/octet-stream" });
  assert.equal(meta.fileName, "generated.png");
  assert.equal(meta.mime, "image/png");
});

test("mcp: get_computed_styles synthetic fallback resolves kebab-case keys, scoped/chained/fallback var(), and class boxes", async () => {
  const { McpServer } = await import("@modelcontextprotocol/sdk/server/mcp.js");
  const { Client } = await import("@modelcontextprotocol/sdk/client/index.js");
  const { InMemoryTransport } = await import("@modelcontextprotocol/sdk/inMemory.js");
  const mod = "../server/mcp-tools.ts";
  const { registerTools } = (await import(mod)) as { registerTools: (s: any, ctx: any) => void };

  const doc = emptyProject("proj0001", "SyntheticTest");
  const abId = "ab000001";
  const cardId = "nd000001";
  doc.nodes[doc.rootId].children.push(abId);
  doc.nodes[abId] = {
    id: abId, name: "Board", tag: "div", parentId: doc.rootId, children: [cardId],
    styles: { position: "absolute", left: "0px", top: "0px", width: "400px", height: "300px" }, attrs: {}, text: "",
  };
  doc.nodes[cardId] = {
    id: cardId, name: "Card", tag: "div", parentId: abId, children: [], classes: ["synth-card"],
    styles: { left: "12px", top: "24px", borderTopLeftRadius: "16px", "--local": "20px" }, attrs: {}, text: "",
  };
  doc.rootCss = {
    vars: { "--brand": "#112233", "--bg": "var(--brand)", "--loop-a": "var(--loop-b)", "--loop-b": "var(--loop-a)" },
    rules: [{
      selector: ".synth-card",
      styles: {
        backgroundColor: "var(--bg)",
        paddingTop: "var(--local)",
        borderRadius: "10px",
        fontSize: "var(--unset-size, 14px)",
        width: "240px",
        height: "120px",
        color: "var(--loop-a)",
      },
    }],
  };

  const mcp = new McpServer({ name: "test", version: "0.0.1" });
  const noop = () => {};
  registerTools(mcp, {
    state: () => doc,
    urls: { ui: "http://127.0.0.1:3000", mcp: "http://127.0.0.1:3000/mcp" },
    getNode: (id: string) => doc.nodes[id],
    isPage: (id) => Boolean(id && doc.pages.includes(id)),
    pageOf: () => doc.rootId,
    artboardOf: () => abId,
    artboardSize: () => ({ width: 400, height: 300 }),
    outline: noop, exportCode: noop,
    renderer: { computed: async () => { throw new Error("no chrome"); } } as any,
    measureInTab: async () => null,
    auditArtboards: noop, explainAudit: noop, createNode: noop, updateNode: noop, updateNodesMatching: noop,
    deleteNode: noop, duplicateNode: noop, createArtboard: noop, writeHtml: noop, batch: noop, undo: noop, redo: noop,
    agentStep: noop, selection: () => ({ ids: [], at: 0 }), presence: () => [],
    touch: noop, look: noop, finishWorking: noop, focusNodes: noop,
    components: { list: noop, create: noop, instantiate: noop, update: noop, remove: noop },
    rootCss: { get: () => doc.rootCss!, update: noop, import: noop, hints: noop },
    tokens: { export: noop, import: noop },
    icons: { list: noop, register: noop, remove: noop },
    projects: { list: noop, create: noop, open: noop, rename: noop, duplicate: noop, remove: noop },
    pages: { create: noop, open: noop, update: noop, remove: noop },
    fonts: { list: () => [], add: noop, remove: noop },
    assets: { list: () => [], add: noop, remove: noop, library: null, publicUrl: (f: string) => f },
    checkpoints: { list: noop, save: noop, restore: noop },
    git: { status: noop, push: noop, pull: noop },
    comments: { openCount: noop, list: noop, reply: noop, resolve: noop },
    session: { setTitle: noop },
  });

  const [cT, sT] = InMemoryTransport.createLinkedPair();
  const client = new Client({ name: "unit", version: "1" });
  await Promise.all([mcp.connect(sT), client.connect(cT)]);
  try {
    const out = await client.callTool({
      name: "get_computed_styles",
      arguments: {
        nodeIds: [cardId],
        properties: ["background-color", "padding-top", "border-radius", "border-top-left-radius", "font-size", "color", "width"],
      },
    }) as any;
    const parsed = JSON.parse(out.content[0].text);
    const entry = parsed[cardId];
    assert.equal(entry.source, "synthetic");
    assert.equal(entry.styles["background-color"], "#112233");
    assert.equal(entry.styles["padding-top"], "20px");
    assert.equal(entry.styles["border-radius"], "10px");
    assert.equal(entry.styles["border-top-left-radius"], "16px");
    assert.equal(entry.styles["font-size"], "14px");
    assert.equal(entry.styles.color, "");
    assert.equal(entry.styles.width, "240px");
    assert.deepEqual(entry.box, { x: 12, y: 24, width: 240, height: 120 });
  } finally {
    await client.close();
    await mcp.close();
  }
});

test("ui css-cache: caches rootParts and untouched artboards across subtree edits, reorders, and prunes", async () => {
  const { createCanvasCssCache } = await import("../ui/src/editor/css-cache.ts");
  const { WeftRootCss } = await import("../shared/root-css.ts");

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

test("server linked: createLinkedIndex avoids full-document scans, caches across queries, and invalidates cleanly", async () => {
  const { createLinkedIndex } = await import("../server/linked.ts");
  const idx = createLinkedIndex();

  const rawNodes: Record<string, any> = {
    p1: { id: "p1", name: "Page 1", tag: "div", parentId: null, children: ["ab_b", "ab_plain"], text: "", styles: {}, attrs: {} },
    p2: { id: "p2", name: "Page 2", tag: "div", parentId: null, children: ["ab_a", "ab_other"], text: "", styles: {}, attrs: {} },
    ab_b: { id: "ab_b", name: "Mobile", tag: "div", parentId: "p1", children: ["deep_0"], text: "", styles: {}, attrs: {}, linkedGroupId: "grp1" },
    ab_a: { id: "ab_a", name: "Desktop", tag: "div", parentId: "p2", children: ["deep_0"], text: "", styles: {}, attrs: {}, linkedGroupId: "grp1" },
    ab_plain: { id: "ab_plain", name: "Plain", tag: "div", parentId: "p1", children: [], text: "", styles: {}, attrs: {} },
    ab_other: { id: "ab_other", name: "Other", tag: "div", parentId: "p2", children: [], text: "", styles: {}, attrs: {}, linkedGroupId: "grp2" },
  };
  for (let i = 0; i < 50; i++) {
    rawNodes[`deep_${i}`] = { id: `deep_${i}`, name: `D${i}`, tag: "div", parentId: "ab_a", children: [], text: "", styles: {}, attrs: {}, linkedGroupId: "grp1" };
  }

  let ownKeyCalls = 0;
  let deepReads = 0;
  let pageReads = 0;
  const nodes = new Proxy(rawNodes, {
    ownKeys(target) {
      ownKeyCalls += 1;
      return Reflect.ownKeys(target);
    },
    get(target, prop, receiver) {
      if (typeof prop === "string") {
        if (prop.startsWith("deep_")) deepReads += 1;
        if (prop === "p1" || prop === "p2") pageReads += 1;
      }
      return Reflect.get(target, prop, receiver);
    },
  });

  const doc = { id: "doc1", name: "T", version: 1, pages: ["p1", "p2"], rootId: "p1", nodes } as unknown as Doc;

  assert.deepEqual(idx.artboards(doc, undefined), []);
  assert.deepEqual(idx.artboards(doc, "missing"), []);
  assert.equal(ownKeyCalls, 0, "must never enumerate Object.values(doc.nodes) / ownKeys");
  assert.equal(deepReads, 0, "must never inspect descendant layers");
  const initialPageReads = pageReads;

  assert.deepEqual(idx.artboards(doc, "grp1").map((n) => n.id), ["ab_a", "ab_b"]);
  assert.deepEqual(idx.artboards(doc, "grp2").map((n) => n.id), ["ab_other"]);
  assert.equal(pageReads, initialPageReads, "repeated lookups at the same version reuse the cached index");
  assert.equal(ownKeyCalls, 0);
  assert.equal(deepReads, 0);

  // Structural mutation at the same version requires invalidate() to refresh cached map
  rawNodes.ab_c = { id: "ab_c", name: "Tablet", tag: "div", parentId: "p1", children: ["deep_0"], text: "", styles: {}, attrs: {}, linkedGroupId: "grp1" };
  rawNodes.p1.children.push("ab_c");
  assert.deepEqual(idx.artboards(doc, "grp1").map((n) => n.id), ["ab_a", "ab_b"]);
  idx.invalidate();
  assert.deepEqual(idx.artboards(doc, "grp1").map((n) => n.id), ["ab_a", "ab_b", "ab_c"]);
  assert.ok(pageReads > initialPageReads, "invalidate() forces index rebuild");

  // Version bump also invalidates automatically even without explicit invalidate()
  rawNodes.ab_d = { id: "ab_d", name: "Wide", tag: "div", parentId: "p2", children: [], text: "", styles: {}, attrs: {}, linkedGroupId: "grp1" };
  rawNodes.p2.children.push("ab_d");
  (doc as any).version = 2;
  assert.deepEqual(idx.artboards(doc, "grp1").map((n) => n.id), ["ab_a", "ab_b", "ab_c", "ab_d"]);
  assert.equal(ownKeyCalls, 0);
  assert.equal(deepReads, 0);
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

test("server render-cache: per-artboard contentKey isolates untouched artboards and auditCache clones & bounds entries", async () => {
  const { createArtboardContentHasher, createAuditCache } = await import("../server/render-cache.ts");
  const hasher = createArtboardContentHasher();
  const doc: any = {
    id: "proj1",
    version: 1,
    rootCss: { vars: { "--c": "#111" }, rules: [] },
    nodes: {
      p1: { id: "p1", name: "P1", tag: "div", parentId: null, children: ["ab1", "ab2"], text: "", styles: {}, attrs: {} },
      ab1: { id: "ab1", name: "Home", tag: "div", parentId: "p1", children: ["t1"], text: "", styles: { width: "400px" }, attrs: {} },
      t1: { id: "t1", name: "Title", tag: "p", parentId: "ab1", children: [], text: "Hello", styles: { color: "var(--c)" }, attrs: {} },
      ab2: { id: "ab2", name: "About", tag: "div", parentId: "p1", children: ["t2"], text: "", styles: { width: "400px" }, attrs: {} },
      t2: { id: "t2", name: "Copy", tag: "p", parentId: "ab2", children: [], text: "World", styles: {}, attrs: {} },
    },
  };

  const kAb1v1 = hasher.keyFor(doc, "ab1", 0, 0);
  const kAb2v1 = hasher.keyFor(doc, "ab2", 0, 0);
  assert.notEqual(kAb1v1, kAb2v1);

  // Edit on ab2 + version bump must keep ab1's key identical
  doc.version = 2;
  doc.nodes.t2 = { ...doc.nodes.t2, text: "Edited" };
  assert.equal(hasher.keyFor(doc, "ab1", 0, 0), kAb1v1);
  assert.notEqual(hasher.keyFor(doc, "ab2", 0, 0), kAb2v1);

  // Edit inside ab1, rootCss, fontsRev, or assetsRev changes ab1's key
  doc.version = 3;
  doc.nodes.t1 = { ...doc.nodes.t1, text: "Updated" };
  const kAb1v3 = hasher.keyFor(doc, "ab1", 0, 0);
  assert.notEqual(kAb1v3, kAb1v1);

  doc.version = 4;
  doc.rootCss = { vars: { "--c": "#222" }, rules: [] };
  const kAb1v4 = hasher.keyFor(doc, "ab1", 0, 0);
  assert.notEqual(kAb1v4, kAb1v3);

  assert.notEqual(hasher.keyFor(doc, "ab1", 1, 0), kAb1v4);
  assert.notEqual(hasher.keyFor(doc, "ab1", 0, 1), kAb1v4);

  // Audit cache clones entries and evicts LRU
  const cache = createAuditCache(2);
  cache.set("k1", { ok: true, summary: { overflows: 0 }, overlaps: [] });
  cache.set("k2", { ok: false, summary: { overflows: 1 }, overlaps: [] });
  const hit1 = cache.get("k1");
  hit1.overlaps.push({ a: "mutated" });
  assert.deepEqual(cache.get("k1").overlaps, [], "mutating returned clone must not corrupt cache");
  // k1 was just touched, so inserting k3 must evict k2
  cache.set("k3", { ok: true, summary: { overflows: 0 }, overlaps: [] });
  assert.ok(cache.get("k1"));
  assert.equal(cache.get("k2"), undefined);
  assert.ok(cache.get("k3"));
});

test("tracking: CoW metadata, sameValue, peekNodes bypass, and sparse meta undo/redo", async () => {
  const { sameValue, createTracker } = await import("../server/tracking.ts");

  // sameValue matches JSON.stringify semantics for undefined object props and undefined array items
  assert.equal(sameValue({ a: 1, b: undefined }, { a: 1 }), true);
  assert.equal(sameValue({ a: 1, b: 2 }, { b: 2, a: 1 }), true);
  assert.equal(sameValue([1, undefined, 2], [1, null, 2]), true);
  assert.equal(sameValue([1, 2], [1, 2, 3]), false);
  assert.equal(sameValue({ styles: { color: "red" } }, { styles: { color: "blue" } }), false);

  const doc: any = {
    version: 1,
    id: "proj",
    name: "Test",
    pages: ["p1"],
    rootId: "p1",
    nodes: {
      p1: { id: "p1", name: "Page 1", tag: "div", parentId: null, children: ["ab1"], text: "", styles: {}, attrs: {} },
      ab1: { id: "ab1", name: "Artboard", tag: "div", parentId: "p1", children: ["n1"], text: "", styles: {}, attrs: {} },
      n1: { id: "n1", name: "Box", tag: "div", parentId: "ab1", children: [], text: "hi", styles: { color: "red" }, attrs: {} },
    },
    rootCss: { vars: { "--c": "#111" }, rules: [{ selector: ".card", styles: { padding: "8px" } }] },
    icons: { star: { name: "star", attrs: {}, styles: {}, children: [] } },
    components: { badge: { id: "badge", name: "Badge", tree: { key: "root", tag: "div", name: "Badge", text: "", styles: {}, attrs: {}, children: [] } } },
    comments: [],
  };
  const tracker = createTracker(() => doc);

  const origClone = globalThis.structuredClone;
  const clonedTargets: unknown[] = [];
  globalThis.structuredClone = ((val: unknown, opts?: Parameters<typeof origClone>[1]) => {
    clonedTargets.push(val);
    return origClone(val, opts);
  }) as typeof structuredClone;

  try {
    // Node-only edit with read-only peekNodes walk: zero metadata or untouched node clones!
    const tr1 = tracker.beginTracking();
    assert.equal(clonedTargets.length, 0, "beginTracking must not structuredClone metadata eagerly");
    assert.equal(tracker.peekNode("ab1")?.parentId, "p1");
    assert.equal(tracker.peekNodes().p1.name, "Page 1");
    assert.equal(clonedTargets.length, 0, "peekNode/peekNodes must not structuredClone read-only nodes");

    doc.nodes.n1.text = "updated";
    const patch1 = tracker.endTracking(tr1);
    assert.equal(patch1.before.meta, undefined, "unchanged metadata omits meta diff");
    assert.equal(patch1.after.meta, undefined);
    // Only n1 before + n1 after were cloned
    assert.equal(clonedTargets.length, 2);
    assert.equal(Object.hasOwn(patch1.before.nodes, "p1"), false);
    assert.equal(Object.hasOwn(patch1.before.nodes, "ab1"), false);

    // Page-only edit: preserves existing rootCss, icons, and components across undo/redo (applyPatchSide)
    clonedTargets.length = 0;
    const tr2 = tracker.beginTracking();
    doc.nodes.p2 = { id: "p2", name: "Page 2", tag: "div", parentId: null, children: [], text: "", styles: {}, attrs: {} };
    doc.pages = [...doc.pages, "p2"];
    const patch2 = tracker.endTracking(tr2);
    assert.deepEqual(patch2.before.meta, { pages: ["p1"] });
    assert.deepEqual(patch2.after.meta, { pages: ["p1", "p2"] });

    tracker.applyPatchSide(patch2.before);
    assert.deepEqual(doc.pages, ["p1"]);
    assert.equal(doc.rootCss.vars["--c"], "#111", "page undo must preserve rootCss");
    assert.ok(doc.icons.star, "page undo must preserve icons");
    assert.ok(doc.components.badge, "page undo must preserve components");

    tracker.applyPatchSide(patch2.after);
    assert.deepEqual(doc.pages, ["p1", "p2"]);
    assert.equal(doc.rootCss.vars["--c"], "#111");

    // CoW metadata change + rollback
    const origCss = doc.rootCss;
    const tr3 = tracker.beginTracking();
    doc.rootCss = { vars: { "--c": "#999" }, rules: [] };
    doc.nodes.n1.text = "rolled back";
    tracker.rollbackTracking(tr3);
    assert.equal(doc.rootCss, origCss);
    assert.equal(doc.nodes.n1.text, "updated");
    assert.equal(tracker.isTracking(), false);

    // CoW metadata change committed: diff captures before/after of the changed field only
    const tr4 = tracker.beginTracking();
    doc.components = { ...doc.components, chip: { id: "chip", name: "Chip", tree: { key: "root", tag: "span", name: "Chip", text: "", styles: {}, attrs: {}, children: [] } } };
    const patch4 = tracker.endTracking(tr4);
    assert.ok(patch4.before.meta?.components && !patch4.before.meta.components.chip);
    assert.ok(patch4.after.meta?.components?.chip);
    assert.equal(patch4.before.meta?.rootCss, undefined);
    tracker.applyPatchSide(patch4.before);
    assert.equal(doc.components.chip, undefined);
    assert.equal(doc.rootCss.vars["--c"], "#111");
  } finally {
    globalThis.structuredClone = origClone;
  }
});

test("export/render cache: bounds LRU, hits on same version/fontsRev, and invalidates on edits, fontsRev, or page switch", async () => {
  const { createStringCache } = await import("../server/render-cache.ts");
  const { setupExport, toHtml, toJsx, exportCache } = await import("../server/export.ts");
  const { renderPageHtml } = await import("../server/preview.ts");

  // Direct LRU eviction check
  const lru = createStringCache(2);
  lru.set("a", "1");
  lru.set("b", "2");
  assert.equal(lru.get("a"), "1"); // touch "a"
  lru.set("c", "3"); // evicts "b"
  assert.equal(lru.get("b"), undefined);
  assert.equal(lru.get("a"), "1");
  assert.equal(lru.get("c"), "3");

  let fontsRev = 0;
  let nodesReads = 0;
  const makeNodes = (textA: string, textB: string) => new Proxy({
    p1: { id: "p1", name: "Page 1", tag: "div", parentId: null, children: ["ab1"], text: "", styles: {}, attrs: {} },
    p2: { id: "p2", name: "Page 2", tag: "div", parentId: null, children: ["ab2"], text: "", styles: {}, attrs: {} },
    ab1: { id: "ab1", name: "Home", tag: "div", parentId: "p1", children: ["t1"], text: "", styles: { width: "400px" }, attrs: {} },
    t1: { id: "t1", name: "Title", tag: "p", parentId: "ab1", children: [], text: textA, styles: {}, attrs: {} },
    ab2: { id: "ab2", name: "About", tag: "div", parentId: "p2", children: ["t2"], text: "", styles: { width: "400px" }, attrs: {} },
    t2: { id: "t2", name: "Sub", tag: "p", parentId: "ab2", children: [], text: textB, styles: {}, attrs: {} },
  } as Record<string, any>, {
    get(target, prop, receiver) {
      if (typeof prop === "string") nodesReads += 1;
      return Reflect.get(target, prop, receiver);
    },
  });

  const state: any = {
    version: 1,
    id: "proj-cache",
    name: "Cache Test",
    pages: ["p1", "p2"],
    rootId: "p1",
    nodes: makeNodes("First", "Second"),
    rootCss: { vars: {}, rules: [] },
    icons: {},
    components: {},
    comments: [],
  };

  const fakeFonts = {
    families: () => ["CustomFont"],
    css: () => fontsRev ? "@font-face{font-family:CustomFont;src:url(/f2)}" : "@font-face{font-family:CustomFont;src:url(/f1)}",
  } as any;

  setupExport({
    getState: () => state,
    getFonts: () => fakeFonts,
    getFontsRev: () => fontsRev,
    publicUrl: "http://localhost:3000",
    readProject: async () => state,
    dataDir: os.tmpdir(),
  });

  // First HTML + JSX + render calls populate the cache; repeats do zero node walks
  const html1 = toHtml("ab1");
  const jsx1 = toJsx("ab1");
  const render1 = renderPageHtml({ ab: "ab1", width: 500 });
  assert.ok(html1.includes("First"));
  assert.ok(jsx1.includes("First"));
  assert.ok(render1.includes("width:500px!important"));

  const readsAfterWarmup = nodesReads;
  assert.equal(toHtml("ab1"), html1);
  assert.equal(toJsx("ab1"), jsx1);
  assert.equal(renderPageHtml({ ab: "ab1", width: 500 }), render1);
  assert.equal(nodesReads, readsAfterWarmup, "cached toHtml/toJsx/renderPageHtml must not re-walk doc.nodes");

  // Width change still hits cached body toHtml("ab1", { markIds: true, fontBase: "" })
  const readsBeforeWidth2 = nodesReads;
  const render2 = renderPageHtml({ ab: "ab1", width: 768 });
  assert.ok(render2.includes("width:768px!important"));
  assert.equal(nodesReads, readsBeforeWidth2, "changing width reuses cached marked HTML body");

  // Version bump invalidates
  state.version = 2;
  state.nodes = makeNodes("Updated", "Second");
  assert.ok(toHtml("ab1").includes("Updated"));
  assert.ok(toJsx("ab1").includes("Updated"));
  assert.ok(renderPageHtml({ ab: "ab1", width: 500 }).includes("Updated"));

  // fontsRev bump invalidates
  fontsRev = 1;
  state.nodes.t1.styles = { fontFamily: "CustomFont" };
  state.version = 3;
  assert.ok(toHtml("ab1").includes("/f2"));
  fontsRev = 2;
  assert.ok(toHtml("ab1").includes("/f2"));

  // Page switch (rootId change without version bump) updates default root exports
  assert.ok(toHtml().includes("Updated"));
  state.rootId = "p2";
  assert.ok(toHtml().includes("Second"));
  assert.ok(toJsx().includes("Second"));

  // Cache stays bounded at 32 entries
  for (let i = 0; i < 40; i++) {
    state.version = 100 + i;
    toHtml("ab1");
  }
  assert.ok(exportCache.size() <= 32, `expected cache <= 32, got ${exportCache.size()}`);
});

test("projects & activity: persist() and sendActivity() coalesce bursts and sortedSessionsOf() caches until saveSessions", async () => {
  const {
    setupProjects,
    persist,
    flushWrites,
    projectList,
    saveSessions,
    sortedSessionsOf,
    createProject,
  } = await import("../server/projects.ts");
  const {
    setupHistory,
    sendActivity,
    allActivitySessions,
  } = await import("../server/history.ts");
  const { emptyRootCss } = await import("../server/model.ts");

  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), "weft-coalesce-"));
  try {
    await fs.mkdir(path.join(tmp, "projects"), { recursive: true });
    let activeSessions: any[] = [];
    let state: any = {
      version: 1,
      id: "init0001",
      name: "Init",
      pages: ["p1"],
      rootId: "p1",
      nodes: { p1: { id: "p1", name: "Page 1", tag: "div", parentId: null, children: [], text: "", styles: {}, attrs: {} } },
      rootCss: emptyRootCss(),
      icons: {},
      components: {},
      comments: [],
    };
    const events: { event: string, data: any }[] = [];

    setupProjects({
      dataDir: tmp,
      persistThrottleMs: 60,
      projectColors: ["#9ad6a4"],
      getState: () => state,
      setState: (doc) => { state = doc; },
      getProjectSessions: () => activeSessions,
      getPresenceSize: () => 0,
      stashHistoryOnClose: () => {},
      prepareProjectHistory: () => async () => {},
      dropClosedHistory: () => {},
      makeCheckpointEntry: (name, opts) => ({ id: "cp1", name, auto: Boolean(opts?.auto), kind: opts?.kind || "init", at: new Date().toISOString(), historyId: null, layerCount: 0, commit: null }),
      commitCheckpoint: async () => "oid1",
      onProjectOpened: () => {},
      broadcast: () => {},
      broadcastPatch: () => {},
      sendEvent: (event, data) => { events.push({ event, data }); },
      sendHistory: () => {},
      sendActivity: () => {},
    });

    const created = await createProject("Burst Project", { open: true, source: "api" });
    events.length = 0;

    // Spy on Object.keys(state.nodes) indirectly by mutating nodes in a rapid burst
    for (let i = 0; i < 15; i++) {
      const id = `n${i}`;
      state.nodes[id] = { id, name: `Box ${i}`, tag: "div", parentId: state.rootId, children: [], text: "", styles: {}, attrs: {} };
      state.nodes[state.rootId].children.push(id);
      persist();
    }

    // No "projects" SSE event should have fired synchronously during the burst
    assert.equal(events.filter((e) => e.event === "projects").length, 0, "persist() must coalesce projects SSE during burst");

    // projectList() called mid-throttle still computes fresh layer count synchronously
    const midList = projectList();
    assert.equal(midList.find((p) => p.id === created.id)?.layers, 15);

    // Wait past throttle window -> exactly 1 "projects" SSE broadcast emitted
    await new Promise((r) => setTimeout(r, 120));
    await flushWrites();
    assert.equal(events.filter((e) => e.event === "projects").length, 1, "burst emits only one coalesced projects SSE");
    const savedDoc = JSON.parse(await fs.readFile(path.join(tmp, "projects", `${created.id}.json`), "utf8"));
    assert.equal(Object.keys(savedDoc.nodes).length, 16);

    // sortedSessionsOf() caches sorted descending order until saveSessions() invalidates it
    activeSessions = [
      { id: "s1", projectId: created.id, projectName: "Burst Project", source: "you", agentName: "You", title: null, artboard: "Page 1", startedAt: "2026-01-01T00:00:00.000Z", updatedAt: "2026-01-01T00:01:00.000Z", editCount: 1, toolCounts: {}, checkpointId: null, live: false, reverted: false },
      { id: "s2", projectId: created.id, projectName: "Burst Project", source: "mcp", agentName: "Agent", title: null, artboard: "Page 1", startedAt: "2026-01-01T00:02:00.000Z", updatedAt: "2026-01-01T00:03:00.000Z", editCount: 2, toolCounts: {}, checkpointId: null, live: false, reverted: false },
      { id: "s3", projectId: created.id, projectName: "Burst Project", source: "you", agentName: "You", title: null, artboard: "Page 1", startedAt: "2026-01-01T00:01:30.000Z", updatedAt: "2026-01-01T00:02:00.000Z", editCount: 1, toolCounts: {}, checkpointId: null, live: false, reverted: false },
    ];
    saveSessions(created.id, activeSessions);
    const sorted1 = await sortedSessionsOf(created.id);
    const sorted2 = await sortedSessionsOf(created.id);
    assert.deepEqual(sorted1.map((x) => x.id), ["s2", "s3", "s1"]);
    assert.equal(sorted1, sorted2, "repeated sortedSessionsOf() returns cached array");

    activeSessions.push({
      id: "s4", projectId: created.id, projectName: "Burst Project", source: "you", agentName: "You", title: null, artboard: "Page 1", startedAt: "2026-01-01T00:04:00.000Z", updatedAt: "2026-01-01T00:05:00.000Z", editCount: 1, toolCounts: {}, checkpointId: null, live: false, reverted: false,
    });
    saveSessions(created.id, activeSessions);
    const sorted3 = await sortedSessionsOf(created.id);
    assert.notEqual(sorted3, sorted1, "saveSessions() invalidates sortedSessionsOf cache");
    assert.deepEqual(sorted3.map((x) => x.id), ["s4", "s2", "s3", "s1"]);
    await flushWrites();

    // sendActivity() coalescing + single-flight serialization
    let sortedFetches = 0;
    let inFlight = 0;
    let maxConcurrent = 0;
    events.length = 0;
    setupHistory({
      getState: () => state,
      getWorkspaceProjects: () => [{ id: created.id, name: "Burst Project", accentColor: "#9ad6a4", createdAt: "", updatedAt: "" }],
      projectColors: ["#9ad6a4"],
      isPage: (id) => id === "p1",
      safePageOf: () => "p1",
      getMcpStore: () => undefined,
      getPresenceSize: () => 0,
      agentCursors: new Map(),
      emitPresence: () => {},
      touch: () => {},
      repoOf: () => ({} as any),
      historyLogFile: () => path.join(tmp, "h.jsonl"),
      legacyCheckpointFile: () => path.join(tmp, "c.json"),
      persistThrottleMs: 60,
      sessionsOf: async () => activeSessions,
      storedSessions: async () => activeSessions,
      sortedSessionsOf: async (id) => {
        sortedFetches += 1;
        inFlight += 1;
        maxConcurrent = Math.max(maxConcurrent, inFlight);
        await new Promise((r) => setTimeout(r, 20));
        inFlight -= 1;
        return sortedSessionsOf(id);
      },
      cacheSessions: () => {},
      deleteCachedSessions: () => {},
      saveSessions: () => {},
      scheduleLogAppend: () => {},
      queueDisk: async () => {},
      writeAtomic: async () => {},
      flushWrites: async () => {},
      readJsonSafe: async (_f, fb) => fb,
      layerCountOf: () => 15,
      persist: () => {},
      broadcastPatch: () => {},
      sendEvent: (event, data) => { events.push({ event, data }); },
      openProject: async () => state,
    });

    for (let i = 0; i < 12; i++) sendActivity();
    assert.equal(sortedFetches, 0, "sendActivity() does not scan during burst");
    assert.equal(events.filter((e) => e.event === "activity").length, 0);

    await new Promise((r) => setTimeout(r, 130));
    assert.equal(sortedFetches, 1, "12 rapid sendActivity() calls scan once");
    assert.equal(events.filter((e) => e.event === "activity").length, 1, "12 rapid sendActivity() calls emit one SSE event");

    // Overlapping immediate flushes serialize cleanly (single-flight + trailing rerun)
    events.length = 0;
    sortedFetches = 0;
    sendActivity({ immediate: true });
    sendActivity({ immediate: true });
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(maxConcurrent, 1, "overlapping sendActivity flushes never run concurrently");
    assert.equal(sortedFetches, 2, "trailing rerun executes after in-flight completes");
    assert.equal(events.filter((e) => e.event === "activity").length, 2);

    const listed = await allActivitySessions();
    assert.deepEqual(listed.map((x) => x.id), ["s4", "s2", "s3", "s1"]);
  } finally {
    await fs.rm(tmp, { recursive: true, force: true });
  }
});
