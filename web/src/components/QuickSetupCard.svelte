<script lang="ts">
  import { apiFetch } from '../lib/api';
  import { app } from '../lib/store.svelte';
  import Icon from './Icon.svelte';
  import ProviderModelFields from './shared/ProviderModelFields.svelte';

  let provider = $state('');
  let model = $state('');
  let apiKey = $state('');
  let busy = $state(false);
  let initBusy = $state(false);
  let msg = $state('');
  let err = $state('');

  const presets = $derived(app.setupStatus?.presets ?? []);
  const hasSavedKey = $derived(app.hasProviderReady);
  const isProjectReady = $derived(app.setupStatus?.project_ready ?? false);

  const quickChoices = [
    { id: 'deepseek', title: 'DeepSeek', note: 'Fast & low-cost coding' },
    { id: 'openrouter', title: 'OpenRouter', note: 'Claude, GPT, Gemini & more' },
    { id: 'openai', title: 'OpenAI', note: 'GPT-4o / o3-mini' },
    { id: 'ollama', title: 'Local Ollama', note: 'Free, offline, no key needed' },
  ];

  function pickProvider(id: string) {
    provider = id;
    const preset = presets.find((p) => p.name === id);
    model = preset?.default_model ?? '';
    err = '';
    msg = '';
  }

  async function verifyAndSave(e: Event) {
    e.preventDefault();
    if (!provider || busy) return;
    if (provider !== 'ollama' && !apiKey.trim()) {
      err = 'Please paste your API key.';
      return;
    }
    busy = true;
    err = '';
    msg = '';
    try {
      await apiFetch('/api/v1/keys', {
        method: 'PUT',
        body: JSON.stringify({
          provider,
          api_key: apiKey.trim() || 'ollama-local',
          model: model.trim() || undefined,
          priority: 1,
          enabled: true,
        }),
      });
      await apiFetch('/api/v1/settings', {
        method: 'PUT',
        body: JSON.stringify({
          provider,
          model: model.trim() || undefined,
        }),
      }).catch(() => {});
      const probeRes = await apiFetch<{ results?: Array<{ provider?: string; healthy?: boolean; reason?: string }> }>(
        '/api/v1/keys/probe',
        {
          method: 'POST',
          body: JSON.stringify({}),
        }
      ).catch(() => null);
      apiKey = '';
      await app.refreshStatusLight();
      const relevant = (probeRes?.results ?? []).filter((r) => !r.provider || r.provider === provider);
      const anyHealthy = relevant.some((r) => r.healthy);
      const firstErr = relevant.find((r) => !r.healthy)?.reason;
      if (relevant.length > 0 && !anyHealthy) {
        err = firstErr
          ? `Saved key, but probe failed: ${firstErr}`
          : `Saved key, but ${provider} verification failed. Check the key in Settings.`;
      } else {
        msg = `${provider} configured and ready.`;
      }
    } catch (ex) {
      err = ex instanceof Error ? ex.message : 'Failed to save API key';
    } finally {
      busy = false;
    }
  }

  async function initializeWorkspace() {
    const ws = app.project?.workspace || app.setupStatus?.workspace;
    if (!ws || initBusy) return;
    initBusy = true;
    err = '';
    try {
      await app.openProject(ws, true);
      msg = 'Workspace initialized.';
    } catch (ex) {
      err = ex instanceof Error ? ex.message : 'Failed to initialize workspace';
    } finally {
      initBusy = false;
    }
  }
</script>

<div class="qsetup card">
  <div class="qs-head">
    <div>
      <h3>Get Started in 30 Seconds</h3>
      <p class="qs-sub">Connect an AI provider and initialize this workspace to start chatting.</p>
    </div>
    <button type="button" class="btn btn-sm" onclick={() => app.openSettings('models')}>
      Advanced Options
    </button>
  </div>

  {#if !hasSavedKey}
    <div class="qs-picks">
      {#each quickChoices as c (c.id)}
        <button
          type="button"
          class="qs-pick"
          class:active={provider === c.id}
          onclick={() => pickProvider(c.id)}
        >
          <strong>{c.title}</strong>
          <span>{c.note}</span>
        </button>
      {/each}
    </div>

    <form class="qs-form" onsubmit={verifyAndSave}>
      <ProviderModelFields
        {presets}
        bind:provider
        bind:model
        idPrefix="qs"
        allowEmptyProvider={true}
        onProviderChange={() => {
          err = '';
          msg = '';
        }}
      />

      {#if provider && provider !== 'ollama'}
        <label class="qs-field">
          <span>API Key</span>
          <input
            class="input mono"
            type="password"
            bind:value={apiKey}
            placeholder="sk-..."
            autocomplete="off"
          />
        </label>
      {/if}

      <div class="qs-acts">
        <button
          type="submit"
          class="btn btn-primary"
          disabled={busy || !provider || (provider !== 'ollama' && !apiKey.trim())}
        >
          <Icon name="check" size={14} />
          <span>{busy ? 'Verifying & Saving…' : provider === 'ollama' ? 'Enable Local Ollama' : 'Verify & Save Key'}</span>
        </button>
      </div>
    </form>
  {:else}
    <div class="qs-done-row">
      <span class="pill pill-rw">
        <Icon name="check" size={13} />
        <span>AI provider connected</span>
      </span>
      <button type="button" class="btn btn-sm" onclick={() => app.openSettings('models')}>Manage Keys</button>
    </div>
  {/if}

  {#if !isProjectReady}
    <div class="qs-init">
      <div>
        <strong>Workspace setup needed</strong>
        <p class="qs-sub">Creates local <code>.tether/</code> storage for undo snapshots and memory.</p>
      </div>
      <button type="button" class="btn btn-success" disabled={initBusy} onclick={initializeWorkspace}>
        {initBusy ? 'Initializing…' : 'Initialize Workspace'}
      </button>
    </div>
  {/if}

  {#if err}<div class="qs-err">{err}</div>{/if}
  {#if msg}<div class="qs-ok">{msg}</div>{/if}
</div>

<style>
  .qsetup {
    display: flex;
    flex-direction: column;
    gap: 12px;
    border-color: var(--border-strong);
  }

  .qs-head,
  .qs-done-row,
  .qs-init,
  .qs-acts {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }

  .qs-head {
    align-items: flex-start;
  }

  .qs-head h3 {
    margin: 0;
    font-size: 15px;
  }

  .qs-sub {
    margin: 4px 0 0;
    font-size: 12.5px;
    color: var(--text-subtle);
  }

  .qs-picks {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
    gap: 8px;
  }

  .qs-pick {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 3px;
    padding: 9px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-subtle);
    background: var(--bg-panel);
    text-align: left;
  }

  .qs-pick.active {
    border-color: var(--accent);
    background: var(--accent-soft);
  }

  .qs-pick span {
    font-size: 12px;
    color: var(--text-subtle);
  }

  .qs-form {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .qs-field {
    display: flex;
    flex-direction: column;
    gap: 4px;
    font-size: 12px;
    color: var(--text-subtle);
  }

  .qs-init {
    padding-top: 10px;
    border-top: 1px solid var(--border-subtle);
  }

  .qs-err {
    color: var(--danger);
    font-size: 12.5px;
  }

  .qs-ok {
    color: var(--success);
    font-size: 12.5px;
  }
</style>
