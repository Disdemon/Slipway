// Every date and time in the dashboard is written here, so that logs, charts
// and lists agree: in the browser's language and with its clock, 24-hour or
// AM/PM, unless they chose one (pages/Appearance.tsx).

import { prefs, watchPrefs } from './prefs'

type When = string | number | Date

const HM: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
const DAY: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric' }

const made = new Map<string, Intl.DateTimeFormat>()
let hours = prefs().clock
watchPrefs(() => {
  if (hours === prefs().clock) return
  hours = prefs().clock
  made.clear()
})

// write formats a moment; making a formatter is slow, so each is kept.
function write(at: When, o: Intl.DateTimeFormatOptions): string {
  const key = JSON.stringify(o)
  let f = made.get(key)
  if (!f) made.set(key, f = new Intl.DateTimeFormat(undefined, hours && o.hour ? { ...o, hourCycle: hours === 24 ? 'h23' : 'h12' } : o))
  const d = new Date(at)
  return Number.isNaN(d.getTime()) ? '' : f.format(d)
}

/** 14:05 */
export const clock = (at: When) => write(at, HM)
/** 14:05:09, for lines that follow each other closely */
export const clockSeconds = (at: When) => write(at, { ...HM, second: '2-digit' })
/** Dec 25 */
export const shortDay = (at: When) => write(at, DAY)
/** Friday, Dec 25 */
export const longDay = (at: When) => write(at, { weekday: 'long', ...DAY })
/** Dec 25, 2026 */
export const fullDay = (at: When) => write(at, { ...DAY, year: 'numeric' })
/** Dec 25, 14:05 */
export const dayClock = (at: When) => write(at, { ...DAY, ...HM })
/** Dec 25, 2026, 14:05:09 */
export const exact = (at: When) => write(at, { ...DAY, year: 'numeric', ...HM, second: '2-digit' })

/** Fri, Dec 25, 14:05 in a time zone; the browser's if there is no such zone. */
export function zoned(at: When, timeZone?: string): string {
  const o = { weekday: 'short', ...DAY, ...HM } as const
  try {
    return write(at, { ...o, timeZone })
  } catch {
    return write(at, o)
  }
}
