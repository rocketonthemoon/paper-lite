// Export: a design as HTML + CSS, as JSX, or the whole project as a .zip (a folder per page, a file per artboard).
// The server calls setupExport() once with how to reach the open document, the font library and other projects.
import fs from "node:fs/promises";
import zlib from "node:zlib";
import {
  HttpError, SVG_TAGS, VOID_TAGS, definedRootClasses, emptyRootCss, isBaseRule, rootClassesIn, rootCssFlat, rootCssText, varsIn,
} from "./model.js";
import { familiesIn } from "./fonts.js";
import { exportDesignTokens } from "./design-tokens.js";

/**
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").Layer} Layer
 * @typedef {import("./types.js").RootCss} RootCss
 * @typedef {import("./types.js").RootCssRule} RootCssRule
 * @typedef {import("./types.js").Component} Component
 * @typedef {import("./types.js").ComponentTree} ComponentTree
 * Anything exported as an element: a layer, or a component definition's part.
 * @typedef {{ name: string, tag: string, styles: Record<string, string>, parentId?: string | null, classes?: string[] }} Styled
 * @typedef {ReturnType<typeof sharedSheet>} Sheet
 * A JSX component the export writes once: a declared component, or a repeated subtree.
 * @typedef {{ name: string, id?: string, comp?: Component, body: string | null, deps: Set<JsxComp>, params?: string }} JsxComp
 * @typedef {{ name: string, data?: string | Buffer }} ZipEntry
 * @typedef {{ tag: string, attrs: Record<string, string>, styles: Record<string, string>, text: string, kids: Shape[] }} Shape
 */
/**
 * @typedef {{
 *   getState: () => import("./types.js").Doc,
 *   getFonts: () => import("./fonts.js").FontLibrary,
 *   publicUrl: string,
 *   readProject: (id: string) => Promise<import("./types.js").Doc>,
 * }} ExportDeps
 */
/** @type {ExportDeps} */
let deps;
/** @param {ExportDeps} d */
export function setupExport(d) {
  deps = d;
}

// ---------------------------------------------------------------------------
// Export: HTML + CSS, JSX, and full-project ZIP (folders per page, files per artboard)
// ---------------------------------------------------------------------------
/** @param {string} k */
const kebab = (k) => k.replace(/^(Webkit|Moz|ms)(?=[A-Z])/, (m) => `-${m.toLowerCase()}`).replace(/[A-Z]/g, (m) => `-${m.toLowerCase()}`);
/** @param {unknown} s */
export const escHtml = (s) => String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

// Artboards keep world-space left/top for the canvas only; exported code starts at 0,0.
/** @param {Styled} node @param {Doc} [doc] @returns {Record<string, string>} */
function exportStyles(node, doc = deps.getState()) {
  const st = { ...node.styles };
  if (node.parentId && doc.pages.includes(node.parentId)) {
    delete st.left;
    delete st.top;
    st.position = "relative";
  }
  return st;
}

/** @param {string | undefined} nodeId @param {Doc} [doc] @returns {string[]} */
function exportRoots(nodeId, doc = deps.getState()) {
  if (nodeId) {
    if (!doc.nodes[nodeId]) throw new HttpError(404, `Node "${nodeId}" not found`);
    return doc.pages.includes(nodeId) ? doc.nodes[nodeId].children : [nodeId];
  }
  return doc.nodes[doc.rootId].children;
}

// Library fonts (uploads / Google) used anywhere in the exported subtrees.
/** @param {string[]} rootIds @param {Doc} [doc] */
function usedFonts(rootIds, doc = deps.getState()) {
  /** @type {Set<string>} */
  const used = new Set();
  /** @param {string} id @returns {void} */
  const walk = (id) => {
    const n = doc.nodes[id];
    if (!n) return;
    familiesIn(n.styles.fontFamily).forEach((f) => used.add(f));
    n.children.forEach(walk);
  };
  rootIds.forEach(walk);
  const library = new Set(deps.getFonts().families().map((f) => f.toLowerCase()));
  return [...used].filter((f) => library.has(f.toLowerCase()));
}

const RESET_CSS = "*, *::before, *::after { box-sizing: border-box; }\nbutton { font: inherit; color: inherit; }";

// The part of the root CSS a set of layers actually uses: rules whose classes those layers use (rules without
// classes, like `li:first-child`, always count), plus every variable they reference (following var() chains).
/** @param {string[]} rootIds @param {Doc} [doc] @returns {RootCss} */
function usedRootCss(rootIds, doc = deps.getState()) {
  const root = doc.rootCss || emptyRootCss();
  /** @type {Set<string>} */
  const used = new Set();
  /** @type {Set<string>} */
  const vars = new Set();
  /** @param {unknown} v @returns {void} */
  const addVars = (v) => varsIn(v).forEach((ref) => {
    if (vars.has(ref)) return;
    vars.add(ref);
    if (ref in root.vars) addVars(root.vars[ref]);
    for (const r of root.rules) if (r.selector === ":root" && ref in r.styles) addVars(r.styles[ref]);
  });
  /** @param {string} id @returns {void} */
  const walk = (id) => {
    const n = doc.nodes[id];
    if (!n) return;
    (n.classes || []).forEach((c) => used.add(c));
    Object.values(n.styles).forEach(addVars);
    n.children.forEach(walk);
  };
  rootIds.forEach(walk);
  /** @param {RootCssRule} r */
  const applies = (r) => r.selector !== ":root" && r.selector.split(",").some((part) => rootClassesIn(part).every((c) => used.has(c)));
  const rules = root.rules.filter(applies);
  for (const r of rules) for (const [k, v] of Object.entries(r.styles)) { if (k.startsWith("--")) vars.add(k); addVars(v); }
  /** @param {Record<string, string>} st */
  const keepVars = (st) => Object.fromEntries(Object.entries(st).filter(([k]) => vars.has(k)));
  /** @type {RootCssRule[]} */
  const out = [];
  for (const r of root.rules) {
    if (r.selector !== ":root") { if (rules.includes(r)) out.push(r); continue; }
    const styles = keepVars(r.styles); // :root variables inside @media, e.g. a dark theme
    if (Object.keys(styles).length) out.push({ ...r, styles });
  }
  return { vars: keepVars(root.vars), rules: out };
}

