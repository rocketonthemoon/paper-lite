// Startup: the editor's initial state, the live connection, drag and resize (interact.js), and the read-only
// handles the browser tests and the devtools console use.
import { initRuntime, isDesktop } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { api, app, stage, toast } from "./core.ts";
import { applyView, flushViewSave, render, updateOverlay } from "./render.ts";
import { select, setTool } from "./selection.ts";
import interact from "interactjs";
import { setupInteract } from "./drag.ts";
import { dashEl, openDashboard, promptNewProject, renderDashboard } from "./dashboard.ts";
import { connect, setRightTab } from "./sync.ts";
import { openNewComment, renderCommentPins } from "./comments.ts";

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  setTool("select");
  applyView();
  setRightTab(ed.rightTab);
  if (isDesktop()) {
    window.runtime?.EventsOn?.("desktop:toast", (msg) => {
      if (typeof msg === "string" && msg) toast(msg, { ms: 5000 });
    });
    window.runtime?.EventsOn?.("desktop:open-dashboard", () => openDashboard(true));
    window.runtime?.EventsOn?.("desktop:new-project", () => promptNewProject());
    void initRuntime().then((info) => {
      connect();
      if (!info) return;
      if (ed.S) render();
      if (!dashEl.hidden) renderDashboard();
    });
  } else {
    connect();
  }
  // Opened at /#dashboard: show it once everything above (including window.weft) is set up.
  if (location.hash === "#dashboard") openDashboard(true);
  document.fonts?.ready.then(updateOverlay);
  window.addEventListener("pagehide", flushViewSave);
  setupInteract();

  // Read-only handles on the editor state for the browser tests and the devtools console (the editor's module-level
  // names are not globals).
  for (const [name, get] of Object.entries({
    S: () => ed.S, sel: () => ed.sel, tool: () => ed.tool, view: () => ed.view, hoverId: () => ed.hoverId, editingId: () => ed.editingId,
    busy: () => ed.busy, pendingRender: () => ed.pendingRender, activeThreadId: () => ed.activeThreadId, projects: () => ed.projects,
    comments: () => ed.comments,
  })) Object.defineProperty(window, name, { get, configurable: true });
  Object.assign(window, { interact, app, stage, api, toast, render, select, setTool, openDashboard, openNewComment, renderCommentPins });
}
