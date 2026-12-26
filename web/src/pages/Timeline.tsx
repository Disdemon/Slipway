import { useEffect, useMemo, useState } from 'react'
import { api, type Service, type TimelineEvent, type TimelineKind } from '../api'
import { clock, exact, longDay } from '../clock'
import { useLive } from '../live'
import { Link, servicePath, type PanelTab } from '../router'
import { Button, Card, Empty, ErrorNote, Icon, Pill, type IconName } from '../ui'

// The project timeline (ADR-043): what changed and what broke, newest first,
// for everyone who can see the project. Admins also see who did it and
// from where.

const ranges = [
  { id: '1', label: 'Last 24 hours' },
  { id: '7', label: 'Last 7 days' },
  { id: '30', label: 'Last 30 days' },
  { id: 'all', label: 'All time' },
]

type Show = 'all' | 'changes' | 'problems'

const shows: { id: Show; label: string }[] = [
  { id: 'all', label: 'Everything' },
  { id: 'changes', label: 'Changes' },
  { id: 'problems', label: 'Problems' },
]

const CHANGE_KINDS: TimelineKind[] = ['deploy', 'rollback', 'change', 'restore', 'move', 'ai', 'action', 'skip']

const inputClass =
  'min-w-0 rounded-lg border border-line bg-canvas px-3 py-1.5 text-sm text-zinc-100 focus:border-accent focus:outline-none'

// What each kind looks like: an icon, and where its service link goes.
export const look: Record<TimelineKind, { icon: IconName; ring: string; tab?: PanelTab }> = {
  deploy: { icon: 'rocket', ring: 'bg-sky-400/10 text-sky-300 ring-sky-400/20', tab: 'deployments' },
  rollback: { icon: 'undo', ring: 'bg-amber-400/10 text-amber-300 ring-amber-400/20', tab: 'deployments' },
  change: { icon: 'settings', ring: 'bg-raised text-zinc-300 ring-line', tab: 'settings' },
  alert: { icon: 'bell', ring: 'bg-rose-400/10 text-rose-300 ring-rose-400/20', tab: 'logs' },
  backup: { icon: 'database', ring: 'bg-rose-400/10 text-rose-300 ring-rose-400/20', tab: 'backups' },
  restore: { icon: 'database', ring: 'bg-sky-400/10 text-sky-300 ring-sky-400/20', tab: 'backups' },
  move: { icon: 'server', ring: 'bg-sky-400/10 text-sky-300 ring-sky-400/20', tab: 'settings' },
  cron: { icon: 'refresh', ring: 'bg-rose-400/10 text-rose-300 ring-rose-400/20', tab: 'cron' },
  ai: { icon: 'sparkle', ring: 'bg-pink-400/10 text-pink-300 ring-pink-400/20', tab: 'diagnosis' },
  action: { icon: 'key', ring: 'bg-raised text-zinc-300 ring-line' },
  skip: { icon: 'undo', ring: 'bg-raised text-zinc-400 ring-line', tab: 'settings' },
  ci: { icon: 'clock', ring: 'bg-raised text-zinc-300 ring-line', tab: 'deployments' },
}

const problem = (e: TimelineEvent) => e.status === 'failed' || e.status === 'ci_failed' || e.kind === 'alert' || e.kind === 'backup' || e.kind === 'cron'

function since(range: string) {
  return range === 'all' ? undefined : new Date(Date.now() - Number(range) * 864e5).toISOString().replace(/\.\d+Z$/, 'Z')
}

const plain = (e: TimelineEvent) => e.kind === 'deploy' && /^Deploy #\d+$/.test(e.title)

// eventTitle names a deploy by what it brought: the commit's own words, or
// else what was changed. Its number says nothing to anyone.
export function eventTitle(e: TimelineEvent): string {
  if (e.kind === 'deploy' && e.title === 'Created') return 'First deploy'
  if (!plain(e)) return e.title
  if (e.commit_title) return e.commit_title
  if (e.commit) return `Commit ${e.commit.slice(0, 7)}`
  const what = e.changes?.join('; ')
  return what ? what.charAt(0).toUpperCase() + what.slice(1) : e.title
}

