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
    if (mod && k === "z") { e.preventDefault(); return api("POST", e.shiftKey ? "/api/redo" : "/api/undo"); }
    if (mod && k === "y") { e.preventDefault(); return api("POST", "/api/redo"); }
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
    const tools: Record<string, string> = { v: "select", h: "hand", f: "frame", r: "rect", t: "text", c: "comment" };
    if (!e.shiftKey && tools[k]) return setTool(tools[k]);
    const S = ed.S;
    if (!ed.sel || !S) return;
    if (ed.multi.length) {
      if (k === "delete" || k === "backspace") { e.preventDefault(); return removeSelected(); }
      if (k === "escape") return select(null);
      const nudgeMap: Record<string, [number, number]> = { arrowleft: [-1, 0], arrowright: [1, 0], arrowup: [0, -1], arrowdown: [0, 1] };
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
    const arrows: Record<string, [number, number]> = { arrowleft: [-1, 0], arrowright: [1, 0], arrowup: [0, -1], arrowdown: [0, 1] };
    if (arrows[k] && n.styles.position === "absolute") {
      e.preventDefault();
      const step = e.shiftKey ? 10 : 1;
      patchStyles(ed.sel, { left: num(n.styles.left) + arrows[k][0] * step, top: num(n.styles.top) + arrows[k][1] * step });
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
