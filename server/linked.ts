// Indexed lookup of linked artboards by `linkedGroupId`, built from page children rather than scanning `s.nodes`.
import type { Doc, Layer } from "./types.ts";

export function createLinkedIndex() {
  let cache: { doc: Doc, nodes: Record<string, Layer>, pages: string[], version: number, map: Map<string, string[]> } | null = null;
  let dirty = true;

  const invalidate = () => { dirty = true; };

  const groupMap = (s: Doc, nodes: Record<string, Layer> = s.nodes): Map<string, string[]> => {
    if (!dirty && cache && cache.doc === s && cache.nodes === nodes && cache.pages === s.pages && cache.version === s.version) {
      return cache.map;
    }
    const map = new Map<string, string[]>();
    for (const pid of s.pages) {
      const page = nodes[pid];
      if (!page?.children) continue;
      for (const abId of page.children) {
        const ab = nodes[abId];
        if (!ab?.linkedGroupId) continue;
        let list = map.get(ab.linkedGroupId);
        if (!list) { list = []; map.set(ab.linkedGroupId, list); }
        list.push(abId);
      }
    }
    for (const list of map.values()) {
      if (list.length > 1) list.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
    }
    cache = { doc: s, nodes, pages: s.pages, version: s.version, map };
    dirty = false;
    return map;
  };

  const artboards = (s: Doc, groupId: string | undefined, nodes: Record<string, Layer> = s.nodes): Layer[] => {
    if (!groupId) return [];
    const ids = groupMap(s, nodes).get(groupId);
    if (!ids?.length) return [];
    const list: Layer[] = [];
    for (const id of ids) {
      const n = nodes[id];
      if (n && n.parentId && s.pages.includes(n.parentId) && n.linkedGroupId === groupId) list.push(n);
    }
    return list;
  };

  return { invalidate, artboards };
}
