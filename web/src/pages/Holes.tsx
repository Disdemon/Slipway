import { useState, type ReactNode } from 'react'
import { api, type Hole, type HoleCounts, type ImageScan, type ScanSettings, type Service } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link, label, navigate, servicePath, useSearch } from '../router'
import { Button, Card, Empty, ErrorNote, Icon, Loading, Pill, Switch, Tabs, Time, ago, toast, type Tone } from '../ui'

// Known holes in images: what a service's image has, and the settings. See
// docs/adr/0107-image-scanning.md.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))
const plural = (n: number, one: string, more = `${one}s`) => `${n.toLocaleString()} ${n === 1 ? one : more}`

const severities = ['critical', 'high', 'medium', 'low', 'unknown'] as const
const words: Record<string, [Tone, string]> = {
  critical: ['bad', 'Critical'], high: ['warn', 'High'], medium: ['idle', 'Medium'], low: ['idle', 'Low'], unknown: ['idle', 'Not rated'],
}
// What installed a package says who can change it.
const system = (kind?: string) => ['deb', 'apk', 'rpm', 'alpm', 'portage'].includes(kind ?? '')

// howTo says what closes the holes that stopped a deployment.
function howTo(s: Service, holes: Hole[]): string {
  if (!s.git) return 'A newer version of the image most likely has the fix: deploy that.'
  const all = holes.flatMap((h) => h.packages), own = [...new Set(all.filter((p) => !system(p.kind)).map((p) => p.name))]
  const base = all.some((p) => system(p.kind)) ? `${own.length ? 'Also b' : 'B'}uild on a newer base image, the one your Dockerfile starts from.` : ''
  const named = own.length > 3 ? `${own.slice(0, 3).join(', ')} and ${own.length - 3} more` : own.join(' and ')
  return `${own.length ? `${named} ${own.length === 1 ? 'is a library' : 'are libraries'} in your app: update ${own.length === 1 ? 'it' : 'them'} there. ` : ''}${base ? base + ' ' : ''}Then push, and the new version deploys.`
}

const fixable = (h: Hole) => h.packages.some((p) => p.fixed_in)

// securityPath is the Security tab, about one deploy's image if given.
export const securityPath = (s: { project: string; environment: string; name: string }, deploy?: number) =>
  servicePath(s.project, s.environment, s.name, 'security') + (deploy ? `?deploy=${deploy}` : '')

// holesText is what matters most of a service's holes, in a few words.
export function holesText(n?: HoleCounts): string {
  if (!n) return 'Known holes in its image'
  if (n.critical_fixable) return `${plural(n.critical_fixable, 'critical hole has a fix', 'critical holes have a fix')}`
  if (n.high_fixable) return `${plural(n.high_fixable, 'high hole has a fix', 'high holes have a fix')}`
  return 'Nothing serious that has a fix'
}

