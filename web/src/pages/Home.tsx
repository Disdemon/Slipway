import { lazy, Suspense, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react'
import { api, can, type InboxItem, type Node, type Project, type Service, type TimelineEvent } from '../api'
import { healthOf, inTrouble, plural, runsOn, useCluster } from '../cluster'
import type { Health } from '../diagnose'
import { support, useMine } from '../device'
import { target, title } from '../Inbox'
import { add, idOf, panelsOf, remove, setHome, useHome, usual, type HomePanel } from '../home'
import { useResource } from '../live'
import { needed } from '../needed'
import { useCan, useMe } from '../me'
import { prefs } from '../prefs'
import { inOrder, useProjectPrefs } from '../projects'
import { Link, label, navigate, serverPath, servicePath } from '../router'
import { Button, ErrorNote, Icon, Menu, MenuItem, Modal, Page, Skeleton, StatusDot, Time, localTimes, toast, toastError, type IconName, type Tone } from '../ui'
import { useWanted } from '../wanted'
import { AddPanel, AppPanel, ChartPanel, findService, Gone, nameOf, RangeChoice, SearchPanel } from './HomePanels'
import { GetStarted, NewProject, ProjectCard } from './Projects'
import { PlanCard } from './Plans'
import { canRestart, Restart } from './Restart'
import { eventTitle, look, StatusPill } from './Timeline'
import { number, share } from './Traffic'

// The home page: whether everything is fine, what needs someone, and what
// happened last, over all projects. See docs/adr/0074-home-page.md.

// weight orders them: apps that fail, a server that holds some, then the rest.
type Trouble = { id: string; weight: number; project?: string; tone: Tone; what: string; where: string; detail?: string; to: string; at?: string; app?: Service; plan?: number }

const key = (s: { project?: string; environment?: string; service?: string }) => `${s.project}/${s.environment || 'production'}/${s.service}`

// troubles lists what needs someone, most urgent first: what the inbox has
// open, then what no alert has told of yet.
function troubles(open: InboxItem[], services: { s: Service; h: Health }[], nodes: Node[]): Trouble[] {
  const out: Trouble[] = open.filter((i) => i.kind !== 'update').map((i) => ({
    id: i.id, weight: i.kind === 'approval' ? 1 : 3, project: i.project, tone: i.kind === 'approval' ? 'warn' : 'bad', what: title(i),
    where: i.service && i.project ? label({ project: i.project, environment: i.environment, name: i.service }) : i.subject ?? '',
    detail: localTimes(i.message), to: target(i), at: i.at,
    app: services.find((x) => key({ ...x.s, service: x.s.name }) === key(i))?.s, plan: i.kind === 'approval' ? Number(i.id.split(':')[1]) || undefined : undefined,
  }))
  const told = new Set(open.filter((i) => i.service).map(key))
  const alerted = open.filter((i) => i.rule === 'node_offline').map((i) => i.subject ?? '')
  for (const n of nodes) {
    if (n.connected || alerted.some((s) => s === n.id || s === n.hostname)) continue
    const held = runsOn(n.id, services.map((x) => x.s)).length
    out.push({ id: n.id, weight: held ? 4 : 2, tone: held ? 'bad' : 'warn', what: 'Server not connected', where: n.hostname, to: serverPath(n.id), at: n.last_seen,
      detail: held ? `${plural(held, 'service')} on it may still be running, but cannot be changed until it is back.` : 'No app runs on it.' })
  }
  for (const { s, h } of services) {
    if (h.tone !== 'bad' && h.tone !== 'warn') continue
    // An app on a server that is away is told of with the server.
    if (told.has(key({ ...s, service: s.name })) || (s.node_id && nodes.some((n) => n.id === s.node_id && !n.connected))) continue
    out.push({ id: s.id, weight: h.tone === 'bad' ? 3 : 1, project: s.project, at: s.status?.trouble?.at, tone: h.tone, what: h.label, where: label(s), detail: h.detail, to: servicePath(s.project, s.environment, s.name), app: s })
  }
  return out.sort((a, b) => b.weight - a.weight)
}

const HomeGrid = lazy(() => needed(() => import('./HomeGrid')))

// useWide says that the grid fits; on less, panels stand below each other.
const room = window.matchMedia('(min-width: 1150px)')
const useWide = () => useSyncExternalStore((f) => { room.addEventListener('change', f); return () => room.removeEventListener('change', f) }, () => room.matches)

export function Home() {
  const { data, error } = useCluster()
  const [creating, setCreating] = useState(false)
  useWanted('/', { project: () => setCreating(true) })
  const home = useHome()
  const kept = useProjectPrefs()
  const [editing, setEditing] = useState(false)
  const [adding, setAdding] = useState(false)
  // before is the member's order when they began, started the one they saw.
  const before = useRef<HomePanel[]>(undefined)
  const started = useRef<HomePanel[]>(undefined)
  const wide = useWide()
  // Requests arrive without an event, so they are asked for every minute.
  const [minute, setMinute] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => setMinute((n) => n + 1), 60_000)
    return () => window.clearInterval(t)
  }, [])
  const overview = useResource(['overview'], api.overview, { again: minute })
  const inbox = useResource(['inbox'], api.inbox)
  // Developers who reach every project, and Admins, make new ones.
  const me = useMe()
  const create = !!me && can(me, 'developer') && (can(me, 'admin') || me.all_projects !== false)
  const all = useMemo(() => (data?.services ?? []).map((s) => ({ s, h: healthOf(s, data!.nodes) })), [data])
  const open = useMemo(() => (inbox.data?.items ?? []).filter((i) => i.open), [inbox.data])
  const needs = useMemo(() => troubles(open, all, data?.nodes ?? []), [open, all, data])

  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data || (!inbox.data && !inbox.error) || home.loading) {
    return (
      <Page title={<Skeleton className="h-8 w-64" />}>
        <div role="status" className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
          <span className="sr-only">Loading…</span>
          {[0, 1, 2].map((i) => <Skeleton key={i} className="h-44 rounded-2xl" />)}
        </div>
      </Page>
    )
  }
  const { services, nodes } = data
  const projects = inOrder(data.projects, services, kept)
  const busy = all.filter((x) => x.h.tone === 'busy')
  const traffic = overview.data?.traffic ?? []
  const requests = traffic.reduce((n, t) => n + t.requests, 0)
  const failed = traffic.reduce((n, t) => n + t.failed, 0)
  const events = overview.data?.events ?? []
  const bad = needs.some((n) => n.tone === 'bad')
  const admin = !!me && can(me, 'admin')

  const card = (p: Project) => (
    <ProjectCard key={p.id} project={p} services={services.filter((s) => s.project === p.name)} nodes={nodes} traffic={traffic.find((t) => t.project === p.name)} visits={traffic.length > 0}
      problems={needs.filter((n) => n.project === p.name && n.tone === 'bad').length}
      approval={open.some((i) => i.kind === 'approval' && i.project === p.name)} />
  )
  const panel = {
    attention: () => needs.length > 0 && <Attention list={needs} />,
    servers: () => <ServerList nodes={nodes} services={services} />,
    todo: () => <ToDo admin={admin} nodes={admin ? nodes : []} update={open.find((i) => i.kind === 'update')} />,
    projects: () => (
      <section aria-label="Projects" className="grid gap-4" style={{ gridTemplateColumns: projects.length > 2 ? 'repeat(auto-fit, minmax(min(100%, 19rem), 1fr))' : 'repeat(auto-fill, minmax(min(100%, 26rem), 1fr))' }}>
        {projects.map(card)}
      </section>
    ),
    activity: () => <Activity events={events} several={projects.length > 1} loading={!overview.data && !overview.error} error={overview.error} />,
  }
  // Nothing is arranged before there is something to show.
  const arranged = services.length > 0 ? home.panels : undefined
  const render = (p: HomePanel, height?: number): ReactNode => {
    if (p.kind in panel) return panel[p.kind as keyof typeof panel]()
    const project = p.kind === 'project' && projects.find((x) => x.name === p.project)
    if (project) return card(project)
    const node = nodes.find((n) => n.id === p.node)
    const s = findService(p, services)
    if (p.kind === 'chart' && (node || s)) return <ChartPanel p={p} node={node} height={height} again={minute} />
    if (p.kind === 'search' && (p.service ? s : projects?.some((o) => o.name === p.project))) return <SearchPanel p={p} height={height} />
    if (p.kind === 'app' && s) return <AppPanel s={s} nodes={nodes} again={minute} />
    // In the team's order it is only left out: it is not theirs to change.
    return home.own && <Gone p={p} nodes={nodes} onRemove={() => setHome(remove(arranged!, idOf(p)))} />
  }
  const arrange = () => {
    before.current = prefs().home
    if (!home.own) setHome(started.current = home.team ?? usual())
    setEditing(true)
  }
  const done = () => {
    // Who changed nothing keeps following the team's order, or the usual.
    if (!before.current && JSON.stringify(panelsOf(prefs().home)) === JSON.stringify(panelsOf(started.current))) setHome(undefined)
    setEditing(false)
  }
  const forAll = async (panels: HomePanel[], says: string) => {
    try {
      await api.setTeamHome(panels)
      home.reload()
      toast(says)
    } catch (e) {
      toastError(e)
    }
  }

  return (
    <Page
      title={services.length === 0 && needs.length === 0 ? 'Welcome to DokForge'
        : (
          <span className="flex items-center gap-3">
            <span className={`grid size-7 shrink-0 place-items-center rounded-full ${bad ? 'bg-red-500/15 text-red-400' : needs.length || !inbox.data ? 'bg-amber-500/15 text-amber-300' : 'bg-emerald-500/15 text-emerald-400'}`}>
              <Icon name={needs.length || !inbox.data ? 'alert' : 'check'} className="size-4" />
            </span>
            {needs.length ? `${plural(needs.length, 'thing')} need${needs.length === 1 ? 's' : ''} attention` : inbox.data ? 'All is well' : 'Your alerts could not be read'}
          </span>
        )}
      about={services.length > 0 && (
        <span className="flex flex-wrap items-center gap-x-5 gap-y-1">
          <span>{plural(services.length, 'app')} in {plural(projects.length, 'project')}</span>
          <Link to="/servers" className="hover:text-zinc-100">{plural(nodes.length, 'server')}</Link>
          {requests > 0 && <span>{number(requests)} requests in 24 hours, {share(failed, requests)} failed</span>}
          {busy.length > 0 && <span className="flex items-center gap-2"><StatusDot tone="busy" />{inTrouble(busy, 'deploying')}</span>}
        </span>
      )}
      actions={editing ? (
        <>
          <Menu align="right" button={(on) => <button type="button" aria-label="More" aria-expanded={on} title="More" className="grid size-8 place-items-center rounded-lg border border-line-strong bg-raised text-zinc-300 hover:bg-hover"><Icon name="dots" /></button>}>
            <MenuItem about onClick={() => { setHome(undefined); before.current = undefined; setEditing(false) }}>
              <Icon name="undo" className="text-zinc-500" /><span>Start over<span className="block text-xs text-zinc-500">{home.team ? 'Back to your team’s order' : 'Back to the usual order'}</span></span>
            </MenuItem>
            {admin && <MenuItem about onClick={() => void forAll(arranged ?? [], 'New members start with this order')}>
              <Icon name="user" className="text-zinc-500" /><span>Use it for the team<span className="block text-xs text-zinc-500">For who has not arranged their own</span></span>
            </MenuItem>}
            {admin && home.team && <MenuItem about onClick={() => void forAll([], 'The team has the usual order again')}>
              <Icon name="x" className="text-zinc-500" /><span>Drop the team’s order<span className="block text-xs text-zinc-500">Yours stays as it is</span></span>
            </MenuItem>}
          </Menu>
          <Button onClick={() => setAdding(true)}><Icon name="plus" /> Add</Button>
          <Button variant="ghost" onClick={() => { setHome(before.current); setEditing(false) }}>Cancel</Button>
          <Button variant="accent" onClick={done}><Icon name="check" /> Done</Button>
        </>
      ) : (
        <>
          {services.length > 0 && wide && <Button onClick={arrange}><Icon name="table" /> Arrange</Button>}
          {create && (services.length > 0 || projects.length > 1) && <Button variant="accent" onClick={() => setCreating(true)}><Icon name="plus" /> New project</Button>}
        </>
      )}>
      {editing && <p className="text-sm text-zinc-400">Drag a panel to move it, pull its edges to size it, and take off what you do not need. <span className="text-zinc-500">It is kept on your account.</span></p>}
      {create && services.length === 0 && <GetStarted projects={projects} nodes={nodes} onNewProject={() => setCreating(true)} />}

      {arranged ? (wide ? (
        <Suspense fallback={<Skeleton className="h-96 rounded-2xl" />}>
          <HomeGrid panels={arranged} editing={editing} onChange={setHome} render={render} name={(p) => nameOf(p, nodes)}
            tools={(p) => p.kind === 'chart' && <RangeChoice p={p} onChange={(range) => setHome(arranged.map((o) => (o === p ? { ...o, range } : o)))} />} />
        </Suspense>
      ) : (
        <div className="grid grid-cols-[minmax(0,1fr)] gap-4">
          {[...arranged].sort((x, y) => x.y - y.y || x.x - y.x).map((p) => <div key={idOf(p)} className="empty:hidden">{render(p)}</div>)}
        </div>
      )) : (
        // One column on a phone; on a large monitor what needs someone and the
        // servers stand beside the projects and what happened.
        <div className="grid items-start gap-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] 3xl:grid-cols-[minmax(26rem,1fr)_minmax(0,3fr)]">
          <div className="contents 3xl:grid 3xl:gap-4">
            {needs.length > 0 && <div className="order-1 lg:col-span-2 3xl:col-span-1">{panel.attention()}</div>}
            {services.length > 0 && <div className="order-4 grid min-w-0 gap-4">{panel.servers()}{panel.todo()}</div>}
          </div>
          <div className="contents 3xl:grid 3xl:gap-4">
            {(services.length > 0 || projects.length > 1 || !create) && <div className="order-2 lg:col-span-2 3xl:col-span-1">{panel.projects()}</div>}
            {services.length > 0 && <div className="order-3 min-w-0">{panel.activity()}</div>}
          </div>
        </div>
      )}
      {adding && arranged && <AddPanel on={(x) => arranged.some((p) => idOf(p) === idOf(x))} services={services} nodes={nodes} projects={projects}
        onToggle={(x) => setHome(arranged.some((p) => idOf(p) === idOf(x)) ? remove(arranged, idOf(x)) : add(arranged, x))} onClose={() => setAdding(false)} />}
      {creating && <NewProject onClose={() => setCreating(false)} />}
    </Page>
  )
}

