import { useState, type FormEvent, type ReactNode } from 'react'
import { api, can, PRODUCTION, type Node, type Project, type ProjectRequests, type Service } from '../api'
import { healthOf, inTrouble, plural, rank } from '../cluster'
import { ServiceTile } from '../logos'
import { Link, navigate, projectPath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Modal, Pill, Status, StatusDot } from '../ui'
import { useMe } from '../me'
import { number, share } from './Traffic'

// GetStarted is what to do next, until something is deployed.
export function GetStarted({ projects, nodes, onNewProject }: { projects: Project[]; nodes: Node[]; onNewProject: () => void }) {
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

export function ProjectCard({ project: p, services, nodes, traffic, visits, problems = 0, approval }: {
  project: Project
  services: Service[]
  nodes: Node[]
  traffic?: ProjectRequests
  // visits says that some project has requests, so that this one says so if it has none.
  visits?: boolean
  // problems is how many things are wrong with it, more than its services tell.
  problems?: number
  // approval says that a fix for it waits for someone's yes.
  approval?: boolean
}) {
  const prod = services.filter((s) => s.environment === PRODUCTION)
  const envs = (p.environments ?? []).filter((e) => !e.preview)
  const previews = (p.environments ?? []).filter((e) => e.preview).length
  const all = services.map((s) => ({ s, h: healthOf(s, nodes) }))
  const failing = all.filter((x) => x.h.tone === 'bad')
  const busy = all.filter((x) => x.h.tone === 'busy')
  const warn = all.filter((x) => x.h.tone === 'warn')
  // What is not well comes first, so that it is never among the "more".
  const shown = [...prod].sort((a, b) => rank(healthOf(b, nodes).tone) - rank(healthOf(a, nodes).tone)).slice(0, 6)
  return (
    <Link to={projectPath(p.name)} className="group flex flex-col rounded-2xl border border-line bg-panel p-5 transition-colors hover:border-line-strong hover:bg-raised/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
      <span className="flex items-center justify-between gap-3">
        <span className="truncate text-base font-semibold tracking-tight">{p.name}</span>
        <span className="flex min-w-0 max-w-[65%] text-xs">
          {problems > 1 || (problems === 1 && !failing.length) ? <Status tone="bad">{plural(problems, 'problem')}</Status>
            : failing.length ? <Status tone="bad">{inTrouble(failing, 'failing')}</Status>
            : approval ? <Status tone="warn">Needs approval</Status>
            : warn.length ? <Status tone="warn">{inTrouble(warn, 'to look at')}</Status>
              : busy.length ? <Status tone="busy">{inTrouble(busy, 'deploying')}</Status>
                : services.length ? <Status tone="ok">Running</Status> : null}
        </span>
      </span>
      <span className="mb-5 mt-4 flex flex-wrap items-center gap-1.5">
        {prod.length === 0 && <span className="py-1.5 text-sm text-zinc-500">No services yet</span>}
        {shown.map((x) => {
          const h = healthOf(x, nodes)
          return (
            <span key={x.id} title={`${x.name}: ${h.label}`} className="flex h-7 min-w-0 max-w-full items-center gap-1.5 rounded-lg border border-line bg-canvas/60 pl-0.5 pr-2 text-xs text-zinc-300">
              <ServiceTile service={x} size="sm" className="!size-[22px] !bg-transparent !ring-0" />
              <span className="truncate">{x.name}</span>
              {h.tone !== 'ok' && h.tone !== 'idle' && <StatusDot tone={h.tone} />}
            </span>
          )
        })}
        {prod.length > shown.length && <span className="px-1 text-xs text-zinc-500">+{prod.length - shown.length} more</span>}
      </span>
      <span className="mt-auto flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs text-zinc-500">
        <span>{plural(services.length, 'service')}</span>
        {envs.length > 1 && <span>· {plural(envs.length, 'environment')}</span>}
        {previews > 0 && <Pill tone="accent"><Icon name="pr" className="size-3" />{previews}</Pill>}
      </span>
      {traffic ? <Visits t={traffic} /> : visits && <span className="mt-4 flex h-[3.25rem] items-center border-t border-line text-xs text-zinc-500">No requests in 24 hours</span>}
    </Link>
  )
}

// Visits is a project's requests over the last day, a bar for each hour.
function Visits({ t }: { t: ProjectRequests }) {
  const top = Math.max(1, ...t.counts)
  return (
    <span className="mt-4 flex h-[3.25rem] items-end gap-4 border-t border-line text-xs text-zinc-500">
      <span className="shrink-0">
        <span className="block text-sm font-semibold tabular-nums text-zinc-100">{number(t.requests)}</span>
        {t.requests === 1 ? 'request' : 'requests'}, 24 h
        {t.failed > 0 && <span className={t.failed / t.requests >= 0.01 ? 'text-red-400' : ''}> · {share(t.failed, t.requests)} failed</span>}
      </span>
      <span aria-hidden className="ml-auto flex h-8 w-36 min-w-0 shrink items-end gap-px">
        {t.counts.map((n, i) => (
          <span key={i} className={`flex flex-1 flex-col overflow-hidden rounded-[1px] ${n ? 'bg-[#338ced]' : 'bg-line-strong'}`} style={{ height: n ? `max(2px, ${(100 * n) / top}%)` : 1 }}>
            {t.failures[i] > 0 && <span className="shrink-0 bg-[#dc4146]" style={{ height: `max(2px, ${(100 * t.failures[i]) / n}%)` }} />}
          </span>
        ))}
      </span>
    </span>
  )
}

export function NewProject({ onClose }: { onClose: () => void }) {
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
