import { createContext, useContext, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react'
import { clock, clockSeconds, dayClock, shortDay } from './clock'

// Time-series charts for metrics (ADR-014). Thin lines, a wash that fades
// under a lone series, a faint grid, and a crosshair that snaps to the nearest
// minute and reads every series out. What happened sits on a rail above the
// plot, so that it never covers a line. The colours are index.css's.

export const SERIES = ['var(--chart-1)', 'var(--chart-2)'] as const

export type ChartSeries = { label: string; values: number[] }

// ChartMark is something that happened, drawn over a chart (ADR-043): a
// deploy or change is a dot at its minute, an alert a strip from when it fired
// until it resolved. Hovering a minute lists what happened then.
export type ChartMark = {
  at: number // ms
  until?: number // ms, for a band; open while it is still firing
  band?: boolean
  failed?: boolean
  label: string
  detail?: string
}

// MARK_* are the marks' colours: a neutral ink for changes, status red for
// failures and alerts, which the legend and tooltip also name in words.
const MARK_LINE = 'var(--chart-ink)'
const MARK_BAD = 'var(--chart-bad)'

const HEIGHT = 140
// ChartHeight is how tall charts are drawn, in pixels, for a box somebody sized.
export const ChartHeight = createContext(HEIGHT)
// RAIL is where the marks are, in the space above the plot.
const RAIL = 5
const PAD = { top: 16, right: 8, bottom: 20, left: 60 }

// useWidth measures the box a chart fills.
function useWidth() {
  const box = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  useEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => setWidth(Math.floor(e.contentRect.width)))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])
  return { box, width }
}

type Placed = { lines: ChartMark[]; bands: ChartMark[] }

// placed are the marks inside a range; a band may stick out of it.
function placed(marks: ChartMark[] | undefined, t0: number, t1: number): Placed {
  return {
    lines: (marks ?? []).filter((m) => !m.band && m.at >= t0 && m.at <= t1),
    bands: (marks ?? []).filter((m) => m.band && m.at <= t1 && (m.until ?? Infinity) >= t0),
  }
}

// during are the marks between two times.
const during = (p: Placed, from: number, to: number) => [
  ...p.lines.filter((m) => m.at >= from && m.at <= to),
  ...p.bands.filter((m) => m.at <= to && (m.until ?? Infinity) >= from),
]

function MarkLayer({ shown, x, t0, t1 }: { shown: Placed; x: (t: number) => number; t0: number; t1: number }) {
  const H = useContext(ChartHeight)
  return (
    <g pointerEvents="none">
      {shown.bands.map((m, i) => {
        const x0 = x(Math.max(m.at, t0))
        return <rect key={`b${i}`} x={x0} y={RAIL - 1.5} width={Math.max(3, x(Math.min(m.until ?? t1, t1)) - x0)} height={3} rx={1.5} fill={MARK_BAD} />
      })}
      {shown.lines.map((m, i) => (
        <g key={`l${i}`}>
          <line x1={x(m.at)} x2={x(m.at)} y1={RAIL + 3} y2={H - PAD.bottom}
            stroke={m.failed ? MARK_BAD : MARK_LINE} strokeOpacity={0.35} strokeWidth={1} strokeDasharray="2 4" />
          <circle cx={x(m.at)} cy={RAIL} r={3.5} fill={m.failed ? MARK_BAD : MARK_LINE} stroke="var(--color-panel)" strokeWidth={1.5} />
        </g>
      ))}
    </g>
  )
}

const MarkNotes = ({ list }: { list: ChartMark[] }) => (
  <>
    {list.map((m, i) => (
      <div key={i} className="mt-1.5 max-w-72 border-t border-line pt-1.5">
        <div className="flex items-center gap-1.5 font-medium text-zinc-100">
          <span className={`size-1.5 shrink-0 rounded-full ${m.band || m.failed ? 'bg-red-400' : 'bg-zinc-400'}`} />{m.label}
        </div>
        {m.detail && <div className="mt-0.5 text-zinc-400">{m.detail}</div>}
      </div>
    ))}
  </>
)

