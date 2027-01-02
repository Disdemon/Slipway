import { useCallback, useEffect, useLayoutEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { api, PRODUCTION, type Service, type Template, type TemplateDeploy, type TemplatePart } from '../api'
import { useCluster } from '../cluster'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { Link, marketPath, navigate, projectPath, servicePath } from '../router'
import { Button, Code, Confirm, CopyButton, ErrorNote, Field, Icon, Input, Loading, Time } from '../ui'
import { domainHint, FreeAddress } from './AddDomain'
import { SaveTemplate } from './SaveTemplate'
import { AppCard, AppLogo, forgetTemplates, isOwn, isTested, TierMark, triedOn, useInto, useTemplates } from './Marketplace'

// AppPage is one app of the marketplace: what it is, what it runs, and a
// panel to deploy it into any project. See docs/adr/0072-marketplace.md.

const NEW = '\n' // no project's name

export function AppPage({ name, catalogue }: { name: string; catalogue: string }) {
  const [t, setT] = useState<Template | null>(null)
  const [error, setError] = useState('')
  const { list } = useTemplates()
  const { into } = useInto()
  // In the newest browsers scrollTo returns a promise, which an effect may not.
  useLayoutEffect(() => { document.querySelector('main')?.scrollTo(0, 0) }, [])
  const reload = useCallback(() => {
    api.template(name, catalogue || undefined).then(setT, (e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [name, catalogue])
  useEffect(reload, [reload])

  const similar = useMemo(() => {
    if (!t || !list || isOwn(t)) return []
    const tags = new Set(t.tags ?? [])
    const near = (x: Template) => (x.tags ?? []).filter((w) => tags.has(w) && w !== 'self-hosted').length * 2 + Number(x.category === t.category) + Number(isTested(x))
    return list.filter((x) => (x.name !== t.name || x.catalogue !== t.catalogue) && x.category === t.category).sort((a, b) => near(b) - near(a)).slice(0, 3)
  }, [t, list])

  if (error) {
    return (
      <div className="mx-auto max-w-2xl space-y-4 p-10">
        <ErrorNote>{error}</ErrorNote>
        <Link to={marketPath(undefined, into)} className="text-sm text-zinc-300 underline">See every app</Link>
      </div>
    )
  }
  if (!t) return <Loading className="p-10" />
  const notes = notesOf(t.notes).filter((l) => l && !l.startsWith('A community template') && l !== 'Open https://{{domain}} once it is running.')
    .map((l) => l.replace(/\{\{\s*domain\s*\}\}/g, 'your domain').replace(/\{\{\s*(\w+)\s*\}\}/g, (_, k: string) => t.inputs.find((i) => i.key === k)?.label ?? k))
  const host = t.website.replace(/^https:\/\/(www\.)?/, '').replace(/\/.*$/, '')
  return (
    <div className="3xl:px-10 px-4 pb-20 pt-6 sm:px-8">
      <nav aria-label="Breadcrumb" className="mb-6 flex items-center gap-2 text-sm text-zinc-500">
        <Link to={marketPath(undefined, into)} className="hover:text-zinc-100">Marketplace</Link>/
        <Link to={`/marketplace?${new URLSearchParams({ ...(into && { into }), category: t.category })}`} className="hover:text-zinc-100">{t.category}</Link>/
        <span className="truncate text-zinc-300">{t.title}</span>
      </nav>
      <div className="grid gap-x-10 gap-y-8 lg:grid-cols-[minmax(0,1fr)_23rem]">
        <header className="flex items-start gap-5 max-sm:gap-4">
          <AppLogo t={t} size="lg" />
          <div className="min-w-0">
            <h1 className="text-2xl font-semibold tracking-tight">{t.title}</h1>
            <p className="mt-1.5 max-w-2xl text-[15px] leading-relaxed text-zinc-400">{t.description}</p>
            <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-sm">
              <TierMark t={t} />
              {host && <a href={t.website} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1.5 text-zinc-300 hover:text-zinc-100"><Icon name="external" className="size-3.5 text-zinc-500" />{host}</a>}
              {t.saved && <Saved t={t} onSaved={reload} />}
            </div>
          </div>
        </header>
        <aside className="lg:sticky lg:top-6 lg:col-start-2 lg:row-span-2 lg:row-start-1 lg:self-start"><Deploy key={t.saved?.at} t={t} /></aside>
        <div className="min-w-0 space-y-8">
          <Section title="What it runs">
            <PartsMap t={t} parts={t.parts ?? []} />
            <PartsTable parts={t.parts ?? []} t={t} />
          </Section>
          {notes.length > 0 && <Section title="Good to know"><div className="space-y-2 text-sm leading-relaxed text-zinc-300">{notes.map((l) => <p key={l} className="[overflow-wrap:anywhere]">{l}</p>)}</div></Section>}
          <Section title="Its file">
            <details className="group rounded-xl border border-line bg-panel">
              <summary className="flex cursor-pointer list-none items-center gap-2 px-4 py-3 text-sm text-zinc-300 hover:text-zinc-100">
                <Icon name="chevron" className="size-4 -rotate-90 text-zinc-500 transition-transform group-open:rotate-0" />dokforge.toml
                <span className="text-zinc-500">everything it sets up, line by line</span>
              </summary>
              <div className="relative border-t border-line">
                <div className="absolute right-2 top-2"><CopyButton text={t.file} /></div>
                {t.source && <p className="border-b border-line px-4 py-3 pr-20 text-xs text-zinc-500">{t.source}</p>}
                <pre className="max-h-[28rem] overflow-auto p-4 font-mono text-xs leading-relaxed text-zinc-300">{t.file}</pre>
              </div>
            </details>
          </Section>
          {similar.length > 0 && (
            <Section title={`More in ${t.category}`}>
              <ul className="grid gap-3 sm:grid-cols-2 xl:grid-cols-3">{similar.map((x) => <li key={`${x.catalogue ?? ''}/${x.name}`} className="min-w-0"><AppCard t={x} into={into} /></li>)}</ul>
            </Section>
          )}
        </div>
      </div>
    </div>
  )
}

// notesOf are the lines of an app's notes, with a sentence that goes on over
// two of them in one piece.
function notesOf(notes: string): string[] {
  return notes.trim().split('\n').reduce<string[]>((out, l) => {
    if (out.length && /^[a-z]/.test(l) && !/^https?:/.test(l) && !/[.:]$/.test(out[out.length - 1])) out[out.length - 1] += ' ' + l
    else out.push(l)
    return out
  }, [])
}

// Saved says what one's own template was made of, and lets an admin remove it.
function Saved({ t, onSaved }: { t: Template; onSaved: () => void }) {
  const can = useCan('developer')
  const [saving, setSaving] = useState(false)
  const admin = useCan('admin')
  const [removing, setRemoving] = useState(false)
  const s = t.saved!
  return (
    <>
      <span className="text-zinc-400">Saved from <Link to={projectPath(s.project, s.environment)} className="text-zinc-300 hover:text-zinc-100">{s.project}{s.environment !== PRODUCTION && `/${s.environment}`}</Link> <Time iso={s.at} />{s.by && ` by ${s.by.split('@')[0]}`}</span>
      {can && <Button size="sm" onClick={() => setSaving(true)}>Update template</Button>}
      {admin && <Button size="sm" variant="ghost" onClick={() => setRemoving(true)}>Remove</Button>}
      {saving && <SaveTemplate project={s.project} env={s.environment} onSaved={onSaved} onClose={() => setSaving(false)} />}
      {removing && (
        <Confirm title={`Remove ${t.title}?`} confirm="Remove template" danger onClose={() => setRemoving(false)}
          onConfirm={async () => { await api.removeTemplate(t.name); forgetTemplates(); navigate('/marketplace') }}
          body="Apps you deployed from it stay as they are, and hear of no newer versions. The project it was saved from is not touched." />
      )}
    </>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return <section aria-label={title}><h2 className="mb-3 text-base font-semibold text-zinc-100">{title}</h2>{children}</section>
}

const engineNames: Record<string, string> = { postgres: 'PostgreSQL', mysql: 'MySQL', mariadb: 'MariaDB', mongodb: 'MongoDB', redis: 'Redis', garage: 'File storage' }
const what = (p: TemplatePart) => p.engine ? `${engineNames[p.engine] ?? p.engine} ${p.version ?? ''}`.trim() : (p.image ?? p.repository ?? '').replace(/@sha256:.*$/, '')

// isStore is a database DokForge does not run as one: to it, any container.
const isStore = (p: TemplatePart) => !p.engine && !!p.volumes?.length && /(^|\/)(postgres|postgis|pgvector|timescaledb|mysql|mariadb|mongo|redis|valkey|clickhouse|elasticsearch|couchdb|influxdb)[^/]*$/.test(p.image ?? '')

function PartTile({ p, t }: { p: TemplatePart; t: Template }) {
  if (p.name === t.name) return <AppLogo t={t} />
  return <ServiceTile service={{ database: p.engine && { engine: p.engine }, spec: { name: p.name, image: p.image ?? '' } } as unknown as Service} />
}

const W = 264
const GAP = 72
const ROW = 20

// placed puts the parts in columns: what a domain reaches first, then what
// each uses, so lines run left to right.
export function placed(parts: TemplatePart[]) {
  const depth = new Map<string, number>()
  let ring = parts.filter((p) => p.port).map((p) => p.name)
  if (!ring.length && parts[0]) ring = [parts[0].name]
  for (let d = 0; ring.length; d++) {
    ring.forEach((n) => depth.set(n, d))
    ring = [...new Set(ring.flatMap((n) => parts.find((p) => p.name === n)?.uses ?? []))].filter((n) => !depth.has(n))
  }
  // What nothing uses, such as a worker, stands beside the app; a database is
  // never first.
  for (const p of parts) if (!depth.has(p.name)) depth.set(p.name, p.engine ? 1 : 0)
  for (const p of parts) if (p.engine && depth.get(p.name) === 0) depth.set(p.name, 1)
  const columns: TemplatePart[][] = []
  for (const p of parts) (columns[Math.min(depth.get(p.name)!, 3)] ??= []).push(p)
  const cols = columns.filter(Boolean)
  const height = (p: TemplatePart) => 62 + (p.volumes?.length ? 8 + ROW * Math.min(p.volumes.length, 2) : 0)
  const tall = cols.map((c) => c.reduce((n, p) => n + height(p) + 20, -20))
  const H = Math.max(...tall, 0)
  const at = new Map<string, { x: number; y: number; h: number }>()
  cols.forEach((c, i) => {
    let y = (H - tall[i]) / 2
    for (const p of c) {
      at.set(p.name, { x: i * (W + GAP), y, h: height(p) })
      y += height(p) + 20
    }
  })
  return { at, width: cols.length * (W + GAP) - GAP, height: H }
}

function PartsMap({ t, parts }: { t: Template; parts: TemplatePart[] }) {
  const { at, width, height } = useMemo(() => placed(parts), [parts])
  if (parts.length < 2) return null
  return (
    <div aria-hidden className="dot-grid mb-4 overflow-x-auto rounded-xl border border-line max-sm:hidden">
      <div className="flex min-w-full justify-center p-8" style={{ width: 'max-content' }}>
        <div className="relative" style={{ width, height }}>
          <svg className="absolute inset-0 overflow-visible" width={width} height={height} fill="none">
            {parts.flatMap((p) => (p.uses ?? []).map((u) => {
              const a = at.get(p.name)!, b = at.get(u)!
              const y1 = a.y + 31, y2 = b.y + 31
              // Left to right only: a line within a column would cross the
              // parts between, and says little about the app.
              const d = b.x > a.x && `M${a.x + W} ${y1} C${a.x + W + GAP / 2} ${y1} ${b.x - GAP / 2} ${y2} ${b.x} ${y2}`
              return d && <path key={`${p.name} ${u}`} d={d} className="stroke-zinc-600" strokeWidth="1.5" strokeDasharray="4 4" />
            }))}
          </svg>
          {parts.map((p) => {
            const pos = at.get(p.name)!
            return (
              <div key={p.name} className="absolute rounded-xl border border-line-strong bg-panel" style={{ left: pos.x, top: pos.y, width: W, height: pos.h }}>
                <div className="flex h-[60px] items-center gap-3 px-3">
                  <PartTile p={p} t={t} />
                  <div className="min-w-0">
                    <div className="truncate text-sm font-medium text-zinc-100">{p.name}</div>
                    <div className="truncate text-xs text-zinc-500">{p.port ? 'Your domain leads here' : what(p).split('/').pop()?.replace(/(:[^-]*)-.*$/, '$1')}</div>
                  </div>
                </div>
                {!!p.volumes?.length && (
                  <div className="border-t border-line px-3 pt-1">
                    {p.volumes.slice(0, 2).map((v, i) => (
                      <div key={v} className="flex items-center gap-1.5 text-xs leading-5 text-zinc-400"><Icon name="disk" className="size-3 shrink-0 text-zinc-500" /><span className="truncate font-mono text-2xs">{i === 1 && p.volumes!.length > 2 ? `and ${p.volumes!.length - 1} more` : v}</span></div>
                    ))}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}

function PartsTable({ parts, t }: { parts: TemplatePart[]; t: Template }) {
  return (
    <ul className="divide-y divide-line rounded-xl border border-line bg-panel">
      {parts.map((p) => (
        <li key={p.name} className="flex items-start gap-3 px-4 py-3 text-sm">
          <PartTile p={p} t={t} />
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-baseline gap-x-2"><span className="font-medium text-zinc-100">{p.name}</span>{p.engine && <span className="text-xs text-zinc-500">Database, run by DokForge</span>}{isStore(p) && <span className="text-xs text-zinc-500">Database in a container of its own</span>}</div>
            <div className="break-all font-mono text-xs leading-relaxed text-zinc-400">{what(p)}</div>
            {(p.volumes?.length || p.port) && (
              <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-xs text-zinc-500">
                {p.port && <span>Your domain leads to its port {p.port}</span>}
                {!!p.volumes?.length && <span className="[overflow-wrap:anywhere]">Keeps {p.volumes.map((v, i) => <span key={v}>{i > 0 && ', '}<span className="font-mono text-zinc-400">{v}</span></span>)}</span>}
              </div>
            )}
          </div>
        </li>
      ))}
      {parts.some((p) => p.engine || p.volumes?.length) && (
        <li className="px-4 py-3 text-xs leading-relaxed text-zinc-500">Backups are off until you turn them on: for a database run by DokForge in its <span className="text-zinc-400">Database</span> tab, for folders under <span className="text-zinc-400">More → Backups</span>.{parts.some(isStore) && ' A database in a container of its own is copied as a folder: have it stopped during the copy.'}</li>
      )}
    </ul>
  )
}

// defaultPassword is whether an app's notes give the password it starts with,
// rather than one DokForge made for it.
const defaultPassword = (notes: string) => /\bwith the password \S+|\bdefault password\b/i.test(notes)

// Notes are what to do next: its address is a link, and a password that
// everybody knows is not to be missed.
function Notes({ lines }: { lines: string[] }) {
  return (
    <div className="space-y-2 leading-relaxed text-zinc-300 [overflow-wrap:anywhere]">
      {lines.map((l) => (
        <p key={l} className={defaultPassword(l) ? 'rounded-xl border border-amber-500/25 bg-amber-500/10 p-3 text-amber-200' : ''}>
          {l.split(/(https:\/\/[^\s,]*[^\s,.])/).map((x, i) => i % 2 ? <a key={i} href={x} target="_blank" rel="noreferrer" className="my-1 block font-mono text-2xs underline underline-offset-2">{x}</a> : x)}
        </p>
      ))}
    </div>
  )
}

const addressName = (t: Template, key: string) => key === 'domain' ? t.name : key.replace(/_/g, '-')

// useFreeAddresses finds an address that needs no DNS for each domain an app
// must have, so that it can be deployed as it is.
function useFreeAddresses(t: Template, project: string, env: string): Record<string, string> {
  const [found, setFound] = useState<{ at: string; hosts: Record<string, string> }>({ at: '', hosts: {} })
  const at = project && `${project}/${env}`
  useEffect(() => {
    const keys = t.inputs.filter((i) => i.kind === 'domain' && !i.optional && !i.default).map((i) => i.key)
    if (!at || !keys.length) return
    let stale = false
    // The name of a new project may still be being typed.
    const timer = window.setTimeout(() => {
      Promise.all(keys.map(async (k) => [k, (await api.freeDomain(project, env, addressName(t, k)).catch(() => undefined))?.host ?? '']))
        .then((list) => !stale && setFound({ at, hosts: Object.fromEntries(list) }))
    }, 250)
    return () => {
      stale = true
      window.clearTimeout(timer)
    }
  }, [t, at, project, env])
  return found.at === at ? found.hosts : {}
}

const select = 'h-9 w-full rounded-lg border border-line-strong/70 bg-canvas px-2.5 text-sm text-zinc-100 hover:border-line-strong focus:border-accent focus:outline-none'

function Deploy({ t }: { t: Template }) {
  const can = useCan('developer')
  const { data, error: loadError, old } = useCluster()
  const from = useInto()
  const [picked, setPicked] = useState(from.project)
  const [environment, setEnvironment] = useState(from.env || PRODUCTION)
  const [fresh, setFresh] = useState<string>()
  const [typed, setValues] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState<{ d: TemplateDeploy; project: string; env: string; hosts: string[]; ip?: string } | null>(null)

  const projects = data?.projects ?? []
  const project = projects.find((p) => p.name === picked)
  const making = !!data && !project && !old
  const envs = (project?.environments ?? []).filter((e) => !e.preview).map((e) => e.name)
  const env = making ? PRODUCTION : envs.includes(environment) ? environment : envs[0] ?? PRODUCTION
  // One's own is most likely deployed beside the project it was saved from.
  let name = t.name
  for (let n = 2; isOwn(t) && projects.some((p) => p.name === name); n++) name = `${t.name.slice(0, 28)}-${n}`
  const target = making ? (fresh ?? name).trim() : picked
  const taken = making ? undefined : data?.services.find((s) => s.project === picked && s.environment === env && [...t.services, ...(t.databases ?? [])].includes(s.name))
  const made = isOwn(t) ? [...new Set(Object.values(t.made ?? {}).flat())] : []
  const nameTaken = making && projects.some((p) => p.name === target)
  const offered = useFreeAddresses(t, data ? target : '', env)
  const values: Record<string, string> = Object.fromEntries(t.inputs.map((i) => [i.key, typed[i.key] ?? (i.default || offered[i.key] || '')]))

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      if (making) {
        await api.createProject(target)
        // If the app does not deploy, the next try finds the project.
        setPicked(target)
      }
      const inputs = Object.fromEntries(Object.entries(values).map(([k, v]) => [k, v.trim()]).filter(([, v]) => v !== ''))
      const d = await api.deployTemplate(target, env, t.name, { inputs }, t.catalogue)
      // Domains of one's own need the server's address, now that it has one.
      const hosts = t.inputs.filter((i) => i.kind === 'domain').map((i) => inputs[i.key]).filter((h) => h && !h.endsWith('.sslip.io'))
      const main = t.parts?.find((p) => p.port)?.name
      const at = hosts.length && main ? await api.freeDomain(target, env, main).catch(() => undefined) : undefined
      setDone({ d, project: target, env, hosts, ip: at?.address })
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (done) {
    return (
      <div className="space-y-4 rounded-2xl border border-line-strong bg-panel p-5 text-sm">
        <div role="status" className="flex items-center gap-2.5">
          <span className="grid size-7 place-items-center rounded-full bg-emerald-400/10 text-emerald-300"><Icon name="check" className="size-4" /></span>
          <h2 className="text-base font-semibold">{t.title} is on its way</h2>
        </div>
        <p className="text-zinc-400">It starts as soon as its images arrive on the server.</p>
        {done.d.credentials.length > 0 && (
          <div className="rounded-xl border border-amber-500/25 bg-amber-500/10 p-3">
            <div className="mb-2 text-xs font-medium text-amber-200">Copy these now: they are shown only this once.</div>
            <div className="space-y-2">
              {done.d.credentials.map((c) => (
                <div key={c.service + c.key}>
                  <div className="font-mono text-2xs text-zinc-400">{c.key}</div>
                  <div className="flex items-center gap-2"><code className="min-w-0 flex-1 truncate rounded bg-canvas px-2 py-1 font-mono text-xs text-zinc-100">{c.value}</code><CopyButton text={c.value} /></div>
                </div>
              ))}
            </div>
          </div>
        )}
        {done.d.notes && <Notes lines={notesOf(done.d.notes).filter((l) => !l.startsWith('A community template'))} />}
        {done.ip && (
          <div className="rounded-xl border border-line-strong bg-canvas p-3 text-xs leading-relaxed text-zinc-400">
            <div className="mb-1.5 font-medium text-zinc-200">Point your domain at the server</div>
            {done.hosts.map((h) => <div key={h}>Add an A record for <span className="font-mono text-zinc-200 [overflow-wrap:anywhere]">{h}</span> with this value:</div>)}
            <div className="mt-1.5 flex items-center gap-2"><code className="min-w-0 flex-1 rounded bg-raised px-2 py-1 font-mono text-zinc-100">{done.ip}</code><CopyButton text={done.ip} /></div>
            <div className="mt-1.5">Already done? Then there is nothing more to do. The certificate follows once the record points here.</div>
          </div>
        )}
        {done.d.stack.warnings.length > 0 && <ErrorNote>{done.d.stack.warnings.join('\n')}</ErrorNote>}
        <Button variant="accent" className="h-10 w-full" onClick={() => navigate(projectPath(done.project, done.env))}>Watch it start in {done.project}</Button>
      </div>
    )
  }
  return (
    <form onSubmit={submit} className="space-y-4 rounded-2xl border border-line-strong bg-panel p-5">
      <h2 className="text-base font-semibold">Deploy {t.title}</h2>
      {loadError && <ErrorNote>{loadError}</ErrorNote>}
      {!can ? <p className="text-sm text-zinc-400">You can look around, but deploying needs the Developer role. Ask an Admin of your team.</p> : (
        <>
          {(projects.length > 0) && (
            <Field label="Project">
              <select className={select} value={making ? NEW : picked} onChange={(e) => { setPicked(e.target.value === NEW ? '' : e.target.value); setError('') }}>
                <option value={NEW}>New project</option>
                {projects.map((p) => <option key={p.name} value={p.name}>{p.name}</option>)}
              </select>
            </Field>
          )}
          {making ? (
            <Field label="Name of the new project" hint={nameTaken ? <span className="text-amber-300">You have a project with this name. Pick it above, or use another name.</span> : undefined}>
              <Input className="h-9" value={fresh ?? name} required maxLength={32} onChange={(e) => setFresh(e.target.value.toLowerCase())} />
            </Field>
          ) : envs.length > 1 && (
            <Field label="Environment">
              <select className={select} value={env} onChange={(e) => setEnvironment(e.target.value)}>{envs.map((e) => <option key={e}>{e}</option>)}</select>
            </Field>
          )}
          {t.inputs.map((i) => (
            <div key={i.key} className="space-y-1.5">
              <Field label={i.optional ? `${i.label} (optional)` : i.label} hint={i.kind === 'domain' && values[i.key]?.endsWith('.sslip.io') ? domainHint(values[i.key]) : i.hint}>
                <Input className="h-9" mono={i.kind === 'domain'} type={i.kind === 'email' ? 'email' : i.kind === 'secret' ? 'password' : 'text'} autoComplete={i.kind === 'secret' ? 'new-password' : undefined} value={values[i.key] ?? ''} required={!i.optional}
                  placeholder={i.kind === 'domain' ? `${i.key === 'domain' ? t.name : i.key.replace(/_domain\d*$/, '').replace(/_/g, '-')}.example.com` : i.kind === 'email' ? 'you@example.com' : ''}
                  onFocus={(e) => i.kind === 'domain' && typed[i.key] === undefined && e.target.select()}
                  onChange={(e) => setValues((v) => ({ ...v, [i.key]: i.kind === 'domain' ? e.target.value.toLowerCase() : e.target.value }))} />
              </Field>
              {i.kind === 'domain' && !values[i.key] && target && (
                <FreeAddress project={target} env={env} name={addressName(t, i.key)} onPick={(host) => setValues((v) => ({ ...v, [i.key]: host }))} />
              )}
            </div>
          ))}
          {made.length > 0 && <p className="text-xs leading-relaxed text-zinc-500">Made for you: <span className="break-all font-mono text-zinc-400">{made.join(', ')}</span>.</p>}
          {taken && <p className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-200">{picked}/{env} already has a service called <strong className="font-semibold">{taken.name}</strong>. <Link to={servicePath(picked, env, taken.name)} className="font-medium underline underline-offset-2">Open it</Link>, or pick another project{envs.length > 1 && ' or environment'} to run a second one.</p>}
          {t.tried?.ok && (
            <p className="flex items-start gap-2 rounded-lg border border-line bg-raised px-3 py-2 text-xs leading-relaxed text-zinc-300">
              <Icon name="check" className="mt-0.5 size-3.5 shrink-0" />
              <span>It started on a test server on {triedOn(t)}, and its page answered{t.catalogue !== 'dokforge' && <>, says the <Code>{t.catalogue}</Code> catalogue</>}. Nobody tried more than that, so look at what it runs before you deploy it.</span>
            </p>
          )}
          {t.tried && !t.tried.ok && (
            <p className="flex items-start gap-2 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-200">
              <Icon name="alert" className="mt-0.5 size-3.5 shrink-0" />
              <span className="min-w-0 [overflow-wrap:anywhere]">It did not start on a test server on {triedOn(t)}. It may need settings of yours first, or not work at all.{t.tried.why && <span className="mt-1.5 block font-mono text-2xs">{t.tried.why}</span>}</span>
            </p>
          )}
          {!isTested(t) && !isOwn(t) && !t.tried && (
            <p className="flex items-start gap-2 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-200">
              <Icon name="alert" className="mt-0.5 size-3.5 shrink-0" />
              <span>DokForge has not tested this app{t.catalogue === 'dokforge' ? '' : <>. It comes from the <Code>{t.catalogue}</Code> catalogue</>}. Look at what it runs before you deploy it.</span>
            </p>
          )}
          {!taken && defaultPassword(t.notes) && <p className="flex items-start gap-2 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2 text-xs leading-relaxed text-amber-200"><Icon name="alert" className="mt-0.5 size-3.5 shrink-0" /><span>It starts with a password everybody knows. Sign in and change it as soon as it runs.</span></p>}
          {error && <ErrorNote>{error}</ErrorNote>}
          <Button variant="accent" type="submit" className="h-10 w-full" busy={busy} disabled={!data || !!taken || nameTaken || !target}>
            <Icon name="rocket" /> {isTested(t) || isOwn(t) || t.tried?.ok ? `Deploy ${t.title.length > 20 ? '' : t.title}` : t.tried ? 'Deploy anyway' : 'Deploy untested app'}
          </Button>
        </>
      )}
    </form>
  )
}
