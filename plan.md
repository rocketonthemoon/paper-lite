# Weft Performance Improvement Plan

Prioritized performance opportunities identified during the codebase and MCP audit of `weft` (`v0.3.0`).

---

## High Impact

### 1. [Completed] Cache Per-Artboard Canvas Stylesheets Instead of Rebuilding All Sheets on Every Render
- **Where:** `ui/src/editor/render.ts:142-161` (`renderCanvasCss`), `ui/src/editor/render.ts:43-48` (`layerStyleList`), `shared/root-css.ts:408-428` (`canvasCssParts`, `layerCss`)
- **Root Cause:** `render()` calls `renderCanvasCss()` on every document update or view/UI render that runs `render()`. Even when only one node or one artboard changes, `renderCanvasCss()` recomputes `canvasCssParts(rootOf(), "#world")` and iterates **all** artboards on the active page, walking every subtree via `layerStyleList()` and regenerating full CSS strings before comparing `el.textContent !== css`.
- **Proposed Fix:**
  - Key `canvasCssParts()` cache by `ed.S.rootCss` object reference (Server SSE patches preserve `rootCss` identity unless modified).
  - Track a lightweight per-artboard subtree dirty flag or shallow node-reference signature; only recompute `WeftRootCss.layerCss(layerStyleList(...))` for artboards whose root/descendants changed or whose artboard `<style>` element does not yet exist.
- **Expected Impact:** Eliminates $O(\text{page layers} \times \text{rules})$ string generation and redundant `style.textContent` comparisons during single-node edits on multi-artboard pages.

### 2. [Completed] Eliminate DOM Layout Thrashing in Canvas `updateOverlay()` During Pan, Zoom, and Pointer Move
- **Where:** `ui/src/editor/render.ts:219-226` (`applyView`), `ui/src/editor/render.ts:295-459` (`updateOverlay`), `ui/src/editor/render.ts:244-256` (`rectOnStage`, `layoutSize`)
- **Root Cause:** `applyView()` calls `updateOverlay()` synchronously on every wheel/pan event (plus `localStorage.setItem` on every zoom/pan tick). Inside `updateOverlay()`, DOM style writes (`placeBox`, `selBoxEl`, `ctxBar`, `hover-box`) are interleaved with forced synchronous layout reads (`stage.getBoundingClientRect()`, `el.getBoundingClientRect()`, `offsetWidth`/`offsetHeight`, `clientWidth`/`clientHeight`) across all artboard labels ($O(N^2)$ occlusion loop at lines 304-314), multi-selection boxes, agent cursors, and hover highlights.
- **Proposed Fix:**
  - Coalesce `updateOverlay()` (and debounce `localStorage.setItem(key, ...)`) behind `requestAnimationFrame` when triggered by high-frequency pan/zoom/hover events.
  - Batch all `getBoundingClientRect()` / `offsetWidth` reads **before** any DOM style mutations (`placeBox`, `ctxBar.style`, `selSizeEl.style`) to avoid forced synchronous reflows mid-frame.
  - Separate hover-only overlay updates (`#hover-box`) from full artboard label / selection / context-bar geometry calculation when only `ed.hoverId` changed.
- **Expected Impact:** Smooth 60fps panning, zooming, and hover interaction on canvases with dozens of artboards or hundreds of layers.

### 3. [Completed] Replace $O(N)$ / $O(N^2)$ Linked-Artboard Scans with a Group Index
- **Where:** `server/index.ts:675-701` (`linkedArtboards`, `syncLinkedChildren`, `linkedSource`), `server/index.ts:324-328` (`insertChild`), `server/index.ts:790-840` (`addSubtree`), `server/index.ts:826` (`definedRootClasses`)
- **Root Cause:**
  - `linkedArtboards(s, groupId)` iterates `Object.values(s.nodes)` across the entire document and sorts matches. Because `insertChild()` calls `syncLinkedChildren()` on **every** inserted node, bulk HTML writes (`addSubtree`) into a linked artboard trigger a full-document scan per inserted element ($O(\text{total nodes} \times \text{inserted nodes})$).
  - Inside `addSubtree()`, `new Set(definedRootClasses(state.rootCss))` is recomputed recursively for every node in the tree rather than once per `writeHtml()` batch.
  - `nextArtboardPosition()` (`server/index.ts:725-731`) is called on every top-level `spec` during multi-artboard `write_html`.
- **Proposed Fix:**
  - Maintain (or lazily compute per mutation/batch) a `Map<string, string[]>` of `linkedGroupId -> artboardIds`, or pass pre-resolved sibling IDs across batch operations and call `syncLinkedChildren` once per touched linked parent at the end of `addSubtree()` / `batch()`.
  - Compute `const defined = new Set(definedRootClasses(state.rootCss))` once in `writeHtml()` and pass it down to `addSubtree()`.
- **Expected Impact:** Linear $O(K)$ batch HTML insertion even on large multi-page, multi-thousand-layer documents with linked artboards.

---

## Medium Impact

### 4. [Completed] Index Comments, Class Usage Counts, and Base Class Styles in the Layers Panel & Inspector
- **Where:** `ui/src/editor/render.ts:28-35` (`baseStylesOf`, `effectiveClassStyles`, `classUsage`), `ui/src/editor/render.ts:470-527` (`iconFor`, `layerRows`)
- **Root Cause:** On every render of the layers tree:
  - `layerRows()` runs `ed.comments.filter((c) => c.nodeId === id && ...)` per visible row ($O(\text{rows} \times \text{comments})$).
  - `iconFor(n)` calls `effectiveClassStyles(n)` -> `baseStylesOf(c)` which filters the entire `rootOf().rules` array per class per container row.
  - `classUsage(name)` scans `Object.values(ed.S.nodes)` on every call from inspector/root-CSS panels.
