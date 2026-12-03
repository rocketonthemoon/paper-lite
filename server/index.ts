// weft (formerly Paper-Lite): HTML/CSS design canvas with an MCP-first API.
// Startup, open-project state, canvas/page operations, MCP wiring, and graceful shutdown.
import express from "express";
import fs from "node:fs/promises";
import { existsSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { AsyncLocalStorage } from "node:async_hooks";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import {
  HttpError, SLOT_NAME_RE, SVG_TAGS, VOID_TAGS, cleanName, cleanText, didYouMean, holdsNoText, cleanTag, emptyPage, lenientMerge, mergeAttrs, mergeStyles,
  newId, definedRootClasses, cleanClassList, errorMessage,
} from "./model.ts";
import { FontLibrary } from "./fonts.ts";
import { AssetLibrary } from "./assets.ts";
import { htmlToSpecs } from "./html-import.ts";
import { Renderer } from "./renderer.ts";
import { registerTools, SERVER_INSTRUCTIONS } from "./mcp-tools.ts";
import { exportCode, exportProjectZip, setupExport } from "./export.ts";
import { previewFrameHtml, previewShellHtml, renderPageHtml } from "./preview.ts";
import {
  applyDesignTokens, definedClasses, deleteIcon, getRootCss, importRootCss, listIcons, registerIcons, rootCssHints, setupDesignSystem,
  updateRootCss,
} from "./design-system.ts";
import {
  agentCursors, agentFromRequest, agentSessions, clearAgentActivity, emitPresence, finishWorking, getUiSelection, look, noteMcpActivity, presence, presenceList,
  presencePayload, setUiSelection, setupPresence, touch,
} from "./presence.ts";
import {
  addComment, agentVisibleComment, deleteComment, listComments, mcpGetComments, openCommentCount, replyComment, setupComments, updateComment,
} from "./comments.ts";
import { expandIconSpecs } from "./icons.ts";
import { createLinkedIndex } from "./linked.ts";
import { createArtboardContentHasher, createAuditCache } from "./render-cache.ts";
import { exportDesignTokens } from "./design-tokens.ts";
import { createComponentEngine, extractComponentOverridesFromSpec, trackNodeOverrides } from "./components.ts";
import {
  allActivitySessions, agentHistoryStep, batch, commitCheckpoint, createCheckpoint, dropClosedHistory, findHistoryIndex,
  getHistoryState, getProjectSessions, gitApi, historyPayload, jumpHistory, makeCheckpointEntry,
  mutate, peekNode, peekNodes, prepareProjectHistory, publicCheckpoints, restoreCheckpointById, restoreCheckpointForMcp, revertActivitySession,
  searchHistory, sendActivity, sendHistory, setSessionTitle, setupHistory, stashHistoryOnClose, stepHistory,
  undoLastAgentRun, waitForPendingCommits,
} from "./history.ts";
import {
  cacheSessions, createProject, deleteCachedSessions, deleteProject, dropPlaceholders, duplicateProject, flushWrites,
  getWorkspaceProjects, historyLogFile, layerCountOf, legacyCheckpointFile, loadWorkspace, openProject, persist,
  projectList, projectPreview, queueDisk, readJsonSafe, readProject, renameProject, repoOf, saveSessions,
  scheduleLogAppend, sessionsOf, setupProjects, sortedSessionsOf, storedSessions, writeAtomic,
} from "./projects.ts";
import { registerRoutes } from "./routes/index.ts";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."); // the repo root (data/, public/, shared/)
const DATA_DIR = process.env.DATA_DIR || path.join(ROOT, "data");
const PORT = Number(process.env.PORT || 3000);
const HOST = process.env.HOST || "127.0.0.1";
const PUBLIC_URL = process.env.PUBLIC_URL || `http://localhost:${PORT}`;
const ALLOWED_HOSTS = new Set(
  ["localhost", "127.0.0.1", "[::1]", ...(process.env.ALLOWED_HOSTS || "").split(",")]
    .map((h) => h.trim().toLowerCase())
    .filter(Boolean),
);
// Edits update memory at once; their disk writes are coalesced and land at most this often.
const PERSIST_THROTTLE_MS = Number(process.env.PERSIST_THROTTLE_MS ?? 300);
// get_computed_styles asks an open editor tab first (it already has the artboard laid out); this long for an answer
// before falling back to headless Chrome. 0 turns it off.
const TAB_MEASURE_MS = Number(process.env.TAB_MEASURE_MS ?? 500);
const PROJECT_COLORS = ["#9ad6a4", "#7aa7ff", "#f5b971", "#f4a7c3", "#c3b5f5"];
const PKG_VERSION = JSON.parse(await fs.readFile(path.join(ROOT, "package.json"), "utf8")).version;

// ---------------------------------------------------------------------------
// Open document & live SSE broadcasts
// ---------------------------------------------------------------------------
let state: import("./types.ts").Doc;
const mcpContextStore: AsyncLocalStorage<{ agent?: import("./presence.ts").AgentSession, tool?: string, detail?: string, target?: string }> = new AsyncLocalStorage();
const sseClients: Set<import("express").Response> = new Set();
const editorClients: Set<import("express").Response> = new Set(); // the SSE streams of editor tabs (not previews), which can measure layers
const fonts = new FontLibrary(path.join(DATA_DIR, "fonts"));
const assets = new AssetLibrary(path.join(DATA_DIR, "assets"));

function sendEvent(event: string, data: unknown) {
  const msg = `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
  for (const res of sseClients) res.write(msg);
}

// Send browsers the nodes that changed ({ id: node | null } for deleted), the page list, and the root CSS when
// it changed. A browser applies it only on top of `baseVersion`; one that missed a step reloads the full state.
let lastSentRootCss: import("./types.ts").RootCss | null = null;
let lastSentComponents: Record<string, import("./types.ts").Component> | null = null;

// Full document: on connect and when another project opens. Edits send only what changed (broadcastPatch).
const broadcast = (source: string) => {
  lastSentRootCss = state.rootCss;
  lastSentComponents = state.components;
  sendEvent("state", { source, state });
};

function broadcastPatch(source: string, ids: Iterable<string>, baseVersion: number = state.version) {
  const nodes: Record<string, import("./types.ts").Layer | null> = {};
  for (const id of ids) nodes[id] = state.nodes[id] ?? null;
  const rootCss = state.rootCss !== lastSentRootCss ? state.rootCss : undefined;
  const components = state.components !== lastSentComponents ? state.components : undefined;
  lastSentRootCss = state.rootCss;
  lastSentComponents = state.components;
  sendEvent("patch", {
    source,
    id: state.id,
    baseVersion,
    version: state.version,
    name: state.name,
    pages: state.pages,
    rootId: state.rootId,
    ...(rootCss ? { rootCss } : {}),
    ...(components ? { components } : {}),
    nodes,
  });
}

// ---------------------------------------------------------------------------
// Module wiring: projects, history/checkpoints/sessions, presence, comments, design system, export
// ---------------------------------------------------------------------------
setupProjects({
  dataDir: DATA_DIR,
  persistThrottleMs: PERSIST_THROTTLE_MS,
  projectColors: PROJECT_COLORS,
  getState: () => state,
  setState: (doc) => { state = doc; },
  getProjectSessions,
  getPresenceSize: () => presence.size,
  stashHistoryOnClose,
  prepareProjectHistory,
  dropClosedHistory,
  makeCheckpointEntry,
  commitCheckpoint,
  onProjectOpened: () => {
    presence.clear();
    agentCursors.clear();
    if (!mcpContextStore.getStore()) clearAgentActivity();
    setUiSelection({ ids: [], at: 0 });
  },
  broadcast,
  broadcastPatch,
  sendEvent,
  sendHistory,
  sendActivity,
});

setupHistory({
  getState: () => state,
  getWorkspaceProjects,
  projectColors: PROJECT_COLORS,
  isPage: (id) => isPage(id),
  safePageOf: (id) => safePageOf(id),
  getMcpStore: () => mcpContextStore.getStore(),
  getPresenceSize: () => presence.size,
  agentCursors,
  emitPresence,
  touch,
  repoOf,
  historyLogFile,
  legacyCheckpointFile,
  persistThrottleMs: PERSIST_THROTTLE_MS,
  sessionsOf,
  sortedSessionsOf,
  storedSessions,
  cacheSessions,
  deleteCachedSessions,
  saveSessions,
  scheduleLogAppend,
  queueDisk,
  writeAtomic,
  flushWrites,
  readJsonSafe,
  layerCountOf,
  persist,
  broadcastPatch,
  sendEvent,
  openProject,
});

setupPresence({
  getState: () => state,
  isPage: (id) => isPage(id),
  agentContext: () => mcpContextStore.getStore(),
  projectList,
  getProjectSessions,
  saveSessions,
  sendActivity,
  sendEvent,
});

// ---------------------------------------------------------------------------
// Pages
// ---------------------------------------------------------------------------
const isPage = (id: string | null | undefined): boolean => state.pages.includes(id ?? "");

function safePageOf(id: string): string | null {
  const nodes = peekNodes();
  let n = nodes?.[id];
  while (n?.parentId && nodes[n.parentId]) n = nodes[n.parentId];
  return n && isPage(n.id) ? n.id : null;
}

function getPage(id: string) {
  if (!isPage(id)) {
    const hint = didYouMean("page", id, state.pages.map((pid) => state.nodes[pid]));
    const notPage = !hint && state.nodes[id] ? ` (that's a layer, not a page; its page is ${pageOf(id)})` : "";
    throw new HttpError(404, `Page "${id}" not found${hint || notPage}`);
  }
  return state.nodes[id];
}

function pageOf(id: string): string {
  const nodes = peekNodes();
  let n = nodes?.[id] ?? getNode(id);
  while (n.parentId) {
    if (!nodes[n.parentId]) throw new HttpError(404, `Parent "${n.parentId}" not found`);
    n = nodes[n.parentId];
  }
  return n.id;
}

function createPage(name: unknown, source: string = "api") {
  const nextName = cleanName(name, `Page ${state.pages.length + 1}`);
  return mutate(source, (s) => {
    const page = emptyPage(nextName);
    s.nodes[page.id] = page;
    s.pages = [...s.pages, page.id];
    s.rootId = page.id;
    return page;
  }, { tool: source === "mcp" ? "create_page" : "New page", target: nextName });
}

function switchPage(id: string, source: string = "api") {
  getPage(id);
  if (state.rootId !== id) {
    state.rootId = id;
    setUiSelection({ ids: [], at: 0 });
    persist({ touchUpdatedAt: false });
    broadcastPatch(source, []);
  }
  return state.nodes[id];
}

function updatePage(id: string, { name, index }: { name?: unknown, index?: number }, source: string = "api") {
  const page = getPage(id);
  return mutate(source, (s) => {
    if (name !== undefined) s.nodes[id].name = cleanName(name, s.nodes[id].name);
    if (typeof index === "number" && Number.isInteger(index)) {
      s.pages = s.pages.filter((p) => p !== id);
      s.pages.splice(Math.max(0, Math.min(index, s.pages.length)), 0, id);
    }
    return s.nodes[id];
  }, { tool: source === "mcp" ? "update_page" : "Update page", target: name !== undefined ? cleanName(name, page.name) : page.name });
}

function deletePage(id: string, source: string = "api") {
  const page = getPage(id);
  if (state.pages.length === 1) throw new HttpError(400, "A project needs at least one page");
  return mutate(source, (s) => {
    // If an artboard on this page has linked siblings on another page, detach it without wiping shared children.
    flushDeferredLinkedSync();
    for (const abId of [...(s.nodes[id]?.children || [])]) {
      const ab = s.nodes[abId];
      if (!ab?.linkedGroupId) continue;
      const otherSiblings = linkedArtboards(s, ab.linkedGroupId, peekNodes()).filter((sib) => sib.parentId !== id && sib.id !== abId);
      if (otherSiblings.length) {
        s.nodes[id].children = s.nodes[id].children.filter((c) => c !== abId);
        detachLinkedArtboard(s, abId, id, otherSiblings);
      }
    }
    const seen = new Set<string>();
    const drop = (nid: string): void => {
      if (seen.has(nid)) return;
      seen.add(nid);
      const cur = s.nodes[nid];
      if (!cur) return;
      for (const c of cur.children || []) drop(c);
      for (const cm of s.comments || []) {
        if (cm.nodeId === nid) {
          if (!cm.layerName) cm.layerName = cur.name;
          if (!cm.pageId) cm.pageId = id;
        }
      }
      delete s.nodes[nid];
    };
    drop(id);
    s.pages = s.pages.filter((p) => p !== id);
    if (s.rootId === id) s.rootId = s.pages[0];
    invalidateLinkedIndex();
    return { deleted: id };
  }, { tool: source === "mcp" ? "delete_page" : "Delete page", target: page.name });
}

// ---------------------------------------------------------------------------
// Nodes
// ---------------------------------------------------------------------------
function getNode(id: unknown): import("./types.ts").Layer {
  const n = state.nodes[String(id)];
  if (!n) {
    const hint = state ? didYouMean("layer", id, Object.values(state.nodes).filter((x) => !state.pages.includes(x.id))) : "";
    throw new HttpError(404, `Node "${id}" not found in the open project "${state?.name}"${hint || " (it was deleted, or it belongs to another project)"}`);
  }
  return n;
}

function isAncestor(ancestorId: string, id: string) {
  const nodes = peekNodes();
  for (let cur = nodes[id]; cur; cur = nodes[cur.parentId ?? ""]) if (cur.id === ancestorId) return true;
  return false;
}

// Which layers can hold which, so agents and API clients can't put content where it silently won't render:
// HTML inside SVG, SVG shapes outside an <svg>/<g>, children of <img>/<hr>/<br> or of a shape, artboards inside
// layers. (The UI's drag rules are a little stricter still, e.g. no <svg> nested in an <svg>, which does render.)
// Returns why `childTag` can't go in `parent`, or null when it can.
function nestError(parent: { id: string, tag: string } | import("./types.ts").Layer | undefined, childTag: string, { artboard = false }: { artboard?: boolean } = {}): string | null {
  if (!parent) return "its parent layer no longer exists";
  const childSvg = SVG_TAGS.has(childTag);
  if (isPage(parent.id)) return childSvg && childTag !== "svg" ? `<${childTag}> must be inside an <svg> or <g>` : null;
  if (artboard) return "Artboards stay at the top level of a page; move it to a page or move its layers instead";
  if (VOID_TAGS.has(parent.tag)) return `<${parent.tag}> can't contain child layers`;
  if (SVG_TAGS.has(parent.tag)) {
    if (parent.tag !== "svg" && parent.tag !== "g") return `<${parent.tag}> can't contain child layers; use an <svg> or <g>`;
    if (!childSvg) return `<${childTag}> can't go inside <${parent.tag}>; only SVG elements can`;
    return null;
  }
  return childSvg && childTag !== "svg" ? `<${childTag}> must be inside an <svg> or <g>` : null;
}
function assertCanNest(parent: { id: string, tag: string } | import("./types.ts").Layer, childTag: string, opts?: { artboard?: boolean }) {
  const why = nestError(parent, childTag, opts);
  if (why) throw new HttpError(400, why);
}

function insertChild(parent: import("./types.ts").Layer, id: string, index?: number) {
  const i = typeof index === "number" && Number.isInteger(index) ? Math.max(0, Math.min(index, parent.children.length)) : parent.children.length;
  parent.children.splice(i, 0, id);
  if (parent.linkedGroupId && parent.parentId && isPage(parent.parentId)) {
    syncLinkedChildrenOrDefer(state, parent.id);
  }
}

const ARTBOARD_DEFAULTS = { position: "absolute", left: "0px", top: "0px", width: "390px", height: "844px", backgroundColor: "#ffffff", overflow: "hidden" };

function createNode(input: Record<string, any>, source: string = "api", meta: import("./history.ts").EditMeta | null = null): import("./types.ts").Layer {
  const rawParentId = input.parentId || state.rootId;
  const parentId = linkedSource(rawParentId) || rawParentId;
  const parent = peekNode(parentId) ?? getNode(parentId);
  const tag = cleanTag(input.tag);
  assertCanNest(parent, tag);
  let styles = mergeStyles({}, input.styles);
  // Top-level nodes on a page are artboards placed in world space, like Paper frames.
  if (isPage(parent.id)) styles = mergeStyles(ARTBOARD_DEFAULTS, styles);
  const attrs = mergeAttrs({}, input.attrs, tag);
  const classes = input.classes === undefined ? [] : definedClasses(cleanClassList(input.classes));
  const nodeName = cleanName(input.name, tag);
  const text = cleanText(input.text);
  if (holdsNoText(tag) && text.trim()) throw new HttpError(400, `<${tag}> can't hold text`);
  const toolFallback = isPage(parent.id) ? "Draw Frame" : (tag === "p" && input.text !== undefined ? "Create Text" : "Draw Rect");
  return mutate(source, (s) => {
    const id = newId();
    // Inherit the linked group from the parent so future linked writes stay consistent.
    const groupId = parent.linkedGroupId;
    s.nodes[id] = { id, name: nodeName, tag, parentId: parent.id, children: [], text: holdsNoText(tag) ? "" : text, styles, attrs };
    if (classes.length) s.nodes[id].classes = classes;
    if (groupId) s.nodes[id].linkedGroupId = groupId;
    insertChild(s.nodes[parent.id], id, input.index);
    return s.nodes[id];
  }, meta || { tool: source === "mcp" ? "create_node" : toolFallback, target: nodeName });
}

function updateNode(id: string, patch: Record<string, any>, source: string = "api", meta: (import("./history.ts").EditMeta & { skipOverrideTracking?: boolean }) | null = null): import("./types.ts").Layer {
  const node = getNode(id);
  const next: Partial<import("./types.ts").Layer> = {};
  if (patch.name !== undefined) next.name = cleanName(patch.name, node.name);
  if (patch.tag !== undefined) {
    next.tag = cleanTag(patch.tag);
    // img/hr/br can't hold children, and HTML and SVG children don't render inside each other.
    if (node.children.length && next.tag !== node.tag) {
      if (VOID_TAGS.has(next.tag)) throw new HttpError(400, `<${next.tag}> can't contain child layers; move or delete them first`);
      const toSvg = SVG_TAGS.has(next.tag), wasSvg = SVG_TAGS.has(node.tag);
      if (toSvg !== wasSvg) throw new HttpError(400, "Can't switch between HTML and SVG tags while the layer has children");
    }
  }
  const finalTag = next.tag ?? node.tag;
  if (patch.text !== undefined) {
    next.text = cleanText(patch.text);
    if (holdsNoText(finalTag) && next.text.trim()) throw new HttpError(400, `<${finalTag}> can't hold text`);
  }
  if (next.tag && holdsNoText(next.tag) && node.text) next.text = ""; // switching to img/svg/… drops text it can't show
  if (patch.styles !== undefined) next.styles = mergeStyles(patch.replaceStyles ? {} : node.styles, patch.styles);
  if (patch.attrs !== undefined) next.attrs = mergeAttrs(node.attrs, patch.attrs, next.tag ?? node.tag);
  if (patch.classes !== undefined || patch.addClasses !== undefined || patch.removeClasses !== undefined) {
    let list = patch.classes !== undefined ? definedClasses(cleanClassList(patch.classes ?? [])) : [...(node.classes || [])];
    if (patch.removeClasses !== undefined) {
      const rm = new Set(cleanClassList(patch.removeClasses ?? []));
      list = list.filter((c) => !rm.has(c));
    }
    if (patch.addClasses !== undefined) {
      const add = definedClasses(cleanClassList(patch.addClasses ?? []));
      for (const c of add) if (!list.includes(c)) list.push(c);
      list = cleanClassList(list);
    }
    next.classes = list;
  }
  const moving = patch.parentId !== undefined || patch.index !== undefined;
  if (moving) {
    if (isPage(id)) throw new HttpError(400, "Pages are reordered with update_page");
    const targetParentId = linkedSource(patch.parentId ?? node.parentId) || (patch.parentId ?? node.parentId);
    const target = peekNode(targetParentId) ?? getNode(targetParentId);
    if (isAncestor(id, target.id)) throw new HttpError(400, "Cannot move a node inside itself");
    if (target.id !== node.parentId) assertCanNest(target, next.tag ?? node.tag, { artboard: isPage(node.parentId) });
  }
  // A new tag must still fit where the layer already sits (e.g. a <circle> inside an <svg> can't become a <div>).
  if (next.tag && next.tag !== node.tag && !(moving && (patch.parentId ?? node.parentId) !== node.parentId)) {
    assertCanNest(peekNode(node.parentId ?? "") ?? getNode(node.parentId), next.tag);
  }
  let uiTool = "Edit layer";
  if (moving) uiTool = "Move layer";
  else if (patch.text !== undefined && patch.styles === undefined) uiTool = "Edit text";
  else if (patch.name !== undefined && patch.styles === undefined) uiTool = "Rename";
  else if (patch.styles !== undefined) uiTool = "Edit styles";
  else if (patch.classes !== undefined || patch.addClasses !== undefined || patch.removeClasses !== undefined) uiTool = "Edit classes";
  else if (patch.tag !== undefined) uiTool = "Change tag";
  if (patch.detachComponent) {
    return mutate(source, (s) => {
      const target = s.nodes[id];
      const rootId = target.componentRootId || target.id;
      for (const [nid, item] of Object.entries(peekNodes())) {
        if (item.id === rootId || item.componentRootId === rootId) {
          const live = s.nodes[nid];
          delete live.componentId; delete live.componentRootId; delete live.componentKey; delete live.componentOverrides;
        }
      }
      return target;
    }, meta || { tool: "detach_component", target: node.name, nodeIds: [id] });
  }
  if (!meta?.skipOverrideTracking && node.componentId && node.componentKey) {
    const ov = trackNodeOverrides(node, patch, next);
    if (ov) next.componentOverrides = ov;
  }
  return mutate(source, (s) => {
    const n = s.nodes[id];
    Object.assign(n, next);
    if (n.classes && !n.classes.length) delete n.classes;
    if (moving) {
      // Pages can't be moved (checked above), so this layer and its destination both have a parent.
      const oldParent = s.nodes[(n.parentId as string)];
      if (oldParent) {
        oldParent.children = oldParent.children.filter((c) => c !== id);
        if (oldParent.linkedGroupId && oldParent.parentId && isPage(oldParent.parentId)) {
          syncLinkedChildrenOrDefer(s, oldParent.id);
        }
      }
      const wasArtboard = isPage(n.parentId);
      const targetParentId = linkedSource(patch.parentId ?? n.parentId) || (patch.parentId ?? n.parentId);
      n.parentId = targetParentId;
      // Inherit (or leave) the destination's linked group so it stays consistent across the group.
      const targetGroup = peekNode(targetParentId)?.linkedGroupId;
      if (targetGroup) n.linkedGroupId = targetGroup;
      else delete n.linkedGroupId;
      if (wasArtboard || isPage(targetParentId)) invalidateLinkedIndex();
      const parentId = (n.parentId as string);
      // Moved out of its component instance: it's no longer part of it, so detach it (and what it holds from that
      // instance). Otherwise the next update_component would treat it as a stray part of the instance and remove it.
      if (n.componentRootId && n.componentRootId !== id) {
        let inside = false;
        const nodes = peekNodes();
        for (let p = nodes[parentId]; p; p = nodes[p.parentId ?? ""]) if (p.id === n.componentRootId) { inside = true; break; }
        if (!inside) {
          const root = n.componentRootId;
          const detach = (nid: string): void => {
            const x = s.nodes[nid];
            if (!x || x.componentRootId !== root) return;
            delete x.componentId; delete x.componentRootId; delete x.componentKey; delete x.componentOverrides;
            x.children.forEach(detach);
          };
          detach(id);
        }
      }
      // Anything moved onto a page becomes an artboard and needs a world position: the next free spot (not 0,0, where
      // it would sit on top of the first artboard), unless this same patch places it.
      const placed = patch.styles && (patch.styles.left !== undefined || patch.styles.top !== undefined);
      if (isPage(n.parentId) && !wasArtboard && !placed) {
        const pos = nextArtboardPosition(parentId);
        n.styles = mergeStyles(n.styles, { position: "absolute", left: pos.x, top: pos.y });
      }
      // It is an artboard now, so it gets an artboard's fill and clipping, unless it already sets its own.
      if (isPage(n.parentId) && !wasArtboard) {
        const st = n.styles;
        const ownFill = st.background !== undefined || st.backgroundColor !== undefined || st.backgroundImage !== undefined;
        n.styles = mergeStyles(st, {
          ...(ownFill ? {} : { backgroundColor: ARTBOARD_DEFAULTS.backgroundColor }),
          ...(st.overflow !== undefined || st.overflowX !== undefined || st.overflowY !== undefined ? {} : { overflow: ARTBOARD_DEFAULTS.overflow }),
        });
      }
      insertChild(s.nodes[parentId], id, patch.index);
      if (isPage(n.parentId) && n.styles.position !== "absolute") n.styles = mergeStyles(n.styles, { position: "absolute", left: 0, top: 0 });
    }
    return n;
  }, meta || (source === "mcp" ? null : { tool: uiTool, target: next.name || node.name, nodeIds: [id] }));
}

// Every node in the open project, pages first, each tree depth-first: the order of the layers panel.
function documentOrder() {
  const out: import("./types.ts").Layer[] = [];
  const walk = (id: string): void => {
    const n = state.nodes[id];
    if (!n) return;
    out.push(n);
    for (const c of n.children) walk(c);
  };
  for (const pid of state.pages) walk(pid);
  return out;
}

function updateNodesMatching({ artboardIds, pageId, query, tag, hasClass, classes, addClasses, removeClasses, styles, replaceStyles, attrs }: { artboardIds?: string[], pageId?: string, query?: string, tag?: string, hasClass?: string, classes?: string[], addClasses?: string[],
  removeClasses?: string[], styles?: Record<string, any>, replaceStyles?: boolean, attrs?: Record<string, any> } = {}, source: string = "mcp") {
  const filterArtboards = artboardIds?.length ? new Set(artboardIds.map((aid) => getNode(aid).id)) : null;
  if (pageId) getPage(pageId);
  const hasFilter = Boolean(filterArtboards || pageId || (typeof query === "string" && query.trim()) || tag || hasClass);
  if (!hasFilter) throw new HttpError(400, "Provide at least one filter (artboardIds, pageId, query, tag, or hasClass)");
  const tagFilter = tag ? cleanTag(tag) : null;
  const classFilter = hasClass ? cleanClassList([String(hasClass).replace(/^\./, "")])[0] : null;
  const q = typeof query === "string" ? query.trim().toLowerCase() : "";
  const hasPatch = classes !== undefined || addClasses !== undefined || removeClasses !== undefined || styles !== undefined || attrs !== undefined;
  if (!hasPatch) throw new HttpError(400, "Provide at least one change (classes, addClasses, removeClasses, styles, or attrs)");
  const patch: Record<string, any> = {};
  if (classes !== undefined) patch.classes = classes;
  if (addClasses !== undefined) patch.addClasses = addClasses;
  if (removeClasses !== undefined) patch.removeClasses = removeClasses;
  if (styles !== undefined) patch.styles = styles;
  if (replaceStyles !== undefined) patch.replaceStyles = replaceStyles;
  if (attrs !== undefined) patch.attrs = attrs;

  const matched: string[] = [];
  for (const n of documentOrder()) {
    if (isPage(n.id)) continue;
    if (pageId && pageOf(n.id) !== pageId) continue;
    if (filterArtboards && !filterArtboards.has(artboardOf(n.id))) continue;
    if (tagFilter && n.tag !== tagFilter) continue;
    if (classFilter && !n.classes?.includes(classFilter)) continue;
    if (q && !n.name.toLowerCase().includes(q) && !n.text.toLowerCase().includes(q) && n.id !== query) continue;
    matched.push(n.id);
  }
  if (!matched.length) return { matched: 0, updated: 0, nodeIds: [] };
  const targetName = matched.length === 1 ? state.nodes[matched[0]]?.name : `${matched.length} layers`;
  runBatch(source, () => matched.map((id) => updateNode(id, patch, source).id), {
    tool: source === "mcp" ? "update_nodes_matching" : "Batch edit",
    target: targetName,
    nodeIds: matched,
  });
  return { matched: matched.length, updated: matched.length, nodeIds: matched };
}

function detachLinkedArtboard(
  s: import("./types.ts").Doc,
  id: string,
  pid: string,
  siblings: import("./types.ts").Layer[],
  removed?: string[],
) {
  const target = s.nodes[id];
  if (!target) return;
  const groupId = target.linkedGroupId;
  const nextCanonical = siblings[0];
  for (const cid of target.children || []) {
    const child = s.nodes[cid];
    if (child && child.parentId === id) child.parentId = nextCanonical.id;
  }
  for (const cm of s.comments || []) {
    if (cm.nodeId === id) {
      if (!cm.layerName) cm.layerName = target.name;
      if (!cm.pageId) cm.pageId = pid;
    }
  }
  if (removed) removed.push(id);
  delete s.nodes[id];
  invalidateLinkedIndex();
  // Clear linkedGroupId only once a single artboard actually remains in the group (e.g. delete_page can detach
  // multiple siblings on the same page in sequence before reaching the final survivor).
  const remaining = linkedArtboards(s, groupId);
  if (remaining.length === 1) {
    const clearSeen = new Set<string>();
    const clearGroup = (nid: string): void => {
      if (clearSeen.has(nid)) return;
      clearSeen.add(nid);
      const cur = s.nodes[nid];
      if (!cur) return;
      if (cur.linkedGroupId) delete cur.linkedGroupId;
      for (const c of cur.children || []) clearGroup(c);
    };
    clearGroup(remaining[0].id);
    invalidateLinkedIndex();
  }
}

function deleteNode(id: string, source: string = "api") {
  if (isPage(id)) throw new HttpError(400, "Use delete_page to remove a page");
  const node = getNode(id);
  const parentId = (node.parentId as string); // not a page (checked above), so it has a parent
  return mutate(source, (s) => {
    const removed: string[] = [];
    const pid = pageOf(id);
    const target = s.nodes[id];
    const siblings = (target?.linkedGroupId && s.pages.includes(parentId))
      ? linkedArtboards(s, target.linkedGroupId, peekNodes()).filter((sib) => sib.id !== id)
      : [];
    if (s.nodes[parentId]) {
      s.nodes[parentId].children = s.nodes[parentId].children.filter((c) => c !== id);
      syncLinkedChildrenOrDefer(s, parentId);
    }
    if (s.pages.includes(parentId)) invalidateLinkedIndex();
    if (siblings.length) {
      flushDeferredLinkedSync();
      detachLinkedArtboard(s, id, pid, siblings, removed);
      return { deleted: removed };
    }
    const seen = new Set<string>();
    const drop = (nid: string): void => {
      if (seen.has(nid)) return;
      seen.add(nid);
      const cur = s.nodes[nid];
      if (!cur) return;
      for (const c of cur.children || []) drop(c);
      for (const cm of s.comments || []) {
        if (cm.nodeId === nid) {
          if (!cm.layerName) cm.layerName = cur.name;
          if (!cm.pageId) cm.pageId = pid;
        }
      }
      removed.push(nid);
      delete s.nodes[nid];
    };
    drop(id);
    return { deleted: removed };
  }, source === "mcp" ? null : { tool: "Delete", target: node.name, nodeIds: [id] });
}

function duplicateNode(id: string, source: string = "api"): import("./types.ts").Layer {
  if (isPage(id)) throw new HttpError(400, "Pages cannot be duplicated");
  const node = getNode(id);
  const parentId = (node.parentId as string); // not a page (checked above), so it has a parent
  return mutate(source, (s) => {
    // Every component instance root inside the copied subtree (not only the duplicated node itself) gets a new id, and
    // its layers must point at that copy: otherwise update_component sees them as strays and rebuilds them, dropping
    // their overrides. Roots are always visited before their layers, so the map is filled in time.
    const newRootOf: Map<string, string> = new Map();
    // Duplicating a linked artboard creates an independent copy with its own subtree, not another linked sibling.
    const stripLinked = isPage(parentId);
    const copy = (srcId: string, parentId: string): string => {
      const src = s.nodes[srcId];
      const nid = newId();
      const cloned = { ...structuredClone(src), id: nid, parentId, children: [] };
      if (stripLinked) delete cloned.linkedGroupId;
      if (src.componentId && !src.componentRootId) newRootOf.set(srcId, nid);
      if (cloned.componentRootId && newRootOf.has(cloned.componentRootId)) cloned.componentRootId = newRootOf.get(cloned.componentRootId);
      // A copy of a layer from inside an instance (whose instance root isn't being copied) would claim the same slot
      // as the original, and the next update_component would keep one and delete the other. It becomes a plain layer.
      else if (cloned.componentRootId) {
        delete cloned.componentId; delete cloned.componentKey; delete cloned.componentRootId; delete cloned.componentOverrides;
      }
      s.nodes[nid] = cloned;
      s.nodes[nid].children = (src.children || []).filter((c) => s.nodes[c]).map((c) => copy(c, nid));
      return nid;
    };
    const nid = copy(id, parentId);
    const dup = s.nodes[nid];
    dup.name = `${node.name} copy`;
    if (dup.styles.position === "absolute") {
      const top = isPage(parentId);
      dup.styles.left = `${(parseFloat(dup.styles.left) || 0) + (top ? (parseFloat(dup.styles.width) || 0) + 80 : 16)}px`;
      if (!top) dup.styles.top = `${(parseFloat(dup.styles.top) || 0) + 16}px`;
      // An artboard copy goes right of the original, unless another artboard is already there.
      else if (artboardOverlaps(parentId, dup, id)) {
        const pos = nextArtboardPosition(parentId);
        dup.styles.left = `${pos.x}px`;
        dup.styles.top = `${pos.y}px`;
      }
    }
    insertChild(s.nodes[parentId], nid, s.nodes[parentId].children.indexOf(id) + 1);
    return dup;
  }, source === "mcp" ? null : { tool: "Duplicate", target: node.name });
}

function artboardOf(id: string): string {
  const nodes = peekNodes();
  let n = nodes?.[id] ?? getNode(id);
  if (isPage(n.id)) throw new HttpError(400, "A page is not inside an artboard");
  while (!isPage(n.parentId)) {
    const parent = n.parentId ? nodes[n.parentId] : undefined;
    if (!parent) throw new HttpError(404, `Parent "${n.parentId}" not found`);
    n = parent;
  }
  return n.id;
}

const { invalidate: invalidateLinkedIndex, artboards: linkedArtboards } = createLinkedIndex();
let deferredLinkedParents: Set<string> | null = null;

function flushDeferredLinkedSync() {
  if (!deferredLinkedParents?.size) return;
  for (const parentId of deferredLinkedParents) syncLinkedChildren(state, parentId);
  deferredLinkedParents.clear();
}

function withDeferredLinkedSync<T>(fn: () => T): T {
  if (deferredLinkedParents) return fn();
  const pending = new Set<string>();
  deferredLinkedParents = pending;
  let ok = false;
  try {
    const res = fn();
    ok = true;
    return res;
  } finally {
    deferredLinkedParents = null;
    if (ok) for (const parentId of pending) syncLinkedChildren(state, parentId);
  }
}

function runBatch<T>(source: string, fn: () => T, meta: import("./history.ts").EditMeta | null = null): T {
  return batch(source, () => withDeferredLinkedSync(fn), meta);
}

function syncLinkedChildren(s: import("./types.ts").Doc, abId: string) {
  const rawNodes = s === state ? peekNodes() : s.nodes;
  const ab = rawNodes[abId];
  if (!ab?.linkedGroupId || !ab.parentId || !s.pages.includes(ab.parentId)) return;
  for (const sib of linkedArtboards(s, ab.linkedGroupId, rawNodes)) {
    if (sib.id !== abId) s.nodes[sib.id].children = [...ab.children];
  }
}

function syncLinkedChildrenOrDefer(s: import("./types.ts").Doc, abId: string) {
  if (deferredLinkedParents) {
    deferredLinkedParents.add(abId);
    return;
  }
  syncLinkedChildren(s, abId);
}

// When a node's parent is one of a linked group of artboards, return the canonical (first) artboard in the group
// so writes through `parentId` always land in the same place. Returns the id unchanged when the parent isn't a
// linked artboard, or when there's no parent.
function linkedSource(parentId: string | null | undefined): string | null | undefined {
  if (!parentId) return parentId;
  const nodes = peekNodes();
  const p = nodes[parentId];
  if (!p?.linkedGroupId || !p.parentId || !isPage(p.parentId)) return parentId;
  return linkedArtboards(state, p.linkedGroupId, nodes)[0]?.id || parentId;
}

function artboardSize(id: string): { width: number, height: number } {
  const st = (peekNode(id) ?? state.nodes[id]).styles;
  const w = parseFloat(st.width), h = parseFloat(st.height);
  return { width: /px$/.test(st.width || "") && w > 0 ? w : 1280, height: /px$/.test(st.height || "") && h > 0 ? h : 900 };
}

function artboardRect(st: Record<string, string>) {
  const x = parseFloat(st.left) || 0, y = parseFloat(st.top) || 0;
  return { x, y, w: parseFloat(st.width) || 390, h: parseFloat(st.height) || 844 };
}

// Does `board` (styles of an artboard not yet on the page) overlap any artboard on the page other than `ignoreId`?
function artboardOverlaps(pageId: string, board: { id?: string, styles: Record<string, string> }, ignoreId?: string) {
  const nodes = peekNodes();
  const r = artboardRect(board.styles);
  return nodes[pageId].children.some((cid) => {
    if (cid === ignoreId || cid === board.id) return false;
    const o = artboardRect(nodes[cid].styles);
    return r.x < o.x + o.w && o.x < r.x + r.w && r.y < o.y + o.h && o.y < r.y + r.h;
  });
}

// Next free spot for a new artboard on a page: right of the existing ones on the top row.
function nextArtboardPosition(pageId = state.rootId) {
  const nodes = peekNodes();
  const boards = nodes[pageId].children.map((id) => nodes[id].styles);
  if (!boards.length) return { x: 0, y: 0 };
  const top = Math.min(...boards.map((st) => parseFloat(st.top) || 0));
  const right = Math.max(...boards.map((st) => (parseFloat(st.left) || 0) + (parseFloat(st.width) || 390)));
  return { x: Math.round(right + 80), y: Math.round(top) };
}

const MAX_ARTBOARD_SIZE = 100_000;
// A numeric or px artboard size must be positive and sane: a negative one makes artboards overlap, and a huge one
// pushes every later artboard far off to the right. Keywords and other units ("fit-content", "100%") pass through.
function checkArtboardSize(label: string, v: unknown) {
  const px = typeof v === "number" ? v : /^\s*-?\d*\.?\d+(px)?\s*$/.test(String(v)) ? parseFloat(String(v)) : null;
  if (px !== null && !(px > 0 && px <= MAX_ARTBOARD_SIZE)) throw new HttpError(400, `Artboard ${label} must be between 1 and ${MAX_ARTBOARD_SIZE}px (got ${JSON.stringify(v)})`);
}

function createArtboard({ name = "Frame", width = 390, height = 844, x, y, styles = {}, pageId, linkedTo, previewWidths }: { name?: string, width?: number | string, height?: number | string, x?: number, y?: number, styles?: Record<string, any>, pageId?: string, linkedTo?: string, previewWidths?: number[] } = {}, source: string = "mcp") {
  checkArtboardSize("width", width);
  checkArtboardSize("height", height);
  const trimmedPage = typeof pageId === "string" ? pageId.trim() : "";
  const page = trimmedPage ? getPage(trimmedPage).id : state.rootId;
  const pos = x === undefined || y === undefined ? nextArtboardPosition(page) : { x, y };
  // The artboard's width overrides must respect the existing cap (1..100000 px) and not be negative.
  const cleanPreviewWidths = Array.isArray(previewWidths) ? previewWidths.filter((w) => Number.isFinite(w) && w > 0 && w <= MAX_ARTBOARD_SIZE).map((w) => Number(w)) : undefined;
  const targetName = cleanName(name, "Frame");
  return runBatch(source, () => {
    const artboard = createNode(
      { parentId: page, tag: "div", name, styles: { ...styles, width, height, left: x ?? pos.x, top: y ?? pos.y } },
      source,
    );
    // `linkedTo`: clone the source artboard's subtree into a sibling at a different width, sharing the same child nodes.
    // Each child (and the new artboard itself) gets `linkedGroupId`; the new artboard keeps its own copy of `children`
    // synced across the group, so history tracking/undo and deleting one linked artboard never corrupt its sibling.
    if (linkedTo) {
      const sourceNode = getNode(linkedTo);
      if (!isPage(sourceNode.id) && sourceNode.parentId && state.pages.includes(sourceNode.parentId)) {
        const groupId = sourceNode.linkedGroupId || newId();
        // Stamp the source and its descendants (descendants that are also linked already share this group).
        sourceNode.linkedGroupId = groupId;
        const stampSeen = new Set<string>();
        const stamp = (id: string): void => {
          if (stampSeen.has(id)) return;
          stampSeen.add(id);
          const n = state.nodes[id];
          if (!n) return;
          if (id !== sourceNode.id) n.linkedGroupId = groupId;
          for (const c of n.children || []) stamp(c);
        };
        stamp(sourceNode.id);
        artboard.linkedGroupId = groupId;
        artboard.children = [...sourceNode.children];
        invalidateLinkedIndex();
      }
    }
    if (cleanPreviewWidths?.length) artboard.previewWidths = cleanPreviewWidths;
    return artboard;
  }, { tool: source === "mcp" ? "create_artboard" : "Draw Frame", target: targetName, artboard: targetName });
}

// Root CSS, design tokens and the icon registry live in design-system.ts; they read and edit the open project through these.
setupDesignSystem({
  getState: () => state, mutate: (source, fn, meta) => mutate(source, fn, meta), flushWrites: () => flushWrites(),
  readProject: (id) => readProject(id),
});

// Insert a parsed HTML spec tree (lenient: bad tags/styles/attrs are dropped with warnings). Call inside mutate/batch.
type ArtboardRowCursor = { count: number, top: number, right: number };
function artboardRowCursor(pageId: string): ArtboardRowCursor {
  const nodes = peekNodes();
  const children = nodes[pageId]?.children || [];
  if (!children.length) return { count: 0, top: 0, right: 0 };
  let top = Infinity, right = -Infinity;
  for (const id of children) {
    const st = nodes[id].styles;
    const t = parseFloat(st.top) || 0;
    const r = (parseFloat(st.left) || 0) + (parseFloat(st.width) || 390);
    if (t < top) top = t;
    if (r > right) right = r;
  }
  return { count: children.length, top, right };
}
function advanceRowCursor(cur: ArtboardRowCursor, st: Record<string, string>) {
  const t = parseFloat(st.top) || 0;
  const r = (parseFloat(st.left) || 0) + (parseFloat(st.width) || 390);
  cur.top = cur.count ? Math.min(cur.top, t) : t;
  cur.right = cur.count ? Math.max(cur.right, r) : r;
  cur.count += 1;
}

type AddSubtreeOpts = { defined?: Set<string>, abCursor?: ArtboardRowCursor };

function addSubtree(spec: import("./types.ts").LayerSpec, parentId: string, index: number | undefined, warnings: string[], opts: AddSubtreeOpts = {}): string {
  if (spec.component) {
    const comp = state.components?.[spec.component];
    if (comp) {
      const overrides = extractComponentOverridesFromSpec(spec);
      const rootName = spec.name && spec.name !== "Frame" ? spec.name : undefined;
      const rootId = components.instantiateIntoState(comp, parentId, index, overrides, rootName, warnings).rootId;
      if (opts.abCursor && isPage(parentId) && state.nodes[rootId]) advanceRowCursor(opts.abCursor, state.nodes[rootId].styles);
      return rootId;
    }
    warnings.push(`Component "${spec.component}" is not registered; built as a regular layer`);
  }
  const parent = getNode(parentId);
  const label = cleanName(spec.name, spec.tag);
  let tag;
  try {
    tag = cleanTag(spec.tag);
  } catch (err) {
    warnings.push(`${label}: ${errorMessage(err)}; using div`);
    tag = "div";
  }
  let styles = lenientMerge(mergeStyles, spec.styles, warnings, label);
  const isTopArtboard = isPage(parent.id);
  if (isTopArtboard) {
    const cur = opts.abCursor;
    const pos = cur ? (cur.count ? { x: Math.round(cur.right + 80), y: Math.round(cur.top) } : { x: 0, y: 0 }) : nextArtboardPosition(parent.id);
    styles = { left: `${pos.x}px`, top: `${pos.y}px`, width: "390px", height: "fit-content", backgroundColor: "#ffffff", overflow: "hidden", ...styles, position: "absolute" };
  }
  const attrs = lenientMerge((b, p) => mergeAttrs(b, p, tag), spec.attrs, warnings, label);
  const id = newId();
  const noText = holdsNoText(tag);
  const text = cleanText(spec.text);
  if (noText && text.trim()) warnings.push(`${label}: <${tag}> can't hold text; dropped "${text.length > 40 ? `${text.slice(0, 37)}…` : text}"`);
  state.nodes[id] = { id, name: label, tag, parentId: parent.id, children: [], text: noText ? "" : text, styles, attrs };
  if (parent.linkedGroupId) state.nodes[id].linkedGroupId = parent.linkedGroupId;
  if (spec.slot && SLOT_NAME_RE.test(spec.slot)) state.nodes[id].slot = spec.slot; // kept for create_component({ nodeId })
  let classes: string[] = [];
  for (const c of spec.classes || []) {
    try { classes = cleanClassList([...classes, c]); } catch (err) { warnings.push(`${label}: ${errorMessage(err)}`); }
  }
  const defined = opts.defined ?? new Set(definedRootClasses(state.rootCss));
  const missing = classes.filter((c) => !defined.has(c));
  if (missing.length) warnings.push(`${label}: ${missing.map((c) => `.${c}`).join(", ")} ${missing.length === 1 ? "isn't" : "aren't"} in the root CSS; add ${missing.length === 1 ? "it" : "them"} with update_root_css first. Dropped`);
  classes = classes.filter((c) => !missing.includes(c));
  if (classes.length) state.nodes[id].classes = classes;
  insertChild(state.nodes[parent.id], id, index);
  if (isTopArtboard && opts.abCursor) advanceRowCursor(opts.abCursor, styles);
  const childOpts: AddSubtreeOpts = { defined };
  for (const child of spec.children || []) {
    // Lenient like the rest of write_html: a nested element that couldn't render where it was written is skipped
    // (with its subtree) and reported, instead of failing the whole call or leaving an invisible layer.
    const why = nestError(state.nodes[id], specTag(child));
    if (why) { warnings.push(`${cleanName(child.name, child.tag)}: ${why}; skipped`); continue; }
    addSubtree(child, id, undefined, warnings, childOpts);
  }
  return id;
}

// The tag addSubtree will actually use for a spec (unknown tags become div).
function specTag(spec: import("./types.ts").LayerSpec) {
  try { return cleanTag(spec.tag); } catch { return "div"; }
}

function writeHtml({ html, parentId, targetNodeId, mode = "insert-children", index, lint = true }: { html: string, parentId?: string, targetNodeId?: string, mode?: string, index?: number, lint?: boolean }, source: string = "mcp") {
  const { specs: rawSpecs, warnings } = htmlToSpecs(html);
  if (!rawSpecs.length) throw new HttpError(400, "No elements found in html");
  const specs = expandIconSpecs(rawSpecs, state.icons, warnings);
  if (!specs.length) throw new HttpError(400, warnings[0] || "No elements found in html");
  let parent = (typeof parentId === "string" ? parentId.trim() : "") || state.rootId;
  let at = index;
  let replaceTargetName = null;
  if (mode === "replace") {
    if (!targetNodeId) throw new HttpError(400, "targetNodeId is required for mode=replace");
    const target = getNode(targetNodeId);
    if (isPage(target.id)) throw new HttpError(400, "A page cannot be replaced");
    replaceTargetName = target.name;
    parent = (target.parentId as string); // not a page (checked above)
    at = state.nodes[parent].children.indexOf(target.id);
    if (isPage(parent)) for (const sp of specs) sp.styles = { left: target.styles.left, top: target.styles.top, ...sp.styles };
  }
  parent = linkedSource(parent) || parent;
  const parentNode = getNode(parent);
  // The top-level elements are what the caller asked for, so a misplaced one fails the call with a clear reason.
  for (const sp of specs) assertCanNest(parentNode, specTag(sp));
  const firstLabel = cleanName(specs[0].name, specs[0].tag);
  const targetLabel = mode === "replace"
    ? (specs.length === 1 ? firstLabel : replaceTargetName)
    : (specs.length === 1 ? firstLabel : (isPage(parent) ? `${specs.length} artboards` : parentNode.name));
  const defined = new Set(definedRootClasses(state.rootCss));
  const created = runBatch(source, () => {
    if (mode === "replace" && targetNodeId) deleteNode(targetNodeId, source);
    const abCursor = isPage(parent) ? artboardRowCursor(parent) : undefined;
    return specs.map((sp, i) => addSubtree(sp, parent, at === undefined ? undefined : at + i, warnings, { defined, abCursor }));
  }, { tool: "write_html", target: targetLabel ?? undefined });
  const countAll = (id: string): number => 1 + state.nodes[id].children.reduce((a, c) => a + countAll(c), 0);
  const subtree = (id: string): string[] => [id, ...state.nodes[id].children.flatMap(subtree)];
  warnings.push(...rootCssHints(created.flatMap(subtree), state, { lint }));
  return {
    created: created.map((id) => ({ id, name: state.nodes[id].name, tag: state.nodes[id].tag })),
    layers: created.reduce((a, id) => a + countAll(id), 0),
    parentId: parent,
    warnings,
  };
}

// Comments live in comments.ts; they read the open document and undo history, and save and broadcast through these.
setupComments({
  getState: () => state, getHistory: getHistoryState,
  getNode, isPage, pageOf, persist, sendEvent,
});

// Export (HTML, JSX, project .zip) lives in export.ts; it reads the open document, fonts and other projects through these.
setupExport({ getState: () => state, getFonts: () => fonts, getFontsRev: () => fontsRev, publicUrl: PUBLIC_URL, readProject, dataDir: DATA_DIR });

// Indented outline for agents. Bounded so a big page can't flood the context: long sibling runs are cut after
// `maxChildren` (with a pointer to get_children), and the whole outline stops after `maxLines`.
function outline(nodeId: string = state.rootId, depth: number = 4, { maxLines = 400, maxChildren = 40 }: { maxLines?: number, maxChildren?: number } = {}) {
  const lines = [];
  let cut = false;
  const walk = (id: string, lvl: number): void => {
    if (lines.length >= maxLines) { cut = true; return; }
    const n = state.nodes[id];
    // Defense in depth: a dangling id (mid-update_component, detached child) can sneak into a children list.
    // Same guard as server/export.ts (PR #91): without it the next access throws "Cannot read properties of
    // undefined (reading 'styles')" and the whole outline call fails. Returning early keeps the outline usable
    // for the surrounding tree.
    if (!n) return;
    const size = n.styles.width || n.styles.height ? ` [${n.styles.width || "auto"} x ${n.styles.height || "auto"}]` : "";
    const txt = n.text ? ` "${n.text.length > 40 ? `${n.text.slice(0, 37)}...` : n.text}"` : "";
    const hidden = lvl >= depth && n.children.length ? ` (+${n.children.length} children)` : "";
    lines.push(`${"  ".repeat(lvl)}${id} <${isPage(id) ? "page" : n.tag}> ${n.name}${size}${txt}${hidden}`);
    if (lvl >= depth) return;
    n.children.slice(0, maxChildren).forEach((c) => walk(c, lvl + 1));
    if (n.children.length > maxChildren && lines.length < maxLines) {
      lines.push(`${"  ".repeat(lvl + 1)}… ${n.children.length - maxChildren} more children of ${n.name} (get_children({ nodeId: "${id}", offset: ${maxChildren} }))`);
    }
  };
  walk(getNode(nodeId).id, 0);
  if (cut) lines.push(`… outline cut at ${maxLines} lines; pass a deeper nodeId or a smaller depth`);
  return lines.join("\n");
}

// ---------------------------------------------------------------------------
// Fonts
// ---------------------------------------------------------------------------
let fontsRev = 0; // bumps when the font library changes, so the renderer reloads pages that use fonts
const fontsChanged = () => {
  fontsRev += 1;
  sendEvent("fonts", { fonts: fonts.list(), v: Date.now(), rev: fontsRev });
};
async function addFont(input: any) {
  let entry;
  if (input.source === "google" || (input.family && !input.data && !input.filePath)) entry = await fonts.addGoogle({ family: input.family, axes: input.axes });
  else if (input.filePath) entry = await fonts.addFromPath(input.filePath, input);
  else entry = await fonts.addUpload(input);
  fontsChanged();
  return { ...entry, cssFamily: fonts.stack(entry.family) };
}
async function removeFont(id: string) {
  const f = await fonts.remove(id);
  fontsChanged();
  return { removed: f.family };
}

// ---------------------------------------------------------------------------
// Assets (images and other uploaded files): every upload is project-scoped, served at /api/assets/:file, and
// exported into the project .zip at assets/<id>.<ext> so <img src="…"> keeps working offline.
// ---------------------------------------------------------------------------
let assetsRev = 0;
async function addAsset(input: { fileName?: string, filePath?: string, url?: string, dataBase64?: string, mime?: string, kind?: "asset" | "reference" }) {
  let entry: import("./types.ts").Asset;
  if (input.filePath) entry = await assets.addFromPath(input.filePath, { kind: input.kind });
  else if (input.url) entry = await assets.addFromUrl(input.url, { fileName: input.fileName, mime: input.mime, kind: input.kind });
  else if (input.dataBase64) entry = await assets.addUpload({ fileName: input.fileName || "asset", data: input.dataBase64, mime: input.mime, kind: input.kind });
  else throw new HttpError(400, "Provide url (http/https), filePath (a local path the server can read), or dataBase64 (base64 of the file bytes)");
  assetsRev += 1;
  return entry;
}
async function removeAsset(id: string) {
  const res = await assets.remove(id);
  assetsRev += 1;
  return res;
}

// ---------------------------------------------------------------------------
// MCP (tools live in mcp-tools.ts) & Renderer
// ---------------------------------------------------------------------------
const artboardContentHasher = createArtboardContentHasher();
const auditCache = createAuditCache();
const artboardContentKey = (artboardId: string) => artboardContentHasher.keyFor(state, artboardId, fontsRev, assetsRev);
const renderer = new Renderer(`http://127.0.0.1:${PORT}`, { contentKey: artboardContentKey });

// Computed styles from an open editor tab. The canvas already has the page laid out with the same CSS as the
// render page, so a tab that shows this artboard at the current version answers in a few ms, where headless Chrome
// would load the artboard first. Every editor tab is asked; the first usable answer wins. A tab that can't answer
// (another project or page, an older version, a drag in progress, fonts still loading) says so, and if none can
// within TAB_MEASURE_MS, the caller uses headless Chrome.
const tabMeasures: Map<string, { done: (result: Record<string, unknown> | null) => void, waiting: number, timer: NodeJS.Timeout }> = new Map();
let tabMeasureSeq = 0;
function measureInTab({ artboardId, nodeIds, properties }: { artboardId: string, nodeIds: string[], properties: string[] }): Promise<Record<string, unknown> | null> {
  if (TAB_MEASURE_MS <= 0 || !editorClients.size) return Promise.resolve(null);
  const id = `m${++tabMeasureSeq}`;
  const req = { id, projectId: state.id, version: state.version, fontsRev, artboardId, nodeIds, properties };
  return new Promise((resolve) => {
    const done = (result: Record<string, unknown> | null) => { const m = tabMeasures.get(id); if (!m) return; clearTimeout(m.timer); tabMeasures.delete(id); resolve(result); };
    tabMeasures.set(id, { done, waiting: editorClients.size, timer: setTimeout(() => done(null), TAB_MEASURE_MS) });
    for (const res of editorClients) res.write(`event: measure\ndata: ${JSON.stringify(req)}\n\n`);
  });
}
function answerTabMeasure(id: string, body: any) {
  const m = tabMeasures.get(id);
  if (!m) return { ok: false }; // already answered, or timed out
  if (body && body.result && typeof body.result === "object" && body.version === state.version) m.done(body.result);
  else if (--m.waiting <= 0) m.done(null);
  return { ok: true };
}
async function auditArtboards({ nodeIds, width, checkContrast = false, checkTapTargets }: { nodeIds?: string[], width?: number, checkContrast?: boolean, checkTapTargets?: boolean } = {}) {
  const rawIds = nodeIds?.length
    ? nodeIds
    : getUiSelection().ids.filter((id) => state.nodes[id] && !isPage(id));
  const artboards: string[] = [];
  const seen: Set<string> = new Set();
  // Linked artboards share a layer tree: when the user asks for one member's audit, walk the rest of the group too
  // so a fix on desktop surfaces the same fix on mobile. `seen` de-dups so the audit doesn't run twice on the
  // shared tree.
  const pushAb = (ab: string | null | undefined) => {
    if (ab && !seen.has(ab)) {
      seen.add(ab);
      artboards.push(ab);
      const group = state.nodes[ab]?.linkedGroupId;
      if (group) for (const sib of linkedArtboards(state, group)) {
        if (sib.id !== ab && !seen.has(sib.id)) {
          seen.add(sib.id);
          artboards.push(sib.id);
        }
      }
    }
  };
  if (rawIds.length) {
    for (const id of rawIds) {
      getNode(id);
      if (isPage(id)) {
        for (const cid of state.nodes[id].children || []) pushAb(cid);
      } else {
        pushAb(artboardOf(id));
      }
    }
  } else {
    for (const cid of state.nodes[state.rootId]?.children || []) pushAb(cid);
  }
  if (!artboards.length) throw new HttpError(400, "Canvas is empty");
  look(artboards, "audit_artboard", artboards.length === 1 ? state.nodes[artboards[0]].name : `${artboards.length} artboards`);
  const audits = [];
  const summary: Record<string, number> = { brokenImages: 0, overflows: 0, missingFonts: 0, missingGlyphs: 0, tapTargets: 0, lowContrast: 0, overlaps: 0, stacking: 0 };
  for (const ab of artboards) {
    const size = artboardSize(ab);
    const effectiveWidth = typeof width === "number" && Number.isFinite(width) && width > 0 ? Math.round(width) : size.width;
    const tapEnabled = checkTapTargets === undefined ? effectiveWidth <= 480 : Boolean(checkTapTargets);
    const auditKey = `${artboardContentKey(ab)}|w=${effectiveWidth}|o=${width ?? ""}|c=${checkContrast ? 1 : 0}|t=${tapEnabled ? 1 : 0}`;
    let report = auditCache.get(auditKey);
    if (!report) {
      report = await renderer.audit({
        artboardId: ab,
        ...size,
        widthOverride: width,
        checkContrast,
        checkTapTargets,
      });
      auditCache.set(auditKey, report);
    }
    // Stamp artboardId before explainAudit so it can land on every overlap/stacking finding. explainAudit mutates
    // the report in place — `audits.push({ artboardId, ...report })` would overwrite our stamp, so we keep the
    // artboardId on the report itself.
    report.artboardId = ab;
    explainAudit(report);
    for (const k of Object.keys(summary)) summary[k] += report.summary?.[k] || 0;
    audits.push({ artboardId: ab, name: state.nodes[ab].name, ...report });
  }
  const overlapsTruncated = audits.some((a) => a.overlapsTruncated);
  const stackingTruncated = audits.some((a) => a.stackingTruncated);
  return {
    ok: audits.every((a) => a.ok),
    summary,
    audits,
    // Top-level truncation flags — the per-artboard audits[i].overlapsTruncated exists too, but ORing across the
    // batch up here saves the agent from re-walking `audits` when one bad artboard capped and the rest didn't.
    // Omit the field entirely when no truncation occurred so the shape matches a per-artboard audit that didn't
    // cap (the browser-side script uses the same "absent when false" convention).
    ...(overlapsTruncated ? { overlapsTruncated: true } : {}),
    ...(stackingTruncated ? { stackingTruncated: true } : {}),
  };
}

// Make an audit report easy to act on: every finding names its layer, and a container that only overflows because a
// layer inside it is too wide points at that layer (causedBy) instead of counting as a separate problem.
function explainAudit(report: any) {
  if (!report || report.error) return report;
  const named = (list: any[] | undefined) => (list || []).map((f) => (f.nodeId && state.nodes[f.nodeId] ? { nodeId: f.nodeId, name: state.nodes[f.nodeId].name, ...f } : f));
  for (const k of ["brokenImages", "missingGlyphs", "tapTargets", "lowContrast"]) report[k] = named(report[k]);
  // Pair-based findings: name both endpoints (a/b) so an agent can call get_node_info on either without guessing.
  // Defensive against malformed payloads (older clients, transport glitches): only map when the field is an array.
  const pairName = (pair: any) => ({
    ...pair,
    artboardId: report.artboardId,
    aName: pair.a && state.nodes[pair.a] ? state.nodes[pair.a].name : undefined,
    bName: pair.b && state.nodes[pair.b] ? state.nodes[pair.b].name : undefined,
    parentName: pair.parentId && state.nodes[pair.parentId] ? state.nodes[pair.parentId].name : undefined,
  });
  report.overlaps = Array.isArray(report.overlaps) ? report.overlaps.map(pairName) : [];
  report.stacking = Array.isArray(report.stacking) ? report.stacking.map(pairName) : [];
  const overflows = named(report.overflows);
  const ids = overflows.map((o) => o.nodeId);
  for (const o of overflows) {
    if (o.type !== "horizontal-overflow") continue;
    const inside = ids.filter((id) => id !== o.nodeId && state.nodes[id] && isAncestor(o.nodeId, id));
    if (inside.length) o.causedBy = inside;
  }
  // Point at the real causes only, not at containers that are themselves just overflowing because of them.
  const effects = new Set(overflows.filter((o) => o.causedBy).map((o) => o.nodeId));
  for (const o of overflows) if (o.causedBy) o.causedBy = o.causedBy.filter((id: string) => !effects.has(id));
  report.overflows = overflows;
  if (report.summary) {
    const s = report.summary;
    s.overflows = overflows.filter((o) => !o.causedBy).length;
    report.ok = (s.brokenImages || 0) === 0
      && s.overflows === 0
      && (s.missingFonts || 0) === 0
      && (s.missingGlyphs || 0) === 0
      && (s.tapTargets || 0) === 0
      && (s.lowContrast || 0) === 0;
  }
  return report;
}

const components = createComponentEngine({
  getState: () => state, peekNodes, getNode, isPage, safePageOf, nestError, insertChild, nextArtboardPosition, definedClasses, mutate, specTag,
});

const mcpContext: import("./mcp-tools.ts").McpContext = {
  state: () => state,
  urls: { ui: PUBLIC_URL, mcp: `${PUBLIC_URL}/mcp` },
  getNode, isPage, pageOf, artboardOf, artboardSize, outline, exportCode, renderer, measureInTab, auditArtboards, explainAudit,
  createNode, updateNode, updateNodesMatching, deleteNode, duplicateNode, createArtboard, writeHtml,
  components: { list: () => components.list(), create: (a, s) => components.create(a, s), instantiate: (a, s) => components.instantiate(a, s), update: (a, s) => components.update(a, s), remove: (a, s) => components.remove(a, s) },
  rootCss: { get: (opts) => getRootCss(opts), update: (patch) => updateRootCss(patch, "mcp"), import: (opts) => importRootCss(opts, "mcp"), hints: (ids, opts) => rootCssHints(ids, state, opts) },
  tokens: { export: () => exportDesignTokens(state), import: (opts) => applyDesignTokens(opts, "mcp") },
  icons: { list: () => listIcons(), register: (opts) => registerIcons(opts, "mcp"), remove: (name) => deleteIcon(name, "mcp") },
  batch: (source, fn, meta) => runBatch(source, fn, meta),
  undo: (source) => stepHistory(source, "undo"),
  agentStep: (direction, opts) => agentHistoryStep(direction, opts),
  redo: (source) => stepHistory(source, "redo"),
  selection: () => { const sel = getUiSelection(); return { ...sel, ids: sel.ids.filter((id) => state.nodes[id]) }; },
  presence: presenceList,
  touch,
  look,
  finishWorking,
  focusNodes: (ids, zoom) => {
    if (!ids?.length) { sendEvent("focus", { ids: [], zoom: false }); return; }
    const page = pageOf(ids[0]);
    if (page !== state.rootId) switchPage(page, "mcp");
    sendEvent("focus", { ids, zoom });
  },
  projects: { list: projectList, create: createProject, open: openProject, rename: renameProject, duplicate: duplicateProject, remove: deleteProject },
  pages: { create: createPage, open: switchPage, update: updatePage, remove: deletePage },
  fonts: { list: () => fonts.list().map((f) => ({ ...f, cssFamily: fonts.stack(f.family) })), add: addFont, remove: removeFont },
  assets: { list: (opts: { kind?: "asset" | "reference" } = {}) => assets.list(opts), add: addAsset, remove: removeAsset, library: assets, publicUrl: (file: string) => `${PUBLIC_URL}/api/assets/${file}` },
  checkpoints: {
    list: (opts: { limit?: number, since?: string, kind?: "auto" | "manual" } = {}) => publicCheckpoints(opts),
    save: (name) => {
      const cp = createCheckpoint(name || "Manual checkpoint", { auto: false, kind: "manual" });
      return { id: cp.id, name: cp.name, at: cp.at, layerCount: cp.layerCount };
    },
    restore: restoreCheckpointForMcp,
  },
  git: { status: gitApi.status, push: gitApi.push, pull: gitApi.pull },
  comments: {
    openCount: openCommentCount,
    list: mcpGetComments,
    reply: (id, text, linkStep = true, reopen = false) => {
      agentVisibleComment(id);
      const store = mcpContextStore.getStore();
      return replyComment(id, { text, author: store?.agent?.name || "Agent", linkStep, reopen });
    },
    resolve: (id) => {
      agentVisibleComment(id);
      return updateComment(id, { status: "resolved" });
    },
  },
  session: {
    setTitle: setSessionTitle,
  },
};

function buildMcpServer() {
  const server = new McpServer({ name: "weft", version: PKG_VERSION }, { instructions: SERVER_INSTRUCTIONS });
  registerTools(server, mcpContext);
  return server;
}

// Building a server registers every tool schema, so idle servers are pooled and reused. Each request still gets
// a server of its own (one transport per server at a time), so concurrent requests never share one.
const MCP_POOL_MAX = 8;
const mcpPool: McpServer[] = [];
const acquireMcpServer = () => mcpPool.pop() || buildMcpServer();
async function releaseMcpServer(server: McpServer, transport: import("@modelcontextprotocol/sdk/server/streamableHttp.js").StreamableHTTPServerTransport) {
  try {
    await transport.close();
    await server.close();
  } catch {
    return; // don't reuse a server that didn't close cleanly
  }
  if (mcpPool.length < MCP_POOL_MAX) mcpPool.push(server);
}

// ---------------------------------------------------------------------------
// HTTP app, security guards, routes, and startup
// ---------------------------------------------------------------------------
const app = express();
app.disable("x-powered-by");

// Block DNS-rebinding and cross-site writes: only accept requests addressed to (and sent from) localhost.
const hostOk = (h: string | undefined) => Boolean(h) && ALLOWED_HOSTS.has(String(h).toLowerCase().replace(/:\d+$/, ""));
app.use((req, res, next) => {
  if (!hostOk(req.headers.host)) return res.status(403).json({ error: "Host not allowed" });
  const origin = req.headers.origin;
  if (origin && origin !== "null") {
    try {
      if (!hostOk(new URL(origin).host)) return res.status(403).json({ error: "Origin not allowed" });
    } catch {
      return res.status(403).json({ error: "Bad origin" });
    }
  }
  next();
});
app.use(express.json({ limit: "25mb" }));
// public/ is the built editor UI (npm run build: ui/ → public/).
app.use(express.static(path.join(ROOT, "public")));
if (!existsSync(path.join(ROOT, "public", "index.html"))) {
  console.warn("[weft] the editor UI isn't built yet (public/index.html is missing): run `npm run build`. The API and MCP work without it.");
}

registerRoutes(app, {
  getState: () => state,
  mutate,
  batch: runBatch,
  stepHistory,
  setUiSelection,
  createPage,
  switchPage,
  updatePage,
  deletePage,
  projectList,
  projectPreview,
  createProject,
  openProject,
  renameProject,
  duplicateProject,
  deleteProject,
  fonts,
  getFontsRev: () => fontsRev,
  addFont,
  removeFont,
  assets,
  addAsset,
  removeAsset,
  publicUrl: PUBLIC_URL,
  answerTabMeasure,
  getRootCss,
  updateRootCss,
  importRootCss,
  listIcons,
  registerIcons,
  deleteIcon,
  exportDesignTokens,
  applyDesignTokens,
  createNode,
  updateNode,
  deleteNode,
  duplicateNode,
  artboardOf,
  pageOf,
  artboardSize,
  previewFrameHtml,
  previewShellHtml,
  renderPageHtml,
  exportCode,
  exportProjectZip,
  historyPayload,
  searchHistory,
  findHistoryIndex,
  jumpHistory,
  undoLastAgentRun,
  publicCheckpoints,
  createCheckpoint,
  restoreCheckpointById,
  gitApi,
  listComments,
  addComment,
  replyComment,
  updateComment,
  deleteComment,
  allActivitySessions,
  revertActivitySession,
  presencePayload,
  sseClients,
  editorClients,
  agentSessions,
  agentCursors,
  agentFromRequest,
  emitPresence,
  noteMcpActivity,
  clearAgentActivity,
  mcpContextStore,
  acquireMcpServer,
  releaseMcpServer,
});

// Graceful shutdown: wait for pending checkpoint commits and writes to reach disk, then exit. Signals cover POSIX and Ctrl+C / Ctrl+Break;
// on Windows `kill("SIGTERM")` terminates the process outright, so a parent can instead send "shutdown" over IPC.
let shuttingDown = false;
async function shutdown(reason: string) {
  if (shuttingDown) return;
  shuttingDown = true;
  setTimeout(() => process.exit(1), 5000).unref(); // never hang on a stuck disk write
  try {
    await waitForPendingCommits(); // checkpoint commits still landing in git
    await flushWrites();
  } catch (err) { console.error(`[weft] flush on ${reason} failed:`, err); }
  renderer.stop();
  process.exit(0);
}
for (const sig of ["SIGINT", "SIGTERM", ...(process.platform === "win32" ? ["SIGBREAK"] : [])]) process.on(sig, () => shutdown(sig));
if (process.send) process.on("message", (msg) => { if (msg === "shutdown") shutdown("ipc"); });

await fonts.load();
await assets.load();
await loadWorkspace();
// A leftover placeholder next to real projects (from an older version, or a crash) goes now rather than on the next create.
const firstReal = getWorkspaceProjects().find((p) => !p.placeholder);
if (firstReal) await dropPlaceholders(firstReal.id, "init");
app.listen(PORT, HOST, () => {
  console.log(`weft UI   ${PUBLIC_URL}`);
  console.log(`weft MCP  ${PUBLIC_URL}/mcp`);
});
