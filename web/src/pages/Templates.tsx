import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, type Template, type TemplateDeploy } from '../api'
import { domainHint, FreeAddress } from './AddDomain'
import { useResource } from '../live'
import { AppMark, hasMark } from '../logos'
import { navigate, servicePath } from '../router'
import { Button, Code, CopyButton, ErrorNote, Field, Icon, Input, Loading, Modal, Pill } from '../ui'

// Templates: apps deployed in a step. Verified ones are built in and
// deploy-tested (ADR-021); community ones come from catalogues and are not,
// which the gallery and the deploy step say (ADR-038).

type Tier = '' | 'verified' | 'community'
const templateKey = (t: Template) => `${t.catalogue ?? ''}/${t.name}`

function CommunityBadge() {
  return <Pill tone="warn">Community · untested</Pill>
}

// Monogram is a template's tile: its logo if we have it, or its initials on
// a colour picked from its name.
const tones = ['bg-sky-400/10 text-sky-300 ring-sky-400/20', 'bg-teal-400/10 text-teal-300 ring-teal-400/20',
  'bg-emerald-400/10 text-emerald-300 ring-emerald-400/20', 'bg-orange-400/10 text-orange-300 ring-orange-400/20',
  'bg-rose-400/10 text-rose-300 ring-rose-400/20', 'bg-amber-400/10 text-amber-300 ring-amber-400/20']
export function Monogram({ t, large, small }: { t: Template; large?: boolean; small?: boolean }) {
  if (hasMark(t.name)) {
    return <span className={`grid shrink-0 place-items-center rounded-lg bg-canvas ring-1 ring-line ${large ? 'size-10' : small ? 'size-7' : 'size-8'}`}><AppMark name={t.name} className={large ? 'size-6' : 'size-[18px]'} /></span>
  }
  const tone = tones[[...t.name].reduce((n, c) => n + c.charCodeAt(0), 0) % tones.length]
  const letters = t.title.split(/[\s-]+/).map((w) => w[0]).join('').slice(0, 2)
  return <span className={`grid shrink-0 place-items-center rounded-lg font-semibold ring-1 ${tone} ${large ? 'size-10 text-sm' : small ? 'size-7 text-[11px]' : 'size-8 text-xs'}`}>{letters}</span>
}

export function TemplateGallery({ initial, project, env, onClose, onDeployed }: {
  initial?: Template
  project: string
  env: string
  onClose: () => void
  onDeployed: () => void
}) {
  const { data: templates, error } = useResource(() => api.templates(), [])
  const [query, setQuery] = useState('')
  const [category, setCategory] = useState('')
  const [tier, setTier] = useState<Tier>('')
  const [picked, setPicked] = useState<Template | null>(initial ?? null)
  const inTier = (templates ?? []).filter((t) => !tier || t.tier === tier)
  const categories = useMemo(() => [...new Set(inTier.map((t) => t.category))].sort(), [inTier])
  const community = (templates ?? []).filter((t) => t.tier === 'community').length
  const q = query.trim().toLowerCase()
  const shown = inTier.filter((t) => (!category || t.category === category) &&
    (!q || `${t.title} ${t.description} ${t.category} ${(t.tags ?? []).join(' ')}`.toLowerCase().includes(q)))

  if (picked) {
    return <DeployTemplate project={project} env={env} template={picked} onBack={() => setPicked(null)} onClose={onClose} onDeployed={onDeployed} />
  }
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="sparkle" className="size-5 text-zinc-400" />Deploy a template</span>} onClose={onClose}>
      <div className="space-y-3">
        <div className="flex flex-wrap gap-2">
          <Input autoFocus value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search apps and tags" className="min-w-0 flex-1 basis-48" />
          <select value={category} onChange={(e) => setCategory(e.target.value)} aria-label="Category" className="h-9 w-40 rounded-lg border border-line-strong bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none">
            <option value="">All categories</option>
            {categories.map((c) => <option key={c}>{c}</option>)}
          </select>
          {community > 0 && (
            <div className="flex shrink-0 rounded-lg border border-line bg-raised p-0.5 text-xs" role="group" aria-label="Which templates">
              {([['', 'All'], ['verified', 'Verified'], ['community', 'Community']] as const).map(([v, label]) => (
                <button key={label} type="button" onClick={() => { setTier(v); setCategory('') }} aria-pressed={tier === v}
                  className={`rounded-md px-2.5 py-1 ${tier === v ? 'bg-hover text-zinc-100' : 'text-zinc-400 hover:text-zinc-200'}`}>{label}</button>
              ))}
            </div>
          )}
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        {!templates && !error && <Loading rows={5} className="" />}
        <div className="grid max-h-[26rem] gap-2 overflow-auto sm:grid-cols-2">
          {shown.map((t) => (
            <button key={templateKey(t)} type="button" onClick={() => setPicked(t)}
              className="flex items-start gap-3 rounded-xl border border-line bg-raised p-3 text-left hover:border-zinc-500">
              <Monogram t={t} />
              <span className="min-w-0">
                <span className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
                  <span className="text-sm font-medium text-zinc-100">{t.title}</span>
                  <span className="text-xs text-zinc-500">{t.category}</span>
                  {t.tier === 'community' && <CommunityBadge />}
                </span>
                <span className="mt-0.5 line-clamp-3 block text-xs leading-relaxed text-zinc-400">{t.description}</span>
              </span>
            </button>
          ))}
          {templates && shown.length === 0 && <div className="py-6 text-sm text-zinc-500">No template matches.</div>}
        </div>
        <p className="text-xs text-zinc-500">
          Verified templates are tested by deploying them every week, and kept up to date.
          {community > 0 && ' Community templates come from template catalogues and have not been tested by Slipway: check what one runs before you deploy it.'}
        </p>
      </div>
    </Modal>
  )
}

