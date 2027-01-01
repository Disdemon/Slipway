import { useEffect, useState, type ReactNode } from 'react'
import { api, type Node, type NodeSystemDetails, type Service } from '../api'
import { healthOf, inTrouble, plural, runsOn, useCluster } from '../cluster'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { Link, navigate, servicePath } from '../router'
import { Button, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Loading, Menu, MenuItem, Modal, Page, Pill, Status, StatusDot, Time, toast, Switch } from '../ui'
import { NodeMetrics } from './Metrics'
import { money } from './Provisioning'
import { BesidePanel } from './Beside'
import { FormerPanel } from './OldPlatform'
import { TunnelPanel } from './Tunnel'

const GIB = 1 << 30
const gib = (b: number) => `${Math.round((b / GIB) * 10) / 10} GiB`

// size says a number of bytes for people.
export const size = (b: number) =>
  b >= 1 << 30 ? gib(b) : b >= 1 << 20 ? `${Math.round(b / (1 << 20))} MiB` : b >= 1 << 10 ? `${Math.round(b / (1 << 10))} KiB` : `${b} bytes`

// of says how much of a total is used, with the unit once if it is the same.
const of = (used: number, total: number) => {
  const [a, b] = [size(used), size(total)]
  return a.split(' ')[1] === b.split(' ')[1] ? `${a.split(' ')[0]} of ${b}` : `${a} of ${b}`
}

// uptime says for how long a server has been running.
function uptime(iso?: string): string {
  if (!iso) return ''
  const h = (Date.now() - Date.parse(iso)) / 3.6e6
  return h < 1 ? 'started just now' : h < 48 ? `up ${plural(Math.floor(h), 'hour')}` : `up ${plural(Math.floor(h / 24), 'day')}`
}

const providers: Record<string, string> = { hetzner: 'Hetzner', digitalocean: 'DigitalOcean' }
export const providerName = (p: string) => providers[p] ?? p


// span says how long a number of seconds is, roughly.
const span = (s: number) => s < 2 * 3600 ? plural(Math.round(s / 60), 'minute') : s < 48 * 3600 ? plural(Math.round(s / 3600), 'hour') : plural(Math.round(s / 86400), 'day')

// tight are the services about to run out of the memory they may use.
const tight = (here: Service[]) => here.filter((s) => s.in_use && s.spec.memory_bytes && s.in_use.memory > 0.9 * s.spec.memory_bytes)

// remarks says what of a server someone should know, the worst first. bad is
// set when something does not work.
export function remarks(n: Node, here: Service[], nodes: Node[]): { bad: boolean; chore?: boolean; say: string }[] {
  if (!n.connected) return [{ bad: true, say: 'DokForge cannot reach it' }]
  const out: { bad: boolean; chore?: boolean; say: string }[] = []
  const c = n.capacity
  const y = n.system
  const failing = here.map((s) => ({ s, h: healthOf(s, nodes) })).filter((x) => x.h.tone === 'bad')
  if (n.proxy?.state === 'failed') out.push({ bad: true, say: 'it cannot take web requests' })
  if (failing.length) out.push({ bad: true, say: failing.length === 1 ? inTrouble(failing, 'failing') : `${plural(failing.length, 'service')} failing` })
  if (c && c.disk_total > 0 && c.disk_used > 0.9 * c.disk_total) out.push({ bad: true, say: 'its disk is almost full' })
  if (c && c.memory_used > 0.9 * c.memory_total) out.push({ bad: true, say: 'its memory is almost full' })
  if (n.state_too_large) out.push({ bad: true, say: `the settings of its services are too large to send (${size(n.state_too_large)}), so it gets no changes` })
  const ahead = n.clock_ahead_seconds ?? 0
  if (ahead) out.push({ bad: false, say: `its clock is ${span(Math.abs(ahead))} ${ahead > 0 ? 'ahead' : 'behind'}` })
  const close = tight(here)
  if (close.length) out.push({ bad: false, say: close.length === 1 ? `${close[0].name} is close to its memory limit` : `${close.length} apps are close to their memory limits` })
  if (c?.warning) out.push({ bad: false, say: 'more memory or CPU is set aside than it has' })
  if (y?.restart_required && !y.installing) out.push({ bad: false, chore: true, say: 'Needs a restart' })
  if (y?.security && !y.installing) out.push({ bad: false, chore: true, say: `${plural(y.security, 'security update')} waiting` })
  return out
}

