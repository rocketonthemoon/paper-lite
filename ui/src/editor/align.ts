// Pure geometry & layout helpers for Smart Guides (magnetic drag/resize snapping, equal-gap detection,
// Alt distance measurements) and one-click Align / Distribute / Tidy Up operations.
// Kept DOM-free so unit tests can import and verify it directly in Node.

export type Rect = { x: number; y: number; w: number; h: number };
export type PaddingBox = { top: number; right: number; bottom: number; left: number };
export type ResizeEdges = { left?: boolean; right?: boolean; top?: boolean; bottom?: boolean };
export type AxisKind = "page-center" | "center" | "edge" | "padding" | "gap" | "grid";
export type GuideCandidate = { id: string; rect: Rect };

export type SnapContext = {
  parentRect: Rect | null;
  parentPadding?: PaddingBox | null;
  siblings: GuideCandidate[];
};

export type SnapLock = {
  x?: { snapped: number; kind: AxisKind };
  y?: { snapped: number; kind: AxisKind };
};

export type SnapOptions = {
  zoom?: number;
  smartGuides?: boolean;
  snapGrid?: boolean;
  gridSize?: number;
  bypass?: boolean;
  edges?: ResizeEdges;
  prevLock?: SnapLock;
};

export type SnapLine = {
  axis: "x" | "y";
  coord: number;
  from: number;
  to: number;
  kind: AxisKind;
  ticks?: number[];
};

export type GapGuide = {
  axis: "x" | "y";
  from: number;
  to: number;
  cross: number;
  size: number;
};

export type DistanceGuide = {
  axis: "x" | "y";
  from: number;
  to: number;
  cross: number;
  size: number;
  target: "parent" | "sibling";
};

export type SnapResult = {
  rect: Rect;
  lines: SnapLine[];
  gaps: GapGuide[];
  lock: SnapLock;
  centeredX: boolean;
  centeredY: boolean;
};

export type AlignAction =
  | "left"
  | "center"
  | "right"
  | "top"
  | "middle"
  | "bottom"
  | "distribute-h"
  | "distribute-v"
  | "tidy";

export type AlignItem = { id: string; rect: Rect; movable: boolean };
export type PositionUpdate = { id: string; left?: number; top?: number };

const PRIORITY: Record<AxisKind, number> = {
  "page-center": 1,
  center: 2,
  edge: 2,
  padding: 3,
  gap: 4,
  grid: 5,
};

const EPS = 0.6;
const roundPx = (v: number) => Math.round(v);

type AxisCandidate = {
  pos: number; // resulting left (for x) or top (for y) or edge coord (for resize)
  kind: AxisKind;
  dist: number;
  priority: number;
};

function overlaps1D(a0: number, a1: number, b0: number, b1: number): boolean {
  return Math.max(a0, b0) < Math.min(a1, b1) - 1;
}

