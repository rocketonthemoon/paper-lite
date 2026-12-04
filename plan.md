# weft — Bug, Edge-Case & Performance Fix Plan

Audit of `main` @ `5b76766` (2026-12-04).

**Baseline:** `go vet ./...` is clean and `go test -race ./...` passes for every package. The test suite doesn't cover any of the problems below. They come from reading the code, so **every PR must start with a failing test that reproduces its bug**, and only then fix it.

Severity: **P0** = security or data loss · **P1** = wrong behaviour users will hit · **P2** = performance · **P3** = hardening / cleanup.

PRs are independent unless a dependency is noted. Land them in the order listed.

---

## PR 1 — P0 · Close the cross-site request hole (`Origin: null` / missing CSRF guard)

**Files:** `internal/httpapi/router.go`, `internal/app/app.go` (`OriginAllowed`), `desktop/app.go` (its own `hostAllowed`/origin check)

**Problem**
- `hostGuardMiddleware` lets through any request whose `Origin` is `"null"`, and `OriginAllowed` returns `allowed=true` for `"null"`. A sandboxed iframe (or a `data:` URL / some redirects) on **any website** sends `Origin: null`. Its Host header (`127.0.0.1:3000`) passes the host check, so a malicious page can POST to the local server.
- JSON bodies are decoded without checking `Content-Type` (`decodeOptionalJSONWithRaw`). That means "simple" `text/plain` cross-site POSTs need no CORS preflight.
- Impact, chained: delete or replace projects (`ReplaceState`), call `/mcp` tools, and the worst case, `GitConnect` to an attacker-controlled HTTPS remote with `autoPush: true`, which exfiltrates every design (see PR 4).

**Fix**
1. For non-safe methods (POST/PUT/PATCH/DELETE): reject `Origin: null`. Require `Origin` to match an allowed host, or, when `Origin` is absent, require `Sec-Fetch-Site` to be `same-origin`/`none` (or absent, for CLI clients).
2. Require `Content-Type: application/json` on JSON endpoints, plus `multipart/form-data` or a raw binary type on `/api/assets` uploads. Return 415 otherwise.
3. Apply the same rule in the desktop app's origin check, and keep the `wails://` allowance.
4. Tests: `Origin: null` POST → 403; `text/plain` POST → 415; same-origin POST and header-less curl still succeed; GET `/events` from the Wails origin still works.

---

## PR 2 — P0 · Stored XSS through uploaded assets

**Files:** `internal/httpapi/projects.go` (`GET /api/assets/{file}`), `internal/assets/assets.go` (`AddUpload`, `AssetMime`)

**Problem**
- `AddUpload` accepts any bytes and any extension, and stores the caller's `Mime` for non-image extensions. Uploading `x.html` with `mime: text/html` (or an SVG containing `<script>`) creates a file served **from the editor's own origin** with that content type.
- The handler sets no `X-Content-Type-Options: nosniff`, no `Content-Disposition`, and no CSP, but does set `Access-Control-Allow-Origin: *`.
- Opening the asset URL runs script with full API access (and also bypasses PR 1).

**Fix**
1. Serve every asset with `X-Content-Type-Options: nosniff` and `Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'`.
2. For anything that is not an allow-listed inert image/font/PDF type, send `Content-Disposition: attachment`. Never echo a caller-supplied `text/html`, `application/xhtml+xml` or `text/javascript` type.
3. Use the same headers for `/fonts/files/{file}`.
4. Tests: an uploaded `.html` comes back as attachment with nosniff; an SVG comes back with the sandbox CSP.

---

## PR 3 — P0 · Lost edits: flush/switch race and a corrupt `workspace.json` reset

**Files:** `internal/projects/projects.go`

**3a. A pending project write can be dropped when switching projects.**
- `Persist` schedules a `getText` closure that serialises `stateForBg()` (the *currently published* doc), and it skips the write when `cur.ID != id`.
- The throttle timer's `FlushWrites` takes `pendingWrites` and then waits for `diskMu`. If `OpenProject` runs at that moment, its own `FlushWrites` finds nothing pending, returns immediately without waiting on `diskMu`, and then calls `SetState(newDoc)`.
- When the timer's closure finally runs, it sees the new project and returns `false`. The last ≤300 ms of edits to the previous project are never written.
- **Fix:** have `FlushWrites` always go through `QueueDisk` (so it acts as a barrier for in-flight flushes). Have `Persist` capture the doc **by project id**: serialise the snapshot at schedule time or keep a per-project last snapshot, not "whatever is active now". Test: interleave a timer flush and `OpenProject` with a blocking disk hook, then assert the old project's file holds the final edit.

