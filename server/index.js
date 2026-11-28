// weft (formerly Paper-Lite): HTML/CSS design canvas with an MCP-first API.
// One process: static UI, projects/pages/checkpoints/sessions/fonts on disk, SSE live sync, Streamable HTTP MCP at /mcp.
import express from "express";
import fs from "node:fs/promises";
import { existsSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { AsyncLocalStorage } from "node:async_hooks";
import { randomBytes, randomUUID } from "node:crypto";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { StreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/streamableHttp.js";
import {
  HttpError, ID_RE, SLOT_NAME_RE, SVG_TAGS, VOID_TAGS, cleanName, cleanText, didYouMean, holdsNoText, cleanTag, emptyPage, emptyProject, lenientMerge, mergeAttrs, mergeStyles,
  newId, normalizeProject, emptyRootCss, definedRootClasses, cleanClassList, errorMessage,
} from "./model.js";
import { FontLibrary, renameWithRetry } from "./fonts.js";
import { htmlToSpecs } from "./html-import.js";
import { Renderer } from "./renderer.js";
import { registerTools, SERVER_INSTRUCTIONS } from "./mcp-tools.js";
import { exportCode, exportProjectZip, setupExport } from "./export.js";
import { previewFrameHtml, previewShellHtml, renderPageHtml } from "./preview.js";
import {
  applyDesignTokens, definedClasses, deleteIcon, getRootCss, importRootCss, listIcons, registerIcons, rootCssHints, setupDesignSystem,
  updateRootCss,
} from "./design-system.js";
import {
  agentCursors, agentFromRequest, agentSessions, emitPresence, finishWorking, getUiSelection, look, presence, presenceList,
  presencePayload, setUiSelection, setupPresence, touch,
} from "./presence.js";
import {
  addComment, agentVisibleComment, deleteComment, listComments, mcpGetComments, openCommentCount, replyComment, setupComments, updateComment,
} from "./comments.js";
import { CheckpointRepo } from "./checkpoint-store.js";
import { expandIconSpecs } from "./icons.js";
import { exportDesignTokens } from "./design-tokens.js";
import { createComponentEngine, extractComponentOverridesFromSpec, trackNodeOverrides } from "./components.js";
import { revertPatches } from "./selective-revert.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), ".."); // the repo root (data/, public/, shared/)
const DATA_DIR = process.env.DATA_DIR || path.join(ROOT, "data");
const PROJECTS_DIR = path.join(DATA_DIR, "projects");
const WORKSPACE_FILE = path.join(DATA_DIR, "workspace.json");
const LEGACY_FILE = path.join(DATA_DIR, "canvas.json");
const PORT = Number(process.env.PORT || 3000);
const HOST = process.env.HOST || "127.0.0.1";
const PUBLIC_URL = process.env.PUBLIC_URL || `http://localhost:${PORT}`;
const ALLOWED_HOSTS = new Set(
  ["localhost", "127.0.0.1", "[::1]", ...(process.env.ALLOWED_HOSTS || "").split(",")]
    .map((h) => h.trim().toLowerCase())
    .filter(Boolean),
);
const HISTORY_LIMIT = 60;
const HISTORY_LOG_LIMIT = 5000; // edit-log lines kept per project (metadata only; undo stays in memory)
// Edits update memory at once; their disk writes are coalesced and land at most this often.
const PERSIST_THROTTLE_MS = Number(process.env.PERSIST_THROTTLE_MS ?? 300);
// get_computed_styles asks an open editor tab first (it already has the artboard laid out); this long for an answer
// before falling back to headless Chrome. 0 turns it off.
const TAB_MEASURE_MS = Number(process.env.TAB_MEASURE_MS ?? 500);
const SESSION_GAP_MS = 120_000;
const PROJECT_COLORS = ["#9ad6a4", "#7aa7ff", "#f5b971", "#f4a7c3", "#c3b5f5"];
const PKG_VERSION = JSON.parse(await fs.readFile(path.join(ROOT, "package.json"), "utf8")).version;

// ---------------------------------------------------------------------------
// Workspace: projects on disk, one open project in memory (`state`)
// ---------------------------------------------------------------------------
/** @type {import("./types.js").Workspace} */
let workspace = { activeProjectId: null, projects: [] };
/** @type {import("./types.js").Doc} the open project (set by the startup code at the end of this file) */
let state;
/** @type {import("./types.js").HistoryEntry[]} */
let historyTimeline = [];
let historyCursor = -1;
// Undo history of projects opened earlier in this run, kept when another project is opened so that switching back
// (by you or by another agent: the open project is shared) doesn't wipe everyone's undo. It's only restored when the
// project's content is unchanged since, so its patches still apply. In memory only, like the open project's history.
/** @type {Map<string, { timeline: import("./types.js").HistoryEntry[], cursor: number, fingerprint: string }>} */
const closedHistories = new Map();
const CLOSED_HISTORY_LIMIT = 8;
// It covers what history patches change (applyPatchSide), with keys sorted because loading a project can reorder them.
/** @param {unknown} v */
const sortedJson = (v) => JSON.stringify(v, (_k, x) => (x && typeof x === "object" && !Array.isArray(x) ? Object.fromEntries(Object.keys(x).sort().map((k) => [k, x[k]])) : x));
/** @param {import("./types.js").Doc} doc */
const historyFingerprint = (doc) => sortedJson([doc.pages, doc.nodes, doc.rootCss, doc.icons ?? null, doc.components ?? {}]);
/** @type {import("./checkpoint-store.js").Checkpoint[]} snapshots live in git */
let projectCheckpoints = [];
/** @type {Record<string, any>} the open project's git remote, as the browser may see it (no token) */
let projectRemote = { connected: false };
/** @type {import("./types.js").ActivitySession[]} */
let projectSessions = [];
// Last write per agent session: each agent's run gets its own "Before agent run" checkpoint, so every agent's
// activity session can be reverted, not only the first agent's.
/** @type {Map<string, number>} */
const lastMcpWriteAt = new Map();
const mcpAgentKey = () => mcpContextStore.getStore()?.agent?.id || "default";
/** @type {string | null} */
let lastCheckpointHistoryKey = null;
/** @type {Map<string | null, string>} agent session id -> a title set before that agent's first edit */
const pendingSessionTitles = new Map();

/** @type {AsyncLocalStorage<{ agent?: import("./presence.js").AgentSession, tool?: string, detail?: string, target?: string }>} */
const mcpContextStore = new AsyncLocalStorage();
const sseClients = new Set();
const editorClients = new Set(); // the SSE streams of editor tabs (not previews), which can measure layers
const fonts = new FontLibrary(path.join(DATA_DIR, "fonts"));
/** @type {Promise<void>} */
let diskQueue = Promise.resolve();
/** @type {Map<string, import("./types.js").ActivitySession[]>} projectId -> sessions, for projects that aren't open */
const sessionsCache = new Map();

/** @param {string} id */
const projectFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.json`);
};
// Before checkpoints moved to git they were stored here, snapshots included; read once to migrate.
/** @param {string} id */
const legacyCheckpointFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.checkpoints.json`);
};
/** @param {string} id */
const repoDir = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.git`);
};
// Git remote settings and token for a project. Kept outside the repo so they are never pushed.
/** @param {string} id */
const remoteFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.remote.json`);
};
const repos = new Map(); // projectId -> CheckpointRepo (one git job queue per repo)
/** @param {string} id @returns {CheckpointRepo} */
function repoOf(id) {
  if (!repos.has(id)) repos.set(id, new CheckpointRepo(repoDir(id), remoteFile(id)));
  return repos.get(id);
}
/** @param {string} id */
const sessionsFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.sessions.json`);
};
// Append-only edit log: one JSON line per history step ({ id, at, source, tool, target, label, nodeIds }), no patches.
// It answers "when did this layer change?" across restarts; undo/redo still only use the in-memory timeline.
/** @param {string} id */
const historyLogFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.history.jsonl`);
};
/** @param {string} id @returns {import("./types.js").ProjectMeta} */
const metaOf = (id) => {
  const m = workspace.projects.find((p) => p.id === id);
  if (!m) throw new HttpError(404, `Project "${id}" not found${didYouMean("project", id, workspace.projects)}`);
  return m;
};

/** @param {string} file @param {string | Buffer} text */
async function writeAtomic(file, text) {
  const tmp = `${file}.${process.pid}.${randomBytes(2).toString("hex")}.tmp`;
  await fs.writeFile(tmp, text, "utf8");
  await renameWithRetry(tmp, file);
}

// All disk writes are serialized so files are never written concurrently.
/** @param {() => Promise<unknown>} job @returns {Promise<void>} */
function queueDisk(job) {
  diskQueue = diskQueue.then(job).then(() => {}, (err) => console.error("[weft] write failed:", err.message));
  return diskQueue;
}

// Throttled writes: a burst of edits to the same file becomes one write. `getText` runs at flush time so the
// latest content is written; returning null skips the write. flushWrites() runs before anything reads these
// files back or switches project, and on shutdown.
const pendingWrites = new Map(); // key -> { file, getText }
/** @type {NodeJS.Timeout | null} */
let flushTimer = null;
/** @param {string} key @param {string} file @param {() => string | null} getText */
function scheduleWrite(key, file, getText) {
  pendingWrites.set(key, { file, getText });
  if (PERSIST_THROTTLE_MS <= 0) return flushWrites();
  if (!flushTimer) flushTimer = setTimeout(flushWrites, PERSIST_THROTTLE_MS);
  return diskQueue;
}
const pendingLogLines = new Map(); // projectId -> [jsonLine]
/** @param {string} id @param {Record<string, unknown>} entry */
function scheduleLogAppend(id, entry) {
  const line = JSON.stringify(entry);
  pendingLogLines.set(id, [...(pendingLogLines.get(id) || []), line]);
  if (PERSIST_THROTTLE_MS <= 0) return flushWrites();
  if (!flushTimer) flushTimer = setTimeout(flushWrites, PERSIST_THROTTLE_MS);
  return diskQueue;
}
function flushWrites() {
  clearTimeout(flushTimer ?? undefined);
  flushTimer = null;
  for (const [id, lines] of pendingLogLines) {
    queueDisk(() => fs.appendFile(historyLogFile(id), `${lines.join("\n")}\n`, "utf8"));
  }
  pendingLogLines.clear();
  const jobs = [...pendingWrites.values()];
  pendingWrites.clear();
  for (const { file, getText } of jobs) {
    const text = getText();
    if (text != null) queueDisk(() => writeAtomic(file, text));
  }
  return diskQueue;
}

const saveWorkspace = () => {
  const text = JSON.stringify(workspace, null, 2);
  return queueDisk(() => writeAtomic(WORKSPACE_FILE, text));
};
const saveSessions = (id = state.id, list = projectSessions) =>
  scheduleWrite(`sessions:${id}`, sessionsFile(id), () => JSON.stringify(list));

// A project's sessions: the open project's live list, or the cached / on-disk list of another project.
/** @param {string} id @returns {Promise<import("./types.js").ActivitySession[]>} */
async function sessionsOf(id) {
  if (id === state?.id) return projectSessions;
  return storedSessions(id);
}
/** @param {string} id @returns {Promise<import("./types.js").ActivitySession[]>} */
async function storedSessions(id) {
  if (!sessionsCache.has(id)) {
    /** @type {unknown} */
    const list = await readJsonSafe(sessionsFile(id), /** @type {unknown} */ ([]));
    sessionsCache.set(id, Array.isArray(list) ? list.filter((x) => x && x.id) : []);
  }
  return sessionsCache.get(id) || [];
}

/** @template T @param {string} file @param {T} fallback @returns {Promise<T>} */
async function readJsonSafe(file, fallback) {
  try {
    return JSON.parse(await fs.readFile(file, "utf8"));
  } catch {
    return fallback;
  }
}

const previewCache = new Map(); // id -> { key, data }

function layerCountOf(doc = state) {
  if (!doc) return 0;
  return Math.max(0, Object.keys(doc.nodes).length - doc.pages.length);
}

/** @param {import("./types.js").Doc} doc */
function projectSummary(doc) {
  const pages = doc.pages.length;
  const artboards = doc.pages.reduce((a, pid) => a + (doc.nodes[pid]?.children?.length || 0), 0);
  const layers = layerCountOf(doc);
  const bg = doc.nodes[doc.rootId]?.styles?.backgroundColor || "#eef2f6";
  return { pages, artboards, layers, bg };
}

/** @param {import("./types.js").Doc} doc */
function buildPreview(doc) {
  const page = doc.nodes[doc.rootId] || doc.nodes[doc.pages[0]];
  const bg = page?.styles?.backgroundColor || "#eef2f6";
  const sorted = [...(page?.children || [])].sort((a, b) => {
    const sa = doc.nodes[a]?.styles || {}, sb = doc.nodes[b]?.styles || {};
    const ya = Math.round((parseFloat(sa.top) || 0) / 300), yb = Math.round((parseFloat(sb.top) || 0) / 300);
    return ya !== yb ? ya - yb : (parseFloat(sa.left) || 0) - (parseFloat(sb.left) || 0);
  });
  /** @type {Record<string, import("./types.js").Layer>} */
  const nodes = {};
  /** @type {string[]} */
  const rootIds = [];
  let total = 0;
  /** @param {string} id @returns {void} */
  const copySub = (id) => {
    const n = doc.nodes[id];
    if (!n) return;
    nodes[id] = n;
    total += 1;
    for (const c of n.children) copySub(c);
  };
  /** @param {string} id @returns {number} */
  const countSub = (id) => 1 + (doc.nodes[id]?.children || []).reduce((a, c) => a + countSub(c), 0);
  for (const id of sorted) {
    if (rootIds.length >= 6) break;
    const sz = countSub(id);
    if (rootIds.length > 0 && total + sz > 600) continue;
    copySub(id);
    rootIds.push(id);
  }
  return { bg, rootIds, nodes, rootCss: doc.rootCss || emptyRootCss() };
}

/** @param {string} id */
async function projectPreview(id) {
  const meta = metaOf(id);
  const key = `${meta.updatedAt}:${meta.bg || ""}`;
  const cached = previewCache.get(id);
  if (cached?.key === key) return cached.data;
  const doc = state?.id === id ? state : await readProject(id);
  const data = buildPreview(doc);
  if (previewCache.size > 40) previewCache.delete(previewCache.keys().next().value);
  previewCache.set(id, { key, data });
  return data;
}

function persist({ touchUpdatedAt = true } = {}) {
  const id = state.id;
  const meta = workspace.projects.find((p) => p.id === id);
  if (meta) {
    if (touchUpdatedAt) {
      meta.updatedAt = new Date().toISOString();
      delete meta.placeholder; // edited: it's the user's project now
    }
    Object.assign(meta, projectSummary(state));
  }
  previewCache.delete(id);
  scheduleWrite(`project:${id}`, projectFile(id), () => (state?.id === id ? JSON.stringify(state) : null));
  const out = scheduleWrite("workspace", WORKSPACE_FILE, () => JSON.stringify(workspace, null, 2));
  sendEvent("projects", { projects: projectList() });
  return out;
}

