import { useEffect, useState, type ReactNode } from 'react'
import { api, type CopyStatus, type Node, type Service } from '../api'
import { bytes } from '../charts'
import { useResource } from '../live'
import { useCan } from '../me'
import { Link, navigate } from '../router'
import { Button, Confirm, ErrorNote, Field, Icon, Modal, Pill, Section, StatusDot, Time, toast, type Tone } from '../ui'

// A Postgres database with a second copy on another server, that takes over
// when the server of the main one is lost (ADR-109).

const selectClass = 'h-9 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'

// copied reports whether a database has a second copy, or one on its way.
export const copied = (s: Service) => !!s.failover && s.failover.stage !== 'off'

export const sentence = (t?: string) => (!t ? '' : /[.!?]$/.test(t) ? t : `${t}.`)

// One of the servers, with what it has of the database.
type Part = { id: string; copy?: CopyStatus; vote?: CopyStatus; main: boolean }

function parts(s: Service): Part[] {
  const st = s.failover_status
  if (!st) return []
  const ids = [...new Set([...st.copies, ...st.keepers].map((c) => c.node_id ?? ''))]
  const at = (list: CopyStatus[], id: string) => list.find((c) => (c.node_id ?? '') === id)
  const rank = (p: Part) => (p.main ? 0 : p.copy ? 1 : 2)
  return ids.map((id) => ({ id, copy: at(st.copies, id), vote: at(st.keepers, id), main: id !== '' && id === s.node_id }))
    .sort((a, b) => rank(a) - rank(b))
}

const copyStates: Record<string, [Tone, string]> = {
  main: ['ok', 'Running'], in_step: ['ok', 'In step'], copying: ['busy', 'Copying the data'], starting: ['busy', 'Starting'],
  waiting: ['idle', 'Waiting'], failed: ['bad', 'Does not start'], away: ['bad', 'Not connected'], lost: ['bad', 'Server removed'],
}
const voteStates: Record<string, [Tone, string]> = {
  ready: ['ok', 'Ready'], starting: ['busy', 'Starting'], failed: ['bad', 'Does not start'], away: ['bad', 'Not connected'], lost: ['bad', 'Server removed'],
}

const gone = (p: Part) => [p.copy?.state, p.vote?.state].some((x) => x === 'away' || x === 'lost')

function ServerCard({ p, name, onReplace }: { p: Part; name: string; onReplace?: () => void }) {
  const [tone, label] = (p.copy ? copyStates[p.copy.state] : voteStates[p.vote?.state ?? '']) ?? ['idle', 'Not known']
  const role = p.main ? 'Main copy' : p.copy ? 'Second copy' : 'Tie-breaker'
  const about = p.main ? 'Apps read and write here' : p.copy ? (p.copy.state === 'in_step' ? 'Takes over if the main one is lost' : 'Can take over once it is in step') : 'Stores nothing. Helps decide which copy is the main one'
  const message = p.copy?.message || p.vote?.message
  // A vote that is not there matters, though the copy beside it runs.
  const vote = p.copy && p.vote && p.vote.state !== 'ready' && !gone(p) ? voteStates[p.vote.state] : undefined
  const edge = tone === 'bad' ? 'border-rose-500/40' : p.main ? 'border-accent/50' : 'border-line'
  return (
    <div className={`flex min-w-0 flex-1 flex-col rounded-xl border bg-canvas/40 px-3.5 py-3 ${edge}`}>
      <div className="flex items-center gap-2 text-xs text-zinc-400">
        <Icon name={p.copy ? 'disk' : 'check'} className={`size-3.5 ${p.main ? 'text-accent-strong' : 'text-zinc-500'}`} />
        <span className="font-medium text-zinc-300">{role}</span>
      </div>
      <div className="mt-1.5 break-words text-sm font-medium text-zinc-100">{name}</div>
      <div className="mt-1.5"><Pill tone={tone}>{label}</Pill></div>
      {!!p.copy?.behind_bytes && <div className="mt-1.5 text-xs tabular-nums text-zinc-500">about {bytes(p.copy.behind_bytes)} behind</div>}
      {vote && <div className="mt-1.5 flex items-center gap-1.5 text-xs text-zinc-400"><StatusDot tone={vote[0]} />Its vote: {vote[1].toLowerCase()}</div>}
      {message && <p className="mt-1.5 text-xs text-amber-300 [overflow-wrap:anywhere]">{sentence(message)}</p>}
      {!gone(p) && <p className="mt-1.5 text-xs text-zinc-500">{about}</p>}
      {onReplace && gone(p) && <div className="mt-auto pt-2.5"><Button size="sm" onClick={onReplace}>Choose another server</Button></div>}
    </div>
  )
}

