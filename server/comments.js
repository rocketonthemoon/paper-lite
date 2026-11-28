// Comments: threads pinned to a layer, kept in the project document (and left out of exports). People write them in
// the editor; agents read, reply to and resolve the ones agents may see. The server calls setupComments() once.
import { HttpError, cleanName, newId } from "./model.js";

/**
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").Comment} Comment
 * @typedef {import("./types.js").CommentMessage} CommentMessage
 * @typedef {{
 *   getState: () => Doc,
 *   getHistory: () => { timeline: { id: string, source: string, label: string, nodeIds?: string[] }[], cursor: number },
 *   getNode: (id: string) => import("./types.js").Layer,
 *   isPage: (id: string) => boolean,
 *   pageOf: (id: string) => string,
 *   persist: (opts?: { touchUpdatedAt?: boolean }) => unknown,
 *   sendEvent: (event: string, data: unknown) => void,
 * }} CommentDeps
 */
/** @type {CommentDeps} */
let deps;
/** @param {CommentDeps} d */
export function setupComments(d) {
  deps = d;
}
const doc = () => deps.getState();
/** @returns {Comment[]} */
const threads = () => doc().comments || [];
// Save without marking the project as edited (a comment isn't a design change) and tell every editor tab.
const saved = () => {
  deps.persist({ touchUpdatedAt: false });
  deps.sendEvent("comments", { comments: doc().comments });
};

// The agent's latest edit still in the undo history, so a reply can link to the change it describes.
/** @returns {CommentMessage["linkedStep"] | null} */
function latestMcpStep() {
  const { timeline, cursor } = deps.getHistory();
  for (let i = cursor; i >= 0; i--) {
    const e = timeline[i];
    if (e.source === "mcp") return { historyId: e.id, label: e.label, nodeIds: e.nodeIds || [], step: i + 1 };
  }
  return null;
}

/** @param {{ status?: string, nodeId?: string, agentView?: boolean }} [filter] */
export function listComments({ status, nodeId, agentView = false } = {}) {
  return threads().filter((c) => {
    if (agentView && c.agentsCanSee === false) return false;
    if (nodeId && c.nodeId !== nodeId) return false;
    if (status && c.status !== status) return false;
    return true;
  });
}

/** @param {{ nodeId: string, text?: unknown, agentsCanSee?: boolean }} comment */
export function addComment({ nodeId, text, agentsCanSee = true }) {
  const node = deps.getNode(nodeId);
  if (deps.isPage(nodeId)) throw new HttpError(400, "Comments must attach to a layer or artboard");
  const cleanText = String(text ?? "").trim().slice(0, 4000);
  if (!cleanText) throw new HttpError(400, "Comment text cannot be empty");
  const now = new Date().toISOString();
  /** @type {Comment} */
  const thread = {
    id: newId(),
    nodeId,
    pageId: deps.pageOf(nodeId),
    layerName: node.name,
    status: "open",
    agentsCanSee: agentsCanSee !== false,
    messages: [{ id: newId(), author: "you", text: cleanText, at: now }],
    createdAt: now,
  };
  const s = doc();
  if (!s.comments) s.comments = [];
  s.comments.push(thread);
  saved();
  return thread;
}

/** @param {string} id @param {{ text?: string, author?: string, linkStep?: boolean, agentsCanSee?: boolean, reopen?: boolean }} [reply] */
export function replyComment(id, { text, author = "you", linkStep = false, agentsCanSee, reopen = false } = {}) {
  const thread = threads().find((c) => c.id === id);
  if (!thread) throw new HttpError(404, `Comment "${id}" not found`);
  const fullText = String(text ?? "").trim();
  const cleanText = fullText.slice(0, 4000);
  if (!cleanText) throw new HttpError(400, "Reply text cannot be empty");
  const now = new Date().toISOString();
  const isAgent = author !== "you";
  const linkedStep = isAgent && linkStep ? latestMcpStep() : null;
  thread.messages.push({
    id: newId(),
    author: cleanName(author, "you"),
    text: cleanText,
    at: now,
    ...(linkedStep ? { linkedStep } : {}),
  });
  if (agentsCanSee !== undefined && !isAgent) thread.agentsCanSee = Boolean(agentsCanSee);
  // A thread the user resolved stays resolved when an agent adds a note to it, unless the agent reopens it on purpose.
  // A reply from the user reopens it: they're asking again.
  const keptResolved = isAgent && thread.status === "resolved" && !reopen;
  if (!keptResolved) thread.status = isAgent ? "replied" : "open";
  deps.persist({ touchUpdatedAt: false });
  deps.sendEvent("comments", {
    comments: doc().comments,
    ...(isAgent ? { replyNotification: { commentId: thread.id, nodeId: thread.nodeId, author: cleanName(author, "Claude"), text: cleanText } } : {}),
  });
  return {
    ...thread,
    ...(fullText.length > cleanText.length ? { truncated: `Reply cut to ${cleanText.length} of ${fullText.length} characters` } : {}),
    ...(keptResolved ? { note: "The thread was resolved and stays resolved; pass reopen: true to reopen it" } : {}),
  };
}

/** @param {string} id @param {{ status?: string, agentsCanSee?: boolean }} [change] */
export function updateComment(id, { status, agentsCanSee } = {}) {
  const thread = threads().find((c) => c.id === id);
  if (!thread) throw new HttpError(404, `Comment "${id}" not found`);
  const now = new Date().toISOString();
  if (status !== undefined) {
    if (!["open", "read", "replied", "resolved"].includes(status)) throw new HttpError(400, "Invalid comment status");
    thread.status = status;
    if (status === "read") thread.readAt = now;
    if (status === "resolved") thread.resolvedAt = now;
  }
  if (agentsCanSee !== undefined) thread.agentsCanSee = Boolean(agentsCanSee);
  saved();
  return thread;
}

/** @param {string} id */
export function deleteComment(id) {
  const s = doc();
  const before = (s.comments || []).length;
  s.comments = (s.comments || []).filter((c) => c.id !== id);
  if (s.comments.length === before) throw new HttpError(404, `Comment "${id}" not found`);
  saved();
  return { deleted: id };
}

// get_comments: what agents may see. Reading marks open threads read, so the editor shows the agent has seen them.
/** @param {{ status?: string, nodeId?: string }} [filter] */
export function mcpGetComments({ status, nodeId } = {}) {
  const list = listComments({ status, nodeId, agentView: true });
  const now = new Date().toISOString();
  let changed = false;
  for (const c of list) {
    if (c.status === "open") {
      c.status = "read";
      c.readAt = now;
      changed = true;
    } else if (!c.readAt && c.status !== "resolved") {
      c.readAt = now;
      changed = true;
    }
  }
  if (changed) saved();
  const nodes = doc().nodes;
  return list.map((c) => ({
    ...c,
    layerName: nodes[c.nodeId]?.name || null,
    layerDeleted: !nodes[c.nodeId],
  }));
}

// Threads hidden from agents must stay hidden on every MCP path, not just get_comments: answer "not found" so an
// agent holding a private thread's id can neither read it (via the reply/resolve result) nor post into it.
/** @param {string} id */
export function agentVisibleComment(id) {
  const thread = threads().find((c) => c.id === id);
  if (!thread || thread.agentsCanSee === false) throw new HttpError(404, `Comment "${id}" not found`);
  return thread;
}

export function openCommentCount() {
  return threads().filter((c) => c.agentsCanSee !== false && c.status !== "resolved").length;
}
