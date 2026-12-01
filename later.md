# MCP — improvements to land later

Improvements found while exercising the MCP tools that aren't worth a separate PR yet, or that need a design call before they can be acted on. Fixed items are removed; see the PRs for what changed.

Use `audit_artboard` and the screenshot diagnostics to find most of these in the wild — each entry names the gap, why it costs an agent loop turn, and what a fix would look like.

---

## Bugs (one PR each)

### `get_tree_summary` crashes with `Cannot read properties of undefined (reading 'styles')`
- **What happens:** every call to `get_tree_summary` (any depth, with or without `nodeId`) returns the error string. The tool is effectively unusable; agents fall back to `get_children` chains, which costs 1–3 round-trips per layer tree.
- **Fix:** in `server/mcp-tools.ts`, walk past the dangling node (`n` is undefined). Same dangling-id defense added in `server/export.ts` for PR #91 — apply the same guard here.

### `get_screenshot({ nodeId, viewport })` silently picks viewport over nodeId
- **What happens:** when both are passed, the viewport wins and `nodeId` is dropped without comment. An agent that passes both by reflex gets the cropped PNG and only realises later that it wasn't the layer it asked for.
- **Fix:** error out with `"pass nodeId OR viewport, not both"`. The earlier `later.md` entry on this was marked done in PR #90, but the description still says both are accepted.

---

## PR #1 — Read-API token reduction

Group: every read tool that returns a fat default payload when the agent only wants a slice.

### `get_root_css` "summary" still returns full CSS rules
- **What happens:** `format: "summary"` is supposed to be compact, but with no `include` filter it dumps 45 vars + 149 classes with full rule text + per-class usage counts. For an agent that just wants to know "is `dash-card` defined?", that's thousands of tokens per call.
- **Fix:** when `format === "summary"`, default to names + counts only. Require `include: ["vars"]` or `include: ["classes"]` to expand. Or add a new `format: "names"` that's truly compact (just the names list + totals).

### `get_comments` returns every thread and every message body
- **What happens:** a single call on a project with 19 active threads returned 6–8k tokens — the `status` param is one-of (`open|read|replied/resolved`), so "open + replied" needs two calls. The first call also marks every thread as read (`readAt` updates), which is a side effect the agent may not want.
- **Fix:** accept `status: string[]` (multi-select) and add a `summaryOnly: true` mode returning `{id, nodeId, status, lastMessageAt, layerName, unread}` per thread without message bodies. Gate the `readAt` side effect behind `markRead: true` (default off for read-only agents).

### `list_checkpoints` returns every entry with no filter
- **What happens:** after a long editing session, this project has 41 checkpoints; each entry is 6 fields. Most agents want "the last 3" or "since I last worked." The auto `"Before agent run"` checkpoints (16 of 41 here) are pure noise once the agent has read them.
- **Fix:** add `limit` (default 10), `since` (ISO timestamp), and `kind: "auto" | "manual"` filters.

### `list_assets` doesn't separate design assets from documentation
- **What happens:** this project has 8 PNGs in the asset library — 6 are reference screenshots (`weft-studio.png`, `weft-dashboard.png`, `weft-agent-activity.png`, etc., 100–320 KB each), the rest are documentation. There's no way for `list_assets` to tell an agent "which of these am I allowed to `<img src=...>`?" The agent can't see the difference without reading file names.
- **Fix:** on upload, accept an optional `kind: "asset" | "reference"` (default `"asset"`). `list_assets` accepts a `kind` filter. Or expose `unused: true` to list assets that aren't referenced from any layer.

### `get_node_info` always returns `path` and `children` summary
- **What happens:** for an agent that already has a `nodeId` and just wants to inspect classes/styles/box, the `path: "Editor — Empty / Frame"` (built by walking parent chain) and the per-child summary are wasted tokens. `path` alone is ~30 chars; `children` summary is 50–200 chars per call.
- **Fix:** add a `fields: string[]` param (e.g. `["classes", "styles", "box"]`) so the agent picks what it needs. Keep the current default for backward compatibility.

