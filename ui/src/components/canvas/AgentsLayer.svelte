<script lang="ts">
  // Paper-style live MCP generation indicators: glowing perimeter rings around active artboards
  // and zoom-scaled animated 2×16 dot-matrix strips floating above them, keeping the artboard surface clean.
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let a: import("../../editor/render.ts").Overlay["agents"] = $state.raw({
    boxes: [],
    cursors: [],
    shimmers: [],
    ghost: null,
    dots: [],
    abRings: [],
  });
  weft.events.addEventListener("overlay", () => { a = weft.overlay.agents; flushSync(); });

  // Deterministic wave timing for 2×16 floating dot-matrix strip (Paper-style staggered twinkle).
  const STRIP_DOTS = Array.from({ length: 32 }, (_, i) => {
    const col = i % 16;
    const row = Math.floor(i / 16);
    const wave = (col * 0.11 + row * 0.37 + ((col * 7 + row * 3) % 5) * 0.19) % 1.4;
    const dur = 1.25 + ((col * 3 + row * 5) % 4) * 0.18;
    return { i, delay: -Number(wave.toFixed(2)), dur: Number(dur.toFixed(2)) };
  });
</script>

{#each a.abRings as r (r.id)}
  <div class="agent-ab-ring" style:left="{r.x}px" style:top="{r.y}px" style:width="{r.w}px" style:height="{r.h}px" style:--ab-ring-color={r.color} aria-hidden="true"></div>
{/each}
{#each a.dots as d (d.id)}
  <div class="agent-dots" style:left="{d.x}px" style:top="{d.y}px" style:transform="scale({d.scale})" style:--dots-color={d.color} aria-hidden="true">
    {#each STRIP_DOTS as dot (dot.i)}
      <i style:--dot-delay="{dot.delay}s" style:--dot-dur="{dot.dur}s"></i>
    {/each}
  </div>
{/each}
