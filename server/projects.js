// Workspace and project lifecycle: workspace.json, project CRUD, preview snapshots, disk queue and throttled writes.
// The server calls setupProjects() once with history/broadcast hooks.
import { randomBytes } from "node:crypto";
import { existsSync } from "node:fs";
import fs from "node:fs/promises";
import path from "node:path";
import { CheckpointRepo } from "./checkpoint-store.js";
import { renameWithRetry } from "./fonts.js";
import { HttpError, ID_RE, cleanName, didYouMean, emptyProject, emptyRootCss, errorMessage, newId, normalizeProject } from "./model.js";

/**
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").Layer} Layer
 * @typedef {import("./types.js").Workspace} Workspace
 * @typedef {import("./types.js").ProjectMeta} ProjectMeta
 * @typedef {import("./types.js").ActivitySession} ActivitySession
 * @typedef {import("./checkpoint-store.js").Checkpoint} Checkpoint
 * @typedef {{
 *   dataDir: string,
 *   persistThrottleMs: number,
 *   projectColors: string[],
 *   getState: () => Doc,
 *   setState: (doc: Doc) => void,
 *   getProjectSessions: () => ActivitySession[],
 *   getPresenceSize: () => number,
 *   stashHistoryOnClose: (prevDoc: Doc) => void,
 *   prepareProjectHistory: (id: string, doc: Doc) => () => Promise<void>,
 *   dropClosedHistory: (id: string) => void,
 *   makeCheckpointEntry: (name: string, opts?: { auto?: boolean, kind?: string, doc?: Doc, historyId?: string | null }) => Checkpoint,
 *   commitCheckpoint: (projectId: string, cp: Checkpoint, doc: Doc) => Promise<string>,
 *   onProjectOpened: () => void,
 *   broadcast: (source: string) => void,
 *   broadcastPatch: (source: string, ids: Iterable<string>, baseVersion?: number) => void,
 *   sendEvent: (event: string, data: unknown) => void,
 *   sendHistory: () => void,
 *   sendActivity: () => void,
 * }} ProjectDeps
 */

/** @type {ProjectDeps} */
let deps;
let PROJECTS_DIR = "";
let WORKSPACE_FILE = "";
let LEGACY_FILE = "";

/** @param {ProjectDeps} d */
export function setupProjects(d) {
  deps = d;
  PROJECTS_DIR = path.join(d.dataDir, "projects");
  WORKSPACE_FILE = path.join(d.dataDir, "workspace.json");
  LEGACY_FILE = path.join(d.dataDir, "canvas.json");
}

/** @type {Workspace} */
let workspace = { activeProjectId: null, projects: [] };
/** @type {Promise<void>} */
let diskQueue = Promise.resolve();
/** @type {Map<string, ActivitySession[]>} projectId -> sessions, for projects that aren't open */
const sessionsCache = new Map();
/** @type {Map<string, CheckpointRepo>} projectId -> CheckpointRepo (one git job queue per repo) */
const repos = new Map();
/** @type {Map<string, { file: string, getText: () => string | null }>} */
const pendingWrites = new Map();
/** @type {NodeJS.Timeout | null} */
let flushTimer = null;
/** @type {Map<string, string[]>} */
const pendingLogLines = new Map();
/** @type {Map<string, { key: string, data: ReturnType<typeof buildPreview> }>} */
const previewCache = new Map();

export const getWorkspaceProjects = () => workspace.projects;
export const cacheSessions = (/** @type {string} */ id, /** @type {ActivitySession[]} */ list) => { sessionsCache.set(id, list); };
export const deleteCachedSessions = (/** @type {string} */ id) => { sessionsCache.delete(id); };

