import type { EnvLinks, EnvMetrics, EnvTraffic, Metrics, MetricsRange, ProjectRequests, Requests, Service, Traffic, TrafficPages, TrafficPoint } from '../api'
import { references } from '../cluster'
import { DAY, HOUR, MIN, dice, iso } from './time'
import { PROD, crashing, key, loads, services, type Load } from './world'

// The demo's charts: every point is made from its time, so the same moment
// always looks the same.

// How long a range is, and how far apart its points are: of what servers and
// services use, and of the requests.
const long: Record<MetricsRange, number> = { '1h': HOUR, '6h': 6 * HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY }
const fine: Record<MetricsRange, number> = { '1h': MIN, '6h': MIN, '24h': 5 * MIN, '7d': 30 * MIN, '30d': 2 * HOUR }
const coarse: Record<MetricsRange, number> = { '1h': MIN, '6h': 5 * MIN, '24h': 20 * MIN, '7d': 3 * HOUR, '30d': 12 * HOUR }

// tide is how busy the world is, from a third at night to all of it in the evening.
export function tide(t: number): number {
  const d = new Date(t)
  const h = d.getHours() + d.getMinutes() / 60
  return 0.66 + 0.24 * Math.sin(((h - 9.5) / 24) * 2 * Math.PI) + 0.1 * Math.sin(((h - 5) / 12) * 2 * Math.PI)
}

const quiet: Load = { cpu: 2, memory: 60 * 2 ** 20, requests: 0, ms: 0 }
const loadOf = (s: Service) => loads.get(key(s)) ?? quiet
const wobble = (much: number, ...of: (string | number)[]) => 1 - much + 2 * much * dice(...of)

// times are the points of a range, ending with the last whole step.
function times(range: MetricsRange, step: number, since = 0): number[] {
  const end = Math.floor(Date.now() / step) * step
  return Array.from({ length: Math.round(long[range] / step) }, (_, i) => end - long[range] + (i + 1) * step).filter((t) => t >= since)
}

// usage is what all copies of a service use at a moment.
export function usage(s: Service, t: number) {
  const l = loadOf(s)
  const minute = Math.floor(t / MIN)
  const n = s.status?.state === 'asleep' && t > Date.parse(s.status.sleep?.asleep_since ?? '') ? 0 : s.replicas
  // A website without a container uses nothing since it left its own.
  if (s.spec.site && t >= Date.parse(s.updated_at)) return { cpu: 0, memory: 0, rx: 0, tx: 0 }
  if (crashing(s, t)) {
    // It is tried again every five minutes, and fills its memory each time.
    const at = [0.72, 0.99, 0, 0, 0][minute % 5]
    return { cpu: at * 46, memory: at * (s.spec.memory_bytes ?? 0), rx: at * 90_000, tx: at * 21_000 }
  }
  const busy = tide(t)
  return {
    cpu: n * l.cpu * busy * wobble(0.22, s.id, minute, 'cpu'),
    memory: n * l.memory * (0.93 + 0.07 * busy) * wobble(0.02, s.id, Math.floor(minute / 3), 'mem'),
    rx: n * (l.requests * 14 + l.cpu * 900) * busy * wobble(0.3, s.id, minute, 'rx'),
    tx: n * (l.requests * 210 + l.cpu * 700) * busy * wobble(0.3, s.id, minute, 'tx'),
  }
}

const restartsAt = (s: Service, t: number) => {
  let n = 0
  for (let x = Math.floor(t / MIN) * MIN; x > t - 40 * MIN; x -= MIN) if (crashing(s, x) && Math.floor(x / MIN) % 5 === 1) n++
  return n
}

export function serviceMetrics(s: Service, range: MetricsRange): Metrics {
  const limit = s.spec.memory_bytes ? s.spec.memory_bytes * s.replicas : undefined
  return {
    range, step_seconds: fine[range] / 1000,
    points: times(range, fine[range], Date.parse(s.created_at)).map((t) => {
      const u = usage(s, t)
      return { at: iso(t), cpu: u.cpu, memory_used: Math.round(u.memory), memory_total: limit, net_rx: u.rx, net_tx: u.tx, restarts: restartsAt(s, t) }
    }),
  }
}

export function envMetrics(list: Service[], range: MetricsRange): EnvMetrics {
  return {
    range, step_seconds: fine[range] / 1000,
    services: list.map((s) => {
      const at = times(range, fine[range], Date.parse(s.created_at))
      const u = at.map((t) => usage(s, t))
      return { service: s.name, at: at.map((t) => t / 1000), cpu: u.map((x) => x.cpu), memory: u.map((x) => Math.round(x.memory)), net_rx: u.map((x) => x.rx), net_tx: u.map((x) => x.tx) }
    }),
  }
}

