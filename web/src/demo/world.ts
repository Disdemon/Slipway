import type { Build, Database, Deploy, DeploySummary, Domain, Engine, FoundSite, Node, Project, Service, Spec, Trouble } from '../api'
import { DAY, GiB, HOUR, MIN, MiB, ago, dice, hex, iso, now, pick } from './time'

// The demo's made-up company: a shop, its blog and its statistics, on two
// servers. Everything is on example.com, and nobody in it exists.

export const YOU = 'you@example.com'
export const JONAS = 'jonas@example.com'
export const INES = 'ines@example.com'

export const PROD = 'production'
export const keyOf = (project: string, env: string, name: string) => `${project}/${env || PROD}/${name}`
export const key = (s: Service) => keyOf(s.project, s.environment, s.name)

// Load is how busy a service is when the day is at its busiest: percent of a
// core and bytes of each copy, requests a minute, and milliseconds to answer.
export type Load = { cpu: number; memory: number; requests: number; ms: number }

export const services: Service[] = []
export const deploys = new Map<string, Deploy[]>()
export const builds = new Map<string, Build[]>()
export const loads = new Map<string, Load>()
// actors names who made which deploy.
export const actors = new Map<string, string>()

export const engineSpecs: Record<Engine, { image: string; version: string; port: number; path: string; env: Record<string, string>; secrets: string[] }> = {
  postgres: { image: 'postgres:', version: '17', port: 5432, path: '/var/lib/postgresql/data', env: { POSTGRES_USER: 'app', POSTGRES_DB: 'app' }, secrets: ['POSTGRES_PASSWORD'] },
  mysql: { image: 'mysql:', version: '8.4', port: 3306, path: '/var/lib/mysql', env: { MYSQL_USER: 'app', MYSQL_DATABASE: 'app' }, secrets: ['MYSQL_PASSWORD', 'MYSQL_ROOT_PASSWORD'] },
  mariadb: { image: 'mariadb:', version: '11.8', port: 3306, path: '/var/lib/mysql', env: { MARIADB_USER: 'app', MARIADB_DATABASE: 'app' }, secrets: ['MARIADB_PASSWORD', 'MARIADB_ROOT_PASSWORD'] },
  mongodb: { image: 'mongo:', version: '8.0', port: 27017, path: '/data/db', env: { MONGO_INITDB_ROOT_USERNAME: 'app', MONGO_INITDB_DATABASE: 'app' }, secrets: ['MONGO_INITDB_ROOT_PASSWORD', 'MONGO_REPLICA_KEY'] },
  redis: { image: 'redis:', version: '7.4', port: 6379, path: '/data', env: {}, secrets: ['REDIS_PASSWORD'] },
  garage: { image: 'dxflrs/garage:v', version: '2.6.0', port: 3900, path: '/var/lib/garage', env: { GARAGE_DEFAULT_BUCKET: 'files', AWS_REGION: 'us-east-1' }, secrets: ['GARAGE_DEFAULT_ACCESS_KEY', 'GARAGE_DEFAULT_SECRET_KEY', 'GARAGE_RPC_SECRET'] },
}

// databaseSpec is what DokForge makes of "a Postgres, please".
export function databaseSpec(name: string, d: Database): { spec: Spec; secrets: string[] } {
  const e = engineSpecs[d.engine]
  return { spec: { name, image: e.image + (d.version || e.version), env: { ...e.env }, volumes: [{ name: `${name}-data`, path: e.path }] }, secrets: e.secrets }
}

export type Make = {
  project: string
  env?: string
  name: string
  node?: string
  // code is a repository of github.com/acme it is built from.
  code?: string
  image?: string
  database?: Database
  port?: number
  vars?: Record<string, string>
  secrets?: string[]
  domains?: Domain[]
  spec?: Partial<Spec>
  load: Load
  // history is how many deploys there were, each some hours after the other,
  // and last how long ago the newest was.
  history?: { count: number; every: number; last: number; titles?: string[] }
  // site is the website its builds come to, if it is only files.
  site?: FoundSite
  more?: Partial<Service>
}

export const imageOf = (s: Pick<Service, 'project' | 'name'>, commit: string) => `fra-1.internal:5000/${s.project}/${s.name}:${commit.slice(0, 12)}`

