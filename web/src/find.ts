import type { Service } from './api'
import type { PanelTab, ProjectTab } from './router'

// What the search box can find besides the services and servers, and how well
// it fits what was typed. Nothing here draws or asks slipd, so that the tests
// can run it.

export type Place = { id: string; label: string; hint: string; group: string; keywords?: string; to?: string; open?: Opens; project?: string; env?: string }

// Opens is what a page opens for the search box once it is there.
export type Opens = 'project' | 'service' | 'database' | 'environment' | 'server'

const split = (text: string) => text.toLowerCase().split(/[\s/@.:·,_-]+/).filter(Boolean)
// These say nothing about what is meant.
const filler = new Set(['a', 'an', 'the', 'of', 'in', 'to', 'for', 'my', 'on'])

// part says how well one word is found among others: as a whole, as the start
// of one, or within one. The first and the last of a label say most, as in
// "Logs of shop/web".
function part(word: string, among: string[], ends = 0): number {
  let best = 0
  among.forEach((x, i) => {
    const s = x === word ? 4 : x.startsWith(word) ? 3 : word.length > 1 && x.includes(word) ? 1.5 : 0
    best = Math.max(best, s && (i === 0 || i === among.length - 1) ? s + ends : s)
  })
  return best
}

// score ranks how well something answers a search; 0 is not at all. Every
// word has to be in its label or its keywords. Letters that are only in the
// same order, as in "shpdb" for shop-db, find a label when words do not.
export function score(query: string, { label, keywords = '' }: { label: string; keywords?: string }): number {
  const all = split(query)
  const meant = all.filter((w) => !filler.has(w))
  const words = meant.length ? meant : all
  if (!words.length) return 1
  const inLabel = split(label)
  const beside = split(keywords)
  let sum = 0
  for (const w of words) {
    const s = Math.max(part(w, inLabel, 0.5), part(w, beside) * 0.6)
    if (!s) return loose(query, label)
    sum += s
  }
  const q = query.trim().toLowerCase()
  const l = label.toLowerCase()
  return sum / words.length + (l === q ? 2 : l.startsWith(q) ? 0.5 : 0) - Math.min(l.length, 60) / 100
}

function loose(query: string, label: string): number {
  const q = query.toLowerCase().replace(/\s+/g, '')
  if (q.length < 3) return 0
  const t = label.toLowerCase()
  let at = -1
  let first = 0
  for (const [i, c] of [...q].entries()) {
    at = t.indexOf(c, at + 1)
    if (at < 0) return 0
    if (!i) first = at
  }
  const span = at - first + 1
  return span <= q.length * 1.5 + 1 ? 0.5 * (q.length / span) : 0
}

// tabsOf are the tabs of a service's page, for somebody who may deploy or not.
export function tabsOf(s: Service, deploy: boolean): PanelTab[] {
  const storage = s.database?.engine === 'garage'
  const site = !!s.spec.site
  const has: [PanelTab, boolean][] = [
    ['overview', hasOverview(s)],
    ['deployments', true],
    ['data', !!s.database && !storage && deploy],
    ['database', !!s.database],
    ['logs', true],
    ['variables', true],
    ['metrics', true],
    ['domains', (!s.database || storage) && !s.spec.once],
    ['settings', true],
    ['shell', deploy && !storage && !site],
    ['files', !s.database && deploy && !site],
    ['cron', !s.database],
    ['backups', !s.database && !!s.spec.volumes?.length],
    ['security', !site],
    ['diagnosis', true],
  ]
  return has.filter(([, there]) => there).map(([id]) => id)
}

// hasOverview says whether a service's page starts with an overview. File
// storage and what runs once start with their deployments.
export const hasOverview = (s: Service) => s.database?.engine !== 'garage' && !s.spec.once

