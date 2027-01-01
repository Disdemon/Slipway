import { useEffect, useMemo, useState } from 'react'
import { api, type Build, type Deploy, type LogLine, type Node, type Plan, type Service } from '../api'
import { TimeChart, bytes, percent } from '../charts'
import { clock, exact } from '../clock'
import { healthOf, plural, privateHost, publicAddress, references } from '../cluster'
import type { Health } from '../diagnose'
import { justLive, seeLive } from '../golive'
import { useResource } from '../live'
import { queryOf, saidOf, searchLogs, usualAsk } from '../logs'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { notNow, offered } from '../website'
import { Link, serverPath, servicePath, type PanelTab } from '../router'
import { Button, CopyButton, ErrorNote, Host, Icon, IconButton, Skeleton, StatusDot, duration, toast } from '../ui'
import { Heading, Line, Tile } from './DatabaseOverview'
import { Deployments, openBuild } from './Deployments'
import { columns } from './Metrics'
import { PlanCard } from './Plans'
import { millis, number, RequestBars, share } from './Traffic'

// The first page of an app: what runs, how it is doing, and when it is broken
// what to do about it (ADR-110). A database has its own (DatabaseOverview).

type Props = {
  s: Service
  siblings: Service[]
  nodes: Node[]
  deploys: Deploy[]
  builds: Build[]
  health: Health
  // plan is a fix that waits for someone's yes: the shortest way out.
  plan?: Plan
  open: string | null | undefined
  onOpen: (key: string | null) => void
  onRollback?: (d: Deploy) => void
  onDiagnose?: (d: Deploy) => void
  onCancel?: (b: Build) => void
  go: (t: PanelTab) => void
}

export function AppOverview({ s, siblings, nodes, deploys, builds, health, plan, open, onOpen, onRollback, onDiagnose, onCancel, go }: Props) {
  const [minute, setMinute] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => { if (!document.hidden) setMinute((n) => n + 1) }, 60_000)
    return () => window.clearInterval(t)
  }, [])
  const deploy = useCan('developer')
  const broken = health.tone === 'bad'
  const running = openBuild(builds)
  // What is on its way or went wrong comes before how it did.
  const urgent = broken || !!running || s.deploy.status !== 'succeeded'
  const started = deploys.some((d) => d.status === 'succeeded')
  const releases = (
    <section>
      <Heading title={broken ? 'What changed last' : 'Deployments'}>
        <Button size="sm" variant="ghost" onClick={() => go('deployments')}>See all</Button>
      </Heading>
      <Deployments service={s} deploys={deploys} builds={builds} open={open === undefined ? running : open} onOpen={onOpen} onRollback={onRollback} onDiagnose={onDiagnose} onCancel={onCancel} few={2} broken={broken} />
    </section>
  )
  return (
    <div className="space-y-6 p-4 sm:p-6">
      {plan && <PlanCard plan={plan} />}
      {health.tone === 'ok' && <Live s={s} deploys={deploys} go={go} />}
      {urgent && releases}
      {broken && <LastLines s={s} go={go} />}
      {!urgent && deploy && <SiteOffer s={s} />}
      {started && <Doing s={s} since={deploys.find((d) => d.number === s.deploy.number && d.status === 'succeeded')?.created_at} again={minute} go={go} />}
      <div className="grid items-start gap-6 [&>*]:min-w-0 @3xl:grid-cols-2 @3xl:gap-4">
        <Reach s={s} nodes={nodes} go={go} />
        <WorksWith s={s} siblings={siblings} nodes={nodes} go={go} />
      </div>
      {!urgent && releases}
    </div>
  )
}

const card = 'card overflow-hidden rounded-xl border border-line bg-panel'

