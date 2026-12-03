// Who is on the canvas: each agent's identity (name, colour) per MCP session, the layers agents are working on
// (presence outlines), each agent's live cursor, and the person's selection in the editor. The server calls
// setupPresence() once; it also starts the timer that drops stale outlines and cursors.
import { newId } from "./model.ts";

const CURSOR_TTL_MS = 8_000;
const PRESENCE_TTL = 90_000;
const AGENT_COLORS = ["#d97757", "#0f766e", "#2c7a3f", "#9a5b12", "#7c3aed", "#c2417e"];
// A session that made a request this recently still "owns" its colour and name.
const AGENT_ACTIVE_MS = 30 * 60_000;
const GENERIC_UA_RE = /^(node|undici|node-fetch|axios|curl|wget|python|go-http-client|okhttp|mozilla)/i;
const lastClientNameByUa: Map<string, string> = new Map();

/** The request context of an MCP call (index.ts keeps it in an AsyncLocalStorage). */
export type AgentSession = { id: string, name: string, color: string, seenAt?: number };
export type AgentContext = { agent?: AgentSession, tool?: string, detail?: string } | undefined;
export type Outline = { label: string, agentId: string | null, color: string, at: number };
export type Cursor = { id: string, name: string, color: string, nodeIds: string[], tool: string, detail: string, mode: string, at: number };
export type UiSelection = { ids: string[], at: number };
export type PresenceDeps = {
  getState: () => import("./types.ts").Doc | undefined,
  isPage: (id: string) => boolean,
  agentContext: () => AgentContext,
  projectList: () => unknown,
  getProjectSessions: () => { source: string, live?: boolean }[],
  saveSessions: () => unknown,
  sendActivity: (opts?: { immediate?: boolean }) => unknown,
  sendEvent: (event: string, data: unknown) => void,
};
let deps: PresenceDeps;
export function setupPresence(d: PresenceDeps) {
  deps = d;
  // Outlines and cursors expire on their own; tell the editor when one did.
  setInterval(() => {
    const pBefore = presence.size;
    const cBefore = agentCursors.size;
    const pAfter = presenceList().length;
    const cAfter = agentCursorList().length;
    if (pAfter !== pBefore || cAfter !== cBefore) emitPresence(pBefore > 0 && pAfter === 0);
  }, 1000).unref();
}

export const presence: Map<string, Outline> = new Map();
export const agentSessions: Map<string, AgentSession> = new Map();
export const agentCursors: Map<string, Cursor> = new Map();
let uiSelection: UiSelection = { ids: [], at: 0 };
export const getUiSelection = () => uiSelection;
export const setUiSelection = (sel: UiSelection) => { uiSelection = sel; };

const layerExists = (id: string) => Boolean(deps.getState()?.nodes[id]);

function inferAgentNameFromUa(ua: string | undefined): string | null {
  const s = String(ua || "").trim();
  if (!s) return null;
  if (/antigravity/i.test(s)) return "Antigravity";
  if (/claude/i.test(s)) return "Claude";
  if (/cursor/i.test(s)) return "Cursor";
  if (/windsurf/i.test(s)) return "Windsurf";
  if (/codex/i.test(s)) return "Codex";
  if (/gemini/i.test(s)) return "Gemini";
  if (/vscode|visual\s*studio\s*code/i.test(s)) return "VS Code";
  return null;
}

function friendlyAgentName(raw: unknown) {
  const s = String(raw || "").trim();
  if (!s) return "Agent";
  if (/^claude([_-]?code|[_-]?desktop)?$/i.test(s)) return "Claude";
  if (/antigravity/i.test(s)) return "Antigravity";
  return s.slice(0, 32);
}

// A color no agent active on the canvas right now is using, so agents working side by side never share one. Falls
// back to the colour whose last holder has been idle longest once every color is taken.
function freeAgentColor() {
  const now = Date.now();
  const busy = new Set([...agentSessions.values()].filter((x) => now - (x.seenAt || 0) <= AGENT_ACTIVE_MS).map((x) => x.color));
  const free = AGENT_COLORS.find((c) => !busy.has(c));
  if (free) return free;
  const lastSeen = new Map(AGENT_COLORS.map((c) => [c, 0]));
  for (const x of agentSessions.values()) lastSeen.set(x.color, Math.max(lastSeen.get(x.color) || 0, x.seenAt || 0));
  return [...lastSeen].sort((a, b) => a[1] - b[1])[0][0];
}

// "Claude", then "Claude 2", "Claude 3", … while other active sessions already use the name, so two agents in the
// same canvas can be told apart by label as well as by color.
function distinctAgentName(base: string) {
  const now = Date.now();
  const taken = new Set([...agentSessions.values()].filter((x) => now - (x.seenAt || 0) <= AGENT_ACTIVE_MS).map((x) => x.name));
  if (!taken.has(base)) return base;
  let i = 2;
  while (taken.has(`${base} ${i}`)) i += 1;
  return `${base} ${i}`;
}

