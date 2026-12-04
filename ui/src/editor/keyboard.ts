// Keyboard shortcuts for the canvas (tools, nudging, undo / redo, zoom, copy / paste, …).
import { isDesktop } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { $, $input, api, commentThreadEl, isTextNode, num, patchStyles, setSmartGuides, setSnap, snapInput, stage, toast, topmostSelected, nodeOf } from "./core.ts";
import { renderGuidesOverlay } from "./guides.ts";
import { copyExport, openPreview, toggleFlex } from "./inspector.ts";
import { batchEdit, duplicateSelected, removeSelected, select, selectMany, setTool, startEdit } from "./selection.ts";
import { zoomCmd } from "./view.ts";
import { openProjectMenu, projectMenu } from "./projects.ts";
import { cmdkEl, openCmdk } from "./cmdk.ts";
import { dashEl, openDashboard } from "./dashboard.ts";
import { closeDashModal, dashModal } from "./modals.ts";
import { exportMenu, openExportMenu, setUiHidden, setZoomMenuOpen } from "./chrome.ts";
import { closeCommentThread } from "./comments.ts";
import { desktopSettingsEl, openDesktopSettings, openWorkspacePicker, workspacePickerEl } from "./workspace.ts";

const typing = (e: KeyboardEvent) => {
  const t = (e.target as HTMLElement | null);
  return Boolean(t?.matches?.("input, textarea, select") || t?.isContentEditable);
};

// Undo / redo run one at a time with at most one more queued: holding Ctrl+Z steps back steadily and stops
// soon after the keys are released, instead of firing dozens of racing requests that overshoot.
let historyBusy = false;
let historyQueued: "undo" | "redo" | null = null;
async function historyStep(kind: "undo" | "redo") {
  if (historyBusy) { historyQueued = kind; return; }
  historyBusy = true;
  try {
    // A nudge still waiting to be sent goes first: otherwise the undo would undo the step before it, and the
    // nudge would then land on top. The undo also ends the nudge session, so the next arrow press starts from
    // where the undo put the layer, not from the nudge's old target.
    await sendNudges();
    endNudgeSession();
    // Undo is shared with agents: say so when the step being undone (or redone) is an agent's, not yours.
    const h = window.weft?.history;
    const entry = h ? h.entries[kind === "undo" ? h.cursor : h.cursor + 1] : undefined;
    const res = await api("POST", `/api/${kind}`);
    if (res?.ok && entry && entry.source === "mcp") {
      toast(`${kind === "undo" ? "Undid" : "Redid"} ${entry.agentName || "an agent"}'s “${entry.label}”`, { agent: true });
    }
  } finally {
    historyBusy = false;
    const next = historyQueued;
    historyQueued = null;
    if (next) void historyStep(next);
  }
}