// Live says where an app is, the first time it is online.
function Live({ s, deploys, go }: { s: Service; deploys: Deploy[]; go: (t: PanelTab) => void }) {
  const [gone, setGone] = useState(false)
  const deploy = useCan('developer')
  const host = publicAddress(s)
  if (gone || !host || s.preview || !justLive(s, deploys)) return null
  const free = !s.path_of?.length && s.domains.every((d) => d.host.endsWith('.sslip.io'))
  return (
    <section aria-label={`${s.name} is live`} className="flex flex-wrap items-center gap-x-3 gap-y-2.5 rounded-xl border border-emerald-500/35 bg-emerald-500/[0.06] py-2.5 pl-4 pr-2.5 text-sm">
      <p role="status" className="flex min-w-0 flex-1 basis-64 items-center gap-2.5">
        <Icon name="check" className="size-4 shrink-0 text-emerald-300" />
        <span className="min-w-0"><span className="font-medium text-zinc-100">It’s live</span> <span className="text-zinc-400">at <span className="text-zinc-200 [overflow-wrap:anywhere]"><Host name={host} /></span></span></span>
      </p>
      <span className="flex items-center gap-1.5">
        {free && deploy && <Button size="sm" variant="ghost" onClick={() => go('domains')}>Add your domain</Button>}
        <CopyButton text={`https://${host}`} label="Copy" />
        <a href={`https://${host}`} target="_blank" rel="noreferrer" className="inline-flex h-7 items-center gap-1.5 rounded-lg bg-accent px-2.5 text-xs font-medium text-accent-ink hover:brightness-110 max-md:h-9">Open<Icon name="external" className="size-3.5" /></a>
        <IconButton icon="x" label="Close" onClick={() => { seeLive(s); setGone(true) }} />
      </span>
    </section>
  )
}

// SiteOffer suggests to serve an app that is only files without a container
// (ADR-121). It is made once: "Not now" is remembered.
function SiteOffer({ s }: { s: Service }) {
  const [gone, setGone] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  if (gone || !offered(s)) return null
  return (
    <section aria-label="A suggestion" className="rounded-xl border border-accent/40 bg-accent/5 px-4 py-3.5 text-sm">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
        <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-raised text-accent-strong ring-1 ring-line max-sm:hidden"><Icon name="file" /></span>
        <div className="min-w-0 flex-1 basis-72">
          <h3 className="font-medium text-zinc-100">{s.name} is only files, so it needs no container</h3>
          <p className="mt-0.5 text-xs text-zinc-400">Slipway can serve them itself, so the container is removed and its memory is free for other apps. Its address and history stay. {s.review_changes ? 'You review the change before it is deployed.' : 'This deploys it now, and the current version stays online until it is ready.'} You can switch back under Settings → Website.</p>
        </div>
        <span className="flex shrink-0 flex-wrap gap-1.5">
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => { notNow(s); setGone(true) }}>Not now</Button>
          <Button size="sm" variant="accent" busy={busy} onClick={async () => {
            setBusy(true)
            setError('')
            try {
              await api.changeSettings(s.project, s.environment, s.name, { site: {} })
              toast(s.review_changes ? 'Saved. Deploy it when you are ready' : `${s.name} is moving out of its container`)
              setGone(true)
            } catch (e) {
              setError(e instanceof Error ? e.message : String(e))
            }
            setBusy(false)
          }}>Serve without a container</Button>
        </span>
      </div>
      {error && <div className="mt-3"><ErrorNote>{error}</ErrorNote></div>}
    </section>
  )
}

// LastLines is what a broken app said last. It is asked for once: the live
// lines are in the Logs tab.
function LastLines({ s, go }: { s: Service; go: (t: PanelTab) => void }) {
  const { project, environment, name } = s
  const [lines, setLines] = useState<LogLine[]>()
  useEffect(() => {
    let stale = false
    searchLogs({ project, environment, service: name }, { ...queryOf(usualAsk), limit: 8 }, [])
      .then((r) => !stale && setLines(r.entries)).catch(() => !stale && setLines([]))
    return () => { stale = true }
  }, [project, environment, name])
  if (!lines?.length) return null
  return (
    <section>
      <Heading title="What it said last"><Button size="sm" variant="ghost" onClick={() => go('logs')}>Open logs</Button></Heading>
      <ol className="overflow-hidden rounded-xl border border-line bg-sunken px-4 py-3 font-mono text-xs leading-relaxed">
        {[...lines].sort((a, b) => a.time.localeCompare(b.time)).map((l, i) => {
          const said = saidOf(l)
          return (
            <li key={i} className="flex gap-3">
              <span title={exact(l.time)} className="shrink-0 tabular-nums text-zinc-500">{clock(l.time)}</span>
              <span className={`min-w-0 [overflow-wrap:anywhere] ${said.level === 'error' ? 'text-rose-300' : said.level === 'warn' ? 'text-amber-200' : 'text-zinc-300'}`}>{said.title}{said.rest.map(([k, v]) => `  ${k}=${v}`).join('')}</span>
            </li>
          )
        })}
      </ol>
    </section>
  )
}

