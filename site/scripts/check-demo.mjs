// Opens every screen of the built live demo, on a computer and on a phone, and
// goes through what it tells people to try. It fails on an error in the page,
// on a call the demo has no answer for, and on any request that leaves the
// demo (docs/adr/0093-live-demo.md). On each screen it also runs axe, which
// finds what keeps people out who use a keyboard, a screen reader or large text
// (docs/adr/0112-every-browser-and-everyone.md).
//
//   node scripts/check-demo.mjs [--dir dist] [--shots folder] [--only text] [--try text]
//                               [--browser chromium|firefox|webkit]
import { createRequire } from 'node:module'
import { mkdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { parseArgs } from 'node:util'
import * as playwright from 'playwright'
import { base, serve } from './serve.mjs'

const { values: o } = parseArgs({ options: { dir: { type: 'string', default: 'dist' }, shots: { type: 'string' }, only: { type: 'string' }, try: { type: 'string' }, browser: { type: 'string', default: 'chromium' } } })
const axe = readFileSync(createRequire(import.meta.url).resolve('axe-core/axe.min.js'), 'utf8')
const { origin, close } = await serve(o.dir)
const demo = `${base}/demo`

const shop = '/projects/storefront/production'
const tabs = {
  web: ['', 'deployments', 'variables', 'logs', 'metrics', 'domains', 'settings', 'shell', 'files', 'cron', 'security', 'diagnosis'], api: ['', 'security', 'cron', 'metrics', 'files'], worker: ['', 'deployments', 'diagnosis', 'logs', 'metrics', 'variables'],
  'shop-db': ['', 'deployments', 'data', 'database', 'variables', 'logs', 'settings', 'shell'], cache: ['', 'data', 'database'], uploads: ['', 'database', 'domains'], help: ['', 'settings'],
}
const screens = [
  '/', '/move-in', '/marketplace', '/marketplace/n8n', '/everything', '/everything/domains', '/everything/deployments', '/everything/deployments?status=failed', '/everything/backups', '/everything/backups?show=history', '/servers', '/servers/fra-1', '/servers/fra-2', '/servers/nbg-1', '/projects/statistics/production/services/umami-db/database', '/uptime', '/alerts', '/approvals', '/connect', '/settings/audit',
  ...['account', 'appearance', 'devices', 'tools', 'tokens', 'team', 'git', 'registries', 'servers', 'scanning', 'templates', 'backups', 'notifications', 'address', 'logs', 'ai', 'updates'].map((s) => `/settings#${s}`),
  ...['', '/logs', '/logs?show=history&range=24h&level=error', '/traces', '/traces?sort=slowest&failed=true&range=24h', '/metrics', '/activity', '/settings'].map((t) => shop + t), '/projects/storefront/staging', '/projects/storefront/staging/traces', '/projects/storefront/pr-42', '/projects/blog', '/projects/statistics',
  ...Object.entries(tabs).flatMap(([s, list]) => list.map((t) => `${shop}/services/${s}${t && `/${t}`}`)),
  '/projects/storefront/staging/services/web', '/projects/blog/production/services/ghost', '/projects/blog/production/services/ghost/backups', '/projects/blog/production/services/ghost-db', '/projects/blog/production/services/ghost-db/data', '/projects/statistics/production/services/umami-db', '/projects/statistics/production/services/umami/settings',
].filter((s) => !o.try && (!o.only || s.includes(o.only)))

const problems = [], titles = {}
const browser = await playwright[o.browser].launch()

async function open(size, where) {
  // Without movement: axe would measure colors halfway through a change.
  const context = await browser.newContext({ reducedMotion: 'reduce', ...size })
  const page = await context.newPage()
  page.setDefaultTimeout(20_000)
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
// settled waits until nothing on the screen is a placeholder (Skeleton) any more.
const settled = async (page) => {
  await page.waitForTimeout(400)
  await page.waitForFunction(() => !document.querySelector('.animate-pulse[class*="bg-raised"]'), undefined, { timeout: 8000 }).catch(() => {})
}
const shot = async (page, name) => { if (o.shots) await page.screenshot({ path: join(o.shots, `${name.replace(/[^a-z0-9-]+/gi, '_')}.png`) }) }

// barriers are what axe finds wrong for the WCAG levels A and AA.
async function barriers(page) {
  if (!(await page.evaluate(() => 'axe' in window))) await page.evaluate(axe)
  const measure = () => page.evaluate(async () => {
    // A color halfway through a change is nobody's to read.
    const ends = document.getAnimations().filter((a) => a.playState === 'running' && a.effect?.getComputedTiming().endTime !== Infinity).map((a) => a.finished.catch(() => {}))
    await Promise.race([Promise.all(ends), new Promise((done) => setTimeout(done, 600))])
    const { violations } = await window.axe.run({ exclude: ['[data-base-ui-focus-guard]'] }, { runOnly: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'], resultTypes: ['violations'] })
    // A click anywhere on a log line does what its small arrow does.
    const same = (v, n) => v.id === 'target-size' && n.html.includes('its fields')
    return violations.flatMap((v) => v.nodes.filter((n) => !same(v, n)).map((n) => `${v.id}: ${n.target.join(' ')} ${n.any[0]?.message ?? n.all[0]?.message ?? v.help}`))
  })
  let found = await measure()
  // A button that was busy a moment ago, or is again with each new log line,
  // may change while axe looks. What is wrong stays wrong, so colors are
  // measured again, and only what every look finds counts.
  for (let i = 0; i < 3 && found.some((f) => f.startsWith('color-contrast')); i++) {
    await page.waitForTimeout(700)
    const again = new Set((await measure()).map(place))
    found = found.filter((f) => !f.startsWith('color-contrast') || again.has(place(f)))
  }
  return found
}

// place is what axe found and where, without the colors it measured.
const place = (f) => f.split(' Element has ')[0]

async function walk(size, where, list) {
  const page = await open(size, where)
  await ready(page)
  for (const s of list) {
    const before = s === '/' ? '' : await page.evaluate(() => document.querySelector('main')?.innerText)
    await go(page, s)
    const moved = await page.waitForFunction((old) => document.querySelector('main')?.innerText !== old, before, { timeout: 8000 }).catch(() => false)
    await settled(page)
    const wrong = await page.evaluate(() => [
      ...[...document.querySelectorAll('[role="alert"]')].map((e) => e.textContent?.trim()).filter((t) => t && /demo|slipd|undefined|NaN|cannot|there is no/i.test(t) && t !== 'This browser cannot use passkeys.'),
      ...(/There is no such page|\bundefined\b|\bNaN\b|Invalid Date/.exec(document.body.innerText) ?? []),
      // <main> scrolls by itself, so the document does not grow with what is in it.
      ...([document.documentElement, document.querySelector('main')].some((e) => e && e.scrollWidth > e.clientWidth + 1) ? ['wider than the window'] : []),
      ...(document.querySelector('main')?.innerText.trim() ? [] : ['empty']),
      ...(document.querySelectorAll('h1').length === 1 ? [] : [`has ${document.querySelectorAll('h1').length} main headings`]),
    ])
    const title = await page.title(), path = s.replace(/[?#].*/, '')
    if ((titles[title] ??= path) !== path) wrong.push(`has the same tab title as ${titles[title]}: ${title}`)
    if (!moved) wrong.push('looks the same as the screen before it')
    wrong.push(...await barriers(page))
    for (const w of wrong) problems.push(`${where} ${s}: ${w}`)
    await shot(page, `${where}${s}`)
  }
  await page.context().close()
}

// look is for what opens on top of a screen: a picture, and what bars people.
async function look(page, name) {
  await page.waitForTimeout(300)
  for (const b of await barriers(page)) problems.push(`${name}: ${b}`)
  await shot(page, name)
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
    await look(page, 'try-fixed')
  },
  async 'fix the code'(page) {
    await go(page, `${shop}/services/worker/diagnosis`)
    await page.getByRole('button', { name: 'Write the fix' }).click()
    // On a slow computer it may be written before anyone sees it being so.
    const written = page.getByRole('button', { name: 'Open pull request' })
    await page.getByRole('button', { name: 'Stop' }).or(written).waitFor({ timeout: 20_000 })
    await look(page, 'try-code-writing')
    await written.waitFor({ timeout: 20_000 })
    await look(page, 'try-code')
    await page.getByRole('button', { name: 'Open pull request' }).click()
    await page.getByRole('button', { name: 'Close pull request' }).click()
    await page.getByRole('dialog').getByRole('button', { name: 'Close it' }).click()
    await page.getByText('Pull request closed', { exact: true }).waitFor({ timeout: 20_000 })
    await look(page, 'try-code-closed')
  },
  async 'see what a slow request waited for'(page) {
    await page.getByRole('button', { name: 'Things to try' }).click()
    await page.getByRole('button', { name: /^See what a slow request/ }).click()
    await page.getByRole('heading', { name: 'Where the time went' }).waitFor()
    await look(page, 'try-trace')
    await page.getByRole('button', { name: 'Show it' }).click()
    await page.getByRole('button', { name: /^Show all \d/ }).click()
    await page.getByLabel(/^Show every step/).check()
    await look(page, 'try-trace-steps')
    await go(page, '/projects/blog/production/traces')
    await page.getByRole('button', { name: 'Follow their requests' }).click()
    await page.getByRole('button', { name: /^Review/ }).first().click()
    await page.getByRole('button', { name: /^Deploy 1/ }).click()
    await page.getByRole('heading', { name: /^How long/ }).waitFor({ timeout: 30_000 })
    await look(page, 'try-trace-on')
  },
  async 'move a database to a newer version'(page) {
    await go(page, `${shop}/services/shop-db/database`)
    const sure = (name) => page.getByRole('dialog').getByRole('button', { name }).click()
    await page.getByRole('button', { name: 'Practise the move' }).click()
    await look(page, 'try-upgrade-practise')
    await sure('Practise the move')
    await page.getByText('The data is copied and counted').waitFor()
    await look(page, 'try-upgrade-copying')
    await page.getByRole('button', { name: 'Move to 18' }).click({ timeout: 20_000 })
    await look(page, 'try-upgrade-move')
    await sure('Move to 18')
    await page.getByRole('button', { name: 'Go back to 17' }).waitFor({ timeout: 20_000 })
    await look(page, 'try-upgrade-done')
  },
  async 'give a colleague a login'(page) {
    await go(page, `${shop}/services/shop-db/database`)
    await page.getByRole('button', { name: 'Add a look-only login' }).click()
    await page.getByLabel(/Who or what/).fill('anna')
    await look(page, 'try-login')
    await page.getByRole('button', { name: 'Add the login' }).click()
    await page.getByText('anna_readonly can sign in').waitFor()
    await look(page, 'try-login-made')
    await page.getByRole('button', { name: 'I saved it' }).click()
    await page.getByRole('button', { name: 'Remove anna_readonly' }).waitFor()
    await page.getByRole('button', { name: 'Change password' }).click()
    await look(page, 'try-password')
    await page.keyboard.press('Escape')
    await page.getByRole('button', { name: 'Turn on the pool' }).click()
    await look(page, 'try-pool')
    await page.getByRole('dialog').getByRole('button', { name: 'Turn on the pool' }).click()
    await page.getByRole('button', { name: 'Turn off the pool' }).waitFor()
    await look(page, 'try-pool-on')
  },
  async 'move away on the same server'(page) {
    await page.getByRole('button', { name: 'Things to try' }).click()
    await page.getByRole('button', { name: /Move away from Dokploy/ }).click()
    await page.getByLabel('An API key').fill('anything')
    await look(page, 'try-beside')
    await page.getByRole('button', { name: 'Read the server' }).click()
    await page.getByRole('button', { name: 'Recreate here' }).click()
    const copy = page.getByRole('button', { name: 'Copy files: uptime-kuma' })
    await copy.waitFor({ timeout: 20_000 })
    await look(page, 'try-beside-made')
    await copy.click()
    await look(page, 'try-beside-copy')
    await page.getByRole('dialog').getByRole('button', { name: 'Copy files' }).click()
    await page.getByRole('button', { name: 'Copy again: uptime-kuma' }).waitFor({ timeout: 15_000 })
    await page.getByRole('button', { name: 'Move over: uptime-kuma' }).click()
    await page.getByText('the old one starts again by itself').waitFor()
    await look(page, 'try-beside-move')
    await page.getByRole('dialog').getByRole('button', { name: 'Move over' }).click()
    await page.getByText('Copying what was saved since').first().waitFor({ timeout: 10_000 })
    await look(page, 'try-beside-moving')
    await page.getByRole('button', { name: 'Go back: uptime-kuma' }).waitFor({ timeout: 20_000 })
    await look(page, 'try-beside-moved')
    await page.getByRole('button', { name: 'Copy again: uptime-kuma' }).click()
    await page.getByText('is lost').waitFor()
    await look(page, 'try-beside-late')
    await page.keyboard.press('Escape')
    await go(page, '/servers/fra-1')
    await page.getByRole('button', { name: 'Go back: uptime-kuma' }).waitFor()
    await look(page, 'try-beside-server')
    await page.getByRole('button', { name: 'Go back: uptime-kuma' }).click()
    await look(page, 'try-beside-back')
    await page.getByRole('dialog').getByRole('button', { name: 'Go back' }).click()
    await page.getByRole('button', { name: 'Move over: uptime-kuma' }).waitFor({ timeout: 15_000 })
    await page.getByText('Switch single domains yourself').click()
    await page.getByRole('button', { name: 'Switch here: status.example.com' }).click()
    await page.getByText('Then copy once more, and switch.').waitFor()
    await look(page, 'try-beside-switch')
    await page.getByRole('dialog').getByRole('button', { name: 'Switch here' }).click()
    await page.getByRole('button', { name: 'Switch back: status.example.com' }).and(page.locator(':enabled')).waitFor({ timeout: 15_000 })
    await page.getByRole('button', { name: 'Take over ports 80 and 443' }).click()
    await look(page, 'try-beside-take')
    await page.getByLabel(/Go on without that data/).check()
    await page.getByRole('dialog').getByRole('button', { name: 'Take them over' }).click()
    await page.getByRole('button', { name: 'Give the ports back' }).waitFor({ timeout: 15_000 })
    await look(page, 'try-beside-taken')
    await page.getByRole('button', { name: 'Turn Dokploy off' }).click()
    await look(page, 'try-beside-off')
    await page.getByRole('dialog').getByRole('button', { name: 'Turn it off' }).click()
    await page.getByRole('button', { name: 'Delete Dokploy' }).click({ timeout: 15_000 })
    await look(page, 'try-beside-delete')
    await page.getByLabel(/nothing is missing/).check()
    await page.getByRole('dialog').getByRole('button', { name: 'Delete Dokploy' }).click()
    await page.getByText('Dokploy is gone').waitFor({ timeout: 15_000 })
    await look(page, 'try-beside-gone')
  },
  async 'serve a website without a container'(page) {
    await page.getByRole('button', { name: 'Things to try' }).click()
    await page.getByRole('button', { name: /Serve a website without/ }).click()
    await look(page, 'try-site')
    await page.getByRole('button', { name: 'Serve without a container' }).click()
    await page.getByRole('button', { name: /^Review/ }).first().click()
    await page.getByText('Website without a container').first().waitFor()
    await look(page, 'try-site-review')
    await page.getByRole('button', { name: /^Deploy/ }).last().click()
    await page.getByText('Online', { exact: true }).first().waitFor({ timeout: 20_000 })
    for (const tab of ['', '/settings', '/domains', '/logs', '/metrics', '/security']) {
      await go(page, `${shop}/services/help${tab}`)
      await look(page, `try-site-on${tab}`)
    }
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
    await look(page, 'try-install')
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
    await look(page, 'try-variable')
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
    await look(page, 'try-ask')
    await page.getByRole('dialog').getByRole('button', { name: /^Deploy/ }).click()
    await go(page, `${shop}/services/worker`)
    await page.getByText('memory', { exact: false }).first().waitFor({ timeout: 15_000 })
  },
  async 'preview a branch'(page) {
    await go(page, shop)
    await page.getByRole('button', { name: /^Environment / }).click()
    await page.getByText('New preview of a branch or image').click()
    await page.getByRole('button', { name: /^spring-sale/ }).click()
    await look(page, 'try-preview')
    await page.getByRole('button', { name: 'Create preview' }).click()
    await page.getByRole('button', { name: 'Watch it start' }).click()
    await page.getByText('Branch spring-sale').waitFor()
  },
  async 'find your way by keyboard'(page) {
    const title = (t) => page.waitForFunction((t) => document.title.includes(t), t)
    await go(page, shop)
    await title('storefront')
    await page.getByRole('button', { name: 'web: Running' }).focus()
    await page.keyboard.press('Enter')
    await title('web · storefront')
    // The keyboard goes into what opened, and back to where it was.
    const at = (name) => page.waitForFunction((name) => (document.activeElement?.getAttribute('aria-label') ?? document.activeElement?.textContent) === name, name)
    await at('Service web')
    await page.keyboard.press('Escape')
    await at('web: Running')
    await page.keyboard.press('c')
    await at('Search for something to add')
    await page.keyboard.press('Escape')
    await at('web: Running')
    await go(page, `${shop}/services/worker/logs`)
    await title('worker: Keeps crashing · Logs')
    await page.keyboard.press('Control+k')
    await look(page, 'try-search')
    await page.keyboard.press('Escape')
    await go(page, shop)
    await page.getByRole('button', { name: 'Actions of api' }).press('Enter')
    await page.getByRole('menu').waitFor()
    await look(page, 'try-menu')
    await page.keyboard.press('Escape')
    await page.getByRole('button', { name: 'Create' }).click()
    await page.getByRole('dialog').waitFor()
    await look(page, 'try-create')
    await go(page, '/settings/audit')
    await page.getByRole('button', { name: 'service.redeploy' }).first().press('Enter')
    await page.getByText(/^Entry #/).waitFor()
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
  await f(page).catch(async (e) => { problems.push(`try "${name}": ${e.message.split('\n').slice(0, 12).join('\n  ')}`); await shot(page, `failed-${name}`) })
  await page.context().close()
}

if (o.shots) mkdirSync(o.shots, { recursive: true })
const third = (n) => screens.filter((_, i) => i % 3 === n)
const wide = { viewport: { width: 1440, height: 900 }, colorScheme: 'dark' }, phone = { viewport: { width: 390, height: 844 }, colorScheme: 'light', hasTouch: true }
await Promise.all([
  ...[0, 1, 2].map((n) => walk(wide, 'computer', third(n))),
  ...[0, 1, 2].map((n) => walk(phone, 'phone', third(n))),
])
// A few at a time: with all at once, a click can take longer than it may.
const todo = o.only ? [] : Object.entries(tries).filter(([name]) => !o.try || name.includes(o.try)), tried = todo.length
await Promise.all([1, 2, 3, 4].map(async () => { for (let t; (t = todo.shift());) await attempt(...t) }))
await browser.close()
close()

const unique = [...new Set(problems)]
if (unique.length) {
  console.error(`The demo has ${unique.length} problem${unique.length === 1 ? '' : 's'}:\n${unique.map((p) => `  ${p}`).join('\n')}`)
  // On GitHub it is then also on the pull request, not only in the log.
  if (process.env.GITHUB_ACTIONS) console.log(`::error title=The demo in ${o.browser}::${unique.slice(0, 40).join('\n').replace(/%/g, '%25').replace(/\n/g, '%0A')}`)
  process.exit(1)
}
console.log(`The demo works: ${screens.length} screens on a computer and a phone${o.only ? '' : `, and ${tried} things to try`}.`)
