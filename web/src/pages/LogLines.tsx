import { memo, useCallback, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type MouseEvent, type ReactNode } from 'react'
import { useVirtualizer, type Virtualizer } from '@tanstack/react-virtual'
import { CopyButton, Icon, Menu, MenuCheck, MenuItem, MenuRule } from '../ui'
import { clockSeconds, exact, shortDay } from '../clock'
import { columnsOf, filterFor, saidOf, type Column, type Level } from '../logs'
import { setPrefs, usePrefs } from '../prefs'

// What the live and the stored logs share (ADR-101): lines with their time in
// the reader's own timezone and their fields in columns, coloured by how bad
// they are, in a box that stays at the newest line until someone scrolls up.
// Only the lines in view are in the page.

const levelTone: Record<Level, string> = { error: 'text-rose-300', warn: 'text-amber-200', debug: 'text-zinc-500', '': 'text-zinc-300' }

const stampText = (iso: string) => {
  const at = new Date(iso)
  return at.toDateString() === new Date().toDateString() ? clockSeconds(at) : `${shortDay(at)} ${clockSeconds(at)}`
}

// AppMark is the colour an app has beside the others of its environment: six
// of them, then the same six hollow. Its name is always next to it.
export const AppMark = ({ n = 99 }: { n?: number }) => (
  <span aria-hidden className={`size-2 shrink-0 rounded-[3px] ${n >= 6 && n < 12 ? 'border-2' : ''}`}
    style={n < 6 ? { background: `var(--app-${n + 1})` } : { borderColor: `var(--app-${n - 5})`, background: n < 12 ? undefined : 'var(--color-zinc-500)' }} />
)

export type TableLine = { time?: string; line: string; stream?: string; service?: string; server?: string }

// What a row can do with what it says.
type Acts = {
  // onFilter looks for the lines that have a field too, or do not have it.
  onFilter?: (filter: string) => void
  onAround?: (l: TableLine) => void
  onService?: (name: string) => void
  // onTrace opens what was done for a request that was followed.
  onTrace?: (id: string, at?: string) => void
}

// Columns are there where they have room beside the line itself, and in the
// line where not.
const fit = {
  narrow: { cell: 'hidden shrink-0 truncate @xl:block', inline: '@xl:hidden', head: '@xl:flex' },
  wide: { cell: 'hidden shrink-0 truncate @3xl:block', inline: '@3xl:hidden', head: '@3xl:flex' },
}
const fitOf = (columns: Column[], named: boolean) => fit[columns.reduce((n, c) => n + c.width + 2, named ? 16 : 0) <= 26 ? 'narrow' : 'wide']

