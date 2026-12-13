<script lang="ts">
  import { renderMarkdown } from '../../lib/markdown';
  import { app } from '../../lib/store.svelte';
  import { groupTimelineEntries } from '../../lib/timeline';
  import ClarificationCard from '../ClarificationCard.svelte';
  import Icon from '../Icon.svelte';
  import QuickSetupCard from '../QuickSetupCard.svelte';

  let {
    hasProviderReady,
    isProjectReady,
    onpickStarter,
  }: {
    hasProviderReady: boolean;
    isProjectReady: boolean;
    onpickStarter: (prompt: string, triggerAutocomplete?: boolean) => void;
  } = $props();

  let feedEl: HTMLDivElement | undefined = $state();
  let stickyBottom = $state(true);

  const displayTimeline = $derived.by(() => groupTimelineEntries(app.timeline));
  const streamSignature = $derived.by(() => {
    const last = app.timeline[app.timeline.length - 1];
    return `${app.timeline.length}:${last?.content?.length ?? 0}:${last?.reasoning?.length ?? 0}`;
  });

  function onFeedScroll() {
    if (!feedEl) return;
    stickyBottom = feedEl.scrollHeight - feedEl.scrollTop - feedEl.clientHeight < 64;
  }

  $effect(() => {
    streamSignature;
    if (feedEl && stickyBottom) {
      queueMicrotask(() => {
        if (feedEl && stickyBottom) feedEl.scrollTop = feedEl.scrollHeight;
      });
    }
  });
</script>

