import { scanSettings, stops } from './scans'
import { APIError, type Alert, type Build, type Deploy, type Diagnosis, type HeldChange, type Plan, type Service, type Spec, type TimelineEvent } from '../api'
import { DAY, HOUR, MIN, MiB, ago, clone, hex, iso, now } from './time'
import { BATCH, BROKE_AT, INES, JONAS, PROD, YOU, actors, builds, copies, crash, deployOf, deploys, imageOf, key, projects, services, spells, summaryOf, tooMuch } from './world'

// What happens in the demo's world: builds and deploys go through their
// stages by the clock, and what somebody changes has the effect it would have.

const listeners = new Set<() => void>()
export const onChange = (f: () => void) => { listeners.add(f); return () => listeners.delete(f) }
export const changed = () => listeners.forEach((f) => f())
const later = (ms: number, f: () => void) => window.setTimeout(() => { f(); changed() }, ms)

export function find(project: string, env: string, name: string): Service {
  const s = services.find((s) => s.project === project && s.environment === (env || PROD) && s.name === name)
  if (!s) throw new APIError(`there is no service ${name} here`, 404)
  return s
}
export const inEnv = (project: string, env: string) => services.filter((s) => s.project === project && s.environment === (env || PROD))
export const projectOf = (name: string) => {
  const p = projects.find((p) => p.name === name)
  if (!p) throw new APIError(`there is no project ${name}`, 404)
  return p
}
export const environmentOf = (project: string, env: string) => projectOf(project).environments.find((e) => e.name === (env || PROD))

/* Deploys and builds */

type Start = { spec?: Spec; changes?: string[]; message?: string; rollback_of?: number; automatic?: boolean; actor?: string; done?: (d: Deploy) => void }

export function startDeploy(s: Service, o: Start = {}): Deploy {
  const list = deploys.get(key(s)) ?? []
  const before = list.find((d) => d.status === 'succeeded')
  if (list[0]?.status === 'pending') Object.assign(list[0], { status: 'superseded', finished_at: now() })
  const d: Deploy = { number: (list[0]?.number ?? 0) + 1, status: 'pending', spec: o.spec ?? s.spec, created_at: now(), changes: o.changes ?? [], message: o.message, rollback_of: o.rollback_of, automatic: o.automatic }
  // Only a new image is held for its scan.
  const held = scanSettings.enabled && !!scanSettings.stop_at && !s.database && !d.spec.site && !list.some((x) => x.status === 'succeeded' && x.spec.image === d.spec.image)
  if (held) d.scan = 'waiting'
  list.unshift(d)
  deploys.set(key(s), list)
  actors.set(`${key(s)}#${d.number}`, o.actor ?? YOU)
  Object.assign(s, { spec: d.spec, deploy: deployOf(d), updated_at: d.created_at })
  if (held) {
    later(2400, () => {
      if (d.status !== 'pending') return
      const bad = stops(s)
      d.scan = bad.length ? 'stopped' : 'passed'
      if (bad.length) {
        const worst = bad.some((h) => h.severity === 'critical') ? 'critical' : 'high'
        Object.assign(d, { status: 'failed', finished_at: now(), message: `stopped by the image scan: ${bad.length} ${worst} hole${bad.length === 1 ? ' that has' : 's that have'} a fix (${bad.map((h) => h.id).join(', ')})` })
        s.deploy = deployOf(d)
        if (before) startDeploy(s, { spec: before.spec, rollback_of: before.number, automatic: true, message: `deploy #${d.number} was stopped by the image scan` })
        return
      }
      s.deploy = deployOf(d)
      go()
    })
  } else go()
  return d

  function go() { later(4200 + 700 * s.replicas, () => {
    if (d.status !== 'pending') return
    Object.assign(d, { status: 'succeeded', finished_at: now() })
    s.deploy = deployOf(d)
    s.status = { state: 'running', current: true, container_id: hex(12, s.id, d.number) }
    if (d.spec.once) s.status.state = 'stopped'
    if (d.spec.site) delete s.status.container_id
    s.replica_status = s.replicas > 1 ? copies(s, s.replicas) : undefined
    settle(s)
    o.done?.(d)
  }) }
}

