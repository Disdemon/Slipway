import { useState, type ReactNode } from 'react'
import { api, type Node, type OldGroup, type OldMove } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
import { ago, Button, Confirm, StatusDot, toastError } from '../ui'

// Moving an app over from the other platform on its server with one press. See
// docs/adr/0137-moving-an-app-over.md.

const and = (all: string[]) => all.length < 2 ? all.join('') : `${all.slice(0, -1).join(', ')} and ${all.at(-1)}`
const sentence = (s: string) => /[.!?)]$/.test(s) ? s : `${s}.`
// upper begins a sentence, unless the name of an app does.
const upper = (s: string) => /^(the|it|another) /.test(s) ? s[0].toUpperCase() + s.slice(1) : s

export const goesOn = (m?: OldMove | null) => m?.status === 'running' || m?.status === 'undoing'

// useOldGroups is what moves over together on a shared server. Every step of a
// move reports a change, which fetches it again.
export function useOldGroups(node?: Node) {
  const admin = useCan('admin')
  const on = admin && !!node?.beside
  return useResource(['old-groups', node?.id ?? '', on], async () => on ? (await api.oldGroups(node.id)).groups : []).data ?? []
}

export const groupOf = (groups: OldGroup[], at: { project: string; environment: string; name: string }) =>
  groups.find((g) => g.project === at.project && g.environment === at.environment && g.services.some((s) => s.name === at.name))

// steps are what a move does, in order, for those who wait for it.
const steps: Record<string, (there: string) => string> = {
  check: () => 'Looking at it here and there',
  try: () => 'Copying the data to try it. The old one runs',
  stop: () => 'Stopping the old one',
  copy: () => 'Copying what was saved since',
  start: () => 'Starting it here with that data',
  switch: () => 'Switching its domains',
  end: () => 'It is here. Making sure that the old one stays stopped',
  back: (there) => `Starting the one at ${there} again`,
}

// Doing says what a move does now, and since when nobody is served.
export function Doing({ m, there }: { m: OldMove; there: string }) {
  const away = m.stopped_at && !['back', 'switch', 'end'].includes(m.step ?? '') && m.status === 'running'
  return (
    <span role="status" className="flex flex-wrap items-center gap-x-2 text-xs text-zinc-300">
      <StatusDot tone="busy" />{m.status === 'undoing' ? steps.back(there) : steps[m.step ?? '']?.(there) ?? 'Moving'}…
      {away && <span className="text-zinc-500">Stopped {ago(m.stopped_at)}</span>}
    </span>
  )
}

// Ended says how the last move went, if that needs saying.
export function Ended({ g, there }: { g: OldGroup; there: string }) {
  const m = g.move
  if (!m || goesOn(m)) return null
  return (
    <>
      {m.status === 'failed' && <p role="alert" className="text-xs text-rose-300 wrap-anywhere">It did not move over. {sentence(upper(m.message ?? ''))} {!/Look at the old one/.test(m.message ?? '') && `The one at ${there} runs as before.`}</p>}
      {m.status === 'done' && m.message && <p role="alert" className="text-xs text-rose-300 wrap-anywhere">{sentence(upper(m.message))}</p>}
      {m.status === 'done' && m.notes?.map((n) => <p key={n} className="text-xs text-amber-200 wrap-anywhere">{sentence(n)}</p>)}
    </>
  )
}

// MoveOver moves a group over, stops that, or goes back. name is the app it
// stands beside.
export function MoveOver({ node, g, name = g.services[0].name }: { node: Node; g: OldGroup; name?: string }) {
  const [asking, setAsking] = useState<'' | 'move' | 'back'>('')
  const [stopping, setStopping] = useState(false)
  const there = node.beside!.title, m = g.move
  const at = { project: g.project, environment: g.environment, service: name }
  if (goesOn(m)) return m!.status === 'undoing' || m!.step === 'end' ? null : (
    <Button size="sm" busy={stopping} aria-label={`Stop moving ${name}`} title={`The one at ${there} starts again`} onClick={async () => {
      setStopping(true)
      try { await api.backOld(node.id, at) } catch (e) { toastError(e) } finally { setStopping(false) }
    }}>Stop</Button>
  )
  return (
    <>
      {g.here ? m?.status === 'done' && !node.beside!.off && !(node.beside!.ports && m.hosts.length > 0) && <Button size="sm" aria-label={`Go back: ${name}`} onClick={() => setAsking('back')}>Go back</Button>
        : <Button size="sm" variant="accent" disabled={!!g.why} title={g.why ? upper(g.why) : undefined} aria-label={`Move over: ${name}`} onClick={() => setAsking('move')}>Move over</Button>}
      {asking === 'move' && <MoveAsk node={node} g={g} name={name} onClose={() => setAsking('')} />}
      {asking === 'back' && (
        <Confirm title={`Go back to ${there}?`} confirm="Go back" danger={g.services.some((s) => s.data)}
          body={<div className="space-y-3">
            <p>{and(m!.services)}: what was stopped at {there} starts again{m!.hosts.length > 0 && <>, and then {and(m!.hosts)} {m!.hosts.length === 1 ? 'leads' : 'lead'} there</>}.{!!m!.jobs?.length && ' The cron jobs here are turned off.'}</p>
            {g.services.some((s) => s.data) && <p className="text-amber-200">It moved {ago(m!.finished_at)}. What people saved here since then stays here: the old one will not have it.</p>}
          </div>}
          onConfirm={async () => { await api.backOld(node.id, at) }} onClose={() => setAsking('')} />
      )}
    </>
  )
}

