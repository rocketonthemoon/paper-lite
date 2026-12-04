// Dashboard (all projects): its header (search, sort, view), the card menu and dialog, and project thumbnails.
// The grid, recent list and activity feed are ../components/dashboard/*.svelte.
import { store } from "../lib/storage.ts";
import { WeftRootCss } from "../lib/root-css.ts";
import { publicOrigin } from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { $, closestTo, $input, api, once, plural, toast, migrateLSKey } from "./core.ts";
import { buildNodeEl, layerStyleList } from "./render.ts";
import { copyText, downloadZip } from "./inspector.ts";
import { dashModal, closeDashModal, openDashModal } from "./modals.ts";
import type { Layer, RootCss } from "../lib/types.ts";

export { dashModal, closeDashModal, openDashModal };
export type PreviewData = { rootIds: string[], nodes: Record<string, Layer>, rootCss?: RootCss };

export const dashEl = $("#dashboard"), dashContent = $("#dash-content"), dashMenu = $("#dash-menu");
let dashQuery = "", dashSort = "updated", dashView = migrateLSKey("weft:dash-view", "paper-lite:dash-view") || "grid";
const dashPreviews: Map<string, { key: string, data: PreviewData }> = new Map();

export function clearDashPreviews() {
  dashPreviews.clear();
}

const applyDashViewSeg = () => (document.querySelectorAll("[data-dash-view]") as NodeListOf<HTMLElement>).forEach((b) => b.classList.toggle("on", b.dataset.dashView === dashView));

function closeDashMenu() {
  dashMenu.hidden = true;
  dashContent.querySelectorAll('[data-dash-menu][aria-expanded="true"]').forEach((b) => b.setAttribute("aria-expanded", "false"));
}

export function openDashboard(open = dashEl.hidden) {
  dashEl.hidden = !open;
  closeDashMenu();
  if (open) {
    if (location.hash !== "#dashboard") history.replaceState(null, "", "#dashboard");
    renderDashboard();
    api("GET", "/api/activity").then((d) => {
      if (d?.sessions) { ed.activitySessions = d.sessions; if (!dashEl.hidden) renderDashActivity(); }
    });
  } else {
    if (location.hash === "#dashboard") history.replaceState(null, "", location.pathname + location.search);
    closeDashModal();
  }
}

function fitThumb(thumbEl: HTMLElement, preview: PreviewData) {
  const worldEl = (thumbEl.querySelector(".dash-thumb-world") as HTMLElement | null);
  if (!worldEl) return;
  if (!preview?.rootIds?.length) return;
  // Each thumbnail gets its own scoped copy of its project's root CSS and layer styles.
  const scope = thumbEl.dataset.thumbScope || (thumbEl.dataset.thumbScope = `t${Math.random().toString(36).slice(2, 9)}`);
  worldEl.dataset.scope = scope;
  let styleEl = thumbEl.querySelector("style.thumb-css");
  if (!styleEl) { styleEl = document.createElement("style"); styleEl.className = "thumb-css"; thumbEl.prepend(styleEl); }
  styleEl.textContent = WeftRootCss.canvasCss(preview.rootCss || { vars: {}, rules: [] }, layerStyleList(preview.nodes, preview.rootIds), `.dash-thumb-world[data-scope="${scope}"]`);
  worldEl.replaceChildren(...preview.rootIds.map((id) => buildNodeEl(preview.nodes, id)));
  const kids = (([...worldEl.children]) as HTMLElement[]);
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  for (const el of kids) {
    const x = el.offsetLeft, y = el.offsetTop, w = el.offsetWidth || 390, h = el.offsetHeight || 844;
    x0 = Math.min(x0, x); y0 = Math.min(y0, y);
    x1 = Math.max(x1, x + w); y1 = Math.max(y1, y + h);
  }
  if (!Number.isFinite(x0)) return;
  const bw = Math.max(1, x1 - x0), bh = Math.max(1, y1 - y0);
  const rw = thumbEl.clientWidth || 300, rh = thumbEl.clientHeight || 196;
  const pad = rw < 120 ? 4 : 14;
  const scale = Math.min((rw - pad * 2) / bw, (rh - pad * 2) / bh, 0.5);
  const tx = (rw - bw * scale) / 2 - x0 * scale;
  const ty = (rh - bh * scale) / 2 - y0 * scale;
  worldEl.style.transform = `translate(${tx}px, ${ty}px) scale(${scale})`;
}