**3b. `wg.Add(1)` runs inside the `time.AfterFunc` callback** (`armFlushTimerLocked`). That can race with `Close()`'s `wg.Wait()`, which is misuse of `sync.WaitGroup`, and a flush can run after `Close` returns. **Fix:** `wg.Add` when arming the timer, and `wg.Done` in the callback, or when `Stop()` returns true.

**3c. A corrupt `workspace.json` wipes the project list.**
- `LoadWorkspace` silently replaces an unparsable workspace with an empty one, creates "Untitled", and **overwrites** the corrupt file.
- Every project file stays orphaned on disk, and no code path rediscovers it.
- **Fix:** rename the bad file to `workspace.json.corrupt-<ts>`, rebuild the list by scanning `projects/*.json` (with `NormalizeProject` for the summaries), and log a warning. Also adopt orphan project files on normal load.

**3d. `WriteAtomic`/`writePrivate` never fsync** the temp file or the directory before rename, so a power loss can leave empty or old files. Add `f.Sync()` plus a parent-dir sync (best-effort on Windows). The temp suffix is only 2 random bytes in `WriteAtomic`, so widen it to 4+ like `writePrivate`.

---

## PR 4 — P0/P1 · Git remote safety and nil-state panics

**Files:** `internal/checkpoint/checkpoint.go`, `internal/history/manager.go`, `internal/app/app.go`

1. **Token exfiltration / SSRF via remote URL:** `ValidateRemoteURL` accepts any `https://` host, including private, link-local or metadata IPs, and the stored token is sent there. Reuse `assets.IsPrivateIP`-style checks (env opt-out for self-hosted Gitea on a LAN). After PR 1 this mostly matters for MCP-driven connects, but it stays a defence-in-depth item.
2. **`autoPush` has no timeout:** it uses `context.Background()`, and `Push`/`Pull` hold `r.mu` for the whole network call. A hanging remote blocks every later `Commit` (checkpoint), forever. Use `context.WithTimeout` (e.g. 60 s) everywhere, and do the network I/O without holding `r.mu` for the whole call (fetch into a temp ref, then lock only to update refs).
3. **Nil derefs:** `GitStatus`, `GitConnect`, `GitDisconnect`, `GitPush` and `GitPull` call `m.stateSnapshot().ID` without a nil check. App wiring `RepoOf` drops the error (`repo, _ := a.Projects.RepoOf(id)`), so a `nil *Repo` reaches method calls. Return 409 "no project open" or 500 instead of panicking.
4. **Unsynchronised remote file:** `SetRemote`/`ClearRemote` don't take `r.mu`, so they race with `noteRemote`'s read-modify-write during a push. A disconnect can be undone, or an old URL rewritten. Take the lock.
5. **Git ops run outside `docMu`:** `App.GitStatus`/`GitPush`/`GitPull` read state with no lock. Confirm `stateSnapshot` uses the published snapshot; if it doesn't, route them through it.

---

## PR 5 — P1 · SSE consistency

**Files:** `internal/httpapi/system.go` (`GET /events`), `internal/app/sse.go`, `ui/src/editor/sync.ts`

1. **Missed events at connect:** the handler takes the initial `state`/`history`/`comments`/`presence`/... snapshot and writes it **before** `a.SSE.AddClient`. Events fired in between are lost. Patches self-heal through the version check, but `comments`, `history`, `projects`, `fonts`, `presence` and `activity` are absolute pushes that never resync. **Fix:** `AddClient` first, then snapshot, then drain the queue.
2. **Silent drops for slow clients:** `dispatch` drops messages when the 256-slot buffer is full. A dropped non-patch event leaves the tab permanently stale, and a dropped *final* patch leaves it stale until the next edit. **Fix:** on overflow, mark the client "lagged". Close the stream (the browser `EventSource` reconnects and re-receives a full snapshot) or queue a single `resync` event.
3. **Shared diff baseline:** `lastSentRootCssJSON`/`lastSentComponentsJSON` are hub-global. They're correct only while every client receives every patch, which item 2 breaks. Once lagged clients are force-resynced, this is fine. Document the invariant.
4. Add a write deadline per frame (`rc.SetWriteDeadline(now+30s)` before each write) so a half-dead TCP peer can't pin the handler goroutine.

