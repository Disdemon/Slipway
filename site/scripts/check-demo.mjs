// Opens every screen of the built live demo, on a computer and on a phone, and
// goes through what it tells people to try. It fails on an error in the page,
// on a call the demo has no answer for, and on any request that leaves the
// demo (docs/adr/0093-live-demo.md).
//
//   node scripts/check-demo.mjs [--dir dist] [--shots folder] [--only text]
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { parseArgs } from 'node:util'
import { chromium } from 'playwright'
import { base, serve } from './serve.mjs'

const { values: o } = parseArgs({ options: { dir: { type: 'string', default: 'dist' }, shots: { type: 'string' }, only: { type: 'string' } } })
const { origin, close } = await serve(o.dir)
const demo = `${base}/demo`

const shop = '/projects/storefront/production'
const tabs = {
  web: ['', 'deployments', 'variables', 'logs', 'metrics', 'domains', 'settings', 'shell', 'files', 'cron', 'security', 'diagnosis'], api: ['', 'security', 'cron', 'metrics', 'files'], worker: ['', 'deployments', 'diagnosis', 'logs', 'metrics', 'variables'],
  'shop-db': ['', 'deployments', 'data', 'database', 'variables', 'logs', 'settings', 'shell'], cache: ['', 'data', 'database'], uploads: ['', 'database', 'domains'],
}
const screens = [
  '/', '/move-in', '/marketplace', '/marketplace/n8n', '/everything', '/everything/domains', '/everything/deployments', '/everything/deployments?status=failed', '/everything/backups', '/everything/backups?show=history', '/servers', '/servers/fra-1', '/servers/fra-2', '/servers/nbg-1', '/projects/statistics/production/services/umami-db/database', '/uptime', '/alerts', '/approvals', '/connect', '/settings/audit',
  ...['account', 'appearance', 'tools', 'tokens', 'team', 'git', 'registries', 'servers', 'scanning', 'templates', 'backups', 'notifications', 'logs', 'ai', 'updates'].map((s) => `/settings#${s}`),
  ...['', '/logs', '/logs?show=history&range=24h&level=error', '/metrics', '/activity', '/settings'].map((t) => shop + t), '/projects/storefront/staging', '/projects/storefront/pr-42', '/projects/blog', '/projects/statistics',
  ...Object.entries(tabs).flatMap(([s, list]) => list.map((t) => `${shop}/services/${s}${t && `/${t}`}`)),
  '/projects/storefront/staging/services/web', '/projects/blog/production/services/ghost', '/projects/blog/production/services/ghost/backups', '/projects/blog/production/services/ghost-db', '/projects/blog/production/services/ghost-db/data', '/projects/statistics/production/services/umami-db', '/projects/statistics/production/services/umami/settings',
].filter((s) => !o.only || s.includes(o.only))

const problems = []
const browser = await chromium.launch()

async function open(size, where) {
  const context = await browser.newContext(size)
  const page = await context.newPage()
  page.setDefaultTimeout(8000)
  const at = () => `${where} ${page.url().replace(origin + demo, '') || '/'}`
  page.on('console', (m) => m.type() === 'error' && problems.push(`${at()}: ${m.text().slice(0, 300)}`))
  page.on('pageerror', (e) => problems.push(`${at()}: ${e.message}`))
  page.on('request', (q) => { if (!/^(data|blob):/.test(q.url()) && !q.url().startsWith(`${origin}${demo}/`)) problems.push(`${at()}: asks for ${q.url()}`) })
  return page
}
// go changes the page as a click does, so the made-up world stays.
const go = (page, to) => page.evaluate(([path]) => { history.pushState(null, '', path); dispatchEvent(new PopStateEvent('popstate')) }, [demo + to])
const ready = async (page) => {
  await page.goto(`${origin}${demo}/`)
  await page.getByRole('heading', { level: 1 }).first().waitFor()
}
const settled = async (page) => {
  await page.waitForTimeout(400)
  await page.waitForFunction(() => !document.querySelector('[aria-label="Loading"], .animate-pulse.rounded-md'), undefined, { timeout: 8000 }).catch(() => {})
}
const shot = async (page, name) => { if (o.shots) await page.screenshot({ path: join(o.shots, `${name.replace(/[^a-z0-9-]+/gi, '_')}.png`) }) }

async function walk(size, where, list) {
  const page = await open(size, where)
  await ready(page)
  for (const s of list) {
    const before = s === '/' ? '' : await page.evaluate(() => document.querySelector('main')?.innerText)
    await go(page, s)
    const moved = await page.waitForFunction((old) => document.querySelector('main')?.innerText !== old, before, { timeout: 8000 }).catch(() => false)
    await settled(page)
    const wrong = await page.evaluate(() => [
      ...[...document.querySelectorAll('[role="alert"]')].map((e) => e.textContent?.trim()).filter((t) => t && /demo|slipd|undefined|NaN|cannot|there is no/i.test(t)),
      ...(/There is no such page|\bundefined\b|\bNaN\b|Invalid Date/.exec(document.body.innerText) ?? []),
      ...(document.documentElement.scrollWidth > innerWidth + 1 ? ['wider than the window'] : []),
      ...(document.querySelector('main')?.innerText.trim() ? [] : ['empty']),
    ])
    if (!moved) wrong.push('looks the same as the screen before it')
    for (const w of wrong) problems.push(`${where} ${s}: ${w}`)
    await shot(page, `${where}${s}`)
  }
  await page.context().close()
}

