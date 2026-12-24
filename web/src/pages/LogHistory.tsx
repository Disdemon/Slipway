import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import type { LogLine, LogSearch, LogSearchQuery } from '../api'
import { Button, CopyButton, ErrorNote, Icon } from '../ui'
import { Line, LogFrame, idOf, levelOf, useStick } from './LogLines'

// The stored logs of a service: the lines its containers wrote, replaced
// ones included, and the requests the edge proxy took for it. See
// docs/adr/0051-stored-logs.md.

const ranges = [
  { id: '15m', label: 'Last 15 minutes', ms: 15 * 60_000 },
  { id: '1h', label: 'Last hour', ms: 3_600_000 },
  { id: '6h', label: 'Last 6 hours', ms: 6 * 3_600_000 },
  { id: '24h', label: 'Last 24 hours', ms: 24 * 3_600_000 },
  { id: '7d', label: 'Last 7 days', ms: 7 * 24 * 3_600_000 },
  { id: 'all', label: 'Everything kept', ms: 0 },
  { id: 'custom', label: 'Between…', ms: 0 },
]

const select = 'h-7 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent'
const input = 'h-7 min-w-0 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-600 focus:border-accent'

// splitFilters takes "level=error status>=500" apart; a value with spaces is
// quoted, as msg="not found".
function splitFilters(text: string): string[] {
  return (text.match(/(?:[^\s"]+|"[^"]*")+/g) ?? []).map((f) => f.replace(/"/g, ''))
}

// startOf reads what a link asks to see: ?show=requests&range=24h&filter=…
export type LogStart = { source: LogSearchQuery['source']; range: string; filters: string; title: string }
export function startOf(search: string): LogStart | undefined {
  const q = new URLSearchParams(search)
  if (q.get('show') !== 'requests') return undefined
  const range = q.get('range') ?? ''
  return { source: 'http', range: ranges.some((r) => r.id === range) ? range : '1h', filters: q.get('filter') ?? '', title: q.get('title') || 'Requests' }
}

// LogHistory searches with search: one service's lines or, with onService,
// those of several, each line naming its own. id changes with what they are.
export function LogHistory({ id, name, search: find, tabs, onService, start }: {
  id: string
  name: string
  search: (q: LogSearchQuery) => Promise<LogSearch>
  tabs: ReactNode
  onService?: (name: string) => void
  start?: LogStart
}) {
  const [source, setSource] = useState<LogSearchQuery['source']>(start?.source ?? 'app')
  const [range, setRange] = useState(start?.range ?? '1h')
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [text, setText] = useState('')
  const [filters, setFilters] = useState(start?.filters ?? '')
  const [result, setResult] = useState<LogSearch>()
  // The query result answers, which "Load older" goes on from.
  const [asked, setAsked] = useState<LogSearchQuery>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const stick = useStick()
  const latest = useRef(0)

  const run = async (query: LogSearchQuery, older?: LogSearch) => {
    const mine = ++latest.current
    setBusy(true)
    setError('')
    try {
      const r = await find(query)
      if (mine !== latest.current) return
      setResult(older ? { ...r, entries: [...r.entries, ...older.entries] } : r)
      setAsked(query)
      // The newest line first in view; after loading older, the oldest.
      requestAnimationFrame(() => {
        if (older) stick.box.current?.scrollTo(0, 0)
        else stick.toEnd()
      })
    } catch (e) {
      if (mine === latest.current) setError(e instanceof Error ? e.message : String(e))
    } finally {
      if (mine === latest.current) setBusy(false)
    }
  }

  const search = (e?: FormEvent) => {
    e?.preventDefault()
    const query: LogSearchQuery = { source, q: text.trim() || undefined, fields: splitFilters(filters) }
    const span = ranges.find((r) => r.id === range)?.ms
    if (span) query.since = new Date(Date.now() - span).toISOString()
    if (range === 'custom') {
      if (from) query.since = new Date(from).toISOString()
      if (to) query.until = new Date(to).toISOString()
    }
    void run(query)
  }

  // Search on opening, and when what is searched changes; typing waits for
  // Search.
  useEffect(() => {
    setResult(undefined)
    if (range !== 'custom') search()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, source, range])

  const lines = useMemo(() => result?.entries ?? [], [result])
  const keys = useMemo(() => lines.map(idOf), [lines])
  const servers = new Set(lines.map((l) => l.server)).size
  return (
    <>
      <form onSubmit={search} className="flex flex-wrap items-center gap-2" role="search">
        {tabs}
        <select value={source} onChange={(e) => setSource(e.target.value as LogSearchQuery['source'])} aria-label="Which lines" className={select}>
          <option value="app">Program output</option>
          <option value="http">HTTP requests</option>
          <option value="all">Both</option>
        </select>
        <select value={range} onChange={(e) => setRange(e.target.value)} aria-label="Time range" className={select}>
          {ranges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
        </select>
        {range === 'custom' && (
          <>
            <input type="datetime-local" value={from} onChange={(e) => setFrom(e.target.value)} aria-label="From" className={input} />
            <input type="datetime-local" value={to} onChange={(e) => setTo(e.target.value)} aria-label="To" className={input} />
          </>
        )}
        <input value={text} onChange={(e) => setText(e.target.value)} maxLength={200} placeholder="Contains text" aria-label="Search text" className={`${input} w-40`} />
        <input value={filters} onChange={(e) => setFilters(e.target.value)} aria-label="Field filters" className={`${input} min-w-56 max-w-96 flex-1 font-mono`}
          title="Fields of lines that are JSON. All of them must match." placeholder={source === 'http' ? 'Field: status>=500' : 'JSON field: level=error'} />
        <Button size="sm" variant="accent" type="submit" busy={busy}><Icon name="search" className="size-3.5" /> Search</Button>
      </form>
      {error && <ErrorNote>{error}</ErrorNote>}
      {result?.unavailable?.map((u) => (
        <ErrorNote key={u.server}>Server {u.server} was not searched: {u.error}</ErrorNote>
      ))}
      {result?.damaged?.map((d) => (
        <ErrorNote key={d.server}>Server {d.server}: {d.error}</ErrorNote>
      ))}
      {result && (
        <>
          <div className="flex min-h-7 items-center justify-between gap-2 text-xs text-zinc-500">
            <span className="flex-1">{lines.length > 0 && `${lines.length.toLocaleString()} ${lines.length === 1 ? 'line' : 'lines'}`}</span>
            {result.more_before && asked && (
              <Button size="sm" variant="ghost" busy={busy} onClick={() => void run({ ...asked, until: result.more_before }, result)}>
                Load older lines
              </Button>
            )}
            <span className="flex flex-1 justify-end">
              {lines.length > 0 && <CopyButton text={lines.map((l) => [l.time, onService && l.service, servers > 1 && !onService && l.server, l.line].filter(Boolean).join(' ')).join('\n')} label="Copy all" />}
            </span>
          </div>
          {lines.length === 0 ? (
            <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
              {result.more_before ? 'No matches yet. Load older lines to keep looking.' : source === 'http' ? 'No stored requests match.' : 'No stored lines match.'}
            </div>
          ) : (
            <LogFrame stick={stick} label={`Stored logs of ${name}`} keys={keys}
              row={(i) => <Row line={lines[i]} showServer={servers > 1 && !onService} onService={onService} />} />
          )}
        </>
      )}
      <p className="text-xs text-zinc-500">
        Each server keeps its own lines. How long, whether HTTP requests are kept, and where else logs are sent, is in Settings.
      </p>
    </>
  )
}

function Row({ line, showServer, onService }: { line: LogLine; showServer: boolean; onService?: (name: string) => void }) {
  const from = { service: line.service, onService }
  const server = showServer ? line.server : undefined
  if (line.stream === 'http') {
    try {
      const r = JSON.parse(line.line) as { method: string; host: string; path: string; status: number; duration_ms: number; ip: string }
      return (
        <Line {...from} stamp={line.time} server={server} level={r.status >= 500 ? 'error' : r.status >= 400 ? 'warn' : ''}>
          {`${r.status} ${r.method} ${r.host}${r.path}  ${r.duration_ms}\u00a0ms  ${r.ip}`}
        </Line>
      )
    } catch {
      // A line that is not the proxy's JSON is shown as it is.
    }
  }
  const level = levelOf(line.line)
  return <Line {...from} stamp={line.time} server={server} level={level} tone={!level && line.stream === 'stderr' ? 'text-amber-200' : undefined}>{line.line}</Line>
}
