import type {
  AlertChannel, AlertRule, AlertRulePatch, AuditEntry, Backup, BackupRepository, CronJob, CronRun, HostDNS, Incident, LogDrain, NodeSystemDetails, Probe, RegistryLogin, Service, StatusPage, Token, UptimeCheck, UptimeDay, User,
} from '../api'
import { find, timeline } from './sim'
import { DAY, HOUR, MIN, MiB, ago, dice, hex, iso, now } from './time'
import { INES, JONAS, PROD, YOU, key, loads, nodes, projects, services } from './world'

// What the demo keeps besides its services: backups, scheduled jobs, checks,
// people and the rest of Settings.

/* People */

const member = (email: string, role: User['role'], days: number, seen: number, more: Partial<User> = {}): User => ({
  id: `usr_${hex(8, email)}`, email, role, created_at: ago(days * DAY), last_seen_at: ago(seen), all_projects: true, projects: [], has_password: true, must_change_password: false, passkeys: 0, sso: [], totp: true, sign_in_method: 'password', signed_in_at: ago(seen + 3 * HOUR), ...more,
})
export const members: User[] = [
  member(YOU, 'owner', 212, 0, { passkeys: 1, sign_in_method: 'passkey' }),
  member(INES, 'admin', 209, 50 * MIN),
  member(JONAS, 'developer', 174, 6 * MIN),
  member('tara@example.com', 'viewer', 38, 2 * DAY, { all_projects: false, projects: ['statistics'], totp: false }),
]

export const tokens: Token[] = [
  { id: 'tok_1', name: 'GitHub Actions', prefix: 'slip_7f3a', created_at: ago(120 * DAY), last_used_at: ago(3 * HOUR), projects: ['storefront'] },
  { id: 'tok_2', name: 'Nightly report', prefix: 'slip_b20c', created_at: ago(22 * DAY), last_used_at: ago(1 * DAY), read_only: true, expires_at: iso(Date.now() + 68 * DAY) },
  { id: 'tok_3', name: 'Claude Code', prefix: 'slip_91ce', created_at: ago(12 * DAY), last_used_at: ago(20 * MIN), app: true },
  { id: 'tok_4', name: 'Cursor', prefix: 'slip_5d02', created_at: ago(5 * DAY), last_used_at: ago(2 * DAY), app: true, read_only: true, projects: ['storefront'] },
]

/* Backups and drills */

const backupsOf = new Map<string, Backup[]>()
export function backups(s: Service): Backup[] {
  const had = backupsOf.get(key(s))
  if (had) return had
  const out: Backup[] = []
  backupsOf.set(key(s), out)
  const engine = s.database?.engine ?? 'volumes'
  if (!(s.database?.backup || s.volume_backup?.schedule)) return out
  const keep = 7
  const drilled = !!s.database && engine !== 'garage'
  const each = drilled ? 2 : 1
  const days = Math.min(keep, Math.floor((Date.now() - Date.parse(s.created_at)) / DAY))
  let n = Math.max(days, Math.floor((Date.now() - Date.parse(s.created_at)) / DAY)) * each
  const start = s.name === 'shop-db' ? 212 : n
  n = start
  const size = { 'shop-db': 46, 'ghost-db': 11, 'umami-db': 74, uploads: 2310, ghost: 380 }[s.name] ?? 6
  const midnight = new Date().setHours(3, 0, 0, 0) - (new Date().getHours() < 3 ? DAY : 0)
  for (let d = 0; d < days; d++) {
    const at = midnight - d * DAY + 40_000 * dice(s.id, d)
    if (drilled) out.push({ number: n--, kind: 'drill', trigger: 'schedule', status: 'succeeded', engine, key: '', restore_of: n, counts: { objects: s.name === 'umami-db' ? 2 : 5, rows: Math.round(size * 1900 * (1 - d * 0.002)) }, created_at: iso(at + 22 * MIN), finished_at: iso(at + 22 * MIN + 21_000) })
    out.push({
      number: n--, kind: 'backup', trigger: 'schedule', status: 'succeeded', engine, key: `slipway/${s.project}/${s.name}/${iso(at).slice(0, 10)}`, size: Math.round(size * MiB * (1 - d * 0.004)), created_at: iso(at), finished_at: iso(at + 9000 + size * 60),
      ...(engine === 'volumes' || engine === 'garage' ? { format: 'restic' as const, added: Math.round(size * MiB * 0.004 * (0.4 + dice(s.id, d, 'add'))) } : { counts: { objects: s.name === 'umami-db' ? 2 : 5, rows: Math.round(size * 1900 * (1 - d * 0.002)) }, ...(s.name === 'shop-db' && { databases: ['app', 'reports'] }) }),
    })
  }
  return out
}

