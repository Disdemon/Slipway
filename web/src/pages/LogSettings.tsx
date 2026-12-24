import { useState, type FormEvent } from 'react'
import { api, type LogDrain, type LogSettings } from '../api'
import { useCluster } from '../cluster'
import { useRenewed, useResource } from '../live'
import { Button, Card, Confirm, Empty, ErrorNote, Field, Icon, Input, Time, Loading } from '../ui'

// How servers store logs, and the drains they send them to (ADR-051).

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))
const select = 'h-8 rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent'
const megabytes = (bytes: number) => `${(bytes / (1 << 20)).toFixed(1)} MB`

export function LogsCard() {
  const res = useResource(['log-settings'], api.logSettings)
  const renewed = useRenewed(res, (d) => [d.retention_days, d.max_mb, d.http_logs])
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="search" className="size-4 text-zinc-400" /> Stored logs</span>}>
      <div className="space-y-4 px-5 py-4">
        <p className="text-sm text-zinc-400">
          Each server keeps what its services write, also after a container is replaced, and the oldest lines go first when a limit is reached.
        </p>
        {res.error && <ErrorNote>{res.error}</ErrorNote>}
        {res.data ? <LogForm key={renewed} current={res.data} onSaved={res.reload} /> : <Loading rows={2} className="" />}
      </div>
    </Card>
  )
}

function LogForm({ current, onSaved }: { current: LogSettings; onSaved: () => void }) {
  const [days, setDays] = useState(current.retention_days)
  const [mb, setMB] = useState(current.max_mb)
  const [httpLogs, setHTTPLogs] = useState(current.http_logs)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const changed = days !== current.retention_days || mb !== current.max_mb || httpLogs !== current.http_logs
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.setLogSettings({ retention_days: days, max_mb: mb, http_logs: httpLogs })
      onSaved()
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <form onSubmit={save} className="space-y-3">
        <div className="grid grid-cols-2 gap-3">
          <Field label="Days kept" hint="1 to 90">
            <Input type="number" min={1} max={90} required value={days} onChange={(e) => setDays(Number(e.target.value))} />
          </Field>
          <Field label="Most disk per server (MB)" hint="Compressed; 100 or more">
            <Input type="number" min={100} max={102400} required value={mb} onChange={(e) => setMB(Number(e.target.value))} />
          </Field>
        </div>
        <label className="flex items-start gap-2 text-sm text-zinc-300">
          <input type="checkbox" checked={httpLogs} onChange={(e) => setHTTPLogs(e.target.checked)} className="mt-1" />
          <span>
            Record HTTP requests to services' domains
            <span className="block text-xs text-zinc-500">Method, host, path, status, duration, size and client IP. Query strings, headers and cookies are not recorded.</span>
          </span>
        </label>
        {error && <ErrorNote>{error}</ErrorNote>}
        <Button type="submit" busy={busy} disabled={!changed}>Save</Button>
      </form>
      {current.servers.length > 0 && (
        <ul className="divide-y divide-line rounded-lg border border-line text-xs">
          {current.servers.map((s) => (
            <li key={s.server} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2">
              <span className="text-zinc-200">{s.server}</span>
              {!s.connected ? <span className="text-zinc-500">not connected</span> : (
                <>
                  <span className="text-zinc-400">{megabytes(s.bytes)}</span>
                  {s.oldest && <span className="text-zinc-500">since <Time iso={s.oldest} /></span>}
                  {s.dropped > 0 && <span className="text-amber-300">{s.dropped} lines not stored</span>}
                  {s.error && <span className="text-rose-300">{s.error}</span>}
                </>
              )}
            </li>
          ))}
        </ul>
      )}
    </>
  )
}

export function LogDrainsCard() {
  const res = useResource(['log-drains'], api.logDrains)
  const [adding, setAdding] = useState(false)
  const [remove, setRemove] = useState<LogDrain | null>(null)
  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="external" className="size-4 text-zinc-400" /> Log drains</span>}
      actions={!adding && <Button size="sm" variant="ghost" onClick={() => setAdding(true)}>Add</Button>}>
      {res.error && <div className="p-4"><ErrorNote>{res.error}</ErrorNote></div>}
      {adding && <DrainForm onDone={() => { setAdding(false); res.reload() }} onCancel={() => setAdding(false)} />}
      {res.data?.length === 0 && !adding && <Empty>No drains. A drain posts new log lines, as JSON, to a URL of yours.</Empty>}
      <ul className="divide-y divide-line text-sm">
        {res.data?.map((d) => <DrainRow key={d.id} d={d} onRemove={() => setRemove(d)} />)}
      </ul>
      {remove && (
        <Confirm title={`Remove ${remove.name}?`} danger confirm="Remove" body="Servers stop sending it lines."
          onConfirm={async () => {
            await api.deleteLogDrain(remove.id)
            res.reload()
          }}
          onClose={() => setRemove(null)} />
      )}
    </Card>
  )
}

