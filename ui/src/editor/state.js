// Editor state shared by the modules in this folder: one object, so any module can update it (an imported `let`
// can't be assigned). State only one module uses stays in that module.
/**
 * @typedef {import("../../../server/types.js").Doc} Doc
 * @typedef {import("../../../server/types.js").Comment} Comment
 * @typedef {import("../../../server/types.js").ProjectMeta & { active?: boolean, agentEditing?: boolean }} ProjectRow
 * @typedef {import("../../../server/types.js").Font} FontEntry
 * @typedef {{ id: string, label: string, color: string }} AgentNode
 * @typedef {{ id: string, name: string, color: string, nodeIds: string[], tool: string, detail: string, mode: string, at: number }} AgentCursor
 * @typedef {{ msg: string, agent: boolean, action: string | null, onAction: (() => unknown) | null }} ToastModel
 * @typedef {{ title: string, message?: string, value?: string, okText?: string, danger?: boolean, input?: boolean,
 *   onOk?: (value: string | true) => unknown }} DashModalOpts
 */
export const ed = {
  // Canvas state from the server. Null until the first project state arrives; code that can run before then checks it.
  S: /** @type {Doc | null} */ (null),
  /** @type {string | null} */
  sel: null, // selected node id (with several selected, the one the inspector and context bar refer to)
  /** @type {string[]} */
  multi: [], // every selected id when more than one layer is selected (marquee, Shift+click, Ctrl+A); else empty
  /** @type {string[] | null} */
  pendingMulti: null, // ids to select once they arrive from the server (a duplicated multi-selection)
  /** @type {string | null} */
  hoverId: null,
  tool: "select",
  toolEpoch: 0, // toolEpoch counts tool picks, so a late reply can tell it was overtaken
  view: { x: 120, y: 120, z: 1 },
  /** @type {ProjectRow[]} */
  projects: [], // [{ id, name, updatedAt, active }]
  /** @type {FontEntry[]} */
  fontLib: [], // font library entries from the server
  fontsRev: 0, // the server's font library revision (get_computed_styles only trusts this tab when it matches)
  /** @type {string | null} */
  editingId: null,
  editOriginal: "",
  /** @type {AbortController | null} */
  editListeners: null,
  /** @type {string | null} */
  pendingEdit: null,
  /** @type {string | null} */
  pendingSel: null,
  selEpoch: 0, // bumps on every explicit select(); async results only auto-select if it hasn't moved
  busy: false,
  pendingRender: false, // a drag/resize is in progress; a render is waiting for it to end
  // True while the mouse button is held on the canvas. Re-rendering then would swap out the element a gesture is acting
  // on (interact.js grabs it on pointerdown, before busy is set), so live updates wait until release.
  pointerHeld: false,
  spaceDown: false,
  inspectorDirty: false,
  cssJsonOpen: false, // UX #03: collapsed raw CSS JSON by default
  /** @type {Comment[]} */
  comments: [], // thread comments synced via SSE
  /** @type {AgentNode[]} */
  agentNodes: [], // [{ id, label, color }] nodes an MCP agent is working on, in that agent's color
  /** @type {AgentCursor[]} */
  agentCursors: [], // live MCP agent cursors
  followAgent: localStorage.getItem("weft:follow-agent") === "1",
  /** @type {ReturnType<typeof setTimeout> | 0} */
  followTimer: 0,
  /** @type {string | null} */
  activeThreadId: null,
  /** @type {string | null} */
  draftCommentNodeId: null,
  showResolvedPins: false,
  /** @type {import("../../../server/types.js").ActivitySession[]} */
  activitySessions: [], // dashboard activity sessions
  // The toast's contents are ui/src/components/Toast.svelte; this shows and hides it.
  /** @type {ToastModel | null} */
  toastNow: null,
  layerFilter: "",
  /** @type {Record<string, number>} */
  viewportOverrides: {}, // { [artboardId]: widthPx } local canvas responsive preview width
  // The dialog is ui/src/components/dashboard/DashDialog.svelte; this shows and hides it and holds its options.
  /** @type {DashModalOpts | null} */
  dashModalOpts: null,
  rightTab: localStorage.getItem("weft:right-tab") || "design",
  /** @type {(() => void) | null} */
  renderRightPanels: null, // extended by later tabs (comments)
};
