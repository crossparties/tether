<script lang="ts">
  import {
    applyMentionReplacement,
    filterMountFiles,
    filterSlashCommands,
    parseComposerTrigger,
    type SlashCommandOption,
  } from '../../lib/autocomplete';
  import { app } from '../../lib/store.svelte';
  import Icon from '../Icon.svelte';
  import MentionMenu from '../shared/MentionMenu.svelte';

  let {
    composer = $bindable(''),
    hasProviderReady,
    triggerSync = 0,
  }: {
    composer: string;
    hasProviderReady: boolean;
    triggerSync?: number;
  } = $props();

  let slashQuery = $state<string | null>(null);
  let slashIdx = $state(0);
  let mentionQuery = $state<string | null>(null);
  let mentionIdx = $state(0);

  const latestTurn = $derived(app.diffs?.turns?.[0] ?? null);
  const slashMatches = $derived(slashQuery !== null ? filterSlashCommands(slashQuery) : []);
  const fileMatches = $derived(mentionQuery !== null ? filterMountFiles(app.mounts?.files, mentionQuery) : []);

  export function syncTrigger(val: string) {
    const trig = parseComposerTrigger(val, true);
    if (trig?.kind === 'slash') {
      slashQuery = trig.query;
      slashIdx = 0;
      mentionQuery = null;
    } else if (trig?.kind === 'mention') {
      mentionQuery = trig.query;
      mentionIdx = 0;
      slashQuery = null;
    } else {
      slashQuery = null;
      mentionQuery = null;
    }
  }

  $effect(() => {
    triggerSync;
    if (triggerSync > 0) syncTrigger(composer);
  });

  function insertMention(relPath: string) {
    composer = applyMentionReplacement(composer, relPath);
    mentionQuery = null;
  }

  async function pickSlash(opt: SlashCommandOption) {
    slashQuery = null;
    if (opt.cmd === '/btw') {
      composer = '/btw ';
      return;
    }
    composer = '';
    await app.sendChat(opt.cmd);
  }

  async function submitComposer() {
    const text = composer.trim();
    if (!text) return;
    composer = '';
    mentionQuery = null;
    slashQuery = null;
    await app.sendChat(text);
  }

  function onComposerKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' && (mentionQuery !== null || slashQuery !== null)) {
      e.preventDefault();
      e.stopPropagation();
      mentionQuery = null;
      slashQuery = null;
      return;
    }
    if (slashQuery !== null && slashMatches.length > 0) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        slashIdx = (slashIdx + 1) % slashMatches.length;
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        slashIdx = (slashIdx - 1 + slashMatches.length) % slashMatches.length;
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
        e.preventDefault();
        void pickSlash(slashMatches[slashIdx]);
        return;
      }
    }
    if (mentionQuery !== null && fileMatches.length > 0) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        mentionIdx = (mentionIdx + 1) % fileMatches.length;
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        mentionIdx = (mentionIdx - 1 + fileMatches.length) % fileMatches.length;
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
        e.preventDefault();
        insertMention(fileMatches[mentionIdx].rel_path);
        return;
      }
    }

    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      submitComposer();
    }
  }
</script>

