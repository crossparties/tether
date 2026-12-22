import { extractClarificationQuestions, renderMarkdown } from './markdown.js';
import type { ClarificationQuestion } from './types.js';

export type CalloutTone = 'note' | 'tip' | 'important' | 'warning' | 'caution';

export type ResponseBlock =
  | { type: 'thinking'; text: string; streaming?: boolean }
  | { type: 'markdown'; html: string; raw: string }
  | { type: 'code'; lang: string; code: string; streaming?: boolean }
  | { type: 'diff'; diff: string }
  | { type: 'callout'; tone: CalloutTone; title: string; html: string }
  | { type: 'clarification'; questions: ClarificationQuestion[] }
  | { type: 'media'; kind: 'image' | 'artifact'; url: string; alt?: string; title?: string; mime?: string };

const THINK_CLOSED_RE = /<think>([\s\S]*?)<\/think>/gi;
const THINK_OPEN_RE = /<think>([\s\S]*)$/i;
const CALLOUT_START_RE = /^>\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*(.*)$/i;

/**
 * Extracts inline `<think>...</think>` blocks (used by Ollama DeepSeek-R1, Qwen QwQ,
 * and several OpenRouter models) alongside explicit `reasoning_content`.
 */
export function extractInlineThinking(
  rawContent: string,
  explicitReasoning = '',
  streaming = false
): { thinking: string; thinkingStreaming: boolean; cleanContent: string } {
  const parts: string[] = [];
  if (explicitReasoning && explicitReasoning.trim()) {
    parts.push(explicitReasoning.trim());
  }

  let body = rawContent || '';
  let thinkingStreaming = streaming && Boolean(explicitReasoning) && body.trim() === '';

  if (body.includes('<think>') || body.includes('<THINK>')) {
    body = body.replace(THINK_CLOSED_RE, (_m, inner: string) => {
      const t = inner.trim();
      if (t) parts.push(t);
      return '\n';
    });
    const openMatch = body.match(THINK_OPEN_RE);
    if (openMatch) {
      const t = openMatch[1].trim();
      if (t) parts.push(t);
      body = body.slice(0, openMatch.index ?? body.length);
      thinkingStreaming = streaming;
    }
  }

  return {
    thinking: parts.join('\n\n'),
    thinkingStreaming,
    cleanContent: body.trim(),
  };
}

function splitMarkdownAndCallouts(chunk: string): ResponseBlock[] {
  if (!chunk.trim()) return [];
  const lines = chunk.replace(/\r\n/g, '\n').split('\n');
  const out: ResponseBlock[] = [];
  let buf: string[] = [];

  const flushBuf = () => {
    const raw = buf.join('\n').trim();
    buf = [];
    if (!raw) return;
    out.push({ type: 'markdown', raw, html: renderMarkdown(raw) });
  };

  for (let i = 0; i < lines.length; i++) {
    const m = lines[i].trim().match(CALLOUT_START_RE);
    if (!m) {
      buf.push(lines[i]);
      continue;
    }
    flushBuf();
    const tone = m[1].toLowerCase() as CalloutTone;
    const title = (m[2] || m[1]).trim();
    const bodyLines: string[] = [];
    while (i + 1 < lines.length && lines[i + 1].trim().startsWith('>')) {
      i++;
      bodyLines.push(lines[i].trim().replace(/^>\s?/, ''));
    }
    const bodyText = bodyLines.join('\n').trim();
    out.push({
      type: 'callout',
      tone,
      title,
      html: renderMarkdown(bodyText || title),
    });
  }
  flushBuf();
  return out;
}

/**
 * Normalizes any model's assistant output (markdown, fenced code/diff, `<think>` / `reasoning_content`,
 * GFM callouts, and `tether-clarify` payloads) into composable typed ResponseBlocks.
 */
export function parseResponseBlocks(opts: {
  content: string;
  reasoning?: string;
  clarifications?: ClarificationQuestion[];
  streaming?: boolean;
}): ResponseBlock[] {
  const blocks: ResponseBlock[] = [];
  const { thinking, thinkingStreaming, cleanContent } = extractInlineThinking(
    opts.content || '',
    opts.reasoning || '',
    Boolean(opts.streaming)
  );

  if (thinking) {
    blocks.push({ type: 'thinking', text: thinking, streaming: thinkingStreaming });
  }

  let parsedClarifications: ClarificationQuestion[] = [];
  const src = cleanContent.replace(/\r\n/g, '\n');

  // Split by fenced code blocks (closed or trailing unclosed while streaming)
  const fenceRe = /```([^\n`]*)\n([\s\S]*?)(?:```|$)/g;
  let lastIdx = 0;
  let match: RegExpExecArray | null;

  while ((match = fenceRe.exec(src)) !== null) {
    const full = match[0];
    const start = match.index;
    const lang = (match[1] || '').trim().toLowerCase();
    const body = match[2] || '';
    const isClosed = full.endsWith('```') && full.length >= 6;

    if (start > lastIdx) {
      blocks.push(...splitMarkdownAndCallouts(src.slice(lastIdx, start)));
    }

    if (lang === 'tether-clarify' || lang === 'clarification') {
      const qs = extractClarificationQuestions(full);
      if (qs.length > 0) {
        parsedClarifications = [...parsedClarifications, ...qs];
      } else if (!opts.streaming) {
        blocks.push({ type: 'code', lang: lang || 'json', code: body.replace(/\n$/, ''), streaming: !isClosed });
      }
    } else if (lang === 'diff' || lang === 'patch') {
      const trimmedDiff = body.replace(/\n$/, '');
      if (trimmedDiff) {
        blocks.push({ type: 'diff', diff: trimmedDiff });
      }
    } else {
      blocks.push({
        type: 'code',
        lang: lang || 'text',
        code: body.replace(/\n$/, ''),
        streaming: !isClosed && Boolean(opts.streaming),
      });
    }

    lastIdx = start + full.length;
  }

  if (lastIdx < src.length) {
    blocks.push(...splitMarkdownAndCallouts(src.slice(lastIdx)));
  }

  const finalClarifications =
    parsedClarifications.length > 0 ? parsedClarifications : (opts.clarifications ?? []);
  if (finalClarifications.length > 0) {
    blocks.push({ type: 'clarification', questions: finalClarifications });
  }

  return blocks;
}
