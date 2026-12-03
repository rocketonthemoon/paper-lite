// DOM integration for Smart Guides overlay (#guides-overlay), coordinate measurement,
// Alt-distance overlays, and executing Align / Distribute / Tidy / +Flex actions.
import { ed } from "./state.ts";
import { $, SVG_NS, api, elOf, isArtboard, nodeOf, num, patchStyles, stage, toast, topmostSelected } from "./core.ts";
import { batchEdit, select } from "./selection.ts";
import { layoutSize } from "./render.ts";
import {
  computeAlignUpdates,
  computeDistanceGuides,
  unionRect,
  type AlignAction,
  type AlignItem,
  type DistanceGuide,
  type GapGuide,
  type GuideCandidate,
  type PaddingBox,
  type Rect,
  type SnapContext,
  type SnapLine,
} from "./align.ts";

export type MeasuredContext = {
  context: SnapContext;
  originEl: HTMLElement | null;
  isWorld: boolean;
  parentBounds: Rect | null;
  items: AlignItem[];
};

export type GuidesPlan = {
  g: NonNullable<typeof ed.guides>;
  origin: { ox: number; oy: number };
} | null;

function readPadding(el: HTMLElement | null): PaddingBox | null {
  if (!el) return null;
  const cs = getComputedStyle(el);
  const top = parseFloat(cs.paddingTop) || 0;
  const right = parseFloat(cs.paddingRight) || 0;
  const bottom = parseFloat(cs.paddingBottom) || 0;
  const left = parseFloat(cs.paddingLeft) || 0;
  return top || right || bottom || left ? { top, right, bottom, left } : null;
}

export function measureSnapContext(targetIds: string[], stageRect?: DOMRect): MeasuredContext | null {
  const S = ed.S;
  if (!S || !targetIds.length) return null;
  const firstNode = S.nodes[targetIds[0]];
  if (!firstNode) return null;

  const z = ed.view.z || 1;
  const sr = stageRect ?? stage.getBoundingClientRect();
  const targetSet = new Set(targetIds);
  const parentId = firstNode.parentId;

  if (!parentId || parentId === S.rootId) {
    // Top-level artboards in world design space
    const ox = sr.left + ed.view.x;
    const oy = sr.top + ed.view.y;
    const siblings: GuideCandidate[] = [];
    const items: AlignItem[] = [];
    for (const cid of S.nodes[S.rootId]?.children || []) {
      const cel = elOf(cid), cn = S.nodes[cid];
      if (!cel || !cn) continue;
      const cr = cel.getBoundingClientRect();
      const sz = layoutSize(cel);
      const rect: Rect = {
        x: targetSet.has(cid) ? num(cn.styles.left, (cr.left - ox) / z) : (cr.left - ox) / z,
        y: targetSet.has(cid) ? num(cn.styles.top, (cr.top - oy) / z) : (cr.top - oy) / z,
        w: sz.w,
        h: sz.h,
      };
      if (targetSet.has(cid)) {
        items.push({ id: cid, rect, movable: true });
      } else if (rect.w > 0 || rect.h > 0) {
        siblings.push({ id: cid, rect });
      }
    }
    return { context: { parentRect: null, parentPadding: null, siblings }, originEl: null, isWorld: true, parentBounds: null, items };
  }

  // Child layers inside a parent container / artboard
  const firstEl = elOf(targetIds[0]);
  const pEl = elOf(parentId);
  const refEl = (firstEl?.offsetParent as HTMLElement | null) || pEl;
  if (!refEl) return null;

  const refRect = refEl.getBoundingClientRect();
  const originX = refRect.left + refEl.clientLeft * z;
  const originY = refRect.top + refEl.clientTop * z;

  let parentRect: Rect | null = null;
  if (pEl) {
    const pr = pEl.getBoundingClientRect();
    parentRect = {
      x: (pr.left + pEl.clientLeft * z - originX) / z,
      y: (pr.top + pEl.clientTop * z - originY) / z,
      w: pEl.clientWidth,
      h: pEl.clientHeight,
    };
  }

  const pNode = S.nodes[parentId];
  const siblings: GuideCandidate[] = [];
  const items: AlignItem[] = [];
  const parentPadding = readPadding(pEl);

  for (const cid of pNode?.children || []) {
    const cel = elOf(cid), cn = S.nodes[cid];
    if (!cel || !cn) continue;
    const movable = cn.styles.position === "absolute" || isArtboard(cid);
    const cr = cel.getBoundingClientRect();
    const sz = layoutSize(cel);
    const rect: Rect = {
      x: targetSet.has(cid) && movable ? num(cn.styles.left, cel.offsetLeft) : (cr.left - originX) / z,
      y: targetSet.has(cid) && movable ? num(cn.styles.top, cel.offsetTop) : (cr.top - originY) / z,
      w: sz.w,
      h: sz.h,
    };
    if (targetSet.has(cid)) {
      items.push({ id: cid, rect, movable });
    } else if (rect.w > 0 || rect.h > 0) {
      siblings.push({ id: cid, rect });
    }
  }

  // Include selected nodes whose parent differs from firstNode's parent (for align/distribute checks)
  for (const sid of targetIds) {
    if (items.some((it) => it.id === sid)) continue;
    const sel = elOf(sid), sn = S.nodes[sid];
    if (!sel || !sn) continue;
    const cr = sel.getBoundingClientRect();
    const sz = layoutSize(sel);
    const movable = sn.styles.position === "absolute" || isArtboard(sid);
    items.push({
      id: sid,
      rect: {
        x: movable ? num(sn.styles.left, sel.offsetLeft) : (cr.left - originX) / z,
        y: movable ? num(sn.styles.top, sel.offsetTop) : (cr.top - originY) / z,
        w: sz.w,
        h: sz.h,
      },
      movable,
    });
  }

  return {
    context: { parentRect, parentPadding, siblings },
    originEl: refEl,
    isWorld: false,
    parentBounds: parentRect,
    items,
  };
}

