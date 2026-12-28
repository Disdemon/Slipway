import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type Preview, type PreviewMade, type Project, type Service } from '../api'
import { ServiceTile } from '../logos'
import { Button, CopyButton, ErrorNote, Field, Icon, Input, Loading, Modal, Tabs, Time, toast, type IconName } from '../ui'
import { PreviewForm } from './Previews'

// A preview of a branch, or of an image in the place of an app's own. See
// docs/adr/0105-branch-and-image-previews.md.

// ofPreview says what a preview is of: in a menu's row, and in a sentence.
export function ofPreview(p: Preview): { icon: IconName; short: string; what: string } {
  if (p.kind === 'branch') return { icon: 'git', short: p.branch ?? '', what: `Branch ${p.branch}` }
  if (p.kind === 'image') return { icon: 'box', short: (p.image ?? '').split('/').pop()!, what: `${p.service} with ${p.image}` }
  return { icon: 'pr', short: `#${p.pr}`, what: `Pull request #${p.pr}` }
}

const fromGit = (s: Service) => !!s.git && s.git.repository !== 'upload'

export function NewPreview({ project: p, services, app, onClose, onMade, onTurnedOn }: {
  project: Project
  services: Service[]
  app?: string
  onClose: () => void
  onMade: (env: string) => void
  onTurnedOn: () => void
}) {
  const base = p.previews?.base || PRODUCTION
  const apps = useMemo(() => services.filter((s) => s.project === p.name && s.environment === base && !s.database)
    .sort((a, b) => Number(fromGit(b)) - Number(fromGit(a)) || Number(!!b.domains.length) - Number(!!a.domains.length) || a.name.localeCompare(b.name)), [services, p.name, base])
  const [name, setName] = useState(app ?? '')
  const svc = apps.find((s) => s.name === name) ?? apps[0]
  const git = !!svc && fromGit(svc)
  const [want, setWant] = useState<'branch' | 'image'>('branch')
  const kind = git ? want : 'image'
  const [list, setList] = useState<{ of: string; names?: string[]; head?: string; error?: string }>({ of: '' })
  const [filter, setFilter] = useState('')
  const [branch, setBranch] = useState('')
  const [image, setImage] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [made, setMade] = useState<PreviewMade | null>(null)
  const [values, setValues] = useState(false)

  const repository = git ? svc.git!.repository : ''
  const service = svc?.name
  useEffect(() => {
    if (!repository || !service || !p.previews) return
    let gone = false
    api.branches(p.name, base, service)
      .then((l) => !gone && setList({ of: repository, names: l.branches, head: l.default }))
      .catch((e) => !gone && setList({ of: repository, error: e instanceof Error ? e.message : String(e) }))
    return () => { gone = true }
    // Apps of one repository have the same branches.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [repository, p.name, base, !!p.previews])

  if (!p.previews) return <PreviewForm project={p} onClose={onClose} onSaved={onTurnedOn} next />

  const branches = list.of === repository ? list.names : undefined
  const failed = list.of === repository ? list.error : undefined
  // A pull request's preview says owner/name, a branch's the whole address.
  const here = (p.environments ?? []).filter((e) => e.preview?.repository && (repository === e.preview.repository || repository.endsWith(`/${e.preview.repository}`)))
  const has = (b: string) => here.find((e) => e.preview!.branch === b && e.preview!.kind === 'branch') ?? here.find((e) => e.preview!.branch === b)
  const shown = (branches ?? []).filter((b) => b.toLowerCase().includes(filter.trim().toLowerCase()))
  const own = svc && !git ? (svc.spec.image ?? '').replace(/@.*$/, '') : ''
  const value = kind === 'image' ? image.trim() : failed ? filter.trim() : shown.includes(branch) ? branch : ''
  const update = kind === 'branch' ? !!value && has(value)?.preview?.kind === 'branch'
    : (p.environments ?? []).some((e) => e.preview?.kind === 'image' && e.preview.service === svc?.name && e.preview.image === value)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!svc || !value) return
    setBusy(true)
    setError('')
    try {
      const out = await api.createPreview(p.name, { service: svc.name, [kind]: value })
      onTurnedOn()
      if (out.notes.length) setMade(out)
      else onMade(out.preview.environment)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (made && values) {
    const missing = [...new Set(services.filter((s) => s.project === p.name && s.environment === base && !s.database).flatMap((s) => s.secret_keys ?? []))].sort()
    return <PreviewForm project={p} values={missing} next onClose={() => setValues(false)} onSaved={async () => {
      // The preview there is takes them too.
      await api.createPreview(p.name, { service: svc.name, [kind]: value }).catch((e) => toast(e instanceof Error ? e.message : String(e)))
      onTurnedOn()
      onMade(made.preview.environment)
    }} />
  }
  if (made) {
    const open = () => onMade(made.preview.environment)
    const secrets = made.notes.some((n) => n.includes('secrets'))
    return (
      <Modal title={`${made.preview.environment} is ${made.building.length ? 'being built' : 'starting'}`} onClose={open}>
        <div className="space-y-4">
          <PreviewAddresses services={services.filter((s) => s.project === p.name && s.environment === made.preview.environment)} />
          <ul className="space-y-2 text-sm text-zinc-300">
            {made.notes.map((n) => <li key={n} className="flex gap-2"><Icon name="alert" className="mt-0.5 size-4 shrink-0 text-zinc-500" /><span className="min-w-0 break-words">{n}</span></li>)}
          </ul>
          {secrets && <p className="text-sm text-zinc-400">Previews never get secrets. If an app needs one to start, give previews a test value for it.</p>}
          <div className="flex justify-end gap-2">{secrets && <Button onClick={() => setValues(true)}>Set test values</Button>}<Button variant="accent" onClick={open}>Watch it start</Button></div>
        </div>
      </Modal>
    )
  }
  return (
    <Modal title={`New preview of ${p.name}`} onClose={onClose}>
      {!svc ? (
        <div className="space-y-4">
          <p className="text-sm text-zinc-400">There is no app in {base} to preview yet.</p>
          <div className="flex justify-end"><Button onClick={onClose}>Close</Button></div>
        </div>
      ) : (
        <form onSubmit={submit} className="space-y-4">
          <p className="text-sm text-zinc-400">A temporary copy of <span className="text-zinc-100">{base}</span>, at an address of its own, with the branch or image you pick. Everything else runs what {base} runs now, with empty databases and without secrets. It is removed after {stays({ ttl: p.previews.ttl_seconds })} without an update.</p>
          <div>
          <div className="mb-1.5 text-sm font-medium text-zinc-300">Which app</div>
          <div role="radiogroup" aria-label="Which app" className="flex flex-wrap gap-2">
            {apps.map((s) => (
              <button key={s.name} type="button" role="radio" aria-checked={s === svc} onClick={() => { setName(s.name); setError('') }}
                className={`flex h-9 items-center gap-2 rounded-lg border px-2.5 text-sm ${s === svc ? 'border-accent/60 bg-accent/10 text-zinc-100' : 'border-line text-zinc-400 hover:border-line-strong hover:text-zinc-100'}`}>
                <ServiceTile service={s} size="sm" className="size-5! rounded!" />{s.name}
              </button>
            ))}
          </div>
          </div>
          {git && <Tabs className="h-10 border-b border-line" value={want} onChange={(k) => { setWant(k); setError('') }} tabs={[{ id: 'branch', label: 'A branch' }, { id: 'image', label: 'Another image' }]} />}
          {kind === 'branch' ? (
            <div className="space-y-2 pt-1">
              <Input value={filter} onChange={(e) => { setFilter(e.target.value); setError('') }} autoFocus aria-label="Branch" placeholder={failed ? 'feature/gift-cards' : 'Find a branch'} mono={!!failed} />
              {failed ? <p className="text-xs text-zinc-500">Slipway could not list the branches, so type its name. {failed}</p>
                : !branches ? <Loading className="h-52 pt-2" rows={4} />
                  : (
                    <ul role="listbox" aria-label="Branches" className="h-52 overflow-y-auto rounded-lg border border-line bg-canvas p-1">
                      {shown.slice(0, 200).map((b) => {
                        const at = has(b)
                        return (
                          <li key={b} role="option" aria-selected={b === branch}>
                            <button type="button" onClick={() => { setBranch(b); setError('') }}
                              className={`flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm ${b === branch ? 'bg-accent/10 text-zinc-100' : 'text-zinc-300 hover:bg-raised'}`}>
                              <Icon name={b === branch ? 'check' : 'git'} className={`size-3.5 shrink-0 ${b === branch ? 'text-accent-strong' : 'text-zinc-500'}`} />
                              <span className="min-w-0 truncate font-mono text-xs" title={b}>{b}</span>
                              <span className="ml-auto shrink-0 text-xs text-zinc-500">{at ? (at.preview!.kind === 'branch' ? 'has a preview' : `pull request #${at.preview!.pr}`) : b === (svc.git!.branch || list.head) ? `${base} runs this` : ''}</span>
                            </button>
                          </li>
                        )
                      })}
                      {shown.length === 0 && <li className="px-2.5 py-2 text-sm text-zinc-500">No branch matches.</li>}
                      {shown.length > 200 && <li className="px-2.5 py-2 text-xs text-zinc-500">{shown.length - 200} more. Type to narrow them down.</li>}
                    </ul>
                  )}
              <p className="text-xs text-zinc-500">Every app built from this repository uses the branch. With its webhook or a connected git host, each push updates the preview and deleting the branch removes it.</p>
            </div>
          ) : (
            <div className="pt-1"><Field label={`Image to run as ${svc.name}`} hint={<>{own ? <>It runs <span className="break-all font-mono text-zinc-300">{own}</span> now. </> : 'It runs in the place of what is built from the repository. '}{'A new version under the same tag is not noticed: choose Update now on the preview.'}</>}>
              <Input mono value={image} onChange={(e) => { setImage(e.target.value); setError('') }} autoFocus
                placeholder={own ? `${own.replace(/:[^:/]*$/, '')}:next` : `ghcr.io/acme/${svc.name}:next`} />
            </Field></div>
          )}
          {update && <p className="text-sm text-zinc-400">There is a preview of this already. It is brought up to date and its time starts over.</p>}
          {error && <ErrorNote>{error}</ErrorNote>}
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button variant="accent" type="submit" busy={busy} disabled={!value}>{update ? 'Update preview' : 'Create preview'}</Button>
          </div>
        </form>
      )}
    </Modal>
  )
}

// stays is how long a preview is kept from its last update, in words.
export function stays(of: Preview | { ttl: number }): string {
  const hours = Math.round('ttl' in of ? of.ttl / 3600 : (Date.parse(of.expires_at) - Date.parse(of.updated_at)) / 3_600_000)
  return hours % 24 ? `${hours} hours` : hours === 24 ? '1 day' : `${hours / 24} days`
}

// PreviewStays says until when a preview stays.
export function PreviewStays({ p }: { p: Preview }) {
  return <>removed <Time iso={p.expires_at} /> unless {p.kind === 'pull_request' ? 'pushed to' : 'updated'}</>
}

// PreviewAddresses are where a preview is served, to open or to send.
export function PreviewAddresses({ services }: { services: Service[] }) {
  const hosts = services.flatMap((s) => s.domains.map((d) => d.host))
  if (hosts.length === 0) return null
  return (
    <div className="min-w-0 text-sm">
      {hosts.slice(0, 2).map((h) => (
        <div key={h} className="flex min-w-0 items-center gap-1">
          <a href={`https://${h}`} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-1.5 font-mono text-xs text-accent-strong hover:underline">
            <span className="min-w-0 break-words">{h.split('.').map((x, i) => <span key={i}>{i > 0 && <>.<wbr /></>}{x}</span>)}</span><Icon name="external" className="size-3.5 shrink-0" />
          </a>
          <CopyButton text={`https://${h}`} />
        </div>
      ))}
      {hosts.length > 2 && <div className="text-xs text-zinc-500">and {hosts.length - 2} more, on their apps</div>}
    </div>
  )
}
