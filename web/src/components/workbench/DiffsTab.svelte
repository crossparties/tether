<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { ApiError, apiFetch } from '../../lib/api';
  import { app } from '../../lib/store.svelte';
  import DiffCodeBlock from '../ui/DiffCodeBlock.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import ModalDialog from '../ui/ModalDialog.svelte';
  import PaginationBar from '../ui/PaginationBar.svelte';
  import SegmentedTabs from '../ui/SegmentedTabs.svelte';

  let mode = $state<'snapshots' | 'git'>('snapshots');
  let busy = $state(false);
  let lastSeenVersion = app.diffsVersion;
  let conflictModal = $state<{
    action: 'turn' | 'file' | 'crew';
    turn?: string;
    path?: string;
    crewId?: string;
    message: string;
    expectedHash?: string;
    actualHash?: string;
  } | null>(null);

  const modeTabs = [
    { id: 'snapshots', label: 'Tether Snapshots' },
    { id: 'git', label: 'Git Diff' },
  ];

  onMount(() => {
    if (!app.diffs) app.refreshDiffs();
  });

  $effect(() => {
    lastSeenVersion = app.diffsVersion;
  });

  async function undoTurn(turn: string, force = false) {
    busy = true;
    try {
      await apiFetch('/api/v1/diffs/undo-turn', {
        method: 'POST',
        body: JSON.stringify({ turn, force }),
      });
      conflictModal = null;
      await app.refreshDiffs();
      app.notify(`Restored turn ${turn}`, 'success');
    } catch (ex) {
      if (ex instanceof ApiError && ex.status === 409) {
        conflictModal = { action: 'turn', turn, message: ex.message };
      } else {
        app.notify(ex instanceof Error ? ex.message : 'Undo turn failed', 'error');
      }
    } finally {
      busy = false;
    }
  }

  async function undoFile(turn: string, path: string, force = false) {
    busy = true;
    try {
      await apiFetch('/api/v1/diffs/undo-file', {
        method: 'POST',
        body: JSON.stringify({ turn, path, force }),
      });
      conflictModal = null;
      await app.refreshDiffs();
      app.notify(`Restored ${path}`, 'success');
    } catch (ex) {
      if (ex instanceof ApiError && ex.status === 409) {
        const resObj = (ex.data?.result as { expected_hash?: string; actual_hash?: string } | undefined) ?? {};
        conflictModal = {
          action: 'file',
          turn,
          path,
          message: ex.message,
          expectedHash: resObj.expected_hash,
          actualHash: resObj.actual_hash,
        };
      } else {
        app.notify(ex instanceof Error ? ex.message : 'Undo file failed', 'error');
      }
    } finally {
      busy = false;
    }
  }

  async function undoCrew(crewId: string, force = false) {
    busy = true;
    try {
      await apiFetch('/api/v1/diffs/undo-crew', {
        method: 'POST',
        body: JSON.stringify({ crew_id: crewId, force }),
      });
      conflictModal = null;
      await app.refreshDiffs();
      app.notify(`Undid crew ${crewId} edits`, 'success');
    } catch (ex) {
      if (ex instanceof ApiError && ex.status === 409) {
        conflictModal = { action: 'crew', crewId, message: ex.message };
      } else {
        app.notify(ex instanceof Error ? ex.message : 'Undo crew failed', 'error');
      }
    } finally {
      busy = false;
    }
  }

  async function forceConfirm() {
    if (!conflictModal) return;
    const c = conflictModal;
    if (c.action === 'turn' && c.turn) await undoTurn(c.turn, true);
    else if (c.action === 'file' && c.turn && c.path) await undoFile(c.turn, c.path, true);
    else if (c.action === 'crew' && c.crewId) await undoCrew(c.crewId, true);
  }
</script>

