import { Fragment, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, can, roleTitle, type Token, type User } from '../api'
import { fullDay } from '../clock'
import { useCluster } from '../cluster'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, Card, Code, Confirm, CopyButton, Empty, ErrorNote, Icon, Page, Time, type IconName } from '../ui'
import { BackupStorageCard } from './Database'
import { ControlPlaneBackupCard } from './ControlPlaneBackup'
import { AICard } from './Diagnosis'
import { AIPoliciesCard } from './Plans'
import { AuditCard } from './Audit'
import { UpgradeCard } from './Upgrade'
import { DevicesCards } from './Devices'
import { EmailCard } from './Alerts'
import { RulesCard } from './AlertRules'
import { ScanningCards } from './Holes'
import { LogDrainsCard, LogsCard } from './LogSettings'
import { GitHubCard } from './GitHub'
import { GitHostsCard } from './GitHosts'
import { RegistriesCard } from './Registries'
import { AIToolsCards } from './AITools'
import { AppearanceCards } from './Appearance'
import { CataloguesCard } from './Catalogues'
import { TwoFactorCard } from './TwoFactor'
import { ChangePasswordForm, MembersCard } from './Members'
import { CertificatesCard, CloudCard, DNSCard } from './Provisioning'
import { PasskeysCard, SSOCard } from './SignInMethods'
import { AddressCard } from './Address'

type Section = 'account' | 'appearance' | 'devices' | 'tools' | 'tokens' | 'team' | 'git' | 'registries' | 'servers' | 'scanning' | 'templates' | 'backups' | 'notifications' | 'address' | 'logs' | 'ai' | 'updates'

// group starts a part of the list.
const sections: { id: Section; label: string; icon: IconName; about: string; admin?: boolean; group?: string }[] = [
  { id: 'account', group: 'You', label: 'Account', icon: 'lock', about: 'Your password and how you sign in.' },
  { id: 'appearance', label: 'Appearance', icon: 'sun', about: 'How the dashboard looks to you, in every browser you sign in with.' },
  { id: 'devices', label: 'Your devices', icon: 'phone', about: 'Install DokForge like an app, and get notified when something needs you.' },
  { id: 'tools', label: 'AI tools', icon: 'terminal', about: 'Let Claude, Cursor and other AI tools work with your apps, as you.' },
  { id: 'tokens', label: 'API tokens', icon: 'key', about: 'Keys for scripts and CI.' },
  { id: 'git', group: 'Connections', label: 'Git', icon: 'git', about: 'Where your code lives, so pushes deploy.', admin: true },
  { id: 'registries', label: 'Registries', icon: 'box', about: 'Sign-ins for the places that hold your private images.', admin: true },
  { id: 'servers', label: 'Cloud and DNS', icon: 'globe', about: 'Accounts DokForge may make servers, DNS records and certificates with.', admin: true },
  { id: 'templates', label: 'Templates', icon: 'layers', about: 'Where ready-made apps come from.', admin: true },
  { id: 'team', group: 'Team and safety', label: 'Team', icon: 'user', about: 'Who can sign in here, and what they may do.', admin: true },
  { id: 'scanning', label: 'Image scanning', icon: 'shield', about: 'Known security holes in what your apps are made of.', admin: true },
  { id: 'backups', label: 'Backups', icon: 'disk', about: 'Where backups go, and a copy of DokForge itself.', admin: true },
  { id: 'notifications', label: 'Alerts and email', icon: 'bell', about: 'What DokForge warns about, and the server it sends email with.', admin: true },
  { id: 'address', group: 'DokForge', label: 'Address', icon: 'home', about: 'The domain this dashboard opens at.', admin: true },
  { id: 'logs', label: 'Logs and audit', icon: 'terminal', about: 'How long logs are kept, and who did what.', admin: true },
  { id: 'ai', label: 'AI', icon: 'sparkle', about: 'Diagnosis, and what it may change without asking.', admin: true },
  { id: 'updates', label: 'Updates', icon: 'refresh', about: 'The version of DokForge that runs.', admin: true },
]

// Addresses from before Settings had sections.
const older: Record<string, Section> = { 'two-factor': 'account', members: 'team', email: 'notifications', audit: 'logs' }

function useSection(admin: boolean): Section {
  const read = () => window.location.hash.slice(1)
  const [hash, setHash] = useState(read)
  useEffect(() => {
    const on = () => setHash(read())
    window.addEventListener('popstate', on)
    window.addEventListener('hashchange', on)
    return () => {
      window.removeEventListener('popstate', on)
      window.removeEventListener('hashchange', on)
    }
  }, [])
  // GitHub sends the browser back to /settings/github.
  const asked = window.location.pathname === '/settings/github' ? 'git' : older[hash] ?? hash
  return sections.find((s) => s.id === asked && (admin || !s.admin))?.id ?? 'account'
}

