import { useEffect, useState } from 'react'
import { api, type BesideDomain, type Node } from '../api'
import { useCluster } from '../cluster'
import { queries } from '../live'
import { useCan } from '../me'
import { Link } from '../router'
import { Button, Confirm, ErrorNote, Pill, StatusDot, toast } from '../ui'
import { Panel } from './Server'

// Sharing a server with another platform, whose proxy hands Slipway its
// visitors until Slipway takes the ports. See
// docs/adr/0120-beside-another-platform.md.

const lookAgain = () => void queries.invalidateQueries({ queryKey: ['cluster'] })

// useWatch looks at the servers again and again while something is on its way.
function useWatch(on: boolean) {
  useEffect(() => {
    if (!on) return
    const t = window.setInterval(lookAgain, 1500)
    return () => window.clearInterval(t)
  }, [on])
}

// besideOf is the domain's place on a server that is shared, if it has one.
export function besideOf(nodes: Node[] | undefined, host: string): { node: Node; d: BesideDomain } | undefined {
  for (const node of nodes ?? []) {
    const d = !node.beside?.ports && node.beside?.domains.find((x) => x.host === host)
    if (d) return { node, d }
  }
}

// SwitchDomain has a domain's visitors come here, or go back. It is busy
// until the server says that they do.
export function SwitchDomain({ node, d }: { node: Node; d: BesideDomain }) {
  const admin = useCan('admin')
  const [want, setWant] = useState<boolean>()
  const [error, setError] = useState('')
  const waiting = want !== undefined && want !== d.here
  useWatch(waiting)
  useEffect(() => {
    if (!waiting) return
    const t = window.setTimeout(() => { setWant(undefined); setError('It has not changed yet. Look at the server’s page.') }, 45_000)
    return () => window.clearTimeout(t)
  }, [waiting])
  if (!admin || d.here && !d.switched && !waiting) return null
  const go = async (here: boolean) => {
    setError('')
    setWant(here)
    try {
      await api.switchDomain(node.id, d.host, here)
      lookAgain()
    } catch (e) {
      setWant(undefined)
      setError(e instanceof Error ? e.message : String(e))
    }
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Button size="sm" busy={waiting} aria-label={`${d.here ? 'Switch back' : 'Switch here'}: ${d.host}`} onClick={() => void go(!d.here)}>{waiting ? 'Switching…' : d.here ? 'Switch back' : 'Switch here'}</Button>
      {error && <span role="alert" className="text-xs text-rose-300">{error}</span>}
    </span>
  )
}

// StillThere tells in an app's Domains tab that the domain's visitors do not
// come here yet.
export function StillThere({ host }: { host: string }) {
  const at = besideOf(useCluster().data?.nodes, host)
  if (!at || at.d.here && !at.d.switched) return null
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-2.5 text-xs text-zinc-300">
      <span className="flex items-center gap-2"><StatusDot tone={at.d.here ? 'ok' : 'warn'} />{at.d.here ? <>Its visitors come here, through {at.node.beside!.title}’s proxy.</> : <>Its visitors still reach the app at {at.node.beside!.title}.</>}</span>
      <SwitchDomain node={at.node} d={at.d} />
    </div>
  )
}

