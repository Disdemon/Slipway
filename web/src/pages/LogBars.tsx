import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { LogCounts } from '../api'
import { ChartHeight, StackBars, type BarPart } from '../charts'
import { dayClock } from '../clock'
import { between, countLogs, queryOf, type Ask, type LogPlace } from '../logs'
import { number } from './Traffic'

// The bars above logs (ADR-101): how many lines there were at each moment,
// and how many of them are warnings and errors.

const sum = (v: number[]) => v.reduce((a, b) => a + b, 0)

export const totalOf = (c: LogCounts) => ({ all: sum(c.lines), warn: sum(c.warnings), error: sum(c.errors) })

/** useLogCounts counts what is asked for, and again every so many ms. */
export function useLogCounts(place: LogPlace, ask: Ask | undefined, every = 0, after?: unknown) {
  const [state, setState] = useState<{ counts?: LogCounts; error?: string; loading: boolean }>({ loading: true })
  const key = ask && JSON.stringify([place, ask])
  const last = useRef(key)
  useEffect(() => {
    if (!key) return
    let stale = false
    const [p, a] = JSON.parse(key) as [LogPlace, Ask]
    const load = () => {
      if (document.hidden && every) return
      setState((v) => ({ ...v, loading: true }))
      countLogs(p, queryOf(a), a.services)
        .then((counts) => !stale && setState({ counts, loading: false }))
        // Without the bars the lines are still there.
        .catch((e: unknown) => !stale && setState((v) => ({ ...v, error: e instanceof Error ? e.message : String(e), loading: false })))
    }
    if (last.current !== key) setState((v) => ({ ...v, error: undefined }))
    last.current = key
    load()
    const t = every ? window.setInterval(load, every) : undefined
    return () => {
      stale = true
      window.clearInterval(t)
    }
  }, [key, every, after])
  return state
}

export function LogBars({ counts: c, http, loading, level, onLevel, onSelect, more, height = 76 }: {
  counts: LogCounts
  http?: boolean // only requests, whose levels are the answers they got
  loading?: boolean
  level?: Ask['level']
  onLevel?: (l: Ask['level']) => void
  onSelect?: (from: number, to: number) => void
  more?: ReactNode
  height?: number
}) {
  const names = http ? ['Requests', 'Refused', 'Failed'] : ['Lines', 'Warnings', 'Errors']
  const n = totalOf(c)
  const times = useMemo(() => c.lines.map((_, i) => Date.parse(c.from) + i * c.step_seconds * 1000), [c])
  const parts = useMemo<BarPart[]>(() => [
    { label: http ? 'other requests' : 'other lines', color: 'var(--chart-calm)', values: c.lines.map((v, i) => v - c.warnings[i] - c.errors[i]) },
    { label: names[1].toLowerCase(), color: 'var(--chart-warn)', values: c.warnings },
    { label: names[2].toLowerCase(), color: 'var(--chart-bad)', values: c.errors },
    // eslint-disable-next-line react-hooks/exhaustive-deps
  ], [c, http])
  const chip = (id: Ask['level'], color: string, label: string, v: number) => {
    const inside = <><span className="size-2 rounded-sm" style={{ background: color }} />{label} <span className="font-medium tabular-nums text-zinc-100">{number(v)}</span></>
    if (!onLevel) return <span key={label} className="flex items-center gap-1.5">{inside}</span>
    return (
      <button key={label} type="button" aria-pressed={level === id} onClick={() => onLevel(level === id ? '' : id)} title={id === 'warn' && !http ? 'Only warnings and errors' : id ? `Only ${label.toLowerCase()}` : `All ${label.toLowerCase()}`}
        className={`-mx-1.5 flex items-center gap-1.5 rounded-md px-1.5 py-0.5 hover:bg-hover hover:text-zinc-100 ${level === id && id ? 'bg-hover text-zinc-100' : ''}`}>{inside}</button>
    )
  }
  const head = (
    <div className="mb-1 flex flex-wrap items-center gap-x-5 gap-y-1 text-xs text-zinc-400">
      {!level && chip('', 'var(--chart-calm)', names[0], n.all)}
      {level !== 'error' && chip('warn', 'var(--chart-warn)', names[1], n.warn)}
      {chip('error', 'var(--chart-bad)', names[2], n.error)}
      {level && onLevel && <button type="button" onClick={() => onLevel('')} className="rounded-md px-1.5 py-0.5 text-zinc-300 underline decoration-zinc-600 underline-offset-2 hover:text-zinc-100">Every {http ? 'request' : 'line'}</button>}
      {c.more_before && <span className="text-zinc-500" title="The servers stop after a while. A shorter time, or a filter, is counted in full.">Counted back to {dayClock(c.more_before)}</span>}
      {more && <span className="ml-auto flex items-center gap-2 text-zinc-500">{more}</span>}
    </div>
  )
  return (
    <ChartHeight.Provider value={height}>
      <StackBars title={http ? 'Requests over time' : 'Lines over time'} head={head} times={times} step={c.step_seconds} parts={parts} format={number} loading={loading} onSelect={onSelect} />
    </ChartHeight.Provider>
  )
}

const lastHour = (services: string[]): Ask => ({ source: 'app', level: '', range: '1h', from: '', to: '', text: '', filters: '', services })

// LastHour is over the live lines, counted again every minute: a click goes
// to what was printed then.
export function LastHour({ place, services = none, onAsk }: { place: LogPlace; services?: string[]; onAsk: (a: Partial<Ask>) => void }) {
  const { counts, loading } = useLogCounts(place, useMemo(() => lastHour(services), [services]), 60_000)
  const select = useCallback((from: number, to: number) => onAsk({ range: 'custom', ...between(from, to) }), [onAsk])
  if (!counts || !counts.lines.some(Boolean)) return null
  return (
    <div className="rounded-xl border border-line bg-panel px-3 pb-1 pt-2">
      <LogBars counts={counts} loading={loading} onSelect={select} onLevel={(level) => onAsk({ level, range: '1h' })} more="last hour" />
    </div>
  )
}
const none: string[] = []
