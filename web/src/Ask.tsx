import { useEffect, useRef, useState } from 'react'
import { api, type AskChanged } from './api'
import { ask, forget, prepares, stepText, stopAsking, useAsking, type AskAbout, type AskTurn } from './asking'
import { useResource } from './live'
import { ChangeText, openReview } from './pages/Changes'
import { Markdown } from './pages/Diagnosis'
import { PlanCard } from './pages/Plans'
import { navigate, projectPath } from './router'
import { Button, ErrorNote, Icon, Skeleton } from './ui'

// Ask is the conversation, in the place of the search results. What it
// changed waits below the answer: settings for the review everything goes
// through, restarts and the like for an approval.

const scopeText = (a: AskAbout) => [a.project, a.environment !== 'production' && a.environment, a.service].filter(Boolean).join('/')

export function AskView({ back, close, input }: { back: () => void; close: () => void; input: React.RefObject<HTMLTextAreaElement | null> }) {
  const { about, turns } = useAsking()
  const [text, setText] = useState('')
  const end = useRef<HTMLDivElement>(null)
  const busy = turns.at(-1)?.state === 'busy'
  const last = turns.at(-1)
  useEffect(() => { end.current?.scrollIntoView({ block: 'end' }) }, [turns.length, last?.steps.length, last?.text.length, last?.state])
  useEffect(() => { input.current?.focus() }, [input])
  const send = () => {
    if (!text.trim() || busy) return
    void ask(text.trim())
    setText('')
  }
  return (
    <>
      <div className="flex items-center gap-2 border-b border-line px-3 py-2">
        <button type="button" onClick={back} aria-label="Back to search" title="Back to search" className="rounded-md p-1.5 text-zinc-400 hover:bg-hover hover:text-zinc-100">
          <Icon name="chevron" className="size-4 rotate-90" />
        </button>
        <span className="text-sm font-medium text-zinc-200">Ask</span>
        {scopeText(about) && <span className="truncate rounded-md bg-raised px-2 py-0.5 text-xs text-zinc-300 ring-1 ring-line">{scopeText(about)}</span>}
        <span className="ml-auto flex items-center gap-1">
          <Button size="sm" variant="ghost" onClick={() => { forget(); back() }}><Icon name="plus" className="size-3.5" /> New question</Button>
          <button type="button" onClick={close} aria-label="Close" className="rounded-md p-1.5 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-4" /></button>
        </span>
      </div>
      <div className="max-h-[62vh] space-y-6 overflow-y-auto px-5 py-5">
        {turns.map((t, i) => <Turn key={i} turn={t} close={close} />)}
        <div ref={end} />
      </div>
      <form className="flex items-end gap-2 border-t border-line px-3 py-2.5" onSubmit={(e) => { e.preventDefault(); send() }}>
        <textarea ref={input} rows={1} value={text} onChange={(e) => setText(e.target.value)} aria-label="Ask something else"
          onKeyDown={(e) => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); send() } }}
          placeholder="Ask something else, or for a change…" className="field-sizing-content max-h-32 min-h-8 min-w-0 flex-1 resize-none bg-transparent px-2 py-1.5 text-sm placeholder:text-zinc-500 focus:outline-none" />
        {busy ? <Button onClick={stopAsking}>Stop</Button> : <Button type="submit" variant="accent" disabled={!text.trim()}>Ask</Button>}
      </form>
    </>
  )
}

function Turn({ turn: t, close }: { turn: AskTurn; close: () => void }) {
  const busy = t.state === 'busy'
  return (
    <section className="space-y-3" aria-label={t.question}>
      <p className="ml-auto w-fit max-w-[85%] rounded-xl rounded-br-sm bg-raised px-3.5 py-2 text-sm whitespace-pre-wrap text-zinc-100 ring-1 ring-line">{t.question}</p>
      <Steps turn={t} />
      <div className="space-y-3" aria-live="polite" aria-busy={busy}>
        {t.text && <Markdown text={t.text} />}
        {t.state === 'stopped' && <p className="text-sm text-zinc-500">Stopped.</p>}
        {t.error && <ErrorNote>{t.error[0].toUpperCase() + t.error.slice(1)}</ErrorNote>}
        {t.state === 'stopped' && t.steps.some(prepares) && <p className="text-sm text-zinc-400">A change may already be waiting in the review or under Approvals. Nothing was deployed.</p>}
        {t.changed.filter((c) => c.plan).map((c) => <Plan key={c.plan} of={c} />)}
        {places(t.changed).map((c) => <Waiting key={`${c.project}/${c.environment}`} {...c} close={close} />)}
      </div>
    </section>
  )
}

