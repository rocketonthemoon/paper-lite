// Image uploads from the browser: drop / paste / file-picker / fetch-URL.
//
// All paths funnel through addImageFromBlob (or addImageFromUrl, which is just
// fetch → blob → addImageFromBlob; when the browser can't read the URL because
// of CORS, the server fetches it instead). The bytes are POSTed to /api/assets
// as the raw request body, then a new <img> layer is created with the returned URL — so
// the resulting layer is self-contained (works offline, ships in zip exports)
// and no longer depends on the original URL.
import { ed } from "./state.ts";
import { $, api, elOf, toast, uploadAsset } from "./core.ts";
import { uploadFonts } from "./fonts.ts";
import { promptText } from "./modals.ts";
import { render } from "./render.ts";

export type ImagePoint = { clientX: number, clientY: number } | null | undefined;

const MAX_BYTES = 25 * 1024 * 1024; // matches AssetLibrary.MAX_BYTES on the server

// Read an image blob into its natural pixel size. Falls back to 320×240 if
// the browser can't decode it (the layer will still render once the URL loads).
function readImageDimensions(blob: Blob): Promise<{ w: number, h: number }> {
  return new Promise((resolve) => {
    const url = URL.createObjectURL(blob);
    const img = new Image();
    const done = (w: number, h: number) => { resolve({ w, h }); URL.revokeObjectURL(url); };
    img.onload = () => done(img.naturalWidth || 320, img.naturalHeight || 240);
    img.onerror = () => done(320, 240);
    img.src = url;
  });
}

function filenameFromUrl(u: string): string {
  try { const p = new URL(u); const seg = p.pathname.split("/").pop() || ""; return seg.includes(".") ? seg : ""; } catch { return ""; }
}

// Find the artboard a client point falls inside (or the page if none), and
// the point in artboard-local coordinates accounting for the current zoom.
function parentForPoint(clientX: number, clientY: number): { parentId: string, x: number, y: number } | null {
  const S = ed.S;
  if (!S) return null;
  const boardEl = (document.elementsFromPoint(clientX, clientY) as HTMLElement[]).find((el) => el.parentElement === $("#world") && el.dataset.nodeId);
  let boardId = boardEl?.dataset.nodeId;
  if (!boardId || boardId === S.rootId) boardId = nearestArtboard(clientX, clientY) ?? undefined;
  if (!boardId) return { parentId: S.rootId, x: 0, y: 0 };
  const br = elOf(boardId)?.getBoundingClientRect();
  if (!br) return { parentId: S.rootId, x: 0, y: 0 };
  // A point outside the artboard (the nearest one was picked) is pulled inside it.
  const cx = Math.min(Math.max(clientX, br.left), br.right), cy = Math.min(Math.max(clientY, br.top), br.bottom);
  return { parentId: boardId, x: (cx - br.left) / ed.view.z, y: (cy - br.top) / ed.view.z };
}

// The artboard on this page closest to a screen point (0 when the point is inside it), if any is visible: an
// image pasted or dropped between artboards goes into the nearest one, not the page's first (maybe off-screen).
function nearestArtboard(clientX: number, clientY: number): string | null {
  const S = ed.S;
  if (!S) return null;
  const view = $("#stage").getBoundingClientRect();
  let best: string | null = null, bestD = Infinity;
  for (const id of S.nodes[S.rootId]?.children || []) {
    const r = elOf(id)?.getBoundingClientRect();
    if (!r || r.right < view.left || r.left > view.right || r.bottom < view.top || r.top > view.bottom) continue;
    const dx = Math.max(r.left - clientX, 0, clientX - r.right), dy = Math.max(r.top - clientY, 0, clientY - r.bottom);
    const d = Math.hypot(dx, dy);
    if (d < bestD) { bestD = d; best = id; }
  }
  return best;
}

const snap = (v: number) => Math.round(v);

export type CreatedImage = { id: string, url: string, name: string };