// Legend is under the plot, so that charts beside each other line up.
function Legend({ shown, items = [], line }: { shown: Placed; items?: { label: string; color: string }[]; line?: boolean }) {
  const names = [...new Set(shown.bands.map((m) => m.label))]
  if (shown.lines.length + shown.bands.length + items.length === 0) return null
  return (
    <div className="mt-2 flex flex-wrap items-center gap-x-3.5 gap-y-1 text-2xs text-zinc-400">
      {items.map((p) => <span key={p.label} className="flex items-center gap-1.5"><span className={line ? 'h-0.5 w-3 rounded-full' : 'size-2 rounded-sm'} style={{ background: p.color }} />{p.label}</span>)}
      {shown.lines.length > 0 && <span className="flex shrink-0 items-center gap-1.5"><span className="size-1.5 rounded-full" style={{ background: MARK_LINE }} />Deploy or change</span>}
      {shown.bands.length > 0 && (
        <span className="flex min-w-0 items-center gap-1.5"><span className="h-[3px] w-3 shrink-0 rounded-full" style={{ background: MARK_BAD }} />
          <span className="min-w-0 truncate" title={names.join('\n')}>{names.length === 1 ? names[0] : `${names.length} alerts`}</span>
        </span>
      )}
    </div>
  )
}

// Grid is the hairlines and their numbers; only the ground is a full line.
const Grid = ({ ticks, y, right, format }: { ticks: number[]; y: (v: number) => number; right: number; format: (v: number) => string }) => (
  <>
    {ticks.map((v, i) => (
      <g key={v}>
        <line x1={PAD.left} x2={right} y1={y(v)} y2={y(v)} stroke="var(--color-line)" strokeWidth={1} strokeOpacity={i === 0 ? 1 : 0.55} />
        <text x={PAD.left - 8} y={y(v)} dy="0.32em" textAnchor="end" className="fill-zinc-500 text-2xs tabular-nums">{format(v)}</text>
      </g>
    ))}
  </>
)

const DAY_AND_HALF = 36 * 3600_000
const axisTime = (t: number, span: number) => (span > DAY_AND_HALF ? shortDay(t) : clock(t))

// StackBars counts things over time: one bar a step, its parts stacked in the
// order given. A part that is there at all is at least 2px high, so that one
// failure among thousands can be seen.
// A quiet part is left out of a bar it is under 1% of: drawn as thin as a line
// can be, a few failures in thousands would look like many. The tooltip has it.
export type BarPart = { label: string; note?: string; color: string; values: number[]; quiet?: boolean }

