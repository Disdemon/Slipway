import { useState } from 'react'
import { api, type JoinToken, type Node, type Service } from '../api'
import { plural, runsOn, useCluster } from '../cluster'
import { useCan } from '../me'
import { Link, serverPath } from '../router'
import { Button, CopyButton, ErrorNote, Icon, Loading, Page, Pill, Status, Time } from '../ui'
import { useWanted } from '../wanted'
import { CreateServer, PendingServers } from './Provisioning'
import { providerName, remarks, size } from './Server'

// JoinCommand makes a one-time token and shows the command that uses it.
function JoinCommand() {
  const [token, setToken] = useState<JoinToken | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const make = async () => {
    setBusy(true)
    setError('')
    try {
      setToken(await api.createJoinToken())
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-2">
      {token && (
        <>
          <div className="flex items-start gap-1 rounded-lg border border-line bg-canvas py-2 pl-3 pr-1">
            <code className="min-w-0 flex-1 break-all font-mono text-xs text-zinc-200">{token.install_command}</code>
            <CopyButton text={token.install_command} />
          </div>
          <p className="text-xs text-zinc-500">It works once, and expires <Time iso={token.expires_at} />. Keep it to yourself: whoever runs it joins a server to yours.</p>
        </>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
      <Button size="sm" variant={token ? 'ghost' : 'secondary'} busy={busy} onClick={make}>{token ? 'Get another command' : 'Get the command'}</Button>
    </div>
  )
}

// Load is how much of something a server uses now.
function Load({ what, share, detail }: { what: string; share: number; detail: string }) {
  const n = Math.round(share * 100)
  return (
    <span className="min-w-0" title={detail}>
      <span className="flex items-baseline justify-between gap-2 text-xs">
        <span className="text-zinc-500">{what}</span>
        <span className="tabular-nums text-zinc-300">{n}%</span>
      </span>
      <span className="mt-1.5 block h-1.5 overflow-hidden rounded-full bg-raised" role="meter" aria-label={what} aria-valuemin={0} aria-valuemax={100} aria-valuenow={n}>
        <span className={`block h-full rounded-full ${share > 0.9 ? 'bg-rose-500' : 'bg-(--chart-1)'}`} style={{ width: `${Math.min(100, Math.max(1, n))}%` }} />
      </span>
    </span>
  )
}

// updateState says in a few words how current a server's system is.
function updateState(n: Node): { tone?: 'warn' | 'busy'; say: string } | null {
  const y = n.system
  if (!n.connected || !y || y.unsupported) return null
  if (y.installing) return { tone: 'busy', say: 'Installing updates' }
  if (y.restart_required) return { tone: 'warn', say: 'Needs a restart' }
  if (y.security) return { tone: 'warn', say: plural(y.security, 'security update') }
  if (y.updates) return { say: plural(y.updates, 'update') }
  return { say: y.checked_at ? 'System up to date' : 'Updates not checked yet' }
}

function ServerCard({ n, here, notes }: { n: Node; here: Service[]; notes: { bad: boolean; say: string }[] }) {
  const c = n.capacity
  const u = updateState(n)
  const bad = notes.filter((x) => x.bad)
  return (
    <Link to={serverPath(n.id)} className={`flex flex-col rounded-2xl border bg-panel p-5 transition-colors hover:bg-raised/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${bad.length ? 'border-rose-500/40 hover:border-rose-500/60' : 'border-line hover:border-line-strong'}`}>
      <span className="flex items-start gap-3">
        <span className="grid size-10 shrink-0 place-items-center rounded-xl bg-raised text-zinc-300 ring-1 ring-line"><Icon name="server" className="size-5" /></span>
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
            <span className="min-w-0 truncate font-semibold">{n.hostname}</span>
            <span className="flex min-w-0 text-xs sm:ml-auto"><Status tone={n.connected ? 'ok' : 'bad'}>{n.connected ? 'Connected' : <>Not connected, last seen <Time iso={n.last_seen} /></>}</Status></span>
          </span>
          <span className="mt-0.5 block text-xs text-zinc-500">
            {[n.system?.name || `${n.os}/${n.arch}`, c && plural(c.cpus, 'core'), c && size(c.memory_total), n.cloud && providerName(n.cloud.provider)].filter(Boolean).join(' · ')}
          </span>
        </span>
      </span>
      {c && n.connected && (
        <span className="mt-5 grid grid-cols-3 gap-5">
          <Load what="CPU" share={c.cpu_percent / 100} detail={`Of ${plural(c.cpus, 'core')}`} />
          <Load what="Memory" share={c.memory_used / c.memory_total} detail={`${size(c.memory_used)} of ${size(c.memory_total)}`} />
          {c.disk_total > 0 && <Load what="Disk" share={c.disk_used / c.disk_total} detail={`${size(c.disk_used)} of ${size(c.disk_total)}`} />}
        </span>
      )}
      <span className="mt-auto pt-5">
        <span className="flex flex-wrap items-center gap-x-2 gap-y-1.5 border-t border-line pt-4 text-xs text-zinc-500">
          <span>{plural(here.length, 'app')}{n.builder && ' · builds apps'}</span>
          {n.connected && bad.map((x) => <Status key={x.say} tone="bad"><span className="inline-block first-letter:uppercase">{x.say}</span></Status>)}
          <span className="ml-auto">{u && (u.tone ? <Pill tone={u.tone}>{u.say}</Pill> : u.say)}</span>
        </span>
      </span>
    </Link>
  )
}

export function Servers() {
  const { data, error } = useCluster()
  const [creating, setCreating] = useState(false)
  useWanted('/servers', { server: () => setCreating(true) })
  const admin = useCan('admin')
  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <Loading className="p-10" />
  const { nodes, services } = data
  // Those in trouble come first, then those with something to do.
  const rank = (notes: { bad: boolean }[]) => (notes.some((x) => x.bad) ? 2 : notes.length ? 1 : 0)
  const list = nodes.map((n) => {
    const here = runsOn(n.id, services)
    return { n, here, notes: remarks(n, here, nodes) }
  }).sort((a, b) => rank(b.notes) - rank(a.notes))
  const bad = list.filter((x) => rank(x.notes) === 2).length
  const due = nodes.filter((n) => updateState(n)?.tone === 'warn').length
  const verdict = [bad > 0 && `${plural(bad, 'server')} in trouble`, due > 0 && `${due} to update or restart`].filter(Boolean)
  return (
    <Page title="Servers" about={nodes.length > 1 && verdict.length > 0 ? verdict.join(' · ') : 'Where your apps run. They keep running even when this dashboard is down.'}
      actions={admin && <Button variant="accent" onClick={() => setCreating(true)}><Icon name="plus" /> Create server</Button>}>
      <div className="grid gap-4 [grid-template-columns:repeat(auto-fit,minmax(min(100%,30rem),1fr))]">
        {list.map((x) => <ServerCard key={x.n.id} {...x} />)}
        <PendingServers admin={admin} />
        {admin && <section className="flex flex-col justify-center gap-3 rounded-2xl border border-dashed border-line-strong p-6 text-sm text-zinc-400">
          <div className="flex items-center gap-2 font-medium text-zinc-200"><Icon name="plus" /> Add a server you have</div>
          <p>Run one command on it, as root. It installs Docker and DokForge’s agent, and the server shows up here.
            Or <button type="button" onClick={() => setCreating(true)} className="text-zinc-200 underline">create one</button> at Hetzner or DigitalOcean.</p>
          <JoinCommand />
        </section>}
      </div>
      {creating && <CreateServer onClose={() => setCreating(false)} />}
    </Page>
  )
}
