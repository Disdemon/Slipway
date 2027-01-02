import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type PointerEvent } from 'react'
import { api, type Service, type TraceList, type TraceRecorder, type TraceSummary } from '../api'
import { clockSeconds, exact, shortDay } from '../clock'
import { plural } from '../cluster'
import { listed } from '../diagnose'
import { staged } from '../held'
import { ServiceTile } from '../logos'
import { marksOf } from '../logs'
import { useCan } from '../me'
import { Link, address, here, navigate, servicePath } from '../router'
import { canFollow, following, languageNames, ranges, shareText, slower, spell, traceAskOf, tracePath, traceSearch, usualTraces, willFollow, type TraceAsk } from '../traces'
import { Button, ErrorNote, Icon, Loading, Menu, MenuCheck, MenuItem, MenuRule, Modal, Pill, toast } from '../ui'
import { AppMark } from './LogLines'

// The requests that were followed through an environment's apps, to find the
// slow and the failed ones. One of them is in Trace.tsx. See
// docs/adr/0122-following-a-request.md.

const select = 'h-7 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent'

export function ProjectTraces({ project, env, services, onChanged }: { project: string; env: string; services: Service[]; onChanged: () => void }) {
  const can = services.filter(canFollow)
  const on = services.filter(following)
  const soon = can.filter((s) => willFollow(s) && !following(s))
  if (!on.length && !soon.length) return <Start services={can} env={env} onChanged={onChanged} />
  return <Requests project={project} env={env} services={services} on={on} soon={soon} onChanged={onChanged} />
}

// Start says what this is for, and has it switched on.
function Start({ services, env, onChanged }: { services: Service[]; env: string; onChanged: () => void }) {
  const admin = useCan('developer')
  return (
    <div className="mx-auto max-w-3xl px-4 py-8 sm:px-8 sm:py-12">
      <h2 className="text-xl font-semibold tracking-tight text-zinc-100">See what a slow request waited for</h2>
      <p className="mt-2 max-w-2xl text-sm leading-relaxed text-zinc-400">
        DokForge can follow a request through all your apps and databases, and show every query and every call, with how long each took. You see at a glance where the time goes, and where a failure began. The record of one request is called a trace.
      </p>
      <Example />
      {services.length === 0 ? (
        <p className="mt-6 rounded-xl border border-dashed border-line px-4 py-6 text-center text-sm text-zinc-500">There is no app in {env} yet whose requests could be followed.</p>
      ) : admin ? (
        <section className="mt-6 rounded-xl border border-line bg-panel p-4 sm:p-5">
          <h3 className="text-sm font-semibold text-zinc-100">Whose requests should be followed?</h3>
          <Chooser services={services} first onDone={onChanged} />
        </section>
      ) : <p className="mt-6 text-sm text-zinc-500">A developer of the team can switch it on.</p>}
    </div>
  )
}

// Example is what one looks like, drawn small.
function Example() {
  const rows: [string, number, number, string, number?][] = [['GET /orders/1042', 0, 100, '640 ms'], ['web', 1, 97, '622 ms', 2], ['api', 6, 88, '563 ms', 0], ['24 queries for prices', 14, 74, '474 ms', 1], ['payments.example', 90, 4, '24 ms']]
  return (
    <div role="img" aria-label="An example: a request of 640 ms, of which 24 queries to the database took 474 ms" className="mt-6 space-y-1.5 rounded-xl border border-line bg-panel px-4 py-4 text-xs">
      <p className="pb-1 font-medium text-zinc-400">An example</p>
      {rows.map(([name, from, wide, took, mark], i) => (
        <div key={name} className="flex items-center gap-3">
          <span className="flex w-40 shrink-0 items-center gap-1.5 truncate text-zinc-300 sm:w-56" style={{ paddingLeft: Math.min(i, 3) * 10 }}><AppMark n={mark} /><span className="truncate">{name}</span></span>
          <span className="relative h-3 flex-1"><span className="absolute inset-y-0 rounded-[3px]" style={{ left: `${from}%`, width: `${wide}%`, background: mark === undefined ? 'var(--color-zinc-500)' : `var(--app-${mark + 1})` }} /></span>
          <span className="w-14 shrink-0 text-right tabular-nums text-zinc-400">{took}</span>
        </div>
      ))}
    </div>
  )
}

