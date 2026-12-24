import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { api, type Template } from '../api'
import { AppMark, hasMark } from '../logos'
import { Link, marketPath, navigate } from '../router'
import { ErrorNote, Icon, Loading } from '../ui'

// The marketplace: every ready-made app, tested ones built in (ADR-021) and
// community ones from catalogues, which are not tested and say so (ADR-038).
// See docs/adr/0072-marketplace.md.

// The list is large and changes about once an hour, so pages share one copy
// of it for a few minutes.
let kept: { at: number; list: Promise<Template[]> } | undefined
export function useTemplates(): { list?: Template[]; error: string } {
  const [state, setState] = useState<{ list?: Template[]; error: string }>({ error: '' })
  useEffect(() => {
    let gone = false
    if (!kept || Date.now() - kept.at > 5 * 60_000) kept = { at: Date.now(), list: api.templates() }
    kept.list.then((list) => !gone && setState({ list, error: '' }), (e: unknown) => {
      kept = undefined
      if (!gone) setState({ error: e instanceof Error ? e.message : String(e) })
    })
    return () => { gone = true }
  }, [])
  return state
}

// forgetTemplates has the next page ask again, after one's own changed.
export const forgetTemplates = () => { kept = undefined }

// isOwn is one somebody here saved from a project (ADR-084).
export const isOwn = (t: Template) => t.tier === 'own'
export const isTested = (t: Template) => t.tier === 'verified'
// starts is whether it is known to start: a test server started it.
const starts = (t: Template) => isTested(t) || !!t.tried?.ok
export const triedOn = (t: Template) => new Date(`${t.tried?.at}T12:00:00Z`).toLocaleDateString(undefined, { day: 'numeric', month: 'long', year: 'numeric' })

// A logo is drawn for a white page or a black one, and nobody says which: a
// look at its pixels does. dark needs a light tile behind it, light a dark
// one, and full has a background of its own.
type Ink = 'dark' | 'light' | 'full' | ''
const inks = new Map<string, Ink>()
function inkOf(img: HTMLImageElement): Ink {
  const n = 24
  const c = document.createElement('canvas')
  c.width = c.height = n
  const g = c.getContext('2d', { willReadFrequently: true })
  if (!g) return ''
  try {
    g.drawImage(img, 0, 0, n, n)
    const px = g.getImageData(0, 0, n, n).data
    let seen = 0, dark = 0, light = 0
    for (let i = 0; i < px.length; i += 4) {
      if (px[i + 3] < 128) continue
      seen++
      const y = 0.2126 * px[i] + 0.7152 * px[i + 1] + 0.0722 * px[i + 2]
      if (y < 70) dark++
      else if (y > 225) light++
    }
    if (seen > n * n * 0.93) return 'full'
    return dark > seen * 0.6 ? 'dark' : light > seen * 0.7 ? 'light' : ''
  } catch {
    return ''
  }
}

const boxes = { sm: 'size-7 rounded-md text-2xs', md: 'size-10 rounded-lg text-sm', lg: 'size-16 rounded-2xl text-xl' }

// AppLogo is an app's logo on a small tile, or its initials without one.
export function AppLogo({ t, size = 'md' }: { t: Pick<Template, 'name' | 'title' | 'logo' | 'catalogue'>; size?: keyof typeof boxes }) {
  const id = t.logo ?? ''
  const [ink, setInk] = useState<Ink>(() => inks.get(id) ?? '')
  const [broken, setBroken] = useState(false)
  const [wide, setWide] = useState(false)
  const box = `grid shrink-0 place-items-center overflow-hidden ring-1 ring-line ${boxes[size]}`
  // Ours are drawn for this size; the others are whatever the app offers.
  if (hasMark(t.name)) return <span className={`${box} bg-raised`}><AppMark name={t.name} className="size-[60%]" /></span>
  if (id && !broken) {
    const query = new URLSearchParams({ ...(t.catalogue ? { catalogue: t.catalogue } : {}), v: id })
    return (
      <span className={`${box} bg-raised ${ink === 'dark' ? 'logo-dark' : ink === 'light' ? 'logo-light' : ''}`}>
        <img src={`/api/v1/templates/${encodeURIComponent(t.name)}/logo?${query}`} alt="" loading="lazy" decoding="async" draggable={false}
          onError={() => setBroken(true)} onLoad={(e) => {
            const got = inks.get(id) ?? inkOf(e.currentTarget)
            inks.set(id, got)
            setInk(got)
            const wide = e.currentTarget.naturalWidth / e.currentTarget.naturalHeight
            setWide(wide > 1.8)
            if (wide > 3) setBroken(true) // a word, too small to read here
          }} className={`object-contain ${ink === 'full' ? 'size-full' : wide ? 'size-[88%]' : 'size-[68%]'}`} />
      </span>
    )
  }
  const letters = t.title.split(/[\s-]+/).map((w) => w[0]).join('').slice(0, 2).toUpperCase()
  return <span aria-hidden className={`${box} bg-raised font-semibold text-zinc-400`}>{letters}</span>
}

