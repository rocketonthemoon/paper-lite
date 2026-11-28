// Live sync and the right panel: the SSE connection (state patches, history, projects, presence, comments,
// fonts, focus), the right panel tabs, and window.weft, the bridge the Svelte components read.
import { ed } from "./state.js";
import { answerMeasure } from "./measure.js";
import { $, closestTo, GENERIC_FONTS, SVG_TAGS, TAGS, TEXT_TAGS, VOID_TAGS, ago, api, clock, commentsPanelEl, fullStamp, stamp, elOf, expanded, inspector, num, plural, px, rightHead, toast, viewKey, world } from "./core.js";
import { applyView, baseStylesOf, kebabCss, layerRows, render, renderLayers, resolveVars, rootOf, rulesUsing, setViewportOverride, updateOverlay } from "./render.js";
import { classableStyles, copyText, ctxAction, downloadZip, hex6, inspectorAction, inspectorChange, inspectorFocusout, inspectorInput, inspectorKeydown, inspectorModel, renderInspector, renderRightHead, rightHeadModel } from "./inspector.js";
import { createNode, select, shareSelection, toggleSelected } from "./selection.js";
import { fitTo, worldBounds } from "./view.js";
import { labelPointerDown } from "./pointer.js";
import { canNestIn, dropLayer, hoverLayer, renameLayer, renameRow, toggleExpanded } from "./layers.js";
import { fontStack, renderFontList } from "./fonts.js";
import { pagesModel } from "./pages.js";
import { openProjectMenu, projectMenuModel } from "./projects.js";
import { buildCmdkEntries, openCmdk } from "./cmdk.js";
import { clearDashSearch, closeDashModal, dashEl, dashMenuAction, dashModel, loadThumb, openDashMenu, openDashboard, openProjectFromDash, renderDashActivity, renderDashboard, revertSession } from "./dashboard.js";
import { exportAction, exportMenuModel, openExportMenu } from "./chrome.js";
import { closeCommentThread, commentPins, commentRows, commentThread, focusAgentNode, openCommentThread, renderCommentPins, renderCommentThread, renderCommentsPanel, submitComment, updateCommentsBadge } from "./comments.js";

// The undo history and checkpoints as the server sends them (GET /api/history and the "history" event).
/** @type {import("../../../server/types.js").HistoryState} */
let hist = { entries: [], cursor: -1, limit: 60, checkpoints: [] };
const historyEl = $("#history-panel");
function renderHistory() {
  window.weft.history = hist;
  window.weft.events.dispatchEvent(new Event("history"));
}

