<script lang="ts">
  import { apiFetch } from '../../lib/api';
  import {
    applyMentionReplacement,
    filterMountFiles,
    filterSlashCommands,
    parseComposerTrigger,
    type SlashCommandOption,
  } from '../../lib/autocomplete';
  import { buildOffsetQuery } from '../../lib/pagination';
  import { app } from '../../lib/store.svelte';
  import type { MountedFileView, MountsListResponse } from '../../lib/types';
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
  let remoteMentionFiles = $state<MountedFileView[] | null>(null);
  let inspectOpen = $state(false);

  const latestTurn = $derived(app.diffs?.turns?.[0] ?? null);
  const activeCrew = $derived(app.crews.find((c) => c.status === 'active') ?? null);
  const activeCrewDetail = $derived(activeCrew ? app.crewActivity[activeCrew.id]?.detail ?? '' : '');
  const activeModelLabel = $derived(
    app.turnActivity?.model || app.project?.model || app.setupStatus?.active_model || ''
  );
  const activeProviderLabel = $derived(
    app.turnActivity?.provider || app.project?.provider || app.setupStatus?.active_provider || ''
  );
  const formatTokensShort = (n?: number) => {
    if (!n || n <= 0) return '';
    return n >= 1000 ? `~${(n / 1000).toFixed(1)}k tok` : `~${n} tok`;
  };

  function insertQuickChip(prefix: string, triggerMenu = false) {
    composer = composer ? `${composer} ${prefix}` : prefix;
    if (triggerMenu) syncTrigger(composer);
  }
  const slashMatches = $derived(slashQuery !== null ? filterSlashCommands(slashQuery) : []);
  const fileMatches = $derived.by(() => {
    if (mentionQuery === null) return [];
    if (remoteMentionFiles !== null) return filterMountFiles(remoteMentionFiles, mentionQuery, 20);
    return filterMountFiles(app.mounts?.files, mentionQuery, 20);
  });

  $effect(() => {
    const q = mentionQuery;
    if (q === null) {
      remoteMentionFiles = null;
      return;
    }
    if (!app.mountsFilesPage.has_more && q.trim() === '') {
      remoteMentionFiles = null;
      return;
    }
    let cancelled = false;
    const timer = setTimeout(async () => {
      const qs = buildOffsetQuery({
        limit: 20,
        offset: 0,
        extra: { scope: 'mounted', q: q.trim() || undefined },
      });
      const res = await apiFetch<MountsListResponse>(`/api/v1/mounts${qs}`).catch(() => null);
      if (!cancelled && res) {
        remoteMentionFiles = res.files ?? [];
      }
    }, 120);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  });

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

      {#if inspectOpen}
        <div class="dispatch-pop card" role="region" aria-label="AI Dispatch Inspector">
          <div class="dp-head">
            <strong>AI Server Dispatch Telemetry</strong>
            <button
              type="button"
              class="btn btn-sm btn-ghost"
              aria-label="Close dispatch inspector"
              onclick={() => (inspectOpen = false)}
            >
              <Icon name="close" size={12} />
            </button>
          </div>
          <dl class="dp-grid mono">
            <dt>Target</dt>
            <dd>{activeProviderLabel || '—'}/{activeModelLabel || '—'}</dd>
            <dt>Phase</dt>
            <dd>{app.turnActive ? (app.turnActivity?.phase || 'running') : app.compacting ? 'condensing' : activeCrew ? 'crew_active' : 'idle'}</dd>
            {#if app.turnActivity?.step}
              <dt>Step</dt>
              <dd>#{app.turnActivity.step} ({app.turnActivity.message_count ?? 0} msgs · {formatTokensShort(app.turnActivity.est_tokens) || '0 tok'})</dd>
            {/if}
            {#if app.turnActivity?.prompt_preview || app.activePrompt}
              <dt>Dispatch</dt>
              <dd>{app.turnActivity?.prompt_preview || app.activePrompt}</dd>
            {/if}
            {#if app.turnActivity?.tool}
              <dt>Tool</dt>
              <dd>{app.turnActivity.tool}</dd>
            {/if}
          </dl>
          {#if app.backgroundEvents.length > 0}
            <div class="dp-bg">
              <span class="muted">Recent background events:</span>
              {#each app.backgroundEvents.slice(0, 4) as ev (ev.id)}
                <div class="dp-bg-row mono">
                  <span class="muted">{ev.createdAt}</span>
                  <span>[{ev.kind}]</span>
                  <span>{ev.detail}</span>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}

      <div class="comp-actions">
        <div class="status-area muted">
          {#if app.turnActive}
            <span
              class="live-status"
              class:stalled={Boolean(app.stallWarning)}
              title={app.activePrompt ? `Running: “${app.activePrompt}” (sending queues follow-up)` : 'Sending queues follow-up'}
            >
              <span class="live-dot" class:warn={Boolean(app.stallWarning)} aria-hidden="true"></span>
              {#if app.activePrompt}
                <strong class="live-prompt">{app.activePrompt.length > 44 ? app.activePrompt.slice(0, 43) + '…' : app.activePrompt}</strong>
              {/if}
              {#if app.stallWarning}
                <span class="live-warn">{app.stallWarning}</span>
              {:else}
                <span class="live-act">{app.turnActivity?.detail || 'Working…'}</span>
              {/if}
              {#if app.turnActivity?.step || activeModelLabel}
                <span class="pill pill-muted mono live-meta">
                  {#if app.turnActivity?.step}Step {app.turnActivity.step}{/if}{#if app.turnActivity?.step && activeModelLabel} · {/if}{#if activeModelLabel}{activeModelLabel}{/if}{#if app.turnActivity?.est_tokens} · {formatTokensShort(app.turnActivity.est_tokens)}{/if}
                </span>
              {/if}
            </span>
          {:else if app.compacting}
            <span class="live-status">
              <strong class="live-prompt">Background:</strong>
              <span class="live-act"> Compacting conversation context…</span>
            </span>
          {:else if activeCrew}
            <span class="live-status">
              <strong class="live-prompt">Crew [{activeCrew.name}]:</strong>
              <span class="live-act"> {activeCrewDetail || 'Working in background…'}</span>
            </span>
          {:else}
            <span class="idle-status">
              <span class="ready-dot" aria-hidden="true"></span>
              <span class="mono ready-meta">
                {activeModelLabel ? `${activeProviderLabel ? activeProviderLabel + '/' : ''}${activeModelLabel}` : 'No model selected'} · {app.mode}
              </span>
              <span class="quick-chips">
                <button type="button" class="chip-btn mono" onclick={() => insertQuickChip('@', true)}>@file</button>
                <button type="button" class="chip-btn mono" onclick={() => insertQuickChip('/plan ', false)}>/plan</button>
                <button type="button" class="chip-btn mono" onclick={() => insertQuickChip('/undo', false)}>/undo</button>
              </span>
            </span>
          {/if}
          <button
            type="button"
            class="btn btn-sm btn-ghost inspect-btn"
            aria-expanded={inspectOpen}
            onclick={() => (inspectOpen = !inspectOpen)}
            title="Inspect live AI dispatch and background process events"
          >
            Inspect
          </button>
        </div>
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

  .status-area {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    min-width: 0;
    flex: 1;
  }

  .live-meta {
    font-size: 10.5px;
    padding: 1px 6px;
  }

  .idle-status {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    font-size: 11.5px;
  }

  .ready-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--rw);
    flex-shrink: 0;
  }

  .ready-meta {
    color: var(--text-subtle);
  }

  .quick-chips {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .chip-btn {
    border: 1px solid var(--border-subtle);
    background: var(--bg-base);
    color: var(--text-subtle);
    font-size: 11px;
    padding: 1px 6px;
    border-radius: 4px;
    cursor: pointer;
  }

  .chip-btn:hover {
    color: var(--text);
    border-color: var(--accent);
  }

  .inspect-btn {
    font-size: 11px;
    padding: 2px 6px;
  }

  .dispatch-pop {
    padding: 8px 10px;
    font-size: 11.5px;
    display: flex;
    flex-direction: column;
    gap: 6px;
    background: var(--bg-surface);
  }

  .dp-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .dp-grid {
    margin: 0;
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 3px 10px;
  }

  .dp-grid dt {
    color: var(--text-muted);
  }

  .dp-grid dd {
    margin: 0;
    color: var(--text);
    word-break: break-word;
  }

  .dp-bg {
    border-top: 1px solid var(--border-subtle);
    padding-top: 6px;
    display: flex;
    flex-direction: column;
    gap: 3px;
  }

  .dp-bg-row {
    display: flex;
    gap: 6px;
    font-size: 11px;
    color: var(--text-subtle);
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
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    color: var(--text-subtle);
  }

  .live-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--accent);
    flex-shrink: 0;
    animation: live-pulse 1.4s ease-in-out infinite;
  }

  .live-dot.warn {
    background: var(--guarded);
  }

  @keyframes live-pulse {
    0%, 100% { opacity: 1; }
    50% { opacity: 0.35; }
  }

  .live-prompt {
    color: var(--text);
    font-weight: 600;
  }

  .live-act {
    color: var(--text);
    font-weight: 500;
  }

  .live-warn {
    color: var(--guarded);
    font-weight: 600;
  }
</style>
