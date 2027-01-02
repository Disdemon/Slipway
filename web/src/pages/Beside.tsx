import { useEffect, useState, type ReactNode } from 'react'
import { api, type BesideDomain, type Node, type Service } from '../api'
import { healthOf, useCluster } from '../cluster'
import { queries, useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
import { ago, Button, Confirm, ErrorNote, Pill, StatusDot, toast } from '../ui'
import { Doing, Ended, goesOn, groupOf, Groups, MoveOver, useOldGroups } from './MoveOver'
import { NotCopied, notCopied, OldPlatformSteps } from './OldPlatform'
import { Panel } from './Server'

// Sharing a server with another platform, whose proxy hands DokForge its
// visitors until DokForge takes the ports. See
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

// appOf is the app here that answers a domain. DokForge's own dashboard and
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
  const since = kept.map((c) => c.copy?.status === 'succeeded' ? c.copy.finished_at ?? '' : '').filter(Boolean).sort()[0]
  // Whether the old app runs, again and again: it is stopped or started in
  // another window while this one is open.
  const [look, setLook] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => setLook((n) => n + 1), 4000)
    return () => window.clearInterval(t)
  }, [])
  const theirs = useResource(['old-platform', node.id, String(!!node.beside!.off)], () => api.oldPlatform(node.id), { again: look }).data
    ?.apps.filter((a) => app && a.project === app.project && a.environment === app.environment && a.service === app.name) ?? []
  const runs = theirs.some((a) => a.running)
  if (d.here) return (
    <Confirm title={`Switch ${d.host} back?`} confirm="Switch back"
      body={<div className="space-y-3"><p>Its visitors go to the app at {there} again, within seconds. Start that one first if you stopped it. Whatever was saved here since the switch stays here: the old app will not have it.</p>{theirs.length > 0 && !runs && <p className="text-amber-200">The app at {there} does not run now, so visitors would meet an error.</p>}</div>}
      onConfirm={onConfirm} onClose={onClose} />
  )
  const down = health && health.tone !== 'ok'
  const paths = node.beside!.lost_paths?.filter((p) => p.startsWith(`${d.host}/`)) ?? []
  return (
    <Confirm title={`Switch ${d.host} here?`} confirm="Switch here" danger={down || empty.length > 0 || runs && kept.length > 0} disabled={beside.length > 0 && copies.loading}
      body={<div className="space-y-3">
        <p>Its visitors come to {app ? <b className="font-medium text-zinc-200">{app.name}</b> : 'DokForge'} here within seconds. You can switch it back, but the old app will not have what is saved here in the meantime.</p>
        {down && <p className="text-amber-200">{app!.name} is not running yet: {health.label}. Visitors would meet an error.</p>}
        {paths.length > 0 && <p className="text-amber-200">Another app at {there} answers {and(paths)}. The whole domain comes here, so nobody reaches that app any more. Move it in first, and give it that path of the domain.</p>}
        {empty.length > 0 && <p className="text-amber-200">Nothing was copied from {there} yet for {and(empty)}, so visitors may find {empty.length === 1 ? 'it' : 'them'} empty.</p>}
        {kept.length > 0 && <>
          {runs ? <p className="text-amber-200">The app at {there} still runs, and what it saves after the last copy stays behind. {theirs.some((a) => a.part) ? <>It is in a Compose file, which {there} stops as a whole, with its database. So stop only its container, on the server, with <code className="rounded bg-zinc-800 px-1 py-0.5 font-mono text-xs text-zinc-200">docker stop</code>.</> : <>Stop it there, but leave its database running.</>} Then copy once more, and switch.{since && <> The last copy was {ago(since)}.</>}</p>
            : theirs.length > 0 ? since && <p>The app at {there} is stopped, and the last copy was {ago(since)}. If it still ran then, copy once more first.</p>
              : <p>Stop the app at {there} and copy once more first, or what it saved since the last copy stays behind.</p>}
          <p>Apps that use the same database have to be stopped and switched together.</p>
        </>}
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
  const cluster = useCluster().data
  const app = appOf(cluster?.services, d.host)
  const starting = !d.here && !!app && healthOf(app, cluster!.nodes).tone === 'busy'
  useWatch(waiting)
  useEffect(() => {
    if (!waiting) return
    const t = window.setTimeout(() => { setWant(undefined); setError('It has not changed yet. Look at the server’s page.') }, 45_000)
    return () => window.clearTimeout(t)
  }, [waiting])
  if (!admin || d.here && !d.switched && !waiting) return null
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Button size="sm" busy={waiting} disabled={starting} title={starting ? 'Its app is still starting here' : undefined} aria-label={`${d.here ? 'Switch back' : 'Switch here'}: ${d.host}`} onClick={() => { setError(''); setAsking(true) }}>{waiting ? 'Switching…' : d.here ? 'Switch back' : 'Switch here'}</Button>
      {error && <span role="alert" className="text-xs text-rose-300">{error}</span>}
      {asking && <SwitchAsk node={node} d={d} onClose={() => setAsking(false)}
        onConfirm={async () => { await api.switchDomain(node.id, d.host, !d.here); setWant(!d.here); lookAgain() }} />}
    </span>
  )
}

