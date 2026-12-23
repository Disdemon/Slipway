import { lazy, Suspense, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, PRODUCTION, type Build, type BuildScope, type Deploy, type EnvChange, type GitSource, type Node, type ReplicaStatus, type Service, type BuildSummary } from '../api'
import { kindOf, plural, privateHost } from '../cluster'
import { diagnose, sourceOf } from '../diagnose'
import { CronTab } from './Cron'
import { DatabaseTab, VolumeBackupsTab } from './Database'
import { DiagnosisTab, LogsTab, type DiagnoseStart } from './Diagnosis'
import { DomainsTab } from './Domains'
import { ServiceMetricsTab } from './Metrics'
import { activeMove, MoveStatus, ServerSection } from './Move'
import { CommandEditor, commandText, FilesEditor, HealthEditor, healthText, LimitsEditor, PortsEditor, StorageEditor, variablesOf } from './ServiceEditors'
import { useResource } from '../live'
import { useCan } from '../me'
import { navigate, projectPath, servicePath, type PanelTab } from '../router'
import { Button, Code, Confirm, CopyButton, ErrorNote, Host, Icon, Input, Pill, Status, Tabs, Time, duration, shortCommit, type Tone } from '../ui'
// The terminal loads only when opened: xterm.js is most of its weight.
const ShellTab = lazy(() => import('./Shell').then((m) => ({ default: m.ShellTab })))

type Action = { title: string; body: ReactNode; confirm: string; danger?: boolean; run: () => Promise<void> }

// ServicePanel is a service's page, opened beside the canvas like Railway's.
export function ServicePanel({ project, env, name, tab, siblings, onClose }: {
  project: string
  env: string
  name: string
  tab: PanelTab
  siblings: Service[]
  onClose: () => void
}) {
  const res = useResource(async () => {
    const service = await api.service(project, env, name)
    const [deploys, builds, nodes] = await Promise.all([
      api.deploys(project, env, name),
      service.git ? api.builds(project, env, name) : Promise.resolve([] as Build[]),
      api.nodes(),
    ])
    return { service, deploys, builds, nodes, node: nodes.find((n) => n.id === service.node_id) }
  }, [project, env, name])
  const [action, setAction] = useState<Action | null>(null)
  const [logOf, setLogOf] = useState<number | null>(null)
  const [diagnoseStart, setDiagnoseStart] = useState<DiagnoseStart | null>(null)
  // Viewers look; Developers and up change things.
  const deploy = useCan('developer')
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement
      if (e.key === 'Escape' && !t.closest('dialog') && !/^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName)) onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const shell = (children: ReactNode) => (
    <aside aria-label={`Service ${name}`}
      className="slide-in absolute inset-y-0 right-0 z-20 flex w-full max-w-[760px] flex-col border-l border-line-strong bg-panel shadow-[-24px_0_60px_var(--panel-shadow)]">
      {children}
    </aside>
  )
  if (res.error && !res.data) {
    return shell(
      <div className="space-y-4 p-6">
        <div className="flex justify-end"><CloseButton onClose={onClose} /></div>
        <ErrorNote>{res.error}</ErrorNote>
      </div>,
    )
  }
  if (!res.data) return shell(<div className="p-6 text-sm text-zinc-500">Loading…</div>)

  const { service: s, deploys, builds, nodes, node } = res.data
  const health = diagnose(s, node, deploys, builds)
  const k = kindOf(s)
  const go = (t: PanelTab) => navigate(servicePath(project, env, name, t), { replace: true, keepScroll: true })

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
      go('deployments')
    },
  }

  return shell(
    <>
      <header className="shrink-0 space-y-4 border-b border-line px-6 pt-5">
        <div className="flex flex-wrap items-start gap-x-3.5 gap-y-3 sm:flex-nowrap">
          <span className={`grid size-11 shrink-0 place-items-center rounded-xl ring-1 ${k.tint}`}><Icon name={k.icon} className="size-5" /></span>
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <h2 className="truncate text-xl font-semibold tracking-tight">{s.name}</h2>
              <Pill tone={env === PRODUCTION ? 'ok' : s.preview ? 'accent' : 'busy'}>{env}</Pill>
            </div>
            <div className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs text-zinc-500 sm:flex-nowrap">
              <span className="truncate font-mono">{sourceOf(s) || 'no image yet'}</span>
              {s.domains[0] && (
                <a href={`https://${s.domains[0].host}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1 text-zinc-300 hover:text-zinc-50 sm:shrink-0">
                  <Icon name="globe" className="size-3.5" /><span className="truncate">{s.domains[0].host}</span><Icon name="external" className="size-3" />
                </a>
              )}
              {deploy && !s.domains[0] && !s.database && (
                <button type="button" onClick={() => go('domains')} className="flex shrink-0 items-center gap-1 text-accent-strong hover:underline">
                  <Icon name="globe" className="size-3.5" />Add a domain
                </button>
              )}
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1.5 max-sm:order-last max-sm:w-full">
            {deploy && s.git && <Button size="sm" variant="accent" onClick={() => setAction(build)}><Icon name="rocket" className="size-3.5" /> Deploy latest</Button>}
            {deploy && <Button size="sm" onClick={() => setAction(redeploy)} disabled={!s.spec.image || !!activeMove(s)}><Icon name="refresh" className="size-3.5" /> Redeploy</Button>}
          </div>
          <CloseButton onClose={onClose} />
        </div>
        {(!activeMove(s) || activeMove(s)?.status === 'preparing') && <HealthStrip tone={health.tone} label={health.label} detail={health.detail}
          onDiagnose={deploy && health.tone === 'bad' ? () => { setDiagnoseStart({}); go('diagnosis') } : undefined}
          onLimit={deploy && /out of memory/.test(health.detail ?? '') ? () => {
            go('settings')
            window.setTimeout(() => document.getElementById('memory-and-cpu')?.scrollIntoView({ block: 'start' }), 150)
          } : undefined} />}
        <MoveStatus s={s} nodes={nodes} canEdit={deploy} onChanged={res.reload} onSettings={() => {
          go('settings')
          window.setTimeout(() => document.getElementById('server')?.scrollIntoView({ block: 'start' }), 150)
        }} />
        {s.maintenance?.enabled && (
          <div role="status" className="flex items-center justify-between gap-3 rounded-lg border border-accent/50 bg-accent/10 px-3.5 py-2 text-sm">
            <Status tone="warn"><span className="font-medium">In maintenance: visitors get a 503 page</span></Status>
            <Button size="sm" variant="ghost" className="-my-1" onClick={() => go('domains')}>Manage</Button>
          </div>
        )}
        <Tabs className="-mx-6 -mb-0.5 h-[41px] overflow-x-auto px-6 pb-px [scrollbar-width:none] max-sm:pr-12 max-sm:[mask-image:linear-gradient(to_right,black_calc(100%-3rem),transparent)] [&>button]:shrink-0 [&>button]:whitespace-nowrap [&>button]:px-2.5" value={tab} onChange={go} tabs={[
          { id: 'deployments', label: 'Deployments' },
          { id: 'logs', label: 'Logs' },
          ...(deploy ? [{ id: 'shell' as const, label: 'Shell' }] : []),
          ...(!s.database ? [{ id: 'cron' as const, label: 'Cron' }] : []),
          { id: 'metrics', label: 'Metrics' },
          { id: 'diagnosis', label: 'Diagnosis' },
          { id: 'variables', label: <>Variables <span className="ml-1 text-xs text-zinc-500">{Object.keys(variablesOf(s).env).length + variablesOf(s).secrets.length}</span></> },
          ...(!s.database ? [{ id: 'domains' as const, label: 'Domains' }] : []),
          ...(s.database ? [{ id: 'database' as const, label: 'Database' }] : []),
          ...(!s.database && s.spec.volumes?.length ? [{ id: 'backups' as const, label: 'Backups' }] : []),
          { id: 'settings', label: 'Settings' },
        ]} />
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        {tab === 'deployments' && (
          <div className="space-y-6 p-6">
            {s.git && (
              <Section title="Builds" hint={`from ${s.git.branch || 'main'}`}>
                <BuildList builds={builds} selected={logOf ?? defaultLog(builds)} onSelect={(n) => setLogOf(n === (logOf ?? defaultLog(builds)) ? -1 : n)}
                  project={project} env={env} name={name} />
              </Section>
            )}
            <Section title="Deploys" hint="each change is a health-checked deploy">
              {s.git && heldByCI(s.build) && <HeldCommit b={s.build} />}
              <DeployList deploys={deploys} current={s.deploy.number} service={s}
                onDiagnose={deploy ? (d) => { setDiagnoseStart({ subject: 'deploy', number: d.number }); go('diagnosis') } : undefined}
                onRollback={!deploy ? undefined : (d) => setAction({
                title: `Roll back to deploy #${d.number}?`,
                body: <>Slipway deploys the spec of #{d.number} (<Code>{d.spec.image}</Code>) as a new deploy, health-checked like any other.</>,
                confirm: `Roll back to #${d.number}`,
                danger: true,
                run: async () => void (await api.rollback(project, env, name, d.number)),
              })} />
            </Section>
          </div>
        )}
        {tab === 'variables' && !deploy && <ReadOnlyVariables s={s} />}
        {tab === 'variables' && deploy && (
          // A change only builds get makes no deploy, so build_vars is part of the key.
          <Variables key={`${s.deploy.number}:${(s.secret_keys ?? []).join(',')}:${JSON.stringify(s.build_vars ?? {})}`} service={s} siblings={siblings}
            onSave={async (change) => {
              await api.setEnv(project, env, name, change)
              res.reload()
            }} />
        )}
        {tab === 'logs' && <LogsTab s={s} />}
        {tab === 'shell' && deploy && (
          <Suspense fallback={<div className="p-6 text-sm text-zinc-500">Loading…</div>}><ShellTab key={s.id} s={s} /></Suspense>
        )}
        {tab === 'cron' && !s.database && <CronTab key={s.id} s={s} deploy={deploy} />}
        {tab === 'metrics' && <ServiceMetricsTab s={s} />}
        {tab === 'diagnosis' && <DiagnosisTab s={s} start={diagnoseStart} onStarted={() => setDiagnoseStart(null)} />}
        {tab === 'domains' && !s.database && <DomainsTab key={s.id} s={s} canEdit={deploy} onChanged={res.reload} />}
        {tab === 'database' && s.database && <DatabaseTab s={s} onChanged={res.reload} />}
        {tab === 'backups' && !s.database && !!s.spec.volumes?.length && <VolumeBackupsTab key={s.id} s={s} onChanged={res.reload} />}
        {tab === 'settings' && <ServiceSettings s={s} nodes={nodes} canScale={deploy} onScaled={res.reload} onDelete={!deploy ? undefined : () => setAction({
          title: `Delete ${s.name}?`,
          body: <>Its containers stop and it is removed from {env}. Its volumes stay on the server. Services that refer to it must stop first.</>,
          confirm: `Delete ${s.name}`,
          danger: true,
          run: async () => {
            await api.deleteService(project, env, name)
            navigate(projectPath(project, env))
          },
        })} />}
      </div>

      {action && (
        <Confirm title={action.title} body={action.body} confirm={action.confirm} danger={action.danger}
          onConfirm={async () => {
            await action.run()
            res.reload()
          }}
          onClose={() => setAction(null)} />
      )}
    </>,
  )
}