export function StackBars({ title, value, more, times, step, parts, format, loading, marks, head, onSelect }: {
  title: string
  value?: ReactNode
  more?: ReactNode // at the end of its heading
  times: number[] // ms, the start of every step
  step: number // seconds
  parts: BarPart[]
  format: (v: number) => string
  loading?: boolean
  marks?: ChartMark[]
  // head stands in place of the heading, the legend and the card around it.
  head?: ReactNode
  // onSelect gets the time that was clicked or dragged over, in ms.
  onSelect?: (from: number, to: number) => void
}) {
  const { box, width } = useWidth()
  const H = useContext(ChartHeight)
  const [hover, setHover] = useState<number | null>(null)
  const [held, setHeld] = useState<number | null>(null)
  const sums = useMemo(() => times.map((_, i) => parts.reduce((n, p) => n + p.values[i], 0)), [times, parts])
  const n = times.length
  const t0 = times[0] ?? 0
  const t1 = (times[n - 1] ?? 0) + step * 1000
  const every = niceTicks(Math.max(4, ...sums)).filter(Number.isInteger)
  const top = every[every.length - 1]
  // Between the ground and the top there is no room in a low one.
  const ticks = H < 100 ? [0, top] : every
  const iw = width - PAD.left - PAD.right
  const ih = H - PAD.top - PAD.bottom
  const x = (t: number) => PAD.left + ((t - t0) / (t1 - t0)) * iw
  const y = (v: number) => PAD.top + ih - (v / top) * ih
  const slot = n ? iw / n : 0
  const gap = slot > 6 ? 2 : 1
  const shown = placed(marks, t0, t1)
  const h = hover !== null && hover < n ? hover : null
  const keys = (e: KeyboardEvent) => {
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault()
      setHover((v) => (v === null ? n - 1 : Math.min(n - 1, Math.max(0, v + (e.key === 'ArrowLeft' ? -1 : 1)))))
    } else if (e.key === 'Escape') {
      setHover(null)
      setHeld(null)
    } else if (e.key === 'Enter' && h !== null) onSelect?.(times[h], times[h] + step * 1000)
  }
  const pick = (e: PointerEvent<SVGRectElement>) => {
    const r = e.currentTarget.getBoundingClientRect()
    const i = Math.min(n - 1, Math.max(0, Math.floor(((e.clientX - r.left) / r.width) * n)))
    setHover(i)
    return i
  }
  const from = held === null || h === null ? h : Math.min(held, h)
  const to = held === null || h === null ? h : Math.max(held, h)
  const used = parts.filter((p) => p.values.some((v) => v > 0))
  return (
    <section className={head ? '' : 'card rounded-xl border border-line bg-panel p-4'}>
      {head ?? (
        <div className="mb-2 flex flex-wrap items-baseline gap-x-3 gap-y-1">
          <h4 className="text-xs font-medium text-zinc-400">{title}</h4>
          {value !== undefined && <span className="text-sm font-semibold tabular-nums text-zinc-100">{value}</span>}
          {more && <span className="ml-auto flex items-center gap-2 self-center text-xs text-zinc-500">{more}</span>}
        </div>
      )}
      <div ref={box} className={`relative transition-opacity ${loading ? 'opacity-60' : ''}`} style={{ height: H }}
        tabIndex={0} onKeyDown={keys} onBlur={() => setHover(null)} role="img" aria-label={`${title} chart. Use the arrow keys to read values${onSelect ? ', and Enter to look at that time' : ''}.`}>
        {width > 80 && n > 0 && (
          <svg width={width} height={H} className="block overflow-visible">
            <Grid ticks={ticks} y={y} right={width - PAD.right} format={format} />
            {[t0, (t0 + t1) / 2, t1].map((t, i) => (
              <text key={i} x={x(t)} y={H - 4} textAnchor={i === 0 ? 'start' : i === 2 ? 'end' : 'middle'} className="fill-zinc-500 text-2xs tabular-nums">{axisTime(t, t1 - t0)}</text>
            ))}
            {from !== null && to !== null && <rect x={x(times[from])} y={PAD.top} width={slot * (to - from + 1)} height={ih} className="fill-zinc-500" fillOpacity={0.15} />}
            {times.map((t, i) => {
              let from = y(0)
              return parts.map((p) => {
                const v = p.values[i]
                if (!v || (p.quiet && v < sums[i] * 0.01)) return null
                const tall = Math.max(2, (v / top) * ih)
                from -= tall
                // The surface shows between the parts of a bar.
                const cut = from + tall < y(0) && tall > 3 ? 1 : 0
                return <rect key={`${t}${p.label}`} x={x(t) + gap / 2} y={from} width={Math.max(1, slot - gap)} height={tall - cut} rx={slot > 8 ? 1.5 : 0} fill={p.color} />
              })
            })}
            <MarkLayer shown={shown} x={x} t0={t0} t1={t1} />
            <rect x={PAD.left} y={0} width={iw} height={H} fill="transparent" onPointerMove={pick} className={onSelect && 'cursor-pointer touch-pan-y'}
              onPointerDown={(e) => {
                const i = pick(e)
                if (!onSelect || e.button !== 0) return
                e.currentTarget.setPointerCapture(e.pointerId)
                setHeld(i)
              }}
              onPointerUp={(e) => {
                if (held === null) return
                const i = pick(e)
                setHeld(null)
                onSelect?.(times[Math.min(held, i)], times[Math.max(held, i)] + step * 1000)
              }}
              onPointerCancel={() => setHeld(null)} onPointerLeave={() => { setHover(null); setHeld(null) }} />
          </svg>
        )}
        {h !== null && width > 80 && (
          <div className="pointer-events-none absolute top-1 z-10 min-w-36 rounded-lg border border-line-strong bg-raised px-2.5 py-2 text-xs shadow-lg"
            style={x(times[h]) > width / 2 ? { right: width - x(times[h]) + 8 } : { left: x(times[h]) + slot + 8 }}>
            <div className="mb-1 whitespace-nowrap text-2xs text-zinc-500">{step < 60 ? `${shortDay(times[h])}, ${clockSeconds(times[h])}` : dayClock(times[h])} to {step < 60 ? clockSeconds(times[h] + step * 1000) : axisTime(times[h] + step * 1000, 0)}</div>
            {sums[h] === 0 && <div className="text-zinc-400">None</div>}
            {[...parts].reverse().filter((p) => p.values[h] > 0).map((p) => (
              <div key={p.label} className="flex items-center gap-2 whitespace-nowrap">
                <span className="size-2 shrink-0 rounded-sm" style={{ background: p.color }} />
                <span className="font-semibold tabular-nums text-zinc-100">{format(p.values[h])}</span>
                <span className="text-zinc-500">{p.label}{p.note && ` (${p.note})`}</span>
              </div>
            ))}
            <MarkNotes list={during(shown, times[h], times[h] + step * 1000)} />
          </div>
        )}
      </div>
      {!head && <Legend shown={shown} items={used} />}
    </section>
  )
}

