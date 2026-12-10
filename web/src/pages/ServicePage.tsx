import { useEffect, useRef, useState } from 'react'
import { api, PRODUCTION, type Build, type Deploy, type Preview, type Service } from '../api'
import { diagnose, sourceOf } from '../diagnose'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, Card, Code, Confirm, Empty, ErrorNote, Status, Time, duration, shortCommit, type Tone } from '../ui'

type Action = { title: string; body: React.ReactNode; confirm: string; danger?: boolean; run: () => Promise<void> }

export function ServicePage({ project, env, name }: { project: string; env: string; name: string }) {
  const res = useResource(async () => {
    const service = await api.service(project, env, name)
    const [deploys, builds, nodes, projects] = await Promise.all([
      api.deploys(project, env, name),
      service.git ? api.builds(project, env, name) : Promise.resolve([] as Build[]),
      api.nodes(),
      service.preview ? api.projects() : Promise.resolve([]),
    ])
    const p = projects.find((p) => p.name === project)
    const preview = p?.environments?.find((e) => e.name === env)?.preview
    return { service, deploys, builds, node: nodes.find((n) => n.id === service.node_id), preview, base: p?.previews?.base || PRODUCTION }
  }, [project, env, name])
  const [action, setAction] = useState<Action | null>(null)
  const [logOf, setLogOf] = useState<number | null>(null)
  // The palette opens an action here with ?do=redeploy or ?do=build.
  const [requested, setRequested] = useState(() => new URLSearchParams(window.location.search).get('do'))
  useEffect(() => {
    if (requested) window.history.replaceState(null, '', window.location.pathname)
  }, [requested])

  if (res.error && !res.data) {
    return (
      <div className="space-y-4">
        <Link to="/" className="text-sm text-zinc-400 hover:text-zinc-100">← Overview</Link>
        <ErrorNote>{res.error}</ErrorNote>
      </div>
    )
  }
  if (!res.data) return <div className="text-sm text-zinc-500">Loading…</div>
  const { service: s, deploys, builds, node, preview, base } = res.data
  const health = diagnose(s, node, deploys, builds)
  const latestBuild = builds[0]
  const shownLog = logOf ?? (latestBuild && (latestBuild.status === 'running' || latestBuild.status === 'queued' || latestBuild.status === 'failed') ? latestBuild.number : null)

  const redeploy: Action = {
    title: `Redeploy ${s.name}?`,
    body: <>Slipway starts fresh containers of the current spec as deploy #{s.deploy.number + 1}. They take traffic only once they pass the health check.</>,
    confirm: 'Redeploy',
    run: async () => void (await api.redeploy(project, env, name)),
  }
  const build: Action = {
    title: `Build ${s.name}?`,
    body: <>Slipway builds the head of <Code>{s.git?.branch || 'main'}</Code> and deploys it if the build succeeds. A build in progress is canceled.</>,
    confirm: 'Build and deploy',
    run: async () => {
      const b = await api.startBuild(project, env, name)
      setLogOf(b.number)
    },
  }

  if (requested && !action) {
    if (requested === 'redeploy' && s.spec.image) setAction(redeploy)
    if (requested === 'build' && s.git) setAction(build)
    setRequested(null)
  }

  return (
    <div className="space-y-6">
      <div className="space-y-4">
        <Link to="/" className="text-sm text-zinc-400 hover:text-zinc-100">← {project}{env !== PRODUCTION && <> · {env}</>}</Link>
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 space-y-1">
            <h1 className="flex items-center gap-3 text-2xl font-semibold tracking-tight">
              {s.name}
              <span className={`rounded-md border px-2 py-0.5 text-xs font-normal ${env === PRODUCTION ? 'border-emerald-900 text-emerald-300' : 'border-sky-900 text-sky-300'}`}>
                {env}
              </span>
            </h1>
            <div className="truncate font-mono text-sm text-zinc-500">{sourceOf(s) || 'no image yet'}</div>
          </div>
          <div className="flex flex-wrap gap-2">
            {s.domains[0] && (
              <a href={`https://${s.domains[0].host}`} target="_blank" rel="noreferrer"
                className="rounded-lg border border-zinc-700 px-3 py-1.5 text-sm text-zinc-200 hover:border-zinc-500">
                Open {s.domains[0].host} ↗
              </a>
            )}
            {s.git && <Button onClick={() => setAction(build)}>Build &amp; deploy</Button>}
            <Button onClick={() => setAction(redeploy)} disabled={!s.spec.image}>Redeploy</Button>
          </div>
        </div>
      </div>

      {preview && <PreviewBanner preview={preview} base={base} />}

      <HealthPanel tone={health.tone} label={health.label} detail={health.detail} />

      <div className="grid gap-6 lg:grid-cols-3">
        <div className="space-y-6 lg:col-span-2">
          {s.git && (
            <Card title="Builds">
              <BuildList builds={builds} selected={shownLog} onSelect={(n) => setLogOf(n === shownLog ? -1 : n)} />
              {shownLog !== null && shownLog > 0 && <BuildLog project={project} env={env} name={name} number={shownLog} />}
            </Card>
          )}
          <Card title="Deploys">
            <DeployList
              deploys={deploys}
              current={s.deploy.number}
              onRollback={(d) =>
                setAction({
                  title: `Roll back to deploy #${d.number}?`,
                  body: <>Slipway deploys the spec of #{d.number} (<Code>{d.spec.image}</Code>) as a new deploy, health-checked like any other.</>,
                  confirm: `Roll back to #${d.number}`,
                  danger: true,
                  run: async () => void (await api.rollback(project, env, name, d.number)),
                })
              }
            />
          </Card>
        </div>
        <div className="space-y-6">
          <Details s={s} nodeName={node?.hostname} />
          <EnvEditor key={`v${s.deploy.number}`} service={s} onSave={(vars, count) =>
            setAction({
              title: 'Save variables?',
              body: <>{count} change{count === 1 ? '' : 's'}. Slipway deploys them as deploy #{s.deploy.number + 1}, health-checked, with the services that refer to them; if it fails, the service rolls back.</>,
              confirm: 'Save and deploy',
              run: async () => void (await api.setEnv(project, env, name, { env: vars })),
            })
          } />
          <Secrets key={`s${s.deploy.number}`} service={s} onSave={(secrets, count, moved) =>
            setAction({
              title: 'Save secrets?',
              body: <>{count} change{count === 1 ? '' : 's'}. Slipway never shows a secret's value again, and never copies it into another environment or a preview. The change deploys as deploy #{s.deploy.number + 1}.</>,
              confirm: 'Save and deploy',
              run: async () => {
                const vars = { ...(s.spec.env ?? {}) }
                for (const k of moved) delete vars[k]
                await api.setEnv(project, env, name, moved.length ? { env: vars, secrets } : { secrets })
              },
            })
          } />
        </div>
      </div>

      {action && (
        <Confirm
          title={action.title}
          body={action.body}
          confirm={action.confirm}
          danger={action.danger}
          onConfirm={async () => {
            await action.run()
            res.reload()
          }}
          onClose={() => setAction(null)}
        />
      )}
    </div>
  )
}

