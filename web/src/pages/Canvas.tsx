import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react'
import { holesText } from './Holes'
import { api, type Environment, type EnvMetrics, type EnvTraffic, type Node, type Project, type Service } from '../api'
import { bytes, percent } from '../charts'
import { exact } from '../clock'
import { healthOf, isStorage, kindOf, plural, privateHost, references, publicAddress } from '../cluster'
import { ServiceTile } from '../logos'
import type { Health } from '../diagnose'
import { useCan } from '../me'
import { useResource } from '../live'
import { usePrefs } from '../prefs'
import { navigate, servicePath, type PanelTab } from '../router'
import { Duplicate } from './Duplicate'
import { ContextMenu, Icon, Button, MenuItem, Pill, Status, StatusDot, Time, copy, notCopied, toast, toastError, type IconName, MenuRule } from '../ui'
import { Flowing, flowText, perMinute, useFlows, type Flow } from './Links'
import { canRestart, Restart } from './Restart'
import { ServiceViews, Together, usePicked, type Picked } from './ServiceList'
import { StackList } from './Stacks'

export type CreateKind = 'git' | 'image' | 'database' | 'template' | 'compose'

// What an environment can start from: the Create menu and the empty canvas
// offer the same five.
export const createChoices: { kind: CreateKind; icon: IconName; title: string; text: string }[] = [
  { kind: 'git', icon: 'git', title: 'Git repository', text: 'Builds it, and again on every push' },
  { kind: 'database', icon: 'database', title: 'Database', text: 'Postgres, MySQL, Redis… and file storage' },
  { kind: 'template', icon: 'sparkle', title: 'Marketplace', text: 'Ready-made apps, such as Ghost or n8n' },
  { kind: 'image', icon: 'box', title: 'Docker image', text: 'From any registry' },
  { kind: 'compose', icon: 'layers', title: 'Compose file', text: 'From a repository, or pasted' },
]

const CARD_W = 264
const CARD_H = 112
// A strip below it shows the last hour.
const TREND_H = 26
const VOLUME_H = 30
const GRID = 22
const MIN_ZOOM = 0.35
const MAX_ZOOM = 2
// A few services are shown larger than life, more so on a large monitor.
const largest = (w: number, h: number) => (w >= 1800 && h >= 900 ? 1.6 : 1.25)
const snap = (v: number) => Math.round(v / GRID) * GRID
// The room above a card for its visitors.
const VISITORS_H = 48
const heightOf = (s: Service) => CARD_H + TREND_H + (s.spec.volumes?.length ?? 0) * VOLUME_H

type Pos = { x: number; y: number }
type View = Pos & { k: number }

const narrow = window.matchMedia('(max-width: 639px)')
const useNarrow = () => useSyncExternalStore((f) => {
  narrow.addEventListener('change', f)
  return () => narrow.removeEventListener('change', f)
}, () => narrow.matches)

const isDatabase = (s: Service) => kindOf(s).icon === 'database' || isStorage(s)

// arrange puts apps in rows with the databases on rows below them, each row
// centred, as people draw it.
function arrange(services: Service[]): Record<string, Pos> {
  const apps = services.filter((s) => !isDatabase(s))
  const dbs = services.filter(isDatabase)
  const cols = Math.max(4, Math.ceil(Math.sqrt(Math.max(apps.length, dbs.length) * 1.6)))
  // A database goes below what uses it, so that fewer lines cross.
  const at = (d: Service) => {
    const users = apps.flatMap((a, i) => (references(a).includes(d.name) ? [i % cols] : []))
    return users.length ? users.reduce((x, y) => x + y, 0) / users.length : cols
  }
  dbs.sort((a, b) => at(a) - at(b))
  const rows: Service[][] = []
  for (const list of [apps, dbs]) for (let i = 0; i < list.length; i += cols) rows.push(list.slice(i, i + cols))
  const widest = Math.max(0, ...rows.map((r) => r.length))
  const out: Record<string, Pos> = {}
  let y = 0
  for (const row of rows) {
    const left = ((widest - row.length) * 308) / 2
    row.forEach((s, i) => (out[s.name] = { x: snap(left + i * 308), y }))
    y += snap(Math.max(...row.map(heightOf)) + 88)
  }
  return out
}

// useLayout keeps where cards were dragged to, in this browser.
function useLayout(key: string, services: Service[]) {
  const storageKey = `dokforge:layout:${key}`
  const [saved, setSaved] = useState<Record<string, Pos>>(() => {
    try {
      return JSON.parse(localStorage.getItem(storageKey) ?? '{}')
    } catch {
      return {}
    }
  })
  const positions = useMemo(() => {
    const out = arrange(services)
    for (const [k, v] of Object.entries(saved)) if (out[k]) out[k] = v
    return out
  }, [services, saved])
  const move = (to: Record<string, Pos>, persist: boolean) => {
    setSaved((s) => {
      const next = { ...s, ...to }
      if (persist) localStorage.setItem(storageKey, JSON.stringify(next))
      return next
    })
  }
  const tidy = () => {
    localStorage.removeItem(storageKey)
    setSaved({})
  }
  return { positions, move, tidy, moved: Object.keys(saved).some((n) => services.some((s) => s.name === n)) }
}

// Visitors is how many requests an app gets now, and how many of them fail;
// hour is how many it got in each step of the last one.
export type Visitors = { perMinute: number; failing: number; hour?: number[] }

function useHalfMinutes() {
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => { if (!document.hidden) setTick((n) => n + 1) }, 30_000)
    return () => window.clearInterval(t)
  }, [])
  return tick
}

// useVisitors asks for the requests of an environment's apps every half
// minute. The newest two minutes are still on their way from the servers.
export function useVisitors(project: string, env: string): Record<string, Visitors> {
  const tick = useHalfMinutes()
  const res = useResource<EnvTraffic | undefined>(['env-traffic', project, env, '1h', 'quiet'], () => api.envTraffic(project, env, '1h').catch(() => undefined), { again: tick })
  return useMemo(() => {
    const out: Record<string, Visitors> = {}
    const t = res.data
    if (!t) return out
    const late = Math.ceil(120 / t.step_seconds), span = Math.max(1, Math.round(300 / t.step_seconds))
    const sum = (list: number[]) => list.slice(-(late + span), -late).reduce((a, b) => a + b, 0)
    for (const s of t.services) {
      const n = sum(s.counts)
      if (n > 0) out[s.service] = { perMinute: (n * 60) / (span * t.step_seconds), failing: sum(s.failed) / n, hour: s.counts.slice(0, -late) }
    }
    return out
  }, [res.data])
}

