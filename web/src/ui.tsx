import { Fragment, useEffect, useRef, useState, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode } from 'react'

export type Tone = 'ok' | 'busy' | 'warn' | 'bad' | 'idle'

const dot: Record<Tone, string> = {
  ok: 'bg-emerald-400 shadow-[0_0_8px] shadow-emerald-400/50',
  busy: 'bg-sky-400 animate-pulse',
  warn: 'bg-amber-400',
  bad: 'bg-rose-500 shadow-[0_0_8px] shadow-rose-500/50',
  idle: 'bg-zinc-500',
}

const text: Record<Tone, string> = {
  ok: 'text-emerald-300',
  busy: 'text-sky-300',
  warn: 'text-amber-300',
  bad: 'text-rose-300',
  idle: 'text-zinc-400',
}

export function StatusDot({ tone }: { tone: Tone }) {
  return <span aria-hidden className={`inline-block size-2 shrink-0 rounded-full ${dot[tone]}`} />
}

export function Status({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <span className={`inline-flex min-w-0 items-center gap-2 ${text[tone]}`}>
      <StatusDot tone={tone} />
      <span className="truncate">{children}</span>
    </span>
  )
}

// Pill is a small label, such as an environment's name or a deploy's state.
export function Pill({ tone, children, className = '' }: { tone?: Tone | 'accent'; children: ReactNode; className?: string }) {
  const styles = {
    ok: 'border-emerald-900/80 bg-emerald-950/40 text-emerald-300',
    busy: 'border-sky-900/80 bg-sky-950/40 text-sky-300',
    warn: 'border-amber-900/80 bg-amber-950/40 text-amber-300',
    bad: 'border-rose-900/80 bg-rose-950/40 text-rose-300',
    idle: 'border-line bg-raised text-zinc-400',
    accent: 'border-accent/40 bg-accent/10 text-accent-strong',
  }[tone ?? 'idle']
  return <span className={`inline-flex shrink-0 items-center gap-1 rounded-md border px-1.5 py-px text-[11px] font-medium ${styles} ${className}`}>{children}</span>
}

export function Card({ title, actions, children, className = '' }: {
  title?: ReactNode
  actions?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section className={`rounded-xl border border-line bg-panel ${className}`}>
      {(title || actions) && (
        <header className="flex items-center justify-between gap-4 border-b border-line px-5 py-3">
          <h2 className="text-sm font-medium text-zinc-200">{title}</h2>
          <div className="flex items-center gap-2">{actions}</div>
        </header>
      )}
      {children}
    </section>
  )
}

type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: 'primary' | 'secondary' | 'danger' | 'ghost' | 'accent'
  size?: 'sm' | 'md'
  busy?: boolean
}

export function Button({ variant = 'secondary', size = 'md', busy, className = '', children, disabled, ...rest }: ButtonProps) {
  const styles = {
    primary: 'bg-zinc-100 text-zinc-950 hover:bg-zinc-50',
    accent: 'bg-accent text-accent-ink hover:bg-accent-strong shadow-[0_0_0_1px_rgb(255_255_255/0.08)_inset]',
    secondary: 'border border-line-strong bg-raised text-zinc-200 hover:border-zinc-500 hover:bg-hover',
    danger: 'border border-rose-900 bg-rose-950/40 text-rose-200 hover:border-rose-700',
    ghost: 'text-zinc-400 hover:bg-hover hover:text-zinc-100',
  }[variant]
  const sizes = { sm: 'h-7 px-2.5 text-xs', md: 'h-8 px-3 text-sm' }[size]
  return (
    <button
      type="button"
      disabled={disabled || busy}
      className={`inline-flex shrink-0 items-center justify-center gap-1.5 rounded-lg font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${sizes} ${styles} ${className}`}
      {...rest}
    >
      {busy && <span className="size-3 animate-spin rounded-full border-2 border-current border-t-transparent" />}
      {children}
    </button>
  )
}

// sized reports whether className sets its own width or size. Two utilities
// of one kind on an element do not follow the order they are written in, so a
// default has to be left out, not overridden.
const sized = (className: string, kind: 'w' | 'size') => new RegExp(`(^|\\s)${kind}-`).test(className)

