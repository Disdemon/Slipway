import { useEffect, useRef, useState } from 'react'
import { api, type InboxItem } from './api'
import { useResource } from './live'
import { support, useMine } from './device'
import { useCan, useMe } from './me'
import { navigate, projectPath, servicePath, type PanelTab } from './router'
import { ruleNames } from './rules'
import { ErrorNote, Icon, Loading, Pill, Time, duration, localTimes, toastError, type IconName, overlayOpen } from './ui'

// The inbox (ADR-068): what happened while the member was away, with what
// they have not read yet marked. Everyone has their own.

export type InboxState = { items?: InboxItem[]; unread: number; error?: string; read: (items: InboxItem[]) => void }

export function useInbox(): InboxState {
  const res = useResource(['inbox'], api.inbox)
  // done is what was just read here, before dokd has said so.
  const [done, setDone] = useState<ReadonlySet<string>>(new Set())
  const items = res.data?.items.map((i) => (done.has(i.id) ? { ...i, read: true } : i))
  const read = (list: InboxItem[]) => {
    const ids = list.filter((i) => !i.read).map((i) => i.id)
    if (ids.length === 0) return
    setDone((d) => new Set([...d, ...ids]))
    api.readInbox(ids).then(res.reload, (e) => {
      setDone((d) => new Set([...d].filter((id) => !ids.includes(id))))
      toastError(e)
    })
  }
  return { items, unread: items?.filter((i) => !i.read).length ?? 0, error: res.error, read }
}

export const openInbox = () => window.dispatchEvent(new Event('dokforge:inbox'))

export function InboxButton({ unread, open, className = '' }: { unread: number; open: boolean; className?: string }) {
  return (
    <button type="button" data-inbox-button onClick={openInbox} aria-expanded={open} title="Inbox"
      aria-label={unread ? `Inbox, ${unread} unread` : 'Inbox'}
      className={`relative grid size-8 place-items-center rounded-lg transition-colors hover:bg-raised hover:text-zinc-100 ${open ? 'bg-raised text-zinc-100' : 'text-zinc-400'} ${className}`}>
      <Icon name="inbox" className="size-[18px]" />
      {unread > 0 && (
        <span className="absolute -right-0.5 -top-0.5 grid h-4 min-w-4 place-items-center rounded-full bg-accent px-1 text-2xs font-semibold leading-none tabular-nums text-accent-ink ring-2 ring-panel">
          {unread > 99 ? '99+' : unread}
        </span>
      )}
    </button>
  )
}

const tabs: Record<string, PanelTab> = {
  deploy_failed: 'deployments', service_down: 'logs', restart_loop: 'logs', out_of_memory: 'logs', not_answering: 'logs',
  memory_high: 'metrics', cpu_high: 'metrics', error_rate: 'metrics', backup_failed: 'backups', drill_failed: 'backups', pitr_behind: 'backups',
  cron_failed: 'cron', cron_skipped: 'cron', image_holes: 'security', no_second_copy: 'database',
}

export function target(i: InboxItem): string {
  if (i.kind === 'update') return '/settings#updates'
  if (i.rule === 'control_plane_backup') return '/settings#backups'
  if (i.rule === 'uptime_down' || i.rule === 'cert_expiring') return '/uptime'
  if (i.rule === 'secrets_stale' && i.project) return projectPath(i.project, i.environment, '/settings')
  if (!i.service || !i.project) return i.kind === 'alert' ? '/servers' : '/approvals'
  return servicePath(i.project, i.environment ?? '', i.service, i.kind === 'approval' ? 'diagnosis' : tabs[i.rule ?? ''])
}

export function title(i: InboxItem): string {
  if (i.kind === 'update') return 'DokForge update'
  if (i.kind === 'approval') return i.open ? 'A fix needs your approval' : i.auto ? 'DokForge tried a fix' : 'Proposed fix'
  if (i.rule === 'deploy_failed' && i.message.startsWith('Build ')) return 'Build failed'
  return ruleNames[i.rule ?? ''] ?? i.rule ?? 'Alert'
}

const planEnds: Record<string, string> = { running: 'Running', succeeded: 'Done', failed: 'Failed', denied: 'Denied', undoing: 'Being undone', undone: 'Undone' }

function State({ i }: { i: InboxItem }) {
  // What is open needs no label: it is under Needs attention.
  if (i.open) return null
  if (i.kind === 'approval') return <Pill tone={i.plan_status === 'succeeded' ? 'ok' : i.plan_status === 'failed' ? 'bad' : 'idle'}>{planEnds[i.plan_status ?? ''] ?? 'Closed'}</Pill>
  return <Pill tone="ok">Ended after {duration(i.at, i.ended_at)}</Pill>
}

const icons: Record<InboxItem['kind'], IconName> = { alert: 'bell', approval: 'sparkle', update: 'download' }