/** @param {{ classes?: string[] }} n @param {Doc} [doc] */
const layerClasses = (n, doc = deps.getState()) => {
  const defined = new Set(definedRootClasses(doc.rootCss));
  return (n.classes || []).filter((c) => defined.has(c));
};

// Cascade, everywhere a design is rendered (canvas, screenshots, exports):
//   :root variables → plain .class rules → each layer's own styles → states, @media and nested rules on top.
// So a layer's own styles override its base classes, and :hover / breakpoints still apply over them.
/** @param {RootCss} root @param {string} ownCss */
function cssLayers(root, ownCss) {
  const vars = Object.entries(root.vars || {});
  return {
    vars: vars.length ? `:root {\n${vars.map(([k, v]) => `  ${k}: ${v};`).join("\n")}\n}` : "",
    base: rootCssFlat(root.rules.filter(isBaseRule)),
    own: ownCss,
    contextual: rootCssFlat(root.rules.filter((r) => !isBaseRule(r))),
  };
}

// One stylesheet for a whole export: the root CSS, the reset, layer overrides, then the root's states / media / nested
// rules. Layers with identical overrides share one rule, named after the first layer that uses it.
/** @param {Doc} [doc] */
function sharedSheet(doc = deps.getState()) {
  /** @type {Map<string, string>} */
  const byDecl = new Map();
  const classNames = new Set(definedRootClasses(doc.rootCss));
  /** @type {string[]} */
  const rules = [];
  return {
    /** @param {Styled} n @returns {string | null} */
    classFor(n) {
      const decl = Object.entries(exportStyles(n, doc)).map(([k, v]) => `  ${kebab(k)}: ${v};`).join("\n");
      if (!decl) return null;
      if (!byDecl.has(decl)) {
        // Class names must start with a letter; "404 page" becomes "layer-404-page".
        const raw = /^[a-z]/.test(slugName(n.name, "")) ? n.name : `layer ${n.name}`;
        const cls = uniqueSlug(classNames, raw, n.tag);
        byDecl.set(decl, cls);
        rules.push(`.${cls} {\n${decl}\n}`);
      }
      return byDecl.get(decl) ?? null;
    },
    // tokens.css: fonts and the root CSS variables, the design's colours, sizes and font stacks.
    tokensCss(fontCss = "") {
      const l = cssLayers(doc.rootCss || emptyRootCss(), "");
      const parts = [fontCss, l.vars && `/* Root CSS variables */\n${l.vars}`].filter(Boolean);
      return `${parts.length ? parts.join("\n\n") : "/* No fonts or root CSS variables in this project yet. */"}\n`;
    },
    // components.css: the root CSS classes, the reset, layer overrides, then the root's states / media / nested rules.
    // Linked after tokens.css, so the cascade is the same as one sheet.
    componentsCss() {
      const l = cssLayers(doc.rootCss || emptyRootCss(), rules.join("\n\n"));
      return [
        l.base && `/* Root CSS: shared classes */\n${l.base}`,
        `${RESET_CSS}\nbody { margin: 0; }`,
        l.own && `/* Layer overrides */\n${l.own}`,
        l.contextual && `/* Root CSS: states, breakpoints and nested rules (they apply over layer overrides) */\n${l.contextual}`,
      ].filter(Boolean).join("\n\n") + "\n";
    },
  };
}

// A subtree's identity for de-duplication: same tags, attributes, text, export styles and classes all the way down.
/** @param {Doc} doc */
function subtreeKeys(doc) {
  /** @type {Map<string, string>} */
  const memo = new Map();
  /** @param {string} id @returns {string} */
  const keyOf = (id) => {
    const hit = memo.get(id);
    if (hit !== undefined) return hit;
    const n = doc.nodes[id];
    const key = JSON.stringify([n.tag, n.attrs || {}, n.text || "", exportStyles(n, doc), n.classes || [], n.children.map(keyOf)]);
    memo.set(id, key);
    return key;
  };
  return keyOf;
}

