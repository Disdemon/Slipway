import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactElement, type ReactNode } from 'react'
import { Dialog } from '@base-ui/react/dialog'
import { Menu as BaseMenu } from '@base-ui/react/menu'
import { Tabs as BaseTabs } from '@base-ui/react/tabs'
import { dayClock, exact } from './clock'
import { useUnsaved } from './drafts'
import { here } from './router'

export type Tone = 'ok' | 'busy' | 'warn' | 'bad' | 'idle'

const dot: Record<Tone, string> = {
  ok: 'bg-emerald-400',
  busy: 'bg-sky-400 breathe',
  warn: 'bg-amber-400',
  bad: 'bg-rose-500 ring-3 ring-rose-500/20',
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
    ok: 'bg-emerald-400/10 text-emerald-300',
    busy: 'bg-sky-400/10 text-sky-300',
    warn: 'bg-amber-400/10 text-amber-300',
    bad: 'bg-rose-400/10 text-rose-300',
    idle: 'bg-raised text-zinc-400',
    accent: 'bg-accent/12 text-accent-strong',
  }[tone ?? 'idle']
  return <span className={`inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-2xs font-medium leading-4 ${styles} ${className}`}>{children}</span>
}

export function Card({ title, actions, children, className = '' }: {
  title?: ReactNode
  actions?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section className={`card rounded-xl border border-line bg-panel ${className}`}>
      {(title || actions) && (
        <header className="flex min-h-12 flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b border-line px-5 py-2.5">
          <h2 className="text-sm font-semibold text-zinc-100">{title}</h2>
          <div className="flex flex-wrap items-center gap-2">{actions}</div>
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
  // The one thing to do next is the filled button everywhere; primary and
  // accent are the same button.
  const main = 'bg-accent text-accent-ink hover:bg-accent/85 shadow-[inset_0_1px_0_rgb(255_255_255/0.18)]'
  const styles = {
    primary: main,
    accent: main,
    secondary: 'border border-line-strong bg-raised text-zinc-100 hover:border-zinc-600 hover:bg-hover',
    danger: 'border border-rose-500/30 bg-rose-500/10 text-rose-300 hover:border-rose-500/60 hover:bg-rose-500/15',
    // Filled a little: words alone do not look like something to press.
    ghost: 'bg-hover/45 text-zinc-300 hover:bg-hover hover:text-zinc-100',
  }[variant]
  // Taller on a phone, for a thumb, unless it has a height of its own.
  const tall = /(^|\s)h-/.test(className) ? '' : { sm: 'max-md:h-9', md: 'max-md:h-10' }[size]
  const sizes = { sm: 'h-7 px-2.5 text-xs', md: 'h-8 px-3 text-sm' }[size] + ' ' + tall
  return (
    <button
      type="button"
      disabled={disabled || busy}
      className={`inline-flex shrink-0 items-center justify-center gap-1.5 rounded-lg font-medium transition active:scale-[0.98] disabled:cursor-not-allowed focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${sizes} ${disabled && !busy && (styles === main || variant === 'danger') ? 'border border-line bg-raised text-zinc-500' : `disabled:opacity-50 ${styles}`} ${className}`}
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
      className={`h-8 ${sized(className, 'w') ? '' : 'w-full'} min-w-0 rounded-lg border border-line-strong/70 bg-canvas px-2.5 text-sm text-zinc-100 transition-colors placeholder:text-zinc-600 hover:border-line-strong focus:border-accent focus:outline-none focus:ring-2 focus:ring-accent/20 aria-invalid:border-rose-500 ${mono ? 'font-mono text-xs' : ''} ${className}`}
      {...rest}
    />
  )
}

// Switch is for a setting that is on or off; a plain checkbox is for picking
// things from a list or saying yes to something.
export function Switch({ className = '', ...rest }: InputHTMLAttributes<HTMLInputElement>) {
  return <input type="checkbox" role="switch" className={`switch ${className}`} {...rest} />
}

export function Field({ label, hint, children }: { label: ReactNode; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="block space-y-1.5">
      <span className="text-xs font-medium text-zinc-300">{label}</span>
      {children}
      {hint && <span className="block text-xs text-zinc-500">{hint}</span>}
    </label>
  )
}

// Section is a titled part of a page.
export function Section({ title, hint, actions, children }: { title: string; hint?: ReactNode; actions?: ReactNode; children: ReactNode }) {
  return (
    <section>
      <div className="mb-2.5 flex flex-wrap items-baseline gap-2">
        <h3 className="shrink-0 text-sm font-medium text-zinc-200">{title}</h3>
        {hint && <span className="text-xs text-zinc-500">{hint}</span>}
        {actions && <div className="ml-auto flex items-center gap-1.5">{actions}</div>}
      </div>
      {children}
    </section>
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
  return <div role="alert" className="rounded-lg border border-rose-500/25 bg-rose-500/10 px-4 py-3 text-sm text-rose-300">{children}</div>
}

// Tabs, menus and dialogs are Base UI's (ADR-091): it does the focus, the
// keys and the placing, this file how they look.

// Tabs is a row of underlined tabs; value names the open one.
export function Tabs<T extends string>({ tabs, value, onChange, className = '' }: {
  // A hidden tab keeps its place, for one that does not fit.
  tabs: { id: T; label: ReactNode; hidden?: boolean }[]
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
    // The root is no box of its own, so in a list with gaps the tabs need one around them.
    <BaseTabs.Root value={value} onValueChange={(v) => onChange(v as T)} className="contents">
      <BaseTabs.List ref={ref} className={`relative flex items-center gap-1 ${className}`}>
        {tabs.map((t) => (
          <BaseTabs.Tab key={t.id} value={t.id} disabled={t.hidden}
            className={`relative h-full px-3 text-sm transition-colors ${t.hidden ? 'invisible' : ''} ${t.id === value ? 'text-zinc-100' : 'text-zinc-500 hover:text-zinc-200'}`}>
            {t.label}
            {t.id === value && <span className="absolute inset-x-2 -bottom-px h-0.5 rounded-full bg-accent" />}
          </BaseTabs.Tab>
        ))}
      </BaseTabs.List>
    </BaseTabs.Root>
  )
}

// MenuList is the list of a menu, placed where it fits.
function MenuList({ className = '', children, label, ...at }: Pick<BaseMenu.Positioner.Props, 'side' | 'align' | 'sideOffset' | 'anchor'> & { className?: string; label?: string; children: ReactNode }) {
  return (
    <BaseMenu.Portal>
      <BaseMenu.Positioner collisionPadding={8} className="z-50 outline-none" {...at}>
        <BaseMenu.Popup aria-label={label} className={`pop-in max-h-[var(--available-height)] min-w-56 overflow-y-auto rounded-xl border border-line-strong bg-panel p-1 shadow-2xl shadow-black/50 outline-none ${className}`}>
          {children}
        </BaseMenu.Popup>
      </BaseMenu.Positioner>
    </BaseMenu.Portal>
  )
}

// Menu is a button that opens a list below it. Choosing an item closes it.
export function Menu({ button, children, align = 'left', up, className }: {
  button: (open: boolean) => ReactElement
  children: ReactNode
  align?: 'left' | 'right'
  // up opens it above the button, for one at the bottom of the screen.
  up?: boolean
  className?: string
}) {
  const [open, setOpen] = useState(false)
  return (
    <BaseMenu.Root open={open} onOpenChange={setOpen} modal={false}>
      <BaseMenu.Trigger render={button(open)} />
      <MenuList side={up ? 'top' : 'bottom'} align={align === 'right' ? 'end' : 'start'} sideOffset={6} className={className}>{children}</MenuList>
    </BaseMenu.Root>
  )
}

// ContextMenu is a list at a point of the screen, for a right click.
export function ContextMenu({ at, label, onClose, children }: { at: { x: number; y: number }; label: string; onClose: () => void; children: ReactNode }) {
  const point = useMemo(() => ({ getBoundingClientRect: () => new DOMRect(at.x, at.y, 0, 0) }), [at.x, at.y])
  const close = useRef(onClose)
  close.current = onClose
  // What it points at moves away under a wheel.
  useEffect(() => {
    const away = (e: Event) => !(e.target as Element).closest?.('[role=menu]') && close.current()
    document.addEventListener('wheel', away, { capture: true, passive: true })
    return () => document.removeEventListener('wheel', away, true)
  }, [])
  return (
    <BaseMenu.Root open modal={false} onOpenChange={(open) => !open && onClose()}>
      <MenuList anchor={point} side="bottom" align="start" label={label}>{children}</MenuList>
    </BaseMenu.Root>
  )
}

const menuItem = 'flex w-full cursor-pointer select-none gap-2.5 rounded-lg px-2.5 text-left text-sm outline-none transition-colors data-highlighted:bg-hover data-disabled:cursor-not-allowed data-disabled:opacity-50'

// MenuItem does something and closes its menu; with stay the menu is left
// open, or to onClick.
export function MenuItem({ children, onClick, active, hint, about, stay, disabled }: {
  children: ReactNode
  onClick: () => void
  active?: boolean
  hint?: ReactNode
  // about is a second line, under the first.
  about?: ReactNode
  stay?: boolean
  disabled?: boolean
}) {
  return (
    <BaseMenu.Item onClick={onClick} closeOnClick={!stay} disabled={disabled}
      className={`${menuItem} ${about ? 'items-start py-2 [&>svg]:mt-0.5' : 'items-center py-1.5'} ${active || about ? 'text-zinc-100' : 'text-zinc-300'}`}>
      {children}
      {hint && <span className="ml-auto pl-4 text-xs text-zinc-500">{hint}</span>}
    </BaseMenu.Item>
  )
}

// MenuCheck is an item that is on or off, and leaves its menu open.
export function MenuCheck({ checked, onChange, children }: { checked: boolean; onChange: (on: boolean) => void; children: ReactNode }) {
  return (
    <BaseMenu.CheckboxItem checked={checked} onCheckedChange={onChange} className={`${menuItem} items-center py-1.5 text-zinc-300`}>
      <span className={`grid size-4 shrink-0 place-items-center rounded border ${checked ? 'border-accent bg-accent text-accent-ink' : 'border-line-strong bg-canvas'}`}>
        <BaseMenu.CheckboxItemIndicator><Icon name="check" className="size-3" /></BaseMenu.CheckboxItemIndicator>
      </span>
      {children}
    </BaseMenu.CheckboxItem>
  )
}

// MenuChoice is a row in a menu to pick one of, which leaves it open.
export function MenuChoice<T extends string>({ label, value, options, onChange }: {
  label: string
  value: T
  options: { value: T; title: string; label: ReactNode }[]
  onChange: (v: T) => void
}) {
  return (
    <BaseMenu.RadioGroup aria-label={label} value={value} onValueChange={(v) => onChange(v as T)} className="mx-1 mb-1 flex rounded-lg border border-line bg-canvas p-0.5">
      {options.map((o) => (
        <BaseMenu.RadioItem key={o.value} value={o.value} title={o.title}
          className={`flex flex-1 cursor-pointer items-center justify-center gap-1.5 rounded-md py-1 text-xs outline-none transition-colors data-highlighted:text-zinc-100 data-highlighted:ring-1 data-highlighted:ring-line-strong ${o.value === value ? 'bg-raised text-zinc-100 shadow-sm' : 'text-zinc-500'}`}>
          {o.label}
        </BaseMenu.RadioItem>
      ))}
    </BaseMenu.RadioGroup>
  )
}

export const MenuRule = () => <BaseMenu.Separator className="my-1 border-t border-line" />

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
  const text = (big: number, unit: string, small: number, unit2: string) => `${big}${unit}${small ? ` ${small}${unit2}` : ''}`
  if (s < 60) return `${s}s`
  if (s < 3600) return text(Math.floor(s / 60), 'm', s % 60, 's')
  if (s < 86400) return text(Math.floor(s / 3600), 'h', Math.floor((s % 3600) / 60), 'm')
  return text(Math.floor(s / 86400), 'd', Math.floor((s % 86400) / 3600), 'h')
}

// localTimes writes the times in one of dokd's messages, which are in UTC,
// as this browser's.
export const localTimes = (text: string) =>
  text.replace(/\b\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ/g, (t) => dayClock(t))

export function Time({ iso }: { iso?: string | null }) {
  // Re-render each minute so relative times stay right.
  const [, tick] = useState(0)
  useEffect(() => {
    const t = window.setInterval(() => tick((n) => n + 1), 30_000)
    return () => window.clearInterval(t)
  }, [])
  if (!iso) return <span className="text-zinc-500">never</span>
  return <time dateTime={iso} title={exact(iso)}>{ago(iso)}</time>
}

// overlayOpen reports whether a dialog or a menu has the keyboard, other than
// but.
export const overlayOpen = (but?: Element | null) => [...document.querySelectorAll('[role=dialog], [role=menu]')].some((e) => e !== but)

// useOpener gives the focus back to what had it when a dialog opened, once the
// dialog is gone. If that is gone too it goes to the button of the menu it was
// in, or to what opened the dialog before it. It is read while rendering, as a
// field with autoFocus has the focus already when effects run. It gives a ref
// for the dialog.
let openers: Element[] = []
function useOpener() {
  const [list] = useState(() => {
    const from = document.activeElement
    const menu = from?.closest('[role=menu]')
    const button = menu?.id ? document.querySelector(`[aria-controls="${CSS.escape(menu.id)}"]`) : null
    openers = [from, button, ...(from?.closest('[role=dialog]') ? openers : [])].filter((e): e is Element => !!e && e !== document.body)
    return openers
  })
  const box = useRef<Element>(null)
  useLayoutEffect(() => () => queueMicrotask(() => {
    if (box.current?.isConnected) return
    const to = list.find((e): e is HTMLElement => e instanceof HTMLElement && e.isConnected)
    // What took its place, such as the next dialog, has the focus and keeps it.
    if (document.activeElement && document.activeElement !== document.body) return
    const others = [...document.querySelectorAll('[role=dialog]')]
    if (to && (!others.length || others.some((e) => e.contains(to)))) to.focus({ preventScroll: true })
  }), [list])
  return (e: Element | null) => {
    if (e) box.current = e
  }
}

// Overlay is a box over the page, with everything behind it out of reach.
export function Overlay({ children, onClose, focus, label, className }: {
  children: ReactNode
  // onClose is told why; canceling the event keeps it open.
  onClose: (e: Dialog.Root.ChangeEventDetails) => void
  focus: () => HTMLElement | null | undefined
  label?: string
  className: string
}) {
  const box = useOpener()
  return (
    <Dialog.Root open onOpenChange={(open, e) => !open && onClose(e)}>
      <Dialog.Portal>
        <Dialog.Backdrop forceRender className="fixed inset-0 z-50 bg-black/50" />
        <Dialog.Viewport className="fixed inset-0 z-50 flex justify-center overflow-hidden px-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] pt-[max(0.75rem,env(safe-area-inset-top))]">
          <Dialog.Popup ref={box} aria-label={label} initialFocus={() => focus() ?? true} finalFocus={false}
            className={`pop-in h-fit max-h-full w-full overflow-y-auto border border-line-strong bg-panel text-zinc-100 shadow-2xl shadow-black/60 outline-none ${className}`}>
            {children}
          </Dialog.Popup>
        </Dialog.Viewport>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

// Modal is a dialog over the page. Escape or a click outside closes it, but
// a dok of the mouse does not throw away what somebody typed. With keep it
// shows what is not shown again, and only its own button closes it. onBack goes
// to the dialog before it.
export function Modal({ title, children, onClose, onBack, wide, keep }: { title: ReactNode; children: ReactNode; onClose: () => void; onBack?: () => void; wide?: boolean; keep?: boolean }) {
  const body = useRef<HTMLDivElement>(null)
  const typed = useRef(false)
  const [at] = useState(here)
  useUnsaved(!!keep, { at, what: 'what is shown here now, as it is not shown again' })
  return (
    // What is in a wide one comes and goes, so its top stays where it is.
    <Overlay className={`rounded-2xl ${wide ? 'mb-auto max-w-xl sm:mt-[min(10vh,5rem)] sm:max-h-[calc(100%-min(10vh,5rem))]' : 'my-auto max-w-md'}`}
      onClose={(e) => (keep || (e.reason === 'outside-press' && typed.current) ? e.cancel() : onClose())}
      // The body's first field, or a button marked data-autofocus, is a better
      // start than the close button.
      focus={() => body.current?.querySelector<HTMLElement>('[data-autofocus]') ?? body.current?.querySelector<HTMLElement>('input:not([type=radio]), textarea, select, input')}>
      <div className="flex items-center justify-between px-6 pb-1 pt-5">
        <div className="flex min-w-0 items-center gap-1">
          {onBack && <button type="button" aria-label="Back" title="Back" onClick={onBack} className="-ml-2 rounded-md p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="arrow" className="size-4 rotate-180" /></button>}
          <Dialog.Title className="min-w-0 text-lg font-semibold tracking-tight">{title}</Dialog.Title>
        </div>
        {!keep && <Dialog.Close aria-label="Close" className="rounded-md p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" /></Dialog.Close>}
      </div>
      <div ref={body} onInput={() => { typed.current = true }} className="px-6 pb-6 pt-4">{children}</div>
    </Overlay>
  )
}

// Confirm asks before an action that changes what runs.
export function Confirm({ title, body, confirm, danger, disabled, close = 'Cancel', onConfirm, onClose }: {
  title: string
  body: ReactNode
  confirm: string
  // close is the way out, where Cancel could mean the thing itself.
  close?: string
  danger?: boolean
  disabled?: boolean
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
          <Button variant="ghost" onClick={onClose}>{close}</Button>
          <Button variant={danger ? 'danger' : 'accent'} busy={busy} disabled={disabled} onClick={run} data-autofocus>
            {confirm}
          </Button>
        </div>
      </div>
    </Modal>
  )
}

// Page is a page of the sidebar: all of the window, one kind of heading.
export function Page({ title, about, actions, above, children }: {
  title: ReactNode
  about?: ReactNode
  actions?: ReactNode
  above?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="px-4 py-6 sm:px-8 sm:py-8 3xl:px-10">
      {above}
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-4">
        <div className="min-w-0 max-w-2xl">
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          {about && <div className="mt-1.5 text-sm text-zinc-400">{about}</div>}
        </div>
        {actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
      </div>
      <div className="mt-6 space-y-6">{children}</div>
    </div>
  )
}

// Skeleton stands where something is loading.
export function Skeleton({ className = '' }: { className?: string }) {
  return <div aria-hidden className={`animate-pulse rounded-lg bg-raised ${className}`} />
}

// Loading is a few skeleton lines, and says so to screen readers.
export function Loading({ rows = 3, className = 'p-6' }: { rows?: number; className?: string }) {
  return (
    <div role="status" className={`space-y-3 ${className}`}>
      <span className="sr-only">Loading…</span>
      {Array.from({ length: rows }, (_, i) => <Skeleton key={i} className={`h-9 ${i === rows - 1 ? 'w-2/3' : ''}`} />)}
    </div>
  )
}

type Toast = { text: string; kind: 'done' | 'note' | 'failed' }
const say = (detail: Toast) => void window.dispatchEvent(new CustomEvent('dokforge:toast', { detail }))

// toast says in the corner that something was done, for a few seconds.
export const toast = (text: string) => say({ text, kind: 'done' })
// toastNote says something that is neither done nor wrong.
export const toastNote = (text: string) => say({ text, kind: 'note' })
// toastError says that something did not work. It stays longer.
export const toastError = (e: unknown, about = '') => say({ text: (about && `${about}: `) + (e instanceof Error ? e.message : String(e)), kind: 'failed' })

export function Toaster() {
  const [list, setList] = useState<(Toast & { id: number })[]>([])
  const drop = (id: number) => setList((l) => l.filter((x) => x.id !== id))
  useEffect(() => {
    let id = 0
    const on = (e: Event) => {
      const t = { id: ++id, ...(e as CustomEvent<Toast>).detail }
      // Saying the same again replaces it.
      setList((l) => [...l.filter((x) => x.text !== t.text).slice(-2), t])
      window.setTimeout(() => drop(t.id), t.kind === 'failed' ? 12_000 : 3500)
    }
    window.addEventListener('dokforge:toast', on)
    return () => window.removeEventListener('dokforge:toast', on)
  }, [])
  return (
    <div role="status" className="pointer-events-none fixed inset-x-0 bottom-[calc(var(--bar)+1.25rem)] z-50 flex flex-col items-center gap-2 px-4">
      {list.map((t) => (
        <div key={t.id} role={t.kind === 'failed' ? 'alert' : undefined} className={`toast-in flex max-w-full items-center gap-2 rounded-xl border bg-raised px-3.5 py-2 text-sm text-zinc-100 shadow-xl shadow-black/40 ${t.kind === 'failed' ? 'border-rose-500/50' : 'border-line-strong'}`}>
          {t.kind === 'done' ? <Icon name="check" className="size-4 shrink-0 text-emerald-300" /> : t.kind === 'failed' && <Icon name="alert" className="size-4 shrink-0 text-rose-300" />}
          <span className="min-w-0 break-words">{t.text}</span>
          {t.kind === 'failed' && <button type="button" aria-label="Close" onClick={() => drop(t.id)} className="pointer-events-auto -mr-1 rounded-md p-1 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" className="size-3.5" /></button>}
        </div>
      ))}
    </div>
  )
}

export const shortCommit = (c?: string) => (c ? c.slice(0, 7) : '')

// Mark is the Stacked D (site/public/favicon.svg): three containers, the lowest
// fresh from the forge.
export function Mark() {
  return (
    <svg viewBox="0 0 64 64" className="size-7 shrink-0" aria-hidden>
      <defs>
        <linearGradient id="mark-tile" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#2b2723" />
          <stop offset="1" stopColor="#151210" />
        </linearGradient>
        <linearGradient id="mark-hot" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#fdba3b" />
          <stop offset=".5" stopColor="#f9731a" />
          <stop offset="1" stopColor="#dc2c1b" />
        </linearGradient>
        <clipPath id="mark-d"><path d="M17 12h14a20 20 0 0 1 0 40H17a3 3 0 0 1-3-3V15a3 3 0 0 1 3-3z" /></clipPath>
      </defs>
      <rect width="64" height="64" rx="15" fill="url(#mark-tile)" />
      <g clipPath="url(#mark-d)">
        <path d="M14 12h38v11.3H14z" fill="#fff" />
        <path d="M14 26.35h38v11.3H14z" fill="#a8a5a2" />
        <path d="M14 40.7h38V52H14z" fill="url(#mark-hot)" />
      </g>
    </svg>
  )
}

// Icons, drawn on a 24px grid with a 1.75 stroke.
const paths = {
  home: <><path d="M4 10.5 12 4l8 6.500V19a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1Z" /><path d="M9.500 20v-6h5v6" /></>,
  alert: <><path d="M12 4 2.8 19.5h18.4Z" /><path d="M12 10v4.5M12 17v.01" /></>,
  box: <><path d="M21 8 12 3 3 8v8l9 5 9-5Z" /><path d="m3 8 9 5 9-5M12 13v8" /></>,
  table: <><rect x="3.5" y="5" width="17" height="14" rx="1.5" /><path d="M3.5 10h17M9.5 10v9" /></>,
  database: <><ellipse cx="12" cy="5.5" rx="7.5" ry="2.5" /><path d="M4.5 5.5v13c0 1.4 3.4 2.5 7.5 2.5s7.5-1.1 7.5-2.5v-13M4.5 12c0 1.4 3.4 2.5 7.5 2.5s7.5-1.1 7.5-2.5" /></>,
  git: <><circle cx="6" cy="6" r="2.2" /><circle cx="6" cy="18" r="2.2" /><circle cx="18" cy="8" r="2.2" /><path d="M6 8.2v7.6M18 10.2c0 4-6 3-11 6" /></>,
  globe: <><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3Z" /></>,
  server: <><rect x="3.5" y="4" width="17" height="7" rx="1.5" /><rect x="3.5" y="13" width="17" height="7" rx="1.5" /><path d="M7 7.5h.01M7 16.5h.01" /></>,
  settings: <><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1Z" /></>,
  plus: <path d="M12 5v14M5 12h14" />,
  x: <path d="M6 6l12 12M18 6 6 18" />,
  arrow: <path d="M4.5 12h15M13.5 6l6 6-6 6" />,
  swap: <path d="M4.5 8.5h14M15 5l3.5 3.5L15 12M19.5 15.5h-14M9 12l-3.5 3.5L9 19" />,
  chevron: <path d="m7 10 5 5 5-5" />,
  up: <path d="m7 14 5-5 5 5" />,
  check: <path d="m5 12.5 4.5 4.5L19 7.5" />,
  search: <><circle cx="11" cy="11" r="6.5" /><path d="m20 20-4.2-4.2" /></>,
  layers: <><path d="m12 3 9 5-9 5-9-5 9-5Z" /><path d="m3 13 9 5 9-5" /></>,
  file: <><path d="M13.5 3.5h-6a1.5 1.5 0 0 0-1.5 1.5v14a1.5 1.5 0 0 0 1.5 1.5h9a1.5 1.5 0 0 0 1.5-1.5V8Z" /><path d="M13.5 3.5V8H18" /></>,
  edit: <path d="M4.5 19.5v-4L16 4l4 4L8.5 19.5ZM13.5 6.5l4 4" />,
  upload: <><path d="M12 15.5V4.5M7.5 9 12 4.5 16.5 9" /><path d="M4.5 19.5h15" /></>,
  folder: <path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.5h7a2 2 0 0 1 2 2v7.5a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2Z" />,
  shield: <><path d="M12 3.5l7 2.6v5.4c0 4.3-2.9 7.6-7 9-4.1-1.4-7-4.7-7-9V6.1Z" /><path d="M9 12l2.2 2.2L15.2 10" /></>,
  lock: <><rect x="5" y="10.5" width="14" height="10" rx="2" /><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3" /></>,
  eye: <><path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12Z" /><circle cx="12" cy="12" r="2.8" /></>,
  trash: <path d="M4.5 6.5h15M9.5 6.5V4.5h5v2M6.5 6.5l1 13h9l1-13" />,
  disk: <><ellipse cx="12" cy="7" rx="7" ry="2.5" /><path d="M5 7v10c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5V7" /></>,
  external: <path d="M14 4.5h5.5V10M19.5 4.5 11 13M18 14v4.5a1 1 0 0 1-1 1H5.5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1H10" />,
  download: <><path d="M12 4v11M7.5 11 12 15.5 16.5 11" /><path d="M4.5 19.5h15" /></>,
  rocket: <><path d="M5 15c-1.5 1.5-2 4.5-2 4.5s3-.5 4.5-2" /><path d="M14.5 4.5c2.5-1 5-1 5-1s0 2.5-1 5L12 15l-3-3Z" /><path d="M9 12 6 11l2.5-3H12M12 15l1 3 3-2.5V12" /></>,
  refresh: <><path d="M20 11a8 8 0 0 0-14.6-4.5L4 8" /><path d="M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5L20 16" /><path d="M20 20v-4h-4" /></>,
  undo: <><path d="M9 14 4 9l5-5" /><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11" /></>,
  pr: <><circle cx="6" cy="6" r="2.2" /><circle cx="6" cy="18" r="2.2" /><circle cx="18" cy="18" r="2.2" /><path d="M6 8.2v7.6M18 15.8V9a3 3 0 0 0-3-3h-4M13 3.5 10.5 6 13 8.5" /></>,
  code: <path d="m8 7-5 5 5 5M16 7l5 5-5 5" />,
  clock: <><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3.2 2" /></>,
  sun: <><circle cx="12" cy="12" r="4" /><path d="M12 2.5v2M12 19.5v2M4.6 4.6l1.4 1.4M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4 6 18M18 6l1.4-1.4" /></>,
  moon: <path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5Z" />,
  phone: <><rect x="7" y="3" width="10" height="18" rx="2.2" /><path d="M10.8 17.8h2.4" /></>,
  monitor: <><rect x="3" y="4.5" width="18" height="12" rx="1.5" /><path d="M9 20h6M12 16.5V20" /></>,
  logout: <path d="M9.5 20.5h-4a1 1 0 0 1-1-1v-15a1 1 0 0 1 1-1h4M15.5 16.5 20 12l-4.5-4.5M20 12H9" />,
  menu: <path d="M4 7h16M4 12h16M4 17h16" />,
  dots: <path d="M5.5 12h.01M12 12h.01M18.5 12h.01" strokeWidth={2.6} />,
  minus: <path d="M5 12h14" />,
  fit: <path d="M4 9V5a1 1 0 0 1 1-1h4M15 4h4a1 1 0 0 1 1 1v4M20 15v4a1 1 0 0 1-1 1h-4M9 20H5a1 1 0 0 1-1-1v-4" />,
  expand: <path d="M14 4.5h5.500V10M19.500 4.500 13.500 10.500M10 19.500H4.500V14M4.500 19.500l6-6" />,
  side: <><rect x="3.5" y="4.5" width="17" height="15" rx="1.5" /><path d="M13.5 4.500v15" /></>,
  tidy: <><rect x="4" y="4" width="6.5" height="6.5" rx="1.2" /><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.2" /><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.2" /><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.2" /></>,
  key: <><circle cx="8" cy="15" r="4" /><path d="m11 12 8.5-8.5M16 7l2.5 2.5M14 9l2 2" /></>,
  sparkle: <><path d="M12 3.5 13.8 9 19.5 10.5 13.8 12 12 17.5 10.2 12 4.5 10.5 10.2 9Z" /><path d="M18.5 15.5 19.2 17.8 21.5 18.5 19.2 19.2 18.5 21.5 17.8 19.2 15.5 18.5 17.8 17.8Z" /></>,
  user: <><circle cx="12" cy="8" r="3.8" /><path d="M4.5 20c.8-3.6 3.8-5.5 7.5-5.5s6.700 1.900 7.500 5.500" /></>,
  pin: <><path d="M9 4h6l-1 6 3.500 3.500h-11L10 10Z" /><path d="M12 13.500V20" /></>,
  grip: <path d="M9 6v.01M15 6v.01M9 12v.01M15 12v.01M9 18v.01M15 18v.01" />,
  inbox: <><path d="M3.5 13.5 6.300 5.800a1.500 1.500 0 0 1 1.400-1h8.600a1.500 1.500 0 0 1 1.400 1l2.800 7.700v4.500a1.500 1.500 0 0 1-1.500 1.500H5a1.500 1.500 0 0 1-1.500-1.500Z" /><path d="M3.500 13.500H8.500l1.500 2.500h4l1.500-2.500h5" /></>,
  bell: <><path d="M6 16.5V11a6 6 0 0 1 12 0v5.5l1.5 2h-15Z" /><path d="M10 20.5a2 2 0 0 0 4 0" /></>,
  copy: <><rect x="8.5" y="8.5" width="11" height="11" rx="2" /><path d="M15.5 8.5v-2a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2" /></>,
  list: <path d="M4.5 6.5h15M4.5 12h15M4.5 17.5h9" />,
  chart: <path d="M4 4.5v15h16M7.5 15l3.5-4 3 2.5 5-6.5" />,
  pulse: <path d="M3 12h4l2.5-6 5 12 2.5-6h4" />,
  keyboard: <><rect x="2.5" y="6" width="19" height="12" rx="2" /><path d="M6.5 10h.01M10.2 10h.01M13.8 10h.01M17.5 10h.01M8 14h8" /></>,
  terminal: <><rect x="3" y="4.5" width="18" height="15" rx="2" /><path d="m7 9.5 3 2.5-3 2.5M12.5 15h4.5" /></>,
} satisfies Record<string, ReactNode>

export type IconName = keyof typeof paths

export function Icon({ name, className = '' }: { name: IconName; className?: string }) {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={1.75} strokeLinecap="round" strokeLinejoin="round" aria-hidden className={`shrink-0 ${sized(className, 'size') ? '' : 'size-4'} ${className}`}>
      {paths[name]}
    </svg>
  )
}

// copy puts text on the clipboard, and says whether it is there. A browser
// may refuse, and has no clipboard at all on a page without https.
export async function copy(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    return false
  }
}

export const notCopied = 'Your browser did not allow copying. Select the text and copy it yourself.'

export function CopyButton({ text, label = 'Copy', size = 'sm', variant = 'ghost' }: { text: string; label?: string } & Pick<ButtonProps, 'size' | 'variant'>) {
  const [done, setDone] = useState('')
  return (
    <Button variant={variant} size={size} onClick={async () => {
      const there = await copy(text)
      if (!there) toastError(notCopied)
      setDone(there ? 'Copied' : 'Not copied')
      window.setTimeout(() => setDone(''), there ? 1200 : 4000)
    }}>{done || label}</Button>
  )
}

// IconButton is a small one in a row of them, named by its tooltip.
export function IconButton({ label, icon, onClick, active }: { label: string; icon: IconName; onClick: () => void; active?: boolean }) {
  return (
    <button type="button" aria-label={label} title={label} onClick={onClick}
      className={`shrink-0 rounded-md p-1.5 hover:bg-hover ${active ? 'text-amber-300' : 'text-zinc-500 hover:text-zinc-100'}`}>
      <Icon name={icon} className="size-3.5" />
    </button>
  )
}

// CopyIcon is a CopyButton as small as that.
export function CopyIcon({ text, label }: { text: string; label: string }) {
  const [done, setDone] = useState(false)
  return (
    <IconButton label={done ? 'Copied' : label} icon={done ? 'check' : 'copy'} onClick={async () => {
      if (!await copy(text)) return toastError(notCopied)
      setDone(true)
      window.setTimeout(() => setDone(false), 1200)
    }} />
  )
}

// saveText saves text as a file in the browser.
export function saveText(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }))
  const a = document.createElement('a')
  a.href = url
  a.download = name.split('/').at(-1) ?? name
  a.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

// typing reports whether a key press goes into a field: the code editor's is
// inside a shadow root, so the event's target is only the box around it.
export function typing(e: Event) {
  const t = e.composedPath()[0]
  return t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))
}
