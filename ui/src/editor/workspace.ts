// Desktop workspace picker, folder switching, and persistent settings coordination.
import {
  desktopAppBindings,
  folderDisplayName,
  isDesktop,
  normalizeDesktopSettings,
  setRuntimePublicUrl,
  type DesktopServerInfo,
  type DesktopSettings,
} from "../lib/desktop.ts";
import { ed } from "./state.ts";
import { $, errMsg, toast } from "./core.ts";
import { clearDashPreviews, dashEl, renderDashboard } from "./dashboard.ts";
import { closeDashModal } from "./modals.ts";
import { openProjectMenu } from "./projects.ts";
import { openExportMenu } from "./chrome.ts";
import { openCmdk } from "./cmdk.ts";
import { connect, resetSyncState } from "./sync.ts";

let activeWorkspaceDir = "";
let hasConnectedSSE = false;

export const workspacePickerEl = $("#workspace-picker");
export const desktopSettingsEl = $("#desktop-settings-modal");

export function desktopStateModel() {
  return {
    desktop: isDesktop(),
    info: ed.desktopInfo,
    settings: ed.desktopSettings,
    pickerOpen: ed.workspacePickerOpen,
    settingsOpen: ed.desktopSettingsOpen,
    pickerBusy: false,
    error: pickerError,
  };
}

// Why the last folder couldn't be opened, shown in the picker itself: on first run there's no editor behind it
// for a toast to explain anything, and the user needs to pick another folder.
let pickerError = "";

export function syncWorkspaceUI() {
  workspacePickerEl.hidden = !ed.workspacePickerOpen;
  desktopSettingsEl.hidden = !ed.desktopSettingsOpen;

  const wsCard = document.getElementById("dash-workspace-card");
  if (wsCard) {
    wsCard.hidden = !isDesktop();
    if (isDesktop()) {
      const activeDir = ed.desktopInfo.dataDir || "";
      const nameEl = document.getElementById("dash-workspace-name");
      const pathEl = document.getElementById("dash-workspace-path");
      if (nameEl) nameEl.textContent = activeDir ? folderDisplayName(activeDir) : "No workspace";
      if (pathEl) {
        const display = activeDir || ed.desktopSettings?.defaultWorkspaceDir || "Choose a folder…";
        pathEl.textContent = display;
        pathEl.title = display;
      }
    }
  }
  window.weft?.events.dispatchEvent(new Event("desktop-state"));
}

async function refreshDesktopSettings() {
  if (!isDesktop()) return null;
  try {
    const raw = await desktopAppBindings()?.GetDesktopSettings?.();
    if (raw) {
      ed.desktopSettings = normalizeDesktopSettings(raw);
      syncWorkspaceUI();
      return ed.desktopSettings;
    }
  } catch {
    // Keep existing cached settings if binding call fails.
  }
  return ed.desktopSettings;
}

export function openWorkspacePicker(open = !ed.workspacePickerOpen) {
  if (!isDesktop()) return;
  if (!open && ed.desktopInfo.needsWorkspace) return;
  ed.workspacePickerOpen = open;
  if (open) {
    openProjectMenu(false);
    openExportMenu(false);
    openCmdk(false);
    void refreshDesktopSettings();
  }
  syncWorkspaceUI();
}

export function openDesktopSettings(open = !ed.desktopSettingsOpen) {
  if (!isDesktop()) return;
  ed.desktopSettingsOpen = open;
  if (open) {
    openProjectMenu(false);
    openExportMenu(false);
    openCmdk(false);
    void refreshDesktopSettings();
  }
  syncWorkspaceUI();
}

export function handleWorkspaceChanged(
  server?: Partial<DesktopServerInfo> | null,
  settings?: Partial<DesktopSettings> | null,
) {
  if (!server) return;
  if (server.publicUrl) setRuntimePublicUrl(server.publicUrl);
  const nextDir = String(server.dataDir || "");
  const needsWorkspace = server.needsWorkspace !== undefined ? Boolean(server.needsWorkspace) : !nextDir;
  ed.desktopInfo = {
    publicUrl: server.publicUrl || ed.desktopInfo.publicUrl,
    mcpUrl: server.mcpUrl || (server.publicUrl ? `${server.publicUrl.replace(/\/+$/, "")}/mcp` : ed.desktopInfo.mcpUrl),
    port: server.port ?? ed.desktopInfo.port,
    dataDir: nextDir,
    needsWorkspace,
  };
  if (settings) {
    ed.desktopSettings = normalizeDesktopSettings(settings);
  } else {
    void refreshDesktopSettings();
  }

  if (!needsWorkspace && nextDir && (nextDir !== activeWorkspaceDir || !hasConnectedSSE)) {
    const wasOpen = Boolean(activeWorkspaceDir) && hasConnectedSSE;
    activeWorkspaceDir = nextDir;
    hasConnectedSSE = true;
    ed.workspacePickerOpen = false;
    ed.desktopSettingsOpen = false;

    if (wasOpen) {
      ed.S = null;
      ed.sel = null;
      ed.multi = [];
      ed.hoverId = null;
      ed.editingId = null;
      ed.pendingSel = null;
      ed.pendingMulti = null;
      ed.projects = [];
      ed.comments = [];
      ed.activitySessions = [];
      ed.agentNodes = [];
      ed.agentCursors = [];
      ed.agentActive = [];
      ed.agentPending = [];
      clearDashPreviews();
      resetSyncState();
      openProjectMenu(false);
      openExportMenu(false);
      openCmdk(false);
      closeDashModal();
    }

    syncWorkspaceUI();
    connect();
    if (!dashEl.hidden) renderDashboard();
    if (wasOpen) {
      toast(`Workspace switched to “${folderDisplayName(nextDir)}”`, { ms: 2400 });
    }
    return;
  }

  if (needsWorkspace) {
    activeWorkspaceDir = "";
    ed.workspacePickerOpen = true;
  }
  syncWorkspaceUI();
}