// Create an <img> layer at `point` (or centred on the first artboard if no
// point). The asset is already uploaded — `url` is what to put in src.
async function createImageLayer({ url, name, w, h, point, parentId: forcedParent }: { url: string, name: string, w: number, h: number, point: ImagePoint, parentId?: string }): Promise<string | null> {
  const S = ed.S;
  if (!S) return null;
  const drop = point ? parentForPoint(point.clientX, point.clientY) : null;
  const parentId = forcedParent ?? drop?.parentId ?? S.nodes[S.rootId].children[0] ?? S.rootId;
  const styles: Record<string, unknown> = { width: Math.round(w), height: Math.round(h) };
  if (point && drop && drop.parentId !== S.rootId) {
    styles.position = "absolute";
    styles.left = snap(drop.x - w / 2);
    styles.top = snap(drop.y - h / 2);
  }
  const epoch = ed.selEpoch;
  const node = await api("POST", "/api/nodes", { parentId, tag: "img", name, attrs: { src: url, alt: "" }, styles });
  if (!node) return null;
  if (ed.selEpoch === epoch) { ed.pendingSel = node.id; render(); }
  return node.id;
}

// Upload + create layer from a Blob (drag-drop, paste, file picker). `quiet` skips the per-image toast (a batch
// shows its own progress). If the layer can't be created, the just-uploaded asset is removed again instead of
// being left orphaned in the library.
export async function addImageFromBlob(blob: Blob, point?: ImagePoint, { quiet = false }: { quiet?: boolean } = {}): Promise<CreatedImage | null> {
  if (!blob.type.startsWith("image/")) return null;
  if (blob.size > MAX_BYTES) { toast(`Image is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`); return null; }
  const dims = await readImageDimensions(blob);
  const fileName = (blob instanceof File && blob.name) || `image-${Date.now()}.${blob.type.split("/")[1] || "png"}`;
  const name = fileName.replace(/\.[^.]+$/, "").replace(/[^\w.-]+/g, "-").slice(0, 60) || "Image";
  const asset = await uploadAsset(blob, fileName);
  if (!asset?.url) return null;
  const id = await createImageLayer({ url: asset.url, name, w: dims.w, h: dims.h, point });
  if (!id) {
    if (asset.id) await api("DELETE", `/api/assets/${encodeURIComponent(asset.id)}`);
    return null;
  }
  if (!quiet) toast(`Added ${name}${placedIn(id)}`);
  return { id, url: asset.url, name };
}

// " to Desktop" when the image went into an artboard, for the toast.
function placedIn(id: string) {
  const parent = ed.S?.nodes[ed.S.nodes[id]?.parentId ?? ""];
  return parent && parent.id !== ed.S?.rootId ? ` to ${parent.name}` : "";
}

// Several images (a multi-file drop, pick or paste) are added one after another, each 16px below and right of
// the previous so they don't stack exactly, with progress in a toast.
export async function addImages(blobs: Blob[], point?: ImagePoint) {
  const images = blobs.filter((b) => b.type.startsWith("image/"));
  let added = 0;
  for (const [i, b] of images.entries()) {
    if (images.length > 1) toast(`Uploading ${i + 1} of ${images.length}…`, { ms: 60_000 });
    const at = point ? { clientX: point.clientX + i * 16 * ed.view.z, clientY: point.clientY + i * 16 * ed.view.z } : point;
    if (await addImageFromBlob(b, at, { quiet: images.length > 1 })) added++;
  }
  if (images.length > 1) toast(added === images.length ? `Added ${added} images` : `Added ${added} of ${images.length} images`);
}

// Browser fetches the URL, then uploads + creates a layer. Works for any URL
// the browser can reach (including auth-gated ones via the user's cookies).
export async function addImageFromUrl(url: string, point?: ImagePoint): Promise<CreatedImage | null> {
  const trimmed = String(url || "").trim();
  if (!trimmed) return null;
  let res: Response;
  try {
    // No cookies: they'd go to an arbitrary third-party host for no benefit.
    res = await fetch(trimmed, { mode: "cors", credentials: "omit" });
  } catch {
    // Usually CORS: the page doesn't let browsers read it. The server can fetch it instead.
    return addImageViaServer(trimmed, point);
  }
  if (!res.ok) { toast(`URL returned ${res.status} ${res.statusText}`); return null; }
  const blob = await res.blob();
  if (!blob.type.startsWith("image/")) { toast(`URL did not return an image (Content-Type: ${blob.type || "unknown"})`); return null; }
  const created = await addImageFromBlob(blob, point);
  if (created) toast(`Fetched and saved ${created.name}`);
  return created;
}