/* Scheduled jobs */

const fields: [number, number][] = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 6]]
// next are the coming times of a schedule, in a time zone's offset of today.
export function next(schedule: string, timezone: string, count = 5): string[] {
  const short: Record<string, string> = { '@hourly': '0 * * * *', '@daily': '0 0 * * *', '@weekly': '0 0 * * 0', '@monthly': '0 0 1 * *' }
  const parts = (short[schedule.trim()] ?? schedule).trim().split(/\s+/)
  if (parts.length !== 5) throw new Error('a schedule has five parts, such as 0 3 * * *')
  const sets = parts.map((p, i) => {
    const [lo, hi] = fields[i]
    const out = new Set<number>()
    for (const one of p.split(',')) {
      const m = /^(\*|(\d+)(?:-(\d+))?)(?:\/(\d+))?$/.exec(one)
      if (!m) throw new Error(`"${one}" is not part of a schedule`)
      const from = m[2] ? Number(m[2]) : lo, to = m[3] ? Number(m[3]) : m[2] && !m[4] ? from : hi
      if (from < lo || to > (i === 4 ? 7 : hi) || from > to) throw new Error(`"${one}" is out of range`)
      for (let v = from; v <= to; v += Number(m[4] ?? 1) || 1) out.add(i === 4 ? v % 7 : v)
    }
    return out
  })
  const [minutes, hours, days, months, weekdays] = sets
  let off = 0
  try {
    const d = new Date()
    off = Date.parse(d.toLocaleString('en-US', { timeZone: timezone || 'UTC' }) + ' UTC') - Math.floor(d.getTime() / 1000) * 1000
  } catch { throw new Error(`there is no time zone ${timezone}`) }
  const out: string[] = []
  let t = Math.floor((Date.now() + off) / MIN + 1) * MIN
  const end = t + 800 * DAY
  while (out.length < count && t < end) {
    const d = new Date(t)
    // As cron does it: with both a day and a weekday, either will do.
    const day = parts[2] !== '*' && parts[4] !== '*' ? days.has(d.getUTCDate()) || weekdays.has(d.getUTCDay()) : days.has(d.getUTCDate()) && weekdays.has(d.getUTCDay())
    if (!months.has(d.getUTCMonth() + 1) || !day) { t = Math.floor(t / DAY + 1) * DAY; continue }
    if (!hours.has(d.getUTCHours())) { t = Math.floor(t / HOUR + 1) * HOUR; continue }
    if (minutes.has(d.getUTCMinutes())) out.push(iso(t - off))
    t += MIN
  }
  return out
}

const jobs = new Map<string, CronJob[]>()
export const runs = new Map<string, CronRun[]>()
export const runKey = (s: Service, job: string) => `${key(s)}/${job}`
const outputs: Record<string, string> = { 'sync-stock': 'reading stock.csv from the warehouse\n10 products, 3 changed\ndone\n', 'nightly-report': 'orders yesterday: 214\nreturns yesterday: 9\nmail sent to 2 people\n', 'clear-carts': 'removed 31 carts older than 30 days\n' }

