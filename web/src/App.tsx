import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { api, setUnauthorizedHandler, type User } from './api'
import { LiveProvider, useLive } from './live'
import { Palette } from './Palette'
import { Link, navigate, useRoute } from './router'
import { Overview } from './pages/Overview'
import { Servers } from './pages/Servers'
import { ServicePage } from './pages/ServicePage'
import { Settings } from './pages/Settings'
import { Login, Mark, Setup } from './pages/SignIn'
import { ErrorNote } from './ui'

type Session = { kind: 'loading' } | { kind: 'error'; message: string } | { kind: 'signedOut'; setup: boolean } | { kind: 'signedIn'; user: User }

export function App() {
  const [session, setSession] = useState<Session>({ kind: 'loading' })
  const check = useCallback(() => {
    api
      .session()
      .then((s) => setSession(s.user ? { kind: 'signedIn', user: s.user } : { kind: 'signedOut', setup: s.setup_needed }))
      .catch((e: unknown) => setSession({ kind: 'error', message: e instanceof Error ? e.message : String(e) }))
  }, [])
  useEffect(() => {
    check()
    setUnauthorizedHandler(check)
  }, [check])

  switch (session.kind) {
    case 'loading':
      return <main className="min-h-screen bg-zinc-950" />
    case 'error':
      return (
        <main className="flex min-h-screen items-center justify-center bg-zinc-950 p-6">
          <div className="max-w-md"><ErrorNote>Cannot reach slipd: {session.message}</ErrorNote></div>
        </main>
      )
    case 'signedOut': {
      const signedIn = (user: User) => setSession({ kind: 'signedIn', user })
      return session.setup ? <Setup onSignedIn={signedIn} /> : <Login onSignedIn={signedIn} />
    }
    case 'signedIn':
      return (
        <LiveProvider>
          <Shell
            user={session.user}
            onSignOut={async () => {
              await api.logout().catch(() => {})
              navigate('/')
              setSession({ kind: 'signedOut', setup: false })
            }}
          />
        </LiveProvider>
      )
  }
}

function Shell({ user, onSignOut }: { user: User; onSignOut: () => void }) {
  const route = useRoute()
  const { connected } = useLive()
  let page: ReactNode
  switch (route.page) {
    case 'overview':
      page = <Overview />
      break
    case 'servers':
      page = <Servers />
      break
    case 'settings':
      page = <Settings user={user} />
      break
    case 'service':
      page = <ServicePage key={`${route.project}/${route.env}/${route.name}`} project={route.project} env={route.env} name={route.name} />
      break
    default:
      page = <p className="text-zinc-400">There is no such page. <Link to="/" className="underline">Go to the overview</Link>.</p>
  }
  const nav = (to: string, label: string, active: boolean) => (
    <Link to={to} className={`rounded-md px-2.5 py-1 text-sm ${active ? 'bg-zinc-800 text-zinc-100' : 'text-zinc-400 hover:text-zinc-100'}`}>{label}</Link>
  )
  return (
    <div className="min-h-screen bg-zinc-950 text-zinc-100">
      <header className="sticky top-0 z-10 border-b border-zinc-800 bg-zinc-950/90 backdrop-blur">
        <div className="mx-auto flex max-w-6xl items-center gap-4 px-6 py-3">
          <Link to="/" className="flex items-center gap-2 font-semibold"><Mark /> Slipway</Link>
          <nav className="flex gap-1">
            {nav('/', 'Overview', route.page === 'overview' || route.page === 'service')}
            {nav('/servers', 'Servers', route.page === 'servers')}
            {nav('/settings', 'Settings', route.page === 'settings')}
          </nav>
          <div className="ml-auto flex items-center gap-3">
            <button type="button" onClick={() => window.dispatchEvent(new Event('slipway:palette'))}
              className="hidden items-center gap-6 rounded-lg border border-zinc-800 px-3 py-1 text-sm text-zinc-500 hover:border-zinc-600 sm:flex">
              Search <kbd className="font-sans text-xs">{navigator.platform.startsWith('Mac') ? '⌘' : 'Ctrl'} K</kbd>
            </button>
            <span className="flex items-center gap-1.5 text-xs text-zinc-500" title={connected ? 'Live updates on' : 'Reconnecting to slipd…'}>
              <span className={`size-1.5 rounded-full ${connected ? 'bg-emerald-400' : 'bg-amber-400 animate-pulse'}`} />
              {connected ? 'live' : 'reconnecting'}
            </span>
            <button type="button" onClick={onSignOut} className="text-xs text-zinc-500 hover:text-zinc-100" title={`Signed in as ${user.email}`}>Sign out</button>
          </div>
        </div>
      </header>
      <main className="mx-auto max-w-6xl px-6 py-8">{page}</main>
      <Palette onSignOut={onSignOut} />
    </div>
  )
}
