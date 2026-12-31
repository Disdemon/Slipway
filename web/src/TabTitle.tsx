import { useEffect } from 'react'
import { nameTab } from './brand'
import { healthOf, useCluster } from './cluster'
import type { PanelTab, ProjectTab, Route } from './router'

const pages: Partial<Record<Route['page'], string>> = {
  projects: 'Home', everything: 'Everything', servers: 'Servers', marketplace: 'Marketplace', 'move-in': 'Move in',
  alerts: 'Alerts', uptime: 'Uptime', approvals: 'Approvals', settings: 'Settings', audit: 'Audit log', notfound: 'No such page',
}
const tabs: Partial<Record<PanelTab | ProjectTab, string>> = {
  deployments: 'Deployments', logs: 'Logs', traces: 'Traces', shell: 'Shell', files: 'Files', cron: 'Cron jobs', metrics: 'Metrics', diagnosis: 'Diagnosis', variables: 'Variables',
  domains: 'Domains', data: 'Data', database: 'Database', backups: 'Backups', security: 'Security', settings: 'Settings', activity: 'Activity',
}

// TabTitle names the browser's tab after what is open, so that several are
// told apart. What tells most is first, as a narrow tab cuts off the rest: how
// many messages are unread, then the app, with its state unless it runs well.
export function TabTitle({ route, unread }: { route: Route; unread: number }) {
  const { data } = useCluster()
  let title = pages[route.page] ?? ''
  if (route.page === 'everything') title = { apps: 'Every app', domains: 'Every domain', deployments: 'Every deployment', backups: 'Every backup' }[route.tab]
  if (route.page === 'server') title = data?.nodes.find((n) => n.id === route.id)?.hostname ?? 'Server'
  if (route.page === 'app') title = route.name
  if (route.page === 'project') {
    const s = route.service && data?.services.find((x) => x.project === route.project && x.environment === route.env && x.name === route.service)
    const h = s && healthOf(s, data!.nodes)
    title = [
      route.service && (h && ['busy', 'warn', 'bad'].includes(h.tone) ? `${route.service}: ${h.label}` : route.service),
      tabs[route.service ? route.panel : route.tab],
      route.env === 'production' ? route.project : `${route.project}/${route.env}`,
    ].filter(Boolean).join(' · ')
  }
  const shown = (unread > 0 ? `(${unread > 99 ? '99+' : unread}) ` : '') + title
  useEffect(() => {
    nameTab(shown)
    return () => nameTab('')
  }, [shown])
  return null
}