// useCPU is what each service of an environment used in the last hour, asked
// for every minute as the servers send it.
function useCPU(project: string, env: string): Record<string, number[]> {
  const tick = useHalfMinutes()
  const res = useResource<EnvMetrics | undefined>(['env-metrics', project, env, '1h', 'quiet'], () => api.envMetrics(project, env, '1h').catch(() => undefined), { again: tick >> 1 })
  return useMemo(() => Object.fromEntries((res.data?.services ?? []).map((s) => [s.service, s.cpu])), [res.data])
}

// Trend is the last hour of a service along the foot of its card: its
// requests if it has visitors, else the CPU it used.
function Trend({ v, cpu, bad }: { v?: Visitors; cpu?: number[]; bad: boolean }) {
  const values = v?.hour ?? cpu ?? []
  const what = v?.hour ? 'Requests in the last hour' : 'CPU in the last hour'
  const top = Math.max(v?.hour ? 1 : 2, ...values) * 1.1
  const at = (n: number, i: number) => `${((i / (values.length - 1)) * CARD_W).toFixed(1)},${(TREND_H - 1 - (n / top) * (TREND_H - 4)).toFixed(1)}`
  return (
    <div title={values.length > 1 ? what : undefined} className={bad ? 'text-rose-400' : 'text-accent'} style={{ height: TREND_H }}>
      {values.length > 1 && (
        <svg viewBox={`0 0 ${CARD_W} ${TREND_H}`} preserveAspectRatio="none" className="block size-full" role="img" aria-label={what}>
          <path d={`M0,${TREND_H} L${values.map(at).join(' L')} L${CARD_W},${TREND_H} Z`} fill="currentColor" opacity={0.14} />
          <path d={`M${values.map(at).join(' L')}`} fill="none" stroke="currentColor" strokeWidth={1.25} strokeLinejoin="round" opacity={0.8} vectorEffect="non-scaling-stroke" />
        </svg>
      )}
    </div>
  )
}

// stateOf is a service's health, seen from its visitors too: one that runs and
// fails them is not fine.
export function stateOf(s: Service, nodes: Node[], v?: Visitors): Health {
  const h = healthOf(s, nodes)
  if (h.tone !== 'ok' || !v || v.failing < 0.05) return h
  return { tone: 'bad', label: `Fails ${Math.round(v.failing * 100)}% of its requests`, short: `Fails ${Math.round(v.failing * 100)}% of requests`, detail: 'Its request logs show which ones.' }
}

const isQueued = (s: Service) => !s.build.progress && s.build.status === 'queued' && s.deploy.status !== 'pending'

// underWay counts what is being built, started or waits for that.
function underWay(list: { s: Service; h: Health }[]) {
  const busy = list.filter((x) => x.h.tone === 'busy')
  const waiting = busy.filter((x) => isQueued(x.s)).length
  const building = busy.filter((x) => x.s.build.progress).length
  const starting = busy.length - waiting - building
  return [building && `${building} building`, starting && `${starting} starting`, waiting && `${waiting} waiting to build`].filter(Boolean).join(', ')
}

// Problems names what is wrong, each to click, or is null when nothing is.
function Problems({ list }: { list: { s: Service; h: Health }[] }) {
  const bad = list.filter((x) => x.h.tone === 'bad')
  const wrong = bad.length ? bad : list.filter((x) => x.h.tone === 'warn')
  if (!wrong.length) return null
  return (
    <div role="status" className={`pointer-events-auto flex flex-wrap items-center gap-x-1.5 gap-y-1 rounded-lg border px-3 py-1.5 text-sm shadow-lg shadow-black/20 ${bad.length ? 'border-rose-500/40 bg-[color-mix(in_oklab,var(--color-panel),var(--color-rose-500)_14%)] text-rose-200' : 'border-amber-500/40 bg-[color-mix(in_oklab,var(--color-panel),var(--color-amber-500)_12%)] text-amber-200'}`}>
      <StatusDot tone={bad.length ? 'bad' : 'warn'} />
      {wrong.length > 1 && <span className="font-medium">{wrong.length} problems:</span>}
      {wrong.slice(0, 3).map(({ s, h }, i) => {
        const what = h.short ?? h.label
        return (
          <button key={s.id} type="button" onClick={() => navigate(servicePath(s.project, s.environment, s.name), { keepScroll: true })}
            className="text-left hover:underline focus-visible:outline-2 focus-visible:outline-accent max-sm:py-1">
            <span className="font-medium">{s.name}</span> {what[0].toLowerCase()}{what.slice(1)}{i < Math.min(wrong.length, 3) - 1 && ','}
          </button>
        )
      })}
      {wrong.length > 3 && <span>and {wrong.length - 3} more</span>}
    </div>
  )
}

export const rate = (n: number) => (n >= 1000 ? `${(n / 1000).toFixed(n >= 10_000 ? 0 : 1)}k` : n >= 1 ? String(Math.round(n)) : 'under 1')

const visitorsText = (v: Visitors) => `${rate(v.perMinute)} ${v.perMinute >= 1.5 ? 'requests' : 'request'} a minute${v.failing > 0 ? `, ${v.failing < 0.01 ? 'under 1' : Math.round(v.failing * 100)}% failing` : ''}, over the last 5 minutes`

type CanvasProps = {
  project: Project
  env: Environment
  services: Service[]
  nodes: Node[]
  selected?: string
  banner?: ReactNode
  onCreate: (kind: CreateKind | 'search') => void
  onChanged: () => void
}

