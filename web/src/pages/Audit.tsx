import { Fragment, useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, auditExportURL, type AuditCheck, type AuditEntry, type AuditFilter } from '../api'
import { exact } from '../clock'
import { Link, projectPath } from '../router'
import { useResource } from '../live'
import { Button, Card, Code, Empty, ErrorNote, Pill, Time, type Tone, Page } from '../ui'

const ranges = [
  { id: '1', label: 'Last 24 hours' },
  { id: '7', label: 'Last 7 days' },
  { id: '30', label: 'Last 30 days' },
  { id: '365', label: 'Last year' },
  { id: 'all', label: 'All time' },
]

const inputClass =
  'min-w-0 rounded-lg border border-line bg-canvas px-3 py-1.5 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none'

const statusTone = (s?: number): Tone => (!s || s < 300 ? 'ok' : s < 500 ? 'warn' : 'bad')

function Who({ e }: { e: AuditEntry }) {
  if (e.actor_kind === 'system') return <Pill tone="accent">slipd</Pill>
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <span className="truncate">{e.actor || 'unknown'}</span>
      {e.token && <Pill className="shrink-0">token {e.token}</Pill>}
      {e.actor_kind === 'anonymous' && <Pill tone="warn" className="shrink-0">not signed in</Pill>}
    </span>
  )
}

function What({ e, linked }: { e: AuditEntry; linked: boolean }) {
  const text = [e.project, e.environment, e.target].filter(Boolean).join('/')
  if (!text) return <span className="text-zinc-500">—</span>
  if (linked && e.project) {
    return <Link to={projectPath(e.project, e.environment)} className="truncate hover:text-zinc-100 hover:underline">{text}</Link>
  }
  return <span className="truncate">{text}</span>
}

