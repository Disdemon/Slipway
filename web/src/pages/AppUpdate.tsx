import { useState } from 'react'
import { api, APIError, type AppUpdateService, type Stack } from '../api'
import { plural, useCluster } from '../cluster'
import { useResource } from '../live'
import { navigate, servicePath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Loading, Modal, toast } from '../ui'
import { ChangeText, Scroll } from './Changes'

// Updating an app to the newer version of the template it was deployed from:
// what changes, what stays as people set it, and what is left to them. See
// docs/adr/0083-app-updates.md.
export function AppUpdateDialog({ stack, onClose, onUpdated }: { stack: Stack; onClose: () => void; onUpdated: (st: Stack) => void }) {
  const res = useResource(['app-update', stack.project, stack.environment, stack.name], () => api.appUpdate(stack.project, stack.environment, stack.name))
  // It is confirmed, so it is shown only as it is now.
  const { error: loadError, reload } = res
  const update = res.old ? undefined : res.data
  const [values, setValues] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const title = update?.title ?? stack.template?.title ?? stack.name
  const missing = update?.asks.some((i) => !values[i.key]?.trim())
  const changing = update?.services.filter((s) => s.new || s.changes.length) ?? []
  const versions = versionsOf(changing)
  // One's own template has the name of the project it was saved from.
  const own = stack.template?.catalogue === 'own'
  const target = own ? stack.project : title
  // With nothing but variables changed, the same app starts again.
  const same = changing.every((s) => !s.new && s.changes.every((c) => c.kind === 'variable'))
  // Two copies of these cannot run side by side (ADR-006).
  const { data: cluster } = useCluster()
  const mine = cluster?.services.filter((s) => s.project === stack.project && s.environment === stack.environment && stack.services.includes(s.name)) ?? []
  const again = mine.filter((s) => changing.some((c) => c.name === s.name && !c.new))
  const offline = again.filter((s) => s.spec.volumes?.length || s.spec.ports?.length)
  const keeps = mine.filter((s) => s.database || s.spec.volumes?.length)
  const names = (list: string[]) => list.length < 2 ? list[0] : `${list.slice(0, -1).join(', ')} and ${list.at(-1)}`
  const kept = update?.services.filter((s) => s.kept.length) ?? []

  const run = async () => {
    if (!update) return
    setBusy(true)
    setError('')
    try {
      const st = await api.updateApp(stack.project, stack.environment, stack.name, update.revision, Object.fromEntries(update.asks.map((i) => [i.key, values[i.key].trim()])))
      if (!st.warnings.length) toast(changing.length ? `Updating ${title}` : `${title} is up to date`)
      onUpdated(st)
    } catch (e) {
      setError(e instanceof APIError && e.status === 409 ? 'Something changed while you were looking. This is how it is now: check it once more.' : e instanceof Error ? e.message : String(e))
      setBusy(false)
      reload()
    }
  }

  return (
    <Modal title={`Update ${target}`} wide onClose={onClose}>
      {loadError && !update && <ErrorNote>{loadError}</ErrorNote>}
      {!update && !loadError && <Loading rows={3} />}
      {update && (
        <form className="space-y-5" onSubmit={(e) => { e.preventDefault(); if (!busy && !missing) void run() }}>
          <Scroll tall>
            {own && <p className="text-sm leading-relaxed text-zinc-400">Your template {title} was saved again. This brings its changes to {stack.project}, and touches no other project.</p>}
            {changing.length === 0 && <p className="text-sm text-zinc-400">Nothing changes in what runs now.</p>}
            {versions.length > 0 && (
              <ul className="space-y-1">
                {versions.map((v) => (
                  <li key={v.names[0]} className="flex flex-wrap items-baseline gap-x-2.5 text-lg font-semibold tabular-nums">
                    {versions.length > 1 && <span className="text-sm font-medium text-zinc-400">{names(v.names)}</span>}
                    <span><span className="text-zinc-500">{v.from}</span> <span className="text-zinc-500">→</span> {v.to}</span>
                  </li>
                ))}
              </ul>
            )}
            {again.length > 0 && (
              <p className="text-sm leading-relaxed text-zinc-300">
                {offline.length ? <>{names(offline.map((s) => s.name))} {offline.length === 1 ? 'is' : 'are'} offline for a moment while {same ? 'starting again' : 'the new version starts'}.</> : 'The app keeps running until the new version is ready.'}
              </p>
            )}
            {changing.length > 0 && (
              <details className="group" open={!versions.length}>
                <summary className="mb-3 flex cursor-pointer list-none items-center gap-2 text-sm text-zinc-300 hover:text-zinc-100">
                  <Icon name="chevron" className="size-4 -rotate-90 text-zinc-500 transition-transform group-open:rotate-0" />
                  Everything that changes <span className="text-zinc-500">{plural(changing.reduce((n, s) => n + (s.new ? 1 : s.changes.length), 0), 'change')} in {plural(changing.length, 'service')}</span>
                </summary>
                <div className="space-y-3">{changing.map((s) => <ServiceChanges key={s.name} s={s} />)}</div>
              </details>
            )}
            {kept.length > 0 && (
              <details className="group rounded-xl border border-line text-xs">
                <summary className="flex cursor-pointer list-none items-center gap-2 px-3.5 py-2.5 text-sm text-zinc-300 hover:text-zinc-100">
                  <Icon name="chevron" className="size-4 -rotate-90 text-zinc-500 transition-transform group-open:rotate-0" />
                  {plural(kept.reduce((n, s) => n + s.kept.length, 0), 'setting')} you changed yourself {kept.length === 1 && kept[0].kept.length === 1 ? 'stays' : 'stay'} as you have it
                </summary>
                <ul className="divide-y divide-line border-t border-line">
                  {kept.flatMap((s) => s.kept.map((c) => (
                    <li key={s.name + c.id} className="space-y-0.5 px-3.5 py-2">
                      <div className="text-zinc-100">{c.name} <span className="text-zinc-500">in {s.name}</span></div>
                      {c.kind !== 'file' && !c.secret && <div className="break-all text-zinc-400">{c.from ? <>Stays <span className="font-mono text-zinc-200">{short(c.from)}</span>.</> : 'Stays unset.'} {c.to ? <>The new version has <span className="font-mono">{short(c.to)}</span>.</> : 'The new version no longer sets it.'}</div>}
                    </li>
                  )))}
                </ul>
              </details>
            )}
            {update.notes.length > 0 && (
              <section aria-label="Left to you" className="rounded-xl border border-amber-500/25 bg-amber-500/10 px-3.5 py-3 text-xs leading-relaxed text-amber-200">
                <h3 className="mb-1 font-medium">Left to you</h3>
                <ul className="space-y-1">{update.notes.map((n) => <li key={n}>{n}</li>)}</ul>
              </section>
            )}
            {!same && (
              <p className="text-xs leading-relaxed text-zinc-400">
                The app may change its data when the new version starts, and going back to the old version does not undo that.
                {keeps.length > 0 && <> Back up first: {keeps.map((s, i) => (
                  <span key={s.name}>{i > 0 && ', '}<button type="button" className="text-zinc-200 underline underline-offset-2 hover:text-zinc-100"
                    onClick={() => { onClose(); navigate(servicePath(stack.project, stack.environment, s.name, s.database ? 'database' : 'backups')) }}>{s.database ? s.name : `${s.name}'s files`}</button></span>
                ))}.</>}
              </p>
            )}
          </Scroll>
          {update.asks.map((i, n) => (
            <Field key={i.key} label={i.label} hint={i.hint ?? 'The new version needs it.'}>
              <Input type={i.kind === 'secret' ? 'password' : 'text'} autoComplete={i.kind === 'secret' ? 'new-password' : undefined} value={values[i.key] ?? ''} data-autofocus={n === 0 || undefined} onChange={(e) => setValues({ ...values, [i.key]: e.target.value })} />
            </Field>
          ))}
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={onClose}>Not now</Button>
            <Button variant="accent" type="submit" busy={busy} disabled={missing}><Icon name="rocket" /> {changing.length ? `Update ${target}` : 'Got it'}</Button>
          </div>
        </form>
      )}
    </Modal>
  )
}

