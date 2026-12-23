import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent, type FormEvent, type ReactNode } from 'react'
import { api, APIError, type FileContent, type FileEntry, type FileListing, type Service } from '../api'
import { bytes } from '../charts'
import { Button, Confirm, ContextMenu, ErrorNote, Field, Icon, Input, Loading, Menu, MenuItem, Modal, Pill, Time, toast } from '../ui'
import { Link, servicePath } from '../router'

// The files in a service's container: look around, change a text, upload,
// download. Every look runs a command in the container, so nothing here
// fetches by itself, only when asked. See docs/adr/0069-file-browser.md.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))
const code = (e: unknown) => (e instanceof APIError ? e.body.code : undefined)
const join = (dir: string, name: string) => (dir === '/' ? '/' : dir + '/') + name
const under = (path: string, dir: string) => path === dir || dir === '/' || path.startsWith(dir + '/')
const parent = (path: string) => path.slice(0, path.lastIndexOf('/')) || '/'
const base = (path: string) => path.slice(path.lastIndexOf('/') + 1)

// lastFolder is where each service was left, and drafts holds texts not
// saved yet, so that looking at another tab loses neither.
const lastFolder = new Map<string, string>()
type Draft = { text: string; version: string }
const drafts = new Map<string, Draft>()

type Transfer = { id: number; name: string; up: boolean; done: number; total: number; stop: AbortController }
let transferId = 0

