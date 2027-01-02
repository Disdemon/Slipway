// check-links fails when a page in dist/ links to a page or file of the
// site that does not exist. Run it after astro build.
import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const dist = join(dirname(fileURLToPath(import.meta.url)), '..', 'dist')
const base = (process.env.BASE ?? '/DokForge').replace(/\/$/, '')

const pages = []
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) walk(p)
    else if (name.endsWith('.html')) pages.push(p)
  }
}
walk(dist)

const bad = []
for (const page of pages) {
  const html = readFileSync(page, 'utf8')
  for (const [, url] of html.matchAll(/(?:href|src)="([^"#?]+)[^"]*"/g)) {
    if (!url.startsWith('/') || url.startsWith('//')) continue
    if (base && !url.startsWith(base + '/') && url !== base) {
      bad.push(`${page.slice(dist.length)}: ${url} (outside ${base}/)`)
      continue
    }
    const path = decodeURIComponent(url.slice(base.length))
    const file = join(dist, path)
    if (!existsSync(file) && !existsSync(join(file, 'index.html'))) bad.push(`${page.slice(dist.length)}: ${url}`)
  }
}
if (!existsSync(join(dist, 'demo', 'index.html'))) console.error('The live demo is not built: run "pnpm demo" in web/, then build the site again.')
if (bad.length) {
  console.error(`${bad.length} broken links:\n` + [...new Set(bad)].join('\n'))
  process.exit(1)
}
console.log(`check-links: ${pages.length} pages, no broken links`)
