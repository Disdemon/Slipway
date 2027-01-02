import { useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { api, can, type Engine, type DataCopy, type MoveInItem, type MoveInProject, type MoveInResult, type MoveInSurvey, type Service } from '../api'
import { healthOf, plural, useCluster } from '../cluster'
import { queries, useResource } from '../live'
import { ServiceTile } from '../logos'
import { useMe } from '../me'
import { Link, navigate, projectPath, servicePath } from '../router'
import { Button, Card, ErrorNote, Field, Icon, Input, Page, Pill, Status } from '../ui'
import { besideOf, CopyOld, Lead, useShared } from './Beside'
import { CopyDialog, CopyState, useCopy } from './CopyData'

// Moving in from a Dokploy or Coolify server, or from Railway: read it, choose,
// recreate, then switch. The server may be this one: then its data is copied
// and its domains are switched with a click. See docs/adr/0104-moving-in.md,
// docs/adr/0114-moving-in-from-railway.md and
// docs/adr/0120-beside-another-platform.md.

type Platform = 'dokploy' | 'coolify' | 'railway'
// A platform without an address is one place for everybody, not a server.
const platforms: { id: Platform; title: string; address?: string; key: ReactNode }[] = [
  { id: 'dokploy', title: 'Dokploy', address: 'https://dokploy.example.com',
    key: <>Make one in Dokploy’s settings, as an owner or admin and with <b className="font-medium text-zinc-200">Full access</b>. With less, it hides the passwords.</> },
  { id: 'coolify', title: 'Coolify', address: 'https://coolify.example.com',
    key: <>In Coolify, turn on <b className="font-medium text-zinc-200">API access</b> in the settings, then make an API token that may <Mono>read</Mono> and <Mono>read:sensitive</Mono>. A token reads one team.</> },
  { id: 'railway', title: 'Railway',
    key: <>Make one on <a href="https://railway.com/account/tokens" target="_blank" rel="noreferrer" className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">the Tokens page</a> of your Railway account. Choose <b className="font-medium text-zinc-200">No workspace</b> there, so that DokForge sees all your projects. A project token is not enough.</> },
]
// hosted says whether what was read is a service rather than a server.
const hosted = (platform: string) => !platforms.find((p) => p.id === platform)?.address
function Mono({ children }: { children: ReactNode }) {
  return <code className="font-mono text-zinc-200">{children}</code>
}

type Work = { survey: MoveInSurvey; off: string[]; into: Record<string, string>; free: boolean; results: Record<string, MoveInResult>; started: boolean }
// Old is the server that was read.
type Old = Pick<MoveInSurvey, 'platform' | 'host' | 'node'>
const titleOf = (old: Old) => platforms.find((p) => p.id === old.platform)?.title ?? old.platform

// What was read, and what became of it, stays until another server is read: a
// move takes days. There is nothing secret in it.
export const MOVE_KEY = 'dokforge.movein'
function kept(): Work | null {
  try {
    const w: unknown = JSON.parse(localStorage.getItem(MOVE_KEY) ?? 'null')
    return w && typeof w === 'object' && 'survey' in w && 'results' in w ? w as Work : null
  } catch { return null }
}
function keep(w: Work | null) {
  try {
    if (w) localStorage.setItem(MOVE_KEY, JSON.stringify(w))
    else localStorage.removeItem(MOVE_KEY)
  } catch { /* it is read again after a reload */ }
}

// refOf is an item in all of the survey: two environments never share one,
// but nothing says so.
const refOf = (project: string, env: string, item: string) => `${project} ${env} ${item}`
const nameRe = /^[a-z]([a-z0-9-]{0,28}[a-z0-9])?$/

// lookOf draws the logo the item will have here.
function lookOf(it: MoveInItem): Service {
  const git = /, [^,]+$/.test(it.what) && it.kind === 'app' ? { repository: `https://${it.what.replace(/, [^,]+$/, '')}` } : undefined
  return { git, ...(it.kind === 'bucket' && { database: { engine: 'garage' } }), spec: { name: it.service, image: git || it.kind === 'compose' ? '' : it.engine ? `${it.engine}:1` : it.what } } as unknown as Service
}

export function MoveInPage() {
  const me = useMe()
  const [work, setWork] = useState<Work | null>(kept)
  useEffect(() => keep(work), [work])
  const start = (survey: MoveInSurvey) => setWork({
    survey, free: true, results: {}, started: false,
    into: Object.fromEntries(survey.projects.map((p) => [p.id, p.here])),
    off: survey.projects.flatMap((p) => p.environments.flatMap((e) => e.items.filter((i) => i.problem || i.stopped).map((i) => refOf(p.id, e.id, i.id)))),
  })
  if (me && !can(me, 'admin')) return <div className="p-10 text-zinc-400">Only Admins can move apps in from somewhere else.</div>
  const title = work && platforms.find((p) => p.id === work.survey.platform)?.title
  return (
    <Page title={work ? `Move in from ${title}` : 'Move in'}
      about={`DokForge reads ${work && hosted(work.survey.platform) ? `your projects at ${title}` : 'what you use now'} and recreates the projects, apps, variables and domains here. It only reads: nothing changes there, and everything keeps running until you switch.`}
      actions={work && <Button onClick={() => setWork(null)}><Icon name="refresh" /> Read again, or somewhere else</Button>}>
      {work ? <Chooser work={work} setWork={setWork} /> : <Connect onRead={start} />}
    </Page>
  )
}

function Connect({ onRead }: { onRead: (s: MoveInSurvey) => void }) {
  const shared = useShared()
  const [picked, setPicked] = useState<{ platform: Platform; node: string }>()
  const on = (p: string) => shared.find((n) => n.beside!.platform === p)?.id ?? ''
  const { platform, node } = picked ?? (shared.length ? { platform: shared[0].beside!.platform as Platform, node: shared[0].id } : { platform: 'dokploy' as Platform, node: '' })
  const these = shared.filter((n) => n.beside!.platform === platform)
  const same = these.find((n) => n.id === node)
  const [address, setAddress] = useState('')
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const cur = platforms.find((p) => p.id === platform)!
  // DokForge finds the one on the dashboard's own server by itself.
  const asks = !!cur.address && !same?.system?.control_plane
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onRead(await api.readMoveIn({ platform, address: asks ? address.trim() : '', key: key.trim(), ...(same && { node: same.id }) }))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <div className="grid items-start gap-6 xl:grid-cols-[minmax(0,40rem)_minmax(0,30rem)]">
      <Card title="What you use now">
        <form onSubmit={submit} className="space-y-5 p-5">
          <fieldset>
            <legend className="mb-1.5 text-xs font-medium text-zinc-400">Where your apps run</legend>
            <div className="grid gap-2 sm:grid-cols-3">
              {platforms.map((p) => (
                <label key={p.id} className={`flex cursor-pointer items-center gap-2.5 rounded-xl border px-3.5 py-3 text-sm font-medium transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-accent ${p.id === platform ? 'border-accent bg-accent/8 text-zinc-100' : 'border-line-strong text-zinc-300 hover:bg-hover'}`}>
                  <input type="radio" name="platform" value={p.id} checked={p.id === platform} onChange={() => { setPicked({ platform: p.id, node: on(p.id) }); setError('') }} className="sr-only" />
                  <span className={`grid size-4 shrink-0 place-items-center rounded-full border ${p.id === platform ? 'border-accent' : 'border-zinc-600'}`}>{p.id === platform && <span className="size-2 rounded-full bg-accent" />}</span>
                  {p.title}
                </label>
              ))}
            </div>
          </fieldset>
          {these.length > 0 && (
            <Field label={`Which ${cur.title}`} hint={same ? 'It shares this server with DokForge, so data and files are copied right here, and each domain is switched with a click.' : undefined}>
              <select value={node} onChange={(e) => { setPicked({ platform, node: e.target.value }); setError('') }} className="h-9 w-full rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-200 focus:border-accent focus:outline-none">
                {these.map((n) => <option key={n.id} value={n.id}>The one on {n.hostname}, beside DokForge</option>)}
                <option value="">One on another server</option>
              </select>
            </Field>
          )}
          {asks && <Field label="Its address" hint={`Where you open ${cur.title} in the browser. An IP address with a port works too.`}>
            <Input mono value={address} onChange={(e) => setAddress(e.target.value)} placeholder={cur.address} autoComplete="off" required />
          </Field>}
          <Field label={cur.address ? 'An API key' : 'A token'} hint={cur.key}>
            <Input mono type="password" value={key} onChange={(e) => setKey(e.target.value)} autoComplete="off" required />
          </Field>
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span className="flex items-center gap-1.5 text-xs text-zinc-500"><Icon name="lock" className="size-3.5" />The {cur.address ? 'key' : 'token'} is used once and not kept.</span>
            <Button variant="accent" type="submit" busy={busy} disabled={asks && !address.trim() || !key.trim()}>{busy ? 'Reading…' : cur.address ? 'Read the server' : 'Read my projects'}</Button>
          </div>
        </form>
      </Card>
      <Card title="How it goes">
        <ol className="space-y-4 p-5 text-sm">
          {([
            ['You see what is there', 'And, for each app, what would be different here.'],
            ['You choose what comes along', same ? 'DokForge recreates it beside the old one, with its variables and domains.' : 'DokForge recreates it with its variables and domains, and starts it. The databases start empty.'],
            ...(same ? [
              ['You copy the data and try it', `One press copies a database or an app’s files. Visitors still reach ${cur.title}.`],
              ['You switch, one app at a time', 'It takes a few seconds, with no change to your DNS, and you can switch back.'],
              ['DokForge lets visitors in itself', `Once everything has moved. ${cur.title}’s proxy, which does it until then, stops.`],
            ] as const : [
            ['You try it here', cur.address ? 'At a temporary address, while visitors still reach the old server.' : `At a temporary address, while visitors still reach ${cur.title}.`],
            ['You bring the data over, then switch', 'Stop the old apps, copy the databases once more, bring over any files yourself, and point your domains here, one at a time if you like.'],
            ] as const),
          ] as const).map(([t, text], i) => (
            <li key={t} className="flex gap-3">
              <span className="grid size-6 shrink-0 place-items-center rounded-full bg-raised text-xs font-semibold text-zinc-300 ring-1 ring-line-strong">{i + 1}</span>
              <span><span className="block font-medium">{t}</span><span className="text-zinc-400">{text}</span></span>
            </li>
          ))}
        </ol>
      </Card>
    </div>
  )
}

function Chooser({ work, setWork }: { work: Work; setWork: (f: (w: Work | null) => Work | null) => void }) {
  const { survey, results } = work
  const leads = useLeads(results, survey.node)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const change = (c: Partial<Work>) => setWork((w) => w && { ...w, ...c })
  const off = useMemo(() => new Set(work.off), [work.off])
  const all = survey.projects.flatMap((p) => p.environments.flatMap((e) => e.items.map((it) => ({ p, e, it, ref: refOf(p.id, e.id, it.id) }))))
  const settled = (ref: string) => !!results[ref] && results[ref].status !== 'failed'
  const wanted = all.filter((x) => !off.has(x.ref) && !settled(x.ref))
  const badName = survey.projects.find((p) => wanted.some((x) => x.p === p) && !nameRe.test(work.into[p.id]))
  const toggle = (refs: string[], on: boolean) => change({ off: on ? work.off.filter((r) => !refs.includes(r)) : [...new Set([...work.off, ...refs])] })
  const stuck = all.filter((x) => x.it.problem).length

  const make = async () => {
    setError('')
    change({ started: true })
    for (const p of survey.projects) {
      for (const e of p.environments) {
        const mine = wanted.filter((x) => x.p === p && x.e === e)
        if (!mine.length) continue
        setBusy(refOf(p.id, e.id, ''))
        try {
          const made = await api.makeMoveIn(survey.id, { project: p.id, environment: e.id, into: work.into[p.id], items: mine.map((x) => x.it.id), free_addresses: work.free })
          setWork((w) => w && { ...w, results: { ...w.results, ...Object.fromEntries(made.map((r) => [refOf(p.id, e.id, r.id), r])) } })
          void queries.invalidateQueries()
        } catch (err) {
          setError(`${p.name}: ${err instanceof Error ? err.message : String(err)}`)
          setBusy('')
          return
        }
      }
    }
    setBusy('')
  }
  if (!all.length) return <Card className="p-8 text-center text-sm text-zinc-400">There are no apps or databases there that this {hosted(survey.platform) ? 'token' : 'key'} can see.</Card>
  const done = Object.values(results)
  const failed = done.filter((r) => r.status === 'failed').length
  const finished = !busy && done.length > failed
  return (
    <>
      {finished && <Next old={survey} leads={leads} made={all.filter((x) => settled(x.ref)).map((x) => ({ it: x.it, env: x.e.name, r: results[x.ref] }))} left={all.filter((x) => !settled(x.ref)).map((x) => ({ it: x.it, env: x.e.name }))} />}
      {(!finished || wanted.length > 0 || failed > 0) && <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 rounded-2xl border border-line bg-panel px-5 py-3.5">
        <div className="min-w-0 flex-1 basis-80 text-sm">
          <div className="font-medium">
            {and(counted(all.map((x) => x.it)))} in {plural(survey.projects.length, 'project')}
          </div>
          <label className="mt-1 flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
            <input type="checkbox" checked={work.free} disabled={!!busy} onChange={(e) => change({ free: e.target.checked })} />
            Also give each app that visitors reach a temporary address, to try it at
          </label>
          <p className="mt-2 max-w-3xl text-xs text-zinc-400">Everything chosen is built and started right away, with the variables it has now. Leave out what must not run in two places, such as an app that sends mail by itself. {survey.node ? <>Both run on this server for a while, so it needs memory and disk for both. Your domains stay at {titleOf(survey)} until you switch them. You copy data and files afterwards. Backups, history and members stay behind.</> : <>Your domains stay {hosted(survey.platform) ? 'there' : 'on the old server'} until you change them. Files, backups, history and members stay behind.</>}</p>
        </div>
        <div className="flex items-center gap-3 max-sm:w-full max-sm:justify-between">
          {badName ? <span className="text-xs text-rose-300">Give {badName.name} a name: lowercase letters, digits and dashes.</span> : <span className="text-xs text-zinc-500">{wanted.length ? `${wanted.length} of ${all.length} chosen${stuck ? `, ${stuck} cannot come along` : ''}` : done.length ? 'All made' : 'Nothing chosen'}</span>}
          <Button variant="accent" busy={!!busy} disabled={!wanted.length || !!badName} onClick={() => void make()}>
            {busy ? 'Recreating…' : failed && work.started ? 'Try the rest again' : 'Recreate here'}
          </Button>
        </div>
      </div>}
      {error && <ErrorNote>{error}</ErrorNote>}
      {!!survey.notes?.length && <ul className="space-y-0.5 rounded-2xl border border-line bg-panel px-5 py-3 text-xs text-zinc-400">{survey.notes.map((n) => <Note key={n}>{n}</Note>)}</ul>}
      {survey.projects.map((p) => p.environments.some((e) => e.items.length > 0) && (
        <ProjectPart key={p.id} p={p} old={survey} into={work.into[p.id]} locked={!!busy || all.some((x) => x.p === p && settled(x.ref))}
          onInto={(v) => change({ into: { ...work.into, [p.id]: v } })} off={off} onToggle={toggle} busy={busy} results={results} leads={leads} />
      ))}
    </>
  )
}

function ProjectPart({ p, old, into, locked, onInto, off, onToggle, busy, results, leads }: {
  p: MoveInProject
  old: Old
  into: string
  locked: boolean
  onInto: (v: string) => void
  off: Set<string>
  onToggle: (refs: string[], on: boolean) => void
  busy: string
  results: Record<string, MoveInResult>
  leads: Leads
}) {
  const free = p.environments.flatMap((e) => e.items.filter((i) => !i.problem).map((i) => refOf(p.id, e.id, i.id))).filter((r) => !results[r] || results[r].status === 'failed')
  const on = free.filter((r) => !off.has(r)).length
  return (
    <section aria-label={p.name} className="overflow-hidden rounded-2xl border border-line bg-panel">
      <header className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-line px-5 py-3">
        {free.length > 0 && <input type="checkbox" aria-label={`Everything in ${p.name}`} checked={on === free.length} disabled={!!busy}
          ref={(el) => { if (el) el.indeterminate = on > 0 && on < free.length }} onChange={(e) => onToggle(free, e.target.checked)} />}
        <h2 className="min-w-0 truncate text-sm font-semibold">{p.name}</h2>
        <span className="ml-auto flex items-center gap-2 text-xs text-zinc-500">
          {locked ? <>Project here: <Link to={projectPath(into)} className="font-mono text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{into}</Link></> : (
            <label className="flex items-center gap-2">goes into the project <Input mono className="w-44" aria-label={`Project for ${p.name}`} value={into} maxLength={30} aria-invalid={!nameRe.test(into)} onChange={(e) => onInto(e.target.value.toLowerCase())} /></label>
          )}
        </span>
      </header>
      {p.environments.map((e) => e.items.length > 0 && (
        <div key={e.id} className="border-b border-line last:border-0">
          {(p.environments.length > 1 || e.here !== 'production') && <div className="bg-sunken/50 px-5 py-1.5 text-xs text-zinc-500">{e.name}{e.here !== e.name.toLowerCase() && <>, {e.here} here</>}</div>}
          <ul className="divide-y divide-line">
            {e.items.map((it) => {
              const ref = refOf(p.id, e.id, it.id)
              return <ItemRow key={it.id} it={it} old={old} place={`${p.name}, ${e.name}`} leads={leads} on={!off.has(ref)} waiting={busy === refOf(p.id, e.id, '') && !off.has(ref)} busy={!!busy} result={results[ref]} onToggle={(v) => onToggle([ref], v)} />
            })}
          </ul>
        </div>
      ))}
    </section>
  )
}

