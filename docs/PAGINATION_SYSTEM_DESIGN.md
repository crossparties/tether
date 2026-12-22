# Design: Reusable Pagination System (`internal/pagination` & Web UI)

> **Status**: **Implemented** (`internal/pagination` + `web/src/lib/pagination.ts` + `PaginationBar.svelte` + all 11 Web UI endpoints)
> **Scope**: `tether/internal/pagination/*`, `tether/internal/core/*`, `tether/internal/webui/api.go`, `tether/web/src/lib/pagination.ts`, `tether/web/src/components/ui/PaginationBar.svelte`, `tether/web/src/lib/store.svelte.ts`, and all Web UI list views.
> **Target release**: `v0.5.0`

---

## 1. Intent & Why

Currently, all 11 list endpoints in Tether either load every record into memory/JSON at once (`memory`, `diffs`, `mounts`, `todos`, `crews`, `grants`, `mcp`, `skills`) or enforce a hard-coded cap with no way to browse older items (`threads`: 50, `threads/{id}/events`: 500, `crews/{id}/messages`: 500). On long-lived workspaces or large repositories this causes:

- **Inaccessible history**: Chat and Crew transcripts older than 500 events cannot be loaded in the Web UI.
- **Heavy single-request work**: `GET /api/v1/diffs` reads backup files and computes unified diffs for *every* historical snapshot turn on disk; `GET /api/v1/mounts` walks the entire workspace and serializes every mounted and hidden file at once.
- **Duplicated ad-hoc slicing**: Without a shared package, every future list endpoint would reinvent query parsing, clamping, metadata shapes, and UI controls.

Building a reusable Go package (`internal/pagination`) and reusable Svelte/TypeScript utilities (`web/src/lib/pagination.ts` + `PaginationBar.svelte`) establishes one standard contract across the entire codebase.

---

## 2. Goals, Non-Goals & Anti-Goals

### Goals
- Provide a zero-dependency, generic Go package `internal/pagination` usable by SQLite queries, in-memory slices, and HTTP handlers.
- Provide reusable TypeScript helpers (`web/src/lib/pagination.ts`) and a reusable Svelte 5 UI component (`PaginationBar.svelte`) supporting both incremental **"Load older / Load more"** and compact **"Showing X of Y"** status.
- Paginate all 11 Web UI list endpoints while keeping every existing top-level JSON array key **100% backward-compatible**.
- Preserve scroll position when prepending older messages in Chat and Crew timelines, and avoid duplicate/shifted rows while live SSE events stream in.
- Keep `@file` mention autocomplete (`ChatComposer`, `BtwDrawer`) and `CommandPalette` fast and accurate even when `FilesTab` loads paginated slices.
- Harden SQLite startup migrations (`BEGIN IMMEDIATE` in `migrate()` and `PRAGMA user_version` fast-path in `migrateCache()`) and add additive pagination indexes so upgrades remain non-blocking.

### Non-Goals
- Virtualized infinite scroll libraries (keep zero new npm dependencies; incremental load-more / load-older + bounded page sizes solve the real problem simply).
- Changing LLM inference context loading (`ListThreadEventsForLoad` in `internal/core/threads.go` stays untouched — it loads from the latest condensation checkpoint for model context, independent of UI pagination).
- Implementing Update Check or Lazy LSP in this change (tracked separately).

### Anti-Goals
- Breaking existing API clients or E2E tests that read top-level fields (`threads`, `events`, `turns`, `files`, `unmounted_files`, `todos`, `crews`, `decisions`, `patterns`, `grants`, `servers`, `skills`).
- Using `offset` for real-time append-only timelines (`events` / `crew messages`), which would shift and duplicate messages whenever a live turn appends new rows.
- Destructive DB migrations (`DROP`/`ALTER` removing existing columns/tables) that could break a concurrently running older Tether process.

---

## 3. Approaches Considered

| Approach | Summary | Trade-offs |
| :--- | :--- | :--- |
| **Option A — Hybrid Cursor (Timelines) + Offset (Other Lists) via Reusable Packages *(Selected)*** | `internal/pagination` supports two first-class modes: **Cursor (`before_seq` + `limit`)** for append-only Chat/Crew timelines, and **Offset (`limit` + `offset`)** for the other 9 lists. Uniform metadata objects (`page` / per-section `*_page`) + reusable `web/src/lib/pagination.ts` & `PaginationBar.svelte`. | Two query parameter shapes (`before_seq` vs `offset`), but matches the true data model: zero SSE drift on live timelines, simple SQL/slice pagination elsewhere, and reusable packages for all future lists. |
| **Option B — Uniform `limit` + `offset` Everywhere** | Single parameter pattern on all 11 endpoints including Chat and Crew timelines. | Simpler superficially, but live SSE appends shift offsets, causing duplicated or skipped messages when clicking "Load older". |
| **Option C — Server-Side for Heavy Lists Only, Client-Side Slice for Small Lists** | Server pagination on 6 heavy endpoints; frontend-only slicing on Todos, Crews, Grants, MCP, Skills. | Faster initially, but inconsistent API contracts once projects accumulate many todos, crews, grants, or skills. |