export function TimeChart({ title, value, more, times, step, series, format, minTop = 0, reference, loading, binary, marks, domain }: {
  title: string
  // value is the headline beside the title: usually the newest reading.
  value?: ReactNode
  more?: ReactNode // at the end of its heading
  times: number[] // ms, ascending
  step: number // seconds between points
  series: ChartSeries[]
  format: (v: number) => string
  // minTop keeps a near-flat series from filling the height, e.g. 100 for %.
  minTop?: number
  // reference draws a labelled hairline, such as a memory limit.
  reference?: { value: number; label: string }
  loading?: boolean
  // binary steps the axis in powers of 1024, for bytes.
  binary?: boolean
  marks?: ChartMark[]
  // domain fixes the time axis, for a chart that has to line up with another.
  domain?: [number, number]
}) {
  const { box, width } = useWidth()
  const H = useContext(ChartHeight)
  const wash = useId()
  const [hover, setHover] = useState<number | null>(null)

  const geo = useMemo(() => {
    if (!times.length || width < 80) return null
    const t0 = domain?.[0] ?? times[0]
    const t1 = domain?.[1] ?? Math.max(times[times.length - 1], t0 + step * 1000)
    let top = Math.max(minTop, reference?.value ?? 0)
    for (const s of series) for (const v of s.values) top = Math.max(top, v)
    const unit = binary && top >= 1024 ? 1024 ** Math.floor(Math.log(top) / Math.log(1024)) : 1
    const ticks = niceTicks(top / unit).map((v) => v * unit)
    top = ticks[ticks.length - 1] || 1
    const iw = width - PAD.left - PAD.right
    const ih = H - PAD.top - PAD.bottom
    const x = (t: number) => PAD.left + ((t - t0) / (t1 - t0)) * iw
    const y = (v: number) => PAD.top + ih - (v / top) * ih
    // A missing minute (the agent was away) breaks the line.
    const gap = step * 1000 * 1.5
    const paths = series.map((s) => {
      let line = ''
      let area = ''
      let runStart = -1
      const close = (i: number) => {
        if (runStart < 0) return
        area += `L${x(times[i]).toFixed(1)},${y(0)}L${x(times[runStart]).toFixed(1)},${y(0)}Z`
      }
      s.values.forEach((v, i) => {
        const p = `${x(times[i]).toFixed(1)},${y(v).toFixed(1)}`
        if (i === 0 || times[i] - times[i - 1] > gap) {
          if (i > 0) close(i - 1)
          runStart = i
          // A point with no neighbours shows as a dot.
          line += `M${p}h0`
          area += `M${p}`
        } else {
          line += `L${p}`
          area += `L${p}`
        }
      })
      close(s.values.length - 1)
      return { line, area }
    })
    return { x, y, ticks, t0, t1, paths, iw }
  }, [times, width, step, series, minTop, H, reference?.value, binary, domain?.[0], domain?.[1]])

  const shown = useMemo(() => placed(geo ? marks : undefined, geo?.t0 ?? 0, geo?.t1 ?? 0), [geo, marks])
  const half = (step * 1000) / 2

  const pick = (e: PointerEvent<SVGRectElement>) => {
    if (!geo) return
    const r = e.currentTarget.getBoundingClientRect()
    const t = geo.t0 + ((e.clientX - r.left) / r.width) * (geo.t1 - geo.t0)
    setHover(nearest(times, t))
  }
  const keys = (e: KeyboardEvent) => {
    if (!times.length) return
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault()
      const d = e.key === 'ArrowLeft' ? -1 : 1
      setHover((h) => Math.min(times.length - 1, Math.max(0, (h ?? times.length - 1) + (h === null ? 0 : d))))
    } else if (e.key === 'Escape') setHover(null)
  }

  const h = hover !== null && hover < times.length ? hover : null

  return (
    <section className="card rounded-xl border border-line bg-panel p-4">
      <div className="mb-2 flex items-baseline gap-3">
        <h4 className="text-xs font-medium text-zinc-400">{title}</h4>
        {value !== undefined && <span className="text-sm font-semibold tabular-nums text-zinc-100">{value}</span>}
        {more && <span className="ml-auto flex items-center gap-2 self-center text-xs text-zinc-500">{more}</span>}
      </div>
      <div ref={box} className={`relative transition-opacity ${loading ? 'opacity-60' : ''}`} style={{ height: H }}
        tabIndex={times.length ? 0 : -1} onKeyDown={keys} onBlur={() => setHover(null)}
        role="img" aria-label={`${title} chart. Use the arrow keys to read values.`}>
        {!times.length && <div className="grid h-full place-items-center text-xs text-zinc-500">No data in this range yet.</div>}
        {geo && (
          <svg width={width} height={H} className="block overflow-visible">
            <Grid ticks={geo.ticks} y={geo.y} right={width - PAD.right} format={format} />
            {[geo.t0, (geo.t0 + geo.t1) / 2, geo.t1].map((t, i) => (
              <text key={i} x={geo.x(t)} y={H - 4} textAnchor={i === 0 ? 'start' : i === 2 ? 'end' : 'middle'} className="fill-zinc-500 text-2xs tabular-nums">{axisTime(t, geo.t1 - geo.t0)}</text>
            ))}
            {reference && reference.value > 0 && (
              <g>
                <line x1={PAD.left} x2={width - PAD.right} y1={geo.y(reference.value)} y2={geo.y(reference.value)} stroke="var(--color-line-strong)" strokeWidth={1} />
                <text x={width - PAD.right} y={geo.y(reference.value) - 4} textAnchor="end" className="fill-zinc-400 text-2xs">{reference.label}</text>
              </g>
            )}
            <MarkLayer shown={shown} x={geo.x} t0={geo.t0} t1={geo.t1} />
            {series.length === 1 && (
              <>
                <linearGradient id={wash} x1="0" x2="0" y1="0" y2="1"><stop offset="0" stopColor={SERIES[0]} stopOpacity={0.28} /><stop offset="1" stopColor={SERIES[0]} stopOpacity={0.02} /></linearGradient>
                <path d={geo.paths[0].area} fill={`url(#${wash})`} />
              </>
            )}
            {geo.paths.map((p, i) => (
              <path key={i} d={p.line} fill="none" stroke={SERIES[i]} strokeWidth={1.75} strokeLinejoin="round" strokeLinecap="round" />
            ))}
            {h !== null && (
              <g pointerEvents="none">
                <line x1={geo.x(times[h])} x2={geo.x(times[h])} y1={PAD.top} y2={H - PAD.bottom} stroke="var(--color-line-strong)" strokeWidth={1} />
                {series.map((s, i) => (
                  <circle key={i} cx={geo.x(times[h])} cy={geo.y(s.values[h])} r={4} fill={SERIES[i]} stroke="var(--color-panel)" strokeWidth={2} />
                ))}
              </g>
            )}
            <rect x={PAD.left} y={0} width={geo.iw} height={H} fill="transparent"
              onPointerMove={pick} onPointerDown={pick} onPointerLeave={() => setHover(null)} />
          </svg>
        )}
        {geo && h !== null && (
          <div className="pointer-events-none absolute top-1 z-10 min-w-32 rounded-lg border border-line-strong bg-raised px-2.5 py-2 text-xs shadow-lg"
            style={geo.x(times[h]) > width / 2 ? { right: width - geo.x(times[h]) + 10 } : { left: geo.x(times[h]) + 10 }}>
            <div className="mb-1 text-2xs text-zinc-500">{dayClock(times[h])}</div>
            {series.map((s, i) => (
              <div key={s.label} className="flex items-center gap-2">
                <span className="h-0.5 w-3 shrink-0 rounded-full" style={{ background: SERIES[i] }} />
                <span className="font-semibold tabular-nums text-zinc-100">{format(s.values[h])}</span>
                <span className="text-zinc-500">{s.label}</span>
              </div>
            ))}
            <MarkNotes list={during(shown, times[h] - half, times[h] + half)} />
          </div>
        )}
      </div>
      <Legend shown={shown} line items={series.length > 1 ? series.map((s, i) => ({ label: s.label, color: SERIES[i] })) : []} />
    </section>
  )
}

