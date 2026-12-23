import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, type EnvLogLine, type EnvLogs, type EnvMetrics, type Service, type ServiceSeries } from '../api'
import { Sparkline, TimeChart, bytes, percent } from '../charts'
import { healthOf, useCluster } from '../cluster'
import { ServiceTile } from '../logos'
import { useResource } from '../live'
import { Link, navigate, servicePath } from '../router'
import { Button, CopyButton, ErrorNote, Icon, Loading, Menu, StatusDot } from '../ui'
import { LogHistory } from './LogHistory'
import { Highlighted, Line, LogFrame, cleanLine, levelOf, useStick, type Level } from './LogLines'
import { RangePicker, rate, toMarks, useMetrics } from './Metrics'
import { FailingServices, RequestBars, number, over, share, useEnvTraffic } from './Traffic'

// Everything an environment's services print and use, together, so that a
// problem which crosses services is followed on one page. See
// docs/adr/0062-project-observability.md.

const MAX_SHOWN = 3000
const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

type Shown = 'all' | 'warn' | 'error'

export function ProjectLogs({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const [view, setView] = useState<'live' | 'history'>('live')
  const [picked, setPicked] = useState<string[]>([])
  const names = services.map((s) => s.name).sort()
  // A service deleted meanwhile is no longer asked for.
  const only = picked.filter((n) => names.includes(n))
  const search = useCallback((q: Parameters<typeof api.searchEnvLogs>[2]) => api.searchEnvLogs(project, env, q, only),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [project, env, only.join()])

  const controls = (
    <>
      <div className="flex shrink-0 rounded-lg border border-line bg-raised p-0.5 text-xs" role="group" aria-label="Which logs">
        {([['live', 'Live'], ['history', 'History']] as const).map(([v, label]) => (
          <button key={v} type="button" onClick={() => setView(v)} aria-pressed={view === v}
            className={`rounded-md px-3 py-1 ${view === v ? 'bg-hover text-zinc-100' : 'text-zinc-400 hover:text-zinc-200'}`}>{label}</button>
        ))}
      </div>
      <Menu className="max-h-80 overflow-y-auto" button={(open) => (
        <button type="button" aria-expanded={open} className="flex h-7 items-center gap-1.5 rounded-lg border border-line bg-raised px-2.5 text-xs text-zinc-200 hover:bg-hover">
          <Icon name="layers" className="size-3.5 text-zinc-500" />
          {only.length === 0 ? 'All services' : only.length === 1 ? only[0] : `${only.length} services`}
          <Icon name="chevron" className="size-3 text-zinc-500" />
        </button>
      )}>
        {() => (
          <>
            {names.map((n) => (
              <label key={n} className="flex cursor-pointer items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-sm text-zinc-300 hover:bg-hover">
                <input type="checkbox" checked={only.includes(n)} className="accent-[var(--color-accent)]"
                  onChange={(e) => setPicked(e.target.checked ? [...only, n] : only.filter((o) => o !== n))} />
                <span className="truncate">{n}</span>
              </label>
            ))}
            {only.length > 0 && (
              <button type="button" onClick={() => setPicked([])} className="mt-1 w-full rounded-lg border-t border-line px-2.5 py-1.5 text-left text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">Show all of them</button>
            )}
          </>
        )}
      </Menu>
    </>
  )
  if (services.length === 0) return <Nothing>Nothing runs in {env} yet. What your services print will be here, together.</Nothing>
  return (
    <div className="flex h-full min-h-0 flex-col gap-3 p-4 sm:p-6">
      {view === 'live'
        ? <Live project={project} env={env} only={only} controls={controls} />
        : <LogHistory id={`${project}/${env}/${only.join()}`} name={env} search={search} tabs={controls} onService={(n) => navigate(servicePath(project, env, n, 'logs'))} />}
    </div>
  )
}

function Live({ project, env, only, controls }: { project: string; env: string; only: string[]; controls: React.ReactNode }) {
  const [live, setLive] = useState(true)
  const [shown, setShown] = useState<Shown>('all')
  const [draft, setDraft] = useState('')
  const [query, setQuery] = useState('')
  const [lines, setLines] = useState<EnvLogLine[]>()
  const [away, setAway] = useState<EnvLogs['unavailable']>()
  const [error, setError] = useState('')
  const after = useRef<Record<string, string>>({})
  // Held still, it asks for nothing, and catches up when it goes on.
  const liveRef = useRef(live)
  liveRef.current = live
  const list = useMemo(() => (lines ?? []).filter((l) => {
    if (shown === 'all') return true
    const level = levelOf(l.line)
    return level === 'error' || (shown === 'warn' && level === 'warn')
  }), [lines, shown])
  const stick = useStick(list)

  useEffect(() => {
    let stopped = false
    let asking = false
    let first = true
    setLines(undefined)
    after.current = {}
    const ask = async () => {
      // A tab in the background asks for nothing, and catches up on return.
      if (asking || (!first && (document.hidden || !liveRef.current))) return
      asking = true
      try {
        const r = await api.envLogs(project, env, { services: only, q: query, lines: first ? 200 : 1000, after: after.current })
        if (stopped) return
        after.current = r.after
        setAway(r.unavailable)
        setError('')
        setLines((was) => first || !was ? r.lines : r.lines.length ? [...was, ...r.lines].slice(-MAX_SHOWN) : was)
        first = false
      } catch (e) {
        if (!stopped) setError(message(e))
      } finally {
        asking = false
      }
    }
    void ask()
    const t = window.setInterval(ask, 2000)
    return () => {
      stopped = true
      window.clearInterval(t)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [project, env, query, only.join()])

  // Typing searches once it settles.
  useEffect(() => {
    const t = window.setTimeout(() => setQuery(draft.trim()), 350)
    return () => window.clearTimeout(t)
  }, [draft])
  const open = useCallback((n: string) => navigate(servicePath(project, env, n, 'logs')), [project, env])

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        {controls}
        <select value={shown} onChange={(e) => setShown(e.target.value as Shown)} aria-label="Which lines"
          className="h-7 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent">
          <option value="all">Every line</option>
          <option value="warn">Warnings and errors</option>
          <option value="error">Errors</option>
        </select>
        <div className="relative min-w-40 flex-1" role="search">
          <Icon name="search" className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-zinc-500" />
          <input value={draft} onChange={(e) => setDraft(e.target.value)} maxLength={200} placeholder="Search recent lines" aria-label="Search output"
            className="h-7 w-full rounded-lg border border-line bg-raised pl-8 pr-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-500 focus:border-accent" />
        </div>
        <Button size="sm" aria-pressed={live} title={live ? 'New lines appear by themselves. Click to hold still.' : 'Show new lines again'} onClick={() => setLive(!live)}>
          <span aria-hidden className={`size-1.5 rounded-full ${live && !error ? 'animate-pulse bg-emerald-400' : 'bg-zinc-500'}`} />
          {live ? 'Pause' : 'Resume'}
        </Button>
        {list.length > 0 && <CopyButton text={list.map((l) => `${l.time ?? ''} ${l.service} ${l.line}`.trim()).join('\n')} label="Copy all" />}
      </div>
      {error && <ErrorNote>{lines ? 'New lines stopped coming in, trying again: ' : ''}{error}</ErrorNote>}
      {away && away.length > 0 && (
        <p className="text-xs text-amber-300" title={away.map((u) => `${u.service}: ${u.error}`).join('\n')}>
          Without {away.map((u) => u.service).join(', ')}: {away[0].error}.
        </p>
      )}
      {!lines ? !error && <Loading className="" /> : (
        <LogFrame stick={stick} label={`Output of ${env}`}>
          {list.length > 0 ? list.map((l, i) => <EnvLine key={i} service={l.service} time={l.time} line={l.line} mark={query} onService={open} />) : (
            <p className="px-4 py-6 text-center font-sans text-sm text-zinc-500">
              {query ? `No line has “${query}”.` : lines.length > 0 ? 'No errors in the recent lines.' : 'Nothing printed yet. New lines appear here by themselves.'}
            </p>
          )}
        </LogFrame>
      )}
    </>
  )
}

const EnvLine = memo(function EnvLine({ service, time, line, mark, onService }: EnvLogLine & { mark?: string; onService: (name: string) => void }) {
  const body = cleanLine(line)
  const level: Level = levelOf(body)
  return <Line stamp={time} service={service} onService={onService} level={level}>{mark ? <Highlighted text={body} q={mark} /> : body || ' '}</Line>
})

const Nothing = ({ children }: { children: React.ReactNode }) => (
  <div className="grid h-full place-items-center p-8"><p className="max-w-sm text-center text-sm text-zinc-500">{children}</p></div>
)

// total adds up the services at every time any of them has. One whose newest
// minute has not come in yet counts with the one before, so that a total
// does not dip at its end.
function total(m: EnvMetrics | undefined, of: (s: ServiceSeries) => number[]) {
  const list = m?.services ?? []
  const times = [...new Set(list.flatMap((s) => s.at))].sort((a, b) => a - b)
  const sums = new Array<number>(times.length).fill(0)
  const late = 2.5 * (m?.step_seconds ?? 60)
  for (const s of list) {
    const values = of(s)
    let j = -1
    times.forEach((t, i) => {
      while (j + 1 < s.at.length && s.at[j + 1] <= t) j++
      if (j >= 0 && t - s.at[j] <= late) sums[i] += values[j]
    })
  }
  return { times: times.map((t) => t * 1000), sums }
}

const newest = (v: number[]) => v[v.length - 1]

export function ProjectMetrics({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const { range, setRange, res } = useMetrics((r) => api.envMetrics(project, env, r), `${project}/${env}`)
  const cluster = useCluster()
  const m = res.data
  const cpu = useMemo(() => total(m, (s) => s.cpu), [m])
  const memory = useMemo(() => total(m, (s) => s.memory), [m])
  const rx = useMemo(() => total(m, (s) => s.net_rx), [m])
  const tx = useMemo(() => total(m, (s) => s.net_tx), [m])
  const events = useResource(() => api.timeline(project, { environment: env, range }).catch(() => ({ events: [] })), [project, env, range, m])
  const marks = useMemo(() => toMarks(events.data?.events, true), [events.data])
  const step = m?.step_seconds ?? 60
  const [by, setBy] = useState<'memory' | 'cpu' | 'requests'>('memory')
  const traffic = useEnvTraffic(project, env, range, m).data
  const visited = !!traffic && traffic.total.requests > 0
  const requestsOf = (name: string) => traffic?.services.find((t) => t.service === name)
  const asked = (name: string) => requestsOf(name)?.total.requests ?? -1
  const rows = useMemo(() => (m?.services ?? []).flatMap((x) => {
    const service = services.find((s) => s.name === x.service)
    return service ? [{ x, service }] : []
  }).sort((a, b) => (by === 'requests' ? asked(b.x.service) - asked(a.x.service) : (newest(b.x[by]) ?? -1) - (newest(a.x[by]) ?? -1))),
  // eslint-disable-next-line react-hooks/exhaustive-deps
  [m, services, by, traffic])

  // One scale for all, so that a busy service looks busy.
  const topCPU = useMemo(() => rows.reduce((n, { x }) => x.cpu.reduce((a, b) => Math.max(a, b), n), 10) * 1.1, [rows])

  if (services.length === 0) return <Nothing>Nothing runs in {env} yet. What your services use will be here, side by side.</Nothing>
  if (!m) return res.error ? <div className="p-6"><ErrorNote>{res.error}</ErrorNote></div> : <Loading className="p-6" rows={6} />
  return (
    <div className="mx-auto max-w-7xl space-y-4 p-4 sm:p-6">
      <div className="flex flex-wrap items-center gap-2">
        <RangePicker value={range} onChange={setRange} />
        <span className="text-xs text-zinc-500 max-sm:hidden">All of {env} together, then each service</span>
      </div>
      {res.error && <ErrorNote>{res.error}</ErrorNote>}
      {visited && <FailingServices project={project} env={env} traffic={traffic} range={range} marks={marks} />}
      {visited && (
        <RequestBars title={`Requests: ${number(traffic.total.requests)}, ${share(traffic.total.server_errors, traffic.total.requests)} failed`} t={traffic} marks={marks} />
      )}
      <div className="grid gap-3 lg:grid-cols-3">
        <TimeChart title="CPU (100% is one core)" value={cpu.sums.length > 0 && percent(newest(cpu.sums))} times={cpu.times} step={step}
          series={[{ label: 'CPU', values: cpu.sums }]} format={percent} minTop={10} loading={res.loading} marks={marks} />
        <TimeChart title="Memory" value={memory.sums.length > 0 && bytes(newest(memory.sums))} times={memory.times} step={step} binary
          series={[{ label: 'Memory', values: memory.sums }]} format={bytes} loading={res.loading} marks={marks} />
        <TimeChart title="Network" times={rx.times} step={step} binary marks={marks}
          series={[{ label: 'In', values: rx.sums }, { label: 'Out', values: tx.sums }]} format={rate} loading={res.loading} />
      </div>
      <section className="overflow-hidden rounded-xl border border-line bg-panel">
        <table className="w-full text-left text-sm">
          <thead className="border-b border-line text-xs text-zinc-500">
            <tr>
              <th scope="col" className="px-4 py-2.5 font-medium">Service</th>
              {([['cpu', 'CPU'], ['memory', 'Memory'], ...(visited ? [['requests', 'Requests']] as const : [])] as const).map(([id, label]) => (
                <th key={id} scope="col" aria-sort={by === id ? 'descending' : undefined} className={`px-4 py-2.5 font-medium ${id === 'requests' ? 'max-md:hidden' : ''}`}>
                  <button type="button" onClick={() => setBy(id)} title={`Most ${label} first`} className={`flex items-center gap-1 whitespace-nowrap hover:text-zinc-200 ${by === id ? 'text-zinc-200' : ''}`}>
                    {label}<span className="-ml-1 max-sm:hidden">, {over[range]}</span>{by === id && <Icon name="chevron" className="size-3" />}
                  </button>
                </th>
              ))}
              <th scope="col" className="px-4 py-2.5 font-medium max-lg:hidden">Network now</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-line">
            {rows.map(({ x, service: s }) => {
              const limit = s.spec.memory_bytes ? s.spec.memory_bytes * Math.max(1, s.replicas) : 0
              const now = { cpu: newest(x.cpu), memory: newest(x.memory), rx: newest(x.net_rx), tx: newest(x.net_tx) }
              const times = x.at.map((t) => t * 1000)
              const tight = limit > 0 && (now.memory ?? 0) > 0.9 * limit
              const h = healthOf(s, cluster.data?.nodes ?? [])
              const got = requestsOf(s.name)?.total
              return (
                <tr key={s.id} className="cursor-pointer hover:bg-hover/60" onClick={() => navigate(servicePath(project, env, s.name, 'metrics'))}>
                  <td className="w-px whitespace-nowrap px-4 py-3">
                    <span className="flex items-center gap-3">
                      <ServiceTile service={s} size="sm" className="max-sm:hidden" />
                      <span title={h.label}><StatusDot tone={h.tone} /></span>
                      <Link to={servicePath(project, env, s.name, 'metrics')} className="max-w-32 truncate font-medium text-zinc-100 sm:max-w-52">{s.name}</Link>
                    </span>
                  </td>
                  <td className="px-4 py-3">
                    <span className="flex items-center gap-4 max-sm:block">
                      <span className="w-14 shrink-0 tabular-nums text-zinc-200">{now.cpu === undefined ? '—' : percent(now.cpu)}</span>
                      <Sparkline times={times} values={x.cpu} step={step} top={topCPU} label={`CPU of ${s.name}`} />
                    </span>
                  </td>
                  <td className="px-4 py-3">
                    <span className="flex items-center gap-4 max-sm:block">
                      <span className="w-32 shrink-0 tabular-nums max-sm:w-auto">
                        <span className={tight ? 'text-amber-300' : 'text-zinc-200'}>{now.memory === undefined ? '—' : bytes(now.memory)}</span>
                        {limit > 0 && now.memory !== undefined && <span className="text-xs text-zinc-500 max-sm:hidden"> of {bytes(limit)}</span>}
                      </span>
                      <Sparkline times={times} values={x.memory} step={step} top={limit || undefined} label={`Memory of ${s.name}`} />
                    </span>
                  </td>
                  {visited && (
                    <td className="whitespace-nowrap px-4 py-3 tabular-nums text-zinc-200 max-md:hidden">
                      {got ? number(got.requests) : '—'}
                      {!!got?.server_errors && <span className="ml-2 text-xs text-red-400">{share(got.server_errors, got.requests)} failed</span>}
                    </td>
                  )}
                  <td className="whitespace-nowrap px-4 py-3 text-xs tabular-nums text-zinc-400 max-lg:hidden">{now.rx === undefined ? '—' : <>in {rate(now.rx)}<br />out {rate(now.tx)}</>}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </section>
      <p className="text-xs text-zinc-500">Dashed lines are deploys and changes, red bands are alerts: point at one to see which. CPU lines share one scale. A memory line is drawn against the service's limit where it has one.</p>
    </div>
  )
}
