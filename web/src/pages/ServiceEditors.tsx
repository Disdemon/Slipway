import { useState, type ReactNode } from 'react'
import { api, type Container, type Service, type SettingsChange } from '../api'
import { bytes } from '../charts'
import { listed, minutesText } from '../diagnose'
import { useDraft, useUnsaved } from '../drafts'
import { saveText } from '../held'
import { useResource } from '../live'
import { fallbackText, foundIn, needsContainer } from '../website'
import { Link, servicePath } from '../router'
import { languages, shares, shareText, tracesPath } from '../traces'
import { Button, Code, ErrorNote, Field, Icon, Input, Switch } from '../ui'
import { Editor, languageOf } from '../Editor'

// The editors of how a service's container runs. Each saves its own setting
// and leaves the others, and saving deploys the service or, with changes
// reviewed, waits for that.

const digits = (v: string) => v.replace(/\D/g, '')
const portOK = (v: string) => Number(v) >= 1 && Number(v) <= 65535

// useRun makes a change, and says whether it is under way or went wrong.
function useRun(onSaved: () => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (action: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    try {
      await action()
      onSaved()
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, run }
}

function useSave(s: Service, onSaved: () => void) {
  const { busy, error, run } = useRun(onSaved)
  return { busy, error, save: (change: SettingsChange) => run(() => api.changeSettings(s.project, s.environment, s.name, change)) }
}

// SettingForm is one setting's fields, with a Save that shows once they change.
function SettingForm({ s, label, saveLabel = saveText(s), children, note, changed, valid, busy, error, onSave, onReset }: {
  s: Service
  label: string
  saveLabel?: string
  children: ReactNode
  note?: ReactNode
  changed: boolean
  valid: boolean
  busy: boolean
  error: string
  onSave: () => void
  onReset: () => void
}) {
  useUnsaved(changed, { at: servicePath(s.project, s.environment, s.name, 'settings'), what: `settings of ${s.name}` })
  return (
    <form aria-label={label} className="space-y-3 rounded-xl border border-line px-4 py-3 text-sm"
      onSubmit={(e) => { e.preventDefault(); if (changed && valid && !busy) onSave() }}>
      {children}
      {note && <p className="text-xs text-zinc-500">{note}</p>}
      {error && <ErrorNote>{error}</ErrorNote>}
      {changed && (
        <div className="flex justify-end gap-1.5">
          <Button size="sm" variant="ghost" disabled={busy} onClick={onReset}>Cancel</Button>
          <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>{saveLabel}</Button>
        </div>
      )}
    </form>
  )
}

// HealthEditor sets what a new version must answer before it gets traffic, and
// what happens to one that stops answering.
export function HealthEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const h = s.spec.health ?? {}
  const [path, setPath] = useState(h.path ?? '')
  const [port, setPort] = useState(h.port ? String(h.port) : '')
  const [wait, setWait] = useState(h.timeout_seconds ? String(h.timeout_seconds) : '')
  const [restart, setRestart] = useState(!h.no_restart)
  const { busy, error, save } = useSave(s, onSaved)
  const reset = () => {
    setPath(h.path ?? '')
    setPort(h.port ? String(h.port) : '')
    setWait(h.timeout_seconds ? String(h.timeout_seconds) : '')
    setRestart(!h.no_restart)
  }
  const p = path.trim()
  const checkChanged = p !== (h.path ?? '') || Number(port) !== (h.port ?? 0) || Number(wait) !== (h.timeout_seconds ?? 0)
  const changed = checkChanged || restart === !!h.no_restart
  const valid = (p === '' || /^\/\S*$/.test(p)) && (port === '' || portOK(port)) && Number(wait) <= 600
  return (
    <SettingForm s={s} label="Health check" saveLabel={checkChanged ? undefined : 'Save'} changed={changed} valid={valid} busy={busy} error={error} onReset={reset}
      onSave={() => save({ health: { path: p || undefined, port: Number(port) || undefined, timeout_seconds: Number(wait) || undefined, no_restart: !restart || undefined } })}
      note={<>{healthText(s)} If it does not pass in time, the old version keeps running.</>}>
      <div className="grid gap-3 sm:grid-cols-[1fr_6rem_7rem]">
        <Field label="Page to open"><Input mono value={path} onChange={(e) => setPath(e.target.value)} placeholder="/healthz" /></Field>
        <Field label="Port to check"><Input mono value={port} onChange={(e) => setPort(digits(e.target.value))} placeholder="auto" inputMode="numeric" /></Field>
        <Field label="Time limit (s)"><Input mono value={wait} onChange={(e) => setWait(digits(e.target.value))} placeholder="60" inputMode="numeric" /></Field>
      </div>
      <label className="flex items-start gap-2 text-zinc-300">
        <Switch className="mt-1" checked={restart} onChange={(e) => setRestart(e.target.checked)} />
        <span>
          Recover it when it goes wrong
          <span className="block text-xs text-zinc-500">
            {p || h.path || (s.domains.length && !Number(port))
              ? 'When on, DokForge restarts it after a minute without an answer. If it keeps crashing, DokForge waits 5 minutes before each new try.'
              : 'When on, DokForge waits 5 minutes before each new try if it keeps crashing. It can also restart it when it stops answering, once you set a page to open.'}
          </span>
        </span>
      </label>
    </SettingForm>
  )
}

// healthText says how the service is checked now. See probeFor in the agent.
export function healthText(s: Service): string {
  const h = s.spec.health
  const port = h?.port || s.domains[0]?.port || (s.domains.length ? 80 : 0) || s.spec.ports?.find((x) => (x.protocol ?? 'tcp') === 'tcp')?.container_port
  if (h?.path) return `${h.path}${port ? ` on port ${port}` : ''} must answer without an error.`
  if (h?.port) return `Port ${h.port} must accept connections.`
  if (s.domains.length) return `The home page on port ${port} must answer, with anything but a server error.`
  if (port) return `Port ${port} must accept connections.`
  return 'The app must start and stay up.'
}

const MIB = 1 << 20
const mibText = (b?: number) => (b ? String(Math.round(b / MIB)) : '')
const coresText = (m?: number) => (m ? String(m / 1000) : '')
const coresOK = (v: string) => v === '' || (Number(v) >= 0.001 && Number(v) <= 1000)
const cores = (percent: number) => `${(percent / 100).toFixed(percent < 100 ? 2 : 1)} cores`

// onceText says how a service that runs once does.
export function onceText(s: Service): string {
  const o = s.spec.once
  if (!o) return 'All the time'
  return `Once per deploy, for up to ${minutesText(Math.max(1, Math.round((o.timeout_seconds || 3600) / 60)))}${o.retries ? `, and ${o.retries} more ${o.retries === 1 ? 'time' : 'times'} if it fails` : ''}`
}