// Lead is the way for a domain to come here, or to go back: its app moves over
// with all that it uses, unless only the domain can.
export function Lead({ node, d }: { node: Node; d: BesideDomain }) {
  const services = useCluster().data?.services
  const app = appOf(services, d.host)
  const g = app && groupOf(useOldGroups(node), app)
  // Once one of its domains was switched by itself, the others are too.
  const some = !!g && node.beside!.domains.some((x) => x.here && g.services.some((s) => s.name === appOf(services, x.host)?.name))
  if (!g || !goesOn(g.move) && (d.here ? g.move?.status !== 'done' || !g.move.hosts.includes(d.host) : some)) return <SwitchDomain node={node} d={d} />
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      {goesOn(g.move) && <Doing m={g.move!} there={node.beside!.title} />}
      <MoveOver node={node} g={g} name={app!.name} />
      <Ended g={g} there={node.beside!.title} />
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
      <Lead node={at.node} d={at.d} />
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
  const groups = useOldGroups(n)
  const old = useResource(['old-platform', n.id, String(!!b?.off)], () => admin && n.beside ? api.oldPlatform(n.id) : Promise.resolve(undefined)).data
  if (!b || !admin) return null
  const there = b.domains.filter((d) => !d.here)
  const empty = notCopied(old)
  const starting = there.map((d) => d.host).filter((h) => { const s = appOf(cluster?.services, h); return s && healthOf(s, cluster!.nodes).tone !== 'ok' })
  const lose = [...there.map((d) => d.host), ...b.others]
  const change = async (take: boolean) => {
    await api.takePorts(n.id, take)
    lookAgain()
  }
  return (
    <Panel title={`Beside ${b.title}`} more={<span className="flex items-center gap-2 text-xs text-zinc-400"><StatusDot tone={b.moving ? 'busy' : b.message ? 'bad' : 'ok'} />{b.moving ? 'Changing the ports…' : b.ports ? 'DokForge has ports 80 and 443' : `${b.title} has ports 80 and 443`}</span>}>
      <div className="space-y-4 px-5 py-4 text-sm">
        {b.message && !b.moving && <ErrorNote>{b.message}</ErrorNote>}
        {b.failed && !b.moving && <ErrorNote>The ports stayed where they were. {b.failed}</ErrorNote>}
        {b.moving ? <p className="text-zinc-300">The ports are changing hands. This page may be away for a few seconds, and comes back by itself.</p> : b.ports ? (
          <>
            {!b.off && empty.length > 0 && (
              <div role="alert" className="rounded-xl border border-rose-500/30 bg-rose-500/5 px-3.5 py-3">
                <NotCopied apps={empty} bad label={`Visitors come here now, but the data of these was never copied from ${b.title}`} />
                <p className="mt-2 max-w-3xl text-xs text-zinc-300">What people save goes into the new ones, which started empty. Copy the data now, in each one’s own page, or give the ports back first. A copy replaces what was saved here until then.</p>
              </div>
            )}
            <p className="max-w-3xl text-zinc-400">Visitors reach DokForge directly, and it looks after the certificates. {b.title}’s proxy is stopped.{!b.off && ' Its apps still run, but nobody reaches them by a domain.'}</p>
            {b.others.length > 0 && <Hosts label="Nobody reaches these, which are only there" hosts={b.others} tone="warn" />}
            <OldPlatformSteps n={n} />
          </>
        ) : (
          <>
            <p className="max-w-3xl text-zinc-400">All visitors still arrive at {b.title}’s proxy, which passes them on to DokForge for the domains that lead here. {groups.length > 0 ? 'Try each app here first, then move it over: that stops the old one, copies its data and switches its domains. If anything fails, the old one runs again.' : 'Switch a domain when its app runs here and its data is copied. You can switch it back, but the old app will not have what was saved here in the meantime.'}</p>
            <Groups node={n} groups={groups} />
            {b.domains.length > 0 && (
              <Domains fold={groups.length > 0}><ul className="divide-y divide-line rounded-xl border border-line">
                {b.domains.map((d) => {
                  const app = appOf(cluster?.services, d.host), health = app && healthOf(app, cluster!.nodes)
                  const without = app ? empty.filter((a) => a.project === app.project && a.environment === app.environment && (a.service === app.name || cluster!.services.some((s) => together(s, app) && s.name === a.service && s.database))) : []
                  return (
                  <li key={d.host} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3.5 py-2">
                    <span className="min-w-0 flex-1 basis-48 space-y-0.5">
                      <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="block break-all font-mono text-xs text-zinc-200 hover:underline">{d.host}</a>
                      <span className="block text-xs text-zinc-500">{app ? <><Link to={servicePath(app.project, app.environment, app.name)} className="text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">{app.name}</Link> in {app.project}{health && health.tone !== 'ok' && <span className="text-amber-200">, {(health.short ?? health.label).toLowerCase()}</span>}{without.length > 0 && <span className="block text-amber-200">Not copied yet: {without.map((a) => a.service).join(', ')}</span>}</> : 'DokForge’s own'}</span>
                    </span>
                    {d.no_certificate && <span className="text-xs" title={`${b.title} has no certificate for it, so browsers warn. It gets one by itself once the domain leads to this server.`}><Pill tone="warn">No certificate yet</Pill></span>}
                    <span className="flex items-center gap-1.5 text-xs text-zinc-400"><StatusDot tone={d.here ? 'ok' : 'idle'} />Goes to {d.here ? 'DokForge' : b.title}</span>
                    <SwitchDomain node={n} d={d} />
                  </li>
                  )
                })}
              </ul></Domains>
            )}
            {b.others.length > 0 && <Hosts label={`Only at ${b.title}. Its own dashboard stays there.`} hosts={b.others} />}
          </>
        )}
        {!b.moving && !b.off && (
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 border-t border-line pt-3">
            <p className="min-w-0 flex-1 basis-60 text-xs text-zinc-500">
              {b.ports ? <>Something missing? {b.title}’s proxy can start again and get the ports back. Its apps will not have what was saved here in the meantime.</>
                : lose.length ? <>{b.others.length > 0 && <><Link to="/move-in" className="text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:decoration-current">Move in</Link> what you still need from there. </>}When all your domains come here, DokForge can take the ports itself.</>
                  : <>All domains come here now, so DokForge can take the ports. After that it can turn {b.title} off, and delete it.</>}
            </p>
            {b.ports ? <Button size="sm" disabled={!n.connected} onClick={() => setAsking('give')}>Give the ports back</Button>
              : <Button size="sm" variant={lose.length ? 'secondary' : 'accent'} disabled={!n.connected} onClick={() => { setSure(false); setAsking('take') }}>Take over ports 80 and 443</Button>}
          </div>
        )}
      </div>
      {asking === 'take' && (
        <Confirm title="Take over ports 80 and 443?" danger={lose.length > 0} confirm="Take them over" disabled={(there.length > 0 || empty.length > 0) && !sure}
          body={<div className="space-y-3">
            <p>{b.title}’s proxy stops, and DokForge lets visitors in itself, with the certificates {b.title} has. All sites on this server are away for a few seconds. If DokForge cannot start on them, {b.title} gets the ports back by itself. Look at your sites yourself afterwards: you can give the ports back at any time.</p>
            {there.length > 0 && <>
              <Hosts tone="warn" label={`You have not switched these. They go to ${b.title} now, and all at once will come here`} hosts={there.map((d) => d.host)} />
            </>}
            {starting.length > 0 && <Hosts tone="warn" label="Their apps do not run here yet, so visitors meet an error" hosts={starting} />}
            {empty.length > 0 && <NotCopied apps={empty} bad label={`Never copied from ${b.title}, so visitors find them empty`} />}
            {(there.length > 0 || empty.length > 0) && <label className="flex cursor-pointer items-start gap-2 text-zinc-200"><input type="checkbox" className="mt-1" checked={sure} onChange={(e) => setSure(e.target.checked)} />{empty.length > 0 ? 'Go on without that data' : starting.length > 0 ? 'Go on although not all of them run' : 'I tried them here, and their newest data is copied'}</label>}
            {b.others.length > 0 && <Hosts tone="warn" label={`These are only at ${b.title}, and nobody will reach them`} hosts={b.others} />}
            {!!b.lost_paths?.length && <Hosts tone="warn" label="Other apps there answer these, and nobody will reach them" hosts={b.lost_paths} />}
            {!!b.also_lost?.length && <Hosts tone="warn" label={`${b.title}’s proxy does this too, and DokForge’s will not`} hosts={b.also_lost} />}
            {!!b.plain_http?.length && <Hosts tone="warn" label="These have no HTTPS there. DokForge sends their visitors on to HTTPS. If Cloudflare is in front, set its SSL mode to Full first, or they go round in circles" hosts={b.plain_http} />}
            {!!b.new_certificates?.length && <Hosts label="These get a new certificate, which takes a minute and needs the domain to lead to this server" hosts={b.new_certificates} />}
            <p>{b.title}’s own dashboard then answers only at the server’s IP address, port {b.platform === 'coolify' ? 8000 : 3000}, without HTTPS. Look now whether it opens there: a firewall may be in the way.</p>
            <p>Should this dashboard not come back, run <code className="rounded bg-zinc-800 px-1 py-0.5 font-mono text-xs text-zinc-200">sudo dok-agent ports back</code> on the server.</p>
          </div>}
          onConfirm={async () => { await change(true) }} onClose={() => setAsking('')} />
      )}
      {asking === 'give' && (
        <Confirm title={`Give the ports back to ${b.title}?`} confirm="Give them back"
          body={<p>{b.title}’s proxy starts again, and all sites on this server are away for a few seconds. The domains you switched still come here. For the others, the old apps answer again, without what was saved here in the meantime.</p>}
          onConfirm={async () => { await change(false) }} onClose={() => setAsking('')} />
      )}
    </Panel>
  )
}

// Domains are folded away where apps move over as a whole.
function Domains({ fold, children }: { fold: boolean; children: ReactNode }) {
  if (!fold) return children
  return (
    <details>
      <summary className="w-fit cursor-pointer text-xs text-zinc-300 hover:text-zinc-100">Switch single domains yourself</summary>
      <p className="mb-2 mt-2 max-w-3xl text-xs text-zinc-500">This stops nothing and copies nothing. Stop the old app and copy once more first, or what people save there last is lost.</p>
      {children}
    </details>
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
