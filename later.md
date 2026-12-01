# MCP — improvements to land later

Improvements found while exercising the MCP tools that aren't worth a separate PR yet, or that need a design call before they can be acted on. Fixed items are removed; see the PRs for what changed.

Use `audit_artboard` and the screenshot diagnostics to find most of these in the wild — each entry names the gap, why it costs an agent loop turn, and what a fix would look like.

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
| 3 | `get_guide({ topic })` to skip the 9 KB whole-doc on every session start | MCP UX | ~7–8 KB on every first call | XS |
| 4 | `list_history({ limit })` to recover `historyId`s the agent dropped | MCP UX | avoids guess-and-404 | S |
| 5 | `delete_artboard` — only `create_artboard` exists today | MCP UX | avoids `delete_nodes` digging | XS |
| 6 | `get_basic_info({ include: [...] })` — same pattern `get_root_css` already has | MCP UX | ~0.3 KB when the agent only needs artboards | XS |
| 7 | Synthetic fallback for `get_computed_styles` when Chrome is missing | MCP UX | unblocks headless agents (no renderer in the loop) | M |

S = small (one screen), XS = extra small (one line), M = medium (one screen plus a small renderer shim).

---

## Agent-ease findings from a 22-call + edge-case probe

Findings from driving `weft`'s MCP end-to-end on port 3030 against a fresh project. Listed for reference, not because they're each a PR — the ROI table above has the ones worth picking up. Items here are "we already do the right thing" or "small, follow-on only if it comes up in the wild".

### Things already good (worth keeping)
- Strict zod schemas catch bad shapes up front with helpful messages: `expected array, received object at updates`, `Style keys must be camelCase: "font-size"`, `Invalid option: expected one of "insert-children"|"replace"`.
- Domain errors name the project and the id, so the agent knows immediately whether it's a stale id or wrong project: `Node "deadbeef" not found in the open project "Friction" (it was deleted, or it belongs to another project)`.
- Every write tool returns `historyId` (including array results like `duplicate_nodes`), so `get_last_step({ historyId })` is one call away after any batched edit.
- `get_node_info({ fields: [...] })` returns only the requested slice — agents that already have the id ask for `["classes", "styles", "box"]` and skip the rest.
- `get_root_css({ include, classes, format })` is a clean trim API: `include: ["vars", "definedClasses"]`, `format: "names"`, etc.
- `audit_artboard()` and `get_screenshot()` default to "selection or all artboards on current page" — agents don't need an id to run them.
- Median tool response is 601 chars; only `get_guide` exceeds 1 KB.

### Friction that doesn't justify a PR yet
- `update_styles({ updates: [...] })` is array-of-objects; an agent that forgets the array wrapper gets `expected array, received object`. The error is clear, but the description could explicitly say "always pass an array, even for one layer".
- `duplicate_nodes` doesn't accept `parentId` — it's in-place. Agents that assume they can duplicate-into-another-parent get `Unknown argument "parentId"`. The description should mention this.
- `get_node_info` omits `text`, `classes`, and `attrs` when they're empty (rather than returning `undefined`). For most agents that's fine; the `fields: [...]` filter gives explicit control.
- `write_html` rejects `<script>` with `No elements found in html` — good, but the parse `warnings` array (which lists dropped elements on a successful parse) isn't returned on the failure path. An agent that wants to know *which* element tripped the parse can't.
- `register_icons` description is short; the icon object shape isn't obvious from the description alone.
- `git_status` / `git_push` / `git_pull` are project-file sync tools, not a general git interface. The descriptions probably clarify; worth a check that they don't invite an agent to expect a full git surface.

### Out of scope (handled elsewhere)
- `get_computed_styles` / `audit_artboard` / `get_screenshot` need Chrome; falls under the existing "no renderer in sandbox" section in `fixlater.md`.

