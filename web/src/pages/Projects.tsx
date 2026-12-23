import { useState, type FormEvent, type ReactNode } from 'react'
import { api, can, PRODUCTION, type Node, type Project, type Service } from '../api'
import { healthOf, inTrouble, plural, useCluster } from '../cluster'
import { ServiceTile } from '../logos'
import { Link, navigate, projectPath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Modal, Page, Pill, Skeleton, Status, StatusDot, Time } from '../ui'
import { useMe } from '../me'

export function Projects() {
  const { data, error } = useCluster()
  const [creating, setCreating] = useState(false)
  // Developers who reach every project, and Admins, make new ones.
  const me = useMe()
  const create = !!me && can(me, 'developer') && (can(me, 'admin') || me.all_projects !== false)
  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) {
    return (
      <Page title="Projects">
        <div role="status" className="grid gap-5 sm:grid-cols-2 xl:grid-cols-3">
          <span className="sr-only">Loading…</span>
          {[0, 1, 2].map((i) => <Skeleton key={i} className="h-44 rounded-2xl" />)}
        </div>
      </Page>
    )
  }
  const { services, nodes, projects } = data
  const health = services.map((s) => healthOf(s, nodes))
  const all = services.map((s, i) => ({ s, h: health[i] }))
  const failing = all.filter((x) => x.h.tone === 'bad')
  const busy = all.filter((x) => x.h.tone === 'busy')
  const running = health.filter((h) => h.tone === 'ok').length

  return (
    <Page title="Projects"
      about={
        <span className="flex flex-wrap items-center gap-x-4 gap-y-1">
          {services.length === 0 ? 'Nothing deployed yet' : <Status tone={running ? 'ok' : 'idle'}>{running} running</Status>}
          {busy.length > 0 && <Status tone="busy">{inTrouble(busy, 'deploying')}</Status>}
          {failing.length > 0 && <Status tone="bad">{inTrouble(failing, 'failing')}</Status>}
          <Link to="/servers" className="hover:text-zinc-100">{nodes.filter((n) => n.connected).length} of {plural(nodes.length, 'server')} connected</Link>
        </span>
      }
      actions={create && <Button variant="accent" onClick={() => setCreating(true)}><Icon name="plus" /> New project</Button>}>
      {create && services.length === 0 && <GetStarted projects={projects} nodes={nodes} onNewProject={() => setCreating(true)} />}

      <div className="grid gap-5 sm:grid-cols-2 xl:grid-cols-3">
        {projects.map((p) => (
          <ProjectCard key={p.id} project={p} services={services.filter((s) => s.project === p.name)} nodes={nodes} />
        ))}
      </div>
      {creating && <NewProject onClose={() => setCreating(false)} />}
    </Page>
  )
}

// GetStarted is what to do next, until something is deployed.
function GetStarted({ projects, nodes, onNewProject }: { projects: Project[]; nodes: Node[]; onNewProject: () => void }) {
  const me = useMe()
  const admin = !!me && can(me, 'admin')
  const connected = nodes.filter((n) => n.connected)
  const ready = connected.length > 0
  const first = projects[0]
  const step = (n: number, done: boolean, title: string, text: ReactNode, action?: ReactNode) => (
    <li key={n} className="flex flex-wrap items-center gap-x-4 gap-y-3 px-5 py-4">
      <span className={`grid size-7 shrink-0 place-items-center rounded-full text-xs font-semibold ${done ? 'bg-emerald-500/15 text-emerald-300' : 'bg-raised text-zinc-300 ring-1 ring-line-strong'}`}>
        {done ? <Icon name="check" className="size-3.5" /> : n}
      </span>
      <div className="min-w-0 flex-1 basis-56">
        <div className="text-sm font-medium">{title}</div>
        <div className="text-sm text-zinc-400">{text}</div>
      </div>
      {action}
    </li>
  )
  return (
    <section aria-label="Get started" className="overflow-hidden rounded-2xl border border-line bg-panel">
      <h2 className="border-b border-line px-5 py-3.5 text-sm font-semibold">Get started</h2>
      <ol className="divide-y divide-line">
        {step(1, ready, ready ? 'Your server is ready' : nodes.length ? 'Your server is not connected' : 'Add a server',
          ready ? <>{connected.map((n) => n.hostname).join(', ')} can run your apps.</> : nodes.length ? 'Apps you deploy wait until it is back.' : 'Your apps need one to run on.',
          !ready && admin && <Button variant="accent" onClick={() => navigate('/servers')}>{nodes.length ? 'See servers' : 'Add a server'}</Button>)}
        {step(2, false, 'Deploy your first app', 'From a git repository, a Docker image, or one of the ready-made apps.',
          <Button variant={ready ? 'accent' : 'secondary'} onClick={() => (first ? navigate(projectPath(first.name)) : onNewProject())}><Icon name="rocket" /> Deploy an app</Button>)}
        {admin && step(3, false, 'Back up Slipway itself', 'So you can rebuild everything on a new server if this one is lost.',
          <Button onClick={() => navigate('/settings#backups')}>Set up backups</Button>)}
      </ol>
    </section>
  )
}

