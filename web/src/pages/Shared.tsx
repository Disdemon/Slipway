import { Fragment, useState, type FormEvent } from 'react'
import { api, type EnvChange, type Service, type SharedVariables } from '../api'
import { plural } from '../cluster'
import { pastedEnv, type EnvLine } from '../dotenv'
import { useUnsaved } from '../drafts'
import { stagedShared, waits } from '../held'
import { useResource } from '../live'
import { useCan } from '../me'
import { projectPath } from '../router'
import { Button, Card, Code, Confirm, ErrorNote, Field, Icon, Input, toast, toastNote, Switch } from '../ui'
import { harmless, looksSecret } from '../variables'
import { ValueInput } from './Connect'
import { ConnectStore, StoreStrip } from './SecretStore'

// The variables of an environment that its services can refer to as
// ${{shared.NAME}}. See docs/adr/0063-shared-variables.md.

type Row = { key: string; value: string; secret: boolean }

const rowsOf = (v: SharedVariables): Row[] => [
  ...Object.entries(v.env ?? {}).map(([key, value]) => ({ key, value, secret: false })),
  ...(v.secret_keys ?? []).map((key) => ({ key, value: '', secret: true })),
].sort((a, b) => a.key.localeCompare(b.key))

const names = (list: string[]) => (list.length < 2 ? list.join('') : `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`)

export function SharedCard({ project, env, services }: { project: string; env: string; services: Service[] }) {
  const res = useResource(['shared', project, env], () => api.shared(project, env))
  const deploy = useCan('developer')
  const admin = useCan('admin')
  const [connecting, setConnecting] = useState(false)
  // The variable being edited; '' is a new one.
  const [editing, setEditing] = useState<string | null>(null)
  const [removing, setRemoving] = useState<Row | null>(null)
  const [switching, setSwitching] = useState<Row | null>(null)
  // As they will be, with the changes that wait.
  const v = res.data && stagedShared(res.data)
  const rows = v ? rowsOf(v) : []
  const store = res.data?.store
  const theirs = new Set(store?.names)
  const left = Object.fromEntries((store?.left_out ?? []).map((l) => [l.name, l.why]))
  const used = (key: string) => v?.used_by?.[key] ?? []
  const without = (r: Row): EnvChange => ({ [r.secret ? 'secrets' : 'change_env']: { [r.key]: null } })
  const save = async (change: EnvChange, done: string) => {
    const out = await api.setShared(project, env, change)
    toast([out.held ? `${done}, not deployed yet` : done, ...(out.notes ?? [])].join('. '))
    setEditing(null)
    res.reload()
  }
  return (
    <Card title="Shared variables" actions={deploy && v && editing === null && (
      <>
        {admin && !store && <Button size="sm" variant="ghost" onClick={() => setConnecting(true)}>Connect Infisical</Button>}
        <Button size="sm" onClick={() => setEditing('')}><Icon name="plus" className="size-3.5" /> New shared variable</Button>
      </>
    )}>
      <p className="px-5 pt-4 text-sm text-zinc-500">
        Set a value once and use it in any service of {env}. A service gets only the ones it asks for, in its Variables tab.
      </p>
      {res.error && <div className="px-5 pt-4"><ErrorNote>{res.error}</ErrorNote></div>}
      {store && <StoreStrip store={store} usedBy={res.data?.used_by ?? {}} project={project} env={env} sync={deploy} admin={admin} onChange={res.reload} onEdit={() => setConnecting(true)} />}
      {v && editing === '' && (
        <div className="px-5 pt-4"><SharedForm at={projectPath(project, env, '/settings')} review={!!v.review_changes} services={services} taken={rows.map((r) => r.key)} used={[]} onSave={save} onClose={() => setEditing(null)} /></div>
      )}
      <ul className="mt-4 divide-y divide-line border-t border-line empty:hidden">
        {rows.map((r) => (editing === r.key && v ? (
          <li key={r.key} className="px-5 py-4"><SharedForm at={projectPath(project, env, '/settings')} review={!!v.review_changes} row={r} services={services} taken={[]} used={used(r.key)} onSave={save} onClose={() => setEditing(null)} /></li>
        ) : (
          <li key={r.key} title={v && waits(v, `variable:${r.key}`) ? 'Saved, not deployed yet' : undefined}
            className={`flex items-center gap-x-3 gap-y-1 px-5 py-2.5 text-sm max-sm:flex-wrap ${v && waits(v, `variable:${r.key}`) ? 'shadow-[inset_2px_0_0_var(--color-accent)]' : ''}`}>
            <span className="flex min-w-0 flex-1 flex-col gap-0.5">
              <span className="flex items-center gap-1.5 font-mono text-xs text-zinc-100">
                <span className="truncate">{r.key}</span>
                {r.secret && <Icon name="lock" className="size-3 text-amber-300/80" />}
              </span>
              <span className={`truncate font-mono text-xs text-zinc-500 ${r.secret ? 'tracking-widest' : ''}`} title={r.secret ? 'Secret: never shown again' : r.value}>{r.secret ? '••••••••' : r.value || 'empty'}</span>
            </span>
            <span className="shrink-0 text-xs text-zinc-500 max-sm:order-last max-sm:basis-full">{used(r.key).length ? `Used by ${names(used(r.key))}` : 'Not used yet'}</span>
            {theirs.has(r.key) ? (
              <span className="shrink-0 text-xs text-zinc-500" title={left[r.key] === 'gone' ? undefined : 'Change it in Infisical'}>
                {left[r.key] === 'gone' ? <span className="text-amber-300">Gone from Infisical</span> : 'From Infisical'}
              </span>
            ) : deploy && (
              <span className="flex shrink-0 gap-1">
                {left[r.key] === 'set_here' && <Button size="sm" variant="ghost" disabled={editing !== null} onClick={() => setSwitching(r)}>Use Infisical’s value</Button>}
                <Button size="sm" variant="ghost" aria-label={`Change ${r.key}`} disabled={editing !== null} onClick={() => setEditing(r.key)}>Change</Button>
                <Button size="sm" variant="ghost" aria-label={`Remove ${r.key}`} disabled={editing !== null}
                  onClick={() => (used(r.key).length ? toastNote(`${names(used(r.key))} still ${used(r.key).length === 1 ? 'uses' : 'use'} ${r.key}. Take it out of the service’s Variables tab first.`) : setRemoving(r))}>Remove</Button>
              </span>
            )}
          </li>
        )))}
      </ul>
      {v && rows.length === 0 && editing === null && (
        <p className="border-t border-line px-5 py-5 text-center text-sm text-zinc-500">None yet. An API key that several services need is a good first one.</p>
      )}
      {connecting && (
        <ConnectStore project={project} env={env} store={store ?? undefined} onClose={() => setConnecting(false)}
          onDone={(out) => {
            setConnecting(false)
            toast([`Connected: ${plural(out.store?.names.length ?? 0, 'secret')} from Infisical`, ...(out.notes ?? [])].join('. '))
            res.reload()
          }} />
      )}
      {switching && v && (
        <Confirm title={`Use Infisical’s value of ${switching.key}?`} confirm="Use Infisical’s value"
          body={`The value set here is removed and cannot be brought back. ${used(switching.key).length && !v.review_changes ? `${names(used(switching.key))} ${used(switching.key).length === 1 ? 'restarts' : 'restart'} if the two differ.` : ''}`}
          onConfirm={() => save(without(switching), `${switching.key} comes from Infisical`)} onClose={() => setSwitching(null)} />
      )}
      {removing && v && (
        <Confirm title={`Remove ${removing.key}?`} danger confirm={`Remove ${removing.key}`} body="No service uses it, so nothing restarts. Its value cannot be brought back."
          onConfirm={() => save(without(removing), `Removed ${removing.key}`)} onClose={() => setRemoving(null)} />
      )}
    </Card>
  )
}

