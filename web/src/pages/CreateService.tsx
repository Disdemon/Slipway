import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, PRODUCTION, type Engine, type FreeDomain, type ImageLook, type LookedVariable, type Node, type PutService, type RepositoryLook, type Service } from '../api'
import { isStorage, plural } from '../cluster'
import { pastedEnv, type EnvLine } from '../dotenv'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { Link } from '../router'
import { addLines, harmless, looksSecret } from '../variables'
import { Button, ErrorNote, Field, Host, Icon, Input, Modal } from '../ui'
import { cleanHost, domainHint } from './AddDomain'
import { ValueInput } from './Connect'
import { engineOf, ImageVersions, useUnfinished, type Creating, type Unfinished } from './Create'
import { engines, urlVar, whatOf } from '../engines'
import { RepoPicker } from './GitHub'
import { PullsAs } from './Registries'
import { cleanFolder, folderName } from './ServiceEditors'

// Making a service from a repository or an image. DokForge looks at it first
// and fills in the rest, so that the address of the repository is all there
// is to give. See docs/adr/0089-first-ten-minutes.md.

const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

// As dokd checks it.
const nameRe = /^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/

// notWebsite are the ports of databases, queues and mail: an image that
// answers there has nothing for a browser.
const notWebsite = [21, 22, 25, 53, 465, 587, 1025, 1433, 1521, 1883, 3306, 4222, 5432, 5672, 6379, 6432, 9042, 9092, 11211, 27017]