---

## PR 6 — P1 · Audit cache corruption and other correctness edge cases

**Files:** `internal/app/canvas.go`, `internal/app/app.go`, `ui/src/editor/sync.ts`

1. ~~**`AuditArtboards` mutates cached reports.**~~ *Not a bug:* `cache.NewAuditCache` deep-copies values (a JSON round trip) on both `Get` and `Set`, so annotating a returned report never touches the cache. Found while writing the regression test for this PR.
2. **Audit key vs. content drift:** the content key is computed under `docMu`, but Chrome renders `/render/:id` later. If the doc changed in between, the cache stores a newer render under the older key. Fetch the render HTML along with the key (or re-check the key after the audit, and skip caching on a mismatch).
3. **Missing `activeCtx` propagation:** `RenameProject`, `DuplicateProject`, `JumpHistory`, `UndoLastAgentRun`, `SaveCheckpoint` and the comment wrappers don't set `a.activeCtx`. Components or design-system mutations triggered from them lose MCP agent attribution. Better, **remove the `activeCtx` field entirely**: pass `ctx` explicitly through `Deps.Mutate(ctx, …)`. A context stored in a struct is fragile.
4. **Duplicated `SwitchPage` / `switchPageLocked`:** make `SwitchPage` call the locked variant. It also calls `Presence.SetUISelection` and SSE sends while holding `docMu`; check for lock-order issues.
5. **`FocusNodes` / `CreatePage` / `AuditArtboards` dereference `a.state` without a nil guard.** Add a shared `requireDocLocked()` helper that returns 409.
6. **Renderer base URL is hard-coded to `127.0.0.1`** (`app.New`). With `HOST=::1` or a specific LAN IP, headless Chrome can't reach the server, and audits and screenshots fail. Derive it from the actual listener address.
7. **`cmd/weft` `PORT` parsing:** an invalid or out-of-range value silently falls back to 3000. Fail fast with a clear error.
8. **UI startup:** `JSON.parse(localStorage.getItem(viewKey()))` in `sync.ts` has no `try/catch`, so corrupt saved view state breaks editor boot. Wrap it and discard bad values. `S.nodes[S.rootId].children` assumes `rootId` exists; guard it in `render()`.

---

## PR 7 — P2 · Server-side hot path: stop deep-cloning the whole doc on every edit

**Files:** `internal/app/app.go` (`publishSnapshotLocked`, `cloneDoc`), `internal/history/manager.go` (`commit`), `internal/app/sse.go` (`BroadcastPatch`)

**Problem (per single edit):**
- `commit()` → `Persist` → `publishSnapshotLocked()` makes a **full deep clone** of every node, RootCss, icons and components, plus a JSON marshal/unmarshal round-trip of all comments.
- `commit()` → `BroadcastPatch` → `publishSnapshotLocked()` makes **a second full clone**.
- `BroadcastPatch` then JSON-marshals all of `RootCss` and `Components` just to diff them against the last send.
- So every keystroke-level edit costs O(document) about 3× while `docMu` is held.

**Fix**
1. Publish once per commit: drop the clone from `persistFn` and publish only in `BroadcastPatch`/`Broadcast`.
2. Make the snapshot structural-sharing: the tracker already knows the touched node IDs (`patch.After.Nodes`). Build the new snapshot by copying the previous snapshot's map (shallow) and cloning only the touched layers. Do the same for RootCss/Icons/Components, which the tracker records as touched.
3. Replace the comments JSON round-trip with a typed deep copy.
4. Send `rootCss`/`components` in patches based on the tracker's touched flags, not by re-marshalling and `bytes.Equal`.
5. Add a benchmark (`BenchmarkUpdateNode_5kLayers`) and record before/after numbers in the PR.

---

## PR 8 — P2 · Other server performance

