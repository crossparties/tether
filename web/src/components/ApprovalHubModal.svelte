<script lang="ts">
  import { apiFetch } from '../lib/api';
  import { app } from '../lib/store.svelte';
  import type { ApprovalGrant, CrewSession, PendingApproval } from '../lib/types';

  let expandedIds = $state<Record<string, boolean>>({});
  let rejectReasons = $state<Record<string, string>>({});
  let batchReason = $state('');
  let busy = $state(false);
  let grants = $state<ApprovalGrant[]>([]);
  let showGrants = $state(false);

  const activeCrews = $derived(app.crews.filter((c) => c.status === 'active'));

  const actorGroups = $derived.by(() => {
    const counts: Record<string, { id: string; label: string; count: number; isCrew: boolean }> = {
      all: { id: 'all', label: 'All Actors', count: app.pendingApprovals.length, isCrew: false },
      main: { id: 'main', label: 'Main Agent', count: 0, isCrew: false },
    };
    for (const c of app.crews) {
      counts[c.id] = {
        id: c.id,
        label: `Crew [${c.name}]`,
        count: 0,
        isCrew: true,
      };
    }
    for (const p of app.pendingApprovals) {
      const aid = p.actor_id || 'main';
      if (!counts[aid]) {
        counts[aid] = {
          id: aid,
          label: p.actor_name || aid,
          count: 0,
          isCrew: aid !== 'main',
        };
      }
      counts[aid].count++;
    }
    return Object.values(counts).filter((g) => g.id === 'all' || g.id === 'main' || g.count > 0 || activeCrews.some((c) => c.id === g.id));
  });

  const filteredApprovals = $derived.by(() => {
    const f = app.approvalHubFilter;
    if (!f || f === 'all') return app.pendingApprovals;
    return app.pendingApprovals.filter((p) => (p.actor_id || 'main') === f);
  });

  function close() {
    app.approvalHubOpen = false;
  }

  function toggleDiff(id: string) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  async function decideOne(item: PendingApproval, verdict: 'once' | 'folder' | 'session' | 'reject') {
    if (busy) return;
    busy = true;
    try {
      const r = verdict === 'reject' ? (rejectReasons[item.id] ?? '').trim() : '';
      await app.submitApproval(item.id, verdict, r);
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Approval action failed', 'error');
    } finally {
      busy = false;
    }
  }

  async function decideFiltered(verdict: 'once' | 'folder' | 'session' | 'reject') {
    if (busy || filteredApprovals.length === 0) return;
    busy = true;
    try {
      const f = app.approvalHubFilter;
      if (!f || f === 'all') {
        await app.submitBatchApprovals(verdict, { all: true, reason: verdict === 'reject' ? batchReason : '' });
      } else {
        await app.submitBatchApprovals(verdict, { actorId: f, reason: verdict === 'reject' ? batchReason : '' });
      }
      batchReason = '';
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Batch approval failed', 'error');
    } finally {
      busy = false;
    }
  }

  async function loadGrants() {
    const res = await apiFetch<{ grants: ApprovalGrant[] }>('/api/v1/grants').catch(() => null);
    if (res) grants = res.grants ?? [];
  }

  async function revokeAllGrants() {
    await apiFetch('/api/v1/grants', { method: 'DELETE' });
    grants = [];
    app.notify('Revoked all standing session grants', 'info');
  }

  async function abortCrew(crew: CrewSession) {
    await apiFetch(`/api/v1/crews/${encodeURIComponent(crew.id)}/abort`, { method: 'POST', body: '{}' });
    await Promise.all([app.refreshCrews(), app.refreshApprovals()]);
    app.notify(`Aborted Crew [${crew.name}]`, 'warn');
  }

  async function releaseCrewLock(crew: CrewSession) {
    await apiFetch(`/api/v1/crews/${encodeURIComponent(crew.id)}/release-lock`, { method: 'POST', body: '{}' });
    await Promise.all([app.refreshCrews(), app.refreshMounts()]);
    app.notify(`Released lease lock for Crew [${crew.name}]`, 'info');
  }

  function inspectCrew(crew: CrewSession) {
    app.activeView = 'chat';
    app.chatSubTab = crew.id;
    close();
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.preventDefault();
      close();
    }
  }

  $effect(() => {
    if (app.approvalHubOpen && showGrants) {
      loadGrants();
    }
  });
