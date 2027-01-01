import { useState, type FormEvent } from 'react'
import { api, type GitSource, type Service } from '../api'
import { useResource } from '../live'
import { Button, ErrorNote, Field, Input, Modal, toast } from '../ui'
import { parseRepository } from './CreateService'

const builders = [
  ['', 'Find out by itself', 'With its Dockerfile if there is one, and Railpack if not.'],
  ['dockerfile', 'Its Dockerfile', ''],
  ['railpack', 'Railpack', 'Finds out what the app is, without a Dockerfile.'],
] as const

// SourceForm changes what a service is built from: another repository, branch
// or folder, or git in place of an image. Everything else about it stays.
export function SourceForm({ s, onSaved, onClose }: { s: Service; onSaved: () => void; onClose: () => void }) {
  const git: Partial<GitSource> = s.git?.repository === 'upload' ? {} : s.git ?? {}
  const [repository, setRepository] = useState(git.repository ?? '')
  const [branch, setBranch] = useState(git.repository ? git.branch || 'main' : '')
  const [context, setContext] = useState(git.context ?? '')
  const [builder, setBuilder] = useState(git.builder ?? '')
  const [dockerfile, setDockerfile] = useState(git.dockerfile ?? '')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const url = parseRepository(repository).url
  const same = url === git.repository
  const branches = useResource(['branches', s.project, s.environment, s.name], () => (git.repository ? api.branches(s.project, s.environment, s.name) : Promise.resolve(undefined)))
  const folder = context.trim().replace(/^\/+|\/+$/g, '')
  const changed = !same || (branch.trim() || 'main') !== (git.branch || 'main') || folder !== (git.context ?? '') || builder !== (git.builder ?? '') ||
    (builder !== 'railpack' && dockerfile.trim() !== (git.dockerfile ?? '')) || !!token.trim()
  // A link to a folder on GitHub or GitLab says all three.
  const typed = (v: string) => {
    const p = parseRepository(v)
    setRepository(p.branch ? p.url : v)
    if (p.branch) setBranch(p.branch)
    if (p.context) setContext(p.context)
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.setSource(s.project, s.environment, s.name, {
        repository: url, branch: branch.trim() || undefined, context: folder || undefined, builder: builder || undefined,
        dockerfile: (builder !== 'railpack' && dockerfile.trim()) || undefined, git_token: token.trim() || undefined,
      })
      toast(`${s.name} is being built from there`)
      onSaved()
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={s.git ? 'Change the source' : 'Build from git'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <p className="text-sm text-zinc-400">
          Variables, domains and everything else stay. It is built right away, and runs what it runs now until that build is done.
        </p>
        <Field label="Repository">
          <Input required mono value={repository} onChange={(e) => typed(e.target.value)} placeholder="https://github.com/you/app" autoCapitalize="none" data-autofocus />
        </Field>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Branch">
            <Input mono value={branch} onChange={(e) => setBranch(e.target.value)} placeholder="main" list="source-branches" autoCapitalize="none" />
          </Field>
          <Field label="Folder" hint="Empty for the whole repository">
            <Input mono value={context} onChange={(e) => setContext(e.target.value)} placeholder="apps/web" autoCapitalize="none" />
          </Field>
        </div>
        {same && !!branches.data?.branches?.length && <datalist id="source-branches">{branches.data.branches.map((b) => <option key={b} value={b} />)}</datalist>}
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Build with" hint={builders.find(([id]) => id === builder)?.[2]}>
            <select value={builder} onChange={(e) => setBuilder(e.target.value as typeof builder)} className="h-8 w-full rounded-lg border border-line-strong/70 bg-canvas px-2 text-sm text-zinc-100 outline-none focus:border-accent">
              {builders.map(([id, name]) => <option key={id} value={id}>{name}</option>)}
            </select>
          </Field>
          {builder !== 'railpack' && (
            <Field label="Dockerfile" hint="From the folder above">
              <Input mono value={dockerfile} onChange={(e) => setDockerfile(e.target.value)} placeholder="Dockerfile" autoCapitalize="none" />
            </Field>
          )}
        </div>
        <Field label="Access token" hint={s.git_token_set ? (same ? 'It has one. Type another to replace it.' : 'The one it has goes to no other repository.') : 'Only for a private repository on a git host that is not connected in Settings'}>
          <Input type="password" mono value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy} disabled={!changed || !url}>Save and build</Button>
        </div>
      </form>
    </Modal>
  )
}