function collectGapTargetsForDrag(
  rawRect: Rect,
  siblings: GuideCandidate[],
  axis: "x" | "y",
): AxisCandidate[] {
  const out: AxisCandidate[] = [];
  const rawStart = axis === "x" ? rawRect.x : rawRect.y;
  const rawSize = axis === "x" ? rawRect.w : rawRect.h;
  const rawCross0 = axis === "x" ? rawRect.y : rawRect.x;
  const rawCross1 = axis === "x" ? rawRect.y + rawRect.h : rawRect.x + rawRect.w;

  const band = siblings
    .filter((s) => {
      const c0 = axis === "x" ? s.rect.y : s.rect.x;
      const c1 = axis === "x" ? s.rect.y + s.rect.h : s.rect.x + s.rect.w;
      return overlaps1D(rawCross0, rawCross1, c0, c1);
    })
    .map((s) => ({
      start: axis === "x" ? s.rect.x : s.rect.y,
      size: axis === "x" ? s.rect.w : s.rect.h,
      end: axis === "x" ? s.rect.x + s.rect.w : s.rect.y + s.rect.h,
    }))
    .sort((a, b) => a.start - b.start);

  if (band.length < 2) return out;

  // 1. Insert between an adjacent pair (L before rawRect, R after rawRect) -> equal gap on both sides.
  for (let i = 0; i < band.length; i++) {
    const L = band[i];
    if (L.end > rawStart + rawSize * 0.5) continue;
    for (let j = i + 1; j < band.length; j++) {
      const R = band[j];
      if (R.start < rawStart + rawSize * 0.5) continue;
      // Only consider immediate neighbors if no other sibling sits fully inside (L.end, R.start).
      const blocked = band.some((m, k) => k !== i && k !== j && m.start >= L.end - 1 && m.end <= R.start + 1);
      if (blocked) continue;
      const space = R.start - L.end - rawSize;
      if (space >= 2) {
        const targetPos = roundPx(L.end + space / 2);
        out.push({ pos: targetPos, kind: "gap", dist: Math.abs(rawStart - targetPos), priority: PRIORITY.gap });
      }
      break;
    }
  }

  // 2. Extend an existing spacing `g` observed between two consecutive non-overlapping siblings.
  const gaps: number[] = [];
  for (let i = 0; i < band.length - 1; i++) {
    const g = band[i + 1].start - band[i].end;
    if (g >= 1) gaps.push(g);
  }
  for (const g of gaps) {
    for (const s of band) {
      const rightPos = roundPx(s.end + g);
      out.push({ pos: rightPos, kind: "gap", dist: Math.abs(rawStart - rightPos), priority: PRIORITY.gap });
      const leftPos = roundPx(s.start - g - rawSize);
      out.push({ pos: leftPos, kind: "gap", dist: Math.abs(rawStart - leftPos), priority: PRIORITY.gap });
    }
  }

  return out;
}

function collectDragCandidates(
  rawRect: Rect,
  context: SnapContext,
  axis: "x" | "y",
): AxisCandidate[] {
  const out: AxisCandidate[] = [];
  const rawStart = axis === "x" ? rawRect.x : rawRect.y;
  const rawSize = axis === "x" ? rawRect.w : rawRect.h;

  const pushTarget = (targetCoord: number, anchorOffset: number, kind: AxisKind) => {
    const pos = roundPx(targetCoord - anchorOffset);
    out.push({ pos, kind, dist: Math.abs(rawStart - pos), priority: PRIORITY[kind] });
  };

  if (context.parentRect) {
    const p = context.parentRect;
    const pStart = axis === "x" ? p.x : p.y;
    const pSize = axis === "x" ? p.w : p.h;
    const pEnd = pStart + pSize;
    const pCenter = pStart + pSize / 2;
    pushTarget(pCenter, rawSize / 2, "page-center");
    pushTarget(pStart, 0, "edge");
    pushTarget(pEnd, rawSize, "edge");

    if (context.parentPadding) {
      const padA = axis === "x" ? context.parentPadding.left : context.parentPadding.top;
      const padB = axis === "x" ? context.parentPadding.right : context.parentPadding.bottom;
      if (padA > 0) pushTarget(pStart + padA, 0, "padding");
      if (padB > 0) pushTarget(pEnd - padB, rawSize, "padding");
    }
  }

  for (const s of context.siblings) {
    const sStart = axis === "x" ? s.rect.x : s.rect.y;
    const sSize = axis === "x" ? s.rect.w : s.rect.h;
    const sEnd = sStart + sSize;
    const sCenter = sStart + sSize / 2;
    pushTarget(sCenter, rawSize / 2, "center");
    pushTarget(sStart, 0, "edge");
    pushTarget(sStart, rawSize, "edge");
    pushTarget(sEnd, 0, "edge");
    pushTarget(sEnd, rawSize, "edge");
  }

  out.push(...collectGapTargetsForDrag(rawRect, context.siblings, axis));
  return out;
}

