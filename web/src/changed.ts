// changed is the fields of after that are not as in before, at any depth. A
// form sends only those, so that it does not put back what somebody else
// changed while it was open.
export function changed<T extends object>(before: T, after: T): Partial<T> {
  const out: Partial<T> = {}
  for (const k of Object.keys(after) as (keyof T)[]) if (text(before[k]) !== text(after[k])) out[k] = after[k]
  return out
}

const text = (v: unknown) => JSON.stringify(v, (_, x) => (x && typeof x === 'object' && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort(([a], [b]) => (a < b ? -1 : 1))) : x)) ?? ''
