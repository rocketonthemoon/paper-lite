// Project asset library: uploaded files (images, fonts, anything binary) shared across the open project.
// Stored under DATA_DIR/assets/ as raw bytes, indexed by id.<ext>. Served at /api/assets/:file so <img src=…>
// and href=… can reference them by URL, and bundled in project .zip exports at assets/<id>.<ext>.
import fs from "node:fs/promises";
import path from "node:path";
import { HttpError, newId } from "./model.ts";
import { renameWithRetry } from "./fonts.ts";
import type { Asset } from "./types.ts";

const MAX_BYTES = 25 * 1024 * 1024;
// Images the canvas / exports actually render: PNG, JPEG, GIF, WebP, SVG. Other types (PDF, video) are accepted and
// stored but are flagged "binary" so callers know the asset URL is for download, not for an <img src>.
const IMAGE_EXT: Record<string, string> = {
  png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif",
  webp: "image/webp", svg: "image/svg+xml",
};

export function assetMime(file: Asset): string {
  const ext = (file.format || path.extname(file.name || file.file || "").slice(1) || "").toLowerCase();
  return IMAGE_EXT[ext] || file.mime || "application/octet-stream";
}

export class AssetLibrary {
  dir: string;
  filesDir: string;
  indexFile: string;
  assets: Asset[];
  saving: Promise<void> | undefined;

  constructor(dir: string) {
    this.dir = dir;
    this.filesDir = path.join(dir, "files");
    this.indexFile = path.join(dir, "assets.json");
    this.assets = [];
    this.saving = undefined;
  }

  async load() {
    await fs.mkdir(this.filesDir, { recursive: true });
    try {
      this.assets = JSON.parse(await fs.readFile(this.indexFile, "utf8"));
    } catch {
      this.assets = [];
    }
  }

  save() {
    const run = async () => {
      const tmp = `${this.indexFile}.${process.pid}.tmp`;
      await fs.writeFile(tmp, JSON.stringify(this.assets, null, 2));
      await renameWithRetry(tmp, this.indexFile);
    };
    this.saving = (this.saving || Promise.resolve()).catch(() => {}).then(run);
    return this.saving;
  }

  list({ kind }: { kind?: "asset" | "reference" } = {}) {
    return kind ? this.assets.filter((a) => (a.kind || "asset") === kind) : [...this.assets];
  }

  /** Look up an asset by its stored filename (the segment of the public URL). */
  find(file: string) {
    return this.assets.find((a) => a.file === file) || null;
  }

  pathFor(file: string) {
    return path.join(this.filesDir, file);
  }

  /** Add an upload from a local path or base64 data, return the new asset (and its public URL). */
  async addUpload({ fileName, data, mime, kind }: { fileName?: string, data: Buffer | string, mime?: string, kind?: "asset" | "reference" } = {} as any): Promise<Asset> {
    const buf = Buffer.isBuffer(data) ? data : Buffer.from(String(data || ""), "base64");
    if (!buf.length) throw new HttpError(400, "Asset file is empty");
    if (buf.length > MAX_BYTES) throw new HttpError(413, `Asset file is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`);
    const name = path.basename(String(fileName || "asset")).replace(/[^\w.\-]/g, "_").slice(0, 200) || "asset";
    const ext = (path.extname(name).slice(1) || "").toLowerCase();
    const format = IMAGE_EXT[ext] ? ext : (ext || null);
    const cleanKind: Asset["kind"] = kind === "reference" ? "reference" : "asset";
    const id = newId();
    const file = `${id}.${ext || "bin"}`;
    await fs.writeFile(path.join(this.filesDir, file), buf);
    const asset: Asset = {
      id, name, file,
      ...(format ? { format } : {}),
      ...(mime && !IMAGE_EXT[ext] ? { mime } : {}),
      bytes: buf.length,
      uploadedAt: new Date().toISOString(),
      kind: cleanKind,
    };
    this.assets = [...this.assets, asset];
    await this.save();
    return asset;
  }

  async addFromPath(filePath: string, opts: { kind?: "asset" | "reference" } = {}): Promise<Asset> {
    const stat = await fs.stat(filePath).catch(() => null);
    if (!stat?.isFile()) throw new HttpError(404, `Asset file not found: ${filePath}`);
    if (stat.size > MAX_BYTES) throw new HttpError(413, `Asset file is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`);
    return this.addUpload({ fileName: path.basename(filePath), data: await fs.readFile(filePath), kind: opts.kind });
  }

  async remove(id: string) {
    const a = this.assets.find((x) => x.id === id);
    if (!a) throw new HttpError(404, `Asset "${id}" not found`);
    this.assets = this.assets.filter((x) => x.id !== id);
    await fs.rm(path.join(this.filesDir, a.file), { force: true });
    await this.save();
    return a;
  }
}
