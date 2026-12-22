import type { ChatTimelineItem, ProcessDisplayMode } from './types.js';

export type DisplayTimelineEntry =
  | { kind: 'item'; item: ChatTimelineItem; hideToolBadges: boolean }
  | {
      kind: 'tool-group';
      id: string;
      items: ChatTimelineItem[];
      toolNames: string[];
      toolNameByCallId: Record<string, string>;
    };

const TURN_CONTEXT_RE = /\n*<tether_turn_context>[\s\S]*?<\/tether_turn_context>\s*/g;

/** Removes harness-injected `<tether_turn_context>` blocks from user display text without altering stored history. */
export function stripInternalTurnContext(raw: string): string {
  if (!raw || !raw.includes('<tether_turn_context>')) return raw;
  const cleaned = raw.replace(TURN_CONTEXT_RE, '\n').trim();
  return cleaned || raw;
}

function isSilentToolAssistant(item: ChatTimelineItem): boolean {
  return (
    item.kind === 'assistant' &&
    !item.streaming &&
    item.content.trim() === '' &&
    (!item.reasoning || item.reasoning.trim() === '') &&
    (!item.clarifications || item.clarifications.length === 0) &&
    Array.isArray(item.toolCalls) &&
    item.toolCalls.length > 0
  );
}

/**
 * Collapses consecutive tool executions (including multi-round silent assistant tool calls)
 * into a single expandable group and hides redundant empty assistant bubbles.
 * In `clean` mode, background/process entries (tool groups, condensation, notices) are omitted.
 */
export function groupTimelineEntries(
  list: ReadonlyArray<ChatTimelineItem>,
  mode: ProcessDisplayMode = 'compact'
): DisplayTimelineEntry[] {
  const out: DisplayTimelineEntry[] = [];
  const collectToolNames = (
    item: ChatTimelineItem,
    names: string[],
    seen: Set<string>,
    byId: Record<string, string>
  ) => {
    for (const tc of item.toolCalls ?? []) {
      const name = tc.function?.name?.trim();
      if (!name) continue;
      if (tc.id) byId[tc.id] = name;
      if (!seen.has(name)) {
        seen.add(name);
        names.push(name);
      }
    }
  };

  for (let i = 0; i < list.length; i++) {
    const cur = list[i];
    if (cur.visibility === 'internal') {
      continue;
    }
    const silentLead = isSilentToolAssistant(cur) && i + 1 < list.length && list[i + 1].kind === 'tool';

    if (cur.kind === 'tool' || silentLead) {
      const group: ChatTimelineItem[] = [];
      const toolNames: string[] = [];
      const seenNames = new Set<string>();
      const toolNameByCallId: Record<string, string> = {};
      const firstId = cur.id;

      // Capture tool names from a preceding visible assistant message that initiated this batch.
      if (cur.kind === 'tool' && i > 0 && list[i - 1].kind === 'assistant') {
        collectToolNames(list[i - 1], toolNames, seenNames, toolNameByCallId);
      }

      let j = i;
      while (j < list.length) {
        const entry = list[j];
        if (entry.kind === 'tool') {
          if (entry.toolName) {
            if (entry.toolCallId) toolNameByCallId[entry.toolCallId] = entry.toolName;
            if (!seenNames.has(entry.toolName)) {
              seenNames.add(entry.toolName);
              toolNames.push(entry.toolName);
            }
          }
          group.push(entry);
          j++;
          continue;
        }
        if (isSilentToolAssistant(entry) && j + 1 < list.length && list[j + 1].kind === 'tool') {
          collectToolNames(entry, toolNames, seenNames, toolNameByCallId);
          j++;
          continue;
        }
        break;
      }

      i = j - 1;
      if (group.length > 0 && mode !== 'clean') {
        out.push({
          kind: 'tool-group',
          id: `tg-${group[0].id || firstId}`,
          items: group,
          toolNames,
          toolNameByCallId,
        });
      }
    } else {
      const isBackgroundProcess =
        cur.kind === 'condensation' ||
        cur.kind === 'notice' ||
        cur.visibility === 'process' ||
        cur.channel === 'background';
      if (mode === 'clean' && isBackgroundProcess) {
        continue;
      }
      const nextIsTool = i + 1 < list.length && list[i + 1].kind === 'tool';
      out.push({ kind: 'item', item: cur, hideToolBadges: nextIsTool || mode === 'clean' });
    }
  }
  return out;
}

/** Counts background/process entries hidden when `processMode === 'clean'`. */
export function countHiddenProcessEntries(list: ReadonlyArray<ChatTimelineItem>): number {
  let count = 0;
  for (const item of list) {
    if (
      item.kind === 'tool' ||
      item.kind === 'condensation' ||
      item.kind === 'notice' ||
      item.visibility === 'process' ||
      item.channel === 'background'
    ) {
      count++;
    }
  }
  return count;
}
