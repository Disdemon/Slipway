import { varsOf, type Mode } from './looks'
import { prefs, setPrefs, watchPrefs, type Prefs } from './prefs'

// Puts the look someone chose on the page, and keeps what it worked out for
// public/theme.js, which does the same before the first paint.
export type ThemeChoice = 'system' | 'light' | 'dark'

const media = window.matchMedia('(prefers-color-scheme: light)')
const root = document.documentElement

/** modeOf is whether the page is light or dark now. */
export const modeOf = (p: Prefs): Mode => p.mode ?? (media.matches ? 'light' : 'dark')

export const setTheme = (choice: ThemeChoice) => setPrefs({ mode: choice === 'system' ? undefined : choice })

const between = (v: unknown, least: number, most: number) => (typeof v === 'number' && v >= least && v <= most ? v : 100)

// sizesOf are the text and the room around things. Every length in the
// dashboard is made of these two.
const sizesOf = (p: Prefs) => ({
  'font-size': between(p.size, 80, 150) === 100 ? '' : `${p.size}%`,
  '--spacing': between(p.space, 70, 140) === 100 ? '' : `${(0.25 * p.space!) / 100}rem`,
})

let put: string[] = []

function apply() {
  const p = prefs()
  const vars = { dark: varsOf(p.look, 'dark', p.accent), light: varsOf(p.look, 'light', p.accent) }
  const sizes = sizesOf(p)
  const mode = modeOf(p)
  root.dataset.theme = mode
  const now = { ...vars[mode], ...sizes }
  for (const k of put) if (!(k in now)) root.style.removeProperty(k)
  for (const [k, v] of Object.entries(now)) root.style.setProperty(k, v)
  put = Object.keys(now)
  try {
    localStorage.setItem('slipway.paint', JSON.stringify({ mode: p.mode, ...vars, sizes }))
  } catch {
    // Storage is off: the next page starts out in Slipway's own look.
  }
}

media.addEventListener('change', apply)
watchPrefs(apply)
// What public/theme.js put there may be of a version before this one.
put = Array.from(root.style)
apply()
