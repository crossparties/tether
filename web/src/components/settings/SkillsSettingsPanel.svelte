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
  import type { SkillView } from '../../lib/types';
  import CodeEditor from '../CodeEditor.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import PaginationBar from '../ui/PaginationBar.svelte';

  let skills = $state<SkillView[]>([]);
  let skillsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let skillsLoadingMore = $state(false);
  let selectedSkill = $state('');
  let skillDraft = $state('');
  let newSkillName = $state('');
  let skillBusy = $state(false);

  async function loadSkills() {
    const limit = refreshWindowLimit(skills.length, 30, 200);
    const res = await apiFetch<{ skills: SkillView[]; page?: OffsetPageMeta }>(
      `/api/v1/skills${buildOffsetQuery({ limit, offset: 0 })}`
    ).catch(() => null);
    if (res) {
      skills = res.skills ?? [];
      skillsPage = res.page ?? { total: skills.length, limit, offset: 0, has_more: false };
      if (!selectedSkill && skills.length > 0) {
        selectedSkill = skills[0].name;
        skillDraft = skills[0].content;
      }
    }
  }

  async function loadMoreSkills() {
    if (skillsLoadingMore || !skillsPage.has_more) return;
    skillsLoadingMore = true;
    try {
      const offset = skills.length;
      const res = await apiFetch<{ skills: SkillView[]; page?: OffsetPageMeta }>(
        `/api/v1/skills${buildOffsetQuery({ limit: 30, offset })}`
      ).catch(() => null);
      if (res) {
        skills = mergeUniqueByKey(skills, res.skills ?? [], (s) => s.name);
        skillsPage = res.page ?? { total: skills.length, limit: 30, offset, has_more: false };
      }
    } finally {
      skillsLoadingMore = false;
    }
  }

  onMount(loadSkills);

  function selectSkill(name: string) {
    selectedSkill = name;
    const found = skills.find((s) => s.name === name);
    skillDraft = found?.content ?? '';
  }

  async function saveSkill() {
    if (!selectedSkill.trim()) return;
    skillBusy = true;
    try {
      await apiFetch('/api/v1/skills', {
        method: 'PUT',
        body: JSON.stringify({ name: selectedSkill.trim(), content: skillDraft }),
      });
      await loadSkills();
      app.notify(`Saved skill "${selectedSkill}"`, 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to save skill', 'error');
    } finally {
      skillBusy = false;
    }
  }

  function createSkillDraft() {
    const clean = newSkillName.trim();
    if (!clean) return;
    selectedSkill = clean;
    skillDraft = `---\nname: ${clean}\ndescription: Custom agent workflow skill\n---\n\n# ${clean}\n\nInstructions for Tether and specialized sub-agents.\n`;
    newSkillName = '';
  }
</script>

<div class="skills-panel">
  <header class="panel-head">
    <h2>Agent Skills</h2>
    <p class="subtitle">Reusable instruction playbooks stored under <code>.agents/skills/</code> for specialized tasks.</p>
  </header>

  <div class="skills-split">
    <section class="card sk-list">
      <form
        class="sk-new"
        onsubmit={(e) => {
          e.preventDefault();
          createSkillDraft();
        }}
      >
        <input class="input mono" placeholder="new-skill-name" bind:value={newSkillName} />
        <button class="btn btn-sm btn-primary" type="submit">New</button>
      </form>

      <div class="sk-items pane-scroll">
        {#if skills.length === 0}
          <EmptyState message="No skills found in workspace." />
        {:else}
          {#each skills as sk (sk.name)}
            <button
              type="button"
              class="sk-btn"
              class:active={selectedSkill === sk.name}
              onclick={() => selectSkill(sk.name)}
            >
              <strong class="mono">{sk.name}</strong>
              {#if sk.description}
                <span class="sk-desc">{sk.description}</span>
              {/if}
            </button>
          {/each}
          <PaginationBar
            itemLabel="skills"
            compact={true}
            loaded={skills.length}
            total={skillsPage.total}
            hasMore={skillsPage.has_more}
            loading={skillsLoadingMore}
            onload={loadMoreSkills}
          />
        {/if}
      </div>
    </section>

    <section class="card sk-edit">
      <div class="sec-head">
        <code class="mono">{selectedSkill ? `.agents/skills/${selectedSkill}/SKILL.md` : 'Select or create a skill'}</code>
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={skillBusy || !selectedSkill}
          onclick={saveSkill}
        >
          {skillBusy ? 'Saving…' : 'Save SKILL.md'}
        </button>
      </div>
      <div class="sk-cm">
        <CodeEditor value={skillDraft} filename="SKILL.md" minHeight="320px" onchange={(v) => (skillDraft = v)} />
      </div>
    </section>
  </div>
</div>

<style>
  .skills-panel {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .panel-head h2 {
    margin: 0;
    font-size: 18px;
  }

  .subtitle {
    margin: 4px 0 0;
    color: var(--text-muted);
    font-size: 13px;
  }

  .skills-split {
    display: grid;
    grid-template-columns: 260px 1fr;
    gap: 14px;
    min-height: 400px;
  }

  @media (max-width: 820px) {
    .skills-split {
      grid-template-columns: 1fr;
    }
  }

  .sk-list,
  .sk-edit {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-height: 0;
  }

  .sk-new {
    display: flex;
    gap: 6px;
  }

  .sk-items {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .sk-btn {
    border: 1px solid var(--border-subtle);
    background: var(--bg-surface);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    text-align: left;
    display: flex;
    flex-direction: column;
    gap: 3px;
    cursor: pointer;
    color: var(--text);
  }

  .sk-btn:hover {
    border-color: var(--border-strong);
  }

  .sk-btn.active {
    border-color: var(--accent);
    background: var(--accent-soft);
  }

  .sk-desc {
    font-size: 11.5px;
    color: var(--text-muted);
    line-height: 1.35;
  }

  .sec-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .sk-cm {
    flex: 1;
    min-height: 320px;
  }
</style>
