import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, can, type Diagnosis, type Plan, type Service } from '../api'
import { useResource } from '../live'
import { askOf, localTime, usualAsk, type Ask, type LogPlace } from '../logs'
import { Markdown } from '../Markdown'
import { useMe } from '../me'
import { Link, servicePath } from '../router'
import { Button, Card, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Status, Time, duration, type Tone, Loading } from '../ui'
import { LastHour } from './LogBars'
import { LogHistory, LogSwitch } from './LogHistory'
import { LogTable, OutputLines, linesOf, useStick } from './LogLines'
import { PlanCard } from './Plans'

// Logs and AI diagnosis: see docs/adr/0013-ai-diagnosis.md. The fixes the
// AI proposes after a diagnosis are plans: docs/adr/0039-ai-actions.md.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// lastStamp is the timestamp the last line of logs starts with.
function lastStamp(logs: string): string {
  const lines = logs.trimEnd().split('\n')
  const stamp = lines[lines.length - 1]?.split(' ', 1)[0] ?? ''
  return /^\d{4}-\d\d-\d\dT/.test(stamp) ? stamp : ''
}

const MAX_SHOWN = 2000

// LogsTab shows a service's output, read from its server: live, by asking
// for the lines after the last one shown, or what is stored of it.
export function LogsTab({ s }: { s: Service }) {
  // A link to some requests, as the Metrics tab has, opens with them.
  // Nothing of a website without a container writes any but its visitors.
  const site = !!s.spec.site
  const [start, setStart] = useState(() => askOf(window.location.search) ?? (site ? { ...usualAsk, source: 'http' as const } : undefined))
  const [view, setView] = useState<'live' | 'history'>(start ? 'history' : 'live')
  const place = useMemo(() => ({ project: s.project, environment: s.environment, service: s.name }), [s.project, s.environment, s.name])
  const onAsk = useCallback((a: Partial<Ask>) => {
    setStart({ ...usualAsk, ...a })
    setView('history')
  }, [])
  const tabs = site ? null : <LogSwitch view={view} onChange={(v) => { setStart(undefined); setView(v) }} />
  return (
    <div className="flex h-full min-h-96 flex-col gap-3 p-4 sm:p-6">
      {start?.title && view === 'history' && (
        <div className="flex flex-wrap items-baseline gap-x-3 text-sm">
          <h3 className="min-w-0 break-words font-medium text-zinc-200">{start.title}</h3>
          <Link to={servicePath(s.project, s.environment, s.name, 'metrics')} className="text-xs text-accent-strong hover:underline">Back to traffic</Link>
        </div>
      )}
      {view === 'live' ? <LiveLogs s={s} place={place} tabs={tabs} onAsk={onAsk} /> : <LogHistory place={place} name={s.name} tabs={tabs} start={start} />}
    </div>
  )
}

