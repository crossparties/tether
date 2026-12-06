<script lang="ts">
  import { isDestructiveCommandText } from '../../lib/safety';
  import type { PendingApproval } from '../../lib/types';
  import Icon from '../Icon.svelte';

  let {
    item,
    busy = false,
    compact = false,
    showSession = false,
    showKbd = false,
    reason = $bindable(''),
    ondecide,
  }: {
    item: PendingApproval;
    busy?: boolean;
    compact?: boolean;
    showSession?: boolean;
    showKbd?: boolean;
    reason?: string;
    ondecide: (verdict: 'once' | 'folder' | 'session' | 'reject', reason: string) => void;
  } = $props();

  const isDestructive = $derived(item.tool === 'run_command' && isDestructiveCommandText(item.command));
</script>

<div class="apr-bar" class:compact>
  <div class="apr-allow">
    <button
      type="button"
      class="btn btn-sm btn-success"
      disabled={busy}
      onclick={() => ondecide('once', '')}
      title="Approve once (Alt+Enter)"
    >
      <Icon name="check" size={14} />
      <span>{compact ? 'Once' : 'Approve Once'}</span>
      {#if showKbd}
        <span class="kbd">Alt+Enter</span>
      {/if}
    </button>

    {#if !isDestructive}
      <button
        type="button"
        class="btn btn-sm btn-crew"
        disabled={busy}
        title={item.scope_hint ? `Always allow ${item.scope_hint}` : 'Allow folder / command prefix'}
        onclick={() => ondecide('folder', '')}
      >
        <span>{compact ? (item.command ? 'Prefix' : 'Folder') : item.command ? 'Allow Prefix' : 'Allow Folder'}</span>
      </button>

      {#if showSession}
        <button
          type="button"
          class="btn btn-sm btn-warn"
          disabled={busy}
          title="Allow non-destructive actions for this session"
          onclick={() => ondecide('session', '')}
        >
          {compact ? 'Session' : 'Allow Session'}
        </button>
      {/if}
    {/if}
  </div>

  <form
    class="apr-reject"
    onsubmit={(e) => {
      e.preventDefault();
      ondecide('reject', reason.trim());
    }}
  >
    <input
      class="input apr-reason"
      type="text"
      aria-label="Rejection guidance"
      placeholder={compact ? 'Reject guidance…' : 'Reason or guidance if rejecting (optional)…'}
      bind:value={reason}
    />
    <button
      type="submit"
      class="btn btn-sm btn-danger"
      disabled={busy}
      title="Reject action (Alt+Backspace)"
    >
      <Icon name="close" size={14} />
      <span>Reject</span>
    </button>
  </form>
</div>

<style>
  .apr-bar {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
    justify-content: space-between;
  }

  .apr-allow {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }

  .apr-reject {
    display: flex;
    gap: 6px;
    flex: 1;
    min-width: 220px;
  }

  .apr-bar.compact .apr-reject {
    flex: 0 1 240px;
    min-width: 170px;
  }

  .apr-reason {
    padding: 4px 8px;
    font-size: 12px;
  }
</style>