export function make(m: Make): Service {
  const env = m.env ?? PROD
  const k = keyOf(m.project, env, m.name)
  const h = m.history ?? { count: 1, every: 24, last: 20 * 24 }
  const base = m.database ? databaseSpec(m.name, m.database) : { spec: { name: m.name, image: m.image ?? '' }, secrets: [] }
  const spec: Spec = { ...base.spec, ...m.spec, env: { ...base.spec.env, ...m.vars } }
  if (m.port && !spec.health) spec.health = { path: '/healthz', port: m.port }
  const list: Deploy[] = []
  const made: Build[] = []
  let at = Date.now() - h.last * HOUR
  for (let n = h.count; n >= 1; n--) {
    // Some come soon after another, most a while later.
    if (n < h.count) at -= h.every * HOUR * (0.2 + 1.6 * dice(k, n, 'at'))
    const commit = hex(40, k, n)
    const d: Deploy = { number: n, status: 'succeeded', spec, created_at: iso(at), finished_at: iso(at + 9000 + 14_000 * dice(k, n)), changes: [] }
    actors.set(`${k}#${n}`, pick([YOU, JONAS, INES], k, n, 'who'))
    if (m.code) {
      const took = 38_000 + 50_000 * dice(k, n, 'build')
      const title = h.titles?.[(h.count - n) % h.titles.length]
      d.spec = { ...spec, image: imageOf(m, commit) }
      made.push({
        number: n, status: 'succeeded', commit, title, trigger: n === 1 ? 'manual' : 'push', source: { repository: `https://github.com/acme/${m.code}`, branch: env === 'staging' ? 'develop' : 'main' },
        image: d.spec.image, deploy: n, log_size: 0, created_at: iso(at - took - 2000), started_at: iso(at - took), finished_at: iso(at), site: m.site,
      })
    }
    d.changes = n === 1 ? ['created'] : m.code ? [`image ${hex(12, k, n - 1)} → ${commit.slice(0, 12)}`] : []
    if (n > 1 && !m.code) d.message = 'redeploy'
    list.push(d)
  }
  const s: Service = {
    id: `svc_${hex(12, k)}`, project: m.project, environment: env, name: m.name, spec: list[0].spec, secret_keys: [...base.secrets, ...(m.secrets ?? [])].sort(),
    domains: m.domains ?? [], deploy: { number: h.count, status: 'succeeded' }, build: made[0] ? summaryOf(made[0]) : { number: 0 },
    ...(m.code && { git: { repository: `https://github.com/acme/${m.code}`, branch: env === 'staging' ? 'develop' : 'main', builder: 'railpack' as const } }),
    ...(m.database && { database: m.database }),
    node_id: m.node ?? 'fra-1', review_changes: true, replicas: 1, created_at: list[list.length - 1].created_at, updated_at: list[0].created_at,
    status: { state: 'running', current: true, container_id: hex(12, k, 'c') }, ...m.more,
  }
  if (s.replicas > 1) s.replica_status = copies(s, s.replicas)
  services.push(s)
  deploys.set(k, list)
  if (m.code) builds.set(k, made)
  loads.set(k, m.load)
  return s
}

export const summaryOf = (b: Build) => ({ number: b.number, status: b.status, commit: b.commit, message: b.message, progress: b.progress, site: b.site })
export const deployOf = (d: Deploy): DeploySummary => ({ number: d.number, status: d.status, message: d.message, rollback_of: d.rollback_of, automatic: d.automatic, scan: d.scan })

// copies are a service's replicas, one on each server in turn.
export function copies(s: Service, n: number): Service['replica_status'] {
  return Array.from({ length: n }, (_, i) => ({ ordinal: i + 1, node_id: nodes[i % nodes.length].id, workload: `${s.id}-${i + 1}`, status: { state: 'running', current: true, container_id: hex(12, s.id, i) } }))
}