export function InboxPanel({ box, onClose }: { box: InboxState; onClose: () => void }) {
  const admin = useCan('admin')
  const me = useMe()
  const told = useMine(me?.id)
  const ref = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  close.current = onClose
  const [from] = useState(() => document.activeElement as HTMLElement | null)
  const back = () => {
    onClose()
    from?.focus({ preventScroll: true })
  }
  const leave = useRef(back)
  leave.current = back
  useEffect(() => {
    ref.current?.focus({ preventScroll: true })
    const out = (e: Event) => {
      const t = e.target as Element
      if (!ref.current?.contains(t) && !t.closest?.('[data-inbox-button]')) close.current()
    }
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !overlayOpen(ref.current)) leave.current()
    }
    document.addEventListener('pointerdown', out, true)
    document.addEventListener('keydown', key)
    return () => {
      document.removeEventListener('pointerdown', out, true)
      document.removeEventListener('keydown', key)
    }
  }, [])

  const items = box.items ?? []
  const groups: [string, InboxItem[]][] = [['Needs attention', items.filter((i) => i.open)], ['Resolved', items.filter((i) => !i.open)]]
  return (
    <div ref={ref} role="dialog" aria-label="Inbox" tabIndex={-1}
      className="pop-in fixed bottom-[calc(var(--bar)+0.5rem)] left-2 z-50 flex max-h-[min(52rem,calc(100dvh-var(--bar)-env(safe-area-inset-top)-1rem))] w-[calc(100vw-1rem)] max-w-[26rem] flex-col overflow-hidden rounded-2xl border border-line-strong bg-panel shadow-2xl shadow-black/50 outline-none md:bottom-auto md:left-[14.5rem] md:top-3 md:max-h-[min(52rem,calc(100dvh-1.5rem))]">
      <div className="flex h-12 shrink-0 items-center gap-2 border-b border-line pl-4 pr-2">
        <h2 className="text-sm font-semibold">Inbox</h2>
        {box.unread > 0 && <span className="text-xs text-zinc-500">{box.unread} new</span>}
        <span className="ml-auto" />
        {box.unread > 0 && (
          <button type="button" onClick={() => box.read(items)} className="rounded-md px-2 py-1 text-xs text-zinc-400 hover:bg-hover hover:text-zinc-100">Mark all as read</button>
        )}
        <button type="button" aria-label="Close" onClick={back} className="rounded-md p-1.5 text-zinc-500 hover:bg-hover hover:text-zinc-100"><Icon name="x" /></button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">
        {box.error && <div className="p-3"><ErrorNote>{box.error}</ErrorNote></div>}
        {!box.items && !box.error && <Loading />}
        {box.items && items.length === 0 && (
          <div className="px-8 py-12 text-center">
            <Icon name="check" className="mx-auto size-6 text-emerald-400" />
            <p className="mt-3 text-sm font-medium">Nothing to catch up on</p>
            <p className="mt-1 text-xs text-zinc-500">Failed builds and deploys, apps that stop, full disks and fixes waiting for approval show up here.</p>
          </div>
        )}
        {groups.filter(([, list]) => list.length > 0).map(([name, list]) => (
          <section key={name} aria-label={name}>
            <h3 className="sticky top-0 z-10 bg-panel px-4 pb-1 pt-3 text-xs text-zinc-500">{name}</h3>
            <ul>{list.map((i) => <Row key={i.id} i={i} onRead={() => box.read([i])} onOpen={() => { box.read([i]); onClose(); navigate(target(i)) }} />)}</ul>
          </section>
        ))}
      </div>
      <div className="flex h-10 shrink-0 items-center justify-between border-t border-line px-4 text-xs text-zinc-500">
        {!told && support() !== 'no'
          ? <button type="button" onClick={() => { onClose(); navigate('/settings#devices') }} className="-ml-1 flex items-center gap-1.5 rounded-md px-1 py-1 text-zinc-300 hover:text-zinc-100"><Icon name="bell" className="size-3.5" />Turn on notifications</button>
          : <span>Kept for 30 days</span>}
        {admin && <button type="button" onClick={() => { onClose(); navigate('/alerts') }} className="rounded-md px-1 py-1 text-zinc-300 hover:text-zinc-100">What counts as an alert</button>}
      </div>
    </div>
  )
}

function Row({ i, onRead, onOpen }: { i: InboxItem; onRead: () => void; onOpen: () => void }) {
  const tone = i.kind === 'update' ? 'text-accent-strong' : !i.open ? 'text-zinc-500' : i.kind === 'approval' ? 'text-amber-300' : 'text-rose-300'
  return (
    <li className="group relative">
      <button type="button" onClick={onOpen} className="flex w-full items-start gap-3 px-4 py-2.5 text-left hover:bg-hover focus-visible:bg-hover">
        <span className={`mt-0.5 grid size-7 shrink-0 place-items-center rounded-lg bg-raised ${tone}`}><Icon name={icons[i.kind]} className="size-4" /></span>
        <span className="min-w-0 flex-1">
          <span className="flex items-baseline gap-2">
            <span className={`truncate text-sm ${!i.read ? 'font-medium text-zinc-100' : i.open ? 'text-zinc-200' : 'text-zinc-400'}`}>{title(i)}</span>
            <span className="ml-auto shrink-0 pr-4 text-xs text-zinc-500"><Time iso={i.at} /></span>
          </span>
          <span className="line-clamp-3 text-xs text-zinc-400 [overflow-wrap:anywhere]">{i.kind === 'approval' && <>{i.subject}: </>}{localTimes(i.message)}</span>
          <span className="mt-1.5 block text-xs empty:hidden"><State i={i} /></span>
        </span>
      </button>
      {!i.read && (
        <button type="button" onClick={onRead} title="Mark as read" aria-label={`Mark ${title(i)} as read`}
          className="absolute right-2 top-2 grid size-6 place-items-center rounded-md hover:bg-raised">
          <span className="size-2 rounded-full bg-accent" />
        </button>
      )}
    </li>
  )
}