// settle is what a new version of the worker comes to: too large a batch
// fills its memory again, and any other ends the trouble.
function settle(s: Service) {
  if (s.name !== 'worker' || s.environment !== PROD || s.project !== 'storefront') return
  const open = spells.find((x) => !x.to)
  if (!tooMuch(s)) {
    if (open) open.to = Date.now()
    for (const a of alerts.filter((a) => a.firing && a.service === 'worker')) Object.assign(a, { firing: false, resolved_at: now() })
    return
  }
  if (!open) spells.push({ from: Date.now() })
  later(9000, () => {
    if (!tooMuch(s) || s.deploy.status === 'pending') return
    s.status = { ...s.status!, state: 'starting', trouble: crash(s) }
    if (!alerts.some((a) => a.firing && a.service === 'worker')) alerts.unshift(workerAlert(alerts[0].id + 1, Date.now()))
  })
}

const steps: [log: string, doing?: string, step?: number][] = [
  ['Railpack found Node 24 with npm'],
  ['#1 [internal] load build definition\n#1 DONE 0.1s', 'Reading the repository', 1],
  ['#2 [install] WORKDIR /app\n#2 CACHED', 'Installing Node', 2],
  ['#3 [install] COPY package.json package-lock.json ./\n#3 DONE 0.2s', 'Copying package.json', 3],
  ['#4 [install] RUN npm ci\n#4 3.1 added 412 packages in 3s', 'npm ci', 4],
  ['#4 DONE 9.4s\n#5 [build] COPY . .\n#5 DONE 0.3s', 'Copying the code', 5],
  ['#6 [build] RUN npm run build\n#6 1.2 > build\n#6 6.8 312 modules made ready', 'npm run build', 6],
  ['#6 DONE 12.9s\n#7 exporting to image', 'Making the image', 7],
  ['#7 exporting layers done\n#7 pushing to fra-1.internal:5000\n#7 DONE 2.6s', 'Pushing the image', 8],
]
const firstLines = (b: Build) => `Cloning ${b.source.repository}, branch ${b.source.branch}\n${b.commit?.slice(0, 12)} ${b.title}\n`

// logOf is a build's whole log. Those from before the demo was opened never ran.
export function logOf(b: Build): Build {
  const log = b.log ?? `${firstLines(b)}${steps.map((x) => x[0]).join('\n')}\nBuilt ${b.image} in ${Math.round((Date.parse(b.finished_at!) - Date.parse(b.started_at!)) / 1000)} s.\n`
  return { ...b, log, log_size: log.length }
}

const ahead: Record<string, string[]> = {
  web: ['Suggest things that go together', 'Show the shop in German', 'Keep the cart for thirty days'],
  api: ['Answer searches from the cache', 'Take gift cards at the checkout'],
  worker: ['Send a mail when a parcel is on its way'],
}
export function startBuild(s: Service, o: { title?: string; trigger?: string; changes?: string[]; actor?: string } = {}): Build {
  const list = builds.get(key(s)) ?? []
  if (list[0]?.status === 'running') Object.assign(list[0], { status: 'canceled', finished_at: now() })
  const n = (list[0]?.number ?? 0) + 1
  // The head of main has moved on since the last deploy, as it mostly has.
  const next = !o.title && s.environment === PROD ? ahead[s.name]?.shift() : undefined
  const commit = o.trigger === 'push' || next || !list[0] ? hex(40, s.id, n, Date.now()) : list[0].commit!
  const b: Build = {
    number: n, status: 'running', commit, title: o.title ?? next ?? list[0]?.title ?? 'First commit', trigger: o.trigger ?? 'manual', source: { ...s.git!, branch: s.git?.branch || 'main' }, image: imageOf(s, commit),
    log_size: 0, created_at: now(), started_at: now(), progress: { started_at: now(), doing: 'Fetching the code' }, site: list[0]?.site,
  }
  b.log = firstLines(b)
  list.unshift(b)
  builds.set(key(s), list)
  s.build = summaryOf(b)
  steps.forEach(([log, doing, step], i) => later(900 * (i + 1), () => {
    if (b.status !== 'running') return
    b.log += log + '\n'
    if (doing) b.progress = { started_at: b.started_at!, doing, step, steps: 8 }
    if (i === steps.length - 1) {
      Object.assign(b, { status: 'succeeded', finished_at: now(), progress: undefined })
      b.log += `Built ${b.image} in 8 s.\n`
      const before = s.spec.image
      const d = startDeploy(s, { spec: { ...s.spec, image: b.image }, actor: o.actor, changes: [...(before ? [`image ${before.split(':').pop()} → ${commit.slice(0, 12)}`] : ['created']), ...(o.changes ?? [])] })
      b.deploy = d.number
    }
    s.build = summaryOf(b)
  }))
  return b
}

