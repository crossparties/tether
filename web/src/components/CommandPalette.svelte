<script lang="ts">
  import { app } from '../lib/store.svelte';
  import type { SettingsTab, WorkbenchTab } from '../lib/types';
  import EmptyState from './ui/EmptyState.svelte';
  import ModalDialog from './ui/ModalDialog.svelte';

  interface PaletteItem {
    id: string;
    group: string;
    label: string;
    hint?: string;
    run: () => void | Promise<void>;
  }

  let query = $state('');
  let selectedIdx = $state(0);

  function openTab(tab: WorkbenchTab) {
    app.activeView = 'chat';
    app.drawerOpen = true;
    app.workbenchTab = tab;
    close();
  }

  function openSettingsTab(tab: SettingsTab) {
    app.openSettings(tab);
    close();
  }

  function close() {
    app.commandPaletteOpen = false;
    query = '';
    selectedIdx = 0;
  }

  const allItems = $derived.by((): PaletteItem[] => {
    const base: PaletteItem[] = [
      { id: 'view-chat', group: 'Navigate', label: 'Main Chat Workspace', hint: 'chat', run: () => { app.activeView = 'chat'; close(); } },
      { id: 'view-models', group: 'Settings', label: 'AI Models & API Keys', hint: '/settings', run: () => openSettingsTab('models') },
      { id: 'view-general', group: 'Settings', label: 'General & Workspace Setup', hint: 'settings', run: () => openSettingsTab('general') },
      { id: 'view-mcp', group: 'Engine', label: 'External MCP Servers', hint: '/mcp', run: () => openSettingsTab('mcp') },
      { id: 'view-skills', group: 'Engine', label: 'Agent Skills Editor', hint: '/skills', run: () => openSettingsTab('skills') },
      { id: 'view-safety', group: 'Engine', label: 'Safety Grants & Context Limits', hint: 'safety', run: () => openSettingsTab('safety') },
      { id: 'view-doctor', group: 'Engine', label: 'System Doctor Diagnostics', hint: 'doctor', run: () => openSettingsTab('doctor') },

      { id: 'tab-files', group: 'Panel', label: `Workspace Files (${app.mountsFilesPage.total || (app.mounts?.files?.length ?? 0)} mounted)`, hint: '/files', run: () => { app.filesSubView = 'mounted'; openTab('files'); } },
      { id: 'tab-diffs', group: 'Panel', label: 'Changes & 1-Click Undo', hint: '/changes', run: () => openTab('diffs') },
      { id: 'tab-planner', group: 'Panel', label: 'Plan, Tasks & Decisions', hint: 'plan', run: () => openTab('planner') },
      { id: 'tab-usage', group: 'Panel', label: 'Usage & Process Observatory', hint: '/usage', run: () => { void app.refreshTelemetry(true); openTab('usage'); } },
      { id: 'tab-inspect-db', group: 'Engine', label: 'SQLite & Cache v2 Observatory', hint: '/inspect db', run: () => { void app.refreshTelemetry(true); openTab('usage'); } },
      { id: 'tab-term', group: 'Panel', label: 'Interactive Terminal', hint: 'Ctrl+`', run: () => openTab('terminal') },
      { id: 'tab-preview', group: 'Panel', label: 'HTML Preview', hint: 'preview', run: () => openTab('preview') },

      { id: 'mode-plan', group: 'Mode', label: 'Switch to Plan Mode (Read-only)', hint: '/plan', run: async () => { await app.switchMode('plan'); close(); } },
      { id: 'mode-code', group: 'Mode', label: 'Switch to Code Mode (Read-write)', hint: '/code', run: async () => { await app.switchMode('code'); close(); } },
      { id: 'mode-review', group: 'Mode', label: 'Switch to Review Mode (Audit)', hint: '/review', run: async () => { await app.switchMode('review'); close(); } },

      { id: 'act-undo', group: 'Action', label: 'Undo Last Turn', hint: '/undo', run: async () => { close(); await app.undoLastTurn(); } },
      { id: 'act-approvals', group: 'Action', label: `Pending Approvals (${app.pendingApprovals.length})`, hint: 'Ctrl+Shift+A', run: () => { close(); app.openApprovalHub('all'); } },
      { id: 'act-project', group: 'Action', label: 'Switch Project Workspace', hint: 'Ctrl+O', run: () => { close(); app.projectPickerOpen = true; } },
      { id: 'act-thread', group: 'Action', label: 'Start New Thread', hint: '/new', run: async () => { await app.createThread(); close(); } },
      { id: 'act-btw', group: 'Action', label: 'Toggle Side-Chat (/btw)', hint: '/btw', run: () => { app.btwOpen = !app.btwOpen; close(); } },
      { id: 'act-compact', group: 'Action', label: 'Compact Conversation Context', hint: '/compact', run: async () => { close(); await app.compactNow(); } },
      { id: 'act-theme', group: 'Action', label: `Switch Theme (${app.theme === 'mocha' ? 'Light' : 'Dark'})`, hint: 'theme', run: () => { app.toggleTheme(); close(); } },
    ];

    if (query.trim().length >= 2) {
      for (const uf of (app.mounts?.unmounted_files ?? []).slice(0, 25)) {
        const reasonTag = uf.source === 'auto-secret' || uf.is_builtin ? 'Protected' : uf.matched_pattern || 'Ignored';
        base.push({
          id: `mount-guarded-${uf.rel_path}`,
          group: 'Mount',
          label: `Add (Guarded): ${uf.rel_path}`,
          hint: reasonTag,
          run: async () => {
            close();
            await app.setFileMountMode(uf.rel_path, 'guarded');
          },
        });
        base.push({
          id: `mount-ro-${uf.rel_path}`,
          group: 'Mount',
          label: `Add (Read-Only): ${uf.rel_path}`,
          hint: reasonTag,
          run: async () => {
            close();
            await app.setFileMountMode(uf.rel_path, 'ro');
          },
        });
      }
    }
    return base;
  });

  const filtered = $derived.by(() => {
    const q = query.trim().toLowerCase();
    if (!q) return allItems;
    return allItems.filter(
      (i) => i.label.toLowerCase().includes(q) || (i.hint ?? '').toLowerCase().includes(q) || i.group.toLowerCase().includes(q)
    );
  });

  $effect(() => {
    if (selectedIdx >= filtered.length) {
      selectedIdx = Math.max(0, filtered.length - 1);
    }
  });

  function onNavKeydown(e: KeyboardEvent) {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (filtered.length > 0) selectedIdx = (selectedIdx + 1) % filtered.length;
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (filtered.length > 0) selectedIdx = (selectedIdx - 1 + filtered.length) % filtered.length;
    } else if (e.key === 'Enter') {
      e.preventDefault();
      filtered[selectedIdx]?.run();
    }
  }
