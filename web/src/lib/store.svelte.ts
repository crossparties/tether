import {
  ApiError,
  apiFetch,
  getActiveWorkspaceId,
  setActiveWorkspace,
  setCsrfToken,
  withWorkspaceQuery,
} from './api';
import { extractClarificationQuestions } from './markdown';
import { stripInternalTurnContext } from './timeline';
import {
  buildCursorQuery,
  buildOffsetQuery,
  emptyCursorMeta,
  emptyOffsetMeta,
  mergeUniqueByKey,
  prependUniqueByKey,
  refreshWindowLimit,
  type CursorPageMeta,
  type OffsetPageMeta,
} from './pagination';
import type {
  AccessMode,
  AppView,
  AuthSession,
  CacheIndexStats,
  ChatTimelineItem,
  ConversationEvent,
  ConversationThread,
  CrewSession,
  DiffsResponse,
  GovernanceMode,
  LeaseInfo,
  MountsListResponse,
  PauseMeta,
  PendingApproval,
  ProcessDisplayMode,
  ProjectInfo,
  SettingsResponse,
  SettingsTab,
  SetupStatusResponse,
  TelemetrySummaryResponse,
  ThemeMode,
  TodoItem,
  TokensResponse,
  TurnActivity,
  UsageMetrics,
  WarmWorkspaceSummary,
  WaterfallTurnSample,
  WorkbenchTab,
  WorkspacesListResponse,
} from './types';

function parseEventToTimeline(ev: ConversationEvent): ChatTimelineItem | null {
  if (ev.crew_id) {
    return null;
  }
  let payload: Record<string, unknown> = {};
  try {
    payload = JSON.parse(ev.payload_json) as Record<string, unknown>;
  } catch {
    payload = { content: ev.payload_json };
  }

  if (ev.role === 'condensation') {
    const count = Number(payload.condensed_count ?? 0);
    const summary = String(payload.summary ?? '');
    return {
      id: `ev-${ev.id}`,
      seq: ev.seq,
      kind: 'condensation',
      visibility: 'process',
      channel: 'background',
      content: summary,
      noticeKind: `Context compacted · ${count} messages summarized`,
      createdAt: ev.created_at,
    };
  }

  const content = typeof payload.content === 'string' ? payload.content : '';
  const displayContent = typeof payload.display_content === 'string' ? payload.display_content : '';
  const contextInjections = Array.isArray(payload.context_injections)
    ? payload.context_injections.filter((v): v is string => typeof v === 'string')
    : undefined;
  const reasoning = typeof payload.reasoning_content === 'string' ? payload.reasoning_content : '';
  const toolCalls = Array.isArray(payload.tool_calls) ? (payload.tool_calls as ChatTimelineItem['toolCalls']) : undefined;
  const toolCallId = typeof payload.tool_call_id === 'string' ? payload.tool_call_id : undefined;
  const toolName = ev.tool_name || (typeof payload.tool_name === 'string' ? payload.tool_name : undefined);
  const targetPath = ev.target_path || (typeof payload.target_path === 'string' ? payload.target_path : undefined);
  const rawVis = ev.visibility ?? payload.visibility;
  const visibility =
    rawVis === 'visible' || rawVis === 'process' || rawVis === 'internal'
      ? rawVis
      : undefined;
  const rawCh = ev.channel ?? payload.channel;
  const channel = rawCh === 'chat' || rawCh === 'background' ? rawCh : undefined;
  const provider = typeof payload.provider === 'string' ? payload.provider : undefined;
  const model = typeof payload.model === 'string' ? payload.model : undefined;

  if (ev.role === 'user') {
    return {
      id: `ev-${ev.id}`,
      seq: ev.seq,
      kind: 'user',
      role: 'user',
      visibility: visibility ?? 'visible',
      channel: channel ?? 'chat',
      content: displayContent || stripInternalTurnContext(content),
      contextInjections,
      createdAt: ev.created_at,
    };
  }
  if (ev.role === 'tool') {
    return {
      id: `ev-${ev.id}`,
      seq: ev.seq,
      kind: 'tool',
      role: 'tool',
      visibility: visibility ?? 'process',
      channel: channel ?? 'background',
      content,
      toolCallId,
      toolName,
      targetPath,
      createdAt: ev.created_at,
    };
  }
  if (ev.role === 'paused') {
    const pm =
      payload.pause_meta && typeof payload.pause_meta === 'object'
        ? (payload.pause_meta as Record<string, unknown>)
        : {};
    return {
      id: `ev-${ev.id}`,
      seq: ev.seq,
      kind: 'paused',
      visibility: visibility ?? 'visible',
      channel: channel ?? 'chat',
      content,
      pauseMeta: {
        reason: typeof pm.reason === 'string' ? pm.reason : 'stuck_detection',
        kind: typeof pm.kind === 'string' ? pm.kind : undefined,
        tool: typeof pm.tool === 'string' ? pm.tool : toolName,
        args_brief: typeof pm.args_brief === 'string' ? pm.args_brief : undefined,
        repeat: typeof pm.repeat === 'number' ? pm.repeat : undefined,
        hint: typeof pm.hint === 'string' ? pm.hint : undefined,
        resumable: typeof pm.resumable === 'boolean' ? pm.resumable : true,
      },
      createdAt: ev.created_at,
    };
  }
  return {
    id: `ev-${ev.id}`,
    seq: ev.seq,
    kind: 'assistant',
    role: 'assistant',
    visibility,
    channel,
    provider,
    model,
    content,
    reasoning: reasoning || undefined,
    toolCalls,
    clarifications: extractClarificationQuestions(content),
    createdAt: ev.created_at,
  };
}

class TetherStore {
  theme = $state<ThemeMode>('mocha');
  processDisplayMode = $state<ProcessDisplayMode>('compact');
  backgroundEvents = $state<Array<{ id: string; kind: string; detail: string; createdAt: string }>>([]);
  authenticated = $state(false);
  authRequired = $state(false);
  bootstrapping = $state(true);

  activeView = $state<AppView>('chat');
  settingsTab = $state<SettingsTab>('models');
  workbenchTab = $state<WorkbenchTab>('files');
  filesSubView = $state<'mounted' | 'unmounted' | 'ignore'>('mounted');
  drawerOpen = $state(false);

  commandPaletteOpen = $state(false);
  projectPickerOpen = $state(false);
  btwOpen = $state(false);
  approvalHubOpen = $state(false);
  usagePopoverOpen = $state(false);
  modelPopoverOpen = $state(false);
  approvalHubFilter = $state<'all' | string>('all'); // 'all' | 'main' | crew_id
  telemetry = $state<TelemetrySummaryResponse | null>(null);
  cacheStatus = $state<CacheIndexStats | null>(null);
  telemetryLoading = $state(false);
  pruningTelemetry = $state(false);
  reindexingCache = $state(false);

  sseConnected = $state(false);
  toast = $state<{ id: number; kind: 'info' | 'success' | 'warn' | 'error'; text: string } | null>(null);

  session = $state<AuthSession | null>(null);
  workspaceId = $state(getActiveWorkspaceId());
  warmWorkspaces = $state<WarmWorkspaceSummary[]>([]);
  project = $state<ProjectInfo | null>(null);
  setupStatus = $state<SetupStatusResponse | null>(null);
  mode = $state<GovernanceMode>('code');

  // Threads & Main Chat
  threads = $state<ConversationThread[]>([]);
  threadsPage = $state<OffsetPageMeta>(emptyOffsetMeta(30));
  threadsLoadingMore = $state(false);
  activeThreadId = $state('');
  timeline = $state<ChatTimelineItem[]>([]);
  hiddenProcessCount = $state(0);
  timelinePage = $state<CursorPageMeta>(emptyCursorMeta(80));
  timelineLoadingOlder = $state(false);
  turnActive = $state(false);
  compacting = $state(false);
  activeTurnId = $state('');
  activePrompt = $state('');
  turnActivity = $state<TurnActivity | null>(null);
  stallWarning = $state<string | null>(null);
  queuedPrompts = $state<Array<{ threadId: string; prompt: string }>>([]);
  pendingApprovals = $state<PendingApproval[]>([]);

  // Active Crew Sub-Tab
  chatSubTab = $state<'main' | string>('main'); // 'main' or crew_id
  crews = $state<CrewSession[]>([]);
  crewsPage = $state<OffsetPageMeta>(emptyOffsetMeta(20));
  crewsLoadingMore = $state(false);
  leases = $state<LeaseInfo[]>([]);
  crewStreams = $state<Record<string, { content: string; reasoning: string }>>({});
  crewActivity = $state<Record<string, TurnActivity>>({});

  // /btw Side-Chat
  btwHistory = $state<Array<{ id: string; question: string; answer: string; usage?: UsageMetrics; error?: string }>>([]);
  btwBusy = $state(false);
  btwUsage = $state<UsageMetrics | null>(null);

  // Workbench Data
  mounts = $state<MountsListResponse | null>(null);
  mountsFilesPage = $state<OffsetPageMeta>(emptyOffsetMeta(100));
  mountsHiddenPage = $state<OffsetPageMeta>(emptyOffsetMeta(100));
  mountsLoadingMore = $state(false);
  mountsQuery = $state('');
  diffs = $state<DiffsResponse | null>(null);
  diffsPage = $state<OffsetPageMeta>(emptyOffsetMeta(10));
  diffsLoadingMore = $state(false);
  todos = $state<TodoItem[]>([]);
  todosPage = $state<OffsetPageMeta>(emptyOffsetMeta(50));
  todosPendingTotal = $state(0);
  todosCompletedTotal = $state(0);
  todosLoadingMore = $state(false);
  tokens = $state<TokensResponse | null>(null);
  waterfall = $state<WaterfallTurnSample[]>([]);
  planContent = $state('');

