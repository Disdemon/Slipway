import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, type CronInput, type CronJob, type CronOverlap, type CronRun, type CronRunStatus, type Service } from '../api'
import { useResource } from '../live'
import { Button, Code, Confirm, ErrorNote, Field, Icon, Input, Modal, Pill, Time, duration, type Tone } from '../ui'

// Cron jobs of a service: a command on a schedule, run in a fresh container of
// the service's image.

const runTone: Record<CronRunStatus, [Tone, string]> = {
  queued: ['busy', 'Queued'],
  running: ['busy', 'Running'],
  succeeded: ['ok', 'Succeeded'],
  failed: ['bad', 'Failed'],
  timed_out: ['bad', 'Timed out'],
  skipped: ['warn', 'Skipped'],
  missed: ['warn', 'Missed'],
  cancelled: ['idle', 'Cancelled'],
}

const active = (r?: CronRun) => r?.status === 'queued' || r?.status === 'running'

const waiting = (r: CronRun) => r.status === 'queued' && !!r.held_at && !r.released_at

function RunPill({ run }: { run: CronRun }) {
  const [tone, text] = waiting(run) ? (['busy', 'Waiting'] as const) : runTone[run.status]
  return <Pill tone={tone}>{text}</Pill>
}

const overlaps: { id: CronOverlap; label: string; hint: string }[] = [
  { id: 'skip', label: 'Skip', hint: "Don't start it; record it as skipped (the default)." },
  { id: 'queue', label: 'Queue', hint: 'Start it when the running one finishes.' },
  { id: 'replace', label: 'Replace', hint: 'Stop the running one and start this one.' },
]

const presets: { label: string; cron: string }[] = [
  { label: 'Every 5 minutes', cron: '*/5 * * * *' },
  { label: 'Hourly', cron: '0 * * * *' },
  { label: 'Daily at 03:00', cron: '0 3 * * *' },
  { label: 'Weekly, Monday 03:00', cron: '0 3 * * 1' },
]

const zones = ['UTC', 'Europe/London', 'Europe/Paris', 'Europe/Berlin', 'Europe/Amsterdam', 'Europe/Madrid', 'Europe/Rome', 'Europe/Stockholm',
  'Europe/Moscow', 'Africa/Johannesburg', 'Asia/Dubai', 'Asia/Kolkata', 'Asia/Singapore', 'Asia/Shanghai', 'Asia/Tokyo', 'Asia/Seoul',
  'Australia/Sydney', 'Pacific/Auckland', 'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles',
  'America/Toronto', 'America/Sao_Paulo', 'America/Mexico_City']

const browserZone = (() => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    return ''
  }
})()

// fmt shows an instant in a zone; an unknown zone falls back to the browser's.
function fmt(iso: string, timeZone?: string): string {
  const o: Intl.DateTimeFormatOptions = { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hour12: false }
  try {
    return new Date(iso).toLocaleString(undefined, { ...o, timeZone })
  } catch {
    return new Date(iso).toLocaleString(undefined, o)
  }
}

const apiError = (e: unknown) => (e instanceof Error ? e.message : String(e))