</script>

<ModalDialog
  open={app.commandPaletteOpen}
  ariaLabel="Command Palette"
  maxWidth="600px"
  focusFirstSelector=".pal-input"
  onclose={close}
>
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="pal-shell" onkeydown={onNavKeydown}>
    <div class="pal-head">
      <input
        class="input pal-input"
        type="text"
        aria-label="Search commands or files"
        placeholder="Type a command, view, mode, or filename…"
        bind:value={query}
      />
      <button type="button" class="kbd" onclick={close}>ESC</button>
    </div>
    <div class="pal-list pane-scroll">
      {#if filtered.length === 0}
        <EmptyState icon="search" message="No matching command" />
      {:else}
        {#each filtered as item, i (item.id)}
          <button
            type="button"
            class="pal-item"
            class:selected={i === selectedIdx}
            onclick={() => item.run()}
            onmouseenter={() => (selectedIdx = i)}
          >
            <span class="pal-group">{item.group}</span>
            <span class="pal-label">{item.label}</span>
            {#if item.hint}
              <span class="kbd">{item.hint}</span>
            {/if}
          </button>
        {/each}
      {/if}
    </div>
  </div>
</ModalDialog>

<style>
  .pal-shell {
    display: flex;
    flex-direction: column;
    max-height: 66dvh;
    min-height: 0;
  }

  .pal-head {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 0 0 10px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .pal-input {
    border: none;
    background: transparent;
    padding: 4px;
    font-size: 14px;
  }

  .pal-list {
    padding-top: 6px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .pal-item {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    text-align: left;
    min-height: 34px;
    padding: 6px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid transparent;
    background: transparent;
  }

  .pal-item.selected {
    background: var(--bg-elevated);
    border-color: var(--border-subtle);
  }

  .pal-group {
    font-size: 11px;
    text-transform: uppercase;
    color: var(--accent);
    min-width: 72px;
    font-weight: 600;
  }

  .pal-label {
    flex: 1;
    color: var(--text);
  }
</style>
