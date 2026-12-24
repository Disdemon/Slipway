import { memo, useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useVirtualizer, type Virtualizer } from '@tanstack/react-virtual'
import { Icon } from '../ui'

// What the live and the stored logs share: lines with their time in the
// reader's own timezone, coloured by how bad they are, in a box that stays at
// the newest line until someone scrolls up. Only the lines in view are in the
// page.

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
  // On a phone, who printed it takes a row of its own, above the line.
  const from = !!service || !!server
  const edge = { error: 'border-rose-400 bg-rose-500/10', warn: 'border-amber-400 bg-amber-500/5', debug: 'border-transparent', '': 'border-transparent' }[level]
  return (
    <div className={`flex gap-x-3 border-l-2 px-3 py-px hover:bg-raised/60 ${from ? 'max-sm:flex-wrap' : ''} ${edge}`}>
      {stamp && <LineTime iso={stamp} />}
      {service && (
        <button type="button" tabIndex={-1} onClick={() => onService?.(service)} title={`Logs of ${service}`}
          className="w-28 shrink-0 self-start truncate text-left text-zinc-400 hover:text-accent-strong hover:underline max-sm:w-auto">{service}</button>
      )}
      {server && <span className="shrink-0 text-zinc-500">{server}</span>}
      <span className={`min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] ${from ? 'max-sm:basis-full' : ''} ${tone ?? levelTone[level]}`}>{children}</span>
    </div>
  )
})

// OutputLine shows a line of raw container output.
const OutputLine = memo(function OutputLine({ line, mark }: { line: string; mark?: string }) {
  const [stamp, rest] = split(line)
  const body = rest.replace(ansi, '')
  return <Line stamp={stamp} level={levelOf(body)}>{mark ? highlight(body, mark) : body || ' '}</Line>
})

// OutputLines shows a short piece of output, all of it.
export function OutputLines({ text }: { text: string }) {
  return text.trimEnd().split('\n').map((l, i) => <OutputLine key={i} line={l} />)
}

// OutputLog is a LogFrame of raw container output, or of children while there
// is none.
export function OutputLog({ stick, label, text, mark, children }: { stick: Stick; label: string; text: string; mark?: string; children: ReactNode }) {
  const [lines, keys] = useMemo(() => {
    const lines = text.trim() ? text.trimEnd().split('\n') : []
    // A line is known by what it says, and which of those that say it.
    const seen = new Map<string, number>()
    const keys = lines.map((l) => {
      const n = seen.get(l) ?? 0
      seen.set(l, n + 1)
      return `${n} ${l}`
    })
    return [lines, keys]
  }, [text])
  return <LogFrame stick={stick} label={label} keys={keys} row={(i) => <OutputLine line={lines[i]} mark={mark} />}>{children}</LogFrame>
}

// idOf numbers a line that is an object, to know it again when others come.
const ids = new WeakMap<object, number>()
let lastID = 0
export function idOf(line: object) {
  let id = ids.get(line)
  if (id === undefined) ids.set(line, (id = ++lastID))
  return id
}

// useStick is what a LogFrame and the one who fills it share: whether the
// reader scrolled up, and the way back to the newest line.
export function useStick() {
  const box = useRef<HTMLDivElement>(null)
  const virtual = useRef<Virtualizer<HTMLDivElement, Element>>(null)
  const [away, setAway] = useState(false)
  const toEnd = () => {
    virtual.current?.scrollToEnd()
    setAway(false)
  }
  const onScroll = () => {
    const b = box.current
    if (b) setAway(b.scrollHeight - b.scrollTop - b.clientHeight > 40)
  }
  return { box, virtual, away, onScroll, toEnd }
}

type Stick = ReturnType<typeof useStick>

// LogFrame is the box log lines are in: it fills the height it is given. keys
// names each line, and row draws one; children show while there are none.
export function LogFrame({ stick, label, keys, row, children }: { stick: Stick; label: string; keys: (string | number)[]; row: (i: number) => ReactNode; children?: ReactNode }) {
  const getItemKey = useCallback((i: number) => keys[i], [keys])
  const virtual = useVirtualizer({
    count: keys.length,
    getScrollElement: () => stick.box.current,
    getItemKey,
    estimateSize: () => 23,
    overscan: 30,
    paddingStart: 8,
    paddingEnd: 8,
    // It stays at the end while lines arrive, unless the reader left it.
    anchorTo: 'end',
    followOnAppend: true,
    scrollEndThreshold: 40,
  })
  stick.virtual.current = virtual
  useLayoutEffect(() => virtual.scrollToEnd(), [virtual])
  const items = virtual.getVirtualItems()
  return (
    <div className="relative min-h-72 flex-1">
      <div ref={stick.box} onScroll={stick.onScroll} tabIndex={0} role="log" aria-live="off" aria-label={label}
        className="absolute inset-0 overflow-auto rounded-xl border border-line bg-canvas font-mono text-xs leading-relaxed">
        {keys.length === 0 ? children : (
          <div className="relative" style={{ height: virtual.getTotalSize() }}>
            <div className="absolute inset-x-0 top-0" style={{ transform: `translateY(${items[0]?.start ?? 0}px)` }}>
              {items.map((item) => <div key={item.key} data-index={item.index} ref={virtual.measureElement}>{row(item.index)}</div>)}
            </div>
          </div>
        )}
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
