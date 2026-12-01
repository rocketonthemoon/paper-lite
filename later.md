# MCP — improvements to land later

Improvements found while exercising the MCP tools that aren't worth a separate PR yet, or that need a design call before they can be acted on. Fixed items are removed; see the PRs for what changed.

Use `audit_artboard` and the screenshot diagnostics to find most of these in the wild — each entry names the gap, why it costs an agent loop turn, and what a fix would look like.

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
| 3 | `get_screenshot` diagnostics split | #4 | halves response | M |
| 4 | `get_last_step({ historyId })` | #5 | confirms batched edits | M |

S = small (one screen), XS = extra small (one line), M = medium (new tool or larger refactor).
