import { lazy, type ComponentType } from 'react'
import { needed } from '../needed'

// Each page is a file of its own, so that opening the dashboard does not wait
// for all of them.
const loads: (() => Promise<unknown>)[] = []

// eslint-disable-next-line @typescript-eslint/no-explicit-any
function page<K extends string, C extends ComponentType<any>>(load: () => Promise<Record<K, C>>, name: K) {
  loads.push(load)
  return lazy(async () => ({ default: (await needed(load))[name] }))
}

export const Home = page(() => import('./Home'), 'Home')
export const ProjectPage = page(() => import('./Project'), 'ProjectPage')
export const EverythingPage = page(() => import('./Everything'), 'EverythingPage')
export const Servers = page(() => import('./Servers'), 'Servers')
export const ServerPage = page(() => import('./Server'), 'ServerPage')
export const Marketplace = page(() => import('./Marketplace'), 'Marketplace')
export const AppPage = page(() => import('./AppPage'), 'AppPage')
export const MoveInPage = page(() => import('./MoveIn'), 'MoveInPage')
export const ConnectPage = page(() => import('./ConnectTool'), 'ConnectPage')
export const Alerts = page(() => import('./Alerts'), 'Alerts')
export const UptimePage = page(() => import('./Uptime'), 'UptimePage')
export const ApprovalsPage = page(() => import('./Plans'), 'ApprovalsPage')
export const Settings = page(() => import('./Settings'), 'Settings')
export const AuditPage = page(() => import('./Audit'), 'AuditPage')
export const DuplicateHost = page(() => import('./Duplicate'), 'DuplicateHost')
export const Login = page(() => import('./SignIn'), 'Login')
export const Setup = page(() => import('./SignIn'), 'Setup')
export const PasswordGate = page(() => import('./Members'), 'PasswordGate')
export const TwoFactorGate = page(() => import('./Members'), 'TwoFactorGate')

// fetchPages gets the other pages once the open one is there, so that going
// to them is instant. One that does not come is asked for again when it is
// needed.
export function fetchPages(...also: (() => Promise<unknown>)[]) {
  const t = window.setTimeout(() => [...also, ...loads].forEach((load) => void load().catch(() => {})), 2500)
  return () => window.clearTimeout(t)
}