/** @param {string} id */
export const projectFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.json`);
};
// Before checkpoints moved to git they were stored here, snapshots included; read once to migrate.
/** @param {string} id */
export const legacyCheckpointFile = (id) => {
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
/** @param {string} id @returns {CheckpointRepo} */
export function repoOf(id) {
  let repo = repos.get(id);
  if (!repo) {
    repo = new CheckpointRepo(repoDir(id), remoteFile(id));
    repos.set(id, repo);
  }
  return repo;
}
/** @param {string} id */
const sessionsFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.sessions.json`);
};
// Append-only edit log: one JSON line per history step ({ id, at, source, tool, target, label, nodeIds }), no patches.
// It answers "when did this layer change?" across restarts; undo/redo still only use the in-memory timeline.
/** @param {string} id */
export const historyLogFile = (id) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.history.jsonl`);
};
/** @param {string} id @returns {ProjectMeta} */
export const metaOf = (id) => {
  const m = workspace.projects.find((p) => p.id === id);
  if (!m) throw new HttpError(404, `Project "${id}" not found${didYouMean("project", id, workspace.projects)}`);
  return m;
};

/** @param {string} file @param {string | Buffer} text */
export async function writeAtomic(file, text) {
  const tmp = `${file}.${process.pid}.${randomBytes(2).toString("hex")}.tmp`;
  await fs.writeFile(tmp, text, "utf8");
  await renameWithRetry(tmp, file);
}

// All disk writes are serialized so files are never written concurrently.
/** @param {() => Promise<unknown>} job @returns {Promise<void>} */
export function queueDisk(job) {
  diskQueue = diskQueue.then(job).then(() => {}, (err) => console.error("[weft] write failed:", err.message));
  return diskQueue;
}

// Throttled writes: a burst of edits to the same file becomes one write. `getText` runs at flush time so the
// latest content is written; returning null skips the write. flushWrites() runs before anything reads these
// files back or switches project, and on shutdown.
/** @param {string} key @param {string} file @param {() => string | null} getText */
export function scheduleWrite(key, file, getText) {
  pendingWrites.set(key, { file, getText });
  if (deps.persistThrottleMs <= 0) return flushWrites();
  if (!flushTimer) flushTimer = setTimeout(flushWrites, deps.persistThrottleMs);
  return diskQueue;
}
/** @param {string} id @param {Record<string, unknown>} entry */
export function scheduleLogAppend(id, entry) {
  const line = JSON.stringify(entry);
  pendingLogLines.set(id, [...(pendingLogLines.get(id) || []), line]);
  if (deps.persistThrottleMs <= 0) return flushWrites();
  if (!flushTimer) flushTimer = setTimeout(flushWrites, deps.persistThrottleMs);
  return diskQueue;
}
export function flushWrites() {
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

export const saveWorkspace = () => {
  const text = JSON.stringify(workspace, null, 2);
  return queueDisk(() => writeAtomic(WORKSPACE_FILE, text));
};
export const saveSessions = (id = deps.getState().id, list = deps.getProjectSessions()) =>
  scheduleWrite(`sessions:${id}`, sessionsFile(id), () => JSON.stringify(list));

// A project's sessions: the open project's live list, or the cached / on-disk list of another project.
/** @param {string} id @returns {Promise<ActivitySession[]>} */
export async function sessionsOf(id) {
  if (id === deps.getState()?.id) return deps.getProjectSessions();
  return storedSessions(id);
}
/** @param {string} id @returns {Promise<ActivitySession[]>} */
export async function storedSessions(id) {
  if (!sessionsCache.has(id)) {
    /** @type {unknown} */
    const list = await readJsonSafe(sessionsFile(id), /** @type {unknown} */ ([]));
    sessionsCache.set(id, Array.isArray(list) ? list.filter((x) => x && x.id) : []);
  }
  return sessionsCache.get(id) || [];
}

/** @template T @param {string} file @param {T} fallback @returns {Promise<T>} */
export async function readJsonSafe(file, fallback) {
  try {
    return JSON.parse(await fs.readFile(file, "utf8"));
  } catch {
    return fallback;
  }
}

/** @param {Doc} [doc] */
export function layerCountOf(doc = deps.getState()) {
  if (!doc) return 0;
  return Math.max(0, Object.keys(doc.nodes).length - doc.pages.length);
}

/** @param {Doc} doc */
function projectSummary(doc) {
  const pages = doc.pages.length;
  const artboards = doc.pages.reduce((a, pid) => a + (doc.nodes[pid]?.children?.length || 0), 0);
  const layers = layerCountOf(doc);
  const bg = doc.nodes[doc.rootId]?.styles?.backgroundColor || "#eef2f6";
  return { pages, artboards, layers, bg };
}

/** @param {Doc} doc */
function buildPreview(doc) {
  const page = doc.nodes[doc.rootId] || doc.nodes[doc.pages[0]];
  const bg = page?.styles?.backgroundColor || "#eef2f6";
  const sorted = [...(page?.children || [])].sort((a, b) => {
    const sa = doc.nodes[a]?.styles || {}, sb = doc.nodes[b]?.styles || {};
    const ya = Math.round((parseFloat(sa.top) || 0) / 300), yb = Math.round((parseFloat(sb.top) || 0) / 300);
    return ya !== yb ? ya - yb : (parseFloat(sa.left) || 0) - (parseFloat(sb.left) || 0);
  });
  /** @type {Record<string, Layer>} */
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
export async function projectPreview(id) {
  const meta = metaOf(id);
  const key = `${meta.updatedAt}:${meta.bg || ""}`;
  const cached = previewCache.get(id);
  if (cached?.key === key) return cached.data;
  const state = deps.getState();
  const doc = state?.id === id ? state : await readProject(id);
  const data = buildPreview(doc);
  if (previewCache.size > 40) previewCache.delete(/** @type {string} */ (previewCache.keys().next().value));
  previewCache.set(id, { key, data });
  return data;
}

export function persist({ touchUpdatedAt = true } = {}) {
  const state = deps.getState();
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
  scheduleWrite(`project:${id}`, projectFile(id), () => (deps.getState()?.id === id ? JSON.stringify(deps.getState()) : null));
  const out = scheduleWrite("workspace", WORKSPACE_FILE, () => JSON.stringify(workspace, null, 2));
  deps.sendEvent("projects", { projects: projectList() });
  return out;
}

export function projectList() {
  const state = deps.getState();
  const hasEditing = deps.getPresenceSize() > 0;
  return [...workspace.projects]
    .sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)))
    .map((p) => ({
      ...p,
      accentColor: p.accentColor || deps.projectColors[0],
      active: p.id === state?.id,
      agentEditing: p.id === state?.id && hasEditing,
    }));
}

export async function loadWorkspace() {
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
      workspace.projects.push({ id, name: doc.name, accentColor: deps.projectColors[0], createdAt: now, updatedAt: now, ...projectSummary(doc) });
      workspace.activeProjectId = id;
      await fs.rename(LEGACY_FILE, `${LEGACY_FILE}.migrated`);
    }
  }
  workspace.projects = workspace.projects.filter((p) => ID_RE.test(p.id) && existsSync(projectFile(p.id)));
  let backfilled = false;
  workspace.projects.forEach((p, idx) => {
    if (!p.accentColor) {
      p.accentColor = deps.projectColors[idx % deps.projectColors.length];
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
  const first = workspace.projects.reduce((/** @type {ProjectMeta | null} */ a, p) => (!a || String(p.createdAt) < String(a.createdAt) ? p : a), null);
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
  for (const p of /** @type {ProjectMeta[]} */ ([...new Set([active, ...workspace.projects].filter(Boolean))])) {
    try {
      await openProject(p.id, "init");
      return;
    } catch (err) {
      console.error(`[weft] could not open project "${p.name}" (${p.id}): ${errorMessage(err)}`);
    }
  }
  await createProject("Untitled", { open: true, source: "init", placeholder: true });
}

/** @param {string} id @returns {Promise<Doc>} */
export async function readProject(id) {
  const meta = metaOf(id);
  const state = deps.getState();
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

/** @param {string} id @param {string} [source] @returns {Promise<Doc>} */
export async function openProject(id, source = "api") {
  metaOf(id);
  const state = deps.getState();
  if (state?.id === id) return state;
  const doc = await readProject(id);
  if (state) {
    flushWrites();
    deps.stashHistoryOnClose(state);
  }
  const loadExtras = deps.prepareProjectHistory(id, doc);
  deps.setState(doc);
  await loadExtras();
  deps.onProjectOpened();
  workspace.activeProjectId = id;
  await saveWorkspace();
  deps.broadcast(source);
  deps.sendEvent("projects", { projects: projectList() });
  deps.sendHistory();
  deps.sendActivity();
  return doc;
}

// The startup "Untitled" project exists only so the editor always has something open. It is a placeholder until it is
// edited or renamed; the first project the user creates replaces it, so it doesn't linger as an empty extra card.
/** @param {string} keepId @param {string} source */
export async function dropPlaceholders(keepId, source) {
  for (const p of [...workspace.projects]) {
    if (p.placeholder && p.id !== keepId && workspace.projects.length > 1) await deleteProject(p.id, source);
  }
}

/** @param {unknown} name @param {{ open?: boolean, source?: string, placeholder?: boolean }} [opts] */
export async function createProject(name, { open = true, source = "api", placeholder = false } = {}) {
  const id = newId();
  const doc = emptyProject(id, cleanName(name, "Untitled"));
  const now = new Date().toISOString();
  const initCp = deps.makeCheckpointEntry("Project created", { auto: true, kind: "init", doc, historyId: null });
  await queueDisk(async () => {
    await writeAtomic(projectFile(id), JSON.stringify(doc));
    await writeAtomic(sessionsFile(id), JSON.stringify([]));
  });
  await deps.commitCheckpoint(id, initCp, doc);
  sessionsCache.set(id, []);
  const accentColor = deps.projectColors[workspace.projects.length % deps.projectColors.length];
  workspace.projects.push({ id, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...(placeholder && { placeholder: true }), ...projectSummary(doc) });
  await saveWorkspace();
  if (open) await openProject(id, source);
  else deps.sendEvent("projects", { projects: projectList() });
  if (!placeholder) await dropPlaceholders(id, source);
  return { id, name: doc.name };
}

/** @param {string} id @param {unknown} name @param {string} [source] */
export async function renameProject(id, name, source = "api") {
  const meta = metaOf(id);
  meta.name = cleanName(name, meta.name);
  delete meta.placeholder;
  meta.updatedAt = new Date().toISOString();
  const state = deps.getState();
  if (state.id === id) {
    state.name = meta.name;
    persist();
    deps.broadcastPatch(source, []);
  } else {
    const doc = await readProject(id);
    doc.name = meta.name;
    await queueDisk(() => writeAtomic(projectFile(id), JSON.stringify(doc)));
    await saveWorkspace();
  }
  deps.sendEvent("projects", { projects: projectList() });
  deps.sendActivity();
  return { id, name: meta.name };
}

/** @param {string} id @param {unknown} [name] */
export async function duplicateProject(id, name) {
  const doc = await readProject(id);
  const copyId = newId();
  doc.id = copyId;
  doc.name = cleanName(name, uniqueProjectName(`${metaOf(id).name} copy`));
  const now = new Date().toISOString();
  const initCp = deps.makeCheckpointEntry("Project created", { auto: true, kind: "init", doc, historyId: null });
  await queueDisk(async () => {
    await writeAtomic(projectFile(copyId), JSON.stringify(doc));
    await writeAtomic(sessionsFile(copyId), JSON.stringify([]));
  });
  await deps.commitCheckpoint(copyId, initCp, doc);
  sessionsCache.set(copyId, []);
  const accentColor = deps.projectColors[workspace.projects.length % deps.projectColors.length];
  workspace.projects.push({ id: copyId, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...projectSummary(doc) });
  await saveWorkspace();
  deps.sendEvent("projects", { projects: projectList() });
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
export async function deleteProject(id, source = "api") {
  metaOf(id);
  if (workspace.projects.length === 1) throw new HttpError(400, "Cannot delete the only project");
  // Switch away first so there is never a moment without an open project (requests and timers read `state`).
  if (deps.getState().id === id) {
    // There is another project: the only one can't be deleted (checked above).
    const next = /** @type {ProjectMeta} */ (projectList().find((p) => p.id !== id));
    await openProject(next.id, source);
  }
  workspace.projects = workspace.projects.filter((p) => p.id !== id);
  previewCache.delete(id);
  sessionsCache.delete(id);
  deps.dropClosedHistory(id);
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
  deps.sendEvent("projects", { projects: projectList() });
  deps.sendActivity();
  return { deleted: id };
}