export function Settings({ user, onUser, onSignOut }: { user: User; onUser: (u: User) => void; onSignOut: () => void }) {
  const tokens = useResource(['tokens'], api.tokens)
  const keys = tokens.data?.filter((t) => !t.app)
  const [name, setName] = useState('')
  const [readOnly, setReadOnly] = useState(false)
  const [project, setProject] = useState('')
  const [days, setDays] = useState(0)
  const projects = useCluster().data?.projects ?? []
  const [created, setCreated] = useState<{ name: string; token: string } | null>(null)
  const [error, setError] = useState('')
  const [creating, setCreating] = useState(false)
  const [revoke, setRevoke] = useState<Token | null>(null)
  const [changing, setChanging] = useState(false)
  const [changed, setChanged] = useState(false)
  const admin = can(user, 'admin')

  const create = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setCreating(true)
    try {
      const t = await api.createToken(name, { read_only: readOnly, projects: project ? [project] : undefined, expires_in_days: days || undefined })
      setCreated({ name: t.name, token: t.token })
      setName('')
      tokens.reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setCreating(false)
  }

  const at = useSection(admin)
  const here = sections.find((x) => x.id === at)!
  // On a phone the list is wider than the screen.
  const nav = useRef<HTMLElement>(null)
  useEffect(() => {
    const list = nav.current, on = list?.querySelector('[aria-current]')
    if (list && on && list.scrollWidth > list.clientWidth) list.scrollLeft += on.getBoundingClientRect().left - list.getBoundingClientRect().left - 16
  }, [at])
  const account = (
      <Card title="Your account">
        <dl className="divide-y divide-line text-sm">
          <div className="grid grid-cols-[8rem_1fr] px-5 py-2.5"><dt className="text-zinc-500">Email</dt><dd>{user.email}</dd></div>
          <div className="grid grid-cols-[8rem_1fr] px-5 py-2.5"><dt className="text-zinc-500">Role</dt><dd>{roleTitle(user.role)}</dd></div>
          {user.all_projects === false && !admin && (
            <div className="grid grid-cols-[8rem_1fr] px-5 py-2.5"><dt className="text-zinc-500">Projects</dt><dd>{user.projects?.join(', ')}</dd></div>
          )}
          <div className="grid grid-cols-[8rem_1fr] px-5 py-2.5">
            <dt className="text-zinc-500">Password</dt>
            <dd className="space-y-3">
              {changing ? (
                <ChangePasswordForm onChanged={(u) => { onUser(u); setChanging(false); setChanged(true) }} />
              ) : (
                <div className="flex flex-wrap items-center gap-3">
                  <Button size="sm" onClick={() => { setChanging(true); setChanged(false) }}>Change password</Button>
                  {changed && <span className="text-xs text-zinc-400">Changed. Your other sessions ended, your API tokens and AI tools lost access, and your devices get no more notifications until you turn them on again.</span>}
                </div>
              )}
            </dd>
          </div>
        </dl>
      </Card>
  )
  const tokenList = (
      <Card title="Your tokens">
        <div className="space-y-3 border-b border-line px-5 py-4">
          <p className="text-sm text-zinc-400">
            For scripts and CI: <Code>DOK_TOKEN=… dok deploy web</Code>. On your own computer, <Code>dok login</Code> makes one for you.
            Give each no more than it needs. <Link to="/settings#tools" className="text-zinc-200 underline">AI tools</Link> sign in without one.
          </p>
          <form onSubmit={create} className="space-y-2">
            <div className="flex gap-2">
              <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} placeholder="Name, such as github-actions"
                aria-label="Token name"
                className="min-w-0 flex-1 rounded-lg border border-line bg-canvas px-3 py-1.5 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none" />
              <Button type="submit" variant="primary" busy={creating}>Create token</Button>
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs text-zinc-400">
              <select value={readOnly ? 'read' : 'write'} onChange={(e) => setReadOnly(e.target.value === 'read')} aria-label="What the token can do"
                className="h-7 rounded-lg border border-line bg-canvas px-2 text-zinc-200 outline-none focus:border-accent">
                <option value="write">Can do what you can</option>
                <option value="read">Read only</option>
              </select>
              <select value={project} onChange={(e) => setProject(e.target.value)} aria-label="Projects the token reaches"
                className="h-7 rounded-lg border border-line bg-canvas px-2 text-zinc-200 outline-none focus:border-accent">
                <option value="">Every project you reach</option>
                {projects.filter((p) => user.all_projects !== false || admin || user.projects?.includes(p.name)).map((p) => <option key={p.id} value={p.name}>Only {p.name}</option>)}
              </select>
              <select value={days} onChange={(e) => setDays(Number(e.target.value))} aria-label="When the token expires"
                className="h-7 rounded-lg border border-line bg-canvas px-2 text-zinc-200 outline-none focus:border-accent">
                <option value={0}>Never expires</option>
                {[7, 30, 90, 365].map((d) => <option key={d} value={d}>Expires in {d} days</option>)}
              </select>
              {project && admin && <span>A token for one project acts as a Developer there.</span>}
            </div>
          </form>
          {error && <ErrorNote>{error}</ErrorNote>}
          {created && (
            <div className="space-y-2 rounded-lg border border-emerald-500/25 bg-emerald-500/10 p-3 text-sm">
              <div>Token <span className="font-medium">{created.name}</span> — copy it now, it is not shown again:</div>
              <div className="flex gap-2">
                <input readOnly value={created.token} onFocus={(e) => e.currentTarget.select()} aria-label="New token"
                  className="min-w-0 flex-1 rounded-md border border-line bg-canvas px-2 py-1 font-mono text-xs" />
                <CopyButton text={created.token} size="md" variant="secondary" />
              </div>
            </div>
          )}
        </div>
        {tokens.error && <div className="p-4"><ErrorNote>{tokens.error}</ErrorNote></div>}
        {keys?.length === 0 ? (
          <Empty>No tokens.</Empty>
        ) : (
          <ul className="divide-y divide-line text-sm">
            {keys?.map((t) => (
              <li key={t.id} className="flex items-center justify-between gap-4 px-5 py-2.5">
                <div className="min-w-0">
                  <div className="truncate text-zinc-100">{t.name}</div>
                  <div className="text-xs text-zinc-500">
                    <span className="font-mono">{t.prefix}…</span> · made <Time iso={t.created_at} /> · used <Time iso={t.last_used_at} />
                    {t.read_only && <> · read only</>}
                    {t.projects?.length ? <> · only {t.projects.join(', ')}</> : null}
                    {t.expires_at && <> · expires {fullDay(t.expires_at)}</>}
                  </div>
                </div>
                <Button variant="ghost" className="text-xs" onClick={() => setRevoke(t)}>Revoke</Button>
              </li>
            ))}
          </ul>
        )}
      </Card>
  )
  const body: Record<Section, ReactNode> = {
    account: <>{account}<TwoFactorCard user={user} onChange={(totp) => onUser({ ...user, totp })} /><PasskeysCard user={user} onUser={onUser} onSignOut={onSignOut} /></>,
    appearance: <AppearanceCards />,
    devices: <DevicesCards user={user} />,
    tools: <AIToolsCards />,
    tokens: tokenList,
    team: <><MembersCard user={user} /><SSOCard user={user} /></>,
    git: <><GitHubCard /><GitHostsCard admin={admin} /></>,
    registries: <RegistriesCard />,
    servers: <><DNSCard /><CloudCard /><CertificatesCard /></>,
    scanning: <ScanningCards />,
    templates: <CataloguesCard />,
    backups: <><BackupStorageCard /><ControlPlaneBackupCard /></>,
    notifications: <><RulesCard title="Alerts" /><EmailCard /></>,
    address: <AddressCard />,
    logs: <><LogsCard /><LogDrainsCard /><AuditCard /></>,
    ai: <><AICard /><AIPoliciesCard /></>,
    updates: <UpgradeCard />,
  }

  return (
    <Page title="Settings">
      <div className="gap-10 lg:flex">
        <nav ref={nav} aria-label="Settings" className="scroll-fade-x -mx-4 mb-6 flex gap-1 overflow-x-auto border-b border-line px-4 pb-3 [scrollbar-width:none] sm:-mx-8 sm:px-8 lg:animate-none lg:[mask-image:none] lg:sticky lg:top-8 lg:mx-0 lg:mb-0 lg:w-48 lg:shrink-0 3xl:w-56 lg:flex-col lg:self-start lg:border-0 lg:p-0">
          {sections.filter((x) => admin || !x.admin).map((x, i) => (
            <Fragment key={x.id}>
            {x.group && <h3 className={`px-2.5 pb-1 text-xs font-medium text-zinc-500 max-lg:hidden ${i ? 'pt-4' : ''}`}>{x.group}</h3>}
            <Link to={`/settings#${x.id}`} keepScroll current={x.id === at}
              className={`flex h-9 shrink-0 items-center gap-2.5 rounded-lg px-2.5 text-sm transition-colors ${x.id === at ? 'bg-raised font-medium text-zinc-100' : 'text-zinc-400 hover:bg-raised/60 hover:text-zinc-100'}`}>
              <Icon name={x.icon} className={`size-4 ${x.id === at ? 'text-accent-strong' : 'text-zinc-500'}`} />{x.label}
            </Link>
            </Fragment>
          ))}
        </nav>
        <div className="min-w-0 flex-1 space-y-6">
          <div>
            <h2 className="text-lg font-semibold tracking-tight">{here.label}</h2>
            <p className="mt-0.5 text-sm text-zinc-400">{here.about}</p>
          </div>
          <div className="grid items-start gap-6 [&>*]:min-w-0 3xl:grid-cols-2 3xl:[&>:only-child]:col-span-2 3xl:[&>:only-child]:max-w-6xl">{body[at]}</div>
        </div>
      </div>
      {revoke && (
        <Confirm
          title={`Revoke ${revoke.name}?`}
          body="Anything using this token stops working at once."
          confirm="Revoke"
          danger
          onConfirm={async () => {
            await api.revokeToken(revoke.id)
            tokens.reload()
          }}
          onClose={() => setRevoke(null)}
        />
      )}
    </Page>
  )
}
