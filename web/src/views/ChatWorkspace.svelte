<script lang="ts">
  import ApprovalCard from '../components/ApprovalCard.svelte';
  import BtwDrawer from '../components/BtwDrawer.svelte';
  import CrewPanel from '../components/CrewPanel.svelte';
  import Icon from '../components/Icon.svelte';
  import WorkbenchDrawer from '../components/WorkbenchDrawer.svelte';
  import ChatComposer from '../components/chat/ChatComposer.svelte';
  import ChatTimeline from '../components/chat/ChatTimeline.svelte';
  import { app } from '../lib/store.svelte';

  let composer = $state('');
  let composerTriggerSync = $state(0);
  let newThreadMode = $state(false);
  let newThreadTitle = $state('');
  let drawerPct = $state(42);
  let resizing = $state(false);

  const activeCrews = $derived(app.crews.filter((c) => c.status === 'active'));
  const latestCrew = $derived(activeCrews[0] ?? app.crews[0] ?? null);
  const hasProviderReady = $derived(app.hasProviderReady);
  const isProjectReady = $derived(app.setupStatus?.project_ready ?? true);

  function pickStarter(prompt: string, triggerAutocomplete = false) {
    if (triggerAutocomplete) {
      composer = composer ? `${composer} ${prompt}` : prompt;
      composerTriggerSync++;
    } else {
      composer = prompt;
    }
  }

  function startResize(e: MouseEvent) {
    e.preventDefault();
    resizing = true;
    const onMove = (ev: MouseEvent) => {
      const pct = Math.round(((window.innerWidth - ev.clientX) / window.innerWidth) * 100);
      drawerPct = Math.max(26, Math.min(60, pct));
    };
    const onUp = () => {
      resizing = false;
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  }
</script>

<div class="ws-split" class:resizing>
  <div class="chat-pane">
    <div class="chat-subbar">
      <div class="subbar-left">
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={app.chatSubTab === 'main'}
          onclick={() => (app.chatSubTab = 'main')}
        >
          Main Chat
        </button>

        {#if app.threads.length > 1 || app.threadsPage.has_more}
          <select
            class="select thread-sel"
            value={app.activeThreadId}
            aria-label="Conversation Thread"
            onchange={async (e) => {
              const sel = e.currentTarget as HTMLSelectElement;
              const ok = await app.selectThread(sel.value);
              if (!ok) sel.value = app.activeThreadId;
            }}
          >
            {#each app.threads as th (th.id)}
              <option value={th.id}>{th.title || th.id.slice(0, 8)}</option>
            {/each}
          </select>
          {#if app.threadsPage.has_more}
            <button
              type="button"
              class="btn btn-sm"
              disabled={app.threadsLoadingMore}
              aria-busy={app.threadsLoadingMore}
              title={`Load more threads (${app.threads.length} of ${app.threadsPage.total} loaded)`}
              onclick={() => app.loadMoreThreads()}
            >
              {app.threadsLoadingMore
                ? 'Loading…'
                : `+${Math.max(1, app.threadsPage.total - app.threads.length)} threads`}
            </button>
          {/if}
        {/if}

        {#if newThreadMode}
          <form
            class="new-th-form"
            onsubmit={async (e) => {
              e.preventDefault();
              const ok = await app.createThread(newThreadTitle);
              if (ok) {
                newThreadTitle = '';
                newThreadMode = false;
              }
            }}
          >
            <input class="input th-in" type="text" placeholder="Thread title…" bind:value={newThreadTitle} />
            <button class="btn btn-sm btn-primary" type="submit">Create</button>
            <button
              class="btn btn-sm"
              type="button"
              aria-label="Cancel new thread"
              onclick={() => (newThreadMode = false)}
            >
              <Icon name="close" size={13} />
            </button>
          </form>
        {:else}
          <button type="button" class="btn btn-sm" onclick={() => (newThreadMode = true)}>
            <Icon name="plus" size={13} />
            <span>Thread</span>
          </button>
        {/if}

        {#if latestCrew}
          <button
            type="button"
            class="pill pill-crew crew-pill"
            class:active={app.chatSubTab === latestCrew.id}
            onclick={() => (app.chatSubTab = app.chatSubTab === latestCrew.id ? 'main' : latestCrew.id)}
            title="Inspect isolated Crew transcript"
          >
            <span>Crew [{latestCrew.name}]</span>
            {#if activeCrews.length > 1}
              <span class="num">+{activeCrews.length - 1}</span>
            {/if}
            <span>· {latestCrew.status}</span>
          </button>
        {/if}
      </div>

      <div class="subbar-right">
        <div class="proc-seg" role="group" aria-label="Process visibility">
          {#each [
            { id: 'clean', label: 'Clean', title: 'Hide background tool steps and system notices' },
            { id: 'compact', label: 'Compact', title: 'Collapse tool steps into summary cards' },
            { id: 'detailed', label: 'Detailed', title: 'Expand tool steps and turn context metadata' },
          ] as opt (opt.id)}
            <button
              type="button"
              class="proc-btn"
              class:active={app.processDisplayMode === opt.id}
              aria-pressed={app.processDisplayMode === opt.id}
              title={opt.title}
              onclick={() => app.setProcessDisplayMode(opt.id as 'clean' | 'compact' | 'detailed')}
            >
              {opt.label}
            </button>
          {/each}
        </div>
        <button type="button" class="btn btn-sm btn-warn" onclick={() => (app.btwOpen = !app.btwOpen)}>/btw</button>
      </div>
    </div>

    {#if (app.crews.length > 1 || app.crewsPage.has_more) && app.chatSubTab !== 'main'}
      <div class="crew-switcher">
        {#each app.crews as c (c.id)}
          <button
            type="button"
            class="btn btn-sm"
            class:btn-crew={app.chatSubTab === c.id}
            onclick={() => (app.chatSubTab = c.id)}
          >
            {c.name} ({c.status})
          </button>
        {/each}
        {#if app.crewsPage.has_more}
          <button
            type="button"
            class="btn btn-sm"
            disabled={app.crewsLoadingMore}
            onclick={() => app.loadMoreCrews()}
          >
            {app.crewsLoadingMore ? 'Loading…' : `Load more (+${Math.max(1, app.crewsPage.total - app.crews.length)})`}
          </button>
        {/if}
      </div>
    {/if}

    {#if app.chatSubTab !== 'main'}
      <CrewPanel crewId={app.chatSubTab} />
      {#if app.pendingApprovals.length > 0}
        <div class="apr-wrap">
          <ApprovalCard item={app.pendingApprovals[0]} />
        </div>
      {/if}
    {:else}
      <ChatTimeline {hasProviderReady} {isProjectReady} onpickStarter={pickStarter} />

      {#if app.pendingApprovals.length > 0}
        <div class="apr-wrap">
          <div class="chat-col" class:centered={!app.drawerOpen}>
            <ApprovalCard item={app.pendingApprovals[0]} />
          </div>
        </div>
      {/if}

      <ChatComposer bind:composer {hasProviderReady} triggerSync={composerTriggerSync} />
    {/if}
  </div>

  {#if app.drawerOpen}
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <div
      class="split-handle"
      role="separator"
      aria-orientation="vertical"
      aria-label="Resize workspace panel"
      onmousedown={startResize}
    ></div>
    <aside class="workbench-pane" style:flex-basis={`${drawerPct}%`}>
      <WorkbenchDrawer />
    </aside>
  {/if}
</div>

<BtwDrawer />

<style>
  .ws-split {
    position: relative;
    display: flex;
    height: 100%;
    min-height: 0;
    width: 100%;
    overflow: hidden;
  }

  .ws-split.resizing {
    user-select: none;
    cursor: col-resize;
  }

  .chat-pane {
    flex: 1 1 auto;
    min-width: 0;
    min-height: 0;
    display: flex;
    flex-direction: column;
  }

  .split-handle {
    width: 5px;
    cursor: col-resize;
    background: var(--border-subtle);
    transition: background var(--transition-fast);
    flex-shrink: 0;
  }

  .split-handle:hover {
    background: var(--border);
  }

  .workbench-pane {
    flex: 0 0 42%;
    max-width: 65%;
    min-width: 300px;
    min-height: 0;
    display: flex;
    flex-direction: column;
  }

  @media (max-width: 980px) {
    .ws-split {
      flex-direction: column;
    }
    .split-handle {
      display: none;
    }
    .chat-pane {
      border-bottom: 1px solid var(--border-subtle);
    }
    .workbench-pane {
      flex: 0 0 48%;
      max-width: none;
      min-width: 0;
    }
  }

  @media (max-width: 768px) {
    .workbench-pane {
      position: absolute;
      inset: 0;
      z-index: 45;
      width: 100%;
      flex: none;
      background: var(--bg-panel);
      border-top: 1px solid var(--border-subtle);
    }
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

  .chat-subbar {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    padding: 4px 12px;
    background: var(--bg-panel);
    border-bottom: 1px solid var(--border-subtle);
  }

  .subbar-left,
  .subbar-right,
  .new-th-form {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .proc-seg {
    display: inline-flex;
    align-items: center;
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    background: var(--bg-base);
    padding: 2px;
    gap: 2px;
  }

  .proc-btn {
    border: none;
    background: transparent;
    color: var(--text-subtle);
    font-size: 11px;
    font-weight: 500;
    padding: 3px 7px;
    border-radius: 4px;
    cursor: pointer;
    transition: background var(--transition-fast), color var(--transition-fast);
  }

  .proc-btn:hover {
    color: var(--text);
    background: var(--bg-elevated);
  }

  .proc-btn.active {
    background: var(--bg-elevated);
    color: var(--text);
    font-weight: 600;
  }

  .thread-sel {
    width: auto;
    max-width: 210px;
    padding: 4px 8px;
    font-size: 12px;
  }

  .th-in {
    width: 150px;
    padding: 4px 8px;
    font-size: 12px;
  }

  .crew-pill {
    cursor: pointer;
  }

  .crew-pill.active {
    border-color: var(--crew);
    background: rgba(137, 180, 250, 0.25);
  }

  .crew-switcher {
    display: flex;
    gap: 6px;
    padding: 6px 12px;
    background: var(--bg-surface);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }

  .apr-wrap {
    padding: 0 16px 8px;
  }
</style>