export function cancelBuild(s: Service, number: number): Build {
  const b = builds.get(key(s))?.find((b) => b.number === number)
  if (!b || b.status !== 'running') throw new APIError(`build #${number} of ${s.name} is over already, so there is nothing to cancel`, 409)
  Object.assign(b, { status: 'canceled', message: `canceled by ${YOU}`, finished_at: now(), progress: undefined })
  s.build = summaryOf(b)
  return b
}

/* Changes that wait for review (ADR-065) */

type Want = { spec: Spec; secret_keys: string[]; build_vars: NonNullable<Service['build_vars']>; touched: string[]; stamps: Record<string, string> }
const wants = new Map<string, Want>()
export const amount = (b?: number) => (!b ? '' : b % 2 ** 30 === 0 ? `${b / 2 ** 30} GiB` : `${Math.round(b / MiB)} MiB`)
const cores = (m?: number) => (m ? `${m / 1000} cores` : '')

type Side = { spec: Spec; secret_keys?: string[]; build_vars?: Record<string, string> }
export function differences(was: Side, is: Side, touched: string[] = [], code = false): HeldChange[] {
  const out: HeldChange[] = []
  const act = (a: boolean, b: boolean) => (a && b ? 'change' as const : b ? 'add' as const : 'remove' as const)
  const fileKeys = new Set([...(was.spec.files ?? []), ...(is.spec.files ?? [])].map((f) => f.variable))
  const names = new Set([...Object.keys(was.spec.env ?? {}), ...Object.keys(is.spec.env ?? {}), ...(was.secret_keys ?? []), ...(is.secret_keys ?? [])])
  for (const k of [...names].sort()) {
    if (fileKeys.has(k)) continue
    const a = was.spec.env?.[k], b = is.spec.env?.[k]
    const sa = !!was.secret_keys?.includes(k), sb = !!is.secret_keys?.includes(k)
    const scope = was.build_vars?.[k] !== is.build_vars?.[k]
    if (a === b && sa === sb && !scope && !(sb && touched.includes(k))) continue
    out.push({ id: `variable:${k}`, kind: 'variable', name: k, action: act(a !== undefined || sa, b !== undefined || sb), from: a, to: b, secret: sa || sb, note: scope ? (is.build_vars?.[k] ? 'Builds get it too' : 'Builds no longer get it') : undefined })
  }
  const of = (s: Spec) => ({
    image: ['Image', code ? '' : s.image], command: ['Start command', s.command?.join(' ')], pre_deploy: ['Pre-deploy command', s.pre_deploy?.command], health: ['Health check', s.health?.path ? `${s.health.path}${s.health.port ? ` on port ${s.health.port}` : ''}` : ''],
    memory_bytes: ['Memory limit', amount(s.memory_bytes)], cpu_millis: ['CPU limit', cores(s.cpu_millis)], memory_reserved_bytes: ['Reserved memory', amount(s.memory_reserved_bytes)], cpu_reserved_millis: ['Reserved CPU', cores(s.cpu_reserved_millis)],
    volumes: ['Folders kept', s.volumes?.map((v) => v.path).join(', ')], ports: ['Server ports', s.ports?.map((p) => `${p.host_port}:${p.container_port}`).join(', ')], user: ['User it runs as', s.user], wait_for: ['Waits for', s.wait_for?.join(', ')],
    once: ['Runs once', s.once ? 'yes' : ''], stop_first: ['Stops the old version first', s.stop_first ? 'yes' : ''],
    trace: ['Follows requests', s.trace ? `${(s.trace.every ?? 1) > 1 ? `one request in ${s.trace.every}` : 'every request'} is followed` : ''],
    site: ['Website without a container', s.site ? `files from ${s.site.folder || s.site.found?.folder}, unknown addresses show ${s.site.fallback === 'not_found' ? '404.html' : 'index.html'}` : ''],
  }) as Record<string, [string, string | undefined]>
  const a = of(was.spec), b = of(is.spec)
  for (const id of Object.keys(a)) if ((a[id][1] ?? '') !== (b[id][1] ?? '')) out.push({ id: `setting:${id}`, kind: 'setting', name: a[id][0], action: act(!!a[id][1], !!b[id][1]), from: a[id][1] || undefined, to: b[id][1] || undefined })
  for (const path of new Set([...(was.spec.files ?? []), ...(is.spec.files ?? [])].map((f) => f.path))) {
    const text = (s: Side) => { const f = s.spec.files?.find((f) => f.path === path); return f && (s.spec.env?.[f.variable] ?? `secret${touched.includes(f.variable)}`) }
    if (text(was) !== text(is)) out.push({ id: `file:${path}`, kind: 'file', name: path, action: act(text(was) !== undefined, text(is) !== undefined) })
  }
  return out
}

