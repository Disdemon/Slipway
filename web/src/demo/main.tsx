import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { api } from '../api'
import { App } from '../App'
import { toastNote } from '../ui'
import '../index.css'
import { setTheme } from '../theme'
import './demo.css'
import { demo, refuse } from './api'
import { Bar } from './Bar'
import { Events, Terminal } from './live'
import { changed } from './sim'

// The dashboard as the website shows it (ADR-093): the same screens, with
// every call answered here from made-up data. It has no server, and the
// page's own policy keeps it from asking one.

type Call = (...a: unknown[]) => unknown
const writes = /^(add|set|unset|save|remove|delete|disable|create|update|change[A-Z]|deployC|deployT|discard|copy|redeploy|rollback|start|scale|stop|moveS|cleanUp|put|duplicate|wake|backupNow|drillNow|restore|run|readInbox|decide|reset|revoke|install|check[A-Z]|prune|new[A-Z]|clear|apply|upload)/
const atOnce = ['templateLogo', 'backupArchive']

const calls = api as unknown as Record<string, Call>
const answers = demo as Record<string, Call | undefined>
for (const name of Object.keys(calls)) {
  const answer = answers[name] ?? (() => {
    // A screen that opens must have its answers: scripts/check-demo.mjs of the
    // site opens them all.
    if (!writes.test(name)) console.error(`the demo has no answer for ${name}`)
    refuse()
  })
  calls[name] = atOnce.includes(name) ? answer : async (...a: unknown[]) => {
    if (!writes.test(name)) return copy(await answer(...a))
    // As long as a server nearby takes.
    await new Promise((r) => setTimeout(r, 250))
    const out = copy(await answer(...a))
    changed()
    return out
  }
}
// What the screens get must not change under them, as an answer never does.
const copy = (v: unknown) => (v instanceof Blob ? v : structuredClone(v))

Object.assign(window, { EventSource: Events, WebSocket: Terminal })

// Light or dark as the reader chose on the website.
const chosen = localStorage.getItem('starlight-theme')
if (chosen === 'light' || chosen === 'dark') setTheme(chosen)

// The demo starts over at each visit, and what moved in with it.
localStorage.removeItem('dokforge.movein')

// Addresses in the made-up world lead nowhere.
function madeUp(address: string): string {
  const u = new URL(address, window.location.href)
  if (/(^|\.)example\.(com|net|org)$|\.sslip\.io$/.test(u.hostname)) return `${u.hostname} is made up. On your own server this opens your app.`
  if (u.hostname === 'github.com' && /^\/(acme|apps)\//.test(u.pathname)) return 'This repository is made up. On your own server this opens yours.'
  if (u.origin === window.location.origin && !u.pathname.startsWith(import.meta.env.BASE_URL.replace(/demo\/$/, ''))) return 'This is left out of the demo. On your own server it works.'
  return ''
}
const stop = (e: MouseEvent) => {
  const a = (e.target as Element | null)?.closest?.('a[href]') as HTMLAnchorElement | null
  const why = a && madeUp(a.href)
  if (!why) return
  e.preventDefault()
  e.stopPropagation()
  toastNote(why)
}
document.addEventListener('click', stop, true)
document.addEventListener('auxclick', stop, true)
const open = window.open.bind(window)
window.open = (to, ...rest) => {
  const why = madeUp(String(to))
  if (!why) return open(to, ...rest)
  toastNote(why)
  return null
}

// The site's page for what is not there sends a page of the demo here, with
// its path.
const to = new URLSearchParams(window.location.search).get('to')
if (to) window.history.replaceState(null, '', import.meta.env.BASE_URL + to.replace(/^\/+/, '') + window.location.hash)

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <Bar />
    <App />
  </StrictMode>,
)
