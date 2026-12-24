import { useEffect, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type Engine, type Environment, type Node, type Project, type Service } from '../api'
import { RulesCard } from './AlertRules'
import { ServiceTile } from '../logos'
import { PreviewsCard } from './Previews'
import { plural, useCluster, worst } from '../cluster'
import { Link, marketPath, navigate, projectPath, servicePath, type Route } from '../router'
import { Button, Card, Confirm, ErrorNote, Field, Icon, Input, Loading, Menu, MenuItem, Modal, Pill, StatusDot, Tabs, Time, shortCommit, toast } from '../ui'
import { Canvas } from './Canvas'
import { PullsAs } from './Registries'
import { CreateBox, engineOf, ImageVersions, type Creating } from './Create'
import { CreateDatabase } from './Database'
import { cleanHost, domainHint, FreeAddress } from './AddDomain'
import { cleanFolder, folderName } from './ServiceEditors'
import { RepoPicker } from './GitHub'
import { SharedCard } from './Shared'
import { ChangesBar, openReview, ReviewCard } from './Changes'
import { CopyChanges } from './CopyChanges'
import { ServicePanel } from './ServicePanel'
import { ProjectLogs, ProjectMetrics } from './Observe'
import { AuditLog } from './Audit'
import { Timeline } from './Timeline'
import { SaveTemplate, TemplateCard } from './SaveTemplate'
import { CreateStack, ExportEnvironment } from './Stacks'
import { useCan } from '../me'

type ProjectRoute = Extract<Route, { page: 'project' }>

