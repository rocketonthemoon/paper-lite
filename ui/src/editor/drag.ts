// Drag and resize of the selected layer, with interact.js (bundled from npm). The preview moves the
// element directly; the server gets one patch when the gesture ends. Dragging any layer of a multi-selection moves
// all of them (those placed absolutely), saved as one undo step.
import interact from "interactjs";
import { ed } from "./state.ts";
import { GRID, elOf, lastApiError, num, patchStyles, snapInput, toast, topmostSelected } from "./core.ts";
import { layoutSize, markStale, render, scheduleOverlay, updateOverlay } from "./render.ts";
import { batchEdit, select } from "./selection.ts";
import {
  computeDistanceGuides,
  computeSnapGuides,
  unionRect,
  type Rect,
  type ResizeEdges,
  type SnapLock,
} from "./align.ts";
import { clearGuides, measureSnapContext, type MeasuredContext } from "./guides.ts";

export type DragItem = { id: string, el: HTMLElement, x0: number, y0: number, w: number, h: number, x?: number, y?: number };
export type MultiDragOp = {
  items: DragItem[],
  union0: Rect,
  dx: number,
  dy: number,
  measured: MeasuredContext | null,
  lock: SnapLock,
};
export type SingleDragOp = {
  id: string,
  el: HTMLElement,
  x0: number,
  y0: number,
  w: number,
  h: number,
  dx: number,
  dy: number,
  x?: number,
  y?: number,
  measured: MeasuredContext | null,
  lock: SnapLock,
};
export type ResizeOp = {
  id: string,
  el: HTMLElement,
  abs: boolean,
  rawW: number,
  rawH: number,
  rawX: number,
  rawY: number,
  w: number,
  h: number,
  x: number,
  y: number,
  moved: boolean,
  measured: MeasuredContext | null,
  lock: SnapLock,
};
export type DeltaRect = { left: number, top: number, width: number, height: number };
export type InteractEvent = {
  target: HTMLElement,
  dx: number,
  dy: number,
  deltaRect: DeltaRect,
  edges: ResizeEdges,
  interaction: { stop: () => void },
  shiftKey?: boolean,
  ctrlKey?: boolean,
  metaKey?: boolean,
  altKey?: boolean,
};
export type { ResizeEdges };

let op: MultiDragOp | SingleDragOp | ResizeOp | null = null;
const EMPTY_CTX = { parentRect: null, parentPadding: null, siblings: [] };

function readModifiers(ev?: { shiftKey?: boolean, ctrlKey?: boolean, metaKey?: boolean, altKey?: boolean }) {
  return {
    shift: Boolean(ev?.shiftKey || ed.shiftDown),
    mod: Boolean(ev?.ctrlKey || ev?.metaKey || ed.modDown),
    alt: Boolean(ev?.altKey || ed.altDown),
  };
}

function dragStart(e: InteractEvent, id: string | undefined, fromLabel: boolean = false) {
  const S = ed.S;
  if (!S) { e.interaction.stop(); return; }
  const n = id ? S.nodes[id] : undefined;
  if (id && n && ed.multi.includes(id) && ed.tool === "select" && !ed.spaceDown && !ed.editingId) {
    const items = topmostSelected().filter((sid) => S.nodes[sid]?.styles.position === "absolute" && elOf(sid)).map((sid) => {
      const el = (elOf(sid) as HTMLElement), st = S.nodes[sid].styles; // the filter kept only rendered layers
      markStale(el);
      const sz = layoutSize(el);
      return { id: sid, el, x0: num(st.left, el.offsetLeft), y0: num(st.top, el.offsetTop), w: sz.w, h: sz.h };
    });
    if (!items.length) { e.interaction.stop(); return; }
    const union0 = unionRect(items.map((it) => ({ x: it.x0, y: it.y0, w: it.w, h: it.h })))!;
    const measured = measureSnapContext(items.map((it) => it.id));
    op = { items, union0, dx: 0, dy: 0, measured, lock: {} };
    ed.busy = true;
    ed.moveEpoch++;
    return;
  }
  if (!id || !n || ed.tool !== "select" || ed.spaceDown || ed.editingId || n.styles.position !== "absolute" || (!fromLabel && id !== ed.sel)) {
    e.interaction.stop();
    return;
  }
  const el = elOf(id);
  if (!el) { e.interaction.stop(); return; }
  const sz = layoutSize(el);
  const measured = measureSnapContext([id]);
  op = { id, el, x0: num(n.styles.left, el.offsetLeft), y0: num(n.styles.top, el.offsetTop), w: sz.w, h: sz.h, dx: 0, dy: 0, measured, lock: {} };
  markStale(el); // the drag preview sets inline left/top
  ed.busy = true;
  ed.moveEpoch++;
  if (ed.sel !== id) select(id);
}

