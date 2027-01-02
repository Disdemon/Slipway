// Takes the landing page's pictures of the dashboard from the live demo, which
// must be built first (pnpm demo in web/). They are made for each build of the
// site, so they show the dashboard as it is (docs/adr/0093-live-demo.md).
import { readFile, writeFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { base, serve } from './serve.mjs'

// sharp comes with Astro, which makes its own pictures with it.
const sharp = createRequire(createRequire(import.meta.url).resolve('astro/package.json'))('sharp')

const dir = fileURLToPath(new URL('../public', import.meta.url))
const site = await serve(dir)
const browser = await chromium.launch()
const STRIP = 40 // the demo's own, above the dashboard
const shop = '/projects/storefront/production'
const taken = []

// open starts a visit of its own, with the look someone chose.
async function open(width, height, colorScheme, look) {
  const context = await browser.newContext({ viewport: { width, height: height + STRIP }, deviceScaleFactor: 2, colorScheme })
  if (look) await context.addInitScript((v) => localStorage.setItem('dokforge.prefs', JSON.stringify({ look: v })), look)
  const page = await context.newPage()
  page.setDefaultTimeout(20_000)
  await page.goto(`${site.origin}${base}/demo/`)
  await page.getByRole('link', { name: 'Marketplace' }).or(page.getByRole('button', { name: /menu/i })).first().waitFor()
  return page
}

const go = (page, to) => page.evaluate((to) => { history.pushState(null, '', to); dispatchEvent(new PopStateEvent('popstate')) }, `${base}/demo${to}`)

// settled waits until nothing loads, moves in or says what was just done.
async function settled(page, text) {
  await page.getByText(text).first().waitFor()
  await page.locator('[aria-label="Loading"]').first().waitFor({ state: 'hidden' }).catch(() => {})
  await page.waitForTimeout(1500)
}

async function save(page, name, clip) {
  const png = await page.screenshot({ clip })
  await writeFile(`${dir}/demo/${name}.webp`, await sharp(png).webp({ quality: 88 }).toBuffer())
  taken.push(name)
}
const all = (page) => { const { width, height } = page.viewportSize(); return { x: 0, y: STRIP, width, height: height - STRIP } }

// panel is what is open beside the map, from its top and so high.
async function panel(page, height) {
  const b = await page.locator('aside, section, [role="complementary"]').filter({ has: page.getByRole('button', { name: 'Open as a full page' }) }).last().boundingBox()
  // The handle on its edge is left out.
  return { x: Math.ceil(b.x) + 6, y: b.y, width: Math.floor(b.width) - 12, height }
}

async function map(width, height, name, scheme) {
  const page = await open(width, height, scheme)
  await go(page, shop)
  await settled(page, 'acme/shop-worker')
  await page.waitForTimeout(1500)
  await save(page, `${name}-${scheme}`, all(page))
  await page.context().close()
}

async function screens(scheme) {
  const page = await open(1440, 900, scheme)
  await go(page, `${shop}/services/worker`)
  await settled(page, 'What changed last')
  await save(page, `broken-${scheme}`, await panel(page, 688))
  await go(page, `${shop}/services/web`)
  await settled(page, 'Requests every')
  await save(page, `app-${scheme}`, await panel(page, 688))
  await go(page, `${shop}/services/shop-db`)
  await settled(page, 'Is the data safe?')
  await save(page, `database-${scheme}`, await panel(page, 528))
  await go(page, `${shop}/logs`)
  await settled(page, 'last hour')
  await page.waitForTimeout(2500)
  await save(page, `logs-${scheme}`, { x: 252, y: 106, width: 1176, height: 540 })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await go(page, '/marketplace')
  await settled(page, 'Open WebUI')
  await page.waitForTimeout(1500)
  await save(page, `marketplace-${scheme}`, { x: 488, y: 258, width: 936, height: 526 })
  await page.setViewportSize({ width: 1180, height: 760 })
  await go(page, '/projects/storefront/pr-42')
  await settled(page, 'Remove preview')
  await save(page, `preview-${scheme}`, { x: 240, y: STRIP, width: 940, height: 720 })
  await page.context().close()
}

// phones takes the same screens on a phone, below what stays at its top. Two
// are as high as what they are there to show.
async function phones(scheme) {
  const page = await open(390, 1300, scheme)
  for (const [name, to, text, y, height = 560] of [
    ['broken', `${shop}/services/worker`, 'What changed last', 276, 760],
    ['app', `${shop}/services/web`, 'Requests every', 138, 720],
    ['database', `${shop}/services/shop-db`, 'Is the data safe?', 138],
    ['logs', `${shop}/logs`, 'last hour', 180],
    ['marketplace', '/marketplace', 'NocoDB', 220],
    ['preview', '/projects/storefront/pr-42', 'Remove preview', 138],
  ]) {
    await go(page, to)
    await settled(page, text)
    await page.evaluate(() => scrollTo(0, 0))
    await save(page, `${name}-phone-${scheme}`, { x: 0, y, width: 390, height })
  }
  await page.context().close()
}

async function look(id, scheme) {
  for (const [phone, w, h] of [['', 1440, 672], ['-phone', 390, 560]]) {
    const page = await open(w, h, scheme, id)
    await settled(page, 'need attention')
    await save(page, `look-${id}${phone}-${scheme}`, all(page))
    await page.context().close()
  }
}

// social is the picture a link to the site has in a chat.
async function social() {
  const data = async (file, type) => `data:${type};base64,${(await readFile(file)).toString('base64')}`
  const font = await data(fileURLToPath(import.meta.resolve('@fontsource-variable/inter/files/inter-latin-wght-normal.woff2')), 'font/woff2')
  const page = await browser.newPage({ viewport: { width: 1280, height: 640 } })
  await page.setContent(`<style>
    @font-face { font-family: Inter; font-weight: 100 900; src: url(${font}) }
    body { margin: 0; width: 1280px; height: 640px; overflow: hidden; position: relative; background: #0a0a0b radial-gradient(rgba(255,255,255,.07) 1px, transparent 1px) 0 0 / 22px 22px; color: #f4f4f5; font-family: Inter }
    div { position: absolute; left: 64px; top: 64px; font-size: 30px; font-weight: 650; display: flex; align-items: center; gap: 16px }
    h1 { position: absolute; left: 64px; top: 232px; margin: 0; white-space: nowrap; font-size: 56px; line-height: 1.08; letter-spacing: -.035em; font-weight: 700 }
    b { color: #2dd4bf; font-weight: 700 }
    p { position: absolute; left: 64px; top: 384px; margin: 0; width: 480px; font-size: 24px; line-height: 1.4; color: #a9a9b2 }
    .map { position: absolute; left: 660px; top: 64px; height: 860px; border: 1px solid #3a3a40; border-radius: 14px; box-shadow: 0 0 90px -20px rgba(45,212,191,.4) }
  </style><div><img src="${await data(`${dir}/favicon.svg`, 'image/svg+xml')}" width="52" height="52">DokForge</div>
  <h1>Push to deploy,<br><b>on servers you own.</b></h1><p>Free and open source. Your apps and databases, on your own Linux servers.</p>
  <img class="map" src="${await data(`${dir}/demo/map-dark.webp`, 'image/webp')}">`)
  await page.evaluate(() => Promise.all([document.fonts.load('700 56px Inter'), ...[...document.images].map((i) => i.decode())]))
  await page.screenshot({ path: `${dir}/demo/social.png` })
  taken.push('social')
}

const both = ['dark', 'light']
await Promise.all(both.flatMap((c) => [map(1280, 760, 'map', c), map(390, 760, 'phone', c), screens(c), phones(c)]))
await Promise.all(['dokforge', 'nord', 'rose-pine', 'everforest'].flatMap((l) => both.map((c) => look(l, c))))
await social()
await browser.close()
site.close()
console.log(`demo-pictures: ${taken.length} pictures in public/demo`)
