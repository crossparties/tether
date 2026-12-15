<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from '../components/Icon.svelte';
  import McpSettingsPanel from '../components/settings/McpSettingsPanel.svelte';
  import ModelsKeysPanel from '../components/settings/ModelsKeysPanel.svelte';
  import SkillsSettingsPanel from '../components/settings/SkillsSettingsPanel.svelte';
  import EmptyState from '../components/ui/EmptyState.svelte';
  import PaginationBar from '../components/ui/PaginationBar.svelte';
  import { apiFetch } from '../lib/api';
  import {
    buildOffsetQuery,
    emptyOffsetMeta,
    mergeUniqueByKey,
    refreshWindowLimit,
    type OffsetPageMeta,
  } from '../lib/pagination';
  import { app } from '../lib/store.svelte';
  import type { ApprovalGrant, DoctorReport, SettingsResponse, SettingsTab } from '../lib/types';

  const essentialItems: Array<{ id: SettingsTab; label: string }> = [
    { id: 'models', label: 'AI Models & Keys' },
    { id: 'general', label: 'General & Workspace' },
  ];

  const engineItems: Array<{ id: SettingsTab; label: string }> = [
    { id: 'mcp', label: 'MCP Servers' },
    { id: 'skills', label: 'Agent Skills' },
    { id: 'safety', label: 'Safety & Engine' },
    { id: 'doctor', label: 'System Doctor' },
  ];

  let contextWindow = $state('128000');
  let condenseRatio = $state('0.72');
  let condenseMaxEvents = $state('');
  let maxSteps = $state('0');
  let delegateCriticalDefault = $state(false);
  let saving = $state(false);
  let initBusy = $state(false);

  let grants = $state<ApprovalGrant[]>([]);
  let grantsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let grantsLoadingMore = $state(false);
  let doctorReport = $state<DoctorReport | null>(null);
  let doctorBusy = $state(false);

  async function loadAll() {
    const grantLimit = refreshWindowLimit(grants.length, 30, 200);
    const [setRes, grantsRes] = await Promise.all([
      apiFetch<SettingsResponse>('/api/v1/settings').catch(() => null),
      apiFetch<{ grants: ApprovalGrant[]; page?: OffsetPageMeta }>(
        `/api/v1/grants${buildOffsetQuery({ limit: grantLimit, offset: 0 })}`
      ).catch(() => null),
    ]);
    if (setRes) {
      contextWindow = setRes.project_settings?.context_window ?? String(setRes.context_window ?? 128000);
      condenseRatio = setRes.project_settings?.condense_threshold_ratio ?? '0.72';
      condenseMaxEvents = setRes.project_settings?.condense_max_events ?? '';
      maxSteps = setRes.project_settings?.max_steps ?? '0';
      delegateCriticalDefault =
        Boolean(setRes.global?.delegate_critical_default) ||
        setRes.project_settings?.delegate_critical === 'true';
    }
    if (grantsRes) {
      grants = grantsRes.grants ?? [];
      grantsPage = grantsRes.page ?? { total: grants.length, limit: grantLimit, offset: 0, has_more: false };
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

  onMount(loadAll);

  async function saveEngineSettings(e: Event) {
    e.preventDefault();
    saving = true;
    try {
      await apiFetch('/api/v1/settings', {
        method: 'PUT',
        body: JSON.stringify({
          project_settings: {
            context_window: contextWindow,
            condense_threshold_ratio: condenseRatio,
            condense_max_events: condenseMaxEvents.trim(),
            max_steps: maxSteps,
            delegate_critical: delegateCriticalDefault ? 'true' : 'false',
          },
          global: {
            theme: app.theme,
            delegate_critical_default: delegateCriticalDefault,
          },
        }),
      });
      await app.refreshStatusLight();
      app.notify('Saved Safety & Engine settings.', 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to save settings', 'error');
    } finally {
      saving = false;
    }
  }

  async function setTheme(next: 'mocha' | 'latte') {
    app.applyTheme(next);
    await apiFetch('/api/v1/settings', {
      method: 'PUT',
      body: JSON.stringify({ global: { theme: next } }),
    }).catch(() => {});
  }

  async function initWorkspace() {
    const ws = app.project?.workspace || app.setupStatus?.workspace;
    if (!ws) return;
    initBusy = true;
    try {
      await app.openProject(ws, true);
      app.notify('Workspace initialized for Tether.', 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to initialize workspace', 'error');
    } finally {
      initBusy = false;
    }
  }

  async function revokeGrants() {
    try {
      const res = await apiFetch<{ revoked: number }>('/api/v1/grants', { method: 'DELETE' });
      await loadAll();
      app.notify(`Revoked ${res.revoked} approval grant(s).`, 'info');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to revoke grants', 'error');
    }
  }

  async function runDoctor(fix: boolean) {
    doctorBusy = true;
    try {
      doctorReport = await apiFetch<DoctorReport>('/api/v1/doctor', {
        method: 'POST',
        body: JSON.stringify({ fix }),
      });
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Diagnostics failed', 'error');
    } finally {
      doctorBusy = false;
    }
  }
</script>

<div class="settings-shell">
  <header class="settings-top">
    <button type="button" class="btn btn-sm" onclick={() => (app.activeView = 'chat')}>
      <Icon name="chevron-left" size={14} />
      <span>Back to Chat</span>
    </button>
    <h1>Settings</h1>
  </header>

  <div class="settings-layout">
    <nav class="settings-nav" aria-label="Settings Categories">
      <div class="nav-group">
        <span class="group-label">Essentials</span>
        {#each essentialItems as item (item.id)}
          <button
            type="button"
            class="nav-item"
            class:active={app.settingsTab === item.id}
            onclick={() => (app.settingsTab = item.id)}
          >
            {item.label}
          </button>
        {/each}
      </div>

      <div class="nav-group">
        <span class="group-label">Engine &amp; Diagnostics</span>
        {#each engineItems as item (item.id)}
          <button
            type="button"
            class="nav-item"
            class:active={app.settingsTab === item.id}
            onclick={() => {
              app.settingsTab = item.id;
              if (item.id === 'safety') loadAll();
            }}
          >
            {item.label}
          </button>
        {/each}
      </div>
    </nav>

    <section class="settings-content pane-scroll" aria-label="Settings Panel">
      <div class="content-inner">
        {#if app.settingsTab === 'models'}
          <ModelsKeysPanel />
        {:else if app.settingsTab === 'general'}
          <div class="gen-panel">
            <header class="panel-head">
              <h2>General &amp; Workspace</h2>
              <p class="subtitle">Choose your color theme and active project folder.</p>
            </header>

            <!-- Theme -->
            <section class="card sec">
              <div class="theme-row">
                <div>
                  <div class="sec-title">Color Theme</div>
                  <p class="muted">Offline Catppuccin palettes tuned for readability.</p>
                </div>
                <div class="seg">
                  <button
                    type="button"
                    class="btn btn-sm"
                    class:btn-primary={app.theme === 'mocha'}
                    onclick={() => setTheme('mocha')}
                  >
                    <Icon name="moon" size={13} />
                    <span>Mocha (Dark)</span>
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    class:btn-primary={app.theme === 'latte'}
                    onclick={() => setTheme('latte')}
                  >
                    <Icon name="sun" size={13} />
                    <span>Latte (Light)</span>
                  </button>
                </div>
              </div>
            </section>

            <!-- Active Workspace -->
            <section class="card sec">
              <div class="sec-title">Active Workspace Folder</div>
              <div class="ws-box">
                <div class="ws-info">
                  <code class="mono ws-path">{app.project?.workspace || app.setupStatus?.workspace || 'Not selected'}</code>
                  <div class="ws-pills">
                    {#if app.project?.branch}
                      <span class="pill pill-muted mono">{app.project.branch}</span>
                    {/if}
                    <span class="pill" class:pill-rw={app.project?.has_tether_dir} class:pill-guarded={!app.project?.has_tether_dir}>
                      {app.project?.has_tether_dir ? '.tether/ Ready' : 'Not Initialized'}
                    </span>
                    <span class="pill" class:pill-rw={app.project?.has_ignore_file} class:pill-muted={!app.project?.has_ignore_file}>
                      {app.project?.has_ignore_file ? '.tether/ignore Active' : 'No Ignore File'}
                    </span>
                  </div>
                </div>
                <div class="ws-acts">
                  <button type="button" class="btn btn-sm" onclick={() => (app.projectPickerOpen = true)}>
                    <Icon name="folder" size={13} />
                    <span>Switch Folder</span>
                  </button>
                  {#if !app.project?.has_tether_dir}
                    <button type="button" class="btn btn-sm btn-primary" disabled={initBusy} onclick={initWorkspace}>
                      {initBusy ? 'Initializing…' : 'Initialize Workspace'}
                    </button>
                  {/if}
                  <button type="button" class="btn btn-sm" onclick={() => app.refreshAll()}>Refresh</button>
                </div>
              </div>
            </section>
          </div>
        {:else if app.settingsTab === 'mcp'}
          <McpSettingsPanel />
        {:else if app.settingsTab === 'skills'}
          <SkillsSettingsPanel />
        {:else if app.settingsTab === 'safety'}
          <div class="safety-panel">
            <header class="panel-head">
              <h2>Safety &amp; Engine</h2>
              <p class="subtitle">Manage persistent file/folder approval grants, context budgets, and step limits.</p>
            </header>

            <section class="card sec">
              <div class="sec-head">
                <div>
                  <div class="sec-title">Standing Approval Grants</div>
                  <p class="muted">Folders or tools granted "Approve for Folder" or "Session" access.</p>
                </div>
                <button type="button" class="btn btn-sm btn-danger" onclick={revokeGrants} disabled={grants.length === 0}>
                  Revoke All ({grantsPage.total || grants.length})
                </button>
              </div>
              {#if grants.length === 0}
                <EmptyState icon="shield" message="No active standing grants." hint="Sensitive edits and commands still ask individually." />
              {:else}
                <div class="grant-list">
                  {#each grants as g (g.id)}
                    <div class="grant-row mono">
                      <span class="pill pill-crew">{g.kind}</span>
                      <span>{g.path_scope}</span>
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
            </section>

            <form class="card sec" onsubmit={saveEngineSettings}>
              <div class="sec-title">Context &amp; Execution Parameters</div>
              <div class="frow2">
                <label class="field">
                  <span>Model Context Window (tokens)</span>
                  <input class="input num" type="number" min="4096" max="2000000" bind:value={contextWindow} />
                </label>
                <label class="field">
                  <span>Auto-Compact Ratio (0.30 – 0.90)</span>
                  <input class="input num" type="text" bind:value={condenseRatio} />
                </label>
              </div>

              <div class="frow2">
                <label class="field">
                  <span>Event Safety Net (blank = auto 160 @ ≥35% window)</span>
                  <input
                    class="input num"
                    type="number"
                    min="10"
                    max="500"
                    placeholder="160 (auto)"
                    bind:value={condenseMaxEvents}
                  />
                </label>
                <label class="field">
                  <span>Max Steps per Turn (0 = Unlimited)</span>
                  <input class="input num" type="number" min="0" max="1000" bind:value={maxSteps} />
                </label>
              </div>

              <label class="chk-row">
                <input type="checkbox" bind:checked={delegateCriticalDefault} />
                <span>Require Read-Only Critic review before large multi-file changes</span>
              </label>

              <div>
                <button type="submit" class="btn btn-primary" disabled={saving}>
                  {saving ? 'Saving…' : 'Save Safety & Engine Settings'}
                </button>
              </div>
            </form>
          </div>
        {:else if app.settingsTab === 'doctor'}
          <div class="doc-panel">
            <header class="panel-head">
              <div>
                <h2>System Doctor</h2>
                <p class="subtitle">Check workspace configuration, database health, keys, and local safety checks.</p>
              </div>
              <div class="doc-acts">
                <button type="button" class="btn btn-sm" disabled={doctorBusy} onclick={() => runDoctor(false)}>
                  {doctorBusy ? 'Checking…' : 'Run Diagnostics'}
                </button>
                <button type="button" class="btn btn-sm btn-primary" disabled={doctorBusy} onclick={() => runDoctor(true)}>
                  Auto-Fix Issues
                </button>
              </div>
            </header>

            {#if doctorReport}
              <div class="doc-summary">
                <span class="pill pill-rw num">{doctorReport.passed} passed</span>
                <span class="pill pill-guarded num">{doctorReport.warnings} warnings</span>
                <span class="pill pill-danger num">{doctorReport.failed} failed</span>
              </div>
              <div class="doc-list">
                {#each doctorReport.checks as c (`${c.section}:${c.label}`)}
                  <div class="doc-row card">
                    <span
                      class="pill num"
                      class:pill-rw={c.status === 'pass' || c.status === 'fixed'}
                      class:pill-guarded={c.status === 'warn' || c.status === 'info'}
                      class:pill-danger={c.status === 'fail'}
                    >
                      {c.status}
                    </span>
                    <div class="doc-info">
                      <strong>{c.label}</strong>
                      <div class="mono muted">{c.value}</div>
                    </div>
                  </div>
                {/each}
              </div>
            {:else}
              <EmptyState icon="sliders" message="Ready to inspect system health." hint="Run diagnostics to verify keys, database health, and ignore rules." />
            {/if}
          </div>
        {/if}
      </div>
    </section>
  </div>
</div>

<style>
  .settings-shell {
    height: 100%;
    display: flex;
    flex-direction: column;
    min-height: 0;
    background: var(--bg-base);
  }

  .settings-top {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 10px 18px;
    border-bottom: 1px solid var(--border-subtle);
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .settings-top h1 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
  }

  .settings-layout {
    flex: 1;
    min-height: 0;
    display: grid;
    grid-template-columns: 230px 1fr;
  }

  @media (max-width: 780px) {
    .settings-layout {
      grid-template-columns: 1fr;
      grid-template-rows: auto 1fr;
    }
  }

  .settings-nav {
    border-right: 1px solid var(--border-subtle);
    background: var(--bg-panel);
    padding: 16px 12px;
    display: flex;
    flex-direction: column;
    gap: 20px;
    overflow-y: auto;
  }

  @media (max-width: 780px) {
    .settings-nav {
      border-right: none;
      border-bottom: 1px solid var(--border-subtle);
      flex-direction: row;
      flex-wrap: wrap;
      gap: 10px;
      padding: 10px 12px;
    }
  }

  .nav-group {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .group-label {
    font-size: 11px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: var(--text-subtle);
    padding: 0 8px 4px;
  }

  .nav-item {
    border: none;
    background: transparent;
    color: var(--text-muted);
    text-align: left;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    font-size: 13px;
    font-weight: 500;
    cursor: pointer;
    min-height: 36px;
  }

  .nav-item:hover {
    color: var(--text);
    background: var(--bg-elevated);
  }

  .nav-item.active {
    color: var(--accent);
    background: var(--accent-soft);
    font-weight: 600;
  }

  .settings-content {
    flex: 1;
    min-height: 0;
    padding: 20px 24px 36px;
  }

  .content-inner {
    max-width: 900px;
    margin: 0 auto;
  }

  .gen-panel,
  .safety-panel,
  .doc-panel {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .panel-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    flex-wrap: wrap;
  }

  .panel-head h2 {
    margin: 0;
    font-size: 18px;
  }

  .subtitle,
  .muted {
    margin: 4px 0 0;
    color: var(--text-muted);
    font-size: 13px;
  }

  .sec {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .sec-head,
  .theme-row,
  .ws-box {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    flex-wrap: wrap;
  }

  .sec-title {
    font-size: 14px;
    font-weight: 600;
  }

  .seg,
  .ws-acts,
  .ws-pills,
  .doc-acts,
  .doc-summary {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .ws-info {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }

  .ws-path {
    font-size: 12.5px;
    word-break: break-all;
  }

  .frow2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  @media (max-width: 680px) {
    .frow2 {
      grid-template-columns: 1fr;
    }
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 12.5px;
    color: var(--text-muted);
  }

  .chk-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
  }

  .grant-list,
  .doc-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .grant-row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    font-size: 12px;
  }

  .doc-row {
    padding: 10px 12px;
    display: flex;
    align-items: flex-start;
    gap: 10px;
  }

  .doc-info {
    display: flex;
    flex-direction: column;
    gap: 3px;
  }
</style>
