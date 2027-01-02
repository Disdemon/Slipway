import { useEffect, useId, useState } from 'react'

// What somebody typed and has not saved. It outlives the form it is in, so
// that a deploy or a look at another tab does not take it, and leaving the
// page it belongs to asks first. It is kept in memory alone: it may be a secret.

type Draft = { at: string; what: string; value: unknown }
const drafts = new Map<string, Draft>()

// useDraft is useState for what is typed in a form of the page at, and its
// pages below. typed says whether the value is worth keeping; what names it.
export function useDraft<T>(key: string, { at, what, typed }: { at: string; what: string; typed: (v: T) => boolean }, start: () => T) {
  const [value, set] = useState<T>(() => (drafts.has(key) ? (drafts.get(key)!.value as T) : start()))
  const keep = typed(value)
  useEffect(() => {
    if (keep) drafts.set(key, { at, what, value })
    else drafts.delete(key)
  }, [key, at, what, value, keep])
  return [value, set] as const
}

// useUnsaved is for a small form that is not kept: leaving the page at asks,
// as long as the form is there with something typed in it.
export function useUnsaved(typed: boolean, { at, what }: { at: string; what: string }) {
  const key = useId()
  useEffect(() => {
    if (!typed) return
    drafts.set(key, { at, what, value: undefined })
    return () => void drafts.delete(key)
  }, [key, typed, at, what])
}

const within = (at: string, path: string) => path === at || path.startsWith(at + '/')

// lostAt names what would be lost by going to a path.
export const lostAt = (path: string) => [...new Set([...drafts.values()].filter((d) => !within(d.at, path)).map((d) => d.what))]

export function dropDrafts(path?: string) {
  for (const [k, d] of drafts) if (path === undefined || !within(d.at, path)) drafts.delete(k)
}

// dropDraft forgets one, as once it is saved or its service is gone.
export function dropDraft(key: string) {
  drafts.delete(key)
}

// draftsUnder is what is kept under the keys that start with prefix.
export const draftsUnder = <T>(prefix: string) => [...drafts].filter(([k]) => k.startsWith(prefix)).map(([, d]) => d.value as T)

// What this tab remembers of what was typed, such as the SQL of the Data tab,
// is for who is signed in: forgetTyped takes it with them.
export const typedKey = 'dokforge.typed.'
export function forgetTyped() {
  for (const k of Object.keys(sessionStorage)) if (k.startsWith(typedKey)) sessionStorage.removeItem(k)
}

// Closing or reloading the window asks in the browser's own words.
if (typeof window !== 'undefined') {
  window.addEventListener('beforeunload', (e) => {
    if (drafts.size) e.preventDefault()
  })
}