export function Input({ className = '', mono, ...rest }: InputHTMLAttributes<HTMLInputElement> & { mono?: boolean }) {
  return (
    <input
      spellCheck={false}
      className={`h-8 ${sized(className, 'w') ? '' : 'w-full'} min-w-0 rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-100 placeholder:text-zinc-600 focus:border-accent focus:outline-none aria-invalid:border-rose-500 ${mono ? 'font-mono text-xs' : ''} ${className}`}
      {...rest}
    />
  )
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="block space-y-1.5">
      <span className="text-xs font-medium text-zinc-400">{label}</span>
      {children}
      {hint && <span className="block text-xs text-zinc-500">{hint}</span>}
    </label>
  )
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="px-5 py-10 text-center text-sm text-zinc-500">{children}</div>
}

// Host is a host name that wraps after a dot or a dash, not inside a word.
export function Host({ name }: { name: string }) {
  return <span className="[overflow-wrap:anywhere]">{name.split(/(?<=[.-])/).map((part, i) => <Fragment key={i}>{i > 0 && <wbr />}{part}</Fragment>)}</span>
}

export function Code({ children }: { children: ReactNode }) {
  return <code className="rounded bg-raised px-1.5 py-0.5 font-mono text-[0.85em] text-zinc-200">{children}</code>
}

export function ErrorNote({ children }: { children: ReactNode }) {
  return <div role="alert" className="rounded-lg border border-rose-900 bg-rose-950/40 px-4 py-3 text-sm text-rose-200">{children}</div>
}

