// weft MCP tool set (68 tools). Modelled on Paper's MCP so agents can drive the canvas end to end:
// read (info / tree / nodes / comments / computed styles / screenshots / code) → write (HTML, styles, text, structure)
// → review (screenshot) → reply_to_comment / finish_working_on_nodes. Every write is one undoable step and shows live in the UI.
import * as z from "zod";
import type { Doc, Layer } from "./types.ts";
import { HttpError, didYouMean, isBaseRule } from "./model.ts";
import { WeftRootCss } from "../shared/root-css.ts";
import { MAX_MCP_BASE64_BYTES } from "./assets.ts";
import { findHistoryIndex, getHistoryState } from "./history.ts";

export const SERVER_INSTRUCTIONS = `weft is a live HTML/CSS design canvas. Layers are real DOM nodes styled by the project's shared root CSS (variables + classes) plus camelCase inline overrides.
Start every session with get_guide (once) and get_basic_info (open project, pages, artboards, fonts, openComments). Use get_selection to see what the user is focused on, and get_comments to check reviewer notes.
Style through the project's root CSS: get_root_css shows the shared variables, classes, states, @media and nested rules; update_root_css adds them (real CSS with nesting). Layers use class="card" and var(--color-primary); inline style="" only holds what differs.
Work in few, large calls: every tool call costs a full round trip. When starting a new screen, call create_artboard first (name, width, background) so the frame appears live with a loading indicator while you author update_root_css and write_html. Write a whole section or screen per write_html call, batch all style tweaks into one update_styles call and all text into one set_text_content call, and get_screenshot once a section is built, not after every small edit. save_checkpoint before major rewrites, set_session_title to label your run, reply_to_comment if responding to feedback, and call finish_working_on_nodes when done. All writes are undoable (undo).`;

const GUIDE = `# weft MCP guide

> Tip: pass \`topic\` to fetch one section instead of the whole doc (~1–2 KB instead of ~9 KB):
> "workspace" | "root-css" | "few-calls" | "workflow" | "html-rules" | "styling" | "quality".


## Workspace
- Projects (files) hold pages; pages hold artboards; artboards hold layers. One project is open at a time and the user's UI
  shows the same project and page you work on. list_projects / create_project / open_project / rename_project /
  duplicate_project / delete_project manage files; create_page / switch_page / update_page / delete_page manage pages.
- Tools act on the open project and the current page unless you pass ids from elsewhere.
- Fonts: list_fonts shows the font library (Geist + Geist Mono built in, plus user-uploaded files and Google Fonts).
  Use the returned cssFamily as fontFamily. add_font adds a Google family or a local .woff2/.woff/.ttf/.otf file.
- Assets / Images: NEVER base64-encode local or generated images into upload_asset (it burns LLM tokens and > 4 KB is refused). Use upload_asset({ url }) for remote URLs, or upload local/generated files directly over HTTP with zero tokens: curl -sS -F "file=@/path/to/image.jpg" <canvas>/api/assets (returns { url } for <img src="…">).

## Root CSS (shared styles)
- Every project has one root CSS: variables in :root and shared classes. It is the single source of truth for
  colours, type, spacing, radii and repeated components. get_root_css reads it (vars, classes, css text, usage).
- Before building screens, set up the tokens and components you need with update_root_css, e.g.
  update_root_css({ css: ":root { --color-primary: #0000ff; --space-4: 16px; --radius-md: 12px; } .card { padding: var(--space-4); border-radius: var(--radius-md); }" })
  or { vars: { "--color-primary": "#0000ff" }, classes: { card: { padding: "var(--space-4)" } } }. null removes one.
- Layers share it: <div class="card" style="gap: 8px">. Use var(--name) for every colour, font, size and spacing that
  has a variable, never the raw value.
- It is real CSS with nesting: states, breakpoints and descendants belong in the root CSS, not on layers:
    .card { padding: var(--space-4);
      &:hover { box-shadow: var(--shadow-1); }        /* :hover :focus-visible :active :disabled :first-child … */
      & .card-title { font-size: 20px; }              /* also > + ~, :not() :is() :has() :nth-child() */
      &--featured { border-color: var(--color-primary); }   /* & concatenates, like Sass: .card--featured */
      @media (max-width: 640px) { padding: var(--space-2); & .card-title { font-size: 16px; } }
    }
    @media (prefers-color-scheme: dark) { :root { --color-bg: #0a0b0d; } }
  Selectors may use classes, canvas tags and * (no ids or [attributes]). Only @media at-rules are supported.
- Cascade everywhere (canvas, screenshots, exports): :root variables → plain .class rules → the layer's own styles →
  states, @media and nested rules. So a layer's own style beats its base class, and :hover / breakpoints still apply.
- Breakpoints: screenshots render at the artboard's width; on the canvas, width queries follow each artboard's width.
  Design the mobile artboard (390px) and desktop artboard (1280px+) from the same classes.
- Inline styles are for layout and one-off overrides only. If two layers repeat the same styles, make a class.
- Changing a variable or class restyles every layer that uses it, on every screen. Removing a class removes it from
  the layers that use it. write_html and update_styles warn when a raw value duplicates a variable.
- update_root_css({ css }) merges each rule into the rule with the same selector and @media (or appends it);
  replace: true makes the text the whole root CSS, in order. get_root_css returns the nested text as css.
- Removing a property: in the vars / classes object params, set its value to null (e.g. classes: { card: { fontSize: null } }).
  Inside the css text, null is not a value — either delete the declaration or use the structured params.
- Cross-project design systems: import_root_css imports variables, classes and @media rules from another project;
  export_design_tokens / import_design_tokens convert between :root CSS variables and W3C Design Tokens (tokens.json).

## Work in few, large calls
Each tool call waits for a full model round trip, so the number of calls, not their size, sets how long a design
takes. Aim for 2–4 calls per screen, not 10–15:
- write_html: write a complete section (header + hero + cards) or a whole screen in one call. One write_html is
  one undo step, so a big call is still easy to take back. undo takes back only your own latest step, even after
  the user or another agent edited: their changes stay, and whatever you couldn't revert without overwriting them is
  listed under kept. restore_checkpoint rolls back everyone's work, so prefer undo to fix your own mistakes.
- update_styles / set_text_content / rename_nodes / move_nodes / delete_nodes take lists: collect every change you
  want and send one call, not one per layer.
- Set up all the root CSS a screen needs in one update_root_css call before writing it.
- get_screenshot when a section or screen is done, not after each tweak. get_computed_styles for several layers at once.
- Read once, then act: get_tree_summary or get_basic_info gives the ids you need for a batch of edits.

## Workflow
1. get_basic_info: project, pages, artboards on the current page (id, name, position, size), fonts, root CSS names, the user's selection, openComments count.
1b. get_root_css: the variables and classes to build with; add missing ones with update_root_css before writing layers.
2. get_selection / get_tree_summary / find_nodes / get_node_info / get_comments: read before you write. Ids are short hex strings.
3. Safety & runs: save_checkpoint before big rewrites; set_session_title("Short run summary") to name your activity session.
4. Create:
   - create_artboard first for a new screen (default 390×844; use height "fit-content" to grow with content) — this shows the screen shell + loading state immediately on the canvas while you prepare update_root_css and write_html.
   - write_html({ parentId, html }) to add content: a complete section or whole screen per call (see above).
   - write_html({ targetNodeId, mode: "replace", html }) to rebuild a layer in place.
5. Edit: update_styles, set_text_content, rename_nodes, move_nodes, duplicate_nodes, delete_nodes: one call each with every change in its list.
6. Review & collaborate: get_screenshot({ nodeIds }) or audit_artboard({ nodeIds }) once a section or screen is done (broken images, overflows, missing fonts, missing glyphs, tap targets, contrast, **sibling overlap, z-index stacking**); get_node_info({ nodeIds: [id] }) for one layer (includes box when measurable); get_computed_styles for exact values across many layers; pass viewport: {x, y, width, height} to get_screenshot for a region-only capture; **get_last_step({ historyId }) to confirm exactly which fields a batched edit touched (every write tool's response includes the historyId)**; reply_to_comment / resolve_comment on user notes.
7. Finish: finish_working_on_nodes. Use set_selection to point the user at the result.
8. Code: get_jsx({ nodeId, format: "jsx" | "html" }).

## HTML rules (write_html)
- class="card primary" applies shared classes from the root CSS (undefined ones are dropped with a warning).
  style="" holds the layer's own styles. id / <style> / scripts are ignored; put shared CSS in update_root_css.
- Allowed tags: div section header footer nav main article aside h1–h6 p span strong em small label a button img ul ol li
  figure figcaption hr br, plus svg g path circle rect ellipse line polyline polygon. Others are mapped: b→strong, i→em
  quietly; table/form/input→div with a warning.
- Nesting: SVG shapes only inside <svg>/<g>; no HTML inside SVG; nothing inside <img>/<hr>/<br>; artboards stay at
  the top level. A misplaced top-level element fails the call; a misplaced nested one is skipped with a warning.
- Name layers with data-name="Card". Text-only elements become text layers; mixed text becomes span layers.
- Reusable components: create_component({ name, html|nodeId }), instantiate_component / <div data-component="nf-card"> with data-slot="..." overrides, and update_component to propagate changes across every artboard.
- SVG: presentation attributes only (viewBox, d, fill, stroke, stroke-width, cx, cy, r, …). No url() or href.
  For repeated icons, register them once with register_icons and reference <icon name="nf-n" /> in write_html (exported HTML deduplicates repeated icons with <symbol>/<use>).
- Images: <img src="https://…" alt="…"> or an uploaded asset URL from list_assets / upload_asset / POST <canvas>/api/assets (upload generated/local files via \`curl -sS -F "file=@/path/to/img.jpg" <canvas>/api/assets\`, never base64).
- Attributes: src / href / alt, title, role, aria-* (plain text, no < >, max 200 chars), tabindex (-999…999), type on <button> (button | submit | reset), target (_blank | _self) and rel on <a>. aria-label also names the layer when there is no data-name. Event handlers (on*) are dropped with a warning; id, style and data-* are dropped.

## Styling
- Colours, fonts and spacing come from root CSS variables: color: var(--color-text).
- Prefer flexbox (display:flex; flexDirection; gap; padding) over absolute positioning.
- Numbers in update_styles become px (except opacity, zIndex, fontWeight, lineHeight, flexGrow…). null removes a property.
- Fonts: only families from list_fonts (or system-ui / serif / monospace) render. Use px for font sizes, em for letter-spacing.
- Artboards are top-level frames placed with left/top in world space. Exported code starts them at 0,0.
- Long text: give the text layer a width (or a flex parent) so it wraps.

## Quality
- One idea per write_html call keeps diffs reviewable and undo granular.
- Repeated rows (lists, nav): give icon and trailing-action slots fixed widths (flexShrink: 0) so columns align.
- If content clips, set the artboard height to "fit-content" instead of guessing a fixed height.
`;

const trunc = (s: string | undefined, n: number = 60) => (s && s.length > n ? `${s.slice(0, n - 1)}…` : s || undefined);
// Compact JSON: indentation costs agents ~40% more tokens for the same data.
const text = (value: unknown) => ({ content: [{ type: "text", text: typeof value === "string" ? value : JSON.stringify(value) }] });
// Long id lists in write results: the first few are enough to act on; the count says how many there were.
const MAX_LISTED = 50;
const capList = (list: unknown[], key: string) => (list.length > MAX_LISTED ? { [key]: list.slice(0, MAX_LISTED), [`${key}Total`]: list.length } : { [key]: list });
// Every write tool's response includes the just-committed history entry's id so the agent can call
// get_last_step({ historyId }) to see exactly which fields changed. null means no entry was added (a no-op,
// or a write that doesn't go through mutate/batch — switch_page, set_selection, finish_working_on_nodes, etc.).
const lastHistoryId = () => getHistoryState().timeline.at(-1)?.id ?? null;
// Arrays keep their shape (and `.length`); the historyId is attached as an own property so destructuring
// `const [a] = await duplicate_nodes(...)` still works, and `arr.length` reports the duplicate count.
const writeResult = <T>(result: T): T & { historyId: string | null } => {
  const historyId = lastHistoryId();
  if (Array.isArray(result)) {
    (result as unknown as Record<string, unknown>)["historyId"] = historyId;
    return result as T & { historyId: string | null };
  }
  return { ...(result as Record<string, unknown>), historyId } as T & { historyId: string | null };
};