// Between is what goes from one copy to the other.
function Between({ live }: { live: boolean }) {
  return (
    <div className="flex shrink-0 items-center justify-center @xl:w-10" aria-hidden>
      <Icon name="arrow" className={`size-4 @max-xl:rotate-90 ${live ? 'text-accent-strong' : 'text-zinc-600'}`} />
    </div>
  )
}

const stages = [
  ['preparing', 'The servers get ready', 'The database runs as before.'],
  ['switching', 'The database starts again', 'As the main copy. Apps wait for a moment.'],
  ['copying', 'Its data is copied', 'The database runs meanwhile.'],
] as const

function Steps({ s }: { s: Service }) {
  const at = stages.findIndex(([id]) => id === s.failover!.stage)
  if (at < 0) return null
  const waiting = s.failover_status?.waiting
  return (
    <ol className="space-y-2.5 rounded-xl border border-sky-500/25 bg-sky-500/5 px-4 py-3 text-sm">
      {stages.map(([id, title, about], i) => (
        <li key={id} className="flex gap-2.5" aria-current={i === at ? 'step' : undefined}>
          <span className="flex h-5 w-4 shrink-0 items-center justify-center">{i < at ? <Icon name="check" className="size-3.5 text-emerald-300" /> : <StatusDot tone={i === at ? 'busy' : 'idle'} />}</span>
          <span className="min-w-0">
            <span className={i === at ? 'text-zinc-100' : 'text-zinc-400'}>{title}</span>
            {i === at && <span className="block text-xs text-zinc-400 [overflow-wrap:anywhere]">{about} {waiting ? `Waiting: ${sentence(waiting)}` : <>Started <Time iso={s.failover!.since} />.</>} Not protected yet.</span>}
          </span>
        </li>
      ))}
    </ol>
  )
}