// Root CSS selectors that reach into SVG content (`.btn:hover path`, `svg *`) wouldn't match inside a <use>
// copy, so icons are only shared through <symbol>/<use> when nothing in the root CSS targets SVG elements.
const SVG_SELECTOR_RE = /(^|[\s>+~(,])(svg|g|path|circle|rect|ellipse|line|polyline|polygon|\*)(?![\w-])/;
/** @param {Doc} doc */
const canShareSvgs = (doc) => !(doc.rootCss?.rules || []).some((r) => SVG_SELECTOR_RE.test(r.selector));

// With a shared sheet the markup carries class names only; otherwise it's a self-contained snippet.
// markIds tags every element with data-layer="<id>" so the renderer can find layers that have no class of their own.
// Exports stay small: layers with identical styles share one rule (named after the first such layer), and an SVG
// that appears more than once is written once as a <symbol> and reused with <use>.
/** @param {string} [nodeId] @param {{ fontBase?: string, filesBase?: string, doc?: Doc, sheet?: Sheet, markIds?: boolean }} [opts] */
export function toHtml(nodeId, { fontBase = deps.publicUrl, filesBase, doc = deps.getState(), sheet, markIds = false } = {}) {
  const roots = exportRoots(nodeId, doc);
  /** @type {string[]} */
  const css = [];
  /** @type {Map<string, string>} */
  const byDecl = new Map();
  /** @type {(n: Layer, id: string) => string | null} */
  const ownClass = sheet ? (n) => sheet.classFor(n) : (n, id) => {
    const decl = Object.entries(exportStyles(n, doc)).map(([k, v]) => `  ${kebab(k)}: ${v};`).join("\n");
    // Unstyled layers get neither an empty rule nor a class nothing targets.
    if (!decl) return null;
    if (!byDecl.has(decl)) {
      byDecl.set(decl, `layer-${id}`);
      // Layer names are free text: drop "*/" and angle brackets so a name can't end the comment or the <style> element.
      css.push(`/* ${n.name.replace(/\*\//g, "").replace(/[<>]/g, "")} */\n.layer-${id} {\n${decl}\n}`);
    }
    return byDecl.get(decl) ?? null;
  };

  // SVGs (outermost ones) that occur at least twice in what's exported.
  const keyOf = subtreeKeys(doc);
  /** @type {Map<string, number>} */
  const svgCount = new Map();
  if (!markIds && canShareSvgs(doc)) {
    /** @param {string} id @returns {void} */
    const walk = (id) => {
      const n = doc.nodes[id];
      if (n.tag === "svg") svgCount.set(keyOf(id), (svgCount.get(keyOf(id)) || 0) + 1);
      else n.children.forEach(walk);
    };
    roots.forEach(walk);
  }
  /** @type {Map<string, { id: string, markup: string }>} subtree key -> symbol */
  const symbols = new Map();

  /** @param {string} id @param {number} depth @returns {string} */
  const markup = (id, depth) => {
    const n = doc.nodes[id];
    const pad = "  ".repeat(depth);
    const cls = [...layerClasses(n, doc), ownClass(n, id)].filter(Boolean).join(" ");
    const attrs = Object.entries(n.attrs || {}).map(([k, v]) => ` ${k}="${escHtml(v)}"`).join("");
    const open = `${pad}<${n.tag}${cls ? ` class="${cls}"` : ""}${markIds ? ` data-layer="${id}"` : ""}${attrs}>`;
    if (VOID_TAGS.has(n.tag)) return open;
    if (n.tag === "svg" && n.children.length && (svgCount.get(keyOf(id)) ?? 0) > 1) {
      const key = keyOf(id);
      let symbol = symbols.get(key);
      if (!symbol) {
        const viewBox = n.attrs?.viewBox ? ` viewBox="${escHtml(n.attrs.viewBox)}"` : "";
        const inner = n.children.map((c) => markup(c, 2)).join("\n");
        symbol = { id: `icon-${symbols.size + 1}`, markup: `  <symbol id="icon-${symbols.size + 1}"${viewBox}>\n${inner}\n  </symbol>` };
        symbols.set(key, symbol);
      }
      return `${open}<use href="#${symbol.id}"/></svg>`;
    }
    const kids = n.children.map((c) => markup(c, depth + 1));
    if (!kids.length) return `${open}${escHtml(n.text)}</${n.tag}>`;
    const text = n.text ? [`${pad}  ${escHtml(n.text)}`] : [];
    return [open, ...text, ...kids, `${pad}</${n.tag}>`].join("\n");
  };
  let body = roots.map((id) => markup(id, 0)).join("\n\n");
  if (symbols.size) {
    const sprite = [...symbols.values()].map((s) => s.markup).join("\n");
    body = `<svg width="0" height="0" style="position:absolute" aria-hidden="true">\n${sprite}\n</svg>\n\n${body}`;
  }
  if (sheet) return `${body}\n`;
  const fam = usedFonts(roots, doc);
  const fontCss = fam.length ? `${deps.getFonts().css({ families: fam, baseUrl: fontBase, filesBase })}\n\n` : "";
  const l = cssLayers(usedRootCss(roots, doc), css.join("\n\n"));
  const styleText = [l.vars, l.base, RESET_CSS, l.own, l.contextual].filter(Boolean).join("\n\n");
  return `<style>\n${fontCss}${styleText}\n</style>\n\n${body}\n`;
}

// icons.svg in the project export: every icon in the project once, as a <symbol>, for reuse in an app
// (<svg><use href="icons.svg#icon-search"/></svg> when served over http). Registered icons (register_icons) come
// first under their registered names; any other distinct SVG on a page follows, named after its layer, unless it is a
// copy of a registered icon. Styles are written inline, so the sprite works without the export's stylesheets.
// Exported screens keep the icons they use inline, because browsers won't load <use> from another file when a page is
// opened from disk.
/** @param {Doc} [doc] @returns {string | null} */
function iconSprite(doc = deps.getState()) {
  // Registry icons are specs ({ tag, attrs, styles, children }); page SVGs are layers. Both become plain shapes.
  /** @param {any} sp @returns {Shape} */
  const fromSpec = (sp) => ({ tag: sp.tag, attrs: sp.attrs || {}, styles: sp.styles || {}, text: sp.text || "", kids: (sp.children || []).map(fromSpec) });
  /** @param {string} id @returns {Shape} */
  const fromNode = (id) => {
    const n = doc.nodes[id];
    return { tag: n.tag, attrs: n.attrs || {}, styles: exportStyles(n, doc), text: n.text || "", kids: n.children.filter((c) => doc.nodes[c]).map(fromNode) };
  };
  /** @param {Shape} x @returns {unknown[]} */
  const shapeKey = (x) => [x.tag, x.attrs, x.styles, x.text, x.kids.map(shapeKey)];
  /** @param {Shape[]} kids */
  const shapesKey = (kids) => JSON.stringify(kids.map(shapeKey));
  /** @param {Shape} x @param {Set<string>} [skip] */
  const attrsOf = (x, skip = new Set()) => {
    const style = Object.entries(x.styles).filter(([k]) => !skip.has(k)).map(([k, v]) => `${kebab(k)}: ${v}`).join("; ");
    return Object.entries(x.attrs).filter(([k]) => !skip.has(k)).map(([k, v]) => ` ${k}="${escHtml(v)}"`).join("") + (style ? ` style="${escHtml(style)}"` : "");
  };
  // The outer <svg>'s size and placement belong to where the icon is used; its paint (fill="none", stroke, …) is
  // inherited by the shapes, so it goes on the <symbol>.
  const PLACEMENT = new Set(["width", "height", "viewBox", "xmlns", "x", "y", "position", "left", "top", "right", "bottom",
    "margin", "display", "flexShrink", "flexGrow", "alignSelf", "order"]);
  /** @param {Shape} x @param {number} depth @returns {string} */
  const element = (x, depth) => {
    const pad = "  ".repeat(depth);
    if (!x.kids.length) return `${pad}<${x.tag}${attrsOf(x)}${x.text ? `>${escHtml(x.text)}</${x.tag}>` : "/>"}`;
    return [`${pad}<${x.tag}${attrsOf(x)}>`, ...x.kids.map((c) => element(c, depth + 1)), `${pad}</${x.tag}>`].join("\n");
  };
  /** @type {Map<string, string>} */
  const seen = new Map();
  /** @type {Set<string>} */
  const ids = new Set();
  /** @param {Shape} svg @param {string} name */
  const add = (svg, name) => {
    const key = shapesKey(svg.kids);
    if (!svg.kids.length || seen.has(key)) return;
    const viewBox = svg.attrs.viewBox ? ` viewBox="${escHtml(svg.attrs.viewBox)}"` : "";
    const symbolId = uniqueSlug(ids, `icon ${name}`, "icon");
    seen.set(key, `  <symbol id="${symbolId}"${viewBox}${attrsOf(svg, PLACEMENT)}>\n${svg.kids.map((c) => element(c, 2)).join("\n")}\n  </symbol>`);
  };
  for (const icon of Object.values(doc.icons || {}).sort((a, b) => a.name.localeCompare(b.name))) add(fromSpec({ tag: "svg", ...icon }), icon.name);
  /** @param {string} id @returns {void} */
  const walk = (id) => {
    const n = doc.nodes[id];
    if (!n) return;
    if (n.tag === "svg") add(fromNode(id), n.name);
    else n.children.forEach(walk);
  };
  for (const pid of doc.pages) walk(pid);
  if (!seen.size) return null;
  return `<svg xmlns="http://www.w3.org/2000/svg">\n${[...seen.values()].join("\n")}\n</svg>\n`;
}

/** @param {unknown} name */
function componentName(name) {
  const base = String(name).replace(/[^A-Za-z0-9]+/g, " ").trim().split(/\s+/).filter(Boolean).map((w) => w[0].toUpperCase() + w.slice(1)).join("");
  return /^[A-Z]/.test(base) ? base : `Layer${base}`;
}

// JSX for a set of screens. Repeated identical subtrees (a sidebar on every screen, the same icon twice) become one
// component, and without a shared sheet repeated inline styles become one entry in a `styles` object.
// `roots` are the exported top-level nodes (artboards or a single layer); they themselves are never folded.
/** @param {Doc} doc @param {string[]} roots @param {{ sheet?: Sheet }} [opts] */
function jsxBuilder(doc, roots, { sheet } = {}) {
  const keyOf = subtreeKeys(doc);
  // Declared components (create_component): an instance that matches its component's definition, apart from the
  // text of its slots, is written as <Card title="…" />, and the component once, from the definition, with a prop per
  // text slot. Instances changed in other ways (styles, attributes, layers added or removed) are written out in full.
  /** @type {Map<string, { comp: Component, props: Record<string, string> }>} instance root id -> its component and text props */
  const declared = new Map();
  /** @type {Map<string, Map<string, string>>} component id -> (slot key -> prop name) */
  const slotProps = new Map();
  /** @param {Component} comp @returns {Map<string, string>} */
  const propsOf = (comp) => {
    const hit = slotProps.get(comp.id);
    if (hit) return hit;
    /** @type {Map<string, string>} */
    const map = new Map();
    /** @type {Set<string>} */
    const used = new Set();
    const RESERVED = new Set(["class", "default", "function", "return", "new", "delete", "in", "if", "for", "var", "let", "const", "key", "children"]);
    (function walk(/** @type {ComponentTree} */ sp) {
      if (sp.slot && !SVG_TAGS.has(sp.tag) && !VOID_TAGS.has(sp.tag)) {
        let name = String(sp.slot).replace(/[-_]+([a-zA-Z0-9])/g, (/** @type {string} */ _, /** @type {string} */ c) => c.toUpperCase()).replace(/[^A-Za-z0-9]/g, "");
        if (!/^[A-Za-z]/.test(name) || RESERVED.has(name)) name = `${name ? `slot${name[0].toUpperCase()}${name.slice(1)}` : "slot"}Text`;
        let unique = name, i = 2;
        while (used.has(unique)) unique = `${name}${i++}`;
        used.add(unique);
        map.set(sp.key, unique);
      }
      (sp.children || []).forEach(walk);
    })(comp.tree);
    slotProps.set(comp.id, map);
    return map;
  };
  /** @param {Record<string, string> | undefined} a @param {Record<string, string> | undefined} b */
  const same = (a, b) => JSON.stringify(Object.entries(a || {}).sort()) === JSON.stringify(Object.entries(b || {}).sort());
  const definedClasses = new Set(definedRootClasses(doc.rootCss));
  /** @param {string} id @param {ComponentTree} sp @param {Map<string, string>} props @param {Record<string, string>} out @returns {boolean} */
  const matchInstance = (id, sp, props, out) => {
    const n = doc.nodes[id];
    if (!n || n.tag !== sp.tag || !same(n.styles, sp.styles) || !same(n.attrs, sp.attrs)) return false;
    if (JSON.stringify(n.classes || []) !== JSON.stringify((sp.classes || []).filter((c) => definedClasses.has(c)))) return false;
    const prop = props.get(sp.key);
    if (prop) { if ((n.text || "") !== (sp.text || "")) out[prop] = n.text || ""; }
    else if ((n.text || "") !== (sp.text || "")) return false;
    const kids = sp.children || [];
    return n.children.length === kids.length && n.children.every((c, i) => matchInstance(c, kids[i], props, out));
  };
  /** @param {string} id */
  const instanceOf = (id) => {
    const n = doc.nodes[id];
    const comp = n.componentId && !n.componentRootId && !roots.includes(id) ? doc.components?.[n.componentId] : null;
    if (!comp?.tree) return null;
    /** @type {Record<string, string>} */
    const props = {};
    return matchInstance(id, comp.tree, propsOf(comp), props) ? { comp, props } : null;
  };
  /** @param {string} id @returns {void} */
  const scan = (id) => { const d = instanceOf(id); if (d) declared.set(id, d); else doc.nodes[id].children.forEach(scan); };
  roots.forEach((r) => doc.nodes[r].children.forEach(scan));

  // Count every subtree under the roots, then walk again so a subtree inside a repeated one is only counted once
  // per distinct parent (icons inside three identical sidebars aren't "used three times"). Declared instances are
  // already components, so they aren't counted.
  /** @type {Map<string, number>} */
  const raw = new Map();
  /** @param {string} id @returns {void} */
  const countAll = (id) => { if (declared.has(id)) return; raw.set(keyOf(id), (raw.get(keyOf(id)) || 0) + 1); doc.nodes[id].children.forEach(countAll); };
  roots.forEach((r) => doc.nodes[r].children.forEach(countAll));
  /** @type {Map<string, number>} */
  const uses = new Map();
  /** @type {Map<string, string>} */
  const firstId = new Map();
  /** @param {string} id @returns {void} */
  const visit = (id) => {
    if (declared.has(id)) return;
    const k = keyOf(id), n = doc.nodes[id];
    if ((raw.get(k) ?? 0) > 1 && n.children.length) {
      const count = (uses.get(k) || 0) + 1;
      uses.set(k, count);
      if (count > 1) return;
      firstId.set(k, id);
    }
    n.children.forEach(visit);
  };
  roots.forEach((r) => doc.nodes[r].children.forEach(visit));
  const names = new Set(roots.map((r) => componentName(doc.nodes[r].name)));
  /** @type {Map<string, JsxComp>} */
  const comps = new Map();
  for (const { comp } of declared.values()) {
    if (comps.has(`declared:${comp.id}`)) continue;
    const base = componentName(comp.name);
    let name = base, i = 2;
    while (names.has(name)) name = `${base}${i++}`;
    names.add(name);
    comps.set(`declared:${comp.id}`, { name, comp, body: null, deps: new Set(), params: "" });
  }
  // Named after the first layer, without a trailing number ("Nav item 3" → NavItem); unnamed SVGs are Icon.
  /** @param {Layer} n */
  const compBase = (n) => {
    if (n.tag === "svg" && (!n.name || n.name.toLowerCase() === "svg")) return "Icon";
    const trimmed = String(n.name).replace(/[\s\d_-]+$/, "");
    return componentName(trimmed || n.name);
  };
  for (const [k, count] of uses) {
    if (count < 2) continue;
    const first = /** @type {string} */ (firstId.get(k));
    const base = compBase(doc.nodes[first]);
    let name = base, i = 2;
    while (names.has(name)) name = `${base}${i++}`;
    names.add(name);
    comps.set(k, { name, id: first, body: null, deps: new Set() });
  }

  /** @type {{ inline: string, count: number, hint: string, name?: string }[]} */
  const styleEntries = [];
  /** @type {Map<string, number>} */
  const styleIdx = new Map();
  /** @param {Styled} n */
  const styleToken = (n) => {
    const styles = exportStyles(n, doc);
    if (sheet || !Object.keys(styles).length) return "";
    const inline = Object.entries(styles).map(([k, v]) => `${k}: ${JSON.stringify(v)}`).join(", ");
    let i = styleIdx.get(inline);
    if (i === undefined) { i = styleEntries.length; styleIdx.set(inline, i); styleEntries.push({ inline, count: 0, hint: n.name }); }
    styleEntries[i].count += 1;
    return ` style={\u0000${i}\u0000}`;
  };

  /** @param {string} t */
  const jsxText = (t) => `{${JSON.stringify(t)}}`;
  /** @type {Record<string, string>} */
  const JSX_ATTR_NAMES = { tabindex: "tabIndex" };
  /** @param {string} k */
  const jsxName = (k) => JSX_ATTR_NAMES[k] || (k.startsWith("aria-") ? k : k.replace(/-([a-z])/g, (/** @type {string} */ _, /** @type {string} */ c) => c.toUpperCase()));
  // A declared component's body, from its definition; text slots read their prop.
  /** @param {ComponentTree} sp @param {number} depth @param {Map<string, string>} props @returns {string} */
  const renderSpec = (sp, depth, props) => {
    const pad = "  ".repeat(depth);
    const cls = [...layerClasses(sp, doc), sheet && sheet.classFor(sp)].filter(Boolean).join(" ");
    const attrs = Object.entries(sp.attrs || {}).map(([k, v]) => ` ${jsxName(k)}=${JSON.stringify(v)}`).join("");
    const open = `${pad}<${sp.tag}${cls ? ` className="${cls}"` : ""}${attrs}${styleToken(sp)}`;
    if (VOID_TAGS.has(sp.tag)) return `${open} />`;
    const prop = props.get(sp.key);
    const text = prop ? `{${prop}}` : sp.text ? jsxText(sp.text) : "";
    const kids = sp.children || [];
    if (!kids.length) return text ? `${open}>${text}</${sp.tag}>` : `${open} />`;
    return [`${open}>`, ...(text ? [`${pad}  ${text}`] : []), ...kids.map((c) => renderSpec(c, depth + 1, props)), `${pad}</${sp.tag}>`].join("\n");
  };
  /** @param {string} id @param {number} depth @param {Set<JsxComp>} used @param {string | null} [self] @returns {string} */
  const render = (id, depth, used, self = null) => {
    const n = doc.nodes[id];
    const pad = "  ".repeat(depth);
    const inst = declared.get(id);
    if (inst) {
      const c = /** @type {JsxComp} */ (comps.get(`declared:${inst.comp.id}`));
      used.add(c);
      if (!c.body) {
        const props = propsOf(inst.comp);
        c.params = props.size ? `{ ${[...props].map(([key, name]) => {
          /** @param {ComponentTree} t @returns {ComponentTree | undefined} */
          const find = (t) => (t.key === key ? t : (t.children || []).map(find).find(Boolean));
          const sp = find(inst.comp.tree);
          return `${name} = ${JSON.stringify(sp?.text || "")}`;
        }).join(", ")} }` : "";
        c.body = renderSpec(inst.comp.tree, 2, props);
      }
      // A plain "…" attribute can't hold quotes or backslashes in JSX, and & would be read as an entity: those use {…}.
      const passed = Object.entries(inst.props).map(([k, v]) => ` ${k}=${/["\\\n&{}<>]/.test(v) ? `{${JSON.stringify(v)}}` : `"${v}"`}`).join("");
      return `${pad}<${c.name}${passed} />`;
    }
    const comp = id !== self && !roots.includes(id) ? comps.get(keyOf(id)) : null;
    if (comp) {
      used.add(comp);
      if (!comp.body && comp.id) {
        comp.body = "…"; // being rendered
        comp.body = render(comp.id, 2, comp.deps, comp.id);
      }
      return `${pad}<${comp.name} />`;
    }
    const cls = [...layerClasses(n, doc), sheet && sheet.classFor(n)].filter(Boolean).join(" ");
    const classProp = cls ? ` className="${cls}"` : "";
    const attrs = Object.entries(n.attrs || {}).map(([k, v]) => ` ${jsxName(k)}=${JSON.stringify(v)}`).join("");
    const open = `${pad}<${n.tag}${classProp}${attrs}${styleToken(n)}`;
    if (VOID_TAGS.has(n.tag)) return `${open} />`;
    if (!n.children.length) return n.text ? `${open}>${jsxText(n.text)}</${n.tag}>` : `${open} />`;
    const text = n.text ? [`${pad}  ${jsxText(n.text)}`] : [];
    return [`${open}>`, ...text, ...n.children.map((c) => render(c, depth + 1, used)), `${pad}</${n.tag}>`].join("\n");
  };

  /** @param {string} name @param {string | null} body @param {boolean} [exported] @param {string} [params] */
  const fn = (name, body, exported = true, params = "") => `${exported ? "export " : ""}function ${name}(${params}) {\n  return (\n${body}\n  );\n}`;
  return {
    // Render one root as an exported component; returns { code, deps } (code still holds style tokens).
    /** @param {string} id */
    screen(id) {
      /** @type {Set<JsxComp>} */
      const used = new Set();
      const body = render(id, 2, used, id);
      return { code: fn(componentName(doc.nodes[id].name), body), deps: used };
    },
    components: () => [...comps.values()].filter((c) => c.body),
    /** @param {JsxComp} c @param {boolean} exported */
    component: (c, exported) => fn(c.name, c.body, exported, c.params || ""),
    // Replace style tokens: styles used more than once point at one `styles` entry, others stay inline.
    /** @param {string[]} chunks */
    finishStyles(chunks) {
      const used = new Set(["styles"]);
      for (const e of styleEntries) {
        if (e.count < 2) continue;
        // Named after the first layer that used it, without a trailing number; "1000" (a text layer) → style.
        const words = String(e.hint || "").replace(/[^A-Za-z0-9]+/g, " ").replace(/[\s\d]+$/, "").trim().split(/\s+/).filter(Boolean);
        const camel = words.map((w, j) => (j ? w[0].toUpperCase() + w.slice(1) : w[0].toLowerCase() + w.slice(1))).join("");
        const base = /^[A-Za-z_]/.test(camel) ? camel : "style";
        let name = base, i = 2;
        while (used.has(name)) name = `${base}${i++}`;
        used.add(name);
        e.name = name;
      }
      const shared = styleEntries.filter((e) => e.name);
      const decl = shared.length ? `const styles = {\n${shared.map((e) => `  ${e.name}: { ${e.inline} },`).join("\n")}\n};\n\n` : "";
      /** @param {string} code */
      const fill = (code) => code.replace(/\u0000(\d+)\u0000/g, (/** @type {string} */ _, /** @type {number} */ i) => (styleEntries[i].name ? `styles.${styleEntries[i].name}` : `{ ${styleEntries[i].inline} }`));
      return { decl, chunks: chunks.map(fill) };
    },
  };
}

/** @param {string} [nodeId] @param {{ filesBase?: string, doc?: Doc, sheet?: Sheet }} [opts] */
export function toJsx(nodeId, { filesBase, doc = deps.getState(), sheet } = {}) {
  const roots = exportRoots(nodeId, doc);
  const b = jsxBuilder(doc, roots, { sheet });
  const screens = roots.map((id) => b.screen(id).code);
  const comps = b.components().map((c) => b.component(c, false));
  const { decl, chunks } = b.finishStyles([...comps, ...screens]);
  let header = "";
  if (sheet) header = `import "../tokens.css";\nimport "../components.css";\n\n`; // the project export's stylesheets
  else {
    const fam = usedFonts(roots, doc);
    // "*/" inside a value would end the comment early.
    const root = rootCssText(usedRootCss(roots, doc)).replace(/\*\//g, "* /");
    if (root) header += `/* Root CSS used by these components; put it in your global stylesheet:\n${root}\n*/\n\n`;
    if (fam.length) header += `/* Fonts used: ${fam.join(", ")}. Load them with:\n${deps.getFonts().css({ families: fam, baseUrl: deps.publicUrl, filesBase })}\n*/\n\n`;
  }
  return header + decl + chunks.join("\n\n") + "\n";
}

/** @param {string} [format] @param {string} [nodeId] */
export function exportCode(format = "html", nodeId) {
  if (format === "jsx") return toJsx(nodeId);
  if (format === "html") return toHtml(nodeId);
  throw new HttpError(400, `Unknown format "${format}" (use html or jsx)`);
}

// Minimal dependency-free PKZIP builder (UTF-8 names, Deflate/Store, CRC-32).
const CRC_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i;
    for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    t[i] = c >>> 0;
  }
  return t;
})();

