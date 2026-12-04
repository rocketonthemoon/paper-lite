// Startup: the editor's initial state, the live connection, drag and resize (interact.js), and the read-only
// handles the browser tests and the devtools console use.
import { initRuntime, isDesktop, normalizeDesktopSettings, type DesktopServerInfo, type DesktopSettings } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { api, app, pendingWrites, setLeaving, stage, toast } from "./core.ts";
import { applyView, flushViewSave, render, updateOverlay } from "./render.ts";
import { finishEdit, select, setTool } from "./selection.ts";
import interact from "interactjs";
import { setupInteract } from "./drag.ts";
import { dashEl, openDashboard, promptNewProject, renderDashboard } from "./dashboard.ts";
import { connect, currentEventSource, setRightTab } from "./sync.ts";
import { openNewComment, renderCommentPins } from "./comments.ts";
import {
  handleSettingsChanged,
  handleWorkspaceChanged,
  markInitialWorkspaceConnected,
  openDesktopSettings,
  openWorkspacePicker,
  syncWorkspaceUI,
} from "./workspace.ts";

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  setTool("select");
  applyView();
  setRightTab(ed.rightTab);
  if (isDesktop()) {
    window.runtime?.EventsOn?.("desktop:toast", (msg) => {
      if (typeof msg === "string" && msg) toast(msg, { ms: 5000 });
    });
    window.runtime?.EventsOn?.("desktop:open-dashboard", () => {
      if (!ed.desktopInfo.needsWorkspace) openDashboard(true);
    });
    window.runtime?.EventsOn?.("desktop:new-project", () => {
      if (!ed.desktopInfo.needsWorkspace) promptNewProject();
    });
    window.runtime?.EventsOn?.("desktop:open-workspace-picker", () => openWorkspacePicker(true));
    window.runtime?.EventsOn?.("desktop:open-settings", () => openDesktopSettings(true));
    window.runtime?.EventsOn?.("desktop:workspace-changed", (payload) => {
      if (!payload || typeof payload !== "object") return;
      const p = payload as { server?: Partial<DesktopServerInfo>, settings?: Partial<DesktopSettings> };
      handleWorkspaceChanged(p.server ?? (payload as Partial<DesktopServerInfo>), p.settings ?? null);
    });
    window.runtime?.EventsOn?.("desktop:settings-changed", (payload) => {
      if (!payload || typeof payload !== "object") return;
      handleSettingsChanged(payload as Partial<DesktopSettings>);
    });
    void initRuntime().then((info) => {
      if (info) {
        ed.desktopInfo = {
          publicUrl: info.publicUrl,
          mcpUrl: info.mcpUrl,
          dataDir: info.dataDir || "",
          needsWorkspace: Boolean(info.needsWorkspace),
        };
        if (info.settings) {
          ed.desktopSettings = normalizeDesktopSettings(info.settings);
        }
      }
      if (info?.needsWorkspace) {
        ed.workspacePickerOpen = true;
        syncWorkspaceUI();
        return;
      }
      markInitialWorkspaceConnected(ed.desktopInfo.dataDir);
      syncWorkspaceUI();
      connect();
      if (ed.S) render();
      if (!dashEl.hidden) renderDashboard();
    });
  } else {
    connect();
  }
  // Opened at /#dashboard: show it once everything above (including window.weft) is set up.
  if (location.hash === "#dashboard" && !isDesktop()) openDashboard(true);
  document.fonts?.ready.then(updateOverlay);
  window.addEventListener("pagehide", flushViewSave);
  // Closing or reloading the tab mid-edit: commit an open text edit or a focused inspector field (no blur fires
  // on unload), sending with keepalive so the request outlives the page. Warn first only while a change is still
  // on its way to the server.
  window.addEventListener("pagehide", () => {
    setLeaving(true);
    if (ed.editingId) finishEdit(true);
    const active = document.activeElement as HTMLElement | null;
    if (active && active !== document.body && active.matches?.("input, textarea, select")) active.blur();
  });
  window.addEventListener("pageshow", () => setLeaving(false)); // back from the back/forward cache
  window.addEventListener("beforeunload", (e) => {
    if (pendingWrites > 0) { e.preventDefault(); e.returnValue = ""; }
  });
  setupInteract();

  // Read-only handles on the editor state for the browser tests and the devtools console (the editor's module-level
  // names are not globals).
  for (const [name, get] of Object.entries({
    S: () => ed.S, sel: () => ed.sel, tool: () => ed.tool, view: () => ed.view, hoverId: () => ed.hoverId, editingId: () => ed.editingId,
    busy: () => ed.busy, pointerHeld: () => ed.pointerHeld, pendingRender: () => ed.pendingRender, activeThreadId: () => ed.activeThreadId, projects: () => ed.projects,
    comments: () => ed.comments, eventSource: currentEventSource,
  })) Object.defineProperty(window, name, { get, configurable: true });
  Object.assign(window, { interact, app, stage, api, toast, render, select, setTool, openDashboard, openNewComment, renderCommentPins });
}
