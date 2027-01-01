import { later as page } from '../later'

// Each page is a file of its own.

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
