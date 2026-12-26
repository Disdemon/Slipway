import { useSyncExternalStore } from 'react'

// How someone likes the dashboard to be laid out, remembered in this browser.
export type Prefs = {
  // panelWidth is the service panel's, in pixels; unset, it follows the window.
  panelWidth?: number
  // panelFull opens services as a full page instead of beside the map.
  panelFull?: boolean
}

const KEY = 'slipway.prefs'

function read(): Prefs {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(KEY) ?? '{}')
    return v && typeof v === 'object' && !Array.isArray(v) ? v : {}
  } catch {
    return {}
  }
}

let now = read()
const watchers = new Set<() => void>()
const changed = () => watchers.forEach((f) => f())

export function setPrefs(change: Partial<Prefs>) {
  now = { ...now, ...change }
  try {
    localStorage.setItem(KEY, JSON.stringify(now))
  } catch {
    // Storage is off: it lasts until the page reloads.
  }
  changed()
}

// Another tab changed them.
window.addEventListener('storage', (e) => {
  if (e.key !== KEY) return
  now = read()
  changed()
})

export const usePrefs = () => useSyncExternalStore((f) => {
  watchers.add(f)
  return () => watchers.delete(f)
}, () => now)
