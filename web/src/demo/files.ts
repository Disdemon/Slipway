import { APIError, type FileContent, type FileEntry, type FileListing, type Service } from '../api'
import { DAY, dice, hex, iso } from './time'
import { deploys, key } from './world'

// The files in the demo's containers. null is a folder.

type Tree = Map<string, { text: string | null; at: string; size?: number; blob?: Blob }>
const trees = new Map<string, Tree>()

const code = (s: Service): Record<string, string> => ({
  '/app/package.json': JSON.stringify({ name: s.name, private: true, scripts: { build: 'node build.js', start: 'node server.js', ...(s.name === 'api' && { migrate: 'node migrate.js' }) }, engines: { node: '>=24' } }, null, 2) + '\n',
  '/app/server.js': s.name === 'worker'
    ? "import { nextOrders } from './queue.js'\nimport { mailFor, send } from './mail.js'\n\n// Every mail of a batch is made before the first one is sent.\nconst size = Number(process.env.MAIL_BATCH_SIZE ?? 50)\n\nfor (;;) {\n  const orders = await nextOrders(size)\n  const mails = await Promise.all(orders.map(mailFor))\n  await send(mails)\n}\n"
    : "import { createServer } from 'node:http'\nimport { routes } from './routes.js'\n\nconst port = Number(process.env.PORT ?? 3000)\ncreateServer(routes).listen(port, () => console.log(`listening on ${port}`))\n",
  '/app/package-lock.json': JSON.stringify({ name: s.name, lockfileVersion: 3, requires: true, packages: { '': { name: s.name, engines: { node: '>=24' } } } }, null, 2) + '\n',
  '/app/build.js': "import { cp, mkdir } from 'node:fs/promises'\n\nawait mkdir('dist', { recursive: true })\nawait cp('public', 'dist', { recursive: true })\nconsole.log('ready')\n",
  '/app/README.md': `# ${s.name}\n\nPart of the Acme shop.\n`,
  ...(s.name === 'worker' ? {
    '/app/queue.js': "import { createClient } from 'redis'\n\nconst redis = await createClient({ url: process.env.REDIS_URL }).connect()\n\nexport async function nextOrders(size) {\n  const { element } = await redis.blPop('mails', 0)\n  const more = (await redis.lPopCount('mails', size - 1)) ?? []\n  return [element, ...more].map(JSON.parse)\n}\n",
    '/app/mail.js': "import { createTransport } from 'nodemailer'\nimport { invoice } from './invoice.js'\n\nconst smtp = createTransport({ host: 'mail.example.com', auth: { user: 'orders', pass: process.env.SMTP_PASSWORD } })\n\nexport const mailFor = async (order) => ({ from: process.env.MAIL_FROM, to: order.email, subject: `Your order ${order.id}`, attachments: [await invoice(order)] })\nexport const send = (mails) => Promise.all(mails.map((m) => smtp.sendMail(m)))\n",
  } : { '/app/routes.js': "export function routes(req, res) {\n  if (req.url === '/healthz') return res.end('ok')\n  // …the pages of the shop\n  res.writeHead(404).end('There is no such page.')\n}\n", '/app/public/robots.txt': 'User-agent: *\nAllow: /\n', '/app/public/favicon.svg': '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8"><circle cx="4" cy="4" r="3"/></svg>\n' }),
})
const ghost: Record<string, string> = {
  '/var/lib/ghost/config.production.json': '{\n  "server": { "port": 2368, "host": "0.0.0.0" },\n  "logging": { "transports": ["stdout"] }\n}\n',
  '/var/lib/ghost/content/settings/routes.yaml': 'routes:\n\ncollections:\n  /:\n    permalink: /{slug}/\n    template: index\n\ntaxonomies:\n  tag: /tag/{slug}/\n  author: /author/{slug}/\n',
  '/var/lib/ghost/content/themes/workshop/package.json': '{\n  "name": "workshop",\n  "version": "1.4.0"\n}\n',
}