// OnceEditor chooses whether the service is kept running, or does its work
// once per deploy and stops.
export function OnceEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const o = s.spec.once
  const had = { once: !!o, minutes: o?.timeout_seconds ? String(o.timeout_seconds / 60) : '', retries: o?.retries ? String(o.retries) : '' }
  const [v, setV] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  // What a service that stops cannot have.
  const inTheWay = [
    s.domains.length > 0 && 'its domain', !!s.spec.ports?.length && 'its server ports', s.autoscale ? 'its automatic scaling' : s.replicas > 1 && 'its replicas', !!s.spec.pre_deploy && 'its pre-deploy command', !!s.spec.trace && 'the following of its requests',
  ].filter((x): x is string => !!x)
  const seconds = v.minutes.trim() ? Math.round(Number(v.minutes) * 60) : 0
  const minutesOK = !v.minutes.trim() || (seconds >= 1 && seconds <= 86400)
  const retriesOK = v.retries === '' || Number(v.retries) <= 20
  const changed = v.once !== had.once || (v.once && (v.minutes.trim() !== had.minutes || Number(v.retries) !== Number(had.retries)))
  const choice = (once: boolean, title: string, text: string, disabled = false) => (
    <label className={`flex gap-2.5 rounded-lg border px-3 py-2.5 ${disabled ? 'cursor-not-allowed border-line opacity-60' : `cursor-pointer ${v.once === once ? 'border-accent bg-accent/5' : 'border-line hover:bg-hover'}`}`}>
      <input type="radio" name="once" className="mt-0.5 size-4 shrink-0" checked={v.once === once} disabled={disabled} onChange={() => setV((x) => ({ ...x, once }))} />
      <span><span className="block font-medium text-zinc-200">{title}</span><span className="block text-xs text-zinc-400">{text}</span></span>
    </label>
  )
  return (
    <SettingForm s={s} label="How it runs" changed={changed} valid={minutesOK && retriesOK} busy={busy} error={error} onReset={() => setV(had)}
      onSave={() => save(v.once ? { once: { retries: Number(v.retries), timeout_seconds: seconds } } : { keep_running: true })}>
      <div className="grid gap-2 sm:grid-cols-2">
        {choice(false, 'All the time', 'For a website, an API or a worker. DokForge starts it again if it stops.')}
        {choice(true, 'Once per deploy', 'For a job that sets something up, such as filling a database. It stops when it is done.', !had.once && inTheWay.length > 0)}
      </div>
      {!had.once && inTheWay.length > 0 && <p className="text-xs text-zinc-500">To run it once, first remove {listed(inTheWay)}.</p>}
      {v.once && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Minutes it may take" hint="60 if left empty, 1440 at most."><Input value={v.minutes} inputMode="decimal" aria-invalid={!minutesOK}
            onChange={(e) => setV((x) => ({ ...x, minutes: e.target.value.replace(/[^\d.]/g, '') }))} /></Field>
          <Field label="Tries again if it fails" hint="Never if left empty, 20 times at most."><Input value={v.retries} inputMode="numeric" aria-invalid={!retriesOK}
            onChange={(e) => setV((x) => ({ ...x, retries: digits(e.target.value) }))} /></Field>
        </div>
      )}
      {v.once && !had.once && <p className="text-xs text-amber-300">{s.name} will stop when its command ends, and is not started again until the next deploy. If its command never ends, the deploy fails.</p>}
    </SettingForm>
  )
}

// siteText says how a website is served.
export const siteText = (s: Service) => (s.spec.site ? `Without a container. Unknown addresses show ${fallbackText(s)}` : 'In a container')

// WebsiteEditor chooses whether the app runs in a container, or is only files
// that DokForge serves itself (ADR-121).
export function WebsiteEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const found = foundIn(s)
  const had = { on: !!s.spec.site, folder: s.spec.site?.folder ?? '', fallback: s.spec.site?.fallback ?? '' }
  const [v, setV] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  const inTheWay = needsContainer(s)
  const folder = v.folder.trim()
  const changed = v.on !== had.on || (v.on && (folder !== had.folder || v.fallback !== had.fallback))
  const choice = (on: boolean, title: string, text: string, disabled = false) => (
    <label className={`flex gap-2.5 rounded-lg border px-3 py-2.5 ${disabled ? 'cursor-not-allowed border-line opacity-60' : `cursor-pointer ${v.on === on ? 'border-accent bg-accent/5' : 'border-line hover:bg-hover'}`}`}>
      <input type="radio" name="site" className="mt-0.5 size-4 shrink-0" checked={v.on === on} disabled={disabled} onChange={() => setV((x) => ({ ...x, on }))} />
      <span><span className="block font-medium text-zinc-200">{title}</span><span className="block text-xs text-zinc-400">{text}</span></span>
    </label>
  )
  return (
    <SettingForm s={s} label="Website" changed={changed} valid={!v.on || !!folder || !!found} busy={busy} error={error} onReset={() => setV(had)}
      onSave={() => save(v.on ? { site: { folder: folder || undefined, fallback: v.fallback || undefined } } : { run_container: true })}
      note={v.on && !had.on ? 'If the folder has no index.html, the deploy fails and the current version stays online.' : undefined}>
      <div className="grid gap-2 sm:grid-cols-2">
        {choice(false, 'In a container', 'For an app that runs a program, such as a server or an API.')}
        {choice(true, 'Without a container', 'For a website that is only files. DokForge serves them itself, so there is no program that uses memory or crashes.', !had.on && inTheWay.length > 0)}
      </div>
      {!had.on && inTheWay.length > 0 && <p className="text-xs text-zinc-500">To serve it without a container, first remove {listed(inTheWay)}.</p>}
      {v.on && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Folder of the website" hint={found?.folder ? <>Leave it empty to use <Code>{found.folder}</Code>, which the build found.</> : 'The folder in the built app that has index.html, such as dist or /usr/share/nginx/html.'}>
            <Input mono value={v.folder} placeholder={found?.folder ? 'Found by the build' : 'dist'} onChange={(e) => setV((x) => ({ ...x, folder: e.target.value }))} /></Field>
          <Field label="When a page does not exist" hint={(v.fallback || (found?.index ? 'index' : 'not_found')) === 'index' ? 'Unknown addresses open index.html, and its scripts choose what to show. Right for single-page apps.' : 'Unknown addresses show the website’s own 404.html, or a plain message if it has none.'}>
            <select value={v.fallback} onChange={(e) => setV((x) => ({ ...x, fallback: e.target.value }))} className="h-9 w-full rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none">
              <option value="">Automatic: {found?.index ? 'the home page' : 'the error page'}</option>
              <option value="index">Show the home page (index.html)</option>
              <option value="not_found">Show the error page (404.html)</option>
            </select></Field>
        </div>
      )}
    </SettingForm>
  )
}

// replaceText says how a new version takes the place of the old one, which
// also stops first when the two could not share its files or server ports.
const sharesNothing = (s: Service) => !s.spec.volumes?.length && !s.spec.ports?.length
export const replaceText = (s: Service) =>
  s.spec.stop_first || !sharesNothing(s) ? 'The old version stops, then the new one starts' : 'The new version starts beside the old one'

