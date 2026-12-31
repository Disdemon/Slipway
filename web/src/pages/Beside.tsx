import { useEffect, useState } from 'react'
import { api, type BesideDomain, type Node, type Service } from '../api'
import { healthOf, useCluster } from '../cluster'
import { queries, useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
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

const and = (all: string[]) => all.length < 2 ? all.join('') : `${all.slice(0, -1).join(', ')} and ${all.at(-1)}`
const together = (a: Service, b: Service) => a.project === b.project && a.environment === b.environment

// appOf is the app here that answers a domain. Slipway's own dashboard and
// status pages have none.
const appOf = (services: Service[] | undefined, host: string) => services?.find((s) => s.domains.some((d) => d.host === host))

// SwitchAsk says what a switch does, and what is not ready for it.
function SwitchAsk({ node, d, onConfirm, onClose }: { node: Node; d: BesideDomain; onConfirm: () => Promise<void>; onClose: () => void }) {
  const cluster = useCluster().data
  const there = node.beside!.title
  const app = appOf(cluster?.services, d.host)
  const health = app && healthOf(app, cluster!.nodes)
  // What was moved in beside it and keeps something, by how its copy went.
  const beside = app ? cluster!.services.filter((s) => together(s, app) && (s.name === app.name || s.database) && (s.database || s.spec.volumes?.length)) : []
  const names = beside.map((s) => s.name)
  const copies = useResource(['copies-of', d.host, names], () => Promise.all(beside.map(async (s) => ({ name: s.name, copy: await api.copyOf(s.project, s.environment, s.name).catch(() => undefined) }))))
  const kept = copies.data?.filter((c) => c.copy?.old) ?? []
  const empty = kept.filter((c) => c.copy?.status !== 'succeeded').map((c) => c.name)
  if (d.here) return (
    <Confirm title={`Switch ${d.host} back?`} confirm="Switch back"
      body={<p>Its visitors go to the app at {there} again, within seconds. Start that one first if you stopped it. What people saved here since the switch stays here.</p>}
      onConfirm={onConfirm} onClose={onClose} />
  )
  const down = health && health.tone !== 'ok'
  return (
    <Confirm title={`Switch ${d.host} here?`} confirm="Switch here" danger={down || empty.length > 0} disabled={beside.length > 0 && copies.loading}
      body={<div className="space-y-3">
        <p>Its visitors come to {app ? <b className="font-medium text-zinc-200">{app.name}</b> : 'Slipway'} here within seconds. You can switch it back.</p>
        {down && <p className="text-amber-200">{app!.name} is not running yet: {health.label}. Visitors would meet an error.</p>}
        {empty.length > 0 && <p className="text-amber-200">Nothing was copied from {there} yet for {and(empty)}, so visitors may find {empty.length === 1 ? 'it' : 'them'} empty.</p>}
        {kept.length > 0 && <p>Stop the app at {there} and copy once more first, or what it saved since the last copy stays behind. Apps that use the same database have to be stopped and switched together.</p>}
      </div>}
      onConfirm={onConfirm} onClose={onClose} />
  )
}

// SwitchDomain has a domain's visitors come here, or go back. It is busy
// until the server says that they do.
export function SwitchDomain({ node, d }: { node: Node; d: BesideDomain }) {
  const admin = useCan('admin')
  const [want, setWant] = useState<boolean>()
  const [asking, setAsking] = useState(false)
  const [error, setError] = useState('')
  const waiting = want !== undefined && want !== d.here
  useWatch(waiting)
  useEffect(() => {
    if (!waiting) return
    const t = window.setTimeout(() => { setWant(undefined); setError('It has not changed yet. Look at the server’s page.') }, 45_000)
    return () => window.clearTimeout(t)
  }, [waiting])
  if (!admin || d.here && !d.switched && !waiting) return null
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Button size="sm" busy={waiting} aria-label={`${d.here ? 'Switch back' : 'Switch here'}: ${d.host}`} onClick={() => { setError(''); setAsking(true) }}>{waiting ? 'Switching…' : d.here ? 'Switch back' : 'Switch here'}</Button>
      {error && <span role="alert" className="text-xs text-rose-300">{error}</span>}
      {asking && <SwitchAsk node={node} d={d} onClose={() => setAsking(false)}
        onConfirm={async () => { await api.switchDomain(node.id, d.host, !d.here); setWant(!d.here); lookAgain() }} />}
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
  const [sure, setSure] = useState(false)
  const cluster = useCluster().data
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
            <p className="max-w-3xl text-zinc-400">{b.title}’s proxy lets everyone in, and hands Slipway the visitors of its domains. Switch a domain when its app is ready here. You can switch it back.</p>
            {b.domains.length > 0 && (
              <ul className="divide-y divide-line rounded-xl border border-line">
                {b.domains.map((d) => {
                  const app = appOf(cluster?.services, d.host), health = app && healthOf(app, cluster!.nodes)
                  return (
                  <li key={d.host} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3.5 py-2">
                    <span className="min-w-0 flex-1 basis-48 space-y-0.5">
                      <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="block break-all font-mono text-xs text-zinc-200 hover:underline">{d.host}</a>
                      <span className="block text-xs text-zinc-500">{app ? <><Link to={servicePath(app.project, app.environment, app.name)} className="text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{app.name}</Link> in {app.project}{health && health.tone !== 'ok' && <span className="text-amber-200">, {(health.short ?? health.label).toLowerCase()}</span>}</> : 'Slipway’s own'}</span>
                    </span>
                    {d.no_certificate && <span className="text-xs" title={`${b.title} has no certificate for it, so browsers warn. It gets one by itself once the domain leads to this server.`}><Pill tone="warn">No certificate yet</Pill></span>}
                    <span className="flex items-center gap-1.5 text-xs text-zinc-400"><StatusDot tone={d.here ? 'ok' : 'idle'} />{d.here ? 'Comes here' : `Goes to ${b.title}`}</span>
                    <SwitchDomain node={n} d={d} />
                  </li>
                  )
                })}
              </ul>
            )}
            {b.others.length > 0 && <Hosts label={`Only at ${b.title}. Its own dashboard stays there.`} hosts={b.others} />}
          </>
        )}
        {!b.moving && (
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 border-t border-line pt-3">
            <p className="min-w-0 flex-1 basis-60 text-xs text-zinc-500">
              {b.ports ? <>Something missing? {b.title}’s proxy can start again and get the ports back.</>
                : lose.length ? <>{b.others.length > 0 && <><Link to="/move-in" className="text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">Move in</Link> what you still need from there. </>}When all your domains come here, Slipway can take the ports itself.</>
                  : <>All domains come here now, so Slipway can take the ports. Before you remove {b.title}, look whether something without a domain still runs there, such as a database.</>}
            </p>
            {b.ports ? <Button size="sm" disabled={!n.connected} onClick={() => setAsking('give')}>Give the ports back</Button>
              : <Button size="sm" variant={lose.length ? 'secondary' : 'accent'} disabled={!n.connected} onClick={() => { setSure(false); setAsking('take') }}>Take over ports 80 and 443</Button>}
          </div>
        )}
      </div>
      {asking === 'take' && (
        <Confirm title="Take over ports 80 and 443?" danger={lose.length > 0} confirm="Take them over" disabled={there.length > 0 && !sure}
          body={<div className="space-y-3">
            <p>{b.title}’s proxy stops, and Slipway lets visitors in itself, with the certificates {b.title} has. All sites on this server are away for a few seconds. If it does not work, {b.title} gets the ports back by itself. You can also give them back later.</p>
            {there.length > 0 && <>
              <Hosts tone="warn" label={`You have not switched these. They go to ${b.title} now, and all at once will come here`} hosts={there.map((d) => d.host)} />
              <label className="flex cursor-pointer items-start gap-2 text-zinc-200"><input type="checkbox" className="mt-1" checked={sure} onChange={(e) => setSure(e.target.checked)} />Their apps are ready here, and their data is copied</label>
            </>}
            {b.others.length > 0 && <Hosts tone="warn" label={`These are only at ${b.title}, and nobody will reach them`} hosts={b.others} />}
            <p>{b.title}’s own dashboard then answers only at the server’s IP address, port {b.platform === 'coolify' ? 8000 : 3000}. Look now whether it opens there: a firewall may be in the way.</p>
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
  const cluster = useCluster().data
  const what = files ? 'files' : 'data'
  // Those that visitors come to here already, and that may use this.
  const live = (cluster?.services ?? []).filter((s) => s.project === at.project && s.environment === at.env && (!files || s.name === at.name) &&
    s.domains.some((d) => besideOf(cluster?.nodes, d.host)?.d.here || cluster?.nodes.some((n) => n.beside?.ports))).map((s) => s.name)
  return (
    <>
      {status !== 'running' && <Button size="sm" aria-label={`${status ? 'Copy again' : `Copy ${what}`}: ${at.name}`} onClick={() => setAsking(true)}>{status ? 'Copy again' : `Copy ${what}`}</Button>}
      {asking && (
        <Confirm title={`Copy the ${what} of ${at.name}?`} confirm={live.length ? 'Replace it all the same' : `Copy ${what}`} danger={live.length > 0}
          body={<div className="space-y-3">
            <p>{files ? <>The files {at.name} has at {title} replace those it has here. It is stopped here meanwhile. The old one is only read.</> : <>What the database has at {title} replaces what has the same name here. The old one is only read.</>}</p>
            {live.length > 0 ? <p className="text-rose-300">Visitors come to {and(live)} here already. {files ? '' : live.length === 1 ? 'If it uses this database, ' : 'If they use this database, '}{files ? 'What' : 'what'} was saved here since the last copy is lost.</p>
              : <p>What people save there afterwards does not come along. Before you switch the domain, stop the old app and copy once more.</p>}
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
