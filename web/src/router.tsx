import { useEffect, useState, type MouseEvent, type ReactNode } from 'react'
import { dropDrafts, lostAt } from './drafts'

// A small router over the History API: slipd serves index.html for any path.
//
//   /                                         projects
//   /projects/<project>[/<environment>]       the environment's canvas
//   /projects/<project>/<environment>/settings
//   /projects/<project>/<environment>/activity, /logs, /metrics
//   /projects/<project>/<environment>/services/<name>[/<tab>]
//   /marketplace, /marketplace/[<catalogue>/]<app>
//   /everything[/<tab>]?project=&env=&status=&q=
//   /move-in, /servers, /uptime, /alerts, /approvals, /settings, /settings/audit
//
// The older /services/<project>[/<environment>]/<name> paths still work.

// overview is the first page of an app or a database. File storage and what
// runs once have their deployments there.
export type PanelTab = 'overview' | 'deployments' | 'logs' | 'shell' | 'files' | 'cron' | 'metrics' | 'diagnosis' | 'variables' | 'domains' | 'data' | 'database' | 'backups' | 'security' | 'settings'
export type ProjectTab = 'canvas' | 'logs' | 'traces' | 'metrics' | 'settings' | 'activity'

export const everythingTabs = ['apps', 'domains', 'deployments', 'backups'] as const
export type EverythingTab = (typeof everythingTabs)[number]

export type Route =
  | { page: 'projects' }
  | { page: 'servers' }
  | { page: 'everything'; tab: EverythingTab }
  | { page: 'server'; id: string }
  | { page: 'marketplace' }
  | { page: 'move-in' }
  | { page: 'app'; name: string; catalogue: string }
  | { page: 'alerts' }
  | { page: 'uptime' }
  | { page: 'approvals' }
  | { page: 'connect' }
  | { page: 'settings' }
  | { page: 'audit' }
  | { page: 'project'; project: string; env: string; tab: ProjectTab; service?: string; panel: PanelTab; trace?: string }
  | { page: 'notfound' }

const PRODUCTION = 'production'

// base is the path the dashboard is served under: none, as slipd serves it at
// the root of its own domain. The demo on the website has one (ADR-093).
const base = import.meta.env.BASE_URL.replace(/\/$/, '')

// address is what the browser shows for a path of the dashboard, and here the
// path of what it shows now.
export const address = (to: string) => base + to
export const here = () => window.location.pathname.slice(base.length) || '/'

const panelTabs: PanelTab[] = ['overview', 'deployments', 'logs', 'shell', 'files', 'cron', 'metrics', 'diagnosis', 'variables', 'domains', 'data', 'database', 'backups', 'security', 'settings']

export function parse(path: string): Route {
  let parts: string[]
  try {
    parts = path.split('/').filter(Boolean).map(decodeURIComponent)
  } catch {
    return { page: 'notfound' } // such as /projects/50%
  }
  const project = (p: string, env = PRODUCTION, rest: string[] = []): Route => {
    if (rest.length === 0) return { page: 'project', project: p, env, tab: 'canvas', panel: 'overview' }
    if (rest.length === 1 && ['logs', 'traces', 'metrics', 'settings', 'activity'].includes(rest[0])) {
      return { page: 'project', project: p, env, tab: rest[0] as ProjectTab, panel: 'overview' }
    }
    if (rest[0] === 'traces' && rest.length === 2) return { page: 'project', project: p, env, tab: 'traces', panel: 'overview', trace: rest[1] }
    if (rest[0] === 'services' && (rest.length === 2 || (rest.length === 3 && panelTabs.includes(rest[2] as PanelTab)))) {
      return { page: 'project', project: p, env, tab: 'canvas', service: rest[1], panel: (rest[2] as PanelTab) ?? 'overview' }
    }
    return { page: 'notfound' }
  }
  // /login is where a failed single sign-on comes back to (ADR-045).
  if (parts.length === 0 || (parts.length === 1 && parts[0] === 'login')) return { page: 'projects' }
  if (parts[0] === 'everything' && parts.length <= 2) {
    const tab = (parts[1] ?? 'apps') as EverythingTab
    if (everythingTabs.includes(tab)) return { page: 'everything', tab }
  }
  if (parts.length === 1 && parts[0] === 'servers') return { page: 'servers' }
  if (parts.length === 2 && parts[0] === 'servers') return { page: 'server', id: parts[1] }
  if (parts.length === 1 && parts[0] === 'move-in') return { page: 'move-in' }
  if (parts.length === 1 && parts[0] === 'marketplace') return { page: 'marketplace' }
  if (parts[0] === 'marketplace' && parts.length <= 3) return { page: 'app', name: parts[parts.length - 1], catalogue: parts.length === 3 ? parts[1] : '' }
  if (parts.length === 1 && parts[0] === 'alerts') return { page: 'alerts' }
  if (parts.length === 1 && parts[0] === 'uptime') return { page: 'uptime' }
  // /connect is where an AI tool sends its person to sign in (ADR-106).
  if (parts.length === 1 && parts[0] === 'connect') return { page: 'connect' }
  if (parts.length === 1 && parts[0] === 'approvals') return { page: 'approvals' }
  if (parts.length === 2 && parts[0] === 'settings' && parts[1] === 'audit') return { page: 'audit' }
  // /settings/github is where GitHub sends the browser back to.
  if (parts[0] === 'settings' && (parts.length === 1 || (parts.length === 2 && parts[1] === 'github'))) return { page: 'settings' }
  if (parts[0] === 'projects' && parts.length >= 2) return project(parts[1], parts[2], parts.slice(3))
  if (parts[0] === 'services' && parts.length === 3) return project(parts[1], PRODUCTION, ['services', parts[2]])
  if (parts[0] === 'services' && parts.length === 4) return project(parts[1], parts[2], ['services', parts[3]])
  return { page: 'notfound' }
}