// SharedForm adds a shared variable, or gives one a new value.
function SharedForm({ at, review, row, services, taken, used, onSave, onClose }: {
  // at is the page the form is on.
  at: string
  // review is true when saving waits for review.
  review: boolean
  row?: Row
  services: Service[]
  taken: string[]
  used: string[]
  onSave: (change: EnvChange, done: string) => Promise<void>
  onClose: () => void
}) {
  const [key, setKey] = useState(row?.key ?? '')
  const [value, setValue] = useState(row?.value ?? '')
  // Names of credentials are secrets, until someone says otherwise.
  const [marked, setSecret] = useState<boolean | undefined>(row?.secret)
  const secret = marked ?? /(_|^)(KEY|TOKEN|SECRET|PASSWORD|PASS|PRIVATE)(_|$)/i.test(key)
  // more are the others of a .env file that was pasted as the name.
  const [more, setMore] = useState<EnvLine[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useUnsaved(row ? value !== row.value : !!(key || value), { at, what: 'a shared variable' })
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) return setError('A name is letters, digits and underscores, and does not start with a digit.')
    const there = [key, ...more.map((m) => m.key)].filter((k) => taken.includes(k))
    if (there.length) return setError(`${there.join(', ')} ${there.length === 1 ? 'exists' : 'exist'} already. Change ${there.length === 1 ? 'that one' : 'those'} instead.`)
    if (secret && !value) return setError('Give the secret a value.')
    setBusy(true)
    setError('')
    try {
      const all = [{ key, value, secret }, ...more.map((m) => ({ ...m, secret: looksSecret(m.key) && !harmless(m.value) && !!m.value }))]
      const of = (hidden: boolean) => all.some((v) => v.secret === hidden) ? Object.fromEntries(all.filter((v) => v.secret === hidden).map((v) => [v.key, v.value])) : undefined
      await onSave({ change_env: of(false), secrets: of(true) }, more.length ? `Saved ${plural(all.length, 'variable')}` : `Saved ${key}`)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} aria-label={row ? `Change ${row.key}` : 'New shared variable'} className="space-y-3 rounded-xl border border-line-strong bg-canvas/50 p-4">
      <div className="grid gap-3 sm:grid-cols-[2fr_3fr]">
        <Field label="Name"><Input mono value={key} readOnly={!!row} autoFocus={!row} placeholder="STRIPE_KEY" onChange={(e) => setKey(e.target.value.replace(/\s/g, ''))}
          onPaste={(e) => {
            const [first, ...others] = pastedEnv(e.clipboardData.getData('text'))
            if (!first || row) return
            e.preventDefault()
            setKey(first.key)
            setValue(first.value)
            setMore(others)
          }} /></Field>
        <Field label={row?.secret ? 'New value' : 'Value'}>
          <span className="flex">
            <ValueInput aria-label="Value" value={value} onChange={setValue} others={services} type={secret ? 'password' : 'text'} placeholder={row?.secret ? 'replaces the stored one' : 'value'}
              className="h-9 rounded-lg border border-line bg-canvas px-3 font-mono text-xs text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none" />
          </span>
        </Field>
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        {row ? (
          <span className="text-xs text-zinc-500">{used.length ? `${review ? 'Deploying it' : 'Saving'} restarts ${names(used)}.` : 'No service uses it yet.'}</span>
        ) : (
          <label className="flex cursor-pointer items-center gap-2 text-sm text-zinc-300">
            <Switch checked={secret} onChange={(e) => setSecret(e.target.checked)}  />
            Secret <span className="text-xs text-zinc-500">hidden once saved</span>
          </label>
        )}
        <span className="ml-auto flex gap-2">
          <Button size="sm" variant="ghost" onClick={onClose}>Cancel</Button>
          <Button size="sm" variant="accent" type="submit" busy={busy} disabled={!key || (!!row && value === row.value)}>{used.length && !review ? 'Save and deploy' : 'Save'}</Button>
        </span>
      </div>
      {more.length > 0 && (
        <p className="text-xs text-zinc-400 [overflow-wrap:anywhere]">
          Also saves {more.map((m, i) => <Fragment key={m.key}>{i > 0 && ', '}<Code>{m.key}</Code></Fragment>)} from what you pasted. <button type="button" onClick={() => setMore([])} className="text-accent-strong underline-offset-2 hover:underline">Only the first</button>
        </p>
      )}
      {error && <ErrorNote>{error}</ErrorNote>}
    </form>
  )
}

