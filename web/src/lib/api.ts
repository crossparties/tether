let csrfToken = '';
const WS_ID_STORAGE_KEY = 'tether.workspace_id';
const WS_PATH_STORAGE_KEY = 'tether.workspace_path';

let activeWorkspaceId = '';
let activeWorkspacePath = '';

try {
  if (typeof sessionStorage !== 'undefined') {
    activeWorkspaceId = sessionStorage.getItem(WS_ID_STORAGE_KEY) ?? '';
    activeWorkspacePath = sessionStorage.getItem(WS_PATH_STORAGE_KEY) ?? '';
  }
} catch {
  // Ignore storage restrictions in private/headless contexts.
}

export function setCsrfToken(token: string) {
  csrfToken = token ?? '';
}

export function getCsrfToken(): string {
  return csrfToken;
}

export function setActiveWorkspace(id: string, path?: string) {
  activeWorkspaceId = (id ?? '').trim();
  if (path !== undefined) {
    activeWorkspacePath = path.trim();
  }
  try {
    if (typeof sessionStorage !== 'undefined') {
      if (activeWorkspaceId) {
        sessionStorage.setItem(WS_ID_STORAGE_KEY, activeWorkspaceId);
      } else {
        sessionStorage.removeItem(WS_ID_STORAGE_KEY);
      }
      if (activeWorkspacePath) {
        sessionStorage.setItem(WS_PATH_STORAGE_KEY, activeWorkspacePath);
      } else if (!activeWorkspaceId) {
        sessionStorage.removeItem(WS_PATH_STORAGE_KEY);
      }
    }
  } catch {
    // Ignore storage errors.
  }
}

export function getActiveWorkspaceId(): string {
  return activeWorkspaceId;
}

export function withWorkspaceQuery(url: string, wsId = activeWorkspaceId): string {
  const id = (wsId ?? '').trim();
  if (!id) return url;
  const sep = url.includes('?') ? '&' : '?';
  return `${url}${sep}workspace=${encodeURIComponent(id)}`;
}

export class ApiError extends Error {
  status: number;
  data: Record<string, unknown> | null;

  constructor(message: string, status: number, data: Record<string, unknown> | null = null) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.data = data;
  }
}

const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

async function rawFetch(path: string, init: RequestInit = {}, includeWorkspace = true): Promise<Response> {
  const method = (init.method ?? 'GET').toUpperCase();
  const headers = new Headers(init.headers);
  if (init.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (MUTATING.has(method) && csrfToken) {
    headers.set('X-Tether-Token', csrfToken);
  }
  if (includeWorkspace && activeWorkspaceId && !headers.has('X-Tether-Workspace')) {
    headers.set('X-Tether-Workspace', activeWorkspaceId);
  }
  return fetch(path, {
    ...init,
    method,
    headers,
    credentials: 'same-origin',
  });
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  return apiFetchInternal<T>(path, init, false);
}

async function apiFetchInternal<T>(path: string, init: RequestInit, retried: boolean): Promise<T> {
  const method = (init.method ?? 'GET').toUpperCase();
  const isWorkspaceBootstrap =
    path.startsWith('/api/v1/workspaces/open') || path.startsWith('/api/v1/project/open');
  const resp = await rawFetch(path, init, !isWorkspaceBootstrap);

  const text = await resp.text();
  let parsed: unknown = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = { error: text };
    }
  }

  if (!resp.ok) {
    const obj = (parsed && typeof parsed === 'object' ? parsed : null) as Record<string, unknown> | null;
    const msg =
      (obj && typeof obj.error === 'string' && obj.error) ||
      `${method} ${path} failed (${resp.status})`;

    // C6: Auto-reopen evicted workspace slot once transparently if tab knows its path.
    if (
      !retried &&
      resp.status === 404 &&
      msg.includes('workspace slot not found') &&
      !isWorkspaceBootstrap
    ) {
      if (activeWorkspacePath) {
        const reopen = await rawFetch(
          '/api/v1/workspaces/open',
          {
            method: 'POST',
            body: JSON.stringify({ path: activeWorkspacePath, init: false, set_default: false }),
          },
          false
        );
        if (reopen.ok) {
          const data = (await reopen.json().catch(() => null)) as { workspace_id?: string } | null;
          if (data?.workspace_id) {
            setActiveWorkspace(data.workspace_id, activeWorkspacePath);
            return apiFetchInternal<T>(path, init, true);
          }
        }
      } else if (path === '/api/v1/auth/session') {
        setActiveWorkspace('', '');
        return apiFetchInternal<T>(path, init, true);
      }
    }

    throw new ApiError(msg, resp.status, obj);
  }

  return parsed as T;
}

export async function redeemBootstrapToken(rawToken: string): Promise<{ authenticated: boolean; csrf_token: string }> {
  const trimmed = rawToken.trim();
  // Support pasting either raw hex token or full bootstrap URL containing ?token=...
  let tok = trimmed;
  if (trimmed.includes('token=')) {
    try {
      const u = new URL(trimmed, window.location.origin);
      tok = u.searchParams.get('token') ?? trimmed;
    } catch {
      const m = trimmed.match(/token=([a-fA-F0-9]+)/);
      if (m) tok = m[1];
    }
  }
  const resp = await fetch(`/auth?token=${encodeURIComponent(tok)}`, {
    method: 'GET',
    headers: { Accept: 'application/json' },
    credentials: 'same-origin',
  });
  const data = (await resp.json().catch(() => ({}))) as { authenticated?: boolean; csrf_token?: string; error?: string };
  if (!resp.ok || !data.authenticated) {
    throw new ApiError(data.error ?? `Token redemption failed (${resp.status})`, resp.status, data);
  }
  if (data.csrf_token) {
    setCsrfToken(data.csrf_token);
  }
  return { authenticated: true, csrf_token: data.csrf_token ?? '' };
}
