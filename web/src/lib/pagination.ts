/**
 * Reusable frontend pagination contract matching Go's `internal/pagination`.
 *
 * - Offset pagination (`limit`, `offset`) for sorted collections.
 * - Backward cursor pagination (`limit`, `before_seq`) for append-only timelines.
 */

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

export function emptyOffsetMeta(limit = 30): OffsetPageMeta {
  return { total: 0, limit, offset: 0, has_more: false };
}

export function emptyCursorMeta(limit = 80): CursorPageMeta {
  return { total: 0, limit, has_more: false };
}

export function refreshWindowLimit(loadedCount: number, defaultLimit: number, maxLimit: number): number {
  const base = Math.max(loadedCount, defaultLimit);
  return Math.min(base, maxLimit);
}

export function buildOffsetQuery(opts: {
  limit?: number;
  offset?: number;
  prefix?: string;
  extra?: Record<string, string | number | boolean | undefined | null>;
} = {}): string {
  const params = new URLSearchParams();
  const limitKey = opts.prefix ? `${opts.prefix}_limit` : 'limit';
  const offsetKey = opts.prefix ? `${opts.prefix}_offset` : 'offset';

  if (opts.limit !== undefined && opts.limit > 0) {
    params.set(limitKey, String(Math.floor(opts.limit)));
  }
  if (opts.offset !== undefined && opts.offset > 0) {
    params.set(offsetKey, String(Math.floor(opts.offset)));
  }
  if (opts.extra) {
    for (const [k, v] of Object.entries(opts.extra)) {
      if (v === undefined || v === null || v === '') continue;
      params.set(k, typeof v === 'boolean' ? (v ? '1' : '0') : String(v));
    }
  }
  const qs = params.toString();
  return qs ? `?${qs}` : '';
}

export function buildCursorQuery(opts: {
  limit?: number;
  beforeSeq?: number;
  extra?: Record<string, string | number | boolean | undefined | null>;
} = {}): string {
  const params = new URLSearchParams();
  if (opts.limit !== undefined && opts.limit > 0) {
    params.set('limit', String(Math.floor(opts.limit)));
  }
  if (opts.beforeSeq !== undefined && opts.beforeSeq > 0) {
    params.set('before_seq', String(Math.floor(opts.beforeSeq)));
  }
  if (opts.extra) {
    for (const [k, v] of Object.entries(opts.extra)) {
      if (v === undefined || v === null || v === '') continue;
      params.set(k, typeof v === 'boolean' ? (v ? '1' : '0') : String(v));
    }
  }
  const qs = params.toString();
  return qs ? `?${qs}` : '';
}

/**
 * Appends incoming items to existing, deduplicating by key while preserving existing order
 * and updating any matching existing item in place.
 */
export function mergeUniqueByKey<T>(
  existing: T[],
  incoming: T[],
  keyOf: (item: T) => string | number
): T[] {
  if (existing.length === 0) return [...incoming];
  if (incoming.length === 0) return [...existing];
  const indexByKey = new Map<string | number, number>();
  const out = [...existing];
  for (let i = 0; i < out.length; i++) {
    indexByKey.set(keyOf(out[i]), i);
  }
  for (const item of incoming) {
    const key = keyOf(item);
    const prevIdx = indexByKey.get(key);
    if (prevIdx !== undefined) {
      out[prevIdx] = item;
    } else {
      indexByKey.set(key, out.length);
      out.push(item);
    }
  }
  return out;
}

/**
 * Prepends older chronological items before current items without duplicating keys.
 */
export function prependUniqueByKey<T>(
  older: T[],
  current: T[],
  keyOf: (item: T) => string | number
): T[] {
  if (older.length === 0) return [...current];
  if (current.length === 0) return [...older];
  const seen = new Set<string | number>();
  const out: T[] = [];
  for (const item of older) {
    const key = keyOf(item);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  for (const item of current) {
    const key = keyOf(item);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  return out;
}
