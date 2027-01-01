import type { DataCopy, MoveInItem, MoveInSurvey, Node, OldPlatform, OldPlatformApp } from '../api'
import { nodes } from './world'

// What the demo moves in: whatever address or token is typed, this is there.

const item = (kind: MoveInItem['kind'], name: string, what: string, more: Partial<MoveInItem> = {}): MoveInItem => ({ id: `${kind}:${name}`, kind, name, service: name.toLowerCase().replace(/[^a-z0-9]+/g, '-'), what, domains: [], variables: 0, cron_jobs: 0, data: [], notes: [], ...more })
const crons = 'Its scheduled commands come along turned off, so that they do not run in two places.'

export const oldServer = (platform: string, host: string, node?: string): MoveInSurvey => ({
  id: 'demo', platform, node, ...(platform === 'railway' ? { host: 'railway.com', projects: atRailway } : { host, projects: onServer }) })

const onServer: MoveInSurvey['projects'] = [
  { id: 'p1', name: 'Bakery', here: 'bakery', environments: [
    { id: 'e1', name: 'production', here: 'production', items: [
      item('database', 'bakery-db', 'postgres:16', { engine: 'postgres', port: 15432, data: ['/var/lib/postgresql/data'] }),
      item('database', 'sessions', 'redis:7.4', { engine: 'redis', data: ['/data'] }),
      item('app', 'Website', 'github.com/acme/bakery, main', { domains: ['bakery.example.com', 'www.bakery.example.com'], variables: 9, notes: ['It was built with Nixpacks and is built with Railpack here: look at its first build.'] }),
      item('app', 'orders-api', 'github.com/acme/orders, main', { domains: ['orders.example.com'], variables: 14, cron_jobs: 2, notes: [crons] }),
    ] },
    { id: 'e2', name: 'staging', here: 'staging', items: [
      item('database', 'bakery-db', 'postgres:16', { engine: 'postgres', data: ['/var/lib/postgresql/data'] }),
      item('app', 'Website', 'github.com/acme/bakery, staging', { domains: ['staging.bakery.example.com'], variables: 9, stopped: true, notes: ['It does not run there. Here it would start.'] }),
    ] },
  ] },
  { id: 'p2', name: 'Office tools', here: 'office-tools', environments: [{ id: 'e3', name: 'production', here: 'production', items: [
    item('app', 'Uptime Kuma', 'louislam/uptime-kuma:1', { domains: ['status.example.com'], data: ['/app/data'] }),
    item('compose', 'wiki', 'Compose file', { domains: ['wiki.example.com'], variables: 5, data: ['/app/data'], databases: [{ service: 'wiki-db', engine: 'postgres' }], notes: ['wiki: its labels for Traefik were left out: Slipway gives it its domain itself.', 'wiki: container_name was left out, so that a new version can start beside the old one.', "wiki-db: is a postgres database Slipway runs and backs up: its data is in Slipway's own volume, not wiki-db."] }),
    item('database', 'reports', 'clickhouse/clickhouse-server:24.8', { problem: 'Slipway runs no clickhouse databases. Add one from the marketplace, or keep it where it is.' }),
  ] }] },
]

const atRailway: MoveInSurvey['projects'] = [
  { id: 'r1', name: 'Bookshop', here: 'bookshop', environments: [{ id: 'r-e1', name: 'production', here: 'production', items: [
    item('database', 'Postgres', 'postgres:16', { engine: 'postgres', open_at: 'demo.proxy.rlwy.net', port: 41234, variables: 11, data: ['/var/lib/postgresql/data'] }),
    item('database', 'Redis', 'redis:8.2', { engine: 'redis', variables: 6, data: ['/data'] }),
    item('app', 'storefront', 'github.com/acme/bookshop, main', { domains: ['books.example.com'], variables: 12, data: ['/app/uploads'], notes: ['Its address storefront-production.up.railway.app belongs to Railway, so it stays there.'] }),
    item('app', 'checkout', 'github.com/acme/checkout, main', { domains: ['pay.example.com'], variables: 9, sealed: ['STRIPE_SECRET_KEY', 'TAX_API_KEY'], notes: ['Railway shows sealed variables to nobody, so type these in here: STRIPE_SECRET_KEY, TAX_API_KEY.'] }),
    item('app', 'nightly-report', 'github.com/acme/reports, main', { variables: 4, cron_jobs: 1, notes: ['It runs on a schedule. Here that is a cron job, turned off until you switch, so that it does not run in two places.'] }),
    item('bucket', 'covers', 'storage bucket', { problem: 'Its files stay at Railway, and the apps here use it there too: what you upload or delete while you try changes the real files. The guide says how to bring them over.' }),
  ] }] },
]

