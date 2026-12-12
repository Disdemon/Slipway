import { useState, type FormEvent } from 'react'
import { api, can, PRODUCTION, type Node, type Project, type Service } from '../api'
import { healthOf, kindOf, plural, useCluster, worst } from '../cluster'
import { Link, navigate, projectPath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Modal, Pill, Status, StatusDot, Time } from '../ui'
import { useMe } from '../me'

export function Projects() {
  const { data, error } = useCluster()
  const [creating, setCreating] = useState(false)
  // Developers who reach every project, and Admins, make new ones.
  const me = useMe()
  const create = !!me && can(me, 'developer') && (can(me, 'admin') || me.all_projects !== false)
  if (error && !data) return <div className="p-10"><ErrorNote>{error}</ErrorNote></div>
  if (!data) return <div className="p-10 text-sm text-zinc-500">Loading…</div>
  const { services, nodes, projects } = data
  const health = services.map((s) => healthOf(s, nodes))
  const failing = health.filter((h) => h.tone === 'bad').length
  const busy = health.filter((h) => h.tone === 'busy').length
  const running = health.filter((h) => h.tone === 'ok').length

  return (
    <div className="mx-auto max-w-6xl px-8 py-10">
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Projects</h1>
          <div className="mt-2 flex flex-wrap items-center gap-x-5 gap-y-1 text-sm text-zinc-400">
            <Status tone="ok">{running} running</Status>
            {busy > 0 && <Status tone="busy">{busy} deploying</Status>}
            <Status tone={failing ? 'bad' : 'idle'}>{failing} failing</Status>
            <span className="text-zinc-500">·</span>
            <Link to="/servers" className="hover:text-zinc-100">{nodes.filter((n) => n.connected).length} of {plural(nodes.length, 'server')} connected</Link>
          </div>
        </div>
        {create && <Button variant="accent" onClick={() => setCreating(true)}><Icon name="plus" /> New project</Button>}
      </div>

      <div className="mt-8 grid gap-5 sm:grid-cols-2 xl:grid-cols-3">
        {projects.map((p) => (
          <ProjectCard key={p.id} project={p} services={services.filter((s) => s.project === p.name)} nodes={nodes} />
        ))}
        {create && (
          <button type="button" onClick={() => setCreating(true)}
            className="flex min-h-56 flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-line-strong text-sm text-zinc-500 transition-colors hover:border-accent/60 hover:text-zinc-200">
            <Icon name="plus" className="size-5" /> New project
          </button>
        )}
      </div>
      {creating && <NewProject onClose={() => setCreating(false)} />}
    </div>
  )
}

function ProjectCard({ project: p, services, nodes }: { project: Project; services: Service[]; nodes: Node[] }) {
  const prod = services.filter((s) => s.environment === PRODUCTION)
  const envs = (p.environments ?? []).filter((e) => !e.preview)
  const previews = (p.environments ?? []).filter((e) => e.preview).length
  const h = worst(services, nodes)
  const updated = services.map((s) => s.updated_at).sort().at(-1)
  return (
    <Link to={projectPath(p.name)} className="group overflow-hidden rounded-2xl border border-line bg-panel transition-colors hover:border-line-strong">
      <div className="dot-grid relative flex h-36 items-center justify-center gap-3 border-b border-line px-6">
        {prod.length === 0 ? (
          <span className="text-xs text-zinc-600">No services yet</span>
        ) : (
          prod.slice(0, 5).map((s) => {
            const k = kindOf(s)
            const sh = healthOf(s, nodes)
            return (
              <div key={s.id} title={s.name}
                className="relative grid size-12 place-items-center rounded-xl border border-line-strong bg-panel shadow-lg shadow-black/40 transition-transform group-hover:-translate-y-0.5">
                <span className={`grid size-8 place-items-center rounded-lg ring-1 ${k.tint}`}><Icon name={k.icon} /></span>
                <span className="absolute -right-1 -top-1"><StatusDot tone={sh.tone} /></span>
              </div>
            )
          })
        )}
        {prod.length > 5 && <span className="text-xs text-zinc-500">+{prod.length - 5}</span>}
      </div>
      <div className="space-y-2 px-5 py-4">
        <div className="flex items-center justify-between gap-3">
          <span className="truncate font-semibold">{p.name}</span>
          {h && <StatusDot tone={h.tone} />}
        </div>
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-zinc-500">
          <span>{plural(prod.length, 'service')}</span>
          <span>·</span>
          <span>{plural(envs.length, 'environment')}</span>
          {previews > 0 && <Pill tone="accent"><Icon name="pr" className="size-3" />{previews}</Pill>}
          {updated && <span className="ml-auto"><Time iso={updated} /></span>}
        </div>
      </div>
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
