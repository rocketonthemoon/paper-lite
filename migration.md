# TypeScript migration

**Done.** The whole codebase is TypeScript: server, shared code, scripts, tests, editor modules and Svelte components (`<script lang="ts">`). There's still no build step: Node ≥ 22.18 runs the `.ts` files directly (it strips the types), and Vite does the same for the editor. `npm run typecheck` runs in CI:

| Part | Checked by | Mode | Status |
| --- | --- | --- | --- |
| Server, shared code, scripts, `ui/vite.config.ts` | `tsc -p .` (`tsconfig.json`) | `strict` | 0 errors |
| Tests (`test/*.ts`) | `tsc -p test` (`test/tsconfig.json`) | `strict` except `noImplicitAny` | 0 errors |
| Editor UI (`ui/src`: engine and Svelte components) | `svelte-check` (`ui/tsconfig.json`) | `strict` | 0 errors |

Shared types live in `server/types.ts`. The editor's globals are declared in `ui/src/globals.d.ts`. How to write types here: [CONTRIBUTING.md](CONTRIBUTING.md).

Steps 1–6 below are the record of how it was done.

---

## 1. Turn on `noImplicitAny` for the editor UI — Done

Removed `"noImplicitAny": false` from `ui/tsconfig.json` and typed all parameters, event handlers (`PointerEvent`, `KeyboardEvent`, `DragEvent`, etc.), layer ids, and `Layer` references across the editor engine and Svelte components. `svelte-check` passes in full `strict` mode with 0 errors.

## 2. Replace the remaining loose types — Done

- **`WeftRootCss` shared as an ES module:** `shared/root-css.js` exports `WeftRootCss` directly (`server/model.js` re-exports using its real types, and the editor imports it rather than loading `/root-css.js` as a classic script).
- **History & domain types in `server/types.js`** (now `server/types.ts`)**:** Added `HistorySummary`, `Checkpoint`, `RemoteStatus`, `HistoryState`, `Font`, and `IconNode`, and typed `hist` in `ui/src/editor/sync.js` against `HistorySummary` and `Checkpoint`.
- **Closed open index signatures:** Removed `[field: string]: any` from `Layer`, `LayerSpec`, and `ActivitySession` (`server/types.js`) as well as `ProjectRow` and `FontEntry` (`ui/src/editor/state.js`), replacing them with explicit fields.

## 3. Check the editor's two assumptions — Done

- **`$()`, `$input()` and the mount points in `main.js`:** Checked by `test/lint.mjs` against `ui/index.html`; runtime/dynamic lookups use `querySelector` with null checks.
- **`ed.S` typed as `Doc | null`:** Narrowed across the editor modules and Svelte components so callers handle the pre-load `null` state explicitly.

## 4. Split `server/index.js` further — Done

Extracted the remaining large domains from `server/index.js` (now 1,166 lines, down from ~2,700) using `setupX(deps)`:

- **`server/history.js`:** Undo/redo stack, closed-project history cache, selective revert, activity sessions, and checkpoints.
- **`server/projects.js`:** Workspace state (`workspace.json`) and project lifecycle (create, open, rename, duplicate, delete).
- **`server/routes/`:** Grouped HTTP route modules (`common.js`, `canvas.js`, `history.js`, `projects.js`, `system.js`, `index.js`).

Also added `eslint` and `typescript-eslint` to `devDependencies` ahead of Step 5.

## 5. Move to real `.ts` files — Done (option A)

Node 20 reached end of life in April 2026, so we took **option A**: require Node ≥ 22.18, where Node strips TypeScript types natively. There's no build step. (Option B, keeping Node 20 with a `tsc` → `dist/` build, would have changed `npm start`, the Dockerfile, `bin` entries and the MCP stdio launcher.) This isn't backward compatible: Node 20 can't run weft any more.

Rules for `.ts` files (enforced by the tsconfigs):
- Only erasable syntax: no `enum`, no `namespace`, no parameter properties (`"erasableSyntaxOnly": true`).
- Type-only imports use `import type` (`"verbatimModuleSyntax": true`).
- Relative imports use the `.ts` extension (`"allowImportingTsExtensions": true`, fine because `noEmit` is on).

What changed:
1. **Engines:** `package.json` has `"engines": { "node": ">=22.18" }`. CI (`setup-node` `"22"`) and the Dockerfile (`node:22-slim`) resolve to the latest 22.x.
2. **Every module renamed and converted.** A one-off codemod on the TypeScript compiler API turned the JSDoc into TypeScript syntax: `@param` / `@returns` / `@template` became annotations, `@typedef` became `type` (or `import type` for re-imported types), `/** @type {T} */ (x)` casts became `x as T`, and class fields assigned in constructors got declarations. `tsc` then found a handful of places where TS infers differently from checked JS (for example `new Promise<string>(…)` and `new Set<string>(…)` needed type arguments).
   - Server: `server/**/*.ts`, including `index.ts` (`npm start`, the Dockerfile `CMD` and `main` point at it) and `mcp-stdio.ts`.
   - **Breaking for MCP stdio users:** client configs must now point at `server/mcp-stdio.ts`, and the client's `node` must be ≥ 22.18.
   - Shared: `shared/root-css.ts`, `shared/css-properties.ts` (`scripts/gen-css-properties.ts` writes it).
   - Scripts: `scripts/*.ts` (`prestart`, `fuzz:undo`, `gen:css-properties`).
   - Editor: `ui/src/**/*.ts` (including `lib/*.svelte.ts` rune modules), `ui/vite.config.ts`, `ui/index.html` loads `/src/main.ts`. All 32 components use `<script lang="ts">`. Components whose props were untyped now type them on `$props()`, and the inspector panels share `InspectorModel` / `MultiModel` / `SingleModel` from `ui/src/editor/inspector.ts`.
   - Tests: `test/*.test.ts` (`npm test` runs `node --test test/*.test.ts`), `test/helpers.ts`, `test/lint.ts`.
3. **Tooling:** the tsconfigs no longer set `allowJs` / `checkJs`. `eslint.config.mjs` (the only JS file left, so ESLint can load it without a TypeScript loader) lints every `.ts` file with `typescript-eslint`. `test/lint.ts` lints all modules and runs `node --check` only on the remaining `.mjs`, because how `--check` treats `.ts` depends on the Node version.

Follow-ups:
- Turn on `noImplicitAny` for the tests (`test/tsconfig.json`). The tests were never type-checked as JS, and the per-file browser/server helpers (`startBrowser`, `send`, `evalJs`, `rest`, `waitFor`, …) are duplicated across `ui-browser`, `ui-interactions`, `tools-coverage` and `server-mcp`. Moving them into `test/helpers.ts` with types would make this much smaller.
- `test/globals.d.ts` makes `Response.json()` return `Promise<any>` in tests (Node's fetch types say `Promise<unknown>`). Drop it once the test helpers type their responses.

## 6. Small follow-ups — Done

- `typecheck:ui` runs `svelte-check … --output human`, so CI logs are readable.
- Added [`CONTRIBUTING.md`](CONTRIBUTING.md) with a short note on writing types: where shared types live, the `setupX(deps)` pattern, and casting DOM lookups.