- **Proposed Fix:**
  - Build a per-render `Map<string, { count: number, replied: boolean }>` of open comments by `nodeId` once at the top of `layerRows()`.
  - Memoize `Map<string, Record<string, string>>` for base class styles keyed on `ed.S.rootCss` reference, and memoize class usage counts keyed on `ed.S.version`.
- **Expected Impact:** Eliminates quadratic tree-panel & inspector work on projects with large root CSS stylesheets or many comment threads.

### 5. [Completed] Scope Headless Chrome `contentKey` Per Artboard and Support Selective Cache Invalidations
- **Where:** `server/index.ts:965` (`contentKey`), `server/renderer.ts:236-258` (`load`), `server/index.ts:991-1059` (`auditArtboards`)
- **Root Cause:**
  - `renderer` sets `contentKey: () => `${state.id}:${state.version}:${fontsRev}``. Any edit anywhere in the project (even on a different page or unrelated artboard) bumps `state.version`, invalidating `renderer.shown` and forcing a full `Page.navigate` + `document.fonts.ready` round trip on the next `get_screenshot`, `audit_artboard`, or `get_computed_styles` call.
  - `auditArtboards()` awaits `renderer.audit()` strictly sequentially across artboards, even when only one artboard changed or when multiple widths/artboards are audited together.
- **Proposed Fix:**
  - Compute per-artboard content fingerprints (e.g., hash/version of that artboard's subtree + `state.rootCss` + `state.icons` + `fontsRev`) or track touched artboard IDs per commit in `server/history.ts` so untouched artboards reuse the loaded Chrome page when `this.shown` matches.
  - When capturing multiple viewports (`widths: [...]`) of the same artboard in `get_screenshot` (`server/mcp-tools.ts`), avoid full `Page.navigate` reloads between widths; reuse the loaded DOM and only update `Emulation.setDeviceMetricsOverride` + wait one animation frame.
- **Expected Impact:** Faster multi-viewport responsive screenshots and zero unnecessary reloads when auditing/screenshotting untouched artboards.

### 6. [Completed] Reduce `structuredClone` & `JSON.stringify` Overhead in Undo Tracking and Metadata Diffs
- **Where:** `server/history.ts:299-359` (`docMeta`, `sameJson`, `beginTracking`, `endTracking`), `server/history.ts:371-384` (`applyPatchSide`)
- **Root Cause:**
  - `beginTracking()` calls `docMeta(state)` on **every** mutation (`mutate` / `batch`), performing `structuredClone` of the entire `rootCss`, `icons`, and `components` objects up front, and `endTracking()` calls `docMeta(state)` + `sameJson(tr.meta, meta)` (`JSON.stringify` of both full objects) even when a node edit never touched `rootCss`, `icons`, or `components`.
  - Every property read inside the `state.nodes` Proxy during an edit clones the node (`structuredClone(raw[id])`) even for read-only lookups (`getNode`, `isPage`, ancestor walks).
- **Proposed Fix:**
  - Copy-on-write / reference-equality check for metadata: capture original object references `(doc.pages, doc.rootCss, doc.icons, doc.components)` in `beginTracking()` and only clone/diff a metadata field if its object identity changed or when a metadata-mutating helper runs.
  - Perform shallow structural / dirty comparison or separate read helpers from the write proxy for read-only lookups (`isPage`, `artboardOf`, `safePageOf`) inside mutations so reading ancestor nodes does not eagerly `structuredClone` untouched layers.
- **Expected Impact:** Lower CPU and GC pressure during bulk node edits, drags, and HTML writes on large documents.

---

## Low Impact / Nice-to-Have

### 7. [Completed] Cache Export / Render Outputs by `(doc.id, doc.version, fontsRev)`
- **Where:** `server/export.ts:205-242` (`toHtml`), `server/export.ts:549-571` (`toJsx`, `exportCode`), `server/routes/canvas.ts:102-107` (`/render/:id`, `/api/export`)
- **Root Cause:** `renderPageHtml`, `toHtml`, and `toJsx` walk the target subtree, run `subtreeKeys` + `exportStyles` + CSS layer assembly on every request, even across repeated `/render/:id` or `get_jsx` calls at the same `state.version`.
- **Proposed Fix:** Maintain a bounded LRU cache (e.g. 16-32 entries) keyed on `${doc.id}:${doc.version}:${fontsRev}:${format}:${nodeId}:${width ?? ""}`.

### 8. [Completed] Throttle / Coalesce Workspace SSE Broadcasts and Activity Scans During Rapid Edits
- **Where:** `server/projects.ts:228-257` (`persist`, `projectList`), `server/history.ts:479-513` (`allActivitySessions`, `sendActivity`)
- **Root Cause:** Every `commit()` synchronously runs `projectSummary(state)` (scanning all nodes), updates workspace metadata, and broadcasts the full `projects` SSE payload (`projectList()`) plus an async `allActivitySessions()` scan across all workspace projects (`sessionsOf(p.id)` + sort) to every connected SSE client.
- **Proposed Fix:** Cache `layerCount` / `artboardCount` incrementally or only emit `projects` + `activity` SSE events at most once per `PERSIST_THROTTLE_MS` (trailing-edge coalesce alongside `scheduleWrite`), and cache sorted `sessions` per project until `saveSessions` updates them.
