<script lang="ts">
  import { apiFetch } from '../lib/api';
  import {
    buildOffsetQuery,
    emptyOffsetMeta,
    mergeUniqueByKey,
    refreshWindowLimit,
    type OffsetPageMeta,
  } from '../lib/pagination';
  import { isDestructiveCommandText } from '../lib/safety';
  import { app } from '../lib/store.svelte';
  import type { ApprovalGrant, CrewSession, PendingApproval } from '../lib/types';
  import Icon from './Icon.svelte';
  import ApprovalDecisionBar from './shared/ApprovalDecisionBar.svelte';
  import ApprovalItemMeta from './shared/ApprovalItemMeta.svelte';
  import DiffCodeBlock from './ui/DiffCodeBlock.svelte';
  import EmptyState from './ui/EmptyState.svelte';
  import ModalDialog from './ui/ModalDialog.svelte';
  import PaginationBar from './ui/PaginationBar.svelte';

  let expandedIds = $state<Record<string, boolean>>({});
  let batchReason = $state('');
  let busy = $state(false);
  let grants = $state<ApprovalGrant[]>([]);
  let grantsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let grantsLoadingMore = $state(false);
  let showGrants = $state(false);

  const activeCrews = $derived(app.crews.filter((c) => c.status === 'active'));

  const actorGroups = $derived.by(() => {
    const counts: Record<string, { id: string; label: string; count: number; isCrew: boolean }> = {
      all: { id: 'all', label: 'All Actors', count: app.pendingApprovals.length, isCrew: false },
      main: { id: 'main', label: 'Main Agent', count: 0, isCrew: false },
    };
    for (const c of app.crews) {
      counts[c.id] = { id: c.id, label: `Crew [${c.name}]`, count: 0, isCrew: true };
    }
    for (const p of app.pendingApprovals) {
      const aid = p.actor_id || 'main';
      if (!counts[aid]) {
        counts[aid] = { id: aid, label: p.actor_name || aid, count: 0, isCrew: aid !== 'main' };
      }
      counts[aid].count++;
    }
    return Object.values(counts).filter(
      (g) => g.id === 'all' || g.id === 'main' || g.count > 0 || activeCrews.some((c) => c.id === g.id)
    );
  });

  const filteredApprovals = $derived.by(() => {
    const f = app.approvalHubFilter;
    if (!f || f === 'all') return app.pendingApprovals;
    return app.pendingApprovals.filter((p) => (p.actor_id || 'main') === f);
  });

  function isDestructiveItem(item: PendingApproval): boolean {
    return item.tool === 'run_command' && isDestructiveCommandText(item.command);
  }

  const safeFilteredApprovals = $derived(
    filteredApprovals.filter((item) => !isDestructiveItem(item))
  );

  const anyNonDestructive = $derived(safeFilteredApprovals.length > 0);
  const destructiveFilteredCount = $derived(filteredApprovals.length - safeFilteredApprovals.length);

  function close() {
    app.approvalHubOpen = false;
  }

  function toggleDiff(id: string) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  async function decideOne(item: PendingApproval, verdict: 'once' | 'folder' | 'session' | 'reject', reasonText = '') {
    const isDest = item.tool === 'run_command' && isDestructiveCommandText(item.command);
    if (busy || (isDest && (verdict === 'folder' || verdict === 'session'))) return;
    busy = true;
    try {
      await app.submitApproval(item.id, verdict, verdict === 'reject' ? reasonText.trim() : '');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Approval action failed', 'error');
    } finally {
      busy = false;
    }
  }

  async function decideFiltered(verdict: 'once' | 'folder' | 'session' | 'reject') {
    if (busy || filteredApprovals.length === 0) return;
    // BUG-6: Never auto-approve destructive shell commands in a batch action; require individual review.
    const targets = verdict === 'reject' ? filteredApprovals : safeFilteredApprovals;
    if (targets.length === 0) return;
    busy = true;
    try {
      await app.submitBatchApprovals(verdict, {
        ids: targets.map((t) => t.id),
        reason: verdict === 'reject' ? batchReason : '',
      });
      batchReason = '';
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Batch approval failed', 'error');
    } finally {
      busy = false;
    }
  }

  async function loadGrants() {
    const limit = refreshWindowLimit(grants.length, 30, 200);
    const res = await apiFetch<{ grants: ApprovalGrant[]; page?: OffsetPageMeta }>(
      `/api/v1/grants${buildOffsetQuery({ limit, offset: 0 })}`
    ).catch(() => null);
    if (res) {
      grants = res.grants ?? [];
      grantsPage = res.page ?? { total: grants.length, limit, offset: 0, has_more: false };
    }
  }

  async function loadMoreGrants() {
    if (grantsLoadingMore || !grantsPage.has_more) return;
    grantsLoadingMore = true;
    try {
      const offset = grants.length;
      const res = await apiFetch<{ grants: ApprovalGrant[]; page?: OffsetPageMeta }>(
        `/api/v1/grants${buildOffsetQuery({ limit: 30, offset })}`
      ).catch(() => null);
      if (res) {
        grants = mergeUniqueByKey(grants, res.grants ?? [], (g) => g.id);
        grantsPage = res.page ?? { total: grants.length, limit: 30, offset, has_more: false };
      }
    } finally {
      grantsLoadingMore = false;
    }
  }

  async function revokeAllGrants() {
    if (busy) return;
    busy = true;
    try {
      await apiFetch('/api/v1/grants', { method: 'DELETE' });
      grants = [];
      app.notify('Revoked all standing session grants', 'info');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to revoke grants', 'error');
    } finally {
      busy = false;
    }
  }

  async function abortCrew(crew: CrewSession) {
    if (busy) return;
    busy = true;
    try {
      await apiFetch(`/api/v1/crews/${encodeURIComponent(crew.id)}/abort`, { method: 'POST', body: '{}' });
      await Promise.all([app.refreshCrews(), app.refreshApprovals()]);
      app.notify(`Aborted Crew [${crew.name}]`, 'warn');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to abort crew', 'error');
    } finally {
      busy = false;
    }
  }

  async function releaseCrewLock(crew: CrewSession) {
    if (busy) return;
    busy = true;
    try {
      await apiFetch(`/api/v1/crews/${encodeURIComponent(crew.id)}/release-lock`, { method: 'POST', body: '{}' });
      await Promise.all([app.refreshCrews(), app.refreshMounts()]);
      app.notify(`Released lease lock for Crew [${crew.name}]`, 'info');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to release lock', 'error');
    } finally {
      busy = false;
    }
  }

  function inspectCrew(crew: CrewSession) {
    app.activeView = 'chat';
    app.chatSubTab = crew.id;
    close();
  }

  $effect(() => {
    if (app.approvalHubOpen && showGrants) {
      loadGrants();
    }
  });
