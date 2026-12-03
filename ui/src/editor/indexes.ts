// Memoized lookups for root CSS rules, class usage counts, and per-node open comments
// used by the Layers panel, canvas icons, and inspector without O(rules) or O(nodes)/O(comments) rescans.
import { WeftRootCss } from "../../../shared/root-css.ts";
import type { Comment, Doc, Layer, RootCss, RootCssRule } from "../../../server/types.ts";

const EMPTY_STYLES: Record<string, string> = Object.freeze({});
const EMPTY_RULES: RootCssRule[] = Object.freeze([]) as unknown as RootCssRule[];
const EMPTY_LIST: string[] = Object.freeze([]) as unknown as string[];

type RootCssEntry = {
  root: RootCss,
  defined: string[],
  baseStyles: Map<string, Record<string, string>>,
  rulesUsing: Map<string, RootCssRule[]>,
};

export function createRootCssIndex() {
  let cached: RootCssEntry | null = null;

  const ensure = (root: RootCss): RootCssEntry => {
    if (cached && cached.root === root) return cached;
    const definedSet = new Set<string>();
    const baseStyles = new Map<string, Record<string, string>>();
    const rulesUsingMap = new Map<string, RootCssRule[]>();

    for (const r of root.rules || []) {
      const base = WeftRootCss.isBase(r);
      if (base) {
        const clsName = r.selector.slice(1);
        const prev = baseStyles.get(clsName);
        baseStyles.set(clsName, prev ? Object.assign(prev, r.styles) : { ...r.styles });
      }
      const classes = WeftRootCss.classesIn(r.selector);
      if (!classes.length) continue;
      if (classes.length === 1) {
        const c = classes[0];
        definedSet.add(c);
        if (!(base && r.selector === `.${c}`)) {
          let list = rulesUsingMap.get(c);
          if (!list) { list = []; rulesUsingMap.set(c, list); }
          list.push(r);
        }
      } else {
        const seen = new Set<string>();
        for (const c of classes) {
          definedSet.add(c);
          if (seen.has(c)) continue;
          seen.add(c);
          if (base && r.selector === `.${c}`) continue;
          let list = rulesUsingMap.get(c);
          if (!list) { list = []; rulesUsingMap.set(c, list); }
          list.push(r);
        }
      }
    }

    cached = {
      root,
      defined: definedSet.size ? [...definedSet] : EMPTY_LIST,
      baseStyles,
      rulesUsing: rulesUsingMap,
    };
    return cached;
  };

  const definedClasses = (root: RootCss): string[] => ensure(root).defined;

  const baseStylesOf = (root: RootCss, name: string): Record<string, string> =>
    ensure(root).baseStyles.get(name) || EMPTY_STYLES;

  const effectiveClassStyles = (root: RootCss, n: Layer): Record<string, string> => {
    const classes = n.classes;
    if (!classes?.length) return EMPTY_STYLES;
    const map = ensure(root).baseStyles;
    if (classes.length === 1) return map.get(classes[0]) || EMPTY_STYLES;
    const out: Record<string, string> = {};
    for (const c of classes) {
      const st = map.get(c);
      if (st) Object.assign(out, st);
    }
    return out;
  };

  const rulesUsing = (root: RootCss, name: string): RootCssRule[] =>
    ensure(root).rulesUsing.get(name) || EMPTY_RULES;

  return { definedClasses, baseStylesOf, effectiveClassStyles, rulesUsing };
}

type ClassUsageEntry = {
  id: string,
  version: number,
  nodes: Record<string, Layer>,
  counts: Map<string, number>,
};

export function createClassUsageIndex() {
  let cached: ClassUsageEntry | null = null;

  const ensure = (doc: Pick<Doc, "id" | "version" | "nodes"> | null | undefined): Map<string, number> | null => {
    if (!doc) return null;
    if (cached && cached.id === doc.id && cached.version === doc.version && cached.nodes === doc.nodes) {
      return cached.counts;
    }
    const counts = new Map<string, number>();
    for (const n of Object.values(doc.nodes || {})) {
      const classes = n?.classes;
      if (!classes?.length) continue;
      if (classes.length === 1) {
        const c = classes[0];
        counts.set(c, (counts.get(c) || 0) + 1);
      } else {
        const seen = new Set<string>();
        for (const c of classes) {
          if (seen.has(c)) continue;
          seen.add(c);
          counts.set(c, (counts.get(c) || 0) + 1);
        }
      }
    }
    cached = { id: doc.id, version: doc.version, nodes: doc.nodes, counts };
    return counts;
  };

  const count = (doc: Pick<Doc, "id" | "version" | "nodes"> | null | undefined, name: string): number =>
    ensure(doc)?.get(name) || 0;

  return { count };
}

export type NodeCommentBadge = { count: number, replied: boolean };

export function indexOpenComments(comments: Comment[]): Map<string, NodeCommentBadge> {
  const byNode = new Map<string, NodeCommentBadge>();
  for (const c of comments) {
    if (c.status === "resolved") continue;
    let entry = byNode.get(c.nodeId);
    if (!entry) {
      entry = { count: 0, replied: false };
      byNode.set(c.nodeId, entry);
    }
    entry.count += 1;
    if (c.status === "replied") entry.replied = true;
  }
  return byNode;
}