function MoveAsk({ node, g, name, onClose }: { node: Node; g: OldGroup; name: string; onClose: () => void }) {
  const [jobs, setJobs] = useState(true)
  const there = node.beside!.title
  const apps = g.services.filter((s) => !s.database).map((s) => s.name), databases = g.services.filter((s) => s.database).map((s) => s.name)
  const data = g.services.filter((s) => s.data), fresh = data.filter((s) => !s.copied_at).map((s) => s.name)
  const hosts = <Hosts all={g.hosts} />
  const what: ReactNode[] = data.length ? [
    ...(fresh.length ? [<>The data of {and(fresh)} is copied and tried here, while the old {apps.length === 1 ? 'one runs' : 'ones run'}.</>] : []),
    <>{and(apps)} {apps.length === 1 ? 'stops' : 'stop'} at {there}{databases.length > 0 && <>, but not {databases.length === 1 ? 'the database' : 'the databases'}</>}. {g.hosts.length > 0 && 'From here on visitors meet an error.'}</>,
    <>The data of {and(data.map((s) => s.name))} is copied once more, and replaces what is here.</>,
    g.hosts.length > 0 ? <>When {apps.length === 1 ? 'it runs' : 'all run'} here, {hosts} {g.hosts.length === 1 ? 'comes' : 'come'} here.</> : <>{apps.length === 1 ? 'It starts' : 'They start'} here.</>,
  ] : [
    ...(g.hosts.length ? [<>{hosts} {g.hosts.length === 1 ? 'comes' : 'come'} here.</>] : []),
    <>When {g.hosts.length === 1 ? 'it answers' : g.hosts.length ? 'they answer' : 'it runs'}, {and(apps)} {apps.length === 1 ? 'stops' : 'stop'} at {there}. Nobody has to wait.</>,
  ]
  return (
    <Confirm title={`Move ${name} over?`} confirm="Move over"
      body={<div className="space-y-3">
        {g.services.length > 1 && <p>{and(g.services.map((s) => s.name))} move together, because they use each other.</p>}
        <ol className="list-decimal space-y-1.5 pl-5">{what.map((w, i) => <li key={i}>{w}</li>)}</ol>
        <p>{data.length > 0 && g.hosts.length > 0 && 'Visitors wait as long as one copy and one start take, so choose a quiet moment. '}If anything fails, the old {apps.length === 1 ? 'one starts' : 'ones start'} again by {apps.length === 1 ? 'itself' : 'themselves'}. You can also go back later.</p>
        {g.warnings?.map((w) => <p key={w} className="text-amber-200">{w}</p>)}
        {g.jobs.length > 0 && <label className="flex cursor-pointer items-start gap-2 text-zinc-200"><input type="checkbox" className="mt-1" checked={jobs} onChange={(e) => setJobs(e.target.checked)} /><span>Then turn on {g.jobs.length === 1 ? 'its cron job' : `the ${g.jobs.length} cron jobs`} here<span className="block text-xs text-zinc-500">{and(g.jobs.map((j) => j.split('/')[1]))}. At {there} {g.jobs.length === 1 ? 'it' : 'they'} can do nothing once the app is stopped.</span></span></label>}
        <p className="text-xs text-zinc-500">Leave the old {apps.length === 1 ? 'one' : 'ones'} alone at {there} meanwhile. A push to a repository with Auto Deploy on there would start {apps.length === 1 ? 'it' : 'them'} again.</p>
      </div>}
      onConfirm={async () => { await api.moveOld(node.id, { project: g.project, environment: g.environment, service: name, jobs: jobs && g.jobs.length > 0 }) }} onClose={onClose} />
  )
}

function Hosts({ all }: { all: string[] }) {
  return <>{all.map((h, i) => <span key={h}>{i > 0 && (i === all.length - 1 ? ' and ' : ', ')}<span className="font-mono text-xs text-zinc-200 wrap-anywhere">{h}</span></span>)}</>
}

// Groups are all that can move over on a server, and what did.
export function Groups({ node, groups }: { node: Node; groups: OldGroup[] }) {
  const there = node.beside!.title
  // One goes after the other, which is plain to see while one does.
  const moving = groups.some((g) => goesOn(g.move))
  if (!groups.length) return null
  return (
    <ul className="divide-y divide-line rounded-xl border border-line">
      {groups.map((g) => {
        const on = goesOn(g.move), hosts = g.here ? g.move?.hosts ?? [] : g.hosts
        return (
          <li key={`${g.project} ${g.environment} ${g.services[0].name}`} className="space-y-1.5 px-3.5 py-2.5">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
              <span className="min-w-0 flex-1 basis-48 space-y-0.5">
                <span className="block text-sm">{g.services.map((s, i) => <span key={s.name}>{i > 0 && <span className="text-zinc-500">, </span>}<Link to={servicePath(g.project, g.environment, s.name)} className={`hover:underline ${s.database ? 'text-zinc-400' : 'font-medium text-zinc-100'}`}>{s.name}</Link></span>)}</span>
                <span className="block text-xs text-zinc-500">in {g.project}{g.environment !== 'production' && ` / ${g.environment}`}{hosts.length > 0 && <>, <Hosts all={hosts} /></>}</span>
              </span>
              {on ? <Doing m={g.move!} there={there} /> : <span className="flex items-center gap-1.5 text-xs text-zinc-400"><StatusDot tone={g.here ? 'ok' : 'idle'} />{g.here ? 'Runs here' : `Still at ${there}`}</span>}
              <MoveOver node={node} g={g} />
            </div>
            {!moving && !g.here && g.why && <p className="text-xs text-amber-200">{sentence(upper(g.why))}</p>}
            <Ended g={g} there={there} />
          </li>
        )
      })}
    </ul>
  )
}
