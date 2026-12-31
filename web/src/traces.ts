import type { Service, TraceStep, TraceSummary } from './api'
import { staged } from './held'
import { projectPath } from './router'

// Requests followed through the apps (ADR-122): what a page of them asks for,
// and how the steps of one are put on the page.

// canFollow reports whether requests to a service can be followed: a
// database's steps are seen from the apps that ask it, and a website of files
// has no program that does anything.
export const canFollow = (s: Service) => !s.database && !staged(s).spec.site && !staged(s).spec.once

/** following is what the running version does; willFollow the next one. */
export const following = (s: Service) => !!s.spec.trace
export const willFollow = (s: Service) => !!staged(s).spec.trace

export const languages: { id: string; name: string }[] = [
  { id: 'node', name: 'Node.js' }, { id: 'python', name: 'Python' }, { id: 'java', name: 'Java' }, { id: 'dotnet', name: '.NET' },
]
export const languageNames = (ids?: string) => (ids === 'own' ? 'records itself' : (ids ?? '').split(',').filter(Boolean).map((id) => languages.find((l) => l.id === id)?.name ?? id).join(' and '))

export const shares = [1, 4, 16, 64, 256]
export const shareText = (every?: number) => (!every || every === 1 ? 'Every request' : `One request in ${every}`)

// ---- The list ----

export const ranges = [
  { id: '15m', label: 'Last 15 minutes', ms: 15 * 60_000 }, { id: '1h', label: 'Last hour', ms: 3_600_000 }, { id: '6h', label: 'Last 6 hours', ms: 6 * 3_600_000 },
  { id: '24h', label: 'Last 24 hours', ms: 24 * 3_600_000 }, { id: 'all', label: 'Everything kept', ms: 0 },
]
export const slower = [{ ms: 0, label: 'Any duration' }, ...[100, 250, 500, 1000, 3000, 10_000].map((ms) => ({ ms, label: `Took over ${spell(ms)}` }))]

export type TraceAsk = { services: string[]; range: string; sort: 'newest' | 'slowest'; failed: boolean; min: number; text: string }
export const usualTraces: TraceAsk = { services: [], range: '1h', sort: 'newest', failed: false, min: 0, text: '' }

export function traceAskOf(search: string): TraceAsk {
  const p = new URLSearchParams(search)
  const range = p.get('range') ?? ''
  return {
    services: p.getAll('service'), range: ranges.some((r) => r.id === range) ? range : usualTraces.range, sort: p.get('sort') === 'slowest' ? 'slowest' : 'newest',
    failed: p.get('failed') === 'true', min: Math.max(0, Math.round(Number(p.get('min')) || 0)), text: p.get('q') ?? '',
  }
}

export function traceSearch(a: Partial<TraceAsk>): string {
  const p = new URLSearchParams()
  for (const s of a.services ?? []) p.append('service', s)
  if (a.range && a.range !== usualTraces.range) p.set('range', a.range)
  if (a.sort === 'slowest') p.set('sort', 'slowest')
  if (a.failed) p.set('failed', 'true')
  if (a.min) p.set('min', String(a.min))
  if (a.text) p.set('q', a.text)
  const out = p.toString()
  return out && '?' + out
}

export const tracesPath = (project: string, env: string, ask: Partial<TraceAsk> = {}) => projectPath(project, env, '/traces') + traceSearch(ask)
// at spares the servers a search of all they keep.
export const tracePath = (project: string, env: string, t: Pick<TraceSummary, 'id'> & { start?: string }) =>
  projectPath(project, env, `/traces/${t.id}`) + (t.start ? `?${new URLSearchParams({ at: t.start })}` : '')

/** spell says how long something took. */
export function spell(ms: number): string {
  const round = (n: number, digits: number) => String(Number(n.toFixed(digits)))
  if (ms >= 100_000) return `${Math.round(ms / 1000)} s`
  if (ms >= 1000) return `${round(ms / 1000, ms >= 10_000 ? 1 : 2)} s`
  if (ms >= 10) return `${Math.round(ms)} ms`
  return ms >= 0.1 || ms === 0 ? `${round(ms, 1)} ms` : '<0.1 ms'
}

// ---- One request ----

// Row is a line of the picture: a step, or one that was done many times.
// among says which of many it is.
export type Row = { step: TraceStep; depth: number; fold?: TraceStep[]; folded?: boolean; among?: string; above?: TraceStep }

const same = (s: TraceStep) => (s.type === 'database' ? s.label : s.label.replace(/[0-9a-f]{8}-[0-9a-f-]{27}|\d+/g, '…'))
const FOLD = 5

/**
 * rowsOf puts the steps under what asked for them. Unless all is set, the
 * framework's own steps are left out, and what they led to is put where they
 * were. What was done again and again under one step is one row, until its eachID is
 * in open.
 */
export function rowsOf(steps: TraceStep[], all: boolean, open: ReadonlySet<string>): Row[] {
  const byID = new Map(steps.map((s) => [s.id, s]))
  const shown = (s: TraceStep) => all || !s.minor || !!s.failed || !s.parent
  const under = new Map<string, TraceStep[]>()
  const above = new Map<string, string>()
  // Steps come by when they began, so one is after what asked for it, but for
  // clocks that differ: hence the walk up.
  for (const s of steps) {
    if (!shown(s)) continue
    let p = s.parent ? byID.get(s.parent) : undefined
    for (let n = 0; p && !shown(p) && n < steps.length; n++) p = p.parent ? byID.get(p.parent) : undefined
    above.set(s.id, p?.id ?? '')
    const list = under.get(p?.id ?? '')
    if (list) list.push(s)
    else under.set(p?.id ?? '', [s])
  }
  const out: Row[] = []
  type Next = { step: TraceStep; depth: number; fold?: TraceStep[]; folded?: boolean; among?: string }
  const placed = (id: string, depth: number): Next[] => {
    const list = under.get(id) ?? []
    const groups = new Map<string, TraceStep[]>()
    for (const s of list) {
      if (s.type !== 'database' && s.type !== 'call' && s.type !== 'outside') continue
      const key = JSON.stringify([s.type, s.target, same(s)])
      const g = groups.get(key)
      if (g) g.push(s)
      else groups.set(key, [s])
    }
    const many = new Map<string, TraceStep[]>()
    for (const g of groups.values()) if (g.length >= FOLD) for (const s of g) many.set(s.id, g)
    const next: Next[] = []
    for (const s of list) {
      const g = many.get(s.id)
      if (!g) next.push({ step: s, depth })
      else if (g[0] === s) {
        const folded = !open.has(eachID(s))
        next.push({ step: s, depth, fold: g, folded })
        if (!folded) next.push(...g.map((x, i) => ({ step: x, depth: depth + 1, among: `${i + 1} of ${g.length}` })))
      }
    }
    return next
  }
  // It walks without calling itself: an app may send steps of any depth.
  const todo = placed('', 0).reverse()
  while (todo.length) {
    const n = todo.pop()!
    out.push({ ...n, above: byID.get(above.get(n.step.id) ?? '') })
    if (!n.fold) todo.push(...placed(n.step.id, n.depth + 1).reverse())
  }
  return out
}

export const foldID = (first: TraceStep) => `fold:${first.id}`
/** eachID is in the open ones when each of the many is shown by itself. */
export const eachID = (first: TraceStep) => `each-${first.id}`