// Doing is a day of the app: its visitors, or what it uses if it has none.
function Doing({ s, since, again, go }: { s: Service; since?: string; again: number; go: (t: PanelTab) => void }) {
  const { project, environment: env, name } = s
  const traffic = useResource(['service-traffic', project, env, name, '24h'], () => api.serviceTraffic(project, env, name, '24h'), { again })
  const use = useResource(['service-metrics', project, env, name, '24h'], () => api.serviceMetrics(project, env, name, '24h'), { again })
  const c = useMemo(() => columns(use.data), [use.data])
  const t = traffic.data
  const visited = !!t && t.total.requests > 0
  const grid = 'grid grid-cols-2 gap-3 @2xl:grid-cols-4'
  const title = <Heading title="The last 24 hours"><Button size="sm" variant="ghost" onClick={() => go('metrics')}>All metrics</Button></Heading>
  if ((!t && !traffic.error) || (!use.data && !use.error)) {
    return <section>{title}<div role="status" className={grid} aria-label="Loading">{[0, 1, 2, 3].map((i) => <Skeleton key={i} className="h-24 rounded-xl" />)}</div></section>
  }
  const none = <span className="text-zinc-500">–</span>
  const limit = c.last?.memory_total || s.spec.memory_bytes || 0
  const full = limit && c.last ? c.last.memory_used / limit : 0
  const step = use.data?.step_seconds ?? 60
  const age = <Tile label={s.spec.site ? 'Online for' : 'This version'} value={since ? duration(since, new Date().toISOString()) : none} note={s.spec.site ? 'since its last deploy' : 'since it was deployed'} />
  const memory = <Tile label="Memory now" value={c.last ? bytes(c.last.memory_used) : none} note={limit ? `of ${bytes(limit)}` : 'no limit set'} share={limit ? full : undefined} tone={full > 0.9 ? 'bad' : full > 0.75 ? 'warn' : 'ok'} />
  const cpu = <Tile label="CPU now" value={c.last ? percent(c.last.cpu) : none} note="100% is one core" />
  return (
    <section>
      {title}
      {visited ? (
        <div className="space-y-3">
          <dl className={grid}>
            <Tile label="Requests" value={number(t.total.requests)} note={`${bytes(t.total.bytes)} sent`} />
            <Tile label="Failed" value={<span className={t.total.server_errors / t.total.requests >= 0.01 ? 'text-rose-300' : ''}>{share(t.total.server_errors, t.total.requests)}</span>} note={t.total.server_errors ? plural(t.total.server_errors, 'server error') : 'no server errors'} />
            <Tile label="Typical response" value={millis(t.total.p50_ms)} note={`1 in 20 took over ${millis(t.total.p95_ms)}`} />
            {s.spec.site ? age : memory}
          </dl>
          <RequestBars title={`Requests every ${t.step_seconds / 60} minutes`} t={t} loading={traffic.loading} />
        </div>
      ) : s.spec.site ? (
        <dl className={grid}><Tile label="Requests" value="0" note={s.domains.length ? 'nobody has visited it yet' : 'it has no domain yet'} />{age}</dl>
      ) : (
        <div className="space-y-3">
          <dl className={grid}>
            {cpu}{memory}
            <Tile label="Restarts" value={c.last ? (c.last.restarts ?? 0).toLocaleString() : none} note="since the last deploy" />
            {age}
          </dl>
          {c.times.length > 1 && (
            <div className="grid gap-3 @2xl:grid-cols-2">
              <TimeChart title="CPU (100% is one core)" times={c.times} step={step} series={[{ label: 'CPU', values: c.cpu }]} format={percent} minTop={10} loading={use.loading} />
              <TimeChart title="Memory" times={c.times} step={step} binary series={[{ label: 'Memory', values: c.mem }]} format={bytes} loading={use.loading} reference={limit ? { value: limit, label: `limit ${bytes(limit)}` } : undefined} />
            </div>
          )}
        </div>
      )}
      {use.error && !use.data && <ErrorNote>{use.error}</ErrorNote>}
    </section>
  )
}

