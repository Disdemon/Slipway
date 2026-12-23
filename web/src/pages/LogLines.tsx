import { memo, useEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { Icon } from '../ui'

// What the live and the stored logs share: lines with their time in the
// reader's own timezone, coloured by how bad they are, in a box that stays at
// the newest line until someone scrolls up.

// The colour codes programs print for a terminal say nothing here.
// eslint-disable-next-line no-control-regex
const ansi = /\u001b\[[0-9;?]*[A-Za-z]/g

// cleanLine is a line without colour codes.
export const cleanLine = (line: string) => line.replace(ansi, '')

export type Level = 'error' | 'warn' | 'debug' | ''

// levelOf guesses a line's level from how loggers write it: level=error,
// "level":"error", pino's "level":50, [ERROR], or the word at the start. A
// word further on, as in GET /error, is no level.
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

export const levelTone: Record<Level, string> = { error: 'text-rose-300', warn: 'text-amber-200', debug: 'text-zinc-500', '': 'text-zinc-300' }

// split takes "2026-12-22T10:39:01.120Z text" apart.
function split(line: string): [stamp: string, text: string] {
  const m = /^(\d{4}-\d\d-\d\dT[\d:.]+(?:Z|[+-]\d\d:\d\d)) ?/.exec(line)
  return m ? [m[1], line.slice(m[0].length)] : ['', line]
}

export function LineTime({ iso }: { iso: string }) {
  const at = new Date(iso)
  const today = at.toDateString() === new Date().toDateString()
  return (
    <time dateTime={iso} title={at.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'medium' })} className="shrink-0 select-none tabular-nums text-zinc-500">
      {!today && `${at.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })} `}{at.toLocaleTimeString(undefined, { hour12: false })}
    </time>
  )
}

// Line is one line of output. A stripe marks errors and warnings, so they
// are found by scrolling and not by colour alone.
export const Line = memo(function Line({ stamp, server, service, onService, tone, level = '', children }: {
  stamp?: string
  server?: string
  // service names who printed it, where lines of several are together.
  service?: string
  onService?: (name: string) => void
  tone?: string
  level?: Level
  children: ReactNode
}) {
  const edge = { error: 'border-rose-400 bg-rose-500/10', warn: 'border-amber-400 bg-amber-500/5', debug: 'border-transparent', '': 'border-transparent' }[level]
  return (
    <div className={`flex gap-x-3 border-l-2 px-3 py-px hover:bg-raised/60 max-sm:flex-wrap ${edge}`}>
      {stamp && <LineTime iso={stamp} />}
      {service && (
        <button type="button" tabIndex={-1} onClick={() => onService?.(service)} title={`Logs of ${service}`}
          className="w-28 shrink-0 truncate text-left text-zinc-400 hover:text-accent-strong hover:underline max-sm:w-auto">{service}</button>
      )}
      {server && <span className="shrink-0 text-zinc-500">{server}</span>}
      <span className={`min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] max-sm:basis-full ${tone ?? levelTone[level]}`}>{children}</span>
    </div>
  )
})

// OutputLines shows raw container output.
export function OutputLines({ text, mark }: { text: string; mark?: string }) {
  return text.trimEnd().split('\n').map((l, i) => {
    const [stamp, rest] = split(l)
    const body = rest.replace(ansi, '')
    return <Line key={i} stamp={stamp} level={levelOf(body)}>{mark ? highlight(body, mark) : body || ' '}</Line>
  })
}

// useStick keeps box at its end as what it shows grows, until the reader
// scrolls up.
export function useStick(grows: unknown): { box: RefObject<HTMLDivElement | null>; away: boolean; onScroll: () => void; toEnd: () => void } {
  const box = useRef<HTMLDivElement>(null)
  const [away, setAway] = useState(false)
  const awayRef = useRef(false)
  const toEnd = () => {
    const b = box.current
    if (b) b.scrollTop = b.scrollHeight
    awayRef.current = false
    setAway(false)
  }
  const onScroll = () => {
    const b = box.current
    if (!b) return
    awayRef.current = b.scrollHeight - b.scrollTop - b.clientHeight > 40
    setAway(awayRef.current)
  }
  useEffect(() => {
    if (!awayRef.current) toEnd()
  }, [grows])
  return { box, away, onScroll, toEnd }
}

// LogFrame is the box log lines are in: it fills the height it is given.
export function LogFrame({ stick, label, children }: { stick: ReturnType<typeof useStick>; label: string; children: ReactNode }) {
  return (
    <div className="relative min-h-72 flex-1">
      <div ref={stick.box} onScroll={stick.onScroll} tabIndex={0} role="log" aria-live="off" aria-label={label}
        className="absolute inset-0 overflow-auto rounded-xl border border-line bg-canvas py-2 font-mono text-xs leading-relaxed">
        {children}
      </div>
      {stick.away && (
        <button type="button" onClick={stick.toEnd}
          className="absolute bottom-4 left-1/2 flex -translate-x-1/2 items-center gap-1.5 rounded-full border border-line-strong bg-raised px-3 py-1.5 text-xs font-medium text-zinc-100 shadow-lg hover:bg-hover">
          <Icon name="chevron" className="size-3.5" /> Jump to the newest
        </button>
      )}
    </div>
  )
}

export const Highlighted = ({ text, q }: { text: string; q: string }) => <>{highlight(text, q)}</>

// highlight marks each match of q in text, ignoring case.
function highlight(text: string, q: string): ReactNode[] {
  const out: ReactNode[] = []
  const lower = text.toLowerCase()
  const needle = q.toLowerCase()
  let at = 0
  for (let i = lower.indexOf(needle); i >= 0; i = lower.indexOf(needle, i + needle.length)) {
    out.push(text.slice(at, i), <mark key={i} className="rounded-sm bg-amber-400/25 text-amber-100">{text.slice(i, i + needle.length)}</mark>)
    at = i + needle.length
  }
  out.push(text.slice(at))
  return out
}