function projectList() {
  const hasEditing = presenceList().length > 0;
  return [...workspace.projects]
    .sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)))
    .map((p) => ({
      ...p,
      accentColor: p.accentColor || PROJECT_COLORS[0],
      active: p.id === state?.id,
      agentEditing: p.id === state?.id && hasEditing,
    }));
}

async function loadWorkspace() {
  await fs.mkdir(PROJECTS_DIR, { recursive: true });
  try {
    workspace = JSON.parse(await fs.readFile(WORKSPACE_FILE, "utf8"));
  } catch {
    workspace = { activeProjectId: null, projects: [] };
    if (existsSync(LEGACY_FILE)) {
      // One-time migration of the original single-canvas file into a project.
      const id = newId();
      const doc = normalizeProject(JSON.parse(await fs.readFile(LEGACY_FILE, "utf8")), { id, name: "My canvas", warnings: [] });
      await writeAtomic(projectFile(id), JSON.stringify(doc));
      const now = new Date().toISOString();
      workspace.projects.push({ id, name: doc.name, accentColor: PROJECT_COLORS[0], createdAt: now, updatedAt: now, ...projectSummary(doc) });
      workspace.activeProjectId = id;
      await fs.rename(LEGACY_FILE, `${LEGACY_FILE}.migrated`);
    }
  }
  workspace.projects = workspace.projects.filter((p) => ID_RE.test(p.id) && existsSync(projectFile(p.id)));
  let backfilled = false;
  workspace.projects.forEach((p, idx) => {
    if (!p.accentColor) {
      p.accentColor = PROJECT_COLORS[idx % PROJECT_COLORS.length];
      backfilled = true;
    }
  });
  for (const p of workspace.projects) {
    if (p.artboards === undefined || p.pages === undefined || p.layers === undefined) {
      try {
        const doc = normalizeProject(JSON.parse(await fs.readFile(projectFile(p.id), "utf8")), { id: p.id, name: p.name, warnings: [] });
        Object.assign(p, projectSummary(doc));
        backfilled = true;
      } catch {}
    }
  }
  // Older versions created the startup "Untitled" project without the placeholder flag. Only the workspace's first
  // project can be that one (the New project dialog also suggests "Untitled", so the name alone proves nothing), and
  // only while it is still empty and has never been edited.
  const first = workspace.projects.reduce((/** @type {import("./types.js").ProjectMeta | null} */ a, p) => (!a || String(p.createdAt) < String(a.createdAt) ? p : a), null);
  if (first && !first.placeholder && !workspace.placeholderChecked && first.name === "Untitled" && first.createdAt === first.updatedAt && !first.layers && !first.artboards && first.pages === 1) {
    first.placeholder = true;
  }
  if (!workspace.placeholderChecked) {
    workspace.placeholderChecked = true; // one-time migration: projects created from now on carry the flag themselves
    backfilled = true;
  }
  if (backfilled) await saveWorkspace();
  if (!workspace.projects.length) {
    await createProject("Untitled", { open: false, placeholder: true });
  }
  // Open the last active project; if its file is unreadable, fall back to the next one instead of failing to boot.
  const active = workspace.projects.find((p) => p.id === workspace.activeProjectId);
  for (const p of /** @type {import("./types.js").ProjectMeta[]} */ ([...new Set([active, ...workspace.projects].filter(Boolean))])) {
    try {
      await openProject(p.id, "init");
      return;
    } catch (err) {
      console.error(`[weft] could not open project "${p.name}" (${p.id}): ${errorMessage(err)}`);
    }
  }
  await createProject("Untitled", { open: true, source: "init", placeholder: true });
}

/** @param {string} id @returns {Promise<import("./types.js").Doc>} */
async function readProject(id) {
  const meta = metaOf(id);
  if (state?.id === id) return structuredClone(state);
  await flushWrites();
  let raw;
  try {
    raw = JSON.parse(await fs.readFile(projectFile(id), "utf8"));
  } catch (err) {
    throw new HttpError(422, `Project "${meta.name}" could not be read (${/** @type {NodeJS.ErrnoException} */ (err).code === "ENOENT" ? "file missing" : "file is corrupt"})`);
  }
  return normalizeProject(raw, { id, name: meta.name, warnings: [] });
}

function docSnapshot(doc = state) {
  return structuredClone({
    version: doc.version,
    id: doc.id,
    name: doc.name,
    pages: doc.pages,
    rootId: doc.rootId,
    nodes: doc.nodes,
    rootCss: doc.rootCss || emptyRootCss(),
    icons: doc.icons || {},
    components: doc.components || {},
  });
}

function publicCheckpoints(list = projectCheckpoints) {
  return list.map(({ id, name, auto, kind, at, historyId, layerCount, commit }) => ({ id, name, auto, kind, at, historyId, layerCount, commit: commit || null }));
}

function historyPayload() {
  const entries = historyTimeline.map(({ patch: _p, ...rest }) => rest);
  return { entries, cursor: historyCursor, limit: HISTORY_LIMIT, checkpoints: publicCheckpoints(), remote: projectRemote };
}

function sendHistory() {
  sendEvent("history", historyPayload());
}

// Move checkpoints from the old JSON file (full snapshots) into the project's git repo, oldest first.
// Safe to re-run after a crash: checkpoints already in the repo are skipped. The old file is kept as *.migrated.
/** @param {string} id */
async function migrateLegacyCheckpoints(id) {
  const file = legacyCheckpointFile(id);
  if (!existsSync(file)) return;
  /** @type {any[]} */
  const legacy = await readJsonSafe(file, /** @type {any[]} */ ([]));
  const repo = repoOf(id);
  const have = new Set((await repo.list()).map((c) => c.id));
  for (const c of Array.isArray(legacy) ? legacy : []) {
    if (!c?.id || !c.snapshot || have.has(c.id)) continue;
    const { snapshot, ...cp } = c;
    await repo.commit({ ...cp, name: cleanName(cp.name, "Checkpoint"), kind: cp.kind || (cp.auto ? "auto" : "manual") }, snapshot);
  }
  await fs.rename(file, `${file}.migrated`);
}

// Keep the edit log bounded: on open, rewrite it with only the newest HISTORY_LOG_LIMIT lines.
/** @param {string} id */
function trimHistoryLog(id) {
  return queueDisk(async () => {
    let text;
    try { text = await fs.readFile(historyLogFile(id), "utf8"); } catch { return; }
    const lines = text.split("\n").filter(Boolean);
    if (lines.length > HISTORY_LOG_LIMIT) await writeAtomic(historyLogFile(id), `${lines.slice(-HISTORY_LOG_LIMIT).join("\n")}\n`);
  });
}

// Search the edit log (and anything not yet flushed) by layer id, time range and source; newest first.
/** @param {{ nodeId?: string, after?: string, before?: string, source?: string, limit?: number | string }} [query] */
async function searchHistory({ nodeId, after, before, source, limit } = {}) {
  await flushWrites();
  const afterMs = after ? Date.parse(after) : -Infinity;
  const beforeMs = before ? Date.parse(before) : Infinity;
  if (Number.isNaN(afterMs) || Number.isNaN(beforeMs)) throw new HttpError(400, "after / before must be ISO dates");
  if (source && source !== "mcp" && source !== "you") throw new HttpError(400, 'source must be "mcp" or "you"');
  const max = Math.max(1, Math.min(Number(limit) || 100, 1000));
  let text = "";
  try { text = await fs.readFile(historyLogFile(state.id), "utf8"); } catch {}
  const live = new Set(historyTimeline.map((e) => e.id));
  const out = [];
  const lines = text.split("\n");
  for (let i = lines.length - 1; i >= 0 && out.length < max; i--) {
    if (!lines[i]) continue;
    let e;
    try { e = JSON.parse(lines[i]); } catch { continue; }
    const t = Date.parse(e.at);
    if (!(t >= afterMs && t <= beforeMs)) continue;
    if (source && e.source !== source) continue;
    if (nodeId && !(e.nodeIds || []).includes(nodeId)) continue;
    out.push({ ...e, inUndoHistory: live.has(e.id) });
  }
  return { entries: out, count: out.length, limit: max };
}

/** @param {string} id */
async function loadProjectExtras(id) {
  trimHistoryLog(id);
  try {
    await migrateLegacyCheckpoints(id);
    projectCheckpoints = await repoOf(id).list();
  } catch (err) {
    console.error(`[weft] could not read checkpoints for ${id}: ${errorMessage(err)}`);
    projectCheckpoints = [];
  }
  projectRemote = await repoOf(id).publicRemote();
  projectSessions = await storedSessions(id);
  sessionsCache.delete(id);
}

/** @param {string} id @param {string} [source] @returns {Promise<import("./types.js").Doc>} */
async function openProject(id, source = "api") {
  metaOf(id);
  if (state?.id === id) return state;
  const doc = await readProject(id);
  if (state) {
    flushWrites();
    sessionsCache.set(state.id, projectSessions);
  }
  if (state && historyTimeline.length) {
    closedHistories.delete(state.id);
    closedHistories.set(state.id, { timeline: historyTimeline, cursor: historyCursor, fingerprint: historyFingerprint(state) });
    while (closedHistories.size > CLOSED_HISTORY_LIMIT) closedHistories.delete(/** @type {string} */ (closedHistories.keys().next().value));
  }
  const kept = closedHistories.get(id);
  closedHistories.delete(id);
  const resume = kept && kept.fingerprint === historyFingerprint(doc);
  state = doc;
  projectSessions = []; // until loadProjectExtras() reads this project's own sessions
  historyTimeline = resume ? kept.timeline : [];
  historyCursor = resume ? kept.cursor : -1;
  lastMcpWriteAt.clear();
  lastCheckpointHistoryKey = null;
  pendingSessionTitles.clear();
  await loadProjectExtras(id);
  presence.clear();
  agentCursors.clear();
  setUiSelection({ ids: [], at: 0 });
  workspace.activeProjectId = id;
  await saveWorkspace();
  broadcast(source);
  sendEvent("projects", { projects: projectList() });
  sendEvent("presence", presencePayload());
  sendEvent("comments", { comments: state.comments || [] });
  sendHistory();
  sendActivity();
  return state;
}

/**
 * @param {string} name
 * @param {{ auto?: boolean, kind?: string, doc?: import("./types.js").Doc, historyId?: string | null }} [opts]
 * @returns {import("./checkpoint-store.js").Checkpoint}
 */
function makeCheckpointEntry(name, { auto = false, kind = auto ? "auto" : "manual", doc = state, historyId = null } = {}) {
  return {
    id: newId(),
    name: cleanName(name, "Checkpoint"),
    auto: Boolean(auto),
    kind,
    at: new Date().toISOString(),
    historyId,
    layerCount: layerCountOf(doc),
    commit: null,
  };
}

// Commit a checkpoint to the project's repo in the background. The document is copied now, so later edits
// don't leak into it; restore waits for the commit (pendingCommits) if it hasn't landed yet.
const pendingCommits = new Map(); // checkpointId -> Promise<oid>
/** @param {string} projectId @param {import("./checkpoint-store.js").Checkpoint} cp @param {import("./types.js").Doc} doc */
function commitCheckpoint(projectId, cp, doc) {
  const job = repoOf(projectId).commit(cp, docSnapshot(doc))
    .then((oid) => {
      cp.commit = oid;
      autoPush(projectId);
      return oid;
    })
    .finally(() => pendingCommits.delete(cp.id));
  pendingCommits.set(cp.id, job);
  job.catch((err) => console.error(`[weft] checkpoint "${cp.name}" could not be saved: ${err.message}`));
  return job;
}

// The startup "Untitled" project exists only so the editor always has something open. It is a placeholder until it is
// edited or renamed; the first project the user creates replaces it, so it doesn't linger as an empty extra card.
/** @param {string} keepId @param {string} source */
async function dropPlaceholders(keepId, source) {
  for (const p of [...workspace.projects]) {
    if (p.placeholder && p.id !== keepId && workspace.projects.length > 1) await deleteProject(p.id, source);
  }
}

/** @param {unknown} name @param {{ open?: boolean, source?: string, placeholder?: boolean }} [opts] */
async function createProject(name, { open = true, source = "api", placeholder = false } = {}) {
  const id = newId();
  const doc = emptyProject(id, cleanName(name, "Untitled"));
  const now = new Date().toISOString();
  const initCp = makeCheckpointEntry("Project created", { auto: true, kind: "init", doc, historyId: null });
  await queueDisk(async () => {
    await writeAtomic(projectFile(id), JSON.stringify(doc));
    await writeAtomic(sessionsFile(id), JSON.stringify([]));
  });
  await commitCheckpoint(id, initCp, doc);
  sessionsCache.set(id, []);
  const accentColor = PROJECT_COLORS[workspace.projects.length % PROJECT_COLORS.length];
  workspace.projects.push({ id, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...(placeholder && { placeholder: true }), ...projectSummary(doc) });
  await saveWorkspace();
  if (open) await openProject(id, source);
  else sendEvent("projects", { projects: projectList() });
  if (!placeholder) await dropPlaceholders(id, source);
  return { id, name: doc.name };
}

/** @param {string} id @param {unknown} name @param {string} [source] */
async function renameProject(id, name, source = "api") {
  const meta = metaOf(id);
  meta.name = cleanName(name, meta.name);
  delete meta.placeholder;
  meta.updatedAt = new Date().toISOString();
  if (state.id === id) {
    state.name = meta.name;
    persist();
    broadcastPatch(source, []);
  } else {
    const doc = await readProject(id);
    doc.name = meta.name;
    await queueDisk(() => writeAtomic(projectFile(id), JSON.stringify(doc)));
    await saveWorkspace();
  }
  sendEvent("projects", { projects: projectList() });
  sendActivity();
  return { id, name: meta.name };
}

/** @param {string} id @param {unknown} [name] */
async function duplicateProject(id, name) {
  const doc = await readProject(id);
  const copyId = newId();
  doc.id = copyId;
  doc.name = cleanName(name, uniqueProjectName(`${metaOf(id).name} copy`));
  const now = new Date().toISOString();
  const initCp = makeCheckpointEntry("Project created", { auto: true, kind: "init", doc, historyId: null });
  await queueDisk(async () => {
    await writeAtomic(projectFile(copyId), JSON.stringify(doc));
    await writeAtomic(sessionsFile(copyId), JSON.stringify([]));
  });
  await commitCheckpoint(copyId, initCp, doc);
  sessionsCache.set(copyId, []);
  const accentColor = PROJECT_COLORS[workspace.projects.length % PROJECT_COLORS.length];
  workspace.projects.push({ id: copyId, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...projectSummary(doc) });
  await saveWorkspace();
  sendEvent("projects", { projects: projectList() });
  return { id: copyId, name: doc.name };
}