function keep(s: Service, w: Want) {
  const list = differences(s, w, w.touched, !!s.git).map((c) => ({ ...c, by: YOU, at: (w.stamps[c.id] ??= now()) }))
  if (list.length === 0) { wants.delete(key(s)); s.held = undefined; return }
  wants.set(key(s), w)
  s.held = { changes: list, spec: w.spec, secret_keys: w.secret_keys, build_vars: w.build_vars }
}

// hold makes a change to a service: it waits, or is deployed at once where
// nobody asked for a review.
export function hold(s: Service, f: (w: Want) => void, always = false): Service {
  const w = wants.get(key(s)) ?? { spec: clone(s.spec), secret_keys: [...(s.secret_keys ?? [])], build_vars: { ...s.build_vars }, touched: [], stamps: {} }
  f(w)
  keep(s, w)
  if (s.held && !always && !environmentOf(s.project, s.environment)?.review_changes) release(s)
  return s
}

// said tells a deploy's changes in the words the history has.
function said(list: HeldChange[]): string[] {
  const out: string[] = []
  for (const [secret, what] of [[false, 'variable'], [true, 'secret']] as const) for (const [verb, has] of [['set', (c: HeldChange) => c.action !== 'remove'], ['removed', (c: HeldChange) => c.action === 'remove']] as const) {
    const names = list.filter((c) => c.kind === 'variable' && !!c.secret === secret && has(c)).map((c) => c.name)
    if (names.length) out.push(`${verb} ${what}${names.length > 1 ? 's' : ''} ${names.join(', ')}`)
  }
  for (const c of list) {
    if (c.kind === 'file') out.push(`${{ add: 'added', change: 'changed', remove: 'removed' }[c.action]} file ${c.name}`)
    if (c.id === 'setting:trace') out.push(c.to || 'requests are no longer followed')
    else if (c.id === 'setting:site') out.push(c.to ? (c.from ? `website: ${c.to}` : 'served without a container') : 'runs in a container again')
    else if (c.kind === 'setting') out.push(`${c.name.toLowerCase()} ${c.from ?? 'none'} → ${c.to ?? 'none'}`)
  }
  return out
}

export function release(s: Service, message?: string) {
  if (!s.held) return
  const { changes, spec, secret_keys } = s.held
  const build = changes.some((c) => c.note)
  Object.assign(s, { secret_keys, build_vars: s.held.build_vars, held: undefined })
  wants.delete(key(s))
  if (build && s.git) { s.spec = { ...spec, image: s.spec.image }; startBuild(s, { changes: said(changes) }) }
  else startDeploy(s, { spec: { ...spec, image: s.git ? s.spec.image : spec.image }, changes: said(changes), message })
}

