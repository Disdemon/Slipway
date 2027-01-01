import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, type Build, type BuildSummary, type Deploy, type GitConnection, type Service } from '../api'
import { gitPages, wellKnown, type GitPages } from '../githost'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link } from '../router'
import { BuildLog } from './BuildLog'
import { securityPath } from './Holes'
import { Button, CopyButton, ErrorNote, Icon, Pill, Status, Time, duration, shortCommit, type Tone } from '../ui'

// An entry is one change on its way out: a build and the deploy it made, a
// deploy that needed no build, or a build that never became one.
type Entry = { key: string; at: string; build?: Build; deploy?: Deploy }

export const buildKey = (n: number) => `b${n}`

function entriesOf(deploys: Deploy[], builds: Build[]): Entry[] {
  const byDeploy = new Map(builds.filter((b) => b.deploy).map((b) => [b.deploy!, b]))
  const out: Entry[] = deploys.map((d) => {
    const build = byDeploy.get(d.number)
    return { key: build ? buildKey(build.number) : `d${d.number}`, at: d.created_at, deploy: d, build }
  })
  const seen = new Set(out.map((e) => e.build?.number))
  // A build older than every deploy still listed made one that is not.
  const oldest = deploys.at(-1)?.created_at ?? ''
  for (const b of builds) if (!seen.has(b.number) && (!b.deploy || b.created_at > oldest)) out.push({ key: buildKey(b.number), at: b.created_at, build: b })
  return out.sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
}

// refusedImage splits the message of an image its registry kept into what to
// do, what Docker said, and the registry.
function refusedImage(message?: string): { what: string; detail?: string; host?: string } | undefined {
  if (!message?.includes('Settings → Registries')) return undefined
  const m = message.match(/^(?:image \S+: )?((\S+) refused this image.*?) \((.*)\)$/s)
  return m ? { what: `${m[1]}.`, host: m[2], detail: m[3] } : { what: message }
}

const heldByCI = (b: BuildSummary) => b.status === 'waiting' || b.status === 'ci_failed'
const working = (b?: Build) => b?.status === 'running' || b?.status === 'queued'

// openBuild is the entry that opens by itself: a newest build that runs,
// waits or failed.
export function openBuild(builds: Build[]): string | null {
  const b = builds[0]
  return b && (working(b) || heldByCI(b) || b.status === 'failed') ? buildKey(b.number) : null
}

export const buildState: Record<NonNullable<Build['status']>, [Tone, string]> = {
  waiting: ['busy', 'Waiting for CI'], queued: ['busy', 'Queued'], running: ['busy', 'Building'], succeeded: ['ok', 'Built'],
  failed: ['bad', 'Build failed'], canceled: ['idle', 'Canceled'], ci_failed: ['warn', 'CI failed'],
}

function stateOf({ deploy: d, build: b }: Entry, current: number, s: Service, broken?: boolean): [Tone, string] {
  if (!d) return buildState[b?.status ?? 'queued']
  if (d.status === 'pending' && s.waits?.length) return ['busy', 'Waiting']
  if (d.status === 'pending' && d.scan === 'waiting') return ['busy', 'Scanning']
  if (d.scan === 'stopped' && d.status === 'failed') return ['bad', 'Stopped']
  if (d.spec.once && d.status === 'succeeded') return [d.number === current ? 'ok' : 'idle', 'Finished']
  if (d.spec.once && d.status === 'pending') return ['busy', 'Running']
  if (d.status === 'succeeded') return d.number === current ? [broken ? 'bad' : 'ok', 'Active'] : ['idle', 'Deployed']
  return ({ pending: ['busy', 'Deploying'], failed: ['bad', 'Failed'], superseded: ['idle', 'Replaced'] } as Record<string, [Tone, string]>)[d.status]
}

export const capital = (t: string) => t.charAt(0).toUpperCase() + t.slice(1)

