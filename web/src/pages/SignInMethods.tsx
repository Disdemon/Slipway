import { useState, type FormEvent, type ReactNode } from 'react'
import { APIError, api, type SSOProvider, type SSOProviderID, type User } from '../api'
import { changed } from '../changed'
import { useResource } from '../live'
import { Button, Card, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Modal, Pill, Status, Time, Switch } from '../ui'
import { cancelled, makePasskey, passkeysWork } from '../webauthn'

// Passkeys and single sign-on (ADR-045).

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))
const reauth = (e: unknown) => e instanceof APIError && e.body.reauth === true

// ReauthNote explains that changing passkeys needs a fresh sign-in.
function ReauthNote({ onSignOut }: { onSignOut: () => void }) {
  return (
    <div className="space-y-2">
      <ErrorNote>For your safety, passkeys change only within 15 minutes of signing in. Sign out and in again, then try once more.</ErrorNote>
      <Button size="sm" onClick={onSignOut}><Icon name="logout" /> Sign out</Button>
    </div>
  )
}

// AddPasskey makes a passkey on this device and saves it.
export function AddPasskey({ onAdded, onSignOut, variant = 'secondary' }: {
  onAdded: () => void
  onSignOut: () => void
  variant?: 'primary' | 'secondary'
}) {
  const [name, setName] = useState(() => guessDevice())
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const answer = await makePasskey(await api.passkeyRegisterBegin())
      await api.addPasskey(answer, name)
      setOpen(false)
      onAdded()
    } catch (err) {
      if (!cancelled(err)) setError(err)
    }
    setBusy(false)
  }
  return (
    <>
      <Button variant={variant} onClick={() => setOpen(true)} disabled={!passkeysWork()}><Icon name="key" /> Add a passkey</Button>
      {open && (
        <Modal title="Add a passkey" onClose={() => setOpen(false)}>
          <form onSubmit={submit} className="space-y-4 text-sm">
            <p className="text-zinc-400">
              Your browser asks where to keep it: this device, your phone, or a password manager such as 1Password or iCloud Keychain.
              Then you can sign in with it, with no password or code.
            </p>
            <Field label="Name" hint="To tell your passkeys apart.">
              <Input autoFocus required maxLength={60} value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
            {error !== null && (reauth(error) ? <ReauthNote onSignOut={onSignOut} /> : <ErrorNote>{errText(error)}</ErrorNote>)}
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
              <Button type="submit" variant="primary" busy={busy}>Continue</Button>
            </div>
          </form>
        </Modal>
      )}
    </>
  )
}

function guessDevice() {
  const ua = navigator.userAgent
  if (/iPhone|iPad/.test(ua)) return 'iPhone'
  if (/Android/.test(ua)) return 'Android phone'
  if (/Mac/.test(ua)) return 'Mac'
  if (/Windows/.test(ua)) return 'Windows PC'
  return 'Passkey'
}