const and = (all: string[]) => all.length < 2 ? all.join('') : `${all.slice(0, -1).join(', ')} and ${all.at(-1)}`
const counted = (all: MoveInItem[]) => ([['app', 'app'], ['database', 'database'], ['compose', 'Compose file'], ['bucket', 'storage bucket']] as const)
  .map(([kind, word]) => [all.filter((x) => x.kind === kind).length, word] as const).filter(([n]) => n > 0).map(([n, word]) => plural(n, word))
const sentence = (s: string) => { const t = s[0].toUpperCase() + s.slice(1); return /[.!?)]$/.test(t) ? t : `${t}.` }

// Leads is where each domain leads now, and the address of its server here.
type Leads = Record<string, { here: boolean; address?: string }>

function useLeads(results: Record<string, MoveInResult>, node?: string): Leads {
  const nodes = useCluster().data?.nodes
  const [tick, setTick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => { if (!document.hidden) setTick((n) => n + 1) }, 60_000)
    return () => window.clearInterval(t)
  }, [])
  const asked = node ? [] : [...new Set(Object.values(results).flatMap((r) => Object.values(r.domains ?? {}).map((service) => JSON.stringify([r.project, r.environment, service]))))].sort()
  const res = useResource(['move-in-dns', asked], async () => {
    const all = await Promise.all(asked.map((a) => { const [project, env, service] = JSON.parse(a) as string[]; return api.moveDNS(project, env, service).catch(() => undefined) }))
    return Object.fromEntries(all.flatMap((d) => d?.hosts.map((h) => [h.host, { here: h.points === 'new', address: d.address }]) ?? []))
  }, { again: tick })
  // On a shared server the address stays: its proxy decides.
  const beside = nodes?.find((n) => n.id === node)?.beside
  if (beside) return Object.fromEntries(Object.values(results).flatMap((r) => Object.keys(r.domains ?? {})).map((h) => [h, { here: beside.ports || !!beside.domains.find((d) => d.host === h)?.here }]))
  return res.data ?? {}
}

