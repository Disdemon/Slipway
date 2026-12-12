import { useState, type FormEvent } from 'react'
import { api, type Stack } from '../api'
import { useResource } from '../live'
import { navigate, servicePath } from '../router'
import { Button, Code, Confirm, ErrorNote, Field, Icon, Input, Modal, Pill, Tabs, Time, shortCommit } from '../ui'
import { RepoPicker } from './GitHub'

// Compose stacks: a Compose file deployed as services. See ADR-019.

const stackNameRe = /^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$/

const textareaClass =
  'w-full rounded-xl border border-line bg-canvas p-3 font-mono text-xs leading-relaxed text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none'

// guessName makes a stack name of a repository URL.
const guessName = (src: string) =>
  (src.trim().replace(/\/+$/, '').split('/').at(-1) ?? '')
    .replace(/\.git$/, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^[^a-z]+|-+$/g, '')
    .slice(0, 32)

export function CreateStack({ project, env, onClose, onCreated }: {
  project: string
  env: string
  onClose: () => void
  onCreated: () => void
}) {
  const [from, setFrom] = useState<'git' | 'paste'>('git')
  const [repo, setRepo] = useState('')
  const [branch, setBranch] = useState('main')
  const [path, setPath] = useState('')
  const [content, setContent] = useState('')
  const [name, setName] = useState('')
  const [named, setNamed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState<Stack | null>(null)

  const onRepo = (v: string) => {
    setRepo(v)
    if (!named) setName(guessName(v))
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (!stackNameRe.test(name)) return setError('Give the stack a name: lowercase letters, digits and dashes.')
    setBusy(true)
    try {
      const st = await api.putStack(project, env, name, from === 'git'
        ? { git: { repository: repo.trim(), branch: branch.trim() || 'main', path: path.trim() || undefined } }
        : { content })
      setDone(st)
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
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="layers" className="size-5 text-zinc-400" />Deploy a Compose file</span>} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Tabs value={from} onChange={setFrom} tabs={[{ id: 'git', label: 'From a repository' }, { id: 'paste', label: 'Paste it' }]} />
        {from === 'git' ? (
          <>
            <RepoPicker selected={repo} onPick={(r) => { onRepo(r.url); setBranch(r.default_branch || 'main') }} />
            <div className="grid gap-3 sm:grid-cols-[1fr_8rem]">
              <Field label="Repository" hint="Services with build: are built from it, and every push to the branch applies the file again.">
                <Input mono value={repo} onChange={(e) => onRepo(e.target.value)} placeholder="https://github.com/you/app" />
              </Field>
              <Field label="Branch"><Input mono value={branch} onChange={(e) => setBranch(e.target.value)} /></Field>
            </div>
            <Field label="Compose file (optional)" hint="Its path in the repository. Empty means compose.yaml or docker-compose.yml at the root.">
              <Input mono value={path} onChange={(e) => setPath(e.target.value)} placeholder="deploy/compose.yaml" />
            </Field>
          </>
        ) : (
          <Field label="Compose file" hint="Services with build: need the file in a repository; here they are left out.">
            <textarea value={content} onChange={(e) => setContent(e.target.value)} spellCheck={false} rows={14}
              placeholder={'services:\n  web:\n    image: nginx:1.27\n    ports: ["8080:80"]'} className={textareaClass} />
          </Field>
        )}
        <Field label="Stack name" hint="Each of its services becomes a service of its own; the stack only keeps them in step with the file.">
          <Input mono value={name} onChange={(e) => { setNamed(true); setName(e.target.value.toLowerCase()) }} placeholder="app" />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-2 pt-2">
          <span className="text-xs text-zinc-500">Postgres, MySQL and Redis with a password become databases with backups.</span>
          <div className="flex gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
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
        ) : 'From a pasted file.'}{' '}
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
        <div className="rounded-xl border border-amber-900/60 bg-amber-950/20 p-3 text-xs text-amber-200">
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

// StackList shows an environment's stacks over its canvas.
export function StackList({ project, env }: { project: string; env: string }) {
  const { data: stacks } = useResource(() => api.stacks(project, env), [project, env])
  const [open, setOpen] = useState<string | null>(null)
  if (!stacks?.length) return null
  const shown = stacks.find((s) => s.name === open)
  return (
    <>
      <div className="pointer-events-none absolute left-4 top-4 z-10 flex flex-wrap gap-2">
        {stacks.map((st) => (
          <button key={st.id} type="button" onClick={() => setOpen(st.name)}
            className="pointer-events-auto flex items-center gap-2 rounded-lg border border-line-strong bg-panel/90 px-2.5 py-1.5 text-xs shadow-lg shadow-black/30 backdrop-blur hover:border-zinc-500">
            <Icon name="layers" className="size-3.5 text-zinc-400" />
            <span className="font-medium">{st.name}</span>
            <span className="text-zinc-500">{st.services.length} services</span>
            {st.error ? <Pill tone="bad">failed</Pill> : st.warnings.length + st.removed.length > 0 && <Pill tone="warn">{st.warnings.length + st.removed.length}</Pill>}
          </button>
        ))}
      </div>
      {shown && <StackDetail stack={shown} onClose={() => setOpen(null)} />}
    </>
  )
}

function StackDetail({ stack: initial, onClose }: { stack: Stack; onClose: () => void }) {
  const [st, setSt] = useState(initial)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [forget, setForget] = useState(false)
  const [showFile, setShowFile] = useState(false)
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
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="layers" className="size-5 text-zinc-400" />{st.name}</span>} onClose={onClose}>
      <StackSummary stack={st} />
      {showFile && <pre className="mt-4 max-h-80 overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-xs text-zinc-300">{st.content}</pre>}
      {error && <div className="mt-4"><ErrorNote>{error}</ErrorNote></div>}
      <div className="flex items-center justify-between gap-2 pt-5">
        <Button variant="ghost" onClick={() => setForget(true)}><Icon name="trash" /> Forget stack</Button>
        <div className="flex gap-2">
          <Button variant="ghost" onClick={() => setShowFile(!showFile)}><Icon name="code" /> {showFile ? 'Hide' : 'Show'} file</Button>
          <Button variant="accent" busy={busy} onClick={apply}><Icon name="refresh" /> {st.git ? 'Apply the branch again' : 'Apply again'}</Button>
        </div>
      </div>
    </Modal>
  )
}