// drop puts one change of a service back, or all of them.
export function drop(s: Service, id?: string) {
  const w = wants.get(key(s))
  if (!w) return
  if (!id) { wants.delete(key(s)); s.held = undefined; return }
  const [kind, name] = [id.slice(0, id.indexOf(':')), id.slice(id.indexOf(':') + 1)]
  const set = <T extends object>(to: T, from: T, k: keyof T) => { if (from[k] === undefined) delete to[k]; else to[k] = from[k] }
  if (kind === 'setting') set(w.spec, s.spec, name as keyof Spec)
  if (kind === 'file') w.spec.files = [...(w.spec.files ?? []).filter((f) => f.path !== name), ...(s.spec.files ?? []).filter((f) => f.path === name)]
  if (kind === 'variable') {
    set((w.spec.env ??= {}), s.spec.env ?? {}, name)
    set(w.build_vars, s.build_vars ?? {}, name)
    w.touched = w.touched.filter((k) => k !== name)
    w.secret_keys = [...w.secret_keys.filter((k) => k !== name), ...(s.secret_keys?.includes(name) ? [name] : [])].sort()
  }
  keep(s, w)
}

/* Alerts, and what the AI made of them */

const workerAlert = (id: number, at: number): Alert => ({
  id, rule: 'restart_loop', subject: 'Restart loop: storefront/worker', project: 'storefront', environment: PROD, service: 'worker', node_id: 'fra-2',
  message: 'storefront/worker restarted 3 times in the last 10 minutes.', firing: true, started_at: iso(at),
})

export const alerts: Alert[] = [
  workerAlert(31, BROKE_AT + 6 * MIN),
  { id: 30, rule: 'cpu_high', subject: 'CPU high: storefront/web', project: 'storefront', environment: PROD, service: 'web', message: 'storefront/web uses 93% of its CPU limit.', firing: false, started_at: ago(4 * DAY + 5 * HOUR), resolved_at: ago(4 * DAY + 5 * HOUR - 11 * MIN) },
  { id: 29, rule: 'deploy_failed', subject: 'Deploy failed: storefront/api', project: 'storefront', environment: PROD, service: 'api', message: 'Deploy #37 of storefront/api failed: GET /healthz answered 500 for 60 seconds. DokForge rolled back to deploy #36.', firing: false, started_at: deploys.get('storefront/production/api')!.find((d) => d.number === 37)!.finished_at!, resolved_at: iso(Date.parse(deploys.get('storefront/production/api')!.find((d) => d.number === 37)!.finished_at!) + 3 * HOUR) },
  { id: 28, rule: 'uptime_down', subject: 'Site down: blog.example.com', project: 'blog', environment: PROD, service: 'ghost', message: 'https://blog.example.com/ is down: 502 from 3 of 3 places.', firing: false, started_at: ago(19 * DAY), resolved_at: ago(19 * DAY - 7 * MIN) },
]

const answer = `**The worker runs out of memory because it now makes 5,000 mails at once.**

- Deploy #19, by ${JONAS}, changed \`${BATCH}\` from 50 to 5000. Nothing else changed.
- The worker keeps a whole batch in memory. Its output stops after 2,300 mails, at 249 MiB of its 256 MiB limit.
- Before that deploy it ran for days with about 118 MiB.

**What to do:** set \`${BATCH}\` back to 50. Batches of 500 would fit too, with about 145 MiB, but 5,000 need a limit of 512 MiB. For good, change \`src/mails.js\`: it makes a whole batch before it sends the first mail.`

const quietAnswer = (s: Service) => `**Nothing looks wrong with \`${s.name}\`.** Deploy #${s.deploy.number} is healthy, it has not restarted, and its last output has no errors.

This is the demo, so no AI was asked: this answer was written beforehand. On your own server, Claude reads the deploys, the build log and the output, with secrets taken out.`

