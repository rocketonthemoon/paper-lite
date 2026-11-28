// The project's shared design system: the root CSS (variables, classes, states, breakpoints), design tokens and the
// SVG icon registry. Reading them for agents, editing them as undoable steps, and importing from another project.
// The server calls setupDesignSystem() once with how to reach and edit the open project.
import {
  HttpError, ID_RE, analyzeRootCssUsage, cleanClassList, definedRootClasses, emptyRootCss, isBaseRule, mergeRootCss,
  pruneUnusedRootCss, rootBaseClasses, rootClassesIn, rootCssText, varsIn,
} from "./model.js";
import { analyzeDesignLint, importDesignTokens } from "./design-tokens.js";
import { MAX_ICONS, parseSvgIcon } from "./icons.js";

/**
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").RootCss} RootCss
 * @typedef {import("./types.js").RootCssRule} RootCssRule
 * @typedef {{
 *   getState: () => Doc,
 *   mutate: <T>(source: string, fn: (s: Doc) => T, meta?: Record<string, any> | null) => T,
 *   flushWrites: () => Promise<unknown>,
 *   readProject: (id: string) => Promise<Doc>,
 * }} DesignSystemDeps
 */
/** @type {DesignSystemDeps} */
let deps;
/** @param {DesignSystemDeps} d */
export function setupDesignSystem(d) {
  deps = d;
}

// The classes in `list`, or a 400 naming any the root CSS doesn't define.
/** @param {string[]} list */
export function definedClasses(list) {
  const defined = new Set(definedRootClasses(deps.getState().rootCss));
  const missing = list.filter((c) => !defined.has(c));
  if (missing.length) throw new HttpError(400, `${missing.map((c) => `.${c}`).join(", ")} ${missing.length === 1 ? "isn't" : "aren't"} defined in the root CSS; add ${missing.length === 1 ? "it" : "them"} with update_root_css first`);
  return list;
}

/**
 * The root CSS for agents: everything, a summary, or the CSS text, optionally scoped to some classes.
 * @param {{ include?: string[], classes?: string[], format?: string }} [opts] @param {Doc} [doc]
 */
export function getRootCss(opts = {}, doc = deps.getState()) {
  const root = doc.rootCss || emptyRootCss();
  const { usage, unusedClasses: allUnusedClasses, unusedVars: allUnusedVars } = analyzeRootCssUsage(root, doc.nodes);
  const include = Array.isArray(opts?.include) && opts.include.length ? opts.include : null;
  const classesOpt = Array.isArray(opts?.classes) && opts.classes.length ? opts.classes : null;
  const format = opts?.format || "full";

  const wantedClasses = classesOpt
    ? new Set(cleanClassList(classesOpt.map((c) => String(c ?? "").trim().replace(/^\./, ""))))
    : null;
  /** @param {RootCssRule[]} rulesList */
  const collectVarsFrom = (rulesList) => {
    /** @type {Set<string>} */
    const used = new Set();
    /** @param {unknown} val @returns {void} */
    const addVars = (val) => {
      for (const ref of varsIn(val)) {
        if (used.has(ref)) continue;
        used.add(ref);
        if (ref in root.vars) addVars(root.vars[ref]);
        for (const rr of root.rules) if (rr.selector === ":root" && ref in rr.styles) addVars(rr.styles[ref]);
      }
    };
    for (const r of rulesList) for (const val of Object.values(r.styles)) addVars(val);
    return used;
  };

  let scopedRules = root.rules;
  let scopedVars = root.vars;
  let scopedDefined = definedRootClasses(root);
  let scopedUsage = usage;
  let unusedClasses = allUnusedClasses;
  let unusedVars = allUnusedVars;
  if (wantedClasses) {
    const classRules = root.rules.filter((r) => rootClassesIn(r.selector).some((c) => wantedClasses.has(c)));
    const neededVars = collectVarsFrom(classRules);
    scopedRules = [];
    for (const r of root.rules) {
      if (r.selector === ":root") {
        const sub = Object.fromEntries(Object.entries(r.styles).filter(([k]) => neededVars.has(k)));
        if (Object.keys(sub).length) scopedRules.push({ ...r, styles: sub });
      } else if (rootClassesIn(r.selector).some((c) => wantedClasses.has(c))) {
        scopedRules.push(r);
      }
    }
    scopedVars = Object.fromEntries(Object.entries(root.vars).filter(([k]) => neededVars.has(k)));
    scopedDefined = scopedDefined.filter((c) => wantedClasses.has(c));
    scopedUsage = Object.fromEntries(Object.entries(usage).filter(([c]) => wantedClasses.has(c)));
    unusedClasses = allUnusedClasses.filter((c) => wantedClasses.has(c));
    const unusedVarSet = new Set(allUnusedVars);
    unusedVars = Object.keys(scopedVars).filter((k) => unusedVarSet.has(k));
  }

  const scopedRoot = { vars: scopedVars, rules: scopedRules };
  const baseClasses = rootBaseClasses(scopedRoot);
  const nonBaseRules = scopedRules.filter((r) => !isBaseRule(r));
  const cssText = rootCssText(scopedRoot);

  if (include) {
    const want = new Set(include);
    if (want.has("unused")) { want.add("unusedClasses"); want.add("unusedVars"); }
    if (format === "css") want.add("css");
    /** @type {Record<string, unknown>} */
    const out = {};
    if (want.has("vars")) out.vars = scopedVars;
    if (want.has("classes")) out.classes = baseClasses;
    if (want.has("rules")) out.rules = nonBaseRules;
    if (want.has("definedClasses")) out.definedClasses = scopedDefined;
    if (want.has("css")) out.css = cssText;
    if (want.has("usage")) out.usage = scopedUsage;
    if (want.has("unusedClasses")) out.unusedClasses = unusedClasses;
    if (want.has("unusedVars")) out.unusedVars = unusedVars;
    return out;
  }

  if (format === "summary") {
    return {
      varsCount: Object.keys(scopedVars).length,
      rulesCount: scopedRules.length,
      varNames: Object.keys(scopedVars),
      definedClasses: scopedDefined,
      usage: scopedUsage,
      unusedClasses,
      unusedVars,
    };
  }

  if (format === "css") {
    return {
      css: cssText,
      definedClasses: scopedDefined,
      varsCount: Object.keys(scopedVars).length,
      rulesCount: scopedRules.length,
    };
  }

  // classes: the plain `.name { }` rules; rules: everything else (states, @media, nested, element selectors).
  return {
    vars: scopedVars,
    classes: baseClasses,
    rules: nonBaseRules,
    definedClasses: scopedDefined,
    css: cssText,
    usage: scopedUsage,
    unusedClasses,
    unusedVars,
  };
}

