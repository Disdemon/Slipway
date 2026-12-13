import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api, type LogLine, type LogSearch, type LogSearchQuery, type Service } from '../api'
import { Button, ErrorNote, Icon } from '../ui'

// The stored logs of a service: the lines its containers wrote, replaced
// ones included, and the requests the edge proxy took for it. See
// docs/adr/0051-stored-logs.md.

const ranges = [
  { id: '15m', label: 'Last 15 minutes', ms: 15 * 60_000 },
  { id: '1h', label: 'Last hour', ms: 3_600_000 },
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

export function LogHistory({ s }: { s: Service }) {
  const { project, environment: env, name } = s
  const [source, setSource] = useState<LogSearchQuery['source']>('app')
  const [range, setRange] = useState('1h')
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [text, setText] = useState('')
  const [filters, setFilters] = useState('')
  const [result, setResult] = useState<LogSearch>()
  // The query result answers, which "Load older" goes on from.
  const [asked, setAsked] = useState<LogSearchQuery>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  const latest = useRef(0)

  const run = async (query: LogSearchQuery, older?: LogSearch) => {
    const mine = ++latest.current
    setBusy(true)
    setError('')
    try {
      const r = await api.searchLogs(project, env, name, query)
      if (mine !== latest.current) return
      setResult(older ? { ...r, entries: [...r.entries, ...older.entries] } : r)
      setAsked(query)
      // The newest line first in view; after loading older, the oldest.
      requestAnimationFrame(() => {
        if (box.current) box.current.scrollTop = older ? 0 : box.current.scrollHeight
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
  }, [project, env, name, source, range])

  const lines = result?.entries ?? []
  const servers = new Set(lines.map((l) => l.server)).size
  return (
    <div className="space-y-3">
      <form onSubmit={search} className="flex flex-wrap items-center gap-2" role="search">
        <select value={source} onChange={(e) => setSource(e.target.value as LogSearchQuery['source'])} aria-label="Which lines" className={select}>
          <option value="app">Output</option>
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
        <input value={text} onChange={(e) => setText(e.target.value)} maxLength={200} placeholder="Text" aria-label="Search text" className={`${input} w-40`} />
        <input value={filters} onChange={(e) => setFilters(e.target.value)} aria-label="Field filters" className={`${input} w-56 font-mono`}
          placeholder={source === 'http' ? 'status>=500 method=POST' : 'level=error user.id=42'} />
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
          {result.more_before && asked && (
            <Button size="sm" variant="ghost" busy={busy} onClick={() => void run({ ...asked, until: result.more_before }, result)}>
              Load older lines
            </Button>
          )}
          {lines.length === 0 ? (
            <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
              {result.more_before ? 'No matches yet. Load older lines to keep looking.' : source === 'http' ? 'No stored requests match.' : 'No stored lines match.'}
            </div>
          ) : (
            <div ref={box} className="max-h-[32rem] overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-[11.5px] leading-relaxed">
              {lines.map((l, i) => <Row key={`${l.time}-${l.workload}-${i}`} line={l} showServer={servers > 1} />)}
            </div>
          )}
        </>
      )}
      <p className="text-xs text-zinc-500">
        Each server keeps its own lines. Retention, HTTP request logs and drains are in Settings.
      </p>
    </div>
  )
}

function Row({ line, showServer }: { line: LogLine; showServer: boolean }) {
  const at = new Date(line.time)
  let body = line.line
  let tone = line.stream === 'stderr' ? 'text-amber-200' : 'text-zinc-300'
  if (line.stream === 'http') {
    try {
      const r = JSON.parse(line.line) as { method: string; host: string; path: string; status: number; duration_ms: number; ip: string }
      body = `${r.status} ${r.method} ${r.host}${r.path}  ${r.duration_ms} ms  ${r.ip}`
      tone = r.status >= 500 ? 'text-rose-300' : r.status >= 400 ? 'text-amber-200' : 'text-zinc-300'
    } catch {
      // A line that is not the proxy's JSON is shown as it is.
    }
  }
  return (
    <div className="flex gap-3">
      <time dateTime={line.time} title={line.time} className="shrink-0 text-zinc-500">
        {at.toLocaleDateString(undefined, { month: '2-digit', day: '2-digit' })} {at.toLocaleTimeString(undefined, { hour12: false })}
      </time>
      {showServer && <span className="shrink-0 text-zinc-600">{line.server}</span>}
      <span className={`min-w-0 whitespace-pre-wrap break-all ${tone}`}>{body}</span>
    </div>
  )
}
