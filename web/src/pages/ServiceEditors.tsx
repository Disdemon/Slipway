import { useState, type ReactNode } from 'react'
import { api, type Service, type SettingsChange } from '../api'
import { Button, ErrorNote, Field, Icon, Input } from '../ui'

// The editors of how a service's container runs. Each saves its own setting
// and leaves the others, and saving deploys the service.

const digits = (v: string) => v.replace(/\D/g, '')
const portOK = (v: string) => Number(v) >= 1 && Number(v) <= 65535

// useRun makes a change, and says whether it is under way or went wrong.
function useRun(onSaved: () => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (action: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    try {
      await action()
      onSaved()
      return true
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, run }
}

function useSave(s: Service, onSaved: () => void) {
  const { busy, error, run } = useRun(onSaved)
  return { busy, error, save: (change: SettingsChange) => run(() => api.changeSettings(s.project, s.environment, s.name, change)) }
}

// SettingForm is one setting's fields, with a Save that shows once they change.
function SettingForm({ label, saveLabel = 'Save and deploy', children, note, changed, valid, busy, error, onSave, onReset }: {
  label: string
  saveLabel?: string
  children: ReactNode
  note?: ReactNode
  changed: boolean
  valid: boolean
  busy: boolean
  error: string
  onSave: () => void
  onReset: () => void
}) {
  return (
    <form aria-label={label} className="space-y-3 rounded-xl border border-line px-4 py-3 text-sm"
      onSubmit={(e) => { e.preventDefault(); if (changed && valid && !busy) onSave() }}>
      {children}
      {note && <p className="text-xs text-zinc-500">{note}</p>}
      {error && <ErrorNote>{error}</ErrorNote>}
      {changed && (
        <div className="flex justify-end gap-1.5">
          <Button size="sm" variant="ghost" disabled={busy} onClick={onReset}>Cancel</Button>
          <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>{saveLabel}</Button>
        </div>
      )}
    </form>
  )
}

// HealthEditor sets what a new version must answer before it gets traffic, and
// what happens to one that stops answering.
export function HealthEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const h = s.spec.health ?? {}
  const [path, setPath] = useState(h.path ?? '')
  const [port, setPort] = useState(h.port ? String(h.port) : '')
  const [wait, setWait] = useState(h.timeout_seconds ? String(h.timeout_seconds) : '')
  const [restart, setRestart] = useState(!h.no_restart)
  const { busy, error, save } = useSave(s, onSaved)
  const reset = () => {
    setPath(h.path ?? '')
    setPort(h.port ? String(h.port) : '')
    setWait(h.timeout_seconds ? String(h.timeout_seconds) : '')
    setRestart(!h.no_restart)
  }
  const p = path.trim()
  const checkChanged = p !== (h.path ?? '') || Number(port) !== (h.port ?? 0) || Number(wait) !== (h.timeout_seconds ?? 0)
  const changed = checkChanged || restart === !!h.no_restart
  const valid = (p === '' || /^\/\S*$/.test(p)) && (port === '' || portOK(port)) && Number(wait) <= 600
  return (
    <SettingForm label="Health check" saveLabel={checkChanged ? undefined : 'Save'} changed={changed} valid={valid} busy={busy} error={error} onReset={reset}
      onSave={() => save({ health: { path: p || undefined, port: Number(port) || undefined, timeout_seconds: Number(wait) || undefined, no_restart: !restart || undefined } })}
      note={<>{healthText(s)} If it does not pass in time, the old version keeps running.</>}>
      <div className="grid gap-3 sm:grid-cols-[1fr_6rem_7rem]">
        <Field label="Page to open"><Input mono value={path} onChange={(e) => setPath(e.target.value)} placeholder="/healthz" /></Field>
        <Field label="Port to check"><Input mono value={port} onChange={(e) => setPort(digits(e.target.value))} placeholder="auto" inputMode="numeric" /></Field>
        <Field label="Time limit (s)"><Input mono value={wait} onChange={(e) => setWait(digits(e.target.value))} placeholder="60" inputMode="numeric" /></Field>
      </div>
      <label className="flex items-start gap-2 text-zinc-300">
        <input type="checkbox" className="mt-1" checked={restart} onChange={(e) => setRestart(e.target.checked)} />
        <span>
          Recover it when it goes wrong
          <span className="block text-xs text-zinc-500">
            {p || h.path || (s.domains.length && !Number(port))
              ? 'Slipway restarts it when it has not answered for a minute, and pauses it for 5 minutes when it keeps crashing.'
              : 'Slipway pauses it for 5 minutes when it keeps crashing. Set a page to open, and it is also restarted when it stops answering.'}
          </span>
        </span>
      </label>
    </SettingForm>
  )
}

