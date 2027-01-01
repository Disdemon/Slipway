import { useEffect, useState, type FormEvent } from 'react'
import { api, type OwnTemplateChoice, type OwnTemplateValue } from '../api'
import { plural } from '../cluster'
import { useResource } from '../live'
import { Link, marketPath, navigate } from '../router'
import { Button, Card, ErrorNote, Field, Icon, Input, Loading, Modal, Time, toast } from '../ui'
import { Scroll } from './Changes'
import { forgetTemplates, useTemplates } from './Marketplace'

// Saving an environment as a template of one's own: what it deploys, what it
// asks for, and that no secret goes along. See docs/adr/0084-own-templates.md.

const id = (v: OwnTemplateValue) => `${v.service}.${v.key}`

export const slug = (title: string) => title.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^[^a-z]+|-+$/g, '').slice(0, 32).replace(/-+$/, '')

// TemplateCard offers it among a project's settings.
export function TemplateCard({ project, env }: { project: string; env: string }) {
  const [open, setOpen] = useState(false)
  const was = useTemplates().list?.find((t) => t.saved?.project === project && t.saved.environment === env)
  return (
    <Card title="Template">
      <div className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 text-sm">
        <div className="min-w-0 flex-1 basis-64">
          <div className="font-medium">{was ? <>Saved as <Link to={marketPath(was)} className="hover:underline">{was.title}</Link> <Time iso={was.saved!.at} /></> : `Save ${env} as a template`}</div>
          <div className="text-zinc-500">{was ? 'Update it when the project has changed. Apps deployed from it are offered the new version.' : 'Deploy it again in one step, with its own domain and passwords.'}</div>
        </div>
        <Button onClick={() => setOpen(true)}>{was ? 'Update template' : 'Save as a template'}</Button>
      </div>
      {open && <SaveTemplate project={project} env={env} onClose={() => setOpen(false)} />}
    </Card>
  )
}