// changesOf is what the title does not already say.
function changesOf(e: TimelineEvent): string[] {
  if (e.kind === 'alert' || !e.changes) return []
  if (!plain(e)) return e.changes
  // The image of a commit is named after the commit.
  return e.commit ? e.changes.filter((c) => !c.startsWith('image ')) : []
}

function lasted(from: string, to: string) {
  const m = Math.max(1, Math.round((Date.parse(to) - Date.parse(from)) / 60_000))
  return m < 60 ? `${m} min` : m < 2880 ? `${Math.round(m / 6) / 10} h` : `${Math.round(m / 1440)} days`
}

export function StatusPill({ e }: { e: TimelineEvent }) {
  switch (e.status) {
    case 'failed': return <Pill tone="bad">failed</Pill>
    case 'firing': return <Pill tone="bad">firing</Pill>
    case 'pending': return <Pill tone="busy">deploying</Pill>
    case 'superseded': return <Pill>replaced</Pill>
    case 'skipped': return <Pill>skipped</Pill>
    case 'waiting': return <Pill tone="busy">waiting for CI</Pill>
    case 'ci_failed': return <Pill tone="warn">CI failed</Pill>
    case 'resolved': return <Pill tone="ok">resolved{e.until ? ` after ${lasted(e.at, e.until)}` : ''}</Pill>
  }
  return null
}

function Row({ e, project, admin }: { e: TimelineEvent; project: string; admin: boolean }) {
  const l = look[e.kind] ?? look.action
  const changes = changesOf(e)
  return (
    <li className="flex gap-3 px-5 py-3">
      <span className={`mt-0.5 grid size-7 shrink-0 place-items-center rounded-lg ring-1 ${l.ring}`}><Icon name={l.icon} /></span>
      {/* On a wide page a row reads from the left: when, what, and what changed. */}
      <div className="min-w-0 flex-1 3xl:grid 3xl:grid-cols-[minmax(0,32rem)_minmax(0,1fr)] 3xl:items-start 3xl:gap-x-8">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
          <span className="min-w-0 break-words font-medium text-zinc-100">{eventTitle(e)}</span>
          {e.service && (
            <Link to={servicePath(project, e.environment, e.service, l.tab)} className="rounded-md bg-raised px-1.5 py-0.5 font-mono text-xs text-zinc-300 hover:text-zinc-100">
              {e.service}
            </Link>
          )}
          {e.environment && <span className="text-xs text-zinc-500">{e.environment}</span>}
          <StatusPill e={e} />
        </div>
        <div className="min-w-0 3xl:row-span-2 3xl:pt-0.5 3xl:[&>:first-child]:mt-0">
        {(changes.length > 0 || e.commit || plain(e)) && (
          <ul className="mt-1.5 flex flex-wrap items-center gap-1.5">
            {plain(e) && <li className="text-xs text-zinc-500">Deploy #{e.number}</li>}
            {e.commit && <li title="Commit" className="font-mono text-xs text-zinc-500">{e.commit.slice(0, 7)}</li>}
            {changes.map((c, i) => <li key={i} className="rounded-md border border-line px-1.5 py-0.5 font-mono text-xs text-zinc-300">{c}</li>)}
          </ul>
        )}
        {e.message && <p className={`mt-1 text-xs ${problem(e) ? 'text-rose-300/90' : 'text-zinc-400'}`}>{e.message}</p>}
        {e.url && /^https?:\/\//.test(e.url) && (
          <a href={e.url} target="_blank" rel="noreferrer" className="mt-1 inline-flex items-center gap-1 text-xs text-accent-strong hover:underline">
            View run<Icon name="external" className="size-3" />
          </a>
        )}
        </div>
        {admin && (e.actor || e.address) && (
          <p className="mt-1 text-xs text-zinc-500">
            {e.actor ? <>by <span className="text-zinc-300">{e.actor}</span></> : null}
            {e.address ? <> from <span className="font-mono">{e.address}</span></> : null}
          </p>
        )}
      </div>
      <time dateTime={e.at} title={exact(e.at)} className="shrink-0 pt-0.5 text-xs tabular-nums text-zinc-500 3xl:-order-1 3xl:w-16 3xl:pt-1.5">{clock(e.at)}</time>
    </li>
  )
}