**Decision**: **Option A** (user-selected), explicitly structured around reusable backend (`internal/pagination`) and frontend (`web/src/lib/pagination.ts` + `PaginationBar.svelte`) packages.

---

## 4. Architecture & Reusable Package Design

### 4.1 Backend Package: `internal/pagination`

Pure Go, zero external dependencies, generics-based (`Go 1.26+`):

```go
package pagination

// OffsetRequest holds validated offset-based pagination inputs.
type OffsetRequest struct {
    Limit  int
    Offset int
}

// OffsetMeta is the standard JSON metadata for offset-paginated collections.
type OffsetMeta struct {
    Total   int  `json:"total"`
    Limit   int  `json:"limit"`
    Offset  int  `json:"offset"`
    HasMore bool `json:"has_more"`
}

// OffsetPage pairs a slice of items with its OffsetMeta.
type OffsetPage[T any] struct {
    Items []T        `json:"items"`
    Meta  OffsetMeta `json:"page"`
}

// CursorRequest holds validated backward keyset inputs (for append-only seq logs).
type CursorRequest struct {
    Limit     int
    BeforeSeq int // 0 means "latest page"
}

// CursorMeta is the standard JSON metadata for cursor-paginated timelines.
type CursorMeta struct {
    Total         int  `json:"total"`
    Limit         int  `json:"limit"`
    BeforeSeq     int  `json:"before_seq,omitempty"`
    NextBeforeSeq int  `json:"next_before_seq,omitempty"` // oldest seq in returned page when HasMore == true
    HasMore       bool `json:"has_more"`
}

// CursorPage pairs chronologically-ordered items with CursorMeta.
type CursorPage[T any] struct {
    Items []T        `json:"items"`
    Meta  CursorMeta `json:"page"`
}
```

**Reusable Helpers in `internal/pagination`:**
- `ParseOffset(q url.Values, defaultLimit, maxLimit int) OffsetRequest` — parses `limit` and `offset`; invalid/negative/zero limits always fall back safely (`offset < 0` -> `0`, `limit <= 0` -> `defaultLimit`, `limit > maxLimit` -> `maxLimit`).
- `ParseOffsetPrefixed(q url.Values, prefix string, defaultLimit, maxLimit int) OffsetRequest` — supports multi-collection endpoints (e.g., `decisions_limit`/`decisions_offset` or `unmounted_limit`/`unmounted_offset`), falling back to unprefixed `limit`/`offset` if prefixed keys are absent. Uses the same `limit <= 0 -> defaultLimit` rule (suppressing an untouched collection uses explicit `scope` / `kind` filters rather than overloading `limit=0`).
- `ParseCursor(q url.Values, defaultLimit, maxLimit int) CursorRequest` — parses `limit` and `before_seq` (non-negative clamping).
- `NewOffsetMeta(total, limit, offset, returned int) OffsetMeta` — normalizes bounds and computes `HasMore = returned > 0 && offset+returned < total` (so `offset >= total` always yields `HasMore: false`).
- `SliceOffset[T any](items []T, req OffsetRequest) OffsetPage[T]` — safe in-memory pagination for filesystem/config-backed lists (`diffs` indexes before diff computation, `mounts`, `mcp`, `skills`), always returning non-nil `[]T{}` when empty.
- `BuildCursorMeta(total, limit, beforeSeq, oldestReturnedSeq int, hasMore bool) CursorMeta` — populates `NextBeforeSeq` only when `hasMore && oldestReturnedSeq > 0`.

### 4.2 Database Hardening & Additive Indexes (`internal/core`)

