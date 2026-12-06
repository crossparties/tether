import type { ChatTimelineItem } from './types.js';

export type DisplayTimelineEntry =
  | { kind: 'item'; item: ChatTimelineItem; hideToolBadges: boolean }
  | { kind: 'tool-group'; id: string; items: ChatTimelineItem[] };

/** Collapses consecutive tool responses into expandable groups and hides redundant assistant badges. */
export function groupTimelineEntries(list: ReadonlyArray<ChatTimelineItem>): DisplayTimelineEntry[] {
  const out: DisplayTimelineEntry[] = [];
  for (let i = 0; i < list.length; i++) {
    const cur = list[i];
    if (cur.kind === 'tool') {
      const group: ChatTimelineItem[] = [cur];
      while (i + 1 < list.length && list[i + 1].kind === 'tool') {
        i++;
        group.push(list[i]);
      }
      out.push({ kind: 'tool-group', id: `tg-${cur.id}`, items: group });
    } else {
      const nextIsTool = i + 1 < list.length && list[i + 1].kind === 'tool';
      out.push({ kind: 'item', item: cur, hideToolBadges: nextIsTool });
    }
  }
  return out;
}