export function handleSettingsChanged(settings?: Partial<DesktopSettings> | null) {
  if (!settings) return;
  ed.desktopSettings = normalizeDesktopSettings(settings);
  syncWorkspaceUI();
}

export async function browseDesktopFolder(title = "Choose Workspace Folder", defaultDir = ""): Promise<string> {
  if (!isDesktop()) return "";
  try {
    const chosen = await desktopAppBindings()?.BrowseFolder?.(
      title,
      defaultDir || ed.desktopInfo.dataDir || ed.desktopSettings?.defaultWorkspaceDir || "",
    );
    return String(chosen || "").trim();
  } catch (err) {
    toast(errMsg(err), { ms: 4000 });
    return "";
  }
}

export async function chooseWorkspaceFolder(dir: string): Promise<boolean> {
  if (!isDesktop()) return false;
  const clean = String(dir || "").trim();
  if (!clean) return false;
  pickerError = "";
  try {
    const info = await desktopAppBindings()?.SelectWorkspace?.(clean);
    if (!info) return false;
    handleWorkspaceChanged(info, null);
    await refreshDesktopSettings();
    return true;
  } catch (err) {
    pickerError = errMsg(err);
    toast(pickerError, { ms: 4500 });
    syncWorkspaceUI();
    return false;
  }
}

export async function browseAndSelectWorkspace(): Promise<boolean> {
  const chosen = await browseDesktopFolder("Choose Workspace Folder", ed.desktopInfo.dataDir || ed.desktopSettings?.defaultWorkspaceDir || "");
  if (!chosen) return false;
  return chooseWorkspaceFolder(chosen);
}

export async function useDefaultWorkspace(): Promise<boolean> {
  const settings = ed.desktopSettings ?? (await refreshDesktopSettings());
  const defDir = settings?.defaultWorkspaceDir?.trim();
  if (!defDir) {
    toast("No default folder configured", { ms: 3000 });
    return false;
  }
  return chooseWorkspaceFolder(defDir);
}

export async function saveDesktopSettings(next: DesktopSettings): Promise<boolean> {
  if (!isDesktop()) return false;
  try {
    const saved = await desktopAppBindings()?.UpdateDesktopSettings?.(next);
    if (saved) {
      ed.desktopSettings = normalizeDesktopSettings(saved);
    }
    ed.desktopSettingsOpen = false;
    syncWorkspaceUI();
    toast("Desktop settings saved", { ms: 2200 });
    return true;
  } catch (err) {
    toast(errMsg(err), { ms: 4500 });
    return false;
  }
}

export async function removeRecentWorkspace(dir: string): Promise<void> {
  if (!isDesktop()) return;
  try {
    const updated = await desktopAppBindings()?.RemoveRecentWorkspace?.(dir);
    if (updated) {
      ed.desktopSettings = normalizeDesktopSettings(updated);
      syncWorkspaceUI();
    }
  } catch (err) {
    toast(errMsg(err), { ms: 3500 });
  }
}

export async function openFolderInOS(dir?: string): Promise<void> {
  if (!isDesktop()) return;
  try {
    const bindings = desktopAppBindings();
    const target = String(dir || "").trim();
    if (target) {
      await bindings?.OpenFolderInOS?.(target);
    } else {
      await bindings?.OpenDataFolder?.();
    }
  } catch (err) {
    toast(errMsg(err), { ms: 3500 });
  }
}

export function markInitialWorkspaceConnected(dir: string) {
  activeWorkspaceDir = dir;
  hasConnectedSSE = true;
}

export function setup() {
  workspacePickerEl.addEventListener("pointerdown", (e) => {
    if (e.target === workspacePickerEl && !ed.desktopInfo.needsWorkspace) openWorkspacePicker(false);
  });
  desktopSettingsEl.addEventListener("pointerdown", (e) => {
    if (e.target === desktopSettingsEl) openDesktopSettings(false);
  });
  document.getElementById("dash-switch-workspace")?.addEventListener("click", () => openWorkspacePicker(true));
  document.getElementById("dash-workspace-settings")?.addEventListener("click", () => openDesktopSettings(true));
  document.getElementById("dash-open-workspace")?.addEventListener("click", () => openFolderInOS());
  syncWorkspaceUI();
}
