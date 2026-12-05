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

  type Row = (typeof rows)[number];
  // Under the thread: when you wrote it (the reply carries its own time), how long the thread is, linked changes.
  const metaLine = (r: Row) => [
    r.reply ? "" : r.noteAt,
    r.more ? `${r.more + 2} messages` : "",
    r.linkedCount ? `${r.linkedCount} ${r.linkedCount === 1 ? "change" : "changes"}` : "",
  ].filter(Boolean).join(" · ");

  function restoreOrphan(e: MouseEvent) {
    e.stopPropagation();
    api("POST", "/api/undo");
  }
</script>

<div class="cmts-filter">
  <div class="cmts-tabs" role="tablist" aria-label="Comment threads">
    <button type="button" role="tab" data-cf="open" aria-selected={filter === "open"} class:on={filter === "open"} onclick={() => (filter = "open")}>Open<span class="cmts-n">{openRows.length}</span></button>
    <button type="button" role="tab" data-cf="resolved" aria-selected={filter === "resolved"} class:on={filter === "resolved"} onclick={() => (filter = "resolved")}>Resolved<span class="cmts-n">{resolvedRows.length}</span></button>
  </div>
  <span class="cmts-scope">This page</span>
</div>
<div class="cmts-list">
  {#each shown as r (r.id)}
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="cmt-row {r.statusKind}" class:replied={r.status === "replied"} class:orphaned={r.orphan} style={r.reply?.agent && r.reply.color ? `--who:${r.reply.color}` : undefined} data-open-cmt={r.id} onclick={() => weft.openCommentThread(r.id)}>
      <div class="cmt-row-top">
        <span class="cmt-pin sm {r.orphan ? 'orphaned' : r.status}">{#if r.pin == null}<svg width="9" height="9" viewBox="0 0 12 12" fill="none"><path d="M2.5 6.2l2.3 2.3 4.7-5" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg>{:else}{r.pin}{/if}</span>
        <strong class="cmt-layer" class:del={r.orphan}>{r.layerTitle}</strong>
        {#if r.orphan}<span class="cmt-warn-pill">Layer deleted</span>{:else}<span class="cmt-st {r.statusKind}">{r.statusText}</span>{/if}
      </div>
      <div class="cmt-body">
        <p class="cmt-row-prev">{r.note}</p>
        {#if r.reply}
          <div class="cmt-msg reply" class:agent={r.reply.agent}>
            <div class="cmt-reply-h">
              <span class="cmt-av" class:agent={r.reply.agent} aria-hidden="true">{#if r.reply.agent}{r.reply.author.trim().charAt(0).toUpperCase()}{:else}<svg width="9" height="9" viewBox="0 0 16 16" fill="none"><circle cx="8" cy="5.5" r="2.75" stroke="currentColor" stroke-width="1.7" /><path d="M3 13.5c.6-2.4 2.6-3.75 5-3.75s4.4 1.35 5 3.75" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" /></svg>{/if}</span>
              <span class="cmt-reply-who">{r.reply.author}</span><span class="cmt-reply-at">{r.reply.at}</span>
            </div>
            <p class="cmt-reply">{r.reply.text}</p>
          </div>
        {/if}
        {#if r.orphan}
          <div class="cmt-row-meta"><span>{r.removedText}</span><button type="button" class="link-toggle" data-restore-orphan="1" onclick={restoreOrphan}>Restore</button></div>
        {:else if metaLine(r) || r.working}
          <div class="cmt-row-meta">
            <span class="cmt-meta-l">{metaLine(r)}</span>
            {#if r.working}<span class="cmt-working" style={`--who:${r.working.color}`}><span class="cmt-working-dot"></span>{r.working.name} is working on it</span>{/if}
          </div>
        {/if}
      </div>
    </div>
  {:else}
    <div class="cmts-empty">
      <span class="cmts-empty-ic" aria-hidden="true"><svg width="18" height="18" viewBox="0 0 16 16" fill="none"><path d="M3 3.5h10a1 1 0 011 1v6a1 1 0 01-1 1H7l-3 2.5V11.5H3a1 1 0 01-1-1v-6a1 1 0 011-1z" stroke="currentColor" stroke-width="1.3" stroke-linejoin="round" /></svg></span>
      {#if filter === "resolved"}<strong>No resolved comments</strong><span>Threads you resolve show up here.</span>
      {:else}<strong>No open comments</strong><span>Press <kbd>C</kbd> and click any layer to leave a note for your agent.</span>{/if}
    </div>
  {/each}
</div>
<div class="cmts-foot">
  <label class="cmt-check"><input type="checkbox" id="show-resolved-pins" bind:checked={showResolvedPins} onchange={() => (weft.showResolvedPins = showResolvedPins)}><span class="cmt-check-box" aria-hidden="true"><svg width="10" height="10" viewBox="0 0 12 12" fill="none"><path d="M2.5 6.2l2.3 2.3 4.7-5" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" /></svg></span><span>Show resolved pins</span></label>
  <span class="cmts-mcp" title="Agents use get_comments and reply_to_comment. Only you resolve threads."><span class="cmts-mcp-dot"></span>Agents can reply</span>
</div>
