<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon, { type IconName } from '../Icon.svelte';

  let {
    icon,
    message,
    hint = '',
    actions,
  }: {
    icon?: IconName;
    message: string;
    hint?: string;
    actions?: Snippet;
  } = $props();
</script>

<div class="empty-state ui-empty">
  {#if icon}
    <span class="ui-empty-ico">
      <Icon name={icon} size={18} />
    </span>
  {/if}
  <div class="ui-empty-msg">{message}</div>
  {#if hint}
    <div class="ui-empty-hint">{hint}</div>
  {/if}
  {#if actions}
    <div class="ui-empty-acts">
      {@render actions()}
    </div>
  {/if}
</div>

<style>
  .ui-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 6px;
  }

  .ui-empty-ico {
    color: var(--text-muted);
    display: inline-flex;
  }

  .ui-empty-msg {
    font-size: 13px;
    color: var(--text-muted);
  }

  .ui-empty-hint {
    font-size: 12px;
    color: var(--text-subtle);
  }

  .ui-empty-acts {
    margin-top: 4px;
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
  }
</style>
