import { openInbox } from './Inbox'
import { useEffect, useMemo, useRef, useState, type ComponentProps } from 'react'
import { api, type Node, type Service } from './api'
import { isStorage } from './cluster'
import { asleep, diagnose, minutesText } from './diagnose'
import { label, navigate, projectPath, serverPath, servicePath, useRoute, type PanelTab } from './router'
import { Button, ErrorNote, Icon, StatusDot, type Tone, Overlay, typing } from './ui'
import { useCan } from './me'
import { usePrefs, type Prefs } from './prefs'
import { ask, asksSomething, forget, isAsking, useAsking, type AskAbout } from './asking'
import { AskView } from './Ask'

// The ⌘K palette: from anywhere, a few keystrokes reach any service, server
// or page, or run a service action (redeploy, build, roll back, back up,
// diagnose). An action that changes something asks first, inside the
// palette, and shows how it went there. A sentence is a question for Claude,
// or a change to prepare (ADR-0103).

// A Step is an action ready to confirm.
type Step = { title: string; body: string; confirm: string; danger?: boolean; run: () => Promise<Done> }
// Done says how an action went, and where ↵ goes next.
type Done = { message: string; open?: string }

type Item = {
  id: string
  label: string
  hint: string
  group: string
  tone?: Tone
  // keywords are other words the item answers to, such as "restart".
  keywords?: string
  // service is the service the item belongs to: Tab shows only its items.
  service?: string
  go?: () => void
  act?: () => Step | Promise<Step>
  // ask is the question it asks, or '' to go back to the one before.
  ask?: string
}

type Pending =
  | { phase: 'loading' | 'running'; step?: Step }
  | { phase: 'confirm'; step: Step }
  | { phase: 'done'; done: Done }
  | { phase: 'error'; message: string; step?: Step }

const RECENT_KEY = 'slipway.palette.recent'
const RECENT_MAX = 6
const noFilters: NonNullable<Prefs['saved']> = []

function readRecent(): string[] {
  try {
    const v = JSON.parse(localStorage.getItem(RECENT_KEY) ?? '[]')
    return Array.isArray(v) ? v.filter((x) => typeof x === 'string').slice(0, RECENT_MAX) : []
  } catch {
    return []
  }
}

function remember(id: string) {
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify([id, ...readRecent().filter((x) => x !== id)].slice(0, RECENT_MAX)))
  } catch {
    // Private windows may refuse storage; the palette works without it.
  }
}

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// score ranks how well query matches text as a subsequence; 0 is no match.
export function score(query: string, text: string): number {
  const q = query.toLowerCase().replace(/\s+/g, '')
  const t = text.toLowerCase()
  if (!q) return 1
  let s = 0
  let ti = 0
  let run = 0
  for (const c of q) {
    const i = t.indexOf(c, ti)
    if (i < 0) return 0
    run = i === ti ? run + 1 : 1
    // Matches at word starts and in runs count more.
    s += run * (i === 0 || /[\s/@.-]/.test(t[i - 1]) ? 3 : 1)
    ti = i + 1
  }
  return s / t.length + s
}

const itemScore = (q: string, i: Item) => Math.max(score(q, i.label), i.keywords ? score(q, i.keywords) * 0.9 : 0)

type Data = { services: Service[]; nodes: Node[]; ai: boolean; storage: boolean; loaded: boolean }