// Per-field diff between the before/after versions of a layer in a history patch. For records like `styles`
// and `attrs`, only the keys that changed are echoed (not the unchanged ones) — agents reading the diff see
// exactly which declarations moved.
const layerDiff = (before: Layer | null, after: Layer | null): {
  status: "created" | "deleted" | "updated" | "unchanged";
  diff?: Record<string, unknown>;
  full?: Layer | null;
} => {
  if (before && !after) return { status: "deleted", full: before };
  if (!before && after) return { status: "created", full: after };
  const b = before as Layer;
  const a = after as Layer;
  const diff: Record<string, unknown> = {};
  for (const f of ["name", "tag", "parentId", "text"] as const) {
    if (b[f] !== a[f]) diff[f] = { before: b[f], after: a[f] };
  }
  if (JSON.stringify(b.classes || []) !== JSON.stringify(a.classes || [])) diff.classes = { before: b.classes || [], after: a.classes || [] };
  for (const field of ["styles", "attrs"] as const) {
    const sub: Record<string, { before: unknown, after: unknown }> = {};
    const keys = new Set([...Object.keys(b[field] || {}), ...Object.keys(a[field] || {})]);
    for (const k of keys) {
      const beforeV = (b[field] || {})[k] ?? null;
      const afterV = (a[field] || {})[k] ?? null;
      if (beforeV !== afterV) sub[k] = { before: beforeV, after: afterV };
    }
    if (Object.keys(sub).length) diff[field] = sub;
  }
  // Children list membership is intentionally omitted from the per-field diff: a created/deleted/updated
  // entry already carries the new child (and `parentId` on it), so echoing the parent's `children` array
  // would just duplicate the same change. Reorders within the same parent surface as `parentId`-only updates.
  return Object.keys(diff).length ? { status: "updated", diff } : { status: "unchanged" };
};

// Compact project-meta diff. rootCss / icons / components are heavy — just say "changed" and tell the agent
// which call gives the new state. pages is small enough to echo in full.
type MetaLike = { pages?: string[], rootCss?: unknown, icons?: unknown, components?: unknown } | undefined;
const metaDiff = (before: MetaLike, after: MetaLike): Record<string, unknown> | undefined => {
  if (!before && !after) return undefined;
  const diff: Record<string, unknown> = {};
  if (JSON.stringify(before?.pages) !== JSON.stringify(after?.pages)) diff.pages = { before: before?.pages, after: after?.pages };
  if (JSON.stringify(before?.rootCss) !== JSON.stringify(after?.rootCss)) diff.rootCss = { changed: true, hint: "get_root_css() for the new state" };
  if (JSON.stringify(before?.icons) !== JSON.stringify(after?.icons)) diff.icons = { changed: true, hint: "list_icons() for the new state" };
  if (JSON.stringify(before?.components) !== JSON.stringify(after?.components)) diff.components = { changed: true, hint: "list_components() for the new state" };
  return Object.keys(diff).length ? diff : undefined;
};
const READ = { readOnlyHint: true, openWorldHint: false };
const WRITE = { readOnlyHint: false, destructiveHint: false, openWorldHint: false };
// Unknown arguments are refused instead of silently dropped: a typo such as `style` for `styles` would otherwise
// "succeed" and change nothing. The error names the closest known key.
function editDistance(a: string, b: string) {
  const d = Array.from({ length: a.length + 1 }, (_, i) => [i, ...Array(b.length).fill(0)]);
  for (let j = 1; j <= b.length; j++) d[0][j] = j;
  for (let i = 1; i <= a.length; i++) {
    for (let j = 1; j <= b.length; j++) d[i][j] = Math.min(d[i - 1][j] + 1, d[i][j - 1] + 1, d[i - 1][j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1));
  }
  return d[a.length][b.length];
}
function strictShape<T extends import("zod").ZodRawShape>(shape: T) {
  const known = Object.keys(shape);
  return z.strictObject(shape, {
    error: (iss) => {
      if (iss.code !== "unrecognized_keys") return undefined;
      return iss.keys.map((k) => {
        const close = known
          .map((n) => ({ n, d: editDistance(k.toLowerCase(), n.toLowerCase()) }))
          .filter(({ n, d }) => d <= Math.max(2, Math.floor(n.length / 3)) || n.toLowerCase().startsWith(k.toLowerCase()) || k.toLowerCase().startsWith(n.toLowerCase()))
          .sort((x, y) => x.d - y.d)[0];
        return `Unknown argument "${k}"${close ? ` (did you mean "${close.n}"?)` : ""}; expected one of: ${known.join(", ") || "(none)"}`;
      }).join("; ");
    },
  });
}

const ids = z.array(z.string()).min(1);
const classesSchema = z.array(z.string()).max(12).describe('Shared classes from the root CSS, applied in order, e.g. ["card", "card-elevated"]');
const styleSchema = z
  .record(z.string(), z.union([z.string(), z.number(), z.null()]))
  .describe('camelCase CSS, e.g. {"backgroundColor":"#4c7dff","width":320}. Numbers become px; null removes.');

/**
 * What the tools can do to the canvas: the `mcpContext` object in index.ts. Document lookups are typed exactly;
 * the operations themselves are typed loosely until index.ts is typed.
 */
export type Op = (...args: any[]) => any;
export type McpContext = {
  state: () => import("./types.ts").Doc,
  urls: { ui: string, mcp: string },
  getNode: (id: string) => import("./types.ts").Layer,
  isPage: (id: string | null | undefined) => boolean,
  pageOf: (id: string) => string,
  artboardOf: (id: string) => string,
  artboardSize: (id: string) => { width: number, height: number },
  outline: Op, exportCode: Op, renderer: import("./renderer.ts").Renderer, measureInTab: Op, auditArtboards: Op,
  explainAudit: Op, createNode: Op, updateNode: Op, updateNodesMatching: Op, deleteNode: Op, duplicateNode: Op,
  createArtboard: Op, writeHtml: Op, batch: Op, undo: Op, redo: Op, agentStep: Op,
  selection: () => { ids: string[], at: number },
  presence: () => { id: string, label: string, color: string }[],
  touch: Op, look: Op, finishWorking: Op, focusNodes: Op,
  components: Record<"list" | "create" | "instantiate" | "update" | "remove", Op>,
  rootCss: Record<"get" | "update" | "import" | "hints", Op>,
  tokens: Record<"export" | "import", Op>,
  icons: Record<"list" | "register" | "remove", Op>,
  projects: Record<"list" | "create" | "open" | "rename" | "duplicate" | "remove", Op>,
  pages: Record<"create" | "open" | "update" | "remove", Op>,
  fonts: { list: () => (import("./types.ts").Font & { cssFamily: string })[], add: Op, remove: Op },
  assets: { list: (opts?: { kind?: "asset" | "reference" }) => import("./types.ts").Asset[], add: Op, remove: Op, library: any, publicUrl: (file: string) => string },
  checkpoints: Record<"list" | "save" | "restore", Op>,
  git: Record<"status" | "push" | "pull", Op>,
  comments: Record<"openCount" | "list" | "reply" | "resolve", Op>,
  session: { setTitle: Op },
};