export function nodeMetrics(id: string, range: MetricsRange, node: { cpus: number; memory: number; used: number; disk: number; diskUsed: number }): Metrics {
  const own = services.filter((s) => s.node_id === id)
  return {
    range, step_seconds: fine[range] / 1000,
    points: times(range, fine[range]).map((t) => {
      const u = own.map((s) => usage(s, t))
      const sum = (of: (x: (typeof u)[number]) => number) => u.reduce((n, x) => n + of(x), 0)
      return {
        at: iso(t), cpu: Math.min(96, 5 + 2 * dice(id, t) + sum((x) => x.cpu) / node.cpus), memory_used: Math.round(node.used * (0.95 + 0.05 * tide(t)) * wobble(0.01, id, t)), memory_total: node.memory,
        disk_used: Math.round(node.diskUsed - (Date.now() - t) * 1200), disk_total: node.disk, net_rx: sum((x) => x.rx), net_tx: sum((x) => x.tx),
      }
    }),
  }
}

const none = (): Requests => ({ requests: 0, ok: 0, redirects: 0, client_errors: 0, server_errors: 0, bytes: 0, p50_ms: 0, p95_ms: 0 })

function requestsAt(s: Service, t: number, step: number): Requests {
  const l = loadOf(s)
  if (!s.domains.length || !l.requests || t < Date.parse(s.created_at)) return none()
  if (s.status?.state === 'asleep' && t > Date.parse(s.status.sleep?.asleep_since ?? '')) return none()
  const seed = [s.id, t, step] as const
  const requests = Math.round((l.requests * tide(t) * wobble(0.18, ...seed, 'n') * step) / MIN)
  const redirects = Math.round(requests * 0.04 * wobble(0.5, ...seed, 'r'))
  // A share of few requests is mostly none, and now and then one.
  const some = (share: number, what: string) => Math.min(requests, Math.floor(requests * share + dice(...seed, what)))
  const client = some(0.011, 'c')
  const failed = some(0.0007, 'f')
  const p50 = l.ms * wobble(0.14, ...seed, 'p')
  return {
    requests, redirects, client_errors: client, server_errors: failed, ok: Math.max(0, requests - redirects - client - failed),
    bytes: Math.round(requests * (s.name === 'uploads' ? 310_000 : 21_000) * wobble(0.2, ...seed, 'b')), p50_ms: p50, p95_ms: p50 * (3.4 + 1.8 * dice(...seed, 'q')),
  }
}

function add(all: Requests[]): Requests {
  const out = none()
  for (const r of all) for (const k of Object.keys(out) as (keyof Requests)[]) if (!k.startsWith('p')) out[k] += r[k]
  const w = out.requests || 1
  out.p50_ms = all.reduce((n, r) => n + r.p50_ms * r.requests, 0) / w
  out.p95_ms = all.reduce((n, r) => n + r.p95_ms * r.requests, 0) / w
  return out
}

const pointsOf = (s: Service, range: MetricsRange): TrafficPoint[] => times(range, coarse[range]).map((t) => ({ at: iso(t), ...requestsAt(s, t, coarse[range]) }))

export function serviceTraffic(s: Service, range: MetricsRange): Traffic {
  const points = pointsOf(s, range)
  return { range, step_seconds: coarse[range] / 1000, points, total: add(points) }
}

export function envTraffic(list: Service[], range: MetricsRange): EnvTraffic {
  const each = list.filter((s) => s.domains.length > 0).map((s) => ({ s, points: pointsOf(s, range) }))
  const points = times(range, coarse[range]).map((t, i) => ({ at: iso(t), ...add(each.map((e) => e.points[i])) }))
  return {
    range, step_seconds: coarse[range] / 1000, points, total: add(points),
    services: each.map(({ s, points }) => ({ service: s.name, total: add(points), counts: points.map((p) => p.requests), failed: points.map((p) => p.server_errors) })).filter((x) => x.total.requests > 0),
  }
}

// What one app sends another for each request it takes, and gets back.
const perCall: Record<string, [sent: number, received: number, opened: number]> = {
  api: [1400, 6200, 0.04], 'shop-db': [2100, 19_000, 0], cache: [700, 2600, 0], uploads: [900, 34_000, 0.2], 'ghost-db': [1500, 24_000, 0], 'umami-db': [1100, 1900, 0],
}

