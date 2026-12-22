import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  applyMentionReplacement,
  filterMountFiles,
  filterSlashCommands,
  parseComposerTrigger,
} from '../src/lib/autocomplete.js';
import { extractClarificationQuestions, renderMarkdown } from '../src/lib/markdown.js';
import {
  buildCursorQuery,
  buildOffsetQuery,
  mergeUniqueByKey,
  prependUniqueByKey,
  refreshWindowLimit,
} from '../src/lib/pagination.js';
import { extractInlineThinking, parseResponseBlocks } from '../src/lib/responseBlocks.js';
import { isDestructiveCommandText } from '../src/lib/safety.js';
import { groupTimelineEntries, stripInternalTurnContext } from '../src/lib/timeline.js';
import type { ChatTimelineItem, MountedFileView } from '../src/lib/types.js';

describe('isDestructiveCommandText', () => {
  it('flags destructive filesystem and shell commands', () => {
    for (const cmd of [
      'rm -rf ./dist',
      'sudo rm /tmp/file',
      'FOO=bar bash -c "rm -f app.db"',
      'find . -name "*.tmp" -delete',
      'git ls-files | xargs rm',
      'truncate -s 0 data.log',
    ]) {
      assert.equal(isDestructiveCommandText(cmd), true, `expected destructive: ${cmd}`);
    }
  });

  it('flags destructive git subcommands', () => {
    for (const cmd of [
      'git reset --hard HEAD~1',
      'git checkout -- src/main.go',
      'git switch --discard-changes main',
      'git restore src/main.go',
      'git clean -fd',
      'git stash drop',
      'git branch -D temp-fix',
      'git push --force origin main',
    ]) {
      assert.equal(isDestructiveCommandText(cmd), true, `expected destructive git cmd: ${cmd}`);
    }
  });

  it('allows safe read-only or reversible commands', () => {
    for (const cmd of [
      '',
      'git status',
      'git checkout -b feat/ui',
      'git clean -n',
      'git restore --staged a.go',
      'ls -la web/src',
      'go test -count=1 ./...',
    ]) {
      assert.equal(isDestructiveCommandText(cmd), false, `expected safe cmd: ${cmd}`);
    }
  });
});

