import { api, type MetricsRange } from './api'
import { useResource } from './live'
import { prefs, setPrefs, usePrefs } from './prefs'

// How Home is arranged (ADR-097): a member's own order, else the team's, else
// the usual one. Panels stand on 12 columns and move up as far as they can.
export const chartNames = { requests: 'Requests', response: 'Response time', cpu: 'CPU', memory: 'Memory', network: 'Network' } as const
export type HomeChart = keyof typeof chartNames
const kinds = ['attention', 'projects', 'activity', 'servers', 'todo', 'project', 'app', 'chart', 'search'] as const

export type HomeThing = {
  kind: (typeof kinds)[number]
  project?: string
  environment?: string
  service?: string
  node?: string
  chart?: HomeChart
  range?: MetricsRange
  search?: string // of the logs, as the address of the page has it; see logs.ts
}
// tall is a height someone chose, in steps of 8 pixels; without it a panel is
// as tall as what is in it.
export type HomePanel = HomeThing & { x: number; y: number; w: number; tall?: number }

export const COLUMNS = 12

export const idOf = (p: HomeThing) => [p.kind, p.project, p.environment, p.service, p.node, p.chart, p.search].filter(Boolean).join(':')

export const usual = (): HomePanel[] => window.matchMedia('(min-width: 112rem)').matches
  ? [
      { kind: 'attention', x: 0, y: 0, w: 3 }, { kind: 'projects', x: 3, y: 0, w: 9 },
      { kind: 'servers', x: 0, y: 1, w: 3 }, { kind: 'todo', x: 0, y: 2, w: 3 }, { kind: 'activity', x: 3, y: 1, w: 9 },
    ]
  : [
      { kind: 'attention', x: 0, y: 0, w: 12 }, { kind: 'projects', x: 0, y: 1, w: 12 },
      { kind: 'activity', x: 0, y: 2, w: 7 }, { kind: 'servers', x: 7, y: 2, w: 5 }, { kind: 'todo', x: 7, y: 3, w: 5 },
    ]

// panelsOf reads an order from where it was kept, which may be older than
// this page. What needs attention is always there.
export function panelsOf(v: unknown): HomePanel[] | undefined {
  if (!Array.isArray(v) || v.length === 0) return undefined
  const n = (x: unknown, low: number, high: number) => Math.min(high, Math.max(low, Math.round(Number(x)) || 0))
  const seen = new Set<string>()
  const out: HomePanel[] = []
  for (const p of v as HomePanel[]) {
    if (!p || !kinds.includes(p.kind) || (p.chart && !(p.chart in chartNames)) || (p.kind === 'search') !== !!p.search || seen.has(idOf(p))) continue
    seen.add(idOf(p))
    const w = n(p.w, 2, COLUMNS)
    out.push({ ...p, w, x: n(p.x, 0, COLUMNS - w), y: n(p.y, 0, 5000), tall: p.tall ? n(p.tall, 10, 250) : undefined })
  }
  if (!seen.has('attention')) out.unshift({ kind: 'attention', x: 0, y: 0, w: COLUMNS })
  return out
}

/** useHome is the order now, and whose it is; without one it is the usual. */
export function useHome() {
  const own = panelsOf(usePrefs().home)
  const team = useResource(['home'], api.home)
  const theirs = panelsOf(team.data?.panels)
  return { panels: own ?? theirs, own: !!own, team: theirs, loading: !own && !team.data && !team.error, reload: team.reload }
}

export const setHome = (panels: HomePanel[] | undefined) => setPrefs({ home: panels })

// add puts a panel where it is seen: beside the one added last if it fits
// there, else on top, under or beside what needs attention.
export function add(panels: HomePanel[], thing: HomeThing): HomePanel[] {
  const first = panels.find((p) => p.kind === 'attention' && p.x === 0)
  const narrow = !!first && first.w <= 4
  const w = thing.kind === 'projects' ? COLUMNS - (narrow ? first.w : 0) : thing.kind === 'activity' ? 7 : thing.kind === 'search' ? 6 : narrow ? 3 : 4
  // Room is made between the rows, which close up again by themselves.
  const loose = panels.map((p) => ({ ...p, y: p.y * 2 + 1 }))
  const last = loose[loose.length - 1]
  const beside = last && ['app', 'chart', 'project', 'search'].includes(last.kind) && last.x + last.w + w <= COLUMNS
  return [...loose, beside ? { ...thing, x: last.x + last.w, y: last.y, w } : { ...thing, x: narrow ? first.w : 0, y: first && !narrow ? first.y * 2 + 2 : 0, w }]
}

export const remove = (panels: HomePanel[], id: string) => panels.filter((p) => idOf(p) !== id)

// toggle pins something to Home from another page, or takes it off.
export async function toggle(thing: HomeThing): Promise<boolean> {
  const now = panelsOf(prefs().home) ?? panelsOf((await api.home().catch(() => undefined))?.panels) ?? usual()
  const on = !now.some((p) => idOf(p) === idOf(thing))
  setHome(on ? add(now, thing) : remove(now, idOf(thing)))
  return on
}