function originOnStage(originEl: HTMLElement | null, isWorld: boolean, stageRect?: DOMRect): { ox: number; oy: number } | null {
  const z = ed.view.z || 1;
  if (isWorld) return { ox: ed.view.x, oy: ed.view.y };
  if (!originEl || !originEl.isConnected) return null;
  const sr = stageRect ?? stage.getBoundingClientRect();
  const rr = originEl.getBoundingClientRect();
  return {
    ox: rr.left - sr.left + originEl.clientLeft * z,
    oy: rr.top - sr.top + originEl.clientTop * z,
  };
}

function svgEl(tag: string, attrs: Record<string, string | number>): SVGElement {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v));
  return el;
}

const crisp = (v: number) => Math.round(v) + 0.5;

export function clearGuides() {
  if (!ed.guides) return;
  ed.guides = null;
  renderGuidesOverlay();
}

export function measureGuidesOverlay(stageRect?: DOMRect): GuidesPlan {
  let g = ed.guides;

  // When Alt is held idle on a selected node, show distance measurements to parent/siblings.
  if (!g && ed.altDown && !ed.busy && !ed.editingId && ed.tool === "select" && ed.sel && !ed.multi.length) {
    const measured = measureSnapContext([ed.sel], stageRect);
    if (measured && measured.items.length === 1) {
      const distances = computeDistanceGuides(measured.items[0].rect, measured.context);
      if (distances.length) {
        g = {
          originEl: measured.originEl,
          isWorld: measured.isWorld,
          lines: [],
          gaps: [],
          distances,
          hud: null,
        };
      }
    }
  }

  if (!g || (!g.lines.length && !g.gaps.length && !g.distances.length && !g.hud)) return null;
  const origin = originOnStage(g.originEl, g.isWorld, stageRect);
  if (!origin) return null;
  return { g, origin };
}

