// Undo history, selective revert, checkpoints, git remote sync, and agent/user activity sessions.
// The server calls setupHistory() once with getters for the open project, persistence, and live broadcasts.
import { existsSync } from "node:fs";
import fs from "node:fs/promises";
import { HttpError, cleanName, didYouMean, emptyRootCss, errorMessage, newId } from "./model.ts";
import { revertPatches } from "./selective-revert.ts";
import type { Doc, Layer, Patch, PatchMeta, PatchSide, HistoryEntry, HistoryState, RemoteStatus, ActivitySession, ProjectMeta } from "./types.ts";
import type { Checkpoint, CheckpointRepo } from "./checkpoint-store.ts";

export type Mine = (e: HistoryEntry) => boolean;
export type DocView = { pages: string[], rootId: string, nodes: Record<string, Layer | undefined> };
export type EditMeta = { tool?: string, target?: string, label?: string, nodeIds?: string[], artboard?: string, entryExtra?: Record<string, unknown> };
export type Tracking = { raw: Record<string, Layer>, proxy: Record<string, Layer>, touched: Map<string, Layer | null>, meta: PatchMeta };
export type HistoryDeps = {
  getState: () => Doc,
  getWorkspaceProjects: () => ProjectMeta[],
  projectColors: string[],
  isPage: (id: string | null | undefined) => boolean,
  safePageOf: (id: string) => string | null,
  getMcpStore: () => { agent?: import("./presence.ts").AgentSession, tool?: string, detail?: string, target?: string } | undefined,
  getPresenceSize: () => number,
  agentCursors: Map<string, unknown>,
  emitPresence: (includeNodes?: boolean) => void,
  touch: (ids: string[], verb?: string | null, label?: string | null) => void,
  repoOf: (id: string) => CheckpointRepo,
  historyLogFile: (id: string) => string,
  legacyCheckpointFile: (id: string) => string,
  sessionsOf: (id: string) => Promise<ActivitySession[]>,
  storedSessions: (id: string) => Promise<ActivitySession[]>,
  cacheSessions: (id: string, list: ActivitySession[]) => void,
  deleteCachedSessions: (id: string) => void,
  saveSessions: (id?: string, list?: ActivitySession[]) => unknown,
  scheduleLogAppend: (id: string, entry: Record<string, unknown>) => unknown,
  queueDisk: (job: () => Promise<unknown>) => Promise<void>,
  writeAtomic: (file: string, text: string | Buffer) => Promise<void>,
  flushWrites: () => Promise<void>,
  readJsonSafe: <T>(file: string, fallback: T) => Promise<T>,
  layerCountOf: (doc?: Doc) => number,
  persist: (opts?: { touchUpdatedAt?: boolean }) => unknown,
  broadcastPatch: (source: string, ids: Iterable<string>, baseVersion?: number) => void,
  sendEvent: (event: string, data: unknown) => void,
  openProject: (id: string, source?: string) => Promise<Doc>,
};

const HISTORY_LIMIT = 60;
const HISTORY_LOG_LIMIT = 5000; // edit-log lines kept per project (metadata only; undo stays in memory)
const CLOSED_HISTORY_LIMIT = 8;
const SESSION_GAP_MS = 120_000;

let deps: HistoryDeps;
export function setupHistory(d: HistoryDeps) {
  deps = d;
}

let historyTimeline: HistoryEntry[] = [];
let historyCursor = -1;
// Undo history of projects opened earlier in this run, kept when another project is opened so that switching back
// (by you or by another agent: the open project is shared) doesn't wipe everyone's undo. It's only restored when the
// project's content is unchanged since, so its patches still apply. In memory only, like the open project's history.
const closedHistories: Map<string, { timeline: HistoryEntry[], cursor: number, fingerprint: string }> = new Map();