// "Main copy", then "Main copy 2", "Main copy 3", … so duplicates stay tell-apart in lists.
/** @param {string} base */
function uniqueProjectName(base) {
  const taken = new Set(workspace.projects.map((p) => p.name));
  if (!taken.has(base)) return base;
  let i = 2;
  while (taken.has(`${base} ${i}`)) i += 1;
  return `${base} ${i}`;
}

/** @param {string} id @param {string} [source] */
async function deleteProject(id, source = "api") {
  metaOf(id);
  if (workspace.projects.length === 1) throw new HttpError(400, "Cannot delete the only project");
  // Switch away first so there is never a moment without an open project (requests and timers read `state`).
  if (state.id === id) {
    // There is another project: the only one can't be deleted (checked above).
    const next = /** @type {import("./types.js").ProjectMeta} */ (projectList().find((p) => p.id !== id));
    await openProject(next.id, source);
  }
  workspace.projects = workspace.projects.filter((p) => p.id !== id);
  previewCache.delete(id);
  sessionsCache.delete(id);
  closedHistories.delete(id);
  for (const key of [`project:${id}`, `sessions:${id}`]) pendingWrites.delete(key);
  await queueDisk(async () => {
    await fs.rm(projectFile(id), { force: true });
    await repoOf(id).queue; // let in-flight git work finish before removing the repo
    await fs.rm(repoDir(id), { recursive: true, force: true });
    await fs.rm(legacyCheckpointFile(id), { force: true });
    await fs.rm(remoteFile(id), { force: true });
    await fs.rm(sessionsFile(id), { force: true });
    await fs.rm(historyLogFile(id), { force: true });
  });
  repos.delete(id);
  await saveWorkspace();
  sendEvent("projects", { projects: projectList() });
  sendActivity();
  return { deleted: id };
}

