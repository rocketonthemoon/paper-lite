<script lang="ts">
  // A project card's menu on the dashboard (#dash-menu). The editor engine (src/editor) opens it for a card and places
  // it; the items run weft.dashMenuAction on that card's project.
  import { weft } from "../../lib/bridge.svelte.ts";
</script>

<button data-dact="open" onclick={() => weft.dashMenuAction("open")} class="dash-open-item">Open</button>
<button data-dact="rename" onclick={() => weft.dashMenuAction("rename")}>Rename…</button>
<button data-dact="duplicate" onclick={() => weft.dashMenuAction("duplicate")}>Duplicate</button>
<button data-dact="export-zip" onclick={() => weft.dashMenuAction("export-zip")}><span class="pn">Export .zip</span><span class="meta">HTML · JSX</span></button>
<div class="sep"></div>
<button data-dact="delete" onclick={() => weft.dashMenuAction("delete")} class="danger">Delete…</button>
