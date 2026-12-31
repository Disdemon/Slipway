import { useEffect, useMemo, useState } from 'react'
import { api, type Metrics, type MetricsRange, type Service, type TimelineEvent } from '../api'
import { dayClock } from '../clock'
import { TimeChart, bytes, percent, type ChartMark } from '../charts'
import { useResource } from '../live'
import { Button, ErrorNote } from '../ui'
import { Between } from './Links'
import { TrafficSection } from './Traffic'
import { eventTitle } from './Timeline'
import type { HomeChart } from '../home'
import { Pin, thingOf } from './HomePanels'

// Metrics (ADR-014): each server's agent sends one-minute averages, which
// slipd keeps for 7 days, and an average of each hour for 30.

const RANGES: { id: MetricsRange; label: string }[] = [
  { id: '1h', label: 'Last hour' },
  { id: '6h', label: '6 hours' },
  { id: '24h', label: '24 hours' },
  { id: '7d', label: '7 days' },
  { id: '30d', label: '30 days' },
]

export const rate = (v: number) => `${bytes(v)}/s`

// useMetrics fetches a range, and again every minute, when a new point lands.
export function useMetrics<T = Metrics>(load: (r: MetricsRange) => Promise<T>, whose: string[]) {
  const [range, setRange] = useState<MetricsRange>('1h')
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => setTick((n) => n + 1), 60_000)
    return () => window.clearInterval(t)
  }, [])
  const res = useResource([...whose, range], () => load(range), { keep: whose.length, again: tick })
  return { range, setRange, res }
}

