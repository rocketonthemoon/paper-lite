// Project asset library: uploaded files (images, fonts, anything binary) shared across the open project.
// Stored under DATA_DIR/assets/ as raw bytes, indexed by id.<ext>. Served at /api/assets/:file so <img src=…>
// and href=… can reference them by URL, and bundled in project .zip exports at assets/<id>.<ext>.
import dns from "node:dns/promises";
import fs from "node:fs/promises";
import net from "node:net";
import path from "node:path";
import { HttpError, newId } from "./model.ts";
import { renameWithRetry } from "./fonts.ts";
import type { Asset } from "./types.ts";

export const MAX_ASSET_BYTES = 25 * 1024 * 1024;
// Cap base64 payloads sent through the MCP upload_asset tool so agents cannot burn huge amounts of LLM tokens
// encoding generated/local images — larger files belong on HTTP multipart/binary POST /api/assets, url, or filePath.
export const MAX_MCP_BASE64_BYTES = 4096;
const MAX_BYTES = MAX_ASSET_BYTES;
const FETCH_TIMEOUT_MS = 15_000;
const MAX_REDIRECTS = 5;

// Images the canvas / exports actually render: PNG, JPEG, GIF, WebP, SVG. Other types (PDF, video) are accepted and
// stored but are flagged "binary" so callers know the asset URL is for download, not for an <img src>.
const IMAGE_EXT: Record<string, string> = {
  png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif",
  webp: "image/webp", svg: "image/svg+xml",
};

const MIME_TO_EXT: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/jpg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
  "image/svg+xml": "svg",
  "image/avif": "avif",
  "application/pdf": "pdf",
  "video/mp4": "mp4",
  "video/webm": "webm",
};

function isPrivateIpv4Octets(a: number, b: number): boolean {
  if (a === 0 || a === 10 || a === 127) return true;
  if (a === 100 && b >= 64 && b <= 127) return true; // CGNAT 100.64.0.0/10
  if (a === 169 && b === 254) return true; // link-local / metadata 169.254.0.0/16
  if (a === 172 && b >= 16 && b <= 31) return true; // RFC1918
  if (a === 192 && b === 168) return true; // RFC1918
  if (a === 198 && (b === 18 || b === 19)) return true; // benchmarking
  if (a >= 224) return true; // multicast + reserved
  return false;
}

export function isPrivateIp(rawIp: string): boolean {
  const ip = rawIp.trim().replace(/^\[|\]$/g, "").split("%")[0].toLowerCase();
  const ver = net.isIP(ip);
  if (ver === 4) {
    const parts = ip.split(".").map(Number);
    return parts.length === 4 && isPrivateIpv4Octets(parts[0], parts[1]);
  }
  if (ver === 6) {
    if (ip === "::" || ip === "::1") return true;
    const mapped = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/.exec(ip);
    if (mapped) return isPrivateIp(mapped[1]);
    const mappedHex = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(ip);
    if (mappedHex) {
      const hi = parseInt(mappedHex[1], 16);
      const lo = parseInt(mappedHex[2], 16);
      return isPrivateIpv4Octets((hi >> 8) & 0xff, hi & 0xff) && lo >= 0;
    }
    if (ip.startsWith("fc") || ip.startsWith("fd")) return true; // fc00::/7 unique local
    if (/^fe[89ab]/.test(ip)) return true; // fe80::/10 link-local
    if (ip.startsWith("ff")) return true; // ff00::/8 multicast
  }
  return false;
}