function collectEdgeCandidates(
  rawEdge: number,
  context: SnapContext,
  axis: "x" | "y",
): AxisCandidate[] {
  const out: AxisCandidate[] = [];
  const push = (targetCoord: number, kind: AxisKind) => {
    const pos = roundPx(targetCoord);
    out.push({ pos, kind, dist: Math.abs(rawEdge - pos), priority: PRIORITY[kind] });
  };

  if (context.parentRect) {
    const p = context.parentRect;
    const pStart = axis === "x" ? p.x : p.y;
    const pSize = axis === "x" ? p.w : p.h;
    const pEnd = pStart + pSize;
    push(pStart + pSize / 2, "page-center");
    push(pStart, "edge");
    push(pEnd, "edge");
    if (context.parentPadding) {
      const padA = axis === "x" ? context.parentPadding.left : context.parentPadding.top;
      const padB = axis === "x" ? context.parentPadding.right : context.parentPadding.bottom;
      if (padA > 0) push(pStart + padA, "padding");
      if (padB > 0) push(pEnd - padB, "padding");
    }
  }

  for (const s of context.siblings) {
    const sStart = axis === "x" ? s.rect.x : s.rect.y;
    const sSize = axis === "x" ? s.rect.w : s.rect.h;
    push(sStart + sSize / 2, "center");
    push(sStart, "edge");
    push(sStart + sSize, "edge");
  }
  return out;
}

function pickBestCandidate(
  rawCoord: number,
  candidates: AxisCandidate[],
  threshold: number,
  exitThreshold: number,
  prev: { snapped: number; kind: AxisKind } | undefined,
): { snapped: number; kind: AxisKind } | null {
  const within = candidates.filter((c) => c.dist <= threshold);
  within.sort((a, b) => a.priority - b.priority || a.dist - b.dist);
  const best = within[0] ?? null;

  if (prev) {
    const lockDist = Math.abs(rawCoord - prev.snapped);
    const lockStillValid = candidates.some((c) => Math.abs(c.pos - prev.snapped) <= EPS && c.kind === prev.kind);
    if (lockStillValid && lockDist <= exitThreshold) {
      const prevPri = PRIORITY[prev.kind];
      if (!best || best.priority > prevPri || (best.priority === prevPri && best.dist >= threshold * 0.4)) {
        return prev;
      }
    }
  }

  return best ? { snapped: best.pos, kind: best.kind } : null;
}

