import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api, can, type AIPolicy, type AIToolName, type CodeChange, type Plan, type PlanStatus, type PlanStep, type PolicyMode } from '../api'
import { useCluster } from '../cluster'
import { useResource } from '../live'
import { Markdown } from '../Markdown'
import { useMe } from '../me'
import { Link, label, servicePath } from '../router'
import { Button, Card, Confirm, Empty, ErrorNote, Field, Icon, Input, Loading, Pill, Status, Time, type Tone, Page } from '../ui'

// AI actions (ADR-039): after a diagnosis the AI proposes a plan of
// reversible steps. Policies decide which run without approval; people
// approve the rest, here, on the diagnosis, or with dok ai approve.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

export const planStatus: Record<PlanStatus, { tone: Tone; text: string }> = {
  writing: { tone: 'busy', text: 'Being written' },
  no_action: { tone: 'idle', text: 'Nothing to do' },
  proposed: { tone: 'warn', text: 'Waiting for approval' },
  blocked: { tone: 'idle', text: 'Blocked by a policy' },
  running: { tone: 'busy', text: 'Running' },
  succeeded: { tone: 'ok', text: 'Done' },
  failed: { tone: 'bad', text: 'Failed' },
  denied: { tone: 'idle', text: 'Denied' },
  expired: { tone: 'idle', text: 'Expired' },
  undoing: { tone: 'busy', text: 'Undoing' },
  undone: { tone: 'idle', text: 'Undone' },
}

// What became of a code fix, in its own words.
const codeStatus: Partial<Record<PlanStatus, Partial<{ tone: Tone; text: string }>>> = {
  no_action: { text: 'Nothing to change' },
  running: { text: 'Opening the pull request' },
  succeeded: { text: 'Pull request opened' },
  undoing: { text: 'Closing the pull request' },
  undone: { text: 'Pull request closed' },
}

const modeText: Record<PolicyMode, string> = { auto: 'No approval', approve: 'Needs approval', off: 'Not allowed' }
const modeTone: Record<PolicyMode, Tone> = { auto: 'ok', approve: 'warn', off: 'bad' }

const stepTone: Record<NonNullable<PlanStep['status']>, Tone> = { done: 'ok', failed: 'bad', skipped: 'idle', undone: 'idle' }

export const toolTitles: Record<AIToolName, string> = {
  restart_service: 'Restart',
  rollback_service: 'Roll back',
  scale_service: 'Scale',
  set_env_var: 'Set a variable',
  unset_env_var: 'Remove a variable',
  deploy_image: 'Deploy an image',
  change_settings: 'Change limits, command or health check (search box)',
  open_pull_request: 'Open a pull request with a code fix',
  close_pull_request: 'Close a pull request',
}

const canUndo = (p: Plan) => (p.status === 'succeeded' || p.status === 'failed') && p.steps.some((s) => s.status === 'done' && s.undo)

