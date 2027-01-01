import { useState, type FormEvent, type ReactNode } from 'react'
import { api, type Stack } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { navigate, servicePath } from '../router'
import { Button, Code, Confirm, ErrorNote, Field, Icon, Input, Modal, Pill, Tabs, Time, shortCommit } from '../ui'
import { Editor } from '../Editor'
import { AppUpdateDialog } from './AppUpdate'
import { plural } from '../cluster'
import { readEnv } from '../dotenv'
import { AppMark, hasMark } from '../logos'
import { useUnfinished, type Creating, type Unfinished } from './Create'
import { RepoPicker } from './GitHub'

// Compose stacks: a Compose file deployed as services. See ADR-019.

const stackNameRe = /^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$/

// guessName makes a stack name of a repository URL.
const guessName = (src: string) =>
  (src.trim().replace(/\/+$/, '').split('/').at(-1) ?? '')
    .replace(/\.git$/, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^[^a-z]+|-+$/g, '')
    .slice(0, 32)

type Typed = Unfinished & { from: 'git' | 'paste'; branch: string; path: string; content: string; vars: string; name: string; named: boolean }

export function CreateStack({ initial, project, env, onBack, onClose, onCreated }: {
  initial: Creating
  project: string
  env: string
  onBack?: () => void
  onClose: () => void
  onCreated: () => void
}) {
  const form = useUnfinished<Typed>(project, env, () => ({ creating: initial, source: initial.source ?? '', from: 'git', branch: initial.branch || 'main', path: initial.path ?? '',
    content: '', vars: '', name: guessName(initial.source ?? ''), named: false }), (v) => !!(v.content.trim() || v.vars.trim()), onClose)
  const { value: { from, source: repo, branch, path, content, vars, name }, put } = form
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState<Stack | null>(null)

  const onRepo = (source: string) => put((v) => ({ source, name: v.named ? v.name : guessName(source) }))

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (!stackNameRe.test(name)) return setError('Give the stack a name: lowercase letters, digits and dashes.')
    const variables = vars.trim() ? Object.fromEntries(readEnv(vars).map((r) => [r.key, r.value])) : undefined
    setBusy(true)
    try {
      const st = await api.putStack(project, env, name, from === 'git'
        ? { git: { repository: repo.trim(), branch: branch.trim() || 'main', path: path.trim() || undefined }, variables }
        : { content, variables })
      setDone(st)
      form.done()
      onCreated()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (done) {
    return (
      <Modal wide title={`${done.name} is deployed`} onClose={onClose}>
        <StackSummary stack={done} />
        <div className="flex justify-end pt-4"><Button variant="accent" onClick={onClose} data-autofocus>Done</Button></div>
      </Modal>
    )
  }
  const ready = from === 'git' ? repo.trim() !== '' : content.trim() !== ''
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="layers" className="size-5 text-zinc-400" />Deploy a Compose file</span>} onBack={onBack} onClose={form.close}>
      <form onSubmit={submit} className="space-y-4">
        <div><Tabs value={from} onChange={(from) => put({ from })} tabs={[{ id: 'git', label: 'From a repository' }, { id: 'paste', label: 'Paste it' }]} /></div>
        {from === 'git' ? (
          <>
            <RepoPicker selected={repo} onPick={(r) => { onRepo(r.url); put({ branch: r.default_branch || 'main' }) }} />
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <Field label="Repository" hint={<>Services that use <code>build:</code> are built from it, and every push to the branch applies the file again.</>}>
                <Input mono value={repo} onChange={(e) => onRepo(e.target.value)} placeholder="https://github.com/you/app" />
              </Field>
              <Field label="Branch"><Input mono value={branch} onChange={(e) => put({ branch: e.target.value })} /></Field>
            </div>
            <Field label="Compose file (optional)" hint="Its path in the repository. Empty means compose.yaml or docker-compose.yml at the root.">
              <Input mono value={path} onChange={(e) => put({ path: e.target.value })} placeholder="deploy/compose.yaml" />
            </Field>
          </>
        ) : (
          <Field label="Compose file" hint={<>Services that use <code>build:</code> only work from a repository. Pasted here, they are left out.</>}>
            <Editor value={content} onChange={(content) => put({ content })} language="yaml" wrap aria-label="Compose file"
              placeholder={'services:\n  web:\n    image: nginx:1.27\n    ports: ["8080:80"]'}
              className="h-80 w-full resize-y rounded-xl border border-line bg-canvas text-xs leading-relaxed text-zinc-100 focus-within:border-accent" />
          </Field>
        )}
        <Field label="Its .env file (optional)" hint={<>The values its file takes as <code>{'${NAME}'}</code>. They are kept as secrets, and used again whenever the file is applied.</>}>
          <textarea value={vars} onChange={(e) => put({ vars: e.target.value })} spellCheck={false} rows={3} placeholder={'DB_PASSWORD=...'}
            className="w-full resize-y rounded-lg border border-line-strong/70 bg-canvas px-2.5 py-2 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 hover:border-line-strong focus:border-accent focus:outline-none" />
        </Field>
        <Field label="Stack name" hint="Each of its services becomes a service of its own; the stack only keeps them in step with the file.">
          <Input mono value={name} onChange={(e) => put({ named: true, name: e.target.value.toLowerCase() })} placeholder="app" />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-3 pt-2 max-sm:flex-col max-sm:items-stretch">
          <span className="text-xs text-zinc-500">Postgres, MySQL, MariaDB, MongoDB and Redis with a password become databases with backups.</span>
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => { form.done(); onClose() }}>Cancel</Button>
            <Button variant="accent" type="submit" busy={busy} disabled={!ready}><Icon name="rocket" /> Deploy</Button>
          </div>
        </div>
      </form>
    </Modal>
  )
}