// Canvas shows an environment's services: a map to drag around and zoom, or
// on a phone a list.
export function Canvas(props: CanvasProps) {
  const small = useNarrow()
  const as = usePrefs().views?.[props.project.name]
  const picked = usePicked(props.services)
  const { project: p, env, services, banner } = props
  const visitors = useVisitors(p.name, env.name)
  if (services.length === 0) {
    return (
      <div className="dot-grid absolute inset-0 flex flex-col overflow-auto">
        {banner && <div className="p-4">{banner}</div>}
        <EmptyCanvas env={env} onCreate={props.onCreate} />
      </div>
    )
  }
  if (small) {
    const list = [...services.filter((s) => !isDatabase(s)), ...services.filter(isDatabase)]
    return (
      <div className="dot-grid absolute inset-0 overflow-auto">
        {banner && <div className="px-4 pt-4">{banner}</div>}
        <Phone {...props} list={list} visitors={visitors} />
      </div>
    )
  }
  if (as) {
    const states = services.map((s) => ({ s, h: stateOf(s, props.nodes, visitors[s.name]) }))
    return (
      <>
      <div className="absolute inset-0 overflow-auto">
        {banner && <div className="px-4 pt-4 sm:px-6">{banner}</div>}
        <div className="px-4 pb-24 pt-5 sm:px-6">
          <ServiceViews as={as} services={services} nodes={props.nodes} selected={props.selected} picked={picked}
            visitors={Object.fromEntries(services.flatMap((s) => (visitors[s.name] ? [[s.id, visitors[s.name]]] : [])))}
            lead={<><Problems list={states} />{!env.preview && <StackList project={p.name} env={env.name} phone />}</>} />
        </div>
      </div>
      <Together services={services} picked={picked} onDone={props.onChanged} />
      </>
    )
  }
  return <><Map {...props} visitors={visitors} picked={picked} /><Together services={services} picked={picked} onDone={props.onChanged} /></>
}

// Phone is the map as a list: how all is, and each service with its actions
// a thumb away.
function Phone({ project: p, env, nodes, selected, list, visitors }: CanvasProps & { list: Service[]; visitors: Record<string, Visitors> }) {
  const [menu, setMenu] = useState<{ name: string; x: number; y: number } | null>(null)
  const shown = menu && list.find((s) => s.name === menu.name)
  const [restart, setRestart] = useState<Service | null>(null)
  const deploy = useCan('developer')
  const plans = useResource(['plans', '', { status: ['proposed'], limit: 100 }], () => api.plans(undefined, { status: ['proposed'], limit: 100 })).data ?? []
  const fixOf = (s: Service) => deploy ? plans.find((x) => x.project === p.name && x.environment === env.name && x.service === s.name) : undefined
  const health = list.map((s) => ({ s, h: stateOf(s, nodes, visitors[s.name]) }))
  const wrong = health.some((x) => x.h.tone === 'bad' || x.h.tone === 'warn'), busy = underWay(health)
  const order = (t: string) => (t === 'bad' ? 0 : t === 'warn' ? 1 : 2)
  return (
    <div className="space-y-3 p-4">
      {wrong ? <Problems list={health} /> : (
        <p className="text-sm font-medium"><Status tone={busy ? 'busy' : 'ok'}>{busy ? busy : list.length === 1 ? 'No problems' : `No problems in ${list.length} services`}</Status></p>
      )}
      {!env.preview && <StackList project={p.name} env={env.name} phone />}
      <ul className="space-y-3">
        {health.sort((a, b) => order(a.h.tone) - order(b.h.tone)).map(({ s, h }) => (
          <li key={s.id} className={`relative ${h.tone === 'bad' ? 'pb-3' : ''}`}>
            <button type="button" data-service={s.name} className="block w-full text-left" onClick={() => navigate(servicePath(p.name, env.name, s.name), { keepScroll: true })}>
              <ServiceCard service={s} nodes={nodes} selected={selected === s.name} visitors={visitors[s.name]} menu foot={h.tone === 'bad' && h.detail} />
            </button>
            <button type="button" aria-label={`Actions of ${s.name}`} aria-haspopup="menu" onClick={(e) => {
              const r = e.currentTarget.getBoundingClientRect()
              setMenu({ name: s.name, x: r.left, y: r.bottom })
            }} className="absolute right-1.5 top-1.5 grid size-11 place-items-center rounded-lg text-zinc-400 active:bg-hover">
              <Icon name="dots" />
            </button>
            {h.tone === 'bad' && (
              <div className="mt-1.5 grid grid-cols-2 gap-1.5">
                {fixOf(s) && <Button variant="accent" className="col-span-2 h-11" onClick={() => navigate(`/approvals#plan-${fixOf(s)!.id}`)}><Icon name="sparkle" /> Review the proposed fix</Button>}
                <Button className="h-11" onClick={() => navigate(servicePath(p.name, env.name, s.name, 'logs'), { keepScroll: true })}><Icon name="list" /> Logs</Button>
                {deploy && canRestart(s) && <Button className="h-11" onClick={() => setRestart(s)}><Icon name="refresh" /> {s.spec.once ? 'Run again' : 'Restart'}</Button>}
              </div>
            )}
          </li>
        ))}
      </ul>
      {menu && shown && <CardMenu key={menu.name} s={shown} at={menu} onClose={() => setMenu(null)} />}
      {restart && <Restart s={restart} onClose={() => setRestart(null)} />}
    </div>
  )
}

function EmptyCanvas({ env, onCreate }: { env: Environment; onCreate: (kind: CreateKind | 'search') => void }) {
  const deploy = useCan('developer')
  return (
    <div className="flex flex-1 items-center justify-center p-4 sm:p-6">
      <div className="pop-in w-full max-w-xl rounded-2xl border border-line bg-panel p-6 shadow-2xl shadow-black/40 sm:p-8">
        <h2 className="text-xl font-semibold tracking-tight">{deploy ? 'What do you want to run?' : `Nothing runs in ${env.name} yet`}</h2>
        {deploy && (
          <>
            <p className="mt-1.5 text-sm text-zinc-400">Search, or pick where it comes from. It goes into {env.name}, and you can add a domain and variables later.</p>
            <button type="button" onClick={() => onCreate('search')} className="mt-5 flex h-11 w-full items-center gap-2.5 rounded-xl border border-line-strong bg-canvas px-3 text-left text-sm text-zinc-500 hover:border-accent/60 focus-visible:outline-2 focus-visible:outline-accent">
              <Icon name="search" className="size-4" /> Search GitHub, images, databases, apps
            </button>
            <div className="mt-3 grid gap-2.5 sm:grid-cols-2">
              {createChoices.map((c, i) => (
                <button key={c.kind} type="button" onClick={() => onCreate(c.kind)}
                  className={`flex items-center gap-3 rounded-xl border border-line-strong bg-raised/60 p-3.5 text-left transition-colors hover:border-accent/60 hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent ${i === 0 ? 'sm:col-span-2' : ''}`}>
                  <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-canvas text-accent-strong ring-1 ring-line"><Icon name={c.icon} /></span>
                  <span className="min-w-0"><span className="block text-sm font-medium">{c.title}</span><span className="block text-xs text-zinc-400">{c.text}</span></span>
                </button>
              ))}
            </div>
          </>
        )}
      </div>
    </div>
  )
}

