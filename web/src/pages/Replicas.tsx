import { useEffect, useState, type ReactNode } from 'react'
import { api, type Autoscale, type Node, type ReplicaStatus, type Service } from '../api'
import { isStorage } from '../cluster'
import { Link, projectPath } from '../router'
import { Button, ErrorNote, Input, Pill, Time, toast, type Tone, Switch } from '../ui'

// How many copies of a service run: a number that stays (ADR-034), or one
// that follows how busy it is (ADR-086).

const MOST = 20
const digits = (v: string) => v.replace(/\D/g, '')
const number = (n: number) => Math.round(n).toLocaleString('en-US')

const replicaState = (r: ReplicaStatus): [Tone, string] => {
  const st = r.status
  if (r.leaving) return ['idle', 'Leaving']
  if (!r.node_id) return ['idle', 'Waiting']
  if (!st) return ['idle', 'Unknown']
  if (st.state === 'running') return ['ok', 'Running']
  if (st.state === 'asleep') return ['idle', 'Asleep']
  if (st.state === 'finished') return ['ok', 'Finished']
  if (st.state === 'failed') return ['bad', 'Failed']
  if (st.state === 'stopped') return ['warn', 'Stopped']
  return ['busy', st.state === 'starting' ? 'Starting' : 'Updating']
}

// Gauge is what each replica does now, against what is aimed for.
function Gauge({ title, now, aim, unit }: { title: string; now?: number; aim: number; unit: string }) {
  const top = Math.max(aim / 0.7, now ?? 0)
  return (
    <div>
      <div className="flex items-baseline justify-between gap-3 text-xs">
        <span className="text-zinc-400">{title}</span>
        <span className="whitespace-nowrap tabular-nums text-zinc-500">{now !== undefined && <span className="mr-1.5 text-sm text-zinc-200">{number(now)}{unit}</span>}goal {number(aim)}{unit}</span>
      </div>
      <div className="relative mt-1.5 h-1.5 rounded-full bg-raised" role="meter" aria-label={title} aria-valuemin={0} aria-valuemax={Math.round(top)} aria-valuenow={Math.round(now ?? 0)}>
        <div className={`h-full rounded-full ${(now ?? 0) > aim ? 'bg-amber-400' : 'bg-accent'}`} style={{ width: `${((now ?? 0) / top) * 100}%` }} />
        <span className="absolute -inset-y-1 w-0.5 rounded-full bg-zinc-300" style={{ left: `${(aim / top) * 100}%` }} aria-hidden />
      </div>
    </div>
  )
}