export function applyGuidesOverlay(plan: GuidesPlan) {
  const wrap = $("#guides-overlay");
  const svg = $("#guides-svg");
  const badges = $("#guides-badges");
  if (!wrap || !svg || !badges) return;

  if (!plan) {
    if (svg.childElementCount) svg.replaceChildren();
    if (badges.childElementCount) badges.replaceChildren();
    if (wrap.style.display !== "none") wrap.style.display = "none";
    return;
  }

  const { g, origin } = plan;
  const z = ed.view.z || 1;
  const toStageX = (dx: number) => origin.ox + dx * z;
  const toStageY = (dy: number) => origin.oy + dy * z;

  const svgNodes: SVGElement[] = [];
  const badgeNodes: HTMLElement[] = [];

  const drawTick = (x: number, y: number, color: string) => {
    const s = 3;
    svgNodes.push(svgEl("path", {
      d: `M${x - s} ${y - s}L${x + s} ${y + s}M${x - s} ${y + s}L${x + s} ${y - s}`,
      stroke: color,
      "stroke-width": 1.25,
      "stroke-linecap": "round",
    }));
  };

  const renderLine = (line: SnapLine) => {
    const isCenterPage = line.kind === "page-center";
    const color = isCenterPage ? "var(--live)" : "var(--accent)";
    const dashed = line.kind === "center" || line.kind === "padding";
    if (line.axis === "x") {
      const sx = crisp(toStageX(line.coord));
      const sy0 = Math.round(toStageY(line.from));
      const sy1 = Math.round(toStageY(line.to));
      svgNodes.push(svgEl("line", {
        x1: sx, y1: sy0, x2: sx, y2: sy1,
        stroke: color,
        "stroke-width": isCenterPage ? 1.25 : 1,
        ...(dashed ? { "stroke-dasharray": "4 3" } : {}),
      }));
      if (line.ticks?.length) {
        const uniq = [...new Set(line.ticks.map((t) => Math.round(toStageY(t))))];
        for (const ty of uniq) drawTick(sx, ty, color);
      }
      if (isCenterPage) {
        const pill = document.createElement("span");
        pill.className = "guide-pill center";
        pill.textContent = "Page center";
        pill.style.left = `${sx}px`;
        pill.style.top = `${Math.max(12, sy0 + 16)}px`;
        badgeNodes.push(pill);
      }
    } else {
      const sy = crisp(toStageY(line.coord));
      const sx0 = Math.round(toStageX(line.from));
      const sx1 = Math.round(toStageX(line.to));
      svgNodes.push(svgEl("line", {
        x1: sx0, y1: sy, x2: sx1, y2: sy,
        stroke: color,
        "stroke-width": isCenterPage ? 1.25 : 1,
        ...(dashed ? { "stroke-dasharray": "4 3" } : {}),
      }));
      if (line.ticks?.length) {
        const uniq = [...new Set(line.ticks.map((t) => Math.round(toStageX(t))))];
        for (const tx of uniq) drawTick(tx, sy, color);
      }
      if (isCenterPage && !g.lines.some((l) => l.axis === "x" && l.kind === "page-center")) {
        const pill = document.createElement("span");
        pill.className = "guide-pill center";
        pill.textContent = "Page center";
        pill.style.left = `${Math.max(52, sx0 + 46)}px`;
        pill.style.top = `${sy}px`;
        badgeNodes.push(pill);
      }
    }
  };

  const renderSpan = (span: GapGuide | DistanceGuide, isDistance: boolean) => {
    const color = isDistance ? "var(--agent)" : "var(--accent-text)";
    if (span.axis === "x") {
      const sy = crisp(toStageY(span.cross));
      const sx0 = crisp(toStageX(span.from));
      const sx1 = crisp(toStageX(span.to));
      svgNodes.push(svgEl("line", {
        x1: sx0, y1: sy, x2: sx1, y2: sy,
        stroke: color, "stroke-width": 1.25,
        ...(isDistance ? { "stroke-dasharray": "3 2" } : {}),
      }));
      svgNodes.push(svgEl("line", { x1: sx0, y1: sy - 4, x2: sx0, y2: sy + 4, stroke: color, "stroke-width": 1.25 }));
      svgNodes.push(svgEl("line", { x1: sx1, y1: sy - 4, x2: sx1, y2: sy + 4, stroke: color, "stroke-width": 1.25 }));
      const pill = document.createElement("span");
      pill.className = isDistance ? "guide-pill dist" : "guide-pill gap";
      pill.textContent = String(span.size);
      pill.style.left = `${(sx0 + sx1) / 2}px`;
      pill.style.top = `${sy}px`;
      badgeNodes.push(pill);
    } else {
      const sx = crisp(toStageX(span.cross));
      const sy0 = crisp(toStageY(span.from));
      const sy1 = crisp(toStageY(span.to));
      svgNodes.push(svgEl("line", {
        x1: sx, y1: sy0, x2: sx, y2: sy1,
        stroke: color, "stroke-width": 1.25,
        ...(isDistance ? { "stroke-dasharray": "3 2" } : {}),
      }));
      svgNodes.push(svgEl("line", { x1: sx - 4, y1: sy0, x2: sx + 4, y2: sy0, stroke: color, "stroke-width": 1.25 }));
      svgNodes.push(svgEl("line", { x1: sx - 4, y1: sy1, x2: sx + 4, y2: sy1, stroke: color, "stroke-width": 1.25 }));
      const pill = document.createElement("span");
      pill.className = isDistance ? "guide-pill dist" : "guide-pill gap";
      pill.textContent = String(span.size);
      pill.style.left = `${sx}px`;
      pill.style.top = `${(sy0 + sy1) / 2}px`;
      badgeNodes.push(pill);
    }
  };

  for (const line of g.lines) renderLine(line);
  for (const gap of g.gaps) renderSpan(gap, false);
  for (const dist of g.distances) renderSpan(dist, true);

  if (g.hud) {
    const hudEl = document.createElement("span");
    hudEl.className = "guide-hud";
    const coords = document.createElement("span");
    coords.textContent = g.hud.text;
    hudEl.append(coords);
    if (g.hud.centered) {
      const tag = document.createElement("span");
      tag.className = "guide-hud-centered";
      tag.textContent = " · Centered";
      hudEl.append(tag);
    }
    hudEl.style.left = `${toStageX(g.hud.x)}px`;
    hudEl.style.top = `${Math.max(18, toStageY(g.hud.y))}px`;
    badgeNodes.push(hudEl);
  }

  svg.replaceChildren(...svgNodes);
  badges.replaceChildren(...badgeNodes);
  wrap.style.display = "block";
}