const defaultLog = (builds: Build[]) => {
  const b = builds[0]
  return b && (b.status === 'running' || b.status === 'queued' || b.status === 'failed' || b.status === 'waiting' || b.status === 'ci_failed') ? b.number : null
}

function CloseButton({ onClose }: { onClose: () => void }) {
  return (
    <button type="button" aria-label="Close" title="Close (Esc)" onClick={onClose} className="rounded-lg p-1.5 text-zinc-500 hover:bg-hover hover:text-zinc-100">
      <Icon name="x" />
    </button>
  )
}

function Section({ title, hint, actions, children }: { title: string; hint?: string; actions?: ReactNode; children: ReactNode }) {
  return (
    <section>
      <div className="mb-2.5 flex items-baseline gap-2">
        <h3 className="text-sm font-medium text-zinc-200">{title}</h3>
        {hint && <span className="text-xs text-zinc-500">{hint}</span>}
        {actions && <div className="ml-auto flex items-center gap-1.5">{actions}</div>}
      </div>
      {children}
    </section>
  )
}

function HealthStrip({ tone, label, detail, onDiagnose, onLimit }: { tone: Tone; label: string; detail?: string; onDiagnose?: () => void; onLimit?: () => void }) {
  const style = {
    ok: 'border-emerald-900/60 bg-emerald-950/20',
    busy: 'border-sky-900/60 bg-sky-950/20',
    warn: 'border-amber-900/60 bg-amber-950/20',
    bad: 'border-rose-900 bg-rose-950/30',
    idle: 'border-line bg-raised/50',
  }[tone]
  return (
    <div className={`rounded-lg border px-3.5 py-2.5 text-sm ${style}`} role={tone === 'bad' ? 'alert' : 'status'}>
      <div className="flex items-center gap-2 max-sm:flex-wrap">
        <Status tone={tone}><span className="font-medium">{label}</span></Status>
        {(onDiagnose || onLimit) && (
          <span className="-my-1 flex shrink-0 items-center gap-1 sm:ml-auto">
            {onLimit && <Button size="sm" variant="ghost" onClick={onLimit}>Memory settings</Button>}
            {onDiagnose && <Button size="sm" variant="ghost" onClick={onDiagnose}><Icon name="sparkle" className="size-3.5" /> Diagnose</Button>}
          </span>
        )}
      </div>
      {detail && <pre className="mt-1 max-h-24 overflow-y-auto whitespace-pre-wrap break-words pl-4 font-sans text-xs text-zinc-400">{detail}</pre>}
    </div>
  )
}

const deployPill = (d: Deploy, current: number): [Tone | 'accent', string] => {
  if (d.number === current && d.status === 'succeeded') return ['ok', 'Active']
  return ({ pending: ['busy', 'Deploying'], succeeded: ['idle', 'Succeeded'], failed: ['bad', 'Failed'], superseded: ['idle', 'Replaced'] } as const)[d.status] as [Tone, string]
}

// PreDeployResult shows how a deploy's pre-deploy command went, and what it
// printed on request.
function PreDeployResult({ d, service: s }: { d: Deploy; service: Service }) {
  const [open, setOpen] = useState(false)
  const log = useResource(
    () => (open ? api.preDeployLog(s.project, s.environment, s.name, d.number) : Promise.resolve(undefined)),
    [open, s.project, s.environment, s.name, d.number, d.pre_deploy_status])
  const status = d.pre_deploy_status
    ?? (d.status === 'pending' && !d.automatic ? 'running' : undefined)
  if (!status) return null
  return (
    <div className="mt-1 text-[11px]">
      <span className={status === 'failed' ? 'text-rose-300' : 'text-zinc-500'}>
        Pre-deploy command {status === 'running' ? 'not finished yet' : status}
      </span>
      {status !== 'running' && (
        <button type="button" onClick={() => setOpen(!open)} aria-expanded={open} className="ml-2 text-zinc-400 underline hover:text-zinc-100">
          {open ? 'Hide output' : 'Show output'}
        </button>
      )}
      {open && (log.error
        ? <div className="mt-1"><ErrorNote>{log.error}</ErrorNote></div>
        : <pre className="mt-1 max-h-72 overflow-auto rounded-lg border border-line bg-canvas p-2.5 font-mono text-zinc-300 whitespace-pre-wrap break-all">
            {log.data ? log.data.output || 'It printed nothing.' : 'Loading…'}
          </pre>)}
    </div>
  )
}