export function treeOf(s: Service): Tree {
  let t = trees.get(key(s))
  if (t) return t
  t = new Map()
  trees.set(key(s), t)
  const at = deploys.get(key(s))?.[0]?.created_at ?? iso(Date.now())
  for (const dir of ['/bin', '/etc', '/home', '/lib', '/tmp', '/usr', '/var']) t.set(dir, { text: null, at: iso(Date.now() - 60 * DAY) })
  const all = { '/etc/hostname': hex(12, s.id, 'c') + '\n', '/etc/os-release': 'NAME="Alpine Linux"\nID=alpine\nVERSION_ID=3.22.2\n', ...(s.git ? code(s) : s.name === 'ghost' ? ghost : {}) }
  for (const [path, text] of Object.entries(all)) put(t, path, { text, at })
  for (const v of s.spec.volumes ?? []) folder(t, v.path, at)
  for (const f of s.spec.files ?? []) put(t, f.path, { text: s.spec.env?.[f.variable] ?? '', at })
  return t
}

function folder(t: Tree, path: string, at: string) {
  for (let p = path; p.length > 1; p = up(p)) if (!t.has(p)) t.set(p, { text: null, at })
}
const up = (path: string) => path.slice(0, path.lastIndexOf('/')) || '/'
export function put(t: Tree, path: string, f: { text: string | null; at: string; size?: number; blob?: Blob }) {
  folder(t, up(path), f.at)
  t.set(path, f)
}

const missing = (path: string) => new APIError(`there is no ${path}`, 404, false, { code: 'missing' })
const sizeOf = (f: { text: string | null; size?: number }) => f.size ?? new Blob([f.text ?? '']).size

export function list(s: Service, path: string): FileListing {
  const t = treeOf(s)
  const at = path || (s.git ? '/app' : s.spec.volumes?.[0]?.path ?? '/')
  if (at !== '/' && t.get(at)?.text !== null) throw missing(at)
  const entries: FileEntry[] = [...t].filter(([p]) => p !== '/' && up(p) === at).map(([p, f]) => ({
    name: p.slice(p.lastIndexOf('/') + 1), kind: f.text === null ? 'folder' : 'file', size: f.text === null ? 0 : sizeOf(f), modified: f.at, mode: f.text === null ? 'drwxr-xr-x' : '-rw-r--r--', owner: p.startsWith('/app') ? 'node' : 'root',
  }))
  return { path: at, entries: entries.sort((a, b) => (a.kind === b.kind ? a.name.localeCompare(b.name) : a.kind === 'folder' ? -1 : 1)) }
}

const versionOf = (text: string) => hex(16, text.length, dice(text))
export function content(s: Service, path: string): FileContent {
  const f = treeOf(s).get(path)
  if (!f || f.text === null) throw missing(path)
  const binary = !!f.blob && !/^(text\/|application\/json)/.test(f.blob.type)
  return { path, text: binary ? '' : f.text, size: sizeOf(f), modified: f.at, mode: '-rw-r--r--', version: versionOf(f.text), writable: true, ...(binary && { binary }) }
}

export function save(s: Service, f: { path: string; text: string; version: string }): { version: string } {
  const t = treeOf(s), old = t.get(f.path)
  if (f.version === 'new' && old) throw new APIError(`${f.path} is already there`, 409, false, { code: 'exists' })
  put(t, f.path, { text: f.text, at: iso(Date.now()) })
  return { version: versionOf(f.text) }
}

export function alter(s: Service, c: { action: 'folder' | 'move' | 'delete'; path: string; to?: string }) {
  const t = treeOf(s)
  if (c.action === 'folder') return folder(t, c.path, iso(Date.now()))
  for (const [p, f] of [...t]) {
    if (p !== c.path && !p.startsWith(c.path + '/')) continue
    t.delete(p)
    if (c.action === 'move' && c.to) put(t, c.to + p.slice(c.path.length), f)
  }
}