function buildAxisLines(
  rect: Rect,
  context: SnapContext,
  axis: "x" | "y",
  activeSides: { start: boolean; center: boolean; end: boolean },
): { lines: SnapLine[]; centered: boolean } {
  const lines: SnapLine[] = [];
  let centered = false;

  const rStart = axis === "x" ? rect.x : rect.y;
  const rSize = axis === "x" ? rect.w : rect.h;
  const rEnd = rStart + rSize;
  const rCenter = rStart + rSize / 2;
  const c0 = axis === "x" ? rect.y : rect.x;
  const c1 = axis === "x" ? rect.y + rect.h : rect.x + rect.w;

  const byCoord = new Map<number, SnapLine>();
  const addMatch = (coord: number, minC: number, maxC: number, kind: AxisKind, ticks?: number[]) => {
    const key = Math.round(coord * 2) / 2;
    const existing = byCoord.get(key);
    if (existing) {
      existing.from = Math.min(existing.from, minC);
      existing.to = Math.max(existing.to, maxC);
      if (PRIORITY[kind] < PRIORITY[existing.kind]) existing.kind = kind;
      if (ticks?.length) existing.ticks = [...(existing.ticks ?? []), ...ticks];
      return;
    }
    const line: SnapLine = { axis, coord: key, from: minC, to: maxC, kind, ticks: ticks ? [...ticks] : undefined };
    byCoord.set(key, line);
    lines.push(line);
  };

  if (context.parentRect) {
    const p = context.parentRect;
    const pStart = axis === "x" ? p.x : p.y;
    const pSize = axis === "x" ? p.w : p.h;
    const pEnd = pStart + pSize;
    const pCenter = pStart + pSize / 2;
    const pc0 = axis === "x" ? p.y : p.x;
    const pc1 = axis === "x" ? p.y + p.h : p.x + p.w;

    if (activeSides.center && Math.abs(rCenter - pCenter) <= EPS) {
      centered = true;
      addMatch(pCenter, pc0, pc1, "page-center");
    }
    if (activeSides.start && Math.abs(rStart - pStart) <= EPS) {
      addMatch(pStart, pc0, pc1, "edge");
    }
    if (activeSides.end && Math.abs(rEnd - pEnd) <= EPS) {
      addMatch(pEnd, pc0, pc1, "edge");
    }
    if (context.parentPadding) {
      const padA = axis === "x" ? context.parentPadding.left : context.parentPadding.top;
      const padB = axis === "x" ? context.parentPadding.right : context.parentPadding.bottom;
      if (padA > 0 && activeSides.start && Math.abs(rStart - (pStart + padA)) <= EPS) {
        addMatch(pStart + padA, pc0, pc1, "padding");
      }
      if (padB > 0 && activeSides.end && Math.abs(rEnd - (pEnd - padB)) <= EPS) {
        addMatch(pEnd - padB, pc0, pc1, "padding");
      }
    }
  }

  for (const s of context.siblings) {
    const sStart = axis === "x" ? s.rect.x : s.rect.y;
    const sSize = axis === "x" ? s.rect.w : s.rect.h;
    const sEnd = sStart + sSize;
    const sCenter = sStart + sSize / 2;
    const sc0 = axis === "x" ? s.rect.y : s.rect.x;
    const sc1 = axis === "x" ? s.rect.y + s.rect.h : s.rect.x + s.rect.w;
    const minC = Math.min(c0, sc0);
    const maxC = Math.max(c1, sc1);

    if (activeSides.center && Math.abs(rCenter - sCenter) <= EPS) {
      addMatch(sCenter, minC, maxC, "center", [c0, c1, sc0, sc1]);
    }
    if (activeSides.start && Math.abs(rStart - sStart) <= EPS) {
      addMatch(sStart, minC, maxC, "edge", [c0, c1, sc0, sc1]);
    }
    if (activeSides.start && Math.abs(rStart - sEnd) <= EPS) {
      addMatch(sEnd, minC, maxC, "edge", [c0, c1, sc0, sc1]);
    }
    if (activeSides.end && Math.abs(rEnd - sStart) <= EPS) {
      addMatch(sStart, minC, maxC, "edge", [c0, c1, sc0, sc1]);
    }
    if (activeSides.end && Math.abs(rEnd - sEnd) <= EPS) {
      addMatch(sEnd, minC, maxC, "edge", [c0, c1, sc0, sc1]);
    }
  }

  return { lines, centered };
}

function buildGapGuides(rect: Rect, siblings: GuideCandidate[], axis: "x" | "y"): GapGuide[] {
  const c0 = axis === "x" ? rect.y : rect.x;
  const c1 = axis === "x" ? rect.y + rect.h : rect.x + rect.w;
  const rStart = axis === "x" ? rect.x : rect.y;
  const rSize = axis === "x" ? rect.w : rect.h;

  type Item = { start: number; end: number; c0: number; c1: number; isDragged: boolean };
  const items: Item[] = [{ start: rStart, end: rStart + rSize, c0, c1, isDragged: true }];
  for (const s of siblings) {
    const sc0 = axis === "x" ? s.rect.y : s.rect.x;
    const sc1 = axis === "x" ? s.rect.y + s.rect.h : s.rect.x + s.rect.w;
    if (!overlaps1D(c0, c1, sc0, sc1)) continue;
    const sStart = axis === "x" ? s.rect.x : s.rect.y;
    const sSize = axis === "x" ? s.rect.w : s.rect.h;
    items.push({ start: sStart, end: sStart + sSize, c0: sc0, c1: sc1, isDragged: false });
  }
  if (items.length < 3) return [];
  items.sort((a, b) => a.start - b.start);

  // Skip overlapping chains so gap lines stay clean and readable.
  const segments: { from: number; to: number; cross: number; size: number; touchesDragged: boolean }[] = [];
  for (let i = 0; i < items.length - 1; i++) {
    const A = items[i], B = items[i + 1];
    const gap = B.start - A.end;
    if (gap < 1) continue;
    const ov0 = Math.max(A.c0, B.c0);
    const ov1 = Math.min(A.c1, B.c1);
    const cross = ov1 > ov0 ? (ov0 + ov1) / 2 : ((A.c0 + A.c1) / 2 + (B.c0 + B.c1) / 2) / 2;
    segments.push({
      from: A.end,
      to: B.start,
      cross,
      size: Math.round(gap),
      touchesDragged: A.isDragged || B.isDragged,
    });
  }

  const out: GapGuide[] = [];
  const draggedGaps = segments.filter((s) => s.touchesDragged);
  const used = new Set<number>();
  for (const dg of draggedGaps) {
    const matching = segments.filter((s) => Math.abs((s.to - s.from) - (dg.to - dg.from)) <= 1);
    if (matching.length >= 2) {
      for (const m of matching) {
        const idx = segments.indexOf(m);
        if (used.has(idx)) continue;
        used.add(idx);
        out.push({ axis, from: m.from, to: m.to, cross: m.cross, size: m.size });
      }
    }
  }
  return out;
}

