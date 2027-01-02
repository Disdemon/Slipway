import { Fragment, useEffect, useId, useMemo, useState, type KeyboardEvent, type ReactNode } from 'react'
import { api, type Engine, type Found, type FoundImage, type FoundRepository, type GitHubRepository, type Service, type Template } from '../api'
import { draftsUnder, dropDraft, useDraft } from '../drafts'
import { useResource } from '../live'
import { ServiceTile } from '../logos'
import { projectPath } from '../router'
import { Icon, Modal, Pill, Time, toastNote, type IconName } from '../ui'
import { createChoices, type CreateKind } from './Canvas'
import { engines } from '../engines'
import { AppLogo, isOwn, isTested, score, useTemplates } from './Marketplace'

// The Create box: one search over everything a project can run. Databases,
// apps and your own repositories are found here; GitHub and Docker Hub are
// searched through dokd. See docs/adr/0064-create-search.md.

// Creating is what is being made, and what the search already knows of it.
export type Creating = {
  kind: CreateKind | 'search'
  engine?: Engine
  template?: Template
  // source is a repository's address or an image's name.
  source?: string
  branch?: string
  // path is a Compose file's in the repository.
  path?: string
  // query is what was searched for, to go back to. Without it there is no way
  // back: it was not found in the Create box.
  query?: string
  // foreign is a repository found on GitHub that is not yours, or an image
  // that is not an official one.
  foreign?: boolean
}

// Unfinished is a form of the Create box that was closed with something typed.
// It is kept as any other draft, and offered when the box opens again.
export type Unfinished = { creating: Creating; source: string }
const unfinishedKey = (project: string, env: string) => `create ${project}/${env} `

// useUnfinished is the state of such a form. done forgets it; the close it
// gives says that it is kept.
export function useUnfinished<T extends Unfinished>(project: string, env: string, start: () => T, typed: (v: T) => boolean, onClose: () => void) {
  const [key] = useState(() => {
    const { kind, source = '' } = start().creating
    return `${unfinishedKey(project, env)}${kind} ${source}`
  })
  const [value, set] = useDraft(key, { at: projectPath(project, env), what: 'the service you were adding', typed }, start)
  return {
    value,
    put: (next: Partial<T> | ((v: T) => Partial<T>)) => set((v) => ({ ...v, ...(typeof next === 'function' ? next(v) : next) })),
    done: () => dropDraft(key),
    close: () => {
      if (typed(value)) toastNote('What you typed is kept. Open Create to go on.')
      onClose()
    },
  }
}

type Option = { id: string; group: string; tile: ReactNode; title: ReactNode; text?: string; meta?: ReactNode; pick: () => void }

// What people type for an engine besides its name.
const also: Partial<Record<Engine, string>> = { postgres: 'pg psql sql postgis', mysql: 'sql', mariadb: 'sql mysql', mongodb: 'mongo nosql documents', redis: 'cache queue valkey key value', garage: 's3 bucket object storage uploads minio r2 blob pictures' }

const count = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 1 })

// tileOf draws the logo a service of this kind would have.
const tileOf = (s: { database?: { engine: Engine }; git?: { repository: string }; image?: string }) => (
  <ServiceTile size="sm" service={{ database: s.database, git: s.git, spec: { name: '', image: s.image ?? '' } } as unknown as Service} />
)
const plain = (icon: IconName) => <span className="grid size-7 shrink-0 place-items-center rounded-md bg-raised text-zinc-400 ring-1 ring-line"><Icon name={icon} className="size-4" /></span>

// typedSource sees an address or image name in what was typed, to use as is.
export function typedSource(q: string): { kind: 'git' | 'image'; source: string } | null {
  if (/^(https?:\/\/|git@|ssh:\/\/)\S+$/.test(q)) return { kind: 'git', source: q }
  if (/^(github\.com|gitlab\.com|bitbucket\.org|codeberg\.org)\/[^\s/]+\/\S+$/.test(q)) return { kind: 'git', source: `https://${q}` }
  // A tag, a digest or a registry's host make it an image.
  if (/^[a-z0-9][\w./-]*(:[\w][\w.-]*|@sha256:[0-9a-f]{64})$/.test(q) || /^[a-z0-9-]+(\.[a-z0-9-]+)+(:\d+)?\/[a-z0-9][\w./-]*$/.test(q)) return { kind: 'image', source: q }
  return null
}

