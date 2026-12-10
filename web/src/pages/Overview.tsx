import { useEffect, useRef, useState } from 'react'
import { api, PRODUCTION, type Environment, type Node, type Project, type Service } from '../api'
import { diagnose, sourceOf } from '../diagnose'
import { useResource } from '../live'
import { Link, label, servicePath } from '../router'
import { Button, Card, Code, Confirm, Empty, ErrorNote, Status, StatusDot, Time, shortCommit, type Tone } from '../ui'

export function useCluster() {
  return useResource(async () => {
    const [services, nodes, projects] = await Promise.all([api.services(), api.nodes(), api.projects()])
    return { services, nodes, projects }
  }, [])
}

function Stat({ label, value, tone, sub }: { label: string; value: number | string; tone?: Tone; sub?: string }) {
  return (
    <div className="rounded-xl border border-zinc-800 bg-zinc-900/40 px-5 py-4">
      <div className="flex items-center gap-2 text-xs uppercase tracking-wide text-zinc-500">
        {tone && <StatusDot tone={tone} />}
        {label}
      </div>
      <div className="mt-1 text-2xl font-semibold tabular-nums">{value}</div>
      {sub && <div className="mt-0.5 text-xs text-zinc-500">{sub}</div>}
    </div>
  )
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`

export function Overview() {
  const { data, error, reload } = useCluster()
  if (error && !data) return <ErrorNote>{error}</ErrorNote>
  if (!data) return <div className="text-sm text-zinc-500">Loading…</div>
  const { services, nodes, projects } = data
  const byNode = new Map(nodes.map((n) => [n.id, n]))
  const health = new Map(services.map((s) => [s.id, diagnose(s, s.node_id ? byNode.get(s.node_id) : undefined)]))
  const failing = services.filter((s) => health.get(s.id)!.tone === 'bad').length
  const busy = services.filter((s) => health.get(s.id)!.tone === 'busy').length
  const connected = nodes.filter((n) => n.connected).length
  const domains = services.filter((s) => !s.preview).flatMap((s) => s.domains.map((d) => ({ ...d, service: s })))
  const envs = projects.flatMap((p) => p.environments ?? [])
  const previews = envs.filter((e) => e.preview).length
  const lasting = envs.length - previews

  return (
    <div className="space-y-8">
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <Stat label="Services" value={services.length}
          sub={`in ${plural(projects.length, 'project')}, ${plural(lasting, 'environment')}${previews ? ` and ${plural(previews, 'preview')}` : ''}`} />
        <Stat label="Need attention" value={failing} tone={failing ? 'bad' : 'ok'} sub={busy ? `${busy} deploying or building` : 'nothing in flight'} />
        <Stat label="Servers" value={`${connected}/${nodes.length}`} tone={connected === nodes.length ? 'ok' : 'warn'} sub="connected" />
        <Stat label="Domains" value={domains.length} sub="with automatic HTTPS" />
      </div>

      {projects.map((p) => (
        <ProjectCard key={p.id} project={p} services={services.filter((s) => s.project === p.name)} byNode={byNode} reload={reload} />
      ))}

      <div className="grid gap-8 lg:grid-cols-2">
        <Card title="Servers" actions={<Link to="/servers" className="text-xs text-zinc-400 hover:text-zinc-100">All servers →</Link>}>
          {nodes.length === 0 ? (
            <Empty>No servers yet. Add one with <code className="text-zinc-300">slip token create</code></Empty>
          ) : (
            <ul className="divide-y divide-zinc-800">
              {nodes.map((n) => (
                <NodeLine key={n.id} node={n} services={services.filter((s) => s.node_id === n.id).length} />
              ))}
            </ul>
          )}
        </Card>
        <Card title="Domains">
          {domains.length === 0 ? (
            <Empty>No domains. Add one with <code className="text-zinc-300">slip run … --domain app.example.com</code></Empty>
          ) : (
            <ul className="divide-y divide-zinc-800 text-sm">
              {domains.map((d) => (
                <li key={d.host} className="flex items-center justify-between gap-4 px-5 py-2.5">
                  <a href={`https://${d.host}`} target="_blank" rel="noreferrer" className="truncate font-mono text-zinc-200 hover:underline">
                    {d.host}
                  </a>
                  <Link to={servicePath(d.service.project, d.service.environment, d.service.name)} className="shrink-0 text-zinc-400 hover:text-zinc-100">
                    {label(d.service)}:{d.port || 80}
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </Card>
      </div>
    </div>
  )
}