export function BesidePanel({ n }: { n: Node }) {
  const admin = useCan('admin')
  const [asking, setAsking] = useState<'' | 'take' | 'give'>('')
  const b = n.beside
  useWatch(!!b?.moving)
  if (!b || !admin) return null
  const there = b.domains.filter((d) => !d.here)
  const lose = [...there.map((d) => d.host), ...b.others]
  const change = async (take: boolean) => {
    await api.takePorts(n.id, take)
    lookAgain()
  }
  return (
    <Panel title={`Beside ${b.title}`} more={<span className="flex items-center gap-2 text-xs text-zinc-400"><StatusDot tone={b.moving ? 'busy' : b.message ? 'bad' : 'ok'} />{b.moving ? 'Changing the ports…' : b.ports ? 'Slipway has ports 80 and 443' : `${b.title} has ports 80 and 443`}</span>}>
      <div className="space-y-4 px-5 py-4 text-sm">
        {b.message && !b.moving && <ErrorNote>{b.message}</ErrorNote>}
        {b.failed && !b.moving && <ErrorNote>The ports stayed where they were. {b.failed}</ErrorNote>}
        {b.moving ? <p className="text-zinc-300">The ports are changing hands. This page may be away for a few seconds, and comes back by itself.</p> : b.ports ? (
          <>
            <p className="max-w-3xl text-zinc-400">Visitors reach Slipway directly, and it looks after the certificates. {b.title}’s proxy is stopped. Its apps still run, but nobody reaches them by a domain. Stop what you no longer need there.</p>
            {b.others.length > 0 && <Hosts label="Nobody reaches these, which are only there" hosts={b.others} tone="warn" />}
          </>
        ) : (
          <>
            <p className="max-w-3xl text-zinc-400">{b.title}’s proxy lets everyone in, and hands Slipway the visitors of its domains. Switch a domain when its app is ready here. It takes a few seconds, and you can switch it back.</p>
            {b.domains.length > 0 && (
              <ul className="divide-y divide-line rounded-xl border border-line">
                {b.domains.map((d) => (
                  <li key={d.host} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3.5 py-2">
                    <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="min-w-0 flex-1 basis-48 break-all font-mono text-xs text-zinc-200 hover:underline">{d.host}</a>
                    {d.no_certificate && <span className="text-xs" title={`${b.title} has no certificate for it, so browsers warn. It gets one by itself once the domain leads to this server.`}><Pill tone="warn">No certificate yet</Pill></span>}
                    <span className="flex items-center gap-1.5 text-xs text-zinc-400"><StatusDot tone={d.here ? 'ok' : 'idle'} />{d.here ? 'Comes here' : `Goes to ${b.title}`}</span>
                    <SwitchDomain node={n} d={d} />
                  </li>
                ))}
              </ul>
            )}
            {b.others.length > 0 && <Hosts label={`Only at ${b.title}`} hosts={b.others} />}
          </>
        )}
        {!b.moving && (
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 border-t border-line pt-3">
            <p className="min-w-0 flex-1 basis-60 text-xs text-zinc-500">
              {b.ports ? <>Something missing? {b.title}’s proxy can start again and get the ports back.</>
                : lose.length ? <>{b.others.length > 0 && <><Link to="/move-in" className="text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">Move the rest in</Link> first. </>}When everything leads here, Slipway can take the ports itself.</>
                  : <>Everything leads here now. Slipway can take the ports, and you no longer need {b.title}.</>}
            </p>
            {b.ports ? <Button size="sm" disabled={!n.connected} onClick={() => setAsking('give')}>Give the ports back</Button>
              : <Button size="sm" variant={lose.length ? 'secondary' : 'accent'} disabled={!n.connected} onClick={() => setAsking('take')}>Take over ports 80 and 443</Button>}
          </div>
        )}
      </div>
      {asking === 'take' && (
        <Confirm title="Take over ports 80 and 443?" danger={lose.length > 0} confirm="Take them over"
          body={<div className="space-y-3">
            <p>{b.title}’s proxy stops, and Slipway lets visitors in itself, with the certificates {b.title} has. All sites on this server are away for a few seconds. If it does not work, {b.title} gets the ports back by itself.</p>
            {there.length > 0 && <Hosts tone="warn" label={`These go to ${b.title} now, and will come here`} hosts={there.map((d) => d.host)} />}
            {b.others.length > 0 && <Hosts tone="warn" label={`These are only at ${b.title}, and nobody will reach them`} hosts={b.others} />}
            <p>If you open {b.title} by a domain of its own, use the server’s IP address with port {b.platform === 'coolify' ? 8000 : 3000} from then on.</p>
          </div>}
          onConfirm={async () => { await change(true) }} onClose={() => setAsking('')} />
      )}
      {asking === 'give' && (
        <Confirm title={`Give the ports back to ${b.title}?`} confirm="Give them back"
          body={<p>{b.title}’s proxy starts again, and all sites on this server are away for a few seconds. The domains you switched still come here.</p>}
          onConfirm={async () => { await change(false) }} onClose={() => setAsking('')} />
      )}
    </Panel>
  )
}

function Hosts({ label, hosts, tone }: { label: string; hosts: string[]; tone?: 'warn' }) {
  const [all, setAll] = useState(false)
  const shown = all || hosts.length <= 6 ? hosts : hosts.slice(0, 5)
  return (
    <div>
      <div className={`text-xs ${tone ? 'text-amber-200' : 'text-zinc-500'}`}>{label}</div>
      <ul className="mt-1 flex flex-wrap gap-x-4 gap-y-1">{shown.map((h) => <li key={h} className="break-all font-mono text-xs text-zinc-200">{h}</li>)}</ul>
      {shown.length < hosts.length && <button type="button" onClick={() => setAll(true)} className="mt-1 text-xs text-accent-strong underline-offset-2 hover:underline">Show {hosts.length - shown.length} more</button>}
    </div>
  )
}

// CopyOld brings a service's data over from the app it was at the other
// platform on the same server, with one press.
export function CopyOld({ at, title, files, status, onStarted }: { at: { project: string; env: string; name: string }; title: string; files?: boolean; status?: string; onStarted: () => void }) {
  const [asking, setAsking] = useState(false)
  const what = files ? 'files' : 'data'
  return (
    <>
      {status !== 'running' && <Button size="sm" aria-label={`${status ? 'Copy again' : `Copy ${what}`}: ${at.name}`} onClick={() => setAsking(true)}>{status ? 'Copy again' : `Copy ${what}`}</Button>}
      {asking && (
        <Confirm title={`Copy the ${what} of ${at.name}?`} confirm={`Copy ${what}`}
          body={<div className="space-y-3">
            <p>{files ? <>The files {at.name} has at {title} replace those it has here. It is stopped here meanwhile. The old one is only read.</> : <>What the database has at {title} replaces what has the same name here. The old one is only read.</>}</p>
            <p>What people save there afterwards does not come along. Before you switch the domain, stop the old app and copy once more. Do not copy again after that.</p>
          </div>}
          onConfirm={async () => { await api.copyOld(at.project, at.env, at.name); toast(`Copying the ${what} of ${at.name}`); onStarted() }}
          onClose={() => setAsking(false)} />
      )}
    </>
  )
}

// useShared are the servers another platform shares.
export function useShared() {
  return (useCluster().data?.nodes ?? []).filter((n) => n.beside)
}
