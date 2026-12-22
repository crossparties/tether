# Design: SQLite-First State, Token-Lean Harness & Visual Process Observatory

> **Status**: **Accepted Design** (`§10` Decisions Locked; ready for Phase 1 implementation)
> **Scope**: `tether/internal/core/*`, `tether/internal/repomap/*`, `tether/internal/harness/*`, `tether/internal/mcp/*`, `tether/internal/hooks/*`, `tether/internal/snapshot/*`, `tether/internal/webui/*`, `tether/internal/tui/*`, and `tether/web/src/*`
> **Baseline Observed Code**: `github.com/crossparties/tether` (`AppVersion = "0.4.0"`, `SchemaVersion = 6`, `CacheSchemaVersion = 1`, Go `1.26.3`, `modernc.org/sqlite v1.56.0`, `CGO_ENABLED=0`)

---

## 1. Executive Summary & Forensic Evidence

Empiric forensics on live Tether databases and source inspection reveal why Tether simultaneously suffers from **high token burn**, **recurring read-only exploration loops**, **redundant disk scanning**, and **UI timeline spam**:

### Observed Production Telemetry
| Metric | Observed Evidence | Source |
| :--- | :--- | :--- |
| **Cumulative Prompt Burn** | `1,382` main LLM calls sent **`62,112,476` context tokens** (excl. tool JSON schemas), despite `cache_hit_ratio = 0.9846` | [`xavail/.tether/session.db`](../../xavail-monorepo/.tether/session.db) |
| **Tool Payload Dominance** | `tool` rows account for **`80.35%`** (`926,192 / 1,152,741` stored `token_est`) in `xavail` and **`82.03%`** (`413,274 / 503,783`) in `crossparties` | `conversation_events` |
| **Loop & Re-Read Waste** | `7` looping audits = **`80.3%`** of main tokens; `152` unique files read **`617`×** (`4.06×` avg; up to `18×` for `postgres.go`), whereas `45/47` healthy read-only turns finish in `1–15` steps | `xavail`, `crossparties` DBs |
| **Condensation Bloat** | Checkpoint `id=2306` = **`65,311 B` (`13,955` tok)**: duplicates summary (`5,995 B` + `6,027 B`) and retains `43,052 B` raw tool outputs across `keepTail=12` | [`condenser.go:194-251`](../internal/harness/condenser.go#L194-L251) |
| **RepoMap JSON Blob Cost** | `crossparties/.tether/cache.db` stores **`3,641` files / `4.68 MB` `tags_json`** loaded in full + `WalkDir` + Go graph rebuild on every `@file` prompt (`BuildDelta`) | [`repomap.go:153-294`](../internal/repomap/repomap.go#L153-L294) |
| **Key & Path Mismatches** | `kb_documents` stores **absolute** paths while `repomap_tags` & `mounted_files` store **relative** POSIX paths; `sessions` vs `conversation_threads` drift on `mode` and `git_branch` | [`engine.go:1232,1443`](../internal/core/engine.go#L1232) |
| **UI Spam & Blind Spots** | `visibility` (`visible`/`process`/`internal`) lives inside `payload_json`, not SQL columns; `GET /threads/{id}/events` pulls 80 un-filtered rows; `UsageTab` & `waterfall` rely on RAM only | [`runner.go:738-824`](../internal/harness/runner.go#L738-L824), [`api_chat.go:146`](../internal/webui/api_chat.go#L146) |

---

## 2. Goals, Non-Goals & Engineering Invariants

### Goals
1. **Separate Data by Lifecycle & UI Visibility**: Split high-frequency machine telemetry into `.tether/telemetry.db` (`auto-pruned`, isolated WAL), keep `.tether/session.db` lean for user/LLM thread state, promote `visibility`/`turn_id`/`tool_name` to indexed SQL columns, and upgrade `.tether/cache.db` to a normalized code/docs index.
2. **Cut Token Burn by Eliminating Blind Scans & Re-Reads**: Expose SQLite-backed `code_lookup` / `file_outline` tools, bound `grep` & `read_file` outputs, persist inspected SHA-256 ranges across mid-turn condensation and `continue` restarts, and preserve left-to-right KV-cache prefixes across `WarmCache` and synthesis.
3. **Eliminate Multi-Subsystem Filesystem Re-Walks**: Replace 4 separate `WalkDir` scans (`repomap`, `kb_documents`, `context.Indexer`, `cachedMountWalk`) with a single SQLite-cached `workspace_files` index checked incrementally by `mtime_ns` and enforced through 5-point `.tetherignore`.
4. **Make Processing Visually Observable Without Chat Spam**: Clean default chat timeline via `WHERE visibility = 'visible'` SQL index, plus a persistent **Usage & Process Observatory** in WebUI and compact telemetry bar in TUI.

### Non-Goals & Constraints (`CGO_ENABLED=0`)
- No C/CGO bindings (zero CGO Tree-Sitter, no external vector DB, no background daemon sidecars).
- Zero raw API secrets in any workspace SQLite database (`credentials.json` `0600` remains sole secret store).
- Non-destructive forward migrations on existing `session.db` (`v6 → v7`) and `cache.db` (`v1 → v2`).
- Never inject dynamic SQLite telemetry or volatile turn counters into `messages[0]` (`Tier 0–3`).

---

## 3. Code-vs-Target Gap Audit Matrix

| Area | Target Architecture Behavior | Observed Code State (`v0.4.0`) | Evidence | Risk / Waste |
| :--- | :--- | :--- | :--- | :--- |
| **Chat vs Process Filtering** | SQL column `visibility` + partial index `WHERE visibility = 'visible'` | `visibility` stored only inside `payload_json`; page 1 returns 80 tool rows | [`runner.go:738-810`](../internal/harness/runner.go#L738-L810), [`api_chat.go:146`](../internal/webui/api_chat.go#L146) | Empty `Clean` UI on long turns; UI lag & 4 MB WAL bloat |
| **Canonical File Key** | Shared relative POSIX `rel_path` across `mounted_files`, `kb_documents`, `repo_*`, `snapshots` | `kb_documents` stores abs path; others store relative slash path | [`engine.go:1475`](../internal/core/engine.go#L1475), [`repomap.go:336`](../internal/repomap/repomap.go#L336) | Impossible to `JOIN`; `ReconcileKB` normalizes all rows every search |
| **Thread / Session Scope** | Explicit `session_id` FK on `conversation_threads`; synchronized `mode` & `git_branch` | `sessions` & `conversation_threads` drift (`plan` vs `code`, `feat/...` vs `main`) | [`engine.go:789,1237`](../internal/core/engine.go#L789) | Wrong mode/branch metadata on threads & orphans on multi-thread |
| **Code Intelligence** | Normalized `repo_files`, `repo_symbols`, `repo_refs`, `repo_symbols_fts` + lookup tools | `repomap_tags` stores `4.68 MB` JSON blobs; unmarshals all + `WalkDir` per `@file` | [`repomap.go:269-409`](../internal/repomap/repomap.go#L269-L409) | Slow `@file` delta, test mocks win `rankFiles`, LLM spam-reads |
| **Guard & Inspected State** | Persistent `thread_inspected_files` & `turn_runtime_state` in `telemetry.db` | RAM-only in `Runner` & `turnGuard`; wiped on `guard.Reset()` & restart | [`runner.go:208-271,1325`](../internal/harness/runner.go#L208-L271) | `4.06×` file re-reads, lost loop counters on `continue`/restart |
| **Token Telemetry** | Persistent `token_usage_ledger` per `(thread, turn, step, key_id, tool)` | RAM-only `UsageTracker`; `api_keys_meta` only stores 3 global averages | [`metrics.go:30-92`](../internal/harness/metrics.go#L30-L92), [`engine.go:536`](../internal/core/engine.go#L536) | Zero persistent cost/tool attribution; waterfall lost on refresh |
| **Crew Leases & Snapshots** | Relational `crew_leases(rel_path PK)` & `turn_snapshots(turn_id, rel_path PK)` | `lease_files_json` string & per-turn JSON files on disk re-diffed each UI load | [`engine.go:513`](../internal/core/engine.go#L513), [`api_chat.go:569-639`](../internal/webui/api_chat.go#L569-L639) | No atomic SQL lock; CPU-heavy diff re-computation on tab switch |
| **KV-Cache Consistency** | Identical `tools` prefix across `WarmCache` & synthesis (`tool_choice: "none"` where supported) | `WarmCache` sends `tools=nil` + `history[0..1]`; synthesis drops `tools=nil` | [`runner.go:1269,2196`](../internal/harness/runner.go#L1269) | Cold/mismatched cache warmups & prefix invalidation on final step |
| **Context Write Path** | Single write log (`conversation_events`); `session_context` retired/hook-only | `Runner` + `PostToolUse` write `1,895` duplicate rows never read by `Runner` | [`runner.go:1186`](../internal/harness/runner.go#L1186), [`handler.go:766`](../internal/hooks/handler.go#L766) | Unnecessary WAL writes on every LLM step |

---

## 4. Target 3-Database Architecture & Relational Key Map

```mermaid
flowchart LR
    subgraph SDB["session.db (Authoritative & Compact)"]
        S["sessions (id PK)"]
        CT["conversation_threads (id PK, session_id FK, pinned_key_id FK)"]
        CE["conversation_events (id PK, thread_id FK, turn_id, seq, visibility, role, tool_name, target_path)"]
        CS["crew_sessions (id PK, parent_thread_id FK)"]
        CL["crew_leases (rel_path PK, crew_id FK)"]
        DEC["decisions + learned_patterns + todos + FTS5"]
        MNT["mounted_files (rel_path PK) + mount_ignore_rules + approval_grants"]
        AK["api_keys_meta (key_id PK)"]
    end

    subgraph TDB["telemetry.db (High-Write Disposable Logs)"]
        TUL["token_usage_ledger (thread_id, turn_id, step, key_id, usage_id)"]
        STT["step_tool_traces (thread_id, turn_id, step, tool_name, rel_path, output_tokens_est)"]
        TIF["thread_inspected_files (thread_id + rel_path + start_line + end_line PK, sha256)"]
        TRS["turn_runtime_state (thread_id + crew_id PK, stuck_sig, readonly_steps, notices)"]
        TSN["turn_snapshots (turn_id + rel_path PK, pre_hash, post_hash, diff_stats)"]
    end

    subgraph CDB["cache.db (Disposable Workspace Index)"]
        CM["cache_meta (key PK)"]
        WF["workspace_files (rel_path PK, mtime_ns, size_bytes) + FTS"]
        RF["repo_files (rel_path PK, sha256, is_test, symbol_count)"]
        RS["repo_symbols (id PK, rel_path FK, name, kind, start_line, end_line) + FTS5"]
        RR["repo_refs (src_file + dst_symbol PK)"]
        KB["kb_documents (rel_path + chunk_index UNIQUE) + kb_fts"]
    end

    Runner["Runner & TurnGuard"] -->|"append visible/process events"| CE
    Runner -->|"record tokens, dedup & runtime state"| TDB
    Tools["MCP Tools (code_lookup, kb_search, read_file)"] -->|"read-only O(log N)"| CDB
    Tools -->|"dedup check by sha256"| TIF
    WebUI["WebUI & TUI Observatory"] -->|"Clean chat: visibility=visible"| CE
    WebUI -->|"Telemetry & Radar tabs"| TDB
    WebUI -->|"Code & KB Observatory"| CDB
```

### Key Hierarchy & Canonical Join Standards
1. **Single Canonical Path Key (`rel_path`)**: POSIX relative slash path (`path.Clean`, no leading `./`, no workspace prefix), validated by `mount.ResolveWithinWorkspace` + `evalSymlinksWithAncestor`. Every table touching files (`mounted_files`, `crew_leases`, `turn_snapshots`, `thread_inspected_files`, `workspace_files`, `repo_files`, `repo_symbols`, `kb_documents`, `conversation_events.target_path`) shares identical `rel_path` formatting.
2. **Integrity Key (`content_sha256` + `mtime_ns` + `size_bytes`)**: Drives O(1) skip for AST parsing, KB re-indexing, snapshot conflict detection, and `read_file` deduplication.
3. **Execution Hierarchy Keys (`session_id → thread_id → crew_id → turn_id → step → seq`)**: Guarantees concurrent Main/Crew isolation and deterministic replay.

---

## 5. Exact SQLite Schemas & Migration DDL

### 5.1 `.tether/session.db` (`SchemaVersion = 7`)

Additive, non-destructive migration inside `BEGIN IMMEDIATE` (checking `PRAGMA table_info` before `ALTER TABLE` and backfilling safely):

```sql
-- 1. Link conversation_threads to sessions & enforce active branch lookup index
ALTER TABLE conversation_threads ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_sessions_branch_active
    ON sessions(status, git_branch, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_conv_threads_session
    ON conversation_threads(session_id, updated_at DESC);

-- 2. Promote visibility, channel, turn_id, tool_name, target_path from payload_json to indexed SQL columns
ALTER TABLE conversation_events ADD COLUMN visibility TEXT NOT NULL DEFAULT 'process';
ALTER TABLE conversation_events ADD COLUMN channel TEXT NOT NULL DEFAULT 'background';
ALTER TABLE conversation_events ADD COLUMN turn_id TEXT NOT NULL DEFAULT '';
ALTER TABLE conversation_events ADD COLUMN tool_name TEXT NOT NULL DEFAULT '';
ALTER TABLE conversation_events ADD COLUMN target_path TEXT NOT NULL DEFAULT '';

-- Clean UI pagination index: Chat Clean mode touches ONLY visible conversation rows
CREATE INDEX IF NOT EXISTS idx_conv_events_ui_visible
    ON conversation_events(thread_id, crew_id, seq DESC)
    WHERE visibility = 'visible';

-- Instant LoadThread checkpoint seek: O(1) instead of scanning backwards past thousands of tool rows
CREATE INDEX IF NOT EXISTS idx_conv_events_condensation
    ON conversation_events(thread_id, crew_id, seq DESC)
    WHERE role = 'condensation';

-- Per-turn step drilldown for UI lazy-expansion (Compact / Detailed)
CREATE INDEX IF NOT EXISTS idx_conv_events_turn
    ON conversation_events(thread_id, turn_id, seq);

-- 3. Atomic relational file ownership locks for Crew sessions (replaces lease_files_json parsing)
CREATE TABLE IF NOT EXISTS crew_leases (
    rel_path TEXT PRIMARY KEY,
    crew_id TEXT NOT NULL REFERENCES crew_sessions(id) ON DELETE CASCADE,
    parent_thread_id TEXT NOT NULL DEFAULT '',
    expires_at DATETIME,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_crew_leases_crew ON crew_leases(crew_id);

-- 4. Topical retrieval indexes for cross-session memory (decisions & learned_patterns)
ALTER TABLE decisions ADD COLUMN thread_id TEXT NOT NULL DEFAULT '';
ALTER TABLE decisions ADD COLUMN tags TEXT NOT NULL DEFAULT '';
ALTER TABLE learned_patterns ADD COLUMN rel_path TEXT NOT NULL DEFAULT '';
ALTER TABLE learned_patterns ADD COLUMN confidence INTEGER NOT NULL DEFAULT 1;

CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
    kind,       -- 'decision' | 'pattern'
    ref_id UNINDEXED,
    scope,      -- git_branch or rel_path
    title,
    body,
    tokenize='porter unicode61'
);
```

**Backfill rules during `v6 → v7` migration**:
- Set `conversation_events.visibility = 'visible'`, `channel = 'chat'` where `role = 'user'` OR (`role = 'assistant'` AND `json_extract(payload_json, '$.visibility') = 'visible'`, falling back to checking non-empty `content` without silent tool-only step).
- Backfill `crew_leases` from active rows in `crew_sessions.lease_files_json` (`ON CONFLICT DO NOTHING`).
- Synchronize `SetMode` to update both `sessions.mode` and active `conversation_threads.mode`.
- Retire `Runner` writes to `session_context`; keep `session_context` read/write only for explicit `tether hook` IDE invocations (or migrate `hooks` to read `conversation_events` where `visibility = 'visible'`).

---

### 5.2 `.tether/telemetry.db` (`TelemetrySchemaVersion = 1` — New Isolated DB)

Opened via dedicated `telemetryWriteDB` (`SetMaxOpenConns(1)`, WAL, `busy_timeout=5000`, `mmap_size=33554432`) and `telemetryReadDB` (`mode=ro&_query_only=on`). Auto-added to `.gitignore` as `.tether/telemetry.db*`.

```sql
CREATE TABLE IF NOT EXISTS token_usage_ledger (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_id TEXT NOT NULL,
    crew_id TEXT NOT NULL DEFAULT '',
    turn_id TEXT NOT NULL,
    step INTEGER NOT NULL DEFAULT 0,
    usage_id TEXT NOT NULL DEFAULT 'main', -- main | condenser | btw | crew:<id>
    key_id TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    prompt_tokens INTEGER NOT NULL DEFAULT 0,
    cached_tokens INTEGER NOT NULL DEFAULT 0,
    miss_tokens INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    ttft_ms INTEGER NOT NULL DEFAULT 0,
    context_window INTEGER NOT NULL DEFAULT 128000,
    anatomy_json TEXT NOT NULL DEFAULT '{}', -- {"sys":..,"repomap":..,"tools":..,"chat":..,"tool_out":..,"condense":..}
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_thread ON token_usage_ledger(thread_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_turn ON token_usage_ledger(thread_id, turn_id, step);
CREATE INDEX IF NOT EXISTS idx_usage_ledger_key ON token_usage_ledger(key_id, created_at DESC);

CREATE TABLE IF NOT EXISTS step_tool_traces (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    thread_id TEXT NOT NULL,
    crew_id TEXT NOT NULL DEFAULT '',
    turn_id TEXT NOT NULL,
    step INTEGER NOT NULL,
    event_seq INTEGER NOT NULL DEFAULT 0,
    tool_name TEXT NOT NULL,
    rel_path TEXT NOT NULL DEFAULT '',
    start_line INTEGER NOT NULL DEFAULT 0,
    end_line INTEGER NOT NULL DEFAULT 0,
    args_hash TEXT NOT NULL DEFAULT '',
    output_bytes INTEGER NOT NULL DEFAULT 0,
    output_tokens_est INTEGER NOT NULL DEFAULT 0,
    saved_tokens_est INTEGER NOT NULL DEFAULT 0,
    was_dedup_skip INTEGER NOT NULL DEFAULT 0,
    is_error INTEGER NOT NULL DEFAULT 0,
    is_readonly INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_step_traces_turn ON step_tool_traces(thread_id, turn_id, step);
CREATE INDEX IF NOT EXISTS idx_step_traces_tool ON step_tool_traces(thread_id, tool_name, rel_path);

CREATE TABLE IF NOT EXISTS thread_inspected_files (
    thread_id TEXT NOT NULL,
    rel_path TEXT NOT NULL,
    start_line INTEGER NOT NULL DEFAULT 0, -- 0 = full/bounded read
    end_line INTEGER NOT NULL DEFAULT 0,
    content_sha256 TEXT NOT NULL,
    last_turn_id TEXT NOT NULL DEFAULT '',
    last_step INTEGER NOT NULL DEFAULT 0,
    last_condense_epoch INTEGER NOT NULL DEFAULT 0,
    inspect_count INTEGER NOT NULL DEFAULT 1,
    summary_note TEXT NOT NULL DEFAULT '',
    invalidated INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (thread_id, rel_path, start_line, end_line)
);
CREATE INDEX IF NOT EXISTS idx_inspected_active
    ON thread_inspected_files(thread_id, invalidated, rel_path);

CREATE TABLE IF NOT EXISTS turn_runtime_state (
    thread_id TEXT NOT NULL,
    crew_id TEXT NOT NULL DEFAULT '',
    condense_epoch INTEGER NOT NULL DEFAULT 0,
    last_prompt_mode TEXT NOT NULL DEFAULT '',
    last_todo_digest TEXT NOT NULL DEFAULT '',
    pending_notices_json TEXT NOT NULL DEFAULT '[]',
    stuck_streak_sig TEXT NOT NULL DEFAULT '',
    stuck_streak_count INTEGER NOT NULL DEFAULT 0,
    readonly_steps INTEGER NOT NULL DEFAULT 0,
    warm_cache_last_at TEXT NOT NULL DEFAULT '',
    warm_cache_pings INTEGER NOT NULL DEFAULT 0,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (thread_id, crew_id)
);

CREATE TABLE IF NOT EXISTS turn_snapshots (
    turn_id TEXT NOT NULL,
    thread_id TEXT NOT NULL DEFAULT '',
    crew_id TEXT NOT NULL DEFAULT '',
    rel_path TEXT NOT NULL,
    state TEXT NOT NULL, -- modified | created | deleted
    pre_hash TEXT NOT NULL DEFAULT '',
    post_hash TEXT NOT NULL DEFAULT '',
    lines_added INTEGER NOT NULL DEFAULT 0,
    lines_removed INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (turn_id, rel_path)
);
CREATE INDEX IF NOT EXISTS idx_turn_snapshots_thread ON turn_snapshots(thread_id, created_at DESC);
```

---

### 5.3 `.tether/cache.db` (`CacheSchemaVersion = 2` — Normalized Index)

100% disposable and rebuildable; eliminates 4.68 MB JSON blob unmarshals and 4× `WalkDir` scans:

```sql
CREATE TABLE IF NOT EXISTS cache_meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

-- Unified file inventory for @autocomplete, FilesTab, toolGlob, RepoMap, & KB sync
CREATE TABLE IF NOT EXISTS workspace_files (
    rel_path TEXT PRIMARY KEY,
    ext TEXT NOT NULL DEFAULT '',
    lang TEXT NOT NULL DEFAULT '',
    size_bytes INTEGER NOT NULL DEFAULT 0,
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    content_sha256 TEXT NOT NULL DEFAULT '',
    is_test INTEGER NOT NULL DEFAULT 0,
    is_entrypoint INTEGER NOT NULL DEFAULT 0,
    is_doc INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_ws_files_ext ON workspace_files(ext, rel_path);

CREATE TABLE IF NOT EXISTS repo_files (
    rel_path TEXT PRIMARY KEY,
    lang TEXT NOT NULL DEFAULT '',
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    size_bytes INTEGER NOT NULL DEFAULT 0,
    content_sha256 TEXT NOT NULL DEFAULT '',
    is_test INTEGER NOT NULL DEFAULT 0,
    is_entrypoint INTEGER NOT NULL DEFAULT 0,
    symbol_count INTEGER NOT NULL DEFAULT 0,
    in_degree INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_repo_files_rank
    ON repo_files(is_test ASC, is_entrypoint DESC, in_degree DESC, symbol_count DESC);

CREATE TABLE IF NOT EXISTS repo_symbols (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rel_path TEXT NOT NULL REFERENCES repo_files(rel_path) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL, -- func | method | type | struct | interface | class | component
    signature TEXT NOT NULL DEFAULT '',
    start_line INTEGER NOT NULL DEFAULT 0,
    end_line INTEGER NOT NULL DEFAULT 0,
    exported INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_repo_symbols_name ON repo_symbols(name, rel_path);
CREATE INDEX IF NOT EXISTS idx_repo_symbols_file ON repo_symbols(rel_path, start_line);

CREATE VIRTUAL TABLE IF NOT EXISTS repo_symbols_fts USING fts5(
    name,
    signature,
    rel_path,
    content='repo_symbols',
    content_rowid='id',
    tokenize='unicode61 tokenchars _'
);

CREATE TABLE IF NOT EXISTS repo_refs (
    src_file TEXT NOT NULL REFERENCES repo_files(rel_path) ON DELETE CASCADE,
    dst_symbol TEXT NOT NULL,
    PRIMARY KEY (src_file, dst_symbol)
);
CREATE INDEX IF NOT EXISTS idx_repo_refs_dst ON repo_refs(dst_symbol, src_file);

-- Normalize kb_documents.file_path -> canonical rel_path (with migration cleanup of abs paths)
-- Keeps kb_documents(file_path, chunk_index) & kb_fts schema compatible while storing canonical rel_path
```

*(Migration `v1 → v2` drops/replaces `repomap_tags` after refreshing into `repo_*`, normalizes existing `kb_documents.file_path` via `filepath.Rel` once, and stores `rules_hash` in `cache_meta` so `SearchKB` only runs `ReconcileKB` when `.tether/ignore` or `mounted_files` actually changes.)*

---

## 6. AI-Engineer Harness & Token Optimization Design

```mermaid
sequenceDiagram
    participant Model as LLM Provider
    participant Harness as Tether Harness (Runner + TurnGuard)
    participant TeleDB as telemetry.db
    participant CacheDB as cache.db

    Harness->>CacheDB: BuildBaseline / BuildDelta via SQL JOIN (is_test=0 priority)
    Harness->>Model: Frozen tools + Tier 0-3 head + append-only msgs (+ tail delta)
    Model-->>Harness: tool_call: code_lookup("EmailRepository")
    Harness->>CacheDB: FTS5 + repo_symbols + AuthorizePath (<1ms)
    CacheDB-->>Harness: PostgresEmailRepository @ postgres.go:24-188 (~120 tok)
    Model-->>Harness: tool_call: read_file(postgres.go, 24..95)
    Harness->>TeleDB: Check thread_inspected_files (sha256 + range + epoch)
    alt Hash unchanged & still visible in current history window
        TeleDB-->>Harness: Cache Hit -> Return 40-token pointer stub (save 8k tok)
    else Fresh or edited or post-condense needed
        Harness->>TeleDB: Record trace + sha256 + token cost
    end
```

### Concrete Mechanics
1. **Strict KV-Cache Stability (`tools → messages[0] → ... → messages[N]`)**:
   - **Never mutate `messages[0]`** with `telemetry.db` or `cache.db` dynamic query outputs.
   - **Fix `WarmCache`** ([`runner.go:2196`](../internal/harness/runner.go#L2196)): pass `r.frozenTools` alongside `messages[0..min(len,4)]` (capped at stable prefix) instead of `tools = nil` on `r.history[0..1]`, keeping the real tool+system prefix hot on deep multi-step loops.
   - **Fix `synthesizeReadOnlyFinal`** ([`runner.go:1269`](../internal/harness/runner.go#L1269)): keep `tools = r.frozenTools` identical and constrain tool calls via `"tool_choice": "none"` for providers supporting it (OpenAI/DeepSeek compatible); only omit `tools` as a fallback if a provider returns `400` on `tool_choice`.
   - **Zero-Per-Turn Scan in `hasUserRuleAlwaysUseMCP`**: replace the 40-row Go loop ([`mcp_sync.go:258-280`](../internal/harness/mcp_sync.go#L258-L280)) with a cached flag or targeted SQL `EXISTS` query updated on `AddDecision`/`AddPattern`.

2. **New SQLite-Backed Core Read-Only Tools** (in [`internal/mcp/server.go`](../internal/mcp/server.go), compact schemas):
   - **`code_lookup(query, rel_path?, kind?, limit=20)`**: queries `repo_symbols_fts` + `repo_refs` in `cache.db`, filters through `mountEngine.AuthorizePath`, and returns `rel_path:start_line-end_line [kind] signature`. Replaces blind `grep`/`glob`/`read_file` discovery sequences.
   - **`file_outline(path)`**: returns all extracted symbol definitions + line spans for one file (`~80–250` tokens vs `~8,000` tokens for a full `32 KB` `read_file`).
   - *(Note: Expose compact schemas in `ListTools()`; mark both static read-only in [`toolpolicy.go`](../internal/harness/toolpolicy.go) so read-only Crew & `/btw` can use them cleanly.)*

3. **Bounded Native Tool Outputs**:
   - **`toolGrep`**: clip individual matched lines at `240` runes, enforce a `10 KB` total byte cap alongside `maxLines = 100`, and deduplicate repeated hits on minified files.
   - **`toolReadFile`**: when called *without* `start_line`/`end_line` on files `> 12 KB`, return the first `12 KB` (~`3k` tokens) plus an auto-appended **SQLite Symbol Outline** for remaining lines from `cache.db` so the model requests exact ranges (`start_line..end_line`) up to `32 KB`.

4. **Cross-Condensation Anti-Re-Read & `TurnGuard` Hardening**:
   - Persist `thread_inspected_files` (`rel_path`, `start_line`, `end_line`, `content_sha256`, `last_condense_epoch`) in `telemetry.db`.
   - Separate loop detection from inspection memory: when `maybeCondenseMidTurn` runs, increment `condense_epoch` in `turn_runtime_state` instead of blindly wiping `seenReadOutputs`; only invalidate entries for files explicitly evicted AND modified (`post_hash != content_sha256` or explicit `invalidate`).
   - For unchanged files still summarized in the latest checkpoint or active window, `ExecuteWithDedup` returns a concise pointer stub (~40 tokens) with key symbol references instead of re-sending `32 KB`.
   - Expand [`inspectTargetPath`](../internal/harness/turn_guard.go#L355-L369) to extract `relative_path` / `path` from `mcp_serena__*`, `code_lookup`, and `file_outline`; normalize benign redirections (`2>/dev/null`) safely in [`isInspectionShellCommand`](../internal/harness/stuck.go#L257-L303) so read-only bash greps cannot bypass `seenReadOutputs` or `readOnlySteps`.

5. **Lean `EpisodicCondenser` & RepoMap Ranking**:
   - Fix [`rankFiles`](../internal/repomap/repomap.go#L495-L544): exclude or heavily penalize `is_test = 1` in SQL (`ORDER BY is_test ASC`), compute `in_degree` excluding ubiquitous test helper noise, so Tier 3 `1,024` tokens highlight real production architecture.
   - Enrich [`buildDeterministicCondenseSummary`](../internal/harness/condenser.go#L445-L506) from `turn_snapshots` + `todos` + `thread_inspected_files` + last non-empty errors in SQLite — running deterministic compaction in `<5 ms` with **0 LLM calls** by default (optional LLM summarize only when prose conversation ratio is high and no active tool loop).
   - Remove duplicate `summary` field bloat in `condensationCheckpointPayload` (`Messages[1]` already contains the summary text on reload) and replace raw `tool` messages `> 2 KB` inside `tailSpan` checkpoints with a compact `[tool summary; full log seq=#N]` stub unless inside the most recent 2 turns.
   - Delete dead [`compactMessagesWithLimits`](../internal/harness/runner.go#L2366-L2419) and unused `Runner` test-only helpers after test migration.

6. **`/btw` Ephemeral Side-Chat Integration & Isolation**:
   - **Strict Isolation**: `RunSideChat` records token usage (`usage_id = "btw"`) and tool traces strictly in `telemetry.db`; it **never** mutates `session.db` (`conversation_events`, `session_context`), `r.history`, or Main's `thread_inspected_files` / `turn_runtime_state`.
   - **Read-Only Code Intelligence**: `code_lookup` and `file_outline` are static read-only tools automatically exposed in `btwReadOnlyTools`; `looksLikeCodeInspectionQuery` expands to cover Indonesian inspection phrasing (`cek`, `cari`, `fungsi`, `baris`, `kode`, `dimana`, `alur`).
   - **Promote & Pin Bridges**: `PromoteBtwToMain` writes promoted Q&A with explicit SQL `visibility = 'visible'`, `channel = 'chat'`; `PinBtwAsDecision` indexes into `memory_fts` and persists its tail notice into `turn_runtime_state.pending_notices_json`.
   - **Final-Step Contract Preserved**: `/btw`'s final step (`step == maxBtwSteps-1`) keeps `tools = nil` as verified by `TestRunSideChatSynthesizesOnFinalStepAndIncludesLiveActivity`.

---

## 7. Visual Process Observatory (WebUI Svelte 5 & Terminal TUI)

### 7.1 Zero-Spam Chat Timeline (`Clean` | `Compact` | `Detailed`)
- **Backend (`GET /api/v1/threads/{id}/events`)**:
  - Support optional `?visibility=visible|all` (and `?turn_id=...` for lazy step expansion).
  - In WebUI **`Clean`** mode, request `?visibility=visible` — queries `idx_conv_events_ui_visible`, returning up to 80 real human/assistant conversation turns (never crowded out by 80 tool calls).
  - In **`Compact`** mode (default), fetch grouped turn headers or bounded recent slice + load tool payloads lazily when user clicks `<details class="tool-group">`.
  - `telemetry.db` records (`token_usage_ledger`, `step_tool_traces`, `thread_inspected_files`) **never** enter `conversation_events` or the main chat SSE timeline.

### 7.2 Upgraded Permanent Drawer Tab: `Telemetry` (`UsageTab` → `Process & Usage Observatory`)
Promote `'usage'` out of hidden dynamic tabs in [`WorkbenchDrawer.svelte`](../web/src/components/WorkbenchDrawer.svelte#L11-L28) into a permanent drawer tab (`Process` / `Usage`), backed by `readDB` + `telemetryReadDB` + `cache.db`:

1. **Context Anatomy Stacked Bar** (`GET /api/v1/telemetry/summary?thread_id=...`):
   - Visual segmented bar showing exact estimated token share in active context: `System+RepoMap | Tool Schemas | User/Assistant | Raw Tool Outputs | Condensation`.
2. **Loop & Budget Radar (Live via SSE `turn.activity` + `telemetry.db`)**:
   - Step counter, `readOnlySteps / readCap`, duplicate skip savings badge (*"Saved 48.2k tok via dedup"*), and **"Hot Files"** table (`rel_path`, read count, total output tokens) — making repeat reads like `18× postgres.go` immediately visible!
3. **Persistent Cache Waterfall & Tool Cost Table**:
   - Queries `token_usage_ledger` & `step_tool_traces` (up to last 50 turns/calls, **persisted across reloads/restarts**, replacing browser-RAM `waterfall.slice(-23)`).
4. **Database & Knowledge Observatory Panel**:
   - **`.tether/cache.db`**: Indexed files (`workspace_files`), symbols (`repo_symbols`), top 10 Tier-3 ranked files (so user sees if tests dominate), KB chunks, and one-click **`Reindex Workspace`**.
   - **`.tether/session.db` & `telemetry.db`**: Row counts, DB + `-wal` file sizes on disk, active `decisions` / `learned_patterns` badges, and **`Prune Old Telemetry`** button (`>N days`).

### 7.3 Terminal TUI Parity ([`internal/tui`](../internal/tui/view.go) & [`commands.go`](../internal/harness/commands.go))
- **Compact Status Pill**: Extend Zone C / Zone A live row during turns to show `Step 4 · 38k/128k (30%) · 96% hit · ro 4/15` using existing `UsageTracker` + `turn_runtime_state`.
- **Slash Commands**: Add `/usage` (renders Context Anatomy + Top Costly Tools + Cache Hit table inside existing borderless `views.RenderInspector`) and `/inspect db` (shows `session.db` / `telemetry.db` / `cache.db` sizes, RepoMap top files, and KB counts). Keep synced with WebUI command palette.

---

## 8. Architectural Trade-Off Decisions

| Decision | Chosen Option | Rejected Alternative | Rationale & Blast Radius |
| :--- | :--- | :--- | :--- |
| **Telemetry & Trace Storage** | **3-DB Split** (`session.db` + `telemetry.db` + `cache.db`) **+ SQL `visibility` column** | Single DB for everything, OR putting raw `tool` steps into a separate DB from `conversation_events` | Keeping `visible`+`process` messages in `session.db` preserves single monotonic `seq` for LLM `LoadThread`; moving high-write trace/ledger/guard state to `telemetry.db` eliminates WAL bloat/lock contention and lets UI reset/prune telemetry safely. |
| **Code Intelligence Engine** | **Pure-Go AST/scanner -> Normalized SQLite FTS5 (`cache.db` v2)** | CGO Tree-Sitter bindings, OR keeping `repomap_tags` JSON blobs | Preserves `CGO_ENABLED=0` single static binary while fixing `4.68 MB` JSON decode latency and enabling sub-millisecond `code_lookup` queries. |
| **Read-Only Final Synthesis Cache Preservation** | Keep identical `tools` + `tool_choice: "none"` with `tools=nil` fallback on provider `400` | Unconditional `tools=nil` | Preserves left-to-right KV prefix where supported (`OpenAI`/`DeepSeek`) while degrading gracefully on incompatible relays. |
| **Condensation Cost vs Fidelity** | DB-backed deterministic 5-slot summary by default; optional LLM condense for prose-heavy spans | Always call LLM condenser (`tools=nil`) on every threshold | Saves `~101k` stored condenser tokens + removes 16–25 extra network round-trips per long session with near-zero latency (`<5 ms`). |

---

## 9. Failure-Mode & Boundary Checklist (`system-analyst`)

1. **Partial Failure / Interrupt (`Ctrl+C`, Network Drop, `429`)**:
   - `token_usage_ledger` and `step_tool_traces` commit **per completed API call/step** via single-writer `telemetryWriteDB` (`SetMaxOpenConns(1)`); an aborted turn retains exact cost telemetry and partial `conversation_events` (`commitPartialTurnHistory`) without corrupting thread replay.
   - If `telemetry.db` write fails (disk full / transient busy), log warning non-fatally and fall back to in-memory `UsageTracker` — telemetry must never abort a coding turn.
2. **Headless / Non-Interactive (`tether mcp`, `tether hook`, SSH)**:
   - `telemetry.db` opens lazily on `Runner` / `WebUI` turns; `tether hook` avoids `telemetryWriteDB` writes altogether, preserves `<70ms` fast-path using `readDB` only (`PRAGMA user_version` fast-path), and never opens a browser.
3. **Privilege & Trust Boundary (5-Point `.tetherignore`)**:
   - **Critical Invariant**: Both `cache.db` (`workspace_files`, `repo_symbols`, `kb_documents`) AND `telemetry.db` (`step_tool_traces`, `turn_snapshots`) store paths indexed at an earlier time. **Every read API and MCP tool (`code_lookup`, `file_outline`, `kb_search`, WebUI telemetry/diffs) MUST re-check `mountEngine.AuthorizePath(relPath, mount.OpRead, mode)`** before emitting any path or snippet, and `ReconcileKB`/cache purge must clear newly ignored entries when `.tether/ignore` tightens.
4. **Concurrency & Locking (`writeDB` vs `telemetryWriteDB` vs `cacheDB`)**:
   - Each SQLite file has its own serialized writer (`SetMaxOpenConns(1)`) + `busy_timeout=5000` + WAL. Telemetry writes NEVER contend on `session.db`'s writer lock.
   - `crew_leases` row insertion/conflict runs in one `BEGIN IMMEDIATE` transaction and auto-cleans orphaned expired leases cleanly on abort/close/panic (`abortCrew` / TTL check).
5. **Migration & Backward Compatibility**:
   - `SchemaVersion 6 → 7` (`session.db`) and `CacheSchemaVersion 1 → 2` (`cache.db`) check `PRAGMA table_info` + `missingTables()`, keep existing `payload_json` valid for older readers if needed, backfill `visibility`/`rel_path` cleanly without `DROP TABLE` on user data (`decisions`, `todos`, `sessions`, `conversation_threads`).

---

## 10. Locked Design Decisions

1. **`telemetry.db` Retention & Telemetry Mode (`Accepted`)**: Dual-cap auto-prune **`14 days` OR `10,000` trace rows per thread** (whichever is hit first), running lazily during idle/startup (never inside `tether hook`). Global Settings exposes `telemetry_mode: full | minimal | off` (default `full`).
2. **`toolReadFile` Un-Ranged Threshold (`Accepted`)**: Return files `<= 16 KB` in full (1 round-trip); when invoked without `start_line`/`end_line` on files `> 16 KB`, return the first **`12 KB`** (`~3k` tokens) plus an auto-appended **Symbol Outline** from `cache.db`. Explicit `start_line`/`end_line` reads remain supported up to `32 KB`.
3. **`EpisodicCondenser` Mode (`Accepted`)**: Default **`auto`** (`condenser_mode: auto | deterministic | llm`). Spans with `>= 50%` `tool` events use DB-enriched deterministic 5-slot compaction (`<5 ms`, `0` extra LLM tokens); prose-heavy spans (`< 50%` `tool` events) fall back to LLM summarization.

---

## 11. Phased Implementation Roadmap & Definition of Done (DoD)

| Phase | Target Packages | Core Deliverables | Concrete Verification (DoD) |
| :--- | :--- | :--- | :--- |
| **Phase 1: Clean Spam & Split DB Foundations** | `internal/core`, `internal/harness`, `internal/webui/api_chat.go`, `web/src/lib` | • `session.db v7`: `visibility`, `channel`, `turn_id`, `tool_name`, `target_path`, `session_id` FK sync, `crew_leases`, partial UI/condense indexes, retire `Runner.AddContext` bloat.<br>• `telemetry.db v1`: `Engine.TelemetryWriteDB/ReadDB`, `.gitignore` `.tether/telemetry.db*`.<br>• Filter `GET /threads/{id}/events?visibility=visible` in Clean mode. | • `CGO_ENABLED=0 go build ./...` & `go test ./internal/core/... ./internal/webui/...` PASS.<br>• Migration test upgrading live-like `v6` fixture verifies `visible`-only Page 1 excludes tool spam while `LoadThread` restores identically.<br>• `Mount` lease conflict test uses atomic `crew_leases`. |
| **Phase 2: Token-Lean Guard, Condenser & Cache Fixes** | `internal/mcp`, `internal/harness` | • Persistent `token_usage_ledger`, `step_tool_traces`, `thread_inspected_files`, `turn_runtime_state`.<br>• Bounded `toolGrep` (`240` chars/line, `10 KB` total) & outlined `toolReadFile`.<br>• Cross-condense `sha256` dedup stubs; unify `inspectTargetPath` (incl. `mcp_serena__*`) & safe shell `2>/dev/null`; `WarmCache` with `frozenTools`; deterministic-first condenser + pointer tail; delete dead `compactMessagesWithLimits`. | • `go test -race ./internal/harness/... ./internal/mcp/... ./internal/safety/...` PASS.<br>• Replay regression test matching `xavail` loop shows >70% reduction in stored/sent re-read tokens across `condense` + `continue`.<br>• `prompt_cache_hit_test.go` verifies `tools` + `messages[0]` prefix byte-equality. |
| **Phase 3: Normalized `cache.db v2` & Code Lookup Tools** | `internal/repomap`, `internal/core`, `internal/context`, `internal/mcp` | • `cache.db v2`: `workspace_files`, `repo_files`, `repo_symbols` + `FTS5`, `repo_refs`, `cache_meta` (`rules_hash`).<br>• Normalize `kb_documents.file_path` to canonical `rel_path`; skip `ReconcileKB` when `rules_hash` unchanged.<br>• Unify `@file`, `FilesTab`, `toolGlob`, `RepoMap` onto `workspace_files`.<br>• Fix `rankFiles` (`is_test=0` priority) & expose `code_lookup` + `file_outline`. | • `go test ./internal/repomap/... ./internal/context/...` + security leakage test verifying `.tether/ignore` files & symlinks never appear in `code_lookup`, `file_outline`, or `kb_search`.<br>• Benchmark on repo with 3,000+ files confirms `BuildDelta` `<5ms` without full JSON decode. |
| **Phase 4: Visual Process Observatory (WebUI + TUI)** | `internal/webui`, `web/src/components`, `internal/tui`, `internal/harness/commands.go` | • REST endpoints `/api/v1/telemetry/summary`, `/api/v1/telemetry/traces`, `/api/v1/cache/status` (plus prune/reindex).<br>• Promote `Telemetry` / `Usage` tab permanently in `WorkbenchDrawer.svelte` with Context Anatomy bar, Loop Radar, Hot Files, persistent Waterfall, DB Observatory.<br>• TUI compact status telemetry + `/usage` & `/inspect db` commands (synced with `registry_tripwire_test.go`). | • WebUI unit/Svelte build (`npm run check` / `npm run build` embedded `dist/`) + `e2e_mockai_test.go` PASS.<br>• `registry_tripwire_test.go` & `tui_test.go` PASS.<br>• Full end-to-end verification: `CGO_ENABLED=0 go build ./... && go vet ./... && go test ./...`. |
