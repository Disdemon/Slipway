import { useState, type KeyboardEvent } from 'react'
import { api, APIError, type RegistryLogin } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link } from '../router'
import { Button, Card, Confirm, ErrorNote, Field, Icon, Input, Time, toast } from '../ui'

// Registry sign-ins: the user name and password servers pull private images
// with. See docs/adr/0071-registry-sign-ins.md.

const HUB = 'docker.io'

const known: { address: string; label: string; user: string; hint: string; token: string }[] = [
  { address: 'ghcr.io', label: 'GitHub', user: 'your GitHub user name', hint: 'Your GitHub user name, and a personal access token (classic) with the read:packages scope.', token: 'https://github.com/settings/tokens/new?scopes=read:packages&description=DokForge' },
  { address: HUB, label: 'Docker Hub', user: 'your Docker ID', hint: 'Your Docker ID, and an access token that may read.', token: 'https://app.docker.com/settings/personal-access-tokens' },
  { address: 'registry.gitlab.com', label: 'GitLab', user: 'your user name', hint: 'Your user name, and an access token or deploy token with the read_registry scope.', token: 'https://gitlab.com/-/user_settings/personal_access_tokens?name=DokForge&scopes=read_registry' },
]
const anyHint = 'The user name and password, or access token, you would give docker login. One that may only read is enough.'

// repositoryOf is an image's full name without its version, as Docker reads
// it: nginx:1 is docker.io/library/nginx.
function repositoryOf(image: string): string {
  let name = image.trim().split('@')[0]
  if (name.lastIndexOf(':') > name.lastIndexOf('/')) name = name.slice(0, name.lastIndexOf(':'))
  const [first, ...rest] = name.split('/')
  const host = first.toLowerCase()
  if (rest.length === 0) return `${HUB}/library/${name}`
  if (!/[.:]/.test(host) && host !== 'localhost') return `${HUB}/${name}`
  if (['index.docker.io', 'registry-1.docker.io', HUB].includes(host)) return `${HUB}/${rest.length > 1 ? '' : 'library/'}${rest.join('/')}`
  return `${host}/${rest.join('/')}`
}

const loginFor = (logins: RegistryLogin[], image: string) => {
  const name = repositoryOf(image) + '/'
  return logins.filter((l) => name.startsWith(l.address + '/')).sort((a, b) => b.address.length - a.address.length)[0]
}

const nameOf = (address: string) => known.find((k) => k.address === address)?.label

const services = (n: number) => (n === 0 ? 'no service uses it yet' : `used by ${n} service${n === 1 ? '' : 's'}`)

