import type { LogCounts, LogLine, LogSearch, LogSearchQuery, Service } from '../api'
import { saidOf } from '../logs'
import { pathsFor, tide } from './series'
import { followedID } from './traces'
import { DAY, HOUR, dice, iso, pick } from './time'
import { crashing, loads, key } from './world'

// What the demo's services print. A line is made from its moment, so reading
// the same minute twice gives the same lines, and new ones come by themselves.

type Printed = { at: number; line: string; stream: 'stdout' | 'stderr' }

const address = (...of: (string | number)[]) => `${pick(['203.0.113', '198.51.100', '192.0.2'], ...of, 'net')}.${1 + Math.floor(dice(...of, 'ip') * 253)}`
const things = ['linen-shirt', 'oak-chair', 'wool-blanket', 'desk-lamp', 'clay-bowl']

// trouble is when paying fails more than it does: a few minutes, some hours
// apart.
const trouble = (at: number) => Math.floor(at / 420_000) % 31 === 7 || (Date.now() - at) % (9 * HOUR) < 34 * 60_000 && (Date.now() - at) % (9 * HOUR) > 26 * 60_000

// every is how far apart a service's lines are, and say what they are.
function voice(s: Service): { every: number; say: (at: number, n: number) => string | [string, 'stderr'] | '' } {
  const ms = loads.get(key(s))?.ms || 20
  const how = (n: number) => Math.round(ms * (0.6 + 1.3 * dice(s.id, n, 'ms')))
  const path = (n: number) => {
    const list = pathsFor(s)
    let left = dice(s.id, n, 'path') * list.reduce((a, p) => a + p[2], 0)
    return list.find((p) => (left -= p[2]) < 0) ?? list[0]
  }
  if (s.database?.engine === 'postgres') {
    const buffers = (n: number) => 40 + Math.floor(dice(s.id, n) * 420)
    return { every: 150_000, say: (at, n) => `${iso(at).replace('T', ' ').slice(0, 23)} UTC [27] LOG:  ${n % 2 ? `checkpoint complete: wrote ${buffers(n)} buffers (${(buffers(n) / 164).toFixed(1)}%); 0 WAL file(s) added, 0 removed, 1 recycled` : 'checkpoint starting: time'}` }
  }
  if (s.database?.engine === 'redis') return { every: 90_000, say: (_, n) => ['1:M * 100 changes in 300 seconds. Saving...', `1:M * Background saving started by pid ${2000 + (n % 700)}`, '1:M * Background saving terminated with success'][n % 3] }
  if (s.database?.engine === 'mysql' || s.database?.engine === 'mariadb') return { every: 600_000, say: (at) => `${iso(at)} 0 [Note] InnoDB: Buffer pool(s) load completed` }
  if (s.database?.engine === 'garage') return { every: 5000, say: (_, n) => `INFO garage_api_common::generic_server: ${address(s.id, n)} GET /files/products/${pick(things, s.id, n)}.webp` }
  if (s.database) return { every: 60_000, say: () => 'connection accepted' }
  switch (s.name) {
    case 'web':
      return { every: s.environment === 'production' ? 1100 : 9000, say: (at, n) => {
        if (dice(s.id, n, 'x') > (trouble(at) ? 0.88 : 0.9992)) return ['Error: The payment service took longer than 10 seconds\n    at pay (/app/server/checkout.js:88:11)'.split('\n')[0], 'stderr']
        const [method, p] = path(n)
        return `${method} ${p} 200 in ${how(n)}ms`
      } }
    case 'api':
      return { every: s.environment === 'production' ? 900 : 7000, say: (at, n) => {
        const x = dice(s.id, n, 'x')
        if (x > (trouble(at) ? 0.9 : 0.9994)) return ['{"level":"error","msg":"payment failed","reason":"timeout","ms":10001}', 'stderr']
        if (x > 0.985) return '{"level":"warn","msg":"slow query","table":"orders","ms":812}'
        if (x > 0.93) return `{"level":"info","msg":"order placed","order":${48_000 + (n % 9000)},"items":${1 + (n % 4)}}`
        const [method, p] = path(n)
        return `{"level":"info","method":"${method}","path":"${p}","status":200,"ms":${how(n)}}`
      } }
    case 'worker':
      return { every: 4000, say: (at, n) => {
        if (s.environment === 'production' && crashing(s, at)) {
          // Forty seconds of every five minutes, until its memory is full.
          const step = Math.floor((at % 300_000) / 4000)
          const lines = ['level=info msg="worker started" queue=mails', 'level=info msg="loading batch" size=5000', 'level=info msg="making mails" done=900 memory=167MiB', 'level=info msg="making mails" done=1700 memory=214MiB', 'level=warn msg="memory is running low" done=2300 memory=249MiB', 'Killed']
          return lines[step] ? (step === 5 ? [lines[5], 'stderr'] : lines[step]) : ''
        }
        return n % 3 ? `level=info msg="sent order mails" count=${12 + Math.floor(dice(s.id, n) * 38)} ms=${300 + Math.floor(dice(n) * 500)}` : 'level=info msg="waiting for orders"'
      } }
    case 'ghost':
      return { every: 5200, say: (at, n) => `[${iso(at).replace('T', ' ').slice(0, 19)}] INFO "${path(n)[0]} ${path(n)[1]}" 200 ${how(n)}ms` }
  }
  if (s.spec.site) return { every: 24_000, say: () => '' }
  return { every: 24_000, say: (_, n) => (loads.get(key(s))?.requests ? `${path(n)[0]} ${path(n)[1]} 200 ${how(n)}ms` : 'ready') }
}

