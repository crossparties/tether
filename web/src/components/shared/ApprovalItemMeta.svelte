<script lang="ts">
  import { isDestructiveCommandText } from '../../lib/safety';
  import type { PendingApproval } from '../../lib/types';
  import Icon from '../Icon.svelte';

  let {
    item,
    index,
    showReason = true,
  }: {
    item: PendingApproval;
    index?: number;
    showReason?: boolean;
  } = $props();

  const isDestructive = $derived(item.tool === 'run_command' && isDestructiveCommandText(item.command));
</script>

<div class="apr-meta-wrap">
  <div class="apr-meta-row">
    {#if index !== undefined}
      <span class="mono muted num">#{index + 1}</span>
    {/if}
    <span
      class="pill"
      class:pill-crew={(item.actor_id && item.actor_id !== 'main') || item.force_ask}
      class:pill-main={!item.actor_id || item.actor_id === 'main'}
    >
      {item.actor_name || (item.force_ask ? 'Crew Worker' : 'Main Agent')}
    </span>
    <span
      class="pill"
      class:pill-danger={item.risk === 'high' || isDestructive}
      class:pill-guarded={item.risk !== 'high' && !isDestructive}
    >
      {isDestructive ? 'DESTRUCTIVE' : (item.risk || 'guarded').toUpperCase()}
    </span>
    <code class="mono apr-tool">{item.tool}</code>
    <span class="mono apr-target">{item.path || item.command || item.label}</span>
    {#if item.batch_total && item.batch_total > 1}
      <span class="pill pill-plan num">Batch {item.batch_index}/{item.batch_total}</span>
    {/if}
  </div>

  {#if showReason}
    {#if isDestructive}
      <div class="apr-why apr-dest-warn">
        <Icon name="alert" size={14} />
        <span>Destructive command — exact one-shot approval only (cannot use folder/prefix or session grants).</span>
      </div>
    {:else if item.reason || item.scope_hint}
      <div class="apr-why">
        {#if item.reason}<span>{item.reason}</span>{/if}
        {#if item.scope_hint}
          <span class="apr-scope">Standing scope: <code>{item.scope_hint}</code></span>
        {/if}
      </div>
    {/if}
  {/if}
</div>

<style>
  .apr-meta-wrap {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }

  .apr-meta-row {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    flex-wrap: wrap;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }

  .apr-tool {
    color: var(--accent);
    font-weight: 600;
  }

  .apr-target {
    color: var(--plan);
    word-break: break-all;
    font-size: 12px;
  }

  .apr-why {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    font-size: 12px;
    color: var(--text-subtle);
  }

  .apr-dest-warn {
    color: var(--danger);
    font-weight: 500;
  }

  .apr-scope code {
    color: var(--text);
  }
</style>
