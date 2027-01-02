import { useEffect, useState, type FormEvent } from 'react'
import { api, type Service } from '../api'
import { isStorage } from '../cluster'
import { useResource } from '../live'
import { navigate, servicePath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Modal, toast } from '../ui'

const nameRe = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/

// Duplicate makes a new service with the settings of s, and opens it.
export function Duplicate({ s, onClose }: { s: Service; onClose: () => void }) {
  const others = useResource(['services'], () => api.services())
  const taken = (others.data ?? []).filter((o) => o.project === s.project && o.environment === s.environment).map((o) => o.name)
  const base = s.name.slice(0, 54).replace(/-+$/, '')
  const free = ['-copy', ...Array.from({ length: 20 }, (_, i) => `-copy-${i + 2}`)].map((x) => base + x).find((n) => !taken.includes(n)) ?? ''
  // What was typed; until then, the first free name.
  const [typed, setTyped] = useState<string | null>(null)
  const name = typed ?? free
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notes, setNotes] = useState<string[] | null>(null)
  const show = () => {
    onClose()
    navigate(servicePath(s.project, s.environment, name), { keepScroll: true })
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!nameRe.test(name)) return setError('A name is lowercase letters, digits and dashes.')
    if (taken.includes(name)) return setError(`${s.environment} has a service named ${name} already.`)
    setBusy(true)
    setError('')
    try {
      const out = await api.duplicate(s.project, s.environment, s.name, name)
      if (out.notes?.length) setNotes(out.notes)
      else {
        toast(`Made ${name}`)
        show()
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }
  if (notes) {
    return (
      <Modal title={`${name} is on its way`} onClose={show}>
        <div className="space-y-4">
          <ul className="space-y-2 text-sm text-zinc-300">
            {notes.map((n) => <li key={n} className="flex gap-2.5"><span aria-hidden className="mt-2 size-1 shrink-0 rounded-full bg-zinc-500" />{n[0].toUpperCase() + n.slice(1)}.</li>)}
          </ul>
          <div className="flex justify-end"><Button variant="accent" onClick={show}>Open {name}</Button></div>
        </div>
      </Modal>
    )
  }
  const kept = [
    s.database ? isStorage(s) ? 'its files. The new storage starts empty, with its own keys' : 'its data. The new database starts empty, with its own passwords' : s.spec.volumes?.length ? 'its files: volumes start empty' : '',
    s.domains.length ? 'its domains' : '',
    s.spec.ports?.length ? 'ports open on the server' : '',
    s.database ? '' : 'cron jobs',
  ].filter(Boolean)
  return (
    <Modal title={`Duplicate ${s.name}`} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        <Field label="Name of the new service"><Input mono value={name} autoFocus onFocus={(e) => e.target.select()} onChange={(e) => setTyped(e.target.value.toLowerCase())} /></Field>
        <div className="space-y-2 rounded-xl border border-line px-4 py-3 text-sm text-zinc-300">
          <p className="flex gap-2.5"><Icon name="check" className="mt-0.5 size-4 shrink-0 text-emerald-300" />Copied: {s.database ? 'its version, settings and limits' : s.git ? 'where its code comes from, its settings, variables and secrets' : 'its image, settings, variables and secrets'}</p>
          <p className="flex gap-2.5"><Icon name="minus" className="mt-0.5 size-4 shrink-0 text-zinc-500" />Not copied: {kept.join('; ')}</p>
          <p className="flex gap-2.5"><Icon name="rocket" className="mt-0.5 size-4 shrink-0 text-zinc-500" />It starts running right away.</p>
        </div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!name}>Duplicate</Button>
        </div>
      </form>
    </Modal>
  )
}

// DuplicateHost opens Duplicate for the palette, which closes as it asks.
export function DuplicateHost() {
  const [s, setS] = useState<Service | null>(null)
  useEffect(() => {
    const on = (e: Event) => setS((e as CustomEvent<Service>).detail)
    window.addEventListener('dokforge:duplicate', on)
    return () => window.removeEventListener('dokforge:duplicate', on)
  }, [])
  return s && <Duplicate s={s} onClose={() => setS(null)} />
}
