<script lang="ts">
  import { onMount } from 'svelte';
  import { apiFetch } from '../../lib/api';
  import { app } from '../../lib/store.svelte';
  import type { KeyHealthEntry, MaskedKeyView, SetupStatusResponse } from '../../lib/types';
  import Icon from '../Icon.svelte';
  import ProviderModelFields from '../shared/ProviderModelFields.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import SectionCard from '../ui/SectionCard.svelte';

  let status = $state<SetupStatusResponse | null>(null);
  let loading = $state(false);
  let probing = $state(false);
  let saving = $state(false);
  let apiKeyInputEl = $state<HTMLInputElement | null>(null);

  let provider = $state('');
  let apiKey = $state('');
  let baseUrl = $state('');
  let model = $state('');
  let label = $state('');
  let priority = $state(1);
  let probeResults = $state<KeyHealthEntry[]>([]);
  let formMsg = $state('');
  let formErr = $state('');

  const presets = $derived(status?.presets ?? []);
  const selectedPreset = $derived(presets.find((p) => p.name === provider));
  const keys = $derived(status?.keys ?? []);
  const multiKey = $derived(keys.length > 1);

  const providerCards = [
    {
      id: 'deepseek',
      title: 'DeepSeek',
      badge: 'Recommended',
      desc: 'Fast reasoning with automatic prompt-cache savings.',
      hint: 'Requires DeepSeek API key (sk-...)',
    },
    {
      id: 'openrouter',
      title: 'OpenRouter',
      badge: 'Multi-Model',
      desc: 'One key for Claude, DeepSeek, GPT-4o, and Gemini.',
      hint: 'Requires OpenRouter key (sk-or-...)',
    },
    {
      id: 'openai',
      title: 'OpenAI / Gemini / Groq',
      badge: 'Cloud',
      desc: 'Connect an official API key from OpenAI, Google, or Groq.',
      hint: 'Pick provider below and paste API key',
    },
    {
      id: 'ollama',
      title: 'Ollama (Local)',
      badge: 'Free & Private',
      desc: 'Run local models on your machine without a cloud key.',
      hint: 'No API key required',
    },
  ];

  async function loadStatus() {
    loading = true;
    try {
      const res = await apiFetch<SetupStatusResponse>('/api/v1/setup/status');
      status = res;
      app.setupStatus = res;
      if (res.active_provider && !provider) {
        provider = res.active_provider;
      }
      if (res.active_model && !model) {
        model = res.active_model;
      }
    } catch (ex) {
      formErr = ex instanceof Error ? ex.message : 'Failed to load model settings';
    } finally {
      loading = false;
    }
  }

  onMount(loadStatus);

  function onProviderChange(nextProv: string) {
    provider = nextProv;
    const preset = presets.find((p) => p.name === nextProv);
    baseUrl = '';
    model = preset?.default_model ?? '';
  }

  function pickRecommended(id: string) {
    onProviderChange(id);
    if (id !== 'ollama') {
      setTimeout(() => apiKeyInputEl?.focus(), 30);
    }
  }

  async function probeAll(single = false) {
    probing = true;
    formErr = '';
    formMsg = '';
    try {
      const body = single
        ? { provider, api_key: apiKey.trim(), base_url: baseUrl.trim(), model: model.trim() }
        : {};
      const res = await apiFetch<{ results: KeyHealthEntry[] }>('/api/v1/keys/probe', {
        method: 'POST',
        body: JSON.stringify(body),
      });
      probeResults = res.results ?? [];
      await loadStatus();
      const okCount = probeResults.filter((r) => r.healthy).length;
      const failCount = probeResults.length - okCount;
      if (probeResults.length === 0) {
        formMsg = 'No enabled keys found to test.';
      } else if (okCount === 0) {
        const firstErr = probeResults.find((r) => !r.healthy)?.reason;
        formErr = firstErr
          ? `Key verification failed: ${firstErr}`
          : `All ${failCount} key(s) failed verification.`;
      } else if (failCount > 0) {
        formMsg = `Verified ${okCount}/${probeResults.length} key(s); ${failCount} failed.`;
      } else {
        formMsg = `Verified ${okCount} key(s) successfully.`;
      }
    } catch (ex) {
      formErr = ex instanceof Error ? ex.message : 'Key verification failed';
    } finally {
      probing = false;
    }
  }

  async function saveKey(e?: Event) {
    if (e) e.preventDefault();
    if (!provider) {
      formErr = 'Select an AI provider first.';
      return;
    }
    saving = true;
    formErr = '';
    formMsg = '';
    try {
      await apiFetch('/api/v1/keys', {
        method: 'PUT',
        body: JSON.stringify({
          provider,
          api_key: apiKey.trim() || (provider === 'ollama' ? 'ollama-local' : ''),
          label: label.trim() || undefined,
          base_url: baseUrl.trim() || undefined,
          model: model.trim() || undefined,
          priority,
          enabled: true,
        }),
      });
      apiKey = '';
      await Promise.all([loadStatus(), app.refreshStatusLight()]);
      formMsg = `Saved ${provider} credentials locally (0600 permissions).`;
      await probeAll(false);
    } catch (ex) {
      formErr = ex instanceof Error ? ex.message : 'Failed to save API key';
    } finally {
      saving = false;
    }
  }

  async function switchActiveModel(nextProvider: string, nextModel: string) {
    try {
      await apiFetch('/api/v1/settings', {
        method: 'PUT',
        body: JSON.stringify({
          provider: nextProvider,
          model: nextModel,
        }),
      });
      await Promise.all([loadStatus(), app.refreshStatusLight()]);
      app.notify(`Active model set to ${nextProvider} / ${nextModel}`, 'success');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to switch model', 'error');
    }
  }

  async function toggleKeyEnabled(k: MaskedKeyView) {
    const entries = keys
      .filter((x) => x.provider === k.provider)
      .map((x) => ({
        id: x.id,
        label: x.label,
        api_key: x.masked_key || '',
        base_url: x.base_url,
        model: x.model,
        priority: x.priority,
        enabled: x.id === k.id ? !x.enabled : x.enabled,
      }));
    try {
      await apiFetch('/api/v1/keys', {
        method: 'PUT',
        body: JSON.stringify({ provider: k.provider, entries }),
      });
      await Promise.all([loadStatus(), app.refreshStatusLight()]);
    } catch (ex) {
      formErr = ex instanceof Error ? ex.message : 'Failed to update key state';
    }
  }

  let confirmRemoveKeyId = $state('');

  async function removeKey(k: MaskedKeyView) {
    if (confirmRemoveKeyId !== k.id) {
      confirmRemoveKeyId = k.id;
      return;
    }
    confirmRemoveKeyId = '';
    const remaining = keys
      .filter((x) => x.provider === k.provider && x.id !== k.id)
      .map((x) => ({
        id: x.id,
        label: x.label,
        api_key: x.masked_key || '',
        base_url: x.base_url,
        model: x.model,
        priority: x.priority,
        enabled: x.enabled,
      }));
    try {
      await apiFetch('/api/v1/keys', {
        method: 'PUT',
        body: JSON.stringify({ provider: k.provider, entries: remaining }),
      });
      await Promise.all([loadStatus(), app.refreshStatusLight()]);
      formMsg = `Removed ${k.provider} key.`;
    } catch (ex) {
      formErr = ex instanceof Error ? ex.message : 'Failed to remove key';
    }
  }