1. **Non-blocking migration safety (`engine.go`)**:
   - Bump `SchemaVersion` from `5` to `6`.
   - Wrap DDL execution inside `migrate()` with an explicit `BEGIN IMMEDIATE` transaction (re-checking `PRAGMA user_version` inside the transaction so concurrent processes after an update do not race DDL).
   - Keep `ALTER TABLE` / `CREATE INDEX IF NOT EXISTS` strictly **additive** (never drop/rename active columns).
   - Add `CacheSchemaVersion = 1` + `PRAGMA user_version` fast-path to `migrateCache()` so `tether hook` and read-heavy commands stop acquiring a write lock on `cache.db` at every startup.
   - **Forward-compatibility guard when `currentVersion > SchemaVersion`** *(designer call)*:
     - **Never overwrite `PRAGMA user_version` downward.**
     - If `currentVersion > SchemaVersion` and all `requiredTables` exist: **fail open** — skip DDL and version writes, record a non-fatal `SchemaWarning` field on `Engine` (surfaced by `tether doctor` and `/api/v1/health`, never printed to stdout/stderr so `tether hook` and `tether mcp` stay clean).
     - If `currentVersion > SchemaVersion` and any `requiredTables` are missing: **fail closed** with an explicit error asking the user to upgrade Tether.

2. **Additive SQLite Indexes (v6)**:
   - `idx_conversation_events_thread_crew_seq ON conversation_events(thread_id, crew_id, seq DESC)` — makes cursor queries (`WHERE thread_id = ? AND crew_id = ? AND seq < ? ORDER BY seq DESC LIMIT ?`) index-only seek without scanning all thread events.
   - `idx_conversation_threads_updated ON conversation_threads(updated_at DESC, created_at DESC, id DESC)` — speeds up thread list pagination.
   - `idx_crew_sessions_parent_created ON crew_sessions(parent_thread_id, created_at DESC)` — speeds up crew session list pagination.
   - `idx_decisions_created ON decisions(created_at DESC, id DESC)` and `idx_learned_patterns_created ON learned_patterns(created_at DESC, id DESC)` — speeds up memory pagination.

3. **Core Engine Paginated Query Methods (`internal/core`)**:
   - Keep existing signatures (`ListThreads(limit)`, `ListThreadEventsForActor(...)`, `GetDecisions()`, `GetPatterns()`, `ListTodos(...)`, `ListCrewSessions(...)`, `ListApprovalGrants()`) intact for CLI/internal callers, and add `*Page` variants backed by `internal/pagination`:
     - `ListThreadEventsPage(threadID, crewID string, req pagination.CursorRequest) (pagination.CursorPage[ConversationEvent], error)` (queries `LIMIT req.Limit + 1` with `seq < req.BeforeSeq` when `BeforeSeq > 0`, reverses into chronological `seq ASC`, plus `COUNT(*)` for `Total`).
     - `ListThreadsPage(req pagination.OffsetRequest) (pagination.OffsetPage[ConversationThread], error)`
     - `ListCrewSessionsPage(parentThreadID string, req pagination.OffsetRequest) (pagination.OffsetPage[CrewSession], error)`
     - `ListDecisionsPage(req pagination.OffsetRequest) (pagination.OffsetPage[Decision], error)`
     - `ListPatternsPage(req pagination.OffsetRequest) (pagination.OffsetPage[Pattern], error)`
     - `ListTodosPage(includeCompleted bool, req pagination.OffsetRequest) (pagination.OffsetPage[Todo], error)`
     - `ListApprovalGrantsPage(req pagination.OffsetRequest) (pagination.OffsetPage[ApprovalGrant], error)`

---

## 5. Endpoint-by-Endpoint Matrix (All 11 List Endpoints)

All endpoints preserve existing top-level response fields for backward compatibility and add `page` (or per-list `*_page` for dual-collection responses).