const rank = (t: Tone) => ({ idle: 0, ok: 1, busy: 2, warn: 3, bad: 4 })[t]

// worst is the most urgent health among services.
function worst(list: Service[], byNode: Map<string, Node>) {
  return list.map((s) => diagnose(s, s.node_id ? byNode.get(s.node_id) : undefined)).sort((a, b) => rank(b.tone) - rank(a.tone))[0]
}

// The environment each project card shows, kept while the page is open.
const shown = new Map<string, string>()

function ProjectCard({ project: p, services, byNode, reload }: {
  project: Project
  services: Service[]
  byNode: Map<string, Node>
  reload: () => void
}) {
  const environments = (p.environments ?? []).filter((e) => !e.preview)
  const [env, setEnvState] = useState(() => shown.get(p.name) ?? PRODUCTION)
  const setEnv = (e: string) => {
    shown.set(p.name, e)
    setEnvState(e)
  }
  const [creating, setCreating] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [notes, setNotes] = useState<string[]>([])
  const current = environments.some((e) => e.name === env) ? env : PRODUCTION
  const list = services.filter((s) => s.environment === current)

  return (
    <Card title={<span><span className="text-zinc-500">Project</span> {p.name}</span>}
      actions={
        <div className="flex items-center gap-3">
          {p.previews && <span className="text-xs text-zinc-500">previews on · {p.previews.domain}</span>}
          <Button variant="ghost" className="px-2 py-0.5 text-xs" onClick={() => setCreating(true)}>+ Environment</Button>
        </div>
      }>
      <div role="tablist" aria-label={`Environments of ${p.name}`} className="flex flex-wrap items-center gap-1 border-b border-zinc-800 px-3 pt-2">
        {environments.map((e) => {
          const mine = services.filter((s) => s.environment === e.name)
          const h = worst(mine, byNode)
          const selected = e.name === current
          return (
            <button key={e.name} type="button" role="tab" aria-selected={selected} onClick={() => setEnv(e.name)}
              className={`-mb-px flex items-center gap-2 rounded-t-md border-b-2 px-3 py-2 text-sm ${selected ? 'border-sky-400 text-zinc-100' : 'border-transparent text-zinc-400 hover:text-zinc-200'}`}>
              {h ? <StatusDot tone={h.tone} /> : <span className="size-2 rounded-full bg-zinc-700" />}
              {e.name}
              <span className="text-xs tabular-nums text-zinc-500">{mine.length}</span>
            </button>
          )
        })}
        {current !== PRODUCTION && (
          <Button variant="ghost" className="ml-auto px-2 py-0.5 text-xs" onClick={() => setRemoving(true)}>Remove {current}</Button>
        )}
      </div>
      {notes.length > 0 && (
        <div role="note" className="mx-5 mt-3 space-y-1 rounded-lg border border-sky-900 bg-sky-950/30 px-4 py-2.5 text-sm text-sky-100">
          {notes.map((n) => <div key={n}>{n}</div>)}
          <button type="button" className="text-xs text-sky-300 hover:underline" onClick={() => setNotes([])}>Dismiss</button>
        </div>
      )}
      {list.length === 0 ? (
        <Empty>
          No services in {current}. Start one with{' '}
          <code className="text-zinc-300">slip run --project {p.name}{current !== PRODUCTION && ` --environment ${current}`} --name web --image nginx:1.27</code>
        </Empty>
      ) : (
        <ul className="divide-y divide-zinc-800">
          {list.map((s) => (
            <ServiceRow key={s.id} service={s} node={s.node_id ? byNode.get(s.node_id) : undefined} />
          ))}
        </ul>
      )}
      {p.previews && <Previews project={p} services={services} byNode={byNode} />}
      {creating && (
        <NewEnvironment project={p} from={current} onClose={() => setCreating(false)} onCreated={(name, n) => {
          setEnv(name)
          setNotes(n)
          reload()
        }} />
      )}
      {removing && (
        <Confirm
          title={`Remove ${p.name}/${current}?`}
          body={<>Its {plural(list.length, 'service')} stop and are removed. Their volumes stay on their servers. Production is not touched.</>}
          confirm={`Remove ${current}`}
          danger
          onConfirm={async () => {
            await api.deleteEnvironment(p.name, current)
            setEnv(PRODUCTION)
            reload()
          }}
          onClose={() => setRemoving(false)}
        />
      )}
    </Card>
  )
}