/** @param {Buffer} buf */
function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) c = CRC_TABLE[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

/** @param {ZipEntry[]} entries */
function buildZip(entries) {
  const now = new Date();
  const dosTime = ((now.getHours() & 0x1f) << 11) | ((now.getMinutes() & 0x3f) << 5) | ((now.getSeconds() >> 1) & 0x1f);
  const dosDate = (((Math.max(1980, now.getFullYear()) - 1980) & 0x7f) << 9) | (((now.getMonth() + 1) & 0x0f) << 5) | (now.getDate() & 0x1f);
  /** @type {Buffer[]} */
  const localParts = [];
  /** @type {Buffer[]} */
  const centralParts = [];
  let offset = 0;

  for (const e of entries) {
    const isDir = e.name.endsWith("/");
    const nameBuf = Buffer.from(e.name, "utf8");
    const raw = isDir ? Buffer.alloc(0) : Buffer.isBuffer(e.data) ? e.data : Buffer.from(String(e.data ?? ""), "utf8");
    const defl = !isDir && raw.length > 0 ? zlib.deflateRawSync(raw) : null;
    const useDeflate = Boolean(defl && defl.length < raw.length);
    const comp = useDeflate && defl ? defl : raw;
    const method = useDeflate ? 8 : 0;
    const crc = isDir ? 0 : crc32(raw);

    const lfh = Buffer.alloc(30);
    lfh.writeUInt32LE(0x04034b50, 0);
    lfh.writeUInt16LE(20, 4);
    lfh.writeUInt16LE(0x0800, 6);
    lfh.writeUInt16LE(method, 8);
    lfh.writeUInt16LE(dosTime, 10);
    lfh.writeUInt16LE(dosDate, 12);
    lfh.writeUInt32LE(crc, 14);
    lfh.writeUInt32LE(comp.length, 18);
    lfh.writeUInt32LE(raw.length, 22);
    lfh.writeUInt16LE(nameBuf.length, 26);
    localParts.push(lfh, nameBuf, comp);

    const cdh = Buffer.alloc(46);
    cdh.writeUInt32LE(0x02014b50, 0);
    cdh.writeUInt16LE(20, 4);
    cdh.writeUInt16LE(20, 6);
    cdh.writeUInt16LE(0x0800, 8);
    cdh.writeUInt16LE(method, 10);
    cdh.writeUInt16LE(dosTime, 12);
    cdh.writeUInt16LE(dosDate, 14);
    cdh.writeUInt32LE(crc, 16);
    cdh.writeUInt32LE(comp.length, 20);
    cdh.writeUInt32LE(raw.length, 24);
    cdh.writeUInt16LE(nameBuf.length, 28);
    cdh.writeUInt32LE(isDir ? 0x10 : 0, 38);
    cdh.writeUInt32LE(offset, 42);
    centralParts.push(cdh, nameBuf);

    offset += 30 + nameBuf.length + comp.length;
  }

  const cdBuf = Buffer.concat(centralParts);
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(entries.length, 8);
  eocd.writeUInt16LE(entries.length, 10);
  eocd.writeUInt32LE(cdBuf.length, 12);
  eocd.writeUInt32LE(offset, 16);
  return Buffer.concat([...localParts, cdBuf, eocd]);
}

/** @param {unknown} raw @param {string} [fallback] */
function slugName(raw, fallback = "item") {
  const s = String(raw || "").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 60);
  return s || fallback;
}

