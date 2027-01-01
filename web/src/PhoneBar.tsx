import type { ReactNode } from 'react'
import { openInbox } from './Inbox'
import { Link, useRoute } from './router'
import { Icon, type IconName } from './ui'

// PhoneBar is how you get around on a phone: at the bottom, where a thumb
// reaches. The rest is behind Menu.
export function PhoneBar({ unread, inbox, menu, onMenu }: { unread: number; inbox: boolean; menu: boolean; onMenu: () => void }) {
  const { page } = useRoute()
  const look = (on: boolean) => `relative flex h-14 min-w-0 flex-1 flex-col items-center justify-center gap-1 text-2xs font-medium transition-colors ${on ? 'text-zinc-100 [&>svg]:text-accent-strong' : 'text-zinc-400'}`
  const inside = (icon: IconName, text: string, extra?: ReactNode) => <><Icon name={icon} className="size-5" />{text}{extra}</>
  const over = inbox || menu
  return (
    <nav aria-label="Main" className="flex shrink-0 border-t border-line bg-panel pb-[env(safe-area-inset-bottom)] md:hidden">
      <Link to="/" current={page === 'projects'} className={look(page === 'projects' && !over)}>{inside('home', 'Home')}</Link>
      <Link to="/everything" current={page === 'everything'} className={look(page === 'everything' && !over)}>{inside('list', 'Everything')}</Link>
      <button type="button" onClick={() => window.dispatchEvent(new Event('dokforge:palette'))} className={look(false)}>{inside('search', 'Search')}</button>
      <button type="button" data-inbox-button onClick={openInbox} aria-expanded={inbox} className={look(inbox)}>
        {inside('inbox', 'Inbox', unread > 0 && (
          <span className="absolute left-1/2 top-1.5 ml-1.5 grid h-4 min-w-4 place-items-center rounded-full bg-accent px-1 text-2xs font-semibold leading-none tabular-nums text-accent-ink ring-2 ring-panel">
            {unread > 99 ? '99+' : unread}<span className="sr-only"> unread</span>
          </span>
        ))}
      </button>
      <button type="button" onClick={onMenu} aria-expanded={menu} className={look(menu)}>{inside('menu', 'Menu')}</button>
    </nav>
  )
}