export function computeSnapGuides(
  rawRect: Rect,
  context: SnapContext,
  options: SnapOptions = {},
): SnapResult {
  const z = Math.max(0.05, options.zoom ?? 1);
  const smartOn = options.smartGuides !== false;
  const gridOn = Boolean(options.snapGrid);
  const gridSize = Math.max(1, options.gridSize ?? 8);
  const bypass = Boolean(options.bypass);
  const edges = options.edges;

  const roundGrid = (v: number) => Math.round(v / gridSize) * gridSize;

  if (bypass) {
    return {
      rect: {
        x: roundPx(rawRect.x),
        y: roundPx(rawRect.y),
        w: Math.max(1, roundPx(rawRect.w)),
        h: Math.max(1, roundPx(rawRect.h)),
      },
      lines: [],
      gaps: [],
      lock: {},
      centeredX: false,
      centeredY: false,
    };
  }

  const threshold = 6 / z;
  const exitThreshold = Math.max(threshold * 1.35, threshold + 2 / z);
  const lock: SnapLock = {};
  let rect: Rect;
  let activeX = { start: true, center: true, end: true };
  let activeY = { start: true, center: true, end: true };

  if (edges) {
    // Resize mode: only snap active edges.
    let x = rawRect.x, y = rawRect.y, w = rawRect.w, h = rawRect.h;
    const rawRight = rawRect.x + rawRect.w;
    const rawBottom = rawRect.y + rawRect.h;
    activeX = { start: Boolean(edges.left), center: false, end: Boolean(edges.right) };
    activeY = { start: Boolean(edges.top), center: false, end: Boolean(edges.bottom) };

    if (edges.left) {
      const cands = smartOn ? collectEdgeCandidates(rawRect.x, context, "x").filter((c) => c.pos < rawRight - 1) : [];
      const best = pickBestCandidate(rawRect.x, cands, threshold, exitThreshold, options.prevLock?.x);
      if (best) { x = best.snapped; w = Math.max(1, rawRight - x); lock.x = best; }
      else if (gridOn) { x = Math.min(rawRight - 1, roundGrid(rawRect.x)); w = Math.max(1, rawRight - x); }
      else { x = roundPx(rawRect.x); w = Math.max(1, roundPx(rawRight - x)); }
    } else if (edges.right) {
      const cands = smartOn ? collectEdgeCandidates(rawRight, context, "x").filter((c) => c.pos > rawRect.x + 1) : [];
      const best = pickBestCandidate(rawRight, cands, threshold, exitThreshold, options.prevLock?.x);
      if (best) { w = Math.max(1, best.snapped - rawRect.x); lock.x = best; }
      else if (gridOn) { w = Math.max(1, roundGrid(rawRight) - roundPx(rawRect.x)); }
      else { w = Math.max(1, roundPx(rawRect.w)); }
      x = roundPx(x);
    } else {
      x = roundPx(x); w = Math.max(1, roundPx(w));
    }

    if (edges.top) {
      const cands = smartOn ? collectEdgeCandidates(rawRect.y, context, "y").filter((c) => c.pos < rawBottom - 1) : [];
      const best = pickBestCandidate(rawRect.y, cands, threshold, exitThreshold, options.prevLock?.y);
      if (best) { y = best.snapped; h = Math.max(1, rawBottom - y); lock.y = best; }
      else if (gridOn) { y = Math.min(rawBottom - 1, roundGrid(rawRect.y)); h = Math.max(1, rawBottom - y); }
      else { y = roundPx(rawRect.y); h = Math.max(1, roundPx(rawBottom - y)); }
    } else if (edges.bottom) {
      const cands = smartOn ? collectEdgeCandidates(rawBottom, context, "y").filter((c) => c.pos > rawRect.y + 1) : [];
      const best = pickBestCandidate(rawBottom, cands, threshold, exitThreshold, options.prevLock?.y);
      if (best) { h = Math.max(1, best.snapped - rawRect.y); lock.y = best; }
      else if (gridOn) { h = Math.max(1, roundGrid(rawBottom) - roundPx(rawRect.y)); }
      else { h = Math.max(1, roundPx(rawRect.h)); }
      y = roundPx(y);
    } else {
      y = roundPx(y); h = Math.max(1, roundPx(h));
    }

    rect = { x: roundPx(x), y: roundPx(y), w: Math.max(1, roundPx(w)), h: Math.max(1, roundPx(h)) };
  } else {
    // Drag mode
    const candsX = smartOn ? collectDragCandidates(rawRect, context, "x") : [];
    const candsY = smartOn ? collectDragCandidates(rawRect, context, "y") : [];
    const bestX = pickBestCandidate(rawRect.x, candsX, threshold, exitThreshold, options.prevLock?.x);
    const bestY = pickBestCandidate(rawRect.y, candsY, threshold, exitThreshold, options.prevLock?.y);

    let x = roundPx(rawRect.x);
    let y = roundPx(rawRect.y);
    if (bestX) { x = bestX.snapped; lock.x = bestX; }
    else if (gridOn) { x = roundGrid(rawRect.x); }

    if (bestY) { y = bestY.snapped; lock.y = bestY; }
    else if (gridOn) { y = roundGrid(rawRect.y); }

    rect = { x, y, w: Math.max(1, roundPx(rawRect.w)), h: Math.max(1, roundPx(rawRect.h)) };
  }

  if (!smartOn) {
    return { rect, lines: [], gaps: [], lock, centeredX: false, centeredY: false };
  }

  const xRes = buildAxisLines(rect, context, "x", activeX);
  const yRes = buildAxisLines(rect, context, "y", activeY);
  const gaps = edges ? [] : [
    ...buildGapGuides(rect, context.siblings, "x"),
    ...buildGapGuides(rect, context.siblings, "y"),
  ];

  return {
    rect,
    lines: [...xRes.lines, ...yRes.lines],
    gaps,
    lock,
    centeredX: xRes.centered,
    centeredY: yRes.centered,
  };
}