// versionsOf are the version numbers in the images that change, such as 6.84.2
// of ghost:6.84.2-alpine, with the services that move from one to the other.
function versionsOf(services: AppUpdateService[]) {
  const number = (image = '') => image.replace(/@.*$/, '').split('/').pop()?.split(':')[1]?.match(/\d+(\.\d+)+/)?.[0]
  const out: { from: string; to: string; names: string[] }[] = []
  for (const s of services) {
    const image = s.changes.find((c) => c.kind === 'setting' && c.name === 'Image')
    const from = number(image?.from), to = number(image?.to)
    if (!from || !to || from === to) continue
    const same = out.find((v) => v.from === from && v.to === to)
    if (same) same.names.push(s.name)
    else out.push({ from, to, names: [s.name] })
  }
  return out
}

const short = (text = '') => (text.length > 120 ? `${text.slice(0, 120)}…` : text)

function ServiceChanges({ s }: { s: AppUpdateService }) {
  return (
    <section aria-label={s.name} className="overflow-hidden rounded-xl border border-line">
      <header className="flex items-center gap-2.5 border-b border-line bg-sunken px-3.5 py-2.5 text-sm">
        <span className="min-w-0 flex-1 truncate font-medium">{s.name}</span>
        <span className="shrink-0 text-xs text-zinc-500">{s.new ? 'new' : 'deploys again'}</span>
      </header>
      {s.new ? <p className="break-all px-3.5 py-2 text-xs text-zinc-400">Runs <span className="font-mono text-zinc-200">{s.runs}</span></p> : (
        <ul className="divide-y divide-line">
          {s.changes.map((c) => <li key={c.id} className="flex items-start gap-2.5 px-3.5 py-2 text-xs"><ChangeText c={c} /></li>)}
        </ul>
      )}
    </section>
  )
}