function StackSummary({ stack: st }: { stack: Stack }) {
  return (
    <div className="space-y-4 text-sm">
      <div className="text-zinc-400">
        {st.git ? (
          <>From <Code>{st.git.repository.replace(/^https:\/\//, '').replace(/\.git$/, '')}</Code> <Code>{st.git.path}</Code> on <Code>{st.git.branch}</Code>{st.commit && <> at <Code>{shortCommit(st.commit)}</Code></>}.</>
        ) : st.template ? 'From the Marketplace.' : 'From a pasted file.'}{' '}
        Applied <Time iso={st.applied_at} />.
      </div>
      <div>
        <div className="mb-1.5 text-xs font-medium text-zinc-400">Services</div>
        <div className="flex flex-wrap gap-1.5">
          {st.services.map((s) => (
            <button key={s} type="button" onClick={() => navigate(servicePath(st.project, st.environment, s))}
              className="rounded-lg border border-line bg-raised px-2 py-1 font-mono text-xs text-zinc-200 hover:border-zinc-500">{s}</button>
          ))}
        </div>
      </div>
      {st.error && <ErrorNote>The last change to the file could not be applied: {st.error}</ErrorNote>}
      {st.removed.length > 0 && (
        <div className="rounded-xl border border-amber-500/25 bg-amber-500/10 p-3 text-xs text-amber-200">
          No longer in the file, still running: <span className="font-mono">{st.removed.join(', ')}</span>. Remove each from its settings when you no longer need it.
        </div>
      )}
      {st.warnings.length > 0 && (
        <div>
          <div className="mb-1.5 text-xs font-medium text-zinc-400">Left out or changed ({st.warnings.length})</div>
          <ul className="max-h-64 space-y-1 overflow-auto rounded-xl border border-line bg-canvas p-3 text-xs leading-relaxed text-zinc-400">
            {st.warnings.map((w, i) => <li key={i} className="flex gap-2"><span className="text-amber-400">•</span><span>{w}</span></li>)}
          </ul>
        </div>
      )}
    </div>
  )
}

const titleOf = (st: Stack) => st.template?.title ?? (st.kind === 'slipway' ? 'slipway.toml' : st.name)

function StackIcon({ st, className }: { st: Stack; className: string }) {
  if (st.template && hasMark(st.template.name)) return <AppMark name={st.template.name} className={className} />
  return <Icon name={st.template ? 'tidy' : st.kind === 'slipway' ? 'code' : 'layers'} className={`${className} text-zinc-400`} />
}

// StackList is the corner of the map with its stacks, after lead; on a phone
// they are above the list of services.
export function StackList({ project, env, lead, phone }: { project: string; env: string; lead?: ReactNode; phone?: boolean }) {
  const { data: stacks } = useResource(['stacks', project, env], () => api.stacks(project, env))
  const [open, setOpen] = useState<string | null>(null)
  const [update, setUpdate] = useState<string | null>(null)
  const can = useCan('developer')
  const shown = stacks?.find((s) => s.name === open)
  const updating = stacks?.find((s) => s.name === update)
  if (!stacks?.length && !lead) return null
  return (
    <>
      <div className={phone ? 'flex flex-wrap gap-2 empty:hidden' : 'pointer-events-none absolute left-4 top-4 z-10 flex flex-wrap gap-2'}>
        {lead}
        {stacks?.map((st) => (
          <div key={st.id} className={`pointer-events-auto flex items-center rounded-lg border border-line-strong bg-panel/90 text-xs shadow-lg shadow-black/30 backdrop-blur ${phone ? 'h-11' : ''}`}>
            <button type="button" onClick={() => setOpen(st.name)} className="flex h-full items-center gap-2 rounded-lg px-2.5 py-1.5 hover:bg-hover">
              <StackIcon st={st} className="size-3.5" />
              <span className="font-medium">{titleOf(st)}</span>
              <span className="text-zinc-500">{plural(st.services.length, 'service')}</span>
              {st.error ? <Pill tone="bad">failed</Pill> : st.warnings.length + st.removed.length > 0 && <Pill tone="warn">{st.warnings.length + st.removed.length}</Pill>}
            </button>
            {st.update && can && (
              <button type="button" aria-label={`Update ${titleOf(st)}`} onClick={() => setUpdate(st.name)} className={`mr-1.5 rounded-md bg-accent/12 px-2 font-medium text-accent-strong hover:bg-accent/20 ${phone ? 'h-8' : 'py-0.5'}`}>Update</button>
            )}
          </div>
        ))}
      </div>
      {shown && <StackDetail stack={shown} onClose={() => setOpen(null)} />}
      {updating && <AppUpdateDialog stack={updating} onClose={() => setUpdate(null)} onUpdated={(st) => { setUpdate(null); if (st.warnings.length) setOpen(st.name) }} />}
    </>
  )
}

function StackDetail({ stack: initial, onClose }: { stack: Stack; onClose: () => void }) {
  const [st, setSt] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [forget, setForget] = useState(false)
  const [showFile, setShowFile] = useState(false)
  const [updating, setUpdating] = useState(false)
  const can = useCan('developer')
  const apply = async () => {
    setBusy(true)
    setError('')
    try {
      setSt(await api.applyStack(st.project, st.environment, st.name))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }
  if (forget) {
    return (
      <Confirm title={`Forget ${st.name}?`} confirm="Forget stack" danger onClose={() => setForget(false)}
        onConfirm={async () => { await api.deleteStack(st.project, st.environment, st.name); onClose() }}
        body={<>Its services keep running as they are, and pushes no longer change them. Remove them one by one if you no longer need them.</>} />
    )
  }
  if (updating) return <AppUpdateDialog stack={st} onClose={() => setUpdating(false)} onUpdated={(next) => { setSt(next); setUpdating(false); if (!next.warnings.length) onClose() }} />
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><StackIcon st={st} className="size-5" />
      {st.template?.title ?? (st.kind === 'slipway' ? `slipway.toml (${st.name})` : st.name)}</span>} onClose={onClose}>
      {st.update && (
        <div className="mb-4 flex flex-wrap items-center gap-3 rounded-xl border border-accent/40 bg-accent/10 p-3 text-sm">
          <span className="min-w-0 flex-1 basis-56"><span className="font-medium">A newer version is out.</span> <span className="text-zinc-400">Nothing changes until you confirm.</span></span>
          {can && <Button size="sm" variant="accent" onClick={() => setUpdating(true)}>See the update</Button>}
        </div>
      )}
      <StackSummary stack={st} />
      {st.content_hidden && <p className="mt-4 text-sm text-zinc-400">Its file can hold passwords, so only Developers and above see it.</p>}
      {showFile && <pre className="mt-4 max-h-80 overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-xs text-zinc-300">{st.content}</pre>}
      {error && <div className="mt-4"><ErrorNote>{error}</ErrorNote></div>}
      <div className="flex flex-wrap items-center justify-between gap-2 pt-5">
        {can && <Button variant="ghost" onClick={() => setForget(true)}><Icon name="trash" /> Forget stack</Button>}
        <div className="flex gap-2">
          {!st.content_hidden && <Button variant="ghost" onClick={() => setShowFile(!showFile)}><Icon name="code" /> {showFile ? 'Hide' : 'Show'} file</Button>}
          {can && <Button variant={st.template && !st.error ? 'ghost' : 'accent'} busy={busy} onClick={apply}><Icon name="refresh" /> {st.git ? 'Apply the branch again' : 'Apply again'}</Button>}
        </div>
      </div>
    </Modal>
  )
}

// download saves text as a file in the browser.
function download(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }))
  const a = document.createElement('a')
  a.href = url
  a.download = name.split('/').at(-1) ?? name
  a.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