export function SecondCopySection({ s, onChanged }: { s: Service; onChanged: () => void }) {
  const deploy = useCan('developer')
  const nodes = useResource(['nodes'], api.nodes)
  const [dialog, setDialog] = useState<'on' | 'off' | 'switch' | ''>('')
  const [replacing, setReplacing] = useState<Part | null>(null)
  const f = s.failover
  const st = s.failover_status
  const active = copied(s)
  const settled = !active || (f?.stage === 'on' && !!st?.protected)
  // What the servers report changes without an event for the page.
  useEffect(() => {
    if (!active) return
    const t = window.setInterval(() => { if (!document.hidden) onChanged() }, settled ? 15_000 : 3_000)
    return () => window.clearInterval(t)
  }, [active, settled]) // eslint-disable-line react-hooks/exhaustive-deps

  const all = nodes.data ?? []
  const name = (id: string) => (id ? all.find((n) => n.id === id)?.hostname || id : 'A removed server')
  const up = all.filter((n) => n.connected)
  const list = parts(s)
  const others = up.filter((n) => n.id !== s.node_id)

  if (!active) {
    // The rest of the reasons are for Slipway to give when it is asked.
    const [why, fix]: [string, ReactNode?] = s.database?.version?.endsWith('-alpine') ? ['This database runs on an Alpine version of Postgres, for which there is no second copy.']
      : s.pitr ? ['It does not go together with point-in-time recovery yet. Turn that off first.']
        : s.public ? ['It does not go together with a public port yet. Close the port first.']
          : !s.node_id ? ['The database does not run yet.']
            : nodes.data && others.length < 2 ? [`It needs three connected servers, and you have ${up.length}.`, <Link key="add" to="/servers" className="text-accent-strong underline underline-offset-2">Add a server</Link>] : ['']
    return (
      <Section title="Second copy" hint="off">
        {f?.message && (
          <div className="mb-3 rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-sm text-amber-200 [overflow-wrap:anywhere]">
            <p className="font-medium">The last try did not work, so {s.name} runs alone as before.</p>
            <p className="mt-0.5 text-xs">{sentence(f.message)}</p>
          </div>
        )}
        <div className="flex items-start justify-between gap-x-4 gap-y-3 rounded-xl border border-line px-4 py-3 text-sm max-sm:flex-col">
          <div className="min-w-0">
            <p className="text-zinc-400">Keep a second copy of {s.name} on another server. If the server of the main copy is lost, the other one takes over by itself.</p>
            {!why && <p className="mt-1.5 text-xs text-zinc-500">Uses three servers, and restarts the database once.</p>}
            {why && <p className="mt-1.5 text-xs text-zinc-500">{why} {fix}</p>}
          </div>
          {deploy && <Button size="sm" className="shrink-0" disabled={!!why || !nodes.data} onClick={() => setDialog('on')}>Add a second copy</Button>}
        </div>
        {dialog === 'on' && <AddDialog s={s} others={others} here={name(s.node_id ?? '')} onClose={() => setDialog('')} onChanged={onChanged} />}
      </Section>
    )
  }

  const second = list.find((p) => p.copy && !p.main)
  const main = list.find((p) => p.main)
  const lost = list.filter(gone)
  const votes = (st?.keepers ?? []).filter((k) => k.state === 'ready').length
  const setup = f!.stage === 'preparing' || f!.stage === 'switching' || (f!.stage === 'copying' && !f!.switched_at)
  // trouble says what is wrong, and what to do about it.
  const trouble = () => {
    const here = name(main?.id ?? '')
    const away = lost.map((p) => (p.id ? `${name(p.id)} is not connected.` : 'A server it used was removed.')).join(' ')
    const next = lost.some((p) => !p.main) ? ` If ${lost.length > 1 ? 'they do' : 'it does'} not come back, choose another server below.` : ''
    if (lost.length > 1) return `${away} Until one is back, ${s.name} may not be able to save anything.`
    if (main && gone(main)) return `${away} The second copy takes over, usually within a minute.`
    if (st?.protected) return `${away || 'The tie-breaker is not ready.'} Both copies are in step, but if one more server is lost, nothing can be saved.${next}`
    return `${away} ${s.name} works, but new changes are saved on ${here} only${second && !gone(second) ? ' until the second copy has caught up' : ''}.${next}`.trim()
  }
  const spare = up.filter((n) => !list.some((p) => p.id === n.id))
  return (
    <Section title="Second copy" hint={f!.stage === 'leaving' ? 'being removed' : undefined} actions={deploy && f!.stage !== 'leaving' && <>
      {f!.stage === 'on' && <Button size="sm" disabled={!st?.protected} title={st?.protected ? undefined : 'Possible once the second copy is in step'} onClick={() => setDialog('switch')}><Icon name="swap" className="size-3.5" /> Swap copies</Button>}
      <Button size="sm" variant="ghost" onClick={() => setDialog('off')}>{setup ? 'Cancel second copy' : 'Remove second copy'}</Button>
    </>}>
      <div className="@container space-y-3">
        {f!.stage === 'leaving' ? <p className="rounded-xl border border-line px-4 py-3 text-sm text-zinc-400">The second copy is being removed. The database then starts again once, on {name(s.node_id ?? '')}.</p>
          : setup ? <Steps s={s} />
            : st?.protected && votes === 3 ? (
              <div role="status" className="rounded-xl border border-emerald-500/25 bg-emerald-500/10 px-4 py-2.5 text-sm">
                <div className="flex items-baseline gap-2 font-medium text-emerald-300"><StatusDot tone="ok" />Keeps working if a server is lost</div>
                <p className="mt-0.5 pl-4 text-xs text-zinc-400">Everything saved is on both servers.{f!.switched_at && <> The copies last changed places <Time iso={f!.switched_at} />.</>}</p>
              </div>
            ) : (
              <div role="status" className="rounded-xl border border-amber-500/25 bg-amber-500/10 px-4 py-2.5 text-sm">
                <div className="flex items-baseline gap-2 font-medium text-amber-300"><StatusDot tone="warn" />Would stop if {st?.protected || !main || gone(main) ? 'one more server' : name(main.id)} is lost now</div>
                <p className="mt-0.5 pl-4 text-xs text-zinc-400">{trouble()}</p>
              </div>
            )}
        <div className="flex gap-2 @max-xl:flex-col">
          {list.map((p, i) => (
            <div key={p.id || 'lost'} className="contents">
              {i === 1 && p.copy && <Between live={p.copy.state === 'in_step' || p.copy.state === 'copying'} />}
              <ServerCard p={p} name={name(p.id)} onReplace={deploy && !p.main && !setup && f!.stage !== 'leaving' ? () => setReplacing(p) : undefined} />
            </div>
          ))}
        </div>
      </div>
      {dialog === 'switch' && (
        <Confirm title={`Make ${name(second?.id ?? '')} the main copy?`} confirm="Swap copies"
          body={<>Apps lose their connection to {s.name} and connect again, which takes a few seconds. {name(main?.id ?? '')} then has the second copy. Do this before you restart or update {name(main?.id ?? '')}.</>}
          onConfirm={async () => {
            await api.switchFailover(s.project, s.environment, s.name)
            toast(`${name(second?.id ?? '')} becomes the main copy`)
            onChanged()
          }}
          onClose={() => setDialog('')} />
      )}
      {dialog === 'off' && (
        <Confirm title={setup ? `Cancel ${s.name}’s second copy?` : `Remove ${s.name}’s second copy?`} danger confirm={setup ? 'Cancel second copy' : 'Remove second copy'}
          body={<>
            <p>{f!.stage === 'preparing' ? `${s.name} keeps running on ${name(s.node_id ?? '')} only, as it does now.`
              : `${s.name} restarts once, so apps lose their connection for a moment. After that it runs on ${name(s.node_id ?? '')} only.`} If that server is lost, only backups are left.</p>
            {f!.stage !== 'preparing' && second?.id && <p className="mt-2">{name(second.id)} keeps the files of its copy. Slipway does not use them again.</p>}
          </>}
          onConfirm={async () => {
            await api.removeFailover(s.project, s.environment, s.name)
            onChanged()
          }}
          onClose={() => setDialog('')} />
      )}
      {replacing && <ReplaceDialog s={s} p={replacing} name={name(replacing.id)} spare={spare} onClose={() => setReplacing(null)} onChanged={onChanged} />}
    </Section>
  )
}

