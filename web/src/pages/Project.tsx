import { startTransition, Suspense, useEffect, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type Environment, type Node, type Project, type Service } from '../api'
import { dropDrafts } from '../drafts'
import { RulesCard } from './AlertRules'
import { ServiceTile } from '../logos'
import { PreviewsCard } from './Previews'
import { NewPreview, ofPreview, PreviewAddresses, PreviewStays, stays } from './NewPreview'
import { plural, useCluster, worst } from '../cluster'
import { Link, marketPath, navigate, projectPath, servicePath, type Route } from '../router'
import { Button, Card, Confirm, ErrorNote, Field, Icon, Input, Loading, Menu, MenuItem, Modal, Pill, StatusDot, Tabs, Time, shortCommit, toast, MenuRule } from '../ui'
import { Canvas } from './Canvas'
import { CreateBox, type Creating } from './Create'
import { SharedCard } from './Shared'
import { ChangesBar, openReview, ReviewCard } from './Changes'
import { ServicePanel } from './ServicePanel'
import { ViewSwitch } from './ServiceList'
import { ProjectLogs, ProjectMetrics } from './Observe'
import { AuditLog } from './Audit'
import { Timeline } from './Timeline'
import { SaveTemplate, TemplateCard } from './SaveTemplate'
import { CreateStack, ExportEnvironment } from './Stacks'
import { later } from '../later'
import { useCan } from '../me'
import { useWanted } from '../wanted'

const CreateService = later(() => import('./CreateService'), 'CreateService')
const CreateDatabase = later(() => import('./Database'), 'CreateDatabase')
const CopyChanges = later(() => import('./CopyChanges'), 'CopyChanges')
const OneTrace = later(() => import('./Trace'), 'OneTrace')
const ProjectTraces = later(() => import('./Traces'), 'ProjectTraces')

type ProjectRoute = Extract<Route, { page: 'project' }>

