<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { isDestructiveCommandText } from '../lib/safety';
  import { app } from '../lib/store.svelte';
  import type { PendingApproval } from '../lib/types';
  import Icon from './Icon.svelte';
  import ApprovalDecisionBar from './shared/ApprovalDecisionBar.svelte';
  import ApprovalItemMeta from './shared/ApprovalItemMeta.svelte';
  import DiffCodeBlock from './ui/DiffCodeBlock.svelte';

  let { item }: { item: PendingApproval } = $props();
  let reason = $state('');
  let busy = $state(false);
  let err = $state('');

  const diffText = $derived(item.full_preview || item.preview || '');
  const isDestructive = $derived(item.tool === 'run_command' && isDestructiveCommandText(item.command));

  async function decide(verdict: 'once' | 'folder' | 'session' | 'reject', submittedReason = reason) {
    if (busy) return;
    if (isDestructive && (verdict === 'folder' || verdict === 'session')) return;
    busy = true;
    err = '';
    try {
      await app.submitApproval(item.id, verdict, verdict === 'reject' ? submittedReason : '');
      reason = '';
    } catch (ex) {
      err = ex instanceof Error ? ex.message : 'Approval submission failed';
    } finally {
      busy = false;
    }
  }

  function onShortcutKeydown(e: KeyboardEvent) {
    if (app.approvalHubOpen || app.commandPaletteOpen || app.projectPickerOpen) return;
    const active = document.activeElement as HTMLElement | null;
    const isEditable = Boolean(
      active &&
        (active.tagName === 'INPUT' ||
          active.tagName === 'TEXTAREA' ||
          active.tagName === 'SELECT' ||
          active.isContentEditable)
    );
    if (isEditable) return;
    if (e.altKey && e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      decide('once');
    } else if (e.altKey && e.shiftKey && e.key === 'Enter' && !isDestructive) {
      e.preventDefault();
      decide('folder');
    } else if (e.altKey && e.key === 'Backspace') {
      e.preventDefault();
      decide('reject');
    }
  }

  onMount(() => {
    window.addEventListener('keydown', onShortcutKeydown);
  });
  onDestroy(() => {
    window.removeEventListener('keydown', onShortcutKeydown);
  });
</script>

<div class="approval card">
  <div class="apr-head">
    <ApprovalItemMeta {item} showReason={false} />
    <button class="btn btn-sm" type="button" onclick={() => app.openApprovalHub('all')}>
      <Icon name="shield" size={14} />
      <span>
        {app.pendingApprovals.length > 1
          ? `Review All (${app.pendingApprovals.length})`
          : 'Approval Hub'}
      </span>
    </button>
  </div>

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

  {#if diffText}
    <DiffCodeBlock diff={diffText} maxLines={60} maxHeight="180px" />
  {/if}

  {#if err}
    <div class="apr-err">{err}</div>
  {/if}

  <ApprovalDecisionBar
    {item}
    {busy}
    bind:reason
    showSession={true}
    showKbd={true}
    ondecide={(verdict, r) => decide(verdict, r)}
  />
</div>

<style>
  .approval {
    border-color: var(--danger);
    background: var(--bg-surface);
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 12px;
  }

  .apr-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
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

  .apr-err {
    color: var(--danger);
    font-size: 12px;
  }
</style>
