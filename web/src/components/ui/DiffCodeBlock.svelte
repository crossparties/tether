<script lang="ts">
  let {
    diff,
    maxLines = 0,
    maxHeight = '220px',
  }: {
    diff: string;
    maxLines?: number;
    maxHeight?: string;
  } = $props();

  const allLines = $derived(diff ? diff.split('\n') : []);
  const visibleLines = $derived(maxLines > 0 ? allLines.slice(0, maxLines) : allLines);
  const truncatedCount = $derived(maxLines > 0 ? Math.max(0, allLines.length - maxLines) : 0);
</script>

{#if allLines.length > 0}
  <pre class="ui-diff mono pane-scroll" style:max-height={maxHeight}>{#each visibleLines as line}<span class:dadd={line.startsWith('+') && !line.startsWith('+++')} class:ddel={line.startsWith('-') && !line.startsWith('---')} class:dhunk={line.startsWith('@@')}>{line + '\n'}</span>{/each}{#if truncatedCount > 0}<span class="dtrunc">… {truncatedCount} more lines truncated …</span>{/if}</pre>
{/if}

<style>
  .ui-diff {
    margin: 0;
    padding: 8px 10px;
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    font-size: 12px;
    line-height: 1.45;
    white-space: pre;
    overflow-x: auto;
  }

  .dadd {
    color: var(--rw);
  }

  .ddel {
    color: var(--danger);
  }

  .dhunk {
    color: var(--crew);
  }

  .dtrunc {
    color: var(--text-muted);
    font-style: italic;
  }
</style>
