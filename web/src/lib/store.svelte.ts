import {
  ApiError,
  apiFetch,
  getActiveWorkspaceId,
  setActiveWorkspace,
  setCsrfToken,
  withWorkspaceQuery,
} from './api';
import { extractClarificationQuestions } from './markdown';
import type {
  AccessMode,
  AppView,
  AuthSession,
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
  ProjectInfo,
  SettingsResponse,
  SettingsTab,
  SetupStatusResponse,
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
      kind: 'condensation',
      content: summary,
      noticeKind: `Context compacted · ${count} messages summarized`,
      createdAt: ev.created_at,
    };
  }

  const content = typeof payload.content === 'string' ? payload.content : '';
  const reasoning = typeof payload.reasoning_content === 'string' ? payload.reasoning_content : '';
  const toolCalls = Array.isArray(payload.tool_calls) ? (payload.tool_calls as ChatTimelineItem['toolCalls']) : undefined;
  const toolCallId = typeof payload.tool_call_id === 'string' ? payload.tool_call_id : undefined;

  if (ev.role === 'user') {
    return {
      id: `ev-${ev.id}`,
      kind: 'user',
      role: 'user',
      content,
      createdAt: ev.created_at,
    };
  }
  if (ev.role === 'tool') {
    return {
      id: `ev-${ev.id}`,
      kind: 'tool',
      role: 'tool',
      content,
      toolCallId,
      createdAt: ev.created_at,
    };
  }
  return {
    id: `ev-${ev.id}`,
    kind: 'assistant',
    role: 'assistant',
    content,
    reasoning: reasoning || undefined,
    toolCalls,
    clarifications: extractClarificationQuestions(content),
    createdAt: ev.created_at,
  };
}

class TetherStore {
  theme = $state<ThemeMode>('mocha');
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
  activeThreadId = $state('');
  timeline = $state<ChatTimelineItem[]>([]);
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
  leases = $state<LeaseInfo[]>([]);
  crewStreams = $state<Record<string, { content: string; reasoning: string }>>({});
  crewActivity = $state<Record<string, TurnActivity>>({});

  // /btw Side-Chat
  btwHistory = $state<Array<{ id: string; question: string; answer: string; usage?: UsageMetrics; error?: string }>>([]);
  btwBusy = $state(false);
  btwUsage = $state<UsageMetrics | null>(null);

