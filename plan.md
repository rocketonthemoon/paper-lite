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

1. **`AuditArtboards` mutates cached reports:** `AuditCache.Get` returns the shared map, then `rep["artboardId"] = …` and `explainAuditLocked(rep)` write layer and parent names into it. Later cache hits carry stale names from an older doc. **Fix:** deep-clone on `Get` (or store immutable JSON bytes) and annotate the clone.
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
2. **`AuditArtboards` audits artboards sequentially.** Run them through a small worker pool (e.g. 3), bounded by the renderer's tab pool.
3. **`DeletePage`'s `drop()` is O(nodes × comments)** (it scans all comments for each deleted node) and recursive, so deep trees risk deep stacks. Build `nodeID → []commentIdx` once, and walk iteratively.
4. **History trimming:** at `HistoryLimit`, every commit runs `slices.Clone(timeline[1:])`, an O(limit) copy per edit. Use a ring buffer or trim in chunks.
5. **`Persist` re-marshals `workspace.json` (indented) on every edit** even when only `UpdatedAt` changed. That's fine with the throttle, but skip the write when bytes are unchanged.
6. `ProjectPreview`, `HistoryPayload` and similar read-only getters take the exclusive `docMu`. Serve them from `PublishedState()` where possible so reads don't contend with writes.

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
5. Remove dead code: `var _ = maps.Clone[...]` in `app.go`.
6. CI: add `staticcheck` and run the `desktop` module's vet in the main job. Run the Node UI tests (`npm test`) on PRs if they aren't already gated.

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

Each PR needs: a regression test that fails on `main`; `go vet ./... && go test -race ./...`; `npm run typecheck && npm test` for UI-touching PRs; and the undo fuzzer (`SEEDS=1,2,3,4,5 N=300 go run ./cmd/fuzz-undo`) for PRs 3, 6 and 7.