export function renderGuidesOverlay() {
  applyGuidesOverlay(measureGuidesOverlay());
}

export function alignScopeEffective(): "parent" | "selection" {
  if (!ed.multi.length) return "parent";
  return ed.alignScope === "parent" ? "parent" : "selection";
}

export function alignContextModel() {
  const S = ed.S;
  if (!S) return { count: 0, movable: 0, canAlign: false, canDistribute: false, canTidy: false, canWrapFlex: false, scope: "selection" as const };
  if (ed.multi.length >= 2) {
    const top = topmostSelected();
    const nodes = top.map((id) => S.nodes[id]).filter(Boolean);
    const movableNodes = nodes.filter((n) => n.styles.position === "absolute" || isArtboard(n.id));
    const parents = new Set(nodes.map((n) => n.parentId));
    const singleNonRootParent = parents.size === 1 && !nodes.some((n) => isArtboard(n.id));
    return {
      count: top.length,
      movable: movableNodes.length,
      canAlign: movableNodes.length >= 1,
      canDistribute: movableNodes.length >= 3,
      canTidy: movableNodes.length >= 2,
      canWrapFlex: singleNonRootParent && nodes.length >= 2,
      scope: alignScopeEffective(),
    };
  }
  const n = ed.sel ? S.nodes[ed.sel] : null;
  if (!n || isArtboard(n.id)) {
    return { count: n ? 1 : 0, movable: 0, canAlign: false, canDistribute: false, canTidy: false, canWrapFlex: false, scope: "parent" as const };
  }
  const movable = n.styles.position === "absolute";
  return { count: 1, movable: movable ? 1 : 0, canAlign: movable, canDistribute: false, canTidy: false, canWrapFlex: false, scope: "parent" as const };
}

