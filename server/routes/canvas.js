// Canvas, node, root CSS, icon, token, preview, render, and export routes.
import { HttpError } from "../model.js";
import { who, wrap } from "./common.js";

/**
 * @typedef {import("../types.js").Doc} Doc
 * @typedef {import("../types.js").Layer} Layer
 * @typedef {{
 *   getState: () => Doc,
 *   answerTabMeasure: (id: string, body: unknown) => { ok: boolean },
 *   getRootCss: (opts?: Record<string, any>) => unknown,
 *   updateRootCss: (patch: Record<string, any>, source?: string) => unknown,
 *   importRootCss: (opts: Record<string, any>, source?: string) => Promise<unknown>,
 *   listIcons: () => unknown,
 *   registerIcons: (opts: Record<string, any>, source?: string) => unknown,
 *   deleteIcon: (name: string, source?: string) => unknown,
 *   exportDesignTokens: (doc: Doc) => unknown,
 *   applyDesignTokens: (opts: Record<string, any>, source?: string) => unknown,
 *   createNode: (input: Record<string, any>, source?: string) => Layer,
 *   updateNode: (id: string, patch: Record<string, any>, source?: string) => Layer,
 *   deleteNode: (id: string, source?: string) => unknown,
 *   duplicateNode: (id: string, source?: string) => Layer,
 *   batch: <T>(source: string, fn: () => T, meta?: Record<string, any> | null) => T,
 *   stepHistory: (source: string, direction: "undo" | "redo") => boolean,
 *   setUiSelection: (sel: { ids: string[], at: number }) => void,
 *   artboardOf: (id: string) => string,
 *   pageOf: (id: string) => string,
 *   artboardSize: (id: string) => { width: number, height: number },
 *   previewFrameHtml: (screen: { ab: string, name: string, projectName: string, fill: boolean }) => string,
 *   previewShellHtml: (screen: { ab: string, name: string, projectName: string, width: number, pageBg: string }) => string,
 *   renderPageHtml: (screen: { ab: string, width?: number }) => string,
 *   exportCode: (format?: string, nodeId?: string) => string,
 *   exportProjectZip: (projectId: string, format?: string) => Promise<{ fileName: string, buffer: Buffer }>,
 * }} CanvasRouteDeps
 */