function dragMove(e: InteractEvent) {
  if (!op) return;
  const mods = readModifiers(e);
  if ("items" in op) {
    op.dx += e.dx / ed.view.z; op.dy += e.dy / ed.view.z;
    let dx = op.dx, dy = op.dy;
    if (mods.shift) {
      if (Math.abs(dx) >= Math.abs(dy)) dy = 0;
      else dx = 0;
    }
    const rawUnion: Rect = { x: op.union0.x + dx, y: op.union0.y + dy, w: op.union0.w, h: op.union0.h };
    const ctx = op.measured?.context ?? EMPTY_CTX;
    const res = computeSnapGuides(rawUnion, ctx, {
      zoom: ed.view.z,
      smartGuides: ed.smartGuides,
      snapGrid: snapInput.checked,
      gridSize: GRID,
      bypass: mods.mod,
      prevLock: op.lock,
    });
    op.lock = res.lock;
    const sdx = res.rect.x - op.union0.x;
    const sdy = res.rect.y - op.union0.y;
    for (const it of op.items) {
      it.x = Math.round(it.x0 + sdx);
      it.y = Math.round(it.y0 + sdy);
      it.el.style.left = `${it.x}px`;
      it.el.style.top = `${it.y}px`;
    }
    const distances = mods.alt && op.measured ? computeDistanceGuides(res.rect, ctx) : [];
    const hasGuides = res.lines.length > 0 || res.gaps.length > 0;
    ed.guides = op.measured && (hasGuides || distances.length) ? {
      originEl: op.measured.originEl,
      isWorld: op.measured.isWorld,
      lines: res.lines,
      gaps: res.gaps,
      distances,
      hud: hasGuides ? {
        x: res.rect.x + res.rect.w / 2,
        y: op.measured.isWorld ? res.rect.y + res.rect.h + 28 : res.rect.y - 10,
        text: `X ${res.rect.x} · Y ${res.rect.y}`,
        centered: res.centeredX || res.centeredY,
      } : null,
    } : null;
    scheduleOverlay();
    return;
  }
  if (!("dx" in op)) return;
  op.dx += e.dx / ed.view.z; op.dy += e.dy / ed.view.z;
  let dx = op.dx, dy = op.dy;
  if (mods.shift) {
    if (Math.abs(dx) >= Math.abs(dy)) dy = 0;
    else dx = 0;
  }
  const rawRect: Rect = { x: op.x0 + dx, y: op.y0 + dy, w: op.w, h: op.h };
  const ctx = op.measured?.context ?? EMPTY_CTX;
  const res = computeSnapGuides(rawRect, ctx, {
    zoom: ed.view.z,
    smartGuides: ed.smartGuides,
    snapGrid: snapInput.checked,
    gridSize: GRID,
    bypass: mods.mod,
    prevLock: op.lock,
  });
  op.x = res.rect.x;
  op.y = res.rect.y;
  op.lock = res.lock;
  op.el.style.left = `${op.x}px`;
  op.el.style.top = `${op.y}px`;

  const distances = mods.alt && op.measured ? computeDistanceGuides(res.rect, ctx) : [];
  const hasGuides = res.lines.length > 0 || res.gaps.length > 0;
  ed.guides = op.measured && (hasGuides || distances.length) ? {
    originEl: op.measured.originEl,
    isWorld: op.measured.isWorld,
    lines: res.lines,
    gaps: res.gaps,
    distances,
    hud: hasGuides ? {
      x: res.rect.x + res.rect.w / 2,
      y: op.measured.isWorld ? res.rect.y + res.rect.h + 28 : res.rect.y - 10,
      text: `X ${res.rect.x} · Y ${res.rect.y}`,
      centered: res.centeredX || res.centeredY,
    } : null,
  } : null;
  scheduleOverlay();
}