<div class="composer-wrap">
  <div class="chat-col" class:centered={!app.drawerOpen}>
    {#if !app.turnActive && latestTurn && latestTurn.entries.length > 0}
      <div class="undo-strip">
        <span class="undo-info">
          <Icon name="diff" size={14} />
          <span>Latest snapshot: <strong class="num">{latestTurn.entries.length}</strong> file(s) changed</span>
        </span>
        <div class="undo-acts">
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => {
              app.drawerOpen = true;
              app.workbenchTab = 'diffs';
            }}
          >
            View Changes
          </button>
          <button type="button" class="btn btn-sm btn-danger" onclick={() => app.undoLastTurn()}>
            <Icon name="undo" size={13} />
            <span>Undo Last Turn</span>
          </button>
        </div>
      </div>
    {/if}

    {#if app.queuedPrompts.length > 0}
      <div class="queue-bar">
        <span class="pill pill-plan num">Queued ({app.queuedPrompts.length})</span>
        {#each app.queuedPrompts as qp, idx}
          <span class="q-chip">
            <span class="q-txt" title={qp.prompt}>{qp.prompt}</span>
            {#if !app.turnActive}
              <button
                type="button"
                class="q-act q-send"
                onclick={() => app.sendQueuedPromptNow(idx)}
                title="Send now"
                aria-label="Send queued message now"
              >
                <Icon name="play" size={12} />
              </button>
            {/if}
            <button
              type="button"
              class="q-act q-del"
              onclick={() => app.removeQueuedPrompt(idx)}
              title="Remove from queue"
              aria-label="Remove queued message"
            >
              <Icon name="close" size={12} />
            </button>
          </span>
        {/each}
      </div>
    {/if}

    <div class="composer-box">
      {#if slashQuery !== null && slashMatches.length > 0}
        <MentionMenu
          mode="slash"
          slashItems={slashMatches}
          activeIndex={slashIdx}
          onpickSlash={(opt) => void pickSlash(opt)}
        />
      {:else if mentionQuery !== null && fileMatches.length > 0}
        <MentionMenu
          mode="mention"
          fileItems={fileMatches}
          activeIndex={mentionIdx}
          onpickFile={insertMention}
        />
      {/if}

      <textarea
        class="textarea comp-input"
        rows={3}
        aria-label="Message Tether"
        placeholder="Ask Tether to explain, plan, or edit code… (@ to attach files, / for commands)"
        bind:value={composer}
        oninput={(e) => syncTrigger((e.currentTarget as HTMLTextAreaElement).value)}
        onkeydown={onComposerKeydown}
      ></textarea>

      <div class="comp-actions">
        <span class="muted">
          {#if app.turnActive}
            <span class="live-status" class:stalled={Boolean(app.stallWarning)} title={app.activePrompt || undefined}>
              {#if app.activePrompt}
                <strong class="live-prompt">Running: “{app.activePrompt.length > 64 ? app.activePrompt.slice(0, 63) + '…' : app.activePrompt}”</strong>
              {/if}
              {#if app.stallWarning}
                <span class="live-warn"> · {app.stallWarning}</span>
              {:else if app.turnActivity?.detail}
                <span class="live-act"> · {app.turnActivity.detail}</span>
              {/if}
              <span class="live-hint"> — sending now queues a follow-up</span>
            </span>
          {:else}
            <code>@file</code> · <code>/plan</code> · <code>/undo</code> · <code>Enter</code> to send
          {/if}
        </span>
        <div class="comp-btns">
          {#if !hasProviderReady}
            <button type="button" class="btn btn-sm btn-warn" onclick={() => app.openSettings('models')}>
              <Icon name="alert" size={14} />
              <span>Set up AI Key</span>
            </button>
          {/if}
          {#if app.turnActive}
            <button type="button" class="btn btn-sm btn-danger" onclick={() => app.abortChat()}>
              <Icon name="stop" size={13} />
              <span>Stop</span>
            </button>
          {/if}
          <button
            type="button"
            class="btn btn-sm btn-primary"
            disabled={!composer.trim() || (!hasProviderReady && !app.turnActive && !composer.trim().startsWith('/'))}
            onclick={submitComposer}
          >
            {app.turnActive ? 'Queue Follow-Up' : 'Send'}
          </button>
        </div>
      </div>
    </div>
  </div>
</div>

<style>
  .composer-wrap {
    padding: 8px 16px 12px;
    border-top: 1px solid var(--border-subtle);
    background: var(--bg-panel);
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

  .undo-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
    padding: 6px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    font-size: 12px;
  }

  .undo-info {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    color: var(--text-subtle);
  }

  .undo-acts,
  .queue-bar,
  .comp-btns {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .q-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 4px 2px 8px;
    border-radius: var(--radius-sm);
    background: var(--bg-elevated);
    font-size: 12px;
    max-width: 260px;
  }

  .q-txt {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .q-act {
    border: none;
    background: transparent;
    min-width: 28px;
    min-height: 28px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border-radius: 4px;
  }

  .q-act:hover {
    background: var(--surface1);
  }

  .q-send {
    color: var(--rw);
  }

  .q-del {
    color: var(--danger);
  }

  .composer-box {
    position: relative;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .comp-input {
    resize: vertical;
    min-height: 62px;
    max-height: 180px;
    background: var(--bg-base);
  }

  .comp-actions {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }

  .live-status {
    display: inline;
    color: var(--text-subtle);
  }

  .live-prompt {
    color: var(--text);
    font-weight: 600;
  }

  .live-act {
    color: var(--accent);
  }

  .live-warn {
    color: var(--guarded);
    font-weight: 600;
  }

  .live-hint {
    color: var(--text-muted);
  }
</style>
