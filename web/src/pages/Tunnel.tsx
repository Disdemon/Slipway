import { useState } from 'react'
import { api, type Node, type Service } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link } from '../router'
import { Button, Confirm, ErrorNote, Field, Icon, Modal, Status, toast, toastError } from '../ui'
import { cloudflareTokens } from './Provisioning'
import { Panel } from './Server'

const states = {
  starting: { tone: 'busy', say: 'Starting' },
  connected: { tone: 'ok', say: 'Connected' },
  disconnected: { tone: 'bad', say: 'Not connected' },
  failed: { tone: 'bad', say: 'Does not work' },
  stopping: { tone: 'busy', say: 'Turning off' },
} as const

// TunnelPanel lets a server's visitors in through Cloudflare, so that it needs
// no open ports (ADR-087).
export function TunnelPanel({ n, here }: { n: Node; here: Service[] }) {
  const admin = useCan('admin')
  const dns = useResource(admin ? ['dns'] : ['dns', 'none'], () => (admin ? api.dns() : Promise.resolve(undefined)))
  const [asking, setAsking] = useState<'' | 'on' | 'off'>('')
  const [checking, setChecking] = useState(false)
  const t = n.tunnel
  if (!admin) return null
  const configured = !!dns.data?.configured
  const mayNot = configured && dns.data?.tunnels === false
  const check = async () => {
    setChecking(true)
    try {
      if ((await api.checkDNS()).tunnels === false) toastError('The token still may not make tunnels')
      dns.reload()
    } catch (e) {
      toastError(e instanceof Error ? e.message : String(e))
    } finally {
      setChecking(false)
    }
  }
  // Its apps' domains that visitors reach past the tunnel.
  // The dashboard's own is one of them: closing its ports would lock everyone out.
  const own = n.system?.control_plane ? (dns.data?.hosts ?? []).filter((h) => h.kind && !h.tunnel).map((h) => h.host) : []
  const direct = [...new Set([...own, ...here.flatMap((s) => s.domains.map((d) => d.host))])].filter((h) => !t?.domains.includes(h)).sort()
  const why = (host: string) => {
    if (host.endsWith('.sslip.io')) return 'A free address always leads straight to the server.'
    const st = dns.data?.hosts.find((h) => h.host === host)
    if (st && st.state !== 'managed' && st.message) return st.message
    if (st?.note) return st.note
    if (here.some((s) => (s.replicas ?? 1) > 1 && s.domains.some((d) => d.host === host))) return 'Its app also runs on a server without a tunnel, or has not moved yet.'
    return 'Not moved yet.'
  }
  const st = t && states[t.state]
  return (
    <Panel title="Cloudflare tunnel" more={st && <span className="text-xs"><Status tone={st.tone}>{st.say}</Status></span>}>
      <div className="space-y-3 px-5 py-4 text-sm">
        {!t ? (
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3">
            <p className="min-w-0 max-w-2xl text-zinc-400">
              Off. With a tunnel, visitors come in through Cloudflare, so you can close ports 80 and 443. It also works behind a home router.
              {dns.data && !configured && ' It needs a Cloudflare token.'}
              {mayNot && <span className="mt-1.5 block text-amber-200">Your Cloudflare token may not make tunnels. <a href={cloudflareTokens} target="_blank" rel="noreferrer" className="underline underline-offset-2">Edit it at Cloudflare</a> and add Account · Cloudflare Tunnel · Edit.</span>}
            </p>
            {dns.data && (mayNot ? <Button busy={checking} onClick={check}>Check again</Button> : configured
              ? <Button disabled={!n.connected} title={n.connected ? undefined : 'The server is not connected'} onClick={() => setAsking('on')}>Use a tunnel</Button>
              : <Link to="/settings#servers" className="inline-flex items-center gap-1.5 text-sm text-accent-strong hover:underline">Connect Cloudflare <Icon name="chevron" className="size-3.5 -rotate-90" /></Link>)}
          </div>
        ) : (
          <>
            {t.state === 'starting' && !t.message && <p className="text-zinc-400">The server connects to Cloudflare. Its domains move over once it has, usually within a minute.</p>}
            {t.state === 'stopping' && !t.message && <p className="text-zinc-400">Its domains go back to the server’s own address. Then the tunnel is deleted.</p>}
            {t.message && (t.state === 'failed' || t.state === 'disconnected' ? <ErrorNote>{t.message}</ErrorNote> : <p className="text-zinc-400">{t.message}</p>)}
            {t.domains.length > 0 && <Hosts label={t.state === 'connected' ? 'Visitors come through it to' : t.state === 'stopping' ? 'Still to move back' : 'Waiting for it'} hosts={t.domains} />}
            {(t.state === 'connected' || t.state === 'disconnected') && direct.length > 0 && <Hosts label="Still reached directly" hosts={direct} why={why} />}
            <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 border-t border-line pt-3">
              <p className="min-w-0 max-w-2xl text-xs text-zinc-500">
                {t.state !== 'connected' ? <>It is called <span className="font-mono">{t.name}</span> at Cloudflare.</>
                  : t.domains.length === 0 ? 'No domain uses it yet. Domains in your Cloudflare zones move to it by themselves.'
                  : direct.length > 0 ? 'Keep ports 80 and 443 open for the domains that are still reached directly.'
                  : 'You can now close ports 80 and 443 of this server to the internet.'}
              </p>
              {t.state !== 'stopping' && <Button size="sm" onClick={() => setAsking('off')}>Turn off</Button>}
            </div>
          </>
        )}
        {dns.error && <ErrorNote>{dns.error}</ErrorNote>}
      </div>
      {asking === 'on' && <TurnOn n={n} zones={dns.data?.zones ?? []} onClose={() => setAsking('')} />}
      {asking === 'off' && (
        <Confirm title={`Turn off the tunnel of ${n.hostname}?`} danger confirm="Turn off"
          body={<div className="space-y-3">
            <p>Its domains go back to the server’s own address, and the tunnel is deleted.</p>
            <p className="text-amber-200">First open ports 80 and 443 of the server, and behind a home router forward both to it. Otherwise nobody reaches {t?.domains.length ? 'these:' : 'its apps.'}</p>
            {!!t?.domains.length && <Hosts hosts={t.domains} />}
          </div>}
          onConfirm={async () => { await api.disableTunnel(n.id); toast('The tunnel is being turned off') }}
          onClose={() => setAsking('')} />
      )}
    </Panel>
  )
}

