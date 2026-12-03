// Workspace and project lifecycle: workspace.json, project CRUD, preview snapshots, disk queue and throttled writes.
// The server calls setupProjects() once with history/broadcast hooks.
import { randomBytes } from "node:crypto";
import { existsSync } from "node:fs";
import fs from "node:fs/promises";
import path from "node:path";
import { CheckpointRepo } from "./checkpoint-store.ts";
import { renameWithRetry } from "./fonts.ts";
import { HttpError, ID_RE, cleanName, didYouMean, emptyProject, emptyRootCss, errorMessage, newId, normalizeProject } from "./model.ts";
import type { Doc, Layer, Workspace, ProjectMeta, ActivitySession } from "./types.ts";
import type { Checkpoint } from "./checkpoint-store.ts";

export type ProjectDeps = {
  dataDir: string,
  persistThrottleMs: number,
  projectColors: string[],
  getState: () => Doc,
  setState: (doc: Doc) => void,
  getProjectSessions: () => ActivitySession[],
  getPresenceSize: () => number,
  stashHistoryOnClose: (prevDoc: Doc) => void,
  prepareProjectHistory: (id: string, doc: Doc) => () => Promise<void>,
  dropClosedHistory: (id: string) => void,
  makeCheckpointEntry: (name: string, opts?: { auto?: boolean, kind?: string, doc?: Doc, historyId?: string | null }) => Checkpoint,
  commitCheckpoint: (projectId: string, cp: Checkpoint, doc: Doc) => Promise<string>,
  onProjectOpened: () => void,
  broadcast: (source: string) => void,
  broadcastPatch: (source: string, ids: Iterable<string>, baseVersion?: number) => void,
  sendEvent: (event: string, data: unknown) => void,
  sendHistory: () => void,
  sendActivity: (opts?: { immediate?: boolean }) => void,
};

let deps: ProjectDeps;
let PROJECTS_DIR = "";
let WORKSPACE_FILE = "";
let LEGACY_FILE = "";

let workspace: Workspace = { activeProjectId: null, projects: [] };
let diskQueue: Promise<void> = Promise.resolve();
const sessionsCache: Map<string, ActivitySession[]> = new Map();
const sortedSessionsCache: Map<string, ActivitySession[]> = new Map();
const sessionsGen: Map<string, number> = new Map();
const repos: Map<string, CheckpointRepo> = new Map();
const pendingWrites: Map<string, { file: string, getText: () => string | null }> = new Map();
let flushTimer: NodeJS.Timeout | null = null;
const pendingLogLines: Map<string, string[]> = new Map();
const previewCache: Map<string, { key: string, data: ReturnType<typeof buildPreview> }> = new Map();
let dirtySummaryProjectId: string | null = null;
let pendingProjectsBroadcast = false;

export function setupProjects(d: ProjectDeps) {
  clearTimeout(flushTimer ?? undefined);
  flushTimer = null;
  pendingWrites.clear();
  pendingLogLines.clear();
  sessionsCache.clear();
  sortedSessionsCache.clear();
  sessionsGen.clear();
  repos.clear();
  previewCache.clear();
  workspace = { activeProjectId: null, projects: [] };
  diskQueue = Promise.resolve();
  dirtySummaryProjectId = null;
  pendingProjectsBroadcast = false;
  deps = d;
  PROJECTS_DIR = path.join(d.dataDir, "projects");
  WORKSPACE_FILE = path.join(d.dataDir, "workspace.json");
  LEGACY_FILE = path.join(d.dataDir, "canvas.json");
}

function invalidateSortedSessions(id: string) {
  sortedSessionsCache.delete(id);
  sessionsGen.set(id, (sessionsGen.get(id) || 0) + 1);
}

export const getWorkspaceProjects = () => workspace.projects;
export const cacheSessions = (id: string, list: ActivitySession[]) => {
  sessionsCache.set(id, list);
  invalidateSortedSessions(id);
};
export const deleteCachedSessions = (id: string) => {
  sessionsCache.delete(id);
  invalidateSortedSessions(id);
};