export const point = (icon: Parameters<typeof Icon>[0]['name'], text: ReactNode) => (
  <li className="flex gap-2.5"><Icon name={icon} className="mt-0.5 size-3.5 shrink-0 text-zinc-500" /><span>{text}</span></li>
)

export function useRun(f: () => Promise<unknown>, done: () => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await f()
      done()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  return { busy, error, run }
}

function AddDialog({ s, others, here, onClose, onChanged }: { s: Service; others: Node[]; here: string; onClose: () => void; onChanged: () => void }) {
  const [second, setSecond] = useState(others[0]?.id ?? '')
  const [picked, setThird] = useState('')
  const rest = others.filter((n) => n.id !== second)
  const third = rest.find((n) => n.id === picked) ?? rest[0]
  const label = (n?: Node) => n?.hostname || n?.id || ''
  const { busy, error, run } = useRun(() => api.setFailover(s.project, s.environment, s.name, second, third?.id ?? ''), () => { onChanged(); onClose() })
  return (
    <Modal title={`Add a second copy of ${s.name}`} onClose={onClose}>
      <div className="space-y-4">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Second copy on">
            <select value={second} onChange={(e) => setSecond(e.target.value)} className={selectClass}>
              {others.map((n) => <option key={n.id} value={n.id}>{label(n)}</option>)}
            </select>
          </Field>
          <Field label="Tie-breaker on">
            <select value={third?.id ?? ''} onChange={(e) => setThird(e.target.value)} className={selectClass} disabled={rest.length < 2}>
              {rest.map((n) => <option key={n.id} value={n.id}>{label(n)}</option>)}
            </select>
          </Field>
        </div>
        <ul className="space-y-2 text-sm leading-relaxed text-zinc-400">
          {point('disk', <>The main copy stays on {here}.</>)}
          {point('clock', <><span className="text-zinc-200">{s.name} restarts once,</span> so pick a quiet moment. Its data is copied while it runs.</>)}
          {point('check', <>If {here} is lost, {label(others.find((n) => n.id === second))} takes over, usually within a minute. Apps keep the same address.</>)}
          {point('server', <>{label(third)} stores nothing. It settles which copy is in charge when the other two cannot reach each other.</>)}
          {point('file', 'Saving gets a little slower, as both servers write each change.')}
          {point('globe', 'It cannot have a public port or point-in-time recovery at the same time.')}
        </ul>
        <p className="text-xs text-zinc-500">This is not a backup: a table deleted by mistake is gone from both. {s.database?.backup ? 'Keep the backups on.' : `${s.name} has no backup schedule, so set one too.`}</p>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} disabled={!second || !third} onClick={run}>Add the second copy</Button>
        </div>
      </div>
    </Modal>
  )
}

