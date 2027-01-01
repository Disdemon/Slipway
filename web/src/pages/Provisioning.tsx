import { useMemo, useState, type FormEvent } from 'react'
import { api, type CloudProvider, type CloudServer, type DNSStatus, type HostDNS, type WildcardCert } from '../api'
import { fullDay } from '../clock'
import { useCluster } from '../cluster'
import { useResource } from '../live'
import { Link, serverPath } from '../router'
import { Button, Card, Code, Confirm, Empty, ErrorNote, Field, Icon, Input, Modal, Pill, Status, Time, Loading } from '../ui'

// Cloud servers, DNS records and wildcard certificates (ADR-044).

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

export const money = (amount: number, currency: string) =>
  amount ? new Intl.NumberFormat(undefined, { style: 'currency', currency: currency || 'USD', maximumFractionDigits: 2 }).format(amount) : '—'

const tokenHelp: Record<string, React.ReactNode> = {
  hetzner: <>In the Hetzner Cloud console: your project → Security → API tokens, with <b>Read &amp; Write</b>.</>,
  digitalocean: <>In DigitalOcean: API → Tokens → Generate, with <b>Read</b> and <b>Write</b> scopes.</>,
}

// CloudCard saves the providers' API tokens.
export function CloudCard() {
  const res = useResource(['cloud'], api.cloud)
  const [editing, setEditing] = useState<CloudProvider | null>(null)
  const [remove, setRemove] = useState<CloudProvider | null>(null)
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="server" className="size-4 text-zinc-400" /> Cloud providers</span>}>
      <p className="border-b border-line px-5 py-3 text-sm text-zinc-400">
        Make servers from the Servers page: DokForge creates them, they install the agent and join on their own, and removing one destroys it at the provider.
      </p>
      {res.error && <div className="p-4"><ErrorNote>{res.error}</ErrorNote></div>}
      <ul className="divide-y divide-line text-sm">
        {res.data?.providers.map((p) => (
          <li key={p.id} className="px-5 py-3">
            <div className="flex items-center gap-3">
              <span className="flex-1 font-medium text-zinc-100">{p.title}</span>
              {p.configured ? <Status tone="ok">Token set</Status> : <span className="text-xs text-zinc-500">No token</span>}
              <Button size="sm" variant={p.configured ? 'ghost' : 'secondary'} onClick={() => setEditing(p)}>{p.configured ? 'Change' : 'Add token'}</Button>
              {p.configured && <Button size="sm" variant="ghost" onClick={() => setRemove(p)}>Remove</Button>}
            </div>
            {editing?.id === p.id && (
              <TokenForm help={tokenHelp[p.id]} label={`${p.title} API token`}
                save={(t) => api.setCloudToken(p.id, t)} onDone={() => { setEditing(null); res.reload() }} onCancel={() => setEditing(null)} />
            )}
          </li>
        ))}
      </ul>
      {remove && (
        <Confirm title={`Remove the ${remove.title} token?`} danger confirm="Remove"
          body="Servers made with it keep running and stay in the cluster, but DokForge can no longer make or destroy servers there."
          onConfirm={async () => { await api.deleteCloudToken(remove.id); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

function TokenForm({ label, help, save, onDone, onCancel }: {
  label: string
  help?: React.ReactNode
  save: (token: string) => Promise<unknown>
  onDone: () => void
  onCancel?: () => void
}) {
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await save(token.trim())
      onDone()
    } catch (err) {
      setError(errText(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="mt-3 space-y-2">
      <div className="flex gap-2">
        <Input type="password" required value={token} onChange={(e) => setToken(e.target.value)} placeholder={label} aria-label={label} mono autoComplete="off" />
        <Button type="submit" variant="primary" busy={busy}>Check and save</Button>
        {onCancel && <Button variant="ghost" onClick={onCancel}>Cancel</Button>}
      </div>
      {help && <p className="text-xs text-zinc-500">{help} DokForge keeps it encrypted.</p>}
      {error && <ErrorNote>{error}</ErrorNote>}
    </form>
  )
}

// The permissions of a Cloudflare token. Cloudflare's page takes the first
// three from the link; it has no name for the fourth there.
const permissions: { scope: string; name: string; level: string; why: string; key?: string; optional?: boolean }[] = [
  { scope: 'Zone', name: 'Zone', level: 'Read', why: 'To see which domains you have', key: 'zone' },
  { scope: 'Zone', name: 'DNS', level: 'Edit', why: 'To point them at your servers', key: 'dns' },
  { scope: 'Zone', name: 'Cache Purge', level: 'Purge', why: 'To clear what Cloudflare stored, after a deploy', key: 'cache', optional: true },
  { scope: 'Account', name: 'Cloudflare Tunnel', level: 'Edit', why: 'For servers without open ports', optional: true },
]
export const cloudflareTokens = 'https://dash.cloudflare.com/profile/api-tokens'
const filledIn = `${cloudflareTokens}?permissionGroupKeys=${encodeURIComponent(JSON.stringify(permissions.flatMap((p) => (p.key ? [{ key: p.key, type: p.level.toLowerCase() }] : []))))}&accountId=%2A&zoneId=all&name=DokForge`

// CloudflareToken leads through making a token and saves it.
function CloudflareToken({ onDone, onCancel }: { onDone: () => void; onCancel?: () => void }) {
  const number = (n: number) => <span className="grid size-6 shrink-0 place-items-center rounded-full bg-raised text-xs font-semibold text-zinc-300 ring-1 ring-line-strong">{n}</span>
  return (
    <ol className="space-y-4 pt-1">
      <li className="flex gap-3">
        {number(1)}
        <div className="min-w-0 flex-1 space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <h3 className="pt-0.5 text-sm font-medium text-zinc-200">Make a token at Cloudflare</h3>
            <a href={filledIn} target="_blank" rel="noreferrer" className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-line-strong bg-raised px-3 text-sm font-medium text-zinc-100 hover:bg-hover max-md:h-10">
              Open Cloudflare <Icon name="external" className="size-3.5" />
            </a>
          </div>
          <ul className="divide-y divide-line rounded-lg border border-line text-xs">
            {permissions.map((p) => (
              <li key={p.name} className="flex flex-wrap items-center gap-x-3 gap-y-0.5 px-3 py-2">
                <span className="min-w-0 flex-1 basis-52 text-zinc-200">{p.scope} · {p.name} · {p.level}<span className="block text-zinc-500">{p.why}{p.optional && ', optional'}</span></span>
                {p.key ? <span className="text-zinc-500">filled in for you</span> : <span className="text-amber-300">add this one yourself</span>}
              </li>
            ))}
          </ul>
          <p className="text-xs text-zinc-500">Check that the list there says the same, then choose Continue to summary and Create Token.</p>
        </div>
      </li>
      <li className="flex gap-3">
        {number(2)}
        <div className="min-w-0 flex-1">
          <h3 className="pt-0.5 text-sm font-medium text-zinc-200">Paste it here</h3>
          <TokenForm label="Cloudflare API token" help="DokForge checks first that it works." save={api.setDNSToken} onDone={onDone} onCancel={onCancel} />
        </div>
      </li>
    </ol>
  )
}

const tunnelWord = { starting: 'starting', connected: 'on', disconnected: 'not connected', failed: 'does not work', stopping: 'turning off' } as const

// Tunnels says whether servers can use a tunnel, and leads to each.
function Tunnels({ may }: { may?: boolean }) {
  const nodes = useCluster().data?.nodes ?? []
  if (may === false && !nodes.some((n) => n.tunnel)) {
    return (
      <p className="text-sm text-zinc-400">
        <span className="text-zinc-200">Tunnels:</span> the token may not make any. <a href={cloudflareTokens} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">Edit it at Cloudflare</a>, add <b className="font-medium text-zinc-300">Account · Cloudflare Tunnel · Edit</b>, and check again here. You need one only for servers without open ports, such as one at home.
      </p>
    )
  }
  if (!nodes.length) return null
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 text-sm text-zinc-400">
      Tunnels:
      {nodes.map((n) => (
        <Link key={n.id} to={serverPath(n.id)} className="rounded-md border border-line bg-raised/60 px-2 py-0.5 text-xs text-zinc-200 hover:border-line-strong hover:bg-hover">
          {n.hostname} <span className={n.tunnel?.state === 'connected' ? 'text-emerald-300' : n.tunnel ? 'text-amber-300' : 'text-zinc-500'}>{n.tunnel ? tunnelWord[n.tunnel.state] : 'off'}</span>
        </Link>
      ))}
    </div>
  )
}

const dnsTone: Record<HostDNS['state'], 'ok' | 'warn' | 'bad' | 'idle' | 'busy'> = {
  managed: 'ok', conflict: 'warn', no_zone: 'idle', no_address: 'warn', waiting: 'busy', error: 'bad',
}
export const dnsLabel: Record<HostDNS['state'], string> = {
  managed: 'Managed', conflict: 'Record exists', no_zone: 'Not in Cloudflare', no_address: 'No address', waiting: 'Waiting', error: 'Error',
}

// DNSCard saves the Cloudflare token and shows what DokForge did about
// each domain's records.
export function DNSCard() {
  const res = useResource(['dns'], api.dns)
  const [editing, setEditing] = useState(false)
  const [remove, setRemove] = useState(false)
  const [checking, setChecking] = useState(false)
  const [error, setError] = useState('')
  const st: DNSStatus | undefined = res.data
  const check = async () => {
    setChecking(true)
    setError('')
    try {
      await api.checkDNS()
      res.reload()
    } catch (e) {
      setError(errText(e))
    } finally {
      setChecking(false)
    }
  }
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="globe" className="size-4 text-zinc-400" /> Cloudflare</span>} actions={st?.configured && !editing && (
      <>
        <Button size="sm" variant="ghost" busy={checking} onClick={check} title="Look at Cloudflare again now">Check again</Button>
        <Button size="sm" variant="ghost" onClick={() => setEditing(true)}>Change token</Button>
        <Button size="sm" variant="ghost" onClick={() => setRemove(true)}>Remove</Button>
      </>
    )}>
      <div className="space-y-3 px-5 py-4">
        {!st ? <Loading rows={2} /> : !st.configured || editing ? (
          <>
            <p className="text-sm text-zinc-400">
              With a Cloudflare API token, your domains there point at the right server by themselves, also when an app moves or scales. What Cloudflare stored of a domain is cleared after each deploy, and a server can let visitors in
              without open ports. DokForge never changes a record it did not create.
            </p>
            <CloudflareToken onDone={() => { setEditing(false); res.reload() }} onCancel={st.configured ? () => setEditing(false) : undefined} />
          </>
        ) : (
          <>
            <div className="text-sm text-zinc-400">
              Zones: {st.zones.map((z) => <Code key={z.id}>{z.name}</Code>).reduce<React.ReactNode[]>((a, c, i) => (i ? [...a, ' ', c] : [c]), [])}
              {st.checked_at && <span className="text-zinc-500"> · checked <Time iso={st.checked_at} /></span>}
            </div>
            {st.error && <ErrorNote>{st.error}</ErrorNote>}
            {error && <ErrorNote>{error}</ErrorNote>}
            <Tunnels may={st.tunnels} />
          </>
        )}
      </div>
      {st?.configured && !editing && (st.hosts.length === 0 ? <Empty>No domains yet.</Empty> : (
        <ul className="divide-y divide-line border-t border-line text-sm">
          {st.hosts.map((h) => (
            <li key={h.host} className="px-5 py-2.5">
              <div className="flex items-center gap-3">
                <span className="min-w-0 flex-1 break-all font-mono text-xs text-zinc-100">{h.host}</span>
                <span className="hidden text-xs text-zinc-500 sm:inline">{h.kind === 'dashboard' ? 'this dashboard' : h.kind ? 'status page' : `${h.project}/${h.service}`}</span>
                {h.tunnel ? <Pill tone="accent">tunnel</Pill> : h.proxied && <Pill tone="accent">proxied</Pill>}
                <Status tone={dnsTone[h.state]}>{dnsLabel[h.state]}</Status>
              </div>
              {h.records?.length ? <div className="mt-0.5 font-mono text-xs text-zinc-500">{h.records.join(' · ')}</div> : null}
              {h.state !== 'managed' && h.message && <div className="mt-0.5 text-xs text-zinc-500">{h.message}</div>}
              {h.note && <div className="mt-0.5 text-xs text-amber-300">{h.note}</div>}
              {h.cache_error && <div className="mt-0.5 text-xs text-amber-300">Its stored files were not cleared: {h.cache_error}</div>}
            </li>
          ))}
        </ul>
      ))}
      {remove && (
        <Confirm title="Remove the Cloudflare token?" danger confirm="Remove"
          body="The records DokForge made stay at Cloudflare, but it no longer changes them as services move. Wildcard certificates stop renewing."
          onConfirm={async () => { await api.deleteDNSToken(); res.reload() }}
          onClose={() => setRemove(false)} />
      )}
    </Card>
  )
}

const certTone = { pending: 'busy', issued: 'ok', failed: 'bad' } as const

// CertificatesCard lists the wildcard certificates dokd issues.
export function CertificatesCard() {
  const res = useResource(['certificates'], api.certificates)
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [remove, setRemove] = useState<WildcardCert | null>(null)
  const add = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const n = name.trim()
      await api.addCertificate(n.startsWith('*.') ? n : `*.${n}`)
      setName('')
      res.reload()
    } catch (err) {
      setError(errText(err))
    } finally {
      setBusy(false)
    }
  }
  const renew = async (c: WildcardCert) => {
    try {
      await api.renewCertificate(c.name)
      res.reload()
    } catch (err) {
      setError(errText(err))
    }
  }
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="lock" className="size-4 text-zinc-400" /> Wildcard certificates</span>}>
      <div className="space-y-2 border-b border-line px-5 py-4">
        <p className="text-sm text-zinc-400">
          dokd gets these from Let’s Encrypt through Cloudflare’s DNS, renews them a month before they expire, and sends them to the servers that serve
          names under them. Preview domains get theirs on their own; other domains keep a certificate each.
        </p>
        <form onSubmit={add} className="flex gap-2">
          <Input required value={name} onChange={(e) => setName(e.target.value)} placeholder="*.apps.example.com" aria-label="Wildcard name" mono />
          <Button type="submit" busy={busy}>Issue</Button>
        </form>
        {error && <ErrorNote>{error}</ErrorNote>}
      </div>
      {res.error && <div className="p-4"><ErrorNote>{res.error}</ErrorNote></div>}
      {res.data?.length === 0 ? <Empty>No wildcard certificates.</Empty> : (
        <ul className="divide-y divide-line text-sm">
          {res.data?.map((c) => (
            <li key={c.name} className="px-5 py-2.5">
              <div className="flex items-center gap-3">
                <span className="min-w-0 flex-1 truncate font-mono text-xs text-zinc-100">{c.name}</span>
                {c.auto && <Pill>previews</Pill>}
                <span className="text-xs text-zinc-500">{c.not_after ? <>expires {fullDay(c.not_after)}</> : 'not issued yet'}</span>
                <Status tone={certTone[c.status]}>{c.status}</Status>
                <Button size="sm" variant="ghost" onClick={() => renew(c)} title="Issue it again now"><Icon name="refresh" className="size-3.5" /></Button>
                {!c.auto && <Button size="sm" variant="ghost" onClick={() => setRemove(c)} title="Remove"><Icon name="trash" className="size-3.5" /></Button>}
              </div>
              {c.message && <div className="mt-0.5 text-xs text-zinc-500">{c.message}</div>}
            </li>
          ))}
        </ul>
      )}
      {remove && (
        <Confirm title={`Remove ${remove.name}?`} danger confirm="Remove"
          body="Servers stop using it; the names under it get their own certificates from Let’s Encrypt."
          onConfirm={async () => { await api.removeCertificate(remove.name); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

// CreateServer makes a server at a provider.
export function CreateServer({ onClose }: { onClose: () => void }) {
  const cloud = useResource(['cloud'], api.cloud)
  const configured = cloud.data?.providers.filter((p) => p.configured) ?? []
  const [provider, setProvider] = useState('')
  const chosen = provider || configured[0]?.id || ''
  const options = useResource(['cloud-options', chosen], () => (chosen ? api.cloudOptions(chosen) : Promise.resolve(undefined)))
  const [region, setRegion] = useState('')
  const [size, setSize] = useState('')
  const [image, setImage] = useState('')
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const o = options.data
  const reg = region || o?.regions[0]?.id || ''
  const sizes = useMemo(() => (o?.sizes ?? []).filter((s) => s.regions.includes(reg)), [o, reg])
  const sz = sizes.find((s) => s.id === size) ?? sizes[0]
  const price = sz ? sz.prices?.[reg] ?? sz.monthly : 0
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!sz) return
    setBusy(true)
    setError('')
    try {
      await api.createCloudServer({ provider: chosen, name: name.trim(), region: reg, size: sz.id, image: image || undefined })
      onClose()
    } catch (err) {
      setError(errText(err))
      setBusy(false)
    }
  }
  const select = 'h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'
  return (
    <Modal title="Create a server" onClose={onClose} wide>
      {!cloud.data ? <Loading rows={2} /> : configured.length === 0 ? (
        <div className="space-y-2 text-sm text-zinc-400">
          <p>Add a Hetzner or DigitalOcean API token under Settings → Cloud and DNS first.</p>
        </div>
      ) : (
        <form onSubmit={submit} className="space-y-4">
          <div className="grid grid-cols-2 gap-3">
            <Field label="Provider">
              <select value={chosen} onChange={(e) => { setProvider(e.target.value); setRegion(''); setSize(''); setImage('') }} className={select}>
                {configured.map((p) => <option key={p.id} value={p.id}>{p.title}</option>)}
              </select>
            </Field>
            <Field label="Name" hint="Also its host name">
              <Input required value={name} onChange={(e) => setName(e.target.value)} placeholder="web-1" pattern="[a-z0-9]([a-z0-9-]*[a-z0-9])?" maxLength={50} mono />
            </Field>
          </div>
          {options.error && <ErrorNote>{options.error}</ErrorNote>}
          {!o ? !options.error && <div className="text-sm text-zinc-500">Loading regions and sizes…</div> : (
            <>
              <div className="grid grid-cols-2 gap-3">
                <Field label="Region">
                  <select value={reg} onChange={(e) => { setRegion(e.target.value); setSize('') }} className={select}>
                    {o.regions.map((r) => <option key={r.id} value={r.id}>{r.name} ({r.id})</option>)}
                  </select>
                </Field>
                <Field label="Image">
                  <select value={image || o.images[0]?.id} onChange={(e) => setImage(e.target.value)} className={select}>
                    {o.images.map((im) => <option key={im.id} value={im.id}>{im.name}</option>)}
                  </select>
                </Field>
              </div>
              <fieldset>
                <legend className="mb-1.5 text-xs font-medium text-zinc-400">Size</legend>
                <div className="max-h-56 overflow-y-auto rounded-lg border border-line">
                  {sizes.length === 0 && <div className="p-3 text-sm text-zinc-500">No sizes in this region.</div>}
                  {sizes.map((s) => (
                    <label key={s.id} className={`flex cursor-pointer items-center gap-3 border-b border-line px-3 py-2 text-sm last:border-b-0 ${sz?.id === s.id ? 'bg-raised' : 'hover:bg-hover'}`}>
                      <input type="radio" name="size" checked={sz?.id === s.id} onChange={() => setSize(s.id)} />
                      <span className="w-24 font-mono text-xs text-zinc-100">{s.id}</span>
                      <span className="flex-1 text-xs text-zinc-400">
                        {s.cpus} CPU · {Math.round(s.memory_mb / 1024)} GB · {s.disk_gb} GB disk{s.arch === 'arm64' ? ' · Arm' : ''}
                      </span>
                      <span className="text-xs text-zinc-200">{money(s.prices?.[reg] ?? s.monthly, s.currency)}/mo</span>
                    </label>
                  ))}
                </div>
              </fieldset>
            </>
          )}
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex items-center justify-between gap-3 border-t border-line pt-4">
            <span className="text-sm text-zinc-400">{sz ? <><span className="text-zinc-100">{money(price, sz.currency)}</span> a month, billed by {configured.find((p) => p.id === chosen)?.title}</> : null}</span>
            <Button type="submit" variant="accent" busy={busy} disabled={!sz}>Create server</Button>
          </div>
        </form>
      )}
    </Modal>
  )
}

const cloudTone: Record<CloudServer['status'], 'ok' | 'warn' | 'bad' | 'busy' | 'idle'> = {
  creating: 'busy', booting: 'busy', ready: 'ok', failed: 'bad', destroying: 'warn',
}
const cloudLabel: Record<CloudServer['status'], string> = {
  creating: 'Creating', booting: 'Joining', ready: 'Joined', failed: 'Did not join', destroying: 'Destroying',
}

// PendingServers shows the cloud servers that are not, or no longer, nodes.
export function PendingServers({ admin }: { admin: boolean }) {
  const res = useResource(['cloud'], api.cloud)
  const [remove, setRemove] = useState<CloudServer | null>(null)
  const pending = res.data?.servers.filter((s) => s.status !== 'ready') ?? []
  return (
    <>
      {pending.map((s) => (
        <section key={s.id} className="overflow-hidden rounded-2xl border border-dashed border-line-strong bg-panel">
          <header className="flex items-center gap-3 px-5 py-4">
            <span className="grid size-10 place-items-center rounded-xl bg-raised text-zinc-400 ring-1 ring-line"><Icon name="server" className="size-5" /></span>
            <div className="min-w-0 flex-1">
              <div className="truncate font-semibold">{s.name}</div>
              <div className="truncate text-xs text-zinc-500">{s.provider} · {s.region} · {s.size} · {money(s.monthly, s.currency)}/mo{s.ipv4 && ` · ${s.ipv4}`}</div>
            </div>
            <Status tone={cloudTone[s.status]}>{cloudLabel[s.status]}</Status>
          </header>
          {s.message && <p className="border-t border-line px-5 py-3 text-sm text-zinc-400">{s.message}</p>}
          {admin && s.status !== 'destroying' && (
            <div className="flex justify-end border-t border-line px-5 py-2.5">
              <Button size="sm" variant="ghost" onClick={() => setRemove(s)}><Icon name="trash" className="size-3.5" /> Destroy</Button>
            </div>
          )}
        </section>
      ))}
      {remove && (
        <Confirm title={`Destroy ${remove.name}?`} danger confirm="Destroy"
          body={`DokForge deletes it at ${remove.provider}, with its disk. It has not joined, so nothing runs on it.`}
          onConfirm={async () => { await api.removeCloudServer(remove.id); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </>
  )
}
