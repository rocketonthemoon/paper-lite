# TypeScript-to-Go Backend Migration Plan (`weft`)

## Objective

Convert **every backend TypeScript file** in `weft` (`server/`, `server/routes/`, `shared/` backend usage, and backend scripts in `scripts/`) to **Go**, while preserving 100% behavioral, HTTP/SSE, MCP, and on-disk persistence compatibility (`data/workspace.json`, `data/projects/*.json`, `.history.jsonl`, `.sessions.json`, `.git` checkpoints, `.remote.json`, `fonts/`, `assets/`).

The Svelte/Vite frontend (`ui/`) remains TypeScript/Svelte and continues to build into `public/`.

### Strategic End-Goal: Wails Desktop App

After this backend migration is complete, the next milestone is wrapping `weft` as a native **Wails desktop application**. Every Go package in this migration MUST therefore be designed for Wails readiness from Day 1:

1. **Zero global mutable singletons** in `internal/app` — encapsulate server/document state in an explicit `app.App` struct initialized with `app.Config` (`DataDir`, `PublicFS io/fs.FS`, `Host`, `Port`, `ChromePath`, `AllowedHosts`, etc.) and clean `Start(ctx)` / `Shutdown(ctx)` lifecycle methods.
2. **Embeddable frontend (`io/fs.FS`)** — serve `public/` via `fs.FS` rather than hardcoded OS filesystem paths so `cmd/weft` can use `os.DirFS` (or embedded `public/`) and the future Wails binary can pass `embed.FS` directly.
3. **Pure-Go, CGO-free dependencies wherever possible** (especially `go-git/v5` instead of `libgit2`, stdlib `archive/zip`, stdlib `compress/zlib` + pure-Go `brotli`, pure-Go `golang.org/x/net/html`, `coder/websocket`) so cross-compilation for macOS (arm64/amd64), Windows, and Linux in Wails requires no C toolchain headaches.
4. **Separate `internal/` packages from `cmd/` entrypoints**:
   - `cmd/weft/main.go` — standalone HTTP/SSE/MCP server (CLI / Docker)
   - `cmd/weft-stdio/main.go` — MCP stdio ⇄ Streamable HTTP relay (`server/mcp-stdio.ts` replacement)
   - `cmd/gen-css-properties/main.go` — CSS property generator (`scripts/gen-css-properties.ts` replacement)
   - Future `cmd/weft-desktop/` (or root `main.go` + `wails.json`) — Wails desktop app importing `internal/app` and `internal/httpapi` directly in-process.

---

## Complete Backend File Inventory (34 Backend Files + 3 Scripts)

