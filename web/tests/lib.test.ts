import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  applyMentionReplacement,
  filterMountFiles,
  filterSlashCommands,
  parseComposerTrigger,
} from '../src/lib/autocomplete.js';
import { extractClarificationQuestions, renderMarkdown } from '../src/lib/markdown.js';
import { isDestructiveCommandText } from '../src/lib/safety.js';
import { groupTimelineEntries } from '../src/lib/timeline.js';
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
    }
  });
});