  // Incrementing counters for child editors / viewers to react cleanly
  planVersion = $state(0);
  diffsVersion = $state(0);
  mountsVersion = $state(0);

  private es: EventSource | null = null;
  private turnWatchdog: ReturnType<typeof setInterval> | null = null;
  private dispatchingCount = 0;
  private finishingTurn = false;
  private conflictRetryCount = 0;
  private toastSeq = 0;
  private undoInFlight = false;
  private queuesByWorkspace: Record<string, Array<{ threadId: string; prompt: string }>> = {};
  private timelineSeq = 0;
  private abortedByUser = false;
  private prevMainCalls = 0;
  private prevMainCached = 0;
  private prevMainMiss = 0;
  private prevMainCompletion = 0;

  constructor() {
    const saved = typeof localStorage !== 'undefined' ? localStorage.getItem('tether_theme') : null;
    if (saved === 'latte' || saved === 'mocha') {
      this.applyTheme(saved, false);
    } else {
      this.applyTheme('mocha', false);
    }
    // Retired preference: drop any stale Simple/Expert flag from older builds.
    if (typeof localStorage !== 'undefined') {
      localStorage.removeItem('tether.ui_experience');
      const savedProc = localStorage.getItem('tether_process_mode');
      if (savedProc === 'compact' || savedProc === 'detailed' || savedProc === 'clean') {
        this.processDisplayMode = savedProc;
      }
    }
  }