---

## PR #2 — `find_nodes` enhancements

Group: make `find_nodes` answer the common "find every X" questions without follow-up calls.

### `find_nodes` doesn't return `classes` or `styles`
- **What happens:** when you search for `dash-card`, the result shape is `{id, name, tag, children, artboard, page}` — no `classes`. To know "is this the dash-card or the dash-card-new?" an agent needs a follow-up `get_node_info` per result. Multiplied across 30 results = 30 round-trips.
- **Fix:** include `classes: string[]` (cheap — already in state) by default, or behind an `include: ["classes"]` param.

### `find_nodes` conflates layer name and visible text
- **What happens:** `query: "Hero"` matches "Hero Section" text AND "Editor — Hero Section selected" artboard name AND "weft editing Hero Section" div name. An agent looking for the artboard can't filter to names only.
- **Fix:** split into `name` (layer name) and `text` (visible content); keep `query` as OR over both for backward compat. The common case "find the button labeled Save" is hard today.

### `find_nodes` has no `component` filter
- **What happens:** an agent looking for "every instance of `weft-button` component" can't search by component relationship. They have to fall back to searching by layer name and dedupe by hand.
- **Fix:** add `component: "<componentName>"` filter that uses `state.nodes[id].componentId`. Pair with `list_components` so the agent can discover valid component names.

### `find_nodes` `class` filter is undocumented
- **What happens:** the schema describes `tag` but doesn't mention the `class` filter — it works, but agents miss it. The whole point (per PR #90's notes) was to avoid re-walking `find_nodes` results to filter by class.
- **Fix:** add one line to the tool description showing `class: "dash-card"` as an example alongside `tag`.

---

## PR #3 — MCP API consistency fixes

Group: small, mostly one-line changes that tighten the contract across tools.

### `nodeId` vs `nodeIds` everywhere
- **What happens:** `audit_artboard` and `get_screenshot` accept both singular and plural; `get_computed_styles` only takes plural; `get_node_info` only singular. An agent building a uniform loop over `nodeIds` has to special-case the two that accept a string.
- **Fix:** standardize on `nodeIds: string[]` (always an array, length 1 or more). Drop the singular aliases.

### `get_computed_styles` returns kebab-case, `update_styles` takes camelCase
- **What happens:** computed returns `{ "font-size": "13px" }`; updates take `{ fontSize: "13px" }`. An agent copy-pasting between them silently no-ops.
- **Fix:** document it in both tool descriptions (`"computed styles use kebab-case; update_styles takes camelCase"`). Don't normalize — preserving CSS names in computed is the right call.

### `update_nodes_matching` is undiscoverable
- **What happens:** an agent doing batch style updates sees `update_styles` (which takes explicit `nodeIds`), doesn't notice `update_nodes_matching` (which takes filters), and ends up calling `find_nodes` then `update_styles` per match — two round-trips per batch.
- **Fix:** in the `update_styles` description, point to `update_nodes_matching` when the input would be "every layer with class X" or "all layers under nodeId Y". One-line cross-reference.

### `get_basic_info`'s `artboards` list isn't keyed by id
- **What happens:** agents building a lookup map have to construct it themselves. For 4 artboards it's trivial; for larger projects it's wasted work.
- **Fix:** expose `artboardsById: Record<id, artboard>` alongside the list (1 line of additional serialization).

### `list_components` doesn't show instance locations
- **What happens:** returns slots and total `instanceCount`, but not "5 instances on Page 1, 3 on Page 2." An agent debugging "where is `nf-card` used?" has to call `find_nodes` and dedupe.
- **Fix:** add `instanceCountByPage: Record<pageId, number>` (cheap — already in state).

### `get_jsx({ nodeId, format })` has no default for `format`
- **What happens:** schema requires `"jsx" | "html"`; omitting `format` errors out. Most agents want JSX by default.
- **Fix:** default `format` to `"jsx"`.

---

