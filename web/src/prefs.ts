import { useSyncExternalStore } from 'react'
import { api } from './api'
import type { HomePanel } from './home'
import type { ListColumn } from './pages/ServiceList'
import type { ProjectPrefs } from './projects'

// How someone likes the dashboard (ADR-095). It is kept on their account, so
// it follows them, and in this browser, so the page starts out right.
export type Prefs = {
  mode?: 'light' | 'dark' // unset, it follows the system
  look?: string // one of looks.ts; unset, DokForge's own
  accent?: string // #rrggbb instead of the look's
  size?: number // text, in percent
  space?: number // the room around things, in percent
  // views is how a project's apps are shown; unset, on the map.
  views?: Record<string, 'cards' | 'list'>
  // list is how lists of apps are sorted, and the columns taken out of them.
  list?: { by?: ListColumn; down?: boolean; hide?: ListColumn[] }
  // saved are the filters kept on the page with everything.
  saved?: { name: string; to: string }[]
  projects?: ProjectPrefs // their order and colors; see projects.ts
  home?: HomePanel[] // how Home is arranged; see home.ts
  // logColumns are the columns somebody chose for the logs of an app or an
  // environment; without them the page chooses.
  logColumns?: Record<string, string[]>
  clock?: 12 | 24 // unset, as the browser has it
  // panelWidth is the service panel's, in pixels; unset, it follows the window.
  panelWidth?: number
  // panelFull opens services as a full page instead of beside the map.
  panelFull?: boolean
}

// These are of a screen, not of a person.
const ofScreen: (keyof Prefs)[] = ['panelWidth', 'panelFull']

const KEY = 'dokforge.prefs'

function read(): Prefs {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(KEY) ?? '{}')
    const p: Prefs = v && typeof v === 'object' && !Array.isArray(v) ? v : {}
    // Before there were looks, light or dark was kept by itself.
    const old = localStorage.getItem('dokforge.theme')
    if (old === 'light' || old === 'dark') p.mode ??= old
    localStorage.removeItem('dokforge.theme')
    return p
  } catch {
    return {}
  }
}

let now = read()
const watchers = new Set<() => void>()
const changed = () => watchers.forEach((f) => f())

function keep(next: Prefs) {
  now = next
  try {
    localStorage.setItem(KEY, JSON.stringify(now))
  } catch {
    // Storage is off: it lasts until the page reloads.
  }
  changed()
}

// What still has to reach the account; null takes one away. signedIn says
// there is an account to reach.
let waiting: Record<string, unknown> = {}
let timer: number | undefined
let signedIn = false

async function send() {
  const change = waiting
  waiting = {}
  if (!signedIn || Object.keys(change).length === 0) return
  try {
    await api.changePrefs(change)
  } catch {
    // It holds in this browser, and goes along with the next change.
    waiting = { ...change, ...waiting }
  }
}

export function setPrefs(change: Partial<Prefs>) {
  keep(JSON.parse(JSON.stringify({ ...now, ...change })) as Prefs)
  for (const [k, v] of Object.entries(change)) if (!ofScreen.includes(k as keyof Prefs)) waiting[k] = v ?? null
  window.clearTimeout(timer)
  timer = window.setTimeout(() => void send(), 400)
}

// loadPrefs takes over what the account has, for who just signed in. An
// account that has nothing yet gets what this browser had.
export async function loadPrefs() {
  const theirs = await api.prefs().catch(() => undefined)
  if (!theirs) return
  signedIn = true
  const mine = Object.fromEntries(Object.entries(now).filter(([k]) => ofScreen.includes(k as keyof Prefs)))
  if (Object.keys(theirs).length) keep({ ...theirs, ...mine })
  else {
    waiting = Object.fromEntries(Object.entries(now).filter(([k]) => !ofScreen.includes(k as keyof Prefs)))
    void send()
  }
}

// Another tab changed them.
window.addEventListener('storage', (e) => {
  if (e.key !== KEY) return
  now = read()
  changed()
})

export const prefs = () => now
export const watchPrefs = (f: () => void) => {
  watchers.add(f)
  return () => { watchers.delete(f) }
}
export const usePrefs = () => useSyncExternalStore(watchPrefs, prefs)