function DeployList({ deploys, current, service, onRollback, onDiagnose }: {
  deploys: Deploy[]
  current: number
  service: Service
  onRollback?: (d: Deploy) => void
  onDiagnose?: (d: Deploy) => void
}) {
  if (deploys.length === 0) return <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">No deploys yet.</div>
  return (
    <ul className="space-y-2">
      {deploys.map((d) => {
        const [tone, text] = deployPill(d, current)
        const active = d.number === current
        return (
          <li key={d.number} className={`flex items-center gap-4 rounded-xl border px-4 py-3 ${active ? 'border-emerald-900/60 bg-emerald-950/10' : 'border-line bg-canvas/40'}`}>
            <Pill tone={tone} className="w-[78px] justify-center">{text}</Pill>
            <div className="min-w-0 flex-1">
              <div className="flex items-baseline gap-2 text-sm">
                <span className="tabular-nums text-zinc-300">#{d.number}</span>
                <span className="truncate text-zinc-400">
                  {d.rollback_of ? `${d.automatic ? 'Automatic rollback' : 'Rollback'} to #${d.rollback_of}${d.message ? ': ' : ''}` : ''}{d.message}
                </span>
              </div>
              <div className="truncate font-mono text-[11px] text-zinc-500" title={d.spec.image}>{d.spec.image}</div>
              {d.changes && d.changes.length > 0 && !(d.changes.length === 1 && d.changes[0] === 'created') && (
                <div className="mt-0.5 truncate text-[11px] text-zinc-400" title={d.changes.join('\n')}>{d.changes.join('; ')}</div>
              )}
              {d.spec.pre_deploy && <PreDeployResult d={d} service={service} />}
            </div>
            <div className="shrink-0 text-right text-xs text-zinc-500">
              <Time iso={d.created_at} />
              {d.finished_at && <div>{duration(d.created_at, d.finished_at)}</div>}
            </div>
            <div className="w-24 shrink-0 text-right max-sm:w-auto max-sm:empty:hidden">
              {onRollback && d.status === 'succeeded' && !active && (
                <Button variant="ghost" size="sm" onClick={() => onRollback(d)}><Icon name="undo" className="size-3.5" /> Roll back</Button>
              )}
              {onDiagnose && d.status === 'failed' && (
                <Button variant="ghost" size="sm" onClick={() => onDiagnose(d)} title={`Ask the AI why deploy #${d.number} failed`}><Icon name="sparkle" className="size-3.5" /> Diagnose</Button>
              )}
            </div>
          </li>
        )
      })}
    </ul>
  )
}

const buildPill = (b: Build): [Tone, string] =>
  ({ waiting: ['busy', 'Waiting for CI'], queued: ['busy', 'Queued'], running: ['busy', 'Building'], succeeded: ['ok', 'Built'], failed: ['bad', 'Failed'], canceled: ['idle', 'Canceled'], ci_failed: ['warn', 'CI failed'] } as const)[b.status ?? 'queued'] as [Tone, string]

const heldByCI = (b: BuildSummary) => b.status === 'waiting' || b.status === 'ci_failed'

