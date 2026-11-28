// History, checkpoints, git remote, comments, and activity session routes.
import { HttpError } from "../model.js";
import { who, wrap } from "./common.js";

/**
 * @typedef {import("../types.js").HistoryState} HistoryState
 * @typedef {import("../checkpoint-store.js").Checkpoint} Checkpoint
 * @typedef {{
 *   historyPayload: () => HistoryState,
 *   searchHistory: (query?: Record<string, unknown>) => Promise<unknown>,
 *   findHistoryIndex: (id: string) => number,
 *   jumpHistory: (source: string, index: number) => unknown,
 *   undoLastAgentRun: (source: string) => unknown,
 *   publicCheckpoints: () => Checkpoint[],
 *   createCheckpoint: (name: string, opts?: { auto?: boolean, kind?: string }) => Checkpoint,
 *   restoreCheckpointById: (id: string, source?: string) => Promise<unknown>,
 *   gitApi: {
 *     status: () => Promise<unknown>,
 *     connect: (body?: Record<string, unknown>) => Promise<unknown>,
 *     disconnect: () => Promise<unknown>,
 *     push: () => Promise<unknown>,
 *     pull: () => Promise<unknown>,
 *   },
 *   listComments: (filter?: { status?: string, nodeId?: string }) => unknown,
 *   addComment: (comment: { nodeId: string, text?: unknown, agentsCanSee?: boolean }) => unknown,
 *   replyComment: (id: string, reply?: { text?: string, author?: string, agentsCanSee?: boolean }) => unknown,
 *   updateComment: (id: string, change?: Record<string, unknown>) => unknown,
 *   deleteComment: (id: string) => unknown,
 *   allActivitySessions: () => Promise<unknown[]>,
 *   revertActivitySession: (id: string, body: Record<string, unknown>, source: string) => Promise<unknown>,
 * }} HistoryRouteDeps
 */

/** @param {import("express").Express} app @param {HistoryRouteDeps} d */
export function registerHistoryRoutes(app, d) {
  app.get("/api/history", wrap(() => d.historyPayload()));
  app.get("/api/history/search", wrap((req) => d.searchHistory(req.query || {})));
  app.post("/api/history/jump", wrap((req) => {
    let idx = req.body?.index;
    if (idx === undefined && req.body?.id) {
      idx = d.findHistoryIndex(req.body.id);
      if (idx === -1) throw new HttpError(404, `History entry "${req.body.id}" not found`);
    }
    return d.jumpHistory(who(req), idx);
  }));
  app.post("/api/history/undo-agent-run", wrap((req) => d.undoLastAgentRun(who(req))));

  app.get("/api/checkpoints", wrap(() => d.publicCheckpoints()));
  app.post("/api/checkpoints", wrap((req) => {
    const cp = d.createCheckpoint(req.body?.name || "Checkpoint", { auto: false, kind: "manual" });
    return { id: cp.id, name: cp.name, auto: cp.auto, kind: cp.kind, at: cp.at, historyId: cp.historyId, layerCount: cp.layerCount };
  }));
  app.post("/api/checkpoints/:id/restore", wrap((req) => d.restoreCheckpointById(req.params.id, who(req))));

  // Git remote for the open project's checkpoints (the token is write-only: never returned)
  app.get("/api/git", wrap(() => d.gitApi.status()));
  app.put("/api/git/remote", wrap((req) => d.gitApi.connect(req.body || {})));
  app.delete("/api/git/remote", wrap(() => d.gitApi.disconnect()));
  app.post("/api/git/push", wrap(() => d.gitApi.push()));
  app.post("/api/git/pull", wrap(() => d.gitApi.pull()));

  app.get("/api/comments", wrap((req) => d.listComments({
    status: req.query.status ? String(req.query.status) : undefined,
    nodeId: req.query.nodeId ? String(req.query.nodeId) : undefined,
  })));
  app.post("/api/comments", wrap((req) => d.addComment(req.body || {})));
  app.post("/api/comments/:id/reply", wrap((req) => d.replyComment(req.params.id, {
    text: req.body?.text,
    author: "you",
    agentsCanSee: req.body?.agentsCanSee,
  })));
  app.patch("/api/comments/:id", wrap((req) => d.updateComment(req.params.id, req.body || {})));
  app.delete("/api/comments/:id", wrap((req) => d.deleteComment(req.params.id)));

  app.get("/api/activity", wrap(async () => ({ sessions: await d.allActivitySessions() })));
  app.post("/api/activity/:id/revert", wrap((req) => d.revertActivitySession(req.params.id, req.body || {}, who(req))));
}