/** @param {string} tab */
export function setRightTab(tab) {
  if (!$("#right-tabs").querySelector(`[data-tab="${CSS.escape(tab)}"]`)) tab = "design";
  ed.rightTab = tab;
  localStorage.setItem("weft:right-tab", tab);
  for (const b of /** @type {HTMLCollectionOf<HTMLElement>} */ ($("#right-tabs").children)) {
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
  const es = new EventSource("/events?role=editor"); // editor tabs also measure layers for get_computed_styles
  const live = $("#live");
  es.addEventListener("open", () => { live.classList.add("live"); $("#live-text").textContent = "Live · synced"; if (ed.S) shareSelection(); });
  es.addEventListener("error", () => { live.classList.remove("live"); $("#live-text").textContent = "Reconnecting…"; });
  // Events that change S are applied one at a time, so a resync (below) can't interleave with a patch.
  /** @type {Promise<unknown>} */
  let syncChain = Promise.resolve();
  /** @param {() => unknown} fn */
  const serially = (fn) => { syncChain = syncChain.then(fn).catch((err) => console.error("[weft] sync", err)); };
  es.addEventListener("state", (ev) => serially(() => { const { source, state } = JSON.parse(ev.data); applyState(source, state); }));
  // Edits arrive as patches of changed nodes on top of a known version. If this tab missed one (or is on another
  // project), it reloads the whole document instead.
  es.addEventListener("patch", (ev) => serially(async () => {
    const p = JSON.parse(ev.data);
    if (!ed.S || ed.S.id !== p.id || ed.S.version !== p.baseVersion) {
      if (ed.S && ed.S.id === p.id && p.version <= ed.S.version) return; // already have this (e.g. after a resync)
      const full = await api("GET", "/api/state");
      if (full) applyState(p.source, full);
      return;
    }
    for (const [id, n] of Object.entries(p.nodes)) {
      if (n) ed.S.nodes[id] = n;
      else delete ed.S.nodes[id];
    }
    applyState(p.source, { ...ed.S, version: p.version, name: p.name, pages: p.pages, rootId: p.rootId, rootCss: p.rootCss || ed.S.rootCss, components: p.components || ed.S.components });
  }));
  /** @param {string} source @param {import("./state.js").Doc} state */
  function applyState(source, state) {
    const prevProject = ed.S?.id, prevKey = viewKey();
    ed.S = state;
    if (!dashEl.hidden) $("#dash-back-label").textContent = "Back to canvas";
    if (source === "mcp") toast("Updated by agent (MCP)");
    if (viewKey() === prevKey) return render();
    if (prevProject && prevProject !== ed.S.id) expanded.clear();
    ed.sel = null; ed.hoverId = null; ed.pendingSel = ed.pendingSel && ed.S.nodes[ed.pendingSel] ? ed.pendingSel : null;
    const saved = localStorage.getItem(viewKey() ?? "");
    if (saved) ed.view = JSON.parse(saved);
    applyView();
    render();
    if (!saved) requestAnimationFrame(() => { const b = worldBounds([...world.children]); if (b) fitTo(b, 1); });
    shareSelection();
  }
  es.addEventListener("history", (ev) => {
    hist = JSON.parse(ev.data);
    renderHistory();
  });
  let firstProjects = true;
  es.addEventListener("projects", (ev) => {
    ed.projects = JSON.parse(ev.data).projects || [];
    // A fresh install (only the blank startup project, never edited) opens on the dashboard, like Figma's file
    // browser, instead of an empty canvas. Once per page load, and not when the URL asks for something.
    if (firstProjects) {
      firstProjects = false;
      if (!location.hash && dashEl.hidden && ed.projects.length === 1 && ed.projects[0].placeholder) openDashboard(true);
    }
    window.weft.events.dispatchEvent(new Event("projects"));
    if (!dashEl.hidden) renderDashboard();
  });
  es.addEventListener("activity", (ev) => {
    ed.activitySessions = JSON.parse(ev.data).sessions || [];
    if (!dashEl.hidden) renderDashActivity();
  });
  es.addEventListener("fonts", (ev) => {
    const { fonts, v, rev } = JSON.parse(ev.data);
    ed.fontLib = fonts || [];
    ed.fontsRev = rev ?? 0;
    renderFontList();
    if (v) { /** @type {HTMLLinkElement} */ ($("#fonts-css")).href = `/fonts.css?v=${v}`; document.fonts?.ready.then(updateOverlay); }
    if (ed.S && !ed.sel) renderInspector();
  });
  // After any patches already received, so the answer reflects the version the server asked about.
  es.addEventListener("measure", (ev) => serially(() => { answerMeasure(JSON.parse(ev.data)); }));
  es.addEventListener("presence", (ev) => {
    const data = JSON.parse(ev.data);
    ed.agentNodes = data.nodes || [];
    ed.agentCursors = data.agents || [];
    const st = $("#agent-status");
    st.textContent = ed.agentNodes.length ? `MCP · ${ed.agentNodes.length}` : "MCP · ready";
    st.classList.toggle("on", ed.agentNodes.length > 0);
    const chip = $("#top-agent-chip");
    if (chip) {
      chip.hidden = ed.agentNodes.length === 0;
      if (ed.agentNodes.length) chip.textContent = `Agent editing ${plural(ed.agentNodes.length, "layer")}`;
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
  });
  es.addEventListener("comments", (ev) => {
    const data = JSON.parse(ev.data);
    ed.comments = data.comments || [];
    updateCommentsBadge();
    renderLayers();
    renderCommentPins();
    if (!commentsPanelEl.hidden) renderCommentsPanel();
    if (ed.activeThreadId) renderCommentThread();
    if (data.replyNotification) {
      const rn = data.replyNotification;
      toast(`${rn.author || "Claude"} replied to your comment`, {
        agent: true,
        action: "View",
        onAction: () => openCommentThread(rn.commentId),
      });
    }
  });
  es.addEventListener("focus", (ev) => {
    /** @type {{ ids?: string[], zoom?: boolean }} */
    const { ids, zoom } = JSON.parse(ev.data);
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
  });
}

// Listeners and initial state; ./index.js runs each module's setup() once, in startup order.
// Bridge to the Svelte components in ui/src (loaded after this script): helpers they call and live data they
// render. renderHistory() hands the latest history to the Svelte History panel (ui/src/components/HistoryPanel).
// Its return type is window.weft's type (ui/src/globals.d.ts).
export function weftBridge() {
  return {
    api, toast, clock, stamp, fullStamp, history: hist, events: new EventTarget(),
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
    downloadZip: (/** @type {string | undefined} */ id) => downloadZip(id),
    // Dashboard (dashboard/*.svelte)
    dashboard: () => dashModel(),
    loadThumb: (/** @type {HTMLElement} */ el, /** @type {import("./state.js").ProjectRow} */ p) => loadThumb(el, p),
    clearDashSearch: () => clearDashSearch(),
    ago: (/** @type {string} */ iso) => ago(iso),
    plural: (/** @type {number} */ n, /** @type {string} */ word) => plural(n, word),
    // Pages (PagesList.svelte)
    pages: () => pagesModel(),
    // Layers tree (LayersPanel.svelte)
    layerRows: () => layerRows(),
    select: (/** @type {string | null} */ id) => select(id),
    toggleSelect: (/** @type {string} */ id) => toggleSelected(id),
    toggleExpanded: (/** @type {string} */ id) => toggleExpanded(id),
    hoverLayer: (/** @type {string | null} */ id) => hoverLayer(id),
    renameLayer: (/** @type {string} */ id, /** @type {string} */ name) => renameLayer(id, name),
    canNestIn: (/** @type {string | null} */ dragId, /** @type {string} */ targetId) => canNestIn(dragId, targetId),
    dropLayer: (/** @type {string} */ id, /** @type {string} */ targetId, /** @type {string | null} */ zone) => dropLayer(id, targetId, zone),
    // Comments tab (CommentsPanel.svelte)
    commentRows: () => commentRows(),
    openCommentThread: (/** @type {string} */ id) => openCommentThread(id),
    get showResolvedPins() { return ed.showResolvedPins; },
    set showResolvedPins(on) { ed.showResolvedPins = Boolean(on); renderCommentPins(); },
    // Pins and thread popover on the canvas (comments/*.svelte)
    commentPins: () => commentPins(),
    commentThread: () => commentThread(),
    submitComment: (/** @type {string} */ text, /** @type {boolean} */ agentsCanSee) => submitComment(text, agentsCanSee),
    closeCommentThread: () => closeCommentThread(),
    // Canvas overlay and breadcrumb (canvas/*.svelte), measured by updateOverlay()
    // Export menu (ExportMenu.svelte) and font suggestions (FontList.svelte)
    exportMenu: () => exportMenuModel(),
    closeExportMenu: () => openExportMenu(false),
    exportAction: (/** @type {string} */ act, /** @type {string | undefined} */ zipFmt) => exportAction(act, zipFmt),
    fontFamilies: () => [...new Set([...ed.fontLib.map((f) => f.family), ...GENERIC_FONTS])],
    // Toast (Toast.svelte), CSS variable suggestions (RootVars.svelte)
    toastModel: () => ed.toastNow,
    toastAction: () => { $("#toast").classList.remove("show"); ed.toastNow?.onAction?.(); },
    rootVarNames: () => (ed.S ? Object.keys(rootOf().vars) : []),
    // Dashboard dialog and card menu (dashboard/DashDialog.svelte, DashMenu.svelte)
    dashModal: () => ed.dashModalOpts,
    closeDashModal: () => closeDashModal(),
    dashMenuModel: () => ({ onlyProject: ed.projects.length < 2 }),
    overlay: /** @type {import("./render.js").Overlay} */ ({ labels: [], ctx: null, agents: { boxes: [], cursors: [] }, crumbs: { page: "Page 1", artboard: "" } }),
    ctxAction: (/** @type {string} */ act) => ctxAction(act),
    setViewportOverride: (/** @type {string | null | undefined} */ id, /** @type {number | string | null} */ w) => setViewportOverride(id, w),
    // Inspector and its header (inspector/Inspector.svelte, RightHead.svelte): field events and data-action buttons
    inspectorInput: (/** @type {Event} */ e) => inspectorInput(e),
    inspectorChange: (/** @type {Event} */ e) => inspectorChange(e),
    inspectorKeydown: (/** @type {KeyboardEvent} */ e) => inspectorKeydown(e),
    inspectorFocusout: () => inspectorFocusout(),
    inspectorAction: (/** @type {HTMLElement} */ button) => inspectorAction(button),
    openProject: (/** @type {string} */ id) => openProjectFromDash(id),
    openDashMenu: (/** @type {string} */ pid, /** @type {HTMLElement} */ btn) => openDashMenu(pid, btn),
    dashMenuAction: (/** @type {string} */ act) => dashMenuAction(act),
    revertSession: (/** @type {string} */ id) => revertSession(id),
    focusAgentNode: (/** @type {string} */ id) => focusAgentNode(id),
    labelPointerDown: (/** @type {PointerEvent} */ e, /** @type {string} */ id) => labelPointerDown(e, id),
    renameRow: (/** @type {string} */ id) => renameRow(id),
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
      return copyText(`claude mcp add --transport http weft ${location.origin}/mcp`, "Copied MCP command");
    }
  });
}
