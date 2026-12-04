<script lang="ts">
  // Desktop settings modal (#desktop-settings-modal): default workspace location & startup behavior.
  import { flushSync } from "svelte";
  import { weft } from "../../lib/bridge.svelte.ts";

  let ds = $state.raw(weft.desktopState());
  let defaultDir = $state("");
  let autoOpenDefault = $state(false);
  let saving = $state(false);
  let wasOpen = false;

  const sync = () => {
    ds = weft.desktopState();
    if (ds.settingsOpen && !wasOpen) {
      defaultDir = ds.settings?.defaultWorkspaceDir || "";
      autoOpenDefault = Boolean(ds.settings?.autoOpenDefault);
    }
    wasOpen = ds.settingsOpen;
    flushSync();
  };
  weft.events.addEventListener("desktop-state", sync);

  async function browseDefault() {
    const chosen = await weft.browseFolder("Choose Default Workspace Location", defaultDir);
    if (chosen) defaultDir = chosen;
  }

  async function save() {
    if (saving) return;
    saving = true;
    try {
      await weft.saveDesktopSettings({
        defaultWorkspaceDir: defaultDir.trim(),
        lastWorkspaceDir: ds.settings?.lastWorkspaceDir,
        recentWorkspaces: ds.settings?.recentWorkspaces ?? [],
        autoOpenDefault,
      });
    } finally {
      saving = false;
    }
  }

  function keys(e: KeyboardEvent) {
    e.stopPropagation();
    if (e.key === "Enter") save();
    if (e.key === "Escape") weft.openDesktopSettings(false);
  }
</script>

{#if ds.settingsOpen}
  <div class="desktop-dialog settings-dialog">
    <div class="desktop-dialog-head">
      <div class="desktop-dialog-copy">
        <h3>Desktop Settings</h3>
        <p>Set a default folder for your Weft designs and choose how the app opens on launch.</p>
      </div>
      <button type="button" class="icon-btn" id="desktop-settings-close" aria-label="Close settings" onclick={() => weft.openDesktopSettings(false)}>×</button>
    </div>

    <div class="settings-section">
      <label class="settings-label" for="desktop-default-dir-input">Default workspace location</label>
      <div class="settings-path-row">
        <label class="fld settings-path-fld">
          <input
            id="desktop-default-dir-input"
            bind:value={defaultDir}
            placeholder="~/Documents/Weft"
            spellcheck="false"
            onkeydown={keys}
          >
        </label>
        <button type="button" class="btn" id="desktop-default-browse" disabled={saving} onclick={browseDefault}>Browse…</button>
      </div>
      <div class="settings-sub-actions">
        <span class="hint">Used by <strong>Use Default</strong> on startup and auto-open below.</span>
        {#if defaultDir.trim()}
          <button type="button" class="link-toggle" id="desktop-default-reveal" onclick={() => weft.openFolderInOS(defaultDir.trim())}>Reveal folder</button>
        {/if}
      </div>
    </div>

    <div class="settings-section">
      <label class="check settings-check">
        <input type="checkbox" id="desktop-auto-open-check" bind:checked={autoOpenDefault}>
        <div>
          <strong>Always open default folder on startup</strong>
          <div class="hint">Skip the startup folder prompt and launch directly into your default location.</div>
        </div>
      </label>
    </div>

    {#if ds.info.dataDir && !ds.info.needsWorkspace}
      <div class="settings-section settings-current">
        <div class="settings-current-head">
          <span class="settings-label">Current workspace</span>
          <div class="settings-current-links">
            <button type="button" class="link-toggle" onclick={() => weft.openFolderInOS()}>Reveal</button>
            <button type="button" class="link-toggle" onclick={() => { weft.openDesktopSettings(false); weft.openWorkspacePicker(true); }}>Switch…</button>
          </div>
        </div>
        <div class="mono" title={ds.info.dataDir}>{ds.info.dataDir}</div>
      </div>
    {/if}

    <div class="desktop-dialog-foot">
      <button type="button" class="btn" id="desktop-settings-cancel" disabled={saving} onclick={() => weft.openDesktopSettings(false)}>Cancel</button>
      <button type="button" class="btn primary" id="desktop-settings-save" disabled={saving} onclick={save}>
        {saving ? "Saving…" : "Save Settings"}
      </button>
    </div>
  </div>
{/if}