function Panel({ title, more, children }: { title: string; more?: ReactNode; children: ReactNode }) {
  return (
    <section aria-label={title} className="overflow-hidden rounded-2xl border border-line bg-panel">
      <div className="sticky top-0 z-[1] flex h-11 items-center justify-between gap-3 border-b border-line bg-panel px-5">
        <h2 className="text-sm font-semibold">{title}</h2>
        {more}
      </div>
      {children}
    </section>
  )
}

const FIRST = 5

function Attention({ list }: { list: Trouble[] }) {
  const [all, setAll] = useState(false)
  const [restart, setRestart] = useState<Service | null>(null)
  const [plan, setPlan] = useState<{ project: string; id: number } | null>(null)
  const deploy = useCan('developer')
  return (
    <section aria-label="Needs attention" className="overflow-hidden rounded-2xl border border-line bg-panel">
      <ul className="divide-y divide-line">
        {list.slice(0, all ? undefined : FIRST).map((t) => (
          <li key={t.id} className="transition-colors hover:bg-hover/60">
            <Link to={t.to} className="flex items-start gap-3 px-5 py-3.5">
              <span className="flex h-5 items-center"><StatusDot tone={t.tone} /></span>
              <span className="min-w-0 flex-1">
                <span className="flex items-baseline gap-3">
                  <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2 text-sm">
                    <span className="font-medium text-zinc-100">{t.what}</span>
                    <span className="min-w-0 break-words text-zinc-400">{t.where}</span>
                  </span>
                  {t.at && <span className="shrink-0 text-xs text-zinc-500"><Time iso={t.at} /></span>}
                </span>
                {t.detail && <span className="mt-0.5 line-clamp-4 text-xs text-zinc-500">{t.detail}</span>}
              </span>
              <Icon name="chevron" className="mt-1 size-3.5 shrink-0 -rotate-90 text-zinc-600" />
            </Link>
            {t.app && (
              <div className="-mt-1 flex flex-wrap gap-2 pb-3.5 pl-10 pr-5">
                {t.plan && t.project && deploy
                  ? <Button size="sm" variant="accent" onClick={() => setPlan({ project: t.project!, id: t.plan! })}><Icon name="check" className="size-3.5" />Review and approve</Button>
                  : deploy && canRestart(t.app) && <Button size="sm" onClick={() => setRestart(t.app!)}><Icon name="refresh" className="size-3.5" />{t.app.spec.once ? 'Run again' : 'Restart'}</Button>}
                {!t.plan && <Button size="sm" onClick={() => navigate(servicePath(t.app!.project, t.app!.environment, t.app!.name, 'logs'))}><Icon name="list" className="size-3.5" />Logs</Button>}
              </div>
            )}
          </li>
        ))}
      </ul>
      {list.length > FIRST && (
        <button type="button" onClick={() => setAll((v) => !v)} className="w-full border-t border-line px-5 py-2.5 text-xs text-zinc-400 hover:bg-hover/60 hover:text-zinc-100">
          {all ? 'Show fewer' : `Show all ${list.length}`}
        </button>
      )}
      {restart && <Restart s={restart} onClose={() => setRestart(null)} />}
      {plan && <PlanDialog {...plan} onClose={() => setPlan(null)} />}
    </section>
  )
}

