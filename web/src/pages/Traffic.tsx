import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { api, type EnvTraffic, type MetricsRange, type Requests, type Service, type Traffic, type TrafficPage, type TrafficPages, type TrafficPoint } from '../api'
import { dayClock } from '../clock'
import { StackBars, TimeChart, bytes, type BarPart, type ChartMark } from '../charts'
import { useResource } from '../live'
import { Link, navigate, servicePath } from '../router'
import { following, ranges, tracesPath } from '../traces'
import { ErrorNote, Icon } from '../ui'
import type { HomeChart } from '../home'
import { Pin, thingOf } from './HomePanels'

// The requests visitors make to a service, how they were answered and how
// long that took. See docs/adr/0073-traffic.md.

export const over: Record<MetricsRange, string> = { '1h': 'last hour', '6h': 'last 6 hours', '24h': 'last 24 hours', '7d': 'last 7 days', '30d': 'last 30 days' }

const short = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 })
export const number = (v: number) => (v < 10_000 ? v.toLocaleString() : short.format(v))
export const millis = (v: number) => (v >= 10_000 ? `${Math.round(v / 1000)} s` : v >= 1000 ? `${(v / 1000).toFixed(1)} s` : v >= 10 || v === 0 ? `${Math.round(v)} ms` : `${v.toFixed(1)} ms`)

// share writes a part of a whole: 0%, 0.02% or 12%.
export function share(part: number, whole: number): string {
  const v = whole > 0 ? (100 * part) / whole : 0
  if (v === 0) return '0%'
  if (v < 0.01) return 'under 0.01%'
  return `${v >= 10 ? Math.round(v) : v >= 1 ? v.toFixed(1) : v.toFixed(2)}%`
}

// The colours are of states: light gray for answered, darker gray for redirects, amber and
// red for what went wrong. The legend and tooltip name each.
const partsOf = (points: TrafficPoint[]): BarPart[] => [
  { label: 'Answered', note: '2xx', color: 'var(--chart-1)', values: points.map((p) => p.ok) },
  { label: 'Redirected', note: '3xx', color: 'var(--chart-calm)', values: points.map((p) => p.redirects), quiet: true },
  { label: 'Refused', note: '4xx', color: 'var(--chart-warn)', values: points.map((p) => p.client_errors), quiet: true },
  { label: 'Failed', note: '5xx', color: 'var(--chart-bad)', values: points.map((p) => p.server_errors), quiet: true },
]

// slowness is how long requests took, as the lines of a chart.
export function slowness(t?: Traffic) {
  const points = (t?.points ?? []).filter((p) => p.requests > 0)
  return { times: points.map((p) => Date.parse(p.at)), series: [{ label: 'Typical', values: points.map((p) => p.p50_ms) }, { label: 'Slowest 5%', values: points.map((p) => p.p95_ms) }] }
}

export function RequestBars({ title, t, loading, marks, more }: { title: string; t: Pick<Traffic, 'points' | 'step_seconds'>; loading?: boolean; marks?: ChartMark[]; more?: ReactNode }) {
  const times = useMemo(() => t.points.map((p) => Date.parse(p.at)), [t])
  const parts = useMemo(() => partsOf(t.points), [t])
  return <StackBars title={title} times={times} step={t.step_seconds} parts={parts} format={number} loading={loading} marks={marks} more={more} />
}

function Figure({ label, value, note, bad }: { label: string; value: string; note: string; bad?: boolean }) {
  return (
    <div className="min-w-0 bg-panel px-4 py-3">
      <div className="text-xs text-zinc-500">{label}</div>
      <div className={`mt-0.5 text-xl font-semibold tabular-nums ${bad ? 'text-red-400' : 'text-zinc-100'}`}>{value}</div>
      <div className="text-xs text-zinc-500">{note}</div>
    </div>
  )
}

// rateOf says how often something happened, in the unit that reads best.
function rateOf(n: number, minutes: number) {
  const perMinute = n / minutes
  if (perMinute >= 600) return `${number(Math.round(perMinute / 60))} a second`
  if (perMinute >= 1) return `${number(Math.round(perMinute))} a minute`
  return `${number(Math.max(1, Math.round(perMinute * 60)))} an hour`
}

