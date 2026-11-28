// W3C Design Tokens (DTCG) export/import and expanded Design System Linter helpers.
import { HttpError, VAR_NAME_RE, varsIn } from "./model.ts";
import { CSS_PROPERTIES } from "../shared/css-properties.ts";
import type { Doc } from "./types.ts";

/** A DTCG token tree: groups of groups, with tokens ({ $value, $type }) at the leaves. */
export type Category = "color" | "spacing" | "radius" | "fontSize" | "fontFamily";
export type TokenTree = { [key: string]: TokenTree | any };

// Closest real CSS property to a misspelt one ("colour" → "color"), or null.
function closestProperty(key: string): string | null {
  const k = key.toLowerCase();
  let best: string | null = null;
  let bestD = 3;
  for (const name of CSS_PROPERTIES) {
    const n = name.toLowerCase();
    if (Math.abs(n.length - k.length) >= bestD) continue;
    const d = Array.from({ length: k.length + 1 }, (_, i) => [i, ...Array(n.length).fill(0)]);
    for (let j = 1; j <= n.length; j++) d[0][j] = j;
    for (let i = 1; i <= k.length; i++) for (let j = 1; j <= n.length; j++) d[i][j] = Math.min(d[i - 1][j] + 1, d[i][j - 1] + 1, d[i - 1][j - 1] + (k[i - 1] === n[j - 1] ? 0 : 1));
    if (d[k.length][n.length] < bestD) { bestD = d[k.length][n.length]; best = name; }
  }
  return best;
}

