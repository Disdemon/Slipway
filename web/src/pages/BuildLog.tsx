import { useDeferredValue, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { api } from '../api'
import { matches, plainLog, step } from '../buildlog'
import { useResource } from '../live'
import { CopyIcon, ErrorNote, Icon, IconButton, Overlay, saveText } from '../ui'

// BuildLog is what a build printed: here, or over the whole window.
export function BuildLog({ project, env, name, number }: { project: string; env: string; name: string; number: number }) {
  const { data, error } = useResource(['build', project, env, name, number], () => api.build(project, env, name, number))
  const [full, setFull] = useState(false)
  const [words, setWords] = useState('')
  const field = useRef<HTMLInputElement>(null)
  if (error) return <div className="border-t border-line p-4"><ErrorNote>{error}</ErrorNote></div>
  const log = {
    title: `Log of build #${number}`, file: `${name}-build-${number}.log`, text: data?.log ?? '', words, onWords: setWords,
    missing: data ? data.log_size - (data.log?.length ?? 0) : 0,
    empty: !data ? 'Loading…' : data.status === 'queued' ? 'Waiting for the builder…' : 'No output.',
  }
  const close = () => setFull(false)
  return (
    <div className="border-t border-line">
      <Log {...log} className="max-h-80 rounded-b-xl">
        <IconButton icon="expand" label="Show the log over the whole window" onClick={() => setFull(true)} />
      </Log>
      {full && (
        <Overlay label={log.title} focus={() => field.current} onClose={close} className="flex min-h-full max-w-[110rem] flex-col rounded-2xl">
          <h2 className="px-4 pt-3.5 text-sm font-semibold">{log.title} <span className="font-normal text-zinc-500">of {name}</span></h2>
          <Log {...log} field={field} className="min-h-0 flex-1 rounded-b-2xl"><IconButton icon="x" label="Close" onClick={close} /></Log>
        </Overlay>
      )}
    </div>
  )
}

function Log({ title, file, text, missing, empty, words, onWords, field, className, children }: {
  title: string
  file: string
  text: string
  // missing are the bytes at the start that were not kept.
  missing: number
  empty: string
  words: string
  onWords: (words: string) => void
  field?: React.Ref<HTMLInputElement>
  className: string
  children: ReactNode
}) {
  const box = useRef<HTMLPreElement>(null)
  // It follows a build that runs, until somebody scrolls up or searches.
  const follow = useRef(true)
  const log = useMemo(() => plainLog(text), [text])
  const searched = useDeferredValue(words)
  const found = useMemo(() => matches(log, searched), [log, searched])
  const [at, setAt] = useState(0)
  const now = Math.min(at, found.length - 1)
  useEffect(() => {
    const el = box.current
    if (el && follow.current && !searched) el.scrollTop = el.scrollHeight
  }, [log, searched])
  useEffect(() => {
    const el = box.current
    const mark = el?.querySelector<HTMLElement>('[data-now]')
    if (el && mark) el.scrollTop = mark.offsetTop - el.clientHeight / 2
  }, [now, searched])
  const go = (by: 1 | -1) => setAt(step(now, by, found.length))
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Enter') go(e.shiftKey ? -1 : 1)
    else if (e.key === 'Escape' && words) {
      e.stopPropagation()
      onWords('')
    } else return
    e.preventDefault()
  }
  const shown: ReactNode[] = []
  let end = 0
  found.forEach(([from, to], i) => {
    shown.push(log.slice(end, from), <mark key={from} data-now={i === now || undefined} className={`rounded-sm ${i === now ? 'bg-accent text-accent-ink' : 'bg-amber-400/25 text-amber-100'}`}>{log.slice(from, to)}</mark>)
    end = to
  })
  shown.push(log.slice(end))
  return (
    <>
      <div className="flex items-center gap-1 py-1.5 pl-4 pr-2.5">
        <label className="flex min-w-0 flex-1 items-center gap-2 text-zinc-500">
          <Icon name="search" className="size-3.5 shrink-0" />
          <input ref={field} value={words} onChange={(e) => { onWords(e.target.value); setAt(0) }} onKeyDown={onKeyDown} spellCheck={false} aria-label="Find in the log" placeholder="Find in the log"
            className="h-7 min-w-0 flex-1 bg-transparent text-xs text-zinc-100 placeholder:text-zinc-500 focus:outline-none" />
        </label>
        <span role="status" className="shrink-0 text-xs tabular-nums text-zinc-400">{searched.trim() && (found.length ? `${now + 1} of ${found.length === 1000 ? '1,000+' : found.length}` : 'Not found')}</span>
        {found.length > 1 && <><IconButton icon="up" label="The one before (Shift Enter)" onClick={() => go(-1)} /><IconButton icon="chevron" label="The next one (Enter)" onClick={() => go(1)} /></>}
        {log && <><CopyIcon label="Copy the log" text={log} /><IconButton icon="download" label="Download the log" onClick={() => saveText(file, log)} /></>}
        {children}
      </div>
      <pre ref={box} tabIndex={0} aria-label={title} onScroll={(e) => {
        const el = e.currentTarget
        follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
      }} className={`relative overflow-auto border-t border-line bg-sunken px-4 py-3 font-mono text-xs leading-relaxed text-zinc-300 ${className}`}>
        {missing > 0 && <span className="text-zinc-500">[… {missing.toLocaleString()} earlier bytes not kept …]{'\n'}</span>}
        {log ? shown : empty}
      </pre>
    </>
  )
}