function job(s: Service, name: string, schedule: string, command: string, every: number, took: number, broke?: number): CronJob {
  const list: CronRun[] = []
  const last = Math.floor(Date.now() / every) * every - (every >= DAY ? new Date().getTimezoneOffset() * -MIN - 6 * HOUR : 0)
  const from = last > Date.now() ? last - every : last
  for (let i = 0; i < 24; i++) {
    const at = from - i * every
    const bad = i === broke
    list.push({
      number: 900 - i, trigger: 'schedule', attempt: 1, status: bad ? 'failed' : 'succeeded', node_id: s.node_id, scheduled_for: iso(at), created_at: iso(at), started_at: iso(at + 900), finished_at: iso(at + took * 1000 * (0.8 + 0.4 * dice(name, i))), exit_code: bad ? 1 : 0,
      output: bad ? 'reading stock.csv from the warehouse\nError: connect ETIMEDOUT 192.0.2.40:22\n' : outputs[name] ?? 'done\n',
    })
  }
  runs.set(runKey(s, name), list)
  return { name, schedule, timezone: 'Europe/Berlin', command, overlap: 'skip', timeout_seconds: 600, retries: 1, enabled: true, next_runs: next(schedule, 'Europe/Berlin'), last_run: list[0], created_at: s.created_at, updated_at: s.created_at }
}
{
  const api = find('storefront', PROD, 'api')
  jobs.set(key(api), [job(api, 'sync-stock', '*/15 * * * *', 'node jobs/sync-stock.js', 15 * MIN, 6, 9), job(api, 'nightly-report', '0 6 * * *', 'node jobs/report.js --yesterday', DAY, 14), job(api, 'clear-carts', '30 2 * * 0', 'node jobs/clear-carts.js', 7 * DAY, 3)])
}
export function crons(s: Service): CronJob[] {
  const list = jobs.get(key(s)) ?? []
  jobs.set(key(s), list)
  for (const c of list) {
    c.next_runs = c.enabled ? next(c.schedule, c.timezone) : []
    c.last_run = runs.get(runKey(s, c.name))?.[0]
  }
  return list
}
export const setCrons = (s: Service, list: CronJob[]) => jobs.set(key(s), list)

/* Uptime */

