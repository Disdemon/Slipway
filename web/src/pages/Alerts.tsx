import { useState, type FormEvent, type ReactNode } from 'react'
import { RulesCard } from './AlertRules'
import { api, type Alert, type AlertChannel, type AlertRule, type SMTPSettings } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Field, Icon, Input, Modal, StatusDot, Time, duration, localTimes, Loading, Page } from '../ui'

// Alerts (ADR-014, ADR-023, ADR-054, ADR-082): built-in rules send to the
// channels below when a condition starts and when it ends. Each channel gets
// every rule, or the ones picked for it.

type Kind = AlertChannel['kind']
type ChannelField = {
  key: 'url' | 'token' | 'user_key' | 'bot_token' | 'chat_id' | 'recipients'
  label: string
  placeholder?: string
  secret?: boolean
  optional?: boolean
  options?: [value: string, label: string][]
}
type KindInfo = { label: string; group: string; fields: ChannelField[]; help: ReactNode }
const webhookURL = (placeholder: string): ChannelField[] => [{ key: 'url', label: 'Webhook URL', placeholder }]

// kinds are the services alerts go to: what each needs and where to find it.
const kinds: Record<Kind, KindInfo> = {
  discord: { label: 'Discord', group: 'Chat', fields: webhookURL('https://discord.com/api/webhooks/…'),
    help: 'In Discord, open the channel’s settings, then Integrations, then Webhooks, and copy the webhook’s URL.' },
  slack: { label: 'Slack', group: 'Chat', fields: webhookURL('https://hooks.slack.com/services/…'),
    help: 'In Slack, add the Incoming Webhooks app to a channel (api.slack.com/apps → Incoming Webhooks) and copy its webhook URL.' },
  teams: { label: 'Microsoft Teams', group: 'Chat', fields: webhookURL('https://….logic.azure.com/workflows/…'),
    help: 'In Teams, open the channel’s menu, then Workflows, and pick the one that posts to a channel when a webhook request is received. Copy the address it shows at the end.' },
  googlechat: { label: 'Google Chat', group: 'Chat', fields: webhookURL('https://chat.googleapis.com/v1/spaces/…'),
    help: 'In the space’s menu, open Apps & integrations, then Webhooks, add one and copy its URL.' },
  mattermost: { label: 'Mattermost or Rocket.Chat', group: 'Chat', fields: webhookURL('https://chat.example.com/hooks/…'),
    help: 'Add an incoming webhook under Integrations and copy its URL.' },
  telegram: { label: 'Telegram', group: 'Chat', fields: [{ key: 'bot_token', label: 'Bot token', placeholder: '123456789:AA…', secret: true }, { key: 'chat_id', label: 'Chat ID', placeholder: '-1001234567890' }],
    help: 'Create a bot with @BotFather and add it to the chat, as an admin for a channel. After a message in the chat, https://api.telegram.org/bot<token>/getUpdates shows the chat’s ID.' },
  ntfy: { label: 'ntfy', group: 'Phone and on call', fields: [{ key: 'url', label: 'Topic’s address, on ntfy.sh or your own server', placeholder: 'https://ntfy.sh/my-topic' }, { key: 'token', label: 'Access token', placeholder: 'tk_…', secret: true, optional: true }],
    help: 'Subscribe to the topic in the ntfy app. Without a token, anyone who knows a topic’s name on a public server can read it, so pick one that is hard to guess.' },
  gotify: { label: 'Gotify', group: 'Phone and on call', fields: [{ key: 'url', label: 'Server address', placeholder: 'https://gotify.example.com' }, { key: 'token', label: 'Application token', secret: true }],
    help: 'In Gotify, open Apps, create an application and copy its token.' },
  pushover: { label: 'Pushover', group: 'Phone and on call', fields: [{ key: 'user_key', label: 'User or group key', secret: true }, { key: 'token', label: 'API token', secret: true }],
    help: 'Your user key is on the page you see after signing in at pushover.net. For the token, create an application there.' },
  pagerduty: { label: 'PagerDuty', group: 'Phone and on call', fields: [{ key: 'token', label: 'Integration key', secret: true }, { key: 'url', label: 'Account region', options: [['', 'United States'], ['https://events.eu.pagerduty.com', 'Europe']] }],
    help: 'In PagerDuty, open the service to page, then Integrations, and add Events API V2. An account in Europe has eu in its address. An alert opens an incident, and closes it when it is over.' },
  email: { label: 'Email', group: 'Other', fields: [{ key: 'recipients', label: 'Addresses', placeholder: 'ops@example.com, you@example.com' }],
    help: 'Up to 20 addresses, separated by commas. Emails go through the SMTP server set in Settings.' },
  webhook: { label: 'Webhook', group: 'Other', fields: [{ key: 'url', label: 'URL', placeholder: 'https://example.com/dokforge-alerts' }],
    help: <>DokForge POSTs JSON and signs it: <Code>X-Dokforge-Signature: v1=hex(HMAC-SHA256(secret, timestamp + "." + body))</Code>, with the timestamp in <Code>X-Dokforge-Timestamp</Code>.</> },
}
const kindGroups = ['Chat', 'Phone and on call', 'Other']

