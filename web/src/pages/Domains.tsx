import { useState, type ReactNode } from 'react'
import { api, type EdgeRules, type HeaderRule, type Service } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Button, Code, Empty, ErrorNote, Host, Icon, Input, Pill, Status, Time } from '../ui'
import { SleepCard } from './Sleep'
import { AddDomain } from './AddDomain'
import { dnsLabel } from './Provisioning'

// DomainsTab is a service's maintenance switch and, for each domain, its DNS,
// redirects, basic auth and response headers (ADR-053).
export function DomainsTab({ s, canEdit, onChanged }: { s: Service; canEdit: boolean; onChanged: () => void }) {
  const admin = useCan('admin')
  const dns = useResource(() => (admin ? api.dns() : Promise.resolve(undefined)), [admin])
  const [error, setError] = useState('')
  const [adding, setAdding] = useState(false)
  const managed = !!dns.data?.configured
  const toggle = async (host: string, proxied: boolean) => {
    setError('')
    try {
      await api.setDomainProxied(s.project, host, proxied)
      dns.reload()
      onChanged()
    } catch (e) {
      setError(message(e))
    }
  }
  const added = () => {
    setAdding(false)
    dns.reload()
    onChanged()
  }
  if (!s.domains.length) {
    if (s.spec.once) return <Empty>This app runs once per deploy and stops, so it has no domain.</Empty>
    if (!canEdit) return <Empty>This app has no domain, so it cannot be opened from the internet.</Empty>
    return (
      <div className="space-y-4 p-6">
        <div>
          <h3 className="text-sm font-medium text-zinc-200">Give {s.name} an address</h3>
          <p className="mt-1 text-sm text-zinc-400">Nobody can open it from the internet yet. Your other services can still reach it.</p>
        </div>
        <AddDomain s={s} onAdded={added} />
      </div>
    )
  }
  const m = s.maintenance
  return (
    <div className="space-y-6 p-6">
      {canEdit && (adding
        ? <AddDomain s={s} onAdded={added} onCancel={() => setAdding(false)} />
        : <div className="flex justify-end"><Button size="sm" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Add domain</Button></div>)}
      {error && <ErrorNote>{error}</ErrorNote>}
      {s.domains.map((d) => {
        const st = dns.data?.hosts.find((h) => h.host === d.host)
        return (
          <section key={d.host} aria-label={d.host} className="rounded-xl border border-line">
            <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line px-4 py-3">
              <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1.5 font-mono text-xs text-zinc-200 hover:underline">
                <Icon name="globe" className="size-3.5 text-zinc-500" /><span className="min-w-0"><Host name={d.host} /></span>
                <span className="shrink-0 whitespace-nowrap text-zinc-500">→ :{d.port || 80}</span>
              </a>
              {st && <Pill tone={st.state === 'managed' ? 'ok' : st.state === 'error' ? 'bad' : st.state === 'conflict' || st.state === 'no_address' ? 'warn' : 'idle'}>DNS: {dnsLabel[st.state]}</Pill>}
              {(managed || d.proxied) && (
                <label className="ml-auto flex items-center gap-1.5 text-xs text-zinc-400" title="Send this domain's records through Cloudflare's proxy">
                  <input type="checkbox" checked={!!d.proxied} disabled={!canEdit} onChange={(e) => toggle(d.host, e.target.checked)} />
                  Cloudflare proxy
                </label>
              )}
              {canEdit && <DomainActions key={d.port} s={s} host={d.host} port={d.port || 80} onChanged={added} />}
              {st && st.state !== 'managed' && st.message && <span className="w-full text-xs text-zinc-500">{st.message}</span>}
            </header>
            <Fold label="Redirects, password and headers" note={rulesNote(d.rules)} open={!!rulesNote(d.rules)}>
            <RulesEditor key={JSON.stringify(d.rules ?? {})} project={s.project} host={d.host} rules={d.rules} canEdit={canEdit} onSaved={onChanged} />
            </Fold>
          </section>
        )
      })}
      <SleepCard s={s} canEdit={canEdit} onChanged={onChanged} />
      <MaintenanceCard key={JSON.stringify([m?.title, m?.message, m?.retry_after_seconds, m?.allow])}
        s={s} canEdit={canEdit} onChanged={onChanged} />
    </div>
  )
}