function HealthPanel({ tone, label, detail }: { tone: Tone; label: string; detail?: string }) {
  const border = { ok: 'border-emerald-900/70', busy: 'border-sky-900/70', warn: 'border-amber-900/70', bad: 'border-rose-900', idle: 'border-zinc-800' }[tone]
  const bg = { ok: 'bg-emerald-950/20', busy: 'bg-sky-950/20', warn: 'bg-amber-950/20', bad: 'bg-rose-950/30', idle: 'bg-zinc-900/40' }[tone]
  return (
    <div className={`rounded-xl border ${border} ${bg} px-5 py-4`} role={tone === 'bad' ? 'alert' : 'status'}>
      <div className="text-base font-medium"><Status tone={tone}>{label}</Status></div>
      {detail && <pre className="mt-2 whitespace-pre-wrap break-words font-sans text-sm text-zinc-300">{detail}</pre>}
    </div>
  )
}

const deployTone = (d: Deploy): Tone =>
  ({ pending: 'busy', succeeded: 'ok', failed: 'bad', superseded: 'idle' } as const)[d.status]

function DeployList({ deploys, current, onRollback }: { deploys: Deploy[]; current: number; onRollback: (d: Deploy) => void }) {
  if (deploys.length === 0) return <Empty>No deploys yet.</Empty>
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead className="text-left text-xs uppercase tracking-wide text-zinc-500">
          <tr><th className="px-5 py-2 font-medium">Deploy</th><th className="px-3 py-2 font-medium">Status</th><th className="px-3 py-2 font-medium">Image</th><th className="px-3 py-2 font-medium">When</th><th className="px-5 py-2" /></tr>
        </thead>
        <tbody className="divide-y divide-zinc-800">
          {deploys.map((d) => (
            <tr key={d.number} className="align-top">
              <td className="px-5 py-2.5 tabular-nums text-zinc-300">#{d.number}{d.number === current && <span className="ml-2 text-xs text-zinc-500">latest</span>}</td>
              <td className="px-3 py-2.5">
                <Status tone={deployTone(d)}>{d.status}</Status>
                {(d.message || d.rollback_of) && (
                  <div className="mt-0.5 max-w-sm text-xs text-zinc-500">
                    {d.rollback_of ? `${d.automatic ? 'automatic ' : ''}rollback to #${d.rollback_of}` : ''}
                    {d.rollback_of && d.message ? ': ' : ''}
                    {d.message}
                  </div>
                )}
              </td>
              <td className="max-w-48 truncate px-3 py-2.5 font-mono text-xs text-zinc-400" title={d.spec.image}>{d.spec.image}</td>
              <td className="whitespace-nowrap px-3 py-2.5 text-zinc-400"><Time iso={d.created_at} /></td>
              <td className="px-5 py-2.5 text-right">
                {d.status === 'succeeded' && d.number !== current && (
                  <Button variant="ghost" className="px-2 py-0.5 text-xs" onClick={() => onRollback(d)}>Roll back</Button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

const buildTone = (b: Build): Tone =>
  ({ queued: 'busy', running: 'busy', succeeded: 'ok', failed: 'bad', canceled: 'idle' } as const)[b.status ?? 'queued']

function BuildList({ builds, selected, onSelect }: { builds: Build[]; selected: number | null; onSelect: (n: number) => void }) {
  if (builds.length === 0) return <Empty>No builds yet.</Empty>
  return (
    <ul className="divide-y divide-zinc-800 text-sm">
      {builds.slice(0, 8).map((b) => (
        <li key={b.number}>
          <button type="button" onClick={() => onSelect(b.number)} aria-expanded={selected === b.number}
            className={`grid w-full grid-cols-[4rem_7rem_1fr_auto] items-center gap-3 px-5 py-2.5 text-left hover:bg-zinc-900 ${selected === b.number ? 'bg-zinc-900' : ''}`}>
            <span className="tabular-nums text-zinc-300">#{b.number}</span>
            <Status tone={buildTone(b)}>{b.status}</Status>
            <span className="min-w-0 truncate text-zinc-400">
              <span className="font-mono text-xs text-zinc-500">{shortCommit(b.commit)}</span> {b.title || b.message || b.trigger}
              {b.deploy ? <span className="text-zinc-500"> → deploy #{b.deploy}</span> : null}
            </span>
            <span className="whitespace-nowrap text-xs text-zinc-500">{b.finished_at ? duration(b.started_at, b.finished_at) : <Time iso={b.created_at} />}</span>
          </button>
        </li>
      ))}
    </ul>
  )
}

function BuildLog({ project, env, name, number }: { project: string; env: string; name: string; number: number }) {
  const { data, error } = useResource(() => api.build(project, env, name, number), [project, env, name, number])
  const ref = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  useEffect(() => {
    const el = ref.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [data?.log])
  if (error) return <div className="border-t border-zinc-800 p-4"><ErrorNote>{error}</ErrorNote></div>
  const missing = data ? data.log_size - (data.log?.length ?? 0) : 0
  return (
    <div className="border-t border-zinc-800">
      <pre ref={ref} onScroll={(e) => {
        const el = e.currentTarget
        follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
      }} className="max-h-96 overflow-auto bg-black/40 px-5 py-3 font-mono text-xs leading-relaxed text-zinc-300" aria-label={`Log of build #${number}`}>
        {!data ? 'Loading…' : (
          <>
            {missing > 0 && <span className="text-zinc-500">[… {missing.toLocaleString()} earlier bytes not kept …]{'\n'}</span>}
            {data.log || (data.status === 'queued' ? 'Waiting for the builder…' : 'No output.')}
          </>
        )}
      </pre>
    </div>
  )
}

function Details({ s, nodeName }: { s: Service; nodeName?: string }) {
  const rows: [string, React.ReactNode][] = [
    ['Server', s.node_id ? <span>{nodeName ?? s.node_id}{s.pinned_node && <span className="text-zinc-500"> (pinned)</span>}</span> : '—'],
    ['Image', <span className="break-all font-mono text-xs">{s.spec.image || '—'}</span>],
  ]
  if (s.git) {
    rows.push(['Repository', <span className="break-all font-mono text-xs">{s.git.repository}</span>])
    rows.push(['Branch', s.git.branch || 'main'])
    if (s.git.context || s.git.dockerfile) rows.push(['Dockerfile', <span className="font-mono text-xs">{[s.git.context, s.git.dockerfile || 'Dockerfile'].filter(Boolean).join('/')}</span>])
  }
  if (s.domains.length) rows.push(['Domains', <span className="space-y-0.5">{s.domains.map((d) => <div key={d.host} className="font-mono text-xs">{d.host} → :{d.port || 80}</div>)}</span>])
  if (s.spec.ports?.length) rows.push(['Ports', <span className="font-mono text-xs">{s.spec.ports.map((p) => `${p.host_port}→${p.container_port}`).join(', ')}</span>])
  rows.push(['Health check', s.spec.health?.path ? <span className="font-mono text-xs">GET {s.spec.health.path}</span> : 'TCP connect'])
  if (s.spec.volumes?.length) rows.push(['Volumes', <span className="font-mono text-xs">{s.spec.volumes.map((v) => `${v.name}:${v.path}`).join(', ')}</span>])
  if (s.status?.container_id) rows.push(['Container', <span className="font-mono text-xs">{s.status.container_id.slice(0, 12)}</span>])
  return (
    <Card title="Details">
      <dl className="divide-y divide-zinc-800 text-sm">
        {rows.map(([k, v]) => (
          <div key={k} className="grid grid-cols-[7rem_1fr] gap-3 px-5 py-2.5">
            <dt className="text-zinc-500">{k}</dt>
            <dd className="min-w-0 text-zinc-200">{v}</dd>
          </div>
        ))}
      </dl>
    </Card>
  )
}

type Row = { id: number; key: string; value: string }

function EnvEditor({ service, onSave }: { service: Service; onSave: (env: Record<string, string>, changes: number) => void }) {
  const initial = Object.entries(service.spec.env ?? {}).sort(([a], [b]) => a.localeCompare(b))
  const [rows, setRows] = useState<Row[]>(() => initial.map(([key, value], id) => ({ id, key, value })))
  const [reveal, setReveal] = useState(false)
  const nextId = useRef(initial.length)
  const env: Record<string, string> = {}
  for (const r of rows) if (r.key.trim()) env[r.key.trim()] = r.value
  const keys = rows.map((r) => r.key.trim()).filter(Boolean)
  const duplicate = keys.find((k, i) => keys.indexOf(k) !== i)
  const invalid = keys.find((k) => k.includes('='))
  const before = service.spec.env ?? {}
  const changes =
    Object.keys(env).filter((k) => before[k] !== env[k]).length + Object.keys(before).filter((k) => !(k in env)).length
  const update = (id: number, patch: Partial<Row>) => setRows((rs) => rs.map((r) => (r.id === id ? { ...r, ...patch } : r)))

  return (
    <Card
      title="Variables"
      actions={rows.length > 0 && (
        <Button variant="ghost" className="px-2 py-0.5 text-xs" onClick={() => setReveal((v) => !v)}>{reveal ? 'Hide values' : 'Show values'}</Button>
      )}
    >
      <div className="space-y-2 p-4">
        {rows.length === 0 && <p className="text-sm text-zinc-500">No variables.</p>}
        {rows.map((r) => (
          <div key={r.id} className="flex gap-2">
            <input aria-label="Name" value={r.key} placeholder="NAME" spellCheck={false} onChange={(e) => update(r.id, { key: e.target.value })}
              className="w-2/5 min-w-0 rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1 font-mono text-xs text-zinc-100 focus:border-sky-500 focus:outline-none" />
            <input aria-label={`Value of ${r.key || 'variable'}`} value={r.value} placeholder="value" spellCheck={false}
              type={reveal ? 'text' : 'password'} autoComplete="off" onChange={(e) => update(r.id, { value: e.target.value })}
              className="min-w-0 flex-1 rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1 font-mono text-xs text-zinc-100 focus:border-sky-500 focus:outline-none" />
            <Button variant="ghost" className="px-2 py-0.5" aria-label={`Remove ${r.key || 'variable'}`}
              onClick={() => setRows((rs) => rs.filter((x) => x.id !== r.id))}>×</Button>
          </div>
        ))}
        {(duplicate || invalid) && <p className="text-xs text-rose-300">{duplicate ? `${duplicate} is listed twice.` : `${invalid}: a name cannot contain =.`}</p>}
        <p className="text-xs text-zinc-500">
          Refer to another service's variable as <Code>{'${{db.PASSWORD}}'}</Code>, or to where it runs as{' '}
          <Code>{'${{db.SLIPWAY_PRIVATE_HOST}}'}</Code>.
        </p>
        <div className="flex justify-between pt-2">
          <Button variant="ghost" className="px-2 text-xs" onClick={() => setRows((rs) => [...rs, { id: nextId.current++, key: '', value: '' }])}>+ Add variable</Button>
          <Button variant="primary" className="text-xs" disabled={changes === 0 || !!duplicate || !!invalid} onClick={() => onSave(env, changes)}>
            Save{changes ? ` ${changes} change${changes === 1 ? '' : 's'}` : ''}
          </Button>
        </div>
      </div>
    </Card>
  )
}

type SecretRow = { id: number; key: string; value: string }

// Secrets lists a service's secrets by name, and sets or removes them. Their
// values never come back from slipd.
function Secrets({ service, onSave }: { service: Service; onSave: (secrets: Record<string, string | null>, changes: number, moved: string[]) => void }) {
  const existing = service.secret_keys ?? []
  const [removed, setRemoved] = useState<Set<string>>(new Set())
  const [rows, setRows] = useState<SecretRow[]>([])
  const nextId = useRef(0)
  const change: Record<string, string | null> = {}
  for (const k of removed) change[k] = null
  for (const r of rows) if (r.key.trim() && r.value) change[r.key.trim()] = r.value
  const keys = rows.map((r) => r.key.trim()).filter(Boolean)
  // A plain variable of the same name moves to the secrets, in the same deploy.
  const moved = keys.filter((k) => k in (service.spec.env ?? {}))
  const invalid = keys.find((k) => k.includes('=') || k.startsWith('SLIPWAY_'))
  const changes = Object.keys(change).length
  const update = (id: number, patch: Partial<SecretRow>) => setRows((rs) => rs.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  return (
    <Card title="Secrets">
      <div className="space-y-2 p-4">
        {existing.length === 0 && rows.length === 0 && (
          <p className="text-sm text-zinc-500">No secrets. Keep passwords and keys here: copies of this environment and previews never get them.</p>
        )}
        {existing.map((k) => (
          <div key={k} className="flex items-center gap-2">
            <span className={`w-2/5 min-w-0 truncate font-mono text-xs ${removed.has(k) ? 'text-zinc-600 line-through' : 'text-zinc-100'}`}>{k}</span>
            <span className="flex-1 font-mono text-xs text-zinc-500">{removed.has(k) ? 'removed on save' : '••••••••'}</span>
            <Button variant="ghost" className="px-2 py-0.5 text-xs" onClick={() => setRemoved((s) => {
              const next = new Set(s)
              if (next.has(k)) next.delete(k)
              else next.add(k)
              return next
            })}>{removed.has(k) ? 'Keep' : 'Remove'}</Button>
          </div>
        ))}
        {rows.map((r) => (
          <div key={r.id} className="flex gap-2">
            <input aria-label="Secret name" value={r.key} placeholder="NAME" spellCheck={false} onChange={(e) => update(r.id, { key: e.target.value })}
              className="w-2/5 min-w-0 rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1 font-mono text-xs text-zinc-100 focus:border-sky-500 focus:outline-none" />
            <input aria-label={`Value of ${r.key || 'secret'}`} value={r.value} placeholder={existing.includes(r.key.trim()) ? 'new value' : 'value'}
              spellCheck={false} type="password" autoComplete="new-password" onChange={(e) => update(r.id, { value: e.target.value })}
              className="min-w-0 flex-1 rounded-md border border-zinc-800 bg-zinc-950 px-2 py-1 font-mono text-xs text-zinc-100 focus:border-sky-500 focus:outline-none" />
            <Button variant="ghost" className="px-2 py-0.5" aria-label={`Remove ${r.key || 'secret'}`}
              onClick={() => setRows((rs) => rs.filter((x) => x.id !== r.id))}>×</Button>
          </div>
        ))}
        {moved.length > 0 && <p className="text-xs text-zinc-400">{moved.join(', ')} {moved.length === 1 ? 'moves' : 'move'} from the variables to the secrets.</p>}
        {invalid && <p className="text-xs text-rose-300">{invalid}: names cannot contain = or start with SLIPWAY_.</p>}
        <div className="flex justify-between pt-2">
          <Button variant="ghost" className="px-2 text-xs" onClick={() => setRows((rs) => [...rs, { id: nextId.current++, key: '', value: '' }])}>+ Set secret</Button>
          <Button variant="primary" className="text-xs" disabled={changes === 0 || !!invalid} onClick={() => onSave(change, changes, moved)}>
            Save{changes ? ` ${changes} change${changes === 1 ? '' : 's'}` : ''}
          </Button>
        </div>
      </div>
    </Card>
  )
}

// PreviewBanner says a service belongs to a pull request's preview.
function PreviewBanner({ preview: p, base }: { preview: Preview; base: string }) {
  return (
    <div role="note" className="rounded-xl border border-violet-900 bg-violet-950/30 px-5 py-3 text-sm text-violet-100">
      <div>
        Preview of <Link to="/" className="font-medium underline-offset-2 hover:underline">{p.project}</Link>'s {base} for{' '}
        {p.url ? (
          <a href={p.url} target="_blank" rel="noreferrer" className="font-medium underline-offset-2 hover:underline">pull request #{p.pr} ↗</a>
        ) : (
          <>pull request #{p.pr}</>
        )}
        {p.title && <span className="text-violet-300"> · {p.title}</span>}
      </div>
      <div className="mt-1 text-violet-300">
        Built from <Code>{p.branch}</Code> at <Code>{shortCommit(p.commit)}</Code>. It is removed when the pull request
        closes, or <Time iso={p.expires_at} /> without a push. Each push replaces changes made here, and its volumes
        start empty and are thrown away. It has {base}'s variables, without its secrets.
      </div>
    </div>
  )
}