function Map({ project: p, env, services, nodes, selected, banner, visitors, picked }: CanvasProps & { visitors: Record<string, Visitors>; picked: Picked }) {
  const { positions, move, tidy, moved } = useLayout(`${p.name}/${env.name}`, services)
  const deploy = useCan('developer')
  const box = useRef<HTMLDivElement>(null)
  const [view, setView] = useState<View>({ x: 0, y: 0, k: 1 })
  // The view follows the services until someone moves it themselves.
  const [own, setOwn] = useState(false)
  // smooth is off while a pointer or the wheel moves the view.
  const [smooth, setSmooth] = useState(false)
  const [ready, setReady] = useState(false)
  const drag = useRef<{ name?: string; start: Pos; from: Pos; cards: Record<string, Pos>; moved: boolean } | null>(null)

  // An open panel takes its room from the map's box.
  const room = useCallback(() => ({ w: box.current?.clientWidth ?? 0, h: box.current?.clientHeight ?? 0 }), [])
  // What a preview says about itself lies over the top of the map.
  const head = useRef<HTMLDivElement>(null)

  const fit = useCallback((): View => {
    const { w, h } = room()
    // With a panel open the map may not fit beside it at a size to read.
    const least = selected ? 0.75 : MIN_ZOOM
    const top = Math.max(56, (head.current?.offsetHeight ?? 0) + 32)
    const at = services.map((s) => ({ ...positions[s.name], h: heightOf(s) }))
    const x0 = Math.min(...at.map((a) => a.x)), x1 = Math.max(...at.map((a) => a.x)) + CARD_W
    const y0 = Math.min(...at.map((a, i) => a.y - (services[i].domains.length ? VISITORS_H : 0))), y1 = Math.max(...at.map((a) => a.y + a.h))
    const k = Math.min(largest(w, h), Math.max(least, Math.min((w - 48) / (x1 - x0), (h - top - 84) / (y1 - y0))))
    const v = { k, x: (w - (x1 - x0) * k) / 2 - x0 * k, y: Math.max(top, (h - (y1 - y0) * k) * 0.42) - y0 * k }
    const s = selected ? at[services.findIndex((q) => q.name === selected)] : undefined
    return s ? reveal(v, s, w, h) : v
  }, [positions, room, selected, services])

  // Before the first paint, and whenever the services or the space change.
  useLayoutEffect(() => {
    if (own || drag.current) return
    setView(fit())
    setReady(true)
  }, [fit, own])
  useEffect(() => {
    if (!box.current) return
    const ro = new ResizeObserver(() => { if (!own && !drag.current) setView(fit()) })
    ro.observe(box.current)
    if (head.current) ro.observe(head.current)
    return () => ro.disconnect()
  }, [fit, own])
  // A service opened from elsewhere is brought into view, out of the panel's way.
  useEffect(() => {
    const at = selected ? positions[selected] : undefined
    if (!own || !at) return
    const { w, h } = room()
    setSmooth(true)
    setView((v) => reveal(v, { ...at, h: CARD_H }, w, h))
    // Only when another service opens, not as cards move.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selected])

  const zoom = useCallback((to: (k: number) => number, at?: Pos) => {
    const { w, h } = room()
    const c = at ?? { x: w / 2, y: h / 2 }
    setOwn(true)
    setView((v) => {
      const k = Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, to(v.k)))
      return { k, x: c.x - ((c.x - v.x) * k) / v.k, y: c.y - ((c.y - v.y) * k) / v.k }
    })
  }, [room])

  // The wheel moves the map; with Ctrl or ⌘, or a pinch, it zooms.
  useEffect(() => {
    const el = box.current
    if (!el) return
    const on = (e: WheelEvent) => {
      if ((e.target as HTMLElement).closest('[data-still]')) return
      e.preventDefault()
      setSmooth(false)
      if (e.ctrlKey || e.metaKey) {
        const r = el.getBoundingClientRect()
        zoom((k) => k * Math.exp(-e.deltaY * 0.0035), { x: e.clientX - r.left, y: e.clientY - r.top })
      } else {
        setOwn(true)
        const sideways = e.shiftKey && !e.deltaX
        setView((v) => ({ ...v, x: v.x - (sideways ? e.deltaY : e.deltaX), y: v.y - (sideways ? 0 : e.deltaY) }))
      }
    }
    el.addEventListener('wheel', on, { passive: false })
    return () => el.removeEventListener('wheel', on)
  }, [zoom])

  const down = (e: ReactPointerEvent, name?: string) => {
    if (e.button !== 0) return
    e.stopPropagation()
    ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
    // Selected cards move together.
    const group = name && picked.ids.has(services.find((s) => s.name === name)!.id) ? services.filter((s) => picked.ids.has(s.id)).map((s) => s.name) : name ? [name] : []
    drag.current = { name, start: { x: e.clientX, y: e.clientY }, from: view, cards: Object.fromEntries(group.map((n) => [n, positions[n]])), moved: false }
  }
  const moving = (e: ReactPointerEvent, last = false) => {
    const d = drag.current
    if (!d) return
    const dx = e.clientX - d.start.x
    const dy = e.clientY - d.start.y
    if (!d.moved && Math.hypot(dx, dy) < 4) return
    if (!d.moved) {
      d.moved = true
      setSmooth(false)
      setOwn(true)
    }
    if (d.name) move(Object.fromEntries(Object.entries(d.cards).map(([n, from]) => [n, { x: snap(from.x + dx / view.k), y: snap(from.y + dy / view.k) }])), last)
    else setView((v) => ({ ...v, x: d.from.x + dx, y: d.from.y + dy }))
  }
  const up = (e: ReactPointerEvent) => {
    const d = drag.current
    if (d?.moved) moving(e, true)
    drag.current = null
    if (!d || d.moved) return
    // With Ctrl, ⌘ or Shift a click selects; on the map it lets go of all.
    if (d.name && deploy && (e.ctrlKey || e.metaKey || e.shiftKey)) picked.toggle(services.find((s) => s.name === d.name)!.id)
    else if (!d.name) picked.clear()
    else navigate(servicePath(p.name, env.name, d.name), { keepScroll: true })
  }

  const states = services.map((s) => ({ s, h: stateOf(s, nodes, visitors[s.name]) }))
  const busy = underWay(states)
  const problems = states.some((x) => x.h.tone === 'bad' || x.h.tone === 'warn') ? <Problems list={states} />
    : busy ? <p className="rounded-lg border border-line-strong bg-panel px-3 py-1.5 text-sm font-medium shadow-lg shadow-black/20"><Status tone="busy">{busy}</Status></p> : null

  const [menu, setMenu] = useState<{ name: string; x: number; y: number } | null>(null)
  const shown = menu && services.find((s) => s.name === menu.name)

  const names = new Set(services.map((s) => s.name))
  const [over, setOver] = useState('')
  const cpu = useCPU(p.name, env.name)
  const flows = useFlows(p.name, env.name, useHalfMinutes()).filter((f) => names.has(f.from) && names.has(f.to))
  // A line for each service another one's settings name, and for those that
  // talk without.
  const at = (n: string) => services.find((q) => q.name === n)!
  const edges = services.flatMap((s) => references(s).filter((t) => names.has(t)).map((t) => ({ from: s, to: at(t) })))
  for (const f of flows) if (!edges.some((e) => same(e.from.name, e.to.name, f))) edges.push({ from: at(f.from), to: at(f.to) })
  const lines = edges.map(({ from, to }) => ({ from, to, ...line(positions[from.name], heightOf(from), positions[to.name], heightOf(to)), flow: flows.find((f) => same(from.name, to.name, f)),
    lit: [from.name, to.name].some((n) => n === selected || n === over) }))
  // Where lines come in from above, visitors come in beside them: on the left,
  // or on the right when all lines are from the left.
  const beside = (s: Service) => {
    const at = positions[s.name]
    const above = lines.flatMap((l) => (l.from.name === s.name ? [positions[l.to.name]] : l.to.name === s.name ? [positions[l.from.name]] : [])).filter((o) => o.y + CARD_H <= at.y)
    return !above.length ? 0 : (above.some((o) => o.x >= at.x) ? -1 : 1) * CARD_W * 0.28
  }
  // How much goes over a line is told while one of its ends is looked at:
  // all at once they bury the map.
  const labels = roomFor(lines.filter((l) => l.lit), services.flatMap((s) => {
    const at = positions[s.name], card = { ...at, w: CARD_W, h: heightOf(s) }
    return visitors[s.name] ? [card, { x: at.x + beside(s) + CARD_W / 2 - 74, y: at.y - VISITORS_H, w: 148, h: 24 }] : [card]
  }))
  const control = (label: string, icon: IconName, onClick: () => void) => (
    <button type="button" aria-label={label} title={label} onClick={() => { setSmooth(true); onClick() }}
      className="grid size-8 place-items-center text-zinc-400 transition-colors hover:bg-hover hover:text-zinc-100 focus-visible:bg-hover focus-visible:outline-none">
      <Icon name={icon} />
    </button>
  )

  return (
    <div ref={box} onPointerDown={(e) => down(e)} onPointerMove={(e) => moving(e)} onPointerUp={up} onPointerCancel={() => (drag.current = null)}
      className={`dot-grid absolute inset-0 cursor-grab touch-none overflow-clip active:cursor-grabbing ${smooth ? 'map-smooth' : ''}`}
      style={{ backgroundPosition: `${view.x}px ${view.y}px`, backgroundSize: `${GRID * view.k}px ${GRID * view.k}px` }}>
      <div className={`map-layer absolute left-0 top-0 origin-top-left ${ready ? '' : 'invisible'}`} style={{ transform: `translate(${view.x}px, ${view.y}px) scale(${view.k})` }}>
        <svg className="pointer-events-none absolute left-0 top-0 size-px overflow-visible" aria-hidden>
          {lines.map(({ from, to, d, first, flow, lit }) => (
            <g key={`${from.name}>${to.name}`}>
              <path d={d} fill="none" strokeWidth={1.5} className={flow ? 'stroke-accent/25' : lit ? 'stroke-accent' : 'stroke-zinc-600'} />
              {flow && <Flowing d={d} back={(first === 'a' ? from.name : to.name) !== flow.from} flow={flow} lit={lit} />}
            </g>
          ))}
          {labels.map(({ from, to, mid, stem }) => stem && <path key={`${from.name}>${to.name}`} d={`M ${mid.x} ${mid.y} L ${stem.x} ${stem.y}`} strokeWidth={1.5} strokeDasharray="2 4" className="stroke-accent/60" />)}
        </svg>
        {labels.map(({ from, to, flow, mid, lit }) => (
          <button key={`${from.name}>${to.name}`} type="button" title={flowText(flow!)} aria-label={`${perMinute(flow!.sent + flow!.received)}: ${flowText(flow!)}`} onPointerDown={(e) => e.stopPropagation()} onPointerUp={(e) => e.stopPropagation()}
            onClick={() => navigate(servicePath(p.name, env.name, flow!.from, 'metrics'), { keepScroll: true })}
            className={`absolute -translate-x-1/2 -translate-y-1/2 cursor-pointer whitespace-nowrap rounded-full border bg-panel px-2 py-0.5 text-xs tabular-nums transition-colors hover:border-zinc-600 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-accent ${lit ? 'z-10 border-accent/60 text-zinc-100' : 'border-line-strong text-zinc-400'}`}
            style={{ left: mid.x, top: mid.y }}>{perMinute(flow!.sent + flow!.received)}</button>
        ))}
        {services.map((s) => visitors[s.name] && (
          <Arriving key={s.id} v={visitors[s.name]} at={{ x: positions[s.name].x + beside(s), y: positions[s.name].y }} onOpen={() => navigate(servicePath(p.name, env.name, s.name, 'metrics'), { keepScroll: true })} />
        ))}
        {services.map((s) => (
          <div key={s.id} className="group/card absolute select-none rounded-xl"
            style={{ left: positions[s.name].x, top: positions[s.name].y, width: CARD_W }}
            onPointerEnter={() => setOver(s.name)} onPointerLeave={() => setOver('')}
            onPointerDown={(e) => down(e, s.name)} onPointerMove={(e) => { e.stopPropagation(); moving(e) }} onPointerUp={(e) => { e.stopPropagation(); up(e) }}
            onContextMenu={(e) => {
              e.preventDefault()
              // From the keyboard it has no place of its own.
              const r = e.currentTarget.getBoundingClientRect()
              const at = e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : { x: r.left + 24, y: r.top + 24 }
              drag.current = null
              setMenu({ name: s.name, ...at })
            }}
            onBlur={() => setOver('')}
            onFocus={(e) => {
              setOver(s.name)
              // Tab brings a card outside the view into it.
              if (!e.target.matches(':focus-visible')) return
              const { w, h } = room()
              const v = reveal(view, { ...positions[s.name], h: heightOf(s) }, w, h)
              if (v.x === view.x && v.y === view.y) return
              setSmooth(true)
              setOwn(true)
              setView(v)
            }}>
            {/* For the keyboard and screen readers. The pointer goes through it to the card, which it also drags. */}
            <button type="button" data-service={s.name} aria-label={`${s.name}: ${stateOf(s, nodes, visitors[s.name]).label}`} onClick={() => navigate(servicePath(p.name, env.name, s.name), { keepScroll: true })}
              className="pointer-events-none absolute inset-0 rounded-xl focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent" />
            <ServiceCard service={s} nodes={nodes} selected={selected === s.name || picked.ids.has(s.id)} failing={visitors[s.name]}
              trend={(bad) => <Trend v={visitors[s.name]} cpu={cpu[s.name]} bad={bad} />} />
            {picked.ids.has(s.id) && <span className="absolute -left-2 -top-2 grid size-5 place-items-center rounded-full bg-accent text-accent-ink"><Icon name="check" className="size-3" /></span>}
            <button type="button" aria-label={`Actions of ${s.name}`} title="Actions"
              onPointerDown={(e) => e.stopPropagation()} onPointerUp={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}
              onClick={(e) => {
                e.stopPropagation()
                const r = e.currentTarget.getBoundingClientRect()
                setMenu({ name: s.name, x: r.left, y: r.bottom + 4 })
              }}
              className="absolute right-2 top-2 grid size-7 place-items-center rounded-md bg-panel text-zinc-500 opacity-0 transition-opacity hover:bg-hover hover:text-zinc-100 focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-accent group-hover/card:opacity-100 pointer-coarse:opacity-100">
              <Icon name="dots" />
            </button>
          </div>
        ))}
      </div>
      <div data-still className="contents" onPointerDown={(e) => e.stopPropagation()}>
        {menu && shown && <CardMenu key={`${menu.x},${menu.y}`} s={shown} at={menu} onClose={() => setMenu(null)} picked={picked} />}
        {env.preview ? (
          <div ref={head} className="pointer-events-none absolute inset-x-4 top-4 z-10 space-y-3 *:pointer-events-auto">
            {banner}
            {problems && <div className="w-fit">{problems}</div>}
          </div>
        ) : <StackList project={p.name} env={env.name} lead={problems} />}
        <div className="absolute bottom-4 left-4 z-10 flex cursor-default overflow-hidden rounded-lg border border-line-strong bg-panel shadow-lg shadow-black/30">
          {control('Zoom out', 'minus', () => zoom((k) => k / 1.2))}
          <span className="grid w-11 place-items-center text-xs tabular-nums text-zinc-400">{Math.round(view.k * 100)}%</span>
          {control('Zoom in', 'plus', () => zoom((k) => k * 1.2))}
          <span className="w-px bg-line-strong" />
          {control('Show everything', 'fit', () => { setOwn(false); setView(fit()) })}
          {moved && control('Tidy up: put the cards back in rows', 'tidy', () => { tidy(); setOwn(false) })}
        </div>
      </div>
    </div>
  )
}

