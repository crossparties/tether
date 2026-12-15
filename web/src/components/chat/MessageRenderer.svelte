<script lang="ts">
  import { parseResponseBlocks } from '../../lib/responseBlocks';
  import type { ChatTimelineItem, ProcessDisplayMode } from '../../lib/types';
  import ClarificationCard from '../ClarificationCard.svelte';
  import Icon from '../Icon.svelte';
  import DiffCodeBlock from '../ui/DiffCodeBlock.svelte';

  let {
    item,
    processMode = 'compact',
  }: {
    item: ChatTimelineItem;
    processMode?: ProcessDisplayMode;
  } = $props();

  let copiedBlockIdx = $state<number | null>(null);

  const blocks = $derived.by(() =>
    parseResponseBlocks({
      content: item.content,
      reasoning: item.reasoning,
      clarifications: item.clarifications,
      streaming: item.streaming,
    })
  );

  async function copyCode(idx: number, code: string) {
    try {
      await navigator.clipboard.writeText(code);
      copiedBlockIdx = idx;
      setTimeout(() => {
        if (copiedBlockIdx === idx) copiedBlockIdx = null;
      }, 1500);
    } catch {
      // Clipboard API unavailable in restricted contexts
    }
  }

  function isSafeMediaURL(raw: string): boolean {
    const s = raw.trim();
    return s.startsWith('https://') || s.startsWith('http://') || s.startsWith('/preview/') || s.startsWith('/api/v1/preview/');
  }
</script>

<div class="mr-stack">
  {#each blocks as block, idx (`${block.type}-${idx}`)}
    {#if block.type === 'thinking'}
      {#if processMode !== 'clean' || block.streaming}
        <details class="thought" open={block.streaming || processMode === 'detailed'}>
          <summary>{block.streaming ? 'Thinking…' : 'Thinking process'}</summary>
          <div class="thought-body">{block.text}</div>
        </details>
      {/if}
    {:else if block.type === 'markdown'}
      <div class="md-body">{@html block.html}</div>
    {:else if block.type === 'code'}
      <div class="rb-code">
        <div class="rb-code-head">
          <span class="mono">{block.lang || 'text'}</span>
          <button
            type="button"
            class="btn btn-sm btn-ghost rb-copy"
            aria-label={`Copy ${block.lang || 'code'} snippet`}
            onclick={() => copyCode(idx, block.code)}
          >
            <Icon name={copiedBlockIdx === idx ? 'check' : 'copy'} size={12} />
            <span>{copiedBlockIdx === idx ? 'Copied' : 'Copy'}</span>
          </button>
        </div>
        <pre class="rb-pre mono"><code>{block.code}</code></pre>
      </div>
    {:else if block.type === 'diff'}
      <DiffCodeBlock diff={block.diff} maxHeight="280px" />
    {:else if block.type === 'callout'}
      <div class="rb-callout tone-{block.tone}" role="note">
        <div class="rb-callout-title">
          <Icon name={block.tone === 'warning' || block.tone === 'caution' ? 'alert' : 'sparkles'} size={13} />
          <span>{block.title}</span>
        </div>
        <div class="md-body rb-callout-body">{@html block.html}</div>
      </div>
    {:else if block.type === 'clarification'}
      <ClarificationCard questions={block.questions} />
    {:else if block.type === 'media' && isSafeMediaURL(block.url)}
      <figure class="rb-media">
        {#if block.kind === 'image'}
          <img src={block.url} alt={block.alt || block.title || 'Generated output'} loading="lazy" />
        {:else}
          <a href={block.url} target="_blank" rel="noopener noreferrer" class="btn btn-sm">
            {block.title || 'Open artifact'}
          </a>
        {/if}
      </figure>
    {/if}
  {/each}
</div>

<style>
  .mr-stack {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
  }

  .thought {
    font-size: 12px;
    color: var(--text-subtle);
  }

  .thought summary {
    cursor: pointer;
    user-select: none;
  }

  .thought-body {
    margin-top: 4px;
    padding: 8px;
    border-radius: var(--radius-sm);
    background: var(--bg-panel);
    white-space: pre-wrap;
    font-family: var(--font-mono);
    font-size: 11.5px;
    max-height: 220px;
    overflow-y: auto;
  }

  .rb-code {
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    background: var(--bg-base);
    overflow: hidden;
  }

  .rb-code-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 4px 10px;
    background: var(--bg-panel);
    border-bottom: 1px solid var(--border-subtle);
    font-size: 11.5px;
    color: var(--text-subtle);
  }

  .rb-copy {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 6px;
    font-size: 11px;
  }

  .rb-pre {
    margin: 0;
    padding: 10px;
    font-size: 12px;
    line-height: 1.5;
    overflow-x: auto;
    color: var(--text);
  }

  .rb-callout {
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-subtle);
    border-left: 3px solid var(--accent);
    background: var(--bg-panel);
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .rb-callout.tone-warning,
  .rb-callout.tone-caution {
    border-left-color: var(--guarded);
  }

  .rb-callout.tone-tip {
    border-left-color: var(--rw);
  }

  .rb-callout-title {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    font-weight: 600;
    color: var(--text);
  }

  .rb-callout-body {
    font-size: 12.5px;
  }

  .rb-media {
    margin: 0;
  }

  .rb-media img {
    max-width: 100%;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-subtle);
  }
</style>
