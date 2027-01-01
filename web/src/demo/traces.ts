import { APIError, type FollowedRequest, type Service, type TraceList, type TraceQuery, type TraceShare, type TraceStep, type TraceSummary } from '../api'
import { spell } from '../traces'
import { visit } from './logs'
import { DAY, HOUR, dice, hex, iso } from './time'
import { inEnv } from './sim'
import { engineSpecs, loads, key, services as everything } from './world'

// What the demo's apps did for their visitors. Like its logs, a request is
// made from its moment, so that it is the same each time it is opened.

// A step takes a part of the time of the one it is under; what its own steps
// leave over is its own work.
type Plan = { type: TraceStep['type']; service: string; server: string; label: string; target?: string; part: number; minor?: boolean; failed?: boolean; message?: string; attributes?: Record<string, string>; steps?: Plan[] }

const names: Partial<Record<string, string>> = { postgres: 'postgresql', mysql: 'mysql', mariadb: 'mariadb', mongodb: 'mongodb', redis: 'redis' }

/** followedID is the number of a service's nth visit, if that one was followed. */
export function followedID(s: Service, n: number): string | undefined {
  const every = s.spec.trace && (s.spec.trace.every || 1)
  return every && n % every === 0 ? hex(16, s.id, n, 'trace') + n.toString(16).padStart(16, '0') : undefined
}

function planOf(s: Service, n: number, method: string, path: string, status: number): Plan {
  const env = inEnv(s.project, s.environment)
  const at = (name: string) => env.find((x) => x.name === name)
  const server = (x?: Service) => x?.node_id ?? 'fra-1'
  const failed = status >= 500
  const db = (db: string, label: string, part: number, by: Service): Plan => {
    const d = at(db)!
    return { type: 'database', service: by.name, server: server(by), target: db, label, part, attributes: { 'db.system.name': names[d.database!.engine] ?? '', 'db.namespace': 'app', 'server.address': `${db}.internal`, 'server.port': String(engineSpecs[d.database!.engine].port) } }
  }
  const layers = (by: Service, ...of: string[]): Plan[] => of.map((label) => ({ type: 'app', service: by.name, server: server(by), label: `middleware - ${label}`, part: 0.004, minor: true, attributes: { 'express.type': 'middleware', 'express.name': label } }))
  const pay = (by: Service): Plan => ({ type: 'outside', service: by.name, server: server(by), target: 'payments.example', label: 'POST payments.example/v1/charges', part: failed ? 0.93 : 0.44, failed, message: failed ? 'no answer after 10 seconds' : '',
    attributes: { 'http.request.method': 'POST', 'server.address': 'payments.example', 'url.full': 'https://payments.example/v1/charges', ...(failed ? { 'error.type': 'TimeoutError' } : { 'http.response.status_code': '201' }) } })
  const answer = (code: number, route: string, m: string) => ({ 'http.request.method': m, 'http.route': route, 'http.response.status_code': String(code) })

  const api = s.name === 'api' ? s : at('api')
  const inAPI = (m: string, p: string, part: number): Plan => {
    const by = api!
    const has = (db: string) => !!at(db)
    const steps: Plan[] = [...layers(by, 'json', 'requestLog', 'auth')]
    if (has('cache') && !/orders/.test(p)) steps.push(db('cache', 'GET session:?', 0.03, by))
    if (has('shop-db')) {
      if (/orders/.test(p) && m === 'POST') {
        const lines = 14 + Math.floor(dice(s.id, n, 'lines') * 22)
        steps.push(db('shop-db', 'BEGIN', 0.006, by), db('shop-db', 'INSERT INTO orders (customer_id, total, currency) VALUES ($1, $2, $3) RETURNING id', 0.03, by))
        for (let i = 0; i < lines; i++) steps.push(db('shop-db', 'SELECT price, stock FROM products WHERE id = $1 FOR UPDATE', failed ? 0.02 / lines : 0.36 / lines, by))
        steps.push(pay(by))
        if (!failed) steps.push(db('shop-db', 'COMMIT', 0.02, by))
      } else if (/cart/.test(p)) {
        const lines = 6 + Math.floor(dice(s.id, n, 'lines') * 24)
        steps.push(db('shop-db', 'SELECT product_id, amount FROM cart_lines WHERE cart_id = $1', 0.08, by))
        for (let i = 0; i < lines; i++) steps.push(db('shop-db', 'SELECT name, price, picture FROM products WHERE id = $1', 0.62 / lines, by))
      } else if (/search/.test(p)) {
        steps.push(db('shop-db', 'SELECT id, name, price, picture FROM products WHERE to_tsvector(?, name || ? || description) @@ plainto_tsquery($1) ORDER BY sold DESC LIMIT ?', 0.78, by))
      } else {
        steps.push(db('shop-db', /orders/.test(p) ? 'SELECT id, total, created_at FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT ?' : /stock/.test(p) ? 'SELECT product_id, amount FROM stock WHERE product_id = ANY($1)' : 'SELECT id, name, price, picture FROM products WHERE collection = $1 ORDER BY sold DESC LIMIT ?', 0.42, by),
          db('shop-db', 'SELECT product_id, avg(stars), count(*) FROM reviews WHERE product_id = ANY($1) GROUP BY product_id', 0.19, by))
      }
    }
    return { type: 'app', service: by.name, server: server(by), label: `${m} ${p}`, part, failed, steps, attributes: answer(status, p, m) }
  }
  let inside: Plan[]
  if (s.name === 'api') return inAPI(method, path, 0.96)
  if (s.name === 'web' && api) {
    const asks = path === '/checkout' && method === 'POST' ? [['POST', '/v1/orders']] : /cart|checkout/.test(path) ? [[method === 'POST' ? 'PUT' : 'GET', '/v1/cart']] : /search/.test(path) ? [['GET', '/v1/search']]
      : /orders/.test(path) ? [['GET', '/v1/orders']] : [['GET', '/v1/products'], ['GET', '/v1/stock']]
    const share = 0.82 / asks.length
    inside = [...layers(s, 'compression', 'session'),
      ...asks.map(([m, p]): Plan => api.spec.trace
        ? { type: 'call', service: s.name, server: server(s), target: 'api', label: `${m} api.internal:4000${p}`, part: share, failed, attributes: answer(status, p, m), steps: [inAPI(m, p, 0.95)] }
        : { type: 'call', service: s.name, server: server(s), target: 'api', label: `${m} api.internal:4000${p}`, part: share, failed, attributes: answer(status, p, m) }),
      ...(failed || method === 'POST' ? [] : [{ type: 'app' as const, service: s.name, server: server(s), label: `render ${path.replace(/\/(products|collections)\/.*/, '/$1/[slug]')}`, part: 0.12 }])]
  } else {
    const uses = env.filter((x) => x.database && names[x.database.engine] && Object.values(s.spec.env ?? {}).some((v) => v.includes(`\${{${x.name}.`)))
    inside = [...layers(s, 'session'), ...uses.map((x) => db(x.name, x.database!.engine === 'redis' ? 'GET page:?' : 'select * from posts where slug = ? and status = ? limit ?', 0.5 / uses.length, s))]
  }
  return { type: 'app', service: s.name, server: server(s), label: `${method} ${path}`, part: 0.97, failed, steps: inside, attributes: answer(status, path, method) }
}