| Source TypeScript File | LOC | Target Go Package / File | Notes |
| --- | ---: | --- | --- |
| `server/types.ts` | 241 | `internal/types/types.go` | Exact JSON tags matching `ui/src/` contract (`ui/` keeps frontend type copy/symlink in Phase 9) |
| `shared/css-properties.ts` | 143 | `internal/model/css_properties.go` | Generated set of Chromium camelCase CSS properties |
| `shared/root-css.ts` | 440 | `internal/rootcss/rootcss.go` | Parser/canonicalizer/nested-CSS expander; `shared/root-css.ts` kept for `ui/`, verified via shared golden vectors |
| `server/model.ts` | 700 | `internal/model/` | IDs, tag/attr/style sanitization, CSS var/class lint, project normalization |
| `server/render-cache.ts` | 110 | `internal/cache/` | Bounded LRU string cache, artboard content hasher, audit cache |
| `server/tracking.ts` | 202 | `internal/history/tracking.go` | Copy-on-write patch tracker (`Patch`, `PatchSide`, `PatchMeta`) |
| `server/selective-revert.ts` | 264 | `internal/history/revert.go` | Selective per-agent undo/redo & conflict detection |
| `server/linked.ts` | 47 | `internal/linked/` | Linked responsive artboard group index |
| `server/html-import.ts` | 160 | `internal/htmlimport/` | HTML fragment parser (`golang.org/x/net/html`), inline style & `<icon />` support |
| `server/icons.ts` | 102 | `internal/icons/` | SVG icon sanitization & `LayerSpec` expansion |
| `server/components.ts` | 690 | `internal/components/` | Component creation, instantiation, override tracking, propagation |
| `server/design-tokens.ts` | 430 | `internal/designtokens/` | W3C Design Tokens (`tokens.json`) export/import & design lint |
| `server/design-system.ts` | 417 | `internal/designsystem/` | Root CSS CRUD, cross-project import, icon registry |
| `server/audit.ts` | 472 | `internal/audit/` | Contrast/WCAG math, font family extraction, DOM audit JS builder |
| `server/fonts.ts` | 362 | `internal/fonts/` | TTF/OTF/WOFF (`compress/zlib`)/WOFF2 (`andybalholm/brotli`) metadata parser & library |
| `server/assets.ts` | 428 | `internal/assets/` | Asset library, multipart upload, SSRF-safe `http.Client` (`net.Dialer.Control` IP check) |
| `server/comments.ts` | 181 | `internal/comments/` | Pin comments, threads, agent visibility, resolution |
| `server/export.ts` | 816 | `internal/export/` | HTML+CSS export, JSX component extraction, ZIP archive (`archive/zip`) |
| `server/preview.ts` | 134 | `internal/preview/` | Render frame HTML, preview shell HTML, full page HTML |
| `server/checkpoint-store.ts` | 396 | `internal/checkpoint/` | Bare git repos (`go-git/v5` + loose-object zlib fast path), `Weft-*` trailers, HTTPS push/pull |
| `server/history.ts` | 966 | `internal/history/` | Undo/redo stack, batching, activity sessions, checkpoints, git API |
| `server/projects.ts` | 544 | `internal/projects/` | Workspace persistence, atomic writes, write queue, project CRUD |
| `server/presence.ts` | 320 | `internal/presence/` | Multi-agent presence, cursors, UI selection, activity tracking |
| `server/renderer.ts` | 357 | `internal/renderer/` | Headless Chrome CDP over WebSocket (`coder/websocket`), process-tree kill, idle timer |
| `server/mcp-tools.ts` | 1475 | `internal/mcp/` | All 68 MCP tools via `github.com/modelcontextprotocol/go-sdk/mcp` |
| `server/mcp-stdio.ts` | 27 | `cmd/weft-stdio/main.go` | stdio ⇄ Streamable HTTP MCP relay |
| `server/routes/common.ts` | 19 | `internal/httpapi/common.go` | Request helpers, client ID, JSON error responses |
| `server/routes/canvas.ts` | 119 | `internal/httpapi/canvas.go` | Canvas node/page/comment/style/root-css HTTP routes |
| `server/routes/history.ts` | 74 | `internal/httpapi/history.go` | History, undo/redo, checkpoints, git remote HTTP routes |
| `server/routes/projects.ts` | 131 | `internal/httpapi/projects.go` | Workspace, projects, fonts, assets, export HTTP routes |
| `server/routes/system.ts` | 122 | `internal/httpapi/system.go` | `/events` SSE stream & `/mcp` Streamable HTTP transport |
| `server/routes/index.ts` | 14 | `internal/httpapi/router.go` | HTTP route wiring, host-header/CORS guard, static `fs.FS` |
| `server/index.ts` | 1411 | `internal/app/` + `cmd/weft/main.go` | Embeddable `App` core, page/canvas ops, graceful shutdown |
| `scripts/gen-css-properties.ts` | 61 | `cmd/gen-css-properties/main.go` | Chrome CSS property list generator |
| `scripts/fuzz-undo.ts` | 131 | `cmd/fuzz-undo/main.go` (+ keep black-box harness) | Interleaved multi-agent/user undo/redo invariant fuzzer |
| `scripts/ensure-ui-build.ts` | 31 | `Makefile` / build script | Ensures `public/` is built before embedding/running Go binary |

---

## PR Execution, CI Watch & Auto-Merge Protocol

**Every single phase is delivered as its own dedicated Pull Request to `main`.**  
For each Phase $N \in \{1..9\}$:

1. **Sync `main` & Branch**:
   ```bash
   git checkout main && git pull --ff-only origin main
   git checkout -b feat/go-phase-<N>-<slug>
   ```
2. **Implement & Verify Locally**:
   - Write Go packages and comprehensive Go unit/integration tests (`go test -race ./...`, `go vet ./...`).
   - Ensure existing CI checks remain green (`npm run lint`, `npm run typecheck`, `npm test`, `npm run fuzz:undo` where Node server is still active; and Go + UI + E2E checks after cutover).
3. **Commit, Push & Open PR**:
   ```bash
   git status
   git add -A
   git commit -m "feat(go): phase <N> - <short summary>"
   git push -u origin HEAD
   gh pr create --base main --title "Phase <N>: <title>" --body "<summary, files converted, verification>"
   ```
