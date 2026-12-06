import type { ClarificationQuestion } from './types.js';

function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function splitTableRow(line: string): string[] {
  let trimmed = line.trim();
  if (trimmed.startsWith('|')) trimmed = trimmed.slice(1);
  if (trimmed.endsWith('|')) trimmed = trimmed.slice(0, -1);
  return trimmed.split('|').map((cell) => cell.trim());
}

function isTableSeparator(line: string): boolean {
  const trimmed = line.trim();
  if (!trimmed.includes('|')) return false;
  const cells = splitTableRow(trimmed);
  return cells.length > 0 && cells.every((c) => /^:?-{3,}:?$/.test(c));
}

function renderInline(raw: string, nonce: string): string {
  let s = escapeHtml(raw);
  const codeTokens: string[] = [];
  s = s.replace(/`([^`\n]+)`/g, (_m, inner: string) => {
    const idx = codeTokens.length;
    codeTokens.push(`<code class="inline-code">${inner}</code>`);
    return `${nonce}CODE${idx}${nonce}`;
  });

  s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_m, label: string, url: string) => {
    return `<a href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`;
  });

  s = s.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');

  return s.split(`${nonce}CODE`).map((part, idx) => {
    if (idx === 0) return part;
    const end = part.indexOf(nonce);
    if (end === -1) return `${nonce}CODE${part}`;
    const tokIdx = Number(part.slice(0, end));
    return `${codeTokens[tokIdx] ?? ''}${part.slice(end + nonce.length)}`;
  }).join('');
}

export function renderMarkdown(markdown: string): string {
  if (!markdown) return '';
  let src = markdown.replace(/\r\n/g, '\n');

  // Collision-safe per-call token prefix (never occurs inside user/LLM text).
  let nonce = '__TMD_';
  while (src.includes(nonce)) {
    nonce += 'X';
  }
  nonce += '__';

  const blocks: string[] = [];
  const pushCodeBlock = (lang: string, code: string) => {
    const idx = blocks.length;
    const safeLang = escapeHtml(lang || 'text');
    const safeCode = escapeHtml(code.replace(/\n$/, ''));
    blocks.push(
      `<div class="code-block"><div class="code-head"><span>${safeLang}</span></div><pre><code>${safeCode}</code></pre></div>`
    );
    return `\n${nonce}BLOCK${idx}${nonce}\n`;
  };

  // Closed fenced code blocks first
  src = src.replace(/```([^\n`]*)\n([\s\S]*?)```/g, (_m, lang: string, code: string) =>
    pushCodeBlock(lang.trim(), code)
  );

  // Trailing unclosed fenced code block during live SSE streaming
  src = src.replace(/```([^\n`]*)\n([\s\S]*)$/, (_m, lang: string, code: string) =>
    pushCodeBlock(lang.trim(), code)
  );

  const lines = src.split('\n');
  const out: string[] = [];
  let inList: 'ul' | 'ol' | null = null;
  let para: string[] = [];

  const flushPara = () => {
    if (para.length > 0) {
      out.push(`<p>${renderInline(para.join(' '), nonce)}</p>`);
      para = [];
    }
  };
  const closeList = () => {
    if (inList) {
      out.push(`</${inList}>`);
      inList = null;
    }
  };

  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim();
    if (trimmed.startsWith(`${nonce}BLOCK`) && trimmed.endsWith(nonce)) {
      const numStr = trimmed.slice(`${nonce}BLOCK`.length, -nonce.length);
      if (/^\d+$/.test(numStr)) {
        flushPara();
        closeList();
        out.push(blocks[Number(numStr)] ?? '');
        continue;
      }
    }
    if (trimmed === '') {
      flushPara();
      closeList();
      continue;
    }

    // GFM Markdown table: header row followed by | --- | --- | separator
    if (trimmed.includes('|') && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
      flushPara();
      closeList();
      const headers = splitTableRow(trimmed);
      i += 2; // Skip separator line; loop will read data rows starting here
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim().includes('|')) {
        rows.push(splitTableRow(lines[i]));
        i++;
      }
      i--; // Step back so outer loop increments to next unread line
      const thead = `<thead><tr>${headers.map((h) => `<th>${renderInline(h, nonce)}</th>`).join('')}</tr></thead>`;
      const tbody = rows.length
        ? `<tbody>${rows
            .map(
              (r) =>
                `<tr>${headers.map((_h, col) => `<td>${renderInline(r[col] ?? '', nonce)}</td>`).join('')}</tr>`
            )
            .join('')}</tbody>`
        : '';
      out.push(`<div class="md-table-wrap"><table>${thead}${tbody}</table></div>`);
      continue;
    }

    const heading = trimmed.match(/^(#{1,4})\s+(.+)$/);
    if (heading) {
      flushPara();
      closeList();
      const lvl = heading[1].length;
      out.push(`<h${lvl}>${renderInline(heading[2], nonce)}</h${lvl}>`);
      continue;
    }
    if (trimmed.startsWith('> ')) {
      flushPara();
      closeList();
      out.push(`<blockquote>${renderInline(trimmed.slice(2), nonce)}</blockquote>`);
      continue;
    }
    const ulMatch = trimmed.match(/^[-*]\s+(.+)$/);
    if (ulMatch) {
      flushPara();
      if (inList !== 'ul') {
        closeList();
        out.push('<ul>');
        inList = 'ul';
      }
      out.push(`<li>${renderInline(ulMatch[1], nonce)}</li>`);
      continue;
    }
    const olMatch = trimmed.match(/^\d+\.\s+(.+)$/);
    if (olMatch) {
      flushPara();
      if (inList !== 'ol') {
        closeList();
        out.push('<ol>');
        inList = 'ol';
      }
      out.push(`<li>${renderInline(olMatch[1], nonce)}</li>`);
      continue;
    }
    closeList();
    para.push(trimmed);
  }
  flushPara();
  closeList();
  return out.join('');
}

// Extracts structured Plan Clarification cards from fenced JSON / tether-clarify blocks
export function extractClarificationQuestions(text: string): ClarificationQuestion[] {
  if (!text || (!text.includes('"options"') && !text.includes('"questions"'))) {
    return [];
  }
  const found: ClarificationQuestion[] = [];
  const fenceRe = /```(?:tether-clarify|clarification|json)?\n([\s\S]*?)```/g;
  let match: RegExpExecArray | null;
  while ((match = fenceRe.exec(text)) !== null) {
    const raw = match[1].trim();
    if (!raw.startsWith('{') && !raw.startsWith('[')) continue;
    try {
      const parsed = JSON.parse(raw) as unknown;
      const list = Array.isArray(parsed)
        ? parsed
        : parsed && typeof parsed === 'object' && Array.isArray((parsed as { questions?: unknown[] }).questions)
          ? (parsed as { questions: unknown[] }).questions
          : [];
      for (let i = 0; i < list.length; i++) {
        const q = list[i] as Partial<ClarificationQuestion>;
        if (q && typeof q.question === 'string' && Array.isArray(q.options) && q.options.length > 0) {
          found.push({
            id: q.id || `q-${i + 1}`,
            question: q.question,
            options: q.options.map((o, j) => ({
              id: o.id || `opt-${j + 1}`,
              label: o.label || String(o.id ?? `Option ${j + 1}`),
              description: o.description,
              recommended: Boolean(o.recommended),
            })),
            allow_freeform: q.allow_freeform ?? true,
            selected_id: q.selected_id,
            freeform_answer: q.freeform_answer,
          });
        }
      }
    } catch {
      // Ignore non-clarification JSON blocks
    }
  }
  return found;
}