describe('renderMarkdown & clarifications', () => {
  it('escapes HTML tags and rejects unsafe javascript links', () => {
    const html = renderMarkdown('Hi <script>alert(1)</script> [bad](javascript:alert(1)) [ok](https://example.com)');
    assert.ok(html.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
    assert.ok(!html.includes('<script>'));
    assert.ok(!html.includes('href="javascript:'));
    assert.ok(html.includes('href="https://example.com"'));
  });

  it('preserves inline code against bold/italic mangling', () => {
    const html = renderMarkdown('Use `a * b * c` and **strong text**.');
    assert.ok(html.includes('<code class="inline-code">a * b * c</code>'));
    assert.ok(html.includes('<strong>strong text</strong>'));
  });

  it('renders unclosed fenced code blocks cleanly during SSE streaming', () => {
    const html = renderMarkdown('Draft:\n```python\n# not a heading\n- not a list');
    assert.ok(html.includes('<div class="code-block"><div class="code-head"><span>python</span></div>'));
    assert.ok(html.includes('# not a heading\n- not a list'));
    assert.ok(!html.includes('<h1>'));
    assert.ok(!html.includes('<ul>'));
  });

  it('renders GFM Markdown tables cleanly', () => {
    const html = renderMarkdown('| Layer | Purpose |\n| --- | --- |\n| `ui/` | Primitives |\n| `shared/` | Domain widgets |');
    assert.ok(html.includes('<div class="md-table-wrap"><table>'));
    assert.ok(html.includes('<th>Layer</th><th>Purpose</th>'));
    assert.ok(html.includes('<td><code class="inline-code">ui/</code></td><td>Primitives</td>'));
  });

  it('handles user text containing null bytes without colliding with block tokens', () => {
    const html = renderMarkdown('Before\u0000BLOCK0\u0000\n\n```ts\nconst ok = 1;\n```');
    assert.ok(html.includes('const ok = 1;'));
    assert.ok(html.includes('Before'));
  });

  it('extracts structured clarification cards', () => {
    const qs = extractClarificationQuestions(
      '```tether-clarify\n{"questions":[{"question":"Scope?","options":[{"id":"a","label":"Small","recommended":true}]}]}\n```'
    );
    assert.equal(qs.length, 1);
    assert.equal(qs[0].question, 'Scope?');
    assert.equal(qs[0].options[0].recommended, true);
  });
});

describe('autocomplete helpers', () => {
  it('parses slash and mention triggers accurately', () => {
    assert.deepEqual(parseComposerTrigger('/pla', true), { kind: 'slash', query: 'pla' });
    assert.equal(parseComposerTrigger('/pla', false), null);
    assert.deepEqual(parseComposerTrigger('Check @web/src', true), { kind: 'mention', query: 'web/src' });
    assert.equal(parseComposerTrigger('Plain sentence', true), null);
  });

  it('excludes ignored workspace files from mention filtering', () => {
    const files: MountedFileView[] = [
      { rel_path: 'src/App.svelte', ext: '.svelte', size_bytes: 100, size_human: '100 B', access_mode: 'rw', source: 'scan' },
      { rel_path: '.env', ext: '', size_bytes: 20, size_human: '20 B', access_mode: 'ignored', source: 'auto-secret' },
    ];
    const matches = filterMountFiles(files, '');
    assert.equal(matches.length, 1);
    assert.equal(matches[0].rel_path, 'src/App.svelte');
    assert.ok(filterSlashCommands('un').some((c) => c.cmd === '/undo'));
    assert.ok(filterSlashCommands('us').some((c) => c.cmd === '/usage'));
    assert.ok(filterSlashCommands('ins').some((c) => c.cmd === '/inspect db'));
    assert.equal(applyMentionReplacement('Open @src/A', 'src/App.svelte'), 'Open @src/App.svelte ');
  });
});

describe('groupTimelineEntries', () => {
  it('collapses consecutive tool entries and hides redundant badges before tools', () => {
    const items: ChatTimelineItem[] = [
      { id: '1', kind: 'user', content: 'Inspect files' },
      { id: '2', kind: 'assistant', content: 'Checking...', toolCalls: [{ id: 'tc1', type: 'function', function: { name: 'read_file', arguments: '{}' } }] },
      { id: '3', kind: 'tool', content: 'file A', toolCallId: 'read_file' },
      { id: '4', kind: 'tool', content: 'file B', toolCallId: 'grep' },
      { id: '5', kind: 'assistant', content: 'Done.' },
    ];
    const grouped = groupTimelineEntries(items);
    assert.equal(grouped.length, 4);
    assert.equal(grouped[1].kind, 'item');
    if (grouped[1].kind === 'item') {
      assert.equal(grouped[1].hideToolBadges, true);
    }
    assert.equal(grouped[2].kind, 'tool-group');
    if (grouped[2].kind === 'tool-group') {
      assert.equal(grouped[2].items.length, 2);
      assert.deepEqual(grouped[2].toolNames, ['read_file']);
    }
  });

  it('merges multi-round silent tool calls into one group without empty assistant bubbles', () => {
    const items: ChatTimelineItem[] = [
      { id: 'u1', kind: 'user', content: 'Analyze repo' },
      {
        id: 'a1',
        kind: 'assistant',
        content: '',
        toolCalls: [
          { id: 'c1', type: 'function', function: { name: 'run_command', arguments: '{}' } },
          { id: 'c2', type: 'function', function: { name: 'read_file', arguments: '{}' } },
        ],
      },
      { id: 't1', kind: 'tool', content: 'out1', toolCallId: 'c1' },
      { id: 't2', kind: 'tool', content: 'out2', toolCallId: 'c2' },
      {
        id: 'a2',
        kind: 'assistant',
        content: '',
        toolCalls: [
          { id: 'c3', type: 'function', function: { name: 'grep', arguments: '{}' } },
          { id: 'c4', type: 'function', function: { name: 'read_file', arguments: '{}' } },
        ],
      },
      { id: 't3', kind: 'tool', content: 'out3', toolCallId: 'c3' },
      { id: 't4', kind: 'tool', content: 'out4', toolCallId: 'c4' },
      { id: 'a3', kind: 'assistant', content: 'Here is the analysis.' },
    ];
    const grouped = groupTimelineEntries(items);
    assert.equal(grouped.length, 3);
    assert.equal(grouped[1].kind, 'tool-group');
    if (grouped[1].kind === 'tool-group') {
      assert.equal(grouped[1].items.length, 4);
      assert.deepEqual(grouped[1].toolNames, ['run_command', 'read_file', 'grep']);
      assert.equal(grouped[1].toolNameByCallId['c3'], 'grep');
    }
  });

  it('falls back to persisted SQL toolName when preceding assistant message was condensed', () => {
    const items: ChatTimelineItem[] = [
      { id: 't1', kind: 'tool', content: 'line 1', toolCallId: 'call_opaque_1', toolName: 'read_file', targetPath: 'internal/core/engine.go' },
      { id: 't2', kind: 'tool', content: 'line 2', toolCallId: 'call_opaque_2', toolName: 'code_lookup' },
      { id: 'a1', kind: 'assistant', content: 'Done.' },
    ];
    const grouped = groupTimelineEntries(items, 'compact');
    assert.equal(grouped[0].kind, 'tool-group');
    if (grouped[0].kind === 'tool-group') {
      assert.deepEqual(grouped[0].toolNames, ['read_file', 'code_lookup']);
      assert.equal(grouped[0].toolNameByCallId['call_opaque_1'], 'read_file');
      assert.equal(grouped[0].items[0].targetPath, 'internal/core/engine.go');
    }
  });

  it('strips internal tether_turn_context XML from user display messages', () => {
    const raw =
      'continue\n\n<tether_turn_context>\n- Notice: Previous turn paused because you repeated run_command.\n</tether_turn_context>';
    assert.equal(stripInternalTurnContext(raw), 'continue');
    assert.equal(stripInternalTurnContext('plain prompt'), 'plain prompt');
  });
});

describe('pagination helpers', () => {
  it('builds offset and prefixed query strings cleanly', () => {
    assert.equal(buildOffsetQuery({ limit: 30, offset: 0 }), '?limit=30');
    assert.equal(
      buildOffsetQuery({ limit: 20, offset: 40, prefix: 'decisions', extra: { kind: 'decisions' } }),
      '?decisions_limit=20&decisions_offset=40&kind=decisions'
    );
    assert.equal(buildCursorQuery({ limit: 80, beforeSeq: 121 }), '?limit=80&before_seq=121');
    assert.equal(buildCursorQuery({ limit: 80, beforeSeq: 0 }), '?limit=80');
  });

  it('merges and prepends lists without duplicate keys', () => {
    const merged = mergeUniqueByKey(
      [{ id: 'a', v: 1 }, { id: 'b', v: 2 }],
      [{ id: 'b', v: 20 }, { id: 'c', v: 3 }],
      (x) => x.id
    );
    assert.deepEqual(merged, [
      { id: 'a', v: 1 },
      { id: 'b', v: 20 },
      { id: 'c', v: 3 },
    ]);

    const prepended = prependUniqueByKey(
      [{ id: 'ev-1' }, { id: 'ev-2' }],
      [{ id: 'ev-2' }, { id: 'ev-3' }],
      (x) => x.id
    );
    assert.deepEqual(prepended, [{ id: 'ev-1' }, { id: 'ev-2' }, { id: 'ev-3' }]);
    assert.equal(refreshWindowLimit(120, 30, 200), 120);
    assert.equal(refreshWindowLimit(5, 30, 200), 30);
    assert.equal(refreshWindowLimit(900, 30, 200), 200);
  });
});

describe('multi-model responseBlocks parser', () => {
  it('extracts closed and streaming <think> blocks alongside explicit reasoning', () => {
    const closed = extractInlineThinking('<think>step 1</think>\nFinal answer.', '', false);
    assert.equal(closed.thinking, 'step 1');
    assert.equal(closed.cleanContent, 'Final answer.');
    assert.equal(closed.thinkingStreaming, false);

    const streaming = extractInlineThinking('<think>working on it', '', true);
    assert.equal(streaming.thinking, 'working on it');
    assert.equal(streaming.cleanContent, '');
    assert.equal(streaming.thinkingStreaming, true);
  });

  it('parses markdown, code, diff, callout, and clarification blocks cleanly without leaking raw JSON', () => {
    const content = [
      'Summary intro.',
      '',
      '> [!WARNING] Watch out',
      '> Check lease locks before editing.',
      '',
      '```go',
      'fmt.Println("hi")',
      '```',
      '',
      '```diff',
      '-old',
      '+new',
      '```',
      '',
      '```tether-clarify',
      '{"questions":[{"question":"Target?","options":[{"id":"a","label":"Web"}]}]}',
      '```',
    ].join('\n');

    const blocks = parseResponseBlocks({ content, reasoning: 'checked files' });
    assert.deepEqual(
      blocks.map((b) => b.type),
      ['thinking', 'markdown', 'callout', 'code', 'diff', 'clarification']
    );
    const codeBlk = blocks.find((b) => b.type === 'code');
    assert.ok(codeBlk && codeBlk.type === 'code' && codeBlk.lang === 'go');
    const diffBlk = blocks.find((b) => b.type === 'diff');
    assert.ok(diffBlk && diffBlk.type === 'diff' && diffBlk.diff.includes('+new'));
  });
});
