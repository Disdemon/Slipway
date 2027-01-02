import { useSyncExternalStore } from 'react'
import type { Brand } from './api'
import { Mark } from './ui'

// The name and logo the team gave its dashboard, and the look members start
// with (ADR-096). It comes with the session, and this browser keeps it, so
// the page starts out right.
const KEY = 'dokforge.brand'

function read(): Brand {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(KEY) ?? '{}')
    return v && typeof v === 'object' ? v : {}
  } catch {
    return {}
  }
}

let now = read()
const watchers = new Set<() => void>()

export const brand = () => now
export const watchBrand = (f: () => void) => {
  watchers.add(f)
  return () => { watchers.delete(f) }
}

const logoOf = (b: Brand) => b.logo && (b.logo.startsWith('blob:') ? b.logo : `/api/v1/brand/logo?v=${b.logo}`)

export function keepBrand(b: Brand = {}) {
  if (JSON.stringify(b) === JSON.stringify(now)) return
  now = b
  try {
    localStorage.setItem(KEY, JSON.stringify(b))
  } catch {
    // Storage is off: the next page starts out as DokForge.
  }
  tab()
  watchers.forEach((f) => f())
}

// tab puts them on the browser's tab.
const icon = document.querySelector<HTMLLinkElement>('link[rel=icon]')
const usual = icon && { href: icon.href, type: icon.type }
let where = ''
function tab() {
  const name = now.name || 'DokForge'
  document.title = !where ? name : where.endsWith(name) ? where : `${where} · ${name}`
  if (!icon || !usual) return
  const logo = logoOf(now)
  icon.type = logo ? '' : usual.type
  icon.href = logo || usual.href
}
tab()

/** nameTab says what the page shows, before the dashboard's name. */
export function nameTab(page: string) {
  where = page
  tab()
}

export const useBrand = () => useSyncExternalStore(watchBrand, brand)

/** useName is what the dashboard is called. */
export const useName = () => useBrand().name || 'DokForge'

export function BrandMark({ b }: { b?: Brand }) {
  const theirs = useBrand()
  const logo = logoOf(b ?? theirs)
  return logo ? <img src={logo} alt="" className="h-7 max-w-16 shrink-0 rounded-md object-contain" /> : <Mark />
}
