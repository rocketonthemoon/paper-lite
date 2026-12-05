// Comments on the canvas: pins and the thread popover (../components/comments), the Comments tab's rows, and
// following the agent (Follow agent button, clicking an agent's cursor).
import { store } from "../lib/storage.ts";
import { ed } from "./state.ts";
import { $, nodeOf, ago, api, clock, commentThreadEl, commentsPanelEl, elOf, plural, stage, toast } from "./core.ts";
import { commentPageId, commentPinMap, iconFor, pageCommentsList, rectOnStage, render, renderLayers } from "./render.ts";
import { select } from "./selection.ts";
import { fitTo, worldBounds, zoomCmd } from "./view.ts";

export type CommentPinItem = { id: string, status: string, sel: boolean, x: number, y: number, title: string, pin: string };
export type CommentPinsSnapshot = {
  pins: CommentPinItem[],
  threadPos: { left: string, top: string } | null,
};

let activePinSnapshot: CommentPinItem[] | null = null;

const followBtn = $("#follow-agent-btn");
export function setFollowAgent(on: boolean, notify: boolean = false) {
  ed.followAgent = Boolean(on);
  store.set("weft:follow-agent", ed.followAgent ? "1" : "0");
  followBtn.classList.toggle("follow-on", ed.followAgent);
  followBtn.setAttribute("aria-pressed", String(ed.followAgent));
  if (notify && !ed.followAgent) toast("Follow agent paused");
}

export function updateCommentsBadge() {
  const openCount = pageCommentsList().filter((c) => c.status !== "resolved").length;
  const b = $("#comments-tab-count");
  if (b) { b.textContent = String(openCount); b.hidden = openCount === 0; }
}

function measureThreadPos(stageRect?: DOMRect, stageW?: number, stageH?: number): { left: string, top: string } | null {
  if (!ed.activeThreadId && !ed.draftCommentNodeId) return null;
  const nid = ed.draftCommentNodeId || ed.comments.find((c) => c.id === ed.activeThreadId)?.nodeId;
  const el = nid && elOf(nid);
  if (!el) return { left: "24px", top: "24px" };
  const r = rectOnStage(el, stageRect);
  const w = stageW ?? stage.clientWidth;
  const h = stageH ?? stage.clientHeight;
  const left = Math.max(16, Math.min(w - 376, r.x + 18));
  const top = Math.max(16, Math.min(h - 360, r.y + 18));
  return { left: `${Math.round(left)}px`, top: `${Math.round(top)}px` };
}

export function measureCommentPins(stageRect: DOMRect, stageW: number, stageH: number): CommentPinsSnapshot {
  return {
    pins: commentPins(stageRect),
    threadPos: measureThreadPos(stageRect, stageW, stageH),
  };
}

// The pins and the thread popover are ui/src/components/comments/*.svelte. This script decides which thread is open
// and where things sit on the stage (it owns the canvas DOM and view), and tells them when to re-read that.
export function commentPins(stageRect?: DOMRect): CommentPinItem[] {
  if (activePinSnapshot) return activePinSnapshot;
  const S = ed.S;
  if (!S) return [];
  const pinMap = commentPinMap();
  const visible = pageCommentsList().filter((c) => S.nodes[c.nodeId] && (ed.showResolvedPins || c.status !== "resolved"));
  if (!visible.length) return [];
  const sr = stageRect ?? stage.getBoundingClientRect();
  return visible.flatMap((c) => {
    const el = elOf(c.nodeId);
    if (!el) return [];
    const r = rectOnStage(el, sr);
    return [{ id: c.id, status: c.status, sel: ed.activeThreadId === c.id, x: Math.round(r.x), y: Math.round(r.y), title: S.nodes[c.nodeId].name, pin: String(pinMap.get(c.id) || "") }];
  });
}
export function renderCommentPins(measured?: CommentPinsSnapshot) {
  if (!ed.S) return;
  if (measured) {
    activePinSnapshot = measured.pins;
    try {
      window.weft.events.dispatchEvent(new Event("comment-pins"));
    } finally {
      activePinSnapshot = null;
    }
    if (measured.threadPos) {
      commentThreadEl.style.left = measured.threadPos.left;
      commentThreadEl.style.top = measured.threadPos.top;
    }
    return;
  }
  window.weft.events.dispatchEvent(new Event("comment-pins"));
  if (ed.activeThreadId || ed.draftCommentNodeId) positionCommentThread();
}

