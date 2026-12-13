import { useEffect, useRef, useState, type FormEvent, type ReactNode, type Ref } from 'react'
import { api, type Diagnosis, type Plan, type Service } from '../api'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, Card, Confirm, ErrorNote, Field, Icon, Input, Pill, Status, Tabs, Time, duration, type Tone } from '../ui'
import { LogHistory } from './LogHistory'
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

const MAX_SHOWN = 5000

// LogsTab shows the end of a service's output, read from its node: follows
// it by asking for the lines after the last one shown, and searches it.
export function LogsTab({ s }: { s: Service }) {
  const [view, setView] = useState<'live' | 'history'>('live')
  return (
    <div className="space-y-4 p-6">
      <Tabs tabs={[{ id: 'live', label: 'Live' }, { id: 'history', label: 'History' }]} value={view} onChange={setView} />
      {view === 'live' ? <LiveLogs s={s} /> : <LogHistory s={s} />}
    </div>
  )
}

function LiveLogs({ s }: { s: Service }) {
  const { project, environment: env, name } = s
  const [lines, setLines] = useState(200)
  const [follow, setFollow] = useState(false)
  const [draft, setDraft] = useState('')
  const [query, setQuery] = useState('')
  const [nonce, setNonce] = useState(0)
  const logs = useResource(() => api.logs(project, env, name, { lines, q: query }), [project, env, name, lines, query, nonce])
  // more holds lines that arrived while following, after logs.data.
  const [more, setMore] = useState('')
  const [followError, setFollowError] = useState('')
  const box = useRef<HTMLPreElement>(null)
  const base = logs.data?.logs ?? ''
  useEffect(() => setMore(''), [base])
  const text = base + more
  const textRef = useRef(text)
  textRef.current = text

  useEffect(() => {
    if (!follow) return
    let stopped = false
    const poll = async () => {
      const since = lastStamp(textRef.current) || new Date(Date.now() - 2000).toISOString()
      try {
        const r = await api.logs(project, env, name, { lines: 1000, since, q: query })
        if (!stopped && r.logs) {
          setMore((m) => {
            const all = (m + r.logs).split('\n')
            return all.length > MAX_SHOWN ? all.slice(-MAX_SHOWN).join('\n') : all.join('\n')
          })
        }
        if (!stopped) setFollowError('')
      } catch (e) {
        if (!stopped) setFollowError(message(e))
      }
    }
    const t = window.setInterval(poll, 2000)
    return () => {
      stopped = true
      window.clearInterval(t)
    }
  }, [follow, project, env, name, query])

  // Keep the newest line in view while following.
  useEffect(() => {
    if (follow && box.current) box.current.scrollTop = box.current.scrollHeight
  }, [text, follow])

  const search = (e: FormEvent) => {
    e.preventDefault()
    setQuery(draft.trim())
  }
  const l = logs.data
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <h3 className="text-sm font-medium text-zinc-200">Output</h3>
        {l?.container_state && <Pill tone={l.container_state === 'running' ? 'ok' : 'warn'}>{l.container_state}</Pill>}
        <form onSubmit={search} className="ml-auto flex items-center gap-1.5" role="search">
          <div className="relative">
            <Icon name="search" className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-zinc-500" />
            <input value={draft} onChange={(e) => setDraft(e.target.value)} maxLength={200} placeholder="Search output" aria-label="Search output"
              className="h-7 w-48 rounded-lg border border-line bg-raised pl-7 pr-2 text-xs text-zinc-200 outline-none placeholder:text-zinc-600 focus:border-accent" />
          </div>
          {query && <Button size="sm" variant="ghost" type="button" onClick={() => { setDraft(''); setQuery('') }}>Clear</Button>}
        </form>
        <select value={lines} onChange={(e) => setLines(Number(e.target.value))} aria-label="Lines"
          className="h-7 rounded-lg border border-line bg-raised px-2 text-xs text-zinc-200 outline-none focus:border-accent">
          {[100, 200, 500, 1000].map((n) => <option key={n} value={n}>{query ? `Up to ${n} matches` : `Last ${n} lines`}</option>)}
        </select>
        <Button size="sm" variant={follow ? 'accent' : 'secondary'} onClick={() => setFollow((f) => !f)} aria-pressed={follow}>
          {follow ? 'Following' : 'Follow'}
        </Button>
        <Button size="sm" onClick={() => setNonce((n) => n + 1)} busy={logs.loading && !follow}><Icon name="refresh" className="size-3.5" /> Refresh</Button>
      </div>
      {logs.error && <ErrorNote>{logs.error}</ErrorNote>}
      {followError && <ErrorNote>Following stopped getting lines: {followError}</ErrorNote>}
      {query && l && <p className="text-xs text-zinc-500">Lines containing “{query}” among the last 5,000, ignoring case.</p>}
      {l && (l.container_state ? <LogBox text={text} mark={query} boxRef={box} /> : (
        <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">The service has no container on its node.</div>
      ))}
      {l?.failed_deploy ? (
        <section className="space-y-2">
          <h3 className="text-sm font-medium text-zinc-200">Deploy #{l.failed_deploy} failed <span className="text-xs font-normal text-zinc-500">its container was removed; this is the end of its output</span></h3>
          <LogBox text={l.failed_logs ?? ''} tone="bad" />
        </section>
      ) : null}
      <p className="text-xs text-zinc-500">The running container's output, read from its server. History keeps replaced containers' lines and HTTP requests.</p>
    </div>
  )
}

