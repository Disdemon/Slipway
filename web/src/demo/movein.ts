import type { DataCopy, MoveInItem, MoveInSurvey, Node, OldGroup, OldMove, OldPlatform, OldPlatformApp, Service } from '../api'
import { key, nodes } from './world'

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
    item('compose', 'wiki', 'Compose file', { domains: ['wiki.example.com'], variables: 5, data: ['/app/data'], databases: [{ service: 'wiki-db', engine: 'postgres' }], notes: ['wiki: its labels for Traefik were left out: DokForge gives it its domain itself.', 'wiki: container_name was left out, so that a new version can start beside the old one.', "wiki-db: is a postgres database DokForge runs and backs up: its data is in DokForge's own volume, not wiki-db."] }),
    item('database', 'reports', 'clickhouse/clickhouse-server:24.8', { problem: 'DokForge runs no clickhouse databases. Add one from the marketplace, or keep it where it is.' }),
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

// shareServer has Dokploy on the first server, beside DokForge.
export const shareServer = () => { nodes[0].beside ??= {
  platform: 'dokploy', title: 'Dokploy', ports: false, domains: [{ host: 'dok.example.com', here: true }],
  others: ['dokploy.example.com', ...onServer.flatMap((p) => p.environments.flatMap((e) => e.items.flatMap((i) => i.domains)))].sort(),
} }

// arrive says that DokForge has these domains now as well.
export function arrive(node: Node, hosts: string[]) {
  const b = node.beside!
  node.beside = { ...b, others: b.others.filter((h) => !hosts.includes(h)), domains: [...b.domains, ...hosts.filter((h) => !b.domains.some((d) => d.host === h)).map((host) => ({ host, here: b.ports }))].sort((x, y) => x.host.localeCompare(y.host)) }
}

// olds are the services whose old one is on the same server.
export const olds = new Set<string>()

export const copies = new Map<string, DataCopy>()

// moves are the last ones, by the group's name, and stopped the old apps that
// they stopped.
const moves = new Map<string, OldMove>()
const stopped = new Set<string>()
type Find = (at: string) => Service
type Later = (ms: number, f: () => void) => void
type At = { project?: string; environment?: string; service?: string }

// The bakery's apps share their databases, and the office's tools are each for
// themselves.
const shares = (at: string) => { const [p, e, n] = at.split('/'); return p === 'office-tools' ? `${p}/${e}/${n.split('-')[0]}` : `${p}/${e}` }

export function groups(node: Node, find: Find): OldGroup[] {
  const all = new Map<string, Service[]>()
  for (const at of [...olds].sort()) {
    let s: Service
    try { s = find(at) } catch { continue } // deleted since
    all.set(shares(at), [...all.get(shares(at)) ?? [], s])
  }
  const on = [...moves.entries()].find(([, m]) => !m.finished_at)
  return [...all].flatMap(([name, list]): OldGroup[] => {
    list.sort((a, b) => Number(!!a.database) - Number(!!b.database))
    if (list[0].database) return []
    const hosts = list.flatMap((s) => s.domains.map((d) => d.host)).filter((h) => node.beside?.domains.some((d) => d.host === h))
    const here = hosts.filter((h) => node.beside!.ports || node.beside!.domains.some((d) => d.host === h && d.here)), move = moves.get(name)
    const starting = list.find((s) => s.status?.state !== 'running')
    const moved = hosts.length ? here.length === hosts.length : move?.status === 'done'
    return [{
      project: list[0].project, environment: list[0].environment, hosts: hosts.filter((h) => !here.includes(h)), jobs: [], ...(moved && { here: true }), ...(move && { move: { ...move } }),
      services: list.map((s) => ({ name: s.name, ...(s.database && { database: true }), ...((s.database || s.spec.volumes?.length) && { data: true, copied_at: copies.get(key(s))?.finished_at }) })),
      ...(!moved && (on && on[0] !== name ? { why: `${on[1].services[0]} is moving over right now, and one goes after the other` } : here.length && !on ? { why: `${here.join(', ')} comes here already, so copying again would lose what was saved here since. Switch it back first, or switch the others one by one` } : starting && !on && { why: `${starting.name} is still starting here` })),
    }]
  })
}