// parseRepository turns what people paste into the address of a repository:
// one of a folder on GitHub or GitLab gives the branch and folder too.
export function parseRepository(v: string): { url: string; branch?: string; context?: string } {
  let s = v.trim().replace(/^git@([^:/]+):/, 'https://$1/').replace(/^ssh:\/\/git@/, 'https://').replace(/^http:\/\/(github\.com|gitlab\.com|bitbucket\.org|codeberg\.org)\//, 'https://$1/')
  if (/^(www\.)?(github\.com|gitlab\.com|bitbucket\.org|codeberg\.org)\//.test(s)) s = `https://${s}`
  else if (/^[\w-]+\/[\w.-]+$/.test(s)) s = `https://github.com/${s}`
  const tree = /^(https:\/\/[^/]+\/.+?)\/(?:-\/)?(?:tree|src\/branch)\/([^/?#]+)(?:\/([^?#]*))?/.exec(s)
  if (tree) return { url: tree[1], branch: tree[2], context: tree[3]?.replace(/\/+$/, '') || undefined }
  return { url: s.replace(/[?#].*$/, '').replace(/\/+$/, '') }
}

const complete = (url: string) => /^https:\/\/[^\s/]+\.[^\s/]+\/\S+$/.test(url)

// guess names a service after the last part of its image or repository, or
// of the folder in it, without a tag, digest or .git.
function guess(kind: 'image' | 'git', src: string, folder = ''): string {
  const s = folder || (kind === 'image' ? src.replace(/:[^/]*$/, '') : src)
  const last = (s.trim().replace(/\/+$/, '').split('/').at(-1) ?? '').replace(/[:@].*$/, '').replace(/\.git$/, '')
  return last.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32).replace(/-+$/, '')
}

// free is a name that no service has yet.
function free(name: string, taken: string[]): string {
  if (!name || !taken.includes(name)) return name
  for (let i = 2; ; i++) {
    const next = `${name.slice(0, 29).replace(/-+$/, '')}-${i}`
    if (!taken.includes(next)) return next
  }
}

const random = () => Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) => b.toString(16).padStart(2, '0')).join('')

// useLook asks dokd as someone stops typing, and keeps the answer to its
// question only.
function useLook<T>(key: string, ask: () => Promise<T>): { look?: T; error: string; busy: boolean } {
  const [got, setGot] = useState<{ key: string; look?: T; error: string }>({ key: '', error: '' })
  useEffect(() => {
    if (!key) return
    let stale = false
    const t = window.setTimeout(() => {
      ask().then((look) => ({ key, look, error: '' }), (e: unknown) => ({ key, error: message(e) })).then((g) => !stale && setGot(g))
    }, 500)
    return () => {
      stale = true
      window.clearTimeout(t)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])
  const done = !!key && got.key === key
  return { look: done ? got.look : undefined, error: done ? got.error : '', busy: !!key && !done }
}

// Choice is what a variable gets: a text, the app's own address, or the
// address of a database, one that is there or one to make.
type Choice = { kind: 'text'; value: string } | { kind: 'own' } | { kind: 'database'; name: string } | { kind: 'make'; engine: Engine }

// Typed is what is typed here. It wins over what DokForge finds.
type Typed = Unfinished & {
  name: string | null
  branch: string
  context: string | null
  port: string
  address: 'free' | 'own' | 'none' | null
  domain: string
  keepFolder: string
  edits: Record<string, Choice>
  // added are variables that no file names.
  added: EnvLine[]
}

const nothing = { name: null, context: null, port: '', address: null, domain: '', keepFolder: '', edits: {}, added: [] }

// worthKeeping is more than the address of a repository, which is one paste.
const worthKeeping = (v: Typed) => !!(v.name || v.context || v.port || v.domain || v.keepFolder) || Object.keys(v.edits).length > 0 || v.added.some((a) => a.key || a.value)

export function CreateService({ kind, initial, project, env, nodes, services, onDatabase, onCompose, onBack, onClose, onCreated }: {
  kind: 'image' | 'git'
  initial: Creating
  project: string
  env: string
  nodes: Node[]
  services: Service[]
  onDatabase: (engine: Engine) => void
  onCompose: (source: string, branch: string, path: string) => void
  onBack?: () => void
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const form = useUnfinished<Typed>(project, env, () => ({ ...nothing, creating: initial, source: initial.source ?? '', branch: initial.branch ?? '' }), worthKeeping, onClose)
  const { value: { source, name: typedName, branch: typedBranch, context: typedContext, port: typedPort, address, domain, keepFolder, edits, added }, put } = form
  const [more, setMore] = useState(() => !!(typedName || typedContext || keepFolder))
  const [pasting, setPasting] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // Databases made for it, in case the app itself is refused after them.
  const made = useRef<Partial<Record<Engine, string>>>({})

  // The first app from git also picks the server that builds.
  const admin = useCan('admin')
  const noBuilder = kind === 'git' && !nodes.some((n) => n.builder)
  const able = nodes.filter((n) => n.connected)
  const [picked, setBuilder] = useState('')
  const builder = picked || able[0]?.id || ''

  const repo = useMemo(() => parseRepository(source), [source])
  const context = (typedContext ?? repo.context ?? '').trim().replace(/^\/+|\/+$/g, '')
  const wantedBranch = typedBranch.trim() || repo.branch || ''
  const image = source.trim()
  const git = useLook<RepositoryLook>(kind === 'git' && complete(repo.url) ? [repo.url, wantedBranch, context].join('\n') : '',
    () => api.lookAtRepository(repo.url, wantedBranch, context))
  const img = useLook<ImageLook>(kind === 'image' && /^[\w][\w./:@-]*\w$/.test(image) ? image : '', () => api.lookAtImage(image))
  const pushes = useResource(['push-sources'], () => Promise.all([api.github(), api.gitConnections().catch(() => [])])
    .then(([g, c]) => ({ github: g.connected && g.installations.length > 0, hosts: c.map((x) => new URL(x.base_url).host) })))
  const looking = git.busy || img.busy
  const branch = wantedBranch || git.look?.branch || ''
  const found = kind === 'git' ? git.look : img.look
  const port = typedPort ? Number(typedPort) : found?.port || 80

  const taken = services.map((s) => s.name)
  const name = typedName ?? free(guess(kind, kind === 'git' ? repo.url : source, context), taken)
  const named = nameRe.test(name) && !taken.includes(name)
  // DokForge hears of pushes only to repositories that are yours.
  const foreign = !!initial.foreign && (kind === 'git' ? source : source.split(':')[0]) === initial.source
  const heard = !foreign && !!pushes.data && (/^https:\/\/github\.com\//i.test(repo.url) ? pushes.data.github : pushes.data.hosts.some((h) => repo.url.startsWith(`https://${h}/`)))
  const engine = kind === 'image' ? engineOf(source) : undefined

  const private_ = kind === 'image' && !!engine || notWebsite.includes(port)
  const mode = address ?? (private_ ? 'none' : 'free')
  const freeAddress = useLook<FreeDomain>(mode === 'free' && named && source.trim() ? `${project}\n${env}\n${name}` : '', () => api.freeDomain(project, env, name))
  const host = mode === 'own' ? cleanHost(domain) : mode === 'free' ? freeAddress.look?.host ?? '' : ''

  // The port is asked for apart from the other variables.
  const variables = useMemo(() => (git.look?.variables ?? []).filter((v) => v.key !== 'PORT'), [git.look])
  const secretsMade = useMemo(() => Object.fromEntries(variables.filter((v) => v.generate).map((v) => [v.key, random()])), [variables])
  const choiceOf = (v: LookedVariable): Choice => {
    if (edits[v.key]) return edits[v.key]
    if (v.database && !v.from) {
      const e = v.database
      const has = services.find((s) => s.database?.engine === e) ?? (e === 'mysql' || e === 'mariadb' ? services.find((s) => s.database?.engine === 'mysql' || s.database?.engine === 'mariadb') : undefined)
      return has ? { kind: 'database', name: has.name } : { kind: 'make', engine: e }
    }
    if (v.own_address && mode !== 'none') return { kind: 'own' }
    return { kind: 'text', value: v.generate ? secretsMade[v.key] : v.value ?? '' }
  }
  const choices = variables.map((v) => ({ v, c: choiceOf(v) }))
  // The address, bucket and keys of file storage come from one place, so
  // choosing it for one of them chooses it for all.
  const edit = (v: LookedVariable, c: Choice) => put((o) => ({ edits: { ...o.edits,
    ...Object.fromEntries((v.from && c.kind !== 'text' ? variables.filter((x) => x.from) : [v]).map((x) => [x.key, c])) } }))
  // Of a pasted .env file, what the repository asks for goes where it is asked
  // for, and the rest below it. Its port is the one the app listens on.
  const takeEnv = (lines: EnvLine[]) => put((o) => {
    const known = lines.filter((l) => variables.some((v) => v.key === l.key))
    const own = lines.find((l) => l.key === 'PORT' && /^\d+$/.test(l.value))
    return {
      edits: { ...o.edits, ...Object.fromEntries(known.map((l): [string, Choice] => [l.key, { kind: 'text', value: l.value }])) },
      added: addLines(o.added, lines.filter((l) => !known.includes(l))),
      port: own ? own.value : o.port,
    }
  })
  // What the file already gives a good value needs no look.
  const plain = (v: LookedVariable) => !v.database && !v.own_address && !v.secret && !!v.value
  const [allVars, setAllVars] = useState(false)
  const lacks = (git.look?.databases ?? []).filter((e) => !variables.some((v) => v.database === e))
  // A long file shows what DokForge filled in and the first few it could not.
  const filled = choices.filter(({ v, c }) => !plain(v) && (c.kind !== 'text' || !!v.generate))
  const open = choices.filter(({ v, c }) => !plain(v) && c.kind === 'text' && !v.generate)
  const asked = [...filled, ...open.slice(0, choices.length > 12 ? 5 : 12)]
  const rest = choices.filter((x) => !asked.includes(x))
  const empty = choices.filter(({ c }) => c.kind === 'text' && !c.value.trim()).length

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (!nameRe.test(name)) {
      setMore(true)
      return setError('Give the service a name: lowercase letters, digits and dashes, at most 32.')
    }
    if (taken.includes(name)) {
      setMore(true)
      return setError(`${env} already has a service called ${name}. Give this one another name.`)
    }
    const wrong = added.find((a) => a.value && !/^[A-Za-z_][A-Za-z0-9_]*$/.test(a.key.trim()))
    if (wrong) return setError(wrong.key ? `${wrong.key} is not a name for a variable: use letters, digits and _.` : 'One of the variables has no name.')
    if (!Number.isInteger(port) || port < 1 || port > 65535) return setError(`${typedPort} is not a port.`)
    if (mode === 'own' && !host) return setError('Give your domain, or use the free address.')
    const keep = cleanFolder(keepFolder)
    if (keepFolder.trim() && !keep) return setError(`${keepFolder.trim()} is not a folder to keep. Give its full path, such as /data.`)
    setBusy(true)
    try {
      if (noBuilder) await api.setBuilder(builder, {})
      // The app says where its database is, so that comes first.
      for (const { c } of choices) {
        if (c.kind !== 'make' || made.current[c.engine]) continue
        const db = free(engines.find((x) => x.id === c.engine)!.name, [...taken, name])
        await api.putService(project, env, db, { new: true, name: db, database: { engine: c.engine, backup: env === PRODUCTION ? 'daily' : undefined } })
        made.current[c.engine] = db
      }
      const vars: Record<string, string> = {}
      const secrets: Record<string, string> = {}
      const build: PutService['build_vars'] = {}
      for (const { v, c } of choices) {
        const db = c.kind === 'database' ? c.name : c.kind === 'make' ? made.current[c.engine]! : ''
        const value = db ? `\${{${db}.${v.from ?? urlVar(c.kind === 'make' ? c.engine : services.find((s) => s.name === db)?.database?.engine)}}}`
          : c.kind === 'own' ? (host ? `\${{${name}.DOKFORGE_PUBLIC_URL}}` : '') : c.kind === 'text' ? c.value : ''
        if (!value.trim()) continue
        if (v.secret && !harmless(value)) secrets[v.key] = value
        else vars[v.key] = value
        if (v.build) build[v.key] = 'build'
      }
      for (const a of added) {
        const key = a.key.trim()
        if (!key || !a.value.trim()) continue
        delete vars[key]
        delete secrets[key]
        if (looksSecret(key) && !harmless(a.value)) secrets[key] = a.value
        else vars[key] = a.value
      }
      // Without a Dockerfile the app is told 80 unless it is told otherwise.
      // With one, it reads PORT if its files name it and the image does not.
      if (git.look && !('PORT' in vars) && (git.look.dockerfile ? git.look.port_from !== git.look.dockerfile && git.look.variables.some((v) => v.key === 'PORT') : port !== 80)) vars.PORT = String(port)
      const some = <T extends object>(o: T) => Object.keys(o).length ? o : undefined
      await api.putService(project, env, name, {
        new: true,
        name,
        image: kind === 'image' ? image : '',
        git: kind === 'git' ? { repository: repo.url, branch: branch || 'main', context: context || undefined } : undefined,
        domains: host ? [{ host, port }] : undefined,
        health: (typedPort || found?.port) && !host ? { port } : undefined,
        volumes: keep ? [{ name: folderName(name, keep, []), path: keep }] : undefined,
        env: some(vars),
        secrets: some(secrets),
        build_vars: some(build),
      })
      form.done()
      onClose()
      onCreated(name)
    } catch (err) {
      setError(message(err))
      setBusy(false)
    }
  }

  const pasted = pastedEnv(pasting ?? '')
  const ready = !!source.trim() && !looking && !git.error && !(noBuilder && (!admin || !builder))
  const unknownPort = !!found && !found.port && (kind === 'image' ? !img.look?.unavailable : !!git.look?.dockerfile)
  const portField = <Input mono aria-label="App port" value={typedPort} onChange={(e) => put({ port: e.target.value.replace(/\D/g, '') })} placeholder={String(found?.port || 80)} inputMode="numeric" />

  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name={kind === 'git' ? 'git' : 'box'} className="size-5 text-zinc-400" />{kind === 'git' ? 'Deploy a git repository' : 'Deploy a Docker image'}</span>} onBack={onBack} onClose={form.close}>
      <form onSubmit={submit} className="space-y-4">
        {kind === 'git' ? (
          <>
            {!initial.source && <RepoPicker selected={source} onPick={(r) => { put({ source: r.url, branch: r.default_branch || '' }) }} />}
            <Field label="Repository">
              <Input mono value={source} onChange={(e) => put({ source: e.target.value })} placeholder="https://github.com/you/app" aria-invalid={git.error ? true : undefined} />
            </Field>
            {foreign && <p className="-mt-2 text-xs text-zinc-500">This is someone else’s repository, so you run their code. It does not update by itself: press Deploy to get a newer version.</p>}
          </>
        ) : (
          <>
            <Field label="Image">
              <Input mono value={source} onChange={(e) => put({ source: e.target.value })} placeholder="ghcr.io/you/app:1.0 or nginx:1.29" autoFocus />
            </Field>
            <ImageVersions image={source} onPick={(source) => put({ source })} />
            <PullsAs image={source} />
            {engine ? (
              <p role="note" className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line-strong bg-raised px-3.5 py-2.5 text-sm text-zinc-300">
                <span className="min-w-0 flex-1">DokForge can run {engine.label} for you, with a password, storage and backups. The plain image has none of those, and loses its data at each deploy.</span>
                <Button size="sm" variant="accent" onClick={() => { form.done(); onDatabase(engine.id) }}>Set up {engine.label}</Button>
              </p>
            ) : foreign && <p className="text-xs text-amber-300/90">Anyone can upload an image under any name. Check that {source.split('/')[0]} is who you expect.</p>}
          </>
        )}

        {git.error && (
          <div className="-mt-1 space-y-1 text-xs text-rose-300" role="alert">
            <p className="break-words">{git.error}</p>
            <p className="text-zinc-400">If it is private, <Link to="/settings#git" className="text-accent-strong underline underline-offset-2">connect your git account</Link> so that DokForge can read it.</p>
          </div>
        )}

        {(looking || found) && !engine && (
          <section aria-label="What DokForge found" aria-busy={looking} className="divide-y divide-line rounded-xl border border-line bg-canvas/50 text-sm">
            {!found ? (
              <p role="status" className="flex items-center gap-2.5 px-3.5 py-3 text-zinc-400"><span className="size-2 animate-pulse rounded-full bg-accent" />Looking at {kind === 'git' ? 'the repository' : 'the image'}…</p>
            ) : (
              <>
                {git.look && (
                  <Fact label="Build">
                    {git.look.dockerfile ? <>With its <Mono>{git.look.dockerfile}</Mono></> : 'DokForge works out the language itself'}
                    <span className="text-zinc-500">, {heard ? 'on every push to' : 'from'} <Mono>{branch}</Mono></span>
                  </Fact>
                )}
                <Fact label="Port">
                  {unknownPort || typedPort ? (
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="w-20">{portField}</span>
                      {!typedPort && <span className="text-xs text-zinc-400">{kind === 'git' ? 'Its Dockerfile' : 'The image'} names no port. Which one does the app listen on?</span>}
                    </span>
                  ) : (
                    <>
                      {port}
                      <span className="text-zinc-500">{!found.port ? img.look?.unavailable ? `: ${img.look.unavailable}` : <>, passed to the app as <Mono>PORT</Mono></> : kind === 'git' && git.look?.port_from ? <>, from <Mono>{git.look.port_from}</Mono></> : ', as the image says'}</span>
                    </>
                  )}
                </Fact>
                <Fact label="Address">
                  {mode === 'none' ? (
                    <>Private: only your other services reach it <TextButton onClick={() => put({ address: 'free' })}>Give it an address</TextButton></>
                  ) : mode === 'own' ? (
                    <span className="block space-y-1.5">
                      <Input mono autoFocus aria-label="Your domain" value={domain} onChange={(e) => put({ domain: e.target.value })} placeholder="app.example.com" />
                      <span className="block text-xs text-zinc-500">{domainHint(domain)} <TextButton onClick={() => put({ address: 'free' })}>Use the free address</TextButton></span>
                    </span>
                  ) : (
                    <>
                      {freeAddress.look?.host ? <span className="font-mono text-xs text-zinc-100"><Host name={freeAddress.look.host} /></span>
                        : <span className="text-zinc-400">{freeAddress.error || freeAddress.look?.message || (named ? 'Finding one…' : 'It needs a name first.')}</span>}
                      <span className="mt-0.5 flex flex-wrap gap-x-3"><TextButton onClick={() => put({ address: 'own' })}>Use my own domain</TextButton><TextButton onClick={() => put({ address: 'none' })}>Keep it private</TextButton></span>
                    </>
                  )}
                </Fact>
              </>
            )}
          </section>
        )}

        {git.look?.compose && (
          <p role="note" className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line-strong bg-raised px-3.5 py-2.5 text-sm text-zinc-300">
            <span className="min-w-0 flex-1">{lacks.length ? <>Its <Mono>{git.look.compose}</Mono> also runs {lacks.map((e) => labelOf(e)).join(' and ')}, which the app may need.</> : <>You can also deploy everything in its <Mono>{git.look.compose}</Mono>.</>}</span>
            <Button size="sm" onClick={() => { form.done(); onCompose(repo.url, branch, git.look!.compose!) }}>Use that file</Button>
          </p>
        )}

        {found && !engine && (
          <section aria-label="Variables" className="space-y-2">
            <div className="flex flex-wrap items-baseline justify-between gap-x-3">
              <h3 className="text-xs font-medium text-zinc-300">Variables {choices.length > 0 && <span className="font-normal text-zinc-500">from <Mono>{git.look?.variables_from}</Mono></span>}</h3>
              {empty > 0 && <span className="text-xs text-zinc-500">{empty} without a value {empty === 1 ? 'is' : 'are'} left out{rest.length > 0 && !allVars && <>. <TextButton onClick={() => setAllVars(true)}>Show all</TextButton></>}</span>}
            </div>
            <ul className="space-y-2">
              {asked.map(({ v, c }, i) => <VariableRow key={v.key} v={v} c={c} services={services} again={c.kind === 'make' && asked.slice(0, i).some((x) => x.c.kind === 'make' && x.c.engine === c.engine)} onChange={(n) => edit(v, n)} />)}
              {allVars && rest.map(({ v, c }) => <VariableRow key={v.key} v={v} c={c} services={services} onChange={(n) => edit(v, n)} />)}
              {added.map((a, i) => {
                const set = (n: Partial<typeof a>) => put((o) => ({ added: o.added.map((x, j) => (j === i ? { ...x, ...n } : x)) }))
                return (
                  <li key={i} className="grid gap-x-3 gap-y-1 sm:grid-cols-[13rem_1fr]">
                    <Input mono autoFocus={!a.key} aria-label="Name of the variable" value={a.key} onChange={(e) => set({ key: e.target.value.trim() })} placeholder="NAME"
                      onPaste={(e) => {
                        const lines = pastedEnv(e.clipboardData.getData('text'))
                        if (!lines.length) return
                        e.preventDefault()
                        takeEnv(lines)
                      }} />
                    <ValueInput value={a.value} onChange={(value) => set({ value })} others={services} aria-label={`Value of ${a.key || 'the variable'}`}
                      type={looksSecret(a.key) && !harmless(a.value) ? 'password' : 'text'} placeholder="value" className={valueBox} />
                  </li>
                )
              })}
            </ul>
            {pasting !== null && (
              <div className="scroll-mb-20 space-y-2" onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest' })}>
                <textarea autoFocus aria-label="Your .env file" value={pasting} onChange={(e) => setPasting(e.target.value)} spellCheck={false} rows={5} placeholder={'NAME=value\nANOTHER=value'}
                  className="block w-full resize-y rounded-lg border border-line-strong/70 bg-canvas px-2.5 py-2 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 hover:border-line-strong focus:border-accent focus:outline-none" />
                <span className="flex items-center justify-end gap-2">
                  <span className="mr-auto text-xs text-zinc-500">{pasting.trim() && !pasted.length ? 'Each line is a name, = and a value.' : 'Passwords and keys become secrets.'}</span>
                  <Button size="sm" variant="ghost" onClick={() => setPasting(null)}>Cancel</Button>
                  <Button size="sm" disabled={!pasted.length} onClick={() => { takeEnv(pasted); setPasting(null); setAllVars(true) }}>Add {pasted.length ? plural(pasted.length, 'variable') : 'them'}</Button>
                </span>
              </div>
            )}
            <div className="flex flex-wrap gap-x-4 gap-y-1">
            {rest.length > 0 && !allVars && <TextButton onClick={() => setAllVars(true)}>Show {asked.length ? `${rest.length} more` : plural(rest.length, 'variable')}{rest.every(({ v }) => plain(v)) && ', filled in already'}</TextButton>}
              <TextButton onClick={() => put((o) => ({ added: [...o.added, { key: '', value: '' }] }))}>Add a variable</TextButton>
              {pasting === null && <TextButton onClick={() => setPasting('')}>Paste a .env file</TextButton>}
            </div>
          </section>
        )}

        {more ? (
          <section aria-label="More settings" className="space-y-4 border-t border-line pt-4">
            <Field label="Service name" hint={<>Your other services reach it at <span className="font-mono text-zinc-400">{name || 'name'}{env === PRODUCTION ? '' : '.' + env}.{project}.internal</span></>}>
              <Input mono autoFocus value={name} onChange={(e) => put({ name: e.target.value.toLowerCase() })} placeholder="web" />
            </Field>
            <div className={`grid gap-3 ${kind === 'git' ? 'sm:grid-cols-[1fr_1fr_6rem]' : 'sm:grid-cols-[6rem_1fr]'}`}>
              {kind === 'git' && <Field label="Branch"><Input mono value={typedBranch || repo.branch || ''} onChange={(e) => put({ branch: e.target.value })} placeholder={git.look?.branch ?? 'main'} /></Field>}
              {kind === 'git' && <Field label="Folder in the repository"><Input mono value={typedContext ?? repo.context ?? ''} onChange={(e) => put({ context: e.target.value })} placeholder="the root" /></Field>}
              <Field label="App port">{portField}</Field>
            </div>
            <Field label="Folder to keep" hint="If the app saves files, such as uploads or a SQLite database, give their folder. Everything else is replaced at each deploy.">
              <Input mono value={keepFolder} onChange={(e) => put({ keepFolder: e.target.value })} placeholder="/data" />
            </Field>
          </section>
        ) : source.trim() && (
          <button type="button" onClick={() => setMore(true)} className="flex w-full flex-wrap items-center gap-x-1.5 text-left text-sm text-zinc-400 hover:text-zinc-100">
            <Icon name="chevron" className="size-3.5 -rotate-90" /> More settings <span className="min-w-0 truncate text-xs text-zinc-500 max-sm:basis-full max-sm:pl-5">name <Mono>{name}</Mono>{kind === 'git' && branch && <>, branch <Mono>{branch}</Mono></>}, files to keep</span>
          </button>
        )}

        {noBuilder && (nodes.length === 0 ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">There is no server to build and run it yet. <Link to="/servers" className="underline">Add a server</Link> first.</p>
        ) : !admin ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">No server builds apps yet. Ask an admin to choose one on the Servers page.</p>
        ) : able.length === 0 ? (
          <p role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3.5 py-2.5 text-sm text-amber-200">Building needs a connected server, and none is connected right now. <Link to="/servers" className="underline">See your servers</Link>.</p>
        ) : able.length === 1 ? (
          <p className="text-xs text-zinc-500">It is built on <span className="text-zinc-300">{able[0].hostname}</span>, using at most half of it. You can change that on the server’s own page.</p>
        ) : (
          <Field label="Server that builds" hint="It builds this and later apps from git, using at most half of itself. You can change that on the server’s own page.">
            <select value={builder} onChange={(e) => setBuilder(e.target.value)} className="h-9 w-full rounded-lg border border-line-strong bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none">
              {able.map((n) => <option key={n.id} value={n.id}>{n.hostname}</option>)}
            </select>
          </Field>
        ))}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="sticky bottom-0 z-10 -mx-6 -mb-6 flex items-center justify-end gap-2 border-t border-line bg-panel px-6 py-4">
          <Button variant="ghost" onClick={() => { form.done(); onClose() }}>Cancel</Button>
          <Button variant={engine ? 'secondary' : 'accent'} type="submit" busy={busy} disabled={!ready}><Icon name="rocket" /> {engine ? 'Deploy the plain image' : 'Deploy'}</Button>
        </div>
      </form>
    </Modal>
  )
}

const Mono = ({ children }: { children: ReactNode }) => <span className="font-mono text-xs text-zinc-300">{children}</span>

function TextButton({ onClick, children }: { onClick: () => void; children: ReactNode }) {
  return <button type="button" onClick={onClick} className="text-left text-xs text-accent-strong underline-offset-2 hover:underline">{children}</button>
}

// Fact is one line of what DokForge found.
function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex gap-3 px-3.5 py-2.5">
      <span className="w-14 shrink-0 pt-0.5 text-xs text-zinc-500">{label}</span>
      <div className="min-w-0 flex-1 text-zinc-200">{children}</div>
    </div>
  )
}

