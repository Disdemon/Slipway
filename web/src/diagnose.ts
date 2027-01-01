import type { Build, Deploy, Node, Service } from './api'
import { exact } from './clock'
import { ago, type Tone } from './ui'

// Health is a service's state in one line, and why, for the spec's test:
// see why a service is unhealthy without leaving its page.
// short, when set, is label cut down for small places such as canvas cards.
export type Health = { tone: Tone; label: string; short?: string; detail?: string }

export function diagnose(s: Service, node?: Node, deploys?: Deploy[], builds?: Build[]): Health {
  const b = s.build
  const building = b.status === 'queued' || b.status === 'running'
  if (!s.node_id) {
    return {
      tone: 'warn',
      label: 'Waiting for a server',
      short: 'No server',
      detail: s.git
        ? 'A service built from git runs only on builders. Mark a server as one with: dok nodes builder <server>'
        : 'No server can run it now. A service with volumes whose server was removed waits until it is pinned to another one.',
    }
  }
  if (node && !node.connected) {
    return {
      tone: 'warn',
      label: `${node.hostname} is disconnected`,
      short: 'Server offline',
      detail: `DokForge has not heard from ${node.id} since ${node.last_seen ? exact(node.last_seen) : 'it joined'}. The service may still be running there.`,
    }
  }
  const move = s.moves?.find((m) => !m.finished_at)
  if (move && move.status !== 'preparing') {
    return { tone: 'busy', label: 'Moving to another server', short: 'Moving', detail: move.status === 'starting' ? 'It is starting there.' : move.status === 'returning' ? 'It did not start there, and goes back.' : 'It is offline while its files are copied.' }
  }
  const commit = b.commit?.slice(0, 12)
  if (s.git && !s.spec.image) {
    if (b.status === 'waiting') return { tone: 'busy', label: 'Waiting for CI', detail: b.message || `${commit} is built once its checks pass.` }
    if (b.status === 'ci_failed') return { tone: 'warn', label: 'CI failed', detail: b.message }
    if (building) return { tone: 'busy', label: `Building #${b.number}`, detail: `The first build, of ${b.commit?.slice(0, 12)}.` }
    if (b.status === 'failed') return { tone: 'bad', label: `Build #${b.number} failed`, detail: b.message || lastLines(builds, b.number) }
    return { tone: 'idle', label: 'No image yet', detail: 'Build it to deploy it.' }
  }
  const d = s.deploy
  const once = s.spec.once
  if (d.status === 'pending' && s.waits?.length) {
    const failed = s.waits.filter((w) => w.state === 'failed')
    const names = (failed.length ? failed : s.waits).map((w) => w.service)
    const old = !once && s.status?.state === 'running'
    return {
      tone: failed.length ? 'warn' : 'busy',
      label: `${old ? 'Running, new version waiting' : 'Waiting'} for ${listed(names)}`,
      short: `${old ? 'Running, waiting' : 'Waiting'} for ${listed(names)}`,
      detail: `${old ? 'The version before it still runs. ' : ''}${failed.length
        ? `${listed(names)} failed. Put that right and deploy ${names.length === 1 ? 'it' : 'them'} again: deploy #${d.number} of this app then starts by itself.`
        : `Deploy #${d.number} starts by itself once ${names.length === 1 ? 'that is' : 'they are'} ready.`}`,
    }
  }
  if (once) {
    if (d.status === 'pending') return { tone: 'busy', label: 'Doing its work', detail: `Deploy #${d.number} is finished when it stops by itself.` }
    if (d.status === 'failed') return { tone: 'bad', label: 'Did not finish', detail: `${d.message ? `${capital(d.message)}. ` : ''}Look in its logs for the cause, put it right, then press Run again.` }
  }
  if (d.status === 'pending' && d.scan === 'waiting') {
    return { tone: 'busy', label: 'Scanning its image', detail: `DokForge looks for known holes in the image of deploy #${d.number} before it goes live.` }
  }
  if (d.status === 'pending') {
    return {
      tone: 'busy',
      label: d.rollback_of ? `Rolling back to #${d.rollback_of}` : d.number ? `Deploying #${d.number}` : 'Deploying',
      detail: s.spec.site ? 'It goes online once its files are in place.' : d.number === 1 ? 'It is ready once it has started and passes its health check.' : 'The new version takes traffic once it passes its health check.',
    }
  }
  if (d.status === 'failed') {
    return {
      tone: 'bad',
      label: `Deploy #${d.number} failed`,
      detail: `${d.message || 'It did not pass its health check.'} There was no earlier deploy that succeeded to roll back to.`,
    }
  }
  if (once) {
    if (building) return { tone: 'busy', label: `Finished, building #${b.number}`, short: `Building #${b.number}` }
    if (b.status === 'failed') return { tone: 'warn', label: `Finished; build #${b.number} failed`, detail: b.message || lastLines(builds, b.number) }
    return { tone: 'ok', label: 'Finished' }
  }
  const st = s.status
  if (!st) return { tone: 'busy', label: 'Starting', detail: `Waiting for ${s.node_id} to report it.` }
  const trouble = st.trouble
  if (trouble?.kind === 'crash_loop') return { tone: 'bad', label: 'Keeps crashing', detail: trouble.text }
  if (st.state === 'failed') return { tone: 'bad', label: 'Failed', detail: st.message }
  if (st.state === 'stopped') return { tone: 'warn', label: 'Stopped', detail: st.message }
  if (st.state === 'starting' || !st.current) return { tone: 'busy', label: st.current ? 'Starting' : 'Updating', detail: st.message }

  // Running, or asleep until its next visitor. Say so, with anything recent
  // that went wrong.
  const up = asleep(s) ? 'Asleep' : s.spec.site ? 'Online' : 'Running'
  if (trouble?.ongoing) return { tone: 'bad', label: 'Not answering', detail: trouble.text }
  if (d.automatic && d.rollback_of) {
    const failed = deploys?.find((x) => x.number === d.number - 1 && x.status === 'failed')
    if (d.message?.includes('stopped by the image scan')) return { tone: 'warn', label: `${up}; new version stopped`, short: 'New version stopped', detail: `Deploy #${d.number - 1} was ${failed?.message ?? 'stopped by the image scan'}. The version before it still runs.` }
    return {
      tone: 'warn',
      label: `${up} deploy #${d.rollback_of} again`,
      detail: `Deploy #${d.number - 1} failed${failed?.message ? `: ${failed.message}` : ''}. DokForge rolled back; the earlier version kept serving.`,
    }
  }
  if (building) return { tone: 'busy', label: `${up}, building #${b.number}`, short: `Building #${b.number}` }
  if (b.status === 'waiting') return { tone: 'busy', label: `${up}, waiting for CI`, short: 'Waiting for CI', detail: b.message || `${commit} deploys once its checks pass.` }
  if (b.status === 'ci_failed') return { tone: 'warn', label: `${up}; CI failed for ${commit?.slice(0, 7)}`, short: 'CI failed', detail: b.message }
  if (b.status === 'failed') {
    return { tone: 'warn', label: `${up}; build #${b.number} failed`, detail: b.message || lastLines(builds, b.number) }
  }
  if (trouble) return { tone: 'warn', label: `${up}; ${troubleLabel[trouble.kind] ?? 'restarted'} ${ago(trouble.at)}`, short: capital(troubleLabel[trouble.kind] ?? 'restarted'), detail: trouble.text }
  if (asleep(s)) {
    const since = st.sleep?.asleep_since
    return { tone: 'idle', label: 'Asleep', detail: `Stopped${since ? ` ${ago(since)}` : ''}, as nobody visited it${s.sleep_after_minutes ? ` for ${minutesText(s.sleep_after_minutes)}` : ''}. The next visitor wakes it.` }
  }
  return { tone: 'ok', label: up, detail: st.message }
}

// asleep reports whether a service is stopped until its next visitor.
export const asleep = (s: Service) => s.status?.state === 'asleep'

export function minutesText(n: number): string {
  const [v, unit] = n % 1440 === 0 ? [n / 1440, 'day'] : n % 60 === 0 ? [n / 60, 'hour'] : [n, 'minute']
  return `${v} ${unit}${v === 1 ? '' : 's'}`
}

// listed joins names as a sentence does.
export const listed = (names: string[]) => (names.length < 2 ? names.join() : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`)

const capital = (t: string) => t[0].toUpperCase() + t.slice(1)

const troubleLabel: Record<string, string> = {
  out_of_memory: 'ran out of memory',
  restarted: 'stopped answering',
  exited: 'crashed',
}

function lastLines(builds: Build[] | undefined, n: number): string | undefined {
  const log = builds?.find((b) => b.number === n)?.log
  if (!log) return undefined
  return log.trimEnd().split('\n').slice(-3).join('\n')
}

// sourceOf says where a service's image comes from.
export function sourceOf(s: Service): string {
  if (s.git) return `${s.git.repository.replace(/^https:\/\//, '').replace(/\.git$/, '')}@${s.git.branch || 'main'}`
  return s.spec.image
}
