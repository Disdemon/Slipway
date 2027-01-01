import { useMemo, useState, type FormEvent } from 'react'
import {
  api, type Incident, type IncidentStatus, type StatusGroup, type StatusPage, type StatusPageInput, type UptimeCheck, type UptimeDay,
} from '../api'
import { changed } from '../changed'
import { useCluster } from '../cluster'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link, servicePath } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Field, Icon, Input, Loading, Modal, Pill, Status, Tabs, Time, ago, duration, type Tone, Page } from '../ui'

// Uptime (ADR-041): every public domain is checked from outside the server
// that serves it, by the other servers and by probes; people add their own
// HTTP, keyword and TCP checks. Status pages show chosen checks to the
// public, with incidents opened when a check goes down.

type Tab = 'checks' | 'pages' | 'incidents' | 'probes'

const selectClass = 'h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'

export const statusTone: Record<UptimeCheck['status'], Tone> = { up: 'ok', down: 'bad', unknown: 'idle', maintenance: 'warn' }
const statusText: Record<UptimeCheck['status'], string> = { up: 'Up', down: 'Down', unknown: 'No data', maintenance: 'In maintenance' }

// Rounded down, so that 100% means never down.
export const pct = (v: number | undefined) => (v === undefined || v < 0 ? '—' : v >= 1 ? '100%' : `${(Math.floor(v * 10_000) / 100).toFixed(2)}%`)

// period is the time an uptime is of: a check younger than the days asked for
// has only its own.
function period(c: UptimeCheck, days: number): string {
  const age = Math.floor((Date.now() - Date.parse(c.created_at)) / 864e5)
  return days === 1 ? '24 hours' : age >= days ? `${days} days` : age > 1 ? `${age} days` : age === 1 ? '1 day' : 'since today'
}

function errorText(e: unknown) {
  return e instanceof Error ? e.message : String(e)
}

export function UptimePage() {
  const admin = useCan('admin')
  const [tab, setTab] = useState<Tab>('checks')
  const checks = useResource(['uptime-checks'], api.uptimeChecks)
  const incidents = useResource(['incidents'], api.incidents)
  const list = checks.data ?? []
  const down = list.filter((c) => c.enabled && c.status === 'down').length
  const open = (incidents.data ?? []).filter((i) => !i.resolved_at).length
  const tabs: { id: Tab; label: React.ReactNode }[] = [
    { id: 'checks', label: <>Checks <span className="ml-1 text-xs text-zinc-500">{list.length}</span></> },
    { id: 'pages', label: 'Status pages' },
    { id: 'incidents', label: <>Incidents {open > 0 && <span className="ml-1 rounded-full bg-rose-500/15 px-1.5 text-xs text-rose-300">{open}</span>}</> },
  ]
  if (admin) tabs.push({ id: 'probes', label: 'Probes' })
  return (
    <Page title="Uptime" actions={<Summary checks={list} down={down} />}
      about="Your sites, checked from outside the server that runs them. A check is down when it fails twice in a row from most places.">
      <div className="h-10 border-b border-line"><Tabs tabs={tabs} value={tab} onChange={setTab} className="h-[calc(100%+1px)] overflow-x-auto overflow-y-hidden [scrollbar-width:none] [&>button]:shrink-0 [&>button]:whitespace-nowrap" /></div>
      {checks.error && <ErrorNote>{checks.error}</ErrorNote>}
      {tab === 'checks' && <ChecksTab checks={list} loading={checks.loading} failed={!checks.data && !!checks.error} reload={checks.reload} />}
      {tab === 'pages' && <PagesTab checks={list} />}
      {tab === 'incidents' && <IncidentsTab incidents={incidents.data ?? []} error={incidents.error} loading={!incidents.data} checks={list} reload={incidents.reload} />}
      {tab === 'probes' && admin && <ProbesTab />}
    </Page>
  )
}

function Summary({ checks, down }: { checks: UptimeCheck[]; down: number }) {
  const on = checks.filter((c) => c.enabled)
  const up = on.filter((c) => c.status === 'up').length
  return (
    <div className="flex gap-2 text-sm">
      <div className="rounded-lg border border-line bg-panel px-3 py-1.5"><span className="font-semibold tabular-nums text-emerald-300">{up}</span> <span className="text-zinc-400">up</span></div>
      <div className="rounded-lg border border-line bg-panel px-3 py-1.5"><span className={`font-semibold tabular-nums ${down ? 'text-rose-300' : 'text-zinc-300'}`}>{down}</span> <span className="text-zinc-400">down</span></div>
      <div className="rounded-lg border border-line bg-panel px-3 py-1.5"><span className="font-semibold tabular-nums text-zinc-300">{on.length - up - down}</span> <span className="text-zinc-400">waiting</span></div>
    </div>
  )
}

