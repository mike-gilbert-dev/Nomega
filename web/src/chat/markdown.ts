// A small Markdown renderer for chat answers: paragraphs, headings, lists,
// code, tables, bold and italics. Everything the model writes is
// HTML-escaped first, and only the tags created here are added, so the
// result is safe to use with {@html}. Links and images are left as text:
// the library is offline, and a model shouldn't be able to make the page
// load anything.

const escapeHtml = (s: string) =>
  s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

function inline(text: string): string {
  // Code spans first, so their contents aren't formatted.
  return escapeHtml(text)
    .split(/(`[^`]+`)/)
    .map((part) =>
      part.startsWith('`') && part.endsWith('`') && part.length > 2
        ? `<code class="bg-muted rounded px-1 py-0.5 font-mono text-[0.9em]">${part.slice(1, -1)}</code>`
        : part
            .replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>')
            .replace(/__(.+?)__/g, '<strong>$1</strong>')
            .replace(/(^|[^*\w])\*(?!\s)(.+?)\*(?!\w)/g, '$1<em>$2</em>')
            .replace(/(^|[^_\w])_(?!\s)(.+?)_(?!\w)/g, '$1<em>$2</em>'),
    )
    .join('');
}

const bullet = /^(\s*)[-*+]\s+(.*)$/;
const numbered = /^(\s*)\d+[.)]\s+(.*)$/;
const heading = /^(#{1,6})\s+(.*)$/;
const tableRow = /^\s*\|.*\|\s*$/;
const tableRule = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;
const cells = (row: string) =>
  row
    .trim()
    .replace(/^\||\|$/g, '')
    .split('|')
    .map((c) => c.trim());

export function renderMarkdown(src: string): string {
  const lines = src.replace(/\r\n?/g, '\n').split('\n');
  const out: string[] = [];
  let para: string[] = [];
  let list: { tag: 'ul' | 'ol'; items: string[] } | null = null;

  const flushPara = () => {
    if (para.length) out.push(`<p>${para.map(inline).join('<br>')}</p>`);
    para = [];
  };
  const flushList = () => {
    if (list) {
      const cls = list.tag === 'ul' ? 'list-disc' : 'list-decimal';
      out.push(`<${list.tag} class="${cls} space-y-1 pl-5">${list.items.map((i) => `<li>${i}</li>`).join('')}</${list.tag}>`);
    }
    list = null;
  };
  const flush = () => {
    flushPara();
    flushList();
  };

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];

    if (/^\s*```/.test(line)) {
      flush();
      const code: string[] = [];
      while (++i < lines.length && !/^\s*```/.test(lines[i])) code.push(lines[i]);
      out.push(`<pre class="bg-muted overflow-x-auto rounded-md p-3 text-xs"><code>${escapeHtml(code.join('\n'))}</code></pre>`);
      continue;
    }

    if (tableRow.test(line) && i + 1 < lines.length && tableRule.test(lines[i + 1])) {
      flush();
      const head = cells(line);
      const rows: string[][] = [];
      for (i += 2; i < lines.length && tableRow.test(lines[i]); i++) rows.push(cells(lines[i]));
      i--;
      out.push(
        '<div class="overflow-x-auto"><table class="w-full border-collapse text-left text-xs">' +
          `<thead><tr>${head.map((c) => `<th class="border-b px-2 py-1 font-semibold">${inline(c)}</th>`).join('')}</tr></thead>` +
          `<tbody>${rows.map((r) => `<tr>${r.map((c) => `<td class="border-b px-2 py-1 align-top">${inline(c)}</td>`).join('')}</tr>`).join('')}</tbody>` +
          '</table></div>',
      );
      continue;
    }

    const h = heading.exec(line);
    if (h) {
      flush();
      out.push(`<p class="font-semibold">${inline(h[2])}</p>`);
      continue;
    }

    const b = bullet.exec(line) ?? numbered.exec(line);
    if (b && !/^\s*[-*_]{3,}\s*$/.test(line)) {
      flushPara();
      // Nested items are shown indented under the item above, so they don't
      // throw off its numbering.
      if (list && b[1].length >= 2) {
        const marker = bullet.test(line) ? '•' : (/^\s*(\d+)/.exec(line)?.[1] ?? '') + '.';
        list.items[list.items.length - 1] += `<span class="ml-2 block">${marker} ${inline(b[2])}</span>`;
        continue;
      }
      const tag = bullet.test(line) ? 'ul' : 'ol';
      if (list && list.tag !== tag) flushList();
      if (!list) list = { tag, items: [] };
      list.items.push(inline(b[2]));
      continue;
    }

    if (/^\s*([-*_])\s*\1\s*\1[\s\-*_]*$/.test(line)) {
      flush();
      out.push('<hr class="my-2">');
      continue;
    }

    if (line.trim() === '') {
      flush();
      continue;
    }

    // A continuation line of a list item belongs to it.
    if (list && /^\s{2,}\S/.test(line)) {
      list.items[list.items.length - 1] += '<br>' + inline(line.trim());
      continue;
    }
    flushList();
    para.push(line);
  }
  flush();
  return out.join('');
}