// tries are what the demo invites people to do, and must work.
const tries = {
  async 'fix the worker'(page) {
    await go(page, `${shop}/services/worker/diagnosis`)
    await page.getByRole('button', { name: /approve/i }).first().click()
    const sure = page.getByRole('dialog').getByRole('button', { name: /approve/i })
    if (await sure.isVisible().catch(() => false)) await sure.click()
    await go(page, shop)
    await page.getByRole('button', { name: 'worker: Running' }).waitFor({ timeout: 15_000 })
    await go(page, '/')
    await page.getByRole('heading', { name: 'All is well' }).waitFor({ timeout: 15_000 })
    await shot(page, 'try-fixed')
  },
  async 'watch a push go live'(page) {
    await page.getByRole('button', { name: 'Things to try' }).click()
    await page.getByRole('button', { name: /Watch a push go live/ }).click()
    await page.getByText('Building', { exact: true }).first().waitFor()
    await page.getByText('#58').first().waitFor({ timeout: 20_000 })
  },
  async 'install an app'(page) {
    await go(page, '/marketplace/umami')
    await page.getByLabel('Name of the new project').fill('visitors')
    await page.getByLabel('Domain').fill('visitors.example.com')
    await page.getByRole('button', { name: 'Deploy Umami' }).click()
    await page.waitForTimeout(1500)
    await shot(page, 'try-install')
    await go(page, '/projects/visitors')
    for (const s of ['umami', 'umami-db']) await page.getByRole('button', { name: `${s}: Running` }).waitFor({ timeout: 15_000 })
  },
  async 'change a variable'(page) {
    await go(page, `${shop}/services/api/variables`)
    await page.getByRole('button', { name: 'New variable' }).click()
    await page.getByPlaceholder(/name/i).last().fill('FREE_SHIPPING_FROM')
    await page.getByPlaceholder(/value/i).last().fill('60')
    await page.getByRole('button', { name: 'Save', exact: true }).click()
    await page.getByRole('button', { name: /^Review/ }).first().click()
    await shot(page, 'try-variable')
    await page.getByRole('dialog').getByRole('button', { name: /^Deploy/ }).click()
    await go(page, `${shop}/services/api`)
    await page.getByText('set variable FREE_SHIPPING_FROM').first().waitFor({ timeout: 15_000 })
  },
  async 'ask, and ask for a change'(page) {
    await go(page, shop)
    await page.keyboard.press('Control+k')
    await page.getByLabel('Search').fill('why is checkout slow')
    await page.getByRole('option', { name: /^Ask/ }).first().click()
    await page.getByText('Placing an order is the slow step').waitFor({ timeout: 15_000 })
    await page.getByRole('button', { name: 'Stop' }).waitFor({ state: 'hidden' })
    await page.getByLabel('Ask something else').fill('give the worker more memory')
    await page.keyboard.press('Enter')
    await page.getByRole('dialog').getByRole('button', { name: 'Review and deploy' }).click({ timeout: 15_000 })
    await shot(page, 'try-ask')
    await page.getByRole('dialog').getByRole('button', { name: /^Deploy/ }).click()
    await go(page, `${shop}/services/worker`)
    await page.getByText('memory', { exact: false }).first().waitFor({ timeout: 15_000 })
  },
  async 'preview a branch'(page) {
    await go(page, shop)
    await page.getByRole('button', { name: /^Environment / }).click()
    await page.getByText('New preview of a branch or image').click()
    await page.getByRole('option', { name: /spring-sale/ }).getByRole('button').click()
    await shot(page, 'try-preview')
    await page.getByRole('button', { name: 'Create preview' }).click()
    await page.getByRole('button', { name: 'Watch it start' }).click()
    await page.getByText('Branch spring-sale').waitFor()
  },
  async 'a made-up address goes nowhere'(page) {
    await go(page, `${shop}/services/web/domains`)
    await page.locator('a[href^="https://shop.example.com"]').first().click()
    await page.getByText('is made up').first().waitFor()
  },
  async 'a link to a screen opens it'(page) {
    if (o.dir !== 'dist') return
    // It comes by the site's page for what is not there, which asks for more.
    const other = await page.context().newPage()
    await other.goto(`${origin}${demo}${shop}/services/shop-db/data`)
    await other.waitForURL(`${origin}${demo}${shop}/services/shop-db/data`)
    await other.getByRole('cell', { name: '@example.net' }).first().waitFor()
  },
}
async function attempt(name, f) {
  const page = await open({ viewport: { width: 1440, height: 900 } }, `try "${name}"`)
  await ready(page)
  await f(page).catch(async (e) => { problems.push(`try "${name}": ${e.message.split('\n')[0]}`); await shot(page, `failed-${name}`) })
  await page.context().close()
}

if (o.shots) mkdirSync(o.shots, { recursive: true })
const third = (n) => screens.filter((_, i) => i % 3 === n)
const wide = { viewport: { width: 1440, height: 900 }, colorScheme: 'dark' }, phone = { viewport: { width: 390, height: 844 }, colorScheme: 'light', hasTouch: true }
await Promise.all([
  ...[0, 1, 2].map((n) => walk(wide, 'computer', third(n))),
  ...[0, 1, 2].map((n) => walk(phone, 'phone', third(n))),
])
if (!o.only) await Promise.all(Object.entries(tries).map(([n, f]) => attempt(n, f)))
await browser.close()
close()

const unique = [...new Set(problems)]
if (unique.length) {
  console.error(`The demo has ${unique.length} problem${unique.length === 1 ? '' : 's'}:\n${unique.map((p) => `  ${p}`).join('\n')}`)
  process.exit(1)
}
console.log(`The demo works: ${screens.length} screens on a computer and a phone${o.only ? '' : `, and ${Object.keys(tries).length} things to try`}.`)
