// Live sync and the right panel: the SSE connection (state patches, history, projects, presence, comments,
// fonts, focus), the right panel tabs, and window.weft, the bridge the Svelte components read.
import { store } from "../lib/storage.ts";
import { desktopAppBindings, folderDisplayName, isDesktop, publicOrigin } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { answerAudit, answerMeasure } from "./measure.ts";
import { $, closestTo, GENERIC_FONTS, parseStored, SVG_TAGS, TAGS, TEXT_TAGS, VOID_TAGS, ago, api, clock, commentsPanelEl, errMsg, fullStamp, stamp, elOf, expanded, inspector, num, plural, px, rightHead, setStreamDown, toast, viewKey, world } from "./core.ts";
import { applyView, baseStylesOf, flushViewSave, kebabCss, flushRender, layerRows, markMcpFreshNodes, render, renderLayers, resolveVars, rootOf, rulesUsing, scheduleRender, setViewportOverride, updateOverlay } from "./render.ts";
import { classableStyles, copyText, ctxAction, downloadZip, hex6, inspectorAction, inspectorChange, inspectorFocusin, inspectorFocusout, inspectorInput, inspectorKeydown, inspectorModel, renderInspector, renderRightHead, rightHeadModel } from "./inspector.ts";
import { createNode, select, shareSelection, toggleSelected } from "./selection.ts";
import { fitTo, worldBounds } from "./view.ts";
import { labelPointerDown } from "./pointer.ts";
import { canNestIn, dropLayer, hoverLayer, renameLayer, renameRow, toggleExpanded } from "./layers.ts";
import { fontStack, renderFontList } from "./fonts.ts";
import { pagesModel } from "./pages.ts";
import { openProjectMenu, projectMenuModel } from "./projects.ts";
import { buildCmdkEntries, openCmdk } from "./cmdk.ts";
import { clearDashSearch, dashEl, dashMenuAction, dashModel, loadThumb, openDashMenu, openDashboard, openProjectFromDash, renderDashActivity, renderDashboard, revertSession } from "./dashboard.ts";
import { closeDashModal, confirmAction } from "./modals.ts";
import { exportAction, exportMenuModel, openExportMenu } from "./chrome.ts";
import { closeCommentThread, commentPins, commentRows, commentThread, focusAgentNode, openCommentThread, renderCommentPins, renderCommentThread, renderCommentsPanel, submitComment, updateCommentsBadge } from "./comments.ts";
import {
  browseAndSelectWorkspace,
  browseDesktopFolder,
  chooseWorkspaceFolder,
  desktopStateModel,
  openDesktopSettings,
  openFolderInOS,
  openWorkspacePicker,
  removeRecentWorkspace,
  saveDesktopSettings,
  useDefaultWorkspace,
} from "./workspace.ts";

// The undo history and checkpoints as the server sends them (GET /api/history and the "history" event).
let hist: import("../lib/types.ts").HistoryState = { entries: [], cursor: -1, limit: 60, checkpoints: [] };
let activeES: EventSource | null = null;
export const currentEventSource = () => activeES;
let syncGen = 0;
let firstProjects = true;
let fontsCssLoaded = false;
let desktopEventsRegistered = false;
let desktopSnapshotPending = false;
// Events that change S are applied one at a time, so a resync (below) can't interleave with a patch.
let syncChain: Promise<unknown> = Promise.resolve();
let lastResync = -Infinity;
const RESYNC_SPACING_MS = 250;
const serially = (fn: () => unknown) => { syncChain = syncChain.then(fn).catch((err) => console.error("[weft] sync", err)); };
const historyEl = $("#history-panel");
function renderHistory() {
  window.weft.history = hist;
  window.weft.events.dispatchEvent(new Event("history"));
}

