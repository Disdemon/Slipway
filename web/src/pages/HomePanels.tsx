import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, PRODUCTION, type LogLine, type MetricsRange, type Node, type Project, type Service } from '../api'
import { bytes, ChartHeight, percent, Sparkline, TimeChart } from '../charts'
import { clock, exact } from '../clock'
import { healthOf } from '../cluster'
import { chartNames, idOf, toggle, useHome, type HomeChart, type HomePanel, type HomeThing } from '../home'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { addressOf, askOf, between, logRanges, queryOf, saidOf, sayAsk, searchLogs, usualAsk, type Ask } from '../logs'
import { Link, navigate, projectPath, serverPath, servicePath } from '../router'
import { Button, Icon, Input, Modal, Skeleton, Status, toast } from '../ui'
import { LogBars, useLogCounts } from './LogBars'
import { columns, rate } from './Metrics'
import { millis, RequestBars, slowness } from './Traffic'

// The panels of Home that somebody pinned: an app, or a chart of an app or a
// server (ADR-097).

export const thingOf = (s: Service): Omit<HomeThing, 'kind'> => ({ project: s.project, environment: s.environment, service: s.name })
export const findService = (p: HomeThing, services: Service[]) => services.find((s) => s.project === p.project && s.environment === p.environment && s.name === p.service)

const names: Partial<Record<HomeThing['kind'], string>> = { attention: 'Needs attention', projects: 'Projects', activity: 'Latest activity', servers: 'Servers', todo: 'When you have a moment' }
const whose = (p: HomeThing, nodes: Node[]) => (p.node ? nodes.find((n) => n.id === p.node)?.hostname ?? 'A server' : p.service && p.environment !== PRODUCTION ? `${p.service} (${p.environment})` : p.service ?? '')
export const nameOf = (p: HomeThing, nodes: Node[]) => names[p.kind] ?? (p.kind === 'search' ? searchName(p) : p.kind === 'project' ? p.project! : p.chart ? `${whose(p, nodes)}: ${chartNames[p.chart]}` : whose(p, nodes))

const placeOf = (p: HomeThing) => ({ project: p.project ?? '', environment: p.environment ?? PRODUCTION, service: p.service })
const askFor = (p: HomeThing): Ask => askOf(`?${p.search}`) ?? usualAsk
function searchName(p: HomeThing) {
  const a = askFor(p)
  const of = p.service ?? (a.services.length ? a.services.join(', ') : p.project!)
  return sayAsk(a, p.environment === PRODUCTION ? of : `${of} (${p.environment})`)
}

const ranges: { id: MetricsRange; label: string }[] = [{ id: '1h', label: '1 hour' }, { id: '6h', label: '6 hours' }, { id: '24h', label: '24 hours' }, { id: '7d', label: '7 days' }, { id: '30d', label: '30 days' }]