// useFound asks as someone stops typing, and keeps the answer to its search.
function useFound<T>(q: string, ask: (q: string) => Promise<Found<T>>): { results: T[]; note: string; busy: boolean } {
  const [got, setGot] = useState<{ q: string; found: Found<T> }>({ q: '', found: { results: [] } })
  useEffect(() => {
    if (!q) return
    let stale = false
    const t = window.setTimeout(() => {
      ask(q).catch((e: unknown): Found<T> => ({ results: [], unavailable: e instanceof Error ? e.message : String(e) }))
        .then((found) => !stale && setGot({ q, found }))
    }, 450)
    return () => {
      stale = true
      window.clearTimeout(t)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q])
  const done = got.q === q
  return { results: q && done ? got.found.results : [], note: q && done ? got.found.unavailable ?? '' : '', busy: !!q && !done }
}

async function ownRepositories(): Promise<GitHubRepository[]> {
  const conns = await api.gitConnections().catch(() => [])
  const lists = await Promise.all([api.githubRepositories().catch(() => []), ...conns.map((c) => api.gitConnectionRepositories(c.id).catch(() => []))])
  return lists.flat()
}

export function CreateBox({ env, query: start = '', onPick: picked, onNewEnv, onExport, onSave, project, onClose }: {
  env: string
  query?: string
  onPick: (c: Creating) => void
  onNewEnv: () => void
  onExport: () => void
  onSave?: () => void
  project: string
  onClose: () => void
}) {
  const [query, setQuery] = useState(start)
  const onPick = (c: Creating) => picked({ ...c, query })
  const [unfinished] = useState(() => draftsUnder<Unfinished>(unfinishedKey(project, env)))
  const [at, setAt] = useState(0)
  const id = useId()
  const templates = useTemplates().list
  const saved = templates?.find((t) => t.saved?.project === project && t.saved.environment === env)?.title
  const mine = useResource(['own-repositories'], ownRepositories).data
  const q = query.trim()
  const low = q.toLowerCase()
  const typed = typedSource(q)
  // Two letters find nothing useful outside, and each site allows few searches.
  const outside = q.length >= 3 && !typed ? low : ''
  const images = useFound<FoundImage>(outside, api.findImages)
  const repos = useFound<FoundRepository>(outside, api.findRepositories)

  const options = useMemo((): Option[] => {
    const words = low.split(/\s+/)
    const has = (text: string) => words.every((w) => text.toLowerCase().includes(w))
    if (!q) {
      return [
        ...createChoices.flatMap((c) => unfinished.filter(({ creating }) => creating.kind === c.kind).map(({ creating, source }) => ({
          id: `draft ${c.kind} ${creating.source}`, group: 'Not finished', tile: plain(c.icon), title: source.replace(/^https:\/\//, '') || c.title, text: 'Go on with what you typed', pick: () => onPick(creating) }))),
        ...createChoices.map((c) => ({ id: c.kind, group: unfinished.length ? 'New' : '', tile: plain(c.icon), title: c.title, text: c.text, pick: () => onPick({ kind: c.kind }) })),
      ]
    }
    const own = (mine ?? []).filter((r) => has(r.full_name)).slice(0, 5)
    // By name, or if none is called that, by what they are for.
    const matches = (templates ?? []).map((t) => ({ t, s: score(t, words) })).filter((x) => x.s > 0).sort((a, b) => b.s - a.s)
    const named = matches.filter(({ t }) => has(`${t.title} ${t.name}`))
    const apps = (named.length ? named : matches).slice(0, 5).map((x) => x.t)
    const image = (i: FoundImage, group: string): Option => ({ id: `image ${i.name}`, group, tile: tileOf({ image: i.name }), title: i.name, text: i.description,
      meta: i.pulls ? `${count.format(i.pulls)} pulls` : undefined, pick: () => onPick({ kind: 'image', source: i.name, foreign: !i.official }) })
    return [
      ...(typed ? [{ id: 'typed', group: typed.kind === 'git' ? 'Git repository' : 'Docker image', tile: typed.kind === 'git' ? tileOf({ git: { repository: typed.source } }) : tileOf({ image: typed.source }),
        title: typed.source, text: typed.kind === 'git' ? 'Build and run this repository' : 'Run this image', pick: () => onPick(typed) }] : []),
      ...engines.filter((e) => has(`${e.label} ${e.id} database ${also[e.id] ?? ''}`)).map((e) => ({ id: `db ${e.id}`, group: 'Databases and file storage', tile: tileOf({ database: { engine: e.id } }),
        title: e.label, text: e.blurb, pick: () => onPick({ kind: 'database', engine: e.id }) })),
      ...apps.map((t) => ({ id: `app ${t.catalogue ?? ''}/${t.name}`, group: 'Apps, ready to use', tile: <AppLogo t={t} size="sm" />, title: t.title, text: t.description,
        meta: isOwn(t) ? 'Yours' : isTested(t) || t.tried?.ok ? undefined : <span title={t.tried ? 'It did not start on a test server' : 'From a template catalogue, not tested by DokForge'}><Pill tone="warn">{t.tried ? 'Did not start' : 'Community'}</Pill></span>, pick: () => onPick({ kind: 'template', template: t }) })),
      ...own.map((r) => ({ id: `own ${r.url}`, group: 'Your repositories', tile: tileOf({ git: { repository: r.url } }),
        title: <>{r.full_name}{r.private && <Icon name="lock" className="ml-1.5 inline size-3 text-zinc-500" />}</>, meta: r.pushed_at && <Time iso={r.pushed_at} />,
        pick: () => onPick({ kind: 'git', source: r.url, branch: r.default_branch || 'main' }) })),
      ...images.results.filter((i) => i.official).slice(0, 3).map((i) => image(i, 'Official Docker images')),
      ...repos.results.filter((r) => !own.some((o) => o.full_name.toLowerCase() === r.full_name.toLowerCase())).slice(0, 6).map((r) => ({
        id: `repo ${r.full_name}`, group: 'Public on GitHub', tile: tileOf({ git: { repository: r.url } }),
        title: <>{r.full_name}{r.archived && <span className="ml-2 rounded border border-line-strong px-1 py-px text-2xs font-normal text-zinc-400">Archived</span>}</>,
        text: r.description, meta: <>{r.language && <span className="max-sm:hidden">{r.language} · </span>}{count.format(r.stars)} stars</>,
        pick: () => onPick({ kind: 'git', source: r.url, branch: r.default_branch || 'main', foreign: true }) })),
      // Anyone can upload one under any name, so these come last.
      ...images.results.filter((i) => !i.official).slice(0, 4).map((i) => image(i, 'Docker images uploaded by anyone')),
    ]
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [q, templates, mine, images.results, repos.results])

  const cur = Math.min(at, options.length - 1)
  const busy = images.busy || repos.busy
  const notes = [images.note, repos.note].filter(Boolean)
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      if (!options.length) return
      const next = (cur + (e.key === 'ArrowDown' ? 1 : options.length - 1)) % options.length
      setAt(next)
      document.getElementById(`${id}-${next}`)?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter') options[cur]?.pick()
    else return
    e.preventDefault()
  }
  return (
    <Modal wide title={`Add to ${env}`} onClose={onClose}>
      <div className="flex items-center gap-2.5 rounded-xl border border-line-strong bg-canvas px-3 focus-within:border-accent">
        <Icon name="search" className="size-4 shrink-0 text-zinc-500" />
        <input autoFocus value={query} onChange={(e) => { setQuery(e.target.value); setAt(0) }} onKeyDown={onKeyDown} spellCheck={false} autoComplete="off" maxLength={300}
          role="combobox" aria-expanded aria-controls={id} aria-autocomplete="list" aria-activedescendant={options.length ? `${id}-${cur}` : undefined} aria-label="Search for something to add"
          placeholder="Search GitHub, images, databases, apps" className="h-11 min-w-0 flex-1 bg-transparent text-sm text-zinc-100 placeholder:text-zinc-500 focus:outline-none" />
        {busy && <span role="status" aria-label="Searching" className="size-4 shrink-0 animate-spin rounded-full border-2 border-line-strong border-t-accent" />}
      </div>
      <div className="scroll-fade -mx-2 mt-3 h-[min(27rem,55vh)] overflow-y-auto max-sm:h-[62vh]">
        <ul id={id} role="listbox" aria-label="What to add">
          {options.map((o, i) => (
            <Fragment key={o.id}>
              {o.group && o.group !== options[i - 1]?.group && <li role="presentation" className="px-2.5 pb-1 pt-3 text-xs text-zinc-500 first:pt-1">{o.group}</li>}
              <li id={`${id}-${i}`} role="option" aria-selected={i === cur} onClick={o.pick} onMouseMove={() => i !== cur && setAt(i)}
                className={`flex cursor-pointer items-center gap-3 rounded-lg px-2.5 py-2 ${i === cur ? 'bg-hover' : ''}`}>
                {o.tile}
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm font-medium text-zinc-100">{o.title}</span>
                  {o.text && <span className="block truncate text-xs text-zinc-400">{o.text}</span>}
                </span>
                {o.meta && <span className="shrink-0 text-xs text-zinc-400">{o.meta}</span>}
              </li>
            </Fragment>
          ))}
        </ul>
        {!q && (
          <div className="mt-2 border-t border-line pt-2">
            {([['plus', 'New environment', onNewEnv], ...(onSave ? [['tidy', saved ? `Update the ${saved} template` : `Save ${env} as a template`, onSave] as const] : []), ['code', `Export ${env} as a file`, onExport]] as const).map(([icon, text, go]) => (
              <button key={text} type="button" onClick={go} className="flex w-full items-center gap-3 rounded-lg px-2.5 py-1.5 text-left text-sm text-zinc-300 hover:bg-hover">
                <span className="grid w-7 place-items-center"><Icon name={icon} className="size-4 text-zinc-500" /></span>{text}
              </button>
            ))}
          </div>
        )}
        {q && busy && <p className="px-2.5 pt-3 text-xs text-zinc-500">Searching GitHub and Docker Hub…</p>}
        {notes.map((n) => <p key={n} role="status" className="px-2.5 pt-3 text-xs text-amber-300/90">{n}</p>)}
        {q && !busy && options.length === 0 && notes.length === 0 && (
          <p className="px-2.5 py-8 text-center text-sm text-zinc-500">{q.length < 3 ? 'Keep typing to search GitHub and Docker Hub.' : `Nothing found for “${q}”. You can also paste the address of a repository or image.`}</p>
        )}
      </div>
    </Modal>
  )
}

// ImageVersions offers the versions of an image on Docker Hub, so that
// nobody runs whatever "latest" becomes.
// engineOf is the database an image is of, if DokForge runs that one itself.
export function engineOf(image: string) {
  const name = image.trim().replace(/^(docker\.io\/)?(library\/)?/, '').replace(/[:@].*$/, '')
  return engines.find((e) => e.id === name || e.name === name)
}

export function ImageVersions({ image, onPick }: { image: string; onPick: (image: string) => void }) {
  const [name, tag = ''] = image.trim().split(':')
  // A registry's host has a dot, and only Docker Hub is asked.
  const hub = /^[a-z0-9]+([._-]+[a-z0-9]+)*(\/[a-z0-9]+([._-]+[a-z0-9]+)*)?$/.test(name) && !/^[^/]*\.[^/]*\//.test(name) ? name : ''
  const { results } = useFound<string>(hub, api.imageTags)
  if (!results.length) return null
  return (
    <div className="-mt-2 flex flex-wrap items-center gap-1.5 text-xs text-zinc-500">
      Version
      {results.map((t) => (
        <button key={t} type="button" aria-pressed={tag === t} onClick={() => onPick(`${name}:${t}`)}
          className={`rounded-md border px-2 py-0.5 font-mono ${tag === t ? 'border-accent text-accent-strong' : 'border-line-strong text-zinc-300 hover:bg-hover'}`}>{t}</button>
      ))}
      {!tag && <span className="basis-full">Pick one, or it runs whatever is newest each time it deploys.</span>}
    </div>
  )
}
