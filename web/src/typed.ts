import { useState } from 'react'
import { changed } from './changed'

// useTyped is the fields of a form of something that is saved already. A
// field nobody touched shows what is saved now, also when somebody else
// changes it, and change has the others: what to save.
export function useTyped<T extends object>(saved: T) {
  const [typed, setTyped] = useState<Partial<T>>({})
  const change = changed(saved, { ...saved, ...typed })
  // What is saved, or typed back, is a field nobody touched again.
  if (Object.keys(typed).length > Object.keys(change).length) setTyped(change)
  return { now: { ...saved, ...typed }, change, set: (patch: Partial<T>) => setTyped((t) => ({ ...t, ...patch })), reset: () => setTyped({}) }
}
