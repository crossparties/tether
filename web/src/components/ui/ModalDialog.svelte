<script lang="ts">
  import { onDestroy, untrack, type Snippet } from 'svelte';

  let {
    open,
    title = '',
    subtitle = '',
    ariaLabel = '',
    maxWidth = '640px',
    focusFirstSelector = '',
    onclose,
    headerActions,
    children,
    footer,
  }: {
    open: boolean;
    title?: string;
    subtitle?: string;
    ariaLabel?: string;
    maxWidth?: string;
    focusFirstSelector?: string;
    onclose: () => void;
    headerActions?: Snippet;
    children: Snippet;
    footer?: Snippet;
  } = $props();

  let dialogEl = $state<HTMLDivElement | undefined>(undefined);
  let previousFocus: HTMLElement | null = null;
  let wasOpen = false;

  const FOCUSABLE_SEL =
    'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

  function restoreFocus() {
    const prev = previousFocus;
    previousFocus = null;
    if (prev && typeof prev.focus === 'function') {
      queueMicrotask(() => prev.focus());
    }
  }

  $effect(() => {
    if (open && !wasOpen) {
      wasOpen = true;
      untrack(() => {
        if (typeof document !== 'undefined') {
          previousFocus = document.activeElement as HTMLElement | null;
        }
      });
      queueMicrotask(() => {
        if (!dialogEl) return;
        const target = focusFirstSelector
          ? dialogEl.querySelector<HTMLElement>(focusFirstSelector)
          : null;
        (target ?? dialogEl).focus();
      });
    } else if (!open && wasOpen) {
      wasOpen = false;
      untrack(restoreFocus);
    }
  });

  onDestroy(restoreFocus);

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      onclose();
      return;
    }
    if (e.key === 'Tab' && dialogEl) {
      const nodes = Array.from(dialogEl.querySelectorAll<HTMLElement>(FOCUSABLE_SEL)).filter(
        (el) => el.offsetParent !== null || el === document.activeElement
      );
      if (nodes.length === 0) {
        e.preventDefault();
        dialogEl.focus();
        return;
      }
      const first = nodes[0];
      const last = nodes[nodes.length - 1];
      if (e.shiftKey) {
        if (document.activeElement === first || document.activeElement === dialogEl) {
          e.preventDefault();
          last.focus();
        }
      } else if (document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
    }
  }
</script>

{#if open}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="ui-backdrop" onclick={onclose} onkeydown={onKeydown}>
    <div
      bind:this={dialogEl}
      class="ui-dialog card"
      style:max-width={maxWidth}
      role="dialog"
      aria-modal="true"
      aria-label={ariaLabel || title || 'Dialog'}
      tabindex="-1"
      onclick={(e) => e.stopPropagation()}
      onkeydown={onKeydown}
    >
      {#if title}
        <div class="ui-dialog-head">
          <div class="ui-dialog-title">
            <h3>{title}</h3>
            {#if subtitle}
              <span class="ui-dialog-sub">{subtitle}</span>
            {/if}
          </div>
          <div class="ui-dialog-acts">
            {#if headerActions}
              {@render headerActions()}
            {/if}
            <button type="button" class="btn btn-sm" onclick={onclose}>
              Close <span class="kbd">ESC</span>
            </button>
          </div>
        </div>
      {/if}

      <div class="ui-dialog-body">
        {@render children()}
      </div>

      {#if footer}
        <div class="ui-dialog-foot">
          {@render footer()}
        </div>
      {/if}
    </div>
  </div>
{/if}

<style>
  .ui-backdrop {
    position: fixed;
    inset: 0;
    background: rgba(17, 17, 27, 0.68);
    backdrop-filter: blur(4px);
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding: clamp(24px, 6vh, 64px) 16px 24px;
    z-index: 90;
  }

  .ui-dialog {
    width: min(100%, 640px);
    max-height: calc(100vh - 64px);
    display: flex;
    flex-direction: column;
    gap: 12px;
    box-shadow: var(--shadow);
    border-color: var(--border-strong);
    outline: none;
  }

  .ui-dialog-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }

  .ui-dialog-title h3 {
    margin: 0;
    font-size: 15px;
  }

  .ui-dialog-sub {
    display: block;
    margin-top: 2px;
    font-size: 12px;
    color: var(--text-muted);
  }

  .ui-dialog-acts,
  .ui-dialog-foot {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 8px;
    flex-wrap: wrap;
  }

  .ui-dialog-body {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
</style>