export function RegistriesCard() {
  const saved = useResource(['registries'], api.registries)
  const [remove, setRemove] = useState<RegistryLogin | null>(null)
  const list = saved.data?.logins ?? []
  // Coming from a deploy a registry refused, its sign-in is open.
  const asked = new URLSearchParams(window.location.search).get('registry') ?? ''
  const theirs = asked ? list.find((l) => l.address === asked || l.address.startsWith(asked + '/'))?.address : undefined
  const [opened, setReplace] = useState<string | null | undefined>(undefined)
  const replace = opened === undefined ? theirs ?? null : opened
  const old = saved.data?.old_servers ?? []

  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="box" className="size-4 text-zinc-400" />Private images</span>}>
      <div className="space-y-4 px-5 py-4">
        <p className="text-sm leading-relaxed text-zinc-400">
          Sign in once to the registry your private images are in. Your servers then pull them by themselves, and builds can start from them.
          Everyone who may deploy here can run the images a sign-in reaches.
        </p>
        {saved.error && <ErrorNote>{saved.error}</ErrorNote>}
        {list.length > 0 && old.length > 0 && (
          <div role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2.5 text-sm text-amber-200">
            {old.join(', ')} {old.length === 1 ? 'needs' : 'need'} an update before {old.length === 1 ? 'it' : 'they'} can pull private images. <Link to="/settings#updates" className="underline">Go to Updates</Link>
          </div>
        )}
        {list.length > 0 && (
          <ul className="divide-y divide-line rounded-lg border border-line">
            {list.map((l) => (
              <li key={l.id} className="px-3 py-2.5 text-sm">
                <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
                  <div className="min-w-0">
                    <div className="truncate font-mono text-xs text-zinc-100">{l.address}{nameOf(l.address) && <span className="ml-2 font-sans text-xs text-zinc-500">{nameOf(l.address)}</span>}</div>
                    <div className="text-xs text-zinc-500 [overflow-wrap:anywhere]">{l.username} · {services(l.services)} · saved <Time iso={l.updated_at} /></div>
                  </div>
                  <div className="flex shrink-0 gap-1">
                    <Button variant="ghost" size="sm" onClick={() => setReplace(replace === l.address ? null : l.address)}>{replace === l.address ? 'Cancel' : 'New password'}</Button>
                    <Button variant="ghost" size="sm" onClick={() => setRemove(l)}>Remove</Button>
                  </div>
                </div>
                {replace === l.address && (
                  <div className="mt-3"><SignIn address={l.address} username={l.username} onSaved={() => { setReplace(null); saved.reload() }} /></div>
                )}
              </li>
            ))}
          </ul>
        )}
        {saved.data && <AddSignIn first={theirs ? null : asked || (list.length === 0 ? 'ghcr.io' : null)} taken={list.map((l) => l.address)} onSaved={saved.reload} />}
      </div>
      {remove && (
        <Confirm
          title={`Remove the sign-in for ${remove.address}?`}
          body={remove.services > 0
            ? `${remove.services} service${remove.services === 1 ? ' pulls its' : 's pull their'} image with it. What runs keeps running, but the next deploy of a private image fails.`
            : 'DokForge forgets the password. No service uses it now.'}
          confirm="Remove"
          danger
          onConfirm={async () => {
            await api.removeRegistry(remove.id)
            saved.reload()
          }}
          onClose={() => setRemove(null)}
        />
      )}
    </Card>
  )
}

function AddSignIn({ first, taken, onSaved }: { first: string | null; taken: string[]; onSaved: () => void }) {
  const free = known.filter((k) => !taken.includes(k.address))
  const [picked, setPicked] = useState<string | null>(null)
  const at = picked ?? first
  // One that has no button of its own is another registry, filled in.
  const other = at !== null && !free.some((k) => k.address === at)
  const choice = 'h-8 rounded-lg border px-3 text-sm transition-colors'
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Registry to sign in to">
        <span className="mr-1 text-xs font-medium text-zinc-300">Sign in to</span>
        {[...free, { address: '', label: 'Another registry' }].map((k) => (
          <button key={k.address} type="button" aria-pressed={k.address ? at === k.address : other} onClick={() => setPicked(k.address)}
            className={`${choice} ${(k.address ? at === k.address : other) ? 'border-accent bg-accent/10 text-accent-strong' : 'border-line-strong text-zinc-300 hover:bg-hover'}`}>{k.label}</button>
        ))}
      </div>
      {at !== null && <SignIn key={at} address={other ? '' : at} typed={at} onSaved={() => { setPicked(null); onSaved() }} />}
    </div>
  )
}

