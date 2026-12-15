<script lang="ts">
  import { apiFetch } from '../lib/api';
  import { applyMentionReplacement, filterMountFiles, parseComposerTrigger } from '../lib/autocomplete';
  import { renderMarkdown } from '../lib/markdown';
  import { buildOffsetQuery } from '../lib/pagination';
  import { app } from '../lib/store.svelte';
  import type { MountedFileView, MountsListResponse } from '../lib/types';
  import MentionMenu from './shared/MentionMenu.svelte';
  import EmptyState from './ui/EmptyState.svelte';

  let question = $state('');
  let pinTopics = $state<Record<string, string>>({});
  let busyEntryId = $state<string | null>(null);
  let mentionQuery = $state<string | null>(null);
  let mentionIdx = $state(0);
  let remoteMentionFiles = $state<MountedFileView[] | null>(null);

  function topicFor(id: string): string {
    return pinTopics[id] ?? 'architecture';
  }

  async function handlePromote(id: string, q: string, a: string) {
    if (busyEntryId !== null) return;
    busyEntryId = id;
    try {
      await app.promoteBtw(q, a);
    } finally {
      busyEntryId = null;
    }
  }

  async function handlePin(id: string, q: string, a: string) {
    if (busyEntryId !== null) return;
    busyEntryId = id;
    try {
      await app.pinBtw(topicFor(id), a, q);
    } finally {
      busyEntryId = null;
    }
  }

  const fileMatches = $derived.by(() => {
    if (mentionQuery === null) return [];
    if (remoteMentionFiles !== null) return filterMountFiles(remoteMentionFiles, mentionQuery, 8);
    return filterMountFiles(app.mounts?.files, mentionQuery, 8);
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

  function updateMention(val: string) {
    const trig = parseComposerTrigger(val, false);
    mentionQuery = trig?.kind === 'mention' ? trig.query : null;
    mentionIdx = 0;
  }

  function insertMention(relPath: string) {
    question = applyMentionReplacement(question, relPath);
    mentionQuery = null;
  }

  async function submit(e: Event) {
    e.preventDefault();
    if (!question.trim() || app.btwBusy) return;
    const q = question;
    question = '';
    mentionQuery = null;
    await app.sendBtw(q);
  }
</script>

{#if app.btwOpen}
  <aside class="btw card" aria-label="Read-Only Side Chat">
    <div class="btw-head">
      <div class="btw-title">
        <span class="pill pill-guarded">/btw</span>
        <span>Ephemeral Read-Only Side-Chat</span>
      </div>
      <div class="btw-right">
        {#if app.btwUsage}
          <span class="num muted">{app.btwUsage.prompt_tokens + app.btwUsage.completion_tokens} tok</span>
        {/if}
        <button type="button" class="btn btn-sm" onclick={() => (app.btwOpen = false)}>Close <span class="kbd">ESC</span></button>
      </div>
    </div>

    <div class="btw-note">
      Ask side questions with read-only workspace access without interrupting or cluttering your main chat.
    </div>

    <div class="btw-list pane-scroll">
      {#if app.btwHistory.length === 0}
        <EmptyState icon="chat" message="Ask an architecture or file question using @file…" />
      {:else}
        {#each app.btwHistory as entry (entry.id)}
          <div class="btw-item">
            <div class="btw-q"><strong>You:</strong> {entry.question}</div>
            {#if entry.error}
              <div class="btw-err">{entry.error}</div>
            {:else if !entry.answer}
              <div class="muted">Inspecting read-only context…</div>
            {:else}
              <div class="md-body btw-a">{@html renderMarkdown(entry.answer)}</div>
              <div class="btw-actions">
                <button
                  type="button"
                  class="btn btn-sm btn-crew"
                  disabled={busyEntryId !== null}
                  onclick={() => handlePromote(entry.id, entry.question, entry.answer)}
                >
                  Promote to Main
                </button>
                <input
                  class="input topic-in"
                  type="text"
                  aria-label="Decision topic"
                  value={topicFor(entry.id)}
                  oninput={(e) => {
                    pinTopics = { ...pinTopics, [entry.id]: (e.currentTarget as HTMLInputElement).value };
                  }}
                  placeholder="Topic"
                />
                <button
                  type="button"
                  class="btn btn-sm btn-warn"
                  disabled={busyEntryId !== null}
                  onclick={() => handlePin(entry.id, entry.question, entry.answer)}
                >
                  Pin as Decision
                </button>
              </div>
            {/if}
          </div>
        {/each}
      {/if}
    </div>

    <form class="btw-form" onsubmit={submit}>
      {#if mentionQuery !== null && fileMatches.length > 0}
        <MentionMenu
          mode="mention"
          fileItems={fileMatches}
          activeIndex={mentionIdx}
          onpickFile={insertMention}
        />
      {/if}
      <div class="btw-input-row">
        <input
          class="input"
          type="text"
          aria-label="Ask side question"
          placeholder="Ask /btw (supports @file)…"
          bind:value={question}
          oninput={(e) => updateMention((e.currentTarget as HTMLInputElement).value)}
          onkeydown={(e) => {
            if (e.key === 'Escape') {
              e.preventDefault();
              e.stopPropagation();
              if (mentionQuery !== null) {
                mentionQuery = null;
              } else {
                app.btwOpen = false;
              }
              return;
            }
            if (mentionQuery !== null && fileMatches.length > 0) {
              if (e.key === 'ArrowDown') {
                e.preventDefault();
                mentionIdx = (mentionIdx + 1) % fileMatches.length;
              } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                mentionIdx = (mentionIdx - 1 + fileMatches.length) % fileMatches.length;
              } else if (e.key === 'Tab') {
                e.preventDefault();
                insertMention(fileMatches[mentionIdx].rel_path);
              }
            }
          }}
        />
        <button class="btn btn-warn" type="submit" disabled={app.btwBusy || !question.trim()}>
          {app.btwBusy ? 'Asking…' : 'Ask'}
        </button>
      </div>
    </form>
  </aside>
{/if}

<style>
  .btw {
    position: fixed;
    right: 16px;
    bottom: 16px;
    width: min(440px, calc(100vw - 32px));
    height: min(500px, calc(100dvh - 80px));
    z-index: 65;
    display: flex;
    flex-direction: column;
    gap: 8px;
    border-color: var(--guarded);
    box-shadow: var(--shadow);
  }

  .btw-head,
  .btw-right,
  .btw-actions,
  .btw-input-row {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .btw-head {
    justify-content: space-between;
  }

  .btw-title {
    display: flex;
    align-items: center;
    gap: 8px;
    font-weight: 600;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }

  .btw-note {
    font-size: 12px;
    color: var(--text-subtle);
    background: var(--bg-panel);
    padding: 6px 8px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-subtle);
  }

  .btw-list {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .btw-item {
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    background: var(--bg-panel);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .btw-q {
    font-size: 12.5px;
  }

  .btw-a {
    font-size: 13px;
  }

  .btw-err {
    color: var(--danger);
    font-size: 12px;
  }

  .btw-actions {
    flex-wrap: wrap;
    padding-top: 4px;
    border-top: 1px solid var(--border-subtle);
  }

  .topic-in {
    width: 100px;
    padding: 3px 6px;
    font-size: 12px;
  }

  .btw-form {
    position: relative;
  }
</style>
