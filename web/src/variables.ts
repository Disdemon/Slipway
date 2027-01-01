import type { BuildScope, EnvChange } from './api'
import type { EnvLine } from './dotenv'

// The rows of a form of variables, kept apart from what is saved: somebody
// else may change the variables while the form is open, and what is typed has
// to outlive that.

// Saved is what a service, or an environment for all of its services, has:
// of secrets only the names.
export type Saved = { env: Record<string, string>; secrets: string[]; scopes: Record<string, BuildScope> }

export type Row = {
  id: number
  key: string
  value: string
  secret: boolean
  // from is the saved variable the row is of; a new row has none.
  from?: string
  // stored is a saved secret, whose value is not shown. Its name stays.
  stored: boolean
  replace: boolean
  removed: boolean
  // scope is what the builds get; left out, it stays as it is saved.
  scope?: BuildScope
}

// Form is the rows, and what they were last made of.
export type Form = { saved: Saved; rows: Row[]; next: number }

const has = (o: object, k: string) => Object.hasOwn(o, k)
export const scopeOf = (s: Saved, key: string): BuildScope => (has(s.scopes, key) ? s.scopes[key] : 'runtime')

const plainRow = (id: number, key: string, value: string): Row => ({ id, key, value, secret: false, from: key, stored: false, replace: false, removed: false })
const secretRow = (id: number, key: string): Row => ({ id, key, value: '', secret: true, from: key, stored: true, replace: false, removed: false })

export function formOf(saved: Saved): Form {
  let id = 0
  const rows = [
    ...Object.entries(saved.env).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => plainRow(id++, k, v)),
    ...saved.secrets.map((k) => secretRow(id++, k)),
  ]
  return { saved, rows, next: id }
}

export const newRow = (id: number, r: Partial<Row>): Row => ({ id, key: '', value: '', secret: false, stored: false, replace: false, removed: false, ...r })

// unsaved says whether a row is not what is saved.
export function unsaved(r: Row, saved: Saved): boolean {
  if (r.from === undefined || r.removed || r.replace || r.key.trim() !== r.from) return true
  if (!r.stored && (r.secret || saved.env[r.from] !== r.value)) return true
  return r.scope !== undefined && r.scope !== scopeOf(saved, r.from)
}

// merge brings what somebody else saved into a form somebody is typing in.
// What was typed stays; clashes are the variables both changed.
export function merge(form: Form, now: Saved): { form: Form; clashes: string[] } {
  const was = form.saved
  const clashes: string[] = []
  const rows: Row[] = []
  let next = form.next
  for (const r of form.rows) {
    const typed = unsaved(r, was)
    if (r.from === undefined) {
      const k = r.key.trim()
      const theirs = has(now.env, k) && (!has(was.env, k) || was.env[k] !== now.env[k]) || now.secrets.includes(k) && !was.secrets.includes(k)
      // Both added the same: it is saved already.
      if (theirs && !r.secret && now.env[k] === r.value) continue
      if (theirs) clashes.push(k)
      rows.push(r)
      continue
    }
    const there = r.stored ? now.secrets.includes(r.from) : has(now.env, r.from)
    if (!typed) {
      if (there) rows.push(r.stored ? r : { ...r, value: now.env[r.from] })
      continue
    }
    // Both changed it to the same: it is saved already.
    if (there && !r.stored && !unsaved(r, now)) {
      rows.push(r)
      continue
    }
    if (there) {
      if (!r.stored && now.env[r.from] !== was.env[r.from]) clashes.push(r.from)
      rows.push(r)
    } else if (!r.removed && (!r.stored || r.replace)) {
      // They removed it, and this brings it back.
      clashes.push(r.from)
      rows.push({ ...r, from: undefined, stored: false, replace: false })
    }
  }
  const shown = new Set(rows.flatMap((r) => (r.from === undefined ? [r.key.trim()] : [r.from, ...(r.removed ? [] : [r.key.trim()])])))
  for (const k of Object.keys(now.env).sort((a, b) => a.localeCompare(b))) {
    if (shown.has(k)) continue
    const at = rows.findIndex((r) => r.from === undefined || r.secret || r.from.localeCompare(k) > 0)
    rows.splice(at < 0 ? rows.length : at, 0, plainRow(next++, k, now.env[k]))
  }
  for (const k of now.secrets) if (!shown.has(k)) rows.push(secretRow(next++, k))
  return { form: { saved: now, rows, next }, clashes }
}