// ---------------------------------------------------------------------------
// Live sync, labelled undo history, checkpoints & activity sessions
// ---------------------------------------------------------------------------
/** @param {string} event @param {unknown} data */
function sendEvent(event, data) {
  const msg = `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
  for (const res of sseClients) res.write(msg);
}
// Full document: on connect and when another project opens. Edits send only what changed (broadcastPatch).
/** @param {string} source */
const broadcast = (source) => {
  lastSentRootCss = state.rootCss;
  lastSentComponents = state.components;
  sendEvent("state", { source, state });
};

// Send browsers the nodes that changed ({ id: node | null } for deleted), the page list, and the root CSS when
// it changed. A browser applies it only on top of `baseVersion`; one that missed a step reloads the full state.
/** @type {import("./types.js").RootCss | null} */
let lastSentRootCss = null;
/** @type {Record<string, import("./types.js").Component> | null} */
let lastSentComponents = null;
/** @param {string} source @param {Iterable<string>} ids @param {number} [baseVersion] */
function broadcastPatch(source, ids, baseVersion = state.version) {
  /** @type {Record<string, import("./types.js").Layer | null>} */
  const nodes = {};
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

function currentHistoryId() {
  return historyCursor >= 0 ? historyTimeline[historyCursor]?.id || null : null;
}

function currentStateKey() {
  return `${historyCursor}:${currentHistoryId() || "init"}:${state?.version || 0}`;
}

/** @param {string} name @param {{ auto?: boolean, kind?: string }} [opts] */
function createCheckpoint(name, { auto = false, kind = auto ? "auto" : "manual" } = {}) {
  const cp = makeCheckpointEntry(name, { auto, kind, doc: state, historyId: currentHistoryId() });
  projectCheckpoints.push(cp);
  lastCheckpointHistoryKey = currentStateKey();
  commitCheckpoint(state.id, cp, state).then(sendHistory, () => {});
  sendHistory();
  return cp;
}

/** @param {Doc} beforeState @returns {string | null} */
function ensureAgentStartCheckpoint(beforeState) {
  const now = Date.now();
  const last = lastMcpWriteAt.get(mcpAgentKey()) || 0;
  const isNewRun = last === 0 || (now - last >= SESSION_GAP_MS);
  if (!isNewRun) return null;
  const curKey = currentStateKey();
  if (lastCheckpointHistoryKey === curKey && projectCheckpoints.length) {
    return projectCheckpoints[projectCheckpoints.length - 1].id;
  }
  const hasInitAtZero =
    historyTimeline.length === 0 &&
    projectCheckpoints.length === 1 &&
    projectCheckpoints[0].kind === "init" &&
    projectCheckpoints[0].layerCount === layerCountOf(beforeState);
  if (hasInitAtZero) {
    lastCheckpointHistoryKey = curKey;
    return projectCheckpoints[0].id;
  }
  const cp = makeCheckpointEntry("Before agent run", {
    auto: true,
    kind: "agent-start",
    doc: beforeState,
    historyId: currentHistoryId(),
  });
  projectCheckpoints.push(cp);
  lastCheckpointHistoryKey = curKey;
  commitCheckpoint(state.id, cp, beforeState).catch(() => {});
  return cp.id;
}

// ---------------------------------------------------------------------------
// Edit tracking: undo stores only the layers an edit touched, not two copies of the whole document.
// While an edit runs, `state.nodes` is a proxy that copies each node the first time the edit reads or writes it.
// Afterwards those copies are compared with the live nodes; the ones that differ become the undo patch.
// ---------------------------------------------------------------------------
/**
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").Patch} Patch
 * @typedef {import("./types.js").HistoryEntry} HistoryEntry
 * Whose steps an agent's undo may take back.
 * @typedef {(e: HistoryEntry) => boolean} Mine
 * The document as seen when labelling a step (the live one, or a view of it before the step).
 * @typedef {{ pages: string[], rootId: string, nodes: Record<string, import("./types.js").Layer | undefined> }} DocView
 * How an edit is labelled in the undo history and activity feed.
 * @typedef {{ tool?: string, target?: string, label?: string, nodeIds?: string[], artboard?: string, entryExtra?: Record<string, unknown> }} EditMeta
 * An edit in progress: the original node map, the proxy that records which nodes it reads or writes, and their copies.
 * @typedef {{ raw: Record<string, import("./types.js").Layer>, proxy: Record<string, import("./types.js").Layer>,
 *   touched: Map<string, import("./types.js").Layer | null>, meta: import("./types.js").PatchMeta }} Tracking
 */

/** @param {Doc} doc @returns {import("./types.js").PatchMeta} */
const docMeta = (doc) => ({ pages: [...doc.pages], rootCss: structuredClone(doc.rootCss || emptyRootCss()), icons: structuredClone(doc.icons || {}), components: structuredClone(doc.components || {}) });
/** @param {unknown} a @param {unknown} b */
const sameJson = (a, b) => JSON.stringify(a) === JSON.stringify(b);

function beginTracking() {
  const raw = state.nodes;
  /** @type {Map<string, import("./types.js").Layer | null>} id -> copy of the node before the edit, or null if it didn't exist */
  const touched = new Map();
  /** @param {string | symbol} id */
  const remember = (id) => {
    if (typeof id === "string" && !touched.has(id)) touched.set(id, Object.hasOwn(raw, id) ? structuredClone(raw[id]) : null);
  };
  const proxy = new Proxy(raw, {
    get(t, k, r) {
      if (typeof k === "string" && Object.hasOwn(t, k)) remember(k);
      return Reflect.get(t, k, r);
    },
    set(t, k, v, r) { remember(k); return Reflect.set(t, k, v, r); },
    defineProperty(t, k, d) { remember(k); return Reflect.defineProperty(t, k, d); },
    deleteProperty(t, k) { remember(k); return Reflect.deleteProperty(t, k); },
  });
  state.nodes = proxy;
  return { raw, proxy, touched, meta: docMeta(state) };
}

// Undo an unfinished edit (it threw): put every touched node and the page list back.
/** @param {Tracking} tr */
function rollbackTracking(tr) {
  state.nodes = tr.raw; // even if the edit swapped in a new map, the original is intact apart from touched nodes
  for (const [id, prev] of tr.touched) {
    if (prev) state.nodes[id] = prev;
    else delete state.nodes[id];
  }
  state.pages = tr.meta.pages;
  state.rootCss = tr.meta.rootCss ?? emptyRootCss();
  state.icons = tr.meta.icons ?? {};
  state.components = tr.meta.components ?? {};
}

// Finish an edit: returns { before, after } with only the nodes that changed ({ id: node | null }) and the
// page list / root CSS when those changed.
/** @param {Tracking} tr @returns {Patch} */
function endTracking(tr) {
  const replaced = state.nodes !== tr.proxy;
  if (!replaced) state.nodes = tr.raw;
  /** @type {import("./types.js").PatchSide} */
  const before = { nodes: {} };
  /** @type {import("./types.js").PatchSide} */
  const after = { nodes: {} };
  const ids = replaced ? new Set([...Object.keys(tr.raw), ...Object.keys(state.nodes)]) : tr.touched.keys();
  for (const id of ids) {
    const prev = tr.touched.has(id) ? tr.touched.get(id) ?? null : (Object.hasOwn(tr.raw, id) ? tr.raw[id] : null);
    const cur = Object.hasOwn(state.nodes, id) ? state.nodes[id] : null;
    if (!prev && !cur) continue;
    if (prev && cur && sameJson(prev, cur)) continue;
    before.nodes[id] = prev;
    after.nodes[id] = cur ? structuredClone(cur) : null;
  }
  const meta = docMeta(state);
  if (!sameJson(tr.meta, meta)) {
    before.meta = tr.meta;
    after.meta = meta;
  }
  return { before, after };
}

// A read-only view of the document as it was before `patch`, for labels (which layer, which artboard).
/** @param {Patch} patch */
function beforeView(patch) {
  const nodes = new Proxy({}, {
    get: (_t, k) => (typeof k !== "string" ? undefined : Object.hasOwn(patch.before.nodes, k) ? patch.before.nodes[k] || undefined : state.nodes[k]),
  });
  return { pages: patch.before.meta?.pages || state.pages, rootId: state.rootId, nodes };
}

// Apply one side of a history patch to the live document.
/** @param {import("./types.js").PatchSide} side */
function applyPatchSide(side) {
  for (const [id, n] of Object.entries(side.nodes)) {
    if (n) state.nodes[id] = structuredClone(n);
    else delete state.nodes[id];
  }
  if (side.meta) {
    state.pages = [...side.meta.pages];
    state.rootCss = structuredClone(side.meta.rootCss ?? emptyRootCss());
    if (side.meta.icons !== undefined) state.icons = structuredClone(side.meta.icons);
    state.components = structuredClone(side.meta.components || {});
  }
  if (!state.pages.includes(state.rootId)) state.rootId = state.pages[0];
}

/** @param {string[]} nodeIds @param {DocView} [doc] @param {DocView | null} [prevDoc] @returns {string | null} */
function artboardNameForNodes(nodeIds, doc = state, prevDoc = null) {
  for (const id of nodeIds) {
    const src = doc.nodes[id] ? doc : (prevDoc?.nodes[id] ? prevDoc : null);
    if (!src) continue;
    let cur = src.nodes[id];
    if (!cur || src.pages.includes(cur.id)) continue;
    while (cur && cur.parentId && !src.pages.includes(cur.parentId)) {
      cur = src.nodes[cur.parentId];
    }
    if (cur && src.pages.includes(cur.parentId ?? "")) return cur.name;
  }
  const activePage = doc.nodes[doc.rootId];
  const firstBoard = activePage?.children?.[0];
  if (firstBoard && doc.nodes[firstBoard]) return doc.nodes[firstBoard].name;
  return activePage?.name || "Page 1";
}

/** @param {string[]} nodeIds @param {DocView} before @param {DocView} after @param {EditMeta | null} meta */
function targetSummary(nodeIds, before, after, meta) {
  if (meta?.target) return meta.target;
  const store = mcpContextStore.getStore();
  if (store?.target) return store.target;
  const nonPages = nodeIds.filter((id) => !after.pages.includes(id) && !before.pages.includes(id));
  const idsToUse = nonPages.length ? nonPages : nodeIds;
  // Filter to top-most roots in this edit when write_html/delete inserts a tree.
  const idSet = new Set(idsToUse);
  const topRoots = idsToUse.filter((id) => {
    const n = after.nodes[id] || before.nodes[id];
    return n && !idSet.has(n.parentId ?? "");
  });
  const roots = topRoots.length ? topRoots : idsToUse;
  if (roots.length === 1) {
    const n = after.nodes[roots[0]] || before.nodes[roots[0]];
    return cleanName(n?.name, "Layer").slice(0, 36);
  }
  if (roots.length > 1) return `${roots.length} layers`;
  const page = after.nodes[after.rootId] || before.nodes[before.rootId];
  return cleanName(page?.name, "Canvas").slice(0, 36);
}

/** @param {{ histSource: string, tool: string, artboard: string | null, checkpointId: string | null, at: string }} step */
function recordSessionActivity({ histSource, tool, artboard, checkpointId, at }) {
  const nowMs = Date.parse(at);
  const store = mcpContextStore.getStore();
  const agentName = histSource === "mcp" ? (store?.agent?.name || "Claude") : "You";
  const agentId = histSource === "mcp" ? (store?.agent?.id || null) : null;
  // The most recent session of this same author (you, or this agent session), so two agents working at the same
  // time each get their own session instead of one merged one that the last of them names.
  const last = [...projectSessions].reverse().find((x) => x.source === histSource && (x.agentId ?? null) === agentId);
  const canAppend =
    last &&
    !last.reverted &&
    last.projectId === state.id &&
    (nowMs - Date.parse(last.updatedAt)) < SESSION_GAP_MS;
  const pendingTitle = pendingSessionTitles.get(agentId) || null;

  if (canAppend) {
    last.updatedAt = at;
    last.editCount += 1;
    last.toolCounts[tool] = (last.toolCounts[tool] || 0) + 1;
    if (artboard) last.artboard = artboard;
    if (histSource === "mcp") {
      last.live = true;
      last.agentName = agentName;
      if (pendingTitle && !last.title) {
        last.title = pendingTitle;
        pendingSessionTitles.delete(agentId);
      }
    }
  } else {
    projectSessions.push({
      id: newId(),
      projectId: state.id,
      projectName: state.name,
      source: histSource,
      agentName,
      ...(agentId ? { agentId } : {}),
      title: histSource === "mcp" ? pendingTitle : null,
      artboard: artboard || "Page 1",
      startedAt: at,
      updatedAt: at,
      editCount: 1,
      toolCounts: { [tool]: 1 },
      checkpointId: checkpointId || null,
      live: histSource === "mcp",
      reverted: false,
    });
    if (histSource === "mcp") pendingSessionTitles.delete(agentId);
    if (projectSessions.length > 60) projectSessions.splice(0, projectSessions.length - 60);
  }
  saveSessions();
  sendActivity();
}

async function allActivitySessions() {
  const nameById = new Map(workspace.projects.map((p) => [p.id, p.name]));
  const colorById = new Map(workspace.projects.map((p) => [p.id, p.accentColor || PROJECT_COLORS[0]]));
  const now = Date.now();
  const all = [];
  for (const p of workspace.projects) {
    const list = await sessionsOf(p.id);
    for (const s of list) {
      if (!s || !s.id) continue;
      const isLive = Boolean(
        s.source === "mcp" &&
        s.live &&
        !s.reverted &&
        s.projectId === state?.id &&
        (presence.size > 0 || now - Date.parse(s.updatedAt) < SESSION_GAP_MS),
      );
      all.push({
        ...s,
        projectName: nameById.get(s.projectId) || s.projectName || "Project",
        accentColor: colorById.get(s.projectId) || PROJECT_COLORS[0],
        live: isLive,
      });
    }
  }
  all.sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)));
  return all.slice(0, 50);
}

function sendActivity() {
  allActivitySessions()
    .then((sessions) => sendEvent("activity", { sessions }))
    .catch(() => {});
}

// Every edit goes through here: snapshot for undo, apply, bump version, save, push to browsers.
// Inside batch() edits apply directly and the batch records a single undo step.
let batchDepth = 0;
let batchStartCheckpointId = null;

/** @template T @param {string} source @param {(s: Doc) => T} fn @param {EditMeta | null} [meta] @returns {T} */
function mutate(source, fn, meta = null) {
  if (batchDepth) return fn(state);
  const histSource = source === "mcp" ? "mcp" : "you";
  const startCpId = histSource === "mcp" ? ensureAgentStartCheckpoint(state) : null;
  const tr = beginTracking();
  let result;
  try {
    result = fn(state);
  } catch (err) {
    rollbackTracking(tr);
    throw err;
  }
  commit(source, endTracking(tr), meta, startCpId);
  return result;
}

/** @template T @param {string} source @param {() => T} fn @param {EditMeta | null} [meta] @returns {T} */
function batch(source, fn, meta = null) {
  if (batchDepth) return fn();
  const histSource = source === "mcp" ? "mcp" : "you";
  batchStartCheckpointId = histSource === "mcp" ? ensureAgentStartCheckpoint(state) : null;
  const tr = beginTracking();
  batchDepth += 1;
  let result;
  try {
    result = fn();
  } catch (err) {
    rollbackTracking(tr); // all-or-nothing
    throw err;
  } finally {
    batchDepth -= 1;
  }
  const cpId = batchStartCheckpointId;
  batchStartCheckpointId = null;
  commit(source, endTracking(tr), meta, cpId);
  return result;
}

/** @param {string} id @returns {string | null} */
function safePageOf(id) {
  let n = state?.nodes?.[id];
  while (n?.parentId && state.nodes[n.parentId]) n = state.nodes[n.parentId];
  return n && isPage(n.id) ? n.id : null;
}

/** @param {number} stepNum */
function syncCommentsWithState(stepNum) {
  const list = state?.comments;
  if (!list?.length) return false;
  let changed = false;
  for (const c of list) {
    const n = state.nodes[c.nodeId];
    if (n) {
      if (c.layerName !== n.name) { c.layerName = n.name; changed = true; }
      const pid = safePageOf(c.nodeId);
      if (pid && c.pageId !== pid) { c.pageId = pid; changed = true; }
      if (c.deletedInStep !== undefined) { delete c.deletedInStep; changed = true; }
    } else if (c.deletedInStep === undefined) {
      c.deletedInStep = Math.max(1, stepNum);
      changed = true;
    }
  }
  return changed;
}

/** @param {string} source @param {Patch} patch @param {EditMeta | null} [meta] @param {string | null} [startCpId] */
function commit(source, patch, meta = null, startCpId = null) {
  if (historyCursor < historyTimeline.length - 1) {
    historyTimeline.length = historyCursor + 1;
  }
  state.version += 1;
  const histSource = source === "mcp" ? "mcp" : "you";
  const store = histSource === "mcp" ? mcpContextStore.getStore() : null;
  const tool = meta?.tool || store?.tool || (histSource === "mcp" ? "mcp_edit" : "Edit");
  const before = beforeView(patch);
  const nodeIds = meta?.nodeIds?.length
    ? meta.nodeIds
    : Object.keys(patch.before.nodes).filter((id) => !state.pages.includes(id) && !before.pages.includes(id)).slice(0, 60);
  const target = targetSummary(nodeIds, before, state, meta);
  const label = meta?.label || `${tool} · ${target}`;
  const at = new Date().toISOString();
  /** @type {HistoryEntry} */
  const entry = {
    id: newId(),
    patch,
    source: histSource,
    ...(histSource === "mcp" ? { agentId: mcpContextStore.getStore()?.agent?.id || null, agentName: mcpContextStore.getStore()?.agent?.name || "Claude" } : {}),
    tool,
    target,
    label,
    nodeIds,
    ...(meta?.entryExtra || {}), // e.g. { kind: "agent-undo", revertOf } for a selective undo
    layerCount: layerCountOf(state),
    at,
  };
  historyTimeline.push(entry);
  if (historyTimeline.length > HISTORY_LIMIT) historyTimeline.shift();
  scheduleLogAppend(state.id, { id: entry.id, at, source: histSource, tool, target, label, nodeIds });
  historyCursor = historyTimeline.length - 1;
  const commentsChanged = syncCommentsWithState(historyCursor + 1);

  if (histSource === "mcp") lastMcpWriteAt.set(mcpAgentKey(), Date.now());
  const artboard = meta?.artboard || artboardNameForNodes(nodeIds, state, before);
  recordSessionActivity({ histSource, tool, artboard, checkpointId: startCpId, at });

  persist();
  broadcastPatch(source, Object.keys(patch.after.nodes), state.version - 1);
  sendHistory();
  if (commentsChanged) sendEvent("comments", { comments: state.comments });
}

// Walk the live document to history position `target` (-1 = before the first entry), one patch at a time.
// Returns the ids of every node the move touched.
/** @param {number} target @returns {Set<string>} */
function moveHistoryCursor(target) {
  /** @type {Set<string>} */
  const touched = new Set();
  /** @param {import("./types.js").PatchSide} side */
  const apply = (side) => {
    for (const id of Object.keys(side.nodes)) touched.add(id);
    applyPatchSide(side);
  };
  while (historyCursor > target) {
    apply(historyTimeline[historyCursor].patch.before);
    historyCursor -= 1;
  }
  while (historyCursor < target) {
    historyCursor += 1;
    apply(historyTimeline[historyCursor].patch.after);
  }
  state.version += 1;
  return touched;
}

/** @param {string} source @param {Iterable<string>} touched */
function afterHistoryMove(source, touched) {
  const commentsChanged = syncCommentsWithState(Math.max(1, historyCursor + 1));
  persist();
  broadcastPatch(source, touched, state.version - 1);
  sendHistory();
  if (commentsChanged) sendEvent("comments", { comments: state.comments });
}

/** @param {string} source @param {"undo" | "redo"} direction */
function stepHistory(source, direction) {
  if (direction === "undo") {
    if (historyCursor < 0) return false;
    afterHistoryMove(source, moveHistoryCursor(historyCursor - 1));
  } else {
    if (historyCursor >= historyTimeline.length - 1) return false;
    afterHistoryMove(source, moveHistoryCursor(historyCursor + 1));
  }
  return true;
}

// undo / redo for agents. They report which step moved, and refuse to move a step the user made unless asked:
// an agent undoing "its last change" must not silently throw away an edit the user made in between.
// undo / redo for agents, like per-user undo in multiplayer editors (and `git revert`): an agent only ever takes back
// its own steps, and never anyone else's work. When the agent's step is the latest edit overall it is a plain history
// step; when someone edited after it, only that step's own changes are reverted, field by field, and whatever others
// changed since is kept and reported (selective-revert.js). includeUserEdits / includeOtherAgentsEdits still let an
// agent move someone else's step at the top of the history when the user asks for that.
/** @param {"undo" | "redo"} direction @param {{ includeUserEdits?: boolean, includeOtherAgentsEdits?: boolean }} [opts] */
function agentHistoryStep(direction, { includeUserEdits = false, includeOtherAgentsEdits = false } = {}) {
  const me = mcpContextStore.getStore()?.agent?.id || null;
  // Steps recorded before agents were told apart (no agentId) count as this agent's.
  /** @param {HistoryEntry} e */
  const mine = (e) => e.source === "mcp" && (!e.agentId || !me || e.agentId === me);
  const key = direction === "undo" ? "undone" : "redone";
  const top = historyTimeline[direction === "undo" ? historyCursor : historyCursor + 1];
  if (top && !mine(top) && ((top.source !== "mcp" && includeUserEdits) || (top.source === "mcp" && includeOtherAgentsEdits))) {
    stepHistory("mcp", direction);
    return { [key]: true, mode: "history", step: stepInfo(top, mine) };
  }
  const res = direction === "undo" ? agentUndo(mine) : agentRedo(mine);
  pointCursorAt(res, direction);
  return res;
}

// After an agent's undo / redo, its cursor shows that, on the layers the step touched, instead of still showing the
// edit before it. When none of those layers exist any more (an undone creation), the cursor goes away.
/** @param {Record<string, any>} res @param {"undo" | "redo"} direction */
function pointCursorAt(res, direction) {
  if (!res?.[direction === "undo" ? "undone" : "redone"]) return;
  const entry = historyTimeline.find((e) => e.label === res.step?.label && e.at === res.step?.at);
  const ids = (entry?.nodeIds || []).filter((id) => state.nodes[id] && !isPage(id));
  if (ids.length) {
    touch(ids, direction, entry?.target);
  } else {
    const agentId = mcpContextStore.getStore()?.agent?.id;
    if (agentId && agentCursors.delete(agentId)) emitPresence(false);
  }
}

/** @param {HistoryEntry} e @param {Mine} mine */
const stepInfo = (e, mine) => {
  const by = e.source !== "mcp" ? "user" : mine(e) ? "agent" : "another agent";
  return { label: e.label, by, ...(by === "another agent" ? { agent: e.agentName } : {}), at: e.at };
};

/** @param {Mine} mine @returns {Record<string, any>} */
function agentUndo(mine) {
  let idx = -1;
  for (let i = historyCursor; i >= 0; i--) {
    const e = historyTimeline[i];
    if (mine(e) && !e.revertedBy && e.kind !== "agent-undo") { idx = i; break; }
  }
  if (idx === -1) return { undone: false, reason: "Nothing of yours to undo in the recent history" };
  const e = historyTimeline[idx];
  if (idx === historyCursor) {
    stepHistory("mcp", "undo");
    return { undone: true, mode: "history", step: stepInfo(e, mine) };
  }
  const res = selectiveRevert([e], { source: "mcp", tool: "undo", target: e.label, kind: "agent-undo", mine });
  e.revertedBy = res.entryId;
  return { undone: true, mode: "selective", step: stepInfo(e, mine), ...res.report };
}

/** @param {Mine} mine @returns {Record<string, any>} */
function agentRedo(mine) {
  const next = historyTimeline[historyCursor + 1];
  if (next && mine(next)) {
    stepHistory("mcp", "redo");
    return { redone: true, mode: "history", step: stepInfo(next, mine) };
  }
  // The latest selective undo of this agent that wasn't redone yet, unless the agent has edited since.
  let undoEntry = null;
  for (let i = historyCursor; i >= 0; i--) {
    const e = historyTimeline[i];
    if (!mine(e)) continue;
    if (e.kind === "agent-undo") { if (!e.redoneBy) { undoEntry = e; break; } continue; }
    if (e.kind === "agent-redo") continue;
    break;
  }
  if (!undoEntry) return { redone: false, reason: "Nothing of yours to redo" };
  const target = historyTimeline.find((x) => x.id === undoEntry.revertOf?.[0]);
  const res = selectiveRevert([undoEntry], { source: "mcp", tool: "redo", target: target?.label || undoEntry.target, kind: "agent-redo", mine });
  undoEntry.redoneBy = res.entryId;
  return { redone: true, mode: "selective", step: target ? stepInfo(target, mine) : { label: undoEntry.label }, ...res.report };
}

// Revert history entries' own changes as one new step. Throws (and records nothing) when nothing could be reverted.
/**
 * @param {HistoryEntry[]} entries
 * @param {{ source: string, tool: string, target: string, kind: string, mine?: Mine }} opts
 */
function selectiveRevert(entries, { source, tool, target, kind, mine = () => true }) {
  const label = `${tool} · ${target}`;
  const out = mutate(source, (s) => {
    const res = revertPatches(s, entries.map((e) => e.patch));
    if (!res.reverted.length) {
      const err = new HttpError(409, `Nothing was changed: everything ${entries.length === 1 ? `"${entries[0].label}"` : "those steps"} did has been edited since by someone else${describeSkipped(res, entries, mine)}`);
      err.details = { skipped: annotateSkipped(res.skipped, entries, mine) };
      throw err;
    }
    return res;
  }, { tool, target, label, entryExtra: { kind, revertOf: entries.map((e) => e.id) } });
  /** @type {Record<string, any>} */
  const report = {
    changed: out.reverted.length,
    ...(out.skipped.length ? { kept: annotateSkipped(out.skipped, entries, mine) } : {}),
    ...(out.metaSkipped.length ? { keptShared: out.metaSkipped } : {}),
  };
  if (report.kept || report.keptShared) report.note = "Some changes were kept because someone else edited them afterwards; see kept";
  return { entryId: historyTimeline[historyCursor].id, report };
}

// Who changed each skipped layer after the reverted steps (for the agent and the dashboard to act on).
/** @param {import("./selective-revert.js").Skipped[]} skipped @param {HistoryEntry[]} entries @param {Mine} mine */
function annotateSkipped(skipped, entries, mine) {
  const from = Math.min(...entries.map((e) => historyTimeline.indexOf(e)).filter((i) => i >= 0));
  return skipped.map((sk) => {
    const by = new Set();
    for (let i = from + 1; i <= historyCursor; i++) {
      const e = historyTimeline[i];
      if (!e || entries.includes(e) || mine(e)) continue;
      if (Object.hasOwn(e.patch.after.nodes, sk.id)) by.add(e.source === "mcp" ? e.agentName || "another agent" : "you");
    }
    return { layer: sk.name, id: sk.id, fields: sk.fields, ...(by.size ? { editedBy: [...by] } : {}) };
  });
}
/** @param {{ skipped: import("./selective-revert.js").Skipped[] }} out @param {HistoryEntry[]} entries @param {Mine} mine */
function describeSkipped(out, entries, mine) {
  const ann = annotateSkipped(out.skipped, entries, mine);
  return ann.length ? ` (${ann.slice(0, 3).map((k) => `${k.layer}${k.editedBy ? ` by ${k.editedBy.join(", ")}` : ""}`).join("; ")})` : "";
}

/** @param {string} source @param {number} targetIndex */
function jumpHistory(source, targetIndex) {
  if (!Number.isInteger(targetIndex) || targetIndex < -1 || targetIndex >= historyTimeline.length) {
    throw new HttpError(400, "Invalid history index");
  }
  if (targetIndex === historyCursor) return { cursor: historyCursor, moved: 0 };
  const moved = Math.abs(targetIndex - historyCursor);
  afterHistoryMove(source, moveHistoryCursor(targetIndex));
  return { cursor: historyCursor, moved };
}

/** @param {string} source */
function undoLastAgentRun(source) {
  let lastMcp = -1;
  for (let i = historyCursor; i >= 0; i--) {
    if (historyTimeline[i].source === "mcp") { lastMcp = i; break; }
  }
  if (lastMcp === -1) return { ok: false, undone: 0, cursor: historyCursor };
  // The latest agent's run only: stop where another agent session's steps begin.
  const runAgent = historyTimeline[lastMcp].agentId ?? null;
  let firstMcp = lastMcp;
  while (firstMcp > 0 && historyTimeline[firstMcp - 1].source === "mcp" && (historyTimeline[firstMcp - 1].agentId ?? null) === runAgent) firstMcp -= 1;
  const res = jumpHistory(source, firstMcp - 1);
  return { ok: true, undone: res.moved, cursor: res.cursor };
}

/** @param {string} id @param {string} [source] */
async function restoreCheckpointById(id, source = "api") {
  const cp = projectCheckpoints.find((c) => c.id === id);
  if (!cp) throw new HttpError(404, `Checkpoint "${id}" not found${didYouMean("checkpoint", id, projectCheckpoints)}`);
  const projectId = state.id;
  const oid = cp.commit || (await pendingCommits.get(cp.id));
  if (!oid) throw new HttpError(409, `Checkpoint "${cp.name}" was not saved and can't be restored`);
  const snap = await repoOf(projectId).read(oid);
  if (state.id !== projectId) throw new HttpError(409, "The open project changed while restoring; try again");
  mutate(source, (s) => {
    s.pages = snap.pages;
    s.rootId = snap.pages.includes(s.rootId) ? s.rootId : snap.rootId;
    s.nodes = snap.nodes;
    if (snap.rootCss) s.rootCss = snap.rootCss;
    s.icons = snap.icons || {};
    s.components = snap.components ? structuredClone(snap.components) : {};
    return cp;
  }, { tool: "Restore checkpoint", target: cp.name, label: `Restore checkpoint · ${cp.name}` });
  return { id: cp.id, name: cp.name };
}