// Shell, Data and Files are not here: the search has an action for each.
const tabWords: Partial<Record<PanelTab, [label: string, keywords: string]>> = {
  deployments: ['Deployments', 'deploys builds build log history versions commits releases roll back'],
  logs: ['Logs', 'output errors stdout requests'],
  variables: ['Variables', 'env .env environment secrets keys config'],
  metrics: ['Metrics', 'cpu memory ram network disk usage charts graphs'],
  domains: ['Domains', 'dns https ssl tls certificate url address host redirect tunnel'],
  settings: ['Settings', 'replicas scale memory limit port health check volumes image branch delete rename server move'],
  cron: ['Cron jobs', 'schedule scheduled timer crontab'],
  backups: ['Backups', 'restore snapshot copies volumes'],
  security: ['Security', 'holes cve vulnerabilities scan'],
  diagnosis: ['Diagnosis', 'ai claude why wrong failing fix'],
  database: ['Database', 'connection string url password users backups restore extensions slow queries version upgrade'],
}

// servicePages are the tabs of a service as places to go.
export function servicePages(s: Service, who: string, deploy: boolean): { tab: PanelTab; label: string; keywords: string }[] {
  return tabsOf(s, deploy).flatMap((tab) => {
    const [name, keywords] = tab === 'database' && s.database?.engine === 'garage' ? ['Storage', 's3 bucket keys files uploads'] : tabWords[tab] ?? []
    return name ? [{ tab, label: `${name} of ${who}`, keywords: keywords! }] : []
  })
}

const projectTabs: [ProjectTab, string, string][] = [
  ['canvas', 'Architecture', 'map canvas services overview'],
  ['logs', 'Logs', 'output errors'],
  ['traces', 'Traces', 'slow requests tracing follow steps opentelemetry'],
  ['metrics', 'Metrics', 'cpu memory ram network'],
  ['activity', 'Activity', 'changes deploys history timeline who audit'],
  ['settings', 'Project settings', 'shared variables environments previews pull requests delete rename template'],
]

// settingsPlaces are the sections of Settings, under the names they have
// there. A test holds them to that list.
export const settingsPlaces: { id: string; label: string; keywords: string; admin?: boolean }[] = [
  { id: 'account', label: 'Account', keywords: 'password email passkey two-factor 2fa totp sign in' },
  { id: 'appearance', label: 'Appearance', keywords: 'theme dark light color accent text size spacing clock' },
  { id: 'devices', label: 'Your devices', keywords: 'phone install app notifications push mobile' },
  { id: 'tools', label: 'AI tools', keywords: 'mcp claude cursor codex connect agent' },
  { id: 'tokens', label: 'API tokens', keywords: 'key ci script slip cli' },
  { id: 'address', label: 'Address', keywords: 'dashboard domain url custom hostname dns certificate https panel', admin: true },
  { id: 'git', label: 'Git', keywords: 'github gitlab gitea bitbucket forgejo repository connect webhook', admin: true },
  { id: 'registries', label: 'Registries', keywords: 'docker hub ghcr private images login password', admin: true },
  { id: 'servers', label: 'Cloud and DNS', keywords: 'hetzner digitalocean cloudflare provider account certificates wildcard', admin: true },
  { id: 'templates', label: 'Templates', keywords: 'catalogue marketplace apps', admin: true },
  { id: 'team', label: 'Team', keywords: 'members people users invite roles permissions sso single sign-on oidc', admin: true },
  { id: 'scanning', label: 'Image scanning', keywords: 'security holes cve vulnerabilities', admin: true },
  { id: 'backups', label: 'Backups', keywords: 's3 bucket storage r2 control plane restore', admin: true },
  { id: 'notifications', label: 'Alerts and email', keywords: 'smtp mail rules warn', admin: true },
  { id: 'logs', label: 'Logs and audit', keywords: 'retention drain forward who did what', admin: true },
  { id: 'ai', label: 'AI', keywords: 'anthropic key claude diagnosis fix without asking policy', admin: true },
  { id: 'updates', label: 'Updates', keywords: 'version upgrade slipway release', admin: true },
]

export type Who = { deploy: boolean; admin: boolean; create: boolean; projects: { name: string; envs: string[] }[] }

const enc = encodeURIComponent
const at = (project: string, env: string, tab = '') => `/projects/${enc(project)}/${enc(env)}${tab && '/' + tab}`