// AutoscaleNow shows what automatic scaling does with a service.
function AutoscaleNow({ s, a }: { s: Service; a: Autoscale }) {
  const st = s.autoscale_status
  const all = s.replica_status ?? []
  const serving = all.length ? all.filter((r) => !r.leaving).length : 1
  const leaving = all.length - (all.length ? serving : 0)
  // Those that run answer visitors; a single one is not in the list.
  const runs = (i: number) => (all.length ? all[i]?.status?.state === 'running' : s.status?.state === 'running')
  const running = Array.from({ length: serving }, (_, i) => i).filter(runs).length
  const over = (!!a.cpu_percent && (st?.cpu_percent ?? 0) > a.cpu_percent) || (!!a.requests_per_minute && (st?.requests_per_minute ?? 0) > a.requests_per_minute)
  // What happens next, when nothing keeps it from happening.
  const next = st?.note || (leaving > 0 ? `${leaving} ${leaving === 1 ? 'replica gets' : 'replicas get'} no new visitors and ${leaving === 1 ? 'stops' : 'stop'} soon.`
    : running < serving ? 'The others get visitors once they have started.'
      : over && serving < a.max ? 'Above its goal. If that lasts 2 minutes, more replicas start.' : '')
  return (
    <div className="space-y-4 border-b border-line px-4 py-4">
      <div>
        <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
          <span className="text-zinc-200"><span className="text-lg font-semibold tabular-nums">{running}</span>{running < serving && ` of ${serving}`} {serving === 1 ? 'replica' : 'replicas'} running{leaving > 0 && <span className="text-zinc-500">, {leaving} leaving</span>}</span>
          <span className="text-xs text-zinc-500">{st?.measured_at ? <>Measured <Time iso={st.measured_at} /></> : 'Not measured yet'}</span>
        </div>
        <div className="mt-2 flex gap-1" aria-hidden>
          {Array.from({ length: Math.max(a.max, all.length) }, (_, i) => (
            <span key={i} title={i < serving ? (runs(i) ? 'Running' : 'Not running yet') : i < all.length ? 'Leaving' : 'Starts when it gets busier'}
              className={`h-2 max-w-10 flex-1 rounded-full ${i < serving ? (runs(i) ? 'bg-accent' : 'bg-accent/35') : i < all.length ? 'bg-zinc-600' : 'border border-line-strong bg-canvas'}`} />
          ))}
        </div>
        <p className="mt-1.5 text-xs text-zinc-500">Always {a.min}, up to {a.max} when it is busy</p>
      </div>
      <div className={`grid gap-4 ${a.cpu_percent && a.requests_per_minute ? 'sm:grid-cols-2' : ''}`}>
        {!!a.cpu_percent && <Gauge title="CPU per replica" now={st?.cpu_percent} aim={a.cpu_percent} unit="%" />}
        {!!a.requests_per_minute && <Gauge title="Requests/min per replica" now={st?.requests_per_minute} aim={a.requests_per_minute} unit="" />}
      </div>
      {next && <p className={`text-xs ${st?.note && st.wanted > st.replicas ? 'text-amber-300' : 'text-zinc-400'}`}>{next}</p>}
    </div>
  )
}

export function ReplicasSection({ s, nodes, canEdit, onChanged }: { s: Service; nodes: Node[]; canEdit: boolean; onChanged: () => void }) {
  const a = s.autoscale
  const hostname = (id?: string) => (id ? nodes.find((n) => n.id === id)?.hostname ?? id : undefined)
  const replicas = s.replica_status ?? []
  // What it does changes every minute, which no event tells.
  useEffect(() => {
    if (!a) return
    const t = window.setInterval(onChanged, 20_000)
    return () => window.clearInterval(t)
  }, [!a]) // eslint-disable-line react-hooks/exhaustive-deps
  // The replicas that come and go are reached through those that stay.
  const pointAt = [...new Set(replicas.filter((r) => !a || r.ordinal <= a.min).map((r) => hostname(r.node_id)).filter((h): h is string => !!h))]
  const hosts = s.domains.map((d) => d.host).join(', ')
  return (
    <>
      <div className="overflow-hidden rounded-xl border border-line text-sm">
        {a && <AutoscaleNow s={s} a={a} />}
        <ReplicasForm key={JSON.stringify(a ?? s.replicas)} s={s} canEdit={canEdit} onChanged={onChanged} />
      </div>
      {replicas.length > 1 && (
        <ul className="mt-3 overflow-hidden rounded-xl border border-line text-sm">
          {replicas.map((r) => {
            const host = hostname(r.node_id)
            const [tone, label] = replicaState(r)
            const said = r.leaving ? 'gets no new visitors' : r.status?.trouble?.text ?? r.status?.message
            return (
              <li key={r.ordinal} className="flex items-center justify-between gap-4 border-b border-line px-4 py-2.5 last:border-b-0">
                <span className="min-w-0 truncate"><span className="text-zinc-200">Replica {r.ordinal}</span>{' '}
                  {host ? <span className="font-mono text-xs text-zinc-400">{host}</span> : <span className="text-zinc-500">waiting for a server</span>}</span>
                <span className="flex min-w-0 items-center gap-2 text-xs">
                  {said && <span className="truncate text-zinc-500" title={said}>{said}</span>}
                  <Pill tone={tone}>{label}</Pill>
                </span>
              </li>
            )
          })}
        </ul>
      )}
      {hosts && pointAt.length > 0 && (a ? pointAt.length > 1 : s.replicas > 1) && (
        <div className="mt-3 rounded-xl border border-line bg-raised px-4 py-3 text-xs text-zinc-400">
          Point the DNS of {hosts} at each of these servers: {pointAt.join(', ')}.
          {a && ' The replicas there always run, and pass visitors on to the others.'}
        </div>
      )}
    </>
  )
}

