import { useSyncExternalStore } from 'react'
import { api, type Device, type User, type Want } from './api'
import { navigate } from './router'

// This browser as one of the member's devices: installed as an app, and told
// of what needs them (docs/adr/0115-on-your-phone.md).

// The browser offers to install the dashboard once, soon after it opens.
type InstallEvent = Event & { prompt: () => Promise<unknown>; userChoice: Promise<{ outcome: string }> }
let offer: InstallEvent | null = null
const watching = new Set<() => void>()
const tell = () => watching.forEach((f) => f())
window.addEventListener('beforeinstallprompt', (e) => { e.preventDefault(); offer = e as InstallEvent; tell() })
window.addEventListener('appinstalled', () => { offer = null; tell() })
const watch = (f: () => void) => { watching.add(f); return () => { watching.delete(f) } }

export const useInstall = () => useSyncExternalStore(watch, () => offer)

export async function install() {
  const e = offer
  if (!e) return
  await e.prompt()
  if ((await e.userChoice).outcome === 'accepted') offer = null
  tell()
}

// An iPad says that it is a Mac, but no Mac has a touch screen.
export const apple = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.userAgent.includes('Macintosh') && navigator.maxTouchPoints > 1)
export const installed = () => window.matchMedia('(display-mode: standalone)').matches || (navigator as { standalone?: boolean }).standalone === true

// Support is whether this browser can be notified, or what it needs first: a
// secure address, or on an iPhone the Home Screen.
export type Support = 'yes' | 'https' | 'home-screen' | 'no'
export function support(): Support {
  if (!window.isSecureContext) return 'https'
  if ('serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window) return 'yes'
  return apple && !installed() ? 'home-screen' : 'no'
}

// mine is this browser's device, and whose it is.
type Mine = { id: string; user: string }
const KEY = 'dokforge.device'
export function mine(user?: string): string {
  try {
    const m = JSON.parse(localStorage.getItem(KEY) ?? 'null') as Mine | null
    return m && (!user || m.user === user) ? m.id : ''
  } catch {
    return ''
  }
}
function remember(m: Mine | null) {
  if (m) localStorage.setItem(KEY, JSON.stringify(m))
  else localStorage.removeItem(KEY)
  tell()
}
export const useMine = (user?: string) => useSyncExternalStore(watch, () => mine(user))

export function deviceName(ua = navigator.userAgent): string {
  const on = /iPhone/.test(ua) ? 'iPhone' : apple ? 'iPad' : /Android/.test(ua) ? 'Android' : /Windows/.test(ua) ? 'Windows' : /Mac/.test(ua) ? 'Mac' : /CrOS/.test(ua) ? 'ChromeOS' : 'Linux'
  if (on === 'iPhone' || on === 'iPad') return on
  const browser = /Edg/.test(ua) ? 'Edge' : /OPR\//.test(ua) ? 'Opera' : /SamsungBrowser/.test(ua) ? 'Samsung Internet' : /Firefox/.test(ua) ? 'Firefox' : /Chrome/.test(ua) ? 'Chrome' : 'Safari'
  return `${browser} on ${on}`
}

const registration = () => navigator.serviceWorker.getRegistration('/')

async function subscribe(user: string, key: string, wants: Want[], replaces: string): Promise<Device> {
  await navigator.serviceWorker.register('/sw.js')
  const worker = await navigator.serviceWorker.ready
  // One from before may be made with another key, or be somebody else's.
  await (await worker.pushManager.getSubscription())?.unsubscribe()
  const sub = await worker.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key })
  const { endpoint, keys } = sub.toJSON()
  try {
    const d = await api.addDevice({ name: deviceName(), url: endpoint!, keys: { p256dh: keys!.p256dh, auth: keys!.auth }, wants, replaces })
    remember({ id: d.id, user })
    return d
  } catch (e) {
    await sub.unsubscribe().catch(() => {})
    throw e
  }
}

// turnOn asks for the permission first: some browsers allow the question only
// right after a click.
export async function turnOn(user: string, key: string, wants: Want[]) {
  if ((await Notification.requestPermission()) !== 'granted') {
    throw new Error(Notification.permission === 'denied' ? 'This browser blocks notifications from DokForge.' : 'The browser was not given permission. Try again, and choose Allow.')
  }
  try {
    return await subscribe(user, key, wants, mine(user))
  } catch (e) {
    if (e instanceof DOMException) throw new Error(`The browser could not sign up for notifications: ${e.message}`, { cause: e })
    throw e
  }
}

async function unsubscribe() {
  const sub = await (await registration())?.pushManager.getSubscription()
  await sub?.unsubscribe()
}

export async function turnOff(id: string) {
  await api.removeDevice(id)
  remember(null)
  await unsubscribe().catch(() => {})
}

// forget is for signing out: what is the member's no longer comes to this
// browser.
export async function forget() {
  const id = mine()
  if (!id) return
  remember(null)
  await Promise.allSettled([api.removeDevice(id), unsubscribe()])
}

// keep mends the subscription when the dashboard opens: a browser may drop
// its own, and a member may have removed this device on another.
export async function keep(user: User) {
  const id = mine()
  if (!id || support() !== 'yes') return
  const listed = mine(user.id) ? (await api.devices()).find((d) => d.id === id) : undefined
  if (!listed || Notification.permission !== 'granted') {
    if (listed && Notification.permission === 'denied') await api.removeDevice(id)
    if (!listed || Notification.permission === 'denied') {
      remember(null)
      await unsubscribe()
    }
    return
  }
  const sub = await (await registration())?.pushManager.getSubscription()
  if (!sub || listed.gone) await subscribe(user.id, (await api.deviceKey()).key, listed.wants, id)
}

// follow goes where a notification that was tapped leads.
export function follow() {
  const on = (e: MessageEvent) => {
    const m = e.data as { dokforge?: string; path?: string } | null
    if (m?.dokforge === 'open' && m.path?.startsWith('/')) navigate(m.path)
  }
  navigator.serviceWorker?.addEventListener('message', on)
  return () => navigator.serviceWorker?.removeEventListener('message', on)
}

export function badge(unread: number) {
  void (navigator as { setAppBadge?: (n: number) => Promise<void> }).setAppBadge?.(unread).catch(() => {})
}