// Tile is one thing a server has, and how much of it is in use.
function Tile({ title, share, value, children }: { title: string; share: number; value: string; children?: ReactNode }) {
  const n = Math.round(share * 100)
  return (
    <section className="rounded-2xl border border-line bg-panel p-3.5 sm:p-5">
      <h2 className="text-xs text-zinc-500">{title}</h2>
      <div className="mt-1 flex flex-wrap items-baseline justify-between gap-x-3">
        <span className="text-xl sm:text-2xl font-semibold tabular-nums tracking-tight">{n}%</span>
        <span className="text-xs tabular-nums text-zinc-400 max-sm:text-2xs">{value}</span>
      </div>
      <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-raised" role="meter" aria-label={title} aria-valuemin={0} aria-valuemax={100} aria-valuenow={n}>
        <div className={`h-full rounded-full ${share > 0.9 ? 'bg-rose-500' : 'bg-(--chart-1)'}`} style={{ width: `${Math.min(100, Math.max(1, n))}%` }} />
      </div>
      {children && <p className="mt-3 text-xs text-zinc-500 max-sm:hidden">{children}</p>}
    </section>
  )
}

// Tiles shows what a server has and what of it is promised (ADR-059).
function Tiles({ n }: { n: Node }) {
  const c = n.capacity
  // What an unreachable server used last says nothing of now.
  if (!c || !n.connected) return null
  const free = c.disk_total - c.disk_used
  return (
    <div className="grid grid-cols-3 gap-2 sm:gap-4">
      <Tile title="CPU" share={c.cpu_percent / 100} value={plural(c.cpus, 'core')}>
        {c.cpu_reserved_millis > 0 ? `${c.cpu_reserved_millis / 1000} of ${plural(c.cpus, 'core')} set aside for certain apps` : 'Shared by all apps'}
      </Tile>
      <Tile title="Memory" share={c.memory_used / c.memory_total} value={of(c.memory_used, c.memory_total)}>
        {[`Apps can use ${size(c.memory_for_apps)}`,
          c.memory_reserved > 0 && `${size(c.memory_reserved)} set aside for certain apps`,
          c.unlimited > 0 && (c.unlimited === c.services ? 'no app has a limit' : `${c.unlimited} of ${c.services} apps ${c.unlimited === 1 ? 'has' : 'have'} no limit`),
        ].filter(Boolean).join(' · ')}
      </Tile>
      {c.disk_total > 0 && (
        <Tile title="Disk" share={c.disk_used / c.disk_total} value={of(c.disk_used, c.disk_total)}>{size(free)} free</Tile>
      )}
    </div>
  )
}

export function Panel({ title, more, children }: { title: string; more?: ReactNode; children: ReactNode }) {
  return (
    <section aria-label={title} className="overflow-hidden rounded-2xl border border-line bg-panel">
      <div className="flex min-h-11 flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-line px-5 py-1.5">
        <h2 className="text-sm font-semibold">{title}</h2>
        {more}
      </div>
      {children}
    </section>
  )
}