// oldProject is one of either.
export const oldProject = (id?: string) => [...onServer, ...atRailway].find((p) => p.id === id)!

// shareServer has Dokploy on the first server, beside Slipway.
export const shareServer = () => { nodes[0].beside ??= {
  platform: 'dokploy', title: 'Dokploy', ports: false, domains: [{ host: 'slip.example.com', here: true }],
  others: ['dokploy.example.com', ...onServer.flatMap((p) => p.environments.flatMap((e) => e.items.flatMap((i) => i.domains)))].sort(),
} }

// arrive says that Slipway has these domains now as well.
export function arrive(node: Node, hosts: string[]) {
  const b = node.beside!
  node.beside = { ...b, others: b.others.filter((h) => !hosts.includes(h)), domains: [...b.domains, ...hosts.filter((h) => !b.domains.some((d) => d.host === h)).map((host) => ({ host, here: b.ports }))].sort((x, y) => x.host.localeCompare(y.host)) }
}

// olds are the services whose old one is on the same server.
export const olds = new Set<string>()

export const copies = new Map<string, DataCopy>()

// still are the domains that lead to the old server.
export const still = new Set<string>()

// theirs is what the other platform still runs on the shared server, and how
// turning it off goes.
const theirs: Pick<OldPlatform, 'off' | 'doing' | 'gone' | 'kept'> = {}

export function platform(copyOf: (service: string) => DataCopy | undefined): OldPlatform {
  const app = (name: string, here: string, data: number): OldPlatformApp => {
    const moved = olds.has(here), copy = moved ? copyOf(here) : undefined, [project, environment, service] = here.split('/')
    return { name, running: !theirs.off, folders: [], volumes: data ? [`${name}-data`] : [], ...(moved && { project, environment, service }), ...(copy?.status === 'succeeded' && { copied_at: copy.finished_at }) }
  }
  const apps = onServer.flatMap((p) => p.environments.flatMap((e) => e.items.flatMap((i) => [app(`${p.here}-${e.here === 'production' ? '' : `${e.here}-`}${i.service}`, `${p.here}/${e.here}/${i.service}`, i.data.length)])))
  const core = ['dokploy', 'dokploy-postgres'].map((name) => ({ name, running: !theirs.off, volumes: [name], folders: [] }))
  return { platform: 'dokploy', title: 'Dokploy', others: [], folder: '/etc/dokploy', ...theirs, core, apps: [...apps].sort((a, b) => Number(!!a.service) - Number(!!b.service)) }
}

export function changePlatform(node: Node, change: { do?: string; volumes?: string[]; folder?: boolean }, later: (ms: number, f: () => void) => void) {
  theirs.doing = change.do
  later(3000, () => {
    theirs.doing = undefined
    if (change.do === 'delete') {
      theirs.kept = [...(change.folder ? [] : ['the folder /etc/dokploy']), ...onServer.flatMap((p) => p.environments.flatMap((e) => e.items.filter((i) => i.data.length).map((i) => `${p.here}-${e.here === 'production' ? '' : `${e.here}-`}${i.service}-data`))).filter((v) => !change.volumes?.includes(v)).map((v) => `the volume ${v}`)]
      theirs.gone = true
      node.beside = undefined
      node.former = { platform: 'dokploy', title: 'Dokploy', kept: theirs.kept }
      return
    }
    theirs.off = change.do === 'off' ? new Date().toISOString() : undefined
    node.beside = { ...node.beside!, off: change.do === 'off' }
  })
}