/** @param {import("express").Express} app @param {CanvasRouteDeps} d */
export function registerCanvasRoutes(app, d) {
  // An editor tab's answer to a "measure" event (see measureInTab).
  app.post("/api/measure/:id", wrap((req) => d.answerTabMeasure(req.params.id, req.body)));

  app.get("/api/root-css", wrap(() => d.getRootCss()));
  app.patch("/api/root-css", wrap((req) => d.updateRootCss(req.body || {}, who(req))));
  app.get("/api/icons", wrap(() => d.listIcons()));
  app.post("/api/icons", wrap((req) => d.registerIcons(req.body || {}, who(req))));
  app.delete("/api/icons/:name", wrap((req) => d.deleteIcon(req.params.name, who(req))));
  app.post("/api/root-css/import", wrap((req) => d.importRootCss(req.body || {}, who(req))));
  app.get("/api/tokens", wrap(() => d.exportDesignTokens(d.getState())));
  app.post("/api/tokens", wrap((req) => d.applyDesignTokens(req.body || {}, who(req))));

  app.post("/api/nodes", wrap((req) => d.createNode(req.body || {}, who(req))));
  app.patch("/api/nodes/:id", wrap((req) => d.updateNode(req.params.id, req.body || {}, who(req))));
  app.delete("/api/nodes/:id", wrap((req) => d.deleteNode(req.params.id, who(req))));
  app.post("/api/nodes/:id/duplicate", wrap((req) => d.duplicateNode(req.params.id, who(req))));
  // Several edits from the editor as one undo step (a multi-selection moved, nudged, duplicated or deleted together).
  // ops: [{ op: "update", id, patch } | { op: "delete", id } | { op: "duplicate", id }]. All or nothing; a delete
  // of a layer already removed with its parent earlier in the list is skipped.
  app.post("/api/nodes/batch", wrap((req) => {
    const state = d.getState();
    /** @type {any[]} */
    const ops = Array.isArray(req.body?.ops) ? req.body.ops : [];
    if (!ops.length || ops.length > 500) throw new HttpError(400, "ops: a list of 1–500 operations");
    const source = who(req);
    const ids = ops.map((o) => String(o?.id ?? ""));
    const kinds = new Set(ops.map((o) => o?.op));
    /** @type {Record<string, string>} */
    const opLabels = { update: "Edit", delete: "Delete", duplicate: "Duplicate" };
    const label = kinds.size === 1 ? opLabels[[...kinds][0]] || "Edit" : "Edit";
    const results = d.batch(source, () => ops.map((o, i) => {
      const id = ids[i];
      if (o?.op === "update") return d.updateNode(id, o.patch || {}, source);
      if (o?.op === "delete") return state.nodes[id] ? d.deleteNode(id, source) : { deleted: [] };
      if (o?.op === "duplicate") return d.duplicateNode(id, source);
      throw new HttpError(400, `Unknown op "${o?.op}" (use update, delete or duplicate)`);
    }), { tool: label, target: ops.length === 1 ? state.nodes[ids[0]]?.name || "1 layer" : `${ops.length} layers`, nodeIds: ids.filter((id) => state.nodes[id]) });
    return { results };
  }));

  app.post("/api/undo", wrap((req) => ({ ok: d.stepHistory(who(req), "undo") })));
  app.post("/api/redo", wrap((req) => ({ ok: d.stepHistory(who(req), "redo") })));
  app.post("/api/selection", wrap((req) => {
    const state = d.getState();
    /** @type {string[]} */
    const list = Array.isArray(req.body?.ids) ? req.body.ids.filter((/** @type {unknown} */ id) => typeof id === "string" && state.nodes[id]).slice(0, 200) : [];
    d.setUiSelection({ ids: list, at: Date.now() });
    return { ok: true };
  }));

  // Live preview of one screen in its own browser tab: /preview/:id is a slim shell that shows the screen in an iframe
  // sized to the artboard (so @media breakpoints match the canvas), can switch to filling the window, and reloads the
  // frame when the project changes. /preview/:id/frame is the screen itself, the same HTML + CSS as the export.
  /** @param {string} id */
  const previewTarget = (id) => {
    const ab = d.artboardOf(id);
    return { ab, node: d.getState().nodes[ab] };
  };
  app.get("/preview/:id/frame", wrap((req, res) => {
    const state = d.getState();
    const { ab, node } = previewTarget(req.params.id);
    res.type("html").set("Cache-Control", "no-store")
      .send(d.previewFrameHtml({ ab, name: node.name, projectName: state.name, fill: req.query.fill === "1" }));
  }));
  app.get("/preview/:id", wrap((req, res) => {
    const state = d.getState();
    const { ab, node } = previewTarget(req.params.id);
    const { width } = d.artboardSize(ab);
    const pageBg = state.nodes[d.pageOf(ab)]?.styles.backgroundColor || "#eef2f6";
    res.type("html").set("Cache-Control", "no-store").send(d.previewShellHtml({ ab, name: node.name, projectName: state.name, width, pageBg }));
  }));
  app.get("/render/:id", wrap((req, res) => {
    res.type("html").send(d.renderPageHtml({ ab: d.artboardOf(req.params.id), width: Number(req.query.width) }));
  }));
  app.get("/api/export", wrap((req, res) => {
    res.type("text/plain").send(d.exportCode(String(req.query.format || "html"), req.query.nodeId ? String(req.query.nodeId) : undefined));
  }));
  app.get("/api/export/zip", wrap(async (req, res) => {
    const state = d.getState();
    const id = req.query.projectId ? String(req.query.projectId) : state.id;
    const format = String(req.query.format || "html");
    const { fileName, buffer } = await d.exportProjectZip(id, format);
    res.set({
      "Content-Type": "application/zip",
      "Content-Disposition": `attachment; filename="${fileName}"`,
      "Cache-Control": "no-cache",
    }).send(buffer);
  }));
}
