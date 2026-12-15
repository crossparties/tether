<script lang="ts">
  import Icon from '../Icon.svelte';

  let {
    loaded,
    total,
    hasMore,
    loading = false,
    direction = 'more',
    itemLabel = 'items',
    compact = false,
    onload,
  }: {
    loaded: number;
    total: number;
    hasMore: boolean;
    loading?: boolean;
    direction?: 'older' | 'more';
    itemLabel?: string;
    compact?: boolean;
    onload: () => void;
  } = $props();

  const remaining = $derived(Math.max(0, total - loaded));
  const visible = $derived(hasMore || (total > 0 && loaded < total));
  const buttonText = $derived.by(() => {
    if (loading) {
      return direction === 'older' ? `Loading older ${itemLabel}…` : `Loading more ${itemLabel}…`;
    }
    const suffix = remaining > 0 ? ` (${remaining} remaining)` : '';
    return direction === 'older'
      ? `Load older ${itemLabel}${suffix}`
      : `Load more ${itemLabel}${suffix}`;
  });
</script>

{#if visible}
  <div
    class="pg-bar"
    class:pg-older={direction === 'older'}
    class:pg-compact={compact}
    role="navigation"
    aria-label={direction === 'older' ? `Load older ${itemLabel}` : `Load more ${itemLabel}`}
  >
    {#if !compact && total > 0}
      <span class="pg-count mono">Showing {loaded} of {total} {itemLabel}</span>
    {/if}
    <button
      type="button"
      class="btn btn-sm pg-btn"
      disabled={loading}
      aria-busy={loading}
      onclick={onload}
    >
      <Icon name={direction === 'older' ? 'arrow-up' : 'chevron-down'} size={13} />
      <span>{buttonText}</span>
    </button>
  </div>
{/if}

<style>
  .pg-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-soft);
    border: 1px solid var(--border);
  }

  .pg-older {
    justify-content: center;
    margin-bottom: 10px;
  }

  .pg-compact {
    padding: 4px 6px;
    gap: 6px;
    background: transparent;
    border: none;
  }

  .pg-count {
    font-size: 11px;
    color: var(--text-muted);
  }

  .pg-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    color: var(--text);
  }
</style>
