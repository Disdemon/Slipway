import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import type { Service } from '../src/api.ts'
import { near, places, score, servicePages, settingsPlaces, tabsOf } from '../src/find.ts'

const service = (more: object = {}) => ({ id: 'web', project: 'shop', environment: 'production', name: 'web', spec: { name: 'web', image: 'x' }, domains: [], ...more }) as unknown as Service
const web = service()
const db = service({ name: 'db', database: { engine: 'postgres' } })
const files = service({ name: 'files', database: { engine: 'garage' } })
const who = { deploy: true, admin: true, create: true, projects: [{ name: 'blog', envs: ['production'] }, { name: 'shop', envs: ['production', 'staging'] }] }
const here = { project: 'shop', env: 'staging' }

// best is what a search puts first.
const all = [...[web, db, files].flatMap((s) => [{ label: `shop/${s.name}`, group: 'Services' }, ...servicePages(s, `shop/${s.name}`, true)]), { label: 'Redeploy shop/web', keywords: 'restart run again shop/web' }, { label: 'web-pr-1.example.com' }, { label: 'shop.example.com' }, ...places(who, here)]
const best = (q: string, n = 1) => all.map((i) => ({ i, s: score(q, i) })).filter((x) => x.s > 0).map(({ i, s }) => ({ i, s: s + near(q, i, {}) })).sort((a, b) => b.s - a.s).slice(0, n).map((x) => x.i.label)

test('a search finds what it names, and what people call it', () => {
  for (const [q, first] of Object.entries({
    web: 'shop/web', 'shop web': 'shop/web', 'web logs': 'Logs of shop/web', 'logs of web': 'Logs of shop/web', 'web env': 'Variables of shop/web', 'web .env': 'Variables of shop/web', 'web https': 'Domains of shop/web',
    'web replicas': 'Settings of shop/web', 'web cron': 'Cron jobs of shop/web', 'restart web': 'Redeploy shop/web', 'files s3': 'Storage of shop/files', 'db password': 'Database of shop/db',
    env: 'Variables of shop/db', staging: 'shop/staging', logs: 'Logs', 'shop.ex': 'shop.example.com', smtp: 'Alerts and email', invite: 'Team', passkey: 'Account', theme: 'Appearance', cloudflare: 'Cloud and DNS', 'github settings': 'Git', mcp: 'AI tools', upgrade: 'Updates',
    'new project': 'New project', 'create database blog': 'New database in blog', 'add service shop': 'New service in shop', 'new hetzner': 'New server', dokploy: 'Move in', settings: 'Settings', audit: 'Audit log',
  })) assert.equal(best(q)[0], first, q)
})

test('letters in order find a name only when they are close together', () => {
  assert.ok(score('shpweb', { label: 'shop/web' }) > 0)
  assert.ok(score('shpweb', { label: 'shop/web' }) < score('web', { label: 'Logs of shop/web' }))
  assert.equal(score('why is checkout slow', { label: 'Everything that is checked on the shop slowly' }), 0)
  assert.equal(score('abc', { label: 'a long way from b to c' }), 0)
})

test('what is on screen comes before the same thing elsewhere', () => {
  const open = { service: 'web', project: 'shop', env: 'production' }
  assert.ok(near('logs', { service: 'web' }, open) > near('logs', { project: 'shop', env: 'production' }, open))
  assert.ok(near('logs', { project: 'shop', env: 'production' }, open) > near('logs', { project: 'shop', env: 'staging' }, open))
  assert.equal(near('logs', {}, {}), 0)
  assert.ok(near('database', { group: 'Create' }, {}) < 0 && near('new database', { group: 'Create' }, {}) === 0)
})

test('only tabs that are there, and only what the role may do', () => {
  assert.deepEqual(tabsOf(web, false), ['overview', 'deployments', 'logs', 'variables', 'metrics', 'domains', 'settings', 'cron', 'security', 'diagnosis'])
  assert.ok(tabsOf(db, true).includes('data') && !tabsOf(db, false).includes('data') && !tabsOf(db, true).includes('domains'))
  assert.ok(!tabsOf(files, true).includes('overview') && tabsOf(files, true).includes('domains'))
  assert.ok(!tabsOf(service({ spec: { site: {}, once: false } }), true).some((t) => ['shell', 'files', 'security'].includes(t)))
  const viewer = places({ deploy: false, admin: false, create: false, projects: [{ name: 'shop', envs: ['production'] }] }, here)
  assert.ok(!viewer.some((p) => p.open) && !viewer.some((p) => p.to === '/settings#git' || p.to === '/settings/audit'))
  assert.equal(places(who, here).find((p) => p.id === 'new:service:shop')?.to, '/projects/shop/staging')
  const ids = places(who, here).map((p) => p.id)
  assert.equal(new Set(ids).size, ids.length)
})

test('the search knows every section of Settings', () => {
  const page = readFileSync(new URL('../src/pages/Settings.tsx', import.meta.url), 'utf8')
  const sections = [...page.matchAll(/^ {2}\{ id: '([\w-]+)',(?: group: '[^']+',)? label: '([^']+)'(.*)$/gm)].map(([, id, label, rest]) => ({ id, label, admin: rest.includes('admin: true') }))
  assert.ok(sections.length > 10)
  const known = settingsPlaces.map(({ id, label, admin }) => ({ id, label, admin: !!admin }))
  for (const s of sections) assert.ok(known.some((k) => k.id === s.id && k.label === s.label && k.admin === s.admin), `settingsPlaces in src/find.ts lacks ${s.label}, as it is in Settings.tsx`)
  assert.equal(known.length, sections.length, 'settingsPlaces in src/find.ts has a section that Settings.tsx does not')
})