// traceText says whether an app's requests are followed.
export const traceText = (s: Service) => (s.spec.trace ? shareText(s.spec.trace.every) : 'Not followed')

// TraceEditor has an app's requests followed through it and what it asks
// (ADR-122).
export function TraceEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const had = { on: !!s.spec.trace, language: s.spec.trace?.language ?? '', every: s.spec.trace?.every || 1 }
  const [v, setV] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  const changed = v.on !== had.on || (v.on && (v.language !== had.language || v.every !== had.every))
  const box = 'h-9 w-full rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none'
  return (
    <SettingForm s={s} label="Following requests" changed={changed} valid busy={busy} error={error} onReset={() => setV(had)}
      onSave={() => save(v.on ? { trace: { language: v.language || undefined, every: v.every > 1 ? v.every : undefined } } : { no_trace: true })}
      note={v.on && !had.on ? 'It uses some more memory and processor time, more so where it has many requests.' : undefined}>
      <label className="flex items-start gap-2 text-zinc-300">
        <Switch className="mt-1" checked={v.on} onChange={(e) => setV((x) => ({ ...x, on: e.target.checked }))} />
        <span>
          Follow its requests
          <span className="block text-xs text-zinc-500">Every query and call it makes for a visitor is recorded, with how long it took. Your code stays as it is. {had.on && <Link to={tracesPath(s.project, s.environment, { services: [s.name] })} className="text-accent-strong underline underline-offset-2">See its requests</Link>}</span>
        </span>
      </label>
      {v.on && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Written in" hint={v.language === 'own' ? 'DokForge only tells it where to send its steps. Your code sets OpenTelemetry up.' : 'DokForge looks at the app when it starts. Choose one if that goes wrong.'}>
            <select value={v.language} onChange={(e) => setV((x) => ({ ...x, language: e.target.value }))} className={box}>
              <option value="">Detect automatically</option>
              {languages.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
              <option value="own">Another: it records itself</option>
            </select></Field>
          <Field label="How many" hint={v.every > 1 ? 'Picked by chance, so a rare slow one may be missed.' : 'Choose fewer for an app with very many requests.'}>
            <select value={v.every} onChange={(e) => setV((x) => ({ ...x, every: Number(e.target.value) }))} className={box}>
              {shares.map((n) => <option key={n} value={n}>{shareText(n)}</option>)}
            </select></Field>
        </div>
      )}
    </SettingForm>
  )
}

// StopFirstEditor chooses whether two versions may run side by side for a
// moment during a deploy.
export function StopFirstEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const had = !!s.spec.stop_first
  const [on, setOn] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  const why = [!!s.spec.volumes?.length && 'files', !!s.spec.ports?.length && 'server ports'].filter((x): x is string => !!x)
  if (!had && why.length) {
    return <p className="rounded-xl border border-line px-4 py-3 text-sm text-zinc-500">The old version always stops before the new one starts, as the two cannot share its {listed(why)}. The app is down for that moment.</p>
  }
  return (
    <SettingForm s={s} label="Replacing the old version" saveLabel={s.review_changes ? undefined : 'Save'} changed={on !== had} valid busy={busy} error={error}
      onReset={() => setOn(had)} onSave={() => save({ stop_first: on })}>
      <label className="flex items-start gap-2 text-zinc-300">
        <Switch className="mt-1" checked={on} onChange={(e) => setOn(e.target.checked)} />
        <span>
          Stop the old version before the new one starts
          <span className="block text-xs text-zinc-500">
            {on
              ? 'Two never run at once, and the app is down until the new one is up. If the new one fails, the old one starts again.'
              : 'Turn this on for an app that must never run twice, such as a chat bot. When off, the new version starts beside the old one, and nobody notices a deploy.'}
          </span>
        </span>
      </label>
      {on && (s.autoscale || s.replicas > 1) && <p className="text-xs text-amber-300">It runs more than one copy, so two still run at once. For one that must never run twice, set its replicas to 1.</p>}
    </SettingForm>
  )
}

// WaitForEditor chooses the services whose deploys must have ended well
// before a new version of this one starts.
export function WaitForEditor({ s, siblings, onSaved }: { s: Service; siblings: Service[]; onSaved: () => void }) {
  const had = s.spec.wait_for ?? []
  const [picked, setPicked] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  const others = siblings.filter((o) => o.name !== s.name).sort((a, b) => a.name.localeCompare(b.name))
  const changed = picked.length !== had.length || picked.some((n) => !had.includes(n))
  if (!others.length) return <p className="rounded-xl border border-line px-4 py-3 text-sm text-zinc-500">There is no other app here yet.</p>
  return (
    <SettingForm s={s} label="Wait for other apps" saveLabel={s.review_changes ? undefined : 'Save'} changed={changed} valid busy={busy} error={error}
      onReset={() => setPicked(had)} onSave={() => save({ wait_for: picked })}
      note="A new version starts only once these are deployed and healthy, or finished if they run once. Until then the old one keeps running.">
      <div className="flex max-h-56 flex-wrap gap-2 overflow-y-auto">
        {others.map((o) => {
          const on = picked.includes(o.name)
          // Two that wait for each other would never start.
          const back = !on && !!o.spec.wait_for?.includes(s.name)
          return (
            <label key={o.id} title={back ? `${o.name} waits for ${s.name}` : undefined}
              className={`flex items-center gap-2 rounded-lg border px-2.5 py-1.5 text-xs ${back ? 'cursor-not-allowed border-line text-zinc-500' : `cursor-pointer ${on ? 'border-accent bg-accent/5 text-zinc-100' : 'border-line text-zinc-300 hover:bg-hover'}`}`}>
              <input type="checkbox" className="size-3.5" checked={on} disabled={back}
                onChange={() => setPicked((x) => (on ? x.filter((n) => n !== o.name) : [...x, o.name]))} />
              {o.name}{o.spec.once && <span className="text-zinc-500">runs once</span>}
            </label>
          )
        })}
      </div>
    </SettingForm>
  )
}

// Used is one line of what a service used next to its limit.
function Used({ title, now, peak, limit }: { title: string; now: string; peak: string; limit?: { text: string; share: number } }) {
  const share = limit?.share ?? 0
  return (
    <div className="min-w-0 rounded-lg border border-line bg-canvas px-3 py-2">
      <div className="text-xs text-zinc-500">{title}</div>
      <div className="mt-0.5 tabular-nums text-zinc-100">{now}<span className="text-zinc-500"> {limit ? `of ${limit.text}` : 'now, no limit'}</span></div>
      {limit && (
        <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-raised" role="meter" aria-label={`${title} of its limit`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(share * 100)}>
          <div className={`h-full rounded-full ${share > 0.9 ? 'bg-rose-500' : share > 0.75 ? 'bg-amber-500' : 'bg-accent'}`} style={{ width: `${Math.min(100, share * 100)}%` }} />
        </div>
      )}
      <div className="mt-1 text-xs tabular-nums text-zinc-500">Most: {peak}</div>
    </div>
  )
}