function DrainRow({ d, onRemove }: { d: LogDrain; onRemove: () => void }) {
  const [test, setTest] = useState<{ busy?: boolean; results?: { server: string; error?: string }[]; error?: string }>({})
  const send = async () => {
    setTest({ busy: true })
    try {
      setTest({ results: await api.testLogDrain(d.id) })
    } catch (e) {
      setTest({ error: message(e) })
    }
  }
  return (
    <li className="space-y-2 px-5 py-3">
      <div className="flex items-center justify-between gap-4">
        <div className="min-w-0">
          <div className="truncate text-zinc-100">{d.name}</div>
          <div className="truncate text-xs text-zinc-500">
            <span className="font-mono">{d.url}</span> · {d.app && d.http ? 'output and HTTP requests' : d.app ? 'output' : 'HTTP requests'}
            {d.projects.length > 0 && <> · only {d.projects.join(', ')}</>}
            {d.headers.length > 0 && <> · sends {d.headers.join(', ')}</>}
          </div>
        </div>
        <div className="flex shrink-0 gap-2">
          <Button size="sm" busy={test.busy} onClick={() => void send()}>Send test</Button>
          <Button size="sm" variant="ghost" onClick={onRemove}>Remove</Button>
        </div>
      </div>
      {d.servers.filter((s) => s.error || s.dropped > 0).map((s) => (
        <p key={s.server} className="text-xs text-amber-300">
          {s.server}: {s.error || 'the queue was full'}{s.dropped > 0 && ` (${s.dropped} lines dropped)`}
        </p>
      ))}
      {test.error && <ErrorNote>{test.error}</ErrorNote>}
      {test.results?.map((r) => (
        <p key={r.server} className={`text-xs ${r.error ? 'text-rose-300' : 'text-emerald-300'}`}>{r.server}: {r.error ?? 'delivered'}</p>
      ))}
    </li>
  )
}

function DrainForm({ onDone, onCancel }: { onDone: () => void; onCancel: () => void }) {
  const projects = useCluster().data?.projects ?? []
  const [name, setName] = useState('')
  const [url, setURL] = useState('')
  const [headers, setHeaders] = useState('')
  const [format, setFormat] = useState<'ndjson' | 'json'>('ndjson')
  const [lines, setLines] = useState<'both' | 'app' | 'http'>('both')
  const [project, setProject] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const add = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    const sent: Record<string, string> = {}
    for (const row of headers.split('\n').map((h) => h.trim()).filter(Boolean)) {
      const colon = row.indexOf(':')
      if (colon < 1) {
        setError(`Write each header as "Name: value", not "${row}".`)
        return
      }
      sent[row.slice(0, colon).trim()] = row.slice(colon + 1).trim()
    }
    setBusy(true)
    try {
      await api.addLogDrain({ name, url, headers: sent, format, app: lines !== 'http', http: lines !== 'app', projects: project ? [project] : undefined })
      onDone()
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={add} className="space-y-3 border-b border-line px-5 py-4">
      <Field label="URL" hint="https. Plain http only to the server itself or a private address.">
        <Input type="url" required mono value={url} onChange={(e) => setURL(e.target.value)} placeholder="https://logs.example.com/ingest" />
      </Field>
      <Field label="Name"><Input value={name} onChange={(e) => setName(e.target.value)} maxLength={60} placeholder="The URL's host" /></Field>
      <Field label="Headers" hint="One a line, such as Authorization: Bearer …. They are encrypted and not shown again.">
        <textarea value={headers} onChange={(e) => setHeaders(e.target.value)} rows={2} spellCheck={false}
          className="w-full rounded-lg border border-line bg-canvas px-2.5 py-1.5 font-mono text-xs text-zinc-100 focus:border-accent focus:outline-none" />
      </Field>
      <div className="flex flex-wrap gap-2">
        <select value={lines} onChange={(e) => setLines(e.target.value as typeof lines)} aria-label="Which lines" className={select}>
          <option value="both">Output and HTTP requests</option>
          <option value="app">Output only</option>
          <option value="http">HTTP requests only</option>
        </select>
        <select value={project} onChange={(e) => setProject(e.target.value)} aria-label="Which projects" className={select}>
          <option value="">Every project</option>
          {projects.map((p) => <option key={p.id} value={p.name}>Only {p.name}</option>)}
        </select>
        <select value={format} onChange={(e) => setFormat(e.target.value as typeof format)} aria-label="Body format" className={select}>
          <option value="ndjson">One JSON object a line</option>
          <option value="json">A JSON array</option>
        </select>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex gap-2">
        <Button type="submit" variant="primary" busy={busy}>Add drain</Button>
        <Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button>
      </div>
    </form>
  )
}
