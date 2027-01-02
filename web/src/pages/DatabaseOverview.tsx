import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { api, type DatabaseHealth, type Engine, type QueryStat, type Service } from '../api'
import { bytes, percent } from '../charts'
import { copied, plural, privateHost, references } from '../cluster'
import { useResource } from '../live'
import { useCan } from '../me'
import { ServiceTile } from '../logos'
import { Link, servicePath, type PanelTab } from '../router'
import { Button, Confirm, CopyButton, ErrorNote, Icon, Loading, Pill, Skeleton, Status, Time, duration, toast, type Tone } from '../ui'
import { drillNouns, engines, schedules, urlVar } from '../engines'

// The first page of a database: how it is doing, whether its data is safe,
// and where its time goes (ADR-100). The database says all of it itself.

const ports: Partial<Record<Engine, number>> = { postgres: 5432, mysql: 3306, mariadb: 3306, mongodb: 27017, redis: 6379 }

// How often the numbers are asked for again, while the page is looked at.
const EVERY = 30_000

// ms writes a time a statement took.
export const ms = (v: number) =>
  v < 1 ? `${v < 0.1 ? '< 0.1' : v.toFixed(1)} ms` : v < 1000 ? `${v < 10 ? v.toFixed(1) : Math.round(v)} ms` : v < 60_000 ? `${(v / 1000).toFixed(1)} s` : v < 3_600_000 ? `${Math.round(v / 60_000)} min` : `${(v / 3_600_000).toFixed(1)} h`

export function DatabaseOverview({ s, siblings, onChanged, go }: { s: Service; siblings: Service[]; onChanged: () => void; go: (t: PanelTab) => void }) {
  const { project, environment: env, name } = s
  const deploy = useCan('developer')
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => { if (!document.hidden) setTick((n) => n + 1) }, EVERY)
    return () => window.clearInterval(t)
  }, [])
  const res = useResource<DatabaseHealth | undefined>(['database-health', project, env, name], () => deploy ? api.databaseHealth(project, env, name) : Promise.resolve(undefined), { again: tick })
  const h = res.data
  return (
    <div className="space-y-6 p-4 sm:p-6">
      {deploy && (res.error && !h
        ? <ErrorNote>{name} does not say how it is doing: {res.error}</ErrorNote>
        : <Tiles h={h} engine={s.database!.engine} />)}
      <div className="grid items-start gap-4 [&>*]:min-w-0 @3xl:grid-cols-2">
        <Safety s={s} go={go} />
        <Address s={s} siblings={siblings} go={go} />
      </div>
      {h && h.running.length > 0 && <Running h={h} />}
      {deploy && (h || !res.error) && <Queries s={s} h={h} onChanged={() => { onChanged(); res.reload() }} />}
      {h && h.largest.length > 0 && <Largest h={h} engine={s.database!.engine} go={go} />}
      {!deploy && <p className="text-xs text-zinc-500">Its size, its connections and its slowest queries are for Developers and Admins.</p>}
    </div>
  )
}

export function Heading({ title, hint, children }: { title: string; hint?: ReactNode; children?: ReactNode }) {
  return (
    <div className="mb-2.5 flex flex-wrap items-center gap-x-2 gap-y-1.5">
      <h3 className="text-sm font-medium text-zinc-200">{title}</h3>
      {hint && <span className="text-xs text-zinc-500">{hint}</span>}
      {children && <div className="ml-auto flex items-center gap-2">{children}</div>}
    </div>
  )
}

export function Tile({ label, value, note, share, tone }: { label: string; value: ReactNode; note?: ReactNode; share?: number; tone?: Tone }) {
  return (
    <div className="card rounded-xl border border-line bg-panel px-4 py-3">
      <dt className="text-xs text-zinc-400">{label}</dt>
      <dd className="mt-1 text-xl font-semibold tabular-nums tracking-tight text-zinc-100">{value}</dd>
      {share !== undefined && (
        <dd className="mt-2 h-1.5 overflow-hidden rounded-full bg-raised" aria-hidden>
          <div className={`h-full rounded-full ${tone === 'bad' ? 'bg-rose-500' : tone === 'warn' ? 'bg-amber-500' : 'bg-(--chart-1)'}`} style={{ width: `${Math.max(1, Math.min(1, share) * 100)}%` }} />
        </dd>
      )}
      {note && <dd className="mt-1 text-xs text-zinc-500">{note}</dd>}
    </div>
  )
}