// The server downloads the URL (with its private-address protection) into the asset library.
async function addImageViaServer(url: string, point?: ImagePoint): Promise<CreatedImage | null> {
  const a = await api("POST", "/api/assets", { url });
  if (!a?.url) return null;
  const dims = await new Promise<{ w: number, h: number }>((resolve) => {
    const img = new Image();
    img.onload = () => resolve({ w: img.naturalWidth || 320, h: img.naturalHeight || 240 });
    img.onerror = () => resolve({ w: 320, h: 240 });
    img.src = a.url;
  });
  const name = (filenameFromUrl(url) || "Image").replace(/\.[^.]+$/, "").replace(/[^\w.-]+/g, "-").slice(0, 60) || "Image";
  const id = await createImageLayer({ url: a.url, name, w: dims.w, h: dims.h, point });
  if (!id) { if (a.id) await api("DELETE", `/api/assets/${encodeURIComponent(a.id)}`); return null; }
  toast(`Fetched and saved ${name}`);
  return { id, url: a.url, name };
}

// Fetch a URL and swap the selected layer's src for the new asset URL — the
// use case the inspector "Fetch URL → asset" button covers.
export async function fetchImageToAsset(nodeId: string, url: string): Promise<boolean> {
  const trimmed = String(url || "").trim();
  if (!trimmed) return false;
  let res: Response | null = null;
  try {
    res = await fetch(trimmed, { mode: "cors", credentials: "omit" });
  } catch {
    res = null; // CORS (most likely): let the server fetch it
  }
  let a: { id?: string, url?: string } | null;
  let fileName = filenameFromUrl(trimmed);
  if (!res) {
    a = await api("POST", "/api/assets", { url: trimmed });
  } else {
    if (!res.ok) { toast(`URL returned ${res.status} ${res.statusText}`); return false; }
    const blob = await res.blob();
    if (!blob.type.startsWith("image/")) { toast(`URL did not return an image (Content-Type: ${blob.type || "unknown"})`); return false; }
    if (blob.size > MAX_BYTES) { toast(`Image is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`); return false; }
    fileName ||= `image-${Date.now()}.${blob.type.split("/")[1] || "png"}`;
    a = await uploadAsset(blob, fileName);
  }
  if (!a?.url) return false;
  const ok = await api("PATCH", `/api/nodes/${encodeURIComponent(nodeId)}`, { attrs: { src: a.url } });
  if (ok) toast(`Saved ${fileName} to asset library`);
  return !!ok;
}

// Open a file picker programmatically (browsers don't allow .click() on a
// detached <input>, so we append it briefly). Returns the chosen files.
function pickFiles(accept: string, multiple: boolean): Promise<File[]> {
  return new Promise((resolve) => {
    const i = document.createElement("input");
    i.type = "file"; i.accept = accept; i.multiple = multiple; i.style.display = "none";
    i.addEventListener("change", () => { resolve(Array.from(i.files || [])); i.remove(); }, { once: true });
    // If the user cancels, change never fires — clean up after a timeout.
    setTimeout(() => { if (i.parentNode) i.remove(); resolve([]); }, 60_000);
    document.body.append(i);
    i.click();
  });
}

// User picks files, each one becomes a new <img> layer.
export async function pickAndAddImages(point?: ImagePoint) {
  await addImages(await pickFiles("image/*", true), point);
}

// User pastes a URL, fetches it, creates a new <img> layer.
export async function promptAndAddImageFromUrl(point?: ImagePoint) {
  const url = await promptText("Image URL", undefined, { okText: "Add image" });
  if (!url) return;
  await addImageFromUrl(url, point);
}

// Swap the selected <img>'s src for a fetched + uploaded asset.
export async function promptAndFetchImageToAsset(nodeId: string) {
  const url = await promptText("Fetch URL and save to asset library", undefined, { okText: "Fetch & save" });
  if (!url) return;
  await fetchImageToAsset(nodeId, url);
}

