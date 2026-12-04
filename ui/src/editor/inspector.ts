// Inspector (right panel, Design tab): the models its Svelte components render (../components/inspector)
// and what their fields and buttons do: Inspector.svelte and RightHead.svelte pass their events to the functions
// below (inspectorChange, inspectorKeydown, inspectorAction, …).
import { store } from "../lib/storage.ts";
import { WeftRootCss } from "../lib/root-css.ts";
import { isDesktop, publicOrigin } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { $, errMsg, api, once, elOf, inspector, inspectorFoot, num, patch, patchStyles, px, setSmartGuides, toast } from "./core.ts";
import { alignContextModel, alignScopeEffective, runAlignAction, wrapSelectionInFlex } from "./guides.ts";
import type { AlignAction } from "./align.ts";
import { classUsage, definedClassList, effectiveClassStyles, rootOf, setViewportOverride } from "./render.ts";
import { duplicateSelected, removeSelected } from "./selection.ts";
import { zoomCmd } from "./view.ts";
import { fontStack, uploadFonts } from "./fonts.ts";
import { pickAndAddImages, promptAndAddImageFromUrl, promptAndFetchImageToAsset, replaceImageFromFile } from "./imageAdd.ts";
import { confirmAction, promptText } from "./modals.ts";
import { openNewComment } from "./comments.ts";
import type { Layer } from "../lib/types.ts";