const labelOf = (e: Engine) => engines.find((x) => x.id === e)?.label ?? e

const valueBox = 'h-8 min-w-0 rounded-lg border border-line-strong/70 bg-canvas px-2.5 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 hover:border-line-strong focus:border-accent focus:outline-none focus:ring-2 focus:ring-accent/20'

const tileOf = (engine: Engine) => <ServiceTile size="sm" className="-my-1 scale-75" service={{ database: { engine }, spec: { name: '', image: '' } } as unknown as Service} />

function VariableRow({ v, c, services, again, onChange }: { v: LookedVariable; c: Choice; services: Service[]; again?: boolean; onChange: (c: Choice) => void }) {
  const dbs = v.database ? services.filter((s) => s.database && isStorage(s) === !!v.from) : []
  const db = c.kind === 'database' ? services.find((s) => s.name === c.name)?.database?.engine : c.kind === 'make' ? c.engine : undefined
  const made = v.generate && c.kind === 'text' && /^[0-9a-f]{64}$/.test(c.value)
  return (
    <li className="grid gap-x-3 gap-y-1 sm:grid-cols-[13rem_1fr]">
      <span className="flex min-w-0 items-center gap-1.5 font-mono text-xs text-zinc-300" title={v.key}><span className="truncate">{v.key}</span>{v.secret && <Icon name="lock" className="size-3 text-amber-300/80" />}</span>
      {c.kind === 'text' ? (
        <span className="flex min-w-0 items-center gap-2">
          <ValueInput value={c.value} onChange={(value) => onChange({ kind: 'text', value })} others={services} aria-label={`Value of ${v.key}`}
            type={v.secret && !harmless(c.value) ? 'password' : 'text'} placeholder={v.example ? `like ${v.example}` : 'empty'}
            className={valueBox} />
          {v.database && <TextButton onClick={() => onChange(dbs.length ? { kind: 'database', name: dbs[0].name } : { kind: 'make', engine: v.database! })}>{v.from ? 'Use file storage' : 'Use a database here'}</TextButton>}
          {v.own_address && <TextButton onClick={() => onChange({ kind: 'own' })}>Its own address</TextButton>}
        </span>
      ) : (
        <span className="flex h-8 min-w-0 items-center gap-2 rounded-lg border border-line bg-raised px-2.5 text-xs text-zinc-200">
          {db ? tileOf(db) : <Icon name="globe" className="size-3.5 text-zinc-400" />}
          <span className="min-w-0 flex-1 truncate">
            {c.kind === 'own' ? 'The app’s own address' : c.kind === 'make' ? again ? <>The same new {labelOf(c.engine)}</> : <>A new {whatOf(c.engine)}</> : <>Your <span className="font-medium">{c.name}</span> {v.from ? 'storage' : 'database'}</>}
          </span>
          <button type="button" aria-label={`Type a value for ${v.key} instead`} title="Type a value instead" onClick={() => onChange({ kind: 'text', value: '' })} className="rounded p-0.5 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="edit" className="size-3.5" /></button>
        </span>
      )}
      {(made || c.kind === 'text' && v.hint) && <span className="text-xs text-zinc-500 sm:col-start-2">{made ? 'Random, made for you' : v.hint}</span>}
    </li>
  )
}