export function Alerts() {
  const admin = useCan('admin')
  const alerts = useResource(['alerts', false], () => api.alerts())
  const list = alerts.data ?? []
  const firing = list.filter((a) => a.firing)
  const resolved = list.filter((a) => !a.firing)
  return (
    <Page title="Alerts" about="DokForge checks its rules every 30 seconds, and tells your channels when something goes wrong and when it is fixed.">
      {alerts.error && <ErrorNote>{alerts.error}</ErrorNote>}

      <div className="grid items-start gap-6 3xl:grid-cols-2">
      <div className="contents 3xl:grid 3xl:gap-6">
      {!alerts.data ? !alerts.error && <Card title="Firing"><Loading rows={2} /></Card> : <Card title={<>Firing <span className="ml-1 text-xs font-normal text-zinc-500">{firing.length}</span></>}>
        {firing.length === 0
          ? <div className="flex items-center gap-2 px-5 py-4 text-sm text-zinc-400"><Icon name="check" className="size-4 text-emerald-400" /> Nothing is wrong right now.</div>
          : <ul className="divide-y divide-line">{firing.map((a) => <AlertRow key={a.id} a={a} />)}</ul>}
      </Card>}
      {resolved.length > 0 && (
        <Card title="Resolved" className="order-1">
          <ul className="divide-y divide-line">{resolved.slice(0, 50).map((a) => <AlertRow key={a.id} a={a} />)}</ul>
        </Card>
      )}
      </div>
      <div className="grid min-w-0 gap-6">
        {admin ? <ChannelsCard /> : <Card title="Channels"><p className="px-5 py-4 text-sm text-zinc-400">An admin sets where alerts are sent, such as a chat or email.</p></Card>}
        <RulesCard />
      </div>
      </div>
    </Page>
  )
}