export const diagnoses = new Map<string, Diagnosis[]>([['storefront/production/worker', [{
  number: 1, subject: 'service', status: 'succeeded', alert_id: 31, result: answer, model: 'Written for the demo', created_at: iso(BROKE_AT + 6 * MIN + 4000), finished_at: iso(BROKE_AT + 6 * MIN + 19_000),
  prompt: 'Why does storefront/worker keep restarting?\n\n## Deploys\n#19 succeeded, set variable MAIL_BATCH_SIZE\n#18 succeeded, image 5f0c… → 91ab…\n\n## Trouble\nIt keeps running out of memory. Its limit is 256 MiB.\n\n## The end of its output\nlevel=info msg="loading batch" size=5000\nlevel=info msg="making mails" done=1700 memory=214MiB\nlevel=warn msg="memory is running low" done=2300 memory=249MiB\nKilled\n\n## Variables\nMAIL_BATCH_SIZE=5000\nMAIL_FROM=Acme Shop <orders@example.com>\nSMTP_PASSWORD=[secret]',
}]]])

const mend = (id: number, diagnosis: number, at: number, alert?: number): Plan => ({
  id, project: 'storefront', environment: PROD, service: 'worker', diagnosis_number: diagnosis, alert_id: alert, code_fix: true, summary: `Put the batch size back to what worked, so that the worker stays within its memory.`, status: 'proposed', created_at: iso(at), requested_by: alert ? undefined : YOU,
  steps: [{ tool: 'set_env_var', service: 'worker', key: BATCH, value: '50', description: `Set ${BATCH}=50 on worker`, why: 'The worker ran for days with 50. Deploy #19 raised it to 5000.', decision: 'approve', reason: 'Production needs approval, by DokForge’s default policy.' }],
})
export const plans: Plan[] = [
  mend(7, 1, BROKE_AT + 6 * MIN + 21_000, 31),
  {
    id: 6, project: 'storefront', environment: 'staging', service: 'api', diagnosis_number: 2, summary: 'The new version of api could not reach its database, as the variable for it was misspelled. Going back to the version before it.', status: 'succeeded', auto: true, decided_by: 'DokForge’s default policy', created_at: ago(6 * DAY), decided_at: ago(6 * DAY), finished_at: ago(6 * DAY - 30_000),
    steps: [{ tool: 'rollback_service', service: 'api', deploy: 58, description: 'Roll api back to deploy #58', why: 'It was the last one that answered.', decision: 'auto', reason: 'Staging may act without approval, by DokForge’s default policy.', status: 'done', deploy_number: 60 }],
    verification: 'api: running, deploy #60 succeeded',
  },
]

export function diagnose(s: Service, subject: Diagnosis['subject'] = 'service', number?: number): Diagnosis {
  const list = diagnoses.get(key(s)) ?? []
  const d: Diagnosis = { number: (list[0]?.number ?? 0) + 1, subject, subject_number: number, status: 'running', requested_by: YOU, model: 'Written for the demo', created_at: now() }
  diagnoses.set(key(s), [d, ...list])
  later(3500, () => {
    const ill = tooMuch(s)
    Object.assign(d, { status: 'succeeded', finished_at: now(), result: ill ? answer : quietAnswer(s), prompt: '' })
    if (!ill) return
    for (const p of plans) if (p.status === 'proposed' && p.service === s.name && !p.code) p.status = 'expired'
    plans.unshift(mend(plans[0].id + 1, d.number, Date.now()))
  })
  return d
}

// The fix of the worker's code, written for the demo.
const mails = `--- a/src/mails.js
+++ b/src/mails.js
@@ -2,18 +2,22 @@
 import { ordersToMail } from './orders.js'
 import { render } from './render.js'
 import { send } from './smtp.js'
 
-// sendBatch makes the mails of a batch, then sends them.
+// How many mails are in memory at a time, however large a batch is.
+const AT_ONCE = 50
+
+// sendBatch makes and sends the mails of a batch, a few at a time.
 export async function sendBatch(size) {
   const orders = await ordersToMail(size)
   log.info('making mails', { size: orders.length })
 
-  const mails = []
-  for (const order of orders) {
-    mails.push(await render(order))
+  let sent = 0
+  for (let i = 0; i < orders.length; i += AT_ONCE) {
+    const mails = await Promise.all(orders.slice(i, i + AT_ONCE).map((order) => render(order)))
+    await Promise.all(mails.map((mail) => send(mail)))
+    sent += mails.length
   }
-  await Promise.all(mails.map((mail) => send(mail)))
 
-  log.info('batch sent', { sent: mails.length })
-  return mails.length
+  log.info('batch sent', { sent })
+  return sent
 }
`
const mailsTest = `--- /dev/null
+++ b/test/mails.test.js
@@ -0,0 +1,11 @@
+import { test } from 'node:test'
+import assert from 'node:assert'
+import { sendBatch } from '../src/mails.js'
+import { inMemory, makeOrders } from './fakes.js'
+
+test('a large batch never holds more than 50 mails', async () => {
+  makeOrders(5000)
+
+  assert.equal(await sendBatch(5000), 5000)
+  assert.ok(inMemory.most <= 50)
+})
`