// serviceItems lists a service's row and its actions.
function serviceItems(s: Service, node: Node | undefined, data: Data): Item[] {
  const { project, environment: env, name } = s
  const path = servicePath(project, env, name)
  const tab = (t: PanelTab) => servicePath(project, env, name, t)
  const who = label(s)
  const h = diagnose(s, node)
  const out: Item[] = [{ id: `s:${s.id}`, group: 'Services', label: who, hint: h.label, tone: h.tone, service: s.id, go: () => navigate(path) }]
  const action = (key: string, verb: string, keywords: string, act: () => Step | Promise<Step>, hint = '') =>
    out.push({ id: `${key}:${s.id}`, group: 'Actions', label: `${verb} ${who}`, hint, keywords: `${keywords} ${who}`, service: s.id, act })

  if (s.spec.image) {
    const once = !!s.spec.once
    action('r', once ? 'Run again:' : 'Redeploy', 'restart run again', () => ({
      title: once ? `Run ${who} again?` : `Redeploy ${who}?`,
      body: once ? `It runs again from the start, as deploy #${s.deploy.number + 1}.` : s.spec.site ? `Its files are copied out of the current version again, as deploy #${s.deploy.number + 1}.` : `Fresh containers of the current spec start as deploy #${s.deploy.number + 1}, and take traffic once they pass the health check.`,
      confirm: once ? 'Run again' : 'Redeploy',
      run: async () => {
        const n = await api.redeploy(project, env, name)
        return { message: `Deploy #${n.deploy.number} of ${who} started.`, open: path }
      },
    }))
  }
  if (asleep(s)) {
    action('w', 'Wake', 'sleep start asleep', () => ({
      title: `Wake ${who}?`,
      body: `It starts now, and sleeps again once nobody has visited it for ${minutesText(s.sleep_after_minutes ?? 0)}.`,
      confirm: 'Wake',
      run: async () => {
        await api.wake(project, env, name)
        return { message: `${who} is awake.`, open: path }
      },
    }))
  }
  if (s.git) {
    action('b', 'Build', 'deploy push', () => ({
      title: `Build ${who}?`,
      body: `Slipway builds the head of ${s.git?.branch || 'main'} and deploys it if the build succeeds. A build in progress is canceled.`,
      confirm: 'Build and deploy',
      run: async () => {
        const b = await api.startBuild(project, env, name)
        return { message: `Build #${b.number} of ${who} started.`, open: path }
      },
    }))
  }
  if (s.deploy.number > 1) {
    action('u', 'Roll back', 'undo revert previous', async () => {
      const to = previousDeploy(await api.deploys(project, env, name), s)
      if (!to) throw new Error(`${who} has no earlier deploy that succeeded.`)
      return {
        title: `Roll back ${who} to deploy #${to.number}?`,
        body: `Slipway runs the version of #${to.number}${to.spec.image ? ` (${to.spec.image})` : ''} again, as a new deploy, health-checked like any other.`,
        confirm: `Roll back to #${to.number}`,
        danger: true,
        run: async () => {
          const n = await api.rollback(project, env, name, to.number)
          return { message: `Rolling back ${who} to #${to.number}, as deploy #${n.deploy.number}.`, open: path }
        },
      }
    }, 'to the previous deploy')
  }
  if (s.database || s.spec.volumes?.length) {
    action('k', 'Back up', 'backup snapshot dump volumes files', () => {
      if (!data.storage) throw new Error('Backups need an S3-compatible bucket. Set one in Settings first.')
      if (!s.node_id) throw new Error(`${who} is not running on a server yet.`)
      return {
        title: `Back up ${who} now?`,
        body: isStorage(s) ? `Slipway copies the files of ${who} to your backup bucket. It stops for a moment at the end.`
          : s.database ? 'Slipway dumps the database and uploads it to your backup bucket. The database stays online.'
          : s.volume_backup?.stop ? `Slipway stops ${who}, copies the files in its volumes, starts it again, and uploads them to your backup bucket.`
          : `Slipway copies the files in its volumes, while it runs, to your backup bucket.`,
        confirm: 'Back up now',
        run: async () => {
          const b = await api.backupNow(project, env, name)
          return { message: `Backup #${b.number} of ${who} started.`, open: tab(s.database ? 'database' : 'backups') }
        },
      }
    }, 'to your bucket')
  }
  if (!s.preview) {
    out.push({ id: `dup:${s.id}`, group: 'Actions', label: `Duplicate ${who}`, hint: '', keywords: `copy clone ${who}`, service: s.id,
      go: () => window.dispatchEvent(new CustomEvent('slipway:duplicate', { detail: s })) })
  }
  if (!isStorage(s)) out.push({ id: `sh:${s.id}`, group: 'Actions', label: `Shell into ${who}`, hint: s.database ? 'or its console' : '',
    keywords: `terminal exec ssh console bash ${who}`, service: s.id, go: () => navigate(tab('shell')) })
  if (isStorage(s)) {
    out.push({ id: `storage:${s.id}`, group: 'Actions', label: `Connect an app to ${who}`, hint: '', keywords: `s3 bucket keys files uploads ${who}`, service: s.id, go: () => navigate(tab('database')) })
  } else if (s.database) {
    out.push({ id: `data:${s.id}`, group: 'Actions', label: `Browse the data of ${who}`, hint: '', keywords: `tables rows sql query ${who}`, service: s.id, go: () => navigate(tab('data')) })
  } else {
    out.push({ id: `files:${s.id}`, group: 'Actions', label: `Browse the files of ${who}`, hint: '', keywords: `folder upload download edit volume ${who}`, service: s.id, go: () => navigate(tab('files')) })
  }
  if (h.tone === 'bad') {
    action('d', 'Diagnose', 'ai why failing claude', () => {
      if (!data.ai) throw new Error('Diagnosis needs your Anthropic API key. Add it in Settings first.')
      return {
        title: `Ask Claude why ${who} is failing?`,
        body: 'Claude reads the deploys, config changes, build log and recent output, and explains what went wrong. It cannot change anything. Uses your API key.',
        confirm: 'Diagnose',
        run: async () => {
          await api.startDiagnosis(project, env, name)
          return { message: `Claude is looking into ${who}.`, open: tab('diagnosis') }
        },
      }
    }, 'with AI')
  }
  return out
}

