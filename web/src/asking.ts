import { useSyncExternalStore } from 'react'
import { api, type AskChanged, type AskEvent } from './api'

// The conversation in the search box (ADR-0103). It lives outside the view,
// so closing the box neither stops an answer nor loses it.

export type AskAbout = { project?: string; environment?: string; service?: string }
export type AskStep = { tool: string; input: Record<string, unknown> }
export type AskTurn = { question: string; steps: AskStep[]; text: string; state: 'busy' | 'done' | 'stopped' | 'failed'; error?: string; changed: AskChanged[] }
export type Asking = { about: AskAbout; turns: AskTurn[] }

const none: Asking = { about: {}, turns: [] }
let now = none
let stop: AbortController | undefined
const listeners = new Set<() => void>()
const set = (to: Asking) => { now = to; listeners.forEach((f) => f()) }

export const useAsking = () => useSyncExternalStore((f) => { listeners.add(f); return () => { listeners.delete(f) } }, () => now)
export const isAsking = () => now.turns.at(-1)?.state === 'busy'

// forget ends the conversation, and what it was still doing.
export function forget() {
  stop?.abort()
  set(none)
}

export const stopAsking = () => stop?.abort()

// ask puts a question, as the next one of the conversation unless about says
// it is a new one.
export async function ask(question: string, about?: AskAbout) {
  if (about) forget()
  if (isAsking()) return
  const control = new AbortController()
  stop = control
  const earlier = now.turns.filter((t) => t.state === 'done').map((t) => ({ question: t.question, answer: t.text }))
  const before = now.turns
  let turn: AskTurn = { question, steps: [], text: '', state: 'busy', changed: [] }
  const scope = about ?? now.about
  const put = (change: Partial<AskTurn>) => {
    turn = { ...turn, ...change }
    // A conversation that was forgotten stays so.
    if (stop === control && !(control.signal.aborted && now === none)) set({ about: scope, turns: [...before, turn] })
  }
  put({})
  const heard = (e: AskEvent) => {
    if (e.kind === 'step') put({ steps: [...turn.steps, { tool: e.tool ?? '', input: e.input ?? {} }], text: '' })
    else if (e.kind === 'text') put({ text: turn.text + (e.text ?? '') })
    else if (e.kind === 'answer') put({ text: e.text ?? '', state: 'done', changed: e.changed ?? [] })
    else put({ error: e.text, state: 'failed', changed: e.changed ?? [] })
  }
  try {
    await api.ask({ question, ...scope, earlier }, heard, control.signal)
    if (turn.state === 'busy') put({ state: 'failed', error: 'The answer was cut off.' })
  } catch (e) {
    if (control.signal.aborted) put({ state: 'stopped' })
    else put({ state: 'failed', error: e instanceof Error ? e.message : String(e) })
  }
}

// steps in words: what is being looked at, or got ready.
const looks: Record<string, string> = {
  list_projects: 'Looking at your projects', list_services: 'Looking at the apps', get_service: 'Looking at', list_deploys: 'Reading the deployments of', get_logs: 'Reading the logs of',
  get_metrics: 'Reading the metrics of', get_traffic: 'Reading the traffic of', get_connections: 'Looking at what apps send each other', get_database_health: 'Checking the database',
  get_timeline: 'Reading what happened', list_alerts: 'Reading the alerts', list_uptime: 'Reading the uptime checks', list_servers: 'Looking at the servers', list_backups: 'Reading the backups of',
  list_plans: 'Reading earlier plans', get_plan: 'Reading an earlier plan', list_templates: 'Looking in the marketplace', change_settings: 'Preparing new settings for', set_env_var: 'Preparing a variable for',
  unset_env_var: 'Preparing to remove a variable from', deploy_image: 'Preparing a new image for', restart_service: 'Preparing a restart of', rollback_service: 'Preparing to roll back', scale_service: 'Preparing to scale',
}
export function stepText({ tool, input }: AskStep): string {
  const what = looks[tool] ?? tool.replaceAll('_', ' ')
  const name = typeof input.service === 'string' ? input.service : ''
  if (name) return `${what}${/ (of|for|from|at|back|scale|database)$/.test(what) ? '' : ' of'} ${name}`
  return what.replace(/ (of|for|from|at)$/, '')
}
export const prepares = (s: AskStep) => (looks[s.tool] ?? '').startsWith('Preparing')

// asksSomething tells a sentence from the name of a thing: known says
// whether every word of it is already in the best match.
export function asksSomething(query: string, known: boolean): boolean {
  const q = query.trim().toLowerCase()
  const words = q.split(/\s+/)
  if (words.length < 2) return false
  return q.endsWith('?') || /^(why|what|what’s|what's|how|which|when|where|who|is|are|does|do|did|can|should)$/.test(words[0]) || !known
}