// Sparkline is a small line without axes, for a row of a table: the number
// beside it is what it ends at. top is what its full height stands for.
export function Sparkline({ times, values, step, top, minTop = 0, label }: { times: number[]; values: number[]; step: number; top?: number; minTop?: number; label: string }) {
  const w = 200
  const h = 28
  if (values.length < 2) return <span className="h-7 min-w-16 flex-1 max-sm:hidden" />
  const t0 = times[0]
  const span = times[times.length - 1] - t0 || 1
  const max = Math.max(...values)
  const full = Math.max(top ?? max * 1.15, max, minTop) || 1
  let d = ''
  values.forEach((v, i) => {
    const gap = i === 0 || times[i] - times[i - 1] > step * 1500
    d += `${gap ? 'M' : 'L'}${(((times[i] - t0) / span) * w).toFixed(1)},${(h - 1.5 - (v / full) * (h - 3)).toFixed(1)}`
  })
  return (
    <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" role="img" aria-label={label} className="h-7 w-full min-w-16 max-w-72 flex-1 3xl:max-w-none max-sm:mt-1 max-sm:h-5">
      <path d={d} fill="none" stroke={SERIES[0]} strokeWidth={1.75} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
    </svg>
  )
}

// Meter is a figure with a bar: a share of a whole, such as a disk.
export function Meter({ title, used, total, format }: { title: string; used: number; total: number; format: (v: number) => string }) {
  const share = total > 0 ? used / total : 0
  const tone = share > 0.9 ? 'bg-rose-500' : share > 0.75 ? 'bg-amber-500' : 'bg-(--chart-1)'
  return (
    <section className="card rounded-xl border border-line bg-panel p-4">
      <div className="flex items-baseline gap-3">
        <h4 className="text-xs font-medium text-zinc-400">{title}</h4>
        <span className="text-sm font-semibold tabular-nums text-zinc-100">{Math.round(share * 100)}%</span>
        <span className="ml-auto text-xs tabular-nums text-zinc-500">{format(used)} of {format(total)}</span>
      </div>
      <div className="mt-3 h-2 overflow-hidden rounded-full bg-raised" role="meter" aria-valuemin={0} aria-valuemax={total} aria-valuenow={used} aria-label={title}>
        <div className={`h-full rounded-full ${tone}`} style={{ width: `${Math.min(100, share * 100)}%` }} />
      </div>
      {share > 0.9 && <p className="mt-2 text-xs text-rose-300">Over 90% full.</p>}
    </section>
  )
}

function nearest(times: number[], t: number): number {
  let lo = 0
  let hi = times.length - 1
  while (hi - lo > 1) {
    const mid = (lo + hi) >> 1
    if (times[mid] < t) lo = mid
    else hi = mid
  }
  return Math.abs(times[lo] - t) <= Math.abs(times[hi] - t) ? lo : hi
}

// niceTicks returns 0 and two or three round steps up to at least top.
export function niceTicks(top: number): number[] {
  if (!(top > 0)) return [0, 1]
  const raw = top / 3
  const mag = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s * 3 >= top) ?? 10 * mag
  const out: number[] = []
  for (let v = 0; v < top + step * 0.001; v += step) out.push(v)
  if (out[out.length - 1] < top) out.push(out[out.length - 1] + step)
  return out
}

export const bytes = (n: number) => {
  if (n < 1024) return `${Math.round(n)} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

export const percent = (v: number) => `${v === 0 ? 0 : v >= 10 ? Math.round(v) : v.toFixed(1)}%`