// Arriving shows an app's visitors coming in from the internet, faster as
// there are more.
function Arriving({ v, at, onOpen }: { v: Visitors; at: Pos; onOpen: () => void }) {
  const bad = v.failing >= 0.05
  // From 3 seconds for one request a minute to half a second for thousands.
  const seconds = Math.max(0.5, 3 - 0.75 * Math.log10(Math.max(1, v.perMinute)))
  return (
    <div className="absolute flex flex-col items-center" style={{ left: at.x, top: at.y - VISITORS_H, width: CARD_W, height: VISITORS_H }}>
      <button type="button" title={visitorsText(v)} onPointerDown={(e) => e.stopPropagation()} onPointerUp={(e) => e.stopPropagation()} onClick={onOpen}
        className={`flex h-6 shrink-0 cursor-pointer items-center gap-1.5 rounded-full border bg-panel px-2.5 text-xs font-medium tabular-nums transition-colors focus-visible:outline-2 focus-visible:outline-accent ${bad ? 'border-rose-500/50 text-rose-300 hover:border-rose-500' : 'border-line-strong text-zinc-200 hover:border-zinc-600 hover:text-zinc-100'}`}>
        <Icon name="globe" className="size-3" />{rate(v.perMinute)} {v.perMinute >= 1.5 ? 'requests' : 'request'}/min{bad && ` · ${Math.round(v.failing * 100)}% fail`}
      </button>
      <svg className="w-2 flex-1" aria-hidden><line x1="4" y1="0" x2="4" y2="100%" strokeWidth={1.5} strokeDasharray="4 4" className={`flow-in ${bad ? 'stroke-rose-400' : 'stroke-accent'}`} style={{ '--flow': `${seconds}s` } as CSSProperties} /></svg>
    </div>
  )
}