1. **`ExportProjectZIP` holds `docMu` for the whole archive build** (reads other projects, fonts and assets, then zips). It blocks all edits and MCP calls during export. Snapshot under the lock and build the ZIP outside it.
2. ~~**`AuditArtboards` audits artboards sequentially.** Run them through a small worker pool (e.g. 3), bounded by the renderer's tab pool.~~ *Not done: the renderer drives a single Chrome page and serialises every job on `jobMu`, so there is no tab pool. A worker pool would only queue on that lock. Parallel audits need a multi-target renderer first.*
3. **`DeletePage`'s `drop()` is O(nodes × comments)** (it scans all comments for each deleted node) and recursive, so deep trees risk deep stacks. Build `nodeID → []commentIdx` once, and walk iteratively.
4. ~~**History trimming:** at `HistoryLimit`, every commit runs `slices.Clone(timeline[1:])`, an O(limit) copy per edit. Use a ring buffer or trim in chunks.~~ *Not worth it: `HistoryLimit` is 60, so the trim copies 60 entries. The clone also stops saved closed-project timelines from aliasing the live one.*
5. **`Persist` re-marshals `workspace.json` (indented) on every edit** even when only `UpdatedAt` changed. That's fine with the throttle, but skip the write when bytes are unchanged.
6. `ProjectPreview`, `HistoryPayload` and similar read-only getters take the exclusive `docMu`. Serve them from `PublishedState()` where possible so reads don't contend with writes. *Done for `ProjectPreview`, `ExportProjectZIP` and the open project in `ReadProject`. The history getters read the history manager's own state, not the doc, so they still need `docMu`.*

---

## PR 9 — P2 · Editor (UI) rendering performance

**Files:** `ui/src/editor/sync.ts`, `ui/src/editor/render.ts`

1. Each `patch` SSE event calls `applyState` → `render()` synchronously. `render()` reconciles the whole page tree, re-renders layers, the inspector and the comments panel, and calls `updateOverlay()`. A burst of agent patches (tens per second) gives one full render per patch. **Fix:** coalesce with `requestAnimationFrame` (apply patches to `ed.S` immediately, render at most once per frame).
2. A tab that falls behind fetches the full `/api/state` and then discards every queued patch with `version <= S.version`. That's correct, but if patches keep arriving with gaps, each gap triggers another full fetch. Debounce the resync and ignore patches until it completes.
3. `renderCanvasCss` runs `document.querySelectorAll("style[data-artboard-css]")` on every render. Track the elements in a `Map` instead.
4. Measure with the existing Playwright UI tests plus a 2k-layer fixture before and after the change.

---

## PR 10 — P3 · Hardening and cleanup

1. **SSRF gaps in `IsPrivateIP`:** IPv6 forms that embed IPv4 aren't covered: NAT64 `64:ff9b::/96`, 6to4 `2002::/16`, IPv4-compatible `::a.b.c.d`, Teredo `2001::/32`. Neither are `192.0.0.0/24`, `192.0.2.0/24`, `198.51.100.0/24` and `203.0.113.0/24`. Extract the embedded v4 and re-check. Prefer `netip.Prefix` tables.
2. **`filePath` imports (fonts and assets via MCP) can read any file the server user can read** and copy it into the served asset library. Restrict to an allow-listed root (`WEFT_IMPORT_ROOT`, default the CWD and home, excluding dotfiles), or require the file to sniff as an image or font before storing.
3. `http.Server` in `cmd/weft` and `desktop` sets only `ReadHeaderTimeout`. Add `ReadTimeout` (non-SSE routes), `IdleTimeout` and `MaxHeaderBytes`.
4. `DeleteProject` doesn't cancel or wait for in-flight `CommitCheckpoint` goroutines for that id beyond `repo.WaitIdle()`. A commit queued after the wait can recreate `projects/<id>.git`. Mark the id as deleted in `Store` and have `RepoOf` refuse it.
5. ~~Remove dead code: `var _ = maps.Clone[...]` in `app.go`.~~ *Done in PR 7.*
6. CI: add `staticcheck` and run the `desktop` module's vet in the main job. Run the Node UI tests (`npm test`) on PRs if they aren't already gated. *The desktop vet and `npm test` were already gated, so only staticcheck was added.*

---

## UI and user-mishap cases (PRs 11–16)

