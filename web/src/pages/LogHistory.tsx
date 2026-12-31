import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { LogSearch, LogSearchQuery } from '../api'
import { address, here, navigate } from '../router'
import { addressOf, between, localTime, logRanges, queryOf, searchLogs, usualAsk, type Ask, type LogPlace } from '../logs'
import { plural } from '../cluster'
import { tracePath } from '../traces'
import { Button, CopyButton, ErrorNote, Icon } from '../ui'
import { LogBars, useLogCounts } from './LogBars'
import { LogTable, useStick, type TableLine } from './LogLines'
import { Pin } from './HomePanels'

// The stored logs of a service or an environment: the lines containers wrote,
// replaced ones included, and the requests the edge proxy took. See
// docs/adr/0051-stored-logs.md and 0101-readable-logs.md.

const select = 'h-7 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent'
const input = 'h-7 min-w-0 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-600 focus:border-accent'

const nobody: string[] = []

// LogHistory searches one service's lines or, without one in place, those of
// several, each line naming its own.
export function LogHistory({ place, services = nobody, name, tabs, onService, start, apps }: {
  place: LogPlace
  services?: string[]
  name: string
  tabs: ReactNode
  onService?: (name: string) => void
  start?: Ask
  apps?: Map<string, number>
}) {
  const [ask, setAsk] = useState<Ask>(start ?? usualAsk)
  // The search the lines and bars answer; typing changes only ask.
  const [asked, setAsked] = useState<{ ask: Ask; query: LogSearchQuery }>()
  const [back, setBack] = useState<string>()
  const [result, setResult] = useState<LogSearch>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const stick = useStick()
  const latest = useRef(0)
  const id = JSON.stringify([place, services])

  const run = async (query: LogSearchQuery, older?: LogSearch) => {
    const mine = ++latest.current
    setBusy(true)
    setError('')
    try {
      const r = await searchLogs(place, query, services)
      if (mine !== latest.current) return
      setResult(older ? { ...r, entries: [...r.entries, ...older.entries] } : r)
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

  const go = (change: Partial<Ask> = {}) => {
    const next = { ...ask, ...change, services }
    // What a bar or a line narrowed down can be widened again.
    if (change.range === 'custom' && change.from && ask.range !== 'custom') setBack(ask.range)
    else if (change.range) setBack(undefined)
    setAsk(next)
    if (next.range === 'custom' && !next.from && !next.to) return
    const query = queryOf(next)
    setAsked({ ask: next, query })
    window.history.replaceState(null, '', address(`${here()}?${addressOf(next)}`))
    void run(query)
  }

  useEffect(() => {
    setResult(undefined)
    go()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id])

  // The lines come first; the bars take longer, and wait for them.
  const { counts, loading, error: uncounted } = useLogCounts(place, result ? asked?.ask : undefined)
  const lines = useMemo<TableLine[]>(() => result?.entries ?? [], [result])
  const http = ask.source === 'http'
  const servers = new Set(lines.map((l) => l.server)).size
  const relative = asked && !['custom', 'all'].includes(asked.ask.range)
  const trace = (id: string, at?: string) => navigate(tracePath(place.project, place.environment, { id, start: at }))
  const filter = (f: string) => go({ filters: [ask.filters.trim(), f].filter(Boolean).join(' ') })
  const keep = `${place.project}/${place.environment}${place.service ? `/${place.service}` : ''}${http ? '#http' : ''}`
  return (
    <>
      <form onSubmit={(e) => { e.preventDefault(); go() }} className="flex flex-wrap items-center gap-2" role="search">
        {tabs}
        <select value={ask.source} onChange={(e) => go({ source: e.target.value as Ask['source'] })} aria-label="Which lines" className={select}>
          <option value="app">Program output</option>
          <option value="http">HTTP requests</option>
          <option value="all">Both</option>
        </select>
        <select value={ask.level} onChange={(e) => go({ level: e.target.value as Ask['level'] })} aria-label="How bad" className={select}>
          <option value="">{http ? 'Every request' : 'Every line'}</option>
          <option value="warn">{http ? 'Refused and failed' : 'Warnings and errors'}</option>
          <option value="error">{http ? 'Failed' : 'Errors'}</option>
        </select>
        <select value={ask.range} onChange={(e) => go({ range: e.target.value, from: '', to: '' })} aria-label="Time range" className={select}>
          {logRanges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
        </select>
        {ask.range === 'custom' && (
          <>
            <input type="datetime-local" step={1} value={ask.from} onChange={(e) => setAsk({ ...ask, from: e.target.value })} aria-label="From" className={input} />
            <input type="datetime-local" step={1} value={ask.to} onChange={(e) => setAsk({ ...ask, to: e.target.value })} aria-label="To" className={input} />
          </>
        )}
        {back && <Button size="sm" onClick={() => go({ range: back, from: '', to: '' })}><Icon name="chevron" className="size-3 rotate-90" />{logRanges.find((r) => r.id === back)?.label}</Button>}
        <input value={ask.text} onChange={(e) => setAsk({ ...ask, text: e.target.value })} maxLength={200} placeholder="Contains text" aria-label="Search text" className={`${input} w-32 grow basis-24 sm:max-w-60`} />
        <span className="relative flex min-w-36 max-w-96 flex-1 basis-36">
          <input value={ask.filters} onChange={(e) => setAsk({ ...ask, filters: e.target.value })} aria-label="Field filters" className={`${input} flex-1 pr-7 font-mono`}
            title="Fields of lines that are JSON or logfmt. All of them must match." placeholder={http ? 'Field: status>=500' : 'Field: ms>1000'} />
          {ask.filters && <button type="button" onClick={() => go({ filters: '' })} aria-label="Take the filters away" title="Take the filters away" className="absolute inset-y-0 right-1.5 text-zinc-500 hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>}
        </span>
        <Button size="sm" variant="accent" type="submit" busy={busy}><Icon name="search" className="size-3.5" /> Search</Button>
      </form>
      {error && <ErrorNote>{error}</ErrorNote>}
      {result?.unavailable?.map((u) => (
        <ErrorNote key={u.server}>Server {u.server} was not searched: {u.error}</ErrorNote>
      ))}
      {result?.damaged?.map((d) => (
        <ErrorNote key={d.server}>Server {d.server}: {d.error}</ErrorNote>
      ))}
      {result && counts && counts.lines.some(Boolean) && (
        <div className="rounded-xl border border-line bg-panel px-3 pb-1 pt-2">
          <LogBars counts={counts} http={asked?.ask.source === 'http'} loading={loading} level={ask.level} onLevel={(level) => go({ level })}
            onSelect={(from, to) => go({ range: 'custom', ...between(from, to) })}
            more={relative && <span title="Keep this search on your Home"><Pin thing={{ kind: 'search', project: place.project, environment: place.environment, service: place.service, search: addressOf(asked.ask) }} /></span>} />
        </div>
      )}
      {result && uncounted && <p className="text-xs text-zinc-500">Without the bars over time: {uncounted}</p>}
      {result && (
        <>
          <div className="flex min-h-7 items-center justify-between gap-2 text-xs text-zinc-500">
            <span className="flex-1">{lines.length > 0 && (result.more_before ? `The newest ${plural(lines.length, 'line')}` : plural(lines.length, 'line'))}</span>
            {result.more_before && asked && (
              <Button size="sm" variant="ghost" busy={busy} onClick={() => void run({ ...asked.query, until: result.more_before }, result)}>
                Load older lines
              </Button>
            )}
            <span className="flex flex-1 justify-end">
              {lines.length > 0 && <CopyButton text={lines.map((l) => [l.time, onService && l.service, servers > 1 && !onService && l.server, l.line].filter(Boolean).join(' ')).join('\n')} label="Copy all" />}
            </span>
          </div>
          {lines.length === 0 ? (
            <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
              {result.more_before ? 'No matches yet. Load older lines to keep looking.' : http ? 'No stored requests match.' : 'No stored lines match.'}
            </div>
          ) : (
            <LogTable stick={stick} label={`Stored logs of ${name}`} keep={keep} lines={lines} mark={asked?.ask.text.trim() || undefined} apps={apps} server={servers > 1 && !onService} onService={onService} onFilter={filter} onTrace={trace}
              onAround={(l) => { const at = Date.parse(l.time!); go({ range: 'custom', from: localTime(at - 30_000), to: localTime(at + 31_000), text: '', filters: '', level: '', source: 'all' }) }} />
          )}
        </>
      )}
      <p className="text-xs text-zinc-500">
        Each server keeps its own lines. How long, whether HTTP requests are kept, and where else logs are sent, is in Settings.
      </p>
    </>
  )
}

/** LogSwitch is Live or History, which the address knows too. */
export function LogSwitch({ view, onChange }: { view: 'live' | 'history'; onChange: (v: 'live' | 'history') => void }) {
  return (
    <div className="flex shrink-0 rounded-lg border border-line bg-raised p-0.5 text-xs" role="group" aria-label="Which logs">
      {([['live', 'Live'], ['history', 'History']] as const).map(([v, label]) => (
        <button key={v} type="button" onClick={() => { if (v === 'live') window.history.replaceState(null, '', address(here())); onChange(v) }} aria-pressed={view === v}
          className={`rounded-md px-3 py-1 ${view === v ? 'bg-hover text-zinc-100' : 'text-zinc-400 hover:text-zinc-200'}`}>{label}</button>
      ))}
    </div>
  )
}
