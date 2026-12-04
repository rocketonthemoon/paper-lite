// Selection, inline text editing, creating / duplicating / deleting layers, and the current tool.
import { ed } from "./state.ts";
import { nodeOf, api, elOf, expanded, isTextNode, markSelected, patch, saveExpanded, selectedIds, stage, toast, topmostSelected } from "./core.ts";
import { confirmAction } from "./modals.ts";
import { markStale, render, renderLayers, updateOverlay } from "./render.ts";
import { renderInspector } from "./inspector.ts";

export function select(id: string | null) {
  ed.pendingSel = null; // an explicit choice wins over a selection still waiting on the server (e.g. a fresh duplicate)
  ed.pendingMulti = null;
  ed.selEpoch += 1;
  const wasMulti = ed.multi.length > 0;
  ed.multi = [];
  if (id === ed.sel && !wasMulti) return;
  if (ed.editingId) finishEdit(true);
  ed.sel = id;
  const S = ed.S;
  if (ed.sel && S) { for (let p = S.nodes[ed.sel]?.parentId; p && p !== S.rootId; p = S.nodes[p]?.parentId) expanded.add(p); saveExpanded(); }
  markSelected();
  renderLayers();
  renderInspector(true);
  updateOverlay();
  shareSelection();
}

// Several layers at once (marquee, Shift+click, Ctrl+A). `primary` is the one the inspector shows.
export function selectMany(ids: string[], primary: string | null = null) {
  const S = ed.S;
  if (!S) return;
  const list = [...new Set(ids)].filter((id) => S.nodes[id] && id !== S.rootId);
  if (list.length <= 1) return select(list[0] ?? null);
  ed.pendingSel = null;
  ed.pendingMulti = null;
  ed.selEpoch += 1;
  if (ed.editingId) finishEdit(true);
  ed.multi = list;
  ed.sel = primary && list.includes(primary) ? primary : list[list.length - 1];
  for (const id of list) for (let p = S.nodes[id].parentId; p && p !== S.rootId; p = S.nodes[p]?.parentId) expanded.add(p);
  saveExpanded();
  markSelected();
  renderLayers();
  renderInspector(true);
  updateOverlay();
  shareSelection();
}

// Shift / Ctrl / Cmd + click: add a layer to the selection, or take it out.
export function toggleSelected(id: string) {
  const cur = selectedIds();
  if (cur.includes(id)) selectMany(cur.filter((x) => x !== id));
  else selectMany([...cur, id], id);
}

// While a marquee is dragged: outline what it covers, without rebuilding the inspector and layers on every move.
export function previewSelection(ids: string[]) {
  const S = ed.S;
  if (!S) return;
  const list = [...new Set(ids)].filter((id) => S.nodes[id]);
  ed.multi = list.length > 1 ? list : [];
  ed.sel = list[list.length - 1] ?? null;
  markSelected();
  updateOverlay();
}

let shareTimer: ReturnType<typeof setTimeout> | undefined;
export function shareSelection() {
  clearTimeout(shareTimer);
  shareTimer = setTimeout(() => api("POST", "/api/selection", { ids: selectedIds() }), 120);
}

// Several edits as one undo step (see POST /api/nodes/batch).
export const batchEdit = (ops: Record<string, unknown>[]) => api("POST", "/api/nodes/batch", { ops });

export function pathTo(id: string) {
  const S = ed.S;
  if (!S) return [];
  const path: string[] = [];
  for (let n = nodeOf(id); n && n.id !== S.rootId; n = nodeOf(n.parentId)) path.unshift(n.id);
  return path;
}

export function pickTarget(deepest: string) {
  const path = pathTo(deepest);
  if (ed.sel) {
    const i = path.indexOf(ed.sel);
    if (i > 0) return ed.sel;
    const pi = path.indexOf(nodeOf(ed.sel)?.parentId ?? "");
    if (pi >= 0 && path[pi + 1]) return path[pi + 1];
  }
  return path[1] || path[0];
}

export function startEdit(id: string) {
  const el = elOf(id);
  if (!el) { ed.pendingEdit = id; return; }
  if (!isTextNode(id)) return;
  select(id);
  ed.editingId = id;
  ed.editOriginal = ed.S?.nodes[id]?.text ?? "";
  el.contentEditable = "plaintext-only";
  if (el.contentEditable !== "plaintext-only") el.contentEditable = "true";
  el.classList.add("editing");
  el.focus();
  const range = document.createRange();
  range.selectNodeContents(el);
  const s = getSelection(); s?.removeAllRanges(); s?.addRange(range);
  // Escape and Enter both keep what was typed, as in Figma: dropping the typing on Escape lost work (Ctrl+Z undoes
  // an edit you didn't want). The listeners last for this edit only, so editing the same layer again doesn't stack them.
  ed.editListeners?.abort();
  const listeners = (ed.editListeners = new AbortController());
  const signal = listeners.signal;
  el.addEventListener("keydown", (k) => {
    k.stopPropagation();
    if (k.isComposing || k.keyCode === 229) return; // Enter / Escape belong to the IME while composing
    if (k.key === "Escape" || (k.key === "Enter" && !k.shiftKey)) { k.preventDefault(); finishEdit(true); }
  }, { signal });
  editDraft = ed.editOriginal;
  el.addEventListener("input", () => { editDraft = el.innerText.replace(/\n$/, ""); updateOverlay(); }, { signal });
  el.addEventListener("blur", () => finishEdit(true), { signal });
}

