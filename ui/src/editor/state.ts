// Editor state shared by the modules in this folder: one object, so any module can update it (an imported `let`
// can't be assigned). State only one module uses stays in that module.
import { store } from "../lib/storage.ts";
import type { Doc, Comment, Font as FontEntry } from "../lib/types.ts";
import type { DesktopServerInfo, DesktopSettings } from "../lib/desktop.ts";
import type { DistanceGuide, GapGuide, SnapLine } from "./align.ts";
export type { Doc, Comment, FontEntry };
export type ProjectRow = import("../lib/types.ts").ProjectMeta & { active?: boolean, agentEditing?: boolean };
export type AgentNode = { id: string, label: string, color: string };
export type AgentCursor = { id: string, name: string, color: string, nodeIds: string[], tool: string, detail: string, mode: string, at: number };
// The placeholder an agent put up for the one section it is about to write (start_section).
export type AgentPending = { id: string, agent: string, color: string, parentId: string, index?: number, label: string, height: number, at: number };
export type AgentActivity = { id: string, name: string, color: string, tool: string, detail: string, phase: string, mode: "plan" | "build" | "edit" | "look", at: number };
export type ToastModel = { msg: string, agent: boolean, action: string | null, onAction: (() => unknown) | null };
export type DashModalOpts = { title: string, message?: string, value?: string, okText?: string, danger?: boolean, input?: boolean,
  onOk?: (value: string | true) => unknown, onCancel?: () => unknown };
export type ActiveGuideState = {
  originEl: HTMLElement | null,
  isWorld: boolean,
  lines: SnapLine[],
  gaps: GapGuide[],
  distances: DistanceGuide[],
  hud: { x: number, y: number, text: string, centered?: boolean } | null,
} | null;

export const ed = {
  // Canvas state from the server. Null until the first project state arrives; code that can run before then checks it.
  S: ((null) as Doc | null),
  sel: (null) as string | null, // selected node id (with several selected, the one the inspector and context bar refer to)
  multi: ([]) as string[], // every selected id when more than one layer is selected (marquee, Shift+click, Ctrl+A); else empty
  pendingMulti: (null) as string[] | null, // ids to select once they arrive from the server (a duplicated multi-selection)
  hoverId: (null) as string | null,
  tool: "select",
  toolEpoch: 0, // toolEpoch counts tool picks, so a late reply can tell it was overtaken
  view: { x: 120, y: 120, z: 1 },
  projects: ([]) as ProjectRow[], // [{ id, name, updatedAt, active }]
  fontLib: ([]) as FontEntry[], // font library entries from the server
  fontsRev: 0, // the server's font library revision (get_computed_styles only trusts this tab when it matches)
  editingId: (null) as string | null,
  editOriginal: "",
  editListeners: (null) as AbortController | null,
  pendingEdit: (null) as string | null,
  pendingSel: (null) as string | null,
  selEpoch: 0, // bumps on every explicit select(); async results only auto-select if it hasn't moved
  busy: false,
  pendingRender: false, // a drag/resize is in progress; a render is waiting for it to end
  // True while the mouse button is held on the canvas. Re-rendering then would swap out the element a gesture is acting
  // on (interact.js grabs it on pointerdown, before busy is set), so live updates wait until release.
  pointerHeld: false,
  // Bumped when a layer is moved some other way than by arrow keys (drag, resize), which ends a nudge session.
  moveEpoch: 0,
  spaceDown: false,
  shiftDown: false,
  modDown: false,
  altDown: false,
  smartGuides: store.get("weft:smart-guides") !== "0",
  alignScope: (store.get("weft:align-scope") === "parent" ? "parent" : "selection") as "parent" | "selection",
  guides: (null) as ActiveGuideState,
  inspectorDirty: false,
  cssJsonOpen: false, // UX #03: collapsed raw CSS JSON by default
  comments: ([]) as Comment[], // thread comments synced via SSE
  agentNodes: ([]) as AgentNode[], // [{ id, label, color }] nodes an MCP agent is working on, in that agent's color
  agentCursors: ([]) as AgentCursor[], // live MCP agent cursors
  agentActive: ([]) as AgentActivity[], // active MCP agent sessions (even before any layer exists)
  agentPending: ([]) as AgentPending[], // placeholders for the section each agent is about to write
  followAgent: store.get("weft:follow-agent") === "1",
  followTimer: (0) as ReturnType<typeof setTimeout> | 0,
  activeThreadId: (null) as string | null,
  draftCommentNodeId: (null) as string | null,
  showResolvedPins: false,
  activitySessions: ([]) as import("../lib/types.ts").ActivitySession[], // dashboard activity sessions
  // The toast's contents are ui/src/components/Toast.svelte; this shows and hides it.
  toastNow: (null) as ToastModel | null,
  layerFilter: "",
  viewportOverrides: ({}) as Record<string, number>, // { [artboardId]: widthPx } local canvas responsive preview width
  // The dialog is ui/src/components/dashboard/DashDialog.svelte; this shows and hides it and holds its options.
  dashModalOpts: (null) as DashModalOpts | null,
  rightTab: store.get("weft:right-tab") || "design",
  renderRightPanels: (null) as (() => void) | null, // extended by later tabs (comments)
  // Desktop-only workspace/settings state (ignored when !isDesktop()).
  desktopInfo: ({ publicUrl: "", mcpUrl: "", dataDir: "", needsWorkspace: false }) as DesktopServerInfo,
  desktopSettings: (null) as DesktopSettings | null,
  workspacePickerOpen: false,
  desktopSettingsOpen: false,
};