function dragEnd() {
  if (!op) return;
  clearGuides();
  if ("items" in op) {
    const moved = op.items.filter((it) => it.x !== undefined && (it.x !== it.x0 || it.y !== it.y0));
    op = null; ed.busy = false;
    if (moved.length) void batchEdit(moved.map((it) => ({ op: "update", id: it.id, patch: { styles: { left: it.x, top: it.y } } }))).then((r) => notSaved(r, "Move"));
    else if (ed.pendingRender) render();
    else updateOverlay();
    return;
  }
  if (!("dx" in op)) return;
  const { id, x, y, x0, y0 } = op;
  op = null; ed.busy = false;
  if (x !== undefined && (x !== x0 || y !== y0)) void patchStyles(id, { left: x, top: y }).then((r) => notSaved(r, "Move"));
  else if (ed.pendingRender) render();
  else updateOverlay();
}

// Start resizing layer `id` (it must be the selected one); false when it can't be resized right now.
function beginResize(id: string | undefined, el: HTMLElement | null) {
  const n = id ? ed.S?.nodes[id] : undefined;
  if (!id || !n || !el || id !== ed.sel || ed.tool !== "select" || ed.spaceDown || ed.editingId || ed.multi.length) return false;
  markStale(el); // the resize preview sets inline width/height
  const sz = layoutSize(el);
  const rx = num(n.styles.left, el.offsetLeft);
  const ry = num(n.styles.top, el.offsetTop);
  const measured = measureSnapContext([id]);
  op = {
    id,
    el,
    abs: n.styles.position === "absolute",
    rawW: sz.w,
    rawH: sz.h,
    rawX: rx,
    rawY: ry,
    w: sz.w,
    h: sz.h,
    x: rx,
    y: ry,
    moved: false,
    measured,
    lock: {},
  };
  ed.busy = true;
  ed.moveEpoch++;
  return true;
}
function resizeStart(e: InteractEvent) {
  if (!beginResize(e.target.dataset.nodeId, e.target)) e.interaction.stop();
}
// `d`: how the box changed on screen since the last move ({ left, top, width, height }); `edges`: which edges move.
function applyResize(d: DeltaRect, edges: ResizeEdges, mods = readModifiers()) {
  if (!op || !("abs" in op)) return;
  const z = ed.view.z;
  // A layer in normal flow can't move, so it only grows or shrinks from its right and bottom edges.
  const canLeft = op.abs || !edges.left, canTop = op.abs || !edges.top;
  if (canLeft) { op.rawW = Math.max(1, op.rawW + d.width / z); if (op.abs) op.rawX += d.left / z; }
  if (canTop) { op.rawH = Math.max(1, op.rawH + d.height / z); if (op.abs) op.rawY += d.top / z; }
  op.moved = true;

  const activeEdges: ResizeEdges = op.abs ? edges : { right: edges.right, bottom: edges.bottom };
  const ctx = op.measured?.context ?? EMPTY_CTX;
  const res = computeSnapGuides(
    { x: op.rawX, y: op.rawY, w: op.rawW, h: op.rawH },
    ctx,
    {
      zoom: z,
      smartGuides: ed.smartGuides,
      snapGrid: snapInput.checked,
      gridSize: GRID,
      bypass: mods.mod,
      edges: activeEdges,
      prevLock: op.lock,
    },
  );
  op.lock = res.lock;
  op.w = res.rect.w;
  op.h = res.rect.h;
  if (op.abs) {
    op.x = res.rect.x;
    op.y = res.rect.y;
  }

  Object.assign(op.el.style, { width: `${op.w}px`, height: `${op.h}px` });
  if (op.abs) Object.assign(op.el.style, { left: `${op.x}px`, top: `${op.y}px` });

  const distances = mods.alt && op.measured ? computeDistanceGuides(res.rect, ctx) : [];
  const hasGuides = res.lines.length > 0;
  ed.guides = op.measured && (hasGuides || distances.length) ? {
    originEl: op.measured.originEl,
    isWorld: op.measured.isWorld,
    lines: res.lines,
    gaps: [],
    distances,
    hud: hasGuides ? {
      x: res.rect.x + res.rect.w / 2,
      y: op.measured.isWorld ? res.rect.y + res.rect.h + 28 : res.rect.y - 10,
      text: `${res.rect.w} × ${res.rect.h}`,
    } : null,
  } : null;

  scheduleOverlay();
}
function resizeMove(e: InteractEvent) {
  applyResize(e.deltaRect, e.edges, readModifiers(e));
}

