import type { ReactNode } from 'react'

// Markdown renders the subset a diagnosis uses (paragraphs, bullet and
// numbered lists, bold, inline code and code blocks) as elements, never as
// HTML: the text comes from a model that read the service's logs.
export function Markdown({ text }: { text: string }) {
  const blocks: ReactNode[] = []
  const lines = text.replace(/\r\n/g, '\n').split('\n')
  let i = 0
  while (i < lines.length) {
    const line = lines[i]
    if (line.trim() === '') {
      i++
      continue
    }
    if (line.trimStart().startsWith('```')) {
      const body: string[] = []
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith('```')) body.push(lines[i++])
      i++
      blocks.push(<pre key={blocks.length} className="overflow-auto rounded-lg border border-line bg-canvas p-2.5 font-mono text-xs text-zinc-300">{body.join('\n')}</pre>)
      continue
    }
    const bullet = /^\s*[-*]\s+/
    const numbered = /^\s*\d+[.)]\s+/
    if (bullet.test(line) || numbered.test(line)) {
      const re = bullet.test(line) ? bullet : numbered
      const items: string[] = []
      while (i < lines.length && (re.test(lines[i]) || (/^\s{2,}\S/.test(lines[i]) && items.length > 0))) {
        if (re.test(lines[i])) items.push(lines[i].replace(re, ''))
        else items[items.length - 1] += ' ' + lines[i].trim()
        i++
      }
      const List = re === bullet ? 'ul' : 'ol'
      blocks.push(
        <List key={blocks.length} className={`space-y-1 pl-5 ${List === 'ul' ? 'list-disc' : 'list-decimal'} marker:text-zinc-600`}>
          {items.map((t, j) => <li key={j}>{inline(t)}</li>)}
        </List>,
      )
      continue
    }
    const para: string[] = []
    while (i < lines.length && lines[i].trim() !== '' && !bullet.test(lines[i]) && !numbered.test(lines[i]) && !lines[i].trimStart().startsWith('```')) {
      para.push(lines[i++].replace(/^#+\s*/, ''))
    }
    blocks.push(<p key={blocks.length}>{inline(para.join(' '))}</p>)
  }
  return <div className="space-y-2.5 text-sm leading-relaxed text-zinc-300">{blocks}</div>
}

// inline renders **bold** and `code` within a line.
function inline(text: string): ReactNode[] {
  const out: ReactNode[] = []
  const re = /(\*\*[^*]+\*\*|`[^`]+`)/g
  let last = 0
  for (const m of text.matchAll(re)) {
    if (m.index > last) out.push(text.slice(last, m.index))
    const t = m[0]
    out.push(t.startsWith('**')
      ? <strong key={m.index} className="font-semibold text-zinc-100">{inline(t.slice(2, -2))}</strong>
      : <code key={m.index} className="rounded bg-raised px-1 py-0.5 font-mono text-[0.85em] text-zinc-200">{t.slice(1, -1)}</code>)
    last = m.index + t.length
  }
  if (last < text.length) out.push(text.slice(last))
  return out
}