// places are the pages to go to and the things to make, for somebody who is
// on here. create says whether they may make projects.
export function places({ deploy, admin, create, projects }: Who, here?: { project: string; env: string }): Place[] {
  const page = (id: string, label: string, to: string, hint = '', keywords = ''): Place => ({ id: `p:${id}`, group: 'Go to', label, hint, keywords, to })
  const make = (id: string, label: string, to: string, open: Opens, keywords: string, more: Partial<Place> = {}): Place =>
    ({ id: `new:${id}`, group: 'Create', label, hint: '', keywords: `create add make ${keywords}`, to, open, ...more })
  const env = (p: string) => (p === here?.project ? here.env : 'production')
  return [
    ...projects.flatMap(({ name: p, envs }): Place[] => [
      { id: `pr:${p}`, group: 'Projects', label: p, hint: 'Project', keywords: 'project', to: at(p, env(p)), project: p },
      ...envs.filter((e) => e !== 'production').map((e): Place => ({ id: `pr:${p}/${e}`, group: 'Projects', label: `${p}/${e}`, hint: 'Environment', keywords: 'environment switch', to: at(p, e), project: p, env: e })),
    ]),
    ...(create ? [make('project', 'New project', '/', 'project', '')] : []),
    ...(deploy ? [...projects].sort((a, b) => Number(b.name === here?.project) - Number(a.name === here?.project)).flatMap(({ name: p }) => {
      const into = { hint: env(p), project: p, env: env(p) }
      return [
        make(`service:${p}`, `New service in ${p}`, at(p, env(p)), 'service', 'app deploy repository github git docker image compose', into),
        make(`database:${p}`, `New database in ${p}`, at(p, env(p)), 'database', 'postgres mysql mariadb mongodb redis storage s3', into),
        make(`environment:${p}`, `New environment in ${p}`, at(p, env(p)), 'environment', 'staging copy', { ...into, hint: '' }),
      ]
    }) : []),
    ...(admin ? [make('server', 'New server', '/servers', 'server', 'hetzner digitalocean vps node machine join')] : []),
    page('overview', 'Home', '/', 'all projects', 'overview projects dashboard'),
    page('everything', 'Everything', '/everything', 'all apps', 'list services filter'),
    page('all-domains', 'All domains', '/everything/domains', '', 'certificates hosts'),
    page('all-deployments', 'All deployments', '/everything/deployments', '', 'deploys builds failed'),
    page('all-backups', 'All backups', '/everything/backups', '', 'restore'),
    page('marketplace', 'Marketplace', '/marketplace', 'ready-made apps', 'templates apps install'),
    page('move-in', 'Move in', '/move-in', 'from Railway, Dokploy or Coolify', 'import migrate switch transfer dokploy coolify railway'),
    page('servers', 'Servers', '/servers', '', 'nodes machines vps join add'),
    page('uptime', 'Uptime', '/uptime', 'checks, status pages', 'monitor ping down probes'),
    ...(here ? projectTabs.map(([id, label, keywords]): Place => ({ id: `pp:${here.project}/${here.env}/${id}`, group: 'Go to', label, hint: `all of ${here.project}/${here.env}`, keywords,
      to: at(here.project, here.env, id === 'canvas' ? '' : id), project: here.project, env: here.env })) : []),
    page('alerts', 'Alerts', '/alerts', '', 'channels slack discord telegram notifications firing'),
    page('approvals', 'Approvals', '/approvals', '', 'plans ai fixes waiting review'),
    ...(admin ? [page('audit', 'Audit log', '/settings/audit', '', 'who did what history')] : []),
    page('settings', 'Settings', '/settings'),
    ...settingsPlaces.filter((s) => admin || !s.admin).map((s): Place => ({ id: `set:${s.id}`, group: 'Settings', label: s.label, hint: 'Settings', keywords: `settings ${s.keywords}`, to: `/settings#${s.id}` })),
  ]
}

type Mine = { service?: string; project?: string; env?: string }

// near lifts what belongs to the page on screen a little above the same thing
// elsewhere, and a service or project above its parts. What makes something new
// waits for a word that says so.
export function near(query: string, i: Mine & { group?: string }, here: Mine): number {
  const kind = i.group === 'Services' || i.group === 'Projects' ? 0.4 : i.group === 'Create' && !/\b(new|create|add|make)\b/i.test(query) ? -1 : 0
  if (i.service && i.service === here.service) return kind + 0.8
  if (!i.project || i.project !== here.project) return kind
  return kind + ((i.env ?? here.env) === here.env ? 0.4 : 0.2)
}