export function RangeChoice({ p, onChange }: { p: HomePanel; onChange: (r: MetricsRange) => void }) {
  return (
    <select aria-label="How far back" value={p.range ?? '24h'} onChange={(e) => onChange(e.target.value as MetricsRange)} className="h-5 rounded bg-hover px-1 text-xs text-zinc-200 outline-none">
      {ranges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
    </select>
  )
}

// Gone stands for what was deleted since it was pinned.
export function Gone({ p, nodes, onRemove }: { p: HomePanel; nodes: Node[]; onRemove: () => void }) {
  return (
    <section className="flex items-center justify-between gap-3 rounded-2xl border border-dashed border-line px-5 py-4 text-sm text-zinc-400">
      <span className="min-w-0 truncate">{nameOf(p, nodes)} is no longer here.</span>
      <Button size="sm" onClick={onRemove}>Remove</Button>
    </section>
  )
}

export function ChartPanel({ p, node, height, again }: { p: HomePanel; node?: Node; height?: number; again: number }) {
  const range = p.range ?? '24h'
  const { project = '', environment = '', service = '' } = p
  const to = node ? serverPath(node.id) : servicePath(project, environment, service, 'metrics')
  const more = (
    <>
      <span>{ranges.find((r) => r.id === range)?.label}</span>
      <Link to={to} aria-label="Open" title="Open" className="rounded p-0.5 hover:text-zinc-100"><Icon name="chevron" className="size-3.5 -rotate-90" /></Link>
    </>
  )
  const title = nameOf(p, node ? [node] : [])
  const chart = p.chart ?? 'cpu'
  return (
    <Stretch height={height}>
      {chart === 'requests' || chart === 'response'
        ? <TrafficChart {...{ project, environment, service, range, title, more, again, chart }} />
        : <UseChart {...{ project, environment, service, range, title, more, again, chart, node }} />}
    </Stretch>
  )
}

type ChartProps = { project: string; environment: string; service: string; range: MetricsRange; title: string; more: ReactNode; again: number; chart: HomeChart }

function TrafficChart({ project, environment, service, range, title, more, again, chart }: ChartProps) {
  const { data: t, loading, error } = useResource(['service-traffic', project, environment, service, range], () => api.serviceTraffic(project, environment, service, range), { keep: 4, again })
  const slow = useMemo(() => slowness(t), [t])
  if (!t) return error ? <NoChart title={title}>{error}</NoChart> : <Skeleton className="h-52 rounded-xl" />
  if (t.off) return <NoChart title={title}>Requests are not counted, because request logs are switched off.</NoChart>
  if (t.total.requests === 0) return <NoChart title={title} more={more}>No requests in this time.</NoChart>
  return chart === 'requests' ? <RequestBars title={title} t={t} loading={loading} more={more} />
    : <TimeChart title={title} times={slow.times} step={t.step_seconds} series={slow.series} format={millis} minTop={10} loading={loading} more={more} />
}

function UseChart({ project, environment, service, range, title, more, again, chart, node }: ChartProps & { node?: Node }) {
  const { data: m, loading, error } = useResource(node ? ['node-metrics', node.id, range] : ['service-metrics', project, environment, service, range],
    () => (node ? api.nodeMetrics(node.id, range) : api.serviceMetrics(project, environment, service, range)), { keep: node ? 2 : 4, again })
  const c = useMemo(() => columns(m), [m])
  if (!m) return error ? <NoChart title={title}>{error}</NoChart> : <Skeleton className="h-52 rounded-xl" />
  const common = { title, more, loading, times: c.times, step: m.step_seconds }
  const total = c.last?.memory_total
  if (chart === 'network') return <TimeChart {...common} binary series={[{ label: 'In', values: c.rx }, { label: 'Out', values: c.tx }]} format={rate} />
  if (chart === 'memory') return <TimeChart {...common} binary value={c.last && bytes(c.last.memory_used)} series={[{ label: 'Memory', values: c.mem }]} format={bytes}
    reference={total ? { value: total, label: `${node ? 'total' : 'limit'} ${bytes(total)}` } : undefined} />
  return <TimeChart {...common} value={c.last && percent(c.last.cpu)} series={[{ label: 'CPU', values: c.cpu }]} format={percent} minTop={node ? 100 : 10} />
}

// SearchPanel is a search of the logs somebody pinned: how many lines there
// were, when, and the newest of them.
export function SearchPanel({ p, height }: { p: HomePanel; height?: number }) {
  const place = useMemo(() => placeOf(p), [p])
  const ask = useMemo(() => askFor(p), [p])
  const { counts, error, loading } = useLogCounts(place, ask, 5 * 60_000)
  const [lines, setLines] = useState<LogLine[]>()
  // The lines are asked for after the bars, each time those are new.
  useEffect(() => {
    if (!counts) return
    let stale = false
    searchLogs(place, { ...queryOf(ask), limit: 20 }, ask.services).then((r) => !stale && setLines(r.entries)).catch(() => undefined)
    return () => { stale = true }
  }, [counts, place, ask])
  const to = `${p.service ? servicePath(place.project, place.environment, p.service, 'logs') : projectPath(place.project, place.environment, '/logs')}?${p.search}`
  const title = nameOf(p, [])
  const newest = [...(lines ?? [])].reverse().slice(0, height ? 20 : 4)
  return (
    <section aria-label={title} className="card flex h-full flex-col overflow-hidden rounded-xl border border-line bg-panel p-4">
      <div className="mb-2 flex items-baseline gap-3">
        <h4 className="min-w-0 truncate text-xs font-medium text-zinc-400" title={title}>{title}</h4>
        <span className="ml-auto flex shrink-0 items-center gap-2 self-center text-xs text-zinc-500">{logRanges.find((r) => r.id === ask.range)?.label}
          <Link to={to} aria-label="Open" title="Open" className="rounded p-0.5 hover:text-zinc-100"><Icon name="chevron" className="size-3.5 -rotate-90" /></Link></span>
      </div>
      {!counts ? (error ? <p className="py-8 text-center text-sm text-zinc-500">{error}</p> : <Skeleton className="h-28 rounded-lg" />) : (
        <LogBars counts={counts} http={ask.source === 'http'} level={ask.level} loading={loading} height={90} onSelect={(from, until) => navigate(`${to.split('?')[0]}?${addressOf({ ...ask, range: 'custom', ...between(from, until) })}`)} />
      )}
      {counts && !counts.lines.some(Boolean) && <p className="py-2 text-center text-xs text-zinc-500">Nothing in this time.</p>}
      {newest.length > 0 && (
        <ul className="mt-2 min-h-0 flex-1 overflow-hidden border-t border-line pt-2 font-mono text-xs leading-relaxed">
          {newest.map((l, i) => {
            const said = saidOf(l)
            return (
              <li key={i} className="flex gap-3">
                <span title={exact(l.time)} className="shrink-0 tabular-nums text-zinc-500">{clock(l.time)}</span>
                {!p.service && <span className="w-20 shrink-0 truncate text-zinc-400">{l.service}</span>}
                <span className="min-w-0 truncate text-zinc-300">{said.title}{said.rest.map(([k, v]) => `  ${k}=${v}`).join('')}</span>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}

function NoChart({ title, more, children }: { title: string; more?: ReactNode; children: ReactNode }) {
  return (
    <section className="card rounded-xl border border-line bg-panel p-4">
      <div className="flex items-baseline gap-3"><h4 className="text-xs font-medium text-zinc-400">{title}</h4>{more && <span className="ml-auto flex items-center gap-2 text-xs text-zinc-500">{more}</span>}</div>
      <p className="py-8 text-center text-sm text-zinc-500">{children}</p>
    </section>
  )
}

// Stretch draws the chart in it as tall as makes the whole height.
function Stretch({ height, children }: { height?: number; children: ReactNode }) {
  const box = useRef<HTMLDivElement>(null)
  const [chart, setChart] = useState<number>()
  useLayoutEffect(() => {
    const el = box.current
    if (!el || !height) return setChart(undefined)
    const fit = () => setChart((v = 140) => Math.max(70, v + height - el.offsetHeight))
    const ro = new ResizeObserver(fit)
    ro.observe(el)
    fit()
    return () => ro.disconnect()
  }, [height])
  return <ChartHeight.Provider value={chart ?? 140}><div ref={box}>{children}</div></ChartHeight.Provider>
}

export function AppPanel({ s, nodes, again }: { s: Service; nodes: Node[]; again: number }) {
  const h = healthOf(s, nodes)
  const { data: m } = useResource(['service-metrics', s.project, s.environment, s.name, '1h'], () => api.serviceMetrics(s.project, s.environment, s.name, '1h'), { keep: 4, again })
  const c = useMemo(() => columns(m), [m])
  const address = s.domains[0]?.host
  const row = (label: string, value: string, values: number[], minTop: number) => (
    <div className="flex items-center gap-3 text-xs">
      <span className="w-14 text-zinc-500">{label}</span>
      <Sparkline times={c.times} values={values} step={m?.step_seconds ?? 60} minTop={minTop} label={`${label} over the last hour`} />
      <span className="ml-auto w-16 shrink-0 text-right tabular-nums text-zinc-200">{value}</span>
    </div>
  )
  return (
    <section aria-label={s.name} className="card h-full rounded-2xl border border-line bg-panel p-4">
      <div className="flex items-start gap-3">
        <ServiceTile service={s} />
        <div className="min-w-0 flex-1">
          <Link to={servicePath(s.project, s.environment, s.name)} className="block truncate text-sm font-semibold hover:text-accent-strong">{s.name}</Link>
          <span className="block truncate text-xs text-zinc-500">{s.project}{s.environment !== PRODUCTION && ` / ${s.environment}`}</span>
        </div>
        <span className="shrink-0 text-xs"><Status tone={h.tone}>{h.label}</Status></span>
      </div>
      {c.last && <div className="mt-3 space-y-1">{row('CPU', percent(c.last.cpu), c.cpu, 10)}{row('Memory', bytes(c.last.memory_used), c.mem, c.last.memory_total ?? 0)}</div>}
      <div className="mt-3 flex items-center gap-4 text-xs">
        {address && <a href={`https://${address}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1 text-zinc-300 hover:text-accent-strong"><span className="truncate">{address}</span><Icon name="external" className="size-3 shrink-0 text-zinc-500" /></a>}
        <Link to={servicePath(s.project, s.environment, s.name, 'logs')} className="ml-auto shrink-0 text-zinc-400 hover:text-zinc-100">Logs</Link>
      </div>
    </section>
  )
}

/** Pin puts a chart or an app on Home, or takes it off. */
export function Pin({ thing }: { thing: HomeThing }) {
  const { panels } = useHome()
  const on = !!panels?.some((p) => idOf(p) === idOf(thing))
  const says = on ? 'Take it off Home' : 'Show on Home'
  return (
    <button type="button" title={says} aria-label={says} aria-pressed={on} onClick={() => void toggle(thing).then((now) => toast(now ? 'It is on your Home now' : 'It is off your Home'))}
      className={`-my-1 rounded-md p-1 transition-colors hover:bg-hover hover:text-zinc-100 ${on ? 'text-accent-strong' : 'text-zinc-500'}`}><Icon name="pin" className="size-3.5" /></button>
  )
}

const appCharts: HomeChart[] = ['requests', 'response', 'cpu', 'memory', 'network']
const boxCharts: HomeChart[] = ['cpu', 'memory', 'network']

// AddPanel lists everything Home can show; what is on it already is marked.
export function AddPanel({ on, admin, services, nodes, projects, onToggle, onClose }: {
  on: (t: HomeThing) => boolean
  admin: boolean
  services: Service[]
  nodes: Node[]
  projects: Project[]
  onToggle: (t: HomeThing) => void
  onClose: () => void
}) {
  const [query, setQuery] = useState('')
  const has = (text: string) => text.toLowerCase().includes(query.trim().toLowerCase())
  const chip = (label: string, thing: HomeThing) => (
    <button key={idOf(thing)} type="button" aria-pressed={on(thing)} onClick={() => onToggle(thing)}
      className={`flex h-6 items-center gap-1 rounded-md border px-2 text-xs transition-colors ${on(thing) ? 'border-accent bg-accent/15 text-zinc-100' : 'border-line-strong text-zinc-300 hover:bg-hover'}`}>
      <Icon name={on(thing) ? 'check' : 'plus'} className="size-3" />{label}
    </button>
  )
  const row = (id: string, icon: ReactNode, name: string, about: string, chips: ReactNode) => (
    <li key={id} className="flex flex-wrap items-center gap-x-3 gap-y-2 py-2.5">
      {icon}
      <span className="min-w-0 flex-1 basis-32"><span className="block truncate text-sm text-zinc-100">{name}</span><span className="block truncate text-xs text-zinc-500">{about}</span></span>
      <span className="flex flex-wrap gap-1.5">{chips}</span>
    </li>
  )
  const glyph = (name: string) => <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-raised text-zinc-400"><Icon name={name} /></span>
  const lists: [string, ReactNode[]][] = [
    ['General', ([['projects', 'layers', 'All projects'], ['activity', 'pulse', 'Latest activity'], ['servers', 'server', 'Servers'], ['todo', 'check', 'When you have a moment']] as const)
      .filter(([kind, , name]) => has(name) && (kind !== 'todo' || admin)).map(([kind, icon, name]) => row(kind, glyph(icon), name, '', chip(on({ kind }) ? 'On Home' : 'Show', { kind })))],
    ['Projects', projects.filter((p) => has(p.name)).map((p) => row(p.id, glyph('layers'), p.name, '', chip('Card', { kind: 'project', project: p.name })))],
    ['Apps', services.filter((s) => !s.preview && has(`${s.project} ${s.name}`)).map((s) => row(s.id, <ServiceTile service={s} />, s.name, `${s.project}${s.environment === PRODUCTION ? '' : ` / ${s.environment}`}`,
      <>{chip('Card', { kind: 'app', ...thingOf(s) })}{(s.database ? boxCharts : appCharts).map((c) => chip(chartNames[c], { kind: 'chart', chart: c, ...thingOf(s) }))}</>))],
    ['Servers', nodes.filter((n) => has(n.hostname)).map((n) => row(n.id, glyph('server'), n.hostname, '', boxCharts.map((c) => chip(chartNames[c], { kind: 'chart', chart: c, node: n.id }))))],
  ]
  return (
    <Modal wide title="Add to Home" onClose={onClose}>
      <Input type="search" aria-label="Search" placeholder="Search apps, projects and servers" value={query} onChange={(e) => setQuery(e.target.value)} />
      <div className="mt-4 max-h-[60vh] space-y-5 overflow-y-auto pr-1">
        {lists.filter(([, l]) => l.length).map(([name, l]) => (
          <section key={name}><h3 className="text-xs font-medium text-zinc-500">{name}</h3><ul className="divide-y divide-line">{l}</ul></section>
        ))}
        {lists.every(([, l]) => l.length === 0) && <p className="py-6 text-center text-sm text-zinc-500">Nothing is called that.</p>}
      </div>
    </Modal>
  )
}