export function writeFix(s: Service, diagnosis: number): Plan {
  if (!tooMuch(s) && !plans.some((p) => p.service === s.name && p.diagnosis_number === diagnosis && p.code_fix)) throw new APIError('The demo has a code fix only for the worker of the shop.', 400)
  const p: Plan = { id: Math.max(...plans.map((x) => x.id)) + 1, project: s.project, environment: s.environment, service: s.name, diagnosis_number: diagnosis, code: true, status: 'writing', doing: 'Fetching the code', summary: '', steps: [], requested_by: YOU, created_at: now() }
  plans.unshift(p)
  const steps = ['Reading the diagnosis', `Searching for “${BATCH}”`, 'Reading src/mails.js', 'Reading test/fakes.js', 'Changing src/mails.js', 'Writing test/mails.test.js']
  steps.forEach((doing, i) => later(900 + i * 900, () => { if (p.status === 'writing') p.doing = doing }))
  later(900 + steps.length * 900, () => {
    if (p.status !== 'writing') return
    Object.assign(p, {
      status: 'proposed', doing: undefined, summary: 'The worker makes and sends 50 mails at a time, so that it never holds a whole batch of them.',
      steps: [{
        tool: 'open_pull_request', service: s.name, description: 'Open a pull request: Keep at most 50 mails in memory', decision: 'approve', reason: 'Code always waits for someone to read it.',
        change: {
          repository: 'https://github.com/acme/shop-worker', branch: 'main', commit: '91ab3c7d', title: 'Keep at most 50 mails in memory',
          body: `The worker ran out of memory after \`${BATCH}\` went from 50 to 5000: \`sendBatch\` made every mail of a batch before it sent the first one.\n\nIt now makes and sends 50 at a time, and keeps no mail it has sent. All orders of a batch are still loaded at once.\n\n**Please check:** if a mail cannot be made, the groups of 50 before it are sent already. Until now, none were.`,
          read: ['src/mails.js', 'src/orders.js', 'test/fakes.js'],
          files: [{ path: 'src/mails.js', added: 11, removed: 7, diff: mails }, { path: 'test/mails.test.js', created: true, added: 11, removed: 0, diff: mailsTest }],
        },
      }],
    } satisfies Partial<Plan>)
  })
  return p
}

export function decide(id: number, verb: 'approve' | 'deny' | 'undo'): Plan {
  const p = plans.find((p) => p.id === id)
  if (!p) throw new APIError('there is no such plan', 404)
  if (verb === 'deny') return Object.assign(p, { status: 'denied', decided_by: YOU, decided_at: now() })
  if (p.code) {
    const [step] = p.steps
    if (verb === 'undo') { step.status = 'undone'; return Object.assign(p, { status: 'undone', undone_by: YOU, finished_at: now(), verification: undefined }) }
    Object.assign(step, { status: 'done', undo: { tool: 'close_pull_request', service: p.service } })
    return Object.assign(p, { status: 'succeeded', decided_by: YOU, decided_at: now(), finished_at: now(), verification: 'This is the demo, so no pull request was opened. On a real server it would be open now, with a link to it here.' })
  }
  const s = find(p.project, p.environment, p.service)
  const [step] = p.steps
  const value = verb === 'undo' ? step.undo?.value : step.value
  if (!step.key || value === undefined) throw new APIError('The demo cannot undo this one.', 400)
  const before = s.spec.env?.[step.key]
  Object.assign(p, verb === 'undo' ? { status: 'undoing' } : { status: 'running', decided_by: YOU, decided_at: now() })
  const d = startDeploy(s, {
    spec: { ...s.spec, env: { ...s.spec.env, [step.key]: value } }, changes: [`set variable ${step.key}`], message: `AI plan #${p.id}`,
    done: () => {
      if (verb === 'undo') { step.status = 'undone'; Object.assign(p, { status: 'undone', undone_by: YOU, finished_at: now() }); return }
      Object.assign(step, { status: 'done', undo: { tool: 'set_env_var', service: s.name, key: step.key, value: before } })
      Object.assign(p, { status: 'succeeded', finished_at: now(), verification: `${s.name}: running, deploy #${d.number} succeeded` })
    },
  })
  if (verb === 'approve') step.deploy_number = d.number
  return p
}

