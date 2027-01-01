import { api } from './api'
import { fetched } from './back'

// needed gets a part of the dashboard that is in a file of its own.
export const needed = <T>(load: () => Promise<T>) => fetched(load, () => api.session().then(() => true), renew)

function renew() {
  const key = 'dokforge.reloadedAt'
  if (Date.now() - Number(sessionStorage.getItem(key) ?? 0) < 60_000) return false
  sessionStorage.setItem(key, String(Date.now()))
  window.location.reload()
  return true
}