export function TierMark({ t }: { t: Template }) {
  if (isOwn(t)) return <span className="shrink-0 text-xs text-accent-strong" title={t.saved && `Saved from ${t.saved.project}`}>Yours</span>
  return isTested(t)
    ? <span className="inline-flex shrink-0 items-center gap-1 text-xs text-emerald-300" title="Slipway deploys it every week to see that it works"><Icon name="check" className="size-3.5" />Tested</span>
    : t.tried?.ok
      ? <span className="inline-flex shrink-0 items-center gap-1 text-xs text-zinc-300" title={`A community app. It started on a test server on ${triedOn(t)}, and its page answered.`}><Icon name="check" className="size-3.5" />Starts</span>
      : t.tried
        ? <span className="inline-flex shrink-0 items-center gap-1 text-xs text-amber-300" title={`A community app. It did not start on a test server on ${triedOn(t)}.`}><Icon name="alert" className="size-3.5" />Did not start</span>
        : <span className="shrink-0 text-xs text-zinc-500" title="From a template catalogue. Slipway has not tested it.">Community</span>
}

// Apps most people have heard of come before the rest of their category.
// This is a choice of ours, not a count of who uses what.
const known = ['open-webui', 'supabase', 'appwrite', 'dify', 'flowise', 'langflow', 'litellm', 'anythingllm', 'librechat', 'activepieces', 'windmill', 'homeassistant', 'node-red', 'strapi',
  'payload', 'drupal', 'joomla', 'discourse', 'matomo', 'posthog', 'superset', 'redash', 'openpanel', 'chatwoot', 'rocketchat', 'jitsi-meet', 'zulip', 'pgadmin', 'nocodb', 'baserow', 'budibase',
  'gitlab', 'forgejo', 'sonarqube', 'code-server', 'jenkins', 'hoppscotch', 'docuseal', 'documenso', 'mailpit', 'stalwart', 'mautic', 'odoo', 'invoiceninja', 'invoice-ninja', 'actualbudget', 'medusa',
  'jellyfin', 'immich', 'plex', 'audiobookshelf', 'navidrome', 'photoprism', 'glitchtip', 'beszel', 'dozzle', 'gatus', 'prometheus', 'signoz', 'bookstack', 'outline', 'affine', 'appflowy', 'plane',
  'trilium', 'memos', 'stirling-pdf', 'linkwarden', 'karakeep', 'cal-com', 'calcom', 'homarr', 'homepage', 'mealie', 'authentik', 'keycloak', 'zitadel', 'infisical', 'pihole', 'wg-easy', 'searxng',
  'getoutline', 'jitsi', 'triliumnext', 'evolution-api', 'phpmyadmin', 'adminer', 'clickhouse', 'qdrant', 'weaviate', 'rabbitmq', 'garage', 'seafile', 'filebrowser', 'minecraft', 'penpot', 'formbricks', 'typebot', 'rybbit', 'convex', 'directus']
const rankOf = new Map(known.map((name, i) => [name, i]))
const order = (a: Template, b: Template) =>
  Number(isOwn(b)) - Number(isOwn(a)) || Number(isTested(b)) - Number(isTested(a)) || Number(a.tried?.ok === false) - Number(b.tried?.ok === false) || (rankOf.get(a.name) ?? 999) - (rankOf.get(b.name) ?? 999) || a.title.localeCompare(b.title)

