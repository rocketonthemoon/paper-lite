// Shared types for the canvas document, used by the editor UI: `import type { Layer } from "../lib/types.ts"`.
// Matches the Go backend schema in `internal/types/types.go`. This module has no runtime code.

/** A style or attribute map as stored on a layer: camelCase keys, string values. */
export type StyleMap = Record<string, string>;

/** Which instance fields were edited away from the component (so a component update keeps them). */
export type ComponentOverrides = {
  text?: true;
  tag?: true;
  name?: true;
  classes?: true;
  styles?: string[];
  attrs?: string[];
};

/** A layer (node) in a project. Pages and artboards are layers too: a page has `parentId: null`. */
export type Layer = {
  id: string;
  name: string;
  tag: string;
  parentId: string | null;
  children: string[];
  text: string;
  styles: StyleMap;
  attrs: StyleMap;
  classes?: string[];
  slot?: string;
  componentId?: string;
  componentKey?: string;
  componentRootId?: string;
  componentOverrides?: ComponentOverrides;
  /** Artboards and their children share a `linkedGroupId` when they're "the same page at a different width".
   *  Editing any layer in the group edits every member, and the canvas can show all widths side by side. */
  linkedGroupId?: string;
  /** Extra widths the canvas can render as additional frames of this artboard (purely visual; not a link). */
  previewWidths?: number[];
};

/** One root CSS rule: a selector (".card", ".card:hover", ":root" inside @media, …), optional @media and its styles. */
export type RootCssRule = { selector: string; media?: string; styles: Record<string, string> };

export type RootCss = { vars: Record<string, string>; rules: RootCssRule[] };

/** A component's stored tree: like a layer, but nested and keyed instead of by id. */
export type ComponentTree = {
  key: string;
  slot?: string;
  tag: string;
  name: string;
  text: string;
  styles: StyleMap;
  attrs: StyleMap;
  classes?: string[];
  children: ComponentTree[];
};

export type Component = { id: string; name: string; tree: ComponentTree };

export type IconNode = { tag: string; attrs?: StyleMap; styles?: StyleMap; children: IconNode[] };
export type Icon = { name: string; viewBox?: string; attrs: StyleMap; styles?: StyleMap; children: IconNode[] };

export type CommentMessage = {
  id: string;
  author: string;
  /** An agent author's highlight colour. */
  color?: string;
  text: string;
  at: string;
  linkedStep?: { historyId: string; label: string; nodeIds: string[]; step?: number };
};

export type Comment = {
  id: string;
  nodeId: string;
  pageId?: string;
  layerName?: string;
  status: string;
  agentsCanSee: boolean;
  messages: CommentMessage[];
  readAt?: string;
  resolvedAt?: string;
  createdAt: string;
  deletedInStep?: number;
};

/** A layer described before it exists in a document (from write_html, a component or an icon): nested, no ids. */
export type LayerSpec = {
  tag: string;
  name?: string;
  text?: string;
  styles?: Record<string, unknown>;
  attrs?: Record<string, unknown>;
  classes?: string[];
  iconName?: string;
  component?: string;
  slot?: string;
  children?: LayerSpec[];
};

/** A project document. */
export type Doc = {
  version: number;
  id: string;
  name: string;
  pages: string[];
  rootId: string;
  nodes: Record<string, Layer>;
  rootCss: RootCss;
  icons: Record<string, Icon>;
  components: Record<string, Component>;
  comments: Comment[];
};

/** One side of a history step: only the layers it touched (null = didn't exist) and, when they changed, the meta. */
export type PatchMeta = {
  pages: string[];
  rootCss?: RootCss;
  icons?: Record<string, Icon>;
  components?: Record<string, Component>;
};
export type PatchSide = { nodes: Record<string, Layer | null>; meta?: PatchMeta };
export type Patch = { before: PatchSide; after: PatchSide };

/** A project in the workspace list (data/workspace.json); its document is in data/projects/<id>.json. */
export type ProjectMeta = {
  id: string;
  name: string;
  accentColor?: string;
  createdAt: string;
  updatedAt: string;
  placeholder?: boolean;
  layers?: number;
  artboards?: number;
  pages?: number;
  bg?: string;
};
export type Workspace = { activeProjectId: string | null; projects: ProjectMeta[]; placeholderChecked?: boolean };

/** One undo step: what an edit changed, who made it, and how it's labelled in the history panel. */
export type HistoryEntry = {
  id: string;
  patch: Patch;
  source: "mcp" | "you";
  agentId?: string | null;
  agentName?: string;
  /** The agent's highlight colour (its cursor and avatar colour), for agent steps. */
  agentColor?: string;
  tool: string;
  target: string;
  label: string;
  nodeIds: string[];
  layerCount: number;
  at: string;
  kind?: string;
  revertOf?: string[];
  revertedBy?: string;
  redoneBy?: string;
};
export type HistorySummary = Omit<HistoryEntry, "patch">;

/** A checkpoint as listed: a commit on `main` with weft's trailers. */
export type Checkpoint = {
  id: string;
  name: string;
  auto: boolean;
  kind: string;
  at: string;
  historyId: string | null;
  layerCount: number;
  commit?: string | null;
};

/** A project's git remote status as the browser may see it (no token). */
export type RemoteStatus =
  | { connected: false }
  | {
      connected: true;
      url: string;
      username?: string;
      hasToken: boolean;
      autoPush: boolean;
      lastPushAt: string | null;
      lastPullAt: string | null;
      lastError: string | null;
    };

/** History and checkpoint payload sent by GET /api/history and the "history" SSE event. */
export type HistoryState = {
  entries: HistorySummary[];
  cursor: number;
  limit: number;
  checkpoints: Checkpoint[];
  remote?: RemoteStatus;
};

/** A font in the library: a Google Fonts family, or an uploaded file. */
export type Font = {
  id: string;
  family: string;
  source: "google" | "upload";
  axes?: string;
  builtin?: boolean;
  weight?: number;
  style?: string;
  weightRange?: number[];
  file?: string;
  format?: string;
  originalName?: string;
  bytes?: number;
};

/** An uploaded asset (image, PDF, anything): stored under DATA_DIR/assets/files/<id>.<ext>, served at /api/assets/:file. */
export type Asset = {
  id: string;
  name: string;
  file: string;
  format?: string;
  mime?: string;
  bytes?: number;
  uploadedAt?: string;
  /** "asset" = designed for <img src=…> / href=…; "reference" = uploaded doc (PDF, screenshot, marketing page) the
   *  agent should treat as background, not a design asset. Defaults to "asset" when the field is missing on disk. */
  kind?: "asset" | "reference";
};

/** An activity session: a run of edits by you or one agent, shown (and revertible) on the dashboard. */
export type ActivitySession = {
  id: string;
  projectId: string;
  projectName: string;
  accentColor?: string;
  source: string;
  agentName?: string;
  agentId?: string;
  title: string | null;
  artboard: string;
  startedAt: string;
  updatedAt: string;
  editCount: number;
  toolCounts: Record<string, number>;
  checkpointId: string | null;
  live: boolean;
  reverted: boolean;
};