// It covers what history patches change (applyPatchSide), with keys sorted because loading a project can reorder them.
const sortedJson = (v: unknown) => JSON.stringify(v, (_k, x) => (x && typeof x === "object" && !Array.isArray(x) ? Object.fromEntries(Object.keys(x).sort().map((k) => [k, x[k]])) : x));
const historyFingerprint = (doc: Doc) => sortedJson([doc.pages, doc.nodes, doc.rootCss, doc.icons ?? null, doc.components ?? {}]);

let projectCheckpoints: Checkpoint[] = [];
let projectRemote: RemoteStatus = { connected: false };
let projectSessions: ActivitySession[] = [];
// Last write per agent session: each agent's run gets its own "Before agent run" checkpoint, so every agent's
// activity session can be reverted, not only the first agent's.
const lastMcpWriteAt: Map<string, number> = new Map();
const mcpAgentKey = () => deps.getMcpStore()?.agent?.id || "default";
let lastCheckpointHistoryKey: string | null = null;
const pendingSessionTitles: Map<string | null, string> = new Map();

const pendingCommits: Map<string, Promise<string>> = new Map();

export const getHistoryState = () => ({ timeline: historyTimeline, cursor: historyCursor });
export const getProjectCheckpoints = () => projectCheckpoints;
export const getProjectSessions = () => projectSessions;
export const dropClosedHistory = (id: string) => { closedHistories.delete(id); };
export const waitForPendingCommits = () => Promise.allSettled([...pendingCommits.values()]);

export function findHistoryIndex(id: string) {
  return historyTimeline.findIndex((e) => e.id === id);
}