// Tabs is a row of tabs underlined like Railway's; value names the open one.
export function Tabs<T extends string>({ tabs, value, onChange, className = '' }: {
  tabs: { id: T; label: ReactNode }[]
  value: T
  onChange: (id: T) => void
  className?: string
}) {
  // Where the tabs do not fit and scroll, bring the open one into view.
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const open = ref.current?.querySelector<HTMLElement>('[aria-selected=true]')
    if (ref.current && open) ref.current.scrollLeft = open.offsetLeft - (ref.current.clientWidth - open.offsetWidth) / 2
  }, [value])
  return (
    <div ref={ref} role="tablist" className={`relative flex items-center gap-1 ${className}`}>
      {tabs.map((t) => (
        <button key={t.id} type="button" role="tab" aria-selected={t.id === value} onClick={() => onChange(t.id)}
          className={`relative h-full px-3 text-sm transition-colors ${t.id === value ? 'text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
          {t.label}
          {t.id === value && <span className="absolute inset-x-2 -bottom-px h-0.5 rounded-full bg-accent" />}
        </button>
      ))}
    </div>
  )
}

// Menu is a button that opens a list below it, closed by a click outside or
// Escape.
export function Menu({ button, children, align = 'left', className = '' }: {
  button: (open: boolean) => ReactNode
  children: (close: () => void) => ReactNode
  align?: 'left' | 'right'
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => ref.current && !ref.current.contains(e.target as Node) && setOpen(false)
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && setOpen(false)
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])
  return (
    <div ref={ref} className="relative">
      <div onClick={() => setOpen((o) => !o)}>{button(open)}</div>
      {open && (
        <div role="menu" className={`pop-in absolute top-full z-30 mt-1.5 min-w-56 overflow-hidden rounded-xl border border-line-strong bg-panel p-1 shadow-2xl shadow-black/60 ${align === 'right' ? 'right-0' : 'left-0'} ${className}`}>
          {children(() => setOpen(false))}
        </div>
      )}
    </div>
  )
}

export function MenuItem({ children, onClick, active, hint }: { children: ReactNode; onClick: () => void; active?: boolean; hint?: ReactNode }) {
  return (
    <button type="button" role="menuitem" onClick={onClick}
      className={`flex w-full items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-left text-sm hover:bg-hover ${active ? 'text-zinc-100' : 'text-zinc-300'}`}>
      {children}
      {hint && <span className="ml-auto pl-4 text-xs text-zinc-500">{hint}</span>}
    </button>
  )
}

const units: [Intl.RelativeTimeFormatUnit, number][] = [
  ['year', 31536000],
  ['month', 2592000],
  ['day', 86400],
  ['hour', 3600],
  ['minute', 60],
  ['second', 1],
]
const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })

export function ago(iso?: string | null): string {
  if (!iso) return 'never'
  const secs = (new Date(iso).getTime() - Date.now()) / 1000
  for (const [unit, size] of units) {
    if (Math.abs(secs) >= size || unit === 'second') return rtf.format(Math.round(secs / size), unit)
  }
  return ''
}

export function duration(from?: string, to?: string): string {
  if (!from || !to) return '–'
  const s = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000))
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`
}

export function Time({ iso }: { iso?: string | null }) {
  // Re-render each minute so relative times stay right.
  const [, tick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => tick((n) => n + 1), 30_000)
    return () => window.clearInterval(t)
  }, [])
  if (!iso) return <span className="text-zinc-500">never</span>
  return <time dateTime={iso} title={new Date(iso).toLocaleString()}>{ago(iso)}</time>
}

// Modal is a dialog over the page; Escape or a click outside closes it.
export function Modal({ title, children, onClose, wide }: { title: ReactNode; children: ReactNode; onClose: () => void; wide?: boolean }) {
  const ref = useRef<HTMLDialogElement>(null)
  const body = useRef<HTMLDivElement>(null)
  useEffect(() => {
    ref.current?.showModal()
    // showModal focuses the first control, the close button; the body's
    // first field, or a button marked data-autofocus, is the better start.
    body.current?.querySelector<HTMLElement>('[data-autofocus], input:not([type=radio]), textarea, select, input')?.focus()
  }, [])
  return (
    <dialog ref={ref} onClose={onClose} onClick={(e) => e.target === ref.current && onClose()}
      className={`pop-in m-auto w-full ${wide ? 'max-w-xl' : 'max-w-md'} rounded-2xl border border-line-strong bg-panel p-0 text-zinc-100 shadow-2xl shadow-black backdrop:bg-black/70 backdrop:backdrop-blur-[2px]`}>
      <div className="flex items-center justify-between border-b border-line px-6 py-4">
        <h2 className="text-base font-semibold">{title}</h2>
        <button type="button" aria-label="Close" onClick={onClose} className="rounded-md p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100">
          <Icon name="x" />
        </button>
      </div>
      <div ref={body} className="p-6">{children}</div>
    </dialog>
  )
}

// Confirm asks before an action that changes what runs.
export function Confirm({ title, body, confirm, danger, onConfirm, onClose }: {
  title: string
  body: ReactNode
  confirm: string
  danger?: boolean
  onConfirm: () => Promise<void>
  onClose: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await onConfirm()
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  return (
    <Modal title={title} onClose={onClose}>
      <div className="space-y-4">
        <div className="text-sm leading-relaxed text-zinc-400">{body}</div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant={danger ? 'danger' : 'accent'} busy={busy} onClick={run} data-autofocus>
            {confirm}
          </Button>
        </div>
      </div>
    </Modal>
  )
}

export const shortCommit = (c?: string) => (c ? c.slice(0, 7) : '')

// Icons, drawn on a 24px grid with a 1.75 stroke.
const paths: Record<string, ReactNode> = {
  box: <><path d="M21 8 12 3 3 8v8l9 5 9-5Z" /><path d="m3 8 9 5 9-5M12 13v8" /></>,
  database: <><ellipse cx="12" cy="5.5" rx="7.5" ry="2.5" /><path d="M4.5 5.5v13c0 1.4 3.4 2.5 7.5 2.5s7.5-1.1 7.5-2.5v-13M4.5 12c0 1.4 3.4 2.5 7.5 2.5s7.5-1.1 7.5-2.5" /></>,
  git: <><circle cx="6" cy="6" r="2.2" /><circle cx="6" cy="18" r="2.2" /><circle cx="18" cy="8" r="2.2" /><path d="M6 8.2v7.6M18 10.2c0 4-6 3-11 6" /></>,
  globe: <><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3Z" /></>,
  server: <><rect x="3.5" y="4" width="17" height="7" rx="1.5" /><rect x="3.5" y="13" width="17" height="7" rx="1.5" /><path d="M7 7.5h.01M7 16.5h.01" /></>,
  settings: <><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1Z" /></>,
  plus: <path d="M12 5v14M5 12h14" />,
  x: <path d="M6 6l12 12M18 6 6 18" />,
  chevron: <path d="m7 10 5 5 5-5" />,
  check: <path d="m5 12.5 4.5 4.5L19 7.5" />,
  search: <><circle cx="11" cy="11" r="6.5" /><path d="m20 20-4.2-4.2" /></>,
  layers: <><path d="m12 3 9 5-9 5-9-5 9-5Z" /><path d="m3 13 9 5 9-5" /></>,
  folder: <path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.5h7a2 2 0 0 1 2 2v7.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2Z" />,
  lock: <><rect x="5" y="10.5" width="14" height="10" rx="2" /><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3" /></>,
  eye: <><path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12Z" /><circle cx="12" cy="12" r="2.8" /></>,
  trash: <path d="M4.5 6.5h15M9.5 6.5V4.5h5v2M6.5 6.5l1 13h9l1-13" />,
  disk: <><ellipse cx="12" cy="7" rx="7" ry="2.5" /><path d="M5 7v10c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5V7" /></>,
  external: <path d="M14 4.5h5.5V10M19.5 4.5 11 13M18 14v4.5a1 1 0 0 1-1 1H5.5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1H10" />,
  rocket: <><path d="M5 15c-1.5 1.5-2 4.5-2 4.5s3-.5 4.5-2" /><path d="M14.5 4.5c2.5-1 5-1 5-1s0 2.5-1 5L12 15l-3-3Z" /><path d="M9 12 6 11l2.5-3H12M12 15l1 3 3-2.5V12" /></>,
  refresh: <><path d="M20 11a8 8 0 0 0-14.6-4.5L4 8" /><path d="M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5L20 16" /><path d="M20 20v-4h-4" /></>,
  undo: <><path d="M9 14 4 9l5-5" /><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11" /></>,
  pr: <><circle cx="6" cy="6" r="2.2" /><circle cx="6" cy="18" r="2.2" /><circle cx="18" cy="18" r="2.2" /><path d="M6 8.2v7.6M18 15.8V9a3 3 0 0 0-3-3h-4M13 3.5 10.5 6 13 8.5" /></>,
  code: <path d="m8 7-5 5 5 5M16 7l5 5-5 5" />,
  clock: <><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3.2 2" /></>,
  sun: <><circle cx="12" cy="12" r="4" /><path d="M12 2.5v2M12 19.5v2M4.6 4.6l1.4 1.4M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4 6 18M18 6l1.4-1.4" /></>,
  moon: <path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5Z" />,
  monitor: <><rect x="3" y="4.5" width="18" height="12" rx="1.5" /><path d="M9 20h6M12 16.5V20" /></>,
  logout: <path d="M9.5 20.5h-4a1 1 0 0 1-1-1v-15a1 1 0 0 1 1-1h4M15.5 16.5 20 12l-4.5-4.5M20 12H9" />,
  menu: <path d="M4 7h16M4 12h16M4 17h16" />,
  key: <><circle cx="8" cy="15" r="4" /><path d="m11 12 8.5-8.5M16 7l2.5 2.5M14 9l2 2" /></>,
  sparkle: <><path d="M12 3.5 13.8 9 19.5 10.5 13.8 12 12 17.5 10.2 12 4.5 10.5 10.2 9Z" /><path d="M18.5 15.5 19.2 17.8 21.5 18.5 19.2 19.2 18.5 21.5 17.8 19.2 15.5 18.5 17.8 17.8Z" /></>,
  bell: <><path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 2h-15Z" /><path d="M10 20.5a2 2 0 0 0 4 0" /></>,
  chart: <path d="M4 4.5v15h16M7.5 15l3.5-4 3 2.5 5-6.5" />,
  pulse: <path d="M3 12h4l2.5-6 5 12 2.5-6h4" />,
  terminal: <><rect x="3" y="4.5" width="18" height="15" rx="2" /><path d="m7 9.5 3 2.5-3 2.5M12.5 15h4.5" /></>,
}

export type IconName = keyof typeof paths

export function Icon({ name, className = '' }: { name: IconName; className?: string }) {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={1.75} strokeLinecap="round" strokeLinejoin="round" aria-hidden className={`shrink-0 ${sized(className, 'size') ? '' : 'size-4'} ${className}`}>
      {paths[name]}
    </svg>
  )
}

// copy puts text on the clipboard.
export function CopyButton({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  return (
    <Button variant="ghost" size="sm" onClick={async () => {
      await navigator.clipboard?.writeText(text).catch(() => {})
      setDone(true)
      window.setTimeout(() => setDone(false), 1200)
    }}>{done ? 'Copied' : label}</Button>
  )
}
