<script lang="ts">
  // Quick actions above the selection. The editor engine (src/editor) shows, hides and places the bar (#ctx-bar);
  // this renders what is in it for single or multi selection and runs its buttons (weft.ctxAction).
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let c = $state.raw({
    name: "",
    preview: false,
    canFlex: true,
    isFlex: false,
    multiCount: 0,
    canAlign: false,
    canDistribute: false,
    canTidy: false,
    canWrapFlex: false,
  });
  weft.events.addEventListener("overlay", () => { if (weft.overlay.ctx) { c = weft.overlay.ctx; flushSync(); } });

  const alignIcons = [
    ["align-left", "Align left", "M2.5 2.5v11", [4.5, 4, 8, 3], [4.5, 9, 5, 3]],
    ["align-center", "Align center horizontally", "M8 2.5v11", [3.5, 4, 9, 3], [5, 9, 6, 3]],
    ["align-right", "Align right", "M13.5 2.5v11", [3.5, 4, 8, 3], [6.5, 9, 5, 3]],
    ["align-top", "Align top", "M2.5 2.5h11", [4, 4.5, 3, 8], [9, 4.5, 3, 5]],
    ["align-middle", "Align middle vertically", "M2.5 8h11", [4, 3.5, 3, 9], [9, 5, 3, 6]],
    ["align-bottom", "Align bottom", "M2.5 13.5h11", [4, 3.5, 3, 8], [9, 6.5, 3, 5]],
  ] as const;
</script>

<span class="ctx-name" id="ctx-name">{c.name}</span>
<span class="ctx-sep"></span>
{#if c.multiCount >= 2}
  {#each alignIcons as [act, title, bar, r1, r2] (act)}
    <button type="button" class="ctx-ic" data-ctx={act} disabled={!c.canAlign} {title} aria-label={title} onclick={() => weft.ctxAction(act)}>
      <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <path d={bar} stroke="currentColor" stroke-width="1.4" stroke-linecap="round" />
        <rect x={r1[0]} y={r1[1]} width={r1[2]} height={r1[3]} rx="0.8" fill="currentColor" />
        <rect x={r2[0]} y={r2[1]} width={r2[2]} height={r2[3]} rx="0.8" fill="currentColor" opacity="0.65" />
      </svg>
    </button>
  {/each}
  <span class="ctx-sep"></span>
  <button type="button" class="ctx-ic" data-ctx="distribute-h" disabled={!c.canDistribute} title="Distribute horizontally" aria-label="Distribute horizontally" onclick={() => weft.ctxAction("distribute-h")}>
    <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <path d="M2.5 2.5v11M13.5 2.5v11" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
      <rect x="6.5" y="4" width="3" height="8" rx="0.8" fill="currentColor" />
    </svg>
  </button>
  <button type="button" class="ctx-ic" data-ctx="distribute-v" disabled={!c.canDistribute} title="Distribute vertically" aria-label="Distribute vertically" onclick={() => weft.ctxAction("distribute-v")}>
    <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <path d="M2.5 2.5h11M2.5 13.5h11" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
      <rect x="4" y="6.5" width="8" height="3" rx="0.8" fill="currentColor" />
    </svg>
  </button>
  <button type="button" data-ctx="tidy" disabled={!c.canTidy} title="Tidy up spacing evenly" onclick={() => weft.ctxAction("tidy")}>Tidy</button>
  <button type="button" data-ctx="wrap-flex" hidden={!c.canWrapFlex} title="Convert selection to Flex container" onclick={() => weft.ctxAction("wrap-flex")}><svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M8 3v10M3 8h10" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /></svg><span>Flex</span></button>
  <span class="ctx-sep"></span>
  <button type="button" data-ctx="duplicate" onclick={() => weft.ctxAction("duplicate")}>Duplicate</button>
{:else}
  <button type="button" class="primary-act" data-ctx="copy" onclick={() => weft.ctxAction("copy")}>Copy HTML</button>
  <button type="button" data-ctx="preview" onclick={() => weft.ctxAction("preview")} id="ctx-preview" title="Preview this screen in a new tab (P)" aria-label="Preview" hidden={!c.preview}><svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M9.5 2.5h4v4M13.5 2.5L7.5 8.5M12 9.5V13a.5.5 0 01-.5.5H3a.5.5 0 01-.5-.5V4.5A.5.5 0 013 4h3.5" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" /></svg><span>Preview</span></button>
  <button type="button" data-ctx="duplicate" onclick={() => weft.ctxAction("duplicate")}>Duplicate</button>
  <button type="button" data-ctx="flex" onclick={() => weft.ctxAction("flex")} id="ctx-flex" hidden={!c.canFlex}>{#if c.isFlex}<svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M3.5 8h9" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" /></svg>{:else}<svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M8 3v10M3 8h10" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /></svg>{/if}<span>Flex</span></button>
  <button type="button" data-ctx="comment" onclick={() => weft.ctxAction("comment")} title="Comment (C)" aria-label="Comment"><svg width="12" height="12" viewBox="0 0 16 16" fill="none" aria-hidden="true"><path d="M3 3.5h10a1 1 0 011 1v6a1 1 0 01-1 1H7l-3 2.5V11.5H3a1 1 0 01-1-1v-6a1 1 0 011-1z" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" /></svg><span>Comment</span></button>
{/if}
