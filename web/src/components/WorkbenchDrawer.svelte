<script lang="ts">
  import { app } from '../lib/store.svelte';
  import type { WorkbenchTab } from '../lib/types';
  import Icon from './Icon.svelte';
  import DiffsTab from './workbench/DiffsTab.svelte';
  import FilesTab from './workbench/FilesTab.svelte';
  import PlannerTab from './workbench/PlannerTab.svelte';
  import PreviewTab from './workbench/PreviewTab.svelte';
  import UsageTab from './workbench/UsageTab.svelte';

  const baseTabs: Array<{ id: WorkbenchTab; label: string }> = [
    { id: 'files', label: 'Files' },
    { id: 'diffs', label: 'Changes' },
    { id: 'planner', label: 'Plan' },
    { id: 'terminal', label: 'Terminal' },
    { id: 'preview', label: 'Preview' },
  ];

  let pendingTodos = $derived(
    app.todosPendingTotal || app.todos.filter((t) => t.Status !== 'completed').length
  );

  let visibleTabs = $derived.by(() => {
    const base = [...baseTabs];
    if (app.workbenchTab === 'usage' && !base.some((t) => t.id === 'usage')) {
      base.push({ id: 'usage', label: 'Usage' });
    }
    return base;
  });

  let effectiveTab = $derived.by<WorkbenchTab>(() =>
    app.workbenchTab === 'todos' ? 'planner' : app.workbenchTab
  );
</script>

<aside class="drawer" aria-label="Workspace Panel">
  <div class="drawer-tabs">
    <div class="tab-strip" role="tablist" aria-label="Workspace Sections">
      {#each visibleTabs as tab}
        <button
          type="button"
          class="tab-btn"
          class:active={effectiveTab === tab.id}
          role="tab"
          aria-selected={effectiveTab === tab.id}
          onclick={() => (app.workbenchTab = tab.id)}
        >
          <span>{tab.label}</span>
          {#if tab.id === 'planner' && pendingTodos > 0}
            <span class="tab-badge">{pendingTodos}</span>
          {/if}
        </button>
      {/each}
    </div>
    <button
      type="button"
      class="btn btn-ghost btn-icon"
      title="Close workspace panel (Ctrl+B)"
      aria-label="Close workspace panel"
      onclick={() => (app.drawerOpen = false)}
    >
      <Icon name="close" size={14} />
    </button>
  </div>

  <div class="drawer-body">
    {#if effectiveTab === 'files'}
      <FilesTab />
    {:else if effectiveTab === 'diffs'}
      <DiffsTab />
    {:else if effectiveTab === 'planner'}
      <PlannerTab />
    {:else if effectiveTab === 'terminal'}
      {#await import('./workbench/TerminalTab.svelte')}
        <div class="lazy-note">Loading terminal…</div>
      {:then { default: TerminalTab }}
        <TerminalTab />
      {/await}
    {:else if effectiveTab === 'usage'}
      <UsageTab />
    {:else if effectiveTab === 'preview'}
      <PreviewTab />
    {/if}
  </div>
</aside>

<style>
  .drawer {
    display: flex;
    flex-direction: column;
    height: 100%;
    background: var(--bg-panel);
    min-width: 0;
  }

  .drawer-tabs {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 0 10px 0 12px;
    border-bottom: 1px solid var(--border-subtle);
    background: var(--bg-surface);
    flex-shrink: 0;
  }

  .tab-strip {
    display: flex;
    align-items: center;
    gap: 4px;
    overflow-x: auto;
    min-width: 0;
  }

  .tab-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    padding: 10px 10px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    border-bottom: 2px solid transparent;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    white-space: nowrap;
    border-radius: 0;
    min-height: 40px;
  }

  .tab-btn:hover {
    color: var(--text);
  }

  .tab-btn.active {
    color: var(--accent);
    border-bottom-color: var(--accent);
    font-weight: 600;
  }

  .tab-badge {
    font-size: 10.5px;
    padding: 1px 6px;
    border-radius: 999px;
    background: var(--accent-soft);
    color: var(--accent);
    font-family: var(--font-mono);
  }

  .drawer-body {
    flex: 1;
    min-height: 0;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    padding: 12px;
  }

  .lazy-note {
    padding: 20px;
    font-size: 12.5px;
    color: var(--text-muted);
  }
</style>