// PlanDialog shows a fix step by step before it is approved, and how it went.
function PlanDialog({ project, id, onClose }: { project: string; id: number; onClose: () => void }) {
  const { data, error } = useResource(['plan', project, String(id)], () => api.plan(project, id))
  return (
    <Modal wide title="A fix that needs your approval" onClose={onClose}>
      {error && !data ? <ErrorNote>{error}</ErrorNote> : data ? <PlanCard plan={data} showService /> : <Skeleton className="h-40" />}
    </Modal>
  )
}

function Activity({ events, several, loading, error }: { events: TimelineEvent[]; several: boolean; loading: boolean; error?: string }) {
  return (
    <Panel title="Latest activity">
      {error && events.length === 0 && <div className="p-4"><ErrorNote>{error}</ErrorNote></div>}
      {loading && <div className="space-y-3 p-5">{[0, 1, 2, 3].map((i) => <Skeleton key={i} className="h-7" />)}</div>}
      {!loading && !error && events.length === 0 && <p className="px-5 py-8 text-center text-sm text-zinc-500">Deploys, changes and problems show up here.</p>}
      <ul className="py-1.5 3xl:columns-2 3xl:gap-0">
        {events.map((e, i) => {
          const l = look[e.kind] ?? look.action
          const where = [several && e.project, e.environment !== 'production' && e.environment, e.service].filter(Boolean).join(' / ')
          const row = (
            <>
              <span className={`grid size-7 shrink-0 place-items-center rounded-lg ring-1 ${l.ring}`}><Icon name={l.icon} /></span>
              <span className="min-w-0 flex-1">
                <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-sm">
                  <span className="min-w-0 break-words text-zinc-100">{e.kind === 'alert' ? e.title.split(': ')[0] : eventTitle(e)}</span>
                  <StatusPill e={e} />
                </span>
                <span className="block truncate text-xs text-zinc-500">{where || e.project}{e.kind === 'deploy' && e.number ? ` · #${e.number}` : ''}{e.actor && ` · ${e.actor}`}</span>
              </span>
              <span className="shrink-0 text-xs text-zinc-500"><Time iso={e.at} /></span>
            </>
          )
          const to = e.service ? servicePath(e.project, e.environment, e.service, l.tab) : `/projects/${e.project}/${e.environment || 'production'}/activity`
          return <li key={i} className="break-inside-avoid"><Link to={to} className="flex items-center gap-3 px-5 py-2 hover:bg-hover/60">{row}</Link></li>
        })}
      </ul>
    </Panel>
  )
}