4. **Watch Every PR CI Run to Completion**:
   - Monitor all GitHub Actions checks on the PR until completion:
     ```bash
     gh pr checks --watch --fail-fast
     ```
     (If a workflow has not registered yet, wait briefly and re-run `gh pr checks --watch`; inspect logs on any failure with `gh run view <run-id> --log-failed`.)
   - **If any CI job fails**: diagnose from logs, fix on the same branch, commit, push, and re-run `gh pr checks --watch` until **every required check passes**.
5. **Merge to `main` & Continue**:
   - Once all CI checks pass and the PR is mergeable:
     ```bash
     gh pr merge --squash --delete-branch
     git checkout main && git pull --ff-only origin main
     ```
   - Immediately proceed to Phase $N+1$ from the updated `main`.

---

## Phases

### Phase 1 (PR 1): Go Toolchain, CI Pipeline, Core Types & Root CSS Engine
- **Scope**:
  - Initialize `go.mod` at `weft/go.mod` (Go 1.24+) and directory layout (`cmd/`, `internal/`).
  - Convert `server/types.ts` $\to$ `internal/types/types.go` with exact JSON struct tags and `omitempty`/pointer semantics matching TypeScript (`null` vs omitted fields, `Layer`, `Doc`, `Patch`, `HistoryEntry`, `Checkpoint`, `RemoteStatus`, `Font`, `Asset`, `ActivitySession`).
  - Convert `shared/css-properties.ts` $\to$ `internal/model/css_properties.go`.
  - Convert `shared/root-css.ts` $\to$ `internal/rootcss/` (`Parse`, `Serialize`, `Merge`, `RulesFor`, canonical selector parser, `@media` + `&` nesting, pseudo-classes/pseudo-elements, `400` validation errors).
  - Add cross-runtime golden test vectors verifying `internal/rootcss` matches `shared/root-css.ts` on valid inputs, edge cases, and error messages.
  - Update `.github/workflows/ci.yml` to add a `go-checks` job (`actions/setup-go`, `go vet ./...`, `go test -race ./...`). Keep existing `lint-and-test` and `docker-and-trivy` unchanged.
- **Exit Criteria**: `go test -race ./...`, `go vet ./...`, and all existing Node/Docker CI checks pass on PR 1 $\to$ watch CI $\to$ merge to `main`.

### Phase 2 (PR 2): Core Document Model, Cache, Linked Index, Tracking & Selective Revert
- **Scope**:
  - Convert `server/model.ts` $\to$ `internal/model/` (`HttpError`, `NewID`, `CleanName`, `CleanText`, `CleanTag`, `MergeStyles`, `MergeAttrs`, `LenientMerge`, `EmptyProject`, `EmptyPage`, `NormalizeProject`, `DidYouMean`, CSS var/class lint).
  - Convert `server/render-cache.ts` $\to$ `internal/cache/`.
  - Convert `server/linked.ts` $\to$ `internal/linked/`.
  - Convert `server/tracking.ts` $\to$ `internal/history/tracking.go`.
  - Convert `server/selective-revert.ts` $\to$ `internal/history/revert.go`.
- **Verification**: Port all corresponding unit tests from `test/unit.test.ts` and `test/selective-revert.test.ts` into Go `*_test.go` suites with `-race`.
- **Exit Criteria**: All CI checks pass on PR 2 $\to$ watch CI $\to$ merge to `main`.

### Phase 3 (PR 3): HTML Import, Icons, Components, Design Tokens, Design System & DOM Audit
- **Scope**:
  - Convert `server/html-import.ts` $\to$ `internal/htmlimport/` using `golang.org/x/net/html` (tag aliases, lossy warnings, inline style parser, `<icon />` normalization, event handler stripping).
  - Convert `server/icons.ts` $\to$ `internal/icons/`.
  - Convert `server/components.ts` $\to$ `internal/components/` (create/instantiate/update/override tracking).
  - Convert `server/design-tokens.ts` $\to$ `internal/designtokens/` (W3C Design Tokens import/export & design lint).
  - Convert `server/design-system.ts` $\to$ `internal/designsystem/`.
  - Convert `server/audit.ts` $\to$ `internal/audit/` (contrast math, font family extraction, DOM audit script).
- **Verification**: Port unit tests for HTML import, icons, components, design tokens, design system, and audit.
- **Exit Criteria**: All CI checks pass on PR 3 $\to$ watch CI $\to$ merge to `main`.

