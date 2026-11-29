// Project document, pages, project CRUD, and font library routes.
import { normalizeProject } from "../model.ts";
import { who, wrap } from "./common.ts";
import { assetMime } from "../assets.ts";
import type { Asset, Doc, ProjectMeta } from "../types.ts";

export type ProjectRouteDeps = {
  getState: () => Doc,
  mutate: <T>(source: string, fn: (s: Doc) => T, meta?: Record<string, unknown> | null) => T,
  createPage: (name: unknown, source?: string) => unknown,
  switchPage: (id: string, source?: string) => unknown,
  updatePage: (id: string, change: { name?: unknown, index?: number }, source?: string) => unknown,
  deletePage: (id: string, source?: string) => unknown,
  projectList: () => ProjectMeta[],
  projectPreview: (id: string) => Promise<unknown>,
  createProject: (name: unknown, opts?: { open?: boolean, source?: string, placeholder?: boolean }) => Promise<unknown>,
  openProject: (id: string, source?: string) => Promise<Doc>,
  renameProject: (id: string, name: unknown, source?: string) => Promise<unknown>,
  duplicateProject: (id: string, name?: unknown) => Promise<unknown>,
  deleteProject: (id: string, source?: string) => Promise<unknown>,
  fonts: import("../fonts.ts").FontLibrary,
  addFont: (input: any) => Promise<unknown>,
  removeFont: (id: string) => Promise<unknown>,
  assets: import("../assets.ts").AssetLibrary,
  addAsset: (input: any) => Promise<Asset>,
  removeAsset: (id: string) => Promise<Asset>,
  publicUrl: string,
};

export function registerProjectRoutes(app: import("express").Express, d: ProjectRouteDeps) {
  app.get("/api/state", wrap(() => d.getState()));
  app.post("/api/state", wrap((req) => {
    const state = d.getState();
    const next = normalizeProject(req.body, { id: state.id, name: state.name, warnings: [] });
    d.mutate(who(req), (s) => { s.pages = next.pages; s.rootId = next.rootId; s.nodes = next.nodes; }, { tool: "Replace state", target: state.name });
    return d.getState();
  }));

  app.post("/api/pages", wrap((req) => d.createPage(req.body?.name, who(req))));
  app.post("/api/pages/:id/open", wrap((req) => d.switchPage(req.params.id, who(req))));
  app.patch("/api/pages/:id", wrap((req) => d.updatePage(req.params.id, req.body || {}, who(req))));
  app.delete("/api/pages/:id", wrap((req) => d.deletePage(req.params.id, who(req))));

  app.get("/api/projects", wrap(() => d.projectList()));
  app.get("/api/projects/:id/preview", wrap((req) => d.projectPreview(req.params.id)));
  app.post("/api/projects", wrap((req) => d.createProject(req.body?.name, { source: who(req) })));
  app.post("/api/projects/:id/open", wrap(async (req) => ({ id: (await d.openProject(req.params.id, who(req))).id })));
  app.patch("/api/projects/:id", wrap((req) => d.renameProject(req.params.id, req.body?.name, who(req))));
  app.post("/api/projects/:id/duplicate", wrap((req) => d.duplicateProject(req.params.id, req.body?.name)));
  app.delete("/api/projects/:id", wrap((req) => d.deleteProject(req.params.id, who(req))));

  app.get("/api/fonts", wrap(() => d.fonts.list()));
  app.post("/api/fonts", wrap((req) => d.addFont({ ...req.body, source: "upload", filePath: undefined })));
  app.post("/api/fonts/google", wrap((req) => d.addFont({ family: req.body?.family, axes: req.body?.axes, source: "google" })));
  app.delete("/api/fonts/:id", wrap((req) => d.removeFont(req.params.id)));
  app.get("/fonts.css", (_req, res) => res.type("text/css").set("Cache-Control", "no-cache").send(d.fonts.css()));
  app.get("/fonts/files/:file", (req, res) => {
    const f = d.fonts.fileFor(req.params.file);
    if (!f) return res.status(404).end();
    res.set({ "Cache-Control": "no-cache", "Access-Control-Allow-Origin": "*" }).type(`font/${f.format === "otf" ? "otf" : f.format === "ttf" ? "ttf" : f.format}`);
    res.sendFile(f.path);
  });

  // Asset library: uploads stored under DATA_DIR/assets/files/<id>.<ext>; served at /api/assets/<id>.<ext> and
  // bundled into project .zip exports at assets/<id>.<ext> so <img src="…"> keeps working offline.
  app.get("/api/assets", wrap(() => d.assets.list().map((a) => ({ id: a.id, name: a.name, file: a.file, format: a.format, mime: a.mime, bytes: a.bytes, uploadedAt: a.uploadedAt, url: `${d.publicUrl}/api/assets/${a.file}` }))));
  app.post("/api/assets", wrap(async (req) => {
    const a = await d.addAsset(req.body || {});
    return { ...a, url: `${d.publicUrl}/api/assets/${a.file}` };
  }));
  app.delete("/api/assets/:id", wrap(async (req) => ({ deleted: (await d.removeAsset(req.params.id)).id })));
  app.get("/api/assets/:file", (req, res) => {
    const f = d.assets.find(req.params.file);
    if (!f) return res.status(404).end();
    res.set({ "Cache-Control": "no-cache", "Access-Control-Allow-Origin": "*" }).type(assetMime(f));
    res.sendFile(d.assets.pathFor(f.file));
  });
}
