// sync-adrs copies the architecture decision records from docs/adr into the
// site, as pages under /adr/. They stay written in docs/adr only: this
// folder is made at build time and not committed.
import { mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const from = join(here, '..', '..', 'docs', 'adr')
const to = join(here, '..', 'src', 'content', 'docs', 'adr')
const repo = 'https://github.com/Disdemon/DokForge/blob/main/'

rmSync(to, { recursive: true, force: true })
mkdirSync(to, { recursive: true })

// link rewrites one markdown link target in docs/adr/<file>.
const link = (target) => {
  if (/^[a-z]+:|^#/.test(target)) return target
  const [path, hash = ''] = target.split('#')
  const anchor = hash ? '#' + hash : ''
  const adr = path.match(/^(?:\.\/)?(\d{4}-[a-z0-9-]+)\.md$/)
  if (adr) return `/adr/${adr[1]}/${anchor}`
  if (path === 'README.md' || path === './README.md') return `/adr/${anchor}`
  // Anything else in the repository opens on GitHub.
  const url = new URL(path, repo + 'docs/adr/').href
  return url + anchor
}

let n = 0
for (const file of readdirSync(from).sort()) {
  if (!file.endsWith('.md')) continue
  const text = readFileSync(join(from, file), 'utf8')
  const heading = text.match(/^# (.+)$/m)
  if (!heading) throw new Error(`${file} has no "# " title`)
  const index = file === 'README.md'
  const title = index ? 'Architecture decisions' : heading[1].replace(/^ADR-0*(\d+):\s*/, '$1 · ')
  const body = text
    .replace(/^# .+\n+/m, '')
    .replace(/\]\(([^)\s]+)\)/g, (_, t) => `](${link(t)})`)
  const order = index ? 0 : Number(file.slice(0, 4))
  const front = [
    '---',
    `title: ${JSON.stringify(title)}`,
    `sidebar: { order: ${order}${index ? ", label: 'All decisions'" : ''} }`,
    `editUrl: ${JSON.stringify(repo.replace('/blob/', '/edit/') + 'docs/adr/' + file)}`,
    '---',
    '',
  ].join('\n')
  writeFileSync(join(to, index ? 'index.md' : file), front + body)
  n++
}
console.log(`sync-adrs: ${n} pages from docs/adr`)
