// The project's shared design system: the root CSS (variables, classes, states, breakpoints), design tokens and the
// SVG icon registry. Reading them for agents, editing them as undoable steps, and importing from another project.
// The server calls setupDesignSystem() once with how to reach and edit the open project.
import {
  HttpError, ID_RE, analyzeRootCssUsage, cleanClassList, definedRootClasses, emptyRootCss, isBaseRule, maxWidthOf,
  mergeRootCss, minWidthOf, pruneUnusedRootCss, rootBaseClasses, rootClassesIn, rootCssText, varsIn,
} from "./model.ts";
import { analyzeDesignLint, importDesignTokens } from "./design-tokens.ts";
import { MAX_ICONS, parseSvgIcon } from "./icons.ts";
import type { Doc, RootCss, RootCssRule } from "./types.ts";

export type DesignSystemDeps = {
  getState: () => Doc,
  mutate: <T>(source: string, fn: (s: Doc) => T, meta?: Record<string, any> | null) => T,
  flushWrites: () => Promise<unknown>,
  readProject: (id: string) => Promise<Doc>,
};
let deps: DesignSystemDeps;
export function setupDesignSystem(d: DesignSystemDeps) {
  deps = d;
}

// The classes in `list`, or a 400 naming any the root CSS doesn't define.
export function definedClasses(list: string[]) {
  const defined = new Set(definedRootClasses(deps.getState().rootCss));
  const missing = list.filter((c) => !defined.has(c));
  if (missing.length) throw new HttpError(400, `${missing.map((c) => `.${c}`).join(", ")} ${missing.length === 1 ? "isn't" : "aren't"} defined in the root CSS; add ${missing.length === 1 ? "it" : "them"} with update_root_css first`);
  return list;
}

