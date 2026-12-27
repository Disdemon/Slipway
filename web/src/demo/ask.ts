import type { AskChanged, AskEvent, AskRequest, Service } from '../api'
import { trafficPages, usage } from './series'
import { alerts, amount, changed, hold, inEnv } from './sim'
import { MiB } from './time'
import { BATCH, PROD, nodes, services, tooMuch } from './world'

// What the search box answers in the demo. No AI is asked: a few questions
// have an answer made from the demo's own numbers, and the rest says so.

type Look = [tool: string, input: Record<string, unknown>]
type Prepared = { looks: Look[]; text: string; changed?: AskChanged[] }
const written = 'This is the demo, so no AI was asked: this answer was written beforehand.'

const wait = (ms: number, signal: AbortSignal) => new Promise<void>((done, fail) => {
  const t = window.setTimeout(done, ms)
  signal.addEventListener('abort', () => { window.clearTimeout(t); fail(new DOMException('stopped', 'AbortError')) }, { once: true })
})

function prepare(req: AskRequest): Prepared {
  const q = req.question.toLowerCase()
  const project = req.project ?? 'storefront', env = req.environment || PROD
  const here = inEnv(project, env)
  const named = here.find((s) => new RegExp(`\\b${s.name}\\b`).test(q)) ?? here.find((s) => s.name === req.service)
  const at = (s: Service) => ({ project, environment: env, service: s.name })
  const worker = services.find((s) => s.project === 'storefront' && s.environment === PROD && s.name === 'worker')

  if (/memory/.test(q) && /\b(give|raise|increase|set|more|add|double)\b/.test(q) && !/^(which|what|why)/.test(q)) {
    const s = named ?? here.find(tooMuch) ?? here.find((s) => !s.database)
    if (s) {
      const before = s.held?.spec.memory_bytes ?? s.spec.memory_bytes ?? 256 * MiB
      const now = usage(s, Date.now()).memory / Math.max(1, s.replicas)
      hold(s, (w) => { w.spec.memory_bytes = before * 2 }, true)
      changed()
      return {
        looks: [['get_service', at(s)], ['get_metrics', at(s)], ['change_settings', { ...at(s), memory_mib: (before * 2) / MiB }]],
        text: `**\`${s.name}\` gets ${amount(before * 2)} instead of ${amount(before)}, once you deploy it.** ${tooMuch(s) ? `It is stopped each time it reaches its limit, and a batch of 5,000 mails needs about 405 MiB.\n\nThe cause is \`${BATCH}\`, though: set back to 50, it needs no more memory.` : `It uses about ${amount(Math.round(now / MiB) * MiB)} now.`}\n\n${written}`,
        changed: [at(s)],
      }
    }
  }
  if (/connect|which apps? use|depend|talk/.test(q)) {
    const s = named ?? here.find((s) => s.database)
    const users = s ? here.filter((o) => o !== s && Object.values(o.spec.env ?? {}).some((v) => v.includes(`{{${s.name}.`))) : []
    if (s) return { looks: [['get_connections', { project, environment: env }], ['get_service', at(s)]], text: `**${users.length ? `${users.map((u) => `\`${u.name}\``).join(' and ')} ${users.length === 1 ? 'uses' : 'use'}` : 'No app uses'} \`${s.name}\`.** The map of ${project} shows how much each sends it.\n\n${written}` }
  }
  if (/server|room/.test(q)) {
    const free = nodes.filter((n) => n.connected && n.capacity).map((n) => ({ name: n.hostname, free: n.capacity!.memory_total - n.capacity!.memory_used, of: n.capacity!.memory_total })).sort((a, b) => b.free - a.free)
    return { looks: [['list_servers', {}]], text: `**\`${free[0].name}\` has the most room**, with ${gib(free[0].free)} of its ${gib(free[0].of)} of memory free.\n\n${free.slice(1).map((n) => `- \`${n.name}\` has ${gib(n.free)} of ${gib(n.of)} free.`).join('\n')}\n\n${written}` }
  }
  if (/most memory/.test(q)) {
    const list = here.map((s) => ({ s, used: usage(s, Date.now()).memory })).sort((a, b) => b.used - a.used).slice(0, 3)
    return { looks: [['list_services', { project }], ...list.map(({ s }): Look => ['get_metrics', at(s)])], text: `**\`${list[0].s.name}\` uses the most memory: ${amount(Math.round(list[0].used / MiB) * MiB)}.**\n\n${list.slice(1).map((x) => `- \`${x.s.name}\` uses ${amount(Math.round(x.used / MiB) * MiB)}.`).join('\n')}\n\n${written}` }
  }
  const failing = worker && tooMuch(worker) && (named === worker || (!named && (project === 'storefront' && env === PROD)))
  if (/why|wrong|attention|healthy|fail|crash|slow|restart|broken|changed/.test(q)) {
    if (/slow|checkout/.test(q) && failing && !named) {
      const w = { project: 'storefront', environment: PROD, service: 'worker' }
      const pages = trafficPages(here.find((s) => s.name === 'api')!, '1h').pages
      const order = pages.find((p) => p.method === 'POST' && p.path === '/v1/orders')!, fast = pages.find((p) => p.path === '/v1/cart')!
      return {
        looks: [['list_services', { project }], ['get_traffic', { ...w, service: 'web' }], ['get_traffic', { ...w, service: 'api' }], ['get_connections', { project, environment: env }], ['get_database_health', { ...w, service: 'shop-db' }], ['get_logs', w]],
        text: `**Placing an order is the slow step, and its mail never arrives.** The \`worker\` that sends the order mails keeps running out of memory.\n\n- \`POST /v1/orders\` on \`api\` takes about ${Math.round(order.p50_ms)} ms, and one in twenty over ${Math.round(order.p95_ms)} ms. The cart takes ${Math.round(fast.p50_ms)} ms.\n${order.server_errors ? `- ${order.server_errors} of ${order.requests} orders failed in the last hour.\n` : ''}- The \`worker\` stops after about 2,300 of the 5,000 mails it now makes at once.\n\nThese are two separate problems. The logs do not say why the order request itself is slow.\n\n**What to do:** for the mails, set \`${BATCH}\` back to 50. Ask me to, and the change waits for your yes.\n\n${written}`,
      }
    }
    if (failing) {
      const w = { project: 'storefront', environment: PROD, service: 'worker' }
      return {
        looks: [['list_alerts', {}], ['get_service', w], ['list_deploys', w], ['get_logs', w], ['get_metrics', w]],
        text: `**The \`worker\` keeps running out of memory, because it now makes 5,000 mails at once.**\n\n- The last deploy changed \`${BATCH}\` from 50 to 5000. Nothing else changed.\n- Its output stops after about 2,300 mails, at 249 MiB of its ${amount(worker.spec.memory_bytes)} limit.\n- Until then it ran for days with about 118 MiB.\n\n**What to do:** set \`${BATCH}\` back to 50. Ask me to, and the change waits for your yes.\n\n${written}`,
      }
    }
    const about = named ? `\`${named.name}\`` : req.project ? `${project}` : 'your apps'
    const firing = alerts.filter((a) => a.firing && (!named || a.service === named.name) && (!req.project || a.project === project))
    return {
      looks: named ? [['get_service', at(named)], ['list_deploys', at(named)], ['get_metrics', at(named)], ['get_logs', at(named)]] : [['list_alerts', {}], ['list_services', { project }], ['get_timeline', {}]],
      text: `${firing.length ? `**${firing.length} ${firing.length === 1 ? 'alert is' : 'alerts are'} open for ${about}.** ${firing.map((a) => a.message).join(' ')}` : `**Nothing looks wrong with ${about}.**${named ? ` Deploy #${named.deploy.number} is running, and its last output has no errors.` : ''}`}\n\n${written}`,
    }
  }
  const back = named === worker && worker && /back|50\b/.test(q)
  if (worker && (back || (/batch|do it|go ahead|yes|fix/.test(q) && tooMuch(worker)))) {
    const w = { project: 'storefront', environment: PROD, service: 'worker' }
    hold(worker, (x) => { x.spec.env = { ...x.spec.env, [BATCH]: '50' }; x.touched.push(BATCH) }, true)
    changed()
    return { looks: [['get_service', w], ['set_env_var', { ...w, key: BATCH, value: '50' }]], text: `**\`${BATCH}\` goes back to 50, once you deploy it.** The worker then stays at about 118 MiB, as before.\n\n${written}`, changed: [w] }
  }
  return { looks: [['list_services', { project }]], text: `The demo has prepared answers for a few questions only, such as:\n\n- Why does the worker keep failing?\n- Give the worker more memory\n- Which server has the most room?\n\nOn your own server, Claude answers in your own words. It looks at the same logs, metrics and deployments that you see, with secrets taken out, and every change it makes waits for your yes.` }
}

const gib = (b: number) => `${(b / 2 ** 30).toFixed(1)} GiB`

export async function answer(req: AskRequest, heard: (e: AskEvent) => void, signal: AbortSignal) {
  await wait(500, signal)
  const p = prepare(req)
  for (const [tool, input] of p.looks) {
    heard({ kind: 'step', tool, input })
    await wait(650, signal)
  }
  for (const piece of p.text.match(/\S+\s*/g) ?? []) {
    heard({ kind: 'text', text: piece })
    await wait(16, signal)
  }
  heard({ kind: 'answer', text: p.text, changed: p.changed })
}