const COLOR_VAR_RE = /^--(color|bg|fg|surface|text|border|brand|accent|muted|danger|success|warning|info|ink|fill|stroke)(-|$)/i;
const SPACE_VAR_RE = /^--(space|spacing|gap|pad|padding|margin|inset)(-|$)/i;
const RADIUS_VAR_RE = /^--(radius|radii|rounded|corner)(-|$)/i;
const FONT_SIZE_VAR_RE = /^--(font-size|fs|text-size|type-size)(-|$)|^--text-(xs|sm|base|md|lg|xl|\d+xl)(-|$)/i;
const FONT_FAMILY_VAR_RE = /^--(font-family|font-sans|font-mono|font-serif|font-display|font-ui|ff)(-|$)/i;
const DURATION_RE = /^-?\d+(?:\.\d+)?(ms|s)$/i;
const DIMENSION_RE = /^-?\d+(?:\.\d+)?(px|rem|em|%|vw|vh|vmin|vmax|ch|ex|pt)$/i;
const COLOR_VAL_RE = /^(#[0-9a-f]{3,8}|(rgb|rgba|hsl|hsla|oklch|oklab|lch|lab|color)\([^)]+\))$/i;
const ZERO_OR_KEYWORD_RE = /^(0(?:px|rem|em|%)?|auto|none|inherit|initial|unset|revert|normal|transparent|currentcolor|100%|fit-content|max-content|min-content)$/i;

const SPACE_PROPS = new Set([
  "padding", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft",
  "margin", "marginTop", "marginRight", "marginBottom", "marginLeft",
  "gap", "rowGap", "columnGap",
]);
const RADIUS_PROPS = new Set([
  "borderRadius", "borderTopLeftRadius", "borderTopRightRadius",
  "borderBottomLeftRadius", "borderBottomRightRadius",
]);
const FONT_SIZE_PROPS = new Set(["fontSize"]);
const FONT_FAMILY_PROPS = new Set(["fontFamily"]);
const COLOR_PROPS = new Set([
  "color", "backgroundColor", "background", "borderColor",
  "borderTopColor", "borderRightColor", "borderBottomColor", "borderLeftColor",
  "outlineColor", "fill", "stroke",
]);

function cleanValueStr(v: unknown) {
  return String(v ?? "").trim();
}

export function normalizeCssColor(val: unknown): string | null {
  const s = cleanValueStr(val).toLowerCase();
  if (!s) return null;
  if (/^#[0-9a-f]{3}$/.test(s)) {
    return `#${s[1]}${s[1]}${s[2]}${s[2]}${s[3]}${s[3]}`;
  }
  if (/^#[0-9a-f]{4}$/.test(s)) {
    return `#${s[1]}${s[1]}${s[2]}${s[2]}${s[3]}${s[3]}${s[4]}${s[4]}`;
  }
  if (/^#[0-9a-f]{6}$/.test(s)) return s;
  if (/^#[0-9a-f]{8}$/.test(s)) return s.endsWith("ff") ? s.slice(0, 7) : s;
  const rgb = /^rgba?\(\s*(\d+)\s*[,\s]\s*(\d+)\s*[,\s]\s*(\d+)(?:\s*[,/]\s*([0-9.]+%?))?\s*\)$/.exec(s);
  if (rgb) {
    const r = Math.max(0, Math.min(255, Number(rgb[1])));
    const g = Math.max(0, Math.min(255, Number(rgb[2])));
    const b = Math.max(0, Math.min(255, Number(rgb[3])));
    const hex = `#${[r, g, b].map((n) => n.toString(16).padStart(2, "0")).join("")}`;
    if (rgb[4] === undefined) return hex;
    const alpha = rgb[4].endsWith("%") ? parseFloat(rgb[4]) / 100 : parseFloat(rgb[4]);
    if (alpha >= 0.999) return hex;
    const aHex = Math.round(Math.max(0, Math.min(1, alpha)) * 255).toString(16).padStart(2, "0");
    return `${hex}${aHex}`;
  }
  return null;
}

export function normalizeDimensionPx(val: unknown): string | null {
  const s = cleanValueStr(val).toLowerCase();
  const px = /^(-?\d+(?:\.\d+)?)px$/.exec(s);
  if (px) return `${Number(px[1])}px`;
  const rem = /^(-?\d+(?:\.\d+)?)rem$/.exec(s);
  if (rem) return `${Number((Number(rem[1]) * 16).toFixed(4))}px`;
  return null;
}

function inferTokenType(name: string, value: unknown) {
  const v = cleanValueStr(value);
  if (COLOR_VAL_RE.test(v) || COLOR_VAR_RE.test(name)) return "color";
  if (FONT_FAMILY_VAR_RE.test(name)) return "fontFamily";
  if (/^--(font-weight|fw)(-|$)/i.test(name) && /^\d{3}$/.test(v)) return "fontWeight";
  if (DURATION_RE.test(v)) return "duration";
  if (DIMENSION_RE.test(v) || SPACE_VAR_RE.test(name) || RADIUS_VAR_RE.test(name) || FONT_SIZE_VAR_RE.test(name)) {
    return "dimension";
  }
  if (/^-?\d+(?:\.\d+)?$/.test(v)) return "number";
  return "string";
}

function tokenPathForVar(varName: string) {
  return varName.replace(/^--/, "").split("-").filter(Boolean);
}

/**
 * Convert `doc.rootCss.vars` into a W3C Design Tokens (DTCG) JSON object.
 * Handles group/leaf name collisions deterministically via `$root`, and converts `var(--a-b)` aliases into `{a.b}`.
 */
export function exportDesignTokens(doc: Pick<Doc, "rootCss"> | null | undefined): TokenTree {
  const vars = doc?.rootCss?.vars || {};
  const entries = Object.entries(vars);
  if (!entries.length) return {};

  const paths: Map<string, string[]> = new Map();
  for (const [k] of entries) {
    const segs = tokenPathForVar(k);
    if (segs.length) paths.set(k, segs);
  }

  // Detect any var whose path is a strict prefix of another var's path (needs `$root` leaf slot).
  const allJoined = [...paths.values()].map((s) => s.join("."));
  const rootSlotVars: Set<string> = new Set();
  for (const [k, segs] of paths) {
    const joined = segs.join(".");
    if (allJoined.some((other) => other.startsWith(`${joined}.`))) rootSlotVars.add(k);
  }

  const formatAlias = (raw: string) => {
    const m = /^var\(\s*(--[\w-]+)\s*\)$/.exec(cleanValueStr(raw));
    const refSegs = m ? paths.get(m[1]) : undefined;
    if (!m || !refSegs) return raw;
    return `{${rootSlotVars.has(m[1]) ? `${refSegs.join(".")}.$root` : refSegs.join(".")}}`;
  };

  const tree: TokenTree = {};
  for (const [varName, rawVal] of entries) {
    const segs = paths.get(varName);
    if (!segs || !segs.length) continue;
    let cur: TokenTree = tree;
    for (let i = 0; i < segs.length - 1; i++) {
      const seg = segs[i];
      if (!cur[seg] || typeof cur[seg] !== "object" || "$value" in cur[seg]) cur[seg] = {};
      cur = cur[seg];
    }
    const last = segs[segs.length - 1];
    const tokenObj = { $value: formatAlias(rawVal), $type: inferTokenType(varName, rawVal) };
    if (rootSlotVars.has(varName)) {
      if (!cur[last] || typeof cur[last] !== "object") cur[last] = {};
      cur[last].$root = tokenObj;
    } else {
      cur[last] = tokenObj;
    }
  }
  return tree;
}

function formatW3cValue(raw: any, type: string | undefined, warnings: string[], pathStr: string): string | null {
  if (typeof raw === "number") return String(raw);
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    const alias = /^\{([^{}]+)\}$/.exec(trimmed);
    if (alias) {
      const parts = alias[1].split(".").filter((p: string) => p && p !== "$root");
      if (parts.length) return `var(--${parts.join("-")})`;
    }
    // Replace inline {foo.bar} aliases inside strings too
    return trimmed.replace(/\{([a-zA-Z0-9_.-]+)\}/g, (_: string, ref: string) => {
      const parts = ref.split(".").filter((p) => p && p !== "$root");
      return parts.length ? `var(--${parts.join("-")})` : `{${ref}}`;
    });
  }
  if (Array.isArray(raw)) {
    if (type === "fontFamily") {
      return raw.map((f) => (/\s/.test(String(f)) ? `'${String(f).replace(/'/g, "")}'` : String(f))).join(", ");
    }
    if (type === "shadow" || (raw[0] && typeof raw[0] === "object" && "offsetX" in raw[0])) {
      return raw.map((s) => formatW3cValue(s, "shadow", warnings, pathStr)).filter(Boolean).join(", ");
    }
    if (type === "cubicBezier" && raw.length === 4) {
      return `cubic-bezier(${raw.join(", ")})`;
    }
    return raw.map(String).join(", ");
  }
  if (raw && typeof raw === "object") {
    if ("value" in raw && "unit" in raw) return `${raw.value}${raw.unit}`;
    if (typeof raw.hex === "string") return raw.hex;
    if (Array.isArray(raw.components)) {
      const [r, g, b] = raw.components.map((c: unknown) => Math.round(Math.max(0, Math.min(1, Number(c))) * 255));
      if (raw.alpha !== undefined && Number(raw.alpha) < 1) return `rgba(${r}, ${g}, ${b}, ${raw.alpha})`;
      return `#${[r, g, b].map((n) => n.toString(16).padStart(2, "0")).join("")}`;
    }
    if ("offsetX" in raw || "offsetY" in raw || "blur" in raw) {
      const ox = formatW3cValue(raw.offsetX ?? "0px", "dimension", warnings, pathStr);
      const oy = formatW3cValue(raw.offsetY ?? "0px", "dimension", warnings, pathStr);
      const bl = formatW3cValue(raw.blur ?? "0px", "dimension", warnings, pathStr);
      const sp = raw.spread !== undefined ? ` ${formatW3cValue(raw.spread, "dimension", warnings, pathStr)}` : "";
      const col = raw.color !== undefined ? ` ${formatW3cValue(raw.color, "color", warnings, pathStr)}` : "";
      return `${raw.inset ? "inset " : ""}${ox} ${oy} ${bl}${sp}${col}`.trim();
    }
  }
  warnings.push(`${pathStr}: unsupported token value shape`);
  return null;
}

/**
 * Parse a W3C Design Tokens (DTCG) object or JSON string into flat `--var: value` pairs.
 */
export function importDesignTokens(input: unknown): { vars: Record<string, string>, tokenCount: number, warnings: string[] } {
  let root;
  if (typeof input === "string") {
    try { root = JSON.parse(input); } catch { throw new HttpError(400, "Invalid JSON in tokens"); }
  } else {
    root = input;
  }
  if (!root || typeof root !== "object" || Array.isArray(root)) {
    throw new HttpError(400, "Design tokens must be a JSON object");
  }

  const vars: Record<string, string> = {};
  const warnings: string[] = [];
  let tokenCount = 0;

  const setVar = (segs: string[], val: string) => {
    const clean = segs.map((s) => String(s).replace(/[^a-zA-Z0-9_-]/g, "-").replace(/^-+|-+$/g, "")).filter(Boolean);
    if (!clean.length) return;
    let name = `--${clean.join("-")}`;
    if (!VAR_NAME_RE.test(name)) name = `--t-${clean.join("-")}`.slice(0, 64);
    if (!VAR_NAME_RE.test(name)) { warnings.push(`Skipped invalid token name "--${clean.join("-")}"`); return; }
    vars[name] = val;
    tokenCount += 1;
  };

  const walk = (node: any, prefix: string[], inheritedType: string | undefined): void => {
    if (!node || typeof node !== "object" || Array.isArray(node)) return;
    const type = typeof node.$type === "string" ? node.$type : (typeof node.type === "string" ? node.type : inheritedType);
    const hasVal = "$value" in node || "value" in node;
    if (hasVal) {
      const rawVal = "$value" in node ? node.$value : node.value;
      const pathStr = prefix.join(".") || "$root";
      if (type === "typography" && rawVal && typeof rawVal === "object" && !Array.isArray(rawVal)) {
        for (const [subK, subV] of Object.entries(rawVal)) {
          const kebab = subK.replace(/[A-Z]/g, (m) => `-${m.toLowerCase()}`);
          const formatted = formatW3cValue(subV, kebab === "font-family" ? "fontFamily" : "dimension", warnings, `${pathStr}.${subK}`);
          if (formatted != null) setVar([...prefix, kebab], formatted);
        }
        return;
      }
      const formatted = formatW3cValue(rawVal, type, warnings, pathStr);
      if (formatted != null) setVar(prefix, formatted);
      return;
    }

    for (const [k, child] of Object.entries(node)) {
      if (k === "$root" && child && typeof child === "object") {
        walk(child, prefix, type);
        continue;
      }
      if (k.startsWith("$")) continue;
      walk(child, [...prefix, k], type);
    }
  };

  walk(root, [], undefined);
  return { vars, tokenCount, warnings };
}

function classifyVar(varName: string, rawValue: unknown): Category | null {
  if (COLOR_VAR_RE.test(varName) || COLOR_VAL_RE.test(cleanValueStr(rawValue))) return "color";
  if (SPACE_VAR_RE.test(varName)) return "spacing";
  if (RADIUS_VAR_RE.test(varName)) return "radius";
  if (FONT_SIZE_VAR_RE.test(varName)) return "fontSize";
  if (FONT_FAMILY_VAR_RE.test(varName)) return "fontFamily";
  return null;
}

function propCategory(prop: string): Category | null {
  if (COLOR_PROPS.has(prop)) return "color";
  if (SPACE_PROPS.has(prop)) return "spacing";
  if (RADIUS_PROPS.has(prop)) return "radius";
  if (FONT_SIZE_PROPS.has(prop)) return "fontSize";
  if (FONT_FAMILY_PROPS.has(prop)) return "fontFamily";
  return null;
}

const CATEGORY_LABEL: Record<Category, string> = {
  color: "color",
  spacing: "spacing",
  radius: "radius",
  fontSize: "font-size",
  fontFamily: "font-family",
};

/**
 * Design system hints & linter for `write_html` and `update_styles`.
 * - Flags undefined `var(--missing)` (always, even with `lint: false`).
 * - When `lint` is enabled (default): exact-value matches (`k: v is the root variable --x; use var(--x)…`), and
 *   detects color/px/rem equivalence, shorthand multi-value token matches,
 *   and raw values for properties whose category has defined tokens (color, spacing, radius, fontSize, fontFamily).
 * - Suggestions stay in category: color tokens only for color values, spacing/radius/font tokens only for properties
 *   of the same category (so `fontSize: 18px` never suggests `--radius-lg`). Uncategorized variables match anything.
 */
// `props`: only check these style keys (the ones a call just set), so hints never point at styles it didn't touch.
export function analyzeDesignLint(nodeIds: string[], doc: Pick<Doc, "rootCss" | "nodes" | "pages">, { lint = true, limit = 20, props = null }: { lint?: boolean, limit?: number, props?: Iterable<string> | null } = {}): string[] {
  const only = props ? new Set(props) : null;
  const root = doc?.rootCss || { vars: {}, rules: [] };
  const vars = root.vars || {};
  const byValue: Map<string, string[]> = new Map();
  const byNormColor: Map<string, string[]> = new Map();
  const byNormPx: Map<string, string[]> = new Map();
  const byCategory: Record<Category, string[]> = { color: [], spacing: [], radius: [], fontSize: [], fontFamily: [] };

  const varCat: Record<string, Category | null> = {};
  for (const [k, rawV] of Object.entries(vars)) {
    const lower = String(rawV).toLowerCase();
    byValue.set(lower, [...(byValue.get(lower) || []), k]);
    const nc = normalizeCssColor(rawV);
    if (nc) byNormColor.set(nc, [...(byNormColor.get(nc) || []), k]);
    const np = normalizeDimensionPx(rawV);
    if (np) byNormPx.set(np, [...(byNormPx.get(np) || []), k]);
    const cat = classifyVar(k, rawV);
    varCat[k] = cat;
    if (cat) byCategory[cat].push(k);
  }
  // Keep only the variables whose category fits this property/value; null when none are left.
  const inCategory = (names: string[] | null | undefined, prop: string, value: string): string[] | null => {
    if (!names) return null;
    const isColor = !!normalizeCssColor(value);
    const pc = propCategory(prop);
    const out = names.filter((x) => {
      const c = varCat[x];
      if (!c) return true;
      if (c === "color") return isColor;
      return pc === c;
    });
    return out.length ? out : null;
  };

  // Hint text → the layers it applies to. Every hint names its layer(s) as "Name (id)", so an agent can act on it even
  // when several layers share a name; the same advice for many layers is merged into one line.
  const hints: Map<string, string[]> = new Map();
  let n: import("./types.ts").Layer;
  const add = (msg: string) => {
    const who = `${n.name} (${n.id})`;
    const list = hints.get(msg);
    if (list) { if (!list.includes(who)) list.push(who); } else hints.set(msg, [who]);
  };
  for (const id of nodeIds) {
    n = doc.nodes[id];
    if (!n) continue;
    for (const [k, rawVal] of Object.entries(n.styles || {})) {
      if (only && !only.has(k)) continue;
      if (doc.pages.includes(n.parentId ?? "") && (k === "left" || k === "top" || k === "position")) continue;
      // The white fill every new artboard gets by default isn't the author's choice; don't nag about it.
      if (doc.pages.includes(n.parentId ?? "") && k === "backgroundColor" && String(rawVal).toLowerCase() === "#ffffff") continue;
      const v = String(rawVal);

      // 0. Not a CSS property at all: the browser ignores it, so the style silently does nothing.
      if (!CSS_PROPERTIES.has(k)) {
        const near = closestProperty(k);
        add(`${k} isn't a CSS property, so it has no effect${near ? ` (did you mean ${near}?)` : ""}`);
        continue;
      }

      // 1. Unknown var(--...) references
      for (const ref of varsIn(v)) {
        if (!(ref in vars)) add(`var(${ref}) isn't defined in the root CSS (add it with update_root_css)`);
      }

      if (!lint) continue;

      // 2. Exact match to a root variable
      const known = inCategory(byValue.get(v.toLowerCase()), k, v);
      if (known) {
        add(`${k}: ${v} is the root variable ${known.join(" / ")}; use ${known.map((x) => `var(${x})`).join(" or ")} so it stays shared`);
        continue;
      }
      if (v.includes("var(") || ZERO_OR_KEYWORD_RE.test(v.trim())) continue;

      // 3. Normalized single-value equivalence (hex3/rgb <-> hex6, rem <-> px)
      const nc = normalizeCssColor(v);
      const colorMatches = nc ? inCategory(byNormColor.get(nc), k, v) : null;
      if (colorMatches) {
        add(`${k}: ${v} matches the root variable ${colorMatches.join(" / ")}; use ${colorMatches.map((x) => `var(${x})`).join(" or ")} so it stays shared`);
        continue;
      }
      const np = normalizeDimensionPx(v);
      const pxMatches = np ? inCategory(byNormPx.get(np), k, v) : null;
      if (pxMatches) {
        add(`${k}: ${v} matches the root variable ${pxMatches.join(" / ")}; use ${pxMatches.map((x) => `var(${x})`).join(" or ")} so it stays shared`);
        continue;
      }

      // 4. Shorthand multi-part value token matches (e.g. "12px 16px" or "1px solid #0000ff")
      const parts = v.trim().split(/\s+/);
      if (parts.length > 1) {
        const hits: string[] = [];
        for (const p of parts) {
          if (ZERO_OR_KEYWORD_RE.test(p)) continue;
          const pc = normalizeCssColor(p), pp = normalizeDimensionPx(p);
          const m = inCategory(byValue.get(p.toLowerCase()), k, p)
            || (pc && inCategory(byNormColor.get(pc), k, p))
            || (pp && inCategory(byNormPx.get(pp), k, p));
          if (m) hits.push(`${p} → var(${m[0]})`);
        }
        if (hits.length) {
          add(`${k}: ${v} repeats root variable values (${hits.join(", ")})`);
          continue;
        }
      }

      // 5. Category-aware un-tokenized value lint (when tokens exist in that category)
      const cat = propCategory(k);
      if (cat && byCategory[cat].length) {
        if (cat === "spacing" || cat === "radius" || cat === "fontSize" || cat === "fontFamily" || (cat === "color" && COLOR_VAL_RE.test(v.trim()))) {
          const sample = byCategory[cat].slice(0, 4).join(", ");
          const more = byCategory[cat].length > 4 ? ", …" : "";
          add(`${k}: ${v} doesn't use a ${CATEGORY_LABEL[cat]} token (defined: ${sample}${more})`);
        }
      }
    }
    if (hints.size >= limit) break;
  }
  return [...hints].slice(0, limit).map(([msg, who]) => (who.length === 1
    ? `${who[0]}: ${msg}`
    : `${msg} — on ${who.length} layers: ${who.slice(0, 3).join(", ")}${who.length > 3 ? `, +${who.length - 3} more` : ""}`));
}