</script>

<ModalDialog
  open={app.approvalHubOpen}
  title={`Approval & Crew Control Hub (${app.pendingApprovals.length} Pending)`}
  subtitle="Routine reads and safe edits run automatically; critical or destructive actions pause here."
  ariaLabel="Approval & Crew Control Hub"
  maxWidth="1040px"
  onclose={close}
>
  {#snippet headerActions()}
    <button type="button" class="btn btn-sm" onclick={() => app.refreshApprovals()}>Refresh</button>
    <button type="button" class="btn btn-sm" onclick={() => (showGrants = !showGrants)}>
      {showGrants ? 'Hide Standing Grants' : 'Standing Grants'}
    </button>
  {/snippet}

  <div class="hub-toolbar">
    <div class="actor-filters">
      {#each actorGroups as g (g.id)}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={app.approvalHubFilter === g.id}
          onclick={() => (app.approvalHubFilter = g.id)}
        >
          <span>{g.label}</span>
          {#if g.count > 0}
            <span class="pill pill-danger num">{g.count}</span>
          {/if}
        </button>
      {/each}
    </div>

    {#if filteredApprovals.length > 0}
      <div class="batch-bar">
        {#if safeFilteredApprovals.length > 0}
          <button type="button" class="btn btn-sm btn-success" disabled={busy} onclick={() => decideFiltered('once')}>
            <Icon name="check" size={14} />
            <span>Approve Safe Once ({safeFilteredApprovals.length})</span>
          </button>
        {/if}
        {#if anyNonDestructive}
          <button type="button" class="btn btn-sm btn-crew" disabled={busy} onclick={() => decideFiltered('folder')}>
            Allow Safe Folders / Prefixes
          </button>
        {/if}
        {#if destructiveFilteredCount > 0}
          <span class="pill pill-danger">{destructiveFilteredCount} destructive require individual review</span>
        {/if}
        <input
          class="input batch-reason"
          type="text"
          aria-label="Batch rejection reason"
          placeholder="Batch reject reason (optional)…"
          bind:value={batchReason}
        />
        <button type="button" class="btn btn-sm btn-danger" disabled={busy} onclick={() => decideFiltered('reject')}>
          <Icon name="close" size={14} />
          <span>Reject All ({filteredApprovals.length})</span>
        </button>
      </div>
    {/if}
  </div>

  <div class="hub-body pane-scroll">
    <div class="section-block">
      <div class="sec-head">
        <strong>Pending Approval Requests ({filteredApprovals.length})</strong>
        <span class="muted">Inspect proposed diffs before approving or rejecting.</span>
      </div>

      {#if filteredApprovals.length === 0}
        <EmptyState icon="shield" message="No pending approval requests for this filter." />
      {:else}
        <div class="apr-list">
          {#each filteredApprovals as item, idx (item.id)}
            {@const diffText = item.full_preview || item.preview || ''}
            {@const lineCount = diffText ? diffText.split('\n').length : 0}
            {@const isExpanded = expandedIds[item.id] ?? (filteredApprovals.length === 1 || idx === 0)}
            <div class="apr-row card">
              <div class="apr-row-top">
                <ApprovalItemMeta {item} index={idx} />
                {#if lineCount > 0}
                  <button type="button" class="btn btn-sm" onclick={() => toggleDiff(item.id)}>
                    {isExpanded ? 'Hide Diff' : `Diff (${Math.min(lineCount, 80)}L)`}
                  </button>
                {/if}
              </div>

              {#if isExpanded && diffText}
                <DiffCodeBlock diff={diffText} maxLines={80} maxHeight="220px" />
              {/if}

              <ApprovalDecisionBar
                {item}
                {busy}
                compact={true}
                showSession={true}
                ondecide={(verdict, r) => decideOne(item, verdict, r)}
              />
            </div>
          {/each}
        </div>
      {/if}
    </div>

    <div class="section-block">
      <div class="sec-head">
        <strong>Crew Workers &amp; File Leases ({app.crewsPage.total || app.crews.length})</strong>
        <span class="muted">Inspect a Crew transcript, release file locks, or abort a worker.</span>
      </div>

      {#if app.crews.length === 0}
        <EmptyState message="No Crew workers active in this thread." />
      {:else}
        <div class="crew-grid">
          {#each app.crews as c (c.id)}
            {@const crewPending = app.pendingApprovals.filter((p) => p.actor_id === c.id)}
            {@const waitingCount = crewPending.length}
            {@const safeCrewIds = crewPending.filter((p) => !isDestructiveItem(p)).map((p) => p.id)}
            <div class="crew-card card">
              <div class="crew-card-head">
                <span class="pill pill-crew">Crew [{c.name}]</span>
                <span
                  class="pill"
                  class:pill-danger={waitingCount > 0 || c.status === 'aborted'}
                  class:pill-rw={waitingCount === 0 && c.status === 'active'}
                >
                  {waitingCount > 0 ? `${waitingCount} Awaiting Approval` : c.status}
                </span>
                {#if c.purpose_category}
                  <span class="pill pill-muted">{c.purpose_category}</span>
                {/if}
              </div>

              {#if c.lease_files && c.lease_files.length > 0}
                <div class="crew-leases mono">Leases: {c.lease_files.join(', ')}</div>
              {/if}

              <div class="crew-card-actions">
                <button type="button" class="btn btn-sm btn-primary" onclick={() => inspectCrew(c)}>
                  Open Transcript
                </button>
                {#if safeCrewIds.length > 0}
                  <button
                    type="button"
                    class="btn btn-sm btn-success"
                    disabled={busy}
                    onclick={() => app.submitBatchApprovals('once', { ids: safeCrewIds })}
                  >
                    Approve Crew Safe ({safeCrewIds.length})
                  </button>
                {/if}
                {#if c.lease_files && c.lease_files.length > 0 && c.status === 'active'}
                  <button type="button" class="btn btn-sm btn-warn" onclick={() => releaseCrewLock(c)}>
                    Release Lock
                  </button>
                {/if}
                {#if c.status === 'active'}
                  <button type="button" class="btn btn-sm btn-danger" onclick={() => abortCrew(c)}>
                    Abort
                  </button>
                {/if}
              </div>
            </div>
          {/each}
        </div>
        <PaginationBar
          itemLabel="crews"
          loaded={app.crews.length}
          total={app.crewsPage.total}
          hasMore={app.crewsPage.has_more}
          loading={app.crewsLoadingMore}
          onload={() => app.loadMoreCrews()}
        />
      {/if}
    </div>

    {#if showGrants}
      <div class="section-block">
        <div class="sec-head">
          <strong>Active Standing Session Grants ({grantsPage.total || grants.length})</strong>
          {#if grants.length > 0}
            <button type="button" class="btn btn-sm btn-danger" onclick={revokeAllGrants}>Revoke All Grants</button>
          {/if}
        </div>
        {#if grants.length === 0}
          <EmptyState message="No standing folder or command-prefix grants recorded." />
        {:else}
          <div class="grants-list">
            {#each grants as g (g.id)}
              <div class="grant-row">
                <span class="pill pill-plan">{g.kind}</span>
                <code class="mono">{g.path_scope}</code>
                <span class="muted num">expires {g.expires_at}</span>
              </div>
            {/each}
          </div>
          <PaginationBar
            itemLabel="grants"
            loaded={grants.length}
            total={grantsPage.total}
            hasMore={grantsPage.has_more}
            loading={grantsLoadingMore}
            onload={loadMoreGrants}
          />
        {/if}
      </div>
    {/if}
  </div>
</ModalDialog>

<style>
  .hub-toolbar {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding-bottom: 10px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .actor-filters,
  .batch-bar,
  .crew-card-head,
  .crew-card-actions,
  .sec-head {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    justify-content: space-between;
  }

  .actor-filters,
  .crew-card-actions {
    justify-content: flex-start;
  }

  .batch-bar {
    justify-content: flex-start;
  }

  .batch-reason {
    flex: 1;
    min-width: 180px;
    padding: 4px 8px;
    font-size: 12px;
  }

  .hub-body {
    max-height: 58dvh;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .section-block,
  .apr-list,
  .grants-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .apr-row {
    background: var(--bg-panel);
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px 12px;
  }

  .apr-row-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 8px;
  }

  .crew-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
    gap: 8px;
  }

  .crew-card {
    background: var(--bg-panel);
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px 12px;
  }

  .crew-leases {
    font-size: 11.5px;
    color: var(--plan);
    word-break: break-all;
  }

  .grant-row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    font-size: 12px;
  }

  .muted {
    font-size: 12px;
    color: var(--text-muted);
  }
</style>