// titleOf says what changed, in the words of whoever changed it if there are any.
function titleOf({ deploy: d, build: b }: Entry): string {
  // What the scan stopped never ran, so nothing was undone.
  if (d?.rollback_of && d.automatic && d.message?.includes('stopped by the image scan')) return `Kept #${d.rollback_of} running`
  if (d?.rollback_of) return `${d.automatic ? 'Automatic rollback' : 'Rollback'} to #${d.rollback_of}`
  if (b) return b.title || (b.commit ? `Commit ${shortCommit(b.commit)}` : `Build #${b.number}`)
  const changes = d?.changes ?? []
  if (changes.length === 1 && changes[0] === 'created') return 'First deploy'
  return changes.length ? capital(changes.join('; ')) : 'Redeploy'
}

type ListProps = {
  service: Service
  deploys: Deploy[]
  builds: Build[]
  open: string | null
  onOpen: (key: string | null) => void
  onRollback?: (d: Deploy) => void
  onDiagnose?: (d: Deploy) => void
  onCancel?: (b: Build) => void
  // broken says that what runs now does not work.
  broken?: boolean
  // few shows that many older ones and no more, on the overview.
  few?: number
}

// Deployments is what runs now, and what came before it.
export function Deployments({ service: s, deploys, builds, open, onOpen, onRollback, onDiagnose, onCancel, broken, few }: ListProps) {
  const [all, setAll] = useState(false)
  const entries = useMemo(() => entriesOf(deploys, builds), [deploys, builds])
  const current = s.deploy.number
  const active = entries.find((e) => e.deploy?.number === current)
  const newer = active ? entries.slice(0, entries.indexOf(active)) : []
  const older = active ? entries.slice(entries.indexOf(active) + 1) : entries
  // The version to go back to: the newest that worked before this one.
  const before = older.find((e) => e.deploy?.status === 'succeeded')
  // A git host of your own is known by its connection.
  const own = builds.some((b) => b.source.repository && !wellKnown(b.source.repository))
  const connections = useResource(['git-connections', own], () => (own ? api.gitConnections() : Promise.resolve([]))).data
  const row = (e: Entry) => (
    <Row key={e.key} e={e} last={entries.slice(entries.indexOf(e) + 1).find((x) => x.deploy?.status === 'succeeded' && x.build?.commit)} connections={connections} service={s} current={current} broken={broken} before={e === before} open={open === e.key} onToggle={() => onOpen(open === e.key ? null : e.key)}
      onRollback={onRollback} onDiagnose={onDiagnose} onCancel={onCancel} />
  )
  if (entries.length === 0) {
    return <div className="rounded-xl border border-dashed border-line-strong px-4 py-10 text-center text-sm text-zinc-400">Nothing deployed yet.</div>
  }
  if (few !== undefined) return <ul className="space-y-2">{newer.map(row)}{active && row(active)}{older.slice(0, few).map(row)}</ul>
  return (
    <div className="space-y-6">
      {(newer.length > 0 || active) && <ul className="space-y-2">{newer.map(row)}{active && row(active)}</ul>}
      {older.length > 0 && (
        <section>
          {active && <h3 className="mb-2.5 text-sm font-medium text-zinc-400">History</h3>}
          <ul className="space-y-2">{(all ? older : older.slice(0, 10)).map(row)}</ul>
          {!all && older.length > 10 && <Button variant="ghost" className="mt-2 w-full" onClick={() => setAll(true)}>Show {older.length - 10} older</Button>}
        </section>
      )}
    </div>
  )
}