  setProcessDisplayMode(next: ProcessDisplayMode) {
    const prev = this.processDisplayMode;
    this.processDisplayMode = next;
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem('tether_process_mode', next);
    }
    if ((prev === 'clean') !== (next === 'clean') && this.activeThreadId && !this.turnActive) {
      void this.loadThreadEvents(this.activeThreadId, false);
    }
  }

  private pushBackgroundEvent(kind: string, detail: string) {
    const entry = {
      id: `bg-${++this.timelineSeq}`,
      kind,
      detail,
      createdAt: new Date().toLocaleTimeString([], { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' }),
    };
    this.backgroundEvents = [entry, ...this.backgroundEvents].slice(0, 20);
  }

  get hasProviderReady(): boolean {
    const prov = this.project?.provider || this.setupStatus?.active_provider || '';
    return (
      (this.setupStatus?.has_global_keys ?? false) ||
      (this.setupStatus?.keys?.length ?? 0) > 0 ||
      prov === 'ollama'
    );
  }

  closePopovers() {
    this.usagePopoverOpen = false;
    this.modelPopoverOpen = false;
  }

  openSettings(tab: SettingsTab = 'models') {
    this.settingsTab = tab;
    this.activeView = 'settings';
    this.closePopovers();
  }

  applyTheme(next: ThemeMode, persist = true) {
    this.theme = next;
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.theme = next;
    }
    if (persist && typeof localStorage !== 'undefined') {
      localStorage.setItem('tether_theme', next);
    }
  }

  toggleTheme() {
    const next: ThemeMode = this.theme === 'mocha' ? 'latte' : 'mocha';
    this.applyTheme(next);
    void apiFetch('/api/v1/settings', {
      method: 'PUT',
      body: JSON.stringify({ global: { theme: next } }),
    }).catch(() => {});
  }

  notify(text: string, kind: 'info' | 'success' | 'warn' | 'error' = 'info') {
    const id = ++this.toastSeq;
    this.toast = { id, kind, text };
    setTimeout(() => {
      if (this.toast?.id === id) {
        this.toast = null;
      }
    }, 4200);
  }

  async init() {
    this.bootstrapping = true;
    try {
      const sess = await apiFetch<AuthSession>('/api/v1/auth/session');
      setCsrfToken(sess.csrf_token);
      this.session = sess;
      if (sess.workspace_id) {
        this.workspaceId = sess.workspace_id;
        setActiveWorkspace(sess.workspace_id, sess.workspace);
      }
      this.authenticated = true;
      this.authRequired = false;
      if (sess.mode) this.mode = sess.mode;
      if (sess.thread_id) this.activeThreadId = sess.thread_id;

      await Promise.all([this.refreshAll(true), this.refreshWorkspaces()]);
      this.connectSSE();
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        this.authenticated = false;
        this.authRequired = true;
      } else {
        this.notify(err instanceof Error ? err.message : 'Failed to connect to Tether server', 'error');
      }
    } finally {
      this.bootstrapping = false;
    }
  }

  async refreshAll(_isInitial = false) {
    const [proj, setup, threadsRes, mountsRes, crewsRes, todosRes, tokensRes, planRes, settingsRes, diffsRes] = await Promise.all([
      apiFetch<ProjectInfo>('/api/v1/project').catch(() => null),
      apiFetch<SetupStatusResponse>('/api/v1/setup/status').catch(() => null),
      apiFetch<{ active_thread_id: string; active_thread?: ConversationThread; threads: ConversationThread[]; page?: OffsetPageMeta }>(
        `/api/v1/threads${buildOffsetQuery({ limit: 30 })}`
      ).catch(() => null),
      apiFetch<MountsListResponse>(`/api/v1/mounts${buildOffsetQuery({ limit: 100 })}`).catch(() => null),
      apiFetch<{ crews: CrewSession[]; leases: LeaseInfo[]; page?: OffsetPageMeta }>(
        `/api/v1/crews${buildOffsetQuery({ limit: 20, extra: { all: 1 } })}`
      ).catch(() => null),
      apiFetch<{ todos: TodoItem[]; page?: OffsetPageMeta; pending_total?: number; completed_total?: number }>(
        `/api/v1/todos${buildOffsetQuery({ limit: 50, extra: { all: 1 } })}`
      ).catch(() => null),
      apiFetch<TokensResponse>('/api/v1/tokens').catch(() => null),
      apiFetch<{ content: string; mode: GovernanceMode }>('/api/v1/plan').catch(() => null),
      apiFetch<{ global?: Record<string, unknown> }>('/api/v1/settings').catch(() => null),
      apiFetch<DiffsResponse>(`/api/v1/diffs${buildOffsetQuery({ limit: 10 })}`).catch(() => null),
    ]);

    if (proj) {
      this.project = proj;
      this.mode = proj.mode;
      if (typeof proj.turn_active === 'boolean' && this.dispatchingCount === 0 && !this.finishingTurn) {
        this.turnActive = proj.turn_active;
        if (proj.turn_active) {
          this.startTurnWatchdog();
        } else {
          this.stopTurnWatchdog();
        }
      }
      if (typeof proj.active_turn_id === 'string' && this.dispatchingCount === 0 && !this.finishingTurn) {
        this.activeTurnId = proj.active_turn_id;
      }
      if (this.dispatchingCount === 0 && !this.finishingTurn) {
        this.activePrompt = proj.turn_active ? (proj.active_prompt ?? '') : '';
        this.turnActivity = proj.turn_active ? (proj.turn_activity ?? null) : null;
        if (!proj.turn_active) this.stallWarning = null;
      }
      if (Array.isArray(proj.pending_approvals)) {
        this.pendingApprovals = proj.pending_approvals;
      }
    }
    if (setup) {
      this.setupStatus = setup;
    }
    if (diffsRes) {
      this.diffs = diffsRes;
      this.diffsPage = diffsRes.page ?? {
        total: diffsRes.turns?.length ?? 0,
        limit: 10,
        offset: 0,
        has_more: false,
      };
    }
    if (threadsRes) {
      let list = threadsRes.threads ?? [];
      if (threadsRes.active_thread && !list.some((t) => t.id === threadsRes.active_thread!.id)) {
        list = [...list, threadsRes.active_thread];
      }
      this.threads = list;
      this.threadsPage = threadsRes.page ?? {
        total: list.length,
        limit: 30,
        offset: 0,
        has_more: false,
      };
      if (threadsRes.active_thread_id) {
        this.activeThreadId = threadsRes.active_thread_id;
        await this.loadThreadEvents(this.activeThreadId);
      }
    }
    if (mountsRes) {
      this.mounts = mountsRes;
      this.mountsQuery = '';
      this.mountsFilesPage = mountsRes.files_page ?? {
        total: mountsRes.files?.length ?? 0,
        limit: 100,
        offset: 0,
        has_more: false,
      };
      this.mountsHiddenPage = mountsRes.unmounted_page ?? {
        total: mountsRes.unmounted_files?.length ?? 0,
        limit: 100,
        offset: 0,
        has_more: false,
      };
      this.mountsVersion++;
    }
    if (crewsRes) {
      this.crews = crewsRes.crews ?? [];
      this.crewsPage = crewsRes.page ?? {
        total: this.crews.length,
        limit: 20,
        offset: 0,
        has_more: false,
      };
      this.leases = crewsRes.leases ?? [];
    }
    if (todosRes) {
      this.todos = todosRes.todos ?? [];
      this.todosPage = todosRes.page ?? {
        total: this.todos.length,
        limit: 50,
        offset: 0,
        has_more: false,
      };
      this.todosPendingTotal =
        todosRes.pending_total ?? this.todos.filter((t) => t.Status !== 'completed').length;
      this.todosCompletedTotal =
        todosRes.completed_total ?? this.todos.filter((t) => t.Status === 'completed').length;
    }
    if (tokensRes) this.ingestTokens(tokensRes);
    if (planRes) {
      this.planContent = planRes.content ?? '';
      this.planVersion++;
    }
    const savedTheme = settingsRes?.global?.theme;
    if (savedTheme === 'latte' || savedTheme === 'mocha') {
      this.applyTheme(savedTheme);
    }
  }

  /** Lightweight refresh for provider/model/budget changes without reloading files/diffs/threads. */
  async refreshStatusLight() {
    const [proj, setup, tokensRes] = await Promise.all([
      apiFetch<ProjectInfo>('/api/v1/project').catch(() => null),
      apiFetch<SetupStatusResponse>('/api/v1/setup/status').catch(() => null),
      apiFetch<TokensResponse>('/api/v1/tokens').catch(() => null),
    ]);
    if (proj) {
      this.project = proj;
      this.mode = proj.mode;
    }
    if (setup) this.setupStatus = setup;
    if (tokensRes) this.ingestTokens(tokensRes);
  }

  private ingestTokens(res: TokensResponse) {
    this.tokens = res;
    const m = res.main;
    if (m && m.calls > this.prevMainCalls) {
      const dCached = Math.max(0, m.cached_tokens - this.prevMainCached);
      const dMiss = Math.max(0, m.miss_tokens - this.prevMainMiss);
      const dComp = Math.max(0, m.completion_tokens - this.prevMainCompletion);
      const sample: WaterfallTurnSample = {
        turnLabel: `Call #${m.calls}`,
        calls: m.calls,
        cached: dCached > 0 || dMiss > 0 ? dCached : m.last_cache_hit,
        miss: dCached > 0 || dMiss > 0 ? dMiss : m.last_cache_miss,
        completion: dComp,
        ttftMs: m.last_ttft_ms,
        timestamp: new Date().toLocaleTimeString([], { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' }),
      };
      this.waterfall = [...this.waterfall.slice(-23), sample];
      this.prevMainCalls = m.calls;
      this.prevMainCached = m.cached_tokens;
      this.prevMainMiss = m.miss_tokens;
      this.prevMainCompletion = m.completion_tokens;
    }
  }

  async refreshTokens() {
    const res = await apiFetch<TokensResponse>('/api/v1/tokens').catch(() => null);
    if (res) this.ingestTokens(res);
    if ((this.drawerOpen && this.workbenchTab === 'usage') || this.usagePopoverOpen) {
      void this.refreshTelemetry();
    }
  }

  async refreshTelemetry(includeCache = true) {
    if (this.telemetryLoading) return;
    this.telemetryLoading = true;
    try {
      const qs = this.activeThreadId ? `?thread_id=${encodeURIComponent(this.activeThreadId)}` : '';
      const [tele, cache] = await Promise.all([
        apiFetch<TelemetrySummaryResponse>(`/api/v1/telemetry/summary${qs}`).catch(() => null),
        includeCache ? apiFetch<CacheIndexStats>('/api/v1/cache/status').catch(() => null) : Promise.resolve(this.cacheStatus),
      ]);
      if (tele) {
        this.telemetry = tele;
        // Hydrate persistent Prompt Cache Waterfall from telemetry.db so data survives reloads.
        const persistedRows = (tele.waterfall ?? []).filter((r) => r.usage_id === 'main' || r.usage_id === '');
        if (persistedRows.length > 0) {
          this.waterfall = persistedRows.slice(-24).map((r, idx) => ({
            turnLabel: r.step > 0 ? `S${r.step}` : `#${idx + 1}`,
            calls: r.id ?? idx + 1,
            cached: r.cached_tokens,
            miss: r.miss_tokens,
            completion: r.completion_tokens,
            ttftMs: r.ttft_ms,
            timestamp: r.created_at ?? '',
          }));
        }
      }
      if (cache) {
        this.cacheStatus = cache;
      }
    } finally {
      this.telemetryLoading = false;
    }
  }

  async pruneTelemetryNow() {
    if (this.pruningTelemetry) return;
    this.pruningTelemetry = true;
    try {
      const res = await apiFetch<{ deleted: number }>('/api/v1/telemetry/prune', {
        method: 'POST',
        body: JSON.stringify({ max_age_days: 14, max_rows_per_thread: 10000 }),
      });
      await this.refreshTelemetry(false);
      this.notify(`Pruned ${res.deleted} old telemetry row(s)`, 'success');
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Telemetry prune failed', 'error');
    } finally {
      this.pruningTelemetry = false;
    }
  }

  async reindexCacheNow() {
    if (this.reindexingCache) return;
    this.reindexingCache = true;
    try {
      const res = await apiFetch<{ kb_indexed: number; cache_stats?: CacheIndexStats }>('/api/v1/cache/reindex', {
        method: 'POST',
      });
      if (res.cache_stats) {
        this.cacheStatus = res.cache_stats;
      }
      await this.refreshTelemetry(true);
      this.notify(`Reindexed RepoMap & ${res.kb_indexed} KB doc(s)`, 'success');
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Cache reindex failed', 'error');
    } finally {
      this.reindexingCache = false;
    }
  }

  async refreshCrews() {
    const limit = refreshWindowLimit(this.crews.length, 20, 200);
    const res = await apiFetch<{ crews: CrewSession[]; leases: LeaseInfo[]; page?: OffsetPageMeta }>(
      `/api/v1/crews${buildOffsetQuery({ limit, offset: 0, extra: { all: 1 } })}`
    ).catch(() => null);
    if (res) {
      this.crews = res.crews ?? [];
      this.crewsPage = res.page ?? { total: this.crews.length, limit, offset: 0, has_more: false };
      this.leases = res.leases ?? [];
    }
  }

  async loadMoreCrews() {
    if (this.crewsLoadingMore || !this.crewsPage.has_more) return;
    this.crewsLoadingMore = true;
    try {
      const offset = this.crews.length;
      const res = await apiFetch<{ crews: CrewSession[]; leases: LeaseInfo[]; page?: OffsetPageMeta }>(
        `/api/v1/crews${buildOffsetQuery({ limit: 20, offset, extra: { all: 1 } })}`
      ).catch(() => null);
      if (res) {
        this.crews = mergeUniqueByKey(this.crews, res.crews ?? [], (c) => c.id);
        this.crewsPage = res.page ?? { total: this.crews.length, limit: 20, offset, has_more: false };
        if (res.leases) this.leases = res.leases;
      }
    } finally {
      this.crewsLoadingMore = false;
    }
  }

  async refreshMounts(q = this.mountsQuery, forceRefresh = false) {
    const isSameQuery = q === this.mountsQuery;
    const filesLimit = isSameQuery ? refreshWindowLimit(this.mounts?.files?.length ?? 0, 100, 500) : 100;
    const hiddenLimit = isSameQuery ? refreshWindowLimit(this.mounts?.unmounted_files?.length ?? 0, 100, 500) : 100;
    const qs = buildOffsetQuery({
      limit: filesLimit,
      offset: 0,
      extra: {
        q: q || undefined,
        unmounted_limit: hiddenLimit,
        refresh: forceRefresh ? 1 : undefined,
      },
    });
    const res = await apiFetch<MountsListResponse>(`/api/v1/mounts${qs}`).catch(() => null);
    if (res) {
      this.mountsQuery = q;
      this.mounts = res;
      this.mountsFilesPage = res.files_page ?? { total: res.files?.length ?? 0, limit: filesLimit, offset: 0, has_more: false };
      this.mountsHiddenPage = res.unmounted_page ?? { total: res.unmounted_files?.length ?? 0, limit: hiddenLimit, offset: 0, has_more: false };
      this.mountsVersion++;
    }
  }

  async loadMoreMountedFiles() {
    if (this.mountsLoadingMore || !this.mountsFilesPage.has_more || !this.mounts) return;
    this.mountsLoadingMore = true;
    try {
      const offset = this.mounts.files?.length ?? 0;
      const qs = buildOffsetQuery({
        limit: 100,
        offset,
        extra: { q: this.mountsQuery || undefined, scope: 'mounted' },
      });
      const res = await apiFetch<MountsListResponse>(`/api/v1/mounts${qs}`).catch(() => null);
      if (res && this.mounts) {
        const merged = mergeUniqueByKey(this.mounts.files ?? [], res.files ?? [], (f) => f.rel_path);
        this.mounts = { ...this.mounts, files: merged };
        this.mountsFilesPage = res.files_page ?? { total: merged.length, limit: 100, offset, has_more: false };
        this.mountsVersion++;
      }
    } finally {
      this.mountsLoadingMore = false;
    }
  }

  async loadMoreHiddenFiles() {
    if (this.mountsLoadingMore || !this.mountsHiddenPage.has_more || !this.mounts) return;
    this.mountsLoadingMore = true;
    try {
      const offset = this.mounts.unmounted_files?.length ?? 0;
      const qs = buildOffsetQuery({
        limit: 100,
        offset,
        prefix: 'unmounted',
        extra: { q: this.mountsQuery || undefined, scope: 'unmounted' },
      });
      const res = await apiFetch<MountsListResponse>(`/api/v1/mounts${qs}`).catch(() => null);
      if (res && this.mounts) {
        const merged = mergeUniqueByKey(this.mounts.unmounted_files ?? [], res.unmounted_files ?? [], (f) => f.rel_path);
        this.mounts = { ...this.mounts, unmounted_files: merged };
        this.mountsHiddenPage = res.unmounted_page ?? { total: merged.length, limit: 100, offset, has_more: false };
        this.mountsVersion++;
      }
    } finally {
      this.mountsLoadingMore = false;
    }
  }

  async setFileMountMode(relPath: string, accessMode: AccessMode) {
    await apiFetch('/api/v1/mounts/mode', {
      method: 'PATCH',
      body: JSON.stringify({ path: relPath, access_mode: accessMode }),
    });
    await this.refreshMounts(this.mountsQuery, true);
    this.notify(
      accessMode === 'ignored'
        ? `Unmounted ${relPath} from Tether project (invisible to AI)`
        : `Mounted ${relPath} as ${accessMode.toUpperCase()}`,
      'success'
    );
  }

  async refreshDiffs() {
    const limit = refreshWindowLimit(this.diffs?.turns?.length ?? 0, 10, 100);
    const res = await apiFetch<DiffsResponse>(`/api/v1/diffs${buildOffsetQuery({ limit, offset: 0 })}`).catch(() => null);
    if (res) {
      this.diffs = res;
      this.diffsPage = res.page ?? { total: res.turns?.length ?? 0, limit, offset: 0, has_more: false };
    }
  }

  async loadMoreDiffs() {
    if (this.diffsLoadingMore || !this.diffsPage.has_more || !this.diffs) return;
    this.diffsLoadingMore = true;
    try {
      const offset = this.diffs.turns?.length ?? 0;
      const qs = buildOffsetQuery({ limit: 10, offset, extra: { include_git: 0 } });
      const res = await apiFetch<DiffsResponse>(`/api/v1/diffs${qs}`).catch(() => null);
      if (res && this.diffs) {
        const merged = mergeUniqueByKey(this.diffs.turns ?? [], res.turns ?? [], (t) => t.turn);
        this.diffs = { ...this.diffs, turns: merged };
        this.diffsPage = res.page ?? { total: merged.length, limit: 10, offset, has_more: false };
      }
    } finally {
      this.diffsLoadingMore = false;
    }
  }

  async refreshTodos() {
    const limit = refreshWindowLimit(this.todos.length, 50, 200);
    const res = await apiFetch<{ todos: TodoItem[]; page?: OffsetPageMeta; pending_total?: number; completed_total?: number }>(
      `/api/v1/todos${buildOffsetQuery({ limit, offset: 0, extra: { all: 1 } })}`
    ).catch(() => null);
    if (res) {
      this.todos = res.todos ?? [];
      this.todosPage = res.page ?? { total: this.todos.length, limit, offset: 0, has_more: false };
      this.todosPendingTotal = res.pending_total ?? this.todos.filter((t) => t.Status !== 'completed').length;
      this.todosCompletedTotal = res.completed_total ?? this.todos.filter((t) => t.Status === 'completed').length;
    }
  }

  async loadMoreTodos() {
    if (this.todosLoadingMore || !this.todosPage.has_more) return;
    this.todosLoadingMore = true;
    try {
      const offset = this.todos.length;
      const res = await apiFetch<{ todos: TodoItem[]; page?: OffsetPageMeta; pending_total?: number; completed_total?: number }>(
        `/api/v1/todos${buildOffsetQuery({ limit: 50, offset, extra: { all: 1 } })}`
      ).catch(() => null);
      if (res) {
        this.todos = mergeUniqueByKey(this.todos, res.todos ?? [], (t) => t.ID);
        this.todosPage = res.page ?? { total: this.todos.length, limit: 50, offset, has_more: false };
        if (res.pending_total !== undefined) this.todosPendingTotal = res.pending_total;
        if (res.completed_total !== undefined) this.todosCompletedTotal = res.completed_total;
      }
    } finally {
      this.todosLoadingMore = false;
    }
  }

  async refreshPlan() {
    const res = await apiFetch<{ content: string; mode: GovernanceMode }>('/api/v1/plan').catch(() => null);
    if (res) {
      this.planContent = res.content ?? '';
      this.mode = res.mode ?? this.mode;
      this.planVersion++;
    }
  }

  async refreshThreads() {
    const limit = refreshWindowLimit(this.threads.length, 30, 200);
    const res = await apiFetch<{
      active_thread_id: string;
      active_thread?: ConversationThread;
      threads: ConversationThread[];
      page?: OffsetPageMeta;
    }>(`/api/v1/threads${buildOffsetQuery({ limit, offset: 0 })}`).catch(() => null);
    if (res) {
      let list = res.threads ?? [];
      if (res.active_thread && !list.some((t) => t.id === res.active_thread!.id)) {
        list = [...list, res.active_thread];
      }
      this.threads = list;
      this.threadsPage = res.page ?? { total: list.length, limit, offset: 0, has_more: false };
      if (res.active_thread_id) this.activeThreadId = res.active_thread_id;
    }
  }

  async loadMoreThreads() {
    if (this.threadsLoadingMore || !this.threadsPage.has_more) return;
    this.threadsLoadingMore = true;
    try {
      const offset = Math.min(this.threads.length, this.threadsPage.total);
      const res = await apiFetch<{
        active_thread_id: string;
        active_thread?: ConversationThread;
        threads: ConversationThread[];
        page?: OffsetPageMeta;
      }>(`/api/v1/threads${buildOffsetQuery({ limit: 30, offset })}`).catch(() => null);
      if (res) {
        this.threads = mergeUniqueByKey(this.threads, res.threads ?? [], (t) => t.id);
        this.threadsPage = res.page ?? { total: this.threads.length, limit: 30, offset, has_more: false };
      }
    } finally {
      this.threadsLoadingMore = false;
    }
  }

  async loadThreadEvents(threadID: string, preserveLocal = false) {
    if (!threadID) return;
    const vis = this.processDisplayMode === 'clean' ? 'visible' : undefined;
    const res = await apiFetch<{
      thread: ConversationThread;
      events: ConversationEvent[];
      page?: CursorPageMeta;
      hidden_process_count?: number;
    }>(
      `/api/v1/threads/${encodeURIComponent(threadID)}/events${buildCursorQuery({ limit: 80, extra: { visibility: vis } })}`
    ).catch(() => null);
    if (!res) return;
    // Ignore stale response if the user switched threads or a new turn started dispatching.
    if (threadID !== this.activeThreadId || (this.turnActive && !this.finishingTurn)) return;
    if (typeof res.hidden_process_count === 'number') {
      this.hiddenProcessCount = res.hidden_process_count;
    }
    const items: ChatTimelineItem[] = [];
    for (const ev of res.events ?? []) {
      const parsed = parseEventToTimeline(ev);
      if (parsed) items.push(parsed);
    }
    const pageMeta: CursorPageMeta = res.page ?? {
      total: items.length,
      limit: 80,
      has_more: false,
    };

    if (!preserveLocal) {
      this.timeline = items;
      this.timelinePage = pageMeta;
      return;
    }
    // Same-thread post-turn reload: keep on-screen transcript if server returned nothing usable,
    // preserve already-loaded older persisted pages when contiguous, and keep local-only notices/errors.
    if (items.length === 0 && this.timeline.length > 0) return;

    const incomingSeqs = items.map((m) => m.seq).filter((s): s is number => typeof s === 'number' && s > 0);
    const oldestIncomingSeq = incomingSeqs.length > 0 ? Math.min(...incomingSeqs) : 0;

    let mergedPersisted = items;
    let mergedPage = pageMeta;
    if (oldestIncomingSeq > 0) {
      const existingOlder = this.timeline.filter(
        (m) => typeof m.seq === 'number' && m.seq > 0 && m.seq < oldestIncomingSeq
      );
      if (existingOlder.length > 0) {
        const newestOlderSeq = Math.max(...existingOlder.map((m) => m.seq as number));
        // Only preserve older pages if contiguous (no gap from a >80 event turn)
        if (newestOlderSeq + 1 >= oldestIncomingSeq) {
          mergedPersisted = prependUniqueByKey(existingOlder, items, (m) => m.id);
          const oldestOverallSeq = Math.min(...existingOlder.map((m) => m.seq as number));
          mergedPage = {
            ...pageMeta,
            has_more: this.timelinePage.has_more,
            next_before_seq: this.timelinePage.has_more ? oldestOverallSeq : undefined,
          };
        }
      }
    }

    const persistedIds = new Set(mergedPersisted.map((m) => m.id));
    let lastUserIdx = -1;
    for (let i = mergedPersisted.length - 1; i >= 0; i--) {
      if (mergedPersisted[i].kind === 'user') {
        lastUserIdx = i;
        break;
      }
    }
    const hasPersistedPausedInLatestTurn = mergedPersisted
      .slice(lastUserIdx + 1)
      .some((m) => m.kind === 'paused');
    const localOnly = this.timeline.filter(
      (m) =>
        !persistedIds.has(m.id) &&
        (m.kind === 'notice' || m.kind === 'error' || (m.kind === 'paused' && !hasPersistedPausedInLatestTurn))
    );
    this.timeline = localOnly.length > 0 ? [...mergedPersisted, ...localOnly] : mergedPersisted;
    this.timelinePage = mergedPage;
  }

  async loadOlderThreadEvents() {
    if (this.timelineLoadingOlder || !this.timelinePage.has_more || !this.activeThreadId) return;
    const beforeSeq = this.timelinePage.next_before_seq;
    if (!beforeSeq || beforeSeq <= 0) return;
    const threadID = this.activeThreadId;
    this.timelineLoadingOlder = true;
    try {
      const vis = this.processDisplayMode === 'clean' ? 'visible' : undefined;
      const res = await apiFetch<{ thread: ConversationThread; events: ConversationEvent[]; page?: CursorPageMeta }>(
        `/api/v1/threads/${encodeURIComponent(threadID)}/events${buildCursorQuery({ limit: 80, beforeSeq, extra: { visibility: vis } })}`
      ).catch(() => null);
      if (!res || threadID !== this.activeThreadId) return;
      const older: ChatTimelineItem[] = [];
      for (const ev of res.events ?? []) {
        const parsed = parseEventToTimeline(ev);
        if (parsed) older.push(parsed);
      }
      if (older.length > 0) {
        this.timeline = prependUniqueByKey(older, this.timeline, (m) => m.id);
      }
      if (res.page) {
        this.timelinePage = res.page;
      } else {
        this.timelinePage = { ...this.timelinePage, has_more: false, next_before_seq: undefined };
      }
    } finally {
      this.timelineLoadingOlder = false;
    }
  }

  async selectThread(threadID: string): Promise<boolean> {
    if (this.turnActive || this.finishingTurn) {
      this.notify('Finish or abort the active turn before switching threads', 'warn');
      return false;
    }
    try {
      await apiFetch<ConversationThread>('/api/v1/threads', {
        method: 'POST',
        body: JSON.stringify({ id: threadID }),
      });
      this.activeThreadId = threadID;
      this.timeline = [];
      this.timelinePage = emptyCursorMeta(80);
      this.chatSubTab = 'main';
      await this.loadThreadEvents(threadID, false);
      await this.refreshCrews();
      return true;
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to switch thread', 'error');
      return false;
    }
  }

  async createThread(title = ''): Promise<boolean> {
    if (this.turnActive || this.finishingTurn) {
      this.notify('Finish or abort the active turn before creating a thread', 'warn');
      return false;
    }
    try {
      const created = await apiFetch<ConversationThread>('/api/v1/threads', {
        method: 'POST',
        body: JSON.stringify({ title: title.trim() || undefined, mode: this.mode }),
      });
      this.activeThreadId = created.id;
      this.timeline = [];
      this.timelinePage = emptyCursorMeta(80);
      this.chatSubTab = 'main';
      await this.refreshThreads();
      return true;
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to create thread', 'error');
      return false;
    }
  }

  async refreshWorkspaces() {
    try {
      const res = await apiFetch<WorkspacesListResponse>('/api/v1/workspaces');
      this.warmWorkspaces = res.workspaces ?? [];
    } catch {
      // Non-fatal: older servers or unauthenticated states ignore workspace list.
    }
  }

  async switchMode(next: GovernanceMode) {
    try {
      await apiFetch('/api/v1/settings', {
        method: 'PUT',
        body: JSON.stringify({ mode: next }),
      });
      this.mode = next;
      if (this.project) this.project = { ...this.project, mode: next };
      if (this.turnActive && next !== 'code') {
        this.notify(
          `Switched to [${next.toUpperCase()}] — active step will finish; click Stop to halt now.`,
          'warn'
        );
      } else {
        this.notify(`Switched to [${next.toUpperCase()}] mode`, 'info');
      }
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to switch mode', 'error');
    }
  }

  async undoLastTurn() {
    if (this.undoInFlight) return;
    if (this.turnActive) {
      this.notify('Finish or stop the active turn before undoing.', 'warn');
      return;
    }
    this.undoInFlight = true;
    try {
      await this.refreshDiffs();
      const latest = this.diffs?.turns?.[0]?.turn;
      if (!latest) {
        this.notify('Nothing to undo — no file changes captured yet.', 'info');
        return;
      }
      await apiFetch('/api/v1/diffs/undo-turn', {
        method: 'POST',
        body: JSON.stringify({ turn: latest, force: false }),
      });
      await Promise.all([this.refreshDiffs(), this.refreshMounts()]);
      this.notify(`Restored changes from turn ${latest}`, 'success');
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        this.activeView = 'chat';
        this.drawerOpen = true;
        this.workbenchTab = 'diffs';
        this.notify(err.message || 'Undo blocked by conflict — inspect Changes first.', 'warn');
        return;
      }
      this.notify(err instanceof Error ? err.message : 'Undo failed', 'error');
    } finally {
      this.undoInFlight = false;
    }
  }

  async sendChat(rawPrompt: string) {
    const prompt = rawPrompt.trim();
    if (!prompt) return;

    const lower = prompt.toLowerCase();
    // Handle local slash-command ergonomics cleanly without sending them to the LLM
    if (lower === '/plan' || lower === '/mode plan') {
      await this.switchMode('plan');
      return;
    }
    if (lower === '/code' || lower === '/mode code') {
      await this.switchMode('code');
      return;
    }
    if (lower === '/review' || lower === '/mode review') {
      await this.switchMode('review');
      return;
    }
    if (lower === '/undo') {
      await this.undoLastTurn();
      return;
    }
    if (lower === '/new' || lower === '/clear') {
      const ok = await this.createThread();
      if (ok) this.notify('Started a new thread', 'info');
      return;
    }
    if (lower === '/approvals' || lower === '/approval') {
      this.openApprovalHub('all');
      return;
    }
    if (lower === '/compact') {
      await this.compactNow();
      return;
    }
    if (lower.startsWith('/btw ')) {
      this.btwOpen = true;
      await this.sendBtw(prompt.slice(5));
      return;
    }
    if (lower === '/btw') {
      this.btwOpen = true;
      return;
    }
    if (lower === '/terminal') {
      this.activeView = 'chat';
      this.drawerOpen = true;
      this.workbenchTab = 'terminal';
      return;
    }
    if (lower === '/files') {
      this.activeView = 'chat';
      this.drawerOpen = true;
      this.workbenchTab = 'files';
      return;
    }
    if (lower === '/diff' || lower === '/changes') {
      this.activeView = 'chat';
      this.drawerOpen = true;
      this.workbenchTab = 'diffs';
      return;
    }
    if (lower === '/usage' || lower === '/tokens' || lower === '/inspect db' || lower === '/inspect') {
      this.activeView = 'chat';
      this.drawerOpen = true;
      this.workbenchTab = 'usage';
      void this.refreshTelemetry(true);
      return;
    }
    if (lower === '/settings') {
      this.openSettings('models');
      return;
    }
    if (lower === '/mcp') {
      this.openSettings('mcp');
      return;
    }
    if (lower === '/skills') {
      this.openSettings('skills');
      return;
    }

    if (this.turnActive || this.finishingTurn) {
      this.queuedPrompts = [...this.queuedPrompts, { threadId: this.activeThreadId, prompt }];
      this.notify('Turn running — queued follow-up message', 'info');
      return;
    }

    await this.dispatchChatPrompt(prompt);
  }

  private async finishActiveTurn(finishedThreadId: string, flushQueue: boolean) {
    if (this.finishingTurn) return;
    this.finishingTurn = true;
    this.stopTurnWatchdog();
    try {
      await Promise.all([
        this.refreshTokens(),
        this.refreshCrews(),
        this.refreshThreads(),
        this.refreshDiffs(),
      ]).catch(() => {});
      if (finishedThreadId && finishedThreadId === this.activeThreadId) {
        await this.loadThreadEvents(finishedThreadId, true).catch(() => {});
      }
    } finally {
      this.turnActive = false;
      this.activeTurnId = '';
      this.activePrompt = '';
      this.turnActivity = null;
      this.stallWarning = null;
      this.finishingTurn = false;
    }
    if (flushQueue) {
      await this.flushNextQueuedPrompt();
    }
  }

  private evaluateStallWarning() {
    if (!this.turnActive) {
      this.stallWarning = null;
      return;
    }
    const act = this.turnActivity;
    const phase = act?.phase ?? 'calling_llm';
    if (phase === 'awaiting_approval' || this.pendingApprovals.length > 0 || phase === 'waiting_key') {
      this.stallWarning = null;
      return;
    }
    const lastMs = act?.last_activity_at || act?.started_at || 0;
    if (!lastMs) {
      this.stallWarning = null;
      return;
    }
    const silentSec = Math.floor((Date.now() - lastMs) / 1000);
    const thresholdSec = phase === 'executing_tool' || phase === 'waiting_crew' ? 25 : 20;
    if (silentSec >= thresholdSec) {
      const actionDesc = act?.detail || phase;
      this.stallWarning = `Belum ada aktivitas selama ${silentSec}s (${actionDesc}) — masih menunggu, atau klik Stop untuk membatalkan.`;
    } else {
      this.stallWarning = null;
    }
  }

  private startTurnWatchdog() {
    if (this.turnWatchdog) return;
    this.turnWatchdog = setInterval(async () => {
      if (!this.turnActive) {
        this.stopTurnWatchdog();
        return;
      }
      if (this.dispatchingCount > 0 || this.finishingTurn) return;
      try {
        const res = await apiFetch<{
          turn_active: boolean;
          active_turn_id: string;
          active_prompt?: string;
          turn_activity?: TurnActivity | null;
          pending_approvals: PendingApproval[];
        }>('/api/v1/chat/approvals');
        if (Array.isArray(res.pending_approvals)) {
          this.pendingApprovals = res.pending_approvals;
        }
        if (res.turn_active) {
          if (res.active_prompt) this.activePrompt = res.active_prompt;
          if (res.turn_activity) {
            const incomingLast = res.turn_activity.last_activity_at ?? 0;
            const currentLast = this.turnActivity?.last_activity_at ?? 0;
            if (!this.turnActivity || incomingLast >= currentLast) {
              this.turnActivity = res.turn_activity;
            }
          }
          this.evaluateStallWarning();
        }
        if (!res.turn_active && this.dispatchingCount === 0 && !this.finishingTurn && this.turnActive) {
          // Backend turn already finished (e.g. SSE dropped or event was missed); reconcile cleanly
          this.timeline = this.timeline.map((m) => (m.streaming ? { ...m, streaming: false } : m));
          await this.finishActiveTurn(this.activeThreadId, true);
        }
      } catch {
        this.evaluateStallWarning();
      }
    }, 2000);
  }

  private stopTurnWatchdog() {
    if (this.turnWatchdog) {
      clearInterval(this.turnWatchdog);
      this.turnWatchdog = null;
    }
  }

  private async dispatchChatPrompt(prompt: string) {
    this.abortedByUser = false;
    const localMsgId = `local-u-${++this.timelineSeq}`;
    const dispatchThreadId = this.activeThreadId;
    this.timeline = [
      ...this.timeline,
      {
        id: localMsgId,
        kind: 'user',
        role: 'user',
        content: prompt,
      },
    ];
    this.turnActive = true;
    this.activePrompt = prompt.replace(/\s+/g, ' ').trim();
    const nowMs = Date.now();
    this.turnActivity = {
      phase: 'calling_llm',
      detail: 'Analyzing request…',
      started_at: nowMs,
      last_activity_at: nowMs,
    };
    this.stallWarning = null;
    this.startTurnWatchdog();
    this.dispatchingCount++;
    try {
      const res = await apiFetch<{ accepted: boolean; turn_id: string; thread_id: string }>('/api/v1/chat/send', {
        method: 'POST',
        body: JSON.stringify({ prompt, thread_id: dispatchThreadId || undefined }),
      });
      this.conflictRetryCount = 0;
      this.activeTurnId = res.turn_id;
      if (res.thread_id) this.activeThreadId = res.thread_id;
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        // Active turn still finishing or started concurrently; remove optimistic bubble and re-queue at front
        this.timeline = this.timeline.filter((m) => m.id !== localMsgId);
        this.queuedPrompts = [{ threadId: dispatchThreadId, prompt }, ...this.queuedPrompts];
        await this.refreshApprovals(true);
        if (!this.turnActive && !this.finishingTurn) {
          this.stopTurnWatchdog();
          if (this.conflictRetryCount < 3) {
            this.conflictRetryCount++;
            setTimeout(() => {
              if (!this.turnActive && !this.finishingTurn && this.queuedPrompts.length > 0) {
                void this.flushNextQueuedPrompt();
              }
            }, 150 * this.conflictRetryCount);
          } else {
            this.conflictRetryCount = 0;
            this.notify('Server busy — queued message kept in queue. Click Send now when ready.', 'warn');
          }
        }
        return;
      }
      this.turnActive = false;
      this.activePrompt = '';
      this.turnActivity = null;
      this.stallWarning = null;
      this.stopTurnWatchdog();
      this.timeline = [
        ...this.timeline,
        {
          id: `err-${++this.timelineSeq}`,
          kind: 'error',
          content: err instanceof Error ? err.message : 'Failed to send prompt',
        },
      ];
    } finally {
      this.dispatchingCount = Math.max(0, this.dispatchingCount - 1);
    }
  }

  async flushNextQueuedPrompt() {
    if (this.turnActive || this.finishingTurn || this.queuedPrompts.length === 0) return;
    const idx = this.queuedPrompts.findIndex(
      (q) => !q.threadId || !this.activeThreadId || q.threadId === this.activeThreadId
    );
    if (idx < 0) return;
    const target = this.queuedPrompts[idx];
    this.queuedPrompts = this.queuedPrompts.filter((_, i) => i !== idx);
    if (target.prompt && target.prompt.trim()) {
      await this.dispatchChatPrompt(target.prompt);
    }
  }

  async sendQueuedPromptNow(index: number) {
    if (index < 0 || index >= this.queuedPrompts.length) return;
    if (this.turnActive || this.finishingTurn) {
      await this.refreshApprovals(true);
      if (this.turnActive || this.finishingTurn) {
        this.notify('Wait for current turn to finish or click Stop first', 'warn');
        return;
      }
    }
    const target = this.queuedPrompts[index];
    this.queuedPrompts = this.queuedPrompts.filter((_, i) => i !== index);
    if (target.prompt && target.prompt.trim()) {
      await this.dispatchChatPrompt(target.prompt);
    }
  }

  removeQueuedPrompt(index: number) {
    this.queuedPrompts = this.queuedPrompts.filter((_, i) => i !== index);
  }

  async abortChat() {
    this.abortedByUser = true;
    try {
      await apiFetch('/api/v1/chat/abort', { method: 'POST', body: JSON.stringify({}) });
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to abort turn', 'error');
    } finally {
      this.turnActive = false;
      this.activeTurnId = '';
      this.activePrompt = '';
      this.turnActivity = null;
      this.stallWarning = null;
      this.finishingTurn = false;
      this.pendingApprovals = [];
      this.stopTurnWatchdog();
      this.timeline = this.timeline.map((m) => (m.streaming ? { ...m, streaming: false } : m));
    }
  }

  async compactNow() {
    if (this.compacting) return;
    if (this.turnActive) {
      this.notify('Finish or stop the active turn before compacting.', 'warn');
      return;
    }
    this.compacting = true;
    try {
      const res = await apiFetch<{ condensed: boolean; condensed_count: number; remaining_count: number; reason?: string }>(
        '/api/v1/chat/compact',
        { method: 'POST', body: JSON.stringify({ force: true }) }
      );
      if (res.condensed) {
        this.notify(
          `Context compacted — ${res.condensed_count} older messages summarized (${res.remaining_count} kept)`,
          'success'
        );
        await this.refreshTokens();
        if (this.activeThreadId) await this.loadThreadEvents(this.activeThreadId, true);
      } else {
        this.notify('Conversation is already compact', 'info');
      }
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Compaction failed', 'error');
    } finally {
      this.compacting = false;
    }
  }

  openApprovalHub(filter: 'all' | string = 'all') {
    this.closePopovers();
    this.approvalHubFilter = filter;
    this.approvalHubOpen = true;
  }

  async refreshApprovals(forceTurnSync = false) {
    const res = await apiFetch<{
      turn_active: boolean;
      active_turn_id: string;
      active_prompt?: string;
      turn_activity?: TurnActivity | null;
      pending_approvals: PendingApproval[];
    }>('/api/v1/chat/approvals').catch(() => null);
    if (res) {
      if (forceTurnSync || (this.dispatchingCount === 0 && !this.finishingTurn)) {
        this.turnActive = res.turn_active;
        this.activeTurnId = res.active_turn_id ?? '';
        this.activePrompt = res.turn_active ? (res.active_prompt ?? '') : '';
        this.turnActivity = res.turn_active ? (res.turn_activity ?? null) : null;
        if (!res.turn_active) this.stallWarning = null;
      }
      this.pendingApprovals = res.pending_approvals ?? [];
    }
  }

  async submitApproval(id: string, verdict: 'once' | 'folder' | 'session' | 'reject', reason = '') {
    try {
      await apiFetch('/api/v1/chat/approval', {
        method: 'POST',
        body: JSON.stringify({ id, verdict, reason }),
      });
      this.pendingApprovals = this.pendingApprovals.filter((p) => p.id !== id);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        await this.refreshApprovals();
        this.notify('Approval already resolved or expired', 'info');
        return;
      }
      throw err;
    }
  }

  async submitBatchApprovals(
    verdict: 'once' | 'folder' | 'session' | 'reject',
    options: { ids?: string[]; all?: boolean; actorId?: string; reason?: string } = {}
  ) {
    let res: { ok: boolean; ids?: string[]; count?: number };
    try {
      res = await apiFetch<{ ok: boolean; ids?: string[]; count?: number }>('/api/v1/chat/approval', {
        method: 'POST',
        body: JSON.stringify({
          ids: options.ids,
          all: options.all ?? false,
          actor_id: options.actorId ?? '',
          verdict,
          reason: options.reason ?? '',
        }),
      });
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        await this.refreshApprovals();
        this.notify('Approvals already resolved or expired', 'info');
        return;
      }
      throw err;
    }
    const removed = new Set(res.ids ?? options.ids ?? []);
    if (options.all && !options.actorId) {
      this.pendingApprovals = [];
    } else if (options.actorId) {
      this.pendingApprovals = this.pendingApprovals.filter(
        (p) => (p.actor_id || 'main') !== options.actorId && !removed.has(p.id)
      );
    } else {
      this.pendingApprovals = this.pendingApprovals.filter((p) => !removed.has(p.id));
    }
    this.notify(
      `${verdict === 'reject' ? 'Rejected' : 'Approved'} ${res.count ?? (removed.size || 1)} request(s)`,
      verdict === 'reject' ? 'warn' : 'success'
    );
  }

  async sendBtw(question: string) {
    const q = question.trim();
    if (!q || this.btwBusy) return;
    this.btwBusy = true;
    const entryId = `btw-${++this.timelineSeq}`;
    this.btwHistory = [...this.btwHistory, { id: entryId, question: q, answer: '' }];
    try {
      const res = await apiFetch<{ question: string; answer: string; usage: UsageMetrics }>('/api/v1/chat/btw', {
        method: 'POST',
        body: JSON.stringify({ question: q }),
      });
      this.btwUsage = res.usage;
      this.btwHistory = this.btwHistory.map((item) =>
        item.id === entryId ? { ...item, answer: res.answer, usage: res.usage } : item
      );
      await this.refreshTokens();
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'Side-chat error';
      this.btwHistory = this.btwHistory.map((item) =>
        item.id === entryId ? { ...item, error: msg } : item
      );
    } finally {
      this.btwBusy = false;
    }
  }

  async promoteBtw(question: string, answer: string) {
    try {
      await apiFetch('/api/v1/chat/btw/promote', {
        method: 'POST',
        body: JSON.stringify({ question, answer }),
      });
      this.notify('Promoted /btw Q&A to Main thread tail', 'success');
      if (this.activeThreadId) await this.loadThreadEvents(this.activeThreadId, true);
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to promote /btw note', 'error');
    }
  }

  async pinBtw(topic: string, decision: string, reason = '') {
    try {
      await apiFetch('/api/v1/chat/btw/pin', {
        method: 'POST',
        body: JSON.stringify({ topic: topic || 'btw', decision, reason }),
      });
      this.notify('Pinned decision to .tether/session.db', 'success');
    } catch (err) {
      this.notify(err instanceof Error ? err.message : 'Failed to pin decision', 'error');
    }
  }

  async openProject(path: string, init: boolean) {
    // C5: Preserve current workspace's queued prompts before switching.
    if (this.workspaceId) {
      this.queuesByWorkspace[this.workspaceId] = [...this.queuedPrompts];
    }

    const opened = await apiFetch<{
      workspace_id: string;
      workspace: WarmWorkspaceSummary;
      workspaces?: WarmWorkspaceSummary[];
    }>('/api/v1/workspaces/open', {
      method: 'POST',
      body: JSON.stringify({ path, init, set_default: false }),
    });

    this.workspaceId = opened.workspace_id;
    setActiveWorkspace(opened.workspace_id, opened.workspace?.workspace ?? path);
    if (opened.workspaces) {
      this.warmWorkspaces = opened.workspaces;
    }

    const proj = await apiFetch<ProjectInfo>('/api/v1/project');
    this.stopTurnWatchdog();
    this.project = proj;
    this.mode = proj.mode;
    this.timeline = [];
    this.timelinePage = emptyCursorMeta(80);
    this.threadsPage = emptyOffsetMeta(30);
    this.crewsPage = emptyOffsetMeta(20);
    this.todosPage = emptyOffsetMeta(50);
    this.diffsPage = emptyOffsetMeta(10);
    this.mountsFilesPage = emptyOffsetMeta(100);
    this.mountsHiddenPage = emptyOffsetMeta(100);
    this.mountsQuery = '';
    this.queuedPrompts = this.queuesByWorkspace[this.workspaceId] ?? [];
    this.pendingApprovals = proj.pending_approvals ?? [];
    this.btwHistory = [];
    this.btwUsage = null;
    this.crewStreams = {};
    this.crewActivity = {};
    this.chatSubTab = 'main';
    this.turnActive = Boolean(proj.turn_active);
    this.activeTurnId = proj.active_turn_id ?? '';
    this.activePrompt = proj.turn_active ? (proj.active_prompt ?? '') : '';
    this.turnActivity = proj.turn_active ? (proj.turn_activity ?? null) : null;
    this.stallWarning = null;
    this.finishingTurn = false;
    this.waterfall = [];
    this.prevMainCalls = 0;
    this.prevMainCached = 0;
    this.prevMainMiss = 0;
    this.prevMainCompletion = 0;
    this.connectSSE();
    await Promise.all([this.refreshAll(), this.refreshWorkspaces()]);
    this.diffsVersion++;
    this.notify(`Focused workspace ${proj.workspace}`, 'success');
  }

  connectSSE() {
    if (this.es) {
      this.es.close();
      this.es = null;
    }
    const es = new EventSource(withWorkspaceQuery('/api/v1/events', this.workspaceId));
    this.es = es;
    const matchesWS = (d: { workspace_id?: string } | null): boolean =>
      !d?.workspace_id || !this.workspaceId || d.workspace_id === this.workspaceId;

    es.addEventListener('workspaces.updated', () => {
      void this.refreshWorkspaces();
    });

    es.addEventListener('connected', async (ev) => {
      this.sseConnected = true;
      const wasActive = this.turnActive;
      const d = safeJSON<{
        turn_active?: boolean;
        active_turn_id?: string;
        active_prompt?: string;
        turn_activity?: TurnActivity | null;
        pending_approvals?: PendingApproval[];
      }>(ev.data);
      if (d) {
        if (typeof d.turn_active === 'boolean' && this.dispatchingCount === 0 && !this.finishingTurn) {
          this.turnActive = d.turn_active;
          if (d.turn_active) {
            this.startTurnWatchdog();
          } else {
            this.stopTurnWatchdog();
          }
        }
        if (typeof d.active_turn_id === 'string' && this.dispatchingCount === 0 && !this.finishingTurn) {
          this.activeTurnId = d.active_turn_id;
        }
        if (this.dispatchingCount === 0 && !this.finishingTurn) {
          this.activePrompt = d.turn_active ? (d.active_prompt ?? '') : '';
          this.turnActivity = d.turn_active ? (d.turn_activity ?? null) : null;
          if (!d.turn_active) this.stallWarning = null;
        }
        if (Array.isArray(d.pending_approvals)) {
          this.pendingApprovals = d.pending_approvals;
        }
        if (wasActive && d.turn_active === false && this.dispatchingCount === 0 && !this.finishingTurn) {
          this.timeline = this.timeline.map((m) => (m.streaming ? { ...m, streaming: false } : m));
          await this.finishActiveTurn(this.activeThreadId, true);
        }
      }
    });

    es.onerror = () => {
      this.sseConnected = false;
    };

    es.addEventListener('chat.delta', (ev) => {
      const d = safeJSON<{ workspace_id?: string; thread_id?: string; turn_id?: string; kind?: string; text?: string }>(ev.data);
      if (!d || !matchesWS(d)) return;
      if (d.thread_id && this.activeThreadId && d.thread_id !== this.activeThreadId) return;
      if (d.turn_id && this.activeTurnId && d.turn_id !== this.activeTurnId) return;
      if (d.kind === 'content' || d.kind === 'reasoning') {
        const nowMs = Date.now();
        const detail = d.kind === 'reasoning' ? 'Thinking…' : 'Writing response…';
        this.turnActivity = {
          phase: 'streaming',
          detail,
          started_at: this.turnActivity?.phase === 'streaming' ? (this.turnActivity.started_at ?? nowMs) : nowMs,
          last_activity_at: nowMs,
          turn_id: d.turn_id || this.activeTurnId,
          active_prompt: this.activePrompt,
        };
        this.stallWarning = null;
      }
      const tid = d.turn_id || this.activeTurnId || 'live';
      const streamId = `stream-${tid}`;
      const existingIdx = this.timeline.findIndex((m) => m.id === streamId);

      if (d.kind === 'endstep') {
        if (existingIdx >= 0) {
          this.timeline[existingIdx] = {
            ...this.timeline[existingIdx],
            streaming: false,
            clarifications: extractClarificationQuestions(this.timeline[existingIdx].content),
          };
        }
        return;
      }

      if (existingIdx < 0) {
        this.timeline = [
          ...this.timeline,
          {
            id: streamId,
            kind: 'assistant',
            role: 'assistant',
            content: d.kind === 'content' ? (d.text ?? '') : '',
            reasoning: d.kind === 'reasoning' ? (d.text ?? '') : '',
            streaming: true,
          },
        ];
      } else {
        const cur = this.timeline[existingIdx];
        const nextContent = d.kind === 'content' ? cur.content + (d.text ?? '') : cur.content;
        const nextReasoning = d.kind === 'reasoning' ? (cur.reasoning ?? '') + (d.text ?? '') : cur.reasoning;
        this.timeline[existingIdx] = {
          ...cur,
          content: nextContent,
          reasoning: nextReasoning,
        };
      }
    });

    es.addEventListener('chat.done', async (ev) => {
      const d = safeJSON<{
        workspace_id?: string;
        thread_id?: string;
        turn_id?: string;
        reply?: string;
        provider?: string;
        model?: string;
      }>(ev.data);
      if (!matchesWS(d)) return;
      if (d?.turn_id && this.activeTurnId && d.turn_id !== this.activeTurnId) return;
      const finishedThreadId = d?.thread_id || this.activeThreadId;
      if (!d?.thread_id || d.thread_id === this.activeThreadId) {
        const streamId = `stream-${d?.turn_id || this.activeTurnId || 'live'}`;
        const idx = this.timeline.findIndex((m) => m.id === streamId);
        if (idx >= 0) {
          const finalText = this.timeline[idx].content || d?.reply || '';
          this.timeline[idx] = {
            ...this.timeline[idx],
            content: finalText,
            provider: d?.provider ?? this.timeline[idx].provider,
            model: d?.model ?? this.timeline[idx].model,
            streaming: false,
            clarifications: extractClarificationQuestions(finalText),
          };
        } else if (d?.reply) {
          this.timeline = [
            ...this.timeline,
            {
              id: `done-${++this.timelineSeq}`,
              kind: 'assistant',
              role: 'assistant',
              visibility: 'visible',
              channel: 'chat',
              provider: d.provider,
              model: d.model,
              content: d.reply,
              clarifications: extractClarificationQuestions(d.reply),
            },
          ];
        }
      }
      await this.finishActiveTurn(finishedThreadId, true);
    });

    es.addEventListener('chat.error', async (ev) => {
      const d = safeJSON<{ workspace_id?: string; thread_id?: string; turn_id?: string; error?: string }>(ev.data);
      if (!matchesWS(d)) return;
      if (d?.turn_id && this.activeTurnId && d.turn_id !== this.activeTurnId) return;
      const finishedThreadId = d?.thread_id || this.activeThreadId;
      if (!d?.thread_id || d.thread_id === this.activeThreadId) {
        const streamId = `stream-${d?.turn_id || this.activeTurnId || 'live'}`;
        this.timeline = this.timeline.map((m) => (m.id === streamId ? { ...m, streaming: false } : m));
        this.timeline = [
          ...this.timeline,
          {
            id: `err-${++this.timelineSeq}`,
            kind: 'error',
            content: d?.error || 'Turn failed',
          },
        ];
      }
      // C5: Pause queued prompts on error so 429/stuck_detection never auto-fires the rest of the queue.
      if (this.queuedPrompts.length > 0 && !this.abortedByUser) {
        this.notify('Queue paused after error — review and click Send now when ready.', 'warn');
      }
      await this.finishActiveTurn(finishedThreadId, false);
    });

    es.addEventListener('turn.activity', (ev) => {
      const d = safeJSON<TurnActivity & { workspace_id?: string; thread_id?: string }>(ev.data);
      if (!d || !matchesWS(d)) return;
      if (d.turn_id && this.activeTurnId && d.turn_id !== this.activeTurnId) return;
      if (d.active_prompt) this.activePrompt = d.active_prompt;
      const prev = this.turnActivity;
      this.turnActivity = {
        phase: d.phase,
        detail: d.detail,
        tool: d.tool,
        provider: d.provider || prev?.provider,
        model: d.model || prev?.model,
        step: d.step || prev?.step,
        message_count: d.message_count || prev?.message_count,
        est_tokens: d.est_tokens || prev?.est_tokens,
        prompt_preview: d.prompt_preview || prev?.prompt_preview,
        channel: d.channel || prev?.channel,
        started_at: d.started_at,
        last_activity_at: d.last_activity_at || Date.now(),
        turn_id: d.turn_id,
        active_prompt: d.active_prompt,
      };
      if (d.channel === 'background' && d.detail) {
        this.pushBackgroundEvent(d.phase || 'background', d.detail);
      }
      this.stallWarning = null;
    });

    es.addEventListener('chat.paused', async (ev) => {
      const d = safeJSON<
        PauseMeta & { workspace_id?: string; thread_id?: string; turn_id?: string; message?: string }
      >(ev.data);
      if (!matchesWS(d)) return;
      if (d?.turn_id && this.activeTurnId && d.turn_id !== this.activeTurnId) return;
      const finishedThreadId = d?.thread_id || this.activeThreadId;
      if (!d?.thread_id || d.thread_id === this.activeThreadId) {
        const streamId = `stream-${d?.turn_id || this.activeTurnId || 'live'}`;
        this.timeline = this.timeline.map((m) => (m.id === streamId ? { ...m, streaming: false } : m));
        this.timeline = [
          ...this.timeline,
          {
            id: `paused-${++this.timelineSeq}`,
            kind: 'paused',
            content: d?.message || 'Agent paused after detecting a repeating loop.',
            pauseMeta: {
              reason: d?.reason || 'stuck_detection',
              kind: d?.kind,
              tool: d?.tool,
              args_brief: d?.args_brief,
              repeat: d?.repeat,
              hint: d?.hint || "Click 'Continue' to resume with a different strategy or send new guidance.",
              resumable: d?.resumable ?? true,
            },
          },
        ];
      }
      if (this.queuedPrompts.length > 0 && !this.abortedByUser) {
        this.notify('Queue paused while agent is paused — review and click Send now when ready.', 'warn');
      }
      await this.finishActiveTurn(finishedThreadId, false);
    });

    for (const noticeKind of ['keys.switched', 'stream.retry_reset', 'stuck_detection'] as const) {
      es.addEventListener(noticeKind, (ev) => {
        const d = safeJSON<{ workspace_id?: string; detail?: string }>(ev.data);
        if (!matchesWS(d)) return;
        const detail = d?.detail || ev.data;
        this.pushBackgroundEvent(noticeKind, detail);
        this.timeline = [
          ...this.timeline,
          {
            id: `notice-${noticeKind}-${++this.timelineSeq}`,
            kind: 'notice',
            visibility: 'process',
            channel: 'background',
            noticeKind,
            content: detail,
          },
        ];
      });
    }

    es.addEventListener('condenser.ran', async (ev) => {
      const d = safeJSON<{
        workspace_id?: string;
        reason?: string;
        condensed_count?: number;
        remaining_count?: number;
        summary?: string;
      }>(ev.data);
      if (!matchesWS(d)) return;
      const summaryText = d?.summary ?? '';
      const label = `Context compacted · ${d?.condensed_count ?? 0} messages summarized`;
      this.pushBackgroundEvent('condenser.ran', label);
      const last = this.timeline[this.timeline.length - 1];
      if (!(last?.kind === 'condensation' && last.content === summaryText)) {
        this.timeline = [
          ...this.timeline,
          {
            id: `condense-${++this.timelineSeq}`,
            kind: 'condensation',
            visibility: 'process',
            channel: 'background',
            noticeKind: label,
            content: summaryText,
          },
        ];
      }
      await this.refreshTokens();
    });

    es.addEventListener('approval.required', (ev) => {
      const apr = safeJSON<PendingApproval>(ev.data);
      if (!apr?.id || !matchesWS(apr)) return;
      if (!this.pendingApprovals.some((p) => p.id === apr.id)) {
        this.pendingApprovals = [...this.pendingApprovals, apr];
      }
      void this.refreshWorkspaces();
    });

    es.addEventListener('approval.resolved', (ev) => {
      const d = safeJSON<{ workspace_id?: string; id?: string }>(ev.data);
      if (!matchesWS(d)) return;
      if (d?.id) {
        this.pendingApprovals = this.pendingApprovals.filter((p) => p.id !== d.id);
      }
      void this.refreshWorkspaces();
    });

    es.addEventListener('crew.status', async (ev) => {
      const d = safeJSON<{ workspace_id?: string; crew_id?: string; status?: string }>(ev.data);
      if (!matchesWS(d)) return;
      await this.refreshCrews();
      if (d?.crew_id && d.status && d.status !== 'active') {
        if (d.crew_id in this.crewStreams) {
          const { [d.crew_id]: _removed, ...rest } = this.crewStreams;
          this.crewStreams = rest;
        }
        if (d.crew_id in this.crewActivity) {
          const { [d.crew_id]: _removedAct, ...restAct } = this.crewActivity;
          this.crewActivity = restAct;
        }
      }
    });

    es.addEventListener('crew.activity', (ev) => {
      const d = safeJSON<TurnActivity & { workspace_id?: string; crew_id?: string }>(ev.data);
      if (!d?.crew_id || !matchesWS(d)) return;
      this.crewActivity = {
        ...this.crewActivity,
        [d.crew_id]: {
          phase: d.phase,
          detail: d.detail,
          tool: d.tool,
          started_at: d.started_at,
          last_activity_at: d.last_activity_at || Date.now(),
        },
      };
    });

    es.addEventListener('crew.delta', (ev) => {
      const d = safeJSON<{ workspace_id?: string; crew_id?: string; kind?: string; text?: string }>(ev.data);
      if (!d?.crew_id || !matchesWS(d)) return;
      const cur = this.crewStreams[d.crew_id] ?? { content: '', reasoning: '' };
      if (d.kind === 'content') {
        this.crewStreams = {
          ...this.crewStreams,
          [d.crew_id]: { ...cur, content: cur.content + (d.text ?? '') },
        };
      } else if (d.kind === 'reasoning') {
        this.crewStreams = {
          ...this.crewStreams,
          [d.crew_id]: { ...cur, reasoning: cur.reasoning + (d.text ?? '') },
        };
      }
    });

    es.addEventListener('lease.updated', async () => {
      await Promise.all([this.refreshCrews(), this.refreshMounts()]);
    });

    es.addEventListener('diff.updated', async () => {
      this.diffsVersion++;
      await this.refreshDiffs();
    });

    es.addEventListener('todo.updated', async () => {
      await this.refreshTodos();
    });

    es.addEventListener('mount.updated', async () => {
      await this.refreshMounts();
    });

    es.addEventListener('plan.updated', async () => {
      await this.refreshPlan();
    });
  }

  disconnectSSE() {
    this.stopTurnWatchdog();
    if (this.es) {
      this.es.close();
      this.es = null;
    }
    this.sseConnected = false;
  }
}

function safeJSON<T>(raw: string): T | null {
  try {
    return JSON.parse(raw) as T;
  } catch {
    return null;
  }
}

export const app = new TetherStore();
