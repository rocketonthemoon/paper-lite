# Contributing

## Types

The code is TypeScript with no build step: Node (≥ 22.18) strips the types when it runs the server, scripts and tests,
and Vite does the same for the editor. `npm run typecheck` checks it: `tsc -p .` for the server, shared code and
scripts (`strict`), `tsc -p test` for the tests, and `svelte-check` for the editor UI (`ui/src`, `strict`).
Keep it at 0 errors. See [migration.md](migration.md) for how we got here.

### Only erasable TypeScript

Node removes types without compiling. So, as both tsconfigs enforce:

- No `enum`, `namespace` or constructor parameter properties (`"erasableSyntaxOnly": true`). Use a union of string
  literals or a `const` object instead of an enum.
- Import types with `import type` (`"verbatimModuleSyntax": true`).
- Write the `.ts` extension in relative imports: `import { HttpError } from "./model.ts"`.

### Where shared types live

- **Document and history types** (`Layer`, `Doc`, `Patch`, `HistoryEntry`, `Checkpoint`, `Font`, …) are in
  `server/types.ts`. It has no runtime code. Import them where you need them:

  ```ts
  import type { Doc, Layer } from "./types.ts";
  ```

  The editor imports the same file (`import type { Checkpoint } from "../../../server/types.ts"`), so the server and the
  UI agree on one shape.
- **Editor globals** (`window` additions, untyped libraries) are declared in `ui/src/globals.d.ts`.
- **Types used by one module only** stay in that module as a local `type`.

Don't add open index signatures (`[key: string]: any`) to shared types; list the fields instead.

### The `setupX(deps)` pattern

Large server domains (`history.ts`, `projects.ts`, `comments.ts`, `export.ts`, …) export a `setupX(d)` function
that takes its dependencies as one object and returns its API. Type the object next to the function, so
`server/index.ts` gets an error if it forgets a dependency:

```ts
export type HistoryDeps = {
  getState: () => Doc,
  touch: (ids: string[], verb?: string | null, label?: string | null) => void,
  // …
};

export function setupHistory(d: HistoryDeps) { … }
```

Route modules in `server/routes/` follow the same pattern.

### Casting DOM lookups

`querySelector` returns `Element | null`. In the editor:

- Use `$()` / `$input()` from `ui/src/editor/core.ts` for elements that are always in `ui/index.html`. They cast to
  `HTMLElement` / `HTMLInputElement`, and `npm run lint` (`test/lint.ts`) checks the ids they use exist in
  `ui/index.html`, so the cast is safe.
- For elements that may be missing (layers on the canvas, dynamically created nodes), call `querySelector` and
  handle `null`:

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

### Tests

Tests are TypeScript too (`test/*.test.ts`, run by `node --test`). `test/tsconfig.json` is strict except for
`noImplicitAny`, because API responses and browser (CDP) results are dynamic JSON; `test/globals.d.ts` types
`Response.json()` as `Promise<any>` in tests only. Type new helpers anyway.

## Before you open a PR

```bash
npm run lint
npm run typecheck
npm test
npm run fuzz:undo
```