// Patch the root CSS. `css` text is parsed and merged like vars/classes; replace: true starts from empty.
// Removing a class also removes it from every layer that used it, in the same undo step.
// Each var() reference loop among :root variables, e.g. [["--a", "--b", "--a"]].
/** @param {Record<string, string>} vars @returns {string[][]} */
function varCycles(vars) {
  /** @type {string[][]} */
  const cycles = [];
  /** @type {Set<string>} */
  const done = new Set();
  /** @param {string} name @param {string[]} path @returns {void} */
  const walk = (name, path) => {
    if (path.includes(name)) { cycles.push([...path.slice(path.indexOf(name)), name]); return; }
    if (done.has(name) || !(name in vars)) return;
    for (const ref of varsIn(String(vars[name]))) walk(ref, [...path, name]);
    done.add(name);
  };
  for (const name of Object.keys(vars)) walk(name, []);
  return cycles;
}

/**
 * @param {{ vars?: Record<string, any>, classes?: Record<string, any>, css?: string, rules?: any[], replace?: boolean, pruneUnused?: boolean }} [change]
 * @param {string} [source]
 * @returns {Promise<Record<string, any>>}
 */
export async function updateRootCss({ vars, classes, css, rules, replace = false, pruneUnused = false } = {}, source = "api") {
  const before = deps.getState().rootCss || emptyRootCss();
  let next = mergeRootCss(before, { css, vars, classes, rules }, { replace });
  if (pruneUnused) next = pruneUnusedRootCss(next, deps.getState().nodes);
  // Changed variables and rules, by name (a rule is named by its selector and @media).
  /** @param {RootCssRule} r */
  const ruleKey = (r) => (r.media ? `@media ${r.media} { ${r.selector} }` : r.selector);
  /** @param {RootCss} root */
  const ruleMap = (root) => {
    /** @type {Map<string, string>} */
    const m = new Map();
    for (const r of root.rules) m.set(ruleKey(r), JSON.stringify([m.get(ruleKey(r)), r.styles]));
    return m;
  };
  /** @param {RootCss} root */
  const classSig = (root) => {
    /** @type {Map<string, any>} */
    const m = new Map();
    for (const r of root.rules) {
      for (const c of rootClassesIn(r.selector)) {
        const list = m.get(c) || [];
        list.push([r.selector, r.media || "", r.styles]);
        m.set(c, list);
      }
    }
    for (const [c, list] of m) m.set(c, JSON.stringify(list));
    return m;
  };
  const rb = ruleMap(before), rn = ruleMap(next);
  const cb = classSig(before), cn = classSig(next);
  const changed = [
    ...Object.keys({ ...before.vars, ...next.vars }).filter((k) => before.vars[k] !== next.vars[k]),
    ...[...new Set([...rb.keys(), ...rn.keys()])].filter((k) => rb.get(k) !== rn.get(k)),
  ];
  const addedClasses = [...cn.keys()].filter((c) => !cb.has(c));
  const removedClasses = [...cb.keys()].filter((c) => !cn.has(c));
  const updatedClasses = [...cn.keys()].filter((c) => cb.has(c) && cb.get(c) !== cn.get(c));
  const addedVars = Object.keys(next.vars).filter((k) => !(k in before.vars));
  const removedVars = Object.keys(before.vars).filter((k) => !(k in next.vars));
  const updatedVars = Object.keys(next.vars).filter((k) => k in before.vars && before.vars[k] !== next.vars[k]);

  const stillDefinedList = definedRootClasses(next);
  const stillDefined = new Set(stillDefinedList);
  const dropped = definedRootClasses(before).filter((c) => !stillDefined.has(c));
  /** @type {string[]} */
  const touchedIds = [];
  /** @type {string[]} */
  const warnings = [];
  deps.mutate(source, (s) => {
    s.rootCss = next;
    if (dropped.length) {
      for (const n of Object.values(s.nodes)) {
        if (!n.classes?.some((c) => dropped.includes(c))) continue;
        n.classes = n.classes.filter((c) => !dropped.includes(c));
        if (!n.classes.length) delete n.classes;
        touchedIds.push(n.id);
      }
      /** @param {import("./types.js").ComponentTree} t @returns {void} */
      const pruneTree = (t) => {
        if (t.classes?.length) { t.classes = t.classes.filter((c) => !dropped.includes(c)); if (!t.classes.length) delete t.classes; }
        (t.children || []).forEach(pruneTree);
      };
      for (const comp of Object.values(s.components || {})) if (comp?.tree) pruneTree(comp.tree);
    }
  }, { tool: source === "mcp" ? "update_root_css" : "Edit root CSS", target: changed.length ? `Root CSS · ${changed.slice(0, 3).join(", ")}${changed.length > 3 ? "…" : ""}` : "Root CSS", nodeIds: touchedIds });
  // Ensure full persistence before returning so subsequent write_html / restarts always see the updated root CSS.
  await deps.flushWrites();
  if (touchedIds.length) {
    warnings.push(`Removed ${dropped.map((c) => `.${c}`).join(", ")} from ${touchedIds.length} layer${touchedIds.length === 1 ? "" : "s"}`);
  }
  const missingVars = new Set();
  for (const r of next.rules) {
    for (const v of Object.values(r.styles)) {
      for (const ref of varsIn(v)) {
        if (!(ref in next.vars) && !next.rules.some((rr) => rr.selector === ":root" && ref in rr.styles)) {
          missingVars.add(ref);
        }
      }
    }
  }
  if (missingVars.size) warnings.push(`Undefined variables referenced in root CSS: ${[...missingVars].join(", ")}`);
  const cycles = varCycles(next.vars);
  if (cycles.length) warnings.push(`Variables that reference each other in a loop are invalid in CSS and resolve to nothing: ${cycles.map((c) => c.join(" → ")).join("; ")}`);
  return {
    addedClasses,
    updatedClasses,
    removedClasses,
    addedVars,
    updatedVars,
    removedVars,
    changed,
    definedClasses: stillDefinedList,
    varsCount: Object.keys(next.vars).length,
    rulesCount: next.rules.length,
    ...(touchedIds.length ? { removedFromLayers: touchedIds.length } : {}),
    warnings,
  };
}

