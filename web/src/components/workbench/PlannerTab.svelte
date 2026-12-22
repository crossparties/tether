<script lang="ts">
  import { onMount } from 'svelte';
  import { apiFetch } from '../../lib/api';
  import {
    buildOffsetQuery,
    emptyOffsetMeta,
    mergeUniqueByKey,
    refreshWindowLimit,
    type OffsetPageMeta,
  } from '../../lib/pagination';
  import { app } from '../../lib/store.svelte';
  import type { DecisionItem, PatternItem } from '../../lib/types';
  import CodeEditor from '../CodeEditor.svelte';
  import Icon from '../Icon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import PaginationBar from '../ui/PaginationBar.svelte';
  import SegmentedTabs from '../ui/SegmentedTabs.svelte';

  type SubSection = 'plan' | 'tasks' | 'decisions';

  let activeSection = $state<SubSection>('plan');

  // --- Plan (.tether/PLAN.md) ---
  let draft = $state('');
  let runCritic = $state(false);
  let saving = $state(false);
  let building = $state(false);
  let criticNotes = $state('');
  let planErr = $state('');

  // --- Tasks (todos) ---
  let showCompleted = $state(true);

  // --- Decisions & Conventions (/api/v1/memory) ---
  let decisions = $state<DecisionItem[]>([]);
  let decisionsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let decisionsLoadingMore = $state(false);
  let patterns = $state<PatternItem[]>([]);
  let patternsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let patternsLoadingMore = $state(false);
  let showAddDecision = $state(false);
  let memKind = $state<'decision' | 'pattern'>('decision');
  let decTopic = $state('architecture');
  let decText = $state('');
  let decReason = $state('');
  let patType = $state('convention');
  let patDesc = $state('');
  let memBusy = $state(false);
  let planDirty = $state(false);

  $effect(() => {
    app.planVersion;
    if (!planDirty) {
      draft = app.planContent;
    }
  });

  $effect(() => {
    if (app.workbenchTab === 'todos') {
      activeSection = 'tasks';
    }
  });

  async function loadMemory() {
    const decLimit = refreshWindowLimit(decisions.length, 30, 200);
    const patLimit = refreshWindowLimit(patterns.length, 30, 200);
    const qs = buildOffsetQuery({
      extra: {
        decisions_limit: decLimit,
        patterns_limit: patLimit,
      },
    });
    const res = await apiFetch<{
      decisions: DecisionItem[];
      decisions_page?: OffsetPageMeta;
      patterns: PatternItem[];
      patterns_page?: OffsetPageMeta;
    }>(`/api/v1/memory${qs}`).catch(() => null);
    if (res) {
      decisions = res.decisions ?? [];
      decisionsPage = res.decisions_page ?? { total: decisions.length, limit: decLimit, offset: 0, has_more: false };
      patterns = res.patterns ?? [];
      patternsPage = res.patterns_page ?? { total: patterns.length, limit: patLimit, offset: 0, has_more: false };
    }
  }

  async function loadMoreDecisions() {
    if (decisionsLoadingMore || !decisionsPage.has_more) return;
    decisionsLoadingMore = true;
    try {
      const offset = decisions.length;
      const qs = buildOffsetQuery({
        limit: 30,
        offset,
        prefix: 'decisions',
        extra: { kind: 'decisions' },
      });
      const res = await apiFetch<{ decisions: DecisionItem[]; decisions_page?: OffsetPageMeta }>(
        `/api/v1/memory${qs}`
      ).catch(() => null);
      if (res) {
        decisions = mergeUniqueByKey(decisions, res.decisions ?? [], (d) => d.id);
        decisionsPage = res.decisions_page ?? { total: decisions.length, limit: 30, offset, has_more: false };
      }
    } finally {
      decisionsLoadingMore = false;
    }
  }

  async function loadMorePatterns() {
    if (patternsLoadingMore || !patternsPage.has_more) return;
    patternsLoadingMore = true;
    try {
      const offset = patterns.length;
      const qs = buildOffsetQuery({
        limit: 30,
        offset,
        prefix: 'patterns',
        extra: { kind: 'patterns' },
      });
      const res = await apiFetch<{ patterns: PatternItem[]; patterns_page?: OffsetPageMeta }>(
        `/api/v1/memory${qs}`
      ).catch(() => null);
      if (res) {
        patterns = mergeUniqueByKey(patterns, res.patterns ?? [], (p) => p.id);
        patternsPage = res.patterns_page ?? { total: patterns.length, limit: 30, offset, has_more: false };
      }
    } finally {
      patternsLoadingMore = false;
    }
  }

  onMount(() => {
    loadMemory();
  });

  async function savePlan(): Promise<boolean> {
    saving = true;
    planErr = '';
    try {
      const res = await apiFetch<{ ok: boolean; bytes: number; content: string }>('/api/v1/plan', {
        method: 'PUT',
        body: JSON.stringify({ content: draft }),
      });
      app.planContent = res.content;
      planDirty = false;
      app.notify(`Saved .tether/PLAN.md (${res.bytes} bytes)`, 'success');
      return true;
    } catch (ex) {
      planErr = ex instanceof Error ? ex.message : 'Failed to save PLAN.md';
      return false;
    } finally {
      saving = false;
    }
  }

  async function startBuilding() {
    building = true;
    planErr = '';
    criticNotes = '';
    try {
      if (!(await savePlan())) {
        return;
      }
      const res = await apiFetch<{
        ready: boolean;
        mode: string;
        critic_ran?: boolean;
        critic_notes?: string;
        plan_bytes: number;
      }>('/api/v1/plan/start-building', {
        method: 'POST',
        body: JSON.stringify({ run_critic: runCritic }),
      });
      if (res.critic_notes) criticNotes = res.critic_notes;
      app.mode = res.mode === 'plan' || res.mode === 'review' ? res.mode : 'code';
      if (res.ready) {
        app.notify('Plan approved — switched to Code mode.', 'success');
      } else {
        app.notify('Critic Crew raised concerns — review notes below.', 'warn');
      }
    } catch (ex) {
      planErr = ex instanceof Error ? ex.message : 'Could not start building';
    } finally {
      building = false;
    }
  }

  async function addMemory(e: Event) {
    e.preventDefault();
    memBusy = true;
    try {
      if (memKind === 'decision') {
        await apiFetch('/api/v1/memory', {
          method: 'POST',
          body: JSON.stringify({ kind: 'decision', topic: decTopic, decision: decText, reason: decReason }),
        });
        decText = '';
        decReason = '';
      } else {
        await apiFetch('/api/v1/memory', {
          method: 'POST',
          body: JSON.stringify({ kind: 'pattern', pattern_type: patType, description: patDesc }),
        });
        patDesc = '';
      }
      showAddDecision = false;
      await loadMemory();
      app.notify('Saved project decision', 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to save note', 'error');
    } finally {
      memBusy = false;
    }
  }

  async function deleteMemory(kind: 'decision' | 'pattern', id: number) {
    try {
      await apiFetch(`/api/v1/memory?kind=${kind}&id=${id}`, { method: 'DELETE' });
      await loadMemory();
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to remove note', 'error');
    }
  }

  const visibleTodos = $derived.by(() => {
    if (showCompleted) return app.todos;
    return app.todos.filter((t) => t.Status !== 'completed');
  });

  const pendingCount = $derived(
    app.todosPendingTotal || app.todos.filter((t) => t.Status !== 'completed').length
  );
  const doneCount = $derived(
    app.todosCompletedTotal || app.todos.filter((t) => t.Status === 'completed').length
  );

  const sectionTabs = $derived([
    { id: 'plan', label: 'Plan' },
    { id: 'tasks', label: 'Tasks', badge: pendingCount },
    {
      id: 'decisions',
      label: 'Decisions',
      badge: (decisionsPage.total || decisions.length) + (patternsPage.total || patterns.length),
    },
  ]);
</script>

<div class="planner-tab">
  <div class="pt-subnav">
    <SegmentedTabs
      items={sectionTabs}
      value={activeSection}
      ariaLabel="Plan Sections"
      compact={true}
      onchange={(id) => {
        activeSection = id as SubSection;
        if (id === 'decisions') loadMemory();
      }}
    />

    {#if activeSection === 'plan'}
      <span class="pill" class:pill-plan={app.mode === 'plan'} class:pill-rw={app.mode === 'code'}>
        {app.mode.toUpperCase()}
      </span>
    {/if}
  </div>

  {#if activeSection === 'plan'}
    <div class="pt-actions">
      <code class="mono pt-path">.tether/PLAN.md</code>
      <div class="pt-acts">
        <button type="button" class="btn btn-sm" onclick={() => app.refreshPlan()}>Reload</button>
        <button type="button" class="btn btn-sm btn-crew" disabled={saving} onclick={savePlan}>
          {saving ? 'Saving…' : 'Save'}
        </button>
        <button type="button" class="btn btn-sm btn-success" disabled={building} onclick={startBuilding}>
          <Icon name="play" size={12} />
          <span>{building ? 'Starting…' : 'Start Building'}</span>
        </button>
      </div>
    </div>

    <label class="critic-row">
      <input type="checkbox" bind:checked={runCritic} />
      <span>Run read-only Critic Crew audit before unlocking <code>CODE</code> mode</span>
    </label>

    {#if planErr}
      <div class="err-box">{planErr}</div>
    {/if}
    {#if criticNotes}
      <div class="card critic-box">
        <strong>Critic Crew Audit</strong>
        <pre class="critic-pre">{criticNotes}</pre>
      </div>
    {/if}

    <div class="pt-editor">
      <CodeEditor
        value={draft}
        filename=".tether/PLAN.md"
        minHeight="220px"
        onchange={(v) => {
          draft = v;
          planDirty = v !== app.planContent;
        }}
      />
    </div>
  {:else if activeSection === 'tasks'}
    <div class="td-head">
      <div class="td-counts">
        <span class="pill pill-plan num">{pendingCount} pending</span>
        <span class="pill pill-rw num">{doneCount} completed</span>
      </div>
      <div class="td-acts">
        <label class="chk">
          <input type="checkbox" bind:checked={showCompleted} />
          <span>Show completed</span>
        </label>
        <button type="button" class="btn btn-sm" onclick={() => app.refreshTodos()}>Refresh</button>
      </div>
    </div>

    <div class="td-list pane-scroll">
      {#if visibleTodos.length === 0}
        <EmptyState icon="plan" message="No tasks recorded in this session." />
      {:else}
        {#each visibleTodos as todo (todo.ID)}
          <div class="card td-item" class:done={todo.Status === 'completed'}>
            <div class="td-row">
              <span
                class="pill num"
                class:pill-rw={todo.Status === 'completed'}
                class:pill-plan={todo.Status !== 'completed'}
              >
                #{todo.ID} {todo.Status}
              </span>
              <span class="td-desc">{todo.Description}</span>
            </div>
            {#if todo.Details}
              <div class="td-details">{todo.Details}</div>
            {/if}
          </div>
        {/each}
        <PaginationBar
          itemLabel="tasks"
          loaded={app.todos.length}
          total={app.todosPage.total}
          hasMore={app.todosPage.has_more}
          loading={app.todosLoadingMore}
          onload={() => app.loadMoreTodos()}
        />
      {/if}
    </div>
  {:else}
    <div class="dec-head">
      <span class="muted">Architecture choices and conventions remembered across sessions.</span>
      <button type="button" class="btn btn-sm btn-primary" onclick={() => (showAddDecision = !showAddDecision)}>
        {showAddDecision ? 'Cancel' : '+ Add Entry'}
      </button>
    </div>

    {#if showAddDecision}
      <form class="card mem-form" onsubmit={addMemory}>
        <div class="seg">
          <button
            type="button"
            class="btn btn-sm"
            class:btn-primary={memKind === 'decision'}
            onclick={() => (memKind = 'decision')}
          >
            Decision
          </button>
          <button
            type="button"
            class="btn btn-sm"
            class:btn-primary={memKind === 'pattern'}
            onclick={() => (memKind = 'pattern')}
          >
            Convention / Pattern
          </button>
        </div>

        {#if memKind === 'decision'}
          <input class="input" bind:value={decTopic} placeholder="Topic (e.g. architecture, database)" />
          <input class="input" bind:value={decText} placeholder="Decision statement" required />
          <input class="input" bind:value={decReason} placeholder="Rationale (optional)" />
        {:else}
          <input class="input" bind:value={patType} placeholder="Category (e.g. testing, style)" />
          <input class="input" bind:value={patDesc} placeholder="Convention description" required />
        {/if}

        <div class="form-end">
          <button type="submit" class="btn btn-sm btn-primary" disabled={memBusy}>
            {memBusy ? 'Saving…' : 'Save Entry'}
          </button>
        </div>
      </form>
    {/if}

    <div class="mem-list pane-scroll">
      {#if decisions.length === 0 && patterns.length === 0}
        <EmptyState icon="plan" message="No decisions or conventions recorded yet." />
      {:else}
        {#each decisions as d (d.id)}
          <div class="card mem-item">
            <div class="mem-top">
              <span class="pill pill-plan">{d.topic || 'decision'}</span>
              <button
                type="button"
                class="btn btn-sm btn-ghost"
                aria-label="Delete decision"
                onclick={() => deleteMemory('decision', d.id)}
              >
                <Icon name="close" size={12} />
              </button>
            </div>
            <div class="mem-title">{d.decision}</div>
            {#if d.reason}
              <div class="muted">{d.reason}</div>
            {/if}
          </div>
        {/each}
        <PaginationBar
          itemLabel="decisions"
          loaded={decisions.length}
          total={decisionsPage.total}
          hasMore={decisionsPage.has_more}
          loading={decisionsLoadingMore}
          onload={loadMoreDecisions}
        />

        {#each patterns as p (p.id)}
          <div class="card mem-item">
            <div class="mem-top">
              <span class="pill pill-crew">{p.type || 'pattern'}</span>
              <button
                type="button"
                class="btn btn-sm btn-ghost"
                aria-label="Delete convention"
                onclick={() => deleteMemory('pattern', p.id)}
              >
                <Icon name="close" size={12} />
              </button>
            </div>
            <div class="mem-title">{p.description}</div>
          </div>
        {/each}
        <PaginationBar
          itemLabel="conventions"
          loaded={patterns.length}
          total={patternsPage.total}
          hasMore={patternsPage.has_more}
          loading={patternsLoadingMore}
          onload={loadMorePatterns}
        />
      {/if}
    </div>
  {/if}
</div>

<style>
  .planner-tab {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 0;
    gap: 10px;
  }

  .pt-subnav,
  .pt-actions,
  .td-head,
  .dec-head,
  .mem-top {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .seg,
  .pt-acts,
  .td-counts,
  .td-acts {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .pt-path {
    font-size: 12px;
    color: var(--text-muted);
  }

  .critic-row,
  .chk {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    color: var(--text-muted);
  }

  .err-box {
    color: var(--danger);
    font-size: 12px;
  }

  .critic-box {
    border-color: var(--plan);
    font-size: 12px;
    max-height: 140px;
    overflow-y: auto;
  }

  .critic-pre {
    margin: 4px 0 0;
    white-space: pre-wrap;
    font-size: 11.5px;
  }

  .pt-editor {
    flex: 1;
    min-height: 0;
  }

  .td-list,
  .mem-list {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .td-item,
  .mem-item {
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .td-item.done {
    opacity: 0.72;
  }

  .td-row {
    display: flex;
    align-items: flex-start;
    gap: 8px;
  }

  .td-desc,
  .mem-title {
    font-weight: 500;
    font-size: 13px;
    color: var(--text);
  }

  .td-details,
  .muted {
    font-size: 12px;
    color: var(--text-muted);
  }

  .mem-form {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .form-end {
    display: flex;
    justify-content: flex-end;
  }
</style>
