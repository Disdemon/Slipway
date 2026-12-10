import { useCluster } from './Overview'
import { Link, label, servicePath } from '../router'
import { Card, Code, Empty, ErrorNote, Status, Time } from '../ui'

const gib = (b: number) => `${Math.round((b / (1 << 30)) * 10) / 10} GiB`

export function Servers() {
  const { data, error } = useCluster()
  if (error && !data) return <ErrorNote>{error}</ErrorNote>
  if (!data) return <div className="text-sm text-zinc-500">Loading…</div>
  const { nodes, services } = data
  return (
    <div className="space-y-6">
      <h1 className="text-2xl font-semibold tracking-tight">Servers</h1>
      {nodes.length === 0 && (
        <Card>
          <Empty>No servers yet. Run <Code>slip token create</Code> and follow the join command it prints.</Empty>
        </Card>
      )}
      {nodes.map((n) => {
        const here = services.filter((s) => s.node_id === n.id)
        return (
          <Card
            key={n.id}
            title={<Status tone={n.connected ? 'ok' : 'warn'}><span className="text-zinc-100">{n.hostname}</span></Status>}
            actions={<span className="font-mono text-xs text-zinc-500">{n.id}</span>}
          >
            <dl className="grid grid-cols-2 gap-x-6 gap-y-3 px-5 py-4 text-sm sm:grid-cols-4">
              <div><dt className="text-xs text-zinc-500">Connection</dt><dd>{n.connected ? 'connected' : <>last seen <Time iso={n.last_seen} /></>}</dd></div>
              <div><dt className="text-xs text-zinc-500">Platform</dt><dd>{n.os}/{n.arch}</dd></div>
              <div><dt className="text-xs text-zinc-500">Agent</dt><dd className="font-mono text-xs">{n.agent_version}</dd></div>
              <div>
                <dt className="text-xs text-zinc-500">Edge proxy</dt>
                <dd>{n.proxy ? <Status tone={n.proxy.state === 'running' ? 'ok' : n.proxy.state === 'failed' ? 'bad' : 'busy'}>{n.proxy.state}</Status> : '—'}</dd>
              </div>
              <div className="col-span-2">
                <dt className="text-xs text-zinc-500">Builder</dt>
                <dd>{n.builder ? `${n.builder.cpu_millis ? n.builder.cpu_millis / 1000 + ' CPU' : 'half the cores'}, ${n.builder.memory_bytes ? gib(n.builder.memory_bytes) : 'half the memory'}` : <span className="text-zinc-400">no — <Code>slip nodes builder {n.id}</Code></span>}</dd>
              </div>
              <div className="col-span-2"><dt className="text-xs text-zinc-500">Joined</dt><dd><Time iso={n.enrolled_at} /></dd></div>
            </dl>
            {n.proxy?.message && <div className="mx-5 mb-4"><ErrorNote>{n.proxy.message}</ErrorNote></div>}
            <div className="border-t border-zinc-800 px-5 py-3 text-sm">
              {here.length === 0 ? (
                <span className="text-zinc-500">No services.</span>
              ) : (
                <div className="flex flex-wrap gap-2">
                  {here.map((s) => (
                    <Link key={s.id} to={servicePath(s.project, s.environment, s.name)} className="rounded-md border border-zinc-800 px-2 py-0.5 text-zinc-300 hover:border-zinc-600">
                      {label(s)}
                    </Link>
                  ))}
                </div>
              )}
            </div>
          </Card>
        )
      })}
    </div>
  )
}