/** The root CSS for agents: everything, a summary, or the CSS text, optionally scoped to some classes. */
export function getRootCss(opts: { include?: string[], classes?: string[], format?: string } = {}, doc: Doc = deps.getState()) {
  const root = doc.rootCss || emptyRootCss();
  const { usage, unusedClasses: allUnusedClasses, unusedVars: allUnusedVars } = analyzeRootCssUsage(root, doc.nodes);
  const include = Array.isArray(opts?.include) && opts.include.length ? opts.include : null;
  const classesOpt = Array.isArray(opts?.classes) && opts.classes.length ? opts.classes : null;
  const format = opts?.format || "full";

  const wantedClasses = classesOpt
    ? new Set(cleanClassList(classesOpt.map((c) => String(c ?? "").trim().replace(/^\./, ""))))
    : null;
  const collectVarsFrom = (rulesList: RootCssRule[]) => {
    const used: Set<string> = new Set();
    const addVars = (val: unknown): void => {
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
    const out: Record<string, unknown> = {};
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

  // Truly compact — counts + names only, no per-class usage map (which can be 149 entries × N layers). Most
  // agents asking "is `dash-card` defined?" don't need the usage array; pass include: ["usage"] for that.
  if (format === "names") {
    return {
      varsCount: Object.keys(scopedVars).length,
      rulesCount: scopedRules.length,
      varNames: Object.keys(scopedVars),
      definedClasses: scopedDefined,
      classesCount: Object.keys(scopedUsage).length,
      unusedClassesCount: unusedClasses.length,
      unusedVarsCount: unusedVars.length,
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

// Detect overlapping width-only @media rules that share a selector + property. Two max-width rules with the
// same selector + property apply at the same viewport when the smaller breakpoint is met, so a phone and tablet
// range that both target `.display-h1` and `font-size` conflict; the user probably meant a range like
// (min-width: 641px) and (max-width: 1023px) for the tablet rule. Two min-width rules with different cutoffs
// apply at the same viewport when the larger cutoff is met; the wider one (larger min-width) wins.
function widthMediaConflicts(rules: RootCssRule[]): string[] {
  const out: string[] = [];
  const reported = new Set<string>();
  const seen: { selector: string, prop: string, kind: "max" | "min", px: number, value: string }[] = [];
  for (const r of rules) {
    if (!r.media) continue;
    const max = maxWidthOf(r.media);
    const min = max === null ? minWidthOf(r.media) : null;
    if (max === null && min === null) continue;
    const kind = max !== null ? "max" : "min";
    const px = max !== null ? max : (min as number);
    for (const [prop, value] of Object.entries(r.styles)) {
      if (prop.startsWith("--")) continue;
      for (const e of seen) {
        if (e.kind !== kind || e.selector !== r.selector || e.prop !== prop || e.px === px) continue;
        // Same value in both rules is benign: the cascade "loses" one rule but the result on screen is identical,
        // so flagging it just trains agents to ignore the warning.
        if (e.value === value) continue;
        // The cascade picks the rule that comes *later* in source order.
        //   max-width: the later rule wins; the earlier one (whichever px value it has) is unreachable.
        //   min-width: same — later wins; earlier is unreachable.
        const winner = kind === "max" ? Math.min(e.px, px) : Math.max(e.px, px);
        const loser = kind === "max" ? Math.max(e.px, px) : Math.min(e.px, px);
        if (Math.abs(winner - loser) < 1) continue; // effectively the same breakpoint
        // One conflict per selector+prop — a chain of three identical-property @media rules shouldn't print
        // two warnings for the same pair.
        const pairKey = `${r.selector}\0${prop}`;
        if (reported.has(pairKey)) continue;
        reported.add(pairKey);
        const head = `.${r.selector.split(",")[0].trim().replace(/^\./, "")} { ${prop} }`;
        out.push(
          kind === "max"
            ? `${head} has two max-width @media rules (≤${loser}px and ≤${winner}px); the later one in source order wins in the cascade, so the ≤${loser}px rule never applies. Use a range query for the wider step: (min-width: ${loser + 1}px) and (max-width: ${winner}px).`
            : `${head} has two min-width @media rules (≥${loser}px and ≥${winner}px); the later one in source order wins in the cascade, so the ≥${loser}px rule never applies.`,
        );
      }
      seen.push({ selector: r.selector, prop, kind, px, value });
    }
  }
  return out;
}

// Removing a class also removes it from every layer that used it, in the same undo step.
// Each var() reference loop among :root variables, e.g. [["--a", "--b", "--a"]].
function varCycles(vars: Record<string, string>): string[][] {
  const cycles: string[][] = [];
  const done: Set<string> = new Set();
  const walk = (name: string, path: string[]): void => {
    if (path.includes(name)) { cycles.push([...path.slice(path.indexOf(name)), name]); return; }
    if (done.has(name) || !(name in vars)) return;
    for (const ref of varsIn(String(vars[name]))) walk(ref, [...path, name]);
    done.add(name);
  };
  for (const name of Object.keys(vars)) walk(name, []);
  return cycles;
}

export async function updateRootCss({ vars, classes, css, rules, replace = false, pruneUnused = false, verbose = false }: { vars?: Record<string, any>, classes?: Record<string, any>, css?: string, rules?: any[], replace?: boolean, pruneUnused?: boolean, verbose?: boolean } = {}, source: string = "api"): Promise<Record<string, any>> {
  const before = deps.getState().rootCss || emptyRootCss();
  let next = mergeRootCss(before, { css, vars, classes, rules }, { replace });
  if (pruneUnused) next = pruneUnusedRootCss(next, deps.getState().nodes);
  // Changed variables and rules, by name (a rule is named by its selector and @media).
  const ruleKey = (r: RootCssRule) => (r.media ? `@media ${r.media} { ${r.selector} }` : r.selector);
  const ruleMap = (root: RootCss) => {
    const m: Map<string, string> = new Map();
    for (const r of root.rules) m.set(ruleKey(r), JSON.stringify([m.get(ruleKey(r)), r.styles]));
    return m;
  };
  const classSig = (root: RootCss) => {
    const m: Map<string, any> = new Map();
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
  const touchedIds: string[] = [];
  const warnings: string[] = [];
  deps.mutate(source, (s) => {
    s.rootCss = next;
    if (dropped.length) {
      for (const n of Object.values(s.nodes)) {
        if (!n.classes?.some((c) => dropped.includes(c))) continue;
        n.classes = n.classes.filter((c) => !dropped.includes(c));
        if (!n.classes.length) delete n.classes;
        touchedIds.push(n.id);
      }
      const pruneTree = (t: import("./types.ts").ComponentTree): void => {
        if (t.classes?.length) { t.classes = t.classes.filter((c) => !dropped.includes(c)); if (!t.classes.length) delete t.classes; }
        (t.children || []).forEach(pruneTree);
      };
      if (s.components && Object.keys(s.components).length) {
        s.components = structuredClone(s.components);
        for (const comp of Object.values(s.components)) if (comp?.tree) pruneTree(comp.tree);
      }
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
  // Only warn about width-only @media conflicts that are genuinely new — repeated calls would otherwise list every
  // existing conflict for the project, even ones fixed long ago. widthMediaConflicts itself dedupes (one warning per
  // selector+prop) and skips pairs whose two rules resolve to the same value (which is benign — the cascade "hides"
  // one rule but the screen looks identical).
  const beforeMsgs = new Set(widthMediaConflicts(before.rules));
  for (const msg of widthMediaConflicts(next.rules)) {
    if (beforeMsgs.has(msg)) continue;
    warnings.push(msg);
  }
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
    // A `definedClasses` array of 200+ names was returned on every call, even when only one class changed; agents
    // re-reading it ate large chunks of context for nothing. Counts always come back; the full list is opt-in.
    classCount: stillDefinedList.length,
    varsCount: Object.keys(next.vars).length,
    rulesCount: next.rules.length,
    ...(verbose ? { definedClasses: stillDefinedList } : {}),
    ...(touchedIds.length ? { removedFromLayers: touchedIds.length } : {}),
    warnings,
  };
}

export async function importRootCss({ sourceProjectId, mode = "merge", varsOnly = false, classes, verbose = false }: { sourceProjectId?: string, mode?: string, varsOnly?: boolean, classes?: string[], verbose?: boolean } = {}, source: string = "mcp") {
  if (!["merge", "replace"].includes(mode)) throw new HttpError(400, `Invalid mode "${mode}" (use merge or replace)`);
  if (!sourceProjectId || !ID_RE.test(String(sourceProjectId))) throw new HttpError(400, "Invalid sourceProjectId");
  if (sourceProjectId === deps.getState().id) throw new HttpError(400, `"${deps.getState().name}" is the open project; pass the id of the project to import from`);
  const srcDoc = await deps.readProject(sourceProjectId);
  const srcRoot = srcDoc.rootCss || emptyRootCss();
  const classSet = Array.isArray(classes) && classes.length ? new Set(cleanClassList(classes)) : null;
  const srcClasses = new Set(srcRoot.rules.flatMap((r) => rootClassesIn(r.selector)));
  const missingClasses = classSet ? [...classSet].filter((c) => !srcClasses.has(c)) : [];

  let rulesToImport: RootCssRule[] = [];
  if (!varsOnly) {
    rulesToImport = classSet
      ? srcRoot.rules.filter((r) => rootClassesIn(r.selector).some((c) => classSet.has(c)))
      : srcRoot.rules;
  }

  let varsToImport: Record<string, string> = {};
  if (classSet && !varsOnly) {
    const needed: Set<string> = new Set();
    const queue: string[] = [];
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

  const res = await updateRootCss({ vars: varsToImport, rules: rulesToImport, replace: mode === "replace", verbose }, source);
  return {
    importedFrom: { id: srcDoc.id, name: srcDoc.name },
    mode,
    varsImported: Object.keys(varsToImport).length,
    rulesImported: rulesToImport.length,
    ...(missingClasses.length ? { notInSource: missingClasses } : {}),
    ...res,
  };
}

export async function applyDesignTokens({ tokens, mode = "merge", verbose = false }: { tokens?: any, mode?: string, verbose?: boolean } = {}, source: string = "mcp") {
  if (!["merge", "replace"].includes(mode)) throw new HttpError(400, `Invalid mode "${mode}" (use merge or replace)`);
  const parsed = importDesignTokens(tokens);
  const existingVars = deps.getState().rootCss?.vars || {};
  const varsPatch = mode === "replace"
    ? { ...Object.fromEntries(Object.keys(existingVars).map((k) => [k, null])), ...parsed.vars }
    : parsed.vars;
  const res = await updateRootCss({ vars: varsPatch, verbose }, source);
  return {
    mode,
    imported: parsed.tokenCount,
    ...(parsed.warnings.length ? { warnings: parsed.warnings } : {}),
    ...res,
  };
}

// Design system linter + nudges for agents (exact duplicates, unknown var(), spacing/radii/font-size/color lints).
export function rootCssHints(nodeIds: string[], doc: Doc = deps.getState(), options: { lint?: boolean, limit?: number, props?: Iterable<string> | null } = {}) {
  return analyzeDesignLint(nodeIds, doc, options);
}

export function listIcons(doc: Doc = deps.getState()) {
  return Object.values(doc.icons || {})
    .sort((a, b) => a.name.localeCompare(b.name))
    .map((ic) => ({ name: ic.name, ...(ic.viewBox ? { viewBox: ic.viewBox } : {}), shapes: ic.children.length }));
}

export function registerIcons({ icons, name, svg, replace = false }: { icons?: any[], name?: string, svg?: string, replace?: boolean } = {}, source: string = "mcp") {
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

export function deleteIcon(name: unknown, source: string = "mcp") {
  const key = String(name ?? "").trim();
  if (!key || !Object.hasOwn(deps.getState().icons || {}, key)) throw new HttpError(404, `Icon "${key}" not found`);
  deps.mutate(source, (s) => {
    const next = { ...(s.icons || {}) };
    delete next[key];
    s.icons = next;
  }, { tool: source === "mcp" ? "delete_icon" : "Delete icon", target: key });
  return { deleted: key, total: Object.keys(deps.getState().icons || {}).length };
}
