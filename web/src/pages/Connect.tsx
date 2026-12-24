import { useId, useRef, useState, type KeyboardEvent } from 'react'
import type { Service, SharedVariables } from '../api'
import { isStorage, privateHost } from '../cluster'
import { ServiceTile } from '../logos'
import { Button, Icon } from '../ui'
import { connectVars, urlVar } from './Database'
import { variablesOf } from './ServiceEditors'

// Referring to another service's variables without knowing the syntax: the
// value field suggests them, and Connect adds the usual one with a click.
// See docs/adr/0010-environments-and-variables.md.

const ref = (service: string, key: string) => `\${{${service}.${key}}}`

// offers lists what other services can refer to of one.
function offers(s: Service): { key: string; secret: boolean }[] {
  const { env, secrets } = variablesOf(s)
  return [
    ...Object.keys(env).sort().map((key) => ({ key, secret: false })),
    ...[...secrets].sort().map((key) => ({ key, secret: true })),
    { key: 'SLIPWAY_PRIVATE_HOST', secret: false },
    ...(s.domains[0] ? [{ key: 'SLIPWAY_PUBLIC_URL', secret: false }] : []),
  ]
}

// connection is what an app usually wants to reach a service: a database's
// URL, the address and keys of file storage, or an app's private address with
// its port.
function connection(s: Service): { key: string; value: string }[] {
  if (s.database) return connectVars(s.database.engine).map((key) => ({ key, value: ref(s.name, key) }))
  const port = s.domains[0]?.port ?? s.spec.health?.port ?? 80
  return [{ key: `${s.name.toUpperCase().replace(/-/g, '_')}_URL`, value: `http://${ref(s.name, 'SLIPWAY_PRIVATE_HOST')}${port === 80 ? '' : `:${port}`}` }]
}

// Offer is one line of the value field's list; o is unset for a shared one.
type Offer = { o?: Service; name: string; key: string; secret: boolean; text: string }

const anyRef = /\$\{\{\s*[\w.-]+\s*\}\}/g

// harmless says a value only points elsewhere, so it need not be hidden.
export const harmless = (value: string) => value.includes('${{') && /^(?:https?:\/\/)?(?::\d+)?(?:\/[\w./-]*)?$/.test(value.replace(anyRef, ''))

// ConnectList offers the other services of the environment, each with the
// variable that connects to it.
export function ConnectList({ others, values, saved, taken, onAdd }: {
  others: Service[]
  // values are what the service's variables hold now, to see what is
  // connected already; taken are their names.
  values: { key: string; value: string }[]
  taken: string[]
  // saved are the values already deployed: only those connect anything.
  saved: string[]
  onAdd: (vars: { key: string; value: string }[]) => void
}) {
  return (
    <ul className="grid gap-2 sm:grid-cols-2">
      {others.map((o) => {
        const c = connection(o)
        // By reference, or by its private address written out.
        const used = values.find((v) => new RegExp(`\\$\\{\\{\\s*${o.name}\\.`).test(v.value) || new RegExp(`(^|[/@])${privateHost(o).replace(/\./g, '\\.')}(?![\\w.-])`).test(v.value))
        // A second DATABASE_URL gets the service's name in front.
        const upper = o.name.toUpperCase().replace(/-/g, '_')
        const own = `${upper}_URL`
        const key = [c[0].key, own, ...Array.from({ length: 8 }, (_, i) => `${own}_${i + 2}`)].find((k) => !taken.includes(k)) ?? own
        // Those of file storage belong together, under one set of names.
        const vars = c.length === 1 ? [{ key, value: c[0].value }] : c.some((v) => taken.includes(v.key)) ? c.map((v) => ({ ...v, key: `${upper}_${v.key}` })) : c
        return (
          <li key={o.name} className="flex items-center gap-3 rounded-xl border border-line px-3 py-2.5">
            <ServiceTile service={o} size="sm" />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm font-medium text-zinc-200">{o.name}</span>
              <span className="block truncate font-mono text-xs text-zinc-500">{c.length > 1 ? 'Its address, bucket and keys' : used?.key ?? key}</span>
            </span>
            {used
              ? saved.includes(used.value)
                ? <span className="flex items-center gap-1 text-xs text-emerald-300"><Icon name="check" className="size-3.5" />Connected</span>
                : <span className="text-xs text-accent-strong">Deploy to connect</span>
              : <Button size="sm" aria-label={`Connect to ${o.name}`} onClick={() => onAdd(vars)}>Connect</Button>}
          </li>
        )
      })}
    </ul>
  )
}

// meaning says what a variable is where its name does not.
const meaning = (o: Service, key: string) => key === 'SLIPWAY_PRIVATE_HOST' ? 'private address' : key === 'SLIPWAY_PUBLIC_URL' ? 'public address'
  : o.database && key === urlVar(o.database.engine) ? isStorage(o) ? 'its address' : 'everything needed to connect' : ''

