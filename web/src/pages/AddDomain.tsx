import { useEffect, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type DNSStatus, type FreeDomain, type Service } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Button, ErrorNote, Field, Host, Icon, Input, Tabs } from '../ui'

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// cleanHost turns what people paste, a URL perhaps, into a host name.
export const cleanHost = (v: string) => v.trim().toLowerCase().replace(/^https?:\/\//, '').replace(/[/?#].*$/, '')

// domainHint says what a domain needs: a free address needs nothing, but
// carries its server's IP address, so it cannot follow the app elsewhere.
export const domainHint = (host: string) => cleanHost(host).endsWith('.sslip.io')
  ? 'Works without any DNS setup. It is tied to this server, so it stops working if the app moves to another one.'
  : 'Point its DNS at your server. HTTPS is set up for you.'

// FreeAddress asks dokd for an address that needs no DNS, and hands it on.
export function FreeAddress({ project, env, name, onPick }: { project: string; env: string; name: string; onPick: (host: string) => void }) {
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState('')
  const ask = async () => {
    setBusy(true)
    setNote('')
    try {
      const d = await api.freeDomain(project, env, name)
      if (d.host) onPick(d.host)
      else setNote(d.message ?? 'There is no free address for it.')
    } catch (e) {
      setNote(message(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="text-xs">
      <button type="button" disabled={busy || !name} onClick={ask} className="text-accent-strong underline-offset-2 hover:underline disabled:opacity-50">
        No domain? Use a free address
      </button>
      {note && <p role="status" className="mt-1 text-amber-300">{note}</p>}
    </div>
  )
}

// AddDomain gives a service another domain, or its first. A free address and
// a domain of one's own are equal choices; the first is offered first to a
// service without any.
export function AddDomain({ s, onAdded, onCancel }: { s: Service; onAdded: () => void; onCancel?: () => void }) {
  // Only an Admin sees every zone; others those the project uses already.
  const admin = useCan('admin')
  const dns = useResource<DNSStatus>(admin ? ['dns'] : ['project-dns', s.project], () => (admin ? api.dns() : api.projectDNS(s.project)))
  const managed = !!dns.data?.configured
  const zones = [...new Set([...(dns.data?.zones.map((z) => z.name) ?? []), ...(dns.data?.hosts.flatMap((h) => (h.zone ? [h.zone] : [])) ?? [])])]
  const [free, setFree] = useState<FreeDomain | null>(null)
  const [mode, setMode] = useState<'free' | 'own'>(s.domains.length ? 'own' : 'free')
  const [own, setOwn] = useState('')
  // The port its other domain uses, or its health check, is the likely one.
  const [port, setPort] = useState(String(s.domains[0]?.port ?? s.spec.health?.port ?? ''))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    let gone = false
    api.freeDomain(s.project, s.environment, s.name)
      .catch((e): FreeDomain => ({ host: '', message: message(e) }))
      .then((d) => !gone && setFree(d))
    return () => { gone = true }
  }, [s.project, s.environment, s.name])
  const typed = cleanHost(own)
  const inZone = zones.find((z) => typed === z || typed.endsWith(`.${z}`))
  const sub = s.environment === PRODUCTION ? s.name : `${s.name}-${s.environment}`
  const ideas = zones.map((z) => `${sub}.${z}`).filter((d) => !dns.data?.hosts.some((h) => h.host === d)).slice(0, 3)
  const taken = !!free?.host && s.domains.some((d) => d.host === free.host)
  const host = mode === 'free' ? (taken ? '' : free?.host ?? '') : cleanHost(own)
  // DokForge serves a website without a container itself, at no port.
  const site = !!s.spec.site
  const p = port === '' || site ? 80 : Number(port)
  const valid = host !== '' && p >= 1 && p <= 65535
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!valid || busy) return
    setBusy(true)
    setError('')
    try {
      await api.setServiceDomain(s.project, s.environment, s.name, host, p)
      onAdded()
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} aria-label="Add a domain" className="space-y-4 rounded-xl border border-line px-4 pb-4 pt-2">
      <div><Tabs className="-mx-3 h-9" value={mode} onChange={setMode} tabs={[{ id: 'free', label: 'Free address' }, { id: 'own', label: 'Your own domain' }]} /></div>
      <div className={`grid gap-3 ${site ? '' : 'sm:grid-cols-[1fr_7rem]'}`}>
        {mode === 'own' ? (
          <div className="space-y-2">
            <Field label="Domain" hint={inZone ? <><span className="text-zinc-300">{inZone}</span> is at your Cloudflare, so its DNS is set for you, and HTTPS too.</>
              : <>{managed && !typed ? 'In your Cloudflare zones its DNS is set for you. Otherwise point it at' : 'Point its DNS at'} {free?.address ? <>your server, <span className="font-mono text-zinc-300">{free.address}</span></> : 'your server'}. HTTPS is set up for you.</>}>
              <Input mono autoFocus value={own} onChange={(e) => setOwn(e.target.value)} placeholder="app.example.com" autoCapitalize="none" />
            </Field>
            {ideas.length > 0 && !own && (
              <div className="flex flex-wrap items-center gap-1.5">
                {ideas.map((d) => <button key={d} type="button" onClick={() => setOwn(d)} className="max-w-full rounded-md border border-line bg-raised/60 px-2 py-1 text-left font-mono text-xs text-zinc-200 hover:border-line-strong hover:bg-hover"><Host name={d} /></button>)}
              </div>
            )}
          </div>
        ) : (
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-zinc-400">Address</div>
            {free?.host ? (
              <>
                <div className="flex min-h-8 items-center font-mono text-sm text-zinc-100"><Host name={free.host} /></div>
                <p className="text-xs text-zinc-500">{taken ? 'It already has this one.' : domainHint(free.host)}</p>
              </>
            ) : <p className="text-sm text-zinc-400">{free ? free.message ?? 'There is no free address for it.' : 'Finding one…'}</p>}
          </div>
        )}
        {!site && <Field label="App port" hint="What it listens on">
          <Input mono value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))} placeholder="80" inputMode="numeric" />
        </Field>}
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-1.5">
        {onCancel && <Button size="sm" variant="ghost" onClick={onCancel}>Cancel</Button>}
        <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}><Icon name="globe" className="size-3.5" /> {mode === 'free' ? 'Use this address' : 'Add domain'}</Button>
      </div>
    </form>
  )
}
