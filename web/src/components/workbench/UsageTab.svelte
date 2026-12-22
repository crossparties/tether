<script lang="ts">
  import { onMount } from 'svelte';
  import { app } from '../../lib/store.svelte';
  import EmptyState from '../ui/EmptyState.svelte';

  onMount(() => {
    void app.refreshTelemetry(true);
  });

  $effect(() => {
    // Re-sync observatory whenever active thread changes while Usage tab is open.
    const _tid = app.activeThreadId;
    void _tid;
    void app.refreshTelemetry(false);
  });

  const mainM = $derived(app.tokens?.main);
  const ctxWin = $derived(app.telemetry?.context_window || app.tokens?.context_window || 128000);
  const pressurePct = $derived(Math.min(100, Math.round((mainM?.context_pressure ?? 0) * 1000) / 10));
  const cachePct = $derived(Math.min(100, Math.round((mainM?.cache_hit_ratio ?? 0) * 1000) / 10));
  const entries = $derived(
    (app.tokens?.entries?.length ? app.tokens.entries : app.telemetry?.aggregates) ?? []
  );
  const anatomy = $derived(app.telemetry?.latest_anatomy);
  const anatomyTotal = $derived(
    anatomy
      ? anatomy.sys + anatomy.repomap + anatomy.tools + anatomy.chat + anatomy.tool_out + anatomy.condense
      : 0
  );
  const topTools = $derived(app.telemetry?.top_tools ?? []);
  const hotFiles = $derived(app.telemetry?.hot_files ?? []);
  const rtState = $derived(app.telemetry?.runtime_state ?? null);
  const dbStats = $derived(app.telemetry?.db_stats ?? null);
  const cacheStats = $derived(app.cacheStatus);
  const savedTokens = $derived(app.telemetry?.saved_tokens_est ?? dbStats?.total_saved_tokens_est ?? 0);
  const readOnlySteps = $derived(rtState?.readonly_steps ?? 0);
  const readBudgetPct = $derived(Math.min(100, Math.round((readOnlySteps / 45) * 100)));

  function fmtBytes(n: number | undefined): string {
    const v = n ?? 0;
    if (v >= 1024 * 1024) return `${(v / (1024 * 1024)).toFixed(2)} MB`;
    if (v >= 1024) return `${(v / 1024).toFixed(1)} KB`;
    return `${v} B`;
  }

  function fmtTok(n: number | undefined): string {
    const v = n ?? 0;
    if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
    if (v >= 1_000) return `${(v / 1_000).toFixed(1)}k`;
    return `${v}`;
  }
</script>

