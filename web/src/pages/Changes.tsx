import { useEffect, useRef, useState, type ReactNode } from 'react'
import { api, APIError, type HeldChange, type HeldChanges, type HeldService, type Service } from '../api'
import { plural } from '../cluster'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { Button, Card, Confirm, ErrorNote, Field, Icon, Input, Loading, Modal, Time, toast } from '../ui'

// Changes that wait: the bar that says so, and the review that deploys them
// together. See docs/adr/0065-reviewing-changes.md.

export const listed = (names: string[], most = 3) => {
  if (names.length > most) return `${names.slice(0, most - 1).join(', ')} and ${names.length - most + 1} more`
  return names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}
const nameOf = (s: HeldService) => (s.shared ? 'the shared variables' : s.name)

// openReview opens the review of an environment, once its page is there.
let wanted = { at: '', message: '' }
export function openReview(project: string, env: string, message = '') {
  wanted = { at: `${project}/${env}`, message }
  window.dispatchEvent(new Event('slipway:review'))
}

export function ChangesBar({ project, env, services, onChanged }: { project: string; env: string; services: Service[]; onChanged: () => void }) {
  const res = useResource(['changes', project, env], () => api.changes(project, env))
  const [open, setOpen] = useState(false)
  // message is what the review starts with as what it is for.
  const [message, setMessage] = useState('')
  useEffect(() => {
    const on = () => {
      if (wanted.at !== `${project}/${env}`) return
      setMessage(wanted.message)
      wanted = { at: '', message: '' }
      setOpen(true)
    }
    on()
    window.addEventListener('slipway:review', on)
    return () => window.removeEventListener('slipway:review', on)
  }, [project, env])
  const held = res.data
  if (!open && !held?.count) return null
  return (
    <>
      {!!held?.count && (
        <div role="status" className="relative z-20 flex shrink-0 items-center gap-3 border-b border-accent/40 bg-accent/10 px-4 py-2 text-sm">
          <span aria-hidden className="size-2 shrink-0 rounded-full bg-accent" />
          <span className="min-w-0 flex-1">
            <span className="font-medium">{plural(held.count, 'change')} not deployed yet</span>
            <span className="text-zinc-400 max-sm:hidden"> in {listed(held.services.map(nameOf))}</span>
          </span>
          <Button size="sm" variant="accent" onClick={() => setOpen(true)}>Review and deploy</Button>
        </div>
      )}
      {open && <Review project={project} env={env} services={services} message={message} onClose={() => { setOpen(false); setMessage('') }} onChanged={() => { res.reload(); onChanged() }} />}
    </>
  )
}

