import { Suspense, useEffect, useState } from 'react'
import { forget } from './asking'
import { later } from './later'
import { Overlay, typing } from './ui'

// SearchBox opens the ⌘K palette. The palette is a file of its own, which
// comes once the page is there; until then the box takes what is typed.

const Palette = later(() => import('./Palette'), 'Palette')

export function SearchBox({ onSignOut }: { onSignOut: () => void }) {
  const [open, setOpen] = useState(false)
  const [early, setEarly] = useState('')
  // A conversation with Claude ends with the session.
  useEffect(() => forget, [])
  useEffect(() => {
    const show = () => { setEarly(''); setOpen(true) }
    const onKey = (e: KeyboardEvent) => {
      if ((e.key === 'k' && (e.metaKey || e.ctrlKey)) || (e.key === '/' && !typing(e))) {
        e.preventDefault()
        if (document.querySelector('[role=dialog]')) setOpen(false)
        else show()
      }
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('dokforge:palette', show)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('dokforge:palette', show)
    }
  }, [])
  if (!open) return null
  const close = () => setOpen(false)
  return (
    <Suspense fallback={
      <Overlay label="Command palette" focus={() => undefined} onClose={close} className="mt-[12vh] max-w-xl rounded-xl">
        <input autoFocus value={early} onChange={(e) => setEarly(e.target.value)} aria-label="Search" className="w-full bg-transparent px-4 py-3.5 text-base focus:outline-none" />
      </Overlay>
    }>
      <Palette text={early} onClose={close} onSignOut={onSignOut} />
    </Suspense>
  )
}