// previousDeploy picks the newest deploy that succeeded before the current
// one, skipping the one the current deploy already rolled back to.
export function previousDeploy<D extends { number: number; status: string }>(deploys: D[], s: { deploy: { number: number; rollback_of?: number } }): D | undefined {
  return [...deploys]
    .sort((a, b) => b.number - a.number)
    .find((d) => d.status === 'succeeded' && d.number < s.deploy.number && d.number !== s.deploy.rollback_of)
}

// ideas are questions worth asking about what is on screen.
function ideas(data: Data, about: AskAbout): string[] {
  const s = about.service ? data.services.find((s) => s.project === about.project && s.environment === about.environment && s.name === about.service) : undefined
  if (s) {
    const h = diagnose(s, data.nodes.find((n) => n.id === s.node_id))
    if (s.database) return [`Is ${s.name} healthy?`, `What makes ${s.name} slow?`, `Which apps use ${s.name}?`]
    return [h.tone === 'bad' ? `Why does ${s.name} keep failing?` : `Is ${s.name} healthy?`, `What changed in ${s.name} lately?`, `Give ${s.name} more memory`]
  }
  if (about.project) return [`Is anything wrong in ${about.project}?`, `What changed in ${about.project} today?`, 'Which app here uses the most memory?']
  return ['Does anything need attention?', 'What changed today?', 'Which server has the most room?']
}