/** @param {{ sourceProjectId?: string, mode?: string, varsOnly?: boolean, classes?: string[] }} [opts] @param {string} [source] */
export async function importRootCss({ sourceProjectId, mode = "merge", varsOnly = false, classes } = {}, source = "mcp") {
  if (!["merge", "replace"].includes(mode)) throw new HttpError(400, `Invalid mode "${mode}" (use merge or replace)`);
  if (!sourceProjectId || !ID_RE.test(String(sourceProjectId))) throw new HttpError(400, "Invalid sourceProjectId");
  if (sourceProjectId === deps.getState().id) throw new HttpError(400, `"${deps.getState().name}" is the open project; pass the id of the project to import from`);
  const srcDoc = await deps.readProject(sourceProjectId);
  const srcRoot = srcDoc.rootCss || emptyRootCss();
  const classSet = Array.isArray(classes) && classes.length ? new Set(cleanClassList(classes)) : null;
  const srcClasses = new Set(srcRoot.rules.flatMap((r) => rootClassesIn(r.selector)));
  const missingClasses = classSet ? [...classSet].filter((c) => !srcClasses.has(c)) : [];

  /** @type {RootCssRule[]} */
  let rulesToImport = [];
  if (!varsOnly) {
    rulesToImport = classSet
      ? srcRoot.rules.filter((r) => rootClassesIn(r.selector).some((c) => classSet.has(c)))
      : srcRoot.rules;
  }

  /** @type {Record<string, string>} */
  let varsToImport = {};
  if (classSet && !varsOnly) {
    /** @type {Set<string>} */
    const needed = new Set();
    /** @type {string[]} */
    const queue = [];
    for (const r of rulesToImport) {
      for (const stVal of Object.values(r.styles || {})) {
        for (const v of varsIn(stVal)) if (!needed.has(v)) { needed.add(v); queue.push(v); }
      }
    }
    for (let v = queue.shift(); v !== undefined; v = queue.shift()) {
      if (!(v in srcRoot.vars)) continue;
      varsToImport[v] = srcRoot.vars[v];
      for (const ref of varsIn(srcRoot.vars[v])) {
        if (!needed.has(ref)) { needed.add(ref); queue.push(ref); }
      }
    }
  } else {
    varsToImport = { ...srcRoot.vars };
  }

  const res = await updateRootCss({ vars: varsToImport, rules: rulesToImport, replace: mode === "replace" }, source);
  return {
    importedFrom: { id: srcDoc.id, name: srcDoc.name },
    mode,
    varsImported: Object.keys(varsToImport).length,
    rulesImported: rulesToImport.length,
    ...(missingClasses.length ? { notInSource: missingClasses } : {}),
    ...res,
  };
}

