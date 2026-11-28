# TypeScript migration: what's left

The code is still JavaScript with JSDoc types and no build step. `npm run typecheck` runs in CI and checks two things:

| Part | Checked by | Mode | Status |
| --- | --- | --- | --- |
| Server, shared code, scripts, test helpers | `tsc -p .` (`tsconfig.json`) | `strict` | 0 errors |
| Editor UI (`ui/src`: engine and Svelte components) | `svelte-check` (`ui/tsconfig.json`) | `strict`, except `noImplicitAny: false` | 0 errors |

Shared types are in `server/types.js`. The editor's globals are declared in `ui/src/globals.d.ts`.

Do the steps below in order. Each one should end with `npm run typecheck`, `npm run lint`, `npm test`, `npm run build` and the browser checks all passing.

---

## 1. Turn on `noImplicitAny` for the editor UI

`ui/tsconfig.json` has `"noImplicitAny": false`, so function parameters without a type are treated as `any`. Turning it on gives **379 errors in 39 files**. Nearly all of them are missing types on function parameters. The biggest files:

| File | Errors |
| --- | --- |
| `ui/src/editor/render.js` | 53 |
| `ui/src/editor/sync.js` | 42 |
| `ui/src/editor/inspector.js` | 33 |
| `ui/src/editor/drag.js` | 22 |
| `ui/src/components/LayersPanel.svelte` | 21 |
| `ui/src/editor/selection.js` | 19 |
| `ui/src/editor/pointer.js` | 17 |
| `ui/src/editor/dashboard.js` | 16 |

How to do it:
- Go one file at a time and add `/** @param {...} */` to each function.
  - Event handlers take `PointerEvent`, `KeyboardEvent`, `DragEvent` and so on.
  - Layer ids are `string`.
  - Layers are `import("../../../server/types.js").Layer`.
- For Svelte template callbacks (`onclick={(e) => …}`), type `e` inline only where the code reads properties from it.
- Remove `"noImplicitAny": false` (and the comment above it) from `ui/tsconfig.json` once the count reaches 0.
- To count the remaining errors, copy `ui/tsconfig.json` to a probe file with the setting flipped and run `npx svelte-check --tsconfig <probe>`. Delete the probe afterwards.

## 2. Replace the remaining loose types

About 45 places in `server/` and `ui/src/editor/` still use `{any}` or `Record<string, any>`. The ones worth fixing:

- **`WeftRootCss` on the server.** `server/model.js` reads it as `any` and adds a type to each function it re-exports by hand. The UI now gets the real types, because `shared/root-css.js` exposes its API as a top-level `const WeftRootCss`. Do the same for the server:
  - give `shared/root-css.js` a real `export`, or
  - add a `shared/root-css.d.ts` generated from it.

  Then delete the hand-written re-export types in `model.js`.
- **History view in the editor.** `hist` in `ui/src/editor/sync.js` types its entries and checkpoints as `Record<string, any>[]`. Type them from what `GET /api/history` actually returns. The server builds these from `HistoryEntry` and `Checkpoint`, so share a typedef.
- **`Layer` index signature.** `Layer` in `server/types.js` ends with `[field: string]: any`, so a misspelt field still type-checks. Find which extra fields are really used, list them, and remove the index signature. `LayerSpec` and `ActivitySession` have the same problem.
- **`ProjectRow` and `FontEntry`** in `ui/src/editor/state.js` also have `[field: string]: any`. Replace them with the real fields (`ProjectMeta` in `server/types.js` covers most of a project row).

## 3. Check the editor's two assumptions

The editor type-checks on two assumptions that are currently true but not enforced by types:

- **`$()`, `$input()` and the mount points in `main.js` never return null.** They only look up ids that are in `ui/index.html`, and `test/lint.mjs` checks those ids exist. If a lookup is ever added for an element created at runtime, use `document.querySelector` and handle null instead.
- **`ed.S` is typed as never null.** It is null only until the first project state arrives, and code that can run before then checks `if (!ed.S)`. A stricter option would be to type it `Doc | null` and add the checks the compiler asks for. That's roughly 100 places, so only worth doing if bugs show up there.

## 4. Split `server/index.js` further

`server/index.js` is still about 2,700 lines, with about 177 routes and functions. Five modules have already been moved out (`export.js`, `comments.js`, `presence.js`, `design-system.js`, `preview.js`). Each uses the same pattern: `setupX(deps)`, with getters for state, and wrappers for functions declared later in `index.js` to avoid TDZ errors.

Next candidates:
- **History and undo/redo:** `history`, `closedHistories`, jump, selective revert.
- **Project and workspace management:** create, open, rename, duplicate, delete, `workspace.json`.
- **Activity sessions and checkpoints routes.**
- **HTTP route registration:** a `routes/` folder grouped by area, leaving `index.js` for startup, state and wiring.

For each split, keep the export and preview output byte-for-byte identical. Compare it before and after, and stop the server with `kill -TERM`, not `-KILL`: SIGKILL loses writes that haven't been saved to disk yet.

## 5. Move to real `.ts` files (later)

Only after steps 1–3 are done. `package.json` has `"engines": { "node": ">=20" }`, and Node 20 can't run `.ts` files directly. The options:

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