function ItemRow({ it, old: from, place, leads, on, waiting, busy, result: r, onToggle }: { it: MoveInItem; old: Old; place: string; leads: Leads; on: boolean; waiting: boolean; busy: boolean; result?: MoveInResult; onToggle: (on: boolean) => void }) {
  const made = r && r.status !== 'failed'
  // One on another server of theirs is not beside this one.
  const old = it.elsewhere ? { ...from, node: undefined } : from
  const notes = [...it.notes, ...(r?.notes ?? [])]
  const shown = notes.length > 5 ? 4 : 5
  const facts = [
    it.variables > 0 && plural(it.variables, 'variable'),
    it.cron_jobs > 0 && plural(it.cron_jobs, 'cron job'),
  ].filter(Boolean)
  const pick = !made && !it.problem
  // Left out: only its picture and name are faint, as the rest is still to be read.
  const left = pick && !on
  const several = new Set(Object.values(leads).map((l) => l.address).filter(Boolean)).size > 1
  const inside = r?.databases ?? it.databases ?? []
  const cluster = useCluster().data
  const now = made && r.service ? cluster?.services.find((s) => s.project === r.project && s.environment === r.environment && s.spec.name === r.service) : undefined
  const health = now && healthOf(now, cluster!.nodes)
  const keeps = !!old.node && it.data.length > 0
  const missing = now ? (it.sealed ?? []).filter((k) => !now.secret_keys?.includes(k) && !(k in (now.spec.env ?? {}))) : []
  return (
    <li className="px-5 py-3">
      <div className="flex items-start gap-3">
        <span className="grid h-7 w-4 shrink-0 place-items-center">
          {pick ? <input type="checkbox" aria-label={it.name} checked={on} disabled={busy} onChange={(e) => onToggle(e.target.checked)} /> : made && <Icon name="check" className="size-4 text-emerald-300" />}
        </span>
        {it.kind === 'compose' ? <span className="grid size-7 shrink-0 place-items-center rounded-md bg-raised text-zinc-400 ring-1 ring-line"><Icon name="layers" className="size-4" /></span> : <span className={left ? 'opacity-50 grayscale' : undefined}><ServiceTile size="sm" service={lookOf(it)} /></span>}
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-0.5">
            {made && r.service ? <Link to={servicePath(r.project, r.environment, r.service)} className="text-sm font-medium hover:underline">{it.name}</Link> : <span className={`text-sm ${left ? 'text-zinc-400' : 'font-medium'}`}>{it.name}</span>}
            {it.service !== it.name.toLowerCase() && <span className="text-xs text-zinc-500">named {it.service} here</span>}
            <span className="min-w-0 font-mono text-xs text-zinc-500 wrap-anywhere">{it.what}</span>
            {!r && it.stopped && <span className="text-xs"><Pill tone="idle">Stopped there</Pill></span>}
            {!r && it.elsewhere && <span className="text-xs"><Pill tone="idle">On {it.elsewhere}</Pill></span>}
            {!r && !waiting && !it.problem && it.data.length > 0 && !old.node && <span className="text-xs" title={`Not copied: ${it.data.join(', ')}`}><Pill tone="warn">{it.kind === 'database' ? 'Starts empty' : 'Files stay behind'}</Pill></span>}
            {!r && !waiting && !it.problem && inside.length > 0 && !old.node && <span className="text-xs"><Pill tone="warn">{inside.length === 1 ? 'Its database starts empty' : 'Its databases start empty'}</Pill></span>}
          </div>
          {(it.domains.length > 0 || facts.length > 0) && (
            <div className="mt-0.5 flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-zinc-400">
              {it.domains.map((d) => { const at = made && old.node ? besideOf(cluster?.nodes, d) : undefined; return at ? <SwitchLine key={d} at={at} /> : <span key={d} className="inline-flex items-center gap-1 wrap-anywhere">{d}{leads[d]?.here && <span className="inline-flex text-emerald-300" title="Leads here now"><Icon name="check" className="size-3.5" /><span className="sr-only">leads here now</span></span>}{leads[d]?.address && !leads[d].here && several && <span className="font-mono text-zinc-500">→ {leads[d].address}</span>}</span> })}
              {facts.map((f) => <span key={String(f)} className="text-zinc-500">{f}</span>)}
            </div>
          )}
          {it.problem && <p className="mt-1 text-xs text-rose-300">Cannot come along: {sentence(it.problem)}</p>}
          {r?.status === 'failed' && !it.problem && <p className="mt-1 text-xs text-rose-300">{sentence(r.message ?? 'It could not be made')}</p>}
          {notes.length > 0 && (
            <ul className="mt-1.5 space-y-0.5 text-xs text-zinc-400">
              {notes.slice(0, shown).map((n) => <Note key={n}>{n}</Note>)}
              {notes.length > shown && (
                <li><details className="group"><summary className="cursor-pointer list-none text-zinc-400 underline decoration-zinc-600 underline-offset-2 hover:text-zinc-200 group-open:hidden">{plural(notes.length - shown, 'more difference')}</summary>
                  <ul className="space-y-0.5">{notes.slice(shown).map((n) => <Note key={n}>{n}</Note>)}</ul></details></li>
              )}
            </ul>
          )}
        </div>
        <div className="flex shrink-0 flex-col items-end gap-1.5 text-xs">
          {waiting && !made ? <span className="text-zinc-400">Making it…</span> : r?.status === 'exists' ? <span className="text-zinc-500">Already here</span> : made ? health && <Status tone={health.tone}>{health.short ?? health.label}</Status> : r?.status === 'failed' && <Pill tone="bad">Not made</Pill>}
          {made && missing.length > 0 && <Link to={servicePath(r.project, r.environment, r.service!, 'variables')} className="text-amber-300 underline underline-offset-2">Needs {plural(missing.length, 'variable')}</Link>}
          {made && r.service && keeps && it.kind === 'app' && <OldFiles at={{ project: r.project, env: r.environment, name: r.service }} />}
          {made && r.service && it.engine && <CopyButton engine={it.engine} port={it.port} host={it.open_at} at={{ project: r.project, env: r.environment, name: r.service }} old={old} what={`${it.name} (${place})`} />}
          {made && r.try && <a href={r.try} target="_blank" rel="noreferrer" className="flex items-center gap-1 text-accent-strong hover:underline">Try it <Icon name="external" className="size-3.5" /></a>}
        </div>
      </div>
      {made && inside.length + (r.files?.length ?? 0) > 0 && (
        <ul className="ml-7 mt-2.5 space-y-2 border-l border-line pl-4 sm:ml-[3.25rem]">
          {inside.map((d) => (
            <li key={d.service} className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
              <ServiceTile size="sm" service={{ spec: { name: d.service, image: `${d.engine}:1` } } as unknown as Service} />
              <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2.5"><Link to={servicePath(r.project, r.environment, d.service)} className="text-sm font-medium hover:underline">{d.service}</Link><span className="text-xs text-zinc-500">the database of {it.name}</span></span>
              <span className="flex items-center gap-1.5 text-xs"><CopyButton stack engine={d.engine as Engine} at={{ project: r.project, env: r.environment, name: d.service }} old={old} what={`${d.service} of ${it.name} (${place})`} /></span>
            </li>
          ))}
          {r.files?.map((name) => (
            <li key={name} className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
              <span className="grid size-7 shrink-0 place-items-center rounded-md bg-raised text-zinc-400 ring-1 ring-line"><Icon name="folder" className="size-4" /></span>
              <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2.5"><Link to={servicePath(r.project, r.environment, name)} className="text-sm font-medium hover:underline">{name}</Link><span className="text-xs text-zinc-500">keeps files</span></span>
              <span className="flex items-center gap-1.5 text-xs"><OldFiles at={{ project: r.project, env: r.environment, name }} /></span>
            </li>
          ))}
        </ul>
      )}
    </li>
  )
}