// score is how well an app matches what was typed: by name before what it is
// for. 0 is not at all.
export function score(t: Template, words: string[]): number {
  let total = 0
  for (const word of words) {
    // photos finds a photo app.
    const w = word.length > 3 && /[^su]s$/.test(word) ? word.slice(0, -1) : word
    const title = t.title.toLowerCase()
    const s = title === w || t.name === w ? 100 : title.startsWith(w) || t.name.startsWith(w) ? 60 : title.includes(w) || t.name.includes(w) ? 40
      : ((t.tags ?? []).some((x) => x.includes(w)) || t.category.toLowerCase().includes(w) ? 15 : 0) + (t.description.toLowerCase().includes(w) ? 10 : 0)
    if (!s) return 0
    total += s
  }
  return total + (isOwn(t) ? 10 : isTested(t) ? 8 : t.tried?.ok === false ? 0 : (rankOf.has(t.name) ? 6 : 0) + (t.tried ? 1 : 0))
}

const YOURS = 'yours'
const TESTED = 'tested'
const STARTS = 'starts'
const PAGE = 60

// Where the list was when an app was opened, to come back to.
let left: { url: string; top: number } | undefined
const scroller = () => document.querySelector('main')

export function Marketplace() {
  const { list, error } = useTemplates()
  const at = () => new URLSearchParams(location.search)
  const [into, setInto] = useState(() => at().get('into') ?? '')
  const [query, setQuery] = useState(() => at().get('q') ?? '')
  const [category, setCategory] = useState(() => at().get('category') ?? '')
  const [shown, setShown] = useState(PAGE)
  const input = useRef<HTMLInputElement>(null)
  const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean)

  // The address keeps the search, so going back to it finds the same list.
  useEffect(() => {
    const p = new URLSearchParams({ ...(into && { into }), ...(query.trim() && { q: query.trim() }), ...(category && { category }) }).toString()
    window.history.replaceState(null, '', '/marketplace' + (p ? '?' + p : ''))
    setShown(PAGE)
  }, [query, category, into])
  // A link to the marketplace from the marketplace, such as the sidebar's.
  useEffect(() => {
    const on = () => {
      if (location.pathname !== '/marketplace') return
      setInto(at().get('into') ?? '')
      setQuery(at().get('q') ?? '')
      setCategory(at().get('category') ?? '')
    }
    window.addEventListener('popstate', on)
    return () => window.removeEventListener('popstate', on)
  }, [])
  useLayoutEffect(() => {
    if (!list) return
    scroller()?.scrollTo(0, left?.url === location.pathname + location.search ? left.top : 0)
    left = undefined
  }, [list])
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || document.querySelector('dialog[open]') || /^(INPUT|TEXTAREA|SELECT)$/.test((e.target as HTMLElement).tagName)) return
      e.preventDefault()
      input.current?.focus()
    }
    document.addEventListener('keydown', on)
    return () => document.removeEventListener('keydown', on)
  }, [])

  const sorted = useMemo(() => [...(list ?? [])].sort(order), [list])
  const categories = useMemo(() => {
    const n = new Map<string, number>()
    for (const t of sorted) n.set(t.category, (n.get(t.category) ?? 0) + 1)
    return [...n].sort(([a], [b]) => Number(a === 'Other') - Number(b === 'Other') || a.localeCompare(b))
  }, [sorted])
  const yours = sorted.filter(isOwn)
  const tested = sorted.filter(isTested)
  const known = sorted.filter(starts)
  const inCategory = category === YOURS ? yours : category === TESTED ? tested : category === STARTS ? known : category ? sorted.filter((t) => t.category === category) : sorted
  const found = words.length ? inCategory.map((t) => ({ t, s: score(t, words) })).filter((x) => x.s > 0).sort((a, b) => b.s - a.s).map((x) => x.t) : inCategory
  const pick = (c: string) => {
    setCategory(c)
    scroller()?.scrollTo(0, 0)
  }
  const choices: [id: string, label: string, n: number][] = [['', 'All apps', sorted.length], ...(yours.length ? [[YOURS, 'Your templates', yours.length] as [string, string, number]] : []), [TESTED, 'Tested by Slipway', tested.length],
    ...(known.length > tested.length ? [[STARTS, 'Known to start', known.length] as [string, string, number]] : []), ...categories.map(([c, n]): [string, string, number] => [c, c, n])]
  const cards = (apps: Template[]) => (
    <ul className="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">{apps.map((t) => <li key={`${t.catalogue ?? ''}/${t.name}`} className="min-w-0"><AppCard t={t} into={into} /></li>)}</ul>
  )
  const section = (id: string, title: string, about: string, apps: Template[]) => (
    <section key={id} aria-label={title}>
      <div className="mb-3 flex items-baseline gap-3">
        <h2 className="text-base font-semibold text-zinc-100">{title}</h2>
        {about && <p className="min-w-0 truncate text-sm text-zinc-500 max-sm:hidden">{about}</p>}
        {apps.length > 6 && <button type="button" onClick={() => pick(id)} className="ml-auto shrink-0 text-sm text-zinc-400 hover:text-zinc-100">See all {apps.length}</button>}
      </div>
      {cards(apps.slice(0, 6))}
    </section>
  )

  return (
    <div className="mx-auto max-w-[84rem] px-4 pb-20 pt-8 sm:px-8 sm:pt-12">
      <header className="mb-8">
        <h1 className="text-2xl font-semibold tracking-tight sm:text-[2rem]">Marketplace</h1>
        <p className="mt-1.5 max-w-2xl text-sm text-zinc-400 sm:text-base">
          {list ? `${list.length} apps` : 'Apps'}, ready to run on your own servers. Each comes with the databases, passwords and certificate it needs.
        </p>
        {into && (
          <p className="mt-3 inline-flex items-center gap-2 rounded-lg border border-line bg-panel px-3 py-1.5 text-sm text-zinc-300">
            <Icon name="layers" className="size-4 text-zinc-500" />Adding to <span className="font-medium text-zinc-100">{into}</span>
            <button type="button" aria-label="Choose another project" title="Choose another project" onClick={() => navigate('/marketplace')} className="rounded p-0.5 text-zinc-500 hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>
          </p>
        )}
        <div className="mt-5 flex max-w-2xl items-center gap-3 rounded-xl border border-line-strong bg-panel px-4 focus-within:border-accent focus-within:ring-2 focus-within:ring-accent/20">
          <Icon name="search" className="size-[18px] shrink-0 text-zinc-500" />
          <input ref={input} type="search" value={query} onChange={(e) => setQuery(e.target.value)} spellCheck={false} autoComplete="off" aria-label="Search the marketplace"
            onKeyDown={(e) => { if (e.key === 'Enter' && words.length && found[0]) navigate(marketPath(found[0], into)) }}
            placeholder="Search by name, or what it is for" className="h-12 min-w-0 flex-1 bg-transparent text-[15px] text-zinc-100 placeholder:text-zinc-500 focus:outline-none [&::-webkit-search-cancel-button]:hidden" />
          {query
            ? <button type="button" aria-label="Clear the search" onClick={() => { setQuery(''); input.current?.focus() }} className="rounded p-1 text-zinc-500 hover:text-zinc-100"><Icon name="x" className="size-4" /></button>
            : <kbd className="rounded border border-line-strong px-1.5 font-sans text-xs text-zinc-500 max-sm:hidden">/</kbd>}
        </div>
      </header>

      {error && <ErrorNote>{error}</ErrorNote>}
      {!list && !error && <Loading rows={6} className="" />}
      {list && (
        <div className="gap-10 lg:flex">
          <nav aria-label="Categories" className="scroll-fade-x -mx-4 mb-6 flex shrink-0 gap-1.5 overflow-x-auto px-4 pb-1 sm:-mx-8 sm:px-8 lg:sticky lg:top-6 lg:mx-0 lg:mb-0 lg:w-48 lg:animate-none lg:flex-col lg:gap-0.5 lg:self-start lg:overflow-visible lg:p-0 lg:[mask-image:none]">
            {choices.map(([id, label, n]) => (
              <button key={id} type="button" aria-pressed={category === id} onClick={() => pick(id)}
                className={`flex h-8 shrink-0 items-center gap-2 rounded-lg px-2.5 text-left text-sm transition-colors max-lg:border ${category === id ? 'bg-raised text-zinc-100 max-lg:border-line-strong' : 'text-zinc-400 hover:bg-raised/60 hover:text-zinc-100 max-lg:border-line'}`}>
                {label}<span className="ml-auto text-xs tabular-nums text-zinc-500">{n}</span>
              </button>
            ))}
          </nav>
          <div className="min-w-0 flex-1">
            {!words.length && !category ? (
              <div className="space-y-10">
                {yours.length > 0 && section(YOURS, 'Your templates', 'Saved from your own projects.', yours)}
                {section(TESTED, 'Tested by Slipway', 'Deployed every week to see that they work, and kept up to date.', tested)}
                {categories.filter(([c]) => c !== 'Other').map(([c]) => section(c, c, '', sorted.filter((t) => t.category === c)))}
              </div>
            ) : (
              <>
                <h2 role="status" className="mb-3 text-base font-semibold text-zinc-100">
                  {words.length ? <>{found.length || 'No'} {found.length === 1 ? 'app' : 'apps'} for “{query.trim()}”{category && ` in ${choices.find(([c]) => c === category)?.[1] ?? category}`}</> : choices.find(([c]) => c === category)?.[1]}
                </h2>
                {found.length === 0 && (
                  <p className="text-sm text-zinc-400">
                    {category && words.length > 0 ? <button type="button" className="text-zinc-100 underline" onClick={() => setCategory('')}>Search every category</button> : 'Nothing here has that name or does that.'}{' '}
                    Any Docker image, Git repository or Compose file runs too: open a project and press <span className="text-zinc-200">Create</span>.
                  </p>
                )}
                {cards(found.slice(0, shown))}
                {found.length > shown && (
                  <button type="button" onClick={() => setShown((n) => n + PAGE)} className="mt-5 h-9 w-full rounded-lg border border-line-strong bg-raised text-sm text-zinc-200 hover:bg-hover">Show {Math.min(PAGE, found.length - shown)} more</button>
                )}
              </>
            )}
            <p className="mt-12 border-t border-line pt-5 text-xs leading-relaxed text-zinc-500">
              Add your own: in a project, press <span className="text-zinc-300">Create</span>, then <span className="text-zinc-300">Save as a template</span>. {' '}
              Community apps come from template catalogues. “Starts” means that a test server started the app and its page answered, not that anybody tried all of it. Each app's page says what it runs before you deploy it. Names and logos belong to their owners.
            </p>
          </div>
        </div>
      )}
    </div>
  )
}

