<script lang="ts">
  export interface TabItem {
    id: string;
    label: string;
    badge?: number | string;
    tip?: string;
    tone?: 'default' | 'plan' | 'rw' | 'crew';
  }

  let {
    items,
    value,
    ariaLabel = 'Tabs',
    compact = false,
    onchange,
  }: {
    items: ReadonlyArray<TabItem>;
    value: string;
    ariaLabel?: string;
    compact?: boolean;
    onchange: (id: string) => void;
  } = $props();
</script>

<div class="ui-seg" class:compact role="tablist" aria-label={ariaLabel}>
  {#each items as item (item.id)}
    <button
      type="button"
      class="ui-seg-btn"
      class:active={value === item.id}
      class:plan={item.tone === 'plan' && value === item.id}
      class:rw={item.tone === 'rw' && value === item.id}
      class:crew={item.tone === 'crew' && value === item.id}
      role="tab"
      aria-selected={value === item.id}
      title={item.tip}
      onclick={() => onchange(item.id)}
    >
      <span>{item.label}</span>
      {#if item.badge !== undefined && item.badge !== ''}
        <span class="ui-seg-badge num">{item.badge}</span>
      {/if}
    </button>
  {/each}
</div>

<style>
  .ui-seg {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    padding: 2px;
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    flex-wrap: wrap;
  }

  .ui-seg-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    font-size: 12px;
    font-weight: 600;
    padding: 4px 10px;
    min-height: 26px;
    border-radius: 4px;
    display: inline-flex;
    align-items: center;
    gap: 5px;
    transition: background var(--transition-fast), color var(--transition-fast);
  }

  .ui-seg.compact .ui-seg-btn {
    padding: 3px 8px;
    min-height: 24px;
  }

  .ui-seg-btn:hover {
    color: var(--text);
  }

  .ui-seg-btn.active {
    background: var(--accent-soft);
    color: var(--accent);
  }

  .ui-seg-btn.active.rw {
    background: rgba(166, 227, 161, 0.18);
    color: var(--rw);
  }

  .ui-seg-btn.active.plan {
    background: rgba(249, 226, 175, 0.2);
    color: var(--plan);
  }

  .ui-seg-btn.active.crew {
    background: rgba(137, 180, 250, 0.2);
    color: var(--crew);
  }

  :global([data-theme="latte"]) .ui-seg-btn.active.rw {
    background: var(--bg-surface);
    box-shadow: inset 0 0 0 1px rgba(21, 97, 39, 0.35);
  }

  :global([data-theme="latte"]) .ui-seg-btn.active.plan {
    background: var(--bg-surface);
    box-shadow: inset 0 0 0 1px rgba(146, 64, 14, 0.35);
  }

  :global([data-theme="latte"]) .ui-seg-btn.active.crew {
    background: rgba(29, 78, 216, 0.12);
  }

  .ui-seg-badge {
    font-size: 11px;
    padding: 0 5px;
    border-radius: 999px;
    background: var(--bg-surface);
    color: var(--text-subtle);
  }
</style>