function summary(s: Service, n: number): TraceSummary | undefined {
  const id = followedID(s, n)
  const v = id && visit(s, n)
  return v ? { id, service: s.name, name: `${v.method} ${v.path}`, start: iso(v.at - v.ms), duration_ms: v.ms, status: v.status, failed: v.status >= 500 || undefined } : undefined
}

const round = (ms: number) => Math.round(ms * 1000) / 1000

export function trace(list: Service[], id: string): FollowedRequest {
  const n = parseInt(id.slice(16), 16)
  const s = list.find((x) => followedID(x, n) === id)
  const sum = s && summary(s, n)
  if (!s || !sum) throw new APIError('nothing is kept of this request', 404)
  const [method, path] = sum.name.split(' ')
  const steps: TraceStep[] = []
  const place = (p: Plan, start: number, time: number, parent?: string) => {
    const step: TraceStep = { id: hex(16, id, steps.length), parent, service: p.service, server: p.server, type: p.type, label: p.label, target: p.target, start_ms: round(start), duration_ms: round(time), failed: p.failed || undefined, message: p.message || undefined, minor: p.minor, attributes: p.attributes }
    steps.push(step)
    const parts = (p.steps ?? []).map((c) => c.part * (0.75 + 0.5 * dice(id, steps.length, c.label, 'part')))
    // A failed one waits for as long as it was told to.
    const scale = Math.min(1, 0.98 / parts.reduce((a, b) => a + b, 0))
    const waits = p.steps?.findIndex((c) => c.failed) ?? -1
    const took = parts.map((x) => time * x * scale)
    if (waits >= 0) {
      p.steps!.forEach((_, i) => { if (i !== waits) took[i] = 90 * parts[i] })
      took[waits] = time - took.reduce((a, b, i) => a + (i === waits ? 0 : b), 0) - 2
    }
    const rest = (time * 0.98 - took.reduce((a, b) => a + b, 0)) / Math.max(1, parts.length)
    let at = start + (waits >= 0 ? 0.5 : time * 0.008)
    p.steps?.forEach((c, i) => { place(c, at, took[i], step.id); at += took[i] + Math.max(0, waits >= 0 ? 0 : rest) })
    return step
  }
  const root = place({ type: 'visit', service: s.name, server: s.node_id ?? '', label: sum.name, part: 1, failed: sum.failed, attributes: { 'http.request.method': method, 'server.address': s.domains[0].host, 'url.path': path, 'http.response.status_code': String(sum.status) }, steps: [planOf(s, n, method, path, sum.status!)] }, 0, sum.duration_ms)

  const waited = new Map<string, number>()
  for (const x of steps) if (x.parent) waited.set(x.parent, (waited.get(x.parent) ?? 0) + x.duration_ms)
  const parts = new Map<string, TraceShare>()
  for (const x of steps) {
    const [type, name] = x.type === 'visit' ? ['visit' as const, 'On the way'] : x.type === 'database' || x.type === 'outside' ? [x.type, x.target!] : ['app' as const, x.service]
    const p = parts.get(type + name) ?? { type, name, duration_ms: 0, percent: 0, steps: 0 }
    p.duration_ms += Math.max(0, x.duration_ms - (waited.get(x.id) ?? 0))
    if (!x.minor) p.steps++
    parts.set(type + name, p)
  }
  const shares = [...parts.values()].map((p) => ({ ...p, duration_ms: round(p.duration_ms), percent: Math.round((1000 * p.duration_ms) / root.duration_ms) / 10 })).sort((a, b) => b.duration_ms - a.duration_ms)
  return { ...sum, steps, shares, finding: finding(sum, steps, shares) }
}

