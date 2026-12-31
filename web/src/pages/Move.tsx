import { useEffect, useState, type ReactNode } from 'react'
import { api, type Move, type MoveDNS, type Node, type Service } from '../api'
import { bytes } from '../charts'
import { useResource } from '../live'
import { copied } from './SecondCopy'
import { navigate, servicePath } from '../router'
import { Button, Code, Confirm, CopyButton, duration, ErrorNote, Field, Host, Icon, Modal, Pill, StatusDot, Time, type Tone } from '../ui'

// Moving a service to another server with its files (ADR-060).

const selectClass = 'h-9 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'

type Names = (id: string) => string
const namesOf = (nodes: Node[]): Names => (id) => nodes.find((n) => n.id === id)?.hostname || id

export const activeMove = (s: Service): Move | undefined => s.moves?.find((m) => !m.finished_at)
const newestMove = (s: Service): Move | undefined => s.moves?.at(-1)
const isRecent = (m: Move) => !!m.finished_at && Date.now() - Date.parse(m.finished_at) < 3_600_000
// leftOn is the server with the copy a move left over.
const leftOn = (m: Move) => (m.status === 'failed' ? m.to_node : m.from_node)

// Strip is the box at the top of a service's page. Its title wraps: a phone
// has no room for a server's name beside the button.
function Strip({ tone, title, action, children }: { tone: 'ok' | 'busy' | 'warn'; title: ReactNode; action?: ReactNode; children?: ReactNode }) {
  const style = {
    ok: ['border-emerald-500/25 bg-emerald-500/10', 'text-emerald-300'],
    busy: ['border-sky-500/25 bg-sky-500/10', 'text-sky-300'],
    warn: ['border-amber-500/25 bg-amber-500/10', 'text-amber-300'],
  }[tone]
  return (
    <div role="status" className={`rounded-lg border px-3.5 py-2.5 text-sm ${style[0]}`}>
      <div className="flex items-start justify-between gap-3">
        <div className={`flex min-w-0 items-baseline gap-2 font-medium ${style[1]}`}><StatusDot tone={tone} /><span className="min-w-0 break-words">{title}</span></div>
        {action}
      </div>
      <div className="mt-1 space-y-1 break-words pl-4 text-xs text-zinc-400">{children}</div>
    </div>
  )
}

// Since counts the time from iso to now.
function Since({ iso }: { iso: string }) {
  const [now, setNow] = useState(() => new Date().toISOString())
  useEffect(() => {
    const t = window.setInterval(() => setNow(new Date().toISOString()), 1000)
    return () => window.clearInterval(t)
  }, [])
  return <span className="tabular-nums">{duration(iso, now)}</span>
}