// RunLink opens the check that holds or failed a commit on the git host.
function RunLink({ url }: { url?: string }) {
  if (!url || !/^https?:\/\//.test(url)) return null
  return <a href={url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-accent-strong hover:underline">View run<Icon name="external" className="size-3" /></a>
}

// HeldCommit stands above the deploys for a pushed commit that is not one
// yet, because of CI.
function HeldCommit({ b }: { b: BuildSummary }) {
  const waiting = b.status === 'waiting'
  return (
    <div className="mb-2 flex items-start gap-3 rounded-xl border border-line px-4 py-2.5 text-sm">
      <Pill tone={waiting ? 'busy' : 'warn'}>{waiting ? 'Waiting for CI' : 'CI failed'}</Pill>
      <div className="min-w-0 flex-1">
        <span className="font-mono text-xs text-zinc-500">{shortCommit(b.commit)}</span>{' '}
        <span className="text-zinc-400">{waiting ? 'deploys once every check passes' : 'was not deployed'}</span>
        {b.message && <div className="mt-0.5 text-[11px] text-zinc-500">{b.message}</div>}
      </div>
      <span className="shrink-0 text-xs"><RunLink url={b.ci_url} /></span>
    </div>
  )
}

function BuildList({ builds, selected, onSelect, project, env, name }: {
  builds: Build[]
  selected: number | null
  onSelect: (n: number) => void
  project: string
  env: string
  name: string
}) {
  if (builds.length === 0) return <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">No builds yet.</div>
  return (
    <ul className="overflow-hidden rounded-xl border border-line">
      {builds.slice(0, 8).map((b) => {
        const [tone, text] = buildPill(b)
        const open = selected === b.number
        return (
          <li key={b.number} className="border-b border-line last:border-b-0">
            <button type="button" onClick={() => onSelect(b.number)} aria-expanded={open}
              className={`flex w-full items-center gap-4 px-4 py-2.5 text-left text-sm hover:bg-hover/60 ${open ? 'bg-hover/60' : ''}`}>
              <Pill tone={tone} className="min-w-[78px] justify-center">{text}</Pill>
              <span className="tabular-nums text-zinc-300">#{b.number}</span>
              <span className="min-w-0 flex-1 truncate text-zinc-400">
                <span className="font-mono text-xs text-zinc-500">{shortCommit(b.commit)}</span> {b.title || b.message || b.trigger}
                {b.deploy ? <span className="text-zinc-500"> → deploy #{b.deploy}</span> : null}
              </span>
              <span className="shrink-0 text-xs text-zinc-500">{b.finished_at ? duration(b.started_at, b.finished_at) : <Time iso={b.created_at} />}</span>
              <Icon name="chevron" className={`size-3.5 text-zinc-500 transition-transform ${open ? 'rotate-180' : ''}`} />
            </button>
            {open && !heldByCI(b) && <BuildLog project={project} env={env} name={name} number={b.number} />}
            {open && heldByCI(b) && (
              <div className="space-y-1 border-t border-line bg-sunken px-4 py-3 text-xs text-zinc-400">
                <div>{b.message || 'Waiting for the git host to report the checks of this commit.'}</div>
                <div>{b.status === 'waiting' ? 'It is built once every check passes.' : 'It was not built. The service keeps running what it ran before.'} <RunLink url={b.ci_url} /></div>
              </div>
            )}
          </li>
        )
      })}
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
  if (error) return <div className="border-t border-line p-4"><ErrorNote>{error}</ErrorNote></div>
  const missing = data ? data.log_size - (data.log?.length ?? 0) : 0
  return (
    <pre ref={ref} onScroll={(e) => {
      const el = e.currentTarget
      follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
    }} className="max-h-80 overflow-auto border-t border-line bg-sunken px-4 py-3 font-mono text-[11.5px] leading-relaxed text-zinc-300" aria-label={`Log of build #${number}`}>
      {!data ? 'Loading…' : (
        <>
          {missing > 0 && <span className="text-zinc-500">[… {missing.toLocaleString()} earlier bytes not kept …]{'\n'}</span>}
          {data.log || (data.status === 'queued' ? 'Waiting for the builder…' : 'No output.')}
        </>
      )}
    </pre>
  )
}

// Variables edits a service's variables and secrets together. Changes are
// staged, like Railway's, and deploy at once with one button.

type VarRow = {
  id: number
  key: string
  value: string
  secret: boolean
  // stored is set for a secret Slipway already has; its value is unknown.
  stored: boolean
  replace: boolean
  removed: boolean
  // orig is set for a row the service had when the panel opened.
  orig: boolean
  // scope is unset on a new row, which keeps what its name already has.
  scope?: BuildScope
}

const scopeLabels: Record<BuildScope, string> = { runtime: 'Runtime', build: 'Build + runtime', 'build-only': 'Build only' }

const scopeOf = (s: Service, key: string): BuildScope => s.build_vars?.[key] ?? 'runtime'

function initialRows(s: Service): VarRow[] {
  let id = 0
  const vars = variablesOf(s)
  const plain = Object.entries(vars.env).sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => ({ id: id++, key, value, secret: false, stored: false, replace: false, removed: false, orig: true, scope: scopeOf(s, key) }))
  const secrets = vars.secrets.map((key) => ({ id: id++, key, value: '', secret: true, stored: true, replace: false, removed: false, orig: true, scope: scopeOf(s, key) }))
  return [...plain, ...secrets]
}

// ReadOnlyVariables shows a Viewer the variables, and only the names of
// secrets.
function ReadOnlyVariables({ s }: { s: Service }) {
  const vars = variablesOf(s)
  const env = Object.entries(vars.env).sort(([a], [b]) => a.localeCompare(b))
  const secrets = [...vars.secrets].sort()
  return (
    <div className="space-y-3 p-6">
      <p className="text-sm text-zinc-500">Viewers can read variables but not change them. Secret values stay hidden.</p>
      {env.length + secrets.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">No variables.</div>
      ) : (
        <dl className="divide-y divide-line rounded-xl border border-line font-mono text-xs">
          {env.map(([k, v]) => (
            <div key={k} className="grid grid-cols-[minmax(8rem,14rem)_1fr] gap-3 px-4 py-2"><dt className="text-zinc-300">{k}<ScopeNote scope={scopeOf(s, k)} /></dt><dd className="break-all text-zinc-400">{v}</dd></div>
          ))}
          {secrets.map((k) => (
            <div key={k} className="grid grid-cols-[minmax(8rem,14rem)_1fr] gap-3 px-4 py-2"><dt className="text-zinc-300">{k}<ScopeNote scope={scopeOf(s, k)} /></dt><dd className="text-zinc-600">secret</dd></div>
          ))}
        </dl>
      )}
    </div>
  )
}

function ScopeNote({ scope }: { scope: BuildScope }) {
  if (scope === 'runtime') return null
  return <span className="ml-2 font-sans text-[11px] text-zinc-500">{scopeLabels[scope]}</span>
}

function Variables({ service: s, siblings, onSave }: { service: Service; siblings: Service[]; onSave: (c: EnvChange) => Promise<void> }) {
  const [rows, setRows] = useState<VarRow[]>(() => initialRows(s))
  const [reveal, setReveal] = useState<Set<number>>(new Set())
  const [raw, setRaw] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const nextId = useRef(rows.length)
  const update = (id: number, patch: Partial<VarRow>) => setRows((rs) => rs.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  // A new row's name field takes the focus.
  const [focus, setFocus] = useState(-1)
  const add = (secret: boolean) => {
    setFocus(nextId.current)
    setRaw(null)
    setRows((rs) => [...rs, { id: nextId.current++, key: '', value: '', secret, stored: false, replace: false, removed: false, orig: false }])
  }

  const { change, count, problem, rebuilds } = useMemo(() => {
    const env: Record<string, string> = {}
    const secrets: Record<string, string | null> = {}
    const files = (s.spec.files ?? []).map((f) => f.variable)
    let problem = ''
    const live = rows.filter((r) => !r.removed && r.key.trim())
    const keys = live.map((r) => r.key.trim())
    const dup = keys.find((k, i) => keys.indexOf(k) !== i)
    if (dup) problem = `${dup} is listed twice.`
    for (const r of rows) {
      const k = r.key.trim()
      if (!k) continue
      if (!problem && /[=\s]/.test(k)) problem = `${k}: a name cannot contain = or spaces.`
      if (!problem && files.includes(k)) problem = `${k} holds the content of a config file. Change it in Settings.`
      if (!problem && k.startsWith('SLIPWAY_')) problem = `${k}: names starting with SLIPWAY_ are Slipway's.`
      if (r.secret) {
        if (r.stored && r.removed) secrets[k] = null
        else if (!r.removed && (!r.stored || r.replace)) {
          if (!r.value && !problem) problem = `Give ${k} a value.`
          else secrets[k] = r.value
        }
      } else if (!r.removed) env[k] = r.value
    }
    const before = variablesOf(s).env
    const envChanged = Object.keys(env).length !== Object.keys(before).length || Object.entries(env).some(([k, v]) => before[k] !== v)
    const build: Record<string, BuildScope> = {}
    for (const r of live) {
      const k = r.key.trim()
      if (r.scope === undefined || r.scope === scopeOf(s, k)) continue
      build[k] = r.scope
      if (!problem && r.scope !== 'runtime' && !/^[A-Za-z_][A-Za-z0-9_]*$/.test(k)) problem = `${k}: a build variable's name is letters, digits and underscores.`
    }
    const changed = new Set([
      ...Object.keys(secrets),
      ...Object.keys(env).filter((k) => before[k] !== env[k]),
      ...Object.keys(before).filter((k) => !(k in env)),
      ...Object.keys(build),
    ])
    const change: EnvChange = {}
    // Saving replaces them all, so the contents of files go along.
    const contents = Object.fromEntries(Object.entries(s.spec.env ?? {}).filter(([k]) => files.includes(k)))
    if (envChanged) change.env = { ...contents, ...env }
    if (Object.keys(secrets).length) change.secrets = secrets
    if (Object.keys(build).length) change.build = build
    const rebuilds = !!s.git && [...changed].some((k) => scopeOf(s, k) !== 'runtime' || (build[k] ?? 'runtime') !== 'runtime')
    return { change, count: changed.size, problem, rebuilds }
  }, [rows, s])
  // Slipway's own rollback of a failed deploy does not hold builds back.
  const rolledBack = !!s.git && !!s.deploy.rollback_of && !s.deploy.automatic
  // Names marked for the build that this environment gives no value, as in
  // a copy, which gets no secrets.
  const unset = Object.keys(s.build_vars ?? {}).filter((k) => !rows.some((r) => !r.removed && r.key.trim() === k)).sort()

  const applyRaw = (text: string) => {
    const plain: VarRow[] = []
    for (const line of text.split('\n')) {
      const t = line.trim()
      if (!t || t.startsWith('#')) continue
      const i = t.indexOf('=')
      const key = (i < 0 ? t : t.slice(0, i)).trim()
      let value = i < 0 ? '' : t.slice(i + 1).trim()
      if (/^(["']).*\1$/.test(value)) value = value.slice(1, -1)
      const scope = rows.find((r) => r.key.trim() === key)?.scope
      plain.push({ id: nextId.current++, key, value, secret: false, stored: false, replace: false, removed: false, orig: false, scope })
    }
    setRows((rs) => [...plain, ...rs.filter((r) => r.secret)])
    setRaw(null)
  }

  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await onSave(change)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }

  const builtins: [string, string][] = [
    ['SLIPWAY_PROJECT', s.project],
    ['SLIPWAY_ENVIRONMENT', s.environment],
    ['SLIPWAY_SERVICE', s.name],
    ['SLIPWAY_PRIVATE_HOST', privateHost(s)],
    ...(s.domains[0] ? [['SLIPWAY_PUBLIC_URL', `https://${s.domains[0].host}`] as [string, string]] : []),
  ]
  const others = siblings.filter((x) => x.name !== s.name)
  const cell = 'h-8 min-w-0 rounded-md border border-transparent bg-transparent px-2 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 hover:border-line focus:border-accent focus:bg-canvas focus:outline-none'

  return (
    <div className="flex min-h-full flex-col">
      <div className="flex-1 space-y-6 p-6">
        <Section title={plural(rows.filter((r) => !r.removed).length, 'variable')} hint="for this service in this environment" actions={
          <>
            <Button size="sm" variant="ghost" onClick={() => setRaw(raw === null ? rows.filter((r) => !r.secret && !r.removed && r.key).map((r) => `${r.key}=${r.value}`).join('\n') : null)}>
              <Icon name="code" className="size-3.5" /> {raw === null ? 'Raw editor' : 'Table'}
            </Button>
            <Button size="sm" variant="ghost" onClick={() => add(true)}><Icon name="lock" className="size-3.5" /> New secret</Button>
            <Button size="sm" onClick={() => add(false)}><Icon name="plus" className="size-3.5" /> New variable</Button>
          </>
        }>
          {raw !== null ? (
            <div className="space-y-2">
              <textarea value={raw} onChange={(e) => setRaw(e.target.value)} spellCheck={false} rows={Math.max(8, raw.split('\n').length + 1)}
                aria-label="Variables as KEY=VALUE lines"
                className="w-full rounded-xl border border-line bg-canvas p-3 font-mono text-xs leading-relaxed text-zinc-100 focus:border-accent focus:outline-none" />
              <div className="flex items-center justify-between text-xs text-zinc-500">
                <span>One KEY=VALUE per line, like a .env file. Secrets are not shown here and stay as they are.</span>
                <Button size="sm" variant="accent" onClick={() => applyRaw(raw)}>Update variables</Button>
              </div>
            </div>
          ) : rows.length === 0 ? (
            <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
              No variables. Add one, or paste a .env file into the raw editor.
            </div>
          ) : (
            <ul className="overflow-hidden rounded-xl border border-line">
              {rows.map((r) => {
                const shown = reveal.has(r.id)
                const editable = !r.stored || r.replace
                return (
                  <li key={r.id} className={`group flex items-center gap-2 border-b border-line px-2 py-1 last:border-b-0 ${r.removed ? 'opacity-40' : ''}`}>
                    <span className="flex w-5 shrink-0 justify-center" title={r.secret ? 'Secret: never shown again, never copied to other environments or previews' : undefined}>
                      {r.secret && <Icon name="lock" className="size-3.5 text-amber-300/80" />}
                    </span>
                    <input aria-label="Name" value={r.key} placeholder="NAME" readOnly={r.stored} autoFocus={r.id === focus}
                      onChange={(e) => update(r.id, { key: e.target.value.replace(/\s/g, '') })}
                      className={`${cell} w-[38%] shrink-0 ${r.removed ? 'line-through' : ''} ${r.stored ? 'cursor-default hover:border-transparent focus:border-transparent focus:bg-transparent' : ''}`} />
                    {editable ? (
                      <input aria-label={`Value of ${r.key || 'variable'}`} value={r.value} autoComplete="off"
                        placeholder={r.replace ? 'new value' : 'value'} type={shown ? 'text' : 'password'}
                        onChange={(e) => update(r.id, { value: e.target.value })} className={`${cell} flex-1`} />
                    ) : (
                      <span className="flex-1 px-2 font-mono text-xs tracking-widest text-zinc-500">••••••••</span>
                    )}
                    {(s.git || scopeOf(s, r.key.trim()) !== 'runtime') && (
                      <select aria-label={`When ${r.key || 'the variable'} is available`} title="When the variable is available" disabled={r.removed}
                        value={r.scope ?? scopeOf(s, r.key.trim())} onChange={(e) => update(r.id, { scope: e.target.value as BuildScope })}
                        className="h-7 w-32 shrink-0 rounded-md border border-transparent bg-transparent px-1 text-[11px] text-zinc-400 hover:border-line focus:border-accent focus:bg-canvas focus:outline-none">
                        {(Object.keys(scopeLabels) as BuildScope[]).map((id) => <option key={id} value={id}>{scopeLabels[id]}</option>)}
                      </select>
                    )}
                    <span className="flex w-[5.25rem] shrink-0 items-center justify-end gap-0.5 opacity-60 group-hover:opacity-100">
                      {editable && (
                        <IconButton label={shown ? 'Hide value' : 'Show value'} icon="eye" onClick={() => setReveal((s0) => {
                          const n = new Set(s0)
                          if (n.has(r.id)) n.delete(r.id)
                          else n.add(r.id)
                          return n
                        })} />
                      )}
                      {r.stored && !r.removed && <IconButton label={r.replace ? 'Keep the stored value' : 'Replace value'} icon="key" onClick={() => update(r.id, { replace: !r.replace, value: '' })} />}
                      {!r.stored && !r.removed && (
                        <IconButton label={r.secret ? 'Make it a plain variable' : 'Make it a secret'} icon="lock" active={r.secret} onClick={() => update(r.id, { secret: !r.secret })} />
                      )}
                      <IconButton label={r.removed ? 'Keep' : 'Remove'} icon={r.removed ? 'undo' : 'trash'} onClick={() => {
                        if (!r.orig) setRows((rs) => rs.filter((x) => x.id !== r.id))
                        else update(r.id, { removed: !r.removed })
                      }} />
                    </span>
                  </li>
                )
              })}
            </ul>
          )}
          {raw === null && unset.length > 0 && (
            <p className="mt-2 text-xs text-amber-300/90">
              Marked for the build but not set here: {unset.map((k) => <span key={k} className="mr-1.5 font-mono">{k}</span>)}
              Builds run without {unset.length === 1 ? 'it' : 'them'} until you add a value.
            </p>
          )}
          {raw === null && rolledBack && Object.keys(s.build_vars ?? {}).length > 0 && (
            <p className="mt-2 text-xs text-amber-300/90">
              The latest deploy is a rollback, so a change here does not build the image again. Deploy a new build when you want the new values in it.
            </p>
          )}
          {raw === null && s.git && (
            <p className="mt-2 text-xs text-zinc-500">
              Builds get the variables marked Build. Use a secret for anything private: a plain build variable can be read from the image's history.
            </p>
          )}
        </Section>

        <Section title="References" hint="resolved in this environment, so copies point at their own services">
          <div className="space-y-2 text-xs text-zinc-400">
            {others.length === 0 ? (
              <p>Refer to another service's variable as <Code>{'${{db.POSTGRES_PASSWORD}}'}</Code> once this environment has one.</p>
            ) : (
              <div className="flex flex-wrap gap-1.5">
                {others.map((o) => {
                  const ref = `\${{${o.name}.SLIPWAY_PRIVATE_HOST}}`
                  return (
                    <button key={o.name} type="button" title={`Copy ${ref}`} onClick={() => navigator.clipboard?.writeText(ref)}
                      className="flex items-center gap-1.5 rounded-lg border border-line bg-canvas px-2 py-1 font-mono text-[11px] text-zinc-300 hover:border-accent/60">
                      <Icon name={kindOf(o).icon} className="size-3 text-zinc-500" />{ref}
                    </button>
                  )
                })}
              </div>
            )}
          </div>
        </Section>

        <Section title="Provided by Slipway">
          <ul className="overflow-hidden rounded-xl border border-line">
            {builtins.map(([k, v]) => (
              <li key={k} className="flex items-center gap-2 border-b border-line px-4 py-2 font-mono text-xs last:border-b-0">
                <span className="w-[42%] text-zinc-400">{k}</span><span className="truncate text-zinc-500">{v}</span>
              </li>
            ))}
          </ul>
        </Section>
      </div>

      {(count > 0 || error) && (
        <div className="sticky bottom-0 border-t border-accent/30 bg-panel/95 px-6 py-3 backdrop-blur">
          {error && <div className="mb-2"><ErrorNote>{error}</ErrorNote></div>}
          <div className="flex items-center gap-3">
            <span className="text-sm">
              <span className="font-medium">{count} change{count === 1 ? '' : 's'}</span>
              {problem ? <span className="ml-2 text-rose-300">{problem}</span> : <span className="ml-2 text-zinc-500">{!rebuilds ? 'deploy as one health-checked deploy' : rolledBack ? 'saved, but not built: the latest deploy is a rollback' : 'rebuild the image with them, then deploy it'}</span>}
            </span>
            <div className="ml-auto flex gap-2">
              <Button size="sm" variant="ghost" onClick={() => { setRows(initialRows(s)); setError('') }}>Discard</Button>
              <Button size="sm" variant="accent" busy={busy} disabled={!!problem || count === 0} onClick={save}><Icon name="rocket" className="size-3.5" /> Deploy changes</Button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

function IconButton({ label, icon, onClick, active }: { label: string; icon: Parameters<typeof Icon>[0]['name']; onClick: () => void; active?: boolean }) {
  return (
    <button type="button" aria-label={label} title={label} onClick={onClick}
      className={`rounded-md p-1.5 hover:bg-hover ${active ? 'text-amber-300' : 'text-zinc-500 hover:text-zinc-100'}`}>
      <Icon name={icon} className="size-3.5" />
    </button>
  )
}

// OnPush says how pushes reach a service built from git: through the
// GitHub App, or a repository webhook to add by hand.
// BuildWith says how the service is built: mirrors GitSource.BuildWith.
function BuildWith({ git }: { git: GitSource }) {
  const file = git.dockerfile || 'Dockerfile'
  const path = <span className="break-all font-mono text-xs">{[git.context, file].filter(Boolean).join('/')}</span>
  if (git.builder === 'railpack') return <span>Railpack <span className="text-zinc-500">(zero-config)</span></span>
  if (git.builder === 'dockerfile' || file !== 'Dockerfile') return path
  return <span>{path} <span className="text-zinc-500">if there is one, else Railpack</span></span>
}

// WatchPaths sets which files a push must change to build the service.
function WatchPaths({ s }: { s: Service }) {
  const canEdit = useCan('developer')
  const [saved, setSaved] = useState((s.git?.watch ?? []).join('\n'))
  const [value, setValue] = useState(saved)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      const view = await api.setWatch(s.project, s.environment ?? '', s.name, value.split('\n').map((p) => p.trim()).filter(Boolean))
      const next = (view.git?.watch ?? []).join('\n')
      setSaved(next)
      setValue(next)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  if (!canEdit) {
    return saved ? <span className="whitespace-pre-wrap break-all font-mono text-xs">{saved}</span>
      : <span className="text-zinc-400">Every push builds.</span>
  }
  return (
    <div className="space-y-1.5">
      <textarea value={value} onChange={(e) => setValue(e.target.value)} spellCheck={false} aria-label="Watch paths"
        rows={Math.max(2, value.split('\n').length + 1)} placeholder={'services/api/**\n!**/*.md'}
        className="w-full rounded-lg border border-line bg-canvas px-3 py-1.5 font-mono text-xs text-zinc-100 focus:border-accent focus:outline-none" />
      <div className="text-xs text-zinc-500">
        One glob per line, from the repository's root; <code>!</code> ignores. A push builds this service only when it changes a
        matching file. Empty builds on every push.
      </div>
      {value !== saved && <Button size="sm" variant="accent" disabled={busy} onClick={save}>Save watch paths</Button>}
      {error && <div className="text-xs text-rose-300">{error}</div>}
    </div>
  )
}

const ciLimits = [600, 1800, 3600, 7200, 14400, 43200, 86400]

const ciLimitLabel = (s: number) => (s < 3600 ? `${s / 60} minutes` : s === 3600 ? '1 hour' : `${s / 3600} hours`)

const ciMinWaits = [30, 60, 120, 180, 300, 600, 900]

const ciMinWaitLabel = (s: number) => (s < 60 || s % 60 ? `${s} seconds` : s === 60 ? '1 minute' : ciLimitLabel(s))

// WaitForCI sets whether a pushed commit deploys only once its CI passed.
function WaitForCI({ s }: { s: Service }) {
  const canEdit = useCan('developer')
  const [on, setOn] = useState(s.git?.wait_for_ci ?? false)
  const [limit, setLimit] = useState(s.git?.ci_timeout_seconds || 3600)
  const [least, setLeast] = useState(s.git?.ci_min_wait_seconds || 120)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const save = async (enabled: boolean, seconds: number, leastSeconds: number) => {
    setBusy(true)
    setError('')
    try {
      const view = await api.setCIGate(s.project, s.environment ?? '', s.name, enabled, seconds, leastSeconds)
      setOn(view.git?.wait_for_ci ?? false)
      setLimit(view.git?.ci_timeout_seconds || 3600)
      setLeast(view.git?.ci_min_wait_seconds || 120)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  if (!canEdit) {
    return on ? <span>Waits up to {ciLimitLabel(limit)}.</span> : <span className="text-zinc-400">Off.</span>
  }
  return (
    <div className="space-y-1.5">
      <label className="flex items-center gap-2">
        <input type="checkbox" checked={on} disabled={busy} onChange={(e) => save(e.target.checked, limit, least)} />
        Deploy a pushed commit only once its CI passed
      </label>
      {on && (
        <label className="flex items-center gap-2 text-xs text-zinc-400">
          Wait at most
          <select value={limit} disabled={busy} onChange={(e) => save(true, Number(e.target.value), least)}
            className="rounded-lg border border-line bg-canvas px-2 py-1 text-xs text-zinc-100">
            {[...new Set([...ciLimits, limit])].sort((a, b) => a - b).map((v) => <option key={v} value={v}>{ciLimitLabel(v)}</option>)}
          </select>
        </label>
      )}
      {on && (
        <label className="flex items-center gap-2 text-xs text-zinc-400">
          Give checks at least
          <select value={least} disabled={busy} onChange={(e) => save(true, limit, Number(e.target.value))}
            className="rounded-lg border border-line bg-canvas px-2 py-1 text-xs text-zinc-100">
            {[...new Set([...ciMinWaits, least])].sort((a, b) => a - b).map((v) => <option key={v} value={v}>{ciMinWaitLabel(v)}</option>)}
          </select>
          from the push to report
        </label>
      )}
      <div className="text-xs text-zinc-500">
        Every status and check the git host reports on the commit must succeed. Manual deploys and rollbacks do not wait,
        and a rollback cancels a commit still waiting.
      </div>
      {error && <div className="text-xs text-rose-300">{error}</div>}
    </div>
  )
}

function OnPush({ s }: { s: Service }) {
  // The webhook's secret is for Developers and up.
  if (!useCan('developer')) return <span className="text-zinc-400">Builds and deploys.</span>
  return <Webhook s={s} />
}

function Webhook({ s }: { s: Service }) {
  const wh = useResource(() => api.webhook(s.project, s.environment ?? '', s.name), [s.project, s.environment, s.name])
  const [show, setShow] = useState(false)
  if (!wh.data) return <span className="text-zinc-500">Builds and deploys.</span>
  if (wh.data.via_app) {
    return <span className="text-zinc-400">Builds and deploys. Pushes and pull requests arrive through the GitHub App.</span>
  }
  if (wh.data.via_connection) {
    return (
      <span className="text-zinc-400">
        Builds and deploys. Slipway added its webhook through its connection{wh.data.connection ? ` to ${wh.data.connection}` : ''}: pushes
        and merge/pull requests arrive, and commits get build and deploy statuses.
      </span>
    )
  }
  const url = wh.data.url ?? wh.data.path
  const guide = hookGuide(wh.data.provider, wh.data.repository)
  const checks = s.git?.wait_for_ci ? checkEvents(wh.data.provider) : ''
  return (
    <div className="space-y-1.5 text-zinc-400">
      <div>Builds and deploys once the repository sends its pushes here, through the GitHub App or this webhook:</div>
      <div className="flex items-center gap-1"><span className="truncate font-mono text-xs text-zinc-300">{url}</span><CopyButton text={url} /></div>
      <div className="flex items-center gap-1">
        <span className="font-mono text-xs text-zinc-300">{show ? wh.data.secret : '•'.repeat(16)}</span>
        <Button variant="ghost" size="sm" onClick={() => setShow((v) => !v)}>{show ? 'Hide' : 'Show'} secret</Button>
        <CopyButton text={wh.data.secret} />
      </div>
      <div className="text-xs text-zinc-500">
        {guide.fields} Events: {guide.events}{checks && `; also ${checks}, so CI results arrive at once`}.
        {guide.page && <> Add it at <a href={guide.page} target="_blank" rel="noreferrer" className="text-accent-strong hover:underline">{guide.page}</a>.</>}
      </div>
    </div>
  )
}

// hookGuide names the fields a provider's webhook form asks for, and where
// the form is.
function hookGuide(provider: string | undefined, repo: string): { fields: string; events: string; page: string } {
  const base = repo.replace(/\/+$/, '').replace(/\.git$/, '')
  const page = (suffix: string) => (/^https?:\/\//.test(base) ? base + suffix : '')
  switch (provider) {
    case 'gitlab':
      return { fields: 'Set URL and Secret token.', events: 'Push events and Merge request events', page: page('/-/hooks') }
    case 'gitea':
      return { fields: 'Set Target URL, Content type (application/json) and Secret.', events: 'Push and Pull Request', page: page('/settings/hooks') }
    case 'bitbucket':
      return { fields: 'Set URL and Secret.', events: 'Repository push; Pull request created, updated, merged, declined', page: page('/admin/webhooks') }
    case 'github':
      return { fields: 'Set Payload URL, Content type (application/json) and Secret.', events: 'Pushes and Pull requests', page: page('/settings/hooks') }
    default:
      return { fields: 'Set the URL and the secret.', events: 'pushes and pull or merge requests', page: '' }
  }
}

// checkEvents names the events that say a commit's checks changed.
function checkEvents(provider: string | undefined) {
  switch (provider) {
    case 'gitlab':
      return 'Pipeline events'
    case 'gitea':
      return 'Status'
    case 'bitbucket':
      return 'Build status created and updated'
    case 'github':
      return 'Statuses, Check runs and Check suites'
    default:
      return 'the status or pipeline events'
  }
}

const replicaState = (r: ReplicaStatus): [Tone, string] => {
  const st = r.status
  if (!r.node_id) return ['idle', 'Waiting']
  if (!st) return ['idle', 'Unknown']
  if (st.state === 'running') return ['ok', 'Running']
  if (st.state === 'failed') return ['bad', 'Failed']
  if (st.state === 'stopped') return ['warn', 'Stopped']
  return ['busy', st.state === 'starting' ? 'Starting' : 'Updating']
}

// ReplicasEditor sets how many copies of a service run.
// ImageEditor changes the image a service runs, such as to a newer tag.
function ImageEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const [image, setImage] = useState(s.spec.image)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const changed = image.trim() !== '' && image.trim() !== s.spec.image
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setImage(s.project, s.environment, s.name, image.trim())
      onSaved()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={(e) => { e.preventDefault(); if (changed && !busy) void save() }}>
      <span className="flex items-center gap-2">
        <Input mono value={image} disabled={busy} aria-label="Image" onChange={(e) => setImage(e.target.value)} />
        {changed && <Button size="sm" variant="accent" type="submit" busy={busy}>Save and deploy</Button>}
      </span>
      {error && <span className="mt-2 block"><ErrorNote>{error}</ErrorNote></span>}
    </form>
  )
}

function ReplicasEditor({ s, canScale, onScaled }: { s: Service; canScale: boolean; onScaled: () => void }) {
  const [value, setValue] = useState(String(s.replicas))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const n = Number(value)
  const valid = Number.isInteger(n) && n >= 1 && n <= 20
  // Only raising above one is blocked: a service that already has several may come down.
  const blocked = s.database ? 'A database runs as one container.'
    : s.spec.volumes?.length && s.replicas <= 1 ? 'This app keeps folders on one server, so it runs as one copy.' : ''
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await api.scaleService(s.project, s.environment, s.name, n)
      onScaled()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="rounded-xl border border-line px-4 py-3 text-sm">
      <div className="flex items-center justify-between gap-4">
        <span className="text-zinc-500">Replicas</span>
        {canScale && !blocked ? (
          <span className="flex items-center gap-2">
            <Input type="number" min={1} max={20} value={value} disabled={!!blocked || busy} aria-label="Replicas"
              onChange={(e) => setValue(e.target.value)} className="w-20" />
            <Button size="sm" onClick={save} disabled={!!blocked || busy || !valid || n === s.replicas}>{busy ? 'Saving…' : 'Save'}</Button>
          </span>
        ) : <span className="text-zinc-200">{s.replicas}</span>}
      </div>
      <div className="mt-2 text-xs text-zinc-500">
        {blocked || 'Each replica runs on its own server while there are enough. A deploy reaches them one at a time.'}
      </div>
      {error && <div className="mt-2"><ErrorNote>{error}</ErrorNote></div>}
    </div>
  )
}

// PreDeployEditor sets the command that runs before each new version gets
// traffic (ADR-048).
function PreDeployEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const current = s.spec.pre_deploy
  const [command, setCommand] = useState(current?.command ?? '')
  const [minutes, setMinutes] = useState(current?.timeout_seconds ? String(current.timeout_seconds / 60) : '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const seconds = minutes.trim() === '' ? 0 : Math.round(Number(minutes) * 60)
  const valid = minutes.trim() === '' || (seconds >= 1 && seconds <= 3600)
  const changed = command.trim() !== (current?.command ?? '') || (command.trim() !== '' && seconds !== (current?.timeout_seconds ?? 0))
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      await api.setPreDeploy(s.project, s.environment, s.name, { command: command.trim(), timeout_seconds: command.trim() ? seconds : 0 })
      onSaved()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  if (!canEdit) {
    return (
      <div className="rounded-xl border border-line px-4 py-3 text-sm">
        {current ? <span className="break-all font-mono text-xs text-zinc-200">{current.command}</span> : <span className="text-zinc-500">None</span>}
      </div>
    )
  }
  return (
    <form className="rounded-xl border border-line px-4 py-3 text-sm" onSubmit={(e) => { e.preventDefault(); if (changed && valid && !busy) void save() }}>
      <div className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
        <Input mono value={command} disabled={busy} aria-label="Pre-deploy command" placeholder="npm run migrate"
          onChange={(e) => setCommand(e.target.value)} />
        <Input type="number" min={0.1} max={60} step="any" value={minutes} disabled={busy || !command.trim()} aria-label="Timeout in minutes"
          placeholder="10" onChange={(e) => setMinutes(e.target.value)} className="w-20 shrink-0" />
        <span className="shrink-0 text-xs text-zinc-500">min</span>
        <Button size="sm" type="submit" disabled={!changed || !valid || busy}>{busy ? 'Saving…' : 'Save and deploy'}</Button>
      </div>
      <div className="mt-2 text-xs text-zinc-500">
        Runs once per deploy in a container of its own, with the variables and volumes of the service, before the new version gets traffic.
        If it fails, the old version keeps serving.
      </div>
      {error && <div className="mt-2"><ErrorNote>{error}</ErrorNote></div>}
    </form>
  )
}

function ServiceSettings({ s, nodes, canScale, onScaled, onDelete }: {
  s: Service
  nodes: Node[]
  canScale: boolean
  onScaled: () => void
  onDelete?: () => void
}) {
  const row = (k: string, v: ReactNode) => (
    <div key={k} className="grid gap-x-4 gap-y-1 border-b border-line px-4 py-2.5 text-sm last:border-b-0 sm:grid-cols-[9rem_1fr]">
      <dt className="text-zinc-500">{k}</dt>
      <dd className="min-w-0 text-zinc-200">{v}</dd>
    </div>
  )
  const mono = (v: ReactNode) => <span className="break-all font-mono text-xs">{v}</span>
  const host = privateHost(s)
  // A database's container is Slipway's to run: only its limits change.
  const canEdit = canScale && !s.database
  const hostname = (id?: string) => (id ? nodes.find((n) => n.id === id)?.hostname ?? id : undefined)
  const replicas = s.replica_status ?? []
  const servers = [...new Set(replicas.map((r) => hostname(r.node_id)).filter((h): h is string => !!h))]
  return (
    <div className="space-y-6 p-6">
      {canScale && s.stack && (
        <p className="rounded-xl border border-line bg-raised px-4 py-3 text-xs text-zinc-400">
          This app comes from the Compose file <Code>{s.stack}</Code>. Deploying that file again puts its own settings back, so change lasting things there.
        </p>
      )}
      <Section title="Source">
        <dl className="overflow-hidden rounded-xl border border-line">
          {s.git ? (
            <>
              {row('Repository', mono(s.git.repository))}
              {row('Branch', mono(s.git.branch || 'main'))}
              {row('Build', <BuildWith git={s.git} />)}
              {row('Image', mono(s.spec.image || '—'))}
              {row('On push', <OnPush s={s} />)}
              {s.git.repository !== 'upload' && row('Watch paths', <WatchPaths key={(s.git.watch ?? []).join('\n')} s={s} />)}
              {s.git.repository !== 'upload' && row('Wait for CI', <WaitForCI key={`${s.git.wait_for_ci}:${s.git.ci_timeout_seconds}:${s.git.ci_min_wait_seconds}`} s={s} />)}
            </>
          ) : row('Image', canScale && !s.database ? <ImageEditor key={s.spec.image} s={s} onSaved={onScaled} /> : mono(s.spec.image))}
          {!canEdit && s.spec.command?.length ? row('Command', mono(commandText(s.spec.command))) : null}
        </dl>
      </Section>
      <Section title="Networking">
        <dl className="overflow-hidden rounded-xl border border-line">
          {row('Private', <span className="flex items-center justify-between gap-2">{mono(host)}<CopyButton text={host} /></span>)}
          {row('Public', s.domains.length ? (
            <span className="flex items-center justify-between gap-2">
              <span className="min-w-0">{s.domains.map((d) => <span key={d.host} className="block font-mono text-xs"><Host name={d.host} /> <span className="whitespace-nowrap text-zinc-500">→ :{d.port || 80}</span></span>)}</span>
              {!s.database && <Button size="sm" variant="ghost" onClick={() => navigate(servicePath(s.project, s.environment, s.name, 'domains'), { replace: true, keepScroll: true })}>Manage</Button>}
            </span>
          ) : (
            <span className="flex items-center justify-between gap-2">
              <span className="text-zinc-500">No domain</span>
              {canScale && !s.database && <Button size="sm" variant="ghost" onClick={() => navigate(servicePath(s.project, s.environment, s.name, 'domains'), { replace: true, keepScroll: true })}>Add one</Button>}
            </span>
          ))}
          {canEdit ? row('Server ports', <PortsEditor key={JSON.stringify(s.spec.ports)} s={s} onSaved={onScaled} />) : s.spec.ports?.length ? row('Server ports', mono(s.spec.ports.map((p) => `${p.host_port}→${p.container_port}`).join(', '))) : null}
        </dl>
      </Section>
      <Section title="Storage" hint="folders that survive deploys and restarts">
        <StorageEditor s={s} canEdit={canEdit} onSaved={onScaled} />
      </Section>
      {!s.database && (canEdit || !!s.spec.files?.length) && (
        <Section title="Config files" hint="written into the app before it starts">
          <FilesEditor s={s} canEdit={canEdit} onSaved={onScaled} />
        </Section>
      )}
      <div id="server" className="scroll-mt-4"><Section title="Server" hint={s.pinned_node && !s.spec.volumes?.length ? 'pinned: it stays on this one' : undefined}>
        <ServerSection s={s} nodes={nodes} canEdit={canScale} onChanged={onScaled} />
      </Section></div>
      {(!canEdit || !!s.status?.container_id) && <Section title="Deploy">
        <dl className="overflow-hidden rounded-xl border border-line">
          {!canEdit && row('Health check', healthText(s))}
          {s.status?.container_id ? row('Container', mono(s.status.container_id.slice(0, 12))) : null}
          {!canScale && s.spec.memory_bytes ? row('Memory', `${Math.round(s.spec.memory_bytes / (1 << 20))} MiB`) : null}
          {!canScale && s.spec.cpu_millis ? row('CPU', `${s.spec.cpu_millis / 1000} cores`) : null}
        </dl>
      </Section>}
      {canEdit && (
        <>
          <Section title="Health check" hint="before a new version gets visitors, and while it runs">
            <HealthEditor key={JSON.stringify(s.spec.health)} s={s} onSaved={onScaled} />
          </Section>
          <Section title="Start command">
            <CommandEditor key={JSON.stringify(s.spec.command)} s={s} onSaved={onScaled} />
          </Section>
        </>
      )}
      {canScale && (
        <div id="memory-and-cpu" className="scroll-mt-4"><Section title="Memory and CPU">
          <LimitsEditor key={`${s.spec.memory_bytes}:${s.spec.cpu_millis}:${s.spec.memory_reserved_bytes}:${s.spec.cpu_reserved_millis}`} s={s} onSaved={onScaled} />
        </Section></div>
      )}
      {!s.database && (
        <Section title="Pre-deploy command" hint="such as a database migration">
          <PreDeployEditor key={`${s.spec.pre_deploy?.command}:${s.spec.pre_deploy?.timeout_seconds}`} s={s} canEdit={canScale} onSaved={onScaled} />
        </Section>
      )}
      <Section title="Replicas" hint="copies on different servers">
        <ReplicasEditor s={s} canScale={canScale} onScaled={onScaled} />
        {replicas.length > 1 && (
          <ul className="mt-3 overflow-hidden rounded-xl border border-line text-sm">
            {replicas.map((r) => {
              const host = hostname(r.node_id)
              const [tone, label] = replicaState(r)
              return (
                <li key={r.ordinal} className="flex items-center justify-between gap-4 border-b border-line px-4 py-2.5 last:border-b-0">
                  <span className="min-w-0 truncate"><span className="text-zinc-200">Replica {r.ordinal}</span>{' '}
                    {host ? <span className="font-mono text-xs text-zinc-400">{host}</span> : <span className="text-zinc-500">waiting for a server</span>}</span>
                  <span className="flex min-w-0 items-center gap-2 text-xs">
                    {(r.status?.trouble?.text ?? r.status?.message) && <span className="truncate text-zinc-500" title={r.status?.trouble?.text}>{r.status?.trouble?.text ?? r.status?.message}</span>}
                    <Pill tone={tone}>{label}</Pill>
                  </span>
                </li>
              )
            })}
          </ul>
        )}
        {s.replicas > 1 && s.domains.length > 0 && servers.length > 0 && (
          <div className="mt-3 rounded-xl border border-line bg-raised px-4 py-3 text-xs text-zinc-400">
            Point the DNS of {s.domains.map((d) => d.host).join(', ')} at each of these servers: {servers.join(', ')}
          </div>
        )}
      </Section>
      {onDelete && (
        <Section title="Danger zone">
          <div className="flex items-center justify-between gap-4 rounded-xl border border-rose-950 px-4 py-3 text-sm">
            <div>
              <div className="font-medium">Delete {s.name}</div>
              <div className="text-xs text-zinc-500">Stops it and removes it from {s.environment}. Volumes are kept.</div>
            </div>
            <Button variant="danger" size="sm" onClick={onDelete}><Icon name="trash" className="size-3.5" /> Delete service</Button>
          </div>
        </Section>
      )}
    </div>
  )
}