// finding says what slipd would.
function finding(t: TraceSummary, steps: TraceStep[], shares: TraceShare[]): FollowedRequest['finding'] {
  const bad = steps.filter((s) => s.failed && !steps.some((c) => c.parent === s.id && c.failed))[0]
  if (bad) return { text: `${bad.service} failed when it asked ${bad.target}: ${bad.message}.`, step: bad.id }
  const groups = new Map<string, TraceStep[]>()
  for (const s of steps) if (s.type === 'database') groups.set(s.target + s.label, [...(groups.get(s.target + s.label) ?? []), s])
  const took = (g: TraceStep[]) => g.reduce((a, s) => a + s.duration_ms, 0)
  const many = [...groups.values()].filter((g) => g.length >= 10).sort((a, b) => took(b) - took(a))[0]
  if (many && took(many) >= 0.2 * t.duration_ms) return { text: `${many[0].service} sent ${many[0].target} the same query ${many.length} times, ${spell(took(many))} in all. One query for all of them is usually much faster.`, step: many[0].id }
  const slowest = steps.filter((s) => s.type === 'database' || s.type === 'outside').sort((a, b) => b.duration_ms - a.duration_ms)[0]
  if (slowest && slowest.duration_ms >= 0.4 * t.duration_ms) return { text: `Most of the time went to ${slowest.type === 'database' ? `one query of ${slowest.target}` : `waiting for ${slowest.target}`}: ${spell(slowest.duration_ms)} of ${spell(t.duration_ms)}.`, step: slowest.id }
  const first = shares[0]
  if (first?.type === 'app' && first.percent >= 50) return { text: `Most of the time went to ${first.name}’s own code: ${spell(first.duration_ms)} of ${spell(t.duration_ms)}.` }
  return undefined
}

export function traces(list: Service[], q: TraceQuery): TraceList {
  const on = list.filter((s) => s.spec.trace)
  const to = q.until ? Date.parse(q.until) : Date.now()
  const from = Math.max(q.since ? Date.parse(q.since) : 0, Date.now() - 3 * DAY)
  const limit = q.limit ?? 50
  const words = q.q?.toLowerCase() ?? ''
  const found: TraceSummary[] = []
  let more = 0
  for (const s of on) {
    const per = loads.get(key(s))?.requests
    if (!per || !s.domains.length) continue
    // A visitor of web goes through api too.
    if (q.services?.length && !q.services.includes(s.name) && !(s.name === 'web' && q.services.includes('api'))) continue
    const every = 60_000 / per, skip = s.spec.trace!.every || 1
    let got = 0
    for (let n = Math.floor(to / every / skip) * skip; n * every > from; n -= skip) {
      const t = summary(s, n)
      if (!t || t.duration_ms < (q.min_ms ?? 0) || (q.failed && !t.failed) || !t.name.toLowerCase().includes(words) || Date.parse(t.start) >= to) continue
      found.push(t)
      if (q.sort !== 'slowest' && ++got >= limit) { more = Math.max(more, Date.parse(t.start)); break }
    }
  }
  found.sort((a, b) => (q.sort === 'slowest' ? b.duration_ms - a.duration_ms : b.start.localeCompare(a.start)))
  const requests = found.slice(0, limit)
  return {
    requests, more_before: q.sort !== 'slowest' && (more || found.length > limit) ? requests[requests.length - 1].start : undefined,
    recorders: on.map((s) => ({ service: s.name, language: 'node', last_at: loads.get(key(s))?.requests ? iso(Date.now() - 2000) : undefined })),
  }
}

// slowOne is a request to begin with: the slowest of the last hour's carts
// that has a step to point at.
export function slowOne(): TraceSummary | undefined {
  const web = everything.find((s) => s.project === 'storefront' && s.environment === 'production' && s.name === 'web')!
  return web.spec.trace && traces([web], { since: iso(Date.now() - HOUR), q: '/cart', sort: 'slowest', limit: 50 }).requests.find((t) => trace([web], t.id).finding?.step)
}
