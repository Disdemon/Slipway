import { useEffect, useState } from 'react'
import { api, upgradeActive, type UpgradeServer, type UpgradeStatus } from '../api'
import { useResource } from '../live'
import { Button, Card, Code, Confirm, ErrorNote, Pill, Time, type Tone } from '../ui'

const stateText: Record<UpgradeStatus['state'], string> = {
  downloading: 'Downloading',
  upgrading: 'Upgrading slipd',
  rolling_back: 'Rolling back',
  rolled_back: 'Rolled back',
  failed: 'Failed',
  upgrading_servers: 'Upgrading servers',
  servers_stopped: 'Stopped at a server',
  done: 'Done',
}

const stateTone = (s: UpgradeStatus['state']): Tone =>
  s === 'done' ? 'ok' : s === 'failed' ? 'bad' : s === 'rolled_back' || s === 'servers_stopped' ? 'warn' : 'busy'

const serverTone = (s: UpgradeServer['state']): Tone =>
  s === 'done' ? 'ok' : s === 'rolled_back' ? 'bad' : s === 'skipped' ? 'warn' : s === 'upgrading' ? 'busy' : 'idle'

function Progress({ status }: { status: UpgradeStatus }) {
  const what = status.from ? `slipd ${status.from} → ${status.to}` : `Servers → ${status.to}`
  return (
    <div className="space-y-2 rounded-lg border border-line bg-canvas/60 p-3 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <Pill tone={stateTone(status.state)}>{stateText[status.state]}</Pill>
        <span className="font-mono text-xs text-zinc-300">{what}</span>
        <span className="text-xs text-zinc-500">
          started <Time iso={status.started_at} />{status.started_by && <> by {status.started_by}</>}
        </span>
      </div>
      {status.step && upgradeActive(status) && <div className="text-zinc-300">{status.step}…</div>}
      {status.message && <div className={status.state === 'done' ? 'text-zinc-400' : 'text-amber-200'}>{status.message}</div>}
      {status.servers && status.servers.length > 0 && (
        <ul className="divide-y divide-line rounded-md border border-line">
          {status.servers.map((s) => (
            <li key={s.node_id} className="flex items-center gap-3 px-3 py-1.5 text-xs">
              <span className="w-12 shrink-0 text-zinc-500">{s.wave === 0 ? 'first' : `wave ${s.wave + 1}`}</span>
              <span className="min-w-0 flex-1 truncate text-zinc-200">{s.hostname}</span>
              {s.message && <span className="min-w-0 flex-[2] truncate text-zinc-500" title={s.message}>{s.message}</span>}
              <Pill tone={serverTone(s.state)}>{s.state.replace('_', ' ')}</Pill>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

// UpgradeCard is Slipway's version, and its upgrades, in Settings.
export function UpgradeCard() {
  const info = useResource(['upgrade'], api.upgrade)
  const [confirm, setConfirm] = useState<'slipd' | 'servers' | null>(null)
  const [error, setError] = useState('')
  const d = info.data
  const active = upgradeActive(d?.status)

  // slipd restarts during an upgrade, and live updates with it: look again
  // every few seconds until it is over.
  const { reload } = info
  useEffect(() => {
    if (!active) return
    const id = window.setInterval(reload, 3000)
    return () => window.clearInterval(id)
  }, [active, reload])

  const behind = d?.servers.filter((s) => s.connected && s.version !== d.version) ?? []
  const start = async () => {
    setError('')
    try {
      if (confirm === 'servers') await api.upgradeServers()
      else await api.startUpgrade(d?.latest?.version)
      info.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <Card title="Slipway version">
      <div className="space-y-3 px-5 py-4 text-sm">
        {info.error && !d && <ErrorNote>{info.error}</ErrorNote>}
        {d && (
          <>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
              <span className="text-zinc-400">Running <span className="font-mono text-zinc-100">{d.version}</span></span>
              {d.available && d.latest ? (
                <>
                  <Pill tone="accent">{d.latest.version} is available</Pill>
                  {d.latest.security && <Pill tone="warn">Fixes a security problem</Pill>}
                  {d.latest.url && <a href={d.latest.url} target="_blank" rel="noreferrer" className="text-xs text-zinc-400 underline hover:text-zinc-100">What's new</a>}
                  <Button variant="primary" className="ml-auto" disabled={active || !!d.blocked} onClick={() => setConfirm('slipd')}>
                    Upgrade to {d.latest.version}
                  </Button>
                </>
              ) : d.latest ? (
                <span className="text-xs text-zinc-500">the latest release{d.checked_at && <> · checked <Time iso={d.checked_at} /></>}</span>
              ) : null}
            </div>
            {d.available && d.latest?.summary && <p className="max-w-prose text-zinc-400">{d.latest.summary}</p>}
            {d.check_error && <p className="text-xs text-zinc-500">Could not look for a new release: {d.check_error}</p>}
            {d.blocked && d.available && <p className="text-xs text-zinc-500">This slipd cannot upgrade itself: {d.blocked}.</p>}
            {behind.length > 0 && !active && (
              <div className="flex flex-wrap items-center gap-3">
                <span className="text-zinc-400">
                  {behind.length === 1 ? `${behind[0].hostname}'s agent is` : `${behind.length} servers' agents are`} not on {d.version}.
                </span>
                <Button className="ml-auto" onClick={() => setConfirm('servers')}>Upgrade servers</Button>
              </div>
            )}
            {d.status && <Progress status={d.status} />}
            {error && <ErrorNote>{error}</ErrorNote>}
            <p className="text-xs text-zinc-500">
              From the command line: <Code>slip upgrade</Code>, or <Code>sudo slipd upgrade</Code> on the server.
            </p>
          </>
        )}
      </div>
      {confirm && d && (
        <Confirm
          title={confirm === 'servers' ? `Upgrade the servers to ${d.version}?` : `Upgrade Slipway to ${d.latest?.version}?`}
          body={confirm === 'servers'
            ? 'One server goes first. If its new agent comes back with its apps running, the rest follow in waves. A server that does not goes back to its old agent, and the rest wait. Apps keep running throughout.'
            : 'slipd saves its database and restarts on the new version, so the dashboard is away for a minute or two; apps keep running. If the new slipd is not healthy, the old one comes back on its database as it was. Then the servers upgrade: one first, then the rest in waves.'}
          confirm="Upgrade"
          onConfirm={start}
          onClose={() => setConfirm(null)}
        />
      )}
    </Card>
  )
}