export function ProjectPage({ route }: { route: ProjectRoute }) {
  const { data, error, old, reload } = useCluster()
  const [creating, setCreating] = useState<Creating | null>(null)
  const [newEnv, setNewEnv] = useState(false)
  const [newPreview, setNewPreview] = useState(false)
  const [rawAudit, setRawAudit] = useState(false)
  const [exporting, setExporting] = useState(false)
  const [copying, setCopying] = useState(false)
  const [saving, setSaving] = useState(false)
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const { project: name, env } = route
  // The search stays until the form that comes after it is there. An app of the
  // marketplace has its own page, which knows where it goes.
  const create = (c: Creating) => c.kind === 'template' ? navigate(marketPath(c.template, `${name}/${env}`)) : startTransition(() => setCreating(c))
  const back = creating?.query === undefined ? undefined : () => create({ kind: 'search', query: creating.query })
  useWanted(projectPath(name, env), { service: () => create({ kind: 'search' }), database: () => create({ kind: 'database' }), environment: () => setNewEnv(true) })
  // The C key opens it from anywhere in the project.
  useEffect(() => {
    const on = () => deploy && setCreating((c) => c ?? { kind: 'search' })
    window.addEventListener('dokforge:create', on)
    return () => window.removeEventListener('dokforge:create', on)
  }, [deploy])

  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <Loading className="p-10" />
  const project = data.projects.find((p) => p.name === name)
  if (!project) {
    // One made a moment ago is not in what an earlier visit left.
    if (old) return <Loading className="p-10" />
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
      {/* Two rows where one does not hold it all, by its own width: the sidebar takes some. */}
      <div className="@container relative z-30 shrink-0">
      <header className="flex flex-wrap items-center gap-x-2 border-b border-line bg-panel px-4 @4xl:h-14 @4xl:flex-nowrap">
        <Link to="/" className="hidden text-sm text-zinc-400 hover:text-zinc-100 @5xl:block">Projects</Link>
        <span className="hidden text-zinc-500 @5xl:block">/</span>
        <h1 className="min-w-0 truncate text-sm font-semibold" title={project.name}>{project.name}</h1>
        <span className="text-zinc-500">/</span>
        <EnvSwitcher project={project} current={env} services={data.services} nodes={data.nodes} onNew={deploy ? () => setNewEnv(true) : undefined} onPreview={deploy ? () => setNewPreview(true) : undefined} onCopy={deploy ? () => setCopying(true) : undefined} />
        <Tabs className={`${route.service ? 'max-sm:hidden' : ''} order-last -mx-3 h-10 w-full scroll-fade-x sm:animate-none sm:[mask-image:none] max-sm:-mx-4 max-sm:-mb-px max-sm:h-[41px] max-sm:w-[calc(100%+2rem)] max-sm:justify-between max-sm:overflow-x-auto max-sm:overflow-y-hidden max-sm:px-1.5 max-sm:pb-px max-sm:[scrollbar-width:none] max-sm:[&>button]:shrink-0 max-sm:[&>button]:px-2.5 @4xl:order-none @4xl:mx-0 @4xl:ml-1 @4xl:h-full @4xl:w-auto @5xl:ml-4`} value={route.tab}
          onChange={(t) => navigate(projectPath(name, env, t === 'canvas' ? '' : '/' + t))}
          tabs={[{ id: 'canvas', label: 'Architecture' }, { id: 'logs', label: 'Logs' }, { id: 'traces', label: 'Traces' }, { id: 'metrics', label: 'Metrics' }, { id: 'activity', label: 'Activity' }, { id: 'settings', label: 'Settings' }]} />
        <div className="ml-auto flex h-12 items-center gap-2 @4xl:h-auto">
          {route.tab === 'canvas' && services.length > 0 && <span className="max-sm:hidden"><ViewSwitch project={name} /></span>}
          {deploy && environment && (
            <Button variant="accent" title="Add a service (C)" onClick={() => create({ kind: 'search' })}><Icon name="plus" /> Create</Button>
          )}
        </div>
      </header>
      </div>

      {deploy && environment && <ChangesBar key={env} project={name} env={env} services={services} onChanged={reload} />}

      {!environment ? (
        <div className="p-10 text-zinc-400">
          {project.name} has no environment {env}. <Link to={projectPath(name)} className="text-zinc-100 underline">Go to production</Link>.
        </div>
      ) : route.tab === 'logs' ? (
        <div className="min-h-0 flex-1"><ProjectLogs key={env} project={name} env={env} services={services} /></div>
      ) : route.tab === 'traces' ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <Suspense fallback={<Loading className="p-10" />}>
            {route.trace ? <OneTrace key={route.trace} project={name} env={env} services={services} id={route.trace} />
              : <ProjectTraces key={env} project={name} env={env} services={services} onChanged={reload} />}
          </Suspense>
        </div>
      ) : route.tab === 'metrics' ? (
        <div className="min-h-0 flex-1 overflow-y-auto"><ProjectMetrics key={env} project={name} env={env} services={services} /></div>
      ) : route.tab === 'activity' ? (
        <div className="min-h-0 flex-1 overflow-y-auto">
          <div className="space-y-6 px-4 py-6 sm:px-8 3xl:px-10">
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
        <div className="relative flex min-h-0 flex-1">
          <div className="relative min-w-0 flex-1"><Canvas key={env} project={project} env={environment} services={services} nodes={data.nodes} selected={route.service}
            banner={environment.preview && <PreviewBanner project={name} env={environment} services={services} base={project.previews?.base || PRODUCTION} onChanged={reload} />} onCreate={(kind) => create({ kind })} onChanged={reload} /></div>
          {route.service && (
            <ServicePanel key={route.service} project={name} env={env} name={route.service} tab={route.panel}
              siblings={services} onClose={() => navigate(projectPath(name, env), { keepScroll: true })} />
          )}
        </div>
      )}

      <Suspense>
        {creating?.kind === 'search' && environment && (
          <CreateBox env={env} query={creating.query} onPick={create} onClose={() => setCreating(null)}
            onNewEnv={() => { setCreating(null); setNewEnv(true) }} onExport={() => { setCreating(null); setExporting(true) }}
            onSave={services.length > 0 && !environment.preview ? () => { setCreating(null); setSaving(true) } : undefined} project={name} />
        )}
        {(creating?.kind === 'image' || creating?.kind === 'git') && environment && (
          <CreateService kind={creating.kind} initial={creating} onBack={back} onDatabase={(engine) => create({ kind: 'database', engine, query: creating.query })}
            onCompose={(source, branch, path) => create({ kind: 'compose', source, branch, path, query: creating.query })} project={name} env={env} nodes={data.nodes} services={services} onClose={() => setCreating(null)} onCreated={(svc) => {
            reload()
            navigate(servicePath(name, env, svc))
          }} />
        )}
        {creating?.kind === 'database' && environment && (
          <CreateDatabase initial={creating.engine} project={name} env={env} taken={services.map((s) => s.name)} onBack={back} onClose={() => setCreating(null)} onCreated={(svc) => {
            reload()
            navigate(servicePath(name, env, svc, 'database'))
          }} />
        )}
        {creating?.kind === 'compose' && environment && (
          <CreateStack initial={creating} project={name} env={env} onBack={back} onClose={() => setCreating(null)} onCreated={reload} />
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
      </Suspense>
      {newPreview && (
        <NewPreview project={project} services={data.services} onClose={() => setNewPreview(false)} onTurnedOn={reload}
          onMade={(e) => { setNewPreview(false); navigate(projectPath(name, e)) }} />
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
function EnvSwitcher({ project: p, current, services, nodes, onNew, onPreview, onCopy }: {
  project: Project
  current: string
  services: Service[]
  nodes: Node[]
  onNew?: () => void
  onPreview?: () => void
  onCopy?: () => void
}) {
  const envs = p.environments ?? []
  const lasting = envs.filter((e) => !e.preview)
  const previews = envs.filter((e) => e.preview)
  const toneOf = (e: Environment) => worst(services.filter((s) => s.project === p.name && s.environment === e.name), nodes)?.tone
  const count = (e: Environment) => services.filter((s) => s.project === p.name && s.environment === e.name).length
  const cur = envs.find((e) => e.name === current)
  const row = (e: Environment) => {
    const tone = toneOf(e)
    return (
      <MenuItem key={e.name} active={e.name === current} onClick={() => { navigate(projectPath(p.name, e.name)) }}
        hint={<span className="tabular-nums">{count(e)}</span>}>
        <span className="flex w-4 justify-center">{e.name === current ? <Icon name="check" className="size-3.5 text-accent-strong" /> : null}</span>
        {tone ? <StatusDot tone={tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
        <span className="truncate">{e.preview ? <>{ofPreview(e.preview).short} <span className="text-zinc-500">{e.preview.kind === 'image' ? `as ${e.preview.service}` : e.preview.kind === 'branch' ? '' : e.preview.title}</span></> : e.name}</span>
      </MenuItem>
    )
  }
  return (
    <Menu button={(open) => (
      <button type="button" aria-label={`Environment ${current}`} aria-expanded={open}
        className={`flex h-8 items-center gap-2 whitespace-nowrap rounded-lg border px-2.5 text-sm transition-colors ${open ? 'border-line-strong bg-raised' : 'border-line hover:border-line-strong hover:bg-raised'}`}>
        {cur && <StatusDot tone={toneOf(cur) ?? 'idle'} />}
        {cur?.preview ? <><Icon name={ofPreview(cur.preview).icon} className="size-3.5 text-accent-strong" />{current}</> : current}
        <Icon name="chevron" className="size-3.5 text-zinc-500" />
      </button>
    )}>
        <div className="w-72">
          <div className="px-2.5 pb-1 pt-1.5 text-xs text-zinc-500">Environments</div>
          {lasting.map(row)}
          {previews.length > 0 && (
            <>
              <div className="mt-1 border-t border-line px-2.5 pb-1 pt-2 text-xs text-zinc-500">Previews</div>
              {previews.map(row)}
            </>
          )}
          {onNew && <MenuRule />}
          {onNew && <MenuItem onClick={() => { onNew() }}><span className="flex w-4 justify-center"><Icon name="plus" className="size-3.5" /></span>New environment</MenuItem>}
          {onPreview && <MenuItem onClick={() => { onPreview() }}><span className="flex w-4 justify-center"><Icon name="eye" className="size-3.5" /></span>New preview of a branch or image</MenuItem>}
          {onCopy && lasting.length > 1 && <MenuItem onClick={() => { onCopy() }}><span className="flex w-4 justify-center"><Icon name="copy" className="size-3.5" /></span>Copy changes to another environment</MenuItem>}
        </div>
    </Menu>
  )
}

function PreviewBanner({ project, env, services, base, onChanged }: { project: string; env: Environment; services: Service[]; base: string; onChanged: () => void }) {
  const p = env.preview!
  const { icon, what } = ofPreview(p)
  const [busy, setBusy] = useState(false)
  // The app a branch is built as; the branch's others follow.
  const app = p.kind === 'image' ? p.service : services.find((s) => s.git?.repository === p.repository)?.name
  const update = async () => {
    setBusy(true)
    setError('')
    try {
      const out = await api.createPreview(project, { service: app, ...(p.kind === 'image' ? { image: p.image } : { branch: p.branch }) })
      toast(`${out.building.length ? `Building ${out.building.join(', ')}` : p.kind === 'image' ? 'Running the newest version of the image' : 'Already at the newest commit'}. Kept for ${stays(p)} more.`)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }
  const [error, setError] = useState('')
  const [remove, setRemove] = useState(false)
  const deploy = useCan('developer')
  return (
    <div className="cursor-default">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-xl border border-accent/40 bg-panel/90 px-4 py-3 text-sm shadow-xl shadow-black/40 backdrop-blur">
        <span className="grid size-8 place-items-center rounded-lg bg-accent/15 text-accent-strong"><Icon name={icon} /></span>
        <div className="min-w-0 flex-1 basis-40">
          <div className="truncate max-sm:whitespace-normal">
            {p.url ? <a href={p.url} target="_blank" rel="noreferrer" className="font-medium hover:underline">{what}</a> : <span className="font-medium">{what}</span>}
            {p.title && p.kind === 'pull_request' && <span className="text-zinc-400"> · {p.title}</span>}
          </div>
          <div className="text-xs text-zinc-500">
            {p.kind !== 'image' && <><span className="font-mono">{p.kind === 'branch' ? shortCommit(p.commit) : `${p.branch}@${shortCommit(p.commit)}`}</span>{p.kind === 'branch' && p.title && <> “{p.title}”</>}{p.author && <> by {p.author}</>} · </>}without {base}'s secrets · <PreviewStays p={p} />
          </div>
        </div>
        <PreviewAddresses services={services} />
        {deploy && (
          <div className="ml-auto flex gap-1">
            {p.kind !== 'pull_request' && app && <Button size="sm" busy={busy} onClick={update}>Update now</Button>}
            <Button size="sm" variant="ghost" onClick={() => setRemove(true)}>Remove preview</Button>
          </div>
        )}
        {error && <div className="basis-full"><ErrorNote>{error}</ErrorNote></div>}
      </div>
      {remove && (
        <Confirm title={`Remove preview ${env.name}?`} danger confirm="Remove preview"
          body={p.kind === 'pull_request' ? <>Its services and volumes are deleted, and its pull request comment says so. The next push to pull request #{p.pr} makes it again.</> : <>Its services and volumes are deleted. The {p.kind === 'branch' ? 'branch' : 'image'} itself is not touched.</>}
          onConfirm={async () => {
            await api.removePreview(project, env.name)
            navigate(projectPath(project))
          }}
          onClose={() => setRemove(false)} />
      )}
    </div>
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
                <input type="radio" name="from" className="mt-1" checked={from === f} onChange={() => setFrom(f)} />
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
      <div className="grid items-start gap-6 px-4 py-6 sm:px-8 2xl:grid-cols-2 3xl:px-10">
        <div className="min-w-0 space-y-6">
        <Card title="Environments" actions={deploy && <Button size="sm" onClick={onNewEnv}><Icon name="plus" className="size-3.5" /> New environment</Button>}>
          <ul className="divide-y divide-line">
            {envs.map((e) => {
              const list = mine.filter((s) => s.environment === e.name)
              const h = worst(list, nodes)
              return (
                <li key={e.name} className="flex items-center gap-x-4 gap-y-0.5 px-5 py-3 text-sm max-sm:flex-wrap">
                  {h ? <StatusDot tone={h.tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
                  <Link to={projectPath(p.name, e.name)} className="font-medium hover:underline">{e.name}</Link>
                  {e.preview && <Pill tone="accent"><Icon name={ofPreview(e.preview).icon} className="size-3" />{e.preview.kind === 'pull_request' ? ofPreview(e.preview).short : e.preview.kind}</Pill>}
                  {e.name === env && <span className="text-xs text-zinc-500">{e.preview ? <><span className="max-sm:hidden">you are </span>here</> : 'you are here'}</span>}
                  <span className="ml-auto text-xs text-zinc-500 max-sm:order-last max-sm:ml-6 max-sm:basis-full">{plural(list.length, 'service')} · created <Time iso={e.created_at} /></span>
                  {deploy && e.name !== PRODUCTION && <Button size="sm" variant="ghost" className="max-sm:-my-1 max-sm:ml-auto" onClick={() => setRemoveEnv(e)}>Remove</Button>}
                </li>
              )
            })}
          </ul>
        </Card>

        <SharedCard key={env} project={p.name} env={env} services={mine.filter((s) => s.environment === env)} />

        {here && !here.preview && <ReviewCard key={`review-${env}`} project={p.name} env={env} on={!!here.review_changes} canEdit={deploy} onChanged={onChanged} />}
        </div>

        <div className="min-w-0 space-y-6">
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
      </div>

      {removeEnv && (
        <Confirm title={`Remove ${p.name}/${removeEnv.name}?`} danger confirm={`Remove ${removeEnv.name}`}
          body={<>Its {plural(mine.filter((s) => s.environment === removeEnv.name).length, 'service')} stop and are removed. {removeEnv.preview ? 'Its volumes are deleted.' : 'Their volumes stay on their servers, and its databases can be had back in an environment of the same name.'} Production is not touched.</>}
          onConfirm={async () => {
            if (removeEnv.preview) await api.removePreview(p.name, removeEnv.name)
            else await api.deleteEnvironment(p.name, removeEnv.name)
            if (removeEnv.name !== env) return
            dropDrafts(projectPath(p.name))
            navigate(projectPath(p.name, PRODUCTION, '/settings'))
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
  const previews = (p.environments ?? []).filter((e) => e.preview).length
  const label = (s: Service) => (s.environment === PRODUCTION ? s.name : `${s.environment}/${s.name}`)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.deleteProject(p.name, services.length)
      toast(`Deleted ${p.name}`)
      dropDrafts('/')
      navigate('/')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  if (previews > 0) {
    return (
      <Modal title={`${p.name} still has ${previews === 1 ? 'a preview' : `${previews} previews`}`} onClose={onClose}>
        <p className="text-sm leading-relaxed text-zinc-400">Turn off previews first, under Previews in the settings of this project. That removes {previews === 1 ? 'it' : 'them'}. Then you can delete the project.</p>
        <div className="mt-6 flex justify-end"><Button onClick={onClose}>Close</Button></div>
      </Modal>
    )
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
            {kept && <p className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-amber-200">You lose access to {databases.length > 0 ? 'its files and databases' : 'its files'}. They stay on the server's disk, but DokForge stops showing them{databases.length > 0 && ' and deletes the database passwords'}. Back up first if you need the data.</p>}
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
