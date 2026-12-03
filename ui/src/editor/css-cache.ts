// Incremental stylesheet cache for the canvas: preserves parsed root CSS parts and per-artboard
// layer stylesheets across renders unless the root CSS or an artboard's subtree nodes/styles change.
import { WeftRootCss } from "../../../shared/root-css.ts";
import type { Layer, RootCss } from "../../../server/types.ts";

export type CanvasCssDeps = {
  canvasCssParts: (root: RootCss, scope: string) => { head: string, tail: string },
  layerCss: (layers: [string, Record<string, string> | null | undefined][], scope: string, selectorOf?: (id: string) => string) => string,
};

type ArtboardEntry = {
  scope: string,
  nodes: Layer[],
  styles: Record<string, string>[],
  css: string,
};

function matchesSubtree(nodes: Record<string, Layer>, rootId: string, entry: ArtboardEntry): boolean {
  const { nodes: prevNodes, styles: prevStyles } = entry;
  const len = prevNodes.length;
  let idx = 0;
  const walk = (id: string): boolean => {
    const n = nodes[id];
    if (!n) return true;
    if (idx >= len || prevNodes[idx] !== n || prevStyles[idx] !== n.styles) return false;
    idx += 1;
    const kids = n.children;
    if (kids) {
      for (let i = 0; i < kids.length; i += 1) {
        if (!walk(kids[i])) return false;
      }
    }
    return true;
  };
  return walk(rootId) && idx === len;
}

export function createCanvasCssCache(deps: CanvasCssDeps = WeftRootCss) {
  let cachedRoot: RootCss | null = null;
  let cachedVars: Record<string, string> | null = null;
  let cachedRules: RootCss["rules"] | null = null;
  let cachedScope = "";
  let cachedParts: { head: string, tail: string } | null = null;
  const artboards: Map<string, ArtboardEntry> = new Map();

  return {
    rootParts(root: RootCss, scope: string): { head: string, tail: string, changed: boolean } {
      if (cachedParts && cachedScope === scope && cachedRoot === root && cachedVars === root.vars && cachedRules === root.rules) {
        return { head: cachedParts.head, tail: cachedParts.tail, changed: false };
      }
      cachedParts = deps.canvasCssParts(root, scope);
      cachedRoot = root;
      cachedVars = root.vars;
      cachedRules = root.rules;
      cachedScope = scope;
      return { head: cachedParts.head, tail: cachedParts.tail, changed: true };
    },

    artboardCss(
      nodes: Record<string, Layer>,
      abId: string,
      scope: string,
      selectorOf: (id: string) => string,
    ): { css: string, changed: boolean } {
      const hit = artboards.get(abId);
      if (hit && hit.scope === scope && matchesSubtree(nodes, abId, hit)) {
        return { css: hit.css, changed: false };
      }
      const cachedNodes: Layer[] = [];
      const cachedStyles: Record<string, string>[] = [];
      const pairs: [string, Record<string, string>][] = [];
      const walk = (id: string) => {
        const n = nodes[id];
        if (!n) return;
        cachedNodes.push(n);
        cachedStyles.push(n.styles);
        pairs.push([id, n.styles]);
        const kids = n.children;
        if (kids) {
          for (let i = 0; i < kids.length; i += 1) walk(kids[i]);
        }
      };
      walk(abId);
      const css = deps.layerCss(pairs, scope, selectorOf);
      artboards.set(abId, { scope, nodes: cachedNodes, styles: cachedStyles, css });
      return { css, changed: true };
    },

    prune(activeIds: Set<string>) {
      for (const id of artboards.keys()) {
        if (!activeIds.has(id)) artboards.delete(id);
      }
    },
  };
}
