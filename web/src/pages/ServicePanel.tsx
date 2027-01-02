import { Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { api, type Build, type BuildScope, type Deploy, type EnvChange, type GitSource, type Node, type Service } from '../api'
import { dropDrafts, useDraft } from '../drafts'
import { activeMove, isStorage, plural, privateHost, takesFrom } from '../cluster'
import { Contents } from '../Contents'
import { pastedEnv, readEnv, writeEnv } from '../dotenv'
import { asleep, diagnose, listed, sourceOf } from '../diagnose'
import { AppOverview } from './AppOverview'
import { AppLink, DatabaseOverview } from './DatabaseOverview'
import { ConnectList, ValueInput } from './Connect'
import { buildKey, Deployments, openBuild } from './Deployments'
import { DeployLink } from './DeployLink'
import type { DiagnoseStart } from './Diagnosis'
import { WakeButton } from './Sleep'
import { ServiceMetricsTab } from './Metrics'
import { PanelFrame } from './PanelFrame'
import { CommandEditor, commandText, ContainerEditor, FilesEditor, HealthEditor, healthText, LimitsEditor, OnceEditor, onceText, PortsEditor, replaceText, StopFirstEditor, siteText, StorageEditor, TraceEditor, traceText, variablesOf, WaitForEditor, WebsiteEditor } from './ServiceEditors'
import { ReplicasSection } from './Replicas'
import { SharedList } from './Shared'
import { hasOverview as startsWithOverview, tabsOf } from '../find'
import { changeOf, formOf, fromText, harmless, merge, newRow, paste, scopeOf, unsaved, type Form, type Row, type Saved } from '../variables'
import { folderOf } from '../website'
import { leftOut, savedText, saveText, staged, waits } from '../held'
import { later } from '../later'
import { useRenewed, useResource } from '../live'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { setPrefs, usePrefs } from '../prefs'
import { Link, navigate, projectPath, servicePath, type PanelTab } from '../router'
import { HolesTab, holesText } from './Holes'
import { Button, Code, Confirm, CopyButton, CopyIcon, IconButton, Empty, ErrorNote, Host, Icon, Input, Loading, Menu, MenuItem,  Pill, Status, Tabs, toast,  type IconName, type Tone, typing, Switch } from '../ui'
import { Editor } from '../Editor'
import { canFollow } from '../traces'
// The terminal loads only when opened: xterm.js is most of its weight.
// Most visits to a service need none of these.
const ShellTab = later(() => import('./Shell'), 'ShellTab', true)
const FilesTab = later(() => import('./Files'), 'FilesTab')
const DataTab = later(() => import('./Data'), 'DataTab')
const CronTab = later(() => import('./Cron'), 'CronTab')
const LogsTab = later(() => import('./Diagnosis'), 'LogsTab')
const DiagnosisTab = later(() => import('./Diagnosis'), 'DiagnosisTab')
const DomainsTab = later(() => import('./Domains'), 'DomainsTab')
const DatabaseTab = later(() => import('./Database'), 'DatabaseTab')
const VolumeBackupsTab = later(() => import('./Database'), 'VolumeBackupsTab')
const MoveStatus = later(() => import('./Move'), 'MoveStatus')
const ServerSection = later(() => import('./Move'), 'ServerSection')
const Duplicate = later(() => import('./Duplicate'), 'Duplicate')
const SourceForm = later(() => import('./SourceForm'), 'SourceForm')

type Action = { title: string; body: ReactNode; confirm: string; close?: string; danger?: boolean; disabled?: boolean; run: () => Promise<void> }

// ServicePanel is a service's page, opened beside the canvas.
export function ServicePanel({ project, env, name, tab: asked, siblings, onClose }: {
  project: string
  env: string
  name: string
  tab: PanelTab
  siblings: Service[]
  onClose: () => void
}) {
  const res = useResource(['service-panel', project, env, name], async () => {
    const service = await api.service(project, env, name)
    const [deploys, builds, nodes] = await Promise.all([
      api.deploys(project, env, name),
      service.git ? api.builds(project, env, name) : Promise.resolve([] as Build[]),
      api.nodes(),
    ])
    return { service, deploys, builds, nodes, node: nodes.find((n) => n.id === service.node_id) }
  })
  // What runs once and stops, and file storage, open on their deployments.
  const hasOverview = !!res.data && startsWithOverview(res.data.service)
  const tab: PanelTab = asked === 'overview' && !hasOverview ? 'deployments' : asked
  // The tabs' forms were filled from what an earlier visit left, if that is what
  // shows first: they are made again when the service turns out to differ.
  const renewed = useRenewed(res, ({ service: s }) => [s.spec, s.domains, s.git, s.held, s.database, s.volume_backup, s.pitr, s.secret_keys, s.build_vars, s.autoscale, s.replicas, s.review_changes])
  // A fix that waits for someone's yes stands before every other way out.
  const plans = useResource(['plans', project, env, name, 'proposed'], () => api.plans(project, { environment: env, service: name, status: ['proposed'], limit: 5 }).catch(() => []), { again: res.data?.service.status?.state })
  // What gets the app going again comes before a fix of its code.
  const plan = plans.data?.find((p) => !p.code) ?? plans.data?.[0]
  const [action, setAction] = useState<Action | null>(null)
  const [duplicating, setDuplicating] = useState(false)
  // The open deployment; undefined until someone opens or closes one.
  const [opened, setOpened] = useState<string | null | undefined>(undefined)
  const [wakeError, setWakeError] = useState('')
  const [diagnoseStart, setDiagnoseStart] = useState<DiagnoseStart | null>(null)
  // Viewers look; Developers and up change things.
  const deploy = useCan('developer')
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !(e.target as HTMLElement).closest('[role=dialog], [role=menu]') && !typing(e)) onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  // A database's backups are in its own tab. The inbox and old addresses ask
  // for them by name.
  const elsewhere = tab === 'backups' && !!res.data?.service.database
  useEffect(() => {
    if (elsewhere) navigate(servicePath(project, env, name, 'database'), { replace: true, keepScroll: true })
  }, [elsewhere, project, env, name])

  const shell = (children: ReactNode) => (
    <PanelFrame label={`Service ${name}`} service={name} wide={tab === 'data'}>{children}</PanelFrame>
  )
  if (res.error && !res.data) {
    return shell(
      <div className="space-y-4 p-6">
        <div className="flex justify-end"><CloseButton onClose={onClose} /></div>
        <ErrorNote>{res.error}</ErrorNote>
      </div>,
    )
  }
  if (!res.data) return shell(<Loading rows={5} />)

  const { service: s, deploys, builds, nodes, node } = res.data
  const health = diagnose(s, node, deploys, builds)
  // The forms show the service as it will be, with the changes that wait.
  const next = deploy ? staged(s) : s
  // Of a website without a container there is nothing to look into.
  const site = !!s.spec.site
  const tabs = tabsOf(s, deploy)
  const saved = () => { toast(savedText(s)); res.reload() }
  // What opens first needs no name in the address.
  const go = (t: PanelTab) => navigate(servicePath(project, env, name, t === 'deployments' && !hasOverview ? undefined : t), { replace: true, keepScroll: true })

  // The service that failed and that this one waits for.
  const blocker = s.deploy.status === 'pending' ? s.waits?.find((w) => w.state === 'failed')?.service : undefined

  // What is well or under way is said beside its name, in the same lines, so
  // that a deploy moves nothing. Anything else gets a box.
  const calm = health.tone === 'ok' || health.tone === 'busy'
  const underWay = health.tone === 'busy' && !activeMove(s) ? health.detail : undefined
  const canRedeploy = !!s.spec.image && !activeMove(s)
  const redeploy: Action = {
    title: s.spec.once ? `Run ${s.name} again?` : `Redeploy ${s.name}?`,
    body: s.spec.site ? <>DokForge copies its files out of the current version again, as deploy #{s.deploy.number + 1}. It stays online meanwhile.{leftOut(s)}</> : s.spec.once
      ? <>It runs again from the start, as deploy #{s.deploy.number + 1}. If it still runs, that run is stopped first.{leftOut(s)}</>
      : <>DokForge starts fresh containers of the current spec as deploy #{s.deploy.number + 1}. They take traffic only once they pass the health check.{leftOut(s)}</>,
    confirm: s.spec.once ? 'Run again' : 'Redeploy',
    run: async () => {
      await api.redeploy(project, env, name)
      toast(s.spec.once ? `Running ${name} again` : `Redeploying ${name}`)
    },
  }
  const newest: Action = {
    title: `Get the newest ${s.spec.image}?`,
    body: <>DokForge asks for the newest version of <Code>{s.spec.image}</Code> and deploys it as deploy #{s.deploy.number + 1}.{!s.spec.once && ' It takes traffic only once it passes the health check.'}{leftOut(s)}</>,
    confirm: 'Get and deploy',
    run: async () => {
      await api.redeploy(project, env, name, true)
      toast(`Deploying the newest ${s.spec.image}`)
    },
  }
  const build: Action = {
    title: `Build ${s.name}?`,
    body: <>DokForge builds the head of <Code>{s.git?.branch || 'main'}</Code> and deploys it if the build succeeds. A build in progress is canceled.{leftOut(s)}</>,
    confirm: 'Build and deploy',
    run: async () => {
      const b = await api.startBuild(project, env, name)
      setOpened(buildKey(b.number))
      go('deployments')
    },
  }

  const onDiagnose = deploy ? (d: Deploy) => { setDiagnoseStart({ subject: 'deploy', number: d.number }); go('diagnosis') } : undefined
  // The apps that keep s from being deleted.
  const takers = siblings.filter((a) => takesFrom(a).includes(name))
  const onRollback = !deploy ? undefined : (d: Deploy) => setAction({
    title: `Roll back to deploy #${d.number}?`,
    body: <>DokForge runs the version of #{d.number} (<Code>{d.spec.image}</Code>) again, as a new deploy, health-checked like any other.</>,
    confirm: `Roll back to #${d.number}`,
    danger: true,
    run: async () => {
      await api.rollback(project, env, name, d.number)
      toast(`Rolling back to #${d.number}`)
    },
  })

  const onCancel = !deploy ? undefined : (b: Build) => setAction({
    title: `Cancel build #${b.number}?`,
    body: <>Nothing is deployed. {s.spec.image ? `${s.name} keeps running what it runs now.` : `${s.name} has nothing to run until a build succeeds.`}</>,
    confirm: 'Cancel build',
    close: 'Keep it',
    danger: true,
    run: async () => {
      await api.cancelBuild(project, env, name, b.number)
      toast(`Canceled build #${b.number}`)
    },
  })

  return shell(
    <>
      <header className="shrink-0 space-y-4 border-b border-line px-4 pt-5 sm:px-6">
        <div className="flex flex-wrap items-center gap-x-3.5 gap-y-3 sm:flex-nowrap">
          <ServiceTile service={s} size="lg" />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-3">
              <h2 className="truncate text-xl font-semibold tracking-tight">{s.name}</h2>
              <span role="status" title={calm ? health.label : undefined} className="max-w-[65%] shrink-0 text-xs empty:hidden">{calm && <Status tone={health.tone}>{health.label}</Status>}</span>
            </div>
            <div className="mt-1 flex min-w-0 items-center gap-x-3 gap-y-1 text-xs max-sm:flex-wrap">
              {s.domains[0] ? (
                <a href={`https://${s.domains[0].host}`} target="_blank" rel="noreferrer" className="flex min-w-0 max-w-full items-center gap-1 text-zinc-200 hover:text-accent-strong sm:max-w-[75%] sm:shrink-0">
                  <span className="truncate">{s.domains[0].host}</span><Icon name="external" className="size-3 text-zinc-500" />
                </a>
              ) : s.path_of?.[0] ? (
                <a href={`https://${s.path_of[0].host}${s.path_of[0].path}`} target="_blank" rel="noreferrer" className="flex min-w-0 max-w-full items-center gap-1 text-zinc-200 hover:text-accent-strong sm:max-w-[75%] sm:shrink-0">
                  <span className="truncate">{s.path_of[0].host}{s.path_of[0].path}</span><Icon name="external" className="size-3 text-zinc-500" />
                </a>
              ) : deploy && (!s.database || isStorage(s)) && !s.spec.once && (
                <button type="button" onClick={() => go('domains')} className="flex shrink-0 items-center gap-1 text-accent-strong hover:underline">
                  <Icon name="plus" className="size-3.5" />Add a domain
                </button>
              )}
              <span className="truncate text-zinc-500 max-sm:basis-full" title={underWay || sourceOf(s)}>{underWay || sourceOf(s) || 'no image yet'}</span>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1.5 max-sm:order-last max-sm:w-full">
            {deploy && (
              <>
                {!s.git ? <Button onClick={() => setAction(redeploy)} disabled={!canRedeploy}><Icon name="refresh" /> {s.spec.once ? 'Run again' : 'Redeploy'}</Button> : <Button variant={plan ? 'secondary' : 'accent'} onClick={() => setAction(build)}><Icon name="rocket" /> Deploy</Button>}
                <Menu align="right" button={(open) => (
                  <button type="button" aria-label="More actions" aria-expanded={open} title="More actions" className="grid size-8 max-md:size-10 place-items-center rounded-lg border border-line-strong bg-raised text-zinc-300 hover:bg-hover"><Icon name="dots" /></button>
                )}>
                  {s.git && <MenuItem disabled={!canRedeploy} onClick={() => setAction(redeploy)} about>
                    <Icon name="refresh" className="text-zinc-500" />
                    <span>Redeploy<span className="block text-xs text-zinc-500">{s.spec.site ? 'Copies its files out again, without a new build' : 'Restarts it with fresh containers, without a new build'}</span></span>
                  </MenuItem>}
                  {!s.git && !s.database && !s.spec.image.includes('@') && <MenuItem disabled={!canRedeploy} onClick={() => setAction(newest)} about>
                    <Icon name="download" className="text-zinc-500" />
                    <span>Get the newest version<span className="block text-xs text-zinc-500 [overflow-wrap:anywhere]">Deploys the latest {s.spec.image}</span></span>
                  </MenuItem>}
                  {!s.preview && <MenuItem onClick={() => setDuplicating(true)} about>
                    <Icon name="copy" className="text-zinc-500" />
                    <span>Duplicate…<span className="block text-xs text-zinc-500">A new service with the same settings</span></span>
                  </MenuItem>}
                </Menu>
              </>
            )}
          </div>
          <span className="flex shrink-0 items-center"><FullButton /><CloseButton onClose={onClose} /></span>
        </div>
        {!calm && !(activeMove(s) && activeMove(s)?.status !== 'preparing') && <HealthStrip tone={health.tone} label={health.label} detail={health.detail}
          onDiagnose={deploy && health.tone === 'bad' && !plan ? () => { setDiagnoseStart({}); go('diagnosis') } : undefined}
          onLimit={deploy && !plan && /out of memory/.test(health.detail ?? '') ? () => {
            go('settings')
            window.setTimeout(() => document.getElementById('memory-and-cpu')?.scrollIntoView({ block: 'start' }), 150)
          } : undefined}
          extra={blocker ? <Button size="sm" onClick={() => navigate(servicePath(project, env, blocker, 'deployments'), { keepScroll: true })}>Open {blocker}</Button>
            : s.spec.once && s.deploy.status === 'failed' && tab !== 'logs' ? <Button size="sm" onClick={() => go('logs')}>Open logs</Button>
              : plan && hasOverview && tab !== 'overview' ? <Button size="sm" onClick={() => go('overview')}><Icon name="sparkle" className="size-3.5" />See the proposed fix</Button>
              : deploy && asleep(s) && <WakeButton s={s} onWoken={res.reload} onError={setWakeError} />} />}
        {asleep(s) && wakeError && <ErrorNote>{wakeError}</ErrorNote>}
        {!!s.moves?.length && <Suspense><MoveStatus s={s} nodes={nodes} canEdit={deploy} onChanged={res.reload} onSettings={() => {
          go('settings')
          window.setTimeout(() => document.getElementById('server')?.scrollIntoView({ block: 'start' }), 150)
        }} /></Suspense>}
        {s.maintenance?.enabled && (
          <div role="status" className="flex items-center justify-between gap-3 rounded-lg border border-accent/50 bg-accent/10 px-3.5 py-2 text-sm">
            <Status tone="warn"><span className="font-medium">In maintenance: visitors get a 503 page</span></Status>
            <Button size="sm" variant="ghost" className="-my-1" onClick={() => go('domains')}>Manage</Button>
          </div>
        )}
        <PanelTabs tab={tab} onChange={go} tabs={[
          { id: 'overview' as const, label: 'Overview' },
          { id: 'deployments' as const, label: 'Deployments' },
          { id: 'data' as const, label: 'Data' },
          { id: 'database' as const, label: isStorage(s) ? 'Storage' : 'Database' },
          { id: 'logs' as const, label: 'Logs' },
          { id: 'variables' as const, label: <>Variables <span className="ml-1 text-xs text-zinc-500">{Object.keys(variablesOf(next).env).length + variablesOf(next).secrets.length}</span></> },
          { id: 'metrics' as const, label: 'Metrics' },
          { id: 'domains' as const, label: 'Domains' },
          { id: 'settings' as const, label: 'Settings' },
        ].filter((t) => tabs.includes(t.id))} more={[
          { id: 'shell' as const, label: 'Shell', icon: 'terminal' as const, text: 'Run commands inside it' },
          { id: 'files' as const, label: 'Files', icon: 'folder' as const, text: 'Look, change, upload, download' },
          { id: 'cron' as const, label: 'Cron jobs', icon: 'clock' as const, text: 'Commands on a schedule' },
          { id: 'backups' as const, label: 'Backups', icon: 'disk' as const, text: 'Copies of its files' },
          { id: 'security' as const, label: 'Security', icon: 'shield' as const, text: holesText(s.holes) },
          { id: 'diagnosis' as const, label: 'Diagnosis', icon: 'sparkle' as const, text: 'Ask the AI what is wrong' },
        ].filter((t) => tabs.includes(t.id))} />
      </header>

      <div className={`@container min-h-0 flex-1 overflow-y-auto ${wideTabs.includes(tab) ? '' : '[&>*]:max-w-[96rem]'}`}>
        {tab === 'overview' && (s.database
          ? <DatabaseOverview key={s.id} s={s} siblings={siblings} onChanged={res.reload} go={go} />
          : <AppOverview key={s.id} s={s} siblings={siblings} nodes={nodes} deploys={deploys} builds={builds} health={health} plan={plan} open={opened} onOpen={setOpened} go={go} onRollback={onRollback} onDiagnose={onDiagnose} onCancel={onCancel} />)}
        {tab === 'deployments' && (
          <div className="p-4 sm:p-6">
            <Deployments service={s} deploys={deploys} builds={builds} open={opened === undefined ? openBuild(builds) : opened} onOpen={setOpened}
              broken={health.tone === 'bad'} onDiagnose={onDiagnose} onRollback={onRollback} onCancel={onCancel} />
          </div>
        )}
        <Suspense key={renewed} fallback={<div className="p-6"><Loading /></div>}>
          {tab === 'variables' && !deploy && <ReadOnlyVariables s={s} />}
          {tab === 'variables' && deploy && (
            <Variables key={s.id} service={next} siblings={siblings.map(staged)}
              onSave={async (change) => {
                const now = await api.setEnv(project, env, name, change)
                saved()
                return staged(now)
              }} />
          )}
          {tab === 'logs' && <LogsTab s={s} />}
          {site && (tab === 'shell' || tab === 'files' || tab === 'security') && <div className="p-6"><Empty>{s.name} runs in no container: DokForge serves its files itself. There is nothing here to look into.</Empty></div>}
          {tab === 'shell' && deploy && !site && <ShellTab key={s.id} s={s} />}
          {tab === 'files' && !s.database && deploy && !site && <FilesTab key={s.id} s={s} />}
          {tab === 'cron' && !s.database && <CronTab key={s.id} s={s} deploy={deploy} />}
          {tab === 'security' && !site && <HolesTab s={s} deploy={deploy} onChanged={res.reload} />}
          {tab === 'metrics' && <ServiceMetricsTab s={s} services={siblings} />}
          {tab === 'diagnosis' && <DiagnosisTab s={s} start={diagnoseStart} onStarted={() => setDiagnoseStart(null)} />}
          {tab === 'domains' && (!s.database || isStorage(s)) && <DomainsTab key={s.id} s={s} siblings={siblings} canEdit={deploy} onChanged={res.reload} />}
          {tab === 'data' && s.database && !isStorage(s) && deploy && <DataTab key={s.id} s={s} />}
          {tab === 'database' && s.database && <DatabaseTab s={s} siblings={siblings} onChanged={res.reload} />}
          {tab === 'backups' && !s.database && !!s.spec.volumes?.length && <VolumeBackupsTab key={s.id} s={s} onChanged={res.reload} />}
          {tab === 'settings' && <ServiceSettings s={next} siblings={siblings} onNewest={() => setAction(newest)} nodes={nodes} canScale={deploy} onChanged={res.reload} onSaved={saved} onScaled={() => { toast('Saved'); res.reload() }} onDelete={!deploy ? undefined : () => setAction({
            title: `Delete ${s.name}?`,
            disabled: takers.length > 0,
            body: (
              <div className="space-y-3">
                {takers.length > 0 && (
                  <div className="space-y-2 text-zinc-200">
                    <p>{takers.length === 1 ? 'This app uses' : 'These apps use'} the variables of {name}. Take <Code>{`\${{${name}.…}}`}</Code> out of {takers.length === 1 ? 'its' : 'their'} variables first:</p>
                    <div className="flex flex-wrap gap-2">{takers.map((a) => <AppLink key={a.id} a={a} />)}</div>
                  </div>
                )}
                <p>{s.database
                  ? <>{name} stops and leaves {env}. Its data and passwords are kept: to have it back, choose Create, then Database. A new one called {name} starts empty.</>
                  : <>{name} stops and leaves {env}. Its volumes stay on the server.</>}</p>
              </div>
            ),
            confirm: `Delete ${s.name}`,
            danger: true,
            run: async () => {
              await api.deleteService(project, env, name)
              toast(`Deleted ${name}`)
              dropDrafts(projectPath(project, env))
              navigate(projectPath(project, env))
            },
          })} />}
        </Suspense>
      </div>

      {duplicating && <Suspense><Duplicate s={s} onClose={() => setDuplicating(false)} /></Suspense>}
      {action && (
        <Confirm title={action.title} body={action.body} confirm={action.confirm} close={action.close} danger={action.danger} disabled={action.disabled}
          onConfirm={async () => {
            await action.run()
            res.reload()
          }}
          onClose={() => setAction(null)} />
      )}
    </>,
  )
}

