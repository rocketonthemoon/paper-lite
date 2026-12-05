<script lang="ts">
  // Right panel → Comments: this page's threads, open or resolved. Rows come from the editor engine (src/editor)
  // (weft.commentRows()); the pins and thread popover on the canvas are comments/*.svelte.
  import { flushSync } from "svelte";
  import { weft, api } from "../lib/bridge.svelte.ts";

  let rows: ReturnType<typeof weft["commentRows"]> = $state.raw([]);
  let filter = $state("open");
  let showResolvedPins = $state(weft.showResolvedPins);
  // Update the DOM right away, like the old panels did, so editor code reading it afterwards sees the new rows.
  weft.events.addEventListener("comments", () => { rows = weft.commentRows(); flushSync(); });

  const openRows = $derived(rows.filter((r) => r.status !== "resolved"));
  const resolvedRows = $derived(rows.filter((r) => r.status === "resolved"));
  const shown = $derived(filter === "resolved" ? resolvedRows : openRows);

  function restoreOrphan(e: MouseEvent) {
    e.stopPropagation();
    api("POST", "/api/undo");
  }
</script>

<div class="cmts-filter" role="tablist" aria-label="Comment threads">
  <button type="button" role="tab" data-cf="open" aria-selected={filter === "open"} class:on={filter === "open"} onclick={() => (filter = "open")}>Open<span class="cmts-n">{openRows.length}</span></button>
  <button type="button" role="tab" data-cf="resolved" aria-selected={filter === "resolved"} class:on={filter === "resolved"} onclick={() => (filter = "resolved")}>Resolved<span class="cmts-n">{resolvedRows.length}</span></button>
</div>
<div class="cmts-list">
  {#each shown as r (r.id)}
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="cmt-row {r.statusKind}" class:orphaned={r.orphan} style={r.reply?.agent && r.reply.color ? `--who:${r.reply.color}` : undefined} data-open-cmt={r.id} onclick={() => weft.openCommentThread(r.id)}>
      <div class="cmt-row-top">
        <span class="cmt-pin sm {r.orphan ? 'orphaned' : r.status}" title={r.statusText}>{#if r.pin == null}<svg width="8" height="8" viewBox="0 0 12 12" fill="none"><path d="M2.5 6.2l2.3 2.3 4.7-5" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" /></svg>{:else}{r.pin}{/if}</span>
        <strong class="cmt-layer" class:del={r.orphan}>{r.layerTitle}</strong>
        {#if r.orphan}
          <span class="cmt-del" title={r.removedText}>Deleted</span><button type="button" class="cmt-restore" data-restore-orphan="1" onclick={restoreOrphan}>Restore</button>
        {:else if r.working}
          <span class="cmt-working" style={`--who:${r.working.color}`} title={`${r.working.name} is working on it`}><span class="cmt-working-dot"></span>{r.working.name}</span>
        {:else}
          <span class="cmt-at">{r.reply?.at || r.noteAt}</span>
        {/if}
      </div>
      <p class="cmt-row-prev">{r.note}</p>
      {#if r.reply}
        <p class="cmt-msg reply" class:agent={r.reply.agent}><span class="cmt-reply-who">{r.reply.author}</span> <span class="cmt-reply">{r.reply.text}</span></p>
      {/if}
    </div>
  {:else}
    <p class="cmts-empty">{#if filter === "resolved"}No resolved comments{:else}No comments. Press <kbd>C</kbd> to add one.{/if}</p>
  {/each}
</div>
<div class="cmts-foot">
  <label class="cmt-check"><input type="checkbox" id="show-resolved-pins" bind:checked={showResolvedPins} onchange={() => (weft.showResolvedPins = showResolvedPins)}><span class="cmt-check-box" aria-hidden="true"><svg width="10" height="10" viewBox="0 0 12 12" fill="none"><path d="M2.5 6.2l2.3 2.3 4.7-5" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" /></svg></span><span>Show resolved pins</span></label>
</div>
