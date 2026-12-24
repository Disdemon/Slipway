// Times and dice for the demo's made-up world.

export const MIN = 60_000
export const HOUR = 60 * MIN
export const DAY = 24 * HOUR
export const MiB = 2 ** 20
export const GiB = 2 ** 30

export const iso = (t: number) => new Date(t).toISOString()
export const ago = (ms: number) => iso(Date.now() - ms)
export const now = () => iso(Date.now())

// dice is a number from 0 to 1 that is always the same for the same words, so
// that asking again gives the same logs and the same charts.
export function dice(...of: (string | number)[]): number {
  let h = 2166136261
  for (const c of of.join('|')) h = Math.imul(h ^ c.charCodeAt(0), 16777619)
  h ^= h >>> 15
  h = Math.imul(h, 2246822519)
  h ^= h >>> 13
  h = Math.imul(h, 3266489917)
  return ((h ^ (h >>> 16)) >>> 0) / 2 ** 32
}

export const pick = <T,>(list: T[], ...of: (string | number)[]) => list[Math.floor(dice(...of) * list.length)]

export const hex = (length: number, ...of: (string | number)[]) => {
  let out = ''
  for (let i = 0; out.length < length; i++) out += Math.floor(dice(...of, i) * 2 ** 32).toString(16).padStart(8, '0')
  return out.slice(0, length)
}

export const clone = <T,>(v: T): T => (v === undefined ? v : structuredClone(v))
