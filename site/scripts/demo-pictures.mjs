// Takes the landing page's pictures of the dashboard from the live demo, which
// must be built first (pnpm demo in web/). They are made for each build of the
// site, so they show the dashboard as it is (docs/adr/0093-live-demo.md).
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { base, serve } from './serve.mjs'

const dir = fileURLToPath(new URL('../public', import.meta.url))
const site = await serve(dir)
const browser = await chromium.launch()
const STRIP = 40 // the demo's own, above the dashboard

async function take(name, width, height, colorScheme) {
  const page = await browser.newPage({ viewport: { width, height: height + STRIP }, deviceScaleFactor: 2, colorScheme })
  await page.goto(`${site.origin}${base}/demo/?to=approvals`)
  // The shop on a good day: its one problem is solved first.
  await page.getByRole('button', { name: 'Approve and run' }).click()
  const sure = page.getByRole('dialog').getByRole('button', { name: /approve/i })
  await sure.click({ timeout: 1500 }).catch(() => {})
  await page.evaluate((to) => { history.pushState(null, '', to); dispatchEvent(new PopStateEvent('popstate')) }, `${base}/demo/projects/storefront/production`)
  await page.getByText('acme/shop-worker').first().waitFor()
  await page.getByText(/keeps crashing/i).first().waitFor({ state: 'hidden', timeout: 20_000 })
  await page.locator('[role="status"]').first().waitFor({ state: 'hidden', timeout: 10_000 }).catch(() => {})
  await page.waitForTimeout(5000)
  await page.screenshot({ path: `${dir}/demo/${name}-${colorScheme}.png`, clip: { x: 0, y: STRIP, width, height } })
  await page.close()
}

await Promise.all(['dark', 'light'].flatMap((c) => [take('map', 1280, 760, c), take('phone', 390, 760, c)]))
await browser.close()
site.close()
console.log('demo-pictures: 4 pictures in public/demo')