// Reach is where the app is found, from outside and by the others.
function Reach({ s, nodes, go }: { s: Service; nodes: Node[]; go: (t: PanelTab) => void }) {
  const deploy = useCan('developer')
  const hosts = [...s.domains.map((d) => d.host), ...(s.path_of ?? []).map((p) => p.host + p.path)]
  const copies = (s.replica_status ?? []).filter((r) => !r.leaving)
  const on = [...new Set(copies.length ? copies.flatMap((r) => r.node_id ?? []) : s.node_id ? [s.node_id] : [])]
  const address = privateHost(s)
  return (
    <section>
      <Heading title="Where it is" />
      <dl className={`${card} divide-y divide-line text-sm`}>
        {hosts.slice(0, 3).map((h, i) => (
          <Line key={h} label={i ? 'And at' : 'On the internet'} action={<CopyButton text={`https://${h}`} />}>
            <a href={`https://${h}`} target="_blank" rel="noreferrer" className="inline-flex max-w-full items-center gap-1.5 hover:text-accent-strong"><span className="truncate">{h}</span><Icon name="external" className="size-3 shrink-0 text-zinc-500" /></a>
          </Line>
        ))}
        {hosts.length > 3 && <Line label="And more"><button type="button" onClick={() => go('domains')} className="hover:text-accent-strong">{hosts.length - 3} more in Domains</button></Line>}
        {!hosts.length && (
          <Line label="On the internet" action={deploy && <Button size="sm" onClick={() => go('domains')}><Icon name="plus" className="size-3.5" />Add a domain</Button>}>
            Not reachable from outside
          </Line>
        )}
        {!s.spec.site && <Line label={`Private address, for apps in ${s.environment}`} action={<CopyButton text={address} />}><span className="block truncate font-mono" title={address}>{address}</span></Line>}
        {on.length > 0 && (
          <Line label={copies.length > 1 ? `${copies.length} replicas, on` : s.spec.site ? 'Served as files, without a container, by' : 'Runs on'}>
            <span className="flex flex-wrap gap-x-3">{on.map((id) => <Link key={id} to={serverPath(id)} className="hover:text-accent-strong">{nodes.find((n) => n.id === id)?.hostname ?? id}</Link>)}</span>
          </Line>
        )}
      </dl>
    </section>
  )
}

// WorksWith lists the apps and databases it uses, and those that use it.
function WorksWith({ s, siblings, nodes, go }: { s: Service; siblings: Service[]; nodes: Node[]; go: (t: PanelTab) => void }) {
  const deploy = useCan('developer')
  const uses = references(s)
  const others = siblings.filter((o) => o.name !== s.name)
  const list = [
    ...others.filter((o) => uses.includes(o.name)).map((o) => ({ o, how: `${s.name} uses it` })),
    ...others.filter((o) => !uses.includes(o.name) && references(o).includes(s.name)).map((o) => ({ o, how: `uses ${s.name}` })),
  ]
  return (
    <section>
      <Heading title="Works with" />
      <div className={card}>
        {list.length > 0 && (
          <ul className="divide-y divide-line">
            {list.map(({ o, how }) => {
              const h = healthOf(o, nodes)
              return (
                <li key={o.id}>
                  <Link to={servicePath(o.project, o.environment, o.name)} keepScroll className="flex items-center gap-3 px-4 py-2.5 hover:bg-hover/60">
                    <ServiceTile service={o} size="sm" />
                    <span className="min-w-0 flex-1"><span className="block truncate text-sm text-zinc-200">{o.name}</span><span className="block truncate text-xs text-zinc-500">{how}</span></span>
                    <span className="flex items-center gap-2 text-xs text-zinc-400"><StatusDot tone={h.tone} />{h.short ?? h.label}</span>
                  </Link>
                </li>
              )
            })}
          </ul>
        )}
        {(!list.length || (deploy && others.length > list.length)) && (
          <div className={`flex items-center gap-3 px-4 py-3 text-xs text-zinc-500 ${list.length ? 'border-t border-line' : ''}`}>
            <span className="min-w-0 flex-1">{list.length ? 'Give it another database or app to use.' : 'It uses no database or other app yet.'}</span>
            {deploy && others.length > 0 && <Button size="sm" onClick={() => go('variables')}>Connect</Button>}
          </div>
        )}
      </div>
    </section>
  )
}
