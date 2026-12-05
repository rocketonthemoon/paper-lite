<script lang="ts">
  // Right panel → History: checkpoints, the project's git remote, and the labelled undo history.
  // Markup and class names match the panel's CSS in ui/index.html.
  import type { Checkpoint, HistorySummary, RemoteStatus } from "../lib/types.ts";
  import { weft, live, api, toast, clock, stamp, fullStamp } from "../lib/bridge.svelte.ts";
  import Bookmark from "./Bookmark.svelte";
  import GitIcon from "./GitIcon.svelte";


  const hist = $derived(live.history);
  const remote: RemoteStatus = $derived(hist.remote || { connected: false });

  // ---- checkpoints
  let naming = $state(false);
  let cpName = $state("");
  let showAll = $state(false);
  const checkpoints = $derived([...(hist.checkpoints || [])].sort((a, b) => String(b.at).localeCompare(String(a.at))));
  const shownCheckpoints = $derived(showAll ? checkpoints : checkpoints.slice(0, 3));
  const cpMeta = (c: Checkpoint) => `${c.auto ? (c.kind === "agent-start" ? "Auto · agent run" : "Auto") : "Saved"} · ${stamp(c.at)}`;
  const cpTitle = (c: Checkpoint) => `${c.name}${c.layerCount != null ? ` · ${c.layerCount} layers` : ""} · ${fullStamp(c.at)}`;

  function startNaming() {
    cpName = `Checkpoint ${clock(new Date().toISOString())}`;
    naming = true;
  }
  async function saveCheckpoint() {
    const name = cpName.trim() || `Checkpoint ${clock(new Date().toISOString())}`;
    naming = false;
    const cp = await api("POST", "/api/checkpoints", { name });
    if (cp) toast(`Saved checkpoint “${cp.name}”`);
  }
  let restoring = false; // a double-click must not restore (and add an undo step) twice
  async function restore(c: Checkpoint) {
    if (restoring) return;
    restoring = true;
    try {
      const res = await api("POST", `/api/checkpoints/${encodeURIComponent(c.id)}/restore`);
      if (res) toast(`Restored “${c.name || "checkpoint"}”`, { action: "Undo", onAction: () => api("POST", "/api/undo") });
    } finally {
      restoring = false;
    }
  }
  function nameKeys(e: KeyboardEvent) {
    if (e.key === "Enter") { e.preventDefault(); saveCheckpoint(); }
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); naming = false; }
  }
  // Focus and select the checkpoint name when the field appears.
  const focusSelect = (el: HTMLInputElement) => { el.focus(); el.select(); };
  const focus = (el: HTMLInputElement) => { el.focus(); };

  // ---- git remote
  let gitEditing = $state(false);
  let gitBusy: string | null = $state(null);
  let draft = $state({ url: "", token: "", username: "", autoPush: false });
  const whenShort = (iso: string | null | undefined) => {
    if (!iso) return "never";
    return stamp(iso);
  };
  const repoLabel = (url: string) => { try { const u = new URL(url); return `${u.host}${u.pathname.replace(/\.git$/, "")}`; } catch { return url; } };

  function editRemote() {
    draft = {
      url: remote.connected ? remote.url : "",
      token: "",
      username: "",
      autoPush: remote.connected ? Boolean(remote.autoPush) : false,
    };
    gitEditing = true;
  }
  async function saveRemote() {
    if (!draft.url.trim()) { toast("Paste the repository's HTTPS URL"); return; }
    const wasConnected = remote.connected;
    const token = draft.token.trim();
    const res = await api("PUT", "/api/git/remote", { url: draft.url.trim(), username: draft.username.trim(), autoPush: draft.autoPush, ...(token ? { token } : {}) });
    if (!res) return;
    gitEditing = false;
    live.history = { ...hist, remote: res };
    toast(wasConnected ? "Git remote updated" : "Git remote connected · Push to send your checkpoints");
  }
  async function disconnect() {
    if (!(await weft.confirm("Disconnect this git remote? The saved token is deleted. Checkpoints stay in this project.", { title: "Disconnect git remote?", okText: "Disconnect", danger: true }))) return;
    const res = await api("DELETE", "/api/git/remote");
    if (res) { gitEditing = false; live.history = { ...hist, remote: res }; toast("Git remote disconnected"); }
  }
  async function gitAction(kind: "push" | "pull") {
    gitBusy = kind;
    const res = await api("POST", `/api/git/${kind}`);
    gitBusy = null;
    if (!res) return;
    if (kind === "push") toast(res.pushed ? "Pushed checkpoints to the remote" : res.reason || "Nothing to push");
    else if (res.mode === "up-to-date" || res.mode === "empty-remote") toast(res.mode === "empty-remote" ? "The remote has no checkpoints yet" : "Already up to date");
    else toast(res.added?.length ? `Pulled ${res.added.length} checkpoint${res.added.length === 1 ? "" : "s"}; restore one to apply it` : "Pulled from the remote", { ms: 3500 });
  }
  function gitKeys(e: KeyboardEvent) {
    if ((e.target as HTMLElement).tagName !== "INPUT") return;
    if (e.key === "Enter") { e.preventDefault(); saveRemote(); }
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); gitEditing = false; }
  }

  // ---- undo history
  // Steps are listed newest first and grouped into runs: consecutive steps by the same author (you, or one agent)
  // share a header with that author's avatar, in the agent's own colour (the colour of its cursor on the canvas).
  type Author = { key: string; name: string; color: string; agent: boolean };
  const YOU: Author = { key: "you", name: "You", color: "", agent: false };
  const authorOf = (e: HistorySummary): Author => e.source === "mcp"
    ? { key: `agent:${e.agentId || e.agentName || "Agent"}`, name: e.agentName || "Agent", color: e.agentColor || "var(--agent)", agent: true }
    : YOU;
  // "Claude" → "C", "Claude 2" → "C2".
  const initials = (name: string) => {
    const n = name.trim();
    const num = n.match(/\s(\d+)$/)?.[1] || "";
    return ((n.match(/[\p{L}\p{N}]/u)?.[0] || "A").toUpperCase() + num).slice(0, 3);
  };

  let filter = $state("all");
  const entries = $derived(hist.entries || []);
  // Everyone who made a step, in order of their latest step; the filter chips show when there is more than one.
  const authors = $derived.by(() => {
    const seen = new Map<string, Author>();
    for (let i = entries.length - 1; i >= 0; i--) {
      const a = authorOf(entries[i]);
      if (!seen.has(a.key)) seen.set(a.key, a);
    }
    return [...seen.values()].sort((a, b) => Number(a.agent) - Number(b.agent)); // You first, then agents by latest step
  });
  $effect(() => { if (filter !== "all" && !authors.some((a) => a.key === filter)) filter = "all"; });
  const marksByEntry = $derived.by(() => {
    const m: Map<string, Checkpoint[]> = new Map();
    for (const c of checkpoints) if (c.historyId) {
      const list = m.get(c.historyId) || [];
      list.push(c);
      m.set(c.historyId, list);
    }
    return m;
  });
  type Row = { e: HistorySummary; i: number };
  type Run = { id: string; author: Author; rows: Row[] };
  const runs = $derived.by(() => {
    const out: Run[] = [];
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      const author = authorOf(e);
      if (filter !== "all" && author.key !== filter) continue;
      const last = out.at(-1);
      if (last && last.author.key === author.key && last.rows.at(-1)!.i === i + 1) last.rows.push({ e, i });
      else out.push({ id: e.id, author, rows: [{ e, i }] });
    }
    return out;
  });
  // Long runs show their newest steps; the rest open on demand (and always when they hold the current step).
  const RUN_PREVIEW = 5;
  let openRuns: Record<string, boolean> = $state({});
  const runRows = (r: Run) => (r.rows.length <= RUN_PREVIEW + 1 || openRuns[r.id] || r.rows.slice(RUN_PREVIEW).some((x) => x.i === hist.cursor)) ? r.rows : r.rows.slice(0, RUN_PREVIEW);

  const stepState = (i: number) => (i > hist.cursor ? "undone" : i === hist.cursor ? "cur" : "");
  // What a step did, in words: "Deleted · Order summary". The tool that made it stays in the tooltip.
  const VERBS: Record<string, string> = {
    write_html: "Added", create_node: "Added", Add: "Added", create_artboard: "New artboard", duplicate_nodes: "Duplicated", Duplicate: "Duplicated",
    update_styles: "Styled", "Edit styles": "Styled", "Edit padding": "Styled", BatchStyle: "Styled", update_nodes_matching: "Styled",
    update_node: "Edited", Update: "Edited", set_text_content: "Edited text", "Edit text": "Edited text",
    delete_nodes: "Deleted", Delete: "Deleted", delete_artboard: "Deleted", rename_nodes: "Renamed", Rename: "Renamed",
    move_nodes: "Moved", Move: "Moved", update_root_css: "Updated styles", RootCss: "Updated styles", create_component: "Made component",
    detach_component: "Detached", register_icons: "Added icons", restore_checkpoint: "Restored", "Restore checkpoint": "Restored",
    BatchBuild: "Built", import_html: "Imported", "Replace state": "Replaced project",
  };
  const verbOf = (e: HistorySummary) => {
    if (e.kind === "agent-undo" || e.kind === "undo") return "Undid";
    if (e.kind === "agent-redo" || e.kind === "redo") return "Redid";
    if (!e.tool) return "";
    const v = VERBS[e.tool];
    if (v) return v;
    const words = e.tool.replace(/[_-]+/g, " ").trim();
    return words.charAt(0).toUpperCase() + words.slice(1);
  };
  const stepTitle = (e: HistorySummary, i: number) => [stepState(i) === "cur" ? "Current state" : stepState(i) === "undone" ? "Undone · click to redo up to here" : "Jump to this step", e.tool, e.nodeIds?.length > 1 ? `${e.nodeIds.length} layers` : "", fullStamp(e.at)].filter(Boolean).join(" · ");
  const runMeta = (r: Run) => `${r.rows.length} ${r.rows.length === 1 ? "edit" : "edits"} · ${stamp(r.rows[0].e.at)}`;
  // The newest agent step at or before the cursor: "Undo last agent run" names that agent.
  const lastAgentStep = $derived.by(() => {
    for (let i = Math.min(hist.cursor, entries.length - 1); i >= 0; i--) if (entries[i].source === "mcp") return entries[i];
    return null;
  });
  const canUndoAgent = $derived(Boolean(lastAgentStep));

  function jump(i: number) { if (i !== hist.cursor) api("POST", "/api/history/jump", { index: i }); }
  async function undoAgentRun() {
    const res = await api("POST", "/api/history/undo-agent-run");
    if (res?.ok) toast(`Undid the last agent run (${res.undone} ${res.undone === 1 ? "step" : "steps"})`, { action: "Redo", onAction: () => api("POST", "/api/history/jump", { index: res.cursor + res.undone }) });
  }