// PlanCard shows a plan's steps, what the policies decided for each, how it
// went, and the buttons that move it on. first is a fix that helps sooner than
// this one, if one waits too.
export function PlanCard({ plan: p, showService, marked, first }: { plan: Plan; showService?: boolean; marked?: boolean; first?: Plan }) {
  const me = useMe()
  const [busy, setBusy] = useState<'approve' | 'deny' | null>(null)
  const [undo, setUndo] = useState(false)
  const [error, setError] = useState('')
  const act = can(me ?? { role: 'viewer' }, 'developer')
  const decide = async (verb: 'approve' | 'deny') => {
    setError('')
    setBusy(verb)
    try {
      await api.decidePlan(p.project, p.id, verb)
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(null)
    }
  }
  const st = { ...planStatus[p.status], ...(p.code && codeStatus[p.status]) }
  const change = p.steps[0]?.change
  return (
    <section id={`plan-${p.id}`} tabIndex={-1} className={`scroll-m-4 rounded-xl border bg-canvas/60 outline-none ${marked ? 'border-accent' : 'border-line'}`} aria-label={`Plan #${p.id}`}>
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-2.5">
        <Icon name="sparkle" className="size-3.5 text-accent-strong" />
        <span className="text-sm font-medium text-zinc-200">{p.code ? 'Code fix' : p.diagnosis_number ? 'Proposed fix' : 'Requested change'}</span>
        <span className="text-xs text-zinc-500">plan #{p.id}</span>
        {showService && (
          <Link to={servicePath(p.project, p.environment, p.service, 'diagnosis')} className="text-xs text-zinc-300 hover:underline">
            {label({ project: p.project, environment: p.environment, name: p.service })}
          </Link>
        )}
        <span className="ml-auto text-sm"><Status tone={st.tone}>{st.text}</Status></span>
      </div>
      <div className="space-y-3 px-4 py-3">
        {p.status === 'writing' ? (
          <p role="status" className="flex items-center gap-2 text-sm text-zinc-300">
            <span className="size-3 shrink-0 animate-spin rounded-full border-2 border-current border-t-transparent" />
            <span className="min-w-0 [overflow-wrap:anywhere]">{p.doing || 'Writing a fix'}…</span>
          </p>
        ) : p.summary && !change && <p className="text-sm text-zinc-300">{p.summary}</p>}
        {change && p.verification && <p className="text-sm text-zinc-300">{p.verification}</p>}
        {change && first && (p.status === 'proposed' || p.status === 'succeeded') && (
          <p className="text-sm text-zinc-300">{p.status === 'proposed' && 'This helps only after you merge and deploy it. '}To get the app going now, approve plan #{first.id} above.{p.status === 'proposed' && ' You can do both.'}</p>
        )}
        {p.status === 'writing' && <p className="text-xs text-zinc-500">This takes a few minutes. You can leave this page: the fix waits for you under Approvals.</p>}
        {change ? <Change c={change} url={p.steps[0].status === 'done' ? p.steps[0].url : undefined} opened={['succeeded', 'undoing', 'undone'].includes(p.status)} ended={closed.includes(p.status)} /> : p.steps.length > 0 && (
          <ol className="space-y-2">
            {p.steps.map((s, i) => (
              <li key={i} className="rounded-lg border border-line bg-raised/40 px-3 py-2 text-sm">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="flex min-w-0 gap-2 [overflow-wrap:anywhere]">
                    <span className="shrink-0 tabular-nums text-zinc-500">{i + 1}.</span>
                    <span className="min-w-0 font-medium text-zinc-100">{s.description}</span>
                  </span>
                  <span className="ml-auto flex items-center gap-1.5">
                    {s.status ? <Pill tone={stepTone[s.status]}>{s.status}</Pill>
                      : p.status === 'running' ? <Pill tone="busy">running</Pill>
                        : <Pill tone={modeTone[s.decision]}>{modeText[s.decision]}</Pill>}
                  </span>
                </div>
                {s.why && <p className="mt-1 text-zinc-400">{s.why}</p>}
                <p className="mt-1 text-xs text-zinc-500">{s.reason}{s.deploy_number ? ` Made deploy #${s.deploy_number}.` : ''}</p>
                {s.message && <p className="mt-1 text-xs text-rose-300">{s.message}</p>}
              </li>
            ))}
          </ol>
        )}
        {p.message && <p className="text-xs text-zinc-400">{p.message}</p>}
        {p.verification && !change && (
          <pre className="rounded-lg border border-line bg-canvas p-2.5 font-mono text-xs whitespace-pre-wrap text-zinc-400">{p.verification}</pre>
        )}
        {act && p.status === 'proposed' && (change
          ? <p className="text-xs text-zinc-400">DokForge has not run or tested this code: your own tests run on the pull request, if you have any. Nothing is deployed until you merge it.</p>
          : <p className="text-xs text-zinc-400">Once approved it runs at once. You see here how it went{p.steps.some((s) => s.tool !== 'restart_service') && ', and can undo it'}.</p>)}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-xs text-zinc-500">
          <Time iso={p.created_at} />
          {p.alert_id ? <Link to="/alerts" className="hover:text-zinc-200">from alert #{p.alert_id}</Link> : p.requested_by && <span>asked by {p.requested_by}</span>}
          {p.decided_by && p.status !== 'proposed' && (
            <span>{p.status === 'denied' ? 'denied by' : p.auto ? 'run without approval, allowed by' : 'approved by'} {p.decided_by}</span>
          )}
          {p.undone_by && <span>undone by {p.undone_by}</span>}
          <span className="ml-auto flex gap-2 max-sm:w-full max-sm:empty:hidden max-sm:[&>button]:h-10 max-sm:[&>button]:flex-1 max-sm:[&>button]:whitespace-nowrap max-sm:[&>button]:text-sm">
            {act && p.status === 'proposed' && (
              <>
                <Button size="sm" variant="ghost" busy={busy === 'deny'} disabled={busy !== null} onClick={() => void decide('deny')}>Deny</Button>
                <Button size="sm" variant="accent" busy={busy === 'approve'} disabled={busy !== null} onClick={() => void decide('approve')}>
                  <Icon name="check" className="size-3.5" /> {change ? 'Open pull request' : 'Approve and run'}
                </Button>
              </>
            )}
            {act && p.status === 'writing' && (
              <Button size="sm" variant="ghost" busy={busy === 'deny'} onClick={() => void decide('deny')}>Stop</Button>
            )}
            {act && p.status === 'blocked' && (
              <Button size="sm" variant="ghost" busy={busy === 'deny'} onClick={() => void decide('deny')}>Dismiss</Button>
            )}
            {act && canUndo(p) && (
              <Button size="sm" onClick={() => setUndo(true)}>{change ? 'Close pull request' : <><Icon name="undo" className="size-3.5" /> Undo</>}</Button>
            )}
          </span>
        </div>
      </div>
      {undo && (
        <Confirm title={change ? 'Close the pull request?' : `Undo plan #${p.id}?`} confirm={change ? 'Close it' : 'Undo'}
          body={change ? <>DokForge closes it and deletes the branch it made for it. What you merged already stays.</> : <>DokForge puts back what the plan changed, newest step first: {p.steps.filter((s) => s.status === 'done' && s.undo).map((s) => s.description.toLowerCase()).join('; ')}.</>}
          onConfirm={async () => { await api.decidePlan(p.project, p.id, 'undo') }}
          onClose={() => setUndo(false)} />
      )}
    </section>
  )
}

const closed: PlanStatus[] = ['denied', 'expired', 'undone']

// Change is a change of the code, to read before it is approved: what the
// pull request will say, and each file.
function Change({ c, url, opened, ended }: { c: CodeChange; url?: string; opened: boolean; ended: boolean }) {
  const lines = c.files.reduce((n, f) => n + f.added + f.removed, 0)
  const repo = c.repository.replace(/^https?:\/\/[^/]+\//, '')
  return (
    <div className="overflow-hidden rounded-lg border border-line bg-raised/40 max-sm:-mx-4 max-sm:rounded-none max-sm:border-x-0 max-sm:first:-mt-3 max-sm:first:border-t-0">
      <div className="space-y-2 px-3 py-2.5 max-sm:px-4">
        <p className="text-xs text-zinc-500">{opened ? 'What the pull request says' : ended ? 'What it would have said' : 'What the pull request will say'}</p>
        <div className="flex flex-wrap items-start gap-x-3 gap-y-1">
          <h3 className="min-w-0 flex-1 text-sm font-medium text-zinc-100 [overflow-wrap:anywhere]">{c.title}</h3>
          {url && (
            <a href={url} target="_blank" rel="noreferrer" className="inline-flex shrink-0 items-center gap-1.5 text-sm text-accent-strong hover:underline">
              See the pull request <Icon name="external" className="size-3.5" />
            </a>
          )}
        </div>
        <p className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-zinc-400">
          <span className="inline-flex items-center gap-1.5 [overflow-wrap:anywhere]"><Icon name="pr" className="size-3.5 shrink-0" />{repo}, into {c.branch}</span>
          <span>{c.files.length === 1 ? '1 file' : `${c.files.length} files`}</span>
          <Counts added={c.files.reduce((n, f) => n + f.added, 0)} removed={c.files.reduce((n, f) => n + f.removed, 0)} />
        </p>
        {c.body && <Markdown text={c.body} />}
        {!!c.read?.length && (
          <details className="text-xs text-zinc-400">
            <summary className="cursor-pointer hover:text-zinc-200 focus-visible:outline-2 focus-visible:outline-accent">Claude read {c.read.length === 1 ? '1 file' : `${c.read.length} files`} for this</summary>
            <ul className="mt-1.5 max-h-48 space-y-0.5 overflow-auto pl-4 font-mono">{c.read.map((f) => <li key={f} className="[overflow-wrap:anywhere]">{f}</li>)}</ul>
          </details>
        )}
      </div>
      {c.files.map((f) => (
        <details key={f.path} open={!ended && lines <= 200} className="group border-t border-line">
          <summary className="flex cursor-pointer list-none items-center gap-2 px-3 py-2 text-xs hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent [&::-webkit-details-marker]:hidden">
            <Icon name="chevron" className="size-3.5 shrink-0 -rotate-90 text-zinc-500 transition-transform group-open:rotate-0" />
            <span className="min-w-0 truncate font-mono text-zinc-200">{f.path}</span>
            {f.created && <Pill>new</Pill>}
            <span className="ml-auto shrink-0"><Counts added={f.added} removed={f.removed} /></span>
          </summary>
          <Diff text={f.diff} path={f.path} />
        </details>
      ))}
    </div>
  )
}

const Counts = ({ added, removed }: { added: number; removed: number }) => (
  <span className="tabular-nums">{added > 0 && <span className="text-emerald-300">+{added}</span>}{added > 0 && removed > 0 && ' '}{removed > 0 && <span className="text-rose-300">−{removed}</span>}</span>
)

// Diff shows a unified diff with the line numbers of both sides.
function Diff({ text, path }: { text: string; path: string }) {
  let from = 0, to = 0
  const rows = text.replace(/\n$/, '').split('\n').flatMap((l, i) => {
    if (l.startsWith('--- ') && !from && !to) return []
    if (l.startsWith('+++ ') && !from && !to) return []
    const at = /^@@ -(\d+)(?:,\d+)? \+(\d+)/.exec(l)
    if (at) {
      const first = !from && !to
      from = Number(at[1]) || 1
      to = Number(at[2]) || 1
      return first ? [] : [<tr key={i} className="bg-raised text-zinc-500"><td className="max-sm:hidden" /><td /><td /><td>⋯</td></tr>]
    }
    if (l.startsWith('\\')) return []
    const kind = l[0]
    const [a, b] = [kind === '+' ? '' : from++, kind === '-' ? '' : to++]
    return [(
      <tr key={i} className={kind === '+' ? 'bg-emerald-400/10' : kind === '-' ? 'bg-rose-400/10' : ''}>
        <td className="w-px px-1.5 text-right align-top text-zinc-500 select-none max-sm:hidden">{a}</td>
        <td className="w-px px-1.5 text-right align-top text-zinc-500 select-none">{b || <span className="sm:hidden">{a}</span>}</td>
        <td className={`w-px pr-2 pl-1 align-top select-none ${kind === '+' ? 'text-emerald-200' : 'text-rose-200'}`}>{kind === '+' ? '+' : kind === '-' ? '−' : ''}</td>
        <td className={`pr-2 whitespace-pre-wrap [overflow-wrap:anywhere] ${kind === '+' ? 'text-emerald-200' : kind === '-' ? 'text-rose-200' : 'text-zinc-300'}`}>
          {l.slice(1)}
        </td>
      </tr>
    )]
  })
  return (
    <div tabIndex={0} role="region" aria-label={`Changes in ${path}`} className={`${rows.length > 80 ? 'max-h-[36rem]' : ''} overflow-auto border-t border-line bg-canvas outline-none focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-accent`}>
      <table className="w-full border-collapse font-mono text-xs leading-5 max-sm:text-2xs max-sm:leading-[1.15rem]"><tbody>{rows}</tbody></table>
    </div>
  )
}

function usePlanHash() {
  const read = () => /^#(plan-\d+)$/.exec(window.location.hash)?.[1] ?? ''
  const [hash, setHash] = useState(read)
  useEffect(() => {
    const on = () => setHash(read())
    window.addEventListener('popstate', on)
    window.addEventListener('hashchange', on)
    return () => {
      window.removeEventListener('popstate', on)
      window.removeEventListener('hashchange', on)
    }
  }, [])
  return hash
}

// ApprovalsPage is the inbox: plans waiting for someone, then recent ones.
export function ApprovalsPage() {
  const waiting = useResource(['plans', '', { status: ['writing', 'proposed', 'blocked'], limit: 50 }], () => api.plans(undefined, { status: ['writing', 'proposed', 'blocked'], limit: 50 }))
  const recent = useResource(['plans', '', { limit: 30 }], () => api.plans(undefined, { limit: 30 }))
  // A notification leads to one plan: #plan-12.
  const asked = usePlanHash()
  const went = useRef('')
  const there = !!asked && [...(waiting.data ?? []), ...(recent.data ?? [])].some((p) => `plan-${p.id}` === asked)
  useEffect(() => {
    if (!there || went.current === asked) return
    went.current = asked
    const e = document.getElementById(asked)
    e?.scrollIntoView({ block: 'start' })
    e?.focus({ preventScroll: true })
  }, [there, asked])
  const done = (recent.data ?? []).filter((p) => p.status !== 'proposed' && p.status !== 'blocked' && p.status !== 'writing' && (p.status !== 'no_action' || !!p.code))
  return (
    <Page title="Approvals" about={<>Fixes the AI proposed after a diagnosis, and changes asked for in the search box or by AI agents over MCP. What the search box prepares always waits here. The rest
          runs without asking outside production, and in production a person approves, unless an Admin's policy in <Link to="/settings#ai" className="text-accent-strong underline underline-offset-2">Settings</Link> says otherwise.
          Everything it does is in the audit log and can be undone.</>}>
      {(waiting.error || recent.error) && <ErrorNote>{waiting.error || recent.error}</ErrorNote>}
      <div className="grid items-start gap-6 [&>*]:min-w-0 3xl:grid-cols-2">
      <Card title={<>Waiting <span className="ml-1 text-xs font-normal text-zinc-500">{waiting.data?.length}</span></>}>
        {!waiting.data ? !waiting.error && <Loading rows={2} /> : waiting.data.length === 0
          ? <div className="flex items-center gap-2 px-5 py-4 text-sm text-zinc-400"><Icon name="check" className="size-4 text-emerald-400" /> No plan is waiting for approval.</div>
          : <div className="space-y-3 p-4">{waiting.data.map((p) => <PlanCard key={p.id} plan={p} showService marked={asked === `plan-${p.id}`} />)}</div>}
      </Card>
      <Card title="Recent">
        {!recent.data ? !recent.error && <Loading rows={2} /> : done.length === 0 ? <Empty>No plan has run yet.</Empty> : <div className="space-y-3 p-4">{done.map((p) => <PlanCard key={p.id} plan={p} showService marked={asked === `plan-${p.id}`} />)}</div>}
      </Card>
      </div>
    </Page>
  )
}

const weekdays = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']
// Closing a pull request is only how opening one is undone.
const tools = (Object.keys(toolTitles) as AIToolName[]).filter((t) => t !== 'close_pull_request')

function policyScope(p: AIPolicy): string {
  if (p.project && p.environment) return `${p.project}/${p.environment}`
  if (p.project) return `${p.project}, every environment`
  if (p.environment) return `${p.environment} of every project`
  return 'Every project'
}

function policyWhen(p: AIPolicy): string {
  const parts: string[] = []
  if (p.days?.length && p.days.length < 7) parts.push(p.days.map((d) => weekdays[d]).join(', '))
  if (p.start) parts.push(`${p.start}–${p.end}`)
  return parts.length ? `${parts.join(' ')} (${p.time_zone || 'UTC'})` : 'Always'
}

// AIPoliciesCard lists and adds the policies on what the AI may do.
export function AIPoliciesCard() {
  const res = useResource(['ai-policies'], api.aiPolicies)
  const [adding, setAdding] = useState(false)
  const [remove, setRemove] = useState<AIPolicy | null>(null)
  const list = res.data ?? []
  return (
    <Card title="AI actions" actions={!adding && <Button size="sm" variant="ghost" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Add policy</Button>}>
      <p className="border-b border-line px-5 py-3 text-sm text-zinc-400">
        After a diagnosis, the AI can propose restarting, rolling back, scaling or changing a plain variable; agents over MCP can also deploy a new image, and the search box can prepare new limits, a command or a health check. When you ask for it, it writes a fix of an app’s code, which opens as a pull request once someone has read and approved it, whatever the policies say; only “may not act” changes that. None of them ever deletes anything or touches secrets.
        Without a policy it acts on its own outside production and asks for approval in production; what somebody asks for in the search box always waits. The most specific policy wins; of equal ones, the strictest.
      </p>
      {res.error && <div className="px-5 py-3"><ErrorNote>{res.error}</ErrorNote></div>}
      {adding && <PolicyForm onDone={() => { setAdding(false); res.reload() }} onCancel={() => setAdding(false)} />}
      {!res.data ? !res.error && <Loading rows={2} /> : list.length === 0 && !adding ? <Empty>No policies: DokForge's defaults apply.</Empty> : (
        <ul className="divide-y divide-line">
          {list.map((p) => (
            <li key={p.id} className="flex flex-wrap items-center gap-3 px-5 py-2.5 text-sm">
              <Pill tone={modeTone[p.mode]}>{modeText[p.mode]}</Pill>
              <span className="text-zinc-200">{p.tools?.length ? p.tools.map((t) => toolTitles[t] ?? t).join(', ') : 'Every action'}</span>
              <span className="text-zinc-500">in {policyScope(p)}</span>
              <span className="text-zinc-500">{policyWhen(p)}</span>
              <button type="button" onClick={() => setRemove(p)} aria-label={`Remove policy #${p.id}`} className="ml-auto rounded-md p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100">
                <Icon name="trash" className="size-3.5" />
              </button>
            </li>
          ))}
        </ul>
      )}
      {remove && (
        <Confirm title={`Remove policy #${remove.id}?`} danger confirm="Remove"
          body="Plans proposed after this follow the remaining policies, or DokForge's defaults."
          onConfirm={async () => { await api.deleteAIPolicy(remove.id); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

function PolicyForm({ onDone, onCancel }: { onDone: () => void; onCancel: () => void }) {
  const projects = useCluster().data?.projects ?? []
  const [project, setProject] = useState('')
  const [env, setEnv] = useState('')
  const [picked, setPicked] = useState<AIToolName[]>([])
  const [mode, setMode] = useState<PolicyMode>('auto')
  const [days, setDays] = useState<number[]>([])
  const [start, setStart] = useState('')
  const [end, setEnd] = useState('')
  const [tz, setTz] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const toggle = <T,>(list: T[], v: T) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v])
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    setBusy(true)
    try {
      await api.addAIPolicy({ project, environment: env.trim(), tools: picked, mode, days: [...days].sort(), start, end, time_zone: start || days.length ? tz : '' })
      onDone()
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }
  const select = 'h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-100 outline-none focus:border-accent'
  return (
    <form onSubmit={submit} className="space-y-3 border-b border-line px-5 py-4">
      <div className="grid gap-3 sm:grid-cols-3">
        <Field label="The AI">
          <select value={mode} onChange={(e) => setMode(e.target.value as PolicyMode)} className={select}>
            <option value="auto">acts without approval</option>
            <option value="approve">needs approval</option>
            <option value="off">may not act</option>
          </select>
        </Field>
        <Field label="Project">
          <select value={project} onChange={(e) => setProject(e.target.value)} className={select}>
            <option value="">Every project</option>
            {projects.map((p) => <option key={p.id} value={p.name}>{p.name}</option>)}
          </select>
        </Field>
        <Field label="Environment" hint="Empty for every environment.">
          <Input value={env} onChange={(e) => setEnv(e.target.value)} placeholder="production" maxLength={40} />
        </Field>
      </div>
      <fieldset>
        <legend className="mb-1.5 text-xs font-medium text-zinc-400">Actions <span className="font-normal text-zinc-500">(none picked: every action)</span></legend>
        <div className="flex flex-wrap gap-1.5">
          {tools.map((t) => (
            <label key={t} className={`flex cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs ${picked.includes(t) ? 'border-accent text-zinc-100' : 'border-line text-zinc-400'}`}>
              <input type="checkbox" className="sr-only" checked={picked.includes(t)} onChange={() => setPicked(toggle(picked, t))} />
              {toolTitles[t]}
            </label>
          ))}
        </div>
      </fieldset>
      <div className="grid gap-3 sm:grid-cols-[1fr_auto_auto_12rem]">
        <fieldset>
          <legend className="mb-1.5 text-xs font-medium text-zinc-400">Days <span className="font-normal text-zinc-500">(none: every day)</span></legend>
          <div className="flex flex-wrap gap-1">
            {weekdays.map((d, i) => (
              <label key={d} className={`cursor-pointer rounded-md border px-2 py-1 text-xs ${days.includes(i) ? 'border-accent text-zinc-100' : 'border-line text-zinc-400'}`}>
                <input type="checkbox" className="sr-only" checked={days.includes(i)} onChange={() => setDays(toggle(days, i))} />
                {d}
              </label>
            ))}
          </div>
        </fieldset>
        <Field label="From"><Input type="time" value={start} onChange={(e) => setStart(e.target.value)} required={!!end} /></Field>
        <Field label="Until"><Input type="time" value={end} onChange={(e) => setEnd(e.target.value)} required={!!start} /></Field>
        <Field label="Time zone"><Input value={tz} onChange={(e) => setTz(e.target.value)} mono /></Field>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex justify-end gap-2">
        <Button variant="ghost" onClick={onCancel}>Cancel</Button>
        <Button type="submit" variant="accent" busy={busy}>Add policy</Button>
      </div>
    </form>
  )
}