export function Palette({ onSignOut }: { onSignOut: () => void }) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [scope, setScope] = useState<string | null>(null)
  const [pending, setPending] = useState<Pending | null>(null)
  const [recent, setRecent] = useState<string[]>([])
  const [data, setData] = useState<Data>({ services: [], nodes: [], ai: false, storage: false, loaded: false })
  const route = useRoute()
  const input = useRef<HTMLInputElement>(null)
  // Viewers get no service actions.
  const deploy = useCan('developer')
  const panel = useRef<HTMLDivElement>(null)
  // talking shows the conversation in place of the results.
  const [talking, setTalking] = useState(false)
  const talk = useRef<HTMLTextAreaElement>(null)
  const conversation = useAsking()
  // It ends with the session.
  useEffect(() => forget, [])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.key === 'k' && (e.metaKey || e.ctrlKey)) || (e.key === '/' && !typing(e))) {
        e.preventDefault()
        setOpen((o) => !o && !document.querySelector('[role=dialog]'))
      }
    }
    const onOpen = () => setOpen(true)
    window.addEventListener('keydown', onKey)
    window.addEventListener('slipway:palette', onOpen)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('slipway:palette', onOpen)
    }
  }, [])

  useEffect(() => {
    if (!open) return
    setQuery('')
    setActive(0)
    setScope(null)
    setPending(null)
    setTalking(isAsking())
    setRecent(readRecent())
    input.current?.focus()
    const ok = <T,>(p: Promise<T>) => p.catch(() => undefined)
    Promise.all([ok(api.services()), ok(api.nodes()), ok(api.aiSettings()), ok(api.backupStorage())]).then(([services, nodes, ai, storage]) =>
      setData({ services: services ?? [], nodes: nodes ?? [], ai: !!ai?.configured, storage: !!storage?.configured, loaded: true }),
    )
  }, [open])

  // Focus follows the mode: the search box, or the confirm panel.
  useEffect(() => {
    if (!open) return
    if (pending) panel.current?.focus()
    else input.current?.focus()
  }, [open, pending, talking])

  const saved = usePrefs().saved ?? noFilters
  const items = useMemo<Item[]>(() => {
    const byNode = new Map(data.nodes.map((n) => [n.id, n]))
    const out: Item[] = []
    for (const s of data.services) {
      out.push(...serviceItems(s, s.node_id ? byNode.get(s.node_id) : undefined, data).filter((i) => deploy || i.group !== 'Actions'))
    }
    for (const s of data.services) {
      for (const d of s.domains) out.push({ id: `d:${d.host}`, group: 'Domains', label: d.host, hint: label(s), go: () => navigate(servicePath(s.project, s.environment, s.name)) })
    }
    for (const n of data.nodes) {
      out.push({ id: `n:${n.id}`, group: 'Servers', label: n.hostname, hint: n.connected ? 'connected' : 'disconnected', tone: n.connected ? 'ok' : 'warn', go: () => navigate(serverPath(n.id)) })
    }
    out.push(
      { id: 'p:overview', group: 'Go to', label: 'Home', hint: 'all projects', keywords: 'overview projects dashboard', go: () => navigate('/') },
      { id: 'p:everything', group: 'Go to', label: 'Everything', hint: 'all apps', keywords: 'list services filter', go: () => navigate('/everything') },
      { id: 'p:all-domains', group: 'Go to', label: 'All domains', hint: '', keywords: 'certificates hosts', go: () => navigate('/everything/domains') },
      { id: 'p:all-deployments', group: 'Go to', label: 'All deployments', hint: '', keywords: 'deploys builds failed', go: () => navigate('/everything/deployments') },
      { id: 'p:all-backups', group: 'Go to', label: 'All backups', hint: '', keywords: 'restore', go: () => navigate('/everything/backups') },
      ...saved.map((v) => ({ id: `f:${v.name}`, group: 'Go to' as const, label: v.name, hint: 'saved filter', go: () => navigate(v.to) })),
      { id: 'p:marketplace', group: 'Go to', label: 'Marketplace', hint: 'ready-made apps', keywords: 'templates apps install', go: () => navigate('/marketplace') },
      { id: 'p:move-in', group: 'Go to', label: 'Move in', hint: 'from Railway, Dokploy or Coolify', keywords: 'import migrate switch transfer dokploy coolify railway', go: () => navigate('/move-in') },
      { id: 'p:servers', group: 'Go to', label: 'Servers', hint: '', go: () => navigate('/servers') },
      { id: 'p:uptime', group: 'Go to', label: 'Uptime', hint: 'checks, status pages', go: () => navigate('/uptime') },
      ...(route.page === 'project' ? ([['logs', 'Logs', 'output errors'], ['traces', 'Traces', 'slow requests tracing follow steps opentelemetry'], ['metrics', 'Metrics', 'cpu memory network'], ['activity', 'Activity', 'changes deploys'], ['settings', 'Project settings', '']] as const).map(([id, name, keywords]) => (
        { id: `pp:${route.project}/${route.env}/${id}`, group: 'Go to', label: name, hint: `all of ${route.project}/${route.env}`, keywords, go: () => navigate(projectPath(route.project, route.env, '/' + id)) }
      )) : []),
      { id: 'p:inbox', group: 'Go to', label: 'Inbox', hint: 'what happened', keywords: 'notifications unread news', go: openInbox },
      { id: 'p:alerts', group: 'Go to', label: 'Alerts', hint: '', go: () => navigate('/alerts') },
      { id: 'p:devices', group: 'Go to', label: 'Your devices', keywords: 'phone install app notifications push mobile', hint: '', go: () => navigate('/settings#devices') },
      { id: 'p:appearance', group: 'Go to', label: 'Appearance', keywords: 'theme dark light color accent text size spacing clock', hint: '', go: () => navigate('/settings#appearance') },
      { id: 'p:settings', group: 'Go to', label: 'Settings and API tokens', hint: '', go: () => navigate('/settings') },
      { id: 'a:signout', group: 'Go to', label: 'Sign out', hint: '', go: onSignOut },
    )
    return out
  }, [data, onSignOut, deploy, saved])

  // sections is what the palette lists: with no query, recent items, then
  // what belongs to the page on screen, then the rest; with a query, the
  // best matches.
  const sections = useMemo<{ title: string; items: Item[] }[]>(() => {
    const pool = scope ? items.filter((i) => i.service === scope) : items
    if (query) {
      const found = pool
        .map((i) => ({ i, s: itemScore(query, i) }))
        .filter((x) => x.s > 0)
        .sort((a, b) => b.s - a.s)
        .slice(0, 50)
        .map((x) => x.i)
      return [{ title: '', items: found }]
    }
    if (scope) return [{ title: '', items: pool }]
    const byId = new Map(items.map((i) => [i.id, i]))
    const seen = new Set<string>()
    const take = (list: Item[]) => list.filter((i) => !seen.has(i.id) && (seen.add(i.id), true))
    const out: { title: string; items: Item[] }[] = []
    const add = (title: string, list: Item[]) => {
      const l = take(list)
      if (l.length) out.push({ title, items: l })
    }
    add('Recent', recent.map((id) => byId.get(id)).filter((i): i is Item => !!i))
    if (route.page === 'project') {
      const here = data.services.filter((s) => s.project === route.project && s.environment === route.env)
      const current = route.service ? here.find((s) => s.name === route.service) : undefined
      if (current) add(label(current), items.filter((i) => i.service === current.id))
      else add(`${route.project} · ${route.env}`, items.filter((i) => i.group === 'Services' && here.some((s) => `s:${s.id}` === i.id)))
    }
    add(out.length ? 'Everything' : '', items.filter((i) => i.group !== 'Actions').slice(0, 50))
    return out
  }, [items, query, scope, recent, route, data.services])

  const scoped = scope ? data.services.find((s) => s.id === scope) : undefined
  const about: AskAbout = scoped ? { project: scoped.project, environment: scoped.environment, service: scoped.name }
    : route.page === 'project' ? { project: route.project, environment: route.env, service: route.service } : {}
  // A sentence comes first, as what else it matches is chance; the name of a
  // thing finds the thing, and can still be asked about.
  const shown = ((): { title: string; items: Item[] }[] => {
    if (!deploy || !data.loaded) return sections
    const q = query.trim()
    if (!q) {
      const old = !scope && conversation.turns.at(-1)
      return old ? [{ title: '', items: [{ id: 'ask-back', group: 'Ask', label: `Back to “${old.question}”`, hint: old.state === 'busy' ? 'still answering' : 'your last question', ask: '' }] }, ...sections] : sections
    }
    const top = sections[0]?.items[0]
    const known = !!top && q.toLowerCase().split(/\s+/).every((w) => `${top.label} ${top.keywords ?? ''}`.toLowerCase().includes(w))
    const row = { title: '', items: [{ id: 'ask', group: 'Ask', label: `Ask: “${q}”`, hint: data.ai ? 'answered by Claude' : 'needs your Anthropic key', ask: q }] }
    return asksSomething(q, known) ? [row, ...sections] : [...sections, row]
  })()
  const results = shown.flatMap((s) => s.items)

  if (!open) return null

  const close = () => setOpen(false)

  const put = (question: string) => {
    if (!data.ai) return setPending({ phase: 'done', done: { message: 'Asking uses your own Anthropic API key, and none is set yet. An Admin adds it in Settings, under AI.', open: '/settings#ai' } })
    void ask(question, about)
    setTalking(true)
  }

  const choose = async (item: Item | undefined) => {
    if (!item) return
    if (item.ask !== undefined) {
      if (item.ask) return put(item.ask)
      return setTalking(true)
    }
    remember(item.id)
    if (item.go) {
      close()
      item.go()
      return
    }
    if (!item.act) return
    setPending({ phase: 'loading' })
    try {
      setPending({ phase: 'confirm', step: await item.act() })
    } catch (e) {
      setPending({ phase: 'error', message: message(e) })
    }
  }

  const confirm = async (step: Step) => {
    setPending({ phase: 'running', step })
    try {
      setPending({ phase: 'done', done: await step.run() })
    } catch (e) {
      setPending({ phase: 'error', message: message(e), step })
    }
  }

  const finish = (done: Done) => {
    close()
    if (done.open) navigate(done.open)
  }

  const onKeyDown = (e: React.KeyboardEvent) => {
    const item = results[active]
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive((a) => Math.min(a + 1, results.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive((a) => Math.max(a - 1, 0))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      if (!e.repeat) void choose(item)
    } else if (e.key === 'Tab' && !e.shiftKey && !scope && item?.service) {
      e.preventDefault()
      setScope(item.service)
      setQuery('')
      setActive(0)
    } else if (scope && ((e.key === 'Tab' && e.shiftKey) || (e.key === 'Backspace' && !query))) {
      e.preventDefault()
      setScope(null)
      setActive(0)
    }
  }

  // Enter does what the screen asks, unless it is on a button: that one is
  // meant then. Held down since the screen before, it does nothing.
  const onPanelKey = (e: React.KeyboardEvent) => {
    if (!pending || e.key !== 'Enter') return
    if (!e.repeat && (e.target as HTMLElement).closest('button')) return
    e.preventDefault()
    if (e.repeat) return
    if (pending.phase === 'confirm') void confirm(pending.step)
    else if (pending.phase === 'done') finish(pending.done)
    else if (pending.phase === 'error') setPending(null)
  }

  // Esc steps back out of a confirm or an error before it closes the palette.
  const onClose: ComponentProps<typeof Overlay>['onClose'] = (e) => {
    if (e.reason !== 'escape-key' || !pending || pending.phase === 'done' || pending.phase === 'running') return close()
    e.cancel()
    setPending(null)
  }

  let index = 0
  return (
    <Overlay label="Command palette" focus={() => talk.current ?? input.current} onClose={onClose} className={`rounded-xl transition-[max-width] ${talking ? 'mt-[8vh] max-w-3xl' : 'mt-[12vh] max-w-xl'}`}>
      {talking && conversation.turns.length > 0 ? <AskView back={() => { setTalking(false); setQuery(''); setActive(0) }} close={close} input={talk} /> : pending ? (
        <div ref={panel} tabIndex={-1} onKeyDown={onPanelKey} className="space-y-3 px-5 py-4 focus:outline-none" aria-live="polite">
          {pending.phase === 'loading' && <p className="py-4 text-center text-sm text-zinc-500">Loading…</p>}
          {(pending.phase === 'confirm' || pending.phase === 'running') && pending.step && (
            <>
              <h2 className="text-base font-semibold">{pending.step.title}</h2>
              <p className="text-sm text-zinc-400">{pending.step.body}</p>
              <div className="flex justify-end gap-2 pt-1">
                <Button variant="ghost" onClick={() => setPending(null)} disabled={pending.phase === 'running'}>Back</Button>
                <Button variant={pending.step.danger ? 'danger' : 'accent'} busy={pending.phase === 'running'}
                  onClick={() => pending.phase === 'confirm' && void confirm(pending.step)}>{pending.step.confirm} ↵</Button>
              </div>
            </>
          )}
          {pending.phase === 'done' && (
            <>
              <p className="flex items-center gap-2.5 text-sm"><StatusDot tone="ok" /> {pending.done.message}</p>
              <div className="flex justify-end gap-2 pt-1">
                <Button variant="ghost" onClick={close}>Close</Button>
                <Button variant="accent" onClick={() => finish(pending.done)}>{pending.done.open ? 'Open ↵' : 'Done ↵'}</Button>
              </div>
            </>
          )}
          {pending.phase === 'error' && (
            <>
              {pending.step && <h2 className="text-base font-semibold">{pending.step.title}</h2>}
              <ErrorNote>{pending.message}</ErrorNote>
              <div className="flex justify-end pt-1">
                <Button onClick={() => setPending(null)}>Back ↵</Button>
              </div>
            </>
          )}
        </div>
      ) : (
        <>
          <div className="flex items-center gap-2 border-b border-line px-4">
            {scoped && (
              <button type="button" onClick={() => { setScope(null); input.current?.focus() }} title="Show everything (Backspace)"
                className="shrink-0 rounded-md bg-raised px-2 py-0.5 text-xs text-zinc-300 ring-1 ring-line hover:bg-hover">{label(scoped)} ×</button>
            )}
            <input ref={input} value={query} onKeyDown={onKeyDown} onChange={(e) => { setQuery(e.target.value); setActive(0) }}
              placeholder={scoped ? (deploy ? 'Pick an action, or ask…' : 'Search…') : deploy ? (window.innerWidth < 640 ? 'Find or ask anything…' : 'Find anything, or ask in your own words…') : 'Find a service, server or domain…'} aria-label="Search" role="combobox"
              aria-expanded aria-controls="palette-results" aria-activedescendant={results[active]?.id}
              className="w-full bg-transparent py-3.5 text-base placeholder:text-zinc-500 focus:outline-none" />
            <button type="button" aria-label="Close" onClick={close} className="-mr-2 grid size-10 shrink-0 place-items-center rounded-lg text-zinc-400 hover:text-zinc-100 md:hidden"><Icon name="x" /></button>
          </div>
          {deploy && data.loaded && data.ai && !query && (
            <div className="flex flex-wrap gap-1.5 border-b border-line px-4 py-2.5" aria-label="Questions to ask">
              {ideas(data, about).map((q) => (
                <button key={q} type="button" onClick={() => put(q)}
                  className="flex items-center gap-1.5 rounded-full border border-line bg-canvas/60 px-2.5 py-1 text-xs text-zinc-300 hover:border-line-strong hover:bg-hover hover:text-zinc-100">
                  <Icon name="sparkle" className="size-3 text-accent-strong" /> {q}
                </button>
              ))}
            </div>
          )}
          <ul id="palette-results" role="listbox" className="max-h-[50vh] overflow-y-auto py-2">
            {results.length === 0 && <li className="px-4 py-6 text-center text-sm text-zinc-500">{data.loaded ? 'Nothing matches.' : 'Loading…'}</li>}
            {shown.map((sec, si) => (
              <li key={si} role="presentation">
                {sec.title && <div className="px-4 pb-1 pt-2 text-xs font-medium text-zinc-500">{sec.title}</div>}
                <ul role="presentation">
                  {sec.items.map((r) => {
                    const i = index++
                    return (
                      <li key={r.id} id={r.id} role="option" aria-selected={i === active} onMouseMove={() => setActive(i)} onClick={() => void choose(r)}
                        className={`flex cursor-pointer items-center justify-between gap-4 px-4 py-2 text-sm ${i === active ? 'bg-hover' : ''}`}>
                        <span className="flex min-w-0 items-center gap-2.5">
                          {r.ask !== undefined ? <Icon name="sparkle" className="-mx-0.5 size-3.5 text-accent-strong" /> : r.tone ? <StatusDot tone={r.tone} /> : <span className="size-2" />}
                          <span className="truncate">{r.label}</span>
                        </span>
                        <span className="shrink-0 text-xs text-zinc-500">{r.hint || r.group}</span>
                      </li>
                    )
                  })}
                </ul>
              </li>
            ))}
          </ul>
          <div className="flex gap-4 max-md:hidden border-t border-line px-4 py-2 text-xs text-zinc-500">
            <span><kbd className="font-sans">↑↓</kbd> move</span>
            <span><kbd className="font-sans">↵</kbd> {results[active]?.ask ? 'ask' : results[active]?.act ? 'run' : 'open'}</span>
            {!scope && results[active]?.service && <span><kbd className="font-sans">tab</kbd> actions</span>}
            {scope && <span><kbd className="font-sans">⌫</kbd> everything</span>}
            <span><kbd className="font-sans">esc</kbd> close</span>
          </div>
        </>
      )}
    </Overlay>
  )
}
