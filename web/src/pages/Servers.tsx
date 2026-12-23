import { useState } from 'react'
import { api, type JoinToken, type Node } from '../api'
import { useCluster, healthOf, kindOf } from '../cluster'
import { NodeMetrics } from './Metrics'
import { useCan } from '../me'
import { Link, label, servicePath } from '../router'
import { Button, Code, Confirm, CopyButton, ErrorNote, Icon, Pill, Status, StatusDot, Time } from '../ui'
import { CreateServer, PendingServers, money } from './Provisioning'

const gib = (b: number) => `${Math.round((b / (1 << 30)) * 10) / 10} GiB`

// size says a number of bytes for people.
const size = (b: number) =>
  b >= 1 << 30 ? gib(b) : b >= 1 << 20 ? `${Math.round(b / (1 << 20))} MiB` : b >= 1 << 10 ? `${Math.round(b / (1 << 10))} KiB` : `${b} bytes`

// Capacity shows how much of a server's memory is in use and reserved, and
// warns when it promises more than it has (ADR-059).
function Capacity({ n }: { n: Node }) {
  const c = n.capacity
  if (!c) return null
  const share = c.memory_used / c.memory_total
  const facts = [
    `Services may use ${size(c.memory_for_apps)}`,
    c.memory_reserved > 0 && `${size(c.memory_reserved)} reserved`,
    c.cpu_reserved_millis > 0 && `${c.cpu_reserved_millis / 1000} of ${c.cpus} cores reserved`,
    c.unlimited > 0 && (c.unlimited === c.services ? 'no service has a memory limit' : `${c.unlimited} of ${c.services} services without a memory limit`),
  ].filter(Boolean)
  return (
    <div className="col-span-2 sm:col-span-4">
      <dt className="text-xs text-zinc-500">Memory</dt>
      <dd>
        <span className="tabular-nums text-zinc-300">{size(c.memory_used)} of {size(c.memory_total)} in use</span>
        <div className="mt-2 h-1.5 overflow-hidden rounded-full bg-raised" role="meter" aria-label="Memory in use" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(share * 100)}>
          <div className={`h-full rounded-full ${share > 0.9 ? 'bg-rose-500' : share > 0.75 ? 'bg-amber-500' : 'bg-accent'}`} style={{ width: `${Math.min(100, share * 100)}%` }} />
        </div>
        <p className="mt-2 text-xs text-zinc-500">{facts.join(' · ')}</p>
        {c.warning && <p className="mt-1 text-xs text-amber-300">{c.warning}</p>}
        {c.note && <p className="mt-1 text-xs text-zinc-500">{c.note}</p>}
      </dd>
    </div>
  )
}

const triggers = { daily: 'daily', disk: 'disk over 80%', request: 'on request' }

// Cleanup shows a server's last image cleanup, and starts one (ADR-025).
function Cleanup({ n }: { n: Node }) {
  const admin = useCan('admin')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const c = n.last_cleanup
  // A cleanup that deleted nothing and has an error could not run at all.
  const failed = !!c?.error && c.images_removed === 0
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await api.pruneNode(n.id)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="col-span-2 sm:col-span-4">
      <dt className="text-xs text-zinc-500">Old images</dt>
      <dd className="flex items-center gap-3">
        <span className="min-w-0 flex-1 text-zinc-300">
          {c ? (
            <>
              {failed ? 'Last cleanup failed' : c.images_removed === 0 ? 'Nothing to delete' : `Freed ${size(c.bytes_freed)} (${c.images_removed} image${c.images_removed === 1 ? '' : 's'})`}
              <span className="text-zinc-500"> · <Time iso={c.at} />{c.trigger && ` · ${triggers[c.trigger]}`}</span>
            </>
          ) : <span className="text-zinc-400">Cleaned up daily, and when the disk passes 80%</span>}
        </span>
        {admin && (
          <Button size="sm" busy={busy} disabled={!n.connected} onClick={run} title={n.connected ? 'Delete the images no service needs now' : 'The server is not connected'}>
            <Icon name="disk" className="size-3.5" /> Clean up now
          </Button>
        )}
      </dd>
      {(error || c?.error) && <div className="mt-2"><ErrorNote>{error || (failed ? c?.error : `Some images could not be deleted: ${c?.error}`)}</ErrorNote></div>}
    </div>
  )
}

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