export const nodes: Node[] = [
  { id: 'fra-1', cpus: 4, memory: 8, disk: 160, used: 0.44, age: 212, builder: true },
  { id: 'fra-2', cpus: 4, memory: 8, disk: 160, used: 0.31, age: 96, builder: false },
  { id: 'nbg-1', cpus: 2, memory: 4, disk: 40, used: 0.22, age: 41, builder: false },
].map((n, i) => ({
  id: n.id, hostname: n.id, os: 'linux', arch: 'amd64', agent_version: 'v0.6.0', enrolled_at: ago(n.age * DAY), generation: 240 + i, connected: true, last_seen: now(),
  proxy: { state: 'running' }, ...(n.builder && { builder: { cpu_millis: 2000, memory_bytes: 4 * GiB } }),
  last_cleanup: { at: ago(9 * HOUR), bytes_freed: Math.round((1.8 - i * 0.7) * GiB), images_removed: 11 - i * 5, trigger: 'daily' },
  capacity: {
    cpus: n.cpus, cpu_percent: 21 - 6 * i, cpu_reserved_millis: 0, memory_total: n.memory * GiB, memory_used: Math.round(n.memory * GiB * (0.58 - i * 0.14)), memory_for_apps: Math.round(n.memory * GiB * 0.87),
    memory_reserved: 0, memory_limits: (4 - i) * GiB, services: 0, unlimited: 0, disk_total: n.disk * GiB, disk_used: Math.round(n.disk * GiB * n.used),
  },
  system: {
    name: 'Ubuntu 24.04.3 LTS', kernel: '6.8.0-90-generic', booted_at: ago((24 - i * 9) * DAY), checked_at: ago(3 * HOUR + i * 20 * MIN), updates: i === 1 ? 7 : 0, security: i === 1 ? 2 : 0, docker: 0,
    restart_required: false, automatic: !i, control_plane: !i, installing: false,
  },
}))

export const projects: Project[] = [
  {
    id: 'prj_shop', name: 'storefront', created_at: ago(212 * DAY),
    environments: [
      { name: PROD, created_at: ago(212 * DAY), review_changes: true },
      { name: 'staging', created_at: ago(190 * DAY), review_changes: true },
      {
        name: 'pr-42', created_at: ago(5 * HOUR), review_changes: true,
        preview: { kind: 'pull_request', pr: 42, title: 'Gift cards at the checkout', author: 'jonas', branch: 'gift-cards', commit: hex(40, 'pr-42'), project: 'storefront', environment: 'pr-42', repository: 'https://github.com/acme/storefront', url: 'https://github.com/acme/storefront/pull/42', created_at: ago(5 * HOUR), updated_at: ago(70 * MIN), expires_at: iso(Date.now() + 3 * DAY) },
      },
    ],
    previews: { base: 'staging', domain: 'preview.example.com', max: 5, ttl_seconds: 3 * 86400, sleep_after_minutes: 30 },
  },
  { id: 'prj_blog', name: 'blog', created_at: ago(140 * DAY), environments: [{ name: PROD, created_at: ago(140 * DAY), review_changes: true }] },
  { id: 'prj_stat', name: 'statistics', created_at: ago(61 * DAY), environments: [{ name: PROD, created_at: ago(61 * DAY), review_changes: true }] },
]

const storefrontWork = [
  'Show the delivery date in the cart', 'Load product pictures as they come into view', 'Let people save their address', 'Fix the total when a coupon is removed', 'Say when something is back in stock',
  'Update dependencies', 'Make the search forgive typos', 'Keep the filter when going back', 'Add size charts', 'Fix the menu on small phones',
]
const apiWork = [
  'Answer stock questions from the cache', 'Refuse orders without an address', 'Log how long payments take', 'Page through long order lists', 'Fix rounding of tax per line',
  'Update dependencies', 'Add an endpoint for gift cards', 'Try the payment service twice before giving up',
]
const workerWork = ['Send order mails in batches', 'Skip mails to closed accounts', 'Write one log line for each batch', 'Update dependencies', 'Make invoices as PDF']

const shopDB = '${{shop-db.DATABASE_URL}}'
const cache = '${{cache.REDIS_URL}}'
const files = Object.fromEntries(['AWS_ENDPOINT_URL_S3', 'AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY', 'AWS_REGION', 'S3_BUCKET'].map((k) => [k, `\${{uploads.${k}}}`]))

