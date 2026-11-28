// Globals the editor defines at startup, typed for `npm run typecheck:ui` (svelte-check).
interface Window {
  // The bridge between the editor engine (src/editor) and the Svelte components, set up by sync.js.
  weft: ReturnType<typeof import("./editor/sync.js").weftBridge>;
  // shared/root-css.js, loaded as a classic script before the editor.
  WeftRootCss: typeof WeftRootCss;
}
