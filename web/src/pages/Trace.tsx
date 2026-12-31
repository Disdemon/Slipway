import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { api, type FollowedRequest, type Service, type TraceShare, type TraceStep } from '../api'
import { clockSeconds, exact, shortDay } from '../clock'
import { plural } from '../cluster'
import { useResource } from '../live'
import { addressOf, between, marksOf, usualAsk } from '../logs'
import { Link, projectPath, servicePath, useSearch } from '../router'
import { eachID, foldID, rowsOf, spell, tracesPath, type Row } from '../traces'
import { Button, CopyButton, ErrorNote, Icon, Loading, Pill, type IconName } from '../ui'
import { AppMark } from './LogLines'

// One request and everything that was done for it: what stands out, where the
// time went, and each step when it was (ADR-122).

const ROWS = 300
const what: Record<TraceStep['type'], string> = { visit: 'The visitor’s wait', app: 'Its own work', call: 'Asked another app', database: 'Asked a database', outside: 'Asked another address', queue: 'A message' }
const icons: Partial<Record<TraceStep['type'], IconName>> = { visit: 'globe', call: 'arrow', database: 'database', outside: 'external', queue: 'layers' }

export function OneTrace({ project, env, services, id }: { project: string; env: string; services: Service[]; id: string }) {
  const at = new URLSearchParams(useSearch()).get('at') ?? undefined
  const { data: t, error, reload } = useResource(['trace', project, env, id], () => api.trace(project, env, id, at))
  const back = <Link to={tracesPath(project, env)} className="inline-flex items-center gap-1 text-xs text-zinc-400 hover:text-zinc-100"><Icon name="chevron" className="size-3.5 rotate-90" />All requests</Link>
  if (!t) {
    return (
      <div className="space-y-4 p-4 sm:p-6">
        {back}
        {error ? <><ErrorNote>{error}</ErrorNote><p className="text-sm text-zinc-500">Requests are kept for 3 days, and for less where there are very many. <button type="button" onClick={reload} className="text-accent-strong underline underline-offset-2">Look again</button></p></> : <Loading rows={6} className="" />}
      </div>
    )
  }
  return <Request key={t.id} t={t} project={project} env={env} services={services} back={back} />
}