function DeployTemplate({ project, env, template, onBack, onClose, onDeployed }: {
  project: string
  env: string
  template: Template
  onBack: () => void
  onClose: () => void
  onDeployed: () => void
}) {
  // The list leaves a community template's file out: fetch it to show.
  const [full, setFull] = useState<Template | null>(template.file ? template : null)
  const [loadError, setLoadError] = useState('')
  useEffect(() => {
    if (template.file) return
    api.template(template.name, template.catalogue).then(setFull, (err) => setLoadError(err instanceof Error ? err.message : String(err)))
  }, [template])
  const t = full ?? template
  const community = t.tier === 'community'
  const [values, setValues] = useState<Record<string, string>>(() => Object.fromEntries(t.inputs.map((i) => [i.key, i.default ?? ''])))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState<TemplateDeploy | null>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const inputs = Object.fromEntries(Object.entries(values).map(([k, v]) => [k, v.trim()]).filter(([, v]) => v !== ''))
      setDone(await api.deployTemplate(project, env, t.name, { inputs }, t.catalogue))
      onDeployed()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (done) {
    return (
      <Modal wide title={`${t.title} is deploying`} onClose={onClose}>
        <div className="space-y-4 text-sm">
          <p className="text-zinc-400">Made {done.stack.services.map((s, i) => <span key={s}>{i > 0 && ', '}<Code>{s}</Code></span>)}. They start as their images arrive.</p>
          {done.credentials.length > 0 && (
            <div className="rounded-xl border border-amber-500/25 bg-amber-500/10 p-3">
              <div className="mb-2 text-xs font-medium text-amber-200">Generated for you, shown this once: keep them somewhere safe.</div>
              <div className="space-y-1.5">
                {done.credentials.map((c) => (
                  <div key={c.service + c.key} className="flex items-center gap-2">
                    <span className="w-56 shrink-0 truncate font-mono text-xs text-zinc-400">{c.key}</span>
                    <code className="min-w-0 flex-1 truncate rounded bg-canvas px-2 py-1 font-mono text-xs text-zinc-100">{c.value}</code>
                    <CopyButton text={c.value} />
                  </div>
                ))}
              </div>
            </div>
          )}
          {done.notes && <p className="whitespace-pre-line leading-relaxed text-zinc-300">{done.notes}</p>}
          {done.stack.warnings.length > 0 && <ErrorNote>{done.stack.warnings.join('\n')}</ErrorNote>}
          <div className="flex justify-end gap-2 pt-1">
            <Button variant="ghost" onClick={onClose}>Close</Button>
            <Button variant="accent" data-autofocus onClick={() => { onClose(); navigate(servicePath(project, env, t.name)) }}>Open {t.name}</Button>
          </div>
        </div>
      </Modal>
    )
  }
  return (
    <Modal wide title={<span className="flex items-center gap-3"><Monogram t={t} large />{t.title}{community && <CommunityBadge />}</span>} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <p className="text-sm text-zinc-400">
          {t.description} <a href={t.website} target="_blank" rel="noreferrer" className="text-zinc-200 underline">Website</a>
        </p>
        {community && (
          <div className="space-y-2.5 rounded-xl border border-amber-500/25 bg-amber-500/10 p-3 text-sm">
            <div className="flex items-start gap-2 text-amber-200">
              <Icon name="alert" className="mt-0.5 size-4 shrink-0" />
              <span>
                <span className="font-medium">Untested community template.</span>{' '}
                It comes from the <Code>{t.catalogue}</Code> catalogue, and Slipway has not deployed or checked it. Look at what it runs before you deploy it.
              </span>
            </div>
            {t.source && <p className="text-xs text-zinc-400">{t.source}</p>}
            <dl className="grid grid-cols-[6rem_1fr] gap-x-3 gap-y-1.5 text-xs">
              <dt className="text-zinc-500">Images</dt>
              <dd className="flex flex-wrap gap-1.5">{t.images.map((i) => <code key={i} className="rounded bg-canvas px-1.5 py-0.5 font-mono text-zinc-200">{i}</code>)}</dd>
              <dt className="text-zinc-500">Volumes</dt>
              <dd className="flex flex-wrap gap-1.5">{(t.volumes ?? []).length ? t.volumes!.map((v) => <code key={v} className="rounded bg-canvas px-1.5 py-0.5 font-mono text-zinc-200">{v}</code>) : <span className="text-zinc-500">None</span>}</dd>
              <dt className="text-zinc-500">Domains route to</dt>
              <dd className="flex flex-wrap gap-1.5">{(t.ports ?? []).length ? t.ports!.map((p) => <code key={p} className="rounded bg-canvas px-1.5 py-0.5 font-mono text-zinc-200">{p}</code>) : <span className="text-zinc-500">No domain</span>}</dd>
            </dl>
          </div>
        )}
        {loadError && <ErrorNote>{loadError}</ErrorNote>}
        <div className="flex flex-wrap gap-1.5 text-xs">
          {t.services.map((s) => <span key={s} className="rounded-lg border border-line bg-raised px-2 py-1 font-mono text-zinc-300"><Icon name="box" className="mr-1 inline size-3" />{s}</span>)}
          {(t.databases ?? []).map((s) => <span key={s} className="rounded-lg border border-line bg-raised px-2 py-1 font-mono text-zinc-300"><Icon name="database" className="mr-1 inline size-3" />{s}</span>)}
        </div>
        {t.inputs.map((i) => (
          <div key={i.key} className="space-y-1.5">
          <Field label={i.optional ? `${i.label} (optional)` : i.label} hint={i.kind === 'domain' && values[i.key]?.endsWith('.sslip.io') ? domainHint(values[i.key]) : i.hint}>
            <Input mono={i.kind === 'domain'} type={i.kind === 'email' ? 'email' : 'text'} value={values[i.key] ?? ''} required={!i.optional}
              placeholder={i.kind === 'domain' ? `${t.name}.example.com` : i.kind === 'email' ? 'you@example.com' : ''}
              onChange={(e) => setValues({ ...values, [i.key]: i.kind === 'domain' ? e.target.value.toLowerCase() : e.target.value })} />
          </Field>
          {i.kind === 'domain' && !values[i.key] && (
            <FreeAddress project={project} env={env} name={t.name} onPick={(host) => setValues((v) => ({ ...v, [i.key]: host }))} />
          )}
          </div>
        ))}
        <details className="text-xs text-zinc-500" open={community || undefined}>
          <summary className="cursor-pointer">Its slipway.toml</summary>
          <pre className="mt-2 max-h-64 overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-zinc-300">{t.file || 'Loading…'}</pre>
        </details>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-2 pt-1">
          <Button variant="ghost" onClick={onBack}><Icon name="chevron" className="rotate-90" /> All templates</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={community && !full}>
            <Icon name="rocket" /> {community ? `Deploy untested template into ${env}` : `Deploy into ${env}`}
          </Button>
        </div>
      </form>
    </Modal>
  )
}
