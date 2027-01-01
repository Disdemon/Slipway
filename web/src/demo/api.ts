import {
  APIError, PRODUCTION, type AIPolicy, type api, type AITool, type Backup, type Brand, type Comparison, type CronJob, type CronRun, type DataCopy, type Device, type DNSStatus, type Engine, type Failover, type FailoverStatus, type HeldChanges, type HeldService, type HostDNS, type InboxItem, type Move, type Node, type PanelAddress, type Preview, type Project, type RecordQuery, type RepositoryLook,
  type SecretStore, type Service, type SharedVariables, type Stack, type StatusPage, type Template, type TimelineEvent, type TimelineQuery, type Upgrade, type WildcardCert, type MetricsRange,
} from '../api'
import { answer } from './ask'
import { change as changeData, databaseHealth, listTables, page, query } from './data'
import { alter, content, list as listFiles, put, save, treeOf } from './files'
import { counts, recent, search } from './logs'
import { arrive, changePlatform, copies as dataCopies, goBack, groups, moveOver, oldProject, olds, oldServer, platform, still } from './movein'
import { audit, auto, backups, channels, check, checks, crons, days, drains, hosts, incidents, members, next, patchRule, probes, registries, repositories, rulesOf, runKey, runs, setCrons, statusPages, systems, tokens, wrote } from './records'
import { accept, looking, scanOf, scanSettings, scanned, scansOf } from './scans'
import { envLinks, envMetrics, envTraffic, nodeMetrics, projectRequests, requestsNow, serviceMetrics, serviceTraffic, trafficPages, usage } from './series'
import { alerts, amount, cancelBuild, changed, decide, diagnose, diagnoses, differences, drop, environmentOf, find, happened, hold, inEnv, logOf, plans, projectOf, release, startBuild, startDeploy, timeline, writeFix } from './sim'
import { trace, traces } from './traces'
import { DAY, GiB, HOUR, MIN, MiB, ago, clone, dice, hex, iso, now } from './time'
import { PROD, YOU, actors, builds, copies, databaseSpec, deploys, engineSpecs, key, keyOf, loads, nodes, projects, services, type Load } from './world'

// The dashboard's calls, answered from the demo's made-up world. What is not
// here is left out of the demo, and says so.

type API = typeof api
export type Demo = { [K in keyof API]?: (...a: Parameters<API[K]>) => Awaited<ReturnType<API[K]>> | Promise<Awaited<ReturnType<API[K]>>> }

const brand: Brand = {}
const devices: Device[] = [
  { id: 'dev_phone', name: 'iPhone', wants: ['alerts', 'approvals', 'updates'], created_at: ago(41 * DAY), sent_at: ago(26 * MIN) },
  { id: 'dev_android', name: 'Chrome on Android', wants: ['alerts'], created_at: ago(90 * DAY), sent_at: ago(9 * DAY), gone: true },
]
const left: (Awaited<ReturnType<typeof api.leftDatabases>>[number] & { was: Service })[] = []
let teamHome: Awaited<ReturnType<typeof api.home>>['panels']
export const refuse = (what = 'This is left out of the demo. On your own server it works.') => { throw new APIError(what, 403) }
const recordOf = (s: Service) => ({ service_id: s.id, project: s.project, environment: s.environment, service: s.name })
function records<T extends ReturnType<typeof recordOf> & { created_at: string; status?: string }>(all: T[], q: RecordQuery, words: (x: T) => (string | undefined)[]) {
  const limit = q.limit ?? 50, find = q.q?.toLowerCase() ?? ''
  const list = all.filter((x) => (!q.project || x.project === q.project) && (!q.environment || (q.environment === 'other' ? x.environment !== PROD : x.environment === q.environment)) && (!q.status || x.status === q.status) &&
    (!q.before || x.created_at < q.before) && [x.service, x.project, x.environment, ...words(x)].some((w) => w?.toLowerCase().includes(find)))
    .sort((a, b) => b.created_at.localeCompare(a.created_at)).slice(0, limit)
  return { list, next: list.length === limit ? list[limit - 1].created_at : undefined }
}
// The demo's dashboard was given a domain some time ago.
const addresses: PanelAddress[] = [
  { url: 'https://203-0-113-10.sslip.io', domain: '203-0-113-10.sslip.io', installed: true, main: false },
  { url: 'https://dok.example.com', domain: 'dok.example.com', main: true, state: 'working', checked_at: ago(6 * MIN) },
]
const addressList = () => ({ addresses: clone(addresses), server: '203.0.113.10', node: 'fra-1' })
const mainAddress = (main: PanelAddress) => { for (const a of addresses) a.main = a === main }
const dns = (): DNSStatus => ({
  configured: true, updated_at: ago(100 * DAY), checked_at: ago(4 * MIN), zones: [{ id: 'zone', name: 'example.com', account: { id: 'acc', name: 'Acme' } }], tunnels: true,
  hosts: [...hosts(), ...addresses.filter((a) => !a.installed).map((a): HostDNS => ({ host: a.domain, project: '', environment: '', service: '', kind: 'dashboard', proxied: false, zone: 'example.com', state: 'managed', records: ['A 203.0.113.10'] }))],
})
const later = (ms: number, f: () => void) => window.setTimeout(() => { f(); changed() }, ms)
const range = { '1h': HOUR, '6h': 6 * HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY }

// shown is a service with what it does this moment.
function shown(s: Service): Service {
  const u = usage(s, Date.now())
  if (s.autoscale && s.autoscale_status) Object.assign(s.autoscale_status, { replicas: s.replicas, wanted: Math.max(s.autoscale.min, Math.min(s.autoscale.max, s.replicas)), measured_at: ago(20_000) })
  const d = s.database && backups(s).find((b) => b.kind === 'drill' && b.status !== 'queued' && b.status !== 'running')
  return { ...s, failover_status: copyStates(s), ...(scanSettings.enabled && { holes: scanOf(s)?.counts }), ...(d && { last_drill: { number: d.number, status: d.status, finished_at: d.finished_at, backup: d.restore_of ?? 0, verified: d.finished_at } }), review_changes: !!environmentOf(s.project, s.environment)?.review_changes, in_use: s.status?.state === 'asleep' ? undefined : { memory: Math.round(u.memory / Math.max(1, s.replicas)), cpu: u.cpu / Math.max(1, s.replicas) } }
}

// What the demo knows of looking after a database.
const newer: Partial<Record<Engine, string[]>> = { postgres: ['18'], mysql: ['9.5', '9.4'], mariadb: ['12.1'], redis: ['8.4', '8.2'] }
const logins = new Map<string, string[]>()
const loginsOf = (s: Service) => logins.get(key(s)) ?? (s.name === 'shop-db' && s.environment === PROD ? ['metabase_readonly'] : [])
const direct = (db: string) => `\${{${db}.DATABASE_URL}}`, pooled = (db: string) => `\${{${db}-pool.POOL_URL}}`
const usesOf = (s: Service, db: string) => Object.values(s.spec.env ?? {}).some((v) => v.includes(`\${{${db}.`) || v.includes(pooled(db)))
const turn = (s: Service, from: string, to: string) => hold(s, (w) => { w.spec.env = Object.fromEntries(Object.entries(w.spec.env ?? {}).map(([k, v]) => [k, v.replaceAll(from, to)])) })
function setVersion(s: Service, version: string) {
  s.database = { ...s.database!, version }
  startDeploy(s, { spec: { ...s.spec, image: engineSpecs[s.database.engine].image + version }, changes: [`moved to version ${version}`] })
}

// copyStates is how a database's second copy does.
function copyStates(s: Service): FailoverStatus | undefined {
  const f = s.failover
  if (!f || f.stage === 'off') return undefined
  const second = f.stage === 'on' ? 'in_step' : f.stage === 'copying' ? 'copying' : 'waiting'
  const gone = (id?: string) => (!id ? 'lost' : nodes.some((n) => n.id === id && !n.connected) ? 'away' : undefined)
  return {
    protected: f.stage === 'on' && !f.copies.some((c) => gone(c.node_id)), waiting: f.stage === 'preparing' ? `server ${f.keepers[2].node_id} is getting ready` : undefined,
    copies: f.copies.map((c) => ({ node_id: c.node_id, state: gone(c.node_id) ?? (c.node_id === s.node_id ? (f.stage === 'switching' ? 'starting' : 'main') : second) })),
    keepers: f.keepers.map((k) => ({ node_id: k.node_id, state: gone(k.node_id) ?? (f.stage === 'preparing' && k.n === 3 ? 'starting' : 'ready') })),
  }
}

const scanView = (s: Service, deploy = 0) => ({ ...scanSettings, scanning: looking.has(s.id), scan: scanOf(s, deploy) })
const load = (n: Node, r: MetricsRange) => {
  const c = n.capacity!
  return nodeMetrics(n.id, r, { cpus: c.cpus, memory: c.memory_total, used: c.memory_used, disk: c.disk_total, diskUsed: c.disk_used })
}
function server(n: Node): Node {
  const own = services.filter((s) => s.node_id === n.id || s.replica_status?.some((r) => r.node_id === n.id))
  const sum = (f: (s: Service) => number | undefined) => own.reduce((a, s) => a + (f(s) ?? 0), 0)
  const at = load(n, '1h').points.at(-1)!
  return { ...n, last_seen: now(), system: systems.get(n.id), capacity: { ...n.capacity!, cpu_percent: at.cpu, memory_used: at.memory_used, services: own.length, unlimited: own.filter((s) => !s.spec.memory_bytes).length, memory_limits: sum((s) => s.spec.memory_bytes), memory_reserved: sum((s) => s.spec.memory_reserved_bytes), cpu_reserved_millis: sum((s) => s.spec.cpu_reserved_millis) } }
}
const nodeOf = (id: string) => nodes.find((n) => n.id === id) ?? refuse('there is no such server')
const emptiest = () => (services.filter((s) => s.node_id === 'fra-1').length > services.filter((s) => s.node_id === 'fra-2').length ? 'fra-2' : 'fra-1')

/* New services */

const loadFor = (s: Service): Load => (s.database ? { cpu: 2, memory: 70 * MiB, requests: 0, ms: 0 } : { cpu: 4, memory: 110 * MiB, requests: s.domains.length ? 24 : 0, ms: 32 })
function add(s: Partial<Service> & Pick<Service, 'project' | 'name' | 'spec'>, o: { env?: string; deploy?: boolean; actor?: string; built?: boolean } = {}): Service {
  const env = o.env || PROD
  if (services.some((x) => x.project === s.project && x.environment === env && x.name === s.name)) throw new APIError(`there is already a service ${s.name} here`, 409)
  const full: Service = { id: `svc_${hex(12, s.project, env, s.name, Date.now())}`, environment: env, domains: [], deploy: { number: 0, status: 'pending' }, build: { number: 0 }, node_id: emptiest(), replicas: 1, created_at: now(), updated_at: now(), ...s }
  services.push(full)
  deploys.set(key(full), [])
  loads.set(key(full), loadFor(full))
  for (const d of full.domains) if (env === PROD) checks.push(Object.assign(auto(full, d.host), { status_since: now(), created_at: now() }))
  if (full.git && !o.built) startBuild(full, { title: 'First deploy from the demo', trigger: 'manual' })
  else startDeploy(full, { changes: ['created'] })
  return full
}

