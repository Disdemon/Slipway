import { useInfiniteQuery } from '@tanstack/react-query'
import { useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { api, PRODUCTION, type BackupRecord, type DeployRecord, type DNSStatus, type Node, type Project, type RecordQuery, type Service, type UptimeCheck } from '../api'
import { bytes } from '../charts'
import { healthOf, plural, rank, useCluster } from '../cluster'
import { queries, useResource } from '../live'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { setPrefs, usePrefs } from '../prefs'
import { inOrder, useProjectPrefs } from '../projects'
import { Link, navigate, servicePath, useSearch, type EverythingTab, type PanelTab } from '../router'
import { Button, duration, ErrorNote, Field, Icon, Input, Loading, Modal, Page, Pill, shortCommit, Status, Tabs, Time, type Tone } from '../ui'
import { stateOf, type Visitors } from './Canvas'
import { schedules } from '../engines'
import { Select, statusTone as backupTone } from './Database'
import { buildState, capital } from './Deployments'
import { ServiceViews, Together, usePicked } from './ServiceList'
import { pct, statusTone as checkTone } from './Uptime'

// Every app, domain, deployment and backup of all projects, with filters that
// are in the address and can be saved (ADR-099).

type Filter = { q: string; project: string; env: string; status: string; show: string }
const keys = ['q', 'project', 'env', 'status', 'show'] as const

const pathOf = (tab: EverythingTab, f: Partial<Filter>) => {
  const p = new URLSearchParams(keys.flatMap((k) => (f[k] ? [[k, f[k]]] : [])))
  return `/everything${tab === 'apps' ? '' : `/${tab}`}${p.size ? `?${p}` : ''}`
}

const statuses: Record<EverythingTab, { id: string; label: string }[]> = {
  apps: [{ id: '', label: 'Any status' }, { id: 'trouble', label: 'Needs attention' }, { id: 'busy', label: 'Deploying' }, { id: 'ok', label: 'Running' }, { id: 'waiting', label: 'Changes to review' }],
  domains: [{ id: '', label: 'Any status' }, { id: 'trouble', label: 'Needs attention' }, { id: 'ok', label: 'Up' }, { id: 'idle', label: 'Not checked' }],
  deployments: [{ id: '', label: 'Any result' }, { id: 'pending', label: 'In progress' }, { id: 'failed', label: 'Failed' }, { id: 'succeeded', label: 'Deployed' }],
  backups: [{ id: '', label: 'Any status' }, { id: 'trouble', label: 'Needs attention' }, { id: 'ok', label: 'Backed up' }],
}
const runs = [{ id: '', label: 'Any result' }, { id: 'failed', label: 'Failed' }, { id: 'succeeded', label: 'Done' }]
const envs = [{ id: '', label: 'All environments' }, { id: PRODUCTION, label: 'Production' }, { id: 'other', label: 'Other than production' }]
const names: Record<EverythingTab, string> = { apps: 'Apps', domains: 'Domains', deployments: 'Deployments', backups: 'Backups' }
const things: Record<EverythingTab, string> = { apps: 'an app', domains: 'a domain', deployments: 'a deployment', backups: 'an app' }

export function EverythingPage({ tab }: { tab: EverythingTab }) {
  const search = useSearch()
  const f = useMemo(() => {
    const p = new URLSearchParams(search)
    return Object.fromEntries(keys.map((k) => [k, p.get(k) ?? ''])) as Filter
  }, [search])
  const cluster = useCluster()
  const data = cluster.data
  const set = (change: Partial<Filter>) => navigate(pathOf(tab, { ...f, ...change }), { replace: true, keepScroll: true })
  const own = (data?.services ?? []).filter((s) => (!f.project || s.project === f.project) && inEnv(s.environment, f.env))
  const domains = (data?.services ?? []).reduce((n, s) => n + s.domains.length, 0)
  const count = (n: number) => <span className="ml-1.5 text-xs tabular-nums text-zinc-500">{n}</span>
  const bar = <Filters tab={tab} f={f} set={set} projects={data?.projects ?? []} services={data?.services ?? []} />
  const props = { f, services: own, bar }
  return (
    <Page title="Everything" about="The apps, domains, deployments and backups of all your projects.">
      <Saved now={pathOf(tab, f)} />
      <div className="h-10 border-b border-line">
        <Tabs value={tab} onChange={(t) => navigate(pathOf(t, { ...f, status: '', show: '' }))} className="h-[calc(100%+1px)] overflow-x-auto overflow-y-hidden [scrollbar-width:none] max-sm:[&>button]:px-2 [&>button]:shrink-0"
          tabs={[{ id: 'apps', label: <>Apps{data && count(data.services.length)}</> }, { id: 'domains', label: <>Domains{data && count(domains)}</> }, { id: 'deployments', label: 'Deployments' }, { id: 'backups', label: 'Backups' }]} />
      </div>
      {cluster.error && <ErrorNote>{cluster.error}</ErrorNote>}
      {!data ? !cluster.error && <Loading rows={6} />
        : tab === 'apps' ? <Apps {...props} nodes={data.nodes} reload={cluster.reload} />
        : tab === 'domains' ? <Domains {...props} />
        : tab === 'deployments' ? <Deploys {...props} nodes={data.nodes} />
        : <Backups {...props} />}
    </Page>
  )
}

const inEnv = (env: string, want: string) => !want || (want === 'other' ? env !== PRODUCTION : env === want)
const has = (f: Filter, ...of: (string | undefined)[]) => {
  const q = f.q.trim().toLowerCase()
  return !q || of.some((x) => x?.toLowerCase().includes(q))
}
// matches says whether something in a state is what the filter asks for.
const matches = (status: string, tone: Tone) => !status || (status === 'trouble' ? tone === 'bad' || tone === 'warn' : tone === status)

/* Filters */

function Filters({ tab, f, set, projects, services }: { tab: EverythingTab; f: Filter; set: (c: Partial<Filter>) => void; projects: Project[]; services: Service[] }) {
  const [typed, setTyped] = useState(f.q)
  const kept = useProjectPrefs()
  // What a saved filter or the back button brings replaces what was typed.
  useEffect(() => setTyped((t) => (t.trim() === f.q ? t : f.q)), [f.q])
  useEffect(() => {
    if (typed.trim() === f.q) return
    const t = window.setTimeout(() => set({ q: typed.trim() }), 250)
    return () => window.clearTimeout(t)
  })
  return (
    <>
      <span className="relative w-full sm:w-64">
        <Icon name="search" className="pointer-events-none absolute left-2.5 top-2.5 size-4 text-zinc-500" />
        <Input type="search" aria-label={`Find ${things[tab]}`} placeholder={`Find ${things[tab]}`} value={typed} onChange={(e) => setTyped(e.target.value)} className="h-9 !pl-8" />
      </span>
      <Choice label="Project" value={f.project} onChange={(project) => set({ project })}
        options={[{ id: '', label: 'All projects' }, ...inOrder(projects, services, kept).map((p) => ({ id: p.name, label: p.name }))]} />
      <Choice label="Environment" value={f.env} onChange={(env) => set({ env })} options={envs} />
      <Choice label="Status" value={f.status} onChange={(status) => set({ status })} options={tab === 'backups' && f.show ? runs : statuses[tab]} />
      {(f.q || f.project || f.env || f.status) && <Keep tab={tab} f={f} />}
    </>
  )
}

const Choice = ({ label, ...p }: { label: string; value: string; onChange: (v: string) => void; options: { id: string; label: string }[] }) => (
  <div role="group" aria-label={label} className={`w-[calc(50%-0.25rem)] sm:w-auto [&_select]:h-9 [&_select]:py-0 ${p.value ? '[&_select]:border-accent/60' : ''}`}><Select label={label} {...p} /></div>
)

// Saved are the filters someone kept.
function Saved({ now }: { now: string }) {
  const saved = usePrefs().saved ?? []
  if (saved.length === 0) return null
  return (
    <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Saved filters">
      {saved.map((v) => {
        const on = v.to === now
        return (
          <span key={v.name} className={`flex h-8 items-center rounded-full border text-sm transition-colors ${on ? 'border-accent/60 bg-accent/10 text-zinc-100' : 'border-line bg-panel text-zinc-300 hover:border-line-strong hover:text-zinc-100'}`}>
            <Link to={v.to} className={`rounded-full py-1 pl-3.5 ${on ? 'pr-1.5' : 'pr-3.5'}`}>{v.name}</Link>
            {on && <button type="button" aria-label={`Forget ${v.name}`} title="Forget this filter" onClick={() => setPrefs({ saved: saved.filter((x) => x !== v) })} className="mr-1.5 rounded-full p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-3" /></button>}
          </span>
        )
      })}
    </div>
  )
}

// Keep saves the filter that is on, or takes it off.
function Keep({ tab, f }: { tab: EverythingTab; f: Filter }) {
  const saved = usePrefs().saved ?? []
  const [naming, setNaming] = useState(false)
  const now = pathOf(tab, f)
  return (
    <span className="flex items-center gap-1">
      <Button size="sm" variant="ghost" onClick={() => navigate(pathOf(tab, { show: f.show }))}>Clear</Button>
      {!saved.some((v) => v.to === now) && <Button size="sm" variant="ghost" onClick={() => setNaming(true)}><Icon name="pin" className="size-3.5" />Save filter</Button>}
      {naming && <Name start={suggest(tab, f)} taken={saved.map((v) => v.name)} onClose={() => setNaming(false)}
        onSave={(name) => { setPrefs({ saved: [...saved.filter((v) => v.name !== name), { name, to: now }] }); setNaming(false) }} />}
    </span>
  )
}

function suggest(tab: EverythingTab, f: Filter): string {
  const status = [...runs, ...statuses[tab]].find((s) => s.id && s.id === f.status)?.label
  const env = f.env === PRODUCTION ? 'production' : f.env ? 'not production' : ''
  return [status ?? names[tab], [f.project, env, f.q && `“${f.q}”`].filter(Boolean).join(', ')].filter(Boolean).join(': ').slice(0, 40)
}

function Name({ start, taken, onSave, onClose }: { start: string; taken: string[]; onSave: (name: string) => void; onClose: () => void }) {
  const [name, setName] = useState(start)
  const save = (e: FormEvent) => { e.preventDefault(); if (name.trim()) onSave(name.trim()) }
  return (
    <Modal title="Save this filter" onClose={onClose}>
      <form onSubmit={save} className="space-y-4">
        <Field label="Name" hint={taken.includes(name.trim()) ? 'You have one of that name. This one takes its place.' : 'It stays at the top of this page, and in the search with Ctrl K. Only you see it.'}>
          <Input value={name} onChange={(e) => setName(e.target.value)} maxLength={40} autoFocus onFocus={(e) => e.target.select()} />
        </Field>
        <div className="flex justify-end gap-2"><Button variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" variant="accent" disabled={!name.trim()}>Save</Button></div>
      </form>
    </Modal>
  )
}

/* Lists */

// A column's room says from which width it is shown.
type Column = { name: string; room?: string; right?: boolean; w?: string }
const wider = 'hidden @3xl:table-cell', widest = 'hidden @5xl:table-cell'

// On a phone a line is its title, whose it is, and its foot.
type Line = { key: string; to: string; cells: ReactNode[]; title: string; of: string; foot: ReactNode }

function List({ columns, lines, none }: { columns: Column[]; lines: Line[]; none: string }) {
  if (!lines.length) return <p className="rounded-2xl border border-dashed border-line py-12 text-center text-sm text-zinc-500">{none}</p>
  const look = (c: Column, i: number) => `${c.room ?? ''} ${i === 0 ? 'pl-5' : ''} ${c.right ? 'text-right tabular-nums' : ''}`
  return (
    <div className="@container">
      <div className="card overflow-hidden rounded-2xl border border-line bg-panel">
        <ul className="divide-y divide-line @xl:hidden">
          {lines.map((l) => (
            <li key={l.key}>
              <Link to={l.to} className="block px-4 py-3 text-sm hover:bg-hover/60">
                <span className="block font-medium text-zinc-100 [overflow-wrap:anywhere]">{l.title}</span>
                <span className="block text-xs text-zinc-500 [overflow-wrap:anywhere]">{l.of}</span>
                <span className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-zinc-400">{l.foot}</span>
              </Link>
            </li>
          ))}
        </ul>
        <table className="hidden w-full table-fixed text-left text-sm @xl:table">
          <thead className="border-b border-line text-xs text-zinc-500">
            <tr>{columns.map((c, i) => <th key={c.name} className={`h-10 px-3 font-medium ${c.w ?? (i === 0 ? 'w-[30%]' : '')} ${look(c, i)}`}>{c.name}</th>)}</tr>
          </thead>
          <tbody className="divide-y divide-line">
            {lines.map((l) => (
              <tr key={l.key} onClick={(e) => !(e.target as Element).closest('a, button') && navigate(l.to)} className="cursor-pointer transition-colors hover:bg-hover/60">
                {l.cells.map((c, i) => <td key={i} className={`truncate px-3 py-2.5 text-zinc-400 ${look(columns[i], i)}`}>{c || <span className="text-zinc-600">–</span>}</td>)}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

const where = (s: { project: string; environment: string }) => `${s.project}${s.environment === PRODUCTION ? '' : ` / ${s.environment}`}`

function AppCell({ s, name, tab }: { s?: Service; name: { project: string; environment: string; service: string }; tab: PanelTab }) {
  return (
    <span className="flex items-center gap-3">
      {s && <ServiceTile service={s} size="sm" />}
      <span className="min-w-0">
        <Link to={servicePath(name.project, name.environment, name.service, tab)} className="block truncate font-medium text-zinc-100 focus-visible:underline focus-visible:outline-none">{name.service}</Link>
        <span className="block truncate text-xs text-zinc-500">{where(name)}</span>
      </span>
    </span>
  )
}

const Bar = ({ children, right }: { children: ReactNode; right?: ReactNode }) => <div className="flex flex-wrap items-center gap-2">{children}{right && <span className="ml-auto">{right}</span>}</div>
const small = (tone: Tone, text: ReactNode) => <span className="text-xs"><Status tone={tone}>{text}</Status></span>

type Props = { f: Filter; services: Service[]; bar: ReactNode }

/* Apps */

function Apps({ f, services, bar, nodes, reload }: Props & { nodes: Node[]; reload: () => void }) {
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => { if (!document.hidden) setTick((n) => n + 1) }, 30_000)
    return () => window.clearInterval(t)
  }, [])
  const now = useResource(['requests-now'], () => api.requestsNow().catch(() => []), { again: tick }).data
  const visitors = useMemo(() => Object.fromEntries((now ?? []).map((r): [string, Visitors] => [r.service_id, { perMinute: r.per_minute, failing: r.failing }])), [now])
  const list = services.filter((s) => (f.status === 'waiting' ? !!s.held : matches(f.status, stateOf(s, nodes, visitors[s.id]).tone)))
  const picked = usePicked(list)
  return (
    <div className="pb-16">
      <ServiceViews as="list" several services={list} nodes={nodes} visitors={visitors} picked={picked} find={f.q} lead={<div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{bar}</div>} />
      <Together services={list} picked={picked} onDone={reload} place="fixed inset-x-3 bottom-[calc(var(--bar)+1.25rem)] md:left-60" />
    </div>
  )
}

/* Domains */

const daysTo = (iso: string) => Math.floor((Date.parse(iso) - Date.now()) / 864e5)

function Domains({ f, services, bar }: Props) {
  const admin = useCan('admin')
  const checks = useResource(['uptime-checks'], api.uptimeChecks).data
  const dns = useResource<DNSStatus | undefined>(['dns', admin], async () => (admin ? api.dns() : undefined)).data
  const rows = services.flatMap((s) => s.domains.map((d) => {
    const c = checks?.find((c) => c.auto && c.domain === d.host)
    const record = dns?.configured ? dns.hosts.find((h) => h.host === d.host) : undefined
    const wrong = record && ['conflict', 'no_zone', 'no_address', 'error'].includes(record.state) ? record.message || 'Its DNS record needs a look' : undefined
    const ends = c?.cert_expires_at ? daysTo(c.cert_expires_at) : undefined
    const [tone, text] = statusOf(s, c)
    const soon = ends !== undefined && ends < 14
    return { s, d, c, wrong, soon, ends, text, tone: tone === 'bad' ? tone : wrong || soon ? ('warn' as Tone) : tone }
  }))
    .filter((r) => matches(f.status, r.tone) && has(f, r.d.host, r.s.name, r.s.project, r.s.environment))
    .sort((a, b) => Math.max(1, rank(b.tone)) - Math.max(1, rank(a.tone)) || a.d.host.localeCompare(b.d.host))
  return (
    <div className="space-y-4">
      <Bar>{bar}</Bar>
      <List none={services.some((s) => s.domains.length) ? 'No domain fits that.' : 'No domains yet. An app gets one under its Domains.'}
        columns={[{ name: 'Domain' }, { name: 'App', w: 'w-[22%]' }, { name: 'Status' }, { name: 'Up in 30 days', room: wider, right: true }, { name: 'Answers in', room: wider, right: true }, { name: 'Certificate', room: widest }]}
        lines={rows.map(({ s, d, c, wrong, soon, ends, text, tone }) => ({
          title: d.host, of: `${s.name} in ${where(s)}`,
          foot: <>{small(tone, text)}{!!d.rules?.basic_auth?.length && <Pill>password</Pill>}{soon && ends !== undefined && <span className="text-amber-300">{ends < 0 ? 'Certificate expired' : `Certificate ends in ${plural(ends, 'day')}`}</span>}{wrong && <span className="text-amber-300">{wrong}</span>}</>,
          key: `${s.id}/${d.host}`, to: servicePath(s.project, s.environment, s.name, 'domains'),
          cells: [
            <span className="block min-w-0">
              <span className="flex items-center gap-2">
                <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="group/host inline-flex min-w-0 items-center gap-1.5 font-medium text-zinc-100 hover:underline"><span className="truncate">{d.host}</span><Icon name="external" className="size-3 shrink-0 text-zinc-500" /></a>
                {!!d.rules?.basic_auth?.length && <Pill>password</Pill>}{d.proxied && <Pill>proxied</Pill>}
              </span>
              {wrong && <span className="block truncate text-xs text-amber-300" title={wrong}>{wrong}</span>}
            </span>,
            <AppCell s={s} tab="domains" name={{ ...s, service: s.name }} />,
            small(tone, text),
            c && c.uptime['30d'] >= 0 && pct(c.uptime['30d']),
            c?.last_checked_at && c.status === 'up' && `${c.last_latency_ms} ms`,
            ends !== undefined && <span className={soon ? 'text-amber-300' : ''}>{ends < 0 ? 'Expired' : `${plural(ends, 'day')} left`}</span>,
          ],
        }))} />
    </div>
  )
}

function statusOf(s: Service, c?: UptimeCheck): [Tone, string] {
  if (s.maintenance?.enabled) return ['warn', 'Maintenance']
  if (!c || !c.enabled || c.status === 'unknown') return ['idle', 'Not checked']
  return [checkTone[c.status], { up: 'Up', down: 'Down', maintenance: 'Maintenance' }[c.status]]
}

/* Deployments */

// useRecords fetches newest first, and more on request.
function useRecords<T>(key: string, q: RecordQuery, load: (q: RecordQuery) => Promise<{ list: T[]; next?: string }>) {
  const r = useInfiniteQuery({
    queryKey: [key, q], initialPageParam: '', queryFn: ({ pageParam }) => load({ ...q, before: pageParam }), getNextPageParam: (last) => last.next,
    placeholderData: (before) => before,
  }, queries)
  return { list: r.data?.pages.flatMap((p) => p.list), error: r.error?.message, more: r.hasNextPage ? () => void r.fetchNextPage() : undefined, busy: r.isFetchingNextPage, old: r.isPlaceholderData }
}

const Older = ({ r }: { r: { more?: () => void; busy: boolean } }) => (r.more ? <Button variant="ghost" className="w-full" busy={r.busy} onClick={r.more}>Show older</Button> : null)

const query = (f: Filter): RecordQuery => ({ project: f.project, environment: f.env, status: f.status, q: f.q })

// An app that runs badly is no good news, whatever became of its deploy.
function deployState(d: DeployRecord, s: Service | undefined, nodes: Node[]): [Tone, string] {
  if (d.build_status) return buildState[d.build_status]
  if (d.status === 'succeeded') {
    if (s?.deploy.number !== d.number) return ['idle', 'Deployed']
    const h = healthOf(s, nodes)
    return h.tone === 'bad' ? ['bad', h.short ?? h.label] : ['ok', 'Active']
  }
  return ({ pending: ['busy', 'Deploying'], failed: ['bad', 'Failed'], superseded: ['idle', 'Replaced'] } as Record<string, [Tone, string]>)[d.status]
}

function deployTitle(d: DeployRecord): string {
  if (d.rollback_of) return `${d.automatic ? 'Automatic rollback' : 'Rollback'} to #${d.rollback_of}`
  if (d.commit_title) return d.commit_title
  if (d.commit) return `Commit ${shortCommit(d.commit)}`
  if (d.changes?.length === 1 && d.changes[0] === 'created') return 'First deploy'
  return d.changes?.length ? capital(d.changes.join('; ')) : 'Redeploy'
}

function Deploys({ f, services, bar, nodes }: Props & { nodes: Node[] }) {
  const admin = useCan('admin')
  const r = useRecords('all-deploys', query(f), (q) => api.allDeploys(q).then((p) => ({ list: p.deploys, next: p.next })))
  const byId = new Map(services.map((s) => [s.id, s]))
  return (
    <div className="space-y-4">
      <Bar>{bar}</Bar>
      {r.error && <ErrorNote>{r.error}</ErrorNote>}
      {!r.list ? !r.error && <Loading rows={6} /> : (
        <div className={`space-y-3 transition-opacity ${r.old ? 'opacity-60' : ''}`}>
          <List none={keys.some((k) => f[k]) ? 'No deployment fits that.' : 'Nothing was deployed yet.'}
            columns={[{ name: 'Deployment', w: 'w-[27%]' }, { name: 'App', w: 'w-[18%]' }, { name: 'Status', w: 'w-[18%]' }, { name: 'When', w: 'w-[14%]' }, { name: 'Took', room: wider, right: true }, ...(admin ? [{ name: 'By', room: widest, w: 'w-[15%]' }] : [])]}
            lines={r.list.map((d) => {
              const [tone, text] = deployState(d, byId.get(d.service_id), nodes)
              return {
                title: deployTitle(d), of: `${d.service} in ${where(d)}`,
                foot: <>{small(tone, text)}<Time iso={d.created_at} />{tone === 'bad' && d.message && <span className="text-rose-300 [overflow-wrap:anywhere]">{d.message}</span>}</>,
                key: `${d.service_id}/${d.number || `b${d.build}`}`, to: servicePath(d.project, d.environment, d.service),
                cells: [
                  <span className="block min-w-0">
                    <span className="block truncate font-medium text-zinc-100" title={deployTitle(d)}>{deployTitle(d)}</span>
                    <span className={`block truncate text-xs ${tone === 'bad' && d.message ? 'text-rose-300' : 'text-zinc-500'}`}>
                      {d.number ? `#${d.number}` : `Build ${d.build}`}{d.commit && <> · <span className="font-mono">{shortCommit(d.commit)}</span></>}{tone === 'bad' && d.message && ` · ${d.message}`}
                    </span>
                  </span>,
                  <AppCell s={byId.get(d.service_id)} tab="deployments" name={d} />,
                  small(tone, text),
                  <Time iso={d.created_at} />,
                  tone !== 'busy' && duration(d.created_at, d.finished_at),
                  ...(admin ? [d.automatic ? 'DokForge' : d.actor] : []),
                ],
              }
            })} />
          <Older r={r} />
        </div>
      )}
    </div>
  )
}

/* Backups */

function Backups({ f, services, bar }: Props) {
  const admin = useCan('admin')
  const storage = useResource(['backup-storage'], () => api.backupStorage().catch(() => undefined)).data
  const shows = [['', 'By app'], ['history', 'History']] as const
  const pick = (
    <span role="radiogroup" aria-label="Show backups" className="flex rounded-lg border border-line bg-canvas p-0.5 text-sm">
      {shows.map(([id, name]) => (
        <button key={id} type="button" role="radio" aria-checked={f.show === id} onClick={() => navigate(pathOf('backups', { ...f, status: '', show: id }), { replace: true, keepScroll: true })}
          className={`h-7.5 rounded-md px-3 transition-colors ${f.show === id ? 'bg-raised text-zinc-100 shadow-sm' : 'text-zinc-500 hover:text-zinc-200'}`}>{name}</button>
      ))}
    </span>
  )
  return (
    <div className="space-y-4">
      {storage && !storage.configured && (
        <p className="rounded-xl border border-amber-400/25 bg-amber-400/5 px-4 py-3 text-sm text-amber-200">
          Backups have nowhere to go yet. {admin ? <Link to="/settings#backups" className="underline">Set up a bucket for them</Link> : 'An admin sets up a bucket for them, in Settings.'}
        </p>
      )}
      <Bar right={pick}>{bar}</Bar>
      {f.show === 'history' ? <History f={f} services={services} /> : <ByApp f={f} services={services} />}
    </div>
  )
}

const plain = (s: Service) => (s.database ? s.database.backup : s.volume_backup?.schedule) || ''

function backupState(s: Service, ok?: BackupRecord, bad?: BackupRecord): [Tone, string] {
  if (bad && (!ok || bad.created_at > ok.created_at)) return ['bad', 'The last one failed']
  if (!ok) return plain(s) ? ['idle', 'None yet'] : ['warn', 'Not backed up']
  return plain(s) ? ['ok', 'Backed up'] : ['warn', 'Not scheduled']
}

function ByApp({ f, services }: { f: Filter; services: Service[] }) {
  const deploy = useCan('developer')
  const newest = useResource(['newest-backups'], api.newestBackups)
  if (newest.error) return <ErrorNote>{newest.error}</ErrorNote>
  if (!newest.data) return <Loading rows={5} />
  // What a preview keeps goes with it.
  const all = services.filter((s) => (s.database || s.spec.volumes?.length) && !s.preview)
  const rows = all.map((s) => {
    const of = newest.data!.filter((b) => b.service_id === s.id)
    const ok = of.find((b) => b.status === 'succeeded'), bad = of.find((b) => b.status === 'failed')
    const [tone, text] = backupState(s, ok, bad)
    return { s, ok, bad, tone, text }
  })
    .filter((r) => matches(f.status, r.tone) && has(f, r.s.name, r.s.project, r.s.environment, r.s.database?.engine))
    .sort((a, b) => rank(b.tone) - rank(a.tone) || a.s.project.localeCompare(b.s.project) || a.s.name.localeCompare(b.s.name))
  return (
    <List none={all.length ? 'No app fits that.' : 'No app here keeps data: no databases and no volumes.'}
      columns={[{ name: 'App' }, { name: 'Status' }, { name: 'Last backup' }, { name: 'Size', room: wider, right: true }, { name: 'Schedule', room: wider }, { name: 'Last restore check', room: widest }]}
      lines={rows.map(({ s, ok, bad, tone, text }) => {
        const tab: PanelTab = s.database ? 'database' : 'backups'
        const drill = s.last_drill
        return {
          title: s.name, of: where(s), foot: <>{small(tone, text)}{ok && <span><Time iso={ok.created_at} />{ok.size ? `, ${bytes(ok.size)}` : ''}</span>}{deploy && !schedules.find((x) => x.id === plain(s) && x.id) && <span className="text-accent-strong">Turn on</span>}{tone === 'bad' && bad?.message && <span className="text-rose-300 [overflow-wrap:anywhere]">{bad.message}</span>}</>,
          key: s.id, to: servicePath(s.project, s.environment, s.name, tab),
          cells: [
            <AppCell s={s} tab={tab} name={{ ...s, service: s.name }} />,
            <span className="block min-w-0">{small(tone, text)}{tone === 'bad' && bad?.message && <span className="block truncate text-xs text-zinc-500" title={bad.message}>{bad.message}</span>}</span>,
            ok && <Time iso={ok.created_at} />,
            ok?.size ? bytes(ok.size) : '',
            schedules.find((x) => x.id === plain(s) && x.id)?.label ?? (deploy ? <Link to={servicePath(s.project, s.environment, s.name, tab)} className="text-accent-strong underline underline-offset-2">Turn on</Link> : 'Off'),
            drill && small(drill.status === 'succeeded' ? 'ok' : drill.status === 'failed' ? 'bad' : 'busy', drill.finished_at ? <>{drill.status === 'failed' ? 'Failed ' : ''}<Time iso={drill.finished_at} /></> : 'Running'),
          ],
        }
      })} />
  )
}

const kinds: Record<BackupRecord['kind'], string> = { backup: 'Backup', restore: 'Restore', drill: 'Restore check', base: 'Base backup', pitr: 'Restore to a time' }
const done = { queued: 'Queued', running: 'Running', succeeded: 'Done', failed: 'Failed' }
const how = (b: BackupRecord) => (b.kind === 'drill' && b.status === 'succeeded' ? 'Passed' : done[b.status])
const triggers: Record<string, string> = { schedule: 'On schedule', manual: 'By hand', 'before-restore': 'Before a restore' }

function History({ f, services }: { f: Filter; services: Service[] }) {
  const r = useRecords('all-backups', query(f), (q) => api.allBackups(q).then((p) => ({ list: p.backups, next: p.next })))
  const byId = new Map(services.map((s) => [s.id, s]))
  if (r.error) return <ErrorNote>{r.error}</ErrorNote>
  if (!r.list) return <Loading rows={6} />
  return (
    <div className={`space-y-3 transition-opacity ${r.old ? 'opacity-60' : ''}`}>
      <List none="No backup fits that."
        columns={[{ name: 'App', w: 'w-[27%]' }, { name: 'What', w: 'w-[20%]' }, { name: 'Status' }, { name: 'When', w: 'w-[14%]' }, { name: 'Size', room: wider, right: true }, { name: 'Took', room: widest, right: true }]}
        lines={r.list.map((b) => {
          const s = byId.get(b.service_id)
          const tab: PanelTab = b.engine === 'volumes' ? 'backups' : 'database'
          return {
            title: `${kinds[b.kind]} #${b.number}`, of: `${b.service} in ${where(b)}`,
            foot: <>{small(backupTone[b.status], how(b))}<Time iso={b.created_at} />{b.status === 'failed' && b.message && <span className="text-rose-300 [overflow-wrap:anywhere]">{b.message}</span>}</>,
            key: `${b.service_id}/${b.number}`, to: servicePath(b.project, b.environment, b.service, tab),
            cells: [
              <AppCell s={s} tab={tab} name={b} />,
              <span className="block min-w-0"><span className="block truncate text-zinc-200">{kinds[b.kind]} #{b.number}</span><span className="block truncate text-xs text-zinc-500">{b.restore_of ? `of #${b.restore_of}` : triggers[b.trigger]}</span></span>,
              <span className="block min-w-0" title={b.message}>{small(backupTone[b.status], how(b))}{b.status === 'failed' && b.message && <span className="block truncate text-xs text-rose-300">{b.message}</span>}</span>,
              <Time iso={b.created_at} />,
              b.size ? bytes(b.size) : '',
              b.finished_at && duration(b.created_at, b.finished_at),
            ],
          }
        })} />
      <Older r={r} />
    </div>
  )
}
