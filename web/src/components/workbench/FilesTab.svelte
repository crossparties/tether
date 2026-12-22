<script lang="ts">
  import { apiFetch } from '../../lib/api';
  import { app } from '../../lib/store.svelte';
  import type { AccessMode, IgnoreRule, MountedFileView, SimulationResult } from '../../lib/types';
  import CodeEditor from '../CodeEditor.svelte';
  import Icon from '../Icon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import PaginationBar from '../ui/PaginationBar.svelte';
  import SegmentedTabs from '../ui/SegmentedTabs.svelte';

  let searchQ = $state('');
  let selectedPath = $state('');
  let fileContent = $state('');
  let fileMode = $state<AccessMode>('rw');
  let fileSize = $state(0);
  let fileTruncated = $state(false);
  let fileErr = $state('');
  let loadingFile = $state(false);

  // Ignore Rules & Impact Simulator
  let ignoreContent = $state('');
  let ignoreDirty = $state(false);
  let builtinPatterns = $state<string[]>([]);
  let customRules = $state<IgnoreRule[]>([]);
  let ignoreErr = $state('');
  let simResult = $state<SimulationResult | null>(null);
  let simBusy = $state(false);
  let savingIgnore = $state(false);

  async function loadIgnore() {
    try {
      const res = await apiFetch<{
        content: string;
        builtin_patterns: string[];
        custom_rules: IgnoreRule[];
        parse_errors?: string[];
      }>('/api/v1/ignore');
      ignoreContent = res.content ?? '';
      ignoreDirty = false;
      builtinPatterns = res.builtin_patterns ?? [];
      customRules = res.custom_rules ?? [];
      ignoreErr = (res.parse_errors ?? []).join('; ');
    } catch (ex) {
      ignoreErr = ex instanceof Error ? ex.message : 'Failed to load .tether/ignore';
    }
  }

  let searchTimer: ReturnType<typeof setTimeout> | null = null;
  let lastSyncedSearch = '';

  $effect(() => {
    const q = searchQ.trim();
    if (q === lastSyncedSearch) return;
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      lastSyncedSearch = q;
      void app.refreshMounts(q);
    }, 180);
    return () => {
      if (searchTimer) clearTimeout(searchTimer);
    };
  });

  $effect(() => {
    app.mountsVersion;
    if (app.filesSubView === 'ignore' && !ignoreDirty) loadIgnore();
  });

  let fileReqSeq = 0;

  async function openFile(relPath: string) {
    const reqId = ++fileReqSeq;
    selectedPath = relPath;
    loadingFile = true;
    fileErr = '';
    try {
      const res = await apiFetch<{
        path: string;
        access_mode: AccessMode;
        content: string;
        size_bytes: number;
        truncated: boolean;
      }>(`/api/v1/files/content?path=${encodeURIComponent(relPath)}`);
      if (reqId !== fileReqSeq) return;
      fileContent = res.content;
      fileMode = res.access_mode;
      fileSize = res.size_bytes;
      fileTruncated = res.truncated;
    } catch (ex) {
      if (reqId !== fileReqSeq) return;
      fileErr = ex instanceof Error ? ex.message : 'Blocked or unreadable file';
      fileContent = '';
    } finally {
      if (reqId === fileReqSeq) loadingFile = false;
    }
  }

  async function setMode(relPath: string, accessMode: AccessMode) {
    try {
      await app.setFileMountMode(relPath, accessMode);
      if (selectedPath === relPath) fileMode = accessMode;
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to update access mode', 'error');
    }
  }

  async function releaseLease(crewId: string) {
    try {
      await apiFetch(`/api/v1/crews/${encodeURIComponent(crewId)}/release-lock`, {
        method: 'POST',
        body: '{}',
      });
      await Promise.all([app.refreshMounts(searchQ), app.refreshCrews()]);
      app.notify(`Released lease lock held by ${crewId}`, 'info');
    } catch (ex) {
      app.notify(ex instanceof Error ? ex.message : 'Failed to release lock', 'error');
    }
  }

  async function runSimulate() {
    simBusy = true;
    ignoreErr = '';
    try {
      simResult = await apiFetch<SimulationResult>('/api/v1/ignore/test', {
        method: 'POST',
        body: JSON.stringify({ content: ignoreContent }),
      });
    } catch (ex) {
      ignoreErr = ex instanceof Error ? ex.message : 'Simulation failed';
    } finally {
      simBusy = false;
    }
  }

  async function saveIgnore() {
    savingIgnore = true;
    ignoreErr = '';
    try {
      const res = await apiFetch<{ ok: boolean; purged_kb: number }>('/api/v1/ignore', {
        method: 'POST',
        body: JSON.stringify({ content: ignoreContent }),
      });
      ignoreDirty = false;
      await Promise.all([app.refreshMounts(searchQ), loadIgnore()]);
      app.notify(`Saved .tether/ignore (removed ${res.purged_kb} indexed entries)`, 'success');
    } catch (ex) {
      ignoreErr = ex instanceof Error ? ex.message : 'Failed to save ignore rules';
    } finally {
      savingIgnore = false;
    }
  }

  async function convertGitignore() {
    try {
      const res = await apiFetch<{ converted: string; skipped?: string[] }>('/api/v1/ignore/convert-gitignore', {
        method: 'POST',
        body: JSON.stringify({ apply: false }),
      });
      ignoreContent = res.converted;
      ignoreDirty = true;
      await runSimulate();
      app.notify('Previewed .gitignore conversion — review impact before saving', 'info');
    } catch (ex) {
      ignoreErr = ex instanceof Error ? ex.message : 'No .gitignore found or conversion failed';
    }
  }

  const visibleFiles = $derived.by(() => {
    const q = searchQ.trim().toLowerCase();
    const list = app.mounts?.files ?? [];
    if (!q) return list;
    return list.filter((f) => f.rel_path.toLowerCase().includes(q));
  });

  // ---- Folder tree (IDE-style) ----
  interface TreeNode {
    name: string;
    path: string;
    isDir: boolean;
    depth: number;
    children: TreeNode[];
    file?: MountedFileView;
  }

  let collapsed = $state<Set<string>>(new Set());

  const tree = $derived.by<TreeNode>(() => {
    const root: TreeNode = { name: '', path: '', isDir: true, depth: 0, children: [] };
    const dirMap = new Map<string, TreeNode>([['', root]]);

    for (const f of visibleFiles) {
      const parts = f.rel_path.split('/');
      let cur = root;
      for (let i = 0; i < parts.length - 1; i++) {
        const dirPath = parts.slice(0, i + 1).join('/');
        let next = dirMap.get(dirPath);
        if (!next) {
          next = { name: parts[i], path: dirPath, isDir: true, depth: i + 1, children: [] };
          dirMap.set(dirPath, next);
          cur.children.push(next);
        }
        cur = next;
      }
      cur.children.push({
        name: parts[parts.length - 1],
        path: f.rel_path,
        isDir: false,
        depth: parts.length,
        children: [],
        file: f,
      });
    }

    const sortRec = (n: TreeNode) => {
      n.children.sort((a, b) =>
        a.isDir !== b.isDir
          ? a.isDir
            ? -1
            : 1
          : a.name.localeCompare(b.name, undefined, { sensitivity: 'base' })
      );
      n.children.forEach(sortRec);
    };
    sortRec(root);
    return root;
  });

  const searching = $derived(searchQ.trim().length > 0);

  const rows = $derived.by<TreeNode[]>(() => {
    const out: TreeNode[] = [];
    const walk = (n: TreeNode) => {
      for (const c of n.children) {
        out.push(c);
        // While searching, auto-expand every folder so matches stay visible.
        if (c.isDir && (searching || !collapsed.has(c.path))) walk(c);
      }
    };
    walk(tree);
    return out;
  });

  function toggleDir(path: string) {
    const next = new Set(collapsed);
    if (next.has(path)) next.delete(path);
    else next.add(path);
    collapsed = next;
  }

  function collapseAll() {
    const next = new Set<string>();
    const walk = (n: TreeNode) => {
      for (const c of n.children) {
        if (c.isDir) {
          next.add(c.path);
          walk(c);
        }
      }
    };
    walk(tree);
    collapsed = next;
  }

  function expandAll() {
    collapsed = new Set();
  }

  // ---- Breadcrumb for the file inspector ----
  const crumbs = $derived.by(() => {
    if (!selectedPath) return [];
    const parts = selectedPath.split('/');
    return parts.map((name, i) => ({
      name,
      path: parts.slice(0, i + 1).join('/'),
      isFile: i === parts.length - 1,
    }));
  });

  /** True when the path is deep enough that the leading segments should collapse. */
  let crumbsCollapsed = $state(true);
  const CRUMB_COLLAPSE_AT = 4;

  /** Segments actually rendered: deep paths collapse the middle into an ellipsis. */
  const visibleCrumbs = $derived.by(() => {
    const all = crumbs;
    if (!crumbsCollapsed || all.length <= CRUMB_COLLAPSE_AT) return all;
    // Keep the first segment (mount root) and the last two (parent dir + file).
    return [all[0], ...all.slice(-2)];
  });

  /** Reveal a folder in the tree and return to the list view. */
  function revealDir(dirPath: string) {
    const next = new Set(collapsed);
    const parts = dirPath.split('/');
    for (let i = 1; i <= parts.length; i++) {
      next.delete(parts.slice(0, i).join('/'));
    }
    collapsed = next;
    selectedPath = '';
    fileErr = '';
  }

  /** Copy the full path of the open file to the clipboard. */
  async function copyPath() {
    if (!selectedPath) return;
    try {
      await navigator.clipboard.writeText(selectedPath);
      app.notify('Path copied', 'success');
    } catch {
      app.notify('Could not copy path', 'error');
    }
  }

  const unmountedFiles = $derived.by(() => {
    const q = searchQ.trim().toLowerCase();
    const list = app.mounts?.unmounted_files ?? [];
    if (!q) return list;
    return list.filter((f) => f.rel_path.toLowerCase().includes(q) || (f.matched_pattern ?? '').toLowerCase().includes(q));
  });

  function modePillClass(m: AccessMode) {
    if (m === 'rw') return 'pill-rw';
    if (m === 'guarded') return 'pill-guarded';
    if (m === 'ignored') return 'pill-danger';
    return 'pill-crew';
  }