/** @param {Set<string>} used @param {unknown} raw @param {string} fallback */
function uniqueSlug(used, raw, fallback) {
  const base = slugName(raw, fallback);
  let name = base, i = 2;
  while (used.has(name)) name = `${base}-${i++}`;
  used.add(name);
  return name;
}

/** @param {string} projectId @param {string} [format] */
export async function exportProjectZip(projectId, format = "html") {
  if (!["html", "jsx", "both"].includes(format)) throw new HttpError(400, `Unknown format "${format}" (use html, jsx, or both)`);
  const open = deps.getState();
  const doc = open?.id === projectId ? open : await deps.readProject(projectId);
  const wantHtml = format === "html" || format === "both";
  const wantJsx = format === "jsx" || format === "both";
  /** @type {ZipEntry[]} */
  const entries = [];
  const usedPageDirs = new Set(["fonts", "components"]);
  // Every screen links one root stylesheet instead of carrying its own copy of the CSS.
  const sheet = sharedSheet(doc);
  /** @type {Set<string>} */
  const allFamilies = new Set();
  /** @type {{ name: string, dir: string, items: { name: string, fileBase: string, width: string, height: string }[] }[]} */
  const manifest = [];
  // JSX: one builder across every screen, so a sidebar shared by several screens is one components/ file.
  const jsx = wantJsx ? jsxBuilder(doc, doc.pages.flatMap((pid) => doc.nodes[pid]?.children || []), { sheet }) : null;

  for (let pi = 0; pi < doc.pages.length; pi++) {
    const pid = doc.pages[pi];
    const page = doc.nodes[pid];
    if (!page) continue;
    const pageDir = uniqueSlug(usedPageDirs, page.name, `page-${pi + 1}`);
    entries.push({ name: `${pageDir}/` });
    /** @type {Set<string>} */
    const usedFiles = new Set();
    /** @type {{ name: string, fileBase: string, width: string, height: string }[]} */
    const items = [];

    for (let ai = 0; ai < page.children.length; ai++) {
      const abId = page.children[ai];
      const ab = doc.nodes[abId];
      if (!ab) continue;
      usedFonts([abId], doc).forEach((f) => allFamilies.add(f));
      const slug = uniqueSlug(usedFiles, ab.name, `screen-${ai + 1}`);
      if (wantHtml) {
        const body = toHtml(abId, { doc, sheet });
        const html = `<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n<meta name="viewport" content="width=device-width, initial-scale=1">\n<title>${escHtml(ab.name)} · ${escHtml(doc.name)}</title>\n<link rel="stylesheet" href="../tokens.css">\n<link rel="stylesheet" href="../components.css">\n</head>\n<body>\n${body}</body>\n</html>\n`;
        entries.push({ name: `${pageDir}/${slug}.html`, data: html });
      }
      if (jsx) {
        const { code, deps: screenDeps } = jsx.screen(abId);
        const imports = [...screenDeps].map((c) => `import { ${c.name} } from "../components/${c.name}.jsx";\n`).join("");
        entries.push({ name: `${pageDir}/${slug}.jsx`, data: `import "../tokens.css";\nimport "../components.css";\n${imports}\n${code}\n` });
      }
      items.push({ name: ab.name, fileBase: `${pageDir}/${slug}`, width: ab.styles.width || "auto", height: ab.styles.height || "auto" });
    }
    manifest.push({ name: page.name, dir: pageDir, items });
  }

  if (jsx && jsx.components().length) {
    entries.push({ name: "components/" });
    for (const c of jsx.components()) {
      const imports = [...c.deps].map((d) => `import { ${d.name} } from "./${d.name}.jsx";\n`).join("");
      entries.push({ name: `components/${c.name}.jsx`, data: `${imports}${imports ? "\n" : ""}${jsx.component(c, true)}\n` });
    }
  }

  const fontCss = allFamilies.size ? deps.getFonts().css({ families: [...allFamilies], filesBase: "fonts" }) : "";
  entries.push({ name: "tokens.css", data: sheet.tokensCss(fontCss) });
  entries.push({ name: "components.css", data: sheet.componentsCss() });
  // The same tokens as tokens.css, in the W3C Design Tokens format, for design tools and token pipelines.
  entries.push({ name: "tokens.json", data: `${JSON.stringify(exportDesignTokens(doc), null, 2)}\n` });
  const sprite = iconSprite(doc);
  if (sprite) entries.push({ name: "icons.svg", data: sprite });

  // Bundle uploaded font files used anywhere in the project so exported HTML works offline.
  const fontFiles = allFamilies.size ? deps.getFonts().uploadedFor([...allFamilies]) : [];
  if (fontFiles.length) {
    entries.push({ name: "fonts/" });
    for (const f of fontFiles) {
      try { entries.push({ name: `fonts/${f.file}`, data: await fs.readFile(f.path) }); } catch {}
    }
  }

  // Root index listing every page folder and individual exported file.
  const indexSections = manifest.map((pg) => `  <section>
    <h2>${escHtml(pg.name)} <small>/${escHtml(pg.dir)}/</small></h2>
    ${pg.items.length ? `<ul>\n${pg.items.map((it) => `      <li>${wantHtml ? `<a href="${escHtml(it.fileBase)}.html">${escHtml(it.name)}</a>` : `<strong>${escHtml(it.name)}</strong>`}${wantJsx ? ` <a class="jsx" href="${escHtml(it.fileBase)}.jsx">JSX</a>` : ""} <span>${escHtml(it.width)} × ${escHtml(it.height)}</span></li>`).join("\n")}\n    </ul>` : '<p class="empty">No artboards on this page.</p>'}
  </section>`).join("\n");
  entries.unshift({
    name: "index.html",
    data: `<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n<title>${escHtml(doc.name)} — Export</title>\n<style>body{font:14px/1.5 system-ui,sans-serif;max-width:860px;margin:40px auto;padding:0 20px;color:#1d1d1f;background:#fff}h1{margin:0 0 6px;font-size:24px}h2{margin:28px 0 10px;font-size:16px;border-bottom:1px solid #ebebea;padding-bottom:6px}h2 small{color:#8a8a87;font-weight:400;font-family:ui-monospace,monospace;font-size:12px}ul{list-style:none;padding:0;margin:0;display:grid;gap:6px}li{display:flex;align-items:center;gap:10px;padding:8px 12px;border:1px solid #ebebea;border-radius:8px}a{color:#2f5bd3;text-decoration:none;font-weight:500}a:hover{text-decoration:underline}a.jsx{font-family:ui-monospace,monospace;font-size:12px;background:#f4f4f2;padding:2px 6px;border-radius:4px}li span{margin-left:auto;color:#8a8a87;font-family:ui-monospace,monospace;font-size:12px}.empty{color:#8a8a87}</style>\n</head>\n<body>\n<h1>${escHtml(doc.name)}</h1>\n<p style="color:#8a8a87;margin:0">${manifest.length} page${manifest.length === 1 ? "" : "s"} exported</p>\n${indexSections}\n</body>\n</html>\n`,
  });

  return { fileName: `${slugName(doc.name, "project")}.zip`, buffer: buildZip(entries) };
}
