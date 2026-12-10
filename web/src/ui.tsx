import { useEffect, useRef, useState, type ButtonHTMLAttributes, type ReactNode } from 'react'

export type Tone = 'ok' | 'busy' | 'warn' | 'bad' | 'idle'

const dot: Record<Tone, string> = {
  ok: 'bg-emerald-400',
  busy: 'bg-sky-400 animate-pulse',
  warn: 'bg-amber-400',
  bad: 'bg-rose-500',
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
    <span className={`inline-flex items-center gap-2 ${text[tone]}`}>
      <StatusDot tone={tone} />
      {children}
    </span>
  )
}

export function Card({ title, actions, children, className = '' }: {
  title?: ReactNode
  actions?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section className={`rounded-xl border border-zinc-800 bg-zinc-900/40 ${className}`}>
      {(title || actions) && (
        <header className="flex items-center justify-between gap-4 border-b border-zinc-800 px-5 py-3">
          <h2 className="text-sm font-medium text-zinc-200">{title}</h2>
          <div className="flex items-center gap-2">{actions}</div>
        </header>
      )}
      {children}
    </section>
  )
}

type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & { variant?: 'primary' | 'secondary' | 'danger' | 'ghost'; busy?: boolean }

export function Button({ variant = 'secondary', busy, className = '', children, disabled, ...rest }: ButtonProps) {
  const styles = {
    primary: 'bg-zinc-100 text-zinc-950 hover:bg-white',
    secondary: 'border border-zinc-700 bg-zinc-900 text-zinc-200 hover:border-zinc-500',
    danger: 'border border-rose-900 bg-rose-950/40 text-rose-200 hover:border-rose-700',
    ghost: 'text-zinc-400 hover:text-zinc-100',
  }[variant]
  return (
    <button
      type="button"
      disabled={disabled || busy}
      className={`inline-flex items-center justify-center gap-2 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-sky-400 ${styles} ${className}`}
      {...rest}
    >
      {busy && <span className="size-3 animate-spin rounded-full border-2 border-current border-t-transparent" />}
      {children}
    </button>
  )
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="px-5 py-10 text-center text-sm text-zinc-500">{children}</div>
}

export function Code({ children }: { children: ReactNode }) {
  return <code className="rounded bg-zinc-800/80 px-1.5 py-0.5 font-mono text-[0.85em] text-zinc-200">{children}</code>
}

export function ErrorNote({ children }: { children: ReactNode }) {
  return <div role="alert" className="rounded-lg border border-rose-900 bg-rose-950/40 px-4 py-3 text-sm text-rose-200">{children}</div>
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

// Confirm asks before an action that changes production.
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
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    ref.current?.showModal()
  }, [])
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
    <dialog
      ref={ref}
      onClose={onClose}
      className="m-auto w-full max-w-md rounded-xl border border-zinc-800 bg-zinc-950 p-0 text-zinc-100 backdrop:bg-black/70"
    >
      <div className="space-y-4 p-6">
        <h2 className="text-lg font-semibold">{title}</h2>
        <div className="text-sm text-zinc-400">{body}</div>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2 pt-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant={danger ? 'danger' : 'primary'} busy={busy} onClick={run} autoFocus>
            {confirm}
          </Button>
        </div>
      </div>
    </dialog>
  )
}

export const shortCommit = (c?: string) => (c ? c.slice(0, 12) : '')