export function ProjectPage({ route }: { route: ProjectRoute }) {
  const { data, error, reload } = useCluster()
  const [creating, setCreating] = useState<Creating | null>(null)
  const [newEnv, setNewEnv] = useState(false)
  const [rawAudit, setRawAudit] = useState(false)
  const [exporting, setExporting] = useState(false)
  const [copying, setCopying] = useState(false)
  const [saving, setSaving] = useState(false)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const { project: name, env } = route
  // An app of the marketplace has its own page, which knows where it goes.
  const create = (c: Creating) => c.kind === 'template' ? navigate(marketPath(c.template, `${name}/${env}`)) : setCreating(c)
  // The C key opens it from anywhere in the project.
  useEffect(() => {
    const on = () => deploy && setCreating((c) => c ?? { kind: 'search' })
    window.addEventListener('slipway:create', on)
    return () => window.removeEventListener('slipway:create', on)
  }, [deploy])

  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <Loading className="p-10" />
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
      <header className="relative z-30 flex shrink-0 flex-wrap items-center gap-x-2 border-b border-line bg-panel px-4 sm:h-14 sm:flex-nowrap">
        <Link to="/" className="hidden text-sm text-zinc-400 hover:text-zinc-100 sm:block">Projects</Link>
        <span className="hidden text-zinc-500 sm:block">/</span>
        <span className="truncate text-sm font-semibold">{project.name}</span>
        <span className="text-zinc-500">/</span>
        <EnvSwitcher project={project} current={env} services={data.services} nodes={data.nodes} onNew={() => setNewEnv(true)} onCopy={deploy ? () => setCopying(true) : undefined} />
        <Tabs className={`${route.service ? 'max-sm:hidden' : ''} order-last -mx-3 h-10 w-full max-sm:justify-between max-sm:[&>button]:px-2.5 sm:order-none sm:mx-0 sm:ml-4 sm:h-full sm:w-auto`} value={route.tab}
          onChange={(t) => navigate(projectPath(name, env, t === 'canvas' ? '' : '/' + t))}
          tabs={[{ id: 'canvas', label: 'Architecture' }, { id: 'logs', label: 'Logs' }, { id: 'metrics', label: 'Metrics' }, { id: 'activity', label: 'Activity' }, { id: 'settings', label: 'Settings' }]} />
        <div className="ml-auto flex h-12 items-center gap-2 sm:h-auto">
          {deploy && environment && (
            <Button variant="accent" title="Add a service (C)" onClick={() => setCreating({ kind: 'search' })}><Icon name="plus" /> Create</Button>
          )}
        </div>
      </header>

      {deploy && environment && <ChangesBar key={env} project={name} env={env} services={services} onChanged={reload} />}

      {!environment ? (
        <div className="p-10 text-zinc-400">
          {project.name} has no environment {env}. <Link to={projectPath(name)} className="text-zinc-100 underline">Go to production</Link>.
        </div>
      ) : route.tab === 'logs' ? (
        <div className="min-h-0 flex-1"><ProjectLogs key={env} project={name} env={env} services={services} /></div>
      ) : route.tab === 'metrics' ? (
        <div className="min-h-0 flex-1 overflow-y-auto"><ProjectMetrics key={env} project={name} env={env} services={services} /></div>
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
        <ProjectSettings project={project} env={env} services={data.services} nodes={data.nodes} onNewEnv={() => setNewEnv(true)} onChanged={reload} />
      ) : (
        <div className="relative min-h-0 flex-1">
          <Canvas key={env} project={project} env={environment} services={services} nodes={data.nodes} selected={route.service}
            banner={environment.preview && <PreviewBanner project={name} env={environment} />} onCreate={(kind) => create({ kind })} />
          {route.service && (
            <ServicePanel key={route.service} project={name} env={env} name={route.service} tab={route.panel}
              siblings={services} onClose={() => navigate(projectPath(name, env), { keepScroll: true })} />
          )}
        </div>
      )}

      {creating?.kind === 'search' && environment && (
        <CreateBox env={env} onPick={create} onClose={() => setCreating(null)}
          onNewEnv={() => { setCreating(null); setNewEnv(true) }} onExport={() => { setCreating(null); setExporting(true) }}
          onSave={services.length > 0 && !environment.preview ? () => { setCreating(null); setSaving(true) } : undefined} project={name} />
      )}
      {(creating?.kind === 'image' || creating?.kind === 'git') && environment && (
        <CreateService kind={creating.kind} initial={creating} onDatabase={(engine) => setCreating({ kind: 'database', engine })} project={name} env={env} nodes={data.nodes} onClose={() => setCreating(null)} onCreated={(svc) => {
          reload()
          navigate(servicePath(name, env, svc))
        }} />
      )}
      {creating?.kind === 'database' && environment && (
        <CreateDatabase initial={creating.engine} project={name} env={env} taken={services.map((s) => s.name)} onClose={() => setCreating(null)} onCreated={(svc) => {
          reload()
          navigate(servicePath(name, env, svc, 'database'))
        }} />
      )}
      {creating?.kind === 'compose' && environment && (
        <CreateStack project={name} env={env} onClose={() => setCreating(null)} onCreated={reload} />
      )}
      {saving && <SaveTemplate project={name} env={env} onClose={() => setSaving(false)} />}
      {exporting && <ExportEnvironment project={name} env={env} onClose={() => setExporting(false)} />}
      {copying && (
        <CopyChanges project={project} current={env} services={data.services.filter((s) => s.project === name)} onClose={() => setCopying(false)}
          onCopied={(from, to, review) => {
            setCopying(false)
            reload()
            navigate(projectPath(name, to))
            if (review) openReview(name, to, `Copied from ${from}`)
          }} />
      )}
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
function EnvSwitcher({ project: p, current, services, nodes, onNew, onCopy }: {
  project: Project
  current: string
  services: Service[]
  nodes: Node[]
  onNew: () => void
  onCopy?: () => void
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
      <button type="button" aria-label={`Environment ${current}`} aria-expanded={open}
        className={`flex h-8 items-center gap-2 rounded-lg border px-2.5 text-sm transition-colors ${open ? 'border-line-strong bg-raised' : 'border-line hover:border-line-strong hover:bg-raised'}`}>
        {cur && <StatusDot tone={toneOf(cur) ?? 'idle'} />}
        {cur?.preview ? <><Icon name="pr" className="size-3.5 text-accent-strong" />{current}</> : current}
        <Icon name="chevron" className="size-3.5 text-zinc-500" />
      </button>
    )}>
      {(close) => (
        <div className="w-72">
          <div className="px-2.5 pb-1 pt-1.5 text-xs text-zinc-500">Environments</div>
          {lasting.map((e) => row(e, close))}
          {previews.length > 0 && (
            <>
              <div className="mt-1 border-t border-line px-2.5 pb-1 pt-2 text-xs text-zinc-500">Pull request previews</div>
              {previews.map((e) => row(e, close))}
            </>
          )}
          <div className="my-1 border-t border-line" />
          <MenuItem onClick={() => { close(); onNew() }}><span className="flex w-4 justify-center"><Icon name="plus" className="size-3.5" /></span>New environment</MenuItem>
          {onCopy && lasting.length > 1 && <MenuItem onClick={() => { close(); onCopy() }}><span className="flex w-4 justify-center"><Icon name="copy" className="size-3.5" /></span>Copy changes to another environment</MenuItem>}
        </div>
      )}
    </Menu>
  )
}

