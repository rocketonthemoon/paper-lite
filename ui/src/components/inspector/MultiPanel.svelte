<script lang="ts">
  // Inspector while several layers are selected: what is selected, align / distribute / tidy tools, and smart guides toggle.
  import type { MultiModel } from "../../editor/inspector.ts";
  let { m }: { m: MultiModel } = $props();
  const shown = $derived(m.multi.names.slice(0, 8));
  const alignOps = [
    ["left", "Align left", "M2.5 2.5v11", [4.5, 4, 8, 3], [4.5, 9, 5, 3]],
    ["center", "Align center horizontally", "M8 2.5v11", [3.5, 4, 9, 3], [5, 9, 6, 3]],
    ["right", "Align right", "M13.5 2.5v11", [3.5, 4, 8, 3], [6.5, 9, 5, 3]],
    ["top", "Align top", "M2.5 2.5h11", [4, 4.5, 3, 8], [9, 4.5, 3, 5]],
    ["middle", "Align middle vertically", "M2.5 8h11", [4, 3.5, 3, 9], [9, 5, 3, 6]],
    ["bottom", "Align bottom", "M2.5 13.5h11", [4, 3.5, 3, 8], [9, 6.5, 3, 5]],
  ] as const;
</script>

<div class="sec">
  <div class="sec-h"><span>{m.multi.count} layers selected</span></div>
  <ul class="multi-names">
    {#each shown as name, i (i)}<li>{name}</li>{/each}
    {#if m.multi.count > shown.length}<li class="more">and {m.multi.count - shown.length} more</li>{/if}
  </ul>
  <div class="btnrow">
    <button type="button" class="btn" data-action="duplicate">Duplicate all</button>
    <button type="button" class="btn danger" data-action="delete">Delete all</button>
  </div>
</div>

<div class="sec">
  <div class="sec-h"><span>Align &amp; distribute</span></div>
  <div class="seg" role="group" aria-label="Align relative to">
    <button type="button" data-action="align-scope" data-scope="selection" class={m.multi.scope === "selection" ? "on" : ""}>Selection</button>
    <button type="button" data-action="align-scope" data-scope="parent" class={m.multi.scope === "parent" ? "on" : ""}>Artboard</button>
  </div>
  <div class="align-row">
    <div class="align-bar" role="group" aria-label="Align selection">
      {#each alignOps as [op, title, bar, r1, r2] (op)}
        <button type="button" class="align-btn" data-action="align-op" data-op={op} disabled={!m.multi.canAlign} {title} aria-label={title}>
          <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
            <path d={bar} stroke="currentColor" stroke-width="1.4" stroke-linecap="round" />
            <rect x={r1[0]} y={r1[1]} width={r1[2]} height={r1[3]} rx="0.8" fill="currentColor" />
            <rect x={r2[0]} y={r2[1]} width={r2[2]} height={r2[3]} rx="0.8" fill="currentColor" opacity="0.65" />
          </svg>
        </button>
      {/each}
    </div>
    <div class="align-bar" style="flex: 0 0 60px" role="group" aria-label="Distribute selection">
      <button type="button" class="align-btn" data-action="align-op" data-op="distribute-h" disabled={!m.multi.canDistribute} title="Distribute horizontally (3+ layers)" aria-label="Distribute horizontally">
        <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path d="M2.5 2.5v11M13.5 2.5v11" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
          <rect x="6.5" y="4" width="3" height="8" rx="0.8" fill="currentColor" />
        </svg>
      </button>
      <button type="button" class="align-btn" data-action="align-op" data-op="distribute-v" disabled={!m.multi.canDistribute} title="Distribute vertically (3+ layers)" aria-label="Distribute vertically">
        <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path d="M2.5 2.5h11M2.5 13.5h11" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" />
          <rect x="4" y="6.5" width="8" height="3" rx="0.8" fill="currentColor" />
        </svg>
      </button>
    </div>
  </div>
  <div class="btnrow">
    <button type="button" class="btn subtle" data-action="align-op" data-op="tidy" disabled={!m.multi.canTidy} title="Snap spacing into uniform gaps">Tidy up</button>
    <button type="button" class="btn subtle" data-action="wrap-flex" disabled={!m.multi.canWrapFlex} title="Wrap selected sibling layers in a Flex container">+ Flex</button>
  </div>
  <label class="check"><input type="checkbox" data-ui="smart-guides" checked={m.multi.smartGuides}> Smart guides <span>Alt+Shift+G</span></label>
  <p class="hint">
    {#if m.multi.movable}Drag any of them or use the arrow keys (Shift for 10px) to move {m.multi.movable === m.multi.count ? "them" : `the ${m.multi.movable} placed freely`} together.{/if}
    Shift+click a layer to add or remove it; Esc clears.
  </p>
</div>
