import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import type { create as Create } from './editor/codemirror'

export type Language = 'yaml' | 'json' | 'sql' | 'dockerfile' | 'shell' | 'ini' | 'toml' | 'nginx' | 'text'

// languageOf guesses a file's language from its path.
export function languageOf(path: string): Language {
  const name = path.split('/').pop()!.toLowerCase()
  if (/\.ya?ml$/.test(name)) return 'yaml'
  if (/\.json$/.test(name)) return 'json'
  if (/\.sql$/.test(name)) return 'sql'
  if (/dockerfile/.test(name)) return 'dockerfile'
  if (/\.(sh|bash)$|^\.(bash|z)?(rc|profile)$/.test(name)) return 'shell'
  if (/\.toml$/.test(name)) return 'toml'
  if (name === 'nginx.conf' || /\/nginx\/.*\.conf$/.test(path.toLowerCase())) return 'nginx'
  if (/\.(ini|conf|cfg|cnf|env|properties)$|^\.env/.test(name)) return 'ini'
  return 'text'
}

type Props = {
  value: string
  onChange: (value: string) => void
  'aria-label': string
  // className is the box: its border, height and size of letters.
  className: string
  language?: Language
  // wrap wraps long lines instead of scrolling to them.
  wrap?: boolean
  readOnly?: boolean
  disabled?: boolean
  placeholder?: string
  autoFocus?: boolean
  rows?: number
  // keys are shortcuts with Ctrl, or Cmd on a Mac: 'Mod-s', 'Mod-enter'.
  keys?: Record<string, () => void>
}

// Editor is where people write code: line numbers, colours, brackets, undo
// and find (ADR-091). Until CodeMirror is there it is a plain text box, which
// keeps what is typed.
export function Editor({ value, onChange, 'aria-label': label, className, language = 'text', wrap, readOnly, disabled, placeholder, autoFocus, rows, keys = {} }: Props) {
  const host = useRef<HTMLDivElement>(null)
  const plain = useRef<HTMLTextAreaElement>(null)
  const made = useRef<ReturnType<typeof Create>>(undefined)
  const [ready, setReady] = useState(false)
  // The editor takes over the focus once it is shown.
  const refocus = useRef(false)
  useLayoutEffect(() => {
    if (ready && refocus.current) made.current?.view.focus()
  }, [ready])
  const options = { value, language, wrap, readOnly, disabled, placeholder, label }
  const latest = useRef({ options, onChange, keys })
  useLayoutEffect(() => void (latest.current = { options, onChange, keys }))

  useEffect(() => {
    let gone = false
    // Without it the plain box stays, which works.
    void import('./editor/codemirror').then(({ create }) => {
      const at = host.current
      if (gone || !at) return
      const root = at.shadowRoot ?? at.attachShadow({ mode: 'open' })
      // At once, as a text box does: a value that arrives later would undo what
      // was typed meanwhile, and a shortcut would still see the old one.
      const tell = (v: string) => flushSync(() => latest.current.onChange(v))
      made.current = create(root, latest.current.options, tell, () => latest.current.keys)
      // Whoever was in the plain box stays where they were.
      const box = plain.current
      if (box && document.activeElement === box) {
        made.current.view.dispatch({ selection: { anchor: box.selectionStart, head: box.selectionEnd } })
        refocus.current = true
      }
      // A dialog looking for where to start finds the editor.
      at.focus = () => made.current?.view.focus()
      // Escape that closed the search stays here, and closes no dialog.
      at.onkeydown = (e) => { if (e.key === 'Escape' && e.defaultPrevented) e.stopPropagation() }
      setReady(true)
    }, () => {})
    return () => {
      gone = true
      made.current?.view.destroy()
      made.current = undefined
    }
  }, [])

  useEffect(() => made.current?.update(latest.current.options), [language, wrap, readOnly, disabled, placeholder, label])
  useLayoutEffect(() => made.current?.setValue(value), [value])

  return (
    <div className={`grid min-w-0 grid-cols-1 grid-rows-1 overflow-hidden font-mono ${className}`}>
      {!ready && (
        <textarea ref={plain} value={value} onChange={(e) => onChange(e.target.value)} aria-label={label} readOnly={readOnly} disabled={disabled}
          placeholder={placeholder} autoFocus={autoFocus} data-autofocus={autoFocus || undefined} rows={rows} spellCheck={false} wrap={wrap ? undefined : 'off'}
          onKeyDown={(e) => {
            const run = (e.ctrlKey || e.metaKey) && keys[`Mod-${e.key.toLowerCase()}`]
            if (run) { e.preventDefault(); run() }
          }}
          className="block size-full min-h-0 resize-none bg-transparent px-2.5 py-2 outline-none placeholder:text-zinc-600" />
      )}
      <div ref={host} data-autofocus={(ready && autoFocus) || undefined} className={ready ? 'grid min-h-0 grid-cols-1 grid-rows-1 bg-inherit' : 'hidden'} />
    </div>
  )
}