function positionCommentThread() {
  const pos = measureThreadPos();
  if (!pos) return;
  commentThreadEl.style.left = pos.left;
  commentThreadEl.style.top = pos.top;
}

export function closeCommentThread() {
  ed.activeThreadId = null;
  ed.draftCommentNodeId = null;
  commentThreadEl.hidden = true;
  renderCommentThread();
  renderCommentPins();
}

export function openNewComment(nodeId: string) {
  if (!ed.S?.nodes[nodeId]) return;
  ed.activeThreadId = null;
  ed.draftCommentNodeId = nodeId;
  renderCommentThread();
  commentThreadEl.hidden = false;
  positionCommentThread();
  commentThreadEl.querySelector("textarea")?.focus();
}

export async function openCommentThread(id: string) {
  const c = ed.comments.find((x) => x.id === id);
  if (!c) return closeCommentThread();
  const cPage = commentPageId(c);
  if (ed.S && cPage && cPage !== ed.S.rootId) {
    const ok = await api("POST", `/api/pages/${encodeURIComponent(cPage)}/open`);
    if (ok && ed.S) { ed.S.rootId = cPage; render(); }
  }
  ed.draftCommentNodeId = null;
  ed.activeThreadId = id;
  if (ed.S?.nodes[c.nodeId]) {
    select(c.nodeId);
    const el = elOf(c.nodeId);
    if (el) requestAnimationFrame(() => fitTo(worldBounds([el]), 2));
  }
  renderCommentThread();
  commentThreadEl.hidden = false;
  positionCommentThread();
  renderCommentPins();
}

export function commentThread() {
  if (!ed.activeThreadId && !ed.draftCommentNodeId) return null;
  const isNew = Boolean(ed.draftCommentNodeId);
  const c: Partial<import("./state.ts").Comment> | undefined = isNew ? { nodeId: ed.draftCommentNodeId ?? undefined, status: "open", agentsCanSee: true, messages: [] } : ed.comments.find((x) => x.id === ed.activeThreadId);
  if (!c) return null;
  const node = ed.S ? nodeOf(c.nodeId) : undefined;
  return {
    key: isNew ? `new:${ed.draftCommentNodeId}` : `t:${ed.activeThreadId}`,
    id: c.id,
    isNew,
    resolved: c.status === "resolved",
    agentsCanSee: c.agentsCanSee !== false,
    layerName: node?.name || c.layerName || "Deleted layer",
    icon: node ? iconFor(node) : "",
    messages: (c.messages || []).map((m) => {
      const isAi = m.author !== "you";
      return {
        isAi,
        initial: isAi ? (m.author || "A")[0].toUpperCase() : "Y",
        author: isAi ? m.author : "You",
        clock: clock(m.at),
        text: m.text,
        link: m.linkedStep ? { label: `${m.linkedStep.label}${m.linkedStep.step ? ` · step ${m.linkedStep.step}` : ""}`, historyId: m.linkedStep.historyId } : null,
      };
    }),
  };
}
export function renderCommentThread() {
  if ((ed.activeThreadId || ed.draftCommentNodeId) && !commentThread()) return closeCommentThread();
  window.weft.events.dispatchEvent(new Event("comment-thread"));
}

