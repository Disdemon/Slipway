// Finding words in a log of many thousand lines.

// The colour codes programs print for a terminal say nothing in a browser.
// eslint-disable-next-line no-control-regex
const ansi = /\u001b\[[0-9;?]*[A-Za-z]/g
export const plainLog = (log: string) => log.replace(ansi, '')

// matches are where the words are, whatever their case, up to max of them.
export function matches(log: string, words: string, max = 1000): [from: number, to: number][] {
  const q = words.trim()
  if (!q) return []
  const out: [number, number][] = []
  for (const m of log.matchAll(new RegExp(q.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'gi'))) {
    out.push([m.index, m.index + m[0].length])
    if (out.length === max) break
  }
  return out
}

// step is the match after or before one, and goes round.
export const step = (at: number, by: 1 | -1, of: number) => (of ? (at + by + of) % of : 0)
