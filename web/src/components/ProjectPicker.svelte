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

  function shortName(p: string): string {
    const clean = p.replace(/\/+$/, '');
    const parts = clean.split('/');
    return parts[parts.length - 1] || p;
  }

  $effect(() => {
    if (app.projectPickerOpen) {
      void app.refreshWorkspaces();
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
  {#if app.warmWorkspaces.length > 1 || app.warmWorkspaces.some((w) => (w.pending_approvals_count ?? 0) > 0)}
    <div class="warm-strip" aria-label="Active workspaces">
      <span class="warm-label">Active ({app.warmWorkspaces.length})</span>
      <div class="warm-list">
        {#each app.warmWorkspaces as ws (ws.id)}
          <button
            type="button"
            class="warm-pill"
            class:current={ws.id === app.workspaceId}
            disabled={opening || ws.id === app.workspaceId}
            title={ws.turn_active
              ? `${ws.workspace}${ws.active_prompt ? `\nPrompt: ${ws.active_prompt}` : ''}${ws.turn_activity?.detail ? `\nAction: ${ws.turn_activity.detail}` : ''}`
              : ws.workspace}
            onclick={() => openDir(ws.workspace)}
          >
            <span class="mono">{shortName(ws.workspace)}</span>
            {#if (ws.pending_approvals_count ?? 0) > 0}
              <span class="pill pill-warn">{ws.pending_approvals_count} approval</span>
            {:else if ws.turn_active}
              <span class="pill pill-main">
                {ws.turn_activity?.detail
                  ? ws.turn_activity.detail.length > 28
                    ? ws.turn_activity.detail.slice(0, 27) + '…'
                    : ws.turn_activity.detail
                  : ws.active_prompt
                    ? ws.active_prompt.length > 28
                      ? ws.active_prompt.slice(0, 27) + '…'
                      : ws.active_prompt
                    : 'running'}
              </span>
            {:else if ws.id === app.workspaceId}
              <span class="pill">current</span>
            {/if}
          </button>
        {/each}
      </div>
    </div>
  {/if}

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
  .warm-strip {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 10px;
    margin-bottom: 10px;
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    flex-wrap: wrap;
  }

  .warm-label {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-muted);
  }

  .warm-list {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
    flex: 1;
  }

  .warm-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 4px 8px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border);
    background: var(--bg-panel);
    color: var(--text);
    font-size: 12px;
    cursor: pointer;
  }

  .warm-pill.current {
    border-color: var(--accent);
    background: var(--accent-soft);
    cursor: default;
  }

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
