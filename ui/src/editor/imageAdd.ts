// Image uploads from the browser: drop / paste / file-picker / fetch-URL.
//
// All paths funnel through addImageFromBlob (or addImageFromUrl, which is just
// fetch → blob → addImageFromBlob). The browser fetches, so the request can
// carry the user's cookies (private GitHub repos, signed CDN URLs, anything
// the user's browser can reach). The bytes are base64-encoded and POSTed to
// /api/assets, then a new <img> layer is created with the returned URL — so
// the resulting layer is self-contained (works offline, ships in zip exports)
// and no longer depends on the original URL.
import { ed } from "./state.ts";
import { $, api, elOf, errMsg, toast } from "./core.ts";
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

const readAsBase64 = (blob: Blob): Promise<string> => new Promise((resolve, reject) => {
  const r = new FileReader();
  r.onload = () => resolve(String(r.result).split(",")[1] || "");
  r.onerror = () => reject(r.error);
  r.readAsDataURL(blob);
});

function filenameFromUrl(u: string): string {
  try { const p = new URL(u); const seg = p.pathname.split("/").pop() || ""; return seg.includes(".") ? seg : ""; } catch { return ""; }
}

// Find the artboard a client point falls inside (or the page if none), and
// the point in artboard-local coordinates accounting for the current zoom.
function parentForPoint(clientX: number, clientY: number): { parentId: string, x: number, y: number } | null {
  const S = ed.S;
  if (!S) return null;
  const boardEl = (document.elementsFromPoint(clientX, clientY) as HTMLElement[]).find((el) => el.parentElement === $("#world") && el.dataset.nodeId);
  const boardId = boardEl?.dataset.nodeId;
  if (!boardId || boardId === S.rootId) return { parentId: S.rootId, x: 0, y: 0 };
  const br = elOf(boardId)?.getBoundingClientRect();
  if (!br) return { parentId: S.rootId, x: 0, y: 0 };
  return { parentId: boardId, x: (clientX - br.left) / ed.view.z, y: (clientY - br.top) / ed.view.z };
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
  if (!node || ed.selEpoch !== epoch) return null;
  ed.pendingSel = node.id;
  render();
  return node.id;
}

// Upload bytes to /api/assets, returning the public URL.
async function uploadBlob({ dataBase64, fileName, mime }: { dataBase64: string, fileName: string, mime: string }): Promise<string | null> {
  const a = await api("POST", "/api/assets", { fileName, dataBase64, mime });
  return a?.url || null;
}

// Encode + upload + create layer from a Blob (drag-drop, paste, file picker).
export async function addImageFromBlob(blob: Blob, point?: ImagePoint): Promise<CreatedImage | null> {
  if (!blob.type.startsWith("image/")) return null;
  if (blob.size > MAX_BYTES) { toast(`Image is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`); return null; }
  const dims = await readImageDimensions(blob);
  const dataBase64 = await readAsBase64(blob);
  const fileName = (blob instanceof File && blob.name) || `image-${Date.now()}.${blob.type.split("/")[1] || "png"}`;
  const name = fileName.replace(/\.[^.]+$/, "").replace(/[^\w.-]+/g, "-").slice(0, 60) || "Image";
  const url = await uploadBlob({ dataBase64, fileName, mime: blob.type });
  if (!url) return null;
  const id = await createImageLayer({ url, name, w: dims.w, h: dims.h, point });
  if (id) toast(`Added ${name}`);
  return id ? { id, url, name } : null;
}

// Browser fetches the URL, then uploads + creates a layer. Works for any URL
// the browser can reach (including auth-gated ones via the user's cookies).
export async function addImageFromUrl(url: string, point?: ImagePoint): Promise<CreatedImage | null> {
  const trimmed = String(url || "").trim();
  if (!trimmed) return null;
  let res: Response;
  try {
    res = await fetch(trimmed, { mode: "cors", credentials: "include" });
  } catch (err) {
    toast(`Couldn't fetch URL: ${errMsg(err)}`);
    return null;
  }
  if (!res.ok) { toast(`URL returned ${res.status} ${res.statusText}`); return null; }
  const blob = await res.blob();
  if (!blob.type.startsWith("image/")) { toast(`URL did not return an image (Content-Type: ${blob.type || "unknown"})`); return null; }
  const created = await addImageFromBlob(blob, point);
  if (created) toast(`Fetched and saved ${created.name}`);
  return created;
}

// Fetch a URL and swap the selected layer's src for the new asset URL — the
// use case the inspector "Fetch URL → asset" button covers.
export async function fetchImageToAsset(nodeId: string, url: string): Promise<boolean> {
  const trimmed = String(url || "").trim();
  if (!trimmed) return false;
  let res: Response;
  try {
    res = await fetch(trimmed, { mode: "cors", credentials: "include" });
  } catch (err) {
    toast(`Couldn't fetch URL: ${errMsg(err)}`);
    return false;
  }
  if (!res.ok) { toast(`URL returned ${res.status} ${res.statusText}`); return false; }
  const blob = await res.blob();
  if (!blob.type.startsWith("image/")) { toast(`URL did not return an image (Content-Type: ${blob.type || "unknown"})`); return false; }
  if (blob.size > MAX_BYTES) { toast(`Image is larger than ${Math.round(MAX_BYTES / 1024 / 1024)} MB`); return false; }
  const dataBase64 = await readAsBase64(blob);
  const fileName = filenameFromUrl(trimmed) || `image-${Date.now()}.${blob.type.split("/")[1] || "png"}`;
  const a = await api("POST", "/api/assets", { fileName, dataBase64, mime: blob.type });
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
  const files = await pickFiles("image/*", true);
  for (const f of files) await addImageFromBlob(f, point);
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
  const dataBase64 = await readAsBase64(file);
  const a = await api("POST", "/api/assets", { fileName: file.name, dataBase64, mime: file.type });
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
    const files = Array.from(e.dataTransfer?.files || []).filter((f) => f.type.startsWith("image/"));
    if (!files.length) return;
    const point = { clientX: e.clientX, clientY: e.clientY };
    for (const f of files) await addImageFromBlob(f, point);
  });

  window.addEventListener("paste", (e) => {
    const t = e.target as HTMLElement | null;
    if (t?.matches?.("input, textarea, select") || t?.isContentEditable) return;
    if (!ed.S) return;
    const items = Array.from(e.clipboardData?.items || []);
    const blobs = items.filter((i) => i.type.startsWith("image/")).map((i) => i.getAsFile()).filter((f): f is File => Boolean(f));
    if (!blobs.length) return;
    e.preventDefault();
    // Place the pasted image at the centre of the visible canvas — the user
    // can't have a meaningful drop point from the clipboard.
    const r = dropZone.getBoundingClientRect();
    const point = { clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 };
    blobs.forEach((b) => addImageFromBlob(b, point));
  });
}
