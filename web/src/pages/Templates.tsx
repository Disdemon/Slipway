import { useMemo, useState, type FormEvent } from 'react'
import { api, type Template, type TemplateDeploy } from '../api'
import { useResource } from '../live'
import { navigate, servicePath } from '../router'
import { Button, Code, CopyButton, ErrorNote, Field, Icon, Input, Modal } from '../ui'

// Templates: maintained apps deployed in a step. See ADR-021.

// monogram is a template's tile: its initials on a colour picked from its
// name, so the gallery needs no third-party logos.
const tones = ['bg-sky-400/10 text-sky-300 ring-sky-400/20', 'bg-violet-400/10 text-violet-300 ring-violet-400/20',
  'bg-emerald-400/10 text-emerald-300 ring-emerald-400/20', 'bg-orange-400/10 text-orange-300 ring-orange-400/20',
  'bg-rose-400/10 text-rose-300 ring-rose-400/20', 'bg-amber-400/10 text-amber-300 ring-amber-400/20']
function Monogram({ t, large }: { t: Template; large?: boolean }) {
  const tone = tones[[...t.name].reduce((n, c) => n + c.charCodeAt(0), 0) % tones.length]
  const letters = t.title.split(/[\s-]+/).map((w) => w[0]).join('').slice(0, 2)
  return <span className={`grid shrink-0 place-items-center rounded-lg font-semibold ring-1 ${tone} ${large ? 'size-10 text-sm' : 'size-8 text-xs'}`}>{letters}</span>
}

export function TemplateGallery({ project, env, onClose, onDeployed }: {
  project: string
  env: string
  onClose: () => void
  onDeployed: () => void
}) {
  const { data: templates, error } = useResource(() => api.templates(), [])
  const [query, setQuery] = useState('')
  const [category, setCategory] = useState('')
  const [picked, setPicked] = useState<Template | null>(null)
  const categories = useMemo(() => [...new Set((templates ?? []).map((t) => t.category))].sort(), [templates])
  const q = query.trim().toLowerCase()
  const shown = (templates ?? []).filter((t) => (!category || t.category === category) &&
    (!q || `${t.title} ${t.description} ${t.category}`.toLowerCase().includes(q)))

  if (picked) {
    return <DeployTemplate project={project} env={env} template={picked} onBack={() => setPicked(null)} onClose={onClose} onDeployed={onDeployed} />
  }
  return (
    <Modal wide title={<span className="flex items-center gap-2.5"><Icon name="box" className="size-5 text-zinc-400" />Deploy a template</span>} onClose={onClose}>
      <div className="space-y-3">
        <Input autoFocus value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search apps" />
        <div className="flex flex-wrap gap-1.5">
          {['', ...categories].map((c) => (
            <button key={c || 'all'} type="button" onClick={() => setCategory(c)}
              className={`rounded-lg border px-2 py-1 text-xs ${c === category ? 'border-zinc-500 bg-hover text-zinc-100' : 'border-line bg-raised text-zinc-400 hover:border-zinc-500'}`}>
              {c || 'All'}
            </button>
          ))}
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        {!templates && !error && <div className="py-8 text-center text-sm text-zinc-500">Loading…</div>}
        <div className="grid max-h-[26rem] gap-2 overflow-auto sm:grid-cols-2">
          {shown.map((t) => (
            <button key={t.name} type="button" onClick={() => setPicked(t)}
              className="flex items-start gap-3 rounded-xl border border-line bg-raised p-3 text-left hover:border-zinc-500">
              <Monogram t={t} />
              <span className="min-w-0">
                <span className="flex items-baseline gap-2"><span className="text-sm font-medium text-zinc-100">{t.title}</span><span className="text-[11px] text-zinc-500">{t.category}</span></span>
                <span className="mt-0.5 block text-xs leading-relaxed text-zinc-400">{t.description}</span>
              </span>
            </button>
          ))}
          {templates && shown.length === 0 && <div className="py-6 text-sm text-zinc-500">No template matches.</div>}
        </div>
        <p className="text-xs text-zinc-500">Each template is tested by deploying it every week, and kept up to date.</p>
      </div>
    </Modal>
  )
}

function DeployTemplate({ project, env, template: t, onBack, onClose, onDeployed }: {
  project: string
  env: string
  template: Template
  onBack: () => void
  onClose: () => void
  onDeployed: () => void
}) {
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
      setDone(await api.deployTemplate(project, env, t.name, { inputs }))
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
            <div className="rounded-xl border border-amber-900/60 bg-amber-950/20 p-3">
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
    <Modal wide title={<span className="flex items-center gap-3"><Monogram t={t} large />{t.title}</span>} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <p className="text-sm text-zinc-400">
          {t.description} <a href={t.website} target="_blank" rel="noreferrer" className="text-zinc-200 underline">Website</a>
        </p>
        <div className="flex flex-wrap gap-1.5 text-xs">
          {t.services.map((s) => <span key={s} className="rounded-lg border border-line bg-raised px-2 py-1 font-mono text-zinc-300"><Icon name="box" className="mr-1 inline size-3" />{s}</span>)}
          {(t.databases ?? []).map((s) => <span key={s} className="rounded-lg border border-line bg-raised px-2 py-1 font-mono text-zinc-300"><Icon name="database" className="mr-1 inline size-3" />{s}</span>)}
        </div>
        {t.inputs.map((i) => (
          <Field key={i.key} label={i.optional ? `${i.label} (optional)` : i.label} hint={i.hint}>
            <Input mono={i.kind === 'domain'} type={i.kind === 'email' ? 'email' : 'text'} value={values[i.key] ?? ''} required={!i.optional}
              placeholder={i.kind === 'domain' ? `${t.name}.example.com` : i.kind === 'email' ? 'you@example.com' : ''}
              onChange={(e) => setValues({ ...values, [i.key]: i.kind === 'domain' ? e.target.value.toLowerCase() : e.target.value })} />
          </Field>
        ))}
        <details className="text-xs text-zinc-500">
          <summary className="cursor-pointer">Its slipway.toml</summary>
          <pre className="mt-2 max-h-64 overflow-auto rounded-xl border border-line bg-canvas p-3 font-mono text-zinc-300">{t.file}</pre>
        </details>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-between gap-2 pt-1">
          <Button variant="ghost" onClick={onBack}><Icon name="chevron" className="rotate-90" /> All templates</Button>
          <Button variant="accent" type="submit" busy={busy}><Icon name="rocket" /> Deploy into {env}</Button>
        </div>
      </form>
    </Modal>
  )
}
