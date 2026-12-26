import { useCallback, useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { GridLayout, useContainerWidth, type Layout, type LayoutItem } from 'react-grid-layout'
import 'react-grid-layout/css/styles.css'
import { COLUMNS, idOf, remove, type HomePanel } from '../home'
import { Icon } from '../ui'

// The grid Home stands on once somebody arranged it (ADR-097). Rows are 8
// pixels, and every panel leaves the gap below it free.
const ROW = 8
const GAP = 16
// While arranging, a strip above each panel has its name and buttons.
const STRIP = 5

// Tasks and what needs attention are as tall as they are, and are not there
// when there are none.
const fixed = (p: HomePanel) => p.kind === 'attention' || p.kind === 'todo'

export default function HomeGrid({ panels, editing, onChange, render, name, tools }: {
  panels: HomePanel[]
  editing: boolean
  onChange: (p: HomePanel[]) => void
  // height is what a panel somebody sized has, in pixels.
  render: (p: HomePanel, height?: number) => ReactNode
  name: (p: HomePanel) => string
  tools: (p: HomePanel) => ReactNode
}) {
  const { width, mounted, containerRef } = useContainerWidth({ measureBeforeMount: true })
  const [heights, setHeights] = useState<Record<string, number>>({})
  const measured = useCallback((id: string, h: number) => setHeights((v) => (v[id] === h ? v : { ...v, [id]: h })), [])
  const empty = (p: HomePanel) => heights[idOf(p)] === 0
  const rows = (p: HomePanel) => (empty(p) ? 9 : (!fixed(p) && p.tall) || Math.ceil(((heights[idOf(p)] ?? 240) + GAP) / ROW))

  const strip = editing ? STRIP : 0
  const shown = panels.filter((p) => editing || !empty(p))
  const layout: LayoutItem[] = shown.map((p) => ({ i: idOf(p), x: p.x, y: p.y, w: p.w, h: rows(p) + strip, minW: 3, minH: 12 + strip, ...(fixed(p) && { resizeHandles: ['e'] }) }))

  // take keeps where a drag left everything; a height only if it was pulled.
  const take = (next: Layout, before?: LayoutItem | null, after?: LayoutItem | null) => onChange(panels.map((p) => {
    const l = next.find((x) => x.i === idOf(p))
    if (!l) return p
    return { ...p, x: l.x, y: l.y, w: l.w, tall: before && after && after.i === l.i && after.h !== before.h ? after.h - strip : p.tall }
  }))

  const keys = (e: KeyboardEvent, p: HomePanel) => {
    const id = idOf(p)
    const change = (to: Partial<HomePanel>) => {
      e.preventDefault()
      onChange(panels.map((o) => (idOf(o) === id ? { ...o, ...to } : o)))
    }
    if ((e.key === 'Delete' || e.key === 'Backspace') && p.kind !== 'attention') return onChange(remove(panels, id))
    const [dx, dy] = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key] ?? [0, 0]
    if (!dx && !dy) return
    if (e.shiftKey) {
      if (dx) return change({ w: Math.max(3, Math.min(COLUMNS - p.x, p.w + dx)) })
      return fixed(p) ? undefined : change({ tall: Math.max(12, rows(p) + dy * 4) })
    }
    if (dx) return change({ x: Math.max(0, Math.min(COLUMNS - p.w, p.x + dx)) })
    // Up and down trade places with the next panel in the same columns.
    const near = panels.filter((o) => o !== p && o.x < p.x + p.w && p.x < o.x + o.w && (dy < 0 ? o.y <= p.y : o.y >= p.y))
      .sort((a, b) => (b.y - a.y) * -dy)[0]
    if (!near) return
    e.preventDefault()
    onChange(panels.map((o) => ({ ...o, y: idOf(o) === id ? near.y * 2 + 1 + dy : o.y * 2 + 1 })))
  }

  return (
    <div ref={containerRef} className={`home-grid ${editing ? 'arranging' : ''}`}>
      {mounted && (
        <GridLayout width={width} layout={layout} gridConfig={{ cols: COLUMNS, rowHeight: ROW, margin: [GAP, 0], containerPadding: [0, 0] }}
          dragConfig={{ enabled: editing, handle: '.home-handle' }} resizeConfig={{ enabled: editing, handles: ['se', 'e', 's'] }}
          onDragStop={(l) => take(l)} onResizeStop={take}>
          {shown.map((p) => {
            const height = !fixed(p) && p.tall ? p.tall * ROW - GAP : undefined
            return (
              <div key={idOf(p)}>
                {editing && <div style={{ height: STRIP * ROW }} />}
                <Measured id={idOf(p)} onHeight={measured} height={height} still={editing}>{render(p, height)}</Measured>
                {editing && (
                  <>
                    <div tabIndex={0} role="group" onKeyDown={(e) => keys(e, p)} aria-label={`${name(p)}. Arrow keys move it, with Shift they resize it${p.kind === 'attention' ? '' : ', Delete removes it'}.`}
                      className={`home-handle absolute inset-x-0 bottom-4 top-0 cursor-grab rounded-2xl border border-dashed border-zinc-500/70 hover:border-accent focus-visible:border-accent active:cursor-grabbing ${empty(p) ? 'bg-panel px-3.5 pt-11 text-xs text-zinc-500' : 'bg-panel/20'}`}>
                      {empty(p) && 'Shows up when there is something.'}
                    </div>
                    <div className="pointer-events-none absolute inset-x-0 top-0 z-10 flex h-10 items-center gap-1 pl-3 pr-2 text-xs text-zinc-300 [&_button]:pointer-events-auto">
                      <Icon name="grip" className="size-3.5 text-zinc-500" /><span className="mr-auto truncate">{name(p)}</span>
                      {tools(p)}
                      {!!height && (
                        <button type="button" title="As tall as what is in it" aria-label={`Make ${name(p)} as tall as what is in it`} onClick={() => onChange(panels.map((o) => (o === p ? { ...o, tall: undefined } : o)))}
                          className="rounded p-1 text-zinc-400 hover:bg-hover hover:text-zinc-100"><Icon name="fit" className="size-3.5" /></button>
                      )}
                      {p.kind !== 'attention' && (
                        <button type="button" title="Take it off Home" aria-label={`Take ${name(p)} off Home`} onClick={() => onChange(remove(panels, idOf(p)))}
                          className="rounded p-1 text-zinc-400 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>
                      )}
                    </div>
                  </>
                )}
              </div>
            )
          })}
        </GridLayout>
      )}
      {/* What is empty now waits here, and joins the rest once it is not. */}
      {!editing && <div className="h-0 overflow-hidden">{panels.filter(empty).map((p) => <Measured key={idOf(p)} id={idOf(p)} onHeight={measured}>{render(p)}</Measured>)}</div>}
    </div>
  )
}

function Measured({ id, onHeight, height, still, children }: { id: string; onHeight: (id: string, h: number) => void; height?: number; still?: boolean; children: ReactNode }) {
  const box = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const tell = () => onHeight(id, el.offsetHeight)
    tell()
    const ro = new ResizeObserver(tell)
    ro.observe(el)
    return () => ro.disconnect()
  }, [id, onHeight])
  return <div ref={box} inert={still} style={{ height }} className={height ? 'home-tall overflow-y-auto rounded-2xl' : ''}>{children}</div>
}