// CardMenu is what a right click on a service offers.
function CardMenu({ s, at, onClose, picked }: { s: Service; at: Pos; onClose: () => void; picked?: Picked }) {
  const deploy = useCan('developer')
  const [redeploy, setRedeploy] = useState(false)
  const [duplicate, setDuplicate] = useState(false)
  const item = (icon: IconName, text: string, onClick: () => void) => (
    <MenuItem onClick={onClick}><Icon name={icon} className="text-zinc-500" />{text}</MenuItem>
  )
  const open = (tab: PanelTab) => () => navigate(servicePath(s.project, s.environment, s.name, tab), { keepScroll: true })
  if (redeploy) return <Restart s={s} onClose={onClose} />
  if (duplicate) return <Duplicate s={s} onClose={onClose} />
  const host = publicAddress(s)
  return (
    <ContextMenu at={at} label={`Actions of ${s.name}`} onClose={onClose}>
      {host && item('external', `Open ${host}`, () => window.open(`https://${host}`, '_blank', 'noopener'))}
      {item('copy', 'Copy its private address', () => {
        void copy(privateHost(s)).then((ok) => (ok ? toast(`Copied ${privateHost(s)}`) : toastError(notCopied)))
      })}
      {deploy && picked && <MenuItem hint={navigator.platform.startsWith('Mac') ? '⌘ click' : 'Ctrl click'} onClick={() => picked.toggle(s.id)}><Icon name="check" className="text-zinc-500" />{picked.ids.has(s.id) ? 'Unselect' : 'Select'}</MenuItem>}
      {deploy && canRestart(s) && (
        <MenuItem stay onClick={() => setRedeploy(true)}><Icon name="refresh" className="text-zinc-500" />{s.spec.once ? 'Run again…' : 'Restart…'}</MenuItem>
      )}
      <MenuRule />
      {s.database && !isStorage(s) && deploy && item('table', 'Data', open('data'))}
      {item('list', 'Logs', open('logs'))}
      {item('chart', 'Metrics', open('metrics'))}
      {item('key', 'Variables', open('variables'))}
      {deploy && !isStorage(s) && item('terminal', 'Shell', open('shell'))}
      {deploy && !s.database && item('folder', 'Files', open('files'))}
      {item('settings', 'Settings', open('settings'))}
      {deploy && !s.preview && <><MenuRule /><MenuItem stay onClick={() => setDuplicate(true)}><Icon name="copy" className="text-zinc-500" />Duplicate…</MenuItem></>}
    </ContextMenu>
  )
}

