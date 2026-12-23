import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react'

// Time-series charts for metrics (ADR-014). Thin 2px lines, a 10% wash under
// a lone series, solid hairline grid, and a crosshair that snaps to the
// nearest minute and reads every series out. Colours are the dark steps of
// the categorical palette, validated against the panel surface.

export const SERIES = ['#338ced', '#e76624'] as const

export type ChartSeries = { label: string; values: number[] }

// ChartMark is something that happened, drawn over a chart (ADR-043): a
// deploy or change is a dashed line at its minute, an alert a band from when
// it fired until it resolved. Hovering a minute lists what happened then.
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
const MARK_LINE = '#8d9ea1'
const MARK_BAD = '#f87171'

const H = 132
const PAD = { top: 8, right: 8, bottom: 20, left: 52 }

export function TimeChart({ title, value, times, step, series, format, minTop = 0, reference, loading, binary, marks }: {
  title: string
  // value is the headline beside the title: usually the newest reading.
  value?: ReactNode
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
}) {
  const box = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  const [hover, setHover] = useState<number | null>(null)
  useEffect(() => {
    const el = box.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => setWidth(Math.floor(e.contentRect.width)))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const geo = useMemo(() => {
    if (!times.length || width < 80) return null
    const t0 = times[0]
    const t1 = Math.max(times[times.length - 1], t0 + step * 1000)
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
          line += `M${p}`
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
  }, [times, width, step, series, minTop, reference?.value, binary])

  // The marks inside the range; a band is clipped to it.
  const shown = useMemo(() => {
    if (!geo || !marks?.length) return { lines: [] as ChartMark[], bands: [] as ChartMark[] }
    const lines = marks.filter((m) => !m.band && m.at >= geo.t0 && m.at <= geo.t1)
    const bands = marks.filter((m) => m.band && m.at <= geo.t1 && (m.until ?? Infinity) >= geo.t0)
    return { lines, bands }
  }, [geo, marks])
  const names = [...new Set(shown.bands.map((m) => m.label))]
  // What happened in the hovered minute: lines within half a step, and the
  // bands over it.
  const at = (i: number) => {
    const t = times[i]
    const half = (step * 1000) / 2
    return [
      ...shown.lines.filter((m) => Math.abs(m.at - t) <= half),
      ...shown.bands.filter((m) => m.at - half <= t && (m.until ?? Infinity) + half >= t),
    ]
  }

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

  const span = times.length ? times[times.length - 1] - times[0] : 0
  const tickTime = (t: number) => new Date(t).toLocaleString(undefined, span > 36 * 3600_000
    ? { month: 'short', day: 'numeric' }
    : { hour: '2-digit', minute: '2-digit' })
  const h = hover !== null && hover < times.length ? hover : null

  return (
    <section className="rounded-xl border border-line bg-panel p-4">
      <div className="mb-2 flex items-baseline gap-3">
        <h4 className="text-xs font-medium text-zinc-400">{title}</h4>
        {value !== undefined && <span className="text-sm font-semibold tabular-nums text-zinc-100">{value}</span>}
        {series.length > 1 && (
          <div className="ml-auto flex items-center gap-3 text-[11px] text-zinc-400">
            {series.map((s, i) => (
              <span key={s.label} className="flex items-center gap-1.5">
                <span className="h-0.5 w-3 rounded-full" style={{ background: SERIES[i] }} />{s.label}
              </span>
            ))}
          </div>
        )}
      </div>
      <div ref={box} className={`relative transition-opacity ${loading ? 'opacity-60' : ''}`} style={{ height: H }}
        tabIndex={times.length ? 0 : -1} onKeyDown={keys} onBlur={() => setHover(null)}
        role="img" aria-label={`${title} chart. Use the arrow keys to read values.`}>
        {!times.length && <div className="grid h-full place-items-center text-xs text-zinc-500">No data in this range yet.</div>}
        {geo && (
          <svg width={width} height={H} className="block overflow-visible">
            {geo.ticks.map((v) => (
              <g key={v}>
                <line x1={PAD.left} x2={width - PAD.right} y1={geo.y(v)} y2={geo.y(v)} stroke="var(--color-line)" strokeWidth={1} />
                <text x={PAD.left - 8} y={geo.y(v)} dy="0.32em" textAnchor="end" className="fill-zinc-500 text-[10px] tabular-nums">{format(v)}</text>
              </g>
            ))}
            {[geo.t0, (geo.t0 + geo.t1) / 2, geo.t1].map((t, i) => (
              <text key={i} x={geo.x(t)} y={H - 4} textAnchor={i === 0 ? 'start' : i === 2 ? 'end' : 'middle'} className="fill-zinc-500 text-[10px] tabular-nums">{tickTime(t)}</text>
            ))}
            {reference && reference.value > 0 && (
              <g>
                <line x1={PAD.left} x2={width - PAD.right} y1={geo.y(reference.value)} y2={geo.y(reference.value)} stroke="var(--color-line-strong)" strokeWidth={1} />
                <text x={width - PAD.right} y={geo.y(reference.value) - 4} textAnchor="end" className="fill-zinc-400 text-[10px]">{reference.label}</text>
              </g>
            )}
            {shown.bands.map((m, i) => {
              const x0 = geo.x(Math.max(m.at, geo.t0))
              const x1 = geo.x(Math.min(m.until ?? geo.t1, geo.t1))
              return (
                <g key={`b${i}`} pointerEvents="none">
                  <rect x={x0} y={PAD.top} width={Math.max(2, x1 - x0)} height={H - PAD.top - PAD.bottom} fill={MARK_BAD} fillOpacity={0.1} />
                  <rect x={x0} y={PAD.top} width={Math.max(2, x1 - x0)} height={2} fill={MARK_BAD} fillOpacity={0.7} />
                </g>
              )
            })}
            {shown.lines.map((m, i) => (
              <g key={`l${i}`} pointerEvents="none">
                <line x1={geo.x(m.at)} x2={geo.x(m.at)} y1={PAD.top} y2={H - PAD.bottom}
                  stroke={m.failed ? MARK_BAD : MARK_LINE} strokeOpacity={0.7} strokeWidth={1} strokeDasharray="3 3" />
                <circle cx={geo.x(m.at)} cy={PAD.top} r={3} fill={m.failed ? MARK_BAD : MARK_LINE} stroke="var(--color-panel)" strokeWidth={2} />
              </g>
            ))}
            {series.length === 1 && <path d={geo.paths[0].area} fill={SERIES[0]} fillOpacity={0.1} />}
            {geo.paths.map((p, i) => (
              <path key={i} d={p.line} fill="none" stroke={SERIES[i]} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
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
            <div className="mb-1 text-[11px] text-zinc-500">{new Date(times[h]).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</div>
            {series.map((s, i) => (
              <div key={s.label} className="flex items-center gap-2">
                <span className="h-0.5 w-3 shrink-0 rounded-full" style={{ background: SERIES[i] }} />
                <span className="font-semibold tabular-nums text-zinc-100">{format(s.values[h])}</span>
                <span className="text-zinc-500">{s.label}</span>
              </div>
            ))}
            {at(h).map((m, i) => (
              <div key={i} className="mt-1.5 max-w-72 border-t border-line pt-1.5">
                <div className="flex items-center gap-1.5 font-medium text-zinc-100">
                  <span className={`size-1.5 shrink-0 rounded-full ${m.band || m.failed ? 'bg-red-400' : 'bg-zinc-400'}`} />{m.label}
                </div>
                {m.detail && <div className="mt-0.5 text-zinc-400">{m.detail}</div>}
              </div>
            ))}
          </div>
        )}
      </div>
      {shown.lines.length + shown.bands.length > 0 && (
        <div className="mt-1 flex items-center gap-3 text-[11px] text-zinc-500">
          {shown.lines.length > 0 && (
            <span className="flex shrink-0 items-center gap-1.5"><span className="h-3 border-l border-dashed border-zinc-400" />Deploy or change</span>
          )}
          {shown.bands.length > 0 && (
            <span className="flex min-w-0 items-center gap-1.5"><span className="h-2.5 w-2 shrink-0 rounded-sm bg-red-400/60" />
              <span className="min-w-0 truncate" title={names.join('\n')}>{names.length === 1 ? names[0] : `${names.length} alerts: hover to see them`}</span>
            </span>
          )}
        </div>
      )}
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
    <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" role="img" aria-label={label} className="h-7 w-full min-w-16 max-w-72 flex-1 max-sm:mt-1 max-sm:h-5">
      <path d={d} fill="none" stroke={SERIES[0]} strokeWidth={1.75} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
    </svg>
  )
}

// Meter is a figure with a bar: a share of a whole, such as a disk.
export function Meter({ title, used, total, format }: { title: string; used: number; total: number; format: (v: number) => string }) {
  const share = total > 0 ? used / total : 0
  const tone = share > 0.9 ? 'bg-rose-500' : share > 0.75 ? 'bg-amber-500' : 'bg-[#338ced]'
  return (
    <section className="rounded-xl border border-line bg-panel p-4">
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