const envNameRe = /^[a-z0-9]([a-z0-9-]{0,18}[a-z0-9])?$/

function NewEnvironment({ project: p, from: initialFrom, onClose, onCreated }: {
  project: Project
  from: string
  onClose: () => void
  onCreated: (name: string, notes: string[]) => void
}) {
  const [name, setName] = useState('')
  const [from, setFrom] = useState(initialFrom)
  // Confirm opens the dialog with its button focused; this runs after it.
  const input = useRef<HTMLInputElement>(null)
  useEffect(() => input.current?.focus(), [])
  const lasting = (p.environments ?? []).filter((e) => !e.preview)
  const valid = envNameRe.test(name) && !/^pr-\d+/.test(name)
  return (
    <Confirm
      title={`New environment in ${p.name}`}
      body={
        <div className="space-y-3">
          <label className="block space-y-1">
            <span className="text-xs uppercase tracking-wide text-zinc-500">Name</span>
            <input ref={input} value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="staging" spellCheck={false}
              className="w-full rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1.5 font-mono text-sm text-zinc-100 focus:border-sky-500 focus:outline-none" />
          </label>
          <label className="block space-y-1">
            <span className="text-xs uppercase tracking-wide text-zinc-500">Start from</span>
            <select value={from} onChange={(e) => setFrom(e.target.value)}
              className="w-full rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1.5 text-sm text-zinc-100 focus:border-sky-500 focus:outline-none">
              {lasting.map((e: Environment) => <option key={e.name} value={e.name}>A copy of {e.name}</option>)}
              <option value="">Nothing: an empty environment</option>
            </select>
          </label>
          <p>
            {from
              ? <>Its services and variables are copied, and those built from git are built. Secrets, domains and host ports are not: set them in the new environment.</>
              : <>Add services to it with <Code>slip run --environment {name || 'NAME'}</Code>.</>}
          </p>
          {name && !valid && <p className="text-xs text-rose-300">Lowercase letters, digits and dashes, at most 20; pr-N names are kept for previews.</p>}
        </div>
      }
      confirm="Create environment"
      onConfirm={async () => {
        if (!valid) throw new Error('Give the environment a valid name.')
        const out = await api.createEnvironment(p.name, name, from)
        onCreated(name, out.notes ?? [])
      }}
      onClose={onClose}
    />
  )
}

function ServiceRow({ service: s, node }: { service: Service; node?: Node }) {
  const h = diagnose(s, node)
  return (
    <li>
      <Link to={servicePath(s.project, s.environment, s.name)} className="grid grid-cols-[1fr_auto] items-center gap-x-6 gap-y-1 px-5 py-3 hover:bg-zinc-900 sm:grid-cols-[minmax(10rem,1fr)_minmax(10rem,2fr)_auto]">
        <div className="font-medium text-zinc-100">{s.name}</div>
        <div className="order-3 col-span-2 truncate font-mono text-xs text-zinc-500 sm:order-none sm:col-span-1">
          {sourceOf(s) || '—'}
          {s.domains[0] && <span className="text-zinc-400"> · {s.domains[0].host}</span>}
        </div>
        <div className="text-sm"><Status tone={h.tone}>{h.label}</Status></div>
      </Link>
    </li>
  )
}

export function NodeLine({ node: n, services }: { node: Node; services: number }) {
  return (
    <li className="flex items-center justify-between gap-4 px-5 py-2.5 text-sm">
      <div className="min-w-0">
        <Status tone={n.connected ? 'ok' : 'warn'}>
          <span className="text-zinc-100">{n.hostname}</span>
        </Status>
        <div className="ml-4 truncate font-mono text-xs text-zinc-500">{n.id}</div>
      </div>
      <div className="shrink-0 text-right text-xs text-zinc-400">
        {services} service{services === 1 ? '' : 's'}
        {n.builder && <div className="text-sky-300">builder</div>}
      </div>
    </li>
  )
}

// sensitive matches variable names that usually hold credentials.
const sensitive = /PASSWORD|SECRET|TOKEN|API_?KEY|PRIVATE|DATABASE_URL|DSN|CREDENTIALS/i

