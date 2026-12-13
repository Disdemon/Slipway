import { useState, type FormEvent } from 'react'
import { api, type Alert, type AlertChannel, type AlertRule, type SMTPSettings } from '../api'
import { useResource } from '../live'
import { Link, servicePath } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Field, Icon, Input, Modal, Status, Time, duration } from '../ui'

// Alerts (ADR-014, ADR-023): built-in rules, switched on or off, send to
// Discord, Slack, email or a signed webhook when a condition starts and when
// it ends. Each channel gets every rule, or the ones picked for it.

const kindLabel: Record<AlertChannel['kind'], string> = { discord: 'Discord', slack: 'Slack', email: 'Email', webhook: 'Webhook' }

const kindHelp: Record<Exclude<AlertChannel['kind'], 'webhook'>, string> = {
  discord: 'In Discord, open the channel’s settings, then Integrations, then Webhooks, and copy the webhook’s URL.',
  slack: 'In Slack, add the Incoming Webhooks app to a channel (api.slack.com/apps → Incoming Webhooks) and copy its webhook URL.',
  email: 'Up to 20 addresses, separated by commas. Emails go through the SMTP server set in Settings.',
}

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
        {a.service && a.project && a.firing && (
          <Link to={servicePath(a.project, a.environment ?? '', a.service, 'diagnosis')} className="mt-1 inline-flex items-center gap-1 text-xs text-accent-strong hover:underline">
            <Icon name="sparkle" className="size-3" /> Diagnosis and proposed fix
          </Link>
        )}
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
  uptime_down: 'Site down',
  cert_expiring: 'Certificate expiring',
  drill_failed: 'Restore drill failed',
  pitr_behind: 'Point-in-time recovery behind',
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
  const rules = useResource(api.alertRules, [])
  const smtp = useResource(api.smtp, [])
  const [editRules, setEditRules] = useState<AlertChannel | null>(null)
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
      const c = await api.addAlertChannel(kind === 'email'
        ? { kind, name, recipients: url.split(',').map((s) => s.trim()).filter(Boolean) }
        : { kind, name, url })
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
                <span className="w-16 shrink-0 text-xs text-zinc-500">{kindLabel[c.kind] ?? c.kind}</span>
                <div className="min-w-0 flex-1">
                  <div className="font-medium text-zinc-100">{c.name}</div>
                  <div className="truncate font-mono text-[11px] text-zinc-500">{c.kind === 'email' ? c.recipients?.join(', ') : c.url}</div>
                  <button type="button" onClick={() => setEditRules(c)} className="mt-0.5 text-left text-xs text-zinc-400 hover:text-zinc-100"
                    title="Choose which alerts this channel gets">
                    {rulesSummary(c.rules, rules.data)} <span className="text-zinc-600">· change</span>
                  </button>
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
            <option value="slack">Slack</option>
            <option value="email">Email</option>
            <option value="webhook">Webhook</option>
          </select>
          <Input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} placeholder="Name, such as #ops" aria-label="Channel name" className="w-40" />
          <Input value={url} onChange={(e) => setUrl(e.target.value)} required mono aria-label={kind === 'email' ? 'Email addresses' : 'URL'} className="min-w-0 flex-1"
            disabled={kind === 'email' && smtp.data?.configured === false}
            placeholder={{ discord: 'https://discord.com/api/webhooks/…', slack: 'https://hooks.slack.com/services/…',
              email: 'ops@example.com, you@example.com', webhook: 'https://example.com/slipway-alerts' }[kind]} />
          <Button type="submit" variant="primary" busy={busy} disabled={kind === 'email' && smtp.data?.configured === false}>Add channel</Button>
        </div>
        {kind === 'email' && smtp.data?.configured === false ? (
          <p className="text-xs text-amber-300">
            Set up an SMTP server first, in <Link to="/settings" className="underline">Settings → Email</Link>.
          </p>
        ) : (
          <p className="text-xs text-zinc-500">
            {kind === 'webhook'
              ? <>Slipway POSTs JSON and signs it: <Code>X-Slipway-Signature: v1=hex(HMAC-SHA256(secret, timestamp + "." + body))</Code>, with the timestamp in <Code>X-Slipway-Timestamp</Code>.</>
              : kindHelp[kind]}{' '}
            A new channel gets every rule; choose which afterwards.
          </p>
        )}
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
      {editRules && rules.data && (
        <RulesDialog channel={editRules} rules={rules.data} onClose={() => setEditRules(null)}
          onSaved={() => { setEditRules(null); channels.reload() }} />
      )}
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