// Who is calling. The MCP endpoint is stateless, so the server hands every client its own Mcp-Session-Id on
// initialize (see the /mcp handler); clients send it back on each request. Without it, every instance of the same
// client (same User-Agent) would be one agent: one color, and each could undo the others' steps.
export function agentFromRequest(req: { get: (header: string) => string | undefined }, initClientName: string | null = null, issuedKey: string | null = null): AgentSession {
  const ua = req.get("user-agent") || "";
  const explicitName = initClientName || req.get("x-weft-client-name") || null;
  if (initClientName && ua && !GENERIC_UA_RE.test(ua)) {
    lastClientNameByUa.set(ua, initClientName);
    if (lastClientNameByUa.size > 100) {
      const oldest = lastClientNameByUa.keys().next().value;
      if (oldest !== undefined) lastClientNameByUa.delete(oldest);
    }
  }
  const resolvedName = explicitName || inferAgentNameFromUa(ua) || (ua && !GENERIC_UA_RE.test(ua) ? lastClientNameByUa.get(ua) || null : null);
  const key = req.get("x-weft-client") || issuedKey || req.get("mcp-session-id") || ua || "mcp-default";
  let sess = agentSessions.get(key);
  if (!sess) {
    sess = {
      id: newId(),
      name: distinctAgentName(friendlyAgentName(resolvedName)),
      color: freeAgentColor(),
      seenAt: Date.now(),
    };
    agentSessions.set(key, sess);
    // Every new MCP session adds one; keep the most recent few hundred so a long-running server doesn't grow forever.
    if (agentSessions.size > 500) {
      const oldest = agentSessions.keys().next().value;
      if (oldest !== undefined) agentSessions.delete(oldest);
    }
  } else {
    agentSessions.delete(key); // most recently used last, so eviction drops idle sessions first
    agentSessions.set(key, sess);
    sess.seenAt = Date.now();
    if (explicitName && friendlyAgentName(explicitName) !== sess.name.replace(/ \d+$/, "")) sess.name = distinctAgentName(friendlyAgentName(explicitName));
  }
  return sess;
}

export function presenceList() {
  const now = Date.now();
  for (const [id, p] of presence) if (now - p.at > PRESENCE_TTL || !layerExists(id)) presence.delete(id);
  return [...presence].map(([id, p]) => ({ id, label: p.label, color: p.color }));
}

function agentCursorList() {
  const now = Date.now();
  const out: Cursor[] = [];
  for (const [id, c] of agentCursors) {
    if (now - c.at > CURSOR_TTL_MS) {
      agentCursors.delete(id);
      continue;
    }
    const validIds = (c.nodeIds || []).filter(layerExists);
    if (!validIds.length) {
      agentCursors.delete(id);
      continue;
    }
    out.push({ id: c.id, name: c.name, color: c.color, nodeIds: validIds, tool: c.tool, detail: c.detail, mode: c.mode || "edit", at: c.at });
  }
  return out;
}

export function presencePayload() {
  return { nodes: presenceList(), agents: agentCursorList() };
}

export function emitPresence(projectsMaybeChanged = false) {
  deps.sendEvent("presence", presencePayload());
  if (projectsMaybeChanged) deps.sendEvent("projects", { projects: deps.projectList() });
}

function setAgentCursor({ nodeIds, tool, detail, mode = "edit" }: { nodeIds: string[], tool?: string | null, detail?: string | null, mode?: string }) {
  const store = deps.agentContext();
  const agent = store?.agent || { id: "default", name: "Agent", color: AGENT_COLORS[0] };
  const validIds = (nodeIds || []).filter((id) => layerExists(id) && !deps.isPage(id));
  if (!validIds.length) return;
  agentCursors.set(agent.id, {
    id: agent.id,
    name: agent.name,
    color: agent.color,
    nodeIds: validIds,
    tool: tool || store?.tool || "edit",
    detail: detail || store?.detail || "",
    mode,
    at: Date.now(),
  });
}

// An agent is editing these layers: outline them and move its cursor there.
export function touch(nodeIds: string[], toolName: string | null = null, detail: string | null = null) {
  const store = deps.agentContext();
  const label = store?.agent?.name || "Agent";
  const agentId = store?.agent?.id || null;
  const color = store?.agent?.color || AGENT_COLORS[0];
  const wasEmpty = presenceList().length === 0;
  const now = Date.now();
  for (const id of nodeIds) if (layerExists(id) && !deps.isPage(id)) presence.set(id, { label, agentId, color, at: now });
  setAgentCursor({ nodeIds, tool: toolName || store?.tool, detail: detail || store?.detail, mode: "edit" });
  const nowNonEmpty = presenceList().length > 0;
  emitPresence(wasEmpty !== nowNonEmpty);
}

// An agent is only reading these layers: move its cursor there without outlining them.
export function look(nodeIds: string[], toolName: string | null = null, detail: string | null = null) {
  const store = deps.agentContext();
  setAgentCursor({ nodeIds, tool: toolName || store?.tool, detail: detail || store?.detail, mode: "look" });
  emitPresence(false);
}

export function finishWorking(nodeIds: string[] | null | undefined) {
  const wasNonEmpty = presenceList().length > 0;
  const store = deps.agentContext();
  const agentId = store?.agent?.id;
  // Only this agent's outlines: another agent still working must keep showing what it's on.
  const mine = (id: string) => !agentId || presence.get(id)?.agentId === agentId;
  if (!nodeIds?.length) {
    for (const id of [...presence.keys()]) if (mine(id)) presence.delete(id);
    if (agentId) agentCursors.delete(agentId);
    else agentCursors.clear();
  } else {
    nodeIds.forEach((id) => { if (mine(id)) presence.delete(id); });
    if (agentId) agentCursors.delete(agentId);
  }
  const nowEmpty = presenceList().length === 0;
  if (nowEmpty) {
    let updated = false;
    for (const s of deps.getProjectSessions()) {
      if (s.source === "mcp" && s.live) { s.live = false; updated = true; }
    }
    if (updated) { deps.saveSessions(); deps.sendActivity({ immediate: true }); }
  }
  emitPresence(wasNonEmpty && nowEmpty);
}