const Row = memo(function Row({ l, columns, mark, app, server, folds, open, onToggle, acts }: {
  l: TableLine
  columns: Column[]
  mark?: string
  app?: number
  server?: boolean
  // folds says other lines have fields to unfold, so this one lines up.
  folds: boolean
  open: boolean
  onToggle: () => void
  acts: Acts
}) {
  const said = saidOf(l)
  const edge = { error: 'border-rose-400 bg-rose-500/10', warn: 'border-amber-400 bg-amber-500/5', debug: 'border-transparent', '': 'border-transparent' }[said.level]
  const tone = !said.level && l.stream === 'stderr' ? 'text-amber-200' : levelTone[said.level]
  const text = (t: string) => (mark ? highlight(t, mark) : t)
  const value = (name: string) => said.rest.find((f) => f[0] === name)?.[1] ?? ''
  const more = said.rest.filter(([name]) => !columns.some((c) => c.name === name))
  const from = !!l.service || !!server
  const trace = l.stream === 'http' ? said.all.find((f) => f[0] === 'trace')?.[1] : undefined
  const can = said.all.length > 0
  const { cell, inline } = fitOf(columns, !!l.service)
  // A click anywhere unfolds it, unless it marked some text to copy.
  const click = (e: MouseEvent) => {
    if (can && !(e.target as Element).closest('button, a') && window.getSelection()?.isCollapsed !== false) onToggle()
  }
  return (
    <div className={`border-l-2 ${edge} ${open ? 'bg-raised/60' : ''}`}>
      <div onClick={click} className={`flex gap-x-3 px-3 py-px hover:bg-raised/60 ${can ? 'cursor-pointer' : ''} ${from ? 'max-sm:flex-wrap' : ''}`}>
        {folds && (can ? (
          <button type="button" onClick={onToggle} aria-expanded={open} aria-label={open ? 'Hide its fields' : 'Show its fields'} className="-mx-1 h-[1lh] shrink-0 text-zinc-500 hover:text-zinc-100">
            <Icon name="chevron" className={`size-3 transition-transform ${open ? '' : '-rotate-90'}`} />
          </button>
        ) : <span className="-mx-1 w-3 shrink-0" />)}
        {l.time && <time dateTime={l.time} title={exact(new Date(l.time))} className="min-w-(--stamp) shrink-0 select-none tabular-nums text-zinc-500">{stampText(l.time)}</time>}
        {l.service && (
          <button type="button" tabIndex={-1} onClick={() => acts.onService?.(l.service!)} title={`Logs of ${l.service}`}
            className="flex w-28 shrink-0 items-center gap-1.5 self-start text-left text-zinc-300 hover:text-accent-strong hover:underline max-sm:w-auto"><AppMark n={app} /><span className="truncate">{l.service}</span></button>
        )}
        {server && l.server && <span className="shrink-0 text-zinc-500">{l.server}</span>}
        {columns.map((c) => (
          <span key={c.name} title={value(c.name)} style={{ width: `${c.width}ch` }} className={`${cell} ${c.name === 'status' ? tone : 'text-zinc-400'}`}>{text(value(c.name))}</span>
        ))}
        <span className={`min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere] ${from ? 'max-sm:basis-full' : ''} ${tone}`}>
          {text(said.title)}
          {said.rest.map(([name, v], i) => {
            const column = !more.some((f) => f[0] === name)
            return (
              <span key={i} className={column ? inline : ''}>{(said.title || i > 0) && '  '}<span className="text-zinc-500">{name}=</span><span className="text-zinc-400">{text(v.length > 200 ? `${v.slice(0, 200)}…` : v)}</span></span>
            )
          })}
          {!said.title && said.rest.length === 0 && (l.line || ' ')}
        </span>
      </div>
      {open && can && (
        <div className="ml-6 mr-3 pb-2 pt-1">
          <dl className="grid grid-cols-[fit-content(14rem)_1fr] gap-x-4 overflow-hidden rounded-lg border border-line bg-panel px-3 py-1.5">
            {said.all.map(([name, v], i) => (
              <div key={i} className="group col-span-2 grid grid-cols-subgrid py-0.5">
                <dt className="truncate text-zinc-500" title={name}>{name}</dt>
                <dd className="flex items-start gap-2 text-zinc-200">
                  <span className="min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]">{v}</span>
                  {acts.onFilter && ([['=', 'Only these'], ['!=', 'Not these']] as const).map(([op, says]) => {
                    const f = filterFor(name, op, v)
                    return f && (
                      <button key={op} type="button" onClick={() => acts.onFilter!(f)} title={f}
                        className="shrink-0 rounded px-1 font-sans text-zinc-500 underline decoration-zinc-600 underline-offset-2 hover:text-accent-strong focus-visible:opacity-100 pointer-fine:opacity-0 pointer-fine:group-hover:opacity-100">{says}</button>
                    )
                  })}
                </dd>
              </div>
            ))}
          </dl>
          <div className="mt-1.5 flex gap-1.5 font-sans">
            {trace && acts.onTrace && <button type="button" onClick={() => acts.onTrace!(trace, l.time)} className="flex items-center gap-1.5 rounded-md border border-line bg-raised px-2 py-1 text-xs font-medium text-zinc-100 hover:border-line-strong"><Icon name="search" className="size-3.5" />See what was done for it</button>}
            <CopyButton text={l.line} label="Copy line" />
            {acts.onAround && l.time && <button type="button" onClick={() => acts.onAround!(l)} className="rounded-md px-2 py-1 text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">What else was printed then</button>}
          </div>
        </div>
      )}
    </div>
  )
})

