---
title: "TypeScript files run natively on Node 22.18+, with no build step"
author: Salam
date: 2026-11-28
branch: refactor/ts-migration-steps-1-4
cost: { minutes: 10, tokens: 77773 }
id: l-e9a99d0d
scope: repo
status: active
src: agent
touches:
  - CONTRIBUTING.md
  - server/types.ts
  - server/mcp-stdio.js
  - scripts/gen-css-properties.mjs
  - package.json
  - tsconfig.json
  - ui/tsconfig.json
  - eslint.config.mjs
  - test/lint.mjs
  - shared/css-properties.ts
---

## Decided
- Took migration option A: require Node >= 22.18 and let Node strip types, instead of option B (keep Node 20 + a tsc build to dist/). Node 20 hit end of life in April 2026, and B would have changed npm start, the Dockerfile CMD and the MCP stdio launch path.
- .ts files may only use erasable syntax (no enum, namespace or parameter properties), use `import type` for types, and are imported with the `.ts` extension from JS and TS alike, including JSDoc `import("./types.ts")`.
- `server/mcp-stdio.js` stays JS: users' MCP client configs point at that exact path, so renaming it would break their setups.

## Tried and ruled out
- Running `node --check` on .ts files in the lint script: on Node 26, a .ts file that Node treats as CommonJS fails with "Missing initializer in const declaration" because its types aren't stripped. Whether it works depends on the Node version and module detection. tsc (erasableSyntaxOnly) and ESLint (typescript-eslint parser) already parse .ts, so lint skips `--check` for them.

## Watch out
- ESLint's `no-undef` is off for .ts (it flags type-only globals such as Record; tsc covers undefined names). Use the `@typescript-eslint/` variants of no-unused-vars and no-redeclare there.
- `scripts/gen-css-properties.mjs` now writes TypeScript (`ReadonlySet<string>` annotation). Keep its template in sync if the output file changes.

In the code:
- package.json engines ">=22.18"; tsconfig.json and ui/tsconfig.json set allowImportingTsExtensions, erasableSyntaxOnly, verbatimModuleSyntax and include **/*.ts
- eslint.config.mjs has a typescript-eslint block for server/, shared/ and ui/src .ts files; test/lint.mjs (isModule, skips --check for .ts)
- server/types.ts (was types.js), shared/css-properties.ts (imported at runtime by server/design-tokens.js)