// Steps shows what is looked at while it happens, and folds up after.
function Steps({ turn: t }: { turn: AskTurn }) {
  const busy = t.state === 'busy'
  if (!t.steps.length) return busy && !t.text ? <p className="flex items-center gap-2.5 text-sm text-zinc-400"><Spinner /> Thinking…</p> : null
  const list = (
    <ul className="space-y-1.5 text-sm text-zinc-400">
      {t.steps.map((s, i) => (
        <li key={i} className="flex items-center gap-2.5">
          {busy && !t.text && i === t.steps.length - 1 ? <Spinner /> : <Icon name={prepares(s) ? 'edit' : 'check'} className="size-3.5 shrink-0 text-zinc-500" />}
          <span className="min-w-0 truncate">{stepText(s)}</span>
        </li>
      ))}
    </ul>
  )
  if (busy) return list
  return (
    <details className="group">
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded text-xs text-zinc-500 hover:text-zinc-300">
        <Icon name="chevron" className="size-3 -rotate-90 transition group-open:rotate-0" /> {t.steps.length === 1 ? '1 step' : `${t.steps.length} steps`}
      </summary>
      <div className="pt-2">{list}</div>
    </details>
  )
}

const Spinner = () => <span className="size-3.5 shrink-0 animate-spin rounded-full border-2 border-accent border-t-transparent" />

const places = (changed: AskChanged[]) => {
  const out = new Map<string, { project: string; environment: string; services: string[] }>()
  for (const c of changed) {
    if (!c.service) continue
    const environment = c.environment || 'production'
    const at = out.get(`${c.project}/${environment}`) ?? { project: c.project, environment, services: [] }
    out.set(`${c.project}/${environment}`, { ...at, services: [...at.services, c.service] })
  }
  return [...out.values()]
}

function Plan({ of }: { of: AskChanged }) {
  const res = useResource(['plans', of.project, of.plan], () => api.plan(of.project, of.plan!))
  if (res.error) return <ErrorNote>{res.error}</ErrorNote>
  return res.data ? <PlanCard plan={res.data} showService /> : <Skeleton className="h-32" />
}

function Waiting({ project, environment, services, close }: { project: string; environment: string; services: string[]; close: () => void }) {
  const res = useResource(['changes', project, environment], () => api.changes(project, environment))
  if (res.error) return <ErrorNote>{res.error}</ErrorNote>
  if (!res.data) return <Skeleton className="h-28" />
  const here = res.data.services.filter((s) => !s.shared && services.includes(s.name))
  const others = res.data.count - here.reduce((n, s) => n + s.changes.length, 0)
  const review = () => { close(); navigate(projectPath(project, environment)); openReview(project, environment) }
  if (!here.length) return <p className="flex items-center gap-2 text-sm text-zinc-400"><Icon name="check" className="size-4 text-emerald-400" /> No longer waiting: it was deployed or discarded.</p>
  return (
    <section className="rounded-xl border border-line bg-canvas/60" aria-label={`Changes waiting in ${project}/${environment}`}>
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-2.5">
        <Icon name="edit" className="size-3.5 text-accent-strong" />
        <span className="text-sm font-medium text-zinc-200">Waiting for your yes</span>
        <span className="text-xs text-zinc-500">{project} · {environment}</span>
      </div>
      <div className="space-y-3 px-4 py-3 text-xs">
        {here.map((s) => (
          <div key={s.name} className="space-y-1.5">
            <p className="text-sm font-medium text-zinc-200">{s.name}</p>
            {s.changes.map((c) => <div key={c.id} className="flex gap-2"><ChangeText c={c} /></div>)}
          </div>
        ))}
        <div className="flex flex-wrap items-center justify-end gap-3 pt-1">
          <span className="mr-auto text-zinc-500">{others > 0 ? `${others} other ${others === 1 ? 'change waits' : 'changes wait'} here too.` : 'Nothing is deployed yet.'}</span>
          <Button size="sm" variant="accent" onClick={review}>Review and deploy</Button>
        </div>
      </div>
    </section>
  )
}