<div class="chat-feed pane-scroll" bind:this={feedEl} onscroll={onFeedScroll}>
  <div class="chat-col" class:centered={!app.drawerOpen}>
    {#if app.timeline.length === 0}
      <div class="welcome">
        {#if !hasProviderReady || !isProjectReady}
          <QuickSetupCard />
        {/if}

        <div class="welcome-head">
          <span class="pill pill-main">Tether Workspace</span>
          <span class="pill" class:pill-plan={app.mode === 'plan'} class:pill-rw={app.mode === 'code'}>
            {app.mode === 'plan'
              ? 'Plan Mode (Read-Only)'
              : app.mode === 'review'
                ? 'Review Mode'
                : 'Code Mode (Undo Protected)'}
          </span>
        </div>

        <p class="welcome-sub">
          Start with a task below, or type <code>@</code> to attach files and <code>/</code> for commands.
        </p>

        <div class="starter-grid">
          <button
            type="button"
            class="starter-card"
            onclick={() => onpickStarter('Explain the overall architecture and key files in this project.')}
          >
            <strong>Explain Project Architecture</strong>
            <span>Map out modules, entry points, and how data flows.</span>
          </button>

          <button
            type="button"
            class="starter-card"
            onclick={() => {
              app.switchMode('plan');
              onpickStarter('Create a step-by-step plan in .tether/PLAN.md for ');
            }}
          >
            <strong>Plan a Feature Safely</strong>
            <span>Switch to read-only Plan mode before changing any code.</span>
          </button>

          <button
            type="button"
            class="starter-card"
            onclick={() => onpickStarter('Review the recent changes for bugs, security risks, or missing tests.')}
          >
            <strong>Review Recent Changes</strong>
            <span>Check edge cases, safety checks, and test coverage.</span>
          </button>

          <button
            type="button"
            class="starter-card"
            onclick={() => onpickStarter('@', true)}
          >
            <strong>Attach Specific Files (@file)</strong>
            <span>Focus the agent on exact files in your workspace.</span>
          </button>
        </div>
      </div>
    {:else}
      {#each displayTimeline as entry (entry.kind === 'tool-group' ? entry.id : entry.item.id)}
        {#if entry.kind === 'tool-group'}
          <details class="tool-group">
            <summary class="tool-sum">
              <Icon name="terminal" size={13} />
              <span>
                {entry.items.length === 1
                  ? `Tool result (${entry.items[0].toolCallId || '1 step'})`
                  : `Ran ${entry.items.length} tool steps`}
              </span>
            </summary>
            <div class="tg-list">
              {#each entry.items as titem (titem.id)}
                <div class="tg-item">
                  <div class="mono tg-id">{titem.toolCallId || 'tool'}</div>
                  <pre class="tool-pre mono">{titem.content}</pre>
                </div>
              {/each}
            </div>
          </details>
        {:else}
          {@const item = entry.item}
          {#if item.kind === 'condensation'}
            <details class="condense-card">
              <summary class="condense-sum">
                <span class="condense-chev" aria-hidden="true">
                  <Icon name="chevron-right" size={13} />
                </span>
                <span class="condense-label">{item.noticeKind || 'Context compacted'}</span>
                {#if item.content}
                  <span class="condense-toggle-open">Show summary</span>
                  <span class="condense-toggle-close">Hide summary</span>
                {/if}
              </summary>
              {#if item.content}
                <div class="condense-body md-body">{@html renderMarkdown(item.content)}</div>
              {/if}
            </details>
          {:else if item.kind === 'notice'}
            <div class="divider-badge">
              <span class="pill pill-guarded">
                {item.noticeKind}
              </span>
              {#if item.content}
                <span class="div-text">{item.content}</span>
              {/if}
            </div>
          {:else if item.kind === 'paused'}
            <div class="msg card msg-paused" role="status">
              <div class="paused-head">
                <span class="pill pill-guarded">Paused</span>
                {#if item.pauseMeta?.tool}
                  <code class="mono paused-tool">{item.pauseMeta.tool}</code>
                {/if}
                {#if item.pauseMeta?.repeat}
                  <span class="muted num">{item.pauseMeta.repeat}×</span>
                {/if}
              </div>
              <div class="paused-body">{item.content}</div>
              {#if item.pauseMeta?.hint}
                <div class="paused-hint">{item.pauseMeta.hint}</div>
              {/if}
              <div class="err-acts">
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={app.turnActive}
                  onclick={() => app.sendChat('continue')}
                >
                  Lanjutkan
                </button>
              </div>
            </div>
          {:else if item.kind === 'error'}
            {@const lastUser = [...app.timeline].reverse().find((m) => m.kind === 'user')?.content ?? ''}
            <div class="msg card msg-err" role="alert">
              <div class="err-body"><strong>Error:</strong> {item.content}</div>
              <div class="err-acts">
                {#if lastUser}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={app.turnActive}
                    onclick={() => app.sendChat(lastUser)}
                  >
                    Retry
                  </button>
                {/if}
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={app.turnActive}
                  onclick={() => app.sendChat('continue')}
                >
                  Continue
                </button>
              </div>
            </div>
          {:else}
            <div class="msg" class:user={item.kind === 'user'} class:assistant={item.kind === 'assistant'}>
              <div class="msg-head">
                <span
                  class="pill"
                  class:pill-main={item.kind === 'user'}
                  class:pill-crew={item.kind === 'assistant'}
                >
                  {item.kind === 'user' ? 'You' : 'Tether'}
                </span>
                {#if item.streaming}
                  <span class="pill pill-rw">{app.turnActivity?.detail || 'Thinking…'}</span>
                {/if}
              </div>

              {#if item.reasoning}
                <details class="thought" open={item.streaming}>
                  <summary>Thinking process</summary>
                  <div class="thought-body">{item.reasoning}</div>
                </details>
              {/if}

              {#if item.content}
                <div class="md-body">{@html renderMarkdown(item.content)}</div>
              {/if}

              {#if !entry.hideToolBadges && item.toolCalls && item.toolCalls.length > 0}
                <div class="tc-row">
                  {#each item.toolCalls as tc (tc.id)}
                    <code class="pill pill-muted mono">{tc.function.name}</code>
                  {/each}
                </div>
              {/if}

              {#if item.clarifications && item.clarifications.length > 0}
                <ClarificationCard questions={item.clarifications} />
              {/if}
            </div>
          {/if}
        {/if}
      {/each}
    {/if}
  </div>
</div>

<style>
  .chat-feed {
    flex: 1;
    padding: 14px 16px;
  }

  .chat-col {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .chat-col.centered {
    max-width: 820px;
    margin: 0 auto;
  }

  .welcome {
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 12px 0;
  }

  .welcome-head {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .welcome-sub {
    margin: 0;
    font-size: 13px;
    color: var(--text-subtle);
  }

  .starter-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
    gap: 8px;
  }

  .starter-card {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 4px;
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    color: var(--text);
    text-align: left;
    font-size: 12.5px;
    transition: border-color var(--transition-fast), background var(--transition-fast);
  }

  .starter-card:hover {
    border-color: var(--accent);
    background: var(--bg-elevated);
  }

  .starter-card span {
    font-size: 12px;
    color: var(--text-subtle);
    line-height: 1.4;
  }

  .msg {
    padding: 10px 12px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-subtle);
    background: var(--bg-surface);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .msg.user {
    border-left: 3px solid var(--accent);
    background: var(--bg-elevated);
  }

  .msg.assistant {
    border-left: 3px solid var(--crew);
  }

  .msg-err {
    border-color: var(--danger);
    color: var(--danger);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .msg-paused {
    border-color: var(--guarded);
    border-left: 3px solid var(--guarded);
    background: var(--bg-elevated);
    color: var(--text);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .paused-head {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .paused-tool {
    font-size: 12px;
    color: var(--text);
  }

  .paused-body {
    font-size: 13px;
    color: var(--text);
  }

  .paused-hint {
    font-size: 12px;
    color: var(--text-subtle);
  }

  .err-acts {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
  }

  .msg-head {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .tool-group {
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    padding: 6px 10px;
  }

  .tool-sum {
    cursor: pointer;
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12px;
    color: var(--text-subtle);
  }

  .tg-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-top: 8px;
  }

  .tg-item {
    border-top: 1px solid var(--border-subtle);
    padding-top: 6px;
  }

  .tg-id {
    font-size: 12px;
    color: var(--text-muted);
    margin-bottom: 4px;
  }

  .tool-pre {
    margin: 0;
    font-size: 12px;
    white-space: pre-wrap;
    max-height: 200px;
    overflow-y: auto;
    color: var(--text-subtle);
  }

  .thought {
    font-size: 12px;
    color: var(--text-subtle);
  }

  .thought-body {
    margin-top: 4px;
    padding: 6px 8px;
    background: var(--bg-panel);
    border-radius: var(--radius-sm);
    white-space: pre-wrap;
    font-size: 12px;
  }

  .tc-row {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
  }

  .condense-card {
    padding: 4px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-panel);
    border: 1px solid var(--border-subtle);
    font-size: 12px;
    color: var(--text-subtle);
  }

  .condense-sum {
    cursor: pointer;
    display: flex;
    align-items: center;
    gap: 6px;
    list-style: none;
    border-radius: 4px;
    padding: 2px 0;
  }

  .condense-sum:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }

  .condense-sum::-webkit-details-marker {
    display: none;
  }

  .condense-chev {
    display: inline-flex;
    align-items: center;
    color: var(--text-muted);
    transition: transform var(--transition-fast);
  }

  .condense-card[open] .condense-chev {
    transform: rotate(90deg);
  }

  .condense-label {
    color: var(--text-subtle);
    font-weight: 500;
  }

  .condense-toggle-open,
  .condense-toggle-close {
    margin-left: auto;
    font-size: 12px;
    color: var(--text-muted);
  }

  .condense-toggle-close,
  .condense-card[open] .condense-toggle-open {
    display: none;
  }

  .condense-card[open] .condense-toggle-close {
    display: inline;
  }

  .condense-body {
    margin-top: 8px;
    padding-top: 8px;
    border-top: 1px solid var(--border-subtle);
    max-height: 280px;
    overflow-y: auto;
    font-size: 12.5px;
    color: var(--text);
  }

  .divider-badge {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 4px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-panel);
    border: 1px dashed var(--border-subtle);
    font-size: 12px;
    color: var(--text-subtle);
  }

  .div-text {
    white-space: pre-wrap;
    word-break: break-word;
  }
</style>