</script>

<div class="hist-scroll">
  <section class="hist-cps">
    <div class="sec-h"><span>Checkpoints</span><span class="muted">{checkpoints.length} saved</span></div>
    {#if naming}
      <div class="cp-new">
        <label class="fld"><input id="cp-name" bind:value={cpName} aria-label="Checkpoint name" onkeydown={nameKeys} use:focusSelect></label>
        <button class="btn primary" data-hist="cp-save" onclick={saveCheckpoint}>Save</button>
      </div>
    {:else}
      <button class="btn primary" data-hist="cp-new" onclick={startNaming}><Bookmark color="#ffffff" />Save checkpoint</button>
    {/if}
    {#each shownCheckpoints as c (c.id)}
      <div class="cp-row">
        <Bookmark filled={c.auto && c.kind === "agent-start"} />
        <div class="cp-text" title={cpTitle(c)}><span class="cp-name">{c.name}</span><span class="cp-meta">{cpMeta(c)}</span></div>
        <button class="link-toggle" data-hist="cp-restore" data-id={c.id} onclick={() => restore(c)}>Restore</button>
      </div>
    {/each}
    {#if checkpoints.length > 3}
      <button class="link-toggle cp-more" data-hist="cp-all" onclick={() => (showAll = !showAll)}>{showAll ? "Show fewer" : `Show all ${checkpoints.length}`}</button>
    {/if}
  </section>

  <section class="hist-git">
    {#if gitEditing}
      <div class="sec-h"><span>Git remote</span><span class="muted">{remote.connected ? "Edit" : "Connect"}</span></div>
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="git-form" onkeydown={gitKeys}>
        <label class="fld"><span>URL</span><input id="git-url" bind:value={draft.url} placeholder="https://github.com/you/design.git" autocomplete="off" spellcheck="false" use:focus></label>
        <label class="fld"><span>Token</span><input id="git-token" type="password" bind:value={draft.token} placeholder={remote.connected && remote.hasToken ? "Saved · leave blank to keep" : "Access token with write access"} autocomplete="new-password"></label>
        <label class="fld"><span>User</span><input id="git-user" bind:value={draft.username} placeholder={remote.connected && remote.username ? `${remote.username} (current)` : "Automatic"} autocomplete="off" spellcheck="false"></label>
        <p class="git-hint" id="git-hint">Use an empty repository. Each checkpoint becomes a commit with a README, an HTML file per screen and the CSS; the design data weft reads back goes in a <code>.weft</code> folder. On GitHub, use a fine-grained token with Contents: Read and write.</p>
        <label class="git-check"><input type="checkbox" id="git-autopush" bind:checked={draft.autoPush}> Push after each checkpoint</label>
        <div class="git-actions">
          {#if remote.connected}<button class="link-toggle danger" data-hist="git-disconnect" onclick={disconnect}>Disconnect</button>{/if}
          <button class="btn" data-hist="git-cancel" onclick={() => (gitEditing = false)}>Cancel</button>
          <button class="btn primary" data-hist="git-save" onclick={saveRemote}>{remote.connected ? "Save" : "Connect"}</button>
        </div>
        <div class="hint">The token stays on this server and is never shown again. Pull adds the remote's checkpoints; it doesn't change your design.</div>
      </div>
    {:else if !remote.connected}
      <div class="sec-h"><span>Git remote</span><span class="muted">Not connected</span></div>
      <button class="btn" data-hist="git-edit" onclick={editRemote}><GitIcon />Connect a git remote</button>
    {:else}
      <div class="sec-h"><span>Git remote</span><span class="muted">{remote.autoPush ? "Auto-push on" : "main"}</span></div>
      <div class="cp-row">
        <GitIcon />
        <div class="cp-text" title={remote.url}><span class="cp-name">{repoLabel(remote.url)}</span><span class="cp-meta">Pushed {whenShort(remote.lastPushAt)} · Pulled {whenShort(remote.lastPullAt)}</span></div>
        <button class="link-toggle" data-hist="git-edit" onclick={editRemote}>Edit</button>
      </div>
      {#if remote.lastError}<div class="git-err" role="status">{remote.lastError}</div>{/if}
      {#if !remote.hasToken}<div class="git-err" role="status">No token saved. Edit the remote and add one to push or pull.</div>{/if}
      <div class="git-actions">
        <button class="btn" data-hist="git-pull" disabled={Boolean(gitBusy)} onclick={() => gitAction("pull")}>{gitBusy === "pull" ? "Pulling…" : "Pull"}</button>
        <button class="btn" data-hist="git-push" disabled={Boolean(gitBusy)} onclick={() => gitAction("push")}>{gitBusy === "push" ? "Pushing…" : "Push"}</button>
      </div>
    {/if}
  </section>

  <section class="hist-list">
    <div class="sec-h"><span>Undo history</span><span class="hist-count" title="Steps kept / limit">{hist.cursor + 1} / {hist.limit}</span></div>
    {#if authors.length > 1}
      <div class="hist-chips" role="group" aria-label="Show steps by">
        <button type="button" data-hist="filter" data-f="all" class:on={filter === "all"} onclick={() => (filter = "all")}>All</button>
        {#each authors as a (a.key)}
          <button type="button" data-hist="filter" data-f={a.agent ? "agent" : "you"} data-author={a.key} class:on={filter === a.key} onclick={() => (filter = a.key)}>
            <span class="hist-dot" class:you={!a.agent} style={a.agent ? `background:${a.color}` : undefined}></span>{a.name}
          </button>
        {/each}
      </div>
    {/if}
    {#each runs as r (r.id)}
      {@const shown = runRows(r)}
      <div class="hist-run" class:agent={r.author.agent} style={r.author.agent ? `--who:${r.author.color}` : undefined} data-author={r.author.key}>
        <div class="hist-run-h">
          <span class="hist-av" class:ai={r.author.agent} aria-hidden="true">{#if r.author.agent}{initials(r.author.name)}{:else}<svg width="12" height="12" viewBox="0 0 16 16" fill="none"><circle cx="8" cy="5.5" r="2.75" stroke="currentColor" stroke-width="1.5" /><path d="M3 13.5c.6-2.4 2.6-3.75 5-3.75s4.4 1.35 5 3.75" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" /></svg>{/if}</span>
          <span class="hist-who">{r.author.name}</span>
          {#if r.author.agent}<span class="hist-tag">Agent</span>{/if}
          <span class="hist-run-meta">{runMeta(r)}</span>
        </div>
        <div class="hist-steps">
          {#each shown as { e, i } (e.id)}
            <button type="button" class="hist-step {stepState(i)}" data-hist="jump" data-index={i} title={stepTitle(e, i)} onclick={() => jump(i)}>
              <span class="hist-node" aria-hidden="true"></span>
              <span class="hist-lbl">{#if verbOf(e)}<span class="hist-verb">{verbOf(e)}</span>{#if e.target}<span class="hist-target">{e.target}</span>{/if}{:else}<span class="hist-target">{e.label || ""}</span>{/if}</span>
              {#if stepState(i) === "cur"}<span class="hist-now">Now</span>{:else}<span class="hist-time">{clock(e.at)}</span>{/if}
            </button>
            {#each marksByEntry.get(e.id) || [] as c (c.id)}
              <div class="hist-mark" class:manual={!c.auto}><Bookmark filled={c.auto && c.kind === "agent-start"} /><span>{c.name}</span></div>
            {/each}
          {/each}
          {#if shown.length < r.rows.length}
            <button type="button" class="hist-more" data-hist="run-more" onclick={() => (openRuns = { ...openRuns, [r.id]: true })}>Show {r.rows.length - shown.length} earlier {r.rows.length - shown.length === 1 ? "step" : "steps"}</button>
          {/if}
        </div>
      </div>
    {:else}
      <div class="hist-empty">{entries.length ? "No steps match this filter." : "No edits yet. Every change by you or an agent shows up here, newest first. It lasts until the server restarts."}</div>
    {/each}
  </section>
</div>
<div class="hist-foot">
  <button class="btn" data-hist="undo-agent" disabled={!canUndoAgent} title="Jump back to just before the agent's most recent run (also undoes anything after it)" onclick={undoAgentRun}>{lastAgentStep ? `Undo ${lastAgentStep.agentName || "agent"}'s last run` : "Undo last agent run"}</button>
</div>