// ValueInput is a variable's value. Typing ${ lists what other services
// offer; the arrow keys and Enter pick one.
export function ValueInput({ value, onChange, others, shared, className, ...rest }: {
  value: string
  onChange: (v: string) => void
  others: Service[]
  shared?: SharedVariables
  className: string
  placeholder: string
  type: 'text' | 'password'
  'aria-label': string
}) {
  const input = useRef<HTMLInputElement>(null)
  const id = useId()
  // The text before the caret, while it may be the start of a reference.
  const [typed, setTyped] = useState<string | null>(null)
  const [at, setAt] = useState(0)
  // up opens the list above the field, when there is little room below.
  const [up, setUp] = useState(false)
  const look = () => {
    const el = input.current
    // A password field tells its caret too; only what is typed counts.
    const m = el && /\$\{{0,2}\s*([\w.-]*)$/.exec(el.value.slice(0, el.selectionStart ?? el.value.length))
    setTyped(m ? m[1].toLowerCase() : null)
    setAt(0)
    if (el && m) {
      const r = el.getBoundingClientRect()
      setUp(window.innerHeight - r.bottom < 330 && r.top > 330)
    }
  }
  const all: Offer[] = typed === null ? [] : [
    ...others.flatMap((o) => offers(o).map((v) => ({ o, ...v, name: o.name, text: `${o.name}.${v.key}` }))),
    ...[...Object.keys(shared?.env ?? {}).map((key) => ({ key, secret: false })), ...(shared?.secret_keys ?? []).map((key) => ({ key, secret: true }))]
      .map((v) => ({ ...v, name: 'shared', text: `shared.${v.key}` })),
  ]
  const found = all.filter((v) => v.text.toLowerCase().includes(typed ?? ''))
    // The one to connect with comes first.
    .sort((a, b) => Number(/_URL$/.test(b.key) && !!b.o?.database) - Number(/_URL$/.test(a.key) && !!a.o?.database)).slice(0, 50)
  const open = found.length > 0
  const pick = (i: number) => {
    const el = input.current
    if (!el || !found[i]) return
    const caret = el.selectionStart ?? el.value.length
    const before = el.value.slice(0, caret).replace(/\$\{{0,2}\s*[\w.-]*$/, '') + ref(found[i].name, found[i].key)
    onChange(before + el.value.slice(caret).replace(/^\s*\}{1,2}/, ''))
    setTyped(null)
    requestAnimationFrame(() => { el.focus(); el.setSelectionRange(before.length, before.length) })
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (!open) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const next = (at + (e.key === 'ArrowDown' ? 1 : found.length - 1)) % found.length
      setAt(next)
      document.getElementById(`${id}-${next}`)?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' || e.key === 'Tab') pick(at)
    else if (e.key === 'Escape') setTyped(null)
    else return
    e.preventDefault()
    e.stopPropagation()
  }
  return (
    <span className={`relative flex min-w-0 flex-1 max-sm:basis-[80%] ${className.match(/max-sm:\S+/g)?.join(' ') ?? ''}`}>
      <input ref={input} {...rest} value={value} autoComplete="off" spellCheck={false} role="combobox" aria-expanded={open} aria-controls={id}
        aria-autocomplete="list" aria-activedescendant={open ? `${id}-${at}` : undefined}
        onChange={(e) => { onChange(e.target.value); look() }} onKeyDown={onKeyDown} onBlur={() => setTyped(null)}
        className={`${className.replace(/max-sm:\S+/g, '')} w-full scroll-mb-36 scroll-mt-10`} onFocus={(e) => e.target.scrollIntoView({ block: 'nearest' })} />
      {open && (
        <ul id={id} role="listbox" aria-label="Variables of other services" className={`pop-in absolute left-0 z-20 max-h-60 w-full min-w-72 overflow-auto rounded-xl border border-line-strong bg-panel p-1 shadow-2xl shadow-black/50 max-sm:min-w-0 ${up ? 'bottom-full mb-1' : 'top-full mt-1'}`}>
          {found.map((v, i) => (
            <li key={v.text} id={`${id}-${i}`} role="option" aria-selected={i === at}
              onMouseDown={(e) => { e.preventDefault(); pick(i) }} onMouseMove={() => i !== at && setAt(i)}
              className={`flex cursor-pointer items-center gap-2.5 rounded-lg px-2 py-1.5 text-xs ${i === at ? 'bg-hover' : ''}`}>
              {v.o ? <ServiceTile service={v.o} size="sm" /> : <span className="grid size-7 shrink-0 place-items-center rounded-md bg-raised text-zinc-400 ring-1 ring-line"><Icon name="key" className="size-4" /></span>}
              <span className="min-w-0 flex-1">
                <span className="block truncate text-zinc-100"><span className="font-medium">{v.o ? v.name : 'Shared'}</span>{v.o && meaning(v.o, v.key) && <span className="text-zinc-400"> · {meaning(v.o, v.key)}</span>}</span>
                <span className="block truncate font-mono text-zinc-500">{v.key}</span>
              </span>
              {v.secret && <Icon name="lock" className="size-3 text-amber-300/80" />}
            </li>
          ))}
        </ul>
      )}
    </span>
  )
}