function ReplaceDialog({ s, p, name, spare, onClose, onChanged }: { s: Service; p: Part; name: string; spare: Node[]; onClose: () => void; onChanged: () => void }) {
  const [to, setTo] = useState(spare[0]?.id ?? '')
  const { busy, error, run } = useRun(() => api.replaceFailover(s.project, s.environment, s.name, p.id, to), () => { onChanged(); onClose() })
  const what = p.copy ? 'second copy' : 'tie-breaker'
  if (!spare.length) {
    return (
      <Modal title={`No free server for the ${what}`} onClose={onClose}>
        <p className="text-sm text-zinc-400">{s.name} uses every connected server already. Add one, then come back.</p>
        <div className="mt-5 flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" onClick={() => navigate('/servers')}>Add a server</Button>
        </div>
      </Modal>
    )
  }
  return (
    <Modal title={p.id ? `Move the ${what} off ${name}` : `Choose a server for the ${what}`} onClose={onClose}>
      <div className="space-y-4">
        <Field label={p.copy ? 'Second copy on' : 'Tie-breaker on'}>
          <select value={to} onChange={(e) => setTo(e.target.value)} className={selectClass}>
            {spare.map((n) => <option key={n.id} value={n.id}>{n.hostname || n.id}</option>)}
          </select>
        </Field>
        <p className="text-sm text-zinc-400">
          {p.copy ? 'The data is copied there while the database runs.' : 'The database keeps running.'}
          {p.id && ` ${s.name} no longer uses ${name}, even if it comes back.`}
        </p>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" busy={busy} disabled={!to} onClick={run}>Move it</Button>
        </div>
      </div>
    </Modal>
  )
}