// MoveStatus says how far a move is, or how it ended: for an hour, or for as
// long as the old server passes visitors on and must stay up.
export function MoveStatus({ s, nodes, canEdit, onChanged, onSettings }: {
  s: Service; nodes: Node[]; canEdit: boolean; onChanged: () => void; onSettings: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [taking, setTaking] = useState(false)
  const name = namesOf(nodes)
  const m = newestMove(s)
  if (!m) return null
  if (m.finished_at) {
    const recent = isRecent(m)
    if (m.status === 'failed') {
      if (!recent || m.message === 'canceled') return null
      return (
        <Strip tone="warn" title={`Not moved: it is ${m.cleanup === 'kept' ? 'back' : 'still'} on ${name(m.from_node)}`}
          action={m.cleanup === 'kept' && <Button size="sm" className="-my-0.5" onClick={onSettings}>See the copy</Button>}>
          <p>{sentence(m.message)}</p>
          <p>{s.name} runs on {name(m.from_node)} with its files as they were.{m.cleanup === 'kept' && ` ${name(m.to_node)} keeps its copy until you delete it under Settings.`}</p>
        </Strip>
      )
    }
    const passing = m.forwarding && s.domains.length > 0
    if (!recent && !passing) return null
    return (
      <Strip tone={passing ? 'warn' : 'ok'} title={passing ? `Moved to ${name(m.to_node)}. Keep ${name(m.from_node)} on for now` : `Moved to ${name(m.to_node)}`}
        action={(passing || m.cleanup === 'kept') && <Button size="sm" className="-my-0.5" onClick={onSettings}>Finish the move</Button>}>
        {recent && m.stopped_at && <p>It was offline for {duration(m.stopped_at, m.finished_at)}.</p>}
        {passing && <p>{name(m.from_node)} passes visitors on until you finish the move, so do not switch it off yet.</p>}
      </Strip>
    )
  }
  // Once told to start it, only the new server can say whether it runs there.
  const away = (m.status === 'starting' || m.status === 'returning') && nodes.some((n) => n.id === m.to_node && !n.connected)
  const share = m.total_bytes > 0 ? Math.min(1, m.bytes / m.total_bytes) : 0
  const copying = m.status === 'copying' && !!m.volumes?.length && !m.use_copy
  const text = {
    preparing: `${name(m.to_node)} is getting ready. ${s.name} still runs as usual.`,
    copying: `${s.name} is offline ${copying ? 'while its files are copied' : 'for a moment'}. Canceling starts it again on ${name(m.from_node)}.`,
    starting: `${s.name} is starting on ${name(m.to_node)}. If it does not start there, it goes back to ${name(m.from_node)}.`,
    returning: `It starts on ${name(m.from_node)} again as soon as ${name(m.to_node)} has stopped it.`,
  }[m.status as 'preparing' | 'copying' | 'starting' | 'returning']
  const cancel = async () => {
    setBusy(true)
    setError('')
    try {
      await api.cancelMove(s.project, s.environment, s.name, false)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Strip tone={away ? 'warn' : 'busy'} title={away ? `The move is waiting: ${name(m.to_node)} is not connected` : m.status === 'returning' ? `Going back to ${name(m.from_node)}` : `Moving to ${name(m.to_node)}`}
      action={canEdit && (m.status === 'preparing' || m.status === 'copying') && <Button size="sm" className="-my-0.5" busy={busy} onClick={cancel}>Cancel move</Button>}>
      {m.status === 'returning' && <p>{sentence(m.message)}</p>}
      {away ? (
        <>
          <p>{s.name} may be offline, or still running on {name(m.to_node)}. Slipway cannot tell, so it does not start it on {name(m.from_node)} yet.</p>
          <p>Check {name(m.to_node)} first. If it comes back, the move goes on by itself.</p>
          {canEdit && <Button size="sm" className="mt-1" onClick={() => setTaking(true)}>It will not come back</Button>}
        </>
      ) : <p>{text}</p>}
      {taking && (
        <Confirm title={`Start ${s.name} on ${name(m.from_node)} again?`} danger confirm={`Start it on ${name(m.from_node)}`}
          body={<>
            <p>Do this only if {name(m.to_node)} is switched off and stays off. If it still runs {s.name}, both servers run it at once.</p>
            {!!m.volumes?.length && <p className="mt-2">It starts with the files {name(m.from_node)} had before the move. Anything saved on {name(m.to_node)} since is not in them.</p>}
          </>}
          onConfirm={async () => {
            await api.cancelMove(s.project, s.environment, s.name, true)
            onChanged()
          }}
          onClose={() => setTaking(false)} />
      )}
      {copying && (
        <div className="pt-1">
          <div className="h-1.5 overflow-hidden rounded-full bg-raised" role="progressbar" aria-label="Files copied" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(share * 100)}>
            <div className="h-full rounded-full bg-accent transition-[width]" style={{ width: `${share * 100}%` }} />
          </div>
          <div className="mt-1 tabular-nums">{share >= 1 ? 'Checking the copy…' : `${bytes(m.bytes)} of about ${bytes(m.total_bytes)}`}{m.stopped_at && <>, offline for <Since iso={m.stopped_at} /></>}</div>
        </div>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
    </Strip>
  )
}

const sentence = (t?: string) => {
  if (!t) return ''
  // A message from a server starts with its name, which stays as it is.
  const s = /^\S+: /.test(t) ? t : t[0].toUpperCase() + t.slice(1)
  return /[.!?]$/.test(s) ? s : `${s}.`
}

// ServerSection shows where a service runs, moves it, and says what an
// earlier move left behind.
export function ServerSection({ s, nodes, canEdit, onChanged }: { s: Service; nodes: Node[]; canEdit: boolean; onChanged: () => void }) {
  const [moving, setMoving] = useState(false)
  const [cleaning, setCleaning] = useState(false)
  const name = namesOf(nodes)
  const others = nodes.filter((n) => n.id !== s.node_id)
  const active = activeMove(s)
  const last = newestMove(s)
  const servers = [...new Set((s.replica_status ?? []).map((r) => r.node_id).filter((x): x is string => !!x))]
  const why = s.autoscale ? 'It scales automatically, on servers Slipway chooses itself.'
    : copied(s) ? 'It has a second copy on another server. To change places, swap the copies on the Database tab.'
    : s.replicas > 1 ? 'Slipway spreads the copies over your servers itself.'
    : s.preview ? 'Previews are not moved.'
      : !others.length ? 'This is your only server. Add another to be able to move it.' : ''
  const left = (s.moves ?? []).filter((m) => m.finished_at && (m.cleanup || m.forwarding))
  const canClean = left.some((m) => m.cleanup === 'kept' || m.forwarding)
  const places = [...new Set(left.map((m) => name(leftOn(m))))].join(' and ')
  const kept = left.some((m) => m.cleanup === 'kept')
  // A copy the files of now do not come from: written to by a move that went
  // back or, worse, left when the service's other files were lost.
  const stray = left.filter((m) => m.cleanup === 'kept' && m.stray)
  const unused = stray.length > 0 && stray.every((m) => m.status === 'failed' ? m.from_node === s.node_id : m.use_copy && m.to_node === s.node_id)
  const lost = stray.length > 0 && !unused
  const passing = left.some((m) => m.forwarding) && s.domains.length > 0
  const here = name(s.node_id ?? '')
  const dns = useResource(['move-dns', s.project, s.environment, s.name, s.id, canClean], () => (canClean ? api.moveDNS(s.project, s.environment, s.name) : Promise.resolve(undefined)), { again: `${passing} ${s.domains.length} ${s.node_id}` })
  // To force a clean-up answers all of these, so all of them are shown. Until
  // they are known it is not forced, and Slipway refuses with the reasons.
  const keep = (!dns.old && dns.data?.keep) || []
  const hereNow = !!nodes.find((n) => n.id === s.node_id)?.connected
  const arrived = !dns.old && !!dns.data?.hosts.length && dns.data.hosts.every((h) => h.points === 'new')
  const wait = `If you changed that in the last few hours, wait a little: some visitors may still arrive at ${places}.`
  return (
    <div className="space-y-3">
      <div className="flex items-start justify-between gap-x-4 gap-y-2 rounded-xl border border-line px-4 py-3 text-sm max-sm:flex-col">
        <div className="min-w-0">
          <div className="break-words text-zinc-200">{s.replicas > 1 && servers.length ? servers.map(name).join(', ') : s.node_id ? name(s.node_id) : 'Not on a server yet'}</div>
          {canEdit && why && s.node_id && <div className="mt-0.5 text-xs text-zinc-500">{why}</div>}
          {last?.status === 'failed' && !active && last.message !== 'canceled' && (
            <div className="mt-0.5 break-words text-xs text-zinc-500">The last move, to {name(last.to_node)}, failed <Time iso={last.finished_at} />. {!isRecent(last) && sentence(last.message)}</div>
          )}
        </div>
        {canEdit && !why && s.node_id && <Button size="sm" onClick={() => setMoving(true)} disabled={!!active}>{active ? 'Moving…' : 'Move to another server'}</Button>}
      </div>
      {left.length > 0 && (
        <div className="rounded-xl border border-line bg-raised px-4 py-3 text-sm">
          {canClean && (unused || lost) ? (
            <>
              <div className="font-medium text-zinc-200">{places} still has a copy of the files</div>
              <p className="mt-1 text-xs text-zinc-400">
                {lost ? `${s.name} is no longer on the server it moved to, so this copy may be the only one with its files.`
                  : `It has what ${s.name} saved there. That is not in the files it uses now.`}
                {stray.some((m) => !m.copied_at) ? ' It may not be whole, because a later move broke off while it was copying.'
                  : canEdit && s.node_id && ` To use this copy, move ${s.name} to ${places}.`}
              </p>
              {canEdit && s.node_id && <Button size="sm" className="mt-2" onClick={() => setCleaning(true)}>Delete that copy</Button>}
            </>
          ) : canClean ? (
            <>
              <div className="font-medium text-zinc-200">Finish the move from {places}</div>
              <ol className="mt-2 list-decimal space-y-3 pl-4 text-xs text-zinc-400">
                <li>Check that {s.name} works.</li>
                {passing && (
                  <li>
                    {arrived ? `${s.domains.length > 1 ? 'Its domains point' : 'Its domain points'} at ${here}. ${wait}`
                      : `Point ${s.domains.length > 1 ? 'its domains' : 'its domain'} at ${here}. ${places} passes visitors on until then, so keep it switched on.`}
                    <DomainsLeft s={s} dns={dns.data} here={here} places={places} />
                    {dns.error && <span className="mt-1 block text-amber-300">Slipway could not look it up: {dns.error}</span>}
                    <Button size="sm" variant="ghost" className="-ml-2.5 mt-1" onClick={dns.reload} busy={dns.loading}><Icon name="refresh" className="size-3.5" /> Check again</Button>
                  </li>
                )}
                <li>
                  {kept ? `Delete the old copy of its files on ${places}.` : `End the passing on from ${places}.`}
                  {canEdit && <div className="mt-1.5"><Button size="sm" onClick={() => setCleaning(true)}>Clean up {places}</Button></div>}
                </li>
              </ol>
            </>
          ) : <Pill tone="busy">Deleting the old copy on {places}</Pill>}
          {left.map((m) => m.cleanup_error && (
            <p key={m.number} className="mt-2 break-words text-xs text-amber-300">{name(leftOn(m))} could not delete it: {sentence(m.cleanup_error)}</p>
          ))}
        </div>
      )}
      {moving && <MoveDialog s={s} others={others} from={name(s.node_id ?? '')} onClose={() => setMoving(false)} onMoved={onChanged} />}
      {cleaning && (
        <Confirm title={`Clean up ${places}?`} danger confirm={keep.length ? 'Clean up anyway' : unused ? 'Delete the unused copy' : kept ? 'Delete the old copy' : 'Clean up'}
          body={<>
            {keep.length > 0 && (
              <ul className="mb-3 space-y-2 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-amber-200">
                {keep.map((why) => <li key={why} className="break-words">{sentence(why)}</li>)}
              </ul>
            )}
            {kept && <>The {unused ? 'unused' : 'old'} copy of {s.name}’s files on {places} is deleted for good. </>}{hereNow && <>{s.name} keeps running on {here}{kept && ' with its own files'}.</>}
            {passing && !keep.length && <> {places} also stops passing visitors on. {wait}</>}
          </>}
          onConfirm={async () => {
            try {
              await api.cleanUpMoves(s.project, s.environment, s.name, keep)
            } catch (e) {
              dns.reload()
              throw e
            }
            onChanged()
          }}
          onClose={() => setCleaning(false)} />
      )}
    </div>
  )
}

const points = (at: MoveDNS['hosts'][number]['points'], here: string, places: string): [Tone, string] => ({
  new: ['ok', `Points at ${here}`],
  old: ['warn', `Still points at ${places}`],
  other: ['idle', 'Points somewhere else'],
  none: ['warn', 'Has no address record'],
  unknown: ['idle', 'Not known where it points'],
} as const)[at] as [Tone, string]

// DomainsLeft says for each domain where it points, and what to change.
function DomainsLeft({ s, dns, here, places }: { s: Service; dns?: MoveDNS; here: string; places: string }) {
  if (!dns) return null
  const record = dns.address?.includes(':') ? 'AAAA' : 'A'
  return (
      <ul className="mt-2 space-y-2">
        {[...dns.hosts].sort((a, b) => Number(!!a.free) - Number(!!b.free)).map((h) => {
          const [tone, label]: [Tone, string] = h.free && h.points !== 'new' ? ['warn', 'Needs a new address'] : points(h.points, here, places)
          return (
            <li key={h.host}>
              <span className="flex flex-wrap items-center gap-x-2 gap-y-1"><span className="min-w-0 font-mono text-zinc-200"><Host name={h.host} /></span><Pill tone={tone}>{label}</Pill></span>
              {h.points !== 'new' && h.free && (
                <span className="mt-0.5 block">This free address has {places}’s address in it, so it cannot move along. Give {s.name} a new one under{' '}
                  <button type="button" className="text-accent-strong underline underline-offset-2" onClick={() => navigate(servicePath(s.project, s.environment, s.name, 'domains'), { replace: true, keepScroll: true })}>Domains</button>, then remove this one.</span>
              )}
              {h.points !== 'new' && h.managed && <span className="mt-0.5 block">Slipway changes its record for you. That can take a few minutes to reach everyone.</span>}
              {h.points !== 'new' && !h.free && !h.managed && (
                <span className="mt-0.5 block">
                  Where you manage the domain, set its {record} record to{' '}
                  {dns.address ? <><Code>{dns.address}</Code> <CopyButton text={dns.address} /></> : `the public IP address of ${here}.`}
                  <span className="block">It can take a few hours before everyone gets the new address.</span>
                </span>
              )}
              {h.points === 'other' && !h.managed && !h.free && <span className="mt-0.5 block">If a proxy or CDN is in front of it, change the address there.</span>}
            </li>
          )
        })}
      </ul>
  )
}

function MoveDialog({ s, others, from, onClose, onMoved }: { s: Service; others: Node[]; from: string; onClose: () => void; onMoved: () => void }) {
  const [to, setTo] = useState(others.find((n) => n.connected)?.id ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const target = others.find((n) => n.id === to)
  const files = !!s.spec.volumes?.length
  const there = target?.hostname || 'The new server'
  const copyThere = s.moves?.some((m) => m.cleanup === 'kept' && leftOn(m) === to)
  // Such a copy is never replaced: the service can only start on it.
  const useCopy = !!s.moves?.some((m) => m.cleanup === 'kept' && m.stray && leftOn(m) === to)
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await api.moveService(s.project, s.environment, s.name, to, useCopy)
      onMoved()
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  const point = (icon: Parameters<typeof Icon>[0]['name'], text: ReactNode) => (
    <li className="flex gap-2.5"><Icon name={icon} className="mt-0.5 size-3.5 text-zinc-500" /><span>{text}</span></li>
  )
  return (
    <Modal title={`Move ${s.name}`} onClose={onClose}>
      <div className="space-y-4">
        <Field label={`From ${from} to`}>
          <select value={to} onChange={(e) => setTo(e.target.value)} className={selectClass}>
            {!target && <option value="">No other server is connected</option>}
            {others.map((n) => <option key={n.id} value={n.id} disabled={!n.connected}>{n.hostname || n.id}{n.connected ? '' : ' (not connected)'}</option>)}
          </select>
        </Field>
        {useCopy && (
          <div className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-sm text-amber-200">
            <p className="font-medium">{s.name} will use the files {there} already has, not the ones it has now.</p>
            <p className="mt-1">Those on {from} stay there and are not copied, because that would replace files that may be nowhere else. To take the files from {from} along instead, first delete the copy on {there} under Settings.</p>
          </div>
        )}
        <ul className="space-y-2 text-sm leading-relaxed text-zinc-400">
          {files && !useCopy && point('check', `First, ${there} checks that it has room for the files. If not, nothing changes.`)}
          {files && !useCopy
            ? point('clock', <><span className="text-zinc-200">{s.name} is offline while its files are copied.</span> The more files, the longer: pick a quiet moment.{s.domains.length > 0 && ' Visitors see a maintenance page.'}</>)
            : point('clock', <><span className="text-zinc-200">{s.name} is offline for a moment</span> while it stops here and starts there.</>)}
          {point('undo', files ? `If anything goes wrong, it starts again on ${from}. The files there are not touched.` : `If it does not start there, it goes back to ${from}.`)}
          {copyThere && !useCopy && point('disk', `The old copy of its files on ${there} is replaced.`)}
          {s.domains.length > 0 && point('globe', `Afterwards, point the DNS of ${s.domains.length > 1 ? 'its domains' : 'its domain'} at ${target?.hostname || 'the new server'}. ${from} passes visitors on until you have, so keep it switched on.`)}
          {s.public && point('globe', <>Its public address changes to {target?.hostname || 'the new server'}. Apps that connect from outside need the new one.</>)}
          {!!s.spec.ports?.length && point('server', `Its server ports open on ${target?.hostname || 'the new server'} instead of ${from}.`)}
        </ul>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Not now</Button>
          <Button variant="accent" busy={busy} disabled={!target?.connected} onClick={run}>Move{target ? ` to ${target.hostname || target.id}` : ''}</Button>
        </div>
      </div>
    </Modal>
  )
}