### Phase 4 (PR 4): Fonts, Assets, Comments, Export (HTML/JSX/ZIP) & Preview
- **Scope**:
  - Convert `server/fonts.ts` $\to$ `internal/fonts/` (TTF/OTF/WOFF/WOFF2 binary header/name-table parsing using `compress/zlib` and `github.com/andybalholm/brotli`, Google Fonts integration, built-in Geist fonts).
  - Convert `server/assets.ts` $\to$ `internal/assets/` (multipart parser, base64 cap, local file import, SSRF-safe `http.Client` using `net.Dialer.Control` to block private/link-local/loopback IPs including after redirects/DNS resolution).
  - Convert `server/comments.ts` $\to$ `internal/comments/`.
  - Convert `server/export.ts` $\to$ `internal/export/` (HTML+CSS, JSX component extraction, ZIP archive using `archive/zip`).
  - Convert `server/preview.ts` $\to$ `internal/preview/`.
- **Verification**: Port `test/export.test.ts` and fonts/assets/preview sections of `test/unit.test.ts` to Go tests.
- **Exit Criteria**: All CI checks pass on PR 4 $\to$ watch CI $\to$ merge to `main`.

### Phase 5 (PR 5): Git-Backed Checkpoints, History, Sessions & Project Persistence
- **Scope**:
  - Convert `server/checkpoint-store.ts` $\to$ `internal/checkpoint/` using pure-Go `github.com/go-git/go-git/v5` + direct loose-object zlib reader/writer fast path, preserving exact tree layout (`weft.json` + `nodes/<id>.json`), `Weft-*` commit trailers, and `.remote.json` HTTPS push/pull semantics (`GitError` HTTP status mapping).
  - Convert `server/history.ts` $\to$ `internal/history/` (coalesced patches, undo/redo, batching, activity sessions, checkpoint creation/restoration).
  - Convert `server/projects.ts` $\to$ `internal/projects/` (workspace JSON, atomic temp-file + rename persistence, write queue, `.history.jsonl`, `.sessions.json`, project CRUD).
- **Verification**:
  - Port `test/checkpoints.test.ts`, `test/git-remote.test.ts`, `test/history.test.ts`, and `unit.test.ts` persistence tests into Go.
  - Add compatibility test reading/writing real sample project fixtures (`weft/data/projects/*` schema).
- **Exit Criteria**: All CI checks pass on PR 5 $\to$ watch CI $\to$ merge to `main`.

### Phase 6 (PR 6): Presence, Headless Chrome CDP Renderer & Embeddable `internal/app`
- **Scope**:
  - Convert `server/presence.ts` $\to$ `internal/presence/`.
  - Convert `server/renderer.ts` $\to$ `internal/renderer/` (CDP over WebSocket via `github.com/coder/websocket`, Chrome/Edge/`chrome-headless-shell` discovery, temp profile dir cleanup, process-tree termination, idle timer, retryable disconnect).
  - Extract the core document/canvas/page/SSE-event engine from `server/index.ts` into `internal/app/` (`App` struct, `Config`, `SSEHub`, `DocumentMutations`, `Shutdown`, `io/fs.FS` static UI serving) with **no global singletons**, ready for both CLI server and Wails desktop embedding.
- **Verification**: Port `test/renderer.test.ts` (including graceful fallback when Chrome is absent) + concurrency/race tests under `go test -race`.
- **Exit Criteria**: All CI checks pass on PR 6 $\to$ watch CI $\to$ merge to `main`.

### Phase 7 (PR 7): MCP Server (68 Tools) & Stdio Relay
- **Scope**:
  - Convert `server/mcp-tools.ts` $\to$ `internal/mcp/` using `github.com/modelcontextprotocol/go-sdk/mcp`:
    - Register all 68 tools with strict JSON Schema validation (rejecting unknown properties just like Zod `.strict()`), annotations, `SERVER_INSTRUCTIONS`, `GUIDE` (including `topic` filter), and structured error messages.
  - Convert `server/mcp-stdio.ts` $\to$ `cmd/weft-stdio/main.go` (stdio ⇄ Streamable HTTP JSON-RPC relay with `WEFT_URL` and `x-weft-client`).
- **Verification**:
  - Port `test/tools-coverage.test.ts`, `test/mcp-edge-cases.test.ts`, `test/mcp-pool.test.ts`, and `test/server-mcp.test.ts` scenarios into Go MCP integration tests.
  - Verify `cmd/weft-stdio` binary builds cleanly and relays JSON-RPC messages end-to-end.
- **Exit Criteria**: All CI checks pass on PR 7 $\to$ watch CI $\to$ merge to `main`.