export async function loadThumb(thumbEl: HTMLElement, p: import("./state.ts").ProjectRow) {
  const key = `${p.updatedAt}:${p.bg || ""}`;
  const cached = dashPreviews.get(p.id);
  if (cached?.key === key) return fitThumb(thumbEl, cached.data);
  const data = await api("GET", `/api/projects/${encodeURIComponent(p.id)}/preview`);
  if (!data || dashEl.hidden || !thumbEl.isConnected) return;
  dashPreviews.set(p.id, { key, data });
  fitThumb(thumbEl, data);
}

// The blank "Untitled" project the server makes so the editor always has something open isn't listed until it's
// edited: on a fresh install the dashboard shows only "New project", not a project the person never made.
const userProjects = () => ed.projects.filter((p) => !p.placeholder);

function sortedProjects() {
  const q = dashQuery.trim().toLowerCase();
  const list = userProjects().filter((p) => !q || p.name.toLowerCase().includes(q));
  if (dashSort === "name") list.sort((a, b) => a.name.localeCompare(b.name));
  else if (dashSort === "layers") list.sort((a, b) => (b.layers || 0) - (a.layers || 0) || String(b.updatedAt).localeCompare(String(a.updatedAt)));
  else list.sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt)));
  return list;
}

// The dashboard's project grid / list, recent projects and activity feed are ui/src/components/dashboard/*.svelte.
// This keeps the header (counts, search, sort, view), the card menu, the dialog and thumbnail drawing (loadThumb),
// and its delegated click listeners still handle the cards (data-open-project, data-dash-menu, data-act-revert).
export function dashModel() {
  return {
    list: sortedProjects(),
    view: dashView,
    query: dashQuery.trim(),
    recent: userProjects().sort((a, b) => String(b.updatedAt).localeCompare(String(a.updatedAt))).slice(0, 4),
    sessions: ed.activitySessions,
  };
}
export function renderDashActivity() {
  window.weft.events.dispatchEvent(new Event("dashboard"));
}
export function clearDashSearch() {
  dashQuery = ""; $input("#dash-search").value = "";
  $("#dash-search-clear").hidden = true; $("#dash-search-kbd").hidden = false;
  renderDashboard();
}

export function renderDashboard() {
  if (dashEl.hidden) return;
  const projects = userProjects();
  $("#dash-count").textContent = String(projects.length);
  $("#dash-recent-h").hidden = !projects.length;
  $("#dash-back-label").textContent = "Back to canvas";
  const totalLayers = projects.reduce((a, p) => a + (p.layers || 0), 0);
  const list = sortedProjects();
  $("#dash-heading").textContent = "All projects";
  $("#dash-summary").textContent = dashQuery.trim()
    ? `${plural(list.length, "matching project")} · ${projects.length} total`
    : projects.length ? `${plural(projects.length, "project")} · ${totalLayers.toLocaleString()} layers` : "No projects yet";
  const mcpUrlEl = $("#dash-mcp-url");
  if (mcpUrlEl) mcpUrlEl.textContent = `${publicOrigin()}/mcp`;
  window.weft.events.dispatchEvent(new Event("dashboard"));
}

export function promptNewProject() {
  openDashModal({
    title: "New project",
    message: "Creates a clean canvas synced live with MCP.",
    value: "Untitled",
    okText: "Create project",
    onOk: async (name) => {
      const res = await api("POST", "/api/projects", { name });
      if (!res) return false; // keep the dialog (and the typed name) open
      toast(`Created “${res.name}”`);
      openDashboard(false);
    },
  });
}

// One open at a time: a second click while the first project loads is ignored, instead of the dashboard
// closing on the first project and then switching again under the user.
let openingProject = false;
export async function openProjectFromDash(id: string) {
  if (openingProject) return;
  openingProject = true;
  dashEl.setAttribute("aria-busy", "true");
  try {
    if (id !== ed.S?.id && !(await api("POST", `/api/projects/${encodeURIComponent(id)}/open`))) return;
    openDashboard(false);
  } finally {
    openingProject = false;
    dashEl.removeAttribute("aria-busy");
  }
}

export const duplicateProject = once(async (pid: string) => {
  const copy = await api("POST", `/api/projects/${encodeURIComponent(pid)}/duplicate`, {});
  if (copy) toast(`Created “${copy.name}”`);
});

// A card's menu button (../components/dashboard/DashContent.svelte): open the menu (DashMenu.svelte) below it.
export function openDashMenu(pid: string, btn: HTMLElement) {
  if (!ed.projects.some((x) => x.id === pid)) return;
  closeDashMenu();
  btn.setAttribute("aria-expanded", "true");
  dashMenu.dataset.pid = pid;
  const r = btn.getBoundingClientRect();
  dashMenu.hidden = false;
  dashMenu.style.left = `${Math.max(8, Math.min(window.innerWidth - 208, r.right - 200))}px`;
  dashMenu.style.top = `${Math.min(window.innerHeight - 200, r.bottom + 4)}px`;
}

