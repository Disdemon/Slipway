import { useState, type FormEvent } from 'react'
import { api, type Alert, type AlertChannel } from '../api'
import { useResource } from '../live'
import { Link, servicePath } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Icon, Input, Status, Time, duration } from '../ui'

// Alerts (ADR-014): built-in rules, switched on or off, send to Discord or a
// signed webhook when a condition starts and when it ends.

export function Alerts() {
  const alerts = useResource(() => api.alerts(), [])
  const list = alerts.data ?? []
  const firing = list.filter((a) => a.firing)
  const resolved = list.filter((a) => !a.firing)
  return (
    <div className="mx-auto max-w-4xl space-y-6 px-8 py-10">
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">Alerts</h1>
        <p className="mt-1 text-sm text-zinc-400">Slipway checks its rules every 30 seconds and tells your channels when something starts and stops going wrong.</p>
      </div>
      {alerts.error && <ErrorNote>{alerts.error}</ErrorNote>}

      <Card title={<>Firing <span className="ml-1 text-xs font-normal text-zinc-500">{firing.length}</span></>}>
        {firing.length === 0
          ? <div className="flex items-center gap-2 px-5 py-4 text-sm text-zinc-400"><Icon name="check" className="size-4 text-emerald-400" /> Nothing is wrong right now.</div>
          : <ul className="divide-y divide-line">{firing.map((a) => <AlertRow key={a.id} a={a} />)}</ul>}
      </Card>

      <ChannelsCard />
      <RulesCard />

      {resolved.length > 0 && (
        <Card title="Resolved">
          <ul className="divide-y divide-line">{resolved.slice(0, 50).map((a) => <AlertRow key={a.id} a={a} />)}</ul>
        </Card>
      )}
    </div>
  )
}

function AlertRow({ a }: { a: Alert }) {
  const subject = a.service && a.project
    ? <Link to={servicePath(a.project, a.environment ?? '', a.service)} className="font-medium text-zinc-100 hover:underline">{a.subject}</Link>
    : a.node_id ? <Link to="/servers" className="font-medium text-zinc-100 hover:underline">{a.subject}</Link>
      : <span className="font-medium text-zinc-100">{a.subject}</span>
  return (
    <li className="flex items-start gap-3 px-5 py-3 text-sm">
      <div className="w-24 shrink-0 pt-0.5">
        <Status tone={a.firing ? 'bad' : 'ok'}>{a.firing ? 'Firing' : 'Resolved'}</Status>
      </div>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-baseline gap-x-2">{subject}<span className="text-xs text-zinc-500">{ruleNames[a.rule] ?? a.rule}</span></div>
        <p className="mt-0.5 text-zinc-400">{a.message}</p>
      </div>
      <div className="shrink-0 text-right text-xs text-zinc-500">
        <Time iso={a.started_at} />
        {a.resolved_at && <div>lasted {duration(a.started_at, a.resolved_at)}</div>}
      </div>
    </li>
  )
}

const ruleNames: Record<string, string> = {
  service_down: 'Service down',
  deploy_failed: 'Deploy failed',
  restart_loop: 'Restart loop',
  node_offline: 'Server offline',
  disk_full: 'Disk almost full',
  memory_high: 'Memory near limit',
  backup_failed: 'Backup failed',
}