export function CronTab({ s, deploy }: { s: Service; deploy: boolean }) {
  const { project, environment: env, name } = s
  const jobs = useResource(['crons', project, env, name], () => api.crons(project, env, name))
  const [selected, setSelected] = useState<string | null>(null)
  const [form, setForm] = useState<CronJob | 'new' | null>(null)
  const [remove, setRemove] = useState<CronJob | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const list = jobs.data ?? []

  // Jobs with a run in progress refresh until it ends.
  const anyActive = list.some((j) => active(j.last_run))
  useEffect(() => {
    if (!anyActive) return
    const t = window.setInterval(jobs.reload, 3000)
    return () => window.clearInterval(t)
  }, [anyActive, jobs.reload])

  const act = async (key: string, f: () => Promise<unknown>) => {
    setError('')
    setBusy(key)
    try {
      await f()
      jobs.reload()
    } catch (e) {
      setError(apiError(e))
    } finally {
      setBusy('')
    }
  }
  const open = list.find((j) => j.name === selected)

  if (!jobs.data) return <div className="p-6 text-sm text-zinc-500">{jobs.error ? <ErrorNote>{jobs.error}</ErrorNote> : 'Loading…'}</div>

  return (
    <div className="space-y-6 p-6">
      <Section title="Cron jobs" hint={list.length ? `${list.length} in ${env}` : undefined} actions={deploy && list.length > 0 && (
        <Button size="sm" onClick={() => setForm('new')}><Icon name="plus" className="size-3.5" /> Add cron job</Button>
      )}>
        {error && <div className="mb-3"><ErrorNote>{error}</ErrorNote></div>}
        {list.length === 0 ? (
          <div className="space-y-3 rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
            <p>A cron job runs a command on a schedule in a fresh container from this service's image, with its variables, volumes and private network.</p>
            {deploy && <Button size="sm" variant="accent" onClick={() => setForm('new')}><Icon name="plus" className="size-3.5" /> Add cron job</Button>}
          </div>
        ) : (
          <ul className="overflow-hidden rounded-xl border border-line">
            {list.map((j) => (
              <JobRow key={j.name} job={j} open={selected === j.name} deploy={deploy} busy={busy}
                onSelect={() => setSelected(selected === j.name ? null : j.name)}
                onRun={() => act(`run:${j.name}`, async () => {
                  await api.runCron(project, env, name, j.name)
                  setSelected(j.name)
                })}
                onEdit={() => setForm(j)}
                onToggle={() => act(`toggle:${j.name}`, () => api.updateCron(project, env, name, j.name, { enabled: !j.enabled }))}
                onDelete={() => setRemove(j)} />
            ))}
          </ul>
        )}
      </Section>

      {open && <Runs key={open.name} s={s} job={open} />}

      {form && (
        <CronForm job={form === 'new' ? undefined : form} taken={list.map((j) => j.name)}
          onClose={() => setForm(null)}
          onSave={async (input) => {
            if (form === 'new') {
              const made = await api.createCron(project, env, name, input)
              setSelected(made.name)
            } else {
              await api.updateCron(project, env, name, form.name, input)
            }
            jobs.reload()
          }} />
      )}
      {remove && (
        <Confirm title={`Delete ${remove.name}?`} danger confirm="Delete cron job"
          body={<>The schedule and run history of <Code>{remove.name}</Code> are removed. A run in progress is stopped.</>}
          onConfirm={async () => {
            await api.deleteCron(project, env, name, remove.name)
            if (selected === remove.name) setSelected(null)
            jobs.reload()
          }}
          onClose={() => setRemove(null)} />
      )}
    </div>
  )
}

function Section({ title, hint, actions, children }: { title: string; hint?: ReactNode; actions?: ReactNode; children: ReactNode }) {
  return (
    <section>
      <div className="mb-2.5 flex items-baseline gap-2">
        <h3 className="text-sm font-medium text-zinc-200">{title}</h3>
        {hint && <span className="text-xs text-zinc-500">{hint}</span>}
        {actions && <div className="ml-auto flex items-center gap-1.5">{actions}</div>}
      </div>
      {children}
    </section>
  )
}

function JobRow({ job: j, open, deploy, busy, onSelect, onRun, onEdit, onToggle, onDelete }: {
  job: CronJob
  open: boolean
  deploy: boolean
  busy: string
  onSelect: () => void
  onRun: () => void
  onEdit: () => void
  onToggle: () => void
  onDelete: () => void
}) {
  const next = j.next_runs[0]
  return (
    <li className={`border-b border-line last:border-b-0 ${open ? 'bg-hover/40' : ''}`}>
      <button type="button" onClick={onSelect} aria-expanded={open} aria-label={`${j.name}, show runs`}
        className="flex w-full items-start gap-3 px-4 py-3 text-left hover:bg-hover/60">
        <div className="min-w-0 flex-1 space-y-1">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span className="font-medium text-zinc-100">{j.name}</span>
            {!j.enabled && <Pill>disabled</Pill>}
            <span className="font-mono text-xs text-zinc-300">{j.schedule}</span>
            <span className="text-xs text-zinc-500">{j.timezone}</span>
          </div>
          <div className="truncate font-mono text-xs text-zinc-500" title={j.command}>{j.command}</div>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-zinc-500">
            <span>Next: {next ? <time dateTime={next} title={`${fmt(next, j.timezone)} (${j.timezone})\n${fmt(next)} (your time)`}><Time iso={next} /></time> : <span>{j.enabled ? '—' : 'not scheduled'}</span>}</span>
            <span className="flex items-center gap-1.5">Last:{' '}
              {j.last_run ? <><RunPill run={j.last_run} /> <Time iso={j.last_run.finished_at ?? j.last_run.started_at ?? j.last_run.created_at} /></> : <span>never run</span>}
            </span>
          </div>
        </div>
        <Icon name="chevron" className={`mt-1 size-3.5 text-zinc-500 transition-transform ${open ? 'rotate-180' : ''}`} />
      </button>
      {deploy && (
        <div className="flex flex-wrap items-center gap-1 px-4 pb-2.5">
          <Button size="sm" variant="ghost" busy={busy === `run:${j.name}`} onClick={onRun} aria-label={`Run ${j.name} now`}>Run now</Button>
          <Button size="sm" variant="ghost" onClick={onEdit} aria-label={`Edit ${j.name}`}>Edit</Button>
          <Button size="sm" variant="ghost" busy={busy === `toggle:${j.name}`} onClick={onToggle} aria-label={`${j.enabled ? 'Disable' : 'Enable'} ${j.name}`}>
            {j.enabled ? 'Disable' : 'Enable'}
          </Button>
          <Button size="sm" variant="ghost" onClick={onDelete} aria-label={`Delete ${j.name}`}><Icon name="trash" className="size-3.5" /> Delete</Button>
        </div>
      )}
    </li>
  )
}