// The card menu's items, on the project it was opened for.
export async function dashMenuAction(act: string) {
  const pid = dashMenu.dataset.pid;
  const p = ed.projects.find((x) => x.id === pid);
  closeDashMenu();
  if (!p || !pid) return;
  if (act === "open") return openProjectFromDash(pid);
  if (act === "rename") return openDashModal({
    title: "Rename project",
    value: p.name,
    okText: "Rename",
    onOk: (name) => api("PATCH", `/api/projects/${encodeURIComponent(pid)}`, { name }),
  });
  if (act === "duplicate") return duplicateProject(pid);
  if (act === "export-zip") return downloadZip(pid);
  if (act === "delete") return openDashModal({
    title: `Delete ${p.name}?`,
    message: `This permanently removes ${plural(p.pages ?? 1, "page")}, ${plural(p.artboards ?? 0, "artboard")}, and ${(p.layers ?? 0).toLocaleString()} ${p.layers === 1 ? "layer" : "layers"} from disk. This action cannot be undone.`,
    okText: "Delete project",
    danger: true,
    input: false,
    onOk: () => api("DELETE", `/api/projects/${encodeURIComponent(pid)}`),
  });
}

// "Revert session" in the activity feed (DashActivity.svelte).
export const revertSession = once(revertSessionNow);
async function revertSessionNow(id: string) {
  const url = `/api/activity/${encodeURIComponent(id)}/revert`;
  // By default only this session's own changes are taken back; anything you or another agent changed since stays.
  const done = (res: { ok?: boolean, mode?: string, kept?: unknown[], keptShared?: unknown[] } | null) => {
    if (!res?.ok) return;
    if (res.mode === "restore") return toast("Restored the project to before the session");
    const kept = res.kept?.length || 0, shared = res.keptShared?.length || 0;
    toast(kept || shared
      ? `Reverted the session. Kept ${plural(kept + shared, "change")} others made afterwards`
      : "Reverted the session's changes");
  };
  const res = await api("POST", url, {}, {
    onError: (status, data) => {
      if (status !== 409 || !data?.needsRestore) return false;
      // Its steps aren't in the undo history any more (restart, or too old): offer the whole-project restore.
      const loses = data.othersEdits ? ` This also discards ${plural(data.othersEdits, "later edit")} by ${(data.othersWho || []).join(", ")}.` : "";
      openDashModal({
        title: "Restore to before this session?",
        message: `${(data.error || "").replace(/ Restore the project.*$/, "")}${loses}`,
        okText: "Restore project",
        danger: true,
        input: false,
        onOk: async () => done(await api("POST", url, { mode: "restore", force: true })),
      });
      return true;
    },
  });
  done(res);
}

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  applyDashViewSeg();

  $("#dash-btn").addEventListener("click", () => openDashboard(true));
  $("#dash-back").addEventListener("click", () => openDashboard(false));
  $("#dash-search").addEventListener("input", (e) => {
    dashQuery = (e.target as HTMLInputElement).value;
    $("#dash-search-clear").hidden = !dashQuery;
    $("#dash-search-kbd").hidden = Boolean(dashQuery);
    renderDashboard();
  });
  $("#dash-search").addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      e.stopPropagation(); e.preventDefault();
      if (dashQuery) { $("#dash-search-clear").click(); }
      else { $("#dash-search").blur(); openDashboard(false); }
    }
  });
  $("#dash-search-clear").addEventListener("click", () => { clearDashSearch(); $("#dash-search").focus(); });
  $("#dash-sort").addEventListener("change", (e) => { dashSort = (e.target as HTMLSelectElement).value; renderDashboard(); });
  (document.querySelectorAll("[data-dash-view]") as NodeListOf<HTMLElement>).forEach((b) => b.addEventListener("click", () => {
    dashView = b.dataset.dashView ?? dashView;
    store.set("weft:dash-view", dashView);
    applyDashViewSeg();
    renderDashboard();
  }));
  $("#dash-new").addEventListener("click", promptNewProject);

  $("#dash-copy-mcp")?.addEventListener("click", () => {
    copyText(`claude mcp add --transport http weft ${publicOrigin()}/mcp`, "Copied MCP command");
  });
  dashModal.addEventListener("pointerdown", (e) => { if (e.target === dashModal) closeDashModal(); });
  document.addEventListener("pointerdown", (e) => { if (!dashMenu.hidden && !closestTo(e, "#dash-menu, [data-dash-menu]")) closeDashMenu(); });
  window.addEventListener("hashchange", () => openDashboard(location.hash === "#dashboard"));
}