| # | Endpoint | Mode | Query Params | Default / Max Limit | Response Meta Key(s) | Notes |
|---|---|---|---|---|---|---|
| 1 | `GET /api/v1/threads/{id}/events` | Cursor | `limit`, `before_seq` | `80` / `500` | `page` (`CursorMeta`) | Returned in chronological `seq ASC`. `stripCondensationMessages` applied to page items only. |
| 2 | `GET /api/v1/crews/{id}/messages` | Cursor | `limit`, `before_seq` | `80` / `500` | `page` (`CursorMeta`) | Returned in chronological `seq ASC`. |
| 3 | `GET /api/v1/threads` | Offset | `limit`, `offset` | `30` / `200` | `page` (`OffsetMeta`) | Always includes `active_thread_id` and `active_thread` (fetched via `GetThread(activeID)` if not present on the requested page, so the active thread is never missing in the UI). |
| 4 | `GET /api/v1/diffs` | Offset | `limit`, `offset`, `include_git` | `10` / `100` | `page` (`OffsetMeta`) | Slices `indexes` **before** reading backups & computing `preview.Diff`. Skips `readGitDiffSummary` when `offset > 0` or `include_git=0`. |
| 5 | `GET /api/v1/mounts` | Offset (dual) | `q`, `scope` (`both`\|`mounted`\|`unmounted`), `limit`, `offset`, `unmounted_limit`, `unmounted_offset` | `100` / `500` | `files_page`, `unmounted_page` (`OffsetMeta`) | Backed by a short-TTL (3s) per-`WorkspaceSlot` classified-walk cache (invalidated immediately on mount/ignore/undo/turn-end) sorted by `rel_path ASC`. When `scope=mounted`, `unmounted_files` returns `[]` while `unmounted_page.total` still reflects cached total (0 extra disk work). |
| 6 | `GET /api/v1/memory` | Offset (dual) | `kind` (`both`\|`decisions`\|`patterns`), `decisions_limit`, `decisions_offset`, `patterns_limit`, `patterns_offset` (fallback `limit`, `offset`) | `30` / `200` | `decisions_page`, `patterns_page` (`OffsetMeta`) | When `kind=decisions` or `kind=patterns`, only the requested table is queried; Decisions and Patterns paginate independently in `PlannerTab`. |
| 7 | `GET /api/v1/crews` | Offset | `all`, `limit`, `offset` | `20` / `200` | `page` (`OffsetMeta`) | `leases` returned alongside active page. |
| 8 | `GET /api/v1/todos` | Offset | `all`, `limit`, `offset` | `50` / `200` | `page` (`OffsetMeta`) | Also returns `pending_total` and `completed_total` so tab badges remain exact regardless of loaded page. |
| 9 | `GET /api/v1/grants` | Offset | `limit`, `offset` | `30` / `200` | `page` (`OffsetMeta`) | Expires stale grants before count + slice. |
| 10 | `GET /api/v1/mcp` | Offset | `limit`, `offset` | `30` / `200` | `page` (`OffsetMeta`) | `SliceOffset` after registry load; `serena_suggestion` computed from full registry. |
| 11 | `GET /api/v1/skills` | Offset | `limit`, `offset` | `30` / `200` | `page` (`OffsetMeta`) | Sorts directory entries by name **before** reading `SKILL.md` file contents for only the requested page! |

### Special Handling for `@file` Autocomplete & `CommandPalette`
- `FilesTab.svelte` loads mounted and hidden lists incrementally via `/api/v1/mounts` (`limit=100`, `scope=mounted` / `scope=unmounted`, plus server-side `?q=` filtering when searching).
- `ChatComposer.svelte` and `BtwDrawer.svelte` (`@file` mention menu) query `/api/v1/mounts?scope=mounted&q=<query>&limit=20` (debounced ~120ms, served from the 3s per-slot mount cache in <1ms without repeated `WalkDir`, with local fallback to already-loaded `app.mounts.files` when query is empty).
- `PreviewTab.svelte` and `CommandPalette.svelte` continue reading `app.mounts.files` (first 100 mounted files) and show accurate totals from `files_page.total` / `unmounted_page.total`.

---

## 6. Frontend Utility & UI Component Design

### 6.1 Utility Module: `web/src/lib/pagination.ts`

```ts
export interface OffsetPageMeta {
  total: number;
  limit: number;
  offset: number;
  has_more: boolean;
}

export interface CursorPageMeta {
  total: number;
  limit: number;
  before_seq?: number;
  next_before_seq?: number;
  has_more: boolean;
}

export function buildOffsetParams(opts: {
  limit?: number;
  offset?: number;
  prefix?: string;
  extra?: Record<string, string | number | boolean | undefined>;
}): string;

export function buildCursorParams(opts: {
  limit?: number;
  beforeSeq?: number;
  extra?: Record<string, string | number | boolean | undefined>;
}): string;

export function mergeUniqueByKey<T>(existing: T[], incoming: T[], keyOf: (item: T) => string | number): T[];
export function prependUniqueByKey<T>(older: T[], current: T[], keyOf: (item: T) => string | number): T[];
```

### 6.2 Reusable Component: `web/src/components/ui/PaginationBar.svelte`

A compact, WCAG 2.2 AA-compliant Svelte 5 component matching existing theme tokens (`theme.css`):