### Phase 8 (PR 8): HTTP/SSE Router, `cmd/weft` Binary & Full Black-Box Parity Gate
- **Scope**:
  - Convert `server/routes/{common,canvas,history,projects,system,index}.ts` $\to$ `internal/httpapi/` (Go 1.22+ `net/http.ServeMux`, `/events` SSE, `/mcp` Streamable HTTP `POST`/`GET`/`DELETE`, `/api/*`, `/render/*`, `/preview/*`, host-header check, static `public/` handler).
  - Implement `cmd/weft/main.go` (env config `HOST`, `PORT`, `PUBLIC_URL`, `DATA_DIR`, `ALLOWED_HOSTS`, `PERSIST_THROTTLE_MS`, `TAB_MEASURE_MS`, `CHROME_PATH`, `RENDER_IDLE_MS`, signal handling `SIGINT`/`SIGTERM` + graceful flush).
  - Add black-box parity support in `test/helpers.ts` / CI (`WEFT_SERVER_BIN` pointing to built `weft` Go binary and `WEFT_STDIO_BIN` pointing to `weft-stdio`) so the **entire existing E2E & browser test suite** (`tools-coverage.test.ts`, `server-mcp.test.ts`, `mcp-edge-cases.test.ts`, `mcp-pool.test.ts`, `ui-browser.test.ts`, `ui-interactions.test.ts`, `checkpoints.test.ts`, `git-remote.test.ts`, `history.test.ts`, `export.test.ts`, `fuzz-undo`) runs against the Go server in CI and passes 100%!
- **Exit Criteria**: Both Node baseline tests and full Go-backed E2E + `fuzz:undo` pass in CI on PR 8 $\to$ watch CI $\to$ merge to `main`.

### Phase 9 (PR 9): Production Cutover, Hardened Go Dockerfile, Script Ports & TS Backend Removal
- **Scope**:
  - Convert remaining backend scripts:
    - `scripts/gen-css-properties.ts` $\to$ `cmd/gen-css-properties/main.go`
    - `scripts/fuzz-undo.ts` $\to$ `cmd/fuzz-undo/main.go` (keep black-box HTTP/MCP fuzzing in CI)
  - Decouple `ui/` from `server/types.ts`: move shared frontend TS types into `ui/src/lib/types.ts` (and keep `shared/root-css.ts` for the Svelte canvas, verified by the Phase 1 cross-runtime golden test).
  - Remove `server/` (`server/*.ts`, `server/routes/*.ts`), `scripts/*.ts`, `eslint.config.mjs` server rules, and Node backend-only dependencies (`express`, `@modelcontextprotocol/sdk`, `isomorphic-git`, `parse5`, `zod`, `cross-spawn`, `@types/express`) from `package.json`, keeping `ui/` build/typecheck (`vite`, `svelte`, `svelte-check`, `typescript`) + optional E2E test harness.
  - Update `Dockerfile`:
    - Stage 1 (`node:22-slim`): build Svelte UI (`ui/` $\to$ `public/`).
    - Stage 2 (`golang:1.24-bookworm` with `CGO_ENABLED=0`): build static `weft` binary (embedding `public/` or copying `public/`).
    - Stage 3 (`debian:bookworm-slim`): install `chrome-headless-shell` + runtime libs **without Node.js or npm**, run as non-root user, `HEALTHCHECK` using `/weft --healthcheck` or `curl`/built-in subcommand.
  - Update `.github/workflows/ci.yml`:
    - `go-test`: `go vet ./...`, `go test -race ./...`, `govulncheck ./...`, `go run ./cmd/fuzz-undo`
    - `ui-and-e2e`: UI `svelte-check` + `vite build` + headless Chromium browser E2E tests running against the compiled `weft` Go binary
    - `docker-and-trivy`: builds the new Go-based Docker image, runs the `/api/projects` + `/mcp` screenshot smoke test, and passes Trivy fs/config/image scans cleanly.
- **Exit Criteria**: All CI jobs pass (`go-test`, `ui-and-e2e`, `docker-and-trivy`) on PR 9 $\to$ watch CI $\to$ merge to `main`.

---

## Next Milestone (After Phase 9): Wails Desktop App (`cmd/weft-desktop`)

Once Phase 9 is merged into `main`:
1. Add `wails.json` + desktop entrypoint importing `internal/app` and `internal/httpapi`.
2. Embed `public/` with `//go:embed all:public` so the desktop app is a single self-contained binary with zero runtime dependencies.
3. Resolve `DATA_DIR` to the OS standard user data directory (`os.UserConfigDir()` / `~/Library/Application Support/weft`) when `DATA_DIR` is not explicitly set.
4. Expose an optional native desktop bridge (file dialogs, local MCP endpoint URL copy, system Chrome detection, clean window-close flush via `app.Shutdown`).