// healthText says how the service is checked now. See probeFor in the agent.
export function healthText(s: Service): string {
  const h = s.spec.health
  const port = h?.port || s.domains[0]?.port || (s.domains.length ? 80 : 0) || s.spec.ports?.find((x) => (x.protocol ?? 'tcp') === 'tcp')?.container_port
  if (h?.path) return `${h.path}${port ? ` on port ${port}` : ''} must answer without an error.`
  if (h?.port) return `Port ${h.port} must accept connections.`
  if (s.domains.length) return `The home page on port ${port} must answer, with anything but a server error.`
  if (port) return `Port ${port} must accept connections.`
  return 'The app must start and stay up.'
}

// LimitsEditor caps the memory and CPU of a service's container.
export function LimitsEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const mib = s.spec.memory_bytes ? String(Math.round(s.spec.memory_bytes / (1 << 20))) : ''
  const cores = s.spec.cpu_millis ? String(s.spec.cpu_millis / 1000) : ''
  const [memory, setMemory] = useState(mib)
  const [cpu, setCPU] = useState(cores)
  const { busy, error, save } = useSave(s, onSaved)
  const c = Number(cpu)
  return (
    <SettingForm label="Limits" changed={memory !== mib || cpu !== cores} busy={busy} error={error}
      valid={(memory === '' || Number(memory) >= 6) && (cpu === '' || (c >= 0.001 && c <= 1000))}
      onReset={() => { setMemory(mib); setCPU(cores) }}
      onSave={() => save({
        ...(memory !== mib && { memory_bytes: Number(memory) * (1 << 20) }),
        ...(cpu !== cores && { cpu_millis: Math.round(c * 1000) }),
      })}
      note="Leave empty for no limit. An app that goes over its memory limit is stopped and started again.">
      <div className="grid grid-cols-2 gap-3">
        <Field label="Memory (MiB)"><Input mono value={memory} onChange={(e) => setMemory(digits(e.target.value))} placeholder="no limit" inputMode="numeric" /></Field>
        <Field label="CPU cores"><Input mono value={cpu} onChange={(e) => setCPU(e.target.value.replace(/[^\d.]/g, ''))} placeholder="no limit" inputMode="decimal" /></Field>
      </div>
    </SettingForm>
  )
}