function remove(s: Service) {
  services.splice(services.indexOf(s), 1)
  for (let i = checks.length - 1; i >= 0; i--) if (checks[i].service === s.name && checks[i].project === s.project && checks[i].environment === s.environment) checks.splice(i, 1)
  for (const a of alerts) if (a.firing && a.service === s.name && a.project === s.project) Object.assign(a, { firing: false, resolved_at: now() })
  happened({ kind: 'change', project: s.project, environment: s.environment, service: s.name, title: 'Deleted' })
}

/* Apps from the marketplace, which are files of this site */

const market = `${import.meta.env.BASE_URL}market/`
const file = async <T,>(name: string): Promise<T> => {
  const res = await fetch(market + name)
  if (!res.ok) throw new APIError('there is no such app', 404)
  return res.json() as Promise<T>
}
const template = (name: string, catalogue?: string) => file<Template>(`apps/${catalogue ? `${catalogue}/` : ''}${encodeURIComponent(name)}.json`)
const tagOf = (image: string) => image.split(':').pop() ?? ''

const stacks: Stack[] = [['blog', 'ghost', 'Ghost', 140], ['statistics', 'umami', 'Umami', 61]].map(([project, name, title, age]) => ({
  id: `stk_${name}`, project: project as string, environment: PROD, name: name as string, kind: 'dokforge', content: '', services: [name as string, `${name}-db`], warnings: [], removed: [], template: { name: name as string, title: title as string }, update: name === 'ghost', created_at: ago((age as number) * DAY), applied_at: ago((age as number) * DAY),
}))
const stackOf = (project: string, env: string, name: string) => stacks.find((x) => x.project === project && x.environment === (env || PROD) && x.name === name) ?? refuse('there is no such app here')

async function deployTemplate(project: string, env: string, name: string, body: { stack?: string; inputs: Record<string, string> }, catalogue?: string) {
  const t = await template(name, catalogue)
  projectOf(project)
  const fill = (text: string) => text.replace(/\{\{\s*(\w+)\s*\}\}/g, (_, k: string) => body.inputs[k] ?? '')
  const parts = t.parts ?? []
  const taken = parts.find((p) => services.some((s) => s.project === project && s.environment === (env || PROD) && s.name === p.name))
  if (taken) throw new APIError(`there is already a service ${taken.name} in this environment`, 409)
  const stack = body.stack || t.name
  const domain = Object.entries(body.inputs).find(([k]) => t.inputs.find((i) => i.key === k)?.kind === 'domain')?.[1]
  let placed = false
  for (const p of [...parts].sort((a, b) => Number(!!b.engine) - Number(!!a.engine))) {
    const made = t.made?.[p.name] ?? []
    if (p.engine) {
      const database = { engine: p.engine, version: p.version, backup: 'daily' as const }
      const d = databaseSpec(p.name, database)
      add({ project, name: p.name, spec: d.spec, secret_keys: d.secrets, database, stack }, { env })
      continue
    }
    const web: boolean = !!p.port && !placed && !!domain
    placed ||= web
    add({
      project, name: p.name, stack, secret_keys: [...made], domains: web ? [{ host: domain!, port: p.port }] : [],
      spec: { name: p.name, image: p.image ?? `demo/${p.name}`, volumes: p.volumes?.map((path, i) => ({ name: `${p.name}-${i + 1}`, path })), once: p.once ? {} : undefined, env: Object.fromEntries((p.uses ?? []).map((u) => {
        const e = parts.find((x) => x.name === u)?.engine
        return [`${u.toUpperCase().replace(/\W/g, '_')}_URL`, `\${{${u}.${e ? (e === 'redis' ? 'REDIS_URL' : 'DATABASE_URL') : 'DOKFORGE_PRIVATE_HOST'}}}`]
      })) },
    }, { env })
  }
  const st: Stack = { id: `stk_${hex(8, project, stack, Date.now())}`, project, environment: env || PROD, name: stack, kind: 'dokforge', content: fill(t.file), services: parts.map((p) => p.name), warnings: [], removed: [], template: { name: t.name, title: t.title, catalogue }, created_at: now(), applied_at: now() }
  stacks.push(st)
  wrote('template.deploy', project, env || PROD, t.name)
  return { stack: st, notes: fill(t.notes), credentials: [] }
}

/* Shared variables and changes that wait */

// patched is variables with some of them changed; null removes one.
const patched = (env: Record<string, string> = {}, change: Record<string, string | null> = {}) =>
  Object.fromEntries(Object.entries({ ...env, ...change }).filter((x): x is [string, string] => x[1] !== null))
const shared = new Map<string, { env: Record<string, string>; secret_keys: string[]; store?: SecretStore }>([
  ['storefront/production', { env: { SHOP_NAME: 'Acme Shop', SUPPORT_MAIL: 'help@example.com' }, secret_keys: ['ANALYTICS_TOKEN', 'JWT_SECRET', 'PAYMENT_KEY', 'SMTP_PASSWORD'], store: {
    kind: 'infisical', address: 'https://app.infisical.com', project_id: '5f1c9a52-7d0e-4c1b-9a63-0c3f7f2f8e11', environment: 'prod', path: '/shop', client_id: 'b8f7a1d4-2c6e-4f0a-8d55-91f0e6f3a7c2',
    names: ['ANALYTICS_TOKEN', 'JWT_SECRET', 'PAYMENT_KEY', 'SMTP_PASSWORD'], changed_at: ago(9 * DAY), synced_at: ago(2 * MIN), tried_at: ago(2 * MIN) } }],
  ['storefront/staging', { env: { SHOP_NAME: 'Acme Shop (staging)', SUPPORT_MAIL: 'dev@example.com' }, secret_keys: [] }],
])
function sharedOf(project: string, env: string) {
  const k = `${project}/${env || PROD}`
  const v = shared.get(k) ?? { env: {}, secret_keys: [] }
  shared.set(k, v)
  return v
}
function sharedView(project: string, env: string): SharedVariables {
  const v = sharedOf(project, env)
  const used_by: Record<string, string[]> = {}
  for (const s of inEnv(project, env)) for (const x of Object.values(s.spec.env ?? {})) for (const m of x.matchAll(/\$\{\{\s*shared\.(\w+)\s*\}\}/g)) if (!used_by[m[1]]?.includes(s.name)) (used_by[m[1]] ??= []).push(s.name)
  for (const s of inEnv(project, env)) for (const k of v.store?.names ?? []) if (s.secret_keys?.includes(k)) (used_by[k] ??= []).push(s.name)
  return { ...v, used_by }
}

function changes(project: string, env: string, tried = false): HeldChanges {
  const list = inEnv(project, env).filter((s) => s.held)
  const held: HeldService[] = list.map((s) => ({ name: s.name, changes: s.held!.changes }))
  const text = JSON.stringify(held)
  return {
    count: held.reduce((n, s) => n + s.changes.length, 0), revision: hex(16, text.length, text), services: held,
    ...(tried && { effects: list.map((s) => { const b = !!s.git && s.held!.changes.some((c) => c.note); return { name: s.name, builds: b, deploys: !b } }) }),
  }
}

function compare(project: string, from: string, to: string): Comparison {
  const there = inEnv(project, to)
  let same = 0
  const out: Comparison['services'] = []
  for (const a of inEnv(project, from)) {
    const b = there.find((s) => s.name === a.name)
    if (!b) { out.push({ name: a.name, status: 'new', changes: [], secrets: a.database ? [] : (a.secret_keys ?? []).slice() }); continue }
    const theirs = { spec: { ...b.spec, volumes: undefined }, build_vars: b.build_vars }, ours = { spec: { ...a.spec, volumes: undefined }, build_vars: a.build_vars }
    const list = differences(theirs, ours, [], !!a.git)
    if (list.length) out.push({ name: a.name, status: 'changed', changes: list, secrets: (a.secret_keys ?? []).filter((k) => !b.secret_keys?.includes(k)) })
    else same++
  }
  for (const b of there) if (!inEnv(project, from).some((s) => s.name === b.name)) out.push({ name: b.name, status: 'extra', changes: [] })
  const text = JSON.stringify(out)
  return { from, to, same, services: out, revision: hex(16, text.length, text) }
}

/* The inbox */

const read = new Set<string>()
function inbox(): InboxItem[] {
  const items: InboxItem[] = [
    ...alerts.filter((a) => Date.parse(a.started_at) > Date.now() - 30 * DAY).map((a): InboxItem => ({ id: `alert:${a.id}`, kind: 'alert', at: a.started_at, ended_at: a.resolved_at, open: a.firing, message: a.message, project: a.project, environment: a.environment, service: a.service, rule: a.rule, subject: a.subject, read: false })),
    ...plans.filter((p) => p.status !== 'expired' && p.status !== 'no_action' && p.status !== 'writing').map((p): InboxItem => ({ id: `plan:${p.id}`, kind: 'approval', at: p.created_at, open: p.status === 'proposed', plan_status: p.status, message: p.summary, subject: `${p.project}/${p.environment === PRODUCTION ? '' : `${p.environment}/`}${p.service}`, project: p.project, environment: p.environment, service: p.service, auto: p.auto, read: false })),
  ]
  const old = Date.now() - 2 * HOUR
  return items.map((i) => ({ ...i, read: read.has(i.id) || (!i.open && Date.parse(i.at) < old) })).sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
}

/* The AI's tools and policies */

const tools: AITool[] = [
  { name: 'restart_service', title: 'Restart a service', description: 'Fresh containers from the same version.' }, { name: 'rollback_service', title: 'Roll back a service', description: 'Back to an earlier deploy that succeeded.' },
  { name: 'scale_service', title: 'Scale a service', description: 'More or fewer copies.' }, { name: 'set_env_var', title: 'Set a variable', description: 'A plain variable, never a secret.' }, { name: 'unset_env_var', title: 'Remove a variable', description: 'A plain variable, never a secret.' },
  { name: 'deploy_image', title: 'Deploy an image', description: 'Another version of an image, for the search box and agents over MCP.' },
  { name: 'change_settings', title: 'Change settings', description: 'Limits, the command and the health check, from the search box.' },
]
const policies: AIPolicy[] = [{ id: 1, mode: 'auto', project: 'storefront', environment: 'staging', time_zone: 'UTC', created_by: YOU, created_at: ago(90 * DAY) }]
const certificates: WildcardCert[] = [{ name: '*.preview.example.com', auto: true, status: 'issued', issued_at: ago(31 * DAY), not_after: iso(Date.now() + 59 * DAY) }]

const event = (want: Parameters<typeof timeline>[0], q: TimelineQuery = {}): { events: TimelineEvent[]; next?: string } => {
  const since = q.range ? Date.now() - range[q.range] : q.since ? Date.parse(q.since) : 0
  const all = timeline(want).filter((e) => Date.parse(e.at) >= since && (!q.before || Date.parse(e.at) < Date.parse(q.before)))
  const limit = q.limit ?? 50
  return { events: all.slice(0, limit), next: all.length > limit ? all[limit - 1].at : undefined }
}

const newBackup = (s: Service, b: Partial<Backup>, ms: number, then: (b: Backup) => void = () => {}) => {
  const list = backups(s)
  const n: Backup = { number: (list[0]?.number ?? 0) + 1, kind: 'backup', trigger: 'manual', status: 'queued', engine: s.database?.engine ?? 'volumes', key: '', created_at: now(), ...b }
  list.unshift(n)
  later(700, () => { n.status = 'running' })
  later(ms, () => { Object.assign(n, { status: 'succeeded', finished_at: now() }); then(n) })
  return n
}

