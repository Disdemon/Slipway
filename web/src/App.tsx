import { Suspense, useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { AwayBanner, Broken, Leaving, NoAnswer } from './Away'
import { api, can, roleTitle, setUnauthorizedHandler, type SignInOptions, type User } from './api'
import { useCluster } from './cluster'
import { LiveProvider, queries, useLive, useResource } from './live'
import { loadPalette, SearchBox } from './SearchBox'
import { Shortcuts } from './Shortcuts'
import { dropDrafts, forgetTyped } from './drafts'
import { leave, Link, navigate, useRoute } from './router'
import { InboxButton, InboxPanel, useInbox } from './Inbox'
import { MeContext } from './me'
import { Alerts, AppPage, ApprovalsPage, AuditPage, ConnectPage, DuplicateHost, EverythingPage, Home, Login, Marketplace, MoveInPage, PasswordGate, ProjectPage, ServerPage, Servers, Settings, Setup, TwoFactorGate, UptimePage, fetchPages } from './pages'
import { TwoFactorBanner } from './TwoFactorBanner'
import { BrandMark, keepBrand, useName } from './brand'
import { loadPrefs, usePrefs } from './prefs'
import { SidebarProjects } from './SidebarProjects'
import { PhoneBar } from './PhoneBar'
import { badge, follow, forget, keep } from './device'
import { TabTitle } from './TabTitle'
import { setTheme, type ThemeChoice } from './theme'
import { Icon, Loading, Menu, MenuItem, StatusDot, Toaster, MenuChoice, type IconName } from './ui'

type Session =
  | { kind: 'loading' }
  | { kind: 'away' }
  | { kind: 'signedOut'; setup: boolean; options?: SignInOptions }
  | { kind: 'signedIn'; user: User; totpSetup?: boolean }

export function App() {
  return <Broken><Suspense fallback={<main className="min-h-screen bg-canvas" />}><Gate /><Leaving /></Suspense></Broken>
}

// Gate shows the dashboard to who is signed in, and asks the others to.
function Gate() {
  const route = useRoute()
  const [session, setSession] = useState<Session>({ kind: 'loading' })
  // Who was signed in last. What was fetched for them is dropped when they
  // sign out, and for somebody else the dashboard starts over.
  const who = useRef<string>(undefined)
  // check looks who is signed in, and says whether slipd answered. While it
  // does not, the page that is there stays.
  const check = useCallback(() =>
    api
      .session()
      .then((s) => {
        if (s.user && who.current && s.user.id !== who.current) {
          dropDrafts()
          window.location.reload()
          return true
        }
        keepBrand(s.brand)
        if (s.user) who.current = s.user.id
        else {
          queries.clear()
          forgetTyped()
        }
        setSession(s.user
          ? { kind: 'signedIn', user: s.user, totpSetup: s.totp_setup_required }
          : { kind: 'signedOut', setup: s.setup_needed, options: s.sign_in })
        return true
      })
      .catch(() => {
        setSession((s) => (s.kind === 'loading' ? { kind: 'away' } : s))
        return false
      }), [])
  useEffect(() => {
    void check()
    setUnauthorizedHandler(check)
  }, [check])

  switch (session.kind) {
    case 'loading':
      return <main className="min-h-screen bg-canvas" />
    case 'away':
      return <NoAnswer check={check} />
    case 'signedOut': {
      // Signing in may lead to a password change or two-factor setup first.
      const signedIn = () => check()
      return session.setup ? <Setup onSignedIn={signedIn} /> : <Login onSignedIn={signedIn} options={session.options} />
    }
    case 'signedIn': {
      const signOut = () => leave('', async () => {
        await forget()
        await api.logout().catch(() => {})
        navigate('/')
        void check()
      })
      if (session.user.must_change_password) return <PasswordGate user={session.user} onDone={check} onSignOut={signOut} />
      if (session.totpSetup) return <TwoFactorGate onDone={check} onSignOut={signOut} />
      if (route.page === 'connect') return <ConnectPage user={session.user} onSignOut={async () => { await forget(); await api.logout().catch(() => {}); check() }} />
      return (
        <MeContext.Provider value={session.user}>
          <LiveProvider check={check}>
            <Shell user={session.user} onUser={(user) => setSession({ kind: 'signedIn', user })} onSignOut={signOut} />
          </LiveProvider>
        </MeContext.Provider>
      )
    }
  }
}

function Shell({ user, onUser, onSignOut }: { user: User; onUser: (u: User) => void; onSignOut: () => void }) {
  const route = useRoute()
  const [menu, setMenu] = useState(false)
  const where = route.page === 'project' ? `${route.project}/${route.env}/${route.service ?? ''}` : route.page
  useEffect(() => setMenu(false), [where])
  useEffect(() => fetchPages(loadPalette), [])
  useEffect(() => void loadPrefs(), [])
  const inbox = useInbox()
  const [inboxOpen, setInboxOpen] = useState(false)
  useEffect(follow, [])
  useEffect(() => void keep(user).catch(() => {}), [user.id]) // eslint-disable-line react-hooks/exhaustive-deps
  const known = !!inbox.items
  useEffect(() => { if (known) badge(inbox.unread) }, [known, inbox.unread])
  useEffect(() => {
    const toggle = () => { setMenu(false); setInboxOpen((o) => !o) }
    window.addEventListener('slipway:inbox', toggle)
    return () => window.removeEventListener('slipway:inbox', toggle)
  }, [])

  let page: ReactNode
  switch (route.page) {
    case 'projects':
      page = <Home />
      break
    case 'everything':
      page = <EverythingPage tab={route.tab} />
      break
    case 'servers':
      page = <Servers />
      break
    case 'server':
      page = <ServerPage key={route.id} id={route.id} />
      break
    case 'marketplace':
      page = <Marketplace />
      break
    case 'move-in':
      page = <MoveInPage />
      break
    case 'app':
      page = <AppPage key={`${route.catalogue}/${route.name}`} name={route.name} catalogue={route.catalogue} />
      break
    case 'settings':
      page = <Settings user={user} onUser={onUser} onSignOut={onSignOut} />
      break
    case 'audit':
      page = can(user, 'admin') ? <AuditPage /> : <div className="p-10 text-zinc-400">Only Admins can read the audit log.</div>
      break
    case 'alerts':
      page = <Alerts />
      break
    case 'uptime':
      page = <UptimePage />
      break
    case 'approvals':
      page = <ApprovalsPage />
      break
    case 'project':
      page = <ProjectPage key={`${route.project}/${route.env}`} route={route} />
      break
    default:
      page = (
        <div className="p-10 text-zinc-400">
          <h1 className="mb-1 text-lg font-semibold text-zinc-100">There is no such page</h1>
          The address may be old, or have a mistake in it. <Link to="/" className="text-zinc-100 underline">See your projects</Link>.
        </div>
      )
  }
  return (
    <div className="flex h-dvh overflow-hidden bg-canvas pl-[env(safe-area-inset-left)] pr-[env(safe-area-inset-right)] pt-[env(safe-area-inset-top)] text-zinc-100">
      <TabTitle route={route} unread={inbox.unread} />
      <button type="button" onClick={() => document.getElementById('content')?.focus()}
        className="fixed left-3 top-3 z-50 h-9 -translate-y-16 rounded-lg bg-accent px-3.5 text-sm font-medium text-accent-ink focus:translate-y-0 focus:shadow-xl focus:shadow-black/40 focus:outline-2 focus:outline-offset-2 focus:outline-accent">Skip to the page</button>
      <Sidebar user={user} onSignOut={onSignOut} open={menu} inbox={<InboxButton unread={inbox.unread} open={inboxOpen} className="ml-auto max-md:hidden" />} />
      {inboxOpen && <InboxPanel box={inbox} onClose={() => setInboxOpen(false)} />}
      {menu && <div className="fixed inset-0 z-30 bg-black/60 md:hidden" onClick={() => setMenu(false)} />}
      <div className="flex min-w-0 flex-1 flex-col">
        <AwayBanner />
        {route.page !== 'settings' && <TwoFactorBanner user={user} />}
        <main id="content" tabIndex={-1} className="min-h-0 flex-1 overflow-y-auto outline-none"><Suspense fallback={<div className="p-6 sm:p-10"><Loading rows={5} /></div>}><Broken at={where}>{page}</Broken></Suspense></main>
        <PhoneBar unread={inbox.unread} inbox={inboxOpen} menu={menu} onMenu={() => setMenu(true)} />
      </div>
      <SearchBox onSignOut={onSignOut} />
      <Suspense><DuplicateHost /></Suspense>
      <Shortcuts />
      <Toaster />
    </div>
  )
}

function Sidebar({ user, onSignOut, open, inbox }: { user: User; onSignOut: () => void; open: boolean; inbox: ReactNode }) {
  const name = useName()
  const route = useRoute()
  const { connected } = useLive()
  const { data } = useCluster()
  const projects = data?.projects ?? []
  const current = route.page === 'project' ? route.project : ''
  const firing = useResource(['alerts', true], () => api.alerts(true)).data ?? []
  const uptimeDown = (useResource(['uptime-checks'], api.uptimeChecks).data ?? []).filter((c) => c.enabled && c.status === 'down').length
  const waiting = useResource(['plans', '', { status: ['proposed'], limit: 100 }], () => api.plans(undefined, { status: ['proposed'], limit: 100 })).data?.length ?? 0
  const update = useResource(['upgrade'], api.upgrade).data

  const item = (to: string, icon: IconName, text: string, active: boolean, extra?: ReactNode) => (
    <Link to={to} className={`group flex h-8 items-center gap-2.5 rounded-lg px-2.5 text-sm transition-colors max-md:h-10 ${active ? 'bg-raised text-zinc-100' : 'text-zinc-400 hover:bg-raised/60 hover:text-zinc-100'}`}>
      <Icon name={icon} className={`size-4 ${active ? 'text-accent-strong' : 'text-zinc-500 group-hover:text-zinc-300'}`} />
      <span className="truncate">{text}</span>
      {extra && <span className="ml-auto">{extra}</span>}
    </Link>
  )

  return (
    <aside className={`fixed inset-y-0 left-0 z-40 flex w-60 shrink-0 flex-col border-r border-line bg-panel transition-[transform,visibility] max-md:w-72 max-md:pt-[env(safe-area-inset-top)] md:static md:translate-x-0 ${open ? 'translate-x-0' : '-translate-x-full max-md:invisible'}`}>
      <div className="flex h-14 items-center gap-2.5 pl-4 pr-3">
        <Link to="/" className="flex min-w-0 items-center gap-2.5 font-semibold tracking-tight"><BrandMark /> <span className="truncate">{name}</span></Link>
        {inbox}
      </div>
      <div className="px-3">
        <button type="button" onClick={() => window.dispatchEvent(new Event('slipway:palette'))}
          className="flex h-8 w-full items-center gap-2 rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-500 hover:border-line-strong hover:text-zinc-300">
          <Icon name="search" className="size-3.5" /> Search or ask
          <kbd className="ml-auto max-md:hidden rounded border border-line px-1 font-sans text-2xs text-zinc-500">{navigator.platform.startsWith('Mac') ? '⌘' : 'Ctrl'} K</kbd>
        </button>
      </div>

      <nav className="mt-4 min-h-0 flex-1 space-y-0.5 overflow-y-auto px-3">
        {item('/', 'home', 'Home', route.page === 'projects')}
        {data && <SidebarProjects projects={projects} services={data.services} nodes={data.nodes} current={current} />}
        {item('/everything', 'list', 'Everything', route.page === 'everything')}
        {item('/marketplace', 'tidy', 'Marketplace', route.page === 'marketplace' || route.page === 'app')}
        {item('/servers', 'server', 'Servers', route.page === 'servers' || route.page === 'server',
          data && <span className="text-xs tabular-nums text-zinc-500">{data.nodes.filter((n) => n.connected).length}/{data.nodes.length}</span>)}
        {item('/uptime', 'pulse', 'Uptime', route.page === 'uptime',
          uptimeDown > 0 && <span className="rounded-full bg-rose-500/15 px-1.5 text-xs tabular-nums text-rose-300" aria-label={`${uptimeDown} down`}>{uptimeDown}</span>)}
        {item('/alerts', 'bell', 'Alerts', route.page === 'alerts',
          firing.length > 0 && <span className="rounded-full bg-rose-500/15 px-1.5 text-xs tabular-nums text-rose-300" aria-label={`${firing.length} firing`}>{firing.length}</span>)}
        {item('/approvals', 'sparkle', 'Approvals', route.page === 'approvals',
          waiting > 0 && <span className="rounded-full bg-amber-500/15 px-1.5 text-xs tabular-nums text-amber-300" aria-label={`${waiting} waiting for approval`}>{waiting}</span>)}
        {item('/settings', 'settings', 'Settings', route.page === 'settings' || route.page === 'audit',
          can(user, 'admin') && update?.available && <span className="rounded-full bg-accent/15 px-1.5 text-xs text-accent-strong" title={`${update.latest?.version} is available`}>Update</span>)}
      </nav>

      <div className="border-t border-line p-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]">
        <Menu up className="w-[var(--anchor-width)]" button={(open) => (
          <button type="button" aria-expanded={open} className={`flex w-full items-center gap-2.5 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-raised ${open ? 'bg-raised' : ''}`}>
            <span className="grid size-7 shrink-0 place-items-center rounded-full bg-raised text-xs font-semibold uppercase text-zinc-200 ring-1 ring-line-strong" aria-hidden>{user.email[0]}</span>
            <span className="sr-only">Account</span>
            <span className="min-w-0 flex-1 truncate text-xs text-zinc-300">{user.email}</span>
            {!connected && <span title="Reconnecting to slipd…"><StatusDot tone="warn" /></span>}
            <Icon name="dots" className="text-zinc-500" />
          </button>
        )}>
              <div className="flex items-center gap-1.5 px-2.5 pb-2 pt-1.5 text-xs text-zinc-500">
                {roleTitle(user.role)} · {connected ? 'live updates on' : 'reconnecting…'}
              </div>
              <ThemeSwitch />
              <MenuItem onClick={() => { navigate('/settings#appearance') }}><Icon name="sun" className="text-zinc-500" />Themes and text size</MenuItem>
              <MenuItem onClick={() => { navigate('/settings#devices') }}><Icon name="phone" className="text-zinc-500" />Your devices</MenuItem>
              <MenuItem onClick={() => { navigate('/settings#account') }}><Icon name="user" className="text-zinc-500" />Your account</MenuItem>
              <MenuItem hint={<kbd className="font-sans">?</kbd>} onClick={() => { window.dispatchEvent(new Event('slipway:shortcuts')) }}><Icon name="keyboard" className="text-zinc-500" />Keyboard shortcuts</MenuItem>
              <MenuItem onClick={onSignOut}><Icon name="logout" className="text-zinc-500" />Sign out</MenuItem>
        </Menu>
      </div>
    </aside>
  )
}

// ThemeSwitch picks the system's theme, light or dark. The rest is in
// Settings, under Appearance.
function ThemeSwitch() {
  const choice = usePrefs().mode ?? 'system'
  const options: [ThemeChoice, IconName, string][] = [['system', 'monitor', 'System'], ['light', 'sun', 'Light'], ['dark', 'moon', 'Dark']]
  return (
    <MenuChoice label="Theme" value={choice} onChange={setTheme}
      options={options.map(([value, icon, label]) => ({ value, title: `${label} theme`, label: <><Icon name={icon} className="size-3.5" />{label}</> }))} />
  )
}