// Bars draws one bar a day for the last n days, today last.
function Bars({ days, n = 90, tall }: { days?: UptimeDay[]; n?: number; tall?: boolean }) {
  const byDay = useMemo(() => new Map((days ?? []).map((d) => [d.day.slice(0, 10), d])), [days])
  const bars = []
  const today = new Date()
  for (let i = n - 1; i >= 0; i--) {
    const day = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate() - i)).toISOString().slice(0, 10)
    const d = byDay.get(day)
    const total = d ? d.up_seconds + d.down_seconds : 0
    const share = total ? d!.up_seconds / total : -1
    const cls = share < 0 ? 'bg-zinc-700/70' : share >= 0.999 ? 'bg-emerald-500' : share >= 0.95 ? 'bg-amber-400' : 'bg-rose-500'
    const label = share < 0 ? `${day}: no data` : `${day}: ${(share * 100).toFixed(2)}% up${d!.down_seconds ? `, down ${Math.round(d!.down_seconds / 60)} min` : ''}${d!.latency_ms ? `, ${d!.latency_ms} ms` : ''}`
    bars.push(<span key={day} title={label} className={`min-w-0 flex-1 rounded-[2px] ${cls} hover:opacity-70`} />)
  }
  return <div className={`flex gap-px ${tall ? 'h-8' : 'h-5'}`} role="img" aria-label={`Uptime of the last ${n} days`}>{bars}</div>
}

