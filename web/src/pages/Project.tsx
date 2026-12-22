import { useEffect, useMemo, useRef, useState, type FormEvent, type PointerEvent as ReactPointerEvent } from 'react'
import { api, PRODUCTION, type Environment, type Node, type Project, type Service } from '../api'
import { RulesCard } from './AlertRules'
import { healthOf, kindOf, plural, references, useCluster, worst } from '../cluster'
import { Link, navigate, projectPath, servicePath, type Route } from '../router'
import { Button, Card, Code, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Menu, MenuItem, Modal, Pill, Status, StatusDot, Tabs, Time, shortCommit } from '../ui'
import { CreateDatabase } from './Database'
import { cleanHost, domainHint, FreeAddress } from './AddDomain'
import { cleanFolder, folderName } from './ServiceEditors'
import { RepoPicker } from './GitHub'
import { ServicePanel } from './ServicePanel'
import { AuditLog } from './Audit'
import { Timeline } from './Timeline'
import { CreateStack, ExportEnvironment, StackList } from './Stacks'
import { TemplateGallery } from './Templates'
import { useCan } from '../me'

type ProjectRoute = Extract<Route, { page: 'project' }>

export function ProjectPage({ route }: { route: ProjectRoute }) {
  const { data, error, reload } = useCluster()
  const [creating, setCreating] = useState<'image' | 'git' | 'database' | 'compose' | 'template' | null>(null)
  const [newEnv, setNewEnv] = useState(false)
  const [rawAudit, setRawAudit] = useState(false)
  const [exporting, setExporting] = useState(false)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const { project: name, env } = route

  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <div className="p-10 text-sm text-zinc-500">Loading…</div>
  const project = data.projects.find((p) => p.name === name)
  if (!project) {
    return (
      <div className="p-10 text-zinc-400">
        There is no project {name}. <Link to="/" className="text-zinc-100 underline">See your projects</Link>.
      </div>
    )
  }
  const environment = project.environments?.find((e) => e.name === env)
  const services = data.services.filter((s) => s.project === name && s.environment === env)

  return (
    <div className="flex h-full flex-col">
      <header className="relative z-30 flex h-14 shrink-0 items-center gap-2 border-b border-line bg-panel/80 px-4 backdrop-blur">
        <Link to="/" className="hidden items-center gap-2 rounded-lg px-2 py-1 text-sm text-zinc-400 hover:bg-hover hover:text-zinc-100 sm:flex">
          <Icon name="folder" className="size-4 text-zinc-500" />
        </Link>
        <span className="text-sm font-semibold">{project.name}</span>
        <span className="text-zinc-600">/</span>
        <EnvSwitcher project={project} current={env} services={data.services} nodes={data.nodes} onNew={() => setNewEnv(true)} />
        <Tabs className="ml-4 hidden h-full sm:flex" value={route.tab}
          onChange={(t) => navigate(projectPath(name, env, t === 'canvas' ? '' : '/' + t))}
          tabs={[{ id: 'canvas', label: 'Architecture' }, { id: 'activity', label: 'Activity' }, { id: 'settings', label: 'Settings' }]} />
        <div className="ml-auto flex items-center gap-2">
          {deploy && environment && (
            <Menu align="right" button={() => <Button variant="accent"><Icon name="plus" /> Create</Button>}>
              {(close) => (
                <>
                  <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-medium uppercase tracking-wider text-zinc-500">New service in {env}</div>
                  <MenuItem onClick={() => { close(); setCreating('template') }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-pink-400/10 text-pink-300 ring-1 ring-pink-400/20"><Icon name="sparkle" /></span>
                    <span><span className="block">Template</span><span className="block text-xs text-zinc-500">Plausible, Gitea, n8n and more, with their databases</span></span>
                  </MenuItem>
                  <MenuItem onClick={() => { close(); setCreating('git') }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-orange-400/10 text-orange-300 ring-1 ring-orange-400/20"><Icon name="git" /></span>
                    <span><span className="block">Git repository</span><span className="block text-xs text-zinc-500">Its Dockerfile, or zero-config: on every push</span></span>
                  </MenuItem>
                  <MenuItem onClick={() => { close(); setCreating('image') }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-teal-400/10 text-teal-300 ring-1 ring-teal-400/20"><Icon name="box" /></span>
                    <span><span className="block">Docker image</span><span className="block text-xs text-zinc-500">Run an image from any registry</span></span>
                  </MenuItem>
                  <MenuItem onClick={() => { close(); setCreating('database') }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-sky-400/10 text-sky-300 ring-1 ring-sky-400/20"><Icon name="database" /></span>
                    <span><span className="block">Database</span><span className="block text-xs text-zinc-500">Postgres, MySQL, MariaDB, MongoDB or Redis, with backups</span></span>
                  </MenuItem>
                  <MenuItem onClick={() => { close(); setCreating('compose') }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-emerald-400/10 text-emerald-300 ring-1 ring-emerald-400/20"><Icon name="layers" /></span>
                    <span><span className="block">Compose file</span><span className="block text-xs text-zinc-500">Each of its services, from a repository or pasted</span></span>
                  </MenuItem>
                  <div className="my-1 border-t border-line" />
                  <MenuItem onClick={() => { close(); setExporting(true) }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-raised text-zinc-300 ring-1 ring-line"><Icon name="code" /></span>
                    <span><span className="block">Export or eject</span><span className="block text-xs text-zinc-500">This environment as a slipway.toml, or Compose</span></span>
                  </MenuItem>
                  <MenuItem onClick={() => { close(); setNewEnv(true) }}>
                    <span className="grid size-7 place-items-center rounded-lg bg-raised text-zinc-300 ring-1 ring-line"><Icon name="layers" /></span>
                    <span><span className="block">Environment</span><span className="block text-xs text-zinc-500">A copy of this one, or empty</span></span>
                  </MenuItem>
                </>
              )}
            </Menu>
          )}
        </div>
      </header>

      {!environment ? (
        <div className="p-10 text-zinc-400">
          {project.name} has no environment {env}. <Link to={projectPath(name)} className="text-zinc-100 underline">Go to production</Link>.
        </div>
      ) : route.tab === 'activity' ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="mx-auto max-w-5xl space-y-6 px-4 py-8 sm:px-8">
            {rawAudit && admin ? (
              <>
                <Button variant="ghost" className="text-xs" onClick={() => setRawAudit(false)}>← Back to the timeline</Button>
                <AuditLog project={name} />
              </>
            ) : (
              <Timeline project={name} env={env} services={data.services} admin={admin} onAudit={() => setRawAudit(true)} />
            )}
          </div>
        </div>
      ) : route.tab === 'settings' ? (
        <ProjectSettings project={project} env={env} services={data.services} nodes={data.nodes} onNewEnv={() => setNewEnv(true)} />
      ) : (
        <div className="relative min-h-0 flex-1">
          <Canvas key={env} project={project} env={environment} services={services} nodes={data.nodes} selected={route.service}
            onCreate={setCreating} />
          {route.service && (
            <ServicePanel key={route.service} project={name} env={env} name={route.service} tab={route.panel}
              siblings={services} onClose={() => navigate(projectPath(name, env), { keepScroll: true })} />
          )}
        </div>
      )}

      {(creating === 'image' || creating === 'git') && environment && (
        <CreateService kind={creating} project={name} env={env} onClose={() => setCreating(null)} onCreated={(svc) => {
          reload()
          navigate(servicePath(name, env, svc))
        }} />
      )}
      {creating === 'database' && environment && (
        <CreateDatabase project={name} env={env} taken={services.map((s) => s.name)} onClose={() => setCreating(null)} onCreated={(svc) => {
          reload()
          navigate(servicePath(name, env, svc, 'database'))
        }} />
      )}
      {creating === 'template' && environment && (
        <TemplateGallery project={name} env={env} onClose={() => setCreating(null)} onDeployed={reload} />
      )}
      {creating === 'compose' && environment && (
        <CreateStack project={name} env={env} onClose={() => setCreating(null)} onCreated={reload} />
      )}
      {exporting && <ExportEnvironment project={name} env={env} onClose={() => setExporting(false)} />}
      {newEnv && (
        <NewEnvironment project={project} from={environment && !environment.preview ? env : PRODUCTION} onClose={() => setNewEnv(false)}
          onCreated={(e) => {
            reload()
            navigate(projectPath(name, e))
          }} />
      )}
    </div>
  )
}

// EnvSwitcher picks the environment, Railway-style, from the top bar.
function EnvSwitcher({ project: p, current, services, nodes, onNew }: {
  project: Project
  current: string
  services: Service[]
  nodes: Node[]
  onNew: () => void
}) {
  const envs = p.environments ?? []
  const lasting = envs.filter((e) => !e.preview)
  const previews = envs.filter((e) => e.preview)
  const toneOf = (e: Environment) => worst(services.filter((s) => s.project === p.name && s.environment === e.name), nodes)?.tone
  const count = (e: Environment) => services.filter((s) => s.project === p.name && s.environment === e.name).length
  const cur = envs.find((e) => e.name === current)
  const row = (e: Environment, close: () => void) => {
    const tone = toneOf(e)
    return (
      <MenuItem key={e.name} active={e.name === current} onClick={() => { close(); navigate(projectPath(p.name, e.name)) }}
        hint={<span className="tabular-nums">{count(e)}</span>}>
        <span className="flex w-4 justify-center">{e.name === current ? <Icon name="check" className="size-3.5 text-accent-strong" /> : null}</span>
        {tone ? <StatusDot tone={tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
        <span className="truncate">{e.preview ? <>#{e.preview.pr} <span className="text-zinc-500">{e.preview.title}</span></> : e.name}</span>
      </MenuItem>
    )
  }
  return (
    <Menu button={(open) => (
      <button type="button" className={`flex h-8 items-center gap-2 rounded-lg border px-2.5 text-sm transition-colors ${open ? 'border-line-strong bg-raised' : 'border-line hover:border-line-strong hover:bg-raised'}`}>
        <span className={`size-2 rounded-full ${current === PRODUCTION ? 'bg-emerald-400' : cur?.preview ? 'bg-accent' : 'bg-sky-400'}`} />
        {cur?.preview ? <><Icon name="pr" className="size-3.5 text-accent-strong" />{current}</> : current}
        <Icon name="chevron" className="size-3.5 text-zinc-500" />
      </button>
    )}>
      {(close) => (
        <div className="w-72">
          <div className="px-2.5 pb-1 pt-1.5 text-[11px] font-medium uppercase tracking-wider text-zinc-500">Environments</div>
          {lasting.map((e) => row(e, close))}
          {previews.length > 0 && (
            <>
              <div className="mt-1 border-t border-line px-2.5 pb-1 pt-2 text-[11px] font-medium uppercase tracking-wider text-zinc-500">Pull request previews</div>
              {previews.map((e) => row(e, close))}
            </>
          )}
          <div className="my-1 border-t border-line" />
          <MenuItem onClick={() => { close(); onNew() }}><span className="flex w-4 justify-center"><Icon name="plus" className="size-3.5" /></span>New environment</MenuItem>
        </div>
      )}
    </Menu>
  )
}

// The canvas lays services out as cards on a dot grid. Cards can be dragged;
// where they are is kept in this browser, per environment.

const CARD_W = 264
const CARD_H = 112
const GRID = 22
const snap = (v: number) => Math.round(v / GRID) * GRID

type Pos = { x: number; y: number }

function useLayout(key: string, services: Service[]) {
  const storageKey = `slipway:layout:${key}`
  const [saved, setSaved] = useState<Record<string, Pos>>(() => {
    try {
      return JSON.parse(localStorage.getItem(storageKey) ?? '{}')
    } catch {
      return {}
    }
  })
  const positions = useMemo(() => {
    // Apps across the top, databases on a row below them, as people draw it.
    const out: Record<string, Pos> = {}
    const apps = services.filter((s) => kindOf(s).icon !== 'database')
    const dbs = services.filter((s) => kindOf(s).icon === 'database')
    apps.forEach((s, i) => (out[s.name] = { x: snap(88 + (i % 4) * 330), y: snap(88 + Math.floor(i / 4) * 220) }))
    const top = Math.ceil(apps.length / 4) * 220
    dbs.forEach((s, i) => (out[s.name] = { x: snap(88 + (i % 4) * 330), y: snap(88 + top + Math.floor(i / 4) * 220) }))
    for (const [k, v] of Object.entries(saved)) if (out[k]) out[k] = v
    return out
  }, [services, saved])
  const move = (name: string, p: Pos, persist: boolean) => {
    setSaved((s) => {
      const next = { ...s, [name]: p }
      if (persist) localStorage.setItem(storageKey, JSON.stringify(next))
      return next
    })
  }
  return { positions, move }
}

function Canvas({ project: p, env, services, nodes, selected, onCreate }: {
  project: Project
  env: Environment
  services: Service[]
  nodes: Node[]
  selected?: string
  onCreate: (kind: 'image' | 'git' | 'database' | 'compose' | 'template') => void
}) {
  const deploy = useCan('developer')
  const { positions, move } = useLayout(`${p.name}/${env.name}`, services)
  const drag = useRef<{ name: string; start: Pos; from: Pos; moved: boolean } | null>(null)
  const byName = new Map(services.map((s) => [s.name, s]))
  const edges = services.flatMap((s) => references(s).filter((t) => byName.has(t)).map((t) => ({ from: s.name, to: t })))
  const maxX = Math.max(0, ...Object.values(positions).map((q) => q.x)) + CARD_W + 400
  const maxY = Math.max(0, ...Object.values(positions).map((q) => q.y)) + CARD_H + 300

  const down = (e: ReactPointerEvent, name: string) => {
    if (e.button !== 0) return
    ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
    drag.current = { name, start: { x: e.clientX, y: e.clientY }, from: positions[name], moved: false }
  }
  const moveTo = (e: ReactPointerEvent, persist: boolean) => {
    const d = drag.current
    if (!d) return
    const dx = e.clientX - d.start.x
    const dy = e.clientY - d.start.y
    if (!d.moved && Math.hypot(dx, dy) < 4) return
    d.moved = true
    move(d.name, { x: Math.max(0, snap(d.from.x + dx)), y: Math.max(0, snap(d.from.y + dy)) }, persist)
  }
  const up = (e: ReactPointerEvent) => {
    const d = drag.current
    drag.current = null
    if (!d) return
    if (d.moved) moveTo({ ...e, clientX: e.clientX, clientY: e.clientY } as ReactPointerEvent, true)
    else navigate(servicePath(p.name, env.name, d.name), { keepScroll: true })
  }

  return (
    <div className="dot-grid absolute inset-0 overflow-auto">
      {env.preview && <PreviewBanner project={p.name} env={env} />}
      {!env.preview && <StackList project={p.name} env={env.name} />}
      {services.length === 0 ? (
        <div className="flex h-full items-center justify-center p-6">
          <div className="pop-in w-full max-w-md rounded-2xl border border-line bg-panel/90 p-8 text-center shadow-2xl shadow-black/50 backdrop-blur">
            <div className="mx-auto grid size-12 place-items-center rounded-xl bg-accent/10 text-accent-strong ring-1 ring-accent/30"><Icon name="rocket" className="size-6" /></div>
            <h2 className="mt-4 text-lg font-semibold">{deploy ? `Deploy something to ${env.name}` : `Nothing runs in ${env.name} yet`}</h2>
            {deploy && <>
            <p className="mt-1 text-sm text-zinc-400">Start from a repository, with or without a Dockerfile, any image, a database, or a ready-made app.</p>
            <div className="mt-6 flex justify-center gap-2">
              <Button variant="accent" onClick={() => onCreate('git')}><Icon name="git" /> Git repository</Button>
              <Button onClick={() => onCreate('image')}><Icon name="box" /> Docker image</Button>
              <Button onClick={() => onCreate('database')}><Icon name="database" /> Database</Button>
            </div>
            <div className="mt-4 flex justify-center gap-4 text-xs text-zinc-500">
              <button type="button" onClick={() => onCreate('template')} className="underline-offset-2 hover:text-zinc-300 hover:underline">
                Deploy an app from a template
              </button>
              <button type="button" onClick={() => onCreate('compose')} className="underline-offset-2 hover:text-zinc-300 hover:underline">
                Or a Compose file
              </button>
            </div>
            </>}
          </div>
        </div>
      ) : (
        <div className="relative" style={{ width: maxX, height: maxY, minWidth: '100%', minHeight: '100%' }}>
          <svg className="pointer-events-none absolute inset-0 size-full" aria-hidden>
            {edges.map(({ from, to }) => {
              const a = positions[from]
              const b = positions[to]
              const x1 = a.x + CARD_W / 2
              const y1 = a.y + CARD_H / 2
              const x2 = b.x + CARD_W / 2
              const y2 = b.y + CARD_H / 2
              const vertical = Math.abs(y2 - y1) > Math.abs(x2 - x1)
              const path = vertical
                ? `M ${x1} ${y1} C ${x1} ${(y1 + y2) / 2}, ${x2} ${(y1 + y2) / 2}, ${x2} ${y2}`
                : `M ${x1} ${y1} C ${(x1 + x2) / 2} ${y1}, ${(x1 + x2) / 2} ${y2}, ${x2} ${y2}`
              const hot = selected === from || selected === to
              return (
                <path key={`${from}>${to}`} d={path} fill="none" strokeWidth={hot ? 1.75 : 1.25} strokeDasharray="5 5"
                  className={hot ? 'stroke-accent' : 'stroke-zinc-600'} />
              )
            })}
          </svg>
          {services.map((s) => (
            <ServiceCard key={s.id} service={s} node={s.node_id ? nodes.find((n) => n.id === s.node_id) : undefined}
              pos={positions[s.name]} selected={selected === s.name}
              onPointerDown={(e) => down(e, s.name)} onPointerMove={(e) => moveTo(e, false)} onPointerUp={up} />
          ))}
        </div>
      )}
    </div>
  )
}

function ServiceCard({ service: s, node, pos, selected, ...handlers }: {
  service: Service
  node?: Node
  pos: Pos
  selected: boolean
  onPointerDown: (e: ReactPointerEvent) => void
  onPointerMove: (e: ReactPointerEvent) => void
  onPointerUp: (e: ReactPointerEvent) => void
}) {
  const h = healthOf(s, node ? [node] : [])
  const k = kindOf(s)
  const host = s.domains[0]?.host
  const volumes = s.spec.volumes ?? []
  return (
    <div className="absolute select-none" style={{ left: pos.x, top: pos.y, width: CARD_W }}>
      <div role="button" tabIndex={0} aria-label={`${s.name}: ${h.label}`} {...handlers}
        onKeyDown={(e) => e.key === 'Enter' && navigate(servicePath(s.project, s.environment, s.name), { keepScroll: true })}
        style={{ height: CARD_H }}
        className={`flex cursor-pointer flex-col justify-between rounded-xl border bg-panel p-4 shadow-xl shadow-black/40 transition-[border-color,box-shadow] active:cursor-grabbing ${selected ? 'border-accent shadow-accent/10 ring-1 ring-accent/50' : 'border-line-strong hover:border-zinc-500'}`}>
        <div className="flex items-center gap-3">
          <span className={`grid size-9 place-items-center rounded-lg ring-1 ${k.tint}`}><Icon name={k.icon} className="size-[18px]" /></span>
          <div className="min-w-0">
            <div className="truncate font-semibold leading-tight">{s.name}</div>
            <div className="truncate font-mono text-[11px] text-zinc-500">{host ?? (s.git ? s.git.repository.replace(/^https:\/\/(github\.com\/)?/, '').replace(/\.git$/, '') : s.spec.image || 'no image yet')}</div>
          </div>
        </div>
        <div className="flex items-center justify-between gap-3 text-xs">
          <Status tone={h.tone}>{h.short ?? h.label}</Status>
          <span className="flex shrink-0 items-center gap-2 text-zinc-500">
            {s.replicas > 1 && (
              <span title={`${s.replicas} replicas`} className="text-[11px]">
                {s.replicas} replicas · {(s.replica_status ?? []).filter((r) => r.status?.state === 'running').length}/{s.replicas} running
              </span>
            )}
            {s.stack && <span title={`Made by the Compose stack ${s.stack}`} className="flex items-center gap-1 font-mono text-[11px]"><Icon name="layers" className="size-3" />{s.stack}</span>}
            {s.maintenance?.enabled ? <Pill tone="warn">Maintenance</Pill> : <Time iso={s.updated_at} />}
          </span>
        </div>
      </div>
      {volumes.map((v) => (
        <div key={v.name} className="flex flex-col items-center">
          <span className="h-3 w-px bg-line-strong" />
          <span className="flex max-w-full items-center gap-1.5 rounded-lg border border-line-strong bg-panel px-2.5 py-1 font-mono text-[11px] text-zinc-400 shadow-lg shadow-black/30">
            <Icon name="disk" className="size-3.5 text-zinc-500" /><span className="truncate">{v.name}</span>
          </span>
        </div>
      ))}
    </div>
  )
}

function PreviewBanner({ project, env }: { project: string; env: Environment }) {
  const p = env.preview!
  const [remove, setRemove] = useState(false)
  const deploy = useCan('developer')
  return (
    <div className="sticky left-0 top-0 z-10 p-4">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border border-accent/40 bg-panel/90 px-4 py-3 text-sm shadow-xl shadow-black/40 backdrop-blur">
        <span className="grid size-8 place-items-center rounded-lg bg-accent/15 text-accent-strong"><Icon name="pr" /></span>
        <div className="min-w-0">
          <div className="truncate">
            {p.url ? <a href={p.url} target="_blank" rel="noreferrer" className="font-medium hover:underline">Pull request #{p.pr}</a> : <span className="font-medium">Pull request #{p.pr}</span>}
            {p.title && <span className="text-zinc-400"> · {p.title}</span>}
          </div>
          <div className="truncate text-xs text-zinc-500">
            <span className="font-mono">{p.branch}@{shortCommit(p.commit)}</span>{p.author && <> by {p.author}</>} · without production's secrets · removed <Time iso={p.expires_at} /> unless pushed to
          </div>
        </div>
        {deploy && <Button size="sm" variant="ghost" className="ml-auto" onClick={() => setRemove(true)}>Remove preview</Button>}
      </div>
      {remove && (
        <Confirm title={`Remove preview ${env.name}?`} danger confirm="Remove preview"
          body={<>Its services and volumes are deleted, and its pull request comment says so. The next push to pull request #{p.pr} makes it again.</>}
          onConfirm={async () => {
            await api.removePreview(project, env.name)
            navigate(projectPath(project))
          }}
          onClose={() => setRemove(false)} />
      )}
    </div>
  )
}

const nameRe = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

function CreateService({ kind, project, env, onClose, onCreated }: {
  kind: 'image' | 'git'
  project: string
  env: string
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const [source, setSource] = useState('')
  const [branch, setBranch] = useState('main')
  const [name, setName] = useState('')
  const [named, setNamed] = useState(false)
  const [port, setPort] = useState('')
  const [domain, setDomain] = useState('')
  const [folder, setFolder] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  // The name follows the source until it is typed.
  const guess = (src: string) => {
    // The last part of a path or URL, without a tag, digest or .git.
    const last = (src.trim().replace(/\/+$/, '').split('/').at(-1) ?? '').replace(/[:@].*$/, '').replace(/\.git$/, '')
    return last.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 63)
  }
  const onSource = (v: string) => {
    setSource(v)
    if (!named) setName(guess(kind === 'image' ? v.replace(/:[^/]*$/, '') : v))
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (!nameRe.test(name)) return setError('Give the service a name: lowercase letters, digits and dashes.')
    const p = port ? Number(port) : undefined
    if (port && (!Number.isInteger(p) || p! < 1 || p! > 65535)) return setError(`${port} is not a port.`)
    const keep = cleanFolder(folder)
    if (folder.trim() && !keep) return setError(`${folder.trim()} is not a folder to keep. Give its full path, such as /data.`)
    setBusy(true)
    try {
      await api.putService(project, env, name, {
        name,
        image: kind === 'image' ? source.trim() : '',
        git: kind === 'git' ? { repository: source.trim(), branch: branch.trim() || 'main' } : undefined,
        domains: cleanHost(domain) ? [{ host: cleanHost(domain), port: p }] : undefined,
        health: p && !cleanHost(domain) ? { port: p } : undefined,
        volumes: keep ? [{ name: folderName(name, keep, []), path: keep }] : undefined,
      })
      onClose()
      onCreated(name)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }

  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name={kind === 'git' ? 'git' : 'box'} className="size-5 text-zinc-400" />{kind === 'git' ? 'Deploy a git repository' : 'Deploy a Docker image'}</span>} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        {kind === 'git' ? (
          <>
            <RepoPicker selected={source} onPick={(r) => { onSource(r.url); setBranch(r.default_branch || 'main') }} />
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <Field label="Repository" hint="Slipway builds it on a builder server, from its Dockerfile or, without one, by detecting the language; then again on every push to the branch. Apps without a Dockerfile get PORT=80.">
                <Input mono value={source} onChange={(e) => onSource(e.target.value)} placeholder="https://github.com/you/app" />
              </Field>
              <Field label="Branch"><Input mono value={branch} onChange={(e) => setBranch(e.target.value)} /></Field>
            </div>
          </>
        ) : (
          <Field label="Image">
            <Input mono value={source} onChange={(e) => onSource(e.target.value)} placeholder="ghcr.io/you/app:1.0 or nginx:1.27" autoFocus />
          </Field>
        )}
        <Field label="Service name" hint={<>Others in {env} reach it at <span className="font-mono text-zinc-400">{name || 'name'}{env === PRODUCTION ? '' : '.' + env}.{project}.internal</span>.</>}>
          <Input mono value={name} onChange={(e) => { setNamed(true); setName(e.target.value.toLowerCase()) }} placeholder="web" />
        </Field>
        <div className="grid gap-3 sm:grid-cols-[1fr_7rem]">
          <div className="space-y-1.5">
            <Field label="Public domain (optional)" hint={domainHint(domain)}>
              <Input mono value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="app.example.com" />
            </Field>
            {!domain && <FreeAddress project={project} env={env} name={nameRe.test(name) ? name : ''} onPick={setDomain} />}
          </div>
          <Field label="App port"><Input mono value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))} placeholder="80" inputMode="numeric" /></Field>
        </div>
        <Field label="Folder to keep (optional)" hint="If the app saves files, such as uploads or a SQLite database, give their folder. Everything else is replaced at each deploy.">
          <Input mono value={folder} onChange={(e) => setFolder(e.target.value)} placeholder="/data" />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-2 pt-2">
          <span className="text-xs text-zinc-500">Add variables and secrets once it exists.</span>
          <div className="flex gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button variant="accent" type="submit" busy={busy} disabled={!source.trim()}><Icon name="rocket" /> Deploy</Button>
          </div>
        </div>
      </form>
    </Modal>
  )
}

const envNameRe = /^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$/

function NewEnvironment({ project: p, from: initialFrom, onClose, onCreated }: {
  project: Project
  from: string
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const [name, setName] = useState('')
  const [from, setFrom] = useState(initialFrom)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notes, setNotes] = useState<string[] | null>(null)
  const lasting = (p.environments ?? []).filter((e) => !e.preview)
  const valid = envNameRe.test(name) && !/^pr-\d+/.test(name)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!valid) return setError('Lowercase letters, digits and dashes, at most 20; pr-N names are kept for previews.')
    setBusy(true)
    setError('')
    try {
      const out = await api.createEnvironment(p.name, name, from)
      if (out.notes?.length) setNotes(out.notes)
      else {
        onClose()
        onCreated(name)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (notes) {
    return (
      <Modal title={`${name} is ready`} onClose={() => { onClose(); onCreated(name) }}>
        <div className="space-y-4">
          <ul className="space-y-2 text-sm text-zinc-300">
            {notes.map((n) => <li key={n} className="flex gap-2"><Icon name="check" className="mt-0.5 size-4 text-zinc-500" />{n}</li>)}
          </ul>
          <div className="flex justify-end"><Button variant="accent" onClick={() => { onClose(); onCreated(name) }}>Open {name}</Button></div>
        </div>
      </Modal>
    )
  }
  return (
    <Modal title={`New environment in ${p.name}`} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Name"><Input mono value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="staging" autoFocus /></Field>
        <Field label="Start from">
          <div className="grid gap-2">
            {[...lasting.map((e) => e.name), ''].map((f) => (
              <label key={f || 'empty'} className={`flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5 text-sm ${from === f ? 'border-accent/60 bg-accent/5' : 'border-line hover:border-line-strong'}`}>
                <input type="radio" name="from" className="mt-1 accent-[var(--color-accent)]" checked={from === f} onChange={() => setFrom(f)} />
                <span>
                  <span className="block text-zinc-100">{f ? `A copy of ${f}` : 'Empty'}</span>
                  <span className="block text-xs text-zinc-500">{f ? 'Services and variables, built fresh. Secrets, domains and host ports stay behind.' : 'Add services to it yourself.'}</span>
                </span>
              </label>
            ))}
          </div>
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!name}>Create environment</Button>
        </div>
      </form>
    </Modal>
  )
}

// sensitive matches variable names that usually hold credentials.
const sensitive = /PASSWORD|SECRET|TOKEN|API_?KEY|PRIVATE|DATABASE_URL|DSN|CREDENTIALS/i

function ProjectSettings({ project: p, env, services, nodes, onNewEnv }: {
  project: Project
  env: string
  services: Service[]
  nodes: Node[]
  onNewEnv: () => void
}) {
  const [removeEnv, setRemoveEnv] = useState<Environment | null>(null)
  const [removeProject, setRemoveProject] = useState(false)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const mine = services.filter((s) => s.project === p.name)
  // Lasting environments first, then previews.
  const envs = [...(p.environments ?? []).filter((e) => !e.preview), ...(p.environments ?? []).filter((e) => e.preview)]
  const settings = p.previews
  const base = settings?.base || PRODUCTION
  const leaks = mine.filter((s) => s.environment === base).flatMap((s) =>
    Object.entries(s.spec.env ?? {}).filter(([k, v]) => sensitive.test(k) && !v.includes('${{')).map(([k]) => `${s.name}.${k}`))

  useEffect(() => window.scrollTo(0, 0), [])

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto max-w-3xl space-y-6 px-8 py-10">
        <Card title="Environments" actions={deploy && <Button size="sm" onClick={onNewEnv}><Icon name="plus" className="size-3.5" /> New environment</Button>}>
          <ul className="divide-y divide-line">
            {envs.map((e) => {
              const list = mine.filter((s) => s.environment === e.name)
              const h = worst(list, nodes)
              return (
                <li key={e.name} className="flex items-center gap-4 px-5 py-3 text-sm">
                  {h ? <StatusDot tone={h.tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
                  <Link to={projectPath(p.name, e.name)} className="font-medium hover:underline">{e.name}</Link>
                  {e.preview && <Pill tone="accent"><Icon name="pr" className="size-3" />#{e.preview.pr}</Pill>}
                  {e.name === env && <span className="text-xs text-zinc-500">you are here</span>}
                  <span className="ml-auto text-xs text-zinc-500">{plural(list.length, 'service')} · <Time iso={e.created_at} /></span>
                  {deploy && e.name !== PRODUCTION && <Button size="sm" variant="ghost" onClick={() => setRemoveEnv(e)}>Remove</Button>}
                </li>
              )
            })}
          </ul>
        </Card>

        <Card title="Pull request previews" actions={settings ? <Pill tone="ok">on</Pill> : <Pill>off</Pill>}>
          <div className="space-y-4 px-5 py-4 text-sm">
            {settings ? (
              <>
                <dl className="grid grid-cols-2 gap-x-6 gap-y-3 sm:grid-cols-4">
                  <div><dt className="text-xs text-zinc-500">Copies</dt><dd>{base}</dd></div>
                  <div><dt className="text-xs text-zinc-500">Domain</dt><dd className="truncate font-mono text-xs leading-5">*.{settings.domain}</dd></div>
                  <div><dt className="text-xs text-zinc-500">At most</dt><dd>{settings.max} at once</dd></div>
                  <div><dt className="text-xs text-zinc-500">Removed after</dt><dd>{Math.round(settings.ttl_seconds / 3600)}h without a push</dd></div>
                </dl>
                <p className="text-zinc-400">
                  Each pull request into a git service's branch gets an environment <Code>pr-N</Code>: a copy of {base} without its secrets,
                  at <span className="font-mono text-xs text-zinc-300">&lt;service&gt;-{p.name}-pr-N.{settings.domain}</span>.
                </p>
                {leaks.length > 0 && (
                  <div role="note" className="rounded-lg border border-amber-900 bg-amber-950/30 px-4 py-3 text-amber-200">
                    Previews copy {base}'s plain variables, including <span className="font-mono text-xs">{leaks.slice(0, 3).join(', ')}</span>
                    {leaks.length > 3 && ` and ${leaks.length - 3} more`}. Make credentials secrets (lock icon in a service's Variables) so previews never get them.
                  </div>
                )}
              </>
            ) : (
              <div className="flex flex-wrap items-center justify-between gap-3">
                <p className="text-zinc-400">Give each pull request its own copy of {p.name}, built from its branch.</p>
                <div className="flex items-center gap-1 rounded-lg border border-line bg-canvas py-1 pl-3 pr-1 font-mono text-xs text-zinc-300">
                  slip previews enable --project {p.name} --domain preview.example.com
                  <CopyButton text={`slip previews enable --project ${p.name} --domain preview.example.com`} />
                </div>
              </div>
            )}
          </div>
        </Card>

        <RulesCard project={p.name} title="Alerts" />

        {admin && (
          <Card title="Danger zone" className="border-rose-950">
            <div className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 text-sm">
              <div>
                <div className="font-medium">Delete {p.name}</div>
                <div className="text-zinc-500">Only a project without services can be deleted.</div>
              </div>
              <Button variant="danger" disabled={mine.length > 0} onClick={() => setRemoveProject(true)}><Icon name="trash" /> Delete project</Button>
            </div>
          </Card>
        )}
      </div>

      {removeEnv && (
        <Confirm title={`Remove ${p.name}/${removeEnv.name}?`} danger confirm={`Remove ${removeEnv.name}`}
          body={<>Its {plural(mine.filter((s) => s.environment === removeEnv.name).length, 'service')} stop and are removed. {removeEnv.preview ? 'Its volumes are deleted.' : 'Their volumes stay on their servers.'} Production is not touched.</>}
          onConfirm={async () => {
            if (removeEnv.preview) await api.removePreview(p.name, removeEnv.name)
            else await api.deleteEnvironment(p.name, removeEnv.name)
            if (removeEnv.name === env) navigate(projectPath(p.name, PRODUCTION, '/settings'))
          }}
          onClose={() => setRemoveEnv(null)} />
      )}
      {removeProject && (
        <Confirm title={`Delete ${p.name}?`} danger confirm="Delete project" body={<>The project and its environments are deleted.</>}
          onConfirm={async () => {
            await api.deleteProject(p.name)
            navigate('/')
          }}
          onClose={() => setRemoveProject(false)} />
      )}
    </div>
  )
}
