// Shared JSDoc types for the canvas document. This module has no runtime code; files use the types with
// `/** @typedef {import("./types.js").Layer} Layer */` and are type-checked by `npm run typecheck`.

/**
 * A style or attribute map as stored on a layer: camelCase keys, string values.
 * @typedef {Record<string, string>} StyleMap
 */

/**
 * Which instance fields were edited away from the component (so a component update keeps them).
 * @typedef {{ text?: true, tag?: true, name?: true, classes?: true, styles?: string[], attrs?: string[] }} ComponentOverrides
 */

/**
 * A layer (node) in a project. Pages and artboards are layers too: a page has `parentId: null`.
 * @typedef {{
 *   id: string,
 *   name: string,
 *   tag: string,
 *   parentId: string | null,
 *   children: string[],
 *   text: string,
 *   styles: StyleMap,
 *   attrs: StyleMap,
 *   classes?: string[],
 *   slot?: string,
 *   componentId?: string,
 *   componentKey?: string,
 *   componentRootId?: string,
 *   componentOverrides?: ComponentOverrides,
 * }} Layer
 */

/**
 * One root CSS rule: a selector (".card", ".card:hover", ":root" inside @media, …), optional @media and its styles.
 * @typedef {{ selector: string, media?: string, styles: Record<string, string> }} RootCssRule
 */

/** @typedef {{ vars: Record<string, string>, rules: RootCssRule[] }} RootCss */

/**
 * A component's stored tree: like a layer, but nested and keyed instead of by id.
 * @typedef {{ key: string, slot?: string, tag: string, name: string, text: string, styles: StyleMap, attrs: StyleMap,
 *   classes?: string[], children: ComponentTree[] }} ComponentTree
 */

/** @typedef {{ id: string, name: string, tree: ComponentTree }} Component */

/** @typedef {{ tag: string, attrs?: StyleMap, styles?: StyleMap, children: IconNode[] }} IconNode */
/** @typedef {{ name: string, viewBox?: string, attrs: StyleMap, styles?: StyleMap, children: IconNode[] }} Icon */

/**
 * @typedef {{ id: string, author: string, text: string, at: string,
 *   linkedStep?: { historyId: string, label: string, nodeIds: string[], step?: number } }} CommentMessage
 */

/**
 * @typedef {{ id: string, nodeId: string, pageId?: string, layerName?: string, status: string, agentsCanSee: boolean,
 *   messages: CommentMessage[], readAt?: string, resolvedAt?: string, createdAt: string,
 *   deletedInStep?: number }} Comment
 */

/**
 * A layer described before it exists in a document (from write_html, a component or an icon): nested, no ids.
 * @typedef {{ tag: string, name?: string, text?: string, styles?: Record<string, unknown>, attrs?: Record<string, unknown>,
 *   classes?: string[], iconName?: string, component?: string, slot?: string, children?: LayerSpec[] }} LayerSpec
 */

/**
 * A project document.
 * @typedef {{
 *   version: number,
 *   id: string,
 *   name: string,
 *   pages: string[],
 *   rootId: string,
 *   nodes: Record<string, Layer>,
 *   rootCss: RootCss,
 *   icons: Record<string, Icon>,
 *   components: Record<string, Component>,
 *   comments: Comment[],
 * }} Doc
 */

/**
 * One side of a history step: only the layers it touched (null = didn't exist) and, when they changed, the meta.
 * @typedef {{ pages: string[], rootCss?: RootCss, icons?: Record<string, Icon>, components?: Record<string, Component> }} PatchMeta
 * @typedef {{ nodes: Record<string, Layer | null>, meta?: PatchMeta }} PatchSide
 * @typedef {{ before: PatchSide, after: PatchSide }} Patch
 */

/**
 * A project in the workspace list (data/workspace.json); its document is in data/projects/<id>.json.
 * @typedef {{ id: string, name: string, accentColor?: string, createdAt: string, updatedAt: string,
 *   placeholder?: boolean, layers?: number, artboards?: number, pages?: number, bg?: string }} ProjectMeta
 * @typedef {{ activeProjectId: string | null, projects: ProjectMeta[], placeholderChecked?: boolean }} Workspace
 */

/**
 * One undo step: what an edit changed, who made it, and how it's labelled in the history panel.
 * @typedef {{
 *   id: string, patch: Patch, source: "mcp" | "you", agentId?: string | null, agentName?: string, tool: string,
 *   target: string, label: string, nodeIds: string[], layerCount: number, at: string,
 *   kind?: string, revertOf?: string[], revertedBy?: string, redoneBy?: string,
 * }} HistoryEntry
 * @typedef {Omit<HistoryEntry, "patch">} HistorySummary
 */

/**
 * A checkpoint as listed: a commit on `main` with weft's trailers.
 * @typedef {{ id: string, name: string, auto: boolean, kind: string, at: string, historyId: string | null,
 *   layerCount: number, commit?: string | null }} Checkpoint
 */

/**
 * A project's git remote status as the browser may see it (no token).
 * @typedef {{ connected: false } | {
 *   connected: true, url: string, username?: string, hasToken: boolean, autoPush: boolean,
 *   lastPushAt: string | null, lastPullAt: string | null, lastError: string | null
 * }} RemoteStatus
 */

/**
 * History and checkpoint payload sent by GET /api/history and the "history" SSE event.
 * @typedef {{ entries: HistorySummary[], cursor: number, limit: number, checkpoints: Checkpoint[], remote?: RemoteStatus }} HistoryState
 */

/**
 * A font in the library: a Google Fonts family, or an uploaded file.
 * @typedef {{ id: string, family: string, source: "google" | "upload", axes?: string, builtin?: boolean,
 *   weight?: number, style?: string, weightRange?: number[], file?: string, format?: string, originalName?: string,
 *   bytes?: number }} Font
 */

/**
 * An activity session: a run of edits by you or one agent, shown (and revertible) on the dashboard.
 * @typedef {{
 *   id: string, projectId: string, projectName: string, accentColor?: string, source: string, agentName?: string,
 *   agentId?: string, title: string | null, artboard: string, startedAt: string, updatedAt: string, editCount: number,
 *   toolCounts: Record<string, number>, checkpointId: string | null, live: boolean, reverted: boolean,
 * }} ActivitySession
 */

export {};