// The corner squares on the selection box are resize grips too (they sit half outside the layer, so its own edges
// can't catch them). Dragging one resizes from that corner, with the same preview and single save as an edge.
function handleDown(e: PointerEvent) {
  const grip = (e.currentTarget as HTMLElement);
  const corner = grip.className; // nw | ne | sw | se
  if (e.button !== 0 || !ed.sel || !beginResize(ed.sel, elOf(ed.sel))) return;
  e.preventDefault();
  e.stopPropagation(); // not a click on whatever is behind the handle
  const edges = { left: corner.includes("w"), right: corner.includes("e"), top: corner.includes("n"), bottom: corner.includes("s") };
  grip.setPointerCapture?.(e.pointerId);
  let lx = e.clientX, ly = e.clientY;
  const move = (ev: PointerEvent) => {
    const dx = ev.clientX - lx, dy = ev.clientY - ly;
    lx = ev.clientX; ly = ev.clientY;
    applyResize({
      left: edges.left ? dx : 0, top: edges.top ? dy : 0,
      width: edges.right ? dx : edges.left ? -dx : 0, height: edges.bottom ? dy : edges.top ? -dy : 0,
    }, edges, readModifiers(ev));
  };
  const up = () => {
    grip.removeEventListener("pointermove", move);
    grip.removeEventListener("pointerup", up);
    grip.removeEventListener("pointercancel", up);
    resizeEnd();
  };
  grip.addEventListener("pointermove", move);
  grip.addEventListener("pointerup", up);
  grip.addEventListener("pointercancel", up);
}
function resizeEnd() {
  if (!op || !("abs" in op)) return;
  clearGuides();
  const o = op;
  op = null; ed.busy = false;
  if (!o.moved) { if (ed.pendingRender) render(); else updateOverlay(); return; }
  const styles: Record<string, unknown> = { width: o.w, height: o.h };
  if (o.abs) Object.assign(styles, { left: o.x, top: o.y });
  void patchStyles(o.id, styles).then((r) => notSaved(r, "Resize"));
}

// The drag or resize preview left the layer where the pointer put it. If the server didn't take the change,
// draw it again from the saved state so it doesn't look saved when it isn't.
function notSaved(result: unknown, what: string) {
  if (result) return;
  render();
  toast(lastApiError && lastApiError !== "offline" ? `${what} not saved: ${lastApiError}` : `${what} not saved, so the layer went back`, { ms: 4000 });
}

// A gesture cut short by alt-tab or a system dialog may never get its end event, which would leave the editor
// busy (renders deferred, keys blocked) until the next click. Cancel it: the layer goes back.
function cancelGesture() {
  if (!op) return;
  op = null; ed.busy = false;
  clearGuides();
  render();
}

export function setupInteract() {
  const syncPointerMods = (e: PointerEvent) => {
    ed.shiftDown = e.shiftKey;
    ed.modDown = e.ctrlKey || e.metaKey;
    ed.altDown = e.altKey;
  };
  window.addEventListener("pointerdown", syncPointerMods, { capture: true });
  window.addEventListener("blur", cancelGesture);
  window.addEventListener("pointermove", syncPointerMods, { capture: true });
  for (const grip of (document.querySelectorAll("#sel-box i") as NodeListOf<HTMLElement>)) grip.addEventListener("pointerdown", handleDown);
  interact("#world .is-selected")
    .draggable({ listeners: { start: (e: InteractEvent) => dragStart(e, e.target.dataset.nodeId), move: dragMove, end: dragEnd } })
    .resizable({ edges: { left: true, right: true, top: true, bottom: true }, margin: 6,
      listeners: { start: resizeStart, move: resizeMove, end: resizeEnd } })
    // Several layers selected: no resizing (it applies to one layer), so a press near an edge drags them all instead.
    .actionChecker((_pointer: unknown, _event: unknown, action: { name: string } | null) => (action?.name === "resize" && ed.multi.length ? { name: "drag" } : action));
  interact("#labels .ab-label").draggable({ listeners: { start: (e: InteractEvent) => dragStart(e, e.target.dataset.id, true), move: dragMove, end: dragEnd } });
}
