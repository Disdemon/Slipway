import { useEffect, useState, type ReactNode } from 'react'
import { api, type Domain, type EdgeRules, type HeaderRule, type HostDNS, type Service } from '../api'
import { useResource } from '../live'
import { plural } from '../cluster'
import { Link, servicePath } from '../router'
import { Button, Code, Empty, ErrorNote, Host, Icon, Input, Pill, Status, Time, toast, Switch } from '../ui'
import { SleepCard } from './Sleep'
import { StillThere } from './Beside'
import { AddDomain } from './AddDomain'
import { dnsLabel } from './Provisioning'

// DomainsTab is a service's maintenance switch and, for each domain, its DNS,
// paths (ADR-079), redirects, basic auth and response headers (ADR-053).
export function DomainsTab({ s, siblings, canEdit, onChanged }: { s: Service; siblings: Service[]; canEdit: boolean; onChanged: () => void }) {
  const dns = useResource(['project-dns', s.project], () => api.projectDNS(s.project))
  const [error, setError] = useState('')
  const [adding, setAdding] = useState(false)
  const managed = !!dns.data?.configured
  const through = (host: string) => dns.data?.hosts.find((h) => h.host === host)?.tunnel
  const set = async (host: string, change: { proxied?: boolean; no_cache?: boolean }) => {
    setError('')
    try {
      await api.setDomainCloudflare(s.project, host, change)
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
  // Records follow a change a moment later, and tell of a tunnel that starts.
  const { reload } = dns
  useEffect(() => {
    if (!managed) return
    const t = setInterval(reload, 10_000)
    return () => clearInterval(t)
  }, [managed, reload])
  if (!s.domains.length) {
    if (s.spec.once) return <Empty>This app runs once per deploy and stops, so it has no domain.</Empty>
    const reached = <ReachedAt s={s} />
    const maintenance = <MaintenanceCard key={maintenanceKey(s)} s={s} canEdit={canEdit} onChanged={onChanged} />
    if (!canEdit) return s.path_of?.length ? <div className="space-y-6 p-6">{reached}{maintenance}</div> : <Empty>This app has no domain, so it cannot be opened from the internet.</Empty>
    if (s.path_of?.length && !adding) return (
      <div className="space-y-6 p-6">
        {reached}
        {maintenance}
        <div className="flex justify-end"><Button size="sm" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Add a domain of its own</Button></div>
      </div>
    )
    return (
      <div className="space-y-4 p-6">
        {reached}
        <div>
          <h3 className="text-sm font-medium text-zinc-200">Give {s.name} an address</h3>
          <p className="mt-1 text-sm text-zinc-400">{s.path_of?.length ? 'Its own domain, beside the address above.' : 'Nobody can open it from the internet yet. Your other services can still reach it.'}</p>
        </div>
        <AddDomain s={s} managed={managed} onAdded={added} />
      </div>
    )
  }
  return (
    <div className="space-y-6 p-6">
      {canEdit && (adding
        ? <AddDomain s={s} managed={managed} onAdded={added} onCancel={() => setAdding(false)} />
        : <div className="flex justify-end"><Button size="sm" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Add domain</Button></div>)}
      {error && <ErrorNote>{error}</ErrorNote>}
      <ReachedAt s={s} />
      {s.domains.map((d) => {
        const st = dns.data?.hosts.find((h) => h.host === d.host)
        // Beside its paths and headers, unless the domain is at Cloudflare.
        const known = !!d.proxied || !!st?.zone
        const cloudflare = !d.host.endsWith('.sslip.io') &&
          <Cloudflare d={d} st={st} managed={managed} project={s.project} canEdit={canEdit} onSet={(change) => set(d.host, change)} onCleared={dns.reload} />
        return (
          <section key={d.host} aria-label={d.host} className="rounded-xl border border-line">
            <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line px-4 py-3">
              <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1.5 font-mono text-xs text-zinc-200 hover:underline">
                <Icon name="globe" className="size-3.5 text-zinc-500" /><span className="min-w-0"><Host name={d.host} /></span>
                {!s.spec.site && <span className="shrink-0 whitespace-nowrap text-zinc-500">→ :{d.port || 80}</span>}
              </a>
              {st && <Pill tone={st.state === 'managed' ? 'ok' : st.state === 'error' ? 'bad' : st.state === 'conflict' || st.state === 'no_address' ? 'warn' : 'idle'}>DNS: {dnsLabel[st.state]}</Pill>}
              {canEdit && <DomainActions key={d.port} s={s} host={d.host} port={d.port || 80} onChanged={added} />}
              {st && st.state !== 'managed' && st.message && <span className="w-full text-xs text-zinc-500">{st.message}</span>}
            </header>
            <StillThere host={d.host} />
            {known && cloudflare}
            <Fold label={known || !cloudflare ? 'Paths, redirects, password and headers' : 'Paths, redirects, password, headers and Cloudflare'} note={rulesNote(d.rules)} open={!!rulesNote(d.rules)}>
            {!known && cloudflare}
            <RulesEditor key={JSON.stringify(d.rules ?? {})} s={s} siblings={siblings} host={d.host} rules={d.rules} canEdit={canEdit} onSaved={onChanged} />
            </Fold>
          </section>
        )
      })}
      {!s.spec.site && <SleepCard s={s} canEdit={canEdit} onChanged={onChanged} />}
      <MaintenanceCard key={maintenanceKey(s)} s={s} canEdit={canEdit} onChanged={onChanged} through={through} />
    </div>
  )
}

// Cloudflare says whether a domain's visitors come through Cloudflare, and
// what that may store of it (ADR-087).
function Cloudflare({ d, st, managed, project, canEdit, onSet, onCleared }: {
  d: Domain
  st?: HostDNS
  managed: boolean
  project: string
  canEdit: boolean
  onSet: (change: { proxied?: boolean; no_cache?: boolean }) => Promise<void>
  onCleared: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const on = !!d.proxied || !!st?.tunnel
  const clear = async () => {
    setBusy(true)
    setError('')
    try {
      await api.clearCache(project, d.host)
      toast(`Cloudflare gets ${d.host} from your server again`)
      onCleared()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  // Without a token somebody may still have set the record by hand.
  if (!on && !canEdit) return null
  return (
    <div className="space-y-2 border-b border-line px-4 py-2.5 text-xs text-zinc-400">
      <div className="flex min-h-7 flex-wrap items-center gap-x-5 gap-y-2">
        {st?.tunnel ? (
          <span className="flex items-center gap-1.5 text-zinc-300"><Icon name="lock" className="size-3.5 text-accent-strong" /> Visitors come through Cloudflare’s tunnel</span>
        ) : (
          <label className="flex items-center gap-2 text-zinc-300">
            <Switch checked={!!d.proxied} disabled={!canEdit} onChange={(e) => onSet({ proxied: e.target.checked })} />
            Visitors come through Cloudflare
          </label>
        )}
        {on && (
          <label className="flex items-center gap-2">
            <Switch checked={!d.no_cache} disabled={!canEdit} onChange={(e) => onSet({ no_cache: !e.target.checked })} />
            It may store files to answer faster
          </label>
        )}
        {on && st?.zone && canEdit && <Button size="sm" className="ml-auto" busy={busy} onClick={clear}><Icon name="refresh" className="size-3.5" /> Clear stored files</Button>}
      </div>
      {!on && st?.zone && <p className="text-zinc-500">Turns on Cloudflare’s proxy for this domain. It hides your server’s address and can make your site faster.</p>}
      {on && st?.zone && !d.no_cache && !st.cache_error && (
        <p className="text-zinc-500">Slipway clears what Cloudflare stored after each deploy{st.cache_cleared_at && <>, last <Time iso={st.cache_cleared_at} /></>}.</p>
      )}
      {!st?.zone && <p className="text-zinc-500">Tick this only if its record at Cloudflare goes through the proxy. {managed ? 'The token in Settings cannot see this domain' : 'Without a Cloudflare token in Settings'}{managed ? ', so Slipway cannot' : ' Slipway cannot'} set the record or clear stored files after a deploy.</p>}
      {st?.note && <p className="text-amber-300">{st.note}</p>}
      {(error || st?.cache_error) && <ErrorNote>{error || `Stored files were not cleared, so visitors may still get old ones: ${st?.cache_error}`}</ErrorNote>}
    </div>
  )
}

// rulesNote counts a domain's rules, in words; empty without any.
function rulesNote(r?: EdgeRules): string {
  return [[r?.paths, 'path'], [r?.redirects, 'redirect'], [r?.basic_auth, 'user'], [r?.headers, 'header']].flatMap(([list, word]) =>
    list?.length ? [plural(list.length, word as string)] : []).join(', ')
}

// maintenanceKey starts the card's form again when what is saved changes.
const maintenanceKey = ({ maintenance: m }: Service) => JSON.stringify([m?.title, m?.message, m?.retry_after_seconds, m?.allow])

// ReachedAt says which paths of other apps' domains lead here.
function ReachedAt({ s }: { s: Service }) {
  if (!s.path_of?.length) return null
  return (
    <section aria-label="Paths that lead here" className="rounded-xl border border-line">
      <h3 className="border-b border-line px-4 py-3 text-sm font-medium text-zinc-200">Open to visitors at</h3>
      <ul className="divide-y divide-line">
        {s.path_of.map((p) => (
          <li key={p.host + p.path} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-2.5 text-xs">
            <a href={`https://${p.host}${p.path}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1.5 break-all font-mono text-zinc-200 hover:text-accent-strong">{p.host}{p.path}<Icon name="external" className="size-3 text-zinc-500" /></a>
            <span className="text-zinc-500">set in <Link to={servicePath(s.project, s.environment, p.service, 'domains')} className="text-accent-strong underline underline-offset-2">{p.service}’s domains</Link></span>
          </li>
        ))}
      </ul>
    </section>
  )
}

// Fold hides what few people need until they ask for it.
function Fold({ label, note, open, children }: { label: string; note?: string; open?: boolean; children: ReactNode }) {
  return (
    <details open={open} className="group/fold">
      <summary className="flex cursor-pointer list-none items-center gap-2 rounded-b-xl px-4 py-2.5 text-sm text-zinc-400 transition-colors hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-accent [&::-webkit-details-marker]:hidden">
        <Icon name="chevron" className="size-3.5 -rotate-90 transition-transform group-open/fold:rotate-0" />{label}
        {note && <span className="shrink-0 text-xs text-zinc-500">{note}</span>}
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
        {!s.spec.site && <Button size="sm" variant="ghost" aria-label={`Change port of ${host}`} onClick={() => setOpen('port')}>Change port</Button>}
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
function MaintenanceCard({ s, canEdit, onChanged, through }: { s: Service; canEdit: boolean; onChanged: () => void; through?: (host: string) => boolean | undefined }) {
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
  // Through a tunnel, only Cloudflare can say who a visitor is.
  const proxied = s.domains.filter((d) => d.proxied && !through?.(d.host)).map((d) => d.host)
  const hosts = [...s.domains.map((d) => d.host), ...(s.path_of ?? []).map((p) => p.host + p.path)].join(', ')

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
            {proxied.join(', ')} goes through Cloudflare, which others can use to pretend they have an address on this list.
            So the list lets nobody in there. It works if the server uses a tunnel: see its page under Servers.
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

type PathRow = { path: string; service: string; port: string; strip: boolean }
type RedirectRow = { from: string; to: string; status: number }
type UserRow = { username: string; password: string; password_set: boolean }

// RulesEditor edits one domain's paths, redirects, basic auth users and
// response headers, saved together.
function RulesEditor({ s, siblings, host, rules, canEdit, onSaved }: {
  s: Service
  siblings: Service[]
  host: string
  rules?: EdgeRules
  canEdit: boolean
  onSaved: () => void
}) {
  const initial = () => ({
    paths: (rules?.paths ?? []).map((p): PathRow => ({ path: p.path, service: p.service || s.name, port: String(p.port ?? 80), strip: !!p.strip })),
    redirects: (rules?.redirects ?? []).map((r): RedirectRow => ({ from: r.from ?? '/*', to: r.to, status: r.status ?? 301 })),
    users: (rules?.basic_auth ?? []).map((u): UserRow => ({ username: u.username, password: '', password_set: !!u.password_set })),
    headers: (rules?.headers ?? []).map((h): HeaderRule => ({ action: h.action, name: h.name, value: h.value ?? '' })),
  })
  const [draft, setDraft] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const changed = JSON.stringify(draft) !== JSON.stringify(initial())
  const { paths, redirects, users, headers } = draft
  // Who may answer a path: what keeps running and speaks HTTP.
  const apps = [s, ...siblings.filter((o) => o.name !== s.name && !o.database && !o.spec.once).sort((a, b) => a.name.localeCompare(b.name))]
  const isSite = (name: string) => !!apps.find((o) => o.name === name)?.spec.site
  const portOf = (name: string) => isSite(name) ? '80' : String(apps.find((o) => o.name === name)?.domains[0]?.port ?? apps.find((o) => o.name === name)?.spec.health?.port ?? '')

  const edit = <K extends 'paths' | 'redirects' | 'users' | 'headers'>(key: K, i: number, patch: Partial<(typeof draft)[K][number]>) =>
    setDraft((d) => ({ ...d, [key]: d[key].map((row, j) => (j === i ? { ...row, ...patch } : row)) }))
  const remove = (key: 'paths' | 'redirects' | 'users' | 'headers', i: number) =>
    setDraft((d) => ({ ...d, [key]: d[key].filter((_, j) => j !== i) }))

  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setDomainRules(s.project, host, {
        paths: paths.map((p) => ({ path: p.path.trim(), port: Number(p.port), ...(p.service === s.name ? {} : { service: p.service }), ...(p.strip ? { strip: true } : {}) })),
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

  const clean = (path: string) => path.trim().replace(/\/?\*?$/, '')
  const shown = paths.find((p) => p.strip) ?? paths.find((p) => p.path), example = clean(shown?.path ?? '')

  const drop = (key: 'paths' | 'redirects' | 'users' | 'headers', i: number, what: string) =>
    canEdit && (
      <Button size="sm" variant="ghost" aria-label={`Remove ${what}`} title={`Remove ${what}`} onClick={() => remove(key, i)}>
        <Icon name="x" className="size-3.5" />
      </Button>
    )

  return (
    <form className="space-y-4 px-4 py-3" onSubmit={(e) => { e.preventDefault(); if (changed && !busy) void save() }}>
      <fieldset disabled={!canEdit || busy} className="space-y-4">
        <Group title="Paths that go elsewhere" none={!paths.length} empty={`None: ${s.name} answers everything`} canEdit={canEdit} add="Add path"
          hint={<>{s.name} answers everything else. If two paths match, the longer one wins. {paths.some((p) => p.path) && <>A visitor who opens <Code>{example}/users</Code> asks the app for <Code>{shown?.strip ? '' : example}/users</Code>. </>}Saving applies at once, without a deploy.</>}
          onAdd={() => setDraft((d) => {
            const to = apps[1]?.name ?? s.name
            return { ...d, paths: [...d.paths, { path: '', service: to, port: to === s.name && !isSite(to) ? '' : portOf(to), strip: false }] }
          })}>
          {paths.map((p, i) => (
            <div key={i} className="flex flex-wrap items-center gap-2 max-sm:border-b max-sm:border-line max-sm:pb-3">
              <Input mono aria-label="Path" value={p.path} required placeholder="/api" onChange={(e) => edit('paths', i, { path: e.target.value })} className="max-sm:w-auto max-sm:min-w-0 max-sm:flex-1 max-sm:basis-[calc(100%-3rem)] sm:w-36 sm:shrink-0" />
              <span className="text-zinc-500 max-sm:order-2">→</span>
              <select aria-label="App that answers" value={p.service} onChange={(e) => edit('paths', i, { service: e.target.value, port: portOf(e.target.value) || p.port })} className={`${select} min-w-0 flex-1 max-sm:order-2 max-sm:basis-[calc(100%-2rem)] sm:max-w-56 ${apps.some((o) => o.name === p.service) ? '' : '!border-amber-500/60 !text-amber-300'}`}>
                {!apps.some((o) => o.name === p.service) && <option value={p.service}>{p.service} (no such app)</option>}
                {apps.map((o) => <option key={o.id} value={o.name}>{o.name}{o.id === s.id ? ' (this app)' : ''}</option>)}
              </select>
              {!isSite(p.service) && <label className="flex items-center gap-1.5 text-xs text-zinc-500 max-sm:order-2">port
                <span className="w-20"><Input mono aria-label="Port the app listens on" value={p.port} required inputMode="numeric" pattern="[0-9]{1,5}" placeholder="3000" onChange={(e) => edit('paths', i, { port: e.target.value.replace(/\D/g, '') })} /></span>
              </label>}
              <label className="flex items-center gap-1.5 text-xs text-zinc-400 max-sm:order-2" title="Ask the app for the address without this path in front">
                <Switch  checked={p.strip} onChange={(e) => edit('paths', i, { strip: e.target.checked })} />Send without {clean(p.path) || 'the path'}
              </label>
              <span className="max-sm:order-1 sm:ml-auto">{drop('paths', i, 'path')}</span>
              {!apps.some((o) => o.name === p.service) && <p className="w-full text-xs text-amber-300 max-sm:order-2">Visitors to {host}{clean(p.path)} get an error: there is no app called {p.service} in this environment. Pick another, or remove this path.</p>}
            </div>
          ))}
        </Group>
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
