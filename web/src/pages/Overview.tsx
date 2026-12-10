import { api, type Node, type Service } from '../api'
import { diagnose, sourceOf } from '../diagnose'
import { useResource } from '../live'
import { Link, servicePath } from '../router'
import { Card, Empty, ErrorNote, Status, StatusDot, type Tone } from '../ui'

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

export function Overview() {
  const { data, error } = useCluster()
  if (error && !data) return <ErrorNote>{error}</ErrorNote>
  if (!data) return <div className="text-sm text-zinc-500">Loading…</div>
  const { services, nodes, projects } = data
  const byNode = new Map(nodes.map((n) => [n.id, n]))
  const health = new Map(services.map((s) => [s.id, diagnose(s, s.node_id ? byNode.get(s.node_id) : undefined)]))
  const failing = services.filter((s) => health.get(s.id)!.tone === 'bad').length
  const busy = services.filter((s) => health.get(s.id)!.tone === 'busy').length
  const connected = nodes.filter((n) => n.connected).length
  const domains = services.flatMap((s) => s.domains.map((d) => ({ ...d, service: s })))

  return (
    <div className="space-y-8">
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <Stat label="Services" value={services.length} sub={`in ${projects.length} project${projects.length === 1 ? '' : 's'}`} />
        <Stat label="Need attention" value={failing} tone={failing ? 'bad' : 'ok'} sub={busy ? `${busy} deploying or building` : 'nothing in flight'} />
        <Stat label="Servers" value={`${connected}/${nodes.length}`} tone={connected === nodes.length ? 'ok' : 'warn'} sub="connected" />
        <Stat label="Domains" value={domains.length} sub="with automatic HTTPS" />
      </div>

      {projects.map((p) => {
        const list = services.filter((s) => s.project === p.name)
        return (
          <Card key={p.id} title={<span><span className="text-zinc-500">Project</span> {p.name}</span>}>
            {list.length === 0 ? (
              <Empty>
                No services. Start one with <code className="text-zinc-300">slip run --project {p.name} --name web --image nginx:1.27</code>
              </Empty>
            ) : (
              <ul className="divide-y divide-zinc-800">
                {list.map((s) => (
                  <ServiceRow key={s.id} service={s} node={s.node_id ? byNode.get(s.node_id) : undefined} />
                ))}
              </ul>
            )}
          </Card>
        )
      })}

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
                  <Link to={servicePath(d.service.project, d.service.name)} className="shrink-0 text-zinc-400 hover:text-zinc-100">
                    {d.service.project}/{d.service.name}:{d.port || 80}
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

function ServiceRow({ service: s, node }: { service: Service; node?: Node }) {
  const h = diagnose(s, node)
  return (
    <li>
      <Link to={servicePath(s.project, s.name)} className="grid grid-cols-[1fr_auto] items-center gap-x-6 gap-y-1 px-5 py-3 hover:bg-zinc-900 sm:grid-cols-[minmax(10rem,1fr)_minmax(10rem,2fr)_auto]">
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