function ServerList({ nodes, services }: { nodes: Node[]; services: Service[] }) {
  return (
    <Panel title="Servers" more={<Link to="/servers" className="text-xs text-zinc-400 hover:text-zinc-100">See all</Link>}>
      <ul className="divide-y divide-line">
        {nodes.slice(0, 6).map((n) => {
          const c = n.capacity
          const held = runsOn(n.id, services).length
          const used = c ? c.memory_used / c.memory_total : 0
          return (
            <li key={n.id}>
              <Link to={serverPath(n.id)} className="block px-5 py-3 hover:bg-hover/60">
                <span className="flex items-center gap-2.5 text-sm">
                  <StatusDot tone={n.connected ? 'ok' : held ? 'bad' : 'warn'} />
                  <span className="min-w-0 flex-1 truncate text-zinc-100">{n.hostname}</span>
                  <span className="text-xs text-zinc-500">{n.connected ? plural(held, 'app') : 'Not connected'}</span>
                </span>
                {c && n.connected && (
                  <span className="mt-2 flex items-center gap-3 pl-[18px] text-xs text-zinc-500">
                    <span className="h-1.5 flex-1 overflow-hidden rounded-full bg-raised">
                      <span className={`block h-full rounded-full ${used > 0.9 ? 'bg-rose-500' : 'bg-(--chart-1)'}`} style={{ width: `${Math.min(100, used * 100)}%` }} />
                    </span>
                    <span className="w-24 text-right tabular-nums">{Math.round(used * 100)}% memory</span>
                  </span>
                )}
              </Link>
            </li>
          )
        })}
      </ul>
      {nodes.length === 0 && <p className="px-5 py-6 text-center text-sm text-zinc-500">No servers yet.</p>}
    </Panel>
  )
}