export function AppCard({ t, into }: { t: Template; into: string }) {
  const databases = t.databases?.length ?? 0
  const more = t.services.length - 1
  // One fact, so that it always fits.
  const parts = more > 0 ? `${more + 1 + databases} services` : databases > 0 ? (databases === 1 ? '1 database' : `${databases} databases`) : ''
  return (
    <Link to={marketPath(t, into)} onNavigate={() => { left = { url: location.pathname + location.search, top: scroller()?.scrollTop ?? 0 } }}
      className="group flex h-full flex-col rounded-xl border border-line bg-panel p-4 transition-colors hover:border-line-strong hover:bg-raised focus-visible:outline-2 focus-visible:outline-accent">
      <span className="flex items-center gap-3">
        <AppLogo t={t} />
        <span className="min-w-0">
          <span className="block truncate text-[15px] font-medium text-zinc-100">{t.title}</span>
          <span className="flex items-center gap-1.5 text-xs text-zinc-500"><TierMark t={t} />{parts && <><span aria-hidden>·</span><span className="truncate">{parts}</span></>}</span>
        </span>
      </span>
      <span className="mt-3 line-clamp-2 text-xs leading-relaxed text-zinc-400">{t.description}</span>
    </Link>
  )
}

// useInto is the project and environment an app is being added to, from the
// address.
export function useInto(): { into: string; project: string; env: string } {
  const into = new URLSearchParams(location.search).get('into') ?? ''
  const [project = '', env = ''] = into.split('/')
  return { into, project, env }
}