function Row({ e, last, connections, service: s, current, broken, before, open, onToggle, onRollback, onDiagnose, onCancel }: {
  e: Entry
  // last is the one that was deployed before it from a commit.
  last?: Entry
  connections?: GitConnection[]
  service: Service
  current: number
  broken?: boolean
  before?: boolean
  open: boolean
  onToggle: () => void
  onRollback?: (d: Deploy) => void
  onDiagnose?: (d: Deploy) => void
  onCancel?: (b: Build) => void
}) {
  const { deploy: d, build: b } = e
  const [tone, state] = stateOf(e, current, s, broken)
  const active = d?.number === current && d.status === 'succeeded'
  const failure = d?.status === 'failed' ? d.message : b?.status === 'failed' && !d ? b.message : undefined
  const refused = refusedImage(failure)
  const admin = useCan('admin')
  const pages = useMemo(() => b && gitPages(b.source.repository, connections), [b, connections])
  const took = duration(b?.started_at ?? d?.created_at, d ? d.finished_at : b?.finished_at)
  return (
    <li className={`group/row rounded-xl border transition-colors ${active && broken ? 'border-rose-500/40 bg-rose-500/[0.06]' : active ? 'border-emerald-500/35 bg-emerald-500/[0.06]' : tone === 'busy' ? 'border-sky-500/35 bg-sky-500/[0.05]' : 'border-line bg-raised/40 hover:border-line-strong'}`}>
      <div className="relative flex items-center gap-3 px-4 py-3">
        <button type="button" onClick={onToggle} aria-expanded={open} aria-label={`${open ? 'Hide' : 'Show'} details of ${d ? `deploy #${d.number}` : `build #${b?.number}`}`}
          className="absolute inset-0 rounded-xl focus-visible:outline-2 focus-visible:outline-accent" />
        <div className="min-w-0 flex-1">
          <div className="flex items-start gap-2.5">
            <Pill tone={tone}>{state}</Pill>
            <span className="line-clamp-2 min-w-0 break-words text-sm font-medium leading-5 text-zinc-100 sm:line-clamp-1">{titleOf(e)}</span>
          </div>
          <div className="mt-1.5 flex flex-wrap items-center gap-x-2 text-xs text-zinc-500">
            <span className="tabular-nums">{d ? `#${d.number}` : `Build #${b?.number}`}</span>
            {b?.commit && <><span aria-hidden>·</span>{pages
              ? <a href={pages.commit(b.commit)} target="_blank" rel="noreferrer" title="See the commit" className="relative -my-1 py-1 font-mono hover:text-accent-strong hover:underline max-sm:pointer-events-none">{shortCommit(b.commit)}</a>
              : <span className="font-mono">{shortCommit(b.commit)}</span>}</>}
            <span aria-hidden>·</span><Time iso={e.at} />
            {took !== '–' && <span className="max-sm:hidden"><span aria-hidden className="mr-2">·</span>took {took}</span>}
          </div>
          {failure && !refused && <p className="mt-1.5 line-clamp-2 text-xs text-rose-300">{d?.scan === 'stopped' ? `${capital(failure)}.` : failure}</p>}
          {d?.status === 'pending' && d.scan === 'waiting' && <p className="mt-1.5 text-xs text-zinc-400">Looking for known holes in its image before it goes live.</p>}
          {b?.message && !d && (b.status === 'queued' || b.status === 'canceled') && <p className="mt-1.5 line-clamp-2 text-xs text-zinc-400">{capital(b.message)}</p>}
          {refused && (
            <div className="mt-1.5 space-y-1.5 text-xs [overflow-wrap:anywhere]">
              <p className="text-rose-300">{refused.what}</p>
              {refused.detail && <p className="text-zinc-500">{refused.detail}</p>}
              {admin && (
                <Link to={`/settings${refused.host ? `?registry=${encodeURIComponent(refused.host)}` : ''}#registries`}
                  className="relative inline-flex h-7 items-center gap-1.5 rounded-lg border border-line-strong bg-raised px-2.5 font-medium text-zinc-100 hover:bg-hover">
                  <Icon name="lock" className="size-3.5" />{refused.host ? `Sign in to ${refused.host}` : 'Sign in to a registry'}
                </Link>
              )}
            </div>
          )}
          {d?.rollback_of && d.message && d.status !== 'failed' && <p className="mt-1.5 line-clamp-2 text-xs text-zinc-400">{capital(d.message)}</p>}
          {d?.spec.pre_deploy && (d.pre_deploy_status === 'failed' || (d.status === 'pending' && d.scan !== 'waiting')) && (
            <p className={`mt-1.5 text-xs ${d.pre_deploy_status === 'failed' ? 'text-rose-300' : 'text-zinc-400'}`}>
              Pre-deploy command {d.pre_deploy_status ?? 'not finished yet'}
            </p>
          )}
        </div>
        <div className="relative flex shrink-0 items-center gap-1">
          {d?.scan === 'stopped' && d.status === 'failed' && (
            <Link to={securityPath(s, d.number)} className="inline-flex h-7 items-center gap-1.5 rounded-lg border border-line-strong bg-raised px-2.5 text-xs font-medium text-zinc-100 hover:bg-hover"><Icon name="shield" className="size-3.5" />See holes</Link>
          )}
          {onCancel && b && !d && (working(b) || b.status === 'waiting') && (
            <Button variant="ghost" size="sm" onClick={() => onCancel(b)} title={`End build #${b.number} and deploy nothing`}><Icon name="x" className="size-3.5" /> <span className="max-sm:sr-only">Cancel build</span></Button>
          )}
          {onDiagnose && d?.status === 'failed' && d.scan !== 'stopped' && (
            <Button variant="ghost" size="sm" onClick={() => onDiagnose(d)} title={`Ask the AI why deploy #${d.number} failed`}><Icon name="sparkle" className="size-3.5" /> <span className="max-sm:sr-only">Diagnose</span></Button>
          )}
          {onRollback && d?.status === 'succeeded' && !active && !s.spec.once && (
            <Button variant={before && broken ? 'secondary' : 'ghost'} size="sm" onClick={() => onRollback(d)} title={`Run the version of #${d.number} again`}
              className={before ? '' : 'opacity-0 transition-opacity focus-visible:opacity-100 group-hover/row:opacity-100 pointer-coarse:opacity-100'}><Icon name="undo" className="size-3.5" /> <span className="max-sm:sr-only">Roll back</span></Button>
          )}
        </div>
        <Icon name="chevron" className={`size-4 text-zinc-500 transition-transform ${open ? 'rotate-180' : ''}`} />
      </div>
      {open && <Details e={e} last={last} pages={pages} service={s} />}
    </li>
  )
}

const starters: Record<string, string> = { change: 'a change of its settings', push: 'a push', manual: 'hand', preview: 'a pull request', link: 'its deploy link' }

function Details({ e, last, pages, service: s }: { e: Entry; last?: Entry; pages?: GitPages; service: Service }) {
  const { deploy: d, build: b } = e
  const line = (k: string, v: ReactNode) => (
    <div className="grid grid-cols-[6rem_1fr] gap-3"><dt className="text-zinc-500">{k}</dt><dd className="min-w-0 break-words text-zinc-300">{v}</dd></div>
  )
  return (
    <div className="border-t border-line">
      <dl className="space-y-1.5 px-4 py-3 text-xs">
        {b && d && line('Build', `#${b.number}`)}
        {b?.commit && pages && line('Commit', (
          <span className="inline-flex flex-wrap gap-x-4 gap-y-1">
            <Out to={pages.commit(b.commit)}><span className="font-mono">{shortCommit(b.commit)}</span></Out>
            {last?.build?.commit && last.build.commit !== b.commit && last.build.source.repository === b.source.repository
              && <Out to={pages.compare(last.build.commit, b.commit)}>What changed since #{last.deploy?.number}</Out>}
          </span>
        ))}
        {b?.trigger && line('Started by', starters[b.trigger] ?? b.trigger)}
        {d && line('Image', <span className="break-all font-mono">{d.spec.image}{d.spec.digest && <span className="text-zinc-500"> {d.spec.digest.replace('sha256:', '').slice(0, 12)}</span>}</span>)}
        {!!d?.changes?.length && line('Changed', d.changes.join('; '))}
        {b && heldByCI(b) && line('CI', (
          <span>
            {b.message || 'Waiting for the git host to report the checks of this commit.'}{' '}
            {b.status === 'waiting' ? 'It is built once every check passes.' : 'It was not built. The service keeps running what it ran before.'} <RunLink url={b.ci_url} />
          </span>
        ))}
        {d?.scan && d.scan !== 'waiting' && line('Image scan', d.scan === 'skipped' ? 'It could not run, so the deployment went ahead.' : <Link to={securityPath(s, d.number)} className="text-accent-strong underline underline-offset-2">{d.scan === 'passed' ? 'Nothing that stops it' : 'Stopped it'}</Link>)}
        {d?.spec.pre_deploy && <PreDeployResult d={d} service={s} />}
      </dl>
      {d?.has_output && <FailedOutput d={d} service={s} />}
      {b && !heldByCI(b) && <BuildLog project={s.project} env={s.environment} name={s.name} number={b.number} />}
    </div>
  )
}

// Out is a link to the git host.
const Out = ({ to, children }: { to: string; children: ReactNode }) => (
  <a href={to} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-accent-strong hover:underline">{children}<Icon name="external" className="size-3" /></a>
)

// RunLink opens the check that holds or failed a commit on the git host.
const RunLink = ({ url }: { url?: string }) => (url && /^https?:\/\//.test(url) ? <Out to={url}>View run</Out> : null)

// PreDeployResult shows how a deploy's pre-deploy command went, and what it
// printed.
function PreDeployResult({ d, service: s }: { d: Deploy; service: Service }) {
  const status = d.pre_deploy_status ?? (d.status === 'pending' && !d.automatic ? 'running' : undefined)
  const log = useResource(
    ['pre-deploy-log', s.project, s.environment, s.name, d.number, status ?? ''],
    () => (status && status !== 'running' ? api.preDeployLog(s.project, s.environment, s.name, d.number) : Promise.resolve(undefined)))
  if (!status) return null
  return (
    <div className="space-y-1.5 pt-1.5">
      <Status tone={status === 'failed' ? 'bad' : status === 'running' ? 'busy' : 'ok'}>Pre-deploy command {status === 'running' ? 'not finished yet' : status}</Status>
      {log.error && <ErrorNote>{log.error}</ErrorNote>}
      {status !== 'running' && !log.error && (
        <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-line bg-sunken p-2.5 font-mono text-zinc-300">
          {log.data ? log.data.output || 'It printed nothing.' : 'Loading…'}
        </pre>
      )}
    </div>
  )
}

// FailedOutput is the end of what the container of a failed deploy wrote: most
// often the reason. The container itself is gone.
function FailedOutput({ d, service: s }: { d: Deploy; service: Service }) {
  const { data, error } = useResource(['deploy-output', s.project, s.environment, s.name, d.number], () => api.deployOutput(s.project, s.environment, s.name, d.number))
  const end = useRef<HTMLPreElement>(null)
  useEffect(() => { if (end.current) end.current.scrollTop = end.current.scrollHeight }, [data])
  return (
    <section aria-label="Container output" className="space-y-1.5 border-t border-line px-4 py-3">
      <div className="flex items-center justify-between gap-3">
        <h4 className="text-xs font-medium text-zinc-300">What the app wrote before it failed</h4>
        {data && <CopyButton text={data.output} />}
      </div>
      {error ? <ErrorNote>{error}</ErrorNote> : (
        <pre ref={end} tabIndex={0} className="max-h-72 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-line bg-sunken p-2.5 font-mono text-xs text-zinc-300">{data ? data.output : 'Loading…'}</pre>
      )}
    </section>
  )
}
