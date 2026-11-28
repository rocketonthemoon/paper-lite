---
title: "The whole codebase is TypeScript that Node 22.18+ runs directly, tests typed looser than the app"
author: Salam
date: 2026-11-28
branch: refactor/ts-migration-steps-1-4
cost: { minutes: 25, tokens: 220688 }
id: l-4b9f5ded
scope: repo
status: active
replaces: l-e9a99d0d
src: agent
touches:
  - eslint.config.mjs
  - CONTRIBUTING.md
  - tsconfig.json
  - ui/tsconfig.json
---

## Decided
- Everything is .ts with no build step (Node >= 22.18 strips types, Vite for the editor). The user accepted breaking Node 20 and MCP stdio configs, which now point at server/mcp-stdio.ts.
- Tests are strict except noImplicitAny: they were never type-checked as JS, and their CDP/API helpers return dynamic JSON. test/globals.d.ts makes Response.json() Promise<any> in tests only, because Node's fetch types it Promise<unknown>.

## Tried and ruled out
- TypeScript's "infer from usage" codefix on the tests: it imported WebSocket from undici-types, added odd structural types, and raised the error count.
- strictNullChecks off for tests: removed only 45 of ~200 errors, so it stayed on.
- `node --check` on .ts in lint: it fails on valid TS depending on Node version and module detection; lint only --checks the remaining .mjs.

## Watch out
- tsc reports no type errors while any syntax error exists (a misplaced import above a shebang showed "2 errors" hiding 1,400).
- With noImplicitAny off, `let x = null` is typed null and `[]` is never[]; annotate them (server/fonts.ts broke this way under the test config).

In the code:
- tsconfig.json, test/tsconfig.json, test/globals.d.ts, ui/tsconfig.json; eslint.config.mjs (only JS file left); test/lint.ts
- ui/src/editor/inspector.ts exports InspectorModel / MultiModel / SingleModel for the inspector panels