function LiveLogs({ s, place, tabs, onAsk }: { s: Service; place: LogPlace; tabs: ReactNode; onAsk: (a: Partial<Ask>) => void }) {
  const { project, environment: env, name } = s
  const [live, setLive] = useState(true)
  const [draft, setDraft] = useState('')
  const [query, setQuery] = useState('')
  const [nonce, setNonce] = useState(0)
  const logs = useResource(['logs', project, env, name, 500, query], () => api.logs(project, env, name, { lines: 500, q: query }), { keep: 4, again: nonce })
  // more holds the lines that arrived since, after logs.data.
  const [more, setMore] = useState('')
  const [lost, setLost] = useState('')
  const base = logs.data?.logs ?? ''
  useEffect(() => setMore(''), [logs.data])
  const text = base && more && !base.endsWith('\n') ? `${base}\n${more}` : base + more
  const textRef = useRef(text)
  textRef.current = text
  const { lines, keys } = useMemo(() => linesOf(text), [text])
  const stick = useStick()
  const l = logs.data
  const running = !!l?.container_state

  useEffect(() => {
    if (!live || !running) return
    let stopped = false
    let asking = false
    const poll = async () => {
      // A tab in the background asks for nothing, and catches up on return.
      if (asking || document.hidden) return
      asking = true
      const from = textRef.current
      const since = lastStamp(from) || new Date(Date.now() - 2000).toISOString()
      try {
        const r = await api.logs(project, env, name, { lines: 1000, since, q: query })
        // What is shown may have been fetched again meanwhile.
        if (!stopped && r.logs && textRef.current === from) {
          setMore((m) => {
            const all = (m + r.logs).split('\n')
            return all.length > MAX_SHOWN ? all.slice(-MAX_SHOWN).join('\n') : all.join('\n')
          })
        }
        if (!stopped) setLost('')
      } catch (e) {
        if (!stopped) setLost(message(e))
      }
      asking = false
    }
    const t = window.setInterval(poll, 2000)
    return () => {
      stopped = true
      window.clearInterval(t)
    }
  }, [live, running, project, env, name, query])

  // Typing searches once it settles.
  useEffect(() => {
    const t = window.setTimeout(() => setQuery(draft.trim()), 350)
    return () => window.clearTimeout(t)
  }, [draft])

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        {tabs}
        <div className="relative min-w-40 flex-1" role="search">
          <Icon name="search" className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-zinc-500" />
          <input value={draft} onChange={(e) => setDraft(e.target.value)} maxLength={200} placeholder="Search the last 5,000 lines" aria-label="Search output"
            className="h-7 w-full rounded-lg border border-line bg-raised pl-8 pr-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-500 focus:border-accent" />
        </div>
        <Button size="sm" aria-pressed={live} disabled={!running} title={live ? 'New lines appear by themselves. Click to hold still.' : 'Show new lines again'}
          onClick={() => { if (!live) { setNonce((n) => n + 1); stick.toEnd() } setLive(!live) }}>
          <span aria-hidden className={`size-1.5 rounded-full ${live && running && !lost ? 'animate-pulse bg-emerald-400' : 'bg-zinc-500'}`} />
          {live ? 'Pause' : 'Resume'}
        </Button>
        {text.trim() && <CopyButton text={text} label="Copy all" />}
      </div>
      <LastHour place={place} onAsk={onAsk} />
      {logs.error && <ErrorNote>{logs.error}</ErrorNote>}
      {lost && <ErrorNote>New lines stopped coming in, trying again: {lost}</ErrorNote>}
      {l?.container_state && l.container_state !== 'running' && <p className="text-xs text-amber-300">The container is {l.container_state}. This is the end of its output.</p>}
      {l?.failed_deploy ? (
        <details open className="shrink-0 rounded-xl border border-rose-500/25">
          <summary className="cursor-pointer px-3 py-2 text-xs text-zinc-300">Deploy #{l.failed_deploy} failed. The end of its output:</summary>
          <div className="max-h-56 overflow-auto border-t border-rose-500/25 bg-canvas py-2 font-mono text-xs leading-relaxed">
            {l.failed_logs?.trim() ? <OutputLines text={l.failed_logs} /> : <p className="px-3 text-zinc-500">It printed nothing.</p>}
          </div>
        </details>
      ) : null}
      {!l ? !logs.error && <Loading className="" /> : !running ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">Nothing is running, so there is no live output. History has what was printed before.</div>
      ) : (
        <LogTable stick={stick} label={`Output of ${name}`} keep={`${project}/${env}/${name}`} lines={lines} keys={keys} mark={query} onFilter={(filters) => onAsk({ filters })}
          onAround={(o) => onAsk({ range: 'custom', from: localTime(Date.parse(o.time!) - 30_000), to: localTime(Date.parse(o.time!) + 31_000), source: 'all' })}>
          <p className="px-4 py-6 text-center font-sans text-sm text-zinc-500">{query ? `No line has “${query}”.` : live ? 'Nothing printed yet. New lines appear here by themselves.' : 'Nothing printed yet.'}</p>
        </LogTable>
      )}
    </>
  )
}

export type DiagnoseStart = { subject?: 'deploy' | 'build'; number?: number }

const subjectLabel = (d: Diagnosis) => (d.subject === 'service' ? 'the service now' : `${d.subject} #${d.subject_number}`)

const statusTone: Record<Diagnosis['status'], Tone> = { running: 'busy', succeeded: 'ok', failed: 'bad' }