// Called by the composer with what was typed; true when it was saved (so the composer clears).
export async function submitComment(text: string, agentsCanSee: boolean) {
  if (ed.draftCommentNodeId) {
    const created = await api("POST", "/api/comments", { nodeId: ed.draftCommentNodeId, text, agentsCanSee });
    if (!created) return false;
    if (!ed.comments.some((x) => x.id === created.id)) ed.comments = [...ed.comments, created];
    ed.draftCommentNodeId = null;
    ed.activeThreadId = created.id;
  } else if (ed.activeThreadId) {
    const res = await api("POST", `/api/comments/${encodeURIComponent(ed.activeThreadId)}/reply`, { text, agentsCanSee });
    if (!res) return false;
    ed.comments = ed.comments.map((x) => (x.id === res.id ? res : x));
  } else return false;
  updateCommentsBadge();
  renderLayers();
  renderCommentPins();
  renderCommentsPanel();
  renderCommentThread();
  return true;
}
// The Comments tab is ui/src/components/CommentsPanel.svelte; it asks for these rows (via window.weft) whenever
// renderCommentsPanel() says they changed.
export function commentRows() {
  const S = ed.S;
  if (!S) return [];
  const pinMap = commentPinMap();
  return pageCommentsList().map((c) => {
    const node = S.nodes[c.nodeId];
    const orphan = !node;
    const msgs = c.messages || [];
    const first = msgs[0];
    const last = msgs[msgs.length - 1];
    // The newest message after your note, when there is one: an agent's reply, or your follow-up.
    const reply = msgs.length > 1 ? last : null;
    const replyIsAgent = Boolean(reply && reply.author !== "you");
    const linkedCount = msgs.filter((m) => m.linkedStep).length;
    const resolvedClock = c.resolvedAt || last?.at || c.createdAt;
    const working = c.status !== "resolved" ? ed.agentNodes.find((a) => a.id === c.nodeId) : undefined;
    const status: { kind: string, text: string } = orphan ? { kind: "orphan", text: "Layer deleted" }
      : c.status === "resolved" ? { kind: "resolved", text: `Resolved${resolvedClock ? ` ${clock(resolvedClock)}` : ""}` }
        : c.status === "replied" ? { kind: "replied", text: "Replied" }
          : c.status === "read" ? { kind: "read", text: "Seen" }
            : { kind: "open", text: "Waiting" };
    return {
      id: c.id,
      status: c.status,
      orphan,
      layerTitle: node?.name || c.layerName || "Deleted layer",
      layerIcon: node ? iconFor(node) : "",
      pin: orphan ? "?" : c.status === "resolved" ? null : String(pinMap.get(c.id) || ""),
      statusKind: status.kind,
      statusText: status.text,
      note: first?.text || "",
      noteAt: first ? ago(first.at) : "",
      reply: reply ? { author: replyIsAgent ? reply.author : "You", agent: replyIsAgent, color: reply.color || "", text: reply.text, at: ago(reply.at) } : null,
      // Earlier messages between your note and the newest one.
      more: Math.max(0, msgs.length - 2),
      linkedCount,
      working: working ? { name: working.label || "Agent", color: working.color } : null,
      removedText: orphan ? (c.deletedInStep ? `Removed in step ${c.deletedInStep}` : "Layer removed") : "",
      // Kept for older callers: a one-line summary of the thread.
      preview: last?.text || "",
      meta: orphan ? (c.deletedInStep ? `Removed in step ${c.deletedInStep}` : "Layer removed") : `${plural(msgs.length, "message")}${linkedCount ? ` · ${plural(linkedCount, "linked change")}` : ""}`,
    };
  });
}
export function renderCommentsPanel() {
  if (!ed.S || commentsPanelEl.hidden) return;
  window.weft.events.dispatchEvent(new Event("comments"));
}

// Clicking an agent's cursor (../components/canvas/AgentsLayer.svelte) selects and shows the layer it is on.
export function focusAgentNode(nid: string) {
  if (ed.S?.nodes[nid]) { select(nid); zoomCmd("selection"); }
}

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  setFollowAgent(ed.followAgent);
  followBtn.addEventListener("click", () => {
    setFollowAgent(!ed.followAgent);
    toast(ed.followAgent ? "Following agent" : "Follow agent off");
  });

  commentThreadEl.addEventListener("pointerdown", (e) => e.stopPropagation());

  ed.renderRightPanels = () => {
    commentsPanelEl.hidden = ed.rightTab !== "comments";
    if (ed.rightTab === "comments") renderCommentsPanel();
  };
}