// ExportEnvironment writes an environment as a slipway.toml, or ejects it
// to what runs it without Slipway (ADR-020).
export function ExportEnvironment({ project, env, onClose }: { project: string; env: string; onClose: () => void }) {
  const [mode, setMode] = useState<'toml' | 'eject'>('toml')
  const [withSecrets, setWithSecrets] = useState(false)
  const [files, setFiles] = useState<Record<string, string> | null>(null)
  const [notes, setNotes] = useState<string[]>([])
  const [shown, setShown] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (m: 'toml' | 'eject', secrets: boolean) => {
    setBusy(true)
    setError('')
    try {
      if (m === 'toml') {
        setFiles({ 'slipway.toml': await api.exportManifest(project, env) })
        setNotes([])
        setShown('slipway.toml')
      } else {
        const out = await api.eject(project, env, secrets)
        setFiles(out.files)
        setNotes(out.notes ?? [])
        setShown(Object.keys(out.files).includes('docker-compose.yml') ? 'docker-compose.yml' : Object.keys(out.files)[0] ?? '')
      }
    } catch (err) {
      setFiles(null)
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }
  const pick = (m: 'toml' | 'eject') => {
    setMode(m)
    setFiles(null)
  }
  const names = Object.keys(files ?? {}).sort()
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="code" className="size-5 text-zinc-400" />Export {project} / {env}</span>} onClose={onClose}>
      <div className="space-y-4 text-sm">
        <div><Tabs value={mode} onChange={pick} tabs={[{ id: 'toml', label: 'slipway.toml' }, { id: 'eject', label: 'Eject' }]} /></div>
        <p className="text-zinc-400">
          {mode === 'toml'
            ? <>The environment's services and databases as a <Code>slipway.toml</Code>. Commit it next to your code and apply it with <Code>slip up</Code>; secrets are listed by name only.</>
            : <>What runs the environment without Slipway: <Code>docker-compose.yml</Code>, a <Code>Caddyfile</Code> for its domains, a <Code>.env</Code> and backup scripts. Nothing here changes.</>}
        </p>
        {mode === 'eject' && (
          <label className="flex items-center gap-2 text-zinc-300">
            <input type="checkbox" checked={withSecrets} onChange={(e) => { setWithSecrets(e.target.checked); setFiles(null) }} />
            Put the secrets' values in <Code>.env</Code>
          </label>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        {files && (
          <div className="space-y-2">
            <div className="flex flex-wrap gap-1.5">
              {names.map((n) => (
                <button key={n} type="button" onClick={() => setShown(n)}
                  className={`rounded-lg border px-2 py-1 font-mono text-xs ${n === shown ? 'border-zinc-500 bg-hover text-zinc-100' : 'border-line bg-raised text-zinc-400 hover:border-zinc-500'}`}>{n}</button>
              ))}
            </div>
            <pre className="max-h-80 overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-xs text-zinc-300">{files[shown]}</pre>
            {notes.length > 0 && (
              <ul className="space-y-1 rounded-xl border border-amber-500/25 bg-amber-500/10 p-3 text-xs text-amber-200">
                {notes.map((n, i) => <li key={i}>• {n}</li>)}
              </ul>
            )}
          </div>
        )}
        <div className="flex justify-end gap-2 pt-1">
          {files ? (
            <>
              {mode === 'eject' && <Button variant="ghost" onClick={() => names.forEach((n) => download(n, files[n]))}>Download all</Button>}
              <Button variant="accent" onClick={() => download(shown, files[shown])}>Download {shown.split('/').at(-1)}</Button>
            </>
          ) : (
            <Button variant="accent" busy={busy} onClick={() => run(mode, withSecrets)}>{mode === 'toml' ? 'Export' : 'Eject'}</Button>
          )}
        </div>
        {mode === 'eject' && files && <p className="text-xs text-zinc-500">Download all saves each file on its own; the CLI writes them in their folders: <Code>slip eject --project {project}{env !== 'production' ? ` --environment ${env}` : ''}</Code></p>}
      </div>
    </Modal>
  )
}