// Replace an <img>'s src with an uploaded file from disk. If `file` is passed
// (the inspector's file input), use it directly — otherwise open a picker.
// Re-render and toast on success so the swap is visible.
export async function replaceImageFromFile(nodeId: string, file?: File) {
  if (!file) {
    const files = await pickFiles("image/*", false);
    if (!files.length) return;
    file = files[0];
  }
  if (!file.type.startsWith("image/")) { toast(`Not an image: ${file.name}`); return; }
  if (file.size > MAX_BYTES) { toast(`Image is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`); return; }
  const a = await uploadAsset(file, file.name);
  if (!a?.url) return;
  const ok = await api("PATCH", `/api/nodes/${encodeURIComponent(nodeId)}`, { attrs: { src: a.url } });
  if (ok) { render(); toast(`Replaced with ${file.name}`); }
}

// Wire up canvas drag-drop and global paste. Drag/drop fires on every
// elementsFromPoint hit, but #stage covers the whole canvas so one listener
// is enough. Paste is filtered: ignored while typing in an input/textarea
// (the keyboard handler already has a `typing()` check; paste events don't
// go through it).
export function setup() {
  const dropZone = $("#stage");
  let dragDepth = 0;
  const showOverlay = (on: boolean) => dropZone.classList.toggle("drop-imgs", on);
  const isFileDrag = (e: DragEvent) => Array.from(e.dataTransfer?.types || []).includes("Files");
  dropZone.addEventListener("dragenter", (e) => { if (isFileDrag(e)) { e.preventDefault(); dragDepth += 1; showOverlay(true); } });
  dropZone.addEventListener("dragover", (e) => { if (isFileDrag(e)) { e.preventDefault(); e.dataTransfer && (e.dataTransfer.dropEffect = "copy"); } });
  dropZone.addEventListener("dragleave", () => { dragDepth = Math.max(0, dragDepth - 1); if (dragDepth === 0) showOverlay(false); });
  dropZone.addEventListener("drop", async (e) => {
    if (!isFileDrag(e)) return;
    e.preventDefault();
    dragDepth = 0;
    showOverlay(false);
    const all = Array.from(e.dataTransfer?.files || []);
    const images = all.filter((f) => f.type.startsWith("image/"));
    const fonts = all.filter((f) => FONT_FILE.test(f.name));
    if (fonts.length) void uploadFonts(fonts);
    if (all.length > images.length + fonts.length) toast(images.length || fonts.length ? "Skipped files that aren't images or fonts" : "Only images (and fonts) can be dropped on the canvas");
    if (images.length) await addImages(images, { clientX: e.clientX, clientY: e.clientY });
  });
  // A file dropped anywhere else (layers panel, inspector, dashboard, top bar) would make the browser navigate
  // to it, leaving the editor and any open edit.
  window.addEventListener("dragover", (e) => { if (isFileDrag(e) && !dropZone.contains(e.target as Node)) { e.preventDefault(); if (e.dataTransfer) e.dataTransfer.dropEffect = "none"; } });
  window.addEventListener("drop", (e) => { if (isFileDrag(e) && !dropZone.contains(e.target as Node)) { e.preventDefault(); toast("Drop images on the canvas to add them"); } });

  window.addEventListener("paste", (e) => {
    const t = e.target as HTMLElement | null;
    if (t?.matches?.("input, textarea, select") || t?.isContentEditable) return;
    if (!ed.S || !canvasInFront()) return;
    const items = Array.from(e.clipboardData?.items || []);
    const blobs = items.filter((i) => i.type.startsWith("image/")).map((i) => i.getAsFile()).filter((f): f is File => Boolean(f));
    if (!blobs.length) return;
    e.preventDefault();
    // Place the pasted image at the centre of the visible canvas — the user
    // can't have a meaningful drop point from the clipboard.
    const r = dropZone.getBoundingClientRect();
    void addImages(blobs, { clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 });
  });
}

const FONT_FILE = /\.(woff2?|ttf|otf)$/i;
// Pasting adds to the canvas only when nothing covers it (the dashboard, a dialog, the command palette, a menu).
const canvasInFront = () => ["#dashboard", "#dash-modal", "#cmdk", "#project-menu", "#export-menu"].every((sel) => (document.querySelector(sel) as HTMLElement | null)?.hidden !== false);