const HIDDEN = 'dokforge.todo.hidden'

function hiddenNow(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(HIDDEN) ?? '[]')
    return Array.isArray(v) ? v.filter((x) => typeof x === 'string') : []
  } catch {
    return []
  }
}

// ToDo is what someone has not set up yet that they would miss one day. Most
// of it is for admins. Each can be hidden, in this browser.
function ToDo({ admin, nodes, update }: { admin: boolean; nodes: Node[]; update?: InboxItem }) {
  const told = useMine(useMe()?.id)
  const backup = useResource(['control-plane-backup'], async () => (admin ? api.controlPlaneBackup() : null)).data
  const channels = useResource(['alert-channels'], async () => (admin ? api.alertChannels() : null)).data
  const [hidden, setHidden] = useState(hiddenNow)
  const list: { id: string; icon: IconName; what: string; why: string; to: string }[] = []
  if (admin && update) list.push({ id: update.id, icon: 'download', what: `Update to ${update.subject}`, why: update.message, to: '/settings#updates' })
  for (const n of nodes) {
    const y = n.system
    if (!y || !n.connected || y.installing) continue
    if (y.security > 0 && !y.automatic) {
      list.push({ id: `security:${n.id}:${y.security}`, icon: 'server', what: `Update ${n.hostname}`, why: `${plural(y.security, 'security update')} for its system.`, to: serverPath(n.id) })
    } else if (y.restart_required) {
      list.push({ id: `restart:${n.id}:${y.booted_at}`, icon: 'refresh', what: `Restart ${n.hostname}`, why: 'Updates installed on it work only after that.', to: serverPath(n.id) })
    }
  }
  if (backup && !backup.enabled) list.push({ id: 'backup', icon: 'disk', what: 'Back up DokForge itself', why: 'So you can rebuild everything if this server is lost.', to: '/settings#backups' })
  if (channels && channels.length === 0) list.push({ id: 'channel', icon: 'bell', what: 'Tell the team when something breaks', why: 'By email, Slack, Discord or Telegram.', to: '/settings#notifications' })
  if (!told && ['yes', 'home-screen'].includes(support())) list.push({ id: 'device', icon: 'phone', what: 'Get notified on this device', why: 'When something breaks, or a fix waits for your approval.', to: '/settings#devices' })
  const shown = list.filter((x) => !hidden.includes(x.id))
  if (shown.length === 0) return null
  const hide = (id: string) => {
    const next = [...hidden, id].slice(-20)
    setHidden(next)
    try { localStorage.setItem(HIDDEN, JSON.stringify(next)) } catch { /* it comes back on the next visit */ }
  }
  return (
    <Panel title="When you have a moment">
      <ul className="divide-y divide-line">
        {shown.map((x) => (
          <li key={x.id} className="group relative">
            <Link to={x.to} className="flex items-start gap-3 py-3 pl-5 pr-12 hover:bg-hover/60">
              <Icon name={x.icon} className="mt-0.5 size-4 shrink-0 text-zinc-500" />
              <span className="min-w-0">
                <span className="block text-sm text-zinc-100">{x.what}</span>
                <span className="block text-xs text-zinc-500">{x.why}</span>
              </span>
            </Link>
            <button type="button" onClick={() => hide(x.id)} aria-label={`Hide: ${x.what}`} title="Hide" className="absolute right-3 top-2.5 rounded-md p-1.5 text-zinc-600 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>
          </li>
        ))}
      </ul>
    </Panel>
  )
}