// PasskeysCard lists the member's passkeys and adds and removes them.
export function PasskeysCard({ user, onUser, onSignOut }: { user: User; onUser: (u: User) => void; onSignOut: () => void }) {
  const res = useResource(['passkeys'], api.passkeys)
  const [remove, setRemove] = useState<{ id: string; name: string } | null>(null)
  const [error, setError] = useState<unknown>(null)
  const keys = res.data?.passkeys ?? []
  const changed = (n: number) => { onUser({ ...user, passkeys: n }); res.reload() }
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="key" className="size-4 text-zinc-400" /> Passkeys</span>}
      actions={res.data?.available && <AddPasskey onAdded={() => changed(keys.length + 1)} onSignOut={onSignOut} />}>
      <div className="space-y-3 px-5 py-4 text-sm">
        <p className="text-zinc-400">
          A passkey signs you in with your fingerprint, face or device PIN, with no password or code. It also confirms a password sign-in in
          place of the authenticator app's code. {user.sso?.length ? `You can sign in with ${user.sso.map(ssoName).join(' and ')} too.` : ''}
        </p>
        {res.error && <ErrorNote>{res.error}</ErrorNote>}
        {res.data && !res.data.available && (
          <p className="rounded-lg border border-line bg-raised px-3 py-2 text-xs text-zinc-300">
            Passkeys work only at the dashboard's own address, <a className="underline" href={res.data.dashboard_url}>{res.data.dashboard_url}</a>,
            over HTTPS.
          </p>
        )}
        {res.data?.available && !passkeysWork() && <ErrorNote>This browser cannot use passkeys.</ErrorNote>}
        {error !== null && (reauth(error) ? <ReauthNote onSignOut={onSignOut} /> : <ErrorNote>{errText(error)}</ErrorNote>)}
      </div>
      {keys.length > 0 && (
        <ul className="divide-y divide-line border-t border-line text-sm">
          {keys.map((k) => (
            <li key={k.id} className="flex items-center gap-3 px-5 py-3">
              <Icon name="key" className="size-4 text-zinc-500" />
              <span className="min-w-0 flex-1">
                <span className="block truncate font-medium text-zinc-100">{k.name}</span>
                <span className="block text-xs text-zinc-500">
                  Added <Time iso={k.created_at} />{k.last_used_at ? <>, last used <Time iso={k.last_used_at} /></> : ', not used yet'}
                </span>
              </span>
              <Button size="sm" variant="ghost" onClick={() => { setError(null); setRemove(k) }}>Remove</Button>
            </li>
          ))}
        </ul>
      )}
      {remove && (
        <Confirm title={`Remove ${remove.name}?`} danger confirm="Remove"
          body="It no longer signs you in here. Delete it from the device or password manager that keeps it too."
          onConfirm={async () => {
            try {
              await api.removePasskey(remove.id)
              changed(keys.length - 1)
            } catch (e) {
              if (!reauth(e)) throw e
              setError(e)
            }
          }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

const providerNames: Record<SSOProviderID, string> = { google: 'Google', github: 'GitHub', oidc: 'OpenID Connect' }
export const ssoName = (id: string) => providerNames[id as SSOProviderID] ?? id

const appHelp: Record<SSOProviderID, ReactNode> = {
  google: <>In the Google Cloud console: APIs &amp; Services → Credentials → Create credentials → OAuth client ID, of type <b>Web application</b>.</>,
  github: <>On GitHub: your organisation's Settings → Developer settings → OAuth Apps → New OAuth App. Its homepage is this dashboard.</>,
  oidc: <>In your provider (Authentik, Keycloak, Okta, Entra ID, Zitadel…): a new OAuth 2 / OpenID Connect application, confidential, with the scopes openid, email and profile.</>,
}

// SSOCard sets up single sign-on providers and the rule that requires it.
export function SSOCard({ user }: { user: User }) {
  const res = useResource(['sso'], api.sso)
  const [editing, setEditing] = useState<SSOProviderID | null>(null)
  const [remove, setRemove] = useState<SSOProvider | null>(null)
  const byID = new Map(res.data?.providers.map((p) => [p.id, p]))
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="lock" className="size-4 text-zinc-400" /> Single sign-on</span>}>
      <p className="border-b border-line px-5 py-3 text-sm text-zinc-400">
        Members sign in with Google, GitHub or your own identity provider, matched by a verified email they have here. People at your
        email domain or GitHub organisation can join on their own, if you let them.
      </p>
      {res.error && <div className="p-4"><ErrorNote>{res.error}</ErrorNote></div>}
      <ul className="divide-y divide-line text-sm">
        {(['google', 'github', 'oidc'] as const).map((id) => {
          const p = byID.get(id)
          return (
            <li key={id} className="flex flex-wrap items-center gap-3 px-5 py-3">
              <span className="min-w-0 flex-1">
                <span className="block font-medium text-zinc-100">{p?.name ?? providerNames[id]}</span>
                {p && <span className="block truncate text-xs text-zinc-500">{whoJoins(p)}</span>}
              </span>
              {p ? <Status tone="ok">Set up</Status> : <span className="text-xs text-zinc-500">Not set up</span>}
              {id === 'oidc' && !p && user.role !== 'owner'
                ? <span className="text-xs text-zinc-500">The Owner sets this up</span>
                : <Button size="sm" variant={p ? 'ghost' : 'secondary'} onClick={() => setEditing(id)}>{p ? 'Change' : 'Set up'}</Button>}
              {p && <Button size="sm" variant="ghost" onClick={() => setRemove(p)}>Remove</Button>}
            </li>
          )
        })}
      </ul>
      {res.data && <RequireSSO user={user} on={res.data.require_sso} providers={res.data.providers.length} onChange={res.reload} />}
      {editing && res.data && (
        <ProviderDialog id={editing} owner={user.role === 'owner'} current={byID.get(editing)} base={res.data.callback_base}
          onClose={() => setEditing(null)} onSaved={() => { setEditing(null); res.reload() }} />
      )}
      {remove && (
        <Confirm title={`Remove ${remove.name} sign-in?`} danger confirm="Remove"
          body="Members can no longer sign in with it, and their accounts there are unlinked. Members with no password or passkey cannot sign in until you set it up again."
          onConfirm={async () => { await api.deleteSSOProvider(remove.id); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

function whoJoins(p: SSOProvider) {
  const who = [...p.join_domains.map((d) => `@${d}`), ...p.join_orgs.map((o) => `${o} on GitHub`)]
  if (who.length === 0) return 'Members only'
  const reach = p.join_projects.length ? p.join_projects.join(', ') : 'every project'
  return `${who.join(', ')} join as ${p.join_role === 'developer' ? 'Developers' : 'Viewers'} of ${reach}`
}

function RequireSSO({ user, on, providers, onChange }: { user: User; on: boolean; providers: number; onChange: () => void }) {
  const [confirm, setConfirm] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  // The owner's password keeps working; anyone else needs another way in.
  const ready = user.role === 'owner' || (user.sso?.length ?? 0) > 0 || (user.passkeys ?? 0) > 0
  const turnOff = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setTeam({ require_sso: false })
      onChange()
    } catch (e) {
      setError(errText(e))
    }
    setBusy(false)
  }
  return (
    <div className="space-y-2 border-t border-line px-5 py-4 text-sm">
      <label className="flex items-start gap-3">
        <Switch checked={on} disabled={busy || (!on && (providers === 0 || !ready))}
          onChange={() => (on ? turnOff() : setConfirm(true))} className="mt-0.5 size-4" />
        <span>
          <span className="block text-zinc-200">Require single sign-on</span>
          <span className="block text-xs text-zinc-500">
            {providers === 0
              ? 'Set up a provider first.'
              : !on && !ready
                ? 'Sign in with single sign-on or add a passkey yourself first, or your password would stop working.'
                : 'Everyone but the owner signs in with single sign-on or a passkey; their passwords stop working. The owner\'s password stays, as the way back in.'}
          </span>
        </span>
      </label>
      {error && <ErrorNote>{error}</ErrorNote>}
      {confirm && (
        <Confirm title="Require single sign-on?" confirm="Require it"
          body="Passwords stop working for everyone but the owner, and everyone signed in with a password is signed out. API tokens keep working. Members sign in with single sign-on or a passkey from now on."
          onConfirm={async () => { await api.setTeam({ require_sso: true }); onChange() }}
          onClose={() => setConfirm(false)} />
      )}
    </div>
  )
}

const list = (s: string) => s.split(/[\s,]+/).map((x) => x.trim()).filter(Boolean)

// sameHost reports whether two addresses are on one server.
function sameHost(a: string, b: string) {
  try { return new URL(a).origin === new URL(b).origin } catch { return false }
}

function ProviderDialog({ id, owner, current, base, onClose, onSaved }: {
  id: SSOProviderID
  owner: boolean
  current?: SSOProvider
  base: string
  onClose: () => void
  onSaved: () => void
}) {
  const [name, setName] = useState(current?.id === 'oidc' ? current.name : '')
  const [issuer, setIssuer] = useState(current?.issuer ?? '')
  const [trust, setTrust] = useState(current?.trust_email ?? false)
  const [clientID, setClientID] = useState(current?.client_id ?? '')
  const [secret, setSecret] = useState('')
  const [domains, setDomains] = useState(current?.join_domains.join(', ') ?? '')
  const [orgs, setOrgs] = useState(current?.join_orgs.join(', ') ?? '')
  const [role, setRole] = useState<'developer' | 'viewer'>(current?.join_role ?? 'viewer')
  const [projects, setProjects] = useState(current?.join_projects.join(', ') ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // The saved secret goes to no server it was not given for.
  const keeps = !!current?.has_secret && (id !== 'oidc' || sameHost(issuer, current.issuer ?? ''))
  const callback = `${base}/api/v1/auth/sso/${id}/callback`
  const joins = list(domains).length + list(orgs).length > 0
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const now = {
        name, issuer, trust_email: trust, client_id: clientID, client_secret: secret, join_domains: list(domains),
        join_orgs: id === 'github' ? list(orgs) : [], join_role: role, join_projects: list(projects),
      }
      if (current) {
        await api.changeSSOProvider(id, changed({
          ...now, name: id === 'oidc' ? current.name : '', issuer: current.issuer ?? '', trust_email: current.trust_email ?? false, client_id: current.client_id,
          client_secret: '', join_domains: current.join_domains, join_orgs: current.join_orgs, join_role: current.join_role, join_projects: current.join_projects,
        }, now))
      } else await api.addSSOProvider(id, now)
      onSaved()
    } catch (err) {
      setError(errText(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={`${current ? 'Change' : 'Set up'} ${providerNames[id]} sign-in`} onClose={onClose} wide>
      <form onSubmit={submit} className="space-y-4 text-sm">
        <div className="space-y-2 rounded-lg border border-line bg-canvas px-3 py-2.5">
          <p className="text-zinc-400">{appHelp[id]} Register this as its redirect (callback) URL:</p>
          <div className="flex items-center gap-2">
            <code className="min-w-0 flex-1 break-all font-mono text-xs text-zinc-200">{callback}</code>
            <CopyButton text={callback} />
          </div>
        </div>
        {id === 'oidc' && (
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Name on the button" hint="Such as Authentik or Okta.">
              <Input value={name} maxLength={40} onChange={(e) => setName(e.target.value)} placeholder="Single sign-on" />
            </Field>
            <Field label="Issuer URL" hint={owner ? 'DokForge reads /.well-known/openid-configuration there.' : 'Only the Owner can change this: it decides who signs in as whom.'}>
              <Input required type="url" mono disabled={!owner} value={issuer} onChange={(e) => setIssuer(e.target.value)} placeholder="https://auth.example.com/application/o/dokforge/" />
            </Field>
          </div>
        )}
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Client ID">
            <Input required mono value={clientID} onChange={(e) => setClientID(e.target.value)} autoComplete="off" />
          </Field>
          <Field label="Client secret" hint={keeps ? 'Saved. Leave it empty to keep it.' : current?.has_secret ? 'The saved one is for the old issuer. Give the new one.' : 'DokForge keeps it encrypted.'}>
            <Input type="password" mono required={!keeps} value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="off" />
          </Field>
        </div>
        {id === 'oidc' && (
          <label className="flex items-start gap-3">
            <Switch checked={trust} disabled={!owner && !current?.trust_email} onChange={(e) => setTrust(e.target.checked)} className="mt-0.5" />
            <span>
              <span className="block text-zinc-200">Trust its email addresses</span>
              <span className="block text-xs text-zinc-500">
                For providers that check addresses but send no <code>email_verified</code> claim, such as Entra ID. Leave it off otherwise.
              </span>
            </span>
          </label>
        )}
        <fieldset className="space-y-3 rounded-lg border border-line px-4 pb-4 pt-2">
          <legend className="px-1 text-zinc-300">Who may join</legend>
          <p className="text-xs text-zinc-500">
            Members sign in with an account whose verified email they have here. To let others join at their first sign-in, name their email
            domain{id === 'github' ? ' or GitHub organisation' : ''}. Leave it empty for members only.
          </p>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Email domains">
              <Input value={domains} onChange={(e) => setDomains(e.target.value)} placeholder="example.com" />
            </Field>
            {id === 'github' && (
              <Field label="GitHub organisations">
                <Input value={orgs} onChange={(e) => setOrgs(e.target.value)} placeholder="acme" />
              </Field>
            )}
          </div>
          {joins && (
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label="They join as">
                <select value={role} onChange={(e) => setRole(e.target.value as 'developer' | 'viewer')}
                  className="w-full rounded-lg border border-line bg-panel px-3 py-2 text-zinc-100 focus:border-accent focus:outline-none">
                  <option value="viewer">Viewers: look, change nothing</option>
                  <option value="developer">Developers: ship apps</option>
                </select>
              </Field>
              <Field label="Reaching projects" hint="Empty for every project.">
                <Input value={projects} onChange={(e) => setProjects(e.target.value)} placeholder="shop, blog" />
              </Field>
            </div>
          )}
        </fieldset>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={busy}>{id === 'oidc' ? 'Check and save' : 'Save'}</Button>
        </div>
      </form>
    </Modal>
  )
}

// SignInBadges shows how a member signs in, on the members list.
export function SignInBadges({ member }: { member: User }) {
  return (
    <>
      {member.sso?.map((p) => <Pill key={p}>{ssoName(p)}</Pill>)}
      {(member.passkeys ?? 0) > 0 && <Pill>{member.passkeys === 1 ? 'Passkey' : `${member.passkeys} passkeys`}</Pill>}
      {member.has_password === false && <Pill>No password</Pill>}
    </>
  )
}