export function SaveTemplate({ project, env, onSaved, onClose }: { project: string; env: string; onSaved?: () => void; onClose: () => void }) {
  const { data: draft, error: loadError } = useResource(['draft-template', project, env], () => api.draftTemplate(project, env), { once: true })
  const { list } = useTemplates()
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [category, setCategory] = useState('')
  const [choices, setChoices] = useState<Record<string, OwnTemplateChoice>>({})
  const [ready, setReady] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!draft || ready) return
    setTitle(draft.title)
    setDescription(draft.description)
    setCategory(draft.category)
    setReady(true)
  }, [draft, ready])

  if (!draft || !ready) return <Modal wide title="Save as a template" onClose={onClose}>{loadError ? <ErrorNote>{loadError}</ErrorNote> : <Loading rows={4} />}</Modal>

  const choiceOf = (v: OwnTemplateValue) => choices[id(v)] ?? v.choice
  const secret = draft.values.filter((v) => v.secret || v.sensitive)
  const plain = draft.values.filter((v) => !v.secret && !v.sensitive)
  // Saving again keeps its name, so that apps made from it hear of the change.
  const name = draft.replaces ? draft.name : slug(title)
  const categories = [...new Set((list ?? []).map((t) => t.category))].sort()

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const all = Object.fromEntries(draft.values.map((v) => [id(v), choiceOf(v)]))
      const t = await api.saveTemplate(project, env, { name, title, description, category, choices: all })
      forgetTemplates()
      toast(`${t.title} is in the Marketplace`)
      onClose()
      onSaved?.()
      navigate(marketPath(t))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  // A domain inside a variable is replaced as well.
  const moves = (v: OwnTemplateValue) => draft.domains.some((h) => new RegExp(`(^|[^a-z0-9.-])${h.replace(/\./g, '\\.')}($|[^a-z0-9.-])`, 'i').test(v.value ?? ''))
  const asks = draft.values.filter((v) => choiceOf(v) === 'ask').length
  const askedFor = [draft.domains.length === 1 ? 'a domain' : draft.domains.length ? `${draft.domains.length} domains` : '', asks ? plural(asks, 'value') : ''].filter(Boolean).join(' and ')
  const row = (v: OwnTemplateValue) => (
    <li key={id(v)} className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-3.5 py-2">
      <div className="min-w-0 flex-1 basis-48">
        <div className="flex items-center gap-1.5 text-xs text-zinc-100"><span className="break-all font-mono">{v.key}</span>{v.secret && <Icon name="lock" className="size-3 shrink-0 text-amber-300/80" />}</div>
        <div className="truncate text-xs text-zinc-500">{v.service}{v.sensitive ? ' · a plain variable that looks like a secret' : !v.secret && <> · <span className="font-mono">{v.value || 'empty'}</span></>}</div>
      </div>
      <select aria-label={`${v.key} of ${v.service}`} value={choiceOf(v)} onChange={(e) => setChoices({ ...choices, [id(v)]: e.target.value as OwnTemplateChoice })}
        className="h-8 rounded-lg border border-line-strong/70 bg-canvas px-2 text-xs text-zinc-100 hover:border-line-strong focus:border-accent focus:outline-none">
        {!v.secret && <option value="keep">{moves(v) ? 'Use the new domain' : 'Keep this value'}</option>}
        <option value="ask">Ask each time</option>
        {(v.secret || v.sensitive) && <option value="new">Make a new one</option>}
      </select>
    </li>
  )
  return (
    <Modal wide title={draft.replaces ? `Update the ${draft.title} template` : 'Save as a template'} onClose={onClose}>
      <form onSubmit={save} className="space-y-5">
        <Scroll full>
          <p className="text-sm leading-relaxed text-zinc-400">
            {draft.replaces ? `This replaces the saved version with ${project} as it is now. Apps deployed from it are offered the new version.` : `Deploy ${project} again in one step, into any project. It appears in your Marketplace.`} Everyone who signs in to this DokForge can see it.
          </p>
          <div className="grid gap-4 sm:grid-cols-[1fr_12rem]">
            <Field label="Title" hint={name ? undefined : 'Give it a title with letters in it.'}><Input value={title} required maxLength={60} onChange={(e) => setTitle(e.target.value)} /></Field>
            <Field label="Category">
              <Input value={category} maxLength={30} list="template-categories" onChange={(e) => setCategory(e.target.value)} />
              <datalist id="template-categories">{categories.map((c) => <option key={c} value={c} />)}</datalist>
            </Field>
          </div>
          <Field label="What is it for? (optional)"><Input value={description} placeholder="A shop with its database and a background worker" maxLength={400} onChange={(e) => setDescription(e.target.value)} /></Field>

          <section aria-label="What it deploys" className="text-sm">
            <span className="font-medium text-zinc-100">{plural(draft.services.length, 'service')}</span> <span className="break-words text-zinc-400">{draft.services.join(', ')}</span>
            <p className="mt-1 text-xs leading-relaxed text-zinc-500">
              {draft.domains.length > 0 ? `Whoever deploys it gives ${draft.domains.length === 1 ? 'a domain' : `${draft.domains.length} domains`} in place of ${draft.domains.join(', ')}.` : 'It has no domain, so it asks for none.'} Volumes and databases start empty.
            </p>
          </section>

          {secret.length > 0 && (
            <section aria-label="Passwords and keys">
              <h3 className="mb-1 text-sm font-medium text-zinc-100">Passwords and keys</h3>
              <p className="mb-2 text-xs leading-relaxed text-zinc-500">Their values are left out of the template, unless you pick <em>Keep this value</em>.</p>
              <ul className="divide-y divide-line rounded-xl border border-line">{secret.map(row)}</ul>
            </section>
          )}
          {plain.length > 0 && (
            <details open={plain.length <= 6} className="group rounded-xl border border-line">
              <summary className="flex cursor-pointer list-none items-center gap-2 px-3.5 py-2.5 text-sm text-zinc-300 hover:text-zinc-100">
                <Icon name="chevron" className="size-4 -rotate-90 text-zinc-500 transition-transform group-open:rotate-0" />
                {plural(plain.length, 'other variable')}
                <span className="text-xs text-zinc-500">copied with their values, which everyone here can read</span>
              </summary>
              <ul className="divide-y divide-line border-t border-line">{plain.map(row)}</ul>
            </details>
          )}
          {draft.notes.length > 0 && (
            <section aria-label="Not part of it" className="text-xs leading-relaxed text-zinc-400">
              <h3 className="mb-1 font-medium text-zinc-300">Not part of the template</h3>
              <ul className="list-disc space-y-0.5 pl-4">{draft.notes.map((n) => <li key={n}>{n}</li>)}</ul>
            </section>
          )}
        </Scroll>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex flex-wrap items-center justify-end gap-2">
          <span className="mr-auto text-xs text-zinc-500 max-sm:w-full">{askedFor ? `Asks for ${askedFor} when deployed` : 'Asks for nothing when deployed'}</span>
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!name}>{draft.replaces ? 'Update template' : 'Save template'}</Button>
        </div>
      </form>
    </Modal>
  )
}