// SwitchLine is a domain on a server shared with the platform it was at.
function SwitchLine({ at: { node, d } }: { at: NonNullable<ReturnType<typeof besideOf>> }) {
  return (
    <span className="flex w-full flex-wrap items-center gap-x-2.5 gap-y-1 py-0.5">
      <span className="wrap-anywhere">{d.host}</span>
      <span className={`inline-flex items-center gap-1 ${d.here ? 'text-emerald-300' : 'text-zinc-500'}`}>{d.here ? <><Icon name="check" className="size-3.5" />comes here</> : `goes to ${node.beside!.title}`}</span>
      <Lead node={node} d={d} />
    </span>
  )
}

// OldFiles brings an app's files over from the same server.
function OldFiles({ at }: { at: { project: string; env: string; name: string } }) {
  const copy = useCopy(at)
  if (!copy.data?.old && !copy.data?.status) return null
  return (
    <span className="flex flex-col items-end gap-1.5">
      <span className="flex items-center gap-1.5"><CopyState files copy={copy.data} />{copy.data.old && <CopyOld files at={at} title={copy.data.old} status={copy.data.status} onStarted={copy.reload} />}</span>
      <CopyWhy copy={copy.data} />
    </span>
  )
}

// CopyWhy says why a copy failed, or what of it did not come over, where it was
// started.
function CopyWhy({ copy }: { copy?: DataCopy }) {
  return copy && copy.status !== 'running' && copy.message ? <span className={`max-w-80 whitespace-pre-wrap text-right text-xs wrap-anywhere ${copy.status === 'failed' ? 'text-rose-300' : 'text-amber-200'}`}>{sentence(copy.message)}</span> : null
}