</script>

{#if app.approvalHubOpen}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="hub-backdrop" onclick={close} onkeydown={onKeydown}>
    <!-- svelte-ignore a11y_click_events_have_key_events -->
    <div class="hub-modal card" onclick={(e) => e.stopPropagation()}>
      <!-- Header -->
      <div class="hub-head">
        <div class="hub-title">
          <span class="pill pill-warn num">{app.pendingApprovals.length} Pending</span>
          <strong>Approval & Crew Control Hub</strong>
          <span class="muted">Main Agent auto-approves routine non-critical actions; critical/escalated requests appear here.</span>
        </div>
        <div class="hub-head-btns">
          <button class="btn btn-sm" onclick={() => app.refreshApprovals()}>Refresh</button>
          <button class="btn btn-sm" onclick={() => (showGrants = !showGrants)}>
            {showGrants ? 'Hide Standing Grants' : 'Standing Grants'}
          </button>
          <button class="btn btn-sm" onclick={close}>Close <span class="kbd">ESC</span></button>
        </div>
      </div>

      <!-- Actor / Crew Filter Pills + Batch Action Bar -->
      <div class="hub-toolbar">
        <div class="actor-filters">
          {#each actorGroups as g (g.id)}
            <button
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
            <button class="btn btn-sm btn-success" disabled={busy} onclick={() => decideFiltered('once')}>
              ✓ Approve All Once ({filteredApprovals.length})
            </button>
            <button class="btn btn-sm btn-crew" disabled={busy} onclick={() => decideFiltered('folder')}>
              Allow All Folders / Prefixes
            </button>
            <input
              class="input batch-reason"
              type="text"
              placeholder="Batch reject reason (optional)…"
              bind:value={batchReason}
            />
            <button class="btn btn-sm btn-danger" disabled={busy} onclick={() => decideFiltered('reject')}>
              ✕ Reject All ({filteredApprovals.length})
            </button>
          </div>
        {/if}
      </div>

      <div class="hub-body pane-scroll">
        <!-- Pending Approvals List -->
        <div class="section-block">
          <div class="sec-head">
            <strong>Pending Approval Requests ({filteredApprovals.length})</strong>
            <span class="muted">Click any item's Diff button to inspect the proposed change before deciding.</span>
          </div>

          {#if filteredApprovals.length === 0}
            <div class="empty-box">
              No pending approval requests for this filter. Non-critical reads, test runs, and delegated Crew workspace edits are auto-approved by Main Agent.
            </div>
          {:else}
            <div class="apr-list">
              {#each filteredApprovals as item, idx (item.id)}
                {@const diffText = item.full_preview || item.preview || ''}
                {@const diffLines = diffText ? diffText.split('\n').slice(0, 80) : []}
                {@const isExpanded = expandedIds[item.id] ?? (filteredApprovals.length === 1 || idx === 0)}
                <div class="apr-row card">
                  <div class="apr-row-top">
                    <div class="apr-row-meta">
                      <span class="mono muted num">#{idx + 1}</span>
                      <span
                        class="pill"
                        class:pill-crew={(item.actor_id && item.actor_id !== 'main') || item.force_ask}
                        class:pill-main={!item.actor_id || item.actor_id === 'main'}
                      >
                        {item.actor_name || (item.force_ask ? 'Crew Worker' : 'Main Agent')}
                      </span>
                      <span
                        class="pill"
                        class:pill-danger={item.risk === 'high'}
                        class:pill-guarded={item.risk !== 'high'}
                      >
                        {(item.risk || 'guarded').toUpperCase()}
                      </span>
                      <code class="mono apr-tool">{item.tool}</code>
                      <span class="mono apr-target">{item.path || item.command || item.label}</span>
                      {#if item.batch_total && item.batch_total > 1}
                        <span class="pill pill-plan num">Batch {item.batch_index}/{item.batch_total}</span>
                      {/if}
                    </div>

                    <div class="apr-row-btns">
                      {#if diffLines.length > 0}
                        <button class="btn btn-sm" onclick={() => toggleDiff(item.id)}>
                          {isExpanded ? 'Hide Diff' : `Diff (${diffLines.length}L)`}
                        </button>
                      {/if}
                      <button class="btn btn-sm btn-success" disabled={busy} onclick={() => decideOne(item, 'once')}>
                        Once
                      </button>
                      <button
                        class="btn btn-sm btn-crew"
                        disabled={busy}
                        title={item.scope_hint ? `Always allow ${item.scope_hint}` : 'Allow folder / command prefix'}
                        onclick={() => decideOne(item, 'folder')}
                      >
                        Folder / Prefix
                      </button>
                      <button class="btn btn-sm btn-warn" disabled={busy} onclick={() => decideOne(item, 'session')}>
                        Session
                      </button>
                      <input
                        class="input row-reason"
                        type="text"
                        placeholder="Reject guidance…"
                        value={rejectReasons[item.id] ?? ''}
                        oninput={(e) => {
                          rejectReasons = { ...rejectReasons, [item.id]: (e.currentTarget as HTMLInputElement).value };
                        }}
                        onkeydown={(e) => {
                          if (e.key === 'Enter') {
                            e.preventDefault();
                            decideOne(item, 'reject');
                          }
                        }}
                      />
                      <button class="btn btn-sm btn-danger" disabled={busy} onclick={() => decideOne(item, 'reject')}>
                        Reject
                      </button>
                    </div>
                  </div>

                  {#if item.reason || item.scope_hint}
                    <div class="apr-row-sub">
                      {#if item.reason}<span>{item.reason}</span>{/if}
                      {#if item.scope_hint}
                        <span>• Standing scope: <code>{item.scope_hint}</code></span>
                      {/if}
                    </div>
                  {/if}

                  {#if isExpanded && diffLines.length > 0}
                    <pre class="apr-diff pane-scroll">{#each diffLines as line}<span class="dline" class:dadd={line.startsWith('+') && !line.startsWith('+++')} class:ddel={line.startsWith('-') && !line.startsWith('---')} class:dhunk={line.startsWith('@@')}>{line + '\n'}</span>{/each}</pre>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </div>

        <!-- Active & Recent Crew Workers Section -->
        <div class="section-block">
          <div class="sec-head">
            <strong>Crew Workers & File Leases ({app.crews.length})</strong>
            <span class="muted">Jump to a Crew transcript, release file lease locks, or abort a worker.</span>
          </div>

          {#if app.crews.length === 0}
            <div class="empty-box">No Crew workers spawned in this thread yet.</div>
          {:else}
            <div class="crew-grid">
              {#each app.crews as c (c.id)}
                {@const waitingCount = app.pendingApprovals.filter((p) => p.actor_id === c.id).length}
                <div class="crew-card card">
                  <div class="crew-card-head">
                    <span class="pill pill-crew">Crew [{c.name}]</span>
                    <span
                      class="pill"
                      class:pill-danger={waitingCount > 0 || c.status === 'aborted'}
                      class:pill-rw={waitingCount === 0 && c.status === 'active'}
                    >
                      {waitingCount > 0 ? `⏸ ${waitingCount} Awaiting Approval` : c.status}
                    </span>
                    {#if c.purpose_category}
                      <span class="pill pill-muted">{c.purpose_category}</span>
                    {/if}
                  </div>

                  {#if c.lease_files && c.lease_files.length > 0}
                    <div class="crew-leases mono">
                      Leases: {c.lease_files.join(', ')}
                    </div>
                  {/if}

                  <div class="crew-card-actions">
                    <button class="btn btn-sm btn-primary" onclick={() => inspectCrew(c)}>
                      Open Transcript
                    </button>
                    {#if waitingCount > 0}
                      <button
                        class="btn btn-sm btn-success"
                        disabled={busy}
                        onclick={() => app.submitBatchApprovals('once', { actorId: c.id })}
                      >
                        Approve Crew ({waitingCount})
                      </button>
                    {/if}
                    {#if c.lease_files && c.lease_files.length > 0 && c.status === 'active'}
                      <button class="btn btn-sm btn-warn" onclick={() => releaseCrewLock(c)}>
                        Release Lock
                      </button>
                    {/if}
                    {#if c.status === 'active'}
                      <button class="btn btn-sm btn-danger" onclick={() => abortCrew(c)}>
                        Abort
                      </button>
                    {/if}
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        {#if showGrants}
          <div class="section-block">
            <div class="sec-head">
              <strong>Active Standing Session Grants ({grants.length})</strong>
              {#if grants.length > 0}
                <button class="btn btn-sm btn-danger" onclick={revokeAllGrants}>Revoke All Grants</button>
              {/if}
            </div>
            {#if grants.length === 0}
              <div class="empty-box">No standing folder or command-prefix grants recorded.</div>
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
            {/if}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .hub-backdrop {
    position: fixed;
    inset: 0;
    z-index: 95;
    background: rgba(17, 17, 27, 0.72);
    display: flex;
    justify-content: center;
    align-items: flex-start;
    padding: 5vh 16px;
  }
  .hub-modal {
    width: min(1040px, 100%);
    max-height: 88dvh;
    display: flex;
    flex-direction: column;
    padding: 0;
    border-color: var(--border);
    box-shadow: var(--shadow);
    overflow: hidden;
    background: var(--base);
  }
  .hub-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 12px 16px;
    background: var(--crust);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }
  .hub-title {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .hub-head-btns {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .hub-toolbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 10px 16px;
    background: var(--mantle);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }
  .actor-filters,
  .batch-bar {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .batch-reason {
    width: 190px;
    padding: 4px 8px;
    font-size: 12px;
  }
  .hub-body {
    flex: 1;
    min-height: 0;
    padding: 14px 16px;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .section-block {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }
  .empty-box {
    padding: 12px;
    border-radius: var(--radius-sm);
    background: var(--mantle);
    border: 1px dashed var(--border-subtle);
    color: var(--subtext);
    font-size: 12.5px;
  }
  .apr-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .apr-row {
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--surface0);
    border-color: var(--border-subtle);
  }
  .apr-row-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .apr-row-meta,
  .apr-row-btns {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .apr-tool {
    color: var(--main);
    font-weight: 600;
  }
  .apr-target {
    color: var(--plan);
    font-size: 12.5px;
    word-break: break-all;
  }
  .row-reason {
    width: 140px;
    padding: 3px 7px;
    font-size: 11.5px;
  }
  .apr-row-sub {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    font-size: 11.5px;
    color: var(--subtext);
  }
  .apr-diff {
    margin: 0;
    padding: 8px 10px;
    max-height: 200px;
    background: var(--mantle);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    font-size: 11.5px;
    line-height: 1.45;
  }
  .dadd { color: var(--rw); }
  .ddel { color: var(--danger); }
  .dhunk { color: var(--border); }
  .crew-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
    gap: 8px;
  }
  .crew-card {
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--surface0);
  }
  .crew-card-head,
  .crew-card-actions {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .crew-leases {
    font-size: 11.5px;
    color: var(--subtext);
  }
  .grants-list {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .grant-row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    background: var(--mantle);
    border-radius: var(--radius-sm);
    font-size: 12px;
  }
  .muted {
    color: var(--subtext);
    font-size: 12px;
  }
</style>
