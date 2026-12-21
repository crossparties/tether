import type { MountedFileView } from './types.js';

export interface SlashCommandOption {
  cmd: string;
  desc: string;
}

export const SLASH_COMMANDS: ReadonlyArray<SlashCommandOption> = [
  { cmd: '/plan', desc: 'Switch to Plan mode (read-only)' },
  { cmd: '/code', desc: 'Switch to Code mode (read-write with undo)' },
  { cmd: '/review', desc: 'Switch to Review mode (audit only)' },
  { cmd: '/undo', desc: 'Undo file changes from the latest turn' },
  { cmd: '/new', desc: 'Start a fresh discussion thread' },
  { cmd: '/btw', desc: 'Open floating read-only side-chat' },
  { cmd: '/compact', desc: 'Summarize older turns to free context space' },
  { cmd: '/files', desc: 'Open Workspace Files panel' },
  { cmd: '/changes', desc: 'Open Diff & Undo panel' },
  { cmd: '/usage', desc: 'Open Usage & Process Observatory' },
  { cmd: '/inspect db', desc: 'Inspect SQLite session, telemetry & cache v2 stats' },
  { cmd: '/terminal', desc: 'Open interactive Terminal' },
  { cmd: '/approvals', desc: 'Open Approval & Crew Hub' },
  { cmd: '/skills', desc: 'Open Agent Skills Editor' },
  { cmd: '/settings', desc: 'Open Settings & API Keys' },
];

export type ComposerTrigger =
  | { kind: 'slash'; query: string }
  | { kind: 'mention'; query: string }
  | null;

/** Detects an active leading `/` slash command or trailing `@file` mention query. */
export function parseComposerTrigger(input: string, allowSlash = true): ComposerTrigger {
  if (allowSlash) {
    const sm = input.match(/^\/([a-z-]*)$/);
    if (sm) {
      return { kind: 'slash', query: sm[1] };
    }
  }
  const mm = input.match(/(?:^|\s)@([^\s@]*)$/);
  if (mm) {
    return { kind: 'mention', query: mm[1] };
  }
  return null;
}

export function filterSlashCommands(query: string): SlashCommandOption[] {
  const q = query.toLowerCase();
  return SLASH_COMMANDS.filter((o) => !q || o.cmd.slice(1).includes(q) || o.desc.toLowerCase().includes(q));
}

export function filterMountFiles(
  files: ReadonlyArray<MountedFileView> | undefined,
  query: string,
  limit = 10
): MountedFileView[] {
  const q = query.toLowerCase();
  return (files ?? [])
    .filter((f) => f.access_mode !== 'ignored' && (!q || f.rel_path.toLowerCase().includes(q)))
    .slice(0, limit);
}

export function applyMentionReplacement(input: string, relPath: string): string {
  return input.replace(/@([^\s@]*)$/, `@${relPath} `);
}
