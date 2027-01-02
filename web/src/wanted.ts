import { useEffect, useRef } from 'react'
import type { Opens } from './find'

// What the search box wants the page at a path to open, such as the dialog for
// a new project. The page may not be there yet, so it is kept until it is.
let wanted: { what: Opens; at: string; until: number } | undefined

// want says whether the page is there, and opened it.
export function want(what: Opens, at: string): boolean {
  wanted = { what, at, until: Date.now() + 10_000 }
  window.dispatchEvent(new Event('dokforge:want'))
  return !wanted
}

// useWanted opens what is asked for, now or while the page is there.
export function useWanted(at: string, open: Partial<Record<Opens, () => void>>) {
  const how = useRef(open)
  useEffect(() => { how.current = open })
  useEffect(() => {
    const on = () => {
      const now = wanted?.at === at && Date.now() < wanted.until ? how.current[wanted.what] : undefined
      if (!now) return
      wanted = undefined
      now()
    }
    on()
    window.addEventListener('dokforge:want', on)
    return () => window.removeEventListener('dokforge:want', on)
  }, [at])
}