const triggerText = (r: CronRun) => (r.trigger === 'schedule' ? 'Scheduled' : r.trigger === 'manual' ? 'Manual' : 'Retry') + (r.attempt > 1 ? ` · retry ${r.attempt}` : '')

function Runs({ s, job }: { s: Service; job: CronJob }) {
  const { project, environment: env, name } = s
  const runs = useResource(['cron-runs', project, env, name, job.name], () => api.cronRuns(project, env, name, job.name), { again: `${job.last_run?.number} ${job.last_run?.status}` })
  const nodes = useResource(['nodes'], api.nodes)
  const [picked, setPicked] = useState<number | null>(null)
  const list = runs.data ?? []
  const anyActive = list.some(active)
  useEffect(() => {
    if (!anyActive) return
    const t = window.setInterval(runs.reload, 3000)
    return () => window.clearInterval(t)
  }, [anyActive, runs.reload])
  const host = (id?: string) => (id ? nodes.data?.find((n) => n.id === id)?.hostname ?? id : '—')
  const next = job.next_runs

  return (
    <Section title={`Runs of ${job.name}`} hint="newest first, up to 100">
      {next.length > 0 && (
        <p className="mb-2.5 text-xs text-zinc-500">
          Next: {next.slice(0, 3).map((t, i) => <span key={t}>{i > 0 && ', '}<time dateTime={t} title={`${fmt(t)} (your time)`}>{fmt(t, job.timezone)}</time></span>)} <span>({job.timezone})</span>
        </p>
      )}
      {runs.error && !runs.data ? <ErrorNote>{runs.error}</ErrorNote> : list.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-6 text-center text-sm text-zinc-500">{runs.data ? 'No runs yet.' : 'Loading…'}</div>
      ) : (
        <div className="overflow-x-auto rounded-xl border border-line">
          <table className="w-full text-left text-sm">
            <thead>
              <tr className="border-b border-line text-xs text-zinc-500">
                <th scope="col" className="px-4 py-2 font-medium">Run</th>
                <th scope="col" className="px-2 py-2 font-medium">Trigger</th>
                <th scope="col" className="px-2 py-2 font-medium">Status</th>
                <th scope="col" className="px-2 py-2 font-medium">When</th>
                <th scope="col" className="px-2 py-2 font-medium">Took</th>
                <th scope="col" className="px-2 py-2 font-medium">Exit</th>
                <th scope="col" className="px-4 py-2 font-medium">Server</th>
              </tr>
            </thead>
            <tbody>
              {list.map((r) => {
                const sel = picked === r.number
                return (
                  <RunRow key={r.number} run={r} selected={sel} host={host(r.node_id)} onPick={() => setPicked(sel ? null : r.number)}
                    detail={sel ? <RunOutput s={s} job={job.name} run={r} /> : null} />
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </Section>
  )
}

function RunRow({ run: r, selected, host, onPick, detail }: { run: CronRun; selected: boolean; host: string; onPick: () => void; detail: ReactNode }) {
  const when = r.started_at ?? r.scheduled_for ?? r.created_at
  const cell = 'px-2 py-2 text-xs text-zinc-400'
  return (
    <>
      <tr className={`cursor-pointer border-b border-line last:border-b-0 hover:bg-hover/60 ${selected ? 'bg-hover/60' : ''}`} onClick={onPick}>
        <td className="px-4 py-2">
          <button type="button" aria-expanded={selected} onClick={(e) => { e.stopPropagation(); onPick() }}
            className="font-mono text-xs text-zinc-300 focus-visible:outline-2 focus-visible:outline-accent">#{r.number}<span className="sr-only">, show output</span></button>
        </td>
        <td className={cell}>{triggerText(r)}</td>
        <td className="px-2 py-2"><RunPill run={r} /></td>
        <td className={cell}><Time iso={when} /></td>
        <td className={`${cell} tabular-nums`}>{r.started_at ? duration(r.started_at, r.finished_at ?? (active(r) ? new Date().toISOString() : undefined)) : '–'}</td>
        <td className={`${cell} font-mono`}>{r.exit_code ?? '–'}</td>
        <td className="px-4 py-2 text-xs text-zinc-400">{host}</td>
      </tr>
      {selected && <tr className="border-b border-line last:border-b-0"><td colSpan={7} className="p-0">{detail}</td></tr>}
    </>
  )
}

function RunOutput({ s, job, run }: { s: Service; job: string; run: CronRun }) {
  const { project, environment: env, name } = s
  const res = useResource(['cron-run', project, env, name, job, run.number], () => api.cronRun(project, env, name, job, run.number), { again: run.status })
  const live = active(res.data ?? run)
  useEffect(() => {
    if (!live) return
    const t = window.setInterval(res.reload, 3000)
    return () => window.clearInterval(t)
  }, [live, res.reload])
  const ref = useRef<HTMLPreElement>(null)
  const follow = useRef(true)
  useEffect(() => {
    const el = ref.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [res.data?.output])
  const r = res.data ?? run
  if (res.error && !res.data) return <div className="border-t border-line p-4"><ErrorNote>{res.error}</ErrorNote></div>
  return (
    <div className="border-t border-line">
      {r.message && <div className="px-4 py-2 text-xs text-zinc-400">{r.message}</div>}
      {r.hold && <div className="px-4 py-2 text-xs text-zinc-400">{r.hold.charAt(0).toUpperCase() + r.hold.slice(1)}.</div>}
      <pre ref={ref} tabIndex={0} aria-label={`Output of run #${run.number}`} onScroll={(e) => {
        const el = e.currentTarget
        follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
      }} className="max-h-80 overflow-auto whitespace-pre-wrap break-words bg-sunken px-4 py-3 font-mono text-xs leading-relaxed text-zinc-300">
        {!res.data ? 'Loading…' : res.data.output || (active(r) ? 'Waiting for output…' : 'No output.')}
      </pre>
    </div>
  )
}

function CronForm({ job, taken, onClose, onSave }: { job?: CronJob; taken: string[]; onClose: () => void; onSave: (c: CronInput) => Promise<void> }) {
  const [name, setName] = useState(job?.name ?? '')
  const [schedule, setSchedule] = useState(job?.schedule ?? '0 3 * * *')
  const [timezone, setTimezone] = useState(job?.timezone ?? 'UTC')
  const [command, setCommand] = useState(job?.command ?? '')
  const [overlap, setOverlap] = useState<CronOverlap>(job?.overlap ?? 'skip')
  const [minutes, setMinutes] = useState(String(Math.round((job?.timeout_seconds ?? 3600) / 60)))
  const [retries, setRetries] = useState(String(job?.retries ?? 0))
  const [enabled, setEnabled] = useState(job?.enabled ?? true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  // The next runs, asked of slipd a moment after typing stops.
  const [preview, setPreview] = useState<{ runs: string[]; error: string; loading: boolean }>({ runs: [], error: '', loading: true })
  useEffect(() => {
    let stale = false
    setPreview((p) => ({ ...p, loading: true }))
    const t = window.setTimeout(() => {
      api.cronPreview(schedule.trim(), timezone.trim() || 'UTC')
        .then((runs) => !stale && setPreview({ runs, error: '', loading: false }))
        .catch((e: unknown) => !stale && setPreview({ runs: [], error: apiError(e), loading: false }))
    }, 350)
    return () => {
      stale = true
      window.clearTimeout(t)
    }
  }, [schedule, timezone])

  const zone = timezone.trim() || 'UTC'
  const submit = async (ev: FormEvent) => {
    ev.preventDefault()
    setError('')
    if (!job) {
      if (!/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name)) return setError('Give the job a name: lowercase letters, digits and dashes.')
      if (taken.includes(name)) return setError(`This service already has a cron job called ${name}.`)
    }
    if (!command.trim()) return setError('Give the job a command to run.')
    const mins = Number(minutes)
    if (!Number.isFinite(mins) || mins < 1 || mins > 1440) return setError('The timeout is 1 to 1440 minutes.')
    const retry = Number(retries)
    if (!Number.isInteger(retry) || retry < 0 || retry > 5) return setError('Retries are 0 to 5.')
    const body: CronInput = { schedule: schedule.trim(), timezone: zone, command: command.trim(), overlap, timeout_seconds: Math.round(mins * 60), retries: retry, enabled }
    if (!job) body.name = name
    setBusy(true)
    try {
      await onSave(body)
      onClose()
    } catch (e) {
      setError(apiError(e))
      setBusy(false)
    }
  }
  const zoneList = [...new Set([browserZone, ...zones].filter(Boolean))]
  const o = overlaps.find((x) => x.id === overlap)!

  return (
    <Modal wide title={job ? `Edit ${job.name}` : 'Add cron job'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        {!job && (
          <Field label="Name" hint="Lowercase letters, digits and dashes. It cannot be changed later.">
            <Input mono value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="nightly-cleanup" />
          </Field>
        )}
        <div className="space-y-1.5">
          <div className="grid gap-3 sm:grid-cols-[1fr_12rem]">
            <Field label="Schedule" hint={preview.error ? <span className="text-rose-300">{preview.error}</span> : '5 fields (minute hour day month weekday) or @hourly, @daily, @weekly, @monthly, @yearly.'}>
              <Input mono value={schedule} onChange={(e) => setSchedule(e.target.value)} aria-invalid={!!preview.error} placeholder="0 3 * * *" />
            </Field>
            <Field label="Timezone">
              <Input mono value={timezone} onChange={(e) => setTimezone(e.target.value)} list="cron-zones" placeholder="UTC" />
              <datalist id="cron-zones">{zoneList.map((z) => <option key={z} value={z} />)}</datalist>
            </Field>
          </div>
          <div className="flex flex-wrap gap-1.5" role="group" aria-label="Schedule presets">
            {presets.map((p) => (
              <button key={p.cron} type="button" onClick={() => setSchedule(p.cron)} aria-pressed={schedule.trim() === p.cron}
                className={`rounded-lg border px-2 py-1 text-xs hover:border-accent/60 ${schedule.trim() === p.cron ? 'border-accent bg-accent/10 text-zinc-100' : 'border-line bg-raised text-zinc-300'}`}>
                {p.label} <span className="font-mono text-zinc-500">{p.cron}</span>
              </button>
            ))}
          </div>
        </div>
        <div className="rounded-lg border border-line bg-canvas/40 px-3 py-2 text-xs" aria-live="polite">
          <div className="mb-1 font-medium text-zinc-400">Next runs</div>
          {preview.error ? <span className="text-zinc-500">No runs until the schedule is valid.</span>
            : preview.runs.length === 0 ? <span className="text-zinc-500">{preview.loading ? 'Checking…' : 'None.'}</span> : (
              <ul className={`space-y-0.5 ${preview.loading ? 'opacity-50' : ''}`}>
                {preview.runs.slice(0, 5).map((t) => (
                  <li key={t} className="flex justify-between gap-3 text-zinc-300">
                    <span>{fmt(t, zone)} <span className="text-zinc-500">{zone}</span></span>
                    {zone !== browserZone && browserZone && <span className="text-zinc-500">{fmt(t)} your time</span>}
                  </li>
                ))}
              </ul>
            )}
        </div>
        <Field label="Command" hint="Runs with /bin/sh -c when it uses shell syntax such as pipes, && or $VARS; otherwise directly, so images without a shell work.">
          <Input mono value={command} onChange={(e) => setCommand(e.target.value)} placeholder="node scripts/cleanup.js" />
        </Field>
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label="If still running" hint={o.hint}>
            <select value={overlap} onChange={(e) => setOverlap(e.target.value as CronOverlap)}
              className="h-8 w-full rounded-lg border border-line bg-raised px-2.5 text-sm text-zinc-100 outline-none focus:border-accent">
              {overlaps.map((x) => <option key={x.id} value={x.id}>{x.label}</option>)}
            </select>
          </Field>
          <Field label="Timeout (minutes)" hint="1 to 1440">
            <Input mono inputMode="numeric" value={minutes} onChange={(e) => setMinutes(e.target.value.replace(/\D/g, ''))} />
          </Field>
          <Field label="Retries" hint="0 to 5, with backoff">
            <Input mono inputMode="numeric" value={retries} onChange={(e) => setRetries(e.target.value.replace(/\D/g, ''))} />
          </Field>
        </div>
        <label className="flex items-center gap-2 text-sm text-zinc-400">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled
        </label>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button type="button" variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy} disabled={!!preview.error}>{job ? 'Save' : 'Add cron job'}</Button>
        </div>
      </form>
    </Modal>
  )
}
