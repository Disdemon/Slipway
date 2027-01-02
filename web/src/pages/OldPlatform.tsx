import { useEffect, useState } from 'react'
import { api, type Node, type OldPlatform, type OldPlatformApp } from '../api'
import { useCluster } from '../cluster'
import { queries, useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
import { ago, Button, Confirm, ErrorNote, Pill, StatusDot } from '../ui'
import { Panel } from './Server'

// The end of moving in on the same server: the other platform is turned off,
// which can be undone, and then deleted. See
// docs/adr/0124-removing-the-other-platform.md.

// here is where an app is in DokForge. Two projects may each have a "db".
const here = (a: OldPlatformApp) => [a.project, a.environment !== 'production' && a.environment, a.service].filter(Boolean).join(' / ')
const nameOf = (a: OldPlatformApp) => a.part ? `${a.title ?? a.name} / ${a.part}` : a.title ?? a.name
const idOf = (a: OldPlatformApp) => `${a.name}/${a.part ?? ''}`
const many = (n: number, one: string, more = `${one}s`) => `${n} ${n === 1 ? one : more}`
// short is a volume without a name of its own, by the start of its number.
const short = (v: string) => /^[0-9a-f]{64}$/.test(v) ? `${v.slice(0, 12)}…` : v

// Whether all an app keeps came over.
const keeps = (a: OldPlatformApp) => a.volumes.length > 0 || a.folders.length > 0
const copied = (a: OldPlatformApp) => !!a.service && !!a.copied_at && !a.note

// notCopied are the apps that are here too, without what they keep there.
export const notCopied = (p?: OldPlatform) => p?.apps.filter((a) => a.service && keeps(a) && !a.copied_at) ?? []

export function NotCopied({ apps, label, bad }: { apps: OldPlatformApp[]; label: string; bad?: boolean }) {
  return (
    <div>
      <p className={`mb-1 text-xs ${bad ? 'text-rose-300' : 'text-amber-200'}`}>{label}</p>
      <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs">{apps.map((a) => <li key={idOf(a)}><Link to={servicePath(a.project!, a.environment!, a.service!)} className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{here(a)}</Link></li>)}</ul>
    </div>
  )
}

type Volume = { name: string; of: string; state: 'copied' | 'core' | 'left'; say: string }

function volumesOf(p: OldPlatform): Volume[] {
  const out = new Map<string, Volume>()
  const add = (a: OldPlatformApp, core: boolean) => a.volumes.forEach((name) => {
    const state = core ? 'core' as const : copied(a) ? 'copied' as const : 'left' as const
    const say = core ? `${p.title}’s own settings` : copied(a) ? `copied to ${here(a)} ${ago(a.copied_at)}` : a.note ? `copied to ${here(a)}, but not all of it: ${a.note}` : a.service ? `never copied to ${here(a)}` : 'only there'
    const before = out.get(name)
    // One that several use came over when it did for each of them.
    if (!before || before.state !== 'left') out.set(name, { name, of: nameOf(a), state, say })
  })
  p.core.forEach((a) => add(a, true))
  p.apps.forEach((a) => add(a, false))
  // What goes is seen first, without scrolling.
  const rank = { copied: 0, core: 1, left: 2 }
  return [...out.values()].sort((a, b) => rank[a.state] - rank[b.state] || a.of.localeCompare(b.of))
}

function Apps({ apps, tone }: { apps: OldPlatformApp[]; tone?: 'warn' }) {
  const [all, setAll] = useState(false)
  const shown = all || apps.length <= 8 ? apps : apps.slice(0, 7)
  return (
    <div>
      <ul className="divide-y divide-line rounded-xl border border-line">
        {shown.map((a) => (
          <li key={idOf(a)} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-2 text-xs">
            <StatusDot tone={a.running ? tone ?? 'ok' : 'idle'} />
            <span className="min-w-0 flex-1 basis-40 break-all font-mono text-zinc-200">{nameOf(a)}</span>
            <span className="text-zinc-400">{a.running ? 'Running' : 'Stopped'}{keeps(a) && ', keeps data'}</span>
          </li>
        ))}
      </ul>
      {shown.length < apps.length && <button type="button" onClick={() => setAll(true)} className="mt-1 text-xs text-accent-strong underline-offset-2 hover:underline">Show {apps.length - shown.length} more</button>}
    </div>
  )
}

function Delete({ n, p, onClose, onDone }: { n: Node; p: OldPlatform; onClose: () => void; onDone: () => void }) {
  const volumes = volumesOf(p)
  const files = p.apps.filter((a) => !copied(a) && a.folders.some((f) => f === p.folder || f.startsWith(`${p.folder}/`)))
  const [gone, setGone] = useState(() => new Set(volumes.filter((v) => v.state !== 'left').map((v) => v.name)))
  const [folder, setFolder] = useState(files.length === 0)
  const [sure, setSure] = useState(false)
  const lost = volumes.filter((v) => v.state === 'left' && gone.has(v.name)).length + (folder && files.length ? 1 : 0)
  const tick = 'mt-0.5 shrink-0'
  return (
    <Confirm title={`Delete ${p.title}?`} danger confirm={`Delete ${p.title}`} disabled={!sure}
      onConfirm={async () => { await api.changeOldPlatform(n.id, { do: 'delete', volumes: [...gone], folder }); onDone() }} onClose={onClose}
      body={<div className="space-y-4">
        <p>{p.title}, all it runs here and the programs it downloaded are deleted for good. DokForge and your apps in it stay as they are{p.others.length > 0 && <>, and so does what is not {p.title}’s: {p.others.join(', ')}</>}.</p>
        <fieldset className="space-y-2">
          <legend className="text-zinc-200"><b className="font-medium">{gone.size + Number(folder)} ticked {gone.size + Number(folder) === 1 ? 'is' : 'are'} deleted for good</b>, {volumes.length + 1 - gone.size - Number(folder)} unticked stay on the server.</legend>
          <ul className="max-h-64 divide-y divide-line overflow-y-auto rounded-xl border border-line">
            {volumes.map((v) => (
              <li key={v.name}>
                <label className="flex cursor-pointer items-start gap-2.5 px-3 py-2 text-xs">
                  <input type="checkbox" className={tick} checked={gone.has(v.name)} onChange={(e) => setGone((was) => { const next = new Set(was); if (e.target.checked) next.add(v.name); else next.delete(v.name); return next })} />
                  <span className="min-w-0"><span className="block break-all text-zinc-200">{v.of}</span><span className="block break-all font-mono text-zinc-500">{short(v.name)}</span>
                    <span className={`block ${v.state === 'left' ? 'text-amber-200' : 'text-zinc-400'}`}>{v.say}</span></span>
                </label>
              </li>
            ))}
            <li>
              <label className="flex cursor-pointer items-start gap-2.5 px-3 py-2 text-xs">
                <input type="checkbox" className={tick} checked={folder} onChange={(e) => setFolder(e.target.checked)} />
                <span className="min-w-0"><span className="block text-zinc-200">Its folder</span><span className="block break-all font-mono text-zinc-500">{p.folder}</span>
                  <span className={`block ${files.length ? 'text-amber-200' : 'text-zinc-400'}`}>{files.length ? `has files of ${files.map(nameOf).join(', ')} that were not copied` : 'its settings, the code it fetched, and any backups it kept on this server'}</span></span>
              </label>
            </li>
          </ul>
        </fieldset>
        {lost > 0 && <p className="text-rose-300">{many(lost, 'thing')} you ticked {lost === 1 ? 'is' : 'are'} nowhere else. Nobody can bring {lost === 1 ? 'it' : 'them'} back.</p>}
        <label className="flex cursor-pointer items-start gap-2 text-zinc-200"><input type="checkbox" className="mt-1" checked={sure} onChange={(e) => setSure(e.target.checked)} />I looked at my sites and apps, and nothing is missing</label>
      </div>} />
  )
}

// OldPlatformSteps is the part of the panel about the other platform itself,
// once DokForge has the ports.
export function OldPlatformSteps({ n }: { n: Node }) {
  const [asking, setAsking] = useState<'' | 'off' | 'delete'>('')
  const [error, setError] = useState('')
  const title = n.beside!.title
  const at = useResource(['old-platform', n.id, String(!!n.beside!.off)], () => api.oldPlatform(n.id))
  const p = at.data
  const { reload } = at
  const busy = !!p?.doing
  useEffect(() => {
    if (!busy) return
    const t = window.setInterval(() => { reload(); void queries.invalidateQueries({ queryKey: ['cluster'] }) }, 1500)
    return () => window.clearInterval(t)
  }, [busy, reload])
  const services = useCluster().data?.services
  if (!p) return at.error ? <ErrorNote>{title} cannot be looked at right now. {at.error}</ErrorNote> : <p className="text-xs text-zinc-500">Looking at what {title} still runs…</p>
  const only = p.apps.filter((a) => !a.service)
  const moved = p.apps.length - only.length
  const uncopied = notCopied(p)
  // What came from there, keeps something and has no backups here.
  const bare = p.apps.filter((a) => {
    const s = a.service && services?.find((x) => x.project === a.project && x.environment === a.environment && x.name === a.service)
    return s && (s.database ? !s.database.backup : !!s.spec.volumes?.length && !s.volume_backup)
  })
  const on = async () => {
    setError('')
    try { await api.changeOldPlatform(n.id, { do: 'on' }); reload() } catch (e) { setError(e instanceof Error ? e.message : String(e)) }
  }
  const working = { off: `Turning ${title} off…`, on: `Turning ${title} on again…`, delete: `Deleting ${title}…` }[p.doing ?? '']
  return (
    <div className="space-y-3 border-t border-line pt-4">
      <h3 className="flex items-center gap-2 font-medium text-zinc-200">{p.off ? `${title} is turned off` : `Next: turn ${title} off`}{p.off && <Pill tone="idle">{ago(p.off) === 'now' ? 'just now' : ago(p.off)}</Pill>}</h3>
      {p.failed && !busy && <ErrorNote>{p.failed}</ErrorNote>}
      {error && <ErrorNote>{error}</ErrorNote>}
      {busy ? <p role="status" className="flex items-center gap-2 text-zinc-300"><StatusDot tone="busy" />{working} This can take a few minutes.</p> : p.off ? (
        <>
          <p className="max-w-3xl text-zinc-400">Nothing of it runs, and nothing was deleted. Give it a few days. If nothing is missing by then, delete it, and this server has only DokForge.</p>
          {only.length > 0 && <><p className="text-xs text-amber-200">These ran only there, and are off now</p><Apps apps={only} /></>}
          <div className="flex flex-wrap gap-2"><Button size="sm" disabled={!n.connected} onClick={() => void on()}>Turn it on again</Button><Button size="sm" variant="danger" disabled={!n.connected} onClick={() => setAsking('delete')}>Delete {title}</Button></div>
        </>
      ) : (
        <>
          <p className="max-w-3xl text-zinc-400">{p.apps.length === 0 ? <>It runs no apps any more.</> : only.length === 0 ? <>All {many(p.apps.length, 'app and database', 'apps and databases')} it has {p.apps.length === 1 ? 'is' : 'are'} here too.</> : <>{moved} of the {p.apps.length} apps and databases it has are here too. <Link to="/move-in" className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">Move in</Link> those below that you still need.</>} Turning it off frees its memory, and you notice in time if something was still needed. It deletes nothing, and one press turns it on again.</p>
          {only.length > 0 && <><p className="text-xs text-amber-200">Only at {title}</p><Apps apps={only} tone="warn" /></>}
                    <Button size="sm" variant={only.length || uncopied.length ? 'secondary' : 'accent'} disabled={!n.connected} onClick={() => setAsking('off')}>Turn {title} off</Button>
        </>
      )}
      {asking === 'off' && <Confirm title={`Turn ${title} off?`} confirm="Turn it off" danger={only.some((a) => a.running)} onClose={() => setAsking('')}
        onConfirm={async () => { await api.changeOldPlatform(n.id, { do: 'off' }); reload() }}
        body={<div className="space-y-3">
          <p>{title} and all it still runs on this server stop. Nothing is deleted, and you can turn it on again. Your apps in DokForge keep running.</p>
          <p>Its scheduled jobs and backups stop too. {bare.length === 0 && <>See that your databases have <Link to="/everything/backups" className="text-zinc-200 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">backups here</Link>.</>}</p>
          {bare.length > 0 && <NotCopied apps={bare} label="These have no backups here yet. Give them a schedule first:" />}
          {uncopied.length > 0 && <NotCopied apps={uncopied} bad label="Their data was never copied. You can only copy it while the old ones run." />}
          {only.length > 0 && <><p className="text-amber-200">These run only there, and stop too. Look for the ones without a domain, such as bots and workers.</p><Apps apps={only} tone="warn" /></>}
        </div>} />}
      {asking === 'delete' && <Delete n={n} p={p} onClose={() => setAsking('')} onDone={reload} />}
    </div>
  )
}

const hidden = (n: Node) => `dokforge.former.${n.id}`

// FormerPanel says what was left of a platform that was deleted.
export function FormerPanel({ n }: { n: Node }) {
  const admin = useCan('admin')
  const [hide, setHide] = useState(() => localStorage.getItem(hidden(n)) === '1')
  const f = n.former
  if (!f || !admin || hide) return null
  return (
    <Panel title={`${f.title} is gone`} more={<Button size="sm" variant="ghost" onClick={() => { localStorage.setItem(hidden(n), '1'); setHide(true) }}>Hide</Button>}>
      <div className="space-y-3 px-5 py-4 text-sm text-zinc-400">
        <p>This server has only DokForge now.</p>
        {f.kept.length > 0 && <><p className="text-xs">Left on the server, as you chose or because something else uses it:</p>
          <ul className="space-y-1">{f.kept.map((k) => <li key={k} className="break-all text-xs text-zinc-300">{k}</li>)}</ul></>}
      </div>
    </Panel>
  )
}