<div class="usage-tab pane-scroll">
  <!-- 1. Main Context Pressure & Compact Control -->
  <div class="card meter-card">
    <div class="meter-head">
      <div>
        <span class="pill pill-main">Main Context Pressure</span>
        <div class="muted">Per-turn tokens vs {ctxWin.toLocaleString()} window (72% auto-compacts)</div>
      </div>
      <div class="meter-right">
        <span class="num big">{pressurePct}%</span>
        <button
          class="btn btn-sm btn-warn"
          disabled={app.compacting || app.turnActive}
          onclick={() => app.compactNow()}
        >
          {app.compacting ? 'Compacting…' : 'Compact Now'}
        </button>
      </div>
    </div>
    <div class="bar-track">
      <div
        class="bar-fill"
        class:warn={pressurePct >= 72}
        style:width={`${pressurePct}%`}
      ></div>
    </div>
    <div class="num sub-line">
      Last turn: {(mainM?.last_turn_tokens ?? 0).toLocaleString()} / {ctxWin.toLocaleString()} tok
      {#if mainM?.last_ttft_ms}
        • TTFT {mainM.last_ttft_ms} ms
      {/if}
      {#if rtState}
        • Epoch #{rtState.condense_epoch}
      {/if}
    </div>
  </div>

  <!-- 2. Context Anatomy Stacked Bar -->
  <div class="card meter-card">
    <div class="sec-title">
      <span>Context Anatomy (Last Prompt)</span>
      <span class="num muted">{anatomyTotal > 0 ? `~${fmtTok(anatomyTotal)} tok` : 'Idle'}</span>
    </div>
    {#if anatomy && anatomyTotal > 0}
      <div class="wf-bar anatomy-bar">
        {#if anatomy.sys > 0}
          <div class="seg-sys" style:width={`${(anatomy.sys / anatomyTotal) * 100}%`} title="System: {anatomy.sys} tok"></div>
        {/if}
        {#if anatomy.repomap > 0}
          <div class="seg-repo" style:width={`${(anatomy.repomap / anatomyTotal) * 100}%`} title="RepoMap: {anatomy.repomap} tok"></div>
        {/if}
        {#if anatomy.tools > 0}
          <div class="seg-tools" style:width={`${(anatomy.tools / anatomyTotal) * 100}%`} title="Tools schema: {anatomy.tools} tok"></div>
        {/if}
        {#if anatomy.chat > 0}
          <div class="seg-chat" style:width={`${(anatomy.chat / anatomyTotal) * 100}%`} title="Chat history: {anatomy.chat} tok"></div>
        {/if}
        {#if anatomy.tool_out > 0}
          <div class="seg-toolout" style:width={`${(anatomy.tool_out / anatomyTotal) * 100}%`} title="Tool outputs: {anatomy.tool_out} tok"></div>
        {/if}
        {#if anatomy.condense > 0}
          <div class="seg-cond" style:width={`${(anatomy.condense / anatomyTotal) * 100}%`} title="Condensed summary: {anatomy.condense} tok"></div>
        {/if}
      </div>
      <div class="anatomy-legend">
        <span><i class="dot seg-sys"></i>Sys {fmtTok(anatomy.sys)}</span>
        <span><i class="dot seg-repo"></i>Map {fmtTok(anatomy.repomap)}</span>
        <span><i class="dot seg-tools"></i>Tools {fmtTok(anatomy.tools)}</span>
        <span><i class="dot seg-chat"></i>Chat {fmtTok(anatomy.chat)}</span>
        <span><i class="dot seg-toolout"></i>Out {fmtTok(anatomy.tool_out)}</span>
        {#if anatomy.condense > 0}
          <span><i class="dot seg-cond"></i>Cond {fmtTok(anatomy.condense)}</span>
        {/if}
      </div>
    {:else}
      <div class="muted">Run a turn to inspect how prompt tokens split across System, RepoMap, Tools, and Tool Outputs.</div>
    {/if}
  </div>

  <!-- 3. Loop Guard & Read-Dedup Savings Radar -->
  <div class="card meter-card">
    <div class="sec-title">
      <span>Loop &amp; Efficiency Radar</span>
      <button class="btn btn-sm" disabled={app.telemetryLoading} onclick={() => app.refreshTelemetry(true)}>
        {app.telemetryLoading ? 'Syncing…' : 'Refresh'}
      </button>
    </div>
    <div class="kpi-grid">
      <div class="kpi-box">
        <div class="muted">KV-Cache Hit</div>
        <div class="num big green">{cachePct}%</div>
      </div>
      <div class="kpi-box" title="Tokens saved by skipping unchanged redundant file reads">
        <div class="muted">Read Cache Saved</div>
        <div class="num big green">~{fmtTok(savedTokens)}</div>
      </div>
      <div class="kpi-box" title="Consecutive read-only exploration steps without editing files">
        <div class="muted">Read-Only Steps</div>
        <div class="num big" class:warn-txt={readOnlySteps >= 35}>{readOnlySteps}/45</div>
      </div>
    </div>
    <div class="bar-track" title="Read-only exploration budget before forced synthesis">
      <div class="bar-fill" class:warn={readOnlySteps >= 35} style:width={`${readBudgetPct}%`}></div>
    </div>
    <div class="num sub-line">
      Cached: {(mainM?.cached_tokens ?? 0).toLocaleString()} • Miss: {(mainM?.miss_tokens ?? 0).toLocaleString()} • Out: {(mainM?.completion_tokens ?? 0).toLocaleString()}
    </div>
  </div>

  <!-- 4. Persistent Prompt Cache Waterfall -->
  <div class="card">
    <div class="sec-title">
      <span>Prompt Cache Waterfall (Persisted)</span>
      <div class="legend">
        <span class="dot cached"></span><span class="muted">Cached</span>
        <span class="dot miss"></span><span class="muted">Miss</span>
        <span class="dot comp"></span><span class="muted">Out</span>
      </div>
    </div>
    {#if app.waterfall.length === 0}
      <EmptyState message="Send a turn to visualize cached vs fresh prompt tokens." />
    {:else}
      <div class="wf-list">
        {#each app.waterfall as s (s.calls)}
          {@const total = Math.max(1, s.cached + s.miss + s.completion)}
          <div class="wf-row">
            <span class="num wf-lbl">{s.turnLabel}</span>
            <div class="wf-bar" title="Cached {s.cached} / Miss {s.miss} / Out {s.completion}">
              <div class="seg-cached" style:width={`${(s.cached / total) * 100}%`}></div>
              <div class="seg-miss" style:width={`${(s.miss / total) * 100}%`}></div>
              <div class="seg-comp" style:width={`${(s.completion / total) * 100}%`}></div>
            </div>
            <span class="num wf-num">{Math.round((s.cached / Math.max(1, s.cached + s.miss)) * 100)}%</span>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <!-- 5. Top Tool Cost & Hot Inspected Files -->
  {#if topTools.length > 0 || hotFiles.length > 0}
    <div class="card">
      <div class="sec-title">
        <span>Top Tool Cost &amp; Dedup Hits</span>
        <span class="muted">{dbStats?.step_trace_rows ?? 0} traces</span>
      </div>
      {#if topTools.length > 0}
        <div class="tbl-wrap">
          <table class="utbl">
            <thead>
              <tr>
                <th>Tool</th>
                <th class="num">Calls</th>
                <th class="num">Out Tok</th>
                <th class="num">Dedup</th>
                <th class="num">Saved</th>
              </tr>
            </thead>
            <tbody>
              {#each topTools as t (t.tool_name)}
                <tr>
                  <td class="mono">{t.tool_name}</td>
                  <td class="num">{t.calls}</td>
                  <td class="num">{fmtTok(t.output_tokens_est)}</td>
                  <td class="num">{t.dedup_skips}</td>
                  <td class="num green">{t.saved_tokens_est > 0 ? `+${fmtTok(t.saved_tokens_est)}` : '—'}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
      {#if hotFiles.length > 0}
        <div class="sub-head">Hot Inspected Files</div>
        <div class="hot-list">
          {#each hotFiles.slice(0, 8) as f (f.rel_path)}
            <div class="hot-row">
              <span class="mono truncate" title={f.rel_path}>{f.rel_path}</span>
              <span class="num muted">{f.inspect_calls}×{#if f.dedup_skips > 0} ({f.dedup_skips} dedup){/if}</span>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/if}

  <!-- 6. Usage Breakdown by Agent & Context (main, crew:*, btw, condenser) -->
  <div class="card">
    <div class="sec-title">
      <span>Usage Breakdown by Agent &amp; Context</span>
      <button class="btn btn-sm" onclick={() => app.refreshTokens()}>Sync</button>
    </div>
    {#if entries.length === 0}
      <EmptyState message="No token usage recorded yet." />
    {:else}
      <div class="tbl-wrap">
        <table class="utbl">
          <thead>
            <tr>
              <th>Context</th>
              <th class="num">Calls</th>
              <th class="num">Prompt</th>
              <th class="num">Cached</th>
              <th class="num">Cache %</th>
              <th class="num">TTFT</th>
            </tr>
          </thead>
          <tbody>
            {#each entries as e (e.usage_id)}
              <tr>
                <td class="mono">{e.usage_id}</td>
                <td class="num">{e.calls}</td>
                <td class="num">{e.prompt_tokens.toLocaleString()}</td>
                <td class="num">{e.cached_tokens.toLocaleString()}</td>
                <td class="num">{(e.cache_hit_ratio * 100).toFixed(1)}%</td>
                <td class="num">{e.last_ttft_ms ? `${e.last_ttft_ms}ms` : '—'}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </div>

  <!-- 7. SQLite & Cache v2 Observatory -->
  <div class="card">
    <div class="sec-title">
      <span>SQLite &amp; Cache v{cacheStats?.schema_version ?? 2} Observatory</span>
      <div class="act-row">
        <button class="btn btn-sm" disabled={app.reindexingCache} onclick={() => app.reindexCacheNow()}>
          {app.reindexingCache ? 'Indexing…' : 'Reindex'}
        </button>
        <button class="btn btn-sm" disabled={app.pruningTelemetry} onclick={() => app.pruneTelemetryNow()}>
          {app.pruningTelemetry ? 'Pruning…' : 'Prune'}
        </button>
      </div>
    </div>
    {#if dbStats || cacheStats}
      <div class="db-grid">
        <div class="db-row">
          <span class="mono">session.db</span>
          <span class="num muted">
            {fmtBytes(dbStats?.session_db_bytes)} (WAL {fmtBytes(dbStats?.session_wal_bytes)}) ·
            {dbStats?.visible_events ?? 0}/{dbStats?.conversation_events ?? 0} visible events
          </span>
        </div>
        <div class="db-row">
          <span class="mono">telemetry.db</span>
          <span class="num muted">
            {fmtBytes(dbStats?.telemetry_db_bytes)} (WAL {fmtBytes(dbStats?.telemetry_wal_bytes)}) ·
            {dbStats?.usage_ledger_rows ?? 0} calls · {dbStats?.step_trace_rows ?? 0} traces
          </span>
        </div>
        <div class="db-row">
          <span class="mono">cache.db</span>
          <span class="num muted">
            {fmtBytes(cacheStats?.cache_db_bytes ?? dbStats?.cache_db_bytes)} ·
            {cacheStats?.repo_files ?? 0} files · {cacheStats?.repo_symbols ?? 0} symbols · {cacheStats?.kb_files ?? 0} KB docs
          </span>
        </div>
      </div>
      {#if cacheStats?.top_ranked_files && cacheStats.top_ranked_files.length > 0}
        <div class="sub-head">Top Tier-3 Production Files (RepoMap Rank)</div>
        <div class="hot-list">
          {#each cacheStats.top_ranked_files.slice(0, 6) as rf (rf.rel_path)}
            <div class="hot-row">
              <span class="mono truncate" title={rf.rel_path}>{rf.rel_path}</span>
              <span class="num muted">{rf.symbol_count} sym · {rf.in_degree} refs</span>
            </div>
          {/each}
        </div>
      {/if}
    {:else}
      <EmptyState message="Loading SQLite database stats…" />
    {/if}
  </div>
</div>

<style>
  .usage-tab {
    height: 100%;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .meter-card {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .meter-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 8px;
  }
  .meter-right, .act-row {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .big {
    font-size: 15px;
    font-weight: 700;
  }
  .green { color: var(--rw); }
  .warn-txt { color: var(--danger); }
  .muted { color: var(--muted); font-size: 11.5px; }
  .sub-line { font-size: 11.5px; color: var(--subtext); }
  .sub-head {
    margin-top: 10px;
    margin-bottom: 5px;
    font-size: 11px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.03em;
    color: var(--subtext);
  }
  .kpi-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
  }
  .kpi-box {
    background: var(--mantle);
    border: 1px solid var(--border-subtle);
    border-radius: 6px;
    padding: 6px 8px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .bar-track {
    height: 8px;
    background: var(--mantle);
    border-radius: 999px;
    overflow: hidden;
    border: 1px solid var(--border-subtle);
  }
  .bar-fill {
    height: 100%;
    background: var(--main);
    transition: width 200ms ease;
  }
  .bar-fill.warn { background: var(--danger); }
  .sec-title {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: 6px;
    font-weight: 600;
    font-size: 12.5px;
    gap: 8px;
  }
  .legend, .anatomy-legend {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    font-size: 11px;
    color: var(--subtext);
  }
  .anatomy-legend span {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 2px;
    display: inline-block;
  }
  .dot.cached, .seg-cached { background: var(--rw); }
  .dot.miss, .seg-miss { background: var(--guarded); }
  .dot.comp, .seg-comp { background: var(--crew); }
  .seg-sys { background: #89b4fa; }
  .seg-repo { background: #94e2d5; }
  .seg-tools { background: #cba6f7; }
  .seg-chat { background: #a6e3a1; }
  .seg-toolout { background: #fab387; }
  .seg-cond { background: #f9e2af; }
  .anatomy-bar {
    height: 14px;
  }
  .wf-list, .hot-list, .db-grid {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .wf-row, .hot-row, .db-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    font-size: 11.5px;
  }
  .wf-lbl {
    width: 44px;
    font-size: 11px;
    color: var(--subtext);
  }
  .wf-bar {
    flex: 1;
    height: 12px;
    display: flex;
    border-radius: 4px;
    overflow: hidden;
    background: var(--mantle);
  }
  .wf-num {
    width: 36px;
    text-align: right;
    font-size: 11px;
    color: var(--subtext);
  }
  .truncate {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .tbl-wrap {
    overflow-x: auto;
  }
  .utbl {
    width: 100%;
    border-collapse: collapse;
    font-size: 11.5px;
  }
  .utbl th, .utbl td {
    padding: 5px 6px;
    border-bottom: 1px solid var(--border-subtle);
    text-align: left;
  }
  .utbl th.num, .utbl td.num {
    text-align: right;
  }
  .utbl th {
    color: var(--subtext);
    font-weight: 600;
  }
</style>