function ReplicasForm({ s, canEdit, onChanged }: { s: Service; canEdit: boolean; onChanged: () => void }) {
  const a = s.autoscale
  const had = {
    auto: !!a, count: String(s.replicas || 1), min: String(a?.min ?? Math.min(s.replicas || 1, MOST - 1)), max: String(a?.max ?? Math.min((s.replicas || 1) + 2, MOST)),
    byCPU: !a || !!a.cpu_percent, cpu: String(a?.cpu_percent || 70), byRequests: !!a?.requests_per_minute, requests: a?.requests_per_minute ? String(a.requests_per_minute) : '',
  }
  const [v, setV] = useState(had)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = (k: keyof typeof had, x: string | boolean) => setV((o) => ({ ...o, [k]: x }))
  // Only raising above one is blocked: a service that already has several may come down.
  const one = s.replicas <= 1 && !a
  const blocked = s.database ? `${isStorage(s) ? 'File storage' : 'A database'} runs as one container.`
    : s.spec.volumes?.length && one ? 'This app keeps folders on one server, so it runs as one replica.' : ''
  if (blocked || !canEdit) {
    return (
      <div className="px-4 py-3">
        <div className="flex items-center justify-between gap-4">
          <span className="text-zinc-500">Replicas</span>
          <span className="text-zinc-200">{a ? `Automatic, ${a.min} to ${a.max}` : s.replicas}</span>
        </div>
        {blocked && <p className="mt-2 text-xs text-zinc-500">{blocked}</p>}
      </div>
    )
  }
  const min = Number(v.min), max = Number(v.max), count = Number(v.count), cpu = Number(v.cpu), requests = Number(v.requests)
  const wrong = !v.auto ? (count < 1 || count > MOST ? `1 to ${MOST} replicas.` : '')
    : min < 1 || max > MOST ? `1 to ${MOST} replicas.`
      : max <= min ? `The second number must be higher than the first. To always run ${min}, choose Fixed number.`
        : !v.byCPU && !v.byRequests ? 'Choose what to go by: CPU, requests or both.'
          : v.byCPU && (cpu < 10 || cpu > 90) ? 'Aim for 10 to 90% CPU.'
            : v.byRequests && requests < 1 ? 'Say how many requests a minute.' : ''
  const wrongCount = v.auto && (min < 1 || max > MOST || max <= min)
  const changed = v.auto !== had.auto || (v.auto
    ? v.min !== had.min || v.max !== had.max || v.byCPU !== had.byCPU || v.byRequests !== had.byRequests || (v.byCPU && v.cpu !== had.cpu) || (v.byRequests && v.requests !== had.requests)
    : v.count !== had.count)
  const save = async () => {
    setBusy(true)
    setError('')
    try {
      if (v.auto) {
        await api.setAutoscale(s.project, s.environment, s.name, { min, max, ...(v.byCPU && { cpu_percent: cpu }), ...(v.byRequests && { requests_per_minute: requests }) })
        toast(`${s.name} now scales automatically`)
      } else {
        if (a) await api.stopAutoscale(s.project, s.environment, s.name)
        await api.scaleService(s.project, s.environment, s.name, count)
        toast(`${s.name} runs ${count} ${count === 1 ? 'replica' : 'replicas'}`)
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
    onChanged()
  }
  const cores = s.spec.cpu_millis ? s.spec.cpu_millis / 1000 : 0
  const small = (k: 'min' | 'max' | 'count' | 'cpu' | 'requests', label: string, width = 'w-16') => (
    <Input inputMode="numeric" aria-label={label} value={v[k]} disabled={busy} onChange={(e) => set(k, digits(e.target.value))} className={`${width} text-center tabular-nums`} />
  )
  const goBy = (k: 'byCPU' | 'byRequests', line: ReactNode, hint: ReactNode) => (
    <div className="flex gap-2.5">
      <Switch checked={v[k]} disabled={busy} onChange={(e) => set(k, e.target.checked)} aria-label={k === 'byCPU' ? 'Go by CPU' : 'Go by requests'} className="mt-2 shrink-0" />
      <div className="min-w-0">
        <div className={`flex flex-wrap items-center gap-2 ${v[k] ? 'text-zinc-300' : 'text-zinc-500'}`}>{line}</div>
        <p className="mt-1 text-xs text-zinc-500">{hint}</p>
      </div>
    </div>
  )
  const activity = projectPath(s.project, s.environment, '/activity')
  return (
    <form className="px-4 py-3.5" onSubmit={(e) => { e.preventDefault(); if (changed && !wrong && !busy) void save() }}>
      {/* A website without a container uses nothing to scale by. */}
      {(!s.spec.site || a) && <div role="radiogroup" aria-label="How many replicas" className="inline-flex rounded-lg border border-line bg-canvas p-0.5">
        {([[false, 'Fixed number'], [true, 'Automatic']] as const).map(([auto, label]) => (
          <button key={label} type="button" role="radio" aria-checked={v.auto === auto} disabled={busy} onClick={() => set('auto', auto)}
            className={`h-7 whitespace-nowrap rounded-md px-3 text-xs transition-colors ${v.auto === auto ? 'bg-raised text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
            {label}
          </button>
        ))}
      </div>}
      {v.auto ? (
        <div className="mt-4 space-y-4">
          <div className="flex flex-wrap items-center gap-2 text-zinc-300">Run {small('min', 'Fewest replicas')} to {small('max', 'Most replicas')} replicas, so that:</div>
          {wrongCount && <p className="-mt-2 text-xs text-amber-300">{wrong}</p>}
          {goBy('byCPU', <>each uses about {small('cpu', 'CPU percent')} % of its CPU</>,
            cores ? <>100% is its CPU limit, {cores} {cores === 1 ? 'core' : 'cores'}.</> : <>100% is one core, as it has no CPU limit. <a href="#memory-and-cpu" className="text-accent-strong underline underline-offset-2">Set one</a> if it may use more or less.</>)}
          {goBy('byRequests', <>each gets about {small('requests', 'Requests a minute')} requests/min</>,
            s.domains.length || s.path_of?.length ? 'For apps that get slow while their CPU is not busy, such as when they wait for a database.' : 'It has no domain, so DokForge sees no requests to it.')}
          <p className="text-xs text-zinc-500">
            {v.byCPU && v.byRequests ? 'When either is passed for 2 minutes' : 'When that is passed for 2 minutes'}, more replicas start on servers with room for them. They leave after 10 minutes in which fewer would do.
            {a && <> Each change is in the project's <Link to={activity} className="text-accent-strong underline underline-offset-2">Activity</Link>.</>}
          </p>
        </div>
      ) : (
        <div className={s.spec.site ? '' : 'mt-4'}>
          <div className="flex flex-wrap items-center gap-2 text-zinc-300">{s.spec.site ? 'Always keep' : 'Always run'} {small('count', 'Replicas')} {count === 1 ? 'replica' : 'replicas'}</div>
          <p className="mt-2 text-xs text-zinc-500">With 2 or more, each goes on a different server if you have enough{s.spec.site ? ', and the website stays online when one of them is down' : ''}. A deploy updates them one at a time.</p>
        </div>
      )}
      {(changed || error) && (
        <div className="mt-4 flex flex-wrap items-center justify-end gap-x-3 gap-y-2">
          {wrong && !wrongCount && <span className="mr-auto text-xs text-amber-300">{wrong}</span>}
          {error && <div className="w-full"><ErrorNote>{error}</ErrorNote></div>}
          <Button size="sm" variant="ghost" disabled={busy} onClick={() => { setV(had); setError('') }}>Cancel</Button>
          <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!changed || !!wrong}>Save</Button>
        </div>
      )}
    </form>
  )
}