// Line is one fact of a list, with what can be done with it on its right.
export function Line({ label, children, action }: { label: ReactNode; children: ReactNode; action?: ReactNode }) {
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 px-4 py-3">
      <dt className="text-xs text-zinc-500">{label}</dt>
      <dd className="col-start-1 mt-0.5 min-w-0 text-zinc-200">{children}</dd>
      {action && <dd className="col-start-2 row-span-2 row-start-1">{action}</dd>}
    </div>
  )
}

function Tiles({ h, engine }: { h?: DatabaseHealth; engine: Engine }) {
  const grid = 'grid grid-cols-2 gap-3 @2xl:grid-cols-4'
  if (!h) return <div role="status" className={grid} aria-label="Loading">{[0, 1, 2, 3].map((i) => <Skeleton key={i} className="h-24 rounded-xl" />)}</div>
  const redis = engine === 'redis'
  const used = h.max_connections ? (h.connections ?? 0) / h.max_connections : 0
  const none = <span className="text-zinc-500">–</span>
  const up = h.up_seconds == null ? undefined : new Date(Date.now() - h.up_seconds * 1000).toISOString()
  return (
    <dl className={grid}>
      <Tile label={redis ? 'In memory' : 'Size'} value={h.bytes == null ? none : bytes(h.bytes)} note={redis ? 'used now' : 'on disk'} />
      <Tile label="Connections" value={h.connections == null ? none : h.connections.toLocaleString()} note={h.max_connections ? `of at most ${h.max_connections.toLocaleString()}` : undefined}
        share={h.max_connections ? used : undefined} tone={used > 0.9 ? 'bad' : used > 0.75 ? 'warn' : 'ok'} />
      <Tile label={redis ? 'Keys found' : 'Read from memory'} value={h.cache_hits == null ? none : h.cache_hits > 0.99 && h.cache_hits < 1 ? `${(Math.floor(h.cache_hits * 1000) / 10).toFixed(1)}%` : percent(h.cache_hits * 100)}
        note={h.cache_hits == null ? 'nothing read yet' : redis ? 'of those asked for' : 'instead of the disk'} />
      <Tile label="Running for" value={up ? duration(up, new Date().toISOString()) : none} note={h.version && `version ${h.version}`} />
    </dl>
  )
}

function Row({ tone, title, children, action }: { tone: Tone; title: ReactNode; children: ReactNode; action?: ReactNode }) {
  return (
    <li className="flex items-center gap-3 px-4 py-3">
      <div className="min-w-0 flex-1">
        <div className="text-sm"><Status tone={tone}>{title}</Status></div>
        <div className="mt-0.5 pl-4 text-xs text-zinc-500 [overflow-wrap:anywhere]">{children}</div>
      </div>
      {action}
    </li>
  )
}