/**
 * Alt-key distance measurements from `rect` to nearest overlapping siblings (or parent container bounds).
 */
export function computeDistanceGuides(rect: Rect, context: SnapContext): DistanceGuide[] {
  const out: DistanceGuide[] = [];
  const rRight = rect.x + rect.w;
  const rBottom = rect.y + rect.h;
  const rCx = rect.x + rect.w / 2;
  const rCy = rect.y + rect.h / 2;

  let leftDist = Infinity, leftFrom = 0, leftTarget: "parent" | "sibling" = "parent";
  let rightDist = Infinity, rightTo = 0, rightTarget: "parent" | "sibling" = "parent";
  let topDist = Infinity, topFrom = 0, topTarget: "parent" | "sibling" = "parent";
  let bottomDist = Infinity, bottomTo = 0, bottomTarget: "parent" | "sibling" = "parent";

  if (context.parentRect) {
    const p = context.parentRect;
    if (rect.x >= p.x) { leftDist = rect.x - p.x; leftFrom = p.x; leftTarget = "parent"; }
    if (p.x + p.w >= rRight) { rightDist = p.x + p.w - rRight; rightTo = p.x + p.w; rightTarget = "parent"; }
    if (rect.y >= p.y) { topDist = rect.y - p.y; topFrom = p.y; topTarget = "parent"; }
    if (p.y + p.h >= rBottom) { bottomDist = p.y + p.h - rBottom; bottomTo = p.y + p.h; bottomTarget = "parent"; }
  }

  for (const s of context.siblings) {
    const sr = s.rect;
    const sRight = sr.x + sr.w, sBottom = sr.y + sr.h;
    if (overlaps1D(rect.y, rBottom, sr.y, sBottom)) {
      if (sRight <= rect.x + 0.5 && rect.x - sRight < leftDist) {
        leftDist = rect.x - sRight; leftFrom = sRight; leftTarget = "sibling";
      }
      if (sr.x >= rRight - 0.5 && sr.x - rRight < rightDist) {
        rightDist = sr.x - rRight; rightTo = sr.x; rightTarget = "sibling";
      }
    }
    if (overlaps1D(rect.x, rRight, sr.x, sRight)) {
      if (sBottom <= rect.y + 0.5 && rect.y - sBottom < topDist) {
        topDist = rect.y - sBottom; topFrom = sBottom; topTarget = "sibling";
      }
      if (sr.y >= rBottom - 0.5 && sr.y - rBottom < bottomDist) {
        bottomDist = sr.y - rBottom; bottomTo = sr.y; bottomTarget = "sibling";
      }
    }
  }

  if (Number.isFinite(leftDist) && leftDist >= 1) {
    out.push({ axis: "x", from: leftFrom, to: rect.x, cross: rCy, size: Math.round(leftDist), target: leftTarget });
  }
  if (Number.isFinite(rightDist) && rightDist >= 1) {
    out.push({ axis: "x", from: rRight, to: rightTo, cross: rCy, size: Math.round(rightDist), target: rightTarget });
  }
  if (Number.isFinite(topDist) && topDist >= 1) {
    out.push({ axis: "y", from: topFrom, to: rect.y, cross: rCx, size: Math.round(topDist), target: topTarget });
  }
  if (Number.isFinite(bottomDist) && bottomDist >= 1) {
    out.push({ axis: "y", from: rBottom, to: bottomTo, cross: rCx, size: Math.round(bottomDist), target: bottomTarget });
  }
  return out;
}

