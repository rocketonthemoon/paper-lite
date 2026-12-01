<script lang="ts">
  // Top bar breadcrumb: the page, then the artboard of the selection (or the first artboard).
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let c = $state.raw({ page: "Page 1", artboard: "", badge: "", snapped: false });
  weft.events.addEventListener("overlay", () => { c = weft.overlay.crumbs; flushSync(); });
</script>

<span class="pg" id="crumb-page">{c.page}</span><span class="sep">/</span><span class="cur" id="crumb-ab">{c.artboard}</span>{#if c.badge}<span class="crumb-badge" class:snapped={c.snapped} id="crumb-badge">{c.badge}</span>{/if}
