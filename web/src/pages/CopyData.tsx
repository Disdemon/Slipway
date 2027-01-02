import { useEffect, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type DataCopy, type Engine } from '../api'
import { useResource } from '../live'
import { Button, Code, ErrorNote, Field, Input, Modal, Pill, Time } from '../ui'

// Copying a database from another server, with its own tools. See
// docs/adr/0104-moving-in.md.

const ports: Partial<Record<Engine, number>> = { postgres: 5432, mysql: 3306, mariadb: 3306, mongodb: 27017, redis: 6379 }

type At = { project: string; env: string; name: string }

// useCopy is a database's last copy, looked at again while it runs.
export function useCopy({ project, env, name }: At) {
  const res = useResource(['copy-from', project, env, name], () => api.copyOf(project, env, name))
  const running = res.data?.status === 'running'
  const { reload } = res
  useEffect(() => {
    if (!running) return
    const t = window.setInterval(reload, 3000)
    return () => window.clearInterval(t)
  }, [running, reload])
  return res
}

export function CopyState({ copy, files }: { copy: DataCopy; files?: boolean }) {
  if (copy.status === 'running') return <Pill tone="busy">Copying…</Pill>
  if (copy.status === 'succeeded') return <Pill tone="ok">{files ? 'Files copied' : 'Data copied'}</Pill>
  return copy.status === 'failed' ? <Pill tone="bad">Copy failed</Pill> : null
}

// CopyDialog asks where the other database is. With old, it was moved in and
// has the old one's credentials, so only the address is asked for. A stack's
// database is opened in its Compose file.
export function CopyDialog({ at, engine, host = '', port, old, onClose, onStarted }: {
  at: At
  engine: Engine
  host?: string
  port?: number
  old?: { platform: string; what: string; stack?: boolean }
  onClose: () => void
  onStarted: () => void
}) {
  const same = !!old
  const [form, setForm] = useState({ host, port: port ? String(port) : same ? '' : String(ports[engine] ?? ''), username: '', password: '', database: '' })
  const [own, setOwn] = useState(!same)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = (k: keyof typeof form) => (e: { target: { value: string } }) => setForm({ ...form, [k]: e.target.value })
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.copyFrom(at.project, at.env, at.name, { host: form.host.trim(), port: Number(form.port), ...(own && { username: form.username, password: form.password, database: form.database }) })
      onStarted()
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={at.env === PRODUCTION ? `Copy data into ${at.name}` : `Copy data into ${at.name} (${at.env})`} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        {old && (
          <p className="text-sm text-zinc-400">From <b className="font-medium text-zinc-200">{old.what}</b> {old.platform === 'railway' ? 'at Railway' : 'on the old server'}, into <Code>{at.name}</Code> in {at.project}, {at.env}.</p>
        )}
        <p className="text-sm text-zinc-400">
          {engine === 'redis' ? <>Everything in <Code>{at.name}</Code> is replaced with what the other Redis has.</>
            : <>What the other database has replaces what has the same name in <Code>{at.name}</Code>.</>} The other one is only read.{same && ' Do not do this any more once your visitors are here.'}
        </p>
        <div className="grid gap-3 sm:grid-cols-[1fr_7rem]">
          <Field label="Its address" hint={old?.platform === 'railway' ? 'Such as something.proxy.rlwy.net.' : 'The IP address of its server, or a name that points straight at it.'}><Input mono value={form.host} onChange={set('host')} autoComplete="off" required /></Field>
          <Field label="Port"><Input mono value={form.port} onChange={(e) => set('port')({ target: { value: e.target.value.replace(/\D/g, '') } })} inputMode="numeric" required /></Field>
        </div>
        {old && !port && (
          <p className="rounded-xl border border-amber-500/25 bg-amber-400/5 px-3.5 py-2.5 text-xs text-amber-200">
            {old.stack ? <>The old database has to be open to other servers for this. In its Compose file on the old server, give it <Code>ports: [&quot;15432:{ports[engine]}&quot;]</Code> and deploy it again.</>
              : <>The old database is not open to other servers yet. {old.platform === 'railway' ? 'In Railway, open its settings and add Public Access under Networking. It then shows an address and a port: enter both here,' : old.platform === 'coolify' ? 'In Coolify, open it, set a Public port under Public access and make the access public.' : 'In Dokploy, open it and set a port under Public access.'}</>} {old.platform === 'railway' ? 'and remove it again when the copy is done. Railway charges for the data that leaves.' : <>Enter that port here{old.stack && ', the first of the two'}, and close it again when the copy is done. In the old server’s firewall, let only your DokForge server in: some databases send everything unencrypted.</>}
          </p>
        )}
        {same && <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400"><input type="checkbox" checked={own} onChange={(e) => setOwn(e.target.checked)} />The old database’s user or password changed since it was moved in</label>}
        {own && (
          <div className="grid gap-3 sm:grid-cols-2">
            {engine !== 'mongodb' && engine !== 'redis' && <div className="sm:col-span-2"><Field label="Database"><Input mono value={form.database} onChange={set('database')} placeholder="app" autoComplete="off" /></Field></div>}
            <Field label="User"><Input mono value={form.username} onChange={set('username')} placeholder={engine === 'redis' ? 'default' : engine === 'postgres' ? 'postgres' : 'root'} autoComplete="off" /></Field>
            <Field label="Password"><Input mono type="password" value={form.password} onChange={set('password')} autoComplete="new-password" /></Field>
          </div>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!form.host.trim() || !form.port}>Copy data</Button>
        </div>
      </form>
    </Modal>
  )
}

// CopyNote says how the last copy went, in a database's settings.
export function CopyNote({ copy }: { copy?: DataCopy }) {
  if (!copy?.status) return null
  if (copy.status === 'failed') return <ErrorNote><span className="whitespace-pre-wrap break-words">The copy from {copy.from} failed. {copy.message}</span></ErrorNote>
  return (
    <p className="flex flex-wrap items-center gap-2 text-sm text-zinc-400"><CopyState copy={copy} />
      {copy.status === 'running' ? <>From {copy.from}, since <Time iso={copy.started_at} />. You can leave this page.</> : <>From {copy.from}, <Time iso={copy.finished_at} />.</>}
      {copy.status === 'succeeded' && copy.message && <span className="basis-full whitespace-pre-wrap break-words text-amber-200">{copy.message}</span>}
    </p>
  )
}