// DiagnosisTab asks the AI why a deploy or build failed, and keeps its
// answers. The diagnosis only reads; the fix it proposes after is a plan,
// which runs only as policies or a person allow.
export function DiagnosisTab({ s, start, onStarted }: {
  s: Service
  // start asks for a diagnosis on opening: of a deploy or build, or with no
  // subject, of whatever failed last.
  start?: DiagnoseStart | null
  onStarted: () => void
}) {
  const { project, environment: env, name } = s
  const list = useResource(['diagnoses', project, env, name], () => api.diagnoses(project, env, name))
  const plans = useResource(['plans', project, { environment: env, service: name, limit: 50 }], () => api.plans(project, { environment: env, service: name, limit: 50 }))
  const ai = useResource(['ai-settings'], api.aiSettings)
  const [open, setOpen] = useState<number | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const items = list.data ?? []
  const running = items.some((d) => d.status === 'running')
  const shown = open ?? items[0]?.number ?? null

  const run = async (subject?: { subject: 'deploy' | 'build' | 'service'; number?: number }) => {
    setError('')
    setBusy(true)
    try {
      const d = await api.startDiagnosis(project, env, name, subject)
      setOpen(d.number)
      list.reload()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  // Opened from a Diagnose button: start straight away.
  useEffect(() => {
    if (start && ai.data?.configured) {
      onStarted()
      void run(start.subject ? { subject: start.subject, number: start.number } : undefined)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [start, ai.data?.configured])

  if (ai.data && !ai.data.configured) {
    return (
      <div className="p-6">
        <div className="rounded-xl border border-line bg-raised/40 p-5 text-sm">
          <div className="flex items-center gap-2 font-medium text-zinc-200"><Icon name="sparkle" className="size-4 text-accent-strong" /> Diagnose with AI</div>
          <p className="mt-2 text-zinc-400">
            Claude reads this service's deploys, config changes, build log and recent output, explains what went wrong, and proposes a fix you can approve.
            Add your Anthropic API key in <Link to="/settings#ai" className="text-accent-strong underline underline-offset-2">Settings</Link> first.
          </p>
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-5 p-6">
      <div className="flex items-start gap-3">
        <p className="min-w-0 flex-1 text-sm text-zinc-400">
          Claude reads this service's deploys, config changes, build log and recent output, with secrets taken out, and explains what went wrong.
          It then proposes a fix of safe, undoable steps, which runs only if a policy allows it or someone approves.
        </p>
        <Button size="sm" variant="accent" busy={busy} disabled={running} onClick={() => void run()}>
          <Icon name="sparkle" className="size-3.5" /> Diagnose
        </Button>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {list.error && <ErrorNote>{list.error}</ErrorNote>}
      {!list.data ? !list.error && <Loading rows={2} className="" /> : items.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
          No diagnoses yet. Diagnose looks at the newest failed deploy or build, or the service as it is.
        </div>
      ) : (
        <ul className="space-y-2">
          {items.map((d) => (
            <li key={d.number} className="rounded-xl border border-line bg-raised/40">
              <button type="button" onClick={() => setOpen(shown === d.number ? -1 : d.number)} aria-expanded={shown === d.number}
                className="flex w-full items-center gap-3 px-4 py-2.5 text-left text-sm">
                <span className="shrink-0"><Status tone={statusTone[d.status]}><span className="font-medium">#{d.number}</span></Status></span>
                <span className="min-w-0 truncate text-zinc-300">{subjectLabel(d)}</span>
                <span className="ml-auto flex shrink-0 items-center gap-3 whitespace-nowrap text-xs text-zinc-500">
                  {d.status === 'running' ? 'thinking…' : d.finished_at && <span className="max-sm:hidden">{duration(d.created_at, d.finished_at)}</span>}
                  <Time iso={d.created_at} />
                  <Icon name="chevron" className={`size-3.5 transition-transform ${shown === d.number ? 'rotate-180' : ''}`} />
                </span>
              </button>
              {shown === d.number && <DiagnosisBody s={s} d={d} plan={plans.data?.find((p) => p.diagnosis_number === d.number && !p.code)}
                fix={plans.data?.find((p) => p.diagnosis_number === d.number && p.code)} />}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

// repoOf is a service's repository and branch, without the host.
const repoOf = (s: Service) => `${s.git!.repository.replace(/^https?:\/\/[^/]+\//, '').replace(/\.git$/, '')} (${s.git!.branch})`

// CodeFix has the AI write a fix of the app's code, and shows the one it
// wrote (ADR-118).
function CodeFix({ s, d, blamed, fix, first }: { s: Service; d: Diagnosis; blamed: boolean; fix?: Plan; first?: Plan }) {
  const me = useMe()
  const role = me ?? { role: 'viewer' as const }
  const over = !fix || ['no_action', 'denied', 'expired', 'undone'].includes(fix.status) || (fix.status === 'failed' && !fix.steps.some((x) => x.status === 'done'))
  const offer = over && !!s.git && !s.preview && can(role, 'developer')
  const access = useResource(['code-fix', s.project, s.environment, s.name, offer], async () => (offer ? api.codeFixAccess(s.project, s.environment, s.name) : undefined))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const write = async () => {
    setError('')
    setBusy(true)
    try {
      await api.writeFix(s.project, s.environment, s.name, d.number)
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  const a = access.data
  return (
    <>
      {fix && <PlanCard plan={fix} first={first} />}
      {offer && a && (blamed || a.available) && (
        <div className="space-y-2 rounded-xl border border-line bg-canvas/60 px-4 py-3">
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
            <div className="min-w-0 flex-1 basis-64">
              <p className="text-sm font-medium text-zinc-200">{blamed ? 'A lasting fix needs a change of the code' : 'Should the code change?'}</p>
              <p className="text-xs text-zinc-400">
                {a.available
                  ? <>Claude reads {repoOf(s)} and writes it. You read the change, and a pull request opens only if you approve it. It takes a few minutes and more API credit than a diagnosis. The files it reads go to Anthropic, with secrets taken out.</>
                  : <>{a.why}. {a.link && (a.link.startsWith('/')
                    ? can(role, 'admin') ? <Link to={a.link} className="text-accent-strong underline underline-offset-2">{a.link_text}</Link> : 'An admin can connect it in Settings.'
                    : <a href={a.link} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">{a.link_text}</a>)}</>}
              </p>
            </div>
            {a.available && (
              <Button size="sm" variant={blamed && !fix ? 'accent' : 'secondary'} busy={busy} onClick={() => void write()}>
                <Icon name="sparkle" className="size-3.5" /> {fix ? 'Write it again' : 'Write the fix'}
              </Button>
            )}
          </div>
          {error && <ErrorNote>{error}</ErrorNote>}
        </div>
      )}
    </>
  )
}

function DiagnosisBody({ s, d, plan, fix }: { s: Service; d: Diagnosis; plan?: Plan; fix?: Plan }) {
  const [prompt, setPrompt] = useState<string | null>(null)
  const [error, setError] = useState('')
  const showPrompt = async () => {
    if (prompt !== null) return setPrompt(null)
    try {
      setPrompt((await api.diagnosis(s.project, s.environment, s.name, d.number)).prompt ?? '')
    } catch (e) {
      setError(message(e))
    }
  }
  return (
    <div className="space-y-3 border-t border-line px-4 py-3">
      {d.status === 'running' && <div className="flex items-center gap-2 text-sm text-zinc-400"><span className="size-3 animate-spin rounded-full border-2 border-current border-t-transparent" /> Gathering the evidence and asking {d.model || 'Claude'}…</div>}
      {d.status === 'failed' && <ErrorNote>{d.message}</ErrorNote>}
      {d.status === 'succeeded' && <Markdown text={d.result ?? ''} />}
      {d.status === 'succeeded' && plan && plan.status !== 'no_action' && <PlanCard plan={plan} />}
      {d.status === 'succeeded' && plan?.status === 'no_action' && plan.summary && (
        <p className="rounded-lg border border-line bg-canvas/60 px-3 py-2 text-xs text-zinc-400"><Icon name="sparkle" className="mr-1.5 inline size-3 text-accent-strong" />{plan.summary}</p>
      )}
      {d.status === 'succeeded' && <CodeFix s={s} d={d} blamed={!!plan?.code_fix} fix={fix} first={plan?.status === 'proposed' ? plan : undefined} />}
      {d.status !== 'running' && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-zinc-500">
          {d.model && <span>{d.model}</span>}
          {d.input_tokens ? <span>{d.input_tokens.toLocaleString()} tokens in, {(d.output_tokens ?? 0).toLocaleString()} out</span> : null}
          {d.alert_id ? <Link to="/alerts" className="hover:text-zinc-200">started by alert #{d.alert_id}</Link> : d.requested_by && <span>asked by {d.requested_by}</span>}
          <button type="button" onClick={showPrompt} className="ml-auto text-zinc-400 hover:text-zinc-100">{prompt === null ? 'What was sent' : 'Hide what was sent'}</button>
        </div>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
      {prompt !== null && (
        <pre className="max-h-96 overflow-auto rounded-lg border border-line bg-canvas p-3 font-mono text-xs whitespace-pre-wrap break-all text-zinc-400">{prompt || '(nothing was sent)'}</pre>
      )}
    </div>
  )
}

const models = [
  { id: 'claude-opus-5-6', label: 'Claude Opus 5.6 (recommended)' },
  { id: 'claude-sonnet-5-6', label: 'Claude Sonnet 5.6 (cheaper)' },
  { id: 'claude-haiku-5-5', label: 'Claude Haiku 5.5 (cheapest)' },
  { id: 'claude-opus-5-5', label: 'Claude Opus 5.5 (for accounts with zero data retention)' },
]

// AICard sets the AI provider in Settings.
export function AICard() {
  const res = useResource(['ai-settings'], api.aiSettings)
  const [editing, setEditing] = useState(false)
  const [remove, setRemove] = useState(false)
  const a = res.data
  return (
    <Card title="AI diagnosis" actions={a?.configured && !editing && (
      <>
        <Button size="sm" variant="ghost" onClick={() => setEditing(true)}>Change</Button>
        <Button size="sm" variant="ghost" onClick={() => setRemove(true)}>Remove</Button>
      </>
    )}>
      <div className="px-5 py-4">
        {!a ? <Loading rows={2} className="" /> : editing || !a.configured ? (
          <AIForm current={a.configured ? a.model : undefined} onDone={() => { setEditing(false); res.reload() }} onCancel={a.configured ? () => setEditing(false) : undefined} />
        ) : (
          <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-1.5 text-sm">
            <dt className="text-zinc-500">Provider</dt><dd>Anthropic</dd>
            <dt className="text-zinc-500">Model</dt><dd className="font-mono text-xs">{a.model}</dd>
            <dt className="text-zinc-500">API key</dt><dd className="text-zinc-400">set, never shown</dd>
          </dl>
        )}
      </div>
      {remove && (
        <Confirm title="Remove the AI provider?" danger confirm="Remove"
          body="DokForge forgets the API key. Diagnoses already made stay."
          onConfirm={async () => {
            await api.deleteAISettings()
            res.reload()
          }}
          onClose={() => setRemove(false)} />
      )}
    </Card>
  )
}

function AIForm({ current, onDone, onCancel }: { current?: string; onDone: () => void; onCancel?: () => void }) {
  const [model, setModel] = useState(current ?? models[0].id)
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.setAISettings({ provider: 'anthropic', model, api_key: key.trim() || undefined })
      onDone()
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="space-y-3">
      <p className="text-sm text-zinc-400">
        When a deploy or build fails, or an alert fires, Claude reads what happened and proposes a fix: safe, undoable steps that run only as the policies below allow.
        It uses your own Anthropic API key. Secrets are taken out before anything is sent.
      </p>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label="Model">
          <select value={model} onChange={(e) => setModel(e.target.value)}
            className="h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-100 outline-none focus:border-accent">
            {models.some((m) => m.id === model) ? null : <option value={model}>{model}</option>}
            {models.map((m) => <option key={m.id} value={m.id}>{m.label}</option>)}
          </select>
        </Field>
        <Field label="Anthropic API key" hint={current ? 'Leave empty to keep the current key.' : <>From <a href="https://console.anthropic.com/settings/keys" target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">console.anthropic.com</a>.</>}>
          <Input type="password" mono value={key} onChange={(e) => setKey(e.target.value)} placeholder={current ? '••••••••' : 'sk-ant-…'} autoComplete="off" required={!current} />
        </Field>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-2">
        {onCancel && <Button variant="ghost" onClick={onCancel}>Cancel</Button>}
        <Button type="submit" variant="accent" busy={busy}>Check and save</Button>
      </div>
    </form>
  )
}
