import { useState, type FormEvent, type ReactNode } from 'react'
import { api, can, roleTitle, type Role, type User } from '../api'
import { changed } from '../changed'
import { useResource } from '../live'
import { Button, Card, Confirm, CopyButton, Empty, ErrorNote, Field, Icon, Input, Mark, Modal, Pill, Time, Switch } from '../ui'
import { AddPasskey, SignInBadges } from './SignInMethods'
import { SetupDialog } from './TwoFactor'

// Teams and roles: members, their roles and project limits, temporary
// passwords, and the team's two-factor rule. See ADR-031.

const roles: { role: Role; text: string }[] = [
  { role: 'admin', text: 'Runs the place: servers, members, settings, the audit log, every project.' },
  { role: 'developer', text: 'Ships apps: creates, deploys, rolls back and configures services, reads logs.' },
  { role: 'viewer', text: 'Looks around: services, logs, metrics and alerts, but changes nothing.' },
]

// temporaryPassword makes a password to hand to a new member, such as
// k7qx-m3rt-zp9a-w2hd: 80 bits, easy to read out.
function temporaryPassword() {
  const alphabet = 'abcdefghjkmnpqrstuvwxyz23456789'
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  const chars = Array.from(bytes, (b) => alphabet[b % alphabet.length])
  return [0, 4, 8, 12].map((i) => chars.slice(i, i + 4).join('')).join('-')
}

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// MembersCard lists the team, for Admins.
export function MembersCard({ user }: { user: User }) {
  const members = useResource(['members'], api.members)
  const [editing, setEditing] = useState<User | 'new' | null>(null)
  const [resetting, setResetting] = useState<User | null>(null)
  const [confirm, setConfirm] = useState<{ kind: 'remove' | 'totp'; member: User } | null>(null)
  const [handed, setHanded] = useState<{ email: string; password: string } | null>(null)

  // Admins manage Developers and Viewers; only the owner manages Admins.
  const manageable = (m: User) => m.id !== user.id && m.role !== 'owner' && (m.role !== 'admin' || user.role === 'owner')

  return (
    <Card title={<span id="members">Members</span>} actions={<Button size="sm" variant="primary" onClick={() => setEditing('new')}><Icon name="plus" /> Add member</Button>}>
      {members.error && <div className="p-4"><ErrorNote>{members.error}</ErrorNote></div>}
      {handed && (
        <div className="space-y-2 border-b border-line bg-emerald-500/10 px-5 py-3 text-sm">
          <div>Give <span className="font-medium">{handed.email}</span> this temporary password. They choose their own when they first sign in; it is not shown again.</div>
          <div className="flex items-center gap-2">
            <code className="rounded-md border border-line bg-canvas px-2 py-1 font-mono text-sm">{handed.password}</code>
            <CopyButton text={handed.password} />
            <Button size="sm" variant="ghost" className="ml-auto" onClick={() => setHanded(null)}>Done</Button>
          </div>
        </div>
      )}
      {members.data?.length === 0 ? (
        <Empty>No members yet.</Empty>
      ) : (
        <ul className="divide-y divide-line">
          {members.data?.map((m) => (
            <li key={m.id} className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-5 py-3 text-sm">
              <div className="min-w-0 flex-1 basis-56">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="truncate font-medium text-zinc-100">{m.email}</span>
                  {m.id === user.id && <span className="text-xs text-zinc-500">you</span>}
                  <Pill tone={m.role === 'owner' || m.role === 'admin' ? 'accent' : 'idle'}>{roleTitle(m.role)}</Pill>
                  {m.must_change_password && <Pill tone="warn">Temporary password</Pill>}
                  <SignInBadges member={m} />
                </div>
                <div className="mt-0.5 flex flex-wrap gap-x-3 text-xs text-zinc-500">
                  <span>{m.all_projects === false ? `Projects: ${m.projects?.join(', ')}` : 'Every project'}</span>
                  <span>{m.totp ? 'Two-factor on' : 'Two-factor off'}</span>
                  <span>{m.last_seen_at ? <>Seen <Time iso={m.last_seen_at} /></> : 'Never signed in'}</span>
                </div>
              </div>
              {manageable(m) && (
                <div className="flex flex-wrap gap-1">
                  <Button size="sm" variant="ghost" onClick={() => setEditing(m)}>Edit</Button>
                  <Button size="sm" variant="ghost" onClick={() => setResetting(m)}>Reset password</Button>
                  {(m.totp || (m.passkeys ?? 0) > 0) && (
                    <Button size="sm" variant="ghost" onClick={() => setConfirm({ kind: 'totp', member: m })}>Reset two-factor</Button>
                  )}
                  <Button size="sm" variant="ghost" onClick={() => setConfirm({ kind: 'remove', member: m })}>Remove</Button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
      <TeamRule user={user} />

      {editing && (
        <MemberDialog
          user={user}
          member={editing === 'new' ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={(email, password) => {
            setEditing(null)
            if (password) setHanded({ email, password })
            members.reload()
          }}
        />
      )}
      {resetting && (
        <ResetPasswordDialog member={resetting} onClose={() => setResetting(null)} onDone={(password) => {
          setHanded({ email: resetting.email, password })
          setResetting(null)
          members.reload()
        }} />
      )}
      {confirm?.kind === 'remove' && (
        <Confirm danger title={`Remove ${confirm.member.email}?`} confirm="Remove member"
          body="They are signed out at once, and their API tokens stop working. What they did stays in the audit log."
          onClose={() => setConfirm(null)}
          onConfirm={async () => { await api.removeMember(confirm.member.id); setConfirm(null); members.reload() }} />
      )}
      {confirm?.kind === 'totp' && (
        <Confirm title={`Reset two-factor for ${confirm.member.email}?`} confirm="Reset two-factor"
          body="For someone who lost their authenticator, recovery codes or passkeys: it turns off their authenticator app and removes their passkeys, so their password alone signs them in until they set them up again."
          onClose={() => setConfirm(null)}
          onConfirm={async () => { await api.resetMemberTOTP(confirm.member.id); setConfirm(null); members.reload() }} />
      )}
    </Card>
  )
}

// TeamRule is the switch that makes everyone use two-factor sign-in.
function TeamRule({ user }: { user: User }) {
  const team = useResource(['team'], api.team)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const on = team.data?.require_totp ?? false
  // Single sign-on and passkeys meet the rule as well as an app.
  const covered = user.totp || (user.passkeys ?? 0) > 0 || user.sign_in_method?.startsWith('sso:') || user.sign_in_method === 'passkey'
  const toggle = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setTeam({ require_totp: !on })
      team.reload()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-2 border-t border-line px-5 py-4 text-sm">
      <label className="flex items-start gap-3">
        <Switch checked={on} disabled={busy || !team.data || (!on && !covered)} onChange={toggle}
          className="mt-0.5 size-4" />
        <span>
          <span className="block text-zinc-200">Require two-factor sign-in for everyone</span>
          <span className="block text-xs text-zinc-500">
            {!on && !covered
              ? 'Turn it on or add a passkey for yourself first.'
              : 'Members with neither an authenticator app nor a passkey must set one up before they can do anything else. Signing in with single sign-on counts.'}
          </span>
        </span>
      </label>
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

function MemberDialog({ user, member, onClose, onSaved }: {
  user: User
  member?: User
  onClose: () => void
  onSaved: (email: string, password?: string) => void
}) {
  const projects = useResource(['projects'], api.projects)
  const [email, setEmail] = useState('')
  const [role, setRole] = useState<Role>(member?.role ?? 'developer')
  const [all, setAll] = useState(member?.all_projects ?? true)
  const [chosen, setChosen] = useState<string[]>(member?.projects ?? [])
  const [password] = useState(temporaryPassword)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const sso = useResource(member ? ['sso', 'none'] : ['sso'], () => (member ? Promise.resolve(null) : api.sso()))
  const [ssoOnly, setSSOOnly] = useState(false)
  const offered = roles.filter((r) => r.role !== 'admin' || user.role === 'owner')
  const limited = !all && role !== 'admin'

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const access = { role, all_projects: !limited, projects: limited ? chosen : [] }
      if (member) {
        // The projects go together: the list means nothing without the choice.
        const { role: newRole, ...to } = changed({ role: member.role, all_projects: member.all_projects ?? true, projects: member.projects ?? [] }, access)
        await api.updateMember(member.id, { ...(newRole && { role }), ...(Object.keys(to).length && { all_projects: !limited, projects: access.projects }) })
        onSaved(member.email)
      } else {
        const m = await api.addMember({ email, password: ssoOnly ? '' : password, ...access })
        onSaved(m.email, ssoOnly ? undefined : password)
      }
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal title={member ? `Edit ${member.email}` : 'Add member'} onClose={onClose}>
      <form onSubmit={save} className="space-y-4">
        {!member && (
          <Field label="Email">
            <Input type="email" required value={email} onChange={(e) => setEmail(e.target.value)} placeholder="alex@example.com" autoComplete="off" />
          </Field>
        )}
        <fieldset className="space-y-1.5">
          <legend className="mb-1.5 text-xs font-medium text-zinc-400">Role</legend>
          {offered.map((r) => (
            <label key={r.role} className={`flex cursor-pointer gap-3 rounded-lg border px-3 py-2 text-sm ${role === r.role ? 'border-accent bg-accent/5' : 'border-line hover:border-line-strong'}`}>
              <input type="radio" name="role" checked={role === r.role} onChange={() => setRole(r.role)} className="mt-0.5" />
              <span><span className="block text-zinc-100">{roleTitle(r.role)}</span><span className="block text-xs text-zinc-500">{r.text}</span></span>
            </label>
          ))}
          {user.role !== 'owner' && <p className="text-xs text-zinc-500">Only the owner adds Admins.</p>}
        </fieldset>
        {role !== 'admin' && (
          <fieldset className="space-y-2">
            <legend className="mb-1.5 text-xs font-medium text-zinc-400">Projects</legend>
            <label className="flex items-center gap-2 text-sm">
              <input type="radio" name="access" checked={all} onChange={() => setAll(true)} /> Every project, including new ones
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input type="radio" name="access" checked={!all} onChange={() => setAll(false)} /> Only these:
            </label>
            {!all && (
              <div className="ml-6 max-h-44 space-y-1 overflow-y-auto rounded-lg border border-line p-2">
                {projects.error && <ErrorNote>{projects.error}</ErrorNote>}
                {projects.data?.map((p) => (
                  <label key={p.id} className="flex items-center gap-2 text-sm">
                    <input type="checkbox" checked={chosen.includes(p.name)}
                      onChange={(e) => setChosen(e.target.checked ? [...chosen, p.name] : chosen.filter((n) => n !== p.name))} />
                    {p.name}
                  </label>
                ))}
              </div>
            )}
          </fieldset>
        )}
        {!member && (sso.data?.providers.length ?? 0) > 0 && (
          <label className="flex items-start gap-3 text-sm">
            <Switch checked={ssoOnly} onChange={(e) => setSSOOnly(e.target.checked)} className="mt-0.5" />
            <span>
              <span className="block text-zinc-200">No password</span>
              <span className="block text-xs text-zinc-500">They sign in with single sign-on, with an account that has this email.</span>
            </span>
          </label>
        )}
        {!member && !ssoOnly && (
          <p className="text-xs text-zinc-500">
            You get a temporary password to give them. They must choose their own when they first sign in.
          </p>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button type="button" variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" busy={busy} disabled={limited && chosen.length === 0}>{member ? 'Save' : 'Add member'}</Button>
        </div>
      </form>
    </Modal>
  )
}

function ResetPasswordDialog({ member, onClose, onDone }: { member: User; onClose: () => void; onDone: (password: string) => void }) {
  const [password] = useState(temporaryPassword)
  return (
    <Confirm title={`Reset ${member.email}'s password?`} confirm="Reset password"
      body="They are signed out everywhere and their API tokens stop working. You get a temporary password to give them, which they must change when they sign in."
      onClose={onClose}
      onConfirm={async () => { await api.resetMemberPassword(member.id, password); onDone(password) }} />
  )
}

// ChangePasswordForm sets the member's own password.
export function ChangePasswordForm({ onChanged, submit = 'Change password', current: currentLabel = 'Current password' }: {
  onChanged: (u: User) => void
  submit?: string
  current?: string
}) {
  const [current, setCurrent] = useState('')
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (password !== again) {
      setError('The new passwords do not match.')
      return
    }
    setBusy(true)
    try {
      const r = await api.changePassword(current, password)
      setCurrent('')
      setPassword('')
      setAgain('')
      onChanged(r.user)
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={save} className="space-y-3">
      <Field label={currentLabel}>
        <Input type="password" required value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" />
      </Field>
      <Field label="New password" hint="At least 12 characters.">
        <Input type="password" required minLength={12} value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />
      </Field>
      <Field label="New password again">
        <Input type="password" required minLength={12} value={again} onChange={(e) => setAgain(e.target.value)} autoComplete="new-password" />
      </Field>
      {error && <ErrorNote>{error}</ErrorNote>}
      <Button type="submit" variant="primary" busy={busy}>{submit}</Button>
    </form>
  )
}

function GateScreen({ title, children, onSignOut }: { title: string; children: ReactNode; onSignOut: () => void }) {
  return (
    <main className="flex min-h-screen items-center justify-center bg-canvas p-6 text-zinc-100">
      <div className="w-full max-w-sm space-y-5">
        <div className="flex items-center gap-2.5 font-semibold"><Mark /> DokForge</div>
        <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
        {children}
        <button type="button" onClick={onSignOut} className="text-sm text-zinc-500 hover:text-zinc-300">Sign out</button>
      </div>
    </main>
  )
}

// PasswordGate is all a member with a temporary password sees, until they
// choose their own.
export function PasswordGate({ user, onDone, onSignOut }: { user: User; onDone: () => void; onSignOut: () => void }) {
  return (
    <GateScreen title="Choose your password" onSignOut={onSignOut}>
      <p className="text-sm text-zinc-400">
        Welcome, {user.email}. An Admin gave you a temporary password; choose your own to go on. You are a{' '}
        {roleTitle(user.role)}{can(user, 'admin') ? '' : user.all_projects === false ? ` in ${user.projects?.join(', ')}` : ''}.
      </p>
      <ChangePasswordForm onChanged={onDone} submit="Save and continue" current="Temporary password" />
    </GateScreen>
  )
}

// TwoFactorGate is all a member sees when the team requires two-factor
// sign-in and they have not set it up.
export function TwoFactorGate({ onDone, onSignOut }: { onDone: () => void; onSignOut: () => void }) {
  const [setup, setSetup] = useState(false)
  const [enabled, setEnabled] = useState(false)
  return (
    <GateScreen title="Set up two-factor sign-in" onSignOut={onSignOut}>
      <p className="text-sm text-zinc-400">
        This team requires a second step after your password: a code from an authenticator app, such as 1Password, Google
        Authenticator or Authy, or a passkey. Set one up to go on.
      </p>
      <div className="flex flex-wrap gap-2">
        <Button variant="primary" onClick={() => setSetup(true)}><Icon name="lock" /> Set up an app</Button>
        <AddPasskey onAdded={onDone} onSignOut={onSignOut} />
      </div>
      {/* Go on only once the recovery codes have been seen. */}
      {setup && <SetupDialog onClose={() => (enabled ? onDone() : setSetup(false))} onEnabled={() => setEnabled(true)} />}
    </GateScreen>
  )
}