export async function runAlignAction(action: AlignAction, scopeOverride?: "parent" | "selection") {
  const S = ed.S;
  if (!S) return;
  const ids = ed.multi.length >= 2 ? topmostSelected() : (ed.sel ? [ed.sel] : []);
  if (!ids.length) return;

  if (ids.length === 1 && isArtboard(ids[0])) {
    toast("Select 2+ artboards or a child layer inside a frame to align");
    return;
  }

  const measured = measureSnapContext(ids);
  if (!measured || !measured.items.length) return;
  const movable = measured.items.filter((it) => it.movable);
  if (!movable.length) {
    toast("Set Position to absolute to align freely");
    return;
  }

  const scope = ids.length === 1 ? "parent" : (scopeOverride ?? alignScopeEffective());
  let refBounds: Rect | null = null;
  if (scope === "parent") {
    if (measured.parentBounds) {
      refBounds = measured.parentBounds;
    } else if (ids.length === 1) {
      toast("No parent container bounds to align to");
      return;
    } else {
      refBounds = unionRect(movable.map((it) => it.rect));
    }
  } else {
    refBounds = unionRect(movable.map((it) => it.rect));
  }

  const updates = computeAlignUpdates(movable, action, refBounds);
  if (!updates.length) return;

  if (updates.length === 1) {
    const u = updates[0];
    const styles: Record<string, number> = {};
    if (u.left !== undefined) styles.left = u.left;
    if (u.top !== undefined) styles.top = u.top;
    await patchStyles(u.id, styles);
  } else {
    await batchEdit(updates.map((u) => {
      const styles: Record<string, number> = {};
      if (u.left !== undefined) styles.left = u.left;
      if (u.top !== undefined) styles.top = u.top;
      return { op: "update", id: u.id, patch: { styles } };
    }));
  }
}

export async function wrapSelectionInFlex() {
  const S = ed.S;
  if (!S || ed.multi.length < 2) return;
  const ids = topmostSelected();
  const nodes = ids.map((id) => nodeOf(id)).filter((n): n is NonNullable<typeof n> => Boolean(n));
  if (nodes.length < 2) return;
  const parents = new Set(nodes.map((n) => n.parentId));
  const parentId = nodes[0].parentId;
  if (parents.size !== 1 || !parentId || parentId === S.rootId) {
    toast("Select sibling layers inside the same frame to convert to Flex");
    return;
  }

  const measured = measureSnapContext(ids);
  if (!measured || !measured.items.length) return;
  const xs = measured.items.map((it) => it.rect.x);
  const ys = measured.items.map((it) => it.rect.y);
  const spanX = Math.max(...xs) - Math.min(...xs);
  const spanY = Math.max(...ys) - Math.min(...ys);
  const horiz = spanX >= spanY;
  const sorted = [...measured.items].sort((a, b) => (horiz ? a.rect.x - b.rect.x : a.rect.y - b.rect.y));
  const gaps: number[] = [];
  for (let i = 0; i < sorted.length - 1; i++) {
    const a = sorted[i].rect, b = sorted[i + 1].rect;
    gaps.push(horiz ? b.x - (a.x + a.w) : b.y - (a.y + a.h));
  }
  const avgGap = gaps.length ? gaps.reduce((s, g) => s + g, 0) / gaps.length : 12;
  const gap = Math.max(0, Math.round(avgGap / 4) * 4);
  const union = unionRect(measured.items.map((it) => it.rect));
  if (!union) return;

  const parentNode = S.nodes[parentId];
  const canReuseParent = parentNode && !isArtboard(parentId) && parentNode.children.length === sorted.length;
  if (canReuseParent) {
    await batchEdit([
      { op: "update", id: parentId, patch: { styles: { display: "flex", flexDirection: horiz ? "row" : "column", gap, alignItems: "center" } } },
      ...sorted.map((it, idx) => ({
        op: "update",
        id: it.id,
        patch: { index: idx, styles: { position: null, left: null, top: null } },
      })),
    ]);
    select(parentId);
    toast("Converted container to Flex");
    return;
  }

  const wrap = await api("POST", "/api/nodes", {
    parentId,
    tag: "div",
    name: "Flex group",
    styles: {
      position: "absolute",
      left: Math.round(union.x),
      top: Math.round(union.y),
      display: "flex",
      flexDirection: horiz ? "row" : "column",
      gap,
      alignItems: "center",
    },
  });
  if (!wrap?.id) return;
  await batchEdit(sorted.map((it, idx) => ({
    op: "update",
    id: it.id,
    patch: { parentId: wrap.id, index: idx, styles: { position: null, left: null, top: null } },
  })));
  select(wrap.id);
  toast("Grouped into Flex container");
}
