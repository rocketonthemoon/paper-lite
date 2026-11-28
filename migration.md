# TypeScript migration: what's left

The code is still JavaScript with JSDoc types and no build step. `npm run typecheck` runs in CI and checks two things:

| Part | Checked by | Mode | Status |
| --- | --- | --- | --- |
| Server, shared code, scripts, test helpers | `tsc -p .` (`tsconfig.json`) | `strict` | 0 errors |
| Editor UI (`ui/src`: engine and Svelte components) | `svelte-check` (`ui/tsconfig.json`) | `strict` | 0 errors |

Shared types live in `server/types.js`. The editor's globals are declared in `ui/src/globals.d.ts`.

Steps 1–4 below are complete. Steps 5–6 remain; each step should end with `npm run typecheck`, `npm run lint`, `npm test`, `npm run build` and the undo fuzzer / browser checks all passing.

---

## 1. Turn on `noImplicitAny` for the editor UI — Done

Removed `"noImplicitAny": false` from `ui/tsconfig.json` and typed all parameters, event handlers (`PointerEvent`, `KeyboardEvent`, `DragEvent`, etc.), layer ids, and `Layer` references across the editor engine and Svelte components. `svelte-check` passes in full `strict` mode with 0 errors.

## 2. Replace the remaining loose types — Done

- **`WeftRootCss` shared as an ES module:** `shared/root-css.js` exports `WeftRootCss` directly (`server/model.js` re-exports using its real types, and the editor imports it rather than loading `/root-css.js` as a classic script).
- **History & domain types in `server/types.js`:** Added `HistorySummary`, `Checkpoint`, `RemoteStatus`, `HistoryState`, `Font`, and `IconNode`, and typed `hist` in `ui/src/editor/sync.js` against `HistorySummary` and `Checkpoint`.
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

## 5. Move to real `.ts` files (later)

`package.json` has `"engines": { "node": ">=20" }`, and Node 20 can't run `.ts` files directly. The options:

- **A. Drop Node 20 and require Node ≥ 22.18** (or 23.6), where Node removes TypeScript types natively.
  - No build step for the server.
  - Only "erasable" syntax is allowed: no `enum`, no `namespace`, no parameter properties. Set `"erasableSyntaxOnly": true` and `"verbatimModuleSyntax": true`.
  - Imports must use the `.ts` extension, with `"allowImportingTsExtensions": true` (`noEmit` is already on).
- **B. Keep Node 20 and add a build step** (for example `tsc` emitting to `dist/`). This affects `npm start`, the Dockerfile and `bin` entries, and the MCP stdio launcher (`server/mcp-stdio.js`).

Recommendation: A, once Node 20 is out of support (its end of life was April 2026). Steps for A:
1. Update `engines` and the CI Node version.
2. Rename files one module at a time, starting with leaf modules such as `server/types.js`, `shared/`, `model.js` and `export.js`, and turn the JSDoc into TypeScript syntax.
3. For the UI, Vite and Svelte already support `.ts` and `<script lang="ts">`. Convert components gradually; `svelte-check` keeps working.
4. Update `tsconfig.json` `include` globs, `test/lint.mjs` (which counts JS modules), and the eslint config.

## 6. Small follow-ups

- `svelte-check` prints in machine format when not run in a terminal (as in CI). Consider adding `--output human` to the `typecheck:ui` script if CI logs are hard to read.
- Add a short note on writing JSDoc types (where shared types live, the `setupX(deps)` pattern, and casting DOM lookups) to `README.md` or a `CONTRIBUTING.md`.