// Updates shows what a server's system can be updated to, and installs it
// (ADR-075).
function Updates({ n, onRestart }: { n: Node; onRestart: () => void }) {
  const y = n.system
  const res = useResource(['node-system', n.id], () => api.nodeSystem(n.id))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [list, setList] = useState(false)
  const [output, setOutput] = useState(false)
  const [asking, setAsking] = useState<'security' | 'all' | null>(null)
  const { reload } = res
  // Its log moves on while it installs.
  useEffect(() => {
    if (!y?.installing) return
    const t = window.setInterval(reload, 3000)
    return () => window.clearInterval(t)
  }, [y?.installing, reload])
  if (!y) {
    return <Panel title="System updates"><p className="px-5 py-4 text-sm text-zinc-400">{n.connected ? 'DokForge’s agent on this server is too old to look for them. Update it under Settings, Updates.' : 'The server is not connected.'}</p></Panel>
  }
  const d: NodeSystemDetails = { packages: [], ...res.data, ...y }
  const last = res.data?.install
  const check = async () => {
    setBusy(true)
    setError('')
    try {
      await api.checkUpdates(n.id)
      reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const rest = y.updates - y.docker
  const safe = d.packages.filter((p) => p.security && !p.docker).length || y.security
  const headline = y.updates === 0
    ? y.restart_required ? 'Restart the server to finish' : y.checked_at ? 'Up to date' : 'Not checked yet'
    : rest === 0 ? 'Only Docker itself is left to update'
      : y.security > 0 && y.updates > y.security ? `${y.updates} updates, ${y.security} of them for security` : plural(y.updates, y.security ? 'security update' : 'update')
  return (
    <Panel title="System updates" more={!y.unsupported && !y.installing && (
      <span className="flex items-center gap-1 text-xs text-zinc-500">
        {y.checked_at && <span>Checked <Time iso={y.checked_at} /></span>}
        <Button size="sm" variant="ghost" busy={busy} disabled={!n.connected} onClick={check}>Check now</Button>
      </span>
    )}>
      <div className="space-y-4 px-5 py-4 text-sm">
        {y.restart_required && !y.installing && (
          <div className="flex flex-wrap items-center gap-3 rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-3">
            <p className="min-w-0 flex-1 basis-60 text-amber-200">Some installed updates only take effect after a restart. You choose when.</p>
            <Button size="sm" disabled={!n.connected} onClick={onRestart}>Restart the server</Button>
          </div>
        )}
        {y.unsupported ? <p className="text-zinc-400">{y.unsupported}.</p>
          : y.installing ? (
            <p className="flex gap-2.5 text-zinc-200"><span className="flex h-5 items-center"><StatusDot tone="busy" /></span><span>Installing {last ? plural(last.count, 'update') : 'updates'}, started <Time iso={last?.started_at} />. Apps keep running{last?.docker ? ' until Docker itself restarts' : ''}. You can leave this page.</span></p>
          ) : (
            <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
              <div className="min-w-0 flex-1 basis-60">
                <p className="font-medium text-zinc-100">
                  {headline}
                </p>
                <p className="mt-0.5 text-xs text-zinc-500">
                  {y.docker > 0 && (rest > 0 ? `${rest} can be installed without restarting your apps. The other ${y.docker === 1 ? 'one updates' : `${y.docker} update`} Docker, which restarts them all, so you choose. ` : 'That restarts every app on this server, so pick a quiet moment. ')}
                  {!n.connected ? 'You can install them once the server is back.' : y.automatic ? 'The system also installs security updates by itself.' : 'DokForge looks once a day and installs nothing by itself.'}
                </p>
              </div>
              {safe > 0 && rest > safe && <Button disabled={!n.connected} onClick={() => setAsking('security')}>Install {plural(safe, 'security update')}</Button>}
              {y.updates > 0 && <Button variant={rest > 0 ? 'accent' : undefined} disabled={!n.connected} onClick={() => setAsking('all')}>{rest === 0 ? 'Update Docker' : `Install ${plural(rest, 'update')}`}</Button>}
            </div>
          )}
        {(error || y.check_error) && <ErrorNote>{error || `The last look for updates failed: ${y.check_error}`}</ErrorNote>}
        {last?.finished_at && !y.installing && (last.error
          ? <ErrorNote>Installing {plural(last.count, 'update')} failed <Time iso={last.finished_at} />: {last.error}</ErrorNote>
          : <p className="text-xs text-zinc-500">Installed {plural(last.count, 'update')} <Time iso={last.finished_at} />. Programs that were running keep the old version until they restart.</p>)}
        {(d.packages.length > 0 || last?.output) && !y.unsupported && (
          <div className="flex gap-4 text-xs">
            {d.packages.length > 0 && <Toggle open={list} onClick={() => setList((v) => !v)}>{list ? 'Hide the list' : 'See the list'}</Toggle>}
            {last?.output && <Toggle open={output} onClick={() => setOutput((v) => !v)}>{output ? 'Hide the output' : `Output of ${y.installing ? 'this' : 'the last'} installation`}</Toggle>}
          </div>
        )}
      </div>
      {output && last?.output && <pre className="max-h-72 overflow-auto border-t border-line bg-canvas px-5 py-3 font-mono text-xs leading-relaxed text-zinc-400">{last.output}</pre>}
      {list && d.packages.length > 0 && (
        <ul className="max-h-80 divide-y divide-line overflow-auto border-t border-line text-xs">
          {d.packages.map((p) => (
            <li key={p.name} className="flex flex-wrap items-center gap-x-3 gap-y-0.5 px-5 py-2">
              <span className="font-mono text-zinc-200">{p.name}</span>
              {p.security && <Pill tone="warn">security</Pill>}
              {p.docker && <Pill tone="bad">restarts every app</Pill>}
              <span className="ml-auto min-w-0 break-all font-mono text-zinc-500">{p.from} → <span className="text-zinc-300">{p.to}</span></span>
            </li>
          ))}
        </ul>
      )}
      {asking && <InstallUpdates n={n} y={d} security={asking === 'security'} onClose={() => setAsking(null)} onDone={reload} />}
    </Panel>
  )
}

function Toggle({ open, onClick, children }: { open: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" aria-expanded={open} onClick={onClick} className="flex items-center gap-1 text-zinc-400 hover:text-zinc-100">
      <Icon name="chevron" className={`size-3 transition-transform ${open ? '' : '-rotate-90'}`} /> {children}
    </button>
  )
}

function InstallUpdates({ n, y, security, onClose, onDone }: { n: Node; y: NodeSystemDetails; security: boolean; onClose: () => void; onDone: () => void }) {
  const rest = y.packages.filter((p) => !p.docker && (!security || p.security)).length
  const inDocker = y.packages.filter((p) => p.docker && (!security || p.security)).length
  const [docker, setDocker] = useState(rest === 0)
  const count = rest + (docker ? inDocker : 0)
  const kernel = y.packages.some((p) => p.name.startsWith('linux-') && (!security || p.security))
  return (
    <Confirm title={`Install ${plural(count, 'update')} on ${n.hostname}?`} confirm="Install"
      body={
        <div className="space-y-3">
          <p>{docker ? 'Docker restarts, and every app on this server with it, so they are offline for a moment.' : 'Your apps are not restarted.'} Settings files you changed on the server stay as they are, and nothing is removed.</p>
          {kernel && <p>There is a new Linux kernel among them. It takes effect only after you restart the server, and you choose when.</p>}
          {inDocker > 0 && (
            <label className="flex items-start gap-2 text-zinc-300">
              <input type="checkbox" className="mt-1" checked={docker} disabled={rest === 0} onChange={(e) => setDocker(e.target.checked)} />
              <span>Update Docker too<span className="block text-xs text-zinc-500">It restarts every app on this server. Left out, it stays on the list.</span></span>
            </label>
          )}
        </div>
      }
      onConfirm={async () => {
        await api.installUpdates(n.id, { security_only: security, docker })
        toast(`Installing on ${n.hostname}`)
        onDone()
      }}
      onClose={onClose} />
  )
}

function Runs({ here, nodes, warn, away }: { here: Service[]; nodes: Node[]; warn: boolean; away: boolean }) {
  // The hungriest first, so what fills a server is easy to find.
  const list = [...here].sort((a, b) => (b.in_use?.memory ?? 0) - (a.in_use?.memory ?? 0))
  return (
    <Panel title={away ? 'Runs here, or did' : 'Runs here'} more={<span className="text-xs text-zinc-500">{plural(here.length, 'app')}</span>}>
      {list.length === 0 && <p className="px-5 py-6 text-center text-sm text-zinc-500">Nothing yet. DokForge puts new apps on the server with the most room.</p>}
      <ul className="divide-y divide-line">
        {list.map((s) => {
          const h = healthOf(s, nodes)
          // Of a server out of reach, nobody knows what its apps use now.
          const m = away ? undefined : s.in_use?.memory
          const limit = s.spec.memory_bytes
          return (
            <li key={s.id}>
              <Link to={servicePath(s.project, s.environment, s.name)} className="flex items-center gap-3 px-5 py-2.5 hover:bg-hover/60">
                <ServiceTile service={s} size="sm" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm text-zinc-100">{s.name}</span>
                  <span className="block truncate text-xs text-zinc-500">{s.project}{s.environment !== 'production' && ` / ${s.environment}`}</span>
                </span>
                {h.tone !== 'ok' && !away && <span className="text-xs"><Status tone={h.tone}>{h.label}</Status></span>}
                <span className="shrink-0 text-right text-xs tabular-nums">
                  {m !== undefined && <span className={`block ${limit && m > 0.9 * limit ? 'text-amber-300' : 'text-zinc-300'}`}>{size(m)}{limit ? <span className="text-zinc-500"> of {size(limit)}</span> : null}</span>}
                  {warn && s.spec.memory_reserved_bytes ? <span className="block text-amber-300">reserves {size(s.spec.memory_reserved_bytes)}</span>
                    : m !== undefined && limit && m > 0.9 * limit ? <span className="block text-amber-300">{Math.round((100 * m) / limit)}% of its limit</span>
                    : m !== undefined && s.in_use && <span className="block text-zinc-500">{Math.round(s.in_use.cpu)}% of a core</span>}
                </span>
              </Link>
            </li>
          )
        })}
      </ul>
    </Panel>
  )
}

// names lists some by name, and counts the rest.
function names(list: string[]): string {
  const shown = list.slice(0, 5)
  const rest = list.length - shown.length
  if (rest > 0) return `${shown.join(', ')} and ${rest} more`
  return shown.length > 1 ? `${shown.slice(0, -1).join(', ')} and ${shown[shown.length - 1]}` : shown[0] ?? ''
}

function Fact({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-4">
      <dt className="shrink-0 text-xs text-zinc-500">{name}</dt>
      <dd className="min-w-0 text-right text-zinc-300">{children}</dd>
    </div>
  )
}

export function ServerPage({ id }: { id: string }) {
  const { data, error, old } = useCluster()
  const admin = useCan('admin')
  const [removing, setRemoving] = useState(false)
  const [building, setBuilding] = useState(false)
  const [restarting, setRestarting] = useState(false)
  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data || (old && !data.nodes.some((x) => x.id === id))) return <Loading className="p-10" />
  const { nodes, services } = data
  const n = nodes.find((x) => x.id === id)
  const back = <Link to="/servers" className="mb-2 inline-block text-sm text-zinc-400 hover:text-zinc-100">← Servers</Link>
  if (!n) return <Page above={back} title="No such server"><p className="text-sm text-zinc-400">It may have been removed.</p></Page>
  const here = runsOn(n.id, services)
  const y = n.system
  const c = n.capacity
  const verdict = remarks(n, here, nodes)
  const attention = verdict.filter((v) => !v.chore)
  const chores = verdict.filter((v) => v.chore)
  // Replicas elsewhere keep answering while this server restarts.
  const elsewhere = here.some((s) => (s.replicas ?? 1) > 1)
  // Its updates come first while there is something to do about them.
  const pressing = !!y && (y.updates > 0 || !!y.restart_required || !!y.installing || !!y.check_error)
  return (
    <Page above={back}
      title={<span className="flex flex-wrap items-center gap-x-3 gap-y-1"><span className="min-w-0 break-all">{n.hostname}</span>
        <span className="text-sm font-normal tracking-normal"><Status tone={n.connected ? 'ok' : 'bad'}>{n.connected ? 'Connected' : <>Not connected, last seen <Time iso={n.last_seen} /></>}</Status></span></span>}
      about={<>
        {n.connected && (
          <p className="mb-1 text-zinc-300">
            {attention.length === 0 ? 'Running well.' : <span className={attention.some((v) => v.bad) ? 'text-rose-300' : 'text-amber-300'}>Needs attention: {attention.map((v) => v.say).join(' · ')}.</span>}
            {chores.length > 0 && ` ${chores.map((v) => v.say).join(' · ')}.`}
          </p>
        )}
        {[y?.name, c && plural(c.cpus, 'core'), c && `${size(c.memory_total)} memory`, n.connected && uptime(y?.booted_at)].filter(Boolean).join(' · ') || `${n.os}/${n.arch}`}
      </>}
      actions={admin && (
        <Menu align="right" button={(open) => <Button aria-haspopup="menu" aria-expanded={open}>Actions <Icon name="chevron" className="size-3.5" /></Button>}>
              <MenuItem onClick={() => { setBuilding(true) }}>{n.builder ? 'Change how it builds apps' : 'Build apps here'}</MenuItem>
              {y && n.connected && <MenuItem onClick={() => { setRestarting(true) }}>Restart the server</MenuItem>}
              <MenuItem onClick={() => { setRemoving(true) }}>Remove from DokForge</MenuItem>
        </Menu>
      )}>
      {!n.connected && <ErrorNote>DokForge cannot reach this server. {here.length > 0 && 'Its apps may still be running, but they cannot be changed until it is back. '}Check that it is on and that its network works.</ErrorNote>}
      {n.proxy?.message && <ErrorNote>{n.proxy.message}</ErrorNote>}
      {c?.warning && <p className="rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-sm text-amber-200">{c.warning}</p>}
      <Tiles n={n} />
      <div className="grid items-start gap-x-4 gap-y-6 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <div className="contents 3xl:grid 3xl:gap-6">
          <div className="order-2 min-w-0 lg:col-span-2 3xl:col-span-1"><NodeMetrics id={n.id} title={n.connected ? 'Load' : 'Load, until it was last seen'} /></div>
          <div className="order-3 min-w-0"><Runs here={here} nodes={nodes} warn={!!c?.warning} away={!n.connected} /></div>
        </div>
        <div className="contents 3xl:grid 3xl:gap-6">
        <div className={`${pressing || n.beside || n.former ? 'order-1' : 'order-5'} grid min-w-0 gap-6 lg:col-span-2 3xl:col-span-1`}>
          <BesidePanel n={n} />
          <FormerPanel n={n} />
          {admin && <Updates n={n} onRestart={() => setRestarting(true)} />}
          <TunnelPanel n={n} here={here} />
        </div>
        <div className="order-4 min-w-0"><Panel title="Details">
          <dl className="space-y-3 px-5 py-4 text-sm">
            {n.cloud && <Fact name="Rented as">{n.cloud.size} in {n.cloud.region}, {money(n.cloud.monthly, n.cloud.currency)} a month at {providerName(n.cloud.provider)}</Fact>}
            {n.cloud?.ipv4 && <Fact name="Address"><span className="font-mono text-xs">{n.cloud.ipv4}</span></Fact>}
            {y?.kernel && <Fact name="Kernel"><span className="break-all font-mono text-xs">{y.kernel}</span></Fact>}
            <Fact name="Platform">{n.os}/{n.arch}</Fact>
            <Fact name="DokForge’s agent"><span className="font-mono text-xs">{n.agent_version}</span></Fact>
            <Fact name="Web traffic">{n.proxy ? <Status tone={n.proxy.state === 'running' ? 'ok' : n.proxy.state === 'failed' ? 'bad' : 'busy'}>{n.proxy.state === 'running' ? 'Takes requests' : `Proxy ${n.proxy.state}`}</Status> : 'No proxy yet'}</Fact>
            <Fact name="Builds apps from git">{n.builder ? `With up to ${n.builder.cpu_millis ? plural(n.builder.cpu_millis / 1000, 'core') : 'half its cores'} and ${n.builder.memory_bytes ? size(n.builder.memory_bytes) : 'half its memory'}` : 'No'}</Fact>
            <Fact name="Joined"><Time iso={n.enrolled_at} /></Fact>
            <Fact name="ID"><span className="inline-flex max-w-full items-center gap-1"><span className="truncate font-mono text-xs">{n.id}</span><CopyButton text={n.id} /></span></Fact>
            <Cleanup n={n} />
          </dl>
          {c?.note && <p className="mx-5 mb-4 border-t border-line pt-3 text-xs text-zinc-500">{c.note}</p>}
        </Panel></div>
        </div>
      </div>
      {building && <BuilderForm n={n} only={nodes.filter((x) => x.builder).length === 1} onClose={() => setBuilding(false)} />}
      {restarting && (
        <Confirm title={`Restart ${n.hostname}?`} danger confirm={`Restart ${n.hostname}`}
          body={<div className="space-y-3">
            {here.length === 0 ? <p>Nothing runs on it.</p>
              : <p><span className="text-zinc-200">{names(here.map((s) => s.name))}</span> will be offline until it is back, usually for a few minutes, and then start again.{elsewhere && ' Copies on other servers keep answering.'}</p>}
            {y?.control_plane && <p className="text-amber-200">This dashboard is on this server, so it will be offline too. Open it again in a few minutes.</p>}
          </div>}
          onConfirm={async () => { await api.restartNode(n.id); toast(`${n.hostname} restarts`) }}
          onClose={() => setRestarting(false)} />
      )}
      {removing && (
        <RemoveServer n={n} onClose={() => setRemoving(false)} />
      )}
    </Page>
  )
}

// RemoveServer names the services whose files are only on the server, and asks
// about those apart from the server itself (ADR-131).
function RemoveServer({ n, onClose }: { n: Node; onClose: () => void }) {
  const [keep, setKeep] = useState(false)
  const [agreed, setAgreed] = useState('')
  const { data, error } = useResource(['node-removal', n.id], () => api.nodeRemoval(n.id))
  const files = data?.files ?? []
  const provider = n.cloud && providerName(n.cloud.provider)
  const destroys = !!data?.destroys && !keep
  // What was agreed to is this list and this way: another one asks again.
  const asked = `${destroys} ${files.map((f) => f.label).join(' ')}`
  const unsaved = files.some((f) => !f.backed_up_at)
  return (
    <Confirm title={`Remove ${n.hostname}?`} danger confirm={destroys ? 'Remove and destroy' : 'Remove'}
      disabled={!data || (files.length > 0 && agreed !== asked)}
      body={
        <div className="space-y-3">
          <p>{files.length ? 'Apps without files' : 'Its apps'} move to other servers, and {n.hostname} can no longer connect to DokForge.{data && !data.destroys && ' The server itself keeps running until you cancel it where you rent it.'}</p>
          {error && <ErrorNote>{error}</ErrorNote>}
          {data?.destroys && (
            <>
              {!keep && <p className="text-rose-200">DokForge made this server, so it then destroys it at {provider}, with its disk{files.length ? '' : ', once its services run elsewhere'}.</p>}
              <label className="flex items-center gap-2 text-zinc-300">
                <Switch checked={keep} onChange={(e) => setKeep(e.target.checked)} />
                Keep it running at {provider}
              </label>
            </>
          )}
          {files.length > 0 && (
            <div className="space-y-3 rounded-lg border border-rose-500/25 bg-rose-500/10 px-3.5 py-3">
              <p className="text-zinc-200">These have files that are only on this server:</p>
              <ul className="space-y-1.5">
                {files.map((f) => (
                  <li key={f.label} className="flex justify-between gap-x-4 max-sm:flex-col sm:flex-wrap sm:items-baseline">
                    <span className="min-w-0 break-all font-medium text-zinc-100">{f.label}{f.old_copy && <span className="font-normal text-zinc-400">, an older copy</span>}</span>
                    <span className="text-xs">{f.backed_up_at ? <>Backed up <Time iso={f.backed_up_at} /></> : <span className="text-amber-300">No backup</span>}</span>
                  </li>
                ))}
              </ul>
              <p>{n.connected ? 'To keep them, cancel and move each one to another server first. ' : 'If the server is gone for good, so are they. '}
                Without them, each starts empty on a server you choose, and you can restore its backup there{unsaved ? ' if it has one' : ''}. What was saved after that backup is gone.</p>
              <label className="flex items-start gap-2 text-zinc-200">
                <Switch className="mt-0.5 shrink-0" checked={agreed === asked} onChange={(e) => setAgreed(e.target.checked ? asked : '')} />
                <span>{destroys ? 'Delete these files for good' : `Remove it without these files. They stay on the disk of ${n.hostname}, where DokForge cannot reach them`}</span>
              </label>
            </div>
          )}
        </div>
      }
      onConfirm={async () => { await api.removeNode(n.id, keep, files.map((f) => f.label)); navigate('/servers') }}
      onClose={onClose} />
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
    <div className="border-t border-line pt-3">
      <dt className="text-xs text-zinc-500">Old images</dt>
      <dd className="flex items-center gap-3">
        <span className="min-w-0 flex-1 text-zinc-300">
          {c ? (
            <>
              {failed ? 'Last cleanup failed' : c.images_removed === 0 ? 'Nothing to delete' : `Freed ${size(c.bytes_freed)} (${c.images_removed} image${c.images_removed === 1 ? '' : 's'})`}
              <span className="block text-xs text-zinc-500"><Time iso={c.at} />{c.trigger && `, ${triggers[c.trigger]}`}</span>
            </>
          ) : <span className="text-zinc-400">Cleaned up daily, and when the disk passes 80%</span>}
        </span>
        {admin && (
          <Button size="sm" busy={busy} disabled={!n.connected} onClick={run} title={n.connected ? 'Delete the images no service needs now' : 'The server is not connected'}>
            <Icon name="disk" className="size-3.5" /> Clean up now
          </Button>
        )}
      </dd>
      {(error || c?.error) && <dd className="mt-2"><ErrorNote>{error || (failed ? c?.error : `Some images could not be deleted: ${c?.error}`)}</ErrorNote></dd>}
    </div>
  )
}

// BuilderForm lets a server build apps from git, and says how much of it
// builds may use.
function BuilderForm({ n, only, onClose }: { n: Node; only: boolean; onClose: () => void }) {
  const { reload } = useCluster()
  const [cores, setCores] = useState(n.builder?.cpu_millis ? String(n.builder.cpu_millis / 1000) : '')
  const [memory, setMemory] = useState(n.builder?.memory_bytes ? String(+(n.builder.memory_bytes / GIB).toFixed(2)) : '')
  const [busy, setBusy] = useState<'' | 'on' | 'off'>('')
  const [error, setError] = useState('')
  const ok = (v: string) => v === '' || Number(v) > 0
  const run = async (what: 'on' | 'off') => {
    setBusy(what)
    setError('')
    try {
      if (what === 'off') await api.unsetBuilder(n.id)
      else await api.setBuilder(n.id, { cpu_millis: Math.round(Number(cores) * 1000) || undefined, memory_bytes: Math.round(Number(memory) * GIB) || undefined })
      toast(what === 'off' ? `${n.hostname} no longer builds` : n.builder ? 'Saved' : `${n.hostname} builds apps now`)
      reload()
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy('')
    }
  }
  const half = n.capacity
  return (
    <Modal title={n.builder ? `Builds on ${n.hostname}` : `Build apps on ${n.hostname}?`} onClose={onClose}>
      <form className="space-y-4 text-sm" onSubmit={(e) => { e.preventDefault(); if (ok(cores) && ok(memory)) void run('on') }}>
        <p className="text-zinc-400">Apps from git are built on a server you choose, then run wherever they belong. Builds are heavy, so all of them together stay under these limits.</p>
        <div className="grid grid-cols-2 gap-3">
          <Field label="Cores" hint={half ? `Leave empty for half: ${half.cpus / 2} of ${half.cpus}` : 'Leave empty for half'}><Input value={cores} onChange={(e) => setCores(e.target.value.replace(/[^\d.]/g, ''))} inputMode="decimal" /></Field>
          <Field label="Memory in GiB" hint={half ? `Leave empty for half: ${gib(half.memory_total / 2)}` : 'Leave empty for half'}><Input value={memory} onChange={(e) => setMemory(e.target.value.replace(/[^\d.]/g, ''))} inputMode="decimal" /></Field>
        </div>
        {n.builder && only && <p className="text-xs text-amber-300">It is the only server that builds. Without it, apps from git cannot be built until you choose another.</p>}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center gap-2">
          {n.builder && <Button variant="danger" busy={busy === 'off'} disabled={!!busy} onClick={() => void run('off')}>Stop building here</Button>}
          <span className="flex-1" />
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy === 'on'} disabled={!!busy || !ok(cores) || !ok(memory)}>{n.builder ? 'Save' : 'Build here'}</Button>
        </div>
      </form>
    </Modal>
  )
}
