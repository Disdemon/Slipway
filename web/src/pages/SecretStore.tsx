import { useState, type FormEvent, type ReactNode } from 'react'
import { api, type SecretStore, type SharedVariables } from '../api'
import { plural } from '../cluster'
import { Button, Confirm, ErrorNote, Field, Icon, Input, Menu, MenuItem, Modal, MenuRule, Time, toast } from '../ui'

// The outside secret store an environment's shared secrets come from. See
// docs/adr/0108-outside-secret-stores.md.

const US = 'https://app.infisical.com'
const EU = 'https://eu.infisical.com'

// about says what is different about a secret of the store.
function about({ name, why }: { name: string; why: string }, used: string[]): string {
  if (why === 'gone') return `is no longer in Infisical. ${list(used) || 'Your app'} still ${used.length > 1 ? 'use' : 'uses'} the last value. Add it there again, or take it out of the service’s variables.`
  if (why === 'set_here') return 'is in Infisical too, but the value set in Slipway is the one in use.'
  if (why === 'value') return 'was left out: its value is not text.'
  if (name.startsWith('SLIPWAY_')) return 'was left out: names that start with SLIPWAY_ are Slipway’s own.'
  const better = name.replace(/[^A-Za-z0-9]+/g, '_').replace(/^(\d)/, '_$1').toUpperCase()
  return `was left out: a variable’s name has only letters, digits and underscores. Rename it in Infisical, to ${better} for example.`
}
const list = (names: string[]) => (names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names.at(-1)}`)

export function StoreStrip({ store, usedBy, project, env, sync, admin, onChange, onEdit }: {
  store: SecretStore
  usedBy: Record<string, string[]>
  project: string
  env: string
  sync: boolean
  admin: boolean
  onChange: () => void
  onEdit: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const notes = store.left_out ?? []
  const there = store.names.length - notes.filter((l) => l.why === 'gone').length
  const idle = there > 0 && !store.names.some((k) => usedBy[k]?.length)
  const read = async () => {
    setBusy(true)
    try {
      const v = await api.syncSecretStore(project, env)
      toast(['The secrets are up to date', ...(v.notes ?? [])].join('. '))
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
    onChange()
  }
  return (
    <section aria-label="Secret store" className="mx-5 mt-4 rounded-xl border border-line bg-canvas/50 px-4 py-3 text-sm">
      <div className="flex items-center gap-x-3 gap-y-2 max-sm:flex-wrap">
        <Icon name={store.error ? 'alert' : 'lock'} className={`size-4 shrink-0 ${store.error ? 'text-amber-300' : 'text-emerald-300'}`} />
        <div className="min-w-0 flex-1">
          <p className="font-medium text-zinc-100">{store.error ? 'Infisical cannot be read right now' : `${plural(there, 'secret')} from Infisical`}</p>
          <p className="truncate text-xs text-zinc-500" title={`${store.address}, environment ${store.environment}, folder ${store.path}`}>
            Environment {store.environment}{store.path !== '/' && <>, folder {store.path}</>} · last read <Time iso={store.synced_at} />
          </p>
        </div>
        <span className="flex shrink-0 items-center gap-1 max-sm:basis-full max-sm:pl-7">
          {sync && <Button size="sm" busy={busy} onClick={read}>Sync now</Button>}
          <Menu align="right" button={(open) => (
            <Button size="sm" variant="ghost" aria-label="More about the secret store" aria-expanded={open}><Icon name="dots" /></Button>
          )}>
            <MenuItem onClick={() => window.open(store.address, '_blank', 'noopener')}><Icon name="external" className="text-zinc-500" />Open Infisical</MenuItem>
            {admin && <><MenuItem onClick={onEdit}><Icon name="settings" className="text-zinc-500" />Change the connection</MenuItem>
              <MenuRule />
              <MenuItem onClick={() => setLeaving(true)}><Icon name="x" className="text-zinc-500" />Disconnect</MenuItem></>}
          </Menu>
        </span>
      </div>
      {store.error && (
        <p className="mt-2 border-t border-line pt-2 text-xs text-zinc-300">
          Your services keep the values they have, and Slipway tries again by itself. <span className="text-zinc-500">The last try, <Time iso={store.tried_at} />: {store.error.replace(/\.$/, '')}.</span>
        </p>
      )}
      {notes.length > 0 && (
        <ul className="mt-2 space-y-0.5 border-t border-line pt-2 text-xs text-zinc-500">
          {notes.map((l) => (
            <li key={l.name}><span className="font-mono text-zinc-300">{l.name}</span> {about(l, usedBy[l.name] ?? [])}</li>
          ))}
        </ul>
      )}
      {idle && <p className="mt-2 border-t border-line pt-2 text-xs text-zinc-400">No service uses one yet. Open a service, then <b className="font-medium text-zinc-200">Variables</b>, and choose <b className="font-medium text-zinc-200">Use</b>.</p>}
      {leaving && (
        <Confirm title="Disconnect Infisical?" confirm="Disconnect"
          body={`Nothing restarts. The ${plural(store.names.length, 'secret')} stay here with the values they have now, and from then on you change them in Slipway.`}
          onConfirm={async () => { await api.removeSecretStore(project, env); toast('Disconnected. The secrets stay.'); onChange() }} onClose={() => setLeaving(false)} />
      )}
    </section>
  )
}

export function ConnectStore({ project, env, store, onDone, onClose }: {
  project: string
  env: string
  // store is the one there is, to change it.
  store?: SecretStore
  onDone: (v: SharedVariables) => void
  onClose: () => void
}) {
  const [where, setWhere] = useState(!store || store.address === US ? US : store.address === EU ? EU : '')
  const [own, setOwn] = useState(where || !store ? '' : store.address)
  const [f, setF] = useState({ project_id: store?.project_id ?? '', environment: store?.environment ?? (env === 'production' ? 'prod' : env), path: store?.path ?? '/', client_id: store?.client_id ?? '', client_secret: '' })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const address = (where || own).trim()
  const same = !!store && address === store.address && f.client_id.trim() === store.client_id
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => setF({ ...f, [k]: e.target.value })
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onDone(await api.setSecretStore(project, env, { address, ...f }))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal wide title={store ? 'Change the connection' : 'Connect Infisical'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-5">
        {!store && (
          <p className="text-sm text-zinc-400">
            Keep your passwords and keys in Infisical, and Slipway fetches them for {env}. When one changes there, the services that use it get the new value within five minutes, without waiting for a review here. The old version runs until the new one answers. Connecting changes nothing that runs.
          </p>
        )}
        <fieldset>
          <legend className="mb-1.5 text-xs font-medium text-zinc-300">Where is your Infisical?</legend>
          <div className="flex flex-wrap gap-x-5 gap-y-2 text-sm text-zinc-300">
            {([[US, 'Infisical Cloud, US'], [EU, 'Infisical Cloud, EU'], ['', 'My own server']] as const).map(([at, label]) => (
              <label key={label} className="flex cursor-pointer items-center gap-2"><input type="radio" name="where" checked={where === at} onChange={() => setWhere(at)} className="accent-accent" />{label}</label>
            ))}
          </div>
          {!where && <Input aria-label="Address of your Infisical" className="mt-2.5" mono value={own} onChange={(e) => setOwn(e.target.value)} placeholder="https://infisical.example.com" required />}
        </fieldset>
        <Part title="What to fetch">
          <Field label="Project ID" hint="In Infisical, open the project and then its settings."><Input mono value={f.project_id} onChange={set('project_id')} required data-autofocus={store ? undefined : ''} /></Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Environment" hint="Its slug in Infisical, such as prod or staging."><Input mono value={f.environment} onChange={set('environment')} required /></Field>
            <Field label="Folder" hint="/ is the top level. Folders inside the one you give are not read."><Input mono value={f.path} onChange={set('path')} /></Field>
          </div>
        </Part>
        <Part title="Sign in as">
          <ol className="list-decimal space-y-1 pl-4 text-xs text-zinc-400 marker:text-zinc-600">
            <li>In Infisical, make a <b className="font-medium text-zinc-200">machine identity</b> and keep Universal Auth on. It shows the client ID.</li>
            <li>Give it a <b className="font-medium text-zinc-200">client secret</b>.</li>
            <li>Add it to the project as <b className="font-medium text-zinc-200">Viewer</b>, which may read every environment, or with a role of your own that reads only this one.</li>
          </ol>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Client ID"><Input mono value={f.client_id} onChange={set('client_id')} required autoComplete="off" /></Field>
            <Field label="Client secret"><Input mono type="password" value={f.client_secret} onChange={set('client_secret')} required={!same} autoComplete="new-password" placeholder={same ? 'empty keeps the current one' : ''} /></Field>
          </div>
        </Part>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex items-center justify-end gap-2">
          <span className="mr-auto text-xs text-zinc-500">Slipway only reads. It changes nothing in Infisical.</span>
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy}>{store ? 'Save' : 'Connect'}</Button>
        </div>
      </form>
    </Modal>
  )
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-3 border-t border-line pt-4">
      <h3 className="text-sm font-medium text-zinc-100">{title}</h3>
      {children}
    </section>
  )
}