function applyState(source: string, state: import("./state.ts").Doc) {
  const prevS = ed.S;
  const prevProject = prevS?.id, prevKey = viewKey();
  if (source === "mcp" && prevS && prevS.id === state.id && prevS.rootId === state.rootId) {
    const pageSet = new Set(state.pages || []);
    const freshIds: string[] = [];
    for (const id of Object.keys(state.nodes)) {
      if (!prevS.nodes[id] && !pageSet.has(id)) freshIds.push(id);
    }
    if (freshIds.length) markMcpFreshNodes(freshIds);
  }
  ed.S = state;
  if (!dashEl.hidden) $("#dash-back-label").textContent = "Back to canvas";
  if (viewKey() === prevKey) return scheduleRender(); // same page: coalesce a burst of patches into one frame
  flushViewSave();
  if (prevProject && prevProject !== ed.S.id) expanded.clear();
  ed.sel = null; ed.hoverId = null; ed.pendingSel = ed.pendingSel && ed.S.nodes[ed.pendingSel] ? ed.pendingSel : null;
  const saved = parseStored(store.get(viewKey() ?? ""), isSavedView);
  if (saved) ed.view = saved;
  applyView();
  render();
  if (!saved) requestAnimationFrame(() => { const b = worldBounds([...world.children]); if (b) fitTo(b, 1); });
  shareSelection();
}

const isSavedView = (v: unknown): v is typeof ed.view => {
  const o = v as { x?: unknown, y?: unknown, z?: unknown } | null;
  return typeof o === "object" && o !== null && [o.x, o.y, o.z].every((n) => typeof n === "number" && Number.isFinite(n)) && (o.z as number) > 0;
};

