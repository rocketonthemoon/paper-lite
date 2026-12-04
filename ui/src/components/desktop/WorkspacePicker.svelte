<script lang="ts">
  // Workspace folder picker (#workspace-picker): shown on desktop startup (when no folder is active)
  // or when switching folders mid-session.
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let ds = $state.raw(weft.desktopState());
  let busy = $state(false);

  const sync = () => {
    ds = weft.desktopState();
    flushSync();
  };
  weft.events.addEventListener("desktop-state", sync);

  const info = $derived(ds.info);
  const settings = $derived(ds.settings);
  const recents = $derived(settings?.recentWorkspaces ?? []);
  const defaultDir = $derived(settings?.defaultWorkspaceDir || "");
  const isRequired = $derived(Boolean(info?.needsWorkspace));
  const missing = $derived(new Set(settings?.missingWorkspaces ?? []));

  async function pickFolder() {
    if (busy) return;
    busy = true;
    try {
      await weft.browseAndSelectWorkspace();
    } finally {
      busy = false;
    }
  }

  async function useDefault() {
    if (busy || !defaultDir) return;
    busy = true;
    try {
      await weft.useDefaultWorkspace();
    } finally {
      busy = false;
    }
  }

  async function openRecent(dir: string) {
    if (busy) return;
    busy = true;
    try {
      await weft.chooseWorkspace(dir);
    } finally {
      busy = false;
    }
  }
</script>

{#if ds.pickerOpen}
  <div class="desktop-dialog workspace-dialog">
    <div class="desktop-dialog-head">
      <svg class="desktop-dialog-logo" width="36" height="36" viewBox="0 0 32 32" fill="none" aria-hidden="true">
        <rect width="32" height="32" rx="8" fill="#16161a"/>
        <rect x="5.5" y="5.5" width="13.5" height="13.5" rx="3.2" fill="#2f5fe0"/>
        <rect x="9.25" y="9.25" width="13.5" height="13.5" rx="3.2" fill="#4c7dff"/>
        <rect x="13" y="13" width="13.5" height="13.5" rx="3.2" fill="#dbe5ff"/>
      </svg>
      <div class="desktop-dialog-copy">
        <h3>{isRequired ? "Choose a workspace folder" : "Switch workspace folder"}</h3>
        <p>All projects, fonts, assets, and checkpoints are saved inside your selected folder.</p>
      </div>
    </div>

    {#if ds.error}
      <div class="ws-error" id="ws-error" role="alert">{ds.error}</div>
    {/if}

    <div class="ws-actions-row">
      <button type="button" class="btn primary" id="ws-browse-btn" disabled={busy} onclick={pickFolder}>
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <path d="M2.5 4.5A1.5 1.5 0 014 3h2.5l1.5 1.5H12A1.5 1.5 0 0113.5 6v6A1.5 1.5 0 0112 13.5H4A1.5 1.5 0 012.5 12V4.5z" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/>
        </svg>
        <span>{busy ? "Opening…" : "Choose Folder…"}</span>
      </button>
      {#if defaultDir}
        <button type="button" class="btn" id="ws-default-btn" disabled={busy} onclick={useDefault} title={defaultDir}>
          <span>Use Default ({weft.folderDisplayName(defaultDir)})</span>
        </button>
      {/if}
    </div>

    {#if defaultDir}
      <div class="ws-default-bar">
        <span class="ws-default-label">Default</span>
        <code class="ws-default-path" title={defaultDir}>{defaultDir}</code>
        <button type="button" class="link-toggle" id="ws-change-default-btn" onclick={() => weft.openDesktopSettings(true)}>Change</button>
      </div>
    {/if}

    <div class="ws-recent-wrap">
      <div class="ws-recent-head">
        <span>Recent folders</span>
        {#if recents.length}
          <span class="muted">{recents.length}</span>
        {/if}
      </div>
      {#if recents.length}
        <div class="ws-recent-list">
          {#each recents as dir (dir)}
            {@const isCurrent = !isRequired && info.dataDir === dir}
            {@const isMissing = !isCurrent && missing.has(dir)}
            <div class="ws-recent-item {isCurrent ? 'active' : ''} {isMissing ? 'missing' : ''}">
              <button type="button" class="ws-recent-open" disabled={busy || isMissing} onclick={() => openRecent(dir)} title={isMissing ? `${dir} can't be found. Reconnect its drive, or remove it from the list.` : dir}>
                <svg width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
                  <path d="M2.5 4.5A1.5 1.5 0 014 3h2.5l1.5 1.5H12A1.5 1.5 0 0113.5 6v6A1.5 1.5 0 0112 13.5H4A1.5 1.5 0 012.5 12V4.5z" stroke="currentColor" stroke-width="1.3" stroke-linejoin="round"/>
                </svg>
                <span class="ws-recent-text">
                  <strong>{weft.folderDisplayName(dir)}</strong>
                  <span>{dir}</span>
                </span>
                {#if isCurrent}
                  <span class="ws-active-pill">Active</span>
                {:else if isMissing}
                  <span class="ws-missing-pill">Not found</span>
                {/if}
              </button>
              {#if !isCurrent}
                <button
                  type="button"
                  class="icon-btn ws-recent-remove"
                  title="Remove from recent"
                  aria-label="Remove {dir} from recent"
                  disabled={busy}
                  onclick={() => weft.removeRecentWorkspace(dir)}
                >×</button>
              {/if}
            </div>
          {/each}
        </div>
      {:else}
        <div class="ws-recent-empty">No recent folders yet. Choose a folder or start in your default location above.</div>
      {/if}
    </div>

    <div class="desktop-dialog-foot">
      <button type="button" class="btn subtle" id="ws-open-settings-btn" disabled={busy} onclick={() => weft.openDesktopSettings(true)}>
        <svg width="13" height="13" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <circle cx="8" cy="8" r="2.2" stroke="currentColor" stroke-width="1.4"/>
          <path d="M8 2v1.4M8 12.6V14M2 8h1.4M12.6 8H14M3.75 3.75l1 1M11.25 11.25l1 1M12.25 3.75l-1 1M4.75 11.25l-1 1" stroke="currentColor" stroke-width="1.3" stroke-linecap="round"/>
        </svg>
        <span>Settings…</span>
      </button>
      {#if !isRequired}
        <button type="button" class="btn" id="ws-cancel-btn" disabled={busy} onclick={() => weft.openWorkspacePicker(false)}>Cancel</button>
      {/if}
    </div>
  </div>
{/if}