// Chooser switches the following of requests on and off for several apps.
function Chooser({ services, first, onDone }: { services: Service[]; first?: boolean; onDone: () => void }) {
  // Those with visitors come first: a request begins there.
  const list = useMemo(() => [...services].sort((a, b) => Number(!a.domains.length) - Number(!b.domains.length) || a.name.localeCompare(b.name)), [services])
  const had = useMemo(() => new Set(list.filter(willFollow).map((s) => s.name)), [list])
  const [picked, setPicked] = useState(() => new Set(first ? list.map((s) => s.name) : had))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const changes = list.filter((s) => picked.has(s.name) !== had.has(s.name))
  const waits = changes.some((s) => s.review_changes)
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    const failed: string[] = []
    for (const s of changes) {
      try {
        await api.changeSettings(s.project, s.environment, s.name, picked.has(s.name) ? { trace: {} } : { no_trace: true })
      } catch (err) {
        failed.push(`${s.name}: ${err instanceof Error ? err.message : String(err)}`)
      }
    }
    setBusy(false)
    onDone()
    if (failed.length) setError(failed.join('. '))
    else toast(waits ? 'Saved. Deploy the waiting changes to begin' : 'Saved')
  }
  return (
    <form onSubmit={(e) => void save(e)}>
      <p className="mt-1 text-xs text-zinc-400">Best for all that work on the same requests: where one is left out, its part of the way is missing.</p>
      <div className="mt-3 grid gap-2 sm:grid-cols-2">
        {list.map((s) => {
          const on = picked.has(s.name)
          return (
            <label key={s.id} className={`flex min-w-0 cursor-pointer items-center gap-2.5 rounded-lg border px-3 py-2 text-sm ${on ? 'border-accent bg-accent/5' : 'border-line hover:bg-hover'}`}>
              <input type="checkbox" className="size-4 shrink-0" checked={on} onChange={() => setPicked((x) => { const n = new Set(x); if (!n.delete(s.name)) n.add(s.name); return n })} />
              <ServiceTile service={s} size="sm" />
              <span className="min-w-0"><span className="block truncate font-medium text-zinc-200">{s.name}</span>
                <span className="block truncate text-xs text-zinc-500">{staged(s).spec.trace ? shareText(staged(s).spec.trace?.every) : s.domains[0]?.host ?? 'Asked by other apps'}</span></span>
            </label>
          )
        })}
      </div>
      <ul className="mt-4 space-y-1.5 text-xs leading-relaxed text-zinc-400">
        {[
          'Works by itself for apps in Node.js, Python, Java and .NET. Others, such as Go or PHP, have to record their steps themselves, with OpenTelemetry.',
          'Your code stays as it is: DokForge adds the recording when the app starts, so each is deployed once more, as for any change. It uses some more memory and processor time.',
          'What was recorded stays on your servers for 3 days. Passwords, headers and the values in queries are left out.',
        ].map((t) => <li key={t} className="flex gap-2"><Icon name="check" className="mt-0.5 size-3.5 shrink-0 text-zinc-500" />{t}</li>)}
      </ul>
      {error && <div className="mt-3"><ErrorNote>{error}</ErrorNote></div>}
      <div className="mt-4 flex justify-end"><Button variant="accent" type="submit" busy={busy} disabled={!changes.length}>{first ? 'Follow their requests' : 'Save'}</Button></div>
    </form>
  )
}

const stamp = (at: Date) => (at.toDateString() === new Date().toDateString() ? clockSeconds(at) : `${shortDay(at)} ${clockSeconds(at)}`)

