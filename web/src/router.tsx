import { useEffect, useState, type MouseEvent, type ReactNode } from 'react'

// A small router over the History API: the dashboard has a handful of pages,
// and slipd serves index.html for any of their paths.

export type Route =
  | { page: 'overview' }
  | { page: 'servers' }
  | { page: 'settings' }
  | { page: 'service'; project: string; env: string; name: string }
  | { page: 'notfound' }

export function parse(path: string): Route {
  const parts = path.split('/').filter(Boolean).map(decodeURIComponent)
  if (parts.length === 0) return { page: 'overview' }
  if (parts.length === 1 && parts[0] === 'servers') return { page: 'servers' }
  if (parts.length === 1 && parts[0] === 'settings') return { page: 'settings' }
  // /services/<project>/<name> is in production, and
  // /services/<project>/<environment>/<name> elsewhere.
  if (parts.length === 3 && parts[0] === 'services') return { page: 'service', project: parts[1], env: 'production', name: parts[2] }
  if (parts.length === 4 && parts[0] === 'services') return { page: 'service', project: parts[1], env: parts[2], name: parts[3] }
  return { page: 'notfound' }
}

export const servicePath = (project: string, env: string, name: string) =>
  `/services/${encodeURIComponent(project)}/${env && env !== 'production' ? encodeURIComponent(env) + '/' : ''}${encodeURIComponent(name)}`

// label names a service for people: project/name in production,
// project/environment/name elsewhere.
export const label = (s: { project: string; environment?: string; name: string }) =>
  s.environment && s.environment !== 'production' ? `${s.project}/${s.environment}/${s.name}` : `${s.project}/${s.name}`

export function navigate(to: string) {
  if (to === window.location.pathname) return
  window.history.pushState(null, '', to)
  window.dispatchEvent(new PopStateEvent('popstate'))
  window.scrollTo(0, 0)
}

export function useRoute(): Route {
  const [path, setPath] = useState(window.location.pathname)
  useEffect(() => {
    const on = () => setPath(window.location.pathname)
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])
  return parse(path)
}

export function Link({ to, className, children }: { to: string; className?: string; children: ReactNode }) {
  const onClick = (e: MouseEvent) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return
    e.preventDefault()
    navigate(to)
  }
  return (
    <a href={to} onClick={onClick} className={className}>
      {children}
    </a>
  )
}