// exposed lists the plain variables of an environment's services that look
// like credentials: previews get them, where secrets stay behind.
export function exposed(services: Service[]): string[] {
  return services.flatMap((s) =>
    Object.entries(s.spec.env ?? {})
      .filter(([k, v]) => sensitive.test(k) && !v.includes('${{'))
      .map(([k]) => `${s.name}'s ${k}`),
  )
}

// Previews lists a project's pull request previews, under its services.
function Previews({ project: p, services, byNode }: {
  project: Project
  services: Service[]
  byNode: Map<string, Node>
}) {
  const [remove, setRemove] = useState<Environment | null>(null)
  const settings = p.previews!
  const base = settings.base || PRODUCTION
  const previews = (p.environments ?? []).filter((e) => e.preview)
  const leaks = exposed(services.filter((s) => s.environment === base))
  return (
    <div className="border-t border-zinc-800">
      <div className="flex flex-wrap items-baseline justify-between gap-2 px-5 pt-3 text-xs uppercase tracking-wide text-zinc-500">
        <span>Pull request previews · {previews.length} of at most {settings.max}</span>
        <span className="normal-case tracking-normal">copies of {base}, without its secrets</span>
      </div>
      {leaks.length > 0 && (
        <div role="note" className="mx-5 mt-3 rounded-lg border border-amber-900 bg-amber-950/30 px-4 py-2.5 text-sm text-amber-200">
          Previews copy {base}'s plain variables, including {leaks.slice(0, 3).join(', ')}{leaks.length > 3 && ` and ${leaks.length - 3} more`}.
          Make credentials secrets so previews never get them: <Code>slip env set --project {p.name} --secret SERVICE KEY</Code>.
        </div>
      )}
      {previews.length === 0 ? (
        <div className="px-5 py-4 text-sm text-zinc-500">
          No previews. A pull request into a git service's branch makes one, served at{' '}
          <span className="font-mono text-zinc-400">&lt;service&gt;-{p.name}-pr-&lt;N&gt;.{settings.domain}</span>.
        </div>
      ) : (
        <ul className="divide-y divide-zinc-800">
          {previews.map((e) => {
            const info = e.preview!
            const list = services.filter((s) => s.environment === e.name)
            const h = worst(list, byNode)
            const url = list.find((s) => s.domains[0])?.domains[0]?.host
            return (
              <li key={e.name} className="grid gap-x-6 gap-y-1 px-5 py-3 sm:grid-cols-[minmax(10rem,1fr)_minmax(10rem,2fr)_auto] sm:items-center">
                <div className="min-w-0">
                  {info.url ? (
                    <a href={info.url} target="_blank" rel="noreferrer" className="font-medium text-zinc-100 hover:underline">
                      #{info.pr} ↗
                    </a>
                  ) : (
                    <span className="font-medium text-zinc-100">#{info.pr}</span>
                  )}{' '}
                  <span className="text-sm text-zinc-400">{info.title}</span>
                  <div className="truncate font-mono text-xs text-zinc-500">
                    {info.branch} · {shortCommit(info.commit)}{info.author && <> · {info.author}</>}
                  </div>
                </div>
                <div className="min-w-0 text-sm">
                  {url && (
                    <a href={`https://${url}`} target="_blank" rel="noreferrer" className="block truncate font-mono text-xs text-zinc-300 hover:underline">
                      {url}
                    </a>
                  )}
                  <div className="flex flex-wrap gap-x-3 text-xs">
                    {list.map((s) => (
                      <Link key={s.id} to={servicePath(s.project, s.environment, s.name)} className="text-zinc-400 hover:text-zinc-100">{s.name}</Link>
                    ))}
                  </div>
                </div>
                <div className="flex items-center gap-4 text-sm">
                  {h && <Status tone={h.tone}>{h.label}</Status>}
                  <span className="text-xs text-zinc-500">expires <Time iso={info.expires_at} /></span>
                  <Button variant="ghost" className="text-xs" onClick={() => setRemove(e)}>Remove</Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
      <div className="h-2" />
      {remove && (
        <Confirm
          title={`Remove preview ${p.name}/${remove.name}?`}
          body={<>Its services and volumes are deleted, and its pull request comment says so. The next push to pull request #{remove.preview!.pr} makes it again.</>}
          confirm="Remove preview"
          danger
          onConfirm={() => api.removePreview(p.name, remove.name)}
          onClose={() => setRemove(null)}
        />
      )}
    </div>
  )
}