function ProjectCard({ project: p, services, nodes }: { project: Project; services: Service[]; nodes: Node[] }) {
  const prod = services.filter((s) => s.environment === PRODUCTION)
  const envs = (p.environments ?? []).filter((e) => !e.preview)
  const previews = (p.environments ?? []).filter((e) => e.preview).length
  const all = services.map((s) => ({ s, h: healthOf(s, nodes) }))
  const failing = all.filter((x) => x.h.tone === 'bad')
  const busy = all.filter((x) => x.h.tone === 'busy')
  const warn = all.filter((x) => x.h.tone === 'warn')
  const updated = services.map((x) => x.updated_at).sort().at(-1)
  return (
    <Link to={projectPath(p.name)} className="group flex flex-col rounded-2xl border border-line bg-panel p-5 transition-colors hover:border-line-strong hover:bg-raised/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
      <span className="flex items-center justify-between gap-3">
        <span className="truncate text-base font-semibold tracking-tight">{p.name}</span>
        <span className="flex min-w-0 max-w-[65%] text-xs">
          {failing.length ? <Status tone="bad">{inTrouble(failing, 'failing')}</Status>
            : warn.length ? <Status tone="warn">{inTrouble(warn, 'to look at')}</Status>
              : busy.length ? <Status tone="busy">{inTrouble(busy, 'deploying')}</Status>
                : services.length ? <Status tone="ok">Running</Status> : null}
        </span>
      </span>
      <span className="my-6 flex min-h-9 items-center gap-2">
        {prod.length === 0 && <span className="text-sm text-zinc-500">No services yet</span>}
        {prod.slice(0, 6).map((x) => {
          const tone = healthOf(x, nodes).tone
          return (
            <span key={x.id} title={x.name} className="relative">
              <ServiceTile service={x} />
              {tone !== 'ok' && <span className="absolute -right-1 -top-1 flex rounded-full bg-panel p-0.5"><StatusDot tone={tone} /></span>}
            </span>
          )
        })}
        {prod.length > 6 && <span className="pl-1 text-xs text-zinc-500">+{prod.length - 6}</span>}
      </span>
      <span className="mt-auto flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs text-zinc-500">
        <span>{plural(services.length, 'service')}</span>
        {envs.length > 1 && <span>· {plural(envs.length, 'environment')}</span>}
        {previews > 0 && <Pill tone="accent"><Icon name="pr" className="size-3" />{previews}</Pill>}
        {updated && <span className="basis-full">Updated <Time iso={updated} /></span>}
      </span>
    </Link>
  )
}

function NewProject({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const p = await api.createProject(name)
      onClose()
      navigate(projectPath(p.name))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title="New project" onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Name" hint="Lowercase letters, digits and dashes. It starts with a production environment.">
          <Input value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="shop" autoFocus />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!name}>Create project</Button>
        </div>
      </form>
    </Modal>
  )
}
