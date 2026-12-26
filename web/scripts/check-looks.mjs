// Checks that text can be read in every look, dark and light, with every
// accent on offer: 4.5 to 1 for text, 3 to 1 for marks.
import { accents, contrast, looks, varsOf } from '../src/looks.ts'

let bad = 0
let n = 0
const need = (where, what, a, b, least) => {
  n++
  const c = contrast(a, b)
  if (c < least) { bad++; console.log(`${where}: ${what} is ${c.toFixed(2)}, needs ${least}`) }
}
for (const look of looks) for (const mode of ['dark', 'light']) for (const accent of [undefined, ...accents]) {
  const v = varsOf(look.id, mode, accent)
  const s = look[mode]
  const where = `${look.name} ${mode}${accent ? ` with ${accent}` : ''}`
  const a = v['--color-accent'] ?? s.accent
  need(where, 'an accent on a card', a, s.panel, 3)
  if (v['--color-accent-ink']) need(where, 'text on a button', v['--color-accent-ink'], a, 4.5)
  for (const on of [s.canvas, s.panel, s.raised]) {
    if (v['--color-accent-strong']) need(where, 'accent text', v['--color-accent-strong'], on, 4.5)
    if (accent) continue
    need(where, 'text', s.text, on, 7)
    for (const k of ['zinc-200', 'zinc-300', 'zinc-400', 'zinc-500', 'emerald-300', 'sky-300', 'amber-300', 'rose-300', 'red-400']) if (v[`--color-${k}`]) need(where, k, v[`--color-${k}`], on, look.sharp ? 7 : 4.5)
    if (v['--color-zinc-600']) need(where, 'zinc-600', v['--color-zinc-600'], on, 3)
  }
  for (const k of ['1', '2', 'warn', 'bad', 'calm']) if (v[`--chart-${k}`]) need(where, `chart ${k}`, v[`--chart-${k}`], s.panel, 3)
}
console.log(bad ? `${bad} of ${n} are hard to read.` : `All ${n} can be read, in ${looks.length} looks.`)
process.exit(bad ? 1 : 0)
