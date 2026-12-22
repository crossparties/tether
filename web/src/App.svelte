<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import AuthGate from './components/AuthGate.svelte';
  import Icon from './components/Icon.svelte';
  import ProviderModelFields from './components/shared/ProviderModelFields.svelte';
  import SegmentedTabs, { type TabItem } from './components/ui/SegmentedTabs.svelte';
  import { apiFetch } from './lib/api';
  import { app } from './lib/store.svelte';
  import type { GovernanceMode } from './lib/types';
  import ChatWorkspace from './views/ChatWorkspace.svelte';

  let quickProvider = $state('');
  let quickModel = $state('');
  let switchingModel = $state(false);

  $effect(() => {
    if (app.modelPopoverOpen) {
      untrack(() => {
        quickProvider = app.project?.provider || app.setupStatus?.active_provider || '';
        quickModel = app.project?.model || app.setupStatus?.active_model || '';
      });
    }
  });

  async function applyQuickModel(e: Event) {
    e.preventDefault();
    if (!quickProvider || switchingModel) return;
    switchingModel = true;
    try {
      await apiFetch('/api/v1/settings', {
        method: 'PUT',
        body: JSON.stringify({
          provider: quickProvider,
          model: quickModel.trim() || undefined,
        }),
      });
      await app.refreshStatusLight();
      app.modelPopoverOpen = false;
      app.notify(`Active model set to ${quickProvider}/${quickModel || 'default'}`, 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to switch model', 'error');
    } finally {
      switchingModel = false;
    }
  }

  function onGlobalKeydown(e: KeyboardEvent) {
    const activeEl = document.activeElement as HTMLElement | null;
    const inTerminal = Boolean(activeEl?.closest('.xterm'));

    if ((e.ctrlKey || e.metaKey) && e.key === '`') {
      e.preventDefault();
      app.closePopovers();
      app.activeView = 'chat';
      app.drawerOpen = true;
      app.workbenchTab = 'terminal';
      return;
    }
    if (inTerminal) {
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      app.closePopovers();
      app.commandPaletteOpen = !app.commandPaletteOpen;
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'o') {
      e.preventDefault();
      app.closePopovers();
      app.projectPickerOpen = !app.projectPickerOpen;
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'b') {
      e.preventDefault();
      app.closePopovers();
      app.activeView = 'chat';
      app.drawerOpen = !app.drawerOpen;
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && e.key.toLowerCase() === 'a') {
      e.preventDefault();
      app.closePopovers();
      app.approvalHubOpen = !app.approvalHubOpen;
      return;
    }
    if (e.key === 'Escape' && !e.defaultPrevented) {
      if (app.commandPaletteOpen) {
        e.preventDefault();
        app.commandPaletteOpen = false;
        return;
      }
      if (app.approvalHubOpen) {
        e.preventDefault();
        app.approvalHubOpen = false;
        return;
      }
      if (app.projectPickerOpen) {
        e.preventDefault();
        app.projectPickerOpen = false;
        return;
      }
      if (app.usagePopoverOpen || app.modelPopoverOpen) {
        e.preventDefault();
        app.closePopovers();
        return;
      }
      if (app.btwOpen) {
        e.preventDefault();
        app.btwOpen = false;
        return;
      }
      const isEditable =
        activeEl &&
        (activeEl.tagName === 'INPUT' ||
          activeEl.tagName === 'TEXTAREA' ||
          activeEl.tagName === 'SELECT' ||
          activeEl.isContentEditable);
      if (isEditable && activeEl) {
        activeEl.blur();
        return;
      }
      if (app.activeView !== 'chat') {
        e.preventDefault();
        app.activeView = 'chat';
      }
    }
  }

  function handleWindowClick(e: MouseEvent) {
    if (!app.modelPopoverOpen && !app.usagePopoverOpen) return;
    if (e.target instanceof Element && e.target.closest('.pop-anchor')) return;
    app.modelPopoverOpen = false;
    app.usagePopoverOpen = false;
  }

  onMount(() => {
    window.addEventListener('keydown', onGlobalKeydown);
    window.addEventListener('click', handleWindowClick);
    app.init();
  });

  onDestroy(() => {
    window.removeEventListener('keydown', onGlobalKeydown);
    window.removeEventListener('click', handleWindowClick);
    app.disconnectSSE();
  });

  const wsName = $derived.by(() => {
    const w = app.project?.workspace ?? app.session?.workspace ?? '';
    if (!w) return 'workspace';
    const parts = w.split('/').filter(Boolean);
    return parts[parts.length - 1] || w;
  });

  const pressurePct = $derived(Math.round((app.tokens?.main?.context_pressure ?? 0) * 100));
  const cachePct = $derived(Math.round((app.tokens?.main?.cache_hit_ratio ?? 0) * 100));
  const ctxWindow = $derived(app.telemetry?.context_window || app.tokens?.context_window || 128000);
  const lastTurnTok = $derived(app.tokens?.main?.last_turn_tokens ?? 0);
  const savedTokensEst = $derived(app.telemetry?.saved_tokens_est ?? 0);
  const latestAnatomy = $derived(app.telemetry?.latest_anatomy);
  const anatomyTotal = $derived(
    latestAnatomy
      ? latestAnatomy.sys +
          latestAnatomy.repomap +
          latestAnatomy.tools +
          latestAnatomy.chat +
          latestAnatomy.tool_out +
          latestAnatomy.condense
      : 0
  );
  const activeProv = $derived(app.project?.provider || app.setupStatus?.active_provider || '');
  const activeModel = $derived(app.project?.model || app.setupStatus?.active_model || '');
  const hasProviderReady = $derived(app.hasProviderReady);
  const modeTabs: TabItem[] = [
    { id: 'plan', label: 'Plan', tone: 'plan', tip: 'Read-only planning: blocks code edits until you switch to Code' },
    { id: 'code', label: 'Code', tone: 'rw', tip: 'Read-write coding with automatic Undo snapshots' },
    { id: 'review', label: 'Review', tone: 'crew', tip: 'Read-only audit mode' },
  ];
</script>

{#if app.bootstrapping}
  <div class="boot">
    <span class="pill pill-main">Tether v0.4.0</span>
    <span>Connecting to local workspace…</span>
  </div>
{:else if app.authRequired}
  <AuthGate />
{:else}
  <div class="shell">
    <header class="topbar">
      <div class="tb-left">
        <button
          type="button"
          class="brand-btn"
          onclick={() => (app.activeView = 'chat')}
          title="Return to Main Chat"
        >
          <span class="brand">Tether</span>
        </button>

        <button
          type="button"
          class="btn btn-sm ws-btn"
          aria-label={`Switch project folder (${wsName})`}
          onclick={() => {
            app.closePopovers();
            app.projectPickerOpen = true;
          }}
          title={app.project?.workspace ? `Workspace: ${app.project.workspace} (Ctrl+O)` : 'Switch Workspace (Ctrl+O)'}
        >
          <Icon name="folder" size={14} />
          <span class="mono">{wsName}</span>
          {#if app.project?.branch}
            <span class="branch">({app.project.branch})</span>
          {/if}
        </button>

        <SegmentedTabs
          items={modeTabs}
          value={app.mode}
          ariaLabel="Workspace safety mode"
          compact={true}
          onchange={(id) => app.switchMode(id as GovernanceMode)}
        />

        {#if !hasProviderReady}
          <button
            type="button"
            class="btn btn-sm btn-warn"
            onclick={() => app.openSettings('models')}
            title="Configure an AI provider key to start chatting"
          >
            <Icon name="alert" size={14} />
            <span>Set up AI Key</span>
          </button>
        {:else}
          <div class="pop-anchor">
            <button
              type="button"
              class="btn btn-sm model-btn"
              onclick={() => {
                app.usagePopoverOpen = false;
                app.modelPopoverOpen = !app.modelPopoverOpen;
              }}
              title="Switch active AI provider or model"
            >
              <span class="mono model-lbl">{activeProv}/{activeModel || 'default'}</span>
              <Icon name="chevron-down" size={13} />
            </button>

            {#if app.modelPopoverOpen}
              <form class="popover card" onsubmit={applyQuickModel}>
                <div class="pop-head">
                  <strong>Quick Model Switcher</strong>
                  <button
                    type="button"
                    class="btn btn-sm btn-ghost"
                    onclick={() => (app.modelPopoverOpen = false)}
                    aria-label="Close model switcher"
                  >
                    <Icon name="close" size={14} />
                  </button>
                </div>
                <ProviderModelFields
                  presets={app.setupStatus?.presets ?? []}
                  bind:provider={quickProvider}
                  bind:model={quickModel}
                  idPrefix="quick"
                  stacked={true}
                />
                <div class="pop-acts">
                  <button type="button" class="btn btn-sm" onclick={() => app.openSettings('models')}>
                    Manage Keys…
                  </button>
                  <button type="submit" class="btn btn-sm btn-primary" disabled={switchingModel}>
                    {switchingModel ? 'Applying…' : 'Apply'}
                  </button>
                </div>
              </form>
            {/if}
          </div>
        {/if}
      </div>

      <div class="tb-right">
        {#if app.pendingApprovals.length > 0}
          <button
            type="button"
            class="btn btn-sm btn-warn num"
            onclick={() => app.openApprovalHub('all')}
            title="Review pending approvals (Ctrl+Shift+A)"
          >
            <Icon name="shield" size={14} />
            <span>{app.pendingApprovals.length} Pending</span>
          </button>
        {/if}

        <div class="pop-anchor">
          <button
            type="button"
            class="btn btn-sm num"
            onclick={() => {
              app.modelPopoverOpen = false;
              const nextOpen = !app.usagePopoverOpen;
              app.usagePopoverOpen = nextOpen;
              if (nextOpen) void app.refreshTelemetry(false);
            }}
            title="Context pressure & prompt cache hit ratio"
          >
            <span class:warn-pct={pressurePct >= 72}>{pressurePct}% ctx</span>
            <span class="dot-sep">·</span>
            <span class="cache-pct">{cachePct}% hit</span>
          </button>

          {#if app.usagePopoverOpen}
            <div class="popover popover-summary card">
              <div class="pop-head">
                <strong>Context &amp; Cache Summary</strong>
                <button
                  type="button"
                  class="btn btn-sm btn-ghost"
                  onclick={() => (app.usagePopoverOpen = false)}
                  aria-label="Close usage panel"
                >
                  <Icon name="close" size={14} />
                </button>
              </div>
              <div class="pop-summary-body">
                <div class="sum-kpis">
                  <div class="sum-kpi">
                    <span class="muted-sm">Context</span>
                    <strong class="num" class:warn-pct={pressurePct >= 72}>{pressurePct}%</strong>
                  </div>
                  <div class="sum-kpi">
                    <span class="muted-sm">Cache Hit</span>
                    <strong class="num cache-pct">{cachePct}%</strong>
                  </div>
                  <div class="sum-kpi">
                    <span class="muted-sm">Re-reads Saved</span>
                    <strong class="num cache-pct">~{savedTokensEst.toLocaleString()}</strong>
                  </div>
                </div>
                <div class="sum-bar-track" title={`${lastTurnTok.toLocaleString()} / ${ctxWindow.toLocaleString()} tokens`}>
                  <div class="sum-bar-fill" class:warn={pressurePct >= 72} style:width={`${Math.min(100, pressurePct)}%`}></div>
                </div>
                <div class="muted-sm num">
                  Last turn: {lastTurnTok.toLocaleString()} / {ctxWindow.toLocaleString()} tok
                  {#if anatomyTotal > 0}
                    • Map ~{latestAnatomy!.repomap} · Tools ~{latestAnatomy!.tools} · Out ~{latestAnatomy!.tool_out}
                  {/if}
                </div>
              </div>
              <div class="pop-acts">
                <button
                  type="button"
                  class="btn btn-sm btn-warn"
                  disabled={app.compacting || app.turnActive}
                  onclick={() => app.compactNow()}
                >
                  {app.compacting ? 'Compacting…' : 'Compact Now'}
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => {
                    app.usagePopoverOpen = false;
                    app.activeView = 'chat';
                    app.drawerOpen = true;
                    app.workbenchTab = 'usage';
                    void app.refreshTelemetry(true);
                  }}
                >
                  Open Full Observatory
                </button>
              </div>
            </div>
          {/if}
        </div>

        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            app.closePopovers();
            app.commandPaletteOpen = true;
          }}
          title="Command Palette (Ctrl+K)"
        >
          <Icon name="search" size={14} />
          <span class="kbd">Ctrl+K</span>
        </button>

        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={app.activeView === 'chat' && app.drawerOpen}
          onclick={() => {
            if (app.activeView !== 'chat') {
              app.activeView = 'chat';
              app.drawerOpen = true;
            } else {
              app.drawerOpen = !app.drawerOpen;
            }
          }}
          title="Toggle Workspace Panel (Ctrl+B)"
        >
          <Icon name="file" size={14} />
          <span>{app.activeView === 'chat' && app.drawerOpen ? 'Hide Panel' : 'Workspace'}</span>
        </button>

        <button
          type="button"
          class="btn btn-sm btn-icon"
          onclick={() => app.toggleTheme()}
          aria-label={app.theme === 'mocha' ? 'Switch to Light theme' : 'Switch to Dark theme'}
          title={app.theme === 'mocha' ? 'Switch to Light theme' : 'Switch to Dark theme'}
        >
          <Icon name={app.theme === 'mocha' ? 'sun' : 'moon'} size={15} />
        </button>

        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={app.activeView === 'settings'}
          onclick={() => {
            app.closePopovers();
            app.activeView = app.activeView === 'settings' ? 'chat' : 'settings';
          }}
          title="Settings, AI Keys, MCP & System"
        >
          <Icon name="settings" size={14} />
          <span>Settings</span>
        </button>

        <span
          class="sse-dot"
          class:online={app.sseConnected}
          title={app.sseConnected ? 'Live connection active' : 'Reconnecting…'}
        ></span>
      </div>
    </header>

    <main class="main-area">
      {#key app.workspaceId}
        {#if app.activeView === 'settings'}
          {#await import('./views/SettingsView.svelte')}
            <div class="boot"><span>Loading settings…</span></div>
          {:then { default: SettingsView }}
            <SettingsView />
          {/await}
        {:else}
          <ChatWorkspace />
        {/if}
      {/key}
    </main>
  </div>

  {#if app.approvalHubOpen}
    {#await import('./components/ApprovalHubModal.svelte') then { default: ApprovalHubModal }}
      <ApprovalHubModal />
    {/await}
  {/if}

  {#if app.commandPaletteOpen}
    {#await import('./components/CommandPalette.svelte') then { default: CommandPalette }}
      <CommandPalette />
    {/await}
  {/if}

  {#if app.projectPickerOpen}
    {#await import('./components/ProjectPicker.svelte') then { default: ProjectPicker }}
      <ProjectPicker />
    {/await}
  {/if}

  {#if app.toast}
    <div
      class="toast card"
      class:err={app.toast.kind === 'error'}
      class:warn={app.toast.kind === 'warn'}
      class:ok={app.toast.kind === 'success'}
    >
      {app.toast.text}
    </div>
  {/if}
{/if}

<style>
  .boot {
    height: 100dvh;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    color: var(--text-subtle);
  }

  .shell {
    height: 100dvh;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 5px 12px;
    min-height: 44px;
    background: var(--bg-panel);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
    z-index: 30;
  }

  .tb-left,
  .tb-right {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .brand-btn {
    border: none;
    background: transparent;
    padding: 2px 4px;
    min-height: 28px;
    display: inline-flex;
    align-items: center;
  }

  .brand {
    font-weight: 800;
    letter-spacing: 0.02em;
    color: var(--accent);
    font-size: 14px;
  }

  .ws-btn {
    max-width: 220px;
    overflow: hidden;
  }

  .branch {
    color: var(--subtext);
    font-size: 12px;
  }

  .model-btn {
    max-width: 210px;
  }

  .model-lbl {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .warn-pct {
    color: var(--danger);
    font-weight: 700;
  }

  .cache-pct {
    color: var(--rw);
    font-weight: 600;
  }

  .dot-sep {
    color: var(--text-muted);
  }

  .sse-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--danger);
    display: inline-block;
    flex-shrink: 0;
  }

  .sse-dot.online {
    background: var(--rw);
  }

  .pop-anchor {
    position: relative;
  }

  .popover {
    position: absolute;
    top: calc(100% + 6px);
    right: 0;
    z-index: 80;
    width: 300px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    border-color: var(--border);
    box-shadow: var(--shadow);
  }

  .tb-left .popover {
    left: 0;
    right: auto;
  }

  .popover-summary {
    width: min(370px, 90vw);
  }

  .pop-head,
  .pop-acts {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
  }

  .pop-summary-body {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .sum-kpis {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
  }

  .sum-kpi {
    background: var(--mantle);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    padding: 6px 8px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .muted-sm {
    color: var(--muted);
    font-size: 11px;
  }

  .sum-bar-track {
    height: 7px;
    background: var(--mantle);
    border-radius: 999px;
    overflow: hidden;
    border: 1px solid var(--border-subtle);
  }

  .sum-bar-fill {
    height: 100%;
    background: var(--main);
    transition: width 200ms ease;
  }

  .sum-bar-fill.warn {
    background: var(--danger);
  }

  .main-area {
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .toast {
    position: fixed;
    right: 16px;
    top: 56px;
    z-index: 110;
    pointer-events: none;
    padding: 8px 14px;
    border-color: var(--border);
    box-shadow: var(--shadow);
    font-size: 12.5px;
    max-width: min(440px, calc(100vw - 32px));
  }

  .toast.ok {
    border-color: var(--rw);
    color: var(--rw);
  }

  .toast.warn {
    border-color: var(--guarded);
    color: var(--guarded);
  }

  .toast.err {
    border-color: var(--danger);
    color: var(--danger);
  }
</style>