/** @param {{ tokens?: any, mode?: string }} [opts] @param {string} [source] */
export async function applyDesignTokens({ tokens, mode = "merge" } = {}, source = "mcp") {
  if (!["merge", "replace"].includes(mode)) throw new HttpError(400, `Invalid mode "${mode}" (use merge or replace)`);
  const parsed = importDesignTokens(tokens);
  const existingVars = deps.getState().rootCss?.vars || {};
  const varsPatch = mode === "replace"
    ? { ...Object.fromEntries(Object.keys(existingVars).map((k) => [k, null])), ...parsed.vars }
    : parsed.vars;
  const res = await updateRootCss({ vars: varsPatch }, source);
  return {
    mode,
    imported: parsed.tokenCount,
    ...(parsed.warnings.length ? { warnings: parsed.warnings } : {}),
    ...res,
  };
}

// Design system linter + nudges for agents (exact duplicates, unknown var(), spacing/radii/font-size/color lints).
/** @param {string[]} nodeIds @param {Doc} [doc] @param {{ lint?: boolean, limit?: number, props?: Iterable<string> | null }} [options] */
export function rootCssHints(nodeIds, doc = deps.getState(), options = {}) {
  return analyzeDesignLint(nodeIds, doc, options);
}

/** @param {Doc} [doc] */
export function listIcons(doc = deps.getState()) {
  return Object.values(doc.icons || {})
    .sort((a, b) => a.name.localeCompare(b.name))
    .map((ic) => ({ name: ic.name, ...(ic.viewBox ? { viewBox: ic.viewBox } : {}), shapes: ic.children.length }));
}

/** @param {{ icons?: any[], name?: string, svg?: string, replace?: boolean }} [opts] @param {string} [source] */
export function registerIcons({ icons, name, svg, replace = false } = {}, source = "mcp") {
  const entries = Array.isArray(icons) ? icons : (name !== undefined || svg !== undefined ? [{ name, svg }] : []);
  if (!entries.length) throw new HttpError(400, "Provide icons: [{ name, svg }] or { name, svg }");
  const parsed = entries.map((e) => parseSvgIcon(e?.name, e?.svg));
  const next = replace ? {} : structuredClone(deps.getState().icons || {});
  for (const asset of parsed) next[asset.name] = asset;
  if (Object.keys(next).length > MAX_ICONS) throw new HttpError(400, `At most ${MAX_ICONS} registered icons per project`);
  deps.mutate(source, (s) => { s.icons = next; }, {
    tool: source === "mcp" ? "register_icons" : "Register icons",
    target: parsed.length === 1 ? parsed[0].name : `${parsed.length} icons`,
  });
  return { registered: parsed.map((p) => p.name), total: Object.keys(next).length };
}

/** @param {unknown} name @param {string} [source] */
export function deleteIcon(name, source = "mcp") {
  const key = String(name ?? "").trim();
  if (!key || !Object.hasOwn(deps.getState().icons || {}, key)) throw new HttpError(404, `Icon "${key}" not found`);
  deps.mutate(source, (s) => {
    const next = { ...(s.icons || {}) };
    delete next[key];
    s.icons = next;
  }, { tool: source === "mcp" ? "delete_icon" : "Delete icon", target: key });
  return { deleted: key, total: Object.keys(deps.getState().icons || {}).length };
}