// CopyButton brings a database's data over from the old server.
function CopyButton({ engine, port, host, at, old, what, stack }: { engine: Engine; port?: number; host?: string; at: { project: string; env: string; name: string }; old: Old; what: string; stack?: boolean }) {
  const copy = useCopy(at)
  const [open, setOpen] = useState(false)
  if (old.node && copy.data?.old) return (
    <span className="flex flex-col items-end gap-1.5">
      <span className="flex items-center gap-1.5">{copy.data.status ? <CopyState copy={copy.data} /> : <Pill tone="warn">Empty</Pill>}<CopyOld at={at} title={copy.data.old} status={copy.data.status} onStarted={copy.reload} /></span>
      <CopyWhy copy={copy.data} />
    </span>
  )
  return (
    <>
      {copy.data?.status ? <CopyState copy={copy.data} /> : copy.data && <Pill tone="warn">Empty</Pill>}
      {copy.data?.status !== 'running' && <Button size="sm" onClick={() => setOpen(true)}>{copy.data?.status ? 'Copy again' : 'Copy data'}</Button>}
      {open && <CopyDialog at={at} engine={engine} host={host ?? (hosted(old.platform) ? '' : old.host)} port={port} old={{ platform: old.platform, what, stack }} onClose={() => setOpen(false)} onStarted={copy.reload} />}
    </>
  )
}

