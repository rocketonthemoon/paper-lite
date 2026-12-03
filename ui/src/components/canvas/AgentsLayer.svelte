<script lang="ts">
  // Where MCP agents are working: dashed outlines around layers being edited, Paper-style shimmer overlays on empty
  // artboards being scaffolded, a centered ghost planning card on blank pages, and live agent cursors.
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let a: import("../../editor/render.ts").Overlay["agents"] = $state.raw({ boxes: [], cursors: [], shimmers: [], ghost: null });
  weft.events.addEventListener("overlay", () => { a = weft.overlay.agents; flushSync(); });
</script>

{#each a.boxes as b, i (i)}
  <div class="agent-box" style:left="{b.x}px" style:top="{b.y}px" style:width="{b.w}px" style:height="{b.h}px" style:border-color={b.color}></div>
{/each}
{#each a.shimmers as s (s.id)}
  <div class="agent-shimmer" class:compact={s.compact} data-shimmer-id={s.id} style:left="{s.x}px" style:top="{s.y}px" style:width="{s.w}px" style:height="{s.h}px" style:--shimmer-accent={s.color}>
    <div class="agent-shimmer-pill">
      <i style:background={s.color}></i>
      <strong>{s.name}</strong>
      <span>{s.phase}</span>
    </div>
    {#if !s.compact}
      <div class="agent-shimmer-body">
        <div class="agent-skel-nav">
          <span class="agent-skel-bar" style="width: 96px;"></span>
          <span class="agent-skel-bar" style="width: 68px; height: 22px;"></span>
        </div>
        <div class="agent-skel-hero">
          <span class="agent-skel-bar" style="width: 62%; height: 18px;"></span>
          <span class="agent-skel-bar" style="width: 84%;"></span>
        </div>
        <div class="agent-skel-grid">
          <span class="agent-skel-card"></span>
          <span class="agent-skel-card"></span>
          <span class="agent-skel-card"></span>
        </div>
      </div>
    {/if}
  </div>
{/each}
{#if a.ghost}
  <div class="agent-ghost" style:--ghost-accent={a.ghost.color}>
    <div class="agent-ghost-pill">
      <i style:background={a.ghost.color}></i>
      <strong>{a.ghost.name}</strong>
      <span>{a.ghost.phase}</span>
    </div>
    <strong class="agent-ghost-title">Designing on the canvas…</strong>
    <span class="agent-ghost-sub">The first frame will appear here as soon as layout begins.</span>
    <div class="agent-ghost-bars">
      <span class="agent-skel-bar" style="width: 78%;"></span>
      <span class="agent-skel-bar" style="width: 54%;"></span>
    </div>
  </div>
{/if}
{#each a.cursors as c, i (i)}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="agent-cursor" class:look={c.look} class:flip-x={c.flipX} class:flip-y={c.flipY} data-agent-node={c.nodeId} onclick={() => weft.focusAgentNode(c.nodeId)} style:left="{c.x}px" style:top="{c.y}px"><svg width="36" height="36" viewBox="0 0 28 28" fill="none"><path d="M4 3l19 8.4-8.2 2.4-3.3 8z" fill={c.look ? "#ffffff" : c.color} stroke={c.look ? c.color : "#ffffff"} stroke-width="2" stroke-linejoin="round" /></svg><div class="agent-cursor-tag" style:border-color={c.look ? c.color : undefined} style:color={c.look ? c.color : undefined} style:background={c.look ? undefined : c.color}><strong>{c.name}</strong>{#if c.sub}<span>{c.sub}</span>{/if}</div></div>
{/each}