// The batch size the worker cannot hold in its memory: the problem the demo
// starts with. Whoever puts it back, by hand or with the plan, ends it.
export const BATCH = 'MAIL_BATCH_SIZE'
export const tooMuch = (s: Service) => s.name === 'worker' && (115 + 0.058 * Number(s.spec.env?.[BATCH] ?? 0)) * MiB > (s.spec.memory_bytes || Infinity)
export const crash = (s: Service, at = Date.now()): Trouble => ({
  kind: 'crash_loop', ongoing: true, at: iso(at), text: `It keeps running out of memory. Its limit is ${Math.round((s.spec.memory_bytes ?? 0) / MiB)} MiB. DokForge stops it and tries again every 5 minutes.`,
})
export const BROKE_AT = Date.now() - 34 * MIN
// spells are when it crashed, so that its logs and charts agree.
export const spells: { from: number; to?: number }[] = [{ from: BROKE_AT + 20_000 }]
export const crashing = (s: Service, at: number) => s.name === 'worker' && s.environment === PROD && spells.some((x) => at >= x.from && (!x.to || at < x.to))

function shop() {
  const project = 'storefront'
  make({
    project, name: 'web', code: 'storefront', port: 3000, domains: [{ host: 'shop.example.com', port: 3000, rules: { headers: [{ action: 'set', name: 'X-Frame-Options', value: 'DENY' }] } }, { host: 'www.example.com', port: 3000, rules: { redirects: [{ to: 'https://shop.example.com', status: 301 }] } }],
    vars: { NODE_ENV: 'production', API_URL: 'http://${{api.DOKFORGE_PRIVATE_HOST}}:4000', PUBLIC_NAME: '${{shared.SHOP_NAME}}' }, secrets: ['SESSION_SECRET'],
    spec: { memory_bytes: 512 * MiB, cpu_millis: 1000, trace: { every: 16 } }, load: { cpu: 34, memory: 236 * MiB, requests: 460, ms: 46 }, history: { count: 57, every: 31, last: 3.2, titles: storefrontWork },
    more: { replicas: 3, autoscale: { min: 2, max: 6, cpu_percent: 70 }, autoscale_status: { replicas: 3, wanted: 3, cpu_percent: 41, measured_at: ago(40_000) }, build_vars: { PUBLIC_NAME: 'build' } },
  })
  make({
    project, name: 'api', code: 'shop-api', port: 4000, domains: [{ host: 'api.example.com', port: 4000 }],
    vars: { LOG_LEVEL: 'info', DATABASE_URL: shopDB, REDIS_URL: cache, ...files }, secrets: ['JWT_SECRET', 'PAYMENT_KEY'],
    spec: { memory_bytes: 768 * MiB, pre_deploy: { command: 'npm run migrate' }, trace: { every: 16 } }, load: { cpu: 27, memory: 318 * MiB, requests: 720, ms: 21 }, history: { count: 41, every: 44, last: 26, titles: apiWork },
    more: { replicas: 2 },
  })
  const worker = make({
    project, name: 'worker', node: 'fra-2', code: 'shop-worker', vars: { DATABASE_URL: shopDB, REDIS_URL: cache, [BATCH]: '50', MAIL_FROM: 'Acme Shop <orders@example.com>' }, secrets: ['SMTP_PASSWORD'],
    spec: { memory_bytes: 256 * MiB }, load: { cpu: 12, memory: 118 * MiB, requests: 0, ms: 0 }, history: { count: 18, every: 80, last: 52, titles: workerWork },
  })
  // Half an hour ago somebody made the batches a hundred times larger.
  const list = deploys.get(key(worker))!
  worker.spec = { ...worker.spec, env: { ...worker.spec.env, [BATCH]: '5000' } }
  list.unshift({ number: 19, status: 'succeeded', spec: worker.spec, created_at: iso(BROKE_AT), finished_at: iso(BROKE_AT + 11_000), changes: [`set variable ${BATCH}`] })
  actors.set(`${key(worker)}#19`, JONAS)
  Object.assign(worker, { deploy: deployOf(list[0]), updated_at: list[0].created_at, status: { ...worker.status!, state: 'starting', trouble: crash(worker, Date.now() - 2 * MIN) } })
  // An earlier version of api never answered, so the one before it stayed.
  const api = deploys.get(keyOf(project, PROD, 'api'))!
  const bad = api.find((d) => d.number === 37)!, back = api.find((d) => d.number === 38)!, good = api.find((d) => d.number === 36)!
  Object.assign(bad, { status: 'failed', message: 'GET /healthz answered 500 for 60 seconds', has_output: true })
  Object.assign(back, { rollback_of: 36, automatic: true, spec: good.spec, changes: [], created_at: bad.finished_at, finished_at: iso(Date.parse(bad.finished_at!) + 6000), message: 'Deploy #37 did not become healthy' })
  builds.set(key(services[1]), builds.get(key(services[1]))!.filter((b) => b.deploy !== 38))

  make({
    project, name: 'shop-db', node: 'fra-1', database: { engine: 'postgres', version: '17', backup: 'daily', keep: 7 }, load: { cpu: 18, memory: 410 * MiB, requests: 0, ms: 0 }, spec: { memory_bytes: 1 * GiB }, history: { count: 3, every: 24 * 40, last: 24 * 31 },
    more: { query_stats: true, pitr: { keep: 7 }, drill: { schedule: 'daily' }, last_drill: { number: 212, status: 'succeeded', finished_at: ago(7 * HOUR), backup: 211, verified: ago(7 * HOUR) } },
  })
  make({
    project, name: 'help', node: 'nbg-1', code: 'help-pages', port: 80, domains: [{ host: 'help.example.com' }], site: { framework: 'astro', folder: '/app/dist', assets: '_astro', index: true },
    spec: { health: {} }, load: { cpu: 1, memory: 34 * MiB, requests: 52, ms: 6 }, history: { count: 12, every: 24 * 6, last: 24 * 4, titles: ['Say how to return an order', 'Add a page about sizes', 'Fix a broken link', 'Update delivery times'] },
  })
  make({ project, name: 'cache', node: 'fra-1', database: { engine: 'redis', version: '7.4' }, load: { cpu: 5, memory: 62 * MiB, requests: 0, ms: 0 }, spec: { memory_bytes: 256 * MiB }, history: { count: 2, every: 24 * 60, last: 24 * 70 } })
  make({ project, name: 'uploads', node: 'fra-2', database: { engine: 'garage', version: '2.6.0', backup: 'daily', keep: 7 }, load: { cpu: 3, memory: 74 * MiB, requests: 38, ms: 9 }, history: { count: 1, every: 24, last: 24 * 12 }, domains: [{ host: 'files.example.com', port: 3900 }] })

  const env = 'staging'
  const asleep = { state: 'asleep', current: true, sleep: { asleep_since: ago(4 * HOUR), wake_ms: 1900 } }
  make({ project, env, name: 'web', node: 'fra-2', code: 'storefront', port: 3000, domains: [{ host: 'staging.shop.example.com', port: 3000, rules: { basic_auth: [{ username: 'acme', password_set: true }] } }], vars: { NODE_ENV: 'production', API_URL: 'http://${{api.DOKFORGE_PRIVATE_HOST}}:4000', PUBLIC_NAME: '${{shared.SHOP_NAME}}' }, secrets: ['SESSION_SECRET'], spec: { memory_bytes: 512 * MiB }, load: { cpu: 2, memory: 180 * MiB, requests: 3, ms: 60 }, history: { count: 88, every: 19, last: 5, titles: storefrontWork }, more: { sleep_after_minutes: 60, status: asleep } })
  make({ project, env, name: 'api', node: 'fra-2', code: 'shop-api', port: 4000, vars: { LOG_LEVEL: 'debug', DATABASE_URL: shopDB, REDIS_URL: cache }, secrets: ['JWT_SECRET', 'PAYMENT_KEY'], spec: { memory_bytes: 512 * MiB }, load: { cpu: 3, memory: 190 * MiB, requests: 0, ms: 0 }, history: { count: 63, every: 28, last: 9, titles: apiWork } })
  make({ project, env, name: 'shop-db', node: 'fra-2', database: { engine: 'postgres', version: '17' }, load: { cpu: 2, memory: 96 * MiB, requests: 0, ms: 0 } })
  make({ project, env, name: 'cache', node: 'fra-2', database: { engine: 'redis', version: '7.4' }, load: { cpu: 1, memory: 12 * MiB, requests: 0, ms: 0 } })

  const pr = { preview: true, sleep_after_minutes: 30 }
  const fresh = { count: 3, every: 1.6, last: 1.2, titles: ['Check the balance of a gift card', 'Buy a gift card', 'Gift cards at the checkout'] }
  make({ project, env: 'pr-42', name: 'web', node: 'fra-2', code: 'storefront', port: 3000, domains: [{ host: 'web-pr-42.preview.example.com', port: 3000 }], vars: { NODE_ENV: 'production', API_URL: 'http://${{api.DOKFORGE_PRIVATE_HOST}}:4000' }, load: { cpu: 3, memory: 170 * MiB, requests: 6, ms: 70 }, history: fresh, more: pr })
  make({ project, env: 'pr-42', name: 'api', node: 'fra-2', code: 'shop-api', port: 4000, vars: { DATABASE_URL: shopDB }, load: { cpu: 2, memory: 160 * MiB, requests: 0, ms: 0 }, history: { count: 1, every: 1, last: 5, titles: apiWork }, more: pr })
  make({ project, env: 'pr-42', name: 'shop-db', node: 'fra-2', database: { engine: 'postgres', version: '17' }, load: { cpu: 1, memory: 60 * MiB, requests: 0, ms: 0 }, history: { count: 1, every: 1, last: 5 }, more: { preview: true } })
}