// AuditLog lists audit entries, newest first, with filters, more on
// demand and an export of what the filters pick. With project, it shows that
// project's only.
export function AuditLog({ project }: { project?: string }) {
  const [actor, setActor] = useState('')
  const [action, setAction] = useState('')
  const [proj, setProj] = useState('')
  const [range, setRange] = useState('7')
  const [applied, setApplied] = useState({ actor: '', action: '', project: '' })
  const [open, setOpen] = useState<number | null>(null)
  const [nonce, setNonce] = useState(0)

  const filter: AuditFilter = useMemo(() => ({
    actor: applied.actor,
    action: applied.action,
    project: project ?? applied.project,
    since: range === 'all' ? undefined : new Date(Date.now() - Number(range) * 864e5).toISOString().replace(/\.\d+Z$/, 'Z'),
    // A refresh bumps nonce, which takes a new since.
  }), [applied, project, range, nonce])

  const [entries, setEntries] = useState<AuditEntry[]>([])
  const [next, setNext] = useState<number | undefined>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  useEffect(() => {
    let stale = false
    setLoading(true)
    setError('')
    api.audit({ ...filter, limit: 100 })
      .then((p) => {
        if (stale) return
        setEntries(p.entries)
        setNext(p.next)
      })
      .catch((e: unknown) => !stale && setError(e instanceof Error ? e.message : String(e)))
      .finally(() => !stale && setLoading(false))
    return () => { stale = true }
  }, [filter])

  const more = async () => {
    if (!next) return
    setLoading(true)
    try {
      const p = await api.audit({ ...filter, before: next, limit: 100 })
      setEntries((es) => [...es, ...p.entries])
      setNext(p.next)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }

  const apply = (e: FormEvent) => {
    e.preventDefault()
    setApplied({ actor: actor.trim(), action: action.trim(), project: proj.trim() })
  }

  return (
    <Card
      title={project ? `Activity in ${project}` : 'Entries'}
      actions={
        <>
          <a href={auditExportURL(filter, 'csv')} download className="rounded-md px-2 py-1 text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">Export CSV</a>
          <a href={auditExportURL(filter, 'json')} download className="rounded-md px-2 py-1 text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">JSON</a>
          <Button variant="ghost" className="text-xs" onClick={() => setNonce((n) => n + 1)}>Refresh</Button>
        </>
      }
    >
      <form onSubmit={apply} className="flex flex-wrap items-center gap-2 border-b border-line px-5 py-3">
        <input value={actor} onChange={(e) => setActor(e.target.value)} placeholder="Who: email or token" aria-label="Who"
          className={`${inputClass} w-44`} />
        <input value={action} onChange={(e) => setAction(e.target.value)} placeholder="Action, such as service." aria-label="Action"
          className={`${inputClass} w-60 font-mono`} />
        {!project && (
          <input value={proj} onChange={(e) => setProj(e.target.value)} placeholder="Project" aria-label="Project"
            className={`${inputClass} w-32`} />
        )}
        <select value={range} onChange={(e) => setRange(e.target.value)} aria-label="When" className={inputClass}>
          {ranges.map((r) => <option key={r.id} value={r.id}>{r.label}</option>)}
        </select>
        <Button type="submit">Filter</Button>
      </form>
      {error && <div className="p-4"><ErrorNote>{error}</ErrorNote></div>}
      {!loading && entries.length === 0 && !error ? (
        <Empty>Nothing was recorded{project ? ` in ${project}` : ''} in this time.</Empty>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full min-w-[44rem] text-sm">
            <thead className="text-left text-xs text-zinc-500">
              <tr className="border-b border-line">
                <th className="px-5 py-2 font-normal">When</th>
                <th className="px-2 py-2 font-normal">Who</th>
                <th className="px-2 py-2 font-normal">Action</th>
                <th className="px-2 py-2 font-normal">What</th>
                <th className="px-2 py-2 font-normal">Result</th>
                <th className="px-5 py-2 font-normal">From</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line">
              {entries.map((e) => (
                <Fragment key={e.seq}>
                  <tr className="cursor-pointer hover:bg-hover/50" onClick={() => setOpen(open === e.seq ? null : e.seq)}>
                    <td className="whitespace-nowrap px-5 py-2 text-zinc-400"><Time iso={e.at} /></td>
                    <td className="max-w-[14rem] px-2 py-2"><Who e={e} /></td>
                    {/* The row takes the click of its button. */}
                    <td className="px-2 py-2 font-mono text-xs text-zinc-200"><button type="button" aria-expanded={open === e.seq} title={open === e.seq ? 'Hide the details' : 'Show the details'} className="rounded-sm text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">{e.action}</button></td>
                    <td className="max-w-[14rem] px-2 py-2 text-zinc-300"><What e={e} linked={!project} /></td>
                    <td className="px-2 py-2">{e.status ? <Pill tone={statusTone(e.status)}>{e.status}</Pill> : <span className="text-zinc-500">—</span>}</td>
                    <td className="whitespace-nowrap px-5 py-2 font-mono text-xs text-zinc-500">{e.address || '—'}</td>
                  </tr>
                  {open === e.seq && (
                    <tr className="bg-canvas/60">
                      <td colSpan={6} className="space-y-2 px-5 py-3 text-xs text-zinc-400">
                        <div>Entry #{e.seq} · {exact(e.at)}{e.user_agent && <> · {e.user_agent}</>}</div>
                        {e.details && Object.keys(e.details).length > 0 && (
                          <pre className="max-h-64 overflow-auto rounded-lg border border-line bg-canvas p-3 font-mono text-xs text-zinc-300">
                            {JSON.stringify(e.details, null, 2)}
                          </pre>
                        )}
                        <div className="font-mono text-xs text-zinc-500">hash {e.hash}</div>
                      </td>
                    </tr>
                  )}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {(next || loading) && (
        <div className="border-t border-line px-5 py-3">
          <Button onClick={more} busy={loading} disabled={!next}>{loading ? 'Loading…' : 'Show older'}</Button>
        </div>
      )}
    </Card>
  )
}

// ChainCheck checks the audit log's hash chain on demand.
function ChainCheck() {
  const [check, setCheck] = useState<AuditCheck | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      setCheck(await api.verifyAudit())
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-3 text-sm">
      <Button onClick={run} busy={busy}>Check the chain</Button>
      {check?.ok && (
        <span className="text-emerald-300">
          {check.checked === 0 ? 'No entries yet.' : `Entries ${check.from} to ${check.head} check out.`}
        </span>
      )}
      {check && !check.ok && <span className="text-red-300">Entry {check.broken_at}: {check.problem}.</span>}
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

export function AuditPage() {
  return (
    <Page title="Audit log" above={<Link to="/settings#logs" className="mb-2 inline-block text-sm text-zinc-400 hover:text-zinc-100">← Settings</Link>}
      about="Every change made through the dashboard, the CLI or the API, sign-ins, reads that reveal secrets, and what Slipway did on its own. Secret values are never recorded. Each entry is chained to the one before it, so a changed or removed entry shows.">
      <ChainCheck />
      <AuditLog />
    </Page>
  )
}

const retentions = [
  { days: 30, label: '30 days' },
  { days: 90, label: '90 days' },
  { days: 180, label: '6 months' },
  { days: 365, label: '1 year' },
  { days: 730, label: '2 years' },
  { days: 0, label: 'For good' },
]

// AuditCard is the audit log's place in Settings.
export function AuditCard() {
  const retention = useResource(['audit-retention'], api.auditRetention)
  const [error, setError] = useState('')
  const options = retention.data !== undefined && !retentions.some((r) => r.days === retention.data)
    ? [...retentions, { days: retention.data, label: `${retention.data} days` }]
    : retentions
  const set = async (days: number) => {
    setError('')
    try {
      await api.setAuditRetention(days)
      retention.reload()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }
  return (
    <Card title="Audit log" actions={<Link to="/settings/audit" className="text-xs text-zinc-400 hover:text-zinc-100">Open the audit log →</Link>}>
      <div className="space-y-3 px-5 py-4 text-sm">
        <p className="text-zinc-400">
          Who changed what, and from where. From the command line: <Code>slip audit</Code>.
        </p>
        <label className="flex items-center gap-3">
          <span className="text-zinc-500">Keep entries for</span>
          <select value={retention.data ?? 365} onChange={(e) => set(Number(e.target.value))} disabled={retention.data === undefined}
            aria-label="Keep entries for" className={inputClass}>
            {options.map((r) => <option key={r.days} value={r.days}>{r.label}</option>)}
          </select>
        </label>
        {(error || retention.error) && <ErrorNote>{error || retention.error}</ErrorNote>}
        <ChainCheck />
      </div>
    </Card>
  )
}