// The inspector's fields are rendered by ui/src/components/inspector/*.svelte (same data-* attributes as before);
// the listeners below still apply what is typed or clicked.
export const hex6 = (v: unknown) => {
  const s = String(v || "").trim();
  if (/^#[0-9a-f]{6}$/i.test(s)) return s;
  if (/^#[0-9a-f]{8}$/i.test(s)) return s.slice(0, 7);
  if (/^#[0-9a-f]{3}$/i.test(s)) return `#${[...s.slice(1)].map((c) => c + c).join("")}`;
  const m = /^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/i.exec(s);
  if (m) return "#" + [m[1], m[2], m[3]].map((x) => Math.max(0, Math.min(255, Number(x))).toString(16).padStart(2, "0")).join("");
  return "#ffffff";
};
// The header above the inspector is ui/src/components/RightHead.svelte; this is the data it shows. Its buttons
// (data-action) are handled by the #right click listener below.
export function rightHeadModel() {
  const S = ed.S;
  if (!S) return null;
  if (ed.multi.length) return { kind: "multi", name: `${ed.multi.length} layers`, agent: false };
  const n = ed.sel && S.nodes[ed.sel];
  if (n) return { kind: n.parentId === S.rootId ? "artboard" : "layer", name: n.name, pill: n.parentId === S.rootId ? "AB" : n.tag.toUpperCase(), agent: ed.agentNodes.some((a) => a.id === n.id) };
  const root = S.nodes[S.rootId];
  let layers = 0;
  const count = (id: string) => { layers += 1; (S.nodes[id]?.children || []).forEach(count); };
  root.children.forEach(count);
  return { kind: "page", name: root.name, artboards: root.children.length, layers };
}
export function renderRightHead() {
  window.weft.events.dispatchEvent(new Event("right-head"));
}

// Placement stays on the layer; everything else can become a shared class.
const PLACEMENT = new Set(["position", "left", "top", "right", "bottom", "zIndex"]);
export const classableStyles = (n: Layer) => Object.fromEntries(Object.entries(n.styles || {}).filter(([k]) => !PLACEMENT.has(k)));

async function applyRootCssText(css: string) {
  // Classes missing from the new text are removed from their layers too; say so before doing it.
  let kept;
  try { kept = new Set(WeftRootCss.definedClasses(WeftRootCss.parse(css))); } catch (err) { return toast(errMsg(err), { ms: 6000 }); }
  const dropped = definedClassList().filter((c) => !kept.has(c) && classUsage(c));
  if (dropped.length && !(await confirmAction(`${dropped.map((c) => `.${c} (${classUsage(c)} layer${classUsage(c) === 1 ? "" : "s"})`).join(", ")} will be removed from the layers using ${dropped.length === 1 ? "it" : "them"}. Continue?`, { title: "Update root CSS?", okText: "Continue", danger: true }))) return;
  const res = await api("PATCH", "/api/root-css", { css, replace: true });
  if (!res) return;
  renderInspector(true);
  toast(res.changed.length ? `Root CSS updated · ${res.changed.length} change${res.changed.length === 1 ? "" : "s"}` : "Root CSS unchanged");
}

async function makeClassFrom(id: string) {
  const n = ed.S?.nodes[id];
  if (!n) return;
  const styles = classableStyles(n);
  if (!Object.keys(styles).length) return toast("This layer has no styles of its own to share");
  const suggested = n.name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").replace(/^(?=\d)/, "layer-") || n.tag;
  const raw = await promptText("Class name (layers can share it from Shared classes)", suggested, { okText: "Create class" });
  if (raw === null) return;
  const name = raw.trim().replace(/^\./, "");
  if (!/^[a-zA-Z][\w-]{0,63}$/.test(name)) return toast("Class names start with a letter and use letters, digits, - or _");
  if (definedClassList().includes(name)) return toast(`.${name} already exists; add it from Shared classes`);
  if (!(await api("PATCH", "/api/root-css", { classes: { [name]: styles } }))) return;
  // The class now carries the styles, so the layer drops its own copies of them.
  const cleared = Object.fromEntries(Object.keys(styles).map((k) => [k, null]));
  if (await patch(id, { classes: [...(n.classes || []), name], styles: cleared })) toast(`Created .${name}; add it to other layers to share these styles`);
}

export function renderInspector(force = false) {
  if (!ed.S) return;
  const a = document.activeElement;
  if (!force && a && inspector.contains(a) && a.matches("input:not([type=checkbox]):not([type=color]), textarea, select")) { ed.inspectorDirty = true; return; }
  ed.inspectorDirty = false;
  renderRightHead();
  // Copy actions live in the context bar and the Export menu; the footer stays empty.
  inspectorFoot.hidden = true;
  inspectorFoot.innerHTML = "";
  window.weft.events.dispatchEvent(new CustomEvent("inspector", { detail: { force } }));
}

// What the inspector components show (see ui/src/components/inspector/Inspector.svelte).
export type InspectorModel = NonNullable<ReturnType<typeof inspectorModel>>;
/** Several layers selected (MultiPanel). */
export type MultiModel = Extract<InspectorModel, { multi: object }>;
/** One layer selected (NodePanel, with `node` set) or none (PagePanel). */
export type SingleModel = Exclude<InspectorModel, MultiModel>;
export function inspectorModel() {
  const S = ed.S;
  if (!S) return null;
  if (ed.multi.length) {
    // Several layers: their names and what can be done to all of them (the fields belong to one layer at a time).
    const nodes = ed.multi.map((id) => S.nodes[id]).filter(Boolean);
    const am = alignContextModel();
    return {
      multi: {
        count: nodes.length,
        names: nodes.map((n) => n.name),
        movable: nodes.filter((n) => n.styles.position === "absolute" || n.parentId === S.rootId).length,
        canAlign: am.canAlign,
        canDistribute: am.canDistribute,
        canTidy: am.canTidy,
        canWrapFlex: am.canWrapFlex,
        scope: alignScopeEffective(),
        smartGuides: ed.smartGuides,
      },
    };
  }
  const n = ed.sel ? S.nodes[ed.sel] : null;
  const artboard = Boolean(n && n.parentId === S.rootId);
  return {
    node: n || null,
    artboard,
    canAlign: Boolean(n && !artboard && n.styles.position === "absolute"),
    smartGuides: ed.smartGuides,
    page: S.nodes[S.rootId],
    cssJsonOpen: ed.cssJsonOpen,
    fontLib: ed.fontLib,
    rootCss: rootOf(),
    definedClasses: definedClassList(),
    viewportOverride: n ? (ed.viewportOverrides[n.id] || null) : null,
    mcpUrl: `${publicOrigin()}/mcp`,
  };
}

function parseVal(raw: string, kind?: string | undefined) {
  const t = raw.trim();
  if (t === "") return null;
  if (kind === "percent") return Math.max(0, Math.min(100, num(t, 100))) / 100;
  if (kind === "font") return fontStack(t);
  if (/^-?\d+(\.\d+)?$/.test(t)) return Number(t);
  const sum = arithmetic(t);
  return sum ?? t;
}

// Simple sums typed into a number field, like Figma's: "120 + 40", "300/2", "(16 + 8) * 2". Plain numbers, + - * /
// and brackets only; anything else (units, var(), words) is left to CSS. Returns null when it isn't such a sum.
function arithmetic(text: string): number | null {
  if (!/^[\d.\s+\-*/()]+$/.test(text) || !/\d\s*[+\-*/]\s*[\d(]/.test(text)) return null;
  const tokens = text.match(/\d+(?:\.\d+)?|\.\d+|[+\-*/()]/g) || [];
  let i = 0;
  const peek = () => tokens[i];
  const factor = (): number => {
    const tok = tokens[i++];
    if (tok === "-") return -factor();
    if (tok === "+") return factor();
    if (tok === "(") { const v = expr(); if (tokens[i++] !== ")") throw new Error("bracket"); return v; }
    const n = Number(tok);
    if (tok === undefined || Number.isNaN(n)) throw new Error("number");
    return n;
  };
  const term = (): number => { let v = factor(); while (peek() === "*" || peek() === "/") v = tokens[i++] === "*" ? v * factor() : v / factor(); return v; };
  const expr = (): number => { let v = term(); while (peek() === "+" || peek() === "-") v = tokens[i++] === "+" ? v + term() : v - term(); return v; };
  try {
    const v = expr();
    return i === tokens.length && Number.isFinite(v) ? Math.round(v * 100) / 100 : null;
  } catch {
    return null;
  }
}

// Whether the browser accepts a value for a style key. A value CSS rejects (a word in a size field, a negative width,
// "notacolor" as a fill) would be stored but ignored on the canvas, so the layer would quietly change instead.
// Numbers are accepted when either the bare number or the number in px is valid (opacity 0.5, width 120).
function validStyleValue(key: string, value: unknown) {
  if (value == null || typeof CSS === "undefined" || !CSS.supports) return true;
  const prop = key.replace(/[A-Z]/g, (m) => `-${m.toLowerCase()}`);
  if (!CSS.supports(prop, "initial")) return true; // not a property this browser knows: leave it to the server's checks
  return typeof value === "number" ? CSS.supports(prop, String(value)) || CSS.supports(prop, `${value}px`) : CSS.supports(prop, String(value));
}
// Escape leaves a field without saving: blurring it would fire "change", so that one change is ignored.
let cancellingField: Element | null = null;
const STEP_KEYS = new Set(["left", "top", "width", "height", "fontSize", "borderRadius", "gap", "padding", "opacity"]);
// Properties that can't be negative: arrow-stepping stops at 0, and a typed negative number is refused.
const NON_NEGATIVE = new Set(["width", "height", "minWidth", "minHeight", "maxWidth", "maxHeight", "fontSize", "borderRadius",
  "borderTopLeftRadius", "borderTopRightRadius", "borderBottomLeftRadius", "borderBottomRightRadius", "gap", "rowGap", "columnGap",
  "padding", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft", "borderWidth", "lineHeight", "opacity"]);

// Which layer (and page, and project) a field belongs to, recorded when it gets focus. A field is committed on
// blur, which comes after the click that selected another layer (or the shortcut that switched page or
// project), so reading ed.sel at that point would write the half-typed value into the wrong layer.
type FieldOwner = { id: string | null, root: string | undefined, project: string | undefined, initial: string };
const fieldOwner = new WeakMap<EventTarget, FieldOwner>();
export function inspectorFocusin(e: FocusEvent) {
  const t = e.target as HTMLInputElement | null;
  if (!t) return;
  fieldOwner.set(t, { id: ed.sel, root: ed.S?.rootId, project: ed.S?.id, initial: t.value ?? "" });
}

// Preview: the screen (artboard) a layer belongs to, opened as a live page in its own browser tab.
export function screenOf(id: string) {
  const S = ed.S;
  if (!S) return null;
  let n = S.nodes[id];
  while (n && n.parentId && !S.pages.includes(n.parentId)) n = S.nodes[n.parentId];
  return n?.parentId && S.pages.includes(n.parentId) ? n.id : null;
}
export function openPreview(id: string) {
  const S = ed.S;
  const ab = screenOf(id);
  if (!ab || !S) return toast("Select a screen to preview");
  if (isDesktop() && window.runtime?.BrowserOpenURL) {
    window.runtime.BrowserOpenURL(`${publicOrigin()}/preview/${encodeURIComponent(ab)}`);
    return toast(`Previewing ${S.nodes[ab].name} in your browser`);
  }
  const w = window.open(`/preview/${encodeURIComponent(ab)}`, "_blank");
  if (!w) return toast("The browser blocked the preview tab; allow pop-ups for weft and try again", { ms: 5000 });
  w.opener = null; // the preview never needs to reach back into the editor
  toast(`Previewing ${S.nodes[ab].name} in a new tab`);
}

// One flex toggle for the context bar, inspector and Shift+A: removing flex clears every flex-only property.
const UNFLEX = { display: null, flexDirection: null, justifyContent: null, alignItems: null, gap: null, flexWrap: null };
export function toggleFlex(id: string) {
  const n = ed.S?.nodes[id];
  if (!n) return;
  const st = n.styles;
  const cls = effectiveClassStyles(n);
  const effDisplay = st.display ?? cls.display;
  const isFlex = effDisplay === "flex" || effDisplay === "inline-flex";
  if (isFlex) {
    const clsFlex = cls.display === "flex" || cls.display === "inline-flex";
    return patchStyles(id, clsFlex ? { ...UNFLEX, display: "block" } : UNFLEX);
  }
  return patchStyles(id, { display: "flex", flexDirection: st.flexDirection || cls.flexDirection || "column", gap: st.gap ?? cls.gap ?? 8 });
}

export async function copyText(text: string, msg: string) {
  if (isDesktop() && window.runtime?.ClipboardSetText) {
    try {
      if (await window.runtime.ClipboardSetText(text)) return toast(msg);
    } catch {
      // Fall through to browser clipboard APIs.
    }
  }
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const ta = Object.assign(document.createElement("textarea"), { value: text });
    document.body.append(ta); ta.select(); document.execCommand("copy"); ta.remove();
  }
  toast(msg);
}

export async function copyExport(format: string, nodeId: string | null) {
  const q = new URLSearchParams({ format });
  if (nodeId) q.set("nodeId", nodeId);
  const code = await api("GET", `/api/export?${q}`);
  if (typeof code === "string") copyText(code, format === "jsx" ? "Copied JSX" : "Copied HTML + CSS");
}

export const downloadZip = once(downloadZipNow);
async function downloadZipNow(projectId = ed.S?.id, format = "html") {
  if (!projectId) return;
  if (isDesktop() && window.go?.main?.DesktopApp?.SaveZipExport) {
    try {
      const savedPath = await window.go.main.DesktopApp.SaveZipExport(projectId, format);
      if (savedPath) toast(`Saved ${savedPath.split(/[\\/]/).pop() || "export.zip"}`);
      return;
    } catch (err) {
      return toast(errMsg(err));
    }
  }
  const q = new URLSearchParams({ projectId, format });
  try {
    const res = await fetch(`/api/export/zip?${q}`);
    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      throw new Error(data.error || res.statusText);
    }
    const blob = await res.blob();
    const cd = res.headers.get("content-disposition") || "";
    const m = cd.match(/filename="([^"]+)"/);
    const fileName = m ? m[1] : "project.zip";
    const url = URL.createObjectURL(blob);
    const a = Object.assign(document.createElement("a"), { href: url, download: fileName });
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    toast(`Exported ${fileName}`);
  } catch (err) {
    toast(errMsg(err));
  }
}

// Typing in a color picker previews the color on its swatch and in the text field next to it.
export function inspectorInput(e: Event) {
  const t = (e.target as HTMLInputElement);
  if (t.matches('.swatch input[type="color"]')) {
    const sw = (t.closest(".swatch") as HTMLElement | null);
    const txt = ((t.closest(".fld")?.querySelector('input:not([type="color"])') ?? null) as HTMLInputElement | null);
    if (sw) { sw.classList.remove("empty"); sw.style.background = t.value; }
    if (txt) txt.value = t.value;
  }
}

// A field was committed (Enter, blur, a select or checkbox change): save it to the selected layer or the page.
export function inspectorChange(e: Event) {
  const t = (e.target as HTMLInputElement);
  if (t === cancellingField) return;
  if (t.id === "font-file") return uploadFonts([...(t.files || [])]);
  if (t.id === "img-file") {
    if (!ed.sel) return;
    const file = t.files?.[0];
    t.value = ""; // allow picking the same file again
    return replaceImageFromFile(ed.sel, file);
  }
  if (t.id === "google-family") return;
  if (t.id === "css-json") return;
  const S = ed.S;
  if (!S) return;
  if (t.dataset.ui === "smart-guides") { setSmartGuides(t.checked); toast(t.checked ? "Smart guides on" : "Smart guides off"); return; }
  // Commit to the layer / page the field was showing when it got focus, never to whatever is selected now.
  const owner = fieldOwner.get(t);
  if (owner && owner.project !== S.id) return; // the project changed under the field: drop the edit
  if (t.dataset.page) {
    const root = owner?.root ?? S.rootId;
    return S.nodes[root] ? patchStyles(root, { backgroundColor: t.value || null }) : undefined;
  }
  if (t.id === "root-css") return;
  const sel = owner ? owner.id : ed.sel;
  if (!sel || !S.nodes[sel]) return;
  if (t.dataset.classAdd !== undefined) {
    const have = S.nodes[sel].classes || [];
    const add = [...new Set(t.value.split(/\s+/).map((c) => c.replace(/^\./, "")).filter((c) => c && !have.includes(c)))];
    t.value = "";
    if (add.length) patch(sel, { classes: [...have, ...add] });
    return;
  }
  if (t.dataset.style) {
    const key = t.dataset.style;
    let value = t.type === "checkbox" ? (t.checked ? t.value : null) : parseVal(t.value, t.dataset.kind);
    if (key === "lineHeight" && typeof value === "number" && value >= 4) value = `${value}px`;
    // Bare numbers in a multi-value field ("8 16" padding, "1 solid red" border) mean px, when that's what makes it valid.
    // Only space-separated ones: numbers inside rgba(…) or calc(…) are left alone.
    if (typeof value === "string" && !validStyleValue(key, value)) {
      const withPx = value.replace(/(^|\s)(-?\d*\.?\d+)(?=$|\s)/g, (m, pre, n) => (Number(n) === 0 ? m : `${pre}${n}px`));
      if (withPx !== value && validStyleValue(key, withPx)) value = withPx;
    }
    if (t.type !== "checkbox" && !validStyleValue(key, value)) {
      // Short labels (W, H, X, Y) and swatch-only fields name the CSS property instead: "isn't a valid width value".
      const shown = t.closest(".fld")?.querySelector("span:not(.swatch)")?.textContent?.trim() || "";
      const label = shown.length > 2 ? shown : key.replace(/[A-Z]/g, (m) => ` ${m.toLowerCase()}`);
      toast(`“${t.value.trim()}” isn't a valid ${label.toLowerCase()} value`, { ms: 3000 });
      t.value = px(S.nodes[sel]?.styles[key]); // put the real value back in the field
      return;
    }
    if (NON_NEGATIVE.has(key) && typeof value === "number" && value < 0) {
      toast(`${key.replace(/[A-Z]/g, (m) => ` ${m.toLowerCase()}`)} can't be negative`, { ms: 3000 });
      t.value = px(S.nodes[sel]?.styles[key]);
      return;
    }
    const styles: Record<string, unknown> = { [key]: value };
    if (key === "position" && value === "absolute") Object.assign(styles, positionInParent(sel));
    if (key === "position" && value !== "absolute") Object.assign(styles, { left: null, top: null });
    patchStyles(sel, styles);
  } else if (t.dataset.field) {
    patch(sel, { [t.dataset.field]: t.value });
  } else if (t.dataset.attr) {
    patch(sel, { attrs: { [t.dataset.attr]: t.value || null } });
  }
}

// Where a layer sits inside its parent layer's padding box, in canvas pixels: what left/top must be once it
// becomes position: absolute. (offsetLeft/offsetTop are relative to the nearest *positioned* ancestor, which
// isn't the parent when the parent is static, so the layer used to jump.)
function positionInParent(id: string): { left?: number, top?: number } {
  const pid = ed.S?.nodes[id]?.parentId;
  const el = elOf(id), parentEl = pid ? elOf(pid) : null;
  if (!el || !parentEl) return {};
  const r = el.getBoundingClientRect(), pr = parentEl.getBoundingClientRect(), z = ed.view.z || 1;
  return { left: Math.round((r.left - pr.left) / z - parentEl.clientLeft), top: Math.round((r.top - pr.top) / z - parentEl.clientTop) };
}

// Field keys: Ctrl/Cmd+Enter applies CSS, arrows step numbers (Shift = 10), Enter commits, Escape cancels.
export function inspectorKeydown(e: KeyboardEvent) {
  const t = (e.target as HTMLInputElement);
  if (e.key === "Enter" && t.id === "css-json" && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    (inspector.querySelector('[data-action="apply-css"]') as HTMLElement | null)?.click();
    return;
  }
  if (e.key === "Enter" && t.id === "root-css" && (e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    (inspector.querySelector('[data-action="apply-root-css"]') as HTMLElement | null)?.click();
    return;
  }
  if ((e.key === "ArrowUp" || e.key === "ArrowDown") && t.matches("input[data-style]") && t.dataset.style && STEP_KEYS.has(t.dataset.style)) {
    const raw = t.value.trim();
    if (/^-?\d+(\.\d+)?$/.test(raw)) {
      e.preventDefault();
      const step = (e.key === "ArrowUp" ? 1 : -1) * (e.shiftKey ? 10 : 1);
      const next = Math.round((Number(raw) + step) * 100) / 100;
      const floor = NON_NEGATIVE.has(t.dataset.style) || t.dataset.kind === "percent" ? 0 : -Infinity;
      t.value = String(t.dataset.kind === "percent" ? Math.max(0, Math.min(100, next)) : Math.max(floor, next));
      t.dispatchEvent(new Event("change", { bubbles: true }));
    }
    return;
  }
  if (e.key === "Enter" && t.id === "google-family") {
    e.preventDefault();
    ($("#right").querySelector('[data-action="add-google"]') as HTMLElement | null)?.click();
    return;
  }
  if (e.key === "Enter" && (e.isComposing || e.keyCode === 229)) return; // Enter confirms an IME candidate, not the field
  if (e.key === "Enter" && t.matches("input")) t.blur();
  // Escape in a text area (CSS JSON, page CSS) with unsaved changes asks before throwing them away.
  if (e.key === "Escape" && t.matches("textarea") && t.value !== (fieldOwner.get(t)?.initial ?? t.value)) {
    e.preventDefault();
    e.stopPropagation();
    void confirmAction("Discard your changes to this CSS?", { title: "Discard changes?", okText: "Discard", danger: true }).then((ok) => {
      if (!ok) return t.focus();
      cancellingField = t;
      t.blur();
      cancellingField = null;
      renderInspector(true);
    });
    return;
  }
  if (e.key === "Escape" && t.matches("input, textarea")) {
    cancellingField = t;
    t.blur();
    cancellingField = null;
    renderInspector(true); // fresh fields show the saved values again
  }
}

// Updates held back while a field had focus are shown once focus leaves the inspector.
export function inspectorFocusout() {
  setTimeout(() => {
    if (ed.inspectorDirty && !inspector.contains(document.activeElement)) renderInspector(true);
  });
}

// Buttons in the inspector and its header (data-action, plus their other data-* values).
export async function inspectorAction(b: HTMLElement) {
  const act = b.dataset.action;
  if (act === "copy") return copyExport(b.dataset.format || "html", ed.sel);
  if (act === "export-zip") return downloadZip(ed.S?.id, b.dataset.format || "html");
  if (act === "copy-mcp") return copyText(document.querySelector("#mcp-cmd")?.textContent ?? "", "Copied MCP command");
  if (act === "page-bg") return ed.S ? patchStyles(ed.S.rootId, { backgroundColor: b.dataset.bg }) : undefined;
  if (act === "toggle-css-json") { ed.cssJsonOpen = !ed.cssJsonOpen; return renderInspector(true); }
  if (act === "remove-font") {
    const f = ed.fontLib.find((x) => x.id === b.dataset.id);
    if (f && (await confirmAction(`Remove ${f.family} from the font library? Layers using it fall back to their fallback fonts.`, { title: `Remove ${f.family}?`, okText: "Remove", danger: true }))) await api("DELETE", `/api/fonts/${encodeURIComponent(f.id)}`);
    return;
  }
  if (act === "apply-root-css") {
    const rootCssEl = (document.querySelector("#root-css") as HTMLTextAreaElement | null);
    return applyRootCssText(rootCssEl?.value ?? "");
  }
  if (act === "add-google") {
    const family = (document.querySelector("#google-family") as HTMLInputElement | null)?.value.trim() ?? "";
    if (!family) return toast("Type a Google Fonts family name");
    const added = await api("POST", "/api/fonts/google", { family });
    if (added) toast(added.warning || `Added ${family}`);
    return;
  }
  if (act === "add-image-url") { return promptAndAddImageFromUrl(); }
  if (act === "add-image-file") { return pickAndAddImages(); }
  if (act === "toggle-smart-guides") { setSmartGuides(!ed.smartGuides); toast(ed.smartGuides ? "Smart guides on" : "Smart guides off"); return; }
  if (act === "align-scope") {
    const next = b.dataset.scope === "parent" ? "parent" : "selection";
    ed.alignScope = next;
    store.set("weft:align-scope", next);
    return renderInspector(true);
  }
  const S = ed.S;
  if (!S) return;
  if (act === "align-op" && b.dataset.op) return runAlignAction(b.dataset.op as AlignAction);
  if (act === "wrap-flex") return wrapSelectionInFlex();
  if (!ed.sel) return;
  if (act === "fetch-image-url") { return promptAndFetchImageToAsset(ed.sel); }
  if (act === "zoom-sel") return zoomCmd("selection");
  if (act === "preview") return openPreview(ed.sel);
  if (act === "preview-vp") {
    const w = b.dataset.w ? Number(b.dataset.w) : null;
    return setViewportOverride(ed.sel, w && ed.viewportOverrides[ed.sel] !== w ? w : null);
  }
  if (act === "preset-size") {
    const styles: Record<string, unknown> = { height: b.dataset.h === "fit-content" ? "fit-content" : Number(b.dataset.h) };
    if (b.dataset.w) styles.width = Number(b.dataset.w);
    return patchStyles(ed.sel, styles);
  }
  if (act === "remove-class") return patch(ed.sel, { classes: (S.nodes[ed.sel].classes || []).filter((c) => c !== b.dataset.class) });
  if (act === "make-class") return makeClassFrom(ed.sel);
  if (act === "delete") return removeSelected();
  if (act === "duplicate") return duplicateSelected();
  if (act === "flex" || act === "unflex") return toggleFlex(ed.sel);
  if (act === "dir") return patchStyles(ed.sel, { flexDirection: b.dataset.dir });
  if (act === "align") return patchStyles(ed.sel, { justifyContent: b.dataset.j, alignItems: b.dataset.a });
  if (act === "textAlign") {
    const curCls = effectiveClassStyles(S.nodes[ed.sel]).textAlign;
    return patchStyles(ed.sel, { textAlign: b.dataset.v === "left" && (!curCls || curCls === "left") ? null : b.dataset.v });
  }
  if (act === "clear" && b.dataset.key) return patchStyles(ed.sel, { [b.dataset.key]: null });
  if (act === "apply-css") {
    const cssEl = (document.querySelector("#css-json") as HTMLTextAreaElement | null);
    if (!cssEl) return;
    let styles;
    try { styles = JSON.parse(cssEl.value); } catch (err) { return toast(`Invalid JSON: ${errMsg(err)}`); }
    if (!styles || typeof styles !== "object" || Array.isArray(styles)) return toast("CSS must be a JSON object");
    if (await patch(ed.sel, { styles, replaceStyles: true })) toast("CSS applied");
  }
}

// The context bar's buttons (../components/canvas/ContextBar.svelte), on the selected layer.
export function ctxAction(act: string) {
  if (!ed.sel && !ed.multi.length) return;
  if (act === "wrap-flex") return wrapSelectionInFlex();
  if (act === "align-left") return runAlignAction("left");
  if (act === "align-center") return runAlignAction("center");
  if (act === "align-right") return runAlignAction("right");
  if (act === "align-top") return runAlignAction("top");
  if (act === "align-middle") return runAlignAction("middle");
  if (act === "align-bottom") return runAlignAction("bottom");
  if (act === "distribute-h") return runAlignAction("distribute-h");
  if (act === "distribute-v") return runAlignAction("distribute-v");
  if (act === "tidy") return runAlignAction("tidy");
  if (act === "duplicate") return duplicateSelected();
  if (!ed.sel) return;
  if (act === "copy") return copyExport("html", ed.sel);
  if (act === "preview") return openPreview(ed.sel);
  if (act === "flex") return toggleFlex(ed.sel);
  if (act === "comment") return openNewComment(ed.sel);
}

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  // The context bar is placed over the canvas; a press on it must not reach the canvas or close menus.
  $("#ctx-bar").addEventListener("pointerdown", (e) => e.stopPropagation());
}