async function assertSafeRemoteUrl(rawUrl: string, allowPrivate: boolean): Promise<URL> {
  let u: URL;
  try {
    u = new URL(String(rawUrl || "").trim());
  } catch {
    throw new HttpError(400, "Invalid asset URL");
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") {
    throw new HttpError(400, "Asset URL must use http:// or https://");
  }
  if (allowPrivate) return u;

  const host = u.hostname.replace(/^\[|\]$/g, "").toLowerCase();
  if (
    host === "localhost"
    || host.endsWith(".localhost")
    || host.endsWith(".local")
    || host.endsWith(".internal")
  ) {
    throw new HttpError(400, `Refusing to fetch private or local asset URL host "${host}"`);
  }
  if (net.isIP(host)) {
    if (isPrivateIp(host)) {
      throw new HttpError(400, `Refusing to fetch private or local asset URL host "${host}"`);
    }
    return u;
  }
  const addrs = await dns.lookup(host, { all: true }).catch(() => []);
  if (addrs.some((a) => isPrivateIp(a.address))) {
    throw new HttpError(400, `Refusing to fetch asset URL whose host "${host}" resolves to a private address`);
  }
  return u;
}

function sniffFormat(buf: Buffer): { ext: string; mime: string } | null {
  if (buf.length >= 8 && buf[0] === 0x89 && buf[1] === 0x50 && buf[2] === 0x4e && buf[3] === 0x47 && buf[4] === 0x0d && buf[5] === 0x0a && buf[6] === 0x1a && buf[7] === 0x0a) {
    return { ext: "png", mime: "image/png" };
  }
  if (buf.length >= 3 && buf[0] === 0xff && buf[1] === 0xd8 && buf[2] === 0xff) {
    return { ext: "jpg", mime: "image/jpeg" };
  }
  if (buf.length >= 6 && (buf.subarray(0, 6).toString("ascii") === "GIF87a" || buf.subarray(0, 6).toString("ascii") === "GIF89a")) {
    return { ext: "gif", mime: "image/gif" };
  }
  if (buf.length >= 12 && buf.subarray(0, 4).toString("ascii") === "RIFF" && buf.subarray(8, 12).toString("ascii") === "WEBP") {
    return { ext: "webp", mime: "image/webp" };
  }
  if (buf.length >= 5 && buf.subarray(0, 5).toString("ascii") === "%PDF-") {
    return { ext: "pdf", mime: "application/pdf" };
  }
  if (buf.length >= 12 && buf.subarray(4, 8).toString("ascii") === "ftyp") {
    const brand = buf.subarray(8, 12).toString("ascii");
    if (brand === "avif" || brand === "avis") return { ext: "avif", mime: "image/avif" };
    if (brand === "mp41" || brand === "mp42" || brand === "isom" || brand === "M4V ") return { ext: "mp4", mime: "video/mp4" };
  }
  const head = buf.subarray(0, 512).toString("utf8").replace(/^\uFEFF/, "").trimStart();
  if (/^(?:<\?xml\b[^>]*\?>\s*|<!--[\s\S]*?-->\s*)*<svg[\s>]/i.test(head)) {
    return { ext: "svg", mime: "image/svg+xml" };
  }
  return null;
}

export function inferUploadMeta(buf: Buffer, opts: { fileName?: string, contentType?: string } = {}): { fileName: string, mime?: string } {
  const headerMime = (opts.contentType || "").split(";")[0].trim().toLowerCase();
  const genericMime = !headerMime || headerMime === "application/octet-stream" || headerMime === "binary/octet-stream";
  const sniffed = sniffFormat(buf);
  const extFromMime = !genericMime ? MIME_TO_EXT[headerMime] : undefined;
  const inferredExt = extFromMime || sniffed?.ext || "";
  const resolvedMime = (!genericMime ? headerMime : undefined) || sniffed?.mime;
  const cleanBase = path.basename(String(opts.fileName || "asset")).replace(/[^\w.\-]/g, "_").slice(0, 180) || "asset";
  const hasExt = Boolean(path.extname(cleanBase));
  return {
    fileName: hasExt || !inferredExt ? cleanBase : `${cleanBase}.${inferredExt}`,
    mime: resolvedMime,
  };
}