</script>

<div class="mk-panel">
  <header class="panel-head">
    <div>
      <h2>AI Models &amp; API Keys</h2>
      <p class="subtitle">Connect a cloud provider key or local Ollama server. Credentials stay on your machine.</p>
    </div>
    {#if status?.active_provider}
      <span class="pill pill-rw mono">{status.active_provider} / {status.active_model || 'default'}</span>
    {/if}
  </header>

  <!-- Quick pick provider cards -->
  <SectionCard title="Choose a Provider">
    <div class="prov-grid">
      {#each providerCards as c (c.id)}
        <button
          type="button"
          class="prov-card"
          class:selected={provider === c.id}
          onclick={() => pickRecommended(c.id)}
        >
          <div class="pc-top">
            <strong>{c.title}</strong>
            <span class="pill pill-muted">{c.badge}</span>
          </div>
          <p class="pc-desc">{c.desc}</p>
          <span class="pc-hint">{c.hint}</span>
        </button>
      {/each}
    </div>
  </SectionCard>

  <!-- Add / Update Key Form -->
  <form class="card sec" onsubmit={saveKey}>
    <div class="sec-title">{provider ? `Configure ${provider}` : 'Add Provider Key'}</div>

    <ProviderModelFields
      {presets}
      bind:provider
      bind:model
      idPrefix="mk"
      allowEmptyProvider={true}
      onProviderChange={() => (baseUrl = '')}
    />

    {#if provider !== 'ollama'}
      <label class="field">
        <span>API Key</span>
        <input
          bind:this={apiKeyInputEl}
          class="input mono"
          type="password"
          bind:value={apiKey}
          placeholder="sk-..."
          autocomplete="off"
        />
      </label>
    {/if}

    <details class="adv-details" open={true}>
      <summary>Key Pool &amp; Failover Options</summary>
      <div class="adv-body">
        <div class="frow3">
          <label class="field">
            <span>Custom Endpoint URL</span>
            <input class="input mono" bind:value={baseUrl} placeholder={selectedPreset?.base_url || 'Default endpoint'} />
          </label>
          <label class="field">
            <span>Key Label</span>
            <input class="input" bind:value={label} placeholder="primary / team" />
          </label>
          <label class="field">
            <span>Failover Priority</span>
            <input class="input num" type="number" min="1" max="99" bind:value={priority} />
          </label>
        </div>
      </div>
    </details>

    {#if formErr}
      <div class="msg-err">{formErr}</div>
    {/if}
    {#if formMsg}
      <div class="msg-ok">{formMsg}</div>
    {/if}

    <div class="form-acts">
      <button type="submit" class="btn btn-primary" disabled={saving || !provider}>
        <Icon name="check" size={14} />
        <span>{saving ? 'Saving & Testing…' : 'Verify & Save Key'}</span>
      </button>
      {#if keys.length > 0}
        <button type="button" class="btn" disabled={probing || loading} onclick={() => probeAll(false)}>
          {probing ? 'Testing Keys…' : 'Test Saved Keys'}
        </button>
      {/if}
    </div>
  </form>

  <!-- Saved Keys List -->
  <section class="card sec">
    <div class="sec-head">
      <div class="sec-title">Saved Credentials ({keys.length})</div>
      {#if loading}
        <span class="muted">Refreshing…</span>
      {/if}
    </div>

    {#if keys.length === 0}
      <EmptyState message="No saved keys yet." hint="Pick a provider above to get started." />
    {:else}
      <div class="key-list">
        {#each keys as k (`${k.provider}:${k.id}`)}
          {@const isActive = status?.active_provider === k.provider && (!k.model || status?.active_model === k.model)}
          <div class="key-row">
            <div class="key-info">
              <div class="key-top">
                <strong class="mono">{k.provider}</strong>
                {#if k.label}
                  <span class="pill pill-muted">{k.label}</span>
                {/if}
                {#if k.model}
                  <span class="mono muted">{k.model}</span>
                {/if}
                {#if isActive}
                  <span class="pill pill-rw">Active</span>
                {/if}
                <span class="pill" class:pill-rw={k.enabled} class:pill-muted={!k.enabled}>
                  {k.enabled ? 'Enabled' : 'Disabled'}
                </span>
                <span class="pill pill-muted num">Priority {k.priority}</span>
              </div>
              <div class="key-sub mono">
                {k.masked_key || (k.has_key ? '••••••••' : 'No key')}
                {#if k.base_url}
                  · {k.base_url}
                {/if}
                {#if k.health && !k.health.healthy && k.health.reason}
                  <span class="err-inline"> · {k.health.reason}</span>
                {/if}
              </div>
            </div>

            <div class="key-acts">
              {#if !isActive && k.enabled}
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => switchActiveModel(k.provider, k.model || presets.find((p) => p.name === k.provider)?.default_model || '')}
                >
                  Use Default
                </button>
              {/if}
              <button type="button" class="btn btn-sm" onclick={() => toggleKeyEnabled(k)}>
                {k.enabled ? 'Disable' : 'Enable'}
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                aria-label={confirmRemoveKeyId === k.id ? `Confirm remove ${k.provider} key` : `Remove ${k.provider} key`}
                onclick={() => removeKey(k)}
                onblur={() => {
                  if (confirmRemoveKeyId === k.id) confirmRemoveKeyId = '';
                }}
              >
                {#if confirmRemoveKeyId === k.id}
                  <span>Confirm?</span>
                {:else}
                  <Icon name="close" size={12} />
                {/if}
              </button>
            </div>
          </div>
        {/each}
      </div>
    {/if}

    {#if probeResults.length > 0}
      <div class="probe-list">
        {#each probeResults as r (`${r.provider}:${r.key_id}`)}
          <div class="probe-row">
            <span class="mono">{r.provider} ({r.key_id || 'default'})</span>
            <span class="pill" class:pill-rw={r.healthy} class:pill-danger={!r.healthy}>
              {r.healthy ? `OK (${r.latency_ms}ms)` : r.reason || `HTTP ${r.status_code || 'Error'}`}
            </span>
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>

<style>
  .mk-panel {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .panel-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
    flex-wrap: wrap;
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

  .sec {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .sec-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .sec-title {
    font-size: 14px;
    font-weight: 600;
    color: var(--text);
  }

  .prov-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(190px, 1fr));
    gap: 8px;
  }

  .prov-card {
    text-align: left;
    border: 1px solid var(--border-subtle);
    background: var(--bg-surface);
    border-radius: var(--radius-md);
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 5px;
    min-height: 0;
    cursor: pointer;
    transition: border-color var(--transition-fast), background var(--transition-fast);
  }

  .prov-card:hover {
    border-color: var(--border-strong);
    background: var(--bg-elevated);
  }

  .prov-card.selected {
    border-color: var(--accent);
    background: var(--accent-soft);
  }

  .prov-card.selected .pc-desc,
  .prov-card.selected .pc-hint {
    color: var(--text);
  }

  .pc-top {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 6px;
  }

  .pc-desc {
    margin: 0;
    font-size: 12px;
    color: var(--text-muted);
    line-height: 1.4;
  }

  .pc-hint {
    font-size: 11px;
    color: var(--text-subtle);
  }

  .frow3 {
    display: grid;
    grid-template-columns: 1.4fr 1fr 0.7fr;
    gap: 10px;
  }

  @media (max-width: 720px) {
    .frow3 {
      grid-template-columns: 1fr;
    }
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 12.5px;
    color: var(--text-muted);
  }

  .adv-details {
    border-top: 1px solid var(--border-subtle);
    padding-top: 8px;
  }

  .adv-details summary {
    cursor: pointer;
    font-size: 12.5px;
    font-weight: 500;
    color: var(--text-muted);
    user-select: none;
  }

  .adv-body {
    margin-top: 10px;
  }

  .form-acts {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .msg-err {
    color: var(--danger);
    font-size: 12.5px;
  }

  .msg-ok {
    color: var(--success);
    font-size: 12.5px;
  }

  .muted {
    font-size: 12.5px;
    color: var(--text-muted);
  }

  .key-list,
  .probe-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .key-row,
  .probe-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 10px;
    padding: 8px 10px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--bg-surface);
    flex-wrap: wrap;
  }

  .key-info {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
  }

  .key-top {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .key-sub {
    font-size: 11.5px;
    color: var(--text-muted);
  }

  .err-inline {
    color: var(--danger);
  }

  .key-acts {
    display: flex;
    align-items: center;
    gap: 6px;
  }
</style>