// changeOf is what to save: the variables that are not as they were, and no
// others. names are those it is about.
export function changeOf({ saved, rows }: Form): { change: EnvChange; names: string[] } {
  const env: Record<string, string> = {}
  const secrets: Record<string, string | null> = {}
  const build: Record<string, BuildScope> = {}
  for (const r of rows) {
    const k = r.key.trim()
    if (!k) continue
    if (r.removed) {
      if (r.stored && !has(secrets, k)) secrets[k] = null
      continue
    }
    if (!r.secret) env[k] = r.value
    else if (!r.stored || r.replace) secrets[k] = r.value
    if (r.scope !== undefined && r.scope !== scopeOf(saved, k)) build[k] = r.scope
  }
  // A plain variable in place of a secret, whoever saved that.
  for (const k of Object.keys(env)) if (saved.secrets.includes(k) && !has(secrets, k)) secrets[k] = null
  const plain: Record<string, string | null> = {}
  for (const [k, v] of Object.entries(env)) if (!has(saved.env, k) || saved.env[k] !== v) plain[k] = v
  for (const k of Object.keys(saved.env)) if (!has(env, k)) plain[k] = null
  const change: EnvChange = {}
  if (Object.keys(plain).length) change.change_env = plain
  if (Object.keys(secrets).length) change.secrets = secrets
  if (Object.keys(build).length) change.build = build
  return { change, names: [...new Set([...Object.keys(secrets), ...Object.keys(plain), ...Object.keys(build)])] }
}

// fromText puts what the raw editor has in the place of the plain variables.
// A variable that is still there stays the same row.
export function fromText(form: Form, lines: { key: string; value: string }[]): Form {
  let next = form.next
  const left = form.rows.filter((r) => !r.secret)
  const plain = lines.map(({ key, value }) => {
    const i = left.findIndex((r) => r.key.trim() === key)
    if (i < 0) return newRow(next++, { key, value })
    const [r] = left.splice(i, 1)
    // The editor knows one kind of line end.
    return { ...r, removed: false, value: r.value.replace(/\r\n?/g, '\n') === value ? r.value : value }
  })
  const gone = left.filter((r) => r.from !== undefined).map((r) => ({ ...r, key: r.from!, value: form.saved.env[r.from!] ?? r.value, removed: true }))
  return { ...form, next, rows: [...plain, ...gone, ...form.rows.filter((r) => r.secret)] }
}

const anyRef = /\$\{\{\s*[\w.-]+\s*\}\}/g

// harmless says a value only points elsewhere, so it need not be hidden.
export const harmless = (value: string) => value.includes('${{') && /^(?:https?:\/\/)?(?::\d+)?(?:\/[\w./-]*)?$/.test(value.replace(anyRef, ''))

// looksSecret says that a variable of this name is a credential, until
// someone says otherwise.
export const looksSecret = (key: string) => /(SECRET|TOKEN|PASSWORD|PASS|KEY|CREDENTIALS)(_|$)/i.test(key) && !/PUBLIC|PUBLISHABLE/i.test(key)

// paste puts variables that were pasted into the row id of a form: the first
// new one there, the others below it. Those the form has already get the new
// value. Names of credentials become secrets, and so does all that is pasted
// into a row for a secret.
export function paste(form: Form, id: number, lines: EnvLine[]): Form {
  const rows = [...form.rows]
  let next = form.next
  let at = rows.findIndex((r) => r.id === id)
  const into = rows[at]
  let empty = into?.from === undefined
  for (const { key, value } of lines) {
    const i = rows.findIndex((r) => r.id !== id && r.key.trim() === key)
    if (i >= 0) {
      rows[i] = { ...rows[i], value, removed: false, replace: rows[i].stored }
      continue
    }
    const secret = !!into?.secret || (looksSecret(key) && !harmless(value))
    if (empty && into) rows[at] = { ...into, key, value, secret }
    else rows.splice(++at, 0, newRow(next++, { key, value, secret }))
    empty = false
  }
  return { ...form, rows, next }
}

// addLines is paste for a plain list of names and values.
export function addLines(list: EnvLine[], lines: EnvLine[]): EnvLine[] {
  const out = list.filter((l) => l.key.trim() || l.value)
  for (const l of lines) {
    const i = out.findIndex((x) => x.key.trim() === l.key)
    if (i < 0) out.push(l)
    else out[i] = l
  }
  return out
}