// back goes through a service's lines from the newest to the oldest.
function* back(s: Service, from: number, to: number, skip = 1): Generator<Printed> {
  const { every, say } = voice(s)
  const born = Math.max(from, Date.parse(s.created_at))
  const slept = s.status?.state === 'asleep' ? Date.parse(s.status.sleep?.asleep_since ?? '') : Infinity
  for (let n = Math.floor(Math.min(to, slept) / every); n * every > born; n -= skip) {
    const at = n * every + Math.floor(dice(s.id, n, 'at') * every * 0.8)
    if (at > to || at <= from) continue
    // Fewer lines at night, and never quite as many as the minute before.
    if (!s.database && every < 10_000 && s.name !== 'worker' && dice(s.id, n, 'busy') > tide(at) * (0.72 + 0.4 * dice(s.id, Math.floor(at / 60_000), 'now'))) continue
    const said = say(at, n)
    if (said) yield { at, line: typeof said === 'string' ? said : said[0], stream: typeof said === 'string' ? 'stdout' : 'stderr' }
  }
}

export function recent(s: Service, { lines, since = 0, q = '' }: { lines: number; since?: number; q?: string }): Printed[] {
  const out: Printed[] = []
  const words = q.toLowerCase()
  let read = 0
  for (const l of back(s, Math.max(since, Date.now() - DAY), Date.now())) {
    if (++read > 5000 || out.length >= lines) break
    if (!words || l.line.toLowerCase().includes(words)) out.push(l)
  }
  return out.reverse()
}

// visit is a service's nth: what was asked for and how that went.
export function visit(s: Service, n: number) {
  const { requests, ms } = loads.get(key(s))!
  const at = (n * 60_000) / requests
  const x = dice(s.id, n, 'status')
  const list = pathsFor(s)
  let left = dice(s.id, n, 'visit') * list.reduce((a, p) => a + p[2], 0)
  const [method, path, , slow] = list.find((p) => (left -= p[2]) < 0) ?? list[0]
  // Paying fails for some minutes, and now and then something is slow.
  const broke = method === 'POST' && /checkout|orders/.test(path) && x > (trouble(at) ? 0.4 : 0.99)
  const status = broke || x > 0.9999 ? 502 : method === 'POST' ? 200 : x > 0.988 ? 404 : x > 0.95 ? 304 : 200
  const took = dice(s.id, n, 'took')
  return { at, method, path, status, ms: broke ? 10_010 + Math.round(took * 60) : Math.round(ms * slow * (0.6 + 1.6 * took) * (took > 0.97 ? 3 + 220 * (took - 0.97) : 1)) }
}