function Review({ project, env, services, message: initial, onClose, onChanged }: { project: string; env: string; services: Service[]; message: string; onClose: () => void; onChanged: () => void }) {
  const res = useResource(['changes-check', project, env], () => api.changes(project, env, true))
  const [message, setMessage] = useState(initial)
  const [busy, setBusy] = useState(false)
  // dropping is the change being discarded, by service and ID.
  const [dropping, setDropping] = useState('')
  const [discarding, setDiscarding] = useState(false)
  const [error, setError] = useState('')
  // It is deployed from here, so it is shown only as it is now.
  const held = res.old ? undefined : res.data
  const blocked = held?.services.some((s) => s.problem)

  const deploy = async () => {
    if (!held) return
    setBusy(true)
    setError('')
    try {
      const out = await api.deployChanges(project, env, held.revision, message.trim())
      const going = (out.effects ?? []).filter((e) => e.deploys || e.builds).map((e) => e.name)
      toast(going.length ? `Deploying ${listed(going)}` : `Saved ${plural(out.count, 'change')}`)
      onChanged()
      onClose()
    } catch (e) {
      setError(e instanceof APIError && e.status === 409 ? 'Something changed while you were looking. This is how it is now: check it once more.' : e instanceof Error ? e.message : String(e))
      setBusy(false)
      res.reload()
    }
  }
  const drop = async (s: HeldService, c: HeldChange) => {
    setDropping(s.name + c.id)
    setError('')
    try {
      const left = await api.discardChanges(project, env, { service: s.shared ? undefined : s.name, shared: s.shared, change: c.id })
      onChanged()
      if (left.count === 0) onClose()
      else res.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setDropping('')
  }

  if (discarding && held) {
    return (
      <Confirm title={`Discard ${plural(held.count, 'change')}?`} danger confirm={`Discard ${plural(held.count, 'change')}`}
        body={`What runs now stays as it is. ${held.count === 1 ? 'The change' : 'The changes'} cannot be brought back.`}
        onConfirm={async () => {
          await api.discardChanges(project, env, {})
          onChanged()
          toast('Changes discarded')
          onClose()
        }} onClose={() => setDiscarding(false)} />
    )
  }
  return (
    <Modal title={`Deploy changes to ${env}`} wide onClose={onClose}>
      {res.error && !held && <ErrorNote>{res.error}</ErrorNote>}
      {!held && !res.error && <Loading rows={3} />}
      {held && (
        <form className="space-y-5" onSubmit={(e) => { e.preventDefault(); if (!busy && !blocked && held.count) void deploy() }}>
          <Scroll>
            {held.services.map((s) => (
              <section key={s.shared ? '$shared' : s.name} aria-label={s.shared ? 'Shared variables' : s.name} className="overflow-hidden rounded-xl border border-line">
                <header className="flex items-center gap-2.5 border-b border-line bg-sunken px-3.5 py-2.5 text-sm">
                  <Tile service={s.shared ? undefined : services.find((x) => x.name === s.name)} />
                  <span className="min-w-0 flex-1 truncate font-medium">{s.shared ? 'Shared variables' : s.name}</span>
                  <span className="shrink-0 text-xs text-zinc-500">{!s.problem && !s.shared && effectOf(held, s.name)}</span>
                </header>
                <ul className="divide-y divide-line">
                  {s.changes.map((c) => <ChangeRow key={c.id} c={c} busy={dropping === s.name + c.id} disabled={busy || !!dropping} onDrop={() => drop(s, c)} />)}
                </ul>
                {s.problem && <p role="alert" className="border-t border-rose-500/25 bg-rose-500/10 px-3.5 py-2 text-xs text-rose-300">Cannot be deployed: {s.problem}</p>}
              </section>
            ))}
          </Scroll>
          <Others held={held} />
          <Field label="What is this for? (optional)">
            <Input value={message} maxLength={200} data-autofocus onChange={(e) => setMessage(e.target.value)} placeholder="Shown in the deploy history" />
          </Field>
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="ghost" disabled={busy} className="-ml-3" onClick={() => setDiscarding(true)}>Discard all</Button>
            <span className="ml-auto flex gap-2">
              <Button variant="ghost" onClick={onClose}>Not now</Button>
              <Button variant="accent" type="submit" busy={busy} disabled={blocked || !held.count}><Icon name="rocket" /> Deploy {plural(held.count, 'change')}</Button>
            </span>
          </div>
        </form>
      )}
    </Modal>
  )
}

// Scroll fades out at the bottom while there is more below.
export function Scroll({ children, tall, full }: { children: ReactNode; tall?: boolean; full?: boolean }) {
  const box = useRef<HTMLDivElement>(null)
  const [more, setMore] = useState(false)
  const measure = () => {
    const el = box.current
    if (el) setMore(el.scrollHeight - el.scrollTop - el.clientHeight > 4)
  }
  useEffect(measure)
  return (
    <div className="relative -mx-6">
      <div ref={box} onScroll={measure} tabIndex={0} aria-label="Changes" className={`${full ? 'max-h-[calc(100dvh-12rem)] border-y border-line py-4 max-sm:max-h-[calc(100dvh-14rem)]' : tall ? 'max-h-[max(40vh,calc(100dvh-25rem))]' : 'max-h-[52vh]'} space-y-3 overflow-y-auto px-6 focus:outline-none`}>{children}</div>
      {more && <div aria-hidden className="pointer-events-none absolute inset-x-0 bottom-0 h-14 bg-linear-to-t from-panel to-transparent" />}
    </div>
  )
}

export function Tile({ service }: { service?: Service }) {
  if (service) return <ServiceTile service={service} size="sm" />
  return <span className="grid size-7 shrink-0 place-items-center rounded-md bg-raised text-zinc-400 ring-1 ring-line"><Icon name="key" className="size-3.5" /></span>
}

// effectOf says what the deploy does to one service.
function effectOf(held: HeldChanges, name: string): string {
  const e = held.effects?.find((x) => x.name === name)
  if (!e) return ''
  if (e.builds) return 'builds, then deploys'
  return e.deploys ? 'deploys again' : 'saved, nothing restarts'
}

// Others are the services without a change of their own that are deployed
// again, because they use a value that changes; and what does not happen.
function Others({ held }: { held: HeldChanges }) {
  const own = new Set(held.services.filter((s) => !s.shared).map((s) => s.name))
  const more = (held.effects ?? []).filter((e) => !own.has(e.name) && (e.deploys || e.builds)).map((e) => e.name)
  const notes = (held.effects ?? []).filter((e) => e.note)
  if (more.length + notes.length === 0) return null
  return (
    <div className="space-y-1 text-xs text-zinc-400">
      {more.length > 0 && <p><span className="text-zinc-200">{listed(more, 9)}</span> {more.length === 1 ? 'uses' : 'use'} a value that changes, so {more.length === 1 ? 'it deploys' : 'they deploy'} again too.</p>}
      {notes.map((e) => <p key={e.name} className="text-amber-300">{e.name}: {e.note}</p>)}
    </div>
  )
}

const signs = { add: ['+', 'text-emerald-300', 'Added'], remove: ['−', 'text-rose-300', 'Removed'], change: ['~', 'text-amber-300', 'Changed'] } as const

// ChangeText says what one change does: its sign, name, and old and new
// value. With offered, it is not made yet, and may never be.
export function ChangeText({ c, offered, warning }: { c: HeldChange; offered?: boolean; warning?: string }) {
  const [sign, tone, label] = signs[c.action]
  const value = (text: string | undefined, className: string) => <span className={`break-all ${className}`}>{(text ?? '').length > 160 ? `${text!.slice(0, 160)}…` : text || 'empty'}</span>
  const same = c.from === c.to
  return (
    <>
      <span title={label} className={`w-3 shrink-0 text-center font-mono text-sm leading-4 ${tone}`}><span aria-hidden>{sign}</span><span className="sr-only">{label}</span></span>
      <div className="min-w-0 flex-1 space-y-0.5">
        <div className="flex items-center gap-1.5 text-zinc-100">
          <span className={c.kind === 'setting' ? '' : 'break-all font-mono'}>{c.name}</span>
          {c.secret && <Icon name="lock" className="size-3 text-amber-300/80" />}
        </div>
        <div className="font-mono text-zinc-400">
          {c.secret ? <span className="font-sans text-zinc-500">{c.action === 'remove' ? 'secret, removed' : c.action === 'add' ? 'new secret' : c.note ? '' : 'new secret value'}</span>
            : c.kind === 'file' ? <span className="font-sans text-zinc-500">{c.action === 'add' ? 'new config file' : c.action === 'remove' ? (offered ? 'config file, would be removed' : 'config file, removed') : 'new content'}</span>
            : c.action === 'change' ? !same && <>{value(c.from, 'text-zinc-500')} <span className="text-zinc-500">→</span> {value(c.to, 'text-zinc-200')}</>
            : c.action === 'add' ? value(c.to, 'text-zinc-200') : <><span className="font-sans text-zinc-500">{offered ? 'would be removed, is ' : 'removed, was '}</span>{value(c.from, 'text-zinc-500')}</>}
        </div>
        {c.note && <div className="text-zinc-500">{c.note}</div>}
        {warning && <div className="text-amber-300">{warning}</div>}
      </div>
    </>
  )
}

function ChangeRow({ c, busy, disabled, onDrop }: { c: HeldChange; busy: boolean; disabled: boolean; onDrop: () => void }) {
  return (
    <li className="group flex items-start gap-2.5 px-3.5 py-2 text-xs">
      <ChangeText c={c} />
      <span className="shrink-0 text-zinc-500 max-sm:hidden" title={c.by}>{c.by ? `${c.by.split('@')[0]}, ` : ''}<Time iso={c.at} /></span>
      <button type="button" aria-label={`Discard the change to ${c.name}`} title="Discard this change" disabled={disabled} onClick={onDrop}
        className="-my-0.5 -mr-1.5 grid size-6 shrink-0 place-items-center rounded-md text-zinc-500 hover:bg-hover hover:text-zinc-100 disabled:opacity-50">
        <Icon name={busy ? 'refresh' : 'undo'} className={`size-3.5 ${busy ? 'animate-spin' : ''}`} />
      </button>
    </li>
  )
}

// ReviewCard switches reviewing on or off for one environment.
export function ReviewCard({ project, env, on, canEdit, onChanged }: { project: string; env: string; on: boolean; canEdit: boolean; onChanged: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = async (next: boolean) => {
    setBusy(true)
    setError('')
    try {
      await api.setReviewChanges(project, env, next)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }
  return (
    <Card title="Deploying changes">
      <label className="flex items-start gap-3 px-5 py-4 text-sm">
        <input type="checkbox" className="mt-1 accent-[var(--color-accent)]" checked={on} disabled={!canEdit || busy} onChange={(e) => void set(e.target.checked)} />
        <span>
          Review changes to {env} before they deploy
          <span className="mt-0.5 block text-zinc-500">
            When on, settings and variables you save here wait until you deploy them, all together. When off, each one deploys as you save it.
            The command line, the API and pushes to git always deploy at once.
          </span>
        </span>
      </label>
      {error && <div className="px-5 pb-4"><ErrorNote>{error}</ErrorNote></div>}
    </Card>
  )
}