Second pass over `ui/src/editor/*` and `desktop/` for what happens when someone uses the app "wrong": holding keys, double-clicking, acting mid-gesture, bad input, two tabs, no network, and odd folders. Same rule as above: reproduce each one first (Playwright in `test/ui-*.test.ts`, or a Go test for desktop).

---

## PR 11 — P0 · Holding or repeating destructive keys

**Files:** `ui/src/editor/keyboard.ts`, `ui/src/editor/selection.ts`

1. **Holding Delete/Backspace can wipe a whole branch.** Key auto-repeat fires `removeSelected()` about every 30 ms. Each call sends `DELETE` for the *still-selected* id (the first request hasn't returned yet), so the repeats get 404 toasts. Once the first one resolves, the selection moves to the parent (`select(parent)`), and the next repeat deletes the **parent**, then the grandparent, up to the artboard. **Fix:** ignore `e.repeat` for Delete, Backspace, Ctrl/Cmd+D and Enter. Add an in-flight lock (`ed.deleting`) so a second delete waits until the first resolves. After deleting, don't select the parent while the key is still held.
2. **Holding Ctrl/Cmd+D** creates one duplicate per repeat (dozens). Ignore `e.repeat`, or allow at most one in flight.
3. **Holding Ctrl/Cmd+Z / Y** fires many parallel `/api/undo` POSTs that race. That's fine server-side but it overshoots what the user meant. Serialise them: queue, max one in flight.
4. **Arrow-key nudges are lost while held.** Each repeat computes `left = num(n.styles.left) + 1` from `ed.S`, which hasn't been updated by the SSE patch yet. Ten presses send `left: 101` ten times instead of reaching 110. The multi-select path (`batchEdit`) has the same problem. **Fix:** keep a local pending offset per node (or apply the nudge optimistically to `ed.S` and the DOM), send the accumulated value debounced to about 100 ms, then clear it when the patch arrives.
5. **Keys during an active gesture:** Ctrl+Z, Delete, Ctrl+D and the arrows aren't blocked while `ed.busy`/`ed.pointerHeld` (dragging, resizing or drawing). Undoing in the middle of a drag, then releasing, writes the dragged position on top of the undone state. **Fix:** ignore those keys while a gesture is active, or make Escape **cancel** the gesture (restore `x0/y0` and send nothing). Escape currently does nothing during a drag.
6. **Stale selection crashes:** `S.nodes[ed.sel]` is dereferenced (`n.parentId`, `n.styles`, and `S.nodes[id].styles` in the multi-nudge path) without a guard. If an agent deletes the selected layer and the deferred render hasn't run yet (for example while `pendingRender` is set), pressing Enter, Escape or an arrow throws. Guard with `nodeOf()` and drop missing ids.
7. Delete/Backspace with a comment thread open (focus not in its textarea) deletes the layer behind it. Treat an open thread like a modal for destructive keys.

---

## PR 12 — P1 · Inspector writes to the wrong layer, and focus edge cases

**Files:** `ui/src/editor/inspector.ts`, `ui/src/components/inspector/*.svelte`

1. **A half-typed field is applied to the newly selected layer.** `inspectorChange` reads `ed.sel` *when `change` fires*. Type `240` in W, then click another layer on the canvas: the canvas `pointerdown` handler runs `select(newId)` before the input blurs, so the blur's `change` patches the **new** layer. Same with the Tab key into the layers panel, and with Ctrl/Cmd+K → selecting a node. **Fix:** stamp each field with `data-node-id` at render time and patch that id, ignoring the change if the node no longer exists. Add a Playwright test.
2. **Switching project or page while a field is focused:** the same mechanism sends the value to a node id that doesn't exist (404 toast) or, worse, to a matching id after a checkpoint restore. Covered by the fix in item 1, plus a project-id check (see PR 13).
3. **The position → absolute switch** uses `el.offsetLeft/offsetTop`, which are relative to the `offsetParent`, not the layer's parent node. The layer jumps when the parent isn't positioned. Compute the position relative to the parent's rect.
4. Arrow-stepping clamps only `percent` fields. W, H, font-size and border-radius can go negative. The CSS validity check rejects some values but not all (negative `fontSize` → toast, but negative `borderRadius` is silently invalid). Clamp at 0 for size properties.
5. **The class-add field** accepts an empty, duplicate or whitespace-containing class name (`"a b"` becomes one class token). Trim, split on whitespace, and drop duplicates. *On inspection it is a `<select>` of defined classes, not a text field, so whitespace can't be typed in. Duplicates are now dropped.*
6. Escape on a *textarea* (CSS JSON, root CSS) discards a long edit with no confirmation. Ask first when the content differs from the saved value.

---

## PR 13 — P1 · Two tabs, two windows, and "who am I editing?"

**Files:** `internal/httpapi/*`, `internal/app/app.go`, `ui/src/editor/core.ts` (`api`), `ui/src/editor/sync.ts`

The server has **one global open project**. Every tab, every agent and the desktop window share it.
1. **Opening project B in tab 2 drags tab 1 (and all agents) to B.** In-flight requests from tab 1 (a PATCH, a drag end, **Ctrl+Z**) then land on B: undo is not project-scoped, so tab 1's Ctrl+Z undoes B's last edit. **Fix:** the client sends `X-Project-Id` (and the page id where relevant) on every mutating request. The server returns `409 project changed` on a mismatch, and the client toasts "This project was switched in another window" and resyncs. Undo/redo/jump must carry the project id.
2. **Undo is shared** between you and agents (`/api/undo` steps the global timeline). Pressing Ctrl+Z right after an agent edit undoes the *agent's* step, not your own. Decide the product rule and make it explicit: per-author undo via the existing selective-revert path, or a toast naming whose edit was undone ("Undid Claude's 'Add header'"). *Decision: undo stays shared (one timeline), and Ctrl+Z/Y toast whose step they undid ("Undid Claude's “…”"). Per-author undo remains available through the activity panel's revert.*
3. **Rapid project switching** (click A, then B before A loads) sends two `open` requests. That's fine server-side, but the dashboard and menus close after the first. Disable project rows while an open is in flight.
4. Inline text edits and focused fields in tab 1 are deferred (`pendingRender`) while tab 2 edits the same layer. On commit, tab 1 overwrites tab 2's text with no conflict signal. Send `baseVersion` with text and field patches, and return 409 or warn when the node changed since the edit started. *Done client-side for inline text: on commit, the tab compares the layer's current text with the text it started from and asks before replacing a change made meanwhile. Inspector fields keep last-writer-wins.*

---

## PR 14 — P1 · Double-submits, lost input and closing the tab

**Files:** `ui/src/components/comments/CommentThread.svelte`, `ui/src/components/dashboard/DashDialog.svelte`, `ui/src/components/ProjectMenu.svelte`, `ui/src/editor/startup.ts`, `ui/src/editor/selection.ts`

1. **Duplicate comments:** `send()` clears the text only *after* `await submitComment`. Double-clicking Send or pressing Ctrl+Enter twice posts the same comment twice. Add a `sending` flag and disable the button while the request runs.
2. **Dialogs close before the request:** `DashDialog.submit` and `ProjectMenu.submit` close the dialog, then `await` the request. If rename or create fails (duplicate name, server down), the toast shows but the typed name is gone. Keep the dialog open with a spinner, and close it only on success.
3. **Duplicate / Export ZIP / Restore / Revert session** have no in-flight guard. Double-clicking duplicates the project twice or starts two exports. Disable the control while the promise is pending (a small `once()` helper in `core.ts`).
4. **Closing or reloading mid-edit loses text.** There's no `beforeunload`, and `pagehide` only flushes the view. An open inline text edit or a focused inspector field is never committed (no blur fires on unload). **Fix:** on `pagehide`/`visibilitychange → hidden`, call `finishEdit(true)` and blur the active field, sending the patch with `fetch(..., { keepalive: true })`. Show `beforeunload` only while a request or edit is actually pending.
5. **IME composition:** in inline text edits, `Enter` commits even during composition. Japanese, Chinese and Korean users lose the word they're composing. Check `k.isComposing || k.keyCode === 229` in `startEdit`'s keydown, the inspector's `Enter → blur`, the comment Ctrl+Enter and the dialogs' Enter.
6. An inline edit of a layer an agent deleted meanwhile ends silently (`el` missing, so the text is dropped). Toast "This layer was deleted while you were editing" and offer to copy the text.

---

## PR 15 — P1 · Paste, drop and upload mishaps

**Files:** `ui/src/editor/imageAdd.ts`, `internal/httpapi/projects.go`

1. **Images between ~18.75 MB and 25 MB always fail.** The client allows up to 25 MB, then base64-encodes into JSON (≈ +33%), which exceeds the server's 25 MB `maxJSONBodyBytes` → 413. Upload the raw `File` as `multipart/form-data` (the server already supports it at `POST /api/assets`). This also saves the base64 CPU and memory cost.
2. **Dropping a file outside `#stage`** (layers panel, inspector, dashboard, top bar) falls through to the browser default: it **navigates away** to the image or downloads it, and loses any open edit. Add window-level `dragover`/`drop` `preventDefault()` for file drags.
3. **Non-image drops are silently ignored** (PDF, ZIP, a folder, a font). Toast "Only images can be dropped on the canvas". Route `.woff2/.ttf/.otf` to the font upload instead.
4. **Pasting an image while the dashboard is open** (or a modal or menu) adds it to the hidden canvas. Ignore paste unless the canvas is visible.
5. **Paste or drop on a page with no artboard visible:** `createImageLayer` falls back to `S.nodes[S.rootId].children[0]`, the *first* artboard, which may be off-screen. Place the image in the artboard under the viewport centre, or create one; tell the user where it went.
6. **Multiple images** are pasted in parallel at the same point (stacked exactly on top of each other) and dropped serially with no progress. Cascade them (offset 16 px each) and show "Uploading 3 of 7…".
7. **Upload succeeds but layer creation fails** (parent deleted meanwhile, server error): the asset is orphaned in the library. Retry with the page as parent, or delete the asset.
8. **"Fetch image from URL"** uses `credentials: "include"`, which sends the user's cookies to arbitrary third-party hosts for no benefit. Use `credentials: "omit"`. A CORS failure gives a cryptic error; suggest the server-side `url` import (it already exists for MCP) as the fallback.
9. A dragged SVG is accepted as `image/svg+xml`. It's safe in `<img>`, but fix the serving side as in PR 2.

> **Done notes:** item 1 sends the file as the raw request body (`POST /api/assets?fileName=…`, `Content-Type` = the image type), which the server already accepts and which needs no multipart encoding on the client. Item 7 deletes the orphaned asset. Item 9 was already handled by PR 2 (`setUntrustedFileHeaders`: `nosniff` and a sandboxing CSP on every inline asset except PDFs); PR 15 adds a test for a raw-uploaded SVG.

---

## PR 16 — P1 · Connection loss and desktop workspace mishaps

**Files:** `ui/src/editor/sync.ts`, `ui/src/editor/drag.ts`, `ui/src/editor/core.ts`, `desktop/app.go`, `desktop/settings.go`

**Connection**
1. **Edits look saved when they weren't.** After a drag or resize, the element keeps its inline `left/top` (`markStale`) even when the `PATCH` fails (server down, 4xx). The user sees the layer moved, but it isn't saved. On failure, `render()` from `ed.S` to snap it back, and say so in the toast.
2. **A permanent "Reconnecting…".** If `/events` returns a non-200 (e.g. 403 after a host change, or a server upgrade with a different origin), `EventSource` stops for good, but the badge says "Reconnecting…" forever. Check `es.readyState === CLOSED`, show "Disconnected — Reload", and retry with backoff by creating a new `EventSource`.
3. **`api()` has no timeout.** A hung request (server paused in a debugger, sleeping laptop, proxy) leaves buttons and promises pending forever, and the in-flight guards from PRs 11/14 would then lock the UI. Add an `AbortController` timeout (e.g. 30 s, longer for export and audit).
4. **While offline** (`navigator.onLine === false` or the SSE is down), every edit produces its own error toast. Show one banner, and disable or queue edits.
5. **A gesture interrupted by alt-tab or a system dialog** can leave `ed.busy = true` if interact.js never fires `end`. `pointer.ts` resets `pointerHeld` on blur but not `busy`, and `render()` keeps deferring (`pendingRender`), so the canvas freezes until the next click. On `window.blur`, end any active drag or resize op (cancel it and clear `busy`), then render.
6. `JSON.parse(ev.data)` in the SSE listeners isn't wrapped in try/catch. One malformed frame throws inside the listener. Wrap it and log.
7. Every `localStorage.setItem` (snap, smart guides, view, expanded layers) can throw: quota exceeded, Safari private mode, or storage disabled by policy. Today that breaks the toggle that called it. Wrap reads and writes in a safe helper (this also covers the `JSON.parse(localStorage…)` boot crash from PR 6).

**Desktop workspace picker**

8. **Switching to a bad folder leaves no workspace open.** `selectWorkspaceLocked` shuts down the old app *before* starting the new one. If the new folder is read-only (a mounted DMG, `/`, a network drive) or `Start` fails, `d.app` stays nil and the user is left with nothing open. **Fix:** start the new app first (or test writability by creating and removing a temp file). Only then swap and shut down the old one. If that fails, remount the previous folder.
9. **Any folder is accepted** — home, `/`, Desktop, a repo checkout, or a weft subfolder like `.../projects` — and the app scatters `projects/`, `fonts/`, `assets/` and `workspace.json` into it. **Fix:** accept an empty folder or one with `workspace.json`. Otherwise offer "Create a `weft` folder inside it?" Reject the system root, the home folder itself, and folders nested inside another workspace.
10. **The same workspace open twice** (two desktop windows, or desktop plus `npm start` with the same `DATA_DIR`): both processes write `workspace.json` and project files, and the last writer wins, which corrupts data. Take an exclusive lock file (`.weft.lock` with PID, via flock or `LockFileEx`) at `App.Start`. On conflict, fail with "This workspace is open in another weft window".
11. **A recent workspace on an unplugged drive** (or a deleted one) fails only after the click. Mark missing entries in the picker (stat on open) and offer "Remove from list".
12. The picker's Escape is blocked while `needsWorkspace` is set, which is correct. But if the default folder is not creatable on first run, the user is stuck with no escape. Show the error inline and keep "Choose another folder" enabled.

> **Done notes:** item 4 shows one "Can't reach weft" notice (and "Connection is back") instead of a toast per failed edit; edits made while offline aren't queued for later, because replaying them blindly over whatever changed in the meantime could do more harm than the failed edit. Item 8 starts the new workspace before closing the open one, so the open one never goes away on a failed switch. Item 9 refuses the folder with a message that suggests a `weft` folder inside it, instead of a second dialog. Item 10's lock lives in `internal/wslock` and is taken by `App.Start`, so it also covers `npm start` and the CLI. Item 12 shows the error inside the picker.

---

## Order and dependencies

| PR | Priority | Depends on | Size |
| --- | --- | --- | --- |
| 1 CSRF / Origin null | P0 | — | S |
| 2 Asset XSS | P0 | — | S |
| 3 Lost edits / workspace recovery | P0 | — | M |
| 4 Git remote safety + nil panics | P0/P1 | (1) for full value | M |
| 5 SSE consistency | P1 | — | S–M |
| 6 Correctness edge cases | P1 | — | M |
| 7 Snapshot hot path | P2 | land after 3 (`Persist` changes) | L |
| 8 Other server perf | P2 | 7 for the `PublishedState` reads | M |
| 9 UI render perf | P2 | 5 (resync semantics) | M |
| 10 Hardening / cleanup | P3 | — | S each, can split |
| 11 Key repeat / mid-gesture keys | P0 | — | S |
| 12 Inspector wrong-layer writes | P1 | — | S–M |
| 13 Multi-tab project scoping | P1 | 1 (header checks live in the same middleware) | M |
| 14 Double-submits / lost input / IME | P1 | — | M |
| 15 Paste / drop / upload | P1 | 2 | M |
| 16 Connection loss + desktop workspace | P1 | 3c (workspace recovery) | M–L |

Each PR needs: a regression test that fails on `main`; `go vet ./... && go test -race ./...`; `npm run typecheck && npm test` for UI-touching PRs; and the undo fuzzer (`SEEDS=1,2,3,4,5 N=300 go run ./cmd/fuzz-undo`) for PRs 3, 6 and 7. UI PRs (9, 11–16) add Playwright cases under `test/ui-*.test.ts` that act out the mishap: holding a key, double-clicking, a mid-drag shortcut, dropping a file outside the stage, two tabs, or a killed server.