export function unionRect(rects: Rect[]): Rect | null {
  if (!rects.length) return null;
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  for (const r of rects) {
    x0 = Math.min(x0, r.x);
    y0 = Math.min(y0, r.y);
    x1 = Math.max(x1, r.x + r.w);
    y1 = Math.max(y1, r.y + r.h);
  }
  return { x: x0, y: y0, w: x1 - x0, h: y1 - y0 };
}

/**
 * Pure position calculator for Align Left/Center/Right/Top/Middle/Bottom, Distribute H/V, and Tidy Up.
 * Returns only items whose rounded `left` or `top` actually changed.
 */
export function computeAlignUpdates(
  items: AlignItem[],
  action: AlignAction,
  referenceBounds?: Rect | null,
): PositionUpdate[] {
  const movable = items.filter((it) => it.movable);
  if (!movable.length) return [];

  const bounds = referenceBounds ?? unionRect(movable.map((it) => it.rect));
  if (!bounds) return [];

  const updates: PositionUpdate[] = [];

  if (action === "left" || action === "center" || action === "right" || action === "top" || action === "middle" || action === "bottom") {
    for (const it of movable) {
      const { x, y, w, h } = it.rect;
      let nextX = Math.round(x);
      let nextY = Math.round(y);
      if (action === "left") nextX = Math.round(bounds.x);
      else if (action === "center") nextX = Math.round(bounds.x + (bounds.w - w) / 2);
      else if (action === "right") nextX = Math.round(bounds.x + bounds.w - w);
      else if (action === "top") nextY = Math.round(bounds.y);
      else if (action === "middle") nextY = Math.round(bounds.y + (bounds.h - h) / 2);
      else if (action === "bottom") nextY = Math.round(bounds.y + bounds.h - h);

      const patch: PositionUpdate = { id: it.id };
      if (nextX !== Math.round(x)) patch.left = nextX;
      if (nextY !== Math.round(y)) patch.top = nextY;
      if (patch.left !== undefined || patch.top !== undefined) updates.push(patch);
    }
    return updates;
  }

  if (action === "distribute-h" || action === "distribute-v") {
    if (movable.length < 3) return [];
    const horiz = action === "distribute-h";
    const sorted = [...movable].sort((a, b) => (horiz ? a.rect.x - b.rect.x : a.rect.y - b.rect.y));
    const first = sorted[0].rect;
    const last = sorted[sorted.length - 1].rect;
    const start = horiz ? first.x : first.y;
    const end = horiz ? last.x + last.w : last.y + last.h;
    const totalSpan = sorted.reduce((sum, it) => sum + (horiz ? it.rect.w : it.rect.h), 0);
    const gap = (end - start - totalSpan) / (sorted.length - 1);

    let cursor = start;
    for (const it of sorted) {
      const nextCoord = Math.round(cursor);
      const curCoord = Math.round(horiz ? it.rect.x : it.rect.y);
      if (nextCoord !== curCoord) {
        updates.push(horiz ? { id: it.id, left: nextCoord } : { id: it.id, top: nextCoord });
      }
      cursor += (horiz ? it.rect.w : it.rect.h) + gap;
    }
    return updates;
  }

  // action === "tidy"
  if (movable.length < 2) return [];
  const xs = movable.map((it) => it.rect.x);
  const ys = movable.map((it) => it.rect.y);
  const spanX = Math.max(...xs) - Math.min(...xs);
  const spanY = Math.max(...ys) - Math.min(...ys);
  const horiz = spanX >= spanY;
  const sorted = [...movable].sort((a, b) => (horiz ? a.rect.x - b.rect.x : a.rect.y - b.rect.y));

  // Infer target gap (nearest 4px multiple, at least 0)
  const rawGaps: number[] = [];
  for (let i = 0; i < sorted.length - 1; i++) {
    const a = sorted[i].rect, b = sorted[i + 1].rect;
    rawGaps.push(horiz ? b.x - (a.x + a.w) : b.y - (a.y + a.h));
  }
  const avgGap = rawGaps.reduce((s, g) => s + g, 0) / rawGaps.length;
  const tidyGap = Math.max(0, Math.round(avgGap / 4) * 4);

  // Align cross-axis: align leading edge if already close (<= 16px spread), otherwise align centers.
  const crossStarts = sorted.map((it) => (horiz ? it.rect.y : it.rect.x));
  const crossSpread = Math.max(...crossStarts) - Math.min(...crossStarts);
  const anchorCrossStart = Math.round(Math.min(...crossStarts));
  const avgCrossCenter = Math.round(sorted.reduce((s, it) => s + (horiz ? it.rect.y + it.rect.h / 2 : it.rect.x + it.rect.w / 2), 0) / sorted.length);

  let cursor = Math.round(horiz ? sorted[0].rect.x : sorted[0].rect.y);
  for (const it of sorted) {
    const targetMain = Math.round(cursor);
    const targetCross = crossSpread <= 16
      ? anchorCrossStart
      : Math.round(avgCrossCenter - (horiz ? it.rect.h / 2 : it.rect.w / 2));

    const nextX = horiz ? targetMain : targetCross;
    const nextY = horiz ? targetCross : targetMain;
    const patch: PositionUpdate = { id: it.id };
    if (nextX !== Math.round(it.rect.x)) patch.left = nextX;
    if (nextY !== Math.round(it.rect.y)) patch.top = nextY;
    if (patch.left !== undefined || patch.top !== undefined) updates.push(patch);

    cursor += (horiz ? it.rect.w : it.rect.h) + tidyGap;
  }
  return updates;
}
