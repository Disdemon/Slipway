import { useLayoutEffect, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react'
import { setPrefs, usePrefs } from '../prefs'

// PanelFrame holds what is open beside the map. Its edge can be dragged, and
// it can be a full page (docs/adr/0094-whole-screen.md).

const LEAST = 560
// Less of the map than this is no use, so the panel then covers it.
const MAP = 240

// usual is a panel's width until someone drags it: as wide as its content
// needs, more on a large monitor, and on a small one with two cards of the map
// beside it.
function usual(room: number, wide: boolean): number {
  if (wide) return Math.max(LEAST, Math.min(room * 0.7, 1600))
  return Math.min(Math.max(820, Math.min(room * 0.45, 1200)), Math.max(640, room - 500))
}

export function PanelFrame({ label, wide = false, children }: { label: string; wide?: boolean; children: ReactNode }) {
  const { panelWidth, panelFull } = usePrefs()
  const box = useRef<HTMLElement>(null)
  const [room, setRoom] = useState(0)
  // drag is the width under the pointer, until it is let go.
  const [drag, setDrag] = useState<number | null>(null)
  const moved = useRef(false)
  useLayoutEffect(() => {
    const parent = box.current?.parentElement
    if (!parent) return
    const measure = () => setRoom(parent.clientWidth)
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(parent)
    return () => ro.disconnect()
  }, [])

  // A width chosen in a larger window leaves some of the map in this one.
  const wish = Math.round(Math.max(LEAST, drag ?? (panelWidth ? Math.min(panelWidth, room - MAP) : usual(room, wide))))
  const covers = room - wish < MAP
  const full = drag === null ? !!panelFull || covers : covers

  const down = (e: PointerEvent<HTMLElement>) => {
    if (e.button !== 0) return
    moved.current = false
    e.preventDefault()
    e.currentTarget.setPointerCapture(e.pointerId)
    setDrag(wish)
  }
  const move = (e: PointerEvent) => {
    if (drag === null || !box.current?.parentElement) return
    moved.current = true
    setDrag(Math.max(LEAST, box.current.parentElement.getBoundingClientRect().right - e.clientX))
  }
  const up = () => {
    if (drag === null) return
    if (!moved.current) { /* a click, or half of a double click */ } else if (covers) setPrefs({ panelFull: true })
    else setPrefs({ panelWidth: Math.round(drag) })
    setDrag(null)
  }
  const key = (e: KeyboardEvent) => {
    const by = { ArrowLeft: 40, ArrowRight: -40 }[e.key]
    if (!by) return
    e.preventDefault()
    setPrefs({ panelWidth: Math.min(room - MAP, Math.max(LEAST, wish + by)) })
  }

  return (
    <aside ref={box} aria-label={label} style={full ? undefined : { width: wish }}
      className={`slide-in z-20 ${drag === null ? '' : 'select-none'} flex flex-col bg-panel ${full ? 'absolute inset-0' : 'relative shrink-0 border-l border-line-strong shadow-[-24px_0_60px_var(--panel-shadow)]'}`}>
      {(!full || drag !== null) && (
        <div role="separator" aria-orientation="vertical" aria-label="Width of the panel" aria-valuemin={LEAST} aria-valuemax={Math.max(LEAST, room - MAP)} aria-valuenow={wish} tabIndex={0}
          title="Drag to resize, double-click to reset" onPointerDown={down} onPointerMove={move} onPointerUp={up} onPointerCancel={() => setDrag(null)}
          onDoubleClick={() => setPrefs({ panelWidth: undefined })} onKeyDown={key}
          className="group absolute inset-y-0 -left-1.5 z-30 flex w-3 cursor-col-resize touch-none items-center justify-center focus:outline-none">
          <span className={`h-full w-0.5 transition-colors ${drag !== null ? 'bg-accent' : 'group-hover:bg-accent/70 group-focus-visible:bg-accent'}`} />
          <span aria-hidden className={`absolute h-14 w-1.5 rounded-full border border-zinc-500 bg-zinc-600 transition-colors ${drag !== null ? '!border-accent !bg-accent' : 'group-hover:border-accent group-hover:bg-accent'}`} />
        </div>
      )}
      {children}
    </aside>
  )
}