const repos = ['storefront', 'shop-api', 'shop-worker', 'returns', 'gift-cards', 'landing-page'].map((name, i) => ({ full_name: `acme/${name}`, url: `https://github.com/acme/${name}`, default_branch: 'main', private: i !== 5, pushed_at: ago((i * i * 9 + 3) * HOUR) }))
const commonPorts: Record<string, number> = { nginx: 80, caddy: 80, httpd: 80, ghost: 2368, wordpress: 80, 'n8nio/n8n': 5678, 'traefik/whoami': 80 }

export const demo: Demo = {
  /* Signing in: always as the owner */
  session: () => ({ user: { ...members[0], last_seen_at: now() }, setup_needed: false, brand }),
  logout: () => {},
  setBrand: (b) => Object.assign(brand, { name: b.name || undefined, look: b.look || undefined, accent: b.accent || undefined }),
  setBrandLogo: (file) => Object.assign(brand, { logo: URL.createObjectURL(file) }),
  removeBrandLogo: () => Object.assign(brand, { logo: undefined }),
  // The browser keeps them, as it would for an account.
  prefs: () => ({}),
  home: () => ({ panels: teamHome }),
  setTeamHome: (panels) => { teamHome = panels; return { panels } },
  changePrefs: (change) => change,
  members: () => members,
  addMember: (m) => { const u = { ...members[2], ...m, id: `usr_${hex(8, m.email)}`, created_at: now(), last_seen_at: null, must_change_password: true, totp: false }; members.push(u); return u },
  updateMember: (id, m) => Object.assign(members.find((x) => x.id === id)!, m),
  removeMember: (id) => { members.splice(members.findIndex((x) => x.id === id), 1) },
  resetMemberTOTP: (id) => { members.find((x) => x.id === id)!.totp = false },
  team: () => team,
  setTeam: (t) => Object.assign(team, t, { updated_at: now() }),
  sso: () => ({ providers: [], callback_base: 'https://dok.example.com', require_sso: false }),
  devices: () => devices,
  deviceKey: () => refuse('The demo sends no notifications. On your own server, this device gets them from here on.'),
  removeDevice: (id) => { devices.splice(devices.findIndex((d) => d.id === id), 1) },
  passkeys: () => ({ passkeys: [{ id: 'pk_1', name: 'MacBook', created_at: ago(70 * DAY), last_used_at: ago(3 * HOUR) }], available: true, dashboard_url: 'https://dok.example.com' }),
  totpStatus: () => ({ enabled: true, recovery_codes: 8 }),
  tokens: () => tokens,
  createToken: (name, scope = {}) => {
    const t = { id: `tok_${hex(6, name, Date.now())}`, name, prefix: 'dok_demo', created_at: now(), read_only: scope.read_only, projects: scope.projects, expires_at: scope.expires_in_days ? iso(Date.now() + scope.expires_in_days * DAY) : undefined }
    tokens.unshift(t)
    return { ...t, token: 'dok_demo_this_one_opens_nothing' }
  },
  checkConnect: () => ({ tool: { name: 'Claude Code', site: 'claude.ai' } }),
  answerConnect: () => ({ redirect: '#' }),
  revokeToken: (id) => { tokens.splice(tokens.findIndex((t) => t.id === id), 1) },

  /* Servers */
  nodes: () => nodes.map(server),
  nodeRemoval: (id) => ({
    destroys: !!nodes.find((n) => n.id === id)?.cloud,
    files: services.filter((s) => s.node_id === id && (s.database || s.spec.volumes?.length)).map((s) => ({
      label: s.environment === PROD ? `${s.project}/${s.name}` : `${s.project}/${s.environment}/${s.name}`,
      project: s.project, environment: s.environment, service: s.name, database: !!s.database, backed_up_at: s.database ? ago(7 * HOUR) : undefined,
    })),
  }),
  nodeSystem: (id) => systems.get(id)!,
  checkUpdates: (id) => Object.assign(systems.get(id)!, { checked_at: now() }),
  installUpdates: (id, what) => {
    const y = systems.get(id)!
    const gone = y.packages.filter((p) => !what.security_only || p.security)
    Object.assign(y, { installing: true, install: { started_at: now(), count: gone.length, security_only: !!what.security_only, docker: !!what.docker } })
    later(5000, () => {
      y.packages = y.packages.filter((p) => !gone.includes(p))
      Object.assign(y, { installing: false, updates: y.packages.length, security: y.packages.filter((p) => p.security).length, install: { ...y.install!, finished_at: now(), output: gone.map((p) => `Setting up ${p.name} (${p.to}) ...`).join('\n') } })
    })
    return y
  },
  restartNode: () => refuse('The demo leaves its servers running.'),
  pruneNode: (id) => { const c = { at: now(), bytes_freed: Math.round(0.6 * GiB), images_removed: 4, trigger: 'request' as const }; const n = nodeOf(id); n.last_cleanup = c; n.capacity!.disk_used -= c.bytes_freed; wrote('node.prune', undefined, undefined, id); return c },
  setBuilder: (id, l) => Object.assign(nodeOf(id), { builder: { cpu_millis: l.cpu_millis || 2000, memory_bytes: l.memory_bytes || 4 * GiB } }),
  unsetBuilder: (id) => { const n = nodeOf(id); delete n.builder; return n },
  createJoinToken: () => refuse('The demo cannot take in a server. On your own DokForge this gives you one command to run on it.'),
  nodeMetrics: (id, r) => load(nodeOf(id), r),
  nodeTimeline: (id, r) => event((x) => x.node === id, { range: r, limit: 200 }).events,
  cloud: () => ({ providers: [{ id: 'hetzner', title: 'Hetzner Cloud', configured: false }, { id: 'digitalocean', title: 'DigitalOcean', configured: false }], servers: [] }),
  dns,
  checkDNS: dns,
  addresses: () => addressList(),
  addAddress: (domain) => {
    if (!/^([a-z0-9-]+\.)+[a-z]{2,}$/.test(domain)) throw new APIError(`${domain} is not a domain`, 400)
    if (addresses.some((a) => a.domain === domain)) throw new APIError(`the dashboard already has ${domain}`, 409)
    const zone = domain.endsWith('.example.com')
    const a: PanelAddress = { url: `https://${domain}`, domain, main: false, state: 'waiting', checked_at: now(), message: 'The name has no address yet.', ...(zone && { dns: { host: domain, project: '', environment: '', service: '', kind: 'dashboard', proxied: false, zone: 'example.com', state: 'managed', records: ['A 203.0.113.10'] } }) }
    addresses.push(a)
    wrote('address.add', undefined, undefined, domain)
    if (zone) later(7000, () => { if (addresses.includes(a)) { Object.assign(a, { state: 'working', message: undefined, checked_at: now() }); mainAddress(a) } })
    return addressList()
  },
  removeAddress: (domain) => {
    const gone = addresses.findIndex((a) => a.domain === domain && !a.installed)
    if (gone >= 0 && addresses.splice(gone, 1)[0].main) mainAddress(addresses[0])
    return addressList()
  },
  setMainAddress: (domain) => { mainAddress(addresses.find((a) => a.domain === domain)!); return addressList() },
  projectDNS: (project) => ({ configured: true, updated_at: ago(100 * DAY), checked_at: ago(4 * MIN), zones: [{ id: 'zone', name: 'example.com', account: { id: 'acc', name: 'Acme' } }], hosts: hosts(project) }),
  setDomainCloudflare: (project, host, c) => { for (const s of services) if (s.project === project) for (const d of s.domains) if (d.host === host) Object.assign(d, c) },
  clearCache: () => {},
  certificates: () => certificates,

  /* Projects */
  projects: () => projects,
  createProject: (name) => {
    if (projects.some((p) => p.name === name)) throw new APIError(`there is already a project ${name}`, 409)
    const p: Project = { id: `prj_${hex(6, name)}`, name, created_at: now(), environments: [{ name: PROD, created_at: now(), review_changes: true }] }
    projects.push(p)
    wrote('project.create', name)
    return p
  },
  deleteProject: (name) => {
    const previews = projectOf(name).environments.filter((e) => e.preview).length
    if (previews) throw new APIError(`project ${name} still has ${previews === 1 ? 'a preview' : `${previews} previews`}; turn off its previews first`, 409)
    for (const s of services.filter((s) => s.project === name)) remove(s)
    projects.splice(projects.indexOf(projectOf(name)), 1)
  },
  createEnvironment: (project, name, from) => {
    const p = projectOf(project)
    if (p.environments.some((e) => e.name === name)) throw new APIError(`there is already an environment ${name}`, 409)
    const environment = { name, created_at: now(), review_changes: true }
    p.environments.splice(p.environments.findIndex((e) => e.preview) >>> 0, 0, environment)
    const made = from ? inEnv(project, from).map((s) => add({ project, name: s.name, spec: clone(s.spec), secret_keys: s.secret_keys, git: s.git, database: s.database && { engine: s.database.engine, version: s.database.version }, build: { number: 0 } }, { env: name })) : []
    if (from) shared.set(`${project}/${name}`, { env: clone(sharedOf(project, from).env), secret_keys: [] })
    return { environment, services: made, building: made.filter((s) => s.git).map((s) => s.name), notes: from ? ['Domains stay with the environment they are in, and databases start empty.'] : [] }
  },
  deleteEnvironment: (project, name) => { for (const s of inEnv(project, name)) remove(s); const p = projectOf(project); p.environments = p.environments.filter((e) => e.name !== name) },
  setReviewChanges: (project, env, on) => { const e = environmentOf(project, env); if (e) e.review_changes = on },
  setPreviews: (project, p) => Object.assign(projectOf(project), { previews: p }),
  changePreviews: (project, p) => { const to = projectOf(project); Object.assign(to.previews!, p); return to },
  branches: (project, env, name) => {
    const git = find(project, env, name).git!, own = git.branch || 'main'
    return { branches: [...new Set([own, 'develop', 'dark-checkout', 'fix/address-form', 'gift-cards', 'renovate/postgres-18', 'spring-sale', 'try-new-search'])].sort(), default: 'main' }
  },
  createPreview: (project, of) => {
    const p = projectOf(project), base = p.previews!.base || PROD, svc = find(project, base, of.service!)
    const kind = of.branch ? 'branch' as const : 'image' as const
    const same = p.environments.find((e) => e.preview?.kind === kind && (kind === 'branch' ? e.preview.branch === of.branch : e.preview.image === of.image && e.preview.service === of.service))
    const expires_at = iso(Date.now() + p.previews!.ttl_seconds * 1000)
    if (same) {
      Object.assign(same.preview!, { expires_at, updated_at: now() })
      return { preview: same.preview!, created: false, building: [], notes: [] }
    }
    if (p.environments.filter((e) => e.preview).length >= p.previews!.max) throw new APIError(`there are already ${p.previews!.max} previews of ${project}, its limit`, 400)
    const name = (of.branch ? of.branch.split('/').pop()! : `${of.service}-${of.image!.split(':').pop()}`).toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '').slice(0, 20).replace(/-$/, '')
    if (p.environments.some((e) => e.name === name)) throw new APIError(`there is already an environment ${name}`, 409)
    const preview: Preview = { kind, project, environment: name, created_at: now(), updated_at: now(), expires_at, ...(of.branch ? { branch: of.branch, repository: svc.git!.repository, commit: hex(40, of.branch), title: 'A banner for the spring sale' } : { service: of.service, image: of.image }) }
    p.environments.push({ name, created_at: now(), review_changes: true, preview })
    // As on a server, only what comes from the branch's repository is built.
    const builds = (s: Service) => !!of.branch && !!s.git && s.git.repository === svc.git?.repository
    const made = inEnv(project, base).map((s) => add({ project, name: s.name, spec: { ...clone(s.spec), ...(s.name === of.service && of.image ? { image: of.image } : {}) }, secret_keys: [],
      domains: s.domains.slice(0, 1).map((d) => ({ host: `${s.name}-${project}-${name}.${p.previews!.domain}`, port: d.port })),
      git: s.name === of.service && of.image ? undefined : builds(s) ? { ...s.git!, branch: of.branch } : s.git, database: s.database && { engine: s.database.engine, version: s.database.version }, build: { number: 0 } }, { env: name, built: !builds(s) }))
    const kept = inEnv(project, base).filter((s) => s.secret_keys?.length && !s.database).map((s) => `${s.name}'s secrets (${s.secret_keys!.join(', ')}) are not copied`)
    wrote('preview.create', project, name)
    return { preview, created: true, building: made.filter(builds).map((s) => s.name), notes: kept }
  },
  disablePreviews: (project) => { const p = projectOf(project); delete p.previews; return p },
  removePreview: (project, env) => { for (const s of inEnv(project, env)) remove(s); const p = projectOf(project); p.environments = p.environments.filter((e) => e.name !== env) },
  shared: sharedView,
  setSecretStore: (project, env, s) => {
    const v = sharedOf(project, env)
    if (!s.client_secret && !v.store) throw new APIError("give the machine identity's client secret", 400)
    const names = v.store?.names ?? ['DATABASE_ENCRYPTION_KEY', 'PAYMENT_KEY', 'SMTP_PASSWORD']
    v.store = { kind: 'infisical', address: s.address ?? '', project_id: s.project_id ?? '', environment: s.environment ?? '', path: s.path || '/', client_id: s.client_id ?? '', names, changed_at: now(), synced_at: now(), tried_at: now() }
    v.secret_keys = [...new Set([...v.secret_keys, ...names])].sort()
    wrote('secret_store.set', project, env || PROD)
    return sharedView(project, env)
  },
  syncSecretStore: (project, env) => { const { store } = sharedOf(project, env); if (store) store.synced_at = store.tried_at = now(); return sharedView(project, env) },
  removeSecretStore: (project, env) => { delete sharedOf(project, env).store; wrote('secret_store.remove', project, env || PROD); return sharedView(project, env) },
  setShared: (project, env, c) => {
    const v = sharedOf(project, env)
    v.env = patched(v.env, c.change_env)
    for (const [k, x] of Object.entries(c.secrets ?? {})) v.secret_keys = [...v.secret_keys.filter((y) => y !== k), ...(x === null ? [] : [k])].sort()
    const view = sharedView(project, env)
    for (const name of new Set(Object.values(view.used_by ?? {}).flat())) startDeploy(find(project, env, name), { changes: ['shared variables changed'] })
    return view
  },
  changes,
  deployChanges: (project, env, _, message) => { const c = changes(project, env, true); for (const s of inEnv(project, env)) release(s, message || undefined); wrote('changes.deploy', project, env || PROD); return c },
  discardChanges: (project, env, what) => { for (const s of inEnv(project, env)) if (!what.service || what.service === s.name) drop(s, what.change); return changes(project, env) },
  compare,
  copyChanges: (project, to, req) => {
    const made: string[] = []
    for (const name of req.new) { const s = find(project, req.from, name); add({ project, name, spec: clone(s.spec), secret_keys: s.secret_keys, git: s.git, database: s.database }, { env: to }); made.push(name) }
    for (const c of req.changes) {
      if (!c.service) continue
      const a = find(project, req.from, c.service)
      const [kind, name] = [c.change.slice(0, c.change.indexOf(':')), c.change.slice(c.change.indexOf(':') + 1)]
      hold(find(project, to, c.service), (w) => {
        const [into, from]: [Record<string, unknown>, Record<string, unknown>] = kind === 'variable' ? [(w.spec.env ??= {}), a.spec.env ?? {}] : [w.spec as Record<string, unknown>, a.spec as Record<string, unknown>]
        if (from[name] === undefined) delete into[name]
        else into[name] = clone(from[name])
      })
    }
    for (const x of req.secrets) if (x.service) hold(find(project, to, x.service), (w) => { w.secret_keys = [...new Set([...w.secret_keys, x.name])].sort(); w.touched.push(x.name) })
    return { count: req.changes.length + made.length, new: made, waiting: changes(project, to).count > 0 }
  },
  exportManifest: (project, env) => `# ${project}, ${env || PROD}\n\n` + inEnv(project, env).map((s) => s.database
    ? `[databases.${s.name}]\nengine = "${s.database.engine}"\nversion = "${s.database.version ?? engineSpecs[s.database.engine].version}"\n${s.database.backup ? `backup = "${s.database.backup}"\n` : ''}`
    : `[services.${s.name}]\n${s.git ? `build = { repository = "${s.git.repository}", branch = "${s.git.branch}" }\n` : `image = "${s.spec.image}"\n`}${s.domains.length ? `domains = [${s.domains.map((d) => `"${d.host}${d.port ? `:${d.port}` : ''}"`).join(', ')}]\n` : ''}${s.replicas > 1 ? `replicas = ${s.replicas}\n` : ''}${s.spec.memory_bytes ? `memory = "${amount(s.spec.memory_bytes)}"\n` : ''}\n[services.${s.name}.env]\n${Object.entries(s.spec.env ?? {}).map(([k, v]) => `${k} = ${JSON.stringify(v)}\n`).join('')}`).join('\n'),

  /* Services */
  services: () => services.map(shown),
  service: (p, e, n) => shown(find(p, e, n)),
  deploys: (p, e, n) => deploys.get(key(find(p, e, n))) ?? [],
  builds: (p, e, n) => (builds.get(key(find(p, e, n))) ?? []).map((b) => ({ ...b, log: undefined })),
  build: (p, e, n, number) => { const b = builds.get(key(find(p, e, n)))?.find((b) => b.number === number); return b ? logOf(b) : refuse('there is no such build') },
  deployOutput: (p, e, n, deploy) => ({ deploy, message: deploys.get(key(find(p, e, n)))?.find((d) => d.number === deploy)?.message, output: [
    'shop-api 4.12.0 starting', 'connected to shop-db (postgres 17)', 'listening on :8080', 'GET /healthz 500 3ms',
    'Error: column "loyalty_points" of relation "customers" does not exist', '    at Parser.parseErrorMessage (/app/node_modules/pg-protocol/dist/parser.js:285:98)', '    at async healthz (/app/src/health.js:14:5)', 'GET /healthz 500 2ms',
  ].join('\n') + '\n' }),
  setSource: (p, e, n, source) => { const s = find(p, e, n); s.git = { ...s.git, ...source, git_token: undefined, branch: source.branch || 'main' } as NonNullable<Service['git']>; startBuild(s, { trigger: 'change' }); return s },
  preDeployLog: (p, e, n, deploy) => { const s = find(p, e, n); return { deploy, command: s.spec.pre_deploy?.command, ...(s.spec.pre_deploy && { status: 'succeeded' as const, output: 'Everything is up to date.\n' }) } },
  redeploy: (p, e, n) => { const s = find(p, e, n); startDeploy(s, { message: 'redeploy' }); return s },
  rollback: (p, e, n, to) => {
    const s = find(p, e, n)
    const d = deploys.get(key(s))?.find((d) => d.number === to)
    if (!d) return refuse('there is no such deploy')
    startDeploy(s, { spec: d.spec, rollback_of: to })
    return s
  },
  startBuild: (p, e, n) => startBuild(find(p, e, n)),
  cancelBuild: (p, e, n, number) => cancelBuild(find(p, e, n), number),
  putService: (project, e, name, b) => {
    const old = services.find((s) => s.project === project && s.environment === (e || PROD) && s.name === name)
    const { new: fresh, domains, git, pinned_node, database, build_vars, secrets, ...spec } = b
    if (old) {
      if (fresh) throw new APIError(`${project}/${e || PROD} has a service named ${name} already: pick another name`, 409)
      hold(old, (w) => Object.assign(w.spec, spec))
      // As dokd does: what is left out here is taken away.
      old.domains = (domains ?? []).map((d) => ({ ...d, rules: d.rules ?? old.domains.find((x) => x.host === d.host)?.rules }))
      old.pinned_node = pinned_node
      if (git) old.git = git
      if (database) old.database = database
      return old
    }
    projectOf(project)
    const base = database ? databaseSpec(name, database) : { spec: { name, image: '' }, secrets: [] }
    return add({
      project, name, database, git, build_vars, pinned_node, domains: domains ?? [], ...(pinned_node && { node_id: pinned_node }),
      spec: { ...base.spec, ...spec, name, image: spec.image || base.spec.image, env: { ...base.spec.env, ...spec.env } }, secret_keys: [...base.secrets, ...Object.keys(secrets ?? {})].sort(),
    }, { env: e })
  },
  deleteService: (p, e, n) => {
    const s = find(p, e, n)
    remove(s)
    if (s.database) left.unshift({ id: `left_${hex(12, s.id)}`, name: n, database: s.database, node_id: s.node_id, deleted_at: now(), was: s })
  },
  leftDatabases: (p, e) => left.filter((d) => d.was.project === p && d.was.environment === (e || PROD)).map(({ was: _, ...d }) => d),
  useLeftDatabase: (project, e, id, name) => {
    const { was: s } = left.splice(left.findIndex((d) => d.id === id), 1)[0]
    return add({ project, name, database: s.database, spec: { ...s.spec, name }, secret_keys: s.secret_keys, node_id: s.node_id }, { env: e })
  },
  duplicate: (project, e, from, name) => { const s = find(project, e, from); return { ...add({ project, name, spec: { ...clone(s.spec), name }, secret_keys: s.secret_keys, git: s.git, database: s.database }, { env: e }), notes: s.domains.length ? ['It has no domain yet: a domain leads to one service.'] : [] } },
  setEnv: (p, e, n, c) => hold(find(p, e, n), (w) => {
    w.spec.env = patched(w.spec.env, c.change_env)
    for (const [k, v] of Object.entries(c.secrets ?? {})) {
      w.secret_keys = [...w.secret_keys.filter((x) => x !== k), ...(v === null ? [] : [k])].sort()
      if (v !== null) w.touched.push(k)
    }
    for (const [k, v] of Object.entries(c.build ?? {})) { if (v === 'runtime') delete w.build_vars[k]; else w.build_vars[k] = v }
  }),
  setImage: (p, e, n, image) => hold(find(p, e, n), (w) => { w.spec.image = image }),
  changeSettings: (p, e, n, c) => hold(find(p, e, n), (w) => {
    const { command, entrypoint, keep_running: _, run_container, no_trace, site, ...rest } = c
    Object.assign(w.spec, rest)
    if (site) w.spec.site = { ...site, found: find(p, e, n).build.site }
    if (run_container) delete w.spec.site
    if (no_trace) delete w.spec.trace
    if (command !== undefined) w.spec.command = command.trim() ? command.trim().split(/\s+/) : undefined
    if (entrypoint !== undefined) w.spec.entrypoint = entrypoint.trim() ? entrypoint.trim().split(/\s+/) : undefined
  }),
  setPreDeploy: (p, e, n, x) => hold(find(p, e, n), (w) => { w.spec.pre_deploy = x.command ? x : undefined }),
  setFile: (p, e, n, f) => hold(find(p, e, n), (w) => {
    const variable = w.spec.files?.find((x) => x.path === f.path)?.variable ?? `FILE_${f.path.toUpperCase().replace(/\W+/g, '_').replace(/^_/, '')}`
    w.spec.files = [...(w.spec.files ?? []).filter((x) => x.path !== f.path), { path: f.path, variable }]
    if (f.secret) { w.secret_keys = [...new Set([...w.secret_keys, variable])].sort(); w.touched.push(variable); delete w.spec.env?.[variable] }
    else (w.spec.env ??= {})[variable] = f.content
  }),
  removeFile: (p, e, n, path) => hold(find(p, e, n), (w) => {
    const f = w.spec.files?.find((x) => x.path === path)
    if (!f) return
    w.spec.files = w.spec.files?.filter((x) => x !== f)
    delete w.spec.env?.[f.variable]
    w.secret_keys = w.secret_keys.filter((k) => k !== f.variable)
  }),
  serviceUsage: (p, e, n) => {
    const s = find(p, e, n)
    const points = serviceMetrics(s, '7d').points
    const [cpu, mem] = [points.map((x) => x.cpu / Math.max(1, s.replicas)), points.map((x) => x.memory_used / Math.max(1, s.replicas))]
    const most = Math.max(...mem, 0)
    const suggest = Math.ceil((most * 1.5) / (64 * MiB)) * 64 * MiB
    return { cpu_average: cpu.reduce((a, b) => a + b, 0) / (cpu.length || 1), cpu_now: cpu.at(-1) ?? 0, cpu_peak: Math.max(...cpu, 0), memory_average: mem.reduce((a, b) => a + b, 0) / (mem.length || 1), memory_now: mem.at(-1) ?? 0, memory_peak: most, days: 7, minutes: points.length * 30, advice: points.length > 20 ? 'suggest' : 'wait', suggested_memory_bytes: points.length > 20 ? suggest : undefined }
  },
  scaleService: (p, e, n, replicas) => {
    const s = find(p, e, n)
    const was = s.replicas
    s.replicas = replicas
    s.replica_status = replicas > 1 ? copies(s, replicas) : undefined
    happened({ kind: 'change', project: s.project, environment: s.environment, service: n, title: 'Scaled', changes: [`replicas ${was} → ${replicas}`] })
    return s
  },
  setAutoscale: (p, e, n, a) => { const s = find(p, e, n); s.autoscale = a; s.replicas = Math.min(a.max, Math.max(a.min, s.replicas)); s.replica_status = s.replicas > 1 ? copies(s, s.replicas) : undefined; s.autoscale_status = { replicas: s.replicas, wanted: s.replicas, cpu_percent: 38, measured_at: now() }; return s },
  stopAutoscale: (p, e, n) => { const s = find(p, e, n); delete s.autoscale; delete s.autoscale_status; return s },
  setServiceDomain: (p, e, n, host, port) => {
    const s = find(p, e, n)
    const other = services.find((x) => x !== s && x.domains.some((d) => d.host === host))
    if (other) throw new APIError(`${host} already leads to ${other.name}`, 409)
    const d = s.domains.find((d) => d.host === host)
    if (d) d.port = port
    else {
      s.domains = [...s.domains, { host, port }]
      if (!loads.get(key(s))?.requests) loads.set(key(s), { ...loadFor(s), ...loads.get(key(s)), requests: 24, ms: 32 })
      if (s.environment === PROD) checks.push(Object.assign(auto(s, host), { status_since: now(), created_at: now() }))
    }
    happened({ kind: 'change', project: s.project, environment: s.environment, service: n, title: 'Settings changed', changes: [`added domain ${host}`] })
    return s
  },
  removeServiceDomain: (p, e, n, host) => { const s = find(p, e, n); s.domains = s.domains.filter((d) => d.host !== host); const i = checks.findIndex((c) => c.domain === host); if (i >= 0) checks.splice(i, 1); return s },
  freeDomain: (p, _, n) => ({ host: `${n}-${p}.203-0-113-10.sslip.io`, address: '203.0.113.10', server: 'fra-1' }),
  setDomainRules: (project, host, rules) => { for (const s of services) if (s.project === project) for (const d of s.domains) if (d.host === host) d.rules = { ...rules, basic_auth: rules.basic_auth?.map((u) => ({ username: u.username, password_set: true })) }; return rules },
  setMaintenance: (p, e, n, m) => { const s = find(p, e, n); s.maintenance = { ...m, since: m.enabled ? now() : s.maintenance?.since, ended_at: m.enabled ? undefined : now() }; return s },
  setSleep: (p, e, n, minutes) => { const s = find(p, e, n); s.sleep_after_minutes = minutes || undefined; if (!minutes && s.status?.state === 'asleep') s.status = { state: 'running', current: true }; return s },
  wake: async (p, e, n) => { const s = find(p, e, n); await new Promise((r) => setTimeout(r, 1500)); s.status = { state: 'running', current: true, container_id: hex(12, s.id, Date.now()), sleep: { woken_at: now(), wake_ms: 1500 } }; return s },
  changeBackupSchedule: (p, e, n, v) => {
    const s = find(p, e, n)
    if (s.database) Object.assign(s.database, { backup: v.schedule ?? s.database.backup, keep: v.keep ?? s.database.keep })
    else s.volume_backup = { ...s.volume_backup, ...v }
    return s
  },
  setPublicAccess: (p, e, n, on, allow = []) => {
    const s = find(p, e, n)
    const spec = engineSpecs[s.database!.engine]
    if (on) s.public = { port: 15_000 + Math.floor(dice(s.id) * 900), allow, cert: '-----BEGIN CERTIFICATE-----\nThe demo has no certificate.\n-----END CERTIFICATE-----\n', host: '203.0.113.10', password_secret: spec.secrets[0], url: `postgresql://app:PASSWORD@203.0.113.10:${15_000 + Math.floor(dice(s.id) * 900)}/app?sslmode=require` }
    else delete s.public
    return s
  },
  moveService: (p, e, n, to) => {
    const s = find(p, e, n)
    const m: Move = { number: (s.moves?.[0]?.number ?? 0) + 1, from_node: s.node_id!, to_node: to, volumes: s.spec.volumes?.map((v) => v.name), status: 'preparing', bytes: 0, total_bytes: s.spec.volumes?.length ? 46 * MiB : 0, files: 0, created_at: now() }
    s.moves = [m, ...(s.moves ?? [])]
    later(1500, () => { m.status = s.spec.volumes?.length ? 'copying' : 'starting'; m.stopped_at = now(); m.bytes = m.total_bytes / 3 })
    later(3500, () => { m.bytes = m.total_bytes; m.files = m.total_bytes ? 1210 : 0; m.status = 'starting' })
    later(6000, () => { Object.assign(m, { status: 'succeeded', finished_at: now(), copied_at: now(), forwarding: s.domains.length > 0, cleanup: s.spec.volumes?.length ? 'kept' : undefined }); s.node_id = to; happened({ kind: 'move', project: s.project, environment: s.environment, service: n, title: `Moved to ${to}` }) })
    return s
  },
  setFailover: (p, e, n, second, third) => {
    const s = find(p, e, n)
    const go = (stage: Failover['stage']) => { if (s.failover?.stage !== 'off') s.failover = { ...s.failover!, stage, since: now() } }
    s.failover = { stage: 'preparing', since: now(), copies: [{ n: 1, node_id: s.node_id }, { n: 2, node_id: second }], keepers: [s.node_id, second, third].map((node_id, i) => ({ n: i + 1, node_id })) }
    later(3000, () => go('switching'))
    later(5000, () => go('copying'))
    later(9000, () => go('on'))
    happened({ kind: 'change', project: s.project, environment: s.environment, service: n, title: 'Settings changed', changes: ['second copy on another server: on'] })
    return s
  },
  removeFailover: (p, e, n) => { const s = find(p, e, n); delete s.failover; return s },
  switchFailover: (p, e, n) => { const s = find(p, e, n); s.node_id = s.failover!.copies.find((c) => c.node_id !== s.node_id)!.node_id; s.failover = { ...s.failover!, switched_at: now() }; return s },
  replaceFailover: (p, e, n, lost, to) => {
    const s = find(p, e, n)
    const put = (c: { n: number; node_id?: string }) => ((c.node_id ?? '') === lost ? { ...c, node_id: to } : c)
    s.failover = { ...s.failover!, copies: s.failover!.copies.map(put), keepers: s.failover!.keepers.map(put) }
    return s
  },
  dbPasswordUse: (p, e, n) => ({ services: services.filter((s) => s.project === p && s.environment === (e || PROD) && !s.database && usesOf(s, n)).map((s) => s.name), typed: [] }),
  changeDbPassword: (p, e, n) => {
    const s = find(p, e, n)
    s.password_changed_at = now()
    const why = [`new password of ${n}`]
    startDeploy(s, { changes: why })
    for (const x of services) if (x.project === s.project && x.environment === s.environment && !x.database && usesOf(x, n)) startDeploy(x, { changes: why })
    return s
  },
  dbLogins: (p, e, n) => {
    const s = find(p, e, n)
    if (s.database?.engine === 'redis') return { logins: [], cannot: 'Redis forgets its logins when it starts again, so there are none here.' }
    return { logins: loginsOf(s).map((name) => ({ name, look_only: true })) }
  },
  addDbLogin: (p, e, n, who) => {
    const s = find(p, e, n), name = `${who.toLowerCase().replace(/[^a-z0-9]+/g, '_')}_readonly`, password = hex(32, s.id, name, Date.now())
    if (loginsOf(s).includes(name)) throw new APIError(`there is a login named ${name} already`, 409)
    logins.set(key(s), [...loginsOf(s), name].sort())
    const at = (host: string, port: number) => `${{ postgres: 'postgresql', mongodb: 'mongodb' }[s.database!.engine as string] ?? 'mysql'}://${name}:${password}@${host}:${port}/app`
    return { name, password, url: at(n, engineSpecs[s.database!.engine].port), public_url: s.public ? `${at(s.public.host!, s.public.port)}?sslmode=require` : undefined }
  },
  removeDbLogin: (p, e, n, login) => { const s = find(p, e, n); logins.set(key(s), loginsOf(s).filter((x) => x !== login)) },
  dbUpgradeChoice: (p, e, n) => {
    const s = find(p, e, n), d = s.database!
    if (d.engine === 'mongodb') return { versions: [], practised: [], cannot: `MongoDB cannot be moved to a newer version this way: create a new database of that version, and copy the data of ${n} into it` }
    if (s.failover) return { versions: [], practised: [], cannot: `${p}/${n} has a second copy on another server, which does not go together with moving to a newer version yet: remove the second copy first` }
    return { versions: (newer[d.engine] ?? []).filter((v) => Number(v) > Number(d.version)), practised: (s.upgrades ?? []).filter((u) => u.practice && u.status === 'succeeded' && u.from === d.version).map((u) => u.to) }
  },
  upgradeDb: (p, e, n, to, practice) => {
    const s = find(p, e, n), counts = backups(s).find((b) => b.counts)?.counts
    const u: Upgrade = { number: (s.upgrades?.at(-1)?.number ?? 0) + 1, practice, from: s.database!.version!, to, status: 'starting', created_at: now() }
    s.upgrades = [...(s.upgrades ?? []), u]
    const go = (ms: number, was: Upgrade['status'], f: () => void) => later(ms, () => { if (u.status === was) f() })
    go(2500, 'starting', () => Object.assign(u, { status: 'copying', copying_at: now() }))
    go(8500, 'copying', () => {
      Object.assign(u, { copied_at: now(), objects: counts?.objects ?? 4, rows: counts?.rows ?? 212 })
      if (practice) { Object.assign(u, { status: 'succeeded', finished_at: now() }); happened({ kind: 'change', project: s.project, environment: s.environment, service: n, title: 'Settings changed', changes: [`practice of the move to version ${to} worked`] }); return }
      u.status = 'switching'
      setVersion(s, to)
    })
    const end = () => { if (s.deploy.status === 'pending') return later(500, end); Object.assign(u, { status: 'succeeded', finished_at: now(), cleanup: 'kept' }) }
    if (!practice) go(11_500, 'switching', end)
    return s
  },
  cancelDbUpgrade: (p, e, n) => { const s = find(p, e, n), u = s.upgrades!.at(-1)!; Object.assign(u, { status: 'undoing', message: 'You cancelled it.' }); later(1500, () => Object.assign(u, { status: 'failed', finished_at: now() })); return s },
  upgradeDbBack: (p, e, n) => {
    const s = find(p, e, n), u = s.upgrades!.filter((x) => !x.practice).at(-1)!
    Object.assign(u, { status: 'returning', cleanup: undefined, finished_at: undefined })
    s.upgrades = [...s.upgrades!.filter((x) => x !== u), u]
    setVersion(s, u.from)
    later(3000, () => Object.assign(u, { status: 'returned', finished_at: now(), cleanup: 'kept' }))
    return s
  },
  cleanDbUpgrade: (p, e, n) => { const s = find(p, e, n), u = s.upgrades!.filter((x) => !x.practice).at(-1)!; u.cleanup = 'deleting'; later(2000, () => { delete u.cleanup }); return s },
  dbPool: (p, e, n) => {
    const s = find(p, e, n), pool = `${n}-pool`
    const apps = services.filter((x) => x.project === s.project && x.environment === s.environment && x.name !== pool).flatMap((x) => {
      const has = (env: Record<string, string> | undefined, v: string) => Object.values(env ?? {}).some((x) => x.includes(v))
      return has(x.spec.env, pooled(n)) ? [{ name: x.name, pooled: true }] : has(x.held?.spec.env, pooled(n)) ? [{ name: x.name, pooled: false, waits: true }] : has(x.spec.env, direct(n)) ? [{ name: x.name, pooled: false }] : []
    })
    return { pool, on: services.some((x) => x.project === s.project && x.environment === s.environment && x.name === pool), apps }
  },
  setDbPool: (p, e, n, apps) => {
    const s = find(p, e, n), pool = `${n}-pool`
    if (!services.some((x) => x.project === s.project && x.environment === s.environment && x.name === pool)) add({ project: p, name: pool, node_id: s.node_id, spec: { name: pool, image: 'edoburu/pgbouncer:v1.26.2-p0', health: { port: 5432 }, env: { DB_HOST: `\${{${n}.DOKFORGE_PRIVATE_HOST}}`, POOL_MODE: 'transaction', MAX_CLIENT_CONN: '1000', DEFAULT_POOL_SIZE: '20', POOL_URL: `postgresql://…@${pool}:5432/app` } } }, { env: e })
    for (const a of apps) turn(find(p, e, a), direct(n), pooled(n))
    return { pool, switched: apps }
  },
  removeDbPool: (p, e, n) => {
    const s = find(p, e, n), switched = demo.dbPool!(p, e, n) as { apps: { name: string; pooled: boolean; waits?: boolean }[] }
    const waits = switched.apps.find((a) => a.waits)
    if (waits) throw new APIError(`a change of ${waits.name} waits to be deployed that has it use the pool: deploy or discard that first`, 409)
    const apps = switched.apps.filter((a) => a.pooled).map((a) => a.name)
    for (const a of apps) { const x = find(p, e, a); turn(x, pooled(n), direct(n)); release(x) }
    remove(find(p, s.environment, `${n}-pool`))
    return { pool: `${n}-pool`, switched: apps }
  },
  cleanUpMoves: (p, e, n) => { const s = find(p, e, n); for (const m of s.moves ?? []) { delete m.cleanup; delete m.forwarding } return s },
  moveDNS: (p, e, n) => { const s = find(p, e, n); return { address: s.node_id === 'fra-1' ? '203.0.113.10' : '203.0.113.20', hosts: s.domains.map((d) => ({ host: d.host, points: still.has(d.host) ? 'other' as const : 'new' as const, managed: !still.has(d.host) })) } },
  setWatch: (p, e, n, watch) => { const s = find(p, e, n); s.git = { ...s.git!, watch }; return s },
  setCIGate: (p, e, n, wait_for_ci, ci_timeout_seconds) => { const s = find(p, e, n); s.git = { ...s.git!, wait_for_ci, ci_timeout_seconds }; return s },
  setBuildLimit: (p, e, n, timeout_seconds) => { const s = find(p, e, n); s.git = { ...s.git!, timeout_seconds }; return s },
  webhook: (p, e, n) => { const s = find(p, e, n); return { path: '/webhooks/github', secret: '', repository: s.git?.repository ?? '', branch: s.git?.branch ?? 'main', token_set: false, via_app: true, provider: 'github', via_connection: false } },
  deployLink: (p, e, n) => links.get(keyOf(p, e, n)) ?? {},
  newDeployLink: (p, e, n) => { const l = { url: `https://dok.example.com/deploy/${hex(24, p, e, n, Date.now())}`, path: '/deploy/…', created_at: now() }; links.set(keyOf(p, e, n), l); return l },
  deleteDeployLink: (p, e, n) => { links.delete(keyOf(p, e, n)) },

  /* Where code and images come from */
  github: () => ({ connected: true, app: { app_id: 1, created_at: ago(212 * DAY), html_url: 'https://github.com/apps/acme-dokforge', name: 'acme-dokforge', owner: 'acme', slug: 'acme-dokforge' }, installations: [{ id: 1, account: 'acme', account_type: 'Organization', created_at: ago(212 * DAY), repository_selection: 'all' }], install_url: 'https://github.com/apps/acme-dokforge/installations/new' }),
  githubRepositories: () => repos,
  gitConnections: () => [],
  registries: () => ({ logins: registries }),
  findRepositories: (q) => { const results = repos.filter((r) => r.full_name.includes(q.toLowerCase())).map((r) => ({ ...r, stars: 0 })); return { results, unavailable: results.length ? undefined : 'The demo searches only its own few repositories, not GitHub.' } },
  findImages: (q) => ({ results: Object.keys(commonPorts).filter((i) => i.includes(q.toLowerCase())).map((name) => ({ name, stars: 0, pulls: 0, official: !name.includes('/') })), unavailable: undefined }),
  imageTags: () => ({ results: [] }),
  lookAtImage: (image) => ({ image, port: commonPorts[image.split(':')[0]] }),
  lookAtRepository: (repository, branch): RepositoryLook => {
    const own = repository.includes('github.com/acme/')
    if (!own) throw new APIError('The demo looks only into the repositories of acme, such as github.com/acme/returns.', 404)
    return { repository, branch: branch || 'main', port: 3000, port_from: 'package.json', databases: ['postgres'], variables_from: '.env.example', variables: [
      { key: 'DATABASE_URL', example: 'postgresql://localhost/returns', database: 'postgres', hint: 'Where returns are kept' }, { key: 'SESSION_SECRET', secret: true, generate: true, hint: 'Any long random text' }, { key: 'PUBLIC_URL', own_address: true, hint: 'The address people open' }, { key: 'RETURN_DAYS', value: '30', hint: 'How long people may send things back' },
    ] }
  },

  /* Databases and backups */
  backups: (p, e, n) => backups(find(p, e, n)),
  backupNow: (p, e, n) => { const s = find(p, e, n); return newBackup(s, {}, 3200, (b) => { const last = backups(s).find((x) => x !== b && x.size); Object.assign(b, { size: last?.size ?? 3 * MiB, counts: last?.counts, format: last?.format, added: last?.added, key: `dokforge/${p}/${n}/${now().slice(0, 10)}` }); happened({ kind: 'backup', project: p, environment: e || PROD, service: n, title: `Backup #${b.number}`, number: b.number }) }) },
  drillNow: (p, e, n, backup) => {
    const s = find(p, e, n)
    const of = backup ?? backups(s).find((b) => b.kind === 'backup' && b.status === 'succeeded')?.number
    if (!of) throw new APIError('there is no backup to try yet', 409)
    return newBackup(s, { kind: 'drill', restore_of: of }, 4500, (b) => { b.counts = backups(s).find((x) => x.number === of)?.counts; s.last_drill = { number: b.number, status: 'succeeded', finished_at: now(), backup: of, verified: now() } })
  },
  readMoveIn: async ({ platform, address, node }) => { await new Promise((r) => setTimeout(r, 900)); return oldServer(platform ?? '', (address ?? '').replace(/^https?:\/\//, '').split(/[/:]/)[0] || '127.0.0.1', node) },
  makeMoveIn: async (_, { project, environment, into, items, free_addresses }) => {
    const p = oldProject(project), e = p.environments.find((x) => x.id === environment)!
    const name = into || p.here
    if (!projects.some((x) => x.name === name)) await demo.createProject!(name)
    if (!projectOf(name).environments.some((x) => x.name === e.here)) await demo.createEnvironment!(name, e.here, '')
    await new Promise((r) => setTimeout(r, 700))
    return e.items.filter((i) => items?.includes(i.id)).map((i) => {
      const at = { id: i.id, project: name, environment: e.here, service: i.service }
      if (i.problem) return { ...at, status: 'failed' as const, message: i.problem }
      if (services.some((s) => s.project === name && s.environment === e.here && s.name === i.service)) return { ...at, status: 'exists' as const, databases: i.databases }
      for (const d of i.databases ?? []) {
        const own = { engine: d.engine as Engine, version: '16' }, made = databaseSpec(d.service, own)
        add({ project: name, name: d.service, database: own, secret_keys: made.secrets, domains: [], spec: made.spec }, { env: e.here })
      }
      const shared = project?.startsWith('p') ? nodes.find((x) => x.beside) : undefined
      if (shared) arrive(shared, i.domains)
      else for (const d of i.domains) still.add(d)
      const free = free_addresses && i.domains.length ? `${i.service}-${name}.203-0-113-10.sslip.io` : ''
      const git = i.kind === 'app' && i.what.includes(', ') ? { repository: `https://${i.what.split(', ')[0]}`, branch: i.what.split(', ')[1] } : undefined
      const d = i.engine && { engine: i.engine, version: i.what.split(':')[1] }, db = d && databaseSpec(i.service, d)
      add({ project: name, name: i.service, ...(git && { git: git as Service['git'] }), ...(d && { database: d, secret_keys: db!.secrets }), domains: [...i.domains, ...(free ? [free] : [])].map((host) => ({ host, port: 3000 })),
        spec: db?.spec ?? { name: i.service, image: git ? '' : i.kind === 'compose' ? 'requarks/wiki:2' : i.what, volumes: i.data.slice(0, 1).map((path) => ({ name: `${i.service}-data`, path })) } }, { env: e.here })
      if (shared) for (const x of [i.service, ...(i.databases ?? []).map((d) => d.service)]) olds.add(`${name}/${e.here}/${x}`)
      return { ...at, status: 'made' as const, files: shared && i.kind === 'compose' ? [i.service] : undefined, try: free ? `https://${free}` : undefined, databases: i.databases, domains: Object.fromEntries(i.domains.map((d) => [d, i.service])) }
    })
  },
  copyOf: (p, e, n) => ({ ...dataCopies.get(key(find(p, e, n))), ...(olds.has(`${p}/${e || PROD}/${n}`) && { old: 'Dokploy' }) }),
  copyOld: (p, e, n) => {
    const k = key(find(p, e, n)), d: DataCopy = { status: 'running', from: 'Dokploy', started_at: now() }
    dataCopies.set(k, d)
    later(3000, () => dataCopies.set(k, { ...d, status: 'succeeded', finished_at: now() }))
    return d
  },
  oldGroups: (id) => ({ groups: groups(nodes.find((x) => x.id === id)!, (at) => { const [p, e, n] = at.split('/'); return find(p, e, n) }) }),
  moveOld: (id, at) => moveOver(nodes.find((x) => x.id === id)!, at, (at) => { const [p, e, n] = at.split('/'); return find(p, e, n) }, later),
  backOld: (id, at) => goBack(nodes.find((x) => x.id === id)!, at, (at) => { const [p, e, n] = at.split('/'); return find(p, e, n) }, later),
  switchDomain: (id, host, here) => {
    const n = nodes.find((x) => x.id === id)!
    later(2500, () => { n.beside = { ...n.beside!, domains: n.beside!.domains.map((d) => d.host === host ? { host, here, switched: here } : d) } })
    return n
  },
  takePorts: (id, take) => {
    const n = nodes.find((x) => x.id === id)!
    n.beside = { ...n.beside!, moving: true }
    later(4000, () => { n.beside = { ...n.beside!, moving: false, ports: take } })
    return n
  },
  oldPlatform: () => platform((at) => { const [p, e, n] = at.split('/'); return dataCopies.get(key(find(p, e, n))) }),
  changeOldPlatform: (id, change) => {
    changePlatform(nodes.find((x) => x.id === id)!, change, later)
    return platform(() => undefined)
  },
  copyFrom: (p, e, n, from) => {
    const k = key(find(p, e, n)), d: DataCopy = { status: 'running', from: `${from.host}:${from.port}`, started_at: now() }
    dataCopies.set(k, d)
    later(6000, () => dataCopies.set(k, { ...d, status: 'succeeded', finished_at: now() }))
    return d
  },
  setDrill: (p, e, n, d) => { const s = find(p, e, n); s.drill = { ...s.drill, ...d }; return s },
  restoreBackup: (p, e, n, number) => newBackup(find(p, e, n), { kind: 'restore', restore_of: number }, 4200, () => happened({ kind: 'restore', project: p, environment: e || PROD, service: n, title: `Restored backup #${number}` })),
  backupDownload: () => refuse('The demo has no real backups to download.'),
  backupArchive: () => '#',
  backupRepositories: () => repositories,
  repositoryPassword: () => refuse('The demo has no real backups, so there is no password for them.'),
  backupStorage: () => ({ configured: true, endpoint: 'https://s3.example.net', region: 'eu-central-1', bucket: 'acme-backups', prefix: 'dokforge', access_key: 'DEMO', secret_key_set: true, updated_at: ago(200 * DAY) }),
  pitr: (p, e, n) => { const s = find(p, e, n); return s.pitr ? { on: true, keep: s.pitr.keep, from: ago(7 * DAY), until: ago(40_000), pending: 0, reported_at: ago(20_000), segments: 1840, bytes: 2.1 * GiB, last_shipped: ago(40_000), last_base: { number: 208, kind: 'base', trigger: 'schedule', status: 'succeeded', engine: 'postgres', key: '', size: 118 * MiB, created_at: ago(2 * DAY), finished_at: ago(2 * DAY - 40_000) } } : { on: false, keep: 7, pending: 0, segments: 0, bytes: 0 } },
  setPITR: (p, e, n, on, keep) => { const s = find(p, e, n); s.pitr = on ? { keep: keep ?? 7 } : undefined; return s },
  restoreToTime: () => refuse('The demo leaves going back to a moment out. On your own server it fills a new database with how things were then, and you switch when you are happy with it.'),
  databaseHealth: (p, e, n) => { const s = find(p, e, n); return databaseHealth(s, Date.now() - Date.parse(deploys.get(key(s))?.[0]?.created_at ?? s.created_at)) },
  setQueryStats: (p, e, n, on) => { const s = find(p, e, n); s.query_stats = on; return s },
  dataTables: (p, e, n) => listTables(find(p, e, n)),
  dataRows: (p, e, n, r) => page(find(p, e, n), r),
  dataQuery: (p, e, n, sql) => query(find(p, e, n), sql),
  changeData: (p, e, n, c) => changeData(find(p, e, n), c),

  /* Files */
  files: (p, e, n, path) => listFiles(find(p, e, n), path),
  fileContent: (p, e, n, path) => content(find(p, e, n), path),
  saveFile: (p, e, n, f) => save(find(p, e, n), f).version,
  changeFiles: (p, e, n, c) => alter(find(p, e, n), c),
  uploadFile: async (p, e, n, path, f, replace, progress) => {
    const t = treeOf(find(p, e, n))
    if (t.has(path) && !replace) throw new APIError(`${path} is already there`, 409, false, { code: 'exists' })
    progress(f.size)
    put(t, path, { text: f.size < 2 * MiB ? await f.text() : '', at: now(), size: f.size, blob: f })
  },
  downloadFile: (p, e, n, path, progress) => { const f = treeOf(find(p, e, n)).get(path); const b = f?.blob ?? new Blob([f?.text ?? '']); progress(b.size, b.size); return b },

  /* Scheduled jobs */
  crons: (p, e, n) => crons(find(p, e, n)),
  createCron: (p, e, n, c) => {
    const s = find(p, e, n)
    const tz = c.timezone || 'UTC'
    const j: CronJob = { name: c.name ?? 'job', schedule: c.schedule ?? '0 3 * * *', timezone: tz, command: c.command ?? '', overlap: c.overlap ?? 'skip', timeout_seconds: c.timeout_seconds ?? 600, retries: c.retries ?? 0, enabled: c.enabled ?? true, next_runs: bad(() => next(c.schedule ?? '', tz)), created_at: now(), updated_at: now() }
    setCrons(s, [...crons(s), j])
    return j
  },
  updateCron: (p, e, n, name, c) => { const j = crons(find(p, e, n)).find((x) => x.name === name)!; if (c.schedule) bad(() => next(c.schedule!, c.timezone ?? j.timezone)); return Object.assign(j, c, { updated_at: now() }) },
  deleteCron: (p, e, n, name) => { const s = find(p, e, n); setCrons(s, crons(s).filter((j) => j.name !== name)) },
  runCron: (p, e, n, name) => {
    const s = find(p, e, n)
    const k = runKey(s, name)
    const list = runs.get(k) ?? []
    const r: CronRun = { number: (list[0]?.number ?? 0) + 1, trigger: 'manual', attempt: 1, status: 'running', node_id: s.node_id, created_at: now(), started_at: now(), output: '' }
    runs.set(k, [r, ...list])
    later(2600, () => Object.assign(r, { status: 'succeeded', exit_code: 0, finished_at: now(), output: list.find((x) => x.status === 'succeeded')?.output ?? 'done\n' }))
    return r
  },
  cronRuns: (p, e, n, name) => (runs.get(runKey(find(p, e, n), name)) ?? []).map((r) => ({ ...r, output: undefined })),
  cronRun: (p, e, n, name, number) => runs.get(runKey(find(p, e, n), name))?.find((r) => r.number === number) ?? refuse('there is no such run'),
  cronPreview: (schedule, timezone) => bad(() => next(schedule, timezone)),

  /* Logs, charts and what happened */
  logs: (p, e, n, q = {}) => {
    const s = find(p, e, n)
    const since = q.since ? Date.parse(q.since) : 0
    return { container_state: s.status?.state === 'asleep' ? 'stopped' : s.status?.trouble ? 'running' : s.status?.state ?? '', logs: recent(s, { lines: q.lines ?? 200, since, q: q.q }).map((l) => `${iso(l.at)} ${l.line}\n`).join('') }
  },
  searchLogs: (p, e, n, q) => search([find(p, e, n)], q),
  searchEnvLogs: (p, e, q, only = []) => search(inEnv(p, e).filter((s) => !only.length || only.includes(s.name)), q),
  logCounts: (p, e, n, q) => counts([find(p, e, n)], q),
  envLogCounts: (p, e, q, only = []) => counts(inEnv(p, e).filter((s) => !only.length || only.includes(s.name)), q),
  envLogs: (p, e, q) => {
    const after: Record<string, string> = {}
    const lines = inEnv(p, e).filter((s) => !q.services?.length || q.services.includes(s.name)).flatMap((s) => {
      const from = q.after?.[s.name]
      after[s.name] = now()
      return recent(s, { lines: from ? 200 : Math.ceil((q.lines ?? 100) / 4), since: from ? Date.parse(from) : 0, q: q.q }).map((l) => ({ service: s.name, time: iso(l.at), line: l.line }))
    }).sort((a, b) => Date.parse(a.time) - Date.parse(b.time))
    return { lines: lines.slice(-(q.lines ?? 100)), after }
  },
  traces: (p, e, q) => traces(inEnv(p, e), q),
  trace: (p, e, id) => trace(inEnv(p, e), id),
  serviceMetrics: (p, e, n, r) => serviceMetrics(find(p, e, n), r),
  envMetrics: (p, e, r) => envMetrics(inEnv(p, e), r),
  serviceTraffic: (p, e, n, r) => serviceTraffic(find(p, e, n), r),
  trafficPages: (p, e, n, r) => trafficPages(find(p, e, n), r),
  envLinks: (p, e, r) => envLinks(inEnv(p, e), r),
  envTraffic: (p, e, r) => envTraffic(inEnv(p, e), r),
  timeline: (project, q = {}) => event((x) => x.project === project && (!q.environment || x.environment === q.environment) && (!q.service || x.service === q.service), q),
  overview: () => ({ traffic: projects.flatMap((p) => projectRequests(p.name) ?? []), events: event(() => true, { limit: 20 }).events }),
  requestsNow,
  allDeploys: (q) => {
    const all = services.flatMap((s) => {
      const of = builds.get(key(s)) ?? []
      return [
        ...(deploys.get(key(s)) ?? []).map((d) => { const b = of.find((b) => b.deploy === d.number); return { ...recordOf(s), ...d, commit: b?.commit, commit_title: b?.title, actor: d.automatic ? undefined : actors.get(`${key(s)}#${d.number}`) } }),
        ...of.filter((b) => !b.deploy && b.status !== 'succeeded').map((b) => ({ ...recordOf(s), number: 0, build: b.number, build_status: b.status, status: b.status === 'failed' || b.status === 'ci_failed' ? 'failed' as const : b.status === 'canceled' ? 'superseded' as const : 'pending' as const, message: b.message, commit: b.commit, commit_title: b.title, created_at: b.created_at, finished_at: b.finished_at })),
      ]
    })
    const { list, next } = records(all, q, (d) => [d.commit, d.commit_title])
    return { deploys: list, next }
  },
  allBackups: (q) => {
    const { list, next } = records(services.flatMap((s) => backups(s).map((b) => ({ ...recordOf(s), ...b }))), q, () => [])
    return { backups: list, next }
  },
  newestBackups: () => services.flatMap((s) => (['succeeded', 'failed'] as const).flatMap((status) => {
    const b = backups(s).find((b) => b.kind === 'backup' && b.status === status)
    return b ? [{ ...recordOf(s), ...b }] : []
  })),
  imageScans: () => ({ ...scanSettings, services: scansOf() }),
  setImageScans: (s) => Object.assign(scanSettings, s),
  imageScan: (p, e, n, deploy) => scanView(find(p, e, n), deploy),
  startImageScan: (p, e, n) => { const s = find(p, e, n); looking.add(s.id); later(2600, () => scanned(s)); return scanView(s) },
  acceptHoles: (p, e, n, r) => {
    const s = find(p, e, n)
    accept(s, r.holes, r.accept)
    const again = r.deploy && deploys.get(key(s))?.find((d) => d.number === r.deploy)
    if (again) startDeploy(s, { spec: again.spec, changes: again.changes })
    changed()
    return scanView(s)
  },
  logSettings: () => logSettings,
  setLogSettings: (s) => Object.assign(logSettings, s),
  logDrains: () => drains,

  /* Alerts, uptime and the AI */
  alerts: (firing = false) => alerts.filter((a) => !firing || a.firing),
  inbox: () => { const items = inbox(); return { items, unread: items.filter((i) => !i.read).length } },
  readInbox: (ids) => ids.forEach((id) => read.add(id)),
  alertRules: rulesOf,
  setAlertRule: (id, patch, project) => { patchRule(id, patch, project); return rulesOf(project).find((r) => r.id === id)! },
  resetAlertRule: (id, project) => { patchRule(id, null, project); return rulesOf(project).find((r) => r.id === id)! },
  alertChannels: () => channels,
  setAlertChannelRules: (id, rules) => Object.assign(channels.find((c) => c.id === id)!, { rules }),
  deleteAlertChannel: (id) => { channels.splice(channels.findIndex((c) => c.id === id), 1) },
  testAlertChannel: () => refuse('The demo sends nothing. On your own server a message would arrive now.'),
  smtp: () => ({ configured: true, host: 'mail.example.com', port: 587, security: 'starttls', username: 'dokforge', from: 'DokForge <dokforge@example.com>', password_set: true }),
  uptimeChecks: () => checks.map((c) => ({ ...c, last_checked_at: ago(9000), days: days(c) })),
  uptimeCheck: (_, id) => { const c = checks.find((c) => c.id === id); return c ? { ...c, last_checked_at: ago(9000), days: days(c) } : refuse('there is no such check') },
  addUptimeCheck: (project, c) => { const n = check(project, c.target ?? '', 40 + Math.round(60 * dice(c.target ?? '')), { ...c, name: c.name || (c.target ?? '').replace(/^https?:\/\//, ''), status_since: now(), created_at: now() }); checks.push(n); return n },
  updateUptimeCheck: (_, id, c) => Object.assign(checks.find((x) => x.id === id)!, c),
  removeUptimeCheck: (_, id) => { checks.splice(checks.findIndex((c) => c.id === id), 1) },
  probes: () => probes,
  statusPages: () => statusPages,
  updateStatusPage: (id, p) => Object.assign(statusPages.find((x) => x.id === id)!, p, { updated_at: now() }),
  addStatusPage: (p) => {
    const n: StatusPage = { ...p, id: Date.now(), created_at: now(), updated_at: now() }
    statusPages.push(n)
    return n
  },
  removeStatusPage: (id) => { statusPages.splice(statusPages.findIndex((x) => x.id === id), 1) },
  incidents: () => incidents,
  aiSettings: () => ({ configured: true, provider: 'anthropic', model: 'claude-opus-5-6', api_key_set: true, updated_at: ago(110 * DAY) }),
  plans: (project, q = {}) => plans.filter((p) => (!project || p.project === project) && (!q.environment || p.environment === q.environment) && (!q.service || p.service === q.service) && (!q.diagnosis || p.diagnosis_number === q.diagnosis) && (!q.status?.length || q.status.includes(p.status))).slice(0, q.limit ?? 50),
  codeFixAccess: (p, e, n) => {
    const s = find(p, e, n)
    return s.git ? { available: true } : { available: false, why: `${s.name} is not built from a repository, so DokForge does not have its code` }
  },
  writeFix: (p, e, n, number) => { wrote('ai.fix.write', p, e, n); return writeFix(find(p, e, n), number) },
  plan: (_, id) => plans.find((p) => p.id === id) ?? refuse('there is no such plan'),
  decidePlan: (_, id, verb) => { wrote(`ai.plan.${verb}`, 'storefront', PROD, `#${id}`); return decide(id, verb) },
  aiTools: (project, env) => tools.map((t) => {
    if (!project) return t
    const p = policies.find((p) => (!p.project || p.project === project) && (!p.environment || p.environment === env) && (!p.tools?.length || p.tools.includes(t.name)))
    return { ...t, decision: p ? { mode: p.mode, policy: p.id, reason: `Policy #${p.id}` } : { mode: 'approve' as const, reason: 'DokForge’s default policy' } }
  }),
  ask: (req, heard, signal) => answer(req, heard, signal),
  aiPolicies: () => policies,
  addAIPolicy: (p) => { const n = { ...p, id: Math.max(0, ...policies.map((x) => x.id)) + 1, created_by: YOU, created_at: now() }; policies.unshift(n); return n },
  deleteAIPolicy: (id) => { policies.splice(policies.findIndex((p) => p.id === id), 1) },
  diagnoses: (p, e, n) => (diagnoses.get(key(find(p, e, n))) ?? []).map((d) => ({ ...d, prompt: undefined })),
  diagnosis: (p, e, n, number) => diagnoses.get(key(find(p, e, n)))?.find((d) => d.number === number) ?? refuse('there is no such diagnosis'),
  startDiagnosis: (p, e, n, o) => diagnose(find(p, e, n), o?.subject, o?.number),

  /* The marketplace */
  templates: () => file<Template[]>('list.json'),
  template,
  templateLogo: (t) => `${market}logos/${t.logo ?? ''}`,
  deployTemplate,
  stacks: async (project, env) => Promise.all(stacks.filter((x) => x.project === project && x.environment === (env || PRODUCTION)).map(async (x) => ({ ...x, content: (x.content ||= (await template(x.template!.name, x.template!.catalogue)).file.replaceAll('{{domain}}', services.find((s) => s.stack === x.name && s.domains.length)?.domains[0].host ?? '')) }))),
  appUpdate: async (project, env, name) => {
    const st = stackOf(project, env, name)
    const t = await template(st.template!.name, st.template!.catalogue)
    const to = t.parts?.find((p) => p.name === name)?.image ?? ''
    const from = find(project, env, name).spec.image
    return { title: st.template!.title, revision: hex(12, from, to), notes: [], asks: [], services: [{ name, runs: from, changes: from === to ? [] : [{ id: 'setting:image', kind: 'setting', action: 'change', name: 'Image', from: from.split('/').pop(), to: to.split('/').pop() }], kept: [{ id: 'setting:memory_bytes', kind: 'setting', action: 'change', name: 'Memory limit', from: '512 MiB' }] }] }
  },
  updateApp: async (project, env, name) => {
    const st = stackOf(project, env, name)
    const to = (await template(st.template!.name, st.template!.catalogue)).parts?.find((p) => p.name === name)?.image ?? ''
    const s = find(project, env, name)
    startDeploy(s, { spec: { ...s.spec, image: to }, changes: [`image ${tagOf(s.spec.image)} → ${tagOf(to)}`] })
    return Object.assign(st, { update: false, applied_at: now() })
  },
  applyStack: (project, env, name) => Object.assign(stackOf(project, env, name), { applied_at: now() }),
  deleteStack: (project, env, name) => { const st = stackOf(project, env, name); for (const s of services.filter((s) => s.project === project && s.environment === (env || PROD) && st.services.includes(s.name))) remove(s); stacks.splice(stacks.indexOf(st), 1) },
  catalogues: async () => [{ id: 'dokforge-tested', title: 'Apps DokForge tests', url: 'https://raw.githubusercontent.com/Disdemon/DokForge/tested-templates/tested.json', token_set: false, enabled: true, builtin: true, fetched_at: ago(22 * MIN), checked_at: ago(22 * MIN), created_at: ago(212 * DAY), templates: 20 }, { id: 'dokforge', title: 'DokForge community templates', url: 'https://raw.githubusercontent.com/Disdemon/DokForge/main/catalogue/index.json', token_set: false, enabled: true, builtin: true, fetched_at: ago(22 * MIN), checked_at: ago(22 * MIN), created_at: ago(212 * DAY), templates: (await file<Template[]>('list.json')).filter((t) => t.tier === 'community').length }],

  /* DokForge itself */
  upgrade: () => ({ version: 'v0.5.0', latest: { version: 'v0.5.0' }, available: false, checked_at: ago(2 * HOUR), servers: nodes.map((n) => ({ node_id: n.id, hostname: n.hostname, version: n.agent_version, connected: true })) }),
  controlPlaneBackup: () => ({ available: true, storage_configured: true, enabled: true, key_id: 'c41f', key_set_at: ago(200 * DAY), key_set_by: YOU, last_run: { trigger: 'nightly', ok: true, started_at: ago(8 * HOUR), finished_at: ago(8 * HOUR - 6000), size: 4.1 * MiB }, last_success_at: ago(8 * HOUR), next_at: iso(Date.now() + 16 * HOUR), folder: 'dokforge/control-plane', backups: Array.from({ length: 7 }, (_, i) => ({ name: `${ago((8 + 24 * i) * HOUR).slice(0, 10)}.bundle`, size: Math.round((4.1 - i * 0.01) * MiB), time: ago((8 + 24 * i) * HOUR) })) }),
  runControlPlaneBackup: () => refuse('The demo has nothing of its own to back up.'),
  audit: (f) => {
    const since = f.since ? Date.parse(f.since) : 0
    const all = audit().filter((e) => (!f.actor || e.actor.includes(f.actor)) && (!f.action || e.action.startsWith(f.action)) && (!f.project || e.project === f.project) && Date.parse(e.at) >= since && (!f.before || e.seq < f.before))
    const limit = f.limit ?? 50
    return { entries: all.slice(0, limit), next: all.length > limit ? all[limit - 1].seq : undefined }
  },
  verifyAudit: () => { const n = audit(); return { ok: true, from: 1, head: n[0].seq, checked: n[0].seq } },
  auditRetention: () => retention,
  setAuditRetention: (d) => { retention = d },
}

let retention = 365
const team = { require_totp: false, updated_at: ago(80 * DAY) }
const links = new Map<string, { url: string; path: string; created_at: string }>()
const logSettings = { retention_days: 7, max_mb: 1024, http_logs: true, servers: nodes.map((n, i) => ({ server: n.id, connected: true, bytes: Math.round((412 - i * 160) * MiB), oldest: ago(7 * DAY), dropped: 0 })) }
function bad<T>(f: () => T): T {
  try { return f() } catch (e) { throw new APIError(e instanceof Error ? e.message : String(e), 400) }
}
