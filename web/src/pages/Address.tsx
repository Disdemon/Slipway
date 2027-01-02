import { useEffect, useState, type FormEvent } from 'react'
import { api, type PanelAddress, type PanelAddresses } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link } from '../router'
import { Button, Card, Confirm, CopyButton, ErrorNote, Host, Icon, Input, Loading, Pill, Status, toast } from '../ui'
import { cleanHost } from './AddDomain'

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

const states = {
  waiting: { tone: 'busy', say: 'Waiting for its DNS' },
  working: { tone: 'ok', say: 'Works' },
  failing: { tone: 'bad', say: 'Stopped working' },
} as const

// AddressCard gives the dashboard domains of its own (ADR-133). The one
// DokForge was installed with always stays, so nobody is locked out.
export function AddressCard() {
  const owner = useCan('owner')
  const res = useResource(['addresses'], api.addresses)
  const [list, setList] = useState<PanelAddresses>()
  const [remove, setRemove] = useState<PanelAddress | null>(null)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const { reload } = res
  useEffect(() => setList(res.data), [res.data])
  // dokd looks every few seconds whether a new domain leads here.
  const waiting = !!list?.addresses.some((a) => a.state === 'waiting' || a.state === 'failing')
  useEffect(() => {
    if (!waiting) return
    const t = setInterval(reload, 5_000)
    return () => clearInterval(t)
  }, [waiting, reload])
  const main = list?.addresses.find((a) => a.main)
  const here = list?.addresses.find((a) => a.domain === location.hostname)
  const use = async (a: PanelAddress) => {
    setBusy(a.domain)
    setError('')
    try {
      setList(await api.setMainAddress(a.domain))
      toast(`${a.domain} is the main address now`)
    } catch (e) {
      setError(errText(e))
    } finally {
      setBusy('')
    }
  }
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="globe" className="size-4 text-zinc-400" /> Address of this dashboard</span>}>
      <p className="border-b border-line px-5 py-3 text-sm text-zinc-400">
        Open DokForge at a domain of your own. It gets its HTTPS certificate by itself, and every address here keeps working.
      </p>
      {res.error && <div className="p-4"><ErrorNote>{res.error}</ErrorNote></div>}
      {!list ? !res.error && <div className="px-5 py-4"><Loading rows={2} /></div> : (
        <>
          {main && here && main.domain !== here.domain && main.state !== 'failing' && (
            <p className="border-b border-line bg-raised/40 px-5 py-2.5 text-sm text-zinc-300">
              The main address is <a href={`${main.url}/settings#address`} className="break-all text-accent-strong underline underline-offset-2">{main.domain}</a>. Sign in there once, then use that.
            </p>
          )}
          <ul className="divide-y divide-line text-sm">
            {list.addresses.map((a) => (
              <li key={a.domain} className="space-y-2.5 px-5 py-3">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                  <span className="flex min-w-0 flex-1 basis-56 flex-wrap items-center gap-x-2 gap-y-1">
                    <a href={a.url} target="_blank" rel="noreferrer" className="min-w-0 font-mono text-xs text-zinc-100 hover:text-accent-strong hover:underline"><Host name={a.domain || a.url} /></a>
                    {a.main && <Pill tone="accent">Main</Pill>}
                  </span>
                  {a.state ? <Status tone={states[a.state].tone}>{states[a.state].say}</Status> : <span className="text-xs text-zinc-500">From the installation</span>}
                  {owner && !a.main && (
                    <Button size="sm" variant={a.state === 'working' ? 'secondary' : 'ghost'} busy={busy === a.domain} onClick={() => use(a)}
                      title={a.state === 'waiting' ? 'DokForge cannot reach it. Make it the main address if you can.' : 'Links, webhooks and invitations use the main address'}>
                      {a.state && a.state !== 'working' ? 'Use anyway' : 'Make main'}
                    </Button>
                  )}
                  {owner && !a.installed && <Button size="sm" variant="ghost" onClick={() => setRemove(a)} title={`Remove ${a.domain}`}><Icon name="trash" className="size-3.5" /><span className="sr-only">Remove {a.domain}</span></Button>}
                </div>
                {a.state && a.state !== 'working' && <ToDo a={a} server={list.server} />}
              </li>
            ))}
          </ul>
          {list.hooks && <p className="border-t border-line px-5 py-2.5 text-xs text-amber-300">{list.hooks}</p>}
          <div className="border-t border-line px-5 py-4">
            {list.blocked ? <p className="text-sm text-zinc-400">{list.blocked}</p>
              : !owner ? <p className="text-sm text-zinc-500">Only an Owner can change these.</p>
              : <Add list={list} onAdded={setList} />}
            {error && <div className="mt-3"><ErrorNote>{error}</ErrorNote></div>}
          </div>
        </>
      )}
      {remove && (
        <Confirm title={`Remove ${remove.domain}?`} danger confirm="Remove"
          body={<div className="space-y-3">
            <p>The dashboard no longer opens there. Passkeys made at it stop working, and so do links to it.</p>
            {remove.domain === location.hostname && <p className="text-amber-200">You are using it now. You go on at <span className="font-mono text-xs">{other(list, remove)?.domain}</span>, and sign in again there.</p>}
          </div>}
          onConfirm={async () => {
            const next = await api.removeAddress(remove.domain)
            if (remove.domain === location.hostname) {
              const to = other(next, remove)
              if (to) return location.assign(`${to.url}/settings#address`)
            }
            setList(next)
          }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

// other is where to go on once an address is gone.
const other = (list: PanelAddresses | undefined, gone: PanelAddress) => {
  const rest = list?.addresses.filter((a) => a.domain !== gone.domain) ?? []
  return rest.find((a) => a.main) ?? rest.find((a) => a.installed) ?? rest[0]
}

// ToDo says what an address still needs: a DNS record, if DokForge does not set
// it, or a moment.
function ToDo({ a, server }: { a: PanelAddress; server?: string }) {
  const done = a.dns?.state === 'managed'
  return (
    <div className="space-y-2 rounded-lg border border-line bg-canvas/60 px-3.5 py-3 text-xs text-zinc-400">
      {done ? <p>DokForge set its DNS at Cloudflare. It works once the internet knows, usually within a minute or two.</p> : (
        <>
          <p>{a.dns?.zone && a.dns.message ? a.dns.message : 'Add this record where you manage the domain’s DNS:'}</p>
          {server ? (
            <div className="flex flex-wrap items-center gap-x-5 gap-y-1.5 font-mono text-zinc-200">
              <span><span className="mr-2 font-sans text-zinc-500">Type</span>{server.includes(':') ? 'AAAA' : 'A'}</span>
              <span className="min-w-0"><span className="mr-2 font-sans text-zinc-500">Name</span><Host name={a.domain} /></span>
              <span className="flex min-w-0 items-center gap-2"><span className="font-sans text-zinc-500">Value</span><span className="break-all">{server}</span><CopyButton text={server} /></span>
            </div>
          ) : <p>It should lead to the public address of the server this dashboard runs on.</p>}
        </>
      )}
      {a.message && <p className={a.state === 'failing' ? 'text-rose-300' : 'text-zinc-500'}>{a.message}</p>}
    </div>
  )
}

function Add({ list, onAdded }: { list: PanelAddresses; onAdded: (l: PanelAddresses) => void }) {
  const dns = useResource(['dns'], api.dns)
  const [value, setValue] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const host = cleanHost(value)
  const zones = dns.data?.zones.map((z) => z.name) ?? []
  const inZone = zones.find((z) => host === z || host.endsWith(`.${z}`))
  const ideas = zones.map((z) => `dok.${z}`).filter((d) => !list.addresses.some((a) => a.domain === d)).slice(0, 3)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onAdded(await api.addAddress(host))
      setValue('')
      toast(`${host} becomes the main address once it works`)
    } catch (err) {
      setError(errText(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="space-y-2.5">
      <div className="flex flex-wrap gap-2">
        <Input required mono value={value} onChange={(e) => setValue(e.target.value)} placeholder="dok.example.com" aria-label="Domain for the dashboard" autoCapitalize="none" className="min-w-0 flex-1 basis-56" />
        <Button type="submit" variant="accent" busy={busy} disabled={!host}>Add domain</Button>
      </div>
      {ideas.length > 0 && !value && (
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-zinc-500">
          In your Cloudflare:
          {ideas.map((d) => <button key={d} type="button" onClick={() => setValue(d)} className="rounded-md border border-line bg-raised/60 px-2 py-1 font-mono text-zinc-200 hover:border-line-strong hover:bg-hover">{d}</button>)}
        </div>
      )}
      <p className="text-xs text-zinc-500">
        {inZone ? <><span className="text-zinc-300">{inZone}</span> is at your Cloudflare, so its DNS is set for you.</>
          : dns.data && !dns.data.configured ? <>You add one DNS record yourself. Or <Link to="/settings#servers" className="text-accent-strong underline underline-offset-2">connect Cloudflare</Link>, and DokForge does that too.</>
          : 'You then see which DNS record to add.'}
      </p>
      <p className="text-xs text-zinc-500">
        At a new address you sign in again. A passkey belongs to the address it was made at, so add one there too. If you sign in with Google, GitHub or another provider, tell it the new callback address under <Link to="/settings#team" className="text-accent-strong underline underline-offset-2">Team</Link>.
      </p>
      {error && <ErrorNote>{error}</ErrorNote>}
    </form>
  )
}
