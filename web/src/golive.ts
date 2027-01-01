import type { Deploy, Service } from './api'

// The first time an app is online is worth a line of its own, with its address
// and what to do next. It goes when somebody closes it, and after a day.

const KEY = 'slipway.live.seen'
const DAY = 86_400_000
const seen = (): string[] => { try { return JSON.parse(localStorage.getItem(KEY) ?? '[]') as string[] } catch { return [] } }

export const seeLive = (s: Pick<Service, 'id'>) => { try { localStorage.setItem(KEY, JSON.stringify([...seen(), s.id].slice(-200))) } catch { /* it is only said again */ } }

// justLive says that what runs is the first deploy that ever worked, and new.
export function justLive(s: Pick<Service, 'id' | 'deploy'>, deploys: Pick<Deploy, 'number' | 'status' | 'created_at' | 'finished_at'>[], now = Date.now()): boolean {
  const worked = deploys.filter((d) => d.status === 'succeeded' || d.status === 'superseded')
  return s.deploy.status === 'succeeded' && worked.length === 1 && worked[0].number === s.deploy.number
    && now - Date.parse(worked[0].finished_at ?? worked[0].created_at) < DAY && !seen().includes(s.id)
}
