import { useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { api, PRODUCTION, type Node, type Service } from '../api'
import { bytes, percent } from '../charts'
import { plural, publicAddress, rank, references } from '../cluster'
import { add, idOf, panelsOf, setHome, usual } from '../home'
import { ServiceTile } from '../logos'
import { useCan } from '../me'
import { prefs, setPrefs, usePrefs } from '../prefs'
import { Link, navigate, servicePath } from '../router'
import { Button, ErrorNote, Field, Icon, Input, Menu, MenuCheck, Modal, Status, Time, toast } from '../ui'
import { rate, ServiceCard, stateOf, type Visitors } from './Canvas'
import { canRestart } from './Restart'

// Apps as cards or as a list, and what can be done with several at once
// (ADR-098).

const columns = { name: 'App', status: 'Status', cpu: 'CPU', memory: 'Memory', requests: 'Requests', changed: 'Last change', server: 'Runs on' } as const
export type ListColumn = keyof typeof columns
const numeric: ListColumn[] = ['cpu', 'memory', 'requests']
// These start with the most, the worst or the newest.
const most: ListColumn[] = [...numeric, 'status', 'changed']

export type Picked = { ids: Set<string>; toggle: (id: string, on?: boolean) => void; set: (ids: string[]) => void; clear: () => void }

/** usePicked is what is selected among services, without what is gone. */
export function usePicked(services: Service[]): Picked {
  const [raw, setRaw] = useState<Set<string>>(new Set())
  const ids = useMemo(() => new Set(services.filter((s) => raw.has(s.id)).map((s) => s.id)), [services, raw])
  const any = ids.size > 0
  useEffect(() => {
    if (!any) return
    const on = (e: KeyboardEvent) => e.key === 'Escape' && !document.querySelector('[role=dialog], [role=menu]') && setRaw(new Set())
    window.addEventListener('keydown', on)
    return () => window.removeEventListener('keydown', on)
  }, [any])
  return {
    ids,
    toggle: (id, on = !ids.has(id)) => setRaw((v) => { const n = new Set(v); if (on) n.add(id); else n.delete(id); return n }),
    set: (list) => setRaw(new Set(list)),
    clear: () => setRaw(new Set()),
  }
}

const Check = ({ label, checked, some, onChange, className = '' }: { label: string; checked: boolean; some?: boolean; onChange: (on: boolean, range: boolean) => void; className?: string }) => (
  <input type="checkbox" aria-label={label} checked={checked} ref={(el) => { if (el) el.indeterminate = !checked && !!some }}
    onChange={() => {}} onClick={(e) => { e.stopPropagation(); onChange(!checked, e.shiftKey) }} className={`size-4 cursor-pointer accent-(--color-accent) ${className}`} />
)

/** ServiceViews shows services as cards or as a list, sorted and searched. */
export function ServiceViews({ as, services, nodes, visitors, selected, picked, lead, several, find }: {
  as: 'cards' | 'list'
  services: Service[]
  nodes: Node[]
  // visitors has what each service gets now, by its id.
  visitors: Record<string, Visitors>
  selected?: string
  picked: Picked
  lead?: ReactNode
  // several says that they are of more than one project or environment.
  several?: boolean
  // find is what is searched for, by who has a box of their own for it.
  find?: string
}) {
  const list = usePrefs().list ?? {}
  const by = list.by ?? 'name'
  const [typed, setQuery] = useState('')
  const query = find ?? typed
  const [last, setLast] = useState('')
  const deploy = useCan('developer')
  const hostOf = (s: Service) => nodes.find((n) => n.id === s.node_id)?.hostname ?? ''
  const words = query.trim().toLowerCase()
  const rows = services
    .map((s) => ({ s, h: stateOf(s, nodes, visitors[s.id]), host: hostOf(s) }))
    .filter(({ s, h, host }) => !words || [s.name, s.project, s.environment, publicAddress(s), s.git?.repository, s.spec.image, h.label, host, s.stack].some((x) => x?.toLowerCase().includes(words)))
    .sort((a, b) => {
      const by2 = {
        name: () => a.s.name.localeCompare(b.s.name) || a.s.project.localeCompare(b.s.project),
        status: () => rank(b.h.tone) - rank(a.h.tone),
        cpu: () => (b.s.in_use?.cpu ?? -1) - (a.s.in_use?.cpu ?? -1),
        memory: () => (b.s.in_use?.memory ?? -1) - (a.s.in_use?.memory ?? -1),
        requests: () => (visitors[b.s.id]?.perMinute ?? -1) - (visitors[a.s.id]?.perMinute ?? -1),
        changed: () => b.s.updated_at.localeCompare(a.s.updated_at),
        server: () => a.host.localeCompare(b.host),
      }[by]()
      return (list.down ? -1 : 1) * by2 || a.s.name.localeCompare(b.s.name)
    })
  const set = (change: typeof list) => setPrefs({ list: { ...list, ...change } })
  const pick = (id: string) => (on: boolean, range: boolean) => {
    const ids = rows.map((r) => r.s.id)
    const [i, j] = [ids.indexOf(last), ids.indexOf(id)].sort((a, b) => a - b)
    if (range && i >= 0) ids.slice(i, j + 1).forEach((x) => picked.toggle(x, on))
    else picked.toggle(id, on)
    setLast(id)
  }
  const all = rows.length > 0 && rows.every((r) => picked.ids.has(r.s.id))
  const shows = (c: ListColumn) => !list.hide?.includes(c)
  // What fits depends on the room beside an open app.
  const room: Record<ListColumn, string> = { name: '', status: '', cpu: 'hidden @xl:table-cell', memory: 'hidden @xl:table-cell', requests: 'hidden @3xl:table-cell', changed: 'hidden @4xl:table-cell', server: 'hidden @5xl:table-cell' }
  const open = (s: Service) => navigate(servicePath(s.project, s.environment, s.name), { keepScroll: true })
  const shown = (Object.keys(columns) as ListColumn[]).filter(shows)
  const falls = most.includes(by) !== !!list.down

  return (
    <div className="@container space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        {lead}
        {find === undefined && <span className="relative ml-auto w-full max-w-64">
          <Icon name="search" className="pointer-events-none absolute left-2.5 top-2 size-4 text-zinc-500" />
          <Input type="search" aria-label="Find an app" placeholder="Find an app" value={query} onChange={(e) => setQuery(e.target.value)} className="h-8 !pl-8" />
        </span>}
        {as === 'cards' ? (
          <select aria-label="Sort by" value={by} onChange={(e) => set({ by: e.target.value as ListColumn, down: false })} className="h-8 rounded-lg border border-line-strong bg-raised px-2 text-sm text-zinc-200">
            {(Object.keys(columns) as ListColumn[]).map((c) => <option key={c} value={c}>{c === 'name' ? 'Name' : columns[c]}</option>)}
          </select>
        ) : (
          <Menu align="right" button={(on) => <button type="button" aria-expanded={on} title="Columns" className="flex h-8 max-sm:hidden items-center gap-1.5 rounded-lg border border-line-strong bg-raised px-2.5 text-sm text-zinc-200 hover:bg-hover"><Icon name="table" className="size-4" />Columns</button>}>
            {(Object.keys(columns) as ListColumn[]).filter((c) => c !== 'name').map((c) => (
              <MenuCheck key={c} checked={shows(c)} onChange={(on) => set({ hide: on ? list.hide?.filter((x) => x !== c) : [...(list.hide ?? []), c] })}>{columns[c]}</MenuCheck>
            ))}
          </Menu>
        )}
      </div>

      {rows.length === 0 ? <p className="rounded-2xl border border-dashed border-line py-12 text-center text-sm text-zinc-500">{services.length ? 'No app fits that.' : 'No apps yet.'}</p>
        : as === 'cards' ? (
          <ul className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,17.500rem),1fr))] gap-4">
            {rows.map(({ s }) => (
              <li key={s.id} className="group/card relative">
                <Link to={servicePath(s.project, s.environment, s.name)} keepScroll service={s.name} className="block rounded-xl focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
                  <ServiceCard service={s} nodes={nodes} selected={selected === s.name || picked.ids.has(s.id)} visitors={visitors[s.id]} menu={deploy} />
                </Link>
                {deploy && <span className={`absolute -left-2 -top-2 flex ${picked.ids.size ? '' : 'opacity-0 focus-within:opacity-100 group-hover/card:opacity-100 pointer-coarse:opacity-100'}`}><Check label={`Select ${s.name}`} checked={picked.ids.has(s.id)} onChange={pick(s.id)} className="bg-panel" /></span>}
              </li>
            ))}
          </ul>
        ) : (
          <div className="card overflow-hidden rounded-2xl border border-line bg-panel">
            <table className="w-full table-fixed text-left text-sm">
              <thead className="border-b border-line text-xs text-zinc-500">
                <tr>
                  {deploy && <th className="w-11 pl-4"><Check label="Select all" checked={all} some={picked.ids.size > 0} onChange={(on) => picked.set(on ? rows.map((r) => r.s.id) : [])} className="align-middle" /></th>}
                  {shown.map((c) => (
                    <th key={c} aria-sort={by === c ? (falls ? 'descending' : 'ascending') : 'none'} className={`${room[c]} ${c === 'name' ? '@xl:w-[30%]' : c === 'status' ? 'w-[36%] @xl:w-[17%]' : c === 'changed' ? 'w-[14%]' : ''} h-10 px-3 font-medium ${numeric.includes(c) ? 'text-right' : ''}`}>
                      <button type="button" onClick={() => set({ by: c, down: by === c && !list.down })} className={`inline-flex items-center gap-1 hover:text-zinc-100 ${by === c ? 'text-zinc-200' : ''}`}>
                        {columns[c]}{by === c && <Icon name="chevron" className={`size-3 ${falls ? '' : 'rotate-180'}`} />}
                      </button>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map(({ s, h, host }) => {
                  const on = picked.ids.has(s.id)
                  const v = visitors[s.id]
                  const limit = s.spec.memory_bytes
                  const cell: Record<ListColumn, ReactNode> = {
                    name: (
                      <span className="flex items-center gap-3">
                        <ServiceTile service={s} size="sm" />
                        <span className="min-w-0">
                          <Link to={servicePath(s.project, s.environment, s.name)} keepScroll service={s.name} className="block truncate font-medium text-zinc-100 focus-visible:underline focus-visible:outline-none">{s.name}</Link>
                          <span className="block truncate text-xs text-zinc-500">{several ? `${s.project}${s.environment === PRODUCTION ? '' : ` / ${s.environment}`}` : publicAddress(s) ?? (s.git ? s.git.repository.replace(/^https:\/\/(github\.com\/)?/, '').replace(/\.git$/, '') : s.spec.image || 'No image yet')}</span>
                        </span>
                      </span>
                    ),
                    status: <span className="text-xs"><Status tone={h.tone}>{h.short ?? h.label}</Status></span>,
                    cpu: s.in_use && percent(s.in_use.cpu),
                    memory: s.in_use && <span className={limit && s.in_use.memory > 0.9 * limit ? 'text-amber-300' : ''} title={limit ? `of its ${bytes(limit)} limit` : undefined}>{bytes(s.in_use.memory)}</span>,
                    requests: v && <>{rate(v.perMinute)}<span className="text-zinc-500">/min</span></>,
                    changed: <Time iso={s.updated_at} />,
                    server: s.replicas > 1 ? `${s.replicas} replicas` : host,
                  }
                  return (
                    <tr key={s.id} onClick={(e) => !(e.target as Element).closest('a, input') && open(s)}
                      className={`cursor-pointer transition-colors ${on || selected === s.name ? 'bg-accent/8' : 'hover:bg-hover/60'}`}>
                      {deploy && <td className="pl-4"><Check label={`Select ${s.name}`} checked={on} onChange={pick(s.id)} className="align-middle" /></td>}
                      {shown.map((c) => <td key={c} className={`${room[c]} truncate px-3 py-2.5 ${numeric.includes(c) ? 'text-right tabular-nums text-zinc-200' : 'text-zinc-400'}`}>{cell[c] || <span className="text-zinc-600">–</span>}</td>)}
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
    </div>
  )
}

type Action = 'deploy' | 'restart' | 'delete'

// What a new deploy of a service would bring: a build of its newest commit,
// or the newest image of its tag.
const hasNew = (s: Service) => !s.preview && (!!s.git || (!s.database && !!s.spec.image && !s.spec.image.includes('@'))) && !s.moves?.some((m) => !m.finished_at)

/** Together is the bar with what can be done with the services selected. */
export function Together({ services, picked, onDone, place = 'absolute inset-x-3 bottom-16' }: { services: Service[]; picked: Picked; onDone: () => void; place?: string }) {
  const [action, setAction] = useState<Action | null>(null)
  const deploy = useCan('developer')
  const chosen = services.filter((s) => picked.ids.has(s.id))
  if (!deploy || chosen.length === 0) return null
  const news = chosen.filter(hasNew), up = chosen.filter(canRestart)
  const pin = () => {
    let panels = panelsOf(prefs().home) ?? usual()
    for (const s of chosen) {
      const thing = { kind: 'app' as const, project: s.project, environment: s.environment, service: s.name }
      if (!panels.some((p) => idOf(p) === idOf(thing))) panels = add(panels, thing)
    }
    setHome(panels)
    toast(chosen.length === 1 ? 'It is on your Home now' : 'They are on your Home now')
    picked.clear()
  }
  return (
    <>
      <div role="toolbar" aria-label="With the apps selected" className={`toast-in ${place} z-30 mx-auto flex w-fit flex-wrap items-center gap-1.5 rounded-xl border border-line-strong bg-raised p-1.5 pl-4 text-sm shadow-2xl shadow-black/50`}>
        <span className="mr-2 font-medium tabular-nums">{plural(chosen.length, 'app')} selected</span>
        <Button size="sm" disabled={!news.length} title={news.length ? undefined : 'None of them has something newer to get'} onClick={() => setAction('deploy')}><Icon name="rocket" className="size-3.5" />Deploy</Button>
        <Button size="sm" disabled={!up.length} onClick={() => setAction('restart')}><Icon name="refresh" className="size-3.5" />Restart</Button>
        <Button size="sm" onClick={pin}><Icon name="pin" className="size-3.5" />Show on Home</Button>
        <Button size="sm" variant="danger" onClick={() => setAction('delete')}><Icon name="trash" className="size-3.5" />Delete</Button>
        <button type="button" aria-label="Select nothing" title="Select nothing (Esc)" onClick={picked.clear} className="rounded-md p-1.5 text-zinc-400 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-4" /></button>
      </div>
      {action && <Doing action={action} chosen={chosen} able={action === 'deploy' ? news : action === 'restart' ? up : inLeavingOrder(chosen)}
        onClose={() => setAction(null)} onDone={(all) => { onDone(); setAction(null); if (all) picked.clear() }} />}
    </>
  )
}

// inLeavingOrder puts those that others refer to last: slipd keeps them until
// nothing needs them.
function inLeavingOrder(list: Service[]): Service[] {
  const left = [...list], out: Service[] = []
  while (left.length) {
    const i = left.findIndex((s) => !left.some((o) => o !== s && o.project === s.project && o.environment === s.environment && references(o).includes(s.name)))
    out.push(...left.splice(Math.max(0, i), 1))
  }
  return out
}

const words: Record<Action, { verb: string; done: string; about: string }> = {
  deploy: { verb: 'Deploy', done: 'Deploying', about: 'Those from a repository are built from its newest commit, the others get the newest version of their image.' },
  restart: { verb: 'Restart', done: 'Restarting', about: 'Each starts again with the same version. Those with files or a port of their own are offline for a moment.' },
  delete: { verb: 'Delete', done: 'Deleted', about: 'Their containers stop and they are removed. Their volumes stay on the server. You can have a deleted database back under Create; a new one of the same name starts empty.' },
}

// Doing asks first, then goes through them one by one and says how each went.
function Doing({ action, chosen, able, onClose, onDone }: { action: Action; chosen: Service[]; able: Service[]; onClose: () => void; onDone: (all: boolean) => void }) {
  // What is done leaves the lists it came from.
  const [{ list, left }] = useState(() => ({ list: able, left: chosen.filter((s) => !able.includes(s)) }))
  const [state, setState] = useState<Record<string, 'doing' | 'done' | string>>({})
  const [typed, setTyped] = useState('')
  const started = Object.keys(state).length > 0
  const busy = started && Object.keys(state).length < list.length || Object.values(state).includes('doing')
  const failed = list.filter((s) => state[s.id] && state[s.id] !== 'doing' && state[s.id] !== 'done')
  const { verb, done, about } = words[action]
  const held = action !== 'delete' && list.some((s) => s.held)
  const run = async (e: FormEvent) => {
    e.preventDefault()
    let wrong = 0
    for (const s of list) {
      if (state[s.id] === 'done') continue
      setState((v) => ({ ...v, [s.id]: 'doing' }))
      let how = 'done'
      try {
        if (action === 'delete') await api.deleteService(s.project, s.environment, s.name)
        else if (action === 'deploy' && s.git) await api.startBuild(s.project, s.environment, s.name)
        else await api.redeploy(s.project, s.environment, s.name, action === 'deploy')
      } catch (err) {
        how = err instanceof Error ? err.message : String(err)
        wrong++
      }
      setState((v) => ({ ...v, [s.id]: how }))
    }
    if (wrong) return
    toast(`${done} ${plural(list.length, 'app')}`)
    onDone(true)
  }
  return (
    <Modal title={`${verb} ${plural(list.length, 'app')}?`} onClose={() => { if (busy) return; if (started) onDone(false); else onClose() }}>
      <form onSubmit={run} className="space-y-4">
        <p className="text-sm leading-relaxed text-zinc-400">{about}{held && ' Changes that wait for a review stay out.'}</p>
        <ul className="max-h-64 divide-y divide-line overflow-y-auto rounded-xl border border-line">
          {list.map((s) => (
            <li key={s.id} className="flex items-center gap-3 px-3 py-2 text-sm">
              <ServiceTile service={s} size="sm" />
              <span className="min-w-0 flex-1">
                <span className="block truncate">{s.name} <span className="text-xs text-zinc-500">{s.project}{s.environment !== PRODUCTION && ` / ${s.environment}`}</span></span>
                {failed.includes(s) && <span className="block text-xs text-rose-300 [overflow-wrap:anywhere]">{state[s.id]}</span>}
              </span>
              {state[s.id] === 'doing' ? <Status tone="busy">{''}</Status> : state[s.id] === 'done' ? <Icon name="check" className="text-emerald-400" /> : null}
            </li>
          ))}
        </ul>
        {left.length > 0 && <p className="text-xs text-zinc-500">Not {left.map((s) => s.name).join(', ')}: {action === 'deploy' ? 'there is nothing newer to get for them.' : 'nothing of theirs runs yet, or they are moving.'}</p>}
        {action === 'delete' && !started && <Field label={`Type ${list.length} to confirm`}><Input value={typed} onChange={(e) => setTyped(e.target.value)} inputMode="numeric" autoFocus /></Field>}
        {failed.length > 0 && !busy && <ErrorNote>{`${failed.length} of ${list.length} did not work.`}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="ghost" disabled={busy} onClick={() => (started ? onDone(false) : onClose())}>{started ? 'Close' : 'Cancel'}</Button>
          <Button type="submit" variant={action === 'delete' ? 'danger' : 'accent'} busy={busy} disabled={action === 'delete' && typed.trim() !== String(list.length)}>{failed.length ? 'Try again' : verb}</Button>
        </div>
      </form>
    </Modal>
  )
}

const views = [['map', 'Map', 'layers'], ['cards', 'Cards', 'tidy'], ['list', 'List', 'list']] as const

/** ViewSwitch picks how a project's apps are shown. */
export function ViewSwitch({ project }: { project: string }) {
  const kept = usePrefs().views ?? {}
  const now = kept[project] ?? 'map'
  const pick = (v: (typeof views)[number][0]) => {
    const { [project]: _, ...rest } = kept
    setPrefs({ views: v === 'map' ? rest : { ...rest, [project]: v } })
  }
  return (
    <div role="radiogroup" aria-label="Show apps as" className="flex rounded-lg border border-line bg-canvas p-0.5">
      {views.map(([id, name, icon]) => (
        <button key={id} type="button" role="radio" aria-checked={now === id} aria-label={name} title={name} onClick={() => pick(id)}
          className={`grid h-7 w-8 place-items-center rounded-md transition-colors ${now === id ? 'bg-raised text-zinc-100 shadow-sm' : 'text-zinc-500 hover:text-zinc-200'}`}><Icon name={icon} className="size-4" /></button>
      ))}
    </div>
  )
}