/** @param ctx canvas operations provided by index.ts */
export function registerTools(mcpServer: import("@modelcontextprotocol/sdk/server/mcp.js").McpServer, ctx: McpContext) {
  // Each tool's arguments are typed from its zod input schema.
  const server = {
    registerTool: <Shape extends import("zod").ZodRawShape>(name: string, config: { description: string, inputSchema: Shape, annotations?: Record<string, boolean> }, cb: (args: import("zod").infer<import("zod").ZodObject<Shape>>) => Promise<any>) => mcpServer.registerTool(name, { ...config, inputSchema: strictShape(config.inputSchema) }, (cb as any)),
  };
  const S = () => ctx.state();
  const summary = (id: string) => {
    const n = S().nodes[id];
    if (!n) return null;
    // position + zIndex always included (free from styles). For the *rendered* bounding box (which may differ when
    // a parent uses flex/grid to lay children out), call get_computed_styles({ nodeIds: [id] }) — it returns box.
    // Defensive against missing styles object (older model state, mid-edit): fall back to undefined for each prop.
    const s = n.styles || {};
    return { id, name: n.name, tag: n.tag, text: trunc(n.text), width: s.width, height: s.height, position: s.position, zIndex: s.zIndex, classes: n.classes?.length ? n.classes : undefined, children: n.children.length || undefined };
  };
  // Linked artboards share a tree: list the other members of the same group as `artboardId`.
  const linkedSiblings = (state: Doc, artboardId: string): string[] => {
    const group = state.nodes[artboardId]?.linkedGroupId;
    if (!group) return [];
    const out: string[] = [];
    for (const pid of state.pages) {
      const page = state.nodes[pid];
      if (!page?.children) continue;
      for (const cid of page.children) {
        if (cid !== artboardId && state.nodes[cid]?.linkedGroupId === group) out.push(cid);
      }
    }
    return out;
  };

  // ---------------------------------------------------------------- read
  server.registerTool("get_guide", {
    description: "weft MCP usage guide: workflow, write_html rules, comments, checkpoints, styling and quality tips. Call once per session before other tools — or pass topic to fetch just one section (~1–2 KB instead of ~9 KB): \"workspace\" | \"root-css\" | \"few-calls\" | \"workflow\" | \"html-rules\" | \"styling\" | \"quality\". Omit topic for the whole guide.",
    inputSchema: {
      topic: z.enum(["workspace", "root-css", "few-calls", "workflow", "html-rules", "styling", "quality"]).optional()
        .describe("Section to return; omit for the whole guide."),
    },
    annotations: READ,
  }, async ({ topic }) => {
    if (!topic) return text(GUIDE);
    // Each section's slug is the title minus any parenthetical, lowercased and kebab-cased. Match either the
    // explicit alias ("few-calls" → "Work in few, large calls") or the natural slug.
    const slug = (header: string) => header.replace(/\s*\([^)]*\)\s*/g, "").trim().toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "");
    const ALIASES: Record<string, string> = { "few-calls": "work-in-few-large-calls" };
    const want = ALIASES[topic] ?? topic;
    const blocks = GUIDE.split(/^## /m).slice(1); // drop the title; each block now starts with "<header>\n…"
    const match = blocks.find((b) => slug(b.split("\n", 1)[0]) === want);
    if (!match) throw new Error(`Unknown topic "${topic}" — sections: ${blocks.map((b) => slug(b.split("\n", 1)[0])).join(", ")}`);
    return text(`## ${match}`);
  });

  server.registerTool("get_basic_info", {
    description: "Overview: open project, its pages (current one marked), artboards on the current page (id, name, x, y, size, child count) — also exposed as `artboardsById: Record<id, artboard>` for cheap lookup, layer count, font library, root CSS variable and class names, the user's selection, openComments count, and nodes agents are working on. Pass `include: [...]` to fetch just the fields you need (e.g. `[\"project\", \"artboards\"]`) and skip the rest — cheaper than dropping fields on the client side.",
    inputSchema: {
      include: z.array(z.enum(["canvas", "project", "pages", "page", "artboards", "artboardsById", "layers", "fonts", "rootCss", "selection", "openComments", "agentWorkingOn", "screenshots"])).min(1).optional()
        .describe("Subset of fields to return (default: all). Each field costs one lookup; artboardsById is redundant when artboards is included."),
    },
    annotations: READ,
  }, async ({ include }) => {
    const s = S();
    const root = s.nodes[s.rootId];
    const want = (k: string) => !include || include.includes(k as any);
    const artboards = want("artboards") ? root.children.map((id) => {
        const n = s.nodes[id];
        return { id, name: n.name, x: parseFloat(n.styles.left) || 0, y: parseFloat(n.styles.top) || 0, width: n.styles.width, height: n.styles.height, children: n.children.length, ...(n.linkedGroupId ? { linkedGroupId: n.linkedGroupId, linkedSiblings: linkedSiblings(s, id) } : {}), ...(n.previewWidths?.length ? { previewWidths: n.previewWidths } : {}) };
      }) : undefined;
    const out: Record<string, unknown> = {};
    if (want("canvas")) out.canvas = ctx.urls.ui;
    if (want("project")) out.project = { id: s.id, name: s.name };
    if (want("pages")) out.pages = s.pages.map((id) => ({ id, name: s.nodes[id].name, artboards: s.nodes[id].children.length, current: id === s.rootId || undefined }));
    if (want("page")) out.page = { id: s.rootId, name: root.name, fill: root.styles.backgroundColor || "#eef2f6" };
    if (artboards) {
      out.artboards = artboards;
      if (want("artboardsById")) out.artboardsById = Object.fromEntries(artboards.map((a) => [a.id, a]));
    } else if (want("artboardsById")) {
      // Re-derive the lookup if the caller asked only for the map, not the list.
      const list = root.children.map((id) => {
        const n = s.nodes[id];
        return { id, name: n.name, x: parseFloat(n.styles.left) || 0, y: parseFloat(n.styles.top) || 0, width: n.styles.width, height: n.styles.height, children: n.children.length, ...(n.linkedGroupId ? { linkedGroupId: n.linkedGroupId, linkedSiblings: linkedSiblings(s, id) } : {}), ...(n.previewWidths?.length ? { previewWidths: n.previewWidths } : {}) };
      });
      out.artboardsById = Object.fromEntries(list.map((a) => [a.id, a]));
    }
    if (want("layers")) out.layers = Object.keys(s.nodes).length - s.pages.length;
    if (want("fonts")) out.fonts = ctx.fonts.list().map((f) => f.cssFamily).filter((v, i, a) => a.indexOf(v) === i);
    if (want("rootCss")) out.rootCss = (({ vars, definedClasses }) => ({ vars: Object.keys(vars), classes: definedClasses }))(ctx.rootCss.get());
    if (want("selection")) out.selection = ctx.selection().ids;
    if (want("openComments")) out.openComments = ctx.comments.openCount();
    if (want("agentWorkingOn")) {
      const ids = ctx.presence().map((p) => p.id);
      Object.assign(out, ids.length > 20 ? { agentWorkingOn: ids.slice(0, 20), agentWorkingOnTotal: ids.length } : { agentWorkingOn: ids });
    }
    if (want("screenshots")) out.screenshots = ctx.renderer.available ? "available" : "unavailable (no Chrome/Chromium found; set CHROME_PATH)";
    return text(out);
  });

  server.registerTool("get_selection", {
    description: "The layers the user currently has selected in the weft UI (with their artboard). Empty when nothing is selected.",
    inputSchema: {},
    annotations: READ,
  }, async () => {
    const sel = ctx.selection();
    return text({
      updatedAt: sel.at ? new Date(sel.at).toISOString() : null,
      nodes: sel.ids.map((id) => { const sum = summary(id); return sum && !ctx.isPage(id) ? { ...sum, artboard: summary(ctx.artboardOf(id))?.name } : null; }).filter(Boolean),
    });
  });

  server.registerTool("get_tree_summary", {
    description: "Compact indented outline of a subtree: `id <tag> name [w x h] \"text\"`. Default: whole page, depth 3.",
    inputSchema: { nodeId: z.string().optional(), depth: z.number().int().min(0).max(30).optional() },
    annotations: READ,
  }, async ({ nodeId, depth = 3 }) => text(ctx.outline(nodeId || S().rootId, depth)));

  server.registerTool("get_children", {
    description: "Direct children of a layer (id, name, tag, text, size, child count). Returns a list; when there are more than `limit` (default 100) it returns { children, total, nextOffset } — call again with offset: nextOffset for the rest.",
    inputSchema: { nodeId: z.string(), offset: z.number().int().min(0).optional(), limit: z.number().int().min(1).max(500).optional() },
    annotations: READ,
  }, async ({ nodeId, offset = 0, limit = 100 }) => {
    const all = ctx.getNode(nodeId).children;
    const page = all.slice(offset, offset + limit).map(summary);
    if (offset === 0 && all.length <= limit) return text(page);
    return text({ children: page, total: all.length, offset, ...(offset + limit < all.length ? { nextOffset: offset + limit } : {}) });
  });

  server.registerTool("get_node_info", {
    description: "Everything about one layer: name, tag, text, shared classes, its own camelCase styles, attributes, parent, artboard, ancestor path, child summaries, and a rendered bounding box ({x, y, width, height} relative to its artboard) when the artboard can be measured (live editor tab or headless Chrome). Falls back gracefully without box when the renderer is unavailable. Pass fields: [...] to pick only what you need (cheaper when you already have the id and just want classes / styles / box) — e.g. fields: [\"classes\", \"styles\", \"box\"]. Pass exactly one nodeId (use get_computed_styles for batch info).",
    inputSchema: {
      nodeIds: ids,
      fields: z.array(z.enum(["id", "name", "tag", "text", "classes", "styles", "attrs", "parentId", "pageId", "artboardId", "box", "component", "path", "children"])).min(1).optional().describe("Subset of fields to return (default: all)"),
    },
    annotations: READ,
  }, async ({ nodeIds, fields }) => {
    if (nodeIds.length !== 1) throw new Error("get_node_info takes exactly one nodeId — pass nodeIds: [id]. For batch info use get_computed_styles or get_children.");
    const n = ctx.getNode(nodeIds[0]);
    if (!ctx.isPage(n.id)) ctx.look([n.id], "get_node_info", n.name);
    const want = (k: string) => !fields || fields.includes(k as any);
    // Build the path only when asked — the parent-chain walk is a few cycles but the joined string is wasted tokens
    // for an agent that already has the id.
    const path = want("path")
      ? (() => { const out = []; for (let p = S().nodes[n.parentId ?? ""]; p && !ctx.isPage(p.id); p = S().nodes[p.parentId ?? ""]) out.unshift(p.name); return out.join(" / "); })()
      : undefined;
    // Best-effort bounding box: try the live editor tab (cheap, free), fall back to headless Chrome (paid but always
    // works). Only attempt this for layers that live under an artboard — page-level and root-css callers don't have
    // a box to measure. Omit box + return a hint when neither path is available, so the agent can call
    // get_computed_styles explicitly.
    let box: { x: number, y: number, width: number, height: number, source?: "tab" | "headless" } | undefined;
    // Box sources return {x, y, width, height} even for hidden or zero-size elements (the renderer can't tell those
    // apart from a fresh layout), so we re-check here: a box with width or height below 1 px is unusable.
    const usableBox = (v: unknown): { x: number, y: number, width: number, height: number } | undefined => {
      if (!v || typeof v !== "object") return undefined;
      const b = (v as any).box;
      if (!b || typeof b !== "object") return undefined;
      const { x, y, width, height } = b;
      if (typeof x !== "number" || typeof y !== "number" || typeof width !== "number" || typeof height !== "number") return undefined;
      if (width < 1 || height < 1) return undefined;
      return { x, y, width, height };
    };
    if (want("box") && !ctx.isPage(n.id)) {
      try {
        const ab = ctx.artboardOf(n.id);
        try {
          const measured = await ctx.measureInTab({ artboardId: ab, nodeIds: [n.id], properties: ["box"] });
          const tabBox = usableBox((measured as any)?.[n.id]);
          if (tabBox) box = { ...tabBox, source: "tab" };
        } catch { /* fall through to renderer */ }
        if (!box && ctx.renderer.available) {
          try {
            const measured = await ctx.renderer.computed({ artboardId: ab, nodeIds: [n.id], ...ctx.artboardSize(ab), properties: ["box"] });
            const headlessBox = usableBox((measured as any)?.[n.id]);
            if (headlessBox) box = { ...headlessBox, source: "headless" };
          } catch { /* fall through */ }
        }
      } catch { /* orphan node — artboardOf threw (mid-edit, broken chain) — return without box */ }
    }
    const out: Record<string, unknown> = {};
    if (want("id")) out.id = n.id;
    if (want("name")) out.name = n.name;
    if (want("tag")) out.tag = n.tag;
    if (want("text")) { const t = n.text || undefined; if (t) out.text = t; }
    if (want("classes") && n.classes?.length) out.classes = n.classes;
    if (want("styles")) out.styles = n.styles;
    if (want("attrs") && Object.keys(n.attrs || {}).length) out.attrs = n.attrs;
    if (want("parentId")) out.parentId = n.parentId;
    if (want("pageId")) out.pageId = ctx.pageOf(n.id);
    if (want("artboardId") && !ctx.isPage(n.id)) out.artboardId = ctx.artboardOf(n.id);
    if (want("box") && box) out.box = box;
    if (want("component") && n.componentId) out.component = { id: n.componentId, key: n.componentKey, rootId: n.componentRootId, overrides: n.componentOverrides };
    if (want("path") && path) out.path = path;
    if (want("children")) {
      out.children = n.children.slice(0, 50).map(summary);
      if (n.children.length > 50) {
        out.childrenTotal = n.children.length;
        out.more = `get_children({ nodeId: "${n.id}", offset: 50 }) for the rest`;
      }
    }
    if (want("box") && !box && !ctx.isPage(n.id)) {
      out.hint = "box unavailable — get_computed_styles({ nodeIds: [\"<id>\"] }) for a one-off measurement";
    }
    return text(out);
  });

  server.registerTool("find_nodes", {
    description: "Search layers in the open project (all pages, in document order) by name, text, or component (case-insensitive substring on name and text), optionally filtered by tag, class, and artboard. name matches only the layer name (not the visible text); text matches only the visible text; query matches name OR text OR id (kept for backward compat — prefer name/text when you want a precise filter). component: \"<componentName>\" returns every instance of that component (discover valid names with list_components). class: \"<sharedClassName>\" matches if the layer's class list contains the class (case-sensitive, exact). Each result includes position + zIndex + classes from styles (free, no renderer cost). For the rendered bounding box of any result, call get_computed_styles({ nodeIds: [\"<id>\"] }). All provided filters AND together. Always returns { nodes, more } — `more: true` means results were capped at `limit` (default 30), narrow the query or raise limit. Pass an artboardId from a linked group and you'll get its siblings' layers too (they all share the same tree).",
    inputSchema: {
      query: z.string().optional().describe("Case-insensitive substring; matches name OR text OR id. Kept for backward compat — prefer name or text for precise filters."),
      name: z.string().optional().describe("Case-insensitive substring match on the layer name only (e.g. name: \"Hero\")."),
      text: z.string().optional().describe("Case-insensitive substring match on the layer's visible text only."),
      tag: z.string().optional(),
      class: z.string().optional().describe("Filter by shared class name (matches if the layer's class list contains this class; case-sensitive, exact token). E.g. class: \"dash-card\"."),
      component: z.string().optional().describe("Component name (case-sensitive); returns every instance of that component. Discover valid names with list_components."),
      artboardId: z.string().optional(),
      limit: z.number().int().min(1).max(200).optional(),
    },
    annotations: READ,
  }, async ({ query = "", name, text: textQ, tag, class: cls, component, artboardId, limit = 30 }) => {
    const q = query.toLowerCase();
    const nameQ = name?.toLowerCase();
    const textQLower = textQ?.toLowerCase();
    const s = S();
    // Component filter: resolve the name once, fail fast (with a did-you-mean hint) if it doesn't match anything
    // — same contract as instantiate_component.
    let componentId: string | undefined;
    if (component) {
      const comp = Object.values(s.components || {}).find((c) => c.name === component);
      if (!comp) throw new Error(`Component "${component}" not found${didYouMean("component", component, Object.values(s.components || {}))}`);
      componentId = comp.id;
    }
    const out = [];
    let more = false;
    // Document order (pages, then each tree depth-first), so results read top to bottom like the layers panel.
    const order: string[] = [];
    const walk = (id: string): void => { order.push(id); for (const c of s.nodes[id]?.children || []) walk(c); };
    for (const pid of s.pages) walk(pid);
    // Linked artboards share children: filtering by one of them should also return the same layers.
    const linkedAb = artboardId ? new Set<string>([artboardId, ...linkedSiblings(s, artboardId)]) : null;
    for (const id of order) {
      const n = s.nodes[id];
      if (!n || ctx.isPage(n.id)) continue;
      if (tag && n.tag !== tag) continue;
      // Class filter: a layer matches if its class list contains the requested class (case-sensitive, exact
      // token match — passing "btn" matches ".btn" but not ".btn-large"). Empty class list skips early.
      if (cls && !(n.classes || []).includes(cls)) continue;
      if (componentId && n.componentId !== componentId) continue;
      // `name`/`text` filters match only the named field; `query` (kept for backward compat) ORs over name+text+id.
      // All active filters must pass.
      if (nameQ && !n.name.toLowerCase().includes(nameQ)) continue;
      if (textQLower && !n.text.toLowerCase().includes(textQLower)) continue;
      if (q && !n.name.toLowerCase().includes(q) && !n.text.toLowerCase().includes(q) && n.id !== query) continue;
      if (linkedAb) {
        const ab = ctx.artboardOf(n.id);
        if (!linkedAb.has(ab)) continue;
      }
      if (out.length >= limit) { more = true; break; }
      out.push({ ...summary(n.id), artboard: s.nodes[ctx.artboardOf(n.id)]?.name, page: s.nodes[ctx.pageOf(n.id)]?.name });
    }
    // Always return the { nodes, more } shape so callers don't need a defensive Array.isArray branch.
    return text({ nodes: out, more });
  });

  server.registerTool("get_computed_styles", {
    description: "Browser-computed CSS and layout boxes (x, y, width, height relative to the artboard), measured in the user's open editor tab when it shows the artboard, else in headless Chrome. Use for exact values when exporting or checking alignment. Returns kebab-case keys (`\"font-size\"`); update_styles takes camelCase (`fontSize`) — don't paste one into the other without renaming. When neither the editor tab nor Chrome is available, falls back to a synthetic read from the layer's own inline styles + the root CSS (every value carries `source: \"synthetic\"`); box values come from the layer's own top/left/width/height.",
    inputSchema: { nodeIds: ids, properties: z.array(z.string()).optional().describe("kebab-case CSS properties (default: a common layout/typography set)") },
    annotations: READ,
  }, async ({ nodeIds, properties }) => {
    const props = properties?.length ? properties : ["display", "position", "flex-direction", "align-items", "justify-content", "gap", "padding", "margin",
      "width", "height", "color", "background-color", "border", "border-radius", "box-shadow", "opacity", "font-family", "font-size", "font-weight",
      "line-height", "letter-spacing", "text-align", "overflow"];
    const groups = new Map();
    for (const id of nodeIds) { ctx.getNode(id); const ab = ctx.artboardOf(id); groups.set(ab, [...(groups.get(ab) || []), id]); }
    ctx.look(nodeIds, "get_computed_styles", `${nodeIds.length} layer${nodeIds.length === 1 ? "" : "s"}`);
    const out: Record<string, unknown> = {};
    // Try the live editor tab first (cheap, free), then headless Chrome, then a synthetic read from the layer's
    // own styles + root CSS. The synthetic path keeps headless agents useful (no renderer in the loop) — every
    // value carries source: "synthetic" so callers can tell it from a real measurement.
    let syntheticCss: { vars: Record<string, string>, classToProps: Map<string, Record<string, string>> } | null = null;
    const getSyntheticCss = () => {
      if (syntheticCss) return syntheticCss;
      const rootCss = ctx.rootCss.get();
      const classToProps = new Map<string, Record<string, string>>();
      for (const r of rootCss.rules) {
        if (!isBaseRule(r)) continue;
        const cls = (r.selector.match(/^\.(-?[_A-Za-z][\w-]*)/) || [])[1];
        if (!cls) continue;
        classToProps.set(cls, { ...classToProps.get(cls), ...r.styles });
      }
      syntheticCss = { vars: rootCss.vars || {}, classToProps };
      return syntheticCss;
    };
    const resolveVars = (raw: string, scopeVars: Record<string, string>, globalVars: Record<string, string>, seen = new Set<string>()): string => {
      let result = "";
      for (let i = 0; i < raw.length;) {
        if (raw.startsWith("var(", i) && (i === 0 || !/[\w-]/.test(raw[i - 1]))) {
          let depth = 1, j = i + 4;
          while (j < raw.length && depth > 0) {
            if (raw[j] === "(") depth++;
            else if (raw[j] === ")") depth--;
            j++;
          }
          if (depth === 0) {
            const inner = raw.slice(i + 4, j - 1);
            const comma = inner.indexOf(",");
            const name = (comma === -1 ? inner : inner.slice(0, comma)).trim();
            const fallback = comma === -1 ? "" : inner.slice(comma + 1).trim();
            if (/^--[\w-]+$/.test(name) && !seen.has(name)) {
              const bound = scopeVars[name] ?? globalVars[name];
              if (bound != null && bound !== "") {
                const nextSeen = new Set(seen);
                nextSeen.add(name);
                result += resolveVars(bound, scopeVars, globalVars, nextSeen);
                i = j;
                continue;
              }
            }
            result += fallback ? resolveVars(fallback, scopeVars, globalVars, seen) : "";
            i = j;
            continue;
          }
        }
        result += raw[i++];
      }
      return result;
    };
    const numPx = (v: unknown) => {
      const n = parseFloat(String(v ?? ""));
      return Number.isFinite(n) ? n : null;
    };
    for (const [ab, list] of groups) {
      const fromTab = await ctx.measureInTab({ artboardId: ab, nodeIds: list, properties: props });
      let measured = fromTab;
      if (!measured) {
        try {
          measured = await ctx.renderer.computed({ artboardId: ab, nodeIds: list, ...ctx.artboardSize(ab), properties: props });
        } catch { /* fall through to synthetic */ }
      }
      if (!measured) {
        // Synthetic fallback: build the layer's effective style map from root CSS + its own inline styles.
        // The cascade order is :root variables → plain .class rules (in source order) → the layer's own styles.
        // States, @media and nested rules are out of scope for the synthetic path (they need a layout engine);
        // every value carries `source: "synthetic"` so callers can tell. `var(--name)` is resolved from
        // scoped custom properties + rootCss.vars so the values match what the canvas/exports would render.
        const { vars, classToProps } = getSyntheticCss();
        for (const id of list) {
          const layer = ctx.getNode(id);
          const merged: Record<string, string> = {};
          for (const cls of layer.classes || []) {
            const csp = classToProps.get(cls);
            if (!csp) continue;
            for (const [k, v] of Object.entries(csp)) merged[k] = v;
          }
          for (const [k, v] of Object.entries(layer.styles || {})) {
            if (v == null || v === "") continue;
            merged[k] = v;
          }
          const styles: Record<string, string> = {};
          for (const p of props) {
            const v = merged[p] ?? merged[WeftRootCss.camel(p)];
            if (v != null) styles[p] = resolveVars(v, merged, vars);
          }
          const boxVal = (k: string) => {
            const v = merged[k];
            return v == null ? null : numPx(resolveVars(v, merged, vars));
          };
          out[id] = {
            styles,
            box: {
              x: boxVal("left") ?? 0,
              y: boxVal("top") ?? 0,
              width: boxVal("width"),
              height: boxVal("height"),
            },
            source: "synthetic",
          };
        }
      } else {
        Object.assign(out, measured);
      }
    }
    return text(out);
  });

  server.registerTool("get_screenshot", {
    description: "PNG screenshot of one or more layers/artboards rendered exactly like the canvas/export (headless Chrome). Pass nodeIds: [<id>] for one or many, or omit for the user's selection / first artboard. Pass width or widths ([390, 834, 1440]) to test @media breakpoints at multiple viewports without duplicating layers. Pass viewport: {x, y, width, height} to capture only an artboard-relative rectangle instead of the full target — much smaller PNG for inspecting a single region; the same region is captured for every nodeId in the batch. By default each PNG is paired with a one-line audit summary (broken images / overflows / missing fonts / missing glyphs / tap targets / contrast / overlap / stacking) so layout issues show up alongside the image without paying for the full report — pass diagnostics: \"full\" to also get the full diagnostics JSON, or omit the audit entirely with diagnostics: \"off\". For a diagnostics-only run with no PNG (faster, no render), use audit_artboard. nodeIds take the hex ids from get_tree_summary or get_node_info — names like \"Headline\" won't match anything in the DOM.",
    inputSchema: {
      nodeIds: z.array(z.string()).min(1).max(12).optional().describe("One or more layers/artboards to capture (default: user's selection or first artboard on the current page)"),
      scale: z.number().min(0.1).max(3).optional().describe("Default 1; large frames are capped at 1600px on the long edge"),
      width: z.number().int().min(200).max(4096).optional().describe("Viewport/artboard width override in px"),
      widths: z.array(z.number().int().min(200).max(4096)).min(1).max(6).optional().describe("Capture each target across multiple widths, e.g. [390, 834, 1440]"),
      viewport: z.object({
        x: z.number().finite(),
        y: z.number().finite(),
        width: z.number().positive().max(4096),
        height: z.number().positive().max(4096),
      }).optional().describe("Artboard-relative rectangle to capture instead of the full target. width/height in px; output PNG is clipped to this rectangle so a small region yields a small payload. Coordinates may extend beyond the artboard bounds but the captured region is still clipped to the rendered DOM."),
      diagnostics: z.enum(["off", "summary", "full"]).optional().describe("Audit attachment: 'summary' (default) appends a one-line findings count; 'full' appends the complete diagnostics JSON (~50 lines); 'off' skips the audit entirely. The audit runs in the same Chrome session as the screenshot, so summary/full add no extra render cost — only off skips the work. For diagnostics without a PNG, use audit_artboard."),
      checkContrast: z.boolean().optional().describe("Include WCAG text contrast ratios in the audit (default off)"),
      checkTapTargets: z.boolean().optional().describe("Override mobile (<44px) tap-target checking — when unset, the audit enables it for widths <= 480px"),
    },
    annotations: READ,
  }, async ({ nodeIds, scale = 1, width, widths, viewport, diagnostics = "summary", checkContrast = false, checkTapTargets }) => {
    let targets;
    if (nodeIds?.length) {
      targets = [...new Set(nodeIds)];
    } else {
      const id = ctx.selection().ids[0] || S().nodes[S().rootId].children[0];
      if (!id) throw new Error("Canvas is empty");
      targets = [id];
    }
    const items = targets.map((id) => {
      const target = ctx.getNode(id);
      // getNode throws a 404 (with a did-you-mean hint over every layer in the project) when the id isn't
      // in state at all. For valid ids, the renderer loads the artboard the id lives under, so its unscoped
      // [data-layer="<id>"] selector finds the right element and never accidentally hits a sibling on a
      // different artboard. The "tiny label" symptom came from passing a NAME like "Headline" instead of a
      // hex node id — there was nothing to match in the DOM, so the renderer threw "Node has no visible box
      // to capture"; the docs now steer agents to get_tree_summary / get_node_info for the actual id.
      const ab = ctx.artboardOf(id);
      return { id, target, ab };
    });
    ctx.look(targets, "get_screenshot", items.length === 1 ? items[0].target.name : `${items.length} targets`);
    const widthList = widths?.length ? [...new Set(widths)] : (width !== undefined ? [width] : [null]);
    const content = [];
    for (const { id, ab } of items) {
      const baseSize = ctx.artboardSize(ab);
      for (const w of widthList) {
        const size = w ? { width: w, height: baseSize.height, widthOverride: w } : baseSize;
        // The MCP-facing `diagnostics` enum is richer than the renderer primitive's boolean — translate it here.
        // "off" skips the audit work entirely (cheapest); "summary"/"full" run the audit in the same Chrome
        // session as the screenshot (no extra render cost), then decide how much of the result to attach.
        const rendererDiag = diagnostics !== "off";
        const shot = await ctx.renderer.screenshot({ artboardId: ab, nodeId: id, ...size, scale, reuseDom: widthList.length > 1 || w !== null, diagnostics: rendererDiag, checkContrast, checkTapTargets, viewport });
        const vpLabel = w ? ` @ ${w}px` : (viewport ? ` @ viewport ${viewport.width}×${viewport.height}` : "");
        content.push(
          { type: "image", data: shot.png.toString("base64"), mimeType: "image/png" },
          { type: "text", text: `${S().nodes[id].name} (${id})${vpLabel} · ${shot.width}×${shot.height}px at scale ${shot.scale}` },
        );
        if (shot.diagnostics) {
          ctx.explainAudit(shot.diagnostics);
          if (diagnostics === "summary") {
            // One-line findings count: skip zero counts and pluralize. A clean audit produces no extra content
            // (no "audit: clean" line) so existing PNG-only callers see zero change when their artboards are healthy.
            const summary = shot.diagnostics.summary;
            const parts: string[] = [];
            const add = (n: number, label: string) => { if (n > 0) parts.push(`${n} ${label}${n === 1 ? "" : "s"}`); };
            add(summary.brokenImages, "broken image");
            add(summary.overflows, "overflow");
            add(summary.missingFonts, "missing font");
            add(summary.missingGlyphs, "missing glyph");
            add(summary.tapTargets, "small tap target");
            add(summary.lowContrast, "low-contrast text");
            add(summary.overlaps, "overlapping pair");
            add(summary.stacking, "stacking issue");
            if (parts.length) content.push({ type: "text", text: `audit: ${parts.join(", ")}` });
          } else {
            content.push({ type: "text", text: JSON.stringify({ diagnostics: shot.diagnostics }, null, 2) });
          }
        }
      }
    }
    return { content };
  });

  server.registerTool("audit_artboard", {
    description: "Run automated DOM & rendering diagnostics on one or more artboards (headless Chrome): broken images (naturalWidth === 0), horizontal overflow or clipped containers, unloaded custom webfonts, missing/unrendered glyphs (.notdef tofu boxes), mobile (<44px) tap targets, sibling overlap (rects sharing >100px²), z-index stacking (overlapping siblings with non-auto z-index), and optional WCAG contrast checks. Defaults to the selection or all artboards on the current page.",
    inputSchema: {
      nodeIds: z.array(z.string()).min(1).optional().describe("Artboard or layer IDs to audit (resolved to unique artboards)"),
      width: z.number().int().min(200).max(4096).optional().describe("Optional viewport width override (e.g. 390, 834, 1440)"),
      checkContrast: z.boolean().optional().describe("Check WCAG contrast ratios on text layers (4.5:1 normal, 3:1 large)"),
      checkTapTargets: z.boolean().optional().describe("Check interactive controls <44px (default: enabled when width <= 480px)"),
    },
    annotations: READ,
  }, async ({ nodeIds, width, checkContrast = false, checkTapTargets }) =>
    text(await ctx.auditArtboards({ nodeIds, width, checkContrast, checkTapTargets })));

  server.registerTool("get_last_step", {
    description: "Per-node field diff for one history step. Pass the historyId returned by any write tool's response (update_styles, write_html, set_text_content, …) to see exactly which layers this step touched and which fields changed on each — useful after batched edits when you want to confirm the targets without a fresh get_node_info on every id. Each node has status: \"created\" (the full layer is in after), \"deleted\" (the full layer is in before), or \"updated\" (a per-field diff of name / tag / parentId / text / classes / styles / attrs / children — styles and attrs show only the keys that moved). rootCss / icons / components are flagged as { changed: true } with the call to read the new state; pages echoes the before/after lists. isCurrent is true when this step is at the history cursor (the next undo would touch it); isReverted is true when an undo took it back. Throws when the historyId is no longer in the open project's undo timeline (it scrolled off the 60-step window, or the project switched).",
    inputSchema: {
      historyId: z.string().describe("Id from the last write tool's response — the just-committed undo step"),
    },
    annotations: READ,
  }, async ({ historyId }) => {
    const { timeline, cursor } = getHistoryState();
    const i = findHistoryIndex(historyId);
    if (i === -1) throw new Error(`History step "${historyId}" not found in the open project's undo timeline`);
    const e = timeline[i];
    const beforeNodes = e.patch.before.nodes;
    const afterNodes = e.patch.after.nodes;
    const ids = new Set([...Object.keys(beforeNodes), ...Object.keys(afterNodes)]);
    const nodes: Record<string, unknown>[] = [];
    for (const id of ids) {
      const before = beforeNodes[id] ?? null;
      const after = afterNodes[id] ?? null;
      const d = layerDiff(before, after);
      if (d.status === "unchanged") continue;
      // d.status can only be created/deleted/updated here, so the patch has exactly one of before/after populated
      const ref = (before || after) as Layer;
      const out: Record<string, unknown> = { id, name: ref.name, tag: ref.tag, status: d.status };
      if (d.status === "created") out.after = d.full;
      else if (d.status === "deleted") out.before = d.full;
      else out.diff = d.diff;
      nodes.push(out);
    }
    const meta = metaDiff(e.patch.before.meta as MetaLike, e.patch.after.meta as MetaLike);
    // isCurrent: this step is the latest, so a plain undo would touch it. isReverted: this step's changes are
    // not in effect right now — either the cursor moved past it (plain undo), or it was selectively reverted
    // (revertedBy set) without the revert being redone.
    const summary: Record<string, unknown> = {
      id: e.id,
      tool: e.tool,
      target: e.target,
      label: e.label,
      source: e.source,
      at: e.at,
      layerCount: e.layerCount,
      isCurrent: i === cursor,
      isReverted: i > cursor || (Boolean(e.revertedBy) && !e.redoneBy),
      ...(e.agentName ? { agentName: e.agentName } : {}),
      ...(e.kind ? { kind: e.kind } : {}),
      ...(e.revertOf?.length ? { revertOf: e.revertOf } : {}),
      nodes,
    };
    if (meta) summary.meta = meta;
    return text(summary);
  });

  server.registerTool("list_history", {
    description: "List the open project's recent history steps newest-first (no patch data — pass a step's id to get_last_step to see exactly which fields it touched). Use this to recover a historyId the agent dropped, or to review what the previous batch of edits did. limit defaults to 20; the timeline holds up to 60 steps before the oldest scrolls off.",
    inputSchema: {
      limit: z.number().int().min(1).max(60).optional().describe("Max steps to return (default 20, max 60 — the timeline's bound)."),
    },
    annotations: READ,
  }, async ({ limit = 20 }) => {
    const { timeline, cursor } = getHistoryState();
    const slice = timeline.slice(-limit).reverse();
    return text(slice.map((e, i) => {
      const real = timeline.length - 1 - i;
      return {
        id: e.id,
        tool: e.tool,
        target: e.target,
        label: e.label,
        source: e.source,
        at: e.at,
        layerCount: e.layerCount,
        isCurrent: real === cursor,
        isReverted: real > cursor || (Boolean(e.revertedBy) && !e.redoneBy),
        ...(e.agentName ? { agentName: e.agentName } : {}),
      };
    }));
  });

  server.registerTool("get_jsx", {
    description: "Code for a layer/artboard (or the whole page when nodeId is omitted): jsx = React components (declared components from create_component become <Name title=\"…\" /> with a prop per text slot; className for shared classes, inline style objects for overrides, the root CSS they use in a header comment), html = <style> with the used root CSS and .layer-<id> overrides + markup. The project .zip export links every screen to the root tokens.css (fonts, variables) and components.css (classes, layer styles), with every icon in icons.svg.",
    inputSchema: { nodeId: z.string().optional(), format: z.enum(["jsx", "html"]).optional() },
    annotations: READ,
  }, async ({ nodeId, format = "jsx" }) => {
    if (nodeId && S().nodes[nodeId] && !ctx.isPage(nodeId)) ctx.look([nodeId], "get_jsx", S().nodes[nodeId].name);
    return text(ctx.exportCode(format, nodeId));
  });

  // ---------------------------------------------------------------- root css
  server.registerTool("get_root_css", {
    description: "The project's root CSS: variables (vars), plain classes (classes), contextual rules (rules), definedClasses, nested CSS text (css), class usage counts (usage), and unreferenced unusedClasses / unusedVars. Optionally filter by classes, select fields via include, or use format: summary | css | full.",
    inputSchema: {
      include: z.array(z.enum(["vars", "classes", "rules", "definedClasses", "css", "usage", "unused", "unusedClasses", "unusedVars"])).min(1).optional().describe("Subset of fields to return"),
      classes: z.array(z.string()).min(1).optional().describe("Scope to these classes and their referenced variables"),
      format: z.enum(["summary", "names", "css", "full"]).optional().describe("names = counts + name lists only (cheapest); summary = compact counts/names + per-class usage map; css = scoped CSS string + counts; full = full object (default)"),
    },
    annotations: READ,
  }, async (args) => text(ctx.rootCss.get(args || {})));

  server.registerTool("update_root_css", {
    description: "Add or change the root CSS in one undo step. Pass css text, real CSS with nesting, states and @media (\":root { --x: 1px; } .card { padding: var(--x); &:hover { opacity: .9; } @media (max-width: 640px) { padding: 8px; } }\"), and/or vars { \"--name\": value | null } and classes { name: { camelCase: value | null } | null }. Merges into the existing root CSS unless replace: true. Pass pruneUnused: true to remove unreferenced classes and variables. Returns a concise confirmation summary (addedClasses, updatedClasses, removedClasses, warnings, classCount, varsCount, rulesCount) by default — pass verbose: true to also include definedClasses (the full list of every class name defined in the project, which can be 200+ names in a mid-size project).",
    inputSchema: {
      css: z.string().optional().describe(":root { --name: value; } plus .class { prop: value; } blocks"),
      vars: z.record(z.string(), z.union([z.string(), z.number(), z.null()])).optional(),
      classes: z.record(z.string(), z.union([styleSchema, z.null()])).optional(),
      replace: z.boolean().optional().describe("Start from an empty root CSS (classes no longer defined are removed from layers)"),
      pruneUnused: z.boolean().optional().describe("Remove unreferenced classes and variables in one undo step"),
      verbose: z.boolean().optional().describe("Include the full definedClasses list in the response (off by default; can be 200+ names)"),
    },
    annotations: WRITE,
  }, async ({ css, vars, classes, replace, pruneUnused, verbose }) => text(writeResult(await ctx.rootCss.update({ css, vars, classes, replace, pruneUnused, verbose }))));

  server.registerTool("import_root_css", {
    description: "Import root CSS variables, shared classes, states and @media rules from another project into the open project (one undo step). Optionally pass varsOnly: true or classes: [...] to scope the import. Pass verbose: true to also include the full definedClasses list in the response.",
    inputSchema: {
      sourceProjectId: z.string().describe("Id of the source project (e.g. a Design System / UI Kit project)"),
      mode: z.enum(["merge", "replace"]).optional().describe("merge (default) preserves existing vars/rules not overwritten; replace starts from empty"),
      varsOnly: z.boolean().optional().describe("Import :root variables only (skip classes and rules)"),
      classes: z.array(z.string()).optional().describe("Import only these class names (plus any rules and :root variables they reference)"),
      verbose: z.boolean().optional().describe("Include the full definedClasses list in the response (off by default)"),
    },
    annotations: WRITE,
  }, async ({ sourceProjectId, mode = "merge", varsOnly = false, classes, verbose }) =>
    text(writeResult(await ctx.rootCss.import({ sourceProjectId, mode, varsOnly, classes, verbose }))));

  server.registerTool("export_design_tokens", {
    description: "Export the open project's :root CSS variables as a W3C Design Tokens (DTCG) JSON object ($value, $type, {group.token} references). Also included as tokens.json in the project .zip export.",
    inputSchema: {},
    annotations: READ,
  }, async () => text(ctx.tokens.export()));

  server.registerTool("import_design_tokens", {
    description: "Import W3C Design Tokens (DTCG JSON object or JSON string with $value / $type / {token.ref}) into the open project's :root CSS variables in one undo step. Pass verbose: true to also include the full definedClasses list in the response.",
    inputSchema: {
      tokens: z.union([z.string(), z.record(z.string(), z.any())]).describe("W3C Design Tokens JSON object or serialized JSON string"),
      mode: z.enum(["merge", "replace"]).optional().describe("merge (default) adds/updates variables; replace removes existing :root variables not in the imported tokens while keeping classes"),
      verbose: z.boolean().optional().describe("Include the full definedClasses list in the response (off by default)"),
    },
    annotations: WRITE,
  }, async ({ tokens, mode = "merge", verbose }) => text(writeResult(await ctx.tokens.import({ tokens, mode, verbose }))));

  // ---------------------------------------------------------------- write
  server.registerTool("write_html", {
    description: "Add designs by writing HTML: class=\"card\" for shared root CSS classes, inline style=\"\" for overrides (use var(--name) for root variables). Default: append the parsed elements as children of parentId (omit parentId to create top-level artboards). mode=replace swaps targetNodeId for the parsed elements. Returns created ids. Write a whole section or screen per call rather than many small calls. See get_guide for the HTML rules.",
    inputSchema: {
      html: z.string().min(1),
      parentId: z.string().optional(),
      targetNodeId: z.string().optional(),
      mode: z.enum(["insert-children", "replace"]).optional(),
      index: z.number().int().optional().describe("Insert position among siblings (default: end)"),
      lint: z.boolean().optional().describe("Design system lint hints for un-tokenized spacing, radii, font sizes and colors (default: true)"),
    },
    annotations: WRITE,
  }, async ({ html, parentId, targetNodeId, mode = "insert-children", index, lint = true }) => {
    const res = ctx.writeHtml({ html, parentId, targetNodeId, mode, index, lint });
    ctx.touch(res.created.map((c: { id: string }) => c.id), "write_html", res.created[0]?.name || "");
    return text(writeResult({ ...res, ...capList(res.created, "created") }));
  });

  server.registerTool("create_artboard", {
    description: "Create an empty top-level artboard (screen) on the current page (unless pageId is passed). Placed to the right of existing artboards unless x/y are given. Height may be \"fit-content\". Pass linkedTo: <artboardId> to make the new artboard a sibling that shares the source's layer tree at a different width (every write to one shows up in every member of the group). Pass previewWidths: [768, 1280] to store extra widths the canvas can render as additional frames of the same artboard.",
    inputSchema: {
      name: z.string().optional(),
      width: z.union([z.number(), z.string()]).optional(),
      height: z.union([z.number(), z.string()]).optional(),
      x: z.number().optional(), y: z.number().optional(),
      styles: styleSchema.optional(),
      pageId: z.string().optional().describe("Default: the current page at call time"),
      linkedTo: z.string().optional().describe("Artboard id whose layer tree the new artboard shares (edits to either show up in both)"),
      previewWidths: z.array(z.number().int().min(200).max(4096)).optional().describe("Extra widths the canvas can show as additional frames of this artboard (purely visual)"),
    },
    annotations: WRITE,
  }, async ({ name = "Frame", width = 390, height = 844, x, y, styles = {}, pageId, linkedTo, previewWidths }) => {
    const node = ctx.createArtboard({ name, width, height, x, y, styles, pageId, linkedTo, previewWidths });
    ctx.touch([node.id], "create_artboard", node.name);
    const sum = summary(node.id);
    return text(sum ? writeResult(sum) : { error: "Node not found", id: node.id });
  });

  server.registerTool("create_node", {
    description: "Create a single layer (prefer write_html for anything with children).",
    inputSchema: {
      parentId: z.string(), name: z.string().optional(), tag: z.string().optional(), text: z.string().optional(),
      classes: classesSchema.optional(),
      styles: styleSchema.optional(), attrs: z.record(z.string(), z.string()).optional(), index: z.number().int().optional(),
    },
    annotations: WRITE,
  }, async (args) => {
    const n = ctx.createNode(args, "mcp");
    ctx.touch([n.id], "create_node", n.name);
    const hints = args.styles ? ctx.rootCss.hints([n.id], { props: Object.keys(args.styles) }) : [];
    const sum = summary(n.id);
    return text(sum ? writeResult(hints.length ? { ...sum, hints } : sum) : { error: "Node not found", id: n.id });
  });

  server.registerTool("update_styles", {
    description: "Batch style changes in one undo step: [{ nodeIds: [...], styles: { camelCase: value | null } }]. Put every style change you have in one call. Takes camelCase keys (`fontSize`); get_computed_styles returns kebab-case — copy-pasting its output into styles is a silent no-op until you rename. For \"every layer matching a filter\" (e.g. class X, or under nodeId Y) prefer update_nodes_matching — it saves a find_nodes round-trip.",
    inputSchema: {
      updates: z.array(strictShape({ nodeIds: ids, styles: styleSchema })).min(1),
      lint: z.boolean().optional().describe("Design system lint hints for un-tokenized spacing, radii, font sizes and colors (default: true)"),
    },
    annotations: WRITE,
  }, async ({ updates, lint = true }) => {
    const keys = [...new Set(updates.flatMap((u) => Object.keys(u.styles || {})))].slice(0, 3).join(", ");
    const targetIds = updates.flatMap((u) => u.nodeIds);
    const targetName = targetIds.length === 1 ? S().nodes[targetIds[0]]?.name : `${targetIds.length} layers`;
    const touched = ctx.batch("mcp", () => updates.flatMap((u) => u.nodeIds.map((id) => ctx.updateNode(id, { styles: u.styles }, "mcp").id)), {
      tool: "update_styles",
      target: targetName,
      nodeIds: targetIds,
    });
    ctx.touch(touched, "update_styles", keys);
    const hints = ctx.rootCss.hints(touched, { lint, props: updates.flatMap((u) => Object.keys(u.styles || {})) });
    return text(writeResult(hints.length ? { updated: touched.length, hints } : { updated: touched.length }));
  });

  const nodePatchFields = {
    name: z.string().optional(),
    tag: z.string().optional(),
    text: z.string().optional(),
    classes: classesSchema.optional(),
    addClasses: classesSchema.optional().describe("Append shared classes without replacing existing ones"),
    removeClasses: z.array(z.string()).max(12).optional().describe("Remove shared classes from the layer"),
    styles: styleSchema.optional(),
    replaceStyles: z.boolean().optional(),
    attrs: z.record(z.string(), z.union([z.string(), z.null()])).optional(),
    detachComponent: z.boolean().optional().describe("Detach this layer's component instance link so master updates no longer affect it"),
  };

  server.registerTool("update_node", {
    description: "Patch one layer (nodeId, ...) or many layers in one undo step (updates: [{ nodeId, ... }]). Supports name, tag, text, classes, addClasses, removeClasses, styles (merged unless replaceStyles), attrs, detachComponent.",
    inputSchema: {
      nodeId: z.string().optional(),
      ...nodePatchFields,
      updates: z.array(strictShape({ nodeId: z.string(), ...nodePatchFields })).min(1).optional().describe("Batch multiple node updates in one undo step"),
    },
    annotations: WRITE,
  }, async ({ nodeId, updates, ...patch }) => {
    if (updates && nodeId) throw new Error("Pass either nodeId or updates, not both");
    if (updates?.length) {
      const targetIds = updates.map((u) => u.nodeId);
      const targetName = targetIds.length === 1 ? (updates[0].name || S().nodes[targetIds[0]]?.name) : `${targetIds.length} layers`;
      const updated: import("./types.ts").Layer[] = ctx.batch("mcp", () => updates.map(({ nodeId: id, ...p }) => ctx.updateNode(id, p, "mcp")), {
        tool: "update_node",
        target: targetName,
        nodeIds: targetIds,
      });
      ctx.touch(targetIds, "update_node", targetName);
      const hints = updates.some((u) => u.styles) ? ctx.rootCss.hints(targetIds, { props: updates.flatMap((u) => Object.keys(u.styles || {})) }) : [];
      return text(writeResult(hints.length ? { updated: updated.length, nodes: updated.map((n) => summary(n.id)), hints } : { updated: updated.length, nodes: updated.map((n) => summary(n.id)) }));
    }
    if (!nodeId) throw new Error("Provide nodeId or updates");
    if (!Object.values(patch).some((v) => v !== undefined)) throw new Error("Nothing to update: pass name, tag, text, classes, addClasses, removeClasses, styles, attrs or detachComponent");
    const n = ctx.updateNode(nodeId, patch, "mcp", { tool: "update_node", target: patch.name || S().nodes[nodeId]?.name, nodeIds: [nodeId] });
    ctx.touch([nodeId], "update_node", patch.styles ? Object.keys(patch.styles).slice(0, 2).join(", ") : n.name);
    const sum = summary(nodeId);
    return text(sum ? writeResult(sum) : { error: "Node not found", id: nodeId });
  });

  server.registerTool("update_nodes_matching", {
    description: "Patch every layer matching filters (artboardIds, pageId, query, tag, hasClass) in one undo step. Supports addClasses, removeClasses, classes, styles, replaceStyles, attrs.",
    inputSchema: {
      artboardIds: z.array(z.string()).min(1).optional(),
      pageId: z.string().optional(),
      query: z.string().optional(),
      tag: z.string().optional(),
      hasClass: z.string().optional(),
      classes: classesSchema.optional(),
      addClasses: classesSchema.optional(),
      removeClasses: z.array(z.string()).max(12).optional(),
      styles: styleSchema.optional(),
      replaceStyles: z.boolean().optional(),
      attrs: z.record(z.string(), z.union([z.string(), z.null()])).optional(),
    },
    annotations: WRITE,
  }, async (args) => {
    const res = ctx.updateNodesMatching(args, "mcp");
    if (res.nodeIds.length) ctx.touch(res.nodeIds, "update_nodes_matching", `${res.updated} layers`);
    const hints = args.styles && res.nodeIds.length ? ctx.rootCss.hints(res.nodeIds, { props: Object.keys(args.styles) }) : [];
    const out = { ...res, ...capList(res.nodeIds, "nodeIds") };
    return text(writeResult(hints.length ? { ...out, hints } : out));
  });

  server.registerTool("set_text_content", {
    description: "Set the text of text layers in one undo step: [{ nodeId, text }].",
    inputSchema: { updates: z.array(strictShape({ nodeId: z.string(), text: z.string() })).min(1) },
    annotations: WRITE,
  }, async ({ updates }) => {
    const targetIds = updates.map((u) => u.nodeId);
    const targetName = targetIds.length === 1 ? S().nodes[targetIds[0]]?.name : `${targetIds.length} layers`;
    ctx.batch("mcp", () => updates.forEach((u) => ctx.updateNode(u.nodeId, { text: u.text }, "mcp")), {
      tool: "set_text_content",
      target: targetName,
      nodeIds: targetIds,
    });
    ctx.touch(targetIds, "set_text_content", targetName);
    return text(writeResult({ updated: updates.length }));
  });

  server.registerTool("rename_nodes", {
    description: "Rename layers in one undo step: [{ nodeId, name }].",
    inputSchema: { updates: z.array(strictShape({ nodeId: z.string(), name: z.string().min(1) })).min(1) },
    annotations: WRITE,
  }, async ({ updates }) => {
    const targetIds = updates.map((u) => u.nodeId);
    const targetName = updates.length === 1 ? updates[0].name : `${updates.length} layers`;
    ctx.batch("mcp", () => updates.forEach((u) => ctx.updateNode(u.nodeId, { name: u.name }, "mcp")), {
      tool: "rename_nodes",
      target: targetName,
      nodeIds: targetIds,
    });
    return text(writeResult({ renamed: updates.length }));
  });

  server.registerTool("duplicate_nodes", {
    description: "Duplicate layers (with children) next to the originals. Returns the new ids in the same order.",
    inputSchema: { nodeIds: ids },
    annotations: WRITE,
  }, async ({ nodeIds }) => {
    const targetName = nodeIds.length === 1 ? S().nodes[nodeIds[0]]?.name : `${nodeIds.length} layers`;
    const created = ctx.batch("mcp", () => nodeIds.map((id) => ctx.duplicateNode(id, "mcp").id), {
      tool: "duplicate_nodes",
      target: targetName,
    });
    ctx.touch(created, "duplicate_nodes", targetName);
    return text(writeResult(created.map(summary)));
  });

  server.registerTool("delete_artboard", {
    description: "Delete a top-level artboard and every layer inside it (one undo step). Refuses to delete a page or a layer that's nested inside an artboard — pass an artboard id (direct child of a page, the same id you'd see in get_basic_info's `artboards` list).",
    inputSchema: { nodeId: z.string() },
    annotations: { ...WRITE, destructiveHint: true },
  }, async ({ nodeId }) => {
    const n = S().nodes[nodeId];
    if (!n) throw new Error(`Node "${nodeId}" not found`);
    if (n.parentId === null || !ctx.isPage(n.parentId)) throw new Error(`Node "${nodeId}" is not an artboard (artboards are direct children of a page — see get_basic_info's artboards list)`);
    const targetName = n.name || "Artboard";
    const deleted = ctx.batch("mcp", () => ctx.deleteNode(nodeId, "mcp").deleted, {
      tool: "delete_artboard",
      target: targetName,
    });
    return text(writeResult({ deleted: deleted.length }));
  });

  server.registerTool("delete_nodes", {
    description: "Delete layers and their descendants (one undo step). Ids already removed with an ancestor are skipped.",
    inputSchema: { nodeIds: ids },
    annotations: { ...WRITE, destructiveHint: true },
  }, async ({ nodeIds }) => {
    // Every id must exist up front, like every other tool (a mistyped id used to be skipped without a word).
    const missing = nodeIds.filter((id) => !S().nodes[id]);
    if (missing.length) throw new Error(`Node${missing.length > 1 ? "s" : ""} ${missing.map((id) => `"${id}"`).join(", ")} not found; nothing was deleted`);
    const targetName = nodeIds.length === 1 ? (S().nodes[nodeIds[0]]?.name || "Layer") : `${nodeIds.length} layers`;
    // Check existence as we go: an id may already be gone because an earlier id was its ancestor (or a repeat).
    const deleted = ctx.batch("mcp", () => nodeIds.flatMap((id) => (S().nodes[id] ? ctx.deleteNode(id, "mcp").deleted : [])), {
      tool: "delete_nodes",
      target: targetName,
    });
    return text(writeResult({ deleted: deleted.length }));
  });

  server.registerTool("move_nodes", {
    description: "Move layers into a new parent (in order), optionally at a sibling index.",
    inputSchema: { nodeIds: ids, parentId: z.string(), index: z.number().int().optional() },
    annotations: WRITE,
  }, async ({ nodeIds: given, parentId, index }) => {
    const nodeIds = [...new Set(given)]; // the same id twice is one move, not two
    const targetName = nodeIds.length === 1 ? S().nodes[nodeIds[0]]?.name : `${nodeIds.length} layers`;
    ctx.batch("mcp", () => nodeIds.forEach((id, i) => ctx.updateNode(id, { parentId, index: index === undefined ? undefined : index + i }, "mcp")), {
      tool: "move_nodes",
      target: targetName,
      nodeIds,
    });
    ctx.touch(nodeIds, "move_nodes", targetName);
    return text(writeResult({ moved: nodeIds.length, parentId }));
  });

  // ---------------------------------------------------------------- agent ↔ user & comments
  server.registerTool("finish_working_on_nodes", {
    description: "Tell the user you are done: clears your 'agent working' outlines and live cursor on the canvas (all, or just nodeIds). Call when you finish creating or editing.",
    inputSchema: { nodeIds: z.array(z.string()).optional() },
    annotations: WRITE,
  }, async ({ nodeIds }) => { ctx.finishWorking(nodeIds); return text({ ok: true, historyId: null }); });

  server.registerTool("set_selection", {
    description: "Select layers in the user's open weft UI and (by default) zoom to them, e.g. to show what you made.",
    inputSchema: { nodeIds: z.array(z.string()), zoom: z.boolean().optional() },
    annotations: WRITE,
  }, async ({ nodeIds, zoom = true }) => {
    nodeIds.forEach((id) => ctx.getNode(id));
    ctx.focusNodes(nodeIds, zoom);
    return text({ selected: nodeIds, historyId: null });
  });

  server.registerTool("get_comments", {
    description: "Read reviewer comment threads pinned to layers (excludes private comments marked hidden from agents). Pass status as a string OR an array (e.g. [\"open\", \"replied\"]) to filter; summaryOnly: true returns per-thread metadata without message bodies (cheap); markRead: true (default false) bumps open threads' readAt — read-only agent loops usually want it off.",
    inputSchema: {
      status: z.union([z.enum(["open", "read", "replied", "resolved"]), z.array(z.enum(["open", "read", "replied", "resolved"])).min(1)]).optional(),
      nodeId: z.string().optional(),
      summaryOnly: z.boolean().optional().describe("Return per-thread metadata only (no message bodies). Cheap when there are many threads."),
      markRead: z.boolean().optional().describe("Mark open threads as read (default false). Pass true when the agent is genuinely reading them."),
    },
    annotations: READ,
  }, async ({ status, nodeId, summaryOnly, markRead }) => text(ctx.comments.list({ status, nodeId, summaryOnly, markRead })));

  server.registerTool("reply_to_comment", {
    description: "Reply to a comment thread (pass thread `id`, or `commentId` alias, and `text`). By default links your most recent canvas edit step so the reviewer can inspect or undo it directly. A thread the user resolved stays resolved unless you pass reopen: true.",
    inputSchema: {
      id: z.string().optional().describe("Comment thread id"),
      commentId: z.string().optional().describe("Alias for id"),
      text: z.string().min(1),
      linkStep: z.boolean().optional(),
      reopen: z.boolean().optional().describe("Reopen a resolved thread (default false)"),
    },
    annotations: WRITE,
  }, async ({ id, commentId, text: msg, linkStep = true, reopen = false }) => {
    if (id !== undefined && commentId !== undefined && id !== commentId) throw new Error("Pass either id or commentId, not different values");
    const targetId = id ?? commentId;
    if (!targetId) throw new Error("Provide id (comment thread id)");
    return text({ ...ctx.comments.reply(targetId, msg, linkStep, reopen), historyId: null });
  });

  server.registerTool("resolve_comment", {
    description: "Mark a comment thread as resolved (pass thread `id` or `commentId` alias).",
    inputSchema: {
      id: z.string().optional().describe("Comment thread id"),
      commentId: z.string().optional().describe("Alias for id"),
    },
    annotations: WRITE,
  }, async ({ id, commentId }) => {
    if (id !== undefined && commentId !== undefined && id !== commentId) throw new Error("Pass either id or commentId, not different values");
    const targetId = id ?? commentId;
    if (!targetId) throw new Error("Provide id (comment thread id)");
    return text({ ...ctx.comments.resolve(targetId), historyId: null });
  });

  server.registerTool("set_session_title", {
    description: "Set a short summary title for your current agent activity session on the dashboard (pass `text` or `title`, e.g. \"Rebuilt pricing cards\").",
    inputSchema: {
      text: z.string().min(1).optional().describe("Short summary title"),
      title: z.string().min(1).optional().describe("Alias for text"),
    },
    annotations: WRITE,
  }, async ({ text: msg, title }) => {
    if (msg !== undefined && title !== undefined && msg !== title) throw new Error("Pass either text or title, not different values");
    const next = msg ?? title;
    if (!next) throw new Error("Provide text (or title) for the session title");
    return text({ ...ctx.session.setTitle(next), historyId: null });
  });

  // ---------------------------------------------------------------- checkpoints & history
  server.registerTool("save_checkpoint", {
    description: "Save a named restore point of the open project that persists across restarts.",
    inputSchema: { name: z.string().min(1) },
    annotations: WRITE,
  }, async ({ name }) => text({ ...ctx.checkpoints.save(name), historyId: null }));

  server.registerTool("list_checkpoints", {
    description: "List saved checkpoints (manual and auto) for the open project. limit (default 10) caps how many come back; since (ISO timestamp) keeps only checkpoints newer than the cutoff; kind: \"auto\" | \"manual\" filters out the agent-run noise.",
    inputSchema: {
      limit: z.number().int().min(1).max(200).optional().describe("Max checkpoints to return (default 10)"),
      since: z.string().optional().describe("ISO timestamp; only return checkpoints with `at` >= since"),
      kind: z.enum(["auto", "manual"]).optional().describe("Filter by checkpoint kind"),
    },
    annotations: READ,
  }, async ({ limit, since, kind }) => text(ctx.checkpoints.list({ limit, since, kind })));

  server.registerTool("restore_checkpoint", {
    description: "Restore the open project's pages, layers and root CSS to a saved checkpoint as one undoable step. This rolls back everyone's work since the checkpoint, so it is refused while the user or another agent has edited since, unless force is true. To take back only your own changes, use undo.",
    inputSchema: { id: z.string(), force: z.boolean().optional().describe("Restore even though it discards the user's or other agents' later edits; only when the user asked for that") },
    annotations: { ...WRITE, destructiveHint: true },
  }, async ({ id, force = false }) => text(writeResult(await ctx.checkpoints.restore(id, { force }))));

  // ---------------------------------------------------------------- git remote (connected by the user in the UI)
  server.registerTool("git_status", {
    description: "Whether the open project's checkpoints are synced to a git remote (GitHub, GitLab, …): URL, auto-push, last push/pull, last error. The token is never shown.",
    inputSchema: {},
    annotations: READ,
  }, async () => text(await ctx.git.status()));

  server.registerTool("git_push", {
    description: "Push the open project's checkpoints to its connected git remote. Save a checkpoint first to include the current design. Fails if the remote has newer checkpoints: git_pull, then push again.",
    inputSchema: {},
    annotations: { ...WRITE, openWorldHint: true },
  }, async () => text({ ...(await ctx.git.push()), historyId: null }));

  server.registerTool("git_pull", {
    description: "Fetch checkpoints from the open project's git remote into the checkpoint list. Does not change the design; use restore_checkpoint to apply one.",
    inputSchema: {},
    annotations: { ...WRITE, openWorldHint: true },
  }, async () => text({ ...(await ctx.git.pull()), historyId: null }));

  // ---------------------------------------------------------------- projects
  server.registerTool("list_projects", {
    description: "All projects (files) in the workspace, most recently edited first; the open one is marked active.",
    inputSchema: {}, annotations: READ,
  }, async () => text(ctx.projects.list()));

  server.registerTool("create_project", {
    description: "Create a new empty project (one empty page). Opens it by default, which also switches the user's UI to it.",
    inputSchema: { name: z.string().min(1), open: z.boolean().optional() }, annotations: WRITE,
  }, async ({ name, open = true }) => text({ ...(await ctx.projects.create(name, { open, source: "mcp" })), historyId: null }));

  server.registerTool("open_project", {
    description: "Open a project. The user's UI follows. Undo history is per open session.",
    inputSchema: { projectId: z.string() }, annotations: WRITE,
  }, async ({ projectId }) => { const s = await ctx.projects.open(projectId, "mcp"); return text({ id: s.id, name: s.name, pages: s.pages.length, historyId: null }); });

  server.registerTool("rename_project", {
    description: "Rename a project.",
    inputSchema: { projectId: z.string(), name: z.string().min(1) }, annotations: WRITE,
  }, async ({ projectId, name }) => text({ ...(await ctx.projects.rename(projectId, name, "mcp")), historyId: null }));

  server.registerTool("duplicate_project", {
    description: "Copy a project (all pages and layers) into a new project. Does not open it.",
    inputSchema: { projectId: z.string(), name: z.string().optional() }, annotations: WRITE,
  }, async ({ projectId, name }) => text({ ...(await ctx.projects.duplicate(projectId, name)), historyId: null }));

  server.registerTool("delete_project", {
    description: "Permanently delete a project file (cannot be undone). If it is the only project, a fresh Untitled placeholder is created and opened so the editor stays usable.",
    inputSchema: { projectId: z.string() }, annotations: { ...WRITE, destructiveHint: true },
  }, async ({ projectId }) => text({ ...(await ctx.projects.remove(projectId, "mcp")), historyId: null }));

  // ---------------------------------------------------------------- pages
  server.registerTool("create_page", {
    description: "Add a page to the open project and switch to it.",
    inputSchema: { name: z.string().optional() }, annotations: WRITE,
  }, async ({ name }) => { const p = ctx.pages.create(name, "mcp"); return text(writeResult({ id: p.id, name: p.name })); });

  server.registerTool("switch_page", {
    description: "Make a page current (the user's UI follows). New artboards and default reads use the current page.",
    inputSchema: { pageId: z.string() }, annotations: WRITE,
  }, async ({ pageId }) => { const p = ctx.pages.open(pageId, "mcp"); return text({ id: p.id, name: p.name, historyId: null }); });

  server.registerTool("update_page", {
    description: "Rename a page and/or move it to a new position in the page list.",
    inputSchema: { pageId: z.string(), name: z.string().optional(), index: z.number().int().optional() }, annotations: WRITE,
  }, async ({ pageId, name, index }) => { const p = ctx.pages.update(pageId, { name, index }, "mcp"); return text(writeResult({ id: p.id, name: p.name })); });

  server.registerTool("delete_page", {
    description: "Delete a page and everything on it (undoable). A project keeps at least one page.",
    inputSchema: { pageId: z.string() }, annotations: { ...WRITE, destructiveHint: true },
  }, async ({ pageId }) => text(writeResult(ctx.pages.remove(pageId, "mcp"))));

  // ---------------------------------------------------------------- icons
  server.registerTool("register_icons", {
    description: "Register reusable SVG icons for the open project (one undo step). Once registered, write_html can use <icon name=\"icon-name\" /> anywhere (repeating cards, nav items) without repeating inline <svg> markup. Icons are strictly sanitised (SVG shapes + presentation attrs only; no scripts, href, or url()).",
    inputSchema: {
      icons: z.array(strictShape({ name: z.string().min(1), svg: z.string().min(1) })).min(1).optional().describe("Batch list of { name, svg } icons to register"),
      name: z.string().optional().describe("Single icon name (alternative to icons array)"),
      svg: z.string().optional().describe("Single <svg>...</svg> markup (alternative to icons array)"),
      replace: z.boolean().optional().describe("Replace the entire project icon registry instead of merging"),
    },
    annotations: WRITE,
  }, async ({ icons, name, svg, replace }) => text(writeResult(ctx.icons.register({ icons, name, svg, replace }))));

  server.registerTool("list_icons", {
    description: "List registered SVG icons in the open project (name, viewBox, shape count).",
    inputSchema: {},
    annotations: READ,
  }, async () => text(ctx.icons.list()));

  server.registerTool("delete_icon", {
    description: "Remove a registered SVG icon from the project's icon registry (one undo step).",
    inputSchema: { name: z.string().min(1) },
    annotations: { ...WRITE, destructiveHint: true },
  }, async ({ name }) => text(writeResult(ctx.icons.remove(name))));

  // ---------------------------------------------------------------- fonts
  server.registerTool("list_fonts", {
    description: "Font library: built-in Geist / Geist Mono, uploaded font files and Google Fonts. Use cssFamily as the fontFamily style.",
    inputSchema: {}, annotations: READ,
  }, async () => text(ctx.fonts.list()));

  server.registerTool("add_font", {
    description: "Add a font to the library (shared by all projects). Either a Google Fonts family (family, optional axes like \"wght@400;700\" or \"wght@100..900\"), a local font file (filePath to .woff2/.woff/.ttf/.otf), or file contents (fileName + dataBase64). Family, weight (or variable weight range) and style are read from the font file itself (falling back to the file name) unless given.",
    inputSchema: {
      family: z.string().optional(),
      axes: z.string().optional(),
      filePath: z.string().optional(),
      fileName: z.string().optional(),
      dataBase64: z.string().optional(),
      weight: z.number().int().min(1).max(1000).optional(),
      style: z.enum(["normal", "italic"]).optional(),
    },
    annotations: { ...WRITE, openWorldHint: true },
  }, async ({ family, axes, filePath, fileName, dataBase64, weight, style }) => {
    if (filePath) return text({ ...(await ctx.fonts.add({ filePath, family, weight, style })), historyId: null });
    if (dataBase64) return text({ ...(await ctx.fonts.add({ fileName: fileName || "font", data: dataBase64, family, weight, style })), historyId: null });
    if (family) return text({ ...(await ctx.fonts.add({ source: "google", family, axes })), historyId: null });
    throw new Error("Provide family (Google Fonts), filePath, or fileName + dataBase64");
  });

  server.registerTool("remove_font", {
    description: "Remove a font from the library (layers using it fall back to their fallback fonts).",
    inputSchema: { fontId: z.string() }, annotations: { ...WRITE, destructiveHint: true },
  }, async ({ fontId }) => text({ ...(await ctx.fonts.remove(fontId)), historyId: null }));

  // ---------------------------------------------------------------- assets (uploaded images and files)
  server.registerTool("list_assets", {
    description: "List uploaded assets (id, name, format, bytes, uploadedAt, kind, url). The url is what you put in <img src=\"…\"> and href=\"…\". Pass kind: \"asset\" for designed images (safe to <img> in the canvas) or \"reference\" for documentation the agent should treat as background.",
    inputSchema: {
      kind: z.enum(["asset", "reference"]).optional().describe("Filter by kind (default: both)"),
    }, annotations: READ,
  }, async ({ kind }) => text(ctx.assets.list(kind ? { kind } : undefined).map((a) => ({ ...a, url: ctx.assets.publicUrl(a.file) }))));

  server.registerTool("upload_asset", {
    description: "Upload an image or other file to the project asset library. Pass url (an http:// or https:// URL fetched directly by the server) or filePath (a path the server can read, like add_font). IMPORTANT: Do NOT base64-encode generated or local images into dataBase64 (it wastes LLM tokens and payloads > 4 KB are rejected). If filePath cannot see host paths (e.g. server runs in Docker/Podman), upload directly over HTTP with zero tokens: curl -sS -F \"file=@/path/to/image.jpg\" \"<canvas>/api/assets\" (returns { id, name, file, format, url, kind } — put `url` in <img src=\"…\"> or href=\"…\">). Stored under DATA_DIR/assets/files/ and bundled into project .zip exports. Pass kind: \"reference\" for documentation uploads (PDFs, screenshots) so list_assets({ kind: \"asset\" }) can skip them.",
    inputSchema: {
      url: z.string().optional().describe("Remote http:// or https:// URL to fetch directly into the project asset library"),
      filePath: z.string().optional().describe("Local path the server can read; gets uploaded to the project asset library"),
      fileName: z.string().optional().describe("File name including extension, e.g. \"hero.png\"; required with dataBase64"),
      dataBase64: z.string().optional().describe("Tiny inline payloads only (<= 4 KB decoded). Larger base64 payloads are rejected to prevent wasting LLM tokens — use curl -F \"file=@...\" <canvas>/api/assets, url, or filePath instead."),
      mime: z.string().optional().describe("MIME type override for non-image files"),
      kind: z.enum(["asset", "reference"]).optional().describe("\"asset\" (default) = designed image safe to embed; \"reference\" = background docs"),
    },
    annotations: { ...WRITE, openWorldHint: true },
  }, async ({ url, filePath, fileName, dataBase64, mime, kind }) => {
    if (dataBase64) {
      const approxMaxChars = Math.ceil((MAX_MCP_BASE64_BYTES * 4) / 3) + 16;
      const decodedBytes = dataBase64.length > approxMaxChars
        ? Math.floor((dataBase64.replace(/\s+/g, "").length * 3) / 4)
        : Buffer.from(dataBase64, "base64").length;
      if (decodedBytes > MAX_MCP_BASE64_BYTES) {
        throw new HttpError(
          400,
          `Refusing dataBase64 (${decodedBytes} bytes > ${MAX_MCP_BASE64_BYTES} byte MCP cap) to prevent burning LLM tokens. `
          + `Upload local or generated files directly over HTTP with zero tokens: `
          + `curl -sS -F "file=@/path/to/file" "${ctx.urls.ui}/api/assets" `
          + `(or pass a public http/https url, or a server-readable filePath).`,
        );
      }
    }
    const a = await ctx.assets.add({ url, filePath, fileName, dataBase64, mime, kind });
    return text({ ...a, url: ctx.assets.publicUrl(a.file), historyId: null });
  });

  server.registerTool("remove_asset", {
    description: "Remove an uploaded asset from the library (layers using it fall back to a broken image).",
    inputSchema: { assetId: z.string() }, annotations: { ...WRITE, destructiveHint: true },
  }, async ({ assetId }) => text({ ...(await ctx.assets.remove(assetId)), historyId: null }));

  // ---------------------------------------------------------------- components (linked symbols)
  server.registerTool("list_components", {
    description: "List reusable components in the open project (id, name, rootTag, classes, slots, instanceCount).",
    inputSchema: {},
    annotations: READ,
  }, async () => text(ctx.components.list()));

  server.registerTool("create_component", {
    description: "Define a reusable component from an existing nodeId or from single-root html (use data-slot=\"...\" for overridable slots). When nodeId is passed, linkSource (default true) turns that subtree into the first linked instance.",
    inputSchema: {
      name: z.string().min(1).describe("Component identifier, e.g. \"nf-card\""),
      nodeId: z.string().optional(),
      html: z.string().optional(),
      linkSource: z.boolean().optional(),
      overwrite: z.boolean().optional(),
    },
    annotations: WRITE,
  }, async (args) => {
    const res = ctx.components.create(args, "mcp");
    if (args.nodeId) ctx.touch([args.nodeId], "create_component", res.id);
    return text(writeResult(res));
  });

  server.registerTool("instantiate_component", {
    description: "Place a linked instance of a component into parentId (default: current page), optionally overriding slots (by data-slot, key, or layer name) with { text, styles, attrs, classes, tag, name } or a string shorthand for text.",
    inputSchema: {
      component: z.string().min(1),
      parentId: z.string().optional(),
      index: z.number().int().optional(),
      name: z.string().optional(),
      overrides: z.record(z.string(), z.union([
        z.string(),
        strictShape({
          name: z.string().optional(),
          tag: z.string().optional(),
          text: z.string().optional(),
          classes: classesSchema.optional(),
          styles: styleSchema.optional(),
          attrs: z.record(z.string(), z.union([z.string(), z.null()])).optional(),
        }),
      ])).optional(),
    },
    annotations: WRITE,
  }, async (args) => {
    const res = ctx.components.instantiate(args, "mcp");
    ctx.touch([res.id], "instantiate_component", res.component);
    return text(writeResult(res));
  });

  server.registerTool("update_component", {
    description: "Update a master component (via new html, or slot + patch / patches / appendHtml / removeSlot) and propagate changes to every linked instance across all pages/artboards in one undo step, preserving per-instance text, style and attribute overrides. Pass patches: [{ slot, patch }] to change several slots in one call instead of repeating the same slot. Returns slotCount and changedSlots by default — pass verbose: true to also include the full slots list.",
    inputSchema: {
      component: z.string().min(1),
      html: z.string().optional(),
      slot: z.string().optional().describe("Target slot, key, or layer name in master (default: \"root\")"),
      patch: strictShape({
        name: z.string().optional(),
        tag: z.string().optional(),
        text: z.string().optional(),
        classes: classesSchema.optional(),
        addClasses: classesSchema.optional(),
        removeClasses: classesSchema.optional(),
        styles: styleSchema.optional(),
        replaceStyles: z.boolean().optional(),
        attrs: z.record(z.string(), z.union([z.string(), z.null()])).optional(),
      }).optional().describe("Changes for the layer named by slot. Unknown keys are refused (a patch keyed by slot name is a mistake: pass slot instead)"),
      patches: z.array(strictShape({
        slot: z.string().optional().describe("Slot, key, or layer name to patch (default: \"root\")"),
        patch: strictShape({
          name: z.string().optional(),
          tag: z.string().optional(),
          text: z.string().optional(),
          classes: classesSchema.optional(),
          addClasses: classesSchema.optional(),
          removeClasses: classesSchema.optional(),
          styles: styleSchema.optional(),
          replaceStyles: z.boolean().optional(),
          attrs: z.record(z.string(), z.union([z.string(), z.null()])).optional(),
        }),
      })).min(1).optional().describe("Batch multiple { slot, patch } items in one call so the slot list isn't echoed per edit"),
      appendHtml: strictShape({
        html: z.string().min(1),
        parentSlot: z.string().optional(),
        index: z.number().int().optional(),
      }).optional(),
      removeSlot: z.string().optional(),
      verbose: z.boolean().optional().describe("Include the full slots list in the response (off by default; can be 100+ entries)"),
    },
    annotations: WRITE,
  }, async (args) => text(writeResult(ctx.components.update(args, "mcp"))));

  server.registerTool("delete_component", {
    description: "Delete a component definition (by default detaches existing instances so their layers remain on the canvas).",
    inputSchema: {
      component: z.string().min(1),
      detach: z.boolean().optional(),
    },
    annotations: { ...WRITE, destructiveHint: true },
  }, async (args) => text(writeResult(ctx.components.remove(args, "mcp"))));

  const includeUserEdits = z.boolean().optional().describe("Also undo/redo a step the user made in the UI. Default false: such a step is refused, so the user's work is never discarded by accident");
  const includeOtherAgentsEdits = z.boolean().optional().describe("Also undo/redo a step another agent made. Default false: such a step is refused, so two agents working at once can't undo each other");
  server.registerTool("undo", {
    description: "Undo your own most recent edit (one tool call is one step), even when the user or another agent edited after it: only your step's changes are taken back, and anything someone else changed since is kept and listed under kept. Never touches anyone else's work unless includeUserEdits / includeOtherAgentsEdits is set and their step is the latest.",
    inputSchema: { includeUserEdits, includeOtherAgentsEdits }, annotations: WRITE,
  }, async (args) => text(writeResult(ctx.agentStep("undo", args))));
  server.registerTool("redo", {
    description: "Redo your own most recently undone edit, keeping whatever others changed since (listed under kept).",
    inputSchema: { includeUserEdits, includeOtherAgentsEdits }, annotations: WRITE,
  }, async (args) => text(writeResult(ctx.agentStep("redo", args))));
}