function Note({ children }: { children: string }) {
  return <li className="flex gap-2"><span aria-hidden className="text-amber-400">•</span><span className="min-w-0 break-words">{sentence(children)}</span></li>
}

function Guide({ at, children }: { at: string; children: string }) {
  return <a href={`https://disdemon.github.io/DokForge/guides/moving-in/#${at}`} target="_blank" rel="noreferrer" className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{children}</a>
}

// Next is what is left to do, which only the person can.
type Moved = { it: MoveInItem; env: string }
function Next({ old, made, left, leads }: { old: Old; made: (Moved & { r: MoveInResult })[]; left: Moved[]; leads: Leads }) {
  const there = hosted(old.platform) || old.node ? platforms.find((p) => p.id === old.platform)!.title : 'the old server'
  const sealed = made.filter((x) => x.r.status === 'made' && x.r.service && x.it.sealed?.length)
  // The same name in two environments says which it is.
  const twice = (name: string) => new Set([...made, ...left].filter((x) => x.it.name === name).map((x) => x.env)).size > 1
  const called = (x: Moved) => twice(x.it.name) ? `${x.it.name} (${x.env})` : x.it.name
  const names = (list: Moved[]) => and(list.map(called))
  const databases = made.flatMap((x) => x.it.engine ? [called(x)] : (x.r.databases ?? []).map((d) => `${d.service} of ${called(x)}`))
  const files = made.filter((x) => !x.it.engine && x.it.data.length > 0)
  const crons = made.filter((x) => x.it.cron_jobs > 0)
  const domains = made.some((x) => x.it.domains.length > 0)
  const hosts = made.flatMap((x) => Object.keys(x.r.domains ?? {}))
  const here = hosts.filter((h) => leads[h]?.here).length
  const addresses = [...new Set(hosts.map((h) => leads[h]?.address).filter((a) => a !== undefined))]
  const B = ({ children }: { children: string }) => <b className="font-medium text-zinc-200">{children}</b>
  const list = (all: string[]) => and(all.length > 6 ? [...all.slice(0, 5), `${all.length - 5} more`] : all)
  const steps: [string, ReactNode][] = old.node ? [
    ...(databases.length || files.length ? [['Copy the data to try with', <>{databases.length > 0 && <>Press <B>Copy data</B> beside {list(databases)}. </>}{files.length > 0 && <>Press <B>Copy files</B> beside {list(files.map(called))}. </>}It is copied on this server, and nothing is opened to the internet. You can do it again later.</>] as [string, ReactNode]] : []),
    ['Try each one', <>They have your real keys, so a test order can charge a real card and mail a real customer. {made.some((x) => x.r.try) ? <>Press <B>Try it</B> beside those that visitors reach.</> : null}</>],
    ...(databases.length ? [['Set up backups', <>Those of {there} did not come along. Choose a schedule in each database’s <B>Database</B> tab.</>] as [string, ReactNode]] : []),
    ['Move one app over after the other', <>Press <B>Move over</B> in a quiet moment. {databases.length || files.length ? <>It stops the app at {there}, copies what is new, and switches its domains. Apps that use the same database go together. </> : <>It switches its domains, and then stops the app at {there}. </>}If anything fails, the old one runs again. <Link to={`/servers/${old.node}`} className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">The server’s page</Link> lists all of them, and <Guide at="on-the-same-server">the guide</Guide> says more. {hosts.length > 0 && <>{here === hosts.length ? 'All domains come here now.' : here ? `${here} of ${hosts.length} domains come here now.` : 'No domain comes here yet.'}</>}</>],
    ...(crons.length ? [['Turn on the cron jobs', <><B>Move over</B> offers that for {names(crons)}. If you leave it out, turn them on later in the app’s <B>Cron jobs</B> tab.</>] as [string, ReactNode]] : []),
    ['Let DokForge take the ports', <>Once all domains come here, open <Link to={`/servers/${old.node}`} className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">this server’s page</Link> and take over ports 80 and 443. {left.length ? <span className="text-amber-200">Keep {there}: {names(left)} {left.length === 1 ? 'is' : 'are'} only there.</span> : <>Remove {there} only when nothing you need is left there.</>}</>],
  ] : [
    ['Try each one', <>The list below says what runs. They have your real keys, so a test order can charge a real card and mail a real customer. {made.some((x) => x.r.try) ? <>Press <B>Try it</B> beside those that visitors reach.</> : null}</>],
  ]
  if (!old.node) {
  if (sealed.length) steps.unshift(['Type in the sealed variables', <>{there} shows them to nobody. Until you add them, these may not start: {sealed.map((x, i) => <span key={x.it.id + x.env}>{i > 0 && ', '}<Link to={servicePath(x.r.project, x.r.environment, x.r.service!)} className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{called(x)}</Link></span>)}. </>])
  if (databases.length) steps.push(['Copy the databases to try with', <>{and(databases)} {databases.length === 1 ? 'starts' : 'start'} empty. Press <B>Copy data</B> below. You can do it again later.</>])
  if (files.length) steps.push(['Bring the files over', <>{names(files)} {files.length === 1 ? 'starts' : 'start'} without {files.length === 1 ? 'its' : 'their'} files. Download them from {there}, then upload them in the <B>Files</B> tab of {files.length === 1 ? 'the app' : 'each app'}, folders as one archive. <Guide at="5-bring-the-files-over">How to</Guide></>])
  if (databases.length) steps.push(['Set up backups', <>Those of {there} did not come along. Choose a schedule in each database’s <B>Database</B> tab.</>])
  steps.push(['Stop the old apps, then copy once more', <>Stop the apps {hosted(old.platform) ? `at ${there}` : 'on the old server'} that save something, so that nothing is lost. From here until the next step has taken effect, they are offline: pick a quiet hour.{databases.length ? <> Press <B>Copy again</B> one last time for each database.</> : null}{files.length ? <> Bring the files of {names(files)} over again if they changed.</> : null} Never do this after you have switched: it would replace what is new.</>])
  if (domains) steps.push(['Point the domains here', <>Where you manage each domain, {hosted(old.platform) ? 'replace its CNAME record with an A record that leads' : 'change its DNS record'} {addresses.length === 1 ? <>to <Mono>{addresses[0]}</Mono>, the address of this server</> : addresses.length ? <>to the address beside each one below</> : 'to the address of your DokForge server'}. {hosts.length > 0 && <>{here === hosts.length ? 'All of them lead here now.' : here ? `${here} of ${hosts.length} lead here now.` : 'None of them lead here yet.'}</>}</>])
  if (crons.length) steps.push(['Turn on the cron jobs', <>First turn off the schedule of {names(crons)} {hosted(old.platform) ? `at ${there}` : 'on the old server'}, or it runs in two places. Then turn it on here, in the app’s <B>Cron jobs</B> tab.</>])
  steps.push([`Keep ${there} for a while`, <>{left.length ? <>{names(left)} {left.length === 1 ? 'is' : 'are'} still only there, so bring {left.length === 1 ? 'it' : 'them'} over before you close it. {left.some((x) => x.it.kind === 'bucket') && <><Guide at="storage-buckets">Move a bucket</Guide>. </>}</> : null}You can point a domain back, but what people saved here since then stays here.</>])
  }
  return (
    <Card title={`${and(counted(made.map((x) => x.it)))} ${old.node ? 'recreated here' : 'moved in'}`} actions={<Button size="sm" className="whitespace-nowrap" onClick={() => navigate('/')}>See your projects</Button>}>
      <p className="px-5 pt-4 text-sm text-zinc-400">What is left to do, in this order. You can leave this page and come back.</p>
      <ol className="grid gap-x-6 gap-y-4 p-5 text-sm sm:grid-cols-2 xl:grid-cols-3">
        {steps.map(([t, text], i) => (
          <li key={t} className="flex gap-3">
            <span className="grid size-6 shrink-0 place-items-center rounded-full bg-raised text-xs font-semibold text-zinc-300 ring-1 ring-line-strong">{i + 1}</span>
            <span className="min-w-0"><span className="block font-medium">{t}</span><span className="text-zinc-400">{text}</span></span>
          </li>
        ))}
      </ol>
    </Card>
  )
}