// Arrow-key nudges. ed.S only moves when the server's patch comes back, so computing each press from it loses
// presses while a key repeats. Each nudge session (presses less than NUDGE_SESSION_MS apart) keeps the target
// position per layer locally and sends it at most every NUDGE_SEND_MS.
const NUDGE_SEND_MS = 100, NUDGE_SESSION_MS = 1000;
const nudgeTarget = new Map<string, { left: number, top: number }>();
const nudgeDirty = new Set<string>();
let nudgeTimer: ReturnType<typeof setTimeout> | undefined;
let lastNudge = 0;
let nudgeMoveEpoch = 0;
function endNudgeSession() {
  nudgeTarget.clear();
  lastNudge = 0;
}
function nudge(ids: string[], dx: number, dy: number) {
  const now = performance.now();
  if (nudgeMoveEpoch !== ed.moveEpoch) { nudgeMoveEpoch = ed.moveEpoch; endNudgeSession(); } // dragged or resized since
  if (now - lastNudge > NUDGE_SESSION_MS && !nudgeDirty.size) nudgeTarget.clear();
  lastNudge = now;
  for (const id of ids) {
    const n = nodeOf(id);
    if (!n || n.styles.position !== "absolute") continue;
    const cur = nudgeTarget.get(id) ?? { left: num(n.styles.left), top: num(n.styles.top) };
    nudgeTarget.set(id, { left: cur.left + dx, top: cur.top + dy });
    nudgeDirty.add(id);
  }
  if (nudgeDirty.size && !nudgeTimer) nudgeTimer = setTimeout(() => void sendNudges(), NUDGE_SEND_MS);
}
// Sends the pending nudges now (the timer calls it, and undo / redo before they run); resolves when sent.
async function sendNudges() {
  clearTimeout(nudgeTimer);
  nudgeTimer = undefined;
  const ids = [...nudgeDirty].filter((id) => nodeOf(id));
  nudgeDirty.clear();
  if (ids.length === 1) {
    const t = nudgeTarget.get(ids[0])!;
    await patchStyles(ids[0], { left: t.left, top: t.top });
  } else if (ids.length) {
    await batchEdit(ids.map((id) => { const t = nudgeTarget.get(id)!; return { op: "update", id, patch: { styles: { left: t.left, top: t.top } } }; }));
  }
}

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  document.addEventListener("keydown", (e) => {
    const mod = e.ctrlKey || e.metaKey;
    const altChanged = ed.altDown !== e.altKey;
    ed.shiftDown = e.shiftKey;
    ed.modDown = mod;
    ed.altDown = e.altKey;
    if (altChanged && !typing(e)) renderGuidesOverlay();

    const k = e.key.toLowerCase();
    if (!desktopSettingsEl.hidden) {
      if (e.key === "Escape") { e.preventDefault(); openDesktopSettings(false); }
      return;
    }
    if (!workspacePickerEl.hidden) {
      if (e.key === "Escape" && !ed.desktopInfo.needsWorkspace) { e.preventDefault(); openWorkspacePicker(false); }
      return;
    }
    if (isDesktop() && mod && k === ",") {
      e.preventDefault();
      return openDesktopSettings(true);
    }
    if (mod && k === "k") {
      e.preventDefault();
      if (!dashEl.hidden) { $input("#dash-search").focus(); $input("#dash-search").select(); return; }
      return openCmdk();
    }
    if (mod && e.shiftKey && k === "p") { e.preventDefault(); return openDashboard(); }
    if (!cmdkEl.hidden) { if (e.key === "Escape") openCmdk(false); return; }
    if (!exportMenu.hidden && e.key === "Escape") { e.preventDefault(); return openExportMenu(false); }
    if (!projectMenu.hidden && e.key === "Escape") { e.preventDefault(); return openProjectMenu(false); }
    if (!$("#zoom-menu").hidden && e.key === "Escape") { e.preventDefault(); return setZoomMenuOpen(false); }
    if (mod && k === "f" && dashEl.hidden) { e.preventDefault(); $input("#layer-filter").focus(); $input("#layer-filter").select(); return; }
    if (typing(e)) return;
    // Ctrl/Cmd+A: every layer at the selection's level (its siblings), or every artboard on the page.
    if (mod && k === "a" && dashEl.hidden && ed.S) {
      e.preventDefault();
      const parent = ed.sel ? ed.S.nodes[ed.sel]?.parentId : ed.S.rootId;
      return selectMany(nodeOf(parent)?.children || [], ed.sel);
    }
    if (!dashModal.hidden) { if (e.key === "Escape") closeDashModal(); return; }
    if (!dashEl.hidden) { if (e.key === "Escape") openDashboard(false); return; }
    if (e.code === "Space" || e.key === " ") { e.preventDefault(); if (!ed.spaceDown) { ed.spaceDown = true; stage.classList.add("pan-ready"); } return; }
    // Mid-gesture (dragging, resizing, drawing) the gesture's release writes its own result, so an undo, delete,
    // duplicate or nudge now would be overwritten or act on a layer that is about to move.
    const gesture = ed.busy || ed.pointerHeld;
    const editKey = (mod && (k === "z" || k === "y" || k === "d")) || (!mod && ["delete", "backspace", "enter", "arrowleft", "arrowright", "arrowup", "arrowdown"].includes(k));
    if (gesture && editKey) { e.preventDefault(); return; }
    if (mod && k === "z") { e.preventDefault(); return historyStep(e.shiftKey ? "redo" : "undo"); }
    if (mod && k === "y") { e.preventDefault(); return historyStep("redo"); }
    // Holding these must not repeat: one duplicate per press, and one delete (a held Delete used to walk up
    // and delete each parent in turn as the selection moved to it).
    if (e.repeat && ((mod && k === "d") || k === "delete" || k === "backspace" || k === "enter")) { e.preventDefault(); return; }
    if (mod && k === "d") { e.preventDefault(); return duplicateSelected(); }
    if (mod && k === "c") { if (getSelection()?.toString()) return; e.preventDefault(); return copyExport("html", ed.sel); }
    if (mod && (k === "=" || k === "+")) { e.preventDefault(); return zoomCmd("in"); }
    if (mod && k === "-") { e.preventDefault(); return zoomCmd("out"); }
    if (mod && k === "0") { e.preventDefault(); return zoomCmd("100"); }
    if (mod && e.key === "\\") { e.preventDefault(); return setUiHidden(); }
    if (!mod && e.altKey && e.shiftKey && k === "g") {
      e.preventDefault();
      setSmartGuides(!ed.smartGuides);
      toast(ed.smartGuides ? "Smart guides on" : "Smart guides off");
      return;
    }
    if (mod || e.altKey) return;
    if (e.shiftKey && (e.code === "Digit1" || e.key === "!")) return zoomCmd("fit");
    if (e.shiftKey && (e.code === "Digit2" || e.key === "@" || e.key === '"')) return zoomCmd("selection");
    if (e.shiftKey && (e.code === "Digit0" || e.key === ")" || e.key === "=")) return zoomCmd("100");
    if (e.shiftKey && k === "g") { setSnap(!snapInput.checked); toast(snapInput.checked ? "Snap 8px on" : "Snap 8px off"); return; }
    if (e.shiftKey && k === "a" && ed.sel) return toggleFlex(ed.sel);
    if (!commentThreadEl.hidden && k === "escape") { e.preventDefault(); return closeCommentThread(); }
    // An open comment thread is in front of the layer: Delete / Backspace there must not delete the layer.
    if (!commentThreadEl.hidden && (k === "delete" || k === "backspace")) { e.preventDefault(); return; }
    const tools: Record<string, string> = { v: "select", h: "hand", f: "frame", r: "rect", t: "text", c: "comment" };
    if (!e.shiftKey && tools[k]) return setTool(tools[k]);
    const S = ed.S;
    if (!ed.sel || !S) return;
    const arrows: Record<string, [number, number]> = { arrowleft: [-1, 0], arrowright: [1, 0], arrowup: [0, -1], arrowdown: [0, 1] };
    const step = e.shiftKey ? 10 : 1;
    if (ed.multi.length) {
      if (k === "delete" || k === "backspace") { e.preventDefault(); return removeSelected(); }
      if (k === "escape") return select(null);
      if (arrows[k]) {
        e.preventDefault();
        nudge(topmostSelected(), arrows[k][0] * step, arrows[k][1] * step);
      }
      return;
    }
    if (!e.shiftKey && k === "p") return openPreview(ed.sel);
    // The selected layer can be gone (an agent deleted it) before the deferred render clears the selection.
    const n = nodeOf(ed.sel);
    if (!n) { if (k === "escape") select(null); return; }
    if (k === "delete" || k === "backspace") { e.preventDefault(); return removeSelected(); }
    if (k === "escape" || (k === "enter" && e.shiftKey)) return select(n.parentId === S.rootId || !nodeOf(n.parentId) ? null : n.parentId);
    if (k === "enter") { e.preventDefault(); if (isTextNode(ed.sel)) return startEdit(ed.sel); if (n.children[0]) select(n.children[0]); return; }
    if (arrows[k] && n.styles.position === "absolute") {
      e.preventDefault();
      nudge([ed.sel], arrows[k][0] * step, arrows[k][1] * step);
    }
  });
  document.addEventListener("keyup", (e) => {
    const altChanged = ed.altDown !== e.altKey;
    ed.shiftDown = e.shiftKey;
    ed.modDown = e.ctrlKey || e.metaKey;
    ed.altDown = e.altKey;
    if (altChanged) renderGuidesOverlay();
    if (e.code === "Space" || e.key === " ") { ed.spaceDown = false; stage.classList.remove("pan-ready"); }
  });
  window.addEventListener("blur", () => {
    const hadAlt = ed.altDown;
    ed.spaceDown = false;
    ed.shiftDown = false;
    ed.modDown = false;
    ed.altDown = false;
    stage.classList.remove("pan-ready");
    if (hadAlt) renderGuidesOverlay();
  });
}