function Hosts({ label, hosts, why }: { label?: string; hosts: string[]; why?: (host: string) => string | undefined }) {
  const [all, setAll] = useState(false)
  const shown = all || hosts.length <= 6 ? hosts : hosts.slice(0, 5)
  return (
    <div>
      {label && <div className="text-xs text-zinc-500">{label}</div>}
      <ul className="mt-1 space-y-1.5">
        {shown.map((h) => (
          <li key={h} className="min-w-0">
            <a href={`https://${h}`} target="_blank" rel="noreferrer" className="break-all font-mono text-xs text-zinc-200 hover:text-accent-strong hover:underline">{h}</a>
            {why?.(h) && <span className="block border-l border-line-strong pl-2.5 text-xs text-zinc-500">{why(h)}</span>}
          </li>
        ))}
      </ul>
      {shown.length < hosts.length && <button type="button" onClick={() => setAll(true)} className="mt-1 text-xs text-accent-strong underline-offset-2 hover:underline">Show {hosts.length - shown.length} more</button>}
    </div>
  )
}

// TurnOn asks once, and for the account only if there are several.
function TurnOn({ n, zones, onClose }: { n: Node; zones: { name: string; account?: { id: string; name: string } }[]; onClose: () => void }) {
  const accounts = [...new Map(zones.flatMap((z) => (z.account?.id ? [[z.account.id, z.account] as const] : []))).values()]
  const [account, setAccount] = useState(accounts[0]?.id ?? '')
  const names = zones.filter((z) => accounts.length < 2 || z.account?.id === account).map((z) => z.name)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await api.enableTunnel(n.id, accounts.length > 1 ? account : undefined)
      toast('The tunnel is starting')
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  return (
    <Modal title="Let visitors in through Cloudflare?" onClose={onClose}>
      <div className="space-y-4 text-sm leading-relaxed text-zinc-400">
        <p>{n.hostname} connects to Cloudflare. Once it has, its domains under <span className="text-zinc-200">{names.join(', ')}</span> move over by themselves. Names with more dots than <span className="font-mono text-xs">app.{names[0] ?? 'example.com'}</span> stay as they are: Cloudflare’s free certificate does not cover them.</p>
        {accounts.length > 1 && (
          <Field label="Cloudflare account" hint="A tunnel only takes domains of its own account.">
            <select value={account} onChange={(e) => setAccount(e.target.value)} className="h-9 w-full rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-200 focus:border-accent focus:outline-none">
              {accounts.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
            </select>
          </Field>
        )}
        <p>Cloudflare then sees everything visitors send and get, passwords too, as it does for any domain that goes through it.</p>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} onClick={run} data-autofocus>Use a tunnel</Button>
        </div>
      </div>
    </Modal>
  )
}