export function parseMultipartAsset(body: Buffer, contentType: string): {
  fileName?: string;
  mime?: string;
  kind?: "asset" | "reference";
  data: Buffer;
} {
  const match = /(?:^|;\s*)boundary=(?:"([^"]+)"|([^;\s]+))/i.exec(contentType);
  const boundary = match?.[1] || match?.[2];
  if (!boundary) throw new HttpError(400, "Missing multipart boundary in Content-Type");

  const delim = Buffer.from(`--${boundary}`);
  const headerSep = Buffer.from("\r\n\r\n");
  let pos = body.indexOf(delim);
  if (pos === -1) throw new HttpError(400, "Malformed multipart body: boundary not found");

  let filePart: { data: Buffer, fileName?: string, mime?: string } | null = null;
  let fieldFileName: string | undefined;
  let fieldKind: "asset" | "reference" | undefined;

  while (pos !== -1) {
    pos += delim.length;
    if (body.subarray(pos, pos + 2).equals(Buffer.from("--"))) break;
    if (body.subarray(pos, pos + 2).equals(Buffer.from("\r\n"))) pos += 2;

    const headerEnd = body.indexOf(headerSep, pos);
    if (headerEnd === -1) break;
    const rawHeaders = body.subarray(pos, headerEnd).toString("utf8");
    const contentStart = headerEnd + headerSep.length;
    const nextBoundary = body.indexOf(delim, contentStart);
    if (nextBoundary === -1) break;

    let contentEnd = nextBoundary;
    if (contentEnd >= 2 && body[contentEnd - 2] === 0x0d && body[contentEnd - 1] === 0x0a) contentEnd -= 2;
    const partData = body.subarray(contentStart, contentEnd);

    const dispLine = /^content-disposition:\s*([^\r\n]+)/im.exec(rawHeaders)?.[1] || "";
    const typeLine = /^content-type:\s*([^\r\n]+)/im.exec(rawHeaders)?.[1] || "";
    const fieldName = /\bname="([^"]+)"/i.exec(dispLine)?.[1];
    const partFileName = filenameFromDisposition(dispLine);

    if (partFileName !== null || fieldName === "file" || typeLine) {
      if (!filePart || fieldName === "file") {
        filePart = {
          data: partData,
          fileName: partFileName || undefined,
          mime: typeLine ? typeLine.split(";")[0].trim().toLowerCase() : undefined,
        };
      }
    } else if (fieldName === "kind") {
      const val = partData.toString("utf8").trim();
      if (val === "reference" || val === "asset") fieldKind = val;
    } else if (fieldName === "fileName" || fieldName === "filename") {
      const val = partData.toString("utf8").trim();
      if (val) fieldFileName = val;
    }

    pos = nextBoundary;
  }

  if (!filePart || !filePart.data.length) {
    throw new HttpError(400, 'Missing non-empty file part in multipart/form-data (use field name "file", e.g. curl -F "file=@image.jpg")');
  }
  return {
    data: filePart.data,
    fileName: fieldFileName || filePart.fileName,
    mime: filePart.mime,
    kind: fieldKind,
  };
}