function RulesCard() {
  const rules = useResource(api.alertRules, [])
  const [error, setError] = useState('')
  const toggle = async (id: string, enabled: boolean) => {
    setError('')
    try {
      await api.setAlertRule(id, enabled)
      rules.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }
  return (
    <Card title="Rules">
      {(error || rules.error) && <div className="px-5 pt-4"><ErrorNote>{error || rules.error}</ErrorNote></div>}
      <ul className="divide-y divide-line">
        {(rules.data ?? []).map((r) => (
          <li key={r.id} className="flex items-center gap-4 px-5 py-3">
            <div className="min-w-0 flex-1">
              <div className="text-sm font-medium text-zinc-100">{r.name}</div>
              <div className="text-xs text-zinc-500">{r.description}</div>
            </div>
            <Switch checked={r.enabled} label={r.name} onChange={(on) => toggle(r.id, on)} />
          </li>
        ))}
      </ul>
    </Card>
  )
}

function Switch({ checked, label, onChange }: { checked: boolean; label: string; onChange: (on: boolean) => void }) {
  return (
    <button type="button" role="switch" aria-checked={checked} aria-label={label} onClick={() => onChange(!checked)}
      className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${checked ? 'bg-accent' : 'bg-line-strong'}`}>
      <span className={`absolute left-0 top-0.5 size-4 rounded-full bg-white transition-transform ${checked ? 'translate-x-4.5' : 'translate-x-0.5'}`} />
    </button>
  )
}

function ChannelsCard() {
  const channels = useResource(api.alertChannels, [])
  const [kind, setKind] = useState<AlertChannel['kind']>('discord')
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [created, setCreated] = useState<AlertChannel | null>(null)
  const [testing, setTesting] = useState('')
  const [tested, setTested] = useState<{ id: string; error?: string } | null>(null)
  const [remove, setRemove] = useState<AlertChannel | null>(null)

  const add = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const c = await api.addAlertChannel(kind, name, url)
      setCreated(c.secret ? c : null)
      setName('')
      setUrl('')
      channels.reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const test = async (id: string) => {
    setTesting(id)
    setTested(null)
    try {
      await api.testAlertChannel(id)
      setTested({ id })
    } catch (err) {
      setTested({ id, error: err instanceof Error ? err.message : String(err) })
    } finally {
      setTesting('')
      channels.reload()
    }
  }

  const list = channels.data ?? []
  return (
    <Card title="Channels">
      {list.length === 0 && !channels.loading && <Empty>No channels yet: alerts are only shown here.</Empty>}
      {list.length > 0 && (
        <ul className="divide-y divide-line border-b border-line">
          {list.map((c) => (
            <li key={c.id} className="px-5 py-3 text-sm">
              <div className="flex items-center gap-3">
                <span className="w-16 shrink-0 text-xs text-zinc-500">{c.kind === 'discord' ? 'Discord' : 'Webhook'}</span>
                <div className="min-w-0 flex-1">
                  <div className="font-medium text-zinc-100">{c.name}</div>
                  <div className="truncate font-mono text-[11px] text-zinc-500">{c.url}</div>
                </div>
                <div className="text-right text-xs text-zinc-500">
                  {c.last_sent_at ? <>Last sent <Time iso={c.last_sent_at} /></> : 'Nothing sent yet'}
                  {c.last_error && <div className="text-rose-300">failed</div>}
                </div>
                <Button size="sm" busy={testing === c.id} onClick={() => test(c.id)}>Send test</Button>
                <Button size="sm" variant="ghost" aria-label={`Remove ${c.name}`} onClick={() => setRemove(c)}><Icon name="trash" className="size-3.5" /></Button>
              </div>
              {tested?.id === c.id && (tested.error
                ? <div className="mt-2"><ErrorNote>{tested.error}</ErrorNote></div>
                : <p className="mt-2 text-xs text-emerald-300">The test message was delivered.</p>)}
              {tested?.id !== c.id && c.last_error && <p className="mt-1 text-xs text-rose-300">Last send failed: {c.last_error}</p>}
            </li>
          ))}
        </ul>
      )}
      <form onSubmit={add} className="space-y-3 px-5 py-4">
        <div className="flex flex-wrap gap-2">
          <select value={kind} onChange={(e) => setKind(e.target.value as AlertChannel['kind'])} aria-label="Channel kind"
            className="h-9 rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent">
            <option value="discord">Discord</option>
            <option value="webhook">Webhook</option>
          </select>
          <Input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} placeholder="Name, such as #ops" aria-label="Channel name" className="w-40" />
          <Input value={url} onChange={(e) => setUrl(e.target.value)} required mono aria-label="URL" className="min-w-0 flex-1"
            placeholder={kind === 'discord' ? 'https://discord.com/api/webhooks/…' : 'https://example.com/slipway-alerts'} />
          <Button type="submit" variant="primary" busy={busy}>Add channel</Button>
        </div>
        <p className="text-xs text-zinc-500">
          {kind === 'discord'
            ? 'In Discord, open the channel’s settings, then Integrations, then Webhooks, and copy the webhook’s URL.'
            : <>Slipway POSTs JSON and signs it: <Code>X-Slipway-Signature: v1=hex(HMAC-SHA256(secret, timestamp + "." + body))</Code>, with the timestamp in <Code>X-Slipway-Timestamp</Code>.</>}
        </p>
        {error && <ErrorNote>{error}</ErrorNote>}
        {created?.secret && (
          <div className="space-y-2 rounded-lg border border-emerald-900/70 bg-emerald-950/20 p-3 text-sm">
            <div>Webhook <span className="font-medium">{created.name}</span> added. Its signing secret is shown only now:</div>
            <div className="flex items-center gap-2 rounded-lg border border-line bg-canvas py-1 pl-3 pr-1 font-mono text-xs">
              <span className="min-w-0 flex-1 truncate">{created.secret}</span><CopyButton text={created.secret} />
            </div>
          </div>
        )}
      </form>
      {remove && (
        <Confirm title={`Remove ${remove.name}?`} body="Alerts stop going to this channel." confirm="Remove" danger
          onClose={() => setRemove(null)}
          onConfirm={async () => {
            await api.deleteAlertChannel(remove.id)
            channels.reload()
          }} />
      )}
    </Card>
  )
}