// ---------------------------------------------------------------------------
// Git remote: push/pull a project's checkpoint repo to GitHub, GitLab, Bitbucket, Gitea, … over HTTPS
// ---------------------------------------------------------------------------
/** @param {string} projectId */
async function refreshRemote(projectId) {
  if (state?.id !== projectId) return;
  projectRemote = await repoOf(projectId).publicRemote();
  sendHistory();
}

const gitApi = {
  status: async () => ({ ...(await repoOf(state.id).publicRemote()), branch: "main", checkpoints: projectCheckpoints.length }),
  connect: async (/** @type {{ url?: string, token?: string, username?: string, autoPush?: boolean }} */ body = {}) => {
    const id = state.id;
    const out = await repoOf(id).setRemote({ url: body.url, token: body.token, username: body.username, autoPush: body.autoPush });
    await refreshRemote(id);
    return out;
  },
  disconnect: async () => {
    const id = state.id;
    const out = await repoOf(id).clearRemote();
    await refreshRemote(id);
    return out;
  },
  push: async () => {
    const id = state.id;
    try {
      return await repoOf(id).push();
    } finally {
      await refreshRemote(id);
    }
  },
  // Pull brings in checkpoints only; the open document stays as it is until one is restored.
  pull: async () => {
    const id = state.id;
    try {
      const repo = repoOf(id);
      const res = await repo.pull();
      const before = new Set(projectCheckpoints.map((c) => c.id));
      const list = await repo.list();
      if (state.id === id) projectCheckpoints = list;
      return { ...res, added: list.filter((c) => !before.has(c.id)).map(({ id: cid, name, at }) => ({ id: cid, name, at })) };
    } finally {
      await refreshRemote(id);
    }
  },
};

// After a checkpoint commit: push in the background when the project's remote asks for it.
/** @param {string} projectId */
async function autoPush(projectId) {
  const repo = repoOf(projectId);
  const cfg = await repo.readRemote();
  if (!cfg?.autoPush || !cfg.token) return;
  try {
    await repo.push();
  } catch (err) {
    console.error(`[weft] auto-push failed: ${errorMessage(err)}`);
  }
  await refreshRemote(projectId).catch(() => {});
}

// Agent presence, cursors and identities live in presence.js; it reads the open document and agent context through these.
setupPresence({
  getState: () => state, isPage: (id) => isPage(id), agentContext: () => mcpContextStore.getStore(), projectList,
  getProjectSessions: () => projectSessions, saveSessions, sendActivity, sendEvent,
});

// ---------------------------------------------------------------------------
// Pages
// ---------------------------------------------------------------------------
/** @param {string | null | undefined} id @returns {boolean} */
const isPage = (id) => state.pages.includes(id ?? "");

/** @param {string} id */
function getPage(id) {
  if (!isPage(id)) {
    const hint = didYouMean("page", id, state.pages.map((pid) => state.nodes[pid]));
    const notPage = !hint && state.nodes[id] ? ` (that's a layer, not a page; its page is ${pageOf(id)})` : "";
    throw new HttpError(404, `Page "${id}" not found${hint || notPage}`);
  }
  return state.nodes[id];
}

/** @param {string} id @returns {string} */
function pageOf(id) {
  let n = getNode(id);
  while (n.parentId) {
    if (!state.nodes[n.parentId]) throw new HttpError(404, `Parent "${n.parentId}" not found`);
    n = state.nodes[n.parentId];
  }
  return n.id;
}

/** @param {unknown} name @param {string} [source] */
function createPage(name, source = "api") {
  const nextName = cleanName(name, `Page ${state.pages.length + 1}`);
  return mutate(source, (s) => {
    const page = emptyPage(nextName);
    s.nodes[page.id] = page;
    s.pages.push(page.id);
    s.rootId = page.id;
    return page;
  }, { tool: source === "mcp" ? "create_page" : "New page", target: nextName });
}

/** @param {string} id @param {string} [source] */
function switchPage(id, source = "api") {
  getPage(id);
  if (state.rootId !== id) {
    state.rootId = id;
    setUiSelection({ ids: [], at: 0 });
    persist({ touchUpdatedAt: false });
    broadcastPatch(source, []);
  }
  return state.nodes[id];
}

/** @param {string} id @param {{ name?: unknown, index?: number }} change @param {string} [source] */
function updatePage(id, { name, index }, source = "api") {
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

/** @param {string} id @param {string} [source] */
function deletePage(id, source = "api") {
  const page = getPage(id);
  if (state.pages.length === 1) throw new HttpError(400, "A project needs at least one page");
  return mutate(source, (s) => {
    /** @param {string} nid @returns {void} */
    const drop = (nid) => {
      for (const c of s.nodes[nid].children) drop(c);
      for (const cm of s.comments || []) {
        if (cm.nodeId === nid) {
          if (!cm.layerName) cm.layerName = s.nodes[nid].name;
          if (!cm.pageId) cm.pageId = id;
        }
      }
      delete s.nodes[nid];
    };
    drop(id);
    s.pages = s.pages.filter((p) => p !== id);
    if (s.rootId === id) s.rootId = s.pages[0];
    return { deleted: id };
  }, { tool: source === "mcp" ? "delete_page" : "Delete page", target: page.name });
}

// ---------------------------------------------------------------------------
// Nodes
// ---------------------------------------------------------------------------
/** @param {unknown} id @returns {import("./types.js").Layer} */
function getNode(id) {
  const n = state.nodes[String(id)];
  if (!n) {
    const hint = state ? didYouMean("layer", id, Object.values(state.nodes).filter((x) => !state.pages.includes(x.id))) : "";
    throw new HttpError(404, `Node "${id}" not found in the open project "${state?.name}"${hint || " (it was deleted, or it belongs to another project)"}`);
  }
  return n;
}

/** @param {string} ancestorId @param {string} id */
function isAncestor(ancestorId, id) {
  for (let cur = state.nodes[id]; cur; cur = state.nodes[cur.parentId ?? ""]) if (cur.id === ancestorId) return true;
  return false;
}

// Which layers can hold which, so agents and API clients can't put content where it silently won't render:
// HTML inside SVG, SVG shapes outside an <svg>/<g>, children of <img>/<hr>/<br> or of a shape, artboards inside
// layers. (The UI's drag rules are a little stricter still, e.g. no <svg> nested in an <svg>, which does render.)
// Returns why `childTag` can't go in `parent`, or null when it can.
/** @param {{ id: string, tag: string } | import("./types.js").Layer | undefined} parent @param {string} childTag @param {{ artboard?: boolean }} [opts] @returns {string | null} */
function nestError(parent, childTag, { artboard = false } = {}) {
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
/** @param {{ id: string, tag: string } | import("./types.js").Layer} parent @param {string} childTag @param {{ artboard?: boolean }} [opts] */
function assertCanNest(parent, childTag, opts) {
  const why = nestError(parent, childTag, opts);
  if (why) throw new HttpError(400, why);
}

/** @param {import("./types.js").Layer} parent @param {string} id @param {number} [index] */
function insertChild(parent, id, index) {
  const i = typeof index === "number" && Number.isInteger(index) ? Math.max(0, Math.min(index, parent.children.length)) : parent.children.length;
  parent.children.splice(i, 0, id);
}

const ARTBOARD_DEFAULTS = { position: "absolute", left: "0px", top: "0px", width: "390px", height: "844px", backgroundColor: "#ffffff", overflow: "hidden" };

/** @param {Record<string, any>} input @param {string} [source] @param {EditMeta | null} [meta] @returns {import("./types.js").Layer} */
function createNode(input, source = "api", meta = null) {
  const parent = getNode(input.parentId || state.rootId);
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
    s.nodes[id] = { id, name: nodeName, tag, parentId: parent.id, children: [], text: holdsNoText(tag) ? "" : text, styles, attrs };
    if (classes.length) s.nodes[id].classes = classes;
    insertChild(s.nodes[parent.id], id, input.index);
    return s.nodes[id];
  }, meta || { tool: source === "mcp" ? "create_node" : toolFallback, target: nodeName });
}