  // Workbench Data
  mounts = $state<MountsListResponse | null>(null);
  diffs = $state<DiffsResponse | null>(null);
  todos = $state<TodoItem[]>([]);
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
    }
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
      apiFetch<{ active_thread_id: string; threads: ConversationThread[] }>('/api/v1/threads').catch(() => null),
      apiFetch<MountsListResponse>('/api/v1/mounts').catch(() => null),
      apiFetch<{ crews: CrewSession[]; leases: LeaseInfo[] }>('/api/v1/crews?all=1').catch(() => null),
      apiFetch<{ todos: TodoItem[] }>('/api/v1/todos?all=1').catch(() => null),
      apiFetch<TokensResponse>('/api/v1/tokens').catch(() => null),
      apiFetch<{ content: string; mode: GovernanceMode }>('/api/v1/plan').catch(() => null),
      apiFetch<{ global?: Record<string, unknown> }>('/api/v1/settings').catch(() => null),
      apiFetch<DiffsResponse>('/api/v1/diffs').catch(() => null),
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
    }
    if (threadsRes) {
      this.threads = threadsRes.threads ?? [];
      if (threadsRes.active_thread_id) {
        this.activeThreadId = threadsRes.active_thread_id;
        await this.loadThreadEvents(this.activeThreadId);
      }
    }
    if (mountsRes) {
      this.mounts = mountsRes;
      this.mountsVersion++;
    }
    if (crewsRes) {
      this.crews = crewsRes.crews ?? [];
      this.leases = crewsRes.leases ?? [];
    }
    if (todosRes) this.todos = todosRes.todos ?? [];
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
  }

  async refreshCrews() {
    const res = await apiFetch<{ crews: CrewSession[]; leases: LeaseInfo[] }>('/api/v1/crews?all=1').catch(() => null);
    if (res) {
      this.crews = res.crews ?? [];
      this.leases = res.leases ?? [];
    }
  }

  async refreshMounts(q = '') {
    const qs = q ? `?q=${encodeURIComponent(q)}` : '';
    const res = await apiFetch<MountsListResponse>(`/api/v1/mounts${qs}`).catch(() => null);
    if (res) {
      this.mounts = res;
      this.mountsVersion++;
    }
  }

  async setFileMountMode(relPath: string, accessMode: AccessMode) {
    await apiFetch('/api/v1/mounts/mode', {
      method: 'PATCH',
      body: JSON.stringify({ path: relPath, access_mode: accessMode }),
    });
    await this.refreshMounts();
    this.notify(
      accessMode === 'ignored'
        ? `Unmounted ${relPath} from Tether project (invisible to AI)`
        : `Mounted ${relPath} as ${accessMode.toUpperCase()}`,
      'success'
    );
  }

  async refreshDiffs() {
    const res = await apiFetch<DiffsResponse>('/api/v1/diffs').catch(() => null);
    if (res) {
      this.diffs = res;
    }
  }

  async refreshTodos() {
    const res = await apiFetch<{ todos: TodoItem[] }>('/api/v1/todos?all=1').catch(() => null);
    if (res) this.todos = res.todos ?? [];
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
    const res = await apiFetch<{ active_thread_id: string; threads: ConversationThread[] }>('/api/v1/threads').catch(() => null);
    if (res) {
      this.threads = res.threads ?? [];
      if (res.active_thread_id) this.activeThreadId = res.active_thread_id;
    }
  }

  async loadThreadEvents(threadID: string, preserveLocal = false) {
    if (!threadID) return;
    const res = await apiFetch<{ thread: ConversationThread; events: ConversationEvent[] }>(
      `/api/v1/threads/${encodeURIComponent(threadID)}/events`
    ).catch(() => null);
    if (!res) return;
    // Ignore stale response if the user switched threads or a new turn started dispatching.
    if (threadID !== this.activeThreadId || (this.turnActive && !this.finishingTurn)) return;
    const items: ChatTimelineItem[] = [];
    for (const ev of res.events ?? []) {
      const parsed = parseEventToTimeline(ev);
      if (parsed) items.push(parsed);
    }
    if (!preserveLocal) {
      this.timeline = items;
      return;
    }
    // Same-thread post-turn reload: keep on-screen transcript if server returned nothing usable,
    // and preserve local-only notices/errors from this thread.
    if (items.length === 0 && this.timeline.length > 0) return;
    const persistedIds = new Set(items.map((m) => m.id));
    const localOnly = this.timeline.filter(
      (m) => !persistedIds.has(m.id) && (m.kind === 'notice' || m.kind === 'error' || m.kind === 'paused')
    );
    this.timeline = localOnly.length > 0 ? [...items, ...localOnly] : items;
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
      detail: `Waiting for ${this.project?.model || 'model'}…`,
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
      const d = safeJSON<{ workspace_id?: string; thread_id?: string; turn_id?: string; reply?: string }>(ev.data);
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
      this.turnActivity = {
        phase: d.phase,
        detail: d.detail,
        tool: d.tool,
        started_at: d.started_at,
        last_activity_at: d.last_activity_at || Date.now(),
        turn_id: d.turn_id,
        active_prompt: d.active_prompt,
      };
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
              hint: d?.hint || "Klik 'Lanjutkan' untuk melanjutkan atau beri arahan baru.",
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
        this.timeline = [
          ...this.timeline,
          {
            id: `notice-${noticeKind}-${++this.timelineSeq}`,
            kind: 'notice',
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
      const last = this.timeline[this.timeline.length - 1];
      if (!(last?.kind === 'condensation' && last.content === summaryText)) {
        this.timeline = [
          ...this.timeline,
          {
            id: `condense-${++this.timelineSeq}`,
            kind: 'condensation',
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