- **Props**:
  - `loaded: number` — count currently rendered
  - `total: number` — total records reported by server
  - `hasMore: boolean` — whether another page exists
  - `loading: boolean` — disables button & shows loading label
  - `direction?: 'older' | 'more'` (default `'more'`) — `'older'` renders at the top of chat/crew timelines (`"Load older messages"`), `'more'` renders at the bottom of standard lists (`"Load more"`)
  - `itemLabel?: string` (e.g. `"messages"`, `"turns"`, `"files"`, `"threads"`)
  - `onload: () => void`
- **Behavior**:
  - Hidden when `total === 0` or (`!hasMore && loaded >= total && direction === 'older'`).
  - When `hasMore` is true, shows a clear count indicator (e.g., `"Showing 80 of 240 messages"`) and an accessible `<button type="button">` (`aria-busy={loading}`).
  - Respects Mocha & Latte WCAG AA contrast tokens.

### 6.3 Scroll Preservation, Live SSE Merge & Thread Picker *(designer calls)*
- **Chat & Crew Timelines (`ChatTimeline.svelte`, `CrewPanel.svelte`)**:
  - Render `<PaginationBar direction="older" ... />` at the top of the scrollable feed when `hasMore` is true.
  - Capture `prevScrollHeight` and `prevScrollTop` before prepending older items, suppress auto-scroll-to-bottom for that update, and restore `feedEl.scrollTop = prevScrollTop + (feedEl.scrollHeight - prevScrollHeight)` after `tick()`.
  - **Live SSE / post-turn reload preservation**: `ChatTimelineItem` tracks `seq?: number`. When `loadThreadEvents(threadID, true)` fetches the latest page after a turn or compaction, keep already-loaded older persisted items whose `seq < oldestIncomingSeq` (provided there is no gap; if a single turn persisted more than a full page so `oldestIncomingSeq > newestOlderSeq + 1`, reset cleanly to the latest page with `has_more = true`), merge the latest page + local-only notices/errors, and replace optimistic `local-u-*` / `stream-*` entries cleanly.
- **Offset Lists on SSE / Mutation Refresh**:
  - When an SSE event or mutation refreshes an offset list (`diffs`, `mounts`, `crews`, `todos`, `memory`, `grants`, `mcp`, `skills`), preserve the user's loaded window by requesting `offset=0&limit=min(max(loadedCount, defaultLimit), maxLimit)` instead of collapsing back to page 1.
- **Thread Picker (`ChatWorkspace.svelte`)**:
  - Keep the native `<select aria-label="Conversation Thread">` intact (preserving native keyboard/screen-reader behavior and existing E2E test `F07`).
  - If `active_thread` returned by `GET /api/v1/threads` is not in the loaded `threads` array, append/include it so the `<select>` always displays the active thread cleanly.
  - Render a compact `"Load more (+N)"` button beside the `<select>` whenever `app.threadsPage.has_more` is true.

---

## 7. What's Left to the Builder

- Exact CSS spacing/margins of `PaginationBar.svelte` to harmonize with each container (`ChatTimeline`, `WorkbenchDrawer` tabs, `SettingsView`, `ApprovalHubModal`).
- Exact debounce interval (100–150ms) and AbortController cancellation for `@file` server-backed search in `ChatComposer` / `BtwDrawer`.
- Exact error toast wording if a "Load more" request fails.

---

## 8. Verification Plan

1. **Go Unit Tests (`internal/pagination`)**: parsing, clamping, prefixed params, `SliceOffset` edge cases (`offset > len`, empty slice, `limit <= 0`), `BuildCursorMeta`.
2. **Go Core & DB Tests (`internal/core`)**:
   - `migrate()` concurrency / `BEGIN IMMEDIATE` test & `cache.db` `PRAGMA user_version` fast-path test.
   - `ListThreadEventsPage` backward cursor traversal across multiple pages without gaps/duplicates.
   - Offset pagination tests for threads, crews, decisions, patterns, todos, grants.
3. **Go Web UI API Tests (`internal/webui`)**:
   - Pagination contract + backward compatibility assertions on all 11 endpoints (including `diffs` lazy diff computation & `skills` lazy file read).
4. **Frontend Unit Tests (`web/tests/lib.test.ts`)**: tests for `web/src/lib/pagination.ts` (`buildOffsetParams`, `buildCursorParams`, `mergeUniqueByKey`, `prependUniqueByKey`).
5. **Frontend Build & Typecheck + E2E**:
   - `npm run check` (`svelte-check`), `npm run test`, `npm run build` (updates embedded `internal/webui/dist/`), and Playwright E2E + `@axe-core/playwright` WCAG AA verification (`webui.spec.ts`), adding a pagination E2E check (chat load-older & list load-more).
   - Full `go test ./...` green.