function handleServerEvent(eventName: string, data: any, gen: number) {
  if (gen !== syncGen) return;
  switch (eventName) {
    case "state":
      serially(() => {
        if (gen !== syncGen || !data) return;
        const { source, state } = data;
        if (state) applyState(source, state);
      });
      break;
    // Edits arrive as patches of changed nodes on top of a known version. If this tab missed one (or is on another
    // project), it reloads the whole document instead.
    case "patch":
      serially(async () => {
        if (gen !== syncGen || !data) return;
        const p = data;
        if (!ed.S || ed.S.id !== p.id || ed.S.version !== p.baseVersion) {
          if (ed.S && ed.S.id === p.id && p.version <= ed.S.version) return; // already have this (e.g. after a resync)
          // Behind: reload the whole document. Wait briefly first when the last reload was recent, so a burst
          // of patches with gaps costs one fetch, not one per gap; patches queued meanwhile run after it and
          // are dropped above if the reload already includes them.
          const sinceResync = performance.now() - lastResync;
          if (sinceResync < RESYNC_SPACING_MS) await new Promise((r) => setTimeout(r, RESYNC_SPACING_MS - sinceResync));
          if (gen !== syncGen) return;
          lastResync = performance.now();
          const full = await api("GET", "/api/state");
          if (gen !== syncGen) return;
          if (full) applyState(p.source, full);
          return;
        }
        const nextNodes = { ...ed.S.nodes };
        for (const [id, n] of Object.entries<import("../lib/types.ts").Layer | null>(p.nodes)) {
          if (n) nextNodes[id] = n;
          else delete nextNodes[id];
        }
        applyState(p.source, { ...ed.S, nodes: nextNodes, version: p.version, name: p.name, pages: p.pages, rootId: p.rootId, rootCss: p.rootCss || ed.S.rootCss, components: p.components || ed.S.components });
      });
      break;
    case "history":
      hist = data || { entries: [], cursor: -1, limit: 60, checkpoints: [] };
      renderHistory();
      break;
    case "projects":
      ed.projects = data?.projects || [];
      // A fresh install (only the blank startup project, never edited) opens on the dashboard, like Figma's file
      // browser, instead of an empty canvas. Once per page load, and not when the URL asks for something.
      if (firstProjects) {
        firstProjects = false;
        if (!location.hash && dashEl.hidden && ed.projects.length === 1 && ed.projects[0].placeholder) openDashboard(true);
      }
      window.weft.events.dispatchEvent(new Event("projects"));
      if (!dashEl.hidden) renderDashboard();
      break;
    case "activity":
      ed.activitySessions = data?.sessions || [];
      if (!dashEl.hidden) renderDashActivity();
      break;
    case "fonts": {
      const { fonts, v, rev } = data || {};
      ed.fontLib = fonts || [];
      ed.fontsRev = rev ?? 0;
      renderFontList();
      if (v || (!fontsCssLoaded && isDesktop())) {
        fontsCssLoaded = true;
        ($("#fonts-css") as HTMLLinkElement).href = `/fonts.css?v=${v || rev || Date.now()}`;
        document.fonts?.ready.then(updateOverlay);
      }
      if (ed.S && !ed.sel) renderInspector();
      break;
    }
    // After any patches already received, so the answer reflects the version the server asked about.
    case "measure":
      serially(() => { if (gen === syncGen && data) { flushRender(); answerMeasure(data); } });
      break;
    case "audit":
      serially(() => { if (gen === syncGen && data) { flushRender(); answerAudit(data); } });
      break;
    case "presence": {
      if (!data) break;
      ed.agentNodes = data.nodes || [];
      ed.agentCursors = data.agents || [];
      ed.agentActive = data.active || [];
      // A section placeholder is drawn in the layout itself, so a change to them needs a render.
      if (JSON.stringify(data.pending || []) !== JSON.stringify(ed.agentPending)) { ed.agentPending = data.pending || []; scheduleRender(); }
      const hasAgent = ed.agentNodes.length > 0 || ed.agentActive.length > 0;
      const st = $("#agent-status");
      st.textContent = ed.agentNodes.length ? `MCP · ${ed.agentNodes.length}` : ed.agentActive.length ? "MCP · active" : "MCP · ready";
      st.classList.toggle("on", hasAgent);
      const chip = $("#top-agent-chip");
      if (chip) {
        chip.hidden = !hasAgent;
        if (hasAgent) {
          const byAgent = new Map<string, { id: string, name: string, color: string, live: boolean, title: string }>();
          for (const a of ed.agentActive) {
            byAgent.set(a.id, {
              id: "",
              name: a.name || "Agent",
              color: a.color || "",
              live: a.mode !== "look",
              title: [a.name || "Agent", a.phase || a.tool].filter(Boolean).join(" · "),
            });
          }
          for (const c of ed.agentCursors) {
            const prev = byAgent.get(c.id);
            const nodeId = c.nodeIds?.[0] || ed.agentNodes[0]?.id || "";
            const title = [c.name || prev?.name || "Agent", c.tool, c.detail].filter(Boolean).join(" · ");
            byAgent.set(c.id, {
              id: nodeId,
              name: c.name || prev?.name || "Agent",
              color: c.color || prev?.color || "",
              live: c.mode !== "look",
              title,
            });
          }
          const items = byAgent.size
            ? [...byAgent.values()]
            : [{
                id: ed.agentNodes[0]?.id || "",
                name: "Agent",
                color: ed.agentNodes[0]?.color || "",
                live: true,
                title: `Agent editing ${plural(ed.agentNodes.length, "layer")}`,
              }];
          const els: HTMLElement[] = items.map((item) => {
            const btn = document.createElement("button");
            btn.type = "button";
            btn.className = `agent-avatar${item.live ? " live" : ""}`;
            if (item.color) btn.style.background = item.color;
            btn.title = item.title;
            btn.setAttribute("aria-label", item.title);
            btn.textContent = item.name.trim()[0]?.toUpperCase() || "A";
            btn.onclick = () => { if (item.id) focusAgentNode(item.id); };
            return btn;
          });
          const lead = [...ed.agentActive].sort((a, b) => (a.mode === "look" ? 1 : 0) - (b.mode === "look" ? 1 : 0) || b.at - a.at)[0];
          if (lead) {
            const pill = document.createElement("span");
            pill.className = `agent-live-pill${lead.mode === "look" ? " look" : ""}`;
            if (lead.color && lead.mode !== "look") pill.style.setProperty("--pill-accent", lead.color);
            const dots = document.createElement("em");
            dots.className = "agent-dot-grid";
            dots.setAttribute("aria-hidden", "true");
            for (let i = 0; i < 6; i++) {
              const d = document.createElement("i");
              if (lead.color) d.style.background = lead.color;
              dots.append(d);
            }
            const label = document.createElement("span");
            label.textContent = `${lead.name} · ${lead.phase}`;
            pill.append(dots, label);
            if (lead.tool && lead.mode !== "look") {
              const toolEl = document.createElement("code");
              toolEl.className = "agent-live-tool";
              toolEl.textContent = lead.tool;
              pill.append(toolEl);
            }
            els.push(pill);
          }
          chip.replaceChildren(...els);
        } else {
          chip.replaceChildren();
        }
      }
      renderLayers();
      if (ed.S) renderRightHead();
      if (!commentsPanelEl.hidden) renderCommentsPanel();
      updateOverlay();
      if (ed.followAgent && ed.agentNodes.length && ed.S) {
        const now = Date.now();
        if (now - ed.followTimer > 600) {
          ed.followTimer = now;
          const els = ed.agentNodes.flatMap((a) => { const el = elOf(a.id); return el ? [el] : []; });
          if (els.length) requestAnimationFrame(() => fitTo(worldBounds(els), 2));
        }
      }
      break;
    }
    case "comments": {
      if (!data) break;
      ed.comments = data.comments || [];
      updateCommentsBadge();
      renderLayers();
      renderCommentPins();
      if (!commentsPanelEl.hidden) renderCommentsPanel();
      if (ed.activeThreadId) renderCommentThread();
      if (data.replyNotification) {
        const rn = data.replyNotification;
        toast(`${rn.author || "Agent"} replied to your comment`, {
          agent: true,
          action: "View",
          onAction: () => openCommentThread(rn.commentId),
        });
      }
      break;
    }
    case "focus": {
      const { ids, zoom }: { ids?: string[], zoom?: boolean } = data || {};
      if (!ed.S) return;
      if (!ids || !ids.length) { ed.pendingSel = null; ed.sel = null; render(); return; }
      const id = ids[0];
      if (!id || !ed.S.nodes[id]) return;
      ed.pendingSel = id;
      render();
      if (zoom) {
        const els = ids.flatMap((nid) => { const el = elOf(nid); return el ? [el] : []; });
        requestAnimationFrame(() => fitTo(worldBounds(els), 2));
      }
      toast("Agent selected a layer");
      break;
    }
  }
}