const enc = encodeURIComponent

export const projectPath = (project: string, env = PRODUCTION, suffix = '') =>
  `/projects/${enc(project)}/${enc(env || PRODUCTION)}${suffix}`

export const serverPath = (id: string) => `/servers/${enc(id)}`

export const servicePath = (project: string, env: string, name: string, tab?: PanelTab) =>
  projectPath(project, env, `/services/${enc(name)}${tab && tab !== 'overview' ? '/' + tab : ''}`)

// marketPath is an app's page in the marketplace; into, as
// project/environment, is where it is being added.
export const marketPath = (t?: { name: string; catalogue?: string }, into = '') =>
  '/marketplace' + (t ? (t.catalogue ? '/' + enc(t.catalogue) : '') + '/' + enc(t.name) : '') + (into && '?into=' + into.split('/').map(enc).join('/'))

// label names a service for people: project/name in production,
// project/environment/name elsewhere.
export const label = (s: { project: string; environment?: string; name: string }) =>
  s.environment && s.environment !== PRODUCTION ? `${s.project}/${s.environment}/${s.name}` : `${s.project}/${s.name}`

// leave does what leaves the page for another path, and asks first when that
// loses what somebody typed.
export function leave(path: string, go: () => void) {
  const lost = lostAt(path)
  if (!lost.length) return go()
  window.dispatchEvent(new CustomEvent('slipway:leaving', { detail: { lost, go: () => { dropDrafts(path); go() } } }))
}

export function navigate(to: string, { replace = false, keepScroll = false } = {}) {
  if (to === here() + window.location.search) return
  const path = to.split(/[?#]/)[0]
  if (lostAt(path).length) return leave(path, () => navigate(to, { replace, keepScroll }))
  if (replace) window.history.replaceState(null, '', address(to))
  else window.history.pushState(null, '', address(to))
  window.dispatchEvent(new PopStateEvent('popstate'))
  if (!keepScroll) window.scrollTo(0, 0)
}

// The browser's Back has left the page already when it says so. It is put
// back before anything else hears of it, and then asked.
let shown = window.location.href
let been = false
window.addEventListener('popstate', (e) => {
  been = true
  const path = here()
  if (e.isTrusted && lostAt(path).length) {
    e.stopImmediatePropagation()
    window.history.pushState(null, '', shown)
    leave(path, () => window.history.back())
    return
  }
  shown = window.location.href
})

// gone says whether somebody went somewhere since the page was loaded. What
// opens then takes the focus.
export const gone = () => been

export function useRoute(): Route {
  const [path, setPath] = useState(here)
  useEffect(() => {
    const on = () => setPath(here())
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])
  return parse(path)
}

// useSearch is the query of the address, such as ?q=shop.
export function useSearch(): string {
  const [search, setSearch] = useState(window.location.search)
  useEffect(() => {
    const on = () => setSearch(window.location.search)
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])
  return search
}

export function Link({ to, className, children, title, keepScroll, onNavigate, describedBy, current, service }: { describedBy?: string; current?: boolean; service?: string; to: string; className?: string; children: ReactNode; title?: string; keepScroll?: boolean; onNavigate?: () => void }) {
  const onClick = (e: MouseEvent) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return
    e.preventDefault()
    onNavigate?.()
    navigate(to, { keepScroll })
  }
  return (
    <a href={address(to)} onClick={onClick} className={className} title={title} aria-describedby={describedBy} aria-current={current ? 'page' : undefined} data-service={service}>
      {children}
    </a>
  )
}