// LogTable is the lines and, where many have the same fields, a column for
// each of those. keep is the name the choice of columns is kept under.
export function LogTable({ stick, label, keep, lines, keys, mark, apps, server, children, ...on }: Acts & {
  stick: Stick
  label: string
  keep: string
  lines: TableLine[]
  keys?: (string | number)[]
  mark?: string
  apps?: Map<string, number>
  server?: boolean
  children?: ReactNode
}) {
  const chosen = usePrefs().logColumns
  const mine = chosen?.[keep]
  // Columns do not come and go while lines arrive: once there were enough
  // lines to go by, they stay.
  const before = useRef<{ keep: string; names: string[] }>({ keep, names: [] })
  if (before.current.keep !== keep) before.current = { keep, names: [] }
  const { columns, seen } = useMemo(() => columnsOf(lines, before.current.names, mine), [lines, mine])
  if (!mine && lines.length >= 50) before.current.names = columns.map((c) => c.name)
  const [open, setOpen] = useState<ReadonlySet<string | number>>(new Set())
  const own = useMemo(() => keys ?? lines.map(idOf), [keys, lines])
  const stamp = lines.length ? Math.max(...[lines[0], lines[lines.length - 1]].map((l) => (l.time ? stampText(l.time).length : 0))) : 0
  const named = lines.some((l) => l.service)

  // The rows keep the same functions while lines arrive.
  const latest = useRef(on)
  latest.current = on
  const acts = useMemo<Acts>(() => ({
    onFilter: on.onFilter && ((f) => latest.current.onFilter?.(f)),
    onAround: on.onAround && ((l) => latest.current.onAround?.(l)),
    onTrace: on.onTrace && ((id, at) => latest.current.onTrace?.(id, at)),
    onService: (n) => latest.current.onService?.(n),
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }), [!on.onFilter, !on.onAround, !on.onTrace])
  const choose = (names?: string[]) => {
    const all = { ...chosen }
    if (names) all[keep] = names
    else delete all[keep]
    setPrefs({ logColumns: all })
  }
  const names = columns.map((c) => c.name)
  const all = [...new Set([...names, ...seen])]
  const { cell, head: shown } = fitOf(columns, named)
  const head = lines.length > 0 && all.length > 0 && (
    <div className={`hidden items-center gap-x-3 border-b border-line bg-panel px-3 py-1 pl-3.5 text-zinc-500 ${shown}`}>
      <span className="-mx-1 w-3 shrink-0" />
      {stamp > 0 && <span className="min-w-(--stamp) shrink-0">time</span>}
      {named && <span className="w-28 shrink-0">app</span>}
      {columns.map((c) => <span key={c.name} title={c.name} style={{ width: `${c.width}ch` }} className={cell}>{c.name}</span>)}
      <span className="flex-1">line</span>
      <Menu align="right" button={() => <button type="button" className="flex items-center gap-1 rounded px-1 font-sans text-xs hover:text-zinc-100">Columns <Icon name="chevron" className="size-3" /></button>}>
        <div className="max-h-72 overflow-y-auto">
          {all.map((n) => <MenuCheck key={n} checked={names.includes(n)} onChange={(yes) => choose(yes ? [...names, n] : names.filter((o) => o !== n))}><span className="truncate font-mono text-xs">{n}</span></MenuCheck>)}
        </div>
        {mine && <><MenuRule /><MenuItem onClick={() => choose()}>Let DokForge choose</MenuItem></>}
      </Menu>
    </div>
  )
  return (
    <LogFrame stick={stick} label={label} keys={own} stamp={stamp} head={head} row={(i) => {
      const l = lines[i]
      return (
        <Row l={l} columns={columns} mark={mark} app={l.service ? apps?.get(l.service) : undefined} server={server} folds={all.length > 0} acts={acts} open={open.has(own[i])}
          onToggle={() => setOpen((v) => { const next = new Set(v); if (!next.delete(own[i])) next.add(own[i]); return next })} />
      )
    }}>{children}</LogFrame>
  )
}

/** linesOf takes raw container output apart, and names each line by what it says. */
export function linesOf(text: string): { lines: TableLine[]; keys: string[] } {
  const seen = new Map<string, number>()
  const lines: TableLine[] = []
  const keys: string[] = []
  for (const raw of text.trim() ? text.trimEnd().split('\n') : []) {
    // "2026-12-22T10:39:01.120Z text"
    const m = /^(\d{4}-\d\d-\d\dT[\d:.]+(?:Z|[+-]\d\d:\d\d)) ?/.exec(raw)
    lines.push(m ? { time: m[1], line: raw.slice(m[0].length) } : { line: raw })
    // Of those that say the same, which one.
    const n = seen.get(raw) ?? 0
    seen.set(raw, n + 1)
    keys.push(`${n} ${raw}`)
  }
  return { lines, keys }
}

const none: Column[] = []
const nothing = {}

// OutputLines shows a short piece of output, all of it.
export function OutputLines({ text }: { text: string }) {
  return linesOf(text).lines.map((l, i) => <Row key={i} l={l} columns={none} folds={false} open={false} onToggle={() => undefined} acts={nothing} />)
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
function LogFrame({ stick, label, keys, row, head, stamp, children }: { stick: Stick; label: string; keys: (string | number)[]; row: (i: number) => ReactNode; head?: ReactNode; stamp: number; children?: ReactNode }) {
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
    <div className="@container relative flex min-h-72 flex-1 flex-col overflow-hidden rounded-xl border border-line bg-canvas font-mono text-xs leading-relaxed" style={{ '--stamp': `${stamp}ch` } as CSSProperties}>
      {head}
      <div ref={stick.box} onScroll={stick.onScroll} tabIndex={0} role="log" aria-live="off" aria-label={label} className="min-h-0 flex-1 basis-0 overflow-auto">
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
          className="absolute bottom-4 left-1/2 flex -translate-x-1/2 items-center gap-1.5 rounded-full font-sans border border-line-strong bg-raised px-3 py-1.5 text-xs font-medium text-zinc-100 shadow-lg hover:bg-hover">
          <Icon name="chevron" className="size-3.5" /> Jump to the newest
        </button>
      )}
    </div>
  )
}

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