// toMarks turns timeline events (ADR-043) into chart marks: deploys,
// rollbacks and changes are lines, alerts are bands. withService names the
// service, on a server's charts.
export function toMarks(events: TimelineEvent[] | undefined, withService = false): ChartMark[] {
  const out: ChartMark[] = []
  for (const e of events ?? []) {
    const name = withService && e.service ? `${e.service}: ` : ''
    if (e.kind === 'alert') {
      // On a service's own charts, "Service down: shop/web" need not name it.
      const title = !withService && e.service && e.title.endsWith(e.service) ? e.title.split(': ')[0] : e.title
      out.push({ at: Date.parse(e.at), until: e.until ? Date.parse(e.until) : undefined, band: true,
        label: `${title}${e.status === 'firing' ? ' (firing)' : ''}`, detail: e.message })
    } else if (e.kind === 'deploy' || e.kind === 'rollback' || e.kind === 'change') {
      const changes = e.changes?.length ? e.changes.slice(0, 4).join('; ') + (e.changes.length > 4 ? `; ${e.changes.length - 4} more` : '') : ''
      out.push({ at: Date.parse(e.at), failed: e.status === 'failed',
        label: `${name}${eventTitle(e)}${e.status === 'failed' ? ' failed' : ''}`, detail: [/^Deploy #/.test(e.title) && e.title, eventTitle(e).toLowerCase() !== changes.toLowerCase() && changes].filter(Boolean).join(': ') || e.message })
    }
  }
  return out
}

export function RangePicker({ value, onChange }: { value: MetricsRange; onChange: (r: MetricsRange) => void }) {
  return (
    <div role="radiogroup" aria-label="Time range" className="flex rounded-lg border border-line bg-canvas p-0.5">
      {RANGES.map((r) => (
        <button key={r.id} type="button" role="radio" aria-checked={value === r.id} aria-label={r.label} onClick={() => onChange(r.id)}
          className={`h-6 whitespace-nowrap rounded-md px-2 text-xs sm:px-2.5 transition-colors ${value === r.id ? 'bg-raised text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
          <span className="max-sm:hidden">{r.label}</span><span className="sm:hidden">{r.id}</span>
        </button>
      ))}
    </div>
  )
}

export function columns(m?: Metrics) {
  const points = m?.points ?? []
  return {
    times: points.map((p) => Date.parse(p.at)),
    cpu: points.map((p) => p.cpu),
    mem: points.map((p) => p.memory_used),
    rx: points.map((p) => p.net_rx),
    tx: points.map((p) => p.net_tx),
    last: points[points.length - 1],
  }
}

function MetricsTable({ m, node }: { m: Metrics; node?: boolean }) {
  const rows = [...m.points].reverse()
  return (
    <div className="max-h-80 overflow-auto rounded-xl border border-line">
      <table className="w-full text-left text-xs tabular-nums">
        <thead className="sticky top-0 bg-panel text-zinc-500">
          <tr>
            <th className="px-3 py-2 font-medium">Time</th>
            <th className="px-3 py-2 text-right font-medium">CPU</th>
            <th className="px-3 py-2 text-right font-medium">Memory</th>
            <th className="px-3 py-2 text-right font-medium">Network in</th>
            <th className="px-3 py-2 text-right font-medium">Network out</th>
            {!node && <th className="px-3 py-2 text-right font-medium">Restarts</th>}
          </tr>
        </thead>
        <tbody className="divide-y divide-line text-zinc-300">
          {rows.map((p) => (
            <tr key={p.at}>
              <td className="px-3 py-1.5 text-zinc-400">{dayClock(p.at)}</td>
              <td className="px-3 py-1.5 text-right">{percent(p.cpu)}</td>
              <td className="px-3 py-1.5 text-right">{bytes(p.memory_used)}</td>
              <td className="px-3 py-1.5 text-right">{rate(p.net_rx)}</td>
              <td className="px-3 py-1.5 text-right">{rate(p.net_tx)}</td>
              {!node && <td className="px-3 py-1.5 text-right">{p.restarts ?? 0}</td>}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// ServiceMetricsTab charts a service's container.
export function ServiceMetricsTab({ s, services }: { s: Service; services: Service[] }) {
  const { project, environment: env, name } = s
  const { range, setRange, res } = useMetrics((r) => api.serviceMetrics(project, env, name, r), ['service-metrics', project, env, name])
  const [table, setTable] = useState(false)
  const m = res.data
  const c = useMemo(() => columns(m), [m])
  // What changed and what broke over the range, drawn on the charts; the
  // charts stand without it.
  const events = useResource(['timeline', project, env, name, range, 'quiet'], () => api.timeline(project, { environment: env, service: name, range }).catch(() => ({ events: [] })), { keep: 4, again: m })
  const marks = useMemo(() => toMarks(events.data?.events), [events.data])
  const limit = c.last?.memory_total || s.spec.memory_bytes || 0
  const restarts = c.last?.restarts ?? 0
  // Restarts in the last 10 minutes of data, as the restart-loop alert counts
  // them; a count that went down is a new container.
  const recent = useMemo(() => {
    const points = m?.points ?? []
    const last = points[points.length - 1]
    if (!last) return 0
    const from = Date.parse(last.at) - 10 * 60_000
    let n = 0
    let prev: number | undefined
    for (const p of points) {
      if (Date.parse(p.at) < from) continue
      const r = p.restarts ?? 0
      if (prev !== undefined && r > prev) n += r - prev
      prev = r
    }
    return n
  }, [m])
  const step = m?.step_seconds ?? 60
  const pin = (chart: HomeChart) => !s.preview && <Pin thing={{ kind: 'chart', chart, range, ...thingOf(s) }} />
  return (
    <div className="space-y-4 p-4 sm:p-6">
      <div className="flex items-center gap-2">
        <RangePicker value={range} onChange={setRange} />
        <Button size="sm" className="ml-auto" variant={table ? 'accent' : 'secondary'} aria-pressed={table} onClick={() => setTable((t) => !t)}>Table</Button>
      </div>
      {res.error && <ErrorNote>{res.error}</ErrorNote>}
      {!s.database && <TrafficSection s={s} range={range} fresh={m} marks={marks} table={table} />}
      <Between s={s} services={services} range={range} fresh={m} />
      {!s.database && !s.spec.site && m && <h3 className="pt-2 text-sm font-medium text-zinc-200">What it uses <span className="ml-2 text-xs font-normal text-zinc-500">{step / 60}-minute averages</span></h3>}
      {!s.spec.site && m && (table ? <MetricsTable m={m} /> : (
        <div className="grid gap-3 @2xl:grid-cols-2 @[100rem]:grid-cols-4">
          <TimeChart more={pin('cpu')} title="CPU (100% is one core)" value={c.last && percent(c.last.cpu)} times={c.times} step={step}
            series={[{ label: 'CPU', values: c.cpu }]} format={percent} minTop={10} loading={res.loading} marks={marks} />
          <TimeChart more={pin('memory')} title="Memory" value={c.last && bytes(c.last.memory_used)} times={c.times} step={step} binary
            series={[{ label: 'Memory', values: c.mem }]} format={bytes} loading={res.loading} marks={marks}
            reference={limit ? { value: limit, label: `limit ${bytes(limit)}` } : undefined} />
          <TimeChart more={pin('network')} title="Network" times={c.times} step={step} binary marks={marks}
            series={[{ label: 'In', values: c.rx }, { label: 'Out', values: c.tx }]} format={rate} loading={res.loading} />
          <section className="rounded-xl border border-line bg-panel p-4">
            <h4 className="text-xs font-medium text-zinc-400">Restarts since the last deploy</h4>
            <div className="mt-2 text-2xl font-semibold tabular-nums text-zinc-100">{c.last ? restarts : '—'}</div>
            <p className="mt-1 text-xs text-zinc-500">
              {recent >= 3
                ? `${recent} in the last 10 minutes: it keeps restarting. See its logs, or ask for a diagnosis.`
                : 'It starts again by itself when it stops.'}
            </p>
          </section>
        </div>
      ))}
      <p className="text-xs text-zinc-500">{s.spec.site ? 'It runs in no container, so it uses no memory or CPU of its own.' : "The server's agent samples every 10 seconds and sends one-minute averages. Slipway keeps those 7 days, and an average of each hour for 30 days."}
        Dots above a chart are deploys and changes, red lines are alerts: point at one to see what changed.</p>
    </div>
  )
}

// NodeMetrics charts a server, on its page.
export function NodeMetrics({ id, title }: { id: string; title: string }) {
  const { range, setRange, res } = useMetrics((r) => api.nodeMetrics(id, r), ['node-metrics', id])
  const m = res.data
  const c = useMemo(() => columns(m), [m])
  const events = useResource(['node-timeline', id, range, 'quiet'], () => api.nodeTimeline(id, range).catch(() => []), { keep: 2, again: m })
  const marks = useMemo(() => toMarks(events.data, true), [events.data])
  const step = m?.step_seconds ?? 60
  const last = c.last
  const pin = (chart: HomeChart) => <Pin thing={{ kind: 'chart', chart, range, node: id }} />
  return (
    <section aria-label={title} className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-sm font-semibold">{title}</h2>
        <RangePicker value={range} onChange={setRange} />
      </div>
      {res.error && <ErrorNote>{res.error}</ErrorNote>}
      {m && (
        <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
          <TimeChart more={pin('cpu')} title="CPU, all cores" value={last && percent(last.cpu)} times={c.times} step={step}
            series={[{ label: 'CPU', values: c.cpu }]} format={percent} minTop={100} loading={res.loading} marks={marks} />
          <TimeChart more={pin('memory')} title="Memory" value={last && bytes(last.memory_used)} times={c.times} step={step} binary
            series={[{ label: 'Memory', values: c.mem }]} format={bytes} loading={res.loading} marks={marks}
            reference={last?.memory_total ? { value: last.memory_total, label: `total ${bytes(last.memory_total)}` } : undefined} />
          <TimeChart more={pin('network')} title="Network" times={c.times} step={step} binary marks={marks}
            series={[{ label: 'In', values: c.rx }, { label: 'Out', values: c.tx }]} format={rate} loading={res.loading} />
        </div>
      )}
    </section>
  )
}
