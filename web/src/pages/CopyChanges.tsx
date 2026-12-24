import { useState, type FormEvent } from 'react'
import { api, APIError, PRODUCTION, type ChangesCopied, type Comparison, type Difference, type HeldChange, type Project, type Service } from '../api'
import { plural } from '../cluster'
import { useResource } from '../live'
import { Button, ErrorNote, Icon, Input, Loading, Modal, toast } from '../ui'
import { ChangeText, listed, Scroll, Tile } from './Changes'

// Copying changes from one environment to another: what differs, and picking
// what to take along. See docs/adr/0066-copying-changes.md.

const keyOf = (d: Difference) => (d.shared ? '$shared' : d.name)
const titleOf = (d: Difference) => (d.shared ? 'Shared variables' : d.name)
const id = (d: Difference, what: string) => `${keyOf(d)} ${what}`
// What only the target has is taken away one by one, never with the rest.
const usual = (d: Difference) => d.changes.filter((c) => c.action !== 'remove')

export function CopyChanges({ project, current, services, onClose, onCopied }: {
  project: Project
  current: string
  services: Service[]
  onClose: () => void
  onCopied: (from: string, to: string, review: boolean) => void
}) {
  const envs = (project.environments ?? []).filter((e) => !e.preview).map((e) => e.name)
  const other = envs.find((e) => e !== PRODUCTION) ?? ''
  const [from, setFrom] = useState(current !== PRODUCTION && envs.includes(current) ? current : other)
  const [to, setTo] = useState(PRODUCTION)
  const turn = (a: string, b: string) => {
    setFrom(a)
    setTo(b)
  }
  const select = (label: string, value: string, set: (v: string) => void) => (
    <select aria-label={label} value={value} onChange={(e) => set(e.target.value)}
      className="h-9 min-w-0 flex-1 rounded-lg border border-line-strong bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none">
      {envs.map((e) => <option key={e}>{e}</option>)}
    </select>
  )
  const [done, setDone] = useState<ChangesCopied | null>(null)
  if (done) {
    const go = () => onCopied(from, to, done.waiting)
    return (
      <Modal title={`Copied to ${to}`} onClose={go}>
        <div className="space-y-4">
          <p className="text-sm text-zinc-300">
            {done.new.length > 0 && <>{listed(done.new, 5)} {done.new.length === 1 ? 'is' : 'are'} starting in {to}. </>}
            {done.count > 0 && (done.waiting ? `${plural(done.count, 'change')} ${done.count === 1 ? 'waits' : 'wait'} for your review.` : `${plural(done.count, 'change')} deployed.`)}
          </p>
          <ul className="space-y-2 text-sm text-zinc-300 empty:hidden">
            {(done.notes ?? []).map((n) => <li key={n} className="flex gap-2.5"><span aria-hidden className="mt-2 size-1 shrink-0 rounded-full bg-zinc-500" />{n}.</li>)}
          </ul>
          <div className="flex justify-end"><Button variant="accent" data-autofocus onClick={go}>{done.waiting ? `Review ${plural(done.count, 'change')}` : `Open ${to}`}</Button></div>
        </div>
      </Modal>
    )
  }
  return (
    <Modal title="Copy changes" wide onClose={onClose}>
      <div className="space-y-4">
        <div className="flex items-center gap-2">
          {select('From', from, (v) => turn(v, v === to ? from : to))}
          <button type="button" aria-label="Swap them" title="Swap them" onClick={() => turn(to, from)} className="grid size-9 shrink-0 place-items-center rounded-lg text-zinc-400 hover:bg-hover hover:text-zinc-100">→</button>
          {select('To', to, (v) => turn(v === from ? to : from, v))}
        </div>
        <Differences key={`${from} ${to}`} project={project.name} from={from} to={to} services={services}
          review={!!project.environments?.find((e) => e.name === to)?.review_changes} onClose={onClose}
          onDone={(out) => {
            if (out.notes?.length || (out.new.length && out.count)) return setDone(out)
            if (!out.waiting) toast(out.count ? `Copied to ${to}, and deploying` : `Added ${listed(out.new)} to ${to}`)
            onCopied(from, to, out.waiting)
          }} />
      </div>
    </Modal>
  )
}