// What has been typed into the layer being edited, kept so it can be offered back if the element goes away.
let editDraft = "";
export function finishEdit(commit: boolean) {
  if (!ed.editingId) return;
  const id = ed.editingId;
  const el = elOf(id);
  ed.editingId = null;
  ed.editListeners?.abort();
  ed.editListeners = null;
  const text = el ? el.innerText.replace(/\n$/, "") : editDraft;
  if (el) { el.contentEditable = "false"; el.classList.remove("editing"); markStale(el); }
  getSelection()?.removeAllRanges();
  if (!commit || text === ed.editOriginal) return render();
  // Another tab or an agent can change (or delete) the layer while it is being typed into: the canvas holds
  // their update back until the edit ends, so say so instead of silently overwriting it.
  const now = ed.S?.nodes[id];
  if (!now) {
    toast("This layer was deleted while you were editing", { action: "Copy text", onAction: () => void navigator.clipboard?.writeText(text), ms: 8000 });
    return render();
  }
  if ((now.text ?? "") !== ed.editOriginal) {
    const theirs = now.text ?? "";
    void confirmAction(`Someone else changed this text while you were typing. It now reads “${theirs.length > 80 ? `${theirs.slice(0, 80)}…` : theirs}”. Replace it with your text?`, { title: "Text changed meanwhile", okText: "Use mine" }).then((ok) => {
      if (ok && ed.S?.nodes[id]) patch(id, { text });
      else render();
    });
    return;
  }
  patch(id, { text });
}

// One delete / duplicate at a time: a second press while the first request runs would act on the same (or a
// stale) selection.
let removing = false, duplicating = false;
export async function removeSelected() {
  if (removing) return;
  removing = true;
  try { await removeSelectedNow(); } finally { removing = false; }
}
async function removeSelectedNow() {
  if (ed.multi.length) {
    const epoch = ed.selEpoch;
    const ok = await batchEdit(topmostSelected().map((id) => ({ op: "delete", id })));
    if (ok && ed.selEpoch === epoch) select(null);
    return;
  }
  if (!ed.sel || !ed.S?.nodes[ed.sel]) return;
  const epoch = ed.selEpoch, parent = ed.S.nodes[ed.sel].parentId;
  const ok = await api("DELETE", `/api/nodes/${encodeURIComponent(ed.sel)}`);
  if (ok && ed.selEpoch === epoch) select(parent === ed.S.rootId || !nodeOf(parent) ? null : parent);
}

// Only jump to the new layer if the user hasn't selected something else (or switched tools) while the request ran.
export async function duplicateSelected() {
  if (duplicating) return;
  duplicating = true;
  try { await duplicateSelectedNow(); } finally { duplicating = false; }
}
async function duplicateSelectedNow() {
  if (ed.multi.length) {
    const epoch = ed.selEpoch;
    const res = await batchEdit(topmostSelected().map((id) => ({ op: "duplicate", id })));
    // The copies arrive over SSE; render() selects them once they are all there.
    if (res && ed.selEpoch === epoch) { ed.pendingMulti = res.results.map((r: { id: string }) => r.id); render(); }
    return;
  }
  if (!ed.sel || !ed.S?.nodes[ed.sel]) return;
  const epoch = ed.selEpoch;
  const dup = await api("POST", `/api/nodes/${encodeURIComponent(ed.sel)}/duplicate`);
  if (dup && ed.selEpoch === epoch) { ed.pendingSel = dup.id; render(); }
}

export async function createNode(body: Record<string, unknown>, { edit = false }: { edit?: boolean } = {}) {
  const epoch = ed.selEpoch, fromToolEpoch = ed.toolEpoch;
  const node = await api("POST", "/api/nodes", body);
  if (!node || ed.selEpoch !== epoch) return;
  ed.pendingSel = node.id;
  if (edit) ed.pendingEdit = node.id;
  render();
  // Only fall back to Select if nobody picked a tool since this layer was drawn (e.g. pressing R again to draw
  // another rectangle while this request was in flight must not be undone mid-gesture).
  if (ed.toolEpoch === fromToolEpoch) setTool("select");
}

export function setTool(t: string) {
  ed.tool = t;
  ed.toolEpoch += 1;
  (document.querySelectorAll(".tool") as NodeListOf<HTMLElement>).forEach((b) => b.classList.toggle("on", b.dataset.tool === t));
  stage.className = `tool-${t}`;
  updateOverlay();
}