export function FilesTab({ s }: { s: Service }) {
  const { project, environment: env, name } = s
  const volumes = useMemo(() => s.spec.volumes ?? [], [s.spec.volumes])
  const [list, setList] = useState<FileListing>()
  const [error, setError] = useState('')
  const [stopped, setStopped] = useState(false)
  const [busy, setBusy] = useState(false)
  const [open, setOpen] = useState<string | null>(null)
  const [menu, setMenu] = useState<{ at: { x: number; y: number }; entry: FileEntry } | null>(null)
  const [ask, setAsk] = useState<{ kind: 'file' | 'folder' } | { kind: 'rename' | 'delete'; entry: FileEntry } | null>(null)
  const [replace, setReplace] = useState<{ dir: string; files: File[] } | null>(null)
  const [transfers, setTransfers] = useState<Transfer[]>([])
  const [over, setOver] = useState(false)
  const pick = useRef<HTMLInputElement>(null)
  const latest = useRef(0)

  const load = useCallback(async (path: string) => {
    const mine = ++latest.current
    setBusy(true)
    setError('')
    try {
      const l = await api.files(project, env, name, path)
      if (mine !== latest.current) return
      setList(l)
      lastFolder.set(s.id, l.path)
    } catch (e) {
      if (mine !== latest.current) return
      // The folder it was left in may be gone since.
      if (lastFolder.delete(s.id) && code(e) === 'missing' && path) return void load('')
      setError(message(e))
      setStopped(e instanceof APIError && e.status === 409)
    } finally {
      if (mine === latest.current) setBusy(false)
    }
  }, [project, env, name, s.id])
  useEffect(() => void load(lastFolder.get(s.id) ?? ''), [load, s.id])

  const dir = list?.path ?? '/'
  const reload = () => void load(dir)
  const volume = volumes.filter((v) => under(dir, v.path)).sort((a, b) => b.path.length - a.path.length)[0]

  const transfer = async (t: { name: string; up: boolean; total: number }, run: (progress: (done: number, total?: number) => void, signal: AbortSignal) => Promise<void>) => {
    const id = ++transferId, stop = new AbortController()
    setTransfers((x) => [...x, { ...t, id, done: 0, stop }])
    try {
      await run((done, total) => setTransfers((x) => x.map((y) => (y.id === id ? { ...y, done, total: total || y.total } : y))), stop.signal)
    } catch (e) {
      if (stop.signal.aborted) return
      throw e
    } finally {
      setTransfers((x) => x.filter((y) => y.id !== id))
    }
  }

  const upload = async (to: string, files: File[], over = false) => {
    const taken: File[] = []
    let sent = 0
    for (const f of files) {
      try {
        await transfer({ name: f.name, up: true, total: f.size }, async (progress, signal) => {
          await api.uploadFile(project, env, name, join(to, f.name), f, over, progress, signal)
          sent++
        })
      } catch (e) {
        if (code(e) === 'exists') taken.push(f)
        else toast(`${f.name}: ${message(e)}`)
      }
    }
    if (sent > 0) {
      toast(sent === 1 && files.length === 1 ? `Uploaded ${files[0].name}` : `Uploaded ${sent} files`)
      if (lastFolder.get(s.id) === to) void load(to)
    }
    if (taken.length > 0) setReplace({ dir: to, files: taken })
  }

  const download = async (path: string, folder: boolean, size: number) => {
    const as = (base(path) || 'files') + (folder ? '.tar.gz' : '')
    try {
      await transfer({ name: as, up: false, total: folder ? 0 : size }, async (progress, signal) => {
        const blob = await api.downloadFile(project, env, name, path, progress, signal)
        const url = URL.createObjectURL(blob)
        const a = document.createElement('a')
        a.href = url
        a.download = as
        a.click()
        window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
      })
    } catch (e) {
      toast(`${as}: ${message(e)}`)
    }
  }

  const drop = (e: DragEvent) => {
    e.preventDefault()
    setOver(false)
    const items = [...e.dataTransfer.items].filter((i) => i.kind === 'file')
    const files = items.filter((i) => !i.webkitGetAsEntry()?.isDirectory).map((i) => i.getAsFile()).filter((f) => f !== null)
    if (files.length < items.length) toast('Folders cannot be uploaded, only files')
    if (files.length > 0) void upload(dir, files)
  }

  const go = (e: FileEntry) => {
    const path = join(dir, e.name)
    if (e.kind === 'folder') void load(path)
    else if (e.kind === 'file') setOpen(path)
  }

  let body: ReactNode
  if (open) {
    body = <Editor key={open} s={s} path={open} onDownload={(size) => void download(open, false, size)} onClose={() => { setOpen(null); reload() }} />
  } else if (!list) {
    body = error ? (
      <div className="space-y-4 p-4 sm:p-6">
        {stopped ? <p className="text-sm text-zinc-300">{name} is not running, so its files cannot be shown. Deploy it, then try again.</p> : <ErrorNote>{error}</ErrorNote>}
        <Button onClick={() => void load('')}><Icon name="refresh" /> Try again</Button>
      </div>
    ) : <Loading rows={6} />
  } else {
    body = (
      <div className="relative flex min-h-0 flex-1 flex-col"
        onDragOver={(e) => { if (e.dataTransfer.types.includes('Files')) { e.preventDefault(); setOver(true) } }}
        onDragLeave={(e) => !e.currentTarget.contains(e.relatedTarget as Node) && setOver(false)} onDrop={drop}>
        <div className="flex flex-wrap items-center gap-2 border-b border-line p-3">
          <Crumbs path={dir} onGo={(p) => void load(p)} />
          <span className="ml-auto flex items-center gap-2">
            <button type="button" onClick={reload} aria-label="Reload" title="Reload" className="grid size-8 place-items-center rounded-lg text-zinc-400 hover:bg-hover hover:text-zinc-100">
              <Icon name="refresh" className={busy ? 'animate-spin' : ''} />
            </button>
            <Menu align="right" className="!min-w-40" button={(on) => <Button aria-expanded={on}><Icon name="plus" /> New</Button>}>
              {(close) => (
                <>
                  <MenuItem onClick={() => { close(); setAsk({ kind: 'file' }) }}><Icon name="file" className="text-zinc-500" /> File…</MenuItem>
                  <MenuItem onClick={() => { close(); setAsk({ kind: 'folder' }) }}><Icon name="folder" className="text-zinc-500" /> Folder…</MenuItem>
                </>
              )}
            </Menu>
            <Button variant="accent" onClick={() => pick.current?.click()}><Icon name="upload" /> Upload</Button>
            <input ref={pick} type="file" multiple hidden aria-label="Files to upload" onChange={(e) => {
              const files = [...(e.target.files ?? [])]
              e.target.value = ''
              if (files.length > 0) void upload(dir, files)
            }} />
          </span>
        </div>
        <Kept s={s} volume={volume} volumes={volumes} onGo={(p) => void load(p)} />
        {error && <div className="p-3"><ErrorNote>{error}</ErrorNote></div>}
        <div className={`min-h-0 flex-1 overflow-y-auto transition-opacity ${busy ? 'opacity-60' : ''}`}>
          <table className="w-full table-fixed border-separate border-spacing-0 text-left text-sm">
            <thead className="text-xs text-zinc-500">
              <tr>
                {[['Name', ''], ['Size', 'w-20 text-right'], ['Changed', 'w-36 max-sm:hidden'], ['', 'w-12']].map(([h, c]) => (
                  <th key={h} scope="col" className={`sticky top-0 z-10 h-8 border-b border-line bg-panel px-3 font-medium ${c}`}>{h || <span className="sr-only">Actions</span>}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {list.path !== '/' && (
                <tr onClick={() => void load(parent(dir))} className="cursor-pointer hover:bg-hover">
                  <td className="border-b border-line px-3 py-0">
                    <button type="button" className="flex h-9 max-w-full items-center gap-2.5 text-xs text-zinc-500"><Icon name="undo" className="size-4 shrink-0" /> <span className="truncate">Up to {parent(dir)}</span></button>
                  </td>
                  {['', 'max-sm:hidden', ''].map((c, i) => <td key={i} className={`border-b border-line ${c}`} />)}
                </tr>
              )}
              {list.entries.map((e) => {
                const path = join(dir, e.name)
                const vol = volumes.find((v) => v.path === path)
                const at = (el: HTMLElement) => { const r = el.getBoundingClientRect(); setMenu({ at: { x: r.right - 208, y: r.bottom + 4 }, entry: e }) }
                return (
                  <tr key={e.name} onClick={() => go(e)} onContextMenu={(ev) => { ev.preventDefault(); setMenu({ at: { x: ev.clientX, y: ev.clientY }, entry: e }) }}
                    className={`${e.kind === 'other' ? '' : 'cursor-pointer'} hover:bg-hover`}>
                    <td className="border-b border-line px-3 py-0">
                      <span className="flex h-9 items-center gap-2.5">
                        <Icon name={vol ? 'disk' : e.kind === 'folder' ? 'folder' : 'file'} className={`size-4 shrink-0 ${e.kind === 'folder' ? 'text-accent-strong' : 'text-zinc-500'}`} />
                        {e.kind === 'other' ? <span className="truncate font-mono text-xs text-zinc-500">{e.name}</span>
                          : <button type="button" title={e.name} className="min-w-0 truncate font-mono text-xs text-zinc-200">{e.name}</button>}
                        {vol && <Pill>Volume</Pill>}
                        {e.link && <span className="shrink-0 text-xs text-zinc-500">link</span>}
                        {drafts.has(s.id + path) && <Pill tone="warn">Not saved</Pill>}
                      </span>
                    </td>
                    <td className="border-b border-line px-3 py-0 text-right text-xs tabular-nums text-zinc-400">{e.kind === 'file' ? bytes(e.size) : ''}</td>
                    <td className="truncate border-b border-line px-3 py-0 text-xs text-zinc-400 max-sm:hidden"><Time iso={e.modified} /></td>
                    <td className="border-b border-line p-0 pr-2 text-right">
                      <button type="button" aria-label={`Actions for ${e.name}`} aria-haspopup="menu" onClick={(ev) => { ev.stopPropagation(); at(ev.currentTarget) }}
                        className="inline-grid size-8 place-items-center rounded-lg align-middle text-zinc-500 hover:bg-raised hover:text-zinc-100"><Icon name="dots" /></button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
          {list.entries.length === 0 && <p className="px-4 py-10 text-center text-sm text-zinc-500">Nothing here yet. Drop files here to upload them.</p>}
          {list.total && <p className="px-3 py-3 text-xs text-zinc-500">The first {list.entries.length.toLocaleString()} of {list.total.toLocaleString()}. For the rest, use <Link to={servicePath(project, env, name, 'shell')} className="text-zinc-300 underline">a shell</Link>.</p>}
        </div>
        {over && (
          <div className="pointer-events-none absolute inset-2 z-20 grid place-items-center rounded-xl border-2 border-dashed border-accent bg-panel/90 text-sm">
            <span>Drop to upload to <span className="font-mono text-accent-strong">{dir}</span></span>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-96 flex-col">
      {body}
      {transfers.length > 0 && (
        <ul aria-label="Uploads and downloads" className="border-t border-line bg-raised px-3 py-2 text-xs">
          {transfers.map((t) => (
            <li key={t.id} className="flex h-7 items-center gap-2.5">
              <Icon name={t.up ? 'upload' : 'download'} className="size-3.5 shrink-0 text-zinc-500" />
              <span className="min-w-0 flex-1 truncate font-mono">{t.name}</span>
              <span className="shrink-0 tabular-nums text-zinc-400">
                {t.total > 0 && t.done >= t.total ? (t.up ? 'Saving…' : 'Done') : t.total > 0 ? `${bytes(t.done)} of ${bytes(t.total)}` : t.done > 0 ? bytes(t.done) : 'Starting…'}
              </span>
              <button type="button" aria-label={`Stop ${t.name}`} onClick={() => t.stop.abort()} className="rounded p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>
            </li>
          ))}
        </ul>
      )}

      {menu && (
        <ContextMenu at={menu.at} label={`Actions for ${menu.entry.name}`} onClose={() => setMenu(null)}>
          {(() => {
            const e = menu.entry, path = join(dir, e.name), item = (icon: Parameters<typeof Icon>[0]['name'], label: string, run: () => void) => (
              <MenuItem onClick={() => { setMenu(null); run() }}><Icon name={icon} className="text-zinc-500" /> {label}</MenuItem>
            )
            const fixed = volumes.some((v) => under(v.path, path))
            return (
              <>
                {e.kind !== 'other' && item(e.kind === 'folder' ? 'folder' : 'file', 'Open', () => go(e))}
                {e.kind !== 'other' && item('download', e.kind === 'folder' ? 'Download as .tar.gz' : 'Download', () => void download(path, e.kind === 'folder', e.size))}
                {item('copy', 'Copy path', () => void navigator.clipboard?.writeText(path).then(() => toast('Copied'), () => {}))}
                {!fixed && item('edit', 'Rename or move…', () => setAsk({ kind: 'rename', entry: e }))}
                {!fixed && item('trash', 'Delete…', () => setAsk({ kind: 'delete', entry: e }))}
                <p className="mt-1 max-w-60 border-t border-line px-2.5 pb-1 pt-2 text-xs text-zinc-500 [overflow-wrap:anywhere]">Owned by {e.owner} <span className="whitespace-nowrap font-mono">{e.mode}</span></p>
              </>
            )
          })()}
        </ContextMenu>
      )}
      {ask?.kind === 'delete' && (
        <Confirm title={`Delete ${ask.entry.name}?`} danger confirm="Delete" onClose={() => setAsk(null)}
          body={<>
            {ask.entry.link ? 'Only the link is deleted, not what it leads to.' : ask.entry.kind === 'folder' ? 'This deletes the folder and everything in it. It cannot be undone.' : 'This cannot be undone.'}
            {!volume && ' If it is part of the image, the next deploy brings it back.'}
          </>}
          onConfirm={async () => {
            const path = join(dir, ask.entry.name)
            await api.changeFiles(project, env, name, { action: 'delete', path })
            for (const k of drafts.keys()) if (k.startsWith(s.id) && under(k.slice(s.id.length), path)) drafts.delete(k)
            toast(`Deleted ${ask.entry.name}`)
            reload()
          }} />
      )}
      {ask && ask.kind !== 'delete' && (
        <NameDialog title={ask.kind === 'rename' ? `Rename or move ${ask.entry.name}` : `New ${ask.kind}`} start={ask.kind === 'rename' ? ask.entry.name : ''}
          confirm={ask.kind === 'rename' ? 'Rename' : `Create ${ask.kind}`} hint={ask.kind === 'rename' ? <>To move it, write a whole path, like <span className="font-mono">{join(join(dir, 'old'), ask.entry.name)}</span></> : <>In <span className="font-mono">{dir}</span></>}
          path={ask.kind === 'rename'} onClose={() => setAsk(null)}
          onDone={async (to) => {
            const path = to.startsWith('/') ? to : join(dir, to)
            if (ask.kind === 'rename') {
              const from = join(dir, ask.entry.name)
              await api.changeFiles(project, env, name, { action: 'move', path: from, to: path })
              for (const [k, d] of [...drafts]) {
                if (!k.startsWith(s.id) || !under(k.slice(s.id.length), from)) continue
                drafts.delete(k)
                drafts.set(s.id + path + k.slice(s.id.length + from.length), d)
              }
            } else if (ask.kind === 'folder') await api.changeFiles(project, env, name, { action: 'folder', path })
            else {
              await api.saveFile(project, env, name, { path, text: '', version: 'new' })
              setOpen(path)
              return
            }
            reload()
          }} />
      )}
      {replace && (
        <Confirm title={replace.files.length === 1 ? `Replace ${replace.files[0].name}?` : `Replace ${replace.files.length} files?`} danger confirm="Replace" onClose={() => setReplace(null)}
          body={replace.files.length === 1 ? <>There already is a file with that name in <span className="font-mono">{replace.dir}</span>.</>
            : <>These already exist in <span className="font-mono">{replace.dir}</span>: {replace.files.slice(0, 8).map((f) => f.name).join(', ')}{replace.files.length > 8 && ' and more'}.</>}
          onConfirm={async () => void upload(replace.dir, replace.files, true)} />
      )}
    </div>
  )
}

// Crumbs is the path, each part a way back up.
function Crumbs({ path, onGo }: { path: string; onGo: (path: string) => void }) {
  const parts = path.split('/').filter(Boolean)
  const cls = 'rounded-md px-1.5 py-1 hover:bg-hover hover:text-zinc-100'
  return (
    <nav aria-label="Folder" className="flex min-w-0 flex-wrap items-center font-mono text-xs text-zinc-400">
      <button type="button" aria-label="The top folder" onClick={() => onGo('/')} className={cls}>/</button>
      {parts.map((p, i) => (
        <span key={i} className="flex min-w-0 items-center">
          {i > 0 && <span className="text-zinc-600">/</span>}
          <button type="button" aria-current={i === parts.length - 1 ? 'location' : undefined} onClick={() => onGo('/' + parts.slice(0, i + 1).join('/'))}
            className={`${cls} max-w-48 truncate ${i === parts.length - 1 ? 'text-zinc-100' : ''}`}>{p}</button>
        </span>
      ))}
    </nav>
  )
}

// lost is the look of a line about changes that do not stay.
const lost = 'border-b border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200'

type Volume = NonNullable<Service['spec']['volumes']>[number]

// Kept says whether files here outlive the next deploy.
function Kept({ s, volume, volumes, onGo }: { s: Service; volume?: Volume; volumes: Volume[]; onGo: (path: string) => void }) {
  const rest = volumes.filter((v) => v !== volume)
  const jump = 'font-mono underline underline-offset-2'
  const paths = (list: Volume[]) => list.slice(0, 4).map((v, i) => (
    <span key={v.path}>{i > 0 && ', '}<button type="button" onClick={() => onGo(v.path)} className={jump}>{v.path}</button></span>
  ))
  return (
    <div className={`flex flex-wrap items-center gap-x-3 gap-y-1 ${volume ? 'border-b border-line px-3 py-2 text-xs text-zinc-400' : lost}`}>
      {volume ? (
        <span className="flex items-center gap-2"><Icon name="disk" className="size-3.5 shrink-0 text-accent-strong" />
          <span>In the volume <button type="button" onClick={() => onGo(volume.path)} className={jump}>{volume.path}</button>{volume.read_only ? ', which the app may only read.' : ': these files stay when you deploy.'}</span></span>
      ) : (
        <span>Files changed or added here are lost at the next deploy. {volumes.length > 0 ? <>To keep them, use the volume{volumes.length > 1 && 's'} {paths(volumes)}.</>
          : <>To keep files, <Link to={servicePath(s.project, s.environment, s.name, 'settings')} className="underline">add a volume</Link>.</>}</span>
      )}
      {volume && rest.length > 0 && <span>Other volumes: {paths(rest)}</span>}
      {s.replicas > 1 && <span>This is the first of {s.replicas} copies; the others have their own files.</span>}
    </div>
  )
}

function NameDialog({ title, start, hint, confirm, path, onDone, onClose }: {
  title: string
  start: string
  hint: ReactNode
  confirm: string
  // path lets it be a whole path too.
  path: boolean
  onDone: (name: string) => Promise<void>
  onClose: () => void
}) {
  const [name, setName] = useState(start)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const bad = name === '.' || name === '..' ? 'That name means a folder.' : name.includes('/') && !(path && name.startsWith('/')) ? 'A name cannot have a / in it.' : ''
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!name || bad || name === start) return
    setBusy(true)
    setError('')
    try {
      await onDone(name)
      onClose()
    } catch (e) {
      setError(message(e))
      setBusy(false)
    }
  }
  return (
    <Modal title={title} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label={path ? 'New name or whole path' : 'Name'} hint={hint}>
          <Input mono value={name} onChange={(e) => setName(e.target.value)} autoComplete="off" spellCheck={false} />
        </Field>
        {(error || bad) && <ErrorNote>{error || bad}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy} disabled={!name || !!bad || name === start}>{confirm}</Button>
        </div>
      </form>
    </Modal>
  )
}

const pictures: Record<string, string> = { png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp', avif: 'image/avif', ico: 'image/x-icon' }

// Editor shows one file, and changes it when it is text.
function Editor({ s, path, onClose, onDownload }: { s: Service; path: string; onClose: () => void; onDownload: (size: number) => void }) {
  const { project, environment: env, name } = s
  const key = s.id + path
  const [file, setFile] = useState<FileContent>()
  const [text, setText] = useState('')
  // version is the one the text was made from.
  const [version, setVersion] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [restored, setRestored] = useState(false)
  const [picture, setPicture] = useState('')

  // A text field knows only one kind of line ending, so the file's own is
  // put back when it is saved.
  const lines = file?.text ?? ''
  const crlf = /\r\n/.test(lines) && !/(^|[^\r])\n|\r(?!\n)/.test(lines)
  const mixed = !crlf && lines.includes('\r')
  const plain = (t: string) => t.replace(/\r\n?/g, '\n')
  const dirty = !!file && text !== plain(lines)

  const load = useCallback(async (fresh = false) => {
    setError('')
    try {
      const f = await api.fileContent(project, env, name, path)
      if (fresh) drafts.delete(key)
      const d = drafts.get(key)
      setFile(f)
      setText(d?.text ?? plain(f.text))
      setVersion(d?.version ?? f.version)
      setRestored(!!d)
    } catch (e) {
      setError(message(e))
    }
  }, [project, env, name, path, key])
  useEffect(() => void load(), [load])

  const type = pictures[path.split('.').pop()!.toLowerCase()]
  const seen = file?.binary && type && file.size <= 10 << 20
  useEffect(() => {
    if (!seen) return
    const stop = new AbortController()
    let url = ''
    api.downloadFile(project, env, name, path, () => {}, stop.signal).then((b) => setPicture((url = URL.createObjectURL(new Blob([b], { type })))), () => {})
    return () => {
      stop.abort()
      if (url) URL.revokeObjectURL(url)
    }
  }, [seen, type, project, env, name, path])

  const write = (t: string) => {
    setText(t)
    setRestored(false)
    if (t === plain(lines)) drafts.delete(key)
    else drafts.set(key, { text: t, version })
  }
  const save = async (over = false) => {
    if (busy || (!dirty && !over)) return
    setBusy(true)
    setError('')
    try {
      const whole = crlf ? text.replace(/\n/g, '\r\n') : text
      const v = await api.saveFile(project, env, name, { path, text: whole, version: over ? 'any' : version })
      drafts.delete(key)
      setFile({ ...file!, text: whole, version: v, size: new Blob([whole]).size })
      setVersion(v)
      setRestored(false)
      setConflict(false)
      toast(kept ? 'Saved' : 'Saved, until the next deploy')
    } catch (e) {
      if (code(e) === 'changed') setConflict(true)
      else {
        setConflict(false)
        setError(message(e))
      }
    } finally {
      setBusy(false)
    }
  }
  const kept = (s.spec.volumes ?? []).some((v) => under(path, v.path))
  const managed = s.spec.files?.find((f) => f.path === path)
  const can = !!file && !file.binary && !file.too_large
  const warn = managed ? <>Slipway writes this file at every deploy, so changes made here are lost then. <Link to={servicePath(project, env, name, 'settings')} className="underline">Change it in Settings</Link> instead.</>
    : !kept && 'Not in a volume: changes made here are lost at the next deploy.'
  const notes = [
    can && !file.writable && 'The app’s user may only read this file, so it cannot be changed here.',
    mixed && 'This file has more than one kind of line ending. Saving makes them all the same.',
    restored && 'Your changes from before are back. They are not saved yet.',
  ].filter(Boolean)

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-line p-3">
        <Button variant="ghost" onClick={onClose} aria-label="Back to the folder"><Icon name="chevron" className="rotate-90" /> <span className="max-sm:hidden">Files</span></Button>
        <span title={path} className="min-w-0 flex-1 truncate font-mono text-xs text-zinc-200"><span className="max-sm:hidden">{path}</span><span className="sm:hidden">{base(path)}</span></span>
        {dirty && <Pill tone="warn">Not saved</Pill>}
        {file && !dirty && <span className="text-xs tabular-nums text-zinc-500 max-sm:hidden">{bytes(file.size)}</span>}
        <Button onClick={() => onDownload(file?.size ?? 0)} disabled={!file} aria-label="Download"><Icon name="download" /> <span className="max-sm:hidden">Download</span></Button>
        {dirty && <Button variant="ghost" onClick={() => { drafts.delete(key); setText(plain(lines)); setVersion(file!.version); setRestored(false) }}>Discard</Button>}
        {can && file.writable && <Button variant="accent" busy={busy} disabled={!dirty} onClick={() => void save()}>Save</Button>}
      </div>
      {can && file.writable && warn && <p className={lost}>{warn}</p>}
      {can && notes.length > 0 && (
        <div className="space-y-1 border-b border-line px-3 py-2 text-xs text-zinc-400">{notes.map((n, i) => <p key={i}>{n}</p>)}</div>
      )}
      {error && <div className="space-y-3 p-3"><ErrorNote>{error}</ErrorNote>{!file && <Button onClick={() => void load()}><Icon name="refresh" /> Try again</Button>}</div>}
      {!file ? !error && <Loading rows={6} /> : can ? (
        <textarea value={text} onChange={(e) => write(e.target.value)} readOnly={!file.writable} spellCheck={false} wrap="off" aria-label={`Text of ${base(path)}`}
          autoCapitalize="off" autoCorrect="off"
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
              e.preventDefault()
              void save()
            }
          }}
          className="min-h-0 w-full flex-1 resize-none bg-transparent p-4 font-mono text-xs leading-5 text-zinc-200 outline-none [tab-size:4] max-sm:text-base" />
      ) : (
        <div className="grid min-h-0 flex-1 place-items-center overflow-auto p-6 text-center text-sm text-zinc-400">
          {picture ? <img src={picture} alt={base(path)} className="max-h-full max-w-full rounded-lg border border-line" />
            : <p>{file.too_large ? 'This file is larger than 1 MiB, so it cannot be changed here. Download it to look at it.' : seen ? 'Loading the picture…' : 'This file is not text. Download it to look at it.'}</p>}
        </div>
      )}
      {conflict && (
        <Modal wide title="The file has changed" onClose={() => setConflict(false)}>
          <div className="space-y-4">
            <p className="text-sm leading-relaxed text-zinc-400">Someone, or the app itself, changed <span className="font-mono">{base(path)}</span> after you opened it, so your changes are not saved. Discard them to see the file as it is now, or overwrite it.</p>
            <div className="flex flex-wrap justify-end gap-2 pt-2">
              <Button variant="ghost" onClick={() => setConflict(false)}>Keep editing</Button>
              <Button onClick={() => { setConflict(false); void load(true) }}>Discard my changes</Button>
              <Button variant="danger" busy={busy} onClick={() => void save(true)}>Overwrite with mine</Button>
            </div>
          </div>
        </Modal>
      )}
    </div>
  )
}