function PreviewBanner({ project, env }: { project: string; env: Environment }) {
  const p = env.preview!
  const [remove, setRemove] = useState(false)
  const deploy = useCan('developer')
  return (
    <div className="absolute inset-x-0 top-0 z-10 cursor-default p-4 max-sm:static">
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

// guess names a service after the last part of its image or repository,
// without a tag, digest or .git.
function guess(kind: 'image' | 'git', src: string): string {
  const s = kind === 'image' ? src.replace(/:[^/]*$/, '') : src
  const last = (s.trim().replace(/\/+$/, '').split('/').at(-1) ?? '').replace(/[:@].*$/, '').replace(/\.git$/, '')
  return last.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 63).replace(/-+$/, '')
}

function CreateService({ kind, initial, project, env, nodes, onDatabase, onClose, onCreated }: {
  onDatabase: (engine: Engine) => void
  kind: 'image' | 'git'
  initial: Creating
  project: string
  env: string
  nodes: Node[]
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const [source, setSource] = useState(initial.source ?? '')
  const [branch, setBranch] = useState(initial.branch ?? 'main')
  const [name, setName] = useState(() => guess(kind, initial.source ?? ''))
  const [named, setNamed] = useState(false)
  // Slipway hears of pushes only to repositories that are yours.
  const foreign = !!initial.foreign && (kind === 'git' ? source : source.split(':')[0]) === initial.source
  const engine = kind === 'image' ? engineOf(source) : undefined
  const [port, setPort] = useState('')
  const [domain, setDomain] = useState('')
  const [folder, setFolder] = useState('')
  const [more, setMore] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  // The first app from git also picks the server that builds.
  const admin = useCan('admin')
  const noBuilder = kind === 'git' && !nodes.some((n) => n.builder)
  const able = nodes.filter((n) => n.connected)
  const [picked, setBuilder] = useState('')
  const builder = picked || able[0]?.id || ''

  // The name follows the source until it is typed.
  const onSource = (v: string) => {
    setSource(v)
    if (!named) setName(guess(kind, v))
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
      if (noBuilder) await api.setBuilder(builder, {})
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
            {!initial.source && <RepoPicker selected={source} onPick={(r) => { onSource(r.url); setBranch(r.default_branch || 'main') }} />}
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <Field label="Repository">
                <Input mono value={source} onChange={(e) => onSource(e.target.value)} placeholder="https://github.com/you/app" />
              </Field>
              <Field label="Branch"><Input mono value={branch} onChange={(e) => setBranch(e.target.value)} /></Field>
            </div>
            <p className="-mt-2 text-xs text-zinc-500">Built from its Dockerfile, or without one by detecting the language{foreign ? '. This is someone else’s repository, so you run their code. It does not update by itself: press Deploy to get a newer version.' : ', and again on every push.'}</p>
          </>
        ) : (
          <>
            <Field label="Image">
              <Input mono value={source} onChange={(e) => onSource(e.target.value)} placeholder="ghcr.io/you/app:1.0 or nginx:1.27" autoFocus />
            </Field>
            <ImageVersions image={source} onPick={onSource} />
            <PullsAs image={source} />
            {engine ? (
              <p role="note" className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line-strong bg-raised px-3.5 py-2.5 text-sm text-zinc-300">
                Slipway can run {engine.label} for you, with passwords, storage and backups.
                <Button size="sm" onClick={() => onDatabase(engine.id)}>Use that</Button>
              </p>
            ) : foreign && <p className="text-xs text-amber-300/90">Anyone can upload an image under any name. Check that {source.split('/')[0]} is who you expect.</p>}
          </>
        )}
        <Field label="Service name" hint={<>Your other services reach it at <span className="font-mono text-zinc-400">{name || 'name'}{env === PRODUCTION ? '' : '.' + env}.{project}.internal</span></>}>
          <Input mono value={name} onChange={(e) => { setNamed(true); setName(e.target.value.toLowerCase()) }} placeholder="web" />
        </Field>
        <div className="grid gap-3 sm:grid-cols-[1fr_7rem]">
          <div className="space-y-1.5">
            <Field label="Public domain (optional)" hint={domainHint(domain)}>
              <Input mono value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="app.example.com" />
            </Field>
            {!domain && <FreeAddress project={project} env={env} name={nameRe.test(name) ? name : ''} onPick={setDomain} />}
          </div>
          <Field label="App port" ><Input mono value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))} placeholder="80" inputMode="numeric" /></Field>
        </div>
        {more ? (
          <Field label="Folder to keep" hint="If the app saves files, such as uploads or a SQLite database, give their folder. Everything else is replaced at each deploy.">
            <Input mono autoFocus value={folder} onChange={(e) => setFolder(e.target.value)} placeholder="/data" />
          </Field>
        ) : (
          <button type="button" onClick={() => setMore(true)} className="flex items-center gap-1.5 text-sm text-zinc-400 hover:text-zinc-100">
            <Icon name="plus" className="size-3.5" /> Keep files the app saves, such as uploads
          </button>
        )}
        {noBuilder && (nodes.length === 0 ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">There is no server to build and run it yet. <Link to="/servers" className="underline">Add a server</Link> first.</p>
        ) : !admin ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">No server builds apps yet. Ask an admin to choose one on the Servers page.</p>
        ) : able.length === 0 ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">Building needs a connected server, and none is connected right now. <Link to="/servers" className="underline">See your servers</Link>.</p>
        ) : able.length === 1 ? (
          <p className="text-xs text-zinc-500">It is built on <span className="text-zinc-300">{able[0].hostname}</span>, using at most half of it. You can change that on the server’s own page.</p>
        ) : (
          <Field label="Server that builds" hint="It builds this and later apps from git, using at most half of itself. You can change that on the server’s own page.">
            <select value={builder} onChange={(e) => setBuilder(e.target.value)} className="h-9 w-full rounded-lg border border-line-strong bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none">
              {able.map((n) => <option key={n.id} value={n.id}>{n.hostname}</option>)}
            </select>
          </Field>
        ))}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-2 pt-2">
          <span className="text-xs text-zinc-500">You can add variables next.</span>
          <div className="flex gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button variant="accent" type="submit" busy={busy} disabled={!source.trim() || (noBuilder && (!admin || !builder))}><Icon name="rocket" /> Deploy</Button>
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