function rulesSummary(picked: string[] | null, all?: AlertRule[]) {
  if (picked === null) return 'Every alert'
  const names = picked.map((id) => all?.find((r) => r.id === id)?.name ?? id)
  return names.length <= 2 ? `Only ${names.join(' and ')}` : `${names.length} of ${all?.length ?? '?'} rules`
}

// RulesDialog chooses which rules a channel gets.
function RulesDialog({ channel, rules, onClose, onSaved }: {
  channel: AlertChannel
  rules: AlertRule[]
  onClose: () => void
  onSaved: () => void
}) {
  const [every, setEvery] = useState(channel.rules === null)
  const [picked, setPicked] = useState<string[]>(channel.rules ?? rules.map((r) => r.id))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.setAlertChannelRules(channel.id, every ? null : picked)
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={`Alerts for ${channel.name}`} onClose={onClose}>
      <form onSubmit={save} className="space-y-4 text-sm">
        <label className="flex items-start gap-2.5">
          <input type="checkbox" className="mt-1" checked={every} onChange={(e) => setEvery(e.target.checked)} />
          <span><span className="text-zinc-100">Every alert</span><span className="block text-xs text-zinc-500">Including rules added in later versions of Slipway.</span></span>
        </label>
        <fieldset disabled={every} className={`space-y-2 rounded-xl border border-line p-3 ${every ? 'opacity-50' : ''}`}>
          <legend className="sr-only">Rules</legend>
          {rules.map((r) => (
            <label key={r.id} className="flex items-start gap-2.5">
              <input type="checkbox" className="mt-1" checked={every || picked.includes(r.id)}
                onChange={(e) => setPicked(e.target.checked ? [...picked, r.id] : picked.filter((x) => x !== r.id))} />
              <span>
                <span className="text-zinc-100">{r.name}</span>{!r.enabled && <span className="text-xs text-zinc-500"> (switched off)</span>}
                <span className="block text-xs text-zinc-500">{r.description}</span>
              </span>
            </label>
          ))}
        </fieldset>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy} disabled={!every && picked.length === 0}>Save</Button>
        </div>
      </form>
    </Modal>
  )
}