type Tab = { id: PanelTab; label: ReactNode }
type MoreTab = Tab & { icon: IconName; text: string }

// PanelTabs shows the everyday tabs in a row and the rest behind More, whose
// label is the open one's name.
// PanelTabs shows as many tabs as fit, and the rest at the top of More.
function PanelTabs({ tab, tabs, more, onChange }: {
  tab: PanelTab
  tabs: Tab[]
  more: MoreTab[]
  onChange: (t: PanelTab) => void
}) {
  const box = useRef<HTMLDivElement>(null)
  const [fits, setFits] = useState(tabs.length)
  const ids = tabs.map((t) => t.id).join()
  useLayoutEffect(() => {
    const strip = box.current?.querySelector('[role=tablist]')
    if (!strip) return
    // Tabs without room wrap onto a second row, which is not seen.
    const measure = () => {
      const top = (strip.children[0] as HTMLElement).offsetTop
      setFits([...strip.children].filter((c) => (c as HTMLElement).offsetTop === top).length)
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(strip)
    return () => ro.disconnect()
  }, [ids])
  const rest = [...tabs.slice(fits).map((t) => ({ ...t, icon: tabIcons[t.id] ?? 'list', text: '' })), ...more]
  const other = rest.find((m) => m.id === tab)
  return (
    <div ref={box} className="-mx-4 flex h-[41px] items-stretch sm:-mx-6">
      <Tabs className="h-[41px] min-w-0 flex-wrap content-start overflow-hidden pl-1 sm:pl-3 [&>button]:shrink-0 [&>button]:whitespace-nowrap"
        value={tab} onChange={onChange} tabs={tabs.map((t, i) => ({ ...t, hidden: i >= fits }))} />
      <div className="flex shrink-0">
        <Menu align="right" className="w-64" button={(open) => (
          <button type="button" aria-expanded={open} className={`relative flex h-full items-center gap-1 pl-3 pr-4 text-sm transition-colors ${other ? 'text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
            {other?.label ?? 'More'}<Icon name="chevron" className="size-3.5" />
            {other && <span className="absolute inset-x-2 -bottom-px h-0.5 rounded-full bg-accent" />}
          </button>
        )}>
          {rest.map((m) => (
            <MenuItem key={m.id} active={m.id === tab} onClick={() => { onChange(m.id) }}>
              <Icon name={m.icon} className="text-zinc-500" />
              <span><span className="block">{m.label}</span>{m.text && <span className="block text-xs text-zinc-500">{m.text}</span>}</span>
            </MenuItem>
          ))}
        </Menu>
      </div>
    </div>
  )
}

const tabIcons: Partial<Record<PanelTab, IconName>> = {
  overview: 'pulse', deployments: 'rocket', data: 'table', database: 'database', variables: 'key', logs: 'list', metrics: 'chart', domains: 'globe', settings: 'settings',
}

// These use all the room there is; forms and lists stop where a line gets too
// long to follow.
const wideTabs: PanelTab[] = ['data', 'logs', 'metrics', 'shell', 'files']

function FullButton() {
  const full = !!usePrefs().panelFull
  if (full) return <Button size="sm" variant="ghost" title="Show it beside the map" onClick={() => setPrefs({ panelFull: false })} className="max-[1040px]:hidden"><Icon name="side" />Beside the map</Button>
  return (
    <button type="button" aria-label="Open as a full page" title="Open as a full page" onClick={() => setPrefs({ panelFull: true })} className="rounded-lg p-1.5 text-zinc-500 hover:bg-hover hover:text-zinc-100 max-[1040px]:hidden">
      <Icon name="expand" />
    </button>
  )
}

function CloseButton({ onClose }: { onClose: () => void }) {
  return (
    <button type="button" aria-label="Close" title="Close (Esc)" onClick={onClose} className="rounded-lg p-1.5 text-zinc-500 hover:bg-hover hover:text-zinc-100">
      <Icon name="x" />
    </button>
  )
}

// Group is one of the parts of a page of settings: what it is about, then its
// sections.
function Group({ id, icon, title, about, children }: { id: string; icon: IconName; title: string; about: string; children: ReactNode }) {
  return (
    <div id={id} className="scroll-mt-14 border-b border-line pb-9 last:border-b-0 last:pb-0 @2xl:scroll-mt-6">
      <header className="mb-5 flex items-center gap-3">
        <span className={`grid size-9 shrink-0 place-items-center rounded-lg border ${id === 'danger' ? 'border-rose-500/25 bg-rose-500/10 text-rose-300' : 'border-line bg-raised text-zinc-300'}`}><Icon name={icon} className="size-[18px]" /></span>
        <div className="min-w-0">
          <h3 className="text-base font-semibold tracking-tight text-zinc-100">{title}</h3>
          <p className="text-xs text-zinc-500">{about}</p>
        </div>
      </header>
      <div className="space-y-6">{children}</div>
    </div>
  )
}

function Section({ title, hint, actions, children }: { title?: string; hint?: string; actions?: ReactNode; children: ReactNode }) {
  return (
    <section>
      <div className="mb-2.5 flex flex-wrap items-baseline gap-x-2 gap-y-2 empty:hidden">
        {title && <h3 className="shrink-0 text-sm font-medium text-zinc-200">{title}</h3>}
        {hint && <span className={`text-xs text-zinc-500 ${actions ? 'max-sm:hidden' : ''}`}>{hint}</span>}
        {actions && <div className="ml-auto flex items-center gap-1.5">{actions}</div>}
      </div>
      {children}
    </section>
  )
}

function HealthStrip({ tone, label, detail, onDiagnose, onLimit, extra }: { tone: Tone; label: string; detail?: string; extra?: ReactNode; onDiagnose?: () => void; onLimit?: () => void }) {
  const style = {
    ok: 'border-emerald-500/25 bg-emerald-500/10',
    busy: 'border-sky-500/25 bg-sky-500/10',
    warn: 'border-amber-500/25 bg-amber-500/10',
    bad: 'border-rose-500/30 bg-rose-500/10',
    idle: 'border-line bg-raised/50',
  }[tone]
  return (
    <div className={`rounded-lg border px-3.5 py-2.5 text-sm ${style}`} role={tone === 'bad' ? 'alert' : 'status'}>
      <div className="flex flex-wrap items-center gap-x-2">
        <Status tone={tone}><span className="font-medium">{label}</span></Status>
        {(onDiagnose || onLimit || extra) && (
          <span className={`flex shrink-0 items-center gap-1 sm:-my-1 ${extra ? 'ml-auto' : 'max-sm:order-last max-sm:mt-2 sm:ml-auto'}`}>
            {extra}
            {onLimit && <Button size="sm" variant="ghost" onClick={onLimit}>Memory settings</Button>}
            {onDiagnose && <Button size="sm" variant="ghost" onClick={onDiagnose}><Icon name="sparkle" className="size-3.5" /> Diagnose</Button>}
          </span>
        )}
        {detail && <pre className="mt-1 max-h-24 min-w-0 basis-full overflow-y-auto whitespace-pre-wrap break-words pl-4 font-sans text-xs text-zinc-400">{detail}</pre>}
      </div>
    </div>
  )
}

// Variables edits a service's variables and secrets together. Changes are
// staged, and deploy at once with one button.

// A name gets a third, and its value what is left.
const nameWidth = 'w-[32%] @4xl:w-[30%]'
const scopeLabels: Record<BuildScope, string> = { runtime: 'Running app', build: 'App and build', 'build-only': 'Build only' }

const savedOf = (s: Service): Saved => ({ ...variablesOf(s), scopes: s.build_vars ?? {} })

// ReadOnlyVariables shows a Viewer the variables, and only the names of
// secrets.
function ReadOnlyVariables({ s }: { s: Service }) {
  const vars = savedOf(s)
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
            <div key={k} className="grid grid-cols-[minmax(8rem,14rem)_1fr] gap-3 px-4 py-2"><dt className="text-zinc-300">{k}<ScopeNote scope={scopeOf(vars, k)} /></dt><dd className="break-all text-zinc-400">{v}</dd></div>
          ))}
          {secrets.map((k) => (
            <div key={k} className="grid grid-cols-[minmax(8rem,14rem)_1fr] gap-3 px-4 py-2"><dt className="text-zinc-300">{k}<ScopeNote scope={scopeOf(vars, k)} /></dt><dd className="text-zinc-500">secret</dd></div>
          ))}
        </dl>
      )}
    </div>
  )
}

function ScopeNote({ scope }: { scope: BuildScope }) {
  if (scope === 'runtime') return null
  return <span className="ml-2 font-sans text-xs text-zinc-500">{scopeLabels[scope]}</span>
}

// rawOf is what the raw editor starts with: all but the secrets.
const rawOf = (f: Form) => writeEnv(f.rows.filter((r) => !r.secret && !r.removed && r.key.trim()).map((r) => ({ key: r.key.trim(), value: r.value })))

// Typing is what the Variables tab holds: its rows, the text of the raw editor
// while that is open, the variables it has seen last, and the names of those
// somebody else changed while they were being changed here.
type Typing = { form: Form; raw: string | null; seen: string; clashes: string[] }

function Variables({ service: s, siblings, onSave }: { service: Service; siblings: Service[]; onSave: (c: EnvChange) => Promise<Service> }) {
  const now = savedOf(s)
  const seen = JSON.stringify(now)
  const [kept, setKept] = useDraft<Typing>(`variables:${s.id}`, {
    at: servicePath(s.project, s.environment, s.name), what: `the variables of ${s.name}`,
    typed: ({ form, raw }) => form.rows.some((r) => unsaved(r, form.saved)) || (raw !== null && raw !== rawOf(form)),
  }, () => ({ form: formOf(now), raw: null, seen, clashes: [] }))
  const { form, raw } = kept
  const { rows, saved } = form
  // A deploy or somebody else may change the variables meanwhile: that is
  // taken in around what was typed. Text typed in the raw editor stays as it
  // is until it is used, so there it is done apart.
  const open = raw !== null && raw !== rawOf(form)
  const whole = useMemo(() => {
    const typed = open ? fromText(form, readEnv(raw)) : form
    return seen === kept.seen ? { form: typed, clashes: [] } : merge(typed, JSON.parse(seen) as Saved)
  }, [form, raw, open, seen, kept.seen])
  const known = [...new Set([...kept.clashes, ...whole.clashes])]
  const take = (raw: string | null) => setKept({ form: whole.form, raw, seen, clashes: known })
  if (seen !== kept.seen && !open) take(raw === null ? null : rawOf(whole.form))
  const setRows = (f: (rows: Row[]) => Row[]) => setKept((t) => ({ ...t, form: { ...t.form, rows: f(t.form.rows) } }))
  const setRaw = (raw: string | null) => setKept((t) => ({ ...t, raw }))
  const [reveal, setReveal] = useState<Set<number>>(new Set())
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const update = (id: number, patch: Partial<Row>) => setRows((rs) => rs.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  const startOver = (saved: Saved) => {
    setKept({ form: formOf(saved), raw: null, seen, clashes: [] })
    setReveal(new Set())
    setError('')
  }
  // A new row's name field takes the focus.
  const [focus, setFocus] = useState(-1)
  const add = (secret: boolean, key = '', value = '') => {
    setFocus(whole.form.next)
    if (raw !== null) take(null)
    setKept((t) => ({ ...t, form: { ...t.form, next: t.form.next + 1, rows: [...t.form.rows, newRow(t.form.next, { key, value, secret })] } }))
  }
  const live = whole.form.rows.filter((r) => !r.removed)
  const hideable = live.filter((r) => !r.stored || r.replace)
  const allShown = hideable.length > 0 && hideable.every((r) => reveal.has(r.id))

  const { change, count, problem, rebuilds } = useMemo(() => {
    const form = whole.form
    const { change, names } = changeOf(form)
    const files = (s.spec.files ?? []).map((f) => f.variable)
    let problem = ''
    const live = form.rows.filter((r) => !r.removed && r.key.trim())
    const keys = live.map((r) => r.key.trim())
    const dup = keys.find((k, i) => keys.indexOf(k) !== i)
    if (dup) problem = `${dup} is listed twice.`
    for (const r of live) {
      const k = r.key.trim()
      if (!problem && /[=\s]/.test(k)) problem = `${k}: a name cannot contain = or spaces.`
      if (!problem && files.includes(k)) problem = `${k} holds the content of a config file. Change it in Settings.`
      if (!problem && k.startsWith('DOKFORGE_')) problem = `${k}: names starting with DOKFORGE_ are DokForge's.`
      if (!problem && r.secret && (!r.stored || r.replace) && !r.value) problem = `Give ${k} a value.`
      const builds = change.build?.[k] ?? 'runtime'
      if (!problem && builds !== 'runtime' && !/^[A-Za-z_][A-Za-z0-9_]*$/.test(k)) problem = `${k}: a build variable's name is letters, digits and underscores.`
    }
    const rebuilds = !!s.git && names.some((k) => scopeOf(form.saved, k) !== 'runtime' || (change.build?.[k] ?? 'runtime') !== 'runtime')
    return { change, count: names.length, problem, rebuilds }
  }, [whole, s])
  const clashes = known.filter((k) => k in (change.change_env ?? {}) || k in (change.secrets ?? {}))
  // DokForge's own rollback of a failed deploy does not hold builds back.
  const rolledBack = !!s.git && !!s.deploy.rollback_of && !s.deploy.automatic
  // Names marked for the build that this environment gives no value, as in
  // a copy, which gets no secrets.
  const unset = Object.keys(s.build_vars ?? {}).filter((k) => !rows.some((r) => !r.removed && r.key.trim() === k)).sort()

  // Those removed by a change that waits: the running app still has them.
  const gone = (s.held?.changes ?? []).filter((c) => c.kind === 'variable' && c.action === 'remove' && !rows.some((r) => r.key.trim() === c.name)).map((c) => c.name)

  const save = async () => {
    setBusy(true)
    setError('')
    try {
      startOver(savedOf(await onSave(change)))
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }

  const builtins: [string, string][] = [
    ['DOKFORGE_PROJECT', s.project],
    ['DOKFORGE_ENVIRONMENT', s.environment],
    ['DOKFORGE_SERVICE', s.name],
    ['DOKFORGE_PRIVATE_HOST', privateHost(s)],
    ...(s.domains[0] ? [['DOKFORGE_PUBLIC_URL', `https://${s.domains[0].host}`] as [string, string]] : []),
  ]
  const others = siblings.filter((x) => x.name !== s.name)
  const shared = useResource(['shared', s.project, s.environment], () => api.shared(s.project, s.environment)).data
  const hasShared = !!shared && Object.keys(shared.env ?? {}).length + (shared.secret_keys ?? []).length > 0
  const hidden = rows.filter((r) => r.secret && !r.removed).length
  const cell = 'h-8 min-w-0 text-ellipsis rounded-md border border-transparent bg-transparent px-2 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 hover:border-line focus:border-accent focus:bg-canvas focus:outline-none'

  return (
    <div className="flex min-h-full flex-col">
      <div className="flex-1 space-y-6 p-4 sm:p-6">
        <Section title={plural(live.length, 'variable')} hint="for this service in this environment" actions={
          <>
            <Button size="sm" variant="ghost" onClick={() => (raw === null ? setRaw(rawOf(form)) : take(null))}>
              <Icon name="code" className="size-3.5" /> {raw === null ? 'Raw editor' : 'Table'}
            </Button>
            <Button size="sm" variant="ghost" onClick={() => add(true)}><Icon name="lock" className="size-3.5" /> New secret</Button>
            <Button size="sm" onClick={() => add(false)}><Icon name="plus" className="size-3.5" /> New variable</Button>
          </>
        }>
          {raw !== null ? (
            <div className="space-y-2">
              <Editor value={raw} onChange={setRaw} language="ini" wrap aria-label="Variables as KEY=VALUE lines"
                className="min-h-46 w-full rounded-xl border border-line bg-canvas text-xs leading-relaxed text-zinc-100 focus-within:border-accent" />
              <p className="text-xs text-zinc-500">One KEY=VALUE per line, like a .env file.{hidden > 0 && ` ${plural(hidden, 'secret')} ${hidden === 1 ? 'is' : 'are'} not shown here and ${hidden === 1 ? 'stays as it is' : 'stay as they are'}.`}</p>
            </div>
          ) : rows.length + gone.length === 0 ? (
            <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
              No variables. Add one, or paste a .env file where the name of a new one goes.
            </div>
          ) : (
            <ul className="rounded-xl border border-line">
              <li className="flex items-center gap-2 rounded-t-xl border-b border-line bg-raised/40 px-2 py-1.5 text-xs text-zinc-500 max-sm:hidden">
                <span className="w-5 shrink-0" />
                <span className={`${nameWidth} shrink-0 px-2`}>Name</span>
                <span className="flex-1 px-2">Value</span>
                {s.git && <span className="w-32 shrink-0 px-1 @max-4xl:hidden">Used by</span>}
                <span className="flex w-28 shrink-0 justify-end">
                  <button type="button" className="hover:text-zinc-200" onClick={() => setReveal(new Set(allShown ? [] : rows.map((r) => r.id)))}>{allShown ? 'Hide all' : 'Show all'}</button>
                </span>
              </li>
              {rows.map((r) => {
                // What only points at another service hides nothing, and what is
                // being typed is seen by who types it.
                const shown = reveal.has(r.id) || (!r.secret && (r.from === undefined || harmless(r.value)))
                const editable = !r.stored || r.replace
                const waiting = waits(s, `variable:${r.key}`)
                const mine = unsaved(r, saved)
                return (
                  <li key={r.id} title={mine ? 'Not saved yet' : waiting ? 'Saved, not deployed yet' : undefined}
                    className={`group flex items-center gap-2 border-b border-line px-2 py-1 last:rounded-b-xl last:border-b-0 max-sm:flex-wrap max-sm:gap-y-0.5 max-sm:py-2 sm:@max-4xl:flex-wrap sm:@max-4xl:gap-y-0 ${mine ? 'bg-accent/[0.07]' : ''} ${mine || waiting ? 'shadow-[inset_2px_0_0_var(--color-accent)]' : ''} ${r.removed ? '[&>*]:opacity-40' : ''}`}>
                    <span className="flex w-5 shrink-0 justify-center" title={r.secret ? 'Secret: never shown again, never copied to other environments or previews' : undefined}>
                      {r.secret && <Icon name="lock" className="size-3.5 text-amber-300/80" />}
                    </span>
                    <input aria-label="Name" value={r.key} title={r.key || undefined} placeholder="NAME" readOnly={r.stored} autoFocus={r.id === focus}
                      onChange={(e) => update(r.id, { key: e.target.value.replace(/\s/g, '') })}
                      // A whole .env file is as easy to paste as one name.
                      onPaste={(e) => {
                        const lines = pastedEnv(e.clipboardData.getData('text'))
                        if (!lines.length || r.stored) return
                        e.preventDefault()
                        setKept((t) => ({ ...t, form: paste(t.form, r.id, lines) }))
                      }}
                      className={`${cell} ${waiting && !mine ? '@4xl:w-[calc(30%-5.5rem)] sm:@max-4xl:w-[32%]' : nameWidth} shrink-0 max-sm:w-auto max-sm:flex-1 ${r.removed ? 'line-through' : ''} ${r.stored ? 'cursor-default hover:border-transparent focus:border-transparent focus:bg-transparent' : ''}`} />
                    {waiting && !mine && <span className="w-20 shrink-0 text-right sm:@max-4xl:order-5 sm:@max-4xl:w-auto"><Pill tone="accent">not deployed</Pill></span>}
                    {editable ? (
                      <ValueInput aria-label={`Value of ${r.key || 'variable'}`} value={r.value} others={others} shared={shared}
                        placeholder={r.replace ? 'new value' : others.length ? 'value, or ${ for another service\'s' : 'value'} type={shown ? 'text' : 'password'}
                        onChange={(value) => update(r.id, { value })} className={`${cell} max-sm:order-2 max-sm:ml-7`} />
                    ) : (
                      <span className="flex-1 px-2 max-sm:order-2 max-sm:ml-7 font-mono text-xs tracking-widest text-zinc-500">••••••••</span>
                    )}
                    {(s.git || scopeOf(saved, r.key.trim()) !== 'runtime') && (
                      <select aria-label={`What uses ${r.key || 'the variable'}`} title="Who gets it: the running app, its build, or both" disabled={r.removed}
                        value={r.scope ?? scopeOf(saved, r.key.trim())} onChange={(e) => update(r.id, { scope: e.target.value as BuildScope })}
                        className="h-7 w-32 shrink-0 rounded-md max-sm:order-4 max-sm:ml-8 max-sm:w-auto sm:@max-4xl:order-4 sm:@max-4xl:ml-8 sm:@max-4xl:mb-0.5 sm:@max-4xl:h-6 sm:@max-4xl:w-auto border border-transparent bg-transparent px-1 text-xs text-zinc-400 hover:border-line focus:border-accent focus:bg-canvas focus:outline-none">
                        {(Object.keys(scopeLabels) as BuildScope[]).map((id) => <option key={id} value={id}>{scopeLabels[id]}</option>)}
                      </select>
                    )}
                    <span className="flex w-28 shrink-0 items-center justify-end gap-0.5 opacity-60 group-focus-within:opacity-100 group-hover:opacity-100 max-sm:w-auto max-sm:opacity-100">
                      {!r.secret && !r.removed && !!r.value && <CopyIcon text={r.value} label={`Copy the value of ${r.key || 'the variable'}`} />}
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
                        if (r.from === undefined) setRows((rs) => rs.filter((x) => x.id !== r.id))
                        else update(r.id, { removed: !r.removed })
                      }} />
                    </span>
                    <span aria-hidden className="order-1 hidden h-0 basis-full max-sm:block" />
                    <span aria-hidden className="order-3 hidden h-0 basis-full max-sm:block sm:@max-4xl:block" />
                  </li>
                )
              })}
              {gone.map((k) => (
                <li key={k} className="flex min-h-10 items-center gap-2 border-b border-line px-2 py-1 text-xs shadow-[inset_2px_0_0_var(--color-accent)] last:rounded-b-xl last:border-b-0">
                  <span className="w-5 shrink-0" />
                  <span className="min-w-0 break-all px-2 font-mono text-zinc-500 line-through">{k}</span>
                  <Pill tone="accent">removed, not deployed</Pill>
                </li>
              ))}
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
              A build gets only the variables marked for it. Make passwords and keys secrets (the lock): anyone who has the built app can read its plain build variables.
            </p>
          )}
        </Section>

        {!s.database && <Section title="Connect to another service" hint="adds the variable your app needs to reach it">
          {others.length === 0
            ? <p className="text-xs text-zinc-500">Nothing else runs in {s.environment} yet. A database or another app you add there shows up here.</p>
            : (
              <>
                <ConnectList others={others} saved={Object.values(saved.env)} taken={live.map((r) => r.key.trim())} values={live.map((r) => ({ key: r.key, value: r.value }))} onAdd={(vars) => vars.forEach((v) => add(false, v.key, v.value))} />
                <p className="mt-2 text-xs text-zinc-500">To use any other value of a service, type <Code>{'${'}</Code> and pick it from the list. It stays up to date when that service changes.</p>
              </>
            )}
        </Section>}

        <Section title="Shared variables" hint={`set once for all of ${s.environment}`} actions={
          <Link to={projectPath(s.project, s.environment, '/settings')} className="text-xs text-accent-strong hover:underline">{hasShared ? 'Manage' : 'Add one'}</Link>
        }>
          {hasShared && <SharedList service={s.name} shared={shared} values={live.map((r) => r.value)} taken={live.map((r) => r.key.trim())} onAdd={(k, v) => add(false, k, v)} />}
          {shared && !hasShared && <p className="text-xs text-zinc-500">When several services need the same value, such as an API key, keep it in one place and use it here.</p>}
        </Section>

        <Section title="Provided by DokForge">
          <ul className="overflow-hidden rounded-xl border border-line">
            {builtins.map(([k, v]) => (
              <li key={k} className="flex items-center gap-x-2 border-b border-line px-4 py-2 font-mono text-xs last:border-b-0 max-sm:flex-col max-sm:items-start">
                <span className="w-[42%] text-zinc-400 max-sm:w-auto">{k}</span><span className="truncate text-zinc-500">{v}</span>
              </li>
            ))}
          </ul>
        </Section>
      </div>

      {(count > 0 || error) && (
        <div className="sticky bottom-0 z-10 border-t border-accent/30 bg-panel/95 px-4 py-3 backdrop-blur sm:px-6">
          {error && <div className="mb-2"><ErrorNote>{error}</ErrorNote></div>}
          {clashes.length > 0 && (
            <p role="status" className="mb-2 text-xs text-amber-300">
              Somebody else changed {clashes.map((k, i) => <span key={k}>{i > 0 && (i === clashes.length - 1 ? ' and ' : ', ')}<span className="font-mono">{k}</span></span>)} while you were typing. {s.review_changes ? 'Save' : 'Deploy changes'} keeps what you typed, Discard keeps what they saved.
            </p>
          )}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            <span className="text-sm max-sm:basis-full">
              <span className="font-medium">{count} {s.review_changes ? 'unsaved change' : 'change'}{count === 1 ? '' : 's'}</span>
              {problem ? <span className="ml-2 text-rose-300">{problem}</span> : <span className="ml-2 text-zinc-500">{s.review_changes ? 'saving does not deploy yet' : !rebuilds ? 'go live together, once the new version is healthy' : rolledBack ? 'saved, but not built: you rolled back to an older version' : 'rebuild the app, then go live together'}</span>}
            </span>
            <div className="ml-auto flex gap-2">
              <Button size="sm" variant="ghost" onClick={() => startOver(now)}>Discard</Button>
              <Button size="sm" variant="accent" busy={busy} disabled={!!problem || count === 0} onClick={save}>{s.review_changes ? 'Save' : <><Icon name="rocket" className="size-3.5" /> Deploy changes</>}</Button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

// shortDigest is enough of a version to tell it from others.
export const shortDigest = (d: string) => d.replace('sha256:', '').slice(0, 12)

// OnPush says how pushes reach a service built from git: through the
// GitHub App, or a repository webhook to add by hand.
// BuildWith says how the service is built: mirrors GitSource.BuildWith.
function BuildWith({ git }: { git: GitSource }) {
  const file = git.dockerfile || 'Dockerfile'
  const path = <span className="break-all font-mono text-xs">{[git.context, file].filter(Boolean).join('/')}</span>
  if (git.builder === 'railpack') return <span>Automatic <span className="text-zinc-500">(Railpack finds out how)</span></span>
  if (git.builder === 'dockerfile' || file !== 'Dockerfile') return path
  return <span>{path} <span className="text-zinc-500">if there is one, else automatic</span></span>
}

// WatchPaths sets which files a push must change to build the service.
function WatchPaths({ s }: { s: Service }) {
  const canEdit = useCan('developer')
  const [saved, setSaved] = useState((s.git?.watch ?? []).join('\n'))
  const [typed, setValue] = useDraft<string | null>(`watch:${s.id}`, {
    at: servicePath(s.project, s.environment, s.name), what: `the watch paths of ${s.name}`, typed: (v) => v !== null && v !== saved,
  }, () => null)
  const value = typed ?? saved
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      const view = await api.setWatch(s.project, s.environment ?? '', s.name, value.split('\n').map((p) => p.trim()).filter(Boolean))
      const next = (view.git?.watch ?? []).join('\n')
      setSaved(next)
      setValue(null)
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
        rows={Math.max(2, value.split('\n').length + 1)} placeholder={'Every file. For example: src/**'}
        className="w-full rounded-lg border border-line bg-canvas px-3 py-1.5 font-mono text-xs text-zinc-100 focus:border-accent focus:outline-none" />
      <div className="text-xs text-zinc-500">
        One pattern per line, from the repository's root; <code>!</code> ignores. A push builds this service only when it changes a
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

// BuildLimit sets how long a build may take.
function BuildLimit({ s }: { s: Service }) {
  const canEdit = useCan('developer')
  const [limit, setLimit] = useState(s.git?.timeout_seconds || 3600)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const save = async (seconds: number) => {
    setBusy(true)
    setError('')
    try {
      const view = await api.setBuildLimit(s.project, s.environment ?? '', s.name, seconds)
      setLimit(view.git?.timeout_seconds || 3600)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  if (!canEdit) return <span>A build may take {ciLimitLabel(limit)}.</span>
  return (
    <div className="space-y-1.5">
      <label className="-my-1 flex items-center gap-2">
        Stop a build after
        <select value={limit} disabled={busy} onChange={(e) => save(Number(e.target.value))}
          className="rounded-lg border border-line bg-canvas px-2 py-1 text-xs text-zinc-100">
          {[...new Set([...ciLimits, limit])].sort((a, b) => a - b).map((v) => <option key={v} value={v}>{ciLimitLabel(v)}</option>)}
        </select>
      </label>
      {error && <div className="text-xs text-rose-300">{error}</div>}
    </div>
  )
}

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
        <Switch checked={on} disabled={busy} onChange={(e) => save(e.target.checked, limit, least)} />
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
  const wh = useResource(['webhook', s.project, s.environment, s.name, s.git?.repository, s.git?.branch],
    () => api.webhook(s.project, s.environment ?? '', s.name), { once: true })
  const [show, setShow] = useState(false)
  if (!wh.data) return <span className="text-zinc-500">Builds and deploys.</span>
  if (wh.data.via_app) {
    return <span className="text-zinc-400">Builds and deploys. Pushes and pull requests arrive through the GitHub App.</span>
  }
  if (wh.data.via_connection) {
    return (
      <span className="text-zinc-400">
        Builds and deploys. DokForge added its webhook through its connection{wh.data.connection ? ` to ${wh.data.connection}` : ''}: pushes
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
        {guide.page && <> Add it at <a href={guide.page} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">{guide.page}</a>.</>}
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
        {changed && <Button size="sm" variant="accent" type="submit" busy={busy}>{saveText(s)}</Button>}
      </span>
      {error && <span className="mt-2 block"><ErrorNote>{error}</ErrorNote></span>}
    </form>
  )
}

// PreDeployEditor sets the command that runs before each new version gets
// traffic (ADR-048).
function PreDeployEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const current = s.spec.pre_deploy
  const was = { command: current?.command ?? '', minutes: current?.timeout_seconds ? String(current.timeout_seconds / 60) : '' }
  const [typed, setTyped] = useDraft<Partial<typeof was>>(`pre-deploy:${s.id}`, {
    at: servicePath(s.project, s.environment, s.name), what: `the pre-deploy command of ${s.name}`,
    typed: (v) => (v.command ?? was.command) !== was.command || (v.minutes ?? was.minutes) !== was.minutes,
  }, () => ({}))
  const { command, minutes } = { ...was, ...typed }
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
      setTyped({})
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
          onChange={(e) => setTyped({ ...typed, command: e.target.value })} />
        <Input type="number" min={0.1} max={60} step="any" value={minutes} disabled={busy || !command.trim()} aria-label="Timeout in minutes"
          placeholder="10" onChange={(e) => setTyped({ ...typed, minutes: e.target.value })} className="w-20 shrink-0" />
        <span className="shrink-0 text-xs text-zinc-500">min</span>
        <Button size="sm" type="submit" disabled={!changed || !valid || busy}>{busy ? 'Saving…' : saveText(s)}</Button>
      </div>
      <div className="mt-2 text-xs text-zinc-500">
        Runs once per deploy in a container of its own, with the variables and volumes of the service, before the new version gets traffic.
        If it fails, the old version keeps serving.
      </div>
      {error && <div className="mt-2"><ErrorNote>{error}</ErrorNote></div>}
    </form>
  )
}

function ServiceSettings({ s, siblings, onNewest, nodes, canScale, onSaved, onScaled, onChanged, onDelete }: {
  s: Service
  siblings: Service[]
  onNewest: () => void
  nodes: Node[]
  canScale: boolean
  // onSaved follows a setting that may wait for review, onScaled one that
  // does not; onChanged anything else that changed.
  onSaved: () => void
  onScaled: () => void
  onChanged: () => void
  onDelete?: () => void
}) {
  const [sourcing, setSourcing] = useState(false)
  const row = (k: string, v: ReactNode) => (
    <div key={k} className="grid gap-x-4 gap-y-1 border-b border-line px-4 py-2.5 text-sm last:border-b-0 sm:grid-cols-[9rem_1fr]">
      <dt className="text-zinc-500">{k}</dt>
      <dd className="min-w-0 text-zinc-200">{v}</dd>
    </div>
  )
  const mono = (v: ReactNode) => <span className="break-all font-mono text-xs">{v}</span>
  const host = privateHost(s)
  // A database's container is DokForge's to run: only its limits change.
  const canEdit = canScale && !s.database
  const once = !!s.spec.once
  const site = !!s.spec.site
  const groups: [string, string][] = [
    ['source', 'Source'], ...(!s.database && !once && (canEdit || site) ? [['website', 'Website'] as [string, string]] : []),
    ['networking', 'Networking'], ...(site ? [] : [['storage', s.database ? 'Storage' : 'Storage and files'] as [string, string]]), ['server', 'Server'],
    ...(canEdit || !!s.status?.container_id || !s.database ? [['deploying', 'Deploying'] as [string, string]] : []),
    ...(canFollow(s) ? [['requests', 'Requests'] as [string, string]] : []), ['scaling', site ? 'Replicas' : 'Resources'], ...(onDelete ? [['danger', 'Danger zone'] as [string, string]] : []),
  ]
  return (
    <div className="gap-8 p-4 pt-0 sm:p-6 sm:pt-0 @2xl:flex @2xl:pt-6">
      <Contents label="Settings of this service" groups={groups} />
      <div className="min-w-0 flex-1 space-y-9 @max-2xl:pt-5">
      {canScale && s.stack && (
        <p className="rounded-xl border border-line bg-raised px-4 py-3 text-xs text-zinc-400">
          This app comes from the Compose file <Code>{s.stack}</Code>. Deploying that file again puts its own settings back, so change lasting things there.
        </p>
      )}
      <Group id="source" icon={s.git ? 'git' : 'box'} title="Source" about="Where the app comes from, and what a push does."><Section>
        <dl className="card overflow-hidden rounded-xl border border-line bg-canvas/40">
          {s.git ? (
            <>
              {row('Repository', (
                <span className="flex items-center justify-between gap-2">
                  <span className="min-w-0">{s.git.repository === 'upload' ? 'Sent by dok up' : mono(s.git.repository)}</span>
                  {canEdit && <Button size="sm" variant="ghost" onClick={() => setSourcing(true)}>Change</Button>}
                </span>
              ))}
              {row('Branch', mono(s.git.branch || 'main'))}
              {row('Build', <BuildWith git={s.git} />)}
              {row('Time limit', <BuildLimit key={s.git.timeout_seconds} s={s} />)}
              {row('Image', mono(s.spec.image || '—'))}
              {row('On push', <OnPush s={s} />)}
              {s.git.repository !== 'upload' && row('Watch paths', <WatchPaths key={(s.git.watch ?? []).join('\n')} s={s} />)}
              {s.git.repository !== 'upload' && row('Wait for CI', <WaitForCI key={`${s.git.wait_for_ci}:${s.git.ci_timeout_seconds}:${s.git.ci_min_wait_seconds}`} s={s} />)}
            </>
          ) : row('Image', canScale && !s.database ? <ImageEditor key={s.spec.image} s={s} onSaved={onSaved} /> : mono(s.spec.image))}
          {!s.git && !s.database && !s.spec.site && canEdit && row('Git', (
            <span className="flex items-center justify-between gap-2">
              <span className="text-zinc-500">Build it from a repository instead</span>
              <Button size="sm" variant="ghost" onClick={() => setSourcing(true)}>Build from git</Button>
            </span>
          ))}
          {!s.git && !s.database && !s.spec.image.includes('@') && row('Version', (
            <span className="flex items-center justify-between gap-2">
              {s.spec.digest ? <span title={s.spec.digest} className="font-mono text-xs">{shortDigest(s.spec.digest)}</span> : <span className="text-zinc-500">The one its server has</span>}
              {canEdit && <Button size="sm" variant="ghost" onClick={onNewest}>Get the newest</Button>}
            </span>
          ))}
          {!canEdit && s.spec.command?.length ? row('Command', mono(commandText(s.spec.command))) : null}
        </dl>
        {sourcing && <SourceForm s={s} onSaved={onChanged} onClose={() => setSourcing(false)} />}
      </Section>
      {canEdit && (
        <Section title="Deploy link">
          <DeployLink key={`${s.project}/${s.environment}/${s.name}`} s={s} />
        </Section>
      )}
      </Group>
      {!s.database && !once && (canEdit || site) && (
        <Group id="website" icon="file" title="Website" about="How visitors get it: from a running container, or straight from its files."><Section>
          {canEdit ? <WebsiteEditor key={JSON.stringify([s.spec.site, s.build.site])} s={s} onSaved={onSaved} />
            : <dl className="card overflow-hidden rounded-xl border border-line bg-canvas/40">{row('Served', siteText(s))}{row('Folder', mono(folderOf(s)))}</dl>}
        </Section></Group>
      )}
      <Group id="networking" icon="globe" title="Networking" about="The addresses your other apps and your visitors use."><Section>
        <dl className="card overflow-hidden rounded-xl border border-line bg-canvas/40">
          {site ? row('Private', <span className="text-zinc-500">None. Other apps use its public address</span>) : row('Private', <span className="flex items-center justify-between gap-2">{mono(host)}<CopyButton text={host} /></span>)}
          {row('Public', s.domains.length ? (
            <span className="flex items-center justify-between gap-2">
              <span className="min-w-0">{s.domains.map((d) => <span key={d.host} className="block font-mono text-xs"><Host name={d.host} />{!site && <span className="whitespace-nowrap text-zinc-500"> → :{d.port || 80}</span>}</span>)}</span>
              {(!s.database || isStorage(s)) && <Button size="sm" variant="ghost" onClick={() => navigate(servicePath(s.project, s.environment, s.name, 'domains'), { replace: true, keepScroll: true })}>Manage</Button>}
            </span>
          ) : (
            <span className="flex items-center justify-between gap-2">
              {s.path_of?.length ? <span className="min-w-0">{s.path_of.map((p) => <span key={p.host + p.path} className="block break-all font-mono text-xs">{p.host}{p.path}</span>)}</span>
                : <span className="text-zinc-500">{once ? 'None: it runs once and stops' : 'No domain'}</span>}
              {canScale && (!s.database || isStorage(s)) && !once && <Button size="sm" variant="ghost" onClick={() => navigate(servicePath(s.project, s.environment, s.name, 'domains'), { replace: true, keepScroll: true })}>Add one</Button>}
            </span>
          ))}
          {site ? null : canEdit && !once ? row('Server ports', <PortsEditor key={JSON.stringify(s.spec.ports)} s={s} onSaved={onSaved} />) : s.spec.ports?.length ? row('Server ports', mono(s.spec.ports.map((p) => `${p.host_port}→${p.container_port}`).join(', '))) : null}
        </dl>
      </Section></Group>
      {!site && <Group id="storage" icon="disk" title={s.database ? 'Storage' : 'Storage and files'} about="What stays when the app is deployed or restarted."><Section title={s.database ? undefined : 'Folders'}>
        <StorageEditor s={s} canEdit={canEdit} onSaved={onSaved} />
      </Section>
      {!s.database && (canEdit || !!s.spec.files?.length) && (
        <Section title="Config files" hint="written into the app before it starts">
          <FilesEditor s={s} canEdit={canEdit} onSaved={onSaved} />
        </Section>
      )}
      </Group>}
      <Group id="server" icon="server" title="Server" about="The machine it runs on."><Section hint={s.pinned_node && !s.spec.volumes?.length ? 'pinned: it stays on this one' : undefined}>
        <ServerSection s={s} nodes={nodes} canEdit={canScale} onChanged={onChanged} />
      </Section></Group>
      <Group id="deploying" icon="rocket" title="Deploying" about={site ? 'When a new version goes online.' : 'How a new version starts, and when it counts as healthy.'}>
      {(site ? !canEdit && !!s.spec.wait_for?.length : !canEdit || !!s.status?.container_id) && <Section title={site ? undefined : 'Container'}>
        <dl className="card overflow-hidden rounded-xl border border-line bg-canvas/40">
          {!canEdit && !once && !site && row('Health check', healthText(s))}
          {!canEdit && once && row('Runs', onceText(s))}
          {!canEdit && !once && !site && !s.database && row('Replacing', replaceText(s))}
          {!canEdit && s.spec.wait_for?.length ? row('Waits for', listed(s.spec.wait_for)) : null}
          {s.status?.container_id ? row('Container', mono(s.status.container_id.slice(0, 12))) : null}
          {!canScale && s.spec.memory_bytes ? row('Memory', `${Math.round(s.spec.memory_bytes / (1 << 20))} MiB`) : null}
          {!canScale && s.spec.cpu_millis ? row('CPU', `${s.spec.cpu_millis / 1000} cores`) : null}
        </dl>
      </Section>}
      {canEdit && (
        <>
          {!site && <Section title="How it runs">
            <OnceEditor key={JSON.stringify(s.spec.once)} s={s} onSaved={onSaved} />
          </Section>}
          <Section title="Wait for other apps">
            <WaitForEditor key={(s.spec.wait_for ?? []).join()} s={s} siblings={siblings} onSaved={s.review_changes ? onSaved : onScaled} />
          </Section>
          {!once && !site && (
            <Section title="Health check" hint="before a new version gets visitors, and while it runs">
              <HealthEditor key={JSON.stringify(s.spec.health)} s={s} onSaved={onSaved} />
            </Section>
          )}
          {!s.database && !once && !site && (
            <Section title="Replacing the old version" hint="when a new one is deployed">
              <StopFirstEditor key={String(!!s.spec.stop_first)} s={s} onSaved={s.review_changes ? onSaved : onScaled} />
            </Section>
          )}
          {!site && <Section title="Start command">
            <CommandEditor key={JSON.stringify([s.spec.command, s.spec.entrypoint, s.spec.user])} s={s} onSaved={onSaved} />
          </Section>}
          {!s.database && !site && (
            <Section title="Container settings" hint="few apps need these">
              <ContainerEditor key={JSON.stringify(s.spec.container)} s={s} onSaved={onSaved} />
            </Section>
          )}
        </>
      )}
      {!s.database && !once && !site && (
        <Section title="Pre-deploy command" hint="such as a database migration">
          <PreDeployEditor key={`${s.spec.pre_deploy?.command}:${s.spec.pre_deploy?.timeout_seconds}`} s={s} canEdit={canScale} onSaved={onSaved} />
        </Section>
      )}
      </Group>
      {canFollow(s) && (
        <Group id="requests" icon="search" title="Requests" about="See what a slow or failed request did in this app, and in those it asks."><Section>
          {canEdit ? <TraceEditor key={JSON.stringify(s.spec.trace)} s={s} onSaved={onSaved} />
            : <dl className="card overflow-hidden rounded-xl border border-line bg-canvas/40">{row('Followed', traceText(s))}</dl>}
        </Section></Group>
      )}
      <Group id="scaling" icon="chart" title={site ? 'Replicas' : 'Resources'} about={site ? 'How many copies of its files your servers keep.' : 'How much it may use, and how many copies run.'}>
      {canScale && !site && (
        <div id="memory-and-cpu" className="scroll-mt-14 @2xl:scroll-mt-6"><Section title="Memory and CPU">
          <LimitsEditor key={`${s.spec.memory_bytes}:${s.spec.cpu_millis}:${s.spec.memory_reserved_bytes}:${s.spec.cpu_reserved_millis}`} s={s} onSaved={onSaved} />
        </Section></div>
      )}
      {!once && (
        <div id="replicas" className="scroll-mt-14 @2xl:scroll-mt-6"><Section title={site ? undefined : 'Replicas'} hint={site ? undefined : "copies of this app that share its visitors"}>
          <ReplicasSection s={s} nodes={nodes} canEdit={canScale} onChanged={onChanged} />
        </Section></div>
      )}
      </Group>
      {onDelete && (
        <Group id="danger" icon="trash" title="Danger zone" about="Deleting stops it at once."><Section>
          <div className="flex items-center justify-between gap-4 rounded-xl border border-rose-500/25 px-4 py-3 text-sm">
            <div>
              <div className="font-medium">Delete {s.name}</div>
              <div className="text-xs text-zinc-500">Stops it and removes it from {s.environment}. {s.database ? 'Its data is kept.' : 'Volumes are kept.'}</div>
            </div>
            <Button variant="danger" size="sm" onClick={onDelete}><Icon name="trash" className="size-3.5" /> Delete service</Button>
          </div>
        </Section></Group>
      )}
      </div>
    </div>
  )
}