function Requests({ project, env, services, on, soon, onChanged }: { project: string; env: string; services: Service[]; on: Service[]; soon: Service[]; onChanged: () => void }) {
  const [ask, setAsk] = useState<TraceAsk>(() => traceAskOf(window.location.search))
  const [found, setFound] = useState<TraceList>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [choosing, setChoosing] = useState(false)
  const editor = useCan('developer')
  const latest = useRef(0)
  const age = services.map((s) => s.name + s.created_at).join()
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const marks = useMemo(() => marksOf(services), [age])

  const run = useCallback(async (a: TraceAsk, older?: TraceList) => {
    const mine = ++latest.current
    setBusy(true)
    const ms = ranges.find((r) => r.id === a.range)?.ms
    try {
      const r = await api.traces(project, env, { services: a.services, since: ms ? new Date(Date.now() - ms).toISOString() : undefined, until: older?.more_before ?? undefined,
        failed: a.failed, min_ms: a.min, q: a.text.trim(), sort: a.sort, limit: 100 })
      if (mine !== latest.current) return
      setError('')
      setFound(older ? { ...r, requests: [...older.requests, ...r.requests] } : r)
    } catch (e) {
      if (mine === latest.current) setError(e instanceof Error ? e.message : String(e))
    } finally {
      if (mine === latest.current) setBusy(false)
    }
  }, [project, env])

  const go = (change: Partial<TraceAsk> = {}) => {
    const next = { ...ask, ...change }
    setAsk(next)
    window.history.replaceState(null, '', address(here() + traceSearch(next)))
    void run(next)
  }
  const running = on.map((s) => s.name).join()
  useEffect(() => {
    if (running) void run(traceAskOf(window.location.search))
  }, [run, running])
  // Somebody who has just switched it on waits for the first.
  const waiting = !!found && found.requests.length === 0 && !ask.text && !ask.failed && !ask.min && !ask.services.length
  useEffect(() => {
    if (!waiting) return
    const t = window.setInterval(() => void run(ask), 10_000)
    return () => window.clearInterval(t)
  }, [waiting, run, ask])

  const list = found?.requests ?? []
  const most = Math.max(...list.map((r) => r.duration_ms), 1)
  const names = on.map((s) => s.name).sort()
  const narrowed = !!(ask.text || ask.failed || ask.min || ask.services.length)
  return (
    <div className="space-y-4 p-4 sm:p-6">
      <Recorders on={on} soon={soon} recorders={found?.recorders ?? []} project={project} env={env} onChoose={editor ? () => setChoosing(true) : undefined} />
      {on.length > 0 && (
        <form onSubmit={(e) => { e.preventDefault(); go() }} role="search" className="flex flex-wrap items-center gap-2">
          <div className="flex shrink-0 rounded-lg border border-line bg-raised p-0.5 text-xs" role="group" aria-label="Which requests first">
            {(['newest', 'slowest'] as const).map((v) => (
              <button key={v} type="button" onClick={() => go({ sort: v })} aria-pressed={ask.sort === v}
                className={`rounded-md px-3 py-1 ${ask.sort === v ? 'bg-hover text-zinc-100' : 'text-zinc-400 hover:text-zinc-200'}`}>{v === 'newest' ? 'Newest' : 'Slowest'}</button>
            ))}
          </div>
          <Menu button={(open) => (
            <button type="button" aria-expanded={open} className="flex h-7 items-center gap-1.5 rounded-lg border border-line bg-raised px-2.5 text-xs text-zinc-200 hover:bg-hover">
              <Icon name="layers" className="size-3.5 text-zinc-500" />
              {ask.services.length === 0 ? 'Through any app' : ask.services.length === 1 ? `Through ${ask.services[0]}` : `Through ${ask.services.length} apps`}
              <Icon name="chevron" className="size-3 text-zinc-500" />
            </button>
          )}>
            {names.map((n) => (
              <MenuCheck key={n} checked={ask.services.includes(n)} onChange={(v) => go({ services: v ? [...ask.services, n] : ask.services.filter((o) => o !== n) })}><AppMark n={marks.get(n)} /><span className="truncate">{n}</span></MenuCheck>
            ))}
            {ask.services.length > 0 && <><MenuRule /><MenuItem stay onClick={() => go({ services: [] })}>Any of them</MenuItem></>}
          </Menu>
          <select value={ask.range} onChange={(e) => go({ range: e.target.value })} aria-label="Time range" className={select}>
            {ranges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
          </select>
          <select value={ask.min} onChange={(e) => go({ min: Number(e.target.value) })} aria-label="How slow" className={select}>
            {slower.map((s) => <option key={s.ms} value={s.ms}>{s.label}</option>)}
            {!slower.some((s) => s.ms === ask.min) && <option value={ask.min}>Took over {spell(ask.min)}</option>}
          </select>
          <button type="button" aria-pressed={ask.failed} onClick={() => go({ failed: !ask.failed })}
            className={`h-7 rounded-lg border px-2.5 text-xs ${ask.failed ? 'border-rose-400/40 bg-rose-400/10 text-rose-300' : 'border-line bg-raised text-zinc-200 hover:bg-hover'}`}>Only failed</button>
          <input value={ask.text} onChange={(e) => setAsk({ ...ask, text: e.target.value })} maxLength={200} placeholder="Address contains" aria-label="Search in the address"
            className="h-7 min-w-0 grow basis-32 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-600 focus:border-accent sm:max-w-60" />
          <Button size="sm" variant="accent" type="submit" busy={busy}><Icon name="search" className="size-3.5" /> Search</Button>
        </form>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
      {found?.unavailable?.map((u) => <ErrorNote key={u.server}>Server {u.server} was not searched: {u.error}</ErrorNote>)}
      {on.length === 0 ? null : !found ? (!error && <Loading rows={6} className="" />) : list.length === 0 ? (
        <Nothing waiting={waiting} on={on} narrowed={narrowed} range={ask.range} onWiden={() => go({ ...usualTraces, sort: ask.sort, range: 'all' })} />
      ) : (
        <div className={`space-y-4 transition-opacity ${busy ? 'opacity-60' : ''}`}>
          <Dots list={list} of={ask.sort === 'slowest' ? `the ${plural(list.length, 'slowest request')}` : found.more_before ? `the latest ${plural(list.length, 'request')}` : 'each request'} onOpen={(t) => navigate(tracePath(project, env, t))} />
          <ul className="card divide-y divide-line overflow-hidden rounded-xl border border-line bg-panel">
            {list.map((t) => <Item key={t.id} t={t} to={tracePath(project, env, t)} mark={marks.get(t.service)} most={most} />)}
          </ul>
          <div className="flex items-center justify-between gap-3 text-xs text-zinc-500">
            <span>{ask.sort === 'slowest' ? `The ${plural(list.length, 'slowest request')} of ${ask.range === 'all' ? 'all that is kept' : 'the ' + ranges.find((r) => r.id === ask.range)!.label.toLowerCase()}`.replace('The 1 slowest', 'The slowest') : `${found.more_before ? 'The newest ' : ''}${plural(list.length, 'request')}`}. They are kept for 3 days.</span>
            {found.more_before && ask.sort === 'newest' && <Button size="sm" variant="ghost" busy={busy} onClick={() => void run(ask, found)}>Load older ones</Button>}
          </div>
        </div>
      )}
      {choosing && (
        <Modal title="Whose requests are followed" wide onClose={() => setChoosing(false)}>
          <Chooser services={services.filter(canFollow)} onDone={() => { setChoosing(false); onChanged() }} />
        </Modal>
      )}
    </div>
  )
}

// Recorders says whose requests are followed and what keeps one from it.
function Recorders({ on, soon, recorders, project, env, onChoose }: { on: Service[]; soon: Service[]; recorders: TraceRecorder[]; project: string; env: string; onChoose?: () => void }) {
  const of = (s: Service) => recorders.find((r) => r.service === s.name)
  const troubles = on.filter((s) => of(s)?.problem)
  const dropped = on.filter((s) => !of(s)?.problem && of(s)?.dropped)
  const settings = (s: Service) => <Link to={servicePath(project, env, s.name, 'settings') + '#requests'} className="font-medium underline decoration-zinc-500 underline-offset-2 hover:decoration-current">{s.name}</Link>
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <h2 className="text-sm font-medium text-zinc-200">Followed requests</h2>
        <p className="min-w-0 text-xs text-zinc-500">
          {on.length > 0 && <>Through {on.map((s, i) => {
            const how = languageNames(of(s)?.language)
            return <span key={s.id}>{i > 0 && (i === on.length - 1 ? ' and ' : ', ')}{settings(s)}{(how || (s.spec.trace?.every ?? 1) > 1) && ` (${[how, (s.spec.trace?.every ?? 1) > 1 && `1 request in ${s.spec.trace!.every}`].filter(Boolean).join(', ')})`}</span>
          })}{on.some((s) => (s.spec.trace?.every ?? 1) > 1) && '. The others are not recorded.'}</>}
        </p>
        {onChoose && <Button size="sm" className="ml-auto" onClick={onChoose}>Choose apps</Button>}
      </div>
      {soon.length > 0 && <Note>{listed(soon.map((s) => s.name))} {soon.length === 1 ? 'is' : 'are'} not followed yet: that begins once the waiting {soon.length === 1 ? 'change is' : 'changes are'} deployed.</Note>}
      {troubles.map((s) => <Note key={s.id} bad>{settings(s)}: {of(s)!.problem}</Note>)}
      {dropped.map((s) => <Note key={s.id}>{settings(s)} records more than is kept, so some of its steps are missing. Follow fewer of its requests, in its settings.</Note>)}
    </div>
  )
}

const Note = ({ children, bad }: { children: React.ReactNode; bad?: boolean }) => (
  <p className={`flex items-start gap-2.5 rounded-xl border px-4 py-2.5 text-sm text-zinc-300 ${bad ? 'border-amber-400/30 bg-amber-400/10' : 'border-line bg-panel'}`}>
    <Icon name={bad ? 'alert' : 'clock'} className={`mt-0.5 size-4 shrink-0 ${bad ? 'text-amber-300' : 'text-zinc-500'}`} /><span className="min-w-0 break-words">{children}</span>
  </p>
)

function Nothing({ waiting, on, narrowed, range, onWiden }: { waiting: boolean; on: Service[]; narrowed: boolean; range: string; onWiden: () => void }) {
  const open = on.find((s) => s.domains.length)
  return (
    <div className="rounded-xl border border-dashed border-line px-4 py-10 text-center text-sm text-zinc-500">
      {waiting ? (
        <>
          <p className="text-zinc-300">No requests {range === 'all' ? 'yet' : 'in this time'}.</p>
          <p className="mt-1">{open ? <>Open <a href={`https://${open.domains[0].host}`} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">{open.domains[0].host}</a> to make one: it is here a few seconds later.</> : 'As soon as an app is asked for something, it is here.'}</p>
        </>
      ) : <p>No request matches.</p>}
      {(narrowed || range !== 'all') && <Button size="sm" className="mt-4" onClick={onWiden}>{narrowed ? 'Show all that are kept' : 'Look further back'}</Button>}
    </div>
  )
}

function Item({ t, to, mark, most }: { t: TraceSummary; to: string; mark?: number; most: number }) {
  const at = new Date(t.start)
  return (
    <li>
      <Link to={to} className="flex items-center gap-x-4 gap-y-1 px-4 py-2 text-sm hover:bg-hover/60 focus-visible:bg-hover/60 max-sm:flex-wrap">
        <time dateTime={t.start} title={exact(at)} className="w-28 shrink-0 text-xs tabular-nums text-zinc-500 max-sm:order-4 max-sm:w-auto">{stamp(at)}</time>
        <span className="flex w-28 shrink-0 items-center gap-1.5 text-xs text-zinc-300 max-sm:order-3 max-sm:w-auto"><AppMark n={mark} /><span className="truncate">{t.service}</span></span>
        <span className="flex min-w-0 flex-1 items-center gap-2 max-sm:order-1 max-sm:basis-[calc(100%-6rem)]">
          <span className="truncate font-mono text-xs text-zinc-100" title={t.name}>{t.name}</span>
          {t.failed ? <Pill tone="bad">{t.status && t.status >= 400 ? `Failed, ${t.status}` : 'Failed'}</Pill> : t.status && t.status >= 400 ? <Pill>{t.status}</Pill> : null}
          {t.own && <Pill>No visitor</Pill>}
        </span>
        <span aria-hidden className="h-1.5 w-40 shrink-0 overflow-hidden rounded-full bg-raised max-lg:hidden"><span className={`block h-full rounded-full ${t.failed ? 'bg-rose-400' : 'bg-(--chart-1)'}`} style={{ width: `${Math.max(1, (100 * t.duration_ms) / most)}%` }} /></span>
        <span className="w-16 shrink-0 text-right text-xs tabular-nums text-zinc-200 max-sm:order-2 max-sm:w-20">{spell(t.duration_ms)}</span>
      </Link>
    </li>
  )
}

const HEIGHT = 132
// Dots is each request by when it was and how long it took, so that the slow
// ones stand out. The list under it has the same for the keyboard.
function Dots({ list, of, onOpen }: { list: TraceSummary[]; of: string; onOpen: (t: TraceSummary) => void }) {
  const [near, setNear] = useState<number>()
  const about = useId()
  const box = useRef<HTMLDivElement>(null)
  const { dots, ticks, from, to } = useMemo(() => {
    const times = list.map((t) => Date.parse(t.start))
    const from = Math.min(...times), to = Math.max(...times)
    // Ten times as long is one step up, as one slow request would press all
    // the others to the floor.
    const low = Math.floor(Math.log10(Math.max(0.1, Math.min(...list.map((t) => t.duration_ms)))))
    const high = Math.max(low + 1, Math.log10(1.15 * Math.max(1, ...list.map((t) => t.duration_ms))))
    const y = (ms: number) => (Math.log10(Math.max(0.1, ms)) - low) / (high - low)
    return { from, to, ticks: Array.from({ length: Math.floor(high) - low + 1 }, (_, i) => ({ y: i / (high - low), ms: 10 ** (low + i) })),
      dots: list.map((t, i) => ({ x: to > from ? (times[i] - from) / (to - from) : 0.5, y: Math.max(0, y(t.duration_ms)) })) }
  }, [list])
  const find = (e: PointerEvent) => {
    const r = box.current!.getBoundingClientRect()
    let best: number | undefined, least = 28 ** 2
    dots.forEach((d, i) => {
      const far = (d.x * r.width - (e.clientX - r.left)) ** 2 + ((1 - d.y) * r.height - (e.clientY - r.top)) ** 2
      if (far < least) [best, least] = [i, far]
    })
    setNear(best)
  }
  if (list.length < 3) return null
  const t = near === undefined ? undefined : list[near]
  const d = near === undefined ? undefined : dots[near]
  return (
    <section aria-labelledby={about} className="card rounded-xl border border-line bg-panel px-4 pb-2 pt-3">
      <h3 id={about} className="text-xs font-medium text-zinc-400">How long {of} took<span className="font-normal text-zinc-500">, by when it was. Choose one to look inside.</span></h3>
      <div aria-hidden className="mt-3 flex" style={{ height: HEIGHT }}>
        <div className="relative w-14 shrink-0 text-2xs tabular-nums text-zinc-500">{ticks.map((k) => <span key={k.ms} className="absolute right-3 translate-y-1/2 whitespace-nowrap" style={{ bottom: `${k.y * 100}%` }}>{spell(k.ms)}</span>)}</div>
        <div ref={box} onPointerMove={find} onPointerLeave={() => setNear(undefined)} onClick={() => t && onOpen(t)} className={`relative mr-2 min-w-0 flex-1 ${t ? 'cursor-pointer' : ''}`}>
          {ticks.map((k) => <span key={k.ms} className="absolute inset-x-0 border-t border-line" style={{ bottom: `${k.y * 100}%` }} />)}
          {dots.map((p, i) => (
            <span key={list[i].id} className={`absolute size-2 -translate-x-1/2 translate-y-1/2 ring-2 ring-panel ${list[i].failed ? 'z-[1] rotate-45 rounded-[1px] bg-rose-400' : 'rounded-full bg-(--chart-1)'} ${near === i ? 'z-[2] scale-150' : ''}`} style={{ left: `${p.x * 100}%`, bottom: `${p.y * 100}%` }} />
          ))}
          {t && d && (
            <div className="pointer-events-none absolute z-10 w-max max-w-64 rounded-lg border border-line-strong bg-raised px-2.5 py-1.5 text-xs shadow-xl shadow-black/40"
              style={{ [d.x > 0.5 ? 'right' : 'left']: `calc(${(d.x > 0.5 ? 1 - d.x : d.x) * 100}% + 12px)`, [d.y > 0.5 ? 'top' : 'bottom']: `calc(${(d.y > 0.5 ? 1 - d.y : d.y) * 100}% - 8px)` }}>
              <p className="truncate font-mono text-zinc-100">{t.name}</p>
              <p className="text-zinc-400"><span className="text-zinc-200">{spell(t.duration_ms)}</span> at {stamp(new Date(t.start))}{t.failed && <span className="text-rose-300">, failed</span>}</p>
            </div>
          )}
        </div>
      </div>
      <div aria-hidden className="mt-2 flex justify-between pl-14 pr-2 text-2xs tabular-nums text-zinc-500"><span>{stamp(new Date(from))}</span>
        {list.some((x) => x.failed) && <span className="flex items-center gap-3"><span className="flex items-center gap-1.5"><span className="size-2 rounded-full bg-(--chart-1)" />Answered</span><span className="flex items-center gap-1.5"><span className="size-[7px] rotate-45 rounded-[1px] bg-rose-400" />Failed</span></span>}
        <span>{stamp(new Date(to))}</span></div>
    </section>
  )
}
