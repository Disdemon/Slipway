import { useEffect, useMemo, useRef, useState } from 'react'
import { api, type Node, type Service } from './api'
import { diagnose } from './diagnose'
import { navigate, servicePath } from './router'
import { StatusDot, type Tone } from './ui'

// The ⌘K palette: from anywhere, a few keystrokes reach any service, server
// or action (the spec's Control Center test).

type Item = { id: string; label: string; hint: string; group: string; tone?: Tone; run: () => void }

// score ranks how well query matches text as a subsequence; 0 is no match.
export function score(query: string, text: string): number {
  const q = query.toLowerCase().replace(/\s+/g, '')
  const t = text.toLowerCase()
  if (!q) return 1
  let s = 0
  let ti = 0
  let run = 0
  for (const c of q) {
    const i = t.indexOf(c, ti)
    if (i < 0) return 0
    run = i === ti ? run + 1 : 1
    // Matches at word starts and in runs count more.
    s += run * (i === 0 || /[\s/@.-]/.test(t[i - 1]) ? 3 : 1)
    ti = i + 1
  }
  return s / t.length + s
}

export function Palette({ onSignOut }: { onSignOut: () => void }) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [data, setData] = useState<{ services: Service[]; nodes: Node[]; loaded: boolean }>({ services: [], nodes: [], loaded: false })
  const input = useRef<HTMLInputElement>(null)
  const dialog = useRef<HTMLDialogElement>(null)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const typing = e.target instanceof HTMLElement && (e.target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName))
      if ((e.key === 'k' && (e.metaKey || e.ctrlKey)) || (e.key === '/' && !typing)) {
        e.preventDefault()
        setOpen((o) => !o)
      }
    }
    const onOpen = () => setOpen(true)
    window.addEventListener('keydown', onKey)
    window.addEventListener('slipway:palette', onOpen)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('slipway:palette', onOpen)
    }
  }, [])

  useEffect(() => {
    if (!open) return
    setQuery('')
    setActive(0)
    dialog.current?.showModal()
    input.current?.focus()
    Promise.all([api.services(), api.nodes()]).then(([services, nodes]) => setData({ services, nodes, loaded: true })).catch(() => setData((d) => ({ ...d, loaded: true })))
  }, [open])

  const items = useMemo<Item[]>(() => {
    const close = (f: () => void) => () => {
      setOpen(false)
      f()
    }
    const byNode = new Map(data.nodes.map((n) => [n.id, n]))
    const out: Item[] = []
    for (const s of data.services) {
      const h = diagnose(s, s.node_id ? byNode.get(s.node_id) : undefined)
      const path = servicePath(s.project, s.name)
      out.push({ id: `s:${s.id}`, group: 'Services', label: `${s.project}/${s.name}`, hint: h.label, tone: h.tone, run: close(() => navigate(path)) })
      out.push({ id: `r:${s.id}`, group: 'Actions', label: `Redeploy ${s.project}/${s.name}`, hint: 'asks first', run: close(() => navigate(path + '?do=redeploy')) })
      if (s.git) out.push({ id: `b:${s.id}`, group: 'Actions', label: `Build ${s.project}/${s.name}`, hint: 'asks first', run: close(() => navigate(path + '?do=build')) })
      for (const d of s.domains) out.push({ id: `d:${d.host}`, group: 'Domains', label: d.host, hint: `${s.project}/${s.name}`, run: close(() => navigate(path)) })
    }
    for (const n of data.nodes) {
      out.push({ id: `n:${n.id}`, group: 'Servers', label: n.hostname, hint: n.connected ? 'connected' : 'disconnected', tone: n.connected ? 'ok' : 'warn', run: close(() => navigate('/servers')) })
    }
    out.push(
      { id: 'p:overview', group: 'Go to', label: 'Overview', hint: '', run: close(() => navigate('/')) },
      { id: 'p:servers', group: 'Go to', label: 'Servers', hint: '', run: close(() => navigate('/servers')) },
      { id: 'p:settings', group: 'Go to', label: 'Settings and API tokens', hint: '', run: close(() => navigate('/settings')) },
      { id: 'a:signout', group: 'Actions', label: 'Sign out', hint: '', run: close(onSignOut) },
    )
    return out
  }, [data, onSignOut])

  const results = useMemo(() => {
    if (!query) return items.filter((i) => i.group !== 'Actions' || i.id === 'a:signout').slice(0, 50)
    return items
      .map((i) => ({ i, s: score(query, i.label) }))
      .filter((x) => x.s > 0)
      .sort((a, b) => b.s - a.s)
      .slice(0, 50)
      .map((x) => x.i)
  }, [items, query])

  if (!open) return null
  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive((a) => Math.min(a + 1, results.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive((a) => Math.max(a - 1, 0))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      results[active]?.run()
    }
  }
  return (
    <dialog ref={dialog} onClose={() => setOpen(false)} aria-label="Command palette"
      onClick={(e) => e.target === dialog.current && setOpen(false)}
      className="mx-auto mt-[12vh] w-full max-w-xl overflow-hidden rounded-xl border border-zinc-700 bg-zinc-950 p-0 text-zinc-100 shadow-2xl backdrop:bg-black/60">
      <input ref={input} value={query} onKeyDown={onKeyDown} onChange={(e) => { setQuery(e.target.value); setActive(0) }}
        placeholder="Find a service, server or domain, or type an action…" aria-label="Search" role="combobox"
        aria-expanded aria-controls="palette-results" aria-activedescendant={results[active]?.id}
        className="w-full border-b border-zinc-800 bg-transparent px-4 py-3.5 text-base placeholder:text-zinc-500 focus:outline-none" />
      <ul id="palette-results" role="listbox" className="max-h-[50vh] overflow-y-auto py-2">
        {results.length === 0 && <li className="px-4 py-6 text-center text-sm text-zinc-500">{data.loaded ? 'Nothing matches.' : 'Loading…'}</li>}
        {results.map((r, i) => (
          <li key={r.id} id={r.id} role="option" aria-selected={i === active} onMouseMove={() => setActive(i)} onClick={r.run}
            className={`flex cursor-pointer items-center justify-between gap-4 px-4 py-2 text-sm ${i === active ? 'bg-zinc-800/80' : ''}`}>
            <span className="flex min-w-0 items-center gap-2.5">
              {r.tone ? <StatusDot tone={r.tone} /> : <span className="size-2" />}
              <span className="truncate">{r.label}</span>
            </span>
            <span className="shrink-0 text-xs text-zinc-500">{r.hint || r.group}</span>
          </li>
        ))}
      </ul>
      <div className="flex gap-4 border-t border-zinc-800 px-4 py-2 text-xs text-zinc-500">
        <span><kbd className="font-sans">↑↓</kbd> move</span><span><kbd className="font-sans">↵</kbd> open</span><span><kbd className="font-sans">esc</kbd> close</span>
      </div>
    </dialog>
  )
}