// SharedList offers the shared variables a service does not use yet.
export function SharedList({ service, shared, values, taken, onAdd }: {
  service: string
  shared: SharedVariables
  values: string[]
  // taken are the names the service's variables have already.
  taken: string[]
  onAdd: (key: string, value: string) => void
}) {
  return (
    <ul className="divide-y divide-line rounded-xl border border-line">
      {rowsOf(stagedShared(shared)).map((r) => {
        // A secret's value is not known here, but slipd knows what it refers to.
        const has = (taken.includes(r.key) && !!shared.used_by?.[r.key]?.includes(service)) || values.some((v) => new RegExp(`\\$\\{\\{\\s*shared\\.${r.key}\\s*\\}\\}`).test(v))
        return (
          <li key={r.key} className="flex items-center gap-3 px-3.5 py-2">
            <Icon name={r.secret ? 'lock' : 'key'} className={`size-3.5 shrink-0 ${r.secret ? 'text-amber-300/80' : 'text-zinc-500'}`} />
            <span className="min-w-0 flex-1 truncate font-mono text-xs"><span className="text-zinc-200">{r.key}</span>{!r.secret && <span className="ml-3 text-zinc-500">{r.value}</span>}</span>
            {has ? <span className="flex items-center gap-1 text-xs text-zinc-400"><Icon name="check" className="size-3.5 text-emerald-300" />Added</span>
              : taken.includes(r.key) ? <span className="text-xs text-zinc-500">It has its own <Code>{r.key}</Code></span>
              : <Button size="sm" aria-label={`Use ${r.key}`} onClick={() => onAdd(r.key, `\${{shared.${r.key}}}`)}>Use</Button>}
          </li>
        )
      })}
    </ul>
  )
}