const minutesOf: Record<MetricsRange, number> = { '1h': 60, '6h': 360, '24h': 1440, '7d': 10080, '30d': 43200 }

// usePages asks for a service's pages, and again every fifth minute: not on
// every change as useResource does, since servers read files for it.
function usePages({ project, environment, name }: Service, range: MetricsRange, any: boolean) {
  const [state, setState] = useState<{ data?: TrafficPages; error?: string; loading: boolean }>({ loading: true })
  useEffect(() => {
    if (!any) return
    let stale = false
    const load = () => {
      setState((v) => ({ ...v, loading: true }))
      api.trafficPages(project, environment, name, range)
        .then((data) => !stale && setState({ data, loading: false }))
        .catch((e: unknown) => !stale && setState((v) => ({ ...v, error: e instanceof Error ? e.message : String(e), loading: false })))
    }
    load()
    const every = window.setInterval(load, 5 * 60_000)
    return () => {
      stale = true
      window.clearInterval(every)
    }
  }, [project, environment, name, range, any])
  return state
}

const failsNow = (m: ChartMark) => m.band && m.until === undefined && m.label.startsWith('Many requests fail')

// TrafficSection is the top of a service's Metrics tab.
export function TrafficSection({ s, range, fresh, marks, table }: { s: Service; range: MetricsRange; fresh: unknown; marks: ChartMark[]; table: boolean }) {
  const { project, environment: env, name } = s
  const res = useResource(['service-traffic', project, env, name, range], () => api.serviceTraffic(project, env, name, range), { keep: 4, again: fresh })
  const t = res.data
  const slow = useMemo(() => slowness(t), [t])
  const pin = (chart: HomeChart) => !s.preview && <Pin thing={{ kind: 'chart', chart, range, ...thingOf(s) }} />
  const pages = usePages(s, range, !!t && t.total.requests > 0)
  if (!t) return res.error ? <ErrorNote>{res.error}</ErrorNote> : null
  if (t.total.requests === 0) return <NoTraffic s={s} t={t} />
  const n = t.total
  // The range may be a month, in which an app that broke just now looks fine.
  const failing = marks.find(failsNow)
  const worst = failing && sorted([...(pages.data?.pages ?? [])], 'failing')[0]
  const start = Date.parse(t.points[0].at)
  const end = Date.parse(t.points[t.points.length - 1].at) + t.step_seconds * 1000
  return (
    <section className="space-y-3">
      <h3 className="text-sm font-medium text-zinc-200">Traffic</h3>
      {res.error && <ErrorNote>{res.error}</ErrorNote>}
      {failing && (
        <p role="status" className="flex items-start gap-2.5 rounded-xl border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-zinc-200">
          <Icon name="alert" className="mt-0.5 size-4 shrink-0 text-red-400" />
          <span><span className="font-medium">Failing now.</span> {failing.detail || 'Many requests end in a server error.'}
            {worst && <> Most failures in the {over[range]}: <Link to={logsOf(s, range, worst, true)} className="break-words font-medium underline decoration-zinc-500 underline-offset-2 hover:decoration-current">{worst.method} {worst.path}</Link>.</>}</span>
        </p>
      )}
      <div className="grid grid-cols-2 gap-px overflow-hidden rounded-xl border border-line bg-line @2xl:grid-cols-4">
        <Figure label="Requests" value={number(n.requests)} note={`${rateOf(n.requests, minutesOf[range])}, ${bytes(n.bytes)} sent`} />
        <Figure label="Failed" value={share(n.server_errors, n.requests)} bad={n.server_errors > 0 && n.server_errors / n.requests >= 0.01}
          note={n.server_errors ? `${number(n.server_errors)} server error${n.server_errors === 1 ? '' : 's'}` : 'No server errors'} />
        <Figure label="Typical response" value={millis(n.p50_ms)} note="Half were as fast as this" />
        <Figure label="Slowest 5%" value={millis(n.p95_ms)} note="1 in 20 took longer" />
      </div>
      {table ? <TrafficTable points={t.points} /> : (
        <div className="grid gap-3 @2xl:grid-cols-2">
          <RequestBars title="Requests" t={t} loading={res.loading} marks={marks} more={pin('requests')} />
          <TimeChart title="Response time" times={slow.times} step={t.step_seconds} series={slow.series} format={millis} minTop={10}
            loading={res.loading} marks={marks} domain={[start, end]} more={pin('response')} />
        </div>
      )}
      <Pages s={s} range={range} res={pages} trouble={!!failing || n.server_errors / n.requests >= 0.01} />
    </section>
  )
}

