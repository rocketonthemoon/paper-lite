# MCP — improvements to land later

Improvements found while exercising the MCP tools that aren't worth a separate PR yet, or that need a design call before they can be acted on. Fixed items are removed; see the PRs for what changed.

Use `audit_artboard` and the screenshot diagnostics to find most of these in the wild — each entry names the gap, why it costs an agent loop turn, and what a fix would look like.

## `audit_artboard` report

### Audit runs in the page main thread
- **What happens:** for a pathological artboard (200+ siblings under one parent, all overlapping) the script still completes in milliseconds today, but the design has no upper bound. A 5K-layer canvas with stacked transforms could stall the editor for a second or more while `getBoundingClientRect` and `getComputedStyle` walk the tree.
- **Fix:** move the script into a dedicated Web Worker. The audit already returns plain JSON, so the only wiring change is `renderer.evaluate` → a worker round-trip. Worth doing once a real workload triggers it; not blocking.