function Request({ t, project, env, services, back }: { t: FollowedRequest; project: string; env: string; services: Service[]; back: ReactNode }) {
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set())
  const [all, setAll] = useState(false)
  const [limit, setLimit] = useState(ROWS)
  const [show, setShow] = useState('')
  const [found, setFound] = useState('')
  const age = services.map((s) => s.name + s.created_at).join()
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const marks = useMemo(() => marksOf(services), [age])
  const rows = useMemo(() => rowsOf(t.steps, all, open), [t, all, open])
  const minor = useMemo(() => t.steps.filter((s) => s.minor && !s.failed && s.parent).length, [t])
  // A step may go on after the visitor had the answer.
  const end = useMemo(() => Math.max(t.duration_ms, ...t.steps.map((s) => s.start_ms + s.duration_ms)), [t])
  const start = new Date(t.start)
  const toggle = (id: string) => setOpen((o) => { const n = new Set(o); if (!n.delete(id)) n.add(id); return n })
  const point = (id: string) => {
    const at = rows.findIndex((r) => r.step.id === id && !r.fold)
    const fold = rows.find((r) => r.fold?.some((s) => s.id === id))
    if (at >= limit) setLimit(at + 50)
    setOpen((o) => new Set([...o, ...(fold ? [foldID(fold.step), ...(fold.step.id === id ? [] : [eachID(fold.step)])] : [id])]))
    setShow(id)
    setFound(id)
  }
  useEffect(() => {
    if (!show) return
    const el = document.getElementById(`step-${show}`)
    el?.scrollIntoView({ block: 'center', behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' })
    el?.focus({ preventScroll: true })
    setShow('')
  }, [show])
  const through = [...new Set(t.steps.map((s) => s.service))]
  const logs = `${projectPath(project, env, '/logs')}?${addressOf({ ...usualAsk, source: 'all', range: 'custom', ...between(start.getTime() - 1000, start.getTime() + end + 2000), services: through })}`
  return (
    <div className="space-y-5 p-4 sm:p-6">
      <div>
        {back}
        <div className="mt-2 flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
          <div className="min-w-0">
            <h2 className="break-all font-mono text-lg font-medium text-zinc-100">{t.name}</h2>
            <p className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-zinc-400">
              {t.failed ? <Pill tone="bad">{t.status && t.status >= 400 ? `Failed, ${t.status}` : 'Failed'}</Pill> : t.status ? <Pill tone={t.status < 400 ? 'ok' : undefined}>{t.status}</Pill> : null}
              {t.own && <Pill>No visitor</Pill>}
              <span className="font-medium text-zinc-200">{spell(t.duration_ms)}</span>
              <span>at <time dateTime={t.start} title={exact(start)}>{shortDay(start)}, {clockSeconds(start)}</time></span>
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Link to={logs} className="inline-flex h-7 items-center gap-1.5 rounded-lg border border-line bg-raised px-2.5 text-xs font-medium text-zinc-100 hover:border-line-strong"><Icon name="list" className="size-3.5" />Logs of that moment</Link>
            <CopyButton text={window.location.href} label="Copy link" />
          </div>
        </div>
      </div>
      {t.finding && (
        <div className={`flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border px-4 py-3 text-sm text-zinc-200 ${t.failed ? 'border-rose-500/30 bg-rose-500/10' : 'border-accent/30 bg-accent/8'}`}>
          <p className="flex min-w-0 flex-1 basis-64 items-start gap-2.5"><Icon name={t.failed ? 'alert' : 'clock'} className={`mt-0.5 size-4 shrink-0 ${t.failed ? 'text-rose-300' : 'text-accent-strong'}`} /><span className="min-w-0 [overflow-wrap:anywhere]">{t.finding.text}</span></p>
          {t.finding.step && <Button size="sm" onClick={() => point(t.finding!.step!)}>Show it</Button>}
        </div>
      )}
      {t.unavailable?.map((u) => <ErrorNote key={u.server}>Steps on server {u.server} may be missing: {u.error}</ErrorNote>)}
      <Shares t={t} marks={marks} />
      <section aria-labelledby="steps" className="card overflow-hidden rounded-xl border border-line bg-panel">
        <div className="flex min-h-11 flex-wrap items-center gap-x-4 gap-y-1 border-b border-line px-4 py-2">
          <h3 id="steps" className="text-sm font-medium text-zinc-200">What was done, step by step</h3>
          {minor > 0 && (
            <label className="ml-auto flex cursor-pointer items-center gap-2 text-xs text-zinc-400"><input type="checkbox" className="size-3.5" checked={all} onChange={(e) => setAll(e.target.checked)} />Show every step ({minor} more)</label>
          )}
        </div>
        <Axis end={end} />
        <ol>
          {rows.slice(0, limit).map((r) => (
            <Line key={(r.fold ? 'f' : '') + r.step.id} r={r} end={end} marks={marks} found={found === r.step.id} open={open.has(r.fold ? foldID(r.step) : r.step.id)} onToggle={() => toggle(r.fold ? foldID(r.step) : r.step.id)} each={open.has(eachID(r.step))} onEach={() => toggle(eachID(r.step))}
              logs={(s) => `${servicePath(project, env, s.service, 'logs')}?${addressOf({ ...usualAsk, range: 'custom', ...between(start.getTime() + s.start_ms - 1000, start.getTime() + s.start_ms + s.duration_ms + 2000) })}`} />
          ))}
        </ol>
        {rows.length > limit && <button type="button" onClick={() => setLimit((n) => n + 500)} className="w-full border-t border-line px-4 py-2 text-xs text-zinc-400 hover:bg-hover/60 hover:text-zinc-200">Show more of the {rows.length} lines</button>}
        {t.cut && <p className="border-t border-line px-4 py-2 text-xs text-zinc-500">This request had more steps than are kept. The longest are here.</p>}
      </section>
      {t.steps.length < 3 && !t.finding && <p className="text-xs text-zinc-500">Few steps were recorded. Apps whose requests are not followed show nothing of what they did.</p>}
    </div>
  )
}

// inkOf is the colour of what a step is of: an app's or a database's own, as
// everywhere in the environment, or grey for what is not in it.
const inkOf = (n?: number) => (n === undefined || n >= 12 ? 'var(--color-zinc-500)' : `var(--app-${(n % 6) + 1})`)
const markOf = (s: Pick<TraceStep, 'type' | 'service' | 'target'>, marks: Map<string, number>) => (s.type === 'database' || s.type === 'outside' || s.type === 'queue' ? marks.get(s.target ?? '') : s.type === 'visit' ? undefined : marks.get(s.service))

const shareName = (s: TraceShare) => (s.type === 'app' ? `${s.name}, its own work` : s.type === 'visit' ? 'On the way to the app and back' : s.name)

function Shares({ t, marks }: { t: FollowedRequest; marks: Map<string, number> }) {
  const list = t.shares.filter((s) => s.percent >= 0.05 || s.steps > 1)
  if (list.length < 2) return null
  const mark = (s: TraceShare) => (s.type === 'visit' ? undefined : marks.get(s.name))
  return (
    <section aria-labelledby="shares" className="card rounded-xl border border-line bg-panel px-4 py-3">
      <h3 id="shares" className="text-sm font-medium text-zinc-200">Where the time went</h3>
      <div aria-hidden className="mt-3 flex h-4 gap-0.5 overflow-hidden rounded">
        {list.map((s) => <span key={s.type + s.name} title={`${shareName(s)}: ${spell(s.duration_ms)}`} className="min-w-0.5" style={{ flexGrow: s.duration_ms, flexBasis: 0, background: inkOf(mark(s)), }} />)}
      </div>
      <ul className="mt-3 grid gap-x-8 gap-y-1.5 text-sm sm:grid-cols-2 2xl:grid-cols-3">
        {list.map((s) => (
          <li key={s.type + s.name} className="flex items-center gap-2">
            <AppMark n={mark(s)} /><span className="min-w-0 text-zinc-300 [overflow-wrap:anywhere]" title={s.type === 'visit' ? 'Between the edge of your server and the app, and sending the answer to the visitor' : undefined}>{shareName(s)}</span>
            {s.type !== 'app' && s.type !== 'visit' && <span className="shrink-0 text-xs text-zinc-500">{s.type === 'database' ? s.steps === 1 ? '1 query' : `${s.steps.toLocaleString()} queries` : plural(s.steps, 'call')}</span>}
            <span className="ml-auto shrink-0 tabular-nums text-zinc-100">{spell(s.duration_ms)}</span>
            <span className="w-11 shrink-0 text-right text-xs tabular-nums text-zinc-500">{s.percent < 1 ? '<1' : Math.round(s.percent)}%</span>
          </li>
        ))}
      </ul>
    </section>
  )
}

// The bars are beside the names where there is room, and under them where not.
const grid = 'sm:grid sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] sm:gap-x-4'

function Axis({ end }: { end: number }) {
  return (
    <div aria-hidden className={`${grid} border-b border-line px-4 py-1 text-2xs tabular-nums text-zinc-500`}>
      <span className="max-sm:hidden" />
      <div className="flex justify-between pr-14">{[0, 0.25, 0.5, 0.75, 1].map((p) => <span key={p} className={p % 0.5 ? 'max-sm:hidden' : ''}>{p === 0 ? '0' : spell(end * p)}</span>)}</div>
    </div>
  )
}

function Line({ r, end, marks, found, open, onToggle, each, onEach, logs }: { r: Row; end: number; marks: Map<string, number>; found: boolean; open: boolean; onToggle: () => void; each: boolean; onEach: () => void; logs: (s: TraceStep) => string }) {
  const s = r.step
  const many = r.fold
  const took = many ? many.reduce((a, x) => a + x.duration_ms, 0) : s.duration_ms
  const failed = many ? many.some((x) => x.failed) : s.failed
  const ink = inkOf(markOf(s, marks))
  // Who did it is said where that changes.
  const named = s.type === 'app' && r.above?.service !== s.service || r.above?.type === 'visit' && s.type !== 'visit'
  const pos = (x: TraceStep) => ({ left: `${(100 * Math.max(0, x.start_ms)) / end}%`, width: `max(2px, ${(100 * x.duration_ms) / end}%)` })
  return (
    <li className="border-b border-line/60 last:border-b-0">
      <button type="button" id={r.among ? undefined : `step-${s.id}`} onClick={onToggle} aria-expanded={open} className={`block w-full px-4 py-1.5 text-left text-xs hover:bg-hover/60 ${grid} ${found ? 'bg-accent/10' : open ? 'bg-raised/60' : ''}`}>
        <span className="flex min-w-0 items-center gap-1.5" style={{ paddingLeft: Math.min(r.depth, 12) * 12 }}>
          <Icon name="chevron" className={`size-3 shrink-0 text-zinc-500 transition-transform ${open ? '' : '-rotate-90'}`} />
          {r.among ? null : s.type === 'app' ? <AppMark n={marks.get(s.service)} /> : <Icon name={icons[s.type]!} className="size-3.5 shrink-0 text-zinc-400" />}
          {named && <span className="shrink-0 font-medium text-zinc-100">{s.service}</span>}
          {many && <span className="shrink-0 rounded bg-hover px-1 font-medium tabular-nums text-zinc-100">{many.length} times</span>}
          {(s.type === 'database' || s.type === 'queue') && s.target && !r.among && <span className="shrink-0 font-medium text-zinc-200">{s.target}</span>}
          <span className={`min-w-0 truncate ${s.type === 'database' ? 'font-mono text-2xs' : ''} ${failed ? 'text-rose-300' : 'text-zinc-400'}`} title={s.label}>{r.among ? `${s.type === 'database' ? 'Query' : 'Call'} ${r.among}` : s.label}</span>
          {failed && <><Icon name="alert" className="size-3.5 shrink-0 text-rose-300" /><span className="sr-only">Failed.</span></>}
        </span>
        <span className="flex items-center gap-2 max-sm:mt-1">
          <span aria-hidden className="relative h-3 min-w-0 flex-1">
            {(many ?? [s]).slice(0, 400).map((x) => <span key={x.id} className={`absolute inset-y-0 rounded-[2px] ${many ? 'opacity-80' : ''}`} style={{ ...pos(x), background: x.failed ? 'var(--color-rose-400)' : ink, opacity: s.type === 'call' && !x.failed ? 0.45 : undefined }} />)}
          </span>
          <span className="w-12 shrink-0 text-right tabular-nums text-zinc-300">{spell(took)}</span>
        </span>
      </button>
      {open && !many && <Facts s={s} logs={logs(s)} />}
      {open && many && (
        <div className="space-y-2.5 bg-raised/60 px-4 pb-3 pt-1 text-xs">
          <Said>{s.label}</Said>
          <p className="text-zinc-400">{many.length} times, {spell(took / many.length)} each on average. The longest took {spell(Math.max(...many.map((x) => x.duration_ms)))}.</p>
          <div className="flex flex-wrap items-center gap-2"><CopyButton text={s.label} label="Copy" /><Button size="sm" aria-expanded={each} onClick={onEach}>{each ? 'Hide the single ones' : `Show all ${many.length}`}</Button></div>
        </div>
      )}
    </li>
  )
}

const Said = ({ children }: { children: string }) => <pre className="max-h-48 overflow-auto whitespace-pre-wrap rounded-lg border border-line bg-panel px-3 py-2 font-mono text-zinc-200 [overflow-wrap:anywhere]">{children}</pre>

function Facts({ s, logs }: { s: TraceStep; logs: string }) {
  const facts: [string, ReactNode][] = [
    ['What', what[s.type] + (s.target && s.type !== 'app' ? `, ${s.target}` : '')], ['By', `${s.service} on ${s.server}`], ['Began', `${spell(Math.max(0, s.start_ms))} in`], ['Took', spell(s.duration_ms)],
    ...Object.entries(s.attributes ?? {}).filter(([k]) => k !== 'db.query.text' && k !== 'db.statement' && k !== 'exception.stacktrace').sort(([a], [b]) => a.localeCompare(b)),
  ]
  const stack = s.attributes?.['exception.stacktrace']
  return (
    <div className="space-y-2.5 bg-raised/60 px-4 pb-3 pt-1 text-xs">
      {s.message && <p className="[overflow-wrap:anywhere] text-rose-300">{s.message}</p>}
      <Said>{s.label}</Said>
      {stack && <pre className="max-h-64 overflow-auto whitespace-pre rounded-lg border border-line bg-panel px-3 py-2 font-mono text-2xs text-zinc-300">{stack}</pre>}
      <dl className="grid grid-cols-[fit-content(14rem)_1fr] gap-x-4 gap-y-0.5">
        {facts.map(([k, v]) => <div key={k} className="col-span-2 grid grid-cols-subgrid"><dt className="truncate text-zinc-500" title={k}>{k}</dt><dd className="min-w-0 text-zinc-200 [overflow-wrap:anywhere]">{v}</dd></div>)}
      </dl>
      <div className="flex flex-wrap items-center gap-2"><CopyButton text={s.label} label="Copy" /><Link to={logs} className="rounded-md px-2 py-1 text-zinc-400 underline decoration-zinc-600 underline-offset-2 hover:text-zinc-100">What {s.service} printed then</Link></div>
    </div>
  )
}