function NoTraffic({ s, t }: { s: Service; t: Traffic }) {
  const domains = servicePath(s.project, s.environment, s.name, 'domains')
  return (
    <section className="flex items-start gap-3 rounded-xl border border-dashed border-line px-4 py-3 text-sm text-zinc-400">
      <Icon name="globe" className="mt-0.5 size-4 shrink-0 text-zinc-500" />
      <p>
        {t.off ? <>Requests are not counted, because request logs are switched off. An admin can switch them on in <Link to="/settings#logs" className="text-accent-strong underline underline-offset-2">Settings</Link>.</>
          : s.domains.length === 0 && s.path_of?.length ? <>No requests to {s.path_of[0].host}{s.path_of[0].path} in the {over[t.range]}.</>
          : s.domains.length === 0 ? <>This service has no domain, so nobody visits it from outside. <Link to={domains} className="text-accent-strong underline underline-offset-2">Add a domain</Link> to see its traffic here.</>
          : <>No requests in the {over[t.range]}. <a href={`https://${s.domains[0].host}`} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">Open the app</a> to make one: it shows here after a few minutes.{!!t.outdated?.length && <> If it does not, <Link to="/servers" className="text-accent-strong underline underline-offset-2">upgrade {t.outdated.join(' and ')}</Link>, whose version differs from the dashboard's.</>}</>}
      </p>
    </section>
  )
}

function TrafficTable({ points }: { points: TrafficPoint[] }) {
  const rows = points.filter((p) => p.requests > 0).reverse()
  const heads = ['Requests', 'Redirected', 'Refused', 'Failed', 'Typical', 'Slowest 5%', 'Sent']
  return (
    <div className="max-h-80 overflow-auto rounded-xl border border-line">
      <table className="w-full whitespace-nowrap text-left text-xs tabular-nums">
        <thead className="sticky top-0 bg-panel text-zinc-500">
          <tr><th className="px-3 py-2 font-medium">From</th>{heads.map((h) => <th key={h} className="px-3 py-2 text-right font-medium">{h}</th>)}</tr>
        </thead>
        <tbody className="divide-y divide-line text-zinc-300">
          {rows.map((p) => (
            <tr key={p.at}>
              <td className="px-3 py-1.5 text-zinc-400">{dayClock(p.at)}</td>
              {[number(p.requests), number(p.redirects), number(p.client_errors), number(p.server_errors), millis(p.p50_ms), millis(p.p95_ms), bytes(p.bytes)].map((v, i) => (
                <td key={i} className={`px-3 py-1.5 text-right ${i === 3 && p.server_errors > 0 ? 'text-red-400' : ''}`}>{v}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

type Order = 'busy' | 'slow' | 'failing'
const orders: { id: Order; label: string }[] = [{ id: 'busy', label: 'Busiest' }, { id: 'slow', label: 'Slowest' }, { id: 'failing', label: 'Failing' }]
const SHOWN = 8
// One slow answer says little about a page.
const enough = (p: Requests) => p.requests >= 5

function sorted(pages: TrafficPage[], by: Order) {
  if (by === 'busy') return pages
  if (by === 'failing') return pages.filter((p) => p.server_errors > 0).sort((a, b) => b.server_errors - a.server_errors)
  return pages.filter(enough).sort((a, b) => b.p95_ms - a.p95_ms)
}

// logsOf is the stored requests for a page. A path with an ID in it stands
// for many, which share what comes before the ID.
function logsOf(s: Service, range: MetricsRange, p: TrafficPage, failing: boolean) {
  const cut = p.path.search(/:id|…/)
  const filter = [`method=${p.method}`, cut < 0 ? `path=${p.path}` : `path~${p.path.slice(0, cut)}`, ...(failing ? ['status>=500'] : [])].join(' ')
  return `${servicePath(s.project, s.environment, s.name, 'logs')}?${new URLSearchParams({ show: 'requests', range, filter, title: `${failing ? 'Failed requests' : 'Requests'} to ${p.method} ${p.path}` })}`
}

function Pages({ s, range, res, trouble }: { s: Service; range: MetricsRange; res: { data?: TrafficPages; error?: string; loading: boolean }; trouble: boolean }) {
  const [picked, setBy] = useState<Order>()
  // Until one is picked, what is wrong comes first.
  const [all, setAll] = useState(false)
  const d = res.data
  const failing = (d?.pages ?? []).filter((p) => p.server_errors > 0).length
  const by = picked ?? (trouble && failing > 0 ? 'failing' : 'busy')
  const weight = (p: TrafficPage) => (by === 'busy' ? p.requests : by === 'failing' ? p.server_errors : p.p95_ms)
  const rows = useMemo(() => sorted([...(d?.pages ?? [])], by), [d, by])
  const most = Math.max(1, ...rows.map(weight))
  if (res.error && !d) return <ErrorNote>{res.error}</ErrorNote>
  return (
    <section className={`overflow-hidden rounded-xl border border-line bg-panel transition-opacity ${res.loading && d ? 'opacity-60' : ''}`}>
      <div className="flex flex-wrap items-center gap-3 border-b border-line px-4 py-2.5">
        <h4 className="text-xs font-medium text-zinc-400">Pages, {over[range]}</h4>
        {following(s) && <Link to={tracesPath(s.project, s.environment, { services: [s.name], sort: 'slowest', range: ranges.some((r) => r.id === range) ? range : 'all' })} className="text-xs text-accent-strong underline underline-offset-2">What the slowest waited for</Link>}
        <div className="ml-auto flex rounded-lg border border-line bg-canvas p-0.5" role="group" aria-label="Which pages first">
          {orders.map((o) => (
            <button key={o.id} type="button" onClick={() => setBy(o.id)} aria-pressed={by === o.id}
              className={`h-6 whitespace-nowrap rounded-md px-2.5 text-xs ${by === o.id ? 'bg-raised text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
              {o.label}{o.id === 'failing' && failing > 0 && <span className="ml-1.5 text-red-400">{failing}</span>}
            </button>
          ))}
        </div>
      </div>
      {!d ? <p className="px-4 py-6 text-center text-sm text-zinc-500">Counting the stored requests…</p>
        : rows.length === 0 ? (
          <p className="px-4 py-6 text-center text-sm text-zinc-500">
            {by === 'failing' ? 'No page ended in a server error.' : by === 'slow' && d.pages.length > 0 ? 'No page has had 5 requests yet, too few to call one slow.' : 'No stored requests in this range.'}
          </p>
        ) : (
          <table className="w-full table-fixed text-left text-sm">
            <thead className="text-xs text-zinc-500">
              <tr>
                <th scope="col" className="px-4 py-2 font-medium">Page</th>
                <th scope="col" className={`w-24 px-3 py-2 text-right font-medium max-sm:w-20 max-sm:px-2 ${by === 'failing' ? 'max-sm:hidden' : ''}`}>Requests</th>
                <th scope="col" className={`px-3 py-2 text-right font-medium ${by === 'failing' ? 'w-28' : 'w-20 max-sm:w-16'} ${by === 'slow' ? 'max-sm:hidden' : ''}`}>Failed</th>
                <th scope="col" className="w-24 px-3 py-2 text-right font-medium max-sm:hidden">Typical</th>
                <th scope="col" className={`w-28 whitespace-nowrap px-4 py-2 text-right font-medium max-sm:w-24 max-sm:px-2 ${by === 'slow' ? '' : 'max-sm:hidden'}`}>Slowest 5%</th>
                <th scope="col" className="w-8"><span className="sr-only">Open</span></th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line border-t border-line tabular-nums">
              {rows.slice(0, all ? undefined : SHOWN).map((p) => {
                const to = logsOf(s, range, p, by === 'failing')
                return (
                  <tr key={p.method + p.path} className="cursor-pointer hover:bg-hover/60" onClick={() => navigate(to)}>
                    <td className="relative px-4 py-2">
                      <span className={`absolute inset-y-1 left-1 rounded ${by === 'failing' ? 'bg-red-500/15' : 'bg-(--chart-1)/10'}`} style={{ width: `calc(${(100 * weight(p)) / most}% - 8px)` }} />
                      <Link to={to} title={`${p.method} ${p.path}: see these requests`} className="relative flex items-baseline gap-2 font-mono text-xs max-sm:gap-1 max-sm:text-xs">
                        <span className="w-11 shrink-0 truncate text-2xs max-sm:w-9 max-sm:text-2xs text-zinc-500">{p.method}</span>
                        <span className="min-w-0 truncate text-zinc-200">{p.path}</span>
                      </Link>
                    </td>
                    <td className={`px-3 py-2 text-right text-zinc-200 ${by === 'failing' ? 'max-sm:hidden' : ''}`}>{number(p.requests)}</td>
                    <td className={`whitespace-nowrap px-3 py-2 text-right ${p.server_errors && (by === 'failing' || p.server_errors / p.requests >= 0.01) ? 'text-red-400' : p.server_errors ? 'text-zinc-300' : 'text-zinc-500'} ${by === 'slow' ? 'max-sm:hidden' : ''}`} title={`${number(p.server_errors)} of ${number(p.requests)} failed`}>
                      {by === 'failing' && <>{number(p.server_errors)} <span className="text-xs text-zinc-400">({share(p.server_errors, p.requests)})</span></>}
                      {by !== 'failing' && share(p.server_errors, p.requests)}
                    </td>
                    <td className="px-3 py-2 text-right text-zinc-400 max-sm:hidden">{millis(p.p50_ms)}</td>
                    <td className={`whitespace-nowrap px-4 py-2 text-right text-zinc-400 max-sm:px-2 ${by === 'slow' ? '' : 'max-sm:hidden'}`}>{millis(p.p95_ms)}</td>
                    <td className="w-8 pr-3 text-zinc-600"><Icon name="chevron" className="size-3.5 -rotate-90" /></td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      {rows.length > SHOWN && (
        <button type="button" onClick={() => setAll((v) => !v)} className="w-full border-t border-line px-4 py-2 text-xs text-zinc-400 hover:bg-hover/60 hover:text-zinc-200">
          {all ? 'Show fewer' : `Show all ${rows.length}`}
        </button>
      )}
      {d && (d.since || d.unavailable?.length || (all && d.others)) ? (
        <div className="space-y-1 border-t border-line px-4 py-2 text-xs text-zinc-500">
          {d.since && <p>Pages are counted from the request logs. They are complete from {dayClock(d.since)}: older ones are not kept, or were too many to go through.</p>}
          {all && !!d.others && <p>{number(d.others)} more pages got fewer requests.</p>}
          {d.unavailable?.map((u) => <p key={u.server}>Without {u.server}: {u.error}.</p>)}
        </div>
      ) : null}
    </section>
  )
}

// FailingServices names a project's services whose visitors get errors.
export function FailingServices({ project, env, traffic, range, marks }: { project: string; env: string; traffic: EnvTraffic; range: MetricsRange; marks: ChartMark[] }) {
  const bad = traffic.services.filter((s) => s.total.requests >= 20 && s.total.server_errors / s.total.requests >= 0.01)
    .sort((a, b) => b.total.server_errors / b.total.requests - a.total.server_errors / a.total.requests)
  if (bad.length === 0) return null
  return (
    <div className="flex items-start gap-2.5 rounded-xl border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-zinc-200">
      <Icon name="alert" className="mt-0.5 size-4 shrink-0 text-red-400" />
      <p>
        {marks.some(failsNow) && <span className="font-medium">Failing now. </span>}Requests that failed in the {over[range]}:{' '}
        {bad.slice(0, 5).map((s, i) => (
          <span key={s.service}>{i > 0 && ', '}<Link to={servicePath(project, env, s.service, 'metrics')} className="font-medium underline decoration-zinc-500 underline-offset-2 hover:decoration-current">{s.service}</Link> {share(s.total.server_errors, s.total.requests)}</span>
        ))}{bad.length > 5 && ` and ${bad.length - 5} more`}
      </p>
    </div>
  )
}

// useEnvTraffic gives a project's requests; one that cannot tell shows none.
export function useEnvTraffic(project: string, env: string, range: MetricsRange, fresh: unknown) {
  return useResource<EnvTraffic | undefined>(['env-traffic', project, env, range, 'quiet'], () => api.envTraffic(project, env, range).catch(() => undefined), { keep: 3, again: fresh })
}