// visits are the lines DokForge's proxy writes about a service's visitors.
function* visits(s: Service, from: number, to: number, skip = 1): Generator<LogLine> {
  const l = loads.get(key(s))
  if (!l?.requests || !s.domains.length) return
  const every = 60_000 / l.requests
  for (let n = Math.floor(to / every); n * every > from; n -= skip) {
    const { at, method, path, status, ms } = visit(s, n)
    yield { time: iso(at), stream: 'http', server: s.node_id ?? '', service: s.name, workload: s.id, line: JSON.stringify({ method, host: s.domains[0].host, path, status, duration_ms: ms, ip: address(s.id, n), trace: followedID(s, n) }) }
  }
}

function matches(l: { line: string; stream: string }, fields: string[], level?: string): boolean {
  const said = saidOf(l)
  if (level && said.level !== 'error' && (level === 'error' || said.level !== 'warn')) return false
  const of = Object.fromEntries(said.all)
  return fields.every((f) => {
    const [, name, op, want] = /^([\w.]+)(>=|<=|!=|=|>|<|~)(.*)$/.exec(f) ?? []
    const has = of[name]
    if (!name || has === undefined) return false
    const [a, b] = [Number(has), Number(want)]
    return { '=': String(has) === want, '!=': String(has) !== want, '>=': a >= b, '<=': a <= b, '>': a > b, '<': a < b, '~': String(has).includes(want) }[op]
  })
}

export function search(list: Service[], q: LogSearchQuery): LogSearch {
  const to = q.until ? Date.parse(q.until) : Date.now()
  const from = q.since ? Date.parse(q.since) : to - HOUR
  const limit = q.limit ?? 200
  const words = q.q?.toLowerCase() ?? ''
  const found: LogLine[] = []
  let more = 0
  for (const s of list) {
    const sources: Iterable<LogLine>[] = []
    if (q.source !== 'http') sources.push((function* () { for (const l of back(s, from, to)) yield { time: iso(l.at), line: l.line, stream: l.stream, server: s.node_id ?? '', service: s.name, workload: s.id } })())
    if (q.source !== 'app') sources.push(visits(s, from, to))
    for (const lines of sources) {
      let n = 0
      let read = 0
      for (const l of lines) {
        // Enough to fill a page: the rest is asked for with "Load older lines".
        if (n >= limit || ++read > 40_000) { more = Math.max(more, Date.parse(l.time)); break }
        if ((!words || l.line.toLowerCase().includes(words)) && matches(l, q.fields ?? [], q.level)) { found.push(l); n++ }
      }
    }
  }
  found.sort((a, b) => Date.parse(b.time) - Date.parse(a.time))
  const entries = found.slice(0, limit).reverse()
  const cut = found.length > limit || more > 0
  return { entries, more_before: cut ? (entries.length ? entries[0].time : iso(more)) : undefined }
}

const steps = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400]

// counts goes through the lines as the servers would, but over a long time
// looks at some of them and multiplies.
export function counts(list: Service[], q: LogSearchQuery): LogCounts {
  const to = q.until ? Math.min(Date.parse(q.until), Date.now()) : Date.now()
  const since = q.since ? Date.parse(q.since) : to - 7 * DAY
  const step = steps.find((s) => to - since <= s * 71_000) ?? DAY / 1000
  const from = Math.floor(since / (step * 1000)) * step * 1000
  const n = Math.ceil((to - from) / (step * 1000))
  const out = { from: iso(from), step_seconds: step, lines: Array<number>(n).fill(0), warnings: Array<number>(n).fill(0), errors: Array<number>(n).fill(0) }
  const words = q.q?.toLowerCase() ?? ''
  for (const s of list) {
    const count = (l: { at: number; line: string; stream: string }, by: number) => {
      const i = Math.floor((l.at - from) / (step * 1000))
      if (i < 0 || i >= n || (words && !l.line.toLowerCase().includes(words)) || !matches(l, q.fields ?? [], q.level)) return
      out.lines[i] += by
      const level = saidOf(l).level
      if (level === 'error') out.errors[i] += by
      else if (level === 'warn') out.warnings[i] += by
    }
    if (q.source !== 'http') {
      const by = Math.ceil((to - from) / voice(s).every / 9000)
      for (const l of back(s, from, to, by)) count(l, by)
    }
    if (q.source !== 'app') {
      const by = Math.ceil(((to - from) / 60_000) * (loads.get(key(s))?.requests ?? 0) / 45_000) || 1
      for (const l of visits(s, from, to, by)) count({ at: Date.parse(l.time), line: l.line, stream: 'http' }, by)
    }
  }
  return out
}