function others() {
  make({
    project: 'blog', name: 'ghost', node: 'fra-2', image: 'ghost:6.84.0-alpine', domains: [{ host: 'blog.example.com', port: 2368 }], secrets: [],
    vars: { url: '${{ghost.DOKFORGE_PUBLIC_URL}}', database__client: 'mysql', database__connection__host: '${{ghost-db.DOKFORGE_PRIVATE_HOST}}', database__connection__user: '${{ghost-db.MYSQL_USER}}', database__connection__password: '${{ghost-db.MYSQL_PASSWORD}}', database__connection__database: '${{ghost-db.MYSQL_DATABASE}}' },
    spec: { volumes: [{ name: 'ghost-content', path: '/var/lib/ghost/content' }], memory_bytes: 512 * MiB }, load: { cpu: 7, memory: 214 * MiB, requests: 34, ms: 88 }, history: { count: 9, every: 24 * 15, last: 24 * 13 },
    more: { stack: 'ghost', volume_backup: { schedule: 'daily', keep: 7 } },
  })
  make({ project: 'blog', name: 'ghost-db', node: 'fra-2', database: { engine: 'mysql', version: '8.4', backup: 'daily', keep: 7 }, load: { cpu: 4, memory: 388 * MiB, requests: 0, ms: 0 }, history: { count: 1, every: 1, last: 24 * 139 }, more: { stack: 'ghost' } })
  make({
    project: 'statistics', name: 'umami', node: 'fra-1', image: 'ghcr.io/umami-software/umami:3.5.1', port: 3000, domains: [{ host: 'stats.example.com', port: 3000 }], vars: { DATABASE_URL: '${{umami-db.DATABASE_URL}}' }, secrets: ['APP_SECRET'],
    spec: { health: { path: '/api/heartbeat', port: 3000 }, memory_bytes: 512 * MiB }, load: { cpu: 6, memory: 168 * MiB, requests: 190, ms: 14 }, history: { count: 4, every: 24 * 14, last: 24 * 9 }, more: { stack: 'umami' },
  })
  make({ project: 'statistics', name: 'umami-db', node: 'fra-1', database: { engine: 'postgres', version: '17', backup: 'daily', keep: 7 }, load: { cpu: 3, memory: 132 * MiB, requests: 0, ms: 0 }, history: { count: 1, every: 1, last: 24 * 61 }, more: { stack: 'umami', failover: { stage: 'on', since: ago(18 * DAY), copies: [{ n: 1, node_id: 'fra-1' }, { n: 2, node_id: 'fra-2' }], keepers: nodes.map((x, i) => ({ n: i + 1, node_id: x.id })) } } })
}

shop()
others()