function Differences({ project, from, to, services, review, onClose, onDone }: {
  project: string
  from: string
  to: string
  services: Service[]
  review: boolean
  onClose: () => void
  onDone: (out: ChangesCopied) => void
}) {
  const res = useResource(['compare', project, from, to], () => api.compare(project, from, to))
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const cmp = res.data
  if (!cmp) return res.error ? <ErrorNote>{res.error}</ErrorNote> : <Loading rows={3} />

  const differ = cmp.services.filter((d) => d.status !== 'extra')
  const extra = cmp.services.filter((d) => d.status === 'extra').map((d) => d.name)
  const waiting = services.filter((s) => s.environment === from && s.held).map((s) => s.name)
  const req = request(cmp, picked, secrets)
  const count = req.changes.length + req.new.length + req.secrets.filter((x) => !req.new.includes(x.service ?? '')).length

  const toggle = (ids: string[], on: boolean) => setPicked((was) => {
    const next = new Set(was)
    for (const i of ids) if (on) next.add(i); else next.delete(i)
    return next
  })
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || !count) return
    setBusy(true)
    setError('')
    try {
      onDone(await api.copyChanges(project, to, req))
    } catch (err) {
      setError(err instanceof APIError && err.status === 409 ? 'Something changed while you were looking. This is how it is now: check it once more.' : err instanceof Error ? err.message : String(err))
      setBusy(false)
      res.reload()
    }
  }
  const emptySecrets = differ.flatMap((d) => (d.status === 'new' && !picked.has(id(d, 'new')) ? [] : (d.secrets ?? []).filter((k) => !secrets[id(d, k)])))
  const removed = differ.flatMap((d) => d.changes.filter((c) => c.action === 'remove' && picked.has(id(d, c.id))).map((c) => c.name))
  const changes = count - req.new.length
  const action = [req.new.length > 0 && `${review || !changes ? 'Start' : 'start'} ${listed(req.new, 2)}`, changes > 0 && `${req.new.length && review ? 'copy' : review ? 'Copy' : 'Deploy'} ${plural(changes, 'change')}`]
  const only = extra.length > 0 && <p className="text-xs text-zinc-500">Only in {to}, and left alone: <span className="text-zinc-300">{listed(extra, 9)}</span></p>
  const left = waiting.length > 0 && <p className="text-xs text-amber-300">{listed(waiting)} in {from} {waiting.length === 1 ? 'has' : 'have'} changes that are not deployed yet. They are not compared.</p>

  if (differ.length === 0) {
    return (
      <div className="space-y-4">
        <div className="flex items-center gap-2.5 rounded-xl border border-line px-4 py-5 text-sm text-zinc-300">
          <Icon name="check" className="size-4 shrink-0 text-emerald-300" />{to} has everything {from} has.
        </div>
        {only}
        {left}
        <div className="flex justify-end"><Button onClick={onClose}>Close</Button></div>
      </div>
    )
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <p className="text-sm text-zinc-400">
        Pick what {to} gets from {from}. {review ? 'Changes wait there for your review. A new service starts as soon as you copy it.' : 'It deploys as soon as you copy it.'}
      </p>
      <Scroll tall>
        {differ.map((d) => (
          <Section key={keyOf(d)} d={d} to={to} service={services.find((s) => s.name === d.name && s.environment === from)}
            from={from} picked={picked} secrets={secrets} onToggle={toggle} onSecret={(k, v) => setSecrets((was) => ({ ...was, [k]: v }))} />
        ))}
      </Scroll>
      {only}
      {left}
      {count > 0 && emptySecrets.length > 0 && <p className="text-xs text-amber-300">Still without a value in {to}: {listed(emptySecrets)}. You can set {emptySecrets.length === 1 ? 'it' : 'them'} later.</p>}
      {removed.length > 0 && <p className="text-xs text-rose-300">{review ? 'Will remove' : 'Removes'} {listed(removed)} from {to}.</p>}
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex items-center justify-end gap-2">
        <Button variant="ghost" onClick={onClose}>Cancel</Button>
        <Button variant="accent" type="submit" busy={busy} disabled={!count}>{(review ? action : [...action].reverse()).filter(Boolean).join(', ') || 'Copy'}</Button>
      </div>
    </form>
  )
}

// request is what the ticks and the values typed ask for.
function request(cmp: Comparison, picked: Set<string>, secrets: Record<string, string>) {
  const out = { from: cmp.from, revision: cmp.revision, changes: [] as { service?: string; shared?: boolean; change: string }[], new: [] as string[], secrets: [] as { service?: string; shared?: boolean; name: string; value: string }[] }
  for (const d of cmp.services) {
    const of = d.shared ? { shared: true } : { service: d.name }
    if (d.status === 'new' && picked.has(id(d, 'new'))) out.new.push(d.name)
    for (const c of d.changes) if (picked.has(id(d, c.id))) out.changes.push({ ...of, change: c.id })
    if (d.status === 'new' && !picked.has(id(d, 'new'))) continue
    for (const k of d.secrets ?? []) if (secrets[id(d, k)]) out.secrets.push({ ...of, name: k, value: secrets[id(d, k)] })
  }
  return out
}