// Safety says what is left if the server is lost, or a table dropped.
function Safety({ s, go }: { s: Service; go: (t: PanelTab) => void }) {
  const { project, environment: env, name } = s
  const d = s.database!
  const deploy = useCan('developer')
  const backups = useResource(['backups', project, env, name], () => api.backups(project, env, name))
  const pitr = useResource(['pitr', project, env, name], () => s.pitr ? api.pitr(project, env, name) : Promise.resolve(undefined), { again: !!s.pitr })
  const box = 'card divide-y divide-line overflow-hidden rounded-xl border border-line bg-panel'
  const open = (text: string) => deploy && <Button size="sm" onClick={() => go('database')}>{text}</Button>
  let rows: ReactNode
  if (s.preview) {
    rows = <Row tone="idle" title="Not backed up">It is part of a preview, and goes when the preview does.</Row>
  } else if (!backups.data) {
    return <section><Heading title="Is the data safe?" />{backups.error ? <ErrorNote>{backups.error}</ErrorNote> : <Loading rows={3} className="" />}</section>
  } else {
    const list = backups.data
    const done = list.filter((b) => b.kind === 'backup' && (b.status === 'succeeded' || b.status === 'failed'))
    const good = done.find((b) => b.status === 'succeeded')
    const failed = done[0]?.status === 'failed' ? done[0] : undefined
    const plan = schedules.find((x) => x.id === d.backup)?.label.toLowerCase()
    const drill = s.last_drill
    const counts = drill && list.find((b) => b.kind === 'drill' && b.number === drill.number)?.counts
    const [objects, things] = drillNouns[d.engine]
    rows = <>
      {failed
        ? <Row tone="bad" title="The last backup failed" action={open('Open')}><Time iso={failed.finished_at ?? failed.created_at} />{failed.message && `: ${failed.message}`}. {good ? <>The one before worked, <Time iso={good.finished_at ?? good.created_at} />.</> : 'None has worked yet.'}</Row>
        : good ? <Row tone={d.backup ? 'ok' : 'warn'} title={<>Backed up <Time iso={good.finished_at ?? good.created_at} /></>} action={!d.backup && open('Set a schedule')}>
            {plan && d.backup ? <>{good.size ? `${bytes(good.size)}, ` : ''}{plan}</> : 'By hand. Nothing is scheduled.'}
          </Row>
          : <Row tone={d.backup ? 'busy' : 'warn'} title={d.backup ? 'No backup yet' : 'Not backed up'} action={open(d.backup ? 'Open' : 'Set up backups')}>
              {d.backup ? `The first one comes by itself: ${plan}.` : 'If its server is lost, so is the data.'}
            </Row>}
      {drill ? (
        <Row tone={drill.status === 'failed' ? 'bad' : 'ok'} title={drill.status === 'failed' ? 'The last restore test failed' : <>Restore tested <Time iso={drill.finished_at} /></>} action={drill.status === 'failed' && open('Open')}>
          {drill.status === 'failed' ? <>{drill.message ?? `Backup #${drill.backup} could not be restored`}.{drill.verified && <> It last worked <Time iso={drill.verified} />.</>}</>
            : <>Backup #{drill.backup} came back whole{counts && `: ${plural(counts.objects, objects.slice(0, -1))}, ${plural(counts.rows, things.slice(0, -1))}`}</>}
        </Row>
      ) : <Row tone="idle" title="No restore tested yet">{good ? 'DokForge restores the newest backup into a throwaway copy and checks it.' : 'The first test comes after the first backup.'}</Row>}
      {copied(s) && (s.failover!.stage === 'on'
        ? <Row tone={s.failover_status?.protected ? 'ok' : 'warn'} title={s.failover_status?.protected ? 'Keeps working if a server is lost' : 'Would stop if its server is lost now'} action={open('Open')}>
            {s.failover_status?.protected ? 'A second copy on another server takes over.' : 'Its second copy is not in step.'}
          </Row>
        : <Row tone="busy" title={s.failover!.stage === 'leaving' ? 'The second copy is being removed' : 'Getting a second copy'} action={open('Open')}>On another server.</Row>)}
      {d.engine === 'postgres' && (s.pitr
        ? <Row tone={pitr.data?.error ? 'warn' : pitr.data?.from ? 'ok' : 'busy'} title={pitr.data?.from ? 'Can go back to any minute' : 'Any minute: waiting for the first copy'}>
            {pitr.data?.error ? `Sending its log failed: ${pitr.data.error}` : `of the last ${plural(s.pitr.keep, 'day')}`}
          </Row>
        : !copied(s) && <Row tone="idle" title="Can only go back to a backup" action={open('Set up')}>DokForge can also keep every minute of the last days.</Row>)}
    </>
  }
  return <section><Heading title="Is the data safe?" /><ul className={box}>{rows}</ul></section>
}

// Address says where it is reached, and by which apps.
function Address({ s, siblings, go }: { s: Service; siblings: Service[]; go: (t: PanelTab) => void }) {
  const engine = s.database!.engine
  const address = `${privateHost(s)}:${ports[engine]}`
  const reference = `\${{${s.name}.${urlVar(engine)}}}`
  const users = siblings.filter((a) => !a.database && references(a).includes(s.name))
  return (
    <section>
      <Heading title="Connect" />
      <dl className="card divide-y divide-line overflow-hidden rounded-xl border border-line bg-panel text-sm">
        <Line label={`Private address, for apps in ${s.environment}`} action={<CopyButton text={address} />}><span className="block truncate font-mono" title={address}>{address}</span></Line>
        <Line label="As a variable, with the password" action={<CopyButton text={`${urlVar(engine)}=${reference}`} />}><span className="block truncate font-mono" title={reference}>{reference}</span></Line>
        <div className="flex flex-wrap items-center gap-2 px-4 py-3">
          <dt className="text-xs text-zinc-500">Used by</dt>
          <dd className="flex flex-wrap items-center gap-2">
            {users.map((a) => <AppLink key={a.id} a={a} />)}
            {users.length === 0 && <span className="text-xs text-zinc-300">no app yet</span>}
          </dd>
          <dd className="ml-auto"><Button size="sm" variant="ghost" onClick={() => go('database')}>{users.length ? 'Connect another' : 'Connect an app'}</Button></dd>
        </div>
        {s.public && (
          <Line label={<Status tone={s.public.allow?.length ? 'ok' : 'warn'}><span className="text-zinc-500">Open to the internet{s.public.allow?.length ? ', for the addresses you listed' : ', for everyone'}</span></Status>}
            action={<CopyButton text={`${s.public.host}:${s.public.port}`} />}><span className="block truncate font-mono">{s.public.host ?? '…'}:{s.public.port}</span></Line>
        )}
      </dl>
    </section>
  )
}

function Running({ h }: { h: DatabaseHealth }) {
  return (
    <section>
      <Heading title="Running now" hint="for a second or longer" />
      <ul className="card divide-y divide-line overflow-hidden rounded-xl border border-line bg-panel">
        {h.running.map((q, i) => (
          <li key={i} className="flex items-center gap-3 px-4 py-2.5 text-sm">
            <span className={`w-16 shrink-0 tabular-nums ${q.seconds >= 60 ? 'text-amber-300' : 'text-zinc-300'}`}>{ms(q.seconds * 1000)}</span>
            <code className="min-w-0 flex-1 truncate font-mono text-xs text-zinc-300" title={q.text}>{q.text}</code>
            {q.waiting && <Pill tone="warn">waits for a lock</Pill>}
            {q.idle && <Pill tone="warn"><span title="A transaction was started and not ended. It keeps its locks, so others may have to wait.">transaction left open</span></Pill>}
          </li>
        ))}
      </ul>
    </section>
  )
}

const SHOWN = 8

function Queries({ s, h, onChanged }: { s: Service; h?: DatabaseHealth; onChanged: () => void }) {
  const { project, environment: env, name } = s
  const engine = s.database!.engine
  const label = engines.find((x) => x.id === engine)?.label ?? engine
  // These count only when started so; the others always do.
  const choice = engine === 'postgres' || engine === 'mariadb'
  const [by, setBy] = useState<'total' | 'mean'>('total')
  const [all, setAll] = useState(false)
  const [open, setOpen] = useState('')
  const [turn, setTurn] = useState<boolean | null>(null)
  const q = h?.queries
  const list = useMemo(() => [...(q?.list ?? [])].sort((a, b) => by === 'total' ? b.total_ms - a.total_ms : b.mean_ms - a.mean_ms), [q, by])
  const most = list.reduce((n, x) => Math.max(n, x.total_ms), 0)
  const what = engine === 'redis' ? 'commands' : engine === 'mongodb' ? 'operations' : 'queries'
  const hint = !q?.on ? undefined : q.slow_only ? `the last ${what} that took over ${ms(q.slow_ms ?? 0)}` : q.since ? <>counted since <Time iso={q.since} /></> : undefined
  const starting = !!s.query_stats && q && !q.on
  return (
    <section>
      <Heading title={`Slowest ${what}`} hint={hint}>
        {q?.on && list.length > 1 && (
          <div role="radiogroup" aria-label="Sort by" className="flex rounded-lg border border-line bg-canvas p-0.5">
            {([['total', 'Most time in total'], ['mean', 'Slowest each time']] as const).map(([id, text]) => (
              <button key={id} type="button" role="radio" aria-checked={by === id} onClick={() => setBy(id)}
                className={`h-6 whitespace-nowrap rounded-md px-2.5 text-xs transition-colors ${by === id ? 'bg-raised text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>{text}</button>
            ))}
          </div>
        )}
      </Heading>
      {!q ? <Loading rows={4} className="" /> : !q.on ? (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-3 rounded-xl border border-dashed border-line px-4 py-4">
          <p className="min-w-64 flex-1 text-sm text-zinc-400">
            {starting ? `${name} is being restarted. After that, the queries that take the most time show up here.`
              : <>{label} can count how often each query runs and how long it takes. {engine === 'mariadb' ? 'It needs some more memory for that. ' : ''}Then the slow ones show up here.</>}
          </p>
          {!starting && choice && <Button variant="accent" onClick={() => setTurn(true)}>Start counting</Button>}
        </div>
      ) : list.length === 0 ? (
        <p className="rounded-xl border border-dashed border-line px-4 py-6 text-center text-sm text-zinc-500">{q.slow_only ? `None. Nothing took that long lately.` : 'No queries yet.'}</p>
      ) : (
        <div className="card overflow-hidden rounded-xl border border-line bg-panel">
          <div className="hidden gap-4 border-b border-line px-4 py-2 text-xs text-zinc-500 @4xl:flex">
            <span className="flex-1">{what[0].toUpperCase() + what.slice(1, -1).replace(/ie$/, 'y')}</span>
            <span className="w-20 text-right">Times run</span><span className="w-20 text-right">Average</span><span className="w-20 text-right">Longest</span><span className="w-32">In total</span>
          </div>
          <ul className="divide-y divide-line">
            {(all ? list : list.slice(0, SHOWN)).map((x) => <QueryRow key={x.text} q={x} most={most} open={open === x.text} onOpen={() => setOpen(open === x.text ? '' : x.text)} />)}
          </ul>
          {list.length > SHOWN && <button type="button" onClick={() => setAll(!all)} className="w-full border-t border-line px-4 py-2 text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">{all ? 'Show fewer' : `Show all ${list.length}`}</button>}
        </div>
      )}
      {q?.on && choice && s.query_stats && (
        <p className="mt-2 text-xs text-zinc-500">The values in the queries are left out. <button type="button" onClick={() => setTurn(false)} className="underline hover:text-zinc-200">Stop counting</button></p>
      )}
      {turn !== null && (
        <Confirm title={turn ? `Count the queries of ${name}?` : `Stop counting the queries of ${name}?`} confirm={turn ? 'Restart and count' : 'Restart and stop'}
          body={<>{name} restarts for this. Apps cannot reach it for a few seconds. {turn ? 'The values in the queries are left out of what is kept.' : 'What was counted is no longer shown.'}</>}
          onConfirm={async () => {
            await api.setQueryStats(project, env, name, turn)
            toast(`Restarting ${name}`)
            onChanged()
          }}
          onClose={() => setTurn(null)} />
      )}
    </section>
  )
}

function QueryRow({ q, most, open, onOpen }: { q: QueryStat; most: number; open: boolean; onOpen: () => void }) {
  const cell = 'tabular-nums text-zinc-300 @4xl:text-right'
  return (
    <li>
      <button type="button" aria-expanded={open} onClick={onOpen} className="flex w-full flex-wrap items-center gap-x-4 gap-y-1 px-4 py-2.5 text-left text-sm hover:bg-hover">
        <span className="flex w-full min-w-0 items-center gap-2 @4xl:w-auto @4xl:flex-1">
          <code className="truncate font-mono text-xs text-zinc-200">{q.text.replace(/\s+/g, ' ')}</code>
          {q.scan && <Pill tone="warn">no index</Pill>}
        </span>
        <span className={`${cell} text-xs @4xl:w-20 @4xl:text-sm`}>{q.calls.toLocaleString()}<span className="text-zinc-500 @4xl:hidden"> {q.calls === 1 ? 'time' : 'times'}</span></span>
        <span className={`${cell} text-xs @4xl:w-20 @4xl:text-sm`}><span className="text-zinc-500 @4xl:hidden">average </span>{ms(q.mean_ms)}</span>
        <span className={`${cell} hidden text-xs @md:inline @4xl:w-20 @4xl:text-sm`}><span className="text-zinc-500 @4xl:hidden">longest </span>{ms(q.max_ms)}</span>
        <span className={`${cell} text-xs @4xl:hidden`}><span className="text-zinc-500">in total </span>{ms(q.total_ms)}</span>
        <span className="hidden w-32 items-center gap-2 @4xl:flex">
          <span className="h-1.5 flex-1 overflow-hidden rounded-full bg-raised"><span className="block h-full rounded-full bg-(--chart-1)" style={{ width: `${most > 0 ? Math.max(2, q.total_ms / most * 100) : 0}%` }} /></span>
          <span className="w-14 text-right text-xs tabular-nums text-zinc-300">{ms(q.total_ms)}</span>
        </span>
      </button>
      {open && (
        <div className="border-t border-line bg-canvas px-4 py-3">
          <pre className="max-h-72 overflow-auto whitespace-pre-wrap font-mono text-xs text-zinc-200 [overflow-wrap:anywhere]">{q.text}</pre>
          <div className="mt-2 flex flex-wrap items-center justify-between gap-3 text-xs text-zinc-500">
            <span>{q.scan && 'It read the whole collection, because no index fits what it looks for.'}</span>
            <CopyButton text={q.text} />
          </div>
        </div>
      )}
    </li>
  )
}

function Largest({ h, engine, go }: { h: DatabaseHealth; engine: Engine; go: (t: PanelTab) => void }) {
  const most = Math.max(...h.largest.map((t) => t.bytes ?? 0), 1)
  const schemas = new Set(h.largest.map((t) => t.schema ?? '')).size > 1
  return (
    <section>
      <Heading title={engine === 'mongodb' ? 'Largest collections' : 'Largest tables'}><Button size="sm" variant="ghost" onClick={() => go('data')}><Icon name="table" className="size-3.5" />Look at the data</Button></Heading>
      <ul className="card divide-y divide-line overflow-hidden rounded-xl border border-line bg-panel">
        {h.largest.map((t) => (
          <li key={`${t.schema}.${t.name}`} className="flex items-center gap-4 px-4 py-2.5 text-sm">
            <span className="min-w-0 flex-1 truncate font-mono text-xs text-zinc-200">{schemas && t.schema ? `${t.schema}.` : ''}{t.name}</span>
            {t.rows != null && t.rows >= 0 && <span className="shrink-0 text-xs tabular-nums text-zinc-500">about {plural(t.rows, engine === 'mongodb' ? 'document' : 'row')}</span>}
            <span className="hidden h-1.5 w-32 shrink-0 overflow-hidden rounded-full bg-raised @xl:block"><span className="block h-full rounded-full bg-(--chart-1)" style={{ width: `${Math.max(1, (t.bytes ?? 0) / most * 100)}%` }} /></span>
            <span className="w-16 shrink-0 text-right text-xs tabular-nums text-zinc-300">{t.bytes == null ? '–' : bytes(t.bytes)}</span>
          </li>
        ))}
      </ul>
    </section>
  )
}

// AppLink opens an app's variables, where it is connected to a database.
export function AppLink({ a, add, onConnect }: { a: Service; add?: boolean; onConnect?: () => void }) {
  const cls = 'flex items-center gap-2 rounded-lg border border-line-strong bg-raised py-1 pl-1.5 pr-2.5 text-xs font-medium text-zinc-100 hover:bg-hover'
  if (onConnect) return <button type="button" onClick={onConnect} className={cls}><Icon name="plus" className="mx-0.5 size-3.5 text-zinc-500" />{a.name}</button>
  return (
    <Link to={servicePath(a.project, a.environment, a.name, 'variables')} title={`Open the variables of ${a.name}`} className={cls}>
      {!add && <ServiceTile service={a} size="sm" className="scale-75" />}<span className={add ? 'pl-1' : ''}>{a.name}</span>
      {add && <Icon name="chevron" className="size-3 -rotate-90 text-zinc-500" />}
    </Link>
  )
}
