# Contributing

## Architecture

- **Backend (`cmd/`, `internal/`)**: Pure-Go backend packages wired together by [`internal/app`](internal/app/) and served via [`internal/httpapi`](internal/httpapi/) + [`internal/mcp`](internal/mcp/).
  - Keep `internal/` packages free of global mutable singletons (`app.App` owns all state and lifecycle) so the same core serves CLI/Docker ([`cmd/weft`](cmd/weft/)) and desktop targets.
  - Serve static frontend assets through `io/fs.FS` rather than hardcoded disk paths.
- **Desktop (`desktop/`)**: Separate Go module (`github.com/rocketonthemoon/weft/desktop`) wrapping `internal/app` + `internal/httpapi` inside a Wails v2 WebView (`npm run build:desktop`).
- **Editor UI (`ui/`)**: Svelte 5 + Vite TypeScript frontend built into `public/` (`npm run build`).
- **Tests (`internal/*/*_test.go`, `cmd/*/*_test.go`, `test/*.test.ts`)**: Go unit/race/fuzz tests (`go test -race ./cmd/... ./internal/...
go vet -C desktop ./...
go test -C desktop -race ./...`) plus black-box HTTP, MCP, and Chromium UI tests (`npm test`).

## Go conventions

- Run `go vet ./cmd/... ./internal/...` and `go test -race ./cmd/... ./internal/...` (avoid `go test ./...` at the repo root if `node_modules/` is present).
- Preserve JSON wire compatibility with [`internal/types/types.go`](internal/types/types.go) and [`ui/src/lib/types.ts`](ui/src/lib/types.ts).
- Keep [`internal/rootcss/`](internal/rootcss/) and [`ui/src/lib/root-css.ts`](ui/src/lib/root-css.ts) in sync on selector/cascade semantics; cross-runtime vectors live in [`internal/rootcss/testdata/golden.json`](internal/rootcss/testdata/golden.json).

## UI & test TypeScript

The frontend and test TypeScript files run directly under Node (≥ 22.18 type stripping for `test/`) or Vite (`ui/`). `npm run typecheck` runs `tsc -p .`, `tsc -p test`, and `svelte-check --tsconfig ui/tsconfig.json`. Keep it at 0 errors.

### Only erasable TypeScript

- No `enum`, `namespace`, or constructor parameter properties (`"erasableSyntaxOnly": true`). Use a union of string literals or a `const` object instead of an enum.
- Import types with `import type` (`"verbatimModuleSyntax": true`).
- Write the `.ts` extension in relative imports: `import type { Doc, Layer } from "../lib/types.ts"`.

### Where frontend types live

- **Document and history types** (`Layer`, `Doc`, `Patch`, `HistoryEntry`, `Checkpoint`, `Font`, …) live in `ui/src/lib/types.ts`. Keep changes in sync with `internal/types/types.go`.
- **Editor globals** (`window` additions, untyped libraries) are declared in `ui/src/globals.d.ts`.
- **Types used by one module only** stay in that module as a local `type`.

### Casting DOM lookups

`querySelector` returns `Element | null`. In the editor:

- Use `$()` / `$input()` from `ui/src/editor/core.ts` for elements that are always in `ui/index.html`. They cast to `HTMLElement` / `HTMLInputElement`, and `npm run lint` (`test/lint.ts`) checks the ids they use exist in `ui/index.html`, so the cast is safe.
- For elements that may be missing (layers on the canvas, dynamically created nodes), call `querySelector` and handle `null`:

  ```ts
  const el = world.querySelector<HTMLElement>(`[data-node-id="${id}"]`);
  if (!el) return;
  ```

- Cast event targets with `tgt(e)` / `closestTo(e, sel)` rather than `as any`.
- `ed.S` (the open document) is `Doc | null` until a project loads; check it before use.

### Svelte components

Components use `<script lang="ts">` and type their props on the `$props()` destructure:

```svelte
<script lang="ts">
  let { filled = false, color = "currentColor" }: { filled?: boolean, color?: string } = $props();
</script>
```

### E2E & browser tests

Black-box suites in `test/*.test.ts` run under `node --test` against the compiled Go server (`cmd/weft`). `test/tsconfig.json` is strict except for `noImplicitAny`, because API and CDP JSON payloads are dynamic; `test/globals.d.ts` types `Response.json()` as `Promise<any>` in tests only.

## Before you open a PR

```bash
go vet ./cmd/... ./internal/...
go test -race ./cmd/... ./internal/...
npm run lint
npm run typecheck
npm test
npm run fuzz:undo
```