// EmailCard sets the SMTP server alert emails go through; it lives in
// Settings.
export function EmailCard() {
  const res = useResource(api.smtp, [])
  const [editing, setEditing] = useState(false)
  const [remove, setRemove] = useState(false)
  const [to, setTo] = useState('')
  const [test, setTest] = useState<{ busy?: boolean; ok?: boolean; error?: string }>({})
  const s = res.data
  const sendTest = async (e: FormEvent) => {
    e.preventDefault()
    setTest({ busy: true })
    try {
      await api.testSMTP(to)
      setTest({ ok: true })
    } catch (err) {
      setTest({ error: err instanceof Error ? err.message : String(err) })
    }
  }
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="bell" className="size-4 text-zinc-400" /> Email</span>} actions={s?.configured && !editing && (
      <>
        <Button size="sm" variant="ghost" onClick={() => setEditing(true)}>Change</Button>
        <Button size="sm" variant="ghost" onClick={() => setRemove(true)}>Remove</Button>
      </>
    )}>
      <div className="space-y-4 px-5 py-4">
        {!s ? <div className="text-sm text-zinc-500">Loading…</div> : editing || !s.configured ? (
          <SMTPForm current={s.configured ? s : undefined} onDone={() => { setEditing(false); res.reload() }} onCancel={s.configured ? () => setEditing(false) : undefined} />
        ) : (
          <>
            <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-1.5 text-sm">
              <dt className="text-zinc-500">Server</dt><dd className="font-mono text-xs">{s.host}:{s.port} <span className="text-zinc-500">({s.security})</span></dd>
              <dt className="text-zinc-500">Sign in as</dt><dd className="font-mono text-xs">{s.username || <span className="text-zinc-500">no sign-in</span>}</dd>
              <dt className="text-zinc-500">From</dt><dd className="font-mono text-xs">{s.from}</dd>
            </dl>
            <form onSubmit={sendTest} className="flex flex-wrap gap-2">
              <Input type="email" required value={to} onChange={(e) => setTo(e.target.value)} placeholder="you@example.com" aria-label="Send a test email to" className="min-w-0 flex-1" />
              <Button type="submit" busy={test.busy}>Send test email</Button>
            </form>
            {test.ok && <p className="text-xs text-emerald-300">Sent. Check the inbox, and the spam folder.</p>}
            {test.error && <ErrorNote>{test.error}</ErrorNote>}
            <p className="text-xs text-zinc-500">Add email addresses as a channel under <Link to="/alerts" className="underline">Alerts</Link>.</p>
          </>
        )}
      </div>
      {remove && (
        <Confirm title="Remove the SMTP server?" danger confirm="Remove"
          body="Email channels stay, but no alert emails go out until a server is set again."
          onConfirm={async () => {
            await api.deleteSMTP()
            res.reload()
          }}
          onClose={() => setRemove(false)} />
      )}
    </Card>
  )
}

const defaultPort = { starttls: 587, tls: 465, none: 25 }

function SMTPForm({ current, onDone, onCancel }: { current?: SMTPSettings; onDone: () => void; onCancel?: () => void }) {
  const [host, setHost] = useState(current?.host ?? '')
  const [security, setSecurity] = useState<'starttls' | 'tls' | 'none'>(current?.security ?? 'starttls')
  const [port, setPort] = useState(current?.port ? String(current.port) : '')
  const [username, setUsername] = useState(current?.username ?? '')
  const [password, setPassword] = useState('')
  const [from, setFrom] = useState(current?.from ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.setSMTP({ host: host.trim(), security, port: port ? Number(port) : undefined, username: username.trim() || undefined,
        password: password || undefined, from: from.trim() })
      onDone()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="space-y-3">
      <p className="text-sm text-zinc-400">
        Alert emails go through an SMTP server you already have: Amazon SES, Resend, Postmark, Mailgun, Gmail, Microsoft 365 or your own.
        Slipway connects and signs in, to check, before saving.
      </p>
      <div className="grid gap-3 sm:grid-cols-[1fr_9rem_6rem]">
        <Field label="Server"><Input mono required value={host} onChange={(e) => setHost(e.target.value)} placeholder="smtp.resend.com" /></Field>
        <Field label="Security">
          <select value={security} onChange={(e) => setSecurity(e.target.value as typeof security)}
            className="h-9 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent">
            <option value="starttls">STARTTLS</option>
            <option value="tls">TLS</option>
            <option value="none">None (local relay)</option>
          </select>
        </Field>
        <Field label="Port"><Input mono inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))} placeholder={String(defaultPort[security])} /></Field>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label="User name"><Input mono value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" placeholder="often an API key name" /></Field>
        <Field label="Password"><Input mono type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password"
          placeholder={current?.password_set && username === current.username ? 'unchanged' : ''} /></Field>
      </div>
      <Field label="From" hint="The sender alerts come from. Your provider may require a verified domain.">
        <Input required value={from} onChange={(e) => setFrom(e.target.value)} placeholder="Slipway <alerts@example.com>" />
      </Field>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-2">
        {onCancel && <Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button>}
        <Button type="submit" variant="primary" busy={busy}>Check and save</Button>
      </div>
    </form>
  )
}