/* The timeline (ADR-043) */

export const events: TimelineEvent[] = [
  { at: ago(3 * DAY + 2 * HOUR), kind: 'change', project: 'storefront', environment: PROD, service: 'web', title: 'Settings changed', changes: ['scales by itself, 2 to 6 copies'], status: 'ok', actor: INES },
  { at: ago(8 * DAY), kind: 'restore', project: 'storefront', environment: 'staging', service: 'shop-db', title: 'Restored backup #4', status: 'ok', actor: JONAS },
  { at: ago(11 * DAY), kind: 'action', project: 'storefront', environment: PROD, service: 'api', title: 'Opened a shell', status: 'ok', actor: INES },
  { at: ago(12 * DAY), kind: 'change', project: 'storefront', environment: PROD, service: 'uploads', title: 'Settings changed', changes: ['added domain files.example.com'], status: 'ok', actor: YOU },
]
export const happened = (e: Omit<TimelineEvent, 'at' | 'status' | 'actor'>) => events.unshift({ at: now(), status: 'ok', actor: YOU, ...e })

export function timeline(want: (s: { project: string; environment: string; service?: string; node?: string }) => boolean): TimelineEvent[] {
  const out: TimelineEvent[] = events.filter((e) => want(e))
  for (const s of services) {
    if (!want({ project: s.project, environment: s.environment, service: s.name, node: s.node_id })) continue
    for (const d of deploys.get(key(s)) ?? []) {
      const first = d.changes?.length === 1 && d.changes[0] === 'created'
      const again = d.message === 'redeploy'
      const built = (builds.get(key(s)) ?? []).find((b) => b.deploy === d.number)
      out.push({
        commit: built?.commit, commit_title: built?.title,
        at: d.created_at, kind: d.rollback_of ? 'rollback' : 'deploy', project: s.project, environment: s.environment, service: s.name, node_id: s.node_id, number: d.number, until: d.finished_at,
        title: d.rollback_of ? `Rolled back to #${d.rollback_of}${d.automatic ? ' automatically' : ''}` : first ? 'Created' : again ? 'Redeployed' : `Deploy #${d.number}`,
        changes: first ? undefined : d.changes, status: d.status === 'succeeded' ? 'ok' : d.status, message: again ? undefined : d.message, actor: d.automatic ? 'dokd' : actors.get(`${key(s)}#${d.number}`),
      })
    }
  }
  for (const a of alerts) if (a.project && want({ project: a.project, environment: a.environment ?? '', service: a.service, node: a.node_id })) {
    out.push({ at: a.started_at, kind: 'alert', project: a.project, environment: a.environment ?? '', service: a.service, node_id: a.node_id, title: a.subject, message: a.message, changes: [a.rule], status: a.firing ? 'firing' : 'resolved', until: a.resolved_at, number: a.id })
  }
  for (const p of plans) if (['succeeded', 'undone'].includes(p.status) && want(p)) {
    out.push({ at: p.finished_at!, kind: 'ai', project: p.project, environment: p.environment, service: p.service, title: `AI plan #${p.id} ${p.status === 'undone' ? 'was undone' : 'ran'}`, message: p.summary, changes: p.steps.map((x) => x.tool), status: 'ok', number: p.id, actor: p.auto ? `policy ${p.decided_by}` : p.decided_by })
  }
  return out.sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
}