export function Timeline({ project, env, services, admin, onAudit }: {
  project: string
  env: string
  services: Service[]
  admin: boolean
  // onAudit opens the raw audit log, for admins.
  onAudit?: () => void
}) {
  const { version } = useLive()
  const [service, setService] = useState('')
  const [allEnvs, setAllEnvs] = useState(false)
  const [range, setRange] = useState('7')
  const [show, setShow] = useState<Show>('all')
  const [events, setEvents] = useState<TimelineEvent[]>([])
  const [next, setNext] = useState<string | undefined>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const query = useMemo(() => ({ environment: allEnvs ? undefined : env, service: service || undefined, since: since(range), limit: 100 }),
    // version refetches when something changes; range takes a new since.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [allEnvs, env, service, range, version])

  useEffect(() => {
    let stale = false
    setLoading(true)
    setError('')
    api.timeline(project, query)
      .then((p) => {
        if (stale) return
        setEvents(p.events)
        setNext(p.next)
      })
      .catch((e: unknown) => !stale && setError(e instanceof Error ? e.message : String(e)))
      .finally(() => !stale && setLoading(false))
    return () => { stale = true }
  }, [project, query])

  const more = async () => {
    if (!next) return
    setLoading(true)
    try {
      const p = await api.timeline(project, { ...query, before: next })
      setEvents((es) => [...es, ...p.events])
      setNext(p.next)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }

  const visible = events.filter((e) => show === 'all' || (show === 'problems' ? problem(e) : CHANGE_KINDS.includes(e.kind) && !problem(e)))
  const days: { day: string; events: TimelineEvent[] }[] = []
  for (const e of visible) {
    const d = longDay(e.at)
    if (days[days.length - 1]?.day !== d) days.push({ day: d, events: [] })
    days[days.length - 1].events.push(e)
  }
  const names = [...new Set(services.filter((s) => s.environment === env).map((s) => s.name))].sort()

  return (
    <Card
      title={`Timeline of ${project}`}
      actions={admin && onAudit ? <Button variant="ghost" className="text-xs" onClick={onAudit}>Raw audit log</Button> : undefined}
    >
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-5 py-3">
        <div role="radiogroup" aria-label="Show" className="flex rounded-lg border border-line bg-canvas p-0.5">
          {shows.map((s) => (
            <button key={s.id} type="button" role="radio" aria-checked={show === s.id} onClick={() => setShow(s.id)}
              className={`h-7 rounded-md px-2.5 text-xs transition-colors ${show === s.id ? 'bg-raised text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
              {s.label}
            </button>
          ))}
        </div>
        <select value={service} onChange={(e) => setService(e.target.value)} aria-label="Service" className={inputClass}>
          <option value="">All services</option>
          {names.map((n) => <option key={n} value={n}>{n}</option>)}
        </select>
        <select value={allEnvs ? 'all' : 'this'} onChange={(e) => setAllEnvs(e.target.value === 'all')} aria-label="Environments" className={inputClass}>
          <option value="this">{env}</option>
          <option value="all">All environments</option>
        </select>
        <select value={range} onChange={(e) => setRange(e.target.value)} aria-label="When" className={inputClass}>
          {ranges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
        </select>
      </div>
      {error && <div className="p-4"><ErrorNote>{error}</ErrorNote></div>}
      {!loading && visible.length === 0 && !error ? (
        <Empty>{show === 'problems' ? 'Nothing broke in this time.' : 'Nothing changed in this time.'}</Empty>
      ) : (
        <div>
          {days.map((d) => (
            <section key={d.day}>
              <h3 className="sticky top-0 z-10 border-b border-line bg-panel/95 px-5 py-1.5 text-xs font-medium text-zinc-500 backdrop-blur">{d.day}</h3>
              <ul className="divide-y divide-line">
                {d.events.map((e, i) => <Row key={`${e.at}-${e.kind}-${i}`} e={e} project={project} admin={admin} />)}
              </ul>
            </section>
          ))}
        </div>
      )}
      {next && (
        <div className="border-t border-line px-5 py-3">
          <Button variant="secondary" disabled={loading} onClick={more}>{loading ? 'Loading…' : 'Older events'}</Button>
        </div>
      )}
    </Card>
  )
}