// LimitsEditor caps the memory and CPU of a service's container and reserves
// some for it, next to what it really uses (ADR-059).
export function LimitsEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const had = {
    memory: mibText(s.spec.memory_bytes), cpu: coresText(s.spec.cpu_millis),
    keepMemory: mibText(s.spec.memory_reserved_bytes), keepCPU: coresText(s.spec.cpu_reserved_millis),
  }
  const [v, setV] = useState(had)
  const { busy, error, save } = useSave(s, onSaved)
  const usage = useResource(['usage', s.project, s.environment, s.name, s.id], () => api.serviceUsage(s.project, s.environment, s.name), { again: s.deploy.number }).data
  const set = (k: keyof typeof had, text: string) => setV((x) => ({ ...x, [k]: text }))
  const suggested = mibText(usage?.suggested_memory_bytes)
  const overMemory = v.memory !== '' && Number(v.keepMemory) > Number(v.memory)
  const overCPU = v.cpu !== '' && Number(v.keepCPU) > Number(v.cpu)
  const memoryOK = (m: string) => m === '' || Number(m) >= 6
  return (
    <SettingForm s={s} label="Limits" changed={(Object.keys(had) as (keyof typeof had)[]).some((k) => v[k] !== had[k])} busy={busy} error={error}
      valid={memoryOK(v.memory) && memoryOK(v.keepMemory) && coresOK(v.cpu) && coresOK(v.keepCPU) && !overMemory && !overCPU}
      onReset={() => setV(had)}
      onSave={() => save({
        ...(v.memory !== had.memory && { memory_bytes: Number(v.memory) * MIB }),
        ...(v.cpu !== had.cpu && { cpu_millis: Math.round(Number(v.cpu) * 1000) }),
        ...(v.keepMemory !== had.keepMemory && { memory_reserved_bytes: Number(v.keepMemory) * MIB }),
        ...(v.keepCPU !== had.keepCPU && { cpu_reserved_millis: Math.round(Number(v.keepCPU) * 1000) }),
      })}
      note={<>Limit: the most it may use. Over its memory limit, an app is stopped and started again; at its CPU limit, it gets slower.<br />Reserved: set aside for this app, even when other apps want it.</>}>
      {usage && usage.minutes > 0 && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Used title={s.replicas > 1 ? 'Memory, the busiest replica' : 'Memory'} now={bytes(usage.memory_now)} peak={`${bytes(usage.memory_peak)} in ${usage.days} days`}
            limit={s.spec.memory_bytes ? { text: bytes(s.spec.memory_bytes), share: usage.memory_now / s.spec.memory_bytes } : undefined} />
          <Used title={s.replicas > 1 ? 'CPU, the busiest replica' : 'CPU'} now={cores(usage.cpu_now)} peak={`${cores(usage.cpu_peak)} in ${usage.days} days`}
            limit={s.spec.cpu_millis ? { text: `${s.spec.cpu_millis / 1000}`, share: usage.cpu_now * 10 / s.spec.cpu_millis } : undefined} />
        </div>
      )}
      {usage && (
        <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-zinc-400">
          {usage.advice}
          {suggested && v.memory !== suggested && (
            <Button size="sm" onClick={() => set('memory', suggested)}>Use {suggested} MiB</Button>
          )}
        </p>
      )}
      <div className="grid grid-cols-2 gap-3">
        <Field label="Memory limit (MiB)"><Input mono value={v.memory} onChange={(e) => set('memory', digits(e.target.value))} placeholder="no limit" inputMode="numeric" /></Field>
        <Field label="CPU limit (cores)"><Input mono value={v.cpu} onChange={(e) => set('cpu', e.target.value.replace(/[^\d.]/g, ''))} placeholder="no limit" inputMode="decimal" /></Field>
        <Field label="Reserved memory (MiB)"><Input mono value={v.keepMemory} onChange={(e) => set('keepMemory', digits(e.target.value))} placeholder="none" inputMode="numeric" aria-invalid={overMemory} />
          {overMemory && <span className="mt-1 block text-xs text-rose-300">At most its limit, {v.memory} MiB</span>}</Field>
        <Field label="Reserved CPU (cores)"><Input mono value={v.keepCPU} onChange={(e) => set('keepCPU', e.target.value.replace(/[^\d.]/g, ''))} placeholder="none" inputMode="decimal" aria-invalid={overCPU} />
          {overCPU && <span className="mt-1 block text-xs text-rose-300">At most its limit, {v.cpu} cores</span>}</Field>
      </div>
    </SettingForm>
  )
}

