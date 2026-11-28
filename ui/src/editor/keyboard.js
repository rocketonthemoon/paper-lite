// Keyboard shortcuts for the canvas (tools, nudging, undo / redo, zoom, copy / paste, …).
import { ed } from "./state.js";
import { $, $input, api, commentThreadEl, isTextNode, num, patchStyles, setSnap, snapInput, stage, toast, topmostSelected, nodeOf } from "./core.js";
import { copyExport, openPreview, toggleFlex } from "./inspector.js";
import { batchEdit, duplicateSelected, removeSelected, select, selectMany, setTool, startEdit } from "./selection.js";
import { zoomCmd } from "./view.js";
import { openProjectMenu, projectMenu } from "./projects.js";
import { cmdkEl, openCmdk } from "./cmdk.js";
import { closeDashModal, dashEl, dashModal, openDashboard } from "./dashboard.js";
import { exportMenu, openExportMenu, setUiHidden, setZoomMenuOpen } from "./chrome.js";
import { closeCommentThread } from "./comments.js";

/** @param {KeyboardEvent} e */
const typing = (e) => {
  const t = /** @type {HTMLElement | null} */ (e.target);
  return Boolean(t?.matches?.("input, textarea, select") || t?.isContentEditable);
};

// Listeners and initial state; ./index.js runs each module's setup() once, in startup order.
export function setup() {
  document.addEventListener("keydown", (e) => {
    const mod = e.ctrlKey || e.metaKey;
    const k = e.key.toLowerCase();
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
    if (mod && k === "z") { e.preventDefault(); return api("POST", e.shiftKey ? "/api/redo" : "/api/undo"); }
    if (mod && k === "y") { e.preventDefault(); return api("POST", "/api/redo"); }
    if (mod && k === "d") { e.preventDefault(); return duplicateSelected(); }
    if (mod && k === "c") { if (getSelection()?.toString()) return; e.preventDefault(); return copyExport("html", ed.sel); }
    if (mod && (k === "=" || k === "+")) { e.preventDefault(); return zoomCmd("in"); }
    if (mod && k === "-") { e.preventDefault(); return zoomCmd("out"); }
    if (mod && k === "0") { e.preventDefault(); return zoomCmd("100"); }
    if (mod && e.key === "\\") { e.preventDefault(); return setUiHidden(); }
    if (mod || e.altKey) return;
    if (e.shiftKey && (e.code === "Digit1" || e.key === "!")) return zoomCmd("fit");
    if (e.shiftKey && (e.code === "Digit2" || e.key === "@" || e.key === '"')) return zoomCmd("selection");
    if (e.shiftKey && (e.code === "Digit0" || e.key === ")" || e.key === "=")) return zoomCmd("100");
    if (e.shiftKey && k === "g") { setSnap(!snapInput.checked); toast(snapInput.checked ? "Snap 8px on" : "Snap 8px off"); return; }
    if (e.shiftKey && k === "a" && ed.sel) return toggleFlex(ed.sel);
    if (!commentThreadEl.hidden && k === "escape") { e.preventDefault(); return closeCommentThread(); }
    /** @type {Record<string, string>} */
    const tools = { v: "select", h: "hand", f: "frame", r: "rect", t: "text", c: "comment" };
    if (!e.shiftKey && tools[k]) return setTool(tools[k]);
    const S = ed.S;
    if (!ed.sel || !S) return;
    if (ed.multi.length) {
      if (k === "delete" || k === "backspace") { e.preventDefault(); return removeSelected(); }
      if (k === "escape") return select(null);
      /** @type {Record<string, [number, number]>} */
      const nudgeMap = { arrowleft: [-1, 0], arrowright: [1, 0], arrowup: [0, -1], arrowdown: [0, 1] };
      const nudge = nudgeMap[k];
      if (nudge) {
        e.preventDefault();
        const step = e.shiftKey ? 10 : 1;
        const ops = topmostSelected().filter((id) => S.nodes[id].styles.position === "absolute").map((id) => {
          const st = S.nodes[id].styles;
          return { op: "update", id, patch: { styles: { left: num(st.left) + nudge[0] * step, top: num(st.top) + nudge[1] * step } } };
        });
        if (ops.length) batchEdit(ops);
      }
      return;
    }
    if (!e.shiftKey && k === "p") return openPreview(ed.sel);
    const n = S.nodes[ed.sel];
    if (k === "delete" || k === "backspace") { e.preventDefault(); return removeSelected(); }
    if (k === "escape" || (k === "enter" && e.shiftKey)) return select(n.parentId === S.rootId ? null : n.parentId);
    if (k === "enter") { e.preventDefault(); if (isTextNode(ed.sel)) return startEdit(ed.sel); if (n.children[0]) select(n.children[0]); return; }
    /** @type {Record<string, [number, number]>} */
    const arrows = { arrowleft: [-1, 0], arrowright: [1, 0], arrowup: [0, -1], arrowdown: [0, 1] };
    if (arrows[k] && n.styles.position === "absolute") {
      e.preventDefault();
      const step = e.shiftKey ? 10 : 1;
      patchStyles(ed.sel, { left: num(n.styles.left) + arrows[k][0] * step, top: num(n.styles.top) + arrows[k][1] * step });
    }
  });
  document.addEventListener("keyup", (e) => { if (e.code === "Space" || e.key === " ") { ed.spaceDown = false; stage.classList.remove("pan-ready"); } });
  window.addEventListener("blur", () => { ed.spaceDown = false; stage.classList.remove("pan-ready"); });
}