/** @param {string} id @param {Record<string, any>} patch @param {string} [source] @param {(EditMeta & { skipOverrideTracking?: boolean }) | null} [meta] @returns {import("./types.js").Layer} */
function updateNode(id, patch, source = "api", meta = null) {
  const node = getNode(id);
  const next = {};
  if (patch.name !== undefined) next.name = cleanName(patch.name, node.name);
  if (patch.tag !== undefined) {
    next.tag = cleanTag(patch.tag);
    // img/hr/br can't hold children, and HTML and SVG children don't render inside each other.
    if (node.children.length && next.tag !== node.tag) {
      if (VOID_TAGS.has(next.tag)) throw new HttpError(400, `<${next.tag}> can't contain child layers; move or delete them first`);
      const toSvg = SVG_TAGS.has(next.tag), wasSvg = SVG_TAGS.has(node.tag);
      if (toSvg !== wasSvg) throw new HttpError(400, `Can't switch between HTML and SVG tags while the layer has children`);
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
    const target = getNode(patch.parentId ?? node.parentId);
    if (isAncestor(id, target.id)) throw new HttpError(400, "Cannot move a node inside itself");
    if (target.id !== node.parentId) assertCanNest(target, next.tag ?? node.tag, { artboard: isPage(node.parentId) });
  }
  // A new tag must still fit where the layer already sits (e.g. a <circle> inside an <svg> can't become a <div>).
  if (next.tag && next.tag !== node.tag && !(moving && (patch.parentId ?? node.parentId) !== node.parentId)) {
    assertCanNest(getNode(node.parentId), next.tag);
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
      for (const item of Object.values(s.nodes)) {
        if (item.id === rootId || item.componentRootId === rootId) {
          delete item.componentId; delete item.componentRootId; delete item.componentKey; delete item.componentOverrides;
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
      const oldParent = s.nodes[/** @type {string} */ (n.parentId)];
      oldParent.children = oldParent.children.filter((c) => c !== id);
      const wasArtboard = isPage(n.parentId);
      n.parentId = patch.parentId ?? n.parentId;
      const parentId = /** @type {string} */ (n.parentId);
      // Moved out of its component instance: it's no longer part of it, so detach it (and what it holds from that
      // instance). Otherwise the next update_component would treat it as a stray part of the instance and remove it.
      if (n.componentRootId && n.componentRootId !== id) {
        let inside = false;
        for (let p = s.nodes[parentId]; p; p = s.nodes[p.parentId ?? ""]) if (p.id === n.componentRootId) { inside = true; break; }
        if (!inside) {
          const root = n.componentRootId;
          /** @param {string} nid @returns {void} */
          const detach = (nid) => {
            const x = s.nodes[nid];
            if (!x || x.componentRootId !== root) return;
            delete x.componentId; delete x.componentKey; delete x.componentRootId; delete x.componentOverrides;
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
  /** @type {import("./types.js").Layer[]} */
  const out = [];
  /** @param {string} id @returns {void} */
  const walk = (id) => {
    const n = state.nodes[id];
    if (!n) return;
    out.push(n);
    for (const c of n.children) walk(c);
  };
  for (const pid of state.pages) walk(pid);
  return out;
}

/**
 * @param {{ artboardIds?: string[], pageId?: string, query?: string, tag?: string, hasClass?: string, classes?: string[], addClasses?: string[],
 *   removeClasses?: string[], styles?: Record<string, any>, replaceStyles?: boolean, attrs?: Record<string, any> }} [match]
 * @param {string} [source]
 */
function updateNodesMatching({ artboardIds, pageId, query, tag, hasClass, classes, addClasses, removeClasses, styles, replaceStyles, attrs } = {}, source = "mcp") {
  const filterArtboards = artboardIds?.length ? new Set(artboardIds.map((aid) => getNode(aid).id)) : null;
  if (pageId) getPage(pageId);
  const hasFilter = Boolean(filterArtboards || pageId || (typeof query === "string" && query.trim()) || tag || hasClass);
  if (!hasFilter) throw new HttpError(400, "Provide at least one filter (artboardIds, pageId, query, tag, or hasClass)");
  const tagFilter = tag ? cleanTag(tag) : null;
  const classFilter = hasClass ? cleanClassList([String(hasClass).replace(/^\./, "")])[0] : null;
  const q = typeof query === "string" ? query.trim().toLowerCase() : "";
  const hasPatch = classes !== undefined || addClasses !== undefined || removeClasses !== undefined || styles !== undefined || attrs !== undefined;
  if (!hasPatch) throw new HttpError(400, "Provide at least one change (classes, addClasses, removeClasses, styles, or attrs)");
  const patch = {};
  if (classes !== undefined) patch.classes = classes;
  if (addClasses !== undefined) patch.addClasses = addClasses;
  if (removeClasses !== undefined) patch.removeClasses = removeClasses;
  if (styles !== undefined) patch.styles = styles;
  if (replaceStyles !== undefined) patch.replaceStyles = replaceStyles;
  if (attrs !== undefined) patch.attrs = attrs;

  /** @type {string[]} */
  const matched = [];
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
  batch(source, () => matched.map((id) => updateNode(id, patch, source).id), {
    tool: source === "mcp" ? "update_nodes_matching" : "Batch edit",
    target: targetName,
    nodeIds: matched,
  });
  return { matched: matched.length, updated: matched.length, nodeIds: matched };
}

/** @param {string} id @param {string} [source] */
function deleteNode(id, source = "api") {
  if (isPage(id)) throw new HttpError(400, "Use delete_page to remove a page");
  const node = getNode(id);
  const parentId = /** @type {string} */ (node.parentId); // not a page (checked above), so it has a parent
  return mutate(source, (s) => {
    /** @type {string[]} */
    const removed = [];
    const pid = pageOf(id);
    /** @param {string} nid @returns {void} */
    const drop = (nid) => {
      for (const c of s.nodes[nid].children) drop(c);
      for (const cm of s.comments || []) {
        if (cm.nodeId === nid) {
          if (!cm.layerName) cm.layerName = s.nodes[nid].name;
          if (!cm.pageId) cm.pageId = pid;
        }
      }
      removed.push(nid);
      delete s.nodes[nid];
    };
    s.nodes[parentId].children = s.nodes[parentId].children.filter((c) => c !== id);
    drop(id);
    return { deleted: removed };
  }, source === "mcp" ? null : { tool: "Delete", target: node.name, nodeIds: [id] });
}

/** @param {string} id @param {string} [source] @returns {import("./types.js").Layer} */
function duplicateNode(id, source = "api") {
  if (isPage(id)) throw new HttpError(400, "Pages cannot be duplicated");
  const node = getNode(id);
  const parentId = /** @type {string} */ (node.parentId); // not a page (checked above), so it has a parent
  return mutate(source, (s) => {
    // Every component instance root inside the copied subtree (not only the duplicated node itself) gets a new id, and
    // its layers must point at that copy: otherwise update_component sees them as strays and rebuilds them, dropping
    // their overrides. Roots are always visited before their layers, so the map is filled in time.
    /** @type {Map<string, string>} */
    const newRootOf = new Map();
    /** @param {string} srcId @param {string} parentId @returns {string} */
    const copy = (srcId, parentId) => {
      const src = s.nodes[srcId];
      const nid = newId();
      const cloned = { ...structuredClone(src), id: nid, parentId, children: [] };
      if (src.componentId && !src.componentRootId) newRootOf.set(srcId, nid);
      if (cloned.componentRootId && newRootOf.has(cloned.componentRootId)) cloned.componentRootId = newRootOf.get(cloned.componentRootId);
      // A copy of a layer from inside an instance (whose instance root isn't being copied) would claim the same slot
      // as the original, and the next update_component would keep one and delete the other. It becomes a plain layer.
      else if (cloned.componentRootId) {
        delete cloned.componentId; delete cloned.componentKey; delete cloned.componentRootId; delete cloned.componentOverrides;
      }
      s.nodes[nid] = cloned;
      s.nodes[nid].children = src.children.map((c) => copy(c, nid));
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

/** @param {string} id @returns {string} */
function artboardOf(id) {
  let n = getNode(id);
  if (isPage(n.id)) throw new HttpError(400, "A page is not inside an artboard");
  while (!isPage(n.parentId)) {
    const parent = n.parentId ? state.nodes[n.parentId] : undefined;
    if (!parent) throw new HttpError(404, `Parent "${n.parentId}" not found`);
    n = parent;
  }
  return n.id;
}

/** @param {string} id @returns {{ width: number, height: number }} */
function artboardSize(id) {
  const st = state.nodes[id].styles;
  const w = parseFloat(st.width), h = parseFloat(st.height);
  return { width: /px$/.test(st.width || "") && w > 0 ? w : 1280, height: /px$/.test(st.height || "") && h > 0 ? h : 900 };
}

/** @param {Record<string, string>} st */
function artboardRect(st) {
  const x = parseFloat(st.left) || 0, y = parseFloat(st.top) || 0;
  return { x, y, w: parseFloat(st.width) || 390, h: parseFloat(st.height) || 844 };
}

// Does `board` (styles of an artboard not yet on the page) overlap any artboard on the page other than `ignoreId`?
/** @param {string} pageId @param {{ id?: string, styles: Record<string, string> }} board @param {string} [ignoreId] */
function artboardOverlaps(pageId, board, ignoreId) {
  const r = artboardRect(board.styles);
  return state.nodes[pageId].children.some((cid) => {
    if (cid === ignoreId || cid === board.id) return false;
    const o = artboardRect(state.nodes[cid].styles);
    return r.x < o.x + o.w && o.x < r.x + r.w && r.y < o.y + o.h && o.y < r.y + r.h;
  });
}

// Next free spot for a new artboard on a page: right of the existing ones on the top row.
function nextArtboardPosition(pageId = state.rootId) {
  const boards = state.nodes[pageId].children.map((id) => state.nodes[id].styles);
  if (!boards.length) return { x: 0, y: 0 };
  const top = Math.min(...boards.map((st) => parseFloat(st.top) || 0));
  const right = Math.max(...boards.map((st) => (parseFloat(st.left) || 0) + (parseFloat(st.width) || 390)));
  return { x: Math.round(right + 80), y: Math.round(top) };
}

const MAX_ARTBOARD_SIZE = 100_000;
// A numeric or px artboard size must be positive and sane: a negative one makes artboards overlap, and a huge one
// pushes every later artboard far off to the right. Keywords and other units ("fit-content", "100%") pass through.
/** @param {string} label @param {unknown} v */
function checkArtboardSize(label, v) {
  const px = typeof v === "number" ? v : /^\s*-?\d*\.?\d+(px)?\s*$/.test(String(v)) ? parseFloat(String(v)) : null;
  if (px !== null && !(px > 0 && px <= MAX_ARTBOARD_SIZE)) throw new HttpError(400, `Artboard ${label} must be between 1 and ${MAX_ARTBOARD_SIZE}px (got ${JSON.stringify(v)})`);
}

/** @param {{ name?: string, width?: number | string, height?: number | string, x?: number, y?: number, styles?: Record<string, any>, pageId?: string }} opts @param {string} [source] */
function createArtboard({ name = "Frame", width = 390, height = 844, x, y, styles = {}, pageId }, source = "mcp") {
  checkArtboardSize("width", width);
  checkArtboardSize("height", height);
  const trimmedPage = typeof pageId === "string" ? pageId.trim() : "";
  const page = trimmedPage ? getPage(trimmedPage).id : state.rootId;
  const pos = x === undefined || y === undefined ? nextArtboardPosition(page) : { x, y };
  return createNode(
    { parentId: page, tag: "div", name, styles: { ...styles, width, height, left: x ?? pos.x, top: y ?? pos.y } },
    source,
    { tool: source === "mcp" ? "create_artboard" : "Draw Frame", target: cleanName(name, "Frame"), artboard: cleanName(name, "Frame") },
  );
}

// Root CSS, design tokens and the icon registry live in design-system.js; they read and edit the open project through these.
setupDesignSystem({
  getState: () => state, mutate: (source, fn, meta) => mutate(source, fn, meta), flushWrites: () => flushWrites(),
  readProject: (id) => readProject(id),
});

// Insert a parsed HTML spec tree (lenient: bad tags/styles/attrs are dropped with warnings). Call inside mutate/batch.
/** @param {import("./types.js").LayerSpec} spec @param {string} parentId @param {number | undefined} index @param {string[]} warnings @returns {string} */
function addSubtree(spec, parentId, index, warnings) {
  if (spec.component) {
    const comp = state.components?.[spec.component];
    if (comp) {
      const overrides = extractComponentOverridesFromSpec(spec);
      const rootName = spec.name && spec.name !== "Frame" ? spec.name : undefined;
      return components.instantiateIntoState(comp, parentId, index, overrides, rootName, warnings).rootId;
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
  if (isPage(parent.id)) {
    const pos = nextArtboardPosition(parent.id);
    styles = { left: `${pos.x}px`, top: `${pos.y}px`, width: "390px", height: "fit-content", backgroundColor: "#ffffff", overflow: "hidden", ...styles, position: "absolute" };
  }
  const attrs = lenientMerge((b, p) => mergeAttrs(b, p, tag), spec.attrs, warnings, label);
  const id = newId();
  const noText = holdsNoText(tag);
  const text = cleanText(spec.text);
  if (noText && text.trim()) warnings.push(`${label}: <${tag}> can't hold text; dropped "${text.length > 40 ? `${text.slice(0, 37)}…` : text}"`);
  state.nodes[id] = { id, name: label, tag, parentId: parent.id, children: [], text: noText ? "" : text, styles, attrs };
  if (spec.slot && SLOT_NAME_RE.test(spec.slot)) state.nodes[id].slot = spec.slot; // kept for create_component({ nodeId })
  /** @type {string[]} */
  let classes = [];
  for (const c of spec.classes || []) {
    try { classes = cleanClassList([...classes, c]); } catch (err) { warnings.push(`${label}: ${errorMessage(err)}`); }
  }
  const defined = new Set(definedRootClasses(state.rootCss));
  const missing = classes.filter((c) => !defined.has(c));
  if (missing.length) warnings.push(`${label}: ${missing.map((c) => `.${c}`).join(", ")} ${missing.length === 1 ? "isn't" : "aren't"} in the root CSS; add ${missing.length === 1 ? "it" : "them"} with update_root_css first. Dropped`);
  classes = classes.filter((c) => !missing.includes(c));
  if (classes.length) state.nodes[id].classes = classes;
  insertChild(state.nodes[parent.id], id, index);
  for (const child of spec.children || []) {
    // Lenient like the rest of write_html: a nested element that couldn't render where it was written is skipped
    // (with its subtree) and reported, instead of failing the whole call or leaving an invisible layer.
    const why = nestError(state.nodes[id], specTag(child));
    if (why) { warnings.push(`${cleanName(child.name, child.tag)}: ${why}; skipped`); continue; }
    addSubtree(child, id, undefined, warnings);
  }
  return id;
}

// The tag addSubtree will actually use for a spec (unknown tags become div).
/** @param {import("./types.js").LayerSpec} spec */
function specTag(spec) {
  try { return cleanTag(spec.tag); } catch { return "div"; }
}

/** @param {{ html: string, parentId?: string, targetNodeId?: string, mode?: string, index?: number, lint?: boolean }} args @param {string} [source] */
function writeHtml({ html, parentId, targetNodeId, mode = "insert-children", index, lint = true }, source = "mcp") {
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
    parent = /** @type {string} */ (target.parentId); // not a page (checked above)
    at = state.nodes[parent].children.indexOf(target.id);
    if (isPage(parent)) for (const sp of specs) sp.styles = { left: target.styles.left, top: target.styles.top, ...sp.styles };
  }
  const parentNode = getNode(parent);
  // The top-level elements are what the caller asked for, so a misplaced one fails the call with a clear reason.
  for (const sp of specs) assertCanNest(parentNode, specTag(sp));
  const firstLabel = cleanName(specs[0].name, specs[0].tag);
  const targetLabel = mode === "replace"
    ? (specs.length === 1 ? firstLabel : replaceTargetName)
    : (specs.length === 1 ? firstLabel : (isPage(parent) ? `${specs.length} artboards` : parentNode.name));
  const created = batch(source, () => {
    if (mode === "replace" && targetNodeId) deleteNode(targetNodeId, source);
    return specs.map((sp, i) => addSubtree(sp, parent, at === undefined ? undefined : at + i, warnings));
  }, { tool: "write_html", target: targetLabel ?? undefined });
  /** @param {string} id @returns {number} */
  const countAll = (id) => 1 + state.nodes[id].children.reduce((a, c) => a + countAll(c), 0);
  /** @param {string} id @returns {string[]} */
  const subtree = (id) => [id, ...state.nodes[id].children.flatMap(subtree)];
  warnings.push(...rootCssHints(created.flatMap(subtree), state, { lint }));
  return {
    created: created.map((id) => ({ id, name: state.nodes[id].name, tag: state.nodes[id].tag })),
    layers: created.reduce((a, id) => a + countAll(id), 0),
    parentId: parent,
    warnings,
  };
}

// Comments live in comments.js; they read the open document and undo history, and save and broadcast through these.
setupComments({
  getState: () => state, getHistory: () => ({ timeline: historyTimeline, cursor: historyCursor }),
  getNode, isPage, pageOf, persist, sendEvent,
});

// Export (HTML, JSX, project .zip) lives in export.js; it reads the open document, fonts and other projects through these.
setupExport({ getState: () => state, getFonts: () => fonts, publicUrl: PUBLIC_URL, readProject });

// Compact indented outline: cheap for agents to read.
// Indented outline for agents. Bounded so a big page can't flood the context: long sibling runs are cut after
// `maxChildren` (with a pointer to get_children), and the whole outline stops after `maxLines`.
/** @param {string} [nodeId] @param {number} [depth] @param {{ maxLines?: number, maxChildren?: number }} [opts] */
function outline(nodeId = state.rootId, depth = 4, { maxLines = 400, maxChildren = 40 } = {}) {
  const lines = [];
  let cut = false;
  /** @param {string} id @param {number} lvl @returns {void} */
  const walk = (id, lvl) => {
    if (lines.length >= maxLines) { cut = true; return; }
    const n = state.nodes[id];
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
/** @param {any} input */
async function addFont(input) {
  let entry;
  if (input.source === "google" || (input.family && !input.data && !input.filePath)) entry = await fonts.addGoogle(input);
  else if (input.filePath) entry = await fonts.addFromPath(input.filePath, input);
  else entry = await fonts.addUpload(input);
  fontsChanged();
  return { ...entry, cssFamily: fonts.stack(entry.family) };
}
/** @param {string} id */
async function removeFont(id) {
  const f = await fonts.remove(id);
  fontsChanged();
  return { removed: f.family };
}

/** @param {unknown} text */
function setSessionTitle(text) {
  const title = cleanName(text, "");
  if (!title) throw new HttpError(400, "Session title cannot be empty");
  // The calling agent's own session: another agent's title must not overwrite it.
  const agentId = mcpContextStore.getStore()?.agent?.id || null;
  const last = [...projectSessions].reverse().find((x) => x.source === "mcp" && (x.agentId ?? null) === agentId);
  const now = Date.now();
  if (last && !last.reverted && (last.live || now - Date.parse(last.updatedAt) < SESSION_GAP_MS * 2)) {
    last.title = title;
    saveSessions();
    sendActivity();
    return { title, sessionId: last.id };
  }
  pendingSessionTitles.set(agentId, title);
  return { title, pending: true };
}

// ---------------------------------------------------------------------------
// MCP (tools live in mcp-tools.js)
// ---------------------------------------------------------------------------
const renderer = new Renderer(`http://127.0.0.1:${PORT}`, { contentKey: () => `${state.id}:${state.version}:${fontsRev}` });

// Computed styles from an open editor tab. The canvas already has the page laid out with the same CSS as the
// render page, so a tab that shows this artboard at the current version answers in a few ms, where headless Chrome
// would load the artboard first. Every editor tab is asked; the first usable answer wins. A tab that can't answer
// (another project or page, an older version, a drag in progress, fonts still loading) says so, and if none can
// within TAB_MEASURE_MS, the caller uses headless Chrome.
/** @type {Map<string, { done: (result: Record<string, any> | null) => void, waiting: number, timer: NodeJS.Timeout }>} request id -> how many tabs may still answer */
const tabMeasures = new Map();
let tabMeasureSeq = 0;
/** @param {{ artboardId: string, nodeIds: string[], properties: string[] }} req @returns {Promise<Record<string, any> | null>} */
function measureInTab({ artboardId, nodeIds, properties }) {
  if (TAB_MEASURE_MS <= 0 || !editorClients.size) return Promise.resolve(null);
  const id = `m${++tabMeasureSeq}`;
  const req = { id, projectId: state.id, version: state.version, fontsRev, artboardId, nodeIds, properties };
  return new Promise((resolve) => {
    /** @param {Record<string, any> | null} result */
    const done = (result) => { const m = tabMeasures.get(id); if (!m) return; clearTimeout(m.timer); tabMeasures.delete(id); resolve(result); };
    tabMeasures.set(id, { done, waiting: editorClients.size, timer: setTimeout(() => done(null), TAB_MEASURE_MS) });
    for (const res of editorClients) res.write(`event: measure\ndata: ${JSON.stringify(req)}\n\n`);
  });
}
/** @param {string} id @param {any} body */
function answerTabMeasure(id, body) {
  const m = tabMeasures.get(id);
  if (!m) return { ok: false }; // already answered, or timed out
  if (body && body.result && typeof body.result === "object" && body.version === state.version) m.done(body.result);
  else if (--m.waiting <= 0) m.done(null);
  return { ok: true };
}
/** @param {{ nodeIds?: string[], nodeId?: string, width?: number, checkContrast?: boolean, checkTapTargets?: boolean }} [opts] */
async function auditArtboards({ nodeIds, nodeId, width, checkContrast = false, checkTapTargets } = {}) {
  const rawIds = nodeIds?.length
    ? nodeIds
    : nodeId
      ? [nodeId]
      : getUiSelection().ids.filter((id) => state.nodes[id] && !isPage(id));
  /** @type {string[]} */
  const artboards = [];
  /** @type {Set<string>} */
  const seen = new Set();
  /** @param {string | null | undefined} ab */
  const pushAb = (ab) => {
    if (ab && !seen.has(ab)) {
      seen.add(ab);
      artboards.push(ab);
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
  /** @type {Record<string, number>} */
  const summary = { brokenImages: 0, overflows: 0, missingFonts: 0, tapTargets: 0, lowContrast: 0 };
  for (const ab of artboards) {
    const size = artboardSize(ab);
    const report = await renderer.audit({
      artboardId: ab,
      ...size,
      widthOverride: width,
      checkContrast,
      checkTapTargets,
    });
    explainAudit(report);
    for (const k of Object.keys(summary)) summary[k] += report.summary?.[k] || 0;
    audits.push({ artboardId: ab, name: state.nodes[ab].name, ...report });
  }
  return { ok: audits.every((a) => a.ok), summary, audits };
}

// Make an audit report easy to act on: every finding names its layer, and a container that only overflows because a
// layer inside it is too wide points at that layer (causedBy) instead of counting as a separate problem.
/** @param {any} report */
function explainAudit(report) {
  if (!report || report.error) return report;
  /** @param {any[] | undefined} list */
  const named = (list) => (list || []).map((f) => (f.nodeId && state.nodes[f.nodeId] ? { nodeId: f.nodeId, name: state.nodes[f.nodeId].name, ...f } : f));
  for (const k of ["brokenImages", "tapTargets", "lowContrast"]) report[k] = named(report[k]);
  const overflows = named(report.overflows);
  const ids = overflows.map((o) => o.nodeId);
  for (const o of overflows) {
    if (o.type !== "horizontal-overflow") continue;
    const inside = ids.filter((id) => id !== o.nodeId && state.nodes[id] && isAncestor(o.nodeId, id));
    if (inside.length) o.causedBy = inside;
  }
  // Point at the real causes only, not at containers that are themselves just overflowing because of them.
  const effects = new Set(overflows.filter((o) => o.causedBy).map((o) => o.nodeId));
  for (const o of overflows) if (o.causedBy) o.causedBy = o.causedBy.filter((/** @type {string} */ id) => !effects.has(id));
  report.overflows = overflows;
  if (report.summary) {
    report.summary.overflows = overflows.filter((o) => !o.causedBy).length;
    report.ok = Object.values(report.summary).every((v) => v === 0);
  }
  return report;
}

const components = createComponentEngine({
  getState: () => state, getNode, isPage, safePageOf, nestError, insertChild, nextArtboardPosition, definedClasses, mutate, specTag,
});

/** @type {import("./mcp-tools.js").McpContext} */
const mcpContext = {
  state: () => state,
  urls: { ui: PUBLIC_URL, mcp: `${PUBLIC_URL}/mcp` },
  getNode, isPage, pageOf, artboardOf, artboardSize, outline, exportCode, renderer, measureInTab, auditArtboards, explainAudit,
  createNode, updateNode, updateNodesMatching, deleteNode, duplicateNode, createArtboard, writeHtml,
  components: { list: () => components.list(), create: (a, s) => components.create(a, s), instantiate: (a, s) => components.instantiate(a, s), update: (a, s) => components.update(a, s), remove: (a, s) => components.remove(a, s) },
  rootCss: { get: (opts) => getRootCss(opts), update: (patch) => updateRootCss(patch, "mcp"), import: (opts) => importRootCss(opts, "mcp"), hints: (ids, opts) => rootCssHints(ids, state, opts) },
  tokens: { export: () => exportDesignTokens(state), import: (opts) => applyDesignTokens(opts, "mcp") },
  icons: { list: () => listIcons(), register: (opts) => registerIcons(opts, "mcp"), remove: (name) => deleteIcon(name, "mcp") },
  batch: (source, fn, meta) => batch(source, fn, meta),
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
  checkpoints: {
    list: () => publicCheckpoints(),
    save: (name) => {
      const cp = createCheckpoint(name || "Manual checkpoint", { auto: false, kind: "manual" });
      return { id: cp.id, name: cp.name, at: cp.at, layerCount: cp.layerCount };
    },
    restore: async (id, { force = false } = {}) => {
      const cp = projectCheckpoints.find((c) => c.id === id);
      if (cp && !force) {
        // Restoring rolls the whole project back: refuse while that would throw away the user's or another agent's
        // later work, unless the agent was told to.
        const others = editsByOthersSince({ startedAt: cp.at, source: "mcp", agentId: mcpContextStore.getStore()?.agent?.id || null });
        if (others.count) {
          throw new HttpError(409, `Restoring "${cp.name}" would also discard ${others.count} later edit${others.count === 1 ? "" : "s"} by ${others.who.join(", ")}, so nothing was done. To take back only your own changes use undo; pass force: true only if the user asked to restore the whole project`);
        }
      }
      return restoreCheckpointById(id, "mcp");
    },
  },
  git: { status: gitApi.status, push: gitApi.push, pull: gitApi.pull },
  comments: {
    openCount: openCommentCount,
    list: mcpGetComments,
    reply: (id, text, linkStep = true, reopen = false) => {
      agentVisibleComment(id);
      const store = mcpContextStore.getStore();
      return replyComment(id, { text, author: store?.agent?.name || "Claude", linkStep, reopen });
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
/** @type {McpServer[]} */
const mcpPool = [];
const acquireMcpServer = () => mcpPool.pop() || buildMcpServer();
/** @param {McpServer} server @param {StreamableHTTPServerTransport} transport */
async function releaseMcpServer(server, transport) {
  try {
    await transport.close();
    await server.close();
  } catch {
    return; // don't reuse a server that didn't close cleanly
  }
  if (mcpPool.length < MCP_POOL_MAX) mcpPool.push(server);
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------
const app = express();
app.disable("x-powered-by");

// Block DNS-rebinding and cross-site writes: only accept requests addressed to (and sent from) localhost.
/** @param {string | undefined} h */
const hostOk = (h) => Boolean(h) && ALLOWED_HOSTS.has(String(h).toLowerCase().replace(/:\d+$/, ""));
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
// public/ is the built editor UI (npm run build: ui/ → public/). root-css.js is shared with the server, so it lives
// in shared/ and is served from there.
app.get("/root-css.js", (req, res) => res.type("text/javascript").sendFile(path.join(ROOT, "shared", "root-css.js")));
app.use(express.static(path.join(ROOT, "public")));
if (!existsSync(path.join(ROOT, "public", "index.html"))) {
  console.warn("[weft] the editor UI isn't built yet (public/index.html is missing): run `npm run build`. The API and MCP work without it.");
}

/** @param {import("express").Request<any>} req */
const who = (req) => req.get("x-client-id") || "api";
// A route handler: what it returns is sent as JSON; an error becomes { error } with its status (500 when it has none).
/** @typedef {import("express").Request<Record<string, string>>} Req (route params like :id are single strings) */
/** @param {(req: Req, res: import("express").Response) => unknown} fn */
const wrap = (fn) => async (/** @type {Req} */ req, /** @type {import("express").Response} */ res) => {
  try {
    const out = await fn(req, res);
    if (out !== undefined && !res.headersSent) res.json(out);
  } catch (error) {
    const err = /** @type {Error & { status?: number, details?: Record<string, unknown> }} */ (error);
    if (!err.status) console.error("[weft]", err);
    res.status(err.status || 500).json({ error: err.message, ...(err.details || {}) });
  }
};

app.get("/events", async (req, res) => {
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
  res.write(`event: state\ndata: ${JSON.stringify({ source: "init", state })}\n\n`);
  res.write(`event: projects\ndata: ${JSON.stringify({ projects: projectList() })}\n\n`);
  res.write(`event: fonts\ndata: ${JSON.stringify({ fonts: fonts.list(), v: 0, rev: fontsRev })}\n\n`);
  res.write(`event: presence\ndata: ${JSON.stringify(presencePayload())}\n\n`);
  res.write(`event: history\ndata: ${JSON.stringify(historyPayload())}\n\n`);
  res.write(`event: comments\ndata: ${JSON.stringify({ comments: state.comments || [] })}\n\n`);
  const sessions = await allActivitySessions().catch(() => []);
  if (!res.destroyed && !res.closed) {
    res.write(`event: activity\ndata: ${JSON.stringify({ sessions })}\n\n`);
  }
  sseClients.add(res);
  if (req.query.role === "editor") editorClients.add(res);
  const ping = setInterval(() => res.write(": ping\n\n"), 25000);
  req.on("close", () => { clearInterval(ping); sseClients.delete(res); editorClients.delete(res); });
});

// An editor tab's answer to a "measure" event (see measureInTab).
app.post("/api/measure/:id", wrap((req) => answerTabMeasure(req.params.id, req.body)));

// Open project document
app.get("/api/state", wrap(() => state));
app.post("/api/state", wrap((req) => {
  const next = normalizeProject(req.body, { id: state.id, name: state.name, warnings: [] });
  mutate(who(req), (s) => { s.pages = next.pages; s.rootId = next.rootId; s.nodes = next.nodes; }, { tool: "Replace state", target: state.name });
  return state;
}));

// Nodes
app.get("/api/root-css", wrap(() => getRootCss()));
app.patch("/api/root-css", wrap((req) => updateRootCss(req.body || {}, who(req))));
app.get("/api/icons", wrap(() => listIcons()));
app.post("/api/icons", wrap((req) => registerIcons(req.body || {}, who(req))));
app.delete("/api/icons/:name", wrap((req) => deleteIcon(req.params.name, who(req))));
app.post("/api/root-css/import", wrap((req) => importRootCss(req.body || {}, who(req))));
app.get("/api/tokens", wrap(() => exportDesignTokens(state)));
app.post("/api/tokens", wrap((req) => applyDesignTokens(req.body || {}, who(req))));
app.post("/api/nodes", wrap((req) => createNode(req.body || {}, who(req))));
app.patch("/api/nodes/:id", wrap((req) => updateNode(req.params.id, req.body || {}, who(req))));
app.delete("/api/nodes/:id", wrap((req) => deleteNode(req.params.id, who(req))));
app.post("/api/nodes/:id/duplicate", wrap((req) => duplicateNode(req.params.id, who(req))));
// Several edits from the editor as one undo step (a multi-selection moved, nudged, duplicated or deleted together).
// ops: [{ op: "update", id, patch } | { op: "delete", id } | { op: "duplicate", id }]. All or nothing; a delete
// of a layer already removed with its parent earlier in the list is skipped.
app.post("/api/nodes/batch", wrap((req) => {
  /** @type {any[]} */
  const ops = Array.isArray(req.body?.ops) ? req.body.ops : [];
  if (!ops.length || ops.length > 500) throw new HttpError(400, "ops: a list of 1–500 operations");
  const source = who(req);
  const ids = ops.map((o) => String(o?.id ?? ""));
  const kinds = new Set(ops.map((o) => o?.op));
  /** @type {Record<string, string>} */
  const opLabels = { update: "Edit", delete: "Delete", duplicate: "Duplicate" };
  const label = kinds.size === 1 ? opLabels[[...kinds][0]] || "Edit" : "Edit";
  const results = batch(source, () => ops.map((o, i) => {
    const id = ids[i];
    if (o?.op === "update") return updateNode(id, o.patch || {}, source);
    if (o?.op === "delete") return state.nodes[id] ? deleteNode(id, source) : { deleted: [] };
    if (o?.op === "duplicate") return duplicateNode(id, source);
    throw new HttpError(400, `Unknown op "${o?.op}" (use update, delete or duplicate)`);
  }), { tool: label, target: ops.length === 1 ? state.nodes[ids[0]]?.name || "1 layer" : `${ops.length} layers`, nodeIds: ids.filter((id) => state.nodes[id]) });
  return { results };
}));
app.post("/api/undo", wrap((req) => ({ ok: stepHistory(who(req), "undo") })));
app.post("/api/redo", wrap((req) => ({ ok: stepHistory(who(req), "redo") })));
app.post("/api/selection", wrap((req) => {
  /** @type {string[]} */
  const list = Array.isArray(req.body?.ids) ? req.body.ids.filter((/** @type {unknown} */ id) => typeof id === "string" && state.nodes[id]).slice(0, 200) : [];
  setUiSelection({ ids: list, at: Date.now() });
  return { ok: true };
}));

// History (§1) & Checkpoints (§2)
app.get("/api/history", wrap(() => historyPayload()));
app.get("/api/history/search", wrap((req) => searchHistory(req.query || {})));
app.post("/api/history/jump", wrap((req) => {
  let idx = req.body?.index;
  if (idx === undefined && req.body?.id) {
    idx = historyTimeline.findIndex((e) => e.id === req.body.id);
    if (idx === -1) throw new HttpError(404, `History entry "${req.body.id}" not found`);
  }
  return jumpHistory(who(req), idx);
}));
app.post("/api/history/undo-agent-run", wrap((req) => undoLastAgentRun(who(req))));

app.get("/api/checkpoints", wrap(() => publicCheckpoints()));
app.post("/api/checkpoints", wrap((req) => {
  const cp = createCheckpoint(req.body?.name || "Checkpoint", { auto: false, kind: "manual" });
  return { id: cp.id, name: cp.name, auto: cp.auto, kind: cp.kind, at: cp.at, historyId: cp.historyId, layerCount: cp.layerCount };
}));
app.post("/api/checkpoints/:id/restore", wrap((req) => restoreCheckpointById(req.params.id, who(req))));

// Git remote for the open project's checkpoints (the token is write-only: never returned)
app.get("/api/git", wrap(() => gitApi.status()));
app.put("/api/git/remote", wrap((req) => gitApi.connect(req.body || {})));
app.delete("/api/git/remote", wrap(() => gitApi.disconnect()));
app.post("/api/git/push", wrap(() => gitApi.push()));
app.post("/api/git/pull", wrap(() => gitApi.pull()));

// Comments (§3)
app.get("/api/comments", wrap((req) => listComments({
  status: req.query.status ? String(req.query.status) : undefined,
  nodeId: req.query.nodeId ? String(req.query.nodeId) : undefined,
})));
app.post("/api/comments", wrap((req) => addComment(req.body || {})));
app.post("/api/comments/:id/reply", wrap((req) => replyComment(req.params.id, {
  text: req.body?.text,
  author: "you",
  agentsCanSee: req.body?.agentsCanSee,
})));
app.patch("/api/comments/:id", wrap((req) => updateComment(req.params.id, req.body || {})));
app.delete("/api/comments/:id", wrap((req) => deleteComment(req.params.id)));

// The author test for a session's steps: you, or that one agent session.
/** @param {{ source: string, agentId?: string | null }} session @returns {Mine} */
const sessionAuthor = (session) => (e) => e.source === session.source && (session.source !== "mcp" || !session.agentId || e.agentId === session.agentId);

// This session's own steps still in the undo history (oldest first), minus steps already taken back by an undo that
// wasn't redone, and minus the undo / redo / revert steps themselves.
/** @param {import("./types.js").ActivitySession} session */
function sessionSteps(session) {
  const start = Date.parse(session.startedAt), end = Date.parse(session.updatedAt) + 1000;
  const author = sessionAuthor(session);
  const byId = new Map(historyTimeline.map((e) => [e.id, e]));
  return historyTimeline.slice(0, historyCursor + 1).filter((e) => {
    const at = Date.parse(e.at);
    if (!author(e) || at < start || at > end || e.kind) return false;
    if (e.revertedBy) { const r = byId.get(e.revertedBy); if (!r || !r.redoneBy) return false; }
    return true;
  });
}

// Edits in the open project's history made after a session started by anyone other than that session's author.
/** @param {{ startedAt: string, source: string, agentId?: string | null }} session */
function editsByOthersSince(session) {
  const start = Date.parse(session.startedAt);
  const sameAuthor = sessionAuthor(session);
  const later = historyTimeline.slice(0, historyCursor + 1).filter((e) => Date.parse(e.at) >= start && !sameAuthor(e));
  const who = [...new Set(later.map((e) => (e.source === "mcp" ? e.agentName || "another agent" : "you")))];
  return { count: later.length, who };
}

// Activity (§5)
app.get("/api/activity", wrap(async () => ({ sessions: await allActivitySessions() })));
app.post("/api/activity/:id/revert", wrap(async (req) => {
  const sid = req.params.id;
  let targetProject = null;
  let targetSession = null;
  for (const p of workspace.projects) {
    const list = await sessionsOf(p.id);
    const found = list.find((s) => s.id === sid);
    if (found) { targetProject = p.id; targetSession = found; break; }
  }
  if (!targetSession || !targetProject) throw new HttpError(404, `Session "${sid}" not found`);
  if (state.id !== targetProject) await openProject(targetProject, who(req));
  const markReverted = () => {
    const activeSession = projectSessions.find((s) => s.id === sid);
    if (!activeSession) return;
    activeSession.reverted = true;
    activeSession.live = false;
    saveSessions();
    sendActivity();
  };

  // Default: take back only this session's own changes and keep everything anyone else did since.
  if (req.body?.mode !== "restore") {
    const steps = sessionSteps(targetSession);
    if (steps.length) {
      const author = sessionAuthor(targetSession);
      const res = selectiveRevert(steps, {
        source: who(req), tool: "Revert session", kind: "session-revert", mine: author,
        target: targetSession.title || `${targetSession.agentName || "agent"}'s session`,
      });
      for (const e of steps) e.revertedBy = res.entryId;
      markReverted();
      const older = historyTimeline[0] && Date.parse(historyTimeline[0].at) > Date.parse(targetSession.startedAt);
      return { ok: true, mode: "own", ...res.report, ...(older ? { olderStepsNotReverted: true } : {}) };
    }
    const others = editsByOthersSince(targetSession);
    const err = new HttpError(409, "This session's steps are no longer in the undo history (the server restarted, or they are too old), so its own changes can't be picked out. Restore the project to how it was before the session instead?");
    err.details = { needsRestore: true, othersEdits: others.count, othersWho: others.who };
    throw err;
  }

  // Restore: the whole project goes back to the session's start checkpoint. That also discards everything anyone
  // else did since, so it needs force when there is such work.
  if (!targetSession.checkpointId) throw new HttpError(400, "No checkpoint recorded for this session");
  if (!req.body?.force) {
    const others = editsByOthersSince(targetSession);
    if (others.count) {
      const err = new HttpError(409, `Restoring to before this session also discards ${others.count} later edit${others.count === 1 ? "" : "s"} by ${others.who.join(", ")}`);
      err.details = { othersEdits: others.count, othersWho: others.who };
      throw err;
    }
  }
  const restored = await restoreCheckpointById(targetSession.checkpointId, who(req));
  markReverted();
  return { ok: true, mode: "restore", restored };
}));

// Pages
app.post("/api/pages", wrap((req) => createPage(req.body?.name, who(req))));
app.post("/api/pages/:id/open", wrap((req) => switchPage(req.params.id, who(req))));
app.patch("/api/pages/:id", wrap((req) => updatePage(req.params.id, req.body || {}, who(req))));
app.delete("/api/pages/:id", wrap((req) => deletePage(req.params.id, who(req))));

// Projects
app.get("/api/projects", wrap(() => projectList()));
app.get("/api/projects/:id/preview", wrap((req) => projectPreview(req.params.id)));
app.post("/api/projects", wrap((req) => createProject(req.body?.name, { source: who(req) })));
app.post("/api/projects/:id/open", wrap(async (req) => ({ id: (await openProject(req.params.id, who(req))).id })));
app.patch("/api/projects/:id", wrap((req) => renameProject(req.params.id, req.body?.name, who(req))));
app.post("/api/projects/:id/duplicate", wrap((req) => duplicateProject(req.params.id, req.body?.name)));
app.delete("/api/projects/:id", wrap((req) => deleteProject(req.params.id, who(req))));

// Fonts
app.get("/api/fonts", wrap(() => fonts.list()));
app.post("/api/fonts", wrap((req) => addFont({ ...req.body, source: "upload", filePath: undefined })));
app.post("/api/fonts/google", wrap((req) => addFont({ family: req.body?.family, axes: req.body?.axes, source: "google" })));
app.delete("/api/fonts/:id", wrap((req) => removeFont(req.params.id)));
app.get("/fonts.css", (req, res) => res.type("text/css").set("Cache-Control", "no-cache").send(fonts.css()));
app.get("/fonts/files/:file", (req, res) => {
  const f = fonts.fileFor(req.params.file);
  if (!f) return res.status(404).end();
  res.set({ "Cache-Control": "no-cache", "Access-Control-Allow-Origin": "*" }).type(`font/${f.format === "otf" ? "otf" : f.format === "ttf" ? "ttf" : f.format}`);
  res.sendFile(f.path);
});

// Rendering, export
// Live preview of one screen in its own browser tab: /preview/:id is a slim shell that shows the screen in an iframe
// sized to the artboard (so @media breakpoints match the canvas), can switch to filling the window, and reloads the
// frame when the project changes. /preview/:id/frame is the screen itself, the same HTML + CSS as the export.
/** @param {string} id */
function previewTarget(id) {
  const ab = artboardOf(id);
  return { ab, node: state.nodes[ab] };
}
app.get("/preview/:id/frame", wrap((req, res) => {
  const { ab, node } = previewTarget(req.params.id);
  res.type("html").set("Cache-Control", "no-store")
    .send(previewFrameHtml({ ab, name: node.name, projectName: state.name, fill: req.query.fill === "1" }));
}));
app.get("/preview/:id", wrap((req, res) => {
  const { ab, node } = previewTarget(req.params.id);
  const { width } = artboardSize(ab);
  const pageBg = state.nodes[pageOf(ab)]?.styles.backgroundColor || "#eef2f6";
  res.type("html").set("Cache-Control", "no-store").send(previewShellHtml({ ab, name: node.name, projectName: state.name, width, pageBg }));
}));
app.get("/render/:id", wrap((req, res) => {
  res.type("html").send(renderPageHtml({ ab: artboardOf(req.params.id), width: Number(req.query.width) }));
}));
app.get("/api/export", wrap((req, res) => {
  res.type("text/plain").send(exportCode(String(req.query.format || "html"), req.query.nodeId ? String(req.query.nodeId) : undefined));
}));
app.get("/api/export/zip", wrap(async (req, res) => {
  const id = req.query.projectId ? String(req.query.projectId) : state.id;
  const format = String(req.query.format || "html");
  const { fileName, buffer } = await exportProjectZip(id, format);
  res.set({
    "Content-Type": "application/zip",
    "Content-Disposition": `attachment; filename="${fileName}"`,
    "Cache-Control": "no-cache",
  }).send(buffer);
}));

// Stateless Streamable HTTP MCP (/mcp + legacy /paper-lite/mcp alias): a pooled server and fresh transport per request, sharing workspace & session context.
/** @param {string} toolName @param {any} args */
function mcpToolDetail(toolName, args) {
  if (!args || typeof args !== "object") return "";
  if (toolName === "update_styles" && Array.isArray(args.updates)) {
    const keys = [...new Set(args.updates.flatMap((/** @type {any} */ u) => Object.keys(u.styles || {})))];
    return keys.slice(0, 3).join(", ");
  }
  if (toolName === "update_node" && args.styles) return Object.keys(args.styles).slice(0, 3).join(", ");
  if (toolName === "write_html") return args.mode === "replace" ? "replace" : "";
  if (toolName === "create_artboard" && args.name) return String(args.name).slice(0, 28);
  if (toolName === "get_screenshot" && args.scale) return `${args.scale}x`;
  if (toolName === "audit_artboard" && args.width) return `${args.width}px`;
  if (toolName === "get_jsx" && args.format) return String(args.format);
  return "";
}

app.post(["/mcp", "/paper-lite/mcp"], async (req, res) => {
  const msgs = Array.isArray(req.body) ? req.body : [req.body];
  const initMsg = msgs.find((m) => m?.method === "initialize");
  // A new connection without its own client id gets a session id; the client returns it on every later request.
  let issuedKey = null;
  if (initMsg && !req.get("x-weft-client") && !req.get("mcp-session-id")) {
    issuedKey = `weft-${randomUUID()}`;
    res.setHeader("Mcp-Session-Id", issuedKey);
  }
  const agent = agentFromRequest(req, initMsg?.params?.clientInfo?.name || null, issuedKey);
  const callMsg = msgs.find((m) => m?.method === "tools/call");
  const tool = callMsg?.params?.name || "";
  const detail = tool ? mcpToolDetail(tool, callMsg?.params?.arguments) : "";

  const server = acquireMcpServer();
  const transport = new StreamableHTTPServerTransport({ sessionIdGenerator: undefined });
  res.on("close", () => { releaseMcpServer(server, transport); });
  try {
    await server.connect(transport);
    await mcpContextStore.run({ agent, tool, detail }, () => transport.handleRequest(req, res, req.body));
  } catch (err) {
    console.error("[weft] MCP error:", err);
    if (!res.headersSent) res.status(500).json({ jsonrpc: "2.0", error: { code: -32603, message: "Internal server error" }, id: null });
  }
});
/** @param {import("express").Request} _req @param {import("express").Response} res */
const methodNotAllowed = (_req, res) =>
  res.status(405).json({ jsonrpc: "2.0", error: { code: -32000, message: "Method not allowed (stateless server)" }, id: null });
app.get(["/mcp", "/paper-lite/mcp"], methodNotAllowed);
// A client ending a session we issued: forget it and take its cursor off the canvas.
app.delete(["/mcp", "/paper-lite/mcp"], (req, res) => {
  const key = req.get("mcp-session-id");
  const sess = key?.startsWith("weft-") ? agentSessions.get(key) : null;
  if (!key || !sess) return methodNotAllowed(req, res);
  agentSessions.delete(key);
  agentCursors.delete(sess.id);
  emitPresence(false);
  res.status(200).end();
});

// Graceful shutdown: wait for pending checkpoint commits and writes to reach disk, then exit. Signals cover POSIX and Ctrl+C / Ctrl+Break;
// on Windows `kill("SIGTERM")` terminates the process outright, so a parent can instead send "shutdown" over IPC.
let shuttingDown = false;
/** @param {string} reason */
async function shutdown(reason) {
  if (shuttingDown) return;
  shuttingDown = true;
  setTimeout(() => process.exit(1), 5000).unref(); // never hang on a stuck disk write
  try {
    await Promise.allSettled([...pendingCommits.values()]); // checkpoint commits still landing in git
    await flushWrites();
  } catch (err) { console.error(`[weft] flush on ${reason} failed:`, err); }
  renderer.stop();
  process.exit(0);
}
for (const sig of ["SIGINT", "SIGTERM", ...(process.platform === "win32" ? ["SIGBREAK"] : [])]) process.on(sig, () => shutdown(sig));
if (process.send) process.on("message", (msg) => { if (msg === "shutdown") shutdown("ipc"); });

await fonts.load();
await loadWorkspace();
// A leftover placeholder next to real projects (from an older version, or a crash) goes now rather than on the next create.
const firstReal = workspace.projects.find((p) => !p.placeholder);
if (firstReal) await dropPlaceholders(firstReal.id, "init");
app.listen(PORT, HOST, () => {
  console.log(`weft UI   ${PUBLIC_URL}`);
  console.log(`weft MCP  ${PUBLIC_URL}/mcp`);
});