export function Servers() {
  const { data, error } = useCluster()
  const [charts, setCharts] = useState<Record<string, boolean>>({})
  const [creating, setCreating] = useState(false)
  const [removing, setRemoving] = useState<Node | null>(null)
  const [keep, setKeep] = useState(false)
  const admin = useCan('admin')
  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <div className="p-10 text-sm text-zinc-500">Loading…</div>
  const { nodes, services } = data
  return (
    <div className="mx-auto max-w-6xl px-8 py-10">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Servers</h1>
          <p className="mt-1 text-sm text-zinc-400">Where your apps run. They keep running even when this dashboard is down.</p>
        </div>
        {admin && <Button variant="accent" onClick={() => setCreating(true)}><Icon name="plus" className="size-3.5" /> Create server</Button>}
      </div>

      <div className="mt-8 grid items-start gap-5 lg:grid-cols-2">
        {nodes.map((n) => {
          // The hungriest first, so what fills a server is easy to find.
          const here = services.filter((s) => s.node_id === n.id).sort((a, b) => (b.in_use?.memory ?? 0) - (a.in_use?.memory ?? 0))
          return (
            <section key={n.id} className="overflow-hidden rounded-2xl border border-line bg-panel">
              <header className="flex flex-wrap items-center gap-3 border-b border-line px-5 py-4">
                <span className="grid size-10 place-items-center rounded-xl bg-raised text-zinc-300 ring-1 ring-line"><Icon name="server" className="size-5" /></span>
                <div className="min-w-0 flex-1 max-sm:basis-48">
                  <div className="flex items-center gap-2">
                    <span className="truncate font-semibold">{n.hostname}</span>
                    {n.builder && <Pill tone="accent">builder</Pill>}
                    {n.cloud && <Pill>{n.cloud.provider}</Pill>}
                  </div>
                  <div className="truncate font-mono text-[11px] text-zinc-500">{n.id}</div>
                </div>
                <Status tone={n.connected ? 'ok' : 'warn'}>{n.connected ? 'Connected' : <>Last seen <Time iso={n.last_seen} /></>}</Status>
              </header>
              <dl className="grid grid-cols-2 gap-x-6 gap-y-3 px-5 py-4 text-sm sm:grid-cols-4">
                <div><dt className="text-xs text-zinc-500">Platform</dt><dd>{n.os}/{n.arch}</dd></div>
                <div><dt className="text-xs text-zinc-500">Agent</dt><dd className="font-mono text-xs leading-5">{n.agent_version}</dd></div>
                <div>
                  <dt className="text-xs text-zinc-500">Edge proxy</dt>
                  <dd>{n.proxy ? <Status tone={n.proxy.state === 'running' ? 'ok' : n.proxy.state === 'failed' ? 'bad' : 'busy'}>{n.proxy.state}</Status> : '—'}</dd>
                </div>
                <div><dt className="text-xs text-zinc-500">Joined</dt><dd><Time iso={n.enrolled_at} /></dd></div>
                <Capacity n={n} />
                {n.cloud && (
                  <div className="col-span-2 sm:col-span-4">
                    <dt className="text-xs text-zinc-500">Cloud server</dt>
                    <dd className="text-zinc-300">{n.cloud.size} in {n.cloud.region} · {money(n.cloud.monthly, n.cloud.currency)} a month
                      {n.cloud.ipv4 && <span className="font-mono text-xs text-zinc-500"> · {n.cloud.ipv4}</span>}</dd>
                  </div>
                )}
                <div className="col-span-2 sm:col-span-4">
                  <dt className="text-xs text-zinc-500">Builds</dt>
                  <dd>{n.builder
                    ? `${n.builder.cpu_millis ? n.builder.cpu_millis / 1000 + ' CPU' : 'half the cores'}, ${n.builder.memory_bytes ? gib(n.builder.memory_bytes) : 'half the memory'}`
                    : <span className="text-zinc-400">Not a builder: <Code>slip nodes builder {n.id}</Code></span>}</dd>
                </div>
                <Cleanup n={n} />
              </dl>
              {n.proxy?.message && <div className="mx-5 mb-4"><ErrorNote>{n.proxy.message}</ErrorNote></div>}
              <div className="border-t border-line px-5 py-3">
                <div className="mb-2 flex items-center text-xs text-zinc-500">
                  {here.length} service{here.length === 1 ? '' : 's'}
                  <button type="button" aria-expanded={!!charts[n.id]} onClick={() => setCharts((c) => ({ ...c, [n.id]: !c[n.id] }))}
                    className="ml-auto flex items-center gap-1 text-zinc-400 hover:text-zinc-100">
                    <Icon name="chart" className="size-3.5" /> {charts[n.id] ? 'Hide metrics' : 'Metrics'}
                  </button>
                  {admin && (
                    <button type="button" onClick={() => { setKeep(false); setRemoving(n) }} className="ml-3 flex items-center gap-1 text-zinc-400 hover:text-rose-300">
                      <Icon name="trash" className="size-3.5" /> Remove
                    </button>
                  )}
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {here.map((s) => {
                    const k = kindOf(s)
                    return (
                      <Link key={s.id} to={servicePath(s.project, s.environment, s.name)}
                        className="flex items-center gap-1.5 rounded-lg border border-line bg-canvas px-2 py-1 text-xs text-zinc-300 hover:border-line-strong">
                        <StatusDot tone={healthOf(s, nodes).tone} />
                        <Icon name={k.icon} className="size-3 text-zinc-500" />
                        {label(s)}
                        {s.in_use && (
                          <span className={`tabular-nums ${s.spec.memory_bytes && s.in_use.memory > 0.9 * s.spec.memory_bytes ? 'text-amber-300' : 'text-zinc-500'}`}>
                            {size(s.in_use.memory)}{s.spec.memory_bytes ? ` of ${size(s.spec.memory_bytes)}` : ''}
                          </span>
                        )}
                        {n.capacity?.warning && s.spec.memory_reserved_bytes ? <span className="tabular-nums text-amber-300">reserves {size(s.spec.memory_reserved_bytes)}</span> : null}
                      </Link>
                    )
                  })}
                </div>
              </div>
              {charts[n.id] && <NodeMetrics id={n.id} />}
            </section>
          )
        })}
        <PendingServers admin={admin} />
        {admin && <section className="flex flex-col justify-center gap-3 rounded-2xl border border-dashed border-line-strong p-6 text-sm text-zinc-400">
          <div className="flex items-center gap-2 font-medium text-zinc-200"><Icon name="plus" /> Add a server you have</div>
          <p>Run one command on it, as root. It installs Docker and Slipway’s agent, and the server shows up here.
            Or <button type="button" onClick={() => setCreating(true)} className="text-zinc-200 underline">create one</button> at Hetzner or DigitalOcean.</p>
          <JoinCommand />
        </section>}
      </div>
      {creating && <CreateServer onClose={() => setCreating(false)} />}
      {removing && (
        <Confirm title={`Remove ${removing.hostname}?`} danger confirm={removing.cloud && !keep ? 'Remove and destroy' : 'Remove'}
          body={
            <div className="space-y-3">
              <p>Its services move to other servers, and it can no longer connect.</p>
              {removing.cloud && (
                <>
                  {!keep && <p className="text-rose-200">Slipway made this server, so it then destroys it at {removing.cloud.provider}, with its disk, once its services run elsewhere.</p>}
                  <label className="flex items-center gap-2 text-zinc-300">
                    <input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} />
                    Keep it running at {removing.cloud.provider}
                  </label>
                </>
              )}
            </div>
          }
          onConfirm={() => api.removeNode(removing.id, keep)}
          onClose={() => setRemoving(null)} />
      )}
    </div>
  )
}
