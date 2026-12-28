import type { DataCopy, MoveInItem, MoveInSurvey } from '../api'

// The old server of the demo: whatever address is typed, this is what is there.

const item = (kind: MoveInItem['kind'], name: string, what: string, more: Partial<MoveInItem> = {}): MoveInItem => ({ id: `${kind}:${name}`, kind, name, service: name.toLowerCase().replace(/[^a-z0-9]+/g, '-'), what, domains: [], variables: 0, cron_jobs: 0, data: [], notes: [], ...more })
const crons = 'Its scheduled commands come along turned off, so that they do not run in two places.'

export const oldServer = (platform: string, host: string): MoveInSurvey => ({
  id: 'demo', platform, host,
  projects: [
    { id: 'p1', name: 'Bakery', here: 'bakery', environments: [
      { id: 'e1', name: 'production', here: 'production', items: [
        item('database', 'bakery-db', 'postgres:16', { engine: 'postgres', port: 15432, data: ['/var/lib/postgresql/data'] }),
        item('database', 'sessions', 'redis:7.4', { engine: 'redis', data: ['/data'] }),
        item('app', 'Website', 'github.com/acme/bakery, main', { domains: ['bakery.example.com', 'www.bakery.example.com'], variables: 9, notes: ['It was built with Nixpacks and is built with Railpack here: look at its first build.'] }),
        item('app', 'orders-api', 'github.com/acme/orders, main', { domains: ['orders.example.com'], variables: 14, cron_jobs: 2, notes: [crons] }),
      ] },
      { id: 'e2', name: 'staging', here: 'staging', items: [
        item('database', 'bakery-db', 'postgres:16', { engine: 'postgres', data: ['/var/lib/postgresql/data'] }),
        item('app', 'Website', 'github.com/acme/bakery, staging', { domains: ['staging.bakery.example.com'], variables: 9 }),
      ] },
    ] },
    { id: 'p2', name: 'Office tools', here: 'office-tools', environments: [{ id: 'e3', name: 'production', here: 'production', items: [
      item('app', 'Uptime Kuma', 'louislam/uptime-kuma:1', { domains: ['status.example.com'], data: ['/app/data'] }),
      item('compose', 'wiki', 'Compose file', { domains: ['wiki.example.com'], variables: 5, data: ['/app/data'], databases: [{ service: 'wiki-db', engine: 'postgres' }], notes: ['wiki: its labels for Traefik were left out: Slipway gives it its domain itself.', 'wiki: container_name was left out, so that a new version can start beside the old one.', "wiki-db: is a postgres database Slipway runs and backs up: its data is in Slipway's own volume, not wiki-db."] }),
      item('database', 'reports', 'clickhouse/clickhouse-server:24.8', { problem: 'Slipway runs no clickhouse databases. Add one from the marketplace, or keep it where it is.' }),
    ] }] },
  ],
})

export const copies = new Map<string, DataCopy>()

// still are the domains that lead to the old server.
export const still = new Set<string>()