function docSnapshot(doc: Doc = deps.getState()) {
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

export function publicCheckpoints({ limit, since, kind }: { limit?: number, since?: string, kind?: "auto" | "manual" } = {}, list = projectCheckpoints) {
  // Filter first, then sort newest-first, then trim. Without the limit a long session could return 40+ entries.
  const sinceMs = since ? Date.parse(since) : NaN;
  const sinceOk = !Number.isNaN(sinceMs);
  const filtered = list.filter((cp) => {
    if (sinceOk) {
      const atMs = Date.parse(cp.at);
      if (Number.isNaN(atMs) || atMs < sinceMs) return false;
    }
    if (kind && cp.kind !== kind) return false;
    return true;
  });
  const sorted = filtered.slice().sort((a, b) => String(b.at).localeCompare(String(a.at)));
  const cap = typeof limit === "number" && limit > 0 ? limit : 10;
  return sorted.slice(0, cap).map(({ id, name, auto, kind, at, historyId, layerCount, commit }) => ({ id, name, auto, kind, at, historyId, layerCount, commit: commit || null }));
}

export function historyPayload(): HistoryState {
  const entries = historyTimeline.map(({ patch: _p, ...rest }) => rest);
  return { entries, cursor: historyCursor, limit: HISTORY_LIMIT, checkpoints: publicCheckpoints(), remote: projectRemote };
}

export function sendHistory() {
  deps.sendEvent("history", historyPayload());
}

// Move checkpoints from the old JSON file (full snapshots) into the project's git repo, oldest first.
// Safe to re-run after a crash: checkpoints already in the repo are skipped. The old file is kept as *.migrated.
async function migrateLegacyCheckpoints(id: string) {
  const file = deps.legacyCheckpointFile(id);
  if (!existsSync(file)) return;
  const legacy: any[] = await deps.readJsonSafe(file, (([]) as any[]));
  const repo = deps.repoOf(id);
  const have = new Set((await repo.list()).map((c) => c.id));
  for (const c of Array.isArray(legacy) ? legacy : []) {
    if (!c?.id || !c.snapshot || have.has(c.id)) continue;
    const { snapshot, ...cp } = c;
    await repo.commit({ ...cp, name: cleanName(cp.name, "Checkpoint"), kind: cp.kind || (cp.auto ? "auto" : "manual") }, snapshot);
  }
  await fs.rename(file, `${file}.migrated`);
}

// Keep the edit log bounded: on open, rewrite it with only the newest HISTORY_LOG_LIMIT lines.
function trimHistoryLog(id: string) {
  return deps.queueDisk(async () => {
    let text;
    try { text = await fs.readFile(deps.historyLogFile(id), "utf8"); } catch { return; }
    const lines = text.split("\n").filter(Boolean);
    if (lines.length > HISTORY_LOG_LIMIT) await deps.writeAtomic(deps.historyLogFile(id), `${lines.slice(-HISTORY_LOG_LIMIT).join("\n")}\n`);
  });
}

// Search the edit log (and anything not yet flushed) by layer id, time range and source; newest first.
export async function searchHistory({ nodeId, after, before, source, limit }: { nodeId?: string, after?: string, before?: string, source?: string, limit?: number | string } = {}) {
  await deps.flushWrites();
  const afterMs = after ? Date.parse(after) : -Infinity;
  const beforeMs = before ? Date.parse(before) : Infinity;
  if (Number.isNaN(afterMs) || Number.isNaN(beforeMs)) throw new HttpError(400, "after / before must be ISO dates");
  if (source && source !== "mcp" && source !== "you") throw new HttpError(400, 'source must be "mcp" or "you"');
  const max = Math.max(1, Math.min(Number(limit) || 100, 1000));
  let text = "";
  try { text = await fs.readFile(deps.historyLogFile(deps.getState().id), "utf8"); } catch {}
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

async function loadProjectExtras(id: string) {
  trimHistoryLog(id);
  try {
    await migrateLegacyCheckpoints(id);
    projectCheckpoints = await deps.repoOf(id).list();
  } catch (err) {
    console.error(`[weft] could not read checkpoints for ${id}: ${errorMessage(err)}`);
    projectCheckpoints = [];
  }
  projectRemote = await deps.repoOf(id).publicRemote();
  projectSessions = await deps.storedSessions(id);
  deps.deleteCachedSessions(id);
}

export function stashHistoryOnClose(prevDoc: Doc) {
  deps.cacheSessions(prevDoc.id, projectSessions);
  if (historyTimeline.length) {
    closedHistories.delete(prevDoc.id);
    closedHistories.set(prevDoc.id, { timeline: historyTimeline, cursor: historyCursor, fingerprint: historyFingerprint(prevDoc) });
    while (closedHistories.size > CLOSED_HISTORY_LIMIT) {
      closedHistories.delete((closedHistories.keys().next().value as string));
    }
  }
}

export function prepareProjectHistory(id: string, doc: Doc) {
  const kept = closedHistories.get(id);
  closedHistories.delete(id);
  const resume = kept && kept.fingerprint === historyFingerprint(doc);
  projectSessions = []; // until loadProjectExtras() reads this project's own sessions
  historyTimeline = resume ? kept.timeline : [];
  historyCursor = resume ? kept.cursor : -1;
  lastMcpWriteAt.clear();
  lastCheckpointHistoryKey = null;
  pendingSessionTitles.clear();
  return () => loadProjectExtras(id);
}

export function makeCheckpointEntry(name: string, { auto = false, kind = auto ? "auto" : "manual", doc = deps.getState(), historyId = null }: { auto?: boolean, kind?: string, doc?: Doc, historyId?: string | null } = {}): Checkpoint {
  return {
    id: newId(),
    name: cleanName(name, "Checkpoint"),
    auto: Boolean(auto),
    kind,
    at: new Date().toISOString(),
    historyId,
    layerCount: deps.layerCountOf(doc),
    commit: null,
  };
}

// Commit a checkpoint to the project's repo in the background. The document is copied now, so later edits
// don't leak into it; restore waits for the commit (pendingCommits) if it hasn't landed yet.
export function commitCheckpoint(projectId: string, cp: Checkpoint, doc: Doc) {
  const job = deps.repoOf(projectId).commit(cp, docSnapshot(doc))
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

function currentHistoryId() {
  return historyCursor >= 0 ? historyTimeline[historyCursor]?.id || null : null;
}

function currentStateKey() {
  return `${historyCursor}:${currentHistoryId() || "init"}:${deps.getState()?.version || 0}`;
}

export function createCheckpoint(name: string, { auto = false, kind = auto ? "auto" : "manual" }: { auto?: boolean, kind?: string } = {}) {
  const state = deps.getState();
  const cp = makeCheckpointEntry(name, { auto, kind, doc: state, historyId: currentHistoryId() });
  projectCheckpoints.push(cp);
  lastCheckpointHistoryKey = currentStateKey();
  commitCheckpoint(state.id, cp, state).then(sendHistory, () => {});
  sendHistory();
  return cp;
}

function ensureAgentStartCheckpoint(beforeState: Doc): string | null {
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
    projectCheckpoints[0].layerCount === deps.layerCountOf(beforeState);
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
  commitCheckpoint(deps.getState().id, cp, beforeState).catch(() => {});
  return cp.id;
}

// ---------------------------------------------------------------------------
// Edit tracking: undo stores only the layers an edit touched, not two copies of the whole document.
// While an edit runs, `state.nodes` is a proxy that copies each node the first time the edit reads or writes it.
// Afterwards those copies are compared with the live nodes; the ones that differ become the undo patch.
// ---------------------------------------------------------------------------
const docMeta = (doc: Doc): PatchMeta => ({ pages: [...doc.pages], rootCss: structuredClone(doc.rootCss || emptyRootCss()), icons: structuredClone(doc.icons || {}), components: structuredClone(doc.components || {}) });
const sameJson = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

function beginTracking() {
  const state = deps.getState();
  const raw = state.nodes;
  const touched: Map<string, Layer | null> = new Map();
  const remember = (id: string | symbol) => {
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
function rollbackTracking(tr: Tracking) {
  const state = deps.getState();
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
function endTracking(tr: Tracking): Patch {
  const state = deps.getState();
  const replaced = state.nodes !== tr.proxy;
  if (!replaced) state.nodes = tr.raw;
  const before: PatchSide = { nodes: {} };
  const after: PatchSide = { nodes: {} };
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
function beforeView(patch: Patch) {
  const state = deps.getState();
  const nodes = new Proxy({}, {
    get: (_t, k) => (typeof k !== "string" ? undefined : Object.hasOwn(patch.before.nodes, k) ? patch.before.nodes[k] || undefined : state.nodes[k]),
  });
  return { pages: patch.before.meta?.pages || state.pages, rootId: state.rootId, nodes };
}

// Apply one side of a history patch to the live document.
function applyPatchSide(side: PatchSide) {
  const state = deps.getState();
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

function artboardNameForNodes(nodeIds: string[], doc: DocView = deps.getState(), prevDoc: DocView | null = null): string | null {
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

function targetSummary(nodeIds: string[], before: DocView, after: DocView, meta: EditMeta | null) {
  if (meta?.target) return meta.target;
  const store = deps.getMcpStore();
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

function recordSessionActivity({ histSource, tool, artboard, checkpointId, at }: { histSource: string, tool: string, artboard: string | null, checkpointId: string | null, at: string }) {
  const state = deps.getState();
  const nowMs = Date.parse(at);
  const store = deps.getMcpStore();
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
  deps.saveSessions();
  sendActivity();
}

export async function allActivitySessions() {
  const projects = deps.getWorkspaceProjects();
  const state = deps.getState();
  const nameById = new Map(projects.map((p) => [p.id, p.name]));
  const colorById = new Map(projects.map((p) => [p.id, p.accentColor || deps.projectColors[0]]));
  const now = Date.now();
  const all = [];
  for (const p of projects) {
    const list = await deps.sessionsOf(p.id);
    for (const s of list) {
      if (!s || !s.id) continue;
      const isLive = Boolean(
        s.source === "mcp" &&
        s.live &&
        !s.reverted &&
        s.projectId === state?.id &&
        (deps.getPresenceSize() > 0 || now - Date.parse(s.updatedAt) < SESSION_GAP_MS),
      );
      all.push({
        ...s,
        projectName: nameById.get(s.projectId) || s.projectName || "Project",
        accentColor: colorById.get(s.projectId) || deps.projectColors[0],
        live: isLive,
      });
    }
  }
  all.sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)));
  return all.slice(0, 50);
}

export function sendActivity() {
  allActivitySessions()
    .then((sessions) => deps.sendEvent("activity", { sessions }))
    .catch(() => {});
}

// Every edit goes through here: snapshot for undo, apply, bump version, save, push to browsers.
// Inside batch() edits apply directly and the batch records a single undo step.
let batchDepth = 0;
let batchStartCheckpointId: string | null = null;

export function mutate<T>(source: string, fn: (s: Doc) => T, meta: EditMeta | null = null): T {
  const state = deps.getState();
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

export function batch<T>(source: string, fn: () => T, meta: EditMeta | null = null): T {
  if (batchDepth) return fn();
  const state = deps.getState();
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

function syncCommentsWithState(stepNum: number) {
  const state = deps.getState();
  const list = state?.comments;
  if (!list?.length) return false;
  let changed = false;
  for (const c of list) {
    const n = state.nodes[c.nodeId];
    if (n) {
      if (c.layerName !== n.name) { c.layerName = n.name; changed = true; }
      const pid = deps.safePageOf(c.nodeId);
      if (pid && c.pageId !== pid) { c.pageId = pid; changed = true; }
      if (c.deletedInStep !== undefined) { delete c.deletedInStep; changed = true; }
    } else if (c.deletedInStep === undefined) {
      c.deletedInStep = Math.max(1, stepNum);
      changed = true;
    }
  }
  return changed;
}

function commit(source: string, patch: Patch, meta: EditMeta | null = null, startCpId: string | null = null) {
  const state = deps.getState();
  if (historyCursor < historyTimeline.length - 1) {
    historyTimeline.length = historyCursor + 1;
  }
  state.version += 1;
  const histSource = source === "mcp" ? "mcp" : "you";
  const store = histSource === "mcp" ? deps.getMcpStore() : null;
  const tool = meta?.tool || store?.tool || (histSource === "mcp" ? "mcp_edit" : "Edit");
  const before = beforeView(patch);
  const nodeIds = meta?.nodeIds?.length
    ? meta.nodeIds
    : Object.keys(patch.before.nodes).filter((id) => !state.pages.includes(id) && !before.pages.includes(id)).slice(0, 60);
  const target = targetSummary(nodeIds, before, state, meta);
  const label = meta?.label || `${tool} · ${target}`;
  const at = new Date().toISOString();
  const entry: HistoryEntry = {
    id: newId(),
    patch,
    source: histSource,
    ...(histSource === "mcp" ? { agentId: deps.getMcpStore()?.agent?.id || null, agentName: deps.getMcpStore()?.agent?.name || "Claude" } : {}),
    tool,
    target,
    label,
    nodeIds,
    ...(meta?.entryExtra || {}), // e.g. { kind: "agent-undo", revertOf } for a selective undo
    layerCount: deps.layerCountOf(state),
    at,
  };
  historyTimeline.push(entry);
  if (historyTimeline.length > HISTORY_LIMIT) historyTimeline.shift();
  deps.scheduleLogAppend(state.id, { id: entry.id, at, source: histSource, tool, target, label, nodeIds });
  historyCursor = historyTimeline.length - 1;
  const commentsChanged = syncCommentsWithState(historyCursor + 1);

  if (histSource === "mcp") lastMcpWriteAt.set(mcpAgentKey(), Date.now());
  const artboard = meta?.artboard || artboardNameForNodes(nodeIds, state, before);
  recordSessionActivity({ histSource, tool, artboard, checkpointId: startCpId, at });

  deps.persist();
  deps.broadcastPatch(source, Object.keys(patch.after.nodes), state.version - 1);
  sendHistory();
  if (commentsChanged) deps.sendEvent("comments", { comments: state.comments });
}

// Walk the live document to history position `target` (-1 = before the first entry), one patch at a time.
// Returns the ids of every node the move touched.
function moveHistoryCursor(target: number): Set<string> {
  const state = deps.getState();
  const touched: Set<string> = new Set();
  const apply = (side: PatchSide) => {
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

function afterHistoryMove(source: string, touched: Iterable<string>) {
  const state = deps.getState();
  const commentsChanged = syncCommentsWithState(Math.max(1, historyCursor + 1));
  deps.persist();
  deps.broadcastPatch(source, touched, state.version - 1);
  sendHistory();
  if (commentsChanged) deps.sendEvent("comments", { comments: state.comments });
}

export function stepHistory(source: string, direction: "undo" | "redo") {
  if (direction === "undo") {
    if (historyCursor < 0) return false;
    afterHistoryMove(source, moveHistoryCursor(historyCursor - 1));
  } else {
    if (historyCursor >= historyTimeline.length - 1) return false;
    afterHistoryMove(source, moveHistoryCursor(historyCursor + 1));
  }
  return true;
}

// undo / redo for agents, like per-user undo in multiplayer editors (and `git revert`): an agent only ever takes back
// its own steps, and never anyone else's work. When the agent's step is the latest edit overall it is a plain history
// step; when someone edited after it, only that step's own changes are reverted, field by field, and whatever others
// changed since is kept and reported (selective-revert.ts). includeUserEdits / includeOtherAgentsEdits still let an
// agent move someone else's step at the top of the history when the user asks for that.
export function agentHistoryStep(direction: "undo" | "redo", { includeUserEdits = false, includeOtherAgentsEdits = false }: { includeUserEdits?: boolean, includeOtherAgentsEdits?: boolean } = {}) {
  const me = deps.getMcpStore()?.agent?.id || null;
  // Steps recorded before agents were told apart (no agentId) count as this agent's.
  const mine = (e: HistoryEntry) => e.source === "mcp" && (!e.agentId || !me || e.agentId === me);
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
function pointCursorAt(res: { undone?: boolean, redone?: boolean, step?: { label?: string, at?: string } }, direction: "undo" | "redo") {
  if (!res?.[direction === "undo" ? "undone" : "redone"]) return;
  const state = deps.getState();
  const entry = historyTimeline.find((e) => e.label === res.step?.label && e.at === res.step?.at);
  const ids = (entry?.nodeIds || []).filter((id) => state.nodes[id] && !deps.isPage(id));
  if (ids.length) {
    deps.touch(ids, direction, entry?.target);
  } else {
    const agentId = deps.getMcpStore()?.agent?.id;
    if (agentId && deps.agentCursors.delete(agentId)) deps.emitPresence(false);
  }
}

const stepInfo = (e: HistoryEntry, mine: Mine) => {
  const by = e.source !== "mcp" ? "user" : mine(e) ? "agent" : "another agent";
  return { label: e.label, by, ...(by === "another agent" ? { agent: e.agentName } : {}), at: e.at };
};

function agentUndo(mine: Mine) {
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

function agentRedo(mine: Mine) {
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
function selectiveRevert(entries: HistoryEntry[], { source, tool, target, kind, mine = () => true }: { source: string, tool: string, target: string, kind: string, mine?: Mine }) {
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
  const report: { changed: number, kept?: ReturnType<typeof annotateSkipped>, keptShared?: string[], note?: string } = {
    changed: out.reverted.length,
    ...(out.skipped.length ? { kept: annotateSkipped(out.skipped, entries, mine) } : {}),
    ...(out.metaSkipped.length ? { keptShared: out.metaSkipped } : {}),
  };
  if (report.kept || report.keptShared) report.note = "Some changes were kept because someone else edited them afterwards; see kept";
  return { entryId: historyTimeline[historyCursor].id, report };
}

// Who changed each skipped layer after the reverted steps (for the agent and the dashboard to act on).
function annotateSkipped(skipped: import("./selective-revert.ts").Skipped[], entries: HistoryEntry[], mine: Mine) {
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

function describeSkipped(out: { skipped: import("./selective-revert.ts").Skipped[] }, entries: HistoryEntry[], mine: Mine) {
  const ann = annotateSkipped(out.skipped, entries, mine);
  return ann.length ? ` (${ann.slice(0, 3).map((k) => `${k.layer}${k.editedBy ? ` by ${k.editedBy.join(", ")}` : ""}`).join("; ")})` : "";
}

export function jumpHistory(source: string, targetIndex: number) {
  if (!Number.isInteger(targetIndex) || targetIndex < -1 || targetIndex >= historyTimeline.length) {
    throw new HttpError(400, "Invalid history index");
  }
  if (targetIndex === historyCursor) return { cursor: historyCursor, moved: 0 };
  const moved = Math.abs(targetIndex - historyCursor);
  afterHistoryMove(source, moveHistoryCursor(targetIndex));
  return { cursor: historyCursor, moved };
}

export function undoLastAgentRun(source: string) {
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

export async function restoreCheckpointById(id: string, source: string = "api") {
  const cp = projectCheckpoints.find((c) => c.id === id);
  if (!cp) throw new HttpError(404, `Checkpoint "${id}" not found${didYouMean("checkpoint", id, projectCheckpoints)}`);
  const state = deps.getState();
  const projectId = state.id;
  const oid = cp.commit || (await pendingCommits.get(cp.id));
  if (!oid) throw new HttpError(409, `Checkpoint "${cp.name}" was not saved and can't be restored`);
  const snap = await deps.repoOf(projectId).read(oid);
  if (deps.getState().id !== projectId) throw new HttpError(409, "The open project changed while restoring; try again");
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

export async function restoreCheckpointForMcp(id: string, { force = false }: { force?: boolean } = {}) {
  const cp = projectCheckpoints.find((c) => c.id === id);
  if (cp && !force) {
    // Restoring rolls the whole project back: refuse while that would throw away the user's or another agent's
    // later work, unless the agent was told to.
    const others = editsByOthersSince({ startedAt: cp.at, source: "mcp", agentId: deps.getMcpStore()?.agent?.id || null });
    if (others.count) {
      throw new HttpError(409, `Restoring "${cp.name}" would also discard ${others.count} later edit${others.count === 1 ? "" : "s"} by ${others.who.join(", ")}, so nothing was done. To take back only your own changes use undo; pass force: true only if the user asked to restore the whole project`);
    }
  }
  return restoreCheckpointById(id, "mcp");
}

// ---------------------------------------------------------------------------
// Git remote: push/pull a project's checkpoint repo to GitHub, GitLab, Bitbucket, Gitea, … over HTTPS
// ---------------------------------------------------------------------------
async function refreshRemote(projectId: string) {
  if (deps.getState()?.id !== projectId) return;
  projectRemote = await deps.repoOf(projectId).publicRemote();
  sendHistory();
}

export const gitApi = {
  status: async () => ({ ...(await deps.repoOf(deps.getState().id).publicRemote()), branch: "main", checkpoints: projectCheckpoints.length }),
  connect: async (body: { url?: string, token?: string, username?: string, autoPush?: boolean } = {}) => {
    const id = deps.getState().id;
    const out = await deps.repoOf(id).setRemote({ url: body.url, token: body.token, username: body.username, autoPush: body.autoPush });
    await refreshRemote(id);
    return out;
  },
  disconnect: async () => {
    const id = deps.getState().id;
    const out = await deps.repoOf(id).clearRemote();
    await refreshRemote(id);
    return out;
  },
  push: async () => {
    const id = deps.getState().id;
    try {
      return await deps.repoOf(id).push();
    } finally {
      await refreshRemote(id);
    }
  },
  // Pull brings in checkpoints only; the open document stays as it is until one is restored.
  pull: async () => {
    const id = deps.getState().id;
    try {
      const repo = deps.repoOf(id);
      const res = await repo.pull();
      const before = new Set(projectCheckpoints.map((c) => c.id));
      const list = await repo.list();
      if (deps.getState().id === id) projectCheckpoints = list;
      return { ...res, added: list.filter((c) => !before.has(c.id)).map(({ id: cid, name, at }) => ({ id: cid, name, at })) };
    } finally {
      await refreshRemote(id);
    }
  },
};

// After a checkpoint commit: push in the background when the project's remote asks for it.
async function autoPush(projectId: string) {
  const repo = deps.repoOf(projectId);
  const cfg = await repo.readRemote();
  if (!cfg?.autoPush || !cfg.token) return;
  try {
    await repo.push();
  } catch (err) {
    console.error(`[weft] auto-push failed: ${errorMessage(err)}`);
  }
  await refreshRemote(projectId).catch(() => {});
}

// ---------------------------------------------------------------------------
// Activity sessions
// ---------------------------------------------------------------------------
export function setSessionTitle(text: unknown) {
  const title = cleanName(text, "");
  if (!title) throw new HttpError(400, "Session title cannot be empty");
  // The calling agent's own session: another agent's title must not overwrite it.
  const agentId = deps.getMcpStore()?.agent?.id || null;
  const last = [...projectSessions].reverse().find((x) => x.source === "mcp" && (x.agentId ?? null) === agentId);
  const now = Date.now();
  if (last && !last.reverted && (last.live || now - Date.parse(last.updatedAt) < SESSION_GAP_MS * 2)) {
    last.title = title;
    deps.saveSessions();
    sendActivity();
    return { title, sessionId: last.id };
  }
  pendingSessionTitles.set(agentId, title);
  return { title, pending: true };
}

// The author test for a session's steps: you, or that one agent session.
const sessionAuthor = (session: { source: string, agentId?: string | null }): Mine => (e) => e.source === session.source && (session.source !== "mcp" || !session.agentId || e.agentId === session.agentId);

// This session's own steps still in the undo history (oldest first), minus steps already taken back by an undo that
// wasn't redone, and minus the undo / redo / revert steps themselves.
function sessionSteps(session: ActivitySession) {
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
function editsByOthersSince(session: { startedAt: string, source: string, agentId?: string | null }) {
  const start = Date.parse(session.startedAt);
  const sameAuthor = sessionAuthor(session);
  const later = historyTimeline.slice(0, historyCursor + 1).filter((e) => Date.parse(e.at) >= start && !sameAuthor(e));
  const who = [...new Set(later.map((e) => (e.source === "mcp" ? e.agentName || "another agent" : "you")))];
  return { count: later.length, who };
}

export async function revertActivitySession(sid: string, body: { mode?: string, force?: boolean }, source: string) {
  let targetProject = null;
  let targetSession = null;
  for (const p of deps.getWorkspaceProjects()) {
    const list = await deps.sessionsOf(p.id);
    const found = list.find((s) => s.id === sid);
    if (found) { targetProject = p.id; targetSession = found; break; }
  }
  if (!targetSession || !targetProject) throw new HttpError(404, `Session "${sid}" not found`);
  if (deps.getState().id !== targetProject) await deps.openProject(targetProject, source);
  const markReverted = () => {
    const activeSession = projectSessions.find((s) => s.id === sid);
    if (!activeSession) return;
    activeSession.reverted = true;
    activeSession.live = false;
    deps.saveSessions();
    sendActivity();
  };

  // Default: take back only this session's own changes and keep everything anyone else did since.
  if (body?.mode !== "restore") {
    const steps = sessionSteps(targetSession);
    if (steps.length) {
      const author = sessionAuthor(targetSession);
      const res = selectiveRevert(steps, {
        source, tool: "Revert session", kind: "session-revert", mine: author,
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
  if (!body?.force) {
    const others = editsByOthersSince(targetSession);
    if (others.count) {
      const err = new HttpError(409, `Restoring to before this session also discards ${others.count} later edit${others.count === 1 ? "" : "s"} by ${others.who.join(", ")}`);
      err.details = { othersEdits: others.count, othersWho: others.who };
      throw err;
    }
  }
  const restored = await restoreCheckpointById(targetSession.checkpointId, source);
  markReverted();
  return { ok: true, mode: "restore", restored };
}
