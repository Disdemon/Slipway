import { useState, useSyncExternalStore } from 'react'
import { navigate, servicePath, type PanelTab } from '../router'
import { Button, Icon, Modal, type IconName } from '../ui'
import { changed, find, onChange, startBuild } from './sim'
import { shareServer } from './movein'
import { slowOne } from './traces'
import { tracePath, tracesPath } from '../traces'
import { INES, services, tooMuch } from './world'

// The strip over the demo: that it is one, what to try, and the way out.

const at = (name: string, tab?: PanelTab) => servicePath('storefront', 'production', name, tab)
const tries: { icon: IconName; title: string; text: string; to: string; at?: () => string; first?: () => void }[] = [
  { icon: 'sparkle', title: 'Fix an app that keeps crashing', text: 'The worker of the shop runs out of memory. Read what the AI found, and approve its fix.', to: at('worker', 'diagnosis') },
  { icon: 'code', title: 'Let the AI fix the code', text: 'Under what the AI found, choose “Write the fix”. Read the change, then approve it as a pull request.', to: at('worker', 'diagnosis') },
  { icon: 'search', title: 'Ask, or ask for a change', text: 'Type “why is checkout slow” or “give the worker more memory” in the search box.', to: '/projects/storefront', first: () => { window.setTimeout(() => window.dispatchEvent(new Event('dokforge:palette')), 350) } },
  { icon: 'rocket', title: 'Watch a push go live', text: 'A colleague pushes to the shop’s repository. See it build and take over.', to: at('web'), first: () => { startBuild(find('storefront', 'production', 'web'), { trigger: 'push', actor: INES }); changed() } },
  { icon: 'layers', title: 'Install an app', text: 'Pick one from the marketplace and watch it start.', to: '/marketplace' },
  { icon: 'clock', title: 'See what a slow request waited for', text: 'DokForge followed it through the shop, its API and the database. Read what it found, and look at each query.', to: '', at: () => { const t = slowOne(); return t ? tracePath('storefront', 'production', t) : tracesPath('storefront', 'production') } },
  { icon: 'git', title: 'Change a setting, then deploy it', text: 'Edit a variable. It waits until you review it and deploy.', to: at('web', 'variables') },
  { icon: 'file', title: 'Serve a website without a container', text: 'The help pages are only files. Take the suggestion, then review and deploy it.', to: at('help') },
  { icon: 'refresh', title: 'Go back to an older version', text: 'Every deploy is kept, with what it changed.', to: at('api') },
  { icon: 'table', title: 'Look inside the database', text: 'Tables, filters and SQL, next to the app that uses them.', to: at('shop-db', 'data') },
  { icon: 'server', title: 'Move away from Dokploy, on the same server', text: 'DokForge runs beside it. Copy apps and data over, switch one domain at a time, then turn Dokploy off. Type anything as the key.', to: '/move-in', first: () => { shareServer(); changed() } },
  { icon: 'list', title: 'Read the logs of everything', text: 'Every service in one place, as lines come in.', to: '/projects/storefront/production/logs' },
]

const docs = `${import.meta.env.BASE_URL.replace(/demo\/$/, '')}start/install/`

// solved says that the worker runs again.
const solved = () => services.some((s) => s.name === 'worker' && s.status?.state === 'running' && !tooMuch(s))

export function Bar() {
  const well = useSyncExternalStore(onChange, solved)
  const [open, setOpen] = useState(false)
  const [done, setDone] = useState<string[]>([])
  return (
    <div className="demo-bar relative z-[45] flex h-10 items-center gap-2.5 border-b border-accent/40 bg-panel pl-3 pr-2 text-[13px] text-zinc-300 sm:pl-4">
      <span className="shrink-0 rounded-md bg-accent px-1.5 py-0.5 text-xs font-semibold text-accent-ink">Demo</span>
      <p className="min-w-0 flex-1 truncate">
        <span className="max-lg:hidden">{well ? 'You fixed it: the worker runs again. There are more things to try.' : 'A made-up shop with one app in trouble. Click anything: it all stays in your browser, and reloading starts over.'}</span>
        <span className="max-sm:hidden lg:hidden">{well ? 'You fixed it: the worker runs again.' : 'A made-up shop with one app in trouble'}</span>
        <span className="sm:hidden">{well ? 'You fixed it' : 'Made-up data'}</span>
      </p>
      <Button size="sm" variant="accent" onClick={() => setOpen(true)}>Things to try</Button>
      <a href={docs} className="inline-flex h-7 shrink-0 items-center rounded-lg border border-line bg-raised px-2.5 text-xs font-medium text-zinc-100 hover:border-line-strong focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent">
        <span className="max-sm:hidden">Install DokForge</span><span className="sm:hidden">Install</span>
      </a>
      {open && (
        <Modal title="Things to try" wide onClose={() => setOpen(false)}>
          <ul className="-mx-2 space-y-0.5">
            {tries.map((t, i) => (
              <li key={t.title}>
                <button type="button" data-autofocus={i === 0 || undefined} onClick={() => { setDone((d) => [...d, t.title]); setOpen(false); t.first?.(); navigate(t.at?.() ?? t.to) }}
                  className="flex w-full items-center gap-3 rounded-xl p-2 text-left hover:bg-hover focus-visible:bg-hover focus-visible:outline-none">
                  <span className="grid size-9 shrink-0 place-items-center rounded-lg bg-raised text-accent-strong ring-1 ring-line"><Icon name={t.icon} /></span>
                  <span className="min-w-0 flex-1"><span className="block text-sm font-medium text-zinc-100">{t.title}</span><span className="block text-xs text-zinc-400">{t.text}</span></span>
                  {done.includes(t.title) ? <Icon name="check" className="size-4 text-emerald-400" /> : <Icon name="chevron" className="size-4 -rotate-90 text-zinc-500" />}
                </button>
              </li>
            ))}
          </ul>
          <p className="mt-4 text-xs leading-relaxed text-zinc-500">This is the real dashboard on made-up data. It reaches no server: what needs one, such as sending a test message, is left out and says so. The AI’s answers were written for the demo. On your own server it is Claude, with your API key.</p>
        </Modal>
      )}
    </div>
  )
}