const groupAt = (node: Node, at: At, find: Find) => {
  const e = at.environment || 'production', g = groups(node, find).find((x) => x.project === at.project && x.environment === e && x.services.some((s) => s.name === at.service))!
  return { g, name: shares(`${g.project}/${e}/${g.services[0].name}`) }
}
const turnTo = (node: Node, hosts: string[], here: boolean) => { node.beside = { ...node.beside!, domains: node.beside!.domains.map((d) => hosts.includes(d.host) ? { host: d.host, here, switched: here } : d) } }

// moveOver goes through the steps of a move, each a moment long.
export function moveOver(node: Node, at: At, find: Find, later: Later): OldGroup {
  const { g, name } = groupAt(node, at, find), now = () => new Date().toISOString()
  const data = g.services.filter((s) => s.data), old = (n: string) => `${g.project}/${g.environment}/${n}`
  const m: OldMove = { id: `move-${moves.size}`, status: 'running', step: 'check', services: g.services.map((s) => s.name), hosts: g.hosts, started_at: now() }
  moves.set(name, m)
  const copied = () => { for (const s of data) copies.set(key(find(old(s.name))), { status: 'succeeded', from: 'Dokploy', started_at: now(), finished_at: now() }) }
  const stop = () => { m.stopped_at = now(); for (const s of g.services) if (!s.database) stopped.add(old(s.name)) }
  const all: [OldMove['step'], number, (() => void)?][] = [
    ['check', 900],
    ...(data.some((s) => !s.copied_at) ? [['try', 2600, copied] as [string, number, () => void]] : []),
    ...(data.length ? [['stop', 900, stop], ['copy', 2200, copied], ['start', 2200]] as [string, number, (() => void)?][] : []),
    ['switch', 1600, () => turnTo(node, g.hosts, true)],
    ...(data.length ? [] : [['stop', 900, stop] as [string, number, () => void]]),
  ]
  const next = () => {
    const step = all.shift()
    if (!step) return Object.assign(m, { status: 'done', step: undefined, finished_at: now() })
    m.step = step[0]
    later(step[1], () => { if (m.status === 'running') { step[2]?.(); next() } })
  }
  next()
  return { ...g, move: { ...m } }
}

export function goBack(node: Node, at: At, find: Find, later: Later): OldGroup {
  const { g, name } = groupAt(node, at, find), m = moves.get(name)!
  if (m.status === 'undoing') return g
  Object.assign(m, { status: 'undoing', step: 'back', finished_at: undefined })
  later(2200, () => {
    for (const s of m.services) stopped.delete(`${g.project}/${g.environment}/${s}`)
    turnTo(node, m.hosts, false)
    Object.assign(m, { status: 'undone', step: undefined, finished_at: new Date().toISOString() })
  })
  return g
}

// still are the domains that lead to the old server.
export const still = new Set<string>()

// theirs is what the other platform still runs on the shared server, and how
// turning it off goes.
const theirs: Pick<OldPlatform, 'off' | 'doing' | 'gone' | 'kept'> = {}

export function platform(copyOf: (service: string) => DataCopy | undefined): OldPlatform {
  const app = (name: string, here: string, data: number): OldPlatformApp => {
    const moved = olds.has(here), copy = moved ? copyOf(here) : undefined, [project, environment, service] = here.split('/')
    return { name, running: !theirs.off && !stopped.has(here), folders: [], volumes: data ? [`${name}-data`] : [], ...(moved && { project, environment, service }), ...(copy?.status === 'succeeded' && { copied_at: copy.finished_at }) }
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
