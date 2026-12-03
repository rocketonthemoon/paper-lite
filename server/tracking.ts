// Edit tracking helpers: copy-on-write metadata refs, structural equality (without JSON.stringify),
// and transactional node Proxy tracking, rollback, and patch diffing.
import { emptyRootCss } from "./model.ts";
import type { Component, Doc, Icon, Layer, Patch, PatchMeta, PatchSide, RootCss } from "./types.ts";

export type TrackingMeta = {
  pages: string[];
  rootCss: RootCss | undefined;
  icons: Record<string, Icon> | undefined;
  components: Record<string, Component> | undefined;
};

export type Tracking = {
  raw: Record<string, Layer>;
  proxy: Record<string, Layer>;
  touched: Map<string, Layer | null>;
  meta: TrackingMeta;
};

export function sameStringArray(a: readonly string[], b: readonly string[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false;
  return true;
}

/**
 * Structural equality equivalent to `JSON.stringify(a) === JSON.stringify(b)` (without string allocations,
 * insensitive to object key order, and treating `undefined` object properties as absent).
 */
export function sameValue(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (a === null || b === null || typeof a !== "object" || typeof b !== "object") {
    return (a === undefined && b === undefined) || (Number.isNaN(a) && Number.isNaN(b));
  }
  const isArrA = Array.isArray(a);
  if (isArrA !== Array.isArray(b)) return false;
  if (isArrA) {
    const arrA = a as unknown[];
    const arrB = b as unknown[];
    if (arrA.length !== arrB.length) return false;
    for (let i = 0; i < arrA.length; i++) {
      const va = arrA[i] === undefined ? null : arrA[i];
      const vb = arrB[i] === undefined ? null : arrB[i];
      if (!sameValue(va, vb)) return false;
    }
    return true;
  }
  const objA = a as Record<string, unknown>;
  const objB = b as Record<string, unknown>;
  const keysA = Object.keys(objA);
  const keysB = Object.keys(objB);
  let definedA = 0;
  for (let i = 0; i < keysA.length; i++) {
    const k = keysA[i];
    const va = objA[k];
    if (va === undefined) continue;
    definedA += 1;
    if (!Object.hasOwn(objB, k) || objB[k] === undefined || !sameValue(va, objB[k])) return false;
  }
  let definedB = 0;
  for (let i = 0; i < keysB.length; i++) {
    if (objB[keysB[i]] !== undefined) definedB += 1;
  }
  return definedA === definedB;
}

export function createTracker(getState: () => Doc) {
  let activeTracking: Tracking | null = null;

  function peekNode(id: string): Layer | undefined {
    const state = getState();
    if (!state?.nodes) return undefined;
    if (activeTracking && state.nodes === activeTracking.proxy) return activeTracking.raw[id];
    return state.nodes[id];
  }

  function peekNodes(): Record<string, Layer> {
    const state = getState();
    if (activeTracking && state.nodes === activeTracking.proxy) return activeTracking.raw;
    return state.nodes;
  }

  function beginTracking(): Tracking {
    const state = getState();
    const raw = state.nodes;
    const touched = new Map<string, Layer | null>();
    const remember = (id: string | symbol) => {
      if (typeof id === "string" && !touched.has(id)) {
        touched.set(id, Object.hasOwn(raw, id) ? structuredClone(raw[id]) : null);
      }
    };
    const proxy = new Proxy(raw, {
      get(t, k, r) {
        if (typeof k === "string" && Object.hasOwn(t, k)) remember(k);
        return Reflect.get(t, k, r);
      },
      set(t, k, v, r) { remember(k); return Reflect.set(t, k, v, r); },
      defineProperty(t, k, d) { remember(k); return Reflect.defineProperty(t, k, d); },
      deleteProperty(t, k) { remember(k); return Reflect.deleteProperty(t, k); },
    });
    const meta: TrackingMeta = {
      pages: [...state.pages],
      rootCss: state.rootCss,
      icons: state.icons,
      components: state.components,
    };
    state.nodes = proxy;
    const tr: Tracking = { raw, proxy, touched, meta };
    activeTracking = tr;
    return tr;
  }

  function rollbackTracking(tr: Tracking): void {
    if (activeTracking === tr) activeTracking = null;
    const state = getState();
    state.nodes = tr.raw;
    for (const [id, prev] of tr.touched) {
      if (prev) state.nodes[id] = prev;
      else delete state.nodes[id];
    }
    state.pages = tr.meta.pages;
    state.rootCss = tr.meta.rootCss ?? emptyRootCss();
    state.icons = tr.meta.icons ?? {};
    state.components = tr.meta.components ?? {};
  }

  function endTracking(tr: Tracking): Patch {
    if (activeTracking === tr) activeTracking = null;
    const state = getState();
    const replaced = state.nodes !== tr.proxy;
    if (!replaced) state.nodes = tr.raw;
    const before: PatchSide = { nodes: {} };
    const after: PatchSide = { nodes: {} };
    const ids = replaced ? new Set([...Object.keys(tr.raw), ...Object.keys(state.nodes)]) : tr.touched.keys();
    for (const id of ids) {
      const prev = tr.touched.has(id) ? tr.touched.get(id) ?? null : (Object.hasOwn(tr.raw, id) ? tr.raw[id] : null);
      const cur = Object.hasOwn(state.nodes, id) ? state.nodes[id] : null;
      if (!prev && !cur) continue;
      if (prev && cur && sameValue(prev, cur)) continue;
      before.nodes[id] = prev;
      after.nodes[id] = cur ? structuredClone(cur) : null;
    }

    const prevCss = tr.meta.rootCss ?? emptyRootCss();
    const curCss = state.rootCss ?? emptyRootCss();
    const prevIcons = tr.meta.icons ?? {};
    const curIcons = state.icons ?? {};
    const prevComps = tr.meta.components ?? {};
    const curComps = state.components ?? {};

    const pagesChanged = !sameStringArray(tr.meta.pages, state.pages);
    const cssChanged = tr.meta.rootCss !== state.rootCss && !sameValue(prevCss, curCss);
    const iconsChanged = tr.meta.icons !== state.icons && !sameValue(prevIcons, curIcons);
    const compsChanged = tr.meta.components !== state.components && !sameValue(prevComps, curComps);

    if (pagesChanged || cssChanged || iconsChanged || compsChanged) {
      const beforeMeta: PatchMeta = { pages: tr.meta.pages };
      const afterMeta: PatchMeta = { pages: [...state.pages] };
      if (cssChanged) {
        beforeMeta.rootCss = structuredClone(prevCss);
        afterMeta.rootCss = structuredClone(curCss);
      }
      if (iconsChanged) {
        beforeMeta.icons = structuredClone(prevIcons);
        afterMeta.icons = structuredClone(curIcons);
      }
      if (compsChanged) {
        beforeMeta.components = structuredClone(prevComps);
        afterMeta.components = structuredClone(curComps);
      }
      before.meta = beforeMeta;
      after.meta = afterMeta;
    }
    return { before, after };
  }

  function applyPatchSide(side: PatchSide): void {
    const state = getState();
    for (const [id, n] of Object.entries(side.nodes)) {
      if (n) state.nodes[id] = structuredClone(n);
      else delete state.nodes[id];
    }
    if (side.meta) {
      state.pages = [...side.meta.pages];
      if (side.meta.rootCss !== undefined) state.rootCss = structuredClone(side.meta.rootCss);
      if (side.meta.icons !== undefined) state.icons = structuredClone(side.meta.icons);
      if (side.meta.components !== undefined) state.components = structuredClone(side.meta.components);
    }
    if (!state.pages.includes(state.rootId)) state.rootId = state.pages[0];
  }

  return {
    peekNode,
    peekNodes,
    beginTracking,
    rollbackTracking,
    endTracking,
    applyPatchSide,
    isTracking: () => activeTracking !== null,
  };
}
