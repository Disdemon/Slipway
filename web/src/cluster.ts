import { api, type Move, type Node, type Service } from './api'
import { diagnose, type Health } from './diagnose'
import { useResource } from './live'
import type { IconName, Tone } from './ui'

// useCluster loads everything the shell and the overview pages show, again
// whenever dokd reports a change.
export function useCluster() {
  return useResource(['cluster'], async () => {
    const [services, nodes, projects] = await Promise.all([api.services(), api.nodes(), api.projects()])
    return { services, nodes, projects }
  })
}

export const rank = (t: Tone) => ({ idle: 0, ok: 1, busy: 2, warn: 3, bad: 4 })[t]

export function healthOf(s: Service, nodes: Map<string, Node> | Node[]): Health {
  const byNode = nodes instanceof Map ? nodes : new Map(nodes.map((n) => [n.id, n]))
  return diagnose(s, s.node_id ? byNode.get(s.node_id) : undefined)
}

// worst is the most urgent health among services, or undefined for none.
export function worst(list: Service[], nodes: Map<string, Node> | Node[]): Health | undefined {
  return list.map((s) => healthOf(s, nodes)).sort((a, b) => rank(b.tone) - rank(a.tone))[0]
}

const databases = /(^|\/)(postgres|postgis|mysql|mariadb|mongo|redis|valkey|keydb|clickhouse|cockroach|timescale|memcached|elasticsearch|opensearch|minio)\b/i

// literal is a text as a regular expression that finds just that text.
export const literal = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// isStorage says that a service is file storage: DokForge runs it as it runs a
// database, but it keeps files, over HTTP.
export const isStorage = (s: Service) => s.database?.engine === 'garage'

// kindOf picks a service's icon and color from where it comes from.
export function kindOf(s: Service): { icon: IconName; tint: string } {
  if (s.git) return { icon: 'git', tint: 'text-orange-300 bg-orange-400/10 ring-orange-400/20' }
  if (isStorage(s)) return { icon: 'folder', tint: 'text-amber-300 bg-amber-400/10 ring-amber-400/20' }
  if (s.database) return { icon: 'database', tint: 'text-sky-300 bg-sky-400/10 ring-sky-400/20' }
  if (databases.test(s.spec.image)) return { icon: 'database', tint: 'text-sky-300 bg-sky-400/10 ring-sky-400/20' }
  return { icon: 'box', tint: 'text-zinc-300 bg-zinc-400/10 ring-zinc-400/20' }
}

const referenceRe = /\$\{\{\s*([A-Za-z0-9_.-]+?)\.[A-Za-z_][A-Za-z0-9_]*\s*\}\}/g

// takesFrom lists the services whose variables s uses, with ${{service.VAR}}.
// DokForge does not delete those. References in secrets are not seen here.
export function takesFrom(s: Service): string[] {
  const out = new Set<string>()
  for (const v of Object.values(s.spec.env ?? {})) {
    for (const m of v.matchAll(referenceRe)) if (m[1] !== s.name && m[1] !== 'shared') out.add(m[1])
  }
  return [...out]
}

// references lists the services of s's environment that s takes variables
// from, waits for, or leads visitors to.
export function references(s: Service): string[] {
  const out = new Set([...(s.spec.wait_for ?? []), ...takesFrom(s)])
  // Where the paths of its domains lead.
  for (const d of s.domains) for (const p of d.rules?.paths ?? []) if (p.service && p.service !== s.name) out.add(p.service)
  return [...out]
}

// privateHost is the name other services of the environment reach s at,
// from any server of the mesh. See docs/adr/0016-mesh.md.
export function privateHost(s: Service): string {
  return s.environment && s.environment !== 'production'
    ? `${s.name}.${s.environment}.${s.project}.internal`
    : `${s.name}.${s.project}.internal`
}

// inTrouble says what is up with some services: which one and how, when it is
// one ("worker keeps crashing"), and else how many ("3 failing").
export function inTrouble(list: { s: Service; h: Health }[], many: string): string {
  if (list.length !== 1) return `${list.length} ${many}`
  const what = list[0].h.short ?? list[0].h.label
  return `${list[0].s.name} ${what[0].toLowerCase()}${what.slice(1)}`
}

export const plural = (n: number, word: string) => `${n.toLocaleString()} ${word}${n === 1 ? '' : 's'}`

// publicAddress is where visitors open a service, on its own domain or at a
// path of another's: nothing if they cannot.
export const publicAddress = (s: Service) => s.domains[0]?.host ?? (s.path_of?.[0] && s.path_of[0].host + s.path_of[0].path)

// runsOn are the services with a copy on a server.
export const runsOn = (id: string, services: Service[]) => services.filter((s) => s.node_id === id || s.replica_status?.some((r) => r.node_id === id))

// copied reports whether a database has a second copy, or one on its way.
export const copied = (s: Service) => !!s.failover && s.failover.stage !== 'off'

// activeMove is the move to another server that a service is in.
export const activeMove = (s: Service): Move | undefined => s.moves?.find((m) => !m.finished_at)