function ProjectSettings({ project: p, env, services, nodes, onNewEnv, onChanged }: {
  project: Project
  env: string
  services: Service[]
  nodes: Node[]
  onNewEnv: () => void
  onChanged: () => void
}) {
  const [removeEnv, setRemoveEnv] = useState<Environment | null>(null)
  const [removeProject, setRemoveProject] = useState(false)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const mine = services.filter((s) => s.project === p.name)
  // Lasting environments first, then previews.
  const envs = [...(p.environments ?? []).filter((e) => !e.preview), ...(p.environments ?? []).filter((e) => e.preview)]
  const here = envs.find((e) => e.name === env)
  // Previews go too, and are not counted: they come and go by themselves.
  const lasting = mine.filter((s) => !s.preview).length

  useEffect(() => {
    // Braces: newer browsers return a promise here, which is no cleanup.
    window.scrollTo(0, 0)
  }, [])

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto max-w-3xl space-y-6 px-4 py-6 sm:px-8 sm:py-10">
        <Card title="Environments" actions={deploy && <Button size="sm" onClick={onNewEnv}><Icon name="plus" className="size-3.5" /> New environment</Button>}>
          <ul className="divide-y divide-line">
            {envs.map((e) => {
              const list = mine.filter((s) => s.environment === e.name)
              const h = worst(list, nodes)
              return (
                <li key={e.name} className="flex items-center gap-x-4 gap-y-0.5 px-5 py-3 text-sm max-sm:flex-wrap">
                  {h ? <StatusDot tone={h.tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
                  <Link to={projectPath(p.name, e.name)} className="font-medium hover:underline">{e.name}</Link>
                  {e.preview && <Pill tone="accent"><Icon name="pr" className="size-3" />#{e.preview.pr}</Pill>}
                  {e.name === env && <span className="text-xs text-zinc-500">you are here</span>}
                  <span className="ml-auto text-xs text-zinc-500 max-sm:order-last max-sm:ml-6 max-sm:basis-full">{plural(list.length, 'service')} · <Time iso={e.created_at} /></span>
                  {deploy && e.name !== PRODUCTION && <Button size="sm" variant="ghost" className="max-sm:ml-auto" onClick={() => setRemoveEnv(e)}>Remove</Button>}
                </li>
              )
            })}
          </ul>
        </Card>

        <SharedCard key={env} project={p.name} env={env} services={mine.filter((s) => s.environment === env)} />

        {here && !here.preview && <ReviewCard key={`review-${env}`} project={p.name} env={env} on={!!here.review_changes} canEdit={deploy} onChanged={onChanged} />}

        <PreviewsCard project={p} services={mine} />

        {deploy && here && !here.preview && mine.some((s) => s.environment === env) && <TemplateCard key={`template-${env}`} project={p.name} env={env} />}

        <RulesCard project={p.name} title="Alerts" />

        {admin && (
          <Card title="Danger zone" className="border-rose-500/25">
            <div className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 text-sm">
              <div>
                <div className="font-medium">Delete {p.name}</div>
                <div className="text-zinc-500">{lasting ? `Its ${plural(lasting, 'service')} stop and are deleted with it.` : 'It has no services.'}</div>
              </div>
              <Button variant="danger" onClick={() => setRemoveProject(true)}><Icon name="trash" /> Delete project</Button>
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
      {removeProject && <DeleteProject project={p} services={mine.filter((s) => !s.preview)} onClose={() => setRemoveProject(false)} />}
    </div>
  )
}

// DeleteProject asks for the project's name when services go with it: none
// of it can be undone.
function DeleteProject({ project: p, services, onClose }: { project: Project; services: Service[]; onClose: () => void }) {
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const kept = services.some((s) => s.spec.volumes?.length)
  const databases = services.filter((s) => s.database)
  const label = (s: Service) => (s.environment === PRODUCTION ? s.name : `${s.environment}/${s.name}`)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.deleteProject(p.name, services.length)
      toast(`Deleted ${p.name}`)
      navigate('/')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={`Delete ${p.name}?`} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4 text-sm">
        {services.length === 0 ? <p className="text-zinc-400">The project and its environments are deleted.</p> : (
          <>
            <p className="text-zinc-400">This stops and deletes {services.length === 1 ? 'its service' : `all ${services.length} services`}, with their settings, variables, domains and history. It cannot be undone.</p>
            <ul className="flex max-h-40 flex-wrap gap-1.5 overflow-auto">
              {services.map((s) => (
                <li key={s.id} className="flex items-center gap-2 rounded-lg border border-line bg-canvas py-1 pl-1 pr-2.5 text-xs text-zinc-200"><ServiceTile service={s} size="sm" />{label(s)}</li>
              ))}
            </ul>
            {kept && <p className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-amber-200">You lose access to {databases.length > 0 ? 'its files and databases' : 'its files'}. They stay on the server's disk, but Slipway stops showing them{databases.length > 0 && ' and deletes the database passwords'}. Back up first if you need the data.</p>}
            <Field label={`Type ${p.name} to confirm`}>
              <Input mono value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
            </Field>
          </>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="danger" type="submit" busy={busy} disabled={services.length > 0 && typed.trim() !== p.name}>Delete {p.name}</Button>
        </div>
      </form>
    </Modal>
  )
}