// commandText is a container's command as it would be typed: dokd runs one
// with shell syntax in /bin/sh.
export function commandText(argv: string[] = []): string {
  if (argv.length === 3 && argv[0] === '/bin/sh' && argv[1] === '-c') return argv[2]
  return argv.map((a) => (/^[\w@%+=:,./-]+$/.test(a) ? a : `'${a.replace(/'/g, `'\\''`)}'`)).join(' ')
}

// CommandEditor sets what the container runs instead of its image's command,
// and, for the few images that need it, the entrypoint and user.
export function CommandEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const had = { command: commandText(s.spec.command), entrypoint: commandText(s.spec.entrypoint), user: s.spec.user ?? '' }
  const [v, setV] = useState(had)
  const [more, setMore] = useState(had.entrypoint !== '' || had.user !== '')
  const { busy, error, save } = useSave(s, onSaved)
  const set = (k: keyof typeof had, text: string) => setV((x) => ({ ...x, [k]: text }))
  const changed = (Object.keys(had) as (keyof typeof had)[]).filter((k) => v[k].trim() !== had[k])
  const user = v.user.trim()
  const userOK = user === '' || /^\w[\w.-]{0,63}(:\w[\w.-]{0,63})?$/.test(user)
  return (
    <SettingForm s={s} label="Start command" changed={changed.length > 0} valid={userOK} busy={busy} error={error}
      onReset={() => setV(had)} onSave={() => save(Object.fromEntries(changed.map((k) => [k, v[k].trim()])))}
      note={v.entrypoint.trim() ? 'With an entrypoint of your own, the image’s start command is not used.' : 'Leave empty to use the image’s own.'}>
      <Input mono value={v.command} aria-label="Start command" onChange={(e) => set('command', e.target.value)} placeholder={v.entrypoint.trim() ? 'nothing' : 'the image’s own'} />
      {more ? (
        <div className="grid gap-3 sm:grid-cols-[1fr_10rem]">
          <Field label="Entrypoint" hint="The program that gets the start command."><Input mono value={v.entrypoint} onChange={(e) => set('entrypoint', e.target.value)} placeholder="the image’s own" /></Field>
          <Field label="Run as user" hint="A name or number."><Input mono value={v.user} onChange={(e) => set('user', e.target.value)} placeholder="the image’s own" aria-invalid={!userOK} />
            {!userOK && <span className="mt-1 block text-xs text-rose-300">Such as 1000 or app:app</span>}</Field>
        </div>
      ) : <Button size="sm" variant="ghost" onClick={() => setMore(true)}><Icon name="plus" className="size-3.5" /> Entrypoint and user</Button>}
    </SettingForm>
  )
}

// The limits of a process an app may set, in the kernel's own names.
const LIMITS: [string, string][] = [
  ['nofile', 'Open files'], ['nproc', 'Processes'], ['memlock', 'Locked memory, bytes'], ['stack', 'Stack, bytes'], ['core', 'Crash dump, bytes'], ['fsize', 'File size, bytes'],
]
const HOST_GATEWAY = 'host-gateway'
const nameOK = (v: string) => /^[a-z\d]([a-z\d-]{0,61}[a-z\d])?(\.[a-z\d]([a-z\d-]{0,61}[a-z\d])?)*$/i.test(v)
const addressOK = (v: string) => /^(\d{1,3}\.){3}\d{1,3}$/.test(v) || (v.includes(':') && /^[\da-f:.]+$/i.test(v))
// The rights every container has unless they are taken away.
const RIGHTS: [string, string][] = [
  ['CHOWN', 'Change who owns a file'], ['DAC_OVERRIDE', 'Read and write every file'], ['FOWNER', 'Change settings of files it does not own'], ['SETUID', 'Switch to another user'], ['SETGID', 'Switch to another group'],
  ['NET_BIND_SERVICE', 'Listen on ports below 1024'], ['KILL', 'Stop other users’ programs'], ['NET_RAW', 'Ping, and send raw packets'], ['SYS_CHROOT', 'Lock a program into a folder'], ['MKNOD', 'Make device files'],
  ['SETPCAP', 'Drop rights of its own programs'], ['SETFCAP', 'Give a program file rights'], ['FSETID', 'Keep set-user marks on changed files'], ['AUDIT_WRITE', 'Write to the server’s audit log'],
]
type Rights = 'usual' | 'none' | 'some'

function rightsOf(c: Container): { rights: Rights; keep: string[] } {
  const drop = c.drop_capabilities ?? []
  if (!drop.length) return { rights: 'usual', keep: [] }
  const keep = drop.includes('ALL') ? c.keep_capabilities ?? [] : RIGHTS.map(([k]) => k).filter((k) => !drop.includes(k))
  return { rights: keep.length ? 'some' : 'none', keep }
}

const limitText = (l: { soft: number; hard: number }) => (l.soft === l.hard ? String(l.soft) : `${l.soft}:${l.hard}`)
const limitOK = (v: string) => /^(-1|\d+)(:(-1|\d+))?$/.test(v)

// ContainerEditor sets what few images need of their container. It can take
// rights away from an app and never gives it more than others have (ADR-080).
export function ContainerEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const c = s.spec.container ?? {}
  const had = {
    dir: c.work_dir ?? '', hostname: c.hostname ?? '',
    hosts: Object.entries(c.hosts ?? {}).map(([name, to]) => ({ name, to })),
    limits: Object.entries(c.limits ?? {}).map(([name, l]) => ({ name, value: limitText(l) })),
    locked: !!c.no_new_privileges, ...rightsOf(c),
  }
  const [v, setV] = useState(had)
  const [open, setOpen] = useState(!!s.spec.container)
  const { busy, error, save } = useSave(s, onSaved)
  const set = (change: Partial<typeof had>) => setV((x) => ({ ...x, ...change }))
  const dir = v.dir.trim()
  const dirOK = dir === '' || dir.startsWith('/')
  const hostname = v.hostname.trim()
  const hostnameOK = hostname === '' || (hostname.length <= 63 && nameOK(hostname))
  const hosts = v.hosts.map((h) => ({ name: h.name.trim(), to: h.to.trim() }))
  const hostsOK = hosts.every((h, i) => nameOK(h.name) && (h.to === HOST_GATEWAY || addressOK(h.to)) && hosts.findIndex((o) => o.name === h.name) === i)
  const limitsOK = v.limits.every((l) => limitOK(l.value.trim()))
  const free = LIMITS.filter(([k]) => !v.limits.some((l) => l.name === k))
  const rightsOK = v.rights !== 'some' || v.keep.length > 0
  const container = (): Container => ({
    work_dir: dir || undefined, hostname: hostname || undefined,
    hosts: hosts.length ? Object.fromEntries(hosts.map((h) => [h.name, h.to])) : undefined,
    limits: v.limits.length ? Object.fromEntries(v.limits.map((l) => {
      const [soft, hard = soft] = l.value.trim().split(':')
      return [l.name, { soft: Number(soft), hard: Number(hard) }]
    })) : undefined,
    no_new_privileges: v.locked || undefined,
    ...(v.rights !== 'usual' && { drop_capabilities: ['ALL'], keep_capabilities: v.rights === 'some' ? v.keep : undefined }),
  })
  const sorted = (x: typeof had) => JSON.stringify({ ...x, keep: x.rights === 'some' ? [...x.keep].sort() : [] })
  if (!open) {
    return (
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <Button size="sm" onClick={() => setOpen(true)}>Show container settings</Button>
        <span className="text-xs text-zinc-500">Working folder, hostname, extra hosts, ulimits, capabilities</span>
      </div>
    )
  }
  const named = (label: string, key: string) => <>{label} <code className="text-[11px] text-zinc-500">{key}</code></>
  const remove = (label: string, onClick: () => void) => <Button size="sm" variant="ghost" type="button" aria-label={label} onClick={onClick}>Remove</Button>
  return (
    <SettingForm s={s} label="Container settings" changed={sorted(v) !== sorted(had)} valid={dirOK && hostnameOK && hostsOK && limitsOK && rightsOK} busy={busy} error={error}
      onReset={() => { setV(had); if (!s.spec.container) setOpen(false) }} onSave={() => save({ container: container() })}>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={named('Folder it starts in', 'working_dir')}><Input mono value={v.dir} onChange={(e) => set({ dir: e.target.value })} placeholder="the image’s own folder" aria-invalid={!dirOK} />
          {!dirOK && <span className="mt-1 block text-xs text-rose-300">Starts with /, such as /app</span>}</Field>
        <Field label="Hostname" hint={`What the app sees as its own name. Other apps still reach it as ${s.name}.`}><Input mono value={v.hostname} onChange={(e) => set({ hostname: e.target.value })} placeholder="set automatically" aria-invalid={!hostnameOK} />
          {!hostnameOK && <span className="mt-1 block text-xs text-rose-300">Letters, digits, dashes and dots</span>}</Field>
      </div>
      <div className="space-y-2">
        <div className="text-xs text-zinc-400">{named('Extra hosts', 'extra_hosts')}<span className="block text-zinc-500">Names only this app knows, and where each leads.</span></div>
        {v.hosts.map((h, i) => {
          const change = (x: Partial<typeof h>) => set({ hosts: v.hosts.map((o, j) => (j === i ? { ...o, ...x } : o)) })
          const own = h.to === HOST_GATEWAY
          return (
            <div key={i} className="grid grid-cols-[1fr_auto] items-center gap-2 rounded-lg border border-line p-2 sm:grid-cols-[1fr_8.25rem_7rem_auto] sm:border-0 sm:p-0">
              <span className="col-start-1 row-start-1"><Input mono value={h.name} aria-label={`Name ${i + 1}`} placeholder="host.docker.internal" onChange={(e) => change({ name: e.target.value })} aria-invalid={h.name !== '' && !nameOK(h.name.trim())} /></span>
              <span className="col-start-2 row-start-1 sm:col-start-4">{remove(`Remove ${h.name || 'this name'}`, () => set({ hosts: v.hosts.filter((_, j) => j !== i) }))}</span>
              <select value={own ? 'server' : 'address'} aria-label={`Where ${h.name || `name ${i + 1}`} leads`} onChange={(e) => change({ to: e.target.value === 'server' ? HOST_GATEWAY : '' })}
                className={`h-8 rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none ${own ? 'col-span-2' : 'col-span-2 sm:col-span-1'}`}>
                <option value="server">to its server</option>
                <option value="address">to an address</option>
              </select>
              {!own && <span className="col-span-2 sm:col-span-1"><Input mono value={h.to} aria-label={`Address of ${h.name || `name ${i + 1}`}`} placeholder="10.0.0.5" onChange={(e) => change({ to: e.target.value })} aria-invalid={h.to !== '' && !addressOK(h.to.trim())} /></span>}
            </div>
          )
        })}
        <Button size="sm" variant="ghost" type="button" onClick={() => set({ hosts: [...v.hosts, { name: '', to: HOST_GATEWAY }] })}><Icon name="plus" className="size-3.5" /> Add a host</Button>
      </div>
      <div className="space-y-2">
        <div className="text-xs text-zinc-400">{named('Process limits', 'ulimits')}<span className="block text-zinc-500">The most each of its programs may use; -1 is unlimited. Not the same as <a href="#memory-and-cpu" className="underline hover:text-zinc-200">memory and CPU</a>.</span></div>
        {v.limits.map((l, i) => {
          const change = (x: Partial<typeof l>) => set({ limits: v.limits.map((o, j) => (j === i ? { ...o, ...x } : o)) })
          return (
            <div key={l.name} className="grid grid-cols-[1fr_7rem_auto] items-center gap-2 sm:grid-cols-[1fr_10rem_auto]">
              <select value={l.name} aria-label={`Limit ${i + 1}`} onChange={(e) => change({ name: e.target.value })} className="h-8 min-w-0 rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none">
                {LIMITS.filter(([k]) => k === l.name || free.some(([f]) => f === k)).map(([k, title]) => <option key={k} value={k}>{title} ({k})</option>)}
              </select>
              <Input mono value={l.value} aria-label={`Most of ${LIMITS.find(([k]) => k === l.name)?.[1]}`} placeholder="65536" onChange={(e) => change({ value: e.target.value.replace(/[^\d:-]/g, '') })} aria-invalid={l.value !== '' && !limitOK(l.value.trim())} />
              {remove(`Remove the limit ${l.name}`, () => set({ limits: v.limits.filter((_, j) => j !== i) }))}
            </div>
          )
        })}
        {free.length > 0 && <Button size="sm" variant="ghost" type="button" onClick={() => set({ limits: [...v.limits, { name: free[0][0], value: '' }] })}><Icon name="plus" className="size-3.5" /> Add a limit</Button>}
      </div>
      <Field label={named('Special rights', 'cap_drop, cap_add')} hint={v.rights === 'usual' ? undefined : 'If a right is missing, the app may not start, or one part of it may fail.'}>
        <select value={v.rights} onChange={(e) => set({ rights: e.target.value as Rights })} className="h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none">
          <option value="usual">The usual ones of a container</option>
          <option value="none">None (cap_drop: ALL)</option>
          <option value="some">Only those I tick (cap_drop: ALL, with cap_add)</option>
        </select>
      </Field>
      {v.rights === 'some' && (
        <div className="grid gap-1.5 sm:grid-cols-2">
          {RIGHTS.map(([k, text]) => (
            <label key={k} className="flex cursor-pointer items-start gap-2 text-xs text-zinc-400">
              <input type="checkbox" className="mt-0.5 size-3.5" checked={v.keep.includes(k)} onChange={(e) => set({ keep: e.target.checked ? [...v.keep, k] : v.keep.filter((x) => x !== k) })} />
              <span><span className="block font-mono text-zinc-200">{k}</span>{text}</span>
            </label>
          ))}
        </div>
      )}
      <label className="flex items-start gap-2 text-zinc-300">
        <Switch className="mt-1" checked={v.locked} onChange={(e) => set({ locked: e.target.checked })} />
        <span>{named('Its programs cannot gain more rights', 'no-new-privileges')}<span className="block text-xs text-zinc-500">Tools such as sudo stop working in it. Safer for an app that does not need them.</span></span>
      </label>
    </SettingForm>
  )
}

// folderName is a volume's name for a folder: the service's, with the
// folder's last part when it has several.
export function folderName(service: string, path: string, taken: string[]): string {
  const last = (path.split('/').filter(Boolean).at(-1) ?? 'data').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '') || 'data'
  const base = `${service}-${last}`
  for (let i = 1; ; i++) {
    const name = i === 1 ? base : `${base}-${i}`
    if (!taken.includes(name)) return name
  }
}

// cleanFolder is a typed folder without a trailing slash, or '' if it is not
// one that can be kept.
export const cleanFolder = (v: string) => {
  const p = v.trim().replace(/\/+$/, '')
  return /^(\/[^/\s]+)+$/.test(p) && !p.split('/').some((x) => x === '.' || x === '..') ? p : ''
}

// StorageEditor keeps folders of a service when its container is replaced.
// Services of one environment with a volume of the same name use the same
// files (ADR-077).
export function StorageEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const volumes = s.spec.volumes ?? []
  const [adding, setAdding] = useState(false)
  const [path, setPath] = useState('')
  const [removing, setRemoving] = useState('')
  const [from, setFrom] = useState('')
  const { busy, error, save } = useSave(s, onSaved)
  const all = useResource(s.database ? ['services', 'none'] : ['services'], () => (s.database ? Promise.resolve([]) : api.services()), { again: `${s.id} ${s.deploy.number}` }).data ?? []
  const others = all.filter((o) => o.id !== s.id && o.project === s.project && o.environment === s.environment && !o.database)
  const sharing = (volume: string) => others.filter((o) => o.spec.volumes?.some((v) => v.name === volume)).map((o) => o.name)
  const shareable = others.flatMap((o) => (o.spec.volumes ?? []).map((v) => ({ service: o.name, path: v.path, name: v.name })))
    .filter((v, i, list) => !volumes.some((x) => x.name === v.name) && list.findIndex((x) => x.name === v.name) === i)
  const folder = cleanFolder(path)
  const taken = volumes.some((v) => v.path === folder)
  const add = async () => {
    if (await save({ volumes: [...volumes, { name: from || folderName(s.name, folder, volumes.map((v) => v.name)), path: folder }] })) {
      setAdding(false)
      setPath('')
      setFrom('')
    }
  }
  return (
    <div className="space-y-3">
      <div className="overflow-hidden rounded-xl border border-line text-sm">
        {volumes.length === 0 && (
          <p className="border-b border-line px-4 py-3 text-zinc-400 last:border-b-0">Nothing is kept: files this app writes are lost at the next deploy.</p>
        )}
        {volumes.map((v) => (
          <div key={v.path} className="border-b border-line px-4 py-2.5 last:border-b-0">
            <div className="flex items-center justify-between gap-3">
              <span className="min-w-0">
                <span className="block break-all font-mono text-xs text-zinc-200">{v.path}{v.read_only && <span className="text-zinc-500"> (read-only)</span>}</span>
                <span className="block break-all text-xs text-zinc-500">volume {v.name}{sharing(v.name).length > 0 && <>, shared with <span className="text-zinc-300">{sharing(v.name).join(', ')}</span></>}</span>
              </span>
              {canEdit && removing !== v.path && <Button size="sm" variant="ghost" aria-label={`Stop keeping ${v.path}`} onClick={() => setRemoving(v.path)}>Remove</Button>}
            </div>
            {removing === v.path && (
              <div className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2 text-xs text-zinc-300">
                <span className="min-w-0 flex-1 basis-56">The app starts again with an empty {v.path}. The files stay on the server{folderName(s.name, v.path, []) === v.name ? ', and are back if you keep the same folder again' : ` in the volume ${v.name}`}.</span>
                <span className="flex gap-1.5">
                  <Button size="sm" variant="danger" busy={busy} onClick={async () => { if (await save({ volumes: volumes.filter((x) => x.path !== v.path) })) setRemoving('') }}>Yes, remove</Button>
                  <Button size="sm" variant="ghost" disabled={busy} onClick={() => setRemoving('')}>Cancel</Button>
                </span>
              </div>
            )}
          </div>
        ))}
        {canEdit && adding && (
          <form aria-label="Keep a folder" className="space-y-3 px-4 py-3" onSubmit={(e) => { e.preventDefault(); if (folder && !taken && !busy) void add() }}>
            <Field label="Folder inside the app" hint="The image’s documentation names it, such as /data or /var/lib/app.">
              <Input mono autoFocus value={path} onChange={(e) => setPath(e.target.value)} placeholder="/data" />
            </Field>
            {shareable.length > 0 && (
              <Field label="Files" hint={from ? 'Both apps see and change the same files. They run on the same server.' : undefined}>
                <select value={from} onChange={(e) => setFrom(e.target.value)} className="h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none">
                  <option value="">A new folder of its own</option>
                  {shareable.map((v) => <option key={v.name} value={v.name}>The same as {v.path} of {v.service}</option>)}
                </select>
              </Field>
            )}
            <p className="text-xs text-amber-300">Files the app has already saved there are lost when it deploys. If you need them, copy them out first.</p>
            {taken && <p className="text-xs text-amber-300">It is kept already.</p>}
            <div className="flex justify-end gap-1.5">
              <Button size="sm" variant="ghost" disabled={busy} onClick={() => { setAdding(false); setPath(''); setFrom('') }}>Cancel</Button>
              <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!folder || taken}>{saveText(s)}</Button>
            </div>
          </form>
        )}
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {canEdit && !adding && (s.autoscale || s.replicas > 1
        ? <p className="text-xs text-zinc-500">An app with several replicas cannot keep folders: each runs on its own server.</p>
        : <Button size="sm" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Keep a folder</Button>)}
    </div>
  )
}

// PortsEditor opens ports of the server for what is not a website.
export function PortsEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const ports = s.spec.ports ?? []
  const [adding, setAdding] = useState(false)
  const [host, setHost] = useState('')
  const [container, setContainer] = useState('')
  const [protocol, setProtocol] = useState('tcp')
  const { busy, error, save } = useSave(s, onSaved)
  const valid = portOK(host) && portOK(container || host)
  const add = async () => {
    if (await save({ ports: [...ports, { host_port: Number(host), container_port: Number(container || host), protocol }] })) {
      setAdding(false)
      setHost('')
      setContainer('')
    }
  }
  return (
    <div className="space-y-2">
      {ports.map((p, i) => (
        <div key={i} className="flex items-center justify-between gap-2">
          <span className="min-w-0">
            <span className="block font-mono text-xs">{p.host_ip ? `${p.host_ip}:` : ''}{p.host_port} → {p.container_port} {p.protocol ?? 'tcp'}</span>
            {!p.host_ip && <span className="block text-xs text-amber-300">Open to anyone who can reach the server</span>}
          </span>
          <Button size="sm" variant="ghost" busy={busy} aria-label={`Close port ${p.host_port}`} onClick={() => save({ ports: ports.filter((_, j) => j !== i) })}>Close</Button>
        </div>
      ))}
      {adding ? (
        <form aria-label="Open a port" className="space-y-3" onSubmit={(e) => { e.preventDefault(); if (valid && !busy) void add() }}>
          <div className="grid grid-cols-3 gap-2">
            <Field label="Server port"><Input mono autoFocus value={host} onChange={(e) => setHost(digits(e.target.value))} placeholder="25565" inputMode="numeric" /></Field>
            <Field label="App port"><Input mono value={container} onChange={(e) => setContainer(digits(e.target.value))} placeholder={host || 'same'} inputMode="numeric" /></Field>
            <Field label="Type">
              <select value={protocol} onChange={(e) => setProtocol(e.target.value)} className="h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none">
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
              </select>
            </Field>
          </div>
          <p className="text-xs text-zinc-500">Anyone who can reach the server can connect to it. For a website, use a domain instead.</p>
          <div className="flex justify-end gap-1.5">
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => setAdding(false)}>Cancel</Button>
            <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>{saveText(s)}</Button>
          </div>
        </form>
      ) : (
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs text-zinc-500">{ports.length ? '' : 'None'}</span>
          <Button size="sm" variant="ghost" onClick={() => setAdding(true)}>Open a port</Button>
        </div>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

// variablesOf is a service's variables without the contents of its config
// files, which are kept among them but are not the app's.
export function variablesOf(s: Service): { env: Record<string, string>; secrets: string[] } {
  const files = (s.spec.files ?? []).map((f) => f.variable)
  return {
    env: Object.fromEntries(Object.entries(s.spec.env ?? {}).filter(([k]) => !files.includes(k))),
    secrets: (s.secret_keys ?? []).filter((k) => !files.includes(k)),
  }
}

// Typed is the file being written: at is its path, '' for a new one, and was
// and hidden are its content and whether it was a secret when it was opened.
type Typed = { at: string; path: string; content: string; secret: boolean; was: string; hidden: boolean }
const typedIn = (f: Typed | null) => !!f && (f.at ? f.content !== f.was || f.secret !== f.hidden : !!(f.path || f.content))

// FilesEditor writes text files into a service's container.
export function FilesEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const files = [...(s.spec.files ?? [])].sort((a, b) => a.path.localeCompare(b.path))
  const contentOf = (variable: string) => s.spec.env?.[variable]
  const isSecret = (variable: string) => !!s.secret_keys?.includes(variable)
  const [file, setFile] = useDraft<Typed | null>(`file:${s.id}`, {
    at: servicePath(s.project, s.environment, s.name), what: `a file of ${s.name}`, typed: typedIn,
  }, () => null)
  const open = file?.at
  const edit = (path: string) => {
    const hidden = isSecret(path && files.find((f) => f.path === path)!.variable)
    const was = (path && contentOf(files.find((f) => f.path === path)!.variable)) || ''
    setFile({ at: path, path, content: was, secret: hidden, was, hidden })
    setRemoving('')
  }
  const gone = !!open && !files.some((f) => f.path === open)
  const [removing, setRemoving] = useState('')
  const { busy, error, run } = useRun(onSaved)
  const form = (className: string, note = '') => file && (
    <FileForm saveLabel={saveText(s)} service={s.name} className={className} file={file} note={note} taken={open ? [] : files.map((f) => f.path)} busy={busy}
      onChange={(patch) => setFile({ ...file, ...patch })} onCancel={() => setFile(null)}
      onSave={async (f) => { if (await run(() => api.setFile(s.project, s.environment, s.name, f))) setFile(null) }} />
  )
  return (
    <div className="space-y-3">
      <div className="overflow-hidden rounded-xl border border-line text-sm empty:hidden">
        {files.map((f) => {
          const secret = isSecret(f.variable)
          const content = contentOf(f.variable)
          return (
            <div key={f.path} className="border-b border-line px-4 py-2.5 last:border-b-0">
              <div className="flex items-center justify-between gap-3">
                <span className="min-w-0">
                  <span className="block break-all font-mono text-xs text-zinc-200">{f.path}</span>
                  <span className={`block text-xs ${!secret && content === undefined ? 'text-amber-300' : 'text-zinc-500'}`}>
                    {secret ? 'secret' : content === undefined ? 'has no content yet: the app cannot start without it' : lines(content)}
                  </span>
                </span>
                {canEdit && open !== f.path && removing !== f.path && (
                  <span className="flex shrink-0 gap-1">
                    <Button size="sm" variant="ghost" disabled={typedIn(file)} aria-label={`${secret ? 'Replace' : 'Edit'} ${f.path}`} onClick={() => edit(f.path)}>{secret ? 'Replace' : 'Edit'}</Button>
                    <Button size="sm" variant="ghost" disabled={typedIn(file)} aria-label={`Remove ${f.path}`} onClick={() => { setRemoving(f.path); setFile(null) }}>Remove</Button>
                  </span>
                )}
              </div>
              {!canEdit && content !== undefined && <pre className="mt-2 max-h-72 overflow-auto rounded-lg border border-line bg-canvas p-2.5 font-mono text-xs text-zinc-300">{content}</pre>}
              {removing === f.path && (
                <div className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2 text-xs text-zinc-300">
                  <span className="min-w-0 flex-1 basis-56">The app is deployed without your file. If its image has one at this path, the app uses that.{secret ? ' Keep your own copy of the content: it is deleted here.' : ''}</span>
                  <span className="flex gap-1.5">
                    <Button size="sm" variant="danger" busy={busy} onClick={async () => { if (await run(() => api.removeFile(s.project, s.environment, s.name, f.path))) setRemoving('') }}>{s.review_changes ? 'Remove' : 'Remove and deploy'}</Button>
                    <Button size="sm" variant="ghost" disabled={busy} onClick={() => setRemoving('')}>Cancel</Button>
                  </span>
                </div>
              )}
              {open === f.path && form('mt-3', (content ?? '') === file!.was ? '' : 'Somebody else changed this file while it was open here. Saving replaces that with yours; Cancel shows theirs.')}
            </div>
          )
        })}
        {(open === '' || gone) && form('px-4 py-3', gone ? `Somebody else removed ${open} while it was open here. Saving brings it back.` : '')}
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {canEdit && open !== '' && <Button size="sm" disabled={typedIn(file)} onClick={() => edit('')}><Icon name="plus" className="size-3.5" /> Add a file</Button>}
    </div>
  )
}

const lines = (text: string) => {
  const n = text === '' ? 0 : text.replace(/\n$/, '').split('\n').length
  return n === 0 ? 'empty' : n === 1 ? '1 line' : `${n} lines`
}

function FileForm({ saveLabel, service, file, note, taken, busy, className, onChange, onSave, onCancel }: {
  saveLabel: string
  service: string
  file: Typed
  note: string
  taken: string[]
  busy: boolean
  className: string
  onChange: (patch: Partial<Typed>) => void
  onSave: (file: { path: string; content: string; secret: boolean }) => void
  onCancel: () => void
}) {
  const { at, path: typed, content, secret, was, hidden } = file
  const path = at || (typed.trim().endsWith('/') ? '' : cleanFolder(typed))
  const used = taken.includes(path)
  // A secret's content is not known here, so saving replaces it.
  const changed = !at || hidden || content !== was || secret !== hidden
  const valid = !!path && !used && changed && !(hidden && content === '')
  return (
    <form aria-label={at ? `Edit ${at}` : 'Add a file'} className={`space-y-3 ${className}`}
      onSubmit={(e) => { e.preventDefault(); if (valid && !busy) onSave({ path, content, secret }) }}>
      {!at && (
        <Field label="Path inside the app" hint="Where the app looks for it. If the image has a file there, yours replaces it.">
          <Input mono autoFocus value={typed} onChange={(e) => onChange({ path: e.target.value })} placeholder="/etc/app/config.yml" />
        </Field>
      )}
      <Field label={hidden ? 'New content, replacing all of the current' : 'Content'} hint={<>Can use the variables of this app and others, such as <code className="font-mono">{`\${{${service}.KEY}}`}</code>.</>}>
        <Editor value={content} onChange={(content) => onChange({ content })} autoFocus={!!at} language={languageOf(path)} aria-label={hidden ? 'New content' : 'Content'}
          className="h-64 w-full resize-y rounded-lg border border-line bg-canvas text-xs leading-5 text-zinc-100 focus-within:border-accent" />
      </Field>
      <label className="flex items-start gap-2 text-xs text-zinc-300">
        <Switch checked={secret} onChange={(e) => onChange({ secret: e.target.checked })} className="mt-0.5" />
        <span>It holds a password or key<span className="block text-zinc-500">The content is hidden once saved, and left out of copies of this environment.</span></span>
      </label>
      {used && <p className="text-xs text-amber-300">This app has that file already.</p>}
      {note && <p role="status" className="text-xs text-amber-300">{note}</p>}
      <div className="flex justify-end gap-1.5">
        <Button size="sm" variant="ghost" disabled={busy} onClick={onCancel}>Cancel</Button>
        <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>{saveLabel}</Button>
      </div>
    </form>
  )
}
