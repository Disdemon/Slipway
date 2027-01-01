import { useState, type FormEvent } from 'react'
import { api, type TemplateCatalogue } from '../api'
import { useResource } from '../live'
import { Button, Card, Confirm, ErrorNote, Icon, Input, Pill, Time } from '../ui'

// Template catalogues: where community templates come from (ADR-038).
// DokForge fetches each one every hour and keeps the last copy that loaded.

// isTestedList is the one with the apps DokForge tests, which are built in too
// (ADR-123).
const isTestedList = (c: TemplateCatalogue) => c.builtin && c.id === 'dokforge-tested'

export function CataloguesCard() {
  const list = useResource(['catalogues'], api.catalogues)
  const [remove, setRemove] = useState<TemplateCatalogue | null>(null)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')

  const act = async (key: string, f: () => Promise<unknown>) => {
    setBusy(key)
    setError('')
    try {
      await f()
      list.reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy('')
  }

  return (
    <Card
      title={<span className="flex items-center gap-2"><Icon name="layers" className="size-4 text-zinc-400" />Template catalogues</span>}
      actions={<Button variant="ghost" size="sm" busy={busy === 'all'} onClick={() => act('all', () => api.refreshCatalogues())}><Icon name="refresh" /> Refresh now</Button>}>
      <div className="space-y-4 px-5 py-4">
        <p className="text-sm leading-relaxed text-zinc-400">
          New versions of the apps in the Marketplace arrive here, without an upgrade. DokForge fetches each catalogue every hour, and
          keeps the last copy that loaded if a fetch fails. Apps you already run are offered the update and never change by themselves.
          Anyone who can deploy apps can deploy community ones, after a warning.
        </p>
        {(list.error || error) && <ErrorNote>{list.error || error}</ErrorNote>}
        {(list.data ?? []).length > 0 && (
          <ul className="divide-y divide-line rounded-lg border border-line">
            {list.data!.map((c) => (
              <li key={c.id} className="space-y-1.5 px-3 py-2.5 text-sm">
                <div className="flex items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 text-zinc-100">
                      <span className="truncate">{c.title}</span>
                      {c.builtin && <Pill>DokForge</Pill>}
                      {!c.enabled && <Pill>Off</Pill>}
                      {c.token_set && <Pill><Icon name="lock" className="size-3" />token</Pill>}
                    </div>
                    <div className="truncate font-mono text-xs text-zinc-500" title={c.url}>{c.url}</div>
                  </div>
                  <div className="flex shrink-0 items-center gap-1">
                    {c.enabled && <Button variant="ghost" size="sm" busy={busy === 'r' + c.id} onClick={() => act('r' + c.id, () => api.refreshCatalogues(c.id))}>Refresh</Button>}
                    <Button variant="ghost" size="sm" busy={busy === 't' + c.id} onClick={() => act('t' + c.id, () => api.updateCatalogue(c.id, { enabled: !c.enabled }))}>
                      {c.enabled ? 'Turn off' : 'Turn on'}
                    </Button>
                    {!c.builtin && <Button variant="ghost" size="sm" onClick={() => setRemove(c)}>Remove</Button>}
                  </div>
                </div>
                {!c.enabled && isTestedList(c) && <div className="text-xs text-zinc-500">You have the versions that came with this DokForge.</div>}
                {c.enabled && (
                  <div className="text-xs text-zinc-500">
                    {c.fetched_at ? <>{c.templates} templates · fetched <Time iso={c.fetched_at} /></> : 'Not fetched yet'}
                    {(c.skipped ?? []).length > 0 && <> · {c.skipped!.length} left out</>}
                  </div>
                )}
                {c.enabled && c.error && (
                  <div className="rounded-md border border-amber-500/25 bg-amber-500/10 px-2 py-1.5 text-xs text-amber-200">
                    Last fetch <Time iso={c.checked_at} /> failed: {c.error}{c.fetched_at ? ' The last copy that loaded is still used.' : isTestedList(c) && ' You have the versions that came with this DokForge.'}
                  </div>
                )}
                {(c.skipped ?? []).length > 0 && (
                  <details className="text-xs text-zinc-500">
                    <summary className="cursor-pointer">Templates left out</summary>
                    <ul className="mt-1 space-y-0.5 font-mono">{c.skipped!.map((s) => <li key={s}>{s}</li>)}</ul>
                  </details>
                )}
              </li>
            ))}
          </ul>
        )}
        <AddCatalogueForm onAdded={list.reload} />
      </div>
      {remove && (
        <Confirm
          title={`Remove ${remove.title}?`}
          body="Its apps leave the Marketplace. Apps already deployed from them stay as they are."
          confirm="Remove"
          danger
          onConfirm={async () => {
            await api.removeCatalogue(remove.id)
            list.reload()
          }}
          onClose={() => setRemove(null)}
        />
      )}
    </Card>
  )
}

function AddCatalogueForm({ onAdded }: { onAdded: () => void }) {
  const [url, setUrl] = useState('')
  const [title, setTitle] = useState('')
  const [id, setId] = useState('')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // The name defaults to one made from the title.
  const name = id || title.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32).replace(/-+$/, '')

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const added = await api.addCatalogue({ id: name, title: title.trim(), url: url.trim(), token: token.trim() || undefined })
      setUrl('')
      setTitle('')
      setId('')
      setToken('')
      onAdded()
      if (added.error) setError(`Added, but the first fetch failed: ${added.error}`)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  return (
    <form onSubmit={submit} className="space-y-3 rounded-lg border border-line bg-canvas/60 p-3">
      <div className="text-xs font-medium text-zinc-300">Add a catalogue</div>
      <Input mono value={url} onChange={(e) => setUrl(e.target.value)} required aria-label="Catalogue URL"
        placeholder="https://example.com/catalogue/index.json" />
      <div className="flex flex-wrap gap-2">
        <Input value={title} onChange={(e) => setTitle(e.target.value)} required aria-label="Title" placeholder="Title, such as Acme apps" className="min-w-0 flex-1" />
        <Input mono value={id || name} onChange={(e) => setId(e.target.value.toLowerCase())} aria-label="Name" placeholder="name" className="w-40" />
      </div>
      <div className="flex flex-wrap gap-2">
        <Input type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="off" aria-label="Token"
          placeholder="Bearer token, for a private catalogue (optional)" className="min-w-0 flex-1" />
        <Button type="submit" variant="primary" busy={busy} disabled={!url.trim() || !title.trim()}>Add</Button>
      </div>
      <p className="text-xs text-zinc-500">
        A catalogue is an index.json made by <code className="font-mono">go run ./catalogue/cmd/build-index</code> from folders of templates.
        Only add catalogues you trust: their templates run whatever images they name.
      </p>
      {error && <ErrorNote>{error}</ErrorNote>}
    </form>
  )
}