function AlertRow({ a }: { a: Alert }) {
  const subject = a.service && a.project
    ? <Link to={servicePath(a.project, a.environment ?? '', a.service)} className="font-medium text-zinc-100 hover:underline">{a.subject}</Link>
    : a.node_id ? <Link to="/servers" className="font-medium text-zinc-100 hover:underline">{a.subject}</Link>
      : <span className="font-medium text-zinc-100">{a.subject}</span>
  return (
    <li className="flex items-start gap-3 px-5 py-3 text-sm">
      <span className="flex h-5 items-center"><StatusDot tone={a.firing ? 'bad' : 'ok'} /><span className="sr-only">{a.firing ? 'Firing' : 'Resolved'}</span></span>
      <div className="min-w-0 flex-1">
        <div>{subject}</div>
        <p className="mt-0.5 text-zinc-400">{localTimes(a.message)}</p>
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

function ChannelsCard() {
  const channels = useResource(['alert-channels'], api.alertChannels)
  const rules = useResource(['alert-rules', ''], () => api.alertRules())
  const smtp = useResource(['smtp'], api.smtp)
  const [editRules, setEditRules] = useState<AlertChannel | null>(null)
  const [kind, setKind] = useState<Kind>('discord')
  const [name, setName] = useState('')
  const [values, setValues] = useState<Partial<Record<ChannelField['key'], string>>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [created, setCreated] = useState<AlertChannel | null>(null)
  // The form is there at once when there is no channel yet.
  const [adding, setAdding] = useState(false)
  // The button and the form take each other's place, and the focus goes along.
  const [opened, setOpened] = useState(false)
  const [testing, setTesting] = useState('')
  const [tested, setTested] = useState<{ id: string; error?: string } | null>(null)
  const [remove, setRemove] = useState<AlertChannel | null>(null)

  const add = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      const { recipients, ...rest } = values
      const c = await api.addAlertChannel({ kind, name: name.trim() || kinds[kind].label, ...rest, ...(recipients !== undefined && { recipients: recipients.split(',').map((x) => x.trim()).filter(Boolean) }) })
      setCreated(c.secret ? c : null)
      setName('')
      setValues({})
      setAdding(false)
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
  const noSMTP = kind === 'email' && smtp.data?.configured === false
  const selectClass = 'h-9 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'
  return (
    <Card title="Channels" actions={list.length > 0 && !adding && <Button size="sm" autoFocus={opened} onClick={() => { setAdding(true); setOpened(true) }}><Icon name="plus" className="size-3.5" /> Add a channel</Button>}>
      {channels.error && <div className="px-5 py-4"><ErrorNote>{channels.error}</ErrorNote></div>}
      {!channels.data && !channels.error && <Loading rows={2} />}
      {channels.data?.length === 0 && <Empty>No channels yet: alerts are only shown here.</Empty>}
      {list.length > 0 && (
        <ul className="divide-y divide-line">
          {list.map((c) => (
            <li key={c.id} className="px-5 py-3 text-sm">
              <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                <span className="w-20 shrink-0 text-xs text-zinc-500 max-sm:hidden">{kinds[c.kind]?.label ?? c.kind}</span>
                <div className="min-w-0 flex-1 max-sm:basis-full">
                  {c.name !== kinds[c.kind]?.label && <div className="text-xs text-zinc-500 sm:hidden">{kinds[c.kind]?.label ?? c.kind}</div>}
                  <div className="font-medium text-zinc-100">{c.name}</div>
                  {c.kind !== 'pushover' && <div className="truncate font-mono text-xs text-zinc-500">{c.kind === 'email' ? c.recipients?.join(', ') : c.kind === 'telegram' ? `chat ${c.chat_id}` : c.url}</div>}
                  <button type="button" onClick={() => setEditRules(c)} className="mt-0.5 text-left text-xs text-zinc-400 hover:text-zinc-100"
                    title="Choose which alerts this channel gets">
                    {rulesSummary(c.rules, rules.data)} <span className="text-zinc-500">· change</span>
                  </button>
                </div>
                <div className="text-right text-xs text-zinc-500 max-sm:mr-auto max-sm:text-left">
                  {c.last_sent_at ? <>Last sent <Time iso={c.last_sent_at} /></> : 'Nothing sent yet'}
                  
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
      {(adding || channels.data?.length === 0 || created) && <form onSubmit={add} className={`space-y-3 px-5 py-4 ${list.length ? 'border-t border-line' : ''}`}>
        <h3 className="text-sm font-medium text-zinc-100">Add a channel</h3>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Send to">
            <select value={kind} autoFocus={adding} onChange={(e) => { setKind(e.target.value as Kind); setValues({}); setError('') }} className={selectClass}>
              {kindGroups.map((g) => (
                <optgroup key={g} label={g}>
                  {(Object.keys(kinds) as Kind[]).filter((k) => kinds[k].group === g).map((k) => <option key={k} value={k}>{kinds[k].label}</option>)}
                </optgroup>
              ))}
            </select>
          </Field>
          <Field label="Name (optional)"><Input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} placeholder={kinds[kind].label} /></Field>
          {!noSMTP && <p className="text-xs leading-relaxed text-zinc-400 [overflow-wrap:anywhere] sm:col-span-2">{kinds[kind].help}</p>}
          {kinds[kind].fields.map((f, _, all) => (
            <div key={`${kind} ${f.key}`} className={all.length === 1 ? 'sm:col-span-2' : ''}>
              <Field label={f.optional ? `${f.label} (optional)` : f.label}>
                {f.options ? (
                  <select value={values[f.key] ?? ''} onChange={(e) => setValues({ ...values, [f.key]: e.target.value })} className={selectClass}>
                    {f.options.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
                  </select>
                ) : (
                  <Input mono type={f.secret ? 'password' : 'text'} autoComplete={f.secret ? 'new-password' : 'off'} spellCheck={false} required={!f.optional} disabled={noSMTP}
                    value={values[f.key] ?? ''} onChange={(e) => setValues({ ...values, [f.key]: e.target.value })} placeholder={f.placeholder} />
                )}
              </Field>
            </div>
          ))}
        </div>
        {noSMTP ? (
          <p className="text-xs text-amber-300">
            Set up an SMTP server first, in <Link to="/settings#notifications" className="underline">Settings → Alerts and email</Link>.
          </p>
        ) : (
          <p className="text-xs leading-relaxed text-zinc-500 [overflow-wrap:anywhere]">
            {kinds[kind].fields.some((f) => f.secret) && 'DokForge keeps keys and tokens encrypted and never shows them again. '}A new channel gets every alert until you choose some. Press Send test once it is added.
          </p>
        )}
        {error && <ErrorNote>{error[0].toUpperCase() + error.slice(1)}</ErrorNote>}
        <div className="flex justify-end gap-2">{list.length > 0 && <Button variant="ghost" onClick={() => { setAdding(false); setCreated(null); setError('') }}>{created ? 'Close' : 'Cancel'}</Button>}<Button type="submit" variant="primary" busy={busy} disabled={noSMTP}>Add channel</Button></div>
        {created?.secret && (
          <div className="space-y-2 rounded-lg border border-emerald-500/25 bg-emerald-500/10 p-3 text-sm">
            <div>Webhook <span className="font-medium">{created.name}</span> added. Its signing secret is shown only now:</div>
            <div className="flex items-center gap-2 rounded-lg border border-line bg-canvas py-1 pl-3 pr-1 font-mono text-xs">
              <span className="min-w-0 flex-1 truncate">{created.secret}</span><CopyButton text={created.secret} />
            </div>
          </div>
        )}
      </form>}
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
          <span><span className="text-zinc-100">Every alert</span><span className="block text-xs text-zinc-500">Including rules added in later versions of DokForge.</span></span>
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
  const res = useResource(['smtp'], api.smtp)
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
        {!s ? <Loading rows={2} className="" /> : editing || !s.configured ? (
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
        DokForge connects and signs in, to check, before saving.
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
          placeholder={current?.password_set && username === current.username && host.trim().toLowerCase() === current.host?.toLowerCase() ? 'unchanged' : ''} /></Field>
      </div>
      <Field label="From" hint="The sender alerts come from. Your provider may require a verified domain.">
        <Input required value={from} onChange={(e) => setFrom(e.target.value)} placeholder="DokForge <alerts@example.com>" />
      </Field>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-2">
        {onCancel && <Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button>}
        <Button type="submit" variant="primary" busy={busy}>Check and save</Button>
      </div>
    </form>
  )
}