<div class="diffs-tab">
  <div class="dt-head">
    <SegmentedTabs
      items={modeTabs}
      value={mode}
      ariaLabel="Diff Source"
      compact={true}
      onchange={(id) => (mode = id as 'snapshots' | 'git')}
    />
    <button type="button" class="btn btn-sm" onclick={() => app.refreshDiffs()}>Refresh</button>
  </div>

  <div class="dt-body pane-scroll">
    {#if mode === 'git'}
      {#if app.diffs?.git_status}
        <pre class="git-box mono">{app.diffs.git_status}</pre>
      {/if}
      {#if app.diffs?.git_diff}
        <DiffCodeBlock diff={app.diffs.git_diff} maxHeight="320px" />
      {:else}
        <EmptyState icon="diff" message="Clean git working tree (or no .git directory)." />
      {/if}
    {:else if (app.diffs?.turns?.length ?? 0) === 0}
      <EmptyState icon="diff" message="No Tether write snapshots recorded yet." />
    {:else}
      {#each app.diffs?.turns ?? [] as turn (turn.turn)}
        <div class="card turn-card">
          <div class="turn-head">
            <div class="turn-meta">
              <code class="mono">{turn.turn}</code>
              {#if turn.crew_id}
                <span class="pill pill-crew">crew: {turn.crew_id}</span>
                <button type="button" class="btn btn-sm btn-warn" disabled={busy} onclick={() => undoCrew(turn.crew_id!)}>
                  Undo Crew
                </button>
              {/if}
            </div>
            <button type="button" class="btn btn-sm btn-danger" disabled={busy} onclick={() => undoTurn(turn.turn)}>
              Undo Turn
            </button>
          </div>

          {#each turn.entries as entry (entry.path)}
            <div class="entry-box">
              <div class="entry-head">
                <span class="mono epath">{entry.path}</span>
                <div class="entry-acts">
                  <span class="pill pill-muted">{entry.state}</span>
                  {#if entry.externally_modified}
                    <span class="pill pill-guarded">Modified Externally</span>
                  {/if}
                  {#if !entry.redacted}
                    <button type="button" class="btn btn-sm" disabled={busy} onclick={() => undoFile(turn.turn, entry.path)}>
                      Undo File
                    </button>
                  {/if}
                </div>
              </div>
              {#if entry.redacted}
                <div class="muted">Redacted by .tether/ignore</div>
              {:else if entry.diff}
                <DiffCodeBlock diff={entry.diff} maxHeight="240px" />
              {/if}
            </div>
          {/each}
        </div>
      {/each}
      <PaginationBar
        itemLabel="turns"
        loaded={app.diffs?.turns?.length ?? 0}
        total={app.diffsPage.total}
        hasMore={app.diffsPage.has_more}
        loading={app.diffsLoadingMore}
        onload={() => app.loadMoreDiffs()}
      />
    {/if}
  </div>
</div>

<ModalDialog
  open={Boolean(conflictModal)}
  title="409 Conflict — External Modification Detected"
  maxWidth="480px"
  onclose={() => (conflictModal = null)}
>
  {#if conflictModal}
    <p class="modal-msg">{conflictModal.message}</p>
    {#if conflictModal.path}
      <div class="mono muted">File: {conflictModal.path}</div>
    {/if}
    {#if conflictModal.expectedHash || conflictModal.actualHash}
      <div class="hash-box mono">
        <div>PostHash: {conflictModal.expectedHash || '—'}</div>
        <div>DiskHash: {conflictModal.actualHash || '—'}</div>
      </div>
    {/if}
    <p class="modal-warn">
      Overwriting will discard manual disk edits made after Tether's last write.
    </p>
  {/if}
  {#snippet footer()}
    <button type="button" class="btn" onclick={() => (conflictModal = null)}>Keep Disk Edits</button>
    <button type="button" class="btn btn-danger" disabled={busy} onclick={forceConfirm}>Force Overwrite</button>
  {/snippet}
</ModalDialog>

<style>
  .diffs-tab {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 0;
    gap: 10px;
  }

  .dt-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
  }

  .dt-body {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .turn-card {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px;
  }

  .turn-head,
  .turn-meta,
  .entry-head,
  .entry-acts {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .entry-box {
    border-top: 1px solid var(--border-subtle);
    padding-top: 6px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .epath {
    font-size: 12px;
    color: var(--plan);
  }

  .git-box {
    margin: 0;
    padding: 8px;
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    font-size: 11.5px;
    overflow-x: auto;
    max-height: 240px;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }

  .modal-msg {
    margin: 0;
    font-size: 13px;
  }

  .modal-warn {
    margin: 0;
    font-size: 12px;
    color: var(--guarded);
  }

  .hash-box {
    background: var(--bg-panel);
    padding: 8px;
    border-radius: var(--radius-sm);
    font-size: 11px;
    word-break: break-all;
    color: var(--text-subtle);
  }
</style>