// reveal moves a view no further than it takes to show a card with some
// space around it.
function reveal(v: View, at: Pos & { h: number }, w: number, h: number): View {
  const into = (start: number, size: number, room: number, pad: number) =>
    start < pad ? pad - start : start + size > room - pad ? Math.max(pad - start, room - pad - start - size) : 0
  return {
    ...v,
    x: v.x + into(v.x + at.x * v.k, CARD_W * v.k, w, 32),
    y: v.y + into(v.y + at.y * v.k, at.h * v.k, h, 56),
  }
}

// line joins two cards at the sides that face each other.
// It starts at the one that is above or to the left, a or b.
function line(a: Pos, ah: number, b: Pos, bh: number): { d: string; at: (t: number) => Pos; above: Pos; first: 'a' | 'b' } {
  // Of a curve whose control points are halfway in one direction.
  const ease = (from: number, to: number, t: number) => from + (to - from) * t * t * (3 - 2 * t)
  const go = (from: number, to: number, t: number) => from + (to - from) * (1.5 * t - 1.5 * t * t + t * t * t)
  const flip = b.y < a.y
  const [t, th, u] = flip ? [b, bh, a] : [a, ah, b]
  if (u.y >= t.y + th) {
    const x1 = t.x + CARD_W / 2, y1 = t.y + th, x2 = u.x + CARD_W / 2, y2 = u.y, m = (y1 + y2) / 2
    return { d: `M ${x1} ${y1} C ${x1} ${m}, ${x2} ${m}, ${x2} ${y2}`, at: (t) => ({ x: ease(x1, x2, t), y: go(y1, y2, t) }), above: { x: (x1 + x2) / 2, y: m }, first: flip ? 'b' : 'a' }
  }
  const [l, lh, r, rh] = a.x <= b.x ? [a, ah, b, bh] : [b, bh, a, ah]
  const x1 = l.x + CARD_W, y1 = l.y + Math.min(lh, CARD_H) / 2, x2 = r.x, y2 = r.y + Math.min(rh, CARD_H) / 2, m = (x1 + x2) / 2
  return { d: `M ${x1} ${y1} C ${m} ${y1}, ${m} ${y2}, ${x2} ${y2}`, at: (t) => ({ x: go(x1, x2, t), y: ease(y1, y2, t) }), above: { x: m, y: Math.min(a.y, b.y) - 14 }, first: a.x <= b.x ? 'a' : 'b' }
}

const same = (a: string, b: string, f: Flow) => (a === f.from && b === f.to) || (a === f.to && b === f.from)

// roomFor places the labels on their lines, where the fewest others pass:
// near the middle if it can. One that would cover a card, a visitors' label or
// another label is left out. Between two cards side by side there is no room
// on the line, so it stands above the gap, on a stem.
function roomFor<L extends { at: (t: number) => Pos; above: Pos; lit: boolean; flow?: Flow }>(all: L[], taken: (Pos & { w: number; h: number })[]): (L & { mid: Pos; stem?: Pos })[] {
  const W = 92, H = 24
  const much = (l: L) => (l.lit ? 1e15 : 0) + l.flow!.sent + l.flow!.received
  const near = (a: Pos, b: Pos) => Math.abs(a.x - b.x) < W && Math.abs(a.y - b.y) < H
  const free = (p: Pos) => !taken.some((c) => p.x + W / 2 > c.x && p.x - W / 2 < c.x + c.w && p.y + H / 2 > c.y && p.y - H / 2 < c.y + c.h) && !out.some((o) => near(o.mid, p))
  const steps = Array.from({ length: 25 }, (_, i) => i / 24)
  const passes = (l: L, p: Pos) => steps.some((t) => { const q = l.at(t); return Math.abs(q.x - p.x) < W / 2 + 4 && Math.abs(q.y - p.y) < H / 2 + 2 })
  const out: (L & { mid: Pos; stem?: Pos })[] = []
  for (const l of [...all].filter((l) => l.flow).sort((a, b) => much(b) - much(a))) {
    let best: Pos | undefined, least = Infinity
    for (const t of [0.5, 0.4, 0.6, 0.3, 0.7, 0.22, 0.78]) {
      const p = l.at(t)
      const cost = all.filter((o) => o !== l && passes(o, p)).length + Math.abs(t - 0.5)
      if (cost < least && free(p)) [best, least] = [p, cost]
    }
    if (best) out.push({ ...l, mid: best })
    else if (free(l.above)) out.push({ ...l, mid: l.above, stem: l.at(0.5) })
  }
  return out
}

