import { useEffect, useRef, useState } from 'react'
import { navigate, projectPath, useRoute } from './router'
import { openInbox } from './Inbox'
import { Modal, overlayOpen, typing } from './ui'

// Keyboard shortcuts: G and then a letter goes to a page, ? lists them all.
// They rest while someone types, uses a terminal, or has a dialog open.

const mac = navigator.platform.startsWith('Mac')
const go: Record<string, [to: string, label: string]> = {
  h: ['/', 'Home'], e: ['/everything', 'Everything: apps, domains, deployments, backups'], k: ['/marketplace', 'Marketplace'], s: ['/servers', 'Servers'], u: ['/uptime', 'Uptime'], a: ['/alerts', 'Alerts'], ',': ['/settings', 'Settings'],
}
const inProject: Record<string, [suffix: string, label: string]> = {
  m: ['', 'Architecture'], l: ['/logs', 'Logs'], r: ['/traces', 'Traces'], c: ['/metrics', 'Metrics'], t: ['/activity', 'Activity'],
}

export function Shortcuts() {
  const route = useRoute()
  const [help, setHelp] = useState(false)
  // armed is until when a letter after G counts.
  const armed = useRef(0)
  const project = route.page === 'project' ? route : undefined
  useEffect(() => {
    const on = () => setHelp(true)
    window.addEventListener('dokforge:shortcuts', on)
    return () => window.removeEventListener('dokforge:shortcuts', on)
  }, [])
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented || overlayOpen() || typing(e)) return
      const key = e.key.toLowerCase()
      if (Date.now() < armed.current) {
        armed.current = 0
        if (key === 'i') {
          e.preventDefault()
          openInbox()
          return
        }
        const to = go[key]?.[0] ?? (project && inProject[key] ? projectPath(project.project, project.env, inProject[key][0]) : undefined)
        if (!to) return
        e.preventDefault()
        navigate(to)
      } else if (key === 'g') armed.current = Date.now() + 1500
      else if (key === 'c' && project) {
        e.preventDefault()
        window.dispatchEvent(new Event('dokforge:create'))
      } else if (e.key === '?') setHelp(true)
    }
    window.addEventListener('keydown', on)
    return () => window.removeEventListener('keydown', on)
  }, [project])

  if (!help) return null
  const row = (keys: string[], label: string) => (
    <li key={label} className="flex items-center justify-between gap-4 py-1.5 text-sm">
      <span className="text-zinc-300">{label}</span>
      <span className="flex gap-1">{keys.map((k) => <kbd key={k} className="min-w-6 rounded-md border border-line-strong bg-raised px-1.5 py-0.5 text-center font-sans text-xs text-zinc-200">{k}</kbd>)}</span>
    </li>
  )
  return (
    <Modal title="Keyboard shortcuts" onClose={() => setHelp(false)}>
      <ul className="divide-y divide-line">
        {row([mac ? '⌘' : 'Ctrl', 'K'], 'Search, or run an action')}
        {row(['/'], 'Search')}
        {Object.entries(go).map(([k, [, label]]) => row(['G', k.toUpperCase()], label))}
        {row(['G', 'I'], 'Inbox')}
        {row(['?'], 'This list')}
        {row(['Esc'], 'Close what is open')}
      </ul>
      <h3 className="mb-1 mt-5 text-xs text-zinc-500">In a project</h3>
      <ul className="divide-y divide-line">
        {Object.entries(inProject).map(([k, [, label]]) => row(['G', k.toUpperCase()], label))}
        {row(['C'], 'Add a service: search GitHub, Docker images, databases and apps')}
        {row([navigator.platform.startsWith('Mac') ? '⌘' : 'Ctrl', 'Click'], 'Select apps on the map, to act on several at once')}
        {row(['Right-click'], 'A service on the map: its logs, redeploy and more')}
      </ul>
    </Modal>
  )
}
