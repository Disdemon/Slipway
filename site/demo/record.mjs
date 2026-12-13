// record.mjs records the demo video on the landing page: a tour of a
// running Slipway's Control Center, with captions, made by a browser that
// Playwright drives. Run it again after the dashboard changes. ADR-046.
//
//   cd site && pnpm exec playwright install chromium     # once
//   SLIPWAY_URL=https://demo.example.com SLIPWAY_EMAIL=demo@example.com \
//     SLIPWAY_PASSWORD=... node demo/record.mjs [--project shop] [--publish]
//
// Use a demo instance with a few projects and an account whose email you
// don't mind showing: the dashboard shows it. The tour only looks; it
// changes nothing. Without SLIPWAY_PASSWORD, it reads the password from
// standard input.
//
// It writes demo/out/slipway-demo.webm and a screenshot per scene. With
// ffmpeg on the PATH it also writes slipway-demo.mp4, and --publish copies
// the video to public/demo/, where the landing page shows it.
import { execFileSync } from 'node:child_process'
import { copyFileSync, mkdirSync, readFileSync, renameSync, rmSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import { chromium } from 'playwright'

const here = dirname(fileURLToPath(import.meta.url))
const out = join(here, 'out')
const { values: opts } = parseArgs({
  options: {
    project: { type: 'string' },
    publish: { type: 'boolean', default: false },
    width: { type: 'string', default: '1440' },
    height: { type: 'string', default: '900' },
  },
})

const base = (process.env.SLIPWAY_URL ?? '').replace(/\/$/, '')
const email = process.env.SLIPWAY_EMAIL ?? ''
const password = process.env.SLIPWAY_PASSWORD ?? readFileSync(0, 'utf8').trim()
if (!base || !email || !password) {
  console.error('Set SLIPWAY_URL and SLIPWAY_EMAIL, and SLIPWAY_PASSWORD or the password on standard input.')
  process.exit(2)
}

const size = { width: Number(opts.width), height: Number(opts.height) }
rmSync(out, { recursive: true, force: true })
mkdirSync(out, { recursive: true })

const browser = await chromium.launch()
const context = await browser.newContext({ viewport: size, recordVideo: { dir: out, size }, colorScheme: 'dark' })
// Hide the dashboard's two-factor reminder: it is not what the demo shows.
await context.addInitScript(() => localStorage.setItem('slipway.twoFactorNudgeHiddenUntil', String(Date.now() + 864e5)))
const page = await context.newPage()
const pause = (ms) => page.waitForTimeout(ms)

// caption shows a line of text over the bottom of the page.
async function caption(text) {
  await page.evaluate((text) => {
    let el = document.getElementById('demo-caption')
    if (!el) {
      el = document.createElement('div')
      el.id = 'demo-caption'
      el.style.cssText = [
        'position:fixed', 'left:50%', 'bottom:36px', 'transform:translateX(-50%)', 'z-index:2147483647',
        'max-width:80%', 'padding:12px 22px', 'border-radius:12px', 'background:rgba(9,9,11,0.88)',
        'border:1px solid rgba(45,212,191,0.6)', 'color:#f4f4f5', 'font:600 22px/1.35 system-ui,sans-serif',
        'box-shadow:0 10px 40px rgba(0,0,0,0.6)', 'transition:opacity .3s', 'pointer-events:none', 'text-align:center',
      ].join(';')
    }
    // A modal dialog sits in the browser's top layer, above any z-index:
    // put the caption inside it while one is open.
    const host = document.querySelector('dialog[open]') ?? document.body
    if (el.parentElement !== host) host.appendChild(el)
    el.style.opacity = text ? '1' : '0'
    if (text) el.textContent = text
  }, text)
}

let shot = 0
// scene goes to a page, captions it, and holds it long enough to read.
async function scene(path, text, { hold = 3500, then } = {}) {
  await page.goto(base + path, { waitUntil: 'networkidle' })
  await pause(700)
  if (then) await then()
  await caption(text)
  await pause(400)
  await page.screenshot({ path: join(out, `${String(++shot).padStart(2, '0')}.png`) })
  await pause(hold)
}

// api reads the API from inside the page, with the page's session.
const api = (path) =>
  page.evaluate(async (path) => {
    const res = await fetch(path, { credentials: 'same-origin' })
    if (!res.ok) throw new Error(`${path}: ${res.status}`)
    return res.json()
  }, path)

// Sign in through the form, as a person would.
await page.goto(base + '/', { waitUntil: 'networkidle' })
await caption('Your own Control Center, on your own server')
await pause(1500)
await page.getByLabel('Email').fill(email)
await page.getByLabel('Password').fill(password)
const [login] = await Promise.all([
  page.waitForResponse((r) => r.url().endsWith('/api/v1/auth/login')),
  page.getByRole('button', { name: 'Sign in', exact: true }).click(),
])
if (login.status() === 401 && (await login.json().catch(() => ({}))).totp_required !== undefined) {
  throw new Error('This account asks for a second factor: use a demo account without one.')
}
if (!login.ok()) throw new Error(`Signing in failed: ${login.status()}`)
await page.waitForLoadState('networkidle')

// Pick the project to show: --project, or the one with the most services.
const { services } = await api('/api/v1/services')
const { projects } = await api('/api/v1/projects')
const count = (p) => services.filter((s) => s.project === p.name && s.environment === 'production').length
const project = projects.find((p) => p.name === opts.project) ?? [...projects].sort((a, b) => count(b) - count(a))[0]
if (!project) throw new Error('No projects to show: make one first.')
const inProd = services.filter((s) => s.project === project.name && s.environment === 'production')
const app = inProd.find((s) => !s.database && s.domains?.length) ?? inProd.find((s) => !s.database)
const db = inProd.find((s) => s.database)
const other = project.environments.find((e) => e.name !== 'production')
const enc = encodeURIComponent
const proj = (env = 'production', rest = '') => `/projects/${enc(project.name)}/${enc(env)}${rest}`

await scene('/', 'Every project, with its services and their status')
await scene(proj(), 'Each environment is a canvas of services', { hold: 4500 })
if (app) {
  const svc = (tab = '') => proj('production', `/services/${enc(app.name)}${tab ? '/' + tab : ''}`)
  await scene(svc(), 'Every change is a deploy, health-checked, with rollback', { hold: 4500 })
  await scene(svc('logs'), 'Logs, live')
  await scene(svc('metrics'), 'Metrics, with each deploy marked on the charts')
  await scene(svc('variables'), 'Variables refer to other services, and secrets stay secret')
}
if (db) await scene(proj('production', `/services/${enc(db.name)}/database`), 'Databases, with backups that are restored and checked every day')
if (other) await scene(proj(other.name), `${other.name}: a copy of production, with its own services and data`)
await scene(proj('production', '/activity'), 'What changed, and what broke, newest first')
await scene('/servers', 'Your servers, joined in one private network')
await scene('/uptime', 'Every domain checked from outside, and status pages')
await scene('/alerts', 'Alerts to Discord, Slack, email or a webhook')

// The command palette, from the keyboard.
await page.goto(base + proj(), { waitUntil: 'networkidle' })
await pause(600)
await page.keyboard.press(process.platform === 'darwin' ? 'Meta+k' : 'Control+k')
await pause(500)
if (app) await page.keyboard.type(app.name, { delay: 120 })
await caption('Jump anywhere, or redeploy, roll back and diagnose, from the keyboard')
await page.screenshot({ path: join(out, `${String(++shot).padStart(2, '0')}.png`) })
await pause(4000)
await page.keyboard.press('Escape')
await caption('')
await pause(500)

const video = page.video()
await context.close()
await browser.close()

const webm = join(out, 'slipway-demo.webm')
renameSync(await video.path(), webm)
let made = webm
try {
  const mp4 = join(out, 'slipway-demo.mp4')
  execFileSync('ffmpeg', ['-y', '-loglevel', 'error', '-i', webm, '-c:v', 'libx264', '-pix_fmt', 'yuv420p', '-crf', '24', '-movflags', '+faststart', mp4])
  made = mp4
} catch {
  console.log('No ffmpeg: kept the WebM only.')
}
console.log(`Recorded ${made} and ${shot} screenshots in ${out}`)

if (opts.publish) {
  const pub = join(here, '..', 'public', 'demo')
  mkdirSync(pub, { recursive: true })
  const name = made.endsWith('.mp4') ? 'slipway-demo.mp4' : 'slipway-demo.webm'
  copyFileSync(made, join(pub, name))
  console.log(`Published to public/demo/${name}: the landing page shows it.`)
}