## PR #4 — `get_screenshot` diagnostics split

Group: separate image and text from one tool into two.

### `get_screenshot` `diagnostics` doubles the response cost
- **What happens:** PNG + ~50 lines of JSON = 1 call, ~4k tokens. For an agent iterating on layout the diagnostic data is the interesting part; the PNG is for the user. Both in one response means either the agent pays for both or skips the call entirely.
- **Fix:** split into `get_screenshot_diagnostics({ nodeId })` as a separate text-only call. Or add `diagnostics: "summary" | "full"` so the default returns just the summary block.

---

## PR #5 — `get_last_step` (new tool)

### No "what changed?" tool after edits
- **What happens:** after `update_styles`, an agent often wants a confirmation of what just changed. `undo`/`redo` is the only signal. For long batched calls, easy to miss an unintended target node.
- **Fix:** a lightweight `get_last_step({ historyId })` returning `{ summary, layerCount, before/after diff per nodeId }`. The `historyId` is already in `update_styles` responses.

---

## `audit_artboard` report (existing — not blocking)

### Audit runs in the page main thread
- **What happens:** for a pathological artboard (200+ siblings under one parent, all overlapping) the script still completes in milliseconds today, but the design has no upper bound. A 5K-layer canvas with stacked transforms could stall the editor for a second or more while `getBoundingClientRect` and `getComputedStyle` walk the tree.
- **Fix:** move the script into a dedicated Web Worker. The audit already returns plain JSON, so the only wiring change is `renderer.evaluate` → a worker round-trip. Worth doing once a real workload triggers it; not blocking.

---

## Items parked (low priority)

### `register_icons` requires a batch upfront
- **What happens:** one-off icons can't be inline; you must call `register_icons` first. The HTML parser already accepts raw SVG, so the maintenance burden is only for `<icon name>` reuse.
- **Fix:** low priority — leave as-is unless there's demand. If pursued: `<icon name="x" data-svg="<svg>…</svg>" />` registers for the duration of that call.

---

## Quick-win checklist (ordered by ROI)

| # | Fix | PR | Tokens saved per call | Effort |
|---|---|---|---|---|
| 1 | Fix `get_tree_summary` crash | Bugs | removes fallback chain (1–3 calls) | S |
| 2 | `get_screenshot` `nodeId OR viewport` error | Bugs | prevents silent wrong results | XS |
| 3 | `get_root_css` summary defaults to names only | #1 | ~3–5k → ~100 | S |
| 4 | `get_comments` multi-status + summaryOnly | #1 | ~8k → ~200 | S |
| 5 | `list_checkpoints` `limit`/`since`/`kind` | #1 | ~250 → ~30 | S |
| 6 | `list_assets` filter by kind | #1 | fewer noise URLs | S |
| 7 | `get_node_info` `fields` filter | #1 | 1k → 100 | S |
| 8 | `find_nodes` include classes | #2 | saves N round-trips | S |
| 9 | `find_nodes` split `name` vs `text` | #2 | fewer false matches | S |
| 10 | `find_nodes` `component` filter | #2 | saves N round-trips | S |
| 11 | `find_nodes` `class` filter docs | #2 | surfaces existing feature | XS |
| 12 | `nodeId`/`nodeIds` standardize | #3 | fewer confused calls | S |
| 13 | camelCase / kebab-case note | #3 | fewer silent no-ops | XS |
| 14 | `update_nodes_matching` cross-reference | #3 | saves N round-trips | XS |
| 15 | `get_basic_info` `artboardsById` | #3 | 1 line per project | XS |
| 16 | `list_components` `instanceCountByPage` | #3 | saves dedupe call | XS |
| 17 | `get_jsx` default format `jsx` | #3 | one less param | XS |
| 18 | `get_screenshot` diagnostics split | #4 | halves response | M |
| 19 | `get_last_step({ historyId })` | #5 | confirms batched edits | M |

S = small (one screen), XS = extra small (one line), M = medium (new tool or larger refactor).