// SignIn asks for one registry's user name and password. It is not a form of
// its own, as it also opens inside one.
function SignIn({ address: fixed, typed = fixed, username: before = '', onSaved, onCancel }: { address: string; typed?: string; username?: string; onSaved: (l: RegistryLogin) => void; onCancel?: () => void }) {
  const [address, setAddress] = useState(typed)
  const [username, setUsername] = useState(before)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [unreachable, setUnreachable] = useState(false)
  const about = known.find((k) => k.address === address)
  const ready = !!address.trim() && !!username.trim() && !!password.trim()

  const save = async (unchecked = false) => {
    if (!ready || busy) return
    setBusy(true)
    setError('')
    setUnreachable(false)
    try {
      const l = await api.saveRegistry({ address: address.trim(), username: username.trim(), password: password.trim(), unchecked: unchecked || undefined })
      toast(unchecked ? `Saved for ${l.address}, unchecked` : `Signed in to ${l.address} as ${l.username}`)
      onSaved(l)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setUnreachable(e instanceof APIError && e.status === 503)
      setBusy(false)
    }
  }
  const enter = (e: KeyboardEvent) => {
    if (e.key !== 'Enter') return
    e.preventDefault()
    void save()
  }

  return (
    <div role="group" aria-label={`Sign in to ${fixed || 'a registry'}`} onKeyDown={enter} className="space-y-3 rounded-lg border border-line bg-canvas/60 p-3">
      {onCancel && <p className="text-xs font-medium text-zinc-300">Sign in to {about?.label ?? address} <span className="font-normal text-zinc-500">· saved for everyone who may deploy here</span></p>}
      {!fixed && (
        <Field label="Registry" hint="Its address, or a part of it such as ghcr.io/acme for an account that only reads that part.">
          <Input mono autoFocus value={address} onChange={(e) => setAddress(e.target.value)} placeholder="registry.example.com" />
        </Field>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label="User name"><Input mono value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" placeholder={about?.user} /></Field>
        <Field label="Password or token"><Input type="password" autoFocus={!!before} value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" /></Field>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="min-w-0 flex-1 basis-60 text-xs text-zinc-400">{about?.hint ?? anyHint}{about && <> <a href={about.token} target="_blank" rel="noreferrer" className="whitespace-nowrap text-accent-strong hover:underline">Create a token</a></>}</p>
        <div className="flex gap-2">
          {onCancel && <Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button>}
          <Button type="button" variant="primary" busy={busy} disabled={!ready} onClick={() => save()}>{before ? 'Save' : 'Sign in'}</Button>
        </div>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {unreachable && (
        <div className="flex flex-wrap items-center justify-between gap-3 text-xs text-zinc-400">
          <span className="min-w-0 flex-1 basis-60">The address is right, but only your servers can reach it? Save it as it is. The first deploy shows whether it works.</span>
          <Button size="sm" type="button" disabled={busy} onClick={() => save(true)}>Save without checking</Button>
        </div>
      )}
    </div>
  )
}

// PullsAs says, below the name of an image, who it is pulled as, and lets an
// admin sign in there and then.
export function PullsAs({ image }: { image: string }) {
  const saved = useResource(['registries'], api.registries)
  const admin = useCan('admin')
  const [open, setOpen] = useState('')
  const name = image.trim()
  // Without a slash it is one of Docker Hub's own, which are all public.
  if (!saved.data || !/^[\w.:-]+\/[\w./-]*\w/.test(name)) return null
  const login = loginFor(saved.data.logins, name)
  if (login) {
    return (
      <p className="flex items-start gap-1.5 text-xs text-zinc-400">
        <Icon name="lock" className="mt-px size-3.5 shrink-0 text-accent-strong" />
        <span className="min-w-0 [overflow-wrap:anywhere]">Pulled as <span className="text-zinc-200">{login.username}</span>, the sign-in saved for <span className="font-mono">{login.address}</span></span>
      </p>
    )
  }
  const host = repositoryOf(name).split('/')[0]
  const where = nameOf(host) ?? host
  if (!admin) return <p className="text-xs text-zinc-500">If it is private, ask an admin to sign in to {where} in Settings → Registries first.</p>
  if (open !== host) return <p className="text-xs text-zinc-500">Is it private? <button type="button" onClick={() => setOpen(host)} className="text-accent-strong underline underline-offset-2">Sign in to {where}</button></p>
  return <SignIn key={host} address={host} onCancel={() => setOpen('')} onSaved={() => { setOpen(''); saved.reload() }} />
}
