# fix/weft-mcp-diagnostics — plan

## Context

Five pain points with the weft MCP, surfaced while building with it. They make the tools unreliable in ways that are easy to miss: a stylesheet silently looks different on the canvas than in the browser, a screenshot tool returns the wrong thing instead of erroring, and `audit_artboard`'s overflow check flags every ellipsis so the `ok: true` signal never fires. They were filed together because they all sit in the MCP/diagnostics surface — `shared/root-css.ts`, `server/design-system.ts`, `server/audit.ts`, `server/renderer.ts`, and `server/mcp-tools.ts`.

## Approach

Five small, surgical changes — one per issue. No API breakage; the only behaviour change visible to agents is that the cascade and the audit now match what a browser does.

## 1. Cascade order: match the browser

**Problem.** `shared/root-css.ts` `sortWidthMedia()` reorders width-only `@media` rules widest-first for `max-width` (so a 640px rule beats a 1023px rule). The CSS cascade is "later wins"; weft's sort silently inverts that, so a normal desktop-first stylesheet (mobile rule written last) doesn't apply on mobile. The existing warning only fires when two rules set *different* values, so identical-value rules break silently with no signal at all.

**Fix.** Flip the sort so it matches the cascade, not fights it:
- `max-width`: narrowest-first (the later, narrower rule wins on phones, as it does in a browser).
- `min-width`: widest-first (the later, wider rule wins on large screens).
- `widthMediaConflicts` in `server/design-system.ts` stays, but rewrites the messages so "the rule that applies" is the one the cascade would actually pick. The warnings it produces must agree with the new sort.

**Files.** `shared/root-css.ts` (`sortWidthMedia`, `flatCss` callers unchanged), `server/design-system.ts` (`widthMediaConflicts` message strings).

## 2. Stale, repetitive warnings in `update_root_css`

**Problem.** Every `update_root_css` call re-emits all 9 width-conflict warnings for the project, including ones fixed long ago and ones where both rules set the same value.

**Fix.** In `server/design-system.ts` `updateRootCss()` (around line 265), compute conflicts for `before` and `next`, and emit only:
- conflicts that exist in `next` but not in `before` (genuinely new), AND
- conflicts where the two rules in `next` resolve to *different* computed values for the same property (skip when the values match — that case is benign and was the source of 5 of the 9 noisy warnings).

The `widthMediaConflicts` helper itself stays as the source of one conflict; the new logic diffs before/after.

**Files.** `server/design-system.ts` (`updateRootCss`).

## 3. `audit_artboard` flags every ellipsis as overflow

**Problem.** `server/audit.ts` `buildDomAuditScript()` checks `el.scrollWidth > el.clientWidth + 1/2`. An element with `overflow-x: hidden` + `text-overflow: ellipsis` has scrollWidth > clientWidth by design — truncation is intentional, not a bug. Result: `ok: true` never fires on projects that truncate text.

**Fix.** In the overflow block (lines 135–149), skip the `horizOverflow` / `clippedX` check when `cs.overflowX === "hidden"` (or `clip`) **and** `cs.textOverflow === "ellipsis"` (or `text-overflow` contains `ellipsis`). Keep the `clippedY` check as-is (vertical clipping with ellipsis is unusual and worth flagging).

**Files.** `server/audit.ts` (`buildDomAuditScript`).

## 4. Clearing a property inside the `css` text parameter

**Problem.** The GUIDE documents `null` only for the `vars` / `classes` object parameters. Users naturally try `font-size: null;` inside the `css` text — and the parser silently accepts it, producing `fontSize: "null"`, which is invalid CSS and silently never applies. That's the bug, not a missing feature: it looks like it works.

**Fix.** Two parts:
- `shared/root-css.ts` `parseBlock()`: when the value of a declaration is literally `null` (case-insensitive, with optional whitespace), throw a clear 400 explaining how to remove the property instead — link to the structured params (`classes: { name: { fontSize: null } }` removes it from a class block; deleting the declaration removes it from a nested `@media`).
- `server/mcp-tools.ts` GUIDE (`## Root CSS` section): add one sentence — `null` is not a CSS value, use the `vars` / `classes` object form to remove a property, or delete the declaration from the text.

**Files.** `shared/root-css.ts` (`parseBlock` value handling), `server/mcp-tools.ts` (GUIDE text).

## 5. `get_screenshot` with a wrong nodeId silently screenshots something else

**Problem.** The renderer (`server/renderer.ts`) selects `[data-layer="${nodeId}"], .layer-${nodeId}` on the loaded artboard's DOM. When a nodeId belongs to a *different* artboard, the query can still hit something — a tiny label, a sibling element with a colliding class — and the screenshot succeeds. The user can't tell it was the wrong thing.

**Fix.** Validate the nodeId is actually a descendant of the artboard the renderer is about to load, *before* loading. In `server/mcp-tools.ts` `get_screenshot`:
- After `ctx.artboardOf(id)`, walk up `id`'s parent chain and assert the loaded artboard is an ancestor. If not, throw `Node "<id>" isn't on artboard "<ab>" (it's on "<its real artboard>")`.
- The same check already exists implicitly via `ctx.getNode(id)` (throws on missing), but it doesn't catch wrong-artboard ids.

**Files.** `server/mcp-tools.ts` (`get_screenshot` body), no change to `renderer.ts` itself — fail fast before the renderer is touched.

## Out of scope

- The `verify-fixes-marker` class the user mentioned could not be located in the repo, branches, or git history (searched across 300 commits and every file type). The user chose to drop this item from the branch.

## Verification

Per-item tests, all runnable with `npm test` (which already builds the UI):

1. **Cascade.** `test/unit.test.ts`: add a case feeding `mergeRootCss` two `.x { @media (max-width: 1023px) { font-size: 14px } @media (max-width: 640px) { font-size: 16px } }` rules in that source order, assert the resulting `out.rules[0].media` is the narrower (640px) one — i.e. the cascade order, not the current inverted sort. Update `test/tools-coverage.test.ts` case at line ~609 to assert the narrower rule is listed first.

2. **Warnings.** `test/mcp-edge-cases.test.ts` (new `await t.test` block): add a class with two identical-value width rules, call `update_root_css` to add it, assert `warnings` does not include that pair. Add a second call that changes one rule's value, assert a new warning *does* appear. Add a third call that re-edits a different rule, assert the original warning still does not re-fire.

3. **Ellipsis.** `test/unit.test.ts`: assert `buildDomAuditScript` returns an `overflows` array that excludes elements whose computed `text-overflow` is `ellipsis` while `overflow-x` is `hidden` — feed it a stub via the in-script portion, or build a small jsdom-style harness. (If jsdom is too heavy, add a render-based test in `test/server-mcp.test.ts` that creates an artboard with a truncated text layer and asserts `audit_artboard` reports `ok: true`.)

4. **`font-size: null`.** `test/tools-coverage.test.ts`: `fails(B, "update_root_css", { css: ".card { font-size: null; }" }, /null isn't a CSS value/)`.

5. **Wrong-artboard nodeId.** `test/server-mcp.test.ts` (or a new `test/mcp-screenshot.test.ts`): create two artboards, take `get_screenshot({ nodeId: <section-in-other-artboard> })`, assert the call rejects with an error that mentions both artboards.

End-to-end: `npm test` green; `npm run typecheck` green; `npm run lint` green.

## Critical files

- `shared/root-css.ts` — cascade sort + null-value rejection
- `server/design-system.ts` — diff'd warnings, conflict message text
- `server/audit.ts` — ellipsis skip
- `server/mcp-tools.ts` — GUIDE text, screenshot validation

No new dependencies, no public API changes.
