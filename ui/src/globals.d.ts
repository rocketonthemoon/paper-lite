// Globals the editor defines at startup, typed for `npm run typecheck:ui` (svelte-check).
interface Window {
  // The bridge between the editor engine (src/editor) and the Svelte components, set up by sync.ts.
  weft: ReturnType<typeof import("./editor/sync.ts").weftBridge>;
}
