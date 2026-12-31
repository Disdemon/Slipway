import { api, type LogCounts, type LogSearch, type LogSearchQuery, type Service } from './api'

// What a log line says, and what a search of the stored ones is (ADR-101).

// The colour codes programs print for a terminal say nothing here.
// eslint-disable-next-line no-control-regex
const ansi = /\u001b\[[0-9;?]*[A-Za-z]/g

/** cleanLine is a line without colour codes. */
export const cleanLine = (line: string) => line.replace(ansi, '')

export type Level = 'error' | 'warn' | 'debug' | ''

// levelOf guesses a line's level from how loggers write it: level=error,
// "level":"error", pino's "level":50, [ERROR], or the word at the start. A
// word further on, as in GET /error, is no level. The servers count lines by
// the same rules (internal/logstore/level.go).
export function levelOf(line: string): Level {
  const field = /\b(?:level|severity|lvl)"?\s*[=:]\s*"?([a-z]+|\d\d)\b/i.exec(line)?.[1]
  const word = field ?? /^[\s\d:.,TZ/+-]*[[(<]?(fatal|panic|critical|crit|error|err|warning|warn|debug|trace)\b/i.exec(line)?.[1]
    ?? /^\s*(?:Uncaught\s+)?[A-Z]\w*(Error|Exception)\b/.exec(line)?.[1]
  switch (word?.toLowerCase()) {
    case 'fatal': case 'panic': case 'critical': case 'crit': case 'error': case 'err': case 'exception': case '50': case '60':
      return 'error'
    case 'warning': case 'warn': case '40':
      return 'warn'
    case 'debug': case 'trace': case '10': case '20':
      return 'debug'
  }
  return ''
}

export type Fields = [name: string, value: string][]

// objectOf reads the fields of a JSON line; those of an object in it have
// dots, as in request.method, which is how a search names them.
function objectOf(line: string): Fields | undefined {
  if (!line.startsWith('{') || !line.endsWith('}')) return undefined
  let v: unknown
  try { v = JSON.parse(line) } catch { return undefined }
  const out: Fields = []
  const add = (o: object, before: string, deep: number) => {
    for (const [k, x] of Object.entries(o)) {
      if (x && typeof x === 'object' && !Array.isArray(x) && deep < 4) add(x as object, `${before}${k}.`, deep + 1)
      else out.push([before + k, typeof x === 'string' ? x : JSON.stringify(x)])
    }
  }
  add(v as object, '', 0)
  return out
}

// logfmt reads level=info msg="Order placed": such pairs and nothing else,
// two at least.
function logfmt(line: string): Fields | undefined {
  const out: Fields = []
  const pair = /([^\s="{}]+)=(?:"((?:[^"\\]|\\.)*)"|([^\s"]*))(?:\s+|$)/y
  while (pair.lastIndex < line.length) {
    const m = pair.exec(line)
    if (!m) return undefined
    out.push([m[1], m[2] !== undefined ? m[2].replace(/\\(.)/g, (_, c: string) => (c === 'n' ? '\n' : c === 't' ? '\t' : c)) : m[3]])
    if (pair.lastIndex === 0) return undefined
  }
  return out.length >= 2 ? out : undefined
}

// title is what the line says, rest the fields that are not in it, and all
// every field there is. A plain line is only a title.
export type Said = { title: string; rest: Fields; all: Fields; level: Level }

const messages = ['msg', 'message', 'text', 'log', 'event']
const paths = ['path', 'url', 'uri', 'request_uri']
// These are beside the line already: its time, and the colour of its level.
const known = new Set(['level', 'lvl', 'severity', 'time', 'ts', 'timestamp', '@timestamp', 'datetime'])

function read(raw: string, http: boolean): Said {
  const line = cleanLine(raw)
  const text = line.trim()
  const all = objectOf(text) ?? logfmt(text)
  if (!all) return { title: line, rest: [], all: [], level: levelOf(line) }
  const at = (names: string[]) => all.find(([k, v]) => names.includes(k.toLowerCase()) && v !== '')
  const method = at(['method'])
  const path = at(paths)
  const message = http ? undefined : at(messages)
  const used = message ? [message] : method && path ? [method, path] : []
  const status = Number(at(['status'])?.[1])
  return {
    title: used.map((f) => f[1]).join(' '),
    // The number of a request that was followed is for a link, not to read.
    rest: all.filter((f) => !used.includes(f) && !known.has(f[0].toLowerCase()) && !(http && f[0] === 'trace')),
    all,
    level: http ? (status >= 500 ? 'error' : status >= 400 ? 'warn' : '') : levelOf(line),
  }
}

const saids = new WeakMap<object, Said>()
/** saidOf is what a line says, taken apart once. */
export function saidOf(l: { line: string; stream?: string }): Said {
  let v = saids.get(l)
  if (!v) saids.set(l, (v = read(l.line, l.stream === 'http')))
  return v
}

// Columns are the fields that many lines have: what was asked for, how it was
// answered and how long it took, mostly.
export type Column = { name: string; width: number }

const most = 4

/** columnsOf chooses among the lines' fields; seen are all they have. */
export function columnsOf(lines: { line: string; stream?: string }[], before: string[], chosen?: string[]): { columns: Column[]; seen: string[] } {
  const found = new Map<string, { n: number; long: number; sum: number; values: Set<string> }>()
  const sample = lines.slice(-400)
  for (const l of sample) {
    for (const [name, value] of saidOf(l).rest) {
      let f = found.get(name)
      if (!f) found.set(name, (f = { n: 0, long: 0, sum: 0, values: new Set() }))
      f.n++
      f.long = Math.max(f.long, value.length)
      f.sum += value.length
      if (f.values.size < 2) f.values.add(value)
    }
  }
  const seen = [...found.keys()].sort()
  const auto = [...found].filter(([name, f]) => f.n >= Math.max(2, sample.length / 5) && f.sum / f.n <= 22 && (f.values.size > 1 || name === 'status'))
    .sort(([a, x], [b, y]) => Number(b === 'status') - Number(a === 'status') || y.n - x.n).slice(0, most).map(([name]) => name)
  const names = chosen ?? (before.length ? before : auto)
  return { seen, columns: names.map((name) => ({ name, width: Math.min(24, Math.max(name.length, found.get(name)?.long ?? 0, 4)) })) }
}

/** marksOf numbers an environment's apps by age, so that each keeps its colour. */
export const marksOf = (services: Service[]) => new Map([...services].sort((a, b) => a.created_at.localeCompare(b.created_at) || a.name.localeCompare(b.name)).map((s, i) => [s.name, i]))

// ---- Searches ----

export type LogRange = { id: string; label: string; ms: number }
export const logRanges: LogRange[] = [
  { id: '15m', label: 'Last 15 minutes', ms: 15 * 60_000 },
  { id: '1h', label: 'Last hour', ms: 3_600_000 },
  { id: '6h', label: 'Last 6 hours', ms: 6 * 3_600_000 },
  { id: '24h', label: 'Last 24 hours', ms: 24 * 3_600_000 },
  { id: '7d', label: 'Last 7 days', ms: 7 * 24 * 3_600_000 },
  { id: 'all', label: 'Everything kept', ms: 0 },
  { id: 'custom', label: 'Between…', ms: 0 },
]

// Ask is what somebody searches for. It is in the address of the page, so a
// search can be sent to somebody, opened again and pinned to Home.
export type Ask = {
  source: LogSearchQuery['source']
  level: '' | 'warn' | 'error'
  range: string
  from: string // of the range "custom", as the browser's inputs write it
  to: string
  text: string
  filters: string // level=error status>=500
  services: string[]
  title?: string
}

export const usualAsk: Ask = { source: 'app', level: '', range: '1h', from: '', to: '', text: '', filters: '', services: [] }

/** localTime is a moment as an input for a date and time has it. */
export function localTime(at: number) {
  const d = new Date(at)
  return new Date(at - d.getTimezoneOffset() * 60_000).toISOString().slice(0, 19)
}

const isTime = (v: string) => !Number.isNaN(Date.parse(v))

/** askOf reads ?show=history&range=24h&q=…, or ?show=requests as the Metrics tab links to. */
export function askOf(search: string): Ask | undefined {
  const q = new URLSearchParams(search)
  const show = q.get('show')
  if (show !== 'requests' && show !== 'history') return undefined
  const get = (name: string) => q.get(name) ?? ''
  const one = <T extends string>(v: string, of: readonly T[], or: T) => (of.includes(v as T) ? (v as T) : or)
  const time = (name: string) => (isTime(get(name)) ? localTime(Date.parse(get(name))) : '')
  return {
    source: show === 'requests' ? 'http' : one(get('source'), ['app', 'http', 'all'], 'app'),
    level: one(get('level'), ['', 'warn', 'error'], ''),
    range: logRanges.some((r) => r.id === get('range')) ? get('range') : '1h',
    from: time('from'), to: time('to'), text: get('q'), filters: get('filter'), services: q.getAll('service'),
    title: get('title') || (show === 'requests' ? 'Requests' : undefined),
  }
}

/** addressOf is the query of the address that askOf reads. */
export function addressOf(a: Ask): string {
  const q = new URLSearchParams({ show: 'history', source: a.source, range: a.range })
  if (a.level) q.set('level', a.level)
  if (a.range === 'custom') for (const k of ['from', 'to'] as const) if (a[k]) q.set(k, new Date(a[k]).toISOString())
  if (a.text.trim()) q.set('q', a.text.trim())
  if (a.filters.trim()) q.set('filter', a.filters.trim())
  for (const s of a.services) q.append('service', s)
  return q.toString()
}

// splitFilters takes "level=error status>=500" apart; a value with spaces is
// quoted, as msg="not found".
const splitFilters = (text: string) => (text.match(/(?:[^\s"]+|"[^"]*")+/g) ?? []).map((f) => f.replace(/"/g, ''))

/** filterFor is a filter for one field, or nothing if it cannot be written. */
export const filterFor = (name: string, op: '=' | '!=', value: string) => (value.length > 200 || /["\n]/.test(value) || /[\s"=<>!~]/.test(name) ? undefined : `${name}${op}${/\s/.test(value) || !value ? `"${value}"` : value}`)

export function queryOf(a: Ask): LogSearchQuery {
  const q: LogSearchQuery = { source: a.source, q: a.text.trim() || undefined, fields: splitFilters(a.filters), level: a.level || undefined }
  const span = logRanges.find((r) => r.id === a.range)?.ms
  if (span) q.since = new Date(Date.now() - span).toISOString()
  if (a.range === 'custom') {
    if (a.from) q.since = new Date(a.from).toISOString()
    if (a.to) q.until = new Date(a.to).toISOString()
  }
  return q
}

/** sayAsk is a search in words, for what is pinned to Home. */
export function sayAsk(a: Ask, where: string): string {
  const what = a.source === 'http' ? { '': 'Requests', warn: 'Refused and failed requests', error: 'Failed requests' }[a.level] : { '': 'Lines', warn: 'Warnings and errors', error: 'Errors' }[a.level]
  const only = [a.text.trim() && `“${a.text.trim()}”`, a.filters.trim()].filter(Boolean).join(' and ')
  return `${where}: ${only ? `${what.toLowerCase()} with ${only}` : what.toLowerCase()}`
}

export type LogPlace = { project: string; environment: string; service?: string }

// A member may search twice at a time, so more wait here for their turn.
let running = 0
const waiting: (() => void)[] = []
async function inTurn<T>(ask: () => Promise<T>): Promise<T> {
  if (running >= 2) await new Promise<void>((go) => waiting.push(go))
  running++
  try {
    return await ask()
  } finally {
    running--
    waiting.shift()?.()
  }
}

export const searchLogs = (p: LogPlace, q: LogSearchQuery, services: string[]): Promise<LogSearch> =>
  inTurn(() => (p.service ? api.searchLogs(p.project, p.environment, p.service, q) : api.searchEnvLogs(p.project, p.environment, q, services)))

export const countLogs = (p: LogPlace, q: LogSearchQuery, services: string[]): Promise<LogCounts> =>
  inTurn(() => (p.service ? api.logCounts(p.project, p.environment, p.service, q) : api.envLogCounts(p.project, p.environment, q, services)))

/** between is the range a bar stands for. */
export const between = (from: number, to: number) => ({ from: localTime(from), to: localTime(to) })
