# MCP — improvements to land later

Improvements found while exercising the MCP tools that aren't worth a separate PR yet, or that need a design call before they can be acted on. Fixed items are removed; see the PRs for what changed.

Use `audit_artboard` and the screenshot diagnostics to find most of these in the wild — each entry names the gap, why it costs an agent loop turn, and what a fix would look like.

## Tool ergonomics

### `find_nodes` shape is inconsistent
- **What happens:** when results fit under `limit` the response is a bare array; when they overflow it becomes `{ nodes, more: true }`. Agents have to handle both shapes, which costs a defensive `Array.isArray` branch on every call.
- **Fix:** always return `{ nodes, more: boolean }`. Same shape either way; one less branch in the agent.

### `find_nodes` only searches name / text / id
- **What happens:** there's no way to ask "give me every layer with class `.btn`" without grepping `find_nodes` results client-side. With 1000+ layer artboards that's a costly round-trip.
- **Fix:** add a `class` (or `className`) input alongside `tag`. The model state already stores `layer.classes`, so it's free.

### `get_screenshot({ nodeId, viewport })` silently ignores `nodeId`
- **What happens:** when both are passed, the viewport wins and `nodeId` is dropped without comment. An agent that passes both by reflex gets the cropped PNG and only realises later that it wasn't the layer they wanted.
- **Fix:** either error out (`"pass nodeId OR viewport, not both"`) or just document the precedence in the tool description. Erroring is clearer; documenting is the smaller change.

## `audit_artboard` report

### Top-level `summary` doesn't surface the truncated flag
- **What happens:** `audits[i].overlapsTruncated` exists per artboard, but the top-level `summary.overlaps` is just a sum. If any artboard in the batch hit `MAX_FINDINGS=25`, the agent has no signal that the total is a lower bound — only that the per-artboard detail did.
- **Fix:** add `overlapsTruncated` and `stackingTruncated` to the top-level summary too, ORed across the batch.

### `explainAudit` doesn't enrich `stacking` the way it does `overlaps`
- **What happens:** the wire response from a real audit shows the asymmetry clearly:
  ```
  overlaps:  [{ a, b, parentId, area, type, aName, bName, parentName }]
  stacking:  [{ a, b, parentId, area, aZ, bZ }]
  ```
  Stacking entries don't carry the human-readable names. An agent debugging a z-index war gets `nodeId` for free, has to call `get_node_info` for every pair to know what they are.
- **Fix:** add `aName`, `bName`, `parentName` to the stacking entries inside `explainAudit`.

### Overlap / stacking pairs don't carry `artboardId`
- **What happens:** `parentId` is the *parent layer* id; the agent has to walk up the tree (or guess from the audit context) to figure out which artboard the pair belongs to. When `audit_artboard` runs on multiple artboards in one call, the overlaps from artboard A and artboard B come back in one array and you can't tell them apart.
- **Fix:** include `artboardId` on each finding. Cheap (already in scope inside `auditArtboards`).

### `audit_artboard` doesn't follow linked artboards
- **What happens:** `find_nodes` does — passing one artboard id from a linked group returns the shared tree's layers. `audit_artboard` doesn't, so auditing a desktop breakpoint only audits that one member, and the mobile sibling keeps whatever bugs it has.
- **Fix:** in `auditArtboards` (server/index.ts:892), expand each `ab` to its `linkedSiblings` before pushing to the work list. De-dup with the existing `seen` set so the audit doesn't run twice on the shared tree.

### Audit runs in the page main thread
- **What happens:** for a pathological artboard (200+ siblings under one parent, all overlapping) the script still completes in milliseconds today, but the design has no upper bound. A 5K-layer canvas with stacked transforms could stall the editor for a second or more while `getBoundingClientRect` and `getComputedStyle` walk the tree.
- **Fix:** move the script into a dedicated Web Worker. The audit already returns plain JSON, so the only wiring change is `renderer.evaluate` → a worker round-trip. Worth doing once a real workload triggers it; not blocking.

### `audit_artboard` doesn't surface overflows per artboard at the top level
- **What happens:** the top-level `summary.overflows` is the sum. The per-artboard split lives at `audits[i].summary.overflows`. Fine for single-artboard audits; multi-artboard reports need a `byArtboard` view to know which screen is the problem.
- **Fix:** return the per-artboard counts as `audits: [{ artboardId, name, summary }]` (already there) and document that the top `summary` is the batch sum. Or add `summary.byArtboard` if the agent would find a pre-aggregated view more useful.

## Box / measurement

### `get_node_info.box` doesn't say which path produced it
- **What happens:** the live-editor-tab path is "free", the headless-Chrome fallback is paid. The output just returns `box` if either succeeded, with no hint which one ran. An agent budgeting its loop can't tell whether the next call will also be free.
- **Fix:** include `box.source: "tab" | "headless" | "computed"` (or omit the field entirely on the cheap path). Useful for agents that batch a lot of `get_node_info` calls.

## `MAX_FINDINGS` cap doesn't short-circuit the outer `for-of`
- **What happens:** when the cap fires inside one parent's `j` loop, the per-parent `i` loop exits on the next iteration via `capped`. But the outer `for (const [parentId, sibs] of byParent)` keeps visiting the remaining parents — each one is O(1) thanks to the early break, but the constant is `numParents`, not 0. With 50 parents, that's 50 wasted iterations after the cap.
- **Fix:** check `if (capped) break;` at the top of the for-of body too. One line.