// commandText is a container's command as it would be typed: slipd runs one
// with shell syntax in /bin/sh.
export function commandText(argv: string[] = []): string {
  if (argv.length === 3 && argv[0] === '/bin/sh' && argv[1] === '-c') return argv[2]
  return argv.map((a) => (/^[\w@%+=:,./-]+$/.test(a) ? a : `'${a.replace(/'/g, `'\\''`)}'`)).join(' ')
}

// CommandEditor sets what the container runs instead of its image's command.
export function CommandEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const current = commandText(s.spec.command)
  const [command, setCommand] = useState(current)
  const { busy, error, save } = useSave(s, onSaved)
  return (
    <SettingForm label="Start command" changed={command.trim() !== current} valid busy={busy} error={error}
      onReset={() => setCommand(current)} onSave={() => save({ command: command.trim() })}
      note="Leave empty to use the image’s own.">
      <Input mono value={command} aria-label="Start command" onChange={(e) => setCommand(e.target.value)} placeholder="the image’s own" />
    </SettingForm>
  )
}

// folderName is a volume's name for a folder: the service's, with the
// folder's last part when it has several.
export function folderName(service: string, path: string, taken: string[]): string {
  const last = (path.split('/').filter(Boolean).at(-1) ?? 'data').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '') || 'data'
  const base = `${service}-${last}`
  for (let i = 1; ; i++) {
    const name = i === 1 ? base : `${base}-${i}`
    if (!taken.includes(name)) return name
  }
}

// cleanFolder is a typed folder without a trailing slash, or '' if it is not
// one that can be kept.
export const cleanFolder = (v: string) => {
  const p = v.trim().replace(/\/+$/, '')
  return /^(\/[^/\s]+)+$/.test(p) && !p.split('/').some((x) => x === '.' || x === '..') ? p : ''
}

// StorageEditor keeps folders of a service when its container is replaced.
export function StorageEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const volumes = s.spec.volumes ?? []
  const [adding, setAdding] = useState(false)
  const [path, setPath] = useState('')
  const [removing, setRemoving] = useState('')
  const { busy, error, save } = useSave(s, onSaved)
  const folder = cleanFolder(path)
  const taken = volumes.some((v) => v.path === folder)
  const add = async () => {
    if (await save({ volumes: [...volumes, { name: folderName(s.name, folder, volumes.map((v) => v.name)), path: folder }] })) {
      setAdding(false)
      setPath('')
    }
  }
  return (
    <div className="space-y-3">
      <div className="overflow-hidden rounded-xl border border-line text-sm">
        {volumes.length === 0 && (
          <p className="border-b border-line px-4 py-3 text-zinc-400 last:border-b-0">Nothing is kept: files this app writes are lost at the next deploy.</p>
        )}
        {volumes.map((v) => (
          <div key={v.path} className="border-b border-line px-4 py-2.5 last:border-b-0">
            <div className="flex items-center justify-between gap-3">
              <span className="min-w-0">
                <span className="block break-all font-mono text-xs text-zinc-200">{v.path}{v.read_only && <span className="text-zinc-500"> (read-only)</span>}</span>
                <span className="block break-all text-xs text-zinc-500">volume {v.name}</span>
              </span>
              {canEdit && removing !== v.path && <Button size="sm" variant="ghost" aria-label={`Stop keeping ${v.path}`} onClick={() => setRemoving(v.path)}>Remove</Button>}
            </div>
            {removing === v.path && (
              <div className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2 text-xs text-zinc-300">
                <span className="min-w-0 flex-1 basis-56">The app starts again with an empty {v.path}. The files stay on the server{folderName(s.name, v.path, []) === v.name ? ', and are back if you keep the same folder again' : ` in the volume ${v.name}`}.</span>
                <span className="flex gap-1.5">
                  <Button size="sm" variant="danger" busy={busy} onClick={async () => { if (await save({ volumes: volumes.filter((x) => x.path !== v.path) })) setRemoving('') }}>Yes, remove</Button>
                  <Button size="sm" variant="ghost" disabled={busy} onClick={() => setRemoving('')}>Cancel</Button>
                </span>
              </div>
            )}
          </div>
        ))}
        {canEdit && adding && (
          <form aria-label="Keep a folder" className="space-y-3 px-4 py-3" onSubmit={(e) => { e.preventDefault(); if (folder && !taken && !busy) void add() }}>
            <Field label="Folder inside the app" hint="The image’s documentation names it, such as /data or /var/lib/app.">
              <Input mono autoFocus value={path} onChange={(e) => setPath(e.target.value)} placeholder="/data" />
            </Field>
            <p className="text-xs text-amber-300">Files the app has already saved there are lost when it deploys. If you need them, copy them out first.</p>
            {taken && <p className="text-xs text-amber-300">It is kept already.</p>}
            <div className="flex justify-end gap-1.5">
              <Button size="sm" variant="ghost" disabled={busy} onClick={() => { setAdding(false); setPath('') }}>Cancel</Button>
              <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!folder || taken}>Save and deploy</Button>
            </div>
          </form>
        )}
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {canEdit && !adding && (s.replicas > 1
        ? <p className="text-xs text-zinc-500">An app with several replicas cannot keep folders: each runs on its own server.</p>
        : <Button size="sm" onClick={() => setAdding(true)}><Icon name="plus" className="size-3.5" /> Keep a folder</Button>)}
    </div>
  )
}

// PortsEditor opens ports of the server for what is not a website.
export function PortsEditor({ s, onSaved }: { s: Service; onSaved: () => void }) {
  const ports = s.spec.ports ?? []
  const [adding, setAdding] = useState(false)
  const [host, setHost] = useState('')
  const [container, setContainer] = useState('')
  const [protocol, setProtocol] = useState('tcp')
  const { busy, error, save } = useSave(s, onSaved)
  const valid = portOK(host) && portOK(container || host)
  const add = async () => {
    if (await save({ ports: [...ports, { host_port: Number(host), container_port: Number(container || host), protocol }] })) {
      setAdding(false)
      setHost('')
      setContainer('')
    }
  }
  return (
    <div className="space-y-2">
      {ports.map((p, i) => (
        <div key={i} className="flex items-center justify-between gap-2">
          <span className="min-w-0">
            <span className="block font-mono text-xs">{p.host_ip ? `${p.host_ip}:` : ''}{p.host_port} → {p.container_port} {p.protocol ?? 'tcp'}</span>
            {!p.host_ip && <span className="block text-xs text-amber-300">Open to anyone who can reach the server</span>}
          </span>
          <Button size="sm" variant="ghost" busy={busy} aria-label={`Close port ${p.host_port}`} onClick={() => save({ ports: ports.filter((_, j) => j !== i) })}>Close</Button>
        </div>
      ))}
      {adding ? (
        <form aria-label="Open a port" className="space-y-3" onSubmit={(e) => { e.preventDefault(); if (valid && !busy) void add() }}>
          <div className="grid grid-cols-3 gap-2">
            <Field label="Server port"><Input mono autoFocus value={host} onChange={(e) => setHost(digits(e.target.value))} placeholder="25565" inputMode="numeric" /></Field>
            <Field label="App port"><Input mono value={container} onChange={(e) => setContainer(digits(e.target.value))} placeholder={host || 'same'} inputMode="numeric" /></Field>
            <Field label="Type">
              <select value={protocol} onChange={(e) => setProtocol(e.target.value)} className="h-8 w-full rounded-lg border border-line bg-canvas px-2 text-sm focus:border-accent focus:outline-none">
                <option value="tcp">TCP</option>
                <option value="udp">UDP</option>
              </select>
            </Field>
          </div>
          <p className="text-xs text-zinc-500">Anyone who can reach the server can connect to it. For a website, use a domain instead.</p>
          <div className="flex justify-end gap-1.5">
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => setAdding(false)}>Cancel</Button>
            <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>Save and deploy</Button>
          </div>
        </form>
      ) : (
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs text-zinc-500">{ports.length ? '' : 'None'}</span>
          <Button size="sm" variant="ghost" onClick={() => setAdding(true)}>Open a port</Button>
        </div>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
    </div>
  )
}

// variablesOf is a service's variables without the contents of its config
// files, which are kept among them but are not the app's.
export function variablesOf(s: Service): { env: Record<string, string>; secrets: string[] } {
  const files = (s.spec.files ?? []).map((f) => f.variable)
  return {
    env: Object.fromEntries(Object.entries(s.spec.env ?? {}).filter(([k]) => !files.includes(k))),
    secrets: (s.secret_keys ?? []).filter((k) => !files.includes(k)),
  }
}

// FilesEditor writes text files into a service's container.
export function FilesEditor({ s, canEdit, onSaved }: { s: Service; canEdit: boolean; onSaved: () => void }) {
  const files = [...(s.spec.files ?? [])].sort((a, b) => a.path.localeCompare(b.path))
  const contentOf = (variable: string) => s.spec.env?.[variable]
  const isSecret = (variable: string) => !!s.secret_keys?.includes(variable)
  // open is the path being edited; '' is a new file.
  const [open, setOpen] = useState<string | null>(null)
  const [removing, setRemoving] = useState('')
  const { busy, error, run } = useRun(onSaved)
  return (
    <div className="space-y-3">
      <div className="overflow-hidden rounded-xl border border-line text-sm empty:hidden">
        {files.map((f) => {
          const secret = isSecret(f.variable)
          const content = contentOf(f.variable)
          return (
            <div key={f.path} className="border-b border-line px-4 py-2.5 last:border-b-0">
              <div className="flex items-center justify-between gap-3">
                <span className="min-w-0">
                  <span className="block break-all font-mono text-xs text-zinc-200">{f.path}</span>
                  <span className={`block text-xs ${!secret && content === undefined ? 'text-amber-300' : 'text-zinc-500'}`}>
                    {secret ? 'secret' : content === undefined ? 'has no content yet: the app cannot start without it' : lines(content)}
                  </span>
                </span>
                {canEdit && open !== f.path && removing !== f.path && (
                  <span className="flex shrink-0 gap-1">
                    <Button size="sm" variant="ghost" aria-label={`${secret ? 'Replace' : 'Edit'} ${f.path}`} onClick={() => { setOpen(f.path); setRemoving('') }}>{secret ? 'Replace' : 'Edit'}</Button>
                    <Button size="sm" variant="ghost" aria-label={`Remove ${f.path}`} onClick={() => { setRemoving(f.path); setOpen(null) }}>Remove</Button>
                  </span>
                )}
              </div>
              {!canEdit && content !== undefined && <pre className="mt-2 max-h-72 overflow-auto rounded-lg border border-line bg-canvas p-2.5 font-mono text-xs text-zinc-300">{content}</pre>}
              {removing === f.path && (
                <div className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-line-strong bg-raised px-3 py-2 text-xs text-zinc-300">
                  <span className="min-w-0 flex-1 basis-56">This deploys the app without your file. If its image has one at this path, the app uses that.{secret ? ' Keep your own copy of the content: it is deleted here.' : ''}</span>
                  <span className="flex gap-1.5">
                    <Button size="sm" variant="danger" busy={busy} onClick={async () => { if (await run(() => api.removeFile(s.project, s.environment, s.name, f.path))) setRemoving('') }}>Remove and deploy</Button>
                    <Button size="sm" variant="ghost" disabled={busy} onClick={() => setRemoving('')}>Cancel</Button>
                  </span>
                </div>
              )}
              {open === f.path && (
                <FileForm service={s.name} className="mt-3" path={f.path} content={content ?? ''} secret={secret} taken={[]} busy={busy} onCancel={() => setOpen(null)}
                  onSave={async (file) => { if (await run(() => api.setFile(s.project, s.environment, s.name, file))) setOpen(null) }} />
              )}
            </div>
          )
        })}
        {open === '' && (
          <FileForm service={s.name} className="px-4 py-3" taken={files.map((f) => f.path)} busy={busy} onCancel={() => setOpen(null)}
            onSave={async (file) => { if (await run(() => api.setFile(s.project, s.environment, s.name, file))) setOpen(null) }} />
        )}
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      {canEdit && open !== '' && <Button size="sm" onClick={() => { setOpen(''); setRemoving('') }}><Icon name="plus" className="size-3.5" /> Add a file</Button>}
    </div>
  )
}

const lines = (text: string) => {
  const n = text === '' ? 0 : text.replace(/\n$/, '').split('\n').length
  return n === 0 ? 'empty' : n === 1 ? '1 line' : `${n} lines`
}

function FileForm({ service, path: at, content: was = '', secret: hidden = false, taken, busy, className, onSave, onCancel }: {
  service: string
  // path is that of the file being edited; a new one has none.
  path?: string
  content?: string
  secret?: boolean
  taken: string[]
  busy: boolean
  className: string
  onSave: (file: { path: string; content: string; secret: boolean }) => void
  onCancel: () => void
}) {
  const [typed, setPath] = useState(at ?? '')
  const [content, setContent] = useState(was)
  const [secret, setSecret] = useState(hidden)
  const path = at ?? (typed.trim().endsWith('/') ? '' : cleanFolder(typed))
  const used = taken.includes(path)
  // A secret's content is not known here, so saving replaces it.
  const changed = !at || hidden || content !== was || secret !== hidden
  const valid = !!path && !used && changed && !(hidden && content === '')
  return (
    <form aria-label={at ? `Edit ${at}` : 'Add a file'} className={`space-y-3 ${className}`}
      onSubmit={(e) => { e.preventDefault(); if (valid && !busy) onSave({ path, content, secret }) }}>
      {!at && (
        <Field label="Path inside the app" hint="Where the app looks for it. If the image has a file there, yours replaces it.">
          <Input mono autoFocus value={typed} onChange={(e) => setPath(e.target.value)} placeholder="/etc/app/config.yml" />
        </Field>
      )}
      <Field label={hidden ? 'New content, replacing all of the current' : 'Content'} hint={<>Can use the variables of this app and others, such as <code className="font-mono">{`\${{${service}.KEY}}`}</code>.</>}>
        <textarea value={content} onChange={(e) => setContent(e.target.value)} autoFocus={!!at} rows={12} spellCheck={false} wrap="off"
          className="block w-full resize-y rounded-lg border border-line bg-canvas px-2.5 py-2 font-mono text-xs leading-5 text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none" />
      </Field>
      <label className="flex items-start gap-2 text-xs text-zinc-300">
        <input type="checkbox" checked={secret} onChange={(e) => setSecret(e.target.checked)} className="mt-0.5 accent-[var(--color-accent)]" />
        <span>It holds a password or key<span className="block text-zinc-500">The content is hidden once saved, and left out of copies of this environment.</span></span>
      </label>
      {used && <p className="text-xs text-amber-300">This app has that file already.</p>}
      <div className="flex justify-end gap-1.5">
        <Button size="sm" variant="ghost" disabled={busy} onClick={onCancel}>Cancel</Button>
        <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!valid}>Save and deploy</Button>
      </div>
    </form>
  )
}