export function resetSyncState() {
  syncGen += 1;
  desktopSnapshotPending = false;
  fontsCssLoaded = false;
  firstProjects = true;
  if (activeES) {
    activeES.close();
    activeES = null;
  }
  hist = { entries: [], cursor: -1, limit: 60, checkpoints: [] };
  renderHistory();
  window.weft.events.dispatchEvent(new Event("projects"));
}

export function setRightTab(tab: string) {
  if (!$("#right-tabs").querySelector(`[data-tab="${CSS.escape(tab)}"]`)) tab = "design";
  ed.rightTab = tab;
  store.set("weft:right-tab", tab);
  for (const b of ($("#right-tabs").children as HTMLCollectionOf<HTMLElement>)) {
    b.classList.toggle("on", b.dataset.tab === tab);
    b.setAttribute("aria-selected", String(b.dataset.tab === tab));
  }
  const design = tab === "design";
  rightHead.hidden = !design;
  inspector.hidden = !design;
  historyEl.hidden = tab !== "history";
  if (design) renderInspector(true);
  if (tab === "history") renderHistory();
  ed.renderRightPanels?.();
}

export function connect() {
  if (activeES) {
    activeES.close();
    activeES = null;
  }
  syncGen += 1;
  const myGen = syncGen;
  firstProjects = true;
  const live = $("#live");
  const bindings = isDesktop() ? desktopAppBindings() : undefined;
  if (bindings?.GetSyncSnapshot) {
    if (!desktopEventsRegistered) {
      desktopEventsRegistered = true;
      window.runtime?.EventsOn?.("desktop:sse", (payload) => {
        if (ed.desktopInfo.needsWorkspace || desktopSnapshotPending) return;
        if (!payload || typeof payload !== "object") return;
        const { event, data } = payload as { event?: string, data?: unknown };
        if (typeof event === "string" && event) handleServerEvent(event, data, syncGen);
      });
    }
    desktopSnapshotPending = true;
    live.classList.remove("live");
    $("#live-text").textContent = "Syncing…";
    void bindings.GetSyncSnapshot().then((snapshot) => {
      if (myGen !== syncGen || ed.desktopInfo.needsWorkspace) return;
      desktopSnapshotPending = false;
      if (!snapshot || typeof snapshot !== "object") {
        live.classList.remove("live");
        $("#live-text").textContent = "Offline";
        return;
      }
      handleServerEvent("state", snapshot.state, myGen);
      handleServerEvent("projects", snapshot.projects, myGen);
      handleServerEvent("fonts", snapshot.fonts, myGen);
      handleServerEvent("presence", snapshot.presence, myGen);
      handleServerEvent("history", snapshot.history, myGen);
      handleServerEvent("comments", snapshot.comments, myGen);
      handleServerEvent("activity", snapshot.activity, myGen);
      live.classList.add("live");
      $("#live-text").textContent = "Live · synced";
      serially(() => { if (myGen === syncGen && ed.S) shareSelection(); });
    }).catch((err) => {
      if (myGen !== syncGen) return;
      desktopSnapshotPending = false;
      live.classList.remove("live");
      $("#live-text").textContent = "Offline";
      toast(errMsg(err), { ms: 4000 });
    });
    return;
  }

  const eventsUrl = isDesktop() ? `${publicOrigin()}/events?role=editor` : "/events?role=editor";
  const es = new EventSource(eventsUrl); // editor tabs also measure layers for get_computed_styles
  activeES = es;
  clearTimeout(reconnectTimer);
  es.addEventListener("open", () => {
    reconnectDelay = RECONNECT_MIN_MS;
    live.classList.add("live"); $("#live-text").textContent = "Live · synced";
    setStreamDown(false);
    if (ed.S) shareSelection();
  });
  es.addEventListener("error", () => {
    if (myGen !== syncGen) return;
    live.classList.remove("live");
    setStreamDown(true);
    if (es.readyState !== EventSource.CLOSED) { $("#live-text").textContent = "Reconnecting…"; return; }
    // The browser gives up for good when /events answers with an error status (a 403 after the address
    // changed, a restarted server mid-upgrade). Start a new connection ourselves, backing off up to 30s.
    const wait = reconnectDelay;
    reconnectDelay = Math.min(reconnectDelay * 2, RECONNECT_MAX_MS);
    $("#live-text").textContent = `Disconnected · retrying in ${Math.round(wait / 1000)}s`;
    reconnectTimer = setTimeout(() => { if (myGen === syncGen) connect(); }, wait);
  });
  for (const name of ["state", "patch", "history", "projects", "activity", "fonts", "measure", "audit", "presence", "comments", "focus"]) {
    es.addEventListener(name, (ev) => {
      let data: unknown;
      try { data = JSON.parse(ev.data); } catch (err) {
        console.warn(`[weft] ignored a malformed "${name}" event`, err); // one bad frame mustn't stop the rest
        return;
      }
      handleServerEvent(name, data, myGen);
    });
  }
}
const RECONNECT_MIN_MS = 1000, RECONNECT_MAX_MS = 30_000;
let reconnectDelay = RECONNECT_MIN_MS;
let reconnectTimer: ReturnType<typeof setTimeout> | undefined;

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
// Bridge to the Svelte components in ui/src (loaded after this script): helpers they call and live data they
// render. renderHistory() hands the latest history to the Svelte History panel (ui/src/components/HistoryPanel).
// Its return type is window.weft's type (ui/src/globals.d.ts).
export function weftBridge() {
  return {
    api, toast, clock, stamp, fullStamp, confirm: confirmAction, history: hist, events: new EventTarget(),
    // Command palette (CommandPalette.svelte)
    cmdkEntries: () => buildCmdkEntries(),
    closeCmdk: () => openCmdk(false),
    // Inspector (inspector/*.svelte): its data and the helpers its templates use
    inspectorModel: () => inspectorModel(),
    h: { px, num, hex6, resolveVars, baseStylesOf, rulesUsing, kebabCss, fontStack, classableStyles, TAGS, TEXT_TAGS, VOID_TAGS, SVG_TAGS },
    // Inspector header (RightHead.svelte)
    rightHeadModel: () => rightHeadModel(),
    // Project menu (ProjectMenu.svelte)
    projectMenu: () => projectMenuModel(),
    closeProjectMenu: () => openProjectMenu(false),
    openDashboard: () => openDashboard(true),
    downloadZip: (id: string | undefined) => downloadZip(id),
    // Desktop workspace & settings (WorkspacePicker.svelte, DesktopSettingsModal.svelte)
    isDesktop: () => isDesktop(),
    desktopState: () => desktopStateModel(),
    openWorkspacePicker: (open?: boolean) => openWorkspacePicker(open),
    openDesktopSettings: (open?: boolean) => openDesktopSettings(open),
    browseFolder: (title?: string, defaultDir?: string) => browseDesktopFolder(title, defaultDir),
    chooseWorkspace: (dir: string) => chooseWorkspaceFolder(dir),
    browseAndSelectWorkspace: () => browseAndSelectWorkspace(),
    useDefaultWorkspace: () => useDefaultWorkspace(),
    saveDesktopSettings: (next: import("../lib/desktop.ts").DesktopSettings) => saveDesktopSettings(next),
    removeRecentWorkspace: (dir: string) => removeRecentWorkspace(dir),
    openFolderInOS: (dir?: string) => openFolderInOS(dir),
    folderDisplayName: (dir: string) => folderDisplayName(dir),
    // Dashboard (dashboard/*.svelte)
    dashboard: () => dashModel(),
    loadThumb: (el: HTMLElement, p: import("./state.ts").ProjectRow) => loadThumb(el, p),
    clearDashSearch: () => clearDashSearch(),
    ago: (iso: string) => ago(iso),
    plural: (n: number, word: string) => plural(n, word),
    // Pages (PagesList.svelte)
    pages: () => pagesModel(),
    // Layers tree (LayersPanel.svelte)
    layerRows: () => layerRows(),
    select: (id: string | null) => select(id),
    toggleSelect: (id: string) => toggleSelected(id),
    toggleExpanded: (id: string) => toggleExpanded(id),
    hoverLayer: (id: string | null) => hoverLayer(id),
    renameLayer: (id: string, name: string) => renameLayer(id, name),
    canNestIn: (dragId: string | null, targetId: string) => canNestIn(dragId, targetId),
    dropLayer: (id: string, targetId: string, zone: string | null) => dropLayer(id, targetId, zone),
    // Comments tab (CommentsPanel.svelte)
    commentRows: () => commentRows(),
    openCommentThread: (id: string) => openCommentThread(id),
    get showResolvedPins() { return ed.showResolvedPins; },
    set showResolvedPins(on) { ed.showResolvedPins = Boolean(on); renderCommentPins(); },
    // Pins and thread popover on the canvas (comments/*.svelte)
    commentPins: () => commentPins(),
    commentThread: () => commentThread(),
    submitComment: (text: string, agentsCanSee: boolean) => submitComment(text, agentsCanSee),
    closeCommentThread: () => closeCommentThread(),
    // Canvas overlay and breadcrumb (canvas/*.svelte), measured by updateOverlay()
    // Export menu (ExportMenu.svelte) and font suggestions (FontList.svelte)
    exportMenu: () => exportMenuModel(),
    closeExportMenu: () => openExportMenu(false),
    exportAction: (act: string, zipFmt: string | undefined) => exportAction(act, zipFmt),
    fontFamilies: () => [...new Set([...ed.fontLib.map((f) => f.family), ...GENERIC_FONTS])],
    // Toast (Toast.svelte), CSS variable suggestions (RootVars.svelte)
    toastModel: () => ed.toastNow,
    toastAction: () => { $("#toast").classList.remove("show"); ed.toastNow?.onAction?.(); },
    rootVarNames: () => (ed.S ? Object.keys(rootOf().vars) : []),
    // Dashboard dialog and card menu (dashboard/DashDialog.svelte, DashMenu.svelte)
    dashModal: () => ed.dashModalOpts,
    closeDashModal: (submitted = false) => closeDashModal(submitted),
    overlay: (({ labels: [], ctx: null, agents: { boxes: [], cursors: [], shimmers: [], ghost: null, dots: [], abRings: [] }, crumbs: { page: "Page 1", artboard: "", badge: "", snapped: false } }) as import("./render.ts").Overlay),
    ctxAction: (act: string) => ctxAction(act),
    setViewportOverride: (id: string | null | undefined, w: number | string | null) => setViewportOverride(id, w),
    // Inspector and its header (inspector/Inspector.svelte, RightHead.svelte): field events and data-action buttons
    inspectorInput: (e: Event) => inspectorInput(e),
    inspectorChange: (e: Event) => inspectorChange(e),
    inspectorKeydown: (e: KeyboardEvent) => inspectorKeydown(e),
    inspectorFocusin: (e: FocusEvent) => inspectorFocusin(e),
    inspectorFocusout: () => inspectorFocusout(),
    inspectorAction: (button: HTMLElement) => inspectorAction(button),
    openProject: (id: string) => openProjectFromDash(id),
    openDashMenu: (pid: string, btn: HTMLElement) => openDashMenu(pid, btn),
    dashMenuAction: (act: string) => dashMenuAction(act),
    revertSession: (id: string) => revertSession(id),
    focusAgentNode: (id: string) => focusAgentNode(id),
    labelPointerDown: (e: PointerEvent, id: string) => labelPointerDown(e, id),
    renameRow: (id: string) => renameRow(id),
  };
}

export function setup() {
  window.weft = weftBridge();
  $("#right-tabs").addEventListener("click", (e) => { const b = closestTo(e, "[data-tab]"); if (b?.dataset.tab) setRightTab(b.dataset.tab); });

  $("#empty-onboarding")?.addEventListener("click", (e) => {
    const S = ed.S;
    if (!S) return;
    const preset = closestTo(e, "[data-onb-preset]")?.dataset.onbPreset;
    if (preset === "desktop") {
      return createNode({ parentId: S.rootId, tag: "section", name: "Desktop · 1440×900", styles: { left: 0, top: 0, width: 1440, height: 900, backgroundColor: "#ffffff" } });
    }
    if (preset === "mobile") {
      return createNode({ parentId: S.rootId, tag: "section", name: "Mobile · 390×844", styles: { left: 0, top: 0, width: 390, height: 844, backgroundColor: "#ffffff" } });
    }
    if (closestTo(e, "#onb-copy-mcp")) {
      return copyText(`claude mcp add --transport http weft ${publicOrigin()}/mcp`, "Copied MCP command");
    }
  });
}