function LogBox({ text, tone, mark, boxRef }: { text: string; tone?: 'bad'; mark?: string; boxRef?: Ref<HTMLPreElement> }) {
  const body = text.trim() || (mark ? '(no matching lines)' : '(no output)')
  return (
    <pre ref={boxRef} className={`max-h-[28rem] overflow-auto rounded-xl border bg-canvas p-3 font-mono text-[11.5px] leading-relaxed whitespace-pre-wrap break-all text-zinc-300 ${tone === 'bad' ? 'border-rose-900/70' : 'border-line'}`}>
      {mark ? highlight(body, mark) : body}
    </pre>
  )
}

// highlight marks each case-insensitive match of q in text.
function highlight(text: string, q: string): ReactNode[] {
  const out: ReactNode[] = []
  const lower = text.toLowerCase()
  const needle = q.toLowerCase()
  let at = 0
  for (let i = lower.indexOf(needle); i >= 0 && out.length < 4000; i = lower.indexOf(needle, i + needle.length)) {
    out.push(text.slice(at, i), <mark key={i} className="rounded-sm bg-amber-400/25 text-amber-100">{text.slice(i, i + needle.length)}</mark>)
    at = i + needle.length
  }
  out.push(text.slice(at))
  return out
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
  const list = useResource(() => api.diagnoses(project, env, name), [project, env, name])
  const plans = useResource(() => api.plans(project, { environment: env, service: name, limit: 50 }), [project, env, name])
  const ai = useResource(api.aiSettings, [])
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
            Add your Anthropic API key in <Link to="/settings" className="text-accent-strong hover:underline">Settings</Link> first.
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
      {items.length === 0 ? (
        <div className="rounded-xl border border-dashed border-line px-4 py-8 text-center text-sm text-zinc-500">
          No diagnoses yet. Diagnose looks at the newest failed deploy or build, or the service as it is.
        </div>
      ) : (
        <ul className="space-y-2">
          {items.map((d) => (
            <li key={d.number} className="rounded-xl border border-line bg-raised/40">
              <button type="button" onClick={() => setOpen(shown === d.number ? -1 : d.number)} aria-expanded={shown === d.number}
                className="flex w-full items-center gap-3 px-4 py-2.5 text-left text-sm">
                <Status tone={statusTone[d.status]}><span className="font-medium">#{d.number}</span></Status>
                <span className="text-zinc-300">{subjectLabel(d)}</span>
                <span className="ml-auto flex items-center gap-3 text-xs text-zinc-500">
                  {d.status === 'running' ? 'thinking…' : d.finished_at && duration(d.created_at, d.finished_at)}
                  <Time iso={d.created_at} />
                  <Icon name="chevron" className={`size-3.5 transition-transform ${shown === d.number ? 'rotate-180' : ''}`} />
                </span>
              </button>
              {shown === d.number && <DiagnosisBody s={s} d={d} plan={plans.data?.find((p) => p.diagnosis_number === d.number)} />}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function DiagnosisBody({ s, d, plan }: { s: Service; d: Diagnosis; plan?: Plan }) {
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
        <pre className="max-h-96 overflow-auto rounded-lg border border-line bg-canvas p-3 font-mono text-[11px] whitespace-pre-wrap break-all text-zinc-400">{prompt || '(nothing was sent)'}</pre>
      )}
    </div>
  )
}

// Markdown renders the subset a diagnosis uses (paragraphs, bullet and
// numbered lists, bold, inline code and code blocks) as elements, never as
// HTML: the text comes from a model that read the service's logs.
export function Markdown({ text }: { text: string }) {
  const blocks: ReactNode[] = []
  const lines = text.replace(/\r\n/g, '\n').split('\n')
  let i = 0
  while (i < lines.length) {
    const line = lines[i]
    if (line.trim() === '') {
      i++
      continue
    }
    if (line.trimStart().startsWith('```')) {
      const body: string[] = []
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith('```')) body.push(lines[i++])
      i++
      blocks.push(<pre key={blocks.length} className="overflow-auto rounded-lg border border-line bg-canvas p-2.5 font-mono text-[11.5px] text-zinc-300">{body.join('\n')}</pre>)
      continue
    }
    const bullet = /^\s*[-*]\s+/
    const numbered = /^\s*\d+[.)]\s+/
    if (bullet.test(line) || numbered.test(line)) {
      const re = bullet.test(line) ? bullet : numbered
      const items: string[] = []
      while (i < lines.length && (re.test(lines[i]) || (/^\s{2,}\S/.test(lines[i]) && items.length > 0))) {
        if (re.test(lines[i])) items.push(lines[i].replace(re, ''))
        else items[items.length - 1] += ' ' + lines[i].trim()
        i++
      }
      const List = re === bullet ? 'ul' : 'ol'
      blocks.push(
        <List key={blocks.length} className={`space-y-1 pl-5 ${List === 'ul' ? 'list-disc' : 'list-decimal'} marker:text-zinc-600`}>
          {items.map((t, j) => <li key={j}>{inline(t)}</li>)}
        </List>,
      )
      continue
    }
    const para: string[] = []
    while (i < lines.length && lines[i].trim() !== '' && !bullet.test(lines[i]) && !numbered.test(lines[i]) && !lines[i].trimStart().startsWith('```')) {
      para.push(lines[i++].replace(/^#+\s*/, ''))
    }
    blocks.push(<p key={blocks.length}>{inline(para.join(' '))}</p>)
  }
  return <div className="space-y-2.5 text-sm leading-relaxed text-zinc-300">{blocks}</div>
}

// inline renders **bold** and `code` within a line.
function inline(text: string): ReactNode[] {
  const out: ReactNode[] = []
  const re = /(\*\*[^*]+\*\*|`[^`]+`)/g
  let last = 0
  for (const m of text.matchAll(re)) {
    if (m.index > last) out.push(text.slice(last, m.index))
    const t = m[0]
    out.push(t.startsWith('**')
      ? <strong key={m.index} className="font-semibold text-zinc-100">{t.slice(2, -2)}</strong>
      : <code key={m.index} className="rounded bg-raised px-1 py-0.5 font-mono text-[0.85em] text-zinc-200">{t.slice(1, -1)}</code>)
    last = m.index + t.length
  }
  if (last < text.length) out.push(text.slice(last))
  return out
}

const models = [
  { id: 'claude-opus-5-5', label: 'Claude Opus 5.5 (recommended)' },
  { id: 'claude-sonnet-5-5', label: 'Claude Sonnet 5.5 (cheaper)' },
  { id: 'claude-haiku-5-5', label: 'Claude Haiku 5.5 (cheapest)' },
]

// AICard sets the AI provider in Settings.
export function AICard() {
  const res = useResource(api.aiSettings, [])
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
        {!a ? <div className="text-sm text-zinc-500">Loading…</div> : editing || !a.configured ? (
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
          body="Slipway forgets the API key. Diagnoses already made stay."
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
        <Field label="Anthropic API key" hint={current ? 'Leave empty to keep the current key.' : <>From <a href="https://console.anthropic.com/settings/keys" target="_blank" rel="noreferrer" className="text-accent-strong hover:underline">console.anthropic.com</a>.</>}>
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