export function HolesTab({ s, deploy: canDeploy, onChanged }: { s: Service; deploy: boolean; onChanged: () => void }) {
  const number = Number(new URLSearchParams(useSearch()).get('deploy')) || 0
  const admin = useCan('admin')
  const res = useResource(['image-scan', s.project, s.environment, s.name, number, s.deploy.number], () => api.imageScan(s.project, s.environment, s.name, number))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const act = async (f: () => Promise<unknown>, done?: string) => {
    setBusy(true)
    setError('')
    try {
      await f()
      if (done) toast(done)
      res.reload()
      onChanged()
      return true
    } catch (e) {
      setError(message(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  if (res.error) return <div className="p-4 sm:p-6"><ErrorNote>{res.error}</ErrorNote></div>
  if (!res.data) return <Loading />
  const { enabled, scanning, scan, stop_at } = res.data
  if (!enabled) {
    return (
      <Nothing title="Image scanning is off">
        <p>DokForge can look at the image of every service for known holes, each day and before a new image goes live.</p>
        {admin ? <Link to="/settings#scanning" className="inline-flex h-8 items-center rounded-lg bg-accent px-3 text-sm font-medium text-accent-ink hover:bg-accent-strong">Open Image scanning</Link> : <p>An Admin turns it on in Settings.</p>}
      </Nothing>
    )
  }
  // Only the image that runs is looked at again.
  const now = canDeploy && !number && s.deploy.status === 'succeeded' && !!s.spec.image && (
    <Button size="sm" busy={busy || scanning} disabled={scanning} onClick={() => act(() => api.startImageScan(s.project, s.environment, s.name))}>
      <Icon name="refresh" className="size-3.5" />{scanning ? 'Looking…' : 'Scan now'}
    </Button>
  )
  if (!scan?.scanned_at) {
    return (
      <Nothing title={scanning ? 'Looking at the image…' : scan?.error ? 'The image could not be scanned' : 'Not scanned yet'}>
        <p>{scanning ? 'The first scan of a server takes longest, as it fetches the list of known holes.' : scan?.error ? `${capital(scan.error)}.` : 'DokForge looks at it within a few minutes, once its server is connected.'}</p>
        {error && <ErrorNote>{error}</ErrorNote>}
        {now}
      </Nothing>
    )
  }
  const stopping = scan.holes.filter((h) => h.stops)
  // A newer version, other than the rollback that ended it, has settled it.
  const newest = s.deploy.number === number || !!s.deploy.automatic
  const stopped = !!number && newest && stopping.length > 0 && s.deploy.status !== 'pending'
  const accept = (holes: string[], yes: boolean, again?: number) => act(
    () => api.acceptHoles(s.project, s.environment, s.name, { holes, accept: yes, ...(again && { deploy: again }) }),
    again ? 'Accepted. Deploying it again' : yes ? `Accepted ${holes[0]} for ${s.name}` : `${holes[0]} counts again`)
  return (
    <div className="space-y-5 p-4 sm:p-6">
      {!!number && (
        <div className="flex flex-wrap items-center justify-between gap-3 text-sm text-zinc-400">
          <span>The image of deploy #{number}</span>
          <Link to={securityPath(s)} keepScroll className="text-accent-strong underline underline-offset-2">Show the version that runs</Link>
        </div>
      )}
      {stopped && (
        <section className="rounded-xl border border-rose-500/30 bg-rose-500/[0.07] p-4">
          <h3 className="text-sm font-semibold text-zinc-100">{plural(stopping.length, 'hole')} stopped this deployment</h3>
          <p className="mt-1 text-sm text-zinc-300">{stop_at === 'high' ? 'Critical and high holes' : 'Critical holes'} that have a fix stop a new version here.{admin && <> <Link to="/settings#scanning" className="underline">Change that</Link></>}</p>
          <p className="mt-1 text-sm text-zinc-300">
            {howTo(s, stopping)} If {stopping.length === 1 ? 'it does' : 'they do'} not matter for this app, accept {stopping.length === 1 ? 'it' : 'them'}.
          </p>
          {canDeploy && (
            <Button className="mt-3" busy={busy} onClick={async () => { if (await accept(stopping.map((h) => h.id), true, number)) navigate(servicePath(s.project, s.environment, s.name, 'deployments'), { keepScroll: true }) }}>
              Accept {stopping.length === 1 ? 'it' : `all ${stopping.length}`} and deploy
            </Button>
          )}
        </section>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
      {scan.error && <div role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-sm text-amber-200">The last scan did not work, so this is from {ago(scan.scanned_at)}. {capital(scan.error)}.</div>}
      <Summary scan={scan} action={now} />
      <List key={number} s={s} scan={scan} busy={busy} onAccept={canDeploy ? (h) => accept([h.id], !h.accepted) : undefined} />
    </div>
  )
}

const capital = (t: string) => t.charAt(0).toUpperCase() + t.slice(1)

function Nothing({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="mx-auto flex max-w-md flex-col items-center gap-3 px-5 py-16 text-center text-sm text-zinc-400">
      <Icon name="shield" className="size-8 text-zinc-600" />
      <h3 className="text-base font-semibold text-zinc-100">{title}</h3>
      {children}
    </div>
  )
}

function Summary({ scan, action }: { scan: ImageScan; action: ReactNode }) {
  const n = scan.counts
  const tiles: [string, number, number | undefined, string][] = [
    ['Critical', n.critical, n.critical_fixable, 'text-rose-300'], ['High', n.high, n.high_fixable, 'text-amber-300'], ['Medium', n.medium, undefined, 'text-zinc-100'], ['Low', n.low, undefined, 'text-zinc-100'],
  ]
  return (
    <section className="rounded-xl border border-line bg-panel">
      <dl className="grid grid-cols-2 gap-px overflow-hidden rounded-t-xl bg-line @lg:grid-cols-4">
        {tiles.map(([name, count, fix, color]) => (
          <div key={name} className="bg-panel px-4 py-3">
            <dt className="text-xs text-zinc-400">{name}</dt>
            <dd className={`mt-0.5 text-xl font-semibold tabular-nums ${count ? color : 'text-zinc-500'}`}>{count.toLocaleString()}</dd>
            {fix !== undefined && <dd className="text-xs text-zinc-500">{!count ? 'none' : fix === count && count > 1 ? 'all have a fix' : fix ? `${fix.toLocaleString()} with a fix` : 'no fix yet'}</dd>}
          </div>
        ))}
      </dl>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-t border-line px-4 py-2.5 text-xs text-zinc-500">
        <span className="min-w-0"><span className="break-all font-mono text-zinc-400">{scan.image}</span><br />Scanned <Time iso={scan.scanned_at} />{scan.list_built_at && <>, with the list of known holes made <Time iso={scan.list_built_at} /></>}{n.unknown > 0 && `. ${n.unknown.toLocaleString()} more ${n.unknown === 1 ? 'is' : 'are'} not rated`}</span>
        {action}
      </div>
    </section>
  )
}

type Show = 'fix' | 'none' | 'accepted'
const STEP = 40

function List({ s, scan, busy, onAccept }: { s: Service; scan: ImageScan; busy: boolean; onAccept?: (h: Hole) => void }) {
  const sets: Record<Show, Hole[]> = {
    fix: scan.holes.filter((h) => !h.accepted && fixable(h)), none: scan.holes.filter((h) => !h.accepted && !fixable(h)), accepted: scan.holes.filter((h) => h.accepted),
  }
  const [show, setShow] = useState<Show>(sets.fix.length || !sets.none.length ? 'fix' : 'none')
  const [most, setMost] = useState(STEP)
  const list = sets[show]
  const about: Record<Show, string> = {
    fix: s.git ? 'Update a library in your app. A system package comes with the base image your Dockerfile starts from: build on a newer one.' : s.database ? 'Most go away with a newer version of this database.' : 'Most go away with a newer version of this image.',
    none: 'Nobody has mended these yet. They never stop a deployment.',
    accepted: `Someone chose to live with these, for ${s.name} only. They do not count and never stop a deployment.`,
  }
  const none: Record<Show, string> = { fix: 'No known hole that has a fix.', none: 'Every known hole has a fix.', accepted: 'None accepted.' }
  const tab = (id: Show, name: string) => ({ id, label: <>{name} <span className="tabular-nums text-zinc-500">{sets[id].length.toLocaleString()}</span></> })
  // The worst ones are not left behind a tab.
  const worst = sets.none.filter((h) => h.severity === 'critical').length
  return (
    <section className="rounded-xl border border-line bg-panel">
      <div className="h-11 overflow-hidden border-b border-line px-2">
        <Tabs tabs={[tab('fix', 'Have a fix'), tab('none', 'No fix yet'), tab('accepted', 'Accepted')]} value={show} onChange={(v) => { setShow(v); setMost(STEP) }} className="h-full whitespace-nowrap" />
      </div>
      {show === 'fix' && worst > 0 && (
        <p className="flex flex-wrap items-center gap-x-2 border-b border-line bg-rose-500/[0.06] px-4 py-2.5 text-xs text-zinc-300">
          {plural(worst, 'critical hole has no fix yet', 'critical holes have no fix yet')}.
          <button type="button" onClick={() => setShow('none')} className="font-medium text-zinc-100 underline">{worst === 1 ? 'See it' : 'See them'}</button>
        </p>
      )}
      {list.length === 0 ? <Empty>{none[show]}</Empty> : (
        <>
          <p className="border-b border-line px-4 py-2.5 text-xs text-zinc-400">{about[show]}</p>
          <ul className="divide-y divide-line">{list.slice(0, most).map((h) => <Row key={h.id} h={h} busy={busy} onAccept={onAccept} />)}</ul>
          {list.length > most && <div className="border-t border-line p-2"><Button variant="ghost" className="w-full" onClick={() => setMost(most + 200)}>Show {Math.min(200, list.length - most).toLocaleString()} more</Button></div>}
        </>
      )}
      {scan.total > scan.holes.length && <p className="border-t border-line px-4 py-2.5 text-xs text-zinc-500">This image has {scan.total.toLocaleString()} known holes. The {scan.holes.length.toLocaleString()} worst are listed.</p>}
    </section>
  )
}

function Row({ h, busy, onAccept }: { h: Hole; busy: boolean; onAccept?: (h: Hole) => void }) {
  const [tone, name] = words[h.severity] ?? words.unknown
  const [all, setAll] = useState(false)
  const packages = all ? h.packages : h.packages.slice(0, 3)
  return (
    <li className="flex items-start gap-3 px-4 py-3 text-sm">
      <div className="w-16 shrink-0 pt-px"><Pill tone={tone}>{name}</Pill></div>
      <div className="min-w-0 flex-1 space-y-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {h.url ? <a href={h.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 font-medium text-zinc-100 hover:underline">{h.id}<Icon name="external" className="size-3 text-zinc-500" /></a> : <span className="font-medium">{h.id}</span>}
          {h.attacked && <Pill tone="bad">Used in attacks</Pill>}
        </div>
        {h.about && <p className="line-clamp-3 max-w-prose text-xs leading-relaxed text-zinc-400">{h.about}</p>}
        <ul className="space-y-0.5 text-xs text-zinc-400">
          {packages.map((p, i) => (
            <li key={i} className="[overflow-wrap:anywhere]"><span className="text-zinc-200">{p.name}</span> {p.version}{p.fixed_in && <> → <span className="text-emerald-300">{p.fixed_in}</span></>}{p.kind && <span className="text-zinc-500"> · {system(p.kind) ? 'system' : 'library'}</span>}</li>
          ))}
        </ul>
        {h.packages.length > packages.length && <button type="button" onClick={() => setAll(true)} className="text-xs text-zinc-500 hover:text-zinc-200">and {plural(h.packages.length - packages.length, 'more package')}</button>}
      </div>
      {onAccept && <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAccept(h)} aria-label={`${h.accepted ? 'No longer accept' : 'Accept'} ${h.id}`} title={h.accepted ? 'It counts again' : 'It no longer counts, for this service'}>{h.accepted ? 'Undo' : 'Accept'}</Button>}
    </li>
  )
}

/* Settings */

const stops: { at: string; name: string; text: string }[] = [
  { at: '', name: 'Never', text: 'Only show what is found.' },
  { at: 'critical', name: 'Critical holes', text: 'When one that is critical has a fix.' },
  { at: 'high', name: 'Critical and high holes', text: 'When one of these has a fix. Expect to be stopped now and then.' },
]

export function ScanningCards() {
  const res = useResource(['image-scans'], api.imageScans)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const d = res.data
  const save = async (change: Partial<ScanSettings>) => {
    if (!d) return
    setBusy(true)
    setError('')
    try {
      await api.setImageScans({ enabled: d.enabled, stop_at: d.stop_at, ...change })
      toast('Saved')
      res.reload()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <Card title="Look for known holes">
        <div className="space-y-5 px-5 py-4 text-sm text-zinc-400">
          {res.error && <ErrorNote>{res.error}</ErrorNote>}
          {error && <ErrorNote>{error}</ErrorNote>}
          {!d ? !res.error && <Loading rows={2} className="" /> : (
            <>
              <label className="flex items-start justify-between gap-6">
                <span className="space-y-1"><span className="block font-medium text-zinc-100">Scan the images of your apps and databases</span><span className="block">Each day, and before a new image goes live. Nothing leaves your servers.</span></span>
                <Switch checked={d.enabled} disabled={busy} onChange={(e) => save({ enabled: e.target.checked })} aria-label="Scan images" />
              </label>
              <p className="text-xs text-zinc-500">Each server fetches the scanner, Grype (33 MB), and a list of known holes (about 240 MB, renewed daily). The first time it needs about 7 GB of free disk for a while.</p>
              {d.enabled && (
                <fieldset disabled={busy} className="space-y-2 border-t border-line pt-4">
                  <legend className="sr-only">What stops a deployment</legend>
                  <p className="pb-1 font-medium text-zinc-100" aria-hidden>What stops a deployment</p>
                  {stops.map((o) => (
                    <label key={o.at} className={`flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5 transition-colors ${d.stop_at === o.at ? 'border-accent/60 bg-accent/[0.06]' : 'border-line hover:border-line-strong'}`}>
                      <input type="radio" name="stop-at" checked={d.stop_at === o.at} onChange={() => save({ stop_at: o.at })} className="mt-1 accent-accent" />
                      <span><span className="block text-zinc-100">{o.name}</span><span className="block text-xs text-zinc-500">{o.text}</span></span>
                    </label>
                  ))}
                  <p className="pt-1 text-xs text-zinc-500">The version before it goes on running. Only a new image is held for its scan: changing a variable or going back never waits. If the scan cannot run, the deployment goes ahead and says so. Databases are never stopped.</p>
                </fieldset>
              )}
            </>
          )}
        </div>
      </Card>
      {d?.enabled && <Found list={d.services} />}
    </>
  )
}

function Found({ list }: { list: Awaited<ReturnType<typeof api.imageScans>>['services'] }) {
  const weight = (n: HoleCounts) => [n.critical_fixable, n.high_fixable, n.critical, n.high, n.medium]
  const worst = [...list].sort((a, b) => {
    const x = weight(a.counts), y = weight(b.counts)
    const i = x.findIndex((v, i) => v !== y[i])
    return i < 0 ? a.service.localeCompare(b.service) : y[i] - x[i]
  })
  return (
    <Card title="What was found">
      {worst.length === 0 ? <Empty>No image has been scanned yet. The first results come in a few minutes.</Empty> : (
        <ul className="divide-y divide-line text-sm">
          {worst.map((r) => {
            const s = { project: r.project, environment: r.environment, name: r.service }
            return (
              <li key={label(s)}>
                <Link to={securityPath(s)} className="flex items-center justify-between gap-4 px-5 py-2.5 hover:bg-raised/50">
                  <span className="min-w-0"><span className="block truncate text-zinc-100">{label(s)}</span><span className="block text-xs text-zinc-500">{r.scanned_at ? <>scanned <Time iso={r.scanned_at} />{r.error && ', and not since'}</> : `not scanned: ${r.error ?? 'its turn has not come'}`}</span></span>
                  {r.scanned_at && <Counts n={r.counts} />}
                </Link>
              </li>
            )
          })}
        </ul>
      )}
    </Card>
  )
}

function Counts({ n }: { n: HoleCounts }) {
  const shown = severities.filter((k) => n[k] > 0 && (k === 'critical' || k === 'high'))
  const rest = n.medium + n.low + n.unknown
  if (!shown.length && !rest) return <span className="flex shrink-0 items-center gap-1.5 text-xs text-zinc-400"><Icon name="check" className="size-3.5 text-emerald-400" />None known</span>
  return (
    <span className="flex shrink-0 items-center gap-1.5 text-xs text-zinc-500">
      {shown.map((k) => <Pill key={k} tone={words[k][0]}>{n[k].toLocaleString()} {k}</Pill>)}
      {rest > 0 && <span className="max-sm:hidden">{rest.toLocaleString()} {shown.length ? 'less serious' : 'medium or low'}</span>}
    </span>
  )
}