function ChecksTab({ checks, loading, failed, reload }: { checks: UptimeCheck[]; loading: boolean; failed: boolean; reload: () => void }) {
  const deploy = useCan('developer')
  const [adding, setAdding] = useState(false)
  const [open, setOpen] = useState<UptimeCheck | null>(null)
  const sorted = [...checks].sort((a, b) => Number(b.enabled && b.status === 'down') - Number(a.enabled && a.status === 'down') ||
    a.project.localeCompare(b.project) || a.name.localeCompare(b.name))
  // Three months of bars, once some check has more than one to show.
  const month = new Date(Date.now() - 30 * 24 * 3600_000).toISOString().slice(0, 10)
  const long = checks.some((c) => c.days?.some((d) => d.day.slice(0, 10) < month))
  return (
    <>
      <Card title="Checks" actions={deploy && <Button size="sm" variant="accent" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Add check</Button>}>
        {checks.length === 0 ? (
          <Empty>{failed ? 'Not known right now.' : loading ? 'Loading…' : <>No checks yet. Every domain you give a service gets one; add others for addresses Slipway doesn't host.</>}</Empty>
        ) : (
          <ul className="divide-y divide-line">
            {sorted.map((c) => (
              <li key={c.id}>
                <button type="button" onClick={() => setOpen(c)} className="grid w-full grid-cols-[1fr_auto] items-center gap-x-6 gap-y-2 px-5 py-3 text-left hover:bg-raised/40 md:grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)_7rem] 3xl:grid-cols-[minmax(0,1fr)_56rem_7rem]">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <Status tone={c.enabled ? statusTone[c.status] : 'idle'}><span className="font-medium text-zinc-100">{c.name}</span></Status>
                      {!c.enabled && <Pill>Off</Pill>}
                      {c.auto ? <Pill tone="accent">Domain</Pill> : <Pill>{c.kind.toUpperCase()}</Pill>}
                    </div>
                    <div className="mt-0.5 truncate pl-4 text-xs text-zinc-500">
                      {c.project}{c.service ? ` · ${c.environment}/${c.service}` : ''} · {c.target}
                    </div>
                    {c.enabled && c.status === 'down' && c.last_error && <div className="mt-0.5 truncate pl-4 text-xs text-rose-300">{c.last_error}</div>}
                  </div>
                  <div className="hidden md:block 3xl:hidden"><Bars days={c.days} n={30} /></div>
                  <div className="hidden 3xl:block"><Bars days={c.days} n={long ? 90 : 30} /></div>
                  <div className="text-right text-sm tabular-nums">
                    <div className="text-zinc-200">{pct(c.uptime['30d'])}</div>
                    <div className="text-xs text-zinc-500">{period(c, 30)}{c.last_checked_at && ` · ${c.last_latency_ms} ms`}</div>
                  </div>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>
      {adding && <AddCheck onClose={() => setAdding(false)} onAdded={reload} />}
      {open && <CheckDetail check={open} onClose={() => setOpen(null)} onChanged={reload} />}
    </>
  )
}

function AddCheck({ onClose, onAdded }: { onClose: () => void; onAdded: () => void }) {
  const { data } = useCluster()
  const projects = data?.projects ?? []
  // The projects may arrive after the form opens: until one is picked, the
  // first is the one shown.
  const [picked, setProject] = useState('')
  const project = picked || projects[0]?.name || 'default'
  const [kind, setKind] = useState<UptimeCheck['kind']>('http')
  const [target, setTarget] = useState('')
  const [name, setName] = useState('')
  const [keyword, setKeyword] = useState('')
  const [expect, setExpect] = useState('')
  const [interval, setInterval] = useState('60')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.addUptimeCheck(project, {
        kind, target: target.trim(), name: name.trim() || undefined, keyword: kind === 'keyword' ? keyword : undefined,
        expected_status: kind !== 'tcp' && expect ? Number(expect) : undefined, interval_seconds: Number(interval),
      })
      onAdded()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Modal title="Add an uptime check" onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <div className="grid grid-cols-2 gap-3">
          <Field label="Project">
            <select value={project} onChange={(e) => setProject(e.target.value)} className={selectClass}>
              {projects.map((p) => <option key={p.id} value={p.name}>{p.name}</option>)}
            </select>
          </Field>
          <Field label="Kind">
            <select value={kind} onChange={(e) => setKind(e.target.value as UptimeCheck['kind'])} className={selectClass}>
              <option value="http">HTTP status</option>
              <option value="keyword">Page contains text</option>
              <option value="tcp">TCP port</option>
            </select>
          </Field>
        </div>
        <Field label={kind === 'tcp' ? 'Host and port' : 'URL'} hint="Checks run from outside, so the address must be public.">
          <Input value={target} onChange={(e) => setTarget(e.target.value)} mono required
            placeholder={kind === 'tcp' ? 'db.example.com:5432' : 'https://example.com/health'} />
        </Field>
        {kind === 'keyword' && (
          <Field label="Text the page must contain"><Input value={keyword} onChange={(e) => setKeyword(e.target.value)} required /></Field>
        )}
        <div className="grid grid-cols-3 gap-3">
          <Field label="Name"><Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Optional" /></Field>
          {kind !== 'tcp' && (
            <Field label="Expect status" hint="401 behind a password"><Input value={expect} onChange={(e) => setExpect(e.target.value.replace(/\D/g, ''))} placeholder="< 400" inputMode="numeric" /></Field>
          )}
          <Field label="Every">
            <select value={interval} onChange={(e) => setInterval(e.target.value)} className={selectClass}>
              {[30, 60, 120, 300, 600, 1800, 3600].map((s) => <option key={s} value={s}>{s < 60 ? `${s} s` : `${s / 60} min`}</option>)}
            </select>
          </Field>
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy}>Add check</Button>
        </div>
      </form>
    </Modal>
  )
}

function CheckDetail({ check, onClose, onChanged }: { check: UptimeCheck; onClose: () => void; onChanged: () => void }) {
  const deploy = useCan('developer')
  const detail = useResource(['uptime-check', check.project, check.id], () => api.uptimeCheck(check.project, check.id))
  const c = detail.data ?? check
  const [target, setTarget] = useState(check.target)
  const [expect, setExpect] = useState(check.expected_status ? String(check.expected_status) : '')
  const [keyword, setKeyword] = useState(check.keyword ?? '')
  const [interval, setInterval] = useState(String(check.interval_seconds))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [removing, setRemoving] = useState(false)
  const save = async (patch: Parameters<typeof api.updateUptimeCheck>[2]) => {
    setBusy(true)
    setError('')
    try {
      await api.updateUptimeCheck(c.project, c.id, patch)
      onChanged()
      detail.reload()
    } catch (err) {
      setError(errorText(err))
    }
    setBusy(false)
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const fields = (target: string, interval: number, status: number, keyword: string) => ({
      target, interval_seconds: interval, ...(c.kind !== 'tcp' && { expected_status: status, keyword, kind: keyword ? 'keyword' as const : 'http' as const }),
    })
    const patch = changed(fields(check.target, check.interval_seconds, check.expected_status ?? 0, check.keyword ?? ''), fields(target.trim(), Number(interval), Number(expect), keyword))
    if (Object.keys(patch).length) void save(patch)
  }
  return (
    <Modal wide title={<span className="flex items-center gap-2">{c.name} {c.auto && <Pill tone="accent">Domain</Pill>}</span>} onClose={onClose}>
      <div className="space-y-5">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          <Status tone={c.enabled ? statusTone[c.status] : 'idle'}>{c.enabled ? statusText[c.status] : 'Off'}</Status>
          {c.enabled && c.status_since && <span className="text-zinc-500">for {duration(c.status_since, new Date().toISOString())}</span>}
          {c.service && <Link to={servicePath(c.project, c.environment ?? '', c.service)} className="text-accent-strong underline underline-offset-2">{c.project}/{c.service}</Link>}
          {c.cert_expires_at && <span className="text-zinc-500">Certificate expires <Time iso={c.cert_expires_at} /></span>}
        </div>
        {c.enabled && c.status === 'down' && c.last_error && <ErrorNote>{c.last_error}</ErrorNote>}
        {c.password_protected && (
          <p className="rounded-lg border border-line bg-canvas px-3 py-2 text-xs text-zinc-400">
            This domain asks for a password, which the check does not have, so a 401 answer counts as up. It shows the
            domain answers, not that the app behind the password does.
          </p>
        )}
        <div>
          <Bars days={c.days} tall />
          <div className="mt-1.5 flex justify-between text-xs text-zinc-500"><span>90 days ago</span><span>Today</span></div>
        </div>
        <div className="grid auto-cols-fr grid-flow-col gap-2 text-center">
          {/* Once two would show the same days, the longer is left out. */}
          {(['1d', '7d', '30d', '90d'] as const).filter((k, i, all) => i === 0 || period(c, parseInt(k)) !== period(c, parseInt(all[i - 1]))).map((k) => (
            <div key={k} className="rounded-lg border border-line bg-canvas py-2">
              <div className="text-sm font-semibold tabular-nums text-zinc-100">{pct(c.uptime[k])}</div>
              <div className="text-xs text-zinc-500">{period(c, parseInt(k))}</div>
            </div>
          ))}
        </div>
        <div>
          <h3 className="mb-2 text-xs font-medium text-zinc-500">Where it runs from</h3>
          {c.locations.length === 0 ? (
            <p className="text-sm text-zinc-500">{detail.loading ? 'Loading…' : 'No place has run it in the last few minutes. Servers and probes pick up new checks within 15 seconds.'}</p>
          ) : (
            <ul className="divide-y divide-line rounded-lg border border-line">
              {c.locations.map((l) => (
                <li key={l.location} className="flex items-center gap-3 px-3 py-2 text-sm">
                  <Status tone={l.failing ? 'bad' : l.ok ? 'ok' : 'warn'}>{l.name}</Status>
                  {l.same_server && <span className="text-xs text-zinc-500" title="It serves this domain itself, so it can't see that server go down">serves it</span>}
                  <span className="ml-auto truncate text-xs text-zinc-400">{l.ok ? (l.status_code ? `${l.status_code}` : 'open') : l.error}</span>
                  <span className="w-16 text-right text-xs tabular-nums text-zinc-500">{l.latency_ms} ms</span>
                  <span className="w-28 whitespace-nowrap text-right text-xs text-zinc-500">{ago(l.at)}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
        {deploy && (
          <form onSubmit={submit} className="space-y-3 border-t border-line pt-4">
            <Field label={c.kind === 'tcp' ? 'Host and port' : 'URL'} hint={c.auto ? 'A domain’s check stays on its domain; change the path.' : undefined}>
              <Input value={target} onChange={(e) => setTarget(e.target.value)} mono />
            </Field>
            <div className="grid grid-cols-3 gap-3">
              {c.kind !== 'tcp' && <Field label="Expect status"><Input value={expect} onChange={(e) => setExpect(e.target.value.replace(/\D/g, ''))} placeholder="< 400" /></Field>}
              {c.kind !== 'tcp' && <Field label="Must contain"><Input value={keyword} onChange={(e) => setKeyword(e.target.value)} placeholder="Optional" /></Field>}
              <Field label="Every">
                <select value={interval} onChange={(e) => setInterval(e.target.value)} className={selectClass}>
                  {[30, 60, 120, 300, 600, 1800, 3600].map((s) => <option key={s} value={s}>{s < 60 ? `${s} s` : `${s / 60} min`}</option>)}
                </select>
              </Field>
            </div>
            {error && <ErrorNote>{error}</ErrorNote>}
            <div className="flex flex-wrap justify-between gap-2">
              <div className="flex gap-2">
                <Button variant="secondary" busy={busy} onClick={() => save({ enabled: !c.enabled })}>{c.enabled ? 'Turn off' : 'Turn on'}</Button>
                {!c.auto && <Button variant="danger" onClick={() => setRemoving(true)}><Icon name="trash" className="size-3.5" /> Remove</Button>}
              </div>
              <Button type="submit" variant="accent" busy={busy}>Save</Button>
            </div>
          </form>
        )}
      </div>
      {removing && (
        <Confirm title={`Remove ${c.name}?`} danger confirm="Remove check" body="Its history goes with it, and status pages stop showing it."
          onConfirm={async () => { await api.removeUptimeCheck(c.project, c.id); onChanged(); onClose() }} onClose={() => setRemoving(false)} />
      )}
    </Modal>
  )
}

function PagesTab({ checks }: { checks: UptimeCheck[] }) {
  const admin = useCan('admin')
  const pages = useResource(['status-pages'], api.statusPages)
  const [editing, setEditing] = useState<StatusPage | 'new' | null>(null)
  return (
    <>
      <Card title="Status pages" actions={admin && <Button size="sm" variant="accent" onClick={() => setEditing('new')}><Icon name="plus" className="size-3.5" /> New page</Button>}>
        {pages.error && <div className="px-5 pt-4"><ErrorNote>{pages.error}</ErrorNote></div>}
        {!pages.data ? !pages.error && <Loading rows={2} /> : pages.data.length === 0 ? (
          <Empty>No status pages yet. A page shows the checks you choose to your users, on its own domain, with incidents.</Empty>
        ) : (
          <ul className="divide-y divide-line">
            {(pages.data ?? []).map((p) => {
              const ids = p.groups.flatMap((g) => g.components.map((c) => c.check_id))
              const shown = checks.filter((c) => ids.includes(c.id))
              const down = shown.filter((c) => c.enabled && c.status === 'down').length
              const preview = `${window.location.origin}/status/${p.slug}`
              return (
                <li key={p.id} className="flex flex-wrap items-center gap-4 px-5 py-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <Status tone={down ? 'bad' : shown.length ? 'ok' : 'idle'}><span className="font-medium text-zinc-100">{p.title}</span></Status>
                      <span className="text-xs text-zinc-500">{ids.length} component{ids.length === 1 ? '' : 's'}</span>
                    </div>
                    <div className="mt-0.5 flex flex-wrap gap-x-3 pl-4 text-xs">
                      {p.domain && <a href={`https://${p.domain}`} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">{p.domain}</a>}
                      <a href={preview} target="_blank" rel="noreferrer" className="text-zinc-400 hover:text-zinc-200 hover:underline">/status/{p.slug}</a>
                    </div>
                  </div>
                  <a href={preview} target="_blank" rel="noreferrer"><Button size="sm" variant="ghost"><Icon name="external" className="size-3.5" /> Open</Button></a>
                  {admin && <Button size="sm" onClick={() => setEditing(p)}>Edit</Button>}
                </li>
              )
            })}
          </ul>
        )}
      </Card>
      {editing && <PageEditor page={editing === 'new' ? undefined : editing} checks={checks} onClose={() => setEditing(null)} onSaved={pages.reload} />}
    </>
  )
}

function PageEditor({ page, checks, onClose, onSaved }: { page?: StatusPage; checks: UptimeCheck[]; onClose: () => void; onSaved: () => void }) {
  const [was] = useState<StatusPageInput>(() => page
    ? { slug: page.slug, title: page.title, domain: page.domain ?? '', description: page.description ?? '', logo_url: page.logo_url ?? '', accent: page.accent ?? '', groups: page.groups }
    : { slug: '', title: '', domain: '', description: '', logo_url: '', accent: '#0d9488', groups: [{ name: 'Services', components: [] }] })
  const [p, setP] = useState(was)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [removing, setRemoving] = useState(false)
  const used = new Set(p.groups.flatMap((g) => g.components.map((c) => c.check_id)))
  const set = (patch: Partial<StatusPageInput>) => setP((cur) => ({ ...cur, ...patch }))
  const setGroup = (i: number, g: StatusGroup | null) =>
    set({ groups: g ? p.groups.map((x, j) => (j === i ? g : x)) : p.groups.filter((_, j) => j !== i) })
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const now = { ...p, slug: p.slug || slugify(p.title) }
      if (page) await api.updateStatusPage(page.id, changed(was, now))
      else await api.addStatusPage(now)
      onSaved()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Modal wide title={page ? `Edit ${page.title}` : 'New status page'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <div className="grid grid-cols-2 gap-3">
          <Field label="Title"><Input value={p.title} onChange={(e) => set({ title: e.target.value })} required placeholder="Acme status" /></Field>
          <Field label="Address" hint={`/status/${p.slug || slugify(p.title) || '…'}`}>
            <Input value={p.slug} onChange={(e) => set({ slug: e.target.value.toLowerCase() })} placeholder={slugify(p.title) || 'acme'} mono />
          </Field>
        </div>
        <Field label="Domain" hint={<>Optional. Point its DNS at your Slipway dashboard’s server; Slipway gets the certificate.</>}>
          <Input value={p.domain} onChange={(e) => set({ domain: e.target.value.trim().toLowerCase() })} placeholder="status.example.com" mono />
        </Field>
        <Field label="Description"><Input value={p.description} onChange={(e) => set({ description: e.target.value })} placeholder="Optional" /></Field>
        <div className="grid grid-cols-[1fr_8rem] gap-3">
          <Field label="Logo URL"><Input value={p.logo_url} onChange={(e) => set({ logo_url: e.target.value.trim() })} placeholder="https://…/logo.svg" mono /></Field>
          <Field label="Accent">
            <div className="flex gap-2">
              <input type="color" value={p.accent || '#0d9488'} onChange={(e) => set({ accent: e.target.value })} aria-label="Accent colour"
                className="h-8 w-9 shrink-0 cursor-pointer rounded border border-line bg-canvas" />
              <Input value={p.accent} onChange={(e) => set({ accent: e.target.value.trim() })} mono />
            </div>
          </Field>
        </div>
        <div className="space-y-3">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-zinc-400">Components</span>
            <Button size="sm" variant="ghost" onClick={() => set({ groups: [...p.groups, { name: '', components: [] }] })}><Icon name="plus" className="size-3.5" /> Group</Button>
          </div>
          {p.groups.map((g, i) => (
            <div key={i} className="space-y-2 rounded-lg border border-line p-3">
              <div className="flex gap-2">
                <Input value={g.name} onChange={(e) => setGroup(i, { ...g, name: e.target.value })} placeholder="Group name, such as API" />
                <Button size="sm" variant="ghost" aria-label="Remove group" onClick={() => setGroup(i, null)}><Icon name="trash" className="size-3.5" /></Button>
              </div>
              {g.components.map((c, j) => {
                const chk = checks.find((x) => x.id === c.check_id)
                return (
                  <div key={c.check_id} className="flex items-center gap-2 pl-2">
                    <Status tone={chk ? statusTone[chk.status] : 'idle'}><span className="sr-only">{chk?.status}</span></Status>
                    <Input value={c.name} onChange={(e) => setGroup(i, { ...g, components: g.components.map((x, k) => (k === j ? { ...x, name: e.target.value } : x)) })}
                      placeholder={chk?.name} />
                    <span className="hidden w-48 truncate text-xs text-zinc-500 md:block" title={chk?.target}>{chk?.target ?? 'removed check'}</span>
                    <Button size="sm" variant="ghost" aria-label="Remove component" onClick={() => setGroup(i, { ...g, components: g.components.filter((_, k) => k !== j) })}><Icon name="x" className="size-3.5" /></Button>
                  </div>
                )
              })}
              <select value="" onChange={(e) => {
                const chk = checks.find((x) => x.id === Number(e.target.value))
                if (chk) setGroup(i, { ...g, components: [...g.components, { check_id: chk.id, name: chk.name }] })
              }} className={selectClass} aria-label="Add a check to the group">
                <option value="">Add a check…</option>
                {checks.filter((c) => !used.has(c.id)).map((c) => <option key={c.id} value={c.id}>{c.project} · {c.name}</option>)}
              </select>
            </div>
          ))}
          <p className="text-xs text-zinc-500">The page shows each component’s name, status and 90 days of uptime: never its address or errors.</p>
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-between gap-2">
          <div>{page && <Button variant="danger" onClick={() => setRemoving(true)}><Icon name="trash" className="size-3.5" /> Delete page</Button>}</div>
          <div className="flex gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="accent" busy={busy}>{page ? 'Save' : 'Create page'}</Button>
          </div>
        </div>
      </form>
      {removing && page && (
        <Confirm title={`Delete ${page.title}?`} danger confirm="Delete page" body="Its address and domain stop working, and incidents written on it go with it."
          onConfirm={async () => { await api.removeStatusPage(page.id); onSaved(); onClose() }} onClose={() => setRemoving(false)} />
      )}
    </Modal>
  )
}

const slugify = (s: string) => s.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 50)

const incidentTone: Record<IncidentStatus, Tone> = { investigating: 'bad', identified: 'warn', monitoring: 'busy', resolved: 'ok' }
const statuses: IncidentStatus[] = ['investigating', 'identified', 'monitoring', 'resolved']
const title = (s: string) => s[0].toUpperCase() + s.slice(1)

function IncidentsTab({ incidents, error, loading, checks, reload }: { incidents: Incident[]; error?: string; loading: boolean; checks: UptimeCheck[]; reload: () => void }) {
  const admin = useCan('admin')
  const pages = useResource(['status-pages'], api.statusPages).data ?? []
  const [writing, setWriting] = useState(false)
  const [updating, setUpdating] = useState<Incident | null>(null)
  const openList = incidents.filter((i) => !i.resolved_at)
  const past = incidents.filter((i) => i.resolved_at)
  const where = (i: Incident) => i.auto
    ? checks.find((c) => c.id === i.check_id)?.project ?? ''
    : pages.find((p) => p.id === i.page_id)?.title ?? ''
  const row = (i: Incident) => (
    <li key={i.id} className="space-y-2 px-5 py-4">
      <div className="flex flex-wrap items-center gap-2">
        <Status tone={incidentTone[i.status]}><span className="font-medium text-zinc-100">{i.title}</span></Status>
        <Pill tone={i.impact === 'maintenance' ? 'accent' : i.impact === 'major' ? 'bad' : 'warn'}>{title(i.impact)}</Pill>
        {i.auto && <Pill>From a check</Pill>}
        <span className="text-xs text-zinc-500">{where(i)}</span>
        <span className="ml-auto text-xs text-zinc-500"><Time iso={i.started_at} />{i.resolved_at && <> · lasted {duration(i.started_at, i.resolved_at)}</>}</span>
        {admin && !i.resolved_at && <Button size="sm" onClick={() => setUpdating(i)}>Post update</Button>}
      </div>
      <ol className="space-y-1.5 border-l border-line pl-4">
        {i.updates.map((u) => (
          <li key={u.id} className="text-sm">
            <span className="font-medium text-zinc-200">{title(u.status)}</span> <span className="text-zinc-400">— {u.message}</span>
            <span className="ml-2 text-xs text-zinc-500">{u.by ? `${u.by}, ` : ''}{ago(u.created_at)}</span>
          </li>
        ))}
      </ol>
    </li>
  )
  return (
    <>
      {error && <ErrorNote>{error}</ErrorNote>}
      <Card title="Open" actions={admin && pages.length > 0 && <Button size="sm" variant="accent" onClick={() => setWriting(true)}><Icon name="plus" className="size-3.5" /> Write incident</Button>}>
        {loading ? (error ? <Empty>Not known right now.</Empty> : <Loading rows={2} />) : openList.length === 0
          ? <div className="flex items-center gap-2 px-5 py-4 text-sm text-zinc-400"><Icon name="check" className="size-4 text-emerald-400" /> No open incidents. Slipway opens one when a check goes down, and closes it when it recovers.</div>
          : <ul className="divide-y divide-line">{openList.map(row)}</ul>}
      </Card>
      {past.length > 0 && <Card title="Resolved, last 90 days"><ul className="divide-y divide-line">{past.map(row)}</ul></Card>}
      {writing && <WriteIncident pages={pages} onClose={() => setWriting(false)} onDone={reload} />}
      {updating && <UpdateIncident incident={updating} onClose={() => setUpdating(null)} onDone={reload} />}
    </>
  )
}

function WriteIncident({ pages, onClose, onDone }: { pages: StatusPage[]; onClose: () => void; onDone: () => void }) {
  const [page, setPage] = useState(pages[0]?.id ?? 0)
  const [t, setT] = useState('')
  const [impact, setImpact] = useState<Incident['impact']>('major')
  const [status, setStatus] = useState<IncidentStatus>('investigating')
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.openIncident(page, { title: t, impact, status, message })
      onDone()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Modal title="Write an incident" onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Status page">
          <select value={page} onChange={(e) => setPage(Number(e.target.value))} className={selectClass}>
            {pages.map((p) => <option key={p.id} value={p.id}>{p.title}</option>)}
          </select>
        </Field>
        <Field label="Title"><Input value={t} onChange={(e) => setT(e.target.value)} required placeholder="Slow checkout" /></Field>
        <div className="grid grid-cols-2 gap-3">
          <Field label="Impact">
            <select value={impact} onChange={(e) => setImpact(e.target.value as Incident['impact'])} className={selectClass}>
              <option value="minor">Minor</option><option value="major">Major</option><option value="maintenance">Maintenance</option>
            </select>
          </Field>
          <Field label="Status">
            <select value={status} onChange={(e) => setStatus(e.target.value as IncidentStatus)} className={selectClass}>
              {statuses.slice(0, 3).map((s) => <option key={s} value={s}>{title(s)}</option>)}
            </select>
          </Field>
        </div>
        <Field label="Message" hint="What people see on the page.">
          <textarea value={message} onChange={(e) => setMessage(e.target.value)} rows={3} required
            className="w-full rounded-lg border border-line bg-canvas px-2.5 py-2 text-sm text-zinc-100 outline-none focus:border-accent" />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy}>Publish</Button>
        </div>
      </form>
    </Modal>
  )
}

function UpdateIncident({ incident, onClose, onDone }: { incident: Incident; onClose: () => void; onDone: () => void }) {
  const [status, setStatus] = useState<IncidentStatus>(incident.status === 'investigating' ? 'identified' : incident.status)
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.updateIncident(incident.id, { status, message })
      onDone()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={`Update: ${incident.title}`} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Status">
          <select value={status} onChange={(e) => setStatus(e.target.value as IncidentStatus)} className={selectClass}>
            {statuses.map((s) => <option key={s} value={s}>{title(s)}{s === 'resolved' ? ' (closes it)' : ''}</option>)}
          </select>
        </Field>
        <Field label="Message">
          <textarea value={message} onChange={(e) => setMessage(e.target.value)} rows={3} required
            className="w-full rounded-lg border border-line bg-canvas px-2.5 py-2 text-sm text-zinc-100 outline-none focus:border-accent" />
        </Field>
        {incident.auto && status === 'resolved' && <p className="text-xs text-zinc-500">If the check is still down, Slipway opens a new incident.</p>}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy}>Post update</Button>
        </div>
      </form>
    </Modal>
  )
}

function ProbesTab() {
  const probes = useResource(['probes'], api.probes)
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [made, setMade] = useState<{ name: string; token: string } | null>(null)
  const [removing, setRemoving] = useState<string | null>(null)
  const server = window.location.origin
  const create = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const p = await api.createProbe(name.trim())
      setMade({ name: p.name, token: p.token })
      setName('')
      probes.reload()
    } catch (err) {
      setError(errorText(err))
    }
    setBusy(false)
  }
  const command = made ? `SLIP_PROBE_TOKEN=${made.token} slip --server ${server} probe` : ''
  const docker = made ? `docker run -d --restart unless-stopped -e SLIP_PROBE_TOKEN=${made.token} ghcr.io/disdemon/slip-probe --server ${server} probe` : ''
  return (
    <>
      <Card title="Probes">
        <p className="px-5 pt-4 text-sm text-zinc-400">
          Your servers already check each other’s domains. A probe runs every check from a machine outside your servers, such as a small VPS in another region,
          so an outage of your whole network is still seen. With more places, a check is down only when most of them agree.
        </p>
        {(error || probes.error) && <div className="px-5 pt-4"><ErrorNote>{error || probes.error}</ErrorNote></div>}
        {(probes.data ?? []).length > 0 && (
          <ul className="mt-3 divide-y divide-line border-t border-line">
            {(probes.data ?? []).map((p) => {
              const fresh = p.last_seen_at && Date.now() - Date.parse(p.last_seen_at) < 60_000
              return (
                <li key={p.id} className="flex items-center gap-3 px-5 py-3 text-sm">
                  <Status tone={fresh ? 'ok' : p.last_seen_at ? 'warn' : 'idle'}><span className="font-medium text-zinc-100">{p.name}</span></Status>
                  <Code>{p.prefix}…</Code>
                  <span className="ml-auto text-xs text-zinc-500">{p.last_seen_at ? <>seen {ago(p.last_seen_at)}{p.last_address ? ` from ${p.last_address}` : ''}</> : 'never seen'}</span>
                  <Button size="sm" variant="ghost" aria-label={`Remove ${p.name}`} onClick={() => setRemoving(p.name)}><Icon name="trash" className="size-3.5" /></Button>
                </li>
              )
            })}
          </ul>
        )}
        <form onSubmit={create} className="flex gap-2 border-t border-line px-5 py-4">
          <Input value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="Name, such as fra-1" aria-label="Probe name" required />
          <Button type="submit" variant="accent" busy={busy}>Make probe</Button>
        </form>
      </Card>
      {made && (
        <Modal wide keep title={`Probe ${made.name}`} onClose={() => setMade(null)}>
          <div className="space-y-4 text-sm">
            <p className="text-zinc-400">Its token is shown only now. Run it on any machine that can reach this server:</p>
            <div className="space-y-1.5">
              <div className="text-xs font-medium text-zinc-400">With Docker</div>
              <div className="flex items-start gap-2"><pre className="min-w-0 flex-1 overflow-x-auto rounded-lg bg-canvas p-3 font-mono text-xs text-zinc-200">{docker}</pre><CopyButton text={docker} /></div>
            </div>
            <div className="space-y-1.5">
              <div className="text-xs font-medium text-zinc-400">With the slip CLI</div>
              <div className="flex items-start gap-2"><pre className="min-w-0 flex-1 overflow-x-auto rounded-lg bg-canvas p-3 font-mono text-xs text-zinc-200">{command}</pre><CopyButton text={command} /></div>
            </div>
            <div className="flex justify-end"><Button variant="accent" onClick={() => setMade(null)}>I saved it</Button></div>
          </div>
        </Modal>
      )}
      {removing && (
        <Confirm title={`Remove probe ${removing}?`} danger confirm="Remove probe" body="Its token stops working; the probe’s past results stay."
          onConfirm={async () => { await api.removeProbe(removing); probes.reload() }} onClose={() => setRemoving(null)} />
      )}
    </>
  )
}