// Usage is what a service uses right now; its memory turns amber near the
// limit.
function Usage({ s }: { s: Service }) {
  const { cpu, memory } = s.in_use!
  const limit = s.spec.memory_bytes
  return (
    <span className="tabular-nums" title={`Now: ${percent(cpu)} of a CPU core, ${bytes(memory)} of memory${limit ? ` of its ${bytes(limit)} limit` : ''}. Changed ${exact(s.updated_at)}.`}>
      {percent(cpu)} CPU <span className="text-zinc-600">·</span> <span className={limit && memory > 0.9 * limit ? 'text-amber-300' : ''}>{bytes(memory)}</span>
    </span>
  )
}

// Clock counts a build's time up.
function Clock({ since }: { since: string }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(t)
  }, [])
  const s = Math.max(0, Math.round((now - new Date(since).getTime()) / 1000))
  return <span className="tabular-nums">{Math.floor(s / 60)}:{String(s % 60).padStart(2, '0')}</span>
}

// A card says visitors itself on a phone, where nothing flows in above it;
// failing is for the map, which shows them there. foot is a line below.
export function ServiceCard({ service: s, nodes, selected, visitors, failing, menu, foot, trend }: { trend?: (bad: boolean) => ReactNode; service: Service; nodes: Node[]; selected: boolean; visitors?: Visitors; failing?: Visitors; menu?: boolean; foot?: ReactNode }) {
  // What is being made shows in place of where it comes from.
  const progress = s.build.progress
  const making = progress ? progress.doing : s.deploy.status === 'pending' ? (s.waits?.length || s.spec.once ? undefined : s.deploy.scan === 'waiting' ? 'Before it goes live' : s.spec.pre_deploy && !s.deploy.pre_deploy_status ? 'Running its pre-deploy command' : 'Waiting until it is healthy') : s.build.status === 'queued' ? 'Waiting for its turn to build' : undefined
  const moving = !!progress || (s.deploy.status === 'pending' && !s.waits?.length)
  const h = stateOf(s, nodes, visitors ?? failing)
  const queued = isQueued(s) && h.tone === 'busy'
  // Those that leave are not missed.
  const staying = (s.replica_status ?? []).filter((r) => !r.leaving)
  const running = staying.filter((r) => r.status?.state === 'running').length
  const from = publicAddress(s) ?? (s.git ? s.git.repository.replace(/^https:\/\/(github\.com\/)?/, '').replace(/\.git$/, '') : s.spec.image || 'No image yet')
  return (
    <div className={`relative overflow-hidden rounded-xl border bg-panel shadow-lg shadow-black/30 transition-[border-color,box-shadow] ${selected ? 'border-accent ring-2 ring-accent/25' : h.tone === 'bad' ? 'border-rose-500/70 bg-[color-mix(in_oklab,var(--color-panel),var(--color-rose-500)_7%)] group-hover/card:border-rose-500' : 'border-line-strong group-hover/card:border-zinc-600'}`}>
      {moving && <div className="absolute inset-x-3 top-0 h-0.5 overflow-hidden rounded-full bg-sky-400/15" aria-hidden><div className="run-along h-full w-2/5 rounded-full bg-sky-400" /></div>}
      <div className="flex flex-col justify-between p-4" style={{ height: CARD_H - 2 }}>
        <div className={`flex items-center gap-3 ${menu ? 'pr-9' : ''}`}>
          <ServiceTile service={s} />
          <div className="min-w-0">
            <div className="truncate text-[15px] font-semibold leading-tight">{s.name}</div>
            <div className={`mt-0.5 truncate text-xs ${making ? 'text-sky-300' : 'text-zinc-400'}`} title={making}>{making ?? from}</div>
          </div>
        </div>
        <div className="flex items-center justify-between gap-3 text-xs">
          {queued ? <Status tone="idle">Queued #{s.build.number}</Status> : <Status tone={h.tone}>{h.short ?? h.label}</Status>}
          <span className="flex shrink-0 items-center gap-2 text-zinc-500">
            {!!s.holes?.critical_fixable && <span title={`In its image, ${holesText(s.holes)}`} className="flex items-center gap-1 tabular-nums text-rose-300"><Icon name="shield" className="size-3.5" />{s.holes.critical_fixable}</span>}
            {progress ? <span className="flex items-center gap-2">{progress.steps ? <span title="Of the Dockerfile's stage it is at">step {progress.step} of {progress.steps}</span> : null}<Clock since={progress.started_at} /></span>
              : s.held ? <Pill tone="accent">{plural(s.held.changes.length, 'change')}</Pill>
              : s.maintenance?.enabled ? <Pill tone="warn">Maintenance</Pill>
              : s.replicas > 1 ? <span title={`${running} of ${staying.length} replicas run${s.autoscale ? `. It scales automatically, ${s.autoscale.min} to ${s.autoscale.max}` : ''}`}>{running}/{staying.length} replicas</span>
                : s.stack ? <span title={`Made by the Compose stack ${s.stack}`} className="flex max-w-28 items-center gap-1"><Icon name="layers" className="size-3" /><span className="truncate">{s.stack}</span></span>
                  : visitors ? <span title={visitorsText(visitors)} className="tabular-nums">{rate(visitors.perMinute)} {visitors.perMinute >= 1.5 ? 'requests' : 'request'}/min</span>
                  : h.tone !== 'ok' && h.tone !== 'idle' ? null // what it used says nothing now
                  : s.spec.site ? <span title="Only files, which DokForge serves itself">No container</span>
                  : s.in_use ? <Usage s={s} /> : <Time iso={s.updated_at} />}
          </span>
        </div>
      </div>
      {trend?.(h.tone === 'bad')}
      {foot && <p className="border-t border-rose-500/25 px-4 py-2.5 text-xs text-rose-200 [overflow-wrap:anywhere]">{foot}</p>}
      {s.spec.volumes?.map((v) => (
        <div key={v.name} title={`Volume ${v.name}, at ${v.path}`} className="flex items-center gap-2 border-t border-line bg-sunken px-4 text-xs text-zinc-400" style={{ height: VOLUME_H }}>
          <Icon name="disk" className="size-3.5 text-zinc-500" /><span className="truncate">{v.name}</span>
        </div>
      ))}
    </div>
  )
}