// rulesNote counts a domain's rules, in words; empty without any.
function rulesNote(r?: EdgeRules): string {
  const n = (r?.redirects?.length ?? 0) + (r?.basic_auth?.length ?? 0) + (r?.headers?.length ?? 0)
  return n ? `${n} set` : ''
}

// Fold hides what few people need until they ask for it.
function Fold({ label, note, open, children }: { label: string; note?: string; open?: boolean; children: ReactNode }) {
  return (
    <details open={open} className="group/fold">
      <summary className="flex cursor-pointer list-none items-center gap-2 rounded-b-xl px-4 py-2.5 text-sm text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-accent [&::-webkit-details-marker]:hidden">
        <Icon name="chevron" className="size-3.5 -rotate-90 transition-transform group-open/fold:rotate-0" />{label}
        {note && <span className="text-xs text-zinc-500">{note}</span>}
      </summary>
      <div className="border-t border-line">{children}</div>
    </details>
  )
}

// DomainActions changes the port a domain routes to, or takes the domain off,
// asking in place first.
function DomainActions({ s, host, port, onChanged }: { s: Service; host: string; port: number; onChanged: () => void }) {
  const [open, setOpen] = useState<'' | 'port' | 'remove'>('')
  const [value, setValue] = useState(String(port))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const p = Number(value)
  const run = async (what: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    try {
      await what()
      setOpen('')
      onChanged()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  if (!open) {
    return (
      <span className="ml-auto flex gap-1">
        <Button size="sm" variant="ghost" aria-label={`Change the port of ${host}`} onClick={() => setOpen('port')}>Change port</Button>
        <Button size="sm" variant="ghost" aria-label={`Remove ${host}`} onClick={() => setOpen('remove')}>Remove</Button>
      </span>
    )
  }
  return (
    <div className="w-full space-y-2">
      <form className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2 text-xs text-zinc-300"
        onSubmit={(e) => {
          e.preventDefault()
          if (open === 'remove') void run(() => api.removeServiceDomain(s.project, s.environment, s.name, host))
          else if (p >= 1 && p <= 65535) void run(() => api.setServiceDomain(s.project, s.environment, s.name, host, p))
        }}>
        {open === 'port' ? (
          <label className="flex items-center gap-2">App port <Input autoFocus value={value} onChange={(e) => setValue(e.target.value.replace(/\D/g, ''))} className="w-20" inputMode="numeric" /></label>
        ) : <span className="min-w-0">Remove {host}? It stops working at once, and its rules below are deleted.</span>}
        <span className="flex items-center gap-1.5">
          <Button size="sm" type="submit" variant={open === 'remove' ? 'danger' : 'accent'} busy={busy}
            disabled={open === 'port' && (p < 1 || p > 65535 || p === port)}>{open === 'remove' ? 'Yes, remove' : 'Save'}</Button>
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => { setOpen(''); setValue(String(port)) }}>Cancel</Button>
        </span>
      </form>
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

const area = 'w-full rounded-lg border border-line bg-canvas px-2.5 py-2 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none disabled:opacity-60'
const select = 'h-8 shrink-0 rounded-lg border border-line bg-canvas px-2 text-xs text-zinc-200 focus:border-accent focus:outline-none disabled:opacity-60'

// MaintenanceCard turns maintenance mode on and off, asking in place first,
// and edits the page visitors then get.
function MaintenanceCard({ s, canEdit, onChanged }: { s: Service; canEdit: boolean; onChanged: () => void }) {
  const m = s.maintenance
  const on = !!m?.enabled
  const [title, setTitle] = useState(m?.title ?? '')
  const [text, setText] = useState(m?.message ?? '')
  const [minutes, setMinutes] = useState(m?.retry_after_seconds ? String(m.retry_after_seconds / 60) : '')
  const [allow, setAllow] = useState((m?.allow ?? []).join('\n'))
  const [asking, setAsking] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const seconds = minutes.trim() === '' ? 0 : Math.round(Number(minutes) * 60)
  const valid = minutes.trim() === '' || (seconds >= 1 && seconds <= 7 * 24 * 3600)
  const list = allow.split(/[\s,]+/).filter(Boolean)
  const changed = title.trim() !== (m?.title ?? '') || text.trim() !== (m?.message ?? '') ||
    seconds !== (m?.retry_after_seconds ?? 0) || list.join(' ') !== (m?.allow ?? []).join(' ')
  const proxied = s.domains.filter((d) => d.proxied).map((d) => d.host)
  const hosts = s.domains.map((d) => d.host).join(', ')

  const save = async (enabled: boolean) => {
    setBusy(true)
    setError('')
    try {
      await api.setMaintenance(s.project, s.environment, s.name, {
        enabled, title: title.trim(), message: text.trim(), retry_after_seconds: seconds, allow: list,
      })
      setAsking(false)
      onChanged()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section aria-label="Maintenance mode" className={`rounded-xl border ${on ? 'border-accent/50 bg-accent/5' : 'border-line'}`}>
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3">
        <div>
          <h3 className="text-sm font-medium text-zinc-200">Maintenance mode</h3>
          <div className="mt-0.5 text-xs">
            {on
              ? <Status tone="warn">On: visitors get a 503 page{m?.since && <> since <Time iso={m.since} /></>}</Status>
              : <Status tone="idle">Off: visitors reach the app</Status>}
          </div>
        </div>
        {canEdit && !asking && (
          <Button size="sm" variant={on ? 'accent' : 'secondary'} disabled={!valid} onClick={() => setAsking(true)}>
            {on ? 'Turn off' : 'Turn on'}
          </Button>
        )}
        {asking && (
          <div role="group" aria-label="Confirm" className="flex w-full flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2">
            <span className="min-w-0 text-xs text-zinc-300">
              {on ? <>Let visitors of {hosts} reach the app again?</> : <>Show visitors of {hosts} the maintenance page until you turn it off?</>}
            </span>
            <span className="flex items-center gap-1.5">
              <Button size="sm" variant="accent" busy={busy} onClick={() => save(!on)}>{on ? 'Yes, turn off' : 'Yes, turn on'}</Button>
              <Button size="sm" variant="ghost" disabled={busy} onClick={() => setAsking(false)}>Cancel</Button>
            </span>
          </div>
        )}
      </header>
      <Fold label="What visitors see" open={on}>
      <form className="space-y-3 px-4 py-3" onSubmit={(e) => { e.preventDefault(); if (canEdit && changed && valid && !busy) void save(on) }}>
        <fieldset disabled={!canEdit || busy} className="space-y-3">
          <Labelled label="Title">
            <Input value={title} maxLength={120} placeholder="Down for maintenance" onChange={(e) => setTitle(e.target.value)} />
          </Labelled>
          <Labelled label="Message">
            <textarea value={text} maxLength={2000} rows={2} placeholder="We're making some changes and will be back shortly."
              onChange={(e) => setText(e.target.value)} className={area} />
          </Labelled>
          <Labelled label="Retry after" hint="minutes; sent in the Retry-After header">
            <span className="block w-28"><Input type="number" min={0} max={10080} step="any" value={minutes} placeholder="10" onChange={(e) => setMinutes(e.target.value)} /></span>
          </Labelled>
          <Labelled label="Still reach the app" hint="IP addresses or CIDR ranges, one per line. Visitors over IPv6 on a default Docker install, or from the server itself, always get the page.">
            <textarea value={allow} rows={2} spellCheck={false} placeholder={'203.0.113.7\n198.51.100.0/24'}
              onChange={(e) => setAllow(e.target.value)} className={`${area} font-mono text-xs`} />
          </Labelled>
        </fieldset>
        {proxied.length > 0 && list.length > 0 && (
          <div className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs text-amber-300">
            {proxied.join(', ')} goes through Cloudflare’s proxy, so the server sees Cloudflare’s address, not the visitor’s:
            the list above does not work there.
          </div>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        {canEdit && changed && (
          <div className="flex justify-end">
            <Button size="sm" type="submit" busy={busy} disabled={!valid}>Save page</Button>
          </div>
        )}
      </form>
      </Fold>
    </section>
  )
}

function Labelled({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <label className="grid gap-1 sm:grid-cols-[9rem_1fr] sm:gap-3">
      <span className="pt-1.5 text-xs text-zinc-500">{label}</span>
      <span className="min-w-0">
        {children}
        {hint && <span className="mt-1 block text-xs text-zinc-500">{hint}</span>}
      </span>
    </label>
  )
}

type RedirectRow = { from: string; to: string; status: number }
type UserRow = { username: string; password: string; password_set: boolean }

// RulesEditor edits one domain's redirects, basic auth users and response
// headers, saved together.
function RulesEditor({ project, host, rules, canEdit, onSaved }: {
  project: string
  host: string
  rules?: EdgeRules
  canEdit: boolean
  onSaved: () => void
}) {
  const initial = () => ({
    redirects: (rules?.redirects ?? []).map((r): RedirectRow => ({ from: r.from ?? '/*', to: r.to, status: r.status ?? 301 })),
    users: (rules?.basic_auth ?? []).map((u): UserRow => ({ username: u.username, password: '', password_set: !!u.password_set })),
    headers: (rules?.headers ?? []).map((h): HeaderRule => ({ action: h.action, name: h.name, value: h.value ?? '' })),
  })
  const [draft, setDraft] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const changed = JSON.stringify(draft) !== JSON.stringify(initial())
  const { redirects, users, headers } = draft

  const edit = <K extends 'redirects' | 'users' | 'headers'>(key: K, i: number, patch: Partial<(typeof draft)[K][number]>) =>
    setDraft((d) => ({ ...d, [key]: d[key].map((row, j) => (j === i ? { ...row, ...patch } : row)) }))
  const remove = (key: 'redirects' | 'users' | 'headers', i: number) =>
    setDraft((d) => ({ ...d, [key]: d[key].filter((_, j) => j !== i) }))

  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setDomainRules(project, host, {
        redirects: redirects.map((r) => ({ from: r.from.trim(), to: r.to.trim(), status: r.status })),
        basic_auth: users.map((u) => ({ username: u.username.trim(), ...(u.password ? { password: u.password } : {}) })),
        headers: headers.map((h) => ({ action: h.action, name: h.name.trim(), ...(h.action === 'remove' ? {} : { value: h.value }) })),
      })
      onSaved()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }

  const drop = (key: 'redirects' | 'users' | 'headers', i: number, what: string) =>
    canEdit && (
      <Button size="sm" variant="ghost" aria-label={`Remove ${what}`} title={`Remove ${what}`} onClick={() => remove(key, i)}>
        <Icon name="x" className="size-3.5" />
      </Button>
    )

  return (
    <form className="space-y-4 px-4 py-3" onSubmit={(e) => { e.preventDefault(); if (changed && !busy) void save() }}>
      <fieldset disabled={!canEdit || busy} className="space-y-4">
        <Group title="Redirects" none={!redirects.length} empty="None" canEdit={canEdit} add="Add redirect"
          hint={<>From is a path such as <Code>/old</Code>, or <Code>/blog/*</Code> for all under it. A target ending in <Code>/*</Code> keeps the rest of the path.</>}
          onAdd={() => setDraft((d) => ({ ...d, redirects: [...d.redirects, { from: '/*', to: '', status: 301 }] }))}>
          {redirects.map((r, i) => (
            <div key={i} className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
              <Input mono aria-label="From path" value={r.from} placeholder="/*" onChange={(e) => edit('redirects', i, { from: e.target.value })} className="sm:w-40 sm:shrink-0" />
              <span className="text-zinc-500">→</span>
              <Input mono aria-label="To path or URL" value={r.to} required placeholder="https://www.example.com/*" onChange={(e) => edit('redirects', i, { to: e.target.value })} />
              <select aria-label="Status code" value={r.status} onChange={(e) => edit('redirects', i, { status: Number(e.target.value) })} className={select}>
                {[301, 302, 307, 308].map((c) => <option key={c} value={c}>{c}</option>)}
              </select>
              {drop('redirects', i, 'redirect')}
            </div>
          ))}
        </Group>
        <Group title="Password protection" none={!users.length} empty="Open to everyone" canEdit={canEdit} add="Add user"
          hint="Visitors sign in with HTTP basic auth. Passwords are stored hashed and never shown again. The domain’s uptime check then counts the 401 as up, so it no longer sees whether the app is."
          onAdd={() => setDraft((d) => ({ ...d, users: [...d.users, { username: '', password: '', password_set: false }] }))}>
          {users.map((u, i) => (
            <div key={i} className="flex items-center gap-2">
              <Input aria-label="Username" value={u.username} required placeholder="username" autoComplete="off" onChange={(e) => edit('users', i, { username: e.target.value })} />
              <Input type="password" aria-label="Password" value={u.password} autoComplete="new-password" minLength={8} maxLength={72}
                placeholder={u.password_set ? 'unchanged' : 'password, 8 or more characters'} onChange={(e) => edit('users', i, { password: e.target.value })} />
              {!u.password_set && !u.password && u.username && <Pill tone="warn">No password</Pill>}
              {drop('users', i, 'user')}
            </div>
          ))}
        </Group>
        <Group title="Response headers" none={!headers.length} empty="None" canEdit={canEdit} add="Add header"
          onAdd={() => setDraft((d) => ({ ...d, headers: [...d.headers, { action: 'set', name: '', value: '' }] }))}>
          {headers.map((h, i) => (
            <div key={i} className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
              <select aria-label="Action" value={h.action} onChange={(e) => edit('headers', i, { action: e.target.value as HeaderRule['action'] })} className={select}>
                <option value="set">Set</option><option value="add">Add</option><option value="remove">Remove</option>
              </select>
              <Input mono aria-label="Header name" value={h.name} required placeholder="X-Frame-Options" onChange={(e) => edit('headers', i, { name: e.target.value })} className="sm:w-52 sm:shrink-0" />
              <Input mono aria-label="Header value" value={h.action === 'remove' ? '' : h.value} disabled={h.action === 'remove'} required={h.action !== 'remove'}
                placeholder={h.action === 'remove' ? '' : 'DENY'} onChange={(e) => edit('headers', i, { value: e.target.value })} />
              {drop('headers', i, 'header')}
            </div>
          ))}
        </Group>
      </fieldset>
      {error && <ErrorNote>{error}</ErrorNote>}
      {canEdit && changed && (
        <div className="flex justify-end gap-2">
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => { setDraft(initial()); setError('') }}>Discard</Button>
          <Button size="sm" variant="accent" type="submit" busy={busy}>Save rules</Button>
        </div>
      )}
    </form>
  )
}

function Group({ title, hint, empty, none, canEdit, add, onAdd, children }: {
  title: string
  hint?: ReactNode
  empty: string
  none: boolean
  canEdit: boolean
  add: string
  onAdd: () => void
  children: ReactNode
}) {
  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <h4 className="text-xs font-medium text-zinc-400">{title}</h4>
        {canEdit && <Button size="sm" variant="ghost" onClick={onAdd}><Icon name="plus" className="size-3.5" /> {add}</Button>}
      </div>
      {none ? <div className="text-xs text-zinc-500">{empty}</div> : children}
      {!none && hint && <div className="text-xs text-zinc-500">{hint}</div>}
    </div>
  )
}