const where = (latency: number, i: number) => [...nodes.map((n, j) => ({ location: n.id, name: n.id, ok: true, failing: false, latency_ms: Math.round(latency * (0.9 + 0.2 * j)), at: ago((8 + i * 5 + j * 3) * 1000), status_code: 200, same_server: j === 0 })), { location: 'prb_1', name: 'Helsinki', ok: true, failing: false, latency_ms: Math.round(latency * 1.9), at: ago((14 + i * 4) * 1000), status_code: 200 }]
export function days(c: UptimeCheck): UptimeDay[] {
  const age = Math.min(90, Math.floor((Date.now() - Date.parse(c.created_at)) / DAY))
  return Array.from({ length: age }, (_, i) => {
    const back = age - 1 - i
    const down = c.name.startsWith('blog') && back === 19 ? 420 : dice(c.name, back) > 0.985 ? 60 : 0
    return { check_id: c.id, day: ago(back * DAY).slice(0, 10), up_seconds: 86_400 - down, down_seconds: down, latency_ms: Math.round(c.last_latency_ms * (0.85 + 0.4 * dice(c.id, back))) }
  })
}
let checkId = 0
export function check(project: string, target: string, latency: number, more: Partial<UptimeCheck> = {}): UptimeCheck {
  const c: UptimeCheck = {
    id: ++checkId, project, auto: false, name: target.replace(/^https?:\/\//, '').replace(/\/$/, ''), kind: 'http', target, expected_status: 200, interval_seconds: 60, timeout_seconds: 10, enabled: true, status: 'up', status_since: ago(60 * DAY), last_checked_at: ago(9000), last_latency_ms: latency,
    cert_expires_at: iso(Date.now() + 61 * DAY), created_at: ago(120 * DAY), uptime: { '1d': 1, '7d': 1, '30d': 1, '90d': 1 }, locations: where(latency, checkId), ...more,
  }
  const all = days(c)
  const share = (n: number) => { const l = all.slice(-n); return l.length ? 1 - l.reduce((x, d) => x + d.down_seconds, 0) / (l.length * 86_400) : 1 }
  c.uptime = { '1d': share(1), '7d': share(7), '30d': share(30), '90d': share(90) }
  return c
}
export const auto = (s: Service, host: string) => check(s.project, `https://${host}/`, 38 + Math.round((loads.get(key(s))?.ms ?? 20) * 1.1), { auto: true, environment: s.environment, service: s.name, domain: host, created_at: s.created_at })
export const checks: UptimeCheck[] = [
  ...services.filter((s) => s.environment === PROD).flatMap((s) => s.domains.map((d) => auto(s, d.host))),
  check('storefront', 'https://shop.example.com/checkout', 74, { name: 'Checkout', kind: 'keyword', keyword: 'Pay now' }),
]
checks.find((c) => c.name === 'blog.example.com')!.status_since = ago(19 * DAY)
export const probes: Probe[] = [{ id: 'prb_1', name: 'Helsinki', prefix: 'slprb_41d', created_at: ago(88 * DAY), last_seen_at: ago(12_000), last_address: '198.51.100.24' }]
const checkOf = (name: string) => checks.find((c) => c.name === name)!.id
export const statusPages: StatusPage[] = [{
  id: 1, slug: 'acme', title: 'Acme status', description: 'How the shop and the blog are doing.', domain: 'status.example.com', accent: '#0d9488', created_at: ago(80 * DAY), updated_at: ago(30 * DAY),
  groups: [{ name: 'Shop', components: [{ check_id: checkOf('shop.example.com'), name: 'Website' }, { check_id: checkOf('Checkout'), name: 'Checkout' }, { check_id: checkOf('api.example.com'), name: 'API' }] }, { name: 'Other', components: [{ check_id: checkOf('blog.example.com'), name: 'Blog' }] }],
}]
export const incidents: Incident[] = [{
  id: 1, check_id: checkOf('blog.example.com'), title: 'blog.example.com is down', status: 'resolved', impact: 'major', auto: true, started_at: ago(19 * DAY), resolved_at: ago(19 * DAY - 7 * MIN),
  updates: [{ id: 2, status: 'resolved', message: 'It answers again, after 7 minutes.', created_at: ago(19 * DAY - 7 * MIN) }, { id: 1, status: 'investigating', message: 'The blog does not answer. We are looking into it.', created_at: ago(19 * DAY) }],
}]

/* Alerts */

const period = (s: number) => (s % 3600 === 0 ? `${s / 3600} hour${s === 3600 ? '' : 's'}` : s % 60 === 0 ? `${s / 60} minute${s === 60 ? '' : 's'}` : `${s} seconds`)
const longer = (s?: number) => (s ? ` for ${period(s)}` : '')
type Rule = Pick<AlertRule, 'id' | 'name' | 'scope' | 'unit' | 'threshold' | 'for_seconds'> & { say: (n: number, s: number) => string }
const rule = (id: string, name: string, say: Rule['say'], more: Partial<Rule> = {}): Rule => ({ id, name, scope: 'project', say, ...more })
const rules: Rule[] = [
  rule('service_down', 'Service down', (_, s) => `A service's container has stopped or failed${longer(s)}.`, { for_seconds: 60 }),
  rule('deploy_failed', 'Deploy failed', () => "A service's newest build or deploy failed, until one succeeds."),
  rule('restart_loop', 'Restart loop', (n, s) => `A container restarted ${n} or more times in ${period(s)}.`, { unit: 'restarts', threshold: 3, for_seconds: 600 }),
  rule('node_offline', 'Server offline', (_, s) => `A server's agent has not been connected${longer(s)}.`, { scope: 'server', for_seconds: 60 }),
  rule('disk_full', 'Disk almost full', (n, s) => `A server's disk is more than ${n}% full${longer(s)}.`, { scope: 'server', unit: 'percent', threshold: 90, for_seconds: 0 }),
  rule('clock_off', 'Wrong clock', (_, s) => `A server's clock is more than 1 minute off${longer(s)}.`, { scope: 'server', for_seconds: 600 }),
  rule('memory_high', 'Memory near limit', (n, s) => `A service uses more than ${n}% of its memory limit${longer(s)}.`, { unit: 'percent', threshold: 90, for_seconds: 0 }),
  rule('cpu_high', 'CPU high', (n, s) => `A service uses more than ${n}% of its CPU${longer(s)}: of its limit, or of its server's CPUs if it has none.`, { unit: 'percent', threshold: 90, for_seconds: 600 }),
  rule('out_of_memory', 'Out of memory', () => 'A service, or part of it, ran out of memory and was stopped. The alert ends after 30 minutes without it happening again.'),
  rule('not_answering', 'Not answering', () => 'A service with a domain or a health check page stopped answering, or was restarted for that. The alert ends after 30 minutes without it happening again.'),
  rule('error_rate', 'Many requests fail', (n, s) => `A service answered more than ${n}% of its requests with an error of its own (status 500 to 599) over ${period(s)}, and at least 20 requests came in.`, { unit: 'percent', threshold: 5, for_seconds: 300 }),
  rule('backup_failed', 'Backup failed', () => "The newest backup of a database, or of a service's volumes, failed, until one succeeds."),
  rule('control_plane_backup', 'Control-plane backup failed', () => 'The newest backup of Slipway itself failed, or none was made for 48 hours, until one succeeds.', { scope: 'server' }),
  rule('image_holes', 'Critical hole in an image', () => 'The image a service runs has a critical known hole that has a fix, until a newer version is deployed or the hole is accepted. Only while images are scanned.'),
  rule('secrets_stale', 'Secrets out of date', (_, s) => `An environment's secrets could not be read from Infisical for ${period(s)}. Its services keep the last values.`, { for_seconds: 1800 }),
  rule('no_second_copy', 'Database without its second copy', (_, s) => `A database that has a second copy on another server would not have survived the loss of a server for ${period(s)}.`, { for_seconds: 300 }),
  rule('cron_failed', 'Cron job failed', () => "A cron job's newest run failed or timed out, and has no retries left, until a run succeeds."),
  rule('cron_skipped', 'Cron run skipped or missed', () => "A cron job's newest run was skipped because the last one still ran, or missed, until a run finishes."),
  rule('uptime_down', 'Site down', (_, s) => `An uptime check failed twice in a row from most of the places that run it${s ? `, and has been down for ${period(s)}` : ''}.`, { for_seconds: 0 }),
  rule('cert_expiring', 'Certificate expiring', (n) => `A site's TLS certificate expires within ${n} day${n === 1 ? '' : 's'}, or has expired.`, { unit: 'days', threshold: 14 }),
  rule('drill_failed', 'Restore drill failed', () => "A database's newest restore drill failed, until one passes."),
  rule('pitr_behind', 'Point-in-time recovery behind', (_, s) => `A database's write-ahead log has waited ${period(s)} to reach the bucket, or its newest base backup failed.`, { for_seconds: 900 }),
  rule('update_available', 'New version of Slipway', () => 'A newer Slipway is out. One message for each version, which says whether it fixes a security problem. Not sent to PagerDuty.', { scope: 'server' }),
]
const patches = new Map<string, AlertRulePatch>([['storefront/cpu_high', { threshold: 85 }], ['blog/cron_skipped', { enabled: false }]])
export const patchRule = (id: string, p: AlertRulePatch | null, project = '') => { if (p) patches.set(`${project}/${id}`, { ...patches.get(`${project}/${id}`), ...p }); else patches.delete(`${project}/${id}`) }
export const rulesOf = (project = ''): AlertRule[] => rules.filter((r) => !project || r.scope === 'project').map(({ say, ...r }) => {
  const all = patches.get(`/${r.id}`), own = project ? patches.get(`${project}/${r.id}`) : undefined
  const value = <K extends keyof AlertRulePatch>(k: K, def: AlertRulePatch[K]) => own?.[k] != null ? [own[k], 'project'] as const : all?.[k] != null ? [all[k], 'global'] as const : [def, 'default'] as const
  const [enabled, enabled_from] = value('enabled', true)
  const [threshold, threshold_from] = value('threshold', r.threshold)
  const [for_seconds, for_from] = value('for_seconds', r.for_seconds)
  return {
    ...r, enabled: !!enabled, enabled_from, description: say(threshold ?? 0, for_seconds ?? 0),
    ...(r.threshold !== undefined && { threshold: threshold!, threshold_from }), ...(r.for_seconds !== undefined && { for_seconds: for_seconds!, for_from }),
  }
})

export const channels: AlertChannel[] = [
  { id: 'chn_1', kind: 'slack', name: '#shop-alerts', url: 'https://hooks.slack.com/…', rules: null, created_at: ago(150 * DAY), last_sent_at: ago(27 * MIN) },
  { id: 'chn_2', kind: 'email', name: 'On call', url: '', recipients: [YOU, INES], rules: ['service_down', 'node_offline', 'uptime_down', 'backup_failed'], created_at: ago(150 * DAY), last_sent_at: ago(19 * DAY) },
]

/* Servers, names and the rest */

export const systems = new Map<string, NodeSystemDetails>(nodes.map((n) => [n.id, {
  ...n.system!, packages: n.id === 'fra-1' ? [] : [
    { name: 'openssl', from: '3.0.13-0ubuntu3.6', to: '3.0.13-0ubuntu3.7', security: true, docker: false }, { name: 'libssl3t64', from: '3.0.13-0ubuntu3.6', to: '3.0.13-0ubuntu3.7', security: true, docker: false },
    ...['curl', 'libcurl4t64', 'python3.12', 'tzdata', 'vim-common'].map((name, i) => ({ name, from: `${8 - i}.5.0-2ubuntu10.${i + 4}`, to: `${8 - i}.5.0-2ubuntu10.${i + 6}`, security: false, docker: false })),
  ],
}]))

export const hosts = (project?: string): HostDNS[] => services.filter((s) => !project || s.project === project).flatMap((s) => s.domains.map((d): HostDNS => ({
  host: d.host, project: s.project, environment: s.environment, service: s.name, proxied: !!d.proxied, zone: 'example.com', state: 'managed', records: [`A ${s.node_id === 'fra-1' ? '203.0.113.10' : '203.0.113.20'}`],
})))

export const registries: RegistryLogin[] = [{ id: 'reg_1', address: 'ghcr.io/acme', username: 'acme-deploys', services: 0, created_at: ago(90 * DAY), updated_at: ago(90 * DAY) }]
export const repositories: BackupRepository[] = [['uploads', 'storefront'], ['ghost', 'blog']].map(([service, project], i) => ({ id: `rep_${i + 1}`, project, environment: PROD, service, address: `s3:https://s3.example.net/acme-backups/slipway/${project}/${service}`, created_at: ago((12 + i * 120) * DAY), checked_at: ago((2 + i) * DAY) }))
export const drains: LogDrain[] = []

/* The audit log */

const done: Record<string, string> = { deploy: 'service.redeploy', rollback: 'service.rollback', change: 'service.settings.set', restore: 'backup.restore', action: 'service.shell' }
const signIns: AuditEntry[] = [[YOU, 4 * MIN], [JONAS, 41 * MIN], [INES, 3 * HOUR], [JONAS, 1 * DAY + HOUR], [YOU, 1 * DAY + 3 * HOUR], [INES, 2 * DAY + 2 * HOUR]].map(([actor, back]) => ({
  seq: 0, at: ago(back as number), actor_kind: 'user', actor: actor as string, action: 'auth.login', status: 200, hash: '', address: actor === JONAS ? '198.51.100.61' : '198.51.100.18',
}))
export const written: AuditEntry[] = []
export const wrote = (action: string, project?: string, environment?: string, target?: string) => written.unshift({ seq: 0, at: now(), actor_kind: 'user', actor: YOU, action, project, environment, target, status: 200, hash: '', address: '198.51.100.18' })
export function audit(): AuditEntry[] {
  const from = timeline((x) => projects.some((p) => p.name === x.project)).filter((e) => done[e.kind] && !(e.kind === 'deploy' && e.actor === YOU && Date.parse(e.at) > opened)).map((e): AuditEntry => ({
    seq: 0, at: e.at, actor_kind: e.actor === 'slipd' ? 'system' : 'user', actor: e.actor ?? 'slipd', action: e.changes?.some((c) => c.includes('variable')) ? 'service.env.set' : done[e.kind], project: e.project, environment: e.environment, target: e.service, status: 200, hash: '',
    address: e.actor === 'slipd' ? undefined : e.actor === JONAS ? '198.51.100.61' : '198.51.100.18',
  }))
  const all = [...written, ...signIns, ...from].sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
  return all.map((e, i) => ({ ...e, seq: 4000 + all.length - i, hash: hex(64, e.at, e.action, e.target ?? '') }))
}
const opened = Date.now()