</script>

<div class="files-tab">
  {#if app.filesSubView === 'mounted' && selectedPath}
    <!-- Full-width File Inspector -->
    <div class="viewer-panel">
      <div class="viewer-head">
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            selectedPath = '';
            fileErr = '';
          }}
        >
          <Icon name="chevron-left" size={13} />
          <span>All Files</span>
        </button>
        <nav class="crumbs mono" aria-label="File path">
          {#each visibleCrumbs as c, i (c.path)}
            {#if i > 0}<span class="crumb-sep" aria-hidden="true">/</span>{/if}
            {#if i === 1 && crumbsCollapsed && crumbs.length > CRUMB_COLLAPSE_AT}
              <button
                type="button"
                class="crumb crumb-dir crumb-more"
                title="Show full path ({crumbs.length} segments)"
                aria-label="Show full path"
                onclick={() => (crumbsCollapsed = false)}
              >
                …
              </button>
              <span class="crumb-sep" aria-hidden="true">/</span>
            {/if}
            {#if c.isFile}
              <span class="crumb crumb-file" aria-current="page" title={c.path}>{c.name}</span>
            {:else}
              <button
                type="button"
                class="crumb crumb-dir"
                title="Show {c.path} in tree"
                onclick={() => revealDir(c.path)}
              >
                {c.name}
              </button>
            {/if}
          {/each}
        </nav>
        <div class="vmeta">
          <button
            type="button"
            class="icon-btn"
            title="Copy full path"
            aria-label="Copy full path"
            onclick={copyPath}
          >
            <Icon name="copy" size={13} />
          </button>
          <select
            class="mode-sel {modePillClass(fileMode)}"
            value={fileMode}
            aria-label="Access mode for {selectedPath}"
            onchange={(e) => setMode(selectedPath, (e.currentTarget as HTMLSelectElement).value as AccessMode)}
          >
            <option value="rw">RW</option>
            <option value="guarded">Guarded</option>
            <option value="ro">RO</option>
            <option value="ignored">Ignored</option>
          </select>
          <span class="num muted">{fileSize} B{fileTruncated ? ' (truncated)' : ''}</span>
        </div>
      </div>

      <div class="viewer-body">
        {#if loadingFile}
          <div class="empty-state">Loading {selectedPath}…</div>
        {:else if fileErr}
          <div class="err-txt card">{fileErr}</div>
        {:else}
          <div class="viewer-cm">
            <CodeEditor value={fileContent} filename={selectedPath} readonly={true} minHeight="240px" />
          </div>
        {/if}
      </div>
    </div>
  {:else}
    <!-- Filter & Sub-navigation -->
    <div class="ft-top">
      <div class="search-wrap">
        <span class="search-ico"><Icon name="search" size={13} /></span>
        <input
          class="input ft-search"
          type="text"
          placeholder="Filter files…"
          aria-label="Filter files"
          bind:value={searchQ}
        />
      </div>

      <SegmentedTabs
        items={[
          { id: 'mounted', label: 'Mounted', badge: app.mountsFilesPage.total || (app.mounts?.files?.length ?? 0) },
          { id: 'unmounted', label: 'Hidden', badge: app.mountsHiddenPage.total || (app.mounts?.unmounted_files?.length ?? 0), tip: 'Workspace files hidden from AI until granted access' },
          { id: 'ignore', label: '.tether/ignore' },
        ]}
        value={app.filesSubView}
        ariaLabel="File views"
        compact={true}
        onchange={(id) => {
          const next = id as 'mounted' | 'unmounted' | 'ignore';
          if (app.filesSubView === 'ignore' && next !== 'ignore' && ignoreDirty) {
            if (!window.confirm('You have unsaved .tether/ignore changes. Leave without saving?')) {
              return;
            }
          }
          app.filesSubView = next;
          if (next === 'ignore' && !ignoreDirty) loadIgnore();
        }}
      />
    </div>

    {#if app.filesSubView === 'ignore'}
      <div class="ignore-panel pane-scroll">
        <div class="card sec-box">
          <div class="sec-head">
            <span class="pill pill-danger">Built-in Secret Protection (Always Active)</span>
            <span class="num muted">{builtinPatterns.length} rules</span>
          </div>
          <div class="chip-wrap">
            {#each builtinPatterns as pat (pat)}
              <code class="secret-chip">{pat}</code>
            {/each}
          </div>
        </div>

        <div class="card sec-box">
          <div class="sec-head">
            <span class="pill pill-guarded">Workspace .tether/ignore Rules</span>
            <div class="ig-btns">
              <button type="button" class="btn btn-sm" onclick={convertGitignore}>Import .gitignore</button>
              <button type="button" class="btn btn-sm btn-crew" onclick={runSimulate} disabled={simBusy}>
                {simBusy ? 'Testing…' : 'Test Impact'}
              </button>
              {#if ignoreDirty}
                <span class="pill pill-warn">Unsaved</span>
              {/if}
              <button type="button" class="btn btn-sm btn-primary" onclick={saveIgnore} disabled={savingIgnore || !ignoreDirty}>
                {savingIgnore ? 'Saving…' : 'Save Rules'}
              </button>
            </div>
          </div>
          <textarea
            class="textarea mono ig-editor"
            rows={7}
            bind:value={ignoreContent}
            oninput={() => (ignoreDirty = true)}
            placeholder="node_modules/&#10;dist/&#10;*.log&#10;re:^tmp/.*$"
          ></textarea>
          {#if ignoreErr}
            <div class="err-txt">{ignoreErr}</div>
          {/if}

          {#if simResult}
            <div class="sim-card">
              <div class="sim-stats">
                <span class="num">Matches <strong>{simResult.matched_count}</strong> / {simResult.total_files} files</span>
                {#if simResult.by_extension}
                  <div class="ext-chips">
                    {#each Object.entries(simResult.by_extension).slice(0, 8) as [ext, cnt]}
                      <span class="pill pill-muted num">{ext || '(no ext)'}: {cnt}</span>
                    {/each}
                  </div>
                {/if}
              </div>
              {#if (simResult.warnings?.length ?? 0) > 0}
                <div class="warn-list">
                  {#each simResult.warnings ?? [] as w}
                    <div class="warn-row">
                      <Icon name="alert" size={13} />
                      <span>{w.message} (<code>{w.pattern}</code>)</span>
                    </div>
                  {/each}
                </div>
              {/if}
              {#if (simResult.invalid_patterns?.length ?? 0) > 0}
                <div class="err-txt">Invalid patterns: {simResult.invalid_patterns?.join(', ')}</div>
              {/if}
              {#if (simResult.matched_samples?.length ?? 0) > 0}
                <div class="sample-list mono">{simResult.matched_samples?.slice(0, 12).join('\n')}</div>
              {/if}
            </div>
          {/if}

          {#if customRules.length > 0}
            <div class="muted">Active custom rules: {customRules.length}</div>
          {/if}
        </div>
      </div>
    {:else if app.filesSubView === 'unmounted'}
      <div class="unmounted-panel pane-scroll">
        <div class="unmounted-note card">
          <strong>Hidden &amp; Auto-Ignored Files</strong>
          <p class="muted">
            These files exist in your folder but are invisible to the AI (excluded from search, indexing, and reads).
            Grant <strong>Guarded</strong> or <strong>RO</strong> access if you want the AI to read them.
          </p>
        </div>

        {#if unmountedFiles.length === 0}
          <div class="empty-state">No hidden or ignored files in this workspace.</div>
        {:else}
          <div class="unmounted-list">
            {#each unmountedFiles as uf (uf.rel_path)}
              <div class="unmounted-row card">
                <div class="uf-info">
                  <span class="mono uf-path">{uf.rel_path}</span>
                  <div class="uf-badges">
                    {#if uf.source === 'auto-secret' || uf.is_builtin}
                      <span class="pill pill-danger">
                        <Icon name="lock" size={11} />
                        <span>Secret ({uf.matched_pattern || 'builtin'})</span>
                      </span>
                    {:else if uf.source === 'manual'}
                      <span class="pill pill-guarded">Manually Unmounted</span>
                    {:else}
                      <span class="pill pill-muted">.tether/ignore ({uf.matched_pattern || 'rule'})</span>
                    {/if}
                    <span class="num muted">{uf.size_human}</span>
                  </div>
                </div>
                <div class="uf-actions">
                  <button
                    type="button"
                    class="btn btn-sm btn-warn"
                    title="Allow access with approval before every write"
                    onclick={() => setMode(uf.rel_path, 'guarded')}
                  >
                    + Guarded
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-crew"
                    title="Allow Read-Only access"
                    onclick={() => setMode(uf.rel_path, 'ro')}
                  >
                    + RO
                  </button>
                  {#if !uf.is_builtin && uf.source !== 'auto-secret'}
                    <button
                      type="button"
                      class="btn btn-sm btn-success"
                      title="Allow Read-Write access"
                      onclick={() => setMode(uf.rel_path, 'rw')}
                    >
                      + RW
                    </button>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
          <PaginationBar
            itemLabel="hidden files"
            loaded={app.mounts?.unmounted_files?.length ?? 0}
            total={app.mountsHiddenPage.total}
            hasMore={app.mountsHiddenPage.has_more}
            loading={app.mountsLoadingMore}
            onload={() => app.loadMoreHiddenFiles()}
          />
        {/if}
      </div>
    {:else}
      <!-- Folder tree (IDE-style) -->
      <div class="ft-tree-bar">
        <span class="num muted">
          {#if app.mountsFilesPage.has_more}
            {visibleFiles.length} of {app.mountsFilesPage.total} files
          {:else}
            {visibleFiles.length} files
          {/if}
        </span>
        <div class="tree-btns">
          <button type="button" class="btn-link" onclick={expandAll}>Expand all</button>
          <span class="muted">·</span>
          <button type="button" class="btn-link" onclick={collapseAll}>Collapse all</button>
        </div>
      </div>

      <div class="ft-list pane-scroll" role="region" aria-label="Workspace files">
        {#if rows.length === 0}
          <div class="empty-state">No files match "{searchQ}"</div>
        {:else}
          {#each rows as node (node.path)}
            {#if node.isDir}
              <div class="frow dir-row" style="--depth:{node.depth - 1}">
                <button
                  type="button"
                  class="fname dir"
                  aria-expanded={searching || !collapsed.has(node.path)}
                  onclick={() => toggleDir(node.path)}
                  title={node.path}
                >
                  <Icon name={searching || !collapsed.has(node.path) ? 'chevron-down' : 'chevron-right'} size={12} />
                  <Icon name="folder" size={13} />
                  <span class="fname-text">{node.name}</span>
                </button>
              </div>
            {:else if node.file}
              {@const f = node.file}
              <div class="frow" style="--depth:{node.depth - 1}">
                <button
                  type="button"
                  class="fname mono"
                  onclick={() => openFile(node.path)}
                  title="Inspect {node.path}"
                >
                  <span class="indent-spacer"></span>
                  <Icon name="file" size={13} />
                  <span class="fname-text">{node.name}</span>
                </button>
                <div class="fmeta">
                  {#if f.lease_crew_id}
                    <button
                      type="button"
                      class="pill pill-guarded"
                      title="Locked by sub-agent {f.lease_crew_id} — click to release"
                      onclick={() => releaseLease(f.lease_crew_id!)}
                    >
                      <Icon name="lock" size={11} />
                      <span>Release</span>
                    </button>
                  {/if}
                  <select
                    class="mode-sel {modePillClass(f.access_mode)}"
                    value={f.access_mode}
                    aria-label="Access mode for {node.path}"
                    onchange={(e) => setMode(node.path, (e.currentTarget as HTMLSelectElement).value as AccessMode)}
                  >
                    <option value="rw">RW</option>
                    <option value="guarded">Guarded</option>
                    <option value="ro">RO</option>
                    <option value="ignored">Ignored</option>
                  </select>
                </div>
              </div>
            {/if}
          {/each}
          <PaginationBar
            itemLabel="files"
            loaded={app.mounts?.files?.length ?? 0}
            total={app.mountsFilesPage.total}
            hasMore={app.mountsFilesPage.has_more}
            loading={app.mountsLoadingMore}
            onload={() => app.loadMoreMountedFiles()}
          />
        {/if}
      </div>
    {/if}
  {/if}
</div>

<style>
  .files-tab {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 0;
    gap: 10px;
  }

  .ft-top {
    display: flex;
    flex-direction: column;
    gap: 8px;
    flex-shrink: 0;
  }

  .search-wrap {
    position: relative;
    display: flex;
    align-items: center;
  }

  .search-ico {
    position: absolute;
    left: 10px;
    color: var(--text-muted);
    display: inline-flex;
    pointer-events: none;
  }

  .ft-search {
    padding: 6px 10px 6px 30px;
    font-size: 12.5px;
    width: 100%;
  }

  .ft-list {
    flex: 1;
    min-height: 0;
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    background: var(--bg-surface);
    padding: 4px;
    display: flex;
    flex-direction: column;
    gap: 0;
  }

  .ft-tree-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-shrink: 0;
    padding: 0 2px;
  }

  .tree-btns {
    display: flex;
    align-items: center;
    gap: 4px;
  }

  .frow {
    position: relative;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 6px;
    padding: 1px 6px 1px calc(6px + var(--depth, 0) * 14px);
    min-height: 24px;
    border-radius: var(--radius-sm);
    content-visibility: auto;
    contain-intrinsic-size: auto 24px;
  }

  /* Continuous 1px vertical indent guides aligned under each ancestor folder chevron. */
  .frow::before {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    left: 14px;
    width: calc(var(--depth, 0) * 14px);
    pointer-events: none;
    background-image: repeating-linear-gradient(
      to right,
      var(--border-subtle) 0 1px,
      transparent 1px 14px
    );
  }

  .ft-list:hover .frow::before {
    background-image: repeating-linear-gradient(
      to right,
      var(--border) 0 1px,
      transparent 1px 14px
    );
  }

  .frow:hover {
    background: var(--bg-elevated);
  }

  .dir-row {
    padding-right: 6px;
  }

  .fname.dir {
    font-weight: 600;
    color: var(--text-muted);
    gap: 5px;
  }

  .fname.dir:hover {
    color: var(--text);
  }

  .indent-spacer {
    width: 10px;
    flex-shrink: 0;
  }

  .fname {
    border: none;
    background: transparent;
    text-align: left;
    flex: 1;
    min-width: 0;
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 12px;
    line-height: 1.25;
    color: var(--text);
    padding: 2px 2px;
    min-height: 22px;
    cursor: pointer;
  }

  .fname-text {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .fmeta {
    display: flex;
    align-items: center;
    gap: 4px;
    flex-shrink: 0;
  }

  .mode-sel {
    border-radius: 999px;
    padding: 1px 6px;
    font-size: 10.5px;
    font-weight: 600;
    background: var(--bg-elevated);
    min-height: 20px;
  }

  .viewer-panel {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .viewer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
    padding-bottom: 8px;
    border-bottom: 1px solid var(--border);
  }

  .crumbs {
    display: flex;
    align-items: center;
    gap: 2px;
    flex: 1;
    min-width: 120px;
    font-size: 12px;
    overflow-x: auto;
    overflow-y: hidden;
    white-space: nowrap;
    scrollbar-width: none;
  }

  .crumbs::-webkit-scrollbar {
    display: none;
  }

  .crumb {
    padding: 1px 4px;
    border-radius: var(--radius-sm);
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .crumb-dir {
    background: none;
    border: none;
    font: inherit;
    cursor: pointer;
    color: var(--text-muted);
  }

  .crumb-dir:hover {
    background: var(--bg-elevated);
    color: var(--text);
  }

  .crumb-file {
    color: var(--accent);
    font-weight: 600;
  }

  .crumb-more {
    letter-spacing: 0.08em;
    font-weight: 700;
  }

  .icon-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 26px;
    padding: 0;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--bg-elevated);
    color: var(--text-muted);
    cursor: pointer;
  }

  .icon-btn:hover {
    color: var(--text);
    border-color: var(--accent);
  }

  .crumb-sep {
    color: var(--text-muted);
    opacity: 0.5;
    flex-shrink: 0;
  }

  .vmeta {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .viewer-body,
  .viewer-cm {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
  }

  .unmounted-panel,
  .ignore-panel {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .unmounted-note {
    padding: 10px 12px;
    background: var(--bg-surface);
    font-size: 12.5px;
  }

  .unmounted-note p {
    margin: 4px 0 0;
    line-height: 1.45;
  }

  .unmounted-list {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .unmounted-row {
    padding: 10px 12px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }

  .uf-info {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .uf-path {
    font-size: 12.5px;
    color: var(--text);
    word-break: break-all;
  }

  .uf-badges,
  .uf-actions {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }

  .sec-box {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .sec-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
  }

  .ig-btns {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }

  .chip-wrap {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
  }

  .secret-chip {
    font-size: 11px;
    padding: 2px 6px;
    border-radius: 4px;
    background: rgba(243, 139, 168, 0.12);
    color: var(--danger);
    border: 1px solid rgba(243, 139, 168, 0.35);
  }

  .ig-editor {
    font-size: 12px;
    resize: vertical;
  }

  .sim-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    padding: 8px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .sim-stats,
  .ext-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    align-items: center;
  }

  .warn-row {
    display: flex;
    align-items: center;
    gap: 6px;
    color: var(--warn);
    font-size: 12px;
  }

  .err-txt {
    color: var(--danger);
    font-size: 12px;
  }

  .sample-list {
    font-size: 11.5px;
    color: var(--text-muted);
    white-space: pre-wrap;
    max-height: 110px;
    overflow-y: auto;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
  }
</style>