function Section({ d, from, to, service, picked, secrets, onToggle, onSecret }: {
  d: Difference
  from: string
  to: string
  service?: Service
  picked: Set<string>
  secrets: Record<string, string>
  onToggle: (ids: string[], on: boolean) => void
  onSecret: (id: string, value: string) => void
}) {
  const fresh = d.status === 'new'
  const all = fresh ? [id(d, 'new')] : usual(d).map((c) => id(d, c.id))
  const on = all.filter((i) => picked.has(i)).length
  const box = 'mt-0.5 shrink-0 accent-[var(--color-accent)]'
  const missing = fresh && !on ? [] : d.secrets ?? []
  return (
    <section aria-label={titleOf(d)} className="overflow-clip rounded-xl border border-line">
      <label className={`sticky top-0 z-10 flex items-center gap-2.5 bg-sunken px-3.5 py-2.5 text-sm ${all.length ? 'cursor-pointer' : ''}`}>
        {all.length > 0 && (
          <input type="checkbox" className="shrink-0 accent-[var(--color-accent)]" aria-label={fresh ? `Add ${d.name} to ${to}` : `Everything new in ${titleOf(d)}`}
            checked={on === all.length} ref={(el) => { if (el) el.indeterminate = on > 0 && on < all.length }} onChange={(e) => onToggle(all, e.target.checked)} />
        )}
        <Tile service={d.shared ? undefined : service} />
        <span className="min-w-0 flex-1 truncate font-medium">{titleOf(d)}</span>
        <span className="shrink-0 text-xs text-zinc-500">{fresh ? <span className="text-emerald-300">not in {to} yet</span> : d.changes.length > 0 && plural(d.changes.length, 'difference')}</span>
      </label>
      <ul className="divide-y divide-line border-t border-line empty:hidden">
        {d.changes.map((c) => <Row key={c.id} c={c} from={from} to={to} box={box} on={picked.has(id(d, c.id))} onToggle={(v) => onToggle([id(d, c.id)], v)} />)}
        {fresh && on > 0 && (
          <li className="space-y-0.5 px-3.5 py-2 text-xs text-zinc-400">
            <p>{service?.git ? 'Builds from its code, then starts' : service?.database ? 'Starts empty, with its own passwords,' : <>Starts <span className="break-all font-mono text-zinc-200">{service?.spec.image}</span></>} as soon as you copy it.</p>
            {(d.along ?? []).length > 0 && <p>Brings the shared {d.along!.length === 1 ? 'variable' : 'variables'} <span className="font-mono text-zinc-200">{listed(d.along!, 9)}</span> along.</p>}
            {(d.needs ?? []).filter((n) => !picked.has(`${n} new`)).map((n) => <p key={n} className="text-amber-300">It uses {n}, which is not in {to} either. Pick that too.</p>)}
          </li>
        )}
        {missing.map((k) => (
          <li key={k} className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5 px-3.5 py-2 text-xs">
            <Icon name="lock" className="size-3.5 shrink-0 text-amber-300/80" />
            <span className="min-w-0 flex-1">
              <span className="block break-all font-mono text-zinc-100">{k}</span>
              <span className="text-zinc-500">Its value in {from} is not copied. Empty: set it later.</span>
            </span>
            <Input type="password" autoComplete="new-password" aria-label={`Value of ${k} in ${to}`} placeholder={`${to}’s value`} className="w-44 max-sm:w-full" value={secrets[id(d, k)] ?? ''} onChange={(e) => onSecret(id(d, k), e.target.value)} />
          </li>
        ))}
        {(d.notes ?? []).map((n) => <li key={n} className="px-3.5 py-2 text-xs text-zinc-500">{n[0].toUpperCase() + n.slice(1)}.</li>)}
      </ul>
    </section>
  )
}

function Row({ c, from, to, box, on, onToggle }: { c: HeldChange; from: string; to: string; box: string; on: boolean; onToggle: (on: boolean) => void }) {
  return (
    <li>
      <label className="flex cursor-pointer items-start gap-2.5 px-3.5 py-2 text-xs hover:bg-hover/50">
        <input type="checkbox" className={box} checked={on} onChange={(e) => onToggle(e.target.checked)} aria-label={`${c.name}, ${c.action}`} />
        <ChangeText c={c} offered warning={c.action !== 'remove' && c.kind !== 'setting' && new RegExp(`\\b${from}\\b`).test(c.to ?? '') ? `Mentions ${from}` : undefined} />
        {c.action === 'remove' && <span className="shrink-0 text-zinc-500">only in {to}</span>}
      </label>
    </li>
  )
}