export function envLinks(list: Service[], range: MetricsRange): EnvLinks {
  const at = times(range, coarse[range])
  const links = list.flatMap((s) => references(s).flatMap((name) => {
    const to = list.find((x) => x.name === name)
    if (!to || !perCall[name] || s.status?.state === 'asleep') return []
    const [sent, received, opened] = perCall[name]
    // A worker takes jobs, not requests, and few while it keeps crashing.
    const calls = at.map((t) => (Math.min(t, Date.now()) < Date.parse(s.created_at) ? 0 : ((loadOf(s).requests || 90) * tide(t) * wobble(0.15, s.id, name, t) * coarse[range]) / MIN * (crashing(s, t) ? 0.08 : 1)))
    const all = calls.reduce((a, b) => a + b, 0)
    return all < 1 ? [] : [{ from: s.name, to: name, sent: Math.round(all * sent), received: Math.round(all * received), opened: Math.round(all * opened), counts: calls.map((n) => Math.round(n * (sent + received))), guessed: opened === 0 || undefined }]
  }))
  return { range, step_seconds: coarse[range] / 1000, from: iso(at[0]), links: links.sort((a, b) => b.sent + b.received - a.sent - a.received) }
}

export function requestsNow() {
  return services.filter((s) => s.domains.length > 0).map((s) => {
    const n = requestsAt(s, Date.now() - 6 * MIN, 5 * MIN)
    return { service_id: s.id, per_minute: n.requests / 5, failing: n.requests ? n.server_errors / n.requests : 0 }
  }).filter((r) => r.per_minute > 0)
}

export function projectRequests(project: string): ProjectRequests | undefined {
  const own = services.filter((s) => s.project === project && s.environment === PROD)
  const end = Math.floor(Date.now() / HOUR) * HOUR
  const hours = Array.from({ length: 24 }, (_, i) => add(own.map((s) => requestsAt(s, end - (23 - i) * HOUR, HOUR))))
  const all = add(hours)
  return all.requests ? { project, requests: all.requests, failed: all.server_errors, counts: hours.map((h) => h.requests), failures: hours.map((h) => h.server_errors) } : undefined
}

export const pathsOf: Record<string, [method: string, path: string, share: number, ms: number][]> = {
  web: [['GET', '/', 0.24, 0.9], ['GET', '/products/linen-shirt', 0.13, 1], ['GET', '/search', 0.11, 1.9], ['GET', '/products/oak-chair', 0.1, 1], ['GET', '/cart', 0.09, 1.2], ['GET', '/collections/winter', 0.08, 1.1], ['POST', '/cart', 0.07, 1.5], ['GET', '/checkout', 0.05, 1.6], ['POST', '/checkout', 0.03, 4.2], ['GET', '/account/orders', 0.02, 1.4]],
  api: [['GET', '/v1/products', 0.31, 1.1], ['GET', '/v1/stock', 0.24, 0.4], ['GET', '/v1/cart', 0.15, 0.9], ['PUT', '/v1/cart', 0.09, 1.3], ['GET', '/v1/search', 0.09, 2.6], ['POST', '/v1/orders', 0.03, 7.5], ['GET', '/v1/orders', 0.03, 1.8]],
  ghost: [['GET', '/', 0.36, 1], ['GET', '/a-chair-that-lasts/', 0.22, 1.1], ['GET', '/rss/', 0.14, 0.7], ['GET', '/how-we-pack/', 0.1, 1.1], ['GET', '/tag/workshop/', 0.05, 1.2]],
  umami: [['POST', '/api/send', 0.87, 1], ['GET', '/script.js', 0.09, 0.2], ['GET', '/api/websites', 0.01, 3]],
  uploads: [['GET', '/files/products/linen-shirt.webp', 0.41, 0.8], ['GET', '/files/products/oak-chair.webp', 0.33, 0.8], ['GET', '/files/size-charts/shirts.pdf', 0.06, 2]],
}
const plain: (typeof pathsOf)[string] = [['GET', '/', 0.7, 1], ['GET', '/favicon.ico', 0.1, 0.3]]
export const pathsFor = (s: Service) => pathsOf[s.name] ?? plain

export function trafficPages(s: Service, range: MetricsRange): TrafficPages {
  // Pages are counted from the logs, which go back a week.
  const since = range === '30d' ? iso(Date.now() - 7 * DAY) : undefined
  const t = serviceTraffic(s, since ? '7d' : range).total
  const pages = pathsFor(s).map(([method, path, part, slow]) => {
    const requests = Math.round(t.requests * part)
    const failed = /checkout|orders/.test(path) ? Math.min(requests, Math.round(t.server_errors * (method === 'POST' ? 0.6 : 0.15))) : 0
    const client = Math.round(requests * (path.includes('search') ? 0.02 : 0.004))
    return { method, path, requests, ok: requests - failed - client, redirects: 0, client_errors: client, server_errors: failed, bytes: Math.round((t.bytes * part)), p50_ms: t.p50_ms * slow, p95_ms: t.p95_ms * slow }
  }).filter((p) => p.requests > 0)
  return { range, pages, since, others: Math.max(0, t.requests - pages.reduce((n, p) => n + p.requests, 0)) }
}
