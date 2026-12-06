<script lang="ts">
  import { apiFetch } from '../lib/api';
  import { app } from '../lib/store.svelte';
  import type { ProjectBrowseEntry, ProjectBrowseResponse } from '../lib/types';
  import Icon from './Icon.svelte';
  import EmptyState from './ui/EmptyState.svelte';
  import ModalDialog from './ui/ModalDialog.svelte';

  let currentDir = $state('');
  let parentDir = $state('');
  let entries = $state<ProjectBrowseEntry[]>([]);
  let initOnOpen = $state(true);
  let loading = $state(false);
  let opening = $state(false);
  let err = $state('');

  function close() {
    app.projectPickerOpen = false;
  }

  async function browse(target = '') {
    loading = true;
    err = '';
    try {
      const qs = target ? `?path=${encodeURIComponent(target)}` : '';
      const res = await apiFetch<ProjectBrowseResponse>(`/api/v1/project/browse${qs}`);
      currentDir = res.current;
      parentDir = res.parent;
      entries = res.entries ?? [];
    } catch (ex) {
      err = ex instanceof Error ? ex.message : 'Failed to browse directory';
    } finally {
      loading = false;
    }
  }

  async function openDir(path: string) {
    if (!path.trim() || opening) return;
    opening = true;
    err = '';
    try {
      await app.openProject(path.trim(), initOnOpen);
      close();
    } catch (ex) {
      err = ex instanceof Error ? ex.message : 'Failed to open workspace';
    } finally {
      opening = false;
    }
  }

  $effect(() => {
    if (app.projectPickerOpen) {
      browse(app.project?.workspace ?? '');
    }
  });
</script>

<ModalDialog
  open={app.projectPickerOpen}
  title="Open Project Workspace"
  subtitle={`Active: ${app.project?.workspace ?? '—'}`}
  maxWidth="680px"
  focusFirstSelector=".pp-path-input"
  onclose={close}
>
  <form
    class="path-bar"
    onsubmit={(e) => {
      e.preventDefault();
      browse(currentDir);
    }}
  >
    {#if parentDir}
      <button type="button" class="btn btn-sm" onclick={() => browse(parentDir)}>
        <Icon name="arrow-up" size={14} />
        <span>Up</span>
      </button>
    {/if}
    <input
      class="input mono pp-path-input"
      type="text"
      aria-label="Workspace path"
      bind:value={currentDir}
      placeholder="/path/to/workspace"
    />
    <button type="submit" class="btn btn-sm" disabled={loading}>Browse</button>
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={opening || !currentDir.trim()}
      onclick={() => openDir(currentDir)}
    >
      {opening ? 'Opening…' : 'Open Folder'}
    </button>
  </form>

  <label class="init-row">
    <input type="checkbox" bind:checked={initOnOpen} />
    <span>Initialize <code>.tether/</code>, <code>.tether/ignore</code>, and update <code>.gitignore</code> if missing</span>
  </label>

  {#if err}
    <div class="err-box">{err}</div>
  {/if}

  <div class="dir-list pane-scroll">
    {#if loading}
      <EmptyState message="Scanning directories…" />
    {:else if entries.length === 0}
      <EmptyState icon="folder" message="No subdirectories" />
    {:else}
      {#each entries as entry (entry.path)}
        <div class="dir-row">
          <button type="button" class="dir-name" onclick={() => browse(entry.path)}>
            <Icon name="folder" size={14} />
            <span class="mono">{entry.name}/</span>
          </button>
          <div class="dir-badges">
            {#if entry.is_tether_project}
              <span class="pill pill-main">.tether</span>
            {/if}
            {#if entry.is_git_repo}
              <span class="pill pill-rw">.git</span>
            {/if}
            <button type="button" class="btn btn-sm" onclick={() => openDir(entry.path)} disabled={opening}>Open</button>
          </div>
        </div>
      {/each}
    {/if}
  </div>
</ModalDialog>

<style>
  .path-bar {
    display: flex;
    gap: 6px;
    align-items: center;
  }

  .init-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12px;
    color: var(--text-subtle);
  }

  .err-box {
    color: var(--danger);
    font-size: 12px;
    padding: 6px 10px;
    border: 1px solid rgba(243, 139, 168, 0.45);
    border-radius: var(--radius-sm);
  }

  .dir-list {
    display: flex;
    flex-direction: column;
    gap: 4px;
    max-height: 46dvh;
  }

  .dir-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 6px 8px;
    border-radius: var(--radius-sm);
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
  }

  .dir-name {
    border: none;
    background: transparent;
    text-align: left;
    flex: 1;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    color: var(--crew);
    font-weight: 500;
    min-height: 28px;
  }

  .dir-name:hover {
    text-decoration: underline;
  }

  .dir-badges {
    display: flex;
    align-items: center;
    gap: 6px;
  }
</style>