export const projectFile = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.json`);
};
// Before checkpoints moved to git they were stored here, snapshots included; read once to migrate.
export const legacyCheckpointFile = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.checkpoints.json`);
};
const repoDir = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.git`);
};
// Git remote settings and token for a project. Kept outside the repo so they are never pushed.
const remoteFile = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.remote.json`);
};
export function repoOf(id: string): CheckpointRepo {
  let repo = repos.get(id);
  if (!repo) {
    repo = new CheckpointRepo(repoDir(id), remoteFile(id));
    repos.set(id, repo);
  }
  return repo;
}
const sessionsFile = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.sessions.json`);
};
// Append-only edit log: one JSON line per history step ({ id, at, source, tool, target, label, nodeIds }), no patches.
// It answers "when did this layer change?" across restarts; undo/redo still only use the in-memory timeline.
export const historyLogFile = (id: string) => {
  if (!ID_RE.test(id)) throw new HttpError(400, "Invalid project id");
  return path.join(PROJECTS_DIR, `${id}.history.jsonl`);
};
export const metaOf = (id: string): ProjectMeta => {
  const m = workspace.projects.find((p) => p.id === id);
  if (!m) throw new HttpError(404, `Project "${id}" not found${didYouMean("project", id, workspace.projects)}`);
  return m;
};

export async function writeAtomic(file: string, text: string | Buffer) {
  const tmp = `${file}.${process.pid}.${randomBytes(2).toString("hex")}.tmp`;
  await fs.writeFile(tmp, text, "utf8");
  await renameWithRetry(tmp, file);
}

// All disk writes are serialized so files are never written concurrently.
export function queueDisk(job: () => Promise<unknown>): Promise<void> {
  diskQueue = diskQueue.then(job).then(() => {}, (err) => console.error("[weft] write failed:", err.message));
  return diskQueue;
}

function refreshActiveProjectMeta() {
  const state = deps.getState();
  if (!state || dirtySummaryProjectId !== state.id) {
    dirtySummaryProjectId = null;
    return;
  }
  const meta = workspace.projects.find((p) => p.id === state.id);
  if (meta) Object.assign(meta, projectSummary(state));
  dirtySummaryProjectId = null;
}

function emitProjects() {
  pendingProjectsBroadcast = false;
  deps.sendEvent("projects", { projects: projectList() });
}

// Throttled writes: a burst of edits to the same file becomes one write. `getText` runs at flush time so the
// latest content is written; returning null skips the write. flushWrites() runs before anything reads these
// files back or switches project, and on shutdown.
export function scheduleWrite(key: string, file: string, getText: () => string | null) {
  pendingWrites.set(key, { file, getText });
  if (deps.persistThrottleMs <= 0) return flushWrites();
  if (!flushTimer) {
    flushTimer = setTimeout(flushWrites, deps.persistThrottleMs);
    flushTimer.unref?.();
  }
  return diskQueue;
}
export function scheduleLogAppend(id: string, entry: Record<string, unknown>) {
  const line = JSON.stringify(entry);
  pendingLogLines.set(id, [...(pendingLogLines.get(id) || []), line]);
  if (deps.persistThrottleMs <= 0) return flushWrites();
  if (!flushTimer) {
    flushTimer = setTimeout(flushWrites, deps.persistThrottleMs);
    flushTimer.unref?.();
  }
  return diskQueue;
}
export function flushWrites() {
  clearTimeout(flushTimer ?? undefined);
  flushTimer = null;
  refreshActiveProjectMeta();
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
  if (pendingProjectsBroadcast) emitProjects();
  return diskQueue;
}

export const saveWorkspace = () => {
  const text = JSON.stringify(workspace, null, 2);
  return queueDisk(() => writeAtomic(WORKSPACE_FILE, text));
};
export const saveSessions = (id = deps.getState().id, list = deps.getProjectSessions()) => {
  invalidateSortedSessions(id);
  return scheduleWrite(`sessions:${id}`, sessionsFile(id), () => JSON.stringify(list));
};

// A project's sessions: the open project's live list, or the cached / on-disk list of another project.
export async function sessionsOf(id: string): Promise<ActivitySession[]> {
  if (id === deps.getState()?.id) return deps.getProjectSessions();
  return storedSessions(id);
}
export async function storedSessions(id: string): Promise<ActivitySession[]> {
  if (!sessionsCache.has(id)) {
    const list: unknown = await readJsonSafe(sessionsFile(id), (([]) as unknown));
    sessionsCache.set(id, Array.isArray(list) ? list.filter((x) => x && x.id) : []);
  }
  return sessionsCache.get(id) || [];
}
export async function sortedSessionsOf(id: string): Promise<ActivitySession[]> {
  const cached = sortedSessionsCache.get(id);
  if (cached) return cached;
  const gen = sessionsGen.get(id) || 0;
  const raw = id === deps.getState()?.id ? deps.getProjectSessions() : await storedSessions(id);
  const sorted = raw
    .filter((s) => s && s.id)
    .sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)))
    .slice(0, 50);
  if ((sessionsGen.get(id) || 0) === gen) sortedSessionsCache.set(id, sorted);
  return sorted;
}

export async function readJsonSafe<T>(file: string, fallback: T): Promise<T> {
  try {
    return JSON.parse(await fs.readFile(file, "utf8"));
  } catch {
    return fallback;
  }
}

export function layerCountOf(doc: Doc = deps.getState()) {
  if (!doc) return 0;
  return Math.max(0, Object.keys(doc.nodes).length - doc.pages.length);
}

function projectSummary(doc: Doc) {
  const pages = doc.pages.length;
  const artboards = doc.pages.reduce((a, pid) => a + (doc.nodes[pid]?.children?.length || 0), 0);
  const layers = layerCountOf(doc);
  const bg = doc.nodes[doc.rootId]?.styles?.backgroundColor || "#eef2f6";
  return { pages, artboards, layers, bg };
}

function buildPreview(doc: Doc) {
  const page = doc.nodes[doc.rootId] || doc.nodes[doc.pages[0]];
  const bg = page?.styles?.backgroundColor || "#eef2f6";
  const sorted = [...(page?.children || [])].sort((a, b) => {
    const sa = doc.nodes[a]?.styles || {}, sb = doc.nodes[b]?.styles || {};
    const ya = Math.round((parseFloat(sa.top) || 0) / 300), yb = Math.round((parseFloat(sb.top) || 0) / 300);
    return ya !== yb ? ya - yb : (parseFloat(sa.left) || 0) - (parseFloat(sb.left) || 0);
  });
  const nodes: Record<string, Layer> = {};
  const rootIds: string[] = [];
  let total = 0;
  const copySub = (id: string): void => {
    const n = doc.nodes[id];
    if (!n) return;
    nodes[id] = n;
    total += 1;
    for (const c of n.children) copySub(c);
  };
  const countSub = (id: string): number => 1 + (doc.nodes[id]?.children || []).reduce((a, c) => a + countSub(c), 0);
  for (const id of sorted) {
    if (rootIds.length >= 6) break;
    const sz = countSub(id);
    if (rootIds.length > 0 && total + sz > 600) continue;
    copySub(id);
    rootIds.push(id);
  }
  return { bg, rootIds, nodes, rootCss: doc.rootCss || emptyRootCss() };
}

export async function projectPreview(id: string) {
  const meta = metaOf(id);
  const key = `${meta.updatedAt}:${meta.bg || ""}`;
  const cached = previewCache.get(id);
  if (cached?.key === key) return cached.data;
  const state = deps.getState();
  const doc = state?.id === id ? state : await readProject(id);
  const data = buildPreview(doc);
  if (previewCache.size > 40) previewCache.delete((previewCache.keys().next().value as string));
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
    dirtySummaryProjectId = id;
  }
  previewCache.delete(id);
  pendingProjectsBroadcast = true;
  scheduleWrite(`project:${id}`, projectFile(id), () => (deps.getState()?.id === id ? JSON.stringify(deps.getState()) : null));
  return scheduleWrite("workspace", WORKSPACE_FILE, () => JSON.stringify(workspace, null, 2));
}

export function projectList() {
  refreshActiveProjectMeta();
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
  const first = workspace.projects.reduce((a: ProjectMeta | null, p) => (!a || String(p.createdAt) < String(a.createdAt) ? p : a), null);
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
  for (const p of (([...new Set([active, ...workspace.projects].filter(Boolean))]) as ProjectMeta[])) {
    try {
      await openProject(p.id, "init");
      return;
    } catch (err) {
      console.error(`[weft] could not open project "${p.name}" (${p.id}): ${errorMessage(err)}`);
    }
  }
  await createProject("Untitled", { open: true, source: "init", placeholder: true });
}

export async function readProject(id: string): Promise<Doc> {
  const meta = metaOf(id);
  const state = deps.getState();
  if (state?.id === id) return structuredClone(state);
  await flushWrites();
  let raw;
  try {
    raw = JSON.parse(await fs.readFile(projectFile(id), "utf8"));
  } catch (err) {
    throw new HttpError(422, `Project "${meta.name}" could not be read (${(err as NodeJS.ErrnoException).code === "ENOENT" ? "file missing" : "file is corrupt"})`);
  }
  return normalizeProject(raw, { id, name: meta.name, warnings: [] });
}

export async function openProject(id: string, source: string = "api"): Promise<Doc> {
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
  emitProjects();
  deps.sendHistory();
  deps.sendActivity({ immediate: true });
  return doc;
}

// The startup "Untitled" project exists only so the editor always has something open. It is a placeholder until it is
// edited or renamed; the first project the user creates replaces it, so it doesn't linger as an empty extra card.
export async function dropPlaceholders(keepId: string, source: string) {
  for (const p of [...workspace.projects]) {
    if (p.placeholder && p.id !== keepId && workspace.projects.length > 1) await deleteProject(p.id, source);
  }
}

export async function createProject(name: unknown, { open = true, source = "api", placeholder = false }: { open?: boolean, source?: string, placeholder?: boolean } = {}) {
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
  sortedSessionsCache.set(id, []);
  const accentColor = deps.projectColors[workspace.projects.length % deps.projectColors.length];
  workspace.projects.push({ id, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...(placeholder && { placeholder: true }), ...projectSummary(doc) });
  await saveWorkspace();
  if (open) await openProject(id, source);
  else emitProjects();
  if (!placeholder) await dropPlaceholders(id, source);
  return { id, name: doc.name };
}

export async function renameProject(id: string, name: unknown, source: string = "api") {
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
  emitProjects();
  deps.sendActivity({ immediate: true });
  return { id, name: meta.name };
}

export async function duplicateProject(id: string, name?: unknown) {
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
  sortedSessionsCache.set(copyId, []);
  const accentColor = deps.projectColors[workspace.projects.length % deps.projectColors.length];
  workspace.projects.push({ id: copyId, name: doc.name, accentColor, createdAt: now, updatedAt: now, ...projectSummary(doc) });
  await saveWorkspace();
  emitProjects();
  return { id: copyId, name: doc.name };
}

// "Main copy", then "Main copy 2", "Main copy 3", … so duplicates stay tell-apart in lists.
function uniqueProjectName(base: string) {
  const taken = new Set(workspace.projects.map((p) => p.name));
  if (!taken.has(base)) return base;
  let i = 2;
  while (taken.has(`${base} ${i}`)) i += 1;
  return `${base} ${i}`;
}

export async function deleteProject(id: string, source: string = "api") {
  metaOf(id);
  // The editor always needs an open project. When deleting the only remaining card we
  // empty the workspace and reseed a fresh Untitled placeholder (same fallback loadWorkspace
  // uses on first boot), so the dashboard never lands on a dead state.
  const isLast = workspace.projects.length === 1 && workspace.projects[0].id === id;
  // Switch away first so there is never a moment without an open project (requests and timers read `state`).
  if (deps.getState().id === id) {
    const next = projectList().find((p) => p.id !== id);
    if (next) await openProject(next.id, source);
  }
  workspace.projects = workspace.projects.filter((p) => p.id !== id);
  previewCache.delete(id);
  sessionsCache.delete(id);
  invalidateSortedSessions(id);
  sessionsGen.delete(id);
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
  if (isLast) {
    // Don't leave the saved workspace pointing at a project we just deleted; createProject fixes
    // activeProjectId inside openProject, but if we crash between this point and there, the on-disk
    // workspace.json would point at a missing id and only the boot fallback would recover.
    workspace.activeProjectId = null;
    // Reseed an Untitled placeholder and open it; createProject broadcasts the new project list.
    await createProject("Untitled", { open: true, source, placeholder: true });
  } else {
    emitProjects();
  }
  deps.sendActivity({ immediate: true });
  return { deleted: id };
}