function filenameFromDisposition(header: string | null): string | null {
  if (!header) return null;
  const star = /filename\*\s*=\s*(?:UTF-8''|utf-8'')?([^;\s]+)/i.exec(header);
  if (star?.[1]) {
    try { return decodeURIComponent(star[1].replace(/^['"]|['"]$/g, "")); } catch {}
  }
  const quoted = /filename\s*=\s*"([^"]+)"/i.exec(header);
  if (quoted?.[1]) return quoted[1];
  const bare = /filename\s*=\s*([^;\s]+)/i.exec(header);
  return bare?.[1]?.replace(/^['"]|['"]$/g, "") || null;
}

function filenameFromUrl(urlStr: string): string | null {
  try {
    const seg = path.posix.basename(new URL(urlStr).pathname);
    if (!seg || seg === "/") return null;
    try { return decodeURIComponent(seg); } catch { return seg; }
  } catch {
    return null;
  }
}

async function readResponseWithLimit(res: Response, maxBytes: number): Promise<Buffer> {
  const cl = Number(res.headers.get("content-length"));
  if (Number.isFinite(cl) && cl > maxBytes) {
    await res.body?.cancel().catch(() => {});
    throw new HttpError(413, `Asset file is larger than ${Math.round(maxBytes / 1024 / 1024)} MB`);
  }
  if (!res.body) {
    const buf = Buffer.from(await res.arrayBuffer());
    if (buf.length > maxBytes) throw new HttpError(413, `Asset file is larger than ${Math.round(maxBytes / 1024 / 1024)} MB`);
    return buf;
  }
  const reader = res.body.getReader();
  const chunks: Buffer[] = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel().catch(() => {});
        throw new HttpError(413, `Asset file is larger than ${Math.round(maxBytes / 1024 / 1024)} MB`);
      }
      chunks.push(Buffer.from(value));
    }
  } finally {
    reader.releaseLock();
  }
  return Buffer.concat(chunks, total);
}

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

  async addFromUrl(
    url: string,
    opts: { fileName?: string, mime?: string, kind?: "asset" | "reference", allowPrivate?: boolean, fetchImpl?: typeof fetch } = {},
  ): Promise<Asset> {
    const allowPrivate = opts.allowPrivate ?? process.env.WEFT_ALLOW_PRIVATE_ASSET_URLS === "1";
    const fetchFn = opts.fetchImpl || fetch;
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(new Error(`Timed out after ${FETCH_TIMEOUT_MS / 1000}s`)), FETCH_TIMEOUT_MS);
    try {
      let currentUrl = url;
      let res: Response | null = null;
      for (let hop = 0; hop <= MAX_REDIRECTS; hop++) {
        await assertSafeRemoteUrl(currentUrl, allowPrivate);
        try {
          res = await fetchFn(currentUrl, {
            redirect: "manual",
            signal: controller.signal,
            headers: { "user-agent": "weft-asset-fetcher/1.0" },
          });
        } catch (err) {
          if (err instanceof HttpError) throw err;
          throw new HttpError(502, `Failed to fetch asset URL: ${err instanceof Error ? err.message : String(err)}`);
        }
        if (res.status >= 300 && res.status < 400) {
          const loc = res.headers.get("location");
          await res.body?.cancel().catch(() => {});
          if (!loc) throw new HttpError(400, `Asset URL returned redirect (${res.status}) without Location header`);
          if (hop === MAX_REDIRECTS) throw new HttpError(400, `Too many redirects while fetching asset URL (>${MAX_REDIRECTS})`);
          currentUrl = new URL(loc, currentUrl).toString();
          res = null;
          continue;
        }
        break;
      }
      if (!res) throw new HttpError(502, "Failed to fetch asset URL");
      if (!res.ok) {
        await res.body?.cancel().catch(() => {});
        throw new HttpError(res.status >= 400 && res.status < 500 ? 400 : 502, `Failed to fetch asset URL: HTTP ${res.status}`);
      }

      const buf = await readResponseWithLimit(res, MAX_BYTES);
      if (!buf.length) throw new HttpError(400, "Remote asset response body is empty");

      const headerMime = (opts.mime || res.headers.get("content-type") || "").split(";")[0].trim().toLowerCase();
      const genericMime = !headerMime || headerMime === "application/octet-stream" || headerMime === "binary/octet-stream";
      const sniffed = sniffFormat(buf);
      const extFromMime = !genericMime ? MIME_TO_EXT[headerMime] : undefined;
      const inferredExt = extFromMime || sniffed?.ext || "";
      const resolvedMime = opts.mime || (!genericMime ? headerMime : undefined) || sniffed?.mime;

      const rawBase = opts.fileName || filenameFromDisposition(res.headers.get("content-disposition")) || filenameFromUrl(currentUrl) || "asset";
      const cleanBase = path.basename(rawBase).replace(/[^\w.\-]/g, "_").slice(0, 180) || "asset";
      const hasExt = Boolean(path.extname(cleanBase));
      const finalName = hasExt || !inferredExt ? cleanBase : `${cleanBase}.${inferredExt}`;

      return this.addUpload({ fileName: finalName, data: buf, mime: resolvedMime, kind: opts.kind });
    } finally {
      clearTimeout(timer);
    }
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
