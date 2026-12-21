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
  import type { ExternalMCPConfig, SerenaSuggestion, ServerTestResult } from '../../lib/types';
  import Icon from '../Icon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import PaginationBar from '../ui/PaginationBar.svelte';

  const SECRET_MASK = '**********';

  let servers = $state<ExternalMCPConfig[]>([]);
  let serversPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  let serversLoadingMore = $state(false);
  let activeConns = $state<string[]>([]);
  let loadErrors = $state<Record<string, string>>({});
  let serenaSug = $state<SerenaSuggestion | null>(null);
  let importSource = $state('all');
  let importScope = $state('global');

  let editingName = $state<string | null>(null);
  let formName = $state('');
  let formScope = $state('project');
  let formTransport = $state('stdio');
  let formPreset = $state('lazy_readonly');
  let formCommand = $state('');
  let formArgs = $state('');
  let formURL = $state('');
  let formEnvRows = $state<Array<{ key: string; value: string }>>([]);
  let formHeaderRows = $state<Array<{ key: string; value: string }>>([]);
  let formEnabledTools = $state<string[]>([]);
  let formDisabledTools = $state<string[]>([]);
  let testResult = $state<ServerTestResult | null>(null);
  let testedSignature = $state('');
  let mcpBusy = $state(false);
  let mcpErr = $state('');

  async function loadMCP() {
    const limit = refreshWindowLimit(servers.length, 30, 200);
    const res = await apiFetch<{
      servers: ExternalMCPConfig[];
      page?: OffsetPageMeta;
      active_connections?: string[];
      load_errors?: Record<string, string>;
      serena_suggestion?: SerenaSuggestion;
    }>(`/api/v1/mcp${buildOffsetQuery({ limit, offset: 0 })}`).catch(() => null);
    if (res) {
      servers = res.servers ?? [];
      serversPage = res.page ?? { total: servers.length, limit, offset: 0, has_more: false };
      activeConns = res.active_connections ?? [];
      loadErrors = res.load_errors ?? {};
      serenaSug = res.serena_suggestion ?? null;
    }
  }

  async function loadMoreServers() {
    if (serversLoadingMore || !serversPage.has_more) return;
    serversLoadingMore = true;
    try {
      const offset = servers.length;
      const res = await apiFetch<{
        servers: ExternalMCPConfig[];
        page?: OffsetPageMeta;
        active_connections?: string[];
        load_errors?: Record<string, string>;
      }>(`/api/v1/mcp${buildOffsetQuery({ limit: 30, offset })}`).catch(() => null);
      if (res) {
        servers = mergeUniqueByKey(servers, res.servers ?? [], (s) => `${s.scope ?? ''}:${s.name ?? ''}`);
        serversPage = res.page ?? { total: servers.length, limit: 30, offset, has_more: false };
        if (res.active_connections) activeConns = res.active_connections;
        if (res.load_errors) loadErrors = res.load_errors;
      }
    } finally {
      serversLoadingMore = false;
    }
  }

  onMount(loadMCP);

  function currentFormSignature(): string {
    return JSON.stringify({
      name: formName.trim().toLowerCase(),
      scope: formScope,
      transport: formTransport,
      command: formCommand.trim(),
      args: formArgs.trim(),
      url: formURL.trim(),
      env: formEnvRows,
      headers: formHeaderRows,
    });
  }

  function resetMCPForm() {
    editingName = null;
    formName = '';
    formScope = 'project';
    formTransport = 'stdio';
    formPreset = 'lazy_readonly';
    formCommand = '';
    formArgs = '';
    formURL = '';
    formEnvRows = [];
    formHeaderRows = [];
    formEnabledTools = [];
    formDisabledTools = [];
    testResult = null;
    testedSignature = '';
    mcpErr = '';
  }

  function formatShellArgs(args: string[]): string {
    return args
      .map((a) => (/[\s"'\\]/.test(a) ? `"${a.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"` : a))
      .join(' ');
  }

  function parseShellArgs(raw: string): string[] {
    const out: string[] = [];
    let cur = '';
    let quote: '"' | "'" | null = null;
    let esc = false;
    let hasToken = false;
    for (let i = 0; i < raw.length; i++) {
      const ch = raw[i];
      if (esc) {
        cur += ch;
        esc = false;
        hasToken = true;
        continue;
      }
      if (ch === '\\' && quote !== "'") {
        esc = true;
        continue;
      }
      if (quote) {
        if (ch === quote) {
          quote = null;
        } else {
          cur += ch;
        }
        hasToken = true;
        continue;
      }
      if (ch === '"' || ch === "'") {
        quote = ch;
        hasToken = true;
        continue;
      }
      if (/\s/.test(ch)) {
        if (hasToken) {
          out.push(cur);
          cur = '';
          hasToken = false;
        }
        continue;
      }
      cur += ch;
      hasToken = true;
    }
    if (hasToken) out.push(cur);
    return out;
  }

  function editServer(s: ExternalMCPConfig) {
    editingName = s.name ?? '';
    formName = s.name ?? '';
    formScope = s.scope || 'project';
    formTransport = s.transport || 'stdio';
    formPreset = s.preset || 'lazy_readonly';
    formCommand = s.command || '';
    formArgs = formatShellArgs(s.args ?? []);
    formURL = s.url || '';
    formEnvRows = Object.entries(s.env ?? {}).map(([key, value]) => ({ key, value }));
    formHeaderRows = Object.entries(s.headers ?? {}).map(([key, value]) => ({ key, value }));
    formEnabledTools = [...(s.enabled_tools ?? [])];
    formDisabledTools = [...(s.disabled_tools ?? [])];
    testResult = null;
    testedSignature = '';
    mcpErr = '';
  }

  function buildMCPPayload(enabled: boolean): ExternalMCPConfig & { replace_secrets?: boolean } {
    const env: Record<string, string> = {};
    for (const r of formEnvRows) {
      if (r.key.trim()) env[r.key.trim()] = r.value;
    }
    const headers: Record<string, string> = {};
    for (const r of formHeaderRows) {
      if (r.key.trim()) headers[r.key.trim()] = r.value;
    }
    const args = formArgs.trim() ? parseShellArgs(formArgs.trim()) : [];
    const isEdit = editingName !== null;
    return {
      name: formName.trim(),
      scope: formScope,
      transport: formTransport,
      preset: formPreset,
      command: formTransport === 'stdio' ? formCommand.trim() : undefined,
      args: formTransport === 'stdio' ? args : undefined,
      env: isEdit || Object.keys(env).length > 0 ? env : undefined,
      url: formTransport !== 'stdio' ? formURL.trim() : undefined,
      headers: isEdit || Object.keys(headers).length > 0 ? headers : undefined,
      enabled,
      enabled_tools: isEdit || formEnabledTools.length > 0 ? formEnabledTools : undefined,
      disabled_tools: isEdit || formDisabledTools.length > 0 ? formDisabledTools : undefined,
      ...(isEdit ? { replace_secrets: true } : {}),
    };
  }

  const isTestedForCurrentForm = $derived(
    Boolean(testResult?.ok) && testedSignature === currentFormSignature()
  );

  async function testMCPForm() {
    mcpErr = '';
    const trimmed = formName.trim();
    if (!trimmed) {
      mcpErr = 'Server name is required.';
      return;
    }
    if (!editingName && servers.some((s) => (s.name ?? '').toLowerCase() === trimmed.toLowerCase())) {
      mcpErr = `Server "${trimmed}" already exists (case-insensitive).`;
      return;
    }
    mcpBusy = true;
    try {
      const payload = buildMCPPayload(false);
      const res = await apiFetch<ServerTestResult>('/api/v1/mcp/test', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      testResult = res;
      if (res.ok) {
        testedSignature = currentFormSignature();
      } else {
        mcpErr = res.error || 'Connection test failed.';
      }
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : 'Connection test failed.';
    } finally {
      mcpBusy = false;
    }
  }

  async function resyncSession(showToast = false) {
    try {
      const rep = await apiFetch<{ active_tools?: string[]; changed?: boolean }>('/api/v1/mcp/resync', {
        method: 'POST',
        body: '{}',
      });
      await loadMCP();
      if (showToast) {
        const count = rep.active_tools?.length ?? 0;
        app.notify(
          rep.changed
            ? `Session MCP resynced (${count} active tool(s)).`
            : `Session MCP up to date (${count} active tool(s)).`,
          'success'
        );
      }
    } catch (ex) {
      if (showToast) {
        mcpErr = ex instanceof Error ? ex.message : 'Failed to resync active session MCP.';
      }
    }
  }

  async function saveMCP(enable: boolean) {
    mcpErr = '';
    const trimmed = formName.trim();
    if (!trimmed) {
      mcpErr = 'Server name is required.';
      return;
    }
    if (!editingName && servers.some((s) => (s.name ?? '').toLowerCase() === trimmed.toLowerCase())) {
      mcpErr = `Server "${trimmed}" already exists (case-insensitive).`;
      return;
    }
    if (enable && !isTestedForCurrentForm) {
      mcpErr = 'Run Test Connection before enabling this server.';
      return;
    }
    mcpBusy = true;
    try {
      const payload = buildMCPPayload(enable);
      if (editingName) {
        await apiFetch(`/api/v1/mcp/${encodeURIComponent(editingName)}`, {
          method: 'PATCH',
          body: JSON.stringify(payload),
        });
      } else {
        await apiFetch('/api/v1/mcp', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
      }
      resetMCPForm();
      if (enable) {
        await resyncSession(false);
      } else {
        await loadMCP();
      }
      app.notify(enable ? `Saved & enabled MCP "${trimmed}".` : `Saved MCP draft "${trimmed}".`, 'success');
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : 'Failed to save MCP server.';
    } finally {
      mcpBusy = false;
    }
  }

  async function testExistingServer(name: string) {
    mcpBusy = true;
    mcpErr = '';
    try {
      const res = await apiFetch<ServerTestResult>('/api/v1/mcp/test', {
        method: 'POST',
        body: JSON.stringify({ name }),
      });
      testResult = res;
      if (res.ok) {
        if (editingName && editingName.toLowerCase() === name.toLowerCase()) {
          testedSignature = currentFormSignature();
        }
        app.notify(`MCP "${name}" passed (${res.filtered_tool_count}/${res.raw_tool_count} tools, ${res.latency_ms}ms)`, 'success');
      } else {
        mcpErr = res.error || `Test failed for ${name}`;
      }
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : `Test failed for ${name}`;
    } finally {
      mcpBusy = false;
    }
  }

  async function toggleServer(s: ExternalMCPConfig) {
    if (!s.name) return;
    mcpBusy = true;
    mcpErr = '';
    try {
      await apiFetch(`/api/v1/mcp/${encodeURIComponent(s.name)}/toggle`, {
        method: 'POST',
        body: JSON.stringify({ enabled: !s.enabled }),
      });
      await resyncSession(false);
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : 'Run Test Connection first before enabling.';
    } finally {
      mcpBusy = false;
    }
  }

  let confirmDeleteName = $state('');

  async function deleteServer(s: ExternalMCPConfig) {
    if (!s.name || mcpBusy) return;
    if (confirmDeleteName !== s.name) {
      confirmDeleteName = s.name;
      return;
    }
    confirmDeleteName = '';
    mcpBusy = true;
    mcpErr = '';
    try {
      await apiFetch(`/api/v1/mcp/${encodeURIComponent(s.name)}?scope=${encodeURIComponent(s.scope || '')}`, {
        method: 'DELETE',
      });
      if (editingName === s.name) {
        resetMCPForm();
      }
      await resyncSession(false);
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : 'Failed to delete MCP server';
    } finally {
      mcpBusy = false;
    }
  }

  async function importIDEs() {
    mcpBusy = true;
    try {
      const res = await apiFetch<{ imported?: Array<{ name: string }> }>('/api/v1/mcp/import', {
        method: 'POST',
        body: JSON.stringify({ source: importSource, scope: importScope }),
      });
      await loadMCP();
      app.notify(`Imported ${res.imported?.length ?? 0} MCP draft(s).`, 'info');
    } catch (ex) {
      mcpErr = ex instanceof Error ? ex.message : 'IDE import failed';
    } finally {
      mcpBusy = false;
    }
  }

  function toggleToolAllow(toolName: string) {
    if (formDisabledTools.includes(toolName)) {
      formDisabledTools = formDisabledTools.filter((t) => t !== toolName);
    } else {
      formDisabledTools = [...formDisabledTools, toolName];
    }
  }
</script>

<div class="mcp-panel">
  <header class="panel-head">
    <div>
      <h2>MCP Servers</h2>
      <p class="subtitle">Connect external Model Context Protocol tools. New servers default to read-only safe presets.</p>
    </div>
    <button type="button" class="btn btn-sm" disabled={mcpBusy} onclick={() => resyncSession(true)}>Resync Session</button>
  </header>

  <div class="mcp-grid">
    <!-- Left column: Configured Servers -->
    <section class="card mcp-col">
      <div class="sec-head">
        <h3>Configured Servers ({servers.length})</h3>
        <div class="imp-row">
          <select class="select sm-sel" aria-label="Import IDE source" bind:value={importSource}>
            <option value="all">All IDEs</option>
            <option value="agy">Antigravity</option>
            <option value="claude">Claude Code</option>
            <option value="cursor">Cursor</option>
          </select>
          <select class="select sm-sel" aria-label="Import scope" bind:value={importScope}>
            <option value="global">Global</option>
            <option value="project">Project</option>
          </select>
          <button type="button" class="btn btn-sm" disabled={mcpBusy} onclick={importIDEs}>Import from IDE</button>
        </div>
      </div>

      {#if serenaSug?.recommended}
        <div class="serena-banner">
          <strong>Suggestion:</strong> {serenaSug.recommendation}
        </div>
      {/if}

      {#if mcpErr}<div class="err-txt">{mcpErr}</div>{/if}

      {#if servers.length === 0}
        <EmptyState message="No external MCP servers configured yet." />
      {:else}
        <div class="srv-list">
          {#each servers as s (`${s.scope}:${s.name}`)}
            <div class="card srv-item">
              <div class="srv-top">
                <div class="srv-id">
                  <strong class="mono">{s.name}</strong>
                  <span class="pill pill-muted">{s.transport || 'stdio'}</span>
                  <span class="pill pill-muted">{s.scope || 'project'}</span>
                  <span class="pill" class:pill-crew={s.preset === 'lazy_readonly'} class:pill-plan={s.preset !== 'lazy_readonly'}>
                    {s.preset || 'lazy_readonly'}
                  </span>
                  {#if activeConns.includes(s.name ?? '')}
                    <span class="pill pill-rw">Active</span>
                  {/if}
                </div>
                <div class="srv-btns">
                  <button type="button" class="btn btn-sm" disabled={mcpBusy} onclick={() => testExistingServer(s.name!)}>Test</button>
                  <button type="button" class="btn btn-sm" onclick={() => editServer(s)}>Edit</button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    class:btn-success={!s.enabled}
                    class:btn-warn={s.enabled}
                    disabled={mcpBusy}
                    onclick={() => toggleServer(s)}
                  >
                    {s.enabled ? 'Disable' : 'Enable'}
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-danger"
                    disabled={mcpBusy}
                    aria-label={confirmDeleteName === s.name ? `Confirm delete ${s.name}` : `Delete ${s.name}`}
                    onclick={() => deleteServer(s)}
                    onblur={() => {
                      if (confirmDeleteName === s.name) confirmDeleteName = '';
                    }}
                  >
                    {#if confirmDeleteName === s.name}
                      <span>Confirm?</span>
                    {:else}
                      <Icon name="close" size={12} />
                    {/if}
                  </button>
                </div>
              </div>
              <div class="srv-cmd mono">
                {s.transport === 'http' || s.transport === 'sse'
                  ? s.url
                  : `${s.command || ''} ${(s.args ?? []).join(' ')}`}
              </div>
              {#if loadErrors[s.name ?? '']}
                <div class="err-txt">{loadErrors[s.name ?? '']}</div>
              {/if}
            </div>
          {/each}
        </div>
        <PaginationBar
          itemLabel="servers"
          loaded={servers.length}
          total={serversPage.total}
          hasMore={serversPage.has_more}
          loading={serversLoadingMore}
          onload={loadMoreServers}
        />
      {/if}
    </section>

    <!-- Right column: Add / Edit Server Form -->
    <section class="card mcp-col">
      <div class="sec-head">
        <h3>{editingName ? `Edit "${editingName}"` : 'Add MCP Server'}</h3>
        {#if editingName}
          <button type="button" class="btn btn-sm" onclick={resetMCPForm}>New Server</button>
        {/if}
      </div>

      <div class="frow2">
        <label class="field">
          <span>Server Name</span>
          <input class="input mono" bind:value={formName} disabled={Boolean(editingName)} placeholder="serena" />
        </label>
        <label class="field">
          <span>Config Scope</span>
          <select class="select" bind:value={formScope}>
            <option value="project">Project (.tether/mcp.json)</option>
            <option value="global">Global (~/.config/tether/mcp.json)</option>
          </select>
        </label>
      </div>

      <div class="frow2">
        <label class="field">
          <span>Transport</span>
          <select class="select" bind:value={formTransport}>
            <option value="stdio">stdio</option>
            <option value="http">http</option>
            <option value="sse">sse</option>
          </select>
        </label>
        <label class="field">
          <span>Tool Permission Preset</span>
          <select class="select" bind:value={formPreset}>
            <option value="lazy_readonly">Read-Only (Recommended)</option>
            <option value="full">Full Access</option>
            <option value="custom">Custom Filter</option>
          </select>
        </label>
      </div>

      {#if formTransport === 'stdio'}
        <div class="frow2">
          <label class="field">
            <span>Command</span>
            <input class="input mono" bind:value={formCommand} placeholder="uvx / npx / binary" />
          </label>
          <label class="field">
            <span>Arguments</span>
            <input class="input mono" bind:value={formArgs} placeholder="--arg1 val1" />
          </label>
        </div>
      {:else}
        <label class="field">
          <span>Endpoint URL</span>
          <input class="input mono" bind:value={formURL} placeholder="http://127.0.0.1:8000/mcp" />
        </label>
      {/if}

      <div class="kv-sec">
        <div class="kv-head">
          <span>Environment &amp; Headers (masked as <code>{SECRET_MASK}</code>)</span>
          <div class="kv-adds">
            <button type="button" class="btn btn-sm" onclick={() => (formEnvRows = [...formEnvRows, { key: '', value: '' }])}>+ Env</button>
            <button type="button" class="btn btn-sm" onclick={() => (formHeaderRows = [...formHeaderRows, { key: '', value: '' }])}>+ Header</button>
          </div>
        </div>
        {#each formEnvRows as row, idx}
          <div class="kv-row">
            <input class="input mono" placeholder="ENV_KEY" bind:value={row.key} />
            <input class="input mono" placeholder="value or **********" bind:value={row.value} />
            <button
              type="button"
              class="btn btn-sm btn-danger"
              aria-label="Remove env variable"
              onclick={() => (formEnvRows = formEnvRows.filter((_, i) => i !== idx))}
            >
              <Icon name="close" size={12} />
            </button>
          </div>
        {/each}
        {#each formHeaderRows as row, idx}
          <div class="kv-row">
            <input class="input mono" placeholder="Authorization" bind:value={row.key} />
            <input class="input mono" placeholder="Bearer ... or **********" bind:value={row.value} />
            <button
              type="button"
              class="btn btn-sm btn-danger"
              aria-label="Remove header"
              onclick={() => (formHeaderRows = formHeaderRows.filter((_, i) => i !== idx))}
            >
              <Icon name="close" size={12} />
            </button>
          </div>
        {/each}
      </div>

      <div class="mcp-form-acts">
        <button type="button" class="btn btn-crew" disabled={mcpBusy} onclick={testMCPForm}>
          {mcpBusy ? 'Testing…' : '1. Test Connection'}
        </button>
        <button type="button" class="btn" disabled={mcpBusy} onclick={() => saveMCP(false)}>Save Draft</button>
        <button type="button" class="btn btn-primary" disabled={mcpBusy || !isTestedForCurrentForm} onclick={() => saveMCP(true)}>
          2. Save &amp; Enable
        </button>
      </div>

      {#if testResult}
        <div class="test-card">
          <div class="test-head">
            <span class="pill" class:pill-rw={testResult.ok} class:pill-danger={!testResult.ok}>
              {testResult.ok ? `Connected (${testResult.latency_ms}ms)` : 'Test Failed'}
            </span>
            <span class="num muted">{testResult.filtered_tool_count}/{testResult.raw_tool_count} tools active</span>
          </div>
          {#if testResult.warnings?.length}
            <div class="warn-txt">{testResult.warnings.join('; ')}</div>
          {/if}
          {#if testResult.tools?.length}
            <div class="tool-grid pane-scroll">
              {#each testResult.tools as t (t.name)}
                {@const toolKey = t.original_name || t.name}
                <label class="tool-chk" title={t.name}>
                  <input
                    type="checkbox"
                    checked={!formDisabledTools.includes(toolKey)}
                    onchange={() => toggleToolAllow(toolKey)}
                  />
                  <span class="mono">{toolKey}</span>
                </label>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    </section>
  </div>
</div>

<style>
  .mcp-panel {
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

  .mcp-grid {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 14px;
    align-items: start;
  }

  @media (max-width: 960px) {
    .mcp-grid {
      grid-template-columns: 1fr;
    }
  }

  .mcp-col {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .sec-head,
  .srv-top,
  .kv-head,
  .test-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .sec-head h3 {
    margin: 0;
    font-size: 14px;
  }

  .imp-row,
  .srv-id,
  .srv-btns,
  .kv-adds,
  .mcp-form-acts {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .sm-sel {
    width: auto;
    padding: 4px 8px;
    font-size: 12px;
  }

  .serena-banner {
    background: var(--bg-surface);
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    font-size: 12.5px;
  }

  .srv-list {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .srv-item {
    padding: 10px;
    background: var(--bg-surface);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .srv-cmd {
    font-size: 11.5px;
    color: var(--text-muted);
    word-break: break-all;
  }

  .frow2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 10px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 4px;
    font-size: 12px;
    color: var(--text-muted);
  }

  .kv-sec {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 12px;
    color: var(--text-muted);
  }

  .kv-row {
    display: grid;
    grid-template-columns: 1fr 1.2fr auto;
    gap: 6px;
  }

  .test-card {
    background: var(--bg-surface);
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    padding: 10px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .tool-grid {
    max-height: 180px;
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(170px, 1fr));
    gap: 4px;
  }

  .tool-chk {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 11.5px;
  }

  .err-txt {
    color: var(--danger);
    font-size: 12px;
  }

  .warn-txt {
    color: var(--warn);
    font-size: 12px;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }
</style>
